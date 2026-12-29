package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Stale git-worktree retention (docs/sandbox-storage.md §3.5). The structural
// contract under test: a directory is deletable only when it holds a `.git`
// REGULAR FILE — the pointer `git worktree add` leaves — never a `.git`
// directory (a clone a human or an agent made wholesale), and only when its
// own newest mtime is past the cutoff.

func worktreeCandidatePaths(plan WorktreePlan) []string {
	out := make([]string, 0, len(plan.Candidates))
	for _, c := range plan.Candidates {
		out = append(out, c.Path)
	}
	return out
}

// writeWorktreeFixture builds a workspace shaped like the reference install:
// a primary clone, a top-level task worktree, a task folder holding two
// worktrees (one still being written to), evidence, and an untracked plain
// directory — everything backdated except the fresh worktree.
func writeWorktreeFixture(t *testing.T) (string, time.Time) {
	t.Helper()
	root := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	files := map[string]int{
		// Primary clone: a .git DIRECTORY, the shape every `git clone` makes.
		"SuperApp/.git/HEAD":                     30,
		"SuperApp/.git/objects/pack/pack-1.pack": 4000,
		"SuperApp/src/app.ts":                    10,
		// Top-level worktree created for a task.
		"superapp-90520/.git":                58,
		"superapp-90520/src/app.ts":          20,
		"superapp-90520/node_modules/dep.js": 5000,
		// Task folder holding worktrees and evidence.
		"bug90520/wt-fix/.git":            50,
		"bug90520/wt-fix/src/app.ts":      20,
		"bug90520/wt-baseline/.git":       51,
		"bug90520/wt-baseline/src/app.ts": 30,
		"bug90520/evidence/run.json":      200,
		// A directory with neither .git nor anything recognizable.
		"notes/readme.md": 40,
		// The user's own data.
		"uploads/keep.txt": 10,
	}
	touchTree(t, root, files, old)
	// gitlink files are plain files to git; here they are plain files to us.
	// A build in progress inside one otherwise-stale worktree: wt-baseline is
	// being used right now.
	fresh := time.Now()
	freshFile := filepath.Join(root, "bug90520", "wt-baseline", "src", "fresh.ts")
	require.NoError(t, os.WriteFile(freshFile, make([]byte, 15), 0o644))
	require.NoError(t, os.Chtimes(freshFile, fresh, fresh))
	return root, old
}

// The core contract: `.git`-file checkouts past the cutoff are planned whole,
// at the top level and inside task folders; the primary clone, evidence and
// the user's uploads are never reachable.
func TestPlanStaleWorktreesSelectsGitFileCheckouts(t *testing.T) {
	root, old := writeWorktreeFixture(t)

	plan := PlanStaleWorktrees(context.Background(), root, WorktreeOptions{Cutoff: old.Add(time.Hour)})
	require.False(t, plan.Truncated)
	require.ElementsMatch(t, []string{"superapp-90520", "bug90520/wt-fix"}, worktreeCandidatePaths(plan))
	// Whole tree per candidate: source, its build output and the .git pointer
	// file itself — RemoveAll takes all of it.
	require.Equal(t, int64(5000+20+58), plan.Candidates[0].Bytes)
	require.Equal(t, int64(5000+20+58+20+50), plan.TotalBytes)
	// The fresh worktree was seen and spared for the right reason.
	require.Equal(t, 1, plan.KeptFresh)
	// Top-level non-worktrees were seen and spared on purpose.
	require.GreaterOrEqual(t, plan.KeptCheckout, 3) // SuperApp, bug90520, notes
	// Nothing is planned above the candidates: the primary clone and the
	// task folder survive even though both are stale.
	require.NotContains(t, worktreeCandidatePaths(plan), "SuperApp")
	require.NotContains(t, worktreeCandidatePaths(plan), "bug90520")
}

// The age signal is the worktree tree's OWN newest mtime: an agent that wrote
// into the worktree minutes ago keeps it, even though everything else in the
// workspace is weeks old.
func TestPlanStaleWorktreesKeepsFreshWorktrees(t *testing.T) {
	root, old := writeWorktreeFixture(t)
	plan := PlanStaleWorktrees(context.Background(), root, WorktreeOptions{Cutoff: old.Add(time.Hour)})
	require.NotContains(t, worktreeCandidatePaths(plan), "bug90520/wt-baseline")
}

