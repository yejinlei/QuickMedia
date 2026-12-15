// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package g711 is the G.711 (PCMA / A-law and PCMU / u-law) L2 audio codec
// module for surveillance IPCs, SIP, and GB/T 28181 voice intercom.
package g711

import (
	"errors"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// Version is this module's version.
const Version = "0.1.0"

const (
	CodecPCMA     stream.CodecID = "pcma"
	CodecPCMU     stream.CodecID = "pcmu"
	g711Timescale                = 8000
	maxPayload                   = 1398
)

type module struct {
	id stream.CodecID
}

func init() {
	registry.Register(&module{id: CodecPCMA})
	registry.Register(&module{id: CodecPCMU})
}

func (m *module) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{
		Name: string(m.id), Version: Version, Type: registry.TCodec,
		MinKernel: "0.1.0", Priority: 100, Dir: "container/g711",
	}
}

func (m *module) ID() stream.CodecID                   { return m.id }
func (m *module) Kind() stream.CodecKind               { return stream.KindAudio }
func (m *module) Timescale() uint32                    { return g711Timescale }
func (m *module) RTPParams() map[string]string         { return nil }
func (m *module) SetRTPParams(map[string]string)       {}
func (m *module) ContainerParams() map[string]string   { return nil }
func (m *module) SetContainerParams(map[string]string) {}
func (m *module) SupportsFormat(registry.Format) bool  { return false }
func (m *module) Formats() []registry.Format           { return nil }

func (m *module) NewRTPPacker() (registry.RTPPacker, error)     { return &rtpPacker{}, nil }
func (m *module) NewRTPUnpacker() (registry.RTPUnpacker, error) { return &rtpUnpacker{id: m.id}, nil }
func (m *module) NewContainerPacker(f registry.Format) (registry.ContainerPacker, error) {
	return nil, errors.New("g711: unsupported container format " + string(f))
}
func (m *module) NewContainerUnpacker(f registry.Format) (registry.ContainerUnpacker, error) {
	return nil, errors.New("g711: unsupported container format " + string(f))
}

type rtpPacker struct{}

func (p *rtpPacker) MaxPayload() int { return maxPayload }

func (p *rtpPacker) Pack(u *stream.Unit, seq uint16, ts uint32) ([][]byte, uint16, uint32) {
	if len(u.Payload) == 0 || len(u.Payload) > maxPayload {
		return nil, seq, ts
	}
	pkt := make([]byte, len(u.Payload))
	copy(pkt, u.Payload)
	return [][]byte{pkt}, seq + 1, ts
}

type rtpUnpacker struct {
	id stream.CodecID
}

func (u *rtpUnpacker) Unpack(payload []byte, seq uint16, ts uint32, marker bool) (*stream.Unit, error) {
	if len(payload) == 0 {
		return nil, errors.New("g711: empty rtp payload")
	}
	return stream.NewUnit(&stream.Unit{
		Codec:   u.id,
		Kind:    stream.KindAudio,
		Payload: append([]byte(nil), payload...),
		PTS:     container.FromTransportHz(ts, g711Timescale),
		DTS:     container.FromTransportHz(ts, g711Timescale),
		Key:     true,
	}), nil
}

// DecodeALawSample converts one ITU-T G.711 A-law byte to 16-bit signed linear PCM.
func DecodeALawSample(a byte) int16 {
	a ^= 0x55
	t := int16(a&0x0F) << 4
	seg := (a & 0x70) >> 4
	switch seg {
	case 0:
		t += 8
	case 1:
		t += 0x108
	default:
		t += 0x108
		t <<= seg - 1
	}
	if (a & 0x80) != 0 {
		return t
	}
	return -t
}

// DecodeULawSample converts one ITU-T G.711 u-law byte to 16-bit signed linear PCM.
func DecodeULawSample(u byte) int16 {
	u = ^u
	t := int16((u&0x0F)<<3) + 0x84
	t <<= (u & 0x70) >> 4
	if (u & 0x80) != 0 {
		return 0x84 - t
	}
	return t - 0x84
}
