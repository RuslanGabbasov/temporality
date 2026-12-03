package main

// Delegation (audit §7.4): hand-offs to people and agent execution units.
//
// delegate-human files a `delegation_offer` inbox item FOR THE TARGET and
// flips the task to waiting; the target's accept/reject (the inbox state
// machine in workos.go) transfers or restores the task. delegate-agent
// creates an existing `workspace_task` execution unit (the eventtriggers.go
// pattern) and links it through work_task.delegation — the run itself is
// started by the frontend via POST /v1/workspace/tasks/{id}/runs, so policies,
// quotas and HITL are reused untouched.
//
// The frozen data layer persists kind/agent/run/workspace_task_id/requested_at
// on the task row, while the lifecycle slice of §7.4 (delegation.status,
// delegation.user_id) is recorded in the task event history — every state
// change below writes a `delegation_status` payload (audit §7.5 sanctions
// «из событий задачи») — and is derived on read (workDelegationView), so the
// REST shape of §7.4 is honored without touching workspace/.
//
// The delegation sweep (StartWorkDelegationSweep, ~3 min ticker + the lazy
// pass on GET workday) reconciles agent delegations with their runs: a
// successful run puts the task in review («проверить результат агента»), a
// run set that failed outright blocks it with the last error. Idempotency is
// per run set: the sweep stamps the swept run ids into the event payload and
// skips an unchanged set.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// Delegation lifecycle states (derived, see the file comment).
const (
	workDelegationPending     = "pending"
	workDelegationAccepted    = "accepted"
	workDelegationRejected    = "rejected"
	workDelegationResultReady = "result_ready"
	workDelegationFailed      = "failed"
)

// workDelegationView is the wire shape of task.delegation: the stored link
// plus the lifecycle fields the store keeps in the event history.
type workDelegationView struct {
	Kind            string     `json:"kind"`
	UserID          string     `json:"user_id,omitempty"`
	Name            string     `json:"name,omitempty"`
	Status          string     `json:"status,omitempty"`
	AgentID         string     `json:"agent_id,omitempty"`
	RunID           string     `json:"run_id,omitempty"`
	WorkspaceTaskID string     `json:"workspace_task_id,omitempty"`
	RequestedAt     *time.Time `json:"requested_at,omitempty"`
	ExpectedResult  string     `json:"expected_result,omitempty"`
}

// workTaskView is the task JSON of the API: the stored row with the derived
// delegation slice instead of the bare stored one (the outer field shadows
// WorkTask.Delegation in encoding/json).
type workTaskView struct {
	workspace.WorkTask
	Delegation *workDelegationView `json:"delegation,omitempty"`
}

// delegationView builds the wire shape of task.delegation. UserID comes from
// the stored row (authoritative) with the event history as the fallback for
// rows written before the field existed. Status is derived from the history:
// the newest `delegation_status` wins — accept/reject and the run sweep only
// ever write that event, so it is the source of truth. Unknown state degrades
// to pending — a hand-off always starts there. Name is resolved from the user
// directory so the card reads «передано: Анна», not a bare id.
func (r *workOSRoutes) delegationView(ctx context.Context, task *workspace.WorkTask) *workDelegationView {
	d := task.Delegation
	if d == nil {
		return nil
	}
	view := &workDelegationView{
		Kind: d.Kind, UserID: d.UserID, AgentID: d.AgentID, RunID: d.RunID,
		WorkspaceTaskID: d.WorkspaceTaskID, RequestedAt: d.RequestedAt,
		ExpectedResult: d.ExpectedResult,
	}
	events, err := r.store.ListWorkTaskEvents(ctx, task.ID, 100)
	if err == nil {
		for _, e := range events { // newest first
			payload := map[string]any{}
			_ = json.Unmarshal(e.Payload, &payload)
			if view.Status == "" {
				if s, _ := payload["delegation_status"].(string); s != "" {
					view.Status = s
				}
			}
			if view.UserID == "" && e.Kind == "task.delegated" {
				if u, _ := payload["user_id"].(string); u != "" {
					view.UserID = u
				}
			}
		}
	}
	if view.Status == "" {
		view.Status = workDelegationPending
	}
	if view.UserID != "" {
		view.Name = r.userNames(ctx)[view.UserID]
	}
	return view
}

