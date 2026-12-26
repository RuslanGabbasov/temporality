package main

// Desktop task commands (§16.2) and the WorkTask → desktopTask projection.
// One task is one workspace.WorkTask row (§3.2: no separate registry); the
// desktop shape is a mapping onto the smaller protocol enum, never a copy.
// Mutations follow the workOS API (workos.go): the same history events, the
// same provenance refs, plus a durable outbox event per mutation so the
// desktop's cache can follow the stream.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// Optional store capabilities the frozen desktopStore interface does not carry.
// The real *workspace.Store satisfies all of them; a minimal store may only
// support reads, in which case the corresponding commands fail cleanly.
type desktopTaskDeleter interface {
	DeleteWorkTask(ctx context.Context, id string) error
}

type desktopTaskParticipantLister interface {
	ListWorkTaskParticipants(ctx context.Context, taskID string) ([]workspace.WorkTaskParticipant, error)
}

type desktopExecTaskCreator interface {
	CreateTask(ctx context.Context, t *workspace.Task) error
}

// desktopTaskVersionedUpdater — оптимистическая блокировка записи задачи
// (UpdateWorkTaskVersioned со сверкой expected_version); *workspace.Store её
// реализует, стор без неё получает неатомарную сверку версии до записи.
type desktopTaskVersionedUpdater interface {
	UpdateWorkTaskVersioned(ctx context.Context, t *workspace.WorkTask, expectedVersion int64) error
}

// desktopVersionConflictError — 409 version_conflict: клиент прислал
// устаревший expected_version. Несёт server_version для тела ответа.
type desktopVersionConflictError struct {
	serverVersion int64
}

func (e *desktopVersionConflictError) Error() string {
	return fmt.Sprintf("version conflict: expected_version is stale, server_version=%d", e.serverVersion)
}

func (d *desktopAPI) registerDesktopTaskRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("POST /v1/desktop/tasks", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var cmd desktopCreateTaskCommand
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		task, status, err := d.createDesktopTask(req.Context(), userID, &cmd)
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, status, map[string]any{"task": desktopTaskView(task)})
	})

	mux.HandleFunc("PATCH /v1/desktop/tasks/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var cmd desktopUpdateTaskCommand
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		task, status, err := d.updateDesktopTask(req.Context(), userID, req.PathValue("id"), &cmd)
		if err != nil {
			var conflict *desktopVersionConflictError
			if errors.As(err, &conflict) {
				writeJSON(w, http.StatusConflict, map[string]any{
					"code": "version_conflict", "message": conflict.Error(),
					"conflict": true, "server_version": conflict.serverVersion,
				})
				return
			}
			writeError(w, status, err)
			return
		}
		writeJSON(w, status, map[string]any{"task": desktopTaskView(task)})
	})

	mux.HandleFunc("DELETE /v1/desktop/tasks/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		status, err := d.deleteDesktopTask(req.Context(), userID, req.PathValue("id"))
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, status, map[string]any{"deleted": true})
	})

	mux.HandleFunc("POST /v1/desktop/tasks/{id}/delegate", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var cmd desktopDelegateTaskCommand
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		agentTask, status, err := d.delegateDesktopTask(req.Context(), userID, req.PathValue("id"), &cmd)
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, status, map[string]any{"agent_task": agentTask})
	})

	// Отмена делегирования (§3.2): задача отвязывается от агента, статус —
	// в планы (зеркало delegateDesktopTask). Уже неделегированная — 422.
	mux.HandleFunc("DELETE /v1/desktop/tasks/{id}/delegation", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		task, ok := d.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		if task.Delegation == nil {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("the task is not delegated"))
			return
		}
		old := *task
		task.Delegation = nil
		task.Status = workspace.WorkStatusReady
		if err := d.store.UpdateWorkTask(req.Context(), task); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		for _, ev := range workTaskDiffEvents(old, task) {
			d.recordTaskEvent(req.Context(), userID, task.ID, ev.kind, ev.payload)
		}
		_ = d.store.RecordAccessAudit(req.Context(), userID, "work_task.updated", "work_task", task.ID, map[string]any{
			"title": task.Title, "delegation_cleared": true,
		})
		d.emitDesktopEvent(req.Context(), userID, "task.updated", task.ID, map[string]any{
			"task_id": task.ID, "task": desktopTaskView(task), "delegation_cleared": true,
		})
		writeJSON(w, http.StatusOK, map[string]any{"task": desktopTaskView(task)})
	})

	// Каталог людей: выбор исполнителя при делегировании человеку (§3.2).
	mux.HandleFunc("GET /v1/desktop/users", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		if _, ok := d.user(req); !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		users, err := d.store.ListUsers(req.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		out := []desktopUser{}
		for _, user := range users {
			if !user.Active {
				continue
			}
			name := user.Name
			if name == "" {
				name = user.ID
			}
			out = append(out, desktopUser{
				ID:           user.ID,
				DisplayName:  name,
				Email:        user.Email,
				Availability: "unknown",
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"users": out})
	})

	// Создание целей перенесено в desktop_teamos.go (§5.3): рабочая модель
	// цели — work_goal; легаси saga-only путь остаётся фоллбэком там же.
}

