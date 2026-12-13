// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	// The pull registry is populated by the adapter packages' init functions.
	// These blank imports register the pullers these tests exercise; in the
	// binary main.go does the same with the full adapter set.
	_ "github.com/yejinlei/quickmedia/adapters/gb28181"
	_ "github.com/yejinlei/quickmedia/adapters/moq"
	_ "github.com/yejinlei/quickmedia/adapters/mpegts"
	_ "github.com/yejinlei/quickmedia/adapters/rist"
	_ "github.com/yejinlei/quickmedia/adapters/rtmp"
	_ "github.com/yejinlei/quickmedia/adapters/rtsp"
	_ "github.com/yejinlei/quickmedia/adapters/srt"
	_ "github.com/yejinlei/quickmedia/adapters/webtc"

	"github.com/yejinlei/quickmedia/kernel/path"
)

func TestValidatePullSpec(t *testing.T) {
	valid := []PullSpec{
		{Path: "live/a", Source: "srt://127.0.0.1:9000?streamid=read:live/a&latency=250"},
		{Path: "live/a", Source: "udp://:5000"},
		{Path: "live/a", Source: "rtsp://user:pass@127.0.0.1:8554/live/stream"},
		{Path: "live/a", Source: "rtmp://127.0.0.1/live/stream"},
		{Path: "live/a", Source: "rist://127.0.0.1:10000"},
		{Path: "live/a", Source: "webrtc://127.0.0.1/whep?path=live/cam1"},
		{Path: "live/a", Source: "moq://127.0.0.1/moq?path=live/cam1"},
		{Path: "live/a", Source: "gb28181://127.0.0.1:5060?path=live/cam1"},
	}
	for _, spec := range valid {
		if err := validatePullSpec(spec); err != nil {
			t.Errorf("valid spec %+v rejected: %v", spec, err)
		}
	}
	invalid := []PullSpec{
		{Source: "srt://127.0.0.1:9000"},
		{Path: "live/a"},
		// An unregistered scheme is rejected by the registry lookup.
		{Path: "live/a", Source: "ftp://example.test/pub"},
	}
	for _, spec := range invalid {
		if err := validatePullSpec(spec); err == nil {
			t.Errorf("invalid spec %+v accepted", spec)
		}
	}
}

func TestPullListRedactsSRTPCredentials(t *testing.T) {
	pm := &PullProxyManager{pulls: map[string]*activePull{
		"live/a": {spec: PullSpec{
			Path: "live/a",
			Source: "srt://user:secret-call@example.test:9000?" +
				"streamid=read:live/a&passphrase=do-not-expose",
		}},
	}}
	list := pm.List()
	if len(list) != 1 {
		t.Fatalf("len(List) = %d, want 1", len(list))
	}
	for _, leaked := range []string{"secret-call", "do-not-expose", "passphrase="} {
		if strings.Contains(list[0].Source, leaked) {
			t.Fatalf("List leaked %q: %s", leaked, list[0].Source)
		}
	}
	if !strings.Contains(list[0].Source, "streamid=read%3Alive%2Fa") {
		t.Fatalf("List discarded streamid: %s", list[0].Source)
	}
}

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
