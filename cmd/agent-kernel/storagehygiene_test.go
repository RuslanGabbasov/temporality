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

// Regenerable build output as a first-class sweep area (docs/sandbox-storage.md
// §3.4): the operator gets the same dry-run → plan → apply workflow the
// prompt-driven cleanup script implemented, but planned and deleted by the
// kernel, journaled, audited and never able to reach anything outside the
// allowlist.

// writeArtifactFixture builds a workspace shaped like the reference install:
// two worktrees of the same repository, each with its own node_modules, one
// of them still being built in.
func writeArtifactFixture(t *testing.T) (string, time.Time) {
	t.Helper()
	root := t.TempDir()
	old := time.Now().Add(-30 * 24 * time.Hour)
	fresh := time.Now()
	mk := func(rel string, size int, mod time.Time) {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
		require.NoError(t, os.WriteFile(abs, make([]byte, size), 0o644))
		require.NoError(t, os.Chtimes(abs, mod, mod))
	}
	mk("projects/alpha/wt-a/node_modules/dep.js", 4000, old)
	mk("projects/alpha/wt-a/bin/app.dll", 500, old)
	mk("projects/alpha/wt-a/src/app.ts", 20, old)
	mk("projects/alpha/wt-b/node_modules/dep.js", 3000, old)
	// A build in progress inside an otherwise old worktree.
	mk("projects/alpha/wt-b/obj/fresh.obj", 100, fresh)
	mk("projects/alpha/wt-b/src/app.ts", 20, fresh)
	// Aborted repack garbage and a real pack file.
	mk("projects/alpha/wt-a/.git/objects/pack/tmp_pack_XYZ", 700, old)
	mk("projects/alpha/wt-a/.git/objects/pack/pack-1.pack", 900, old)
	// User data that must never be hygiene material.
	mk("projects/alpha/uploads/node_modules/x.js", 100, old)
	require.NoError(t, filepath.WalkDir(root, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		// Only age the paths that are meant to be old; the fresh build stays.
		if p == filepath.Join(root, "projects", "alpha", "wt-b", "obj", "fresh.obj") ||
			p == filepath.Join(root, "projects", "alpha", "wt-b", "src", "app.ts") {
			return nil
		}
		info, statErr := os.Stat(p)
		if statErr == nil && info.ModTime().After(old.Add(time.Hour)) {
			return os.Chtimes(p, old, old)
		}
		return nil
	}))
	return root, old
}

func TestStorageSweepArtifactsDryRunPlansRegenerableOutput(t *testing.T) {
	root, _ := writeArtifactFixture(t)
	store := newFakeStorageSweepStore()
	outbox := &captureProfileOutbox{}
	server := newStorageSweepTestServer(t, root, map[string][]string{"alpha": {}}, store, outbox)
	defer server.Close()

	status, body := sweepPost(t, server, "operatortoken", "alpha",
		`{"dry_run":true,"areas":["artifacts"],"older_than_hours":24}`)
	require.Equal(t, 200, status, body)
	view := decodeSweep(t, body)
	require.True(t, view.DryRun)
	// node_modules ×2, wt-a's bin and the aborted repack file. wt-b/obj is
	// fresh (a build in progress) and uploads/ is the user's own data.
	require.Equal(t, 4, view.Removed)
	require.Equal(t, int64(4000+3000+500+700), view.FreedBytes)
	require.ElementsMatch(t, []string{
		"projects/alpha/wt-a/node_modules",
		"projects/alpha/wt-a/bin",
		"projects/alpha/wt-b/node_modules",
		"projects/alpha/wt-a/.git/objects/pack/tmp_pack_XYZ",
	}, sweepPlanPaths(view))

	// Nothing on disk is touched by a dry run.
	_, err := os.Stat(filepath.Join(root, "projects", "alpha", "wt-a", "node_modules", "dep.js"))
	require.NoError(t, err)
	require.Empty(t, outbox.byType("storage.evicted"))
}

