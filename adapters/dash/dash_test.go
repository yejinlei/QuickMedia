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
	initSeg := buildFMP4InitSegment()
	if len(initSeg) < 8 || string(initSeg[4:8]) != "ftyp" {
		t.Fatalf("invalid fMP4 init segment: %x", initSeg)
	}
	mediaBox := buildFMP4MediaBox(1, []byte{1, 2, 3, 4})
	if string(mediaBox[4:8]) != "moof" || string(mediaBox[28:32]) != "mdat" {
		t.Fatalf("invalid fMP4 media box: %x", mediaBox)
	}
}
