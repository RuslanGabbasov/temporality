package agent

// Тесты моста RemoteExecutor (docs/unified-execution-enviroment.md §5.2/§5.3):
// проверка формы вызова и явная привязка target_id/workspace_id до
// диспетчеризации — скрытого выбора среды нет (§20.9); тир рана получает
// execution.* через RunTool (по образцу local_*): ошибки приходят текстом,
// а отказ контура полномочий — окончательный исход (NonRetryable, §8.2).

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"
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

// ---------------------------------------------------------------------------
// Тир рана (§5.5): RunTool диспетчеризует execution.* через RemoteExecutor
// ---------------------------------------------------------------------------

func TestRunToolDispatchesExecutionTool(t *testing.T) {
	fake := &fakeRemoteExecutor{out: "exit_code=0\ntests passed"}
	a := &Activities{RemoteExec: fake}
	result, err := a.RunTool(context.Background(), ToolRequest{
		Name: ExecutionToolExec, OperationID: "op-7", ActorID: "alice",
		RunID: "run-1", AgentID: "lead", Project: "p1",
		Arguments: map[string]any{
			"target_handle": "mandate-1", "target_id": "srv-1",
			"workspace_id": "ws-1", "command": "dotnet test",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "exit_code=0\ntests passed", result.Content)

	// Вызов несёт явную привязку к среде и корреляцию (§5.3).
	require.Len(t, fake.calls, 1)
	got := fake.calls[0]
	require.Equal(t, ExecutionToolExec, got.ToolName)
	require.Equal(t, "alice", got.UserID)
	require.Equal(t, "run-1", got.RunID)
	require.Equal(t, "lead", got.AgentID)
	require.Equal(t, "p1", got.Project)
	require.Equal(t, "op-7", got.OperationID)
	require.Equal(t, "srv-1", got.TargetID, "target_id пополняет вызов из аргументов формы")
	require.Equal(t, "ws-1", got.WorkspaceID)
}

func TestRunToolExecutionErrorIsTextNotRunFailure(t *testing.T) {
	fake := &fakeRemoteExecutor{err: errors.New("execution workspace belongs to another user")}
	a := &Activities{RemoteExec: fake}
	result, err := a.RunTool(context.Background(), ToolRequest{
		Name: ExecutionToolFilesRead,
		Arguments: map[string]any{
			"target_id": "srv-1", "workspace_id": "ws-1", "path": "/srv/app/main.go",
		},
	})
	require.NoError(t, err, "ошибка инструмента не должна убивать ход")
	require.Contains(t, result.Content, "error: execution workspace belongs to another user")
}

func TestRunToolExecutionDenialIsNonRetryable(t *testing.T) {
	fake := &fakeRemoteExecutor{err: errors.New("access denied by mandate: operation is not allowed by the mandate: ports.forward")}
	a := &Activities{RemoteExec: fake}
	_, err := a.RunTool(context.Background(), ToolRequest{
		Name: ExecutionToolPortsForward,
		Arguments: map[string]any{
			"target_handle": "mandate-1", "target_id": "srv-1", "workspace_id": "ws-1",
			"remote_host": "db.internal", "remote_port": float64(5432), "purpose": "db",
		},
	})
	require.Error(t, err, "отказ мандата — окончательный исход (§8.2)")
	var appErr *temporal.ApplicationError
	require.True(t, errors.As(err, &appErr), "отказ должен быть ApplicationError, получено: %v", err)
	require.Equal(t, "MandateDenied", appErr.Type())
}

func TestRunToolExecutionWithoutBridge(t *testing.T) {
	a := &Activities{}
	result, err := a.RunTool(context.Background(), ToolRequest{
		Name: ExecutionToolExec, Arguments: map[string]any{"command": "ls"},
	})
	require.NoError(t, err)
	require.Contains(t, result.Content, "error: execution tools are not configured")
}

func TestExecutionToolsInRunTier(t *testing.T) {
	a := &Activities{}
	for _, def := range a.sandboxToolDefs(nil) {
		require.NotContains(t, def.Name, "execution.", "без моста execution.* не предлагаются")
	}
	a.RemoteExec = &fakeRemoteExecutor{}
	names := map[string]bool{}
	for _, def := range a.sandboxToolDefs(nil) {
		names[def.Name] = true
	}
	// §5.2: модель-видимый набор — вся единая поверхность, включая туннели.
	for _, def := range ExecutionToolDefs() {
		require.True(t, names[def.Name], "нет инструмента %s", def.Name)
	}
	require.True(t, names[ExecutionToolExec])
	require.True(t, names[ExecutionToolPortsForward])
	require.True(t, names[ExecutionToolMandateRequest])
}

func TestIsExecutionDenial(t *testing.T) {
	require.False(t, IsExecutionDenial(nil))
	require.False(t, IsExecutionDenial(errors.New("timeout waiting for the tool request")))
	require.True(t, IsExecutionDenial(errors.New("access denied by mandate: operation is not allowed")))
	require.True(t, IsExecutionDenial(errors.New("execadapter: policy denied ports.forward: network access is denied (none)")))
	require.True(t, IsExecutionDenial(errors.New("target_handle belongs to another run")))
}
