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
)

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
