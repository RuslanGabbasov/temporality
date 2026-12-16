package activity

import (
	"sort"
	"time"
)

// Execution Health (docs/agent-observability.md §8): объективное состояние
// выполнения — статусы §8.1, метрики §8.2, аномалии §8.3. Уверенность в
// процентах не показывается (§8.4): вместо неё — доказательства, результаты
// проверок и число нерешённых вопросов.

// Виды аномалий (§8.3): обнаружение развивается итерациями, первые две
// (повторы и отсутствие прогресса) — в MVP Этапа 4.
const (
	AnomalyRepeatedToolCalls = "repeated_tool_calls"
	AnomalyNoProgress        = "no_progress"
)

// noProgressThreshold — порог «отсутствия существенного прогресса» (§8.3):
// нехватка LLM-токенов НЕ считается зависанием — значимым считается факт
// runtime (инструмент, этап плана, артефакт), а не текст модели.
const noProgressThreshold = 5 * time.Minute

// repeatedCallThreshold — сколько одинаковых вызовов инструмента считать
// аномалией «повторяющиеся одинаковые вызовы» (§8.3).
const repeatedCallThreshold = 3

// HealthIssue — неразрешённая или закрытая проблема с доказательством
// (§8.4 «наличие доказательств»).
type HealthIssue struct {
	EventID  string `json:"event_id"`
	Type     string `json:"type"`
	Detail   string `json:"detail,omitempty"`
	Resolved bool   `json:"resolved"`
}

// HealthAnomaly — обнаруженная аномалия исполнения (§8.3).
type HealthAnomaly struct {
	Kind     string    `json:"kind"`
	Label    string    `json:"label,omitempty"`
	Evidence []string  `json:"evidence"`
	At       time.Time `json:"at"`
}

// HealthMetrics — минимальный набор метрик (§8.2).
type HealthMetrics struct {
	ElapsedMs         int64   `json:"elapsed_ms"`
	SinceProgressMs   int64   `json:"since_progress_ms"`
	Errors            int     `json:"errors"`
	Retries           int     `json:"retries"`
	ValidationsPassed int     `json:"validations_passed"`
	UnresolvedIssues  int     `json:"unresolved_issues"`
	ActiveAgents      int     `json:"active_agents"`
	PendingSubtasks   int     `json:"pending_subtasks"`
	Tokens            int64   `json:"tokens"`
	CostUsd           float64 `json:"cost_usd"`
	BudgetUsedPct     float64 `json:"budget_used_pct"`
	HumanRequests     int     `json:"human_requests"`
}

// ExecutionHealth — состояние выполнения запуска (§8).
type ExecutionHealth struct {
	RunID     string          `json:"run_id"`
	Status    string          `json:"status"`
	Metrics   HealthMetrics   `json:"metrics"`
	Issues    []HealthIssue   `json:"issues"`
	Anomalies []HealthAnomaly `json:"anomalies"`
}

// isMeaningfulProgress — событие существенного прогресса (§8.3): факт
// runtime меняет состояние, текст модели — нет (отсутствие токенов не
// доказательство зависания).
func isMeaningfulProgress(event Event) bool {
	switch event.Type {
	case RunStarted, RunUpdated, RunResumed, RunCompleted, RunFailed, RunCancelled,
		"turn.completed", ToolCompleted, ToolFailed, ProcessCompleted, ProcessFailed,
		PlanStepStarted, PlanStepCompleted, PlanStepFailed, PlanStepSkipped,
		ArtifactCreated, ArtifactUpdated, ArtifactDeleted, ArtifactValidated,
		FindingCreated, FindingUpdated, HypothesisConfirmed, HypothesisRejected,
		NodeCompleted, NodeFailed,
		HumanInputReceived, HumanApproved, HumanRejected, HumanIntervention:
		return true
	}
	return false
}

// firstString — первое непустое строковое поле data (имена полей разных
// источников расходятся).
func firstString(data []byte, keys ...string) string {
	for _, key := range keys {
		if value := dataString(data, key); value != "" {
			return value
		}
	}
	return ""
}

// firstFloat — первый ненулевой числовой показатель data.
func firstFloat(data []byte, keys ...string) float64 {
	for _, key := range keys {
		if value := dataFloat(data, key); value != 0 {
			return value
		}
	}
	return 0
}

// callFingerprint — отпечаток одинакового вызова инструмента (§8.3
// «повторяющихся одинаковых вызовов»): инструмент + его аргументы.
func callFingerprint(event Event) string {
	tool := dataString(event.Data, "tool")
	if tool == "" {
		return ""
	}
	return tool + "|" + dataString(event.Data, "command") + "|" +
		dataString(event.Data, "arguments") + "|" + dataString(event.Data, "query") + "|" +
		dataString(event.Data, "url")
}

