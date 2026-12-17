package agent

// Тесты единой поверхности инструментов (docs/unified-execution-enviroment.md
// §5): форма вызова (§5.3), словарь операций (§5.2) и проверка target_handle
// (§5.4) — чужой пользователь/чужой Run/чужая среда и операции вне мандата
// получают отказ (fail-closed, §8.2).

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

func TestExecutionToolDefsCoverUnifiedSurface(t *testing.T) {
	want := []string{
		ExecutionToolTargetsList, ExecutionToolTargetsInspect, ExecutionToolTargetsCaps,
		ExecutionToolWorkspacesList, ExecutionToolWorkspacesInspect,
		ExecutionToolMandateRequest, ExecutionToolSessionsOpen, ExecutionToolSessionsClose,
		ExecutionToolExec, ExecutionToolFilesRead, ExecutionToolFilesWrite, ExecutionToolFilesList,
		ExecutionToolProcessesTerm, ExecutionToolArtifactsTransfer, ExecutionToolPortsForward,
	}
	defs := ExecutionToolDefs()
	seen := map[string]bool{}
	for _, def := range defs {
		require.NotEmpty(t, def.Name)
		require.NotEmpty(t, def.Description, def.Name)
		require.False(t, seen[def.Name], "дубликат инструмента %s", def.Name)
		seen[def.Name] = true
		props, ok := def.Parameters["properties"].(map[string]any)
		require.True(t, ok, "%s: properties", def.Name)
		if required, ok := def.Parameters["required"].([]string); ok {
			for _, name := range required {
				require.Contains(t, props, name, "%s: required %s", def.Name, name)
			}
		}
	}
	for _, name := range want {
		require.True(t, seen[name], "нет инструмента %s", name)
		require.True(t, IsExecutionTool(name))
	}
	require.Len(t, defs, len(want))
	// Копии не разделяют состояние: правка вызывающего не ломает набор.
	defs[0].Name = "mutated"
	require.Equal(t, ExecutionToolTargetsList, ExecutionToolDefs()[0].Name)
}

func TestExecutionToolOperationForUnifiedTools(t *testing.T) {
	cases := map[string]string{
		ExecutionToolExec:              ExecutionOpExec,
		ExecutionToolFilesRead:         ExecutionOpFilesRead,
		ExecutionToolFilesWrite:        ExecutionOpFilesWrite,
		ExecutionToolFilesList:         ExecutionOpFilesList,
		ExecutionToolProcessesTerm:     ExecutionOpProcessTerminate,
		ExecutionToolArtifactsTransfer: ExecutionOpArtifactTransfer,
		ExecutionToolPortsForward:      ExecutionOpPortsForward,
	}
	for name, want := range cases {
		op, ok := ExecutionToolOperation(name)
		require.True(t, ok, name)
		require.Equal(t, want, op)
	}
	// Управляющие вызовы не операции исполнения и не входят в
	// allowed_operations мандата (§6.2).
	for _, name := range []string{ExecutionToolTargetsList, ExecutionToolMandateRequest, ExecutionToolSessionsOpen, "echo"} {
		_, ok := ExecutionToolOperation(name)
		require.False(t, ok, name)
	}
	require.ElementsMatch(t,
		[]string{"shell.exec", "shell.exec.pty", "files.read", "files.write", "files.list", "process.terminate", "artifact.transfer", "ports.forward"},
		ExecutionToolOperationNames())
}

func TestParseExecutionToolCallPTY(t *testing.T) {
	// PTY-режим execution.exec (§4.3): явный флаг + размеры терминала.
	form, err := ParseExecutionToolCall(ExecutionToolExec, map[string]any{
		"command": "top", "pty": true, "terminal_cols": float64(132), "terminal_rows": float64(43),
	})
	require.NoError(t, err)
	require.True(t, form.PTY)
	require.Equal(t, 132, form.TermCols)
	require.Equal(t, 43, form.TermRows)

	// Без флага — обычное исполнение.
	form, err = ParseExecutionToolCall(ExecutionToolExec, map[string]any{"command": "ls"})
	require.NoError(t, err)
	require.False(t, form.PTY)

	// shell.exec.pty — операция запроса полномочий (отдельное разрешение).
	form, err = ParseExecutionToolCall(ExecutionToolMandateRequest, map[string]any{
		"target_id":  "srv-1",
		"operations": []any{"shell.exec", "shell.exec.pty"},
		"justification": map[string]any{
			"goal": "интерактивная сессия", "why_not_builtin": "нужен терминал сервера",
		},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"shell.exec", "shell.exec.pty"}, form.Operations)
}

