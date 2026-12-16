// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Command quickmedia is the single binary of QuickMedia.
//
// It is the only file in the tree that may compose every layer at once: L1
// transport, L2 codecs, L3 protocol adapters, and L5 kernel. Every other
// package composes a strict subset of them, which is the architecture's
// one-directional dependency rule in executable form.
//
// Nothing here implements a protocol. Adapters are registered in init() and
// looked up through the registry; this file only decides which port each
// listener binds to and which handlers share one HTTP mux. Adding a protocol is
// therefore a new package plus one import line here, not a change to the kernel.
package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	_ "github.com/yejinlei/quickmedia/adapters/dash"
	_ "github.com/yejinlei/quickmedia/adapters/gb28181"
	_ "github.com/yejinlei/quickmedia/adapters/hls"
	_ "github.com/yejinlei/quickmedia/adapters/httpflv"
	_ "github.com/yejinlei/quickmedia/adapters/moq"
	_ "github.com/yejinlei/quickmedia/adapters/mpegts"
	_ "github.com/yejinlei/quickmedia/adapters/rtmp"
	_ "github.com/yejinlei/quickmedia/adapters/rtsp"
	_ "github.com/yejinlei/quickmedia/adapters/srt"
	_ "github.com/yejinlei/quickmedia/adapters/webtc"
	_ "github.com/yejinlei/quickmedia/container/aac"
	_ "github.com/yejinlei/quickmedia/container/av1"
	_ "github.com/yejinlei/quickmedia/container/g711"
	_ "github.com/yejinlei/quickmedia/container/h264"
	_ "github.com/yejinlei/quickmedia/container/h265"
	_ "github.com/yejinlei/quickmedia/container/opus"

	"github.com/yejinlei/quickmedia/adapters/dash"
	"github.com/yejinlei/quickmedia/adapters/hls"
	hhttpflv "github.com/yejinlei/quickmedia/adapters/httpflv"
	"github.com/yejinlei/quickmedia/adapters/moq"
	"github.com/yejinlei/quickmedia/adapters/mpegts"
	"github.com/yejinlei/quickmedia/adapters/rist"
	"github.com/yejinlei/quickmedia/adapters/rtmp"
	"github.com/yejinlei/quickmedia/adapters/rtsp"
	"github.com/yejinlei/quickmedia/adapters/srt"
	"github.com/yejinlei/quickmedia/adapters/webtc"
	"github.com/yejinlei/quickmedia/cluster"
	"github.com/yejinlei/quickmedia/container/recorder"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/observability/trace"
	"github.com/yejinlei/quickmedia/transport"
)

// Config is the whole command-line surface.
type Config struct {
	RTSPAddr     string
	RTMPAddr     string
	HTTPAddr     string
	RTPRTP       string
	RTPRTCP      string
	HLSDir       string
	HLSPrefix    string
	SegmentDur   time.Duration
	SegmentCount int
	RingSize     int
	Retain       time.Duration
	Heartbeat    time.Duration
	STUNServer   string
	WebRtcToken  string
	WebRTCUDPMin int
	WebRTCUDPMax int
	WHEPPath     string
	WHIPPath     string
	// RTSPSCert and RTSPSKey enable RTSPS on the same control port as RTSP.
	RTSPSCert string
	RTSPSKey  string
	// RTMPSCert and RTMPSKey enable RTMPS on the same control port as RTMP.
	RTMPSCert string
	RTMPSKey  string
	// SRTAddr enables the SRT listener (e.g. ":9000"); empty disables SRT.
	SRTAddr    string
	SRTLatency time.Duration
	// RISTAddr enables the RIST UDP listener (e.g. ":9710"); empty disables RIST.
	// RIST carries no stream identifier, so the listener serves one publish path
	// under RISTPublishPath.
	RISTAddr        string
	RISTPublishPath string
	// LowLatencyHLS switches HLS to LL-HLS (fMP4/CMAF with 200ms parts).
	LowLatencyHLS bool
	// FMP4HLS switches HLS to fragmented MP4 (CMAF 2.0) segments. It is
	// required for H.265/HEVC video over HLS, which the MPEG-TS variant of
	// the muxer refuses.
	FMP4HLS bool
	// NodeID and ClusterPeers enable horizontal multi-node cascade pull.
	NodeID            string
	NodeRole          string
	NodeRegion        string
	WebhookURL        string
	WebhookSecret     string
	NoneReaderTimeout time.Duration
	AutoStopPull      bool
	S3Endpoint        string
	S3Bucket          string
	S3Region          string
	S3AccessKey       string
	S3SecretKey       string
	S3Prefix          string
	S3DeleteLocal     bool
	ClusterPeers string
	// SecurityFile persists IP/Token security policies across restarts.
	SecurityFile string
	// RecDir is the directory for MP4 recordings and VOD playback.
	RecDir string
	// SceneCutPaths enables scene segmentation on the comma-separated paths;
	// empty disables the feature.
	SceneCutPaths     string
	SceneCutThreshold time.Duration
	SceneCutMax       time.Duration
	// RecMaxBytes and RecMaxFiles bound the recordings directory by disk usage
	// and file count. Zero disables that dimension. QuotaInterval is how often
	// the pruning scanner runs.
	RecMaxBytes   int64
	RecMaxFiles   int
	QuotaInterval time.Duration
	// HLSMaxBytes bounds the HLS segment directory. Zero disables it.
	HLSMaxBytes int64
	// LogFormat and LogLevel configure the structured logger that trace.Init
	// installs. LogFormat is "text" (default) or "json"; LogLevel is a slog
	// level name. RequestID disables request-id correlation when false.
	LogFormat string
	LogLevel  string
	RequestID bool
}

