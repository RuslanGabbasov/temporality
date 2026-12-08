package main

// Тесты моста локального исполнения (§5 плана UX): канонический Tool Request
// узла, ожидание терминала и нормализация результата в ответ инструмента.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

// fakeLocalExecStore — минимальный desktopRuntimeStore для моста.
type fakeLocalExecStore struct {
	nodes    []workspace.DesktopExecutionNode
	request  workspace.DesktopToolRequest
	status   string
	result   *workspace.DesktopToolResult
	inserted bool
	updated  []string
}

func (f *fakeLocalExecStore) UpsertExecutionNode(context.Context, workspace.DesktopExecutionNode) (bool, error) {
	return false, nil
}

func (f *fakeLocalExecStore) GetExecutionNode(context.Context, string) (workspace.DesktopExecutionNode, error) {
	return workspace.DesktopExecutionNode{}, workspace.ErrNotFound
}

func (f *fakeLocalExecStore) ListExecutionNodes(_ context.Context, owner string) ([]workspace.DesktopExecutionNode, error) {
	out := []workspace.DesktopExecutionNode{}
	for _, node := range f.nodes {
		if node.Owner == owner {
			out = append(out, node)
		}
	}
	return out, nil
}

func (f *fakeLocalExecStore) RevokeExecutionNode(context.Context, string) error { return nil }

func (f *fakeLocalExecStore) TouchNodeHeartbeat(context.Context, string, time.Time) error {
	return nil
}

func (f *fakeLocalExecStore) InsertToolRequest(_ context.Context, req workspace.DesktopToolRequest) (bool, error) {
	f.request = req
	f.inserted = true
	return true, nil
}

func (f *fakeLocalExecStore) GetToolRequest(context.Context, string) (workspace.DesktopToolRequest, error) {
	row := f.request
	row.Status = f.status
	row.Result = f.result
	return row, nil
}

func (f *fakeLocalExecStore) ListToolRequests(context.Context, workspace.DesktopToolRequestFilter) ([]workspace.DesktopToolRequest, error) {
	return nil, nil
}

func (f *fakeLocalExecStore) UpdateToolRequestStatus(_ context.Context, _, status string, _ *time.Time, result *workspace.DesktopToolResult) (bool, error) {
	f.updated = append(f.updated, status)
	f.status = status
	if result != nil {
		f.result = result
	}
	return true, nil
}

func localExecFixture() *fakeLocalExecStore {
	return &fakeLocalExecStore{
		nodes: []workspace.DesktopExecutionNode{
			{ID: "node-1", Owner: "alice"},
		},
		status: desktopExecStatusCompleted,
		result: &workspace.DesktopToolResult{Status: desktopExecStatusCompleted, ExitCode: localIntPtr(0), Output: "hello"},
	}
}

func localIntPtr(v int) *int { return &v }

func TestLocalExecToolRequestRoundTrip(t *testing.T) {
	store := localExecFixture()
	x := newDesktopLocalExec(store)
	x.poll = 5 * time.Millisecond

	out, err := x.runLocal(context.Background(), "alice", "proj-1", "shell", map[string]any{"command": "echo hello"}, "op-1")
	require.NoError(t, err)
	require.Equal(t, "exit_code=0\nhello", out)
	require.True(t, store.inserted)
	// Каноника: запрос несёт тот же payload_hash, что вычисляет сервер (§5.3).
	expected, err := desktopExecComputeHash("shell", localExecToolVersion, map[string]any{"command": "echo hello"}, nil)
	require.NoError(t, err)
	require.Equal(t, expected, store.request.PayloadHash)
	require.Equal(t, "shell", store.request.ToolID)
	require.Equal(t, "node-1", store.request.NodeID)
	// operationID делает id запроса детерминированным: повтор активности
	// склеивается идемпотентной вставкой и не исполняет инструмент дважды (§5.3).
	require.Equal(t, "req-op-1", store.request.RequestID)
	require.Equal(t, "op-1", store.request.OperationID)
}

