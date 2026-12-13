// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package hls is the HLS protocol adapter, built on
// github.com/bluenviron/gohlslib for both the segmenter and the playlist HTTP
// surface.
//
// gohlslib is a muxer and not a server: it produces one playlist per stream and
// routes requests by filename. What is QuickMedia's here is the mapping from a
// kernel path onto a muxer instance, the track-table translation, and the fact
// that one muxer outlives one HTTP request. The muxer is keyed by path name
// because a playlist is a resource rather than a request: two players of one
// stream share the segments, and a new player must not start a muxer that
// re-segments from the head of the stream.
//
// HLS is the one protocol whose client this layer cannot observe. A player
// polling a playlist can leave at any moment without saying so, so there is no
// connection to watch and the session that feeds the muxer is keyed off the
// publisher, not off the player. The feed is a goroutine that starts when the
// first subscriber for a path arrives and runs until the publisher is gone,
// which is the only moment at which the segments stop advancing and the muxer
// becomes stale.
//
// Timestamps are where this adapter cannot be thin. gohlslib wants a monotonic
// PTS and derives its own DTS with an extractor that must start at a random
// access, so the kernel's absolute instants are re-anchored here and the DTS is
// never passed. Passing the kernel's DTS would put two independent clocks into
// one playlist, and the segment boundaries would be wrong.
package hls

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	gohlslib "github.com/bluenviron/gohlslib/v2"
	"github.com/bluenviron/gohlslib/v2/pkg/codecs"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"

	"github.com/yejinlei/quickmedia/adapters"
	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// Version is this module's version.
const Version = "0.1.0"

const (
	codecH264 stream.CodecID = "h264"
	codecH265 stream.CodecID = "h265"
	codecAV1  stream.CodecID = "av1"
	codecAAC  stream.CodecID = "aac"

	// videoClockRate is the PTS clock gohlslib expects for H.264.
	videoClockRate = 90000
	// defaultSegmentCount is the segments kept per stream. It is above the three
	// that gohlslib requires for a non-LL variant, because a player needs more
	// than the minimum to have anything to catch up on.
	defaultSegmentCount = 4
	// defaultSegmentDuration bounds a segment so a late joiner does not wait a
	// full keyframe interval plus a segment to start.
	defaultSegmentDuration = time.Second
)

// Server owns one gohlslib Muxer per path.
//
// It holds its own context rather than the request's because an HLS session
// outlives the request that started it. The HTTP handler returns as soon as the
// player is attached; if it passed r.Context() to the kernel, that context would
// be canceled the moment the handler returned and the subscription would be
// reaped before a single segment was written.
type Server struct {
	mgr        *path.Manager
	dir        string
	segCount   int
	segDur     time.Duration
	lowLatency bool
	fmp4       bool

	ctx    context.Context
	cancel context.CancelFunc

	mu    sync.Mutex
	mux   map[string]*muxEntry
	feeds map[string]*feed
}

// SetLowLatency switches newly created HLS muxers between MPEG-TS and
// Low-Latency HLS (fMP4/CMAF with 200ms parts).
func (s *Server) SetLowLatency(on bool) {
	s.mu.Lock()
	s.lowLatency = on
	s.mu.Unlock()
}

// SetFMP4 switches newly created HLS muxers between MPEG-TS and fragmented
// MP4 (CMAF, 2.0) segments. It is what allows H.265, HEVC and AVC video to be
// delivered over HLS: the MPEG-TS variant of the muxer refuses anything but
// H.264 and MPEG-4 Audio, because MPEG-TS has no room for their parameter sets.
// Low-Latency wins when both are set, since it is the stricter form of the same
// fMP4 container.
func (s *Server) SetFMP4(on bool) {
	s.mu.Lock()
	s.fmp4 = on
	s.mu.Unlock()
}

// muxEntry pairs a path's muxer with the tracks it was built with, so a second
// subscriber can reuse it rather than starting a muxer that re-segments from
// the head of the stream.
type muxEntry struct {
	muxer *gohlslib.Muxer
	vt    *gohlslib.Track
	at    *gohlslib.Track
	// sps and pps are the parameter sets announced out of band in the SDP. HLS
	// carries them in-band in the bitstream, so the first picture goes out with
	// them; see writeHLS.
	sps, pps []byte
	// paramsSent records whether the first access unit has already been sent with
	// the parameter sets, so every later one stays clean.
	paramsSent bool
}

