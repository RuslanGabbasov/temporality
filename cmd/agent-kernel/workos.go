package main

// Personal Work OS HTTP surface (docs/personal-work-os-audit.md §4 and §7,
// frozen contract): self-scoped tasks, projects, the supervisor inbox,
// «Мой день» (day/week, blocks, conflicts, review), delegation, the derived
// notifications feed and the unified tag catalog.
//
// Every row is scoped to requestUserID: a task or inbox item of another user
// is never readable or mutable (visibility = owner, creator or participant;
// the store pins row identity where it matters and the handlers pass the
// caller id everywhere).
//
// Meaningful mutations land in the task history (§11.3) via
// RecordWorkTaskEvent: PATCH diffs the old and the new row and emits the
// specific events (status_changed, deadline_changed, assigned, completed, …)
// plus one generic task.updated — or nothing when nothing changed.
//
// «Мой день» is fully deterministic (no LLM): consequences-first focus with
// Russian reasons, blocks/free/load math and replan proposals that the user
// applies selectively.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

// workOSStore is the storage surface this router needs; *workspace.Store
// satisfies it and tests provide fakes.
type workOSStore interface {
	CreateWorkTask(ctx context.Context, t *workspace.WorkTask) error
	GetWorkTask(ctx context.Context, id string) (*workspace.WorkTask, error)
	UpdateWorkTask(ctx context.Context, t *workspace.WorkTask) error
	DeleteWorkTask(ctx context.Context, id string) error
	ListWorkTasks(ctx context.Context, f workspace.WorkTaskFilter) ([]workspace.WorkTask, error)
	CountWorkTasks(ctx context.Context, f workspace.WorkTaskFilter) (int, error)
	ListWorkTaskParticipants(ctx context.Context, taskID string) ([]workspace.WorkTaskParticipant, error)
	AddWorkTaskParticipant(ctx context.Context, p *workspace.WorkTaskParticipant) error
	RemoveWorkTaskParticipant(ctx context.Context, taskID, userID, role string) error
	ListWorkTaskDependencies(ctx context.Context, taskID string) ([]workspace.WorkTaskDependency, error)
	AddWorkTaskDependency(ctx context.Context, d *workspace.WorkTaskDependency) error
	RemoveWorkTaskDependency(ctx context.Context, taskID, linkedTaskID, kind string) error
	RecordWorkTaskEvent(ctx context.Context, e *workspace.WorkTaskEvent) error
	ListWorkTaskEvents(ctx context.Context, taskID string, limit int) ([]workspace.WorkTaskEvent, error)
	CreateWorkProject(ctx context.Context, p *workspace.WorkProject) error
	UpdateWorkProject(ctx context.Context, p *workspace.WorkProject) error
	GetWorkProject(ctx context.Context, id string) (*workspace.WorkProject, error)
	ListWorkProjects(ctx context.Context) ([]workspace.WorkProject, error)
	CreateWorkInboxItem(ctx context.Context, item *workspace.WorkInboxItem) error
	GetWorkInboxItem(ctx context.Context, id string) (*workspace.WorkInboxItem, error)
	ListWorkInboxItems(ctx context.Context, userID, state string) ([]workspace.WorkInboxItem, error)
	UpdateWorkInboxItem(ctx context.Context, item *workspace.WorkInboxItem) error
	ListWorkTaskTags(ctx context.Context, userID string) ([]workspace.ArtifactTagCount, error)
	CreateWorkTaskBlock(ctx context.Context, b *workspace.WorkTaskBlock) error
	ListWorkTaskBlocks(ctx context.Context, taskID string) ([]workspace.WorkTaskBlock, error)
	ListWorkTaskBlocksBetween(ctx context.Context, start, end time.Time) ([]workspace.WorkTaskBlock, error)
	UpdateWorkTaskBlock(ctx context.Context, b *workspace.WorkTaskBlock) error
	DeleteWorkTaskBlock(ctx context.Context, id string) error
	DeleteWorkTaskBlocks(ctx context.Context, taskID string) error
	GetUser(ctx context.Context, id string) (workspace.User, error)
	GetProject(ctx context.Context, id string) (workspace.Project, error)
	CreateTask(ctx context.Context, t *workspace.Task) error
	ListRuns(ctx context.Context, taskID string) ([]workspace.Run, error)
	ListUsers(ctx context.Context) ([]workspace.User, error)
	RecordAccessAudit(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error
}

var _ workOSStore = (*workspace.Store)(nil)

// workOSRoutesDeps carries the wiring; tests inject the analyzer and a fake
// store (the orgRoutesDeps pattern).
type workOSRoutesDeps struct {
	mux         *http.ServeMux
	gate        *controlplane.Gate
	store       workOSStore
	modelClient func(context.Context) (*llm.Client, error)
	analyzer    workOSAnalyzer   // optional; nil → default supervisor-model analyzer
	sagas       workOSSagaLister // optional; nil → the model is shown no sagas
	log         *slog.Logger
}

type workOSRoutes struct {
	store       workOSStore
	analyzer    workOSAnalyzer
	modelClient func(context.Context) (*llm.Client, error)
	sagas       workOSSagaLister
	log         *slog.Logger

	// mu serializes inbox state flips (accept/merge vs. async analysis) and
	// guards the in-flight analysis set and the lazy sweep throttle.
	mu        sync.Mutex
	inflight  map[string]bool
	lastSweep time.Time
}

// registerWorkOSRoutes mounts the Personal Work OS API next to the personal
// brief routes: same gate, same self-scope.
// projectNameFinder is the optional store capability behind the create-time
// name warnings (docs/entity-model.md §9 P1). A narrow optional interface
// keeps in-memory fakes working without implementing the lookup.
type projectNameFinder interface {
	FindProjectByName(ctx context.Context, name string) (workspace.Project, error)
}

// projectNameConflictWarnings warns when a workspace is about to reuse the
// name of an existing classic project — the same-name collision behind the
// «two Omni» stand incident of 2026-12-08. Always returns a non-nil slice.
func projectNameConflictWarnings(ctx context.Context, store any, name string) []string {
	warnings := []string{}
	finder, ok := store.(projectNameFinder)
	if !ok {
		return warnings
	}
	existing, err := finder.FindProjectByName(ctx, name)
	if err != nil || existing.Kind != workspace.ProjectKindProject {
		return warnings
	}
	return append(warnings, fmt.Sprintf("a project named %q already exists (%s) — this workspace will appear next to it in Team OS lists", existing.Name, existing.ID))
}

func registerWorkOSRoutes(mux *http.ServeMux, gate *controlplane.Gate, ws workOSStore,
	modelClient func(context.Context) (*llm.Client, error), sagas workOSSagaLister, log *slog.Logger) {
	registerWorkOSRoutesWith(workOSRoutesDeps{
		mux: mux, gate: gate, store: ws, modelClient: modelClient, sagas: sagas, log: log,
	})
}

func registerWorkOSRoutesWith(deps workOSRoutesDeps) {
	r := &workOSRoutes{store: deps.store, modelClient: deps.modelClient, sagas: deps.sagas, log: deps.log, inflight: map[string]bool{}}
	r.analyzer = deps.analyzer
	if r.analyzer == nil {
		r.analyzer = defaultWorkOSAnalyzer(deps.store, deps.modelClient, deps.log, deps.sagas)
	}
	mux, gate := deps.mux, deps.gate
	r.registerWorkOSDelegationRoutes(mux, gate)

	// ---- Tasks ----

	mux.HandleFunc("GET /v1/dashboard/tasks", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		query := req.URL.Query()
		filter := workspace.WorkTaskFilter{
			UserID:    userID,
			ProjectID: strings.TrimSpace(query.Get("project")),
			SagaID:    strings.TrimSpace(query.Get("saga")),
			Query:     strings.TrimSpace(query.Get("q")),
			Due:       strings.TrimSpace(query.Get("due")),
			Sort:      strings.TrimSpace(query.Get("sort")),
			Limit:     50,
		}
		if s := strings.TrimSpace(query.Get("status")); s != "" {
			for _, part := range strings.Split(s, ",") {
				if part = strings.TrimSpace(part); part != "" {
					filter.Statuses = append(filter.Statuses, part)
				}
			}
		}
		// Tags narrow with AND semantics (the artifact catalog drills down the
		// same way): tag=a,b keeps only tasks carrying both labels. Filter input
		// goes through the same lowercase normalization as stored tags.
		if s := strings.TrimSpace(query.Get("tag")); s != "" {
			for _, part := range strings.Split(s, ",") {
				if part = strings.TrimSpace(part); part != "" {
					filter.Tags = append(filter.Tags, part)
				}
			}
			filter.Tags = workspace.NormalizeWorkTags(filter.Tags)
		}
		// participant narrows to one person's tasks (owner or participant, §7.6).
		filter.ParticipantID = strings.TrimSpace(query.Get("participant"))
		if v := strings.TrimSpace(query.Get("limit")); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				writeError(w, 400, errors.New("limit must be a non-negative integer"))
				return
			}
			filter.Limit = n
		}
		if filter.Limit > 200 {
			filter.Limit = 200
		}
		if v := strings.TrimSpace(query.Get("offset")); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				writeError(w, 400, errors.New("offset must be a non-negative integer"))
				return
			}
			filter.Offset = n
		}
		tasks, err := r.store.ListWorkTasks(req.Context(), filter)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		total, err := r.store.CountWorkTasks(req.Context(), filter)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		names := r.userNames(req.Context())
		fillWorkTaskNames(tasks, names)
		// scope=mine is the same visibility set the store already enforces
		// (owner / creator / participant); scope=all is the identical set.
		writeJSON(w, 200, map[string]any{"tasks": r.taskViews(req.Context(), tasks), "total": total})
	})

	mux.HandleFunc("POST /v1/dashboard/tasks", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		var in workTaskInput
		if err := decodeJSON(w, req, &in); err != nil {
			writeError(w, 400, err)
			return
		}
		task := &workspace.WorkTask{
			ID:       "task-" + shortID(),
			Status:   workspace.WorkStatusReady,
			Priority: "medium",
			OwnerID:  userID, CreatedBy: userID,
			Tags: []string{}, ContextRefs: []workspace.WorkContextRef{}, SourceRefs: []workspace.WorkContextRef{},
		}
		if err := applyWorkTaskInput(task, &in); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		if strings.TrimSpace(task.Title) == "" {
			writeError(w, 422, workOSInvalid("title is required"))
			return
		}
		if err := r.store.CreateWorkTask(req.Context(), task); err != nil {
			writeError(w, 500, err)
			return
		}
		r.recordEvent(req.Context(), userID, task.ID, "task.created", map[string]any{"title": task.Title})
		// Participants ride in the same save as the task (the form's chip row).
		if in.Participants != nil {
			if err := r.syncWorkTaskParticipants(req.Context(), userID, task.ID, *in.Participants); err != nil {
				writeError(w, 500, err)
				return
			}
		}
		_ = r.store.RecordAccessAudit(req.Context(), userID, "work_task.created", "work_task", task.ID,
			map[string]any{"title": task.Title})
		names := r.userNames(req.Context())
		task.OwnerName = names[task.OwnerID]
		writeJSON(w, 201, map[string]any{"task": r.taskView(req.Context(), task)})
	})

	mux.HandleFunc("GET /v1/dashboard/tasks/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		task, ok := r.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		participants, err := r.store.ListWorkTaskParticipants(req.Context(), task.ID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		dependencies, err := r.store.ListWorkTaskDependencies(req.Context(), task.ID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		names := r.userNames(req.Context())
		task.OwnerName = names[task.OwnerID]
		for i := range participants {
			participants[i].Name = names[participants[i].UserID]
		}
		writeJSON(w, 200, map[string]any{"task": r.taskView(req.Context(), task), "participants": participants, "dependencies": dependencies})
	})

	mux.HandleFunc("PATCH /v1/dashboard/tasks/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		task, ok := r.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		var in workTaskInput
		if err := decodeJSON(w, req, &in); err != nil {
			writeError(w, 400, err)
			return
		}
		old := *task
		if err := applyWorkTaskInput(task, &in); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		// Schedule ↔ blocks consistency (§7.2): a scheduled PATCH on a task with
		// explicit blocks replaces the FIRST block's window; without blocks the
		// row stays block-less (the workday renders a synthetic block).
		if in.ScheduledStart != nil || in.ScheduledEnd != nil {
			r.applyScheduleToBlocks(req.Context(), task)
		}
		// Turning blocked fills expectation.blocker from the unfinished
		// dependencies (§7.5) when no blocker was given.
		if task.Status == workspace.WorkStatusBlocked && old.Status != workspace.WorkStatusBlocked {
			r.fillDependencyBlocker(req.Context(), task)
		}
		if err := r.store.UpdateWorkTask(req.Context(), task); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// Participants ride in the same save (nil = untouched, so a PATCH that
		// does not mention them leaves the rows alone).
		if in.Participants != nil {
			if err := r.syncWorkTaskParticipants(req.Context(), userID, task.ID, *in.Participants); err != nil {
				writeError(w, 500, err)
				return
			}
		}
		for _, ev := range workTaskDiffEvents(old, task) {
			r.recordEvent(req.Context(), userID, task.ID, ev.kind, ev.payload)
		}
		// Finishing a task wakes its blocked dependents (§7.5).
		if (task.Status == workspace.WorkStatusDone || task.Status == workspace.WorkStatusCancelled) &&
			old.Status != task.Status {
			r.unblockDependents(req.Context(), userID, task.ID)
		}
		names := r.userNames(req.Context())
		task.OwnerName = names[task.OwnerID]
		writeJSON(w, 200, map[string]any{"task": r.taskView(req.Context(), task)})
	})

	mux.HandleFunc("DELETE /v1/dashboard/tasks/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		task, ok := r.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		if err := r.store.DeleteWorkTask(req.Context(), task.ID); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		_ = r.store.RecordAccessAudit(req.Context(), userID, "work_task.deleted", "work_task", task.ID,
			map[string]any{"title": task.Title})
		writeJSON(w, 200, map[string]any{"deleted": true})
	})

	mux.HandleFunc("GET /v1/dashboard/tasks/{id}/events", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		task, ok := r.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		events, err := r.store.ListWorkTaskEvents(req.Context(), task.ID, 100)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"events": events})
	})

	// ---- Tags (unified catalog with artifacts, §7.1) ----

	mux.HandleFunc("GET /v1/dashboard/tasks/tags", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		tags, err := r.store.ListWorkTaskTags(req.Context(), userID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if tags == nil {
			tags = []workspace.ArtifactTagCount{}
		}
		writeJSON(w, 200, map[string]any{"tags": tags})
	})

	// ---- Time blocks (§7.2): the timeline's source of truth ----

	mux.HandleFunc("GET /v1/dashboard/tasks/{id}/blocks", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		task, ok := r.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		blocks, err := r.store.ListWorkTaskBlocks(req.Context(), task.ID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if blocks == nil {
			blocks = []workspace.WorkTaskBlock{}
		}
		writeJSON(w, 200, map[string]any{"blocks": blocks})
	})

	mux.HandleFunc("POST /v1/dashboard/tasks/{id}/blocks", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		task, ok := r.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		var body struct {
			Start string  `json:"start"`
			End   string  `json:"end"`
			Kind  string  `json:"kind"`
			Note  *string `json:"note"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		start, end, err := workBlockWindow(body.Start, body.End)
		if err != nil {
			writeError(w, 422, err)
			return
		}
		existing, err := r.store.ListWorkTaskBlocks(req.Context(), task.ID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if len(existing) >= workBlockMaxPerTask {
			writeError(w, 422, workOSInvalid(fmt.Sprintf("не больше %d блоков на задачу", workBlockMaxPerTask)))
			return
		}
		block := &workspace.WorkTaskBlock{
			ID: "blk-" + shortID(), TaskID: task.ID, Start: start, End: end,
			Kind: workspace.NormalizeWorkBlockKind(body.Kind),
			Note: workTruncate(derefString(body.Note), workCapValue), CreatedBy: userID,
		}
		if err := r.store.CreateWorkTaskBlock(req.Context(), block); err != nil {
			writeError(w, 500, err)
			return
		}
		r.syncTaskScheduleMirror(req.Context(), userID, task)
		writeJSON(w, 201, map[string]any{"block": block})
	})

	mux.HandleFunc("PATCH /v1/dashboard/blocks/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		block, ok := r.findBlock(req.Context(), req.PathValue("id"))
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		task, ok := r.visibleTask(req.Context(), block.TaskID, userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		var body struct {
			Start *string `json:"start"`
			End   *string `json:"end"`
			Kind  *string `json:"kind"`
			Note  *string `json:"note"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		startRaw := formatTimePtr(&block.Start)
		if body.Start != nil {
			startRaw = *body.Start
		}
		endRaw := formatTimePtr(&block.End)
		if body.End != nil {
			endRaw = *body.End
		}
		start, end, err := workBlockWindow(startRaw, endRaw)
		if err != nil {
			writeError(w, 422, err)
			return
		}
		block.Start, block.End = start, end
		if body.Kind != nil {
			block.Kind = workspace.NormalizeWorkBlockKind(*body.Kind)
		}
		if body.Note != nil {
			block.Note = workTruncate(*body.Note, workCapValue)
		}
		if err := r.store.UpdateWorkTaskBlock(req.Context(), block); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		r.syncTaskScheduleMirror(req.Context(), userID, task)
		writeJSON(w, 200, map[string]any{"block": block})
	})

	mux.HandleFunc("DELETE /v1/dashboard/blocks/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		block, ok := r.findBlock(req.Context(), req.PathValue("id"))
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		task, ok := r.visibleTask(req.Context(), block.TaskID, userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		if err := r.store.DeleteWorkTaskBlock(req.Context(), block.ID); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// The last block deleted clears the mirrored schedule (§7.2).
		r.syncTaskScheduleMirror(req.Context(), userID, task)
		writeJSON(w, 200, map[string]any{"deleted": true})
	})

	// ---- Participants ----

	mux.HandleFunc("GET /v1/dashboard/tasks/{id}/participants", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		task, ok := r.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		participants, err := r.store.ListWorkTaskParticipants(req.Context(), task.ID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		names := r.userNames(req.Context())
		for i := range participants {
			participants[i].Name = names[participants[i].UserID]
		}
		writeJSON(w, 200, map[string]any{"participants": participants})
	})

	mux.HandleFunc("POST /v1/dashboard/tasks/{id}/participants", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		task, ok := r.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		var body struct {
			UserID string `json:"user_id"`
			Role   string `json:"role"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		target := strings.TrimSpace(body.UserID)
		if target == "" {
			writeError(w, 422, workOSInvalid("user_id is required"))
			return
		}
		role := body.Role
		if strings.TrimSpace(role) == "" {
			role = req.URL.Query().Get("role")
		}
		participant := &workspace.WorkTaskParticipant{
			TaskID: task.ID, UserID: target, Role: workspace.NormalizeParticipantRole(role),
			CreatedAt: time.Now().UTC(), CreatedBy: userID,
		}
		if err := r.store.AddWorkTaskParticipant(req.Context(), participant); err != nil {
			writeError(w, 500, err)
			return
		}
		r.recordEvent(req.Context(), userID, task.ID, "task.participant_added",
			map[string]any{"user_id": target, "role": participant.Role})
		names := r.userNames(req.Context())
		participant.Name = names[target]
		writeJSON(w, 201, map[string]any{"participant": participant})
	})

	mux.HandleFunc("DELETE /v1/dashboard/tasks/{id}/participants/{user_id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		task, ok := r.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		err := r.store.RemoveWorkTaskParticipant(req.Context(), task.ID,
			req.PathValue("user_id"), req.URL.Query().Get("role"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"deleted": true})
	})

	// ---- Dependencies ----

	mux.HandleFunc("GET /v1/dashboard/tasks/{id}/dependencies", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		task, ok := r.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		dependencies, err := r.store.ListWorkTaskDependencies(req.Context(), task.ID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"dependencies": dependencies})
	})

	mux.HandleFunc("POST /v1/dashboard/tasks/{id}/dependencies", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		task, ok := r.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		var body struct {
			LinkedTaskID string `json:"linked_task_id"`
			Kind         string `json:"kind"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		linked := strings.TrimSpace(body.LinkedTaskID)
		if linked == "" {
			writeError(w, 422, workOSInvalid("linked_task_id is required"))
			return
		}
		if linked == task.ID {
			writeError(w, 422, workOSInvalid("a task cannot depend on itself"))
			return
		}
		kind := body.Kind
		if strings.TrimSpace(kind) == "" {
			kind = req.URL.Query().Get("kind")
		}
		dependency := &workspace.WorkTaskDependency{
			TaskID: task.ID, LinkedTaskID: linked,
			Kind:      workspace.NormalizeDependencyKind(kind),
			CreatedAt: time.Now().UTC(), CreatedBy: userID,
		}
		if err := r.store.AddWorkTaskDependency(req.Context(), dependency); err != nil {
			writeError(w, 500, err)
			return
		}
		r.recordEvent(req.Context(), userID, task.ID, "task.dependency_created",
			map[string]any{"linked_task_id": linked, "kind": dependency.Kind})
		writeJSON(w, 201, map[string]any{"dependency": dependency})
	})

	mux.HandleFunc("DELETE /v1/dashboard/tasks/{id}/dependencies/{linked_task_id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		task, ok := r.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		err := r.store.RemoveWorkTaskDependency(req.Context(), task.ID,
			req.PathValue("linked_task_id"), req.URL.Query().Get("kind"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"deleted": true})
	})

	// ---- Projects (shared work context; writes need RoleWriter) ----

	mux.HandleFunc("GET /v1/dashboard/projects", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		projects, err := r.store.ListWorkProjects(req.Context())
		if err != nil {
			writeError(w, 500, err)
			return
		}
		names := r.userNames(req.Context())
		for i := range projects {
			projects[i].OwnerName = names[projects[i].OwnerID]
		}
		writeJSON(w, 200, map[string]any{"projects": projects})
	})

	mux.HandleFunc("POST /v1/dashboard/projects", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		var body struct {
			Name        string   `json:"name"`
			Description string   `json:"description"`
			OwnerID     string   `json:"owner_id"`
			Tags        []string `json:"tags"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		name := strings.TrimSpace(body.Name)
		if name == "" {
			writeError(w, 422, workOSInvalid("name is required"))
			return
		}
		owner := strings.TrimSpace(body.OwnerID)
		if owner == "" {
			owner = userID
		}
		tags := body.Tags
		if tags == nil {
			tags = []string{}
		}
		project := &workspace.WorkProject{
			// Same id convention as POST /v1/workspace/projects (main.go).
			ID: slugify(name), Name: name, Description: strings.TrimSpace(body.Description),
			OwnerID: owner, Tags: tags,
			ContextRefs: []workspace.WorkContextRef{}, RelatedProjects: []string{},
		}
		if err := r.store.CreateWorkProject(req.Context(), project); err != nil {
			writeError(w, 409, err)
			return
		}
		r.recordEvent(req.Context(), userID, project.ID, "project.created", map[string]any{"name": project.Name})
		names := r.userNames(req.Context())
		project.OwnerName = names[project.OwnerID]
		// P1 (docs/entity-model.md §9): the created row is a workspace-kind
		// row; a name shared with a classic project is the collision to surface.
		warnings := projectNameConflictWarnings(req.Context(), r.store, name)
		writeJSON(w, 201, map[string]any{"project": project, "warnings": warnings})
	})

	mux.HandleFunc("GET /v1/dashboard/projects/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		project, err := r.store.GetWorkProject(req.Context(), req.PathValue("id"))
		if err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		names := r.userNames(req.Context())
		project.OwnerName = names[project.OwnerID]
		writeJSON(w, 200, map[string]any{"project": project})
	})

	mux.HandleFunc("PATCH /v1/dashboard/projects/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		project, err := r.store.GetWorkProject(req.Context(), req.PathValue("id"))
		if err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		var body struct {
			Name            *string                     `json:"name"`
			Description     *string                     `json:"description"`
			OwnerID         *string                     `json:"owner_id"`
			Status          *string                     `json:"status"`
			Tags            *[]string                   `json:"tags"`
			ContextRefs     *[]workspace.WorkContextRef `json:"context_refs"`
			RelatedProjects *[]string                   `json:"related_projects"`
			Archived        *bool                       `json:"archived"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		changed := []string{}
		if body.Name != nil {
			name := strings.TrimSpace(*body.Name)
			if name == "" {
				writeError(w, 422, workOSInvalid("name must not be empty"))
				return
			}
			if name != project.Name {
				project.Name = name
				changed = append(changed, "name")
			}
		}
		if body.Description != nil && *body.Description != project.Description {
			project.Description = strings.TrimSpace(*body.Description)
			changed = append(changed, "description")
		}
		if body.OwnerID != nil {
			owner := strings.TrimSpace(*body.OwnerID)
			if owner == "" {
				writeError(w, 422, workOSInvalid("owner_id must not be empty"))
				return
			}
			if owner != project.OwnerID {
				project.OwnerID = owner
				changed = append(changed, "owner_id")
			}
		}
		if body.Status != nil {
			status := normalizeWorkProjectStatus(*body.Status)
			if status != project.Status {
				project.Status = status
				changed = append(changed, "status")
			}
		}
		if body.Tags != nil && !reflect.DeepEqual(*body.Tags, project.Tags) {
			project.Tags = *body.Tags
			if project.Tags == nil {
				project.Tags = []string{}
			}
			changed = append(changed, "tags")
		}
		if body.ContextRefs != nil && !reflect.DeepEqual(*body.ContextRefs, project.ContextRefs) {
			project.ContextRefs = *body.ContextRefs
			if project.ContextRefs == nil {
				project.ContextRefs = []workspace.WorkContextRef{}
			}
			changed = append(changed, "context_refs")
		}
		if body.RelatedProjects != nil && !reflect.DeepEqual(*body.RelatedProjects, project.RelatedProjects) {
			project.RelatedProjects = *body.RelatedProjects
			if project.RelatedProjects == nil {
				project.RelatedProjects = []string{}
			}
			changed = append(changed, "related_projects")
		}
		if body.Archived != nil && *body.Archived != project.Archived {
			project.Archived = *body.Archived
			changed = append(changed, "archived")
		}
		if len(changed) == 0 {
			names := r.userNames(req.Context())
			project.OwnerName = names[project.OwnerID]
			writeJSON(w, 200, map[string]any{"project": project})
			return
		}
		if err := r.store.UpdateWorkProject(req.Context(), project); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		r.recordEvent(req.Context(), userID, project.ID, "project.updated", map[string]any{"fields": changed})
		names := r.userNames(req.Context())
		project.OwnerName = names[project.OwnerID]
		writeJSON(w, 200, map[string]any{"project": project})
	})

	// ---- Inbox (supervisor proposals) ----

	mux.HandleFunc("POST /v1/dashboard/inbox", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		var body struct {
			Text        string `json:"text"`
			SourceKind  string `json:"source_kind"`
			SourceRef   string `json:"source_ref"`
			SourceTitle string `json:"source_title"`
			GroupKey    string `json:"group_key"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		text := strings.TrimSpace(body.Text)
		if text == "" {
			writeError(w, 422, workOSInvalid("text is required"))
			return
		}
		sourceKind := strings.TrimSpace(body.SourceKind)
		if sourceKind == "" {
			sourceKind = "message"
		}
		item := &workspace.WorkInboxItem{
			ID: "wi-" + shortID(), UserID: userID, Text: text,
			State:       workspace.WorkInboxProcessing,
			SourceKind:  workTruncate(sourceKind, 64),
			SourceRef:   workTruncate(body.SourceRef, workCapRef),
			SourceTitle: workTruncate(body.SourceTitle, workCapTitle),
			GroupKey:    workTruncate(body.GroupKey, 128),
		}
		if err := r.store.CreateWorkInboxItem(req.Context(), item); err != nil {
			writeError(w, 500, err)
			return
		}
		// 202 + async analysis: the UI never waits for an LLM call (§11.4).
		r.analyzeInboxAsync(item.ID, userID)
		writeJSON(w, 202, map[string]any{"item": item})
	})

	mux.HandleFunc("GET /v1/dashboard/inbox", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		state := strings.TrimSpace(req.URL.Query().Get("state"))
		if state == "" {
			state = "open"
		}
		// Lazy recovery: anything stuck in processing gets re-analyzed.
		r.requeueStuckInbox(req.Context(), userID)
		items, err := r.store.ListWorkInboxItems(req.Context(), userID, state)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if group := strings.TrimSpace(req.URL.Query().Get("group")); group != "" {
			filtered := []workspace.WorkInboxItem{}
			for _, item := range items {
				if item.GroupKey == group {
					filtered = append(filtered, item)
				}
			}
			items = filtered
		}
		writeJSON(w, 200, map[string]any{"items": items})
	})

	mux.HandleFunc("POST /v1/dashboard/inbox/{id}/accept", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		var body struct {
			Task         *workTaskInput          `json:"task"`
			CreateNew    bool                    `json:"create_new"`
			Participants *[]workParticipantInput `json:"participants"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		item, task, status, err := r.doAccept(req.Context(), userID, req.PathValue("id"), body.Task, body.Participants, body.CreateNew)
		if err != nil {
			writeError(w, status, err)
			return
		}
		names := r.userNames(req.Context())
		var view any
		if task != nil {
			task.OwnerName = names[task.OwnerID]
			view = r.taskView(req.Context(), task)
		}
		writeJSON(w, status, map[string]any{"item": item, "task": view})
	})

	mux.HandleFunc("POST /v1/dashboard/inbox/{id}/reject", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		var body struct {
			Reason string `json:"reason"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		item, status, err := r.doDecide(req.Context(), userID, req.PathValue("id"), workspace.WorkInboxRejected,
			workTruncate(body.Reason, workCapValue))
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, status, map[string]any{"item": item})
	})

	mux.HandleFunc("POST /v1/dashboard/inbox/{id}/defer", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		var body struct {
			Until string `json:"until"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		item, status, err := r.doDecide(req.Context(), userID, req.PathValue("id"), workspace.WorkInboxDeferred,
			workTruncate(body.Until, workCapValue))
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, status, map[string]any{"item": item})
	})

	mux.HandleFunc("POST /v1/dashboard/inbox/{id}/merge", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		var body struct {
			TaskID string `json:"task_id"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		item, task, status, err := r.doMerge(req.Context(), userID, req.PathValue("id"), strings.TrimSpace(body.TaskID))
		if err != nil {
			writeError(w, status, err)
			return
		}
		names := r.userNames(req.Context())
		var view any
		if task != nil {
			task.OwnerName = names[task.OwnerID]
			view = r.taskView(req.Context(), task)
		}
		writeJSON(w, status, map[string]any{"item": item, "task": view})
	})

	mux.HandleFunc("POST /v1/dashboard/inbox/{id}/clarify", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		var body struct {
			Answer string `json:"answer"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		answer := strings.TrimSpace(body.Answer)
		if answer == "" {
			writeError(w, 422, workOSInvalid("answer is required"))
			return
		}
		item, status, err := r.doClarify(req.Context(), userID, req.PathValue("id"), answer)
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, status, map[string]any{"item": item})
	})

	mux.HandleFunc("POST /v1/dashboard/inbox/{id}/retry", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		item, status, err := r.doRetry(req.Context(), userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, status, map[string]any{"item": item})
	})

	// ---- «Мой день» (deterministic) ----

	mux.HandleFunc("GET /v1/dashboard/workday", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		loc, err := workdayTZParam(req.URL.Query().Get("tz"))
		if err != nil {
			writeError(w, 400, err)
			return
		}
		date, err := workdayDateParam(req, loc)
		if err != nil {
			writeError(w, 400, err)
			return
		}
		// Lazy delegation sweep (§7.4): the day view is where results surface.
		r.sweepDelegationsLazy(req.Context())
		// First-view calendar fill (§8.3): a user's never-synced calendars fetch
		// in the background so «Мой день» is not empty on the very first visit.
		TriggerCalendarSyncLazy(req.Context(), r.log, userID)
		switch strings.TrimSpace(req.URL.Query().Get("span")) {
		case "", "day":
			view, err := r.buildWorkdayView(req.Context(), userID, date, loc)
			if err != nil {
				writeError(w, 500, err)
				return
			}
			writeJSON(w, 200, view)
		case "week":
			week, err := r.buildWorkdayWeek(req.Context(), userID, date, loc)
			if err != nil {
				writeError(w, 500, err)
				return
			}
			writeJSON(w, 200, week)
		default:
			writeError(w, 400, errors.New("span must be day or week"))
		}
	})

	mux.HandleFunc("GET /v1/dashboard/workday/review", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		loc, err := workdayTZParam(req.URL.Query().Get("tz"))
		if err != nil {
			writeError(w, 400, err)
			return
		}
		date, err := workdayDateParam(req, loc)
		if err != nil {
			writeError(w, 400, err)
			return
		}
		view, err := r.buildWorkReview(req.Context(), userID, date, loc)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, view)
	})

	mux.HandleFunc("GET /v1/dashboard/notifications", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		writeJSON(w, 200, map[string]any{
			"notifications": r.buildNotifications(req.Context(), userID, time.Now().UTC()),
		})
	})

	mux.HandleFunc("POST /v1/dashboard/workday/replan", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		var body struct {
			Date string `json:"date"`
			Tz   string `json:"tz"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		loc, err := workdayTZParam(body.Tz)
		if err != nil {
			writeError(w, 400, err)
			return
		}
		date := strings.TrimSpace(body.Date)
		if date == "" {
			date = time.Now().In(loc).Format("2006-01-02")
		}
		if _, err := time.Parse("2006-01-02", date); err != nil {
			writeError(w, 400, errors.New("date must be YYYY-MM-DD"))
			return
		}
		proposals, err := r.buildWorkdayReplan(req.Context(), userID, date, loc)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"proposals": proposals})
	})

	mux.HandleFunc("POST /v1/dashboard/workday/replan/apply", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		var body struct {
			Proposals []WorkReplanProposal `json:"proposals"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		updated, status, err := r.applyWorkdayProposals(req.Context(), userID, body.Proposals)
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, 200, map[string]any{"updated": updated})
	})
}

