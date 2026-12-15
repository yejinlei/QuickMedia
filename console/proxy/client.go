package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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

type NodeHealth struct {
	Online      bool    `json:"online"`
	Status      string  `json:"status"`
	LatencyMs   int64   `json:"latency_ms"`
	ActivePaths int     `json:"active_paths"`
	Viewers     int     `json:"viewers"`
	Watermark   float64 `json:"disk_watermark"`
	Error       string  `json:"error,omitempty"`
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

	// Best-effort fetch paths count & viewers
	if pData, pCode, _, pErr := c.Do(ctx, http.MethodGet, endpoint, adminToken, "/api/v1/paths", nil); pErr == nil && pCode == 200 {
		var paths []struct {
			Name        string `json:"Name"`
			Subscribers int    `json:"Subscribers"`
		}
		if json.Unmarshal(pData, &paths) == nil {
			h.ActivePaths = len(paths)
			for _, p := range paths {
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
	return h
}
