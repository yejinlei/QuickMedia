// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package transcode

import (
	"bytes"
	"context"
	"os/exec"
	"testing"
	"time"
)

func TestAACToOpusOggWithFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not found in PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Generate 0.5s of valid ADTS AAC audio using ffmpeg.
	gen := exec.CommandContext(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=0.5:sample_rate=44100",
		"-c:a", "aac", "-f", "adts", "pipe:1",
	)
	adts, err := gen.Output()
	if err != nil || len(adts) == 0 {
		t.Fatalf("generate ADTS AAC: %v (len=%d)", err, len(adts))
	}

	ogg, err := AACToOpusOgg(ctx, adts)
	if err != nil {
		t.Fatalf("AACToOpusOgg: %v", err)
	}
	if len(ogg) < 32 || !bytes.HasPrefix(ogg, []byte("OggS")) || !bytes.Contains(ogg, []byte("OpusHead")) {
		t.Fatalf("expected valid Ogg/Opus output, got len=%d head=%q", len(ogg), ogg[:min(16, len(ogg))])
	}
}