// ---- commands ----

// createDesktopTask is POST /v1/desktop/tasks: quick capture (§3.2) — the
// task lands in the work model's personal inbox, like the client reference
// does on the wire (status "inbox", priority "normal").
func (d *desktopAPI) createDesktopTask(ctx context.Context, userID string, cmd *desktopCreateTaskCommand) (*workspace.WorkTask, int, error) {
	title := strings.TrimSpace(cmd.Title)
	if title == "" {
		title = strings.TrimSpace(cmd.Text)
	}
	if title == "" {
		return nil, http.StatusUnprocessableEntity, workOSInvalid("title is required")
	}
	priority := "medium"
	if cmd.Priority != "" {
		mapped, ok := desktopPriorityToWork(cmd.Priority)
		if !ok {
			return nil, http.StatusUnprocessableEntity, workOSInvalid("priority must be critical, high, normal or low")
		}
		priority = mapped
	}
	if cmd.EstimateMinutes != nil && *cmd.EstimateMinutes < 0 {
		return nil, http.StatusUnprocessableEntity, workOSInvalid("estimate_minutes must be >= 0")
	}
	goalID := strings.TrimSpace(cmd.GoalID)
	stageID := strings.TrimSpace(cmd.StageID)
	task := &workspace.WorkTask{
		ID:               "task-" + shortID(),
		Title:            workTruncate(title, workCapTitle),
		Status:           workspace.WorkStatusInbox,
		Priority:         priority,
		OwnerID:          userID,
		CreatedBy:        userID,
		Deadline:         cmd.DueAt,
		DeadlineType:     "none",
		ScheduledStart:   cmd.ScheduledAt,
		EstimatedMinutes: cmd.EstimateMinutes,
		ProjectID:        strings.TrimSpace(cmd.ProjectID),
		GoalID:           goalID,
		StageID:          stageID,
		Tags:             []string{},
		ContextRefs:      []workspace.WorkContextRef{},
		SourceRefs:       []workspace.WorkContextRef{},
	}
	// Описание сохраняется: его несёт и делегирование агенту (промпт рана
	// строится из заголовка И описания — workDelegationPrompt), поэтому
	// потерянное описание молча теряло и рабочую папку `@folder:` задачи.
	if description := workTruncate(strings.TrimSpace(cmd.Description), workCapValue); description != "" {
		task.Description = description
	}
	if task.Deadline != nil {
		task.DeadlineType = "target"
	}
	if cmd.SourceInboxItemID != "" {
		item, err := d.store.GetWorkInboxItem(ctx, strings.TrimSpace(cmd.SourceInboxItemID))
		if err != nil || item.UserID != userID {
			return nil, http.StatusUnprocessableEntity, workOSInvalid("source_inbox_item_id: inbox item not found")
		}
		task.SourceRefs = appendUniqueRef(task.SourceRefs, desktopInboxSourceRef(item))
	}
	if err := d.store.CreateWorkTask(ctx, task); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	d.recordTaskEvent(ctx, userID, task.ID, "task.created",
		map[string]any{"title": task.Title, "inbox": cmd.SourceInboxItemID})
	_ = d.store.RecordAccessAudit(ctx, userID, "work_task.created", "work_task", task.ID,
		map[string]any{"title": task.Title})
	d.emitDesktopEvent(ctx, userID, "task.created", task.ID,
		map[string]any{"task_id": task.ID, "task": desktopTaskView(task)})
	return task, http.StatusCreated, nil
}

