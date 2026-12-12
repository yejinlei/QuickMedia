// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package mpegts implements the MPEG-TS over UDP / multicast protocol adapter
// and reusable 188-byte MPEG-TS demux/mux helpers shared with SRT.
package mpegts

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/yejinlei/quickmedia/adapters"
	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/container/aac"
	"github.com/yejinlei/quickmedia/container/h264"
	"github.com/yejinlei/quickmedia/container/h265"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// adtsFrameLen is the fixed ADTS header length for a single-frame packet.
const adtsFrameLen = 7

// Version is this module's version.
const Version = "0.1.0"

const (
	// TSPacketSize is the standard MPEG-TS packet length in bytes.
	TSPacketSize = 188
	// UDPChunkSize is 7 MPEG-TS packets, the standard broadcast UDP/SRT payload size.
	UDPChunkSize = 7 * TSPacketSize

	codecH264 stream.CodecID = "h264"
	codecH265 stream.CodecID = "h265"
	codecAAC  stream.CodecID = "aac"
)

func init() {
	registry.Register(&Adapter{})
}

// Adapter implements registry.Adapter for MPEG-TS over UDP/multicast.
type Adapter struct {
	remote string
}

// ModuleInfo implements registry.Adapter.
func (a *Adapter) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{
		Name: "mpegts", Version: Version, Type: registry.TAdapter,
		MinKernel: "0.1.0", Priority: 100, Dir: "adapters/mpegts",
	}
}

// Schemes implements registry.Adapter.
func (a *Adapter) Schemes() []string { return []string{"mpegts", "udp"} }

// SupportsScheme implements registry.Adapter.
func (a *Adapter) SupportsScheme(scheme string) bool {
	return scheme == "mpegts" || scheme == "udp"
}

// CanPublish implements registry.Adapter.
func (a *Adapter) CanPublish() bool { return true }

// CanPlay implements registry.Adapter.
func (a *Adapter) CanPlay() bool { return true }

// Publish implements registry.Adapter.
func (a *Adapter) Publish(ctx context.Context, s registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("mpegts: use UDPReceiver for UDP ingest")
}

// Play implements registry.Adapter.
func (a *Adapter) Play(ctx context.Context, s registry.PlaySession) (registry.Sink, error) {
	return nil, errors.New("mpegts: use UDPSender for UDP egress")
}

// --- Demuxer ---------------------------------------------------------------

type pesBuf struct {
	streamType byte
	codec      stream.CodecID
	kind       stream.CodecKind
	track      *stream.Track
	pts        time.Time
	dts        time.Time
	hasPTS     bool
	data       bytes.Buffer
}

// Demuxer parses a stream of 188-byte MPEG-TS packets into kernel Units.
// It supports H.264 (0x1b, Annex-B) and AAC (0x0f, ADTS).
type Demuxer struct {
	pmtPID uint16
	pids   map[uint16]*pesBuf
	rem    []byte

	sps []byte
	pps []byte

	// hevc parameter sets, tracked separately from H.264 because the NAL header
	// is 2 bytes and the type field is 6 bits (container.ParseAU would
	// misclassify them as H.264 types).
	vps  []byte
	hsps []byte
	hpps []byte

	onTracks func([]*stream.Track) error
	onUnit   func(*stream.Unit) error
	tracksOK bool
}

// NewDemuxer creates an MPEG-TS demuxer.
func NewDemuxer(onTracks func([]*stream.Track) error, onUnit func(*stream.Unit) error) *Demuxer {
	return &Demuxer{
		pids:     make(map[uint16]*pesBuf),
		onTracks: onTracks,
		onUnit:   onUnit,
	}
}

// Feed ingests raw MPEG-TS bytes (any chunk size) and emits Units as PES frames complete.
func (d *Demuxer) Feed(data []byte) error {
	buf := data
	if len(d.rem) > 0 {
		buf = append(d.rem, data...)
		d.rem = nil
	}
	for len(buf) >= TSPacketSize {
		// Sync on 0x47
		if buf[0] != 0x47 {
			idx := bytes.IndexByte(buf, 0x47)
			if idx < 0 {
				return nil
			}
			buf = buf[idx:]
			if len(buf) < TSPacketSize {
				break
			}
		}
		pkt := buf[:TSPacketSize]
		buf = buf[TSPacketSize:]
		if err := d.parsePacket(pkt); err != nil {
			return err
		}
	}
	if len(buf) > 0 {
		d.rem = append(d.rem[:0], buf...)
	}
	return nil
}

