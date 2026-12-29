package main

// Manual sweep, retention policies and the background sweeper
// (docs/sandbox-storage.md §5.3 «Ручная уборка», §5.5 события, §6 Sweeper) —
// phase 2 of the storage plan. The journal is the single source of truth
// about deletions: every removed path is a storage.evicted row (capped so a
// 10k-file sweep cannot flood it), every run and every background cycle ends
// in storage.swept, and quota breaches speak as storage.quota_exceeded. The
// sweeper itself is an idempotent background trim of the kernel — never a
// Temporal workflow — and it stays off until an operator flips
// policy.enabled, because automatic deletion is the dangerous half of this
// feature.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/storage"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

const (
	// storagePolicyKey is the workspace_setting row that holds the retention
	// policy as JSON — docs §3.3: policies are installation settings, not code.
	storagePolicyKey = "storage.policy"
	// storageEvictedEventCap bounds the journal per sweep: the first N
	// deletions are journaled individually and the rest are counted into the
	// storage.swept summary («первые 100 событий + итоговые»), so the
	// summary always carries the full totals even when the detail is capped.
	storageEvictedEventCap = 100
	// storageSweepPlanBudget and storageSweepMaxScanned bound every planning
	// walk (docs §11): wall clock plus entry count, so a pathological tree
	// truncates the plan instead of pinning the kernel. A truncated plan is
	// partial but honest — the sweep is idempotent, the next run continues.
	storageSweepPlanBudget = 10 * time.Minute
	storageSweepMaxScanned = 5_000_000
	// storagePolicyMaxHours caps every hours field: it keeps the
	// time.Duration cutoff math from overflowing and no sane retention
	// outlives a century. Zero stays legal in the policy («0 = выкл»), but
	// an explicit sweep request must name a positive age — "everything
	// older than now" is never an implicit default.
	storagePolicyMaxHours = 24 * 365 * 100
	// auditStorageSwept is the access-audit action of a real (non-dry) manual
	// sweep — docs §5.3: «Аудит + событие», docs §4: «ручная уборка — только
	// operator и только с аудитом».
	auditStorageSwept = "storage.swept"
)

// storageSweepStore is the settings/audit surface the sweep routes need.
// *workspace.Store satisfies it; the interface keeps the handlers testable
// without a database, the same pattern as sandboxProfileStore.
type storageSweepStore interface {
	GetSetting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value string) error
	RecordAccessAudit(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error
}

// storagePolicy is the retention policy (docs/sandbox-storage.md §3.3).
// Enabled gates only the background sweeper — manual sweeps are an explicit
// operator action and never consult it. CacheTTLHours and WorkspaceStaleHours
// are the age thresholds; zero disables that area's automatic cleaning, and
// QuotaBytes zero means no quota events.
type storagePolicy struct {
	Enabled             bool `json:"enabled"`
	CacheTTLHours       int  `json:"cache_ttl_hours"`
	WorkspaceStaleHours int  `json:"workspace_stale_hours"`
	ScratchTTLHours     int  `json:"scratch_ttl_hours"`
	// WorkspaceArtifactTTLHours is the retention of REGENERABLE build output
	// inside a project workspace (node_modules, bin, obj, TestResults, target,
	// toolchain caches) plus aborted git repack files. It ages the artifact
	// directory itself, not the working tree around it — see
	// kernel/storage/hygiene.go for why that distinction is the whole point.
	// Zero (the default) disables it, like every other area except run scratch.
	WorkspaceArtifactTTLHours int `json:"workspace_artifact_ttl_hours"`
	// WorkspaceWorktreeTTLHours is the retention of stale agent-created git
	// WORKTREES inside a project workspace — whole checkouts with a `.git`
	// file, the shape `git worktree add` produces (superapp-90520,
	// bug90520/wt-fix). Full clones (.git directory — including the checkout a
	// human created) are unreachable by construction; the age is the worktree
	// tree's own newest mtime. Zero (the default) disables it — deleting
	// uncommitted work in aged checkouts is a policy an operator must opt
	// into. See kernel/storage/worktrees.go.
	WorkspaceWorktreeTTLHours int `json:"workspace_worktree_ttl_hours"`
	// DockerContainerTTLHours ages FINISHED temporality-sandbox-* containers:
	// a container whose writable layer was last useful when its run ended. The
	// sweeper removes only state==exited entries past this age and never a
	// running one. Zero (the default) disables it.
	DockerContainerTTLHours int `json:"docker_container_ttl_hours"`
	// DockerBuildCacheHours is the build cache keep-duration handed to
	// `docker builder prune`. Zero (the default) disables it.
	DockerBuildCacheHours int   `json:"docker_build_cache_hours"`
	QuotaBytes            int64 `json:"quota_bytes"`
}

// defaultStoragePolicy is what GET answers before any record exists: auto-
// deletion off, cache retention at the documented 7 days (§3.3), workspace
// cleaning and quota off. The conservative defaults mean an installation
// that never opened the Storage page can never lose a file to the sweeper.
func defaultStoragePolicy() storagePolicy {
	return storagePolicy{
		Enabled:                   false,
		CacheTTLHours:             168,
		WorkspaceStaleHours:       0,
		ScratchTTLHours:           defaultScratchTTLHours(),
		WorkspaceArtifactTTLHours: 0,
		WorkspaceWorktreeTTLHours: 0,
		DockerContainerTTLHours:   0,
		DockerBuildCacheHours:     0,
		QuotaBytes:                0,
	}
}

// defaultScratchTTLHours resolves the run-scratch retention when the policy
// row leaves it unset: the legacy TEMPORALITY_TEAM_SCRATCH_TTL env (a Go
// duration) still wins for existing deployments, else the documented 3-day
// default (docs/sandbox-storage.md — scratch outlives its run briefly for
// inspection, then goes).
func defaultScratchTTLHours() int {
	if raw := strings.TrimSpace(os.Getenv("TEMPORALITY_TEAM_SCRATCH_TTL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return int(d / time.Hour)
		}
	}
	return 72 // 3 days
}

// loadStoragePolicy reads the policy row; a missing or empty row is the
// default, a corrupt row is an error — callers must not delete files under a
// policy they could not parse (the sweeper skips the cycle, GET answers 500
// so the operator sees the damage and can PUT over it).
func loadStoragePolicy(ctx context.Context, ws storageSweepStore) (storagePolicy, error) {
	raw, err := ws.GetSetting(ctx, storagePolicyKey)
	if errors.Is(err, workspace.ErrNotFound) {
		return defaultStoragePolicy(), nil
	}
	if err != nil {
		return storagePolicy{}, err
	}
	if strings.TrimSpace(raw) == "" {
		return defaultStoragePolicy(), nil
	}
	var policy storagePolicy
	if err := json.Unmarshal([]byte(raw), &policy); err != nil {
		return storagePolicy{}, fmt.Errorf("decode %s: %w", storagePolicyKey, err)
	}
	return policy, nil
}

// policyAgeFor maps an area onto its retention field: the toolchain cache
// ages by CacheTTLHours, the workspace by WorkspaceStaleHours (0 = выкл),
// run-scoped scratch by ScratchTTLHours and regenerable build output by
// WorkspaceArtifactTTLHours.
func policyAgeFor(policy storagePolicy, area string) int {
	switch area {
	case storage.AreaCache:
		return policy.CacheTTLHours
	case storage.AreaArtifacts:
		return policy.WorkspaceArtifactTTLHours
	case storage.AreaWorktrees:
		return policy.WorkspaceWorktreeTTLHours
	case storage.AreaScratch:
		// 0/unset = use the default (env/3-day), not disabled — run scratch is
		// always swept (docs/sandbox-storage.md). Resolved here, not at load, so a
		// stored policy round-trips verbatim.
		if policy.ScratchTTLHours > 0 {
			return policy.ScratchTTLHours
		}
		return defaultScratchTTLHours()
	default:
		return policy.WorkspaceStaleHours
	}
}

// storageSweepRequest is the POST .../sweep body. OlderThanHours is a
// pointer so "absent" (use the per-area policy default) stays distinct from
// an explicit 0 (rejected — see storagePolicyMaxHours).
type storageSweepRequest struct {
	DryRun         bool     `json:"dry_run"`
	Areas          []string `json:"areas"`
	OlderThanHours *int     `json:"older_than_hours"`
	Paths          []string `json:"paths"`
}

// storageSweepPlanEntry is one row of the dry-run plan. Path is relative to
// the sandbox root ("cache/<project>/…", "projects/<project>/…") so cache
// and workspace rows never collide in one list and the journal can reuse the
// same rendering; the request's paths stay area-relative like the file
// routes' ?path=.
type storageSweepPlanEntry struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

