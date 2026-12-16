// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package cluster implements horizontal scaling for QuickMedia:
//   - Zero-dependency Peer Mesh (heartbeat + active stream directory)
//   - On-demand cross-node binary Unit cascade pull (Node A publish -> Node B play)
//   - Singleflight deduplication (N concurrent viewers trigger 1 upstream pull)
//   - Loop prevention via visited-node headers and max-hop bounds
package cluster

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yejinlei/quickmedia/adapters"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

const (
	// Version is the cluster adapter module version.
	Version = "0.1.0"
	// DefaultMaxHops prevents cascade loops across nodes.
	DefaultMaxHops = 3
)

// NodeInfo describes one QuickMedia instance in the cluster.
type NodeInfo struct {
	NodeID      string    `json:"node_id"`
	Addr        string    `json:"addr"` // HTTP base address, e.g. "127.0.0.1:8080"
	Role        string    `json:"role,omitempty"`        // peer | origin | edge | relay | worker
	Region      string    `json:"region,omitempty"`      // e.g. "cn-beijing", "default"
	Draining    bool      `json:"draining,omitempty"`    // true when gracefully draining before restart/upgrade
	Subscribers int       `json:"subscribers,omitempty"` // active subscriber load for load-aware routing
	Paths       []string  `json:"paths"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Config configures a cluster Node.
type Config struct {
	NodeID          string
	SelfAddr        string
	Role            string // peer (default) | origin | edge | relay | worker
	Region          string // default: "default"
	Peers           []string
	Heartbeat       time.Duration
	PeerTTL         time.Duration
	IdlePullTimeout time.Duration
	MaxHops         int
	HTTPClient      *http.Client
}

// Node coordinates stream discovery and on-demand cross-node relay for one
// QuickMedia instance.
type Node struct {
	cfg    Config
	mgr    *path.Manager
	client *http.Client

	mu       sync.RWMutex
	draining bool
	peers    map[string]NodeInfo // keyed by NodeID
	pulling  map[string]*pullFlight
	stopCh   chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

type pullFlight struct {
	done chan struct{}
	err  error
}

// NewNode creates a cluster coordinator attached to mgr.
func NewNode(mgr *path.Manager, cfg Config) *Node {
	if cfg.NodeID == "" {
		cfg.NodeID = fmt.Sprintf("node-%d", time.Now().UnixNano()%100000)
	}
	if cfg.Role == "" {
		cfg.Role = "peer"
	}
	if cfg.Region == "" {
		cfg.Region = "default"
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 2 * time.Second
	}
	if cfg.PeerTTL <= 0 {
		cfg.PeerTTL = 8 * time.Second
	}
	if cfg.MaxHops <= 0 {
		cfg.MaxHops = DefaultMaxHops
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	return &Node{
		cfg:     cfg,
		mgr:     mgr,
		client:  client,
		peers:   make(map[string]NodeInfo),
		pulling: make(map[string]*pullFlight),
		stopCh:  make(chan struct{}),
	}
}

// Start begins periodic peer heartbeat & stream directory synchronization.
func (n *Node) Start() {
	if len(n.cfg.Peers) == 0 {
		return
	}
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		n.syncPeers()
		t := time.NewTicker(n.cfg.Heartbeat)
		defer t.Stop()
		for {
			select {
			case <-n.stopCh:
				return
			case <-t.C:
				n.syncPeers()
			}
		}
	}()
}

// Close stops background heartbeat loops.
func (n *Node) Close() {
	n.stopOnce.Do(func() { close(n.stopCh) })
	n.wg.Wait()
}

// NodeID returns this node's identifier.
func (n *Node) NodeID() string { return n.cfg.NodeID }

// LocalPaths returns active published path names on this node.
func (n *Node) LocalPaths() []string {
	if n.mgr == nil {
		return nil
	}
	ps := n.mgr.Paths()
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		if p.HasPublisher {
			out = append(out, p.Name)
		}
	}
	return out
}

// Role returns the configured node role (peer|origin|edge|relay|worker).
func (n *Node) Role() string { return n.cfg.Role }

// Region returns the configured node region.
func (n *Node) Region() string { return n.cfg.Region }

// SetDraining toggles graceful drain mode so peers stop routing new pulls to this node.
func (n *Node) SetDraining(v bool) {
	n.mu.Lock()
	n.draining = v
	n.mu.Unlock()
}

// Draining reports whether this node is currently draining.
func (n *Node) Draining() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.draining
}

func roleRank(role string) int {
	switch role {
	case "origin":
		return 0
	case "relay":
		return 1
	case "", "peer":
		return 2
	case "edge":
		return 3
	case "worker":
		return 4
	default:
		return 5
	}
}

// SelfInfo returns this node's current directory snapshot.
func (n *Node) SelfInfo() NodeInfo {
	subs := 0
	if n.mgr != nil {
		for _, p := range n.mgr.Paths() {
			subs += p.Subscribers
		}
	}
	return NodeInfo{
		NodeID:      n.cfg.NodeID,
		Addr:        n.cfg.SelfAddr,
		Role:        n.cfg.Role,
		Region:      n.cfg.Region,
		Draining:    n.Draining(),
		Subscribers: subs,
		Paths:       n.LocalPaths(),
		UpdatedAt:   time.Now().UTC(),
	}
}

// Peers returns all live remote peers (filtering out expired TTL entries).
func (n *Node) Peers() []NodeInfo {
	now := time.Now().UTC()
	n.mu.RLock()
	defer n.mu.RUnlock()
	out := make([]NodeInfo, 0, len(n.peers))
	for _, p := range n.peers {
		if now.Sub(p.UpdatedAt) <= n.cfg.PeerTTL {
			out = append(out, p)
		}
	}
	return out
}

// FindOrigin locates one live peer that currently publishes pathName. It is the
// single-origin convenience form of FindOrigins; callers that want redundancy
// should use FindOrigins and try each candidate in order.
func (n *Node) FindOrigin(pathName string) (NodeInfo, bool) {
	origins := n.FindOrigins(pathName)
	if len(origins) == 0 {
		return NodeInfo{}, false
	}
	return origins[0], true
}

// FindOrigins returns every live peer that currently publishes pathName, in
// deterministic order (most recently refreshed first, then by NodeID for a
// stable tiebreak). The first is the preferred origin; the rest are failover
// candidates, so a transient failure on one origin does not strand viewers on
// this edge node when another peer carries the same path.
func (n *Node) FindOrigins(pathName string) []NodeInfo {
	now := time.Now().UTC()
	n.mu.RLock()
	defer n.mu.RUnlock()
	var out []NodeInfo
	for _, p := range n.peers {
		if now.Sub(p.UpdatedAt) > n.cfg.PeerTTL || p.Draining {
			continue
		}
		for _, name := range p.Paths {
			if name == pathName {
				out = append(out, p)
				break
			}
		}
	}
	// Priority: same region > role rank (origin > relay > peer > edge) > lower subscriber load > freshest > NodeID.
	selfRegion := n.cfg.Region
	sort.SliceStable(out, func(i, j int) bool {
		ri := out[i].Region == selfRegion && selfRegion != ""
		rj := out[j].Region == selfRegion && selfRegion != ""
		if ri != rj {
			return ri
		}
		ki, kj := roleRank(out[i].Role), roleRank(out[j].Role)
		if ki != kj {
			return ki < kj
		}
		if out[i].Subscribers != out[j].Subscribers {
			return out[i].Subscribers < out[j].Subscribers
		}
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].NodeID < out[j].NodeID
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

// SyncOnce forces an immediate peer directory sync (useful in tests and startup).
func (n *Node) SyncOnce() { n.syncPeers() }

func (n *Node) syncPeers() {
	self := n.SelfInfo()
	body, _ := json.Marshal(self)
	for _, peerAddr := range n.cfg.Peers {
		peerAddr = strings.TrimSpace(peerAddr)
		if peerAddr == "" || peerAddr == n.cfg.SelfAddr {
			continue
		}
		url := fmt.Sprintf("http://%s/_cluster/heartbeat", peerAddr)
		resp, err := n.client.Post(url, "application/json", bytes.NewReader(body))
		if err != nil {
			continue
		}
		var remote NodeInfo
		if json.NewDecoder(resp.Body).Decode(&remote) == nil && remote.NodeID != "" && remote.NodeID != n.cfg.NodeID {
			if remote.Addr == "" || strings.HasPrefix(remote.Addr, ":") || strings.HasSuffix(remote.Addr, ":0") {
				remote.Addr = peerAddr
			}
			remote.UpdatedAt = time.Now().UTC()
			n.mu.Lock()
			n.peers[remote.NodeID] = remote
			n.mu.Unlock()
		}
		resp.Body.Close()
	}
}

// Handler returns the internal cluster HTTP endpoints:
//   - POST /_cluster/heartbeat — exchange NodeInfo & active path list
//   - GET  /_cluster/pull      — stream binary Units for cross-node cascade
//   - GET  /api/v1/cluster     — observability JSON for Web UI
func (n *Node) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/_cluster/heartbeat", n.handleHeartbeat)
	mux.HandleFunc("/_cluster/pull", n.handlePull)
	mux.HandleFunc("/api/v1/cluster", n.handleClusterAPI)
	mux.HandleFunc("/api/v1/cluster/drain", n.handleDrain)
	return mux
}

// handleDrain toggles graceful drain mode (POST /api/v1/cluster/drain?drain=true|false).
func (n *Node) handleDrain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	v := r.URL.Query().Get("drain")
	draining := v == "" || v == "1" || strings.EqualFold(v, "true")
	n.SetDraining(draining)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(n.SelfInfo())
}

func (n *Node) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var remote NodeInfo
	if err := json.NewDecoder(r.Body).Decode(&remote); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if remote.NodeID != "" && remote.NodeID != n.cfg.NodeID {
		// A node configured with ":8080" advertises an unroutable address.
		// Derive the reachable host from the TCP connection that carried the
		// heartbeat, preserving the advertised HTTP port. Without this, the
		// reverse cascade direction builds URLs like http://:8080/_cluster/pull.
		if remote.Addr == "" || strings.HasPrefix(remote.Addr, ":") || strings.HasSuffix(remote.Addr, ":0") {
			if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
				port := remote.Addr
				if _, p, err := net.SplitHostPort(remote.Addr); err == nil {
					port = p
				}
				if port == "" || port == "0" {
					if _, p, err := net.SplitHostPort(r.RemoteAddr); err == nil {
						port = p
					}
				}
				remote.Addr = net.JoinHostPort(host, port)
			}
		}
		remote.UpdatedAt = time.Now().UTC()
		n.mu.Lock()
		n.peers[remote.NodeID] = remote
		n.mu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(n.SelfInfo())
}

func (n *Node) handleClusterAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"self":  n.SelfInfo(),
		"peers": n.Peers(),
	})
}

// handlePull serves a lossless binary Unit stream for pathName to a requesting
// edge node, enforcing loop prevention via X-QM-Visited.
func (n *Node) handlePull(w http.ResponseWriter, r *http.Request) {
	pathName := strings.TrimPrefix(r.URL.Query().Get("path"), "/")
	if pathName == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	visited := strings.Split(r.Header.Get("X-QM-Visited"), ",")
	hopCount := 0
	for _, v := range visited {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		hopCount++
		if v == n.cfg.NodeID {
			http.Error(w, "cluster loop detected", http.StatusLoopDetected)
			return
		}
	}
	if hopCount >= n.cfg.MaxHops {
		http.Error(w, "max cluster hops exceeded", http.StatusLoopDetected)
		return
	}

	ad := &relayPlayAdapter{rw: w, remote: r.RemoteAddr}
	_, err := n.mgr.Play(r.Context(), ad, registry.SrcRequest{
		Path:             pathName,
		Remote:           r.RemoteAddr,
		SubscribeTimeout: 3 * time.Second,
	})
	if err != nil {
		http.Error(w, "stream unavailable: "+err.Error(), http.StatusNotFound)
	}
}

// EnsurePulled ensures pathName is available locally on this node. If it is
// already published locally, EnsurePulled returns nil immediately. Otherwise it
// locates the origin peer and starts a singleflight cascade pull into the local
// path.Manager so all local viewers share one cross-node stream.
func (n *Node) EnsurePulled(ctx context.Context, pathName string) error {
	pathName = strings.TrimPrefix(pathName, "/")
	if n.hasLocal(pathName) {
		return nil
	}

	// Singleflight deduplication per path.
	n.mu.Lock()
	if f, ok := n.pulling[pathName]; ok {
		n.mu.Unlock()
		select {
		case <-f.done:
			return f.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f := &pullFlight{done: make(chan struct{})}
	n.pulling[pathName] = f
	n.mu.Unlock()

	origins := n.FindOrigins(pathName)
	if len(origins) == 0 {
		n.syncPeers()
		origins = n.FindOrigins(pathName)
	}
	if len(origins) == 0 {
		f.err = errors.New("cluster: path not found on any peer")
		close(f.done)
		n.mu.Lock()
		delete(n.pulling, pathName)
		n.mu.Unlock()
		return f.err
	}

	ready := make(chan error, 1)
	go func() {
		defer func() {
			n.mu.Lock()
			delete(n.pulling, pathName)
			n.mu.Unlock()
		}()
		n.runCascadePullFailover(origins, pathName, ready)
	}()

	select {
	case err := <-ready:
		f.err = err
		close(f.done)
		return err
	case <-ctx.Done():
		f.err = ctx.Err()
		close(f.done)
		return ctx.Err()
	}
}

// runCascadePullFailover tries each origin in order, starting a cascade pull
// from the first that yields a usable stream. A pull that fails before media
// arrives (HTTP error, handshake failure, empty track header) is skipped and
// the next candidate is attempted. Once a pull is live it runs until the
// context is cancelled, so a mid-stream origin failure is surfaced by the
// subscriber's own timeout rather than by an immediate re-pull here.
func (n *Node) runCascadePullFailover(origins []NodeInfo, pathName string, ready chan<- error) {
	var lastErr error
	for _, origin := range origins {
		err := n.runCascadePull(origin, pathName, ready)
		if err == nil {
			return // live pull; runCascadePull returns only on stream end
		}
		lastErr = err
		// A "path not found" style error on one origin means this candidate
		// cannot serve us; try the next. ctx cancellation is terminal.
		if errors.Is(err, context.Canceled) {
			return
		}
	}
	if lastErr != nil {
		select {
		case ready <- lastErr:
		default:
		}
	}
}

func (n *Node) hasLocal(pathName string) bool {
	for _, p := range n.mgr.Paths() {
		if p.Name == pathName && p.HasPublisher {
			return true
		}
	}
	return false
}

func (n *Node) subscriberCount(pathName string) int {
	for _, p := range n.mgr.Paths() {
		if p.Name == pathName {
			return p.Subscribers
		}
	}
	return 0
}

// runCascadePull pulls pathName from one origin into the local path.Manager. It
// returns nil once the stream is live locally (after signaling ready), and a
// non-nil error if the pull failed before media could be delivered. After a
// successful start it blocks until the stream ends or pullCtx is cancelled; a
// mid-stream end is returned as nil so the failover loop does not mistake a
// normal stream close for an origin outage.
func (n *Node) runCascadePull(origin NodeInfo, pathName string, ready chan<- error) error {
	pullCtx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-n.stopCh:
			cancel()
		case <-pullCtx.Done():
		}
	}()
	defer cancel()

	url := fmt.Sprintf("http://%s/_cluster/pull?path=%s", origin.Addr, pathName)
	req, err := http.NewRequestWithContext(pullCtx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-QM-Visited", n.cfg.NodeID)

	// Streaming client without short request timeout.
	streamClient := &http.Client{}
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("cluster: origin %s returned %d", origin.NodeID, resp.StatusCode)
	}

	tracks, err := readTracksHeader(resp.Body)
	if err != nil {
		return err
	}

	pub := &relayPubAdapter{tracks: tracks, remote: origin.Addr}
	src, err := n.mgr.Publish(pullCtx, pub, registry.SinkRequest{
		Path:   pathName,
		Remote: origin.Addr,
	})
	if err != nil {
		return err
	}
	sess, _ := src.(*adapters.Session)
	defer func() {
		if sess != nil {
			sess.End(nil)
		}
	}()

	// Signal caller that the stream is now live locally! Non-blocking so a
	// failover caller that already gave up does not wedge this goroutine.
	select {
	case ready <- nil:
	default:
	}

	// Idle reaper: if configured, cancel cascade pull when local subscribers
	// stay at 0 for IdlePullTimeout to free cross-node bandwidth.
	if n.cfg.IdlePullTimeout > 0 {
		go func() {
			t := time.NewTicker(time.Second)
			defer t.Stop()
			var idleSince time.Time
			for {
				select {
				case <-pullCtx.Done():
					return
				case <-t.C:
					subs := n.subscriberCount(pathName)
					if subs == 0 {
						if idleSince.IsZero() {
							idleSince = time.Now()
						} else if time.Since(idleSince) >= n.cfg.IdlePullTimeout {
							cancel()
							return
						}
					} else {
						idleSince = time.Time{}
					}
				}
			}
		}()
	}

	for {
		u, err := ReadWireUnit(resp.Body)
		if err != nil {
			return nil // stream ended (or origin went away); not a start failure
		}
		if err := pub.writer.WriteUnit(u); err != nil {
			return nil
		}
	}
}

// --- Binary Wire Protocol for Lossless Cross-Node Unit Relay ---------------

func writeTracksHeader(w io.Writer, tracks []*stream.Track) error {
	b, err := json.Marshal(tracks)
	if err != nil {
		return err
	}
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(b)))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

func readTracksHeader(r io.Reader) ([]*stream.Track, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(lenBuf[:])
	if n == 0 || n > 1024*1024 {
		return nil, errors.New("cluster: invalid tracks header length")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	var tracks []*stream.Track
	if err := json.Unmarshal(b, &tracks); err != nil {
		return nil, err
	}
	return tracks, nil
}

// WriteWireUnit serializes one kernel Unit onto w without loss of metadata.
func WriteWireUnit(w io.Writer, u *stream.Unit) error {
	codecBytes := []byte(u.Codec)
	var hdr [27]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(u.TrackID))
	hdr[4] = byte(u.Kind)
	if u.Key {
		hdr[5] = 1
	}
	hdr[6] = byte(len(codecBytes))
	binary.BigEndian.PutUint64(hdr[7:15], uint64(u.PTS.UnixNano()))
	binary.BigEndian.PutUint64(hdr[15:23], uint64(u.DTS.UnixNano()))
	binary.BigEndian.PutUint32(hdr[23:27], uint32(len(u.Payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(codecBytes) > 0 {
		if _, err := w.Write(codecBytes); err != nil {
			return err
		}
	}
	if len(u.Payload) > 0 {
		_, err := w.Write(u.Payload)
		return err
	}
	return nil
}

// ReadWireUnit deserializes one kernel Unit from r.
func ReadWireUnit(r io.Reader) (*stream.Unit, error) {
	var hdr [27]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	trackID := stream.TrackID(binary.BigEndian.Uint32(hdr[0:4]))
	kind := stream.CodecKind(hdr[4])
	key := hdr[5] != 0
	codecLen := int(hdr[6])
	pts := time.Unix(0, int64(binary.BigEndian.Uint64(hdr[7:15]))).UTC()
	dts := time.Unix(0, int64(binary.BigEndian.Uint64(hdr[15:23]))).UTC()
	plLen := binary.BigEndian.Uint32(hdr[23:27])

	var codec stream.CodecID
	if codecLen > 0 {
		cb := make([]byte, codecLen)
		if _, err := io.ReadFull(r, cb); err != nil {
			return nil, err
		}
		codec = stream.CodecID(cb)
	}
	payload := make([]byte, plLen)
	if plLen > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return nil, err
		}
	}
	return stream.NewUnit(&stream.Unit{
		TrackID: trackID,
		Codec:   codec,
		Kind:    kind,
		Payload: payload,
		PTS:     pts,
		DTS:     dts,
		Key:     key,
	}), nil
}

// --- Internal Relay Adapters -----------------------------------------------

type relayPlayAdapter struct {
	rw     http.ResponseWriter
	remote string
}

func (a *relayPlayAdapter) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{Name: "cluster-relay", Version: Version, Type: registry.TAdapter}
}
func (a *relayPlayAdapter) Schemes() []string            { return []string{"cluster"} }
func (a *relayPlayAdapter) SupportsScheme(s string) bool { return s == "cluster" }
func (a *relayPlayAdapter) CanPublish() bool             { return false }
func (a *relayPlayAdapter) CanPlay() bool                { return true }
func (a *relayPlayAdapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("cluster: play-only")
}
func (a *relayPlayAdapter) Play(ctx context.Context, s registry.PlaySession) (registry.Sink, error) {
	sub, err := s.Subscribe(ctx)
	if err != nil {
		return nil, err
	}
	sink := adapters.NewSession(a.remote, nil)
	sink.SetSub(sub)
	defer sink.End(nil)

	flusher, _ := a.rw.(http.Flusher)
	a.rw.Header().Set("Content-Type", "application/octet-stream")
	if err := writeTracksHeader(a.rw, s.Tracks()); err != nil {
		sink.End(err)
		return sink, err
	}
	if flusher != nil {
		flusher.Flush()
	}

	for {
		u, err := sub.ReadUnit(ctx)
		if err != nil {
			sink.End(err)
			return sink, nil
		}
		werr := WriteWireUnit(a.rw, u)
		u.Release()
		if werr != nil {
			sink.End(werr)
			return sink, nil
		}
		if flusher != nil {
			flusher.Flush()
		}
	}
}

type relayPubAdapter struct {
	tracks []*stream.Track
	remote string
	writer stream.StreamWriter
}

func (a *relayPubAdapter) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{Name: "cluster-relay", Version: Version, Type: registry.TAdapter}
}
func (a *relayPubAdapter) Schemes() []string            { return []string{"cluster"} }
func (a *relayPubAdapter) SupportsScheme(s string) bool { return s == "cluster" }
func (a *relayPubAdapter) CanPublish() bool             { return true }
func (a *relayPubAdapter) CanPlay() bool                { return false }
func (a *relayPubAdapter) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, errors.New("cluster: publish-only")
}
func (a *relayPubAdapter) Publish(ctx context.Context, s registry.PublishSession) (registry.Source, error) {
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
