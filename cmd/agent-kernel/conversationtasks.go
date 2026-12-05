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
	"net/http"
	"strings"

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

// RegisterConversationTaskRoutes exposes task control inside a conversation
// (§11.3/§11.4): GET the task detail, POST an amendment (a follow-up run on
// the SAME task), POST a cancellation (the task's active runs through the
// existing run service). Owner-or-admin only, like the rest of the surface.
// The launcher comes from the registry at REQUEST time — main registers the
// routes before the launcher is constructed.
func RegisterConversationTaskRoutes(mux *http.ServeMux, gate *controlplane.Gate, store conversationTaskStore) {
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
		detail := conversationTaskDetail{
			TaskID: task.ID, RunID: link.RunID, ProjectID: task.ProjectID,
			OriginMessage: link.OriginMessageID, Title: task.Title,
			Status: link.Status, CreatedAt: link.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
		}
		if link.CompletedAt != nil {
			detail.CompletedAt = link.CompletedAt.Format("2006-01-02T15:04:05Z07:00")
		}
		if run, rerr := store.GetRun(r.Context(), link.RunID); rerr == nil {
			detail.RunStatus = run.Status
			detail.Answer = run.Answer
		}
		writeJSON(w, 200, detail)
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