// feed tracks the one goroutine that writes a path's segments.
type feed struct {
	cancel context.CancelFunc
	done   <-chan struct{}
}

// Options configures the muxer defaults.
type Options struct {
	// Dir is the segment directory. Empty means RAM, the right default for a
	// live-only server.
	Dir string
	// SegmentCount is the segments kept. Defaults to 4.
	SegmentCount int
	// SegmentDuration bounds each segment. Defaults to 1s.
	SegmentDuration time.Duration
}

// NewServer builds the handler and the per-path muxer table.
func NewServer(m *path.Manager, opts Options) *Server {
	s := &Server{
		mgr: m, mux: make(map[string]*muxEntry), feeds: make(map[string]*feed),
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	if opts.Dir != "" {
		s.dir = opts.Dir
	}
	if opts.SegmentCount > 0 {
		s.segCount = opts.SegmentCount
	} else {
		s.segCount = defaultSegmentCount
	}
	if opts.SegmentDuration > 0 {
		s.segDur = opts.SegmentDuration
	} else {
		s.segDur = defaultSegmentDuration
	}
	return s
}

// Handler returns the http.Handler. It is an http.Handler rather than a
// net.Listener so the caller can mount it under any mux and behind any TLS
// terminator, which is the same constraint the kernel places on L1.
func (s *Server) Handler() http.Handler { return s }

// Sub returns the handler to mount at path. The mount prefix is kept in the
// URL and ServeHTTP strips it itself so it can still see the full multi-level
// manager path. Stripping here used to leave pathOf with only the first
// segment — and a manager key of "live/stream1" is invisible to a lookup of
// "stream1".
func (s *Server) Sub(path string) (http.Handler, error) {
	if path == "" {
		path = "/"
	}
	if path[0] != '/' {
		path = "/" + path
	}
	if path == "/" {
		return http.HandlerFunc(s.ServeHTTP), nil
	}
	if path[len(path)-1] != '/' {
		return nil, fmt.Errorf("hls: mount path must end in a slash, got %q", path)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rr := *r
		if rr.URL.Path == path {
			rr.URL.Path += "/"
		}
		rr.URL.Path = strings.TrimPrefix(rr.URL.Path, path)
		s.ServeHTTP(w, &rr)
	}), nil
}

// Close stops the feeds and closes every muxer.
//
// The feeds must finish before their muxers are closed: the muxer is not safe
// to close under a live writer, and a segment that rotates at the same instant
// as Close races it on the same writer's buffer. Canceling the feed context is
// a drain, never a write, so it cannot call into a muxer that is mid-close.
func (s *Server) Close() {
	s.cancel()

	var feeds []<-chan struct{}
	var muxes []*muxEntry
	s.mu.Lock()
	for name, f := range s.feeds {
		feeds = append(feeds, f.done)
		f.cancel()
		delete(s.feeds, name)
	}
	for name, e := range s.mux {
		muxes = append(muxes, e)
		delete(s.mux, name)
	}
	s.mu.Unlock()

	until := time.Now().Add(5 * time.Second)
	for _, done := range feeds {
		select {
		case <-done:
		case <-time.After(time.Until(until)):
		}
	}

	for _, e := range muxes {
		e.muxer.Close()
	}
}

