package activity

import (
	"sort"
	"time"
)

// Supervisor Integration (docs/agent-observability.md §17 «Этап 6»): анализ
// поведения запуска — поиск циклов, оценка отклонения от плана, прогноз
// исчерпания бюджета и рекомендации по вмешательству (§13.1). Наблюдения —
// только фактические, каждое с доказательствами (§8.4); вымысел за факт не
// выдаётся (§18.2).

// Виды наблюдений Supervisor.
const (
	SupervisorCycle         = "cycle"
	SupervisorPlanDeviation = "plan_deviation"
	SupervisorBudgetRisk    = "budget_risk"
)

// Уровни серьёзности наблюдения.
const (
	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

// Рекомендуемые управляющие действия (§13.1): словарь совпадает с
// Intervention Execution Control Plane — действия исполняются там,
// Activity UI управление сам не реализует (§13.1).
const (
	ActionPauseRun            = "pause_run"
	ActionStopRun             = "stop_run"
	ActionStopOperation       = "stop_operation"
	ActionClarify             = "clarification"
	ActionRequestVerification = "request_explanation"
	ActionRestrictMandate     = "restrict_mandate"
)

// SupervisorFinding — наблюдение Supervisor с доказательствами и
// рекомендацией по вмешательству (§17 «Рекомендации по вмешательству»).
type SupervisorFinding struct {
	Kind           string    `json:"kind"`
	Severity       string    `json:"severity"`
	Label          string    `json:"label,omitempty"`
	Detail         string    `json:"detail,omitempty"`
	Evidence       []string  `json:"evidence"`
	At             time.Time `json:"at"`
	Recommendation string    `json:"recommendation,omitempty"`
	Reason         string    `json:"reason,omitempty"`
}

// SupervisorReport — разбор поведения запуска (§17 «Анализ поведения»).
type SupervisorReport struct {
	RunID    string              `json:"run_id"`
	Findings []SupervisorFinding `json:"findings"`
}

// cycleMaxLength — максимальная длина искомого цикла вызовов.
const cycleMaxLength = 4

// AnalyzeSupervisor разбирает поведение запуска (§17): чистая функция над
// журналом, now — явный детерминированный ориентир прогнозов.
func AnalyzeSupervisor(events []Event, now time.Time) SupervisorReport {
	report := SupervisorReport{RunID: "", Findings: []SupervisorFinding{}}
	for _, event := range events {
		if event.RunID != "" {
			report.RunID = event.RunID
		}
	}
	report.Findings = append(report.Findings, detectCycles(events)...)
	report.Findings = append(report.Findings, detectPlanDeviation(events)...)
	report.Findings = append(report.Findings, detectBudgetRisk(events, now)...)
	report.Findings = append(report.Findings, liftHealthAnomalies(events, now)...)

	// Серьёзные сверху, затем по времени (устойчивый порядок §4.1).
	rank := map[string]int{SeverityCritical: 0, SeverityWarning: 1, SeverityInfo: 2}
	sort.SliceStable(report.Findings, func(i, k int) bool {
		if rank[report.Findings[i].Severity] != rank[report.Findings[k].Severity] {
			return rank[report.Findings[i].Severity] < rank[report.Findings[k].Severity]
		}
		return report.Findings[i].At.After(report.Findings[k].At)
	})
	return report
}

// detectCycles — «поиск циклов» (§17): хвост последовательности вызовов
// инструментов, повторяющийся циклом длиной 2..cycleMaxLength (одинаковые
// подряд вызовы — уже аномалия §8.3, циклом считается повторяющаяся
// последовательность разных вызовов).
func detectCycles(events []Event) []SupervisorFinding {
	type call struct {
		fingerprint string
		eventID     string
		at          time.Time
	}
	calls := []call{}
	for _, event := range events {
		if event.Type != ToolStarted {
			continue
		}
		fingerprint := callFingerprint(event)
		if fingerprint == "" {
			continue
		}
		calls = append(calls, call{fingerprint: fingerprint, eventID: event.EventID, at: event.Timestamp})
	}
	findings := []SupervisorFinding{}
	n := len(calls)
	for length := 2; length <= cycleMaxLength && length*2 <= n; length++ {
		// Цикл виден, если хвост последовательности повторяет блок дважды.
		ok := true
		for i := 0; i < length; i++ {
			if calls[n-2*length+i].fingerprint != calls[n-length+i].fingerprint {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		// Повторяющиеся одинаковые вызовы (k=1) — не цикл, а повтор (§8.3).
		distinct := map[string]bool{}
		for i := 0; i < length; i++ {
			distinct[calls[n-length+i].fingerprint] = true
		}
		if len(distinct) < 2 {
			continue
		}
		evidence := []string{}
		for i := n - 2*length; i < n; i++ {
			evidence = append(evidence, calls[i].eventID)
		}
		findings = append(findings, SupervisorFinding{
			Kind:           SupervisorCycle,
			Severity:       SeverityWarning,
			Detail:         calls[n-1].fingerprint,
			Evidence:       evidence,
			At:             calls[n-1].at,
			Recommendation: ActionStopOperation,
			Reason:         "повторяющийся цикл одинаковых вызовов — вероятна зацикленная ветка",
		})
		break // одного цикла достаточно — наблюдение не должно плодиться
	}
	return findings
}

// detectPlanDeviation — «оценка отклонения от плана» (§17): проваленные и
// пропущенные этапы, перезапуск завершённого этапа, репланирование после
// старта работ.
func detectPlanDeviation(events []Event) []SupervisorFinding {
	findings := []SupervisorFinding{}
	failed := []string{}
	failedAt := time.Time{}
	replanned := []string{}
	replannedAt := time.Time{}
	seen := map[string]bool{}
	started := map[string]bool{}
	firstStepAt := time.Time{}

	for _, event := range events {
		switch event.Type {
		case PlanStepStarted:
			id := stepID(event)
			if started[id] && seen[id] {
				// Этап перезапущен после завершения — переделка.
				replanned = append(replanned, event.EventID)
				replannedAt = event.Timestamp
			}
			started[id] = true
			if firstStepAt.IsZero() {
				firstStepAt = event.Timestamp
			}
		case PlanStepCompleted, PlanStepSkipped:
			seen[stepID(event)] = true
		case PlanStepFailed:
			seen[stepID(event)] = true
			failed = append(failed, event.EventID)
			failedAt = event.Timestamp
		case PlanUpdated:
			if !firstStepAt.IsZero() {
				replanned = append(replanned, event.EventID)
				replannedAt = event.Timestamp
			}
		}
	}
	if len(failed) > 0 {
		findings = append(findings, SupervisorFinding{
			Kind:           SupervisorPlanDeviation,
			Severity:       SeverityWarning,
			Detail:         "провал этапов плана",
			Evidence:       failed,
			At:             failedAt,
			Recommendation: ActionRequestVerification,
			Reason:         "этапы плана завершились ошибкой — требуется дополнительная проверка",
		})
	}
	if len(replanned) > 0 {
		findings = append(findings, SupervisorFinding{
			Kind:     SupervisorPlanDeviation,
			Severity: SeverityInfo,
			Detail:   "план пересмотрен после старта работ",
			Evidence: replanned,
			At:       replannedAt,
		})
	}
	return findings
}

// detectBudgetRisk — «прогнозирование исчерпания бюджета» (§17): линейная
// экстраполяция по точкам budget.updated; превышение — критическое
// наблюдение. Прогноз честно помечается как оценка по прошлым точкам.
func detectBudgetRisk(events []Event, now time.Time) []SupervisorFinding {
	findings := []SupervisorFinding{}
	type point struct {
		pct float64
		at  time.Time
		id  string
	}
	points := []point{}
	exceeded := []string{}
	exceededAt := time.Time{}
	for _, event := range events {
		switch event.Type {
		case BudgetUpdated, BudgetWarning:
			if pct := firstFloat(event.Data, "used_pct", "used_percent", "percent"); pct > 0 {
				points = append(points, point{pct: pct, at: event.Timestamp, id: event.EventID})
			}
		case BudgetExceeded:
			exceeded = append(exceeded, event.EventID)
			exceededAt = event.Timestamp
		}
	}
	if len(exceeded) > 0 {
		findings = append(findings, SupervisorFinding{
			Kind:           SupervisorBudgetRisk,
			Severity:       SeverityCritical,
			Detail:         "бюджет превышен",
			Evidence:       exceeded,
			At:             exceededAt,
			Recommendation: ActionPauseRun,
			Reason:         "бюджет исчерпан — выполнение стоит приостановить",
		})
	}
	// Прогноз по двум последним точкам тренда.
	if len(points) >= 2 {
		prev, last := points[len(points)-2], points[len(points)-1]
		span := last.at.Sub(prev.at).Seconds()
		if span <= 0 || last.pct <= prev.pct || last.pct >= 100 {
			return findings
		}
		rate := (last.pct - prev.pct) / span // процентов в секунду
		secondsToFull := (100 - last.pct) / rate
		if secondsToFull > 600 {
			return findings
		}
		findings = append(findings, SupervisorFinding{
			Kind:           SupervisorBudgetRisk,
			Severity:       SeverityWarning,
			Detail:         "бюджет близок к исчерпанию",
			Evidence:       []string{prev.id, last.id},
			At:             last.at,
			Recommendation: ActionRestrictMandate,
			Reason:         "по текущему темпу бюджет исчерпается менее чем за 10 минут (оценка по прошлым точкам)",
		})
	}
	return findings
}

// liftHealthAnomalies — аномалии §8.3 входят в разбор Supervisor с
// рекомендациями по вмешательству (§17 «Обнаружение аномалий»).
func liftHealthAnomalies(events []Event, now time.Time) []SupervisorFinding {
	health := ComputeHealth(events, now)
	findings := []SupervisorFinding{}
	for _, anomaly := range health.Anomalies {
		finding := SupervisorFinding{
			Kind:     anomaly.Kind,
			Severity: SeverityWarning,
			Label:    anomaly.Label,
			Evidence: anomaly.Evidence,
			At:       anomaly.At,
		}
		switch anomaly.Kind {
		case AnomalyNoProgress:
			finding.Detail = "нет существенного прогресса"
			finding.Recommendation = ActionRequestVerification
			finding.Reason = "прогресса нет дольше порога — стоит проверить, не зависло ли выполнение"
		case AnomalyRepeatedToolCalls:
			finding.Detail = "многократные одинаковые вызовы"
			finding.Recommendation = ActionRequestVerification
			finding.Reason = "одинаковые вызовы повторяются — результат каждого стоит проверить"
		default:
			finding.Detail = "аномалия исполнения"
		}
		findings = append(findings, finding)
	}
	return findings
}
