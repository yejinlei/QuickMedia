// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package rtmp

import (
	"context"
	"fmt"
	"net/url"
	"sync"
	"time"

	gortmplib "github.com/bluenviron/gortmplib"
	"github.com/bluenviron/gortmplib/pkg/codecs"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/pull"
)

func init() {
	pull.Register(puller{})
}

// puller implements pull.Puller for RTMP. It dials an upstream RTMP server,
// negotiates the play stream, and republishes every track into the kernel path
// manager under the local path the caller requested. It is the mirror of
// ServeConn: where the server accepts a publisher, this plays one.
type puller struct{}

func (puller) Scheme() string { return "rtmp" }

// Pull dials the upstream and blocks until the stream ends or ctx is canceled.
//
// gortmplib's Client does the handshake, connect, createStream and play before
// Initialize returns, so the stream is already negotiating when the Reader takes
// over. The Reader then reads the codec table from the metadata tags, and its
// OnData callbacks deliver access units; the Read loop drains those. Every
// callback reuses the publish-side helpers, so the unit conversion (AVCC
// repack, keyframe detection, clock anchoring) is byte-identical to a local
// publisher's.
func (puller) Pull(ctx context.Context, mgr *path.Manager, source, localPath string, onRunning func()) error {
	u, err := url.Parse(source)
	if err != nil {
		return fmt.Errorf("rtmp: parse source: %w", err)
	}

	c := &gortmplib.Client{URL: u, Publish: false}
	if err := c.Initialize(ctx); err != nil {
		return fmt.Errorf("rtmp: dial %s: %w", source, err)
	}
	defer c.Close()

	r := &gortmplib.Reader{Conn: c}
	if err := r.Initialize(); err != nil {
		return fmt.Errorf("rtmp: read tracks %s: %w", source, err)
	}

	ktrk, byTrack, err := toKernelTracks(r.Tracks())
	if err != nil {
		return err
	}

	pub, err := pull.NewPublisher(ctx, mgr, localPath, source, ktrk)
	if err != nil {
		return fmt.Errorf("rtmp: publish %s: %w", localPath, err)
	}
	defer pub.Close()

	anchor := time.Now().UTC().Add(-publishAnchorOffset)
	w := pub.Writer()

	// The callbacks fire from inside Read, on the same goroutine, so a real
	// failure cannot interrupt Read by return: the callback has to record it,
	// unblock Read, and let the loop report it afterwards. Closing the client
	// is what unblocks Read, since it reads over that connection.
	var failErr error
	var failMu sync.Mutex
	stop := func(err error) {
		failMu.Lock()
		if failErr == nil {
			failErr = err
		}
		failMu.Unlock()
		c.Close()
	}

	for _, t := range r.Tracks() {
		k := byTrack[t]
		switch c := t.Codec.(type) {
		case *codecs.H264:
			r.OnDataH264(t, func(pts, dts time.Duration, au [][]byte) {
				if err := writeUnit(w, k, container.EncodeAU(au), addRel(anchor, pts), addRel(anchor, dts), auKey(au)); err != nil {
					stop(err)
				}
			})
		case *codecs.H265:
			r.OnDataH265(t, func(pts, dts time.Duration, au [][]byte) {
				if err := writeUnit(w, k, container.EncodeAU(au), addRel(anchor, pts), addRel(anchor, dts), auKeyH265(au)); err != nil {
					stop(err)
				}
			})
		case *codecs.AV1:
			r.OnDataAV1(t, func(pts time.Duration, tu [][]byte) {
				if err := writeUnit(w, k, concatOBUs(tu), addRel(anchor, pts), addRel(anchor, pts), true); err != nil {
					stop(err)
				}
			})
		case *codecs.MPEG4Audio:
			r.OnDataMPEG4Audio(t, func(pts time.Duration, au []byte) {
				payload := append([]byte(nil), au...)
				if err := writeUnit(w, k, payload, addRel(anchor, pts), addRel(anchor, pts), true); err != nil {
					stop(err)
				}
			})
		default:
			return fmt.Errorf("rtmp: unsupported codec %T", c)
		}
	}

	if onRunning != nil {
		onRunning()
	}

	// The Reader delivers media through the callbacks above; Read advances its
	// state and drains the connection. A stalled or closed connection is the
	// normal end of a play, so a read error is reported as a clean stop and the
	// pull loop reconnects rather than treating a network hiccup as fatal.
	for {
		if ctx.Err() != nil {
			c.Close()
			return ctx.Err()
		}
		if err := r.Read(); err != nil {
			failMu.Lock()
			fe := failErr
			failMu.Unlock()
			if fe != nil {
				return fe
			}
			return nil
		}
	}
}
