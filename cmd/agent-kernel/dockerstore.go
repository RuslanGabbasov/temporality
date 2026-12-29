package main

// Docker store audit + policy-gated prune (docs/sandbox-storage.md §3.5).
// The storage inventory walks KERNEL_SANDBOX_ROOT and only ever saw ~12 GiB
// of a 240 GiB disk: the rest lives in docker's own store — the writable
// layers of finished temporality-sandbox-* containers (agents run npm install
// inside every sandbox) and the docker build cache. This file gives the
// Storage page honest numbers (GET /v1/system/docker) and the same policy-
// gated, journaled, dry-run-first deletion story the filesystem areas have
// (POST /v1/system/docker/prune), plus the background sweeper phase that
// keeps both under the retention policy without an operator in the loop.
//
// Safety rails, in order of importance: a running container is never a
// candidate (only state==exited with a FinishedAt past the TTL); removal
// goes through a plain `docker rm`, so a container that started between
// planning and execution makes docker refuse; the build cache is trimmed by
// --keep-duration, never wiped wholesale; and every removal journals an
// event and lands in the access audit, because «ничего не удаляется молча»
// holds outside the sandbox root too.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/storage"
	"github.com/temporality-project/temporality/observation"
)

const (
	// auditDockerPruned is the access-audit action of a real (non-dry) prune —
	// the docker counterpart of storage.swept.
	auditDockerPruned = "docker.pruned"
	// dockerContainerArea and dockerBuildCacheArea name the docker targets in
	// storage.evicted rows; project stays empty — the docker store is host
	// scope, not any single project's area.
	dockerContainerArea  = "docker_containers"
	dockerBuildCacheArea = "docker_build_cache"
)

// dockerStoreView is the GET /v1/system/docker answer: the df rows (per-store
// sizes with reclaimable estimates), every Temporality sandbox container in
// any state with its writable layer and exit time, and an honesty flag when
// the daemon was unreachable.
type dockerStoreView struct {
	Available   bool                             `json:"available"`
	Error       string                           `json:"error,omitempty"`
	Rows        []storage.DockerStoreRow         `json:"rows,omitempty"`
	Containers  []storage.DockerSandboxContainer `json:"containers,omitempty"`
	GeneratedAt time.Time                        `json:"generated_at"`
}

// dockerPruneRequest is the POST /v1/system/docker/prune body. The TTL
// pointers default to the retention policy when absent; an explicit 0 is
// rejected — "delete everything now" is never an implicit default.
type dockerPruneRequest struct {
	DryRun             bool `json:"dry_run"`
	Containers         bool `json:"containers"`
	BuildCache         bool `json:"build_cache"`
	ContainerTTLHours  *int `json:"container_ttl_hours"`
	BuildCacheTTLHours *int `json:"build_cache_ttl_hours"`
}

// dockerPrunePlanEntry is one row of the dry-run plan. Kind distinguishes a
// container removal from the build-cache prune; the build cache row is an
// ESTIMATE (docker system df's reclaimable) — the real prune reports actuals.
type dockerPrunePlanEntry struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

// dockerPruneResponse mirrors storageSweepResponse: a plan for dry runs,
// planned totals with async=true when the deletion continues in the
// background (a builder prune over tens of gigabytes outlasts any proxy).
type dockerPruneResponse struct {
	Removed    int                     `json:"removed"`
	FreedBytes int64                   `json:"freed_bytes"`
	Plan       *[]dockerPrunePlanEntry `json:"plan,omitempty"`
	DryRun     bool                    `json:"dry_run"`
	Async      bool                    `json:"async,omitempty"`
}