func TestParseExecutionToolCallRejectsBadPTY(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
	}{
		// Размеры без pty — ошибка формы: намерение не теряется молча.
		{ExecutionToolExec, map[string]any{"command": "ls", "terminal_cols": float64(80)}},
		{ExecutionToolExec, map[string]any{"command": "ls", "terminal_rows": float64(24)}},
		{ExecutionToolExec, map[string]any{"command": "ls", "pty": true, "terminal_cols": float64(-1)}},
		{ExecutionToolExec, map[string]any{"command": "ls", "pty": true, "terminal_rows": float64(2000)}},
		{ExecutionToolExec, map[string]any{"command": "ls", "pty": "yes"}},
		{ExecutionToolExec, map[string]any{"command": "ls", "pty": true, "terminal_cols": "wide"}},
	}
	for _, tc := range cases {
		_, err := ParseExecutionToolCall(tc.name, tc.args)
		require.Error(t, err, tc.args)
	}
}

func TestParseExecutionToolCallForm(t *testing.T) {
	form, err := ParseExecutionToolCall(ExecutionToolExec, map[string]any{
		"target_handle":   "mandate-imp-run-1",
		"target_id":       "srv-1",
		"workspace_id":    "ws-1",
		"command":         "dotnet test",
		"cwd":             "/srv/app",
		"timeout_seconds": float64(600),
	})
	require.NoError(t, err)
	require.Equal(t, "mandate-imp-run-1", form.TargetHandle)
	require.Equal(t, "srv-1", form.TargetID)
	require.Equal(t, "ws-1", form.WorkspaceID)
	require.Equal(t, "dotnet test", form.Command)
	require.Equal(t, "/srv/app", form.Cwd)
	require.Equal(t, 600*time.Second, form.Timeout)

	form, err = ParseExecutionToolCall(ExecutionToolFilesWrite, map[string]any{
		"path": "/srv/app/main.go", "content": "package main",
	})
	require.NoError(t, err)
	require.Equal(t, "package main", form.Content)

	// Артефакт: base64-полезная нагрузка декодируется без ошибок формы.
	form, err = ParseExecutionToolCall(ExecutionToolArtifactsTransfer, map[string]any{
		"path": "/srv/app/out.bin", "content_base64": "aGVsbG8=",
	})
	require.NoError(t, err)
	require.Equal(t, "hello", form.Content)

	form, err = ParseExecutionToolCall(ExecutionToolProcessesTerm, map[string]any{"pid": float64(42)})
	require.NoError(t, err)
	require.Equal(t, 42, form.PID)

	form, err = ParseExecutionToolCall(ExecutionToolMandateRequest, map[string]any{
		"target_id":     "srv-1",
		"operations":    []any{"shell.exec", "files.read"},
		"allowed_paths": []any{"/srv/app"},
		"justification": map[string]any{
			"goal":            "тесты",
			"why_not_builtin": "нужен тулчейн сервера",
			"planned_actions": []any{"запуск тестов"},
			"resources":       []any{"/srv/app"},
			"alternatives":    []any{"нет"},
		},
		"expires_in_seconds": float64(3600),
	})
	require.NoError(t, err)
	require.Equal(t, "request", form.Action)
	require.Equal(t, []string{"shell.exec", "files.read"}, form.Operations)
	require.Equal(t, []string{"/srv/app"}, form.AllowedPaths)
	require.Equal(t, time.Hour, form.ExpiresIn)

	form, err = ParseExecutionToolCall(ExecutionToolMandateRequest, map[string]any{
		"action": "status", "target_handle": "mandate-req-1",
	})
	require.NoError(t, err)
	require.Equal(t, "status", form.Action)

	// §11.2: туннель — явный запрос с назначением; локальный порт опционален.
	form, err = ParseExecutionToolCall(ExecutionToolPortsForward, map[string]any{
		"target_handle": "mandate-req-1",
		"target_id":     "srv-1",
		"workspace_id":  "ws-1",
		"remote_host":   "db.internal",
		"remote_port":   float64(5432),
		"local_port":    float64(15432),
		"purpose":       "доступ к тестовой БД",
	})
	require.NoError(t, err)
	require.Equal(t, "db.internal", form.RemoteHost)
	require.Equal(t, 5432, form.RemotePort)
	require.Equal(t, 15432, form.LocalPort)
	require.Equal(t, "доступ к тестовой БД", form.Purpose)

	// local_port опционален: 0 — свободный порт выбирает шлюз.
	form, err = ParseExecutionToolCall(ExecutionToolPortsForward, map[string]any{
		"target_id": "srv-1", "remote_host": "db.internal", "remote_port": float64(5432), "purpose": "db",
	})
	require.NoError(t, err)
	require.Equal(t, 0, form.LocalPort)

	// network_access — явная возможность (§11.1): запрашивается вместе с мандатом;
	// restricted требует egress-allowlist (§11.3) — пустой список на исполнении
	// ничего не разрешает (deny-all), поэтому запрос без перечня отклоняется.
	form, err = ParseExecutionToolCall(ExecutionToolMandateRequest, map[string]any{
		"target_id":      "srv-1",
		"operations":     []any{"ports.forward"},
		"network_access": "restricted",
		"allowed_hosts":  []any{"db.internal", "*.example.com"},
		"allowed_ports":  []any{float64(5432), "8000"},
		"denied_hosts":   []any{"169.254.0.0/16"},
		"justification": map[string]any{
			"goal": "туннель к тестовой БД", "why_not_builtin": "сервис в целевой сети",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "restricted", form.NetworkAccess)
	require.Equal(t, []string{"ports.forward"}, form.Operations)
	require.Equal(t, []string{"db.internal", "*.example.com"}, form.AllowedHosts)
	require.Equal(t, []int{5432, 8000}, form.AllowedPorts, "порты принимаются и числами, и строками")
	require.Equal(t, []string{"169.254.0.0/16"}, form.DeniedHosts)

	// full — allowlist опционален; denied_hosts работает и там (§11.3).
	form, err = ParseExecutionToolCall(ExecutionToolMandateRequest, map[string]any{
		"target_id":      "srv-1",
		"operations":     []any{"ports.forward"},
		"network_access": "full",
		"denied_hosts":   []any{"169.254.0.0/16"},
		"justification": map[string]any{
			"goal": "туннель", "why_not_builtin": "сервис в целевой сети",
		},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"169.254.0.0/16"}, form.DeniedHosts)
}

func TestParseExecutionToolCallRejectsBadForms(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
	}{
		{ExecutionToolExec, map[string]any{}},
		{ExecutionToolExec, map[string]any{"command": "ls", "timeout_seconds": "soon"}},
		{ExecutionToolExec, map[string]any{"command": "ls", "timeout_seconds": float64(-1)}},
		{ExecutionToolExec, map[string]any{"command": "ls", "timeout_seconds": float64(7200)}},
		{ExecutionToolFilesRead, map[string]any{}},
		{ExecutionToolFilesWrite, map[string]any{"path": "/srv/app/f"}},
		{ExecutionToolFilesWrite, map[string]any{"path": "/srv/app/f", "content": "a", "content_base64": "YQ=="}},
		{ExecutionToolArtifactsTransfer, map[string]any{"path": "/srv/app/f", "content_base64": "не base64"}},
		{ExecutionToolProcessesTerm, map[string]any{"pid": float64(0)}},
		{ExecutionToolSessionsOpen, map[string]any{}},
		{ExecutionToolSessionsClose, map[string]any{}},
		{ExecutionToolTargetsInspect, map[string]any{}},
		{ExecutionToolWorkspacesInspect, map[string]any{}},
		{ExecutionToolMandateRequest, map[string]any{"target_id": "srv-1"}},
		{ExecutionToolMandateRequest, map[string]any{"target_id": "srv-1", "operations": []any{"shell.exec"}, "justification": map[string]any{"goal": "x"}}},
		{ExecutionToolMandateRequest, map[string]any{"target_id": "srv-1", "operations": []any{"net.forward"}, "justification": map[string]any{"goal": "x", "why_not_builtin": "y"}}},
		{ExecutionToolMandateRequest, map[string]any{"target_id": "srv-1", "operations": []any{"ports.forward"}, "network_access": "open", "justification": map[string]any{"goal": "x", "why_not_builtin": "y"}}},
		// §11.3: restricted без allowed_hosts — бессмысленный запрос (deny-all);
		// egress-списки без сетевой возможности — тоже ошибка формы.
		{ExecutionToolMandateRequest, map[string]any{"target_id": "srv-1", "operations": []any{"ports.forward"}, "network_access": "restricted", "justification": map[string]any{"goal": "x", "why_not_builtin": "y"}}},
		{ExecutionToolMandateRequest, map[string]any{"target_id": "srv-1", "operations": []any{"ports.forward"}, "allowed_hosts": []any{"db.internal"}, "justification": map[string]any{"goal": "x", "why_not_builtin": "y"}}},
		{ExecutionToolPortsForward, map[string]any{}},
		{ExecutionToolPortsForward, map[string]any{"target_id": "srv-1", "remote_port": float64(5432), "purpose": "db"}},
		{ExecutionToolPortsForward, map[string]any{"target_id": "srv-1", "remote_host": "db.internal", "purpose": "db"}},
		{ExecutionToolPortsForward, map[string]any{"target_id": "srv-1", "remote_host": "db.internal", "remote_port": float64(0), "purpose": "db"}},
		{ExecutionToolPortsForward, map[string]any{"target_id": "srv-1", "remote_host": "db.internal", "remote_port": float64(5432), "local_port": "soon", "purpose": "db"}},
		{ExecutionToolPortsForward, map[string]any{"target_id": "srv-1", "remote_host": "db.internal", "remote_port": float64(5432)}},
		{ExecutionToolMandateRequest, map[string]any{"action": "explode", "target_handle": "m"}},
		{ExecutionToolMandateRequest, map[string]any{"action": "status"}},
	}
	for _, tc := range cases {
		_, err := ParseExecutionToolCall(tc.name, tc.args)
		require.Error(t, err, "%s %#v", tc.name, tc.args)
	}
	_, err := ParseExecutionToolCall("echo", map[string]any{})
	require.Error(t, err)
}

// fakeMandateLookup — мандаты по id для проверки target_handle.
type fakeMandateLookup map[string]workspace.Mandate

func (f fakeMandateLookup) GetMandate(_ context.Context, id string) (workspace.Mandate, error) {
	m, ok := f[id]
	if !ok {
		return workspace.Mandate{}, workspace.ErrNotFound
	}
	return m, nil
}

func handleTestMandate() workspace.Mandate {
	return workspace.Mandate{
		ID:          "mandate-req-1",
		UserID:      "alice",
		RunID:       "run-1",
		TargetID:    "srv-1",
		WorkspaceID: "ws-1",
		Status:      workspace.MandateStatusActive,
		Limits: map[string]any{
			"allowed_operations": []any{"files.read"},
			"allowed_paths":      []any{"/srv/app"},
		},
	}
}

func TestCheckExecutionHandleBindings(t *testing.T) {
	lookup := fakeMandateLookup{"mandate-req-1": handleTestMandate()}
	check := ExecutionHandleCheck{
		UserID: "alice", RunID: "run-1", TargetID: "srv-1", WorkspaceID: "ws-1",
		Operation: "files.read", Path: "/srv/app/main.go",
	}

	_, err := CheckExecutionHandle(context.Background(), lookup, "mandate-req-1", check)
	require.NoError(t, err)

	// Чужой пользователь — отказ.
	foreignUser := check
	foreignUser.UserID = "bob"
	_, err = CheckExecutionHandle(context.Background(), lookup, "mandate-req-1", foreignUser)
	require.Error(t, err)
	require.Contains(t, err.Error(), "another user")

	// Чужой Run — handle не переиспользуется между Run (§5.4).
	foreignRun := check
	foreignRun.RunID = "run-2"
	_, err = CheckExecutionHandle(context.Background(), lookup, "mandate-req-1", foreignRun)
	require.Error(t, err)
	require.Contains(t, err.Error(), "another run")

	// Чужая среда/область — отказ.
	foreignTarget := check
	foreignTarget.TargetID = "srv-2"
	_, err = CheckExecutionHandle(context.Background(), lookup, "mandate-req-1", foreignTarget)
	require.Error(t, err)

	foreignWorkspace := check
	foreignWorkspace.WorkspaceID = "ws-2"
	_, err = CheckExecutionHandle(context.Background(), lookup, "mandate-req-1", foreignWorkspace)
	require.Error(t, err)

	// Неизвестный handle — отказ.
	_, err = CheckExecutionHandle(context.Background(), lookup, "mandate-other", check)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unknown target_handle")

	// Пустой handle: операция авторизуется единым контуром, handle не нужен.
	_, err = CheckExecutionHandle(context.Background(), lookup, "", check)
	require.NoError(t, err)
	_, err = CheckExecutionHandle(context.Background(), nil, "", check)
	require.NoError(t, err)
	_, err = CheckExecutionHandle(context.Background(), nil, "mandate-req-1", check)
	require.Error(t, err)
}

func TestCheckExecutionHandleOperationOutsideMandate(t *testing.T) {
	lookup := fakeMandateLookup{"mandate-req-1": handleTestMandate()}
	base := ExecutionHandleCheck{
		UserID: "alice", RunID: "run-1", TargetID: "srv-1", WorkspaceID: "ws-1",
	}

	// Операция вне allowed_operations — отказ.
	exec := base
	exec.Operation = "shell.exec"
	_, err := CheckExecutionHandle(context.Background(), lookup, "mandate-req-1", exec)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not allowed by the mandate")

	// Путь вне allowed_paths — отказ.
	outside := base
	outside.Operation = "files.read"
	outside.Path = "/etc/passwd"
	_, err = CheckExecutionHandle(context.Background(), lookup, "mandate-req-1", outside)
	require.Error(t, err)

	// Путь внутри границы — проходит.
	inside := base
	inside.Operation = "files.read"
	inside.Path = "/srv/app/src/main.go"
	_, err = CheckExecutionHandle(context.Background(), lookup, "mandate-req-1", inside)
	require.NoError(t, err)

	// Управляющая проверка без операции (сессии) — только действительность и
	// привязки.
	_, err = CheckExecutionHandle(context.Background(), lookup, "mandate-req-1", base)
	require.NoError(t, err)
}

func TestCheckExecutionHandleRevokedAndRequestedDenied(t *testing.T) {
	now := time.Now().UTC()
	revoked := handleTestMandate()
	revoked.ID = "mandate-revoked"
	revoked.RevokedAt = &now
	requested := handleTestMandate()
	requested.ID = "mandate-requested"
	requested.Status = workspace.MandateStatusRequested
	expired := handleTestMandate()
	expired.ID = "mandate-expired"
	past := now.Add(-time.Hour)
	expired.ExpiresAt = &past
	lookup := fakeMandateLookup{
		revoked.ID:   revoked,
		requested.ID: requested,
		expired.ID:   expired,
	}
	check := ExecutionHandleCheck{
		UserID: "alice", RunID: "run-1", TargetID: "srv-1", WorkspaceID: "ws-1",
		Operation: "files.read", Path: "/srv/app", Now: now,
	}
	for _, handle := range []string{"mandate-revoked", "mandate-requested", "mandate-expired"} {
		_, err := CheckExecutionHandle(context.Background(), lookup, handle, check)
		require.Error(t, err, handle)
		require.Contains(t, err.Error(), "access denied by mandate", handle)
	}
}
