// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package mpegts

import (
	"bytes"
	"context"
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
