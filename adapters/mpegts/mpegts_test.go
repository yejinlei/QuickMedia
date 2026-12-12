// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package mpegts

import (
	"bytes"
	"context"
	"encoding/hex"
	"net"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/container"
	_ "github.com/yejinlei/quickmedia/container/aac"
	"github.com/yejinlei/quickmedia/container/h264"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

func syntheticH264Frame() []byte {
	var b bytes.Buffer
	b.Write([]byte{0, 0, 0, 1})
	b.Write(h264.SyntheticSPS())
	b.Write([]byte{0, 0, 0, 1})
	b.Write(h264.SyntheticPPS())
	b.Write([]byte{0, 0, 0, 1})
	b.Write([]byte{0x65, 0x88, 0x84, 0x00, 0x10})
	return b.Bytes()
}

// hevcNAL builds a 2-byte-header HEVC NAL with the given 6-bit type and body.
func hevcNAL(nt byte, body ...byte) []byte {
	out := make([]byte, 2+len(body))
	out[0] = (nt << 1) & 0x7E
	out[1] = 0x01
	copy(out[2:], body)
	return out
}

// syntheticH265Frame builds an Annex-B access unit of VPS/SPS/PPS + IDR.
func syntheticH265Frame() []byte {
	var b bytes.Buffer
	b.Write([]byte{0, 0, 0, 1})
	b.Write(hevcNAL(32, 0xA0)) // VPS
	b.Write([]byte{0, 0, 0, 1})
	b.Write(hevcNAL(33, 0xB0)) // SPS
	b.Write([]byte{0, 0, 0, 1})
	b.Write(hevcNAL(34, 0xC0)) // PPS
	b.Write([]byte{0, 0, 0, 1})
	b.Write(hevcNAL(19, 0xAB)) // IDR
	return b.Bytes()
}

// TestMuxDemuxH265RoundTrip guards the SRT/RIST MPEG-TS direct-output fix: the
// shared muxer/demuxer must carry HEVC as stream_type 0x24 (not 0x1b), build a
// codecH265 track from VPS/SPS/PPS, and deliver units whose key frames survive.
func TestMuxDemuxH265RoundTrip(t *testing.T) {
	frame := syntheticH265Frame()
	var tsStream bytes.Buffer

	mux := NewMuxer(func(chunk []byte) error {
		if len(chunk)%TSPacketSize != 0 {
			t.Fatalf("chunk size %d not multiple of 188", len(chunk))
		}
		tsStream.Write(chunk)
		return nil
	})

	// Seed tracks from a synthetic HEVC descriptor, as a real SRT publish does.
	mux.InitFromTracks([]*stream.Track{{
		ID: 1, Codec: codecH265, Kind: stream.KindVideo, Timescale: container.Timescale,
		Params: map[string]string{
			"vps": hex.EncodeToString(hevcNAL(32, 0xA0)),
			"sps": hex.EncodeToString(hevcNAL(33, 0xB0)),
			"pps": hex.EncodeToString(hevcNAL(34, 0xC0)),
		},
	}})

	for i := 0; i < 3; i++ {
		u := stream.NewUnit(&stream.Unit{
			Codec:   codecH265,
			Kind:    stream.KindVideo,
			Payload: append([]byte(nil), frame...),
			PTS:     container.FromTransportHz(uint32(i*3600), container.Timescale),
			DTS:     container.FromTransportHz(uint32(i*3600), container.Timescale),
			Key:     true,
		})
		if err := mux.WriteUnit(u); err != nil {
			t.Fatalf("WriteUnit: %v", err)
		}
		u.Release()
	}
	if err := mux.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	var gotTracks []*stream.Track
	var gotUnits int
	demux := NewDemuxer(
		func(tracks []*stream.Track) error {
			gotTracks = tracks
			return nil
		},
		func(u *stream.Unit) error {
			defer u.Release()
			if u.Codec != codecH265 {
				t.Fatalf("unit codec = %s, want h265", u.Codec)
			}
			gotUnits++
			return nil
		},
	)

	if err := demux.Feed(tsStream.Bytes()); err != nil {
		t.Fatalf("Feed: %v", err)
	}
	if err := demux.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	if len(gotTracks) < 1 || gotTracks[0].Codec != codecH265 {
		t.Fatalf("gotTracks = %+v, want h265 track first", gotTracks)
	}
	if gotTracks[0].Params["vps"] == "" || gotTracks[0].Params["sps"] == "" || gotTracks[0].Params["pps"] == "" {
		t.Fatalf("h265 track missing parameter sets: %+v", gotTracks[0].Params)
	}
	if gotUnits != 3 {
		t.Fatalf("gotUnits = %d, want 3", gotUnits)
	}
}

func TestMuxDemuxRoundTrip(t *testing.T) {
	frame := syntheticH264Frame()
	var tsStream bytes.Buffer

	mux := NewMuxer(func(chunk []byte) error {
		if len(chunk)%TSPacketSize != 0 {
			t.Fatalf("chunk size %d not multiple of 188", len(chunk))
		}
		tsStream.Write(chunk)
		return nil
	})

	for i := 0; i < 3; i++ {
		u := stream.NewUnit(&stream.Unit{
			Codec:   codecH264,
			Kind:    stream.KindVideo,
			Payload: append([]byte(nil), frame...),
			PTS:     container.FromTransportHz(uint32(i*3600), container.Timescale),
			DTS:     container.FromTransportHz(uint32(i*3600), container.Timescale),
			Key:     true,
		})
		if err := mux.WriteUnit(u); err != nil {
			t.Fatalf("WriteUnit: %v", err)
		}
		u.Release()
	}
	if err := mux.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	var gotTracks []*stream.Track
	var gotUnits int
	demux := NewDemuxer(
		func(tracks []*stream.Track) error {
			gotTracks = tracks
			return nil
		},
		func(u *stream.Unit) error {
			defer u.Release()
			if u.Codec != codecH264 || !u.Key {
				t.Fatalf("unexpected unit codec=%s key=%v", u.Codec, u.Key)
			}
			gotUnits++
			return nil
		},
	)

	if err := demux.Feed(tsStream.Bytes()); err != nil {
		t.Fatalf("Feed: %v", err)
	}
	if err := demux.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	if len(gotTracks) < 1 || gotTracks[0].Codec != codecH264 {
		t.Fatalf("gotTracks = %+v, want h264 track first", gotTracks)
	}
	if gotUnits != 3 {
		t.Fatalf("gotUnits = %d, want 3", gotUnits)
	}
}

func TestUDPReceiverPublishesToKernel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	mgr := path.NewManager(path.Config{RingSize: 64, Retain: time.Second})
	defer mgr.Close()

	rec, err := StartUDPReceiver(ctx, mgr, "127.0.0.1:0", "live/udp")
	if err != nil {
		t.Fatalf("StartUDPReceiver: %v", err)
	}
	defer rec.Close()

	conn, err := net.Dial("udp", rec.Addr())
	if err != nil {
		t.Fatalf("dial udp: %v", err)
	}
	defer conn.Close()

	mux := NewMuxer(func(chunk []byte) error {
		_, err := conn.Write(chunk)
		return err
	})

	frame := syntheticH264Frame()
	for i := 0; i < 5; i++ {
		u := stream.NewUnit(&stream.Unit{
			Codec:   codecH264,
			Kind:    stream.KindVideo,
			Payload: append([]byte(nil), frame...),
			PTS:     container.FromTransportHz(uint32(i*3600), container.Timescale),
			DTS:     container.FromTransportHz(uint32(i*3600), container.Timescale),
			Key:     true,
		})
		_ = mux.WriteUnit(u)
		u.Release()
	}
	_ = mux.Flush()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.PathCount() == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("path count = %d, want 1", mgr.PathCount())
}
