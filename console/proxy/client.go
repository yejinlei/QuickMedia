package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	hc *http.Client
}

func NewClient() *Client {
	return &Client{
		hc: &http.Client{Timeout: 8 * time.Second},
	}
}

type HostMetrics struct {
	Available   bool    `json:"available"`
	Load1       float64 `json:"load1"`
	MemUsedPct  float64 `json:"mem_used_pct"`
	DiskUsedPct float64 `json:"disk_used_pct"`
}

type NodeHealth struct {
	Online      bool        `json:"online"`
	Status      string      `json:"status"`
	LatencyMs   int64       `json:"latency_ms"`
	ActivePaths int         `json:"active_paths"`
	Viewers     int         `json:"viewers"`
	Watermark   float64     `json:"disk_watermark"`
	Host        HostMetrics `json:"host"`
	Error       string      `json:"error,omitempty"`
}

func (c *Client) Do(ctx context.Context, method, endpoint, adminToken, path string, body []byte) ([]byte, int, string, error) {
	url := strings.TrimRight(endpoint, "/") + path
	var r io.Reader
	if len(body) > 0 {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, r)
	if err != nil {
		return nil, 0, "", err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if adminToken != "" {
		req.Header.Set("Authorization", "Bearer "+adminToken)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, 0, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return data, resp.StatusCode, resp.Header.Get("Content-Type"), err
}

func (c *Client) Probe(ctx context.Context, endpoint, adminToken string) NodeHealth {
	start := time.Now()
	data, code, _, err := c.Do(ctx, http.MethodGet, endpoint, adminToken, "/api/v1/health", nil)
	lat := time.Since(start).Milliseconds()
	if err != nil || code >= 400 {
		msg := ""
		if err != nil {
			msg = err.Error()
		} else {
			msg = fmt.Sprintf("HTTP %d", code)
		}
		return NodeHealth{Online: false, Status: "offline", LatencyMs: lat, Error: msg}
	}
	h := NodeHealth{Online: true, Status: "ok", LatencyMs: lat}
	_ = data

	// Best-effort fetch paths count & viewers (QuickMedia returns {"count":N,"paths":[...]})
	if pData, pCode, _, pErr := c.Do(ctx, http.MethodGet, endpoint, adminToken, "/api/v1/paths", nil); pErr == nil && pCode == 200 {
		var resp struct {
			Count int `json:"count"`
			Paths []struct {
				Name        string `json:"Name"`
				Subscribers int    `json:"Subscribers"`
			} `json:"paths"`
		}
		if json.Unmarshal(pData, &resp) == nil {
			h.ActivePaths = len(resp.Paths)
			for _, p := range resp.Paths {
				h.Viewers += p.Subscribers
			}
		}
	}

	// Best-effort fetch quota watermark
	if qData, qCode, _, qErr := c.Do(ctx, http.MethodGet, endpoint, adminToken, "/api/v1/quota", nil); qErr == nil && qCode == 200 {
		var q struct {
			Dirs []struct {
				Watermark float64 `json:"watermark"`
			} `json:"dirs"`
		}
		if json.Unmarshal(qData, &q) == nil {
			for _, d := range q.Dirs {
				if d.Watermark > h.Watermark {
					h.Watermark = d.Watermark
				}
			}
		}
	}

	// Best-effort scrape node_exporter (:9100/metrics) on the same host
	h.Host = c.ProbeNodeExporter(ctx, endpoint)
	return h
}

// ProbeNodeExporter scrapes standard Prometheus node_exporter metrics on :9100 of the node's host.
func (c *Client) ProbeNodeExporter(ctx context.Context, endpoint string) HostMetrics {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return HostMetrics{}
	}
	neCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	neURL := fmt.Sprintf("http://%s:9100/metrics", u.Hostname())
	req, err := http.NewRequestWithContext(neCtx, http.MethodGet, neURL, nil)
	if err != nil {
		return HostMetrics{}
	}
	resp, err := c.hc.Do(req)
	if err != nil || resp.StatusCode != 200 {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return HostMetrics{}
	}
	defer resp.Body.Close()

	var hm HostMetrics
	var memTotal, memAvail, fsSize, fsAvail float64
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 2<<20))
	for sc.Scan() {
		line := sc.Text()
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		if strings.HasPrefix(line, "node_load1 ") {
			hm.Load1, _ = strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, "node_load1 ")), 64)
			hm.Available = true
		} else if strings.HasPrefix(line, "node_memory_MemTotal_bytes ") {
			memTotal, _ = strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, "node_memory_MemTotal_bytes ")), 64)
		} else if strings.HasPrefix(line, "node_memory_MemAvailable_bytes ") {
			memAvail, _ = strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, "node_memory_MemAvailable_bytes ")), 64)
		} else if strings.HasPrefix(line, "node_filesystem_size_bytes{") && strings.Contains(line, `mountpoint="/"`) {
			if idx := strings.LastIndexByte(line, ' '); idx > 0 {
				fsSize, _ = strconv.ParseFloat(strings.TrimSpace(line[idx+1:]), 64)
			}
		} else if strings.HasPrefix(line, "node_filesystem_avail_bytes{") && strings.Contains(line, `mountpoint="/"`) {
			if idx := strings.LastIndexByte(line, ' '); idx > 0 {
				fsAvail, _ = strconv.ParseFloat(strings.TrimSpace(line[idx+1:]), 64)
			}
		}
	}
	if memTotal > 0 {
		hm.MemUsedPct = (memTotal - memAvail) / memTotal * 100
		hm.Available = true
	}
	if fsSize > 0 {
		hm.DiskUsedPct = (fsSize - fsAvail) / fsSize * 100
	}
	return hm
}
