// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
)

// SecurityPolicy defines hot-reloadable access control rules for publishing,
// playing, and IP/CIDR filtering.
type SecurityPolicy struct {
	// PublishTokens lists allowed tokens/users for publishing (empty = allow all).
	PublishTokens []string `json:"publish_tokens"`
	// PlayTokens lists allowed tokens/users for playing (empty = allow all).
	PlayTokens []string `json:"play_tokens"`
	// AllowIPs lists allowed client IPs or CIDRs (empty = allow all except DenyIPs).
	AllowIPs []string `json:"allow_ips"`
	// DenyIPs lists blocked client IPs or CIDRs (always takes precedence).
	DenyIPs []string `json:"deny_ips"`
}

// SecurityStats tracks cumulative policy enforcement counters.
type SecurityStats struct {
	IPDenied      int64 `json:"ip_denied"`
	PublishDenied int64 `json:"publish_denied"`
	PlayDenied    int64 `json:"play_denied"`
}

// SecurityManager evaluates IP/CIDR and publish/play token rules safely across
// concurrent requests and supports live updates via the Control API.
type SecurityManager struct {
	mu       sync.RWMutex
	policy   SecurityPolicy
	filePath string
	pubSet   map[string]struct{}
	playSet  map[string]struct{}
	allow    []*net.IPNet
	deny     []*net.IPNet

	ipDenied      atomic.Int64
	publishDenied atomic.Int64
	playDenied    atomic.Int64
}

// NewSecurityManager creates a SecurityManager with an initial policy.
func NewSecurityManager(initial SecurityPolicy) *SecurityManager {
	sm := &SecurityManager{}
	sm.Update(initial)
	return sm
}

// SetPersistFile binds a JSON file path so policy updates survive restarts.
// If the file already exists, its policy is loaded immediately.
func (sm *SecurityManager) SetPersistFile(path string) error {
	if path == "" {
		return nil
	}
	sm.mu.Lock()
	sm.filePath = path
	sm.mu.Unlock()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var p SecurityPolicy
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	sm.Update(p)
	return nil
}

// Update replaces the active security policy atomically and persists it if configured.
func (sm *SecurityManager) Update(p SecurityPolicy) {
	pubSet := make(map[string]struct{}, len(p.PublishTokens))
	for _, t := range p.PublishTokens {
		if t = strings.TrimSpace(t); t != "" {
			pubSet[t] = struct{}{}
		}
	}
	playSet := make(map[string]struct{}, len(p.PlayTokens))
	for _, t := range p.PlayTokens {
		if t = strings.TrimSpace(t); t != "" {
			playSet[t] = struct{}{}
		}
	}
	allow := parseCIDRs(p.AllowIPs)
	deny := parseCIDRs(p.DenyIPs)

	sm.mu.Lock()
	sm.policy = p
	sm.pubSet = pubSet
	sm.playSet = playSet
	sm.allow = allow
	sm.deny = deny
	fp := sm.filePath
	sm.mu.Unlock()

	if fp != "" {
		if b, err := json.MarshalIndent(p, "", "  "); err == nil {
			_ = os.WriteFile(fp, b, 0o600)
		}
	}
}

// Policy returns a copy of the current policy.
func (sm *SecurityManager) Policy() SecurityPolicy {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	return sm.policy
}

// Stats returns cumulative denial counters.
func (sm *SecurityManager) Stats() SecurityStats {
	return SecurityStats{
		IPDenied:      sm.ipDenied.Load(),
		PublishDenied: sm.publishDenied.Load(),
		PlayDenied:    sm.playDenied.Load(),
	}
}

// CheckIP reports whether remoteAddr (host:port or raw IP) is permitted.
func (sm *SecurityManager) CheckIP(remoteAddr string) bool {
	ip := extractIP(remoteAddr)
	sm.mu.RLock()
	deny := sm.deny
	allow := sm.allow
	sm.mu.RUnlock()

	if ip == nil {
		return len(allow) == 0
	}
	for _, n := range deny {
		if n.Contains(ip) {
			sm.ipDenied.Add(1)
			return false
		}
	}
	if len(allow) == 0 {
		return true
	}
	for _, n := range allow {
		if n.Contains(ip) {
			return true
		}
	}
	sm.ipDenied.Add(1)
	return false
}

// CheckPublish validates both IP ACL and publish token.
func (sm *SecurityManager) CheckPublish(remoteAddr, token string) bool {
	if !sm.CheckIP(remoteAddr) {
		return false
	}
	sm.mu.RLock()
	pubSet := sm.pubSet
	sm.mu.RUnlock()
	if len(pubSet) == 0 {
		return true
	}
	if _, ok := pubSet[strings.TrimSpace(token)]; ok {
		return true
	}
	sm.publishDenied.Add(1)
	return false
}

// CheckPlay validates both IP ACL and play token.
func (sm *SecurityManager) CheckPlay(remoteAddr, token string) bool {
	if !sm.CheckIP(remoteAddr) {
		return false
	}
	sm.mu.RLock()
	playSet := sm.playSet
	sm.mu.RUnlock()
	if len(playSet) == 0 {
		return true
	}
	if _, ok := playSet[strings.TrimSpace(token)]; ok {
		return true
	}
	sm.playDenied.Add(1)
	return false
}

// Middleware wraps an HTTP media handler with IP ACL and publish/play token checks.
func (sm *SecurityManager) Middleware(isPublish func(*http.Request) bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := extractToken(r)
		if isPublish != nil && isPublish(r) {
			if !sm.CheckPublish(r.RemoteAddr, token) {
				http.Error(w, "forbidden: publish denied by security policy", http.StatusForbidden)
				return
			}
		} else {
			if !sm.CheckPlay(r.RemoteAddr, token) {
				http.Error(w, "forbidden: play denied by security policy", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func extractToken(r *http.Request) string {
	if q := r.URL.Query().Get("token"); q != "" {
		return q
	}
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	}
	return ""
}

func extractIP(remoteAddr string) net.IP {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	return net.ParseIP(strings.TrimSpace(host))
}

func parseCIDRs(items []string) []*net.IPNet {
	var out []*net.IPNet
	for _, raw := range items {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if !strings.Contains(s, "/") {
			ip := net.ParseIP(s)
			if ip == nil {
				continue
			}
			bits := 32
			if ip.To4() == nil {
				bits = 128
			}
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		if _, ipnet, err := net.ParseCIDR(s); err == nil {
			out = append(out, ipnet)
		}
	}
	return out
}

// handleSecurityAPI handles GET/PUT /api/v1/security.
func (sm *SecurityManager) handleSecurityAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.Method {
	case http.MethodGet:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"policy": sm.Policy(),
			"stats":  sm.Stats(),
		})
	case http.MethodPut, http.MethodPost:
		var p SecurityPolicy
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
			return
		}
		sm.Update(p)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "updated",
			"policy": sm.Policy(),
			"stats":  sm.Stats(),
		})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}
