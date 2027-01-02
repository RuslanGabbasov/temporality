package main

// Conversation task management (docs/conversational-runtime-refactoring.md
// §7, §11.4): addressing and control of the tasks running INSIDE one
// conversation. These endpoints never implement Task Runtime business logic
// themselves — they resolve the Task Reference and call the existing
// reservation/launch and run services. Multi-task conversations are the
// norm here: one conversation may host several independent tasks, each with
// its own runs, and every control targets exactly one of them.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// conversationTaskDetail is the §11.3 row of one task: identity, status and
// the run trail the user needs to follow the work.
type conversationTaskDetail struct {
	TaskID        string `json:"task_id"`
	RunID         string `json:"run_id"`
	ProjectID     string `json:"project_id"`
	OriginMessage string `json:"origin_message_id,omitempty"`
	Title         string `json:"title,omitempty"`
	Status        string `json:"status"`
	RunStatus     string `json:"run_status,omitempty"`
	Answer        string `json:"answer,omitempty"`
	CreatedAt     string `json:"created_at,omitempty"`
	CompletedAt   string `json:"completed_at,omitempty"`
}

// conversationTaskStore is the persistence surface of the task-control
// routes — narrow enough to fake the multi-task conversations in tests.
type conversationTaskStore interface {
	GetConversation(context.Context, string) (workspace.Conversation, error)
	ListConversationTasks(context.Context, string) ([]workspace.ConversationTask, error)
	GetConversationMessage(context.Context, string, string) (workspace.ConversationMessage, error)
	GetTask(context.Context, string) (workspace.Task, error)
	GetRun(context.Context, string) (workspace.Run, error)
}

// resolveConversationTask is the Task Reference resolution of §7.2/§7.3: the
// caller names the task EXPLICITLY (endpoint path, Reply or identifier) —
// there is no «the current task» default and no text-proximity guessing.
func resolveConversationTask(ctx context.Context, store conversationTaskStore, conversationID, taskID string) (workspace.ConversationTask, workspace.Task, error) {
	links, err := store.ListConversationTasks(ctx, conversationID)
	if err != nil {
		return workspace.ConversationTask{}, workspace.Task{}, err
	}
	var link workspace.ConversationTask
	found := false
	for _, candidate := range links {
		if candidate.TaskID == taskID {
			link, found = candidate, true
			break
		}
	}
	if !found {
		return workspace.ConversationTask{}, workspace.Task{}, workspace.ErrNotFound
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return workspace.ConversationTask{}, workspace.Task{}, err
	}
	return link, task, nil
}

// conversationDetailResolveBudget caps the live-state enrichment of one
// task-detail read: the reader stays available even when Temporal drags — an
// expired budget degrades to the stored row instead of failing the read.
const conversationDetailResolveBudget = 6 * time.Second

// isRunLimitStatus reports whether a run's terminal status represents hitting
// a runtime budget cap rather than clean completion (matches desktop's
// desktopRunOutcomeStatus and UI RUN_LIMIT_STATUSES).
func isRunLimitStatus(runStatus string) bool {
	switch runStatus {
	case "turn_limit", "time_limit", "token_limit", "budget_limit":
		return true
	default:
		return false
	}
}

// conversationTaskStatusForRun maps a run's terminal status onto the
// conversation link's terminal status: budget/limit stops count as failed so
// the UI never presents an unfinished run as cleanly completed.
func conversationTaskStatusForRun(runStatus string) string {
	switch {
	case runStatus == "failed" || isRunLimitStatus(runStatus):
		return "failed"
	case runStatus == "cancelled":
		return "cancelled"
	}
	return "completed"
}

