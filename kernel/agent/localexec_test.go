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
	if len(a.sandboxToolDefs()) != 0 {
		t.Fatal("без моста локальные инструменты не предлагаются")
	}
	a.LocalExec = &fakeLocalExecutor{}
	names := map[string]bool{}
	for _, def := range a.sandboxToolDefs() {
		names[def.Name] = true
	}
	for _, name := range []string{"local_shell", "local_docker", "local_compose", "local_http", "local_files"} {
		if !names[name] {
			t.Fatalf("инструмент %s не в модель-видимом наборе рана", name)
		}
	}
	if !IsLocalExecTool("local_shell") || IsLocalExecTool("run_command") {
		t.Fatal("классификация семейства local_* неверна")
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
