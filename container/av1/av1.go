// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package av1 is the AV1 L2 video codec module.
//
// It registers itself under CodecID "av1" (90 kHz clock) and implements OBU
// (Open Bitstream Unit) classification as well as AOM AV1 RTP payload
// packetization/unpacking (1-byte Aggregation Header Z|Y|W|N).
package av1

import (
	"errors"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// Version is this module's version.
const Version = "0.1.0"

// CodecID is this codec's identifier.
const CodecID stream.CodecID = "av1"

const (
	av1Timescale = 90000
	maxPayload   = 1398

	OBUSequenceHeader byte = 1
	OBUTemporalDelim  byte = 2
	OBUFrameHeader    byte = 3
	OBUFrame          byte = 6
)

// OBUType extracts the 4-bit OBU type from the first byte of an OBU header.
func OBUType(b byte) byte {
	return (b >> 3) & 0x0F
}

// IsKeyOBU reports whether the OBU starts a coded video sequence (Sequence Header).
func IsKeyOBU(obuType byte) bool {
	return obuType == OBUSequenceHeader
}

type module struct{}

func init() { registry.Register(&module{}) }

func (m *module) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{
		Name: "av1", Version: Version, Type: registry.TCodec,
		MinKernel: "0.1.0", Priority: 100, Dir: "container/av1",
	}
}

func (m *module) ID() stream.CodecID                   { return CodecID }
func (m *module) Kind() stream.CodecKind               { return stream.KindVideo }
func (m *module) Timescale() uint32                    { return av1Timescale }
func (m *module) RTPParams() map[string]string         { return nil }
func (m *module) SetRTPParams(map[string]string)       {}
func (m *module) ContainerParams() map[string]string   { return nil }
func (m *module) SetContainerParams(map[string]string) {}
func (m *module) SupportsFormat(registry.Format) bool  { return false }
func (m *module) Formats() []registry.Format           { return nil }

func (m *module) NewRTPPacker() (registry.RTPPacker, error)     { return &rtpPacker{}, nil }
func (m *module) NewRTPUnpacker() (registry.RTPUnpacker, error) { return &rtpUnpacker{}, nil }
func (m *module) NewContainerPacker(f registry.Format) (registry.ContainerPacker, error) {
	return nil, errors.New("av1: unsupported container format " + string(f))
}
func (m *module) NewContainerUnpacker(f registry.Format) (registry.ContainerUnpacker, error) {
	return nil, errors.New("av1: unsupported container format " + string(f))
}

// --- AOM AV1 RTP Packer / Unpacker ------------------------------------------

type rtpPacker struct{}

func (p *rtpPacker) MaxPayload() int { return maxPayload }

// Pack splits an AV1 temporal unit into RTP packets prefixed by the 1-byte
// AV1 Aggregation Header (Z|Y|W|N).
func (p *rtpPacker) Pack(u *stream.Unit, seq uint16, ts uint32) ([][]byte, uint16, uint32) {
	data := u.Payload
	if len(data) == 0 {
		return nil, seq, ts
	}
	chunkMax := maxPayload - 1
	var out [][]byte
	for off := 0; off < len(data); off += chunkMax {
		end := off + chunkMax
		if end > len(data) {
			end = len(data)
		}
		var agg byte
		if off > 0 {
			agg |= 0x80 // Z: continuation of previous OBU
		}
		if end < len(data) {
			agg |= 0x40 // Y: OBU continues in next packet
		}
		if off == 0 && u.Key {
			agg |= 0x08 // N: new coded video sequence
		}
		pkt := make([]byte, 1+(end-off))
		pkt[0] = agg
		copy(pkt[1:], data[off:end])
		out = append(out, pkt)
		seq++
	}
	return out, seq, ts
}

type rtpUnpacker struct {
	buf   []byte
	isKey bool
}

func (u *rtpUnpacker) Unpack(payload []byte, seq uint16, ts uint32, marker bool) (*stream.Unit, error) {
	if len(payload) < 2 {
		return nil, errors.New("av1: short rtp payload")
	}
	agg := payload[0]
	if (agg & 0x80) == 0 {
		// Start of a new OBU/frame
		u.buf = u.buf[:0]
		u.isKey = (agg&0x08) != 0 || IsKeyOBU(OBUType(payload[1]))
	}
	u.buf = append(u.buf, payload[1:]...)
	if !marker {
		return nil, nil
	}
	out := append([]byte(nil), u.buf...)
	key := u.isKey
	u.buf = u.buf[:0]
	u.isKey = false
	return stream.NewUnit(&stream.Unit{
		Codec:   CodecID,
		Kind:    stream.KindVideo,
		Payload: out,
		PTS:     container.FromTransportHz(ts, av1Timescale),
		DTS:     container.FromTransportHz(ts, av1Timescale),
		Key:     key,
	}), nil
}
