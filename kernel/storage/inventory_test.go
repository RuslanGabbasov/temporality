package storage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func writeFile(t *testing.T, path string, size int, mod time.Time) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, make([]byte, size), 0o644))
	require.NoError(t, os.Chtimes(path, mod, mod))
}

func TestSnapshotAggregatesProjectAreas(t *testing.T) {
	root := t.TempDir()
	recent := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	older := recent.Add(-24 * time.Hour)

	// alpha: workspace with two top-level consumers plus a cache area.
	writeFile(t, filepath.Join(root, "projects", "alpha", "docs", "a.md"), 100, older)
	writeFile(t, filepath.Join(root, "projects", "alpha", "node_modules", "x", "y.bin"), 900, recent)
	writeFile(t, filepath.Join(root, "projects", "alpha", "node_modules", "x", "z.bin"), 100, older)
	writeFile(t, filepath.Join(root, "cache", "alpha", "go-build", "g"), 500, older)
	// beta: cache-only project (workspace dir removed).
	writeFile(t, filepath.Join(root, "cache", "beta", "npm", "pkg.tgz"), 700, older)
	// gamma: workspace-only project.
	writeFile(t, filepath.Join(root, "projects", "gamma", "README"), 10, older)
	// Not a project area — must not appear anywhere.
	writeFile(t, filepath.Join(root, "inbound", "junk"), 42, older)
	// Files directly in the areas (not directories) are ignored.
	require.NoError(t, os.WriteFile(filepath.Join(root, "projects", "loose"), []byte("x"), 0o644))

	inv, err := Snapshot(context.Background(), root, WalkOptions{})
	require.NoError(t, err)
	require.Equal(t, filepath.Join(root), inv.Root)
	require.False(t, inv.Truncated)
	require.Greater(t, inv.Disk.TotalBytes, uint64(0))

	require.Len(t, inv.Projects, 3)
	require.Equal(t, "alpha", inv.Projects[0].Project)
	require.Equal(t, int64(1100), inv.Projects[0].Workspace.Bytes)
	require.Equal(t, int64(3), inv.Projects[0].Workspace.Files)
	require.Equal(t, int64(500), inv.Projects[0].Cache.Bytes)
	require.Equal(t, recent.UTC(), inv.Projects[0].Workspace.ModAt.UTC())

	// Top paths: node_modules dwarfs docs, and nested buckets never crowd in.
	require.NotEmpty(t, inv.Projects[0].TopPaths)
	require.Equal(t, "node_modules", inv.Projects[0].TopPaths[0].Path)
	require.Equal(t, int64(1000), inv.Projects[0].TopPaths[0].Bytes)
	for _, p := range inv.Projects[0].TopPaths[1:] {
		require.NotContains(t, p.Path, "node_modules/")
	}

	require.Equal(t, "beta", inv.Projects[1].Project)
	require.Equal(t, int64(700), inv.Projects[1].Cache.Bytes)
	require.Equal(t, int64(0), inv.Projects[1].Workspace.Bytes)
	require.Equal(t, "gamma", inv.Projects[2].Project)
	require.Equal(t, int64(10), inv.Projects[2].Workspace.Bytes)
}

func TestSnapshotMissingRootIsError(t *testing.T) {
	_, err := Snapshot(context.Background(), filepath.Join(t.TempDir(), "nope"), WalkOptions{})
	require.Error(t, err)
}

func TestSnapshotEmptyRootYieldsNoProjects(t *testing.T) {
	inv, err := Snapshot(context.Background(), t.TempDir(), WalkOptions{})
	require.NoError(t, err)
	require.Empty(t, inv.Projects)
}

func TestSnapshotBudgetMarksTruncated(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 200; i++ {
		writeFile(t, filepath.Join(root, "projects", "bulk", fmt.Sprintf("f%03d", i)), 1, time.Now())
	}
	// The deadline is checked every 64 entries; 200 files with an expired
	// budget must mark the snapshot partial instead of failing it.
	inv, err := Snapshot(context.Background(), root, WalkOptions{Budget: time.Nanosecond})
	require.NoError(t, err)
	require.True(t, inv.Truncated)
}

