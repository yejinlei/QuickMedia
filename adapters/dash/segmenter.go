// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package dash

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

type segment struct {
	number   int
	data     []byte
	startMS  uint64
	duration time.Duration
	// startTicks/durationTicks are exact in the track's own timescale.
	startTicks    uint64
	durationTicks uint64
}

// TimelineEntry describes one completed segment for a DASH manifest.
type TimelineEntry struct {
	Number   int
	StartMS  uint64
	Duration time.Duration
	// Exact media-time values in the track timescale when available.
	StartTicks    uint64
	DurationTicks uint64
}

// Segmenter turns one live path into a short window of CMAF segments. It is
// shared by DASH and HTTP-fMP4 clients so each path has only one subscription.
type Segmenter struct {
	mgr    *path.Manager
	name   string
	segDur time.Duration
	keep   int

	// trackID, when non-zero, restricts this segmenter to a single track.
	// DASH uses one segmenter per track so each Representation has its own
	// init/timescale/timeline. Zero keeps all tracks muxed (HTTP-fMP4).
	trackID stream.TrackID

	mu           sync.Mutex
	cond         *sync.Cond
	mux          *cmafMuxer
	init         []byte
	segs         []segment
	running      bool
	stopping     bool
	refs         int
	gen          uint64
	err          error
	cancel       context.CancelFunc
	done         chan struct{}
	ready        chan struct{}
	startErr     error
	firstSegTime time.Time
	firstStartMS uint64
	idleTimer    *time.Timer
}

// NewSegmenter creates a lazy path segmenter. Start is idempotent.
func NewSegmenter(mgr *path.Manager, name string, segDur time.Duration) *Segmenter {
	return NewTrackSegmenter(mgr, name, segDur, 0)
}

// NewTrackSegmenter creates a segmenter for a single track (trackID != 0),
// or for all tracks when trackID is 0.
func NewTrackSegmenter(mgr *path.Manager, name string, segDur time.Duration, trackID stream.TrackID) *Segmenter {
	if segDur <= 0 {
		segDur = 2 * time.Second
	}
	s := &Segmenter{mgr: mgr, name: strings.TrimPrefix(name, "/"), segDur: segDur, keep: 12, trackID: trackID}
	s.cond = sync.NewCond(&s.mu)
	return s
}

func (s *Segmenter) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		s.mu.Lock()
		if s.running && !s.stopping {
			s.refs++
			if s.idleTimer != nil {
				s.idleTimer.Stop()
				s.idleTimer = nil
			}
			ready := s.ready
			s.mu.Unlock()
			if ready != nil {
				select {
				case <-ready:
				case <-ctx.Done():
					s.Release()
					return ctx.Err()
				}
			}
			s.mu.Lock()
			err := s.startErr
			s.mu.Unlock()
			if err != nil {
				s.Release()
			}
			return err
		}
		var done <-chan struct{}
		if s.stopping {
			done = s.done
		}
		s.mu.Unlock()
		if done == nil {
			break
		}
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	s.mu.Lock()
	if s.running || s.stopping {
		s.mu.Unlock()
		return errors.New("dash: segmenter is changing state")
	}
	// Keep references held by requests from the failed generation; their
	// deferred Release calls will be observed by this new generation.
	s.refs++
	s.gen++
	gen := s.gen
	s.running = true
	s.stopping = false
	s.err = nil
	s.startErr = nil
	s.firstSegTime = time.Time{}
	s.firstStartMS = 0
	s.init = nil
	s.segs = nil
	done := make(chan struct{})
	ready := make(chan struct{})
	s.done = done
	s.ready = ready
	runCtx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.mu.Unlock()

	sub, err := s.mgr.Subscribe(runCtx, s.name, 5*time.Second)
	if err != nil {
		cancel()
		s.mu.Lock()
		if s.refs > 0 {
			s.refs--
		}
		s.running = false
		s.stopping = false
		s.startErr = err
		s.cancel = nil
		close(ready)
		close(done)
		s.cond.Broadcast()
		s.mu.Unlock()
		return err
	}
	s.mu.Lock()
	s.ready = nil
	close(ready)
	s.mu.Unlock()
	go s.run(runCtx, gen, sub)
	return nil
}

// Release drops one HTTP caller reference. The subscription is kept for a
// short idle window so manifest, init and segment requests can share one muxer.
func (s *Segmenter) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refs > 0 {
		s.refs--
	}
	if s.refs != 0 || !s.running || s.stopping {
		return
	}
	if s.idleTimer != nil {
		s.idleTimer.Stop()
	}
	s.idleTimer = time.AfterFunc(10*time.Second, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.refs == 0 && s.running && !s.stopping && s.cancel != nil {
			s.stopping = true
			s.cancel()
		}
	})
}

