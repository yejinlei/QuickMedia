// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package container

import (
	"bytes"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/kernel/stream"
)

// TestFLVVideoTagRoundTrip pins the AVC coded-frame layout.
//
// The layout is frame_type | packet_type | composition_offset(3) | access unit,
// and nothing else. Every byte of the header is load-bearing: the offset is
// where a decoder lines the picture up, and the access unit starts the very
// byte after it, each NAL already carrying its own 32-bit length. Writing a
// length for the whole unit, which this did, makes the first NAL read as 6 KB
// of data starting with a zero NAL type, so a player prints "missing picture in
// access unit" for the whole stream while the tag still looks well formed.
func TestFLVVideoTagRoundTrip(t *testing.T) {
	sps := []byte{0x67, 0x64, 0x00, 0x1e, 0xac, 0x23, 0xd1, 0x00}
	pps := []byte{0x68, 0xee, 0x3c, 0x80}
	nals := [][]byte{sps, pps, {0x65, 0x14, 0x01, 0xab, 0x3c, 0x80, 0x20, 0x01}}
	au := EncodeAU(nals)

	w := NewFLVWriterAt(time.Unix(1700000000, 0))
	u := &stream.Unit{
		Kind: stream.KindVideo, Payload: au,
		PTS: time.Unix(1700000030, 0).Add(200 * time.Millisecond),
		DTS: time.Unix(1700000030, 0),
	}
	u.Retain()
	defer u.Release()

	frames, err := w.Pack(u)
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	if len(frames) != 1 {
		t.Fatalf("got %d frames, want 1", len(frames))
	}
	body := frames[0].Data

	// PTS is 200 ms ahead of DTS, so the composition offset is 0xC8 and the
	// access unit starts at byte five. Pinning the header byte for byte is what
	// keeps the extra four-byte unit length from coming back.
	if want := []byte{0x17, flvPacketCoded, 0x00, 0x00, 0xC8}; !bytes.Equal(body[:flvVideoHeader], want) {
		t.Fatalf("header = % x\nwant       % x", body[:flvVideoHeader], want)
	}
	if !bytes.Equal(body[flvVideoHeader:], au) {
		t.Fatalf("the access unit is not the tail of the tag:\n got % x\nwant % x",
			body[flvVideoHeader:], au)
	}

	payload, ok := ParseTagBody(body)
	if !ok {
		t.Fatal("ParseTagBody rejected a valid coded frame")
	}
	if !bytes.Equal(payload, au) {
		t.Fatalf("payload mismatch:\n got % x\nwant % x", payload, au)
	}
	if !IsVideoKey(u) || !frames[0].Key {
		t.Fatal("IDR access unit must be reported as a key frame")
	}
}

// TestFLVInterFrameHead pins the first byte of a non-key frame.
//
// frame_type is a 4-bit field, so key and inter are alternatives. Writing them
// as two bits that OR together produces 0x37, which is frame_type 3: the spec
// does not define it, ParseTagBody rejects it, and the writer's own key check
// passes anyway because the codec id is still 7. Neither failure is visible
// until a real player refuses the stream, so the byte is asserted directly.
func TestFLVInterFrameHead(t *testing.T) {
	// A non-IDR slice: NAL type 1, not 5. IsVideoKey falls back to IsIDR, so
	// an IDR NAL anywhere in the unit would turn this into a key frame.
	au := EncodeAU([][]byte{{0x01, 0x14, 0x01, 0xab, 0x3c, 0x80, 0x20, 0x01}})

	w := NewFLVWriterAt(time.Unix(1700000000, 0))
	u := &stream.Unit{
		Kind: stream.KindVideo, Payload: au,
		PTS: time.Unix(1700000030, 0),
		DTS: time.Unix(1700000030, 0),
	}
	u.Retain()
	defer u.Release()

	frames, err := w.Pack(u)
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	if len(frames) != 1 {
		t.Fatalf("got %d frames, want 1", len(frames))
	}
	body := frames[0].Data
	if body[0] != 0x27 || body[1] != flvPacketCoded {
		t.Fatalf("header = %02x %02x, want 27 %02x", body[0], body[1], flvPacketCoded)
	}
	if ParseTagType(body) != flvTagVideo {
		t.Fatalf("ParseTagType = 0x%02x, want video (0x%02x)", ParseTagType(body), flvTagVideo)
	}
	if frames[0].Key {
		t.Fatal("a non-IDR access unit must not be reported as a key frame")
	}
}

