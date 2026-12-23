package agent

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/temporality-project/temporality/observation"
)

// SweepRunScratch is the only thing between a project and an unbounded
// /scratch graveyard (the 2026-11 incident: ~29G of run trees piled up while
// nobody watched the sweep). The guard pins the contract that kept the disk
// growing silently: stale run trees are removed against the RUNNER'S root,
// fresh ones stay for post-run inspection, and an unconfigured runner is a
// no-op rather than a nil-deref or a sweep against the wrong path.
func TestSweepRunScratchRemovesStaleRunTrees(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, "scratch", "proj", "run-old")
	fresh := filepath.Join(root, "scratch", "proj", "run-new")
	for _, dir := range []string{stale, fresh} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "artifact.bin"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The sweep ages the RUN directory's mtime — backdate only the stale one.
	old := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(stale, "artifact.bin"), old, old); err != nil {
		t.Fatal(err)
	}

	activities := &Activities{Sandbox: &fileToolSandbox{root: root}}
	result, err := activities.SweepRunScratch(time.Now(), 7*24*time.Hour)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Removed != 1 {
		t.Fatalf("removed = %d, want exactly the stale run tree", result.Removed)
	}
	if result.Failed != 0 {
		t.Fatalf("failed = %d, want 0", result.Failed)
	}
	if result.FreedBytes != 1 {
		t.Fatalf("freed_bytes = %d, want the single artifact byte", result.FreedBytes)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale run tree survived the sweep")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh run tree must stay for post-run inspection: %v", err)
	}
}

// A sweep configured against a root without any scratch is a quiet no-op —
// the incident's silent variant (wrong/empty root) must not error, so the
// periodic caller keeps ticking instead of logging warnings forever.
func TestSweepRunScratchQuietOnEmptyRoot(t *testing.T) {
	activities := &Activities{Sandbox: &fileToolSandbox{root: t.TempDir()}}
	result, err := activities.SweepRunScratch(time.Now(), 7*24*time.Hour)
	if err != nil || result.Removed != 0 || result.Failed != 0 {
		t.Fatalf("empty-root sweep = (%+v, %v), want a zero result and nil error", result, err)
	}
}

// No runner at all: sandboxConfigured short-circuits before touching the
// filesystem — the sweep must report nothing rather than panic (the path the
// production incident took when KERNEL_SANDBOX_IMAGE was unset at boot).
func TestSweepRunScratchInertWithoutRunner(t *testing.T) {
	activities := &Activities{}
	result, err := activities.SweepRunScratch(time.Now(), 7*24*time.Hour)
	if err != nil || result.Removed != 0 {
		t.Fatalf("unconfigured sweep = (%+v, %v), want (0, nil)", result, err)
	}
}

// The accumulation bug («scratch очень плохо очищается, там копятся
// гигабайты мусора»): an agent that exports GOPATH/GOMODCACHE into /scratch
// gets a Go module cache whose directories are mode 0555. os.RemoveAll then
// fails with EACCES on every single pass — and the error was swallowed, so
// the tree survived forever while the log said «removed 0». The sweep must
// make the tree writable and remove it, and count what it freed.
func TestSweepRunScratchRemovesReadOnlyTrees(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes read-only directories anyway")
	}
	root := t.TempDir()
	run := filepath.Join(root, "scratch", "proj", "run-gomod")
	// A module cache shape: 0555 directories holding read-only files.
	modDir := filepath.Join(run, "go", "pkg", "mod", "github.com", "x", "y@v1.0.0")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	modFile := filepath.Join(modDir, "lib.go")
	if err := os.WriteFile(modFile, []byte("package y"), 0o444); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{modDir, filepath.Dir(modDir), filepath.Join(run, "go", "pkg", "mod")} {
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	// The whole tree is old — a module cache nobody has touched in over a week.
	if err := filepath.WalkDir(run, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		return os.Chtimes(path, old, old)
	}); err != nil {
		t.Fatal(err)
	}

	activities := &Activities{Sandbox: &fileToolSandbox{root: root}}
	result, err := activities.SweepRunScratch(time.Now(), 7*24*time.Hour)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Removed != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v, want the read-only tree removed and nothing failed", result)
	}
	if result.FreedBytes != int64(len("package y")) {
		t.Fatalf("freed_bytes = %d, want the module file's size", result.FreedBytes)
	}
	if _, err := os.Stat(run); !os.IsNotExist(err) {
		t.Fatal("read-only run tree survived the sweep")
	}
}

