// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// RIST server and client transports.
//
// The server binds a UDP port and demultiplexes incoming RTP into per-remote
// sessions. Each session reassembles the MPEG-TS transport stream and
// publishes it into the kernel path manager; on the play side it subscribes to
// a path, muxes to MPEG-TS, packetises into RTP, and retransmits on Generic
// NACK. Sessions report lifecycle through the state machine and the management
// hook.
package rist

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/yejinlei/quickmedia/adapters"
	"github.com/yejinlei/quickmedia/adapters/mpegts"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
	"github.com/yejinlei/quickmedia/observability/trace"
)

// ServerConfig configures a RIST listener.
type ServerConfig struct {
	// Addr is the UDP listen address (e.g. ":9710").
	Addr string
	// PublishPath is the kernel path an incoming RIST session publishes under.
	// RIST carries no stream identifier in its data plane, so a listener serves
	// one publish path; run several listeners for several paths.
	PublishPath string
	// AuthFunc gates publish/play by mode, path, remote address and token. It
	// is called once per new remote before the session is admitted.
	AuthFunc func(mode, pathName, remoteAddr, token string) bool
	// OnStatus, when set, is notified with a session snapshot whenever a
	// session changes state. It is the management-plane hook.
	OnStatus func(SessionStatus)
}

// Server is a RIST UDP listener.
type Server struct {
	conn     *net.UDPConn
	cancel   context.CancelFunc
	ctx      context.Context
	mgr      *path.Manager
	cfg      ServerConfig
	mu       sync.Mutex
	sessions map[string]*Session
	wg       sync.WaitGroup
	closed   bool
}

// StartServer binds a RIST UDP listener and starts accepting.
func StartServer(ctx context.Context, mgr *path.Manager, cfg ServerConfig) (*Server, error) {
	uaddr, err := net.ResolveUDPAddr("udp", cfg.Addr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp", uaddr)
	if err != nil {
		return nil, err
	}
	sctx, cancel := context.WithCancel(ctx)
	s := &Server{
		conn:     conn,
		cancel:   cancel,
		ctx:      sctx,
		mgr:      mgr,
		cfg:      cfg,
		sessions: make(map[string]*Session),
	}
	s.wg.Add(1)
	go s.readLoop()
	return s, nil
}

// Addr returns the bound UDP address.
func (s *Server) Addr() string { return s.conn.LocalAddr().String() }

// Close stops the listener and closes all sessions.
func (s *Server) Close() error {
	s.cancel()
	s.mu.Lock()
	s.closed = true
	for _, sess := range s.sessions {
		sess.Close()
	}
	s.sessions = make(map[string]*Session)
	s.mu.Unlock()
	_ = s.conn.Close()
	s.wg.Wait()
	return nil
}

// Stats returns a management-plane snapshot of all sessions.
func (s *Server) Stats() []SessionStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SessionStatus, 0, len(s.sessions))
	for _, sess := range s.sessions {
		out = append(out, sess.Status())
	}
	return out
}

func (s *Server) readLoop() {
	defer s.wg.Done()
	buf := make([]byte, 2048)
	for {
		_ = s.conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, remote, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			if s.ctx.Err() != nil {
				return
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return
		}
		datagram := append([]byte(nil), buf[:n]...)
		s.handleDatagram(remote, datagram)
	}
}

func (s *Server) handleDatagram(remote *net.UDPAddr, datagram []byte) {
	s.mu.Lock()
	sess := s.sessions[remote.String()]
	if sess == nil {
		sess = NewSession(remote.String(), Lifecycle{
			OnStateChange: s.onStateChange,
			OnRecovered:   s.onRecovered,
		}, nil)
		s.sessions[remote.String()] = sess
	}
	s.mu.Unlock()

	if len(datagram) >= 2 && datagram[0]>>6 != 2 {
		// RTCP / control: serve Generic NACK retransmission.
		s.handleRTCP(sess, datagram)
		return
	}
	first := sess.State() == StateConnecting
	n, err := sess.FeedRTP(datagram)
	if err != nil || n < 0 {
		return
	}
	sess.MarkActive()
	// On the first media datagram for a remote, admit it and start publishing
	// its reassembled TS stream under the configured path.
	if first {
		if s.cfg.PublishPath != "" {
			if s.cfg.AuthFunc == nil || s.cfg.AuthFunc("publish", s.cfg.PublishPath, remote.String(), "") {
				// One request id per RIST remote. The session has no stream id
				// to hang a name on, so the id is the only stable handle across
				// the session's life.
				ctx := trace.WithID(s.ctx, trace.NewID())
				trace.L(ctx).Info("rist session",
					"path", s.cfg.PublishPath, "remote", remote.String())
				s.handlePublish(ctx, remote.String(), s.cfg.PublishPath)
			}
		}
	}
}

func (s *Server) onStateChange(remote string, state SessionState) {
	if s.cfg.OnStatus != nil {
		s.mu.Lock()
		sess := s.sessions[remote]
		s.mu.Unlock()
		if sess != nil {
			s.cfg.OnStatus(sess.Status())
		}
	}
}

func (s *Server) onRecovered(remote string, seq uint16) {
	if s.cfg.OnStatus != nil {
		s.mu.Lock()
		sess := s.sessions[remote]
		s.mu.Unlock()
		if sess != nil {
			s.cfg.OnStatus(sess.Status())
		}
	}
}

