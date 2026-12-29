package main

// Unified Execution Dispatcher (docs/unified-execution-enviroment.md §8,
// §14.4): единая точка авторизации операций, затрагивающих Execution Target.
// Оба входа локального исполнения (мост runLocal и HTTP-приём tool request)
// проходят через authorizeExecutionOperation ДО создания запроса — обходных
// путей мимо контура полномочий нет (§20.10). Mandate ⊆ LocalPolicy: проверка
// не расширяет полномочий, политика узла перепроверяет ограничения (§15.2).
//
// Implicit-мандат (§6.5 и риск №1 аудита): у Run без явного мандата
// выдаётся run-зонтик над тиром его инструментов — auto-approve остаётся
// внутри контура, привязан к Run и не переиспользуется в другом Run (§5.4).
// Явный пользовательский мандат уже́ зонтика и ограничивает его.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// executionAuthorizer — контур полномочий ядра поверх Mandate Service (§14.4):
// операции встроенной среды (sandbox-инструменты) авторизуются мандатом Run
// тем же контуром, что и локальные Tool Request (§20.10).
type executionAuthorizer struct {
	store executionMandateStore
}

// executionAuthorizeBudget — верхняя граница контура полномочий (§14.4):
// мандаты и контроль Run лежат в Postgres, и при деградации control plane
// проверка не должна висеть до StartToClose-убийства активности Temporal с
// effect=uncertain. Fail-closed сохраняется: таймаут — отказ, команда не
// запускалась и её повтор безопасен.
var executionAuthorizeBudget = 30 * time.Second

func (e executionAuthorizer) AuthorizeExecution(ctx context.Context, op agent.ExecutionOp) (string, error) {
	// Единая история операции (§4.5): запрос → решение → (факт запуска и
	// результат фиксируются исполнителем). Операции без явного operation_id
	// получают производный идентификатор (конструкция детерминирована).
	at := time.Now().UTC()
	authCtx, cancel := context.WithTimeout(ctx, executionAuthorizeBudget)
	defer cancel()
	opCtx := execstream.OperationContext{
		Name:        op.Operation,
		RunID:       op.RunID,
		TargetID:    op.TargetID,
		WorkspaceID: op.WorkspaceID,
		Actor:       execstream.Actor{Type: "agent", ID: op.AgentID},
		User:        op.Actor,
	}
	detail := map[string]any{"path": op.Path}
	emitExecutionEvent(authCtx, nil, execstream.OperationRequested(at, opCtx, detail))
	auth, err := authorizeExecutionOperation(authCtx, e.store, UnifiedExecutionOperation{
		UserID:      op.Actor,
		RunID:       op.RunID,
		AgentID:     op.AgentID,
		TargetID:    op.TargetID,
		WorkspaceID: op.WorkspaceID,
		Operation:   op.Operation,
		Path:        op.Path,
	})
	if err != nil {
		if authCtx.Err() == context.DeadlineExceeded {
			err = fmt.Errorf("authorization did not complete within %s (control plane degraded); the command was not run", executionAuthorizeBudget)
		}
		emitExecutionEvent(authCtx, nil, execstream.OperationDenied(at, opCtx, err.Error(), detail))
		return "", err
	}
	opCtx.MandateID = auth.MandateID
	detail["mandate_id"] = auth.MandateID
	detail["outcome"] = auth.Verdict.Outcome
	if auth.Implicit {
		detail["implicit"] = true
	}
	emitExecutionEvent(ctx, nil, execstream.OperationAuthorized(at, opCtx, detail))
	return auth.MandateID, nil
}

// executionMandateStore — поверхность мандатов для диспетчера. Тип-ассерция
// над store/runtime: тестовый фейк без мандатов работает в legacy-режиме
// (контур без мандата), production-хранилище реализует всё.
type executionMandateStore interface {
	CreateMandate(ctx context.Context, m *workspace.Mandate) error
	GetMandate(ctx context.Context, id string) (workspace.Mandate, error)
	ListMandates(ctx context.Context, userID string, activeOnly bool) ([]workspace.Mandate, error)
}

