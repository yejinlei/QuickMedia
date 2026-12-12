// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package dash

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	h264codec "github.com/yejinlei/quickmedia/container/h264"

	"github.com/yejinlei/quickmedia/kernel/stream"
)

// TestCMAFTfdtMonotonicAcrossSegments guards the live-DASH timeline contract:
// every flushed segment's tfdt must continue the cumulative decode time, and
// the final sample in each segment must carry a non-zero duration so the sum
// of trun sample durations equals the duration advertised in the manifest.
func TestCMAFTfdtMonotonicAcrossSegments(t *testing.T) {
	sps := h264codec.SyntheticSPS()
	pps := h264codec.SyntheticPPS()
	tracks := []*stream.Track{
		{ID: 1, Codec: "h264", Kind: stream.KindVideo, Params: map[string]string{
			"sps": hex.EncodeToString(sps), "pps": hex.EncodeToString(pps),
		}},
	}
	mux, err := newCMAFMuxer(tracks)
	if err != nil {
		t.Fatal(err)
	}
	vt := mux.tracks[1]
	now := time.Unix(100, 0)

	var prevEnd uint64
	for seg := 0; seg < 3; seg++ {
		var samples []*fmp4.Sample
		for i := 0; i < 50; i++ {
			u := &stream.Unit{TrackID: 1, Codec: "h264", Kind: stream.KindVideo,
				Payload: h264codec.SyntheticAU(i == 0), PTS: now, DTS: now, Key: i == 0}
			s, err := mux.sample(vt, u)
			if err != nil {
				t.Fatal(err)
			}
			samples = append(samples, s)
			// run() mirrors the pending slice onto the track after every
			// sample; sample() uses its length to set baseTime once per segment.
			vt.pending = samples
			now = now.Add(40 * time.Millisecond)
		}
		// Segmenter.flush closes the final sample duration before marshalling.
		samples[len(samples)-1].Duration = vt.frameTicks
		baseTime := vt.baseTime
		data, err := mux.marshalPart(map[stream.TrackID][]*fmp4.Sample{1: samples})
		if err != nil {
			t.Fatal(err)
		}
		var parts fmp4.Parts
		if err := parts.Unmarshal(data); err != nil {
			t.Fatalf("seg %d unmarshal: %v", seg, err)
		}
		if len(parts) != 1 || len(parts[0].Tracks) != 1 {
			t.Fatalf("seg %d: %d parts", seg, len(parts))
		}
		pt := parts[0].Tracks[0]
		if pt.BaseTime != baseTime {
			t.Fatalf("seg %d tfdt=%d want %d", seg, pt.BaseTime, baseTime)
		}
		if pt.BaseTime < prevEnd {
			t.Fatalf("seg %d tfdt %d goes backwards, previous end %d", seg, pt.BaseTime, prevEnd)
		}
		var sum uint64
		for _, s := range pt.Samples {
			if s.Duration == 0 {
				t.Fatalf("seg %d contains zero-duration sample", seg)
			}
			sum += uint64(s.Duration)
		}
		if pt.BaseTime+sum != vt.dtsTicks {
			t.Fatalf("seg %d trun end=%d but dtsTicks=%d", seg, pt.BaseTime+sum, vt.dtsTicks)
		}
		prevEnd = pt.BaseTime + sum
		// Segmenter.flush clears track.pending after marshalling; the next
		// sample then snapshots the accumulated dtsTicks as the new baseTime.
		vt.pending = nil
	}
}
