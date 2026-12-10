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

func TestLiveAACToOpusPipeline(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not found in PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	gen := exec.CommandContext(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=0.4:sample_rate=44100",
		"-c:a", "aac", "-f", "adts", "pipe:1",
	)
	adts, err := gen.Output()
	if err != nil || len(adts) == 0 {
		t.Fatalf("generate ADTS: %v", err)
	}

	var got bytes.Buffer
	live, err := StartLiveAACToOpus(ctx, func(chunk []byte) {
		got.Write(chunk)
	})
	if err != nil {
		t.Fatalf("StartLiveAACToOpus: %v", err)
	}
	if err := live.WriteADTS(adts); err != nil {
		t.Fatalf("WriteADTS: %v", err)
	}
	if err := live.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !bytes.HasPrefix(got.Bytes(), []byte("OggS")) || !bytes.Contains(got.Bytes(), []byte("OpusHead")) {
		t.Fatalf("live pipeline output missing Ogg/Opus header (len=%d)", got.Len())
	}
}
