// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package path

import (
	"math/rand"
	"time"
)

// ReconnectPolicy is the backoff schedule a caller uses to retry a
// subscription after the kernel evicted it for ring-full, or after a network
// error. It is a pure value: it never holds a timer or a goroutine, so any
// adapter or agent can compute its next retry with no shared state.
//
// The schedule is exponential with a full jitter cap: attempt n waits in
// [0, base*2^n), clamped to Max. A subscriber that the kernel just evicted
// because the client is behind is likely to be evicted again if it reconnects
// immediately, so jitter both spreads the retry and breaks the synchronization
// between clients that fell behind at the same time.
type ReconnectPolicy struct {
	Base time.Duration // first attempt's nominal wait, e.g. 500ms
	Max  time.Duration // hard ceiling on any single wait, e.g. 30s
}

// DefaultReconnectPolicy returns the schedule that ships by default: a base of
// 500ms doubling to a 30s ceiling, which is the range that keeps a reconnect
// storm from re-evicting a recovering subscriber while still recovering a
// transient blip quickly.
func DefaultReconnectPolicy() ReconnectPolicy {
	return ReconnectPolicy{Base: 500 * time.Millisecond, Max: 30 * time.Second}
}

// Wait returns how long to wait before retrying attempt n (0-based). It is a
// pure function: the same attempt always yields a value in the same range, so
// tests can assert the bounds without a live clock.
func (r ReconnectPolicy) Wait(n int) time.Duration {
	if n < 0 {
		n = 0
	}
	if r.Base <= 0 {
		return 0
	}
	exp := uint(n)
	if exp > 20 { // 2^20 * 500ms is far beyond Max; cap the exponent to avoid overflow
		exp = 20
	}
	window := r.Base << exp
	if window > r.Max || window <= 0 {
		window = r.Max
	}
	if window <= 0 {
		return 0
	}
	return time.Duration(rand.Int63n(int64(window)))
}
