package rtsp

import (
	"encoding/binary"
	"fmt"
	"sync"
	"testing"
	"time"

	gortsplib "github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	gsp "github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// openPlayer connects one RTSP player to the path under test and returns its
// frame channel and a closer for both.
func openPlayer(t *testing.T, addr string) (*gortsplib.Client, chan frame, func()) {
	t.Helper()
	tcp := gortsplib.ProtocolTCP
	tc := &gortsplib.Client{
		Scheme: "rtsp", Host: addr, Protocol: &tcp, UserAgent: "quickmedia-test",
	}
	if err := tc.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	desc, _, err := tc.Describe(rtspURL(addr, pathName))
	if err != nil {
		t.Fatalf("describe: %v", err)
	}
	if err := tc.SetupAll(rtspURL(addr, pathName), desc.Medias); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := tc.Play(nil); err != nil {
		t.Fatalf("play: %v", err)
	}
	frames, stop := captureRTP(t, tc, desc.Medias)
	return tc, frames, func() {
		stop()
		tc.Close()
	}
}

// TestRTSPPlayManyFrames pushes a long run and counts every arrival.
//
// The existing play test asserts at least three frames, which cannot see a
// stream that starts well and then freezes. Live playback depends on the
// arrival rate holding: a stream that delivers a burst and stops is what a
// player renders as a picture that freezes.
func TestRTSPPlayManyFrames(t *testing.T) {
	m := path.NewManager(path.DefaultConfig())
	m.Open()
	defer m.Close()

	addr := startRTSP(t, m)
	w := startPublisher(t, m, pathName)
	_, frames, closeP := openPlayer(t, addr)

	const n = 200
	go pushFrames(w, 0, n)

	var got, keys int
	last := time.Now()
	quiet := time.Duration(0)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && got < 2*n {
		select {
		case f := <-frames:
			got++
			if f.key {
				keys++
			}
			quiet = 0
			last = time.Now()
		case <-time.After(500 * time.Millisecond):
			if time.Since(last) > 1500*time.Millisecond {
				quiet = time.Since(last)
			}
		}
	}
	closeP()

	t.Logf("arrived %d of %d units, %d key, quiet %s", got, 2*n, keys, quiet)
	if quiet > 2*time.Second {
		t.Fatalf("the play stream went silent for %s after %d arrivals", quiet, got)
	}
}

// TestRTSPPlaySurvivesALeavingPlayer checks that a player does not freeze when
// an earlier player disconnects.
//
// The stream is shared by every player on a path rather than one per player,
// and the push loop is keyed by path. If the shared stream or the loop dies
// when the first of several players leaves, every later player is handed a
// stream nobody writes to: the burst already buffered in the ring arrives, and
// then nothing. That is what a player renders as a freeze, and it is invisible
// from a single connected client.
func TestRTSPPlaySurvivesALeavingPlayer(t *testing.T) {
	m := path.NewManager(path.DefaultConfig())
	m.Open()
	defer m.Close()

	addr := startRTSP(t, m)
	w := startPublisher(t, m, pathName)

	_, _, closeFirst := openPlayer(t, addr)
	closeFirst()

	_, chB, closeSecond := openPlayer(t, addr)
	defer closeSecond()

	go pushFrames(w, 0, 120)

	// The burst already buffered in the ring arrives regardless; the assertion
	// is that frames produced after the first player left keep coming.
	var got int
	last := time.Now()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-chB:
			got++
			last = time.Now()
		case <-time.After(500 * time.Millisecond):
			if got > 0 && time.Since(last) > 2*time.Second {
				t.Fatalf("the player froze after %d arrivals: %s since the last frame",
					got, time.Since(last))
			}
			if got >= 40 {
				return
			}
		}
	}
	t.Fatalf("the player received only %d units, want at least 40", got)
}

// bigAU builds one access unit whose single NAL is large enough that the H.264
// packer must fragment it into several RTP packets. The NAL header marks an IDR
// slice, so the access unit reads as a keyframe.
func bigAU(size int) []byte {
	out := make([]byte, 4)
	binary.BigEndian.PutUint32(out, uint32(size))
	out = append(out, make([]byte, size)...)
	out[4] = 0x65
	return out
}

// pushBigFrames writes n fragmented access units interleaved with the audio the
// description advertises.
func pushBigFrames(w stream.StreamWriter, from, n int) {
	au := bigAU(4000)
	anchor := time.Unix(0, 0).UTC()
	for i := range n {
		pts := anchor.Add(time.Duration(from+i) * frameInterval)
		if err := w.WriteUnit(stream.NewUnit(&stream.Unit{
			TrackID: 1, Codec: codecH264, Kind: stream.KindVideo,
			Payload: au, PTS: pts, DTS: pts, Key: true,
		})); err != nil {
			panic(fmt.Sprintf("pushBigFrames video: %v", err))
		}
		if err := w.WriteUnit(stream.NewUnit(&stream.Unit{
			TrackID: 2, Codec: codecAAC, Kind: stream.KindAudio,
			Payload: aau, PTS: pts, DTS: pts,
		})); err != nil {
			panic(fmt.Sprintf("pushBigFrames audio: %v", err))
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// TestRTSPPlaySequenceNumbersAreContiguous is the regression behind "the first
// frame renders, then the picture freezes".
//
// The packer reports the first sequence number it did not use, so stamping the
// packets at that value put every fragmented access unit past its own slot: a
// five-packet IDR took 5..9 and the access unit after it retook 6. A receiver
// that has already seen a sequence number treats the repeat as a duplicate and
// drops it, so after the first fragmented frame everything is discarded.
//
// The fixtures used elsewhere are single-packet access units, for which the
// mis-stamp happens to stay monotone, so this test needs the fragmentation.
func TestRTSPPlaySequenceNumbersAreContiguous(t *testing.T) {
	m := path.NewManager(path.DefaultConfig())
	m.Open()
	defer m.Close()

	addr := startRTSP(t, m)
	w := startPublisher(t, m, pathName)

	tcp := gortsplib.ProtocolTCP
	tc := &gortsplib.Client{
		Scheme: "rtsp", Host: addr, Protocol: &tcp, UserAgent: "quickmedia-test",
	}
	if err := tc.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer tc.Close()
	desc, _, err := tc.Describe(rtspURL(addr, pathName))
	if err != nil {
		t.Fatalf("describe: %v", err)
	}
	if err := tc.SetupAll(rtspURL(addr, pathName), desc.Medias); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := tc.Play(nil); err != nil {
		t.Fatalf("play: %v", err)
	}

	seen := make([][]uint16, len(desc.Medias))
	var mu sync.Mutex
	tc.OnPacketRTPAny(func(medi *description.Media, _ gsp.Format, pkt *rtp.Packet) {
		idx := mediaIndex(desc.Medias, medi)
		if idx < 0 {
			return
		}
		mu.Lock()
		seen[idx] = append(seen[idx], pkt.SequenceNumber)
		mu.Unlock()
	})

	const units = 40
	go pushBigFrames(w, 0, units)

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(seen[0])
		mu.Unlock()
		if n >= units*3 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	mu.Lock()
	got := append([]uint16(nil), seen[0]...)
	mu.Unlock()

	t.Logf("video packets arrived: %d", len(got))
	if len(got) < units*3 {
		t.Fatalf("received %d video packets, want at least %d", len(got), units*3)
	}
	for i := 1; i < len(got); i++ {
		if got[i] != got[i-1]+1 {
			t.Fatalf("sequence numbers are not contiguous: %d -> %d at packet %d",
				got[i-1], got[i], i)
		}
	}
}
