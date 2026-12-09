package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The Storage overview must break run-scoped scratch down per project and per
// run (<root>/scratch/<project>/<run>/), newest-largest first — that is what
// shows an operator which runs eat the disk.
func TestSnapshotScratchBreakdown(t *testing.T) {
	root := t.TempDir()
	mk := func(rel string, size int) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("scratch/proj/run-a/f1", 100)
	mk("scratch/proj/run-a/f2", 50)
	mk("scratch/proj/run-b/f1", 300)

	inv, err := Snapshot(context.Background(), root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Projects) != 1 {
		t.Fatalf("projects = %d, want 1", len(inv.Projects))
	}
	p := inv.Projects[0]
	if p.Project != "proj" {
		t.Fatalf("project = %q, want proj", p.Project)
	}
	if p.Scratch.Bytes != 450 || p.Scratch.Files != 3 {
		t.Fatalf("scratch = (%d,%d), want (450,3)", p.Scratch.Bytes, p.Scratch.Files)
	}
	if len(p.ScratchRuns) != 2 {
		t.Fatalf("scratch runs = %d, want 2", len(p.ScratchRuns))
	}
	// Sorted by bytes desc: run-b (300) before run-a (150).
	if p.ScratchRuns[0].Run != "run-b" || p.ScratchRuns[0].Bytes != 300 {
		t.Fatalf("first run = %+v, want run-b/300", p.ScratchRuns[0])
	}
	if p.ScratchRuns[1].Run != "run-a" || p.ScratchRuns[1].Bytes != 150 {
		t.Fatalf("second run = %+v, want run-a/150", p.ScratchRuns[1])
	}
}