// storageSweepResponse is the contract the Storage page renders. Plan is a
// pointer so dry runs always carry a list (even an empty one) while real
// runs omit the key entirely — «plan только при dry_run». Async marks a real
// run whose deletion continues in the background: removed/freed_bytes then
// carry the plan totals («к удалению»), and the storage.swept event reports
// the actual outcome once the goroutine finishes. Truncated means the
// planning walk hit its budget — the plan (and so the deletion) covers only
// part of the tree; running the sweep again continues.
type storageSweepResponse struct {
	Removed    int                      `json:"removed"`
	FreedBytes int64                    `json:"freed_bytes"`
	Plan       *[]storageSweepPlanEntry `json:"plan,omitempty"`
	DryRun     bool                     `json:"dry_run"`
	Async      bool                     `json:"async,omitempty"`
	Truncated  bool                     `json:"truncated,omitempty"`
}

// storageSweepHTTPPlanBudget is the planning ceiling for the HTTP sweep
// endpoint: the answer travels through nginx (~60s read timeout), so the
// walk must finish well inside that window. A truncated plan is partial
// but honest (docs §11) and the sweep is idempotent — the next run
// continues where the budget stopped this one. The background cycle keeps
// the full storageSweepPlanBudget; it answers to no proxy. A var, not a
// const, so tests can shrink it to force truncation deterministically.
var storageSweepHTTPPlanBudget = 30 * time.Second

// storageSweepAsyncWG tracks manual sweeps still deleting in the background
// after their HTTP answer has left. The kernel can restart mid-sweep: the
// journal shows what actually went, the sweep is idempotent, and the
// operator simply runs it again. Tests wait on the group instead of polling
// the filesystem.
var storageSweepAsyncWG sync.WaitGroup

// storageSweepTarget is one planned removal: the absolute host path the
// executor unlinks and the root-relative path plans and events report.
type storageSweepTarget struct {
	Abs   string
	Path  string
	Bytes int64
}

// storageSweepExecuteMu serializes real executions. Two overlapping sweeps
// would double-count bytes and journal the same paths twice — RemoveAll on a
// vanished path still succeeds, so the Lstat guard inside the executor is
// only honest when executions do not interleave. Dry runs take no lock: they
// delete nothing and a stale plan costs nothing.
var storageSweepExecuteMu sync.Mutex

// storageEventSeq disambiguates event ids within one nanosecond: a sweep can
// emit a hundred evicted rows back to back and the journal keys on the id.
var storageEventSeq atomic.Uint64

// emitStorageEvent is the shared journal write for all three sweep event
// types, shaped like emitStorageSnapshotEvent (storageapi.go).
func emitStorageEvent(ctx context.Context, events sandboxProfileOutbox, idPrefix, eventType string, pc observation.Context, data map[string]any) {
	if events == nil {
		return
	}
	item := observation.Event{
		Schema:     observation.Schema,
		EventID:    fmt.Sprintf("%s/%d/%d", idPrefix, time.Now().UnixNano(), storageEventSeq.Add(1)),
		OccurredAt: time.Now().UTC(),
		Source:     observation.Source{ID: "workspace", Integration: "agent-kernel", Version: "1"},
		Context:    pc,
		Type:       eventType,
		Data:       data,
	}
	if err := events.Enqueue(ctx, item); err != nil {
		slog.Warn("emit storage event", "type", eventType, "error", err)
	}
}

func emitStorageEvictedEvent(ctx context.Context, events sandboxProfileOutbox, pc observation.Context, data map[string]any) {
	emitStorageEvent(ctx, events, "storage/evicted", "storage.evicted", pc, data)
}

func emitStorageSweptEvent(ctx context.Context, events sandboxProfileOutbox, pc observation.Context, data map[string]any) {
	emitStorageEvent(ctx, events, "storage/swept", "storage.swept", pc, data)
}

func emitStorageQuotaExceededEvent(ctx context.Context, events sandboxProfileOutbox, pc observation.Context, data map[string]any) {
	emitStorageEvent(ctx, events, "storage/quota-exceeded", "storage.quota_exceeded", pc, data)
}

// storageEviction names the policy context one deletion ran under.
type storageEviction struct {
	project string
	area    string
	policy  string // "manual" | "cache_ttl_hours" | "workspace_stale_hours"
	hours   int    // age threshold used (0 in selective mode)
}

// storageEvictionJournal caps storage.evicted per execution: the first
// storageEvictedEventCap deletions are journaled one by one, the rest only
// increment suppressed, which the storage.swept summary reports next to the
// logged count so no sweep silently loses its tail.
type storageEvictionJournal struct {
	events     sandboxProfileOutbox
	trigger    string // "manual" | "background"
	actor      observation.Actor
	logged     int
	suppressed int
}

func (j *storageEvictionJournal) record(ctx context.Context, ev storageEviction, targetPath string, bytes int64) {
	if j.events == nil {
		return
	}
	if j.logged >= storageEvictedEventCap {
		j.suppressed++
		return
	}
	emitStorageEvictedEvent(ctx, j.events, observation.Context{Project: ev.project, Actor: j.actor}, map[string]any{
		"project":          ev.project,
		"area":             ev.area,
		"path":             targetPath,
		"bytes":            bytes,
		"policy":           ev.policy,
		"trigger":          j.trigger,
		"older_than_hours": ev.hours,
	})
	j.logged++
}

// storageSweepRun is the policy context one execution runs under: which
// retention rule authorizes the deletions and where their events go.
type storageSweepRun struct {
	policy  string
	hours   int
	journal *storageEvictionJournal
}

// sweepWalkState bounds one planning walk: wall clock, entry count and the
// caller's context (docs §11). exceeded() flips and remembers truncated, so
// every nested loop unwinds on the same condition instead of re-checking
// three fields.
type sweepWalkState struct {
	ctx       context.Context
	deadline  time.Time
	scanned   int
	truncated bool
}

func (s *sweepWalkState) exceeded() bool {
	if s.truncated {
		return true
	}
	if s.ctx.Err() != nil || time.Now().After(s.deadline) || s.scanned >= storageSweepMaxScanned {
		s.truncated = true
		return true
	}
	return false
}

// sweepDisplayPath renders a target for plans and journal rows: relative to
// the sandbox root, so "cache/alpha/x" and "projects/alpha/x" never collide
// and the journal stays host-independent. Scratch and artifacts are both
// rooted in the project workspace area, but their rows carry the area name so
// an operator reading the journal can tell a swept run tree from a swept
// node_modules.
func sweepDisplayPath(area, project, rel string) string {
	areaRoot := "projects"
	switch area {
	case storage.AreaCache:
		areaRoot = "cache"
	case storage.AreaScratch:
		return path.Join("scratch", project, rel)
	}
	return path.Join(areaRoot, project, rel)
}

// activeSandboxMountPaths lists host paths bind-mounted into running sandbox
// containers — the guard that keeps the hygiene sweep from deleting build
// output an agent is compiling right now. The binary comes from the same
// resolver the health widget uses; any failure means «no extra protection»,
// never «delete more».
func activeSandboxMountPaths(ctx context.Context) []string {
	return storage.ActiveSandboxMountPaths(ctx, sandboxDockerBinary())
}

// storageSweepSkipFor returns the age-mode protection predicate for an area:
// uploads/ and inbox/ are the user's files and .git is never touched
// (docs §3.3), everything else in the workspace becomes fair game once past
// the cutoff. A protected entry also blocks collapsing any ancestor —
// RemoveAll on a stale parent would take the protected child with it — so
// the planner propagates "protected" upward and keeps such directories as
// walk-throughs instead of deletion units.
func storageSweepSkipFor(area string) func(rel string, isDir bool) bool {
	return func(rel string, isDir bool) bool {
		if isDir && path.Base(rel) == ".git" {
			return true
		}
		if area == storage.AreaWorkspace && !strings.Contains(rel, "/") && (rel == "uploads" || rel == "inbox") {
			return true
		}
		return false
	}
}

// planArtifactTargets plans regenerable build output in a project's workspace
// (docs/sandbox-storage.md §3.4): whole node_modules/bin/obj/… directories and
// aborted git repack files, each one deletion unit. The age signal is the
// artifact tree's own newest mtime and anything inside a workspace a live
// sandbox has mounted is skipped — both decisions live in
// storage.PlanWorkspaceArtifacts so the manual sweep and the hourly sweeper
// cannot disagree about what is safe to delete.
func planArtifactTargets(ctx context.Context, root, project string, cutoff time.Time, state *sweepWalkState, budget time.Duration, protected []string) ([]storageSweepTarget, error) {
	base, err := storage.ArtifactBase(root, project)
	if err != nil {
		return nil, err
	}
	plan := storage.PlanWorkspaceArtifacts(ctx, base, storage.ArtifactOptions{
		Cutoff:     cutoff,
		MaxScanned: storageSweepMaxScanned,
		Budget:     budget,
		Protected:  protected,
	})
	state.scanned += plan.Scanned
	if plan.Truncated {
		state.truncated = true
	}
	if plan.Unreadable > 0 {
		slog.Warn("workspace hygiene: unreadable directories", "project", project, "count", plan.Unreadable)
	}
	targets := make([]storageSweepTarget, 0, len(plan.Candidates))
	for _, candidate := range plan.Candidates {
		targets = append(targets, storageSweepTarget{
			Abs:   candidate.Abs,
			Path:  storage.ArtifactDisplayPath(project, candidate.Path),
			Bytes: candidate.Bytes,
		})
	}
	slog.Info("workspace hygiene planned", "project", project, "candidates", len(targets),
		"bytes", plan.TotalBytes, "kept_fresh", plan.KeptFresh, "kept_busy", plan.KeptBusy, "truncated", plan.Truncated)
	return targets, nil
}

