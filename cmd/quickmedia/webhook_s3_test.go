package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/pull"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

func TestWebhookNoneReaderTimeoutAndAutoStop(t *testing.T) {
	var mu sync.Mutex
	var events []WebhookEvent
	var sigHeader string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sigHeader = r.Header.Get("X-QM-Signature")
		var ev WebhookEvent
		_ = json.NewDecoder(r.Body).Decode(&ev)
		events = append(events, ev)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	mgr := path.NewManager(path.Config{})
	pub, err := pull.NewPublisher(context.Background(), mgr, "live/idle1", "test://idle1", []*stream.Track{{ID: 1, Codec: "h264", Kind: stream.KindVideo}})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	defer pub.Close()

	stopped := make(chan string, 1)
	w := NewWebhookDispatcher(WebhookConfig{
		URL:               srv.URL,
		Secret:            "mysecret",
		NodeID:            "node-test",
		NoneReaderTimeout: 120 * time.Millisecond,
		AutoStopPull:      true,
		PollInterval:      40 * time.Millisecond,
	}, func(p string) {
		stopped <- p
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx, mgr)

	select {
	case p := <-stopped:
		if p != "live/idle1" {
			t.Fatalf("expected live/idle1 stopped, got %s", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for none-reader auto-stop")
	}

	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if !strings.HasPrefix(sigHeader, "sha256=") {
		t.Fatalf("expected sha256 signature header, got %q", sigHeader)
	}
	foundIdle := false
	for _, ev := range events {
		if ev.Event == "on_stream_none_reader" && ev.Path == "live/idle1" {
			foundIdle = true
		}
	}
	if !foundIdle {
		t.Fatalf("expected on_stream_none_reader event, got %+v", events)
	}
}

func TestS3ArchiverUploadAndDeleteLocal(t *testing.T) {
	var gotAuth, gotPath string
	var gotSize int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		b := make([]byte, 1024)
		n, _ := r.Body.Read(b)
		gotSize = n
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	dir := t.TempDir()
	mp4 := filepath.Join(dir, "rec_001.mp4")
	if err := os.WriteFile(mp4, []byte("fake-mp4-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-10 * time.Second)
	_ = os.Chtimes(mp4, old, old)

	doneCh := make(chan string, 1)
	arch := NewS3Archiver(dir, S3Config{
		Endpoint:    srv.URL,
		Bucket:      "mybucket",
		Region:      "cn-beijing",
		AccessKey:   "ak",
		SecretKey:   "sk",
		Prefix:      "recs/",
		DeleteLocal: true,
	}, func(fileName, remoteURL string, size int64) {
		doneCh <- remoteURL
	})
	arch.scanOnce(context.Background())

	select {
	case u := <-doneCh:
		if !strings.HasSuffix(u, "/mybucket/recs/rec_001.mp4") {
			t.Fatalf("unexpected remote URL: %s", u)
		}
	default:
		t.Fatal("expected upload callback to fire")
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 ") || gotPath != "/mybucket/recs/rec_001.mp4" || gotSize != 13 {
		t.Fatalf("unexpected S3 PUT: auth=%q path=%q size=%d", gotAuth, gotPath, gotSize)
	}
	if _, err := os.Stat(mp4); !os.IsNotExist(err) {
		t.Fatalf("expected local mp4 to be deleted after upload")
	}
}
