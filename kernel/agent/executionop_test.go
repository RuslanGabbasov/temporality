package agent

// Единый контур полномочий (Unified Execution §8): операции исполнения
// авторизуются до запуска; отказ — окончательный исход (NonRetryable).

import (
	"context"
	"errors"
	"testing"

	"go.temporal.io/sdk/temporal"
)

func TestExecutionToolOperationMapping(t *testing.T) {
	cases := map[string]string{
		"run_command": "shell.exec",
		"write_file":  "files.write",
		"edit_file":   "files.write",
		"read_file":   "files.read",
		"list_files":  "files.list",
	}
	for tool, operation := range cases {
		got, ok := executionToolOperation(tool)
		if !ok || got != operation {
			t.Fatalf("%s: got %q ok=%v, want %q", tool, got, ok, operation)
		}
	}
	// Не инструменты исполнения: эхо, знания и local_* (мост gateway авторизует).
	for _, tool := range []string{"echo", "knowledge_lookup", "local_shell", "local_files"} {
		if _, ok := executionToolOperation(tool); ok {
			t.Fatalf("%s не должен требовать авторизации на этом уровне", tool)
		}
	}
}

type stubAuthorizer struct {
	mandate string
	err     error
	got     ExecutionOp
}

func (s *stubAuthorizer) AuthorizeExecution(_ context.Context, op ExecutionOp) (string, error) {
	s.got = op
	return s.mandate, s.err
}

func TestRunToolDeniesWithoutMandate(t *testing.T) {
	authorizer := &stubAuthorizer{err: errors.New("access denied by mandate: operation is not allowed")}
	a := &Activities{Authorizer: authorizer}
	_, err := a.RunTool(context.Background(), ToolRequest{
		Name:      "run_command",
		Arguments: map[string]any{"command": "rm -rf /"},
		ActorID:   "alice",
		RunID:     "run-1",
		AgentID:   "lead",
	})
	if err == nil {
		t.Fatal("отказ мандата должен завершать вызов ошибкой")
	}
	var appErr *temporal.ApplicationError
	if !errors.As(err, &appErr) || appErr.Type() != "MandateDenied" {
		t.Fatalf("отказ должен быть NonRetryable MandateDenied, получено: %v", err)
	}
	// Операция авторизована ДО исполнения (§8.2): контекст дошёл до контура.
	if authorizer.got.Operation != "shell.exec" || authorizer.got.RunID != "run-1" || authorizer.got.Actor != "alice" {
		t.Fatalf("некорректный контекст операции: %+v", authorizer.got)
	}
}

func TestRunToolPassesAuthorizedOperationToSandbox(t *testing.T) {
	authorizer := &stubAuthorizer{mandate: "mandate-1"}
	a := &Activities{Authorizer: authorizer}
	_, err := a.RunTool(context.Background(), ToolRequest{
		Name:      "read_file",
		Arguments: map[string]any{"path": "/workspace/app/main.go"},
		ActorID:   "alice",
		RunID:     "run-1",
	})
	if err == nil {
		t.Fatal("без песочницы чтение не должно выполниться")
	}
	if authorizer.got.Operation != "files.read" || authorizer.got.Path != "/workspace/app/main.go" {
		t.Fatalf("некорректный контекст операции: %+v", authorizer.got)
	}
	if appErr := (*temporal.ApplicationError)(nil); errors.As(err, &appErr) && appErr.Type() == "MandateDenied" {
		t.Fatalf("авторизованная операция не должна отклоняться: %v", err)
	}
}
