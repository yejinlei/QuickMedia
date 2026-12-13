// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// Component describes one deployable unit that qm can install onto a host.
// The quickmedia server itself is Component{ID: "quickmedia", ...}; the
// observability stack (prometheus, grafana, node_exporter) are peers in the
// same registry, which is what makes "qm component install prometheus" a
// first-class action rather than a side effect of cluster deploy.
type Component struct {
	ID      string
	Desc    string
	Source  Source
	BinPath string
	// Archive marks components whose artifact is a tarball that unpacks a
	// directory (Grafana, whose binary cannot run standalone). Such components
	// are unpacked on the remote host into BinPath's parent directory.
	Archive bool
	// TarBinary marks components whose artifact is a tarball holding a single
	// executable named after the component ID (prometheus, node_exporter). The
	// archive is unpacked on the remote host and the binary moved to BinPath.
	// Distinct from Archive: those artifacts are a directory tree, not one file.
	TarBinary bool
	// Setup renders the extra files a component needs (config, provisioning).
	Setup func(c *SSH, targets []string) error
	// Unit renders the systemd unit. dataDir is where the component keeps its
	// mutable state; it is empty for components that need none.
	Unit func(dataDir string) []byte
}

// installOptions carries the overrides for one component install. Everything
// is optional: an empty Version takes the latest release, an empty Asset uses
// the component's default pattern, and an empty DataDir falls back to the
// per-component default.
type installOptions struct {
	targets []string
	version string
	asset   string
	dataDir string
	goos    string
	goarch  string
}

// componentRegistry is the set of components qm knows how to install.
var componentRegistry = map[string]Component{
	"quickmedia": {
		ID:   "quickmedia",
		Desc: "QuickMedia media server",
		Source: Source{
			Kind:  "github",
			Repo:  "yejinlei/quickmedia",
			Asset: "quickmedia-*",
		},
		BinPath: "/opt/quickmedia/quickmedia",
		Setup: func(s *SSH, _ []string) error {
			if _, err := s.Run("mkdir -p /etc/quickmedia"); err != nil {
				return fmt.Errorf("mkdir config dir: %w", err)
			}
			return s.Upload("/etc/quickmedia/config.json", defaultServerConfig())
		},
		Unit: func(_ string) []byte {
			return systemdUnit("/opt/quickmedia/quickmedia", "/etc/quickmedia/config.json")
		},
	},
	"prometheus": {
		ID:   "prometheus",
		Desc: "Prometheus metrics scraper",
		Source: Source{
			Kind:  "github",
			Repo:  "prometheus/prometheus",
			Asset: "prometheus-*",
		},
		BinPath: "/usr/local/bin/prometheus",
		// Upstream ships a single executable inside a tar.gz, not a bare binary.
		TarBinary: true,
		Setup: func(s *SSH, targets []string) error {
			if _, err := s.Run("mkdir -p /etc/quickmedia"); err != nil {
				return fmt.Errorf("mkdir config dir: %w", err)
			}
			return s.Upload("/etc/quickmedia/prometheus.yml", prometheusConfig(targets))
		},
		Unit: func(dataDir string) []byte {
			return []byte(fmt.Sprintf(`[Unit]
Description=Prometheus
After=network.target

[Service]
ExecStart=/usr/local/bin/prometheus --config.file=/etc/quickmedia/prometheus.yml --storage.tsdb.path=%s
Restart=always

[Install]
WantedBy=multi-user.target
`, dataDir+"/prometheus"))
		},
	},
	"grafana": {
		ID:   "grafana",
		Desc: "Grafana dashboards",
		Source: Source{
			Kind:  "url",
			URL:   "https://dl.grafana.com/oss/release/grafana-11.1.0.linux-amd64.tar.gz",
			Asset: "grafana-11.1.0.linux-amd64.tar.gz",
		},
		BinPath: "/opt/quickmedia/bin/grafana",
		// Grafana ships as a directory tree (bin/conf/public), so the archive is
		// unpacked on the remote host and the binary runs from there. Prometheus
		// and node_exporter are single binaries; quickmedia is bare too.
		Archive: true,
		Setup: func(s *SSH, _ []string) error {
			if _, err := s.Run("mkdir -p /etc/quickmedia/grafana/dashboards /etc/quickmedia/grafana/provisioning/dashboards"); err != nil {
				return fmt.Errorf("mkdir grafana dir: %w", err)
			}
			if err := s.Upload("/etc/quickmedia/grafana/grafana.ini", grafanaINI()); err != nil {
				return fmt.Errorf("grafana ini: %w", err)
			}
			if err := s.Upload("/etc/quickmedia/grafana/provisioning/dashboards/quickmedia.yaml", grafanaProvisioning("/etc/quickmedia/grafana/dashboards")); err != nil {
				return fmt.Errorf("grafana provider: %w", err)
			}
			return s.Upload("/etc/quickmedia/grafana/dashboards/quickmedia.json", grafanaDashboard())
		},
		Unit: func(_ string) []byte {
			return []byte(`[Unit]
Description=Grafana
After=network.target

[Service]
ExecStart=/opt/quickmedia/bin/grafana server --homepath=/opt/quickmedia --config=/etc/quickmedia/grafana/grafana.ini
Restart=always

[Install]
WantedBy=multi-user.target
`)
		},
	},
	"node_exporter": {
		ID:   "node_exporter",
		Desc: "Host metrics exporter",
		Source: Source{
			Kind:  "github",
			Repo:  "prometheus/node_exporter",
			Asset: "node_exporter-*",
		},
		BinPath: "/usr/local/bin/node_exporter",
		// Upstream ships a single executable inside a tar.gz, not a bare binary.
		TarBinary: true,
		Setup: func(_ *SSH, _ []string) error {
			return nil
		},
		Unit: func(_ string) []byte {
			return []byte(`[Unit]
Description=Node Exporter
After=network.target

[Service]
ExecStart=/usr/local/bin/node_exporter
Restart=always

[Install]
WantedBy=multi-user.target
`)
		},
	},
}

