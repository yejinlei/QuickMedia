// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package srt

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/pull"
)

func init() {
	pull.Register(puller{})
}

// puller implements pull.Puller for SRT by delegating to DialPullWithCallback,
// the existing caller-mode ingest. It exists so the control plane can resolve an
// "srt://" source uniformly with the other protocols.
type puller struct{}

func (puller) Scheme() string { return "srt" }

// Pull dials the upstream SRT listener and blocks until the stream ends or ctx
// is canceled. Source options are read from the URL query: streamid, latency.
func (puller) Pull(ctx context.Context, mgr *path.Manager, source, localPath string, onRunning func()) error {
	u, err := url.Parse(source)
	if err != nil {
		return fmt.Errorf("srt: parse source: %w", err)
	}
	addr := u.Host
	if addr == "" {
		return fmt.Errorf("srt: source missing host:port: %q", source)
	}

	streamID := u.Query().Get("streamid")
	if streamID == "" {
		streamID = "read:" + localPath
	}
	latency := 120 * time.Millisecond
	if raw := u.Query().Get("latency"); raw != "" {
		if ms, convErr := strconv.Atoi(raw); convErr == nil && ms > 0 {
			latency = time.Duration(ms) * time.Millisecond
		}
	}

	return DialPullWithCallback(ctx, mgr, addr, streamID, localPath, latency, onRunning)
}
