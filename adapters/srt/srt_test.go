// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package srt

import (
	"bytes"
	"context"
	"testing"
	"time"

	gosrt "github.com/datarhei/gosrt"

	"github.com/yejinlei/quickmedia/adapters/mpegts"
	"github.com/yejinlei/quickmedia/container"
	_ "github.com/yejinlei/quickmedia/container/aac"
	"github.com/yejinlei/quickmedia/container/h264"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

func TestParseStreamID(t *testing.T) {
	cases := []struct {
		in   string
		mode string
		path string
	}{
		{"publish:live/a", "publish", "live/a"},
		{"read:live/a", "read", "live/a"},
		{"#!::r=live/b,m=publish", "publish", "live/b"},
		{"#!::r=/live/c,m=request", "read", "live/c"},
		{"live/d", "read", "live/d"},
	}
	for _, tc := range cases {
		m, p := parseStreamID(tc.in)
		if m != tc.mode || p != tc.path {
			t.Errorf("parseStreamID(%q) = (%q, %q), want (%q, %q)", tc.in, m, p, tc.mode, tc.path)
		}
	}
}

func TestSRTPublishAndPlayRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	mgr := path.NewManager(path.Config{RingSize: 64, Retain: time.Second})
	defer mgr.Close()

	srv, err := StartServer(ctx, mgr, ServerConfig{
		Addr:    "127.0.0.1:0",
		Latency: 40 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()

	// Connect SRT publisher
	pubCfg := gosrt.DefaultConfig()
	pubCfg.StreamId = "publish:live/srt1"
	pubCfg.Latency = 40 * time.Millisecond
	pubConn, err := gosrt.Dial("srt", srv.Addr(), pubCfg)
	if err != nil {
		t.Fatalf("gosrt.Dial publish: %v", err)
	}
	defer pubConn.Close()

	// Push synthetic H.264 frames over SRT in a goroutine
	var frame bytes.Buffer
	frame.Write([]byte{0, 0, 0, 1})
	frame.Write(h264.SyntheticSPS())
	frame.Write([]byte{0, 0, 0, 1})
	frame.Write(h264.SyntheticPPS())
	frame.Write([]byte{0, 0, 0, 1})
	frame.Write([]byte{0x65, 0x88, 0x84, 0x00, 0x10})
	frameBytes := frame.Bytes()

	go func() {
		mux := mpegts.NewMuxer(func(chunk []byte) error {
			_, err := pubConn.Write(chunk)
			return err
		})
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				return
			default:
			}
			u := stream.NewUnit(&stream.Unit{
				Codec:   "h264",
				Kind:    stream.KindVideo,
				Payload: append([]byte(nil), frameBytes...),
				PTS:     container.FromTransportHz(uint32(i*3600), container.Timescale),
				DTS:     container.FromTransportHz(uint32(i*3600), container.Timescale),
				Key:     true,
			})
			_ = mux.WriteUnit(u)
			u.Release()
			_ = mux.Flush()
			time.Sleep(25 * time.Millisecond)
		}
	}()

	// Wait until path is published
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.PathCount() == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if mgr.PathCount() != 1 {
		t.Fatalf("path count = %d, want 1", mgr.PathCount())
	}
	t.Logf("paths = %+v", mgr.Paths())

	// Connect SRT player
	playCfg := gosrt.DefaultConfig()
	playCfg.StreamId = "read:live/srt1"
	playCfg.Latency = 40 * time.Millisecond
	playConn, err := gosrt.Dial("srt", srv.Addr(), playCfg)
	if err != nil {
		t.Fatalf("gosrt.Dial play: %v", err)
	}
	defer playConn.Close()

	_ = playConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 4096)
	n, err := playConn.Read(buf)
	if err != nil {
		t.Fatalf("playConn.Read: %v", err)
	}
	if n < mpegts.TSPacketSize || buf[0] != 0x47 {
		t.Fatalf("expected valid MPEG-TS over SRT, got n=%d first=0x%02x", n, buf[0])
	}
}
