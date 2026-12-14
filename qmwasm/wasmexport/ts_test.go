// Copyright 2026 QuickMedia. See LICENSE file at the repository root.

package wasmexport

import (
	"bytes"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// TestReassembleTSCrossPacket verifies that a video PES that spans multiple
// 188-byte transport packets is reassembled into the original elementary
// stream payload. This is the property that a naive PUSI-only reader breaks.
func TestReassembleTSCrossPacket(t *testing.T) {
	// Build a payload larger than one 188-byte packet so the PES necessarily
	// spans several transport packets.
	payload := make([]byte, 2000)
	for i := range payload {
		payload[i] = byte(i * 7)
	}
	anchor := time.Unix(1700000000, 0)
	u := &stream.Unit{
		Codec:   "h264",
		Kind:    stream.KindVideo,
		Payload: payload,
		PTS:     anchor,
		DTS:     anchor,
		Key:     true,
	}
	w := container.NewTSWriter(container.TSConfig{})
	var buf []byte
	for _, pkt := range w.Pack(u) {
		buf = append(buf, pkt...)
	}

	got := ReassembleTS(buf)
	if len(got) == 0 {
		t.Fatalf("ReassembleTS returned no PES")
	}
	if !bytes.Equal(got[0].Data, payload) {
		t.Fatalf("payload mismatch: got %d bytes, want %d", len(got[0].Data), len(payload))
	}
}