// executionRunController — поверхность контроля Run (ECP §7.1–7.4,
// workspace/intervention.go): значение != "" — новые операции запрещены.
// Тип-ассерция: фейки без этой поверхности продолжают работать как раньше.
type executionRunController interface {
	InterventionRunControlState(ctx context.Context, runID string) (string, error)
}

// UnifiedExecutionOperation — контекст операции для проверки полномочий (§8.2).
type UnifiedExecutionOperation struct {
	UserID      string
	RunID       string
	AgentID     string
	TargetID    string // явная среда; пусто — среда текущего Run
	WorkspaceID string
	// Operation — единое имя операции (shell.exec, files.read, ...; §5.2).
	Operation string
	// Path — рабочий путь операции для ограничений путей (§6.2).
	Path string
}

// ExecutionAuthorization — результат авторизации операции.
type ExecutionAuthorization struct {
	MandateID string
	// Implicit — выдан implicit-мандат Run (нужен аудит выдачи).
	Implicit bool
	Verdict  workspace.MandateVerdict
}

// executionOperations — набор операций implicit-мандата Run: зонтик над
// разрешённым тиром инструментов рана встроенной (Native) среды. Явный
// мандат может быть уже́. Семейства канонических операций — executionops.go.
var executionOperations = []string{
	"shell.exec", "files.read", "files.write", "files.list", "files.delete", "files.rename",
	"process.terminate", "process.inspect", "artifact.transfer",
	"git.read", "network.request", "container.run", "container.compose",
}

// executionOperationForTool и канонический реестр операций — см. executionops.go
// (docs/uee-execution-control-fixes.md §2.3: классификация по фактическому
// воздействию; неизвестное действие — отказ, не files.write).

// implicitMandateID — детерминированный id мандата-зонтика Run (идемпотентность).
func implicitMandateID(runID string) string {
	return "mandate-imp-" + desktopExecSafeID(runID)
}