// ServeHTTP serves the playlists and segments of one path.
//
// The path is the first path segment, so /live/index.m3u8 is path "live"
// playing the master playlist and /live/out.m3u8 is path "live" playing a
// media playlist. Splitting there keeps gohlslib's own filename routing intact,
// which is the only routing that knows which file is a playlist and which is a
// segment.
//
// A request to a path with no feed creates one, because there is no other way
// for a player to pull a stream: the muxer is built from a subscription, and
// the subscription is claimed here. A path that does not exist fails fast
// rather than blocking, which is what a 404 on a bad URL should look like.
//
// Token propagation is handled here, not in gohlslib: the muxer emits plain
// filenames ("segment001.ts") inside each playlist, and those filenames have
// no idea what query string the player used to fetch the playlist itself.
// Passing the playlist through a small buffer lets us append the request's
// token to every URI line; segment requests go straight through because the
// segment itself carries no embedded URLs.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// pathOf works directly on the full URL. Unlike DASH, where "/dash/" is a
	// protocol-only prefix and must be stripped before the stream part is
	// visible, HLS's mountPrefix ("/live/") is part of the manager path key
	// ("live/stream1"). Stripping it would reduce "live/stream1" to "stream1"
	// and make every multi-level lookup fail.
	name, err := pathOf(r.URL.Path)
	if err != nil {
		http.Error(w, "bad path", http.StatusBadRequest)
		return
	}
	e, err := s.ensureFeedFromPath(name)
	if err != nil {
		http.Error(w, fmt.Sprintf("stream unavailable: %v", err), http.StatusNotFound)
		return
	}
	// The muxer routes by filename alone, so the path segment has to be removed
	// before it reaches the handler. "/live/stream1/index.m3u8" → "/index.m3u8".
	r2 := *r
	r2.URL.Path = strings.TrimPrefix(r.URL.Path, "/"+name)
	if r2.URL.Path == "" {
		r2.URL.Path = "/"
	}

	// When the request carries a query (typically a token), the playlist
	// response is buffered and the query is appended to every URI it names so
	// a player that authenticated for the playlist can open the segments
	// without a second login prompt.
	if isPlaylist(r2.URL.Path) && r.URL.RawQuery != "" {
		bw := &bufWriter{ResponseWriter: w}
		e.muxer.Handle(bw, &r2)
		if bw.code != 0 {
			w.WriteHeader(bw.code)
		}
		_, _ = w.Write(propagatePlaylistQuery(bw.buf, r.URL.RawQuery))
		return
	}
	e.muxer.Handle(w, &r2)
}

// isPlaylist reports whether p names a playlist file rather than a segment.
// The check is the suffix because gohlslib's routing is purely by filename, so
// playlist detection has to be.
func isPlaylist(p string) bool {
	return strings.HasSuffix(strings.ToLower(p), ".m3u8")
}

// bufWriter is a minimal ResponseWriter that captures the status code and body
// written by gohlslib so ServeHTTP can post-process them before sending to the
// real client. It does not proxy Flush, CloseNotify, Push, or Hijack because
// gohlslib's Handle writes the entire playlist in one shot and returns.
type bufWriter struct {
	http.ResponseWriter
	code int
	buf  []byte
}

func (b *bufWriter) WriteHeader(code int) { b.code = code }
func (b *bufWriter) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	return len(p), nil
}

// propagatePlaylistQuery appends q to every URI named in a playlist body.
//
// HLS playlists name URIs one per line, with lines starting in '#' being
// directives or comments and everything else being a URI. A URI that already
// carries a query (contains '?') is joined with '&'; one without gets '?'.
// Lines that contain only whitespace are left alone.
//
// gohlslib emits relative filenames, so every URI starts with the playlist's
// own base URL. Absolute URLs, data URIs, and quoted strings inside tags are
// not touched because they never appear in the filenames the muxer writes.
func propagatePlaylistQuery(body []byte, q string) []byte {
	if len(body) == 0 || q == "" {
		return body
	}
	lines := strings.Split(string(body), "\n")
	out := make([]string, len(lines))
	for i, line := range lines {
		trimmed := strings.TrimRight(line, "\r")
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			out[i] = line
			continue
		}
		out[i] = line + uriSuffix(trimmed, q)
	}
	return []byte(strings.Join(out, "\n"))
}

// uriSuffix returns the string that must be appended to uri to attach query q.
// A URI that already contains '?' gets '&'; one without gets '?'.
func uriSuffix(uri, q string) string {
	if strings.Contains(uri, "?") {
		return "&" + q
	}
	return "?" + q
}

// --- registry.Adapter ------------------------------------------------------

