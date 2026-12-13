// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package path

import (
	"context"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/kernel/stream"
)

// TestBackpressureAggregatesSubscriberLoss verifies that PathStats reports the
// units a stalled subscriber's ring discarded, which the publisher-side counter
// cannot show. The publisher wrote every unit; the loss happened inside the
// fan-out, so only the subscriber aggregate makes it visible.
func TestBackpressureAggregatesSubscriberLoss(t *testing.T) {
	cfg := DefaultConfig()
	cfg.BackPressure.EvictThreshold = 100 // do not evict: we want to read the ring loss
	p := NewPath("loss", &cfg)
	defer p.Close(stream.CancelNone)

	w := testWriter(t, p, 64)

	// A tiny ring so the subscriber drops almost immediately.
	stalled, err := p.Subscribe(2)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer stalled.Close(stream.CancelSubscriber)
	// Never read from stalled; its ring fills and the policy discards.

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			u, err := stalled.ReadUnit(ctx)
			if err != nil {
				return
			}
			u.Release()
		}
	}()
	time.Sleep(10 * time.Millisecond) // let the reader block so its ring fills

	for seq := range uint64(40) {
		u := testUnit(seq)
		if err := w.WriteUnit(u); err != nil {
			t.Fatalf("write %d: %v", seq, err)
		}
		u.Release()
	}

	// Publisher-side drop is the ring-full on the writer channel, which for a
	// slow reader stays 0 because the broadcast never blocks the writer. The
	// subscriber-side loss must be visible in the aggregate.
	waitFor(t, 5*time.Second, func() bool {
		return p.Stats().UnitsBackpressured > 0
	})
	st := p.Stats()
	if st.UnitsDropped != 0 {
		t.Fatalf("publisher-side drop = %d, want 0 (broadcast must not block writer)", st.UnitsDropped)
	}
	if st.UnitsBackpressured == 0 {
		t.Fatalf("subscriber backpressure loss = 0, want > 0")
	}
}

// TestBackpressureCountsEvictions verifies that a subscriber evicted for
// ring-full increments SubscribersEvicted, and that the counter is stable
// across Stats() snapshots.
func TestBackpressureCountsEvictions(t *testing.T) {
	cfg := DefaultConfig()
	cfg.BackPressure.EvictThreshold = 1
	p := NewPath("evict", &cfg)
	defer p.Close(stream.CancelNone)

	w := testWriter(t, p, 64)

	stalled, err := p.Subscribe(4)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	for seq := range uint64(50) {
		u := testUnit(seq)
		if err := w.WriteUnit(u); err != nil {
			t.Fatalf("write %d: %v", seq, err)
		}
		u.Release()
	}

	waitFor(t, 5*time.Second, func() bool { return stalled.Canceled() })
	if got := stalled.Reason(); got != stream.CancelRingFull {
		t.Fatalf("reason = %v, want %v", got, stream.CancelRingFull)
	}
	st := p.Stats()
	if st.SubscribersEvicted != 1 {
		t.Fatalf("evicted = %d, want 1", st.SubscribersEvicted)
	}
	// The counter must not grow on a later snapshot of the same state.
	if again := p.Stats().SubscribersEvicted; again != 1 {
		t.Fatalf("evicted on second snapshot = %d, want 1 (must be monotonic only on eviction)", again)
	}
}
