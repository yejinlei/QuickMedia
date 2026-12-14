// Copyright 2026 QuickMedia. See LICENSE file at the repository root.

package wasmexport

import (
	"bytes"
	"testing"

	"github.com/yejinlei/quickmedia/container"
)

// TestParsePESStandardLayout verifies that the demux accepts a PES packet laid
// out the way FFmpeg and other mainstream muxers emit it: flags at [6] with the
// PTS-present bit set, PTS fields starting at [7], and the
// header_data_length byte after the PTS fields. This is the shape produced by
// external encoders, not by QuickMedia's own TSWriter, and it is the
// compatibility boundary that matters for qmwasm (which consumes arbitrary
// upstream TS).
func TestParsePESStandardLayout(t *testing.T) {
	// Standard PES with PTS, video stream_id 0xE0, payload "ABCDE".
	// [0-2] 00 00 01, [3] E0, [4-5] PES length, [6] 0x80 (PTS present),
	// [7-11] PTS (5 bytes), [12] header_data_length=0, [13+] payload.
	pes := []byte{
		0x00, 0x00, 0x01, 0xE0,
		0x00, 0x00,               // PES length (0 = unbounded)
		0x80,                     // flags: 10 = PTS present
		0x21, 0x00, 0x01, 0x00, 0x01, // PTS (5 bytes)
		0x00,                     // header_data_length = 0
		0x41, 0x42, 0x43, 0x44, 0x45, // "ABCDE"
	}
	payload, ok := container.ParsePES(pes)
	if !ok {
		t.Fatalf("ParsePES rejected standard PES layout")
	}
	if !bytes.Equal(payload, []byte("ABCDE")) {
		t.Fatalf("payload mismatch: got %q", payload)
	}
}

// TestParsePESStandardNoPTS covers a standard PES without PTS/DTS, where the
// header_data_length byte sits at [7].
func TestParsePESStandardNoPTS(t *testing.T) {
	pes := []byte{
		0x00, 0x00, 0x01, 0xE0,
		0x00, 0x00,
		0x00, // flags: 00 = no PTS/DTS
		0x02, // header_data_length = 2
		0xAA, 0xBB, // two header data bytes
		0x41, 0x42, // "AB"
	}
	payload, ok := container.ParsePES(pes)
	if !ok {
		t.Fatalf("ParsePES rejected standard no-PTS PES")
	}
	if !bytes.Equal(payload, []byte("AB")) {
		t.Fatalf("payload mismatch: got %q", payload)
	}
}

// TestParsePESQuickMediaLayout verifies QuickMedia's own TSWriter layout is
// still accepted, so the fix does not regress the mux/demux pair.
func TestParsePESQuickMediaLayout(t *testing.T) {
	// QuickMedia TSWriter emits: [6]=flags, [7]=0x00 reserved, [8]=dataLen.
	pes := []byte{
		0x00, 0x00, 0x01, 0xE0,
		0x00, 0x00,
		0x80, // flags
		0x00, // reserved
		0x00, // dataLen = 0
		0x41, 0x42, 0x43, // "ABC"
	}
	payload, ok := container.ParsePES(pes)
	if !ok {
		t.Fatalf("ParsePES rejected QuickMedia layout")
	}
	if !bytes.Equal(payload, []byte("ABC")) {
		t.Fatalf("payload mismatch: got %q", payload)
	}
}
