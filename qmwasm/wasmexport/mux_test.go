// Copyright 2026 QuickMedia. See LICENSE file at the repository root.

package wasmexport

import (
	"bytes"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// muxTestUnits builds a two-frame H.264 video stream with an IDR key frame
// followed by an inter frame. The payloads are AVCC (length-prefixed), the form
// a VideoEncoder chunk carries; MuxTS converts to Annex-B and MuxFLV carries
// AVCC directly.
func muxTestUnits() []stream.Unit {
	// SPS|PPS|IDR as an AVCC access unit.
	avcc := container.EncodeAU([][]byte{
		{0x67, 0x42, 0x00, 0x1E, 0xF0, 0x00, 0x00, 0x00, 0x40}, // SPS
		{0x68, 0xCE, 0x0C, 0x44},                               // PPS
		{0x65, 0x88, 0x84, 0x00, 0x00, 0x30},                   // IDR
	})
	// Non-IDR slice.
	slice := container.EncodeAU([][]byte{
		{0x41, 0x9A, 0x00, 0x00, 0x30},
	})
	base := time.Unix(1700000000, 0)
	return []stream.Unit{
		{Codec: "h264", Kind: stream.KindVideo, Payload: avcc, PTS: base, DTS: base, Key: true},
		{Codec: "h264", Kind: stream.KindVideo, Payload: slice, PTS: base.Add(40 * time.Millisecond), DTS: base.Add(40 * time.Millisecond), Key: false},
	}
}

// TestMuxTSPlayable verifies that MuxTS emits a stream a demuxer can actually
// read: PAT/PMT present, correct stream type, and the video PES recovered with
// a zero-based PTS.
func TestMuxTSPlayable(t *testing.T) {
	units := muxTestUnits()
	ts := MuxTS(units)
	if len(ts) == 0 {
		t.Fatal("MuxTS returned empty")
	}
	// The stream must begin with the PAT/PMT sync packets: they are emitted on
	// the PAT PID (0x0001) and PMT PID (0x0101) before the first PES. Scan for
	// both PIDs so a reordering in the writer does not break the test.
	seenPAT, seenPMT := false, false
	pkts := container.ParseTS(ts)
	for _, pkt := range pkts {
		h := container.ParseTSHeader(pkt)
		if h.PID == 0x0001 {
			seenPAT = true
		}
		if h.PID == 0x0101 {
			seenPMT = true
		}
	}
	if !seenPAT || !seenPMT {
		t.Fatalf("PAT/PMT missing: PAT=%v PMT=%v", seenPAT, seenPMT)
	}

	pes, _ := ReassembleTSWithCount(ts)
	if len(pes) == 0 {
		t.Fatal("MuxTS produced no PES")
	}
	// The first PES must be the video stream with a zero-anchored PTS.
	first := pes[0]
	if first.StreamID != 0xE0 {
		t.Fatalf("streamId=%#x, want 0xE0", first.StreamID)
	}
	// The MuxTS writer anchors at the first unit PTS, so the first PES should
	// land near zero on the 90 kHz clock.
	if first.PTS > 1000 {
		t.Fatalf("first PTS not anchored: %d", first.PTS)
	}
	// Reassembled payload must be Annex-B (SPS NAL 0x67 present).
	if !bytes.Contains(first.Data, []byte{0x00, 0x00, 0x00, 0x01, 0x67}) {
		t.Fatalf("payload is not Annex-B: % x", first.Data[:min(16, len(first.Data))])
	}
}

// TestMuxFLVPlayable verifies MuxFLV emits a complete FLV file with a header
// and parseable video tags.
func TestMuxFLVPlayable(t *testing.T) {
	units := muxTestUnits()
	flv := MuxFLV(units)
	if len(flv) < 13 || flv[0] != 'F' || flv[1] != 'L' || flv[2] != 'V' {
		t.Fatalf("MuxFLV header = % x, want FLV", flv[:min(3, len(flv))])
	}
	bodies, types, err := container.ParseFLVTags(flv)
	if err != nil {
		t.Fatalf("parse MuxFLV: %v", err)
	}
	if len(bodies) == 0 {
		t.Fatal("MuxFLV produced no tags")
	}
	hasSetup, hasVideo := false, false
	for i, typ := range types {
		if typ != 0x09 {
			continue
		}
		if _, _, ok := container.ParseAVCSetupTag(bodies[i]); ok {
			hasSetup = true
		} else {
			hasVideo = true
		}
	}
	if !hasSetup {
		t.Fatalf("MuxFLV missing AVC setup tag (SPS/PPS), types=%v", types)
	}
	if !hasVideo {
		t.Fatalf("MuxFLV has no coded video tag, types=%v", types)
	}
	// Video tag bodies must be AVCC (length-prefixed) — ParseTagBody returns
	// the access unit payload, and its first four bytes are the first NAL
	// length. Re-parsing as an access unit must yield a video NAL (SPS=7 or
	// IDR=5 for the key frame, P-slice=1 for the inter frame).
	for i, typ := range types {
		if typ != 0x09 {
			continue
		}
		if payload, ok := container.ParseTagBody(bodies[i]); ok {
			if nals := container.ParseAU(payload); len(nals) > 0 {
				nt := nals[0].Type
				if nt != 7 && nt != 5 && nt != 1 {
					t.Fatalf("unexpected first NAL type %d", nt)
				}
			}
		}
	}
}
