// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/yejinlei/quickmedia/container/recorder"
)

// newVODHandler serves:
//   - GET /vod/<name>.mp4     — standard MP4 VOD playback with HTTP Range Seek
//   - GET /api/v1/recordings  — JSON listing of recorded MP4 files
//   - GET /api/v1/snap?path=X — real-time JPEG snapshot of an active stream
func newVODHandler(recDir, rtspAddr string) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/api/v1/recordings", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		list, err := recorder.ListMP4s(recDir)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"count":      len(list),
			"recordings": list,
		})
	})

	mux.HandleFunc("/vod/", func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(strings.TrimPrefix(r.URL.Path, "/vod/"))
		if !strings.HasSuffix(strings.ToLower(name), ".mp4") {
			http.Error(w, "vod: only .mp4 files supported", http.StatusBadRequest)
			return
		}
		fp := filepath.Join(recDir, name)
		f, err := os.Open(fp)
		if err != nil {
			http.Error(w, "vod: file not found", http.StatusNotFound)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, name, st.ModTime(), f)
	})

	mux.HandleFunc("/api/v1/snap", func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("path")), "/")
		if p == "" {
			http.Error(w, "snap: missing path", http.StatusBadRequest)
			return
		}
		srcURL := fmt.Sprintf("rtsp://%s/%s", rtspAddr, p)
		jpg, err := recorder.CaptureSnapshot(r.Context(), srcURL)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(jpg)
	})

	return mux
}