// planWorktreeTargets plans stale agent-created git worktrees in a project's
// workspace (docs/sandbox-storage.md §3.5): whole `.git`-file checkouts past
// the cutoff, one RemoveAll each. The structural rules live in
// storage.PlanStaleWorktrees so the manual sweep and the hourly sweeper cannot
// disagree about what is safe to delete. The plan runs on its own budget — a
// workspace area whose full-tree walk already burnt the shared deadline must
// not silently disable this one, because on a task-clone-heavy workspace the
// worktrees ARE the disk.
func planWorktreeTargets(ctx context.Context, root, project string, cutoff time.Time, state *sweepWalkState, budget time.Duration, protected []string) ([]storageSweepTarget, error) {
	base, err := storage.WorktreeBase(root, project)
	if err != nil {
		return nil, err
	}
	plan := storage.PlanStaleWorktrees(ctx, base, storage.WorktreeOptions{
		Cutoff:     cutoff,
		MaxScanned: storageSweepMaxScanned,
		Budget:     budget,
		Protected:  protected,
	})
	state.scanned += plan.Scanned
	if plan.Truncated {
		state.truncated = true
	}
	if plan.Unreadable > 0 {
		slog.Warn("worktree hygiene: unreadable directories", "project", project, "count", plan.Unreadable)
	}
	targets := make([]storageSweepTarget, 0, len(plan.Candidates))
	for _, candidate := range plan.Candidates {
		targets = append(targets, storageSweepTarget{
			Abs:   candidate.Abs,
			Path:  storage.WorktreeDisplayPath(project, candidate.Path),
			Bytes: candidate.Bytes,
		})
	}
	slog.Info("worktree hygiene planned", "project", project, "candidates", len(targets),
		"bytes", plan.TotalBytes, "kept_fresh", plan.KeptFresh, "kept_busy", plan.KeptBusy,
		"kept_checkout", plan.KeptCheckout, "truncated", plan.Truncated)
	return targets, nil
}

// planAgeTargets walks the area and selects what is older than cutoff: a
// file joins when its own mtime is past, a directory collapses into a single
// target when everything inside it (newest mtime wins, directory mtimes
// included) is past — so a cold toolchain cache plans as one RemoveAll
// instead of 50k files, while a mixed directory yields only its stale
// children. Symlinks and special entries are never selected and they block
// collapsing their ancestors: age mode deletes regular files and
// directories only (docs §4), and RemoveAll on a collapsed parent would
// take the unselectable entry with it. The same blocking applies to the
// skip-protected paths (uploads/, inbox/, .git/). A missing area (the
// project never ran) plans nothing; an unreadable area root fails the walk.
func planAgeTargets(project, area, base string, cutoff time.Time, skip func(rel string, isDir bool) bool, state *sweepWalkState) ([]storageSweepTarget, error) {
	var walk func(dir, rel string) (bytes int64, newest time.Time, targets []storageSweepTarget, blocked bool, err error)
	walk = func(dir, rel string) (int64, time.Time, []storageSweepTarget, bool, error) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				return 0, time.Time{}, nil, false, nil
			}
			if rel == "" {
				return 0, time.Time{}, nil, false, err // the area root must be readable
			}
			slog.Warn("storage sweep read dir failed", "dir", rel, "error", err)
			return 0, time.Time{}, nil, false, nil
		}
		var (
			total   int64
			newest  time.Time
			targets []storageSweepTarget
			blocked bool
		)
		for _, entry := range entries {
			if state.exceeded() {
				break
			}
			state.scanned++
			childRel := path.Join(rel, entry.Name())
			if skip(childRel, entry.IsDir()) {
				blocked = true // user data in this subtree: ancestors may not collapse through it
				continue
			}
			abs := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				info, infoErr := entry.Info()
				if infoErr != nil {
					continue
				}
				subBytes, subNewest, subTargets, subBlocked, walkErr := walk(abs, childRel)
				if walkErr != nil {
					return 0, time.Time{}, nil, false, walkErr
				}
				total += subBytes
				childNewest := subNewest
				if info.ModTime().After(childNewest) {
					childNewest = info.ModTime()
				}
				if childNewest.After(newest) {
					newest = childNewest
				}
				blocked = blocked || subBlocked
				if childNewest.Before(cutoff) && !subBlocked {
					// Wholly stale and clean subtree: one target for the directory.
					targets = append(targets, storageSweepTarget{
						Abs:   abs,
						Path:  sweepDisplayPath(area, project, childRel),
						Bytes: subBytes,
					})
					continue
				}
				targets = append(targets, subTargets...)
				continue
			}
			info, infoErr := entry.Info()
			if infoErr != nil {
				continue
			}
			if !info.Mode().IsRegular() {
				// Symlinks, sockets, devices: age mode never deletes them, and
				// a collapsed parent would — so keep the ancestors walk-through.
				blocked = true
				continue
			}
			total += info.Size()
			if info.ModTime().After(newest) {
				newest = info.ModTime()
			}
			if info.ModTime().Before(cutoff) {
				targets = append(targets, storageSweepTarget{
					Abs:   abs,
					Path:  sweepDisplayPath(area, project, childRel),
					Bytes: info.Size(),
				})
			}
		}
		return total, newest, targets, blocked, nil
	}
	// The area root's own blocked flag is discarded: the root is never a
	// target, so a protected top-level entry only means "skip it", which the
	// loop above already did.
	_, _, targets, _, err := walk(base, "")
	if err != nil {
		return nil, err
	}
	return targets, nil
}

// measureDir sums the regular-file bytes under abs for an explicit path
// selection. WalkDir does not follow symlinks, so a link inside the chosen
// directory contributes nothing here — RemoveAll will unlink it without
// touching its target, and freed_bytes stays an honest count of file data.
func measureDir(abs string, state *sweepWalkState) int64 {
	var total int64
	_ = filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // vanished mid-measure: count what is there
		}
		if state.exceeded() {
			return fs.SkipAll
		}
		state.scanned++
		if d.IsDir() {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil || !info.Mode().IsRegular() {
			return nil // vanished, or a symlink/special entry: not file data
		}
		total += info.Size()
		return nil
	})
	return total
}

// planPathTargets resolves the operator's explicit selection: each path is
// anchored in each requested area under the same guard as the file routes
// (storage.ResolveAreaPath does Clean + escape refusal, and the strict
// prefix check below keeps the target under <root>/projects/<id>/ or
// <root>/cache/<id>/ — never the area root itself). Missing targets are
// skipped so a re-run after a partial sweep stays idempotent; a malformed
// or escaping path fails the whole request — that is a client bug worth a
// 400, not a silent skip. Explicit paths bypass the age-mode skip list:
// uploads/ and .git/ are visible in the tree, and naming one is the
// operator's audited intent.
func planPathTargets(root, project, area, base string, paths []string, state *sweepWalkState) ([]storageSweepTarget, error) {
	var targets []storageSweepTarget
	seen := make(map[string]bool, len(paths))
	for _, raw := range paths {
		if state.exceeded() {
			break
		}
		abs, err := storage.ResolveAreaPath(root, project, area, raw)
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(abs, base+string(filepath.Separator)) {
			return nil, fmt.Errorf("path %q addresses the area root; sweep only what is under it", raw)
		}
		if seen[abs] {
			continue
		}
		seen[abs] = true
		info, err := os.Lstat(abs)
		if err != nil {
			if os.IsNotExist(err) {
				slog.Debug("storage sweep path missing, skipping", "area", area, "path", raw)
				continue
			}
			slog.Warn("storage sweep stat failed", "area", area, "path", raw, "error", err)
			continue
		}
		var bytes int64
		if info.IsDir() {
			bytes = measureDir(abs, state)
		} else {
			bytes = info.Size()
		}
		rel := path.Clean(filepath.ToSlash(raw))
		targets = append(targets, storageSweepTarget{
			Abs:   abs,
			Path:  sweepDisplayPath(area, project, rel),
			Bytes: bytes,
		})
	}
	return targets, nil
}

