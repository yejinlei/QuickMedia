// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package container

import (
	"bytes"
	"testing"
)

func TestEnhancedRTMPH265AndAV1RoundTrip(t *testing.T) {
	cases := []ERTMPVideoTag{
		{IsKey: true, PacketType: ERTMPPacketSequenceStart, FourCC: FourCCH265, Payload: []byte{0x01, 0x02, 0x03}},
		{IsKey: true, PacketType: ERTMPPacketCodedFrames, FourCC: FourCCH265, CompositionTime: 33, Payload: []byte{0x26, 0x01, 0xAA}},
		{IsKey: false, PacketType: ERTMPPacketCodedFramesX, FourCC: FourCCAV1, Payload: []byte{0x12, 0x00, 0x0A}},
	}
	for i, tc := range cases {
		raw := EncodeERTMPVideo(tc)
		got, err := DecodeERTMPVideo(raw)
		if err != nil {
			t.Fatalf("case %d decode: %v", i, err)
		}
		if got.IsKey != tc.IsKey || got.PacketType != tc.PacketType || got.FourCC != tc.FourCC ||
			got.CompositionTime != tc.CompositionTime || !bytes.Equal(got.Payload, tc.Payload) {
			t.Fatalf("case %d mismatch: got %+v want %+v", i, got, tc)
		}
	}
}
