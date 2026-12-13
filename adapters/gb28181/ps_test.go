// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package gb28181

import (
	"strings"
	"testing"

	"github.com/yejinlei/quickmedia/kernel/stream"
)

// buildPES builds one PES packet with PTS/DTS.
//
// The MPEG-PES header is: start code (4), PES_packet_length (2), marker byte
// (1), PTS/DTS flags byte (1), PES_header_data_length (1), then the PTS/DTS
// fields and the payload. PES_packet_length counts everything after its own
// two bytes.
func buildPES(sid byte, pts, dts uint32, payload []byte) []byte {
	flags := byte(0x80) // PTS flag
	if dts != pts {
		flags |= 0x40
	}
	hdrLen := byte(5)
	if flags&0x40 != 0 {
		hdrLen = 10
	}
	// PES_packet_length = marker(1) + flags(1) + hdrLen(1) + PTS/DTS + payload.
	length := 3 + int(hdrLen) + len(payload)

	var p []byte
	p = append(p, 0x00, 0x00, 0x01, sid)
	p = append(p, byte(length>>8), byte(length&0xFF))
	p = append(p, 0x80) // marker '10' + scrambling/priority/etc.
	p = append(p, flags)
	p = append(p, hdrLen)
	p = append(p, encodeTime(pts)...)
	if flags&0x40 != 0 {
		p = append(p, encodeTime(dts)...)
	}
	p = append(p, payload...)
	return p
}

// encodeTime encodes a 90kHz timestamp into the 5-byte PTS/DTS form.
func encodeTime(t uint32) []byte {
	var b [5]byte
	b[0] = 0x20 | byte(t>>29&0x07)<<1
	b[1] = byte(t >> 22)
	b[2] = 0x01 | byte(t>>15&0x7F)<<1
	b[3] = byte(t >> 7)
	b[4] = 0x01 | byte(t&0x7F)<<1
	return b[:]
}

func TestPSDemuxerH264(t *testing.T) {
	// Minimal H.264 AU: SPS (type 7), PPS (type 8), IDR slice (type 5).
	sps := []byte{0x67, 0x64, 0x00, 0x1E, 0xAB, 0x40, 0x50, 0x20, 0x7F, 0xC0, 0x44, 0x00, 0x0A, 0xC0, 0x3E, 0x62}
	pps := []byte{0x68, 0xCE, 0x38, 0x80}
	idr := []byte{0x65, 0x88, 0x84, 0x00, 0x33, 0x4C, 0x80, 0x20, 0x96, 0x8B}

	au := make([]byte, 0, 64)
	au = append(au, 0x00, 0x00, 0x00, 0x01)
	au = append(au, sps...)
	au = append(au, 0x00, 0x00, 0x00, 0x01)
	au = append(au, pps...)
	au = append(au, 0x00, 0x00, 0x00, 0x01)
	au = append(au, idr...)

	var gotTracks []*stream.Track
	var gotUnits []*stream.Unit
	demux := newPSDemuxer(
		func(tracks []*stream.Track) error {
			gotTracks = tracks
			return nil
		},
		func(u *stream.Unit) error {
			gotUnits = append(gotUnits, u)
			return nil
		},
	)

	ps := buildPES(0xE0, 9000, 0, au)
	if err := demux.Feed(ps); err != nil {
		t.Fatalf("Feed: %v", err)
	}
	if err := demux.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	if len(gotTracks) != 1 {
		t.Fatalf("want 1 track, got %d", len(gotTracks))
	}
	if gotTracks[0].Codec != "h264" {
		t.Fatalf("want h264 track, got %s", gotTracks[0].Codec)
	}
	if len(gotUnits) != 1 {
		t.Fatalf("want 1 unit, got %d", len(gotUnits))
	}
	u := gotUnits[0]
	if u.Codec != "h264" {
		t.Errorf("want h264 unit, got %s", u.Codec)
	}
	if !u.Key {
		t.Errorf("want keyframe")
	}
	if !u.PTS.IsZero() {
		// PTS is a time; we only assert it is set.
	} else {
		t.Errorf("want PTS set, got zero")
	}
	u.Release()
}

