package storage

import (
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Workspace hygiene (docs/sandbox-storage.md §3.4): the regenerable build
// output that agents leave behind in a project workspace.
//
// The reference install is what motivated this. Agents create a worktree per
// task run (bug90520/wt-fix, superapp-88029, superapp-pr2954, …) and install
// dependencies inside each one, so a single SuperApp ends up cloned dozens of
// times with a multi-gigabyte node_modules in every copy. A prompt-driven
// cleanup script was tried first and worked badly for a structural reason it
// could not fix: it judged a directory by how recently its WORKING TREE had
// been touched, and agents touch the whole tree constantly, so all 1400
// directories in the workspace were permanently «active» and nothing was ever
// cleaned. Ageing the artifact directory ITSELF — when was anything last
// written inside node_modules — is the signal that actually works, and it is
// available here rather than in a shell script because the kernel also knows
// which paths a live sandbox currently has mounted.

// AreaArtifacts is the sweep area of regenerable build output inside a project
// workspace. Like AreaScratch it is NOT a file-browser area — it exists for
// the retention sweep and the operator's clean-up dialog.
const AreaArtifacts = "artifacts"

// artifactDirNames is the allowlist of regenerable build-output directories.
// Only these names are ever deleted, anywhere in the workspace, so no agent
// file, report, evidence directory or source tree can be reached by this
// sweep — the allowlist, not a deny-list, is what makes unattended deletion
// defensible (docs/sandbox-storage.md §4: «удаляется только мусор»).
//
// Deliberately NOT listed, and why:
//   - dist/, build/, out/, coverage/ — routinely committed as source or
//     published as a deliverable in the very repositories agents work on;
//   - venv/, .venv/ — regenerable but expensive to rebuild and often
//     provisioned on purpose by a run;
//   - .git — never, except the aborted-repack files handled separately.
var artifactDirNames = map[string]bool{
	"node_modules":  true, // npm / yarn / pnpm
	"bin":           true, // .NET build output
	"obj":           true, // .NET intermediate output
	"TestResults":   true, // dotnet test output
	"target":        true, // Rust / Maven / sbt build output
	"__pycache__":   true,
	".pytest_cache": true,
	".mypy_cache":   true,
	".ruff_cache":   true,
	".tox":          true,
	".gradle":       true, // Gradle build cache
	".next":         true, // Next.js
	".nuxt":         true,
	".turbo":        true,
	".parcel-cache": true,
	".svelte-kit":   true,
	".angular":      true,
	".nyc_output":   true,
}

// ArtifactDirNames returns the allowlist (for the API surface and tests).
func ArtifactDirNames() []string {
	names := make([]string, 0, len(artifactDirNames))
	for name := range artifactDirNames {
		names = append(names, name)
	}
	sortStrings(names)
	return names
}

// IsArtifactDir reports whether a directory name is regenerable build output.
func IsArtifactDir(name string) bool { return artifactDirNames[name] }

// ArtifactCandidate is one deletion unit: a whole artifact directory, or a
// single aborted-repack file inside a .git pack directory.
type ArtifactCandidate struct {
	Abs    string    `json:"-"`
	Path   string    `json:"path"` // relative to the area root, slash-separated
	Name   string    `json:"name"` // artifact class: node_modules, bin, git_tmp_pack, …
	Bytes  int64     `json:"bytes"`
	Newest time.Time `json:"newest"` // newest mtime inside the tree — the real age
}

// ArtifactPlan is what a hygiene pass found and what it refused to touch.
type ArtifactPlan struct {
	Candidates []ArtifactCandidate
	// Scanned counts directories examined; Truncated marks a plan cut short by
	// the budget or the entry limit — a truncated plan is partial but honest,
	// the sweep is idempotent and the next pass continues.
	Scanned   int
	Truncated bool
	// KeptFresh counts artifact directories still in use (written to within
	// the cutoff) and KeptBusy those inside a workspace a live sandbox has
	// mounted. Both are reported so «ничего не удалено» is explainable.
	KeptFresh int
	KeptBusy  int
	// Unreadable counts directories that could not be read at all.
	Unreadable int
	// TotalBytes is the sum of the candidates — what applying the plan frees.
	TotalBytes int64
}

// ArtifactOptions bounds one hygiene pass over an area root.
type ArtifactOptions struct {
	// Cutoff selects trees whose newest mtime is OLDER than this: the artifact
	// has not been written to since the cutoff, so nothing is building into it.
	Cutoff time.Time
	// MaxScanned and Budget bound the walk (docs/sandbox-storage.md §11).
	MaxScanned int
	Budget     time.Duration
	// Protected are absolute host paths owned by live sandboxes: nothing at or
	// below them is ever planned for deletion. The kernel reads them from the
	// running containers' mounts, which is the one safety check a shell script
	// in the workspace cannot perform.
	Protected []string
}

func (o ArtifactOptions) withDefaults() ArtifactOptions {
	if o.MaxScanned <= 0 {
		o.MaxScanned = 5_000_000
	}
	if o.Budget <= 0 {
		o.Budget = 10 * time.Minute
	}
	return o
}

// PlanWorkspaceArtifacts walks one project's workspace and selects regenerable
// build output older than the cutoff.
//
// The walk never descends into an artifact directory (its whole subtree is one
// deletion unit, measured in full), never descends into .git except to look
// for aborted repack files, and never plans anything at or below a path a live
// sandbox has mounted. A missing area is an empty plan, not an error.
func PlanWorkspaceArtifacts(ctx context.Context, areaRoot string, opts ArtifactOptions) ArtifactPlan {
	opts = opts.withDefaults()
	var plan ArtifactPlan
	deadline := time.Now().Add(opts.Budget)
	protected := cleanPrefixes(opts.Protected)

	if info, err := os.Stat(areaRoot); err != nil || !info.IsDir() {
		return plan
	}

	var walk func(dir, rel string)
	walk = func(dir, rel string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !os.IsNotExist(err) {
				plan.Unreadable++
			}
			return
		}
		for _, entry := range entries {
			if ctx.Err() != nil || time.Now().After(deadline) || plan.Scanned >= opts.MaxScanned {
				plan.Truncated = true
				return
			}
			plan.Scanned++
			name := entry.Name()
			childRel := name
			if rel != "" {
				childRel = rel + "/" + name
			}
			abs := filepath.Join(dir, name)

			if rel == "" && (name == "uploads" || name == "inbox") {
				continue // the user's own files — never hygiene material
			}
			if entry.Type()&os.ModeSymlink != 0 {
				continue // symlinks are never deletion units and never walked
			}

			// Aborted repack leftovers inside a git pack directory: git deletes
			// these itself when a repack succeeds, so a surviving tmp_pack_* is
			// garbage by construction (hundreds of megabytes each on the
			// reference install).
			if !entry.IsDir() {
				if rel != "" && strings.HasSuffix(rel, ".git/objects/pack") && strings.HasPrefix(name, "tmp_pack_") {
					if candidate, ok := planGitTmpPack(abs, childRel, name, opts.Cutoff, protected, &plan); ok {
						plan.Candidates = append(plan.Candidates, candidate)
						plan.TotalBytes += candidate.Bytes
					}
				}
				continue
			}
			if name == ".git" {
				// Walk only the pack directory; the rest of .git is the
				// repository itself and is never hygiene material.
				walkGitPackDir(abs, childRel, opts.Cutoff, deadline, &plan, protected)
				continue
			}
			if artifactDirNames[name] {
				if candidate, ok := planArtifactDir(abs, childRel, name, opts.Cutoff, protected, &plan); ok {
					plan.Candidates = append(plan.Candidates, candidate)
					plan.TotalBytes += candidate.Bytes
				}
				continue // one deletion unit: do not descend into build output
			}
			walk(abs, childRel)
		}
	}
	walk(areaRoot, "")
	sortArtifactCandidates(plan.Candidates)
	return plan
}

