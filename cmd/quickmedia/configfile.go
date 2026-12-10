// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"os"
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
	return nil
}