// buildConversationTaskDetail assembles the §11.3 row of one task: identity
// from the link and the task, then the run merged with its live state. The
// stored row alone stays "started" forever for conversation runs — exactly
// why the details used to report a finished task with no answer and no way
// to ask about it (инцидент 2026-12-11, bgtask-92755…).
//
// When the enriched run is terminal while the link is not, the read heals the
// link: it lands the missing task_result delivery (idempotent — the same
// recordConversationRunResult the outbox uses) and reports the settled
// status; a non-terminal link over a MISSING run settles failed, the same
// verdict the outbox delivery makes for a launch that died before its row.
// resolveRun may be nil (narrow fakes, launcher not mounted yet) — the raw
// stored row is used then, like before.
func buildConversationTaskDetail(ctx context.Context, store conversationTaskStore, log *slog.Logger, conversation workspace.Conversation, link workspace.ConversationTask, task workspace.Task, resolveRun func(context.Context, string, string) (workspace.Run, error)) conversationTaskDetail {
	detail := conversationTaskDetail{
		TaskID: task.ID, RunID: link.RunID, ProjectID: task.ProjectID,
		OriginMessage: link.OriginMessageID, Title: task.Title,
		Status: link.Status, CreatedAt: link.CreatedAt.Format(time.RFC3339),
	}
	if link.CompletedAt != nil {
		detail.CompletedAt = link.CompletedAt.Format(time.RFC3339)
	}
	resultStore, canHeal := any(store).(conversationRunResultStore)
	if link.RunID == "" {
		return detail
	}
	run, haveRun, runErr := readConversationTaskRun(ctx, store, resolveRun, link)
	if haveRun {
		detail.RunStatus, detail.Answer = run.Status, run.Answer
		if canHeal && !liveRunStatus(run.Status) && !workspace.CanContinueMatrixTask(link.Status) {
			// The delivery promise may be missing entirely (runs launched
			// before the launcher enqueued run_answer events) or lost — the
			// read completes the delivery instead of reporting a finished
			// task as forever-active.
			recordConversationRunResult(ctx, resultStore, log, runAnswerPayload{
				RunID: link.RunID, Project: link.ProjectID, Channel: workspaceConversationChannel,
				Address: conversation.ID, ConversationID: conversation.ID,
			}, run)
			detail.Status = conversationTaskStatusForRun(run.Status)
		}
		return detail
	}
	// No run row at all: either the launch died between the reservation and
	// the run write, or the store itself failed — only the former settles.
	if canHeal && errors.Is(runErr, workspace.ErrNotFound) && !workspace.CanContinueMatrixTask(link.Status) {
		if err := resultStore.LinkConversationTask(ctx, conversation.ID, link.OriginMessageID, link.TaskID, link.RunID, link.ProjectID, "failed"); err != nil {
			if log != nil {
				log.Warn("conversation task detail settle", "run", link.RunID, "error", err)
			}
		} else {
			detail.Status = "failed"
		}
		return detail
	}
	if runErr != nil && !errors.Is(runErr, workspace.ErrNotFound) && log != nil {
		log.Warn("conversation task detail resolve", "run", link.RunID, "error", runErr)
	}
	return detail
}

// readConversationTaskRun merges the stored run row with its live state via
// resolveRun when one is available. Transient resolver trouble degrades to
// whatever the resolver returned alongside the error (resolveRunState hands
// back the stored row) or to the raw row — the read never fails because the
// enrichment could not happen.
func readConversationTaskRun(ctx context.Context, store conversationTaskStore, resolveRun func(context.Context, string, string) (workspace.Run, error), link workspace.ConversationTask) (workspace.Run, bool, error) {
	if resolveRun != nil {
		resolveCtx, cancel := context.WithTimeout(ctx, conversationDetailResolveBudget)
		run, err := resolveRun(resolveCtx, link.ProjectID, link.RunID)
		cancel()
		switch {
		case err == nil:
			return run, true, nil
		case errors.Is(err, workspace.ErrNotFound):
			return workspace.Run{}, false, err
		case run.ID != "":
			return run, true, err
		}
	}
	stored, err := store.GetRun(ctx, link.RunID)
	if err != nil {
		return workspace.Run{}, false, err
	}
	return stored, true, nil
}

