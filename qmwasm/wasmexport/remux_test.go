// Copyright 2026 QuickMedia. See LICENSE file at the repository root.

package wasmexport

import (
	"testing"

	"github.com/yejinlei/quickmedia/container"
)

// buildTestTS builds a minimal MPEG-TS stream with one H.264 video PES using
// the standard ISO/IEC 13818-1 PES layout. The payload is an Annex-B access
// unit containing SPS, PPS, and an IDR slice, so the FLV output should carry a
// key frame.
func buildTestTS(t *testing.T) []byte {
	t.Helper()
	// Annex-B access unit: SPS | PPS | IDR.
	nal := func(b byte, data []byte) []byte {
		out := append([]byte{0, 0, 0, 1, b}, data...)
		return out
	}
	var au []byte
	au = append(au, nal(0x67, []byte{0x42, 0x00, 0x1E, 0xF0, 0x00, 0x00, 0x00, 0x40})...) // SPS
	au = append(au, nal(0x68, []byte{0xCE, 0x0C, 0x44})...)                              // PPS
	au = append(au, nal(0x65, []byte{0x88, 0x84, 0x00, 0x00, 0x30})...)                  // IDR

	pes := make([]byte, 0, 14+len(au))
	pes = append(pes, 0x00, 0x00, 0x01, 0xE0)
	pesLen := 0 + 5 + len(au)
	pes = append(pes, byte(pesLen>>8), byte(pesLen))
	pes = append(pes, 0x80) // '10' + flags
	pes = append(pes, 0x80) // PTS_DTS_flags=10 (PTS only)
	pes = append(pes, 0x05) // PES_header_data_length
	// PTS = 900000 (10s at 90kHz)
	pes = append(pes, 0x21, 0x00, 0x37, 0x77, 0x41)
	pes = append(pes, au...)

	// Split across 184-byte TS payloads.
	const pid = 0x1000
	var out []byte
	for off := 0; off < len(pes); off += 184 {
		pkt := make([]byte, 188)
		pkt[0] = 0x47
		pkt[1] = byte((pid>>8)&0x1F) | 0x40 // PUSI on first
		pkt[2] = byte(pid & 0xFF)
		n := len(pes) - off
		if n > 184 {
			n = 184
		}
		copy(pkt[4:], pes[off:off+n])
		out = append(out, pkt...)
	}
	return out
}

func TestTS2FLV(t *testing.T) {
	ts := buildTestTS(t)
	flv := TS2FLV(ts)
	if len(flv) == 0 {
		t.Fatal("TS2FLV returned empty output")
	}
	if flv[0] != 'F' || flv[1] != 'L' || flv[2] != 'V' {
		t.Fatalf("FLV header = % x, want 'FLV'", flv[:3])
	}
	// The remuxed FLV must re-parse into at least one video tag.
	bodies, types, err := container.ParseFLVTags(flv)
	if err != nil {
		t.Fatalf("parse remuxed FLV: %v", err)
	}
	if len(bodies) == 0 {
		t.Fatal("remuxed FLV has no tags")
	}
	hasVideo := false
	for _, typ := range types {
		if typ == 0x09 {
			hasVideo = true
		}
	}
	if !hasVideo {
		t.Fatalf("remuxed FLV has no video tag, types=%v", types)
	}
}

func TestFLV2TS(t *testing.T) {
	// Build a complete FLV file from the TS2FLV output, then remux back to TS.
	ts := buildTestTS(t)
	flv := TS2FLV(ts)
	out := FLV2TS(flv)
	if len(out) == 0 {
		t.Fatal("FLV2TS returned empty output")
	}
	// The remuxed TS must re-parse into at least one PES.
	pes, _ := ReassembleTSWithCount(out)
	if len(pes) == 0 {
		t.Fatal("remuxed TS has no PES")
	}
}

func TestTS2FLVThenBack(t *testing.T) {
	// Round-trip: TS -> FLV -> TS. The second TS must still carry a video PES.
	ts := buildTestTS(t)
	flv := TS2FLV(ts)
	ts2 := FLV2TS(flv)
	pes, _ := ReassembleTSWithCount(ts2)
	foundVideo := false
	for _, p := range pes {
		if p.StreamID == 0xE0 {
			foundVideo = true
		}
	}
	if !foundVideo {
		t.Fatalf("round-trip TS lost video PES, pes=%d", len(pes))
	}
}
