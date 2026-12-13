// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package recorder implements lightweight DVR recording and time-shift
// playback for QuickMedia streams.
//
// scenecut.go adds scene-boundary segmentation on top: it subscribes to the
// kernel fan-out, detects a scene cut from keyframe PTS gaps, and writes each
// scene to its own MP4 by feeding a background ffmpeg process in copy mode,
// so no pixels are decoded in-process.
package recorder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/container/h265"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

// SceneCutter splits a live stream into MP4 segments at scene boundaries.
//
// It consumes a kernel subscription (the full element stream, not just
// keyframes) and feeds it to a background ffmpeg process in copy mode
// (`-c copy`), so no pixels are ever decoded in-process. A scene boundary is
// declared when the gap between two consecutive keyframes exceeds a PTS
// threshold — a GOP that suddenly stretches is the cheapest reliable proxy for
// a camera that changed view, was re-positioned, or cut to a different source.
//
// The cutter is a side channel in every sense: it subscribes independently of
// the broadcast fan-out, owns its own ffmpeg process, and a slow ffmpeg only
// ever delays a segment, never a live stream.
type SceneCutter struct {
	dir        string
	ffmpeg     string
	threshold  time.Duration
	maxSegment time.Duration

	mu       sync.Mutex
	proc     *ffmpegProc
	segIndex int
	segStart time.Time
	lastKey  time.Time
	lastIn   string
	closed   bool

	segments atomic.Int64
	bytesIn  atomic.Int64
	cutTotal atomic.Int64
	lastErr  atomic.Value // string
}

// SceneCutterStats is the live telemetry of a SceneCutter.
type SceneCutterStats struct {
	Segments  int64  `json:"segments"`
	BytesIn   int64  `json:"bytes_in"`
	Cuts      int64  `json:"cuts"`
	LastError string `json:"last_error,omitempty"`
}

// NewSceneCutter builds a cutter that writes segments under dir. A scene is
// cut when the keyframe PTS gap exceeds threshold; maxSegment is a hard ceiling
// so a stream that never changes scene still produces reviewable files.
func NewSceneCutter(dir string, threshold, maxSegment time.Duration) *SceneCutter {
	return &SceneCutter{dir: dir, ffmpeg: "ffmpeg", threshold: threshold, maxSegment: maxSegment}
}

// SetFFmpeg overrides the ffmpeg executable path (tests use a fake).
func (c *SceneCutter) SetFFmpeg(path string) { c.ffmpeg = path }

// Stats returns live scene-cut telemetry.
func (c *SceneCutter) Stats() SceneCutterStats {
	last := ""
	if v, ok := c.lastErr.Load().(string); ok {
		last = v
	}
	return SceneCutterStats{
		Segments:  c.segments.Load(),
		BytesIn:   c.bytesIn.Load(),
		Cuts:      c.cutTotal.Load(),
		LastError: last,
	}
}

// Run consumes a subscription until ctx ends or the subscription closes,
// splitting the stream into scene-boundary segments.
func (c *SceneCutter) Run(ctx context.Context, sub stream.Subscription) {
	defer c.Close()
	for {
		u, err := sub.ReadUnit(ctx)
		if err != nil {
			return
		}
		c.feed(ctx, u)
	}
}

// Close stops the cutter and tears down the active ffmpeg process.
func (c *SceneCutter) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	p := c.proc
	c.proc = nil
	c.mu.Unlock()
	if p != nil {
		_ = p.finish()
	}
}

// feed is the per-unit consume path. It converts the kernel AVCC/AAC payload to
// a stream ffmpeg can mux, and rotates the segment when a scene boundary or the
// max segment length is hit.
func (c *SceneCutter) feed(ctx context.Context, u *stream.Unit) {
	defer u.Release()

	c.bytesIn.Add(int64(len(u.Payload)))

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	in := c.lastIn
	if u.Kind == stream.KindVideo && in == "" {
		in = fmtInFormat(u.Codec)
		c.lastIn = in
	}
	// Decide whether the first segment must be started now, without holding the
	// lock across process spawn.
	needStart := c.proc == nil
	if needStart && !(u.Kind == stream.KindVideo && u.Key) {
		c.mu.Unlock()
		return
	}
	if needStart && in == "" {
		c.mu.Unlock()
		return
	}
	proc := c.proc
	boundary := false
	now := time.Now()
	if u.Kind == stream.KindVideo && u.Key {
		// A scene boundary is a gap in media time, not wall clock: a PTS gap that
		// suddenly stretches is the cheapest reliable proxy for a camera that cut
		// to a different source. Wall clock would misfire on a paused or stalled
		// stream, where media time holds still but real time keeps running.
		keyAt := now
		if !u.PTS.IsZero() {
			keyAt = u.PTS
		}
		// The first keyframe only opens a segment (needStart). From the second
		// keyframe on, measure the gap against the previous one; this also means
		// the very first keyframe anchors lastKey so the second can be measured.
		if !needStart && !c.lastKey.IsZero() {
			gap := keyAt.Sub(c.lastKey)
			if gap >= c.threshold {
				boundary = true
			}
			// A hard ceiling on segment length, measured in wall clock from when
			// the current segment started, so a static camera that never cuts a
			// scene still yields reviewable files.
			if c.maxSegment > 0 && now.Sub(c.segStart) >= c.maxSegment {
				boundary = true
			}
		}
		c.lastKey = keyAt
	}
	c.mu.Unlock()

	if needStart {
		if err := c.startSegment(in); err != nil {
			c.recordErr(err)
			return
		}
		c.mu.Lock()
		if c.closed || c.proc == nil {
			c.mu.Unlock()
			return
		}
		proc = c.proc
		c.mu.Unlock()
	} else if boundary {
		if err := c.rotate(proc); err != nil {
			c.recordErr(err)
			return
		}
		c.mu.Lock()
		if c.closed || c.proc == nil {
			c.mu.Unlock()
			return
		}
		proc = c.proc
		c.mu.Unlock()
	}

	if proc == nil {
		return
	}
	data := toAnnexB(u)
	if len(data) == 0 {
		return
	}
	if _, err := proc.write(data); err != nil {
		c.recordErr(err)
		_ = proc.finish()
		c.mu.Lock()
		if c.proc == proc {
			c.proc = nil
		}
		c.mu.Unlock()
	}
}

