// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package recorder

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// RecordMP4 remuxes a live stream or media source into a standard faststart
// MP4 file (zero re-encoding via -c copy) suitable for browser VOD + Seek.
func RecordMP4(ctx context.Context, srcURL, outPath string, maxDur time.Duration) error {
	if srcURL == "" || outPath == "" {
		return errors.New("recorder: srcURL and outPath are required")
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-y", "-i", srcURL}
	if maxDur > 0 {
		args = append(args, "-t", maxDur.String())
	}
	args = append(args, "-c", "copy", "-movflags", "+faststart", outPath)

	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return errors.New("recorder: ffmpeg mp4 record failed: " + stderr.String())
	}
	return nil
}

// CaptureSnapshot grabs a single JPEG keyframe snapshot from srcURL (live
// stream URL or local MP4 file) and returns the raw JPEG bytes.
func CaptureSnapshot(ctx context.Context, srcURL string) ([]byte, error) {
	if srcURL == "" {
		return nil, errors.New("recorder: empty srcURL")
	}
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-i", srcURL,
		"-vframes", "1", "-q:v", "2",
		"-f", "image2pipe", "-vcodec", "mjpeg", "pipe:1",
	)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, errors.New("recorder: snapshot failed: " + stderr.String())
	}
	if out.Len() < 4 {
		return nil, errors.New("recorder: empty snapshot output")
	}
	return out.Bytes(), nil
}

// RecordingInfo describes one MP4 recording file available for VOD playback.
type RecordingInfo struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
	VODURL  string    `json:"vod_url"`
}

// ListMP4s returns all .mp4 files in dir sorted newest first.
func ListMP4s(dir string) ([]RecordingInfo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []RecordingInfo
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".mp4") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, RecordingInfo{
			Name:    e.Name(),
			Size:    info.Size(),
			ModTime: info.ModTime().UTC(),
			VODURL:  "/vod/" + e.Name(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ModTime.After(out[j].ModTime)
	})
	return out, nil
}

// CleanupOldRecordings removes oldest .mp4 files in dir when count exceeds maxKeep.
func CleanupOldRecordings(dir string, maxKeep int) (int, error) {
	if maxKeep <= 0 {
		return 0, nil
	}
	list, err := ListMP4s(dir)
	if err != nil || len(list) <= maxKeep {
		return 0, err
	}
	removed := 0
	for _, item := range list[maxKeep:] {
		if err := os.Remove(filepath.Join(dir, item.Name)); err == nil {
			removed++
		}
	}
	return removed, nil
}
