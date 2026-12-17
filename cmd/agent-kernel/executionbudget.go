package main

// Бюджетные ограничения мандата в runtime (docs/uee-execution-control-fixes.md §3).
//
// Принцип §3.1: ограничение, которое система принимает и показывает
// пользователю, либо исполняется, либо честно помечается как не
// поддерживаемое. Инвентаризация полей:
//
//	max_operations      — исполняется (число операций мандата, MandateUsage);
//	max_runtime_seconds — исполняется (накопленное время исполнения,
//	                      MandateUsage; дополнительно — таймаут одиночной
//	                      операции в execution_remote.go);
//	max_delegations     — исполняется при наследовании мандатов
//	                      (MandateLimitsViolations / checkMandateParent);
//	max_cost            — НЕ контролируется в runtime: только ограничение
//	                      наследования; при выдаче помечается
//	                      execBudgetUnsupportedNotes (§3.1 «не молча»);
//	max_tokens          — то же, что max_cost.
//
// Проверки (§3.2): до операции — здесь (authorizeExecutionOperation);
// при завершении — фактическое потребление растёт в MandateUsage, так что
// следующая операция упирается в лимит; при делегировании — ограничения ⊆
// наследуются. При превышении (§3.3): новые операции запрещаются, создаётся
// Alert, причина показывается пользователю; увеличить бюджет может только
// человек (Supervisor — нет, §3.3).

import (
	"context"
	"fmt"
	"time"

	"github.com/temporality-project/temporality/workspace"
)

// execBudgetRule — детерминированное правило алерта превышения бюджета (§3.3).
const execBudgetRule = "ecp.mandate.budget_exceeded"

// executionBudgetStore — поверхность учёта бюджета и алертов; *workspace.Store.
type executionBudgetStore interface {
	MandateUsage(ctx context.Context, mandateID string) (workspace.MandateUsage, error)
	UpsertAlert(ctx context.Context, a *workspace.Alert) (workspace.Alert, bool, error)
}

// execBudgetNumber — числовое значение лимита из Limits (JSON-числа).
func execBudgetNumber(value any) float64 {
	switch number := value.(type) {
	case float64:
		return number
	case float32:
		return float64(number)
	case int:
		return float64(number)
	case int64:
		return float64(number)
	}
	return 0
}

// execBudgetExceeded — проверка бюджетных ограничений мандата перед операцией
// (§3.2–3.4). Пустая строка — бюджет не превышен. При превышении создаётся
// Alert (дедуп по мандату) и возвращается понятная причина отказа.
func execBudgetExceeded(ctx context.Context, store executionBudgetStore, mandate workspace.Mandate) string {
	usage, err := store.MandateUsage(ctx, mandate.ID)
	if err != nil {
		// Учёт недоступен — проверка невозможна; авторизация уже пройдена,
		// честно продолжаем (лог уровня мандата — у вызывающей стороны).
		return ""
	}
	reason := ""
	if maxOps := execBudgetNumber(mandate.Limits["max_operations"]); maxOps > 0 && float64(usage.Operations) >= maxOps {
		reason = fmt.Sprintf("mandate budget exceeded: max_operations=%d reached (%d operations performed)",
			int(maxOps), usage.Operations)
	} else if maxRuntime := execBudgetNumber(mandate.Limits["max_runtime_seconds"]); maxRuntime > 0 && usage.RuntimeSeconds >= maxRuntime {
		reason = fmt.Sprintf("mandate budget exceeded: max_runtime_seconds=%ds reached (%.0fs executed)",
			int(maxRuntime), usage.RuntimeSeconds)
	}
	if reason == "" {
		return ""
	}
	now := time.Now().UTC()
	_, _, _ = store.UpsertAlert(ctx, &workspace.Alert{
		ID:                "alert-" + shortID(),
		RuleID:            execBudgetRule,
		Source:            "rule",
		Severity:          workspace.AlertSeverityAttention,
		Title:             "Mandate budget exceeded",
		Detail:            reason,
		Basis:             workspace.AlertBasisConfirmed,
		Confidence:        0.95,
		Impact:            "new operations under this mandate are denied until the budget is raised or a new mandate is issued",
		RecommendedAction: "review the mandate limits or issue a new mandate",
		Status:            workspace.AlertStatusOpen,
		DedupKey:          execBudgetRule + ":" + mandate.ID,
		RunID:             mandate.RunID,
		TargetID:          mandate.TargetID,
		WorkspaceID:       mandate.WorkspaceID,
		MandateID:         mandate.ID,
		Occurrences:       1,
		FirstSeenAt:       now,
		LastSeenAt:        now,
		EvidenceRefs:      []string{},
	})
	return reason
}

// execBudgetCheckOperation — бюджетный контроль поверх произвольного store
// диспетчера: без поверхности учёта (фейки) проверка пропускается —
// авторизация уже пройдена.
func execBudgetCheckOperation(ctx context.Context, store executionMandateStore, mandate workspace.Mandate) string {
	budgetStore, ok := store.(executionBudgetStore)
	if !ok {
		return ""
	}
	return execBudgetExceeded(ctx, budgetStore, mandate)
}

// execBudgetUnsupportedNotes — честные пометки ограничений, которые система
// принимает, но не исполняет в runtime (§3.1 «не должны молча приниматься
// как действующие»): карточка запроса и событие mandate.requested несут их
// явно.
func execBudgetUnsupportedNotes(limits map[string]any) []string {
	notes := []string{}
	for _, key := range []string{"max_cost", "max_tokens"} {
		if _, ok := limits[key]; ok {
			notes = append(notes, key+": not enforced at runtime — inheritance constraint only (§3.1)")
		}
	}
	return notes
}
