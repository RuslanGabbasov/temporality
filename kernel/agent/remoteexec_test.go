package agent

// Тесты моста RemoteExecutor (docs/unified-execution-enviroment.md §5.3):
// проверка формы вызова и явная привязка target_id/workspace_id до
// диспетчеризации — скрытого выбора среды нет (§20.9).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// fakeRemoteExecutor — записывает вызовы моста.
type fakeRemoteExecutor struct {
	calls []RemoteToolCall
	out   string
	err   error
}

func (f *fakeRemoteExecutor) RunRemoteTool(_ context.Context, call RemoteToolCall) (string, error) {
	f.calls = append(f.calls, call)
	return f.out, f.err
}

func TestRunExecutionToolFillsTargetBindings(t *testing.T) {
	exec := &fakeRemoteExecutor{out: "ok"}
	out, err := RunExecutionTool(context.Background(), exec, RemoteToolCall{
		ToolName:  ExecutionToolExec,
		Arguments: map[string]any{"command": "ls", "target_id": "srv-1", "workspace_id": "ws-1"},
		UserID:    "alice",
		RunID:     "run-1",
		AgentID:   "agent-1",
	})
	require.NoError(t, err)
	require.Equal(t, "ok", out)
	require.Len(t, exec.calls, 1)
	got := exec.calls[0]
	require.Equal(t, "srv-1", got.TargetID, "явная среда доезжает до диспетчера")
	require.Equal(t, "ws-1", got.WorkspaceID)
	require.Equal(t, "alice", got.UserID)
	require.Equal(t, "run-1", got.RunID)
	require.Equal(t, "agent-1", got.AgentID)

	// Явно переданные поля вызова имеют приоритет над аргументами.
	exec2 := &fakeRemoteExecutor{}
	_, err = RunExecutionTool(context.Background(), exec2, RemoteToolCall{
		ToolName:  ExecutionToolExec,
		Arguments: map[string]any{"command": "ls", "target_id": "srv-9"},
		TargetID:  "srv-1",
	})
	require.NoError(t, err)
	require.Equal(t, "srv-1", exec2.calls[0].TargetID)
}

func TestRunExecutionToolRejectsBadCalls(t *testing.T) {
	exec := &fakeRemoteExecutor{}
	// Неизвестный инструмент и неверная форма не доходят до диспетчера.
	_, err := RunExecutionTool(context.Background(), exec, RemoteToolCall{ToolName: "echo", Arguments: map[string]any{}})
	require.Error(t, err)
	_, err = RunExecutionTool(context.Background(), exec, RemoteToolCall{ToolName: ExecutionToolExec, Arguments: map[string]any{}})
	require.Error(t, err)
	require.Empty(t, exec.calls)

	_, err = RunExecutionTool(context.Background(), nil, RemoteToolCall{ToolName: ExecutionToolExec, Arguments: map[string]any{"command": "ls"}})
	require.Error(t, err)
}
