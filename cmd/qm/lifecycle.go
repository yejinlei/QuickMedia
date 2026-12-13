// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
)

// clusterAction applies a lifecycle command to every node in a topology. It
// is the equivalent of tiup cluster start/stop/status: a fan-out of one systemd
// command across all hosts, reported per node so a partial failure is visible.
func clusterAction(t *Topology, action string, insecure bool, password string) error {
	for _, raw := range t.Installs {
		n := t.node(raw)
		cfg := ConnConfig{Host: n.Host, Port: n.Port, User: n.User, KeyFile: n.SSHKey, Password: password, Insecure: insecure}

		s, err := dial(cfg)
		if err != nil {
			return fmt.Errorf("%s: %w", n.Host, err)
		}
		out, err := s.Run(fmt.Sprintf("systemctl %s quickmedia", action))
		s.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", n.Host, err)
		}
		fmt.Printf("%s: %s\n", n.Host, strings.TrimSpace(out))
	}
	return nil
}

// clusterStatus reports the active state of each node's quickmedia service.
func clusterStatus(t *Topology, insecure bool, password string) error {
	for _, raw := range t.Installs {
		n := t.node(raw)
		cfg := ConnConfig{Host: n.Host, Port: n.Port, User: n.User, KeyFile: n.SSHKey, Password: password, Insecure: insecure}

		s, err := dial(cfg)
		if err != nil {
			fmt.Printf("%s: unreachable (%v)\n", n.Host, err)
			continue
		}
		out, err := s.Run("systemctl is-active quickmedia")
		s.Close()
		if err != nil {
			fmt.Printf("%s: %s (error %v)\n", n.Host, strings.TrimSpace(out), err)
			continue
		}
		fmt.Printf("%s: %s\n", n.Host, strings.TrimSpace(out))
	}
	return nil
}
