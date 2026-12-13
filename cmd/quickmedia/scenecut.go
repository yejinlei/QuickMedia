// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yejinlei/quickmedia/container/recorder"
	"github.com/yejinlei/quickmedia/kernel/path"
)

// SceneCutManager owns the lifecycle of zero or more SceneCutter instances, one
// per configured path. It is the Agent operations surface: an operator (or an
// AI media operator) can start scene segmentation on a live path, read its
// live telemetry, and stop it, all through the management API without touching
// any adapter.
//
// Each path gets its own subdirectory under the root so segment filenames, which
// are sequential per cutter, cannot collide across paths.
//
// It is deliberately a management-plane object: it knows nothing about ffmpeg
// or the broadcast path beyond what the recorder package exposes, and it holds
// no protocol type. A cutter attaches to a path by subscribing like any other
// consumer, so it participates in the kernel fan-out without ever being able to
// slow a live stream.
type SceneCutManager struct {
	mgr *path.Manager
	dir string
	ctx context.Context

	mu      sync.Mutex
	cutters map[string]*sceneCutSession
}

// sceneCutSession is one running cutter plus its cancel handle.
type sceneCutSession struct {
	cutter *recorder.SceneCutter
	cancel context.CancelFunc
}

// NewSceneCutManager builds a manager that writes segments under dir.
func NewSceneCutManager(mgr *path.Manager, dir string) *SceneCutManager {
	return &SceneCutManager{mgr: mgr, dir: dir, ctx: context.Background(), cutters: make(map[string]*sceneCutSession)}
}

// Start begins scene segmentation on a named path. It is idempotent: starting
// an already-running path is a no-op that reports the existing session.
//
// Segmentation runs until Stop, the manager's Close, or the stream ends. The
// session's context is derived from the manager's own, not from the caller's,
// because an HTTP request context dies when the response is written and the
// cutter must outlive the request that started it.
func (m *SceneCutManager) Start(name string, threshold, maxSegment time.Duration) error {
	m.mu.Lock()
	if _, ok := m.cutters[name]; ok {
		m.mu.Unlock()
		return nil
	}
	// Claim the slot before subscribing so a second concurrent start cannot
	// double-subscribe. The subscription is created outside the lock so a slow
	// wait for a publisher does not block the whole management plane.
	cutter := recorder.NewSceneCutter(filepath.Join(m.dir, sanitizePath(name)), threshold, maxSegment)
	cutCtx, cancel := context.WithCancel(m.ctx)
	sess := &sceneCutSession{cutter: cutter, cancel: cancel}
	m.cutters[name] = sess
	m.mu.Unlock()

	// Subscribe blocks for a publisher; run it in the session's own goroutine
	// so the HTTP handler never blocks on a path that has not started yet.
	sub, err := m.mgr.Subscribe(cutCtx, name, 15*time.Second)
	if err != nil {
		cancel() // release the claimed context on failure
		m.mu.Lock()
		if m.cutters[name] == sess {
			delete(m.cutters, name)
		}
		m.mu.Unlock()
		return err
	}
	go cutter.Run(cutCtx, sub)
	return nil
}

// Stop halts segmentation on a named path and closes its subscription.
func (m *SceneCutManager) Stop(name string) bool {
	m.mu.Lock()
	s, ok := m.cutters[name]
	if ok {
		delete(m.cutters, name)
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	s.cancel()
	return true
}

// Stats returns live telemetry for every running cutter.
func (m *SceneCutManager) Stats() []SceneCutInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]SceneCutInfo, 0, len(m.cutters))
	for name, s := range m.cutters {
		st := s.cutter.Stats()
		out = append(out, SceneCutInfo{Path: name, Stats: st})
	}
	return out
}

// Running reports whether scene segmentation is active on a path.
func (m *SceneCutManager) Running(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.cutters[name]
	return ok
}

// Close stops every cutter.
func (m *SceneCutManager) Close() {
	m.mu.Lock()
	sessions := make([]*sceneCutSession, 0, len(m.cutters))
	for _, s := range m.cutters {
		sessions = append(sessions, s)
	}
	m.cutters = make(map[string]*sceneCutSession)
	m.mu.Unlock()
	for _, s := range sessions {
		s.cancel()
	}
}

