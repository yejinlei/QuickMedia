// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package srt implements the SRT (Secure Reliable Transport) protocol adapter
// for broadcast/weak-network ingest and egress, carrying MPEG-TS over SRT with
// ARQ/NAK recovery and optional passphrase encryption.
package srt

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	gosrt "github.com/datarhei/gosrt"

	"github.com/yejinlei/quickmedia/adapters"
	"github.com/yejinlei/quickmedia/adapters/mpegts"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
	"github.com/yejinlei/quickmedia/observability/trace"
)

// Version is this module's version.
const Version = "0.1.0"

func init() {
	registry.Register(&Adapter{})
}

// Adapter implements registry.Adapter for SRT.
type Adapter struct{}

// ModuleInfo implements registry.Adapter.
func (a *Adapter) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{
		Name: "srt", Version: Version, Type: registry.TAdapter,
		MinKernel: "0.1.0", Priority: 100, Dir: "adapters/srt",
	}
}

// Schemes implements registry.Adapter.
func (a *Adapter) Schemes() []string { return []string{"srt"} }

// SupportsScheme implements registry.Adapter.
func (a *Adapter) SupportsScheme(scheme string) bool { return scheme == "srt" }

// CanPublish implements registry.Adapter.
func (a *Adapter) CanPublish() bool { return true }

// CanPlay implements registry.Adapter.
func (a *Adapter) CanPlay() bool { return true }

// Publish implements registry.Adapter.
func (a *Adapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("srt: use Server for SRT ingest")
}

// Play implements registry.Adapter.
func (a *Adapter) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, errors.New("srt: use Server for SRT egress")
}

// ServerConfig configures an SRT listener server.
type ServerConfig struct {
	Addr       string
	Latency    time.Duration
	Passphrase string
	// AuthFunc optionally validates incoming SRT publish/play connections.
	// Return false to reject the connection with REJ_BADSECRET.
	AuthFunc func(mode, pathName, remoteAddr, token string) bool
}

// Stats reports live SRT transport telemetry.
type Stats struct {
	ActiveSessions int64 `json:"active_sessions"`
	Rejected       int64 `json:"rejected"`
}

// Server accepts SRT publish and play connections and bridges them to a kernel
// path.Manager via MPEG-TS.
type Server struct {
	mgr      *path.Manager
	ln       gosrt.Listener
	addr     string
	authFunc func(mode, pathName, remoteAddr, token string) bool
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup

	mu       sync.Mutex
	active   int64
	rejected int64
}

// StartServer binds an SRT listener and starts accepting connections.
func StartServer(ctx context.Context, mgr *path.Manager, cfg ServerConfig) (*Server, error) {
	scfg := gosrt.DefaultConfig()
	if cfg.Latency > 0 {
		scfg.Latency = cfg.Latency
	} else {
		scfg.Latency = 120 * time.Millisecond
	}
	if cfg.Passphrase != "" {
		scfg.Passphrase = cfg.Passphrase
	}
	ln, err := gosrt.Listen("srt", cfg.Addr, scfg)
	if err != nil {
		return nil, err
	}
	sctx, cancel := context.WithCancel(ctx)
	s := &Server{
		mgr:      mgr,
		ln:       ln,
		addr:     ln.Addr().String(),
		authFunc: cfg.AuthFunc,
		ctx:      sctx,
		cancel:   cancel,
	}
	s.wg.Add(1)
	go s.acceptLoop()
	return s, nil
}

// Stats returns live SRT session counters.
func (s *Server) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{ActiveSessions: s.active, Rejected: s.rejected}
}

// Addr returns the bound UDP address of the SRT listener.
func (s *Server) Addr() string { return s.addr }

// Close stops accepting new connections and waits for active sessions to exit.
func (s *Server) Close() error {
	s.cancel()
	s.ln.Close()
	s.wg.Wait()
	return nil
}

