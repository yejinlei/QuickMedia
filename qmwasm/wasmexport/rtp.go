package wasmexport

import (
	"encoding/binary"
)

// RTPResult is the output of depacketizing one or more RTP packets (H.264 RFC 6184 / H.265 RFC 7798).
type RTPResult struct {
	Codec     string
	Timestamp uint32
	Seq       uint16
	Marker    bool
	Payload   []byte // Annex-B (0x00000001 prefixed) NAL units
}

// DepacketizeRTP parses a raw RTP packet (RFC 3550 + RFC 6184 H.264 / RFC 7798 H.265)
// and returns Annex-B NAL unit bytes suitable for qmWasm.probeCodec / WebCodecs.
func DepacketizeRTP(codec string, rtp []byte) RTPResult {
	if len(rtp) < 12 {
		return RTPResult{Codec: codec}
	}
	cc := int(rtp[0] & 0x0f)
	ext := (rtp[0] & 0x10) != 0
	marker := (rtp[1] & 0x80) != 0
	seq := binary.BigEndian.Uint16(rtp[2:4])
	ts := binary.BigEndian.Uint32(rtp[4:8])

	off := 12 + cc*4
	if ext {
		if off+4 > len(rtp) {
			return RTPResult{Codec: codec, Timestamp: ts, Seq: seq, Marker: marker}
		}
		extLen := int(binary.BigEndian.Uint16(rtp[off+2:off+4])) * 4
		off += 4 + extLen
	}
	if off >= len(rtp) {
		return RTPResult{Codec: codec, Timestamp: ts, Seq: seq, Marker: marker}
	}
	pl := rtp[off:]
	var out []byte
	sc := []byte{0, 0, 0, 1}

	if codec == "h265" || codec == "hevc" {
		if len(pl) < 2 {
			return RTPResult{Codec: "h265", Timestamp: ts, Seq: seq, Marker: marker}
		}
		nalType := (pl[0] >> 1) & 0x3f
		switch nalType {
		case 48: // AP (Aggregation Packet)
			p := 2
			for p+2 <= len(pl) {
				sz := int(binary.BigEndian.Uint16(pl[p : p+2]))
				p += 2
				if p+sz > len(pl) {
					break
				}
				out = append(out, sc...)
				out = append(out, pl[p:p+sz]...)
				p += sz
			}
		case 49: // FU (Fragmentation Unit)
			if len(pl) >= 3 {
				fuHdr := pl[2]
				start := (fuHdr & 0x80) != 0
				fuType := fuHdr & 0x3f
				if start {
					h0 := (pl[0] & 0x81) | (fuType << 1)
					out = append(out, sc...)
					out = append(out, h0, pl[1])
				}
				out = append(out, pl[3:]...)
			}
		default: // Single NAL
			out = append(out, sc...)
			out = append(out, pl...)
		}
		return RTPResult{Codec: "h265", Timestamp: ts, Seq: seq, Marker: marker, Payload: out}
	}

	// Default: H.264 (RFC 6184)
	nalType := pl[0] & 0x1f
	switch nalType {
	case 24: // STAP-A
		p := 1
		for p+2 <= len(pl) {
			sz := int(binary.BigEndian.Uint16(pl[p : p+2]))
			p += 2
			if p+sz > len(pl) {
				break
			}
			out = append(out, sc...)
			out = append(out, pl[p:p+sz]...)
			p += sz
		}
	case 28: // FU-A
		if len(pl) >= 2 {
			fuInd := pl[0]
			fuHdr := pl[1]
			start := (fuHdr & 0x80) != 0
			if start {
				nalHdr := (fuInd & 0xe0) | (fuHdr & 0x1f)
				out = append(out, sc...)
				out = append(out, nalHdr)
			}
			out = append(out, pl[2:]...)
		}
	default: // Single NAL
		out = append(out, sc...)
		out = append(out, pl...)
	}
	return RTPResult{Codec: "h264", Timestamp: ts, Seq: seq, Marker: marker, Payload: out}
}
