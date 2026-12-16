// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Command qm-mcp is a zero-dependency Model Context Protocol (MCP) stdio server
// that exposes QuickMedia streaming servers to AI Agents (Claude, Gemini, Cursor, etc.).
// It supports multimodal live frame inspection (returning KeyTap JPEG snapshots as
// native MCP image content), stream listing, RTSP/RTMP/SRT/GB28181 pull control,
// scene segmentation, and cluster graceful drain.
package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResp struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id,omitempty"`
	Result  any    `json:"result,omitempty"`
	Error   any    `json:"error,omitempty"`
}

type mcpServer struct {
	endpoint   string
	adminToken string
	hc         *http.Client
}

func newMCPServer(endpoint, token string) *mcpServer {
	return &mcpServer{
		endpoint:   strings.TrimRight(endpoint, "/"),
		adminToken: token,
		hc:         &http.Client{Timeout: 10 * time.Second},
	}
}

func (s *mcpServer) doHTTP(method, path string, body []byte) ([]byte, int, error) {
	var r io.Reader
	if len(body) > 0 {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, s.endpoint+path, r)
	if err != nil {
		return nil, 0, err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.adminToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.adminToken)
	}
	resp, err := s.hc.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return data, resp.StatusCode, err
}

func (s *mcpServer) handle(req rpcReq) *rpcResp {
	switch req.Method {
	case "initialize":
		return &rpcResp{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "qm-mcp", "version": "1.1.0"},
			},
		}
	case "notifications/initialized":
		return nil
	case "tools/list":
		return &rpcResp{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": []map[string]any{
					{
						"name":        "qm_list_streams",
						"description": "List all active live streams, codecs, viewer counts, and byte stats on QuickMedia.",
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
					},
					{
						"name":        "qm_snapshot",
						"description": "Capture a live JPEG frame from a QuickMedia stream via KeyTap and return it as a multimodal image.",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{"path": map[string]any{"type": "string", "description": "Stream path, e.g. live/cam1"}},
							"required":   []string{"path"},
						},
					},
					{
						"name":        "qm_pull_stream",
						"description": "Create a persistent pull stream (RTSP/RTMP/SRT/RIST/UDP/GB28181) into QuickMedia.",
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"path":   map[string]any{"type": "string", "description": "Target local path, e.g. live/cam1"},
								"source": map[string]any{"type": "string", "description": "Upstream URL, e.g. rtsp://..."},
							},
							"required": []string{"path", "source"},
						},
					},
					{
						"name":        "qm_cluster_status",
						"description": "Get QuickMedia Peer Mesh cluster status including node roles, regions, and draining state.",
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
					},
					{
						"name":        "qm_drain_node",
						"description": "Enable or disable graceful drain mode on this QuickMedia node.",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{"drain": map[string]any{"type": "boolean"}},
							"required":   []string{"drain"},
						},
					},
					{
						"name":        "qm_scenecut",
						"description": "Start or stop zero-reencode MP4 scene segmentation on a stream path.",
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"path":   map[string]any{"type": "string"},
								"action": map[string]any{"type": "string", "enum": []string{"start", "stop"}},
							},
							"required": []string{"path", "action"},
						},
					},
				},
			},
		}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, -32602, "invalid params: "+err.Error())
		}
		return s.callTool(req.ID, p.Name, p.Arguments)
	default:
		if req.ID == nil {
			return nil
		}
		return errResp(req.ID, -32601, "method not found: "+req.Method)
	}
}

func (s *mcpServer) callTool(id any, name string, args map[string]any) *rpcResp {
	strArg := func(k string) string {
		if v, ok := args[k].(string); ok {
			return v
		}
		return ""
	}
	switch name {
	case "qm_list_streams":
		data, code, err := s.doHTTP(http.MethodGet, "/api/v1/paths", nil)
		if err != nil || code >= 400 {
			return toolErr(id, fmt.Sprintf("list streams failed (code=%d): %v %s", code, err, string(data)))
		}
		return toolText(id, string(data))
	case "qm_snapshot":
		p := strArg("path")
		data, code, err := s.doHTTP(http.MethodGet, "/api/v1/snap?path="+url.QueryEscape(p), nil)
		if err != nil || code >= 400 {
			return toolErr(id, fmt.Sprintf("snapshot failed (code=%d): %v", code, err))
		}
		return &rpcResp{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"content": []map[string]any{
					{"type": "image", "data": base64.StdEncoding.EncodeToString(data), "mimeType": "image/jpeg"},
					{"type": "text", "text": fmt.Sprintf("Captured live JPEG snapshot from %s (%d bytes)", p, len(data))},
				},
			},
		}
	case "qm_pull_stream":
		payload, _ := json.Marshal(map[string]string{"path": strArg("path"), "source": strArg("source")})
		data, code, err := s.doHTTP(http.MethodPost, "/api/v1/pulls", payload)
		if err != nil || code >= 400 {
			return toolErr(id, fmt.Sprintf("pull stream failed (code=%d): %v %s", code, err, string(data)))
		}
		return toolText(id, string(data))
	case "qm_cluster_status":
		data, code, err := s.doHTTP(http.MethodGet, "/api/v1/cluster", nil)
		if err != nil || code >= 400 {
			return toolErr(id, fmt.Sprintf("cluster status failed (code=%d): %v", code, err))
		}
		return toolText(id, string(data))
	case "qm_drain_node":
		drain, _ := args["drain"].(bool)
		data, code, err := s.doHTTP(http.MethodPost, fmt.Sprintf("/api/v1/cluster/drain?drain=%t", drain), nil)
		if err != nil || code >= 400 {
			return toolErr(id, fmt.Sprintf("drain failed (code=%d): %v", code, err))
		}
		return toolText(id, string(data))
	case "qm_scenecut":
		p := strings.TrimPrefix(strArg("path"), "/")
		act := strArg("action")
		data, code, err := s.doHTTP(http.MethodPost, fmt.Sprintf("/api/v1/scenecut/%s?action=%s", p, url.QueryEscape(act)), nil)
		if err != nil || code >= 400 {
			return toolErr(id, fmt.Sprintf("scenecut failed (code=%d): %v", code, err))
		}
		return toolText(id, string(data))
	default:
		return errResp(id, -32602, "unknown tool: "+name)
	}
}

func toolText(id any, txt string) *rpcResp {
	return &rpcResp{
		JSONRPC: "2.0",
		ID:      id,
		Result:  map[string]any{"content": []map[string]any{{"type": "text", "text": txt}}},
	}
}

func toolErr(id any, msg string) *rpcResp {
	return &rpcResp{
		JSONRPC: "2.0",
		ID:      id,
		Result:  map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": msg}}},
	}
}

func errResp(id any, code int, msg string) *rpcResp {
	return &rpcResp{JSONRPC: "2.0", ID: id, Error: map[string]any{"code": code, "message": msg}}
}

func main() {
	endpoint := flag.String("endpoint", "http://127.0.0.1:8080", "QuickMedia HTTP API endpoint")
	token := flag.String("token", "", "Optional QuickMedia admin token")
	flag.Parse()

	srv := newMCPServer(*endpoint, *token)
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var req rpcReq
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		if resp := srv.handle(req); resp != nil {
			_ = enc.Encode(resp)
		}
	}
}