func TestStorageSweepArtifactsAppliesJournalsAndSparesFreshWork(t *testing.T) {
	root, _ := writeArtifactFixture(t)
	store := newFakeStorageSweepStore()
	outbox := &captureProfileOutbox{}
	server := newStorageSweepTestServer(t, root, map[string][]string{"alpha": {}}, store, outbox)
	defer server.Close()

	status, body := sweepPost(t, server, "operatortoken", "alpha",
		`{"dry_run":false,"areas":["artifacts"],"older_than_hours":24}`)
	require.Equal(t, 200, status, body)
	view := decodeSweep(t, body)
	require.False(t, view.DryRun)
	require.True(t, view.Async)
	require.Equal(t, 4, view.Removed)
	storageSweepAsyncWG.Wait()

	// Regenerable output is gone …
	for _, rel := range []string{"projects/alpha/wt-a/node_modules", "projects/alpha/wt-a/bin",
		"projects/alpha/wt-b/node_modules", "projects/alpha/wt-a/.git/objects/pack/tmp_pack_XYZ"} {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		require.True(t, os.IsNotExist(err), "%s should have been removed", rel)
	}
	// … and everything that is work survives: source, the in-progress build,
	// the real pack file and the user's uploads.
	for _, rel := range []string{
		"projects/alpha/wt-a/src/app.ts",
		"projects/alpha/wt-b/obj/fresh.obj",
		"projects/alpha/wt-b/src/app.ts",
		"projects/alpha/wt-a/.git/objects/pack/pack-1.pack",
		"projects/alpha/uploads/node_modules/x.js",
	} {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		require.NoError(t, err, "%s must survive the hygiene sweep", rel)
	}

	evicted := outbox.byType("storage.evicted")
	require.Len(t, evicted, 4)
	evictedPaths := make([]string, 0, len(evicted))
	for _, event := range evicted {
		evictedPaths = append(evictedPaths, event.Data["path"].(string))
		require.Equal(t, storage.AreaArtifacts, event.Data["area"])
	}
	// The executor removes targets in path order — assert the set, not the order.
	require.ElementsMatch(t, []string{
		"projects/alpha/wt-a/node_modules",
		"projects/alpha/wt-a/bin",
		"projects/alpha/wt-b/node_modules",
		"projects/alpha/wt-a/.git/objects/pack/tmp_pack_XYZ",
	}, evictedPaths)
	swept := outbox.byType("storage.swept")
	require.Len(t, swept, 1)
	require.Equal(t, 4, swept[0].Data["removed"])
	require.Len(t, store.audits, 1, "a real sweep is audited")
}

// Explicit path selection is refused for this area: the value of the allowlist
// is that it can run without anyone enumerating build directories, and a
// hand-picked path is already available through area=workspace.
func TestStorageSweepArtifactsRefusesSelectivePaths(t *testing.T) {
	root, _ := writeArtifactFixture(t)
	server := newStorageSweepTestServer(t, root, map[string][]string{"alpha": {}}, newFakeStorageSweepStore(), &captureProfileOutbox{})
	defer server.Close()

	status, body := sweepPost(t, server, "operatortoken", "alpha",
		`{"dry_run":false,"areas":["artifacts"],"paths":["wt-a/node_modules"]}`)
	require.Equal(t, 400, status, body)
	require.Contains(t, body, "area=workspace")
}

// Without an explicit age the area falls back to the policy field, and 0 —
// the conservative default — skips it instead of deleting everything older
// than now.
func TestStorageSweepArtifactsFollowsPolicyAndStaysOffByDefault(t *testing.T) {
	root, _ := writeArtifactFixture(t)
	store := newFakeStorageSweepStore()
	outbox := &captureProfileOutbox{}
	server := newStorageSweepTestServer(t, root, map[string][]string{"alpha": {}}, store, outbox)
	defer server.Close()

	status, body := sweepPost(t, server, "operatortoken", "alpha", `{"dry_run":true,"areas":["artifacts"]}`)
	require.Equal(t, 200, status, body)
	view := decodeSweep(t, body)
	require.Equal(t, 0, view.Removed, "workspace_artifact_ttl_hours defaults to 0 = выкл")

	status, body = policyPut(t, server, "writertoken",
		`{"enabled":true,"cache_ttl_hours":168,"workspace_stale_hours":0,"scratch_ttl_hours":72,"workspace_artifact_ttl_hours":24,"quota_bytes":0}`)
	require.Equal(t, 200, status, body)
	var policy storagePolicy
	require.NoError(t, json.Unmarshal([]byte(body), &policy))
	require.Equal(t, 24, policy.WorkspaceArtifactTTLHours)

	status, body = sweepPost(t, server, "operatortoken", "alpha", `{"dry_run":true,"areas":["artifacts"]}`)
	require.Equal(t, 200, status, body)
	view = decodeSweep(t, body)
	require.Equal(t, 4, view.Removed, "the policy age now drives the plan")
}

// The background cycle sweeps the area only when the policy enables it, and
// journals what it freed.
func TestRunStorageSweepCycleSweepsArtifactsWhenEnabled(t *testing.T) {
	root, _ := writeArtifactFixture(t)
	store := newFakeStorageSweepStore()
	require.NoError(t, store.SetSetting(context.Background(), storagePolicyKey,
		`{"enabled":true,"cache_ttl_hours":0,"workspace_stale_hours":0,"scratch_ttl_hours":0,"workspace_artifact_ttl_hours":24,"quota_bytes":0}`))
	outbox := &captureProfileOutbox{}
	cache := &storageSnapshotCache{}
	_, err := cache.get(context.Background(), root, true)
	require.NoError(t, err)

	runStorageSweepCycle(context.Background(), root, cache, store, outbox, "")

	_, err = os.Stat(filepath.Join(root, "projects", "alpha", "wt-a", "node_modules"))
	require.True(t, os.IsNotExist(err), "enabled hygiene must remove stale build output")
	_, err = os.Stat(filepath.Join(root, "projects", "alpha", "wt-a", "src", "app.ts"))
	require.NoError(t, err, "source is never touched")

	swept := outbox.byType("storage.swept")
	require.NotEmpty(t, swept)
	last := swept[len(swept)-1]
	require.Equal(t, "background", last.Data["trigger"])
	require.GreaterOrEqual(t, last.Data["removed"].(int), 4)
}