// SceneCutInfo is one path's scene-cut telemetry for the management API.
type SceneCutInfo struct {
	Path  string                    `json:"path"`
	Stats recorder.SceneCutterStats `json:"stats"`
}

// handleSceneCutAPI serves GET /api/v1/scenecut (list + query) and
// POST /api/v1/scenecut/{path} (start/stop). It is the Agent operations entry
// point: the same surface an automated operator would call.
func (m *SceneCutManager) handleSceneCutAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"running": m.Stats(),
		})
		return
	}

	// POST /api/v1/scenecut/<path>?action=start|stop
	pathName := r.URL.Path[len("/api/v1/scenecut/"):]
	if pathName == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	switch r.URL.Query().Get("action") {
	case "start":
		threshold := 4 * time.Second
		maxSegment := 5 * time.Minute
		if v := r.URL.Query().Get("threshold"); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				http.Error(w, "invalid threshold: "+v, http.StatusBadRequest)
				return
			}
			threshold = d
		}
		if v := r.URL.Query().Get("max"); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				http.Error(w, "invalid max: "+v, http.StatusBadRequest)
				return
			}
			maxSegment = d
		}
		if err := m.Start(pathName, threshold, maxSegment); err != nil {
			http.Error(w, "start failed: "+err.Error(), http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "started", "path": pathName})
	case "stop":
		if !m.Stop(pathName) {
			http.Error(w, "not running", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "stopped", "path": pathName})
	default:
		http.Error(w, "action must be start or stop", http.StatusBadRequest)
	}
}

// sanitizePath flattens a media path into a single safe directory segment so a
// path name like "live/cam1" cannot escape the segment root via subdirectories.
func sanitizePath(name string) string {
	name = strings.ReplaceAll(name, "/", "_")
	name = strings.ReplaceAll(name, "\\", "_")
	name = strings.ReplaceAll(name, "..", "_")
	if name == "" || name == "." {
		return "default"
	}
	return name
}

// splitCSV splits a comma-separated flag value into trimmed non-empty entries.
func splitCSV(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// sceneCutProvider writes SceneCutter metrics to /metrics. It fits the existing
// provider variadic pattern so the control handler needs no new signature.
func sceneCutProvider(m *SceneCutManager) func(io.Writer) {
	return func(w io.Writer) {
		infos := m.Stats()
		fmt.Fprintf(w, "# HELP quickmedia_scenecut_segments Scene segments written per path.\n")
		fmt.Fprintf(w, "# TYPE quickmedia_scenecut_segments counter\n")
		fmt.Fprintf(w, "# HELP quickmedia_scenecut_cuts_total Scene boundary cuts detected per path.\n")
		fmt.Fprintf(w, "# TYPE quickmedia_scenecut_cuts_total counter\n")
		fmt.Fprintf(w, "# HELP quickmedia_scenecut_bytes_in_total Payload bytes fed to segmenters per path.\n")
		fmt.Fprintf(w, "# TYPE quickmedia_scenecut_bytes_in_total counter\n")
		for _, info := range infos {
			fmt.Fprintf(w, "quickmedia_scenecut_segments{path=%q} %d\n", info.Path, info.Stats.Segments)
			fmt.Fprintf(w, "quickmedia_scenecut_cuts_total{path=%q} %d\n", info.Path, info.Stats.Cuts)
			fmt.Fprintf(w, "quickmedia_scenecut_bytes_in_total{path=%q} %d\n", info.Path, info.Stats.BytesIn)
		}
	}
}

// startSceneCuts is the flag-driven wiring: it launches a cutter per configured
// path and returns a manager the control handler can expose. Called from run()
// only when -scenecut is set. Segments are written under dir, one subdirectory
// per path.
func startSceneCuts(mgr *path.Manager, dir string, paths []string, threshold, maxSegment time.Duration) *SceneCutManager {
	m := NewSceneCutManager(mgr, dir)
	for _, p := range paths {
		go func(name string) {
			if err := m.Start(name, threshold, maxSegment); err != nil {
				log.Printf("scenecut: start %s: %v", name, err)
			}
		}(p)
	}
	return m
}