// updateDesktopTask is PATCH /v1/desktop/tasks/{id}: the desktop command is a
// subset of the workOS task input, translated onto it so status flips keep
// completed_at and the deadline type in sync. expected_version enforces
// optimistic locking: a stale base fails with desktopVersionConflictError
// (409 + server_version) instead of silently overwriting.
func (d *desktopAPI) updateDesktopTask(ctx context.Context, userID, taskID string, cmd *desktopUpdateTaskCommand) (*workspace.WorkTask, int, error) {
	task, ok := d.visibleTask(ctx, taskID, userID)
	if !ok {
		return nil, http.StatusNotFound, workspace.ErrNotFound
	}
	if cmd.ExpectedVersion != nil && *cmd.ExpectedVersion < 0 {
		return nil, http.StatusUnprocessableEntity, workOSInvalid("expected_version must be >= 0")
	}
	in, err := desktopUpdateInput(cmd)
	if err != nil {
		return nil, http.StatusUnprocessableEntity, err
	}
	old := *task
	if err := applyWorkTaskInput(task, in); err != nil {
		return nil, workOSErrStatus(err), err
	}
	// Team OS (§6.3): перенос задачи между целью/этапом — set-only, пустое
	// значение поле не трогает; явный сброс не нужен (архив цели чистит
	// привязки на сервере).
	if goalID := strings.TrimSpace(cmd.GoalID); goalID != "" {
		task.GoalID = goalID
	}
	if stageID := strings.TrimSpace(cmd.StageID); stageID != "" {
		task.StageID = stageID
	}
	if err := d.updateVersioned(ctx, task, cmd.ExpectedVersion); err != nil {
		var conflict *desktopVersionConflictError
		if errors.As(err, &conflict) {
			return nil, http.StatusConflict, conflict
		}
		return nil, workOSErrStatus(err), err
	}
	for _, ev := range workTaskDiffEvents(old, task) {
		d.recordTaskEvent(ctx, userID, task.ID, ev.kind, ev.payload)
	}
	_ = d.store.RecordAccessAudit(ctx, userID, "work_task.updated", "work_task", task.ID,
		map[string]any{"title": task.Title})
	d.emitDesktopEvent(ctx, userID, "task.updated", task.ID,
		map[string]any{"task_id": task.ID, "task": desktopTaskView(task)})
	if task.Status == workspace.WorkStatusDone && old.Status != workspace.WorkStatusDone {
		d.emitDesktopEvent(ctx, userID, "task.completed", task.ID,
			map[string]any{"task_id": task.ID, "task": desktopTaskView(task)})
	}
	return task, http.StatusOK, nil
}

// updateVersioned пишет задачу с проверкой expected_version (work_task.version):
// расхождение — desktopVersionConflictError с текущей версией строки. Без
// версии — прежнее поведение (простая запись); атомарная проверка доступна
// сторам с desktopTaskVersionedUpdater, остальные сверяют версию до записи.
func (d *desktopAPI) updateVersioned(ctx context.Context, task *workspace.WorkTask, expected *int64) error {
	if expected == nil {
		return d.store.UpdateWorkTask(ctx, task)
	}
	if *expected != task.Version {
		return &desktopVersionConflictError{serverVersion: task.Version}
	}
	updater, ok := d.store.(desktopTaskVersionedUpdater)
	if !ok {
		return d.store.UpdateWorkTask(ctx, task)
	}
	if err := updater.UpdateWorkTaskVersioned(ctx, task, *expected); err != nil {
		if errors.Is(err, workspace.ErrVersionConflict) {
			return &desktopVersionConflictError{serverVersion: task.Version}
		}
		return err
	}
	return nil
}

// deleteDesktopTask is DELETE /v1/desktop/tasks/{id} (the workOS delete: the
// row goes away whole, history included).
func (d *desktopAPI) deleteDesktopTask(ctx context.Context, userID, taskID string) (int, error) {
	task, ok := d.visibleTask(ctx, taskID, userID)
	if !ok {
		return http.StatusNotFound, workspace.ErrNotFound
	}
	deleter, ok := d.store.(desktopTaskDeleter)
	if !ok {
		return http.StatusInternalServerError, errors.New("task deletion is not supported by the store")
	}
	if err := deleter.DeleteWorkTask(ctx, task.ID); err != nil {
		return workOSErrStatus(err), err
	}
	_ = d.store.RecordAccessAudit(ctx, userID, "work_task.deleted", "work_task", task.ID,
		map[string]any{"title": task.Title})
	d.emitDesktopEvent(ctx, userID, "task.deleted", task.ID,
		map[string]any{"task_id": task.ID, "title": task.Title})
	return http.StatusOK, nil
}