// ---- request shaping ----

// errWorkOSValidation marks client mistakes: 422 on the wire.
var errWorkOSValidation = errors.New("invalid request")

func workOSInvalid(msg string) error {
	return fmt.Errorf("%w: %s", errWorkOSValidation, msg)
}

func workOSErrStatus(err error) int {
	switch {
	case errors.Is(err, workspace.ErrNotFound):
		return 404
	case errors.Is(err, workspace.ErrConflict):
		return 409
	case errors.Is(err, errWorkOSValidation):
		return 422
	default:
		return 500
	}
}

// parseWorkTimeValue accepts RFC3339, and — when allowDateOnly — a bare
// YYYY-MM-DD that means 18:00 UTC of that day. Empty parses to nil.
func parseWorkTimeValue(s string, allowDateOnly bool) (*time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	if ts, err := time.Parse(time.RFC3339, s); err == nil {
		u := ts.UTC()
		return &u, nil
	}
	if allowDateOnly {
		if d, err := time.Parse("2006-01-02", s); err == nil {
			u := time.Date(d.Year(), d.Month(), d.Day(), 18, 0, 0, 0, time.UTC)
			return &u, nil
		}
	}
	what := "RFC3339"
	if allowDateOnly {
		what = "RFC3339 or YYYY-MM-DD"
	}
	return nil, fmt.Errorf("must be %s", what)
}

