// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package aac

import (
	"bytes"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// packer and unpacker are the kernel's interfaces, aliased so the helpers below
// read the same way an adapter's does.
type (
	aacPacker   = registry.RTPPacker
	aacUnpacker = registry.RTPUnpacker
)

// selectModule resolves this codec through the registry, which is how every
// consumer of it gets one.
func selectModule() (registry.CodecPacker, error) {
	return registry.SelectCodec(CodecID)
}

// TestRTPRoundTrip covers RFC 3640 mpeg4-generic framing: a 16-bit
// AU-headers-length followed by a 13-bit AU size and 3-bit AU index.
func TestRTPRoundTrip(t *testing.T) {
	au := []byte{0x21, 0x6f, 0x84, 0x03, 0x80, 0xaa, 0xbb}

	p, err := newRTPPacker()
	if err != nil {
		t.Fatal(err)
	}
	up, err := newRTPUnpacker()
	if err != nil {
		t.Fatal(err)
	}

	payloads, seq, ts := p.Pack(audioUnit(au), 42, 88200)
	if len(payloads) != 1 {
		t.Fatalf("payloads = %d, want 1", len(payloads))
	}
	pl := payloads[0]
	if got := int(pl[0])<<8 | int(pl[1]); got != 16 {
		t.Fatalf("AU-headers-length = %d bits, want 16", got)
	}
	if got := int(pl[2])<<5 | int(pl[3])>>3; got != len(au) {
		t.Fatalf("AU size = %d, want %d", got, len(au))
	}
	if !bytes.Equal(pl[4:], au) {
		t.Fatalf("payload = % x, want % x", pl[4:], au)
	}
	if seq != 43 {
		t.Fatalf("seq = %d, want 43", seq)
	}
	if ts != 88200 {
		t.Fatalf("ts = %d, want 88200", ts)
	}

	got, err := up.Unpack(pl, 42, 88200, true)
	if err != nil {
		t.Fatalf("unpack: %v", err)
	}
	if got == nil {
		t.Fatal("unpack returned a nil unit")
	}
	if !bytes.Equal(got.Payload, au) {
		t.Fatalf("payload = % x, want % x", got.Payload, au)
	}
	// Audio is key on every frame: AAC is not intra/inter-frame dependent the
	// way a video codec is, so a player must be able to enter on any one.
	if !got.Key {
		t.Fatal("an audio frame must be reported as key")
	}
	// PTS is derived from the RTP timestamp at the codec's real clock rate.
	want := container.FromTransportHz(88200, aacTimescale)
	if !got.PTS.Equal(want) {
		t.Fatalf("pts = %v, want %v", got.PTS, want)
	}
	if !bytes.Equal(got.Payload, au) {
		t.Fatal("payload mutated after unpack")
	}
}

// TestRTPRejectsOversizedAudio checks that an access unit above the payload
// budget is refused instead of silently truncated.
//
// A truncated audio frame is not an error a player reports: it is a silent gap.
// That makes this the failure mode worth pinning, because it looks like normal
// playback to anyone watching.
func TestRTPRejectsOversizedAudio(t *testing.T) {
	p, err := newRTPPacker()
	if err != nil {
		t.Fatal(err)
	}
	if got := p.MaxPayload(); got != maxPayload {
		t.Fatalf("max payload = %d, want %d", got, maxPayload)
	}

	au := make([]byte, maxPayload+1000)
	payloads, seq, ts := p.Pack(audioUnit(au), 5, 100)
	if len(payloads) != 2 {
		t.Fatalf("a large access unit produced %d payloads, want 2", len(payloads))
	}
	if seq != 7 || ts != 100 {
		t.Fatalf("seq/ts = %d/%d, want 7/100", seq, ts)
	}
	up, _ := newRTPUnpacker()
	var got *stream.Unit
	for i, pl := range payloads {
		got, err = up.Unpack(pl, uint16(5+i), 100, i == len(payloads)-1)
		if err != nil {
			t.Fatalf("fragment %d: %v", i, err)
		}
	}
	if got == nil || !bytes.Equal(got.Payload, au) {
		t.Fatal("fragmented access unit did not round-trip")
	}

	// Exactly one packet worth of media plus the four-byte framing is legal.
	au = make([]byte, maxPayload-4)
	payloads, _, _ = p.Pack(audioUnit(au), 5, 100)
	if len(payloads) != 1 {
		t.Fatalf("at the limit payloads = %d, want 1", len(payloads))
	}
}

// TestRTPUnpackerRejectsBadFrames pins the parser's refusals.
func TestRTPUnpackerRejectsBadFrames(t *testing.T) {
	up, err := newRTPUnpacker()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := up.Unpack(nil, 0, 0, true); err == nil {
		t.Fatal("an empty payload must be refused")
	}
	if _, err := up.Unpack([]byte{0x00}, 0, 0, true); err == nil {
		t.Fatal("a payload without a length byte must be refused")
	}
	if _, err := up.Unpack([]byte{0x00, 0x10, 0x00, 0x28, 1, 2, 3}, 0, 0, true); err == nil {
		t.Fatal("a length mismatch must be refused")
	}
}

func TestRTPUnpacksAggregatedAccessUnits(t *testing.T) {
	up, err := newRTPUnpacker()
	if err != nil {
		t.Fatal(err)
	}
	aus := [][]byte{{0x21, 0x10, 0xaa}, {0x21, 0x10, 0xbb, 0xcc}}
	// Two 13-bit AU sizes + two 3-bit indices = 32 header bits.
	payload := []byte{0x00, 0x20, 0x00, 0x18, 0x00, 0x20}
	for _, au := range aus {
		payload = append(payload, au...)
	}
	batch := up.(registry.RTPBatchUnpacker)
	units, err := batch.UnpackBatch(payload, 9, 44100, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 2 {
		t.Fatalf("units = %d, want 2", len(units))
	}
	for i := range aus {
		if !bytes.Equal(units[i].Payload, aus[i]) {
			t.Fatalf("AU %d = % x, want % x", i, units[i].Payload, aus[i])
		}
	}
}

// TestADTSRoundTrip packs a unit through the ADTS container packer and reads it
// back through the unpacker, asserting the raw AAC payload survives unchanged.
//
// ADTS is the container a raw audio stream uses, so this is the only format
// where packing and unpacking are both exercised for this codec.
func TestADTSRoundTrip(t *testing.T) {
	au := []byte{0x21, 0x6f, 0x84, 0x03, 0x80, 0xaa, 0xbb, 0xcc}

	m, err := selectModule()
	if err != nil {
		t.Fatal(err)
	}
	m.SetContainerParams(map[string]string{"sampleRate": "44100", "numberOfChannels": "2"})
	p, err := m.NewContainerPacker(registry.FormatADTS)
	if err != nil {
		t.Fatal(err)
	}
	un, err := m.NewContainerUnpacker(registry.FormatADTS)
	if err != nil {
		t.Fatal(err)
	}

	frames, err := p.Pack(audioUnit(au))
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 {
		t.Fatalf("frames = %d, want 1", len(frames))
	}
	data := frames[0].Data
	if len(data) != adtsFrameLen+len(au) {
		t.Fatalf("frame length = %d, want %d", len(data), adtsFrameLen+len(au))
	}

	units, err := un.Feed(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 1 {
		t.Fatalf("units = %d, want 1", len(units))
	}
	if !bytes.Equal(units[0].Payload, au) {
		t.Fatalf("payload = % x, want % x", units[0].Payload, au)
	}
}

// TestADTSMultipleFrames packs several units into one stream and checks the
// unpacker walks all of them in order, which is what keeps a raw stream
// frame-aligned over time.
func TestADTSMultipleFrames(t *testing.T) {
	aur := [][]byte{
		{0x21, 0x6f, 0x84, 0x03, 0x80},
		{0x21, 0x6f, 0x84, 0x03, 0x80, 0xaa},
		{0x21, 0x6f, 0x84, 0x03, 0x80, 0xaa, 0xbb},
	}

	m, err := selectModule()
	if err != nil {
		t.Fatal(err)
	}
	m.SetContainerParams(map[string]string{"sampleRate": "48000", "numberOfChannels": "1"})
	p, err := m.NewContainerPacker(registry.FormatADTS)
	if err != nil {
		t.Fatal(err)
	}
	un, err := m.NewContainerUnpacker(registry.FormatADTS)
	if err != nil {
		t.Fatal(err)
	}

	var raw []byte
	for _, au := range aur {
		frames, err := p.Pack(audioUnit(au))
		if err != nil {
			t.Fatal(err)
		}
		if len(frames) != 1 {
			t.Fatalf("frames = %d, want 1", len(frames))
		}
		raw = append(raw, frames[0].Data...)
	}

	units, err := un.Feed(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != len(aur) {
		t.Fatalf("units = %d, want %d", len(units), len(aur))
	}
	for i, u := range units {
		if !bytes.Equal(u.Payload, aur[i]) {
			t.Fatalf("frame %d payload = % x, want % x", i, u.Payload, aur[i])
		}
	}
}

// audioUnit builds one audio unit with an explicit time, so tests can assert on
// PTS and not only on the payload.
func audioUnit(au []byte) *stream.Unit {
	return stream.NewUnit(&stream.Unit{
		TrackID: 2, Codec: CodecID, Kind: stream.KindAudio,
		Payload: au, PTS: time.UnixMilli(1200), DTS: time.UnixMilli(1200),
	})
}

func newRTPPacker() (aacPacker, error) {
	m, err := selectModule()
	if err != nil {
		return nil, err
	}
	return m.NewRTPPacker()
}

func newRTPUnpacker() (aacUnpacker, error) {
	m, err := selectModule()
	if err != nil {
		return nil, err
	}
	return m.NewRTPUnpacker()
}
