// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package wasmexport

import (
	"bytes"
	"testing"
)

func TestProbeCodecH264AndAVCC(t *testing.T) {
	sps := []byte{0x67, 0x64, 0x00, 0x28, 0xAC, 0xD9}
	pps := []byte{0x68, 0xEB, 0xEF, 0x20}
	idr := []byte{0x65, 0x88, 0x84, 0x00, 0x10}

	var annexb bytes.Buffer
	for _, nal := range [][]byte{sps, pps, idr} {
		annexb.Write([]byte{0, 0, 0, 1})
		annexb.Write(nal)
	}

	res := ProbeCodec(annexb.Bytes(), "")
	if res.Codec != "h264" || res.WebCodecs != "avc1.640028" || !res.IsKey || res.NALCount != 3 {
		t.Fatalf("unexpected H.264 probe: %+v", res)
	}
	if len(res.Description) == 0 || res.Description[0] != 0x01 || res.Description[1] != 0x64 {
		t.Fatalf("invalid avcC: %x", res.Description)
	}

	// Annex-B <-> Length-prefixed roundtrip
	lp := AnnexBToLengthPrefixed(annexb.Bytes())
	back := LengthPrefixedToAnnexB(lp)
	if !bytes.Equal(back, annexb.Bytes()) {
		t.Fatalf("AnnexB <-> LengthPrefixed mismatch")
	}
}

func TestProbeCodecH265AndHVCC(t *testing.T) {
	vps := []byte{0x40, 0x01, 0x0C, 0x01, 0xFF, 0xFF} // type 32 -> 32<<1 = 0x40
	sps := []byte{0x42, 0x01, 0x01, 0x01, 0x60, 0x00} // type 33 -> 33<<1 = 0x42
	pps := []byte{0x44, 0x01, 0xC1, 0x73}             // type 34 -> 34<<1 = 0x44
	idr := []byte{0x26, 0x01, 0xAF, 0x08}             // type 19 -> 19<<1 = 0x26

	var annexb bytes.Buffer
	for _, nal := range [][]byte{vps, sps, pps, idr} {
		annexb.Write([]byte{0, 0, 0, 1})
		annexb.Write(nal)
	}

	res := ProbeCodec(annexb.Bytes(), "")
	if res.Codec != "h265" || res.WebCodecs != "hvc1.1.6.L93.B0" || !res.IsKey || res.NALCount != 4 {
		t.Fatalf("unexpected H.265 probe: %+v", res)
	}
	if len(res.Description) < 23 || res.Description[0] != 0x01 || res.Description[22] != 3 {
		t.Fatalf("invalid hvcC: %x", res.Description)
	}
}
