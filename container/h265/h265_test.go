// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package h265

import (
	"bytes"
	"encoding/binary"
	"testing"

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
