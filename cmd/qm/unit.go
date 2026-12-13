// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// configJSON is the JSON written to /etc/quickmedia/config.json on a target
// host. It mirrors the fields the server accepts (see cmd/quickmedia/configfile.go)
// and only carries what deployment actually sets — omitted fields stay at the
// server's defaults.
type configJSON struct {
	RTSPAddr      string `json:"rtsp_addr,omitempty"`
	RTMPAddr      string `json:"rtmp_addr,omitempty"`
	HTTPAddr      string `json:"http_addr,omitempty"`
	SRTAddr       string `json:"srt_addr,omitempty"`
	NodeID        string `json:"node_id,omitempty"`
	ClusterPeers  string `json:"cluster_peers,omitempty"`
	LowLatencyHLS *bool  `json:"ll_hls,omitempty"`
	FMP4HLS       *bool  `json:"fmp4_hls,omitempty"`
}

// configForNode renders the config.json payload for one topology node.
func configForNode(n Node) ([]byte, error) {
	c := configJSON{
		RTSPAddr: n.RTSPAddr,
		RTMPAddr: n.RTMPAddr,
		HTTPAddr: n.HTTPAddr,
		SRTAddr:  n.SRTAddr,
		NodeID:   n.NodeID,
	}
	if len(n.ClusterPeers) > 0 {
		c.ClusterPeers = strings.Join(n.ClusterPeers, ",")
	}
	if n.LowLatency {
		v := true
		c.LowLatencyHLS = &v
	}
	if n.FMP4 {
		v := true
		c.FMP4HLS = &v
	}
	return json.MarshalIndent(c, "", "  ")
}

// systemdUnit renders the quickmedia.service unit for a node. The binary path
// and the config path are interpolated so the unit survives a relocated
// install dir. Restart=always is what makes the server a managed service
// rather than a one-shot foreground process.
func systemdUnit(binPath, configPath string) []byte {
	return []byte(fmt.Sprintf(`[Unit]
Description=QuickMedia media server
After=network.target

[Service]
ExecStart=%s -config %s
Restart=always
RestartSec=5
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
`, binPath, configPath))
}