// delegateDesktopTask is POST /v1/desktop/tasks/{id}/delegate: the workOS
// delegate-agent flow minus the run start (the run is a separate concern) —
// an execution unit (workspace.Task) plus work_task.delegation{kind: agent}.
// Re-delegating the same task to the same agent reuses the agent task.
func (d *desktopAPI) delegateDesktopTask(ctx context.Context, userID, taskID string, cmd *desktopDelegateTaskCommand) (*desktopAgentTask, int, error) {
	task, ok := d.visibleTask(ctx, taskID, userID)
	if !ok {
		return nil, http.StatusNotFound, workspace.ErrNotFound
	}
	agentID := strings.TrimSpace(cmd.AgentID)
	if agentID == "" {
		return nil, http.StatusUnprocessableEntity, workOSInvalid("agent_id is required")
	}
	instructions := workTruncate(strings.TrimSpace(cmd.Instructions), workCapValue)
	if task.Delegation != nil && task.Delegation.Kind == "agent" &&
		task.Delegation.AgentID == agentID && task.Delegation.WorkspaceTaskID != "" {
		view := desktopAgentTaskFromDelegation(task)
		return &view, http.StatusOK, nil
	}
	projectID := strings.TrimSpace(task.ProjectID)
	if projectID == "" {
		return nil, http.StatusUnprocessableEntity, workOSInvalid("project is not selected")
	}
	if _, err := d.store.GetWorkProject(ctx, projectID); err != nil {
		return nil, workOSErrStatus(err), err
	}
	creator, ok := d.store.(desktopExecTaskCreator)
	if !ok {
		return nil, http.StatusInternalServerError, errors.New("task delegation is not supported by the store")
	}
	now := time.Now().UTC()
	workspaceTaskID := "wtask-" + shortID()
	execTask := &workspace.Task{
		ID: workspaceTaskID, ProjectID: projectID, AgentID: agentID,
		Title:  workTruncate(task.Title, workCapTitle),
		Prompt: workDelegationPrompt("execute", task, instructions),
	}
	if err := creator.CreateTask(ctx, execTask); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	old := *task
	task.Delegation = &workspace.WorkDelegation{
		Kind: "agent", AgentID: agentID, WorkspaceTaskID: workspaceTaskID,
		RequestedAt: &now, ExpectedResult: instructions,
	}
	task.Status = workspace.WorkStatusInProgress
	if err := d.store.UpdateWorkTask(ctx, task); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	d.recordTaskEvent(ctx, userID, task.ID, "task.delegated", map[string]any{
		"kind": "agent", "agent_id": agentID, "workspace_task_id": workspaceTaskID,
		"mode": "execute", "delegation_status": workDelegationPending, "expected_result": instructions,
	})
	if old.Status != task.Status {
		d.recordTaskEvent(ctx, userID, task.ID, "task.status_changed",
			map[string]any{"from": old.Status, "to": task.Status})
	}
	_ = d.store.RecordAccessAudit(ctx, userID, "work_task.delegated", "work_task", task.ID,
		map[string]any{"kind": "agent", "agent_id": agentID, "workspace_task_id": workspaceTaskID})
	view := desktopAgentTaskFromDelegation(task)
	d.emitDesktopEvent(ctx, userID, "task.delegated", task.ID, map[string]any{
		"task_id": task.ID, "task": desktopTaskView(task),
		"agent_id": agentID, "agent_task_id": workspaceTaskID,
	})
	return &view, http.StatusOK, nil
}

// ---- request shaping ----

