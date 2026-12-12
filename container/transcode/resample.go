// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package transcode provides lightweight audio transcoding (resample + codec
// convert) to bridge broadcast ingest (SRT/MPEG-TS/RTMP) directly to browser
// WebRTC and cluster mesh nodes with different audio codecs or sample rates.
//
// The design is intentionally thin: ffmpeg is the one heavy dependency, invoked
// as a subprocess for each batch (one-shot Resample) or held live across frames
// (LiveResampler). QuickMedia does not ship its own AAC/Opus encoder — the OS
// having ffmpeg installed is the single precondition.
package transcode

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
)

// Codec identifies the audio codec ffmpeg should use on input or output.
type Codec string

const (
	CodecAAC  Codec = "aac"  // ADTS-framed AAC
	CodecOpus Codec = "opus" // Ogg-framed Opus
	CodecG711A Codec = "pcm_alaw"
	CodecG711U Codec = "pcm_mulaw"
	CodecPCM  Codec = "pcm_s16le" // raw PCM interleaved
)

// Container is the byte-level framing ffmpeg should read/write.
type Container string

const (
	ContADTS Container = "aac"
	ContOgg  Container = "ogg"
	ContRAW  Container = "s16le"
	ContG711 Container = "mulaw"
	ContG711A Container = "alaw"
)

// Config describes one resampling/transcoding job.
//
// Input.Container must match Input.Codec. The zero value leaves Container up to
// ffmpeg's inference from Input.Codec (which works for AAC and Opus but not for
// G.711 or raw PCM, where ffmpeg has no magic bytes to detect).
type Config struct {
	Input  AudioSpec
	Output AudioSpec
	// LowLatency opts for 20ms output frames and the nobuffer flags. Used when
	// the transcoder drives live WebRTC. Off by default: ffmpeg's defaults give
	// more consistent throughput for HLS/DASH.
	LowLatency bool
	// OverrideBin overrides the ffmpeg executable name. Empty means "ffmpeg".
	OverrideBin string
}

// AudioSpec is the codec-side half of Config.
type AudioSpec struct {
	Codec      Codec
	Container  Container
	SampleRate int
	Channels   int
	Bitrate    string // e.g. "64k". Empty leaves ffmpeg defaults.
}

// frameRate maps QuickMedia's "frames-per-audio-unit" convention onto ffmpeg's
// concept of output frame size. AAC uses 1024 or 2048 sample windows and Opus
// 20ms frames, which happens to line up well: 1024 samples at 48 kHz is
// ~21.33ms, so AAC->Opus with 20ms frame_duration re-frames cleanly.
const defaultFrameMs = 20

// Resampler performs one-shot resampling/transcoding of a complete byte blob.
//
// It spawns one ffmpeg subprocess per call. For live use — where the overhead
// of spawning a process per frame dominates throughput — use LiveResampler.
type Resampler struct {
	cfg  Config
	bin  string
	args []string // ffmpeg argv template precomputed once
}

// NewResampler builds a one-shot resampler from the given config.
func NewResampler(cfg Config) (*Resampler, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	bin := cfg.OverrideBin
	if bin == "" {
		bin = "ffmpeg"
	}
	return &Resampler{cfg: cfg, bin: bin}, nil
}

