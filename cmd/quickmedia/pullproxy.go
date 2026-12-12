// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yejinlei/quickmedia/adapters/mpegts"
	"github.com/yejinlei/quickmedia/adapters/srt"
	"github.com/yejinlei/quickmedia/kernel/path"
)

// PullSpec defines one persistent remote ingest source managed by PullProxyManager.
type PullSpec struct {
	Path      string `json:"path"`
	Source    string `json:"source"`   // e.g. "srt://host:9000?streamid=read:live/a" or "udp://:5000"
	StreamID  string `json:"streamid"` // optional SRT streamid
	Status    string `json:"status,omitempty"`
	LastError string `json:"last_error,omitempty"`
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
		spec := ap.spec
		// Never echo credentials embedded in an SRT URL.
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

func validatePullSpec(spec PullSpec) error {
	switch {
	case spec.Path == "":
		return errors.New("path is required")
	case spec.Source == "":
		return errors.New("source is required")
	case strings.HasPrefix(spec.Source, "srt://"):
		u, err := url.Parse(spec.Source)
		if err != nil || u.Host == "" {
			return fmt.Errorf("invalid SRT source %q", spec.Source)
		}
		if _, _, err := net.SplitHostPort(u.Host); err != nil {
			return fmt.Errorf("SRT source requires host:port: %w", err)
		}
	case strings.HasPrefix(spec.Source, "udp://"):
		u, err := url.Parse(spec.Source)
		if err != nil || u.Host == "" {
			return fmt.Errorf("invalid UDP source %q", spec.Source)
		}
		if _, _, err := net.SplitHostPort(u.Host); err != nil {
			return fmt.Errorf("UDP source requires host:port: %w", err)
		}
	default:
		return fmt.Errorf("unsupported source scheme (want srt:// or udp://)")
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
		var err error
		switch {
		case strings.HasPrefix(spec.Source, "srt://"):
			u, _ := url.Parse(spec.Source)
			addr := u.Host
			streamID := spec.StreamID
			if q := u.Query(); q.Get("streamid") != "" {
				streamID = q.Get("streamid")
			}
			if streamID == "" {
				streamID = "read:" + spec.Path
			}
			latency := 120 * time.Millisecond
			if raw := u.Query().Get("latency"); raw != "" {
				if ms, convErr := strconv.Atoi(raw); convErr == nil && ms > 0 {
					latency = time.Duration(ms) * time.Millisecond
				}
			}
			pm.setState(spec.Path, "connecting", "")
			err = srt.DialPullWithCallback(ctx, pm.mgr, addr, streamID, spec.Path, latency, func() {
				pm.setState(spec.Path, "running", "")
			})
		case strings.HasPrefix(spec.Source, "udp://"):
			u, _ := url.Parse(spec.Source)
			addr := u.Host
			pm.setState(spec.Path, "connecting", "")
			var rec *mpegts.UDPReceiver
			rec, err = mpegts.StartUDPReceiver(ctx, pm.mgr, addr, spec.Path)
			if err == nil {
				pm.setState(spec.Path, "running", "")
				<-ctx.Done()
				_ = rec.Close()
				return
			}
		default:
			pm.setState(spec.Path, "failed", "unsupported source scheme")
			return
		}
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