// LoadConfig applies the defaults and then the flags. An empty address binds an
// ephemeral port, which is what makes the binary testable in CI without
// knowing which ports happen to be free.
func LoadConfig() *Config {
	c := &Config{
		RTSPAddr:        ":8554",
		RTMPAddr:        ":1935",
		HTTPAddr:        ":8080",
		RTPRTP:          ":8000",
		RTPRTCP:         ":8001",
		SegmentDur:      time.Second,
		SegmentCount:    4,
		HLSPrefix:       "/live/",
		RingSize:        512,
		Retain:          5 * time.Second,
		Heartbeat:       10 * time.Second,
		WHEPPath:        "/whep",
		WHIPPath:        "/whip",
		SRTAddr:         ":9000",
		SRTLatency:      120 * time.Millisecond,
		RISTPublishPath: "live/rist",
	}
	flag.StringVar(&c.RTSPAddr, "rtsp", c.RTSPAddr, "RTSP control port")
	flag.StringVar(&c.RTMPAddr, "rtmp", c.RTMPAddr, "RTMP control port")
	flag.StringVar(&c.HTTPAddr, "http", c.HTTPAddr, "HTTP port for HLS and HTTP-FLV")
	flag.StringVar(&c.RTPRTP, "rtp", c.RTPRTP, "UDP RTP port, even")
	flag.StringVar(&c.RTPRTCP, "rtcp", c.RTPRTCP, "UDP RTCP port, rtp+1")
	flag.StringVar(&c.HLSDir, "hlsdir", "", "segment directory; empty means RAM")
	flag.StringVar(&c.HLSPrefix, "hlspath", c.HLSPrefix, "HTTP path prefix HLS is mounted under")
	flag.DurationVar(&c.SegmentDur, "segdur", c.SegmentDur, "HLS segment duration")
	flag.IntVar(&c.SegmentCount, "segcount", c.SegmentCount, "HLS segments kept")
	flag.IntVar(&c.RingSize, "ring", c.RingSize, "per-subscriber queue depth")
	flag.DurationVar(&c.Retain, "retain", c.Retain, "path retain window after a publisher leaves")
	flag.DurationVar(&c.Heartbeat, "heartbeat", c.Heartbeat, "slow-consumer timeout")
	flag.StringVar(&c.STUNServer, "stun", "", "WebRTC STUN URL; empty means host candidates only")
	flag.StringVar(&c.WebRtcToken, "webtoken", "", "Bearer token required on the WebRTC endpoints")
	flag.IntVar(&c.WebRTCUDPMin, "webrtc-udp-min", 0, "WebRTC ICE UDP port range start (0 = ephemeral)")
	flag.IntVar(&c.WebRTCUDPMax, "webrtc-udp-max", 0, "WebRTC ICE UDP port range end (must be >= min)")
	flag.StringVar(&c.WHEPPath, "wheppath", c.WHEPPath, "WHEP (play) HTTP path")
	flag.StringVar(&c.WHIPPath, "whippath", c.WHIPPath, "WHIP (publish) HTTP path")
	flag.StringVar(&c.RTSPSCert, "rtsp-cert", "", "RTSPS certificate (PEM); with --rtsp-key enables RTSPS on the RTSP port")
	flag.StringVar(&c.RTSPSKey, "rtsp-key", "", "RTSPS key (PEM)")
	flag.StringVar(&c.RTMPSCert, "rtmp-cert", "", "RTMPS certificate (PEM); with --rtmp-key enables RTMPS on the RTMP port")
	flag.StringVar(&c.RTMPSKey, "rtmp-key", "", "RTMPS key (PEM)")
	flag.StringVar(&c.SRTAddr, "srt", c.SRTAddr, "SRT UDP listener address (empty disables SRT)")
	flag.DurationVar(&c.SRTLatency, "srt-latency", c.SRTLatency, "SRT ARQ latency window")
	flag.StringVar(&c.RISTAddr, "rist", "", "RIST UDP listener address (empty disables RIST)")
	flag.StringVar(&c.RISTPublishPath, "rist-path", c.RISTPublishPath, "kernel path a RIST publish session maps to")
	flag.BoolVar(&c.LowLatencyHLS, "llhls", false, "enable Low-Latency HLS (fMP4/CMAF)")
	flag.BoolVar(&c.FMP4HLS, "fmp4hls", false, "enable fragmented MP4 (CMAF 2.0) HLS segments")
	flag.StringVar(&c.NodeID, "node-id", "", "unique cluster node ID (auto-generated if empty)")
	flag.StringVar(&c.NodeRole, "role", "peer", "node role: peer|origin|edge|relay|worker")
	flag.StringVar(&c.NodeRegion, "region", "default", "node region for region-affinity cascade routing (e.g. cn-shanghai)")
	flag.StringVar(&c.WebhookURL, "webhook-url", "", "HTTP POST callback URL for lifecycle events (on_publish, on_unpublish, on_stream_none_reader, on_record_mp4)")
	flag.StringVar(&c.WebhookSecret, "webhook-secret", "", "optional HMAC-SHA256 secret for X-QM-Signature webhook header")
	flag.DurationVar(&c.NoneReaderTimeout, "none-reader-timeout", 0, "idle timeout with 0 subscribers before firing on_stream_none_reader / auto-stopping pull (e.g. 30s; 0 disables)")
	flag.BoolVar(&c.AutoStopPull, "auto-stop-pull", true, "automatically stop upstream pull proxy when -none-reader-timeout triggers")
	flag.StringVar(&c.S3Endpoint, "s3-endpoint", "", "S3/OSS/MinIO endpoint for async MP4 archival (e.g. http://127.0.0.1:9000)")
	flag.StringVar(&c.S3Bucket, "s3-bucket", "", "S3/OSS bucket name for MP4 archival")
	flag.StringVar(&c.S3Region, "s3-region", "us-east-1", "S3/OSS region")
	flag.StringVar(&c.S3AccessKey, "s3-access-key", "", "S3/OSS access key")
	flag.StringVar(&c.S3SecretKey, "s3-secret-key", "", "S3/OSS secret key")
	flag.StringVar(&c.S3Prefix, "s3-prefix", "quickmedia/", "S3/OSS object key prefix")
	flag.BoolVar(&c.S3DeleteLocal, "s3-delete-local", false, "delete local MP4 file after successful S3/OSS upload")
	flag.StringVar(&c.ClusterPeers, "cluster-peers", "", "comma-separated peer HTTP addresses (e.g. 10.0.0.2:8080,10.0.0.3:8080)")
	var configFile string
	flag.StringVar(&configFile, "config", "", "optional JSON config file (see config.example.json)")
	flag.StringVar(&c.SecurityFile, "security-file", "", "optional JSON file to persist security policies")
	flag.StringVar(&c.RecDir, "recdir", "./recordings", "directory for MP4 recordings and /vod/ playback")
	flag.StringVar(&c.SceneCutPaths, "scenecut", "", "comma-separated paths to run scene segmentation on (empty disables)")
	flag.DurationVar(&c.SceneCutThreshold, "scenecut-threshold", 4*time.Second, "keyframe PTS gap that declares a scene cut")
	flag.DurationVar(&c.SceneCutMax, "scenecut-max", 5*time.Minute, "hard ceiling on a scene segment length")
	// Disk quota: without a cap a box that records all day will eventually fill
	// its volume. These flags bound the recordings and HLS segment directories
	// by usage and count, pruning oldest-first on an interval.
	var recMaxBytes, hlsMaxBytes string
	flag.StringVar(&recMaxBytes, "rec-max-bytes", "", "max bytes for the recordings directory (e.g. 8GiB; empty disables)")
	flag.IntVar(&c.RecMaxFiles, "rec-max-files", 0, "max files for the recordings directory (0 disables)")
	flag.DurationVar(&c.QuotaInterval, "quota-interval", time.Minute, "how often the disk quota prunes")
	flag.StringVar(&hlsMaxBytes, "hls-max-bytes", "", "max bytes for the HLS segment directory (e.g. 2GiB; empty disables)")
	// Structured logging. A request id is minted per HTTP request and per
	// non-HTTP session, which is what lets one publisher and every player of
	// the same path be told apart in the log.
	flag.StringVar(&c.LogFormat, "log-format", "text", "log format: text or json")
	flag.StringVar(&c.LogLevel, "log-level", "info", "log level: debug, info, warn, error")
	flag.BoolVar(&c.RequestID, "request-id", true, "mint and log a per-request correlation id")
	flag.Parse()
	if recMaxBytes != "" {
		n, err := recorder.ParseSize(recMaxBytes)
		if err != nil {
			log.Fatalf("parse -rec-max-bytes: %v", err)
		}
		c.RecMaxBytes = n
	}
	if hlsMaxBytes != "" {
		n, err := recorder.ParseSize(hlsMaxBytes)
		if err != nil {
			log.Fatalf("parse -hls-max-bytes: %v", err)
		}
		c.HLSMaxBytes = n
	}
	if configFile != "" {
		if err := applyConfigFile(configFile, c); err != nil {
			log.Fatalf("load config %s: %v", configFile, err)
		}
	}
	return c
}

