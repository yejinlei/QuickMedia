// Copyright 2026 QuickMedia. See LICENSE file at the repository root.

package wasmexport

import (
	"bytes"
	"testing"

	"github.com/yejinlei/quickmedia/container"
)

// TestParsePESStandardLayout verifies that the demux accepts a PES packet laid
// out the way FFmpeg and other mainstream muxers emit it: the '10' flags at [6],
// PTS_DTS_flags at [7], PES_header_data_length at [8], and PTS starting at [9].
// This is the shape produced by external encoders, not by QuickMedia's own
// TSWriter, and it is the compatibility boundary that matters for qmwasm (which
// consumes arbitrary upstream TS).
func TestParsePESStandardLayout(t *testing.T) {
	// Standard PES with PTS, video stream_id 0xE0, payload "ABCDE".
	// [0-2] 00 00 01, [3] E0, [4-5] PES length, [6] 0x80 ('10' flags),
	// [7] 0x80 (PTS_DTS_flags = 10), [8] 0x00 (header_data_length),
	// [9-13] PTS (5 bytes), [14+] payload.
	pes := []byte{
		0x00, 0x00, 0x01, 0xE0,
		0x00, 0x00,               // PES length (0 = unbounded)
		0x80,                     // '10' + flags
		0x80,                     // PTS_DTS_flags = 10 (PTS present)
		0x05,                     // PES_header_data_length = 5 (PTS)
		0x21, 0x00, 0x01, 0x00, 0x01, // PTS (5 bytes)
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
// PTS_DTS_flags at [7] is 00 and PES_header_data_length sits at [8].
func TestParsePESStandardNoPTS(t *testing.T) {
	pes := []byte{
		0x00, 0x00, 0x01, 0xE0,
		0x00, 0x00,
		0x80, // '10' + flags
		0x00, // PTS_DTS_flags = 00 (no PTS/DTS)
		0x02, // PES_header_data_length = 2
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
