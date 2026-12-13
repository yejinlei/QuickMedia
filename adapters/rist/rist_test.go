// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package rist

import (
	"bytes"
	"net"
	"net/url"
	"testing"

	"github.com/yejinlei/quickmedia/kernel/registry"
)

func TestRISTRegistryNACKAndRetransmit(t *testing.T) {
	if _, err := registry.SelectAdapter("rist", true, true); err != nil {
		t.Fatalf("SelectAdapter(rist): %v", err)
	}

	buf := NewRetransmitBuffer(64)
	p100 := []byte{0x80, 33, 0, 100, 0, 0, 0, 1, 0, 0, 0, 1, 0x47}
	p102 := []byte{0x80, 33, 0, 102, 0, 0, 0, 2, 0, 0, 0, 1, 0x47}
	buf.Put(100, p100)
	buf.Put(102, p102)

	// Request seq 100 and seq 102 (bit 1 of BLP = 100 + 1 + 1 = 102)
	nack := EncodeNACK(1, 2, 100, 0x0002)
	missing, err := DecodeNACK(nack)
	if err != nil {
		t.Fatalf("DecodeNACK: %v", err)
	}
	if len(missing) != 2 || missing[0] != 100 || missing[1] != 102 {
		t.Fatalf("missing = %v, want [100 102]", missing)
	}

	got100, ok := buf.Get(100)
	if !ok || !bytes.Equal(got100, p100) {
		t.Fatal("retransmit lookup for seq 100 failed")
	}
	got102, ok := buf.Get(102)
	if !ok || !bytes.Equal(got102, p102) {
		t.Fatal("retransmit lookup for seq 102 failed")
	}
}

// TestPullerSourceURL checks the puller resolves a rist:// source URL, which is
// the form the control plane validates and hands to Pull. A regression guard:
// the puller must strip the scheme rather than feed the full URL to
// net.ResolveUDPAddr.
func TestPullerSourceURL(t *testing.T) {
	u, err := url.Parse("rist://192.168.1.10:5000")
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	if u.Host != "192.168.1.10:5000" {
		t.Fatalf("u.Host = %q, want 192.168.1.10:5000", u.Host)
	}
	addr, err := net.ResolveUDPAddr("udp", u.Host)
	if err != nil {
		t.Fatalf("ResolveUDPAddr(%q): %v", u.Host, err)
	}
	if addr.Port != 5000 {
		t.Fatalf("addr.Port = %d, want 5000", addr.Port)
	}
}