func (s *Segmenter) fail(gen uint64, err error) {
	s.mu.Lock()
	if gen == s.gen {
		s.err = err
		s.stopping = true
		if s.cancel != nil {
			s.cancel()
		}
	}
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *Segmenter) run(ctx context.Context, gen uint64, sub stream.Subscription) {
	defer sub.Cancel()
	defer func() {
		s.mu.Lock()
		if gen == s.gen {
			s.running = false
			s.stopping = false
			if s.cancel != nil {
				s.cancel()
				s.cancel = nil
			}
			if s.done != nil {
				close(s.done)
				s.done = nil
			}
		}
		s.cond.Broadcast()
		s.mu.Unlock()
	}()
	var mux *cmafMuxer
	pending := make(map[stream.TrackID][]*fmp4.Sample)
	var haveVideo bool

	// segmentDurOf returns the media duration already accumulated for this
	// track's current (not yet flushed) segment. It is derived from the
	// sample durations, so it is independent of wall-clock jitter.
	segmentDurOf := func(t *cmafTrack) time.Duration {
		if t == nil || t.timescale == 0 || t.dtsTicks < t.baseTime {
			return 0
		}
		return time.Duration(t.dtsTicks-t.baseTime) * time.Second / time.Duration(t.timescale)
	}

	flush := func() {
		if mux == nil {
			return
		}
		// Close the final sample's duration. sample() assigns a duration to
		// the previous sample only when the next one arrives, so without this
		// the last sample of every flushed segment keeps duration 0 even
		// though dtsTicks already counted it. The manifest's segment duration
		// (derived from dtsTicks-baseTime) then exceeded the sum of the trun
		// sample durations by one frame per segment, and live players drifted
		// against the timeline.
		for id, track := range mux.tracks {
			ss := pending[id]
			if len(ss) == 0 {
				continue
			}
			ticks := track.frameTicks
			if ticks == 0 {
				if track.kind == stream.KindAudio {
					ticks = aacSamplesPerAU
				} else {
					ticks = videoTimescale / 30
				}
			}
			ss[len(ss)-1].Duration = ticks
		}
		// Remember which tracks contributed before pending is reset.
		contributed := make(map[stream.TrackID]bool, len(pending))
		for id, ss := range pending {
			if len(ss) > 0 {
				contributed[id] = true
			}
		}
		data, err := mux.marshalPart(pending)
		pending = make(map[stream.TrackID][]*fmp4.Sample)
		for _, track := range mux.tracks {
			track.pending = nil
		}
		if err != nil {
			s.fail(gen, fmt.Errorf("dash: marshal segment: %w", err))
			return
		}
		if len(data) == 0 {
			return
		}
		var segDur time.Duration
		var startMS uint64
		var startTicks, durTicks uint64
		// Prefer video for the shared muxed timeline; for an audio-only
		// track segmenter fall back to whichever track produced this part.
		var anyTrack *cmafTrack
		for id, track := range mux.tracks {
			if !contributed[id] {
				continue
			}
			if anyTrack == nil {
				anyTrack = track
			}
			if track.kind == stream.KindVideo && track.timescale > 0 {
				durTicks = track.dtsTicks - track.baseTime
				startTicks = track.baseTime
				segDur = time.Duration(durTicks) * time.Second / time.Duration(track.timescale)
				startMS = startTicks * 1000 / uint64(track.timescale)
				anyTrack = nil
				break
			}
		}
		if anyTrack != nil && anyTrack.timescale > 0 {
			durTicks = anyTrack.dtsTicks - anyTrack.baseTime
			startTicks = anyTrack.baseTime
			segDur = time.Duration(durTicks) * time.Second / time.Duration(anyTrack.timescale)
			startMS = startTicks * 1000 / uint64(anyTrack.timescale)
		}
		s.mu.Lock()
		seg := segment{number: int(mux.sequence) - 1, data: data, startMS: startMS, duration: segDur,
			startTicks: startTicks, durationTicks: durTicks}
		s.segs = append(s.segs, seg)
		if s.firstSegTime.IsZero() {
			s.firstSegTime = time.Now().UTC()
		}
		if len(s.segs) > s.keep {
			s.segs = append([]segment(nil), s.segs[len(s.segs)-s.keep:]...)
		}
		s.cond.Broadcast()
		s.mu.Unlock()
	}

	for {
		u, err := sub.ReadUnit(ctx)
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, stream.ErrCanceled) && !errors.Is(err, stream.ErrEOF) {
				s.fail(gen, err)
			}
			return
		}

		if mux == nil {
			p := s.mgr.Paths()
			var tracks []*stream.Track
			ready := true
			for _, ps := range p {
				if ps.Name == s.name {
					for _, t := range ps.Tracks {
						if s.trackID != 0 && t.ID != s.trackID {
							continue
						}
						// WHIP publishers may discover SPS/PPS in the first
						// in-band IDR. Wait for them instead of failing the
						// whole segmenter on the initial non-keyframe.
						if t.Codec == "h264" && (t.Param("sps") == "" || t.Param("pps") == "") {
							ready = false
						}
						tracks = append(tracks, t)
					}
				}
			}
			if !ready || len(tracks) == 0 {
				u.Release()
				continue
			}
			mux, err = newCMAFMuxer(tracks)
			if err != nil {
				u.Release()
				s.fail(gen, err)
				return
			}
			s.mu.Lock()
			s.mux = mux
			s.init = append([]byte(nil), mux.init...)
			s.cond.Broadcast()
			s.mu.Unlock()
		}

		t := mux.tracks[u.TrackID]
		if t == nil {
			u.Release()
			continue
		}
		if t.kind == stream.KindVideo {
			// Flush on an IDR once the current segment has accumulated at
			// least 75% of the target duration. Checking before appending the
			// IDR means the new segment starts with the keyframe. The 75%
			// tolerance prevents a keyframe arriving a few milliseconds
			// before the nominal boundary from being skipped (which used to
			// produce alternating 2s/4s segments).
			if u.Key && len(pending[u.TrackID]) > 0 && segmentDurOf(t)*4 >= 3*s.segDur {
				flush()
			}
			haveVideo = true
		} else if s.trackID != 0 {
			// Audio-only track segmenter: there are no keyframes to align to,
			// so cut strictly by accumulated media duration.
			if len(pending[u.TrackID]) > 0 && segmentDurOf(t) >= s.segDur {
				flush()
			}
		}
		sample, err := mux.sample(t, u)
		u.Release()
		if err != nil {
			s.fail(gen, err)
			return
		}
		pending[u.TrackID] = append(pending[u.TrackID], sample)
		t.pending = pending[u.TrackID]

		// Hard ceiling: a source without periodic IDR must not buffer
		// forever. Non-IDR segments are valid for HTTP-fMP4 and remain
		// sequentially addressable in the DASH timeline.
		if haveVideo {
			if vt := mux.videoTrack(); vt != nil && segmentDurOf(vt) >= 2*s.segDur {
				flush()
			}
		}
	}
}

