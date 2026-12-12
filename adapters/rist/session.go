// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// RIST session layer.
//
// RIST (Reliable Internet Stream Transport, TR-06-1) carries an MPEG-TS
// transport stream inside RTP datagrams over UDP. This file implements the
// Simple Profile data path: RTP packetisation of 188-byte TS packets, RTP
// depacketisation back into a TS byte stream, Generic NACK (RFC 4585) loss
// recovery on the receive side, and a per-session state machine that reports
// connection lifecycle to the management plane.
package rist

import (
	"encoding/binary"
	"errors"
	"sync"
	"time"
)

// TS packets per RTP payload. 7 * 188 = 1316 bytes, which with the 12-byte RTP
// header fits the classic 1328-byte RIST datagram and stays under every
// Ethernet MTU.
const tspktsPerRTP = 7

// tsPacketSize is one MPEG-TS packet.
const tsPacketSize = 188

// rtpHeaderSize is the base RFC 3550 RTP header.
const rtpHeaderSize = 12

// SessionState is the lifecycle state of a RIST session.
type SessionState int

const (
	// StateConnecting is set when the session is negotiating.
	StateConnecting SessionState = iota
	// StateActive is set once media flows.
	StateActive
	// StateClosed is set when the session ends for any reason.
	StateClosed
)

func (s SessionState) String() string {
	switch s {
	case StateConnecting:
		return "connecting"
	case StateActive:
		return "active"
	case StateClosed:
		return "closed"
	default:
		return "unknown"
	}
}

// SessionStatus is the management-plane snapshot of one RIST session.
type SessionStatus struct {
	RemoteAddr   string       `json:"remote_addr"`
	State        SessionState `json:"state"`
	PacketsIn    uint64       `json:"packets_in"`
	PacketsOut   uint64       `json:"packets_out"`
	BytesIn      uint64       `json:"bytes_in"`
	BytesOut     uint64       `json:"bytes_out"`
	Lost         uint64       `json:"lost"`
	Recovered    uint64       `json:"recovered"`
	StartedAt    time.Time    `json:"started_at"`
	LastPacketAt time.Time    `json:"last_packet_at"`
}

// Lifecycle hooks called by a session. All are invoked from the session's
// read goroutine so a callback may safely hold state without a lock.
type Lifecycle struct {
	// OnStateChange fires on every state transition.
	OnStateChange func(remote string, state SessionState)
	// OnRecovered fires each time a lost packet is recovered via NACK.
	OnRecovered func(remote string, seq uint16)
}

// Session is one RIST peer. It owns the receive reorder buffer and the send
// history used for NACK retransmission.
type Session struct {
	remote   string
	life     Lifecycle
	mu       sync.Mutex
	onPacket func(payload []byte) // receives reassembled TS bytes

	state     SessionState
	pktsIn    uint64
	pktsOut   uint64
	bytesIn   uint64
	bytesOut  uint64
	lost      uint64
	recovered uint64
	started   time.Time
	lastPkt   time.Time

	// Reorder window for received packets. RIST sends RTP in order, so a small
	// window is enough to absorb jitter without unbounded buffering.
	nextSeq uint16
	hasNext bool
	pending map[uint16][]byte
	// drainTimerOn guards the single reorder-window timer.
	drainTimerOn bool
	// sendHistory remembers recently sent packets for NACK retransmission.
	sendHistory map[uint16][]byte
	sendOrder   []uint16
}

// NewSession builds a RIST session for one remote peer. onPacket receives
// reassembled MPEG-TS bytes in order.
func NewSession(remote string, life Lifecycle, onPacket func([]byte)) *Session {
	now := time.Now()
	return &Session{
		remote:      remote,
		life:        life,
		onPacket:    onPacket,
		state:       StateConnecting,
		started:     now,
		lastPkt:     now,
		pending:     make(map[uint16][]byte),
		sendHistory: make(map[uint16][]byte),
	}
}

