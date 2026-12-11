package main

// Conversation task control (docs/conversational-runtime-refactoring.md §7,
// §11.4): one conversation hosts MANY independent tasks and every control
// addresses exactly one of them — an explicit Task Reference (endpoint path,
// Reply or identifier), never «the current task» and never text-proximity
// guessing (Phase 4 acceptance: two tasks work side by side).

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

func seedMultiTaskConversation(t *testing.T, store *memoryConversationStore) {
	t.Helper()
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", OwnerID: "alice", AgentID: "lead"}))
	store.workTasks["task-a"] = workspace.Task{ID: "task-a", ProjectID: "p", Title: "Исследование A"}
	store.workTasks["task-b"] = workspace.Task{ID: "task-b", ProjectID: "p", Title: "Исследование B"}
	store.runs["run-a"] = workspace.Run{ID: "run-a", RunID: "run-a", TaskID: "task-a", ProjectID: "p", Status: "started"}
	store.runs["run-b"] = workspace.Run{ID: "run-b", RunID: "run-b", TaskID: "task-b", ProjectID: "p", Status: "started"}
	require.NoError(t, store.LinkConversationTask(context.Background(), "conv-1", "msg-1", "task-a", "run-a", "p", "active"))
	require.NoError(t, store.LinkConversationTask(context.Background(), "conv-1", "msg-2", "task-b", "run-b", "p", "active"))
}

func TestResolveConversationTaskAddressesExplicitly(t *testing.T) {
	store := newMemoryConversationStore()
	seedMultiTaskConversation(t, store)

	// Two live tasks in ONE conversation — each reference resolves to
	// exactly its own task and its own run.
	linkA, taskA, err := resolveConversationTask(context.Background(), store, "conv-1", "task-a")
	require.NoError(t, err)
	require.Equal(t, "task-a", taskA.ID)
	require.Equal(t, "run-a", linkA.RunID)
	linkB, taskB, err := resolveConversationTask(context.Background(), store, "conv-1", "task-b")
	require.NoError(t, err)
	require.Equal(t, "task-b", taskB.ID)
	require.Equal(t, "run-b", linkB.RunID)

	// A task of ANOTHER conversation is a miss — never a leak.
	_, _, err = resolveConversationTask(context.Background(), store, "conv-2", "task-a")
	require.ErrorIs(t, err, workspace.ErrNotFound)
	// An unknown reference is a miss — no guessing from the text.
	_, _, err = resolveConversationTask(context.Background(), store, "conv-1", "task-unknown")
	require.ErrorIs(t, err, workspace.ErrNotFound)
}

func TestConversationTaskDetailEndpoint(t *testing.T) {
	store := newMemoryConversationStore()
	seedMultiTaskConversation(t, store)
	gate, err := controlplane.NewGate("writer:alice:writer:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterConversationTaskRoutes(mux, gate, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	server := httptest.NewServer(gate.Authenticate(mux))
	defer server.Close()

	// Each task reports itself: identity, run and status — the §11.3 row.
	for _, tc := range []struct{ taskID, runID, title string }{
		{"task-a", "run-a", "Исследование A"},
		{"task-b", "run-b", "Исследование B"},
	} {
		req, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/conversations/conv-1/tasks/"+tc.taskID, nil)
		req.Header.Set("Authorization", "Bearer writer")
		resp, err := server.Client().Do(req)
		require.NoError(t, err)
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.Equal(t, 200, resp.StatusCode, string(raw))
		var detail conversationTaskDetail
		require.NoError(t, json.Unmarshal(raw, &detail))
		require.Equal(t, tc.taskID, detail.TaskID)
		require.Equal(t, tc.runID, detail.RunID)
		require.Equal(t, tc.title, detail.Title)
		require.Equal(t, "active", detail.Status)
		require.Equal(t, "started", detail.RunStatus)
	}

	// An unknown task reference is a 404, and a foreign user sees nothing.
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/conversations/conv-1/tasks/task-unknown", nil)
	req.Header.Set("Authorization", "Bearer writer")
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, 404, resp.StatusCode)

	otherGate, err := controlplane.NewGate("other:mallory:writer:*")
	require.NoError(t, err)
	otherMux := http.NewServeMux()
	RegisterConversationTaskRoutes(otherMux, otherGate, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	otherServer := httptest.NewServer(otherGate.Authenticate(otherMux))
	defer otherServer.Close()
	req, _ = http.NewRequest(http.MethodGet, otherServer.URL+"/v1/conversations/conv-1/tasks/task-a", nil)
	req.Header.Set("Authorization", "Bearer other")
	resp, err = otherServer.Client().Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, 403, resp.StatusCode)
}

