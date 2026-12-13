// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"time"

	"github.com/yejinlei/quickmedia/kernel/path"
)

// newControlHandler returns an HTTP handler serving:
//   - GET /api/v1/health   — liveness & uptime JSON
//   - GET /api/v1/paths    — active paths, subscribers, throughput & drops JSON
//   - GET/PUT /api/v1/security — hot-reloadable IP ACL & publish/play auth rules
//   - GET /metrics         — Prometheus exposition format
//
// The optional providers write extra transport-level metric lines to /metrics
// (SRT session counts, RIST session state). They run after the core metrics so a
// listener that failed to start simply contributes nothing.
func newControlHandler(mgr *path.Manager, sec *SecurityManager, startedAt time.Time, providers ...func(w io.Writer)) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":     "ok",
			"uptime_sec": int64(time.Since(startedAt).Seconds()),
			"paths":      mgr.PathCount(),
		})
	})

	mux.HandleFunc("/api/v1/paths", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"count": mgr.PathCount(),
			"paths": mgr.Paths(),
		})
	})

	if sec != nil {
		mux.HandleFunc("/api/v1/security", sec.handleSecurityAPI)
	}

	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		paths := mgr.Paths()
		fmt.Fprintf(w, "# HELP quickmedia_paths_total Number of tracked media paths.\n")
		fmt.Fprintf(w, "# TYPE quickmedia_paths_total gauge\n")
		fmt.Fprintf(w, "quickmedia_paths_total %d\n", len(paths))

		fmt.Fprintf(w, "# HELP quickmedia_goroutines Number of active goroutines.\n")
		fmt.Fprintf(w, "# TYPE quickmedia_goroutines gauge\n")
		fmt.Fprintf(w, "quickmedia_goroutines %d\n", runtime.NumGoroutine())

		fmt.Fprintf(w, "# HELP quickmedia_path_subscribers Active subscribers per path.\n")
		fmt.Fprintf(w, "# TYPE quickmedia_path_subscribers gauge\n")
		fmt.Fprintf(w, "# HELP quickmedia_path_units_read_total Total units ingested per path.\n")
		fmt.Fprintf(w, "# TYPE quickmedia_path_units_read_total counter\n")
		fmt.Fprintf(w, "# HELP quickmedia_path_bytes_read_total Total bytes ingested per path.\n")
		fmt.Fprintf(w, "# TYPE quickmedia_path_bytes_read_total counter\n")
		fmt.Fprintf(w, "# HELP quickmedia_path_units_dropped_total Total units dropped per path.\n")
		fmt.Fprintf(w, "# TYPE quickmedia_path_units_dropped_total counter\n")
		fmt.Fprintf(w, "# HELP quickmedia_path_units_backpressured_total Units discarded by subscriber back-pressure per path.\n")
		fmt.Fprintf(w, "# TYPE quickmedia_path_units_backpressured_total counter\n")
		fmt.Fprintf(w, "# HELP quickmedia_path_subscribers_evicted_total Subscribers evicted by the back-pressure policy per path.\n")
		fmt.Fprintf(w, "# TYPE quickmedia_path_subscribers_evicted_total counter\n")
		for _, p := range paths {
			fmt.Fprintf(w, "quickmedia_path_subscribers{path=%q} %d\n", p.Name, p.Subscribers)
			fmt.Fprintf(w, "quickmedia_path_units_read_total{path=%q} %d\n", p.Name, p.UnitsRead)
			fmt.Fprintf(w, "quickmedia_path_bytes_read_total{path=%q} %d\n", p.Name, p.BytesRead)
			fmt.Fprintf(w, "quickmedia_path_units_dropped_total{path=%q} %d\n", p.Name, p.UnitsDropped)
			fmt.Fprintf(w, "quickmedia_path_units_backpressured_total{path=%q} %d\n", p.Name, p.UnitsBackpressured)
			fmt.Fprintf(w, "quickmedia_path_subscribers_evicted_total{path=%q} %d\n", p.Name, p.SubscribersEvicted)
		}
		if sec != nil {
			st := sec.Stats()
			fmt.Fprintf(w, "# HELP quickmedia_security_denied_total Requests denied by security policy.\n")
			fmt.Fprintf(w, "# TYPE quickmedia_security_denied_total counter\n")
			fmt.Fprintf(w, "quickmedia_security_denied_total{reason=\"ip\"} %d\n", st.IPDenied)
			fmt.Fprintf(w, "quickmedia_security_denied_total{reason=\"publish\"} %d\n", st.PublishDenied)
			fmt.Fprintf(w, "quickmedia_security_denied_total{reason=\"play\"} %d\n", st.PlayDenied)
			fmt.Fprintf(w, "quickmedia_security_denied_total{reason=\"admin\"} %d\n", st.AdminDenied)
		}
		for _, p := range providers {
			p(w)
		}
	})

	return mux
}
