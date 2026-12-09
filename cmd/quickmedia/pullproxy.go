// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yejinlei/quickmedia/adapters/mpegts"
	"github.com/yejinlei/quickmedia/adapters/srt"
	"github.com/yejinlei/quickmedia/kernel/path"
)

// PullSpec defines one persistent remote ingest source managed by PullProxyManager.
type PullSpec struct {
	Path     string `json:"path"`
	Source   string `json:"source"`   // e.g. "srt://host:9000?streamid=read:live/a" or "udp://:5000"
	StreamID string `json:"streamid"` // optional SRT streamid
	Status   string `json:"status,omitempty"`
}

type activePull struct {
	spec   PullSpec
	cancel context.CancelFunc
}

// PullProxyManager manages dynamic, auto-reconnecting pull tasks (SRT Caller /
// UDP MPEG-TS) controlled via /api/v1/pulls.
type PullProxyManager struct {
	mgr    *path.Manager
	ctx    context.Context
	cancel context.CancelFunc

	mu    sync.Mutex
	pulls map[string]*activePull
}

// NewPullProxyManager creates a pull-proxy controller.
func NewPullProxyManager(mgr *path.Manager) *PullProxyManager {
	ctx, cancel := context.WithCancel(context.Background())
	return &PullProxyManager{
		mgr:    mgr,
		ctx:    ctx,
		cancel: cancel,
		pulls:  make(map[string]*activePull),
	}
}

// Close stops all active pull goroutines.
func (pm *PullProxyManager) Close() {
	pm.cancel()
	pm.mu.Lock()
	for _, ap := range pm.pulls {
		ap.cancel()
	}
	pm.pulls = make(map[string]*activePull)
	pm.mu.Unlock()
}

// List returns all configured pull tasks.
func (pm *PullProxyManager) List() []PullSpec {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	out := make([]PullSpec, 0, len(pm.pulls))
	for _, ap := range pm.pulls {
		out = append(out, ap.spec)
	}
	return out
}

// Add starts (or replaces) a persistent pull task for spec.Path.
func (pm *PullProxyManager) Add(spec PullSpec) {
	spec.Path = strings.TrimPrefix(strings.TrimSpace(spec.Path), "/")
	spec.Source = strings.TrimSpace(spec.Source)
	spec.Status = "running"

	pctx, cancel := context.WithCancel(pm.ctx)
	pm.mu.Lock()
	if old, ok := pm.pulls[spec.Path]; ok {
		old.cancel()
	}
	pm.pulls[spec.Path] = &activePull{spec: spec, cancel: cancel}
	pm.mu.Unlock()

	go pm.runLoop(pctx, spec)
}

// Remove stops and deletes a pull task by path.
func (pm *PullProxyManager) Remove(pathName string) bool {
	pathName = strings.TrimPrefix(strings.TrimSpace(pathName), "/")
	pm.mu.Lock()
	defer pm.mu.Unlock()
	ap, ok := pm.pulls[pathName]
	if !ok {
		return false
	}
	ap.cancel()
	delete(pm.pulls, pathName)
	return true
}

func (pm *PullProxyManager) runLoop(ctx context.Context, spec PullSpec) {
	for {
		if ctx.Err() != nil {
			return
		}
		switch {
		case strings.HasPrefix(spec.Source, "srt://"):
			addr := strings.TrimPrefix(spec.Source, "srt://")
			if i := strings.IndexByte(addr, '?'); i >= 0 {
				addr = addr[:i]
			}
			_ = srt.DialPull(ctx, pm.mgr, addr, spec.StreamID, spec.Path, 120*time.Millisecond)
		case strings.HasPrefix(spec.Source, "udp://"):
			addr := strings.TrimPrefix(spec.Source, "udp://")
			rec, err := mpegts.StartUDPReceiver(ctx, pm.mgr, addr, spec.Path)
			if err == nil {
				<-ctx.Done()
				_ = rec.Close()
				return
			}
		default:
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

// handlePullsAPI serves GET/POST/DELETE /api/v1/pulls.
func (pm *PullProxyManager) handlePullsAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.Method {
	case http.MethodGet:
		_ = json.NewEncoder(w).Encode(map[string]any{"pulls": pm.List()})
	case http.MethodPost:
		var spec PullSpec
		if err := json.NewDecoder(r.Body).Decode(&spec); err != nil || spec.Path == "" || spec.Source == "" {
			http.Error(w, "invalid pull spec", http.StatusBadRequest)
			return
		}
		pm.Add(spec)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "added", "pulls": pm.List()})
	case http.MethodDelete:
		p := r.URL.Query().Get("path")
		if p == "" {
			http.Error(w, "missing path", http.StatusBadRequest)
			return
		}
		pm.Remove(p)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "removed", "pulls": pm.List()})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}
