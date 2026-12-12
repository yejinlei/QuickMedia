// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package rist implements RIST Simple Profile (VSF TR-06-1): MPEG-TS over RTP
// with RFC 4585 RTCP Generic NACK packet loss recovery and a bounded
// retransmission ring buffer for broadcast weak-network transport.
package rist

import (
	"context"
	"encoding/binary"
	"errors"
	"sync"

	"github.com/yejinlei/quickmedia/kernel/registry"
)

// Version is this module's version.
const Version = "0.1.0"

func init() {
	registry.Register(&Adapter{})
}

// Adapter implements registry.Adapter for RIST.
type Adapter struct{}

func (a *Adapter) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{
		Name: "rist", Version: Version, Type: registry.TAdapter,
		MinKernel: "0.1.0", Priority: 100, Dir: "adapters/rist",
	}
}

func (a *Adapter) Schemes() []string            { return []string{"rist"} }
func (a *Adapter) SupportsScheme(s string) bool { return s == "rist" }
func (a *Adapter) CanPublish() bool             { return true }
func (a *Adapter) CanPlay() bool                { return true }
func (a *Adapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("rist: use RIST RTP+NACK transport")
}
func (a *Adapter) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, errors.New("rist: use RIST RTP+NACK transport")
}

// RetransmitBuffer stores recently sent RTP packets keyed by 16-bit sequence
// number so incoming RTCP NACKs can be served with zero-copy lookups.
type RetransmitBuffer struct {
	mu    sync.RWMutex
	slots [][]byte
	seqs  []uint16
	mask  uint16
}

// NewRetransmitBuffer creates a power-of-two ring buffer (e.g. 1024 packets).
func NewRetransmitBuffer(size int) *RetransmitBuffer {
	capSize := 1024
	if size > 0 {
		capSize = 1
		for capSize < size {
			capSize <<= 1
		}
	}
	return &RetransmitBuffer{
		slots: make([][]byte, capSize),
		seqs:  make([]uint16, capSize),
		mask:  uint16(capSize - 1),
	}
}

// Put records a sent RTP packet by sequence number.
func (b *RetransmitBuffer) Put(seq uint16, pkt []byte) {
	idx := seq & b.mask
	cp := append([]byte(nil), pkt...)
	b.mu.Lock()
	b.seqs[idx] = seq
	b.slots[idx] = cp
	b.mu.Unlock()
}

// Get returns the cached RTP packet for seq if still in the window.
func (b *RetransmitBuffer) Get(seq uint16) ([]byte, bool) {
	idx := seq & b.mask
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.slots[idx] == nil || b.seqs[idx] != seq {
		return nil, false
	}
	return b.slots[idx], true
}

// EncodeNACK builds an RFC 4585 RTCP Generic NACK packet (PT=205, FMT=1)
// requesting retransmission of baseSeq plus any missing packets in bitmask.
func EncodeNACK(senderSSRC, mediaSSRC uint32, baseSeq, blp uint16) []byte {
	pkt := make([]byte, 16)
	pkt[0] = 0x81                           // V=2, FMT=1 (Generic NACK)
	pkt[1] = 205                            // RTPFB
	binary.BigEndian.PutUint16(pkt[2:4], 3) // length in 32-bit words - 1
	binary.BigEndian.PutUint32(pkt[4:8], senderSSRC)
	binary.BigEndian.PutUint32(pkt[8:12], mediaSSRC)
	binary.BigEndian.PutUint16(pkt[12:14], baseSeq)
	binary.BigEndian.PutUint16(pkt[14:16], blp)
	return pkt
}

// DecodeNACK parses an RFC 4585 RTCP Generic NACK packet and returns all
// requested missing RTP sequence numbers.
func DecodeNACK(pkt []byte) ([]uint16, error) {
	if len(pkt) < 16 || (pkt[0]>>6) != 2 || pkt[1] != 205 {
		return nil, errors.New("rist: invalid RTCP NACK packet")
	}
	var missing []uint16
	for off := 12; off+4 <= len(pkt); off += 4 {
		pid := binary.BigEndian.Uint16(pkt[off : off+2])
		blp := binary.BigEndian.Uint16(pkt[off+2 : off+4])
		missing = append(missing, pid)
		for bit := uint16(0); bit < 16; bit++ {
			if (blp & (1 << bit)) != 0 {
				missing = append(missing, pid+1+bit)
			}
		}
	}
	return missing, nil
}
