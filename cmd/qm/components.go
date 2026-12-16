// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path"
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
	// Setup renders the extra files a component needs (config, provisioning),
	// using the resolved paths from ctx.
	Setup func(c *SSH, ctx *ComponentContext) error
	// Unit renders the systemd unit from ctx.
	Unit func(ctx *ComponentContext) []byte
}

// ComponentContext is the resolved, fully-defaulted description of one
// component install on one host. It is the qm analogue of tiup's per-component
// deployment context: the caller supplies only what it wants to change, and the
// rest falls back to the component's defaults. Setup and Unit never touch
// hardcoded paths; they read BinPath, ConfigDir and DataDir from here, which is
// what makes "install prometheus under /data/prom with its config in /data/etc"
// a real option instead of a string edit.
type ComponentContext struct {
	// Targets are the scrape targets a component needs to know about (the
	// quickmedia nodes for Prometheus).
	Targets []string
	// BinPath is where the component's executable lives.
	BinPath string
	// InstallDir is BinPath's parent, kept for components that unpack a tree.
	InstallDir string
	// ConfigDir is where the component's config files go.
	ConfigDir string
	// DataDir is where the component keeps its mutable state.
	DataDir string
	// Port is the listen port, zero when the component has none or the default
	// applies.
	Port int
	// Config is a caller-supplied replacement for the config qm would render.
	// Non-nil wins, which lets a topology file ship an operator's own scrape
	// config or ini instead of the generated one.
	Config []byte
}