// WaitInit returns the initialization segment, waiting until track parameters
// are available or the context ends.
func (s *Segmenter) WaitInit(ctx context.Context) ([]byte, error) {
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.mu.Lock()
		init := append([]byte(nil), s.init...)
		err := s.err
		s.mu.Unlock()
		if len(init) > 0 {
			return init, nil
		}
		if err != nil {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, errors.New("dash: timed out waiting for codec parameters")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Segment returns segment number n. DASH clients may request the most recent
// completed number; older numbers in the retention window remain addressable.
func (s *Segmenter) Segment(ctx context.Context, n int) ([]byte, error) {
	deadline := time.Now().Add(8 * time.Second)
	for {
		s.mu.Lock()
		for _, seg := range s.segs {
			if seg.number == n {
				data := seg.data
				s.mu.Unlock()
				return data, nil
			}
		}
		err := s.err
		s.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("dash: segment %d not ready", n)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(30 * time.Millisecond):
		}
	}
}

// AvailabilityStart returns the wall-clock time of the first flushed segment.
// A zero value means no segment has been produced yet — the caller must not
// advertise a live timeline until this is non-zero.
func (s *Segmenter) AvailabilityStart() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.firstSegTime
}

// MinSegmentNumber returns the lowest retained segment number, or zero if none.
func (s *Segmenter) MinSegmentNumber() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.segs) == 0 {
		return 0
	}
	return s.segs[0].number
}

// Codecs returns the initialized track codec identifiers in stable order.
func (s *Segmenter) Codecs() []stream.CodecID {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mux == nil {
		return nil
	}
	out := make([]stream.CodecID, 0, len(s.mux.tracks))
	for _, t := range s.mux.tracks {
		out = append(out, t.codec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// TrackMeta describes one initialized track for manifest generation.
type TrackMeta struct {
	ID        stream.TrackID
	Codec     stream.CodecID
	Kind      stream.CodecKind
	Timescale uint32
}

// Tracks returns initialized track metadata sorted by ID.
func (s *Segmenter) Tracks() []TrackMeta {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mux == nil {
		return nil
	}
	out := make([]TrackMeta, 0, len(s.mux.tracks))
	for _, t := range s.mux.tracks {
		out = append(out, TrackMeta{ID: t.sourceID, Codec: t.codec, Kind: t.kind, Timescale: t.timescale})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Timeline returns a copy of the retained completed segments in media time.
func (s *Segmenter) Timeline() []TimelineEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TimelineEntry, len(s.segs))
	for i, seg := range s.segs {
		out[i] = TimelineEntry{Number: seg.number, StartMS: seg.startMS, Duration: seg.duration,
			StartTicks: seg.startTicks, DurationTicks: seg.durationTicks}
	}
	return out
}

// Latest returns the latest completed segment number and its duration.
func (s *Segmenter) Latest() (int, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.segs) == 0 {
		return 0, s.segDur
	}
	return s.segs[len(s.segs)-1].number, s.segDur
}

func parseSegmentNumber(raw string) (int, error) {
	raw = strings.TrimPrefix(raw, "chunk-")
	raw = strings.TrimSuffix(raw, ".m4s")
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, errors.New("invalid segment number")
	}
	return n, nil
}

// ServeHTTPInit writes the CMAF initialization segment.
func (s *Segmenter) ServeHTTPInit(w http.ResponseWriter, r *http.Request) {
	if err := s.Start(r.Context()); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	init, err := s.WaitInit(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(init)
}
