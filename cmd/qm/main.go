// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// qm is the QuickMedia installer. It is deliberately split from the media
// server: it never imports the kernel, adapters or container packages, so the
// installer and the server stay independently evolvable.
//
// It mirrors the tiup two-stage model:
//
//	Stage 1  qm itself is installed by install.sh (the "tiup" of this project).
//	Stage 2  qm drives the deployment over SSH: "qm component install" for a
//	         single host, "qm cluster deploy" for a multi-node topology.
//
// The observability stack (prometheus, grafana, node_exporter) installs
// through the same component registry, so monitoring is one command away.
package main

import (
	"flag"
	"fmt"
	"os"
	"runtime"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "qm: %v\n", err)
		os.Exit(1)
	}
}

// run dispatches the subcommands.
func run(args []string) error {
	cmd, rest := args[0], args[1:]

	switch cmd {
	case "component":
		return runComponent(rest)
	case "cluster":
		return runCluster(rest)
	case "self-update":
		return runSelfUpdate(rest)
	case "version", "--version", "-v":
		fmt.Printf("qm %s\n", Version)
		return nil
	case "help", "-h", "--help":
		usage()
		return nil
	default:
		usage()
		return fmt.Errorf("unknown command %q", cmd)
	}
}

// usage prints the top-level help.
func usage() {
	fmt.Fprintf(os.Stderr, `qm - QuickMedia installer

Usage:
  qm component <install|upgrade|start|stop|restart|status|uninstall|list> [flags]  manage one component on a host
  qm cluster <template|deploy|start|stop|status|destroy>  manage a multi-node topology
  qm self-update                                   update qm itself
  qm version                                       print version

Global flags (before the subcommand):
  -repo      GitHub repo for the quickmedia release (default yejinlei/quickmedia)
  -token     GitHub token for private releases or rate limits
`)
}

// runComponent dispatches the component subcommands.
func runComponent(args []string) error {
	fs := flag.NewFlagSet("component", flag.ContinueOnError)
	host := fs.String("host", "", "target host")
	port := fs.Int("port", 22, "SSH port")
	user := fs.String("user", "root", "SSH user")
	key := fs.String("ssh-key", "", "SSH private key path (default: use -password)")
	password := fs.String("password", "", "SSH password (used when no -ssh-key)")
	version := fs.String("version", "", "component version (default latest)")
	asset := fs.String("asset", "", "release asset name override")
	insecure := fs.Bool("insecure", false, "skip host key verification")
	installDir := fs.String("install-dir", "", "override the component's install directory")
	configDir := fs.String("config-dir", "", "override the component's config directory")
	dataDir := fs.String("data-dir", "", "override the component's data directory")
	listenPort := fs.Int("listen-port", 0, "override the component's listen port")
	configFile := fs.String("config", "", "path to a config file to install instead of the generated one")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("component: need a subcommand (install|uninstall|list)")
	}

	var customConfig []byte
	if *configFile != "" {
		b, err := os.ReadFile(*configFile)
		if err != nil {
			return fmt.Errorf("component: read -config: %w", err)
		}
		customConfig = b
	}

	cfg := ConnConfig{
		Host: *host, Port: *port, User: *user, KeyFile: expandHome(*key),
		Password: *password, Insecure: *insecure,
	}

	switch rest[0] {
	case "install", "upgrade":
		if *host == "" {
			return fmt.Errorf("component %s: -host is required", rest[0])
		}
		if len(rest) < 2 {
			return fmt.Errorf("component %s: need a component name", rest[0])
		}
		return installComponentByID(cfg, rest[1], installOptions{
			targets:    rest[2:],
			version:    *version,
			asset:      *asset,
			installDir: *installDir,
			configDir:  *configDir,
			dataDir:    *dataDir,
			config:     customConfig,
			port:       *listenPort,
		})
	case "start", "stop", "restart", "status":
		if *host == "" {
			return fmt.Errorf("component %s: -host is required", rest[0])
		}
		if len(rest) < 2 {
			return fmt.Errorf("component %s: need a component name", rest[0])
		}
		return controlComponentByID(cfg, rest[1], rest[0])
	case "uninstall":
		if *host == "" {
			return fmt.Errorf("component uninstall: -host is required")
		}
		if len(rest) < 2 {
			return fmt.Errorf("component uninstall: need a component name")
		}
		return uninstallComponentByID(cfg, rest[1])
	case "list":
		if *host == "" {
			return fmt.Errorf("component list: -host is required")
		}
		return listComponents(cfg)
	default:
		return fmt.Errorf("component: unknown subcommand %q", rest[0])
	}
}

