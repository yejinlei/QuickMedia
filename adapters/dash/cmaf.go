// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package dash

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	h264codec "github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4/seekablebuffer"
	mp4codecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

const (
	videoTimescale  = 90000
	aacSamplesPerAU = 1024
)

type cmafTrack struct {
	id         int
	sourceID   stream.TrackID
	kind       stream.CodecKind
	codec      stream.CodecID
	timescale  uint32
	initCodec  mp4codecs.Codec
	baseTime   uint64
	firstPTS   time.Time
	dtsTicks   uint64
	frameTicks uint32
	pending    []*fmp4.Sample
}

type cmafMuxer struct {
	tracks   map[stream.TrackID]*cmafTrack
	init     []byte
	sequence uint32
}

func newCMAFMuxer(tracks []*stream.Track) (*cmafMuxer, error) {
	m := &cmafMuxer{tracks: make(map[stream.TrackID]*cmafTrack)}
	init := &fmp4.Init{}
	for _, t := range tracks {
		ct := &cmafTrack{id: len(init.Tracks) + 1, sourceID: t.ID, kind: t.Kind, codec: t.Codec}
		switch t.Codec {
		case "h264":
			spsHex, ppsHex := t.Param("sps"), t.Param("pps")
			if spsHex == "" || ppsHex == "" {
				return nil, errors.New("dash: h264 track missing sps/pps (waiting for keyframe)")
			}
			sps, err := hex.DecodeString(spsHex)
			if err != nil {
				return nil, fmt.Errorf("dash: invalid sps: %w", err)
			}
			pps, err := hex.DecodeString(ppsHex)
			if err != nil {
				return nil, fmt.Errorf("dash: invalid pps: %w", err)
			}
			ct.timescale = videoTimescale
			var parsedSPS h264codec.SPS
			if err := parsedSPS.Unmarshal(sps); err == nil {
				if fps := parsedSPS.FPS(); fps > 1 && fps < 1000 {
					ct.frameTicks = uint32(float64(videoTimescale) / fps)
				}
			}
			ct.initCodec = &mp4codecs.H264{SPS: sps, PPS: pps}
		case "aac":
			rate, _ := strconv.Atoi(t.Param("sampleRate"))
			ch, _ := strconv.Atoi(t.Param("numberOfChannels"))
			if rate <= 0 || ch <= 0 {
				return nil, errors.New("dash: AAC track missing sample rate/channels")
			}
			cfg := mpeg4audio.AudioSpecificConfig{
				Type:          mpeg4audio.ObjectTypeAACLC,
				SampleRate:    rate,
				ChannelConfig: uint8(ch),
			}
			if raw := t.Param("config"); raw != "" {
				b, err := hex.DecodeString(raw)
				if err == nil {
					var parsed mpeg4audio.AudioSpecificConfig
					if err := parsed.Unmarshal(b); err == nil {
						cfg = parsed
					}
				}
			}
			ct.timescale = uint32(rate)
			ct.initCodec = &mp4codecs.MPEG4Audio{Config: cfg}
		default:
			return nil, fmt.Errorf("dash: unsupported codec %s (supported: h264, aac)", t.Codec)
		}
		m.tracks[t.ID] = ct
		init.Tracks = append(init.Tracks, &fmp4.InitTrack{
			ID: ct.id, TimeScale: ct.timescale, Codec: ct.initCodec,
		})
	}
	if len(init.Tracks) == 0 {
		return nil, errors.New("dash: no tracks")
	}
	var buf seekablebuffer.Buffer
	if err := init.Marshal(&buf); err != nil {
		return nil, fmt.Errorf("dash: build init segment: %w", err)
	}
	m.init = append([]byte(nil), buf.Bytes()...)
	m.sequence = 1
	return m, nil
}

func decodeParam(params map[string]string, key string) ([]byte, error) {
	raw := params[key]
	if raw == "" {
		return nil, fmt.Errorf("dash: missing %s", key)
	}
	b, err := hex.DecodeString(raw)
	if err != nil || len(b) == 0 {
		return nil, fmt.Errorf("dash: invalid %s", key)
	}
	return b, nil
}

