// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package container

import (
	"encoding/binary"
	"errors"
)

// Enhanced-RTMP (Veovera) FourCC identifiers for modern video codecs.
var (
	FourCCH265 = [4]byte{'h', 'v', 'c', '1'}
	FourCCAV1  = [4]byte{'a', 'v', '0', '1'}
	FourCCVP9  = [4]byte{'v', 'p', '0', '9'}
)

// Enhanced-RTMP PacketType values (bits 3..0 of first byte when IsExHeader=1).
const (
	ERTMPPacketSequenceStart byte = 0
	ERTMPPacketCodedFrames   byte = 1
	ERTMPPacketSequenceEnd   byte = 2
	ERTMPPacketCodedFramesX  byte = 3
)

// ERTMPVideoTag represents a decoded Enhanced-RTMP video tag header + payload.
type ERTMPVideoTag struct {
	IsKey           bool
	PacketType      byte
	FourCC          [4]byte
	CompositionTime int32
	Payload         []byte
}

// EncodeERTMPVideo encodes a video frame or sequence header using the
// Enhanced-RTMP extended header format (IsExHeader=1 + FourCC).
func EncodeERTMPVideo(tag ERTMPVideoTag) []byte {
	frameType := byte(2) // inter-frame
	if tag.IsKey {
		frameType = 1 // keyframe
	}
	first := byte(0x80) | ((frameType & 0x07) << 4) | (tag.PacketType & 0x0F)
	hasCT := tag.PacketType == ERTMPPacketCodedFrames
	hdrLen := 5
	if hasCT {
		hdrLen = 8
	}
	out := make([]byte, hdrLen+len(tag.Payload))
	out[0] = first
	copy(out[1:5], tag.FourCC[:])
	if hasCT {
		ct := uint32(tag.CompositionTime)
		out[5] = byte(ct >> 16)
		out[6] = byte(ct >> 8)
		out[7] = byte(ct)
	}
	copy(out[hdrLen:], tag.Payload)
	return out
}

// DecodeERTMPVideo parses an Enhanced-RTMP extended video tag (first byte bit 7 = 1).
func DecodeERTMPVideo(data []byte) (ERTMPVideoTag, error) {
	if len(data) < 5 {
		return ERTMPVideoTag{}, errors.New("ertmp: short video tag")
	}
	if (data[0] & 0x80) == 0 {
		return ERTMPVideoTag{}, errors.New("ertmp: not an extended header")
	}
	frameType := (data[0] >> 4) & 0x07
	pktType := data[0] & 0x0F
	var fourcc [4]byte
	copy(fourcc[:], data[1:5])

	off := 5
	var ct int32
	if pktType == ERTMPPacketCodedFrames {
		if len(data) < 8 {
			return ERTMPVideoTag{}, errors.New("ertmp: short composition time")
		}
		v := uint32(data[5])<<16 | uint32(data[6])<<8 | uint32(data[7])
		if (v & 0x800000) != 0 {
			v |= 0xFF000000
		}
		ct = int32(v)
		off = 8
	}
	_ = binary.BigEndian
	return ERTMPVideoTag{
		IsKey:           frameType == 1,
		PacketType:      pktType,
		FourCC:          fourcc,
		CompositionTime: ct,
		Payload:         data[off:],
	}, nil
}
