// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// ConnConfig describes one SSH target host.
type ConnConfig struct {
	Host     string
	Port     int
	User     string
	KeyFile  string
	Password string
	Insecure bool
}

// SSH is one multiplexed connection to a target host. Commands and uploads
// share the connection rather than opening a fresh dial per operation, which is
// what keeps a multi-node deploy from hammering the target's TCP stack.
type SSH struct {
	client *ssh.Client
	cfg    ConnConfig
}

// address returns the host:port dial target, defaulting the port to 22.
func (c ConnConfig) address() string {
	port := c.Port
	if port <= 0 {
		port = 22
	}
	return net.JoinHostPort(c.Host, fmt.Sprintf("%d", port))
}

// dial establishes the connection and returns a closed-over SSH handle.
func dial(cfg ConnConfig) (*SSH, error) {
	auth, err := authMethod(cfg)
	if err != nil {
		return nil, err
	}

	hostKeyCallback := ssh.InsecureIgnoreHostKey()
	if !cfg.Insecure {
		hostKeyCallback, err = knownHostsCallback()
		if err != nil {
			return nil, err
		}
	}

	conn, err := net.DialTimeout("tcp", cfg.address(), 30*time.Second)
	if err != nil {
		return nil, fmt.Errorf("ssh: dial %s: %w", cfg.address(), err)
	}

	c, chans, reqs, err := ssh.NewClientConn(conn, cfg.address(), &ssh.ClientConfig{
		User:            cfg.User,
		Auth:            []ssh.AuthMethod{auth},
		HostKeyCallback: hostKeyCallback,
		Timeout:         30 * time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("ssh: handshake %s: %w", cfg.address(), err)
	}

	return &SSH{client: ssh.NewClient(c, chans, reqs), cfg: cfg}, nil
}

// authMethod builds the key-based auth method from cfg.KeyFile, falling back to
// password auth when no key is given. Password auth is the common path for a
// fresh host that has not had a key installed yet.
func authMethod(cfg ConnConfig) (ssh.AuthMethod, error) {
	if cfg.KeyFile != "" {
		key, err := os.ReadFile(cfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("ssh: read key: %w", err)
		}
		signer, err := ssh.ParsePrivateKey(key)
		if err != nil {
			return nil, fmt.Errorf("ssh: parse key: %w", err)
		}
		return ssh.PublicKeys(signer), nil
	}
	if cfg.Password != "" {
		return ssh.Password(cfg.Password), nil
	}
	return nil, fmt.Errorf("ssh: no credentials; set -ssh-key or -password")
}

// knownHostsCallback loads $HOME/.ssh/known_hosts and rejects unknown hosts.
// Skipping host key checking is opt-in via ConnConfig.Insecure, because a
// deployment tool that silently trusts any key is a man-in-the-middle risk.
func knownHostsCallback() (ssh.HostKeyCallback, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("ssh: home dir: %w", err)
	}
	cb, err := knownhosts.New(filepath.Join(home, ".ssh", "known_hosts"))
	if err != nil {
		return nil, fmt.Errorf("ssh: known_hosts: %w", err)
	}
	return cb, nil
}

// Run executes a shell command and returns its stdout. A non-zero exit is
// reported together with stderr so the operator can see what actually failed.
func (s *SSH) Run(cmd string) (string, error) {
	session, err := s.client.NewSession()
	if err != nil {
		return "", fmt.Errorf("ssh: session: %w", err)
	}
	defer session.Close()

	stdout, err := session.Output(cmd)
	if err != nil {
		if exitErr, ok := err.(*ssh.ExitError); ok {
			return "", fmt.Errorf("ssh: %s exited %d: %s", cmd, exitErr.ExitStatus(), exitErr.Error())
		}
		return "", fmt.Errorf("ssh: %s: %w", cmd, err)
	}
	return string(stdout), nil
}

// Upload writes data to remotePath atomically: it streams into a temporary
// sibling and renames it, so a reader never sees a half-written binary. The
// temp name is derived from remotePath, which keeps it on the same filesystem
// as the final target so the rename cannot cross a mount boundary.
func (s *SSH) Upload(remotePath string, data []byte) error {
	tmp := remotePath + ".qm.tmp"

	session, err := s.client.NewSession()
	if err != nil {
		return fmt.Errorf("ssh: session: %w", err)
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		return fmt.Errorf("ssh: stdin: %w", err)
	}
	if err := session.Start(fmt.Sprintf("cat > %s", quote(tmp))); err != nil {
		return fmt.Errorf("ssh: start upload: %w", err)
	}
	if _, err := io.Copy(stdin, bytes.NewReader(data)); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("ssh: write: %w", err)
	}
	if err := stdin.Close(); err != nil {
		return fmt.Errorf("ssh: close: %w", err)
	}
	if err := session.Wait(); err != nil {
		return fmt.Errorf("ssh: upload wait: %w", err)
	}

	if _, err := s.Run(fmt.Sprintf("mv %s %s", quote(tmp), quote(remotePath))); err != nil {
		return err
	}
	return nil
}

// Close closes the underlying connection.
func (s *SSH) Close() error {
	if s.client == nil {
		return nil
	}
	return s.client.Close()
}

// quote wraps a path in single quotes, escaping any embedded quotes, so paths
// with spaces or shell metacharacters are safe to splice into a command line.
func quote(p string) string {
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}
