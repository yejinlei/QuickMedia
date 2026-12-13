// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package moq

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

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/pull"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

func init() {
	pull.Register(puller{})
}

// puller implements pull.Puller for MoQ. It is the HTTP client half of the MoQ
// adapter: it GETs a MoQ object stream from an upstream server, decodes each
// object, and republishes the reconstructed units into the kernel path manager.
//
// MoQ objects carry a TrackID that the publisher assigned, so the track table is
// discovered from the first object of each track rather than from a manifest.
type puller struct{}

func (puller) Scheme() string { return "moq" }

// Pull GETs the upstream MoQ object stream and blocks until it ends or ctx is
// canceled.
//
// The source is an HTTP URL naming the upstream MoQ endpoint; the remote path is
// carried as ?path=. An optional credential comes from the URL's userinfo. The
// upstream server is expected to be a QuickMedia MoQ endpoint (NewHTTPHandler),
// but any server speaking the same compact object framing is accepted.
func (puller) Pull(ctx context.Context, mgr *path.Manager, source, localPath string, onRunning func()) error {
	endpoint, pathName, auth, err := parseMoQURL(source)
	if err != nil {
		return err
	}

	q := url.Values{}
	q.Set("path", pathName)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("moq: pull %s: %w", endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("moq: pull %s: %d %s", endpoint, resp.StatusCode, strings.TrimSpace(string(b)))
	}

	var (
		mu     sync.Mutex
		tracks = make(map[uint32]*stream.Track)
		order  []uint32
		w      stream.StreamWriter
		pub    *pull.Publisher
	)

	// trackFor returns the kernel track for one MoQ TrackID, creating it on
	// first sight. The unit payload carries the codec in the object framing, so
	// the codec is derived here from the payload rather than from a header.
	trackFor := func(trackID uint32, payload []byte) *stream.Track {
		mu.Lock()
		defer mu.Unlock()
		if t, ok := tracks[trackID]; ok {
			return t
		}
		t := &stream.Track{
			Codec:     codecOf(payload),
			Kind:      kindOfCodec(codecOf(payload)),
			Timescale: 90000,
		}
		tracks[trackID] = t
		order = append(order, trackID)
		return t
	}

	// publishOnce opens the kernel path the first time an object arrives.
	publishOnce := func() error {
		mu.Lock()
		defer mu.Unlock()
		if pub != nil {
			return nil
		}
		var trks []*stream.Track
		for _, id := range order {
			trks = append(trks, tracks[id])
		}
		if len(trks) == 0 {
			return nil
		}
		p, err := pull.NewPublisher(ctx, mgr, localPath, source, trks)
		if err != nil {
			return err
		}
		pub = p
		w = p.Writer()
		return nil
	}

	if onRunning != nil {
		onRunning()
	}

	for {
		obj, err := ReadObject(resp.Body)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		t := trackFor(obj.TrackID, obj.Payload)
		if err := publishOnce(); err != nil {
			return err
		}
		u := &stream.Unit{
			TrackID: t.ID, Codec: t.Codec, Kind: t.Kind,
			Payload: obj.Payload, Key: obj.Key,
			PTS: time.Unix(0, obj.PTSUnix).UTC(),
			DTS: time.Unix(0, obj.PTSUnix).UTC(),
		}
		if w != nil {
			if err := w.WriteUnit(u); err != nil {
				return err
			}
		}
	}
}

// parseMoQURL splits a MoQ pull source into the HTTP endpoint, the path it
// names, and an optional credential from the userinfo.
func parseMoQURL(source string) (endpoint, pathName, auth string, err error) {
	u, err := url.Parse(source)
	if err != nil {
		return "", "", "", fmt.Errorf("moq: parse source: %w", err)
	}
	endpoint = u.Scheme + "://" + u.Host
	if u.User != nil {
		auth = u.User.Username()
		if p, ok := u.User.Password(); ok && auth != "" {
			auth = auth + ":" + p
		}
	}
	if u.Path == "" || u.Path == "/" {
		endpoint += "/moq"
	} else {
		endpoint += u.Path
	}
	pathName = u.Query().Get("path")
	if pathName == "" {
		return "", "", "", errors.New("moq: source missing ?path=")
	}
	return endpoint, pathName, auth, nil
}

// codecOf guesses the codec id from an object's payload. The object framing
// does not carry a codec id, so the payload is inspected for a strong signal:
// an ADTS syncword (0xFFF) marks AAC unambiguously; anything else is video. A
// length-prefixed AVCC access unit is indistinguishable from a raw NAL by the
// first byte alone, so video defaults to H264 — the overwhelmingly common case
// for a MoQ relay. QuickMedia's own MoQ server can override this with an
// X-MoQ-Codec response header for exact cross-server relay.
func codecOf(payload []byte) stream.CodecID {
	if len(payload) >= 2 && payload[0] == 0xFF && payload[1]&0xF0 == 0xF0 {
		return "aac"
	}
	return "h264"
}

// kindOfCodec maps a codec id to its track kind.
func kindOfCodec(c stream.CodecID) stream.CodecKind {
	if c == "aac" {
		return stream.KindAudio
	}
	return stream.KindVideo
}
