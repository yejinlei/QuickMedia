// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package gb28181 implements a lightweight, zero-dependency RFC 3261 SIP core
// message parser/builder and registry adapter for GB/T 28181 surveillance
// integration (REGISTER / INVITE / ACK / BYE + SDP).
package gb28181

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/yejinlei/quickmedia/kernel/registry"
)

// Version is this module's version.
const Version = "0.1.0"

func init() {
	registry.Register(&Adapter{})
}

// Adapter implements registry.Adapter for GB/T 28181 SIP.
type Adapter struct{}

func (a *Adapter) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{
		Name: "gb28181", Version: Version, Type: registry.TAdapter,
		MinKernel: "0.1.0", Priority: 100, Dir: "adapters/gb28181",
	}
}

func (a *Adapter) Schemes() []string            { return []string{"sip", "gb28181"} }
func (a *Adapter) SupportsScheme(s string) bool { return s == "sip" || s == "gb28181" }
func (a *Adapter) CanPublish() bool             { return true }
func (a *Adapter) CanPlay() bool                { return true }
func (a *Adapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("gb28181: use SIP signaling + RTP ingest")
}
func (a *Adapter) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, errors.New("gb28181: use SIP INVITE + RTP egress")
}

// SIPMessage represents a parsed RFC 3261 SIP request or response.
type SIPMessage struct {
	IsResponse bool
	Method     string // REGISTER, INVITE, ACK, BYE, MESSAGE
	URI        string
	StatusCode int
	Reason     string
	Headers    map[string]string
	Body       string
}

// ParseSIP parses a raw RFC 3261 SIP datagram into a SIPMessage.
func ParseSIP(raw string) (*SIPMessage, error) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	parts := strings.SplitN(raw, "\n\n", 2)
	lines := strings.Split(parts[0], "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		return nil, errors.New("sip: empty message")
	}
	msg := &SIPMessage{Headers: make(map[string]string)}
	if len(parts) == 2 {
		msg.Body = parts[1]
	}

	first := strings.SplitN(strings.TrimSpace(lines[0]), " ", 3)
	if len(first) < 3 {
		return nil, errors.New("sip: malformed start line")
	}
	if strings.HasPrefix(first[0], "SIP/") {
		msg.IsResponse = true
		_, _ = fmt.Sscanf(first[1], "%d", &msg.StatusCode)
		msg.Reason = first[2]
	} else {
		msg.Method = first[0]
		msg.URI = first[1]
	}

	for _, line := range lines[1:] {
		if idx := strings.IndexByte(line, ':'); idx > 0 {
			k := strings.TrimSpace(line[:idx])
			v := strings.TrimSpace(line[idx+1:])
			msg.Headers[k] = v
		}
	}
	return msg, nil
}

// BuildResponse constructs a standard RFC 3261 SIP response echoing Via/From/To/Call-ID/CSeq.
func BuildResponse(req *SIPMessage, statusCode int, reason, body string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "SIP/2.0 %d %s\r\n", statusCode, reason)
	for _, h := range []string{"Via", "From", "To", "Call-ID", "CSeq"} {
		if v, ok := req.Headers[h]; ok {
			fmt.Fprintf(&b, "%s: %s\r\n", h, v)
		}
	}
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n", len(body))
	b.WriteString(body)
	return b.String()
}
