package activity

import (
	"testing"
	"time"

	"github.com/temporality-project/temporality/observation"
)

// Supervisor Integration (docs/agent-observability.md §17 «Этап 6»): поиск
// циклов, отклонение от плана, прогноз бюджета и рекомендации по вмешательству
// с доказательствами (§8.4).

func TestAnalyzeSupervisorFindsCallCycle(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := []observation.Event{
		journalEvent("evt-0", "run.started", base, "{}"),
	}
	seq := []string{"npm test", "cat a.ts", "npm test", "cat a.ts", "npm test", "cat a.ts"}
	for i, command := range seq {
		events = append(events, journalEvent("call-"+string(rune('a'+i)), "tool.started",
			base.Add(time.Duration(i+1)*time.Minute),
			`{"tool":"run_command","command":"`+command+`"}`))
	}
	report := AnalyzeSupervisor(NormalizeAll(events), base.Add(10*time.Minute))

	cycle := findKind(report, SupervisorCycle)
	if cycle == nil {
		t.Fatalf("findings = %+v, want наблюдение о цикле", report.Findings)
	}
	// Доказательства — события цикла (§8.4), рекомендация — §13.1.
	if len(cycle.Evidence) < 4 {
		t.Fatalf("evidence = %+v", cycle.Evidence)
	}
	if cycle.Recommendation != ActionStopOperation {
		t.Fatalf("recommendation = %q, want %q", cycle.Recommendation, ActionStopOperation)
	}
}

func TestAnalyzeSupervisorPlanDeviation(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, "{}"),
		journalEvent("evt-2", "plan.task.started", base.Add(time.Minute), `{"step_id":"s1","title":"Проверка"}`),
		journalEvent("evt-3", "plan.task.failed", base.Add(2*time.Minute), `{"step_id":"s1","error":"упал"}`),
		journalEvent("evt-4", "plan.updated", base.Add(3*time.Minute), `{"plan_id":"p1"}`),
	})

	report := AnalyzeSupervisor(events, base.Add(5*time.Minute))

	failed := findKind(report, SupervisorPlanDeviation)
	if failed == nil {
		t.Fatalf("findings = %+v, want отклонение от плана", report.Findings)
	}
	if failed.Recommendation != ActionRequestVerification {
		t.Fatalf("recommendation = %q, want %q", failed.Recommendation, ActionRequestVerification)
	}
	// Провал этапа и пересмотр плана — два наблюдения с разной серьёзностью.
	deviations := 0
	for _, finding := range report.Findings {
		if finding.Kind == SupervisorPlanDeviation {
			deviations++
		}
	}
	if deviations != 2 {
		t.Fatalf("findings = %+v, want 2 наблюдения об отклонении", report.Findings)
	}
}

func TestAnalyzeSupervisorBudgetForecast(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	// Темп: 50% за минуту — до исчерпания меньше 2 минут.
	fast := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, "{}"),
		journalEvent("evt-2", "budget.updated", base.Add(time.Minute), `{"used_pct":50}`),
		journalEvent("evt-3", "budget.updated", base.Add(2*time.Minute), `{"used_pct":95}`),
	})
	report := AnalyzeSupervisor(fast, base.Add(3*time.Minute))
	risk := findKind(report, SupervisorBudgetRisk)
	if risk == nil {
		t.Fatalf("findings = %+v, want прогноз исчерпания", report.Findings)
	}
	if risk.Recommendation != ActionRestrictMandate {
		t.Fatalf("recommendation = %q", risk.Recommendation)
	}
	if len(risk.Evidence) != 2 {
		t.Fatalf("evidence = %+v, want 2 точки тренда", risk.Evidence)
	}

	// Медленный темп прогноза не даёт: не всякий бюджет — риск.
	slow := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, "{}"),
		journalEvent("evt-2", "budget.updated", base.Add(time.Minute), `{"used_pct":10}`),
		journalEvent("evt-3", "budget.updated", base.Add(2*time.Minute), `{"used_pct":11}`),
	})
	if finding := findKind(AnalyzeSupervisor(slow, base.Add(3*time.Minute)), SupervisorBudgetRisk); finding != nil {
		t.Fatalf("finding = %+v, want nil для медленного темпа", finding)
	}

	// Превышение бюджета — критическое наблюдение с действием §13.1.
	exceeded := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, "{}"),
		journalEvent("evt-2", "budget.exceeded", base.Add(time.Minute), `{"limit":100}`),
	})
	critical := findKind(AnalyzeSupervisor(exceeded, base.Add(2*time.Minute)), SupervisorBudgetRisk)
	if critical == nil || critical.Severity != SeverityCritical || critical.Recommendation != ActionPauseRun {
		t.Fatalf("finding = %+v, want critical/pause_run", critical)
	}
}

func TestAnalyzeSupervisorLiftsHealthAnomalies(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, "{}"),
		journalEvent("evt-2", "tool.completed", base.Add(time.Minute), `{"tool":"read_file","command":"cat a.ts"}`),
		journalEvent("evt-3", "model.text_delta", base.Add(10*time.Minute), `{"text":"часть ответа"}`),
	})
	report := AnalyzeSupervisor(events, base.Add(11*time.Minute))

	// Отсутствие прогресса — аномалия §8.3 в разборе Supervisor с
	// рекомендацией; отсутствие токенов зависанием не считается.
	var finding *SupervisorFinding
	for i := range report.Findings {
		if report.Findings[i].Kind == AnomalyNoProgress {
			finding = &report.Findings[i]
			break
		}
	}
	if finding == nil {
		t.Fatalf("findings = %+v, want no_progress", report.Findings)
	}
	if finding.Recommendation != ActionRequestVerification {
		t.Fatalf("recommendation = %q", finding.Recommendation)
	}
}

func findKind(report SupervisorReport, kind string) *SupervisorFinding {
	for i := range report.Findings {
		if report.Findings[i].Kind == kind {
			return &report.Findings[i]
		}
	}
	return nil
}