// installOptions carries the overrides for one component install. Everything
// is optional: an empty Version takes the latest release, an empty Asset uses
// the component's default pattern, and an empty DataDir falls back to the
// per-component default.
type installOptions struct {
	targets    []string
	version    string
	asset      string
	dataDir    string
	configDir  string
	installDir string
	goos       string
	goarch     string
	// config, when set, replaces the config qm renders for the component.
	config []byte
	// port overrides the component's default listen port.
	port int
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
		Setup: func(s *SSH, ctx *ComponentContext) error {
			if _, err := s.Run(fmt.Sprintf("mkdir -p %s", quote(ctx.ConfigDir))); err != nil {
				return fmt.Errorf("mkdir config dir: %w", err)
			}
			return s.Upload(ctx.ConfigDir+"/config.json", defaultServerConfig())
		},
		Unit: func(ctx *ComponentContext) []byte {
			return systemdUnit(ctx.BinPath, ctx.ConfigDir+"/config.json")
		},
	},
	"qmconsole": {
		ID:   "qmconsole",
		Desc: "QuickMedia Web Control Platform (Vue 3 + Go)",
		Source: Source{
			Kind:  "github",
			Repo:  "yejinlei/quickmedia",
			Asset: "qmconsole-*",
		},
		BinPath: "/opt/quickmedia/qmconsole",
		Setup: func(s *SSH, ctx *ComponentContext) error {
			if _, err := s.Run(fmt.Sprintf("mkdir -p %s", quote(ctx.DataDir))); err != nil {
				return fmt.Errorf("mkdir data dir: %w", err)
			}
			return nil
		},
		Unit: func(ctx *ComponentContext) []byte {
			port := ctx.Port
			if port <= 0 {
				port = 8090
			}
			return []byte(fmt.Sprintf(`[Unit]
Description=QuickMedia Control Platform (qmconsole)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s -http :%d -db-driver sqlite -db-dsn %s/qmconsole.db
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
`, ctx.BinPath, port, ctx.DataDir))
		},
	},
	"qm-vision": {
		ID:   "qm-vision",
		Desc: "QuickMedia CV quality inspection & VLM inference worker",
		Source: Source{
			Kind:  "github",
			Repo:  "yejinlei/quickmedia",
			Asset: "qm-vision-*",
		},
		BinPath: "/opt/quickmedia/qm-vision",
		Setup: func(s *SSH, ctx *ComponentContext) error {
			return nil
		},
		Unit: func(ctx *ComponentContext) []byte {
			return []byte(fmt.Sprintf(`[Unit]
Description=QuickMedia Vision & VLM Worker (qm-vision)
After=network-online.target quickmedia.service

[Service]
Type=simple
ExecStart=%s -quickmedia http://127.0.0.1:8080 -paths live/cam1 -interval 5s
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
`, ctx.BinPath))
		},
	},
	"qm-mcp": {
		ID:   "qm-mcp",
		Desc: "QuickMedia multimodal MCP Server for AI Agents",
		Source: Source{
			Kind:  "github",
			Repo:  "yejinlei/quickmedia",
			Asset: "qm-mcp-*",
		},
		BinPath: "/opt/quickmedia/qm-mcp",
		Setup: func(s *SSH, ctx *ComponentContext) error {
			return nil
		},
		Unit: func(ctx *ComponentContext) []byte {
			return []byte(fmt.Sprintf(`[Unit]
Description=QuickMedia MCP Binary (stdio, invoked by AI Agent clients)
After=network-online.target

[Service]
Type=oneshot
ExecStart=/bin/true
RemainAfterExit=yes

[Install]
WantedBy=multi-user.target
`))
		},
	},
	"caddy": {
		ID:   "caddy",
		Desc: "Caddy automatic HTTPS/WSS reverse proxy gateway",
		Source: Source{
			Kind:  "github",
			Repo:  "caddyserver/caddy",
			Asset: "caddy_*.tar.gz",
		},
		BinPath:   "/usr/local/bin/caddy",
		TarBinary: true,
		Setup: func(s *SSH, ctx *ComponentContext) error {
			if _, err := s.Run(fmt.Sprintf("mkdir -p %s", quote(ctx.ConfigDir))); err != nil {
				return fmt.Errorf("mkdir config dir: %w", err)
			}
			cfg := ctx.Config
			if len(cfg) == 0 {
				port := ctx.Port
				if port <= 0 {
					port = 8443
				}
				cfg = []byte(fmt.Sprintf(`# Generated by qm: automatic HTTPS/WSS gateway for QuickMedia & qmconsole.
# Replace :%d with your domain (e.g. media.example.com) and remove "tls internal"
# to enable automatic Let's Encrypt certificates on ports 80/443.
:%d {
	tls internal
	handle /api/* {
		reverse_proxy 127.0.0.1:8090
	}
	handle /live/* {
		reverse_proxy 127.0.0.1:8080
	}
	handle /dash/* {
		reverse_proxy 127.0.0.1:8080
	}
	handle /ts/* {
		reverse_proxy 127.0.0.1:8080
	}
	handle /whip* {
		reverse_proxy 127.0.0.1:8080
	}
	handle /whep* {
		reverse_proxy 127.0.0.1:8080
	}
	handle /vod/* {
		reverse_proxy 127.0.0.1:8080
	}
	handle {
		reverse_proxy 127.0.0.1:8090
	}
}
`, port, port))
			}
			return s.Upload(ctx.ConfigDir+"/Caddyfile", cfg)
		},
		Unit: func(ctx *ComponentContext) []byte {
			return []byte(fmt.Sprintf(`[Unit]
Description=Caddy HTTPS/WSS Gateway (managed by qm)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s run --environ --config %s/Caddyfile
ExecReload=%s reload --config %s/Caddyfile --force
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
`, ctx.BinPath, ctx.ConfigDir, ctx.BinPath, ctx.ConfigDir))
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
		Setup: func(s *SSH, ctx *ComponentContext) error {
			if _, err := s.Run(fmt.Sprintf("mkdir -p %s", quote(ctx.ConfigDir))); err != nil {
				return fmt.Errorf("mkdir config dir: %w", err)
			}
			cfg := ctx.Config
			if cfg == nil {
				cfg = prometheusConfig(ctx.Targets)
			}
			return s.Upload(ctx.ConfigDir+"/prometheus.yml", cfg)
		},
		Unit: func(ctx *ComponentContext) []byte {
			return []byte(fmt.Sprintf(`[Unit]
Description=Prometheus
After=network.target

[Service]
ExecStart=%s --config.file=%s/prometheus.yml --storage.tsdb.path=%s
Restart=always

[Install]
WantedBy=multi-user.target
`, ctx.BinPath, ctx.ConfigDir, ctx.DataDir+"/prometheus"))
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
		Setup: func(s *SSH, ctx *ComponentContext) error {
			provDir := ctx.ConfigDir + "/provisioning/dashboards"
			if _, err := s.Run(fmt.Sprintf("mkdir -p %s %s", quote(ctx.ConfigDir+"/dashboards"), quote(provDir))); err != nil {
				return fmt.Errorf("mkdir grafana dir: %w", err)
			}
			cfg := ctx.Config
			if cfg == nil {
				cfg = grafanaINI(ctx.DataDir, ctx.ConfigDir, ctx.Port)
			}
			if err := s.Upload(ctx.ConfigDir+"/grafana.ini", cfg); err != nil {
				return fmt.Errorf("grafana ini: %w", err)
			}
			if err := s.Upload(provDir+"/quickmedia.yaml", grafanaProvisioning(ctx.ConfigDir+"/dashboards")); err != nil {
				return fmt.Errorf("grafana provider: %w", err)
			}
			return s.Upload(ctx.ConfigDir+"/dashboards/quickmedia.json", grafanaDashboard())
		},
		Unit: func(ctx *ComponentContext) []byte {
			// Grafana needs a homepath for its bundled conf/public trees, which
			// is the directory the archive unpacks into.
			home := path.Dir(path.Dir(ctx.BinPath))
			return []byte(fmt.Sprintf(`[Unit]
Description=Grafana
After=network.target

[Service]
ExecStart=%s server --homepath=%s --config=%s/grafana.ini
Restart=always

[Install]
WantedBy=multi-user.target
`, ctx.BinPath, home, ctx.ConfigDir))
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
		Setup: func(_ *SSH, _ *ComponentContext) error {
			return nil
		},
		Unit: func(ctx *ComponentContext) []byte {
			return []byte(fmt.Sprintf(`[Unit]
Description=Node Exporter
After=network.target

[Service]
ExecStart=%s
Restart=always

[Install]
WantedBy=multi-user.target
`, ctx.BinPath))
		},
	},
}

// defaultDataDir is where component state lives when a caller does not say.
func defaultDataDir() string {
	return "/var/lib/quickmedia"
}

// defaultConfigDir is where component config files live when a caller does not
// say. It matches the config.json path the media server expects by default.
func defaultConfigDir() string {
	return "/etc/quickmedia"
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

	// Build the resolved install context. A caller (CLI flag or topology file)
	// can move any component's install dir, config dir or data dir, and override
	// its config and port; the defaults here keep the common case unchanged.
	ctx := &ComponentContext{
		Targets:    opts.targets,
		BinPath:    c.BinPath,
		InstallDir: path.Dir(c.BinPath),
		ConfigDir:  defaultConfigDir(),
		DataDir:    defaultDataDir(),
		Port:       opts.port,
		Config:     opts.config,
	}
	if opts.installDir != "" {
		ctx.InstallDir = opts.installDir
		ctx.BinPath = path.Join(opts.installDir, path.Base(c.BinPath))
	}
	if opts.configDir != "" {
		ctx.ConfigDir = opts.configDir
	}
	if opts.dataDir != "" {
		ctx.DataDir = opts.dataDir
	}

	if _, err := s.Run(fmt.Sprintf("mkdir -p %s", quote(ctx.InstallDir))); err != nil {
		return fmt.Errorf("mkdir: %w", err)
	}

	// Prefer fetching the artifact on the remote host, which usually has better
	// egress to the release CDN than the machine running qm. If the remote has
	// no curl (or its egress is also blocked) fall back to a local fetch + scp.
	// The remote error is reported so a fallback is not silently taken.
	// TarBinary components fetch a tarball (not a bare executable) to a temp
	// archive and unpack it into BinPath.
	remotePath := ctx.BinPath
	if c.TarBinary {
		remotePath = ctx.BinPath + ".tar.gz"
	}
	remoteErr := downloadToRemote(s, assetURL, remotePath)
	if remoteErr == nil {
		fmt.Printf("downloaded %s on remote %s\n", id, cfg.Host)
		if c.TarBinary {
			if err := unpackTarBinaryRemote(s, remotePath, ctx.BinPath); err != nil {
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
			installDir := ctx.InstallDir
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
			if err := s.Upload(ctx.BinPath, binBytes); err != nil {
				return fmt.Errorf("upload binary: %w", err)
			}
			if _, err := s.Run(fmt.Sprintf("chmod +x %s", quote(ctx.BinPath))); err != nil {
				return fmt.Errorf("chmod: %w", err)
			}
		}
	}

	if c.Setup != nil {
		if err := c.Setup(s, ctx); err != nil {
			return fmt.Errorf("setup: %w", err)
		}
	}
	if c.Unit != nil {
		if err := s.Upload("/etc/systemd/system/"+id+".service", c.Unit(ctx)); err != nil {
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
	binary := path.Base(binPath)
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
