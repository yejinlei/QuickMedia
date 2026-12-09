// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package h265 is the H.265 (HEVC) L2 codec module.
//
// It registers itself under CodecID "h265" and implements RFC 7798 RTP
// packetization (single NAL unit and Fragmentation Units, type 49) as well as
// NAL classification for VPS (32), SPS (33), PPS (34), and IRAP keyframes
// (NAL unit types 16..21).
package h265

import (
	"encoding/binary"
	"errors"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// Version is this module's version.
const Version = "0.1.0"

// CodecID is this codec's identifier.
const CodecID stream.CodecID = "h265"

const (
	// h265Timescale is the RFC 7798 RTP clock rate (90 kHz).
	h265Timescale = 90000
	// maxPayload is the default RTP payload budget.
	maxPayload = 1398

	// RFC 7798 NAL unit types.
	NALVPS byte = 32
	NALSPS byte = 33
	NALPPS byte = 34
	NALFU  byte = 49
)

// NALType extracts the 6-bit HEVC NAL unit type from the first header byte.
func NALType(b byte) byte {
	return (b >> 1) & 0x3F
}

// IsKeyNAL reports whether the HEVC NAL unit type is an IRAP (BLA/IDR/CRA) keyframe.
func IsKeyNAL(nt byte) bool {
	return nt >= 16 && nt <= 21
}

type module struct{}

func init() { registry.Register(&module{}) }

func (m *module) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{
		Name:      "h265",
		Version:   Version,
		Type:      registry.TCodec,
		MinKernel: "0.1.0",
		Priority:  100,
		Dir:       "container/h265",
	}
}

func (m *module) ID() stream.CodecID                { return CodecID }
func (m *module) Kind() stream.CodecKind            { return stream.KindVideo }
func (m *module) Timescale() uint32                 { return h265Timescale }
func (m *module) RTPParams() map[string]string      { return nil }
func (m *module) SetRTPParams(map[string]string)    {}
func (m *module) ContainerParams() map[string]string { return nil }
func (m *module) SetContainerParams(map[string]string) {}
func (m *module) SupportsFormat(registry.Format) bool { return false }
func (m *module) Formats() []registry.Format        { return nil }

func (m *module) NewRTPPacker() (registry.RTPPacker, error)     { return &rtpPacker{}, nil }
func (m *module) NewRTPUnpacker() (registry.RTPUnpacker, error) { return &rtpUnpacker{}, nil }

func (m *module) NewContainerPacker(f registry.Format) (registry.ContainerPacker, error) {
	return nil, errors.New("h265: unsupported container format " + string(f))
}

func (m *module) NewContainerUnpacker(f registry.Format) (registry.ContainerUnpacker, error) {
	return nil, errors.New("h265: unsupported container format " + string(f))
}

// --- RFC 7798 RTP Packer ----------------------------------------------------

type rtpPacker struct{}

func (p *rtpPacker) MaxPayload() int { return maxPayload }

// Pack splits an AVCC-length-prefixed HEVC access unit into RFC 7798 RTP
// payloads (single NAL unit or FU type 49).
func (p *rtpPacker) Pack(u *stream.Unit, seq uint16, ts uint32) ([][]byte, uint16, uint32) {
	nals := container.ParseAU(u.Payload)
	if len(nals) == 0 {
		return nil, seq, ts
	}
	var out [][]byte
	for _, n := range nals {
		nal := n.Data
		if len(nal) < 2 {
			continue
		}
		if len(nal) <= maxPayload {
			pkt := make([]byte, len(nal))
			copy(pkt, nal)
			out = append(out, pkt)
			seq++
			continue
		}
		// Fragmentation Unit (FU, NAL type 49):
		// 2-byte PayloadHdr (type=49, preserving LayerID/TID) + 1-byte FU header + fragment
		nt := NALType(nal[0])
		ph0 := (nal[0] & 0x81) | (NALFU << 1)
		ph1 := nal[1]
		body := nal[2:]
		chunkMax := maxPayload - 3
		for off := 0; off < len(body); off += chunkMax {
			end := off + chunkMax
			if end > len(body) {
				end = len(body)
			}
			var fuHdr byte = nt
			if off == 0 {
				fuHdr |= 0x80 // S bit
			}
			if end == len(body) {
				fuHdr |= 0x40 // E bit
			}
			pkt := make([]byte, 3+(end-off))
			pkt[0] = ph0
			pkt[1] = ph1
			pkt[2] = fuHdr
			copy(pkt[3:], body[off:end])
			out = append(out, pkt)
			seq++
		}
	}
	return out, seq, ts
}

// --- RFC 7798 RTP Unpacker --------------------------------------------------

type rtpUnpacker struct {
	fuBuf []byte
	inFU  bool
	au    []byte
	isKey bool
}

func (u *rtpUnpacker) Unpack(payload []byte, seq uint16, ts uint32, marker bool) (*stream.Unit, error) {
	if len(payload) < 2 {
		return nil, errors.New("h265: short rtp payload")
	}
	nt := NALType(payload[0])
	switch {
	case nt == NALFU:
		if len(payload) < 3 {
			return nil, errors.New("h265: short FU payload")
		}
		fuHdr := payload[2]
		start := (fuHdr & 0x80) != 0
		end := (fuHdr & 0x40) != 0
		origType := fuHdr & 0x3F
		if start {
			u.fuBuf = u.fuBuf[:0]
			u.inFU = true
			// Reconstruct 2-byte HEVC NAL header
			h0 := (payload[0] & 0x81) | (origType << 1)
			h1 := payload[1]
			u.fuBuf = append(u.fuBuf, h0, h1)
		}
		if !u.inFU {
			return nil, nil
		}
		u.fuBuf = append(u.fuBuf, payload[3:]...)
		if end {
			u.inFU = false
			if IsKeyNAL(origType) {
				u.isKey = true
			}
			u.appendNAL(u.fuBuf)
			u.fuBuf = u.fuBuf[:0]
		}
	default:
		if IsKeyNAL(nt) {
			u.isKey = true
		}
		u.appendNAL(payload)
	}

	if !marker || len(u.au) == 0 {
		return nil, nil
	}
	out := append([]byte(nil), u.au...)
	key := u.isKey
	u.au = u.au[:0]
	u.isKey = false
	return stream.NewUnit(&stream.Unit{
		Codec:   CodecID,
		Kind:    stream.KindVideo,
		Payload: out,
		PTS:     container.FromTransportHz(ts, h265Timescale),
		DTS:     container.FromTransportHz(ts, h265Timescale),
		Key:     key,
	}), nil
}

func (u *rtpUnpacker) appendNAL(nal []byte) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(nal)))
	u.au = append(u.au, lenBuf[:]...)
	u.au = append(u.au, nal...)
}
