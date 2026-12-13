// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package gb28181

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// gbSipConfig carries the GB/T 28181 identity QuickMedia presents and the
// device it pulls from.
type gbSipConfig struct {
	// DeviceID is the platform's own GB/T 28181 server id, e.g.
	// 34020000002000000001. It is the From display name.
	DeviceID string
	// Domain is the SIP domain (the device's server id, e.g. 34020000002000000000).
	Domain string
	// Password is the device's password, used for the GB/T 28181 digest.
	Password string
	// Realm is the digest realm; defaults to Domain.
	Realm string
	// Username is the digest username; defaults to DeviceID.
	Username string
	// Channel is the video channel id to invite, e.g. 34020000001320000001.
	Channel string
	// CatalogID is the catalog id sent before the INVITE; defaults to Channel.
	CatalogID string
}

// gbSipClient is the SIP transaction stack QuickMedia runs as a UAC against a
// GB/T 28181 device when pulling its stream. QuickMedia is the platform in this
// direction: it registers with the device's SIP server, invites the device's
// video channel to a local RTP port, then receives the PS-over-RTP stream the
// device sends back.
//
// The stack owns the REGISTER/INVITE/ACK/BYE transaction pairing and the two
// sockets (SIP signaling and RTP media). Responses are matched back to their
// request by the Via branch, which is what keeps the two REGISTER attempts and
// the INVITE from delivering to each other.
type gbSipClient struct {
	cfg gbSipConfig

	sigConn *net.UDPConn
	rtpConn *net.UDPConn

	// sigAddr is the device's SIP signaling address (host:port).
	sigAddr string

	mu       sync.Mutex
	cseq     int
	branchID int
	callID   string
	trans    map[string]*gbTrans // by Via branch
	done     chan error
	errOnce  sync.Once
	err      error
}

// gbTrans is one SIP transaction: the Via branch it is keyed on, the response
// it received, and the dialog identifiers an INVITE transaction ends up
// carrying.
type gbTrans struct {
	branch string
	cseq   int
	method string
	resp   *SIPMessage
	done   chan struct{}
}

// newGBSipClient builds a client. sigAddr is the device's SIP signaling
// address (host:port).
func newGBSipClient(cfg gbSipConfig, sigAddr string) *gbSipClient {
	return &gbSipClient{
		cfg:     cfg,
		sigAddr: sigAddr,
		trans:   make(map[string]*gbTrans),
		done:    make(chan error, 1),
	}
}

// Start opens the SIP and RTP sockets and begins the SIP read loop. It returns
// the local RTP port the device should send media to.
func (c *gbSipClient) Start(ctx context.Context) (int, error) {
	sig, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return 0, fmt.Errorf("gb28181: sip listen: %w", err)
	}
	c.sigConn = sig

	rtp, err := net.ListenUDP("udp4", &net.UDPAddr{Port: 0})
	if err != nil {
		_ = sig.Close()
		return 0, fmt.Errorf("gb28181: rtp listen: %w", err)
	}
	c.rtpConn = rtp

	go c.readSIP()
	return rtp.LocalAddr().(*net.UDPAddr).Port, nil
}

// readSIP routes responses and in-dialog requests until the socket closes.
func (c *gbSipClient) readSIP() {
	buf := make([]byte, 65536)
	for {
		n, addr, err := c.sigConn.ReadFromUDP(buf)
		if err != nil {
			c.fail(errors.New("gb28181: sip read: " + err.Error()))
			return
		}
		msg, err := ParseSIP(string(buf[:n]))
		if err != nil {
			continue
		}
		if msg.IsResponse {
			c.onResponse(msg)
			continue
		}
		c.onRequest(msg, addr)
	}
}

// onResponse routes a final response to the transaction awaiting it by Via
// branch. Provisional responses (1xx) are ignored.
func (c *gbSipClient) onResponse(msg *SIPMessage) {
	if msg.StatusCode >= 100 && msg.StatusCode < 200 {
		return
	}
	branch := viaBranch(msg.Headers["Via"])
	c.mu.Lock()
	t := c.trans[branch]
	if t != nil {
		t.resp = msg
		delete(c.trans, branch)
		close(t.done)
	}
	c.mu.Unlock()
}

// onRequest answers a request the device sends into our dialog.
func (c *gbSipClient) onRequest(msg *SIPMessage, addr *net.UDPAddr) {
	switch msg.Method {
	case "BYE", "OPTIONS":
		_, _ = c.sigConn.WriteToUDP([]byte(BuildResponse(msg, 200, "OK", "")), addr)
		if msg.Method == "BYE" {
			c.fail(errors.New("gb28181: session ended by remote"))
		}
	case "NOTIFY", "MESSAGE":
		_, _ = c.sigConn.WriteToUDP([]byte(BuildResponse(msg, 200, "OK", "")), addr)
	}
}

func (c *gbSipClient) fail(err error) {
	c.errOnce.Do(func() {
		c.err = err
		close(c.done)
	})
}

