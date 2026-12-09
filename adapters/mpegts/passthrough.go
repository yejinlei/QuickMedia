// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package mpegts

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"time"
)

// PassthroughHub broadcasts raw 188-byte MPEG-TS chunks from one ingest to
// multiple egress sinks without demuxing or remuxing (zero-demux TS passthrough).
type PassthroughHub struct {
	mu   sync.RWMutex
	subs map[chan []byte]struct{}
}

// NewPassthroughHub creates a raw MPEG-TS passthrough broadcaster.
func NewPassthroughHub() *PassthroughHub {
	return &PassthroughHub{
		subs: make(map[chan []byte]struct{}),
	}
}

// Subscribe attaches a non-blocking buffered channel for raw TS chunks.
func (h *PassthroughHub) Subscribe(bufSize int) (<-chan []byte, func()) {
	if bufSize <= 0 {
		bufSize = 64
	}
	ch := make(chan []byte, bufSize)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if _, ok := h.subs[ch]; ok {
			delete(h.subs, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
}

// Broadcast fans out a raw TS chunk to all subscribers, dropping for slow
// consumers rather than stalling ingest.
func (h *PassthroughHub) Broadcast(chunk []byte) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	delivered := 0
	for ch := range h.subs {
		select {
		case ch <- chunk:
			delivered++
		default:
		}
	}
	return delivered
}

// ParseRTPPacket parses a standard RFC 3550 RTP datagram and returns its
// sequence number, timestamp, marker bit, and payload slice.
func ParseRTPPacket(pkt []byte) (seq uint16, ts uint32, marker bool, payload []byte, err error) {
	if len(pkt) < 12 {
		return 0, 0, false, nil, errors.New("rtp: packet shorter than 12 bytes")
	}
	if (pkt[0] >> 6) != 2 {
		return 0, 0, false, nil, errors.New("rtp: unsupported version")
	}
	csrcCount := int(pkt[0] & 0x0F)
	hasExt := (pkt[0] & 0x10) != 0
	hasPad := (pkt[0] & 0x20) != 0
	marker = (pkt[1] & 0x80) != 0
	seq = binary.BigEndian.Uint16(pkt[2:4])
	ts = binary.BigEndian.Uint32(pkt[4:8])

	off := 12 + csrcCount*4
	if off > len(pkt) {
		return 0, 0, false, nil, errors.New("rtp: truncated CSRC list")
	}
	if hasExt {
		if off+4 > len(pkt) {
			return 0, 0, false, nil, errors.New("rtp: truncated extension header")
		}
		extWords := int(binary.BigEndian.Uint16(pkt[off+2 : off+4]))
		off += 4 + extWords*4
		if off > len(pkt) {
			return 0, 0, false, nil, errors.New("rtp: truncated extension payload")
		}
	}
	end := len(pkt)
	if hasPad && end > off {
		pad := int(pkt[end-1])
		if pad > end-off {
			return 0, 0, false, nil, errors.New("rtp: invalid padding")
		}
		end -= pad
	}
	return seq, ts, marker, pkt[off:end], nil
}

// RawRTPReceiver listens for raw RTP over UDP datagrams and invokes onPacket.
type RawRTPReceiver struct {
	conn   *net.UDPConn
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// StartRawRTPReceiver binds a UDP port for Raw RTP ingest.
func StartRawRTPReceiver(ctx context.Context, addr string, onPacket func(seq uint16, ts uint32, marker bool, payload []byte)) (*RawRTPReceiver, error) {
	uaddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp", uaddr)
	if err != nil {
		return nil, err
	}
	rctx, cancel := context.WithCancel(ctx)
	r := &RawRTPReceiver{conn: conn, cancel: cancel}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		buf := make([]byte, 2048)
		for {
			_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				if rctx.Err() != nil {
					return
				}
				if ne, ok := err.(net.Error); ok && ne.Timeout() {
					continue
				}
				return
			}
			seq, ts, marker, pl, perr := ParseRTPPacket(buf[:n])
			if perr == nil && onPacket != nil {
				onPacket(seq, ts, marker, append([]byte(nil), pl...))
			}
		}
	}()
	return r, nil
}

// Addr returns the bound UDP address.
func (r *RawRTPReceiver) Addr() string { return r.conn.LocalAddr().String() }

// Close stops the receiver.
func (r *RawRTPReceiver) Close() error {
	r.cancel()
	err := r.conn.Close()
	r.wg.Wait()
	return err
}
