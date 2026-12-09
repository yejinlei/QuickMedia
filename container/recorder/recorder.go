// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package recorder implements lightweight DVR recording and time-shift
// playback for QuickMedia streams. Recorded units are persisted in compact
// binary segments with keyframe timestamps so playback can seek to any offset.
package recorder

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/yejinlei/quickmedia/kernel/stream"
)

// Recorder writes kernel Units to a segment file on disk.
type Recorder struct {
	mu      sync.Mutex
	file    *os.File
	path    string
	written int64
}

// Open creates or truncates a recording segment file at dir/name.qmr.
func Open(dir, name string) (*Recorder, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	fp := filepath.Join(dir, name+".qmr")
	f, err := os.Create(fp)
	if err != nil {
		return nil, err
	}
	return &Recorder{file: f, path: fp}, nil
}

// FilePath returns the recording file path.
func (r *Recorder) FilePath() string { return r.path }

// Written returns the number of units persisted.
func (r *Recorder) Written() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.written
}

// WriteUnit appends one kernel Unit to the recording file.
func (r *Recorder) WriteUnit(u *stream.Unit) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return errors.New("recorder: closed")
	}
	codecBytes := []byte(u.Codec)
	var hdr [19]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(u.TrackID))
	hdr[4] = byte(u.Kind)
	if u.Key {
		hdr[5] = 1
	}
	hdr[6] = byte(len(codecBytes))
	binary.BigEndian.PutUint64(hdr[7:15], uint64(u.PTS.UnixNano()))
	binary.BigEndian.PutUint32(hdr[15:19], uint32(len(u.Payload)))
	if _, err := r.file.Write(hdr[:]); err != nil {
		return err
	}
	if len(codecBytes) > 0 {
		if _, err := r.file.Write(codecBytes); err != nil {
			return err
		}
	}
	if len(u.Payload) > 0 {
		if _, err := r.file.Write(u.Payload); err != nil {
			return err
		}
	}
	r.written++
	return nil
}

// Close flushes and closes the recording file.
func (r *Recorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}

// Replay reads recorded Units from fp starting at the first keyframe at or
// after seekFrom (zero means from the beginning).
func Replay(fp string, seekFrom time.Time) ([]*stream.Unit, error) {
	f, err := os.Open(fp)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var (
		out     []*stream.Unit
		started = seekFrom.IsZero()
	)
	for {
		var hdr [19]byte
		if _, err := io.ReadFull(f, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			return out, err
		}
		tid := stream.TrackID(binary.BigEndian.Uint32(hdr[0:4]))
		kind := stream.CodecKind(hdr[4])
		key := hdr[5] != 0
		codecLen := int(hdr[6])
		pts := time.Unix(0, int64(binary.BigEndian.Uint64(hdr[7:15]))).UTC()
		plLen := binary.BigEndian.Uint32(hdr[15:19])

		var codec stream.CodecID
		if codecLen > 0 {
			cb := make([]byte, codecLen)
			if _, err := io.ReadFull(f, cb); err != nil {
				return out, err
			}
			codec = stream.CodecID(cb)
		}
		payload := make([]byte, plLen)
		if plLen > 0 {
			if _, err := io.ReadFull(f, payload); err != nil {
				return out, err
			}
		}
		if !started {
			if key && !pts.Before(seekFrom) {
				started = true
			} else {
				continue
			}
		}
		out = append(out, stream.NewUnit(&stream.Unit{
			TrackID: tid,
			Codec:   codec,
			Kind:    kind,
			Payload: payload,
			PTS:     pts,
			DTS:     pts,
			Key:     key,
		}))
	}
}
