// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"os"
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

func TestCachedCandidatesGitHubMirrorsFirst(t *testing.T) {
	got := cachedCandidates("host-a", "https://github.com/yejinlei/QuickMedia/releases/download/v0.2.0/quickmedia-linux-amd64")
	if len(got) != len(githubMirrors)+1 {
		t.Fatalf("candidates = %d, want %d", len(got), len(githubMirrors)+1)
	}
	if !strings.HasPrefix(got[0], githubMirrors[0]) {
		t.Fatalf("first candidate %q is not a mirror", got[0])
	}
	if got[len(got)-1] != "https://github.com/yejinlei/QuickMedia/releases/download/v0.2.0/quickmedia-linux-amd64" {
		t.Fatalf("last candidate is not the direct URL: %q", got[len(got)-1])
	}
}

// A non-GitHub source must never be routed through a GitHub mirror: Grafana
// downloads from dl.grafana.com and would silently break.
func TestCachedCandidatesNonGitHubDirect(t *testing.T) {
	got := cachedCandidates("host-a", "https://dl.grafana.com/oss/release/grafana-11.1.0.linux-amd64.tar.gz")
	if len(got) != 1 || got[0] != "https://dl.grafana.com/oss/release/grafana-11.1.0.linux-amd64.tar.gz" {
		t.Fatalf("non-github candidates = %v", got)
	}
}

// A probed ranking must be honored over the static list: after probeMirrors
// records a best order for a host, cachedCandidates returns it first.
func TestCachedCandidatesUsesProbeRanking(t *testing.T) {
	url := "https://github.com/prometheus/prometheus/releases/download/v3.17.0/prometheus-3.17.0.linux-amd64.tar.gz"
	probeResults["host-b"] = &probeResult{order: []string{"https://gh-proxy.com/"}}
	defer delete(probeResults, "host-b")

	got := cachedCandidates("host-b", url)
	if len(got) != 2 {
		t.Fatalf("candidates = %d, want 2", len(got))
	}
	if got[0] != "https://gh-proxy.com/"+url {
		t.Fatalf("probe ranking ignored: first = %q", got[0])
	}
	if got[1] != url {
		t.Fatalf("direct URL not last: %q", got[1])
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

func TestApplyOverride(t *testing.T) {
	opts := installOptions{targets: []string{":8080"}}
	ov := &ComponentOverride{
		InstallDir: "/data/prom",
		ConfigDir:  "/data/etc",
		DataDir:    "/data/state",
		Port:       9191,
		Version:    "v3.17.0",
		Config:     "global:\n  scrape_interval: 10s\n",
	}
	got := applyOverride(opts, ov)
	if got.installDir != "/data/prom" || got.configDir != "/data/etc" || got.dataDir != "/data/state" {
		t.Fatalf("dirs not applied: %+v", got)
	}
	if got.port != 9191 || got.version != "v3.17.0" {
		t.Fatalf("port/version not applied: %+v", got)
	}
	if string(got.config) != ov.Config {
		t.Fatalf("config not applied: %q", got.config)
	}
	// The caller's options must not be mutated; a later component should start
	// clean.
	if opts.installDir != "" || opts.configDir != "" {
		t.Fatalf("opts mutated in place: %+v", opts)
	}
}

func TestDefaultTopologyTemplate(t *testing.T) {
	tpl := defaultTopologyTemplate()
	for _, want := range []string{"installs:", "cluster_peers:", "observability:", "components:", "prometheus:", "node_exporter:", "grafana:"} {
		if !strings.Contains(tpl, want) {
			t.Fatalf("template missing %q", want)
		}
	}

	// The generated template must itself be a valid topology: an operator who
	// runs "qm cluster template > topology.yaml && qm cluster deploy -f
	// topology.yaml" gets a working file, not a parse error. The commented-out
	// observability/components blocks are inert, and the two installs render a
	// two-node cluster.
	tmp, err := os.CreateTemp("", "qm-tpl-*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(tpl); err != nil {
		t.Fatal(err)
	}
	_ = tmp.Close()

	tp, err := loadTopology(tmp.Name())
	if err != nil {
		t.Fatalf("template does not parse: %v", err)
	}
	if len(tp.Installs) != 2 {
		t.Fatalf("template installs = %d, want 2", len(tp.Installs))
	}
}

func TestGrafanaINI(t *testing.T) {
	out := string(grafanaINI("/var/lib/qm", "/etc/qm", 3001))
	for _, want := range []string{"/var/lib/qm/grafana", "http_port = 3001", "/etc/qm/grafana/dashboards/quickmedia.json"} {
		if !strings.Contains(out, want) {
			t.Fatalf("grafana.ini missing %q:\n%s", want, out)
		}
	}
}
