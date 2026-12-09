// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package httpflv

import (
	"context"
	"net/http"

	"github.com/gorilla/websocket"
)

var wsUpgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

// wsResponseWriter adapts a WebSocket connection to http.ResponseWriter so
// WS-FLV reuses the exact same FLV framing, sequence-header emission, and
// backpressure loop as HTTP-FLV.
type wsResponseWriter struct {
	conn   *websocket.Conn
	header http.Header
}

func newWSResponseWriter(conn *websocket.Conn) *wsResponseWriter {
	return &wsResponseWriter{
		conn:   conn,
		header: make(http.Header),
	}
}

func (w *wsResponseWriter) Header() http.Header { return w.header }
func (w *wsResponseWriter) WriteHeader(int)     {}

func (w *wsResponseWriter) Write(p []byte) (int, error) {
	if err := w.conn.WriteMessage(websocket.BinaryMessage, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// serveWS upgrades the request to WebSocket and streams live FLV binary frames.
func (s *Server) serveWS(w http.ResponseWriter, r *http.Request, name string) {
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// Detect client close promptly.
	go func() {
		defer cancel()
		for {
			if _, _, rerr := conn.ReadMessage(); rerr != nil {
				return
			}
		}
	}()

	ad := &Adapter{
		remote: r.RemoteAddr,
		rw:     newWSResponseWriter(conn),
		ctx:    ctx,
	}
	_, _ = s.mgr.Play(ctx, ad, newPlayRequest(name, r))
}
