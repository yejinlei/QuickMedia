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
	// ClusterPeers lists peer addresses this node connects to.
	ClusterPeers []string `yaml:"cluster_peers,omitempty"`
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