// taskView wraps one task with the derived delegation slice; taskViews maps a
// list (only delegated tasks cost an event read).
func (r *workOSRoutes) taskView(ctx context.Context, task *workspace.WorkTask) workTaskView {
	view := workTaskView{WorkTask: *task}
	if task.Delegation != nil {
		view.Delegation = r.delegationView(ctx, task)
	}
	return view
}

func (r *workOSRoutes) taskViews(ctx context.Context, tasks []workspace.WorkTask) []workTaskView {
	views := make([]workTaskView, 0, len(tasks))
	for i := range tasks {
		views = append(views, r.taskView(ctx, &tasks[i]))
	}
	return views
}

// registerWorkOSDelegationRoutes mounts the §7.4 surface: delegate-human,
// delegate-agent and the read-only participant suggestion.
func (r *workOSRoutes) registerWorkOSDelegationRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("POST /v1/dashboard/tasks/{id}/delegate-human", func(w http.ResponseWriter, req *http.Request) {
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
			UserID         string  `json:"user_id"`
			ExpectedResult string  `json:"expected_result"`
			ExpectedAt     *string `json:"expected_at"`
			Note           string  `json:"note"`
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
		if target == userID {
			writeError(w, 422, workOSInvalid("задачу нельзя делегировать самому себе"))
			return
		}
		if _, err := r.store.GetUser(req.Context(), target); err != nil {
			writeError(w, 422, workOSInvalid("пользователь не найден"))
			return
		}
		expectedAt, err := parseWorkTimeValue(derefString(body.ExpectedAt), true)
		if err != nil {
			writeError(w, 422, workOSInvalid("expected_at: "+err.Error()))
			return
		}
		expectedResult := workTruncate(strings.TrimSpace(body.ExpectedResult), workCapValue)
		note := workTruncate(strings.TrimSpace(body.Note), workCapValue)
		now := time.Now().UTC()

		names := r.userNames(req.Context())
		delegator := names[userID]
		if delegator == "" {
			delegator = userID
		}
		text := fmt.Sprintf("Вам передают задачу: «%s».", strings.TrimSpace(task.Title))
		if note != "" {
			text += " " + note
		}
		proposal := WorkProposal{
			Task: WorkProposalTask{
				Title: workTruncate(task.Title, workCapTitle), Description: task.Description,
				Intent: task.Intent, Priority: task.Priority,
				OwnerID: target, Status: workspace.WorkStatusReady,
				Expectation: &WorkProposalExpectation{
					ExpectedResult: expectedResult, ExpectedAt: derefString(body.ExpectedAt),
				},
			},
			Fields: []WorkProposalField{{
				Field: "delegated_by", Value: workTruncate(delegator, workCapValue),
				Source: "user", Confidence: "high",
				Justification: fmt.Sprintf("Задачу передал(а) %s", delegator),
			}},
			DedupeTaskID: task.ID,
		}
		if note != "" {
			proposal.Fields = append(proposal.Fields, WorkProposalField{
				Field: "note", Value: note, Source: "user", Confidence: "high",
				Justification: "комментарий делегирующего",
			})
		}
		if expectedResult != "" {
			proposal.Fields = append(proposal.Fields, WorkProposalField{
				Field: "expected_result", Value: expectedResult, Source: "user", Confidence: "high",
				Justification: "ожидаемый результат назвал(а) делегирующий",
			})
		}
		if expectedAt != nil {
			proposal.Fields = append(proposal.Fields, WorkProposalField{
				Field: "expected_at", Value: formatTimePtr(expectedAt), Source: "user", Confidence: "high",
				Justification: "срок ответа назвал(а) делегирующий",
			})
		}
		raw, err := json.Marshal(proposal)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		item := &workspace.WorkInboxItem{
			ID: "wi-" + shortID(), UserID: target, Text: workTruncate(text, workCapDescription),
			Classification: "delegation_offer",
			State:          workspace.WorkInboxProposalReady, // no analysis needed — the offer is complete
			SourceKind:     "task", SourceRef: task.ID,
			SourceTitle: workTruncate(task.Title, workCapTitle),
			GroupKey:    task.ID, Proposal: raw,
		}
		if err := r.store.CreateWorkInboxItem(req.Context(), item); err != nil {
			writeError(w, 500, err)
			return
		}
		old := *task
		task.Status = workspace.WorkStatusWaiting
		task.Expectation = &workspace.WorkExpectation{ExpectedResult: expectedResult, ExpectedAt: expectedAt}
		task.Delegation = &workspace.WorkDelegation{Kind: "human", UserID: target, RequestedAt: &now, ExpectedResult: expectedResult}
		if err := r.store.UpdateWorkTask(req.Context(), task); err != nil {
			writeError(w, 500, err)
			return
		}
		r.recordEvent(req.Context(), userID, task.ID, "task.delegated", map[string]any{
			"kind": "human", "user_id": target, "delegation_status": workDelegationPending,
			"expected_result": expectedResult, "note": note,
		})
		if old.Status != task.Status {
			r.recordEvent(req.Context(), userID, task.ID, "task.status_changed",
				map[string]any{"from": old.Status, "to": task.Status})
		}
		_ = r.store.RecordAccessAudit(req.Context(), userID, "work_task.delegated", "work_task", task.ID,
			map[string]any{"kind": "human", "user_id": target})
		task.OwnerName = names[task.OwnerID]
		writeJSON(w, 201, map[string]any{"item": item, "task": r.taskView(req.Context(), task)})
	})

	mux.HandleFunc("POST /v1/dashboard/tasks/{id}/delegate-agent", func(w http.ResponseWriter, req *http.Request) {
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
			AgentID        string `json:"agent_id"`
			ProjectID      string `json:"project_id"`
			Mode           string `json:"mode"`
			Prompt         string `json:"prompt"`
			ExpectedResult string `json:"expected_result"`
		}
		if err := decodeJSON(w, req, &body); err != nil {
			writeError(w, 400, err)
			return
		}
		agentID := strings.TrimSpace(body.AgentID)
		if agentID == "" {
			writeError(w, 422, workOSInvalid("agent_id is required"))
			return
		}
		mode := strings.ToLower(strings.TrimSpace(body.Mode))
		if !workDelegationModes[mode] {
			writeError(w, 422, workOSInvalid("mode must be execute, research, decide, part or review"))
			return
		}
		projectID := strings.TrimSpace(body.ProjectID)
		if projectID == "" {
			projectID = strings.TrimSpace(task.ProjectID)
		}
		if projectID == "" {
			writeError(w, 422, workOSInvalid("проект не выбран"))
			return
		}
		if _, err := r.store.GetProject(req.Context(), projectID); err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		now := time.Now().UTC()
		expectedResult := workTruncate(strings.TrimSpace(body.ExpectedResult), workCapValue)
		workspaceTaskID := "wtask-" + shortID()
		// The execution unit is a plain workspace_task (the eventtriggers.go
		// convention); the run is started later via the existing runs endpoint.
		execTask := &workspace.Task{
			ID: workspaceTaskID, ProjectID: projectID, AgentID: agentID,
			Title:  workTruncate(task.Title, workCapTitle),
			Prompt: workDelegationPrompt(mode, task, strings.TrimSpace(body.Prompt)),
		}
		if err := r.store.CreateTask(req.Context(), execTask); err != nil {
			writeError(w, 500, err)
			return
		}
		task.Delegation = &workspace.WorkDelegation{
			Kind: "agent", AgentID: agentID, WorkspaceTaskID: workspaceTaskID,
			RequestedAt: &now, ExpectedResult: expectedResult,
		}
		task.Status = workspace.WorkStatusInProgress
		if err := r.store.UpdateWorkTask(req.Context(), task); err != nil {
			writeError(w, 500, err)
			return
		}
		r.recordEvent(req.Context(), userID, task.ID, "task.delegated", map[string]any{
			"kind": "agent", "agent_id": agentID, "workspace_task_id": workspaceTaskID,
			"mode": mode, "delegation_status": workDelegationPending, "expected_result": expectedResult,
		})
		_ = r.store.RecordAccessAudit(req.Context(), userID, "work_task.delegated", "work_task", task.ID,
			map[string]any{"kind": "agent", "agent_id": agentID, "workspace_task_id": workspaceTaskID})
		writeJSON(w, 201, map[string]any{
			"delegation":        r.delegationView(req.Context(), task),
			"workspace_task_id": workspaceTaskID,
			"project_id":        projectID,
			"agent_id":          agentID,
		})
	})

	mux.HandleFunc("POST /v1/dashboard/tasks/{id}/suggest-participants", func(w http.ResponseWriter, req *http.Request) {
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
		// The analyzer speaks the inbox item shape — a synthetic (never stored)
		// item reuses the whole prompt/supervisor machinery. Read-only: nothing
		// is mutated, applying stays on POST participants.
		item := &workspace.WorkInboxItem{
			ID: "suggest-" + task.ID, UserID: userID,
			Text:       workParticipantSuggestText(task),
			SourceKind: "task", SourceRef: task.ID,
			SourceTitle: workTruncate(task.Title, workCapTitle),
		}
		// The suggestion prompt asks for ONE answer; the split shape still comes
		// back as a slice — the first (only) element is the proposal.
		items, err := r.analyzer(req.Context(), item, r.workOSUser(req.Context(), userID))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		var proposal *WorkProposal
		if len(items) > 0 {
			proposal = items[0].Proposal
		}
		if proposal == nil {
			proposal = &WorkProposal{}
		}
		names := r.userNames(req.Context())
		participants := []WorkProposalParticipant{}
		seen := map[string]bool{}
		for _, p := range proposal.Links.Participants {
			p.UserID = strings.TrimSpace(p.UserID)
			if p.UserID == "" || seen[p.UserID] {
				continue
			}
			if _, known := names[p.UserID]; !known {
				continue // never suggest a person the user list does not know
			}
			seen[p.UserID] = true
			p.Name = names[p.UserID]
			p.Role = workspace.NormalizeParticipantRole(p.Role)
			participants = append(participants, p)
			if len(participants) == workCapPeople {
				break
			}
		}
		writeJSON(w, 200, map[string]any{
			"proposal": map[string]any{"participants": participants},
		})
	})
}

