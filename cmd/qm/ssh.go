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
	"sort"
	"strings"
	"sync"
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

// downloadToRemote fetches url into remotePath on the target host with curl.
// The candidate URLs are tried in order, mirror first. It returns an error if
// every candidate fails, so the caller can fall back to a local fetch + scp.
// The artifact is written to a temporary sibling and renamed into place: a
// component that is already installed runs from BinPath, and a running binary
// cannot be opened for writing, so downloading straight over it fails even
// though the destination directory is writable.
func downloadToRemote(s *SSH, url, remotePath string) error {
	var lastErr error
	tmp := remotePath + ".qm.dl"
	for _, u := range downloadCandidates(s, url) {
		// Each candidate gets a bounded window. A throttled mirror would
		// otherwise stall a deploy for the full --max-time before the next
		// candidate is tried, and several mirrors in sequence can add up to
		// tens of minutes. 180s is enough for a cold mirror to fetch a large
		// artifact or prove it is useless.
		if _, err := s.Run(fmt.Sprintf("rm -f %s && curl -fsSL --connect-timeout 15 --max-time 180 --retry 2 -o %s %s", quote(tmp), quote(tmp), quote(u))); err != nil {
			lastErr = err
			continue
		}
		if _, err := s.Run(fmt.Sprintf("chmod +x %s && mv -f %s %s", quote(tmp), quote(tmp), quote(remotePath))); err != nil {
			return err
		}
		return nil
	}
	return lastErr
}

// githubMirrors are the proxies tried for GitHub release artifacts. The order
// here is only the fallback when no probe has run; once a host has been
// probed, the measured ranking wins.
var githubMirrors = []string{
	"https://ghfast.top/",
	"https://gh-proxy.com/",
	"https://ghproxy.net/",
	"https://mirror.ghproxy.com/",
}

// downloadCandidates lists the URLs to try for one artifact, ordered fastest
// first. It probes the GitHub mirrors once per process and caches the result,
// so the first component install pays a short latency cost and every install
// after it reuses the ranking with no further probe. Only GitHub URLs are
// routed through mirrors; everything else is fetched directly.
func downloadCandidates(s *SSH, url string) []string {
	if !strings.HasPrefix(url, "https://github.com/") {
		return []string{url}
	}
	probeMirrors(s, url)
	return cachedCandidates(s.cfg.Host, url)
}

// mirrorProbe is one mirror's measured latency for a small range request.
type mirrorProbe struct {
	mirror   string
	duration time.Duration
}

// probeResult caches the per-host mirror ranking for the life of the process.
type probeResult struct {
	order []string
}

var (
	probeMu      sync.Mutex
	probeResults = map[string]*probeResult{}
)

// mirrorOrderPath is where the target host keeps its cached mirror ranking, so
// the second qm invocation on a host does not re-probe. The file is plain text:
// a millisecond timestamp on the first line, then one mirror per line.
func mirrorOrderPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "/root"
	}
	return filepath.Join(home, ".qm", "mirror-order")
}

// remoteMirrorOrder reads a cached ranking off the target host, returning nil if
// there is none or it has expired. Probing is cheap but not free - four mirrors
// times eight seconds - and a host that installs several components is a whole
// series of separate qm processes, each of which would otherwise re-probe.
func remoteMirrorOrder(s *SSH) []string {
	out, err := s.Run(fmt.Sprintf("cat %s 2>/dev/null", quote(mirrorOrderPath())))
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		return nil
	}
	age, err := time.ParseDuration(strings.TrimSpace(lines[0]) + "ms")
	if err != nil || age > 24*time.Hour {
		return nil
	}
	order := make([]string, 0, len(lines)-1)
	for _, l := range lines[1:] {
		if l = strings.TrimSpace(l); l != "" {
			order = append(order, l)
		}
	}
	if len(order) == 0 {
		return nil
	}
	return order
}

// writeMirrorOrder persists a ranking on the target host so later qm runs skip
// the probe.
func writeMirrorOrder(s *SSH, order []string) {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "%d\n", time.Now().UnixMilli())
	for _, m := range order {
		buf.WriteString(m + "\n")
	}
	path := mirrorOrderPath()
	if _, err := s.Run(fmt.Sprintf("mkdir -p %s", quote(filepath.Dir(path)))); err != nil {
		return
	}
	_ = s.Upload(path, buf.Bytes())
}