// ModuleInfo implements registry.Adapter.
func (a *Adapter) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{
		Name: "hls", Version: Version, Type: registry.TAdapter,
		MinKernel: "0.1.0", Priority: 100, Dir: "adapters/hls",
	}
}

// Schemes implements registry.Adapter.
func (a *Adapter) Schemes() []string { return []string{"http", "https"} }

// SupportsScheme implements registry.Adapter.
func (a *Adapter) SupportsScheme(scheme string) bool {
	return scheme == "http" || scheme == "https"
}

// CanPublish implements registry.Adapter. HLS is a pull protocol with no
// upstream direction.
func (a *Adapter) CanPublish() bool { return false }

// CanPlay implements registry.Adapter.
func (a *Adapter) CanPlay() bool { return true }

func init() { registry.Register(&Adapter{}) }

// Adapter is the HLS registry adapter, one instance per session.
type Adapter struct {
	remote string
	srv    *Server
}

// Play implements registry.Adapter.
//
// The subscription the kernel hands back becomes the feed's source, so the
// first subscriber for a path starts the feed and later ones find it already
// running. Splitting the two cases inside ensureFeed is what keeps the feed
// running exactly once per path rather than once per player.
func (a *Adapter) Play(ctx context.Context, s registry.PlaySession) (registry.Sink, error) {
	srv := a.srv
	if srv == nil {
		return nil, errors.New("hls: no server")
	}
	sub, err := s.Subscribe(ctx)
	if err != nil {
		return nil, err
	}
	// The track table is captured here, not inside ensureFeed, because the
	// session the kernel hands over is only valid for the duration of this call
	// and ensureFeed returns before the request that started it has finished.
	trks := s.Tracks()
	if _, err := srv.ensureFeed(s.Request().Path, trks, sub); err != nil {
		sub.Cancel()
		return nil, err
	}

	// The sink observes the feed rather than owning it: the feed is the only
	// thing that can decide this path's segments have stopped advancing, and
	// several players of one path must share that one decision.
	sink := adapters.NewSession(a.remote, nil)
	sink.SetSub(sub)
	go func() {
		<-srv.feedDone(s.Request().Path)
		sink.End(nil)
	}()
	return sink, nil
}

// Publish implements registry.Adapter.
func (a *Adapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("hls: publishing is not supported")
}

// --- muxer and feed management --------------------------------------------

// ensureFeed returns the path's muxer, building one from trks and sub if one
// does not exist yet. It is the single place a muxer comes from, which is what
// keeps ServeHTTP and the registry path from racing to build two.
//
// trks arrives as an argument rather than being read off sub because the
// subscription's own Tracks is deliberately empty: the kernel does not expose a
// path's track table through a subscription. A muxer built from it has no
// tracks, which is what every HLS request failed with.
//
// A feed that already exists is returned unchanged rather than rebuilt. This is
// the case that two concurrent requests exercise, and tearing the muxer down on
// it would cancel a subscription someone else is still reading, which empties
// the segment table for every player already attached.
func (s *Server) ensureFeed(name string, trks []*stream.Track, sub stream.Subscription) (*muxEntry, error) {
	if e, _, err := s.takeover(name, sub); err != nil {
		return nil, err
	} else if e != nil {
		return e, nil
	}
	return s.build(name, trks, sub)
}

// takeover claims a subscription for a path that has no feed yet.
//
// It returns the feed that already exists when one is running. The caller must
// keep that feed's muxer, which is the case that matters: a player that loses a
// race to another player must be served the same stream, not its own new one.
// Returning a nil muxer here used to make every losing request read from the
// winner's subscription, which no one drained, and the path's ring filled
// until the heartbeat sweep tore the feed down under the still-waiting
// requests.
//
// It returns a nil subscription when one already exists, so the caller does not
// open a ring it never reads from.
func (s *Server) takeover(name string, sub stream.Subscription) (*muxEntry, stream.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if e, ok := s.mux[name]; ok {
		if sub != nil {
			sub.Cancel()
		}
		return e, nil, nil
	}
	return nil, sub, nil
}

