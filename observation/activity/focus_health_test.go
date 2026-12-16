package activity

import (
	"testing"
	"time"

	"github.com/temporality-project/temporality/observation"
)

// Focus Map и Execution Health (docs/agent-observability.md §7–§8):
// ресурсы с историей обращений, метрики здоровья, статусы §8.1 и аномалии
// §8.3 (повторы вызовов, отсутствие прогресса) с доказательствами §8.4.

func TestBuildFocusMapTracksResourcesAndHistory(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "tool.started", base,
			`{"tool":"read_file","operation_id":"op-1","targets":[{"type":"file","id":"src/auth.ts","operation":"read","status":"running"}]}`),
		journalEvent("evt-2", "tool.completed", base.Add(time.Minute),
			`{"tool":"apply_patch","operation_id":"op-2","targets":[{"type":"file","id":"src/auth.ts","operation":"update","status":"completed"}]}`),
		journalEvent("evt-3", "tool.started", base.Add(2*time.Minute),
			`{"tool":"read_file","operation_id":"op-3","targets":[{"type":"file","id":"docs/spec.md","operation":"read","status":"running"}]}`),
	})

	focus := BuildFocusMap(events)

	if len(focus.Targets) != 2 {
		t.Fatalf("targets = %d, want 2: %+v", len(focus.Targets), focus.Targets)
	}
	// Свежие обращения вперёд: docs/spec.md последним.
	if focus.Targets[0].Target.ID != "docs/spec.md" {
		t.Fatalf("first target = %q, want docs/spec.md", focus.Targets[0].Target.ID)
	}
	auth := focus.Targets[1]
	if !auth.Modified {
		t.Fatal("src/auth.ts изменён (update) — должен быть помечен")
	}
	if focus.Targets[0].Modified {
		t.Fatal("docs/spec.md только читался — изменений нет")
	}
	if len(auth.Operations) != 2 || auth.Operations[0].EventID != "evt-1" || auth.Operations[1].Operation != "update" {
		t.Fatalf("history = %+v", auth.Operations)
	}
	// Последнее состояние объекта — из последнего события.
	if auth.Target.Status != "completed" || auth.Target.Operation != "update" {
		t.Fatalf("target state = %+v", auth.Target)
	}
}

func TestBuildFocusMapCapsHistory(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := []observation.Event{}
	for i := 0; i < focusHistoryLimit+5; i++ {
		events = append(events, journalEvent("evt-"+string(rune('a'+i%26))+"-"+time.Duration(i).String(), "tool.started",
			base.Add(time.Duration(i)*time.Second),
			`{"tool":"read_file","operation_id":"op-1","targets":[{"type":"file","id":"a.ts","operation":"read"}]}`))
	}
	focus := BuildFocusMap(NormalizeAll(events))
	if len(focus.Targets) != 1 {
		t.Fatalf("targets = %+v", focus.Targets)
	}
	if len(focus.Targets[0].Operations) != focusHistoryLimit {
		t.Fatalf("history = %d, want %d", len(focus.Targets[0].Operations), focusHistoryLimit)
	}
}

func TestComputeHealthStatusesAndMetrics(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, `{"title":"Тесты"}`),
		journalEvent("evt-2", "tool.failed", base.Add(time.Minute),
			`{"tool":"run_command","command":"npm test","error":"exit code 1"}`),
		journalEvent("evt-3", "tool.completed", base.Add(2*time.Minute),
			`{"tool":"run_command","command":"npm test","total_tokens":120}`),
		journalEvent("evt-4", "artifact.validated", base.Add(3*time.Minute), `{"artifact_id":"art-1"}`),
		journalEvent("evt-5", "human.input_required", base.Add(4*time.Minute), `{"question":"Какой версией?"}`),
	})

	health := ComputeHealth(events, base.Add(5*time.Minute))

	// Ожидание человека различается (§18.4): статус — waiting_human.
	if health.Status != HealthWaitingHuman {
		t.Fatalf("status = %q, want %q", health.Status, HealthWaitingHuman)
	}
	metrics := health.Metrics
	if metrics.Errors != 1 {
		t.Fatalf("errors = %d, want 1", metrics.Errors)
	}
	// Повторное успешное выполнение той же операции закрыло проблему (§8.4).
	if metrics.UnresolvedIssues != 0 {
		t.Fatalf("unresolved = %d, want 0: %+v", metrics.UnresolvedIssues, health.Issues)
	}
	if !health.Issues[0].Resolved || health.Issues[0].EventID != "evt-2" {
		t.Fatalf("issue = %+v, want resolved evt-2", health.Issues[0])
	}
	if metrics.ValidationsPassed != 1 {
		t.Fatalf("validations = %d, want 1", metrics.ValidationsPassed)
	}
	if metrics.HumanRequests != 1 {
		t.Fatalf("human_requests = %d, want 1", metrics.HumanRequests)
	}
	if metrics.Tokens != 120 {
		t.Fatalf("tokens = %d, want 120", metrics.Tokens)
	}
	if metrics.ElapsedMs != (5 * time.Minute).Milliseconds() {
		t.Fatalf("elapsed = %d", metrics.ElapsedMs)
	}
	if metrics.SinceProgressMs != (2 * time.Minute).Milliseconds() {
		t.Fatalf("since_progress = %d, want последний факт (evt-4) за 2 минуты до now", metrics.SinceProgressMs)
	}
}