// Task-detail readers (§11.3 route и get_task_details) обязаны показывать
// живое состояние рана: stored-строка разговора навсегда «started», поэтому
// до enrich-чтения завершённая задача выглядела активной без ответа — модель
// не могла ответить на вопросы по итогу (инцидент 2026-12-11). Чтение ещё и
// долечивает линк, зависший non-terminal над завершённым раном: доставляет
// недостающий task_result и оседает статус.
func TestConversationTaskDetailEnrichesAndHealsFinishedRun(t *testing.T) {
	store := newMemoryConversationStore()
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", OwnerID: "alice", AgentID: "lead"}))
	store.workTasks["task-a"] = workspace.Task{ID: "task-a", ProjectID: "p", Title: "Исследование A"}
	store.runs["run-a"] = workspace.Run{ID: "run-a", RunID: "run-a", TaskID: "task-a", ProjectID: "p", Status: "started"}
	require.NoError(t, store.LinkConversationTask(context.Background(), "conv-1", "msg-1", "task-a", "run-a", "p", "active"))

	resolved := workspace.Run{ID: "run-a", RunID: "run-a", TaskID: "task-a", ProjectID: "p", Status: "completed", Answer: "готово: тесты написаны"}
	resolveRun := func(_ context.Context, project, runID string) (workspace.Run, error) {
		require.Equal(t, "p", project)
		return resolved, nil
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "alice"}

	// Хелпер: итог обогащает строку и оседает линк, task_result доставлен.
	link, task, err := resolveConversationTask(context.Background(), store, "conv-1", "task-a")
	require.NoError(t, err)
	detail := buildConversationTaskDetail(context.Background(), store, log, conversation, link, task, resolveRun)
	require.Equal(t, "completed", detail.RunStatus)
	require.Equal(t, "готово: тесты написаны", detail.Answer)
	require.Equal(t, "completed", detail.Status)
	links, err := store.ListConversationTasks(context.Background(), "conv-1")
	require.NoError(t, err)
	require.Equal(t, "completed", links[0].Status, "the stuck link settles on the read")
	messages, err := store.ListConversationMessages(context.Background(), "conv-1", 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, "task_result", messages[0].Source)
	require.Equal(t, "run-a", messages[0].SourceMessageID)

	// Повторное чтение идемпотентно: вторых сообщений нет.
	detail = buildConversationTaskDetail(context.Background(), store, log, conversation, link, task, resolveRun)
	require.Equal(t, "completed", detail.Status)
	messages, err = store.ListConversationMessages(context.Background(), "conv-1", 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)

	// Живой ран не лечится: линк остаётся как есть.
	store.runs["run-b"] = workspace.Run{ID: "run-b", RunID: "run-b", TaskID: "task-b", ProjectID: "p", Status: "started"}
	store.workTasks["task-b"] = workspace.Task{ID: "task-b", ProjectID: "p", Title: "Исследование B"}
	require.NoError(t, store.LinkConversationTask(context.Background(), "conv-1", "msg-2", "task-b", "run-b", "p", "active"))
	linkB, taskB, err := resolveConversationTask(context.Background(), store, "conv-1", "task-b")
	require.NoError(t, err)
	detail = buildConversationTaskDetail(context.Background(), store, log, conversation, linkB, taskB, func(_ context.Context, _, _ string) (workspace.Run, error) {
		return workspace.Run{ID: "run-b", Status: "running"}, nil
	})
	require.Equal(t, "running", detail.RunStatus)
	require.Equal(t, "active", detail.Status, "a live run never heals")

	// Ран умер до записи строки (ErrNotFound) при живом лнике — честный failed.
	store.workTasks["task-c"] = workspace.Task{ID: "task-c", ProjectID: "p", Title: "Исследование C"}
	require.NoError(t, store.LinkConversationTask(context.Background(), "conv-1", "msg-3", "task-c", "run-c", "p", "active"))
	linkC, taskC, err := resolveConversationTask(context.Background(), store, "conv-1", "task-c")
	require.NoError(t, err)
	detail = buildConversationTaskDetail(context.Background(), store, log, conversation, linkC, taskC, func(_ context.Context, _, _ string) (workspace.Run, error) {
		return workspace.Run{}, workspace.ErrNotFound
	})
	require.Equal(t, "failed", detail.Status)

	// Тул: get_task_details отдаёт обогащённый итог.
	read := buildAssistantGetTaskDetailsTool(store, workspace.Conversation{ID: "conv-1", OwnerID: "alice", AgentID: "lead"}, resolveRun)
	result, err := read.run(context.Background(), map[string]any{"task_id": "task-a"})
	require.NoError(t, err)
	require.Contains(t, result, `"run_status":"completed"`)
	require.Contains(t, result, `"answer":"готово: тесты написаны"`)
	require.Contains(t, result, `"status":"completed"`)

	// HTTP-роут: резолвер берётся из реестра launcher'ов в момент запроса.
	conversationLaunchRegistry.Store(&conversationTaskLauncher{log: log, resolveRun: resolveRun})
	defer conversationLaunchRegistry.Store(nil)
	gate, err := controlplane.NewGate("writer:alice:writer:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterConversationTaskRoutes(mux, gate, store, log)
	server := httptest.NewServer(gate.Authenticate(mux))
	defer server.Close()
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/conversations/conv-1/tasks/task-a", nil)
	req.Header.Set("Authorization", "Bearer writer")
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Equal(t, 200, resp.StatusCode, string(raw))
	var healed conversationTaskDetail
	require.NoError(t, json.Unmarshal(raw, &healed))
	require.Equal(t, "completed", healed.Status)
	require.Equal(t, "готово: тесты написаны", healed.Answer)
}
