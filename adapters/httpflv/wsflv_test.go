// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package httpflv

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/yejinlei/quickmedia/kernel/path"
)

func TestWSFLVServesLiveStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	mgr := path.NewManager(path.Config{RingSize: 64, Retain: time.Second})
	defer mgr.Close()

	w := startPublisher(t, mgr, "live/ws")
	go feed(w, 0, 100, ctx.Done())

	ts := httptest.NewServer(NewServer(mgr))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/live/ws.flv"
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close()

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	mt, msg, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ws read header: %v", err)
	}
	if mt != websocket.BinaryMessage {
		t.Fatalf("message type = %d, want BinaryMessage", mt)
	}
	if len(msg) < 9 || string(msg[:3]) != "FLV" {
		t.Fatalf("first ws frame = %x, want FLV header", msg)
	}

	// Read at least one media tag frame after the header.
	mt, tag, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ws read tag: %v", err)
	}
	if mt != websocket.BinaryMessage || len(tag) == 0 {
		t.Fatalf("expected non-empty binary FLV tag, got type=%d len=%d", mt, len(tag))
	}
}
