// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package moq

import (
	"testing"

	"github.com/yejinlei/quickmedia/kernel/stream"
)

func TestParseMoQURL(t *testing.T) {
	ep, pn, auth, err := parseMoQURL("moq://user:pass@example.test:8443/moq?path=live/cam1")
	if err != nil {
		t.Fatalf("parseMoQURL error: %v", err)
	}
	if ep != "moq://example.test:8443/moq" {
		t.Errorf("endpoint = %q", ep)
	}
	if pn != "live/cam1" {
		t.Errorf("pathName = %q", pn)
	}
	if auth != "user:pass" {
		t.Errorf("auth = %q", auth)
	}

	if _, _, _, err := parseMoQURL("moq://example.test/moq"); err == nil {
		t.Error("expected error for missing ?path=")
	}
}

func TestCodecOf(t *testing.T) {
	// ADTS syncword (0xFF 0xF?) is AAC.
	if got := codecOf([]byte{0xFF, 0xF1, 0x4C}); got != "aac" {
		t.Errorf("codecOf(ADTS) = %q, want aac", got)
	}
	// Anything else defaults to video.
	if got := codecOf([]byte{0x00, 0x00, 0x00, 0x01}); got != "h264" {
		t.Errorf("codecOf(video) = %q, want h264", got)
	}
	if got := kindOfCodec("aac"); got != stream.KindAudio {
		t.Errorf("kindOfCodec(aac) = %q", got)
	}
	if got := kindOfCodec("h264"); got != stream.KindVideo {
		t.Errorf("kindOfCodec(h264) = %q", got)
	}
}
