// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package pull is the protocol-independent abstraction for pulling streams from
// an upstream source. The kernel never names a protocol: a concrete puller
// lives in the matching adapters package and registers itself here by URL
// scheme, which is what lets the control plane resolve a source URL to an
// implementation without this package knowing the protocol.
//
// The flow is always the same: connect to the upstream, negotiate its track
// table, publish those tracks into the kernel path manager under a local path,
// then feed decoded units into the writer the kernel returns. The only part
// that varies by protocol is the connection and the unit conversion, so this
// package provides the shared publish round trip and leaves the transport to
// the puller.
package pull

import (
	"context"
	"errors"
	"sort"
	"sync"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// Puller pulls a stream from an upstream source and publishes it into the
// kernel path manager under localPath.
//
// It is protocol-specific and implemented in the matching adapters package. The
// source is the full URL of the upstream (scheme://authority/path?query), so a
// puller parses its own options — credentials, stream id, latency — from it
// without the caller having to know them. This package only sees the string; the
// scheme is resolved by the adapters layer, never here, so the kernel stays
// protocol-free.
type Puller interface {
	// Scheme returns the URL scheme this puller handles. It is the key a caller
	// uses to resolve a source URL.
	Scheme() string
	// Pull connects to source, negotiates the stream, publishes its tracks into
	// mgr under localPath, and blocks until the stream ends or ctx is canceled.
	// onRunning, when non-nil, is called exactly once after the stream is live
	// (the upstream connection is up and the tracks are declared).
	Pull(ctx context.Context, mgr *path.Manager, source, localPath string, onRunning func()) error
}

var (
	mu      sync.RWMutex
	pullers = make(map[string]Puller)
)

// Register adds a puller to the registry. It is meant to be called from an
// init() function so registration is compile-time. It panics on duplicate
// schemes, which is correct: a silent overwrite would mask a build error.
func Register(p Puller) {
	if p == nil || p.Scheme() == "" {
		panic("pull: invalid puller")
	}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := pullers[p.Scheme()]; ok {
		panic("pull: duplicate scheme " + p.Scheme())
	}
	pullers[p.Scheme()] = p
}

// Lookup returns the puller registered for a scheme.
func Lookup(scheme string) (Puller, bool) {
	mu.RLock()
	defer mu.RUnlock()
	p, ok := pullers[scheme]
	return p, ok
}

// Schemes returns every registered scheme, sorted for deterministic output.
func Schemes() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(pullers))
	for s := range pullers {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// Supported reports whether a scheme has a registered puller.
func Supported(scheme string) bool {
	mu.RLock()
	defer mu.RUnlock()
	_, ok := pullers[scheme]
	return ok
}

// Publisher is the publish half of a pull session. A Puller builds one after it
// negotiates the upstream track table, writes units into it, and closes it when
// the stream ends.
type Publisher struct {
	writer stream.StreamWriter
	src    registry.Source
	remote string
}

// NewPublisher publishes tracks into mgr under localPath and returns a
// Publisher whose Writer the caller feeds decoded units into. The kernel owns
// the path; the caller owns the upstream connection.
func NewPublisher(ctx context.Context, mgr *path.Manager, localPath, remote string, tracks []*stream.Track) (*Publisher, error) {
	if len(tracks) == 0 {
		return nil, errors.New("pull: no tracks to publish")
	}
	ad := &adapter{tracks: tracks, remote: remote}
	src, err := mgr.Publish(ctx, ad, registry.SinkRequest{Path: localPath, Remote: remote})
	if err != nil {
		return nil, err
	}
	return &Publisher{writer: ad.writer, src: src, remote: remote}, nil
}

// Writer returns the writer the caller feeds units into.
func (p *Publisher) Writer() stream.StreamWriter { return p.writer }

// Remote returns the upstream address this publisher was built for.
func (p *Publisher) Remote() string { return p.remote }

// Done reports when the kernel's source has ended.
func (p *Publisher) Done() <-chan struct{} { return p.src.Done() }

// Close ends the publish session, releasing the path's publisher slot. It is
// safe to call more than once.
func (p *Publisher) Close() { _ = p.src.Close() }

// adapter is a registry.Adapter that publishes a fixed track table. It is the
// bridge a Puller uses to hand the tracks it negotiated to the kernel. It is
// never registered: it is transient, per-session state.
type adapter struct {
	tracks []*stream.Track
	remote string
	writer stream.StreamWriter
}

func (a *adapter) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{Name: "pull", Version: "0.1.0", Type: registry.TAdapter}
}
func (a *adapter) Schemes() []string          { return nil }
func (a *adapter) SupportsScheme(string) bool { return false }
func (a *adapter) CanPublish() bool           { return true }
func (a *adapter) CanPlay() bool              { return false }
func (a *adapter) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, errors.New("pull: play not supported")
}
func (a *adapter) Publish(ctx context.Context, s registry.PublishSession) (registry.Source, error) {
	w, err := s.Begin(a.tracks)
	if err != nil {
		return nil, err
	}
	a.writer = w
	src := &source{remote: a.remote, done: make(chan struct{})}
	go func() {
		select {
		case <-ctx.Done():
			src.End(ctx.Err())
		case <-src.Done():
		}
	}()
	return src, nil
}

// source is the minimal registry.Source the adapter returns. It is local to
// this package so the pull abstraction needs no dependency on the adapters
// layer; it only has to observe the session and tear it down.
type source struct {
	remote string
	mu     sync.Mutex
	err    error
	done   chan struct{}
	once   sync.Once
}

func (s *source) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *source) Done() <-chan struct{} { return s.done }

func (s *source) Close() error { s.End(nil); return nil }

func (s *source) RemoteAddr() string { return s.remote }

// End terminates the session exactly once, keeping the first terminal error.
func (s *source) End(err error) {
	if err != nil {
		s.mu.Lock()
		if s.err == nil {
			s.err = err
		}
		s.mu.Unlock()
	}
	s.once.Do(func() { close(s.done) })
}
