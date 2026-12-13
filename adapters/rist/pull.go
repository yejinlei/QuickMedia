// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package rist

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/url"
	"sync"
	"time"

	"github.com/yejinlei/quickmedia/adapters/mpegts"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/pull"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

func init() {
	pull.Register(puller{})
}

// puller implements pull.Puller for RIST. RIST carries MPEG-TS inside RTP, so
// pulling it is the client half of the server transport: dial the upstream
// sender, feed its RTP datagrams through the same reorder session the server
// uses, and demux the reassembled TS into the kernel path manager.
type puller struct{}

func (puller) Scheme() string { return "rist" }

// Pull dials the upstream RIST sender and blocks until the stream ends or ctx is
// canceled.
//
// Unlike the server, which binds and waits for a sender to appear, the puller
// dials the upstream address and reads its datagrams. The upstream sender is the
// counterpart of our own server: it ships RTP over UDP, so a connected UDP socket
// is the whole transport. A gap in the received sequence numbers is answered
// with a Generic NACK, which is the retransmission half of the protocol.
func (puller) Pull(ctx context.Context, mgr *path.Manager, source, localPath string, onRunning func()) error {
	u, err := url.Parse(source)
	if err != nil {
		return fmt.Errorf("rist: parse source: %w", err)
	}
	addr := u.Host
	if addr == "" {
		return fmt.Errorf("rist: source missing host:port: %q", source)
	}
	uaddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return fmt.Errorf("rist: parse source %s: %w", addr, err)
	}
	conn, err := net.DialUDP("udp", nil, uaddr)
	if err != nil {
		return fmt.Errorf("rist: dial %s: %w", source, err)
	}
	defer conn.Close()

	var (
		mu  sync.Mutex
		w   stream.StreamWriter
		pub *pull.Publisher
	)
	demux := mpegts.NewDemuxer(
		func(tracks []*stream.Track) error {
			p, err := pull.NewPublisher(ctx, mgr, localPath, source, tracks)
			if err != nil {
				return err
			}
			mu.Lock()
			pub = p
			w = p.Writer()
			mu.Unlock()
			return nil
		},
		func(u *stream.Unit) error {
			mu.Lock()
			ww := w
			mu.Unlock()
			if ww == nil {
				u.Release()
				return nil
			}
			return ww.WriteUnit(u)
		},
	)
	defer demux.Flush()
	defer func() {
		mu.Lock()
		p := pub
		mu.Unlock()
		if p != nil {
			p.Close()
		}
	}()

	sess := NewSession(uaddr.String(), Lifecycle{}, func(tsBytes []byte) {
		_ = demux.Feed(tsBytes)
	})
	defer sess.Close()

	// Gap tracking for Generic NACK. RIST is unordered in practice, so the
	// receiver must remember the highest sequence seen and ask for anything it
	// skipped over.
	var (
		haveSeq bool
		maxSeq  uint16
	)
	nack := func(missing []uint16) {
		if len(missing) == 0 {
			return
		}
		pkt := EncodeNACK(0, 0, missing[0], 0)
		for _, s := range missing[1:] {
			pkt = append(pkt, EncodeNACK(0, 0, s, 0)...)
		}
		_, _ = conn.Write(pkt)
	}

	if onRunning != nil {
		onRunning()
	}

	buf := make([]byte, 2048)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, err := conn.Read(buf)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return err
		}
		datagram := append([]byte(nil), buf[:n]...)
		if len(datagram) < rtpHeaderSize {
			continue
		}
		if datagram[0]>>6 != 2 {
			continue // RTCP / control
		}
		seq := binary.BigEndian.Uint16(datagram[2:4])
		if haveSeq {
			gap := int(seq) - int(maxSeq)
			if gap > 0 && gap < reorderWindowPackets {
				var missing []uint16
				for i := 1; i < gap; i++ {
					missing = append(missing, maxSeq+uint16(i))
				}
				nack(missing)
			}
		}
		if seq > maxSeq || !haveSeq {
			maxSeq = seq
			haveSeq = true
		}
		if _, err := sess.FeedRTP(datagram); err != nil {
			return err
		}
		sess.MarkActive()
	}
}

// reorderWindowPackets bounds how far ahead a skipped sequence is worth NACKing.
// Beyond this the packet is simply lost rather than a wraparound.
const reorderWindowPackets = 1024