// executeStorageSweep removes the planned targets and journals each success
// through the capped journal. The Lstat guard keeps overlapping runs honest:
// a target another sweep already took is skipped, not counted and not
// journaled, because RemoveAll on a missing path would otherwise report a
// deletion that freed nothing. Removal goes through storage.RemoveTreeWritable
// so a target the sandbox user cannot unlink (a mode-0555 Go module cache
// under scratch was the live case) is made removable instead of failing on
// every run while the operator sees «освобождено 0 байт».
func executeStorageSweep(ctx context.Context, project, area string, run *storageSweepRun, targets []storageSweepTarget) (removed int, freed int64) {
	storageSweepExecuteMu.Lock()
	defer storageSweepExecuteMu.Unlock()
	for _, target := range targets {
		if _, err := os.Lstat(target.Abs); err != nil {
			if os.IsNotExist(err) {
				slog.Debug("storage sweep target already gone", "path", target.Path)
				continue
			}
			slog.Warn("storage sweep stat failed", "path", target.Path, "error", err)
			continue
		}
		if err := storage.RemoveTreeWritable(target.Abs); err != nil {
			slog.Warn("storage sweep remove failed", "path", target.Path, "error", err)
			continue
		}
		removed++
		freed += target.Bytes
		run.journal.record(ctx, storageEviction{project: project, area: area, policy: run.policy, hours: run.hours}, target.Path, target.Bytes)
		slog.Debug("storage sweep removed", "path", target.Path, "bytes", target.Bytes)
	}
	return removed, freed
}

// registerStorageSweep mounts the phase-2 sweep surface under the same
// /v1/workspace/storage prefix as the inventory and file routes: the
// per-project manual sweep (operator, audited) and the installation-wide
// retention policy (GET reader, PUT writer).
// planScratchTargets lists a project's stale run-scoped scratch trees
// (<root>/scratch/<project>/<run>/) — whole run dirs whose newest change is
// older than cutoff. Unlike the persistent areas (per-file age), scratch is
// disposable per run, so the unit of cleanup is the run tree.
func planScratchTargets(root, project string, cutoff time.Time, state *sweepWalkState) ([]storageSweepTarget, error) {
	dir := filepath.Join(root, "scratch", project)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var targets []storageSweepTarget
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if state.exceeded() {
			break
		}
		state.scanned++
		info, ierr := e.Info()
		if ierr != nil || info.ModTime().After(cutoff) {
			continue // fresh run tree stays for post-run inspection
		}
		abs := filepath.Join(dir, e.Name())
		targets = append(targets, storageSweepTarget{Abs: abs, Path: "scratch/" + e.Name(), Bytes: storage.DirSize(abs)})
	}
	return targets, nil
}

// planScratchPathTargets resolves an explicit selection to run scratch trees.
// Only single run-directory names are accepted — anything that could escape
// scratch/<project>/ is ignored (mirrors planPathTargets' path safety).
func planScratchPathTargets(root, project string, paths []string, state *sweepWalkState) ([]storageSweepTarget, error) {
	dir := filepath.Join(root, "scratch", project)
	var targets []storageSweepTarget
	seen := make(map[string]bool, len(paths))
	for _, raw := range paths {
		if state.exceeded() {
			break
		}
		name := strings.TrimPrefix(strings.TrimPrefix(filepath.ToSlash(raw), "scratch/"), "/")
		name = path.Clean(name)
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
			continue
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		abs := filepath.Join(dir, name)
		if info, err := os.Stat(abs); err != nil || !info.IsDir() {
			continue
		}
		state.scanned++
		targets = append(targets, storageSweepTarget{Abs: abs, Path: "scratch/" + name, Bytes: storage.DirSize(abs)})
	}
	return targets, nil
}