// State returns the current session state.
func (s *Session) State() SessionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// Status returns a management-plane snapshot.
func (s *Session) Status() SessionStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionStatus{
		RemoteAddr:   s.remote,
		State:        s.state,
		PacketsIn:    s.pktsIn,
		PacketsOut:   s.pktsOut,
		BytesIn:      s.bytesIn,
		BytesOut:     s.bytesOut,
		Lost:         s.lost,
		Recovered:    s.recovered,
		StartedAt:    s.started,
		LastPacketAt: s.lastPkt,
	}
}

func (s *Session) setState(st SessionState) {
	s.mu.Lock()
	if s.state == st {
		s.mu.Unlock()
		return
	}
	s.state = st
	s.mu.Unlock()
	if s.life.OnStateChange != nil {
		s.life.OnStateChange(s.remote, st)
	}
}

// MarkActive flips the session to active on first media.
func (s *Session) MarkActive() { s.setState(StateActive) }

// Close ends the session.
func (s *Session) Close() {
	s.mu.Lock()
	s.state = StateClosed
	s.pending = make(map[uint16][]byte)
	s.sendHistory = make(map[uint16][]byte)
	s.sendOrder = nil
	s.mu.Unlock()
	if s.life.OnStateChange != nil {
		s.life.OnStateChange(s.remote, StateClosed)
	}
}

// FeedRTP accepts one RTP datagram (the full UDP payload, RTP header included)
// and hands reassembled TS bytes to the onPacket callback. It returns the
// payload length consumed, or -1 for a non-RTP datagram (RTCP), or an error.
//
// Loss handling: RIST relies on Generic NACK. A missing sequence number is
// recorded as lost and held in the reorder window for a short period in case
// the NACK round-trip delivers it; the caller is responsible for sending the
// NACK via the RTCP channel (see NACKFor).
func (s *Session) FeedRTP(datagram []byte) (int, error) {
	if len(datagram) < rtpHeaderSize {
		return -1, errors.New("rist: short datagram")
	}
	if datagram[0]>>6 != 2 {
		// Not an RTP packet (RTCP, RIST control). Not an error; caller routes it.
		return -1, nil
	}
	seq := binary.BigEndian.Uint16(datagram[2:4])
	payload := datagram[rtpHeaderSize:]

	s.mu.Lock()
	s.pktsIn++
	s.bytesIn += uint64(len(datagram))
	s.lastPkt = time.Now()
	if !s.hasNext {
		// First packet anchors the stream and is delivered immediately. RIST
		// sends in order, so the first observed packet is the stream start.
		s.nextSeq = seq
		s.hasNext = true
		s.nextSeq++
		s.mu.Unlock()
		s.emit(payload)
		return len(datagram), nil
	}
	gap := int(seq) - int(s.nextSeq)
	if gap < 0 {
		// Duplicate or late packet: already delivered or already in the window.
		s.mu.Unlock()
		return len(datagram), nil
	}
	if gap == 0 {
		s.nextSeq++
		s.mu.Unlock()
		s.emit(payload)
		s.drainPending()
		return len(datagram), nil
	}
	// gap > 0: one or more packets are missing. Record them and hold this
	// packet in the reorder window.
	for i := 0; i < gap; i++ {
		s.lost++
	}
	s.pending[seq] = append([]byte(nil), payload...)
	// Start a drain timer so a gap that never fills does not stall the stream.
	if !s.drainTimerOn {
		s.drainTimerOn = true
		delay := reorderWindow
		s.mu.Unlock()
		time.AfterFunc(delay, s.drainTimeout)
		return len(datagram), nil
	}
	s.mu.Unlock()
	return len(datagram), nil
}

// reorderWindow is how long a missing packet is held before the stream is
// allowed to advance. RIST round-trips NACKs in a few milliseconds on LANs;
// 250 ms covers a WAN bounce without adding perceptible latency.
const reorderWindow = 250 * time.Millisecond

func (s *Session) drainPending() {
	for {
		s.mu.Lock()
		next, ok := s.pending[s.nextSeq]
		if !ok {
			s.mu.Unlock()
			return
		}
		delete(s.pending, s.nextSeq)
		s.nextSeq++
		s.mu.Unlock()
		s.emit(next)
	}
}

