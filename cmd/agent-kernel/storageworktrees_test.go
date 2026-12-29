package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/kernel/storage"
)

// Stale worktree retention as a first-class sweep area (docs/sandbox-storage.md
// §3.5): the agent-created task clones themselves — `.git`-file checkouts —
// through the same dry-run → plan → apply workflow as the other areas. The
// structural rules live in kernel/storage/worktrees.go; these tests pin the
// HTTP contract: age-only, policy-driven, journaled, and unreachable for the
// checkouts humans create.

// writeWorktreeSweepFixture is the worktree fixture of the kernel tests: a
// primary clone, a top-level task worktree, a task folder with a stale and a
// fresh worktree, all backdated except the fresh file.
func writeWorktreeSweepFixture(t *testing.T) (string, time.Time) {
	t.Helper()
	root := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	mk := func(rel string, size int, mod time.Time) {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
		require.NoError(t, os.WriteFile(abs, make([]byte, size), 0o644))
		require.NoError(t, os.Chtimes(abs, mod, mod))
	}
	// Primary clone (.git directory): never deletion material.
	mk("projects/alpha/SuperApp/.git/HEAD", 30, old)
	mk("projects/alpha/SuperApp/src/app.ts", 10, old)
	// Top-level task worktree (.git file), stale, with build output.
	mk("projects/alpha/superapp-90520/.git", 58, old)
	mk("projects/alpha/superapp-90520/src/app.ts", 20, old)
	mk("projects/alpha/superapp-90520/node_modules/dep.js", 5000, old)
	// Task folder: one stale worktree, one being written to right now.
	mk("projects/alpha/bug90520/wt-fix/.git", 50, old)
	mk("projects/alpha/bug90520/wt-fix/src/app.ts", 20, old)
	mk("projects/alpha/bug90520/wt-baseline/.git", 51, old)
	mk("projects/alpha/bug90520/wt-baseline/src/app.ts", 30, old)
	mk("projects/alpha/bug90520/evidence/run.json", 200, old)
	fresh := time.Now()
	mk("projects/alpha/bug90520/wt-baseline/src/fresh.ts", 15, fresh)
	// Backdate every directory too: a freshly created tree would otherwise read
	// as «in use» — the newest-mtime age signal sees directory mtimes as well.
	require.NoError(t, filepath.WalkDir(root, func(p string, _ os.DirEntry, err error) error {
		if err != nil || p == filepath.Join(root, "projects", "alpha", "bug90520", "wt-baseline", "src", "fresh.ts") {
			return nil
		}
		return os.Chtimes(p, old, old)
	}))
	return root, old
}

func TestStorageSweepWorktreesDryRunPlansStaleCheckouts(t *testing.T) {
	root, _ := writeWorktreeSweepFixture(t)
	server := newStorageSweepTestServer(t, root, map[string][]string{"alpha": {}}, newFakeStorageSweepStore(), &captureProfileOutbox{})
	defer server.Close()

	status, body := sweepPost(t, server, "operatortoken", "alpha",
		`{"dry_run":true,"areas":["worktrees"],"older_than_hours":24}`)
	require.Equal(t, 200, status, body)
	view := decodeSweep(t, body)
	require.True(t, view.DryRun)
	// The two stale `.git`-file checkouts; the fresh one and everything with a
	// .git directory stay.
	require.Equal(t, 2, view.Removed)
	require.Equal(t, int64(5000+20+58+20+50), view.FreedBytes)
	require.ElementsMatch(t, []string{
		"projects/alpha/superapp-90520",
		"projects/alpha/bug90520/wt-fix",
	}, sweepPlanPaths(view))
}

func TestStorageSweepWorktreesAppliesJournalsSparesCheckouts(t *testing.T) {
	root, _ := writeWorktreeSweepFixture(t)
	store := newFakeStorageSweepStore()
	outbox := &captureProfileOutbox{}
	server := newStorageSweepTestServer(t, root, map[string][]string{"alpha": {}}, store, outbox)
	defer server.Close()

	status, body := sweepPost(t, server, "operatortoken", "alpha",
		`{"dry_run":false,"areas":["worktrees"],"older_than_hours":24}`)
	require.Equal(t, 200, status, body)
	view := decodeSweep(t, body)
	require.True(t, view.Async)
	require.Equal(t, 2, view.Removed)
	storageSweepAsyncWG.Wait()

	// The stale worktrees are gone …
	for _, rel := range []string{"projects/alpha/superapp-90520", "projects/alpha/bug90520/wt-fix"} {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		require.True(t, os.IsNotExist(err), "%s should have been removed", rel)
	}
	// … and everything that is not an agent worktree survives: the primary
	// clone, the fresh worktree, the task folder with its evidence.
	for _, rel := range []string{
		"projects/alpha/SuperApp/.git/HEAD",
		"projects/alpha/SuperApp/src/app.ts",
		"projects/alpha/bug90520/wt-baseline/.git",
		"projects/alpha/bug90520/wt-baseline/src/fresh.ts",
		"projects/alpha/bug90520/evidence/run.json",
	} {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		require.NoError(t, err, "%s must survive the worktree sweep", rel)
	}

	evicted := outbox.byType("storage.evicted")
	require.Len(t, evicted, 2)
	for _, event := range evicted {
		require.Equal(t, storage.AreaWorktrees, event.Data["area"])
		require.Equal(t, "manual", event.Data["policy"], "an explicit older_than_hours sweep runs under the manual policy")
	}
	swept := outbox.byType("storage.swept")
	require.Len(t, swept, 1)
	require.Equal(t, 2, swept[0].Data["removed"])
	require.Len(t, store.audits, 1, "a real sweep is audited")
}

