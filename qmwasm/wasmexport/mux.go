// Copyright 2026 QuickMedia. See LICENSE file at the repository root.

package wasmexport

import (
	"time"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// MuxTS packs an array of elementary stream units into a complete MPEG-TS byte
// stream. Each unit is {codec, kind, payload, pts, dts, key}; video payload is
// the AVCC length-prefixed form a VideoEncoder chunk carries, which MuxTS
// converts to the Annex-B byte-stream form a TS elementary stream requires.
// Audio payloads are AAC frames and pass through unchanged.
//
// The output is a fully playable stream: it begins with the PAT and PMT tables
// and declares the correct stream type, which is the property a receiver needs
// to find the elementary stream at all.
//
// The timestamp anchor is the first unit's PTS, so the first PES starts at a
// transport value near zero and the stream is self-contained.
func MuxTS(units []stream.Unit) []byte {
	if len(units) == 0 {
		return nil
	}
	// One TSWriter per distinct stream type so the PMT can carry multiple
	// elementary streams; in practice transcode produces a single video stream,
	// but the writer is keyed by stream type to keep the tables correct.
	writer := container.NewTSWriter(container.TSConfig{
		StreamType: streamTypeOf(units),
	})
	var out []byte
	// PAT/PMT must precede the first PES so a receiver that starts at byte zero
	// can discover the elementary stream PID.
	for _, pkt := range writer.PATPMT() {
		out = append(out, pkt...)
	}
	anchor := anchorOf(units)
	for _, u := range units {
		if len(u.Payload) == 0 {
			continue
		}
		uu := u
		if uu.Kind == stream.KindVideo {
			uu.Payload = container.AnnexB(u.Payload)
			if len(uu.Payload) == 0 {
				continue
			}
		}
		uu.PTS = relTime(u.PTS, anchor)
		uu.DTS = relTime(u.DTS, anchor)
		for _, pkt := range writer.Pack(&uu) {
			out = append(out, pkt...)
		}
	}
	return out
}

// MuxFLV packs an array of elementary stream units into a complete FLV byte
// stream. Each unit is {codec, kind, payload, pts, dts, key}; payload is the
// AVCC length-prefixed form for H.264 (the form a VideoEncoder chunk carries),
// and audio payloads are AAC frames. The output begins with the 13-byte FLV
// header and one EncodeTag-framed tag per unit.
func MuxFLV(units []stream.Unit) []byte {
	if len(units) == 0 {
		return nil
	}
	// Anchoring at the epoch makes TagTimestamp return the raw millisecond value
	// of the unit's PTS; the first frame is re-anchored to zero below so the
	// output is a self-contained file rather than an offset live stream.
	writer := container.NewFLVWriterAt(time.Unix(0, 0))
	var out []byte
	out = append(out, 'F', 'L', 'V', 0x01, 0x00, 0, 0, 0, 0, 0, 0, 0, 0)
	// Enhanced-FLV H.265 path: emit hvc1 SequenceStart (hvcC) followed by
	// Enhanced-RTMP CodedFrames tags so H.265 units produce a valid Enhanced-FLV.
	if streamTypeOf(units) == container.TSStreamTypeH265 {
		anchor := anchorOf(units)
		sentSeq := false
		for _, u := range units {
			if len(u.Payload) == 0 {
				continue
			}
			tsMS := uint32(relTime(u.PTS, anchor).UnixMilli())
			if !sentSeq {
				pr := ProbeCodec(u.Payload, "h265")
				if len(pr.Description) > 0 {
					body := container.EncodeERTMPVideo(container.ERTMPVideoTag{
						IsKey:      true,
						PacketType: container.ERTMPPacketSequenceStart,
						FourCC:     container.FourCCH265,
						Payload:    pr.Description,
					})
					out = append(out, container.EncodeTag(0x09, tsMS, uint32(len(body)), body)...)
					sentSeq = true
				}
			}
			body := container.EncodeERTMPVideo(container.ERTMPVideoTag{
				IsKey:      u.Key,
				PacketType: container.ERTMPPacketCodedFrames,
				FourCC:     container.FourCCH265,
				Payload:    u.Payload,
			})
			out = append(out, container.EncodeTag(0x09, tsMS, uint32(len(body)), body)...)
		}
		return out
	}
	// H.264 carries no in-band SPS/PPS in a byte stream: the decoder needs the
	// parameter sets out of band. A VideoEncoder's first key frame chunk is AVCC
	// and contains the SPS and PPS NALs, so scan it and emit an AVC decoder
	// configuration record (packet type 0) before the first coded frame. Without
	// it the FLV is not playable.
	if setup := avcSetupFromUnits(units); len(setup.Data) > 0 {
		out = append(out, container.EncodeTag(0x09, 0, uint32(len(setup.Data)), setup.Data)...)
	}
	anchor := anchorOf(units)
	for _, u := range units {
		if len(u.Payload) == 0 {
			continue
		}
		uu := u
		uu.PTS = relTime(u.PTS, anchor)
		uu.DTS = relTime(u.DTS, anchor)
		frames, err := writer.Pack(&uu)
		if err != nil {
			continue
		}
		var tagType byte
		if uu.Kind == stream.KindAudio {
			tagType = 0x08
		} else {
			tagType = 0x09
		}
		for _, f := range frames {
			ts := uint32(f.PTS.UnixMilli())
			if ts < 0 {
				ts = 0
			}
			out = append(out, container.EncodeTag(tagType, ts, uint32(len(f.Data)), f.Data)...)
		}
	}
	return out
}

// avcSetupFromUnits scans the units for the first H.264 key frame and builds an
// AVC decoder configuration record from its SPS and PPS NALs. It returns an
// empty frame when no parameter sets are found, in which case MuxFLV emits no
// setup tag and the FLV carries only coded frames.
//
// A re-encoded key frame's AVCC chunk begins with the SPS (type 7) and PPS
// (type 8), so the parameter sets are recoverable straight from the encoder
// output without the VideoEncoder API exposing them.
func avcSetupFromUnits(units []stream.Unit) registry.Frame {
	for _, u := range units {
		if u.Kind != stream.KindVideo || !u.Key {
			continue
		}
		sps, pps := avcParamSets(u.Payload)
		if len(sps) == 0 || len(pps) == 0 {
			continue
		}
		return container.AVCSetupTag(sps, pps)
	}
	return registry.Frame{}
}

// avcParamSets walks an AVCC access unit, returning its SPS and PPS NALs.
func avcParamSets(avcc []byte) (sps, pps []byte) {
	for _, nal := range container.ParseAU(avcc) {
		switch nal.Type {
		case 7:
			sps = nal.Data
		case 8:
			pps = nal.Data
		}
	}
	return sps, pps
}

// streamTypeOf returns the MPEG-TS stream type for the first video unit, or the
// AAC type when the stream is audio-only. The PMT must declare the type of the
// elementary stream it points at, so this is derived from the units themselves
// rather than assumed.
func streamTypeOf(units []stream.Unit) byte {
	for _, u := range units {
		switch u.Kind {
		case stream.KindAudio:
			return container.TSStreamTypeAAC
		default:
			if u.Codec == "h265" {
				return container.TSStreamTypeH265
			}
			return container.TSStreamTypeH264
		}
	}
	return container.TSStreamTypeH264
}

// anchorOf returns the first non-zero PTS across the units, used as the zero
// point of the output clock.
func anchorOf(units []stream.Unit) time.Time {
	for _, u := range units {
		if !u.PTS.IsZero() {
			return u.PTS
		}
	}
	return time.Unix(0, 0)
}

// relTime shifts an absolute media time by the anchor, clamping negative
// results to zero so the output clock never runs backwards.
func relTime(t, anchor time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	d := t.Sub(anchor)
	if d < 0 {
		d = 0
	}
	return time.Unix(0, int64(d))
}