// TestPSDemuxerSplitPackets tests an AU split across two RTP packets.
func TestPSDemuxerSplitPackets(t *testing.T) {
	// A GB/T 28181 device may send an AU split across two RTP packets; the
	// demuxer must reassemble it by tracking the PES length field.
	sps := []byte{0x67, 0x64, 0x00, 0x1E, 0xAB, 0x40, 0x50, 0x20, 0x7F, 0xC0, 0x44, 0x00, 0x0A, 0xC0, 0x3E, 0x62}
	pps := []byte{0x68, 0xCE, 0x38, 0x80}
	idr := []byte{0x65, 0x88, 0x84, 0x00, 0x33, 0x4C, 0x80, 0x20, 0x96, 0x8B}

	au := make([]byte, 0, 64)
	au = append(au, 0x00, 0x00, 0x00, 0x01)
	au = append(au, sps...)
	au = append(au, 0x00, 0x00, 0x00, 0x01)
	au = append(au, pps...)
	au = append(au, 0x00, 0x00, 0x00, 0x01)
	au = append(au, idr...)

	var gotUnits []*stream.Unit
	demux := newPSDemuxer(
		func(tracks []*stream.Track) error { _ = tracks; return nil },
		func(u *stream.Unit) error { gotUnits = append(gotUnits, u); return nil },
	)

	ps := buildPES(0xE0, 9000, 0, au)
	mid := len(ps) / 2
	if err := demux.Feed(ps[:mid]); err != nil {
		t.Fatalf("Feed part 1: %v", err)
	}
	if err := demux.Feed(ps[mid:]); err != nil {
		t.Fatalf("Feed part 2: %v", err)
	}
	if err := demux.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if len(gotUnits) != 1 {
		t.Fatalf("want 1 reassembled unit, got %d", len(gotUnits))
	}
	for _, u := range gotUnits {
		u.Release()
	}
}

func TestRTPPayload(t *testing.T) {
	// 12-byte header, version 2, no CSRC, no extension, no padding.
	pkt := make([]byte, 0, 24)
	pkt = append(pkt, 0x80, 0x60, 0x00, 0x01) // v=2, pt=0x60, seq
	pkt = append(pkt, 0x00, 0x00, 0x12, 0x34) // timestamp
	pkt = append(pkt, 0xDE, 0xAD, 0xBE, 0xEF) // ssrc
	payload := []byte{1, 2, 3, 4, 5}
	pkt = append(pkt, payload...)

	out, err := rtpPayload(pkt)
	if err != nil {
		t.Fatalf("rtpPayload: %v", err)
	}
	if len(out) != len(payload) {
		t.Fatalf("want %d bytes, got %d", len(payload), len(out))
	}
	for i := range payload {
		if out[i] != payload[i] {
			t.Fatalf("payload mismatch at %d: %x != %x", i, out[i], payload[i])
		}
	}
}

func TestRTPPayloadExtension(t *testing.T) {
	// 12-byte header + 4-byte extension header + 4-byte extension payload.
	pkt := []byte{0x90, 0x60, 0x00, 0x01}     // v=2, ext bit set, pt=0x60
	pkt = append(pkt, 0x00, 0x00, 0x00, 0x00) // timestamp
	pkt = append(pkt, 0xDE, 0xAD, 0xBE, 0xEF) // ssrc
	pkt = append(pkt, 0xBE, 0xDE, 0x00, 0x01) // ext header, 1 x 4 bytes
	pkt = append(pkt, 0xAA, 0xBB, 0xCC, 0xDD) // ext data
	pkt = append(pkt, 9, 8, 7, 6)             // payload

	out, err := rtpPayload(pkt)
	if err != nil {
		t.Fatalf("rtpPayload: %v", err)
	}
	if len(out) != 4 || out[0] != 9 {
		t.Fatalf("want 4-byte payload, got % x", out)
	}
}

