// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// deployCluster installs quickmedia on every node in a topology, then deploys
// the optional observability stack. It mirrors tiup cluster deploy: parse the
// topology, push the binary and config per node, wire the peers, and leave the
// nodes managed by systemd. The cluster has no external dependency, so there
// is no coordinator to bootstrap first — peers are linked directly through
// -cluster-peers.
func deployCluster(t *Topology, src Source, password string) error {
	// Probe the remote platform from the first node before downloading, so the
	// asset matches the cluster rather than the machine qm runs on.
	first := t.node(t.Installs[0])
	probe, err := dial(ConnConfig{Host: first.Host, Port: first.Port, User: first.User, KeyFile: first.SSHKey, Password: password})
	if err != nil {
		return err
	}
	goos, goarch, err := remotePlatform(probe)
	probe.Close()
	if err != nil {
		return err
	}

	bin, err := fetchSource(src, goos, goarch, "")
	if err != nil {
		return err
	}
	defer os.Remove(bin)

	data, err := os.ReadFile(bin)
	if err != nil {
		return fmt.Errorf("read binary: %w", err)
	}

	for _, raw := range t.Installs {
		n := t.node(raw)
		cfg := ConnConfig{Host: n.Host, Port: n.Port, User: n.User, KeyFile: n.SSHKey, Password: password}

		fmt.Printf("deploying %s (%s)\n", n.Host, n.NodeID)
		if err := deployNode(cfg, data, n); err != nil {
			return fmt.Errorf("deploy %s: %w", n.Host, err)
		}
	}

	if t.Observability != nil && (t.Observability.Prometheus || t.Observability.Grafana || t.Observability.NodeExporter) {
		fmt.Println("deploying observability stack")
		if err := deployObservability(t, password); err != nil {
			return fmt.Errorf("observability: %w", err)
		}
	}
	if t.Console != nil && t.Console.Enabled {
		fmt.Println("deploying qmconsole control platform")
		n := t.node(t.Installs[0])
		host := t.Console.Host
		if host == "" {
			host = n.Host
		}
		cfg := ConnConfig{Host: host, Port: n.Port, User: n.User, KeyFile: n.SSHKey, Password: password}
		if err := installComponentByID(cfg, "qmconsole", installOptions{
			version: t.Console.Version,
			port:    t.Console.Port,
			dataDir: t.Console.DataDir,
		}); err != nil {
			return fmt.Errorf("console: %w", err)
		}
	}
	return nil
}

// deployNode pushes the binary, config and unit to one node and starts it.
func deployNode(cfg ConnConfig, data []byte, n Node) error {
	s, err := dial(cfg)
	if err != nil {
		return err
	}
	defer s.Close()

	if _, err := s.Run(fmt.Sprintf("mkdir -p %s %s", quote(n.InstallDir), quote(n.ConfigDir))); err != nil {
		return fmt.Errorf("mkdir: %w", err)
	}
	if err := s.Upload(filepath.Join(n.InstallDir, "quickmedia"), data); err != nil {
		return fmt.Errorf("upload binary: %w", err)
	}
	if _, err := s.Run(fmt.Sprintf("chmod +x %s", quote(filepath.Join(n.InstallDir, "quickmedia")))); err != nil {
		return fmt.Errorf("chmod: %w", err)
	}

	cfgJSON, err := configForNode(n)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if err := s.Upload(filepath.Join(n.ConfigDir, "config.json"), cfgJSON); err != nil {
		return fmt.Errorf("upload config: %w", err)
	}

	unit := systemdUnit(filepath.Join(n.InstallDir, "quickmedia"), filepath.Join(n.ConfigDir, "config.json"))
	if err := s.Upload("/etc/systemd/system/quickmedia.service", unit); err != nil {
		return fmt.Errorf("upload unit: %w", err)
	}
	if _, err := s.Run("systemctl daemon-reload"); err != nil {
		return fmt.Errorf("daemon-reload: %w", err)
	}
	if _, err := s.Run("systemctl enable --now quickmedia"); err != nil {
		return fmt.Errorf("enable: %w", err)
	}
	return nil
}

// deployObservability installs the optional monitoring components through the
// component registry, so the install path is identical to "qm component
// install". Every monitoring component lands on the first node's host; a more
// nuanced split is out of scope for the first cut. Prometheus scrapes every
// node's HTTP address, so its scrape config is the one place that needs the
// whole topology.
func deployObservability(t *Topology, password string) error {
	obs := t.Observability
	n := t.node(t.Installs[0])
	cfg := ConnConfig{Host: n.Host, Port: n.Port, User: n.User, KeyFile: n.SSHKey, Password: password}

	var targets []string
	for _, raw := range t.Installs {
		nn := t.node(raw)
		addr := nn.HTTPAddr
		if addr == "" {
			addr = ":8080"
		}
		targets = append(targets, addr)
	}

	opts := installOptions{targets: targets}
	// Apply per-component overrides from the topology, so a deploy can move a
	// monitoring component's install/data dirs or ship its own config. This is
	// the tiup-style "components" section: one place per component, applied at
	// install time, no rendered-file editing.
	if ov, ok := t.Components["prometheus"]; ok {
		opts = applyOverride(opts, ov)
	}
	if obs.Prometheus {
		if err := installComponentByID(cfg, "prometheus", opts); err != nil {
			return err
		}
	}
	if ov, ok := t.Components["grafana"]; ok {
		opts = applyOverride(opts, ov)
	}
	if obs.Grafana {
		if err := installComponentByID(cfg, "grafana", opts); err != nil {
			return err
		}
	}
	if ov, ok := t.Components["node_exporter"]; ok {
		opts = applyOverride(opts, ov)
	}
	if obs.NodeExporter {
		if err := installComponentByID(cfg, "node_exporter", opts); err != nil {
			return err
		}
	}
	return nil
}

// applyOverride copies a topology component override onto an installOptions.
// It returns a fresh options value rather than mutating in place so repeated
// calls for different components cannot leak one component's settings into
// another.
func applyOverride(opts installOptions, ov *ComponentOverride) installOptions {
	if ov.InstallDir != "" {
		opts.installDir = ov.InstallDir
	}
	if ov.ConfigDir != "" {
		opts.configDir = ov.ConfigDir
	}
	if ov.DataDir != "" {
		opts.dataDir = ov.DataDir
	}
	if ov.Port != 0 {
		opts.port = ov.Port
	}
	if ov.Version != "" {
		opts.version = ov.Version
	}
	if ov.Config != "" {
		opts.config = []byte(ov.Config)
	}
	return opts
}

// prometheusConfig renders the scrape config for the given targets.
func prometheusConfig(targets []string) []byte {
	var b []byte
	b = append(b, []byte("global:\n  scrape_interval: 5s\n\nscrape_configs:\n  - job_name: quickmedia\n    static_configs:\n      - targets:\n")...)
	for _, t := range targets {
		b = append(b, []byte("          - "+t+"\n")...)
	}
	return b
}
