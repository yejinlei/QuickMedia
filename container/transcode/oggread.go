// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package transcode

import (
	"errors"
	"io"
)

// Ogg page framing constants, from the Ogg specification (RFC 3533).
const (
	oggMagic       = "OggS"
	oggHeaderBytes = 27
	oggSegMax      = 255
)

// OggStreamDemuxer pulls individual packets out of a byte stream of Ogg pages.
//
// It exists because ffmpeg's only framing for an Opus output is Ogg, and the
// WebRTC path needs one packet per RTP payload — the container bytes have to go
// somewhere before a frame is usable.
//
// A packet may be split across as many segments as it likes, one byte per 255
// body bytes, and a segment value of 255 says "this packet continues in the
// next segment". The one state this demuxer therefore must carry across pages
// is an incomplete packet, which is why pending is a field rather than a local.
type OggStreamDemuxer struct {
	pending []byte
}

// ReadPage consumes exactly one page from r and returns the packets that page
// completes. A caller feeding a live pipe blocks here until ffmpeg has filled a
// page, which is the desired backpressure: nothing earlier is returned to the
// network than ffmpeg has already decided to emit.
//
// r is read to exhaustion of one page only, so the caller decides how many
// pages per call and keeps the rest of the stream intact.
func (d *OggStreamDemuxer) ReadPage(r io.Reader) ([][]byte, error) {
	var hdr [oggHeaderBytes]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	if string(hdr[0:4]) != oggMagic {
		return nil, errors.New("transcode: stream is not Ogg")
	}
	nsegs := int(hdr[26])
	lacing := make([]byte, nsegs)
	if _, err := io.ReadFull(r, lacing); err != nil {
		return nil, err
	}
	bodyLen := 0
	for _, v := range lacing {
		bodyLen += int(v)
	}
	body := make([]byte, bodyLen)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}

	var packets [][]byte
	at := 0
	for _, v := range lacing {
		n := int(v)
		d.pending = append(d.pending, body[at:at+n]...)
		at += n
		// A lacing value below the segment maximum is the terminating one: it
		// names how many of the segment's bytes are real, and that is the only
		// packet boundary Ogg has. The 255 case is deliberately not a boundary.
		if n < oggSegMax {
			packets = append(packets, d.pending)
			d.pending = nil
		}
	}
	return packets, nil
}
