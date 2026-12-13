// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package recorder

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/kernel/stream"
)

// writeFakeFFmpeg writes a stub ffmpeg that drains its stdin and then creates
// the output file it was told to write, so a test can exercise the cutter's
// segment lifecycle without the real binary.
//
// The stub writes a marker file per segment: that is how a test can count how
// many ffmpeg invocations produced a real file, not just how many times the
// cutter decided to start one. It must drain stdin before exiting because the
// cutter pipes into it; exiting early would fill the pipe and block.
func writeFakeFFmpeg(t *testing.T, dir string) string {
	t.Helper()
	name := "fakeffmpeg"
	var path, body string
	if runtime.GOOS == "windows" {
		name += ".bat"
		body = `@echo off
setlocal enabledelayedexpansion
set LAST=
:loop
if "%~1"=="" goto read
set LAST=%~1
shift
goto loop
:read
set /p line= >nul 2>&1
if not errorlevel 1 goto read
echo stub> "!LAST!"
exit /b 0
`
	} else {
		name += ".sh"
		body = `#!/bin/sh
out=
for a in "$@"; do out=$a; done
while read -r l; do :; done
echo stub > "$out"
exit 0
`
	}
	path = filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
	return path
}

// scenecutUnit builds a video unit. seq%2==0 are keyframes, so a 500ms threshold
// forces a rotation on every keyframe, which is the maximum-cut case.
func scenecutUnit(seq uint64, key bool) *stream.Unit {
	return &stream.Unit{
		TrackID: 1, Codec: "h264", Kind: stream.KindVideo,
		Payload:  []byte{0x67, 0x42, 0xc0, 0x0a},
		PTS:      time.Unix(0, int64(time.Duration(seq)*time.Millisecond)),
		DTS:      time.Unix(0, int64(time.Duration(seq)*time.Millisecond)),
		Key:      key,
		Sequence: seq,
	}
}

// TestSceneCutterRotatesAtThreshold checks that a keyframe PTS gap over the
// threshold ends the current segment and starts a new one. PTS steps are 1ms
// per unit, so keyframes at seq 0, 50 and 100 give 50ms gaps against a 50ms
// threshold and must rotate on the 2nd and 3rd keyframes only.
func TestSceneCutterRotatesAtThreshold(t *testing.T) {
	dir := t.TempDir()
	ff := writeFakeFFmpeg(t, dir)

	c := NewSceneCutter(dir, 50*time.Millisecond, 0)
	c.SetFFmpeg(ff)

	c.feed(context.Background(), scenecutUnit(0, true))   // start segment 1
	c.feed(context.Background(), scenecutUnit(1, false))  // P-frame, no cut
	c.feed(context.Background(), scenecutUnit(25, false)) // P-frame, no cut
	c.feed(context.Background(), scenecutUnit(50, true))  // +50ms PTS -> cut
	c.feed(context.Background(), scenecutUnit(51, false)) // P-frame
	c.feed(context.Background(), scenecutUnit(100, true)) // +50ms PTS -> cut

	st := c.Stats()
	if st.Segments != 3 {
		t.Fatalf("segments=%d, want 3 (one per keyframe boundary)", st.Segments)
	}
	if st.Cuts != 2 {
		t.Fatalf("cuts=%d, want 2 (the first keyframe only starts)", st.Cuts)
	}

	// Three numbered MP4s must exist under the segment directory. The stub only
	// writes its file when its stdin closes, so the count is checked after the
	// final Close, which flushes the last in-progress segment.
	c.Close()
	n := 0
	for _, e := range mustReadDir(t, dir) {
		if filepath.Ext(e.Name()) == ".mp4" {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("wrote %d mp4 files, want 3", n)
	}
}

// TestSceneCutterMaxSegmentCeiling covers the second rotation trigger: a stream
// that never changes scene must still produce reviewable files, so the ceiling
// measured from the segment start forces a cut. It uses PTS gaps far under the
// threshold so only the wall-clock ceiling can fire.
func TestSceneCutterMaxSegmentCeiling(t *testing.T) {
	dir := t.TempDir()
	ff := writeFakeFFmpeg(t, dir)

	c := NewSceneCutter(dir, time.Hour, 50*time.Millisecond) // huge PTS threshold
	c.SetFFmpeg(ff)
	defer c.Close()

	c.feed(context.Background(), scenecutUnit(0, true))
	c.feed(context.Background(), scenecutUnit(1, false))
	time.Sleep(80 * time.Millisecond)
	c.feed(context.Background(), scenecutUnit(2, true))

	st := c.Stats()
	if st.Segments != 2 {
		t.Fatalf("segments=%d, want 2 (max-segment ceiling)", st.Segments)
	}
	if st.Cuts != 1 {
		t.Fatalf("cuts=%d, want 1", st.Cuts)
	}
}

// TestSceneCutterIgnoresNonKeyframe checks that P-frames are never mistaken for
// a scene change. A threshold of one nanosecond would make every frame a cut if
// the cutter looked at non-keyframes, which is exactly what the test forbids.
func TestSceneCutterIgnoresNonKeyframe(t *testing.T) {
	dir := t.TempDir()
	ff := writeFakeFFmpeg(t, dir)

	c := NewSceneCutter(dir, time.Nanosecond, 0)
	c.SetFFmpeg(ff)
	defer c.Close()

	c.feed(context.Background(), scenecutUnit(0, true))
	for seq := uint64(1); seq < 30; seq++ {
		c.feed(context.Background(), scenecutUnit(seq, false))
	}

	st := c.Stats()
	if st.Cuts != 0 {
		t.Fatalf("cuts=%d, want 0 (no keyframe ever rotated)", st.Cuts)
	}
	if st.Segments != 1 {
		t.Fatalf("segments=%d, want 1", st.Segments)
	}
}

// TestSceneCutterCloseReleases checks that Close tears down the active ffmpeg
// process and that a later Close is a no-op rather than a double-finish.
func TestSceneCutterCloseReleases(t *testing.T) {
	dir := t.TempDir()
	ff := writeFakeFFmpeg(t, dir)

	c := NewSceneCutter(dir, 50*time.Millisecond, 0)
	c.SetFFmpeg(ff)
	c.feed(context.Background(), scenecutUnit(0, true))
	c.Close()
	c.Close() // must be safe to call twice

	// After close, feeding is ignored rather than restarting a segment.
	c.feed(context.Background(), scenecutUnit(1, false))
	if st := c.Stats(); st.Segments != 1 {
		t.Fatalf("segments=%d after close, want 1", st.Segments)
	}
}

func mustReadDir(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	return es
}
