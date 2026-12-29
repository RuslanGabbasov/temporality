package storage

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"time"
)

// Stale git-worktree retention (docs/sandbox-storage.md §3.5): the second
// structural answer to a workspace that fills up with task clones. The
// artifacts sweep (hygiene.go) removes build OUTPUT inside whatever the agents
// created; this one removes the agent-created CHECKOUTS themselves — on the
// reference install that is where the tens of gigabytes actually live: a
// worktree per bug (superapp-90520), a folder per bug holding several of them
// (bug90520/wt-baseline, bug90520/wt-fix), dozens of copies of one repository.
//
// What makes unattended deletion defensible is a structural test, not a name
// pattern. A directory counts as a worktree only when it contains a `.git`
// REGULAR FILE — the gitdir pointer `git worktree add` leaves behind. The
// primary clone a human created has a `.git` DIRECTORY, and so does every full
// `git clone`; both are therefore unreachable by construction, no matter how
// old they look. A stale worktree also keeps working after its deletion —
// only its own uncommitted changes are lost, the repository lives in the
// parent checkout, and stale `.git/worktrees/<id>` metadata there is what
// `git worktree prune` exists for.
//
// The age signal is the same one that makes the artifacts sweep work: the
// newest mtime INSIDE the tree, never the directory's own mtime and never the
// working tree's bulk activity alone. And like every other unattended sweep,
// whatever a live sandbox has mounted is skipped.

// WorktreeDiscoveryLevels is how many directory levels below the workspace
// root this planner LISTING budget extends to. One level covers both shapes
// seen in practice — the top-level worktree (superapp-90520) and the task
// folder's worktrees (bug90520/wt-fix): the root itself is listed, and every
// top-level directory that is not itself a worktree is listed once in case it
// is a task folder. Going deeper would mean descending into arbitrary source
// trees, which is exactly the traversal this sweep exists to avoid: the first
// thing it must not do is repeat the full-tree walk that already starves the
// artifacts planner on multi-million-file workspaces. A directory is CLASSIFIED
// wherever it is listed; anything unknown at the last listed level is left
// alone.
const WorktreeDiscoveryLevels = 1

// WorktreeCandidate is one stale worktree: a whole checkout, one RemoveAll.
type WorktreeCandidate struct {
	Abs    string    `json:"-"`
	Path   string    `json:"path"` // relative to the workspace root, slash-separated
	Bytes  int64     `json:"bytes"`
	Newest time.Time `json:"newest"` // newest mtime inside the tree — the real age
}

// WorktreePlan is what a worktree pass found and what it refused to touch.
// The accounting mirrors ArtifactPlan so both sweeps report the same shape.
type WorktreePlan struct {
	Candidates []WorktreeCandidate
	// Scanned counts directory entries examined; Truncated marks a pass cut
	// short by the budget or the entry limit — partial but honest, the sweep
	// is idempotent and the next pass continues.
	Scanned   int
	Truncated bool
	// KeptFresh counts worktrees written to within the cutoff and KeptBusy
	// those a live sandbox has mounted. KeptCheckout counts directories that
	// turned out to be real checkouts (.git directory or no .git at all) —
	// never deletion material, reported so a plan that «found nothing» is
	// explainable.
	KeptFresh    int
	KeptBusy     int
	KeptCheckout int
	// Unreadable counts directories that could not be read at all.
	Unreadable int
	// TotalBytes is the sum of the candidates — what applying the plan frees.
	TotalBytes int64
}

// WorktreeOptions bounds one worktree pass over a workspace root.
type WorktreeOptions struct {
	// Cutoff selects trees whose newest mtime is OLDER than this: nothing has
	// written into the checkout since, so no run is using it.
	Cutoff time.Time
	// MaxScanned and Budget bound the walk (docs/sandbox-storage.md §11).
	MaxScanned int
	Budget     time.Duration
	// Protected are absolute host paths owned by live sandboxes: nothing at or
	// below them is ever planned for deletion.
	Protected []string
}

func (o WorktreeOptions) withDefaults() WorktreeOptions {
	if o.MaxScanned <= 0 {
		o.MaxScanned = 5_000_000
	}
	if o.Budget <= 0 {
		o.Budget = 10 * time.Minute
	}
	return o
}

