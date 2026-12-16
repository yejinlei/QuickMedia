// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/yejinlei/quickmedia/kernel/path"
)

// WebhookEvent is the JSON payload POSTed to -webhook-url.
type WebhookEvent struct {
	Event     string         `json:"event"` // on_publish | on_unpublish | on_stream_none_reader | on_record_mp4
	NodeID    string         `json:"node_id"`
	Path      string         `json:"path"`
	Timestamp time.Time      `json:"timestamp"`
	Extra     map[string]any `json:"extra,omitempty"`
}

// WebhookConfig configures event callbacks and idle no-reader auto-stop.
type WebhookConfig struct {
	URL               string
	Secret            string
	NodeID            string
	NoneReaderTimeout time.Duration
	AutoStopPull      bool
	PollInterval      time.Duration
}

// WebhookDispatcher asynchronously delivers lifecycle events and watches for
// streams with zero subscribers past NoneReaderTimeout.
type WebhookDispatcher struct {
	cfg      WebhookConfig
	ch       chan WebhookEvent
	hc       *http.Client
	onStop   func(pathName string)
}

func NewWebhookDispatcher(cfg WebhookConfig, onStopPull func(pathName string)) *WebhookDispatcher {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 2 * time.Second
	}
	return &WebhookDispatcher{
		cfg:    cfg,
		ch:     make(chan WebhookEvent, 256),
		hc:     &http.Client{Timeout: 5 * time.Second},
		onStop: onStopPull,
	}
}

// Emit enqueues an event non-blockingly (drops if buffer full so media path never stalls).
func (w *WebhookDispatcher) Emit(event, pathName string, extra map[string]any) {
	if w == nil || w.cfg.URL == "" {
		return
	}
	ev := WebhookEvent{
		Event:     event,
		NodeID:    w.cfg.NodeID,
		Path:      pathName,
		Timestamp: time.Now().UTC(),
		Extra:     extra,
	}
	select {
	case w.ch <- ev:
	default:
	}
}

// Start launches the async HTTP sender and stream lifecycle watcher.
func (w *WebhookDispatcher) Start(ctx context.Context, mgr *path.Manager) {
	if w == nil {
		return
	}
	if w.cfg.URL != "" {
		go w.sendLoop(ctx)
	}
	if w.cfg.URL != "" || w.cfg.NoneReaderTimeout > 0 {
		go w.watchLoop(ctx, mgr)
	}
}

func (w *WebhookDispatcher) sendLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-w.ch:
			body, _ := json.Marshal(ev)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.cfg.URL, bytes.NewReader(body))
			if err != nil {
				continue
			}
			req.Header.Set("Content-Type", "application/json")
			if w.cfg.Secret != "" {
				mac := hmac.New(sha256.New, []byte(w.cfg.Secret))
				mac.Write(body)
				req.Header.Set("X-QM-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
			}
			resp, err := w.hc.Do(req)
			if err != nil {
				slog.Warn("webhook: delivery failed", "event", ev.Event, "path", ev.Path, "err", err)
				continue
			}
			_ = resp.Body.Close()
		}
	}
}

func (w *WebhookDispatcher) watchLoop(ctx context.Context, mgr *path.Manager) {
	ticker := time.NewTicker(w.cfg.PollInterval)
	defer ticker.Stop()

	active := map[string]bool{}
	zeroSince := map[string]time.Time{}
	firedIdle := map[string]bool{}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := time.Now()
			seen := map[string]bool{}
			for _, p := range mgr.Paths() {
				if !p.HasPublisher {
					continue
				}
				seen[p.Name] = true
				if !active[p.Name] {
					active[p.Name] = true
					w.Emit("on_publish", p.Name, nil)
				}
				if p.Subscribers == 0 {
					if _, ok := zeroSince[p.Name]; !ok {
						zeroSince[p.Name] = now
					}
					if w.cfg.NoneReaderTimeout > 0 && !firedIdle[p.Name] && now.Sub(zeroSince[p.Name]) >= w.cfg.NoneReaderTimeout {
						firedIdle[p.Name] = true
						w.Emit("on_stream_none_reader", p.Name, map[string]any{
							"idle_seconds": int(now.Sub(zeroSince[p.Name]).Seconds()),
						})
						if w.cfg.AutoStopPull && w.onStop != nil {
							slog.Info("webhook: auto-stopping idle pull stream", "path", p.Name, "timeout", w.cfg.NoneReaderTimeout)
							w.onStop(p.Name)
						}
					}
				} else {
					delete(zeroSince, p.Name)
					delete(firedIdle, p.Name)
				}
			}
			for name := range active {
				if !seen[name] {
					delete(active, name)
					delete(zeroSince, name)
					delete(firedIdle, name)
					w.Emit("on_unpublish", name, nil)
				}
			}
		}
	}
}
