// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package dash implements MPEG-DASH live manifests and CMAF segments.
package dash

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

const Version = "0.2.0"

func init() { registry.Register(&Adapter{}) }

type Adapter struct{}

func (a *Adapter) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{Name: "dash", Version: Version, Type: registry.TAdapter,
		MinKernel: "0.1.0", Priority: 100, Dir: "adapters/dash"}
}
func (a *Adapter) Schemes() []string            { return []string{"dash"} }
func (a *Adapter) SupportsScheme(s string) bool { return s == "dash" }
func (a *Adapter) CanPublish() bool             { return false }
func (a *Adapter) CanPlay() bool                { return true }
func (a *Adapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("dash: play-only")
}
func (a *Adapter) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, errors.New("dash: use HTTP handler")
}

// LiveTimeline is the minimal data BuildLiveMPD needs from a segment to
// produce the SegmentTimeline XML. Using a named struct keeps BuildLiveMPD
// decoupled from the Segmenter type so tests can pass plain data.
type LiveTimeline struct {
	StartMS  uint64
	Duration time.Duration
	// Exact track-timescale values; when non-zero these are used directly.
	StartTicks    uint64
	DurationTicks uint64
}

// TrackSet is one AdaptationSet in a multi-track manifest. Each track has its
// own init/chunk URL prefix and media timescale.
type TrackSet struct {
	ID        stream.TrackID
	Codec     stream.CodecID
	Kind      stream.CodecKind
	Timescale uint32
	Start     int
	Timeline  []LiveTimeline
}

func codecString(codec stream.CodecID) string {
	switch codec {
	case "h264":
		return "avc1.42E01E"
	case "aac":
		return "mp4a.40.2"
	}
	return ""
}

