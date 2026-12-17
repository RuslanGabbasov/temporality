package main

// Тесты runtime-контроля бюджетных ограничений мандата (§3) и fenced-создания
// tool request (§4) — docs/uee-execution-control-fixes.md.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/workspace"
)

type execBudgetFakeStore struct {
	executionBudgetStore
	usage    workspace.MandateUsage
	usageErr error
	alerts   []workspace.Alert
}

func (s *execBudgetFakeStore) MandateUsage(_ context.Context, _ string) (workspace.MandateUsage, error) {
	return s.usage, s.usageErr
}

func (s *execBudgetFakeStore) UpsertAlert(_ context.Context, a *workspace.Alert) (workspace.Alert, bool, error) {
	s.alerts = append(s.alerts, *a)
	return *a, true, nil
}

func TestExecBudgetOperationsLimitDenies(t *testing.T) {
	store := &execBudgetFakeStore{usage: workspace.MandateUsage{Operations: 5, RuntimeSeconds: 10}}
	mandate := workspace.Mandate{
		ID: "mandate-1", UserID: "alice", RunID: "run-1", Status: workspace.MandateStatusActive,
		Limits: map[string]any{"max_operations": float64(5)},
	}
	reason := execBudgetExceeded(context.Background(), store, mandate)
	require.Contains(t, reason, "max_operations=5", "достигнутый лимит — отказ с понятной причиной")
	require.Contains(t, reason, "5 operations performed")

	require.Len(t, store.alerts, 1, "превышение бюджета создаёт Alert (§3.3)")
	require.Equal(t, execBudgetRule, store.alerts[0].RuleID)
	require.Equal(t, "mandate-1", store.alerts[0].MandateID)
	require.Equal(t, workspace.AlertStatusOpen, store.alerts[0].Status)
}

func TestExecBudgetRuntimeLimitDenies(t *testing.T) {
	store := &execBudgetFakeStore{usage: workspace.MandateUsage{Operations: 2, RuntimeSeconds: 65}}
	mandate := workspace.Mandate{
		ID: "mandate-2", UserID: "alice", RunID: "run-1", Status: workspace.MandateStatusActive,
		Limits: map[string]any{"max_runtime_seconds": float64(60)},
	}
	reason := execBudgetExceeded(context.Background(), store, mandate)
	require.Contains(t, reason, "max_runtime_seconds=60s reached")
}

func TestExecBudgetWithinLimitsAllows(t *testing.T) {
	store := &execBudgetFakeStore{usage: workspace.MandateUsage{Operations: 2, RuntimeSeconds: 10}}
	mandate := workspace.Mandate{
		ID: "mandate-3", UserID: "alice", RunID: "run-1", Status: workspace.MandateStatusActive,
		Limits: map[string]any{"max_operations": float64(5), "max_runtime_seconds": float64(60)},
	}
	require.Empty(t, execBudgetExceeded(context.Background(), store, mandate))
	require.Empty(t, store.alerts)
}

func TestExecBudgetUsageErrorDoesNotBlock(t *testing.T) {
	// Учёт недоступен — проверка невозможна; операция уже авторизована
	// контуром полномочий, бюджет не подменяет её отказ без данных.
	store := &execBudgetFakeStore{usageErr: errUnauthorized}
	mandate := workspace.Mandate{
		ID: "mandate-4", UserID: "alice", RunID: "run-1", Status: workspace.MandateStatusActive,
		Limits: map[string]any{"max_operations": float64(1)},
	}
	require.Empty(t, execBudgetExceeded(context.Background(), store, mandate))
}

func TestExecBudgetUnsupportedNotesAreExplicit(t *testing.T) {
	// §3.1: неподдерживаемые в runtime ограничения не молча принимаются.
	notes := execBudgetUnsupportedNotes(map[string]any{"max_cost": float64(10), "max_tokens": float64(1000)})
	require.Len(t, notes, 2)
	require.Contains(t, notes[0], "max_cost")
	require.Contains(t, notes[1], "max_tokens")
	require.Empty(t, execBudgetUnsupportedNotes(map[string]any{"max_operations": float64(3)}),
		"исполняемые ограничения пометок не требуют")
}

// TestExecBudgetCheckOperationSkipsWithoutSurface — фейки без поверхности
// учёта продолжают работать (авторизация уже пройдена).
func TestExecBudgetCheckOperationSkipsWithoutSurface(t *testing.T) {
	require.Empty(t, execBudgetCheckOperation(context.Background(), newDispatcherMandateStore(),
		workspace.Mandate{ID: "m", Limits: map[string]any{"max_operations": float64(0)}}))
}

// ---------------------------------------------------------------------------
// §4 Fenced-создание tool request
// ---------------------------------------------------------------------------

type execFenceFakeRuntime struct {
	desktopRuntimeStore
	inserted bool
	err      error
}

func (f *execFenceFakeRuntime) InsertToolRequest(_ context.Context, _ workspace.DesktopToolRequest) (bool, error) {
	return f.inserted, f.err
}

type execFenceFake struct {
	execFenceFakeRuntime
	calls  []string
	ok     bool
	reason string
	err    error
}

func (f *execFenceFake) CreateToolRequestUnderMandate(_ context.Context, _ workspace.DesktopToolRequest, mandateID string) (bool, string, error) {
	f.calls = append(f.calls, mandateID)
	return f.ok, f.reason, f.err
}

func TestDesktopFenceInsertUsesFencedPath(t *testing.T) {
	runtime := &execFenceFake{ok: false, reason: "mandate mandate-1 is revoked: user stop/revocation wins over the new operation (§4.2)"}
	inserted, reason, err := desktopFenceInsertToolRequest(context.Background(), runtime,
		workspace.DesktopToolRequest{RequestID: "req-1"}, "mandate-1")
	require.NoError(t, err)
	require.False(t, inserted)
	require.Contains(t, reason, "revoked", "причина отказа доходит до пользователя")
	require.Equal(t, []string{"mandate-1"}, runtime.calls, "fence получил мандат авторизации")
}

func TestDesktopFenceInsertPassesThroughWithoutFence(t *testing.T) {
	runtime := &execFenceFakeRuntime{inserted: true}
	inserted, reason, err := desktopFenceInsertToolRequest(context.Background(), runtime,
		workspace.DesktopToolRequest{RequestID: "req-2"}, "mandate-2")
	require.NoError(t, err)
	require.True(t, inserted)
	require.Empty(t, reason, "без fence-поверхности — прежний путь (in-memory рантайм)")
}
