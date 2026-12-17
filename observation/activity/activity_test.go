package activity

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/temporality-project/temporality/observation"
)

func journalEvent(eventID, eventType string, at time.Time, data string) observation.Event {
	var raw map[string]any
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		panic(err)
	}
	return observation.Event{
		Schema:     "temporality.event/1",
		EventID:    eventID,
		OccurredAt: at,
		Source:     observation.Source{ID: "temporality-agent-kernel", Integration: "temporality-agent-kernel", Version: "1"},
		Context:    observation.Context{Run: "run-1", Task: "task-1", Actor: observation.Actor{ID: "agent-001", Type: "agent"}},
		Type:       eventType,
		Data:       raw,
	}
}

func TestNormalizeMapsJournalEventToProtocol(t *testing.T) {
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	event := Normalize(journalEvent("evt_123", "tool.started", at, `{"tool":"local_shell","operation_id":"op-1","targets":[{"type":"file","id":"src/auth/refresh.ts","operation":"read","status":"running"}]}`), 7)

	if err := event.Validate(); err != nil {
		t.Fatalf("normalized event must validate: %v", err)
	}
	if event.EventID != "evt_123" || event.RunID != "run-1" || event.Sequence != 7 {
		t.Fatalf("identity mapping broken: %+v", event)
	}
	if event.Source != "tool_runtime" {
		t.Fatalf("tool event source = %q, want tool_runtime", event.Source)
	}
	if event.Visibility != VisibilityUser {
		t.Fatalf("visibility = %q, want user", event.Visibility)
	}
	if event.AgentID != "agent-001" {
		t.Fatalf("agent = %q", event.AgentID)
	}
	if len(event.Targets) != 1 || event.Targets[0].ID != "src/auth/refresh.ts" {
		t.Fatalf("targets not extracted: %+v", event.Targets)
	}
}

func TestNormalizeSynthesizesToolTargetAndAliases(t *testing.T) {
	at := time.Now().UTC()
	completed := Normalize(journalEvent("evt-2", "tool.completed", at, `{"tool":"local_shell","operation_id":"op-1"}`), 2)
	if len(completed.Targets) != 1 || completed.Targets[0].Operation != OpExecute || completed.Targets[0].Status != StatusCompleted {
		t.Fatalf("tool target synthesis broken: %+v", completed.Targets)
	}

	aliased := Normalize(journalEvent("evt-3", "human.requested", at, `{"question":"?"}`), 3)
	if aliased.Type != HumanInputRequired {
		t.Fatalf("alias broken: %q", aliased.Type)
	}
	if aliased.Source != "hitl" {
		t.Fatalf("hitl source = %q", aliased.Source)
	}

	noise := Normalize(journalEvent("evt-4", "storage.snapshot", at, `{}`), 4)
	if noise.Visibility != VisibilityInternal {
		t.Fatalf("ops noise must be internal, got %q", noise.Visibility)
	}

	unknown := Normalize(journalEvent("evt-5", "vendor.thing.happened", at, `{}`), 5)
	if unknown.Type != "vendor.thing.happened" {
		t.Fatalf("unknown types must pass through the open vocabulary, got %q", unknown.Type)
	}
}

func TestNormalizeExtractsActivity(t *testing.T) {
	at := time.Now().UTC()
	event := Normalize(journalEvent("evt-6", "activity.started", at, `{"activity":{"id":"act_1","category":"research","label":"Изучаю структуру авторизации","status":"running"}}`), 1)
	if event.Activity == nil || event.Activity.Category != CategoryResearch || event.Activity.Label != "Изучаю структуру авторизации" {
		t.Fatalf("activity not extracted: %+v", event.Activity)
	}
}

func TestFoldBuildsSnapshotFromJournal(t *testing.T) {
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	minute := func(step int) time.Time { return at.Add(time.Duration(step) * time.Minute) }
	events := NormalizeAll([]observation.Event{
		journalEvent("e1", "run.started", minute(0), `{"title":"…"}`),
		journalEvent("e2", "plan.created", minute(1), `{"step_id":"s1"}`),
		journalEvent("e3", "plan.step.started", minute(2), `{"step_id":"s1"}`),
		journalEvent("e4", "plan.step.started", minute(3), `{"step_id":"s2"}`),
		journalEvent("e5", "plan.step.completed", minute(4), `{"step_id":"s1"}`),
		journalEvent("e6", "human.requested", minute(5), `{"request_id":"req-1"}`),
		journalEvent("e7", "artifact.created", minute(6), `{"artifact_id":"art-1"}`),
		journalEvent("e8", "activity.started", minute(7), `{"activity":{"id":"act-1","category":"analysis","label":"Проверяю варианты исправления","status":"running"}}`),
		journalEvent("e9", "tool.started", minute(8), `{"tool":"local_shell","operation_id":"op-9"}`),
		journalEvent("e10", "health.anomaly_detected", minute(9), `{}`),
	})

	snapshot := Fold(events)
	if snapshot.RunID != "run-1" || snapshot.Version != 10 {
		t.Fatalf("identity/version broken: %+v", snapshot)
	}
	if snapshot.Status != RunStatusRunning {
		t.Fatalf("status = %q, want running", snapshot.Status)
	}
	if snapshot.StartedAt == nil || !snapshot.StartedAt.Equal(at) {
		t.Fatalf("started_at broken: %v", snapshot.StartedAt)
	}
	if snapshot.CurrentActivity == nil || snapshot.CurrentActivity.Label != "Проверяю варианты исправления" {
		t.Fatalf("current activity broken: %+v", snapshot.CurrentActivity)
	}
	// Процент — только при известных этапах плана (§4.3).
	if snapshot.Progress.TotalSteps != 2 || snapshot.Progress.CompletedSteps != 1 {
		t.Fatalf("progress broken: %+v", snapshot.Progress)
	}
	if snapshot.Progress.Percentage == nil || *snapshot.Progress.Percentage != 50 {
		t.Fatalf("percentage broken: %+v", snapshot.Progress.Percentage)
	}
	if snapshot.Health.Status != HealthDegraded || snapshot.Health.Warnings != 1 {
		t.Fatalf("health broken: %+v", snapshot.Health)
	}
	if len(snapshot.PendingHumanActions) != 1 || snapshot.PendingHumanActions[0] != "req-1" {
		t.Fatalf("pending human actions broken: %+v", snapshot.PendingHumanActions)
	}
	if len(snapshot.Artifacts) != 1 || snapshot.Artifacts[0] != "art-1" {
		t.Fatalf("artifacts broken: %+v", snapshot.Artifacts)
	}
	if len(snapshot.ActiveAgents) != 1 || snapshot.ActiveAgents[0] != "agent-001" {
		t.Fatalf("active agents broken: %+v", snapshot.ActiveAgents)
	}
	if len(snapshot.ActiveTargets) != 1 || snapshot.ActiveTargets[0].ID != "local_shell" {
		t.Fatalf("active targets broken: %+v", snapshot.ActiveTargets)
	}
}

