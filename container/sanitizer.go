// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package container

import (
	"time"

	"github.com/yejinlei/quickmedia/kernel/stream"
)

// TimestampSanitizer repairs non-standard encoder timestamps (zero PTS,
// backward jumps, or sudden forward leaps > maxJump) by re-anchoring smoothly
// and setting FlagDiscontinuity so downstream players never freeze.
type TimestampSanitizer struct {
	defaultStep time.Duration
	maxJump     time.Duration
	lastPTS     time.Time
	initialized bool
}

// NewTimestampSanitizer creates a sanitizer with fallback frame step (e.g. 40ms
// for 25fps video) and anomaly jump threshold (default 5s).
func NewTimestampSanitizer(defaultStep, maxJump time.Duration) *TimestampSanitizer {
	if defaultStep <= 0 {
		defaultStep = 40 * time.Millisecond
	}
	if maxJump <= 0 {
		maxJump = 5 * time.Second
	}
	return &TimestampSanitizer{
		defaultStep: defaultStep,
		maxJump:     maxJump,
	}
}

// Sanitize normalizes u.PTS and u.DTS in place and reports whether a repair was applied.
func (s *TimestampSanitizer) Sanitize(u *stream.Unit) bool {
	if u == nil {
		return false
	}
	repaired := false
	if !s.initialized {
		if u.PTS.IsZero() {
			u.PTS = time.Now().UTC()
			repaired = true
		}
		if u.DTS.IsZero() {
			u.DTS = u.PTS
		}
		s.lastPTS = u.PTS
		s.initialized = true
		if repaired {
			u.Flags |= stream.FlagDiscontinuity
		}
		return repaired
	}

	delta := u.PTS.Sub(s.lastPTS)
	if u.PTS.IsZero() || delta <= 0 || delta > s.maxJump {
		u.PTS = s.lastPTS.Add(s.defaultStep)
		u.DTS = u.PTS
		u.Flags |= stream.FlagDiscontinuity
		repaired = true
	} else if u.DTS.IsZero() {
		u.DTS = u.PTS
	}
	s.lastPTS = u.PTS
	return repaired
}
