package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// touchTree creates a file tree and backdates every path in it, so "stale"
// means the whole tree, exactly like a build output nobody has rebuilt.
func touchTree(t *testing.T, root string, files map[string]int, mod time.Time) {
	t.Helper()
	for rel, size := range files {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
		require.NoError(t, os.WriteFile(abs, make([]byte, size), 0o644))
	}
	require.NoError(t, filepath.WalkDir(root, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		return os.Chtimes(p, mod, mod)
	}))
}

func candidatePaths(plan ArtifactPlan) []string {
	out := make([]string, 0, len(plan.Candidates))
	for _, c := range plan.Candidates {
		out = append(out, c.Path)
	}
	return out
}

// The core contract: regenerable build output older than the cutoff is planned
// as ONE deletion unit per directory, largest first, with its real size.
func TestPlanWorkspaceArtifactsSelectsStaleBuildOutput(t *testing.T) {
	root := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	touchTree(t, root, map[string]int{
		"superapp/node_modules/big/dep.js": 5000,
		"superapp/node_modules/dep.js":     1000,
		"superapp/src/app.ts":              10,
		"superapp/bin/Debug/app.dll":       700,
		"bug1/wt/obj/x.obj":                300,
	}, old)

	plan := PlanWorkspaceArtifacts(context.Background(), root, ArtifactOptions{Cutoff: old.Add(time.Hour)})
	require.False(t, plan.Truncated)
	require.ElementsMatch(t, []string{"superapp/node_modules", "superapp/bin", "bug1/wt/obj"}, candidatePaths(plan))
	// Largest first, and the size is the whole subtree, not the directory entry.
	require.Equal(t, "superapp/node_modules", plan.Candidates[0].Path)
	require.Equal(t, int64(6000), plan.Candidates[0].Bytes)
	require.Equal(t, "node_modules", plan.Candidates[0].Name)
	require.Equal(t, int64(700), plan.Candidates[1].Bytes)
	require.Equal(t, int64(700+300+6000), plan.TotalBytes)
	// Source files are never hygiene material.
	require.NotContains(t, candidatePaths(plan), "superapp/src/app.ts")
}

// The age signal is the artifact tree's OWN newest mtime. This is the defect
// that made the prompt-driven cleanup script useless: it judged a directory by
// how recently the working tree around it had been touched, and agents touch
// the whole tree constantly, so 1400 directories were permanently «active».
// Here the repository is being worked on right now, but the node_modules
// nobody has reinstalled in a month is still a candidate.
func TestPlanWorkspaceArtifactsAgesTheArtifactNotTheWorkingTree(t *testing.T) {
	root := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	touchTree(t, root, map[string]int{"superapp/node_modules/dep.js": 2048}, old)
	// The repository itself is hot: an agent committed to it minutes ago.
	hot := filepath.Join(root, "superapp", "src", "app.ts")
	require.NoError(t, os.MkdirAll(filepath.Dir(hot), 0o755))
	require.NoError(t, os.WriteFile(hot, make([]byte, 10), 0o644))

	plan := PlanWorkspaceArtifacts(context.Background(), root, ArtifactOptions{Cutoff: old.Add(time.Hour)})
	require.Equal(t, []string{"superapp/node_modules"}, candidatePaths(plan))
}

// …and the mirror image: a build in progress is protected even when its parent
// directory looks ancient.
func TestPlanWorkspaceArtifactsKeepsFreshBuildOutput(t *testing.T) {
	root := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	touchTree(t, root, map[string]int{"superapp/src/app.ts": 10}, old)
	fresh := filepath.Join(root, "superapp", "node_modules", "dep.js")
	require.NoError(t, os.MkdirAll(filepath.Dir(fresh), 0o755))
	require.NoError(t, os.WriteFile(fresh, make([]byte, 4096), 0o644))

	plan := PlanWorkspaceArtifacts(context.Background(), root, ArtifactOptions{Cutoff: old.Add(time.Hour)})
	require.Empty(t, plan.Candidates)
	require.Equal(t, 1, plan.KeptFresh)
}

// Nothing at or below a path a live sandbox has mounted is ever planned — the
// check a cleanup script running inside the workspace cannot perform.
func TestPlanWorkspaceArtifactsNeverTouchesActiveSandboxMounts(t *testing.T) {
	root := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	touchTree(t, root, map[string]int{
		"busy/node_modules/dep.js":  100,
		"other/node_modules/dep.js": 200,
	}, old)

	plan := PlanWorkspaceArtifacts(context.Background(), root, ArtifactOptions{
		Cutoff:    old.Add(time.Hour),
		Protected: []string{filepath.Join(root, "busy")},
	})
	require.Equal(t, []string{"other/node_modules"}, candidatePaths(plan))
	require.Equal(t, 1, plan.KeptBusy)
}

// Protected paths match on path boundaries: protecting /ws/omni must not
// protect /ws/omni-2, or one live run would silently disable hygiene for
// every similarly named sibling.
func TestPlanWorkspaceArtifactsProtectsOnPathBoundaries(t *testing.T) {
	root := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	touchTree(t, root, map[string]int{
		"omni/node_modules/a.js":   100,
		"omni-2/node_modules/b.js": 200,
	}, old)

	plan := PlanWorkspaceArtifacts(context.Background(), root, ArtifactOptions{
		Cutoff:    old.Add(time.Hour),
		Protected: []string{filepath.Join(root, "omni")},
	})
	require.Equal(t, []string{"omni-2/node_modules"}, candidatePaths(plan))
}

