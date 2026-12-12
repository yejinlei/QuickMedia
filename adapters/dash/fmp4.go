// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package dash

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
)

// NewHTTPFMP4Handler serves a continuous CMAF stream at /fmp4/<path>.mp4.
// The response starts with the init segment and then emits completed moof+mdat
// fragments as they become available.
func NewHTTPFMP4Handler(mgr *path.Manager) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/fmp4/"), ".mp4")
		if name == "" {
			http.Error(w, "fmp4: bad path", http.StatusBadRequest)
			return
		}
		s := NewSegmenter(mgr, name, time.Second)
		if err := s.Start(r.Context()); err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		defer s.Release()
		init, err := s.WaitInit(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(init)
		if flusher != nil {
			flusher.Flush()
		}

		next := 1
		for {
			data, err := s.Segment(r.Context(), next)
			if err != nil {
				if r.Context().Err() == nil {
					http.Error(w, err.Error(), http.StatusNotFound)
				}
				return
			}
			if _, err := w.Write(data); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
			next++
		}
	})
}

// fmp4PlayAdapter retains registry metadata for module discovery. HTTP is the
// actual transport; Play intentionally points callers at the handler.
type fmp4PlayAdapter struct{}

func (a *fmp4PlayAdapter) ModuleInfo() registry.ModuleInfo { return (&Adapter{}).ModuleInfo() }
func (a *fmp4PlayAdapter) Schemes() []string               { return []string{"fmp4", "dash"} }
func (a *fmp4PlayAdapter) SupportsScheme(s string) bool    { return s == "fmp4" || s == "dash" }
func (a *fmp4PlayAdapter) CanPublish() bool                { return false }
func (a *fmp4PlayAdapter) CanPlay() bool                   { return true }
func (a *fmp4PlayAdapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("fmp4: play-only")
}
func (a *fmp4PlayAdapter) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, errors.New("fmp4: use HTTP handler")
}