// TestFLVAVCSetupTagRoundTrip checks that the decoder configuration record
// survives a write and read, and that its bytes match what ffmpeg emits.
func TestFLVAVCSetupTagRoundTrip(t *testing.T) {
	sps := []byte{0x67, 0x64, 0x00, 0x1e, 0xac, 0x23, 0xd1, 0x00}
	pps := []byte{0x68, 0xee, 0x3c, 0x80}

	f := AVCSetupTag(sps, pps)
	if !f.Config {
		t.Fatal("setup tag must carry Config")
	}
	body := f.Data

	// The golden bytes are ffmpeg's own output for this SPS and PPS, captured
	// with -c:v libx264 -f flv: the record is configVersion 1, the three
	// profile bytes copied out of the SPS, 0xFF for 32-bit NAL lengths and 0xE1
	// for one SPS, then the SPS and PPS with 16-bit lengths. Comparing the whole
	// body rather than individual offsets is what pins the record's shape.
	want := []byte{
		0x17, 0x00, 0, 0, 0,
		0x01, 0x64, 0x00, 0x1e, 0xFF, 0xE1,
		0x00, 0x08,
	}
	want = append(want, sps...)
	want = append(want, 0x01, 0x00, 0x04)
	want = append(want, pps...)
	if !bytes.Equal(body, want) {
		t.Fatalf("config record:\n got % x\nwant % x", body, want)
	}

	gotSps, gotPps, ok := ParseAVCSetupTag(body)
	if !ok {
		t.Fatal("ParseAVCSetupTag rejected its own output")
	}
	if !bytes.Equal(gotSps, sps) || !bytes.Equal(gotPps, pps) {
		t.Fatalf("round trip: sps % x pps % x, want % x % x", gotSps, gotPps, sps, pps)
	}

	// A coded frame must not parse as a config record.
	if _, _, ok := ParseAVCSetupTag([]byte{0x17, flvPacketCoded, 0, 0, 0}); ok {
		t.Fatal("coded frame misread as a decoder configuration record")
	}

	// The shape this record used to be emitted as: an AVCC payload straight
	// after the header. Its configVersion reads 0, which is the byte that
	// separates the two, so a parser that skipped the check reads AVCC
	// lengths and derives a 2.7 megabyte extradata size from a 42 byte tag.
	avcc := []byte{0x17, flvPacketSetup, 0, 0, 0, 0, 0, 0, 0, 0xFF, 0xE1, 0, 0x19}
	avcc = append(avcc, sps...)
	if _, _, ok := ParseAVCSetupTag(avcc); ok {
		t.Fatal("an AVCC-shaped payload parsed as a decoder configuration record")
	}
}

// TestFLVAACSequenceTag checks the AAC sequence start, which is the audio
// equivalent of the SPS+PPS record. Without it the audio track is refused
// outright rather than playing badly.
func TestFLVAACSequenceTag(t *testing.T) {
	asiof := []byte{0x11, 0x90}

	f := AACSequenceTag(asiof)
	if !f.Config {
		t.Fatal("sequence tag must carry Config")
	}
	want := []byte{0xAF, 0x00, 0x11, 0x90}
	if !bytes.Equal(f.Data, want) {
		t.Fatalf("sequence tag = % x, want % x", f.Data, want)
	}

	payload, ok := ParseAudioTagBody(f.Data)
	if !ok || !bytes.Equal(payload, asiof) {
		t.Fatalf("sequence payload = % x (ok=%v), want % x", payload, ok, asiof)
	}
}

// TestFLVAudioTagHeader pins the AAC tag header bytes.
//
// Byte 0 encodes sound_format 10 in its high nibble. The lower nibble must be
// 0xF for the conventional 44 kHz/16-bit/stereo layout; 0xA1 makes FFmpeg treat
// AAC as 5.5 kHz/8-bit before the ASC is parsed. Byte 1 is the AAC packet type:
// 0 for the AudioSpecificConfig sequence header, 1 for raw access units.
func TestFLVAudioTagHeader(t *testing.T) {
	w := NewFLVWriterAt(time.Time{})
	u := &stream.Unit{Kind: stream.KindAudio, Payload: []byte{0x21, 0x6f, 0x84}}
	u.Retain()
	defer u.Release()

	frames, err := w.Pack(u)
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	if len(frames) != 1 {
		t.Fatalf("got %d frames, want 1", len(frames))
	}
	body := frames[0].Data
	if body[0] != 0xAF || body[1] != 0x01 {
		t.Fatalf("audio header = %02x %02x, want af 01", body[0], body[1])
	}
	if ParseTagType(body) != flvTagAudio {
		t.Fatalf("ParseTagType = 0x%02x, want audio", ParseTagType(body))
	}
	payload, ok := ParseAudioTagBody(body)
	if !ok || !bytes.Equal(payload, u.Payload) {
		t.Fatalf("payload = % x (ok=%v)", payload, ok)
	}
}

