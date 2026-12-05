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
	RegisterConversationTaskRoutes(mux, gate, store)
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
	RegisterConversationTaskRoutes(otherMux, otherGate, store)
	otherServer := httptest.NewServer(otherGate.Authenticate(otherMux))
	defer otherServer.Close()
	req, _ = http.NewRequest(http.MethodGet, otherServer.URL+"/v1/conversations/conv-1/tasks/task-a", nil)
	req.Header.Set("Authorization", "Bearer other")
	resp, err = otherServer.Client().Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, 403, resp.StatusCode)
}