// workDelegationModes is the mode vocabulary of delegate-agent (§7.4).
var workDelegationModes = map[string]bool{
	"execute": true, "research": true, "decide": true, "part": true, "review": true,
}

// workDelegationModeTemplates are the short Russian mode headers of the
// execution-unit prompt.
var workDelegationModeTemplates = map[string]string{
	"execute":  "Выполни задачу от начала до конца и верни результат.",
	"research": "Исследуй вопрос по задаче: собери факты, источники и варианты; ничего не применяй.",
	"decide":   "Проанализируй задачу и предложи решение с обоснованием.",
	"part":     "Выполни задачу частично: начни с самой важной части и остановись на ближайшей проверочной точке.",
	"review":   "Проверь материалы задачи: найди ошибки, риски и возможности для улучшения.",
}

// workDelegationPrompt composes the execution-unit prompt: the mode template,
// the task's own content, its source refs and the user's extra instruction.
func workDelegationPrompt(mode string, task *workspace.WorkTask, extra string) string {
	var b strings.Builder
	b.WriteString(workDelegationModeTemplates[mode])
	fmt.Fprintf(&b, "\n\nЗадача: %s", strings.TrimSpace(task.Title))
	if strings.TrimSpace(task.Description) != "" {
		fmt.Fprintf(&b, "\nОписание: %s", strings.TrimSpace(task.Description))
	}
	if strings.TrimSpace(task.Intent) != "" {
		fmt.Fprintf(&b, "\nНамерение: %s", strings.TrimSpace(task.Intent))
	}
	if len(task.SourceRefs) > 0 {
		b.WriteString("\nИсточники:")
		for _, ref := range task.SourceRefs {
			fmt.Fprintf(&b, "\n- %s %s %s", ref.Kind, ref.Ref, ref.Title)
		}
	}
	if extra != "" {
		fmt.Fprintf(&b, "\n\nДополнительные указания: %s", extra)
	}
	return b.String()
}