func BuildMultiTrackMPD(segDur time.Duration, ast time.Time, query string, sets []TrackSet) string {
	if segDur <= 0 {
		segDur = 2 * time.Second
	}
	sec := max(1, int(segDur.Seconds()))
	extra := ""
	if query != "" {
		extra = "?" + strings.ReplaceAll(query, "&", "&amp;")
	}
	var as strings.Builder
	for idx, ts := range sets {
		cs := codecString(ts.Codec)
		if cs == "" {
			continue
		}
		mime, contentType := "video/mp4", "video"
		if ts.Kind == stream.KindAudio {
			mime, contentType = "audio/mp4", "audio"
		}
		timescale := ts.Timescale
		if timescale == 0 {
			timescale = 1000
		}
		// Timeline StartMS is in milliseconds; convert t and d into this
		// track's media timescale.
		var tlXML strings.Builder
		if len(ts.Timeline) > 0 {
			tlXML.WriteString("        <SegmentTimeline>\n")
			for i, e := range ts.Timeline {
				tTicks := e.StartTicks
				dTicks := e.DurationTicks
				if dTicks == 0 {
					tTicks = e.StartMS * uint64(timescale) / 1000
					dTicks = uint64(e.Duration) * uint64(timescale) / uint64(time.Second)
				}
				if dTicks == 0 {
					dTicks = 1
				}
				if i == 0 {
					fmt.Fprintf(&tlXML, "          <S t=\"%d\" n=\"%d\" d=\"%d\"/>\n", tTicks, ts.Start, dTicks)
				} else {
					fmt.Fprintf(&tlXML, "          <S t=\"%d\" d=\"%d\"/>\n", tTicks, dTicks)
				}
			}
			tlXML.WriteString("        </SegmentTimeline>\n")
		}
		fmt.Fprintf(&as, `    <AdaptationSet id="%d" mimeType="%s" contentType="%s" segmentAlignment="true" startWithSAP="1">
      <SegmentTemplate timescale="%d" initialization="track-%d/init.mp4%s" media="track-%d/chunk-$Number$.m4s%s" startNumber="%d">
%s      </SegmentTemplate>
      <Representation id="%d" codecs="%s" bandwidth="1500000"/>
    </AdaptationSet>
`, idx, mime, contentType, timescale, ts.ID, extra, ts.ID, extra, ts.Start,
			tlXML.String(), idx, cs)
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="dynamic" minimumUpdatePeriod="PT%dS" availabilityStartTime="%s" publishTime="%s" minBufferTime="PT%dS" timeShiftBufferDepth="PT%dS" profiles="urn:mpeg:dash:profile:isoff-live:2011">
  <Period id="0" start="PT0S">
%s  </Period>
</MPD>
`, sec, ast.Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339),
		sec, sec*12, as.String())
}

// BuildLiveMPD generates a dynamic live manifest using a uniform SegmentTemplate
// with a SegmentTimeline. The timeline entries MUST match the retained segment
// window in the Segmenter, with first entry corresponding to startNumber.
func BuildLiveMPD(segDur time.Duration, startNumber int, availabilityStart time.Time, query string, timeline []LiveTimeline, codecs ...stream.CodecID) string {
	if segDur <= 0 {
		segDur = 2 * time.Second
	}
	sec := max(1, int(segDur.Seconds()))
	durMS := sec * 1000
	if len(codecs) == 0 {
		codecs = []stream.CodecID{"h264"}
	}
	codecList := make([]string, 0, len(codecs))
	hasAudio := false
	for _, codec := range codecs {
		switch codec {
		case "h264":
			codecList = append(codecList, "avc1.42E01E")
		case "aac":
			codecList = append(codecList, "mp4a.40.2")
			hasAudio = true
		}
	}
	if len(codecList) == 0 {
		codecList = []string{"avc1.42E01E"}
	}
	mimeType, contentType := "video/mp4", "video"
	if len(codecList) == 1 && hasAudio {
		mimeType, contentType = "audio/mp4", "audio"
	}
	extra := ""
	if query != "" {
		extra = "?" + strings.ReplaceAll(query, "&", "&amp;")
	}

	// Build SegmentTimeline XML from the live segments. timescale=1000 means
	// one tick per millisecond, so we can write startMS directly as "t".
	// Every segment writes an explicit "t" because durations vary (first
	// segment often overshoots while waiting for an IDR). Letting FFmpeg
	// compute implicit t = prev.t + prev.d works only when durations are
	// strictly uniform, which CMAF flush timing does not guarantee.
	var sb strings.Builder
	// When a SegmentTimeline is present, the template's @duration must be
	// omitted: FFmpeg's dash demuxer then derives segment numbers solely from
	// the timeline. With both present and type="dynamic", calc_min_seg_no()
	// takes the wall-clock branch (now-AST-TSB)*timescale/duration, which can
	// overflow to ~INT64_MAX and makes the player re-request the first chunk
	// in a tight loop. DASH also treats @duration as a default that the
	// timeline overrides, so omitting it is standards-compliant.
	durAttr := fmt.Sprintf(` duration="%d"`, durMS)
	if len(timeline) > 0 {
		durAttr = ""
		sb.WriteString("      <SegmentTimeline>\n")
		for i, e := range timeline {
			dMS := int64(e.Duration / time.Millisecond)
			if i == 0 {
				// n ties the first timeline entry to startNumber. Without it
				// some players cannot map timeline entries to $Number$.
				fmt.Fprintf(&sb, "        <S t=\"%d\" n=\"%d\" d=\"%d\"/>\n", e.StartMS, startNumber, dMS)
			} else {
				fmt.Fprintf(&sb, "        <S t=\"%d\" d=\"%d\"/>\n", e.StartMS, dMS)
			}
		}
		sb.WriteString("      </SegmentTimeline>\n")
	}

	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="dynamic" minimumUpdatePeriod="PT%dS" availabilityStartTime="%s" publishTime="%s" minBufferTime="PT%dS" timeShiftBufferDepth="PT%dS" profiles="urn:mpeg:dash:profile:isoff-live:2011">
  <Period id="0" start="PT0S">
    <AdaptationSet id="0" mimeType="%s" contentType="%s" segmentAlignment="true" startWithSAP="1">
      <SegmentTemplate timescale="1000"%s initialization="init.mp4%s" media="chunk-$Number$.m4s%s" startNumber="%d">
%s      </SegmentTemplate>
      <Representation id="main" codecs="%s" bandwidth="1500000"/>
    </AdaptationSet>
  </Period>
</MPD>
`, sec, availabilityStart.Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339),
		sec, sec*12, mimeType, contentType, durAttr, extra, extra, startNumber,
		sb.String(), strings.Join(codecList, ","))
}

// Handler serves manifests and CMAF segments for all paths.
type Handler struct {
	mgr    *path.Manager
	segDur time.Duration
	mu     sync.Mutex
	segs   map[string]*Segmenter
}

func NewHTTPHandler(mgr *path.Manager, segDur time.Duration) http.Handler {
	h := &Handler{mgr: mgr, segDur: segDur, segs: make(map[string]*Segmenter)}
	return h
}

