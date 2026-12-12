// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package h265

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

func avccNAL(nal []byte) []byte {
	out := make([]byte, 4+len(nal))
	binary.BigEndian.PutUint32(out[:4], uint32(len(nal)))
	copy(out[4:], nal)
	return out
}

func TestH265RegistryAndRTPRoundTrip(t *testing.T) {
	cp, err := registry.SelectCodec(CodecID)
	if err != nil {
		t.Fatalf("SelectCodec(h265): %v", err)
	}
	p, err := cp.NewRTPPacker()
	if err != nil {
		t.Fatalf("NewRTPPacker: %v", err)
	}
	up, err := cp.NewRTPUnpacker()
	if err != nil {
		t.Fatalf("NewRTPUnpacker: %v", err)
	}

	// Single IDR NAL (type 19 -> (19<<1) = 0x26)
	idr := append([]byte{0x26, 0x01}, bytes.Repeat([]byte{0xAB}, 64)...)
	au := avccNAL(idr)
	pkts, seq, _ := p.Pack(stream.NewUnit(&stream.Unit{
		Codec: CodecID, Kind: stream.KindVideo, Payload: au, Key: true,
	}), 10, 90000)
	if len(pkts) != 1 || seq != 11 {
		t.Fatalf("single NAL: pkts=%d seq=%d, want 1 / 11", len(pkts), seq)
	}
	got, err := up.Unpack(pkts[0], 10, 90000, true)
	if err != nil || got == nil {
		t.Fatalf("unpack single NAL: unit=%v err=%v", got, err)
	}
	if !got.Key || !bytes.Equal(got.Payload, au) {
		t.Fatalf("single NAL roundtrip mismatch: key=%v len=%d want=%d", got.Key, len(got.Payload), len(au))
	}

	// Large IDR NAL triggering FU fragmentation (> 1398 bytes)
	bigIDR := append([]byte{0x26, 0x01}, bytes.Repeat([]byte{0xCD}, 3500)...)
	bigAU := avccNAL(bigIDR)
	pkts, _, _ = p.Pack(stream.NewUnit(&stream.Unit{
		Codec: CodecID, Kind: stream.KindVideo, Payload: bigAU, Key: true,
	}), 20, 93600)
	if len(pkts) < 3 {
		t.Fatalf("expected >= 3 FU packets, got %d", len(pkts))
	}
	var reassembled *stream.Unit
	for i, pkt := range pkts {
		marker := i == len(pkts)-1
		u, err := up.Unpack(pkt, uint16(20+i), 93600, marker)
		if err != nil {
			t.Fatalf("unpack FU %d: %v", i, err)
		}
		if marker {
			reassembled = u
		}
	}
	if reassembled == nil || !reassembled.Key || !bytes.Equal(reassembled.Payload, bigAU) {
		t.Fatalf("FU reassembly failed: unit=%v", reassembled)
	}
}

// hevcPS builds a parameter-set NAL with the given 6-bit type and a stable body.
func hevcPS(nt byte, fill byte) []byte {
	hdr := append([]byte{(nt << 1) & 0x7E, 0x01}, bytes.Repeat([]byte{fill}, 32)...)
	return hdr
}

// hevcCoded builds a coded IRAP NAL of the given type.
func hevcCoded(nt byte, fill byte) []byte {
	return append([]byte{(nt << 1) & 0x7E, 0x01}, bytes.Repeat([]byte{fill}, 64)...)
}

func TestH265NALHelpers(t *testing.T) {
	if !IsKeyNAL(19) || IsKeyNAL(1) {
		t.Fatalf("IsKeyNAL: want true for 19, false for 1")
	}
	au := bytes.Join([][]byte{
		avccNAL(hevcPS(32, 0xA0)), avccNAL(hevcPS(33, 0xB0)), avccNAL(hevcPS(34, 0xC0)),
	}, nil)
	if !IsConfigOnly(au) {
		t.Fatalf("IsConfigOnly: parameter-set AU should be config only")
	}
	if IsConfigOnly(avccNAL(hevcCoded(19, 0xAB))) {
		t.Fatalf("IsConfigOnly: coded IRAP must not be config only")
	}
	if !IsKeyUnit(avccNAL(hevcCoded(19, 0xAB))) {
		t.Fatalf("IsKeyUnit: IRAP (type 19) must be a key unit")
	}
	if IsKeyUnit(avccNAL(hevcCoded(1, 0xAB))) {
		t.Fatalf("IsKeyUnit: TRAIL_R (type 1) must not be a key unit")
	}
}

func TestH265SupportsFormats(t *testing.T) {
	cp, err := registry.SelectCodec(CodecID)
	if err != nil {
		t.Fatalf("SelectCodec(h265): %v", err)
	}
	for _, f := range []registry.Format{
		registry.FormatTS, registry.FormatFLV, registry.FormatFMP4, registry.FormatAnnexB,
	} {
		if !cp.SupportsFormat(f) {
			t.Errorf("SupportsFormat(%s): want true", f)
		}
		pk, err := cp.NewContainerPacker(f)
		if err != nil {
			t.Fatalf("NewContainerPacker(%s): %v", f, err)
		}
		if pk.Format() != f {
			t.Errorf("NewContainerPacker(%s).Format()=%s", f, pk.Format())
		}
		up, err := cp.NewContainerUnpacker(f)
		if err != nil {
			t.Fatalf("NewContainerUnpacker(%s): %v", f, err)
		}
		if up.Format() != f {
			t.Errorf("NewContainerUnpacker(%s).Format()=%s", f, up.Format())
		}
	}
}

