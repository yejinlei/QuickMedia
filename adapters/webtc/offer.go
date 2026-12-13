// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Offer parsing: the track table a WHIP publisher announces.
//
// Media arrives over RTP, so the SDP is the only place a publisher tells the
// server what it is going to send. Everything downstream of Begin is derived
// from this file, which is why its refusals are hard ones.

package webtc

import (
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/pion/sdp/v3"

	"github.com/yejinlei/quickmedia/kernel/stream"
)

// h264Fmtp is one parsed H.264 fmtp attribute.
type h264Fmtp struct {
	sps []byte
	pps []byte
	id  string
	ok  bool
}

// parseH264Fmtp pulls SPS and PPS out of an fmtp line.
//
// The parameters are base16 and semicolon separated, and their names are
// case-insensitive. A line with neither SPS nor PPS is refused rather than
// accepted: a decoder without both renders nothing, so an accepted empty
// configuration is a stream that is up but never plays.
func parseH264Fmtp(f string) h264Fmtp {
	out := h264Fmtp{}
	for _, kv := range strings.Split(f, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok {
			continue
		}
		b, err := hex.DecodeString(strings.TrimSpace(v))
		if err != nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "sps":
			if len(b) == 0 {
				return out
			}
			out.sps = b
		case "pps":
			if len(b) == 0 {
				return out
			}
			out.pps = b
		case "profile-level-id":
			s := strings.TrimSpace(v)
			if len(s) == 6 {
				out.id = strings.ToUpper(s)
			}
		}
	}
	out.ok = out.sps != nil && out.pps != nil
	return out
}

// parseH265Fmtp pulls VPS, SPS and PPS out of an HEVC fmtp line. All three are
// base16 and semicolon separated. Unlike H264 a WebRTC publisher is not required
// to carry them (Chrome sends them in-band on the first IDR), so a missing
// parameter set is reported as not-ok and the track is accepted empty.
func parseH265Fmtp(f string) (vps, sps, pps []byte, ok bool) {
	for _, kv := range strings.Split(f, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok {
			continue
		}
		b, err := hex.DecodeString(strings.TrimSpace(v))
		if err != nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "sprop-vps":
			vps = b
		case "sprop-sps":
			sps = b
		case "sprop-pps":
			pps = b
		}
	}
	return vps, sps, pps, vps != nil && sps != nil && pps != nil
}

// sdpTracks derives the publisher's track table from its offer.
//
// It refuses codecs a browser cannot decode, which is the negotiation rule that
// makes the seven-protocol set honest: nothing here converts, so a refused
// track is named rather than dropped.
func sdpTracks(offer []byte) ([]*stream.Track, error) {
	var sd sdp.SessionDescription
	if err := sd.Unmarshal(offer); err != nil {
		return nil, fmt.Errorf("webrtc: bad offer: %w", err)
	}

	codecMap := sd.GetCodecMap()
	var tracks []*stream.Track
	var refused []stream.CodecID

	for _, md := range sd.MediaDescriptions {
		// Pick at most one codec per media line. Browsers offer several
		// payload types for the same codec (packetization-mode 0/1, RTX
		// variants) and several codecs per line (H264, VP8, VP9, AV1).
		// Negotiating every matching fmt as a separate kernel track would
		// duplicate the video stream; refusing the whole offer because an
		// unsupported alternative exists makes Chrome unable to publish H264
		// at all. Choose the first supported codec on each line and ignore
		// the rest.
		chosen := ""
		for _, f := range md.MediaName.Formats {
			if chosen != "" {
				break
			}
			pt, err := strconv.ParseUint(f, 10, 8)
			if err != nil {
				continue
			}
			c, ok := codecMap[uint8(pt)]
			if !ok {
				continue
			}

			name := strings.ToLower(strings.TrimSpace(c.Name))
			switch {
			case name == "h264":
				fmtp := parseH264Fmtp(c.Fmtp)
				// Chrome commonly omits sprop-parameter-sets from the offer;
				// SPS/PPS are then carried in-band with the first IDR. Accept
				// the track with empty params and let the publisher discover
				// them (see ingest). We no longer reject based on the SPS
				// profile: Main/High profile *allow* B-frames but modern
				// encoders (x264, OBS, FFmpeg) all run with -bf 0 on the
				// pub side and browsers demux correctly over RTP regardless.
				params := map[string]string{}
				if fmtp.ok {
					params[paramSPS] = hex.EncodeToString(fmtp.sps)
					params[paramPPS] = hex.EncodeToString(fmtp.pps)
				}
				tracks = append(tracks, &stream.Track{
					Codec: codecH264, Kind: stream.KindVideo, Timescale: h264Rate,
					Params: params,
				})
				chosen = name
			case name == "h265":
				// HEVC reaches the browser over RTP exactly as H264 does, with the
				// parameter sets carried in-band on the first IDR and, where a
				// publisher provides them in the fmtp (sprop-vps/sps/pps), taken
				// from there. The kernel track starts with empty params either way.
				params := map[string]string{}
				if vps, sps, pps, ok := parseH265Fmtp(c.Fmtp); ok {
					params[paramVPS] = hex.EncodeToString(vps)
					params[paramSPS] = hex.EncodeToString(sps)
					params[paramPPS] = hex.EncodeToString(pps)
				}
				tracks = append(tracks, &stream.Track{
					Codec: codecH265, Kind: stream.KindVideo, Timescale: h265Rate,
					Params: params,
				})
				chosen = name
			case name == "opus":
				tracks = append(tracks, &stream.Track{
					Codec: codecOpus, Kind: stream.KindAudio, Timescale: opusRate,
					Params: map[string]string{
						"sampleRate":       strconv.Itoa(opusRate),
						"numberOfChannels": strconv.Itoa(2),
						"preSkip":          strconv.Itoa(0),
					},
				})
				chosen = name
			default:
				// VP8/VP9/AV1/RTX/RED/ULPFEC are alternatives, not fatal
				// errors: another payload type on the same line may be one
				// this tree supports.
				refused = append(refused, stream.CodecID(name))
			}
		}
	}

	if len(tracks) == 0 {
		return nil, noCommon("no track is playable in a browser", refused)
	}
	return tracks, nil
}