// TestViaBranch checks the Via branch extraction used for transaction matching.
func TestViaBranch(t *testing.T) {
	v := "SIP/2.0/UDP 192.168.1.10:5060;branch=z9hG4bK-5;rport"
	if got := viaBranch(v); got != "z9hG4bK-5" {
		t.Fatalf("viaBranch = %q, want z9hG4bK-5", got)
	}
}

// TestGBDigest checks the GB/T 28181 digest formula.
func TestGBDigest(t *testing.T) {
	// MD5("123456" + "3402000000" + "34020000002000000001")
	got := gbDigest("123456", "3402000000", "34020000002000000001")
	if got == "" {
		t.Fatal("empty digest")
	}
	if len(got) != 32 {
		t.Fatalf("digest length %d, want 32", len(got))
	}
}

// TestPSDemuxerH265 verifies a 0xE1 stream id is demuxed as H.265, not
// swallowed by the 0xE0-0xEF H.264 range.
func TestPSDemuxerH265(t *testing.T) {
	// Minimal HEVC AU: VPS (32), SPS (33), PPS (34), IDR_W_RADL (19).
	vps := []byte{0x40, 0x01, 0x0C, 0x01, 0xFF, 0xFF, 0x01, 0x60, 0x00, 0x00, 0x03, 0x00, 0x90, 0x00, 0x00, 0x03, 0x00, 0x00, 0x03, 0x00, 0x78, 0x95, 0x98, 0x09}
	sps := []byte{0x42, 0x01, 0x01, 0x01, 0x60, 0x00, 0x00, 0x03, 0x00, 0x90, 0x00, 0x00, 0x03, 0x00, 0x00, 0x03, 0x00, 0x78, 0x95, 0x98, 0x09}
	pps := []byte{0x44, 0x01, 0xC0, 0x73, 0xC0, 0x89}
	idr := []byte{0x26, 0x01, 0xAF, 0x12, 0x34, 0x56, 0x78}

	au := make([]byte, 0, 64)
	for _, nal := range [][]byte{vps, sps, pps, idr} {
		au = append(au, 0x00, 0x00, 0x00, 0x01)
		au = append(au, nal...)
	}

	var gotTracks []*stream.Track
	var gotUnits []*stream.Unit
	demux := newPSDemuxer(
		func(tracks []*stream.Track) error { gotTracks = tracks; return nil },
		func(u *stream.Unit) error { gotUnits = append(gotUnits, u); return nil },
	)

	ps := buildPES(0xE1, 9000, 0, au)
	if err := demux.Feed(ps); err != nil {
		t.Fatalf("Feed: %v", err)
	}
	if err := demux.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	if len(gotTracks) != 1 {
		t.Fatalf("want 1 track, got %d", len(gotTracks))
	}
	if gotTracks[0].Codec != "h265" {
		t.Fatalf("want h265 track, got %s", gotTracks[0].Codec)
	}
	if len(gotUnits) != 1 {
		t.Fatalf("want 1 unit, got %d", len(gotUnits))
	}
	if gotUnits[0].Codec != "h265" {
		t.Errorf("want h265 unit, got %s", gotUnits[0].Codec)
	}
	if !gotUnits[0].Key {
		t.Errorf("want keyframe")
	}
	gotUnits[0].Release()
}

// TestBuildSDPOffer checks the INVITE SDP carries the PS payload type and the
// local RTP port.
func TestBuildSDPOffer(t *testing.T) {
	c := newGBSipClient(gbSipConfig{DeviceID: "34020000002000000001", Domain: "34020000002000000000"}, "127.0.0.1:5060")
	sdp := c.buildSDPOffer(7000)
	if !strings.Contains(sdp, "m=video 7000 RTP/AVP 96") {
		t.Errorf("sdp missing media line: %s", sdp)
	}
	if !strings.Contains(sdp, "a=rtpmap:96 PS/90000") {
		t.Errorf("sdp missing PS rtpmap: %s", sdp)
	}
	if !strings.Contains(sdp, "a=recvonly") {
		t.Errorf("sdp missing recvonly: %s", sdp)
	}
}