// build creates a muxer for a path and starts its feed.
func (s *Server) build(name string, trks []*stream.Track, sub stream.Subscription) (*muxEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if e, ok := s.mux[name]; ok {
		if sub != nil {
			sub.Cancel()
		}
		return e, nil
	}
	if sub == nil {
		return nil, errors.New("hls: no subscription for path")
	}

	vt, at, sps, pps, err := toHLS(trks)
	if err != nil {
		sub.Cancel()
		return nil, err
	}
	muxer, err := s.newMuxer(vt, at)
	if err != nil {
		sub.Cancel()
		return nil, err
	}
	e := &muxEntry{muxer: muxer, vt: vt, at: at, sps: sps, pps: pps}
	if err := e.muxer.Start(); err != nil {
		sub.Cancel()
		return nil, fmt.Errorf("hls: muxer start: %w", err)
	}
	s.mux[name] = e

	fctx, fcancel := context.WithCancel(s.ctx)
	ch := make(chan struct{})
	s.feeds[name] = &feed{cancel: fcancel, done: ch}
	go func() {
		defer close(ch)
		if err := drive(fctx, e, sub); err != nil {
			// The muxer is closed here, so the playlist URL starts returning 500
			// with an empty body and no trace anywhere in the server log. Without
			// this line the operator sees a dead stream and nothing that says why.
			log.Printf("hls: feed for path %q stopped: %v", name, err)
			s.teardown(name)
		}
	}()
	return e, nil
}

func (s *Server) feedDone(name string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f, ok := s.feeds[name]; ok {
		return f.done
	}
	ch := make(chan struct{})
	close(ch)
	return ch
}

// teardown drops a path's muxer and feed, releasing the muxer's segment storage.
func (s *Server) teardown(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f, ok := s.feeds[name]; ok {
		f.cancel()
		delete(s.feeds, name)
	}
	if e, ok := s.mux[name]; ok {
		e.muxer.Close()
		delete(s.mux, name)
	}
}

// newMuxer builds one muxer for a path.
//
// The variant is set explicitly because gohlslib defaults to Low-Latency HLS,
// which rejects a SegmentCount below seven at Start. QuickMedia serves classic
// HLS: it does not emit partial segments, and a muxer that refuses to start
// over a configuration this adapter never asked for would make every request a
// 404 with no way to diagnose it from the server side.
func (s *Server) newMuxer(vt, at *gohlslib.Track) (*gohlslib.Muxer, error) {
	tracks := make([]*gohlslib.Track, 0, 2)
	if vt != nil {
		tracks = append(tracks, vt)
	}
	if at != nil {
		tracks = append(tracks, at)
	}
	variant := gohlslib.MuxerVariantMPEGTS
	var partDur time.Duration
	if s.lowLatency {
		variant = gohlslib.MuxerVariantLowLatency
		partDur = 200 * time.Millisecond
	} else if s.fmp4 {
		variant = gohlslib.MuxerVariantFMP4
	}
	if variant == gohlslib.MuxerVariantMPEGTS {
		for _, t := range tracks {
			if !t.Codec.IsVideo() {
				continue
			}
			// The muxer's MPEG-TS variant refuses H.265, HEVC and AV1 because
			// MPEG-TS has no room for their parameter sets: it derives them from
			// the codec object at Start, and both H.265 and AV1 put theirs
			// in-band. Rather than let the library's bare error reach the player,
			// fail fast here with a pointer at the working form. Low-Latency wins
			// over FMP4 when both are set, so the suggestion follows that order.
			if _, ok := t.Codec.(*codecs.H264); !ok {
				suggestion := "-fmp4hls"
				if s.lowLatency {
					suggestion = "-llhls"
				}
				return nil, fmt.Errorf(
					"hls: the MPEG-TS variant of HLS supports H.264 video only; %s is not supported by it, use %s (fMP4/CMAF) for H.265, HEVC or AV1",
					codecName(t.Codec), suggestion)
			}
		}
	}
	return &gohlslib.Muxer{
		Tracks:             tracks,
		Variant:            variant,
		SegmentCount:       s.segCount,
		SegmentMinDuration: s.segDur,
		PartMinDuration:    partDur,
		Directory:          s.dir,
	}, nil
}

