package main

// Тесты Unified Execution Dispatcher (docs/unified-execution-enviroment.md
// §8.2): единый контур полномочий — implicit-мандат Run, явные ограничения
// и fail-closed, когда явные мандаты не покрывают Target.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/workspace"
)

// dispatcherMandateStore — минимальная поверхность мандатов для диспетчера.
type dispatcherMandateStore struct {
	mandates map[string]workspace.Mandate
}

func newDispatcherMandateStore() *dispatcherMandateStore {
	return &dispatcherMandateStore{mandates: map[string]workspace.Mandate{}}
}

func (s *dispatcherMandateStore) CreateMandate(_ context.Context, m *workspace.Mandate) error {
	if _, ok := s.mandates[m.ID]; ok {
		return nil // идемпотентная вставка (ON CONFLICT DO NOTHING)
	}
	stored := *m
	s.mandates[m.ID] = stored
	return nil
}

func (s *dispatcherMandateStore) GetMandate(_ context.Context, id string) (workspace.Mandate, error) {
	m, ok := s.mandates[id]
	if !ok {
		return workspace.Mandate{}, workspace.ErrNotFound
	}
	return m, nil
}

func (s *dispatcherMandateStore) ListMandates(_ context.Context, userID string, activeOnly bool) ([]workspace.Mandate, error) {
	now := time.Now().UTC()
	out := []workspace.Mandate{}
	for _, m := range s.mandates {
		if m.UserID != userID {
			continue
		}
		if activeOnly && !m.ActiveAt(now) {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

func dispatcherOp() UnifiedExecutionOperation {
	return UnifiedExecutionOperation{
		UserID: "alice", RunID: "run-1", AgentID: "lead",
		TargetID: "ws-node-1", Operation: "shell.exec", Path: "/workspace/app/main.go",
	}
}

func TestDispatcherIssuesImplicitMandateOncePerRun(t *testing.T) {
	store := newDispatcherMandateStore()
	op := dispatcherOp()

	first, err := authorizeExecutionOperation(context.Background(), store, op)
	require.NoError(t, err)
	require.True(t, first.Implicit, "первый вызов выдаёт implicit-мандат Run")
	require.NotEmpty(t, first.MandateID)
	require.Equal(t, workspace.MandateAllow, first.Verdict.Outcome)

	mandate := store.mandates[first.MandateID]
	require.Equal(t, "run-1", mandate.RunID, "мандат привязан к Run (§5.4)")
	require.Equal(t, "ws-node-1", mandate.TargetID)

	second, err := authorizeExecutionOperation(context.Background(), store, op)
	require.NoError(t, err)
	require.False(t, second.Implicit, "повтор не выдаёт второй мандат")
	require.Equal(t, first.MandateID, second.MandateID, "мандат-зонтик один на Run")

	// Другой Run — свой мандат: handle не переиспользуется между Run.
	other := op
	other.RunID = "run-2"
	third, err := authorizeExecutionOperation(context.Background(), store, other)
	require.NoError(t, err)
	require.True(t, third.Implicit)
	require.NotEqual(t, first.MandateID, third.MandateID)
}

func TestDispatcherExplicitMandateRestricts(t *testing.T) {
	store := newDispatcherMandateStore()
	store.mandates["mandate-narrow"] = workspace.Mandate{
		ID: "mandate-narrow", UserID: "alice", ScopeKind: "run", ScopeID: "run-1",
		RunID: "run-1", Status: workspace.MandateStatusActive,
		Limits: map[string]any{"allowed_operations": []any{"files.read"}},
	}
	op := dispatcherOp()

	// Операция вне перечня мандата — отказ (implicit не подменяет ограничения).
	auth, err := authorizeExecutionOperation(context.Background(), store, op)
	require.Error(t, err)
	require.Equal(t, workspace.MandateDeny, auth.Verdict.Outcome)
	require.Equal(t, "mandate-narrow", auth.MandateID)
	require.Empty(t, store.mandates[implicitMandateID("run-1")].ID, "зонтик не выдан при явном мандате")

	// Разрешённая операция проходит тем же мандатом.
	read := op
	read.Operation = "files.read"
	read.Path = ""
	auth, err = authorizeExecutionOperation(context.Background(), store, read)
	require.NoError(t, err)
	require.Equal(t, "mandate-narrow", auth.MandateID)
	require.False(t, auth.Implicit)
}

func TestDispatcherFailsClosedOnUncoveredTarget(t *testing.T) {
	store := newDispatcherMandateStore()
	// Явный мандат Run на другую среду: implicit-зонтик не подменяет
	// пользовательские ограничения (fail-closed, §8.2).
	store.mandates["mandate-other"] = workspace.Mandate{
		ID: "mandate-other", UserID: "alice", ScopeKind: "run", ScopeID: "run-1",
		RunID: "run-1", TargetID: "ws-node-9", Status: workspace.MandateStatusActive,
	}
	_, err := authorizeExecutionOperation(context.Background(), store, dispatcherOp())
	require.Error(t, err)
	require.Contains(t, err.Error(), "do not cover this target")
	require.Empty(t, store.mandates[implicitMandateID("run-1")].ID)
}

func TestDispatcherPathConstraints(t *testing.T) {
	store := newDispatcherMandateStore()
	store.mandates["mandate-paths"] = workspace.Mandate{
		ID: "mandate-paths", UserID: "alice", ScopeKind: "run", ScopeID: "run-1",
		RunID: "run-1", Status: workspace.MandateStatusActive,
		Limits: map[string]any{"allowed_paths": []any{"/workspace/app"}},
	}
	op := dispatcherOp()

	auth, err := authorizeExecutionOperation(context.Background(), store, op)
	require.NoError(t, err)
	require.Equal(t, workspace.MandateAllowConstrained, auth.Verdict.Outcome)

	outside := op
	outside.Path = "/etc/shadow"
	_, err = authorizeExecutionOperation(context.Background(), store, outside)
	require.Error(t, err, "путь вне мандата — отказ")
}

func TestDispatcherLegacyWithoutMandateStore(t *testing.T) {
	// Узкий фейк без поверхности мандатов — legacy-режим (совместимость).
	auth, err := authorizeExecutionOperation(context.Background(), nil, dispatcherOp())
	require.NoError(t, err)
	require.Equal(t, workspace.MandateAllow, auth.Verdict.Outcome)
	require.Empty(t, auth.MandateID)
}

func TestDispatcherOperationMapping(t *testing.T) {
	require.Equal(t, "shell.exec", executionOperationForTool("shell", nil))
	require.Equal(t, "shell.exec", executionOperationForTool("docker", nil))
	require.Equal(t, "files.read", executionOperationForTool("files", map[string]any{"action": "read"}))
	require.Equal(t, "files.write", executionOperationForTool("files", map[string]any{"action": "write"}))
	require.Equal(t, "files.list", executionOperationForTool("files", map[string]any{"action": "list"}))
	require.Equal(t, "custom.op", executionOperationForTool("custom.op", nil))
	require.Equal(t, "ws-node-1", workstationTargetID("node-1"))
}
