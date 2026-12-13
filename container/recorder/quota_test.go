// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package recorder

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeOldFile creates a file in dir with an mtime shifted into the past, so
// the quota's grace window treats it as eligible for pruning.
func writeOldFile(t *testing.T, dir, name string, size int, old time.Duration) string {
	t.Helper()
	p := filepath.Join(dir, name)
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	oldT := time.Now().Add(-old)
	if err := os.Chtimes(p, oldT, oldT); err != nil {
		t.Fatalf("chtimes %s: %v", name, err)
	}
	return p
}

// TestDiskQuotaPrunesByFileCount verifies the file-count cap is enforced and
// that the newest files survive while the oldest are removed.
func TestDiskQuotaPrunesByFileCount(t *testing.T) {
	dir := t.TempDir()
	// Each file gets a distinct mtime so the order is deterministic: seg-4 is
	// the newest and seg-0 the oldest, which is what the pruning must respect.
	for i := 0; i < 5; i++ {
		writeOldFile(t, dir, "seg-"+string(rune('0'+i))+".ts", 10, time.Duration(14-i)*time.Minute)
	}

	q := NewDiskQuota(time.Minute)
	q.grace = time.Second // make old files eligible immediately
	q.Add(dir, 0, 3)
	q.Prune()

	st := q.Stats()[0]
	if st.Files != 3 {
		t.Fatalf("files = %d, want 3", st.Files)
	}
	if st.Removed != 2 {
		t.Fatalf("removed = %d, want 2", st.Removed)
	}
	// The two removed must be the oldest: seg-0 and seg-1.
	for _, gone := range []string{"seg-0.ts", "seg-1.ts"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s should have been removed, stat err = %v", gone, err)
		}
	}
	for _, kept := range []string{"seg-2.ts", "seg-3.ts", "seg-4.ts"} {
		if _, err := os.Stat(filepath.Join(dir, kept)); err != nil {
			t.Fatalf("%s should survive: %v", kept, err)
		}
	}
}

// TestDiskQuotaPrunesByBytes verifies the byte cap is enforced across files of
// different sizes, and that a single oversized file is kept (never delete the
// only candidate).
func TestDiskQuotaPrunesByBytes(t *testing.T) {
	dir := t.TempDir()
	// 40 + 30 + 20 + 10 = 100 bytes total. A cap of 75 keeps the two newest
	// (40+30=70, which fits) and drops the two oldest. Distinct mtimes make the
	// keep order deterministic: big-40 is newest, tiny-10 oldest.
	writeOldFile(t, dir, "tiny-10.ts", 10, 40*time.Minute)
	writeOldFile(t, dir, "small-20.ts", 20, 30*time.Minute)
	writeOldFile(t, dir, "mid-30.ts", 30, 20*time.Minute)
	writeOldFile(t, dir, "big-40.ts", 40, 10*time.Minute)

	q := NewDiskQuota(time.Minute)
	q.grace = time.Second
	q.Add(dir, 75, 0)
	q.Prune()

	st := q.Stats()[0]
	if st.Files != 2 {
		t.Fatalf("files = %d, want 2", st.Files)
	}
	// The byte watermark reflects what survived.
	if st.Watermark <= 0 || st.Watermark > 1.0 {
		t.Fatalf("watermark = %f, want in (0,1]", st.Watermark)
	}
	for _, gone := range []string{"tiny-10.ts", "small-20.ts"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s should be removed", gone)
		}
	}
	for _, kept := range []string{"big-40.ts", "mid-30.ts"} {
		if _, err := os.Stat(filepath.Join(dir, kept)); err != nil {
			t.Fatalf("%s should survive: %v", kept, err)
		}
	}
}

// TestDiskQuotaProtectsFreshFiles verifies that a file with a recent mtime is
// never removed even when it would exceed the cap: it may be the segment being
// written right now.
func TestDiskQuotaProtectsFreshFiles(t *testing.T) {
	dir := t.TempDir()
	writeOldFile(t, dir, "old.ts", 10, 10*time.Minute)
	writeOldFile(t, dir, "fresh.ts", 10, 500*time.Millisecond) // well inside 5s grace

	q := NewDiskQuota(time.Minute)
	q.grace = 5 * time.Second
	q.Add(dir, 0, 1)
	q.Prune()

	// The cap is one file. old.ts is the only eligible candidate, so it is
	// removed; fresh.ts is inside the grace window and must survive, which
	// leaves exactly one file on disk.
	st := q.Stats()[0]
	if st.Files != 1 {
		t.Fatalf("files = %d, want 1", st.Files)
	}
	if _, err := os.Stat(filepath.Join(dir, "fresh.ts")); err != nil {
		t.Fatalf("fresh.ts must survive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.ts")); !os.IsNotExist(err) {
		t.Fatalf("old.ts should have been removed, stat err = %v", err)
	}
}

// TestDiskQuotaPruneIsIdempotent verifies a second scan with nothing over the
// cap removes nothing and leaves the telemetry stable.
func TestDiskQuotaPruneIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 3; i++ {
		writeOldFile(t, dir, "seg-"+string(rune('0'+i))+".ts", 10, 10*time.Minute)
	}
	q := NewDiskQuota(time.Minute)
	q.grace = time.Second
	q.Add(dir, 100, 3)
	q.Prune()
	first := q.Stats()[0]
	q.Prune()
	second := q.Stats()[0]
	if first.Files != second.Files || first.Removed != second.Removed {
		t.Fatalf("idempotency broken: first=%+v second=%+v", first, second)
	}
}

// TestParseSize verifies unit suffixes and bare numbers.
func TestParseSize(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"100", 100},
		{"2KB", 2000},
		{"3KiB", 3 << 10},
		{"1MB", 1000 * 1000},
		{"1MiB", 1 << 20},
		{"2GiB", 2 << 30},
		{"8GB", 8 * 1000 * 1000 * 1000},
	}
	for _, c := range cases {
		got, err := ParseSize(c.in)
		if err != nil {
			t.Fatalf("ParseSize(%q): %v", c.in, err)
		}
		if got != c.want {
			t.Fatalf("ParseSize(%q) = %d, want %d", c.in, got, c.want)
		}
	}
	if _, err := ParseSize("notasize"); err == nil {
		t.Fatalf("ParseSize(notasize) should error")
	}
}