// workExpectationInput and workDelegationInput mirror the stored JSON shapes
// with string timestamps: date-only values must parse (see parseWorkTimeValue).
type workExpectationInput struct {
	ExpectedResult string  `json:"expected_result"`
	ExpectedAt     *string `json:"expected_at"`
	NextEvent      string  `json:"next_event"`
	Blocker        string  `json:"blocker"`
}

type workDelegationInput struct {
	Kind            string  `json:"kind"`
	AgentID         string  `json:"agent_id"`
	UserID          string  `json:"user_id"`
	RunID           string  `json:"run_id"`
	WorkspaceTaskID string  `json:"workspace_task_id"`
	RequestedAt     *string `json:"requested_at"`
	ExpectedResult  string  `json:"expected_result"`
}

// workTaskInput is the subset-of-Task body of POST/PATCH/accept: every field
// optional (nil = untouched), title required on create.
type workTaskInput struct {
	Title            *string                     `json:"title"`
	Description      *string                     `json:"description"`
	Intent           *string                     `json:"intent"`
	Status           *string                     `json:"status"`
	Priority         *string                     `json:"priority"`
	OwnerID          *string                     `json:"owner_id"`
	Deadline         *string                     `json:"deadline"`
	DeadlineType     *string                     `json:"deadline_type"`
	ScheduledStart   *string                     `json:"scheduled_start"`
	ScheduledEnd     *string                     `json:"scheduled_end"`
	EstimatedMinutes *int                        `json:"estimated_minutes"`
	ActualMinutes    *int                        `json:"actual_minutes"`
	CompletedAt      *string                     `json:"completed_at"`
	ProjectID        *string                     `json:"project_id"`
	SagaID           *string                     `json:"saga_id"`
	ParentTaskID     *string                     `json:"parent_task_id"`
	Tags             *[]string                   `json:"tags"`
	ContextRefs      *[]workspace.WorkContextRef `json:"context_refs"`
	SourceRefs       *[]workspace.WorkContextRef `json:"source_refs"`
	Expectation      *workExpectationInput       `json:"expectation"`
	Delegation       *workDelegationInput        `json:"delegation"`
	// Participants is the FULL set the save carries (create and edit alike):
	// the form's chip row is what the user sees, so it is what gets stored.
	// nil = untouched (a PATCH that does not speak about participants leaves
	// them alone); an empty slice clears them.
	Participants *[]workParticipantInput `json:"participants"`
	Sort         *int                     `json:"sort"`
}

// workParticipantInput is one participant the user confirmed on accept
// (redesign §4.4): the chip row sends back the proposed names the user kept.
// It only gates what the proposal already offers — it never adds a person the
// model did not suggest — and may override the proposed role.
type workParticipantInput struct {
	UserID string `json:"user_id"`
	Role   string `json:"role"`
}

// syncWorkTaskParticipants makes the task's participant rows match the saved
// set: missing ones are added, absent ones removed. The owner is not a
// participant row (owner_id is the single source of truth, redesign §4.4), so
// it is skipped. Errors are returned whole — a half-applied set is worse than
// a clear refusal.
func (r *workOSRoutes) syncWorkTaskParticipants(ctx context.Context, userID, taskID string, in []workParticipantInput) error {
	current, err := r.store.ListWorkTaskParticipants(ctx, taskID)
	if err != nil {
		return err
	}
	wanted := map[string]string{} // user_id → role
	for _, p := range in {
		id := strings.TrimSpace(p.UserID)
		if id == "" {
			continue
		}
		role := workspace.NormalizeParticipantRole(p.Role)
		if role == "owner" {
			role = "contributor" // the owner lives in owner_id, not here
		}
		wanted[id+"\x00"+role] = role
	}
	existing := map[string]bool{}
	for _, p := range current {
		existing[p.UserID+"\x00"+p.Role] = true
	}
	for _, p := range current {
		key := p.UserID + "\x00" + p.Role
		if _, keep := wanted[key]; !keep {
			if err := r.store.RemoveWorkTaskParticipant(ctx, taskID, p.UserID, p.Role); err != nil {
				return err
			}
		}
	}
	for key := range wanted {
		parts := strings.SplitN(key, "\x00", 2)
		if !existing[key] {
			p := &workspace.WorkTaskParticipant{
				TaskID: taskID, UserID: parts[0], Role: parts[1],
				CreatedAt: time.Now().UTC(), CreatedBy: userID,
			}
			if err := r.store.AddWorkTaskParticipant(ctx, p); err != nil {
				return err
			}
		}
	}
	return nil
}

// applyWorkTaskInput writes the input onto the row. Status→done stamps
// completed_at (unless provided), leaving done clears it (audit §4).
func applyWorkTaskInput(t *workspace.WorkTask, in *workTaskInput) error {
	if in == nil {
		return nil
	}
	oldStatus := t.Status
	if in.Title != nil {
		title := strings.TrimSpace(*in.Title)
		if title == "" {
			return workOSInvalid("title must not be empty")
		}
		t.Title = title
	}
	if in.Description != nil {
		t.Description = strings.TrimSpace(*in.Description)
	}
	if in.Intent != nil {
		t.Intent = strings.TrimSpace(*in.Intent)
	}
	if in.Status != nil {
		t.Status = workspace.NormalizeWorkStatus(*in.Status)
	}
	if in.Priority != nil {
		t.Priority = workspace.NormalizeWorkPriority(*in.Priority)
	}
	if in.OwnerID != nil {
		owner := strings.TrimSpace(*in.OwnerID)
		if owner == "" {
			return workOSInvalid("owner_id must not be empty")
		}
		t.OwnerID = owner
	}
	if in.Deadline != nil {
		deadline, err := parseWorkTimeValue(*in.Deadline, true)
		if err != nil {
			return workOSInvalid("deadline: " + err.Error())
		}
		t.Deadline = deadline
	}
	if in.DeadlineType != nil {
		t.DeadlineType = workspace.NormalizeDeadlineType(*in.DeadlineType)
	} else if in.Deadline != nil {
		if t.Deadline == nil {
			t.DeadlineType = "none"
		} else if t.DeadlineType == "" || t.DeadlineType == "none" {
			// A date the user typed is a real target, not a loose hint.
			t.DeadlineType = "target"
		}
	}
	if in.ScheduledStart != nil {
		start, err := parseWorkTimeValue(*in.ScheduledStart, false)
		if err != nil {
			return workOSInvalid("scheduled_start: " + err.Error())
		}
		t.ScheduledStart = start
	}
	if in.ScheduledEnd != nil {
		end, err := parseWorkTimeValue(*in.ScheduledEnd, false)
		if err != nil {
			return workOSInvalid("scheduled_end: " + err.Error())
		}
		t.ScheduledEnd = end
	}
	if in.EstimatedMinutes != nil {
		if *in.EstimatedMinutes < 0 {
			return workOSInvalid("estimated_minutes must be >= 0")
		}
		t.EstimatedMinutes = in.EstimatedMinutes
	}
	if in.ActualMinutes != nil {
		if *in.ActualMinutes < 0 {
			return workOSInvalid("actual_minutes must be >= 0")
		}
		t.ActualMinutes = in.ActualMinutes
	}
	if in.ProjectID != nil {
		t.ProjectID = strings.TrimSpace(*in.ProjectID)
	}
	if in.SagaID != nil {
		t.SagaID = strings.TrimSpace(*in.SagaID)
	}
	if in.ParentTaskID != nil {
		t.ParentTaskID = strings.TrimSpace(*in.ParentTaskID)
	}
	if in.Tags != nil {
		tags := []string{}
		for _, tag := range *in.Tags {
			if tag = strings.TrimSpace(tag); tag != "" {
				tags = append(tags, tag)
			}
		}
		t.Tags = tags
	}
	if in.ContextRefs != nil {
		t.ContextRefs = *in.ContextRefs
		if t.ContextRefs == nil {
			t.ContextRefs = []workspace.WorkContextRef{}
		}
	}
	if in.SourceRefs != nil {
		t.SourceRefs = *in.SourceRefs
		if t.SourceRefs == nil {
			t.SourceRefs = []workspace.WorkContextRef{}
		}
	}
	if in.Expectation != nil {
		expected, err := parseWorkTimeValue(derefString(in.Expectation.ExpectedAt), true)
		if err != nil {
			return workOSInvalid("expectation.expected_at: " + err.Error())
		}
		t.Expectation = &workspace.WorkExpectation{
			ExpectedResult: strings.TrimSpace(in.Expectation.ExpectedResult),
			ExpectedAt:     expected,
			NextEvent:      strings.TrimSpace(in.Expectation.NextEvent),
			Blocker:        strings.TrimSpace(in.Expectation.Blocker),
		}
	}
	if in.Delegation != nil {
		requested, err := parseWorkTimeValue(derefString(in.Delegation.RequestedAt), true)
		if err != nil {
			return workOSInvalid("delegation.requested_at: " + err.Error())
		}
		t.Delegation = &workspace.WorkDelegation{
			Kind:            strings.TrimSpace(in.Delegation.Kind),
			AgentID:         strings.TrimSpace(in.Delegation.AgentID),
			UserID:          strings.TrimSpace(in.Delegation.UserID),
			RunID:           strings.TrimSpace(in.Delegation.RunID),
			WorkspaceTaskID: strings.TrimSpace(in.Delegation.WorkspaceTaskID),
			RequestedAt:     requested,
			ExpectedResult:  strings.TrimSpace(in.Delegation.ExpectedResult),
		}
	}
	if in.Sort != nil {
		t.Sort = *in.Sort
	}
	if in.CompletedAt != nil {
		completed, err := parseWorkTimeValue(*in.CompletedAt, true)
		if err != nil {
			return workOSInvalid("completed_at: " + err.Error())
		}
		t.CompletedAt = completed
	} else {
		switch {
		case t.Status == workspace.WorkStatusDone && oldStatus != workspace.WorkStatusDone:
			now := time.Now().UTC()
			t.CompletedAt = &now
		case t.Status != workspace.WorkStatusDone && oldStatus == workspace.WorkStatusDone:
			t.CompletedAt = nil
		}
	}
	return nil
}

// workEventDraft is one history entry to record after a successful write.
type workEventDraft struct {
	kind    string
	payload map[string]any
}

// workTaskDiffEvents turns an old→new task diff into the §11.3 vocabulary:
// specific events per meaningful change plus one generic task.updated for
// everything else — and nothing at all when the row did not move.
func workTaskDiffEvents(old workspace.WorkTask, t *workspace.WorkTask) []workEventDraft {
	events := []workEventDraft{}
	if old.Status != t.Status {
		events = append(events, workEventDraft{"task.status_changed",
			map[string]any{"from": old.Status, "to": t.Status}})
		switch t.Status {
		case workspace.WorkStatusDone:
			events = append(events, workEventDraft{"task.completed", map[string]any{}})
		case workspace.WorkStatusCancelled:
			events = append(events, workEventDraft{"task.cancelled", map[string]any{}})
		case workspace.WorkStatusBlocked:
			events = append(events, workEventDraft{"task.blocked", map[string]any{}})
		case workspace.WorkStatusReview:
			events = append(events, workEventDraft{"task.review_requested", map[string]any{}})
		}
		if old.Status == workspace.WorkStatusBlocked {
			events = append(events, workEventDraft{"task.unblocked", map[string]any{}})
		}
	}
	if !equalTimePtr(old.Deadline, t.Deadline) {
		events = append(events, workEventDraft{"task.deadline_changed",
			map[string]any{"from": formatTimePtr(old.Deadline), "to": formatTimePtr(t.Deadline)}})
	}
	if old.OwnerID != t.OwnerID {
		events = append(events, workEventDraft{"task.assigned",
			map[string]any{"from": old.OwnerID, "to": t.OwnerID}})
	}
	generic := []string{}
	if old.Title != t.Title {
		generic = append(generic, "title")
	}
	if old.Description != t.Description {
		generic = append(generic, "description")
	}
	if old.Intent != t.Intent {
		generic = append(generic, "intent")
	}
	if old.Priority != t.Priority {
		generic = append(generic, "priority")
	}
	if old.DeadlineType != t.DeadlineType {
		generic = append(generic, "deadline_type")
	}
	if !equalTimePtr(old.ScheduledStart, t.ScheduledStart) {
		generic = append(generic, "scheduled_start")
	}
	if !equalTimePtr(old.ScheduledEnd, t.ScheduledEnd) {
		generic = append(generic, "scheduled_end")
	}
	if !equalIntPtr(old.EstimatedMinutes, t.EstimatedMinutes) {
		generic = append(generic, "estimated_minutes")
	}
	if !equalIntPtr(old.ActualMinutes, t.ActualMinutes) {
		generic = append(generic, "actual_minutes")
	}
	if old.ProjectID != t.ProjectID {
		generic = append(generic, "project_id")
	}
	if old.SagaID != t.SagaID {
		generic = append(generic, "saga_id")
	}
	if old.ParentTaskID != t.ParentTaskID {
		generic = append(generic, "parent_task_id")
	}
	if !reflect.DeepEqual(old.Tags, t.Tags) {
		generic = append(generic, "tags")
	}
	if !reflect.DeepEqual(old.ContextRefs, t.ContextRefs) {
		generic = append(generic, "context_refs")
	}
	if !reflect.DeepEqual(old.SourceRefs, t.SourceRefs) {
		generic = append(generic, "source_refs")
	}
	if !reflect.DeepEqual(old.Expectation, t.Expectation) {
		generic = append(generic, "expectation")
	}
	if !reflect.DeepEqual(old.Delegation, t.Delegation) {
		generic = append(generic, "delegation")
	}
	if old.Sort != t.Sort {
		generic = append(generic, "sort")
	}
	// completed_at follows the status flip — it is not a standalone edit.
	if old.Status == t.Status && !equalTimePtr(old.CompletedAt, t.CompletedAt) {
		generic = append(generic, "completed_at")
	}
	if len(generic) > 0 {
		events = append(events, workEventDraft{"task.updated", map[string]any{"fields": generic}})
	}
	return events
}

func equalTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func equalIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func formatTimePtr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func normalizeWorkProjectStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "active", "paused", "done":
		return strings.ToLower(strings.TrimSpace(s))
	default:
		return "active"
	}
}

// ---- visibility and names ----

// visibleTask loads a task and enforces the personal scope manually: owner,
// creator or participant — everybody else gets a 404 like a missing row.
func (r *workOSRoutes) visibleTask(ctx context.Context, taskID, userID string) (*workspace.WorkTask, bool) {
	task, err := r.store.GetWorkTask(ctx, taskID)
	if err != nil {
		return nil, false
	}
	if task.OwnerID == userID || task.CreatedBy == userID {
		return task, true
	}
	participants, err := r.store.ListWorkTaskParticipants(ctx, task.ID)
	if err != nil {
		return nil, false
	}
	for _, p := range participants {
		if p.UserID == userID {
			return task, true
		}
	}
	return nil, false
}

// userNames maps user ids to display names for owner_name / name fields.
func (r *workOSRoutes) userNames(ctx context.Context) map[string]string {
	names := map[string]string{}
	users, err := r.store.ListUsers(ctx)
	if err != nil {
		return names
	}
	for _, u := range users {
		names[u.ID] = u.Name
	}
	return names
}

func fillWorkTaskNames(tasks []workspace.WorkTask, names map[string]string) {
	for i := range tasks {
		tasks[i].OwnerName = names[tasks[i].OwnerID]
	}
}

func (r *workOSRoutes) recordEvent(ctx context.Context, actor, taskID, kind string, payload map[string]any) {
	raw, _ := json.Marshal(payload)
	if err := r.store.RecordWorkTaskEvent(ctx, &workspace.WorkTaskEvent{
		TaskID: taskID, Actor: actor, Kind: kind, Payload: raw,
	}); err != nil && r.log != nil {
		r.log.Warn("work task event", "task", taskID, "kind", kind, "error", err)
	}
}

// ---- time blocks and dependency control (audit §7.2, §7.5) ----

const (
	workBlockMaxDuration = 24 * time.Hour
	workBlockMaxPerTask  = 64
)

// workBlockWindow parses and validates one block window: RFC3339 bounds, end
// after start, at most 24 hours long.
func workBlockWindow(startRaw, endRaw string) (time.Time, time.Time, error) {
	start, err := parseWorkTimeValue(startRaw, false)
	if err != nil || start == nil {
		return time.Time{}, time.Time{}, workOSInvalid("start: требуется RFC3339")
	}
	end, err := parseWorkTimeValue(endRaw, false)
	if err != nil || end == nil {
		return time.Time{}, time.Time{}, workOSInvalid("end: требуется RFC3339")
	}
	if !end.After(*start) {
		return time.Time{}, time.Time{}, workOSInvalid("end должен быть позже start")
	}
	if end.Sub(*start) > workBlockMaxDuration {
		return time.Time{}, time.Time{}, workOSInvalid("блок не может длиться больше 24 часов")
	}
	return start.UTC(), end.UTC(), nil
}

// findBlock resolves a block id to its row. The frozen store lists blocks by
// task or by window — an unbounded window lists everything and we pick.
func (r *workOSRoutes) findBlock(ctx context.Context, id string) (*workspace.WorkTaskBlock, bool) {
	rows, err := r.store.ListWorkTaskBlocksBetween(ctx,
		time.Time{}, time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC))
	if err != nil {
		return nil, false
	}
	for i := range rows {
		if rows[i].ID == id {
			return &rows[i], true
		}
	}
	return nil, false
}

// syncTaskScheduleMirror re-mirrors scheduled_start/scheduled_end from the
// FIRST (earliest) block after a block mutation (§7.2) and lifts ready →
// scheduled; with the last block gone the mirrored schedule is cleared.
func (r *workOSRoutes) syncTaskScheduleMirror(ctx context.Context, actor string, task *workspace.WorkTask) {
	blocks, err := r.store.ListWorkTaskBlocks(ctx, task.ID)
	if err != nil {
		return
	}
	old := *task
	if len(blocks) == 0 {
		task.ScheduledStart, task.ScheduledEnd = nil, nil
	} else {
		start, end := blocks[0].Start.UTC(), blocks[0].End.UTC()
		task.ScheduledStart, task.ScheduledEnd = &start, &end
		if task.Status == workspace.WorkStatusReady {
			task.Status = workspace.WorkStatusScheduled
		}
	}
	if equalTimePtr(old.ScheduledStart, task.ScheduledStart) &&
		equalTimePtr(old.ScheduledEnd, task.ScheduledEnd) && old.Status == task.Status {
		return
	}
	if err := r.store.UpdateWorkTask(ctx, task); err != nil {
		if r.log != nil {
			r.log.Warn("work block mirror", "task", task.ID, "error", err)
		}
		return
	}
	for _, ev := range workTaskDiffEvents(old, task) {
		r.recordEvent(ctx, actor, task.ID, ev.kind, ev.payload)
	}
}

// applyScheduleToBlocks keeps the block table and the mirrored schedule
// consistent (§7.2): a scheduled PATCH on a task WITH explicit blocks replaces
// the FIRST block's window instead of drifting away from it. A task without
// blocks stays block-less (the workday renders a synthetic block). Clearing
// (or invalidating) the window drops the blocks — they cannot mirror nothing.
func (r *workOSRoutes) applyScheduleToBlocks(ctx context.Context, task *workspace.WorkTask) {
	blocks, err := r.store.ListWorkTaskBlocks(ctx, task.ID)
	if err != nil || len(blocks) == 0 {
		return
	}
	if task.ScheduledStart == nil || task.ScheduledEnd == nil || !task.ScheduledEnd.After(*task.ScheduledStart) {
		if err := r.store.DeleteWorkTaskBlocks(ctx, task.ID); err != nil && r.log != nil {
			r.log.Warn("work schedule clear: drop blocks", "task", task.ID, "error", err)
		}
		task.ScheduledStart, task.ScheduledEnd = nil, nil
		return
	}
	first := blocks[0] // time order — the mirror source
	first.Start, first.End = task.ScheduledStart.UTC(), task.ScheduledEnd.UTC()
	if err := r.store.UpdateWorkTaskBlock(ctx, &first); err != nil && r.log != nil {
		r.log.Warn("work schedule mirror: replace first block", "task", task.ID, "error", err)
	}
}

// fillDependencyBlocker fills expectation.blocker with the titles of the
// unfinished dependencies when the task turns blocked (§7.5):
// «Ожидает: …» — only when no blocker was given.
func (r *workOSRoutes) fillDependencyBlocker(ctx context.Context, task *workspace.WorkTask) {
	if task.Status != workspace.WorkStatusBlocked {
		return
	}
	if task.Expectation != nil && strings.TrimSpace(task.Expectation.Blocker) != "" {
		return
	}
	deps, err := r.store.ListWorkTaskDependencies(ctx, task.ID)
	if err != nil {
		return
	}
	waiting := []string{}
	for _, d := range deps {
		if d.Kind != "blocks" && d.Kind != "depends_on" {
			continue
		}
		linked, err := r.store.GetWorkTask(ctx, d.LinkedTaskID)
		if err != nil || !workdayActive(linked) {
			continue
		}
		title := workTruncate(linked.Title, 120)
		if title == "" {
			continue
		}
		duplicate := false
		for _, seen := range waiting {
			if seen == title {
				duplicate = true
				break
			}
		}
		if !duplicate {
			waiting = append(waiting, title)
		}
	}
	if len(waiting) == 0 {
		return
	}
	if task.Expectation == nil {
		task.Expectation = &workspace.WorkExpectation{}
	}
	task.Expectation.Blocker = workTruncate("Ожидает: "+strings.Join(waiting, ", "), workCapValue)
}

// unblockDependents wakes the blocked tasks that wait on the finished one
// (§7.5): dependency rows linked_task_id = T with kind blocks/depends_on.
// The reverse lookup walks the (rare) blocked tasks — the frozen store keeps
// an index on linked_task_id but exposes no reverse listing.
func (r *workOSRoutes) unblockDependents(ctx context.Context, actor, taskID string) {
	users, err := r.store.ListUsers(ctx)
	if err != nil {
		return
	}
	seen := map[string]bool{}
	for _, u := range users {
		blocked, err := r.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{
			UserID: u.ID, Statuses: []string{workspace.WorkStatusBlocked}, Limit: 500,
		})
		if err != nil {
			continue
		}
		for i := range blocked {
			candidate := blocked[i]
			if seen[candidate.ID] {
				continue
			}
			seen[candidate.ID] = true
			deps, err := r.store.ListWorkTaskDependencies(ctx, candidate.ID)
			if err != nil {
				continue
			}
			wakes := false
			for _, d := range deps {
				if d.LinkedTaskID == taskID && (d.Kind == "blocks" || d.Kind == "depends_on") {
					wakes = true
					break
				}
			}
			if !wakes {
				continue
			}
			candidate.Status = workspace.WorkStatusReady
			if err := r.store.UpdateWorkTask(ctx, &candidate); err != nil {
				continue
			}
			r.recordEvent(ctx, actor, candidate.ID, "task.unblocked",
				map[string]any{"unblocked_by": taskID})
		}
	}
}

// ---- inbox state machine ----

// workItemSourceRef is the provenance the accept copies into source_refs.
func workItemSourceRef(item *workspace.WorkInboxItem) workspace.WorkContextRef {
	ref := workspace.WorkContextRef{
		Kind:  item.SourceKind,
		Ref:   item.SourceRef,
		Title: item.SourceTitle,
	}
	if ref.Kind == "" {
		ref.Kind = "note"
	}
	if ref.Ref == "" {
		ref.Ref = item.ID
	}
	if ref.Title == "" {
		ref.Title = workTruncate(item.Text, workCapTitle)
	}
	return ref
}

func appendUniqueRef(refs []workspace.WorkContextRef, add workspace.WorkContextRef) []workspace.WorkContextRef {
	for _, ref := range refs {
		if ref.Kind == add.Kind && ref.Ref == add.Ref {
			return refs
		}
	}
	return append(refs, add)
}

// workItemProvenanceRef is the source_refs entry an accept leaves on the task.
// A split sibling points at the inbox item it was derived from, not at the
// user's original message — resolving it through the root keeps the task's
// provenance on the real intent (redesign §4.3: the link to the original
// intent survives the split).
func (r *workOSRoutes) workItemProvenanceRef(ctx context.Context, item *workspace.WorkInboxItem) workspace.WorkContextRef {
	if item.SourceKind == "split" && item.SourceRef != "" {
		if root, err := r.store.GetWorkInboxItem(ctx, item.SourceRef); err == nil && root != nil {
			return workItemSourceRef(root)
		}
	}
	return workItemSourceRef(item)
}

// doAccept creates exactly ONE task from the proposal (with optional
// overrides) — or updates the dedupe target instead. The state flip is
// atomic under the inbox lock: the second accept is a no-op that returns the
// same task (§11.6 idempotency). Never auto-creates: accept IS the decision.
func (r *workOSRoutes) doAccept(ctx context.Context, userID, itemID string, in *workTaskInput, confirmed *[]workParticipantInput, createNew bool) (*workspace.WorkInboxItem, *workspace.WorkTask, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	item, err := r.store.GetWorkInboxItem(ctx, itemID)
	if err != nil || item.UserID != userID {
		return nil, nil, 404, workspace.ErrNotFound
	}
	if item.State == workspace.WorkInboxApplied {
		if item.AppliedTaskID != "" {
			if task, err := r.store.GetWorkTask(ctx, item.AppliedTaskID); err == nil {
				return item, task, 200, nil
			}
		}
		return item, nil, 200, nil
	}
	if item.State == workspace.WorkInboxRejected {
		return nil, nil, 409, fmt.Errorf("%w: item is rejected", workspace.ErrConflict)
	}
	proposal := decodeWorkProposal(item.Proposal)
	now := time.Now().UTC()

	// The proposal recommended updating an existing task (audit §5.3).
	if !createNew && proposal.DedupeTaskID != "" {
		delegationOffer := item.Classification == "delegation_offer"
		task, taskErr := r.store.GetWorkTask(ctx, proposal.DedupeTaskID)
		if taskErr != nil && delegationOffer {
			// A delegation offer without its task is not a new task to create.
			return nil, nil, 409, fmt.Errorf("%w: делегированная задача не найдена", workspace.ErrConflict)
		}
		if taskErr == nil {
			// The delegation target is authorized through the offer itself (§7.4):
			// before accept the task is not yet visible to them.
			if visible, _ := r.visibleTask(ctx, task.ID, userID); visible != nil || delegationOffer {
				old := *task
				task.SourceRefs = appendUniqueRef(task.SourceRefs, r.workItemProvenanceRef(ctx, item))
				if delegationOffer {
					// Proposal overrides: the target takes the task (§7.4).
					applyDelegationAccept(task, proposal)
				}
				if err := r.store.UpdateWorkTask(ctx, task); err != nil {
					return nil, nil, 500, err
				}
				if delegationOffer {
					r.recordEvent(ctx, userID, task.ID, "task.assigned", map[string]any{
						"from": old.OwnerID, "to": task.OwnerID, "delegation_status": workDelegationAccepted})
					r.recordEvent(ctx, userID, task.ID, "task.delegated", map[string]any{
						"kind": "human", "user_id": item.UserID, "delegation_status": workDelegationAccepted})
				} else {
					r.recordEvent(ctx, userID, task.ID, "task.updated",
						map[string]any{"fields": []string{"source_refs"}, "merged_inbox": item.ID})
				}
				item.State = workspace.WorkInboxApplied
				item.AppliedTaskID = task.ID
				item.DecidedAt = &now
				item.Error = ""
				if err := r.store.UpdateWorkInboxItem(ctx, item); err != nil {
					return nil, nil, 500, err
				}
				_ = r.store.RecordAccessAudit(ctx, userID, "work_inbox.accepted", "work_inbox", item.ID,
					map[string]any{"task_id": task.ID, "mode": "dedupe"})
				return item, task, 200, nil
			}
		}
	}

	task := &workspace.WorkTask{
		ID: "task-" + shortID(), Status: workspace.WorkStatusReady, Priority: "medium",
		OwnerID: userID, CreatedBy: userID,
		Tags: []string{}, ContextRefs: []workspace.WorkContextRef{}, SourceRefs: []workspace.WorkContextRef{},
	}
	fillWorkTaskFromProposal(task, proposal)
	if err := applyWorkTaskInput(task, in); err != nil {
		return nil, nil, workOSErrStatus(err), err
	}
	if strings.TrimSpace(task.Title) == "" {
		return nil, nil, 422, workOSInvalid("title is required")
	}
	if task.Status == workspace.WorkStatusProposed {
		task.Status = workspace.WorkStatusReady
	}
	task.SourceRefs = appendUniqueRef(task.SourceRefs, r.workItemProvenanceRef(ctx, item))
	if err := r.store.CreateWorkTask(ctx, task); err != nil {
		return nil, nil, 500, err
	}
	r.recordEvent(ctx, userID, task.ID, "task.created",
		map[string]any{"title": task.Title, "inbox": item.ID})
	// Proposed participants land on the row (redesign §4.4): a confident
	// suggestion (high/medium) is applied outright, a low one only when the
	// user confirmed it by sending it back in the body — the UI's chip ✕
	// is «do not add», so an unconfirmed low-confidence name never sneaks in.
	confirmedIDs := map[string]string{} // user_id → role the user chose
	if confirmed != nil {
		for _, p := range *confirmed {
			if id := strings.TrimSpace(p.UserID); id != "" {
				confirmedIDs[id] = strings.TrimSpace(p.Role)
			}
		}
	}
	for _, p := range proposal.Links.Participants {
		id := strings.TrimSpace(p.UserID)
		if id == "" {
			continue
		}
		if !(p.Confidence == "high" || p.Confidence == "medium") {
			if _, kept := confirmedIDs[id]; !kept {
				continue
			}
		}
		role := p.Role
		if chosen := confirmedIDs[id]; chosen != "" {
			role = chosen
		}
		participant := &workspace.WorkTaskParticipant{
			TaskID: task.ID, UserID: id, Role: workspace.NormalizeParticipantRole(role),
			CreatedAt: now, CreatedBy: userID,
		}
		if err := r.store.AddWorkTaskParticipant(ctx, participant); err != nil {
			if r.log != nil {
				r.log.Warn("work inbox accept: participant", "task", task.ID, "user", id, "error", err)
			}
			continue
		}
		r.recordEvent(ctx, userID, task.ID, "task.participant_added",
			map[string]any{"user_id": id, "role": participant.Role, "proposed_by": "supervisor"})
	}
	item.State = workspace.WorkInboxApplied
	item.AppliedTaskID = task.ID
	item.DecidedAt = &now
	item.Error = ""
	if err := r.store.UpdateWorkInboxItem(ctx, item); err != nil {
		return nil, nil, 500, err
	}
	_ = r.store.RecordAccessAudit(ctx, userID, "work_inbox.accepted", "work_inbox", item.ID,
		map[string]any{"task_id": task.ID})
	return item, task, 200, nil
}

