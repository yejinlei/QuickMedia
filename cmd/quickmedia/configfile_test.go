// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestApplyConfigFile(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "quickmedia.json")
	content := `{
  "rtsp_addr": ":9554",
  "http_addr": ":9080",
  "node_id": "edge-01",
  "cluster_peers": "10.0.0.1:8080",
  "ll_hls": true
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
}
