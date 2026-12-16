// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// Topology describes a QuickMedia cluster deployment. It deliberately mirrors
// the spirit of a tiup topology file: a list of hosts, each with the role it
// plays, the SSH credentials to reach it, and the paths where the binary and
// config land. There is no external dependency (no PD/TiKV equivalent), so the
// file is smaller than a TiDB topology — nodes link to each other through
// -cluster-peers rather than through a coordinator.
type Topology struct {
	// Version is the quickmedia component version to install on every node.
	Version string `yaml:"version"`
	// User is the default SSH user, overridden per node.
	User string `yaml:"user"`
	// SSHKey is the default private key path, overridden per node.
	SSHKey string `yaml:"ssh_key"`
	// Installs is the list of nodes that run quickmedia.
	Installs []Node `yaml:"installs"`
	// Observability is the optional monitoring stack to deploy alongside the
	// cluster (prometheus/grafana/node_exporter).
	Observability *Obs `yaml:"observability,omitempty"`
	// Console deploys the optional qmconsole Web Control Platform alongside the cluster.
	Console *ConsoleSpec `yaml:"console,omitempty"`
	// Components carries per-component install and configuration overrides,
	// keyed by component ID (quickmedia, prometheus, grafana, node_exporter).
	// It is qm's counterpart to tiup's per-role server sections: one place to
	// move a component's install dir, data dir or config without editing a
	// rendered file by hand.
	Components map[string]*ComponentOverride `yaml:"components,omitempty"`
}

// ComponentOverride is what a topology file can override for one component.
// Every field is optional; an absent field keeps the component default. Config
// is raw file content that replaces the config qm would otherwise render, so an
// operator can ship their own scrape config or Grafana ini from the topology.
type ComponentOverride struct {
	// InstallDir is where the component's binary is placed.
	InstallDir string `yaml:"install_dir,omitempty"`
	// ConfigDir is where the component's config files go.
	ConfigDir string `yaml:"config_dir,omitempty"`
	// DataDir is where the component keeps its state.
	DataDir string `yaml:"data_dir,omitempty"`
	// Port overrides the component's default listen port.
	Port int `yaml:"port,omitempty"`
	// Version pins the component version, overriding the topology-level one.
	Version string `yaml:"version,omitempty"`
	// Config replaces the rendered config file for this component.
	Config string `yaml:"config,omitempty"`
}

// Node is one quickmedia server host in the topology.
type Node struct {
	// Host is the address ssh reaches and that peers use to reach this node.
	Host string `yaml:"host"`
	// User overrides Topology.User.
	User string `yaml:"user,omitempty"`
	// SSHKey overrides Topology.SSHKey.
	SSHKey string `yaml:"ssh_key,omitempty"`
	// Port overrides the default 22.
	Port int `yaml:"port,omitempty"`
	// InstallDir is where the quickmedia binary goes. Defaults to /opt/quickmedia.
	InstallDir string `yaml:"install_dir,omitempty"`
	// ConfigDir is where config.json goes. Defaults to /etc/quickmedia.
	ConfigDir string `yaml:"config_dir,omitempty"`
	// HTTPAddr is the HTTP listen address (and what Prometheus scrapes).
	HTTPAddr string `yaml:"http_addr,omitempty"`
	// RTSPAddr, RTMPAddr, SRTAddr are the media listen addresses.
	RTSPAddr string `yaml:"rtsp_addr,omitempty"`
	RTMPAddr string `yaml:"rtmp_addr,omitempty"`
	SRTAddr  string `yaml:"srt_addr,omitempty"`
	// NodeID is the cluster identity for this node.
	NodeID string `yaml:"node_id,omitempty"`
	// Role is the optional node role (peer|origin|edge|relay|worker).
	Role string `yaml:"role,omitempty"`
	// Region is the optional node region for region-affinity cascade routing.
	Region string `yaml:"region,omitempty"`
	// ClusterPeers lists peer addresses this node connects to.
	ClusterPeers []string `yaml:"cluster_peers,omitempty"`
	// WebhookURL & NoneReaderTimeout configure lifecycle callbacks and idle pull auto-stop.
	WebhookURL        string `yaml:"webhook_url,omitempty"`
	NoneReaderTimeout string `yaml:"none_reader_timeout,omitempty"`
	// S3Endpoint & S3Bucket configure async MP4 recording archival to S3/OSS/MinIO.
	S3Endpoint string `yaml:"s3_endpoint,omitempty"`
	S3Bucket   string `yaml:"s3_bucket,omitempty"`
	// LowLatency enables LL-HLS on this node.
	LowLatency bool `yaml:"low_latency,omitempty"`
	// FMP4 enables fragmented-MP4 HLS on this node (needed for H.265).
	FMP4 bool `yaml:"fmp4,omitempty"`
}

