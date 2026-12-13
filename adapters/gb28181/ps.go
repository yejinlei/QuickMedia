// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package gb28181

import (
	"bytes"
	"encoding/hex"
	"time"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/container/h265"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// psStreamType is the PES stream_id family a GB/T 28181 device can send.
type psStreamType byte

const (
	psStreamProgramMap psStreamType = 0xBC
	psStreamPrivate1   psStreamType = 0xBD // private_stream_1: AAC/G711 audio
	psStreamVideo0xE0  psStreamType = 0xE0
	psStreamVideo0xE1  psStreamType = 0xE1 // 0xE1, H.265
	psStreamPadding    psStreamType = 0xBF
)

// psStream is the demux state of one elementary stream in a program stream.
type psStream struct {
	sid    psStreamType
	codec  stream.CodecID
	kind   stream.CodecKind
	track  *stream.Track
	pts    time.Time
	dts    time.Time
	hasPTS bool
	data   bytes.Buffer
}

// psDemuxer parses an MPEG-2 Program Stream (the container GB/T 28181 uses
// inside RTP) into kernel Units. It supports H.264, H.265 and AAC.
//
// A program stream is a byte stream of pack headers (00 00 01 BA) and PES
// packets (00 00 01 sid). The demuxer scans for the pack/pes start code, strips
// the pack header, parses each PES header (including PTS/DTS), then collects the
// elementary stream bytes across consecutive PES packets of the same stream id
// until the next PES of that id starts.
type psDemuxer struct {
	rem []byte

	sps  []byte
	pps  []byte
	vps  []byte
	hsps []byte
	hpps []byte

	streams  map[psStreamType]*psStream
	order    []psStreamType
	onTracks func([]*stream.Track) error
	onUnit   func(*stream.Unit) error
	tracksOK bool
}

// newPSDemuxer creates a program stream demuxer.
func newPSDemuxer(onTracks func([]*stream.Track) error, onUnit func(*stream.Unit) error) *psDemuxer {
	return &psDemuxer{
		streams:  make(map[psStreamType]*psStream),
		onTracks: onTracks,
		onUnit:   onUnit,
	}
}

// Feed ingests program stream bytes and emits Units as PES frames complete.
// It tolerates any chunk size: a RTP packet is not aligned to the 188-byte
// transport packets of a TS, so the demuxer carries a partial frame across
// calls.
func (d *psDemuxer) Feed(data []byte) error {
	buf := data
	if len(d.rem) > 0 {
		buf = append(d.rem, data...)
		d.rem = nil
	}
	for len(buf) >= 4 {
		// Find the next start code.
		idx := indexStartCode(buf)
		if idx < 0 {
			d.rem = append(d.rem[:0], buf...)
			return nil
		}
		buf = buf[idx:]
		if len(buf) < 4 {
			d.rem = append(d.rem[:0], buf...)
			return nil
		}
		sid := buf[3]
		switch psStreamType(sid) {
		case psStreamProgramMap:
			buf = skipPES(buf)
		case psStreamPadding:
			buf = skipPES(buf)
		default:
			if isVideoSID(psStreamType(sid)) || isAudioSID(psStreamType(sid)) {
				consumed, err := d.parsePES(buf)
				if err != nil {
					return err
				}
				if consumed <= 0 {
					d.rem = append(d.rem[:0], buf...)
					return nil
				}
				buf = buf[consumed:]
			} else {
				buf = skipPES(buf)
			}
		}
	}
	if len(buf) > 0 {
		d.rem = append(d.rem[:0], buf...)
	}
	return nil
}

// Flush emits any buffered PES data at end-of-stream.
func (d *psDemuxer) Flush() error {
	for _, sid := range d.order {
		ps := d.streams[sid]
		if ps.data.Len() > 0 {
			if err := d.emitPES(ps); err != nil {
				return err
			}
		}
	}
	return nil
}

// parsePES parses one PES packet starting at buf, whose first 4 bytes are the
// start code. It returns the bytes consumed, or 0 if the packet is incomplete.
func (d *psDemuxer) parsePES(buf []byte) (int, error) {
	if len(buf) < 9 {
		return 0, nil
	}
	sid := psStreamType(buf[3])
	// PES_packet_length covers the bytes after this 6-byte field.
	packetLen := int(buf[4])<<8 | int(buf[5])

	// The marker byte is buf[6]; PTS/DTS flags live at buf[7] and the header
	// data length at buf[8] for the stream id families we care about.
	flags := buf[7]
	hdrLen := int(buf[8])
	hdr := 9 + hdrLen

	var pts90, dts90 uint64
	hasPTS := false
	if isVideoSID(sid) || isAudioSID(sid) {
		if (flags&0x80) != 0 && len(buf) >= 14 {
			pts90 = parsePS90(buf[9:14])
			hasPTS = true
			if (flags&0x40) != 0 && len(buf) >= 19 {
				dts90 = parsePS90(buf[14:19])
			} else {
				dts90 = pts90
			}
		}
	}

	// A zero packet length means unbounded (video elementary streams may use
	// it). Otherwise the frame runs to the packet end.
	total := -1
	if packetLen > 0 {
		total = 6 + packetLen
		if total > len(buf) {
			return 0, nil
		}
	}
	if hdr > len(buf) {
		return 0, nil
	}

	var consumed int
	if total > 0 {
		consumed = total
	} else {
		// Unbounded: consume up to the next start code or end of buffer.
		next := indexStartCodeFrom(buf[hdr:])
		if next < 0 {
			consumed = len(buf)
		} else {
			consumed = hdr + next
		}
	}

	ps := d.streamFor(sid)
	if ps == nil {
		return consumed, nil
	}

	// A new PES of this stream id flushes the previous frame first.
	if ps.data.Len() > 0 {
		if err := d.emitPES(ps); err != nil {
			return consumed, err
		}
	}
	ps.hasPTS = hasPTS
	if hasPTS {
		ps.pts = container.FromTransportHz(uint32(pts90), container.Timescale)
		ps.dts = container.FromTransportHz(uint32(dts90), container.Timescale)
	}
	ps.data.Write(buf[hdr:consumed])
	return consumed, nil
}

// streamFor returns (creating if needed) the demux state for a stream id.
func (d *psDemuxer) streamFor(sid psStreamType) *psStream {
	if ps, ok := d.streams[sid]; ok {
		return ps
	}
	ps := &psStream{sid: sid}
	switch {
	case sid == psStreamVideo0xE1:
		// Checked before the 0xE0 range so 0xE1 is not swallowed by it.
		ps.codec = "h265"
		ps.kind = stream.KindVideo
	case sid >= psStreamVideo0xE0 && sid <= psStreamVideo0xE0+0x0F:
		ps.codec = "h264"
		ps.kind = stream.KindVideo
	case sid == psStreamPrivate1:
		// private_stream_1 carries a substream id in the first byte of the
		// elementary stream. 0x80/0x81 is AC-3, 0x90/0x91 is AAC, 0xA0..0xBF
		// is MPEG audio, 0xC0/0xC1 is LPCM, 0xC2 is MPEG-2 AAC.
		ps.codec = "aac"
		ps.kind = stream.KindAudio
	case sid >= 0xC0 && sid <= 0xDF:
		ps.codec = "aac"
		ps.kind = stream.KindAudio
	}
	d.streams[sid] = ps
	d.order = append(d.order, sid)
	return ps
}

func (d *psDemuxer) emitPES(ps *psStream) error {
	raw := append([]byte(nil), ps.data.Bytes()...)
	ps.data.Reset()
	if len(raw) == 0 {
		return nil
	}

	if ps.codec == "h264" {
		avcc := container.ParseAnnexB(raw)
		if len(avcc) == 0 {
			return nil
		}
		nals := container.ParseAU(avcc)
		isKey := false
		for _, nal := range nals {
			if len(nal.Data) == 0 {
				continue
			}
			switch nal.Data[0] & 0x1F {
			case 7:
				d.sps = append([]byte(nil), nal.Data...)
			case 8:
				d.pps = append([]byte(nil), nal.Data...)
			case 5:
				isKey = true
			}
		}
		if err := d.maybeTracks(); err != nil {
			return err
		}
		if !d.tracksOK {
			return nil
		}
		return d.onUnit(stream.NewUnit(&stream.Unit{
			TrackID: ps.track.ID,
			Codec:   "h264",
			Kind:    stream.KindVideo,
			Payload: avcc,
			PTS:     ps.pts,
			DTS:     ps.dts,
			Key:     isKey,
		}))
	}

	if ps.codec == "h265" {
		avcc := container.ParseAnnexB(raw)
		if len(avcc) == 0 {
			return nil
		}
		nals := h265.SplitNals(avcc)
		isKey := false
		for _, nal := range nals {
			if len(nal) < 2 {
				continue
			}
			switch h265.NALType(nal[0]) {
			case h265.NALVPS:
				d.vps = append([]byte(nil), nal...)
			case h265.NALSPS:
				d.hsps = append([]byte(nil), nal...)
			case h265.NALPPS:
				d.hpps = append([]byte(nil), nal...)
			}
			if h265.IsKeyNAL(h265.NALType(nal[0])) {
				isKey = true
			}
		}
		if err := d.maybeTracks(); err != nil {
			return err
		}
		if !d.tracksOK {
			return nil
		}
		return d.onUnit(stream.NewUnit(&stream.Unit{
			TrackID: ps.track.ID,
			Codec:   "h265",
			Kind:    stream.KindVideo,
			Payload: avcc,
			PTS:     ps.pts,
			DTS:     ps.dts,
			Key:     isKey,
		}))
	}

	if ps.codec == "aac" {
		if err := d.maybeTracks(); err != nil {
			return err
		}
		if !d.tracksOK {
			return nil
		}
		// Strip ADTS header if present; otherwise pass raw AAC frames.
		au := raw
		if len(au) > 7 && au[0] == 0xFF && (au[1]&0xF0) == 0xF0 {
			hdrLen := 7
			if (au[1] & 0x01) == 0 {
				hdrLen = 9
			}
			if len(au) > hdrLen {
				au = au[hdrLen:]
			}
		}
		return d.onUnit(stream.NewUnit(&stream.Unit{
			TrackID: ps.track.ID,
			Codec:   "aac",
			Kind:    stream.KindAudio,
			Payload: au,
			PTS:     ps.pts,
			DTS:     ps.dts,
			Key:     true,
		}))
	}
	return nil
}

func (d *psDemuxer) maybeTracks() error {
	if d.tracksOK {
		return nil
	}
	var tracks []*stream.Track
	for _, sid := range d.order {
		ps := d.streams[sid]
		if ps.codec == "" {
			continue
		}
		switch ps.codec {
		case "h264":
			if len(d.sps) == 0 || len(d.pps) == 0 {
				return nil
			}
			t := &stream.Track{
				ID:        stream.TrackID(len(tracks) + 1),
				Codec:     "h264",
				Kind:      stream.KindVideo,
				Timescale: container.Timescale,
				Params: map[string]string{
					"sps": hex.EncodeToString(d.sps),
					"pps": hex.EncodeToString(d.pps),
				},
			}
			ps.track = t
			tracks = append(tracks, t)
		case "h265":
			if len(d.vps) == 0 || len(d.hsps) == 0 || len(d.hpps) == 0 {
				return nil
			}
			t := &stream.Track{
				ID:        stream.TrackID(len(tracks) + 1),
				Codec:     "h265",
				Kind:      stream.KindVideo,
				Timescale: container.Timescale,
				Params: map[string]string{
					"vps": hex.EncodeToString(d.vps),
					"sps": hex.EncodeToString(d.hsps),
					"pps": hex.EncodeToString(d.hpps),
				},
			}
			ps.track = t
			tracks = append(tracks, t)
		case "aac":
			t := &stream.Track{
				ID:        stream.TrackID(len(tracks) + 1),
				Codec:     "aac",
				Kind:      stream.KindAudio,
				Timescale: 44100,
				Params: map[string]string{
					"sampleRate":       "44100",
					"numberOfChannels": "2",
				},
			}
			ps.track = t
			tracks = append(tracks, t)
		}
	}
	if len(tracks) == 0 {
		return nil
	}
	d.tracksOK = true
	if d.onTracks != nil {
		return d.onTracks(tracks)
	}
	return nil
}

// indexStartCode returns the index of the next 00 00 01 start code at or after
// 0, or -1 if none.
func indexStartCode(buf []byte) int {
	for i := 0; i+3 <= len(buf); i++ {
		if buf[i] == 0 && buf[i+1] == 0 && buf[i+2] == 1 {
			return i
		}
	}
	return -1
}

func indexStartCodeFrom(buf []byte) int {
	idx := indexStartCode(buf)
	if idx < 0 {
		return -1
	}
	return idx
}

// skipPES advances past a PES we do not care about (program stream map,
// padding). It handles the bounded and unbounded packet length forms.
func skipPES(buf []byte) []byte {
	if len(buf) < 6 {
		return buf
	}
	packetLen := int(buf[4])<<8 | int(buf[5])
	if packetLen > 0 {
		if 6+packetLen >= len(buf) {
			return buf[6+packetLen:]
		}
		return buf
	}
	// Unbounded: skip to the next start code.
	if idx := indexStartCodeFrom(buf[6:]); idx >= 0 {
		return buf[6+idx:]
	}
	return nil
}

// parsePS90 decodes a 5-byte PES PTS/DTS into a 33-bit 90kHz value.
func parsePS90(b []byte) uint64 {
	return (uint64(b[0]>>1) & 0x07 << 30) |
		(uint64(b[1]) << 22) |
		(uint64(b[2]>>1) & 0x7F << 15) |
		(uint64(b[3]) << 7) |
		(uint64(b[4]>>1) & 0x7F)
}

func isVideoSID(sid psStreamType) bool {
	return sid >= psStreamVideo0xE0 && sid <= psStreamVideo0xE0+0x0F
}

func isAudioSID(sid psStreamType) bool {
	return (sid >= 0xC0 && sid <= 0xDF) || sid == psStreamPrivate1
}