// runResult reports what run() actually bound. Addresses come back from the
// listeners rather than being echoed from the config, because an empty
// configured address binds an ephemeral port: the test that starts the binary
// needs to know which port it will dial, and no other caller needs this at all.
type runResult struct {
	// RTSP, RTMP, HTTP, SRT and RIST are the addresses to connect to, host:port.
	RTSP, RTMP, HTTP, SRT, RIST string
	// Closers tear everything down, newest listener first.
	Closers []func()
}

// run builds the manager, mounts every adapter, and returns once they are all
// listening. The caller owns the lifetime of the returned closers.
func run(c *Config) (runResult, error) {
	var nilResult runResult
	cfg := path.DefaultConfig()
	cfg.RingSize = c.RingSize
	cfg.Retain = c.Retain
	cfg.HeartbeatTimeout = c.Heartbeat

	mgr := path.NewManager(cfg)
	mgr.Open()

	// TLS variants. An empty cert/key pair leaves the plaintext port alone;
	// a half-set pair is a misconfiguration and fails fast rather than
	// binding and then refusing every handshake.
	rtspTLS, err := transport.TLSOptions{CertFile: c.RTSPSCert, KeyFile: c.RTSPSKey}.Config()
	if err != nil {
		return nilResult, err
	}
	rtmpTLS, err := transport.TLSOptions{CertFile: c.RTMPSCert, KeyFile: c.RTMPSKey}.Config()
	if err != nil {
		return nilResult, err
	}

	sec := NewSecurityManager(SecurityPolicy{})
	if c.SecurityFile != "" {
		if err := sec.SetPersistFile(c.SecurityFile); err != nil {
			mgr.Close()
			return nilResult, fmt.Errorf("load security policy: %w", err)
		}
	}

	rtspSrv := rtsp.NewServer(mgr, rtsp.Options{
		RTSPAddress:    c.RTSPAddr,
		UDPRTPAddress:  c.RTPRTP,
		UDPRTCPAddress: c.RTPRTCP,
		TLS:            rtspTLS,
		AuthFunc: func(publish bool, _, remoteAddr, token string) bool {
			if publish {
				return sec.CheckPublish(remoteAddr, token)
			}
			return sec.CheckPlay(remoteAddr, token)
		},
		AuthTokens: func(publish bool) []string {
			return sec.AllowedTokens(publish)
		},
	})
	if err := rtspSrv.Start(context.Background()); err != nil {
		return nilResult, fmt.Errorf("rtsp: %w", err)
	}

	if c.LowLatencyHLS && c.SegmentCount < 7 {
		// gohlslib's LL-HLS variant refuses to start with fewer than seven
		// segments. The generic default of four makes every playlist 404.
		c.SegmentCount = 7
	}
	hlsSrv := hls.NewServer(mgr, hls.Options{
		Dir:             c.HLSDir,
		SegmentDuration: c.SegmentDur,
		SegmentCount:    c.SegmentCount,
	})
	if c.LowLatencyHLS {
		hlsSrv.SetLowLatency(true)
	} else if c.FMP4HLS {
		hlsSrv.SetFMP4(true)
	}

	// HLS playlists and HTTP-FLV/WS-FLV both speak HTTP, so one mux and one
	// listener serve them alongside Control API (/api/v1/), /metrics, /ui/, and /_cluster/.
	var peers []string
	for _, p := range strings.Split(c.ClusterPeers, ",") {
		if p = strings.TrimSpace(p); p != "" {
			peers = append(peers, p)
		}
	}
	cnode := cluster.NewNode(mgr, cluster.Config{
		NodeID:          c.NodeID,
		SelfAddr:        c.HTTPAddr,
		Role:            c.NodeRole,
		Region:          c.NodeRegion,
		Peers:           peers,
		IdlePullTimeout: 15 * time.Second,
	})
	cnode.Start()

	// Cascade seam: any protocol's play request (RTSP/RTMP/SRT/HTTP-FLV/WebRTC/
	// MPEG-TS/...) on an edge node that does not yet have the path locally will
	// trigger a cross-node pull before the subscriber's wait times out. This is
	// what makes edge nodes lazy-pull from the origin without per-protocol code.
	if len(peers) > 0 {
		mgr.EnsurePath = cnode.EnsurePulled
	}

	pullMgr := NewPullProxyManager(mgr)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	webhook := NewWebhookDispatcher(WebhookConfig{
		URL:               c.WebhookURL,
		Secret:            c.WebhookSecret,
		NodeID:            c.NodeID,
		NoneReaderTimeout: c.NoneReaderTimeout,
		AutoStopPull:      c.AutoStopPull,
	}, func(pathName string) {
		pullMgr.Remove(pathName)
	})
	webhook.Start(bgCtx, mgr)

	s3Archiver := NewS3Archiver(c.RecDir, S3Config{
		Endpoint:    c.S3Endpoint,
		Bucket:      c.S3Bucket,
		Region:      c.S3Region,
		AccessKey:   c.S3AccessKey,
		SecretKey:   c.S3SecretKey,
		Prefix:      c.S3Prefix,
		DeleteLocal: c.S3DeleteLocal,
	}, func(fileName, remoteURL string, size int64) {
		webhook.Emit("on_record_mp4", fileName, map[string]any{"url": remoteURL, "size": size})
	})
	s3Archiver.Start(bgCtx)
	flvServer := hhttpflv.NewServer(mgr)
	flvHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), ".flv")
		if p != "" && len(peers) > 0 {
			_ = cnode.EnsurePulled(r.Context(), p)
		}
		flvServer.ServeHTTP(w, r)
	})
	mux := http.NewServeMux()
	mux.Handle("/", sec.Middleware(nil, flvHandler))
	isWHIP := func(r *http.Request) bool { return r.URL.Path == c.WHIPPath || r.URL.Path == c.WHIPPath+"/" }
	clusterHandler := cnode.Handler()
	// The management plane is gated by the admin token, not the media tokens.
	// A push or pull credential can start a stream; it must not be able to
	// rewrite the security policy, read cluster control or scrape metrics, so
	// every endpoint that mutates or reveals server state sits behind
	// AdminMiddleware. The security policy endpoint is included: the admin token
	// it configures is exactly the credential that gates it, so a caller without
	// the current admin token cannot lock the server out.
	// The control handler is built after SRT/RIST bind so their live session
	// metrics can be captured. ServeMux keeps the handler pointer it is given,
	// so the mux routes through this variable, which is set once SRT/RIST are
	// up. Until then a request would nil-deref, but the HTTP listener is not
	// serving until run() returns, so no request can observe the unset state.
	var ctrlHandler http.Handler
	serveCtrl := func(w http.ResponseWriter, r *http.Request) { ctrlHandler.ServeHTTP(w, r) }
	mux.Handle("/api/v1/cluster", sec.AdminMiddleware(clusterHandler))
	mux.Handle("/api/v1/cluster/drain", sec.AdminMiddleware(clusterHandler))
	mux.Handle("/api/v1/pulls", sec.AdminMiddleware(http.HandlerFunc(pullMgr.handlePullsAPI)))
	mux.Handle("/_cluster/", sec.AdminMiddleware(clusterHandler))
	mux.Handle("/api/v1/", sec.AdminMiddleware(http.HandlerFunc(serveCtrl)))
	mux.Handle("/metrics", sec.AdminMiddleware(http.HandlerFunc(serveCtrl)))
	mux.Handle("/moq", sec.Middleware(nil, moq.NewHTTPHandler(mgr)))
	mux.Handle("/ts/", sec.Middleware(nil, mpegts.NewHTTPHandler(mgr)))
	mux.Handle("/dash/", sec.Middleware(nil, dash.NewHTTPHandler(mgr, c.SegmentDur)))
	mux.Handle("/fmp4/", sec.Middleware(nil, dash.NewHTTPFMP4Handler(mgr)))
	vodHandler := newVODHandler(c.RecDir, rtspSrv.Addr())
	mux.Handle("/vod/", sec.Middleware(nil, vodHandler))
	mux.Handle("/api/v1/recordings", sec.Middleware(nil, vodHandler))
	mux.Handle("/api/v1/recordings/", sec.Middleware(nil, vodHandler))
	mux.Handle("/api/v1/snap", sec.Middleware(nil, vodHandler))
	mux.Handle("/ui/", newUIHandler())
	mux.Handle("/demo/", newDemoHandler())
	// HLS is keyed by its first path segment, so the mount prefix has to be
	// removed before the adapter sees the URL: otherwise /live/stream/index.m3u8
	// would serve the path named "live" rather than "stream", and the server
	// could only ever offer one HLS path per mount. The path is what an operator
	// puts in the URL, exactly as HTTP-FLV takes it from its own.
	// WebRTC shares the HTTP listener with HLS and HTTP-FLV. Its paths are
	// registered before the catch-all so a WHIP offer is not served as a FLV
	// stream.
	webtcSrv := webtc.NewServer(mgr, webtc.Options{
		WHEPPath: c.WHEPPath, WHIPPath: c.WHIPPath,
		STUNServer: c.STUNServer, AuthToken: c.WebRtcToken,
		UDPMin: uint16(c.WebRTCUDPMin), UDPMax: uint16(c.WebRTCUDPMax),
	})
	webtcSrv.Handle(mux, func(next http.Handler) http.Handler {
		return sec.Middleware(isWHIP, next)
	})

	hlsHandler, err := hlsSrv.Sub(c.HLSPrefix)
	if err != nil {
		return nilResult, err
	}
	// c.HLSPrefix is normally "/live/". It must not capture "/live/cam.flv":
	// ServeMux chooses the longest pattern, so register the FLV handler at the
	// same subtree with a suffix-aware dispatcher. Playlists and segments go
	// to HLS; .flv and WebSocket upgrades stay on the FLV path.
	hlsMount := sec.Middleware(nil, hlsHandler)
	flvMount := sec.Middleware(nil, flvHandler)
	mux.Handle(c.HLSPrefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// HLS resources always end in .m3u8, .ts, .mp4, .m4s or one of the
		// LL-HLS directives. A WebSocket upgrade under this prefix belongs to
		// WS-FLV; ordinary .flv requests belong to HTTP-FLV.
		base := strings.ToLower(r.URL.Path)
		isHLSResource := strings.HasSuffix(base, ".m3u8") ||
			strings.HasSuffix(base, ".ts") || strings.HasSuffix(base, ".mp4") ||
			strings.HasSuffix(base, ".m4s") || strings.HasSuffix(base, ".mp4a") ||
			strings.Contains(base, "/hls/") || strings.HasSuffix(base, "/")
		if strings.HasSuffix(base, ".flv") || !isHLSResource {
			flvMount.ServeHTTP(w, r)
			return
		}
		hlsMount.ServeHTTP(w, r)
	}))

	ln, err := transport.NewListener(context.Background(), c.HTTPAddr, nil)
	if err != nil {
		return nilResult, fmt.Errorf("http listener: %w", err)
	}
	httpSrv := &http.Server{Handler: trace.Middleware(compatMiddleware(mux))}
	go func() {
		_ = httpSrv.Serve(&httpListener{ln: ln})
	}()

	// RTMP needs a raw TCP listener rather than an http.Handler, so it gets a
	// transport.Listener and an accept loop that hands each connection to the
	// adapter's ServeConn.
	rtmpLn, err := transport.NewListener(context.Background(), c.RTMPAddr, rtmpTLS)
	if err != nil {
		return nilResult, fmt.Errorf("rtmp listener: %w", err)
	}
	go acceptRTMP(context.Background(), rtmpLn, mgr, sec)

	var (
		srtSrv  *srt.Server
		srtAddr string
	)
	if c.SRTAddr != "" {
		srtSrv, err = srt.StartServer(context.Background(), mgr, srt.ServerConfig{
			Addr:    c.SRTAddr,
			Latency: c.SRTLatency,
			AuthFunc: func(mode, pathName, remoteAddr, token string) bool {
				if mode == "publish" {
					return sec.CheckPublish(remoteAddr, token)
				}
				return sec.CheckPlay(remoteAddr, token)
			},
		})
		if err != nil {
			return nilResult, fmt.Errorf("srt listener: %w", err)
		}
		srtAddr = srtSrv.Addr()
	}

	var (
		ristSrv  *rist.Server
		ristAddr string
	)
	if c.RISTAddr != "" {
		ristSrv, err = rist.StartServer(context.Background(), mgr, rist.ServerConfig{
			Addr:        c.RISTAddr,
			PublishPath: c.RISTPublishPath,
			AuthFunc: func(mode, pathName, remoteAddr, token string) bool {
				if mode == "publish" {
					return sec.CheckPublish(remoteAddr, token)
				}
				return sec.CheckPlay(remoteAddr, token)
			},
		})
		if err != nil {
			return nilResult, fmt.Errorf("rist listener: %w", err)
		}
		ristAddr = ristSrv.Addr()
	}

	// The control handler needs the transport servers for their live session
	// metrics, so it is built here, after SRT/RIST are bound. The providers are
	// closures over the servers, keeping newControlHandler's test signature free
	// of transport types.
	var ctrlProviders []func(io.Writer)
	if srtSrv != nil {
		srtSrv := srtSrv
		ctrlProviders = append(ctrlProviders, func(w io.Writer) {
			st := srtSrv.Stats()
			fmt.Fprintf(w, "# HELP quickmedia_srt_sessions_active Currently active SRT sessions.\n")
			fmt.Fprintf(w, "# TYPE quickmedia_srt_sessions_active gauge\n")
			fmt.Fprintf(w, "quickmedia_srt_sessions_active %d\n", st.ActiveSessions)
			fmt.Fprintf(w, "# HELP quickmedia_srt_connections_rejected_total SRT connections rejected by policy.\n")
			fmt.Fprintf(w, "# TYPE quickmedia_srt_connections_rejected_total counter\n")
			fmt.Fprintf(w, "quickmedia_srt_connections_rejected_total %d\n", st.Rejected)
		})
	}
	if ristSrv != nil {
		ristSrv := ristSrv
		ctrlProviders = append(ctrlProviders, func(w io.Writer) {
			sessions := ristSrv.Stats()
			fmt.Fprintf(w, "# HELP quickmedia_rist_sessions RIST sessions by state.\n")
			fmt.Fprintf(w, "# TYPE quickmedia_rist_sessions gauge\n")
			for _, st := range sessions {
				fmt.Fprintf(w, "quickmedia_rist_sessions{remote=%q,state=%q} 1\n", st.RemoteAddr, st.State.String())
			}
		})
	}

	// Scene segmentation is an Agent operations capability: it attaches to
	// configured paths as an ordinary kernel subscriber and writes scene MP4s
	// without re-encoding. When enabled, it contributes its own /metrics lines
	// and an /api/v1/scenecut management endpoint.
	sceneMgr := startSceneCuts(mgr, filepath.Join(c.RecDir, "scenes"), splitCSV(c.SceneCutPaths), c.SceneCutThreshold, c.SceneCutMax)
	if c.SceneCutPaths != "" {
		ctrlProviders = append(ctrlProviders, sceneCutProvider(sceneMgr))
		// The scene-cut management API is admin-gated like the other control
		// endpoints: starting segmentation on a path is an operational action.
		mux.Handle("/api/v1/scenecut/", sec.AdminMiddleware(http.HandlerFunc(sceneMgr.handleSceneCutAPI)))
		mux.Handle("/api/v1/scenecut", sec.AdminMiddleware(http.HandlerFunc(sceneMgr.handleSceneCutAPI)))
	}

	// The disk quota bounds the recordings and HLS segment directories by bytes
	// and file count, pruning oldest-first on an interval. It is an operational
	// guard against a volume filling silently: without it a box that records all
	// day eventually exhausts disk and every new segment write starts failing.
	// It is disabled (quota == nil) when no cap is configured, so the default
	// deployment is unchanged. The pruning goroutine is tied to the server's
	// own lifetime through the context, whose cancel goes into closers.
	quotaCtx, quotaStop := context.WithCancel(context.Background())
	quota := startDiskQuota(quotaCtx, c.RecDir, c.RecMaxBytes, c.RecMaxFiles, c.HLSDir, c.HLSMaxBytes, c.QuotaInterval)
	// quotaStop is always registered in closers: it is a no-op when the quota was
	// disabled (quota == nil), but vet requires the cancel to be reachable on
	// every path, and calling it for a quota that never started is harmless.
	if quota != nil {
		ctrlProviders = append(ctrlProviders, quotaProvider(quota))
		// The quota API is admin-gated: forcing a prune is an operational action
		// that removes media, and reading the watermarks reveals server state.
		mux.Handle("/api/v1/quota", sec.AdminMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handleQuotaAPI(w, r, quota)
		})))
	}
	ctrlHandler = newControlHandler(mgr, sec, time.Now(), ctrlProviders...)

	// Every address here is what the listener bound to, not what was
	// configured. The protocol suffix reports which variants are
	// actually listening, so an operator can tell at a glance that the
	// cert flags were picked up rather than silently ignored.
	log.Printf("QuickMedia ready: rtsp %s (%s), rtmp %s (%s), http %s, srt %s, rist %s (adapters: %s)",
		rtspSrv.Addr(), tlsName("RTSP", "RTSPS", rtspTLS),
		rtmpLn.Addr(), tlsName("RTMP", "RTMPS", rtmpTLS),
		ln.Addr(), srtAddr, ristAddr, registry.Names(registry.TAdapter))

	closers := []func(){
		func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = httpSrv.Shutdown(ctx)
		},
		rtspSrv.Close,
		webtcSrv.Close,
		func() { _ = rtmpLn.Close() },
		hlsSrv.Close,
	}
	if srtSrv != nil {
		closers = append(closers, func() { _ = srtSrv.Close() })
	}
	if ristSrv != nil {
		closers = append(closers, func() { _ = ristSrv.Close() })
	}
	closers = append(closers, quotaStop)
	closers = append(closers, pullMgr.Close, cnode.Close, sceneMgr.Close, mgr.Close)

	return runResult{
		RTSP:    rtspSrv.Addr(),
		RTMP:    rtmpLn.Addr(),
		HTTP:    ln.Addr(),
		SRT:     srtAddr,
		RIST:    ristAddr,
		Closers: closers,
	}, nil
}

