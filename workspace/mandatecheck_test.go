package workspace

// Проверка полномочий Mandate (Unified Execution Environment §8.2) и граф
// жизненного цикла (§6.3) — чистые правила, покрытые тестами.

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMandateTransitionGraph(t *testing.T) {
	// Детерминированный жизненный цикл §6.3.
	require.True(t, MandateTransitionAllowed(MandateStatusRequested, MandateStatusAuthorized))
	require.True(t, MandateTransitionAllowed(MandateStatusAuthorized, MandateStatusActive))
	require.True(t, MandateTransitionAllowed(MandateStatusActive, MandateStatusSuspended))
	require.True(t, MandateTransitionAllowed(MandateStatusSuspended, MandateStatusActive))
	require.True(t, MandateTransitionAllowed(MandateStatusActive, MandateStatusCompleted))
	// Терминальные состояния без переходов.
	for _, terminal := range []string{MandateStatusRevoked, MandateStatusExpired, MandateStatusCompleted, MandateStatusDenied} {
		for to := range MandateTransitions {
			require.False(t, MandateTransitionAllowed(terminal, to), "%s -> %s", terminal, to)
		}
	}
	// Прыжки через состояния запрещены.
	require.False(t, MandateTransitionAllowed(MandateStatusRequested, MandateStatusActive))
	require.False(t, MandateTransitionAllowed(MandateStatusReviewing, MandateStatusCompleted))
	// Легаси-мандат без статуса считается авторизованным.
	require.True(t, MandateTransitionAllowed("", MandateStatusActive))
}

func TestCheckMandateBindings(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	base := Mandate{
		ID: "mandate-1", UserID: "u1", ScopeKind: "agent", ScopeID: "a1",
		Status: MandateStatusActive,
	}

	// Привязка к Run: handle не переиспользуется в другом Run (§5.4, §19.3).
	bound := base
	bound.RunID = "run-1"
	require.Equal(t, MandateAllow, CheckMandate(bound, MandateCheck{RunID: "run-1", Now: now}).Outcome)
	verdict := CheckMandate(bound, MandateCheck{RunID: "run-2", Now: now})
	require.Equal(t, MandateDeny, verdict.Outcome)
	require.Contains(t, verdict.Reason, "another run")

	// Привязка к Target и Workspace.
	bound.TargetID, bound.WorkspaceID = "target-1", "workspace-1"
	require.Equal(t, MandateAllow, CheckMandate(bound, MandateCheck{RunID: "run-1", TargetID: "target-1", WorkspaceID: "workspace-1", Now: now}).Outcome)
	require.Equal(t, MandateDeny, CheckMandate(bound, MandateCheck{RunID: "run-1", TargetID: "target-2", Now: now}).Outcome)
	require.Equal(t, MandateDeny, CheckMandate(bound, MandateCheck{RunID: "run-1", TargetID: "target-1", WorkspaceID: "workspace-2", Now: now}).Outcome)
}

func TestCheckMandateLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	check := MandateCheck{RunID: "run-1", Now: now}

	for _, status := range []string{MandateStatusRequested, MandateStatusReviewing, MandateStatusSuspended,
		MandateStatusRevoked, MandateStatusExpired, MandateStatusCompleted, MandateStatusDenied} {
		mandate := Mandate{ID: "m", UserID: "u", ScopeKind: "agent", ScopeID: "a", Status: status}
		require.Equal(t, MandateDeny, CheckMandate(mandate, check).Outcome, status)
	}

	// Истечение срока закрывает доступ (§6.4 п.5).
	expired := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	mandate := Mandate{ID: "m", UserID: "u", ScopeKind: "agent", ScopeID: "a", Status: MandateStatusActive, ExpiresAt: &expired}
	require.Equal(t, MandateDeny, CheckMandate(mandate, check).Outcome)

	// Отзыв закрывает доступ независимо от статуса.
	revoked := Mandate{ID: "m", UserID: "u", ScopeKind: "agent", ScopeID: "a", Status: MandateStatusActive, RevokedAt: &now}
	require.Equal(t, MandateDeny, CheckMandate(revoked, check).Outcome)
}

func TestCheckMandateOperations(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	mandate := Mandate{
		ID: "m", UserID: "u", ScopeKind: "agent", ScopeID: "a", Status: MandateStatusActive,
		Limits: map[string]any{"allowed_operations": []any{"shell.exec", "files.read"}},
	}
	require.Equal(t, MandateAllow, CheckMandate(mandate, MandateCheck{Operation: "shell.exec", Now: now}).Outcome)
	verdict := CheckMandate(mandate, MandateCheck{Operation: "files.write", Now: now})
	require.Equal(t, MandateDeny, verdict.Outcome)
	require.Contains(t, verdict.Reason, "not allowed")

	// Легаси-мандат без перечня операций — старая широкая семантика скоупа.
	legacy := Mandate{ID: "m", UserID: "u", ScopeKind: "agent", ScopeID: "a", Status: MandateStatusAuthorized}
	require.Equal(t, MandateAllow, CheckMandate(legacy, MandateCheck{Operation: "shell.exec", Now: now}).Outcome)
}

func TestCheckMandatePathConstraints(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	mandate := Mandate{
		ID: "m", UserID: "u", ScopeKind: "agent", ScopeID: "a", Status: MandateStatusActive,
		Limits: map[string]any{
			"allowed_paths": []any{"/projects/demo"},
			"denied_paths":  []any{"/projects/demo/.env"},
		},
	}

	// Внутри разрешённой области — с ограничением (§8.2 Allow with constraints).
	verdict := CheckMandate(mandate, MandateCheck{Path: "/projects/demo/src/main.go", Now: now})
	require.Equal(t, MandateAllowConstrained, verdict.Outcome)
	// Граница сегмента: /projects/demo2 — вне области.
	require.Equal(t, MandateDeny, CheckMandate(mandate, MandateCheck{Path: "/projects/demo2/x", Now: now}).Outcome)
	// Явно запрещённый путь.
	require.Equal(t, MandateDeny, CheckMandate(mandate, MandateCheck{Path: "/projects/demo/.env", Now: now}).Outcome)
	// Без пути операция не ограничена.
	require.Equal(t, MandateAllow, CheckMandate(mandate, MandateCheck{Now: now}).Outcome)
}

// ---- Execution Target / Workspace (§2) ----

func TestExecutionTargetUsable(t *testing.T) {
	now := time.Now().UTC()
	target := ExecutionTarget{ID: "t1", OwnerID: "u1", Name: "Машина", Type: TargetTypeWorkstation, Enabled: true}
	require.True(t, target.Usable())
	// Регистрация ≠ доступ (§1.1): отключённая или отозванная среда не используется.
	target.Enabled = false
	require.False(t, target.Usable())
	target.Enabled = true
	target.RevokedAt = &now
	require.False(t, target.Usable())
	require.True(t, target.Revoked())
}
