// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package recorder

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DiskQuota bounds how much disk the recorded media can occupy.
//
// A media server that records all day long will eventually fill its volume, and
// the failure mode is silent: HLS keeps writing segments, DVR keeps rolling, and
// nothing tells anyone the box is out of space. Every segment and recording
// directory registered here is scanned on an interval and pruned oldest-first
// until it fits inside its byte and file caps, so the oldest media is what gets
// dropped rather than the newest.
type DiskQuota struct {
	interval time.Duration
	grace    time.Duration

	mu    sync.Mutex
	dirs  []dirQuota
	prune bool
}

// dirQuota is the cap for one directory plus its running telemetry.
type dirQuota struct {
	dir         string
	maxBytes    int64
	maxFiles    int
	removed     int64 // files deleted since the quota was enabled
	lastScan    time.Time
	scanErr     error
	files       int
	bytes       int64
	watermark   float64 // bytes/maxBytes, or 0 when there is no byte cap
	lastRemoved int64   // files removed by the most recent scan
}

// QuotaStats is the live telemetry of one registered directory.
type QuotaStats struct {
	Dir         string    `json:"dir"`
	Files       int       `json:"files"`
	Bytes       int64     `json:"bytes"`
	MaxFiles    int       `json:"max_files,omitempty"`
	MaxBytes    int64     `json:"max_bytes,omitempty"`
	Watermark   float64   `json:"watermark"`
	Removed     int64     `json:"removed"`
	LastScan    time.Time `json:"last_scan"`
	LastRemoved int64     `json:"last_removed"`
	LastError   string    `json:"last_error,omitempty"`
}

// NewDiskQuota builds a quota that scans on the given interval. Zero or negative
// intervals disable the scanner: the quota can still be pruned explicitly with
// Prune, which is what the management endpoint uses.
func NewDiskQuota(interval time.Duration) *DiskQuota {
	return &DiskQuota{interval: interval, grace: 60 * time.Second}
}

// Add registers a directory under quota. maxBytes and maxFiles are caps; zero
// means uncapped on that dimension. Registering the same directory twice
// replaces the earlier cap, which makes it safe to call Add from a config
// reload without leaking an old entry.
func (q *DiskQuota) Add(dir string, maxBytes int64, maxFiles int) {
	if dir == "" {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.dirs {
		if q.dirs[i].dir == dir {
			q.dirs[i].maxBytes = maxBytes
			q.dirs[i].maxFiles = maxFiles
			return
		}
	}
	q.dirs = append(q.dirs, dirQuota{dir: dir, maxBytes: maxBytes, maxFiles: maxFiles})
}

// Stats returns the telemetry of every registered directory.
func (q *DiskQuota) Stats() []QuotaStats {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]QuotaStats, 0, len(q.dirs))
	for _, d := range q.dirs {
		out = append(out, QuotaStats{
			Dir:         d.dir,
			Files:       d.files,
			Bytes:       d.bytes,
			MaxFiles:    d.maxFiles,
			MaxBytes:    d.maxBytes,
			Watermark:   d.watermark,
			Removed:     d.removed,
			LastScan:    d.lastScan,
			LastRemoved: d.lastRemoved,
			LastError:   errText(d.scanErr),
		})
	}
	return out
}

// Run scans every registered directory until ctx ends. It is a single
// goroutine; callers own the lifetime of the context, so the quota stops with
// the server rather than leaking after shutdown.
func (q *DiskQuota) Run(ctx context.Context) {
	q.Prune()
	if q.interval <= 0 {
		<-ctx.Done()
		return
	}
	t := time.NewTicker(q.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			q.Prune()
		}
	}
}

// Prune does one scan of every registered directory. It is safe to call from
// the management endpoint, which is what an operator does to reclaim space
// before a recording window without waiting for the next tick.
func (q *DiskQuota) Prune() {
	q.mu.Lock()
	if q.prune {
		q.mu.Unlock()
		return // a scan is already in flight; overlapping deletes are needless churn
	}
	q.prune = true
	dirs := make([]dirQuota, len(q.dirs))
	copy(dirs, q.dirs)
	q.mu.Unlock()

	for i := range dirs {
		dirs[i] = q.scan(dirs[i])
	}

	q.mu.Lock()
	for _, d := range dirs {
		if d.dir == "" {
			continue
		}
		for j := range q.dirs {
			if q.dirs[j].dir == d.dir {
				q.dirs[j] = d
				break
			}
		}
	}
	q.prune = false
	q.mu.Unlock()
}

