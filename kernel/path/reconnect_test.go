// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package path

import (
	"testing"
	"time"
)

// TestReconnectPolicyBounds asserts the exponential backoff stays within
// [0, window) for early attempts and clamps to Max for late attempts. A policy
// that ever returned a negative wait or a wait above Max would let a retry loop
// spin at full speed, which is exactly the reconnect storm the jitter exists to
// avoid.
func TestReconnectPolicyBounds(t *testing.T) {
	p := DefaultReconnectPolicy()
	if p.Base != 500*time.Millisecond || p.Max != 30*time.Second {
		t.Fatalf("default = base %s max %s, want 500ms/30s", p.Base, p.Max)
	}
	// Early attempts stay below base*2^n.
	for n := 0; n < 6; n++ {
		got := p.Wait(n)
		if got < 0 {
			t.Fatalf("attempt %d wait = %s, want >= 0", n, got)
		}
		wantCeil := p.Base << uint(n)
		if wantCeil > p.Max {
			wantCeil = p.Max
		}
		if got > wantCeil {
			t.Fatalf("attempt %d wait = %s, want <= %s", n, got, wantCeil)
		}
	}
	// Late attempts clamp to Max.
	for n := 10; n < 30; n++ {
		got := p.Wait(n)
		if got > p.Max {
			t.Fatalf("attempt %d wait = %s, want <= %s", n, got, p.Max)
		}
	}
	// Zero base means no wait, and a negative attempt is treated as zero.
	zero := ReconnectPolicy{}
	if zero.Wait(3) != 0 {
		t.Fatalf("zero-base wait = %s, want 0", zero.Wait(3))
	}
	if p.Wait(-1) > p.Base {
		t.Fatalf("negative attempt wait = %s, want <= base", p.Wait(-1))
	}
}
