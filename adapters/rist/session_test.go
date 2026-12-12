// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package rist

import (
	"bytes"
	"testing"
)

// buildTS builds n 188-byte TS packets with a distinct marker byte.
func buildTS(n int, marker byte) []byte {
	out := make([]byte, 0, n*tsPacketSize)
	for i := 0; i < n; i++ {
		pkt := make([]byte, tsPacketSize)
		for j := range pkt {
			pkt[j] = marker
		}
		out = append(out, pkt...)
	}
	return out
}

func TestPackRTPRoundTrip(t *testing.T) {
	tsBytes := buildTS(tspktsPerRTP, 0x5A)
	pkt, err := PackRTP(0x1234, 90000, tsBytes, false)
	if err != nil {
		t.Fatalf("PackRTP: %v", err)
	}
	if len(pkt) != rtpHeaderSize+len(tsBytes) {
		t.Fatalf("packet length = %d, want %d", len(pkt), rtpHeaderSize+len(tsBytes))
	}
	if pkt[0]>>6 != 2 {
		t.Fatalf("RTP version = %d, want 2", pkt[0]>>6)
	}
	if pkt[2] != 0x12 || pkt[3] != 0x34 {
		t.Fatalf("sequence = %x%x, want 0x1234", pkt[2], pkt[3])
	}

	// Non-multiple-of-188 must be rejected.
	if _, err := PackRTP(1, 0, buildTS(1, 0x01)[:100], false); err == nil {
		t.Fatal("PackRTP accepted a non-188 multiple payload")
	}
	// Too many TS packets must be rejected.
	if _, err := PackRTP(1, 0, buildTS(tspktsPerRTP+1, 0x01), false); err == nil {
		t.Fatal("PackRTP accepted an oversized payload")
	}
}

func TestSessionReorderAndNACK(t *testing.T) {
	var got [][]byte
	sess := NewSession("127.0.0.1:9999", Lifecycle{}, func(p []byte) { got = append(got, append([]byte(nil), p...)) })
	defer sess.Close()

	// The anchor packet (first observed) is delivered immediately.
	p0, _ := PackRTP(0, 1, buildTS(1, 0x10), false)
	if n, err := sess.FeedRTP(p0); err != nil || n < 0 {
		t.Fatalf("FeedRTP(p0): n=%d err=%v", n, err)
	}
	if len(got) != 1 || !bytes.Equal(got[0], buildTS(1, 0x10)) {
		t.Fatalf("anchor not delivered immediately: got %d packets", len(got))
	}

	// seq 2 arrives before seq 1: seq 1 is missing, seq 2 is buffered.
	p2, _ := PackRTP(2, 2, buildTS(1, 0x30), false)
	if n, err := sess.FeedRTP(p2); err != nil || n < 0 {
		t.Fatalf("FeedRTP(p2): n=%d err=%v", n, err)
	}
	if len(got) != 1 {
		t.Fatalf("reorder window emitted too early: got %d packets", len(got))
	}
	if st := sess.Status(); st.Lost != 1 {
		t.Fatalf("lost = %d, want 1", st.Lost)
	}

	// seq 1 arrives: the window drains 1 then 2 in order.
	p1, _ := PackRTP(1, 1, buildTS(1, 0x20), false)
	if n, err := sess.FeedRTP(p1); err != nil || n < 0 {
		t.Fatalf("FeedRTP(p1): n=%d err=%v", n, err)
	}
	if len(got) != 3 {
		t.Fatalf("reorder emitted %d packets, want 3", len(got))
	}
	if !bytes.Equal(got[1], buildTS(1, 0x20)) || !bytes.Equal(got[2], buildTS(1, 0x30)) {
		t.Fatal("reorder emitted out of order")
	}

	// NACK retransmission: remember a packet, then ask for it back.
	p3, _ := PackRTP(3, 3, buildTS(1, 0x40), false)
	sess.RememberOut(3, p3)
	if _, ok := sess.Retransmit(3); !ok {
		t.Fatal("Retransmit missed a remembered packet")
	}
	if st := sess.Status(); st.Recovered != 1 {
		t.Fatalf("recovered = %d, want 1", st.Recovered)
	}
	if _, ok := sess.Retransmit(0xFFFF); ok {
		t.Fatal("Retransmit returned a never-sent packet")
	}
}

func TestSessionStateMachine(t *testing.T) {
	var states []SessionState
	sess := NewSession("127.0.0.1:1", Lifecycle{
		OnStateChange: func(remote string, st SessionState) { states = append(states, st) },
	}, nil)
	if sess.State() != StateConnecting {
		t.Fatalf("initial state = %v, want connecting", sess.State())
	}
	sess.MarkActive()
	if sess.State() != StateActive {
		t.Fatalf("state after MarkActive = %v, want active", sess.State())
	}
	sess.Close()
	if sess.State() != StateClosed {
		t.Fatalf("state after Close = %v, want closed", sess.State())
	}
	if len(states) != 2 || states[0] != StateActive || states[1] != StateClosed {
		t.Fatalf("lifecycle = %v, want [active closed]", states)
	}
}

func TestEncodeDecodeNACK(t *testing.T) {
	pkt := EncodeNACK(0x11111111, 0x22222222, 0x0100, 0x0005)
	missing, err := DecodeNACK(pkt)
	if err != nil {
		t.Fatalf("DecodeNACK: %v", err)
	}
	// pid 0x0100 plus bits 0 and 2 set -> 0x0100, 0x0101, 0x0103.
	want := []uint16{0x0100, 0x0101, 0x0103}
	if len(missing) != len(want) {
		t.Fatalf("missing = %v, want %v", missing, want)
	}
	for i := range want {
		if missing[i] != want[i] {
			t.Fatalf("missing[%d] = %#x, want %#x", i, missing[i], want[i])
		}
	}
	if _, err := DecodeNACK([]byte{0, 1, 2, 3}); err == nil {
		t.Fatal("DecodeNACK accepted a short packet")
	}
}