func (c *gbSipClient) close() {
	if c.sigConn != nil {
		_ = c.sigConn.Close()
	}
	if c.rtpConn != nil {
		_ = c.rtpConn.Close()
	}
}

// newTransaction renders a SIP request, registers its Via branch, and sends it.
// reuseCallID, when true, reuses the dialog's Call-ID (ACK); when false a fresh
// Call-ID is allocated (REGISTER, INVITE).
func (c *gbSipClient) newTransaction(method, uri, body, contentType string, reuseCallID bool, extra map[string]string) (*gbTrans, error) {
	c.mu.Lock()
	c.cseq++
	cseq := c.cseq
	c.branchID++
	branchID := c.branchID
	if !reuseCallID {
		c.callID = strconv.Itoa(cseq) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36) + "@quickmedia"
	}
	callID := c.callID
	branch := "z9hG4bK-" + strconv.Itoa(branchID)
	c.mu.Unlock()

	var b strings.Builder
	fmt.Fprintf(&b, "%s %s SIP/2.0\r\n", method, uri)
	fmt.Fprintf(&b, "Via: SIP/2.0/UDP %s;branch=%s\r\n", c.sigAddr, branch)
	fmt.Fprintf(&b, "From: %s;tag=%d\r\n", c.from(), cseq)
	fmt.Fprintf(&b, "To: %s\r\n", c.to())
	fmt.Fprintf(&b, "Call-ID: %s\r\n", callID)
	fmt.Fprintf(&b, "CSeq: %d %s\r\n", cseq, method)
	fmt.Fprintf(&b, "Max-Forwards: 70\r\n")
	if body != "" {
		if contentType != "" {
			fmt.Fprintf(&b, "Content-Type: %s\r\n", contentType)
		}
		fmt.Fprintf(&b, "Content-Length: %d\r\n", len(body))
	} else {
		b.WriteString("Content-Length: 0\r\n")
	}
	for k, v := range extra {
		fmt.Fprintf(&b, "%s: %s\r\n", k, v)
	}
	b.WriteString("\r\n")
	b.WriteString(body)

	t := &gbTrans{branch: branch, cseq: cseq, method: method, done: make(chan struct{})}
	c.mu.Lock()
	c.trans[branch] = t
	c.mu.Unlock()

	if err := c.send(b.String()); err != nil {
		c.mu.Lock()
		delete(c.trans, branch)
		c.mu.Unlock()
		return nil, err
	}
	return t, nil
}

func (c *gbSipClient) from() string {
	return fmt.Sprintf("<sip:%s@%s>", c.cfg.DeviceID, c.cfg.Domain)
}

func (c *gbSipClient) to() string {
	ch := c.channel()
	return fmt.Sprintf("<sip:%s@%s>", ch, c.cfg.Domain)
}

func (c *gbSipClient) channel() string {
	if c.cfg.Channel != "" {
		return c.cfg.Channel
	}
	if c.cfg.CatalogID != "" {
		return c.cfg.CatalogID
	}
	return c.cfg.DeviceID
}

func (c *gbSipClient) send(raw string) error {
	host, port := splitHostPort(c.sigAddr)
	_, err := c.sigConn.WriteToUDP([]byte(raw), &net.UDPAddr{IP: net.ParseIP(host), Port: port})
	return err
}

// wait delivers the transaction's response, or times out.
func (c *gbSipClient) wait(ctx context.Context, t *gbTrans, timeout time.Duration) (*SIPMessage, error) {
	select {
	case <-t.done:
		return t.resp, nil
	case err := <-c.done:
		return nil, err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(timeout):
		return nil, fmt.Errorf("gb28181: timeout waiting for %s %d", t.method, t.cseq)
	}
}

// register authenticates with the device's SIP server using GB/T 28181 digest.
func (c *gbSipClient) register(ctx context.Context) error {
	uri := "sip:" + c.cfg.DeviceID + "@" + c.cfg.Domain
	t, err := c.newTransaction("REGISTER", uri, "", "", false, nil)
	if err != nil {
		return err
	}
	resp, err := c.wait(ctx, t, 4)
	if err != nil {
		return err
	}
	if resp == nil {
		return errors.New("gb28181: register no response")
	}
	if resp.StatusCode != 401 && resp.StatusCode != 403 {
		return fmt.Errorf("gb28181: register rejected: %d %s", resp.StatusCode, resp.Reason)
	}

	challenge := resp.Headers["WWW-Authenticate"]
	realm := c.cfg.Realm
	if realm == "" {
		realm = paramValue(challenge, "realm")
	}
	if realm == "" {
		realm = c.cfg.Domain
	}
	nonce := paramValue(challenge, "nonce")
	username := c.cfg.Username
	if username == "" {
		username = c.cfg.DeviceID
	}
	digest := gbDigest(c.cfg.Password, realm, c.cfg.DeviceID)
	auth := fmt.Sprintf(
		`Digest username="%s", realm="%s", nonce="%s", uri="sip:%s@%s", response="%s", algorithm=MD5`,
		username, realm, nonce, c.cfg.DeviceID, c.cfg.Domain, digest)

	t2, err := c.newTransaction("REGISTER", uri, "", "", false, map[string]string{"Authorization": auth})
	if err != nil {
		return err
	}
	resp2, err := c.wait(ctx, t2, 4)
	if err != nil {
		return err
	}
	if resp2 == nil || resp2.StatusCode != 200 {
		return fmt.Errorf("gb28181: register failed: %d", resp2.StatusCode)
	}
	return nil
}