// desktopUpdateInput translates the desktop update command onto the workOS
// task input. nil keeps a field untouched; clear_* explicitly drop a date.
func desktopUpdateInput(cmd *desktopUpdateTaskCommand) (*workTaskInput, error) {
	in := &workTaskInput{}
	if cmd.Title != "" {
		title := strings.TrimSpace(cmd.Title)
		in.Title = &title
	}
	if cmd.Description != "" {
		description := cmd.Description
		in.Description = &description
	}
	if cmd.Status != "" {
		status, ok := desktopStatusToWork(cmd.Status)
		if !ok {
			return nil, workOSInvalid("status must be inbox, planned, in_progress, blocked, delegated, completed or cancelled")
		}
		in.Status = &status
	}
	if cmd.Priority != "" {
		priority, ok := desktopPriorityToWork(cmd.Priority)
		if !ok {
			return nil, workOSInvalid("priority must be critical, high, normal or low")
		}
		in.Priority = &priority
	}
	if cmd.Assignee != "" {
		assignee := strings.TrimSpace(cmd.Assignee)
		in.OwnerID = &assignee
	}
	if cmd.DueAt != nil {
		deadline := formatTimePtr(cmd.DueAt)
		in.Deadline = &deadline
	}
	if cmd.ScheduledAt != nil {
		start := formatTimePtr(cmd.ScheduledAt)
		in.ScheduledStart = &start
	}
	if cmd.EstimateMinutes != nil {
		in.EstimatedMinutes = cmd.EstimateMinutes
	}
	if cmd.ClearDueAt {
		empty := ""
		in.Deadline = &empty
	}
	if cmd.ClearScheduledAt {
		empty := ""
		in.ScheduledStart = &empty
	}
	return in, nil
}

// desktopStatusToWork maps the desktop status enum onto the work vocabulary.
// "planned" is the desktop's single not-started slot (proposed/ready/scheduled
// on the wire); "delegated" is derived on read, a hand-off moves the row to
// in_progress exactly like the workOS delegate-agent flow.
func desktopStatusToWork(status string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "inbox":
		return workspace.WorkStatusInbox, true
	case "planned":
		return workspace.WorkStatusReady, true
	case "in_progress", "delegated":
		return workspace.WorkStatusInProgress, true
	case "blocked":
		return workspace.WorkStatusBlocked, true
	case "completed":
		return workspace.WorkStatusDone, true
	case "cancelled":
		return workspace.WorkStatusCancelled, true
	default:
		return "", false
	}
}

func desktopPriorityToWork(priority string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(priority)) {
	case "critical", "high", "low":
		return strings.ToLower(strings.TrimSpace(priority)), true
	case "normal":
		return "medium", true
	default:
		return "", false
	}
}

// ---- WorkTask → desktopTask ----

// desktopTaskView is the read projection of one row. Archived tasks have no
// desktop status and are dropped by collectTasks instead of mapped.
func desktopTaskView(t *workspace.WorkTask) desktopTask {
	view := desktopTask{
		ID:              t.ID,
		Title:           t.Title,
		Description:     t.Description,
		Status:          desktopTaskStatus(t.Status),
		Priority:        desktopTaskPriority(t.Priority),
		DueAt:           t.Deadline,
		ScheduledAt:     t.ScheduledStart,
		EstimateMinutes: t.EstimatedMinutes,
		Assignee:        t.OwnerID,
		ProjectID:       t.ProjectID,
		WorkspaceIDs:    []string{},
		GoalID:          t.GoalID,
		StageID:         t.StageID,
		CreatedAt:       t.CreatedAt,
		UpdatedAt:       t.UpdatedAt,
		Version:         t.Version,
		CompletedAt:     t.CompletedAt,
	}
	if t.ProjectID != "" {
		// The task's team workspace is its project (collectWorkspaces).
		view.WorkspaceIDs = []string{t.ProjectID}
	}
	if t.Delegation != nil && t.Delegation.Kind == "agent" {
		view.DelegatedAgentID = t.Delegation.AgentID
		view.DelegatedAgentTaskID = t.Delegation.WorkspaceTaskID
	}
	if len(t.SourceRefs) > 0 {
		ref := t.SourceRefs[0]
		view.Source = &desktopExternalSource{System: ref.Kind, ExternalID: ref.Ref, URL: ref.URL}
	}
	return view
}

// desktopTaskStatus maps the work status vocabulary onto the smaller desktop
// enum. `review` (agent result awaiting the human check) has no desktop slot
// and stays an open obligation, so it reads as "planned".
func desktopTaskStatus(status string) string {
	switch status {
	case workspace.WorkStatusInbox:
		return "inbox"
	case workspace.WorkStatusInProgress:
		return "in_progress"
	case workspace.WorkStatusWaiting, workspace.WorkStatusBlocked:
		return "blocked"
	case workspace.WorkStatusDone:
		return "completed"
	case workspace.WorkStatusCancelled:
		return "cancelled"
	default: // proposed, ready, scheduled, review
		return "planned"
	}
}