// The allowlist, not a deny-list, is what makes unattended deletion
// defensible: agent work, evidence, reports, docs and source trees are
// unreachable by construction, and so are the deliberately excluded build
// names (dist/, build/, out/, venv/ …) that are often committed deliverables.
func TestPlanWorkspaceArtifactsOnlyEverSelectsTheAllowlist(t *testing.T) {
	root := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	touchTree(t, root, map[string]int{
		"evidence-x/report.md":                     10,
		"reports/r.txt":                            10,
		"docs/d.md":                                10,
		"superapp/dist/bundle.js":                  100,
		"superapp/build/out.o":                     100,
		"superapp/out/x":                           100,
		"superapp/coverage/lcov.info":              100,
		"superapp/venv/lib/x.py":                   100,
		"superapp/src/bin/tool.go":                 100, // «bin» as a source directory name
		"uploads/node_modules/x.js":                100,
		"inbox/node_modules/y.js":                  100,
		"superapp/.git/config":                     10,
		"superapp/.git/objects/pack/pack-abc.pack": 1000, // a real pack is never a candidate
	}, old)

	plan := PlanWorkspaceArtifacts(context.Background(), root, ArtifactOptions{Cutoff: old.Add(time.Hour)})
	// «src/bin» IS in the allowlist by name — that is the documented trade-off
	// of a name-based allowlist (dotnet's bin/ is indistinguishable by name),
	// and it is exactly the one this installation already swept by hand.
	require.Equal(t, []string{"superapp/src/bin"}, candidatePaths(plan))
	for _, never := range []string{
		"evidence-x/report.md", "reports/r.txt", "docs/d.md",
		"superapp/dist/bundle.js", "superapp/build/out.o", "superapp/out/x",
		"superapp/coverage/lcov.info", "superapp/venv/lib/x.py",
		"uploads/node_modules/x.js", "inbox/node_modules/y.js",
		"superapp/.git/config", "superapp/.git/objects/pack/pack-abc.pack",
	} {
		require.NotContains(t, candidatePaths(plan), never)
	}
}

// Aborted git repack files are garbage by construction — git deletes them
// itself when a repack succeeds — and they are hundreds of megabytes each on
// the reference install. Only tmp_pack_* inside a pack directory is selected.
func TestPlanWorkspaceArtifactsSelectsAbortedRepackFilesOnly(t *testing.T) {
	root := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	touchTree(t, root, map[string]int{
		"superapp/.git/objects/pack/tmp_pack_EPtJMt": 3000,
		"superapp/.git/objects/pack/tmp_pack_PvOoOt": 2000,
		"superapp/.git/objects/pack/pack-1234.pack":  9000,
		"superapp/.git/objects/ab/cdef":              50,
		"superapp/.git/HEAD":                         10,
	}, old)

	plan := PlanWorkspaceArtifacts(context.Background(), root, ArtifactOptions{Cutoff: old.Add(time.Hour)})
	require.ElementsMatch(t, []string{
		"superapp/.git/objects/pack/tmp_pack_EPtJMt",
		"superapp/.git/objects/pack/tmp_pack_PvOoOt",
	}, candidatePaths(plan))
	for _, c := range plan.Candidates {
		require.Equal(t, "git_tmp_pack", c.Name)
	}
	require.Equal(t, int64(5000), plan.TotalBytes)
}

// A missing workspace is an empty plan, not an error — the project may never
// have run.
func TestPlanWorkspaceArtifactsMissingAreaIsEmpty(t *testing.T) {
	plan := PlanWorkspaceArtifacts(context.Background(), filepath.Join(t.TempDir(), "nope"), ArtifactOptions{})
	require.Empty(t, plan.Candidates)
	require.False(t, plan.Truncated)
}

// The budget bounds the walk like every other one under the sandbox root, and
// a truncated plan says so instead of quietly claiming there is nothing left.
func TestPlanWorkspaceArtifactsBudgetTruncates(t *testing.T) {
	root := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	files := map[string]int{}
	for i := 0; i < 400; i++ {
		files[filepath.ToSlash(filepath.Join("repo", string(rune('a'+i%26))+string(rune('a'+i/26)), "f.txt"))] = 1
	}
	touchTree(t, root, files, old)

	plan := PlanWorkspaceArtifacts(context.Background(), root, ArtifactOptions{
		Cutoff:     old.Add(time.Hour),
		MaxScanned: 10,
	})
	require.True(t, plan.Truncated)
}

// Symlinks are never deletion units and never followed: a node_modules that is
// a symlink into a shared store must not be walked (and its target is not this
// project's data to delete).
func TestPlanWorkspaceArtifactsIgnoresSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, os.WriteFile(filepath.Join(outside, "shared.js"), make([]byte, 100), 0o644))
	require.NoError(t, os.Chtimes(filepath.Join(outside, "shared.js"), old, old))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "repo"), 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "repo", "node_modules")))

	plan := PlanWorkspaceArtifacts(context.Background(), root, ArtifactOptions{Cutoff: old.Add(time.Hour)})
	require.Empty(t, plan.Candidates)
	_, err := os.Stat(filepath.Join(outside, "shared.js"))
	require.NoError(t, err, "the symlink target must be untouched")
}

// IsArtifactDir is the allowlist predicate the API exposes.
func TestIsArtifactDir(t *testing.T) {
	require.True(t, IsArtifactDir("node_modules"))
	require.True(t, IsArtifactDir("obj"))
	require.False(t, IsArtifactDir("dist"))
	require.False(t, IsArtifactDir("src"))
	require.NotEmpty(t, ArtifactDirNames())
}