func TestComputeHealthNoProgressAnomaly(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	// Агент «думает»: токены текут, фактов прогресса нет (§8.3: отсутствие
	// токенов не доказательство зависания, но и токены — не прогресс).
	events := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, "{}"),
		journalEvent("evt-2", "tool.completed", base.Add(time.Minute), `{"tool":"read_file","command":"cat a.ts"}`),
		journalEvent("evt-3", "model.text_delta", base.Add(10*time.Minute), `{"text":"часть ответа"}`),
	})

	health := ComputeHealth(events, base.Add(11*time.Minute))

	if len(health.Anomalies) != 1 || health.Anomalies[0].Kind != AnomalyNoProgress {
		t.Fatalf("anomalies = %+v, want [no_progress]", health.Anomalies)
	}
	if len(health.Anomalies[0].Evidence) != 1 || health.Anomalies[0].Evidence[0] != "evt-2" {
		t.Fatalf("evidence = %+v, want [evt-2]", health.Anomalies[0].Evidence)
	}

	// Завершившийся ран не «зависает»: аномалия не выдаётся.
	done := append(events, NormalizeAll([]observation.Event{
		journalEvent("evt-4", "run.completed", base.Add(12*time.Minute), "{}"),
	})...)
	health = ComputeHealth(done, base.Add(20*time.Minute))
	for _, anomaly := range health.Anomalies {
		if anomaly.Kind == AnomalyNoProgress {
			t.Fatalf("terminal run must not report no_progress: %+v", health.Anomalies)
		}
	}
	if health.Status != HealthCompleted {
		t.Fatalf("status = %q, want completed", health.Status)
	}
}

func TestComputeHealthRepeatedCallsAndBlocked(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, "{}"),
		journalEvent("evt-2", "tool.started", base.Add(time.Second), `{"tool":"run_command","command":"npm test"}`),
		journalEvent("evt-3", "tool.failed", base.Add(2*time.Second), `{"tool":"run_command","command":"npm test","error":"exit code 1"}`),
		journalEvent("evt-4", "tool.started", base.Add(3*time.Second), `{"tool":"run_command","command":"npm test"}`),
		journalEvent("evt-5", "tool.failed", base.Add(4*time.Second), `{"tool":"run_command","command":"npm test","error":"exit code 1"}`),
		journalEvent("evt-6", "tool.started", base.Add(5*time.Second), `{"tool":"run_command","command":"npm test"}`),
		journalEvent("evt-7", "tool.failed", base.Add(6*time.Second), `{"tool":"run_command","command":"npm test","error":"exit code 1"}`),
	})

	health := ComputeHealth(events, base.Add(7*time.Second))

	// Многократный провал одного и того же теста — аномалия повторов (§8.3),
	// ошибки инструментов видны (§18.4).
	repeated := 0
	for _, anomaly := range health.Anomalies {
		if anomaly.Kind == AnomalyRepeatedToolCalls {
			repeated++
			if len(anomaly.Evidence) != 3 {
				t.Fatalf("evidence = %+v, want 3 вызова", anomaly.Evidence)
			}
		}
	}
	if repeated != 1 {
		t.Fatalf("anomalies = %+v, want 1 repeated_tool_calls", health.Anomalies)
	}
	if health.Metrics.Errors != 3 {
		t.Fatalf("errors = %d, want 3", health.Metrics.Errors)
	}
	if health.Status != HealthDegraded {
		t.Fatalf("status = %q, want degraded", health.Status)
	}

	// Отказ полномочий — blocked (§8.1) до следующего успешного шага.
	blocked := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, "{}"),
		journalEvent("evt-2", "tool.blocked", base.Add(time.Second), `{"tool":"local_shell","error":"command_not_allowed"}`),
	})
	if got := ComputeHealth(blocked, base.Add(2*time.Second)).Status; got != HealthBlocked {
		t.Fatalf("status = %q, want blocked", got)
	}
}

func TestComputeHealthFailedStatusHasEvidence(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, "{}"),
		journalEvent("evt-2", "run.failed", base.Add(time.Minute), `{"error":"panic"}`),
	})
	health := ComputeHealth(events, base.Add(2*time.Minute))
	if health.Status != HealthFailed {
		t.Fatalf("status = %q, want failed", health.Status)
	}
	if len(health.Issues) != 1 || health.Issues[0].EventID != "evt-2" || health.Issues[0].Detail != "panic" {
		t.Fatalf("issues = %+v, want подтверждённая проблема evt-2", health.Issues)
	}
}