// defaultDataDir is where component state lives when a caller does not say.
func defaultDataDir() string {
	return "/var/lib/quickmedia"
}

// defaultServerConfig is the config.json a standalone "qm component install
// quickmedia" writes. It is deliberately minimal: the server falls back to its
// own defaults for everything not set here.
func defaultServerConfig() []byte {
	return []byte("{\"http_addr\": \":8080\", \"node_id\": \"node-a\"}\n")
}

// installComponentByID installs a single registered component onto a host. It
// is the "tiup install" step: fetch the binary for the platform, upload it,
// render config and the systemd unit, then start the service.
func installComponentByID(cfg ConnConfig, id string, opts installOptions) error {
	c, ok := componentRegistry[id]
	if !ok {
		return fmt.Errorf("unknown component %q; available: %s", id, availableComponents())
	}

	// The asset must match the remote host's platform, not the platform qm
	// happens to run on. Probe it over SSH before downloading anything.
	s, err := dial(cfg)
	if err != nil {
		return err
	}
	defer s.Close()

	goos, goarch, err := remotePlatform(s)
	if err != nil {
		return err
	}

	src := c.Source
	if opts.version != "" {
		src.Version = opts.version
	}
	if opts.asset != "" {
		src.Asset = opts.asset
	}

	// Resolve the asset URL first so a remote download (which fetches the file
	// on the target host, where egress is usually better) can use it if the
	// local machine cannot reach the release CDN.
	assetURL, err := resolveSourceURL(src, goos, goarch)
	if err != nil {
		return err
	}

	if _, err := s.Run(fmt.Sprintf("mkdir -p %s", quote(filepath.Dir(c.BinPath)))); err != nil {
		return fmt.Errorf("mkdir: %w", err)
	}

	// Prefer fetching the artifact on the remote host, which usually has better
	// egress to the release CDN than the machine running qm. If the remote has
	// no curl (or its egress is also blocked) fall back to a local fetch + scp.
	// The remote error is reported so a fallback is not silently taken.
	// TarBinary components fetch a tarball (not a bare executable) to a temp
	// archive and unpack it into BinPath.
	remotePath := c.BinPath
	if c.TarBinary {
		remotePath = c.BinPath + ".tar.gz"
	}
	remoteErr := downloadToRemote(s, assetURL, remotePath)
	if remoteErr == nil {
		fmt.Printf("downloaded %s on remote %s\n", id, cfg.Host)
		if c.TarBinary {
			if err := unpackTarBinaryRemote(s, remotePath, c.BinPath); err != nil {
				return fmt.Errorf("unpack %s: %w", id, err)
			}
		}
	} else {
		fmt.Printf("remote download failed (%v); falling back to local fetch\n", remoteErr)
		bin, err := fetchSource(src, goos, goarch, "")
		if err != nil {
			return fmt.Errorf("download %s: %w", id, err)
		}
		defer os.Remove(bin)

		if c.Archive {
			// The artifact is a tarball that unpacks a directory tree. Upload it,
			// unpack into BinPath's parent, and let the remote binary run in place.
			installDir := filepath.Dir(filepath.Dir(c.BinPath))
			if _, err := s.Run(fmt.Sprintf("mkdir -p %s", quote(installDir))); err != nil {
				return fmt.Errorf("mkdir install dir: %w", err)
			}
			archive := installDir + "/" + id + ".tar.gz"
			archiveBytes, err := os.ReadFile(bin)
			if err != nil {
				return fmt.Errorf("read archive: %w", err)
			}
			if err := s.Upload(archive, archiveBytes); err != nil {
				return fmt.Errorf("upload archive: %w", err)
			}
			if _, err := s.Run(fmt.Sprintf("tar -xzf %s -C %s --strip-components=1", quote(archive), quote(installDir))); err != nil {
				return fmt.Errorf("extract archive: %w", err)
			}
			if _, err := s.Run(fmt.Sprintf("rm -f %s", quote(archive))); err != nil {
				return fmt.Errorf("remove archive: %w", err)
			}
		} else {
			// Most upstream releases are single binaries; the executable is
			// extracted from the archive before upload. The bundled quickmedia
			// build is bare and used as-is.
			binBytes, err := resolveComponentBinary(bin, id)
			if err != nil {
				return err
			}
			if err := s.Upload(c.BinPath, binBytes); err != nil {
				return fmt.Errorf("upload binary: %w", err)
			}
			if _, err := s.Run(fmt.Sprintf("chmod +x %s", quote(c.BinPath))); err != nil {
				return fmt.Errorf("chmod: %w", err)
			}
		}
	}

	if c.Setup != nil {
		if err := c.Setup(s, opts.targets); err != nil {
			return fmt.Errorf("setup: %w", err)
		}
	}
	if c.Unit != nil {
		dataDir := opts.dataDir
		if dataDir == "" {
			dataDir = defaultDataDir()
		}
		if err := s.Upload("/etc/systemd/system/"+id+".service", c.Unit(dataDir)); err != nil {
			return fmt.Errorf("unit: %w", err)
		}
		if _, err := s.Run("systemctl daemon-reload && systemctl enable --now " + id); err != nil {
			return fmt.Errorf("enable: %w", err)
		}
	}
	fmt.Printf("installed %s on %s\n", id, cfg.Host)
	return nil
}

