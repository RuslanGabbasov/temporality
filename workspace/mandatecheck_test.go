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

// ---- Egress Policy (§11.3): allowlist хостов/портов исполняется ----

func TestCheckMandateEgress(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	restricted := Mandate{
		ID: "m", UserID: "u", ScopeKind: "run", ScopeID: "run-1", Status: MandateStatusActive,
		Limits: map[string]any{
			"allowed_operations": []any{"ports.forward"},
			"network_access":     "restricted",
			"network_policy": map[string]any{
				"allowed_hosts": []any{"db.internal", "*.example.com", "10.0.0.5"},
				"allowed_ports": []any{float64(5432)},
				"denied_hosts":  []any{"secret.example.com"},
			},
		},
	}
	check := func(host string, port int) MandateVerdict {
		return CheckMandate(restricted, MandateCheck{
			RunID: "run-1", Operation: "ports.forward", Host: host, Port: port, Now: now,
		})
	}

	// Разрешённый хост и порт проходят.
	require.Equal(t, MandateAllow, check("db.internal", 5432).Outcome)
	require.Equal(t, MandateAllow, check("DB.INTERNAL.", 5432).Outcome, "сравнение регистронезависимое")
	require.Equal(t, MandateAllow, check("10.0.0.5", 5432).Outcome, "IP сравнивается по значению")
	// Чужой хост — отказ; чужой порт — отказ.
	verdict := check("evil.com", 5432)
	require.Equal(t, MandateDeny, verdict.Outcome)
	require.Contains(t, verdict.Reason, "evil.com")
	require.Contains(t, verdict.Reason, "allowed_hosts")
	verdict = check("db.internal", 22)
	require.Equal(t, MandateDeny, verdict.Outcome)
	require.Contains(t, verdict.Reason, "allowed_ports")
	// Wildcard-домен покрывает поддомены, но не сам домен.
	require.Equal(t, MandateAllow, check("api.example.com", 5432).Outcome)
	require.Equal(t, MandateAllow, check("x.a.example.com", 5432).Outcome)
	require.Equal(t, MandateDeny, check("example.com", 5432).Outcome)
	// denied-хост побеждает даже разрешённый wildcard.
	verdict = check("secret.example.com", 5432)
	require.Equal(t, MandateDeny, verdict.Outcome)
	require.Contains(t, verdict.Reason, "denied_hosts")
}

func TestMandateEgressEmptyAllowlistSemantics(t *testing.T) {
	// Пустой allowlist при restricted — deny-all («restricted = ограниченный
	// доступ» задаётся явным перечнем; иначе совпал бы с full). Loopback тоже
	// требует явного перечисления.
	restrictedEmpty := map[string]any{"network_access": "restricted"}
	for _, host := range []string{"db.internal", "localhost", "127.0.0.1", "::1"} {
		err := MandateEgressAllowed(restrictedEmpty, host, 5432)
		require.Error(t, err, host)
		require.Contains(t, err.Error(), "allowed_hosts", host)
	}
	// Явное перечисление loopback — честный путь.
	err := MandateEgressAllowed(map[string]any{
		"network_access": "restricted",
		"network_policy": map[string]any{"allowed_hosts": []any{"localhost", "127.0.0.1"}},
	}, "127.0.0.1", 8080)
	require.NoError(t, err, "пустой allowed_ports = любой порт разрешённого хоста")

	// full — любой хост/порт; denied_hosts всё равно побеждает.
	require.NoError(t, MandateEgressAllowed(map[string]any{"network_access": "full"}, "anything.example", 1))
	require.NoError(t, MandateEgressAllowed(map[string]any{
		"network_access": "restricted",
		"network_policy": map[string]any{"allowed_hosts": []any{"db.internal"}},
	}, "db.internal", 1), "пустой allowed_ports не ограничивает порты")

	// none и пусто — сетевой доступ не выдан (§11.1), fail-closed.
	for _, limits := range []map[string]any{
		{},
		{"network_access": "none"},
		{"network_access": "wifi"},
	} {
		err := MandateEgressAllowed(limits, "db.internal", 5432)
		require.Error(t, err)
		require.Contains(t, err.Error(), "network access")
		require.Contains(t, err.Error(), "network_access")
	}

	// denied_hosts побеждает и при full.
	err = MandateEgressAllowed(map[string]any{
		"network_access": "full",
		"network_policy": map[string]any{"denied_hosts": []any{"169.254.0.0/16", "metadata.google.internal"}},
	}, "169.254.169.254", 80)
	require.Error(t, err)
	require.Contains(t, err.Error(), "denied_hosts")
}

func TestMandateEgressHostPatterns(t *testing.T) {
	// CIDR — «запрет чувствительных сетей» (§11.3).
	limits := map[string]any{
		"network_access": "restricted",
		"network_policy": map[string]any{
			"allowed_hosts": []any{"10.0.0.0/8", "*"},
			"denied_hosts":  []any{"10.1.0.0/16"},
		},
	}
	require.NoError(t, MandateEgressAllowed(limits, "10.2.3.4", 1))
	err := MandateEgressAllowed(limits, "10.1.2.3", 1)
	require.Error(t, err)
	require.Contains(t, err.Error(), "denied_hosts")
	// Родительский CIDR покрывает точечный IP при сужении, но не наоборот.
	require.True(t, mandateHostCovered("10.0.0.0/8", "10.2.3.4"))
	require.True(t, mandateHostCovered("*.example.com", "api.example.com"))
	require.True(t, mandateHostCovered("*.example.com", "*.a.example.com"))
	require.False(t, mandateHostCovered("*.example.com", "example.com"))
	require.False(t, mandateHostCovered("api.example.com", "*.api.example.com"))
	require.True(t, mandateHostCovered("*", "anything"))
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