// desktopTaskPriority maps the work priorities onto the desktop enum (the
// middle level reads "normal" on the wire).
func desktopTaskPriority(priority string) string {
	switch strings.ToLower(strings.TrimSpace(priority)) {
	case "critical", "high", "low":
		return strings.ToLower(strings.TrimSpace(priority))
	default:
		return "normal"
	}
}

// desktopAgentTaskFromDelegation is the agent-task slice of a delegated task:
// the execution unit id and agent ride on work_task.delegation, the state is
// derived from the task itself (the same idea as the delegation sweep).
func desktopAgentTaskFromDelegation(task *workspace.WorkTask) desktopAgentTask {
	view := desktopAgentTask{
		SourceTaskID: task.ID,
		WorkspaceID:  task.ProjectID,
		Title:        task.Title,
		Status:       "running",
		ArtifactIDs:  []string{},
		UpdatedAt:    task.UpdatedAt,
	}
	if d := task.Delegation; d != nil {
		view.ID = d.WorkspaceTaskID
		view.AgentID = d.AgentID
		view.ExpectedResult = d.ExpectedResult
		if d.RequestedAt != nil {
			view.CreatedAt = *d.RequestedAt
		}
	}
	if view.CreatedAt.IsZero() {
		view.CreatedAt = task.CreatedAt
	}
	if task.Expectation != nil {
		view.BlockedReason = task.Expectation.Blocker
	}
	switch task.Status {
	case workspace.WorkStatusDone:
		view.Status = "completed"
		view.CompletedAt = task.CompletedAt
	case workspace.WorkStatusCancelled:
		view.Status = "failed"
	case workspace.WorkStatusBlocked, workspace.WorkStatusWaiting:
		view.Status = "blocked"
	}
	return view
}

// ---- snapshot sections ----

func (d *desktopAPI) collectTasks(ctx context.Context, userID string) ([]desktopTask, error) {
	tasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID})
	if err != nil {
		return nil, err
	}
	out := make([]desktopTask, 0, len(tasks))
	for i := range tasks {
		if tasks[i].Status == workspace.WorkStatusArchived {
			continue
		}
		out = append(out, desktopTaskView(&tasks[i]))
	}
	d.attachTaskRecurrences(ctx, out)
	return out, nil
}

// desktopRecurrenceLister — опциональный store-хук правил повторения (§3.5);
// без него списки просто не несут recurrence.
type desktopRecurrenceLister interface {
	ListRecurrencesForTasks(ctx context.Context, taskIDs []string) (map[string]workspace.WorkRecurrence, error)
}

// attachTaskRecurrences наполняет desktopTask.Recurrence для списков задач.
func (d *desktopAPI) attachTaskRecurrences(ctx context.Context, tasks []desktopTask) {
	lister, ok := d.store.(desktopRecurrenceLister)
	if !ok || len(tasks) == 0 {
		return
	}
	ids := make([]string, 0, len(tasks))
	for i := range tasks {
		ids = append(ids, tasks[i].ID)
	}
	rules, err := lister.ListRecurrencesForTasks(ctx, ids)
	if err != nil || len(rules) == 0 {
		return
	}
	for i := range tasks {
		if r, found := rules[tasks[i].ID]; found {
			tasks[i].Recurrence = desktopRecurrenceFrom(&r)
		}
	}
}

func (d *desktopAPI) collectProjects(ctx context.Context, userID string) ([]desktopProject, error) {
	projects, err := d.store.ListWorkProjects(ctx)
	if err != nil {
		return nil, err
	}
	tasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID})
	if err != nil {
		return nil, err
	}
	out := make([]desktopProject, 0, len(projects))
	for i := range projects {
		p := &projects[i]
		if p.Archived {
			continue
		}
		// Свитчер проектов показывает рантаргеты — только классические строки
		// (docs/entity-model.md §2.2, §7); workspace-строки читаются как «второй
		// проект» (инцидент «двух Omni»). Семантика как у веб-ListProjects.
		if p.Kind == workspace.ProjectKindWorkspace {
			continue
		}
		members := d.projectMembers(ctx, p, tasks)
		ids := make([]string, 0, len(members))
		for _, m := range members {
			ids = append(ids, m.PersonID)
		}
		out = append(out, desktopProject{
			ID: p.ID, Name: p.Name, Description: p.Description,
			Members: ids, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
		})
	}
	return out, nil
}