// codecName reports a codec's name for an error message, so an operator sees
// "h265" rather than a pointer to a library struct.
func codecName(c codecs.Codec) string {
	switch c.(type) {
	case *codecs.H264:
		return "h264"
	case *codecs.H265:
		return "h265"
	case *codecs.AV1:
		return "av1"
	case *codecs.MPEG4Audio:
		return "aac"
	default:
		return "an unknown codec"
	}
}

// pathOf returns the stream path from request URL p.
//
// Unlike DASH and HTTP-FLV, an older implementation returned only the first
// segment of the URL and then expected manager path keys to be single tokens.
// That does not work in a tree-shaped manager where streams live at
// "live/stream1", "vod/ch2/hd", etc. This version joins every segment except
// the last (which is the resource — index.m3u8, segment001.ts, or a bare path
// that defaults to index.m3u8). So "/live/stream1/index.m3u8" resolves to
// "live/stream1" and "/a/b/c.ts" resolves to "a/b".
func pathOf(p string) (string, error) {
	p = strings.TrimPrefix(p, "/")
	p = strings.TrimSuffix(p, "/")
	if p == "" {
		return "", errors.New("hls: empty path")
	}
	parts := strings.Split(p, "/")
	if len(parts) == 1 {
		// Single-segment URL — no path portion to strip. The manager key really
		// is that one segment. "/" and "" both fail the TrimSuffix above.
		if parts[0] == "" {
			return "", errors.New("hls: empty path")
		}
		return parts[0], nil
	}
	return strings.Join(parts[:len(parts)-1], "/"), nil
}

// ensureFeedFromPath claims a subscription directly and starts the feed.
//
// The track table is resolved through the path here because there is no
// PublishSession or PlaySession on the request path: an HTTP GET is all the
// adapter gets. The path's own table is the same source the registry path uses,
// so both entry points agree on what a muxer is built from.
func (s *Server) ensureFeedFromPath(name string) (*muxEntry, error) {
	sub, err := s.mgr.Subscribe(s.ctx, name, 0)
	if err != nil {
		return nil, err
	}
	return s.build(name, s.tracksForPath(name), sub)
}

// tracksForPath returns a path's track table, or nil when the path does not
// exist or has no publisher yet.
func (s *Server) tracksForPath(name string) []*stream.Track {
	for _, st := range s.mgr.Paths() {
		if st.Name == name {
			return st.Tracks
		}
	}
	return nil
}

// drive reads units from the subscription and feeds the muxer until the
// publisher is gone or the feed context ends. It runs exactly once per path.
//
// It reports the read error rather than swallowing it: the caller tears the
// muxer down on any non-nil return, and rebuilding it on a transient failure
// makes every player see a feed that never advances.
func drive(ctx context.Context, e *muxEntry, sub stream.Subscription) error {
	if sub == nil {
		return nil
	}
	var anchor time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		u, err := sub.ReadUnit(ctx)
		if err != nil {
			return err
		}
		if anchor.IsZero() {
			if !u.PTS.IsZero() {
				anchor = u.PTS
			} else {
				anchor = time.Now().UTC()
			}
		}
		err = writeHLS(e, anchor, u)
		// Release runs before the write, never as a defer: a defer in a loop
		// body runs at return, which would pin every payload buffer for the
		// life of the feed.
		u.Release()
		if err != nil {
			return err
		}
	}
}

