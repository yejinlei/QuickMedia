// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/yejinlei/quickmedia/container/recorder"
)

// quotaProvider renders the disk quota telemetry into Prometheus lines. It
// reports both what each directory currently holds and how much has been
// reclaimed since the quota was enabled, so an operator can confirm the
// pruning is actually running rather than merely configured.
func quotaProvider(q *recorder.DiskQuota) func(w io.Writer) {
	return func(w io.Writer) {
		fmt.Fprintln(w, "# HELP quickmedia_quota_files Files on disk in a quota-managed directory.")
		fmt.Fprintln(w, "# TYPE quickmedia_quota_files gauge")
		fmt.Fprintln(w, "# HELP quickmedia_quota_bytes Bytes on disk in a quota-managed directory.")
		fmt.Fprintln(w, "# TYPE quickmedia_quota_bytes gauge")
		fmt.Fprintln(w, "# HELP quickmedia_quota_watermark Bytes divided by the byte cap, where 1.0 is full.")
		fmt.Fprintln(w, "# TYPE quickmedia_quota_watermark gauge")
		fmt.Fprintln(w, "# HELP quickmedia_quota_removed_total Files reclaimed by the quota since it was enabled.")
		fmt.Fprintln(w, "# TYPE quickmedia_quota_removed_total counter")
		for _, s := range q.Stats() {
			lbl := fmt.Sprintf("{dir=%q}", s.Dir)
			fmt.Fprintf(w, "quickmedia_quota_files%s %d\n", lbl, s.Files)
			fmt.Fprintf(w, "quickmedia_quota_bytes%s %d\n", lbl, s.Bytes)
			fmt.Fprintf(w, "quickmedia_quota_watermark%s %.4f\n", lbl, s.Watermark)
			fmt.Fprintf(w, "quickmedia_quota_removed_total%s %d\n", lbl, s.Removed)
		}
	}
}

// startDiskQuota registers the configured directories and starts the pruning
// goroutine. It is a no-op when no cap is configured, so the default deployment
// is unchanged.
func startDiskQuota(ctx context.Context, recDir string, recBytes int64, recFiles int, hlsDir string, hlsBytes int64, interval time.Duration) *recorder.DiskQuota {
	if recBytes <= 0 && recFiles <= 0 && hlsBytes <= 0 {
		return nil
	}
	q := recorder.NewDiskQuota(interval)
	if recBytes > 0 || recFiles > 0 {
		q.Add(recDir, recBytes, recFiles)
	}
	if hlsDir != "" && hlsBytes > 0 {
		q.Add(hlsDir, hlsBytes, 0)
	}
	go q.Run(ctx)
	return q
}

// handleQuotaAPI serves quota telemetry on GET and forces an immediate prune on
// POST, which is what an operator (or the AI media operator) calls to reclaim
// space before a recording window rather than waiting for the next tick.
func handleQuotaAPI(w http.ResponseWriter, r *http.Request, q *recorder.DiskQuota) {
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(q.Stats())
	case http.MethodPost:
		q.Prune()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(q.Stats())
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}