// runCluster dispatches the cluster subcommands.
func runCluster(args []string) error {
	fs := flag.NewFlagSet("cluster", flag.ContinueOnError)
	topo := fs.String("f", "", "topology.yaml path")
	version := fs.String("version", "", "quickmedia version (default latest)")
	asset := fs.String("asset", "", "release asset name override")
	insecure := fs.Bool("insecure", false, "skip host key verification")
	password := fs.String("password", "", "SSH password for hosts without a key")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("cluster: need a subcommand (deploy|start|stop|status|destroy)")
	}
	if *topo == "" {
		return fmt.Errorf("cluster: -f topology.yaml is required")
	}

	t, err := loadTopology(*topo)
	if err != nil {
		return err
	}
	src := Source{Kind: "github", Repo: "yejinlei/quickmedia", Asset: "quickmedia-*", Version: *version}
	// A version pinned in the topology file is honored when the flag is unset.
	if src.Version == "" {
		src.Version = t.Version
	}

	switch rest[0] {
	case "template":
		fmt.Print(defaultTopologyTemplate())
		return nil
	case "deploy":
		if *asset != "" {
			src.Asset = *asset
		}
		return deployCluster(t, src, *password)
	case "start":
		return clusterAction(t, "start", *insecure, *password)
	case "stop":
		return clusterAction(t, "stop", *insecure, *password)
	case "status":
		return clusterStatus(t, *insecure, *password)
	case "destroy":
		for _, raw := range t.Installs {
			n := t.node(raw)
			cfg := ConnConfig{Host: n.Host, Port: n.Port, User: n.User, KeyFile: n.SSHKey, Password: *password, Insecure: *insecure}
			if err := uninstallNode(cfg, n); err != nil {
				return fmt.Errorf("destroy %s: %w", n.Host, err)
			}
		}
		return nil
	default:
		return fmt.Errorf("cluster: unknown subcommand %q", rest[0])
	}
}

// runSelfUpdate re-fetches the qm binary from the release.
func runSelfUpdate(args []string) error {
	fs := flag.NewFlagSet("self-update", flag.ContinueOnError)
	repo := fs.String("repo", "yejinlei/quickmedia", "GitHub repo")
	token := fs.String("token", "", "GitHub token")
	if err := fs.Parse(args); err != nil {
		return err
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("self-update: executable: %w", err)
	}

	// Reuse the qm release channel for the qm binary itself.
	src := Source{Kind: "github", Repo: *repo, Asset: "qm-*", Token: *token}
	path, err := fetchSource(src, runtime.GOOS, runtime.GOARCH, exe+".new")
	if err != nil {
		return err
	}
	if err := os.Rename(path, exe); err != nil {
		return fmt.Errorf("self-update: replace: %w", err)
	}
	fmt.Printf("qm updated to %s\n", exe)
	return nil
}

// expandHome expands a leading ~ to the user's home directory.
func expandHome(p string) string {
	if len(p) >= 2 && p[0] == '~' && (p[1] == '/' || p[1] == '\\') {
		if home, err := os.UserHomeDir(); err == nil {
			return home + p[1:]
		}
	}
	return p
}