// fillWorkTaskFromProposal seeds the task row with the proposed attributes;
// explicit overrides (applyWorkTaskInput) always win.
func fillWorkTaskFromProposal(task *workspace.WorkTask, p *WorkProposal) {
	task.Title = workTruncate(p.Task.Title, workCapTitle)
	task.Description = p.Task.Description
	task.Intent = p.Task.Intent
	if p.Task.Priority != "" {
		task.Priority = p.Task.Priority
	}
	if p.Task.Deadline != "" {
		if deadline, err := parseWorkTimeValue(p.Task.Deadline, true); err == nil {
			task.Deadline = deadline
			task.DeadlineType = workspace.NormalizeDeadlineType(p.Task.DeadlineType)
		}
	}
	task.EstimatedMinutes = p.Task.EstimatedMinutes
	if len(p.Task.Tags) > 0 {
		task.Tags = append([]string{}, p.Task.Tags...)
	}
	task.ProjectID = p.Task.ProjectID
	task.SagaID = p.Task.SagaID
	task.ParentTaskID = p.Task.ParentTaskID
}

// applyDelegationAccept applies the delegation-offer overrides (§7.4): the
// target becomes the owner (created_by stays the initiator), the task goes
// ready and the offer's expectation lands on the row.
func applyDelegationAccept(task *workspace.WorkTask, p *WorkProposal) {
	if owner := strings.TrimSpace(p.Task.OwnerID); owner != "" {
		task.OwnerID = owner
	}
	if status := strings.TrimSpace(p.Task.Status); status != "" {
		task.Status = workspace.NormalizeWorkStatus(status)
	}
	if p.Task.Expectation != nil {
		expectedAt, err := parseWorkTimeValue(p.Task.Expectation.ExpectedAt, true)
		if err == nil {
			task.Expectation = &workspace.WorkExpectation{
				ExpectedResult: workTruncate(strings.TrimSpace(p.Task.Expectation.ExpectedResult), workCapValue),
				ExpectedAt:     expectedAt,
			}
		}
	}
}

// applyDelegationRejection hands a rejected delegation offer's task back: the
// task returns to ready, the expectation is cleared and the outcome is
// recorded as `delegation_status: rejected` in the task history (§7.4, both
// sides see the outcome through the notifications feed).
func (r *workOSRoutes) applyDelegationRejection(ctx context.Context, userID string, item *workspace.WorkInboxItem) {
	proposal := decodeWorkProposal(item.Proposal)
	taskID := proposal.DedupeTaskID
	if taskID == "" {
		taskID = item.SourceRef
	}
	if taskID == "" {
		return
	}
	task, err := r.store.GetWorkTask(ctx, taskID)
	if err != nil {
		return
	}
	task.Status = workspace.WorkStatusReady
	task.Expectation = nil
	if err := r.store.UpdateWorkTask(ctx, task); err != nil {
		if r.log != nil {
			r.log.Warn("work delegation reject: update task", "task", taskID, "error", err)
		}
		return
	}
	r.recordEvent(ctx, userID, task.ID, "task.updated", map[string]any{
		"fields":            []string{"status", "expectation", "delegation"},
		"delegation_status": workDelegationRejected, "rejected_by": userID,
	})
}

// doMerge glues the inbox item onto an existing task as its source (audit §4:
// «контекст приклеивается к существующей задаче»).
func (r *workOSRoutes) doMerge(ctx context.Context, userID, itemID, taskID string) (*workspace.WorkInboxItem, *workspace.WorkTask, int, error) {
	if taskID == "" {
		return nil, nil, 422, workOSInvalid("task_id is required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	item, err := r.store.GetWorkInboxItem(ctx, itemID)
	if err != nil || item.UserID != userID {
		return nil, nil, 404, workspace.ErrNotFound
	}
	task, ok := r.visibleTask(ctx, taskID, userID)
	if !ok {
		return nil, nil, 404, workspace.ErrNotFound
	}
	if item.State == workspace.WorkInboxApplied {
		if item.AppliedTaskID == taskID {
			return item, task, 200, nil // idempotent re-merge
		}
		return nil, nil, 409, fmt.Errorf("%w: item is already applied elsewhere", workspace.ErrConflict)
	}
	if item.State == workspace.WorkInboxRejected {
		return nil, nil, 409, fmt.Errorf("%w: item is rejected", workspace.ErrConflict)
	}
	task.SourceRefs = appendUniqueRef(task.SourceRefs, r.workItemProvenanceRef(ctx, item))
	if err := r.store.UpdateWorkTask(ctx, task); err != nil {
		return nil, nil, 500, err
	}
	r.recordEvent(ctx, userID, task.ID, "task.updated",
		map[string]any{"fields": []string{"source_refs"}, "merged_inbox": item.ID})
	now := time.Now().UTC()
	item.State = workspace.WorkInboxApplied
	item.AppliedTaskID = taskID
	item.DecidedAt = &now
	item.Error = ""
	if err := r.store.UpdateWorkInboxItem(ctx, item); err != nil {
		return nil, nil, 500, err
	}
	return item, task, 200, nil
}

// doDecide covers reject/defer: terminal decisions with decided_at. The
// reason/until text is preserved on the item (the error column is the only
// free-text slot on the row); the original message text is untouched.
func (r *workOSRoutes) doDecide(ctx context.Context, userID, itemID, state, note string) (*workspace.WorkInboxItem, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	item, err := r.store.GetWorkInboxItem(ctx, itemID)
	if err != nil || item.UserID != userID {
		return nil, 404, workspace.ErrNotFound
	}
	if item.State == state {
		return item, 200, nil // idempotent
	}
	if item.State == workspace.WorkInboxApplied || item.State == workspace.WorkInboxRejected {
		return nil, 409, fmt.Errorf("%w: item is already decided", workspace.ErrConflict)
	}
	now := time.Now().UTC()
	item.State = state
	item.Error = note
	item.DecidedAt = &now
	if err := r.store.UpdateWorkInboxItem(ctx, item); err != nil {
		return nil, 500, err
	}
	// Rejecting a delegation offer hands the task back (§7.4).
	if state == workspace.WorkInboxRejected && item.Classification == "delegation_offer" {
		r.applyDelegationRejection(ctx, userID, item)
	}
	return item, 200, nil
}

// doClarify appends the question/answer pair to proposal.clarifications and
// re-queues the analysis with the conversation in the prompt (§5.2).
func (r *workOSRoutes) doClarify(ctx context.Context, userID, itemID, answer string) (*workspace.WorkInboxItem, int, error) {
	r.mu.Lock()
	item, err := r.store.GetWorkInboxItem(ctx, itemID)
	if err != nil || item.UserID != userID {
		r.mu.Unlock()
		return nil, 404, workspace.ErrNotFound
	}
	switch item.State {
	case workspace.WorkInboxNeedsClarification, workspace.WorkInboxProposalReady, workspace.WorkInboxFailed:
	default:
		r.mu.Unlock()
		return nil, 409, fmt.Errorf("%w: item is %s", workspace.ErrConflict, item.State)
	}
	proposal := decodeWorkProposal(item.Proposal)
	proposal.Clarifications = append(proposal.Clarifications, WorkProposalClarification{
		Question: proposal.Question, Answer: workTruncate(answer, workCapAnswer),
	})
	proposal.Question = ""
	raw, err := json.Marshal(proposal)
	if err != nil {
		r.mu.Unlock()
		return nil, 500, err
	}
	item.Proposal = raw
	item.State = workspace.WorkInboxProcessing
	item.Error = ""
	item.DecidedAt = nil
	if err := r.store.UpdateWorkInboxItem(ctx, item); err != nil {
		r.mu.Unlock()
		return nil, 500, err
	}
	r.mu.Unlock()
	r.analyzeInboxAsync(item.ID, userID)
	return item, 200, nil
}

// doRetry re-queues any failed or stuck item (§11.4).
func (r *workOSRoutes) doRetry(ctx context.Context, userID, itemID string) (*workspace.WorkInboxItem, int, error) {
	r.mu.Lock()
	item, err := r.store.GetWorkInboxItem(ctx, itemID)
	if err != nil || item.UserID != userID {
		r.mu.Unlock()
		return nil, 404, workspace.ErrNotFound
	}
	switch item.State {
	case workspace.WorkInboxFailed, workspace.WorkInboxNeedsClarification, workspace.WorkInboxProcessing:
	default:
		r.mu.Unlock()
		return nil, 409, fmt.Errorf("%w: item is %s", workspace.ErrConflict, item.State)
	}
	item.State = workspace.WorkInboxProcessing
	item.Error = ""
	if err := r.store.UpdateWorkInboxItem(ctx, item); err != nil {
		r.mu.Unlock()
		return nil, 500, err
	}
	r.mu.Unlock()
	r.analyzeInboxAsync(item.ID, userID)
	return item, 200, nil
}

// ---- «Мой день» ----

// WorkReplanProposal is one replan suggestion (audit §4): the client applies
// the proposals it likes, wholesale or selectively.
type WorkReplanProposal struct {
	ID      string `json:"id"`
	TaskID  string `json:"task_id"`
	Title   string `json:"title"`
	Action  string `json:"action"` // move | schedule | defer
	ToDate  string `json:"to_date,omitempty"`
	ToStart string `json:"to_start,omitempty"`
	ToEnd   string `json:"to_end,omitempty"`
	Reason  string `json:"reason"`
}

type workdayFocus struct {
	TaskID           string     `json:"task_id"`
	Title            string     `json:"title"`
	Reason           string     `json:"reason"`
	Status           string     `json:"status"`
	Priority         string     `json:"priority"`
	Deadline         *time.Time `json:"deadline"`
	EstimatedMinutes *int       `json:"estimated_minutes"`
}

type workdayBlock struct {
	TaskID string    `json:"task_id"`
	Title  string    `json:"title"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Kind   string    `json:"kind"` // task | meeting | focus | buffer
}

// workdayCalendarItem is one cached calendar occurrence on the day timeline
// (audit §8.4): read-only occupancy with its busy flag — transparent events
// render as free time. Meeting blocks carry the occurrence id as
// "cal-" + event id (never a work task).
type workdayCalendarItem struct {
	ID         string    `json:"id"`
	CalendarID string    `json:"calendar_id"`
	Title      string    `json:"title"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	AllDay     bool      `json:"all_day"`
	Busy       bool      `json:"busy"`
	Location   string    `json:"location"`
}

// calendarMeetingBlock reports whether a block is a read-only calendar
// meeting (id "cal-" + cached event id) rather than a work-task session.
func calendarMeetingBlock(b *workdayBlock) bool {
	return strings.HasPrefix(b.TaskID, "cal-")
}

type workdayFree struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type workdayLoad struct {
	CapacityMinutes  int  `json:"capacity_minutes"`
	ScheduledMinutes int  `json:"scheduled_minutes"`
	EstimatedMinutes int  `json:"estimated_minutes"`
	MeetingMinutes   int  `json:"meeting_minutes"`
	CommittedMinutes int  `json:"committed_minutes"`
	ActualMinutes    int  `json:"actual_minutes"`
	Overloaded       bool `json:"overloaded"`
}

// workdayConflict is one schedule problem of the day (§7.3): overlapping
// sessions of different tasks, a block past the deadline, or a day over
// capacity.
type workdayConflict struct {
	Kind    string   `json:"kind"` // overlap | deadline | capacity
	Message string   `json:"message"`
	TaskIDs []string `json:"task_ids"`
}

// workdayDayView is the standard day object (§7.3): everything but focus —
// the week view's day cells use it as-is.
type workdayDayView struct {
	Date         string                `json:"date"`
	Today        []workspace.WorkTask  `json:"today"`
	Unscheduled  []workspace.WorkTask  `json:"unscheduled"`
	Overdue      []workspace.WorkTask  `json:"overdue"`
	Expectations []workspace.WorkTask  `json:"expectations"`
	Blocks       []workdayBlock        `json:"blocks"`
	Free         []workdayFree         `json:"free"`
	Load         workdayLoad           `json:"load"`
	Conflicts    []workdayConflict     `json:"conflicts"`
	Calendar     []workdayCalendarItem `json:"calendar"`
}

// workdayView is the span=day response: the day object plus focus.
type workdayView struct {
	Focus []workdayFocus `json:"focus"`
	workdayDayView
}

// workdayWeekView is the span=week response (§7.3): Monday..Sunday of the
// date's week.
type workdayWeekView struct {
	Date string           `json:"date"`
	Span string           `json:"span"`
	Days []workdayDayView `json:"days"`
}

const (
	workdayCapacityMinutes = 480
	workdayWindowStartHour = 9 // 09:00–18:00 UTC is the calendar contract
	workdayWindowEndHour   = 18
	workdayFocusMax        = 5
	workdayUnscheduledMax  = 20
	workdayReplanMax       = 6
	workdayDefaultEstimate = 60
	workdayConflictMax     = 20
)

func workdayDateParam(req *http.Request, loc *time.Location) (string, error) {
	date := strings.TrimSpace(req.URL.Query().Get("date"))
	if date == "" {
		return time.Now().In(loc).Format("2006-01-02"), nil
	}
	if _, err := time.Parse("2006-01-02", date); err != nil {
		return "", errors.New("date must be YYYY-MM-DD")
	}
	return date, nil
}

// workdayTZParam resolves the display timezone of the day view («tz», an
// IANA name). Empty means UTC — the historical contract; an unknown zone is
// a client error rather than a silent UTC fallback (the tzdata base is
// embedded, so every valid IANA name loads even in the alpine runtime).
func workdayTZParam(tz string) (*time.Location, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return time.UTC, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("unknown timezone %q", tz)
	}
	return loc, nil
}

// workdayBounds returns the [00:00, 24:00) window of a YYYY-MM-DD date in
// the display zone loc — a +05:00 user's day starts at 19:00Z of the
// previous UTC day, and every day-scoped reading must follow that.
func workdayBounds(date string, loc *time.Location) (time.Time, time.Time, error) {
	d, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return time.Time{}, time.Time{}, errors.New("date must be YYYY-MM-DD")
	}
	start := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc)
	return start, start.AddDate(0, 0, 1), nil
}