func TestSnapshotCanceledContextMarksTruncated(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 200; i++ {
		writeFile(t, filepath.Join(root, "projects", "bulk", fmt.Sprintf("f%03d", i)), 1, time.Now())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	inv, err := Snapshot(ctx, root, WalkOptions{})
	require.NoError(t, err)
	require.True(t, inv.Truncated)
}

func TestPrefixAt(t *testing.T) {
	require.Equal(t, "a", prefixAt("a/b/c.txt", 1))
	require.Equal(t, "a/b", prefixAt("a/b/c.txt", 2))
	require.Equal(t, "a/b/c.txt", prefixAt("a/b/c.txt", 3))
	require.Equal(t, "", prefixAt("a/b/c.txt", 4))
	require.Equal(t, "", prefixAt("", 1))
}

// The reported bug («в интерфейсе во вкладке хранилище scratch всегда
// пусто»): one deadline was shared by the workspace, the cache and the
// scratch walk of every project, so a multi-million-file workspace spent the
// whole budget and walkScratch started with an expired one. The Storage tab
// then said «0 байт, ранов 0» while the disk held gigabytes of run output.
//
// The budget here is a single nanosecond — expired before the first walk
// starts. A small scratch tree must still be counted (the deadline is sampled
// periodically, not per entry), while the big workspace is honestly marked
// truncated rather than silently reported as small or empty.
func TestSnapshotScratchSurvivesStarvedBudget(t *testing.T) {
	root := t.TempDir()
	recent := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	// A workspace far past the 64-entry sampling stride: with an expired
	// budget the walk is guaranteed to stop part-way and say so.
	for i := 0; i < 200; i++ {
		writeFile(t, filepath.Join(root, "projects", "omni", "src", fmt.Sprintf("f%03d.bin", i)), 1, recent)
	}
	// Two small run-scratch trees — the thing that used to render as empty.
	writeFile(t, filepath.Join(root, "scratch", "omni", "run-a", "build.bin"), 300, recent)
	writeFile(t, filepath.Join(root, "scratch", "omni", "run-b", "test.bin"), 150, recent)

	inv, err := Snapshot(context.Background(), root, WalkOptions{Budget: time.Nanosecond})
	require.NoError(t, err)
	require.Len(t, inv.Projects, 1)
	p := inv.Projects[0]

	require.Equal(t, "omni", p.Project)
	// Scratch is counted in full despite the expired budget.
	require.Equal(t, int64(450), p.Scratch.Bytes, "scratch must not be starved by the workspace walk")
	require.Equal(t, int64(2), p.Scratch.Files)
	require.False(t, p.Scratch.Truncated, "a two-run scratch tree is counted in full")
	require.Len(t, p.ScratchRuns, 2)
	// The workspace, which really did run out of budget, says so instead of
	// posing as a small workspace.
	require.True(t, p.Workspace.Truncated)
	require.True(t, inv.Truncated)
}

// An unreadable scratch tree must not render as «пусто»: zero bytes with
// Unreadable set is the honest answer, and it is what lets the UI say
// «не прочитано» instead of «скрайтча нет».
func TestSnapshotUnreadableScratchIsNotEmpty(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads through the permission bits")
	}
	root := t.TempDir()
	recent := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	writeFile(t, filepath.Join(root, "scratch", "proj", "run-a", "f.bin"), 100, recent)
	locked := filepath.Join(root, "scratch", "proj")
	require.NoError(t, os.Chmod(locked, 0o000))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	inv, err := Snapshot(context.Background(), root, WalkOptions{})
	require.NoError(t, err)
	require.Len(t, inv.Projects, 1)
	p := inv.Projects[0]
	require.True(t, p.Scratch.Unreadable, "unreadable scratch must be flagged, not reported as empty")
	require.Equal(t, int64(0), p.Scratch.Bytes)
	require.Empty(t, p.ScratchRuns)
}

// A missing scratch area is legitimately empty — it must NOT be flagged
// unreadable, or every fresh install would show «не прочитано».
func TestSnapshotMissingScratchIsEmptyNotUnreadable(t *testing.T) {
	root := t.TempDir()
	recent := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	writeFile(t, filepath.Join(root, "projects", "proj", "a.txt"), 10, recent)

	inv, err := Snapshot(context.Background(), root, WalkOptions{})
	require.NoError(t, err)
	require.Len(t, inv.Projects, 1)
	p := inv.Projects[0]
	require.False(t, p.Scratch.Unreadable)
	require.False(t, p.Scratch.Truncated)
	require.Equal(t, int64(0), p.Scratch.Bytes)
	require.Empty(t, p.ScratchRuns)
}
