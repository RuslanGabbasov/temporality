package main

// Тесты Unified Execution Dispatcher (docs/unified-execution-enviroment.md
// §8.2): единый контур полномочий — implicit-мандат Run, явные ограничения
// и fail-closed, когда явные мандаты не покрывают Target.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/workspace"
)

// dispatcherMandateStore — минимальная поверхность мандатов для диспетчера.
type dispatcherMandateStore struct {
	mandates map[string]workspace.Mandate
	audits   []string
	// targets — явные цели для проверок пригодности (отключённая, отозванная);
	// пусто — выводятся по префиксу id, как раньше.
	targets map[string]workspace.ExecutionTarget
}

// GetExecutionTarget — реестр сред для правила implicit-мандатов (§2.1):
// native-* — встроенная среда, ws-* — рабочая станция, прочее — сервер.
func (s *dispatcherMandateStore) GetExecutionTarget(_ context.Context, id string) (workspace.ExecutionTarget, error) {
	if target, ok := s.targets[id]; ok {
		return target, nil
	}
	switch {
	case strings.HasPrefix(id, "native-"):
		return workspace.ExecutionTarget{ID: id, Type: "native", Enabled: true}, nil
	case strings.HasPrefix(id, "ws-"):
		return workspace.ExecutionTarget{ID: id, Type: "workstation", Enabled: true}, nil
	case id == "":
		return workspace.ExecutionTarget{}, workspace.ErrNotFound
	default:
		return workspace.ExecutionTarget{ID: id, Type: "server", Enabled: true}, nil
	}
}

