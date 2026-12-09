// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/kernel/path"
)

func TestControlAPIAndPrometheusMetrics(t *testing.T) {
	mgr := path.NewManager(path.Config{RingSize: 64, Retain: time.Second})
	defer mgr.Close()

	h := newControlHandler(mgr, NewSecurityManager(SecurityPolicy{}), time.Now().Add(-5*time.Second))

	// /api/v1/health
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d, want 200", rec.Code)
	}
	var health map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatalf("health json: %v", err)
	}
	if health["status"] != "ok" {
		t.Fatalf("health status field = %v, want ok", health["status"])
	}

	// /api/v1/paths
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/paths", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("paths status = %d, want 200", rec.Code)
	}

	// /metrics
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "quickmedia_paths_total 0") || !strings.Contains(body, "quickmedia_goroutines ") {
		t.Fatalf("unexpected metrics body:\n%s", body)
	}
}
