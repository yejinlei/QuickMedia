// Copyright 2026 QuickMedia. See LICENSE file at the repository root.

package wasmexport

import (
	"time"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// TS2FLV demuxes MPEG-TS bytes and remuxes the elementary streams into a
// complete FLV byte stream. It converts each PES payload from Annex-B (the TS
// byte-stream form) to AVCC (the FLV length-prefixed form) before packing, so
// the output is directly playable. PTS/DTS are carried through in milliseconds.
//
// The return value is a complete FLV file: the 13-byte header, one tag per
// elementary stream payload, and the PreviousTagSize fields.
func TS2FLV(ts []byte) []byte {
	pesList, _ := ReassembleTSWithCount(ts)

	// The writer needs an anchor to derive timestamps from; for a remux the
	// timestamps are absolute media times, so anchoring at the epoch makes
	// TagTimestamp return the raw millisecond value.
	writer := container.NewFLVWriterAt(time.Unix(0, 0))
	var out []byte
	out = append(out, 'F', 'L', 'V', 0x01, 0x00, 0, 0, 0, 0, 0, 0, 0, 0)

	// The first frame's timestamp anchors the media clock; FLV tag timestamps
	// are relative to the start of the stream, so the anchor is subtracted.
	var firstPTS *time.Time

	for _, item := range pesList {
		u := &stream.Unit{
			Codec:   "h264",
			Kind:    stream.KindVideo,
			Payload: container.ParseAnnexB(item.Data),
			PTS:     time.UnixMilli(int64(item.PTS / 90)),
			DTS:     time.UnixMilli(int64(item.DTS / 90)),
		}
		if item.StreamID == 0xC0 {
			u.Kind = stream.KindAudio
			u.Codec = "aac"
		}
		if len(u.Payload) == 0 {
			continue
		}
		frames, err := writer.Pack(u)
		if err != nil {
			continue
		}
		for _, f := range frames {
			if !f.PTS.IsZero() && firstPTS == nil {
				t := f.PTS
				firstPTS = &t
			}
			var ts uint32
			if firstPTS != nil && !f.PTS.IsZero() {
				ts = uint32(f.PTS.Sub(*firstPTS).Milliseconds())
			}
			// The tag type is derived from the unit kind: video tags carry the
			// AVC header (0x09) and audio tags the AAC header (0x08).
			var tagType byte
			if u.Kind == stream.KindAudio {
				tagType = 0x08
			} else {
				tagType = 0x09
			}
			out = append(out, container.EncodeTag(tagType, ts, uint32(len(f.Data)), f.Data)...)
		}
	}
	return out
}

// FLV2TS demuxes an FLV container and remuxes the elementary streams into a
// complete MPEG-TS byte stream. Each video tag body is AVCC; TS needs Annex-B,
// so it is converted with container.AnnexB before packing. Audio tags are
// passed through as AAC payloads.
func FLV2TS(flv []byte) []byte {
	bodies, types, headers, err := container.ParseFLVTagsWithTS(flv)
	if err != nil {
		return nil
	}
	// The TS writer needs the stream type declared or the PMT points at a
	// stream with no type; and it must emit PAT/PMT before the first PES or a
	// receiver cannot discover the elementary stream at all.
	writer := container.NewTSWriter(container.TSConfig{
		StreamType: container.TSStreamTypeH264,
	})
	var out []byte
	for _, pkt := range writer.PATPMT() {
		out = append(out, pkt...)
	}
	for i, body := range bodies {
		u := &stream.Unit{
			PTS: time.UnixMilli(int64(headers[i].Timestamp)),
			DTS: time.UnixMilli(int64(headers[i].Timestamp)),
		}
		switch types[i] {
		case 0x09: // video
			if payload, ok := container.ParseTagBody(body); ok {
				u.Codec = "h264"
				u.Kind = stream.KindVideo
				u.Payload = container.AnnexB(payload)
				u.Key = len(payload) > 0 && container.IsIDR(payload)
			}
		case 0x08: // audio
			if payload, ok := container.ParseAudioTagBody(body); ok {
				u.Codec = "aac"
				u.Kind = stream.KindAudio
				u.Payload = payload
			}
		default:
			continue
		}
		if len(u.Payload) == 0 {
			continue
		}
		for _, pkt := range writer.Pack(u) {
			out = append(out, pkt...)
		}
	}
	return out
}
