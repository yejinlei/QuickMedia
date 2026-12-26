package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// AgentConfig configures optional OpenAI-compatible LLM function-calling.
// When LLMURL is empty, the Agent falls back to its built-in local intent router.
type AgentConfig struct {
	LLMURL   string
	LLMKey   string
	LLMModel string
}

// AgentCommand is a UI control instruction returned to the Vue 3 frontend
// (inspired by solargis_poc's command-queue pattern).
type AgentCommand struct {
	Type   string `json:"type"`             // switch_tab | play_on_wall | snap_stream | select_node
	Tab    string `json:"tab,omitempty"`
	NodeID int64  `json:"node_id,omitempty"`
	Path   string `json:"path,omitempty"`
	Proto  string `json:"proto,omitempty"`
}

type AgentToolTrace struct {
	Tool   string `json:"tool"`
	Args   any    `json:"args,omitempty"`
	Result string `json:"result"`
}

type agentChatReq struct {
	Message string `json:"message"`
	NodeID  int64  `json:"node_id"`
	LLMURL  string `json:"llm_url,omitempty"`
	LLMKey  string `json:"llm_key,omitempty"`
	Model   string `json:"model,omitempty"`
}

type agentChatResp struct {
	Reply     string           `json:"reply"`
	Mode      string           `json:"mode"` // llm | local
	ToolCalls []AgentToolTrace `json:"tool_calls,omitempty"`
	Commands  []AgentCommand   `json:"commands,omitempty"`
}