// ComputeHealth сворачивает события в Execution Health (§8): чистая функция,
// now передаётся явно (детерминированность и тестируемость).
func ComputeHealth(events []Event, now time.Time) ExecutionHealth {
	health := ExecutionHealth{
		RunID:     "",
		Status:    HealthHealthy,
		Issues:    []HealthIssue{},
		Anomalies: []HealthAnomaly{},
	}
	metrics := HealthMetrics{}
	callCounts := map[string][]string{} // отпечаток → event_id вызовов
	toolFails := map[string]HealthIssue{}
	lastMeaningful := time.Time{}
	lastMeaningfulID := ""
	startedAt := time.Time{}
	pending := 0
	validations := 0
	budgetPct := 0.0

	for _, event := range events {
		if event.Visibility == VisibilityDebug {
			continue
		}
		health.RunID = event.RunID
		if startedAt.IsZero() && event.Type == RunStarted {
			startedAt = event.Timestamp
		}
		if isMeaningfulProgress(event) {
			lastMeaningful = event.Timestamp
			lastMeaningfulID = event.EventID
		}
		switch event.Type {
		case ToolFailed, ProcessFailed, NodeFailed, ActivityFailed, RunFailed:
			metrics.Errors++
			detail := firstString(event.Data, "error", "error_type", "reason")
			issue := HealthIssue{EventID: event.EventID, Type: event.Type, Detail: detail}
			health.Issues = append(health.Issues, issue)
			toolFails[callFingerprint(event)] = issue
		case ToolCompleted, ProcessCompleted:
			// Успешное повторение той же операции закрывает проблему (§8.4:
			// проверяемое утверждение — у проблемы есть решение).
			if issue, ok := toolFails[callFingerprint(event)]; ok && !issue.Resolved {
				for i := range health.Issues {
					if health.Issues[i].EventID == issue.EventID {
						health.Issues[i].Resolved = true
					}
				}
				delete(toolFails, callFingerprint(event))
			}
		case ToolStarted:
			fingerprint := callFingerprint(event)
			if fingerprint != "" {
				callCounts[fingerprint] = append(callCounts[fingerprint], event.EventID)
			}
		case PlanStepStarted:
			pending++
		case PlanStepCompleted, PlanStepFailed, PlanStepSkipped:
			if pending > 0 {
				pending--
			}
		case ArtifactValidated:
			validations++
		case HumanInputRequired, HumanApprovalRequired:
			metrics.HumanRequests++
		case BudgetUpdated, BudgetWarning, BudgetExceeded:
			if value := firstFloat(event.Data, "used_pct", "used_percent", "percent"); value > budgetPct {
				budgetPct = value
			}
		}
		if added := firstFloat(event.Data, "total_tokens"); added > 0 {
			metrics.Tokens += int64(added)
		} else {
			metrics.Tokens += int64(firstFloat(event.Data, "input_tokens") + firstFloat(event.Data, "output_tokens"))
		}
		metrics.CostUsd += dataFloat(event.Data, "cost_usd")
	}

	// Метрики прогресса и времени (§8.2).
	if !startedAt.IsZero() {
		metrics.ElapsedMs = maxDurationMs(now.Sub(startedAt))
	}
	if !lastMeaningful.IsZero() {
		metrics.SinceProgressMs = maxDurationMs(now.Sub(lastMeaningful))
	} else {
		metrics.SinceProgressMs = metrics.ElapsedMs
	}
	metrics.PendingSubtasks = pending
	metrics.ValidationsPassed = validations
	metrics.BudgetUsedPct = budgetPct
	for _, issue := range health.Issues {
		if !issue.Resolved {
			metrics.UnresolvedIssues++
		}
	}
	snapshot := Fold(events)
	metrics.ActiveAgents = len(snapshot.ActiveAgents)

	// Аномалии (§8.3): повторы одинаковых вызовов и отсутствие прогресса.
	for fingerprint, ids := range callCounts {
		if len(ids) < repeatedCallThreshold {
			continue
		}
		sort.Strings(ids)
		health.Anomalies = append(health.Anomalies, HealthAnomaly{
			Kind:     AnomalyRepeatedToolCalls,
			Label:    fingerprint,
			Evidence: ids,
			At:       lastMeaningful,
		})
	}
	sort.SliceStable(health.Anomalies, func(i, k int) bool {
		return health.Anomalies[i].Label < health.Anomalies[k].Label
	})
	// Отсутствие прогресса — только для ещё живого запуска: завершившийся
	// ран не «зависает». Текст модели прогрессом не считается (§8.3).
	running := true
	for _, event := range events {
		switch event.Type {
		case RunCompleted, RunFailed, RunCancelled:
			running = false
		}
	}
	if running && !lastMeaningful.IsZero() && now.Sub(lastMeaningful) > noProgressThreshold {
		health.Anomalies = append(health.Anomalies, HealthAnomaly{
			Kind:     AnomalyNoProgress,
			Evidence: []string{lastMeaningfulID},
			At:       now,
		})
	}

	health.Status = healthStatus(events, snapshot, metrics, running)
	health.Metrics = metrics
	return health
}

// healthStatus — статус выполнения (§8.1): терминалы, ожидание человека,
// блокировка полномочий, деградация от ошибок/аномалий.
func healthStatus(events []Event, snapshot Snapshot, metrics HealthMetrics, running bool) string {
	if !running {
		for _, event := range events {
			if event.Type == RunFailed {
				return HealthFailed
			}
		}
		// Отменённый запуск тоже завершён: здоровью следить больше не за чем.
		return HealthCompleted
	}
	if len(snapshot.PendingHumanActions) > 0 {
		return HealthWaitingHuman
	}
	blocked := false
	for _, event := range events {
		switch event.Type {
		case ToolBlocked:
			blocked = true
		case ToolStarted, ToolCompleted:
			blocked = false
		}
	}
	if blocked {
		return HealthBlocked
	}
	if metrics.Errors > 0 {
		return HealthDegraded
	}
	return HealthHealthy
}

// ToolBlocked — журнал фиксирует отказ полномочий («попытки выхода за
// пределы полномочий», §8.3) отдельным событием.
const ToolBlocked = "tool.blocked"

func maxDurationMs(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return d.Milliseconds()
}