// authorizeExecutionOperation — авторизация операции через единый контур (§8.2):
//  1. контроль Run (ECP §7.1–7.4): приостановленный/остановленный Run не получает
//     новых операций — проверяется ДО создания запроса, без LLM (§2.2);
//  2. явный мандат Run (наиболее специфичный: с привязкой к Target) — используется;
//  3. если покрывающих явных мандатов Run нет — выдаётся implicit-зонтик над тиром
//     инструментов встроенного тира (sandbox-инструменты Run);
//  4. CheckMandate проверяет действительность, привязки, операцию и пути.
//
// Fail-closed: операция на Target, который не покрыт явными мандатами Run,
// отклоняется (implicit не подменяет пользовательские ограничения). Привязки
// мандата действуют только для его Target/Workspace (§5.4): мандат чужой среды
// не блокирует встроенный тир Run — одобрение доступа к внешней машине не
// отрезает агента от его собственной песочницы.
// store == nil — legacy-режим без поверхности мандатов (узкий фейк).
func authorizeExecutionOperation(
	ctx context.Context,
	store executionMandateStore,
	op UnifiedExecutionOperation,
) (ExecutionAuthorization, error) {
	if controller, ok := store.(executionRunController); ok && op.RunID != "" {
		state, ctrlErr := controller.InterventionRunControlState(ctx, op.RunID)
		if ctrlErr != nil {
			// Fail-closed (§17.5): состояние контроля неизвестно — не запускаем.
			return ExecutionAuthorization{Verdict: workspace.MandateVerdict{Outcome: workspace.MandateDeny, Reason: "run control state unavailable"}},
				fmt.Errorf("run control check failed: %w", ctrlErr)
		}
		if state != "" {
			return ExecutionAuthorization{Verdict: workspace.MandateVerdict{Outcome: workspace.MandateDeny, Reason: "run is " + state + " by an execution intervention"}},
				fmt.Errorf("access denied: run %s is %s by an execution intervention", op.RunID, state)
		}
	}
	if store == nil {
		return ExecutionAuthorization{
			Verdict: workspace.MandateVerdict{Outcome: workspace.MandateAllow, Reason: "no mandate store (legacy)"},
		}, nil
	}
	if op.UserID == "" || op.RunID == "" || op.Operation == "" {
		return ExecutionAuthorization{Verdict: workspace.MandateVerdict{Outcome: workspace.MandateDeny}},
			fmt.Errorf("mandate requires user, run and operation")
	}
	now := time.Now().UTC()

	// §2.1: факт наличия ЯВНОГО мандата Run определяется независимо от его
	// статуса (выборка всех статусов): отозванный/истёкший/отклонённый/
	// завершённый явный мандат никогда не заменяется implicit-зонтиком —
	// повторный доступ требует нового запроса и новой авторизации.
	mandates, err := store.ListMandates(ctx, op.UserID, false)
	if err != nil {
		return ExecutionAuthorization{Verdict: workspace.MandateVerdict{Outcome: workspace.MandateDeny}}, err
	}
	var chosen *workspace.Mandate
	hadExplicit := false
	hadUnrelated := false
	inactiveReason := ""
	for i := range mandates {
		m := mandates[i]
		if m.RunID != op.RunID || execMandateIsImplicit(m) {
			continue
		}
		// Привязки сверяются как в CheckMandate (§5.4): мандат, привязанный к
		// Target/Workspace, действует только для своей пары. Мандаты других сред
		// не основание для операции и не ограничение для встроенного тира Run
		// (sandbox-инструменты: op.TargetID пуст).
		if (m.TargetID != "" && m.TargetID != op.TargetID) ||
			(m.WorkspaceID != "" && m.WorkspaceID != op.WorkspaceID) {
			hadUnrelated = true
			continue
		}
		hadExplicit = true
		if m.Status != workspace.MandateStatusActive {
			if inactiveReason == "" {
				inactiveReason = "explicit mandate " + m.ID + " is " + m.Status
			}
			continue
		}
		chosen = &mandates[i]
		if m.TargetID != "" {
			break // более специфичный мандат
		}
	}
	if chosen == nil {
		reason := ""
		switch {
		case hadExplicit:
			// §2.1 п.2–3: у Run был покрывающий явный мандат — implicit не
			// подменяет его; попытка повторного доступа после отзыва фиксируется
			// в журнале безопасности (§2.1 п.7).
			reason = inactiveReason
			if reason == "" {
				reason = "run mandates do not cover this target or workspace"
			}
		case hadUnrelated && strings.TrimSpace(op.TargetID) != "":
			// Fail-closed (§8.2): у Run есть явные мандаты, но на другие Target —
			// implicit-зонтик на внешние среды не выдаётся, пользовательские
			// ограничения не подменяются.
			reason = "run mandates do not cover this target"
		}
		if reason != "" {
			execDenyAudit(ctx, store, op, reason)
			return ExecutionAuthorization{
				Verdict: workspace.MandateVerdict{Outcome: workspace.MandateDeny, Reason: reason},
			}, fmt.Errorf("access denied by mandate: %s; request a new mandate", reason)
		}
		// §2.1 п.4–5: implicit-мандат — только для встроенной (Native) среды
		// в рамках системной политики; Workstation/Server/VM требуют явного
		// пользовательского разрешения — зонтик его не подменяет.
		if err := execRequireNativeTarget(ctx, store, op.TargetID); err != nil {
			execDenyAudit(ctx, store, op, err.Error())
			return ExecutionAuthorization{Verdict: workspace.MandateVerdict{Outcome: workspace.MandateDeny, Reason: err.Error()}}, err
		}
		m, created, err := ensureImplicitMandate(ctx, store, op, now)
		if err != nil {
			return ExecutionAuthorization{Verdict: workspace.MandateVerdict{Outcome: workspace.MandateDeny}}, err
		}
		if m.Status != workspace.MandateStatusActive {
			// §2.1 п.6: старый implicit-мандат после отзыва не переиспользуется
			// и не перевыдаётся автоматически.
			reason := "implicit mandate of the run is " + m.Status
			execDenyAudit(ctx, store, op, reason)
			return ExecutionAuthorization{Verdict: workspace.MandateVerdict{Outcome: workspace.MandateDeny, Reason: reason}},
				fmt.Errorf("access denied by mandate: %s", reason)
		}
		chosen = &m
		verdict := workspace.CheckMandate(*chosen, mandateCheckFor(op, now))
		if verdict.Outcome != workspace.MandateDeny {
			// §3.2: бюджетные ограничения мандата — до фактического запуска.
			if reason := execBudgetCheckOperation(ctx, store, *chosen); reason != "" {
				execDenyAudit(ctx, store, op, reason)
				return ExecutionAuthorization{MandateID: chosen.ID, Verdict: workspace.MandateVerdict{Outcome: workspace.MandateDeny, Reason: reason}},
					fmt.Errorf("access denied: %s", reason)
			}
		}
		return ExecutionAuthorization{MandateID: chosen.ID, Implicit: created, Verdict: verdict}, nil
	}

	verdict := workspace.CheckMandate(*chosen, mandateCheckFor(op, now))
	if verdict.Outcome == workspace.MandateDeny {
		return ExecutionAuthorization{MandateID: chosen.ID, Verdict: verdict},
			fmt.Errorf("access denied by mandate: %s", verdict.Reason)
	}
	// §3.2: бюджетные ограничения мандата — до фактического запуска.
	if reason := execBudgetCheckOperation(ctx, store, *chosen); reason != "" {
		execDenyAudit(ctx, store, op, reason)
		return ExecutionAuthorization{MandateID: chosen.ID, Verdict: workspace.MandateVerdict{Outcome: workspace.MandateDeny, Reason: reason}},
			fmt.Errorf("access denied: %s", reason)
	}
	return ExecutionAuthorization{MandateID: chosen.ID, Verdict: verdict}, nil
}