// RegisterConversationTaskRoutes exposes task control inside a conversation
// (§11.3/§11.4): GET the task detail, POST an amendment (a follow-up run on
// the SAME task), POST a cancellation (the task's active runs through the
// existing run service). Owner-or-admin only, like the rest of the surface.
// The launcher comes from the registry at REQUEST time — main registers the
// routes before the launcher is constructed, and the detail read needs the
// launcher's run resolver to report the live state, not a stale row.
func RegisterConversationTaskRoutes(mux *http.ServeMux, gate *controlplane.Gate, store conversationTaskStore, log *slog.Logger) {
	canAccess := func(w http.ResponseWriter, r *http.Request, conversationID string) (workspace.Conversation, bool) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return workspace.Conversation{}, false
		}
		conversation, err := store.GetConversation(r.Context(), conversationID)
		if err != nil {
			writeSandboxLikeError(w, err)
			return workspace.Conversation{}, false
		}
		if !canAccessConversation(r, conversation) {
			writeError(w, http.StatusForbidden, errors.New("conversation belongs to another user"))
			return workspace.Conversation{}, false
		}
		return conversation, true
	}

	mux.HandleFunc("GET /v1/conversations/{id}/tasks/{taskID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		conversation, err := store.GetConversation(r.Context(), r.PathValue("id"))
		if err != nil {
			writeSandboxLikeError(w, err)
			return
		}
		if !canAccessConversation(r, conversation) {
			writeError(w, http.StatusForbidden, errors.New("conversation belongs to another user"))
			return
		}
		link, task, err := resolveConversationTask(r.Context(), store, conversation.ID, r.PathValue("taskID"))
		if err != nil {
			writeSandboxLikeError(w, err)
			return
		}
		var resolveRun func(context.Context, string, string) (workspace.Run, error)
		if launcher := conversationLaunchRegistry.Load(); launcher != nil {
			resolveRun = launcher.resolveRun
		}
		writeJSON(w, 200, buildConversationTaskDetail(r.Context(), store, log, conversation, link, task, resolveRun))
	})

	// Amendment (§7.4): a change to an already executing task is a follow-up
	// run on the SAME task — the launcher's continuation path, never a new
	// task and never a hijack of an unrelated one.
	mux.HandleFunc("POST /v1/conversations/{id}/tasks/{taskID}/amend", func(w http.ResponseWriter, r *http.Request) {
		conversation, ok := canAccess(w, r, r.PathValue("id"))
		if !ok {
			return
		}
		var body struct {
			Instruction string `json:"instruction"`
			MessageID   string `json:"message_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if strings.TrimSpace(body.Instruction) == "" {
			writeError(w, http.StatusBadRequest, errors.New("instruction is required"))
			return
		}
		launcher := conversationLaunchRegistry.Load()
		if launcher == nil {
			writeError(w, http.StatusServiceUnavailable, errors.New("task launcher is not configured"))
			return
		}
		origin := workspace.ConversationMessage{ID: body.MessageID, ConversationID: conversation.ID, SenderType: "human", SenderID: conversation.OwnerID}
		if body.MessageID != "" {
			if message, err := store.GetConversationMessage(r.Context(), conversation.ID, body.MessageID); err == nil {
				origin = message
			}
		}
		result, err := launcher.AmendBackgroundTask(r.Context(), conversation, origin, r.PathValue("taskID"), strings.TrimSpace(body.Instruction))
		if err != nil {
			writeConversationTaskError(w, err)
			return
		}
		writeJSON(w, 202, result)
	})

	// Cancellation (§11.4): the task's active runs go through the existing
	// run-cancellation service (Temporal cancel + terminal stamp); the link
	// closes with the task.
	mux.HandleFunc("POST /v1/conversations/{id}/tasks/{taskID}/cancel", func(w http.ResponseWriter, r *http.Request) {
		conversation, ok := canAccess(w, r, r.PathValue("id"))
		if !ok {
			return
		}
		link, task, err := resolveConversationTask(r.Context(), store, conversation.ID, r.PathValue("taskID"))
		if err != nil {
			writeSandboxLikeError(w, err)
			return
		}
		launcher := conversationLaunchRegistry.Load()
		if launcher == nil {
			writeError(w, http.StatusServiceUnavailable, errors.New("task launcher is not configured"))
			return
		}
		cancelled, err := launcher.CancelBackgroundTask(r.Context(), conversation, link, task)
		if err != nil {
			writeConversationTaskError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"task_id": task.ID, "status": "cancelled", "cancelled_runs": cancelled})
	})
}

// writeConversationTaskError maps domain refusals to honest HTTP answers.
func writeConversationTaskError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, workspace.ErrNotFound):
		writeError(w, http.StatusNotFound, err)
	case errors.Is(err, workspace.ErrConflict):
		writeError(w, http.StatusConflict, err)
	default:
		writeError(w, http.StatusBadRequest, err)
	}
}
