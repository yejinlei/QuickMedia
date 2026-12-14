// Copyright 2026 QuickMedia. See LICENSE file at the repository root.

// Package wasmexport contains pure-Go media reassembly helpers that the wasm
// boundary reuses. Keeping them free of syscall/js lets them be unit-tested on
// any platform.
package wasmexport

import "github.com/yejinlei/quickmedia/container"

// PES is one reassembled elementary stream payload.
type PES struct {
	// PID is the packet identifier this PES was reassembled from.
	PID uint16
	// Data is the elementary stream payload, stripped of the PES header. It is
	// nil when the accumulated packet group did not begin with a PES start code.
	Data []byte
	// StreamID is the PES stream_id byte (0xE0 video, 0xC0 audio), used to
	// route a payload to a video or audio decoder in the browser.
	StreamID byte
	// PTS and DTS are the presentation/decode times in 90 kHz ticks. Both are 0
	// when the header does not declare them, which is common for audio.
	PTS uint64
	DTS uint64
	// HasPTS and HasDTS report which timestamps the header declared.
	HasPTS bool
	HasDTS bool

	// raw accumulates the transport packet payloads, PES header included, and
	// is only set while a PES packet is being assembled. It is never returned.
	raw []byte
}

// ReassembleTS groups the payloads of the transport packets that make up each
// PES packet. A PES starts on the packet whose PUSI flag is set and ends just
// before the next packet of the same PID carrying PUSI, or at the end of the
// packet list.
//
// MPEG-TS video PES almost always span many 188-byte packets, so reading only
// the PUSI packet loses most of a frame. This is the single most important
// correctness property of any TS demux path.
//
// PAT (PID 0x0000) and the null packet (PID 0x1fff) are not elementary streams
// and are skipped. PMT packets (whatever PID the PAT declares) are reassembled
// like any other PES; callers that want only elementary streams can filter by
// the PIDs returned in Data. Filtering PIDs by guessing is fragile, so this
// helper deliberately does not hard-code a PMT PID.
func ReassembleTS(data []byte) []PES {
	return reassembleTS(data).pes
}

// reassembleTS is the implementation shared by the wasm export and the
// diagnostic probe.
func reassembleTS(data []byte) reassemblyResult {
	var out []PES
	var cur *PES
	pkts := container.ParseTS(data)
	for _, pkt := range pkts {
		h := container.ParseTSHeader(pkt)
		if h.PID == 0 || h.PID == 0x1fff {
			continue
		}
		payload := container.TSPayload(pkt)
		if payload == nil {
			continue
		}
		if h.PUSI {
			finishPES(&cur, &out)
			cur = &PES{PID: h.PID, raw: append([]byte(nil), payload...)}
			continue
		}
		if cur != nil && cur.PID == h.PID {
			cur.raw = append(cur.raw, payload...)
		}
	}
	finishPES(&cur, &out)
	return reassemblyResult{pes: out, packets: len(pkts)}
}

// reassemblyResult carries both the reassembled PES and the number of transport
// packets that were scanned.
type reassemblyResult struct {
	pes     []PES
	packets int
}

// ReassembleTSWithCount reassembles PES and also reports the number of
// transport packets scanned. It is the full diagnostic entry point.
func ReassembleTSWithCount(data []byte) ([]PES, int) {
	r := reassembleTS(data)
	return r.pes, r.packets
}

// finishPES strips the PES header from the accumulated buffer and appends the
// payload to out. It clears cur.
func finishPES(cur **PES, out *[]PES) {
	p := *cur
	*cur = nil
	if p == nil || len(p.raw) == 0 {
		return
	}
	if info, ok := container.ParsePESInfo(p.raw); ok {
		if info.PayloadStart <= len(p.raw) {
			*out = append(*out, PES{
				PID:      p.PID,
				Data:     p.raw[info.PayloadStart:],
				StreamID: info.StreamID,
				PTS:      info.PTS,
				DTS:      info.DTS,
				HasPTS:   info.HasPTS,
				HasDTS:   info.HasDTS,
			})
		}
	}
}