func workdayActive(t *workspace.WorkTask) bool {
	return t.Status != workspace.WorkStatusDone &&
		t.Status != workspace.WorkStatusCancelled &&
		t.Status != workspace.WorkStatusArchived
}

func inWorkWindow(t *time.Time, start, end time.Time) bool {
	return t != nil && !t.Before(start) && t.Before(end)
}

func sameWorkDay(t *time.Time, date string, loc *time.Location) bool {
	return t != nil && t.In(loc).Format("2006-01-02") == date
}

// buildWorkdayView is the deterministic «Мой день» (audit §4): consequences-
// first focus with Russian reasons, the day's buckets, blocks/free, load and
// conflicts. Tasks are scoped to the user as owner or creator — the day plans
// MY work. Explicit block rows are the timeline's source of truth (§7.2); a
// scheduled task without block rows renders one synthetic block. calEvents is
// the cached calendar occupancy of the window (§8.4): every occurrence lists
// under calendar, busy timed ones render as read-only meeting blocks. loc is
// the display timezone — the day bounds and the 09:00–18:00 working window
// live in it (instants are still returned as UTC).
func buildWorkdayView(userID string, tasks []workspace.WorkTask, blocks []workspace.WorkTaskBlock,
	calEvents []workspace.WorkspaceCalendarEvent,
	depLookup func(string) []workspace.WorkTaskDependency, date string, now time.Time, loc *time.Location) (workdayView, error) {
	dayStart, dayEnd, err := workdayBounds(date, loc)
	if err != nil {
		return workdayView{}, err
	}
	mine := []workspace.WorkTask{}
	for _, t := range tasks {
		if t.OwnerID == userID || t.CreatedBy == userID {
			mine = append(mine, t)
		}
	}
	mineByID := map[string]*workspace.WorkTask{}
	for i := range mine {
		mineByID[mine[i].ID] = &mine[i]
	}

	view := workdayView{
		Focus: []workdayFocus{},
		workdayDayView: workdayDayView{
			Date:  date,
			Today: []workspace.WorkTask{}, Unscheduled: []workspace.WorkTask{},
			Overdue: []workspace.WorkTask{}, Expectations: []workspace.WorkTask{},
			Blocks: []workdayBlock{}, Free: []workdayFree{},
			Load:      workdayLoad{CapacityMinutes: workdayCapacityMinutes},
			Conflicts: []workdayConflict{},
			Calendar:  []workdayCalendarItem{},
		},
	}

	for i := range mine {
		t := &mine[i]
		active := workdayActive(t)
		if active && t.Deadline != nil && t.Deadline.Before(now) {
			view.Overdue = append(view.Overdue, *t)
		}
		if active && (sameWorkDay(t.Deadline, date, loc) || sameWorkDay(t.ScheduledStart, date, loc)) {
			view.Today = append(view.Today, *t)
		}
		if (t.Status == workspace.WorkStatusReady || t.Status == workspace.WorkStatusProposed) && t.ScheduledStart == nil {
			if len(view.Unscheduled) < workdayUnscheduledMax {
				view.Unscheduled = append(view.Unscheduled, *t)
			}
		}
		if active && (t.Status == workspace.WorkStatusWaiting || t.Status == workspace.WorkStatusBlocked ||
			t.Status == workspace.WorkStatusReview || t.Delegation != nil) {
			view.Expectations = append(view.Expectations, *t)
		}
	}

	// Focus: ordered by the consequences of NOT doing the task today.
	focusIDs := map[string]bool{}
	addFocus := func(t *workspace.WorkTask, reason string) {
		if len(view.Focus) == workdayFocusMax || focusIDs[t.ID] {
			return
		}
		focusIDs[t.ID] = true
		view.Focus = append(view.Focus, workdayFocus{
			TaskID: t.ID, Title: t.Title, Reason: reason,
			Status: t.Status, Priority: t.Priority,
			Deadline: t.Deadline, EstimatedMinutes: t.EstimatedMinutes,
		})
	}
	// 1. Overdue — the longest-falling domino first.
	overdueSorted := append([]workspace.WorkTask{}, view.Overdue...)
	sort.SliceStable(overdueSorted, func(i, j int) bool {
		return overdueSorted[i].Deadline.Before(*overdueSorted[j].Deadline)
	})
	for i := range overdueSorted {
		addFocus(&overdueSorted[i], "просрочена")
	}
	// 2. Hard deadlines due today (or earlier — earlier already made the cut).
	hard := []workspace.WorkTask{}
	for i := range mine {
		t := &mine[i]
		if workdayActive(t) && t.Deadline != nil && t.Deadline.Before(dayEnd) &&
			t.DeadlineType == "hard" && !focusIDs[t.ID] {
			hard = append(hard, *t)
		}
	}
	sort.SliceStable(hard, func(i, j int) bool { return hard[i].Deadline.Before(*hard[j].Deadline) })
	for i := range hard {
		reason := "жёсткий срок сегодня"
		if hard[i].Deadline.Before(dayStart) {
			reason = "жёсткий срок истёк"
		}
		addFocus(&hard[i], reason)
	}
	// 3. Target deadlines of today.
	target := []workspace.WorkTask{}
	for i := range mine {
		t := &mine[i]
		if workdayActive(t) && sameWorkDay(t.Deadline, date, loc) &&
			t.DeadlineType == "target" && !focusIDs[t.ID] {
			target = append(target, *t)
		}
	}
	sort.SliceStable(target, func(i, j int) bool { return target[i].Deadline.Before(*target[j].Deadline) })
	for i := range target {
		addFocus(&target[i], "срок сегодня")
	}
	// 4. Waiting/blocked tasks of mine that block other people's work.
	blockers := []workspace.WorkTask{}
	blockerDeps := map[string]int{}
	for i := range mine {
		t := &mine[i]
		if !workdayActive(t) || focusIDs[t.ID] ||
			(t.Status != workspace.WorkStatusWaiting && t.Status != workspace.WorkStatusBlocked) {
			continue
		}
		count := 0
		if depLookup != nil {
			for _, d := range depLookup(t.ID) {
				if d.Kind == "blocks" {
					count++
				}
			}
		}
		if count > 0 {
			blockerDeps[t.ID] = count
			blockers = append(blockers, *t)
		}
	}
	for i := range blockers {
		addFocus(&blockers[i],
			fmt.Sprintf("блокирует %d зависимых задач", blockerDeps[blockers[i].ID]))
	}
	// 5. High/critical priority work that is ready to go.
	prio := []workspace.WorkTask{}
	for i := range mine {
		t := &mine[i]
		if workdayActive(t) && t.Status == workspace.WorkStatusReady &&
			(t.Priority == "high" || t.Priority == "critical") && !focusIDs[t.ID] {
			prio = append(prio, *t)
		}
	}
	sort.SliceStable(prio, func(i, j int) bool {
		if prio[i].Priority != prio[j].Priority {
			return prio[i].Priority == "critical"
		}
		if prio[i].Deadline == nil || prio[j].Deadline == nil {
			return prio[j].Deadline == nil && prio[i].Deadline != nil
		}
		return prio[i].Deadline.Before(*prio[j].Deadline)
	})
	for i := range prio {
		reason := "высокий приоритет"
		if prio[i].Priority == "critical" {
			reason = "критический приоритет"
		}
		addFocus(&prio[i], reason)
	}
	// 6. Already scheduled today.
	for i := range mine {
		t := &mine[i]
		if workdayActive(t) && sameWorkDay(t.ScheduledStart, date, loc) && !focusIDs[t.ID] {
			addFocus(t, "запланирована на сегодня")
		}
	}

	// Blocks: explicit sessions (the timeline's source of truth, §7.2) plus
	// one synthetic block per scheduled task without block rows. Focus-list
	// sessions read as kind=focus.
	hasBlocks := map[string]bool{}
	for i := range blocks {
		b := &blocks[i]
		t, ok := mineByID[b.TaskID]
		if !ok || !workdayActive(t) {
			continue
		}
		if b.Start.Before(dayStart) || b.End.After(dayEnd) || !b.End.After(b.Start) {
			continue
		}
		hasBlocks[b.TaskID] = true
		kind := workspace.NormalizeWorkBlockKind(b.Kind)
		if focusIDs[t.ID] && kind == "task" {
			kind = "focus"
		}
		view.Blocks = append(view.Blocks, workdayBlock{
			TaskID: t.ID, Title: t.Title, Start: b.Start.UTC(), End: b.End.UTC(), Kind: kind,
		})
	}
	for i := range mine {
		t := &mine[i]
		if !workdayActive(t) || hasBlocks[t.ID] || t.ScheduledStart == nil || t.ScheduledEnd == nil {
			continue
		}
		if t.ScheduledStart.Before(dayStart) || t.ScheduledEnd.After(dayEnd) || !t.ScheduledEnd.After(*t.ScheduledStart) {
			continue
		}
		kind := "task"
		if focusIDs[t.ID] {
			kind = "focus"
		}
		view.Blocks = append(view.Blocks, workdayBlock{
			TaskID: t.ID, Title: t.Title, Start: t.ScheduledStart.UTC(), End: t.ScheduledEnd.UTC(), Kind: kind,
		})
	}
	// Calendar occupancy (§8.4): every occurrence of the day — busy AND
	// transparent — lists under calendar; busy timed occurrences render as
	// read-only meeting blocks. All-day events stay on the calendar list only:
	// they never block time (documented contract with the UI).
	for i := range calEvents {
		e := &calEvents[i]
		if !e.Start.Before(dayEnd) || !e.End.After(dayStart) {
			continue
		}
		view.Calendar = append(view.Calendar, workdayCalendarItem{
			ID: e.ID, CalendarID: e.CalendarID, Title: e.Title,
			Start: e.Start.UTC(), End: e.End.UTC(),
			AllDay: e.AllDay, Busy: e.Busy, Location: e.Location,
		})
		if !e.Busy || e.AllDay {
			continue
		}
		start, end := e.Start, e.End
		if start.Before(dayStart) {
			start = dayStart
		}
		if end.After(dayEnd) {
			end = dayEnd
		}
		if !end.After(start) {
			continue
		}
		view.Blocks = append(view.Blocks, workdayBlock{
			TaskID: "cal-" + e.ID, Title: e.Title, Start: start.UTC(), End: end.UTC(), Kind: "meeting",
		})
	}
	sort.SliceStable(view.Calendar, func(i, j int) bool { return view.Calendar[i].Start.Before(view.Calendar[j].Start) })
	sort.SliceStable(view.Blocks, func(i, j int) bool { return view.Blocks[i].Start.Before(view.Blocks[j].Start) })

	// Free: gaps inside the 09:00–18:00 working window of the display zone
	// (dayStart carries it) minus the blocks.
	windowStart := time.Date(dayStart.Year(), dayStart.Month(), dayStart.Day(), workdayWindowStartHour, 0, 0, 0, dayStart.Location())
	windowEnd := time.Date(dayStart.Year(), dayStart.Month(), dayStart.Day(), workdayWindowEndHour, 0, 0, 0, dayStart.Location())
	cursor := windowStart
	for _, b := range view.Blocks {
		start, end := b.Start, b.End
		if start.Before(windowStart) {
			start = windowStart
		}
		if end.After(windowEnd) {
			end = windowEnd
		}
		if !end.After(start) {
			continue
		}
		if start.After(cursor) {
			view.Free = append(view.Free, workdayFree{Start: cursor.UTC(), End: start.UTC()})
		}
		if end.After(cursor) {
			cursor = end
		}
	}
	if windowEnd.After(cursor) {
		view.Free = append(view.Free, workdayFree{Start: cursor.UTC(), End: windowEnd.UTC()})
	}

	// Load: what the day actually promises — and what it actually produced.
	// Busy meetings count as their own bucket (meeting_minutes: the overlap of
	// meetings with the 09:00–18:00 window) and never double-count into
	// scheduled; overload = scheduled + estimated + meetings over capacity.
	for _, b := range view.Blocks {
		if calendarMeetingBlock(&b) {
			continue
		}
		view.Load.ScheduledMinutes += int(b.End.Sub(b.Start).Minutes())
	}
	for _, b := range view.Blocks {
		if !calendarMeetingBlock(&b) {
			continue
		}
		start, end := b.Start, b.End
		if start.Before(windowStart) {
			start = windowStart
		}
		if end.After(windowEnd) {
			end = windowEnd
		}
		if end.After(start) {
			view.Load.MeetingMinutes += int(end.Sub(start).Minutes())
		}
	}
	for i := range view.Today {
		t := &view.Today[i]
		if t.ScheduledStart == nil && t.EstimatedMinutes != nil {
			view.Load.EstimatedMinutes += *t.EstimatedMinutes
		}
	}
	for i := range mine {
		t := &mine[i]
		if t.ActualMinutes != nil && sameWorkDay(t.CompletedAt, date, loc) {
			view.Load.ActualMinutes += *t.ActualMinutes
		}
		if !workdayActive(t) || t.ScheduledStart != nil || t.Deadline == nil {
			continue
		}
		if t.Deadline.Before(dayEnd) && t.EstimatedMinutes != nil {
			view.Load.CommittedMinutes += *t.EstimatedMinutes
		}
	}
	// Committed = what the day owes: task sessions, busy meetings and the
	// due-work estimates collected above. Meetings ARE commitments (spec §6.1
	// counts them first) — without them a meetings-only day read as «0:00 / 8ч»
	// in every load chip while the timeline was full.
	view.Load.CommittedMinutes += view.Load.ScheduledMinutes + view.Load.MeetingMinutes
	view.Load.Overloaded = view.Load.ScheduledMinutes+view.Load.EstimatedMinutes+view.Load.MeetingMinutes > workdayCapacityMinutes

	// Conflicts (§7.3): overlapping sessions of different tasks, blocks that
	// end after their deadline, and days over capacity. Calendar meetings are
	// not task sessions — their overlaps land under kind "meeting" below.
	for i := 0; i < len(view.Blocks); i++ {
		for j := i + 1; j < len(view.Blocks); j++ {
			a, b := view.Blocks[i], view.Blocks[j]
			if a.TaskID == b.TaskID || calendarMeetingBlock(&a) || calendarMeetingBlock(&b) || len(view.Conflicts) >= workdayConflictMax {
				continue
			}
			if a.Start.Before(b.End) && b.Start.Before(a.End) {
				view.Conflicts = append(view.Conflicts, workdayConflict{
					Kind:    "overlap",
					Message: fmt.Sprintf("Блоки «%s» и «%s» пересекаются по времени", a.Title, b.Title),
					TaskIDs: []string{a.TaskID, b.TaskID},
				})
			}
		}
	}
	// Kind "meeting" (§8.4): a task session — explicit or synthetic — that
	// overlaps a busy meeting. One entry per (task, meeting) pair.
	meetingPairs := map[string]bool{}
	for i := range view.Blocks {
		if calendarMeetingBlock(&view.Blocks[i]) {
			continue
		}
		for j := range view.Blocks {
			m := &view.Blocks[j]
			if !calendarMeetingBlock(m) || len(view.Conflicts) >= workdayConflictMax {
				continue
			}
			b := &view.Blocks[i]
			if !b.Start.Before(m.End) || !m.Start.Before(b.End) {
				continue
			}
			key := b.TaskID + "\x00" + m.TaskID
			if meetingPairs[key] {
				continue
			}
			meetingPairs[key] = true
			view.Conflicts = append(view.Conflicts, workdayConflict{
				Kind:    "meeting",
				Message: fmt.Sprintf("«%s» перекрывает встречу «%s»", b.Title, m.Title),
				// Только настоящая задача: id встречи (cal-…) в task_ids рендерился
				// сырым айдишником и предлагал «открыть задачу», которой нет;
				// название встречи уже в сообщении.
				TaskIDs: []string{b.TaskID},
			})
		}
	}
	deadlineHit := map[string]bool{}
	for _, b := range view.Blocks {
		if deadlineHit[b.TaskID] || len(view.Conflicts) >= workdayConflictMax {
			continue
		}
		t := mineByID[b.TaskID]
		if t == nil || t.Deadline == nil || !b.End.After(*t.Deadline) {
			continue
		}
		deadlineHit[b.TaskID] = true
		view.Conflicts = append(view.Conflicts, workdayConflict{
			Kind:    "deadline",
			Message: fmt.Sprintf("Блок задачи «%s» заканчивается после срока (%s)", b.Title, t.Deadline.UTC().Format("2006-01-02 15:04")),
			TaskIDs: []string{b.TaskID},
		})
	}
	if view.Load.CommittedMinutes > workdayCapacityMinutes {
		ids := []string{}
		seenID := map[string]bool{}
		for _, b := range view.Blocks {
			if !seenID[b.TaskID] {
				seenID[b.TaskID] = true
				ids = append(ids, b.TaskID)
			}
		}
		view.Conflicts = append(view.Conflicts, workdayConflict{
			Kind:    "capacity",
			Message: fmt.Sprintf("День перегружен: %d минут при ёмкости %d", view.Load.CommittedMinutes, workdayCapacityMinutes),
			TaskIDs: ids,
		})
	}
	return view, nil
}

