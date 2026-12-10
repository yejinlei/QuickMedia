// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package dash

import (
	"strings"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/kernel/registry"
)

func TestDASHRegistryAndLiveMPD(t *testing.T) {
	if _, err := registry.SelectAdapter("dash", false, true); err != nil {
		t.Fatalf("SelectAdapter(dash): %v", err)
	}
	mpd := BuildLiveMPD("live/cam1", 2*time.Second)
	if !strings.Contains(mpd, `type="dynamic"`) || !strings.Contains(mpd, `chunk-$Number$.m4s`) {
		t.Fatalf("unexpected MPD:\n%s", mpd)
	}
}
