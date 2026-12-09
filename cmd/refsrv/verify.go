// Temporary RTSP play verifier for YEJ-180. Receives the RTSP stream with a
// standards-conforming client, reassembles it with the codec modules' own
// unpackers, and writes the elementary streams to disk so a real ffmpeg
// decoder can judge them. Not part of the product.
//
// It exists because the ffmpeg in this environment cannot play back from a
// gortsplib server at all - checked against a reference server built from
// gortsplib's own stock handlers - so the RTSP gate needs a client that is not
// the ffmpeg RTSP demuxer.
package main

import (
	"fmt"
	"log"
	"os"
	"strings"
	"sync/atomic"
	"time"

	gortsplib "github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	gsp "github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"

	"github.com/yejinlei/quickmedia/container"
	_ "github.com/yejinlei/quickmedia/container/aac"
	_ "github.com/yejinlei/quickmedia/container/h264"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

type ms struct {
	codec    stream.CodecID
	unpacker registry.RTPUnpacker
	f        *os.File
	asc      []byte
	units    int32
	keys     int32
	pkts     int32
}

func main() {
	if len(os.Args) < 5 {
		fmt.Fprintf(os.Stderr, "usage: verify <url> <TCP|UDP> <out-prefix> <duration-sec>\n")
		os.Exit(2)
	}
	u, err := base.ParseURL(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	prefix := os.Args[3]
	dur, err := time.ParseDuration(os.Args[4] + "s")
	if err != nil {
		log.Fatal(err)
	}

	proto := gortsplib.ProtocolTCP
	if os.Args[2] == "UDP" {
		proto = gortsplib.ProtocolUDP
	}
	host := "127.0.0.1:554"
	if i := strings.Index(os.Args[1], "//"); i >= 0 {
		rest := os.Args[1][i+2:]
		if j := strings.IndexAny(rest, "/"); j >= 0 {
			host = rest[:j]
		}
	}
	tc := &gortsplib.Client{
		Scheme:    "rtsp",
		Host:      host,
		UserAgent: "quickmedia-verify",
		Protocol:  &proto,
	}
	if err := tc.Start(); err != nil {
		log.Fatalf("start: %v", err)
	}
	defer tc.Close()

	desc, _, err := tc.Describe(u)
	if err != nil {
		log.Fatalf("describe: %v", err)
	}
	if err := tc.SetupAll(u, desc.Medias); err != nil {
		log.Fatalf("setup: %v", err)
	}
	if _, err := tc.Play(nil); err != nil {
		log.Fatalf("play: %v", err)
	}
	log.Printf("PLAYING %s over %s", u, proto)

	var st []*ms
	for _, medi := range desc.Medias {
		for _, forma := range medi.Formats {
			codec, asc := codecAndASC(forma)
			if codec == "" {
				continue
			}
			pc, err := registry.SelectCodec(codec)
			if err != nil {
				log.Fatalf("no codec %v: %v", codec, err)
			}
			un, err := pc.NewRTPUnpacker()
			if err != nil {
				log.Fatalf("no unpacker %v: %v", codec, err)
			}
			m := &ms{codec: codec, unpacker: un, asc: asc}
			name := prefix + ".annexb"
			if codec == codecAAC {
				name = prefix + ".adts"
			}
			m.f, err = os.Create(name)
			if err != nil {
				log.Fatalf("create %s: %v", name, err)
			}
			if h, ok := forma.(*gsp.H264); ok {
				for _, n := range [][]byte{h.SPS, h.PPS} {
					m.f.Write([]byte{0, 0, 0, 1})
					m.f.Write(n)
				}
			}
			st = append(st, m)
			tc.OnPacketRTP(medi, forma, func(pkt *rtp.Packet) {
				atomic.AddInt32(&m.pkts, 1)
				ru, err := m.unpacker.Unpack(pkt.Payload, pkt.SequenceNumber, pkt.Timestamp, pkt.Marker)
				if err != nil || ru == nil {
					return
				}
				writeOne(m, ru)
			})
		}
	}

	time.Sleep(dur)

	for _, m := range st {
		log.Printf("RESULT %s rtp_packets=%d access_units=%d key=%d file=%s bytes=%d",
			m.codec, atomic.LoadInt32(&m.pkts), atomic.LoadInt32(&m.units),
			atomic.LoadInt32(&m.keys), m.f.Name(), fileSize(m.f))
	}
}

var (
	codecH264 = stream.CodecID("h264")
	codecAAC  = stream.CodecID("aac")
)

func writeOne(m *ms, u *stream.Unit) {
	if m.codec == codecH264 {
		for _, n := range container.ParseAU(u.Payload) {
			m.f.Write([]byte{0, 0, 0, 1})
			m.f.Write(n.Data)
		}
		atomic.AddInt32(&m.units, 1)
		if u.Key {
			atomic.AddInt32(&m.keys, 1)
		}
		return
	}
	if m.codec == codecAAC {
		m.f.Write(adts(u.Payload, m.asc))
		atomic.AddInt32(&m.units, 1)
	}
}

func codecAndASC(f gsp.Format) (stream.CodecID, []byte) {
	switch v := f.(type) {
	case *gsp.H264:
		return codecH264, nil
	case *gsp.MPEG4Audio:
		if v.Config == nil || v.Config.SampleRate == 0 {
			return codecAAC, []byte{0x12, 0x08}
		}
		idx, ok := srIndex[v.Config.SampleRate]
		if !ok {
			idx = 4
		}
		b0 := byte(v.Config.Type)<<3 | byte(idx>>1)
		b1 := byte(idx<<7) | (v.Config.ChannelConfig & 0x01)
		return codecAAC, []byte{b0, b1}
	}
	return "", nil
}

var srIndex = map[int]uint8{
	96000: 0, 88200: 1, 64000: 2, 48000: 3, 44100: 4, 32000: 5,
	24000: 6, 22050: 7, 16000: 8, 12000: 9, 11025: 10, 8000: 11, 7350: 12,
}

// adts wraps a raw AAC access unit in the 7-byte ADTS header for an
// unconstrained raw stream, using the AudioSpecificConfig from the SDP.
func adts(au, asc []byte) []byte {
	if len(asc) < 2 {
		return nil
	}
	frameLen := len(au) + 7
	var h [7]byte
	h[0], h[1] = 0xFF, 0xF1
	h[2], h[3] = asc[0], asc[1]
	h[4] = byte(frameLen>>11) & 0x0F
	h[5] = byte((frameLen&0x07)<<5) | 0x07
	h[6] = 0xC0
	return append(append(h[:], au...), 0, 0, 0, 0)
}

func fileSize(f *os.File) int64 {
	fi, err := f.Stat()
	if err != nil {
		return -1
	}
	return fi.Size()
}