// workdayCommittedLoad estimates the committed minutes of an arbitrary day:
// its scheduled blocks plus the unscheduled work due by that day.
func workdayCommittedLoad(tasks []workspace.WorkTask, userID string, dayStart, dayEnd time.Time) int {
	committed := 0
	for _, t := range tasks {
		if t.OwnerID != userID && t.CreatedBy != userID {
			continue
		}
		if !workdayActive(&t) {
			continue
		}
		if t.ScheduledStart != nil && t.ScheduledEnd != nil &&
			!t.ScheduledStart.Before(dayStart) && t.ScheduledStart.Before(dayEnd) {
			committed += int(t.ScheduledEnd.Sub(*t.ScheduledStart).Minutes())
			continue
		}
		if t.ScheduledStart == nil && t.Deadline != nil && t.Deadline.Before(dayEnd) && t.EstimatedMinutes != nil {
			committed += *t.EstimatedMinutes
		}
	}
	return committed
}

// buildWorkdayReplan proposes replanning (audit §4 / §6.3) when the day is
// overloaded or crowded: move soft-deadline work to the least loaded of the
// next 1–3 days, schedule due-soon work into the free blocks. Empty list when
// the plan is fine.
func buildWorkdayReplan(userID string, tasks []workspace.WorkTask, blocks []workspace.WorkTaskBlock,
	calEvents []workspace.WorkspaceCalendarEvent,
	depLookup func(string) []workspace.WorkTaskDependency, date string, now time.Time, loc *time.Location) ([]WorkReplanProposal, error) {
	view, err := buildWorkdayView(userID, tasks, blocks, calEvents, depLookup, date, now, loc)
	if err != nil {
		return nil, err
	}
	dayStart, dayEnd, _ := workdayBounds(date, loc)

	// Trigger: overload, or a crowd of undated-in-schedule work due soon.
	dueSoon := 0
	for i := range view.Unscheduled {
		t := &view.Unscheduled[i]
		if t.Deadline != nil && t.Deadline.Before(dayEnd.Add(48*time.Hour)) {
			dueSoon++
		}
	}
	if !view.Load.Overloaded && dueSoon < 2 {
		return []WorkReplanProposal{}, nil
	}

	proposals := []WorkReplanProposal{}
	moved := map[string]bool{}

	// (a) Move soft-deadline work out of the overloaded day. Candidates are
	// not focus-critical, block nobody and wait on nobody.
	targetDays := []struct {
		label string
		start time.Time
		end   time.Time
		load  int
	}{}
	for i := 1; i <= 3; i++ {
		start := dayStart.AddDate(0, 0, i)
		targetDays = append(targetDays, struct {
			label string
			start time.Time
			end   time.Time
			load  int
		}{label: start.Format("2006-01-02"), start: start, end: start.Add(24 * time.Hour)})
	}
	for i := range targetDays {
		targetDays[i].load = workdayCommittedLoad(tasks, userID, targetDays[i].start, targetDays[i].end)
	}
	bestDay := func() int {
		best := 0
		for i := 1; i < len(targetDays); i++ {
			if targetDays[i].load < targetDays[best].load {
				best = i
			}
		}
		return best
	}

	moveCandidates := []workspace.WorkTask{}
	myTasks := mineWorkTasks(tasks, userID)
	for i := range myTasks {
		t := myTasks[i]
		if !workdayActive(&t) || t.Deadline == nil || !t.Deadline.Before(dayEnd) || t.ScheduledStart != nil {
			continue
		}
		if t.DeadlineType != "target" && t.DeadlineType != "suggested" && t.DeadlineType != "none" {
			continue
		}
		if t.DeadlineType == "hard" || t.Priority == "critical" {
			continue // focus-critical: the consequences of moving are worse
		}
		blocked := false
		if depLookup != nil {
			for _, d := range depLookup(t.ID) {
				if d.Kind == "blocks" || d.Kind == "depends_on" {
					blocked = true
					break
				}
			}
		}
		if blocked {
			continue
		}
		moveCandidates = append(moveCandidates, t)
	}
	prioRank := map[string]int{"low": 0, "medium": 1, "high": 2, "critical": 3}
	sort.SliceStable(moveCandidates, func(i, j int) bool {
		if prioRank[moveCandidates[i].Priority] != prioRank[moveCandidates[j].Priority] {
			return prioRank[moveCandidates[i].Priority] < prioRank[moveCandidates[j].Priority]
		}
		return moveCandidates[i].Deadline.After(*moveCandidates[j].Deadline)
	})
	for i := range moveCandidates {
		if len(proposals) == workdayReplanMax {
			return proposals, nil
		}
		t := &moveCandidates[i]
		best := bestDay()
		reason := fmt.Sprintf("день перегружен: %d минут при ёмкости %d; мягкий срок — перенос на %s (загрузка там %d минут)",
			view.Load.CommittedMinutes, workdayCapacityMinutes, targetDays[best].label, targetDays[best].load)
		if !view.Load.Overloaded {
			reason = fmt.Sprintf("задач со сроком в ближайшие дни много; мягкий срок — перенос на %s (наименьшая загрузка: %d минут)",
				targetDays[best].label, targetDays[best].load)
		}
		proposals = append(proposals, WorkReplanProposal{
			ID: "rp-" + shortID(), TaskID: t.ID, Title: t.Title,
			Action: "move", ToDate: targetDays[best].label, Reason: reason,
		})
		moved[t.ID] = true
		if t.EstimatedMinutes != nil {
			targetDays[best].load += *t.EstimatedMinutes
		}
	}

	// (b) Schedule due-soon unscheduled work into the free blocks (first fit).
	scheduleCandidates := []workspace.WorkTask{}
	for i := range view.Unscheduled {
		t := view.Unscheduled[i]
		if moved[t.ID] || t.Deadline == nil || !t.Deadline.Before(dayEnd.Add(48*time.Hour)) {
			continue
		}
		scheduleCandidates = append(scheduleCandidates, t)
	}
	sort.SliceStable(scheduleCandidates, func(i, j int) bool {
		return scheduleCandidates[i].Deadline.Before(*scheduleCandidates[j].Deadline)
	})
	gaps := append([]workdayFree{}, view.Free...)
	for i := range scheduleCandidates {
		if len(proposals) == workdayReplanMax {
			return proposals, nil
		}
		t := &scheduleCandidates[i]
		length := workdayDefaultEstimate
		if t.EstimatedMinutes != nil && *t.EstimatedMinutes > 0 {
			length = *t.EstimatedMinutes
		}
		for g := range gaps {
			gap := gaps[g]
			if int(gap.End.Sub(gap.Start).Minutes()) < length {
				continue
			}
			start := gap.Start
			end := start.Add(time.Duration(length) * time.Minute)
			proposals = append(proposals, WorkReplanProposal{
				ID: "rp-" + shortID(), TaskID: t.ID, Title: t.Title,
				Action:  "schedule",
				ToStart: start.Format(time.RFC3339), ToEnd: end.Format(time.RFC3339),
				Reason: fmt.Sprintf("срок в ближайшие дни; свободное окно %s–%s",
					start.Format("15:04"), end.Format("15:04")),
			})
			gaps[g].Start = end
			if !gaps[g].End.After(gaps[g].Start) {
				gaps = append(gaps[:g], gaps[g+1:]...)
			}
			break
		}
	}
	return proposals, nil
}

// mineWorkTasks filters the visible tasks to the user's own (owner/creator).
func mineWorkTasks(tasks []workspace.WorkTask, userID string) []workspace.WorkTask {
	out := []workspace.WorkTask{}
	for _, t := range tasks {
		if t.OwnerID == userID || t.CreatedBy == userID {
			out = append(out, t)
		}
	}
	return out
}

// workdayDayBlocks loads the explicit block rows overlapping a day window.
func (r *workOSRoutes) workdayDayBlocks(ctx context.Context, start, end time.Time) ([]workspace.WorkTaskBlock, error) {
	blocks, err := r.store.ListWorkTaskBlocksBetween(ctx, start, end)
	if err != nil {
		return nil, err
	}
	if blocks == nil {
		blocks = []workspace.WorkTaskBlock{}
	}
	return blocks, nil
}

// buildWorkdayView gathers the visible tasks, block rows and dependency rows
// for one user's day view (loc — the display timezone).
func (r *workOSRoutes) buildWorkdayView(ctx context.Context, userID, date string, loc *time.Location) (workdayView, error) {
	tasks, err := r.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, Limit: 1000})
	if err != nil {
		return workdayView{}, err
	}
	dayStart, dayEnd, err := workdayBounds(date, loc)
	if err != nil {
		return workdayView{}, err
	}
	blocks, err := r.workdayDayBlocks(ctx, dayStart, dayEnd)
	if err != nil {
		return workdayView{}, err
	}
	calEvents := workdayCalendarEvents(ctx, r.log, r.store, userID, dayStart, dayEnd)
	view, err := buildWorkdayView(userID, tasks, blocks, calEvents, r.dependencyLookup(ctx), date, time.Now().UTC(), loc)
	if err != nil {
		return workdayView{}, err
	}
	names := r.userNames(ctx)
	fillWorkTaskNames(view.Today, names)
	fillWorkTaskNames(view.Unscheduled, names)
	fillWorkTaskNames(view.Overdue, names)
	fillWorkTaskNames(view.Expectations, names)
	return view, nil
}

// buildWorkdayWeek builds the Mon..Sun week around the date (§7.3): seven
// standard day objects without focus. The week is Monday-first in the
// display timezone — the day keys are its calendar days.
func (r *workOSRoutes) buildWorkdayWeek(ctx context.Context, userID, date string, loc *time.Location) (workdayWeekView, error) {
	tasks, err := r.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, Limit: 1000})
	if err != nil {
		return workdayWeekView{}, err
	}
	parsed, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return workdayWeekView{}, errors.New("date must be YYYY-MM-DD")
	}
	weekStart := time.Date(parsed.Year(), parsed.Month(), parsed.Day(), 0, 0, 0, 0, loc)
	weekStart = weekStart.AddDate(0, 0, -((int(weekStart.Weekday()) + 6) % 7)) // Monday
	blocks, err := r.workdayDayBlocks(ctx, weekStart, weekStart.AddDate(0, 0, 7))
	if err != nil {
		return workdayWeekView{}, err
	}
	calEvents := workdayCalendarEvents(ctx, r.log, r.store, userID, weekStart, weekStart.AddDate(0, 0, 7))
	depLookup := r.dependencyLookup(ctx)
	names := r.userNames(ctx)
	now := time.Now().UTC()
	week := workdayWeekView{Date: date, Span: "week", Days: []workdayDayView{}}
	for i := 0; i < 7; i++ {
		day := weekStart.AddDate(0, 0, i).Format("2006-01-02")
		view, err := buildWorkdayView(userID, tasks, blocks, calEvents, depLookup, day, now, loc)
		if err != nil {
			return workdayWeekView{}, err
		}
		fillWorkTaskNames(view.Today, names)
		fillWorkTaskNames(view.Unscheduled, names)
		fillWorkTaskNames(view.Overdue, names)
		fillWorkTaskNames(view.Expectations, names)
		week.Days = append(week.Days, view.workdayDayView)
	}
	return week, nil
}

func (r *workOSRoutes) buildWorkdayReplan(ctx context.Context, userID, date string, loc *time.Location) ([]WorkReplanProposal, error) {
	tasks, err := r.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, Limit: 1000})
	if err != nil {
		return nil, err
	}
	dayStart, dayEnd, err := workdayBounds(date, loc)
	if err != nil {
		return nil, err
	}
	blocks, err := r.workdayDayBlocks(ctx, dayStart, dayEnd)
	if err != nil {
		return nil, err
	}
	calEvents := workdayCalendarEvents(ctx, r.log, r.store, userID, dayStart, dayEnd)
	return buildWorkdayReplan(userID, tasks, blocks, calEvents, r.dependencyLookup(ctx), date, time.Now().UTC(), loc)
}

// dependencyLookup memoizes dependency rows per task for the workday math.
func (r *workOSRoutes) dependencyLookup(ctx context.Context) func(string) []workspace.WorkTaskDependency {
	cache := map[string][]workspace.WorkTaskDependency{}
	return func(taskID string) []workspace.WorkTaskDependency {
		if rows, ok := cache[taskID]; ok {
			return rows
		}
		rows, err := r.store.ListWorkTaskDependencies(ctx, taskID)
		if err != nil {
			rows = nil
		}
		cache[taskID] = rows
		return rows
	}
}

// applyWorkdayProposals applies replan proposals (audit §4, idempotent):
// move/defer updates the deadline (deadline_type untouched), schedule sets
// the time block and lifts ready→scheduled. Unknown tasks are skipped so a
// partial re-apply stays safe.
func (r *workOSRoutes) applyWorkdayProposals(ctx context.Context, userID string, proposals []WorkReplanProposal) ([]workspace.WorkTask, int, error) {
	for _, p := range proposals {
		if strings.TrimSpace(p.TaskID) == "" {
			return nil, 422, workOSInvalid("task_id is required")
		}
		switch strings.ToLower(strings.TrimSpace(p.Action)) {
		case "move", "defer":
			if strings.TrimSpace(p.ToDate) == "" {
				return nil, 422, workOSInvalid("to_date is required for move")
			}
		case "schedule":
			if strings.TrimSpace(p.ToStart) == "" || strings.TrimSpace(p.ToEnd) == "" {
				return nil, 422, workOSInvalid("to_start and to_end are required for schedule")
			}
		default:
			return nil, 422, workOSInvalid("action must be move, schedule or defer")
		}
	}
	updated := []workspace.WorkTask{}
	for _, p := range proposals {
		task, ok := r.visibleTask(ctx, p.TaskID, userID)
		if !ok {
			continue
		}
		old := *task
		switch strings.ToLower(strings.TrimSpace(p.Action)) {
		case "move", "defer":
			deadline, err := parseWorkTimeValue(p.ToDate, true)
			if err != nil {
				return nil, 422, workOSInvalid("to_date: " + err.Error())
			}
			task.Deadline = deadline
		case "schedule":
			start, err := parseWorkTimeValue(p.ToStart, false)
			if err != nil {
				return nil, 422, workOSInvalid("to_start: " + err.Error())
			}
			end, err := parseWorkTimeValue(p.ToEnd, false)
			if err != nil {
				return nil, 422, workOSInvalid("to_end: " + err.Error())
			}
			if !end.After(*start) {
				return nil, 422, workOSInvalid("to_end must be after to_start")
			}
			task.ScheduledStart, task.ScheduledEnd = start, end
			if task.Status == workspace.WorkStatusReady {
				task.Status = workspace.WorkStatusScheduled
			}
		}
		if err := r.store.UpdateWorkTask(ctx, task); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				continue
			}
			return nil, 500, err
		}
		for _, ev := range workTaskDiffEvents(old, task) {
			r.recordEvent(ctx, userID, task.ID, ev.kind, ev.payload)
		}
		names := r.userNames(ctx)
		task.OwnerName = names[task.OwnerID]
		updated = append(updated, *task)
	}
	return updated, 200, nil
}