// invite sends INVITE with our SDP offer and ACKs the 200.
func (c *gbSipClient) invite(ctx context.Context, rtpPort int) error {
	uri := "sip:" + c.channel() + "@" + c.cfg.Domain
	sdp := c.buildSDPOffer(rtpPort)
	t, err := c.newTransaction("INVITE", uri, sdp, "application/sdp", false, nil)
	if err != nil {
		return err
	}
	resp, err := c.wait(ctx, t, 6)
	if err != nil {
		return err
	}
	if resp == nil || resp.StatusCode != 200 {
		return fmt.Errorf("gb28181: invite rejected: %d", resp.StatusCode)
	}
	// The 200 establishes the dialog; ACK reuses its Call-ID. ACK is never
	// answered, so it is sent fire-and-forget.
	_, err = c.newTransaction("ACK", uri, "", "", true, nil)
	return err
}

// buildSDPOffer renders the SDP a GB/T 28181 platform sends to a device when
// requesting its video. The offer is recvonly: the device sends media into our
// RTP port. PS is announced as the media format (RTP/AVP, payload type 96).
func (c *gbSipClient) buildSDPOffer(rtpPort int) string {
	var b strings.Builder
	b.WriteString("v=0\r\n")
	fmt.Fprintf(&b, "o=%s 0 0 IN IP4 %s\r\n", c.cfg.DeviceID, c.hostIP())
	b.WriteString("s=Play\r\n")
	fmt.Fprintf(&b, "c=IN IP4 %s\r\n", c.hostIP())
	b.WriteString("t=0 0\r\n")
	fmt.Fprintf(&b, "m=video %d RTP/AVP 96\r\n", rtpPort)
	b.WriteString("a=recvonly\r\n")
	b.WriteString("a=rtpmap:96 PS/90000\r\n")
	return b.String()
}

func (c *gbSipClient) hostIP() string {
	if c.sigConn != nil {
		return c.sigConn.LocalAddr().(*net.UDPAddr).IP.String()
	}
	return "0.0.0.0"
}

// recvRTP reads RTP packets from the device and feeds each packet's payload to
// onPayload. It blocks until ctx is canceled or the socket closes.
func (c *gbSipClient) recvRTP(ctx context.Context, onPayload func([]byte) error) error {
	buf := make([]byte, 65536)
	for {
		n, _, err := c.rtpConn.ReadFromUDP(buf)
		if err != nil {
			return err
		}
		// PS over RTP: skip the RTP header; the payload is the program stream
		// bytes, which the demuxer resyncs on the PS start code.
		payload, err := rtpPayload(buf[:n])
		if err != nil {
			continue
		}
		if err := onPayload(payload); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}
}

// gbDigest computes the GB/T 28181 password digest: MD5(password + realm + deviceID).
func gbDigest(password, realm, deviceID string) string {
	sum := md5.Sum([]byte(password + realm + deviceID))
	return hex.EncodeToString(sum[:])
}

// paramValue pulls a quoted or bare parameter out of a WWW-Authenticate header.
func paramValue(challenge, key string) string {
	for _, part := range strings.Split(challenge, ",") {
		part = strings.TrimSpace(part)
		i := strings.Index(part, "=")
		if i < 0 {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(part[:i]), key) {
			continue
		}
		v := strings.TrimSpace(part[i+1:])
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			return v[1 : len(v)-1]
		}
		return v
	}
	return ""
}

// viaBranch extracts the branch parameter from a Via header. Headers are kept
// case-insensitively and a Via may hold several entries, so the header is
// searched rather than read by name alone.
func viaBranch(via string) string {
	if via == "" {
		return ""
	}
	if i := strings.Index(via, "branch="); i >= 0 {
		rest := via[i+len("branch="):]
		if e := strings.IndexAny(rest, ";,\r\n"); e >= 0 {
			return rest[:e]
		}
		return rest
	}
	return ""
}

// splitHostPort splits a host:port into host and port, defaulting to 5060.
func splitHostPort(hostport string) (string, int) {
	if i := strings.LastIndex(hostport, ":"); i >= 0 {
		if p, err := strconv.Atoi(hostport[i+1:]); err == nil {
			return hostport[:i], p
		}
	}
	return hostport, 5060
}
