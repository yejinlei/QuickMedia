// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package webtc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/pull"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

func init() {
	pull.Register(puller{})
}

// puller implements pull.Puller for WebRTC. WebRTC has no dial: the only way to
// receive a stream is to run the offer/answer exchange against an upstream WHIP
// or WHEP endpoint. QuickMedia's own server is a WHEP server, so the puller acts
// as a WHEP *client*: it builds an offer, POSTs it to the upstream endpoint,
// applies the answer, and republishes every incoming track into the kernel path
// manager.
type puller struct{}

func (puller) Scheme() string { return "webrtc" }

// Pull performs the WHEP client exchange against source and blocks until the
// stream ends or ctx is canceled.
//
// The source is an HTTP URL naming the upstream WHEP endpoint. The remote path
// is carried as the ?path= query parameter, the same way a browser names it. An
// optional credential is taken from the URL's userinfo, so a spec like
// "webrtc://user:pass@host/whep?path=live/foo" carries both in one string.
func (puller) Pull(ctx context.Context, mgr *path.Manager, source, localPath string, onRunning func()) error {
	ep, pathName, auth, err := parseWHEPURL(source)
	if err != nil {
		return err
	}

	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return fmt.Errorf("webrtc: peer: %w", err)
	}
	defer func() { _ = pc.Close() }()

	// Track the incoming lines before the exchange, so the kernel gets a track
	// table from the negotiated m-lines as soon as the answer lands.
	var (
		mu     sync.Mutex
		trks   []*stream.Track
		pub    *pull.Publisher
		writer stream.StreamWriter
	)

	// declareTrack records one negotiated media line the first time its codec
	// is seen. It is called from OnTrack (which runs on the answer) and is
	// guaranteed to be ordered before the first unit of that line.
	declareTrack := func(codec stream.CodecID) (*stream.Track, bool) {
		mu.Lock()
		defer mu.Unlock()
		for _, t := range trks {
			if t.Codec == codec {
				return t, false
			}
		}
		t := &stream.Track{
			Codec: codec, Kind: kindOf(codec),
			Timescale: timescaleOf(codec),
		}
		trks = append(trks, t)
		return t, true
	}

	// publishOnce opens the kernel path the first time a track is negotiated.
	// The OnTrack callback and the post-answer publish both funnel here.
	publishOnce := func() error {
		mu.Lock()
		defer mu.Unlock()
		if pub != nil || len(trks) == 0 {
			return nil
		}
		p, err := pull.NewPublisher(ctx, mgr, localPath, source, trks)
		if err != nil {
			return err
		}
		pub = p
		writer = p.Writer()
		return nil
	}

	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		codec := trackCodec(tr)
		if codec == "" {
			return
		}
		kt, _ := declareTrack(codec)
		if err := publishOnce(); err != nil {
			return
		}
		pcp, err := registry.SelectCodec(codec)
		if err != nil {
			return
		}
		up, err := pcp.NewRTPUnpacker()
		if err != nil {
			return
		}
		ingestPull(&writer, tr, kt, up)
	})

	gathered := webrtc.GatheringCompletePromise(pc)
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return fmt.Errorf("webrtc: offer: %w", err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		return fmt.Errorf("webrtc: local description: %w", err)
	}
	select {
	case <-gathered:
	case <-time.After(gatherTimeout):
		return errors.New("webrtc: ICE gathering timed out")
	case <-ctx.Done():
		return ctx.Err()
	}

	ans, err := whepRoundTrip(ctx, ep, pathName, auth, pc.LocalDescription().SDP)
	if err != nil {
		return err
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: ans}); err != nil {
		return fmt.Errorf("webrtc: answer: %w", err)
	}

	// The answer names the negotiated media lines, which is authoritative. If no
	// OnTrack fired yet (it fires asynchronously), derive the table from the
	// answer SDP so a codec that negotiated but has not sent a packet is still
	// published. This mirrors what the server does with a WHIP offer.
	mu.Lock()
	if len(trks) == 0 {
		fromSDP, err := sdpTracks([]byte(ans))
		if err != nil {
			mu.Unlock()
			return err
		}
		trks = fromSDP
		mu.Unlock()
		if err := publishOnce(); err != nil {
			return err
		}
		mu.Lock()
	}
	if pub == nil {
		mu.Unlock()
		return errors.New("webrtc: no track negotiated")
	}
	mu.Unlock()
	defer pub.Close()

	if onRunning != nil {
		onRunning()
	}

	<-ctx.Done()
	return ctx.Err()
}

// ingestPull reads one remote track and writes the reconstructed units into the
// kernel writer. It mirrors publisherSession.ingest, minus the in-band
// parameter-set discovery: the SDP-derived track already carries them.
func ingestPull(w *stream.StreamWriter, tr *webrtc.TrackRemote, kt *stream.Track, up registry.RTPUnpacker) {
	go func() {
		for {
			pkt, _, err := tr.ReadRTP()
			if err != nil {
				if errors.Is(err, io.EOF) {
					return
				}
				return
			}
			u, err := up.Unpack(pkt.Payload, pkt.SequenceNumber, pkt.Timestamp, pkt.Marker)
			if err != nil || u == nil {
				continue
			}
			u.TrackID = kt.ID
			u.Codec = kt.Codec
			u.Kind = kt.Kind
			if ww := *w; ww != nil {
				if err := ww.WriteUnit(u); err != nil {
					return
				}
			}
		}
	}()
}

// parseWHEPURL splits a WebRTC pull source into the WHEP endpoint, the path it
// names, and an optional credential from the userinfo.
func parseWHEPURL(source string) (endpoint, pathName, auth string, err error) {
	u, err := url.Parse(source)
	if err != nil {
		return "", "", "", fmt.Errorf("webrtc: parse source: %w", err)
	}
	// The endpoint is the authority without userinfo: the credential is carried
	// separately as a bearer token so the HTTP client does not re-derive basic
	// auth from a URL that would then carry it twice.
	endpoint = u.Scheme + "://" + u.Host
	if u.User != nil {
		auth = u.User.Username()
		if p, ok := u.User.Password(); ok && auth != "" {
			auth = auth + ":" + p
		}
	}
	if u.Path == "" || u.Path == "/" {
		endpoint += "/whep"
	} else {
		endpoint += u.Path
	}
	pathName = u.Query().Get("path")
	if pathName == "" {
		return "", "", "", errors.New("webrtc: source missing ?path=")
	}
	return endpoint, pathName, auth, nil
}

// whepRoundTrip POSTs an offer to the WHEP endpoint and returns the answer.
func whepRoundTrip(ctx context.Context, endpoint, pathName, auth, offer string) (string, error) {
	q := url.Values{}
	q.Set("path", pathName)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"?"+q.Encode(), strings.NewReader(offer))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/sdp")
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("webrtc: whep %s: %w", endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("webrtc: whep %s: %d %s", endpoint, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// kindOf maps a codec id to its track kind.
func kindOf(c stream.CodecID) stream.CodecKind {
	switch c {
	case codecH264, codecH265:
		return stream.KindVideo
	default:
		return stream.KindAudio
	}
}

// timescaleOf returns the media clock for a codec id.
func timescaleOf(c stream.CodecID) uint64 {
	switch c {
	case codecH264, codecH265:
		return h264Rate
	case codecOpus:
		return opusRate
	}
	return 90000
}