// Flush emits any buffered PES frames at end-of-stream.
func (d *Demuxer) Flush() error {
	for _, pb := range d.pids {
		if pb.data.Len() > 0 {
			if err := d.emitPES(pb); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *Demuxer) parsePacket(pkt []byte) error {
	pusi := (pkt[1] & 0x40) != 0
	pid := (uint16(pkt[1]&0x1F) << 8) | uint16(pkt[2])
	afc := (pkt[3] >> 4) & 0x03

	pos := 4
	if afc == 2 || afc == 3 {
		if pos >= TSPacketSize {
			return nil
		}
		afLen := int(pkt[pos])
		pos += 1 + afLen
	}
	if afc == 0 || afc == 2 || pos >= TSPacketSize {
		return nil
	}
	payload := pkt[pos:]

	if pid == 0x0000 {
		d.parsePAT(payload, pusi)
		return nil
	}
	if d.pmtPID != 0 && pid == d.pmtPID {
		d.parsePMT(payload, pusi)
		return nil
	}
	pb, ok := d.pids[pid]
	if !ok {
		return nil
	}
	if pusi {
		if pb.data.Len() > 0 {
			if err := d.emitPES(pb); err != nil {
				return err
			}
		}
		if len(payload) < 9 || payload[0] != 0 || payload[1] != 0 || payload[2] != 1 {
			return nil
		}
		flags := payload[7]
		hdrLen := int(payload[8])
		esStart := 9 + hdrLen
		if esStart > len(payload) {
			return nil
		}
		pb.hasPTS = false
		if (flags&0x80) != 0 && len(payload) >= 14 {
			pts90 := parseTS90(payload[9:14])
			pb.pts = container.FromTransportHz(uint32(pts90), container.Timescale)
			pb.dts = pb.pts
			pb.hasPTS = true
			if (flags&0x40) != 0 && len(payload) >= 19 {
				dts90 := parseTS90(payload[14:19])
				pb.dts = container.FromTransportHz(uint32(dts90), container.Timescale)
			}
		}
		pb.data.Write(payload[esStart:])
	} else if pb.data.Len() > 0 {
		pb.data.Write(payload)
	}
	return nil
}

func (d *Demuxer) parsePAT(payload []byte, pusi bool) {
	if pusi && len(payload) > 0 {
		ptr := int(payload[0])
		if 1+ptr >= len(payload) {
			return
		}
		payload = payload[1+ptr:]
	}
	if len(payload) < 12 || payload[0] != 0x00 {
		return
	}
	secLen := int(payload[1]&0x0F)<<8 | int(payload[2])
	end := 3 + secLen - 4
	if end > len(payload) {
		end = len(payload)
	}
	for i := 8; i+4 <= end; i += 4 {
		progNum := uint16(payload[i])<<8 | uint16(payload[i+1])
		pid := uint16(payload[i+2]&0x1F)<<8 | uint16(payload[i+3])
		if progNum != 0 {
			d.pmtPID = pid
			return
		}
	}
}

func (d *Demuxer) parsePMT(payload []byte, pusi bool) {
	if pusi && len(payload) > 0 {
		ptr := int(payload[0])
		if 1+ptr >= len(payload) {
			return
		}
		payload = payload[1+ptr:]
	}
	if len(payload) < 12 || payload[0] != 0x02 {
		return
	}
	secLen := int(payload[1]&0x0F)<<8 | int(payload[2])
	progInfoLen := int(payload[10]&0x0F)<<8 | int(payload[11])
	pos := 12 + progInfoLen
	end := 3 + secLen - 4
	if end > len(payload) {
		end = len(payload)
	}
	for pos+5 <= end {
		st := payload[pos]
		esPID := uint16(payload[pos+1]&0x1F)<<8 | uint16(payload[pos+2])
		esInfoLen := int(payload[pos+3]&0x0F)<<8 | int(payload[pos+4])
		pos += 5 + esInfoLen
		if _, exists := d.pids[esPID]; exists {
			continue
		}
		switch st {
		case container.TSStreamTypeH264:
			d.pids[esPID] = &pesBuf{streamType: st, codec: codecH264, kind: stream.KindVideo}
		case container.TSStreamTypeH265:
			d.pids[esPID] = &pesBuf{streamType: st, codec: codecH265, kind: stream.KindVideo}
		case container.TSStreamTypeAAC:
			d.pids[esPID] = &pesBuf{streamType: st, codec: codecAAC, kind: stream.KindAudio}
		}
	}
}

func (d *Demuxer) emitPES(pb *pesBuf) error {
	raw := append([]byte(nil), pb.data.Bytes()...)
	pb.data.Reset()
	if len(raw) == 0 {
		return nil
	}
	if pb.codec == codecH264 {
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
			nt := nal.Data[0] & 0x1F
			switch nt {
			case 7:
				d.sps = append([]byte(nil), nal.Data...)
			case 8:
				d.pps = append([]byte(nil), nal.Data...)
			case 5:
				isKey = true
			}
		}
		if !d.tracksOK {
			if err := d.maybePublishTracks(); err != nil {
				return err
			}
		}
		if !d.tracksOK {
			return nil
		}
		u := stream.NewUnit(&stream.Unit{
			TrackID: pb.track.ID,
			Codec:   codecH264,
			Kind:    stream.KindVideo,
			Payload: avcc,
			PTS:     pb.pts,
			DTS:     pb.dts,
			Key:     isKey,
		})
		return d.onUnit(u)
	}

	if pb.codec == codecH265 {
		// HEVC parameter sets are tracked with the 6-bit type of a 2-byte NAL
		// header, not the 5-bit H.264 type container.ParseAU assumes.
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
		if !d.tracksOK {
			if err := d.maybePublishTracks(); err != nil {
				return err
			}
		}
		if !d.tracksOK {
			return nil
		}
		u := stream.NewUnit(&stream.Unit{
			TrackID: pb.track.ID,
			Codec:   codecH265,
			Kind:    stream.KindVideo,
			Payload: avcc,
			PTS:     pb.pts,
			DTS:     pb.dts,
			Key:     isKey,
		})
		return d.onUnit(u)
	}

	if pb.codec == codecAAC {
		if !d.tracksOK {
			if err := d.maybePublishTracks(); err != nil {
				return err
			}
		}
		if !d.tracksOK {
			return nil
		}
		// Strip ADTS 7-byte header if present.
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
		u := stream.NewUnit(&stream.Unit{
			TrackID: pb.track.ID,
			Codec:   codecAAC,
			Kind:    stream.KindAudio,
			Payload: au,
			PTS:     pb.pts,
			DTS:     pb.dts,
			Key:     true,
		})
		return d.onUnit(u)
	}
	return nil
}

func (d *Demuxer) maybePublishTracks() error {
	if d.tracksOK {
		return nil
	}
	var tracks []*stream.Track
	for _, pb := range d.pids {
		if pb.codec == codecH264 {
			if len(d.sps) == 0 || len(d.pps) == 0 {
				return nil // wait for SPS/PPS
			}
			t := &stream.Track{
				ID:        stream.TrackID(len(tracks) + 1),
				Codec:     codecH264,
				Kind:      stream.KindVideo,
				Timescale: container.Timescale,
				Params: map[string]string{
					"sps": hex.EncodeToString(d.sps),
					"pps": hex.EncodeToString(d.pps),
				},
			}
			pb.track = t
			tracks = append(tracks, t)
		}
		if pb.codec == codecH265 {
			if len(d.vps) == 0 || len(d.hsps) == 0 || len(d.hpps) == 0 {
				return nil // wait for VPS/SPS/PPS
			}
			t := &stream.Track{
				ID:        stream.TrackID(len(tracks) + 1),
				Codec:     codecH265,
				Kind:      stream.KindVideo,
				Timescale: container.Timescale,
				Params: map[string]string{
					"vps": hex.EncodeToString(d.vps),
					"sps": hex.EncodeToString(d.hsps),
					"pps": hex.EncodeToString(d.hpps),
				},
			}
			pb.track = t
			tracks = append(tracks, t)
		}
	}
	for _, pb := range d.pids {
		if pb.codec == codecAAC {
			t := &stream.Track{
				ID:        stream.TrackID(len(tracks) + 1),
				Codec:     codecAAC,
				Kind:      stream.KindAudio,
				Timescale: 44100,
				Params: map[string]string{
					"sampleRate":       strconv.Itoa(44100),
					"numberOfChannels": strconv.Itoa(2),
				},
			}
			pb.track = t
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

func parseTS90(b []byte) uint64 {
	return (uint64(b[0]>>1) & 0x07 << 30) |
		(uint64(b[1]) << 22) |
		(uint64(b[2]>>1) & 0x7F << 15) |
		(uint64(b[3]) << 7) |
		(uint64(b[4]>>1) & 0x7F)
}

// --- Muxer (Standard ISO 13818-1 MPEG-TS) ----------------------------------

const (
	patPID   uint16 = 0x0000
	pmtPID   uint16 = 0x1000
	videoPID uint16 = 0x0100
	audioPID uint16 = 0x0101
)

var mpegCRC32Table = func() [256]uint32 {
	var t [256]uint32
	for i := 0; i < 256; i++ {
		c := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if c&0x80000000 != 0 {
				c = (c << 1) ^ 0x04C11DB7
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return t
}()

func mpegCRC32(b []byte) uint32 {
	crc := uint32(0xFFFFFFFF)
	for _, v := range b {
		crc = (crc << 8) ^ mpegCRC32Table[byte(crc>>24)^v]
	}
	return crc
}

// Muxer multiplexes kernel Units into standard ISO 13818-1 188-byte MPEG-TS
// packets and batches them into 1316-byte (7-packet) broadcast UDP/SRT chunks.
//
// Track presence is discovered on the fly: the PAT/PMT are rebuilt whenever the
// codec set changes, which lets a pure-video source demux cleanly without an
// audio PMT entry. H.264 SPS/PPS are carried in-band (Annex-B), so a subscriber
// that begins mid-stream must see them on the first keyframe; the muxer keeps
// the last seen parameter sets and prepends them to every H.264 keyframe so a
// late joiner can decode immediately.
type Muxer struct {
	emitChunk  func([]byte) error
	buf        []byte
	cc         map[uint16]byte
	sentTables bool
	needsPMT   bool

	videoPID uint16
	audioPID uint16
	hasVideo bool
	hasAudio bool

	// lastSPS/lastPPS remember the most recent H.264 parameter sets.
	lastSPS []byte
	lastPPS []byte
	// lastVPS/lastHSPS/lastHPPS remember the most recent HEVC parameter sets.
	lastVPS  []byte
	lastHSPS []byte
	lastHPPS []byte
	// videoStreamType is the PMT stream_type of the video elementary stream,
	// 0x1b for H.264 and 0x24 for H.265. A muxer must not advertise an H.265
	// elementary stream under the H.264 type: demuxers key their parser off
	// that byte and would hand HEVC NAL units to an H.264 decoder.
	videoStreamType byte
	// aacSR/aacCh are derived from the first AAC unit's AudioSpecificConfig.
	aacSR int
	aacCh uint8

	// lastDTS holds the last emitted PES DTS per PID (90 kHz clock). When a
	// kernel unit carries PTS/DTS that collides with the previous PES (AAC
	// units commonly share the same PTS because they're aligned to the video
	// frame), the next PES is nudged forward by 1 tick so every demuxer sees
	// a strictly monotonic stream — otherwise FFmpeg and ffmpeg warn "non
	// monotonically increasing dts".
	lastDTS map[uint16]uint64

	// needKeyframePPS flips true when InitFromTracks seeded SPS/PPS and the
	// subscriber hasn't seen a keyframe yet. Without it the first frame a
	// subscriber reads is almost always an inter-frame (the ring buffer head
	// lands between keyframes), so WriteUnit skips prepend and demuxers
	// crash on "non-existing PPS 0 referenced" until the next GOP boundary.
	needKeyframePPS bool
}

// NewMuxer creates a standard broadcast MPEG-TS muxer.
func NewMuxer(emitChunk func([]byte) error) *Muxer {
	return &Muxer{
		emitChunk: emitChunk,
		buf:       make([]byte, 0, UDPChunkSize),
		cc:        make(map[uint16]byte),
		videoPID:  videoPID,
		audioPID:  audioPID,
		lastDTS:   make(map[uint16]uint64),
	}
}

// InitFromTracks seeds H.264 SPS/PPS and AAC AudioSpecificConfig from the
// published track list. Kernel Units carry only slice data — SPS/PPS live in
// Track.Params (hex-sprop-parameter-sets style). Without this seeding, TS
// subscribers that attach before any in-band SPS/PPS trip would fail to decode
// the first IDR they see.
func (m *Muxer) InitFromTracks(tracks []*stream.Track) {
	for _, t := range tracks {
		switch t.Codec {
		case codecH264, codecH265:
			if hexSPS := t.Params["sps"]; hexSPS != "" {
				if b, err := hex.DecodeString(hexSPS); err == nil {
					m.lastSPS = append([]byte(nil), b...)
				}
			}
			if hexPPS := t.Params["pps"]; hexPPS != "" {
				if b, err := hex.DecodeString(hexPPS); err == nil {
					m.lastPPS = append([]byte(nil), b...)
				}
			}
			if t.Codec == codecH265 {
				m.videoStreamType = container.TSStreamTypeH265
				if hexVPS := t.Params["vps"]; hexVPS != "" {
					if b, err := hex.DecodeString(hexVPS); err == nil {
						m.lastVPS = append([]byte(nil), b...)
					}
				}
				if len(m.lastSPS) > 0 {
					m.lastHSPS = m.lastSPS
				}
				if len(m.lastPPS) > 0 {
					m.lastHPPS = m.lastPPS
				}
			} else {
				m.videoStreamType = container.TSStreamTypeH264
			}
		case codecAAC:
			if hexASC := t.Params["asc"]; hexASC != "" {
				if b, err := hex.DecodeString(hexASC); err == nil && len(b) >= 2 {
					m.readAACConfig(b)
				}
			}
		}
	}
	// The subscriber hasn't seen a keyframe yet; the next video unit will
	// prepend SPS/PPS (even if it's an inter-frame) and PAT/PMT will re-emit.
	if m.isVideoStreamH265() {
		if len(m.lastVPS) > 0 && len(m.lastHSPS) > 0 && len(m.lastHPPS) > 0 {
			m.needKeyframePPS = true
			m.needsPMT = true
		}
	} else if len(m.lastSPS) > 0 && len(m.lastPPS) > 0 {
		m.needKeyframePPS = true
		m.needsPMT = true
	}
}

// isVideoStreamH265 reports whether this muxer emits an H.265 elementary
// stream, which decides the PMT stream_type and the parameter sets to prepend.
func (m *Muxer) isVideoStreamH265() bool {
	return m.videoStreamType == container.TSStreamTypeH265
}

// WriteUnit multiplexes one kernel Unit into standard MPEG-TS packets.
func (m *Muxer) WriteUnit(u *stream.Unit) error {
	switch u.Codec {
	case codecH264, codecH265:
		if !m.hasVideo {
			m.hasVideo = true
			m.needsPMT = true
		}
		if m.videoStreamType == 0 {
			if u.Codec == codecH265 {
				m.videoStreamType = container.TSStreamTypeH265
			} else {
				m.videoStreamType = container.TSStreamTypeH264
			}
		}
	case codecAAC:
		if !m.hasAudio {
			m.hasAudio = true
			m.needsPMT = true
			m.readAACConfig(u.Payload)
		}
	default:
		return nil
	}

	if m.needsPMT || m.needKeyframePPS || (u.Codec == codecH264 && u.Key) {
		// PAT is tiny; always re-emit it before the PMT to keep the table set
		// synchronized across demuxers that subscribe late.
		if err := m.writePacket(m.buildPAT()); err != nil {
			return err
		}
		if err := m.writePacket(m.buildPMT()); err != nil {
			return err
		}
		m.sentTables = true
		m.needsPMT = false
	}

	var (
		pid      uint16
		streamID byte
		esData   []byte
	)
	switch u.Codec {
	case codecH264, codecH265:
		pid = m.videoPID
		streamID = 0xE0
		// Kernel stores H.264/H.265 in AVCC; MPEG-TS requires Annex-B.
		if ab := container.AnnexB(u.Payload); len(ab) > 0 {
			esData = ab
		} else {
			esData = u.Payload
		}
		// Capture parameter sets as they drift through. The Annex-B form already
		// carries its own length-prefixed NALs, so ParseAU below will find
		// them even without a reload; we still keep them for prepending.
		if m.videoStreamType == container.TSStreamTypeH265 {
			for _, nal := range h265.SplitNals(container.ParseAnnexB(esData)) {
				if len(nal) < 2 {
					continue
				}
				switch h265.NALType(nal[0]) {
				case h265.NALVPS:
					m.lastVPS = append([]byte(nil), nal...)
				case h265.NALSPS:
					m.lastHSPS = append([]byte(nil), nal...)
				case h265.NALPPS:
					m.lastHPPS = append([]byte(nil), nal...)
				}
			}
			// On every HEVC keyframe (and the first video unit after
			// InitFromTracks) prepend a fresh VPS/SPS/PPS in Annex-B so a late
			// subscriber can decode the first keyframe it sees.
			if (u.Key || m.needKeyframePPS) && len(m.lastVPS) > 0 && len(m.lastHSPS) > 0 && len(m.lastHPPS) > 0 {
				prefix := make([]byte, 0, 15+len(m.lastVPS)+len(m.lastHSPS)+len(m.lastHPPS)+len(esData))
				prefix = append(prefix, 0, 0, 0, 1)
				prefix = append(prefix, m.lastVPS...)
				prefix = append(prefix, 0, 0, 0, 1)
				prefix = append(prefix, m.lastHSPS...)
				prefix = append(prefix, 0, 0, 0, 1)
				prefix = append(prefix, m.lastHPPS...)
				prefix = append(prefix, esData...)
				esData = prefix
				m.needKeyframePPS = false
			}
		} else {
			for _, nal := range container.ParseAU(container.ParseAnnexB(esData)) {
				if nal.Data == nil {
					continue
				}
				nt := nal.Data[0] & 0x1F
				switch nt {
				case 7:
					m.lastSPS = append([]byte(nil), nal.Data...)
				case 8:
					m.lastPPS = append([]byte(nil), nal.Data...)
				}
			}
			// On every H.264 keyframe prepend a fresh SPS/PPS in Annex-B. Late
			// subscribers don't know the stream started at all — they need to
			// decode the first keyframe they see. We also prepend on the first
			// video unit InitFromTracks set needKeyframePPS: the ring buffer head
			// almost never lands on a keyframe, so without this demuxers would
			// have to wait up to a full GOP for parameter sets to appear.
			if (u.Key || m.needKeyframePPS) && len(m.lastSPS) > 0 && len(m.lastPPS) > 0 {
				prefix := make([]byte, 0, 12+len(m.lastSPS)+len(m.lastPPS)+len(esData))
				prefix = append(prefix, 0, 0, 0, 1)
				prefix = append(prefix, m.lastSPS...)
				prefix = append(prefix, 0, 0, 0, 1)
				prefix = append(prefix, m.lastPPS...)
				prefix = append(prefix, esData...)
				esData = prefix
				m.needKeyframePPS = false
			}
		}
	case codecAAC:
		pid = m.audioPID
		streamID = 0xC0
		if sr, ch := m.aacInfo(); sr > 0 && len(u.Payload) > adtsFrameLen {
			if hdr := aac.MakeADTSHeader(sr, ch, u.Payload); len(hdr) > 0 {
				esData = append(hdr, u.Payload...)
			} else {
				esData = u.Payload
			}
		} else {
			esData = u.Payload
		}
	default:
		return nil
	}

	pes := m.buildPES(pid, streamID, u.PTS, u.DTS, esData)
	return m.packetize(pid, pes)
}

func (m *Muxer) aacInfo() (int, uint8) {
	return m.aacSR, m.aacCh
}

// readAACConfig peeks at the first AAC payload to recover sample rate / channels.
// Kernel payloads are raw AAC (no ADTS), in which case we fall back to the common
// 44.1 kHz / stereo layout — the decoder will still play correctly because ADTS
// we emit carries the exact frame length.
func (m *Muxer) readAACConfig(payload []byte) {
	if m.aacSR != 0 {
		return
	}
	if len(payload) >= adtsFrameLen && payload[0] == 0xFF && (payload[1]&0xF0) == 0xF0 {
		// Already ADTS: decode header bits 95-104 to recover sample rate.
		idx := (payload[2] & 0x0F) >> 0
		ch := (payload[2]&0x01)<<2 | (payload[3]&0xC0)>>6
		switch idx {
		case 0:
			m.aacSR, m.aacCh = 96000, uint8(ch)
		case 1:
			m.aacSR, m.aacCh = 88200, uint8(ch)
		case 2:
			m.aacSR, m.aacCh = 64000, uint8(ch)
		case 3:
			m.aacSR, m.aacCh = 48000, uint8(ch)
		case 4:
			m.aacSR, m.aacCh = 44100, uint8(ch)
		case 5:
			m.aacSR, m.aacCh = 32000, uint8(ch)
		default:
			m.aacSR, m.aacCh = 44100, 2
		}
		if m.aacCh == 0 || m.aacCh > 7 {
			m.aacCh = 2
		}
		return
	}
	m.aacSR = 44100
	m.aacCh = 2
}

// Flush sends any remaining buffered TS packets.
func (m *Muxer) Flush() error {
	if len(m.buf) == 0 {
		return nil
	}
	err := m.emitChunk(m.buf)
	m.buf = m.buf[:0]
	return err
}

func (m *Muxer) nextCC(pid uint16) byte {
	c := m.cc[pid] & 0x0F
	m.cc[pid] = (c + 1) & 0x0F
	return c
}

func (m *Muxer) writePacket(pkt []byte) error {
	m.buf = append(m.buf, pkt...)
	if len(m.buf) >= UDPChunkSize {
		if err := m.emitChunk(m.buf[:UDPChunkSize]); err != nil {
			return err
		}
		m.buf = m.buf[:0]
	}
	return nil
}

func (m *Muxer) buildPAT() []byte {
	// PAT section (ISO 13818-1 §2.4.4.3):
	//   table_id(1) + section_length(2) + transport_stream_id(2) +
	//   version_curr(1) + section_number(1) + last_section_number(1) +
	//   program_number(2) + pmt_pid(2) + CRC(4)
	// section_length excludes table_id itself — it counts everything from
	// section_length[0] through the CRC (15 bytes here). A fixed 0x00D used
	// to encode the wrong value, which made every demuxer read the section
	// 2 bytes short and then desynchronise the PMT table body.
	pmt := pidBytes(pmtPID)
	secBody := []byte{
		0x00, 0x01, // transport_stream_id
		0xC1,       // version 0, current_next=1
		0x00, 0x00, // section_number, last_section_number
		0x00, 0x01, // program_number = 1
		pmt[0], pmt[1],
	}
	sec := []byte{0x00, 0xB0, byte(len(secBody) + 4)} // table_id + section_length
	sec = append(sec, secBody...)
	crc := mpegCRC32(sec)
	sec = append(sec, byte(crc>>24), byte(crc>>16), byte(crc>>8), byte(crc))

	pkt := make([]byte, TSPacketSize)
	for i := range pkt {
		pkt[i] = 0xFF
	}
	pkt[0] = 0x47
	pkt[1] = 0x40 // PUSI=1, PID=0x0000
	pkt[2] = 0x00
	pkt[3] = 0x10 | m.nextCC(patPID) // AFC=01 (payload only)
	pkt[4] = 0x00                    // pointer_field
	copy(pkt[5:], sec)
	return pkt
}

// 13-bit PID → 2 bytes: first byte has 0xE0 (3 reserved high bits) | top 5 bits of PID; second byte has low 8 bits.
func pidBytes(pid uint16) [2]byte {
	return [2]byte{
		byte(0xE0 | ((pid >> 8) & 0x1F)),
		byte(pid & 0xFF),
	}
}

func (m *Muxer) buildPMT() []byte {
	// Dynamic PMT: only include stream entries that have actually shown up.
	// Pure-video sources demux cleanly with an empty audio section, and an
	// audio-only path doesn't need an H.264 entry either.
	type entry struct {
		st        byte
		pid       uint16
		esInfoLen uint16 // 0 = no descriptors, most common case
	}
	var entries []entry
	pcrPID := uint16(0x1FFF)
	if m.hasVideo {
		st := m.videoStreamType
		if st == 0 {
			// Track discovery happened without InitFromTracks: default to the
			// H.264 stream type rather than leaving an invalid PMT entry.
			st = container.TSStreamTypeH264
		}
		entries = append(entries, entry{st, m.videoPID, 0})
		pcrPID = m.videoPID
	}
	if m.hasAudio {
		entries = append(entries, entry{container.TSStreamTypeAAC, m.audioPID, 0})
	}

	// PMT stream entry (ISO 13818-1 §2.4.4.8) is 5 bytes:
	//   stream_type(1) + PID_reserved3+high5(1) + PID_low(1) +
	//     ESinfo_reserved3+high5(1) + ESinfo_low(1)
	// My previous writer emitted 0xF0 0x00 as ES_info_length — this is the
	// low/high split of 0, so the high byte must be 0xE0 (111_00000), not
	// 0xF0. 0xF0 = 111_10000 declares 4096 bytes of descriptor to follow,
	// which made every post-PMT demuxer read garbage as stream entries.
	pay := make([]byte, 0, 32)
	for _, e := range entries {
		pay = append(pay,
			e.st,
			byte(0xE0|((e.pid>>8)&0x1F)),
			byte(e.pid&0xFF),
			byte(0xE0|((e.esInfoLen>>8)&0x1F)),
			byte(e.esInfoLen&0xFF),
		)
	}

	pmtPIDBytes := pidBytes(pmtPID)
	secLen := 9 + len(pay) + 4 // 9 = section header after table_id, 4 CRC

	sec := make([]byte, 0, 12+len(pay)+4)
	sec = append(sec,
		0x02,                   // table_id = PMT
		byte(0xB0|(secLen>>8)), // section_syntax_indicator + length
		byte(secLen&0xFF),
		0x00, 0x01, // program_number = 1
		0xC1,       // version 0, current_next=1
		0x00, 0x00, // section_number, last_section_number
		byte((pcrPID>>8)&0x1F)|0xE0, byte(pcrPID&0xFF), // PCR_PID (pcrPID ∈ {videoPID, 0x1FFF})
		0xE0, 0x00, // program_info_length = 0 (no descriptors)
	)
	sec = append(sec, pay...)
	crc := mpegCRC32(sec)
	sec = append(sec, byte(crc>>24), byte(crc>>16), byte(crc>>8), byte(crc))

	pkt := make([]byte, TSPacketSize)
	for i := range pkt {
		pkt[i] = 0xFF
	}
	pkt[0] = 0x47
	pkt[1] = 0x40 | pmtPIDBytes[0]
	pkt[2] = pmtPIDBytes[1]
	pkt[3] = 0x10 | m.nextCC(pmtPID)
	pkt[4] = 0x00 // pointer_field
	copy(pkt[5:], sec)
	return pkt
}

// buildPES constructs a PES packet header + ES bytes for one kernel unit. It
// also enforces a per-PID strictly monotonic DTS with a minimum 3-tick gap.
// Kernel PTS values are often rounded to sample-integer units — AAC runs at
// 44.1 kHz and 1024-sample AU produces PTS increments of barely 1 tick at the
// TS 90 kHz clock. Downstream demuxers and remuxers treat sub-2-tick gaps as
// effectively identical timestamps and refuse to hand them to their own
// consumers with "non monotonically increasing dts". We bump duplicates by
// enough ticks to keep every PES ≥ previous + 3.
func (m *Muxer) buildPES(pid uint16, streamID byte, pts, dts time.Time, es []byte) []byte {
	const clk = 90_000
	const minStep = 3 // 3 ticks ≈ 33 µs; safely above any encoder precision error
	toTicks := func(t time.Time) uint64 {
		if t.IsZero() {
			return 0
		}
		return uint64(t.UnixNano()) * clk / uint64(time.Second)
	}

	hasPTS := !pts.IsZero()
	hasExplicitDTS := !dts.IsZero() && !dts.Equal(pts)

	var ptsTicks, dtsTicks uint64
	if hasPTS {
		ptsTicks = toTicks(pts)
	}
	if hasPTS && hasExplicitDTS {
		dtsTicks = toTicks(dts)
	} else if hasPTS {
		// No B-frames: PTS == DTS in the transport layer, even though the PES
		// flags byte won't declare DTS explicitly.
		dtsTicks = ptsTicks
	}

	// Clamp DTS strictly above the previous PES on this PID with a minimum
	// step so sub-tick precision noise from the encoder doesn't collapse two
	// PES into the same demuxer timestamp slot.
	if dtsTicks > 0 {
		if prev, ok := m.lastDTS[pid]; ok {
			if dtsTicks < prev+minStep {
				dtsTicks = prev + minStep
				// Keep PTS equal to DTS for non-B-frame (flags=0x80) PES so
				// the demuxer sees PTS == DTS as spec-compliant.
				if !hasExplicitDTS {
					ptsTicks = dtsTicks
				}
			}
		}
		m.lastDTS[pid] = dtsTicks
	}

	var opt []byte
	flags := byte(0x00)
	if hasPTS && hasExplicitDTS {
		flags = 0xC0
		opt = append(opt, encodeTS90(ptsTicks, 0x30)...)
		opt = append(opt, encodeTS90(dtsTicks, 0x10)...)
	} else if hasPTS {
		flags = 0x80
		opt = append(opt, encodeTS90(ptsTicks, 0x20)...)
	}

	pesLen := 3 + len(opt) + len(es)
	if pesLen > 0xFFFF {
		pesLen = 0 // unbounded video PES
	}
	out := make([]byte, 0, 9+len(opt)+len(es))
	out = append(out, 0x00, 0x00, 0x01, streamID, byte(pesLen>>8), byte(pesLen), 0x80, flags, byte(len(opt)))
	out = append(out, opt...)
	out = append(out, es...)
	return out
}

func encodeTS90(v uint64, prefix byte) []byte {
	return []byte{
		prefix | byte((v>>29)&0x0E) | 0x01,
		byte((v >> 22) & 0xFF),
		byte((v>>14)&0xFE) | 0x01,
		byte((v >> 7) & 0xFF),
		byte((v<<1)&0xFE) | 0x01,
	}
}

func (m *Muxer) packetize(pid uint16, pes []byte) error {
	first := true
	for len(pes) > 0 {
		pkt := make([]byte, TSPacketSize)
		pkt[0] = 0x47
		pkt[1] = byte((pid >> 8) & 0x1F)
		if first {
			pkt[1] |= 0x40 // PUSI=1
			first = false
		}
		pkt[2] = byte(pid & 0xFF)

		const maxPayload = TSPacketSize - 4
		if len(pes) >= maxPayload {
			pkt[3] = 0x10 | m.nextCC(pid) // AFC=01 (payload only)
			copy(pkt[4:], pes[:maxPayload])
			pes = pes[maxPayload:]
		} else {
			// Need stuffing via adaptation field (AFC=11)
			pad := maxPayload - len(pes)
			pkt[3] = 0x30 | m.nextCC(pid)
			if pad == 1 {
				pkt[4] = 0x00 // 1-byte AF (length=0)
				copy(pkt[5:], pes)
			} else {
				pkt[4] = byte(pad - 1) // AF length
				pkt[5] = 0x00          // AF flags
				for i := 6; i < 4+pad; i++ {
					pkt[i] = 0xFF
				}
				copy(pkt[4+pad:], pes)
			}
			pes = nil
		}
		if err := m.writePacket(pkt); err != nil {
			return err
		}
	}
	return nil
}

// --- UDP Receiver / Sender -------------------------------------------------

// UDPReceiver listens on a UDP address for an MPEG-TS stream and publishes it
// to a path.Manager under pathName.
type UDPReceiver struct {
	mgr      *path.Manager
	pathName string
	conn     *net.UDPConn
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

// StartUDPReceiver binds addr (e.g. "127.0.0.1:0") and starts ingesting MPEG-TS.
func StartUDPReceiver(ctx context.Context, mgr *path.Manager, addr, pathName string) (*UDPReceiver, error) {
	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return nil, err
	}
	rctx, cancel := context.WithCancel(ctx)
	r := &UDPReceiver{
		mgr:      mgr,
		pathName: pathName,
		conn:     conn,
		cancel:   cancel,
	}
	r.wg.Add(1)
	go r.loop(rctx)
	return r, nil
}

// Addr returns the bound UDP address.
func (r *UDPReceiver) Addr() string { return r.conn.LocalAddr().String() }

// Close stops the receiver and closes the UDP socket.
func (r *UDPReceiver) Close() error {
	r.cancel()
	err := r.conn.Close()
	r.wg.Wait()
	return err
}

func (r *UDPReceiver) loop(ctx context.Context) {
	defer r.wg.Done()
	var (
		w   stream.StreamWriter
		src *adapters.Session
	)
	demux := NewDemuxer(
		func(tracks []*stream.Track) error {
			pub := &udpPubAdapter{tracks: tracks, remote: r.conn.LocalAddr().String()}
			s, err := r.mgr.Publish(ctx, pub, registry.SinkRequest{
				Path:   r.pathName,
				Remote: r.conn.LocalAddr().String(),
			})
			if err != nil {
				return err
			}
			w = pub.writer
			src, _ = s.(*adapters.Session)
			return nil
		},
		func(u *stream.Unit) error {
			if w == nil {
				u.Release()
				return nil
			}
			return w.WriteUnit(u)
		},
	)
	defer func() {
		_ = demux.Flush()
		if src != nil {
			src.End(nil)
		}
	}()

	buf := make([]byte, 64*1024)
	for {
		_ = r.conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, _, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return
		}
		if n > 0 {
			if err := demux.Feed(buf[:n]); err != nil {
				return
			}
		}
	}
}

type udpPubAdapter struct {
	tracks []*stream.Track
	remote string
	writer stream.StreamWriter
}

func (a *udpPubAdapter) ModuleInfo() registry.ModuleInfo { return (&Adapter{}).ModuleInfo() }
func (a *udpPubAdapter) Schemes() []string               { return (&Adapter{}).Schemes() }
func (a *udpPubAdapter) SupportsScheme(s string) bool    { return (&Adapter{}).SupportsScheme(s) }
func (a *udpPubAdapter) CanPublish() bool                { return true }
func (a *udpPubAdapter) CanPlay() bool                   { return false }
func (a *udpPubAdapter) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, errors.New("mpegts: publish-only helper")
}
func (a *udpPubAdapter) Publish(ctx context.Context, s registry.PublishSession) (registry.Source, error) {
	w, err := s.Begin(a.tracks)
	if err != nil {
		return nil, err
	}
	a.writer = w
	src := adapters.NewSession(a.remote, nil)
	go func() {
		select {
		case <-ctx.Done():
			src.End(ctx.Err())
		case <-src.Done():
		}
	}()
	return src, nil
}

// StreamToUDP subscribes to pathName on mgr and streams 1316-byte MPEG-TS UDP
// datagrams to dstAddr until ctx is cancelled or the stream ends.
func StreamToUDP(ctx context.Context, mgr *path.Manager, pathName, dstAddr string) error {
	conn, err := net.Dial("udp", dstAddr)
	if err != nil {
		return err
	}
	defer conn.Close()

	ad := &udpPlayAdapter{conn: conn, remote: dstAddr}
	_, err = mgr.Play(ctx, ad, registry.SrcRequest{
		Path:             pathName,
		Remote:           dstAddr,
		SubscribeTimeout: 5 * time.Second,
	})
	return err
}

type udpPlayAdapter struct {
	conn   net.Conn
	remote string
}

func (a *udpPlayAdapter) ModuleInfo() registry.ModuleInfo { return (&Adapter{}).ModuleInfo() }
func (a *udpPlayAdapter) Schemes() []string               { return (&Adapter{}).Schemes() }
func (a *udpPlayAdapter) SupportsScheme(s string) bool    { return (&Adapter{}).SupportsScheme(s) }
func (a *udpPlayAdapter) CanPublish() bool                { return false }
func (a *udpPlayAdapter) CanPlay() bool                   { return true }
func (a *udpPlayAdapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("mpegts: play-only helper")
}
func (a *udpPlayAdapter) Play(ctx context.Context, s registry.PlaySession) (registry.Sink, error) {
	sub, err := s.Subscribe(ctx)
	if err != nil {
		return nil, err
	}
	sink := adapters.NewSession(a.remote, nil)
	sink.SetSub(sub)
	defer sink.End(nil)

	mux := NewMuxer(func(chunk []byte) error {
		_, werr := a.conn.Write(chunk)
		return werr
	})
	for {
		u, err := sub.ReadUnit(ctx)
		if err != nil {
			_ = mux.Flush()
			sink.End(err)
			return sink, err
		}
		if err := mux.WriteUnit(u); err != nil {
			u.Release()
			sink.End(err)
			return sink, err
		}
		_ = mux.Flush()
		u.Release()
	}
}

// Ensure h264 package is referenced for Annex-B / SPS helpers if needed.
var _ = fmt.Sprintf
var _ = h264.CodecID