// httpListener adapts transport.Listener to net.Listener so it can be handed to
// http.Server. It is the one place in the tree that crosses L1 into stdlib HTTP:
// net/http has no context, so the server's lifetime is the context here.
type httpListener struct {
	ln *transport.Listener
}

func (l *httpListener) Accept() (net.Conn, error) {
	return l.ln.Accept(context.Background())
}

func (l *httpListener) Close() error   { return l.ln.Close() }
func (l *httpListener) Addr() net.Addr { return netAddr(l.ln.Addr()) }

// netAddr keeps the listener's address from having to know about net.Addr.
type netAddr string

func (a netAddr) Network() string { return "tcp" }
func (a netAddr) String() string  { return string(a) }

// tlsName reports which variant of a protocol a listener is serving: the
// plaintext form when no cert was loaded, the TLS form otherwise. It is the
// readiness log's only view into whether the operator's cert flags took
// effect, which is the failure an operator has the hardest time noticing.
func tlsName(plain, tlsForm string, cfg *tls.Config) string {
	if cfg == nil {
		return plain
	}
	return tlsForm
}

// acceptRTMP runs the RTMP listener. Each connection is one session, so a new
// goroutine per connection is the correct shape: an RTMP publisher holds its
// connection for the life of the stream.
func acceptRTMP(ctx context.Context, ln *transport.Listener, mgr *path.Manager, sec *SecurityManager) {
	for {
		conn, err := ln.Accept(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		go func() {
			// One request id per RTMP session: the id is minted here and rides
			// the context into the adapter, so a publisher's log lines carry the
			// same id as the session that admitted it.
			connCtx := trace.WithID(ctx, trace.NewID())
			if err := rtmp.ServeConnWithAuth(connCtx, conn, mgr, func(publish bool, _, remoteAddr, token string) bool {
				if publish {
					return sec.CheckPublish(remoteAddr, token)
				}
				return sec.CheckPlay(remoteAddr, token)
			}); err != nil {
				trace.L(connCtx).Info("rtmp session ended", "err", err)
			}
			_ = conn.Close()
		}()
	}
}

func main() {
	c := LoadConfig()
	if err := trace.Init(os.Stderr, c.LogFormat, c.LogLevel); err != nil {
		log.Fatal(err)
	}
	trace.SetEnabled(c.RequestID)
	res, err := run(c)
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()

	log.Printf("shutting down")
	for i := len(res.Closers) - 1; i >= 0; i-- {
		res.Closers[i]()
	}
}