func TestFoldWithoutPlanHasNoPercentage(t *testing.T) {
	at := time.Now().UTC()
	events := NormalizeAll([]observation.Event{
		journalEvent("e1", "run.started", at, `{}`),
		journalEvent("e2", "tool.completed", at, `{"tool":"local_shell","operation_id":"op-1"}`),
	})
	snapshot := Fold(events)
	if snapshot.Progress.Percentage != nil {
		t.Fatalf("без плана процент недопустим: %+v", snapshot.Progress)
	}
	if snapshot.Status != RunStatusRunning {
		t.Fatalf("status = %q", snapshot.Status)
	}
}

func TestFoldResolvesLifecycleAndHumanActions(t *testing.T) {
	at := time.Now().UTC()
	events := NormalizeAll([]observation.Event{
		journalEvent("e1", "run.started", at, `{}`),
		journalEvent("e2", "human.requested", at, `{"request_id":"req-1"}`),
		journalEvent("e3", "human.answered", at, `{"request_id":"req-1"}`),
		journalEvent("e4", "activity.started", at, `{"activity":{"id":"a1","category":"execution","label":"Пишу правку","status":"running"}}`),
		journalEvent("e5", "activity.completed", at, `{"activity":{"id":"a1","status":"completed"}}`),
		journalEvent("e6", "run.completed", at, `{}`),
	})
	snapshot := Fold(events)
	if snapshot.Status != RunStatusCompleted {
		t.Fatalf("status = %q, want completed", snapshot.Status)
	}
	if len(snapshot.PendingHumanActions) != 0 {
		t.Fatalf("answered request must not stay pending: %+v", snapshot.PendingHumanActions)
	}
	if snapshot.CurrentActivity != nil {
		t.Fatalf("completed activity must close: %+v", snapshot.CurrentActivity)
	}
}

func TestFoldHealthCountersAssignNotAccumulate(t *testing.T) {
	// Повторные переоценки одного и того же состояния (health.changed с теми
	// же issues/warnings) не должны накапливать счётчики — иначе возможен
	// дрейф. Отсутствующее поле счётчик не трогает.
	at := time.Now().UTC()
	events := NormalizeAll([]observation.Event{
		journalEvent("h1", "health.changed", at, `{"status":"degraded","issues":2,"warnings":1}`),
		journalEvent("h2", "health.changed", at.Add(time.Minute), `{"status":"degraded","issues":2,"warnings":1}`),
		journalEvent("h3", "health.changed", at.Add(2*time.Minute), `{"status":"degraded","issues":1}`),
	})
	snapshot := Fold(events)
	if snapshot.Health.Issues != 1 {
		t.Fatalf("issues = %d, want 1 (последняя переоценка): %+v", snapshot.Health.Issues, snapshot.Health)
	}
	if snapshot.Health.Warnings != 1 {
		t.Fatalf("warnings = %d, want 1 (поле не переоценивалось): %+v", snapshot.Health.Warnings, snapshot.Health)
	}
}

func TestFoldDeduplicatesAnomaliesByIssueKey(t *testing.T) {
	// Одна неразрешённая аномалия — одно предупреждение: повторные
	// обнаружения того же issue_key счётчик не двигают, маркер resolved
	// его снимает, новый эпизод считается заново.
	at := time.Now().UTC()
	events := NormalizeAll([]observation.Event{
		journalEvent("a1", "health.anomaly_detected", at, `{"issue_key":"no_progress/evt-2"}`),
		journalEvent("a2", "health.anomaly_detected", at.Add(time.Minute), `{"issue_key":"no_progress/evt-2"}`),
		journalEvent("r1", "health.changed", at.Add(2*time.Minute), `{"issue_key":"no_progress/evt-2","resolved":true}`),
		journalEvent("a3", "health.anomaly_detected", at.Add(3*time.Minute), `{"issue_key":"no_progress/evt-3"}`),
	})
	snapshot := Fold(events)
	if snapshot.Health.Warnings != 1 {
		t.Fatalf("warnings = %d, want 1 (открыта только no_progress/evt-3): %+v", snapshot.Health.Warnings, snapshot.Health)
	}
	if snapshot.Health.Status != HealthDegraded {
		t.Fatalf("status = %q, want degraded", snapshot.Health.Status)
	}
}
