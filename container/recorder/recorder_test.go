// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package recorder

import (
	"bytes"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/kernel/stream"
)

func TestRecordAndSeekReplay(t *testing.T) {
	dir := t.TempDir()
	rec, err := Open(dir, "live_cam1")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	base := time.Unix(1700000000, 0).UTC()
	frames := []struct {
		sec  int
		key  bool
		data []byte
	}{
		{0, true, []byte{1, 2, 3}},
		{1, false, []byte{4, 5}},
		{2, true, []byte{6, 7, 8, 9}},
		{3, false, []byte{10}},
	}
	for _, f := range frames {
		u := stream.NewUnit(&stream.Unit{
			TrackID: 1,
			Codec:   "h264",
			Kind:    stream.KindVideo,
			Payload: f.data,
			PTS:     base.Add(time.Duration(f.sec) * time.Second),
			DTS:     base.Add(time.Duration(f.sec) * time.Second),
			Key:     f.key,
		})
		if err := rec.WriteUnit(u); err != nil {
			t.Fatalf("WriteUnit: %v", err)
		}
		u.Release()
	}
	if err := rec.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Full replay
	all, err := Replay(rec.FilePath(), time.Time{})
	if err != nil || len(all) != 4 {
		t.Fatalf("full replay: len=%d err=%v, want 4", len(all), err)
	}
	for _, u := range all {
		u.Release()
	}

	// Seek to t+2s -> must start at keyframe {6,7,8,9} and return 2 frames
	seeked, err := Replay(rec.FilePath(), base.Add(2*time.Second))
	if err != nil || len(seeked) != 2 {
		t.Fatalf("seek replay: len=%d err=%v, want 2", len(seeked), err)
	}
	if !seeked[0].Key || !bytes.Equal(seeked[0].Payload, []byte{6, 7, 8, 9}) {
		t.Fatalf("first seeked frame mismatch: key=%v payload=%x", seeked[0].Key, seeked[0].Payload)
	}
	for _, u := range seeked {
		u.Release()
	}
}