// writeHLS feeds one unit to the muxer.
//
// The kernel carries AVCC-length-prefixed access units, the storage form, and
// HLS wants one slice per NAL body. The split is mechanical and the container
// layer already does it, so it is reused rather than re-implemented.
//
// Every slice handed to the muxer is a copy. The NAL slices produced by
// ParseAU are views into the unit's payload, and that payload goes back to the
// pool on the very next line. gohlslib holds the payloads it was given and
// reads them from its own goroutine when it rotates a segment, so handing it a
// view would let it read a buffer that had been reissued to another subscriber.
func writeHLS(e *muxEntry, anchor time.Time, u *stream.Unit) error {
	ntp := time.Now().UTC()
	switch u.Codec {
	case codecAAC:
		if e.at == nil {
			return errors.New("hls: no audio track")
		}
		return e.muxer.WriteMPEG4Audio(e.at, ntp, ptsInTicks(u.PTS, anchor, e.at.ClockRate),
			[][]byte{copyBytes(u.Payload)})
	case codecH264:
		if e.vt == nil {
			return errors.New("hls: no video track")
		}
		pts := ptsInTicks(u.PTS, anchor, e.vt.ClockRate)
		var au [][]byte
		for _, n := range container.ParseAU(u.Payload) {
			au = append(au, copyBytes(n.Data))
		}
		if len(au) == 0 {
			return nil
		}
		if container.IsConfigOnly(u.Payload) {
			// A parameter-only access unit carries no picture. gohlslib keeps the
			// SPS and PPS from it, which is what later frames need, and emits
			// nothing until a random access frame arrives. Sending them early
			// costs one frame and saves the whole stream from being undecodable.
			return e.muxer.WriteH264(e.vt, ntp, pts, au)
		}
		// HLS keeps the parameter sets in the bitstream, so the first access
		// unit a player can start from has to carry them. A publisher that sent
		// them out of band in the SDP, which is the normal case, never puts them
		// in a frame, and a segment without an SPS is one a decoder refuses
		// without a log line anywhere.
		//
		// The target is the first access unit that holds an IDR, not the first
		// unit at all. The muxer skips non-IDR frames until it has seen one and
		// only then starts building segments, so an SPS prepended to an earlier
		// frame is thrown away with it. Injecting into a non-IDR unit would also
		// mark the parameter sets as sent and leave every later IDR without them.
		if e.sps != nil && e.pps != nil && !e.paramsSent && hasRandomAccess(au) {
			au = prependConfigNals(au, e.sps, e.pps)
			e.paramsSent = true
		}
		return e.muxer.WriteH264(e.vt, ntp, pts, au)
	case codecH265:
		if e.vt == nil {
			return errors.New("hls: no video track")
		}
		pts := ptsInTicks(u.PTS, anchor, e.vt.ClockRate)
		var au [][]byte
		for _, n := range container.ParseAU(u.Payload) {
			au = append(au, copyBytes(n.Data))
		}
		if len(au) == 0 {
			return nil
		}
		// H.265 carries its parameter sets in the bitstream exactly like H.264,
		// but the muxer's MPEG-TS variant refuses the codec outright. The FMP4 and
		// LL-HLS variants accept it, and both derive the hvcC box from the VPS/SPS
		// that arrive in the first random-access unit.
		return e.muxer.WriteH265(e.vt, ntp, pts, au)
	case codecAV1:
		if e.vt == nil {
			return errors.New("hls: no video track")
		}
		pts := ptsInTicks(u.PTS, anchor, e.vt.ClockRate)
		var obus [][]byte
		for _, n := range container.ParseAU(u.Payload) {
			obus = append(obus, copyBytes(n.Data))
		}
		if len(obus) == 0 {
			return nil
		}
		return e.muxer.WriteAV1(e.vt, ntp, pts, obus)
	default:
		return fmt.Errorf("hls: unsupported codec %s", u.Codec)
	}
}

// ptsInTicks converts the kernel's wall-clock PTS to the ticks the muxer counts
// in.
//
// The muxer expects PTS in its own clock rate, which is 90 kHz for video and the
// sample rate for audio, and it converts back with that same rate to work out a
// segment's duration. Handing it nanoseconds makes the conversion right by a
// factor of 90000, so a 100 millisecond frame is read as 11.111 seconds and the
// playlist advertises a target duration 90 times the true one: clients then
// buffer a whole playlist ahead of the live edge.
//
// Rounding rather than truncating keeps two consecutive frames distinct at a
// high clock rate. Truncating 40 milliseconds at 44.1 kHz gives 1764 ticks for
// every one of them, which is still wrong but in a way a duration check would
// not catch.
func ptsInTicks(pts, anchor time.Time, clockRate int) int64 {
	if clockRate == 0 {
		return 0
	}
	d := pts.Sub(anchor)
	if d < 0 {
		d = 0
	}
	if clockRate == 1_000_000_000 {
		return d.Nanoseconds()
	}
	return int64(d) * int64(clockRate) / int64(time.Second)
}

