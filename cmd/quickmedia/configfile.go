// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/yejinlei/quickmedia/container/recorder"
)

// FileConfig is the JSON configuration file schema loaded via -config.
// Non-empty fields override defaults before CLI flags are applied.
type FileConfig struct {
	RTSPAddr      string `json:"rtsp_addr,omitempty"`
	RTMPAddr      string `json:"rtmp_addr,omitempty"`
	HTTPAddr      string `json:"http_addr,omitempty"`
	SRTAddr       string `json:"srt_addr,omitempty"`
	NodeID        string `json:"node_id,omitempty"`
	ClusterPeers  string `json:"cluster_peers,omitempty"`
	SecurityFile  string `json:"security_file,omitempty"`
	STUNServer    string `json:"stun_server,omitempty"`
	LowLatencyHLS *bool  `json:"ll_hls,omitempty"`
	// FMP4HLS switches HLS to fragmented MP4 (CMAF 2.0) segments, which is what
	// H.265/HEVC video over HLS needs. It must be mutually exclusive with ll_hls.
	FMP4HLS *bool `json:"fmp4_hls,omitempty"`
	// RecMaxBytes bounds the recordings directory by usage (e.g. "8GiB"; empty
	// disables). RecMaxFiles bounds it by file count. HLSMaxBytes bounds the HLS
	// segment directory. QuotaInterval is how often the pruning scanner runs.
	RecMaxBytes   string `json:"rec_max_bytes,omitempty"`
	RecMaxFiles   *int   `json:"rec_max_files,omitempty"`
	HLSMaxBytes   string `json:"hls_max_bytes,omitempty"`
	QuotaInterval string `json:"quota_interval,omitempty"`
	// LogFormat is "text" (default) or "json"; LogLevel is a slog level name;
	// RequestID disables per-request correlation when false.
	LogFormat string `json:"log_format,omitempty"`
	LogLevel  string `json:"log_level,omitempty"`
	RequestID *bool  `json:"request_id,omitempty"`
}

// applyConfigFile loads a JSON config file into c.
func applyConfigFile(path string, c *Config) error {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var fc FileConfig
	if err := json.Unmarshal(b, &fc); err != nil {
		return err
	}
	if fc.RTSPAddr != "" {
		c.RTSPAddr = fc.RTSPAddr
	}
	if fc.RTMPAddr != "" {
		c.RTMPAddr = fc.RTMPAddr
	}
	if fc.HTTPAddr != "" {
		c.HTTPAddr = fc.HTTPAddr
	}
	if fc.SRTAddr != "" {
		c.SRTAddr = fc.SRTAddr
	}
	if fc.NodeID != "" {
		c.NodeID = fc.NodeID
	}
	if fc.ClusterPeers != "" {
		c.ClusterPeers = fc.ClusterPeers
	}
	if fc.SecurityFile != "" {
		c.SecurityFile = fc.SecurityFile
	}
	if fc.STUNServer != "" {
		c.STUNServer = fc.STUNServer
	}
	if fc.LowLatencyHLS != nil {
		c.LowLatencyHLS = *fc.LowLatencyHLS
	}
	if fc.FMP4HLS != nil {
		c.FMP4HLS = *fc.FMP4HLS
	}
	if fc.RecMaxBytes != "" {
		n, err := recorder.ParseSize(fc.RecMaxBytes)
		if err != nil {
			return fmt.Errorf("rec_max_bytes: %w", err)
		}
		c.RecMaxBytes = n
	}
	if fc.RecMaxFiles != nil {
		c.RecMaxFiles = *fc.RecMaxFiles
	}
	if fc.HLSMaxBytes != "" {
		n, err := recorder.ParseSize(fc.HLSMaxBytes)
		if err != nil {
			return fmt.Errorf("hls_max_bytes: %w", err)
		}
		c.HLSMaxBytes = n
	}
	if fc.QuotaInterval != "" {
		d, err := time.ParseDuration(fc.QuotaInterval)
		if err != nil || d <= 0 {
			return fmt.Errorf("quota_interval: %w", err)
		}
		c.QuotaInterval = d
	}
	if fc.LogFormat != "" {
		c.LogFormat = fc.LogFormat
	}
	if fc.LogLevel != "" {
		c.LogLevel = fc.LogLevel
	}
	if fc.RequestID != nil {
		c.RequestID = *fc.RequestID
	}
	return nil
}
