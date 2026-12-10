// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package recorder

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestMP4RecordSnapshotAndCleanup(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not found in PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	dir := t.TempDir()
	srcMP4 := filepath.Join(dir, "src.mp4")
	// Generate a 1-second synthetic H.264 MP4
	gen := exec.CommandContext(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=size=320x240:rate=15:duration=1",
		"-c:v", "libx264", "-preset", "ultrafast",
		srcMP4,
	)
	if err := gen.Run(); err != nil {
		t.Fatalf("generate synthetic mp4: %v", err)
	}

	// Remux via RecordMP4 with faststart
	recMP4 := filepath.Join(dir, "rec1.mp4")
	if err := RecordMP4(ctx, srcMP4, recMP4, time.Second); err != nil {
		t.Fatalf("RecordMP4: %v", err)
	}
	info, err := os.Stat(recMP4)
	if err != nil || info.Size() == 0 {
		t.Fatalf("recorded mp4 missing or empty: err=%v", err)
	}

	// Capture JPEG snapshot from the recorded MP4
	jpg, err := CaptureSnapshot(ctx, recMP4)
	if err != nil {
		t.Fatalf("CaptureSnapshot: %v", err)
	}
	if len(jpg) < 100 || jpg[0] != 0xFF || jpg[1] != 0xD8 {
		t.Fatalf("expected valid JPEG magic 0xFFD8, got len=%d head=%x", len(jpg), jpg[:min(4, len(jpg))])
	}

	// CleanupOldRecordings keeps newest 1 file out of 2 (src.mp4 + rec1.mp4)
	removed, err := CleanupOldRecordings(dir, 1)
	if err != nil || removed != 1 {
		t.Fatalf("CleanupOldRecordings = (%d, %v), want (1, nil)", removed, err)
	}
}