// handleRTCP processes RTCP feedback: a Generic NACK requests retransmission
// of one or more RTP packets the session has already sent.
func (s *Server) handleRTCP(sess *Session, datagram []byte) {
	if len(datagram) < 12 || datagram[1] != 205 {
		return
	}
	for off := 12; off+4 <= len(datagram); off += 4 {
		seq := binary.BigEndian.Uint16(datagram[off : off+2])
		if pkt, ok := sess.Retransmit(seq); ok {
			if addr := sessRemoteAddr(sess); addr != nil {
				_, _ = s.conn.WriteToUDP(pkt, addr)
			}
		}
	}
}

func sessRemoteAddr(sess *Session) *net.UDPAddr {
	addr, err := net.ResolveUDPAddr("udp", sess.remote)
	if err != nil {
		return nil
	}
	return addr
}

// --- Publish bridge ---------------------------------------------------------

// ristPubAdapter publishes a TS stream into the kernel under a path.
type ristPubAdapter struct {
	tracks []*stream.Track
	remote string
	writer stream.StreamWriter
}

func (a *ristPubAdapter) ModuleInfo() registry.ModuleInfo { return (&Adapter{}).ModuleInfo() }
func (a *ristPubAdapter) Schemes() []string               { return (&Adapter{}).Schemes() }
func (a *ristPubAdapter) SupportsScheme(s string) bool    { return (&Adapter{}).SupportsScheme(s) }
func (a *ristPubAdapter) CanPublish() bool                { return true }
func (a *ristPubAdapter) CanPlay() bool                   { return false }
func (a *ristPubAdapter) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, errors.New("rist: publish-only helper")
}
func (a *ristPubAdapter) Publish(ctx context.Context, s registry.PublishSession) (registry.Source, error) {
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

// ristPlayAdapter subscribes to a kernel path and muxes to RIST RTP.
type ristPlayAdapter struct {
	remote string
	conn   *net.UDPConn
	sess   *Session
}

func (a *ristPlayAdapter) ModuleInfo() registry.ModuleInfo { return (&Adapter{}).ModuleInfo() }
func (a *ristPlayAdapter) Schemes() []string               { return (&Adapter{}).Schemes() }
func (a *ristPlayAdapter) SupportsScheme(s string) bool    { return (&Adapter{}).SupportsScheme(s) }
func (a *ristPlayAdapter) CanPublish() bool                { return false }
func (a *ristPlayAdapter) CanPlay() bool                   { return true }
func (a *ristPlayAdapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("rist: play-only helper")
}
func (a *ristPlayAdapter) Play(ctx context.Context, s registry.PlaySession) (registry.Sink, error) {
	sub, err := s.Subscribe(ctx)
	if err != nil {
		return nil, err
	}
	sink := adapters.NewSession(a.remote, nil)
	sink.SetSub(sub)
	defer sink.End(nil)

	mux := mpegts.NewMuxer(func(chunk []byte) error {
		return a.sendTS(chunk)
	})
	mux.InitFromTracks(s.Tracks())

	for {
		select {
		case <-ctx.Done():
			_ = mux.Flush()
			sink.End(ctx.Err())
			return sink, ctx.Err()
		default:
		}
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

// sendTS packetises a TS chunk into RTP and sends it, remembering it for NACK.
func (a *ristPlayAdapter) sendTS(chunk []byte) error {
	var seq uint16
	var ts uint32
	now := time.Now()
	ts = uint32(now.UnixNano()/1e6) & 0xFFFFFFFF
	for len(chunk) >= tsPacketSize {
		n := len(chunk)
		if n > tspktsPerRTP*tsPacketSize {
			n = tspktsPerRTP * tsPacketSize
		}
		n -= n % tsPacketSize
		pkt, err := PackRTP(seq, ts, chunk[:n], false)
		if err != nil {
			return err
		}
		a.sess.RememberOut(seq, pkt)
		seq++
		if addr := sessRemoteAddr(a.sess); addr != nil {
			if _, werr := a.conn.WriteToUDP(pkt, addr); werr != nil {
				return werr
			}
		}
		chunk = chunk[n:]
	}
	return nil
}

// handlePublish runs one RIST publish session: reassembled TS bytes are fed to
// a demuxer that publishes into the kernel under pathName.
func (s *Server) handlePublish(ctx context.Context, remote string, pathName string) {
	var (
		w   stream.StreamWriter
		src *adapters.Session
	)
	demux := mpegts.NewDemuxer(
		func(tracks []*stream.Track) error {
			pub := &ristPubAdapter{tracks: tracks, remote: remote}
			so, err := s.mgr.Publish(ctx, pub, registry.SinkRequest{
				Path:   pathName,
				Remote: remote,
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
	s.mu.Lock()
	sess := s.sessions[remote]
	s.mu.Unlock()
	if sess == nil {
		return
	}
	// Wire the reassembled TS stream into the demuxer.
	sess.SetOnPacket(func(tsBytes []byte) {
		_ = demux.Feed(tsBytes)
	})
	go func() {
		<-s.ctx.Done()
		_ = demux.Flush()
		if src != nil {
			src.End(nil)
		}
	}()
}
