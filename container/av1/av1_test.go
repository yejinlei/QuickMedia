// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package av1

import (
	"bytes"
	"testing"

	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

func TestAV1RegistryAndRTPRoundTrip(t *testing.T) {
	cp, err := registry.SelectCodec(CodecID)
	if err != nil {
		t.Fatalf("SelectCodec(av1): %v", err)
	}
	p, err := cp.NewRTPPacker()
	if err != nil {
		t.Fatalf("NewRTPPacker: %v", err)
	}
	up, err := cp.NewRTPUnpacker()
	if err != nil {
		t.Fatalf("NewRTPUnpacker: %v", err)
	}

	// Synthetic AV1 keyframe (OBU_SEQUENCE_HEADER = 1 -> 1<<3 = 0x08) > 1 MTU
	frame := append([]byte{0x08, 0x0A, 0x00, 0x00}, bytes.Repeat([]byte{0x5A}, 2800)...)
	pkts, seq, _ := p.Pack(stream.NewUnit(&stream.Unit{
		Codec: CodecID, Kind: stream.KindVideo, Payload: frame, Key: true,
	}), 100, 90000)
	if len(pkts) < 3 || seq != uint16(100+len(pkts)) {
		t.Fatalf("expected >= 3 packets, got %d (seq=%d)", len(pkts), seq)
	}

	var got *stream.Unit
	for i, pkt := range pkts {
		marker := i == len(pkts)-1
		u, err := up.Unpack(pkt, uint16(100+i), 90000, marker)
		if err != nil {
			t.Fatalf("unpack %d: %v", i, err)
		}
		if marker {
			got = u
		}
	}
	if got == nil || !got.Key || !bytes.Equal(got.Payload, frame) {
		t.Fatalf("AV1 RTP roundtrip mismatch: got=%v", got)
	}
}
