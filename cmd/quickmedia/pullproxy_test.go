// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/kernel/path"
)

func TestPullProxyAPILifecycle(t *testing.T) {
	mgr := path.NewManager(path.Config{RingSize: 64, Retain: time.Second})
	defer mgr.Close()
	pm := NewPullProxyManager(mgr)
	defer pm.Close()

	// Add pull task
	body, _ := json.Marshal(PullSpec{Path: "live/cam9", Source: "udp://127.0.0.1:0"})
	rec := httptest.NewRecorder()
	pm.handlePullsAPI(rec, httptest.NewRequest(http.MethodPost, "/api/v1/pulls", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/pulls status = %d", rec.Code)
	}
	if len(pm.List()) != 1 {
		t.Fatalf("expected 1 pull task, got %d", len(pm.List()))
	}

	// Remove pull task
	rec = httptest.NewRecorder()
	pm.handlePullsAPI(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/pulls?path=live/cam9", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/pulls status = %d", rec.Code)
	}
	if len(pm.List()) != 0 {
		t.Fatalf("expected 0 pull tasks after delete, got %d", len(pm.List()))
	}
}