func (h *Handler) segmenter(name string, trackID stream.TrackID) *Segmenter {
	key := name
	if trackID != 0 {
		key = fmt.Sprintf("%s#%d", name, trackID)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.segs[key]
	if s == nil {
		s = NewTrackSegmenter(h.mgr, name, h.segDur, trackID)
		h.segs[key] = s
	}
	return s
}

// pathTracks returns the currently published tracks for a path.
func (h *Handler) pathTracks(name string) []*stream.Track {
	for _, ps := range h.mgr.Paths() {
		if ps.Name == name {
			return ps.Tracks
		}
	}
	return nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/dash/")
	parts := strings.Split(rel, "/")
	if len(parts) < 2 {
		http.Error(w, "dash: expected /dash/<path>/manifest.mpd", http.StatusNotFound)
		return
	}
	// The final component is the resource; everything before it is the path.
	resource := parts[len(parts)-1]
	nameParts := parts[:len(parts)-1]

	// Per-track URLs: /dash/<path>/track-<id>/{init.mp4,chunk-N.m4s}.
	var trackID stream.TrackID
	if len(nameParts) >= 2 && strings.HasPrefix(nameParts[len(nameParts)-1], "track-") {
		raw := strings.TrimPrefix(nameParts[len(nameParts)-1], "track-")
		if id, err := strconv.Atoi(raw); err == nil && id > 0 {
			trackID = stream.TrackID(id)
			nameParts = nameParts[:len(nameParts)-1]
		}
	}
	name := strings.Join(nameParts, "/")
	if name == "" {
		http.Error(w, "dash: missing stream path", http.StatusBadRequest)
		return
	}
	s := h.segmenter(name, trackID)
	// Manifest handling starts per-track segmenters itself; don't start the
	// legacy muxed subscription for it (that would duplicate the whole stream).
	if resource != "manifest.mpd" {
		if err := s.Start(context.Background()); err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		defer s.Release()
	}

	switch {
	case resource == "manifest.mpd":
		// Build one AdaptationSet per track. The muxed segmenter `s` may be
		// the one started above for legacy URLs; per-track segmenters are
		// started here and retained by the handler for later init/chunk calls.
		tracks := h.pathTracks(name)
		if len(tracks) == 0 {
			if _, err := s.WaitInit(r.Context()); err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			tracks = h.pathTracks(name)
		}
		type trackInst struct {
			seg  *Segmenter
			meta TrackMeta
		}
		var insts []trackInst
		for _, tr := range tracks {
			ts := h.segmenter(name, tr.ID)
			if err := ts.Start(context.Background()); err != nil {
				continue
			}
			if _, err := ts.WaitInit(r.Context()); err != nil {
				ts.Release()
				continue
			}
			meta := ts.Tracks()
			if len(meta) == 0 {
				ts.Release()
				continue
			}
			insts = append(insts, trackInst{seg: ts, meta: meta[0]})
		}
		if len(insts) == 0 {
			http.Error(w, "dash: no supported tracks", http.StatusServiceUnavailable)
			return
		}
		defer func() {
			for _, in := range insts {
				in.seg.Release()
			}
		}()

		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			var sets []TrackSet
			var ast time.Time
			ready := true
			for _, in := range insts {
				a := in.seg.AvailabilityStart()
				start := in.seg.MinSegmentNumber()
				if a.IsZero() || start == 0 {
					ready = false
					break
				}
				if ast.IsZero() || a.Before(ast) {
					ast = a
				}
				tl := in.seg.Timeline()
				lt := make([]LiveTimeline, len(tl))
				for i, e := range tl {
					lt[i] = LiveTimeline{StartMS: e.StartMS, Duration: e.Duration,
						StartTicks: e.StartTicks, DurationTicks: e.DurationTicks}
				}
				sets = append(sets, TrackSet{
					ID: in.meta.ID, Codec: in.meta.Codec, Kind: in.meta.Kind,
					Timescale: in.meta.Timescale, Start: start, Timeline: lt,
				})
			}
			if ready {
				w.Header().Set("Content-Type", "application/dash+xml")
				w.Header().Set("Cache-Control", "no-store")
				_, _ = w.Write([]byte(BuildMultiTrackMPD(h.segDur, ast,
					r.URL.Query().Encode(), sets)))
				return
			}
			if err := r.Context().Err(); err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		http.Error(w, "dash: timed out waiting for first segments", http.StatusServiceUnavailable)
	case resource == "init.mp4":
		init, err := s.WaitInit(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(init)
	case strings.HasPrefix(resource, "chunk-") && strings.HasSuffix(resource, ".m4s"):
		n, err := parseSegmentNumber(resource)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data, err := s.Segment(r.Context(), n)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Cache-Control", "public, max-age=60")
		_, _ = w.Write(data)
	default:
		http.Error(w, "dash: unknown resource", http.StatusNotFound)
	}
}