func (s *Server) acceptLoop() {
	defer s.wg.Done()
	for {
		req, err := s.ln.Accept2()
		if err != nil {
			if s.ctx.Err() != nil {
				return
			}
			continue
		}
		mode, pathName := parseStreamID(req.StreamId())
		if pathName == "" {
			s.mu.Lock()
			s.rejected++
			s.mu.Unlock()
			req.Reject(gosrt.REJ_BADSECRET)
			continue
		}
		if s.authFunc != nil && !s.authFunc(mode, pathName, req.RemoteAddr().String(), extractSRTToken(req.StreamId())) {
			s.mu.Lock()
			s.rejected++
			s.mu.Unlock()
			req.Reject(gosrt.REJ_BADSECRET)
			continue
		}
		conn, err := req.Accept()
		if err != nil {
			continue
		}
		s.mu.Lock()
		s.active++
		s.mu.Unlock()
		s.wg.Add(1)
		go func(c gosrt.Conn, m, p string) {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				s.active--
				s.mu.Unlock()
				c.Close()
			}()
			// One request id per SRT session. SRT is otherwise the quietest of
			// the ingest protocols, so the id is the only handle an operator has
			// on a session that publishes and then goes silent.
			ctx := trace.WithID(context.Background(), trace.NewID())
			trace.L(ctx).Info("srt session",
				"mode", m, "path", p, "remote", c.RemoteAddr().String())
			var closeErr error
			if m == "publish" {
				s.handlePublish(ctx, c, p)
			} else {
				s.handlePlay(ctx, c, p)
			}
			closeErr = c.Close()
			trace.L(ctx).Info("srt session ended",
				"mode", m, "path", p, "remote", c.RemoteAddr().String(),
				"err", closeErr)
		}(conn, mode, pathName)
	}
}

func (s *Server) handlePublish(ctx context.Context, conn gosrt.Conn, pathName string) {
	var (
		w   stream.StreamWriter
		src *adapters.Session
	)
	demux := mpegts.NewDemuxer(
		func(tracks []*stream.Track) error {
			pub := &srtPubAdapter{tracks: tracks, remote: conn.RemoteAddr().String()}
			so, err := s.mgr.Publish(ctx, pub, registry.SinkRequest{
				Path:   pathName,
				Remote: conn.RemoteAddr().String(),
			})
			if err != nil {
				return err
			}
			w = pub.writer
			src, _ = so.(*adapters.Session)
			return nil
		},
		func(u *stream.Unit) error {
			if w == nil {
				u.Release()
				return nil
			}
			return w.WriteUnit(u)
		},
	)
	defer func() {
		_ = demux.Flush()
		if src != nil {
			src.End(nil)
		}
	}()

	buf := make([]byte, 4096)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return
		}
		if n > 0 {
			if err := demux.Feed(buf[:n]); err != nil {
				return
			}
		}
	}
}

func (s *Server) handlePlay(ctx context.Context, conn gosrt.Conn, pathName string) {
	play := &srtPlayAdapter{conn: conn, remote: conn.RemoteAddr().String()}
	_, _ = s.mgr.Play(ctx, play, registry.SrcRequest{
		Path:             pathName,
		Remote:           conn.RemoteAddr().String(),
		SubscribeTimeout: 5 * time.Second,
	})
}

// extractSRTToken extracts an optional token from SRT streamid
// (e.g. "#!::r=live/a,m=publish,t=secret" or "publish:live/a?token=secret").
func extractSRTToken(sid string) string {
	if strings.HasPrefix(sid, "#!::") {
		for _, part := range strings.Split(strings.TrimPrefix(sid, "#!::"), ",") {
			kv := strings.SplitN(part, "=", 2)
			if len(kv) == 2 && (kv[0] == "t" || kv[0] == "token") {
				return strings.TrimSpace(kv[1])
			}
		}
	}
	if idx := strings.Index(sid, "token="); idx >= 0 {
		tok := sid[idx+len("token="):]
		if amp := strings.IndexByte(tok, '&'); amp >= 0 {
			tok = tok[:amp]
		}
		return strings.TrimSpace(tok)
	}
	return ""
}

// DialPull connects as an SRT Caller to remoteAddr and ingests its MPEG-TS
// stream into mgr under localPath until ctx is cancelled.
func DialPull(ctx context.Context, mgr *path.Manager, remoteAddr, streamID, localPath string, latency time.Duration) error {
	return DialPullWithCallback(ctx, mgr, remoteAddr, streamID, localPath, latency, nil)
}