// Resample runs one transcode pass. input must be a complete blob in the input
// container (e.g. one or more ADTS frames for AAC). Returns the full output blob
// in the output container.
func (r *Resampler) Resample(ctx context.Context, input []byte) ([]byte, error) {
	if len(input) == 0 {
		return nil, errors.New("transcode: empty input")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	args := r.buildArgs(nil)
	cmd := exec.CommandContext(ctx, r.bin, args...)
	cmd.Stdin = bytes.NewReader(input)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("transcode: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if out.Len() == 0 {
		return nil, errors.New("transcode: ffmpeg produced no output")
	}
	return out.Bytes(), nil
}

// Close releases held resources. The one-shot Resampler is stateless so Close
// is a no-op, but the method mirrors LiveResampler for interface symmetry.
func (r *Resampler) Close() error { return nil }

// LiveResampler keeps one ffmpeg subprocess alive across frames. Frames fed via
// Write are multiplexed into one stdin stream and the output frames are read
// from stdout. The framing convention is the same as Resampler — one Write call
// may carry several input frames and one Read call may return several output
// frames, depending on the container and ffmpeg's buffering.
type LiveResampler struct {
	cfg    Config
	bin    string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	cancel context.CancelFunc
	wg     sync.WaitGroup
	mu     sync.Mutex // guards stdin writes
}

// NewLiveResampler starts a persistent ffmpeg pipeline.
func NewLiveResampler(ctx context.Context, cfg Config) (*LiveResampler, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	bin := cfg.OverrideBin
	if bin == "" {
		bin = "ffmpeg"
	}
	tctx, cancel := context.WithCancel(ctx)
	args := buildArgs(cfg, nil)
	cmd := exec.CommandContext(tctx, bin, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("transcode: stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("transcode: stdout: %w", err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("transcode: start: %w", err)
	}
	return &LiveResampler{
		cfg: cfg, bin: bin, cmd: cmd,
		stdin: stdin, stdout: stdout, cancel: cancel,
	}, nil
}

// Write feeds one or more complete input frames into the live pipeline.
func (l *LiveResampler) Write(input []byte) error {
	if len(input) == 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err := l.stdin.Write(input)
	return err
}

// Read reads whatever ffmpeg has produced on stdout. Returns io.EOF when the
// pipeline has shut down cleanly or been cancelled.
func (l *LiveResampler) Read(buf []byte) (int, error) {
	return l.stdout.Read(buf)
}

// Reader returns a buffered reader over stdout for callers that want to stream
// output with a fixed chunk size (e.g. 4096 byte WebRTC chunks).
func (l *LiveResampler) Reader() io.Reader {
	return bufio.NewReaderSize(l.stdout, 4096)
}

// Close flushes stdin and waits for the subprocess to exit. Safe to call
// multiple times.
func (l *LiveResampler) Close() error {
	l.mu.Lock()
	_ = l.stdin.Close()
	l.mu.Unlock()
	l.wg.Wait()
	l.cancel()
	return l.cmd.Wait()
}

// --- shared builders --------------------------------------------------------

func (c Config) validate() error {
	if c.Input.Codec == "" || c.Output.Codec == "" {
		return errors.New("transcode: input and output codecs are required")
	}
	if c.Input.SampleRate <= 0 || c.Output.SampleRate <= 0 {
		return errors.New("transcode: input and output sample rates are required")
	}
	if c.Input.Channels <= 0 || c.Output.Channels <= 0 {
		return errors.New("transcode: input and output channel counts are required")
	}
	return nil
}

// buildArgs constructs the ffmpeg argv. The resampler (one-shot) and live
// resampler (persistent) share this function — only the stdin/stdout plumbing
// differs, not the codec/resample flags.
func (r *Resampler) buildArgs(_ context.Context) []string {
	return buildArgs(r.cfg, nil)
}

func buildArgs(cfg Config, _ context.Context) []string {
	var a []string
	a = append(a, "-hide_banner", "-loglevel", "error")
	if cfg.LowLatency {
		a = append(a, "-fflags", "nobuffer", "-flags", "low_delay", "-max_delay", "0")
	}
	// Input side
	a = append(a, "-f", inputFormat(cfg.Input))
	a = append(a, "-i", "pipe:0")
	// Output side
	if cfg.Output.Codec == CodecAAC {
		a = append(a, "-c:a", "aac")
	} else if cfg.Output.Codec == CodecOpus {
		a = append(a, "-c:a", "libopus")
		if cfg.LowLatency {
			a = append(a, "-application", "lowdelay", "-frame_duration", fmt.Sprintf("%d", defaultFrameMs))
		}
	} else {
		a = append(a, "-c:a", string(cfg.Output.Codec))
	}
	a = append(a, "-ar", fmt.Sprintf("%d", cfg.Output.SampleRate))
	a = append(a, "-ac", fmt.Sprintf("%d", cfg.Output.Channels))
	if cfg.Output.Bitrate != "" {
		a = append(a, "-b:a", cfg.Output.Bitrate)
	}
	a = append(a, "-f", outputFormat(cfg.Output))
	a = append(a, "-flush_packets", "1")
	a = append(a, "pipe:1")
	return a
}

func inputFormat(a AudioSpec) string {
	if a.Container != "" {
		return string(a.Container)
	}
	// Infer from codec when container is unspecified. G.711 and PCM have no
	// magic bytes, so callers must always set Container explicitly for those.
	switch a.Codec {
	case CodecAAC:
		return "aac"
	case CodecOpus:
		return "ogg"
	case CodecG711U:
		return "mulaw"
	case CodecG711A:
		return "alaw"
	case CodecPCM:
		return "s16le"
	}
	return string(a.Container)
}

func outputFormat(a AudioSpec) string {
	if a.Container != "" {
		return string(a.Container)
	}
	switch a.Codec {
	case CodecAAC:
		return "adts"
	case CodecOpus:
		return "ogg"
	case CodecG711U:
		return "mulaw"
	case CodecG711A:
		return "alaw"
	case CodecPCM:
		return "s16le"
	}
	return string(a.Container)
}