func registerStorageSweep(mux *http.ServeMux, gate *controlplane.Gate, visibleProjects func(*http.Request) (map[string][]string, error), root string, ws storageSweepStore, events sandboxProfileOutbox) {
	mux.HandleFunc("POST /v1/workspace/storage/projects/{projectID}/sweep", func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		if root == "" {
			writeError(w, 503, errors.New("storage sweep requires KERNEL_SANDBOX_ROOT to be configured"))
			return
		}
		if ws == nil {
			writeError(w, 503, errors.New("storage sweep requires the workspace store"))
			return
		}
		if events == nil {
			// The journal is the single source of truth about deletions
			// (docs §4): without an outbox every storage.evicted row would
			// be silently lost, so refuse to delete instead.
			writeError(w, 503, errors.New("storage sweep requires the event journal"))
			return
		}
		project := r.PathValue("projectID")
		if err := storage.ValidProjectID(project); err != nil {
			writeError(w, 400, err)
			return
		}
		// The file-route guard ladder, one role higher: a sweep deletes more
		// than a single file, so operator + project scope, then visibility —
		// invisible and unknown projects answer the same 404.
		if !gate.Allow(w, r, controlplane.RoleOperator, project) {
			return
		}
		if visibleProjects != nil {
			visible, err := visibleProjects(r)
			if err != nil {
				writeError(w, 500, err)
				return
			}
			if _, known := visible[project]; !known {
				writeError(w, 404, fmt.Errorf("project %q not found", project))
				return
			}
		}
		var req storageSweepRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeError(w, 400, err)
			return
		}
		if len(req.Areas) == 0 {
			writeError(w, 422, errors.New("areas is required (cache, workspace or both)"))
			return
		}
		areas := make([]string, 0, len(req.Areas))
		seenArea := make(map[string]bool, len(req.Areas))
		for _, area := range req.Areas {
			if err := storage.ValidSweepArea(area); err != nil {
				writeError(w, 400, err)
				return
			}
			if !seenArea[area] {
				seenArea[area] = true
				areas = append(areas, area)
			}
		}
		if req.OlderThanHours != nil && (*req.OlderThanHours < 1 || *req.OlderThanHours > storagePolicyMaxHours) {
			writeError(w, 422, fmt.Errorf("older_than_hours must be between 1 and %d", storagePolicyMaxHours))
			return
		}
		mode := "age"
		if len(req.Paths) > 0 {
			// Explicit selection: only the named paths go, age is not
			// consulted (docs §5.3 contract for the multi-select UI).
			mode = "selective"
		}
		// The policy is needed only for age mode without an explicit age —
		// a corrupt row then fails the request instead of guessing.
		var policy storagePolicy
		if mode == "age" && req.OlderThanHours == nil {
			loaded, err := loadStoragePolicy(r.Context(), ws)
			if err != nil {
				writeError(w, 500, err)
				return
			}
			policy = loaded
		}
		journal := &storageEvictionJournal{
			events:  events,
			trigger: "manual",
			actor:   actorFromRequest(r),
		}
		state := &sweepWalkState{ctx: r.Context(), deadline: time.Now().Add(storageSweepHTTPPlanBudget)}
		type areaPlan struct {
			area    string
			hours   int
			targets []storageSweepTarget
		}
		plans := make([]areaPlan, 0, len(areas))
		for _, area := range req.Areas {
			plan := areaPlan{area: area}
			var targets []storageSweepTarget
			switch area {
			case storage.AreaScratch:
				// Run-scoped scratch is planned per run tree (<root>/scratch/
				// <project>/<run>/), not per file like the persistent areas.
				if mode == "selective" {
					t, perr := planScratchPathTargets(root, project, req.Paths, state)
					if perr != nil {
						writeError(w, 400, perr)
						return
					}
					targets = t
				} else {
					if req.OlderThanHours != nil {
						plan.hours = *req.OlderThanHours
					} else {
						plan.hours = policyAgeFor(policy, area)
					}
					if plan.hours < 1 {
						slog.Info("storage sweep area skipped: retention disabled in policy", "project", project, "area", area)
						continue
					}
					cutoff := time.Now().Add(-time.Duration(plan.hours) * time.Hour)
					t, perr := planScratchTargets(root, project, cutoff, state)
					if perr != nil {
						writeError(w, 500, perr)
						return
					}
					targets = t
				}
			case storage.AreaArtifacts:
				// Regenerable build output: planned by name allowlist and aged
				// by the artifact tree's own newest mtime. An explicit path
				// selection is refused here on purpose — naming one node_modules
				// by hand is already possible through area=workspace, and the
				// value of this area is that it can be run unattended without
				// anyone having to enumerate build directories.
				if mode == "selective" {
					writeError(w, 400, fmt.Errorf("the %s area is swept by age only; name an explicit path under area=workspace instead", storage.AreaArtifacts))
					return
				}
				if req.OlderThanHours != nil {
					plan.hours = *req.OlderThanHours
				} else {
					plan.hours = policyAgeFor(policy, area)
				}
				if plan.hours < 1 {
					slog.Info("storage sweep area skipped: retention disabled in policy", "project", project, "area", area)
					continue
				}
				cutoff := time.Now().Add(-time.Duration(plan.hours) * time.Hour)
				t, perr := planArtifactTargets(r.Context(), root, project, cutoff, state, storageSweepHTTPPlanBudget, activeSandboxMountPaths(r.Context()))
				if perr != nil {
					writeError(w, 500, perr)
					return
				}
				targets = t
			case storage.AreaWorktrees:
				// Stale agent-created worktrees: same shape as the artifacts
				// area — structural allowlist, age-only, no explicit paths
				// (naming one by hand is already possible through
				// area=workspace, and the value of this area is that it can run
				// unattended without anyone enumerating task clones).
				if mode == "selective" {
					writeError(w, 400, fmt.Errorf("the %s area is swept by age only; name an explicit path under area=workspace instead", storage.AreaWorktrees))
					return
				}
				if req.OlderThanHours != nil {
					plan.hours = *req.OlderThanHours
				} else {
					plan.hours = policyAgeFor(policy, area)
				}
				if plan.hours < 1 {
					slog.Info("storage sweep area skipped: retention disabled in policy", "project", project, "area", area)
					continue
				}
				cutoff := time.Now().Add(-time.Duration(plan.hours) * time.Hour)
				t, perr := planWorktreeTargets(r.Context(), root, project, cutoff, state, storageSweepHTTPPlanBudget, activeSandboxMountPaths(r.Context()))
				if perr != nil {
					writeError(w, 500, perr)
					return
				}
				targets = t
			default:
				base, berr := storage.ResolveAreaPath(root, project, area, "")
				if berr != nil {
					writeError(w, 500, berr)
					return
				}
				if mode == "selective" {
					t, perr := planPathTargets(root, project, area, base, req.Paths, state)
					if perr != nil {
						writeError(w, 400, perr)
						return
					}
					targets = t
				} else {
					if req.OlderThanHours != nil {
						plan.hours = *req.OlderThanHours
					} else {
						plan.hours = policyAgeFor(policy, area)
					}
					if plan.hours < 1 {
						// 0 = выкл: the policy has no retention for this area,
						// and "everything older than now" is never implicit.
						slog.Info("storage sweep area skipped: retention disabled in policy", "project", project, "area", area)
						continue
					}
					cutoff := time.Now().Add(-time.Duration(plan.hours) * time.Hour)
					t, perr := planAgeTargets(project, area, base, cutoff, storageSweepSkipFor(area), state)
					if perr != nil {
						writeError(w, 500, perr)
						return
					}
					targets = t
				}
			}
			plan.targets = targets
			sort.Slice(plan.targets, func(i, j int) bool { return plan.targets[i].Path < plan.targets[j].Path })
			slog.Info("storage sweep planned", "project", project, "area", area, "mode", mode, "older_than_hours", plan.hours, "targets", len(plan.targets))
			plans = append(plans, plan)
		}
		if state.truncated {
			slog.Warn("storage sweep plan truncated by budget", "project", project, "scanned", state.scanned)
		}
		sweptData := func(dryRun bool, removed int, freed int64) map[string]any {
			return map[string]any{
				"trigger":            "manual",
				"project":            project,
				"areas":              areas,
				"mode":               mode,
				"dry_run":            dryRun,
				"removed":            removed,
				"freed_bytes":        freed,
				"duration_ms":        time.Since(started).Milliseconds(),
				"evicted_logged":     journal.logged,
				"evicted_suppressed": journal.suppressed,
				"truncated":          state.truncated,
			}
		}
		if req.DryRun {
			// The plan IS the answer: what would go, how much it frees.
			// No lock, no deletions, no evicted rows — but the run still
			// leaves a swept summary so dry runs are observable too.
			removed := 0
			var freed int64
			entries := make([]storageSweepPlanEntry, 0)
			for _, plan := range plans {
				for _, target := range plan.targets {
					removed++
					freed += target.Bytes
					entries = append(entries, storageSweepPlanEntry{Path: target.Path, Bytes: target.Bytes})
				}
			}
			emitStorageSweptEvent(r.Context(), events, observation.Context{Project: project, Actor: actorFromRequest(r)}, sweptData(true, removed, freed))
			slog.Info("storage sweep dry run", "project", project, "mode", mode, "targets", removed, "freed_bytes", freed, "truncated", state.truncated, "duration_ms", time.Since(started).Milliseconds())
			writeJSON(w, 200, storageSweepResponse{Removed: removed, FreedBytes: freed, Plan: &entries, DryRun: true, Truncated: state.truncated})
			return
		}
		// A real run reports the plan totals and answers at once: deleting a
		// real workspace unlinks far more than any proxy timeout lets a request
		// wait for, and a synchronous answer here is exactly how the Storage
		// page collected 502s from nginx while the kernel went on deleting
		// into a closed connection. The goroutine runs on context.Background()
		// — the client (and nginx) may be gone, but the journal, the swept
		// summary and the audit row must still be written. The executor's
		// mutex keeps this from interleaving with the hourly sweeper; the
		// Lstat guard inside it makes a repeat run idempotent.
		plannedTargets := 0
		var plannedBytes int64
		for _, plan := range plans {
			plannedTargets += len(plan.targets)
			for _, target := range plan.targets {
				plannedBytes += target.Bytes
			}
		}
		actor := actorFromRequest(r)
		userID := requestUserID(r)
		pathsCount := len(req.Paths)
		auditDetails := func(removed int, freed int64) map[string]any {
			return map[string]any{
				"areas":              areas,
				"mode":               mode,
				"older_than_hours":   req.OlderThanHours,
				"paths":              pathsCount,
				"removed":            removed,
				"freed_bytes":        freed,
				"evicted_suppressed": journal.suppressed,
			}
		}
		if plannedTargets == 0 {
			// Nothing to delete: no background work, the empty run still leaves
			// its summary and audit so «ничего не удаляется молча» holds for
			// no-ops too. async stays unset — the client renders «завершено».
			emitStorageSweptEvent(r.Context(), events, observation.Context{Project: project, Actor: actor}, sweptData(false, 0, 0))
			_ = ws.RecordAccessAudit(r.Context(), userID, auditStorageSwept, "storage", project, auditDetails(0, 0))
			slog.Info("storage sweep done", "project", project, "mode", mode, "removed", 0, "freed_bytes", 0, "evicted_logged", journal.logged, "evicted_suppressed", journal.suppressed, "duration_ms", time.Since(started).Milliseconds())
			writeJSON(w, 200, storageSweepResponse{DryRun: false, Truncated: state.truncated})
			return
		}
		storageSweepAsyncWG.Add(1)
		go func() {
			defer storageSweepAsyncWG.Done()
			ctx := context.Background()
			removed := 0
			var freed int64
			for _, plan := range plans {
				if len(plan.targets) == 0 {
					continue
				}
				run := &storageSweepRun{policy: "manual", hours: plan.hours, journal: journal}
				done, bytes := executeStorageSweep(ctx, project, plan.area, run, plan.targets)
				removed += done
				freed += bytes
			}
			emitStorageSweptEvent(ctx, events, observation.Context{Project: project, Actor: actor}, sweptData(false, removed, freed))
			// Best-effort audit: the journal already carries the deletions, and a
			// failed audit row must not fail a sweep that already happened.
			_ = ws.RecordAccessAudit(ctx, userID, auditStorageSwept, "storage", project, auditDetails(removed, freed))
			slog.Info("storage sweep done", "project", project, "mode", mode, "async", true, "removed", removed, "freed_bytes", freed, "evicted_logged", journal.logged, "evicted_suppressed", journal.suppressed, "duration_ms", time.Since(started).Milliseconds())
		}()
		writeJSON(w, 200, storageSweepResponse{Removed: plannedTargets, FreedBytes: plannedBytes, DryRun: false, Async: true, Truncated: state.truncated})
	})

	// Retention policy (docs §3.3): installation settings in
	// workspace_setting. Reading needs only the storage page's reader role;
	// writing needs a writer because enabled=true is what lets the
	// background sweeper start deleting files.
	mux.HandleFunc("GET /v1/workspace/storage/policies", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		if ws == nil {
			writeError(w, 503, errors.New("storage policy store is unavailable"))
			return
		}
		policy, err := loadStoragePolicy(r.Context(), ws)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, policy)
	})
	mux.HandleFunc("PUT /v1/workspace/storage/policies", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		if ws == nil {
			writeError(w, 503, errors.New("storage policy store is unavailable"))
			return
		}
		var policy storagePolicy
		if err := decodeJSON(w, r, &policy); err != nil {
			writeError(w, 400, err)
			return
		}
		// Zero stays legal («0 = выкл»); negatives are nonsense and hours
		// past the cap would overflow the cutoff arithmetic.
		if policy.CacheTTLHours < 0 || policy.CacheTTLHours > storagePolicyMaxHours ||
			policy.WorkspaceStaleHours < 0 || policy.WorkspaceStaleHours > storagePolicyMaxHours ||
			policy.ScratchTTLHours < 0 || policy.ScratchTTLHours > storagePolicyMaxHours ||
			policy.WorkspaceArtifactTTLHours < 0 || policy.WorkspaceArtifactTTLHours > storagePolicyMaxHours ||
			policy.WorkspaceWorktreeTTLHours < 0 || policy.WorkspaceWorktreeTTLHours > storagePolicyMaxHours ||
			policy.DockerContainerTTLHours < 0 || policy.DockerContainerTTLHours > storagePolicyMaxHours ||
			policy.DockerBuildCacheHours < 0 || policy.DockerBuildCacheHours > storagePolicyMaxHours {
			writeError(w, 422, fmt.Errorf("cache_ttl_hours, workspace_stale_hours, scratch_ttl_hours, workspace_artifact_ttl_hours, workspace_worktree_ttl_hours, docker_container_ttl_hours and docker_build_cache_hours must be between 0 and %d", storagePolicyMaxHours))
			return
		}
		if policy.QuotaBytes < 0 {
			writeError(w, 422, errors.New("quota_bytes must be >= 0"))
			return
		}
		raw, err := json.Marshal(policy)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if err := ws.SetSetting(r.Context(), storagePolicyKey, string(raw)); err != nil {
			writeError(w, 500, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditSettingChanged, "setting", storagePolicyKey, map[string]any{
			"enabled":                      policy.Enabled,
			"cache_ttl_hours":              policy.CacheTTLHours,
			"workspace_stale_hours":        policy.WorkspaceStaleHours,
			"scratch_ttl_hours":            policy.ScratchTTLHours,
			"workspace_artifact_ttl_hours": policy.WorkspaceArtifactTTLHours,
			"workspace_worktree_ttl_hours": policy.WorkspaceWorktreeTTLHours,
			"docker_container_ttl_hours":   policy.DockerContainerTTLHours,
			"docker_build_cache_hours":     policy.DockerBuildCacheHours,
			"quota_bytes":                  policy.QuotaBytes,
		})
		slog.Info("storage policy updated", "actor", requestUserID(r), "enabled", policy.Enabled, "cache_ttl_hours", policy.CacheTTLHours, "workspace_stale_hours", policy.WorkspaceStaleHours, "scratch_ttl_hours", policy.ScratchTTLHours, "workspace_artifact_ttl_hours", policy.WorkspaceArtifactTTLHours, "workspace_worktree_ttl_hours", policy.WorkspaceWorktreeTTLHours, "docker_container_ttl_hours", policy.DockerContainerTTLHours, "docker_build_cache_hours", policy.DockerBuildCacheHours, "quota_bytes", policy.QuotaBytes)
		writeJSON(w, 200, policy)
	})
}