// RecordAccessAudit — журнал безопасности: попытки доступа после отзыва
// должны фиксироваться (§2.1 п.7).
func (s *dispatcherMandateStore) RecordAccessAudit(_ context.Context, _, action, _, _ string, _ map[string]any) error {
	s.audits = append(s.audits, action)
	return nil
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
	op.TargetID = "native-alice" // implicit — только Native Target (§2.1 п.4–5)

	first, err := authorizeExecutionOperation(context.Background(), store, op)
	require.NoError(t, err)
	require.True(t, first.Implicit, "первый вызов выдаёт implicit-мандат Run")
	require.NotEmpty(t, first.MandateID)
	require.Equal(t, workspace.MandateAllow, first.Verdict.Outcome)

	mandate := store.mandates[first.MandateID]
	require.Equal(t, "run-1", mandate.RunID, "мандат привязан к Run (§5.4)")
	require.Equal(t, "native-alice", mandate.TargetID)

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

// TestDispatcherExternalMandateDoesNotBlockSandboxTier — мандат внешней среды
// действует только для своего Target (§5.4): после одобрения доступа к чужой
// машине sandbox-инструменты Run (run_command/read_file/write_file,
// op.TargetID пуст) продолжают жить под implicit-зонтиком и не получают
// «mandate belongs to another target».
func TestDispatcherExternalMandateDoesNotBlockSandboxTier(t *testing.T) {
	store := newDispatcherMandateStore()
	store.mandates["mandate-ext"] = workspace.Mandate{
		ID: "mandate-ext", UserID: "alice", ScopeKind: "run", ScopeID: "run-1",
		RunID: "run-1", TargetID: "ws-node-9", Status: workspace.MandateStatusActive,
	}
	op := dispatcherOp()
	op.TargetID = "" // sandbox-тир Run: без явной среды

	auth, err := authorizeExecutionOperation(context.Background(), store, op)
	require.NoError(t, err, "мандат чужой среды не блокирует встроенный тир")
	require.Equal(t, workspace.MandateAllow, auth.Verdict.Outcome)
	require.Equal(t, implicitMandateID("run-1"), auth.MandateID)

	// Отзыв мандата чужой среды действует только на неё — sandbox-тир жив.
	revoked := store.mandates["mandate-ext"]
	revoked.Status = workspace.MandateStatusRevoked
	store.mandates["mandate-ext"] = revoked
	auth, err = authorizeExecutionOperation(context.Background(), store, op)
	require.NoError(t, err)
	require.Equal(t, implicitMandateID("run-1"), auth.MandateID)

	// Явный мандат БЕЗ привязки к среде ограничивает и sandbox-тир (§2.1):
	// отозванный закрывает доступ, implicit не подменяет.
	store.mandates["mandate-wide"] = workspace.Mandate{
		ID: "mandate-wide", UserID: "alice", ScopeKind: "run", ScopeID: "run-1",
		RunID: "run-1", Status: workspace.MandateStatusRevoked,
	}
	_, err = authorizeExecutionOperation(context.Background(), store, op)
	require.Error(t, err)
	require.Contains(t, store.audits, "execution.denied_after_mandate_end")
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
	require.Equal(t, "container.run", executionOperationForTool("docker", nil), "docker — контейнерная операция, не shell (§2.3)")
	require.Equal(t, "container.compose", executionOperationForTool("docker_compose", nil))
	require.Equal(t, "network.request", executionOperationForTool("http", nil), "http — сетевая операция (§2.3)")
	require.Equal(t, "files.read", executionOperationForTool("files", map[string]any{"action": "read"}))
	require.Equal(t, "files.write", executionOperationForTool("files", map[string]any{"action": "write"}))
	require.Equal(t, "files.list", executionOperationForTool("files", map[string]any{"action": "list"}))
	require.Equal(t, "files.delete", executionOperationForTool("files", map[string]any{"action": "delete"}))
	require.Equal(t, "unclassified", executionOperationForTool("files", map[string]any{"action": "hexdump"}),
		"неизвестное действие не становится files.write (§2.3 п.3)")
	require.Equal(t, "unclassified", executionOperationForTool("custom.op", nil))
	_, err := execOpClassify("files", map[string]any{"action": "hexdump"})
	require.ErrorIs(t, err, errExecOpUnclassified, "авторизация отклоняет неизвестное действие")
	require.Equal(t, "ws-node-1", workstationTargetID("node-1"))
}

// TestDispatcherRevokedExplicitMandateNeverFallsBackToImplicit — §2.1:
// отозванный/истёкший явный мандат Run не заменяется implicit-зонтиком;
// повторный доступ фиксируется в журнале безопасности.
func TestDispatcherRevokedExplicitMandateNeverFallsBackToImplicit(t *testing.T) {
	for _, status := range []string{workspace.MandateStatusRevoked, workspace.MandateStatusExpired, workspace.MandateStatusCompleted, workspace.MandateStatusDenied} {
		store := newDispatcherMandateStore()
		store.mandates["mandate-explicit"] = workspace.Mandate{
			ID: "mandate-explicit", UserID: "alice", ScopeKind: "run", ScopeID: "run-1",
			RunID: "run-1", TargetID: "ws-node-1", Status: status,
		}
		_, err := authorizeExecutionOperation(context.Background(), store, dispatcherOp())
		require.Error(t, err, "статус %s: операция после окончания мандата отклоняется", status)
		require.Empty(t, store.mandates[implicitMandateID("run-1")].ID,
			"статус %s: implicit-мандат не выдан взамен завершённого явного", status)
		require.Contains(t, store.audits, "execution.denied_after_mandate_end",
			"статус %s: попытка доступа зафиксирована в журнале безопасности", status)
	}
}

// TestDispatcherRefusesUnusableTarget — непригодная среда отклоняется ДО выдачи
// implicit-мандата, а не после создания запроса.
//
// Раньше проверялся только тип цели, и отключённая рабочая станция всё равно
// получала мандат: local_shell создавал tool request, который некому исполнять,
// и ход диалога висел до таймаута — «курсор поморгал и ничего не запустил».
func TestDispatcherRefusesUnusableTarget(t *testing.T) {
	store := newDispatcherMandateStore()
	store.targets = map[string]workspace.ExecutionTarget{
		"ws-disabled":   {ID: "ws-disabled", Type: "workstation", Enabled: false},
		"ws-revoked":    {ID: "ws-revoked", Type: "workstation", Enabled: true, RevokedAt: timePtr(time.Now())},
		"native-off":    {ID: "native-off", Type: "native", Enabled: false},
	}

	for _, target := range []string{"ws-disabled", "ws-revoked", "native-off"} {
		op := dispatcherOp()
		op.TargetID = target
		_, err := authorizeExecutionOperation(context.Background(), store, op)
		require.Error(t, err, "target %s: непригодная среда должна отклоняться", target)
		// Отказ должен наступать ДО выдачи мандата — иначе операция уходит в
		// очередь и ждёт несуществующего результата.
		require.Empty(t, store.mandates[implicitMandateID(op.RunID)].ID,
			"target %s: implicit-мандат не выдаётся непригодной среде", target)
	}

	// Отключённая цель — с внятной подсказкой, как включить.
	op := dispatcherOp()
	op.TargetID = "ws-disabled"
	_, err := authorizeExecutionOperation(context.Background(), store, op)
	require.Contains(t, err.Error(), "execution target is disabled")
	require.Contains(t, err.Error(), "Среды исполнения", "отказ подсказывает, где включить машину")

	// Отозванная цель — отдельная причина, а не «disabled».
	op.TargetID = "ws-revoked"
	_, err = authorizeExecutionOperation(context.Background(), store, op)
	require.Contains(t, err.Error(), "registration is revoked")
}

// TestDispatcherImplicitTiers — тиры implicit-зонта (§2.1 п.4–5): внешние
// среды (Server/VM/Container) требуют явного мандата, а СОБСТВЕННАЯ рабочая
// станция идёт тиром моста — её политику исполняет сам узел, как у
// local_shell (единая поверхность не строже собственного моста).
func TestDispatcherImplicitTiers(t *testing.T) {
	for _, target := range []string{"srv-1", "vm-1"} {
		store := newDispatcherMandateStore()
		op := dispatcherOp()
		op.TargetID = target
		_, err := authorizeExecutionOperation(context.Background(), store, op)
		require.Error(t, err, "target %s: implicit-мандат на внешнюю среду запрещён", target)
		require.Contains(t, err.Error(), "execution.mandate.request", "отказ подсказывает путь получения мандата")
		require.Empty(t, store.mandates[implicitMandateID("run-1")].ID)
	}

	// Своя рабочая станция: мост исполняет операцию по политике узла
	// (разрешённые каталоги, одобрение опасного) — implicit допустим.
	store := newDispatcherMandateStore()
	op := dispatcherOp()
	op.TargetID = "ws-node-1"
	auth, err := authorizeExecutionOperation(context.Background(), store, op)
	require.NoError(t, err)
	require.Equal(t, workspace.MandateAllow, auth.Verdict.Outcome)
	require.Equal(t, implicitMandateID("run-1"), auth.MandateID)
}

// TestDispatcherRevokedImplicitMandateIsNotReissued — §2.1 п.6: старый
// implicit-мандат после отзыва не переиспользуется и не перевыдаётся.
func TestDispatcherRevokedImplicitMandateIsNotReissued(t *testing.T) {
	store := newDispatcherMandateStore()
	store.mandates[implicitMandateID("run-1")] = workspace.Mandate{
		ID: implicitMandateID("run-1"), UserID: "alice", ScopeKind: "run", ScopeID: "run-1",
		RunID: "run-1", TargetID: "native-alice", IssuedBy: "system:implicit",
		Status: workspace.MandateStatusRevoked,
	}
	op := dispatcherOp()
	op.TargetID = "native-alice"
	_, err := authorizeExecutionOperation(context.Background(), store, op)
	require.Error(t, err)
	require.Contains(t, err.Error(), "implicit mandate of the run is revoked")
	require.Equal(t, workspace.MandateStatusRevoked, store.mandates[implicitMandateID("run-1")].Status,
		"отозванный зонтик не перевыдаётся")
}
