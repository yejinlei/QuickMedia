// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package mpegts

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

func TestHTTPTSServesMPEGTSStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	mgr := path.NewManager(path.DefaultConfig())
	mgr.Open()
	defer mgr.Close()

	tracks := []*stream.Track{{ID: 1, Codec: codecH264, Kind: stream.KindVideo, Timescale: 90000}}
	pub := &udpPubAdapter{tracks: tracks, remote: "test"}
	if _, err := mgr.Publish(ctx, pub, registry.SinkRequest{Path: "live/httpts"}); err != nil {
		t.Fatalf("publish: %v", err)
	}

	frame := syntheticH264Frame()
	go func() {
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				return
			default:
			}
			_ = pub.writer.WriteUnit(stream.NewUnit(&stream.Unit{
				TrackID: tracks[0].ID,
				Codec:   codecH264,
				Kind:    stream.KindVideo,
				Payload: append([]byte(nil), frame...),
				PTS:     time.Unix(0, int64(i)*33_333_333).UTC(),
				DTS:     time.Unix(0, int64(i)*33_333_333).UTC(),
				Key:     true,
			}))
			time.Sleep(25 * time.Millisecond)
		}
	}()

	ts := httptest.NewServer(NewHTTPHandler(mgr))
	defer ts.Close()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/ts/live/httpts.ts", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /ts/: %v", err)
	}
	defer resp.Body.Close()

	buf := make([]byte, TSPacketSize)
	if _, err := io.ReadFull(resp.Body, buf); err != nil {
		t.Fatalf("read TS packet: %v", err)
	}
	if buf[0] != 0x47 {
		t.Fatalf("first byte = 0x%02x, want 0x47 (MPEG-TS sync)", buf[0])
	}
}
