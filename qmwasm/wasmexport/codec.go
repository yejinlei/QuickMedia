// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package wasmexport

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// CodecProbeResult describes an H.264 or H.265 access unit and carries the
// WebCodecs codec string plus ISO/IEC 14496-15 avcC/hvcC description box
// required by browser VideoDecoder.configure({ codec, description }).
type CodecProbeResult struct {
	Codec       string // "h264" or "h265"
	WebCodecs   string // e.g. "avc1.640028" or "hvc1.1.6.L93.B0"
	IsKey       bool
	NALCount    int
	VPS         []byte
	SPS         []byte
	PPS         []byte
	Description []byte // avcC (H.264) or hvcC (H.265)
}

// SplitAnnexBNALs splits an Annex-B byte stream (3- or 4-byte start codes)
// into raw NAL unit slices without start codes.
func SplitAnnexBNALs(data []byte) [][]byte {
	var nals [][]byte
	n := len(data)
	i := 0
	for i < n {
		// Find next 0x000001 or 0x00000001
		start := -1
		for i+2 < n {
			if data[i] == 0 && data[i+1] == 0 {
				if data[i+2] == 1 {
					start = i + 3
					i = start
					break
				}
				if i+3 < n && data[i+2] == 0 && data[i+3] == 1 {
					start = i + 4
					i = start
					break
				}
			}
			i++
		}
		if start < 0 {
			break
		}
		// Find end of this NAL
		end := n
		for j := start; j+2 < n; j++ {
			if data[j] == 0 && data[j+1] == 0 && (data[j+2] == 1 || (j+3 < n && data[j+2] == 0 && data[j+3] == 1)) {
				end = j
				break
			}
		}
		if end > start {
			nals = append(nals, data[start:end])
		}
		i = end
	}
	return nals
}

// SplitLengthPrefixedNALs splits a 4-byte big-endian length-prefixed (AVCC/HVCC)
// access unit into raw NAL unit slices.
func SplitLengthPrefixedNALs(data []byte) [][]byte {
	var nals [][]byte
	off := 0
	for off+4 <= len(data) {
		sz := int(binary.BigEndian.Uint32(data[off : off+4]))
		off += 4
		if sz <= 0 || off+sz > len(data) {
			return nil
		}
		nals = append(nals, data[off:off+sz])
		off += sz
	}
	if off != len(data) {
		return nil
	}
	return nals
}

// AnnexBToLengthPrefixed converts an Annex-B H.264/H.265 stream into 4-byte
// length-prefixed (AVCC/HVCC) format for WebCodecs EncodedVideoChunk.
func AnnexBToLengthPrefixed(data []byte) []byte {
	nals := SplitAnnexBNALs(data)
	if len(nals) == 0 {
		return nil
	}
	total := 0
	for _, nal := range nals {
		total += 4 + len(nal)
	}
	out := make([]byte, 0, total)
	var hdr [4]byte
	for _, nal := range nals {
		binary.BigEndian.PutUint32(hdr[:], uint32(len(nal)))
		out = append(out, hdr[:]...)
		out = append(out, nal...)
	}
	return out
}

// LengthPrefixedToAnnexB converts a 4-byte length-prefixed (AVCC/HVCC) H.264/H.265
// access unit into Annex-B (0x00000001 start codes) for MPEG-TS muxing.
func LengthPrefixedToAnnexB(data []byte) []byte {
	nals := SplitLengthPrefixedNALs(data)
	if len(nals) == 0 {
		return nil
	}
	total := 0
	for _, nal := range nals {
		total += 4 + len(nal)
	}
	out := make([]byte, 0, total)
	for _, nal := range nals {
		out = append(out, 0, 0, 0, 1)
		out = append(out, nal...)
	}
	return out
}

