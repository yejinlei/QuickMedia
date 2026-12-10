// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package moq

import (
	"net/http"
	"strings"

	"github.com/yejinlei/quickmedia/kernel/path"
)

// NewHTTPHandler serves MoQ GOP-grouped object streams over HTTP/1.1, HTTP/2,
// or HTTP/3 (QUIC) at GET /moq?path=<stream>.
func NewHTTPHandler(mgr *path.Manager) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pathName := strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("path")), "/")
		if pathName == "" {
			http.Error(w, "moq: missing path query param", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "no-store")
		fw := &flushWriter{w: w}
		fw.flusher, _ = w.(http.Flusher)
		_ = StreamSubscriber(r.Context(), mgr, pathName, fw)
	})
}

type flushWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

func (f *flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err == nil && f.flusher != nil {
		f.flusher.Flush()
	}
	return n, err
}