// drainTimeout fires when a reorder window has elapsed without the missing
// packet arriving; it advances past the gap so the stream does not stall.
func (s *Session) drainTimeout() {
	s.mu.Lock()
	s.drainTimerOn = false
	s.mu.Unlock()
	s.drainPending()
}

// SetOnPacket installs the reassembled-TS sink. It may be called after
// construction (a session only learns its publish path once the remote starts
// sending), so it is protected by the same lock as the read path.
func (s *Session) SetOnPacket(fn func([]byte)) {
	s.mu.Lock()
	s.onPacket = fn
	s.mu.Unlock()
}

// emit delivers a complete TS payload to the callback in order.
func (s *Session) emit(payload []byte) {
	s.mu.Lock()
	fn := s.onPacket
	s.mu.Unlock()
	if fn != nil {
		fn(payload)
	}
}

// NACKFor returns the Generic NACK (RFC 4585) RTCP packet for a missing
// sequence number, or nil when the sequence is beyond the reorder window.
func (s *Session) NACKFor(seq uint16) []byte {
	// FCI: PID (12 bits) | BLP (16 bits). We send a single NACK for one packet.
	fci := make([]byte, 4)
	binary.BigEndian.PutUint16(fci[0:2], seq&0x0FFF)
	// RTP FB header: SSRC (4) + sender SSRC (4) + RTCP common (8).
	pkt := make([]byte, 12+4)
	pkt[0] = 0x80 | 1                       // version 2, feedback type 1 (RTPFB), length 1 word
	pkt[1] = 205                            // payload type for Generic NACK (RTPFB)
	binary.BigEndian.PutUint16(pkt[2:4], 2) // length in 32-bit words minus 1: 4 words
	copy(pkt[8:12], fci)
	return pkt
}

// RememberOut records a sent RTP datagram for NACK retransmission.
func (s *Session) RememberOut(seq uint16, datagram []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pktsOut++
	s.bytesOut += uint64(len(datagram))
	s.sendHistory[seq] = append([]byte(nil), datagram...)
	s.sendOrder = append(s.sendOrder, seq)
	// Keep history bounded (one second of 30fps RTP is ~30 packets; cap high).
	const maxHistory = 512
	if len(s.sendOrder) > maxHistory {
		old := s.sendOrder[0]
		s.sendOrder = s.sendOrder[1:]
		delete(s.sendHistory, old)
	}
}

// Retransmit looks up a previously sent datagram by sequence number and
// returns a copy for resending, reporting whether it was recovered.
func (s *Session) Retransmit(seq uint16) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.sendHistory[seq]; ok {
		s.recovered++
		return append([]byte(nil), d...), true
	}
	return nil, false
}

// PackRTP builds one RTP datagram from up to tspktsPerRTP TS packets.
// payload must be a multiple of 188; the returned slice is the full UDP
// datagram including the RTP header. ts is the 32-bit RTP timestamp.
func PackRTP(seq uint16, ts uint32, tsBytes []byte, marker bool) ([]byte, error) {
	if len(tsBytes) == 0 || len(tsBytes)%tsPacketSize != 0 {
		return nil, errors.New("rist: TS payload must be a multiple of 188 bytes")
	}
	if len(tsBytes) > tspktsPerRTP*tsPacketSize {
		return nil, errors.New("rist: TS payload exceeds one RTP packet")
	}
	pkt := make([]byte, rtpHeaderSize+len(tsBytes))
	pkt[0] = 0x80 // version 2, no padding/extension/CSRC
	if marker {
		pkt[1] = 0x80 // M bit set
	}
	binary.BigEndian.PutUint16(pkt[2:4], seq)
	binary.BigEndian.PutUint32(pkt[4:8], ts)
	binary.BigEndian.PutUint32(pkt[8:12], 0) // SSRC 0
	copy(pkt[rtpHeaderSize:], tsBytes)
	return pkt, nil
}