// The age signal bug: the sweep used the run DIRECTORY's mtime, which is only
// refreshed when a direct child appears or disappears. A run writing into
// /scratch/build/... therefore left the directory looking stale, and its
// files were deleted while the run was still using them. The tree's own newest
// mtime decides now.
func TestSweepRunScratchKeepsTreeWithFreshFilesInSubdirs(t *testing.T) {
	root := t.TempDir()
	run := filepath.Join(root, "scratch", "proj", "run-building")
	sub := filepath.Join(run, "build", "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	// The run directory itself looks eight days old …
	old := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(run, old, old); err != nil {
		t.Fatal(err)
	}
	// … but the run is writing into a subdirectory right now.
	fresh := filepath.Join(sub, "output.bin")
	if err := os.WriteFile(fresh, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	activities := &Activities{Sandbox: &fileToolSandbox{root: root}}
	result, err := activities.SweepRunScratch(time.Now(), 7*24*time.Hour)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Removed != 0 {
		t.Fatalf("removed = %d — a run actively writing into its scratch must never be swept", result.Removed)
	}
	if result.Kept != 1 {
		t.Fatalf("kept = %d, want 1", result.Kept)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("live build output was deleted: %v", err)
	}
}

// Deletions must be journaled (docs/sandbox-storage.md §5.5 —
// «storage.evicted — каждое удаление (путь, байты, политика)»): the periodic
// run-scratch sweep was the one deleter in the system that wrote nothing, so
// nobody could tell a sweep that freed gigabytes from one that did nothing.
func TestSweepRunScratchJournalsDeletions(t *testing.T) {
	root := t.TempDir()
	run := filepath.Join(root, "scratch", "proj", "run-old")
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, "artifact.bin"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(run, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(run, "artifact.bin"), old, old); err != nil {
		t.Fatal(err)
	}

	outbox := &capturedOutbox{}
	activities := &Activities{Sandbox: &fileToolSandbox{root: root}, Events: outbox, SourceID: "kernel"}
	result, err := activities.SweepRunScratch(time.Now(), 7*24*time.Hour)
	if err != nil || result.Removed != 1 {
		t.Fatalf("sweep = (%+v, %v), want one removal", result, err)
	}
	evicted := scratchEventsOfType(outbox, "storage.evicted")
	if len(evicted) != 1 {
		t.Fatalf("storage.evicted events = %d, want 1", len(evicted))
	}
	if evicted[0].Data["area"] != "scratch" || evicted[0].Data["bytes"] != int64(5) {
		t.Fatalf("evicted payload = %#v", evicted[0].Data)
	}
	if evicted[0].Context.Project != "proj" {
		t.Fatalf("evicted project = %q, want proj", evicted[0].Context.Project)
	}
	swept := scratchEventsOfType(outbox, "storage.swept")
	if len(swept) != 1 {
		t.Fatalf("storage.swept events = %d, want 1", len(swept))
	}
	if swept[0].Data["removed"] != 1 || swept[0].Data["area"] != "scratch" {
		t.Fatalf("swept payload = %#v", swept[0].Data)
	}
}

// scratchEventsOfType filters the captured journal by event type.
func scratchEventsOfType(outbox *capturedOutbox, eventType string) []observation.Event {
	var out []observation.Event
	for _, event := range outbox.events {
		if event.Type == eventType {
			out = append(out, event)
		}
	}
	return out
}

// A pass that removes nothing and fails nothing stays out of the journal:
// an hourly «removed 0» row every hour forever is noise, not observability.
func TestSweepRunScratchStaysQuietWhenNothingHappened(t *testing.T) {
	root := t.TempDir()
	outbox := &capturedOutbox{}
	activities := &Activities{Sandbox: &fileToolSandbox{root: root}, Events: outbox, SourceID: "kernel"}
	if _, err := activities.SweepRunScratch(time.Now(), 7*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if len(outbox.events) != 0 {
		t.Fatalf("empty sweep journaled %d events, want none", len(outbox.events))
	}
}
