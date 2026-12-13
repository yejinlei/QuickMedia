// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/container/recorder"
)

// TestQuotaProviderEmitsExpectedLines verifies the metrics provider writes one
// line per registered directory with the metric names Prometheus expects.
func TestQuotaProviderEmitsExpectedLines(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.mp4"), []byte("12345"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	q := recorder.NewDiskQuota(time.Minute)
	q.Add(dir, 0, 2)
	q.Prune()

	var buf strings.Builder
	quotaProvider(q)(&buf)
	body := buf.String()
	for _, want := range []string{
		"# TYPE quickmedia_quota_files gauge",
		"# TYPE quickmedia_quota_bytes gauge",
		"# TYPE quickmedia_quota_watermark gauge",
		"# TYPE quickmedia_quota_removed_total counter",
		"quickmedia_quota_files{dir=",
		"quickmedia_quota_bytes{dir=",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics missing %q:\n%s", want, body)
		}
	}
}

// TestStartDiskQuotaDisabledWithoutCaps verifies the default deployment is
// untouched: with no caps configured nothing is started and nothing is
// registered, so the server gains no goroutine and no metrics lines.
func TestStartDiskQuotaDisabledWithoutCaps(t *testing.T) {
	if q := startDiskQuota(tCtx(), t.TempDir(), 0, 0, t.TempDir(), 0, time.Minute); q != nil {
		t.Fatalf("quota should be nil when no cap is configured")
	}
}

// TestStartDiskQuotaRegistersConfiguredDirs verifies the recording directory is
// registered when bounded, and that the HLS directory is only registered when
// it is actually set on disk (an empty dir means RAM segments, which have no
// disk to bound).
func TestStartDiskQuotaRegistersConfiguredDirs(t *testing.T) {
	recDir := t.TempDir()
	hlsDir := t.TempDir()
	q := startDiskQuota(tCtx(), recDir, 1000, 5, hlsDir, 2000, time.Minute)
	if q == nil {
		t.Fatal("quota should be non-nil when caps are configured")
	}
	stats := q.Stats()
	if len(stats) != 2 {
		t.Fatalf("dirs registered = %d, want 2: %+v", len(stats), stats)
	}
	byDir := map[string]recorder.QuotaStats{}
	for _, s := range stats {
		byDir[s.Dir] = s
	}
	if _, ok := byDir[recDir]; !ok {
		t.Fatalf("recordings dir missing: %+v", stats)
	}
	if _, ok := byDir[hlsDir]; !ok {
		t.Fatalf("hls dir missing: %+v", stats)
	}

	// An empty HLS dir must not be registered: there is nothing on disk.
	q2 := startDiskQuota(tCtx(), recDir, 1000, 5, "", 2000, time.Minute)
	if q2 == nil {
		t.Fatal("quota should be non-nil when caps are configured")
	}
	if n := len(q2.Stats()); n != 1 {
		t.Fatalf("dirs registered = %d, want 1: %+v", n, q2.Stats())
	}
}

// TestHandleQuotaAPI verifies the management endpoint returns telemetry on GET,
// forces a prune on POST, and rejects other methods.
func TestHandleQuotaAPI(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "old.mp4"), []byte("12345"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	q := recorder.NewDiskQuota(time.Minute)
	q.Add(dir, 0, 1)
	// The file was written moments ago, so it sits inside the default grace
	// window and is protected: the API contract is what this test exercises,
	// not the pruning itself, which recorder/quota_test.go covers in-package.
	q.Prune() // baseline scan so the API has telemetry to report

	// GET returns the current state as JSON.
	rec := httptest.NewRecorder()
	handleQuotaAPI(rec, httptest.NewRequest(http.MethodGet, "/api/v1/quota", nil), q)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("GET content type = %q, want application/json", ct)
	}
	var got []recorder.QuotaStats
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("GET json: %v", err)
	}
	if len(got) != 1 || got[0].Dir != dir {
		t.Fatalf("GET stats = %+v, want one entry for %s", got, dir)
	}

	// POST prunes immediately and reports the result.
	rec = httptest.NewRecorder()
	handleQuotaAPI(rec, httptest.NewRequest(http.MethodPost, "/api/v1/quota", nil), q)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST status = %d, want 200", rec.Code)
	}

	// Anything else is rejected with 405 and an Allow header.
	rec = httptest.NewRecorder()
	handleQuotaAPI(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/quota", nil), q)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE status = %d, want 405", rec.Code)
	}
	if allow := rec.Header().Get("Allow"); allow != "GET, POST" {
		t.Fatalf("Allow = %q, want \"GET, POST\"", allow)
	}
}

// tCtx is a context that stays alive for the duration of a test, standing in
// for the server's own lifetime context that startDiskQuota is wired to in
// run().
func tCtx() context.Context {
	return context.Background()
}