// collectWorkspaces is the Team OS projection (§5.2): a WorkProject is the
// shared work context — members are the workspace roster (work_project_member,
// with a derived fallback), goal ids are the project's live goals, task ids
// are the user-visible tasks of the project. Progress считается сервером
// (§14.4) по статистике задач — клиент его не вычисляет.
func (d *desktopAPI) collectWorkspaces(ctx context.Context, userID string) ([]desktopWorkspace, error) {
	projects, err := d.store.ListWorkProjects(ctx)
	if err != nil {
		return nil, err
	}
	tasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, WorkspaceScope: true})
	if err != nil {
		return nil, err
	}
	stageLister, hasStages := d.store.(desktopStageLister)
	out := make([]desktopWorkspace, 0, len(projects))
	for i := range projects {
		p := &projects[i]
		if p.Archived {
			continue
		}
		// Team OS-поверхность («где работают люди», docs/entity-model.md §2.3):
		// показываем только явные workspace-строки — иначе снова «два Omni».
		// Пустой kind читается как классический проект (как в ensureRunProject).
		if p.Kind != workspace.ProjectKindWorkspace {
			continue
		}
		ws := desktopWorkspace{
			ID: p.ID, Name: p.Name, Purpose: p.Description,
			OwnerID: p.OwnerID, Members: d.projectMembers(ctx, p, tasks),
			GoalIDs: []string{}, TaskIDs: []string{},
			CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
		}
		ws.Status = "archived"
		if !p.Archived {
			ws.Status = "active"
		}
		done, total := 0, 0
		for j := range tasks {
			if tasks[j].ProjectID != p.ID {
				continue
			}
			ws.TaskIDs = append(ws.TaskIDs, tasks[j].ID)
			if tasks[j].Status != workspace.WorkStatusCancelled && tasks[j].Status != workspace.WorkStatusArchived {
				total++
				if tasks[j].Status == workspace.WorkStatusDone {
					done++
				}
			}
		}
		if total > 0 {
			pct := float32(done) / float32(total) * 100
			ws.Progress = &pct
		}
		if hasStages {
			stages, err := stageLister.ListWorkStages(ctx, p.ID, false)
			if err == nil {
				ws.StageIDs = []string{}
				for _, st := range stages {
					ws.StageIDs = append(ws.StageIDs, st.ID)
				}
			}
		}
		if d.sagas != nil {
			seen := map[string]bool{}
			for _, saga := range d.sagas(ctx, p.ID) {
				if saga.ID == "" || seen[saga.ID] {
					continue
				}
				seen[saga.ID] = true
				ws.GoalIDs = append(ws.GoalIDs, saga.ID)
			}
		}
		out = append(out, ws)
	}
	return out, nil
}

// collectGoals projects Team OS goals (§5): рабочая модель — work_goal
// (прогресс считает сервер), легаси-саги без work_goal остаются в списке
// для обратной совместимости. Сортировка: новые сверху.
func (d *desktopAPI) collectGoals(ctx context.Context, userID string) ([]desktopGoal, error) {
	goals := []desktopGoal{}
	seen := map[string]bool{}
	if lister, ok := d.store.(desktopGoalLister); ok {
		rows, err := lister.ListWorkGoals(ctx, workspace.WorkGoalFilter{})
		if err != nil {
			return nil, err
		}
		stats, hasStats := d.store.(desktopGoalTaskStats)
		for i := range rows {
			g := &rows[i]
			seen[g.SagaID] = true
			seen[g.ID] = true
			view := desktopGoalView(g)
			if hasStats {
				done, total, err := stats.WorkGoalTaskStats(ctx, g.ID)
				if err == nil {
					if p := workspace.ComputeGoalProgress(g.ProgressKind, g.Criteria, g.Progress, done, total); p != nil {
						pct := float32(*p)
						view.Progress = &pct
					}
				}
			}
			goals = append(goals, view)
		}
	}
	if d.sagas != nil {
		projects, err := d.store.ListWorkProjects(ctx)
		if err != nil {
			return nil, err
		}
		for i := range projects {
			for _, saga := range d.sagas(ctx, projects[i].ID) {
				if saga.ID == "" || seen[saga.ID] || seen[saga.ID+":"+projects[i].ID] {
					continue
				}
				seen[saga.ID] = true
				seen[saga.ID+":"+projects[i].ID] = true
				goals = append(goals, desktopGoal{
					ID:          saga.ID,
					WorkspaceID: projects[i].ID,
					Title:       saga.Title,
					Description: saga.Goal,
					Status:      "active",
					SagaID:      saga.ID,
					UpdatedAt:   time.Now().UTC(),
				})
			}
		}
	}
	return goals, nil
}