// ---- daily review (audit §7.3) ----

// workReviewTask is the compact task slice of the review digest.
type workReviewTask struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	Status   string     `json:"status"`
	Deadline *time.Time `json:"deadline"`
}

// workReviewNeed is one item awaiting the user's decision (§7.3): an open
// inbox proposal or a task in review.
type workReviewNeed struct {
	Kind  string `json:"kind"` // inbox | review
	ID    string `json:"id"`
	Title string `json:"title"`
	Text  string `json:"text"`
}

// workReviewChange is one event-kind counter of the reviewed day.
type workReviewChange struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

// workReviewView is the GET /v1/dashboard/workday/review response (§7.3): a
// deterministic digest, optionally narrated by the supervisor model.
type workReviewView struct {
	Date              string             `json:"date"`
	Done              []workReviewTask   `json:"done"`
	Remaining         []workReviewTask   `json:"remaining"`
	ToMove            []workReviewTask   `json:"to_move"`
	NewCommitments    []workReviewTask   `json:"new_commitments"`
	NeedsConfirmation []workReviewNeed   `json:"needs_confirmation"`
	Changed           []workReviewChange `json:"changed"`
	Summary           []string           `json:"summary"`
}

func reviewTask(t workspace.WorkTask) workReviewTask {
	return workReviewTask{ID: t.ID, Title: t.Title, Status: t.Status, Deadline: t.Deadline}
}

func sortReviewTasks(tasks []workReviewTask) {
	sort.SliceStable(tasks, func(i, j int) bool {
		if (tasks[i].Deadline == nil) != (tasks[j].Deadline == nil) {
			return tasks[i].Deadline != nil
		}
		if tasks[i].Deadline != nil && !tasks[i].Deadline.Equal(*tasks[j].Deadline) {
			return tasks[i].Deadline.Before(*tasks[j].Deadline)
		}
		return tasks[i].ID < tasks[j].ID
	})
}

// buildWorkReview is the deterministic daily digest (§7.3): what was done
// that UTC day (completed_at), what remains planned for it, what should move
// (active, deadline through the next day), what appeared (created that day)
// and what awaits a decision — plus per-kind change counts from the history.
func buildWorkReview(userID string, tasks []workspace.WorkTask, inbox []workspace.WorkInboxItem,
	events map[string][]workspace.WorkTaskEvent, date string, now time.Time, loc *time.Location) workReviewView {
	view := workReviewView{
		Date: date,
		Done: []workReviewTask{}, Remaining: []workReviewTask{},
		ToMove: []workReviewTask{}, NewCommitments: []workReviewTask{},
		NeedsConfirmation: []workReviewNeed{}, Changed: []workReviewChange{}, Summary: []string{},
	}
	dayStart, dayEnd, err := workdayBounds(date, loc)
	if err != nil {
		return view
	}
	mine := mineWorkTasks(tasks, userID)
	for i := range mine {
		t := mine[i]
		if t.CompletedAt != nil && sameWorkDay(t.CompletedAt, date, loc) {
			view.Done = append(view.Done, reviewTask(t))
		}
		if workdayActive(&t) {
			if sameWorkDay(t.ScheduledStart, date, loc) || sameWorkDay(t.Deadline, date, loc) {
				view.Remaining = append(view.Remaining, reviewTask(t))
			}
			// to_move: anything active due through the next day — the deadline
			// «date+1d» of §7.3 read as the whole next day.
			if t.Deadline != nil && t.Deadline.Before(dayEnd.AddDate(0, 0, 1)) {
				view.ToMove = append(view.ToMove, reviewTask(t))
			}
		}
		if sameWorkDay(&t.CreatedAt, date, loc) {
			view.NewCommitments = append(view.NewCommitments, reviewTask(t))
		}
		if t.Status == workspace.WorkStatusReview {
			text := ""
			if t.Expectation != nil {
				text = t.Expectation.ExpectedResult
			}
			if strings.TrimSpace(text) == "" {
				text = t.Description
			}
			view.NeedsConfirmation = append(view.NeedsConfirmation, workReviewNeed{
				Kind: "review", ID: t.ID, Title: workTruncate(t.Title, workCapTitle),
				Text: workTruncate(text, workCapValue),
			})
		}
	}
	for _, item := range inbox {
		if item.State != workspace.WorkInboxProposalReady && item.State != workspace.WorkInboxNeedsClarification {
			continue
		}
		title := item.SourceTitle
		if strings.TrimSpace(title) == "" {
			title = "Входящее предложение"
		}
		view.NeedsConfirmation = append([]workReviewNeed{{
			Kind: "inbox", ID: item.ID, Title: workTruncate(title, workCapTitle),
			Text: workTruncate(item.Text, workCapValue),
		}}, view.NeedsConfirmation...)
	}
	sortReviewTasks(view.Done)
	sortReviewTasks(view.Remaining)
	sortReviewTasks(view.ToMove)
	sortReviewTasks(view.NewCommitments)
	counts := map[string]int{}
	for _, evs := range events {
		for _, e := range evs {
			if e.CreatedAt.After(dayStart) && e.CreatedAt.Before(dayEnd) {
				counts[e.Kind]++
			}
		}
	}
	for kind, count := range counts {
		view.Changed = append(view.Changed, workReviewChange{Kind: kind, Count: count})
	}
	sort.SliceStable(view.Changed, func(i, j int) bool {
		if view.Changed[i].Count != view.Changed[j].Count {
			return view.Changed[i].Count > view.Changed[j].Count
		}
		return view.Changed[i].Kind < view.Changed[j].Kind
	})
	view.Summary = workReviewDigest(view)
	return view
}

// workReviewDigest renders the deterministic Russian summary bullets.
func workReviewDigest(view workReviewView) []string {
	out := []string{}
	if n := len(view.Done); n > 0 {
		out = append(out, fmt.Sprintf("Выполнено за день: %d.", n))
	}
	if n := len(view.Remaining); n > 0 {
		out = append(out, fmt.Sprintf("Осталось запланированным: %d.", n))
	}
	if n := len(view.ToMove); n > 0 {
		out = append(out, fmt.Sprintf("К переносу: %d.", n))
	}
	if n := len(view.NewCommitments); n > 0 {
		out = append(out, fmt.Sprintf("Новых обязательств: %d.", n))
	}
	if n := len(view.NeedsConfirmation); n > 0 {
		out = append(out, fmt.Sprintf("Ждут твоего решения: %d.", n))
	}
	if n := len(view.Changed); n > 0 {
		out = append(out, fmt.Sprintf("Изменений за день: %d.", n))
	}
	if len(out) == 0 {
		out = append(out, "День прошёл спокойно: изменений нет.")
	}
	return out
}

// workReviewFacts renders the digest as the compact factual text the model
// narrates — lists stay the stored facts, the model may only summarize them.
func workReviewFacts(view workReviewView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "день: %s\n", view.Date)
	fmt.Fprintf(&b, "выполнено: %d\n", len(view.Done))
	for _, t := range view.Done {
		fmt.Fprintf(&b, "  - %s\n", t.Title)
	}
	fmt.Fprintf(&b, "осталось запланированным: %d\n", len(view.Remaining))
	for _, t := range view.Remaining {
		fmt.Fprintf(&b, "  - %s\n", t.Title)
	}
	fmt.Fprintf(&b, "к переносу: %d\n", len(view.ToMove))
	for _, t := range view.ToMove {
		fmt.Fprintf(&b, "  - %s\n", t.Title)
	}
	fmt.Fprintf(&b, "новых обязательств: %d\n", len(view.NewCommitments))
	fmt.Fprintf(&b, "ждут решения: %d\n", len(view.NeedsConfirmation))
	for _, n := range view.NeedsConfirmation {
		fmt.Fprintf(&b, "  - %s: %s\n", n.Title, n.Text)
	}
	for _, c := range view.Changed {
		fmt.Fprintf(&b, "изменение %s: %d\n", c.Kind, c.Count)
	}
	return b.String()
}

// workReviewSystemPrompt is the review narrative contract: summary bullets
// over the stored facts, nothing invented.
const workReviewSystemPrompt = `Ты — супервайзер персональной рабочей системы. Пишешь короткий итог дня по ТОЛЬКО приведённым фактам.
Правила:
- 1-5 пунктов по-русски (до 200 символов каждый).
- Списки не пересказывай дословно — только главный вывод по ним.
- Не добавляй задачи, имена и числа, которых нет в фактах.
- Без markdown-разметки, только текст пунктов.
Ответь строго JSON вида {"summary": ["пункт 1", "пункт 2", ...]} без пояснений.`

// buildWorkReview gathers the digest facts and optionally runs the supervisor
// model on top (the generateUserBrief pattern): the lists are always the
// stored facts, only the summary may become a narrative, and any model
// failure silently degrades to the deterministic bullets.
func (r *workOSRoutes) buildWorkReview(ctx context.Context, userID, date string, loc *time.Location) (workReviewView, error) {
	tasks, err := r.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, Limit: 1000})
	if err != nil {
		return workReviewView{}, err
	}
	inbox, err := r.store.ListWorkInboxItems(ctx, userID, "open")
	if err != nil {
		return workReviewView{}, err
	}
	// Event scan is per task (the frozen store has no cross-task listing):
	// bounded to the most recently touched tasks of the user.
	mine := mineWorkTasks(tasks, userID)
	sort.SliceStable(mine, func(i, j int) bool { return mine[i].UpdatedAt.After(mine[j].UpdatedAt) })
	if len(mine) > workReviewEventScanMax {
		mine = mine[:workReviewEventScanMax]
	}
	events := map[string][]workspace.WorkTaskEvent{}
	for i := range mine {
		evs, err := r.store.ListWorkTaskEvents(ctx, mine[i].ID, 100)
		if err == nil && len(evs) > 0 {
			events[mine[i].ID] = evs
		}
	}
	view := buildWorkReview(userID, tasks, inbox, events, date, time.Now().UTC(), loc)
	if r.modelClient != nil {
		modelCtx := withSupervisorPurpose(ctx, "work_review")
		if client, err := r.modelClient(modelCtx); err == nil {
			completion, err := client.Complete(modelCtx, []llm.Message{
				{Role: "system", Content: workReviewSystemPrompt},
				{Role: "user", Content: "Факты:\n" + workReviewFacts(view)},
			}, nil)
			if err == nil {
				if summary, serr := sanitizeUserBriefSummary(completion.Content); serr == nil {
					view.Summary = summary
				} else if r.log != nil {
					r.log.Warn("work review summary rejected", "user", userID, "error", serr)
				}
			} else if r.log != nil {
				r.log.Warn("work review model call failed", "user", userID, "error", err)
			}
		} else if r.log != nil {
			r.log.Warn("work review model unavailable", "user", userID, "error", err)
		}
	}
	return view, nil
}

// workReviewEventScanMax bounds the per-task event scan of the review digest.
const workReviewEventScanMax = 300

// ---- notifications (audit §7.5) ----

// workNotification is one derived feed entry: no read state, the badge is the
// count (§7.5). IDs are stable so the same fact never duplicates.
type workNotification struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Title     string    `json:"title"`
	Text      string    `json:"text"`
	TaskID    string    `json:"task_id,omitempty"`
	ItemID    string    `json:"item_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// buildNotifications derives the 7-day feed (§7.5): open proposals and
// delegation offers from the inbox, delegation outcomes and unblock events
// from the task history, tasks in review and overdue tasks from their rows.
func (r *workOSRoutes) buildNotifications(ctx context.Context, userID string, now time.Time) []workNotification {
	since := now.Add(-7 * 24 * time.Hour)
	byID := map[string]workNotification{}
	add := func(n workNotification) {
		if n.CreatedAt.Before(since) {
			return
		}
		if _, exists := byID[n.ID]; !exists {
			byID[n.ID] = n
		}
	}

	if items, err := r.store.ListWorkInboxItems(ctx, userID, "open"); err == nil {
		for _, item := range items {
			switch item.Classification {
			case "delegation_offer":
				add(workNotification{
					ID: "delegation_offer:" + item.ID, Kind: "delegation_offer",
					Title: "Вам передают задачу", Text: workTruncate(item.Text, workCapValue),
					ItemID: item.ID, CreatedAt: item.CreatedAt,
				})
			default:
				if item.State == workspace.WorkInboxProposalReady || item.State == workspace.WorkInboxNeedsClarification {
					add(workNotification{
						ID: "proposal:" + item.ID, Kind: "proposal",
						Title: "Предложение супервайзера", Text: workTruncate(item.Text, workCapValue),
						ItemID: item.ID, CreatedAt: item.CreatedAt,
					})
				}
			}
		}
	}

	tasks, err := r.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, Limit: 1000})
	if err != nil {
		return []workNotification{}
	}
	for _, t := range mineWorkTasks(tasks, userID) {
		t := t
		if t.Status == workspace.WorkStatusReview {
			add(workNotification{
				ID: "review_ready:" + t.ID, Kind: "review_ready",
				Title: "Задача готова к проверке", Text: workTruncate(t.Title, workCapValue),
				TaskID: t.ID, CreatedAt: t.UpdatedAt,
			})
		}
		if workdayActive(&t) && t.Deadline != nil && t.Deadline.Before(now) {
			add(workNotification{
				ID: "overdue:" + t.ID, Kind: "overdue",
				Title: "Задача просрочена", Text: workTruncate(t.Title, workCapValue),
				TaskID: t.ID, CreatedAt: *t.Deadline,
			})
		}
		// Delegation outcomes and unblock events live in the task history; only
		// recently touched tasks (and delegated ones) can carry them.
		if t.Delegation == nil && t.UpdatedAt.Before(since) {
			continue
		}
		events, err := r.store.ListWorkTaskEvents(ctx, t.ID, 100)
		if err != nil {
			continue
		}
		for _, e := range events { // newest first
			if e.CreatedAt.Before(since) {
				break
			}
			payload := map[string]any{}
			_ = json.Unmarshal(e.Payload, &payload)
			status, _ := payload["delegation_status"].(string)
			if t.Delegation != nil && t.Delegation.Kind == "human" &&
				(status == workDelegationAccepted || status == workDelegationRejected) {
				title := "Делегирование принято"
				if status == workDelegationRejected {
					title = "Делегирование отклонено"
				}
				add(workNotification{
					ID: "delegation_result:" + t.ID, Kind: "delegation_result",
					Title: title, Text: workTruncate(t.Title, workCapValue),
					TaskID: t.ID, CreatedAt: e.CreatedAt,
				})
			}
			if e.Kind == "task.unblocked" {
				add(workNotification{
					ID: "unblocked:" + t.ID, Kind: "unblocked",
					Title: "Задача разблокирована", Text: workTruncate(t.Title, workCapValue),
					TaskID: t.ID, CreatedAt: e.CreatedAt,
				})
			}
		}
	}

	out := make([]workNotification, 0, len(byID))
	for _, n := range byID {
		out = append(out, n)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > workNotificationsMax {
		out = out[:workNotificationsMax]
	}
	return out
}

const workNotificationsMax = 50
