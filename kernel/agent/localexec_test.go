package agent

// Тесты локальных инструментов рана (§5 плана UX): набор инструментов тира,
// диспатч RunTool через LocalExecutor и честные ошибки текстом.

import (
	"context"
	"errors"
	"testing"
)

type fakeLocalExecutor struct {
	calls []LocalToolCall
	out   string
	err   error
}

func (f *fakeLocalExecutor) RunLocalTool(_ context.Context, call LocalToolCall) (string, error) {
	f.calls = append(f.calls, call)
	return f.out, f.err
}

func TestLocalExecToolsInRunTier(t *testing.T) {
	a := &Activities{}
	if len(a.sandboxToolDefs(nil)) != 0 {
		t.Fatal("без моста локальные инструменты не предлагаются")
	}
	a.LocalExec = &fakeLocalExecutor{}
	names := map[string]bool{}
	for _, def := range a.sandboxToolDefs(nil) {
		names[def.Name] = true
	}
	// §12.2: модели предлагается только local_shell — возможности docker/
	// compose/http/files доступны через shell-команды.
	if !names["local_shell"] || len(names) != 1 {
		t.Fatalf("модель-видимый набор = %v, ожидается только local_shell", names)
	}
	if !IsLocalExecTool("local_shell") || IsLocalExecTool("run_command") {
		t.Fatal("классификация семейства local_* неверна")
	}
}

func TestLocalExecLegacyNamesStillResolve(t *testing.T) {
	// §12.4: старые вызовы и раны продолжают работать — legacy-имена
	// резолвятся в канонические tool_id, хотя модели не предлагаются.
	for name, toolID := range map[string]string{
		"local_shell":   "shell",
		"local_docker":  "docker",
		"local_compose": "docker_compose",
		"local_http":    "http",
		"local_files":   "files",
	} {
		if !IsLocalExecTool(name) {
			t.Fatalf("%s должен оставаться в семействе local_*", name)
		}
		if got := LocalExecToolID(name); got != toolID {
			t.Fatalf("LocalExecToolID(%s) = %q, ожидается %q", name, got, toolID)
		}
	}
	if LocalExecToolID("run_command") != "" {
		t.Fatal("чужое имя не должно резолвиться в локальный tool_id")
	}
}

func TestLocalExecToolDefsExposeShellWithCwd(t *testing.T) {
	defs := LocalExecToolDefs()
	if len(defs) != 1 || defs[0].Name != "local_shell" {
		t.Fatalf("LocalExecToolDefs() = %+v, ожидается ровно local_shell", defs)
	}
	props, ok := defs[0].Parameters["properties"].(map[string]any)
	if !ok {
		t.Fatal("у local_shell должна быть схема аргументов")
	}
	for _, arg := range []string{"command", "cwd"} {
		if _, ok := props[arg]; !ok {
			t.Fatalf("аргумент %s должен быть в схеме local_shell", arg)
		}
	}
}

func TestRunToolDispatchesLocalExec(t *testing.T) {
	fake := &fakeLocalExecutor{out: "exit_code=0\nok"}
	a := &Activities{LocalExec: fake}
	result, err := a.RunTool(context.Background(), ToolRequest{
		Name: "local_shell", OperationID: "op-7", ActorID: "alice", Project: "p1",
		Arguments: map[string]any{"command": "echo ok"},
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if result.Content != "exit_code=0\nok" {
		t.Fatalf("unexpected content %q", result.Content)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("calls = %d", len(fake.calls))
	}
	call := fake.calls[0]
	if call.ToolName != "local_shell" || call.OwnerID != "alice" || call.OperationID != "op-7" || call.Project != "p1" {
		t.Fatalf("bad call %+v", call)
	}
}

func TestRunToolLocalErrorIsTextNotRunFailure(t *testing.T) {
	fake := &fakeLocalExecutor{err: errors.New("local tool was denied by policy or the user")}
	a := &Activities{LocalExec: fake}
	// legacy-имя local_files: старый вызов продолжает работать через маппинг
	// канонического tool_id (§12.4).
	result, err := a.RunTool(context.Background(), ToolRequest{
		Name: "local_files", Arguments: map[string]any{"action": "list", "path": "/tmp"},
	})
	if err != nil {
		t.Fatalf("ошибка инструмента не должна убивать ход: %v", err)
	}
	if result.Content != "error: local tool was denied by policy or the user" {
		t.Fatalf("content = %q", result.Content)
	}
}
