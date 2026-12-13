// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLoadTopologyExample(t *testing.T) {
	tp, err := loadTopology("../../deploy/topology.example.yaml")
	if err != nil {
		t.Fatalf("loadTopology: %v", err)
	}
	if len(tp.Installs) != 2 {
		t.Fatalf("installs = %d, want 2", len(tp.Installs))
	}
	if tp.Observability == nil || !tp.Observability.Prometheus || !tp.Observability.Grafana || !tp.Observability.NodeExporter {
		t.Fatalf("observability not parsed: %+v", tp.Observability)
	}

	// Defaults must be filled for the first node.
	n := tp.node(tp.Installs[0])
	if n.InstallDir != "/opt/quickmedia" || n.ConfigDir != "/etc/quickmedia" {
		t.Fatalf("defaults not applied: %+v", n)
	}

	cfg, err := configForNode(n)
	if err != nil {
		t.Fatalf("configForNode: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(cfg, &raw); err != nil {
		t.Fatalf("config json: %v", err)
	}
	if raw["node_id"] != "node-a" {
		t.Fatalf("node_id = %v", raw["node_id"])
	}
	if raw["cluster_peers"] != "10.0.0.12:8080" {
		t.Fatalf("cluster_peers = %v", raw["cluster_peers"])
	}
	if v, _ := raw["ll_hls"].(bool); !v {
		t.Fatalf("ll_hls not true: %v", raw["ll_hls"])
	}
}

func TestPickAssetPrefix(t *testing.T) {
	assets := []releaseAsset{
		{Name: "prometheus-2.45.0.linux-amd64.tar.gz", URL: "http://x"},
		{Name: "prometheus-2.45.0.darwin-arm64.tar.gz", URL: "http://y"},
	}
	got, err := pickAsset(assets, []string{"prometheus-*"}, "latest", "linux", "amd64")
	if err != nil {
		t.Fatalf("pickAsset: %v", err)
	}
	if got.Name != "prometheus-2.45.0.linux-amd64.tar.gz" {
		t.Fatalf("picked %q", got.Name)
	}
}

// A prefix spec must not match a foreign-architecture asset that happens to
// sort first in the release list. prometheus lists aix-ppc64 before
// linux-amd64; the old code returned the first prefix match and shipped an
// unusable binary.
func TestPickAssetPrefixSkipsForeignArch(t *testing.T) {
	assets := []releaseAsset{
		{Name: "prometheus-3.17.0.aix-ppc64.tar.gz", URL: "http://aix"},
		{Name: "prometheus-3.17.0.linux-amd64.tar.gz", URL: "http://linux"},
	}
	got, err := pickAsset(assets, []string{"prometheus-*"}, "latest", "linux", "amd64")
	if err != nil {
		t.Fatalf("pickAsset: %v", err)
	}
	if got.Name != "prometheus-3.17.0.linux-amd64.tar.gz" {
		t.Fatalf("picked %q, want linux-amd64", got.Name)
	}
}

func TestConfigForNodeFMP4(t *testing.T) {
	n := Node{NodeID: "edge-01", FMP4: true, ClusterPeers: []string{"10.0.0.2:8080"}}
	cfg, err := configForNode(n)
	if err != nil {
		t.Fatalf("configForNode: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(cfg, &raw); err != nil {
		t.Fatalf("json: %v", err)
	}
	if v, _ := raw["fmp4_hls"].(bool); !v {
		t.Fatalf("fmp4_hls not true: %v", raw["fmp4_hls"])
	}
}

func TestPrometheusConfig(t *testing.T) {
	out := prometheusConfig([]string{":8080", "10.0.0.2:9090"})
	s := string(out)
	if !strings.Contains(s, ":8080") || !strings.Contains(s, "10.0.0.2:9090") {
		t.Fatalf("targets missing: %s", s)
	}
}

func TestSystemdUnitRelocated(t *testing.T) {
	u := systemdUnit("/opt/quickmedia/quickmedia", "/etc/quickmedia/config.json")
	s := string(u)
	if !strings.Contains(s, "/opt/quickmedia/quickmedia -config /etc/quickmedia/config.json") {
		t.Fatalf("unit wrong:\n%s", s)
	}
	if !strings.Contains(s, "Restart=always") || !strings.Contains(s, "LimitNOFILE=1048576") {
		t.Fatalf("unit missing restart/no-file:\n%s", s)
	}
}
