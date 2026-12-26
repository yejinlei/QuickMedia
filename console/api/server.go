package api

import (
	"context"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/yejinlei/quickmedia/console/proxy"
	"github.com/yejinlei/quickmedia/console/store"
)

//go:embed all:dist
var distFS embed.FS

type Server struct {
	st        *store.Store
	pc        *proxy.Client
	jwtSecret string
	agentCfg  AgentConfig
	mux       *http.ServeMux
}

func NewServer(st *store.Store, jwtSecret string, agentCfg ...AgentConfig) *Server {
	var ac AgentConfig
	if len(agentCfg) > 0 {
		ac = agentCfg[0]
	}
	s := &Server{
		st:        st,
		pc:        proxy.NewClient(),
		jwtSecret: jwtSecret,
		agentCfg:  ac,
		mux:       http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		s.mux.ServeHTTP(w, r)
	})
}

// StartCollector periodically polls enabled nodes and stores metric snapshots + raises offline alerts.
func (s *Server) StartCollector(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		prevOnline := map[int64]bool{}
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				nodes, err := s.st.ListNodes(ctx)
				if err != nil {
					continue
				}
				for _, n := range nodes {
					if !n.Enabled {
						continue
					}
					h := s.pc.Probe(ctx, n.Endpoint, n.AdminToken)
					_ = s.st.InsertMetric(ctx, &store.MetricSnapshot{
						NodeID:        n.ID,
						Online:        h.Online,
						ActivePaths:   h.ActivePaths,
						TotalViewers:  h.Viewers,
						DiskWatermark: h.Watermark,
						CollectedAt:   time.Now().UTC(),
					})
					if was, ok := prevOnline[n.ID]; ok && was && !h.Online {
						_ = s.st.AddAlert(ctx, n.ID, n.Name, "critical", "节点离线："+h.Error)
					}
					if h.Watermark >= 0.9 {
						_ = s.st.AddAlert(ctx, n.ID, n.Name, "warn", "磁盘配额水位超过 90%")
					}
					prevOnline[n.ID] = h.Online
				}
			}
		}
	}()
}

func (s *Server) registerRoutes() {
	// Public auth & health
	s.mux.HandleFunc("/api/health", s.handleHealth)
	s.mux.HandleFunc("/api/auth/login", s.handleLogin)

	// Protected console APIs
	s.mux.HandleFunc("/api/auth/me", s.requireAuth(s.handleMe))
	s.mux.HandleFunc("/api/overview", s.requireAuth(s.handleOverview))
	s.mux.HandleFunc("/api/nodes", s.requireAuth(s.handleNodes))
	s.mux.HandleFunc("/api/nodes/", s.requireAuth(s.handleNodeSub))
	s.mux.HandleFunc("/api/metrics", s.requireAuth(s.handleMetrics))
	s.mux.HandleFunc("/api/alerts", s.requireAuth(s.handleAlerts))
	s.mux.HandleFunc("/api/alerts/", s.requireAuth(s.handleAlertSub))
	s.mux.HandleFunc("/api/audits", s.requireAuth(s.handleAudits))
	s.mux.HandleFunc("/api/users", s.requireAuth(s.handleUsers))
	s.mux.HandleFunc("/api/users/", s.requireAuth(s.handleUserSub))
	s.mux.HandleFunc("/api/agent/chat", s.requireAuth(s.handleAgentChat))

	// Embedded Vue 3 SPA
	sub, _ := fs.Sub(distFS, "dist")
	fileSrv := http.FileServer(http.FS(sub))
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}
		if f, err := sub.Open(p); err == nil {
			_ = f.Close()
			fileSrv.ServeHTTP(w, r)
			return
		}
		// SPA fallback to index.html
		r.URL.Path = "/"
		fileSrv.ServeHTTP(w, r)
	})
}

type ctxKey string

const claimsKey ctxKey = "claims"

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		tok := strings.TrimPrefix(auth, "Bearer ")
		if tok == "" {
			tok = r.URL.Query().Get("token")
		}
		c, err := VerifyJWT(s.jwtSecret, tok)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized: " + err.Error()})
			return
		}
		ctx := context.WithValue(r.Context(), claimsKey, c)
		next(w, r.WithContext(ctx))
	}
}

