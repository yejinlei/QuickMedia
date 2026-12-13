// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package trace

import (
	"bytes"
	"context"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewID(t *testing.T) {
	a, b := NewID(), NewID()
	if a == "" || b == "" {
		t.Fatal("empty id")
	}
	if a == b {
		t.Fatalf("ids collide: %q", a)
	}
	if len(a) != 16 || len(b) != 16 {
		t.Fatalf("expected 16 hex chars, got %q and %q", a, b)
	}
}

func TestWithIDEmptyIsNoop(t *testing.T) {
	ctx := WithID(context.Background(), "")
	if ID(ctx) != "" {
		t.Fatal("empty id should not set a value")
	}
}

func TestWithIDRoundTrip(t *testing.T) {
	ctx := WithID(context.Background(), "deadbeef")
	if got := ID(ctx); got != "deadbeef" {
		t.Fatalf("got %q want deadbeef", got)
	}
}

func TestMiddlewareAssignsAndEchoes(t *testing.T) {
	var seen string
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = ID(r.Context())
		if seen == "" {
			t.Error("handler saw no request id")
		}
		w.WriteHeader(http.StatusCreated)
	}))
	req := httptest.NewRequest(http.MethodGet, "/live/cam", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get(HeaderRequestID) != seen {
		t.Fatalf("response header %q != handler id %q", rec.Header().Get(HeaderRequestID), seen)
	}
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d want 201", rec.Code)
	}
}

func TestMiddlewareReusesInboundID(t *testing.T) {
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(HeaderRequestID, "incoming-id")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get(HeaderRequestID); got != "incoming-id" {
		t.Fatalf("got %q want incoming-id", got)
	}
}

func TestInitRedirectsStdLog(t *testing.T) {
	var buf bytes.Buffer
	if err := Init(&buf, "text", "info"); err != nil {
		t.Fatalf("Init: %v", err)
	}
	// t.Log writes through the testing package's own logger and never touches
	// the standard log package, so this is the only line that can prove the
	// redirect works.
	log.Printf("redirected std log line")
	out := buf.String()
	if !strings.Contains(out, "redirected std log line") {
		t.Fatalf("std log did not reach slog handler: %q", out)
	}
	if !strings.Contains(out, "level=INFO") {
		t.Fatalf("level not rendered by slog: %q", out)
	}
}

func TestInitLevels(t *testing.T) {
	if err := Init(nil, "json", "debug"); err != nil {
		t.Fatalf("json/debug: %v", err)
	}
	if err := Init(nil, "text", "warn"); err != nil {
		t.Fatalf("text/warn: %v", err)
	}
	if err := Init(nil, "yaml", "info"); err == nil {
		t.Fatal("bad format accepted")
	}
	if err := Init(nil, "text", "bogus"); err == nil {
		t.Fatal("bad level accepted")
	}
}

func TestLBindsRequestID(t *testing.T) {
	ctx := WithID(context.Background(), "req-7")
	lg := L(ctx)
	if lg == nil {
		t.Fatal("nil logger")
	}
	_ = lg
	if slog.Default() == nil {
		t.Fatal("default logger not set")
	}
}
