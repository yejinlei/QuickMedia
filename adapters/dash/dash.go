// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package dash implements an MPEG-DASH (ISO/IEC 23009-1) live manifest (MPD)
// and segment HTTP adapter for adaptive bitrate distribution.
package dash

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
)

// Version is this module's version.
const Version = "0.1.0"

func init() {
	registry.Register(&Adapter{})
}

// Adapter implements registry.Adapter for MPEG-DASH.
type Adapter struct{}

func (a *Adapter) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{
		Name: "dash", Version: Version, Type: registry.TAdapter,
		MinKernel: "0.1.0", Priority: 100, Dir: "adapters/dash",
	}
}

func (a *Adapter) Schemes() []string            { return []string{"dash"} }
func (a *Adapter) SupportsScheme(s string) bool { return s == "dash" }
func (a *Adapter) CanPublish() bool             { return false }
func (a *Adapter) CanPlay() bool                { return true }
func (a *Adapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("dash: play-only")
}
func (a *Adapter) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, errors.New("dash: use HTTP handler")
}

// BuildLiveMPD generates a standard dynamic ISO/IEC 23009-1 MPEG-DASH manifest
// referencing CMAF/fMP4 segments for pathName.
func BuildLiveMPD(pathName string, segDur time.Duration) string {
	if segDur <= 0 {
		segDur = 2 * time.Second
	}
	sec := int(segDur.Seconds())
	if sec < 1 {
		sec = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="dynamic" minimumUpdatePeriod="PT%dS" availabilityStartTime="%s" minBufferTime="PT%dS" profiles="urn:mpeg:dash:profile:isoff-live:2011">
  <Period id="0" start="PT0S">
    <AdaptationSet mimeType="video/mp4" contentType="video" segmentAlignment="true">
      <SegmentTemplate timescale="1000" duration="%d" initialization="init.mp4" media="chunk-$Number$.m4s" startNumber="1"/>
      <Representation id="video" codecs="avc1.42e01e" bandwidth="1500000"/>
    </AdaptationSet>
  </Period>
</MPD>
`, sec, now, sec, sec*1000)
}

// NewHTTPHandler serves MPEG-DASH manifests at /dash/<path>/manifest.mpd.
func NewHTTPHandler(mgr *path.Manager, segDur time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rel := strings.TrimPrefix(r.URL.Path, "/dash/")
		if !strings.HasSuffix(rel, "/manifest.mpd") {
			http.Error(w, "dash: expected /dash/<path>/manifest.mpd", http.StatusNotFound)
			return
		}
		pathName := strings.TrimSuffix(rel, "/manifest.mpd")
		found := false
		for _, p := range mgr.Paths() {
			if p.Name == pathName && p.HasPublisher {
				found = true
				break
			}
		}
		if !found {
			http.Error(w, "dash: stream not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/dash+xml")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(BuildLiveMPD(pathName, segDur)))
	})
}
