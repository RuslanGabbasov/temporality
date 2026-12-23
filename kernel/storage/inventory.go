// Package storage inventories the agent sandbox root (docs/sandbox-storage.md):
// per-project workspace and cache footprints, project trees and host health.
// Phase 1 is strictly read-only — nothing here deletes or mutates the
// filesystem; eviction arrives with phase 2 and must keep the event contract.
package storage

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// TopPath is a size-ranked path inside a project workspace, relative to the
// workspace root and at most TopDepth components deep.
type TopPath struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

// AreaUsage aggregates one storage area (workspace, cache or run scratch).
type AreaUsage struct {
	Bytes int64     `json:"bytes"`
	Files int64     `json:"files"`
	ModAt time.Time `json:"mod_at"` // latest file mtime seen; zero when empty
	// Truncated marks a walk that ran out of its budget (or was cut short by
	// ctx cancellation): Bytes/Files are a LOWER BOUND, never «empty». The
	// Storage tab must render «не посчитано» for such an area — a starved
	// scratch walk used to read as «скрайтча нет» while the disk held
	// gigabytes of run output.
	Truncated bool `json:"truncated,omitempty"`
	// Unreadable marks an area whose directory could not be read at all
	// (permissions, IO error). Zero bytes here mean «не прочитано», never
	// «пусто» — the distinction is what keeps a broken walk from posing as a
	// clean disk.
	Unreadable bool `json:"unreadable,omitempty"`
}

// RunScratch is one run-scoped scratch tree (<root>/scratch/<project>/<run>/)
// — disposable build/test output that outlives its run briefly for inspection.
type RunScratch struct {
	Run   string    `json:"run"`
	Bytes int64     `json:"bytes"`
	Files int64     `json:"files"`
	ModAt time.Time `json:"mod_at"`
}

// ProjectUsage is one project's footprint across both areas.
type ProjectUsage struct {
	Project     string
	Workspace   AreaUsage
	Cache       AreaUsage
	Scratch     AreaUsage
	ScratchRuns []RunScratch
	TopPaths    []TopPath
}