func (m *cmafMuxer) sample(t *cmafTrack, u *stream.Unit) (*fmp4.Sample, error) {
	ticks := t.frameTicks
	if ticks == 0 {
		if t.kind == stream.KindAudio {
			ticks = aacSamplesPerAU
		} else {
			ticks = videoTimescale / 30
		}
	}
	if len(t.pending) > 0 {
		t.pending[len(t.pending)-1].Duration = ticks
	}
	if len(t.pending) == 0 {
		t.baseTime = t.dtsTicks
	}
	var ptsOffset int32
	if !u.PTS.IsZero() {
		if t.firstPTS.IsZero() {
			t.firstPTS = u.PTS
		}
		// RTP timestamps describe presentation order. RTSP currently supplies
		// that value as PTS and leaves DTS equal to it, so subtracting adjacent
		// PTS values in arrival order would produce 80/200 ms gaps whenever
		// B-frames reorder access units. Use a monotonic decode clock and retain
		// the signed composition offset instead.
		ptsTicks := int64(u.PTS.Sub(t.firstPTS) * time.Duration(t.timescale) / time.Second)
		ptsOffset64 := ptsTicks - int64(t.dtsTicks)
		// Clamp composition offsets to a small reorder window. RTSP RTP
		// timestamps can jump when packets are dropped or when the
		// subscription starts mid-GOP; carrying such a jump into trun
		// composition offsets makes players see non-monotonic timestamps.
		// Real B-frame reordering is typically 1-2 frames, so anything
		// larger is treated as a clock discontinuity and flattened onto
		// the monotonic decode clock.
		maxOffset := int64(ticks) * 2
		if ptsOffset64 > maxOffset {
			ptsOffset64 = 0
		} else if ptsOffset64 < -maxOffset {
			ptsOffset64 = 0
		}
		ptsOffset = int32(ptsOffset64)
	}
	s := &fmp4.Sample{Duration: ticks, PTSOffset: ptsOffset}
	t.dtsTicks += uint64(ticks)
	if t.kind == stream.KindVideo {
		nals := container.ParseAU(u.Payload)
		if len(nals) == 0 {
			return nil, errors.New("dash: empty video access unit")
		}
		au := make([][]byte, len(nals))
		for i, n := range nals {
			au[i] = n.Data
		}
		if err := s.FillH264(ptsOffset, au); err != nil {
			return nil, fmt.Errorf("dash: h264 sample: %w", err)
		}
		// Parameter-set-only units are not random-access pictures. Keep them in
		// the segment, but do not mark an arbitrary SEI/SPS unit as sync.
		if !container.IsIDR(u.Payload) {
			s.IsNonSyncSample = true
		}
	} else {
		s.Payload = append([]byte(nil), u.Payload...)
	}
	return s, nil
}

// videoTrack returns the first video track, or nil for audio-only streams.
func (m *cmafMuxer) videoTrack() *cmafTrack {
	for _, t := range m.tracks {
		if t.kind == stream.KindVideo {
			return t
		}
	}
	return nil
}

func (m *cmafMuxer) marshalPart(samples map[stream.TrackID][]*fmp4.Sample) ([]byte, error) {
	part := fmp4.Part{SequenceNumber: m.sequence}
	for id, track := range m.tracks {
		ss := samples[id]
		if len(ss) == 0 {
			continue
		}
		part.Tracks = append(part.Tracks, &fmp4.PartTrack{
			ID: track.id, BaseTime: track.baseTime, Samples: ss,
		})
	}
	if len(part.Tracks) == 0 {
		return nil, nil
	}
	var buf seekablebuffer.Buffer
	if err := part.Marshal(&buf); err != nil {
		return nil, err
	}
	m.sequence++
	return append([]byte(nil), buf.Bytes()...), nil
}
