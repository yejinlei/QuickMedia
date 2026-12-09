// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package transcode provides lightweight audio transcoding (e.g. AAC -> Opus)
// to bridge broadcast ingest (SRT/MPEG-TS/RTMP) directly to browser WebRTC.
package transcode

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
)

// AACToOpusOgg transcodes raw ADTS AAC bytes into an Ogg/Opus byte stream
// (48 kHz, stereo) using the local ffmpeg binary.
func AACToOpusOgg(ctx context.Context, adts []byte) ([]byte, error) {
	if len(adts) == 0 {
		return nil, errors.New("transcode: empty input")
	}
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-f", "aac", "-i", "pipe:0",
		"-c:a", "libopus", "-ar", "48000", "-ac", "2", "-b:a", "64k",
		"-f", "ogg", "pipe:1",
	)
	cmd.Stdin = bytes.NewReader(adts)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, errors.New("transcode: ffmpeg failed: " + stderr.String())
	}
	return out.Bytes(), nil
}