func (s *Server) handleAgentChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST only"})
		return
	}
	var req agentChatReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Message) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "message is required"})
		return
	}

	c := currentClaims(r)
	llmURL := strings.TrimSpace(req.LLMURL)
	if llmURL == "" {
		llmURL = s.agentCfg.LLMURL
	}
	llmKey := strings.TrimSpace(req.LLMKey)
	if llmKey == "" {
		llmKey = s.agentCfg.LLMKey
	}
	llmModel := strings.TrimSpace(req.Model)
	if llmModel == "" {
		llmModel = s.agentCfg.LLMModel
	}
	if llmModel == "" {
		llmModel = "gpt-4o-mini"
	}

	var resp agentChatResp
	if llmURL != "" {
		resp = s.runLLMAgent(r.Context(), c, req.NodeID, req.Message, llmURL, llmKey, llmModel)
	} else {
		resp = s.runLocalAgent(r.Context(), c, req.NodeID, req.Message)
	}
	s.st.AddAudit(r.Context(), c.Username, "agent.chat", fmt.Sprintf("node=%d mode=%s", req.NodeID, resp.Mode), req.Message)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) execAgentTool(ctx context.Context, c *Claims, defaultNodeID int64, name string, args map[string]any, cmds *[]AgentCommand) string {
	nodeID := defaultNodeID
	if v, ok := args["node_id"].(float64); ok && int64(v) > 0 {
		nodeID = int64(v)
	}
	if nodeID == 0 {
		if nodes, err := s.st.ListNodes(ctx); err == nil && len(nodes) > 0 {
			nodeID = nodes[0].ID
		}
	}
	strArg := func(k string) string {
		if v, ok := args[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}

	switch name {
	case "cluster_overview":
		nodes, _ := s.st.ListNodes(ctx)
		var lines []string
		online, paths, viewers := 0, 0, 0
		for _, n := range nodes {
			h := s.pc.Probe(ctx, n.Endpoint, n.AdminToken)
			if h.Online {
				online++
			}
			paths += h.ActivePaths
			viewers += h.Viewers
			hostStr := ""
			if h.Host.Available {
				hostStr = fmt.Sprintf(" | Load %.2f 内存 %.0f%% 磁盘 %.0f%%", h.Host.Load1, h.Host.MemUsedPct, h.Host.DiskUsedPct)
			}
			lines = append(lines, fmt.Sprintf("- %s (%s): online=%v, 流=%d, 观众=%d%s", n.Name, n.Endpoint, h.Online, h.ActivePaths, h.Viewers, hostStr))
		}
		return fmt.Sprintf("集群共 %d 节点（在线 %d），活跃流 %d 路，总观众 %d：\n%s", len(nodes), online, paths, viewers, strings.Join(lines, "\n"))

	case "list_streams":
		node, err := s.st.GetNode(ctx, nodeID)
		if err != nil {
			return "未找到目标节点"
		}
		data, code, _, err := s.pc.Do(ctx, http.MethodGet, node.Endpoint, node.AdminToken, "/api/v1/paths", nil)
		if err != nil || code >= 400 {
			return fmt.Sprintf("查询在线流失败: %v (HTTP %d)", err, code)
		}
		return string(data)

	case "play_on_wall":
		p := strArg("path")
		if p == "" {
			p = "live/cam1"
		}
		proto := strArg("proto")
		*cmds = append(*cmds, AgentCommand{Type: "play_on_wall", Tab: "streams", NodeID: nodeID, Path: p, Proto: proto})
		return fmt.Sprintf("已下发界面指令：切换到分屏监控墙并播放 %s", p)

	case "snap_stream":
		p := strArg("path")
		if p == "" {
			p = "live/cam1"
		}
		*cmds = append(*cmds, AgentCommand{Type: "snap_stream", Tab: "streams", NodeID: nodeID, Path: p})
		return fmt.Sprintf("已下发界面指令：为 %s 抓拍实时 KeyTap 关键帧截图", p)

	case "pull_stream":
		if c.Role == "viewer" {
			return "权限不足：只读角色无法创建拉流"
		}
		node, err := s.st.GetNode(ctx, nodeID)
		if err != nil {
			return "未找到目标节点"
		}
		p := strArg("path")
		src := strArg("source")
		if p == "" {
			p = "live/cam1"
		}
		if src == "" {
			return "缺少 source 源地址"
		}
		body, _ := json.Marshal(map[string]string{"path": p, "source": src})
		data, code, _, err := s.pc.Do(ctx, http.MethodPost, node.Endpoint, node.AdminToken, "/api/v1/pulls", body)
		if err != nil || code >= 400 {
			return fmt.Sprintf("创建拉流失败 (HTTP %d): %v %s", code, err, string(data))
		}
		*cmds = append(*cmds, AgentCommand{Type: "switch_tab", Tab: "pulls"})
		return fmt.Sprintf("已在节点 %s 创建持久拉流 %s <- %s", node.Name, p, src)

	case "start_record":
		if c.Role == "viewer" {
			return "权限不足：只读角色无法启动录像"
		}
		node, err := s.st.GetNode(ctx, nodeID)
		if err != nil {
			return "未找到目标节点"
		}
		p := strArg("path")
		if p == "" {
			p = "live/cam1"
		}
		_, code, _, err := s.pc.Do(ctx, http.MethodPost, node.Endpoint, node.AdminToken, "/api/v1/recordings/start?path="+url.QueryEscape(p)+"&duration=30s", nil)
		if err != nil || code >= 400 {
			return fmt.Sprintf("启动录像失败 (HTTP %d): %v", code, err)
		}
		return fmt.Sprintf("已为 %s 启动 30 秒 MP4 录像", p)

	case "drain_node":
		if c.Role == "viewer" {
			return "权限不足：只读角色无法排空节点"
		}
		node, err := s.st.GetNode(ctx, nodeID)
		if err != nil {
			return "未找到目标节点"
		}
		drain := true
		if v, ok := args["drain"].(bool); ok {
			drain = v
		}
		data, code, _, err := s.pc.Do(ctx, http.MethodPost, node.Endpoint, node.AdminToken, fmt.Sprintf("/api/v1/cluster/drain?drain=%t", drain), nil)
		if err != nil || code >= 400 {
			return fmt.Sprintf("节点排空失败 (HTTP %d): %v", code, err)
		}
		return fmt.Sprintf("节点 %s 排空状态已设为 %t: %s", node.Name, drain, string(data))

	case "switch_tab":
		tab := strArg("tab")
		if tab == "" {
			tab = "dashboard"
		}
		*cmds = append(*cmds, AgentCommand{Type: "switch_tab", Tab: tab})
		return "已切换界面至 " + tab

	case "list_alerts":
		alerts, _ := s.st.ListAlerts(ctx, 10)
		*cmds = append(*cmds, AgentCommand{Type: "switch_tab", Tab: "alerts"})
		if len(alerts) == 0 {
			return "当前暂无未处理告警。"
		}
		var lines []string
		for _, a := range alerts {
			lines = append(lines, fmt.Sprintf("- [%s] %s: %s (resolved=%v)", a.Level, a.NodeName, a.Message, a.Resolved))
		}
		return strings.Join(lines, "\n")

	default:
		return "未知工具: " + name
	}
}

var (
	reRTSP = regexp.MustCompile(`(?i)(rtsp|rtmp|srt|rist|gb28181)://\S+`)
	rePath = regexp.MustCompile(`([a-zA-Z0-9_-]+/[a-zA-Z0-9_.-]+)`)
)

// runLocalAgent provides zero-API-key intent routing so the console Agent works out of the box.
func (s *Server) runLocalAgent(ctx context.Context, c *Claims, nodeID int64, msg string) agentChatResp {
	low := strings.ToLower(msg)
	var traces []AgentToolTrace
	var cmds []AgentCommand

	extractPath := func() string {
		cleaned := reRTSP.ReplaceAllString(msg, "")
		if m := rePath.FindStringSubmatch(cleaned); len(m) > 1 {
			return m[1]
		}
		return "live/cam1"
	}

	switch {
	case reRTSP.MatchString(msg):
		src := reRTSP.FindString(msg)
		p := extractPath()
		res := s.execAgentTool(ctx, c, nodeID, "pull_stream", map[string]any{"path": p, "source": src}, &cmds)
		traces = append(traces, AgentToolTrace{Tool: "pull_stream", Args: map[string]string{"path": p, "source": src}, Result: res})
		if strings.Contains(low, "播放") || strings.Contains(low, "上墙") || strings.Contains(low, "play") {
			res2 := s.execAgentTool(ctx, c, nodeID, "play_on_wall", map[string]any{"path": p}, &cmds)
			traces = append(traces, AgentToolTrace{Tool: "play_on_wall", Args: map[string]string{"path": p}, Result: res2})
			return agentChatResp{Reply: res + "\n" + res2, Mode: "local", ToolCalls: traces, Commands: cmds}
		}
		return agentChatResp{Reply: res, Mode: "local", ToolCalls: traces, Commands: cmds}

	case strings.Contains(low, "截图") || strings.Contains(low, "抓拍") || strings.Contains(low, "snap"):
		p := extractPath()
		res := s.execAgentTool(ctx, c, nodeID, "snap_stream", map[string]any{"path": p}, &cmds)
		traces = append(traces, AgentToolTrace{Tool: "snap_stream", Args: map[string]string{"path": p}, Result: res})
		return agentChatResp{Reply: res, Mode: "local", ToolCalls: traces, Commands: cmds}

	case strings.Contains(low, "播放") || strings.Contains(low, "上墙") || strings.Contains(low, "play"):
		p := extractPath()
		res := s.execAgentTool(ctx, c, nodeID, "play_on_wall", map[string]any{"path": p}, &cmds)
		traces = append(traces, AgentToolTrace{Tool: "play_on_wall", Args: map[string]string{"path": p}, Result: res})
		return agentChatResp{Reply: res, Mode: "local", ToolCalls: traces, Commands: cmds}

	case strings.Contains(low, "录像") || strings.Contains(low, "record"):
		p := extractPath()
		res := s.execAgentTool(ctx, c, nodeID, "start_record", map[string]any{"path": p}, &cmds)
		traces = append(traces, AgentToolTrace{Tool: "start_record", Args: map[string]string{"path": p}, Result: res})
		return agentChatResp{Reply: res, Mode: "local", ToolCalls: traces, Commands: cmds}

	case strings.Contains(low, "排空") || strings.Contains(low, "drain"):
		drain := !strings.Contains(low, "恢复") && !strings.Contains(low, "取消") && !strings.Contains(low, "false")
		res := s.execAgentTool(ctx, c, nodeID, "drain_node", map[string]any{"drain": drain}, &cmds)
		traces = append(traces, AgentToolTrace{Tool: "drain_node", Args: map[string]any{"drain": drain}, Result: res})
		return agentChatResp{Reply: res, Mode: "local", ToolCalls: traces, Commands: cmds}

	case strings.Contains(low, "告警") || strings.Contains(low, "alert"):
		res := s.execAgentTool(ctx, c, nodeID, "list_alerts", nil, &cmds)
		traces = append(traces, AgentToolTrace{Tool: "list_alerts", Result: res})
		return agentChatResp{Reply: res, Mode: "local", ToolCalls: traces, Commands: cmds}

	case strings.Contains(low, "在线流") || strings.Contains(low, "stream"):
		res := s.execAgentTool(ctx, c, nodeID, "list_streams", nil, &cmds)
		traces = append(traces, AgentToolTrace{Tool: "list_streams", Result: res})
		return agentChatResp{Reply: "当前节点在线流数据：\n" + res, Mode: "local", ToolCalls: traces, Commands: cmds}

	default:
		res := s.execAgentTool(ctx, c, nodeID, "cluster_overview", nil, &cmds)
		traces = append(traces, AgentToolTrace{Tool: "cluster_overview", Result: res})
		return agentChatResp{
			Reply:     res + "\n\n💡 你可以直接对我说：\n- 「播放 live/cam1」或「给 live/cam1 截图」\n- 「拉流 rtsp://... 到 live/cam2 并播放」\n- 「给 live/cam1 录像」/「排空当前节点」/「查看告警」",
			Mode:      "local",
			ToolCalls: traces,
			Commands:  cmds,
		}
	}
}

func agentToolSchemas() []map[string]any {
	fn := func(name, desc string, props map[string]any, req []string) map[string]any {
		return map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        name,
				"description": desc,
				"parameters":  map[string]any{"type": "object", "properties": props, "required": req},
			},
		}
	}
	return []map[string]any{
		fn("cluster_overview", "巡检全集群节点健康度、在线流数、观众数与 node_exporter 主机负载", map[string]any{}, nil),
		fn("list_streams", "查询当前节点在线流列表及编码信息", map[string]any{}, nil),
		fn("play_on_wall", "驱动界面切换到分屏监控墙并播放指定流路径", map[string]any{"path": map[string]any{"type": "string"}}, []string{"path"}),
		fn("snap_stream", "驱动界面为指定流抓拍实时 KeyTap JPEG 截图", map[string]any{"path": map[string]any{"type": "string"}}, []string{"path"}),
		fn("pull_stream", "创建持久拉流代理（RTSP/RTMP/SRT/RIST/GB28181）", map[string]any{"path": map[string]any{"type": "string"}, "source": map[string]any{"type": "string"}}, []string{"path", "source"}),
		fn("start_record", "为指定流启动 30 秒 MP4 录像", map[string]any{"path": map[string]any{"type": "string"}}, []string{"path"}),
		fn("drain_node", "开启或关闭当前节点的优雅排空模式", map[string]any{"drain": map[string]any{"type": "boolean"}}, []string{"drain"}),
		fn("list_alerts", "查询集群告警列表并切换到告警中心页面", map[string]any{}, nil),
	}
}