// startStorageSweeper runs the hourly retention cycle (docs §6): the same
// env gate as the snapshot loop, re-gated by policy.enabled inside every
// cycle — auto-deletion stays off until an operator turns it on. Unlike the
// snapshot loop's boot walk (which exists to warm the dashboard), the first
// sweep waits one full tick: a fresh boot is the worst moment to start
// unlinking, and an operator who wants bytes freed now has the manual
// endpoint.
func startStorageSweeper(root string, cache *storageSnapshotCache, ws storageSweepStore, events sandboxProfileOutbox, dockerBinary string) {
	if root == "" || ws == nil || !storageSweeperEnabled() {
		return
	}
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			runStorageSweepCycle(context.Background(), root, cache, ws, events, dockerBinary)
		}
	}()
}

// runStorageSweepCycle is one background pass in the documented order:
// snapshot → quotas (storage.quota_exceeded) → cache age → workspace age →
// docker store (finished sandbox containers, build cache) → storage.swept.
// Every project failure is logged and skipped so one broken tree cannot stall
// the rest of the cycle (docs §6), and the cycle journals its summary even
// when it removed nothing — that is how an operator sees the sweeper is alive.
func runStorageSweepCycle(ctx context.Context, root string, cache *storageSnapshotCache, ws storageSweepStore, events sandboxProfileOutbox, dockerBinary string) {
	if root == "" || ws == nil || cache == nil || events == nil {
		// Unattended deletion without a journal would break the docs §4
		// invariant («ничего не удаляется молча») — a nil outbox is a
		// wiring bug, and the safe reaction is to delete nothing.
		return
	}
	policy, err := loadStoragePolicy(ctx, ws)
	if err != nil {
		slog.Warn("storage sweeper policy load", "error", err)
		return
	}
	if !policy.Enabled {
		slog.Debug("storage sweeper idle: policy disabled")
		return
	}
	started := time.Now()
	// force=false: the hourly snapshot loop keeps the cache fresh and §6
	// says quota decisions read the snapshot cache — a second full walk per
	// hour over millions of files would double the IO for no new information.
	inv, err := cache.get(ctx, root, false)
	if err != nil {
		slog.Warn("storage sweeper snapshot", "error", err)
		return
	}
	state := &sweepWalkState{ctx: ctx, deadline: started.Add(storageSweepPlanBudget)}
	journal := &storageEvictionJournal{
		events:  events,
		trigger: "background",
		actor:   observation.Actor{ID: "workspace", Type: "system"},
	}
	quotaExceeded := 0
	if policy.QuotaBytes > 0 {
		for _, p := range inv.Projects {
			used := p.Workspace.Bytes + p.Cache.Bytes
			if used <= policy.QuotaBytes {
				continue
			}
			quotaExceeded++
			slog.Warn("storage quota exceeded", "project", p.Project, "used_bytes", used, "quota_bytes", policy.QuotaBytes)
			emitStorageQuotaExceededEvent(ctx, events, observation.Context{Project: p.Project, Actor: journal.actor}, map[string]any{
				"project":         p.Project,
				"quota_bytes":     policy.QuotaBytes,
				"used_bytes":      used,
				"workspace_bytes": p.Workspace.Bytes,
				"cache_bytes":     p.Cache.Bytes,
			})
		}
	}
	removed := 0
	var freed int64
	// Live sandbox mounts are read once per cycle, not per project: it is one
	// docker call and the answer is the same for every project in this pass.
	protected := activeSandboxMountPaths(ctx)
	sweep := func(area string, hours int, policyName string) {
		if hours < 1 {
			return // 0 = выкл for this area
		}
		cutoff := time.Now().Add(-time.Duration(hours) * time.Hour)
		for _, p := range inv.Projects {
			run := &storageSweepRun{policy: policyName, hours: hours, journal: journal}
			done, bytes := sweepProjectArea(ctx, root, p.Project, area, cutoff, run, storageSweepSkipFor(area), state, protected)
			removed += done
			freed += bytes
		}
	}
	sweep(storage.AreaCache, policy.CacheTTLHours, "cache_ttl_hours")
	sweep(storage.AreaWorkspace, policy.WorkspaceStaleHours, "workspace_stale_hours")
	// Stale agent-created worktrees (docs/sandbox-storage.md §3.5): the task
	// clones themselves, not just the build output inside them. Off by default,
	// and the one area sized for the reference install's disease — dozens of
	// multi-gigabyte checkouts that no run will ever use again.
	sweep(storage.AreaWorktrees, policy.WorkspaceWorktreeTTLHours, "workspace_worktree_ttl_hours")
	// Regenerable build output (docs/sandbox-storage.md §3.4): off by default,
	// and the one area that can free tens of gigabytes on an installation
	// where agents create a worktree per task run and install dependencies
	// into every copy.
	sweep(storage.AreaArtifacts, policy.WorkspaceArtifactTTLHours, "workspace_artifact_ttl_hours")
	// The docker store is outside the sandbox root the areas above walk — on
	// the live install it is where most of the disk actually goes (writable
	// layers of finished sandboxes, the build cache). Policy-gated like every
	// other area, off by default; every removal lands in the same journal.
	dockerRemoved, dockerFreed := sweepDockerStore(ctx, dockerBinary, policy, journal, state)
	removed += dockerRemoved
	freed += dockerFreed
	emitStorageSweptEvent(ctx, events, observation.Context{Actor: journal.actor}, map[string]any{
		"trigger":            "background",
		"dry_run":            false,
		"removed":            removed,
		"freed_bytes":        freed,
		"duration_ms":        time.Since(started).Milliseconds(),
		"evicted_logged":     journal.logged,
		"evicted_suppressed": journal.suppressed,
		"quota_exceeded":     quotaExceeded,
		"truncated":          state.truncated,
	})
	slog.Info("storage sweeper cycle done", "removed", removed, "freed_bytes", freed, "quota_exceeded", quotaExceeded, "evicted_logged", journal.logged, "evicted_suppressed", journal.suppressed, "duration_ms", time.Since(started).Milliseconds(), "truncated", state.truncated)
}

// sweepProjectArea plans and executes one project's area sweep for the
// background cycle. A missing area (the project never ran there) is a no-op
// and a failed plan is logged and skipped — the cycle must keep going.
func sweepProjectArea(ctx context.Context, root, project, area string, cutoff time.Time, run *storageSweepRun, skip func(rel string, isDir bool) bool, state *sweepWalkState, protected []string) (int, int64) {
	var (
		targets []storageSweepTarget
		err     error
	)
	if area == storage.AreaArtifacts {
		targets, err = planArtifactTargets(ctx, root, project, cutoff, state, storageSweepPlanBudget, protected)
	} else if area == storage.AreaWorktrees {
		targets, err = planWorktreeTargets(ctx, root, project, cutoff, state, storageSweepPlanBudget, protected)
	} else {
		var base string
		base, err = storage.ResolveAreaPath(root, project, area, "")
		if err == nil {
			targets, err = planAgeTargets(project, area, base, cutoff, skip, state)
		}
	}
	if err != nil {
		slog.Warn("storage sweep plan failed", "project", project, "area", area, "error", err)
		return 0, 0
	}
	if len(targets) == 0 {
		return 0, 0
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].Path < targets[j].Path })
	removed, freed := executeStorageSweep(ctx, project, area, run, targets)
	if removed > 0 {
		slog.Info("storage sweep area cleaned", "project", project, "area", area, "removed", removed, "freed_bytes", freed)
	}
	return removed, freed
}

