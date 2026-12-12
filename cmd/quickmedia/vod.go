// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yejinlei/quickmedia/container/recorder"
)

// recordingTask tracks one background ffmpeg recording.
type recordingTask struct {
	Path      string    `json:"path"`
	File      string    `json:"file"`
	StartedAt time.Time `json:"started_at"`
	Duration  string    `json:"duration,omitempty"`

	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

// recordingManager keeps the set of active recordings keyed by stream path.
type recordingManager struct {
	dir      string
	rtspAddr string

	mu    sync.Mutex
	tasks map[string]*recordingTask
}

func newRecordingManager(dir, rtspAddr string) *recordingManager {
	return &recordingManager{dir: dir, rtspAddr: rtspAddr, tasks: make(map[string]*recordingTask)}
}

func safeFileName(p string) string {
	p = strings.TrimPrefix(p, "/")
	var b strings.Builder
	for _, r := range p {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "stream"
	}
	return b.String()
}

func (rm *recordingManager) start(pathName string, maxDur time.Duration) (*recordingTask, error) {
	pathName = strings.TrimPrefix(strings.TrimSpace(pathName), "/")
	if pathName == "" {
		return nil, fmt.Errorf("path is required")
	}
	rm.mu.Lock()
	if cur := rm.tasks[pathName]; cur != nil {
		rm.mu.Unlock()
		return nil, fmt.Errorf("recording already active for %s -> %s", pathName, cur.File)
	}
	name := fmt.Sprintf("%s-%s.mp4", safeFileName(pathName), time.Now().UTC().Format("20060102-150405"))
	outPath := filepath.Join(rm.dir, name)
	ctx, cancel := context.WithCancel(context.Background())
	t := &recordingTask{
		Path: pathName, File: name, StartedAt: time.Now().UTC(),
		cancel: cancel, done: make(chan struct{}),
	}
	if maxDur > 0 {
		t.Duration = maxDur.String()
	}
	rm.tasks[pathName] = t
	rm.mu.Unlock()

	srcURL := fmt.Sprintf("rtsp://%s/%s", rm.rtspAddr, pathName)
	go func() {
		defer close(t.done)
		err := recorder.RecordMP4(ctx, srcURL, outPath, maxDur)
		rm.mu.Lock()
		t.err = err
		if rm.tasks[pathName] == t {
			delete(rm.tasks, pathName)
		}
		rm.mu.Unlock()
	}()
	return t, nil
}

func (rm *recordingManager) stop(pathName string) error {
	pathName = strings.TrimPrefix(strings.TrimSpace(pathName), "/")
	rm.mu.Lock()
	t := rm.tasks[pathName]
	rm.mu.Unlock()
	if t == nil {
		return fmt.Errorf("no active recording for %s", pathName)
	}
	t.cancel()
	select {
	case <-t.done:
	case <-time.After(10 * time.Second):
		return fmt.Errorf("recording did not stop in time")
	}
	return t.err
}

func (rm *recordingManager) active() []*recordingTask {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	out := make([]*recordingTask, 0, len(rm.tasks))
	for _, t := range rm.tasks {
		out = append(out, t)
	}
	return out
}

// newVODHandler serves:
//   - GET  /vod/<name>.mp4                  — standard MP4 VOD with Range Seek
//   - GET  /api/v1/recordings               — files + active recording tasks
//   - POST /api/v1/recordings/start?path=X  — start background MP4 recording
//   - POST /api/v1/recordings/stop?path=X   — stop it
//   - GET  /api/v1/snap?path=X              — real-time JPEG snapshot
func newVODHandler(recDir, rtspAddr string) http.Handler {
	mux := http.NewServeMux()
	rm := newRecordingManager(recDir, rtspAddr)

	mux.HandleFunc("/api/v1/recordings", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			list, err := recorder.ListMP4s(recDir)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"count":      len(list),
				"recordings": list,
				"active":     rm.active(),
			})
		case http.MethodPost:
			// Support both /start and /stop sub-paths registered below; a
			// bare POST starts recording for convenience.
			http.Error(w, "use /api/v1/recordings/start or /stop", http.StatusMethodNotAllowed)
		default:
			w.Header().Set("Allow", "GET")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/api/v1/recordings/start", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost && r.Method != http.MethodGet {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		pathName := r.URL.Query().Get("path")
		var maxDur time.Duration
		if raw := r.URL.Query().Get("duration"); raw != "" {
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 {
				http.Error(w, "invalid duration (e.g. 30s, 5m)", http.StatusBadRequest)
				return
			}
			maxDur = d
		}
		t, err := rm.start(pathName, maxDur)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(t)
	})

	mux.HandleFunc("/api/v1/recordings/stop", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost && r.Method != http.MethodGet {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		pathName := r.URL.Query().Get("path")
		if err := rm.stop(pathName); err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "stopped", "path": pathName})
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