// TestFLVTagFramingRoundTrip checks the 11-byte tag header and the
// PreviousTagSize field. A one-byte error here desynchronises every tag after
// it, so the whole stream is unreadable.
func TestFLVTagFramingRoundTrip(t *testing.T) {
	body := []byte{0x17, flvPacketCoded, 0, 0, 0, 0, 0, 0, 0x02, 0x65, 0x12}
	tag := EncodeTag(flvTagVideo, 30000, uint32(len(body)), body)

	// The spec fixes the header at type(1) | size(3) | timestamp(3) |
	// timestampExt(1) | streamID(3), which is why the body sits twelve bytes
	// in. Comparing the raw bytes pins the field widths and their endianness
	// together: before this these fields came out in host order, so on a
	// little-endian host an 11-byte body announced itself as 0x000B00 and a
	// 30000ms timestamp as 0x00307500. ffmpeg recovered regardless, which is
	// what hid the defect; ffprobe still derived a two megabyte extradata from
	// the bogus size and refused the stream.
	if want := 11 + len(body) + 4; len(tag) != want {
		t.Fatalf("tag length = %d, want %d", len(tag), want)
	}
	head := []byte{flvTagVideo, 0x00, 0x00, byte(len(body)), 0x00, 0x75, 0x30, 0x00, 0, 0, 0}
	if !bytes.Equal(tag[:11], head) {
		t.Fatalf("tag header = % x\nwant       % x", tag[:11], head)
	}

	// PreviousTagSize is the last four bytes: header + body, big-endian, all
	// four bytes written. Skipping the high byte silently desyncs the stream
	// the moment a second tag is written.
	off := 11 + len(body)
	if got := uint32(tag[off])<<24 | uint32(tag[off+1])<<16 | uint32(tag[off+2])<<8 | uint32(tag[off+3]); got != uint32(len(body))+11 {
		t.Fatalf("previous tag size = %d, want %d", got, len(body)+11)
	}
	if len(tag) != off+4 {
		t.Fatalf("tag length = %d, want %d", len(tag), off+4)
	}

	// A stream of two tags, prefixed with a 13-byte header, must re-split
	// cleanly. The header is 13 bytes, not 12: signature(3) + version(1) +
	// flags(1) + header dataSize(4) + previousTagSize0(4).
	var doc []byte
	doc = append(doc, 'F', 'L', 'V', 0x01, 0x00, 0, 0, 0, 0, 0, 0, 0, 0)
	doc = append(doc, EncodeTag(flvTagVideo, 30000, uint32(len(body)), body)...)
	doc = append(doc, EncodeTag(flvTagAudio, 30000, 4, []byte{0xA1, 0x01, 0x11, 0x90})...)

	bodies, types, err := ParseFLVTags(doc)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(bodies) != 2 || len(types) != 2 {
		t.Fatalf("got %d bodies / %d types, want 2/2", len(bodies), len(types))
	}
	if !bytes.Equal(bodies[0], body) {
		t.Fatalf("video body = % x, want % x", bodies[0], body)
	}
	if types[0] != flvTagVideo || types[1] != flvTagAudio {
		t.Fatalf("types = 0x%02x 0x%02x, want 0x%02x 0x%02x",
			types[0], types[1], flvTagVideo, flvTagAudio)
	}

	// A truncated trailing tag must stop the scan rather than panic.
	trunc := doc[:len(doc)-2]
	if _, _, err := ParseFLVTags(trunc); err != nil {
		t.Fatalf("truncated tail must not error: %v", err)
	}
}