func registerDockerStoreRoutes(mux *http.ServeMux, gate *controlplane.Gate, dockerBinary string, ws storageSweepStore, events sandboxProfileOutbox) {
	mux.HandleFunc("GET /v1/system/docker", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		report := storage.ReadDockerStore(r.Context(), dockerBinary)
		containers, err := storage.ReadDockerSandboxes(r.Context(), dockerBinary)
		errText := report.Error
		if err != nil {
			if errText != "" {
				errText = errText + "; " + err.Error()
			} else {
				errText = err.Error()
			}
		}
		writeJSON(w, 200, dockerStoreView{
			Available:   report.Available,
			Error:       errText,
			Rows:        report.Rows,
			Containers:  containers,
			GeneratedAt: time.Now().UTC(),
		})
	})

	mux.HandleFunc("POST /v1/system/docker/prune", func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		if ws == nil {
			writeError(w, 503, errors.New("docker prune requires the workspace store"))
			return
		}
		if events == nil {
			// The journal is the single source of truth about deletions: an
			// outbox-less kernel refuses to delete, docker included.
			writeError(w, 503, errors.New("docker prune requires the event journal"))
			return
		}
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		var req dockerPruneRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeError(w, 400, err)
			return
		}
		if !req.Containers && !req.BuildCache {
			writeError(w, 422, errors.New("pick at least one target (containers or build_cache)"))
			return
		}
		policy, err := loadStoragePolicy(r.Context(), ws)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		containerHours := policy.DockerContainerTTLHours
		if req.ContainerTTLHours != nil {
			containerHours = *req.ContainerTTLHours
		}
		buildCacheHours := policy.DockerBuildCacheHours
		if req.BuildCacheTTLHours != nil {
			buildCacheHours = *req.BuildCacheTTLHours
		}
		if req.Containers && (containerHours < 1 || containerHours > storagePolicyMaxHours) {
			writeError(w, 422, fmt.Errorf("container_ttl_hours must be between 1 and %d (or omitted to use the policy)", storagePolicyMaxHours))
			return
		}
		if req.BuildCache && (buildCacheHours < 1 || buildCacheHours > storagePolicyMaxHours) {
			writeError(w, 422, fmt.Errorf("build_cache_ttl_hours must be between 1 and %d (or omitted to use the policy)", storagePolicyMaxHours))
			return
		}
		journal := &storageEvictionJournal{
			events:  events,
			trigger: "manual",
			actor:   actorFromRequest(r),
		}
		state := &sweepWalkState{ctx: r.Context(), deadline: time.Now().Add(storageSweepHTTPPlanBudget)}
		candidates, estimate, planErr := planDockerPrune(r.Context(), dockerBinary, req.Containers, req.BuildCache, containerHours, buildCacheHours, state)
		if planErr != nil {
			writeError(w, 500, planErr)
			return
		}
		actor := actorFromRequest(r)
		userID := requestUserID(r)
		prunedData := func(dryRun bool, removed int, freed int64) map[string]any {
			return map[string]any{
				"trigger":            "manual",
				"dry_run":            dryRun,
				"containers":         req.Containers,
				"build_cache":        req.BuildCache,
				"container_hours":    containerHours,
				"build_cache_hours":  buildCacheHours,
				"removed":            removed,
				"freed_bytes":        freed,
				"estimated_bytes":    estimate,
				"duration_ms":        time.Since(started).Milliseconds(),
				"evicted_logged":     journal.logged,
				"evicted_suppressed": journal.suppressed,
				"truncated":          state.truncated,
			}
		}
		if req.DryRun {
			removed := len(candidates.targets)
			var freed int64
			entries := make([]dockerPrunePlanEntry, 0, len(candidates.targets)+1)
			for _, t := range candidates.targets {
				freed += t.SizeRwBytes
				entries = append(entries, dockerPrunePlanEntry{Kind: "container", Name: t.Name, Bytes: t.SizeRwBytes})
			}
			if candidates.buildCacheBytes > 0 {
				freed += candidates.buildCacheBytes
				entries = append(entries, dockerPrunePlanEntry{Kind: "build_cache", Name: "build cache", Bytes: candidates.buildCacheBytes})
			}
			emitDockerPrunedEvent(r.Context(), events, observation.Context{Actor: actor}, prunedData(true, removed, freed))
			slog.Info("docker prune dry run", "containers", req.Containers, "build_cache", req.BuildCache, "targets", removed, "freed_bytes", freed, "duration_ms", time.Since(started).Milliseconds())
			writeJSON(w, 200, dockerPruneResponse{Removed: removed, FreedBytes: freed, Plan: &entries, DryRun: true})
			return
		}
		plannedBytes := candidates.totalBytes()
		if len(candidates.targets) == 0 && !candidates.buildCachePrune {
			// Nothing to delete: the no-op still journals its summary and
			// audit so «ничего не удаляется молча» holds for no-ops too.
			emitDockerPrunedEvent(r.Context(), events, observation.Context{Actor: actor}, prunedData(false, 0, 0))
			_ = ws.RecordAccessAudit(r.Context(), userID, auditDockerPruned, "docker", "", prunedData(false, 0, 0))
			writeJSON(w, 200, dockerPruneResponse{DryRun: false})
			return
		}
		storageSweepAsyncWG.Add(1)
		go func() {
			defer storageSweepAsyncWG.Done()
			// The client (and nginx) may be gone; the journal, the event and
			// the audit row must still be written — background, like the
			// filesystem sweep.
			ctx := context.Background()
			removed := 0
			var freed int64
			for _, t := range candidates.targets {
				if err := storage.RemoveDockerContainer(ctx, dockerBinary, t.Name); err != nil {
					slog.Warn("docker prune rm failed", "container", t.Name, "error", err)
					continue
				}
				removed++
				freed += t.SizeRwBytes
				journal.record(ctx, storageEviction{area: dockerContainerArea, policy: "docker_container_ttl_hours", hours: containerHours}, t.Name, t.SizeRwBytes)
			}
			if candidates.buildCachePrune {
				reclaimed, err := storage.PruneDockerBuildCache(ctx, dockerBinary, time.Duration(buildCacheHours)*time.Hour)
				if err != nil {
					slog.Warn("docker prune builder prune failed", "error", err)
				} else {
					freed += reclaimed
					journal.record(ctx, storageEviction{area: dockerBuildCacheArea, policy: "docker_build_cache_hours", hours: buildCacheHours}, "build cache", reclaimed)
				}
			}
			emitDockerPrunedEvent(ctx, events, observation.Context{Actor: actor}, prunedData(false, removed, freed))
			// Best-effort audit: the journal already carries the deletions.
			_ = ws.RecordAccessAudit(ctx, userID, auditDockerPruned, "docker", "", prunedData(false, removed, freed))
			slog.Info("docker prune done", "containers", req.Containers, "build_cache", req.BuildCache, "async", true, "removed", removed, "freed_bytes", freed, "evicted_logged", journal.logged, "evicted_suppressed", journal.suppressed, "duration_ms", time.Since(started).Milliseconds())
		}()
		writeJSON(w, 200, dockerPruneResponse{Removed: len(candidates.targets), FreedBytes: plannedBytes, DryRun: false, Async: true})
	})
}