// ---------------------------------------------------------------------------
// Event-data retention (docs/uee-execution-control-fixes.md §8.3)
// ---------------------------------------------------------------------------

// Свип данных журнала событий: сроки хранения по категориям, компрессия
// крупных тел, дедупликация и вытеснение payload, удаление производных
// событий. Инвариант (§8.3): факты событий, от которых зависят обязательный
// аудит или восстановление состояний, НЕ удаляются — удаляются только крупные
// тела (вывод/diff) с честной пометкой payload_evicted и производные
// (LLM-аннотации). Audit Log (access_audit_log) лежит в отдельном хранилище и
// свипом не затрагивается вовсе. Категории и сроки настраиваются
// env-переменными; у каждой — консервативный дефолт.

type StorageRetentionPolicy struct {
	// EventsDays — срок хранения незащищённых фактов целиком; 0 = хранить
	// бессрочно (дефолт: §8.3 требует сохранять факты и восстановимость).
	EventsDays int `json:"events_days"`
	// OutputDays — срок хранения тел терминального вывода (stdout/stderr).
	OutputDays int `json:"output_days"`
	// DiffDays — срок хранения тел diff (контент-адресные, дедуплицированные).
	DiffDays int `json:"diff_days"`
	// ArtifactDays — срок хранения тел содержимого артефактов в событиях;
	// жизненным циклом самих артефактов управляет artifact lifecycle.
	ArtifactDays int `json:"artifact_days"`
	// AnnotationsDays — срок хранения производных событий (LLM-аннотации).
	AnnotationsDays int `json:"annotations_days"`
	// CompressDays — возраст тел для gzip-компрессии.
	CompressDays int `json:"compress_days"`
	// OutboxDays — срок хранения доставленных строк durable outbox.
	OutboxDays int `json:"outbox_days"`
	// PayloadQuotaBytes — квота blob-хранилища; 0 = без квоты.
	PayloadQuotaBytes int64 `json:"payload_quota_bytes"`
	// DerivedPrefixes — префиксы производных событий (удаляемых целиком).
	DerivedPrefixes []string `json:"derived_prefixes"`
	// BatchSize — порция построчного удаления.
	BatchSize int `json:"batch_size"`
}

// Дефолты категорий (часы не нужны — политика в днях).
const (
	defaultRetentionEventsDays      = 0   // факты бессрочно, пока оператор не решит иначе
	defaultRetentionOutputDays      = 30  // тела вывода — месяц
	defaultRetentionDiffDays        = 180 // diff хранится дольше: он нужен для ревью
	defaultRetentionArtifactDays    = 90
	defaultRetentionAnnotationsDays = 90 // производные пересчитываемы
	defaultRetentionCompressDays    = 7  // текстовые хвосты старше недели — gzip
	defaultRetentionOutboxDays      = 7
	defaultRetentionBatchSize       = 5000
)

// defaultDerivedEventPrefixes — типы производных событий (LLM-аннотации,
// §7 ТЗ «механизм B»); фактом исполнения не являются и пересчитываемы.
var defaultDerivedEventPrefixes = []string{"annotation."}

// DefaultStorageRetentionPolicy — дефолты категорий (env не читаются).
func DefaultStorageRetentionPolicy() StorageRetentionPolicy {
	return StorageRetentionPolicy{
		EventsDays:        defaultRetentionEventsDays,
		OutputDays:        defaultRetentionOutputDays,
		DiffDays:          defaultRetentionDiffDays,
		ArtifactDays:      defaultRetentionArtifactDays,
		AnnotationsDays:   defaultRetentionAnnotationsDays,
		CompressDays:      defaultRetentionCompressDays,
		OutboxDays:        defaultRetentionOutboxDays,
		PayloadQuotaBytes: 0,
		DerivedPrefixes:   append([]string(nil), defaultDerivedEventPrefixes...),
		BatchSize:         defaultRetentionBatchSize,
	}
}

// LoadStorageRetentionPolicy читает политику из env; неверное значение
// падает обратно в дефолт (не в ноль: пустая строка — «использовать
// дефолты», а не «удалить всё»).
func LoadStorageRetentionPolicy() StorageRetentionPolicy {
	policy := DefaultStorageRetentionPolicy()
	policy.EventsDays = retentionEnvDays("TEMPORALITY_RETENTION_EVENTS_DAYS", policy.EventsDays)
	policy.OutputDays = retentionEnvDays("TEMPORALITY_RETENTION_OUTPUT_DAYS", policy.OutputDays)
	policy.DiffDays = retentionEnvDays("TEMPORALITY_RETENTION_DIFF_DAYS", policy.DiffDays)
	policy.ArtifactDays = retentionEnvDays("TEMPORALITY_RETENTION_ARTIFACT_DAYS", policy.ArtifactDays)
	policy.AnnotationsDays = retentionEnvDays("TEMPORALITY_RETENTION_ANNOTATIONS_DAYS", policy.AnnotationsDays)
	policy.CompressDays = retentionEnvDays("TEMPORALITY_RETENTION_COMPRESS_DAYS", policy.CompressDays)
	policy.OutboxDays = retentionEnvDays("TEMPORALITY_RETENTION_OUTBOX_DAYS", policy.OutboxDays)
	if raw := strings.TrimSpace(os.Getenv("TEMPORALITY_RETENTION_PAYLOAD_QUOTA_BYTES")); raw != "" {
		if value, err := strconv.ParseInt(raw, 10, 64); err == nil && value >= 0 {
			policy.PayloadQuotaBytes = value
		}
	}
	if raw := strings.TrimSpace(os.Getenv("TEMPORALITY_RETENTION_DERIVED_PREFIXES")); raw != "" {
		prefixes := make([]string, 0, 4)
		for _, part := range strings.Split(raw, ",") {
			if part = strings.TrimSpace(part); part != "" {
				prefixes = append(prefixes, part)
			}
		}
		if len(prefixes) > 0 {
			policy.DerivedPrefixes = prefixes
		}
	}
	policy.BatchSize = retentionEnvInt("TEMPORALITY_RETENTION_BATCH_SIZE", defaultRetentionBatchSize, 1, storageSweepMaxScanned)
	return policy
}

// retentionEnvDays читает срок в днях (0 = «выкл/бессрочно» легален;
// отрицательные и выходящие за век значения падают в дефолт).
func retentionEnvDays(name string, fallback int) int {
	return retentionEnvInt(name, fallback, 0, storagePolicyMaxHours/24)
}

func retentionEnvInt(name string, fallback, min, max int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < min || value > max {
		return fallback
	}
	return value
}

// retentionDaysCutoff — момент времени, старше которого данные категории
// подлежат действию; false — категория выключена (срок 0).
func retentionDaysCutoff(days int) (time.Time, bool) {
	if days <= 0 {
		return time.Time{}, false
	}
	return time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour), true
}

// storageRetentionJournal — поверхность хранилища событий для retention
// (observation.PayloadStore + observation.EventRetentionStore); *postgres.Store
// и *memory.Store её реализуют.
type storageRetentionJournal interface {
	observation.PayloadStore
	observation.EventRetentionStore
}

// storageRetentionOutbox — поверхность durable outbox (kernel/outbox.Store).
type storageRetentionOutbox interface {
	SweepDelivered(ctx context.Context, olderThan time.Duration, batchSize int) (int64, error)
}

// StorageRetentionResult — итог одного прохода свипа (для события и лога).
type StorageRetentionResult struct {
	CompressedPayloads int64 `json:"compressed_payloads"`
	EvictedOutput      int64 `json:"evicted_output"`
	EvictedDiff        int64 `json:"evicted_diff"`
	EvictedArtifact    int64 `json:"evicted_artifact"`
	EvictedOrphans     int64 `json:"evicted_orphans"`
	QuotaEvicted       int64 `json:"quota_evicted"`
	DeletedDerived     int64 `json:"deleted_derived"`
	DeletedFacts       int64 `json:"deleted_facts"`
	OutboxDeleted      int64 `json:"outbox_deleted"`
	PayloadBytesBefore int64 `json:"payload_bytes_before"`
	PayloadBytesAfter  int64 `json:"payload_bytes_after"`
	QuotaExceeded      bool  `json:"quota_exceeded"`
}