// DiskUsage is statfs-level information for one path.
type DiskUsage struct {
	TotalBytes uint64 `json:"total_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
}

// Inventory is a full read-only snapshot of the sandbox root.
type Inventory struct {
	GeneratedAt time.Time
	Root        string
	Disk        DiskUsage
	Projects    []ProjectUsage
	Truncated   bool // the walk hit its time budget; the numbers are partial
}

// WalkOptions bounds the inventory walk: TopDepth limits top-path bucketing,
// TopN caps the per-project top-path list, Budget bounds the total wall time.
type WalkOptions struct {
	TopDepth int
	TopN     int
	Budget   time.Duration
}

func (o WalkOptions) withDefaults() WalkOptions {
	if o.TopDepth <= 0 {
		o.TopDepth = 3
	}
	if o.TopN <= 0 {
		o.TopN = 5
	}
	if o.Budget <= 0 {
		o.Budget = 60 * time.Second
	}
	return o
}

// Per-area shares of WalkOptions.Budget. Every area kind gets its own slice
// because one shared deadline per project made the workspace walk eat
// everything: on the reference install omni's workspace (2.1M files) spent
// the whole minute, walkScratch then started with an expired deadline and the
// Storage tab reported run scratch as empty — while the disk held gigabytes
// of it. Scratch and cache are small by construction, so their shares are
// modest; whatever a phase does not use rolls into the next one, which keeps
// the workspace as complete as the budget allows in the normal case.
const (
	scratchBudgetShare = 6 // Budget/6 for run scratch
	cacheBudgetShare   = 6 // Budget/6 for the toolchain cache
)

// Snapshot walks <root>/projects/* and <root>/cache/* and aggregates sizes,
// file counts and latest mtimes per project. A missing or non-directory root
// is an error; missing areas simply yield no projects. The walk respects ctx
// cancellation and its time budget — exceeding either marks the affected area
// (and the inventory) Truncated instead of failing, so operators still get
// partial numbers.
//
// The walk runs in three phases — run scratch, then cache, then workspace —
// each with its own deadline. Scratch goes first because it is the area the
// operator is asking about when the disk fills up, and it is the cheapest to
// count: ordering it behind a multi-million-file workspace is what made it
// invisible.
func Snapshot(ctx context.Context, root string, opts WalkOptions) (*Inventory, error) {
	opts = opts.withDefaults()
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fs.ErrInvalid
	}
	inv := &Inventory{
		GeneratedAt: time.Now().UTC(),
		Root:        abs,
	}
	if inv.Disk, err = diskUsage(abs); err != nil {
		return nil, err
	}
	names := areaProjectNames(abs)
	usages := make([]ProjectUsage, len(names))
	for i, name := range names {
		usages[i] = ProjectUsage{Project: name}
	}

	// Budget split: scratch and cache take a fixed share each, the workspace
	// gets the rest. Every phase has its own deadline — see the comment on
	// scratchBudgetShare for the starvation this replaces.
	scratchSlice := opts.Budget / scratchBudgetShare
	cacheSlice := opts.Budget / cacheBudgetShare
	workspaceSlice := opts.Budget - scratchSlice - cacheSlice
	if workspaceSlice < 0 {
		workspaceSlice = 0
	}

	// Phase 1 — run scratch. Every project gets its own deadline out of the
	// phase slice: a shared one let the first project's trees hide the rest,
	// which is the same starvation the phase order fixes one level up.
	phaseStart := time.Now()
	scratchPerProject := perProjectBudget(scratchSlice, len(names))
	for i := range usages {
		u := &usages[i]
		u.Scratch, u.ScratchRuns = walkScratch(ctx, filepath.Join(abs, "scratch", u.Project), phaseStart.Add(scratchPerProject))
		if u.Scratch.Truncated {
			inv.Truncated = true
		}
	}

	// Phase 2 — toolchain cache, same per-project fairness.
	cacheSlice += unused(scratchSlice, time.Since(phaseStart))
	phaseStart = time.Now()
	cachePerProject := perProjectBudget(cacheSlice, len(names))
	for i := range usages {
		u := &usages[i]
		u.Cache = walkArea(ctx, filepath.Join(abs, "cache", u.Project), nil, 0, phaseStart.Add(cachePerProject))
		if u.Cache.Truncated {
			inv.Truncated = true
		}
	}

	// Phase 3 — workspace. One shared deadline across projects on purpose:
	// the workspace total is the headline number of the whole inventory and
	// must stay as complete as the remaining budget allows.
	workspaceSlice += unused(cacheSlice, time.Since(phaseStart))
	phaseStart = time.Now()
	workspaceDeadline := phaseStart.Add(workspaceSlice)
	for i := range usages {
		u := &usages[i]
		buckets := map[string]int64{}
		u.Workspace = walkArea(ctx, filepath.Join(abs, "projects", u.Project), buckets, opts.TopDepth, workspaceDeadline)
		if u.Workspace.Truncated {
			inv.Truncated = true
		}
		u.TopPaths = topPaths(buckets, opts.TopN)
	}

	inv.Projects = usages
	return inv, nil
}

// perProjectBudget splits a phase slice evenly across projects, never below
// zero and never so small that a walk gets no deadline at all — an empty
// inventory has no projects and therefore no walks.
func perProjectBudget(slice time.Duration, projects int) time.Duration {
	if projects <= 0 || slice <= 0 {
		return 0
	}
	return slice / time.Duration(projects)
}

// unused returns the part of a slice a phase did not spend, floored at zero:
// a phase that overran contributes nothing to the next one instead of
// borrowing against it.
func unused(slice, spent time.Duration) time.Duration {
	if spent >= slice {
		return 0
	}
	return slice - spent
}

// areaProjectNames unions the directory names under projects/ and cache/ —
// a project may have only one of the two areas on disk.
func areaProjectNames(root string) []string {
	seen := map[string]bool{}
	for _, area := range []string{"projects", "cache", "scratch"} {
		entries, err := os.ReadDir(filepath.Join(root, area))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				seen[e.Name()] = true
			}
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// walkArea aggregates one directory tree. When buckets is non-nil, every
// regular file also feeds the top-path buckets at each ancestor prefix up to
// topDepth components. Missing dir is a zero usage, not an error; an
// unreadable one is zero bytes WITH Unreadable set, so it can never be
// mistaken for an empty area.
//
// The deadline is sampled every 64 entries: a small tree is therefore always
// counted in full, even when the budget is already spent. That is deliberate
// — a two-file scratch tree must not come back «0 байт, не посчитано» just
// because a neighbouring area ran the clock out.
func walkArea(ctx context.Context, dir string, buckets map[string]int64, topDepth int, deadline time.Time) AreaUsage {
	var usage AreaUsage
	_, err := os.Stat(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			usage.Unreadable = true
		}
		return usage
	}
	checks := 0
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// Unreadable entries (permissions, races with cleanup) must not
			// fail the whole inventory — skip and keep counting the rest.
			return nil
		}
		if checks++; checks%64 == 0 {
			if ctx.Err() != nil || time.Now().After(deadline) {
				usage.Truncated = true
				return fs.SkipAll
			}
		}
		if d.IsDir() {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil || !info.Mode().IsRegular() {
			return nil
		}
		usage.Bytes += info.Size()
		usage.Files++
		if info.ModTime().After(usage.ModAt) {
			usage.ModAt = info.ModTime()
		}
		if buckets != nil {
			if rel, relErr := filepath.Rel(dir, path); relErr == nil {
				rel = filepath.ToSlash(rel)
				for depth := 1; depth <= topDepth; depth++ {
					prefix := prefixAt(rel, depth)
					if prefix == "" {
						break
					}
					buckets[prefix] += info.Size()
				}
			}
		}
		return nil
	})
	return usage
}

// scratchDeadlineCheckEvery is how many run directories walkScratch visits
// before it re-reads the clock — the same «small trees always count» rule as
// walkArea's 64-entry sampling, one level up: a project with a handful of
// run trees is counted in full no matter how spent the budget is.
const scratchDeadlineCheckEvery = 16

// walkScratch aggregates one project's run-scoped scratch trees
// (<root>/scratch/<project>/<run>/): a total plus a per-run breakdown (largest
// first), so the Storage overview shows which runs eat the disk. A missing dir
// is a zero usage; an unreadable one is zero WITH Unreadable set, never a
// silent «пусто». The walk honours ctx/deadline like walkArea, and either
// truncation propagates into the returned AreaUsage.
func walkScratch(ctx context.Context, dir string, deadline time.Time) (AreaUsage, []RunScratch) {
	var total AreaUsage
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			total.Unreadable = true
		}
		return total, nil
	}
	runs := make([]RunScratch, 0, len(entries))
	visited := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if visited++; visited%scratchDeadlineCheckEvery == 0 {
			if ctx.Err() != nil || time.Now().After(deadline) {
				total.Truncated = true
				break
			}
		}
		usage := walkArea(ctx, filepath.Join(dir, e.Name()), nil, 0, deadline)
		if usage.Truncated {
			total.Truncated = true
		}
		if usage.Files == 0 && usage.Bytes == 0 {
			continue
		}
		runs = append(runs, RunScratch{Run: e.Name(), Bytes: usage.Bytes, Files: usage.Files, ModAt: usage.ModAt})
		total.Bytes += usage.Bytes
		total.Files += usage.Files
		if usage.ModAt.After(total.ModAt) {
			total.ModAt = usage.ModAt
		}
	}
	sort.Slice(runs, func(i, j int) bool {
		if runs[i].Bytes != runs[j].Bytes {
			return runs[i].Bytes > runs[j].Bytes
		}
		return runs[i].Run < runs[j].Run
	})
	return total, runs
}

// prefixAt returns the first depth slash-separated components, or "" when the
// path has fewer components.
func prefixAt(rel string, depth int) string {
	if rel == "" {
		return ""
	}
	parts := strings.Split(rel, "/")
	if depth > len(parts) {
		return ""
	}
	return strings.Join(parts[:depth], "/")
}

// topPaths picks the largest buckets, skipping nested descendants of already
// selected entries so the list never overlaps (a child of a reported dir adds
// no information and crowds out other consumers of space).
func topPaths(buckets map[string]int64, topN int) []TopPath {
	type kv struct {
		path  string
		bytes int64
	}
	flat := make([]kv, 0, len(buckets))
	for p, b := range buckets {
		flat = append(flat, kv{p, b})
	}
	sort.Slice(flat, func(i, j int) bool {
		if flat[i].bytes != flat[j].bytes {
			return flat[i].bytes > flat[j].bytes
		}
		return flat[i].path < flat[j].path
	})
	var out []TopPath
	for _, item := range flat {
		if len(out) >= topN {
			break
		}
		nested := false
		for _, picked := range out {
			if strings.HasPrefix(item.path, picked.Path+"/") {
				nested = true
				break
			}
		}
		if nested {
			continue
		}
		out = append(out, TopPath{Path: item.path, Bytes: item.bytes})
	}
	return out
}
