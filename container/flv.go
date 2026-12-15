// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Container writer for the Flash Video family of formats.
//
// FLV is used by two things in scope: the long-lived live streaming variant and
// the segment file variant. Both share the same tag framing, so one writer
// serves both.
//
// FLV timestamps are 32-bit and signed, so a stream running longer than
// 1 h 7 min 30 s wraps negative. That is a property of the format, not a bug:
// the unwrap on read is what keeps a stream continuous across the wrap point.
package container

import (
	"encoding/binary"
	"errors"
	"time"

	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// flvTagVideo is the tag type for video.
const flvTagVideo byte = 0x09

// flvTagAudio is the tag type for audio.
const flvTagAudio byte = 0x08

// flvAudioAACHeader is the first byte of an AAC audio tag:
// sound_format=10 (AAC), sound_rate=3 (44 kHz), sound_size=1 (16-bit),
// sound_type=1 (stereo). The rate/size/type bits are informational for AAC but
// FFmpeg uses them to initialize the stream before parsing AudioSpecificConfig;
// 0xA1 announces 5.5 kHz / 8-bit and produces hundreds of decode errors.
const flvAudioAACHeader byte = 0xAF

// flvVideoAVC is the video codec id for H.264/AVC. It is 7: codec id 1 is
// MP3, so writing it emits a stream every real player treats as audio.
const flvVideoAVC byte = 0x07

// flvVideoHEVC is the video codec id for H.265/HEVC, added by the enhanced
// FLV extension. A HEVC picture written under the AVC id is read as H.264 and
// fails to decode, so the field is a per-writer setting rather than a constant.
const flvVideoHEVC byte = 0x0C

// flvFrameKey is frame_type 1 (key) in the high four bits of the video tag's
// first byte. A config record is always a key frame.
const flvFrameKey byte = 0x10

// flvFrameInter is frame_type 2, an inter frame.
const flvFrameInter byte = 0x20

// AVC packet type in the second byte.
const (
	// flvPacketSetup marks an AVC decoder configuration record.
	flvPacketSetup byte = 0x00
	// flvPacketCoded marks a whole access unit. It is the only value a stream
	// that never splits may use.
	flvPacketCoded byte = 0x01
	// The remaining three label pieces of one access unit split across tags. A
	// decoder groups pieces into a picture by reading these, so a piece written
	// as flvPacketCoded is taken to be a frame in its own right and the tail of
	// a picture is decoded as if it were the whole of one.
	flvPacketStart byte = 0x02
	flvPacketMid   byte = 0x03
	flvPacketEnd   byte = 0x04
)

// flvMaxTagSize is the largest tag body allowed.
const flvMaxTagSize = 16383

// flvVideoHeader is the AVC frame header: frame type and codec id, the packet
// type, and the composition offset. Everything after it is access unit data,
// which is why a split tag keeps its own five-byte header rather than sharing
// one across the pieces.
const flvVideoHeader = 5

// flvTimeOffset is 30 s in milliseconds, applied so a stream that joins
// mid-live does not report a huge offset and so the timestamp is well within
// the safe positive range.
const flvTimeOffset = 30 * 1000

// FLVWriter emits Flash Video tags.
//
// It is a per-sink writer driven from one goroutine, which is the contract the
// packer interface documents. That is what lets Pack re-anchor on the first
// unit without a lock: a sink writer is never shared between connections.
type FLVWriter struct {
	anchor time.Time
	// codecID is the video codec id written into the tag's first byte. AVC is
	// the historical default and the value every existing caller expects.
	codecID byte
}

// NewFLVWriter builds an H.264 writer anchored to now.
func NewFLVWriter() *FLVWriter {
	return &FLVWriter{anchor: time.Now().UTC(), codecID: flvVideoAVC}
}

// NewFLVWriterAt anchors an H.264 writer to a caller-supplied reference time,
// which makes output deterministic in tests.
func NewFLVWriterAt(anchor time.Time) *FLVWriter {
	return &FLVWriter{anchor: anchor, codecID: flvVideoAVC}
}

// NewFLVWriterHEVCAt builds a writer for H.265, anchored to a caller-supplied
// reference time. The codec id is written into every video tag, and a HEVC
// picture under the AVC id would be decoded as H.264 and refused.
func NewFLVWriterHEVCAt(anchor time.Time) *FLVWriter {
	return &FLVWriter{anchor: anchor, codecID: flvVideoHEVC}
}

// Pack emits the tags for one unit.
//
// A unit larger than the tag limit is split across tags carrying the same
// timestamp, which is legal and what real encoders do. The first split tag
// carries the composition offset; the rest do not, so the receiver reassembles
// on frame type rather than by index.
func (w *FLVWriter) Pack(u *stream.Unit) ([]registry.Frame, error) {
	if u.Kind == stream.KindAudio {
		return []registry.Frame{w.audioTag(u)}, nil
	}
	if len(u.Payload) > flvMaxTagSize {
		return w.splitVideo(u), nil
	}
	return []registry.Frame{w.videoTag(u)}, nil
}

// videoTag builds one video tag body carrying a complete access unit.
func (w *FLVWriter) videoTag(u *stream.Unit) registry.Frame {
	return w.videoTagPacket(u, flvPacketCoded)
}

// videoTagPacket builds one video tag body, with the AVCPacketType chosen by
// the caller. splitVideo needs its own values for the pieces of a split unit.
func (w *FLVWriter) videoTagPacket(u *stream.Unit, pkt byte) registry.Frame {
	body := make([]byte, 0, flvVideoHeader+len(u.Payload))

	// frame_type occupies bits 4..7 and codec_id bits 0..3, so a key frame is
	// 0x17 and an inter frame 0x27 for AVC, 0x1C/0x2C for HEVC. frame_type is
	// one field rather than two independent bits: OR-ing inter and key gives
	// frame_type 3, which the spec does not define and which no player accepts.
	head := w.codecID | flvFrameInter
	if IsVideoKey(u) {
		head = w.codecID | flvFrameKey
	}
	body = append(body, head)

	// AVC packet type: coded frames carry the 24-bit composition offset. Every
	// piece of a split unit carries it too, which the decoder reads only from
	// the first; omitting it would not help because the field is not optional.
	body = append(body, pkt)

	comp := int32(0)
	if !u.PTS.IsZero() && !u.DTS.IsZero() {
		comp = int32(u.PTS.Sub(u.DTS).Milliseconds())
		if comp > 0x7FFFFF {
			comp = 0x7FFFFF
		}
		if comp < -0x800000 {
			comp = -0x800000
		}
	}
	body = append(body, byte(comp>>16), byte(comp>>8), byte(comp))

	// The access unit is the rest of the tag: NAL units, each with its own
	// 32-bit big-endian length. There is no access-unit length field, which is
	// what this function used to write. That extra four bytes read as the first
	// NAL's length and its length bytes read as a NAL header of type 0, so the
	// whole unit decoded as one bogus NAL and every frame came out as
	// "missing picture in access unit". ffmpeg's own FLV muxer writes the same
	// five-byte header and then the length-prefixed NALs, with no length of the
	// whole unit.
	body = append(body, u.Payload...)

	return registry.Frame{
		Data: body,
		Key:  IsVideoKey(u),
		PTS:  u.PTS,
		DTS:  u.DTS,
	}
}

// audioTag builds one audio tag body.
//
// Byte 0 is the FLV audio header: sound_format(4) | sound_rate(2) |
// sound_size(1) | sound_type(1). AAC is sound_format 10 (0xA0); for AAC the
// lower nibble is conventionally 0xF (44 kHz / 16-bit / stereo), matching
// FFmpeg and OBS. Byte 1 is the AAC packet type: 0x00 sequence header,
// 0x01 raw access unit.
//
// A wrong value here is a hard failure rather than a degraded stream: the
// decoder cannot infer the format from the payload, so it rejects the track
// outright.
func (w *FLVWriter) audioTag(u *stream.Unit) registry.Frame {
	body := make([]byte, 0, 2+len(u.Payload))
	body = append(body, flvAudioAACHeader, 0x01)
	body = append(body, u.Payload...)
	return registry.Frame{Data: body, Key: true, PTS: u.PTS, DTS: u.DTS}
}

// AVCSetupTag builds an AVC decoder configuration record (packet type 0).
//
// This tag is the reason a decoder can start at all: H.264 has no in-band
// stream syntax, so the SPS and PPS must be delivered out of band, and FLV
// delivers them as one extra tag ahead of the first coded frame. A player that
// never sees it renders nothing, so omitting it is a total failure rather than
// a degraded one.
//
// The body is frame_type 4 (key) | packet_type 0 | three zero bytes |
// configVersion | profile_idc | profile_compatibility | level_idc |
// lengthSizeMinusOne | numOfSPS | uint16be len(SPS) | SPS | numOfPPS |
// uint16be len(PPS) | PPS.
//
// The three zero bytes are where coded frames keep their composition offset;
// ffmpeg writes them here too, and the record then starts at index 5. Reading
// that index as an AVCC length is the failure this function used to have: the
// record's profile and parameter set lengths are 16 bits, not 32, and the
// profile bytes come from the SPS, so writing the AVCC form produced a tag
// ffmpeg read as a 2.7 megabyte extradata and refused, and the three profile
// fields a decoder wants out of the record were missing entirely.
func AVCSetupTag(sps, pps []byte) registry.Frame {
	// The record carries the profile bytes where the SPS keeps them, so they
	// are copied rather than invented. Byte 0 is the NAL type; bytes 1..3 are
	// profile_idc, profile_compatibility and level_idc.
	prof, compat, lev := byte(0), byte(0), byte(0)
	if len(sps) >= 4 {
		prof, compat, lev = sps[1], sps[2], sps[3]
	}

	body := []byte{
		flvVideoAVC | flvFrameKey, flvPacketSetup, 0, 0, 0,
		0x01, prof, compat, lev, 0xFF, 0xE1,
	}
	body = append(body, byte(len(sps)>>8), byte(len(sps)))
	body = append(body, sps...)
	body = append(body, 0x01, byte(len(pps)>>8), byte(len(pps)))
	body = append(body, pps...)
	return registry.Frame{Data: body, Key: true, Config: true}
}

// HEVCSetupTag builds an HEVC decoder configuration record for FLV, the
// packet-type-0 counterpart of AVCSetupTag.
//
// The record shape follows the enhanced FLV extension: frame_type 4 (key) |
// codec_id 12 (HEVC) | packet_type 0 | three zero bytes, then the HEVC
// decoder configuration record (ISO 14496-15) carrying VPS, SPS and PPS each
// with a 16-bit length prefix. The three parameter sets are mandatory for a
// decoder to start, so an empty one yields no tag rather than a broken one.
//
// The configuration record's header is a fixed 23-byte prefix (configuration
// version, general profile/tier/level fields, and the array count), which is
// why the body starts with 23 zero bytes before the first parameter-set array.
func HEVCSetupTag(vps, sps, pps []byte) registry.Frame {
	if len(vps) == 0 || len(sps) == 0 || len(pps) == 0 {
		return registry.Frame{}
	}
	// The first parameter-set array is VPS (array_completeness 0x80 | NAL type 32),
	// then SPS (type 33), then PPS (type 34), in the ISO 14496-15 mandated order.
	body := []byte{
		flvVideoHEVC | flvFrameKey, flvPacketSetup, 0, 0, 0,
	}
	// 23-byte configuration record header: configuration version, general
	// profile/tier/level fields, and reserved bits, all left at their declared
	// minimum. The arrays that follow are described by the next byte.
	body = append(body, make([]byte, 23)...)
	body = append(body, 0x03) // numOfArrays = 3
	// Each array entry is array_completeness(1) | reserved(7) | NAL unit type(1),
	// then a 16-bit length and the parameter set.
	body = append(body, 32<<1, byte(len(vps)>>8), byte(len(vps)))
	body = append(body, vps...)
	body = append(body, 33<<1, byte(len(sps)>>8), byte(len(sps)))
	body = append(body, sps...)
	body = append(body, 34<<1, byte(len(pps)>>8), byte(len(pps)))
	body = append(body, pps...)
	return registry.Frame{Data: body, Key: true, Config: true}
}

// ParseHEVCSetupTag reads the VPS, SPS and PPS back out of an HEVC decoder
// configuration record. It reports false when the body is a coded frame.
func ParseHEVCSetupTag(tagBody []byte) (vps, sps, pps []byte, ok bool) {
	if len(tagBody) < 5+23+3 || tagBody[0]&0x0F != flvVideoHEVC ||
		tagBody[1] != flvPacketSetup {
		return nil, nil, nil, false
	}
	// Skip the fixed configuration header: 23 bytes of profile/tier/level fields
	// plus the numOfArrays byte, then the parameter-set arrays.
	at := 5 + 23 + 1
	for at < len(tagBody) {
		if len(tagBody)-at < 3 {
			return nil, nil, nil, false
		}
		nalType := (tagBody[at] >> 1) & 0x3F
		n := int(tagBody[at+1])<<8 | int(tagBody[at+2])
		at += 3
		if n == 0 || n > len(tagBody)-at {
			return nil, nil, nil, false
		}
		data := tagBody[at : at+n]
		at += n
		switch nalType {
		case 32: // VPS
			vps = data
		case 33: // SPS
			sps = data
		case 34: // PPS
			pps = data
		}
	}
	if len(vps) == 0 || len(sps) == 0 || len(pps) == 0 {
		return nil, nil, nil, false
	}
	return vps, sps, pps, true
}

// IsHEVCTagBody reports whether a tag body is an HEVC video body, which is how
// a reader separates an HEVC stream from an AVC one on the same FLV path.
func IsHEVCTagBody(tagBody []byte) bool {
	return len(tagBody) > 0 && tagBody[0]&0x0F == flvVideoHEVC
}

// AACSequenceTag builds the AAC sequence start for FLV.
//
// It is byte-identical to an audio tag minus the access unit: 0xAF 0x00
// followed by the AudioSpecificConfig. Emitting it as a plain frame rather than
// a separate type keeps the FLV writer's output on one code path.
func AACSequenceTag(asiof []byte) registry.Frame {
	body := make([]byte, 0, 2+len(asiof))
	body = append(body, flvAudioAACHeader, 0x00)
	body = append(body, asiof...)
	return registry.Frame{Data: body, Key: true, Config: true}
}

// ParseAVCSetupTag reads the SPS and PPS back out of an AVC decoder
// configuration record. It reports false when the body is a coded frame rather
// than a config record, which is how a reader distinguishes the two.
func ParseAVCSetupTag(tagBody []byte) (sps, pps []byte, ok bool) {
	// 0x17 0x00 | composition offset(3) | configVersion(5) | profile_idc(6) |
	// profile_compatibility(7) | level_idc(8) | lengthSizeMinusOne(9) |
	// numOfSPS(10) | uint16be SPS length(11..)
	if len(tagBody) < 13 || tagBody[0]&0x0F != flvVideoAVC ||
		tagBody[1] != flvPacketSetup {
		return nil, nil, false
	}
	// Each of these must hold one fixed value, and each is a byte an AVCC
	// payload sitting at the same offset would not have: an AVCC payload reads
	// configVersion 0, and its length byte lands where lengthSizeMinusOne is.
	if tagBody[2] != 0 || tagBody[3] != 0 || tagBody[4] != 0 ||
		tagBody[5] != 0x01 || tagBody[9] != 0xFF || tagBody[10]&0x1F != 1 {
		return nil, nil, false
	}
	var rest []byte
	sps, rest, ok = readLen16(tagBody[11:])
	if !ok || len(rest) < 3 || rest[0] != 1 {
		return nil, nil, false
	}
	pps, _, ok = readLen16(rest[1:])
	return sps, pps, ok
}

// readLen16 reads one uint16be-length-prefixed element, which is the record's
// own form. Coded frames use 32-bit lengths; that difference is what makes the
// two shapes distinguishable at the same offset.
func readLen16(data []byte) (elem, rest []byte, ok bool) {
	if len(data) < 2 {
		return nil, nil, false
	}
	n := int(binary.BigEndian.Uint16(data[:2]))
	if n == 0 || n > len(data)-2 {
		return nil, nil, false
	}
	return data[2 : 2+n], data[2+n:], true
}

// splitVideo splits an oversized unit across several tags.
//
// A cut can only fall between NAL units: each tag re-opens the access unit with
// its own length prefixes, so a boundary inside a NAL leaves the next tag
// holding bytes that are neither a length nor a NAL, and every tag after the
// split is unreadable. A NAL larger than one tag cannot be cut at all, so the
// pieces that do not fit are dropped rather than emitted truncated, which a
// decoder would discard anyway.
//
// The pieces carry the start, intermediate and end packet types rather than the
// coded-frame type. Those three are how a decoder knows the tags belong to one
// picture, and a piece written as flvPacketCoded is read as a frame in its own
// right. That is what turned a split key frame into one decodable picture
// followed by a run of "Invalid NAL unit size" errors, one per tail piece.
func (w *FLVWriter) splitVideo(u *stream.Unit) []registry.Frame {
	key := IsVideoKey(u)

	// Cut the unit into runs of whole NAL units, each of which fits a tag.
	var pieces [][]byte
	remain := u.Payload
	for len(remain) > 0 {
		n := 0
		for len(remain) > 0 {
			l := avccEntryLen(remain)
			if l == 0 || n+l > flvMaxTagSize-flvVideoHeader {
				break
			}
			n += l
		}
		if n == 0 {
			break
		}
		pieces = append(pieces, remain[:n])
		remain = remain[n:]
	}

	out := make([]registry.Frame, 0, len(pieces))
	for i, piece := range pieces {
		pkt := flvPacketMid
		if i == 0 {
			pkt = flvPacketStart
		} else if i == len(pieces)-1 {
			pkt = flvPacketEnd
		}
		out = append(out, w.videoTagPacket(&stream.Unit{
			Kind:    u.Kind,
			Codec:   u.Codec,
			Payload: piece,
			Key:     key,
			PTS:     u.PTS,
			DTS:     u.DTS,
		}, pkt))
	}
	return out
}

// isFLVCodedPacket reports whether a packet type carries access unit data: a
// whole unit, or one piece of a unit split across tags. The decoder
// configuration record and every value outside the range are not, and parsing
// one as a picture is how a configuration tag would silently become a frame.
func isFLVCodedPacket(b byte) bool {
	return b == flvPacketCoded || b == flvPacketStart || b == flvPacketMid || b == flvPacketEnd
}

// avccEntryLen is the on-the-wire size of one length-prefixed NAL unit, or zero
// when the bytes hold no complete one.
func avccEntryLen(data []byte) int {
	if len(data) < 4 {
		return 0
	}
	n := int(binary.BigEndian.Uint32(data[:4]))
	if n == 0 || len(data) < 4+n {
		return 0
	}
	return 4 + n
}

// TagTimestamp converts an absolute time into an FLV tag timestamp relative to
// this writer's anchor. Every FLV-family adapter uses the writer's own clock,
// which is what keeps several multiplexers on one path agreeing.
func (w *FLVWriter) TagTimestamp(t time.Time) uint32 {
	if t.IsZero() {
		return 0
	}
	d := t.Sub(w.anchor)
	if d < 0 {
		d = 0
	}
	ms := int64(d/time.Millisecond) + flvTimeOffset
	if ms < 0 {
		ms = 0
	}
	return uint32(ms)
}

// Anchor reports the reference instant timestamps are measured from.
func (w *FLVWriter) Anchor() time.Time { return w.anchor }

// EncodeTag serialises one frame into a full Flash Video tag, header and size
// included, followed by the PreviousTagSize field.
//
// Every multi-byte field is big-endian. FLV is network byte order throughout,
// and this is where the writer used to get it wrong: the size and timestamp
// bytes came out in host order, so a 45-byte body announced itself as 2,949,120
// on a little-endian host. ffmpeg's demuxer recovered anyway, which is why the
// defect hid behind a bare "Packet mismatch" warning; ffprobe still computed a
// two megabyte extradata from the bogus size and refused the stream. Timestamp
// occupies four bytes here: the 24-bit field plus its TimestampExtended byte,
// and PreviousTagSize is the total size of the tag that precedes this one, all
// four of its bytes written, so that a second tag lands where the spec says it
// must rather than four bytes short.
func EncodeTag(tagType byte, ts, bodyLen uint32, body []byte) []byte {
	head := make([]byte, 0, 11+len(body)+4)
	head = append(head, tagType)
	head = append(head, byte(bodyLen>>16), byte(bodyLen>>8), byte(bodyLen))
	head = append(head, byte(ts>>16), byte(ts>>8), byte(ts), byte(ts>>24))
	head = append(head, 0, 0, 0)
	head = append(head, body...)
	tagSize := bodyLen + 11
	head = append(head, byte(tagSize>>24), byte(tagSize>>16), byte(tagSize>>8), byte(tagSize))
	return head
}

// ParseTagBody extracts the access-unit payload from an AVC video tag body.
//
// A coded-frame body is frame_type(1) | packet_type(1) | composition_offset(3)
// and then the access unit itself, so the payload starts five bytes in and runs
// to the end of the tag. There is no access-unit length to step past, and this
// reader used to treat the first NAL's length as one, returning a payload four
// bytes short of the real one.
//
// The prefixes are walked rather than assumed. A tag that stops mid-NAL is not
// a frame; returning its bytes would let a decoder swallow a half picture and
// treat it as a key frame.
func ParseTagBody(tagBody []byte) ([]byte, bool) {
	if len(tagBody) < flvVideoHeader+4 {
		return nil, false
	}
	// Both AVC (id 7) and HEVC (id 12) coded frames use the same five-byte
	// header followed by AVCC-length-prefixed NALs. The codec id is what
	// separates them, and accepting one when the other was expected is a
	// misparse that yields garbage; ParseAVCSetupTag and ParseHEVCSetupTag
	// already discriminate the config records the same way.
	if (tagBody[0]&0x0F != flvVideoAVC && tagBody[0]&0x0F != flvVideoHEVC) ||
		!isFLVCodedPacket(tagBody[1]) {
		return nil, false
	}
	at := flvVideoHeader
	for at < len(tagBody) {
		l := avccEntryLen(tagBody[at:])
		if l == 0 {
			return nil, false
		}
		at += l
	}
	return tagBody[flvVideoHeader:], true
}

// ParseAudioTagBody extracts the raw AAC payload from an audio tag body.
func ParseAudioTagBody(tagBody []byte) ([]byte, bool) {
	if len(tagBody) < 3 {
		return nil, false
	}
	return tagBody[2:], true
}

// ParseTagType reports whether a tag body is a video, audio, or script tag.
//
// It is inferred from the body because a raw stream may reach the parser with
// the tag header already consumed. The audio rule comes first: a video body's
// high nibble is 0x1 or 0x4 (frame_type in bits 5..6), which never overlaps
// the audio sound_format range, so the high nibble is a clean discriminator.
// Putting the video rule first misclassifies every real AAC stream, whose first
// byte has high nibble 0xA and whose low nibble is coincidentally the AVC codec id.
func ParseTagType(tagBody []byte) byte {
	if len(tagBody) == 0 {
		return 0
	}
	switch {
	case tagBody[0]>>4 >= 0x08:
		return flvTagAudio
	case tagBody[0]>>4 == 0x01 || tagBody[0]>>4 == 0x02:
		return flvTagVideo
	default:
		return 0
	}
}

// ParseFLVTags splits a byte stream into tag bodies and their types.
//
// The header, when present, is consumed first. Two tolerances apply:
//
//   - A leading tag with an empty body is skipped. FFmpeg emits one before any
//     media so that the tag header's PreviousTagSize field has something to
//     point at; it carries no media and returning it would confuse a caller
//     that maps bodies onto access units.
//   - A 3-byte PreviousTagSize is accepted. The spec defines four bytes, and
//     ffmpeg writes four, but some producers write three. Skipping a tag that
//     does not have them would drop the rest of the stream, so the short form
//     is tried second.
//
// The function stops at the first incomplete tag rather than erroring, so it
// can be fed from a live stream.
func ParseFLVTags(data []byte) ([][]byte, []byte, error) {
	var bodies [][]byte
	var types []byte

	at := 0
	if len(data) >= 4 && data[0] == 'F' && data[1] == 'L' && data[2] == 'V' {
		if len(data) < 13 {
			return nil, nil, errors.New("flv: truncated header")
		}
		at = 13
	}
	for at+11 <= len(data) {
		tagType := data[at]
		bodySize := uint32(data[at+1])<<16 | uint32(data[at+2])<<8 | uint32(data[at+3])
		if at+11+int(bodySize) > len(data) {
			break
		}
		body := data[at+11 : at+11+int(bodySize)]
		if len(body) > 0 {
			bodies = append(bodies, body)
			types = append(types, tagType)
		}
		nxt := at + 11 + int(bodySize)
		if nxt+4 <= len(data) {
			at = nxt + 4
		} else if nxt+3 <= len(data) {
			at = nxt + 3
		} else {
			break
		}
	}
	return bodies, types, nil
}

// TagHeader is the parsed header of one FLV tag.
type TagHeader struct {
	Type      byte
	Timestamp uint32
	StreamID  uint32
}

// ParseFLVTagsWithTS splits a byte stream into tag bodies, types, and headers.
// It returns the timestamp (in milliseconds) and stream ID for each tag. The
// timestamp lives in bytes 4..7 of the 11-byte tag header: 24 bits big-endian
// plus one extension byte (the 0x80 flag + the high byte).
//
// The same tolerances as ParseFLVTags apply: an empty leading body is skipped
// and a 3-byte PreviousTagSize is accepted.
func ParseFLVTagsWithTS(data []byte) ([][]byte, []byte, []TagHeader, error) {
	var bodies [][]byte
	var types []byte
	var headers []TagHeader

	at := 0
	if len(data) >= 4 && data[0] == 'F' && data[1] == 'L' && data[2] == 'V' {
		if len(data) < 13 {
			return nil, nil, nil, errors.New("flv: truncated header")
		}
		at = 13
	}
	for at+11 <= len(data) {
		tagType := data[at]
		bodySize := uint32(data[at+1])<<16 | uint32(data[at+2])<<8 | uint32(data[at+3])
		if at+11+int(bodySize) > len(data) {
			break
		}
		body := data[at+11 : at+11+int(bodySize)]
		if len(body) > 0 {
			bodies = append(bodies, body)
			types = append(types, tagType)
			// timestamp: 24-bit big-endian at [at+4..at+6], extension byte at
			// [at+7]. Bit 7 of the extension byte is the 0x80 flag (reserved);
			// the remaining 8 bits are the high byte of the timestamp.
			ts := uint32(data[at+4])<<16 | uint32(data[at+5])<<8 | uint32(data[at+6])
			ext := data[at+7]
			if ext&0x80 != 0 {
				ts |= uint32(ext&0x7F) << 24
			}
			streamID := uint32(data[at+8])<<16 | uint32(data[at+9])<<8 | uint32(data[at+10])
			headers = append(headers, TagHeader{Type: tagType, Timestamp: ts, StreamID: streamID})
		}
		nxt := at + 11 + int(bodySize)
		if nxt+4 <= len(data) {
			at = nxt + 4
		} else if nxt+3 <= len(data) {
			at = nxt + 3
		} else {
			break
		}
	}
	return bodies, types, headers, nil
}