// planArtifactDir measures one artifact directory and decides whether it is a
// candidate. The age signal is the newest mtime INSIDE the tree, not the
// directory's own mtime and not its parent's: a node_modules nobody has
// reinstalled in a month is stale even though an agent ran `git status` in the
// repository this morning, and a node_modules being installed right now is
// fresh even if its parent looks ancient. Measurement stops at the first file
// written within the cutoff — a live build output is the COMMON case on an
// active installation, and proving freshness needs no full walk; only a
// candidate (stale, and worth a byte count) is measured to the end. A tree
// that could not be measured in full is kept — an hour of extra disk is
// cheaper than deleting a build in progress.
func planArtifactDir(abs, rel, name string, cutoff time.Time, protected []string, plan *ArtifactPlan) (ArtifactCandidate, bool) {
	if isUnderAny(abs, protected) {
		plan.KeptBusy++
		return ArtifactCandidate{}, false
	}
	newest, bytes, complete := treeNewestModTimeBefore(abs, artifactMeasureLimit, cutoff)
	if !newest.IsZero() && !newest.Before(cutoff) {
		// Fresh — possibly via the early exit, in which case the unmeasured
		// tail is irrelevant: nothing here is a candidate.
		plan.KeptFresh++
		return ArtifactCandidate{}, false
	}
	if !complete {
		plan.Truncated = true
		plan.KeptFresh++
		return ArtifactCandidate{}, false
	}
	return ArtifactCandidate{Abs: abs, Path: rel, Name: name, Bytes: bytes, Newest: newest}, true
}