// probeMirrors measures each GitHub mirror's latency from the target host by
// requesting a tiny byte range of the artifact URL (a 200-byte slice of a
// possibly huge file), then records a fastest-first ordering. A mirror that
// fails or times out sinks to the bottom. The probe runs once per host per
// process and once per host per day on the host itself; later calls are
// no-ops, which keeps multi-component installs from re-probing on every
// artifact.
func probeMirrors(s *SSH, url string) {
	probeMu.Lock()
	defer probeMu.Unlock()
	host := s.cfg.Host
	if _, ok := probeResults[host]; ok {
		return
	}

	if order := remoteMirrorOrder(s); order != nil {
		probeResults[host] = &probeResult{order: order}
		return
	}

	probes := make([]mirrorProbe, 0, len(githubMirrors))
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, m := range githubMirrors {
		wg.Add(1)
		go func(mirror string) {
			defer wg.Done()
			start := time.Now()
			// -r 0-199 pulls only the first 200 bytes, so the probe cost is
			// bounded by round-trip latency, not by artifact size. --max-time
			// keeps a dead mirror from hanging the probe.
			cmd := fmt.Sprintf(
				"curl -fsSL --connect-timeout 8 --max-time 8 -r 0-199 -o /dev/null %s 2>/dev/null",
				quote(mirror+url),
			)
			if _, err := s.Run(cmd); err != nil {
				mu.Lock()
				probes = append(probes, mirrorProbe{mirror: mirror, duration: 24 * time.Hour})
				mu.Unlock()
				return
			}
			mu.Lock()
			probes = append(probes, mirrorProbe{mirror: mirror, duration: time.Since(start)})
			mu.Unlock()
		}(m)
	}
	wg.Wait()

	sort.SliceStable(probes, func(i, j int) bool {
		return probes[i].duration < probes[j].duration
	})
	order := make([]string, 0, len(probes))
	for _, p := range probes {
		order = append(order, p.mirror)
	}
	writeMirrorOrder(s, order)
	probeResults[host] = &probeResult{order: order}
}

// cachedCandidates returns the probe-ranked mirror URLs followed by the direct
// URL, reusing the recorded ordering for host. If no probe has run yet (a
// direct call before probeMirrors), it falls back to the static list.
func cachedCandidates(host, url string) []string {
	// A non-GitHub source (Grafana downloads from dl.grafana.com) has no mirror
	// route; prefixing it with one would produce an invalid URL.
	if !strings.HasPrefix(url, "https://github.com/") {
		return []string{url}
	}
	probeMu.Lock()
	res := probeResults[host]
	probeMu.Unlock()

	var order []string
	if res != nil {
		order = res.order
	} else {
		order = githubMirrors
	}
	out := make([]string, 0, len(order)+1)
	for _, m := range order {
		out = append(out, m+url)
	}
	return append(out, url)
}

// remotePlatform reports the GOOS/GOARCH names of the remote host, used to pick
// a release asset that actually runs there. A deploy tool running on Windows
// must still download the Linux artifact it is about to push over SSH, so the
// platform comes from the target, never from qm's own machine.
func remotePlatform(s *SSH) (goos, goarch string, err error) {
	out, err := s.Run("uname -s; uname -m")
	if err != nil {
		return "", "", err
	}
	parts := strings.Split(strings.TrimSpace(out), "\n")
	if len(parts) < 2 {
		return "", "", fmt.Errorf("ssh: unexpected uname output %q", out)
	}
	switch parts[0] {
	case "Linux":
		goos = "linux"
	case "Darwin":
		goos = "darwin"
	default:
		return "", "", fmt.Errorf("ssh: unsupported remote OS %q", parts[0])
	}
	switch parts[1] {
	case "x86_64", "amd64":
		goarch = "amd64"
	case "aarch64", "arm64":
		goarch = "arm64"
	default:
		return "", "", fmt.Errorf("ssh: unsupported remote arch %q", parts[1])
	}
	return goos, goarch, nil
}

// quote wraps a path in single quotes, escaping any embedded quotes, so paths
// with spaces or shell metacharacters are safe to splice into a command line.
func quote(p string) string {
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}