// runLLMAgent executes an OpenAI-compatible multi-turn tool-calling loop.
func (s *Server) runLLMAgent(ctx context.Context, c *Claims, nodeID int64, msg, llmURL, llmKey, model string) agentChatResp {
	hc := &http.Client{Timeout: 30 * time.Second}
	messages := []map[string]any{
		{"role": "system", "content": "你是 QuickMedia 流媒体管控平台 (qmconsole) 的智能运维 Agent。请积极调用提供的工具查询真实集群状态并驱动界面操作，用简洁中文回复。"},
		{"role": "user", "content": msg},
	}
	var traces []AgentToolTrace
	var cmds []AgentCommand

	for round := 0; round < 4; round++ {
		payload, _ := json.Marshal(map[string]any{
			"model":       model,
			"messages":    messages,
			"tools":       agentToolSchemas(),
			"tool_choice": "auto",
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, llmURL, bytes.NewReader(payload))
		if err != nil {
			return s.runLocalAgent(ctx, c, nodeID, msg)
		}
		req.Header.Set("Content-Type", "application/json")
		if llmKey != "" {
			req.Header.Set("Authorization", "Bearer "+llmKey)
		}
		resp, err := hc.Do(req)
		if err != nil {
			return agentChatResp{Reply: "LLM 调用失败，已降级为本地模式：" + err.Error(), Mode: "local"}
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()

		var parsed struct {
			Choices []struct {
				Message struct {
					Role      string `json:"role"`
					Content   string `json:"content"`
					ToolCalls []struct {
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Choices) == 0 {
			return agentChatResp{Reply: "LLM 响应解析失败：" + string(raw), Mode: "llm"}
		}
		m := parsed.Choices[0].Message
		if len(m.ToolCalls) == 0 {
			return agentChatResp{Reply: m.Content, Mode: "llm", ToolCalls: traces, Commands: cmds}
		}

		messages = append(messages, map[string]any{"role": "assistant", "content": m.Content, "tool_calls": m.ToolCalls})
		for _, tc := range m.ToolCalls {
			var args map[string]any
			_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
			res := s.execAgentTool(ctx, c, nodeID, tc.Function.Name, args, &cmds)
			traces = append(traces, AgentToolTrace{Tool: tc.Function.Name, Args: args, Result: res})
			messages = append(messages, map[string]any{
				"role":         "tool",
				"tool_call_id": tc.ID,
				"content":      res,
			})
		}
	}
	return agentChatResp{Reply: "已完成工具调用。", Mode: "llm", ToolCalls: traces, Commands: cmds}
}