// Obs describes the optional observability stack. Each component is installed
// only when its Enabled field is true, so a topology can add Prometheus alone
// or the whole stack.
type Obs struct {
	// Prometheus scrapes every node's /metrics endpoint.
	Prometheus bool `yaml:"prometheus,omitempty"`
	// Grafana serves the bundled QuickMedia dashboard.
	Grafana bool `yaml:"grafana,omitempty"`
	// NodeExporter exposes per-host metrics to Prometheus.
	NodeExporter bool `yaml:"node_exporter,omitempty"`
	// DataDir is where Prometheus TSDB and Grafana data live.
	// Defaults to /var/lib/quickmedia/observability.
	DataDir string `yaml:"data_dir,omitempty"`
	// Port is the scrape and dashboard port. Defaults to 9090 for Prometheus
	// and 3000 for Grafana.
	Port int `yaml:"port,omitempty"`
}

// loadTopology reads and parses a topology.yaml file.
func loadTopology(path string) (*Topology, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("topology: read: %w", err)
	}
	var t Topology
	if err := yaml.Unmarshal(b, &t); err != nil {
		return nil, fmt.Errorf("topology: parse: %w", err)
	}
	if len(t.Installs) == 0 {
		return nil, fmt.Errorf("topology: no installs defined")
	}
	return &t, nil
}

// defaultTopologyTemplate renders the boilerplate topology "qm cluster template"
// writes to stdout. It is qm's counterpart to "tiup cluster template": a
// starting point the operator edits before deploy, with every role and the
// per-component override section spelled out. The observability stack and the
// components section are commented out so a minimal deploy works as-is, but a
// reader sees exactly what is available.
func defaultTopologyTemplate() string {
	return `# QuickMedia cluster topology - generated by qm cluster template
# Edit this file, then:  qm cluster deploy -f topology.yaml
#
# The cluster has no coordinator; nodes link to each other through
# cluster_peers (HTTP addresses). Every field below is optional - the omitted
# ones fall back to the defaults documented in deploy/topology.example.yaml.

version: v0.1.0-beta.14
user: root
# ssh_key: ~/.ssh/id_rsa

installs:
  - host: 10.0.0.1
    node_id: node-a
    http_addr: :8080
    rtsp_addr: :8554
    rtmp_addr: :1935
    srt_addr: :9000
    low_latency: true
    fmp4: true
    cluster_peers:
      - 10.0.0.2:8080
  - host: 10.0.0.2
    node_id: node-b
    http_addr: :8080
    rtsp_addr: :8554
    rtmp_addr: :1935
    srt_addr: :9000
    low_latency: true
    fmp4: true
    cluster_peers:
      - 10.0.0.1:8080

# Observability stack. Uncomment to deploy Prometheus / Grafana / node_exporter
# alongside the cluster; each component is installed only when true.
# observability:
#   prometheus: true
#   grafana: true
#   node_exporter: true
#   data_dir: /var/lib/quickmedia/observability
#   port: 9090

# Per-component install and configuration overrides (tiup-style "components"
# section). Key by component ID: quickmedia, prometheus, grafana,
# node_exporter. Every field is optional.
# components:
#   prometheus:
#     install_dir: /opt/prometheus
#     config_dir: /etc/prometheus
#     data_dir: /var/lib/prometheus
#     port: 9090
#     version: v3.17.0
#     config: |
#       global:
#         scrape_interval: 10s
#   grafana:
#     install_dir: /opt/grafana
#     config_dir: /etc/grafana
#     data_dir: /var/lib/grafana
#     port: 3000
`
}

// defaulted fills in defaults for a node from the topology-level defaults.
func (t *Topology) node(n Node) Node {
	if n.User == "" {
		n.User = t.User
	}
	if n.SSHKey == "" {
		n.SSHKey = t.SSHKey
	}
	if n.InstallDir == "" {
		n.InstallDir = "/opt/quickmedia"
	}
	if n.ConfigDir == "" {
		n.ConfigDir = "/etc/quickmedia"
	}
	return n
}

// ConsoleSpec describes the optional qmconsole control platform deployment.
type ConsoleSpec struct {
	Enabled bool   `yaml:"enabled,omitempty"`
	Host    string `yaml:"host,omitempty"`
	Port    int    `yaml:"port,omitempty"`
	DataDir string `yaml:"data_dir,omitempty"`
	Version string `yaml:"version,omitempty"`
}
