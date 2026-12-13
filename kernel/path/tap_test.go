// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package path

import (
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/kernel/stream"
)

// fakeTap is a KeyTap with a channel the test controls directly. The channel
// buffer is what decides whether the tap is "busy", which is the property these
// tests are checking: a busy tap must never hold up the broadcast path.
//
// No lock is needed: every test touches the channel from one goroutine, or only
// after the broadcasting goroutine has finished.
type fakeTap struct {
	ch chan *stream.Unit
}

func newFakeTap(buf int) *fakeTap {
	return &fakeTap{ch: make(chan *stream.Unit, buf)}
}

// TapCh implements KeyTap.
func (f *fakeTap) TapCh() chan *stream.Unit { return f.ch }

// TapKey implements KeyTap. Tests receive through TapCh directly, so this only
// needs to satisfy the contract: consume the unit and release it.
func (f *fakeTap) TapKey(u *stream.Unit) {
	if u != nil {
		u.Release()
	}
}

// Close implements KeyTap.
func (f *fakeTap) Close() {}

// consume drains whatever the broadcaster mirrored into the tap's channel.
func (f *fakeTap) consume() *stream.Unit {
	select {
	case u := <-f.ch:
		return u
	case <-time.After(2 * time.Second):
		return nil
	}
}

// pending reports how many mirrored units are queued, without consuming them.
func (f *fakeTap) pending() int { return len(f.ch) }

// TestBroadcastMirrorsKeyframeToTap checks the tap sees keyframes and nothing
// else. A tap is a side channel for keyframe-anchored work (snapshots, scene
// detection, AI frames), so a non-keyframe reaching it would be wasted CPU.
func TestBroadcastMirrorsKeyframeToTap(t *testing.T) {
	p := NewPath("tap-key", testCfg())
	defer p.Close(stream.CancelNone)
	testWriter(t, p, 64)

	tap := newFakeTap(8)
	p.AddTap(tap)
	defer p.RemoveTap(tap)

	for seq := uint64(0); seq < 15; seq++ {
		u := testUnit(seq) // key at seq 0 and 10
		p.BroadcastUnit(u)
		u.Release()
	}

	if n := tap.pending(); n != 2 {
		t.Fatalf("tap got %d units, want 2 keyframes", n)
	}
	// Drain and release: the tap owns the copies and must release them.
	for i := 0; i < 2; i++ {
		u := tap.consume()
		if u == nil {
			t.Fatal("expected a mirrored unit")
		}
		if !u.Key {
			t.Fatalf("tap received a non-keyframe unit (seq %d)", u.Sequence)
		}
		u.Release()
	}
}

// TestTapCopyIndependence covers the reference-count invariant: the broadcaster
// sends every tap its own copy because a unit owns its payload and each tap
// releases it on consume. Two taps sharing the broadcaster's pointer would make
// the first release zero the count while the second was still reading it.
func TestTapCopyIndependence(t *testing.T) {
	p := NewPath("tap-copy", testCfg())
	defer p.Close(stream.CancelNone)
	testWriter(t, p, 64)

	tapA, tapB := newFakeTap(8), newFakeTap(8)
	p.AddTap(tapA)
	p.AddTap(tapB)
	defer p.RemoveTap(tapA)
	defer p.RemoveTap(tapB)

	u := testUnit(0) // keyframe
	p.BroadcastUnit(u)
	u.Release()

	a := tapA.consume()
	b := tapB.consume()
	if a == nil || b == nil {
		t.Fatal("expected both taps to receive a copy")
	}
	if a == b {
		t.Fatal("taps share one unit pointer; each must own a copy")
	}
	// Releasing A must leave B's payload fully readable. This is the failure a
	// shared pointer would produce.
	a.Release()
	if len(b.Payload) != len([]byte{0x67, 0x42, 0xc0, 0x0a}) {
		t.Fatalf("B's payload changed after A released: % x", b.Payload)
	}
	b.Release()
}

// TestBusyTapNeverBlocks covers the tap's one hard guarantee: the broadcaster does
// a single non-blocking send per tap and drops when the tap is full, so a stuck
// consumer can never add latency to a live stream. An unbuffered channel with
// no reader is the worst case and must still return immediately.
func TestBusyTapNeverBlocks(t *testing.T) {
	p := NewPath("tap-busy", testCfg())
	defer p.Close(stream.CancelNone)
	testWriter(t, p, 64)

	tap := newFakeTap(0) // no buffer, nobody reading
	p.AddTap(tap)
	defer p.RemoveTap(tap)

	done := make(chan struct{})
	start := time.Now()
	go func() {
		for seq := uint64(0); seq < 50; seq++ {
			u := testUnit(seq)
			p.BroadcastUnit(u)
			u.Release()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("broadcast blocked on a busy tap")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("broadcast took %v with a busy tap", elapsed)
	}
	if tap.pending() != 0 {
		t.Fatalf("busy tap should have dropped every unit, holds %d", tap.pending())
	}
}

// TestRemoveTapStopsMirroring checks the deregistration path: a tap that has
// exited must stop receiving once removed, and re-adding must resume.
func TestRemoveTapStopsMirroring(t *testing.T) {
	p := NewPath("tap-remove", testCfg())
	defer p.Close(stream.CancelNone)
	testWriter(t, p, 64)

	tap := newFakeTap(8)
	p.AddTap(tap)

	u := testUnit(0)
	p.BroadcastUnit(u)
	u.Release()
	if tap.pending() != 1 {
		t.Fatalf("expected 1 mirrored unit before removal")
	}
	tap.consume().Release()

	p.RemoveTap(tap)
	u = testUnit(10)
	p.BroadcastUnit(u)
	u.Release()
	if tap.pending() != 0 {
		t.Fatalf("removed tap still received a unit")
	}

	p.AddTap(tap)
	u = testUnit(20)
	p.BroadcastUnit(u)
	u.Release()
	if tap.pending() != 1 {
		t.Fatal("re-added tap stopped receiving")
	}
	tap.consume().Release()
}

// TestAddTapIdempotent guards the double-registration case: registering the same
// tap twice would mirror every keyframe to it twice, which a snapshot consumer
// could easily mistake for two scenes.
func TestAddTapIdempotent(t *testing.T) {
	p := NewPath("tap-dup", testCfg())
	defer p.Close(stream.CancelNone)
	testWriter(t, p, 64)

	tap := newFakeTap(8)
	p.AddTap(tap)
	p.AddTap(tap)
	defer p.RemoveTap(tap)

	u := testUnit(0)
	p.BroadcastUnit(u)
	u.Release()

	if n := tap.pending(); n != 1 {
		t.Fatalf("duplicate registration mirrored %d times, want 1", n)
	}
	tap.consume().Release()
}
