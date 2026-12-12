// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package dash

import (
	"bytes"
	"context"
	"encoding/hex"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"

	"github.com/yejinlei/quickmedia/adapters"
	h264codec "github.com/yejinlei/quickmedia/container/h264"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

func TestDASHRegistryAndLiveMPD(t *testing.T) {
	if _, err := registry.SelectAdapter("dash", false, true); err != nil {
		t.Fatalf("SelectAdapter(dash): %v", err)
	}
	mpd := BuildLiveMPD(2*time.Second, 1, time.Now().UTC(), "", nil, "h264")
	if !strings.Contains(mpd, `type="dynamic"`) || !strings.Contains(mpd, `chunk-$Number$.m4s`) {
		t.Fatalf("unexpected MPD:\n%s", mpd)
	}
}

func TestCMAFUsesMonotonicDTSWithBFrameCompositionOffset(t *testing.T) {
	track := &cmafTrack{kind: stream.KindVideo, timescale: videoTimescale, frameTicks: 3000}
	now := time.Unix(100, 0)
	pts := []time.Duration{0, 80 * time.Millisecond, 40 * time.Millisecond}
	wantOffset := []int32{0, 4200, -2400}
	for i, delta := range pts {
		sample, err := (&cmafMuxer{}).sample(track, &stream.Unit{
			TrackID: 1, Codec: "h264", Kind: stream.KindVideo,
			Payload: h264codec.SyntheticAU(i == 0), PTS: now.Add(delta), DTS: now.Add(delta), Key: i == 0,
		})
		if err != nil {
			t.Fatalf("sample %d: %v", i, err)
		}
		if sample.Duration != 3000 {
			t.Errorf("sample %d duration = %d, want 3000", i, sample.Duration)
		}
		if sample.PTSOffset != wantOffset[i] {
			t.Errorf("sample %d CTS = %d, want %d", i, sample.PTSOffset, wantOffset[i])
		}
		track.pending = append(track.pending, sample)
	}
	if track.dtsTicks != 9000 {
		t.Fatalf("dtsTicks = %d, want 9000", track.dtsTicks)
	}
}

func TestCMAFInitAndFragmentRoundTrip(t *testing.T) {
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
	if len(mux.init) < 8 || string(mux.init[4:8]) != "ftyp" || !containsBox(mux.init, "moov") {
		t.Fatalf("init segment lacks ftyp/moov: %x", mux.init)
	}

	videoAU := h264codec.SyntheticAU(true)
	now := time.Unix(100, 0)
	vt := mux.tracks[1]
	vs, err := mux.sample(vt, &stream.Unit{TrackID: 1, Codec: "h264", Kind: stream.KindVideo,
		Payload: videoAU, PTS: now, DTS: now, Key: true})
	if err != nil {
		t.Fatal(err)
	}
	at := mux.tracks[2]
	as, err := mux.sample(at, &stream.Unit{TrackID: 2, Codec: "aac", Kind: stream.KindAudio,
		Payload: []byte{0x21, 0x10, 0xaa}, PTS: now, DTS: now, Key: true})
	if err != nil {
		t.Fatal(err)
	}
	data, err := mux.marshalPart(map[stream.TrackID][]*fmp4.Sample{1: {vs}, 2: {as}})
	if err != nil {
		t.Fatal(err)
	}
	if !containsBox(data, "moof") || !containsBox(data, "mdat") {
		t.Fatalf("fragment lacks moof/mdat: %x", data)
	}
	if !bytes.Contains(data, videoAU) || !bytes.Contains(data, []byte{0x21, 0x10, 0xaa}) {
		t.Fatal("fragment does not contain both video and audio sample payloads")
	}
}

type segmenterTestAdapter struct {
	*adapters.Session
}

func (a *segmenterTestAdapter) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{Name: "dash-segmenter-test", Type: registry.TAdapter}
}
func (a *segmenterTestAdapter) Schemes() []string          { return []string{"test"} }
func (a *segmenterTestAdapter) SupportsScheme(string) bool { return true }
func (a *segmenterTestAdapter) CanPublish() bool           { return true }
func (a *segmenterTestAdapter) CanPlay() bool              { return false }
func (a *segmenterTestAdapter) Publish(_ context.Context, session registry.PublishSession) (registry.Source, error) {
	_, err := session.Begin([]*stream.Track{{ID: 1, Codec: "h264", Kind: stream.KindVideo}})
	return a, err
}
func (a *segmenterTestAdapter) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, nil
}