// ProbeCodec inspects an Annex-B or length-prefixed H.264/H.265 bitstream and
// returns WebCodecs configuration metadata (codec string + avcC/hvcC box).
func ProbeCodec(data []byte, hint string) CodecProbeResult {
	nals := SplitAnnexBNALs(data)
	if len(nals) == 0 {
		nals = SplitLengthPrefixedNALs(data)
	}
	res := CodecProbeResult{NALCount: len(nals)}
	if len(nals) == 0 {
		return res
	}

	isH265 := strings.EqualFold(hint, "h265") || strings.EqualFold(hint, "hevc")
	if !isH265 && hint == "" {
		// Auto-detect HEVC by checking for VPS (32) or HEVC SPS (33) NAL types.
		for _, nal := range nals {
			if len(nal) >= 2 {
				nt := (nal[0] >> 1) & 0x3F
				if nt == 32 || nt == 33 || nt == 34 {
					isH265 = true
					break
				}
			}
		}
	}

	if isH265 {
		res.Codec = "h265"
		res.WebCodecs = "hvc1.1.6.L93.B0"
		for _, nal := range nals {
			if len(nal) < 2 {
				continue
			}
			nt := (nal[0] >> 1) & 0x3F
			switch nt {
			case 32:
				res.VPS = append([]byte(nil), nal...)
			case 33:
				res.SPS = append([]byte(nil), nal...)
			case 34:
				res.PPS = append([]byte(nil), nal...)
			}
			if nt >= 16 && nt <= 21 {
				res.IsKey = true
			}
		}
		if len(res.VPS) > 0 && len(res.SPS) > 0 && len(res.PPS) > 0 {
			res.Description = BuildHVCC(res.VPS, res.SPS, res.PPS)
		}
		return res
	}

	// H.264
	res.Codec = "h264"
	res.WebCodecs = "avc1.42e01e"
	for _, nal := range nals {
		if len(nal) == 0 {
			continue
		}
		nt := nal[0] & 0x1F
		switch nt {
		case 7:
			res.SPS = append([]byte(nil), nal...)
			if len(nal) >= 4 {
				res.WebCodecs = fmt.Sprintf("avc1.%02x%02x%02x", nal[1], nal[2], nal[3])
			}
		case 8:
			res.PPS = append([]byte(nil), nal...)
		case 5:
			res.IsKey = true
		}
	}
	if len(res.SPS) > 0 && len(res.PPS) > 0 {
		res.Description = BuildAVCC(res.SPS, res.PPS)
	}
	return res
}

// BuildAVCC constructs a standard ISO/IEC 14496-15 AVCDecoderConfigurationRecord.
func BuildAVCC(sps, pps []byte) []byte {
	if len(sps) < 4 || len(pps) == 0 {
		return nil
	}
	out := make([]byte, 0, 11+len(sps)+len(pps))
	out = append(out,
		0x01,   // configurationVersion
		sps[1], // AVCProfileIndication
		sps[2], // profile_compatibility
		sps[3], // AVCLevelIndication
		0xFF,   // lengthSizeMinusOne = 3 (4-byte NAL lengths)
		0xE1,   // numOfSequenceParameterSets = 1
		byte(len(sps)>>8), byte(len(sps)),
	)
	out = append(out, sps...)
	out = append(out,
		0x01, // numOfPictureParameterSets = 1
		byte(len(pps)>>8), byte(len(pps)),
	)
	out = append(out, pps...)
	return out
}

// BuildHVCC constructs a standard ISO/IEC 14496-15 HEVCDecoderConfigurationRecord
// carrying VPS (32), SPS (33), and PPS (34) for WebCodecs H.265 decoding.
func BuildHVCC(vps, sps, pps []byte) []byte {
	if len(vps) == 0 || len(sps) == 0 || len(pps) == 0 {
		return nil
	}
	// 23-byte fixed HEVCDecoderConfigurationRecord header
	hdr := make([]byte, 23)
	hdr[0] = 1    // configurationVersion
	hdr[1] = 0x01 // general_profile_space=0, tier=0, profile_idc=1 (Main)
	hdr[2] = 0x60 // general_profile_compatibility_flags
	hdr[12] = 93  // general_level_idc = 93 (Level 3.1)
	hdr[13] = 0xF0
	hdr[15] = 0xFC
	hdr[16] = 0xFC | 0x01 // chromaFormat = 1 (4:2:0)
	hdr[17] = 0xF8        // bitDepthLumaMinus8 = 0
	hdr[18] = 0xF8        // bitDepthChromaMinus8 = 0
	hdr[21] = 0x03        // lengthSizeMinusOne = 3 (4-byte NAL lengths)
	hdr[22] = 3           // numOfArrays = 3 (VPS, SPS, PPS)

	out := make([]byte, 0, 23+3*5+len(vps)+len(sps)+len(pps))
	out = append(out, hdr...)
	appendArray := func(nalType byte, nal []byte) {
		out = append(out, 0x80|nalType, 0x00, 0x01, byte(len(nal)>>8), byte(len(nal)))
		out = append(out, nal...)
	}
	appendArray(32, vps)
	appendArray(33, sps)
	appendArray(34, pps)
	return out
}
