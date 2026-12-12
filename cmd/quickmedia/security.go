// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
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
	// AdminTokens lists tokens allowed on the management plane: the Control API,
	// the security policy endpoint, metrics, and cluster control
	// (empty = allow all). Keeping it separate from the push and pull lists is
	// what stops a camera-side token from being able to rewrite the policy.
	AdminTokens []string `json:"admin_tokens"`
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
	AdminDenied   int64 `json:"admin_denied"`
}

// SecurityManager evaluates IP/CIDR and publish/play/admin token rules safely
// across concurrent requests and supports live updates via the Control API.
type SecurityManager struct {
	mu       sync.RWMutex
	policy   SecurityPolicy
	filePath string
	pubSet   map[string]struct{}
	playSet  map[string]struct{}
	adminSet map[string]struct{}
	allow    []*net.IPNet
	deny     []*net.IPNet

	ipDenied      atomic.Int64
	publishDenied atomic.Int64
	playDenied    atomic.Int64
	adminDenied   atomic.Int64
}

// NewSecurityManager creates a SecurityManager with an initial policy.
// Programmatic policies are assumed to have been validated at their boundary.
func NewSecurityManager(initial SecurityPolicy) *SecurityManager {
	sm := &SecurityManager{}
	_ = sm.Update(initial)
	return sm
}

// Validate checks every IP/CIDR rule. Silently dropping a typo such as
// 10.0.0.0/33 would turn an intended deny/allow rule into a different policy.
func (p SecurityPolicy) Validate() error {
	for field, items := range map[string][]string{
		"allow_ips": p.AllowIPs,
		"deny_ips":  p.DenyIPs,
	} {
		for _, raw := range items {
			s := strings.TrimSpace(raw)
			if s == "" {
				continue
			}
			if strings.Contains(s, "/") {
				if _, _, err := net.ParseCIDR(s); err != nil {
					return fmt.Errorf("%s: invalid CIDR %q: %w", field, raw, err)
				}
				continue
			}
			if net.ParseIP(s) == nil {
				return fmt.Errorf("%s: invalid IP %q", field, raw)
			}
		}
	}
	return nil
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
		return fmt.Errorf("parse security file %s: %w", path, err)
	}
	if err := p.Validate(); err != nil {
		return fmt.Errorf("validate security file %s: %w", path, err)
	}
	return sm.Update(p)
}

// Update replaces the active security policy atomically and persists it if configured.
// Validation or persistence failure leaves the previous policy active.
func (sm *SecurityManager) Update(p SecurityPolicy) error {
	if err := p.Validate(); err != nil {
		return err
	}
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
	adminSet := make(map[string]struct{}, len(p.AdminTokens))
	for _, t := range p.AdminTokens {
		if t = strings.TrimSpace(t); t != "" {
			adminSet[t] = struct{}{}
		}
	}
	allow := parseCIDRs(p.AllowIPs)
	deny := parseCIDRs(p.DenyIPs)

	sm.mu.RLock()
	fp := sm.filePath
	sm.mu.RUnlock()
	if fp != "" {
		b, err := json.MarshalIndent(p, "", "  ")
		if err != nil {
			return fmt.Errorf("encode security policy: %w", err)
		}
		dir := filepath.Dir(fp)
		tmp, err := os.CreateTemp(dir, ".security-*.tmp")
		if err != nil {
			return fmt.Errorf("create security policy temp file: %w", err)
		}
		tmpName := tmp.Name()
		defer os.Remove(tmpName)
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("chmod security policy: %w", err)
		}
		if _, err := tmp.Write(b); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("write security policy: %w", err)
		}
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("sync security policy: %w", err)
		}
		if err := tmp.Close(); err != nil {
			return fmt.Errorf("close security policy: %w", err)
		}
		if err := os.Rename(tmpName, fp); err != nil {
			return fmt.Errorf("replace security policy %s: %w", fp, err)
		}
	}

	sm.mu.Lock()
	sm.policy = p
	sm.pubSet = pubSet
	sm.playSet = playSet
	sm.adminSet = adminSet
	sm.allow = allow
	sm.deny = deny
	sm.mu.Unlock()
	return nil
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
		AdminDenied:   sm.adminDenied.Load(),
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

// AllowedTokens returns a copy of the currently valid publish or play tokens.
// RTSP uses these candidates to verify standard Basic/Digest credentials; the
// policy is checked again through CheckPublish/CheckPlay after verification.
func (sm *SecurityManager) AllowedTokens(publish bool) []string {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	set := sm.playSet
	if publish {
		set = sm.pubSet
	}
	tokens := make([]string, 0, len(set))
	for token := range set {
		tokens = append(tokens, token)
	}
	return tokens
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

// CheckAdmin validates both IP ACL and the admin token. The admin plane is the
// only one that can rewrite the security policy, so a caller holding a media
// token must never satisfy it.
func (sm *SecurityManager) CheckAdmin(remoteAddr, token string) bool {
	if !sm.CheckIP(remoteAddr) {
		return false
	}
	sm.mu.RLock()
	adminSet := sm.adminSet
	sm.mu.RUnlock()
	if len(adminSet) == 0 {
		return true
	}
	if _, ok := adminSet[strings.TrimSpace(token)]; ok {
		return true
	}
	sm.adminDenied.Add(1)
	return false
}

// IPMiddleware applies only the IP/CIDR policy to management endpoints. It is
// deliberately separate from media tokens: paths/metrics/pull/cluster APIs do
// not become playable streams, but they must not bypass deny_ips/allow_ips.
func (sm *SecurityManager) IPMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !sm.CheckIP(r.RemoteAddr) {
			http.Error(w, "forbidden: address denied by security policy", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// AdminMiddleware applies the IP/CIDR policy and the admin token to the
// management plane. It is the one middleware that gates the Control API, the
// security policy endpoint, metrics and cluster control, all of which can
// change server state rather than just consume media. The admin token is
// checked on the same bearer/query channel as media tokens, but against the
// admin set rather than the push or pull set, so a camera credential never
// grants management rights by accident.
func (sm *SecurityManager) AdminMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !sm.CheckAdmin(r.RemoteAddr, extractToken(r)) {
			http.Error(w, "forbidden: admin token required", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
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
		if err := sm.Update(p); err != nil {
			http.Error(w, "security policy rejected: "+err.Error(), http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "updated",
			"policy": sm.Policy(),
			"stats":  sm.Stats(),
		})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}