func mandateCheckFor(op UnifiedExecutionOperation, now time.Time) workspace.MandateCheck {
	return workspace.MandateCheck{
		RunID:       op.RunID,
		TargetID:    op.TargetID,
		WorkspaceID: op.WorkspaceID,
		Operation:   op.Operation,
		Path:        op.Path,
		Now:         now,
	}
}

// executionMandateStoreOf — поверхность мандатов store/runtime (nil —
// legacy-режим без контура мандатов).
func executionMandateStoreOf(candidate any) executionMandateStore {
	store, _ := candidate.(executionMandateStore)
	return store
}

// ensureImplicitMandate — run-мандат-зонтик (§6.5): создаётся один раз на Run
// (детерминированный id, идемпотентная вставка), привязан к Run/Target/
// Workspace и не переиспользуется в другом Run. Без срока: граница — Run
// (срок действия у явных мандатов — §6.2). created=false при повторе.
func ensureImplicitMandate(
	ctx context.Context,
	store executionMandateStore,
	op UnifiedExecutionOperation,
	now time.Time,
) (workspace.Mandate, bool, error) {
	id := implicitMandateID(op.RunID)
	if existing, err := store.GetMandate(ctx, id); err == nil {
		return existing, false, nil
	}
	operations := make([]any, 0, len(executionOperations))
	for _, name := range executionOperations {
		operations = append(operations, name)
	}
	mandate := workspace.Mandate{
		ID:          id,
		UserID:      op.UserID,
		ScopeKind:   "run",
		ScopeID:     op.RunID,
		Subject:     op.AgentID,
		RunID:       op.RunID,
		TargetID:    op.TargetID,
		WorkspaceID: op.WorkspaceID,
		IssuedBy:    "system:implicit",
		Status:      workspace.MandateStatusActive,
		Limits: map[string]any{
			"allowed_operations": operations,
			"implicit":           true,
			"issued_at":          now.Format(time.RFC3339),
		},
	}
	if err := store.CreateMandate(ctx, &mandate); err != nil {
		// Коллизия параллельной выдачи — читаем созданное (идемпотентность).
		if existing, getErr := store.GetMandate(ctx, id); getErr == nil {
			return existing, false, nil
		}
		return workspace.Mandate{}, false, err
	}
	return mandate, true, nil
}

// notifyExecutionMandateRevoked — отзыв мандата прекращает связанные операции
// (§6.4 п.6): открытые tool request'ы закрывает CancelToolRequestsByMandate
// (workspace/desktopmandate.go), адаптерные сессии (§14.3) — реестр
// execution_remote.go. Вызывается путями отзыва мандата (HTTP-отзыв и HITL
// revoke_permission); для мандатов без сессий вызов пуст.
func notifyExecutionMandateRevoked(ctx context.Context, mandateID string) {
	executionSessionRegistry.closeByMandate(ctx, mandateID, "mandate_revoked")
}