// unpackTarBinaryRemote unpacks a remote tar.gz that holds one executable named
// after the component and moves it to binPath. It mirrors resolveComponentBinary
// for the path where the artifact was fetched on the target host instead of
// being shipped over from the machine running qm, so both download routes end
// with the same binary in the same place.
//
// Upstream releases nest the binary inside a top-level directory that qm cannot
// predict in depth (node_exporter-1.10.1.linux-amd64/node_exporter), so the
// archive is unpacked whole and the executable is located by name with find,
// which tolerates any nesting depth.
func unpackTarBinaryRemote(s *SSH, archivePath, binPath string) error {
	extractDir := binPath + ".qm.x"
	binary := filepath.Base(binPath)
	cmd := fmt.Sprintf(
		`rm -rf %s && mkdir -p %s && tar -xzf %s -C %s && BIN=$(find %s -type f -name %s -print -quit) && test -n "$BIN" && chmod +x "$BIN" && mv -f "$BIN" %s && rm -rf %s %s`,
		quote(extractDir), quote(extractDir), quote(archivePath), quote(extractDir),
		quote(extractDir), quote(binary), quote(binPath),
		quote(extractDir), quote(archivePath),
	)
	if _, err := s.Run(cmd); err != nil {
		return fmt.Errorf("extract %s: %w", binary, err)
	}
	return nil
}

// availableComponents lists the registered component IDs, comma-separated.
func availableComponents() string {
	ids := make([]string, 0, len(componentRegistry))
	for id := range componentRegistry {
		ids = append(ids, id)
	}
	return joinComma(ids)
}

// resolveComponentBinary extracts the actual executable from a downloaded
// artifact. Upstream releases are tarballs that unpack a directory; the binary
// name follows the component ID. A bare file (the bundled quickmedia build)
// is returned unchanged.
func resolveComponentBinary(path, id string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// The quickmedia release asset is a bare binary, not a tarball.
	if id == "quickmedia" {
		return data, nil
	}
	return extractBinaryFromTarGz(data, id)
}
