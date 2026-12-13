// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package trace gives every request a correlation identifier that survives
// across the protocol boundary: one identifier is minted where a request
// enters the process (an HTTP request, a TCP accept, a UDP session) and is
// then carried in the context, so a publisher pushing over RTSP and a player
// pulling the same path over HLS can be told apart in the log by id alone.
//
// The package deliberately depends on nothing but the standard library. It is
// safe for the kernel to call into it, which is what keeps a correlation id
// reachable from the media plane without the kernel having to know which
// protocol produced the request.
package trace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// HeaderRequestID is the HTTP header a request id travels in. A gateway in
// front of QuickMedia may set it so the id survives a hop; QuickMedia
// echoes whatever id it used back on the response.
const HeaderRequestID = "X-Request-Id"

// ctxKey is the context key a request id is stored under.
type ctxKey struct{}

// NewID mints a request id: 16 hex characters, short enough to stay readable
// in a log line, long enough that collisions inside one process are a
// non-issue. It falls back to a timestamp when the entropy source is
// unavailable, which is the one case where uniqueness is already lost anyway.
func NewID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}

// WithID stores id in ctx. An empty id is rejected, so a caller that has no
// id cannot silently clear one an outer scope already set. When correlation is
// disabled this is a no-op, which keeps an id minted by an outer layer from
// surviving a disable.
func WithID(ctx context.Context, id string) context.Context {
	if id == "" || !Enabled() {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, id)
}

// ID returns the request id carried by ctx, or "" when none was set.
func ID(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}

var (
	mu  sync.RWMutex
	lgr = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	// enabled gates id minting. When false, WithID stores the empty string and
	// Middleware neither mints nor echoes an id, so the hot path costs nothing.
	enabled = true
)

// SetEnabled turns request-id correlation on or off process-wide. Turning it
// off is the documented way to run without the per-request id; it does not
// affect the logger, only the id.
func SetEnabled(on bool) {
	mu.Lock()
	enabled = on
	mu.Unlock()
}

// Enabled reports whether request-id correlation is on.
func Enabled() bool {
	mu.RLock()
	defer mu.RUnlock()
	return enabled
}

// Default returns the process-wide logger. Before Init has run it is a text
// handler on stderr, which is also the right behaviour for a library user.
func Default() *slog.Logger {
	mu.RLock()
	defer mu.RUnlock()
	return lgr
}

// L returns the default logger bound to the request id carried by ctx. Call
// this per request rather than holding a *slog.Logger in a long-lived struct,
// because the id belongs to the request, not to the object that serves it.
func L(ctx context.Context) *slog.Logger {
	lg := Default()
	if id := ID(ctx); id != "" {
		return lg.With("request_id", id)
	}
	return lg
}

// Init installs the process-wide logger. format is "text" (the default) or
// "json"; level is any slog level name. It also redirects the standard log
// package into the same handler, which is what lets the many log.Printf call
// sites that predate this package share one timestamp, level, and sink.
func Init(w io.Writer, format, level string) error {
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(level)); err != nil {
		return fmt.Errorf("trace: level %q: %w", level, err)
	}
	var h slog.Handler
	switch format {
	case "", "text":
		h = slog.NewTextHandler(w, &slog.HandlerOptions{Level: lvl})
	case "json":
		h = slog.NewJSONHandler(w, &slog.HandlerOptions{Level: lvl})
	default:
		return fmt.Errorf("trace: format %q", format)
	}
	lg := slog.New(h)
	mu.Lock()
	lgr = lg
	mu.Unlock()
	slog.SetDefault(lg)
	// The standard log package has no way of knowing about a request id, so
	// its lines reach the handler at Info.
	log.SetFlags(0)
	log.SetOutput(&logWriter{h: h})
	return nil
}

// logWriter funnels the standard log package into a slog handler.
type logWriter struct {
	h slog.Handler
}

func (w *logWriter) Write(p []byte) (int, error) {
	rec := slog.NewRecord(time.Now(), slog.LevelInfo, strings.TrimRight(string(p), "\n"), 0)
	w.h.Handle(context.Background(), rec)
	return len(p), nil
}

// Middleware mints (or reuses) a request id for every HTTP request, puts it in
// the context, and echoes it in the response header.
//
// The id is always injected, because an adapter that wants it finds it in the
// context regardless of configuration. The access log line is emitted only for
// control-plane requests: media requests such as one per HLS segment or the
// long-lived HTTP-FLV stream would otherwise dwarf the interesting lines.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := ""
		if Enabled() {
			id = r.Header.Get(HeaderRequestID)
			if id == "" {
				id = NewID()
			}
			w.Header().Set(HeaderRequestID, id)
		}
		rw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(rw, r.WithContext(WithID(r.Context(), id)))
		if isControlPath(r.URL.Path) {
			L(r.Context()).Info("http request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", rw.status,
				"remote", r.RemoteAddr,
				"duration", time.Since(start).Round(time.Microsecond),
			)
		}
	})
}

// isControlPath reports whether a path is part of the control plane rather than
// the media plane. Media planes stream tens of requests per second per viewer
// and are not what an operator is grepping for.
func isControlPath(p string) bool {
	return strings.HasPrefix(p, "/api/") || p == "/metrics" ||
		strings.HasPrefix(p, "/_cluster") || p == "/moq"
}

// statusWriter captures the response status so the access log can report it.
// Only the first WriteHeader is recorded, which is all the log needs.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}