// Same rule as the artifacts area: age-only, no explicit path selection.
func TestStorageSweepWorktreesRefusesSelectivePaths(t *testing.T) {
	root, _ := writeWorktreeSweepFixture(t)
	server := newStorageSweepTestServer(t, root, map[string][]string{"alpha": {}}, newFakeStorageSweepStore(), &captureProfileOutbox{})
	defer server.Close()

	status, body := sweepPost(t, server, "operatortoken", "alpha",
		`{"dry_run":false,"areas":["worktrees"],"paths":["superapp-90520"]}`)
	require.Equal(t, 400, status, body)
	require.Contains(t, body, "area=workspace")
}

// Off by default (0 = выкл), and an explicit age in the request overrides the
// policy just like every other area.
func TestStorageSweepWorktreesFollowsPolicyAndStaysOffByDefault(t *testing.T) {
	root, _ := writeWorktreeSweepFixture(t)
	store := newFakeStorageSweepStore()
	outbox := &captureProfileOutbox{}
	server := newStorageSweepTestServer(t, root, map[string][]string{"alpha": {}}, store, outbox)
	defer server.Close()

	status, body := sweepPost(t, server, "operatortoken", "alpha", `{"dry_run":true,"areas":["worktrees"]}`)
	require.Equal(t, 200, status, body)
	view := decodeSweep(t, body)
	require.Equal(t, 0, view.Removed, "workspace_worktree_ttl_hours defaults to 0 = выкл")

	status, body = policyPut(t, server, "writertoken",
		`{"enabled":true,"cache_ttl_hours":168,"workspace_stale_hours":0,"scratch_ttl_hours":72,"workspace_worktree_ttl_hours":336,"quota_bytes":0}`)
	require.Equal(t, 200, status, body)
	var policy storagePolicy
	require.NoError(t, json.Unmarshal([]byte(body), &policy))
	require.Equal(t, 336, policy.WorkspaceWorktreeTTLHours)

	status, body = sweepPost(t, server, "operatortoken", "alpha", `{"dry_run":true,"areas":["worktrees"]}`)
	require.Equal(t, 200, status, body)
	view = decodeSweep(t, body)
	require.Equal(t, 2, view.Removed, "the policy age now drives the plan")
}

// The background cycle sweeps the area only when the policy enables it.
func TestRunStorageSweepCycleSweepsWorktreesWhenEnabled(t *testing.T) {
	root, _ := writeWorktreeSweepFixture(t)
	store := newFakeStorageSweepStore()
	require.NoError(t, store.SetSetting(context.Background(), storagePolicyKey,
		`{"enabled":true,"cache_ttl_hours":0,"workspace_stale_hours":0,"scratch_ttl_hours":0,"workspace_worktree_ttl_hours":24,"quota_bytes":0}`))
	outbox := &captureProfileOutbox{}
	cache := &storageSnapshotCache{}
	_, err := cache.get(context.Background(), root, true)
	require.NoError(t, err)

	runStorageSweepCycle(context.Background(), root, cache, store, outbox, "")

	_, err = os.Stat(filepath.Join(root, "projects", "alpha", "superapp-90520"))
	require.True(t, os.IsNotExist(err), "the stale worktree should be gone")
	_, err = os.Stat(filepath.Join(root, "projects", "alpha", "bug90520", "wt-fix"))
	require.True(t, os.IsNotExist(err), "the stale nested worktree should be gone")
	_, err = os.Stat(filepath.Join(root, "projects", "alpha", "SuperApp", ".git", "HEAD"))
	require.NoError(t, err, "the primary clone must survive the cycle")

	swept := outbox.byType("storage.swept")
	require.Len(t, swept, 1)
	require.Equal(t, 2, swept[0].Data["removed"])
}
