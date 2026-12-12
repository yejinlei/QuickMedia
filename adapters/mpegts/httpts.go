// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package mpegts

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/yejinlei/quickmedia/adapters"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
)

var tsWSUpgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

// NewHTTPHandler serves live MPEG-TS over plain HTTP (HTTP-TS, video/mp2t)
// and WebSocket (WS-TS, binary frames) at /ts/<path>.ts.
func NewHTTPHandler(mgr *path.Manager) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/ts/")
		name = strings.TrimSuffix(strings.TrimPrefix(name, "/"), ".ts")
		if name == "" {
			http.Error(w, "mpegts: bad path", http.StatusBadRequest)
			return
		}
		if websocket.IsWebSocketUpgrade(r) {
			serveWSTS(mgr, w, r, name)
			return
		}
		w.Header().Set("Content-Type", "video/mp2t")
		w.Header().Set("Cache-Control", "no-store")
		flusher, _ := w.(http.Flusher)
		ad := &tsStreamPlayAdapter{
			remote: r.RemoteAddr,
			emit: func(chunk []byte) error {
				if _, err := w.Write(chunk); err != nil {
					return err
				}
				if flusher != nil {
					flusher.Flush()
				}
				return nil
			},
		}
		_, _ = mgr.Play(r.Context(), ad, registry.SrcRequest{
			Path:             name,
			Remote:           r.RemoteAddr,
			SubscribeTimeout: 5 * time.Second,
		})
	})
}

func serveWSTS(mgr *path.Manager, w http.ResponseWriter, r *http.Request, name string) {
	conn, err := tsWSUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		defer cancel()
		for {
			if _, _, rerr := conn.ReadMessage(); rerr != nil {
				return
			}
		}
	}()

	ad := &tsStreamPlayAdapter{
		remote: r.RemoteAddr,
		emit: func(chunk []byte) error {
			return conn.WriteMessage(websocket.BinaryMessage, chunk)
		},
	}
	_, _ = mgr.Play(ctx, ad, registry.SrcRequest{
		Path:             name,
		Remote:           r.RemoteAddr,
		SubscribeTimeout: 5 * time.Second,
	})
}

type tsStreamPlayAdapter struct {
	remote string
	emit   func([]byte) error
}

func (a *tsStreamPlayAdapter) ModuleInfo() registry.ModuleInfo { return (&Adapter{}).ModuleInfo() }
func (a *tsStreamPlayAdapter) Schemes() []string               { return (&Adapter{}).Schemes() }
func (a *tsStreamPlayAdapter) SupportsScheme(s string) bool    { return (&Adapter{}).SupportsScheme(s) }
func (a *tsStreamPlayAdapter) CanPublish() bool                { return false }
func (a *tsStreamPlayAdapter) CanPlay() bool                   { return true }
func (a *tsStreamPlayAdapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, nil
}
func (a *tsStreamPlayAdapter) Play(ctx context.Context, s registry.PlaySession) (registry.Sink, error) {
	sub, err := s.Subscribe(ctx)
	if err != nil {
		return nil, err
	}
	sink := adapters.NewSession(a.remote, nil)
	sink.SetSub(sub)
	defer sink.End(nil)

	mux := NewMuxer(a.emit)
	// Seed SPS/PPS/AAC config from the track list before the first Unit.
	// Kernel Units carry only slice data — parameter sets live in Track.Params.
	mux.InitFromTracks(s.Tracks())
	for {
		u, err := sub.ReadUnit(ctx)
		if err != nil {
			_ = mux.Flush()
			sink.End(err)
			return sink, err
		}
		if err := mux.WriteUnit(u); err != nil {
			u.Release()
			sink.End(err)
			return sink, err
		}
		_ = mux.Flush()
		u.Release()
	}
}
