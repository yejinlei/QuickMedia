// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/kernel/path"
)

func TestSecurityPolicyIPAndTokens(t *testing.T) {
	sm := NewSecurityManager(SecurityPolicy{
		PublishTokens: []string{"pub-secret"},
		PlayTokens:    []string{"play-secret"},
		AllowIPs:      []string{"127.0.0.1", "192.168.10.0/24"},
		DenyIPs:       []string{"192.168.10.99"},
	})

	// IP checks
	if !sm.CheckIP("127.0.0.1:12345") {
		t.Fatal("expected 127.0.0.1 allowed")
	}
	if !sm.CheckIP("192.168.10.42:9000") {
		t.Fatal("expected 192.168.10.42 allowed by CIDR")
	}
	if sm.CheckIP("192.168.10.99:9000") {
		t.Fatal("expected 192.168.10.99 denied by DenyIPs precedence")
	}
	if sm.CheckIP("10.0.0.5:8080") {
		t.Fatal("expected 10.0.0.5 denied (not in AllowIPs)")
	}

	// Publish & Play token checks
	if !sm.CheckPublish("127.0.0.1:1234", "pub-secret") {
		t.Fatal("expected valid publish token allowed")
	}
	if sm.CheckPublish("127.0.0.1:1234", "wrong") {
		t.Fatal("expected wrong publish token denied")
	}
	if !sm.CheckPlay("127.0.0.1:1234", "play-secret") {
		t.Fatal("expected valid play token allowed")
	}
	if sm.CheckPlay("127.0.0.1:1234", "") {
		t.Fatal("expected empty play token denied")
	}

	st := sm.Stats()
	if st.IPDenied != 2 || st.PublishDenied != 1 || st.PlayDenied != 1 {
		t.Fatalf("unexpected stats: %+v", st)
	}
}

func TestSecurityAdminTokenSeparateFromMedia(t *testing.T) {
	sm := NewSecurityManager(SecurityPolicy{
		PublishTokens: []string{"pub-secret"},
		PlayTokens:    []string{"play-secret"},
		AdminTokens:   []string{"admin-secret"},
		AllowIPs:      []string{"127.0.0.1"},
	})

	// A media token must never satisfy the admin check.
	if sm.CheckAdmin("127.0.0.1:1", "pub-secret") {
		t.Fatal("publish token must not be a valid admin token")
	}
	if sm.CheckAdmin("127.0.0.1:1", "play-secret") {
		t.Fatal("play token must not be a valid admin token")
	}
	if sm.CheckAdmin("127.0.0.1:1", "") {
		t.Fatal("empty token must not be a valid admin token")
	}
	if !sm.CheckAdmin("127.0.0.1:1", "admin-secret") {
		t.Fatal("valid admin token was denied")
	}
	if sm.CheckAdmin("10.0.0.1:1", "admin-secret") {
		t.Fatal("admin token on a non-allowed IP must be denied")
	}
	if st := sm.Stats(); st.AdminDenied != 3 {
		t.Fatalf("admin denied stats = %d, want 3", st.AdminDenied)
	}

	// The middleware rejects missing/bad admin tokens and accepts the right one.
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mw := sm.AdminMiddleware(inner)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/paths", nil)
	req.RemoteAddr = "127.0.0.1:1"
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing admin token status = %d, want 403", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/paths?token=admin-secret", nil)
	req.RemoteAddr = "127.0.0.1:1"
	rec = httptest.NewRecorder()
	mw.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid admin token status = %d, want 200", rec.Code)
	}
}

func TestSecurityUpdateRejectsInvalidCIDRAndPreservesPolicy(t *testing.T) {
	sm := NewSecurityManager(SecurityPolicy{DenyIPs: []string{"10.0.0.0/8"}})
	err := sm.Update(SecurityPolicy{AllowIPs: []string{"10.0.0.0/33"}})
	if err == nil {
		t.Fatal("invalid CIDR was accepted")
	}
	if got := sm.Policy().DenyIPs; len(got) != 1 || got[0] != "10.0.0.0/8" {
		t.Fatalf("previous policy was replaced: %+v", sm.Policy())
	}
}

func TestSecurityPersistFailureDoesNotActivatePolicy(t *testing.T) {
	dir := t.TempDir()
	// A directory at the target path makes os.Rename fail on every platform.
	target := filepath.Join(dir, "policy.json")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	sm := NewSecurityManager(SecurityPolicy{})
	if err := sm.SetPersistFile(target); err == nil {
		t.Fatal("loading a directory as the policy file must fail")
	}
}

func TestSecurityAPIRejectsInvalidPolicy(t *testing.T) {
	mgr := path.NewManager(path.Config{RingSize: 16, Retain: time.Second})
	defer mgr.Close()
	sec := NewSecurityManager(SecurityPolicy{})
	ctrl := newControlHandler(mgr, sec, time.Now())
	body := []byte(`{"deny_ips":["not-an-ip"]}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/security", bytes.NewReader(body))
	ctrl.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestSecurityAPIHotReloadAndEmbeddedUI(t *testing.T) {
	mgr := path.NewManager(path.Config{RingSize: 64, Retain: time.Second})
	defer mgr.Close()
	sec := NewSecurityManager(SecurityPolicy{})

	ctrl := newControlHandler(mgr, sec, time.Now())

	// PUT /api/v1/security hot-reloads policy
	body, _ := json.Marshal(SecurityPolicy{
		PublishTokens: []string{"cam-01"},
		PlayTokens:    []string{"viewer-01"},
		AllowIPs:      []string{"127.0.0.1"},
	})
	rec := httptest.NewRecorder()
	ctrl.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/security", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/security status = %d, want 200", rec.Code)
	}

	// Middleware enforces the hot-reloaded policy immediately
	protected := sec.Middleware(nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/live/test.flv", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing token status = %d, want 403", rec.Code)
	}

	reqOK := httptest.NewRequest(http.MethodGet, "/live/test.flv?token=viewer-01", nil)
	reqOK.RemoteAddr = "127.0.0.1:5000"
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, reqOK)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid token status = %d, want 200", rec.Code)
	}

	// Embedded Web UI at /ui/ and multi-protocol player demo at /demo/
	uiRec := httptest.NewRecorder()
	newUIHandler().ServeHTTP(uiRec, httptest.NewRequest(http.MethodGet, "/ui/", nil))
	if uiRec.Code != http.StatusOK || !strings.Contains(uiRec.Body.String(), "QuickMedia") {
		t.Fatalf("unexpected /ui/ response: code=%d", uiRec.Code)
	}
	demoRec := httptest.NewRecorder()
	newDemoHandler().ServeHTTP(demoRec, httptest.NewRequest(http.MethodGet, "/demo/", nil))
	if demoRec.Code != http.StatusOK || !strings.Contains(demoRec.Body.String(), "WHEP") {
		t.Fatalf("unexpected /demo/ response: code=%d", demoRec.Code)
	}
}
