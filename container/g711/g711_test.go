// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package g711

import (
	"bytes"
	"testing"

	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

func TestG711PCMAAndPCMURegistryAndRTP(t *testing.T) {
	for _, id := range []stream.CodecID{CodecPCMA, CodecPCMU} {
		cp, err := registry.SelectCodec(id)
		if err != nil {
			t.Fatalf("SelectCodec(%s): %v", id, err)
		}
		p, _ := cp.NewRTPPacker()
		up, _ := cp.NewRTPUnpacker()
		// 20ms of 8kHz G.711 audio = 160 bytes
		frame := bytes.Repeat([]byte{0xD5}, 160)
		pkts, seq, _ := p.Pack(stream.NewUnit(&stream.Unit{
			Codec: id, Kind: stream.KindAudio, Payload: frame, Key: true,
		}), 1, 8000)
		if len(pkts) != 1 || seq != 2 {
			t.Fatalf("%s pack failed: pkts=%d seq=%d", id, len(pkts), seq)
		}
		got, err := up.Unpack(pkts[0], 1, 8000, true)
		if err != nil || got == nil || !got.Key || !bytes.Equal(got.Payload, frame) {
			t.Fatalf("%s unpack mismatch: err=%v got=%v", id, err, got)
		}
	}

	// Verify A-law / u-law silence bytes decode near 0 PCM
	if v := DecodeALawSample(0xD5); v < -16 || v > 16 {
		t.Fatalf("A-law silence decoded to %d, want near 0", v)
	}
	if v := DecodeULawSample(0xFF); v != 0 {
		t.Fatalf("u-law silence decoded to %d, want 0", v)
	}
}
