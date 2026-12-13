// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestApplyConfigFile(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "quickmedia.json")
	content := `{
  "rtsp_addr": ":9554",
  "http_addr": ":9080",
  "node_id": "edge-01",
  "cluster_peers": "10.0.0.1:8080",
  "ll_hls": true,
  "rec_max_bytes": "8GiB",
  "rec_max_files": 500,
  "hls_max_bytes": "2GiB",
  "quota_interval": "30s",
  "log_format": "json",
  "log_level": "debug",
  "request_id": false
}`
	if err := os.WriteFile(fp, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	c := &Config{RTSPAddr: ":8554", HTTPAddr: ":8080"}
	if err := applyConfigFile(fp, c); err != nil {
		t.Fatalf("applyConfigFile: %v", err)
	}
	if c.RTSPAddr != ":9554" || c.HTTPAddr != ":9080" || c.NodeID != "edge-01" || !c.LowLatencyHLS {
		t.Fatalf("unexpected config: %+v", c)
	}
	if c.RecMaxBytes != 8<<30 || c.RecMaxFiles != 500 {
		t.Fatalf("rec quota = bytes %d files %d, want 8GiB/500", c.RecMaxBytes, c.RecMaxFiles)
	}
	if c.HLSMaxBytes != 2<<30 {
		t.Fatalf("hls quota bytes = %d, want 2GiB", c.HLSMaxBytes)
	}
	if c.QuotaInterval != 30*time.Second {
		t.Fatalf("quota interval = %v, want 30s", c.QuotaInterval)
	}
	if c.LogFormat != "json" || c.LogLevel != "debug" || c.RequestID {
		t.Fatalf("log config = format %q level %q request-id %v", c.LogFormat, c.LogLevel, c.RequestID)
	}
}

func TestApplyConfigFileFMP4(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "quickmedia.json")
	if err := os.WriteFile(fp, []byte(`{"fmp4_hls": true}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	c := &Config{}
	if err := applyConfigFile(fp, c); err != nil {
		t.Fatalf("applyConfigFile: %v", err)
	}
	if !c.FMP4HLS {
		t.Fatalf("fmp4_hls not applied: %+v", c)
	}
}

func TestApplyConfigFileRejectsBadSize(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "quickmedia.json")
	if err := os.WriteFile(fp, []byte(`{"rec_max_bytes": "notasize"}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := applyConfigFile(fp, &Config{}); err == nil {
		t.Fatalf("expected error for invalid rec_max_bytes")
	}
}

func TestApplyConfigFileRejectsBadInterval(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "quickmedia.json")
	if err := os.WriteFile(fp, []byte(`{"quota_interval": "notaduration"}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := applyConfigFile(fp, &Config{}); err == nil {
		t.Fatalf("expected error for invalid quota_interval")
	}
}
