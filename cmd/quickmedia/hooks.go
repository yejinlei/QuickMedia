// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// HookEvent is the JSON payload posted to configured webhook endpoints.
type HookEvent struct {
	Event     string    `json:"event"`
	Path      string    `json:"path"`
	Remote    string    `json:"remote,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

// HookDispatcher sends lifecycle events to a webhook URL with bounded timeout.
type HookDispatcher struct {
	url    string
	client *http.Client
}

// NewHookDispatcher creates a webhook dispatcher. Empty URL disables dispatch.
func NewHookDispatcher(url string, timeout time.Duration) *HookDispatcher {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &HookDispatcher{
		url:    url,
		client: &http.Client{Timeout: timeout},
	}
}

// Emit posts an event synchronously and returns any transport or HTTP error.
func (d *HookDispatcher) Emit(ctx context.Context, ev HookEvent) error {
	if d == nil || d.url == "" {
		return nil
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return http.ErrNotSupported
	}
	return nil
}