// execMandateIsImplicit — системный мандат-зонтик Run (§6.5): не является
// пользовательским разрешением и не считается явным мандатом (§2.1).
func execMandateIsImplicit(m workspace.Mandate) bool {
	if m.IssuedBy == "system:implicit" || strings.HasPrefix(m.ID, "mandate-imp-") {
		return true
	}
	if m.Limits != nil {
		if flag, ok := m.Limits["implicit"].(bool); ok && flag {
			return true
		}
	}
	return false
}

// executionTargetLookup — поверхность реестра сред (тип Target для правила
// implicit-мандатов, §2.1). *workspace.Store удовлетворяет.
type executionTargetLookup interface {
	GetExecutionTarget(ctx context.Context, id string) (workspace.ExecutionTarget, error)
}

// execRequireNativeTarget — implicit-мандат допустим для встроенной (Native)
// среды, операции без явной среды (sandbox-тир рана) и СОБСТВЕННОЙ
// рабочей станции пользователя: её мост (desktop-connector) исполняет
// политикой самого узла (разрешённые каталоги, одобрение опасного), и тот же
// тир уже имеет local_shell — единая поверхность не должна быть строже
// собственного моста. Внешние среды (Server/VM/Container) требуют явного
// пользовательского разрешения — зонтик его не подменяет.
//
// Непригодная среда — быстрый отказ, а не ожидание. Раньше проверялся только
// тип цели, и отключённая/отозванная рабочая станция всё равно получала
// implicit-мандат: операция создавала tool request, который некому исполнять,
// и ход диалога висел до таймаута — курсор моргал, ответа не было.
func execRequireNativeTarget(ctx context.Context, store executionMandateStore, targetID string) error {
	if strings.TrimSpace(targetID) == "" {
		return nil // встроенная среда (sandbox-инструменты рана)
	}
	lookup, ok := store.(executionTargetLookup)
	if !ok {
		return fmt.Errorf("implicit mandate is denied for external target %s: explicit user mandate required — request one with execution.mandate.request (target registry unavailable)", targetID)
	}
	target, err := lookup.GetExecutionTarget(ctx, targetID)
	if err != nil {
		return fmt.Errorf("implicit mandate is denied for target %s: target cannot be resolved, explicit user mandate required — request one with execution.mandate.request (%v)", targetID, err)
	}
	// Непригодность среды — до выдачи мандата: отключённая или отозванная
	// цель не исполняет операции, и молчаливое разрешение обрекало ход на
	// ожидание несуществующего результата.
	if target.Revoked() {
		return fmt.Errorf("implicit mandate is denied for target %s: registration is revoked — reinstate it in the desktop or request an explicit mandate with execution.mandate.request", targetID)
	}
	if !target.Enabled {
		return fmt.Errorf("implicit mandate is denied for target %s: execution target is disabled — enable it in the desktop (Среды исполнения) or request an explicit mandate with execution.mandate.request", targetID)
	}
	switch target.Type {
	case workspace.TargetTypeNative:
		return nil
	case workspace.TargetTypeWorkstation:
		// Мост рабочей станции: операцию исполняет узел по своей локальной
		// политике — тот же тир, что у local_shell (единый контур
		// диспетчера и истории, без мандатного церемониала).
		return nil
	}
	return fmt.Errorf("implicit mandate is denied for %s target %s: explicit user mandate required — request one with execution.mandate.request (system policy covers only the native target)", target.Type, targetID)
}

// executionAccessAuditor — журнал безопасности (журнал доступа).
type executionAccessAuditor interface {
	RecordAccessAudit(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error
}

// execDenyAudit — попытка доступа без действующих полномочий фиксируется в
// журнале безопасности (§2.1 п.7). Событие operation.denied публикует
// вызывающая сторона; здесь — access-audit. Сбой аудита не меняет отказ.
func execDenyAudit(ctx context.Context, store executionMandateStore, op UnifiedExecutionOperation, reason string) {
	auditor, ok := store.(executionAccessAuditor)
	if !ok {
		return
	}
	_ = auditor.RecordAccessAudit(ctx, op.UserID, "execution.denied_after_mandate_end", "run", op.RunID, map[string]any{
		"operation":    op.Operation,
		"target_id":    op.TargetID,
		"workspace_id": op.WorkspaceID,
		"reason":       reason,
	})
}