func currentClaims(r *http.Request) *Claims {
	c, _ := r.Context().Value(claimsKey).(*Claims)
	return c
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"db_driver": s.st.Driver(),
		"time":      time.Now().UTC(),
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST only"})
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	u, err := s.st.GetUserByUsername(r.Context(), req.Username)
	if err != nil || !VerifyPassword(req.Password, u.PasswordHash) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "用户名或密码错误"})
		return
	}
	tok, err := SignJWT(s.jwtSecret, Claims{
		Username: u.Username,
		Role:     u.Role,
		Exp:      time.Now().Add(24 * time.Hour).Unix(),
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.st.AddAudit(r.Context(), u.Username, "login", "console", "用户登录管控平台")
	writeJSON(w, http.StatusOK, map[string]any{
		"token": tok,
		"user":  u,
	})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, currentClaims(r))
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	nodes, _ := s.st.ListNodes(r.Context())
	type nodeStat struct {
		store.Node
		Health proxy.NodeHealth `json:"health"`
	}
	var stats []nodeStat
	onlineCount, totalPaths, totalViewers := 0, 0, 0
	var maxWatermark float64
	for _, n := range nodes {
		h := s.pc.Probe(r.Context(), n.Endpoint, n.AdminToken)
		if h.Online {
			onlineCount++
		}
		totalPaths += h.ActivePaths
		totalViewers += h.Viewers
		if h.Watermark > maxWatermark {
			maxWatermark = h.Watermark
		}
		stats = append(stats, nodeStat{Node: n, Health: h})
	}
	alerts, _ := s.st.ListAlerts(r.Context(), 10)
	writeJSON(w, http.StatusOK, map[string]any{
		"db_driver":      s.st.Driver(),
		"total_nodes":    len(nodes),
		"online_nodes":   onlineCount,
		"active_paths":   totalPaths,
		"total_viewers":  totalViewers,
		"disk_watermark": maxWatermark,
		"nodes":          stats,
		"recent_alerts":  alerts,
	})
}

func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		nodes, err := s.st.ListNodes(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, nodes)
	case http.MethodPost:
		c := currentClaims(r)
		if c.Role == "viewer" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "只读角色无权添加节点"})
			return
		}
		var n store.Node
		if err := json.NewDecoder(r.Body).Decode(&n); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		n.Enabled = true
		if err := s.st.CreateNode(r.Context(), &n); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.st.AddAudit(r.Context(), c.Username, "node.create", n.Name, n.Endpoint)
		writeJSON(w, http.StatusCreated, n)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// handleNodeSub handles:
// - DELETE /api/nodes/{id}
// - ANY    /api/nodes/{id}/proxy/{qmPath...} -> forwards directly to QuickMedia node /api/v1/...
func (s *Server) handleNodeSub(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/nodes/")
	parts := strings.SplitN(rest, "/", 2)
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid node id"})
		return
	}
	if len(parts) == 1 && r.Method == http.MethodDelete {
		c := currentClaims(r)
		if c.Role != "admin" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "仅管理员可删除节点"})
			return
		}
		_ = s.st.DeleteNode(r.Context(), id)
		s.st.AddAudit(r.Context(), c.Username, "node.delete", strconv.FormatInt(id, 10), "删除节点")
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
		return
	}

	if len(parts) == 2 && strings.HasPrefix(parts[1], "proxy/") {
		node, err := s.st.GetNode(r.Context(), id)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "node not found"})
			return
		}
		qmPath := "/" + strings.TrimPrefix(parts[1], "proxy/")
		if r.URL.RawQuery != "" {
			qmPath += "?" + r.URL.RawQuery
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if r.Method != http.MethodGet {
			c := currentClaims(r)
			if c.Role == "viewer" {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "只读角色无权执行写操作"})
				return
			}
			s.st.AddAudit(r.Context(), c.Username, "proxy."+r.Method, node.Name+qmPath, string(body))
		}
		data, code, ct, err := s.pc.Do(r.Context(), r.Method, node.Endpoint, node.AdminToken, qmPath, body)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "节点不可达: " + err.Error()})
			return
		}
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.WriteHeader(code)
		_, _ = w.Write(data)
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	nodeID, _ := strconv.ParseInt(r.URL.Query().Get("node_id"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.st.RecentMetrics(r.Context(), nodeID, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListAlerts(r.Context(), 100)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleAlertSub(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/api/alerts/")
	idStr = strings.TrimSuffix(idStr, "/resolve")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid alert id"})
		return
	}
	_ = s.st.ResolveAlert(r.Context(), id)
	s.st.AddAudit(r.Context(), currentClaims(r).Username, "alert.resolve", idStr, "确认告警")
	writeJSON(w, http.StatusOK, map[string]string{"status": "resolved"})
}

func (s *Server) handleAudits(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListAudits(r.Context(), 100)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	c := currentClaims(r)
	switch r.Method {
	case http.MethodGet:
		list, err := s.st.ListUsers(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, list)
	case http.MethodPost:
		if c.Role != "admin" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "仅管理员可创建用户"})
			return
		}
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Role     string `json:"role"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Username == "" || req.Password == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "用户名与密码不能为空"})
			return
		}
		if req.Role == "" {
			req.Role = "operator"
		}
		u, err := s.st.CreateUser(r.Context(), req.Username, HashPassword(req.Password), req.Role)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.st.AddAudit(r.Context(), c.Username, "user.create", u.Username, "role="+u.Role)
		writeJSON(w, http.StatusCreated, u)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleUserSub(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "DELETE only"})
		return
	}
	c := currentClaims(r)
	if c.Role != "admin" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "仅管理员可删除用户"})
		return
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/users/"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid user id"})
		return
	}
	_ = s.st.DeleteUser(r.Context(), id)
	s.st.AddAudit(r.Context(), c.Username, "user.delete", strconv.FormatInt(id, 10), "删除用户")
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