// planGitTmpPack is the file-shaped sibling of planArtifactDir.
func planGitTmpPack(abs, rel, name string, cutoff time.Time, protected []string, plan *ArtifactPlan) (ArtifactCandidate, bool) {
	if isUnderAny(abs, protected) {
		plan.KeptBusy++
		return ArtifactCandidate{}, false
	}
	info, err := os.Lstat(abs)
	if err != nil {
		plan.Unreadable++
		return ArtifactCandidate{}, false
	}
	if !info.Mode().IsRegular() {
		return ArtifactCandidate{}, false
	}
	if !info.ModTime().Before(cutoff) {
		plan.KeptFresh++
		return ArtifactCandidate{}, false
	}
	return ArtifactCandidate{Abs: abs, Path: rel, Name: "git_tmp_pack", Bytes: info.Size(), Newest: info.ModTime()}, true
}

// walkGitPackDir plans aborted-repack files of one repository's pack
// directory. The walk is bounded exactly like the main one.
func walkGitPackDir(gitDir, rel string, cutoff, deadline time.Time, plan *ArtifactPlan, protected []string) {
	packDir := filepath.Join(gitDir, "objects", "pack")
	entries, err := os.ReadDir(packDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if time.Now().After(deadline) || plan.Scanned >= artifactMeasureLimit {
			plan.Truncated = true
			return
		}
		plan.Scanned++
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "tmp_pack_") {
			continue
		}
		abs := filepath.Join(packDir, entry.Name())
		childRel := rel + "/objects/pack/" + entry.Name()
		if candidate, ok := planGitTmpPack(abs, childRel, entry.Name(), cutoff, protected, plan); ok {
			plan.Candidates = append(plan.Candidates, candidate)
			plan.TotalBytes += candidate.Bytes
		}
	}
}

// artifactMeasureLimit bounds one artifact tree's measurement: a node_modules
// with more entries than this is left alone (reported as truncated) rather
// than measured without a ceiling.
const artifactMeasureLimit = 500_000

// treeNewestModTime walks a tree once and returns its newest mtime, its size
// and whether the measurement completed. Unreadable entries contribute nothing
// instead of failing the measurement — a race with a running build must not
// abort the plan.
func treeNewestModTime(dir string, limit int) (newest time.Time, bytes int64, complete bool) {
	return treeNewestModTimeBefore(dir, limit, time.Time{})
}

// treeNewestModTimeBefore is treeNewestModTime with an early exit: once a file
// written at or after cutoff is seen, freshness is proven and the walk stops —
// complete comes back false, and the caller tells that apart from a limit
// truncation by the newest mtime it returned. A zero cutoff never matches and
// measures the whole tree.
func treeNewestModTimeBefore(dir string, limit int, cutoff time.Time) (newest time.Time, bytes int64, complete bool) {
	complete = true
	visited := 0
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if visited++; visited > limit {
			complete = false
			return fs.SkipAll
		}
		info, statErr := d.Info()
		if statErr != nil {
			return nil
		}
		if !cutoff.IsZero() && !info.ModTime().Before(cutoff) {
			// Fresh content: the tree is in use, size is irrelevant.
			newest = info.ModTime()
			complete = false
			return fs.SkipAll
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		if !d.IsDir() && info.Mode().IsRegular() {
			bytes += info.Size()
		}
		return nil
	})
	return newest, bytes, complete
}

// cleanPrefixes normalizes the protected paths once for repeated checks.
func cleanPrefixes(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, filepath.Clean(p))
		}
	}
	return out
}

// isUnderAny reports whether candidate is one of the prefixes or below one.
// Prefix matching is path-based, so /srv/ws/omni does not protect
// /srv/ws/omni-2 — a plain strings.HasPrefix would, and that mistake would
// silently disable the sweep for every similarly named sibling directory.
func isUnderAny(candidate string, prefixes []string) bool {
	candidate = filepath.Clean(candidate)
	for _, prefix := range prefixes {
		if candidate == prefix || strings.HasPrefix(candidate, prefix+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// sortArtifactCandidates orders a plan largest-first (then by path) so the
// operator's dry-run listing leads with the directories worth the most.
func sortArtifactCandidates(candidates []ArtifactCandidate) {
	for i := 1; i < len(candidates); i++ {
		for j := i; j > 0; j-- {
			a, b := candidates[j-1], candidates[j]
			if a.Bytes > b.Bytes || (a.Bytes == b.Bytes && a.Path <= b.Path) {
				break
			}
			candidates[j-1], candidates[j] = b, a
		}
	}
}

// ArtifactBase resolves the absolute root a hygiene pass walks: the project's
// workspace. It exists so callers cannot hand PlanWorkspaceArtifacts a path
// outside the sandbox root.
func ArtifactBase(root, project string) (string, error) {
	return ResolveAreaPath(root, project, AreaWorkspace, "")
}

// ArtifactDisplayPath renders a candidate for plans and journal rows: relative
// to the sandbox root, so "projects/omni/…" never collides with the scratch
// and cache rows in the same journal (same convention as sweepDisplayPath).
func ArtifactDisplayPath(project, rel string) string {
	return path.Join("projects", project, rel)
}

// sortStrings is a tiny local sort to keep this file's imports to what it uses.
func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j-1], values[j] = values[j], values[j-1]
		}
	}
}
