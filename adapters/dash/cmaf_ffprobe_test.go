// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package dash

import (
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"

	h264codec "github.com/yejinlei/quickmedia/container/h264"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// TestCMAFFFProbe validates the generated containers with an independent
// parser when ffprobe is available. It is deliberately skipped on machines
// without FFmpeg, while CI with FFmpeg gets a real interoperability check.
func TestCMAFFFProbe(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	tracks := []*stream.Track{
		{ID: 1, Codec: "h264", Kind: stream.KindVideo, Params: map[string]string{
			"sps": hex.EncodeToString(h264codec.SyntheticSPS()),
			"pps": hex.EncodeToString(h264codec.SyntheticPPS()),
		}},
		{ID: 2, Codec: "aac", Kind: stream.KindAudio, Params: map[string]string{
			"sampleRate": "44100", "numberOfChannels": "2", "config": "1210",
		}},
	}
	mux, err := newCMAFMuxer(tracks)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100, 0)
	vs, err := mux.sample(mux.tracks[1], &stream.Unit{Payload: h264codec.SyntheticAU(true), PTS: now, DTS: now, Key: true})
	if err != nil {
		t.Fatal(err)
	}
	as, err := mux.sample(mux.tracks[2], &stream.Unit{Payload: []byte{0x21, 0x10, 0xaa}, PTS: now, DTS: now, Key: true})
	if err != nil {
		t.Fatal(err)
	}
	part, err := mux.marshalPart(map[stream.TrackID][]*fmp4.Sample{1: {vs}, 2: {as}})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "live.mp4")
	if err := os.WriteFile(file, append(append([]byte(nil), mux.init...), part...), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries",
		"stream=codec_name,codec_type", "-of", "json", file).CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe rejected CMAF: %v\n%s", err, out)
	}
	t.Logf("ffprobe: %s", out)
}
