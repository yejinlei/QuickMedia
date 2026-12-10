// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package container

import (
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/kernel/stream"
)

func TestTimestampSanitizerRepairsNonStandardJumps(t *testing.T) {
	s := NewTimestampSanitizer(40*time.Millisecond, 5*time.Second)
	t0 := time.Unix(1700000000, 0).UTC()

	// Normal first frame
	u1 := &stream.Unit{PTS: t0, DTS: t0}
	if s.Sanitize(u1) {
		t.Fatal("normal first frame should not be repaired")
	}

	// Backward PTS jump (non-standard encoder reset)
	u2 := &stream.Unit{PTS: t0.Add(-10 * time.Second)}
	if !s.Sanitize(u2) {
		t.Fatal("backward jump must be repaired")
	}
	if !u2.PTS.Equal(t0.Add(40*time.Millisecond)) || (u2.Flags&stream.FlagDiscontinuity) == 0 {
		t.Fatalf("unexpected repaired u2: pts=%v flags=%v", u2.PTS, u2.Flags)
	}

	// Huge forward leap (> 5s)
	u3 := &stream.Unit{PTS: t0.Add(3600 * time.Second)}
	if !s.Sanitize(u3) {
		t.Fatal("huge forward leap must be repaired")
	}
	if !u3.PTS.Equal(t0.Add(80 * time.Millisecond)) {
		t.Fatalf("unexpected repaired u3 pts=%v", u3.PTS)
	}
}
