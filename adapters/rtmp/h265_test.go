// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package rtmp

import (
	"testing"
	"time"

	"github.com/abema/go-mp4"
	gortmplib "github.com/bluenviron/gortmplib"
	"github.com/bluenviron/gortmplib/pkg/codecs"
	rtmpmsg "github.com/bluenviron/gortmplib/pkg/message"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/container/h265"
	"github.com/yejinlei/quickmedia/kernel/path"
)

// TestRTMPH265Enhanced is the Enhanced-RTMP H.265 ingest/egress round trip.
//
// It publishes a synthetic HEVC stream through gortmplib's enhanced-HEVC writer
// (sequence-start carrying VPS/SPS/PPS, then coded IRAP frames), subscribes a
// second gortmplib client, and asserts that the play side sees the same H.265
// codec with the same parameter sets. This is the property the adapter layer
// adds on top of the container codec: the sequence header travels across the
// kernel path, so a second hop (HLS fMP4, cluster mesh) can rebuild it.
func TestRTMPH265Enhanced(t *testing.T) {
	m := path.NewManager(path.DefaultConfig())
	m.Open()
	defer m.Close()

	addr := startRTMP(t, m)

	// Publisher: one enhanced-HEVC video track plus a silent AAC track, so the
	// path exercises the same two-track table a real camera pushes.
	vt := &gortmplib.Track{Codec: &codecs.H265{
		VPS: h265.SyntheticVPS(),
		SPS: h265.SyntheticSPS(),
		PPS: h265.SyntheticPPS(),
	}}
	at := &gortmplib.Track{Codec: &codecs.MPEG4Audio{Config: &mpeg4audio.AudioSpecificConfig{
		Type:          mpeg4audio.ObjectTypeAACLC,
		SampleRate:    44100,
		ChannelConfig: 2,
	}}}

	c := connectRTMP(t, addr, "cam", true)
	w := &gortmplib.Writer{Conn: c.c, Tracks: []*gortmplib.Track{vt, at}}
	if err := w.Initialize(); err != nil {
		t.Fatalf("rtmp writer: %v", err)
	}

	// The publisher's Publish blocks in the gortmplib reader's analyze loop,
	// which needs media spanning analyzePeriod (2 s) before it returns the
	// track table and Begin registers the path. Push the frames in a
	// background goroutine: the first frames unblock the analyze loop, and the
	// goroutine keeps producing media so the play side has something to drain.
	frames := h265.SyntheticAU(true)
	body := splitAU(frames)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for i := 0; i < 55; i++ {
			select {
			case <-done:
				return
			default:
			}
			dts := time.Duration(i) * frameInterval
			if err := w.WriteH265(vt, dts, dts, body); err != nil {
				t.Logf("publish stopped: %v", err)
				return
			}
			if err := w.WriteMPEG4Audio(at, dts, aau); err != nil {
				t.Logf("publish stopped: %v", err)
				return
			}
			time.Sleep(3 * time.Millisecond)
		}
	}()

	// Wait for the publisher's analyze loop to finish and the path to register.
	deadline0 := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline0) {
		if m.PathCount() > 0 && len(m.Paths()[0].Tracks) > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if m.PathCount() == 0 || len(m.Paths()[0].Tracks) == 0 {
		t.Fatalf("publisher never registered the path")
	}
	t.Logf("publisher registered %d tracks", len(m.Paths()[0].Tracks))

	// Subscriber after the path exists, so it catches the sequence-start too.
	sub := connectRTMP(t, addr, "cam", false)

	// Drain the subscriber until the play track table arrives. The H.265 track
	// must be present with the same VPS/SPS/PPS the publisher announced, which
	// is what proves the adapter round-tripped the sequence header.
	deadline := time.After(10 * time.Second)
	for {
		select {
		case res := <-sub.drn:
			if res.err != nil {
				t.Fatalf("sub read: %v", res.err)
			}
			switch msg := res.msg.(type) {
			case *rtmpmsg.VideoExSequenceStart:
				if msg.FourCC != rtmpmsg.FourCCHEVC || msg.HEVCHeader == nil {
					t.Fatalf("sequence start: want hevc, got fourCC %v", msg.FourCC)
				}
				if got := findHvcNalu(msg.HEVCHeader, h265.NALVPS); !bytesEqual(got, h265.SyntheticVPS()) {
					t.Fatalf("vps mismatch: got %x, want %x", got, h265.SyntheticVPS())
				}
				if got := findHvcNalu(msg.HEVCHeader, h265.NALSPS); !bytesEqual(got, h265.SyntheticSPS()) {
					t.Fatalf("sps mismatch: got %x, want %x", got, h265.SyntheticSPS())
				}
				if got := findHvcNalu(msg.HEVCHeader, h265.NALPPS); !bytesEqual(got, h265.SyntheticPPS()) {
					t.Fatalf("pps mismatch: got %x, want %x", got, h265.SyntheticPPS())
				}
				return
			case *rtmpmsg.VideoExCodedFrames:
				if msg.FourCC == rtmpmsg.FourCCHEVC && len(msg.Payload) > 0 {
					// Coded frames may arrive before the sequence start in a
					// race; keep draining for the header.
					continue
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for play track table")
		}
	}
}

// splitAU converts an AVCC-length-prefixed access unit into the NAL body slice
// gortmplib's WriteH265 expects.
func splitAU(au []byte) [][]byte {
	var out [][]byte
	for _, n := range container.ParseAU(au) {
		out = append(out, n.Data)
	}
	return out
}

// findHvcNalu walks the HEVC decoder configuration and returns the NAL unit
// body for the requested NAL unit type (VPS=32, SPS=33, PPS=34). It returns nil
// when the array is absent.
func findHvcNalu(h *mp4.HvcC, naluType byte) []byte {
	for _, arr := range h.NaluArrays {
		if arr.NaluType != naluType || len(arr.Nalus) == 0 {
			continue
		}
		return arr.Nalus[0].NALUnit
	}
	return nil
}
