// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/pull"
)

// PullSpec defines one persistent remote ingest source managed by PullProxyManager.
type PullSpec struct {
	Path      string `json:"path"`
	Source    string `json:"source"`   // e.g. "srt://host:9000?streamid=read:live/a" or "udp://:5000"
	StreamID  string `json:"streamid"` // optional SRT streamid (legacy, prefer ?streamid=)
	Status    string `json:"status,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

type activePull struct {
	spec   PullSpec
	cancel context.CancelFunc
}

// PullProxyManager manages dynamic, auto-reconnecting pull tasks resolved through
// the protocol-independent kernel/pull registry, controlled via /api/v1/pulls.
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
		spec := ap.spec
		// Never echo credentials embedded in a source URL.
		if u, err := url.Parse(spec.Source); err == nil {
			q := u.Query()
			q.Del("passphrase")
			u.RawQuery = q.Encode()
			spec.Source = u.Redacted()
		}
		out = append(out, spec)
	}
	return out
}

// schemeOf returns the URL scheme of a source, lowercased.
func schemeOf(source string) string {
	u, err := url.Parse(source)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Scheme)
}

func validatePullSpec(spec PullSpec) error {
	switch {
	case spec.Path == "":
		return errors.New("path is required")
	case spec.Source == "":
		return errors.New("source is required")
	}
	scheme := schemeOf(spec.Source)
	if !pull.Supported(scheme) {
		supported := strings.Join(pull.Schemes(), ", ")
		if supported == "" {
			supported = "(none registered)"
		}
		return fmt.Errorf("unsupported source scheme %q (supported: %s)", scheme, supported)
	}
	return nil
}

func (pm *PullProxyManager) setState(pathName, status, lastErr string) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if ap, ok := pm.pulls[pathName]; ok {
		ap.spec.Status = status
		ap.spec.LastError = lastErr
	}
}

// Add starts (or replaces) a persistent pull task for spec.Path.
func (pm *PullProxyManager) Add(spec PullSpec) error {
	spec.Path = strings.TrimPrefix(strings.TrimSpace(spec.Path), "/")
	spec.Source = strings.TrimSpace(spec.Source)
	if err := validatePullSpec(spec); err != nil {
		return err
	}
	spec.Status = "connecting"
	spec.LastError = ""

	pctx, cancel := context.WithCancel(pm.ctx)
	pm.mu.Lock()
	if old, ok := pm.pulls[spec.Path]; ok {
		old.cancel()
	}
	pm.pulls[spec.Path] = &activePull{spec: spec, cancel: cancel}
	pm.mu.Unlock()

	go pm.runLoop(pctx, spec)
	return nil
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
		p, ok := pull.Lookup(schemeOf(spec.Source))
		if !ok {
			pm.setState(spec.Path, "failed", "unsupported source scheme")
			return
		}
		pm.setState(spec.Path, "connecting", "")
		err := p.Pull(ctx, pm.mgr, spec.Source, spec.Path, func() {
			pm.setState(spec.Path, "running", "")
		})
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			pm.setState(spec.Path, "reconnecting", err.Error())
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
		if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
			http.Error(w, "invalid pull spec JSON", http.StatusBadRequest)
			return
		}
		if err := pm.Add(spec); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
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