func TestBuildLiveMPDPropagatesEscapedQueryAndStartNumber(t *testing.T) {
	available := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	timeline := []LiveTimeline{
		{StartMS: 0, Duration: 2000 * time.Millisecond},
		{StartMS: 2000, Duration: 2000 * time.Millisecond},
		{StartMS: 4000, Duration: 2000 * time.Millisecond},
	}
	mpd := BuildLiveMPD(2*time.Second, 7, available, "token=a%26b&x=1", timeline, "h264", "aac")
	if !strings.Contains(mpd, `initialization="init.mp4?token=a%26b&amp;x=1"`) ||
		!strings.Contains(mpd, `media="chunk-$Number$.m4s?token=a%26b&amp;x=1"`) {
		t.Fatalf("query was not propagated as escaped XML:\n%s", mpd)
	}
	if !strings.Contains(mpd, `startNumber="7"`) ||
		!strings.Contains(mpd, `availabilityStartTime="2026-12-11T12:00:00Z"`) {
		t.Fatalf("startNumber / AST mismatch:\n%s", mpd)
	}
	// With a SegmentTimeline the template @duration must be absent; keeping
	// both makes FFmpeg's live min-seq calculation overflow and loop on the
	// first chunk.
	if strings.Contains(mpd, `duration="2000"`) {
		t.Fatalf("template duration must be omitted when timeline is present:\n%s", mpd)
	}
	// SegmentTimeline: first entry carries n=startNumber; every entry has t/d.
	if !strings.Contains(mpd, `<S t="0" n="7" d="2000"/>`) ||
		!strings.Contains(mpd, `<S t="2000" d="2000"/>`) {
		t.Fatalf("SegmentTimeline missing n on first entry or explicit t:\n%s", mpd)
	}

	// Without a timeline the uniform duration attribute is still emitted.
	uniform := BuildLiveMPD(2*time.Second, 1, available, "", nil, "h264")
	if !strings.Contains(uniform, `duration="2000"`) {
		t.Fatalf("uniform template should keep duration:\n%s", uniform)
	}
}

func TestBuildMultiTrackMPDSeparatesTracks(t *testing.T) {
	ast := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	mpd := BuildMultiTrackMPD(2*time.Second, ast, "token=a%26b", []TrackSet{
		{ID: 1, Codec: "h264", Kind: stream.KindVideo, Timescale: 90000, Start: 3,
			Timeline: []LiveTimeline{{StartTicks: 0, DurationTicks: 180000}, {StartTicks: 180000, DurationTicks: 180000}}},
		{ID: 2, Codec: "aac", Kind: stream.KindAudio, Timescale: 44100, Start: 4,
			Timeline: []LiveTimeline{{StartTicks: 0, DurationTicks: 88200}, {StartTicks: 88200, DurationTicks: 88200}}},
	})
	if strings.Count(mpd, "<AdaptationSet") != 2 {
		t.Fatalf("want 2 AdaptationSets:\n%s", mpd)
	}
	for _, want := range []string{
		`contentType="video"`, `timescale="90000"`, `track-1/init.mp4?token=a%26b`,
		`track-1/chunk-$Number$.m4s?token=a%26b`, `codecs="avc1.42E01E"`,
		`contentType="audio"`, `timescale="44100"`, `track-2/init.mp4?token=a%26b`,
		`codecs="mp4a.40.2"`, `<S t="88200" d="88200"/>`,
	} {
		if !strings.Contains(mpd, want) {
			t.Fatalf("missing %q in:\n%s", want, mpd)
		}
	}
	if strings.Contains(mpd, `duration="2000"`) {
		t.Fatalf("timeline present: template duration must be omitted:\n%s", mpd)
	}
}

func TestSegmenterConcurrentRestartAfterCancel(t *testing.T) {
	mgr := path.NewManager(path.Config{RingSize: 64, Retain: time.Second})
	mgr.Open()
	defer mgr.Close()
	pub := &segmenterTestAdapter{Session: adapters.NewSession("test", nil)}
	if _, err := mgr.Publish(context.Background(), pub, registry.SinkRequest{Path: "live/restart"}); err != nil {
		t.Fatal(err)
	}
	defer pub.Close()

	s := NewSegmenter(mgr, "live/restart", 50*time.Millisecond)
	ctx := context.Background()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.cancel()
	s.stopping = true
	s.mu.Unlock()

	// Simulate several HTTP requests arriving while the old worker exits and
	// the replacement subscription is being established.
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Start(ctx); err != nil {
				errs <- err
				return
			}
			s.Release()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent Start: %v", err)
	}
	if err := s.Start(ctx); err != nil {
		t.Fatalf("final Start: %v", err)
	}
	s.mu.Lock()
	running := s.running && !s.stopping
	gen := s.gen
	s.mu.Unlock()
	if !running || gen != 2 {
		t.Fatalf("state running=%v gen=%d, want running generation 2", running, gen)
	}
	s.Release()
	s.mu.Lock()
	if s.idleTimer != nil {
		s.idleTimer.Stop()
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
}

func containsBox(data []byte, typ string) bool {
	for i := 0; i+8 <= len(data); {
		n := int(uint32(data[i])<<24 | uint32(data[i+1])<<16 | uint32(data[i+2])<<8 | uint32(data[i+3]))
		if n < 8 || i+n > len(data) {
			return false
		}
		if string(data[i+4:i+8]) == typ {
			return true
		}
		i += n
	}
	return false
}