// Nothing at or below a path a live sandbox has mounted is ever planned.
func TestPlanStaleWorktreesNeverTouchesActiveSandboxMounts(t *testing.T) {
	root, old := writeWorktreeFixture(t)
	plan := PlanStaleWorktrees(context.Background(), root, WorktreeOptions{
		Cutoff:    old.Add(time.Hour),
		Protected: []string{filepath.Join(root, "superapp-90520")},
	})
	require.NotContains(t, worktreeCandidatePaths(plan), "superapp-90520")
	require.Equal(t, 1, plan.KeptBusy)
	require.Contains(t, worktreeCandidatePaths(plan), "bug90520/wt-fix")
}

// Discovery is deliberately shallow: a worktree nested below the task-folder
// level is not found — descending into arbitrary source trees is the traversal
// this sweep exists to avoid. The test pins the depth so a future change that
// deepens discovery is a conscious trade, not an accident.
func TestPlanStaleWorktreesDiscoveryIsShallowByDesign(t *testing.T) {
	root := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	touchTree(t, root, map[string]int{
		"task/wt/.git":            50,
		"task/wt/src/app.ts":      10,
		"task/sub/wt-deep/.git":   50,
		"task/sub/wt-deep/app.ts": 10,
	}, old)
	plan := PlanStaleWorktrees(context.Background(), root, WorktreeOptions{Cutoff: old.Add(time.Hour)})
	require.Equal(t, []string{"task/wt"}, worktreeCandidatePaths(plan))
}

// A budget smaller than the walk truncates the plan honestly — partial, but
// flagged, so the sweep repeats instead of pretending the workspace is clean.
func TestPlanStaleWorktreesTruncatesOnBudget(t *testing.T) {
	root, old := writeWorktreeFixture(t)
	plan := PlanStaleWorktrees(context.Background(), root, WorktreeOptions{
		Cutoff: old.Add(time.Hour),
		Budget: time.Nanosecond,
	})
	require.True(t, plan.Truncated)
}

// The planner never descends into a worktree it has already convicted: the
// node_modules inside the stale worktree is part of its byte count, not a
// separate artifact — and a worktree's .git file's ABSENCE deeper inside the
// tree cannot flip the classification.
func TestPlanStaleWorktreesWorktreeIsOneDeletionUnit(t *testing.T) {
	root, old := writeWorktreeFixture(t)
	plan := PlanStaleWorktrees(context.Background(), root, WorktreeOptions{Cutoff: old.Add(time.Hour)})
	for _, c := range plan.Candidates {
		require.NotContains(t, c.Path, "node_modules")
	}
	// And the artifacts planner, run over the same tree, still owns its own
	// allowlist: the two sweeps plan different shapes of the same workspace.
	artifacts := PlanWorkspaceArtifacts(context.Background(), root, ArtifactOptions{Cutoff: old.Add(time.Hour)})
	require.Contains(t, candidatePaths(artifacts), "superapp-90520/node_modules")
}

// A missing workspace is an empty plan, not an error.
func TestPlanStaleWorktreesMissingRootIsEmptyPlan(t *testing.T) {
	plan := PlanStaleWorktrees(context.Background(), filepath.Join(t.TempDir(), "nope"), WorktreeOptions{})
	require.Empty(t, plan.Candidates)
	require.False(t, plan.Truncated)
}

// The early exit of the freshness measurement: a fresh artifact is kept without
// walking the rest of its tree. Observable through a limit far below the tree
// size — the fresh flag wins over the limit, and the plan stays honest.
func TestTreeNewestModTimeBeforeStopsAtFreshContent(t *testing.T) {
	root := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	fresh := old.Add(time.Hour)
	// A tree big enough that a full walk would trip the limit of 3.
	touchTree(t, root, map[string]int{
		"a/1.js": 1, "b/2.js": 1, "c/3.js": 1, "d/4.js": 1, "e/5.js": 1,
	}, old)
	freshFile := filepath.Join(root, "a", "1.js")
	require.NoError(t, os.Chtimes(freshFile, fresh, fresh))

	newest, _, complete := treeNewestModTimeBefore(root, 3, old.Add(time.Minute))
	require.False(t, complete, "early exit is not a complete measurement")
	require.True(t, newest.Equal(fresh), "newest=%v fresh=%v", newest, fresh)
}

// The zero cutoff never early-exits — the plain measurement still completes.
func TestTreeNewestModTimeWithoutCutoffCompletes(t *testing.T) {
	root := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	touchTree(t, root, map[string]int{"a/1.js": 5, "b/2.js": 7}, old)
	newest, bytes, complete := treeNewestModTime(root, 100)
	require.True(t, complete)
	require.True(t, newest.Equal(old))
	require.Equal(t, int64(12), bytes)
}