// hasRandomAccess reports whether an access unit holds a picture the muxer will
// accept as a segment start. The check is an IDR and not any key picture because
// that is what the muxer itself tests: anything else would inject the parameter
// sets into a frame the muxer drops, and mark them as sent.
func hasRandomAccess(au [][]byte) bool {
	for _, n := range au {
		if len(n) > 0 && n[0]&0x1F == container.NalIDR {
			return true
		}
	}
	return false
}

// prependConfigNals puts a parameter set ahead of the access unit when the unit
// does not already start with one.
func prependConfigNals(au [][]byte, sps, pps []byte) [][]byte {
	if len(au) == 0 || au[0][0]&0x1F == container.NalSPS {
		return au
	}
	return append([][]byte{append([]byte(nil), sps...), append([]byte(nil), pps...)}, au...)
}

// copyBytes returns a copy of b, or b itself when there is nothing to copy.
func copyBytes(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

// --- track mapping ---------------------------------------------------------

// toHLS maps a subscription's track table to gohlslib tracks. The SPS and PPS
// come back alongside the video track because the muxer needs both uses of the
// same bytes: in the codec declaration and in the bitstream.
func toHLS(trks []*stream.Track) (vt, at *gohlslib.Track, sps, pps []byte, err error) {
	for _, t := range trks {
		p := t.Params
		switch t.Codec {
		case codecH264:
			sps, err = hex.DecodeString(p["sps"])
			if err != nil || len(sps) == 0 {
				return nil, nil, nil, nil, fmt.Errorf("hls: h264 track missing sps: %w", err)
			}
			pps, err = hex.DecodeString(p["pps"])
			if err != nil || len(pps) == 0 {
				return nil, nil, nil, nil, fmt.Errorf("hls: h264 track missing pps: %w", err)
			}
			vt = &gohlslib.Track{
				Codec:     &codecs.H264{SPS: sps, PPS: pps},
				ClockRate: videoClockRate,
			}
		case codecH265:
			vps, err := hex.DecodeString(p["vps"])
			if err != nil || len(vps) == 0 {
				return nil, nil, nil, nil, fmt.Errorf("hls: h265 track missing vps: %w", err)
			}
			sps, err := hex.DecodeString(p["sps"])
			if err != nil || len(sps) == 0 {
				return nil, nil, nil, nil, fmt.Errorf("hls: h265 track missing sps: %w", err)
			}
			pps, err := hex.DecodeString(p["pps"])
			if err != nil || len(pps) == 0 {
				return nil, nil, nil, nil, fmt.Errorf("hls: h265 track missing pps: %w", err)
			}
			vt = &gohlslib.Track{
				Codec:     &codecs.H265{VPS: vps, SPS: sps, PPS: pps},
				ClockRate: videoClockRate,
			}
		case codecAV1:
			// AV1 is self-describing: its sequence header travels in-band, so the
			// codec object needs no parameters. Only the FMP4 and LL-HLS variants
			// accept it, matching the muxer's own constraints.
			vt = &gohlslib.Track{
				Codec:     &codecs.AV1{},
				ClockRate: videoClockRate,
			}
		case codecAAC:
			rate, _ := strconv.Atoi(p["sampleRate"])
			ch, _ := strconv.Atoi(p["numberOfChannels"])
			if rate == 0 {
				err = errors.New("hls: aac track missing sampleRate")
				return
			}
			at = &gohlslib.Track{
				Codec: &codecs.MPEG4Audio{Config: mpeg4audio.AudioSpecificConfig{
					Type:          mpeg4audio.ObjectTypeAACLC,
					SampleRate:    rate,
					ChannelConfig: uint8(ch),
				}},
				ClockRate: rate,
			}
		default:
			// Refusing rather than dropping the track is deliberate: a stream
			// missing one codec plays back as video with no audio, which looks
			// to the viewer like a working feed with a broken source.
			err = fmt.Errorf("hls: unsupported codec %s", t.Codec)
			return
		}
	}
	if vt == nil && at == nil {
		err = errors.New("hls: path has no tracks")
		return
	}
	return
}
