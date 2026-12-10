// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package transcode

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os/exec"
	"sync"
)

// LiveAACToOpus runs a persistent ffmpeg subprocess that transcodes incoming
// ADTS AAC frames into 48 kHz Opus (Ogg-framed) bytes in real time for WebRTC
// WHEP playback of broadcast AAC streams.
type LiveAACToOpus struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// StartLiveAACToOpus starts a persistent AAC->Opus transcoding pipeline and
// invokes onChunk for each encoded Opus output chunk.
func StartLiveAACToOpus(ctx context.Context, onChunk func([]byte)) (*LiveAACToOpus, error) {
	tctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(tctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-fflags", "nobuffer", "-flags", "low_delay",
		"-f", "aac", "-i", "pipe:0",
		"-c:a", "libopus", "-ar", "48000", "-ac", "2", "-b:a", "64k",
		"-application", "lowdelay", "-frame_duration", "20",
		"-f", "ogg", "-flush_packets", "1", "pipe:1",
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}

	l := &LiveAACToOpus{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
		cancel: cancel,
	}
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		br := bufio.NewReaderSize(stdout, 4096)
		buf := make([]byte, 4096)
		for {
			n, rerr := br.Read(buf)
			if n > 0 && onChunk != nil {
				onChunk(append([]byte(nil), buf[:n]...))
			}
			if rerr != nil {
				return
			}
		}
	}()
	return l, nil
}

// WriteADTS feeds one or more ADTS AAC frames into the live transcoder.
func (l *LiveAACToOpus) WriteADTS(adts []byte) error {
	if l == nil || l.stdin == nil {
		return errors.New("transcode: pipeline closed")
	}
	_, err := l.stdin.Write(adts)
	return err
}

// Close flushes stdin and waits for the transcoder subprocess to exit.
func (l *LiveAACToOpus) Close() error {
	_ = l.stdin.Close()
	l.wg.Wait()
	err := l.cmd.Wait()
	l.cancel()
	return err
}
