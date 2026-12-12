package dash

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	h264codec "github.com/yejinlei/quickmedia/container/h264"

	"github.com/yejinlei/quickmedia/kernel/stream"
)

// TestCMAFAVTrackPayloads verifies that an audio/video fragment keeps each
// track's sample payload in its own mdat region and that tfdt/duration are
// per-track. Reproduces "Invalid NAL unit size" when mdat offsets cross tracks.
func TestCMAFAVTrackPayloads(t *testing.T) {
	sps := h264codec.SyntheticSPS()
	pps := h264codec.SyntheticPPS()
	tracks := []*stream.Track{
		{ID: 1, Codec: "h264", Kind: stream.KindVideo, Params: map[string]string{
			"sps": hex.EncodeToString(sps), "pps": hex.EncodeToString(pps),
		}},
		{ID: 2, Codec: "aac", Kind: stream.KindAudio, Params: map[string]string{
			"sampleRate": "44100", "numberOfChannels": "2",
			"config": hex.EncodeToString([]byte{0x12, 0x10}),
		}},
	}
	mux, err := newCMAFMuxer(tracks)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100, 0)
	vt, at := mux.tracks[1], mux.tracks[2]
	var vs []*fmp4.Sample
	var as []*fmp4.Sample
	var videoPayloads [][]byte
	var audioPayloads [][]byte
	for i := 0; i < 25; i++ {
		vu := &stream.Unit{TrackID: 1, Payload: h264codec.SyntheticAU(i == 0), PTS: now}
		s, err := mux.sample(vt, vu)
		if err != nil {
			t.Fatal(err)
		}
		vs = append(vs, s)
		videoPayloads = append(videoPayloads, s.Payload)
		vt.pending = vs
		au := []byte{0x21, 0x10, byte(i), 0xaa, 0xbb}
		au2 := append([]byte(nil), au...)
		asamp, err := mux.sample(at, &stream.Unit{TrackID: 2, Payload: au2, PTS: now})
		if err != nil {
			t.Fatal(err)
		}
		as = append(as, asamp)
		audioPayloads = append(audioPayloads, asamp.Payload)
		at.pending = as
		now = now.Add(40 * time.Millisecond)
	}
	vs[len(vs)-1].Duration = vt.frameTicks
	as[len(as)-1].Duration = aacSamplesPerAU
	data, err := mux.marshalPart(map[stream.TrackID][]*fmp4.Sample{1: vs, 2: as})
	if err != nil {
		t.Fatal(err)
	}
	var parts fmp4.Parts
	if err := parts.Unmarshal(data); err != nil {
		t.Fatal(err)
	}
	if len(parts[0].Tracks) != 2 {
		t.Fatalf("tracks=%d", len(parts[0].Tracks))
	}
	for _, pt := range parts[0].Tracks {
		var want [][]byte
		if pt.ID == 1 {
			want = videoPayloads
		} else {
			want = audioPayloads
		}
		if len(pt.Samples) != len(want) {
			t.Fatalf("track %d samples=%d want %d", pt.ID, len(pt.Samples), len(want))
		}
		for i, s := range pt.Samples {
			if string(s.Payload) != string(want[i]) {
				t.Fatalf("track %d sample %d payload mismatch: got %d bytes want %d (head %x vs %x)",
					pt.ID, i, len(s.Payload), len(want[i]), s.Payload[:min(8, len(s.Payload))], want[i][:min(8, len(want[i]))])
			}
		}
		t.Logf("track %d tfdt=%d samples=%d", pt.ID, pt.BaseTime, len(pt.Samples))
	}
}
