// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package pull

import (
	"context"
	"testing"

	"github.com/yejinlei/quickmedia/kernel/path"
)

// testPuller is a trivial Puller used to exercise the registry without
// depending on any adapter package (which would pull a protocol into the
// kernel, violating archgate).
type testPuller struct{ scheme string }

func (p testPuller) Scheme() string { return p.scheme }
func (testPuller) Pull(context.Context, *path.Manager, string, string, func()) error {
	return nil
}

func TestRegistryRoundTrip(t *testing.T) {
	// The registry is process-global; isolate this test by picking a scheme no
	// other test registers and removing it after.
	const scheme = "test-roundtrip"
	if _, exists := Lookup(scheme); exists {
		t.Fatalf("scheme %q unexpectedly pre-registered", scheme)
	}
	Register(testPuller{scheme})
	defer func() {
		mu.Lock()
		delete(pullers, scheme)
		mu.Unlock()
	}()

	if !Supported(scheme) {
		t.Fatal("Supported returned false after Register")
	}
	p, ok := Lookup(scheme)
	if !ok || p.Scheme() != scheme {
		t.Fatalf("Lookup(%q) = (%v, %v), want registered puller", scheme, p, ok)
	}
	found := false
	for _, s := range Schemes() {
		if s == scheme {
			found = true
		}
	}
	if !found {
		t.Fatalf("Schemes() missing %q: %v", scheme, Schemes())
	}
}

func TestRegisterPanicsOnDuplicate(t *testing.T) {
	const scheme = "test-duplicate"
	Register(testPuller{scheme})
	defer func() {
		mu.Lock()
		delete(pullers, scheme)
		mu.Unlock()
		if r := recover(); r == nil {
			t.Fatal("Register of duplicate scheme did not panic")
		}
	}()
	// This second Register must panic; the deferred recover asserts it.
	Register(testPuller{scheme})
}