// desktopGoalLister — опциональная поверхность рабочих целей (§5.3);
// сторы без Team OS продолжают отдавать легаси saga-only цели.
type desktopGoalLister interface {
	ListWorkGoals(ctx context.Context, f workspace.WorkGoalFilter) ([]workspace.WorkGoal, error)
}

// desktopGoalTaskStats — опциональная статистика задач цели для расчёта
// прогресса на сервере (§14.4: клиент не вычисляет прогресс сам).
type desktopGoalTaskStats interface {
	WorkGoalTaskStats(ctx context.Context, goalID string) (done, total int, err error)
}

// desktopStageLister — опциональный список этапов workspace (§8).
type desktopStageLister interface {
	ListWorkStages(ctx context.Context, projectID string, includeArchived bool) ([]workspace.WorkStage, error)
}

// projectMembers derives the collaboration roster of a project: the persisted
// roster (work_project_member, §4.2) when the store carries it, otherwise the
// project owner plus owners and participants of its tasks.
func (d *desktopAPI) projectMembers(ctx context.Context, project *workspace.WorkProject, tasks []workspace.WorkTask) []desktopWorkspaceMember {
	names := d.userNames(ctx)
	members := []desktopWorkspaceMember{}
	seen := map[string]bool{}
	add := func(userID, role string) {
		userID = strings.TrimSpace(userID)
		if userID == "" || seen[userID] {
			return
		}
		seen[userID] = true
		members = append(members, desktopWorkspaceMember{
			PersonID: userID, Role: role, DisplayName: names[userID],
		})
	}
	add(project.OwnerID, "owner")
	if lister, ok := d.store.(desktopProjectMemberLister); ok {
		if roster, err := lister.ListWorkProjectMembers(ctx, project.ID); err == nil {
			for _, m := range roster {
				add(m.UserID, m.Role)
			}
			if len(members) > 0 {
				return members
			}
		}
	}
	lister, hasParticipants := d.store.(desktopTaskParticipantLister)
	for i := range tasks {
		t := &tasks[i]
		if t.ProjectID != project.ID {
			continue
		}
		add(t.OwnerID, "member")
		add(t.CreatedBy, "member")
		if !hasParticipants {
			continue
		}
		participants, err := lister.ListWorkTaskParticipants(ctx, t.ID)
		if err != nil {
			continue
		}
		for _, p := range participants {
			add(p.UserID, "member")
		}
	}
	return members
}

// ---- shared helpers ----

// visibleTask loads a task and enforces the personal scope (owner, creator or
// participant) — everybody else gets a 404 like a missing row.
func (d *desktopAPI) visibleTask(ctx context.Context, taskID, userID string) (*workspace.WorkTask, bool) {
	task, err := d.store.GetWorkTask(ctx, taskID)
	if err != nil {
		return nil, false
	}
	if task.OwnerID == userID || task.CreatedBy == userID {
		return task, true
	}
	lister, ok := d.store.(desktopTaskParticipantLister)
	if !ok {
		return nil, false
	}
	participants, err := lister.ListWorkTaskParticipants(ctx, task.ID)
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

func (d *desktopAPI) userNames(ctx context.Context) map[string]string {
	names := map[string]string{}
	users, err := d.store.ListUsers(ctx)
	if err != nil {
		return names
	}
	for _, u := range users {
		names[u.ID] = u.Name
	}
	return names
}

// recordTaskEvent appends one entry to the task change history (§11.3 of the
// work OS audit) — the desktop protocol mirrors the same vocabulary.
func (d *desktopAPI) recordTaskEvent(ctx context.Context, actor, taskID, kind string, payload map[string]any) {
	raw, _ := json.Marshal(payload)
	if err := d.store.RecordWorkTaskEvent(ctx, &workspace.WorkTaskEvent{
		TaskID: taskID, Actor: actor, Kind: kind, Payload: raw,
	}); err != nil && d.log != nil {
		d.log.Warn("desktop: task event", "task", taskID, "kind", kind, "err", err)
	}
}
