// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package gb28181

import (
	"encoding/binary"
	"errors"
)

// rtpPayload extracts the RTP payload from a raw datagram, skipping the RTP
// header, CSRC list, extension and padding.
func rtpPayload(pkt []byte) ([]byte, error) {
	if len(pkt) < 12 {
		return nil, errors.New("gb28181: short RTP packet")
	}
	if pkt[0]>>6 != 2 {
		return nil, errors.New("gb28181: not an RTP packet")
	}
	hlen := 12 + int(pkt[0]&0x0F)*4 // CSRC count
	if len(pkt) < hlen {
		return nil, errors.New("gb28181: short RTP header")
	}
	if pkt[0]&0x10 != 0 { // extension present
		if len(pkt) < hlen+4 {
			return nil, errors.New("gb28181: short RTP extension")
		}
		elen := int(binary.BigEndian.Uint16(pkt[hlen+2:])) * 4
		hlen += 4 + elen
		if len(pkt) < hlen {
			return nil, errors.New("gb28181: short RTP extension payload")
		}
	}
	if pkt[0]&0x20 != 0 { // padding present
		if len(pkt) < hlen+1 {
			return nil, errors.New("gb28181: short RTP padding")
		}
		pad := int(pkt[len(pkt)-1])
		if pad >= len(pkt)-hlen {
			return nil, errors.New("gb28181: bad RTP padding")
		}
		return pkt[hlen : len(pkt)-pad], nil
	}
	return pkt[hlen:], nil
}