// workParticipantSuggestText is the synthetic analyzer item of the
// participant suggestion (§5.4 of docs/personal-work-os.md).
func workParticipantSuggestText(task *workspace.WorkTask) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Подбери участников для задачи «%s» (роль contributor|reviewer|stakeholder, обоснование и уверенность).", strings.TrimSpace(task.Title))
	if strings.TrimSpace(task.Description) != "" {
		fmt.Fprintf(&b, "\nОписание задачи: %s", strings.TrimSpace(task.Description))
	}
	if strings.TrimSpace(task.Intent) != "" {
		fmt.Fprintf(&b, "\nНамерение: %s", strings.TrimSpace(task.Intent))
	}
	b.WriteString("\nНе создавай и не изменяй задачи — нужен только список участников.")
	return b.String()
}

// ---- delegation sweep (§7.4 «Проверка результатов») ----

// delegationRunState is one sweep's view of the runs behind a delegation.
// The run terminal vocabulary is briefTerminalStatuses (personalbrief.go):
// succeeded/completed = success, failed/cancelled/turn_limit = failure.
type delegationRunState struct {
	Success     bool
	AllTerminal bool
	LastError   string
	Signature   string // the run id set — the sweep idempotency key
}

func delegationRunStateOf(runs []workspace.Run) delegationRunState {
	ids := make([]string, 0, len(runs))
	for _, run := range runs {
		id := run.RunID
		if id == "" {
			id = run.ID
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	state := delegationRunState{AllTerminal: len(runs) > 0, Signature: strings.Join(ids, ",")}
	// ListRuns returns newest first: the newest run error is the blocker text,
	// falling back to the newest failure's status when nothing was recorded.
	newestFailure := ""
	for _, run := range runs {
		switch run.Status {
		case "succeeded", "completed":
			state.Success = true
		case "failed", "cancelled", "turn_limit":
			if newestFailure == "" {
				newestFailure = run.Status
			}
			if state.LastError == "" && strings.TrimSpace(run.Error) != "" {
				state.LastError = strings.TrimSpace(run.Error)
			}
		default:
			if !briefTerminalStatuses[run.Status] {
				state.AllTerminal = false
			}
		}
	}
	if state.LastError == "" && newestFailure != "" {
		state.LastError = "ран завершился со статусом " + newestFailure
	}
	return state
}

// delegationSweptSignature returns the run-set signature of the newest sweep
// event on the task ("" when nothing was swept yet).
func delegationSweptSignature(events []workspace.WorkTaskEvent) string {
	for _, e := range events {
		if e.Kind != "agent.result_available" && e.Kind != "task.blocked" {
			continue
		}
		var payload struct {
			Runs string `json:"runs"`
		}
		_ = json.Unmarshal(e.Payload, &payload)
		if payload.Runs != "" {
			return payload.Runs
		}
	}
	return ""
}

// recordWorkSystemEvent records a sweep-generated history entry under the
// system actor.
func recordWorkSystemEvent(ctx context.Context, ws workOSStore, log *slog.Logger, taskID, kind string, payload map[string]any) {
	raw, _ := json.Marshal(payload)
	if err := ws.RecordWorkTaskEvent(ctx, &workspace.WorkTaskEvent{
		TaskID: taskID, Actor: "system", Kind: kind, Payload: raw,
	}); err != nil && log != nil {
		log.Warn("work delegation event", "task", taskID, "kind", kind, "error", err)
	}
}

// sweepTaskDelegation reconciles ONE agent delegation with its runs (§7.4).
// Idempotent: the swept run set is stamped into the event payload, so the
// same set never produces a second event. Finished tasks are never touched.
func sweepTaskDelegation(ctx context.Context, log *slog.Logger, ws workOSStore, task *workspace.WorkTask) {
	if task.Delegation == nil || task.Delegation.Kind != "agent" ||
		strings.TrimSpace(task.Delegation.WorkspaceTaskID) == "" {
		return
	}
	switch task.Status {
	case workspace.WorkStatusDone, workspace.WorkStatusCancelled, workspace.WorkStatusArchived:
		return
	}
	runs, err := ws.ListRuns(ctx, task.Delegation.WorkspaceTaskID)
	if err != nil {
		if log != nil {
			log.Warn("work delegation sweep: list runs", "task", task.ID, "error", err)
		}
		return
	}
	state := delegationRunStateOf(runs)
	if state.Signature == "" {
		return // no runs yet — nothing to reconcile
	}
	events, err := ws.ListWorkTaskEvents(ctx, task.ID, 100)
	if err != nil {
		if log != nil {
			log.Warn("work delegation sweep: list events", "task", task.ID, "error", err)
		}
		return
	}
	if delegationSweptSignature(events) == state.Signature {
		return // same run set already swept
	}
	switch {
	case state.Success && (task.Status == workspace.WorkStatusInProgress ||
		task.Status == workspace.WorkStatusScheduled ||
		task.Status == workspace.WorkStatusWaiting ||
		task.Status == workspace.WorkStatusReady):
		task.Status = workspace.WorkStatusReview
		task.Expectation = &workspace.WorkExpectation{ExpectedResult: "проверить результат агента"}
		if err := ws.UpdateWorkTask(ctx, task); err != nil {
			if log != nil {
				log.Warn("work delegation sweep: update task", "task", task.ID, "error", err)
			}
			return
		}
		recordWorkSystemEvent(ctx, ws, log, task.ID, "agent.result_available", map[string]any{
			"runs": state.Signature, "delegation_status": workDelegationResultReady,
		})
	case !state.Success && state.AllTerminal && task.Status != workspace.WorkStatusReview:
		task.Status = workspace.WorkStatusBlocked
		if task.Expectation == nil {
			task.Expectation = &workspace.WorkExpectation{}
		}
		task.Expectation.Blocker = workTruncate(state.LastError, 300)
		if err := ws.UpdateWorkTask(ctx, task); err != nil {
			if log != nil {
				log.Warn("work delegation sweep: update task", "task", task.ID, "error", err)
			}
			return
		}
		recordWorkSystemEvent(ctx, ws, log, task.ID, "task.blocked", map[string]any{
			"runs": state.Signature, "delegation_status": workDelegationFailed,
			"error": task.Expectation.Blocker,
		})
	}
}

// SweepDelegations reconciles every agent delegation against its runs: one
// task list per user, one run read per delegated task. Cheap when there is no
// delegated work — the common case.
func SweepDelegations(ctx context.Context, log *slog.Logger, ws workOSStore) {
	users, err := ws.ListUsers(ctx)
	if err != nil {
		if log != nil {
			log.Warn("work delegation sweep: list users", "error", err)
		}
		return
	}
	seen := map[string]bool{}
	for _, u := range users {
		tasks, err := ws.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: u.ID, Limit: 1000})
		if err != nil {
			if log != nil {
				log.Warn("work delegation sweep: list tasks", "user", u.ID, "error", err)
			}
			continue
		}
		for i := range tasks {
			if seen[tasks[i].ID] {
				continue
			}
			seen[tasks[i].ID] = true
			task := tasks[i]
			sweepTaskDelegation(ctx, log, ws, &task)
		}
	}
}

// StartWorkDelegationSweep runs the reconciliation on a ~3 minute ticker
// (audit §7.4); the workday handler also triggers a lazy pass.
func StartWorkDelegationSweep(ctx context.Context, log *slog.Logger, ws workOSStore) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
		ticker := time.NewTicker(3 * time.Minute)
		defer ticker.Stop()
		for {
			runPassGuarded(log, "work-delegation", ctx, func(pctx context.Context) {
				SweepDelegations(pctx, log, ws)
			})
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// sweepDelegationsLazy is the «ленивый проход на GET workday» (§7.4), throttled
// to one sweep per minute so a dashboard refresh loop stays cheap.
func (r *workOSRoutes) sweepDelegationsLazy(ctx context.Context) {
	r.mu.Lock()
	if !r.lastSweep.IsZero() && time.Since(r.lastSweep) < time.Minute {
		r.mu.Unlock()
		return
	}
	r.lastSweep = time.Now().UTC()
	r.mu.Unlock()
	SweepDelegations(ctx, r.log, r.store)
}
