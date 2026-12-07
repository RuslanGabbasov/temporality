package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHumanBytes(t *testing.T) {
	cases := map[int64]string{
		0:       "0 B",
		512:     "512 B",
		1024:    "1.0 KiB",
		1048576: "1.0 MiB",
		1536:    "1.5 KiB",
	}
	for in, want := range cases {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestSafeBackupID(t *testing.T) {
	valid := []string{"20261207-150405"}
	invalid := []string{"", ".", "..", "../etc/passwd", "abc", `a\b`, "x/y", "sandbox-20261207-1500", "20261207-150405.tar.gz"}
	for _, id := range valid {
		if !safeBackupID(id) {
			t.Errorf("safeBackupID(%q) = false, want true", id)
		}
	}
	for _, id := range invalid {
		if safeBackupID(id) {
			t.Errorf("safeBackupID(%q) = true, want false", id)
		}
	}
}

func TestPgEnvFromURL(t *testing.T) {
	env := pgEnv("postgres://alice:s3cret@dbhost:5433/mydb?sslmode=require")
	joined := strings.Join(env, "\n")
	for _, want := range []string{
		"PGUSER=alice", "PGPASSWORD=s3cret", "PGHOST=dbhost",
		"PGPORT=5433", "PGDATABASE=mydb", "PGSSLMODE=require",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("pgEnv missing %q in:\n%s", want, joined)
		}
	}

	// An unparseable URL degrades to a single connstring PGDATABASE, which
	// libpq reads as a conninfo/URI.
	fallback := strings.Join(pgEnv("not a url"), "\n")
	if !strings.Contains(fallback, "PGDATABASE=not a url") {
		t.Errorf("pgEnv fallback missing PGDATABASE, got:\n%s", fallback)
	}
}

func TestBackupJobPercentClamping(t *testing.T) {
	start := time.Now().Add(-time.Minute)

	// Overshoot while running is clamped to 99 (the dump volume only roughly
	// tracks the logical estimate) — 100 is reserved for a finished artifact.
	j := &backupJob{State: "running", StartedAt: start, EstimateBytes: 100, BytesWritten: 150}
	if got := j.status(start).Percent; got != 99 {
		t.Errorf("overshoot running percent = %d, want 99", got)
	}

	// A finished job is pinned to 100 regardless of the estimate.
	j = &backupJob{State: "done", StartedAt: start, EstimateBytes: 100, BytesWritten: 60}
	if got := j.status(start).Percent; got != 100 {
		t.Errorf("done percent = %d, want 100", got)
	}

	// A clean mid-run value passes through.
	j = &backupJob{State: "running", StartedAt: start, EstimateBytes: 200, BytesWritten: 50}
	if got := j.status(start).Percent; got != 25 {
		t.Errorf("mid-run percent = %d, want 25", got)
	}
}

func TestDirSizeAndDatFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "12345.dat"), []byte("abcde"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "toc.dat"), []byte("xy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "67890.dat"), []byte("zzz"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := dirSize(dir); got != 10 {
		t.Errorf("dirSize = %d, want 10", got)
	}
	// Only relation data files count: toc.dat is skipped, but the nested one
	// is found at the top level only here (countDatFiles scans one level).
	if got := countDatFiles(dir); got != 1 {
		t.Errorf("countDatFiles = %d, want 1", got)
	}
}

func TestSchedDue(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 7, h, m, 0, 0, time.UTC) }
	cases := []struct {
		when string
		now  time.Time
		want bool
	}{{"03:00", at(2, 59), false}, {"03:00", at(3, 0), true}, {"03:00", at(23, 0), true}}
	for _, c := range cases {
		got, err := schedDue(c.when, c.now)
		if err != nil {
			t.Fatalf("schedDue(%q): %v", c.when, err)
		}
		if got != c.want {
			t.Errorf("schedDue(%q, %v) = %v, want %v", c.when, c.now, got, c.want)
		}
	}
	if _, err := schedDue("bogus", at(3, 0)); err == nil {
		t.Error("schedDue(invalid) should error")
	}
}

func TestRestoreCounter(t *testing.T) {
	var seen []int
	c := &restoreCounter{bump: func(n int) { seen = append(seen, n) }}
	_, _ = c.Write([]byte("pg_restore: restoring table public.foo\n"))
	_, _ = c.Write([]byte("COPY public.bar (id) from stdin;\n"))
	if len(seen) != 2 || seen[0] != 1 || seen[1] != 2 {
		t.Errorf("bump sequence = %v, want [1 2]", seen)
	}
}

func TestBackupJobRestorePercent(t *testing.T) {
	start := time.Now().Add(-time.Minute)
	// Restore progress is relation-based (byte estimate is 0).
	j := &backupJob{State: "running", StartedAt: start, TotalRelations: 10, FilesDone: 5}
	if got := j.status(start).Percent; got != 50 {
		t.Errorf("restore mid percent = %d, want 50", got)
	}
	j = &backupJob{State: "running", StartedAt: start, TotalRelations: 10, FilesDone: 50}
	if got := j.status(start).Percent; got != 99 {
		t.Errorf("restore overshoot percent = %d, want 99", got)
	}
	j = &backupJob{State: "done", StartedAt: start, TotalRelations: 10, FilesDone: 7}
	if got := j.status(start).Percent; got != 100 {
		t.Errorf("restore done percent = %d, want 100", got)
	}
}
