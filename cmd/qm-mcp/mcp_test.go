package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMCPServerInitializeListAndSnapshot(t *testing.T) {
	fakeQM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/paths":
			_, _ = w.Write([]byte(`{"count":1,"paths":[{"Name":"live/cam1"}]}`))
		case "/api/v1/snap":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
		default:
			http.NotFound(w, r)
		}
	}))
	defer fakeQM.Close()

	srv := newMCPServer(fakeQM.URL, "")

	// 1. initialize
	r1 := srv.handle(rpcReq{JSONRPC: "2.0", ID: 1, Method: "initialize"})
	if r1 == nil || r1.Error != nil {
		t.Fatalf("initialize failed: %+v", r1)
	}

	// 2. tools/list
	r2 := srv.handle(rpcReq{JSONRPC: "2.0", ID: 2, Method: "tools/list"})
	if r2 == nil || r2.Error != nil {
		t.Fatalf("tools/list failed: %+v", r2)
	}

	// 3. tools/call qm_snapshot (multimodal image)
	params, _ := json.Marshal(map[string]any{"name": "qm_snapshot", "arguments": map[string]any{"path": "live/cam1"}})
	r3 := srv.handle(rpcReq{JSONRPC: "2.0", ID: 3, Method: "tools/call", Params: params})
	if r3 == nil || r3.Error != nil {
		t.Fatalf("qm_snapshot failed: %+v", r3)
	}
	resMap := r3.Result.(map[string]any)
	content := resMap["content"].([]map[string]any)
	if len(content) < 1 || content[0]["type"] != "image" || content[0]["mimeType"] != "image/jpeg" {
		t.Fatalf("expected image/jpeg content, got %+v", content)
	}
}