// RunStorageRetentionCycle — один проход политики хранения в документальном
// порядке: компрессия → вытеснение тел по категориям → квота → orphan-GC →
// удаление производных → удаление просроченных фактов → outbox → итоговое
// событие. Факты событий при вытеснении тел не трогаются (§8.3). Пустой
// events (журнал) — работать нельзя: «ничего не удаляется молча».
func RunStorageRetentionCycle(ctx context.Context, policy StorageRetentionPolicy, journal storageRetentionJournal, outbox storageRetentionOutbox, events sandboxProfileOutbox) (StorageRetentionResult, error) {
	var result StorageRetentionResult
	if journal == nil || events == nil {
		return result, errors.New("retention sweep requires the event store and the journal outbox")
	}
	started := time.Now()
	result.PayloadBytesBefore, _ = journal.PayloadStoreBytes(ctx)
	// 1. Компрессия старых тел (gzip текстовых хвостов вывода).
	if cutoff, ok := retentionDaysCutoff(policy.CompressDays); ok {
		compressed, err := journal.CompressPayloadBlobs(ctx, cutoff)
		result.CompressedPayloads = compressed
		if err != nil {
			slog.Warn("retention sweep compress", "error", err)
		}
	}
	// 2. Вытеснение тел по категориям: событие остаётся, ссылка становится
	// payload_evicted (категории §8.3: Terminal Output, Diff, Артефакты).
	evict := func(category string, days int) int64 {
		cutoff, ok := retentionDaysCutoff(days)
		if !ok {
			return 0
		}
		n, err := journal.EvictPayloadBlobs(ctx, category, cutoff)
		if err != nil {
			slog.Warn("retention sweep evict", "category", category, "error", err)
		}
		return n
	}
	result.EvictedOutput = evict(observation.PayloadCategoryTerminalOutput, policy.OutputDays)
	result.EvictedDiff = evict(observation.PayloadCategoryDiff, policy.DiffDays)
	result.EvictedArtifact = evict(observation.PayloadCategoryArtifact, policy.ArtifactDays)
	// 3. Квота blob-хранилища: старейшие тела уходят первыми.
	if policy.PayloadQuotaBytes > 0 {
		used, err := journal.PayloadStoreBytes(ctx)
		if err == nil && used > policy.PayloadQuotaBytes {
			result.QuotaExceeded = true
			n, err := journal.EvictOldestPayloadBlobs(ctx, policy.PayloadQuotaBytes)
			result.QuotaEvicted = n
			if err != nil {
				slog.Warn("retention sweep quota", "error", err)
			}
			emitStorageQuotaExceededEvent(ctx, events, observation.Context{Actor: retentionSystemActor}, map[string]any{
				"scope":       "event_payloads",
				"quota_bytes": policy.PayloadQuotaBytes,
				"used_bytes":  used,
				"evicted":     n,
				"trigger":     "background",
			})
		}
	}
	// 4. Orphan-GC: тела, на которые больше не ссылается ни одно событие.
	if n, err := journal.GCPayloadBlobs(ctx); err != nil {
		slog.Warn("retention sweep gc", "error", err)
	} else {
		result.EvictedOrphans = n
	}
	// 5. Производные события (LLM-аннотации) — удаляемы целиком.
	if cutoff, ok := retentionDaysCutoff(policy.AnnotationsDays); ok {
		n, err := journal.DeleteDerivedEvents(ctx, policy.DerivedPrefixes, cutoff, policy.BatchSize)
		result.DeletedDerived = n
		if err != nil {
			slog.Warn("retention sweep derived", "error", err)
		}
	}
	// 6. Просроченные незащищённые факты (только при явно заданном сроке;
	// защищённые типы — никогда).
	if cutoff, ok := retentionDaysCutoff(policy.EventsDays); ok {
		n, err := journal.DeleteExpiredFacts(ctx, cutoff, policy.BatchSize)
		result.DeletedFacts = n
		if err != nil {
			slog.Warn("retention sweep facts", "error", err)
		}
	}
	// 7. Durable outbox: доставленные строки старше срока.
	if outbox != nil {
		if cutoff, ok := retentionDaysCutoff(policy.OutboxDays); ok {
			n, err := outbox.SweepDelivered(ctx, time.Since(cutoff), policy.BatchSize)
			result.OutboxDeleted = n
			if err != nil {
				slog.Warn("retention sweep outbox", "error", err)
			}
		}
	}
	result.PayloadBytesAfter, _ = journal.PayloadStoreBytes(ctx)
	emitStorageSweptEvent(ctx, events, observation.Context{Actor: retentionSystemActor}, map[string]any{
		"trigger":              "retention",
		"compressed_payloads":  result.CompressedPayloads,
		"evicted_output":       result.EvictedOutput,
		"evicted_diff":         result.EvictedDiff,
		"evicted_artifact":     result.EvictedArtifact,
		"evicted_orphans":      result.EvictedOrphans,
		"quota_evicted":        result.QuotaEvicted,
		"deleted_derived":      result.DeletedDerived,
		"deleted_facts":        result.DeletedFacts,
		"outbox_deleted":       result.OutboxDeleted,
		"payload_bytes_before": result.PayloadBytesBefore,
		"payload_bytes_after":  result.PayloadBytesAfter,
		"quota_exceeded":       result.QuotaExceeded,
		"duration_ms":          time.Since(started).Milliseconds(),
	})
	slog.Info("retention sweep cycle done",
		"compressed", result.CompressedPayloads, "evicted", result.EvictedOutput+result.EvictedDiff+result.EvictedArtifact+result.EvictedOrphans,
		"quota_evicted", result.QuotaEvicted, "deleted_derived", result.DeletedDerived, "deleted_facts", result.DeletedFacts,
		"outbox_deleted", result.OutboxDeleted, "payload_bytes", fmt.Sprintf("%d→%d", result.PayloadBytesBefore, result.PayloadBytesAfter))
	return result, nil
}

// retentionSystemActor — субъект фонового свипа в событиях журнала.
var retentionSystemActor = observation.Actor{ID: "workspace", Type: "system"}

// StartStorageRetentionSweep запускает фоновый цикл retention (каждый час,
// как и sandbox-свип). Старт — явный: вызывается из main.go при подключении
// (вместе с events и журналом); общий выключатель — KERNEL_STORAGE_SWEEPER=off.
// Первый проход ждёт полный тик: сразу после загрузки удалять нечего
// критичного, а торопиться с удалением незачем.
func StartStorageRetentionSweep(ctx context.Context, log *slog.Logger, journal storageRetentionJournal, outbox storageRetentionOutbox, events sandboxProfileOutbox) {
	if journal == nil || events == nil || !storageSweeperEnabled() {
		return
	}
	// Схема retention outbox применяется идемпотентно на старте (kernel/outbox:
	// EnsureRetentionSchema) — существующая цепочка миграций main.go не меняется.
	if schemaOut, ok := outbox.(interface{ EnsureRetentionSchema(context.Context) error }); ok {
		if err := schemaOut.EnsureRetentionSchema(ctx); err != nil {
			log.Warn("retention sweep: outbox schema", "error", err)
		}
	}
	policy := LoadStorageRetentionPolicy()
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := RunStorageRetentionCycle(ctx, policy, journal, outbox, events); err != nil {
					log.Warn("retention sweep cycle failed", "error", err)
				}
			}
		}
	}()
}

// PurgeProjectRetention — явное удаление данных проекта (удаление проекта
// или тенанта, §8.3): события проекта и осиротевшие тела; при keepAuditFacts
// защищённые факты остаются до истечения их compliance-срока (обязательный
// аудит переживает проект). Действие аудируется и журналируется — в отличие
// от фонового свипа это разрушительная операция оператора.
func PurgeProjectRetention(ctx context.Context, journal storageRetentionJournal, ws storageSweepStore, events sandboxProfileOutbox, project, actor string, keepAuditFacts bool) (int64, int64, error) {
	if journal == nil || events == nil {
		return 0, 0, errors.New("project purge requires the event store and the journal outbox")
	}
	deletedEvents, deletedBlobs, err := journal.PurgeProjectData(ctx, project, keepAuditFacts)
	if err != nil {
		return deletedEvents, deletedBlobs, err
	}
	emitStorageEvictedEvent(ctx, events, observation.Context{Project: project, Actor: retentionSystemActor}, map[string]any{
		"project":          project,
		"area":             "event_data",
		"policy":           "project_purge",
		"trigger":          "manual",
		"keep_audit_facts": keepAuditFacts,
		"deleted_events":   deletedEvents,
		"evicted_blobs":    deletedBlobs,
	})
	if ws != nil {
		_ = ws.RecordAccessAudit(ctx, actor, "storage.project_purged", "project", project, map[string]any{
			"keep_audit_facts": keepAuditFacts,
			"deleted_events":   deletedEvents,
			"evicted_blobs":    deletedBlobs,
		})
	}
	slog.Info("project event data purged", "project", project, "actor", actor, "deleted_events", deletedEvents, "evicted_blobs", deletedBlobs, "keep_audit_facts", keepAuditFacts)
	return deletedEvents, deletedBlobs, nil
}