// rotate closes the current segment (draining its MP4 moov) and opens a new one.
//
// It deliberately does not touch lastKey: feed() owns that value and has already
// updated it to the boundary keyframe's media time before rotate runs, so the
// new segment's gap measurement continues from the frame that ended the old
// segment rather than restarting at zero (which would let a second consecutive
// boundary escape detection).
func (c *SceneCutter) rotate(old *ffmpegProc) error {
	c.mu.Lock()
	c.cutTotal.Add(1)
	in := c.lastIn
	if c.proc == old {
		c.proc = nil
	}
	c.mu.Unlock()

	if old != nil {
		if err := old.finish(); err != nil {
			c.recordErr(err)
		}
	}
	return c.startSegment(in)
}

// startSegment opens a new ffmpeg process for the next numbered segment.
func (c *SceneCutter) startSegment(in string) error {
	if in == "" {
		return errors.New("scenecut: no video codec seen yet")
	}
	c.mu.Lock()
	seg := c.segIndex
	c.segIndex++
	dir := c.dir
	ff := c.ffmpeg
	c.segStart = time.Now()
	c.mu.Unlock()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		c.recordErr(err)
		return err
	}
	out := filepath.Join(dir, fmt.Sprintf("scene-%04d.mp4", seg))
	p, err := newFFmpegProc(ff, out, in)
	if err != nil {
		c.recordErr(err)
		return err
	}
	c.mu.Lock()
	c.proc = p
	c.segments.Add(1)
	c.mu.Unlock()
	return nil
}

// toAnnexB converts a kernel unit payload to the Annex-B byte-stream form a
// raw element muxer expects. Video is AVCC in the kernel, so it is re-wrapped;
// audio (ADTS) and other element streams pass through untouched.
func toAnnexB(u *stream.Unit) []byte {
	switch u.Codec {
	case "h264":
		return container.AnnexB(u.Payload)
	case "h265":
		return h265.ToAnnexB(u.Payload)
	default:
		return u.Payload
	}
}

// fmtInFormat maps a kernel codec ID to the ffmpeg raw element input format.
func fmtInFormat(codec stream.CodecID) string {
	switch codec {
	case "h264":
		return "h264"
	case "h265":
		return "hevc"
	case "aac":
		return "adts"
	default:
		return ""
	}
}

func (c *SceneCutter) recordErr(err error) {
	if err != nil {
		c.lastErr.Store(err.Error())
	}
}

// ffmpegProc wraps a running ffmpeg process reading a pipe from the kernel.
type ffmpegProc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	done   chan struct{}
	errBuf *strings.Builder
}

func newFFmpegProc(ffmpeg, out, inputFmt string) (*ffmpegProc, error) {
	cmd := exec.Command(ffmpeg,
		"-hide_banner", "-loglevel", "error",
		"-f", inputFmt, "-i", "pipe:0",
		"-c", "copy",
		"-movflags", "+faststart",
		"-y", out,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &ffmpegProc{cmd: cmd, stdin: stdin, done: make(chan struct{}), errBuf: &errBuf}
	go func() {
		_ = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

func (p *ffmpegProc) write(b []byte) (int, error) {
	return p.stdin.Write(b)
}

// finish closes stdin, letting ffmpeg finalize the MP4 moov, then waits for the
// process to exit. It must be called once per segment, at the boundary, because
// an MP4 that is truncated mid-mux is not seekable.
func (p *ffmpegProc) finish() error {
	_ = p.stdin.Close()
	select {
	case <-p.done:
		if p.errBuf.Len() > 0 {
			return errors.New(p.errBuf.String())
		}
		return nil
	case <-time.After(3 * time.Second):
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		<-p.done
		return nil
	}
}
