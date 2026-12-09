// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHookDispatcherPostsEvent(t *testing.T) {
	gotCh := make(chan HookEvent, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev HookEvent
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		gotCh <- ev
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	d := NewHookDispatcher(ts.URL, 2*time.Second)
	if err := d.Emit(context.Background(), HookEvent{
		Event:  "on_publish",
		Path:   "live/srt1",
		Remote: "127.0.0.1:9000",
	}); err != nil {
		t.Fatalf("Emit: %v", err)
	}

	ev := <-gotCh
	if ev.Event != "on_publish" || ev.Path != "live/srt1" {
		t.Fatalf("unexpected hook event: %+v", ev)
	}
}
