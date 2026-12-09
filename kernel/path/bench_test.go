// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package path_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

type benchAdapter struct {
	tracks []*stream.Track
	w      stream.StreamWriter
	done   chan struct{}
}

func (a *benchAdapter) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{Name: "bench", Version: "0.1.0", Type: registry.TAdapter}
}
func (a *benchAdapter) Schemes() []string            { return []string{"bench"} }
func (a *benchAdapter) SupportsScheme(s string) bool { return s == "bench" }
func (a *benchAdapter) CanPublish() bool             { return true }
func (a *benchAdapter) CanPlay() bool                { return true }
func (a *benchAdapter) Publish(ctx context.Context, s registry.PublishSession) (registry.Source, error) {
	w, err := s.Begin(a.tracks)
	if err != nil {
		return nil, err
	}
	a.w = w
	return &benchSess{done: a.done}, nil
}
func (a *benchAdapter) Play(ctx context.Context, s registry.PlaySession) (registry.Sink, error) {
	return nil, nil
}

type benchSess struct{ done chan struct{} }

func (s *benchSess) Err() error                { return nil }
func (s *benchSess) Done() <-chan struct{}     { return s.done }
func (s *benchSess) Close() error              { return nil }
func (s *benchSess) RemoteAddr() string        { return "bench" }
func (s *benchSess) Sub() stream.Subscription  { return nil }

// BenchmarkFanout100Subscribers measures zero-copy fan-out throughput and
// allocations from 1 publisher to 100 concurrent subscribers.
func BenchmarkFanout100Subscribers(b *testing.B) {
	benchmarkFanout(b, 100)
}

// BenchmarkFanout500Subscribers measures zero-copy fan-out throughput and
// allocations from 1 publisher to 500 concurrent subscribers.
func BenchmarkFanout500Subscribers(b *testing.B) {
	benchmarkFanout(b, 500)
}

func benchmarkFanout(b *testing.B, nSubs int) {
	cfg := path.DefaultConfig()
	cfg.RingSize = 4096
	mgr := path.NewManager(cfg)
	mgr.Open()
	defer mgr.Close()

	ad := &benchAdapter{
		tracks: []*stream.Track{{ID: 1, Codec: "v", Kind: stream.KindVideo, Timescale: 90000}},
		done:   make(chan struct{}),
	}
	if _, err := mgr.Publish(context.Background(), ad, registry.SinkRequest{Path: "bench/live"}); err != nil {
		b.Fatalf("publish: %v", err)
	}
	defer close(ad.done)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var wg sync.WaitGroup
	subs := make([]stream.Subscription, nSubs)
	for i := 0; i < nSubs; i++ {
		sub, err := mgr.Subscribe(ctx, "bench/live", time.Second)
		if err != nil {
			b.Fatalf("subscribe %d: %v", i, err)
		}
		subs[i] = sub
		wg.Add(1)
		go func(s stream.Subscription) {
			defer wg.Done()
			for {
				u, err := s.ReadUnit(ctx)
				if err != nil {
					return
				}
				u.Release()
			}
		}(sub)
	}

	tid := ad.tracks[0].ID
	payload := make([]byte, 4096)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		u := stream.NewUnit(&stream.Unit{
			TrackID: tid,
			Codec:   "v",
			Kind:    stream.KindVideo,
			Payload: payload,
			PTS:     time.Unix(0, int64(i)*33_333_333).UTC(),
			DTS:     time.Unix(0, int64(i)*33_333_333).UTC(),
			Key:     i%30 == 0,
		})
		_ = ad.w.WriteUnit(u)
	}
	b.StopTimer()
	cancel()
	wg.Wait()
}
