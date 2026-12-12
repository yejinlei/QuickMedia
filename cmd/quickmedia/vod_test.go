// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecordingStartValidationAndDuplicate(t *testing.T) {
	dir := t.TempDir()
	rm := newRecordingManager(dir, "127.0.0.1:18554")

	if _, err := rm.start("", 0); err == nil {
		t.Fatal("empty path should be rejected")
	}
	// Starting a nonexistent stream still creates the task immediately; the
	// ffmpeg process fails asynchronously. Use a long duration and cancel it
	// through stop() to avoid leaking the child process.
	task, err := rm.start("live/cam 01", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if task.File != "live_cam_01-"+task.StartedAt.Format("20060102-150405")+".mp4" {
		t.Fatalf("unsafe file name: %q", task.File)
	}
	if _, err := rm.start("live/cam 01", time.Minute); err == nil {
		t.Fatal("duplicate recording should be rejected")
	}
	if len(rm.active()) != 1 {
		t.Fatalf("active=%d want 1", len(rm.active()))
	}
	// ffmpeg exits quickly on a missing RTSP source; stop must be idempotent
	// enough to return once the task is gone.
	_ = rm.stop("live/cam 01")
}

func TestRecordingStartHTTPAndBadDuration(t *testing.T) {
	h := newVODHandler(t.TempDir(), "127.0.0.1:18554")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost,
		"/api/v1/recordings/start?path=cam&duration=nope", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad duration status=%d want 400", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost,
		"/api/v1/recordings/stop?path=never", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("stop missing task status=%d want 404", rec.Code)
	}
}

func TestVODListAndRangeSeek(t *testing.T) {
	dir := t.TempDir()
	sample := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	if err := os.WriteFile(filepath.Join(dir, "demo.mp4"), sample, 0o644); err != nil {
		t.Fatal(err)
	}

	h := newVODHandler(dir, "127.0.0.1:8554")

	// List recordings
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/recordings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("recordings status = %d", rec.Code)
	}
	var body struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Count != 1 {
		t.Fatalf("unexpected recordings response: count=%d err=%v", body.Count, err)
	}

	// Range Seek request (bytes=10-19) -> 206 Partial Content
	req := httptest.NewRequest(http.MethodGet, "/vod/demo.mp4", nil)
	req.Header.Set("Range", "bytes=10-19")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "abcdefghij" {
		t.Fatalf("range seek: code=%d body=%q, want 206 / abcdefghij", rec.Code, rec.Body.String())
	}
}