// scan prunes one directory and returns its refreshed telemetry.
func (q *DiskQuota) scan(d dirQuota) dirQuota {
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		d.scanErr = err
		d.lastScan = time.Now()
		return d
	}
	type victim struct {
		name string
		mod  time.Time
		size int64
	}
	var files []victim
	total := int64(0)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Size() < 0 {
			continue
		}
		files = append(files, victim{name: e.Name(), mod: info.ModTime(), size: info.Size()})
		total += info.Size()
	}
	// Oldest first, so pruning never touches the newest media.
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })

	d.files = len(files)
	d.bytes = total

	// Never delete a file that is likely still being written: an ffmpeg segment
	// or a rolling recording only gets its final mtime when it closes, so a
	// grace window measured from now keeps the active file alive.
	grace := q.grace
	if grace <= 0 {
		grace = 60 * time.Second
	}
	now := time.Now()

	// Keep the newest media inside the caps and let the older files fall away:
	// files is already sorted oldest-first, so walking it backward preserves the
	// newest segments when the disk fills, which is what an operator wants.
	removed := int64(0)
	var keptTotal int64
	kept := 0
	for i := len(files) - 1; i >= 0; i-- {
		f := files[i]
		if now.Sub(f.mod) < grace {
			// Still writing: it is protected, so it always counts as kept no
			// matter how far over the cap the directory would go.
			kept++
			keptTotal += f.size
			continue
		}
		// A candidate that would push the kept set over either cap is deleted;
		// otherwise it is kept. Walking newest-to-oldest means the first files
		// to exceed the caps are the oldest ones, which is what gets dropped.
		needsCount := d.maxFiles > 0 && kept+1 > d.maxFiles
		needsBytes := d.maxBytes > 0 && keptTotal+f.size > d.maxBytes
		if needsCount || needsBytes {
			if err := os.Remove(filepath.Join(d.dir, f.name)); err == nil {
				removed++
				d.removed++
				continue
			} else {
				log.Printf("recorder: quota remove %s: %v", f.name, err)
			}
		}
		kept++
		keptTotal += f.size
	}

	// The telemetry is what is left on disk after pruning, not what was found:
	// reporting the pre-prune total would show a quota that is already violated
	// even though the scan just fixed it.
	d.files = kept
	d.bytes = keptTotal

	// The watermark is the ratio against the byte cap. An uncapped directory
	// reports zero rather than a misleading large number.
	if d.maxBytes > 0 {
		d.watermark = float64(keptTotal) / float64(d.maxBytes)
	} else {
		d.watermark = 0
	}
	d.lastRemoved = removed
	d.lastScan = now
	d.scanErr = nil
	return d
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ParseSize reads a byte count with an optional unit suffix, so an operator
// writes -rec-max-bytes 8GiB rather than 8589934592. Bare numbers are bytes.
func ParseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	si := strings.ToUpper(strings.TrimSpace(s))
	var unit int64 = 1
	// Suffixes are matched longest-first so "MiB" is not cut short by "B" or
	// "iB", and bare numbers fall through with unit 1.
	for _, u := range []struct {
		suffix string
		n      int64
	}{{"TIB", 1 << 40}, {"TB", 1000 * 1000 * 1000 * 1000}, {"GIB", 1 << 30}, {"GB", 1000 * 1000 * 1000}, {"MIB", 1 << 20}, {"MB", 1000 * 1000}, {"KIB", 1 << 10}, {"KB", 1000}, {"B", 1}} {
		if strings.HasSuffix(si, u.suffix) {
			unit = u.n
			si = si[:len(si)-len(u.suffix)]
			break
		}
	}
	n, err := strconv.ParseInt(strings.TrimSpace(si), 10, 64)
	if err != nil {
		return 0, err
	}
	return n * unit, nil
}