// TestFLVSplitPacketTypes pins the AVCPacketType of every piece of a split
// access unit.
//
// This is the split case that a live stream actually hits: at 1200 kb/s a key
// frame is several tens of kilobytes, so every key frame is split. The packet
// type is the only signal that tells a decoder the pieces belong to one
// picture, and writing flvPacketCoded on all of them makes each piece read as a
// complete frame. The observable symptom is one decodable picture followed by
// one "Invalid NAL unit size" error per tail piece, which a tag-level parse
// never sees because every tag is individually well formed.
func TestFLVSplitPacketTypes(t *testing.T) {
	entry := func(n int) []byte {
		out := make([]byte, 4+n)
		out[0], out[1], out[2], out[3] = byte(n>>24), byte(n>>16), byte(n>>8), byte(n)
		out[4] = 0x65 // an IDR slice, so the split unit is a key frame
		for i := 5; i < len(out); i++ {
			out[i] = 0xab
		}
		return out
	}
	// Each NAL fits a tag on its own and two do not, so three NALs need three
	// tags: the only shape with a middle piece, where start and end alone cannot
	// expose a mis-set intermediate.
	one := flvMaxTagSize - flvVideoHeader - 8
	big := append(append(entry(one), entry(one)...), entry(one)...)
	w := NewFLVWriterAt(time.Time{})
	u := &stream.Unit{Kind: stream.KindVideo, Payload: big, PTS: time.Unix(1, 0), DTS: time.Unix(1, 0)}
	u.Retain()
	defer u.Release()

	frames, err := w.Pack(u)
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	if len(frames) != 3 {
		t.Fatalf("got %d pieces, want 3", len(frames))
	}

	want := []byte{flvPacketStart, flvPacketMid, flvPacketEnd}
	for i, f := range frames {
		if got := f.Data[1]; got != want[i] {
			t.Fatalf("piece %d packet type = 0x%02x, want 0x%02x", i, got, want[i])
		}
	}

	// The pieces are one picture, so they all carry its key flag. A decoder
	// reads the flag only off the first piece, which is why the first one is
	// asserted against the source rather than against itself.
	if !frames[0].Key || !frames[1].Key || !frames[2].Key {
		t.Fatalf("key flags = %v %v %v, want all true", frames[0].Key, frames[1].Key, frames[2].Key)
	}

	// Every piece must still hold whole NAL units, and the concatenation must be
	// the unit that went in. Accepting the split packet types here is also what
	// keeps a future change from re-adding them to the writer without teaching
	// the reader.
	var roundtrip []byte
	for i, f := range frames {
		p, ok := ParseTagBody(f.Data)
		if !ok {
			t.Fatalf("piece %d did not parse: % x", i, f.Data[:flvVideoHeader+4])
		}
		roundtrip = append(roundtrip, p...)
	}
	if !bytes.Equal(roundtrip, big) {
		t.Fatalf("reassembled %d bytes, want %d", len(roundtrip), len(big))
	}
}

// TestFLVParseRejectsNonCodeDPacket checks that a configuration record is not
// read as a picture.
func TestFLVParseRejectsNonCodeDPacket(t *testing.T) {
	if _, ok := ParseTagBody([]byte{0x17, flvPacketSetup, 0, 0, 0, 0, 0, 0, 0, 1, 2, 3, 4, 5}); ok {
		t.Fatal("a decoder configuration record parsed as a picture")
	}
	// A reserved packet type is as far outside the defined range as the field
	// allows, and treating it as media would be wrong for the same reason.
	if _, ok := ParseTagBody([]byte{0x17, 0x0F, 0, 0, 0, 0, 0, 0, 0, 1, 2, 3, 4, 5}); ok {
		t.Fatal("a reserved packet type parsed as a picture")
	}
}

// TestFLVSplitOversizeUnit checks that an access unit larger than one tag is
// split without corrupting the bytes, which is the case a high-bitrate key
// frame falls into.
func TestFLVSplitOversizeUnit(t *testing.T) {
	// entry builds one AVCC length-prefixed NAL: a 32-bit big-endian length
	// followed by a non-IDR slice. The split must fall between these, because a
	// cut inside one leaves the next tag holding a length that describes bytes
	// it does not contain.
	entry := func(n int) []byte {
		out := make([]byte, 4+n)
		out[0], out[1], out[2], out[3] = byte(n>>24), byte(n>>16), byte(n>>8), byte(n)
		for i := 4; i < len(out); i++ {
			out[i] = 0x61
		}
		return out
	}
	// Each NAL fits a tag on its own, so the unit needs exactly two.
	one := flvMaxTagSize - flvVideoHeader - 8
	big := append(entry(one), entry(one)...)
	w := NewFLVWriterAt(time.Time{})
	u := &stream.Unit{Kind: stream.KindVideo, Payload: big, PTS: time.Unix(1, 0), DTS: time.Unix(1, 0)}
	u.Retain()
	defer u.Release()

	frames, err := w.Pack(u)
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	if len(frames) < 2 {
		t.Fatalf("got %d frames, want at least 2", len(frames))
	}
	var roundtrip []byte
	for i, f := range frames {
		p, ok := ParseTagBody(f.Data)
		if !ok {
			t.Fatalf("split frame %d did not parse: % x", i, f.Data[:flvVideoHeader+4])
		}
		roundtrip = append(roundtrip, p...)
	}
	if !bytes.Equal(roundtrip, big) {
		t.Fatalf("split output = %d bytes, want %d", len(roundtrip), len(big))
	}

	// A single NAL over the tag limit cannot be split at all. It is dropped
	// rather than emitted as a truncated unit, which a decoder would discard
	// and which would report as a key frame that renders nothing.
	huge := &stream.Unit{
		Kind: stream.KindVideo, Payload: entry(flvMaxTagSize * 2),
		PTS: time.Unix(1, 0), DTS: time.Unix(1, 0),
	}
	huge.Retain()
	defer huge.Release()
	frames, err = w.Pack(huge)
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	if len(frames) != 0 {
		t.Fatalf("an unsplittable unit produced %d tags, want 0", len(frames))
	}
}
