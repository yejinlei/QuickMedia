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
	"github.com/yejinlei/quickmedia/container/h264"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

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
	hasVideo := false
	for _, pb := range d.pids {
		if pb.codec == codecH264 {
			hasVideo = true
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
	if len(tracks) == 0 || (hasVideo && len(d.sps) == 0) {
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
type Muxer struct {
	emitChunk  func([]byte) error
	buf        []byte
	cc         map[uint16]byte
	sentTables bool
}

// NewMuxer creates a standard broadcast MPEG-TS muxer.
func NewMuxer(emitChunk func([]byte) error) *Muxer {
	return &Muxer{
		emitChunk: emitChunk,
		buf:       make([]byte, 0, UDPChunkSize),
		cc:        make(map[uint16]byte),
	}
}

// WriteUnit multiplexes one kernel Unit into standard MPEG-TS packets.
func (m *Muxer) WriteUnit(u *stream.Unit) error {
	if !m.sentTables || (u.Codec == codecH264 && u.Key) {
		if err := m.writePacket(m.buildPAT()); err != nil {
			return err
		}
		if err := m.writePacket(m.buildPMT()); err != nil {
			return err
		}
		m.sentTables = true
	}

	var (
		pid      uint16
		streamID byte
		esData   []byte
	)
	switch u.Codec {
	case codecH264, codecH265:
		pid = videoPID
		streamID = 0xE0
		// Kernel stores H.264/H.265 in AVCC; MPEG-TS requires Annex-B.
		if ab := container.AnnexB(u.Payload); len(ab) > 0 {
			esData = ab
		} else {
			esData = u.Payload
		}
	case codecAAC:
		pid = audioPID
		streamID = 0xC0
		esData = u.Payload
	default:
		return nil
	}

	pes := buildPES(streamID, u.PTS, u.DTS, esData)
	return m.packetize(pid, pes)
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
	sec := []byte{
		0x00,       // table_id = PAT
		0xB0, 0x0D, // section_syntax_indicator + length (13)
		0x00, 0x01, // transport_stream_id
		0xC1,       // version 0, current_next=1
		0x00, 0x00, // section_number, last_section_number
		0x00, 0x01, // program_number = 1
		byte(0xE0 | (pmtPID >> 8)), byte(pmtPID & 0xFF),
	}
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

func (m *Muxer) buildPMT() []byte {
	sec := []byte{
		0x02,       // table_id = PMT
		0xB0, 0x17, // section_length = 23 (9 header + 5 video + 5 audio + 4 crc)
		0x00, 0x01, // program_number = 1
		0xC1,       // version 0, current_next=1
		0x00, 0x00, // section_number, last_section_number
		byte(0xE0 | (videoPID >> 8)), byte(videoPID & 0xFF), // PCR_PID
		0xF0, 0x00, // program_info_length = 0
		// Video H.264
		container.TSStreamTypeH264,
		byte(0xE0 | (videoPID >> 8)), byte(videoPID & 0xFF),
		0xF0, 0x00,
		// Audio AAC
		container.TSStreamTypeAAC,
		byte(0xE0 | (audioPID >> 8)), byte(audioPID & 0xFF),
		0xF0, 0x00,
	}
	crc := mpegCRC32(sec)
	sec = append(sec, byte(crc>>24), byte(crc>>16), byte(crc>>8), byte(crc))

	pkt := make([]byte, TSPacketSize)
	for i := range pkt {
		pkt[i] = 0xFF
	}
	pkt[0] = 0x47
	pkt[1] = 0x40 | byte((pmtPID>>8)&0x1F)
	pkt[2] = byte(pmtPID & 0xFF)
	pkt[3] = 0x10 | m.nextCC(pmtPID)
	pkt[4] = 0x00
	copy(pkt[5:], sec)
	return pkt
}

func buildPES(streamID byte, pts, dts time.Time, es []byte) []byte {
	hasPTS := !pts.IsZero()
	hasDTS := hasPTS && !dts.IsZero() && !dts.Equal(pts)
	var opt []byte
	flags := byte(0x00)
	if hasPTS && hasDTS {
		flags = 0xC0
		opt = append(opt, encodeTS90(uint64(container.ToTransport(pts)), 0x30)...)
		opt = append(opt, encodeTS90(uint64(container.ToTransport(dts)), 0x10)...)
	} else if hasPTS {
		flags = 0x80
		opt = append(opt, encodeTS90(uint64(container.ToTransport(pts)), 0x20)...)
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

func (a *udpPubAdapter) ModuleInfo() registry.ModuleInfo     { return (&Adapter{}).ModuleInfo() }
func (a *udpPubAdapter) Schemes() []string                   { return (&Adapter{}).Schemes() }
func (a *udpPubAdapter) SupportsScheme(s string) bool        { return (&Adapter{}).SupportsScheme(s) }
func (a *udpPubAdapter) CanPublish() bool                    { return true }
func (a *udpPubAdapter) CanPlay() bool                       { return false }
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