// dockerPruneCandidates is the dry-run plan before it is rendered: the
// containers docker may remove (exited, past the TTL, writable size known)
// and, when selected, the build-cache prune with its df estimate.
type dockerPruneCandidates struct {
	targets         []storage.DockerSandboxContainer
	buildCachePrune bool
	buildCacheBytes int64
}

func (c dockerPruneCandidates) totalBytes() int64 {
	var total int64
	for _, t := range c.targets {
		total += t.SizeRwBytes
	}
	return total + c.buildCacheBytes
}

// planDockerPrune builds the candidates: exited temporality-sandbox-*
// containers whose FinishedAt is past the container TTL, and the build-cache
// estimate from `docker system df` when the cache target is selected. A
// container with an unknown exit time is skipped — "probably old" never
// deletes anything.
func planDockerPrune(ctx context.Context, dockerBinary string, containers, buildCache bool, containerHours, buildCacheHours int, state *sweepWalkState) (dockerPruneCandidates, int64, error) {
	var out dockerPruneCandidates
	var estimate int64
	if containers {
		rows, err := storage.ReadDockerSandboxes(ctx, dockerBinary)
		if err != nil {
			return out, 0, err
		}
		cutoff := time.Now().Add(-time.Duration(containerHours) * time.Hour)
		for _, c := range rows {
			if state.exceeded() {
				break
			}
			if c.State != "exited" || c.FinishedAt == "" {
				continue
			}
			finished, err := time.Parse(time.RFC3339, c.FinishedAt)
			if err != nil || finished.After(cutoff) {
				continue
			}
			out.targets = append(out.targets, c)
		}
	}
	if buildCache {
		report := storage.ReadDockerStore(ctx, dockerBinary)
		for _, row := range report.Rows {
			if row.Type == "Build Cache" {
				out.buildCachePrune = true
				out.buildCacheBytes = row.ReclaimableBytes
				estimate = row.ReclaimableBytes
				break
			}
		}
		_ = buildCacheHours // the keep-duration only binds at execution
	}
	return out, estimate, nil
}

