// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"net/http"
	"strings"
)

// compatMiddleware normalizes non-standard URL paths (collapsing duplicate
// slashes like "//live///cam1") and injects permissive CORS headers + OPTIONS
// preflight handling so any web/third-party player works out of the box.
func compatMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Range")
		w.Header().Set("Access-Control-Expose-Headers", "Content-Length, Content-Range, Location")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if strings.Contains(r.URL.Path, "//") {
			cleaned := r.URL.Path
			for strings.Contains(cleaned, "//") {
				cleaned = strings.ReplaceAll(cleaned, "//", "/")
			}
			r.URL.Path = cleaned
		}
		next.ServeHTTP(w, r)
	})
}