// DialPullWithCallback is DialPull plus an onConnected notification fired
// after the SRT handshake succeeds (before media parsing blocks).
func DialPullWithCallback(ctx context.Context, mgr *path.Manager, remoteAddr, streamID, localPath string, latency time.Duration, onConnected func()) error {
	cfg := gosrt.DefaultConfig()
	cfg.StreamId = streamID
	if latency > 0 {
		cfg.Latency = latency
	}
	conn, err := gosrt.Dial("srt", remoteAddr, cfg)
	if err != nil {
		return err
	}
	defer conn.Close()
	if onConnected != nil {
		onConnected()
	}
	go func() {
		<-ctx.Done()
		conn.Close()
	}()
	s := &Server{mgr: mgr, ctx: ctx}
	s.handlePublish(ctx, conn, localPath)
	return nil
}

// parseStreamID supports both simple ("publish:live/a", "read:live/a") and
// SRT Access Control ("#!::r=live/a,m=publish" / "#!::r=live/a,m=request")
// streamid conventions used by FFmpeg and OBS.
func parseStreamID(sid string) (mode, pathName string) {
	sid = strings.TrimSpace(sid)
	if sid == "" {
		return "read", ""
	}
	if strings.HasPrefix(sid, "#!::") {
		mode = "read"
		for _, part := range strings.Split(strings.TrimPrefix(sid, "#!::"), ",") {
			kv := strings.SplitN(part, "=", 2)
			if len(kv) != 2 {
				continue
			}
			switch kv[0] {
			case "r":
				pathName = strings.TrimPrefix(kv[1], "/")
			case "m":
				if kv[1] == "publish" {
					mode = "publish"
				} else {
					mode = "read"
				}
			}
		}
		return mode, pathName
	}
	if strings.HasPrefix(sid, "publish:") {
		return "publish", strings.TrimPrefix(strings.TrimPrefix(sid, "publish:"), "/")
	}
	if strings.HasPrefix(sid, "read:") {
		return "read", strings.TrimPrefix(strings.TrimPrefix(sid, "read:"), "/")
	}
	return "read", strings.TrimPrefix(sid, "/")
}

type srtPubAdapter struct {
	tracks []*stream.Track
	remote string
	writer stream.StreamWriter
}

func (a *srtPubAdapter) ModuleInfo() registry.ModuleInfo { return (&Adapter{}).ModuleInfo() }
func (a *srtPubAdapter) Schemes() []string               { return (&Adapter{}).Schemes() }
func (a *srtPubAdapter) SupportsScheme(s string) bool    { return (&Adapter{}).SupportsScheme(s) }
func (a *srtPubAdapter) CanPublish() bool                { return true }
func (a *srtPubAdapter) CanPlay() bool                   { return false }
func (a *srtPubAdapter) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, errors.New("srt: publish-only helper")
}
func (a *srtPubAdapter) Publish(ctx context.Context, s registry.PublishSession) (registry.Source, error) {
	w, err := s.Begin(a.tracks)
	if err != nil {
		return nil, err
	}
	a.writer = w
	src := adapters.NewSession(a.remote, nil)
	go func() {
		select {
		case <-ctx.Done():
			src.End(ctx.Err())
		case <-src.Done():
		}
	}()
	return src, nil
}

type srtPlayAdapter struct {
	conn   gosrt.Conn
	remote string
}

func (a *srtPlayAdapter) ModuleInfo() registry.ModuleInfo { return (&Adapter{}).ModuleInfo() }
func (a *srtPlayAdapter) Schemes() []string               { return (&Adapter{}).Schemes() }
func (a *srtPlayAdapter) SupportsScheme(s string) bool    { return (&Adapter{}).SupportsScheme(s) }
func (a *srtPlayAdapter) CanPublish() bool                { return false }
func (a *srtPlayAdapter) CanPlay() bool                   { return true }
func (a *srtPlayAdapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("srt: play-only helper")
}
func (a *srtPlayAdapter) Play(ctx context.Context, s registry.PlaySession) (registry.Sink, error) {
	sub, err := s.Subscribe(ctx)
	if err != nil {
		return nil, err
	}
	sink := adapters.NewSession(a.remote, nil)
	sink.SetSub(sub)
	defer sink.End(nil)

	mux := mpegts.NewMuxer(func(chunk []byte) error {
		_, werr := a.conn.Write(chunk)
		return werr
	})
	mux.InitFromTracks(s.Tracks())
	for {
		u, err := sub.ReadUnit(ctx)
		if err != nil {
			_ = mux.Flush()
			sink.End(err)
			return sink, err
		}
		if err := mux.WriteUnit(u); err != nil {
			u.Release()
			sink.End(err)
			return sink, err
		}
		_ = mux.Flush()
		u.Release()
	}
}