func TestLocalExecCancellationStopsTheRequest(t *testing.T) {
	store := localExecFixture()
	store.status = desktopExecStatusRunning
	x := newDesktopLocalExec(store)
	x.poll = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(15 * time.Millisecond)
		cancel()
	}()
	_, err := x.runLocal(ctx, "alice", "", "shell", map[string]any{"command": "sleep 30"}, "")
	require.Error(t, err)
	require.Contains(t, store.updated, desktopExecStatusCancelled)
}

func TestLocalExecDeniedResultIsAnError(t *testing.T) {
	store := localExecFixture()
	store.status = desktopExecStatusDenied
	store.result = &workspace.DesktopToolResult{Status: desktopExecStatusDenied, Output: "policy"}
	x := newDesktopLocalExec(store)
	x.poll = 5 * time.Millisecond

	_, err := x.runLocal(context.Background(), "alice", "", "shell", map[string]any{"command": "rm -rf /"}, "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "denied")
}

func TestLocalExecRequiresANode(t *testing.T) {
	x := newDesktopLocalExec(&fakeLocalExecStore{})
	_, err := x.runLocal(context.Background(), "alice", "", "shell", map[string]any{"command": "ls"}, "")
	require.Error(t, err)

	// Без узла инструменты не предлагаются модели вовсе.
	require.Nil(t, buildLocalExecTools(&fakeLocalExecStore{}, "alice", ""))
}

func TestLocalExecApprovalFlipsTheRequest(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopTestServer(t, store, "")
	d := server.api
	rt := d.desktopRuntime()
	row := workspace.DesktopToolRequest{RequestID: "req-x", UserID: "alice", Status: desktopExecStatusAuthorized}
	inserted, err := rt.InsertToolRequest(context.Background(), row)
	require.NoError(t, err)
	require.True(t, inserted)

	// Строка без awaiting_human — не запрос разрешения локального исполнения.
	require.False(t, d.closeLocalExecApproval(context.Background(), workspace.HumanRequest{RunID: "req-x"}, "approve"))

	// approve возвращает запрос в очередь узла (повторный запуск с решением).
	_, err = rt.UpdateToolRequestStatus(context.Background(), "req-x", desktopExecStatusAwaiting, nil, nil)
	require.NoError(t, err)
	require.True(t, d.closeLocalExecApproval(context.Background(), workspace.HumanRequest{RunID: "req-x"}, "approve"))
	got, err := rt.GetToolRequest(context.Background(), "req-x")
	require.NoError(t, err)
	require.Equal(t, desktopExecStatusAuthorized, got.Status)

	// Отказ закрывает запрос терминально — узел его не выполнит.
	_, err = rt.UpdateToolRequestStatus(context.Background(), "req-x", desktopExecStatusAwaiting, nil, nil)
	require.NoError(t, err)
	require.True(t, d.closeLocalExecApproval(context.Background(), workspace.HumanRequest{RunID: "req-x"}, "reject"))
	got, err = rt.GetToolRequest(context.Background(), "req-x")
	require.NoError(t, err)
	require.Equal(t, desktopExecStatusDenied, got.Status)

	// Неизвестный RunID — обычный HITL, не локальное исполнение.
	require.False(t, d.closeLocalExecApproval(context.Background(), workspace.HumanRequest{RunID: "nope"}, "approve"))
}

func TestLocalExecToolsMapToRuntimeContracts(t *testing.T) {
	tools := buildLocalExecTools(localExecFixture(), "alice", "proj-1")
	require.Len(t, tools, 5)
	names := map[string]string{}
	for _, tool := range tools {
		names[tool.def.Name] = tool.def.Parameters["required"].([]string)[0]
	}
	// Агентские имена и канонические tool_id — существующие контракты
	// Local Runtime (параллельный протокол не создаётся, §5.2).
	require.Equal(t, map[string]string{
		"local_shell":   "command",
		"local_docker":  "command",
		"local_compose": "action",
		"local_http":    "url",
		"local_files":   "action",
	}, names)
}
