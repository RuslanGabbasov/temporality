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

func (e executionAuthorizer) AuthorizeExecution(ctx context.Context, op agent.ExecutionOp) (string, error) {
	// Единая история операции (§4.5): запрос → решение → (факт запуска и
	// результат фиксируются исполнителем). Операции без явного operation_id
	// получают производный идентификатор (конструкция детерминирована).
	at := time.Now().UTC()
	opCtx := execstream.OperationContext{
		Name:        op.Operation,
		RunID:       op.RunID,
		TargetID:    op.TargetID,
		WorkspaceID: op.WorkspaceID,
		Actor:       execstream.Actor{Type: "agent", ID: op.AgentID},
		User:        op.Actor,
	}
	detail := map[string]any{"path": op.Path}
	emitExecutionEvent(ctx, nil, execstream.OperationRequested(at, opCtx, detail))
	auth, err := authorizeExecutionOperation(ctx, e.store, UnifiedExecutionOperation{
		UserID:      op.Actor,
		RunID:       op.RunID,
		AgentID:     op.AgentID,
		TargetID:    op.TargetID,
		WorkspaceID: op.WorkspaceID,
		Operation:   op.Operation,
		Path:        op.Path,
	})
	if err != nil {
		emitExecutionEvent(ctx, nil, execstream.OperationDenied(at, opCtx, err.Error(), detail))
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
// разрешённым тиром инструментов рана. Явный мандат может быть уже.
var executionOperations = []string{
	"shell.exec", "files.read", "files.write", "files.list",
	"process.terminate", "artifact.transfer",
}

// executionOperationForTool переводит канонический tool_id локального
// исполнения в имя единой операции (§5.5 совместимость с существующими
// инструментами; неизвестный tool_id остаётся собой — узкий мандат решает).
func executionOperationForTool(toolID string, arguments map[string]any) string {
	switch toolID {
	case "files":
		action, _ := arguments["action"].(string)
		switch action {
		case "read":
			return "files.read"
		case "list":
			return "files.list"
		default:
			return "files.write"
		}
	case "shell", "docker", "docker_compose", "http":
		// Легаси docker/compose/http — команды/запросы через исполнение.
		return "shell.exec"
	default:
		return toolID
	}
}

// implicitMandateID — детерминированный id мандата-зонтика Run (идемпотентность).
func implicitMandateID(runID string) string {
	return "mandate-imp-" + desktopExecSafeID(runID)
}

// authorizeExecutionOperation — авторизация операции через единый контур (§8.2):
//  1. контроль Run (ECP §7.1–7.4): приостановленный/остановленный Run не получает
//     новых операций — проверяется ДО создания запроса, без LLM (§2.2);
//  2. явный мандат Run (наиболее специфичный: с привязкой к Target) — используется;
//  3. если явных мандатов Run нет — выдаётся implicit-зонтик над тиром инструментов;
//  4. CheckMandate проверяет действительность, привязки, операцию и пути.
//
// Fail-closed: при наличии явных мандатов Run, не покрывающих Target/Workspace,
// операция отклоняется (implicit не подменяет пользовательские ограничения).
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

	mandates, err := store.ListMandates(ctx, op.UserID, true)
	if err != nil {
		return ExecutionAuthorization{Verdict: workspace.MandateVerdict{Outcome: workspace.MandateDeny}}, err
	}
	var chosen *workspace.Mandate
	runScoped := false
	for i := range mandates {
		m := mandates[i]
		if m.RunID != op.RunID {
			continue
		}
		runScoped = true
		if m.TargetID != "" && op.TargetID != "" && m.TargetID != op.TargetID {
			continue
		}
		if m.WorkspaceID != "" && op.WorkspaceID != "" && m.WorkspaceID != op.WorkspaceID {
			continue
		}
		chosen = &mandates[i]
		if m.TargetID != "" {
			break // более специфичный мандат
		}
	}
	if chosen == nil {
		if runScoped {
			// Явные мандаты Run есть, но не покрывают эту среду: implicit-зонтик
			// не подменяет пользовательские ограничения (fail-closed, §8.2).
			return ExecutionAuthorization{
				Verdict: workspace.MandateVerdict{Outcome: workspace.MandateDeny, Reason: "run mandates do not cover this target"},
			}, fmt.Errorf("access denied by mandate: run mandates do not cover this target")
		}
		m, created, err := ensureImplicitMandate(ctx, store, op, now)
		if err != nil {
			return ExecutionAuthorization{Verdict: workspace.MandateVerdict{Outcome: workspace.MandateDeny}}, err
		}
		chosen = &m
		verdict := workspace.CheckMandate(*chosen, mandateCheckFor(op, now))
		return ExecutionAuthorization{MandateID: chosen.ID, Implicit: created, Verdict: verdict}, nil
	}

	verdict := workspace.CheckMandate(*chosen, mandateCheckFor(op, now))
	if verdict.Outcome == workspace.MandateDeny {
		return ExecutionAuthorization{MandateID: chosen.ID, Verdict: verdict},
			fmt.Errorf("access denied by mandate: %s", verdict.Reason)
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