// PlanStaleWorktrees walks a project's workspace to WorktreeDepth levels and
// selects `.git`-file checkouts whose newest mtime is past the cutoff. It
// never descends into a worktree (the whole checkout is one deletion unit),
// never descends into any `.git` directory, never plans the user's uploads/
// and inbox/, and never plans anything at or below a path a live sandbox has
// mounted. A missing workspace is an empty plan, not an error.
//
// Discovery is deliberately shallow: listing directories is what is cheap on a
// workspace with millions of files, measuring a candidate tree is not — so the
// walk only ever measures directories the structural test already convicted.
func PlanStaleWorktrees(ctx context.Context, areaRoot string, opts WorktreeOptions) WorktreePlan {
	opts = opts.withDefaults()
	var plan WorktreePlan
	deadline := time.Now().Add(opts.Budget)
	protected := cleanPrefixes(opts.Protected)

	if info, err := os.Stat(areaRoot); err != nil || !info.IsDir() {
		return plan
	}

	// visit lists one directory and classifies each child in place. depth
	// counts how many levels of listing remain: a child that is not a worktree
	// is recursed into only while depth is still positive.
	var visit func(dir, rel string, depth int)
	visit = func(dir, rel string, depth int) {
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

			// The user's own files — never deletion material, same rule as
			// the artifacts walk.
			if rel == "" && (name == "uploads" || name == "inbox") {
				continue
			}
			if entry.Type()&os.ModeSymlink != 0 {
				continue // symlinks are never deletion units and never walked
			}
			if !entry.IsDir() {
				continue // only directories can be worktrees
			}
			if name == ".git" {
				// A checkout's repository directory: the parent was already
				// classified by the .git-file test, plain checkouts keep
				// theirs whole, and nothing inside .git is ever walked.
				continue
			}

			class := classifyCheckout(abs)
			if rel == "" && class == checkoutUnknown {
				// Top-level directories that are not worktrees — the primary
				// clone, task folders, anything else. Counted so a plan that
				// «found nothing» is explainable: those were seen and left
				// alone on purpose.
				plan.KeptCheckout++
			}

			switch class {
			case checkoutWorktree:
				if candidate, ok := planWorktree(abs, childRel, opts.Cutoff, protected, &plan); ok {
					plan.Candidates = append(plan.Candidates, candidate)
					plan.TotalBytes += candidate.Bytes
				}
				continue // one deletion unit: never descend into a worktree
			case checkoutUnknown:
				if depth <= 0 {
					continue // plain source tree: discovery stops here
				}
				// A task folder (bug90520/) holding worktrees one level down:
				// worth one more listing, nothing more.
				visit(abs, childRel, depth-1)
			}
		}
	}
	visit(areaRoot, "", WorktreeDiscoveryLevels)
	sortWorktreeCandidates(plan.Candidates)
	return plan
}

// checkoutClass is the structural verdict on one directory.
type checkoutClass int

const (
	// checkoutWorktree: contains a `.git` regular file — `git worktree add`
	// made it, agents own it, and it is the only shape this sweep may delete.
	checkoutWorktree checkoutClass = iota
	// checkoutUnknown: a plain checkout (.git directory — a clone a human or
	// an agent made wholesale), a directory without .git, or anything
	// unreadable. Never deletion material.
	checkoutUnknown
)

// classifyCheckout lstats dir/.git only: one metadata read per directory, no
// traversal. Anything that is not a regular .git file is conservatively
// "unknown" — including the case where .git itself is unreadable, because a
// permission problem must look boring, not deletable.
func classifyCheckout(dir string) checkoutClass {
	info, err := os.Lstat(filepath.Join(dir, ".git"))
	if err != nil || !info.Mode().IsRegular() {
		return checkoutUnknown
	}
	return checkoutWorktree
}

// planWorktree measures one worktree and decides whether it is a candidate.
// Same age discipline as planArtifactDir: the newest mtime INSIDE the tree —
// an agent that committed from this worktree this morning keeps it even if
// nothing else has touched it in weeks. A tree that could not be measured in
// full is kept: an hour of extra disk is cheaper than a checkout deleted
// mid-run.
func planWorktree(abs, rel string, cutoff time.Time, protected []string, plan *WorktreePlan) (WorktreeCandidate, bool) {
	if isUnderAny(abs, protected) {
		plan.KeptBusy++
		return WorktreeCandidate{}, false
	}
	newest, bytes, complete := treeNewestModTimeBefore(abs, artifactMeasureLimit, cutoff)
	if newest.After(cutoff) || newest.Equal(cutoff) {
		// The early exit found fresh content — the rest of the tree was never
		// measured, and none of it matters: the worktree is in use.
		plan.KeptFresh++
		return WorktreeCandidate{}, false
	}
	if !complete {
		plan.Truncated = true
		plan.KeptFresh++
		return WorktreeCandidate{}, false
	}
	return WorktreeCandidate{Abs: abs, Path: rel, Bytes: bytes, Newest: newest}, true
}

// sortWorktreeCandidates orders a plan largest-first (then by path), same as
// the artifacts plan: the dry-run listing leads with what is worth the most.
func sortWorktreeCandidates(candidates []WorktreeCandidate) {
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

// WorktreeDisplayPath renders a candidate for plans and journal rows, relative
// to the sandbox root (the same convention as ArtifactDisplayPath).
func WorktreeDisplayPath(project, rel string) string {
	return path.Join("projects", project, rel)
}

// WorktreeBase resolves the absolute root a worktree pass walks: the project's
// workspace. Same guard as ArtifactBase — callers cannot point it outside the
// sandbox root.
func WorktreeBase(root, project string) (string, error) {
	return ResolveAreaPath(root, project, AreaWorkspace, "")
}
