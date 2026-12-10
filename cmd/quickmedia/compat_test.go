// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCompatMiddlewareCORSAndPathNormalization(t *testing.T) {
	var seenPath string
	h := compatMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))

	// OPTIONS preflight
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/whep", nil))
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("preflight failed: code=%d cors=%q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}

	// Duplicate slashes normalization
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "//live///cam1.flv", nil))
	if rec.Code != http.StatusOK || seenPath != "/live/cam1.flv" {
		t.Fatalf("path normalization failed: code=%d path=%q", rec.Code, seenPath)
	}
}
