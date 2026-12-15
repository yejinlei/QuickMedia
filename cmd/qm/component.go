// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
)

// uninstallComponentByID stops and removes a registered component on a host.
func uninstallComponentByID(cfg ConnConfig, id string) error {
	c, ok := componentRegistry[id]
	if !ok {
		return fmt.Errorf("unknown component %q; available: %s", id, availableComponents())
	}

	s, err := dial(cfg)
	if err != nil {
		return err
	}
	defer s.Close()

	if _, err := s.Run(fmt.Sprintf("systemctl stop %s 2>/dev/null || true", id)); err != nil {
		return fmt.Errorf("stop: %w", err)
	}
	if _, err := s.Run(fmt.Sprintf("systemctl disable %s 2>/dev/null || true", id)); err != nil {
		return fmt.Errorf("disable: %w", err)
	}
	if _, err := s.Run(fmt.Sprintf("rm -f %s /etc/systemd/system/%s.service", quote(c.BinPath), id)); err != nil {
		return fmt.Errorf("remove: %w", err)
	}
	if _, err := s.Run("systemctl daemon-reload"); err != nil {
		return fmt.Errorf("daemon-reload: %w", err)
	}
	fmt.Printf("uninstalled %s from %s\n", id, cfg.Host)
	return nil
}

// uninstallNode removes a quickmedia server deployment (binary, config, unit)
// from one topology node.
func uninstallNode(cfg ConnConfig, n Node) error {
	s, err := dial(cfg)
	if err != nil {
		return err
	}
	defer s.Close()

	if _, err := s.Run("systemctl stop quickmedia 2>/dev/null || true"); err != nil {
		return fmt.Errorf("stop: %w", err)
	}
	if _, err := s.Run("systemctl disable quickmedia 2>/dev/null || true"); err != nil {
		return fmt.Errorf("disable: %w", err)
	}
	if _, err := s.Run(fmt.Sprintf("rm -rf %s %s /etc/systemd/system/quickmedia.service",
		quote(n.InstallDir), quote(n.ConfigDir))); err != nil {
		return fmt.Errorf("remove: %w", err)
	}
	if _, err := s.Run("systemctl daemon-reload"); err != nil {
		return fmt.Errorf("daemon-reload: %w", err)
	}
	return nil
}

// listComponents reports what is installed on a host.
func listComponents(cfg ConnConfig) error {
	s, err := dial(cfg)
	if err != nil {
		return err
	}
	defer s.Close()

	out, err := s.Run("systemctl list-unit-files 'quickmedia*' 'prometheus*' 'grafana*' 'node_exporter*' --no-pager --plain 2>/dev/null || true")
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		fmt.Println("no components installed")
		return nil
	}
	fmt.Println(trimmed)
	return nil
}

// controlComponentByID runs systemctl start/stop/restart/status for a registered component on a remote host.
func controlComponentByID(cfg ConnConfig, id, action string) error {
	if _, ok := componentRegistry[id]; !ok {
		return fmt.Errorf("unknown component %q", id)
	}
	s, err := dial(cfg)
	if err != nil {
		return err
	}
	defer s.Close()
	cmd := fmt.Sprintf("systemctl %s %s", action, quote(id))
	if action == "status" {
		cmd = fmt.Sprintf("systemctl is-active %s || true", quote(id))
	}
	out, err := s.Run(cmd)
	if err != nil {
		return fmt.Errorf("%s %s: %w", action, id, err)
	}
	if out != "" {
		fmt.Printf("%s (%s): %s\n", id, cfg.Host, out)
	} else {
		fmt.Printf("%s (%s): %s ok\n", id, cfg.Host, action)
	}
	return nil
}