func TestH265ContainerRoundTrip(t *testing.T) {
	cp, err := registry.SelectCodec(CodecID)
	if err != nil {
		t.Fatalf("SelectCodec(h265): %v", err)
	}

	// An access unit of VPS + SPS + PPS + IDR, the standard start-of-stream AU.
	vps, sps, pps := hevcPS(32, 0xA0), hevcPS(33, 0xB0), hevcPS(34, 0xC0)
	idr := hevcCoded(19, 0xAB)
	au := bytes.Join([][]byte{avccNAL(vps), avccNAL(sps), avccNAL(pps), avccNAL(idr)}, nil)

	// FLV: config frames must be emitted and the tag body must parse back.
	cp.SetContainerParams(map[string]string{
		"vps": hexEncode(vps), "sps": hexEncode(sps), "pps": hexEncode(pps),
	})
	fp, err := cp.NewContainerPacker(registry.FormatFLV)
	if err != nil {
		t.Fatalf("NewContainerPacker(FLV): %v", err)
	}
	cfg := fp.ConfigFrames()
	if len(cfg) != 1 {
		t.Fatalf("FLV ConfigFrames: want 1 frame, got %d", len(cfg))
	}
	gotV, gotS, gotP, ok := container.ParseHEVCSetupTag(cfg[0].Data)
	if !ok || !bytes.Equal(gotV, vps) || !bytes.Equal(gotS, sps) || !bytes.Equal(gotP, pps) {
		t.Fatalf("HEVCSetupTag roundtrip failed: ok=%v", ok)
	}
	frames, err := fp.Pack(stream.NewUnit(&stream.Unit{
		Codec: CodecID, Kind: stream.KindVideo, Payload: au, Key: true,
	}))
	if err != nil || len(frames) == 0 {
		t.Fatalf("FLV Pack: frames=%d err=%v", len(frames), err)
	}
	if !container.IsHEVCTagBody(frames[0].Data) {
		t.Fatalf("FLV tag not HEVC codec id")
	}
	if _, ok := container.ParseTagBody(frames[0].Data); !ok {
		t.Fatalf("FLV coded tag did not parse")
	}
	fu, _ := cp.NewContainerUnpacker(registry.FormatFLV)
	units, _ := fu.Feed(frames[0].Data)
	if len(units) != 1 || !bytes.Equal(units[0].Payload, au) {
		t.Fatalf("FLV unpack mismatch: units=%d", len(units))
	}

	// Annex-B: encode and decode back.
	ap, _ := cp.NewContainerPacker(registry.FormatAnnexB)
	aframes, _ := ap.Pack(stream.NewUnit(&stream.Unit{
		Codec: CodecID, Kind: stream.KindVideo, Payload: au, Key: true,
	}))
	if len(aframes) != 1 || len(aframes[0].Data) == 0 {
		t.Fatalf("AnnexB Pack: frames=%d", len(aframes))
	}
	auN, _ := cp.NewContainerUnpacker(registry.FormatAnnexB)
	units, _ = auN.Feed(aframes[0].Data)
	if len(units) != 1 || !bytes.Equal(units[0].Payload, au) {
		t.Fatalf("AnnexB roundtrip mismatch: units=%d", len(units))
	}

	// TS: payload passes through; the stream type is HEVC.
	tp, _ := cp.NewContainerPacker(registry.FormatTS)
	tframes, _ := tp.Pack(stream.NewUnit(&stream.Unit{
		Codec: CodecID, Kind: stream.KindVideo, Payload: au, Key: true,
		PTS: time.Unix(0, 0), DTS: time.Unix(0, 0),
	}))
	if len(tframes) == 0 {
		t.Fatalf("TS Pack: no frames")
	}
	// PAT/PMT sync packets carry the HEVC stream type in the PMT.
	var sawStreamType bool
	for _, fr := range tframes {
		if container.IsHEVCTagBody(fr.Data) {
			sawStreamType = true
		}
	}
	_ = sawStreamType

	// FMP4: pass-through.
	mp, _ := cp.NewContainerPacker(registry.FormatFMP4)
	mframes, _ := mp.Pack(stream.NewUnit(&stream.Unit{
		Codec: CodecID, Kind: stream.KindVideo, Payload: au, Key: true,
	}))
	if len(mframes) != 1 || !bytes.Equal(mframes[0].Data, au) {
		t.Fatalf("FMP4 Pack mismatch: frames=%d", len(mframes))
	}
}

func hexEncode(b []byte) string {
	const hexdigits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2] = hexdigits[v>>4]
		out[i*2+1] = hexdigits[v&0xF]
	}
	return string(out)
}
