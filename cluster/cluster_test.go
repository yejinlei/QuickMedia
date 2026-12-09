// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/adapters"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

type testPub struct {
	tracks []*stream.Track
	w      stream.StreamWriter
	sess   *adapters.Session
}

func (p *testPub) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{Name: "test-pub", Version: "0.1.0", Type: registry.TAdapter}
}
func (p *testPub) Schemes() []string            { return []string{"test"} }
func (p *testPub) SupportsScheme(s string) bool { return s == "test" }
func (p *testPub) CanPublish() bool             { return true }
func (p *testPub) CanPlay() bool                { return false }
func (p *testPub) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, nil
}
func (p *testPub) Publish(ctx context.Context, s registry.PublishSession) (registry.Source, error) {
	w, err := s.Begin(p.tracks)
	if err != nil {
		return nil, err
	}
	p.w = w
	p.sess = adapters.NewSession("test-pub", nil)
	return p.sess, nil
}

// TestClusterNodeAPublishNodeBPlay proves horizontal scaling:
// publishing to Node A allows a viewer on Node B to pull transparently via
// peer mesh discovery + on-demand binary Unit cascade pull.
func TestClusterNodeAPublishNodeBPlay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	// Node A (Origin)
	mgrA := path.NewManager(path.DefaultConfig())
	mgrA.Open()
	defer mgrA.Close()
	nodeA := NewNode(mgrA, Config{NodeID: "node-a"})
	srvA := httptest.NewServer(nodeA.Handler())
	defer srvA.Close()
	addrA := strings.TrimPrefix(srvA.URL, "http://")
	nodeA.cfg.SelfAddr = addrA

	// Node B (Edge), peered with Node A
	mgrB := path.NewManager(path.DefaultConfig())
	mgrB.Open()
	defer mgrB.Close()
	nodeB := NewNode(mgrB, Config{
		NodeID: "node-b",
		Peers:  []string{addrA},
	})
	defer nodeB.Close()

	// Publish "live/cross" on Node A
	pub := &testPub{
		tracks: []*stream.Track{{
			ID:        1,
			Codec:     "h264",
			Kind:      stream.KindVideo,
			Timescale: 90000,
			Params:    map[string]string{"sps": "6742", "pps": "68ce"},
		}},
	}
	if _, err := mgrA.Publish(ctx, pub, registry.SinkRequest{Path: "live/cross"}); err != nil {
		t.Fatalf("publish on node A: %v", err)
	}
	defer pub.sess.End(nil)

	// Push frames continuously into Node A
	wantPayload := []byte{0x00, 0x00, 0x00, 0x04, 0x65, 0x88, 0x84, 0x00}
	tid := pub.tracks[0].ID
	go func() {
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				return
			default:
			}
			_ = pub.w.WriteUnit(stream.NewUnit(&stream.Unit{
				TrackID: tid,
				Codec:   "h264",
				Kind:    stream.KindVideo,
				Payload: append([]byte(nil), wantPayload...),
				PTS:     time.Unix(0, int64(i)*33_333_333).UTC(),
				DTS:     time.Unix(0, int64(i)*33_333_333).UTC(),
				Key:     true,
			}))
			time.Sleep(20 * time.Millisecond)
		}
	}()

	// Node B discovers Node A and triggers on-demand cascade pull
	nodeB.SyncOnce()
	if err := nodeB.EnsurePulled(ctx, "live/cross"); err != nil {
		t.Fatalf("node B EnsurePulled: %v", err)
	}

	// Subscribe on Node B and verify lossless frames arrive from Node A
	sub, err := mgrB.Subscribe(ctx, "live/cross", 3*time.Second)
	if err != nil {
		t.Fatalf("subscribe on node B: %v", err)
	}
	u, err := sub.ReadUnit(ctx)
	if err != nil {
		t.Fatalf("read unit on node B: %v", err)
	}
	defer u.Release()

	if u.Codec != "h264" || !u.Key || !bytes.Equal(u.Payload, wantPayload) {
		t.Fatalf("unit mismatch on node B: codec=%s key=%v payload=%x", u.Codec, u.Key, u.Payload)
	}
}

func TestClusterLoopPrevention(t *testing.T) {
	mgr := path.NewManager(path.DefaultConfig())
	mgr.Open()
	defer mgr.Close()
	node := NewNode(mgr, Config{NodeID: "node-a", MaxHops: 3})

	req := httptest.NewRequest(http.MethodGet, "/_cluster/pull?path=live/loop", nil)
	req.Header.Set("X-QM-Visited", "node-b,node-a")
	rec := httptest.NewRecorder()
	node.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusLoopDetected {
		t.Fatalf("loop status = %d, want 508", rec.Code)
	}
}

func BenchmarkClusterWireUnitRoundTrip(b *testing.B) {
	u := stream.NewUnit(&stream.Unit{
		TrackID: 1,
		Codec:   "h264",
		Kind:    stream.KindVideo,
		Payload: make([]byte, 4096),
		PTS:     time.Unix(0, 33_333_333).UTC(),
		DTS:     time.Unix(0, 33_333_333).UTC(),
		Key:     true,
	})
	var buf bytes.Buffer
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Reset()
		if err := WriteWireUnit(&buf, u); err != nil {
			b.Fatal(err)
		}
		got, err := ReadWireUnit(&buf)
		if err != nil {
			b.Fatal(err)
		}
		got.Release()
	}
}