// sweepDockerStore is the background cycle's docker phase: the same TTLs from
// the retention policy, the same journal, no operator. Skipped entirely when
// both docker fields are zero («0 = выкл») or no docker binary is configured.
func sweepDockerStore(ctx context.Context, dockerBinary string, policy storagePolicy, journal *storageEvictionJournal, state *sweepWalkState) (int, int64) {
	if dockerBinary == "" {
		return 0, 0
	}
	if policy.DockerContainerTTLHours < 1 && policy.DockerBuildCacheHours < 1 {
		return 0, 0
	}
	removed := 0
	var freed int64
	if policy.DockerContainerTTLHours >= 1 {
		rows, err := storage.ReadDockerSandboxes(ctx, dockerBinary)
		if err != nil {
			slog.Warn("storage sweeper docker ps", "error", err)
		} else {
			cutoff := time.Now().Add(-time.Duration(policy.DockerContainerTTLHours) * time.Hour)
			for _, c := range rows {
				if state.exceeded() {
					break
				}
				if c.State != "exited" || c.FinishedAt == "" {
					continue
				}
				finished, perr := time.Parse(time.RFC3339, c.FinishedAt)
				if perr != nil || finished.After(cutoff) {
					continue
				}
				if err := storage.RemoveDockerContainer(ctx, dockerBinary, c.Name); err != nil {
					// docker rm refuses running containers — the guard that
					// makes a state change between plan and execution safe.
					slog.Warn("storage sweeper docker rm", "container", c.Name, "error", err)
					continue
				}
				removed++
				freed += c.SizeRwBytes
				journal.record(ctx, storageEviction{area: dockerContainerArea, policy: "docker_container_ttl_hours", hours: policy.DockerContainerTTLHours}, c.Name, c.SizeRwBytes)
			}
		}
	}
	if policy.DockerBuildCacheHours >= 1 {
		reclaimed, err := storage.PruneDockerBuildCache(ctx, dockerBinary, time.Duration(policy.DockerBuildCacheHours)*time.Hour)
		if err != nil {
			slog.Warn("storage sweeper builder prune", "error", err)
		} else {
			freed += reclaimed
			journal.record(ctx, storageEviction{area: dockerBuildCacheArea, policy: "docker_build_cache_hours", hours: policy.DockerBuildCacheHours}, "build cache", reclaimed)
		}
	}
	return removed, freed
}

func emitDockerPrunedEvent(ctx context.Context, events sandboxProfileOutbox, pc observation.Context, data map[string]any) {
	emitStorageEvent(ctx, events, "docker/pruned", "docker.pruned", pc, data)
}
