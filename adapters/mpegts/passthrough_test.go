// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package mpegts

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"testing"
	"time"
)

func TestPassthroughHubFanout(t *testing.T) {
	hub := NewPassthroughHub()
	ch1, unsub1 := hub.Subscribe(4)
	defer unsub1()
	ch2, unsub2 := hub.Subscribe(4)
	defer unsub2()

	rawTS := make([]byte, TSPacketSize)
	rawTS[0] = 0x47
	if n := hub.Broadcast(rawTS); n != 2 {
		t.Fatalf("Broadcast delivered = %d, want 2", n)
	}
	if got := <-ch1; !bytes.Equal(got, rawTS) {
		t.Fatal("sub1 mismatch")
	}
	if got := <-ch2; !bytes.Equal(got, rawTS) {
		t.Fatal("sub2 mismatch")
	}
}

func TestRawRTPReceiver(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	gotCh := make(chan []byte, 1)
	rec, err := StartRawRTPReceiver(ctx, "127.0.0.1:0", func(seq uint16, ts uint32, marker bool, payload []byte) {
		if seq == 7 && ts == 90000 && marker {
			gotCh <- payload
		}
	})
	if err != nil {
		t.Fatalf("StartRawRTPReceiver: %v", err)
	}
	defer rec.Close()

	conn, err := net.Dial("udp", rec.Addr())
	if err != nil {
		t.Fatalf("dial udp: %v", err)
	}
	defer conn.Close()

	pkt := make([]byte, 12+4)
	pkt[0] = 0x80 // V=2
	pkt[1] = 0x80 | 96
	binary.BigEndian.PutUint16(pkt[2:4], 7)
	binary.BigEndian.PutUint32(pkt[4:8], 90000)
	copy(pkt[12:], []byte{1, 2, 3, 4})
	_, _ = conn.Write(pkt)

	select {
	case pl := <-gotCh:
		if !bytes.Equal(pl, []byte{1, 2, 3, 4}) {
			t.Fatalf("payload = %x, want 01020304", pl)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for raw RTP packet")
	}
}

func BenchmarkTSPassthrough100Subscribers(b *testing.B) {
	hub := NewPassthroughHub()
	done := make(chan struct{})
	for i := 0; i < 100; i++ {
		ch, unsub := hub.Subscribe(256)
		defer unsub()
		go func(c <-chan []byte) {
			for {
				select {
				case <-c:
				case <-done:
					return
				}
			}
		}(ch)
	}
	chunk := make([]byte, UDPChunkSize)
	chunk[0] = 0x47
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		hub.Broadcast(chunk)
	}
	b.StopTimer()
	close(done)
}
