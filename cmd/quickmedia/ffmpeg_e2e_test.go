// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestFFmpegRTSPToHTTPFLVAndControlAPI drives a real ffmpeg publisher into
// QuickMedia over RTSP and verifies:
//   - HTTP-FLV delivers a valid FLV stream header + media bytes
//   - Control API /api/v1/paths reports the active stream
//   - Prometheus /metrics exports path counters
func TestFFmpegRTSPToHTTPFLVAndControlAPI(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not found in PATH")
	}

	cfg := &Config{
		RTSPAddr:     "127.0.0.1:0",
		RTMPAddr:     "127.0.0.1:0",
		HTTPAddr:     "127.0.0.1:0",
		SRTAddr:      "127.0.0.1:0",
		SRTLatency:   40 * time.Millisecond,
		HLSPrefix:    "/live/",
		SegmentDur:   time.Second,
		SegmentCount: 4,
		RingSize:     256,
		Retain:       time.Second,
		Heartbeat:    10 * time.Second,
		WHEPPath:     "/whep",
		WHIPPath:     "/whip",
	}
	res, err := run(cfg)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	defer func() {
		for _, fn := range res.Closers {
			fn()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Push real H.264 + AAC testsrc via ffmpeg over RTSP TCP.
	rtspURL := fmt.Sprintf("rtsp://%s/fftest", res.RTSP)
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-re",
		"-f", "lavfi", "-i", "testsrc=size=320x240:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100",
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-g", "25",
		"-c:a", "aac", "-ar", "44100", "-ac", "2",
		"-f", "rtsp", "-rtsp_transport", "tcp", rtspURL,
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start ffmpeg: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	// Wait until Control API reports the stream is active.
	pathsURL := fmt.Sprintf("http://%s/api/v1/paths", res.HTTP)
	deadline := time.Now().Add(8 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		resp, err := http.Get(pathsURL)
		if err == nil {
			var body struct {
				Count int `json:"count"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			if body.Count >= 1 {
				ready = true
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("ffmpeg stream did not appear on %s", pathsURL)
	}

	// Verify HTTP-FLV delivers FLV header + media payload.
	flvURL := fmt.Sprintf("http://%s/fftest.flv", res.HTTP)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, flvURL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("http-flv get: %v", err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 512)
	n, err := io.ReadAtLeast(resp.Body, buf, 13)
	if err != nil {
		t.Fatalf("http-flv read: %v", err)
	}
	if string(buf[:3]) != "FLV" {
		t.Fatalf("http-flv magic = %q, want FLV (read %d bytes)", buf[:3], n)
	}

	// Verify Prometheus /metrics exports the active path.
	mResp, err := http.Get(fmt.Sprintf("http://%s/metrics", res.HTTP))
	if err != nil {
		t.Fatalf("metrics get: %v", err)
	}
	defer mResp.Body.Close()
	mBytes, _ := io.ReadAll(mResp.Body)
	if !strings.Contains(string(mBytes), `quickmedia_path_units_read_total{path="fftest"}`) {
		t.Fatalf("metrics missing fftest path:\n%s", string(mBytes))
	}
}

// TestFFmpegClusterNodeAToNodeB starts two full QuickMedia instances (Node A
// and Node B), pushes a real ffmpeg RTSP stream to Node A, and pulls HTTP-FLV
// directly from Node B via automatic cross-node cascade pull.
func TestFFmpegClusterNodeAToNodeB(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not found in PATH")
	}

	// Start Node A (origin)
	resA, err := run(&Config{
		NodeID:       "node-a",
		RTSPAddr:     "127.0.0.1:0",
		RTMPAddr:     "127.0.0.1:0",
		HTTPAddr:     "127.0.0.1:0",
		HLSPrefix:    "/live/",
		SegmentDur:   time.Second,
		SegmentCount: 4,
		RingSize:     256,
		Retain:       time.Second,
		Heartbeat:    10 * time.Second,
		WHEPPath:     "/whep",
		WHIPPath:     "/whip",
	})
	if err != nil {
		t.Fatalf("run node A: %v", err)
	}
	defer func() {
		for _, fn := range resA.Closers {
			fn()
		}
	}()

	// Start Node B (edge) peered with Node A's bound HTTP address
	resB, err := run(&Config{
		NodeID:       "node-b",
		ClusterPeers: resA.HTTP,
		RTSPAddr:     "127.0.0.1:0",
		RTMPAddr:     "127.0.0.1:0",
		HTTPAddr:     "127.0.0.1:0",
		HLSPrefix:    "/live/",
		SegmentDur:   time.Second,
		SegmentCount: 4,
		RingSize:     256,
		Retain:       time.Second,
		Heartbeat:    10 * time.Second,
		WHEPPath:     "/whep",
		WHIPPath:     "/whip",
	})
	if err != nil {
		t.Fatalf("run node B: %v", err)
	}
	defer func() {
		for _, fn := range resB.Closers {
			fn()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Push real ffmpeg stream to Node A
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-re",
		"-f", "lavfi", "-i", "testsrc=size=320x240:rate=25",
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-g", "25",
		"-an",
		"-f", "rtsp", "-rtsp_transport", "tcp", fmt.Sprintf("rtsp://%s/clusterlive", resA.RTSP),
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start ffmpeg: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	// Wait until Node A has the stream published
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(fmt.Sprintf("http://%s/api/v1/paths", resA.HTTP))
		if err == nil {
			var body struct {
				Count int `json:"count"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			if body.Count >= 1 {
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
	}

	// Pull HTTP-FLV directly from Node B (triggers automatic cascade pull from Node A)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://%s/clusterlive.flv", resB.HTTP), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("node B http-flv get: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("node B http-flv status = %d, want 200", resp.StatusCode)
	}
	buf := make([]byte, 512)
	n, err := io.ReadAtLeast(resp.Body, buf, 13)
	if err != nil {
		t.Fatalf("node B http-flv read: %v", err)
	}
	if string(buf[:3]) != "FLV" {
		t.Fatalf("node B http-flv magic = %q, want FLV (read %d bytes)", buf[:3], n)
	}
}
