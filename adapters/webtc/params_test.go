// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package webtc

import (
	"encoding/binary"
	"encoding/hex"
	"testing"
)

func TestExtractAVCCParameterSets(t *testing.T) {
	sps := []byte{0x67, 0x64, 0x00, 0x1e}
	pps := []byte{0x68, 0xef, 0x0f, 0xcb}
	idr := []byte{0x65, 0x88, 0x84}
	var au []byte
	for _, nal := range [][]byte{sps, pps, idr} {
		l := make([]byte, 4)
		binary.BigEndian.PutUint32(l, uint32(len(nal)))
		au = append(au, l...)
		au = append(au, nal...)
	}
	gotSPS, gotPPS, ok := extractAVCCParameterSets(au)
	if !ok || hex.EncodeToString(gotSPS) != hex.EncodeToString(sps) || hex.EncodeToString(gotPPS) != hex.EncodeToString(pps) {
		t.Fatalf("extract = %x %x %v", gotSPS, gotPPS, ok)
	}

	// No parameter sets yet: must report false, not a partial match.
	var idrAU []byte
	l := make([]byte, 4)
	binary.BigEndian.PutUint32(l, uint32(len(idr)))
	idrAU = append(idrAU, l...)
	idrAU = append(idrAU, idr...)
	if _, _, ok := extractAVCCParameterSets(idrAU); ok {
		t.Fatal("IDR-only AU must not yield SPS/PPS")
	}
}
