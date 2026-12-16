package main

// Тесты Execution Control Room (§8): агрегация состояния исполнений.
// Фейки — локальные (embedding execRoomStore): тесты дергают только те
// методы поверхности, которые реально использует коллектор.

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

type execRoomTestStore struct {
	execRoomStore
	alerts        []workspace.Alert
	alertsErr     error
	interventions []workspace.Intervention
	toolRequests  []workspace.DesktopToolRequest
	mandates      []workspace.Mandate
	humanRequests []workspace.HumanRequest
	controlState  map[string]string
}

func (s *execRoomTestStore) ListAlerts(_ context.Context, f workspace.AlertFilter) ([]workspace.Alert, error) {
	if s.alertsErr != nil {
		return nil, s.alertsErr
	}
	result := []workspace.Alert{}
	for _, alert := range s.alerts {
		if f.Status == "" || alert.Status == f.Status {
			result = append(result, alert)
		}
	}
	return result, nil
}

func (s *execRoomTestStore) ListInterventions(_ context.Context, _ workspace.InterventionFilter) ([]workspace.Intervention, error) {
	return s.interventions, nil
}

func (s *execRoomTestStore) ListToolRequests(_ context.Context, _ workspace.DesktopToolRequestFilter) ([]workspace.DesktopToolRequest, error) {
	return s.toolRequests, nil
}

func (s *execRoomTestStore) ListMandates(_ context.Context, _ string, _ bool) ([]workspace.Mandate, error) {
	return s.mandates, nil
}

func (s *execRoomTestStore) ListHumanRequests(_ context.Context, _, _, _ string, _ bool) ([]workspace.HumanRequest, error) {
	return s.humanRequests, nil
}

func (s *execRoomTestStore) InterventionRunControlState(_ context.Context, runID string) (string, error) {
	return s.controlState[runID], nil
}

// execRoomTestJournal — фейк журнала: события по run из таблицы + журнал
// вызовов для проверки «окно операций только у активных ранов».
type execRoomTestJournal struct {
	events map[string][]observation.Event
	calls  []url.Values
}

func (j *execRoomTestJournal) desktopJournalEvents(_ context.Context, query url.Values) []observation.Event {
	j.calls = append(j.calls, query)
	return j.events[query.Get("run")]
}

func execRoomEventRow(eventID, eventType string, at time.Time, runID string, data map[string]any) observation.Event {
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    eventID,
		OccurredAt: at,
		Source:     observation.Source{ID: "test", Integration: "test"},
		Context:    observation.Context{Run: runID},
		Type:       eventType,
		Data:       data,
	}
}

func TestExecRoomCollectCurrentOperation(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	journal := &execRoomTestJournal{events: map[string][]observation.Event{
		"run-1": {
			execRoomEventRow("e2", "operation.started", now.Add(-2*time.Minute), "run-1", map[string]any{
				"operation_id": "op-1", "operation": "shell.exec", "mandate_id": "man-1", "target_id": "tgt-1",
			}),
			execRoomEventRow("e1", "run.started", now.Add(-10*time.Minute), "run-1", map[string]any{"title": "Сборка"}),
		},
	}}
	store := &execRoomTestStore{controlState: map[string]string{}}
	runs := []desktopAgentRun{{RunID: "run-1", Title: "Сборка", Status: "running", StartedAt: now.Add(-10 * time.Minute).Format(time.RFC3339)}}

	response := execRoomCollect(context.Background(), store, journal, runs, now)

	if len(response.Runs) != 1 {
		t.Fatalf("runs = %d, want 1", len(response.Runs))
	}
	row := response.Runs[0]
	if row.CurrentOperation == nil || row.CurrentOperation.OperationID != "op-1" || row.CurrentOperation.Name != "shell.exec" {
		t.Fatalf("current_operation = %+v, want op-1 shell.exec", row.CurrentOperation)
	}
	if row.LastEvent == nil || row.LastEvent.Type != "operation.started" {
		t.Fatalf("last_event = %+v, want newest event", row.LastEvent)
	}
	if row.Correlation.MandateID != "man-1" || row.Correlation.TargetID != "tgt-1" {
		t.Fatalf("correlation = %+v, want mandate/target from events", row.Correlation)
	}
	if row.Attention != AttentionLevelNormal {
		t.Fatalf("attention = %q, want normal", row.Attention)
	}
	if response.AttentionCounts[AttentionLevelNormal] != 1 {
		t.Fatalf("attention_counts = %+v", response.AttentionCounts)
	}
}

func TestExecRoomCollectObservabilityLost(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	journal := &execRoomTestJournal{events: map[string][]observation.Event{
		"run-1": {
			execRoomEventRow("e1", "run.started", now.Add(-40*time.Minute), "run-1", map[string]any{"title": "Долгая работа"}),
		},
	}}
	store := &execRoomTestStore{controlState: map[string]string{}}
	runs := []desktopAgentRun{{RunID: "run-1", Title: "Долгая работа", Status: "running"}}

	response := execRoomCollect(context.Background(), store, journal, runs, now)

	row := response.Runs[0]
	if row.Attention != AttentionLevelUnknown {
		t.Fatalf("attention = %q, want unknown (тишина — не норма, §8.6)", row.Attention)
	}
	if len(row.AttentionReasons) == 0 || row.AttentionReasons[0] != "observability_lost" {
		t.Fatalf("attention_reasons = %+v, want observability_lost", row.AttentionReasons)
	}
}

func TestExecRoomCollectPausedNotStale(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	journal := &execRoomTestJournal{events: map[string][]observation.Event{
		"run-1": {execRoomEventRow("e1", "run.started", now.Add(-2*time.Hour), "run-1", map[string]any{"title": "Пауза"})},
	}}
	store := &execRoomTestStore{controlState: map[string]string{"run-1": "paused"}}
	runs := []desktopAgentRun{{RunID: "run-1", Title: "Пауза", Status: "running"}}

	response := execRoomCollect(context.Background(), store, journal, runs, now)

	row := response.Runs[0]
	if row.ControlState != "paused" {
		t.Fatalf("control_state = %q, want paused", row.ControlState)
	}
	if row.Attention != AttentionLevelNormal {
		t.Fatalf("attention = %q, want normal: паузa — наблюдаемое состояние, не потеря связи", row.Attention)
	}
}

func TestExecRoomCollectAlertAttention(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	journal := &execRoomTestJournal{events: map[string][]observation.Event{
		"run-1": {execRoomEventRow("e1", "run.started", now.Add(-time.Minute), "run-1", map[string]any{"title": "Работа"})},
	}}
	store := &execRoomTestStore{
		controlState: map[string]string{},
		alerts: []workspace.Alert{
			{ID: "a1", RuleID: "ecp.operation.denied", Severity: workspace.AlertSeverityCritical, Status: workspace.AlertStatusOpen, RunID: "run-1"},
		},
	}
	runs := []desktopAgentRun{{RunID: "run-1", Title: "Работа", Status: "running"}}

	response := execRoomCollect(context.Background(), store, journal, runs, now)

	row := response.Runs[0]
	if row.Attention != AttentionLevelCritical {
		t.Fatalf("attention = %q, want critical", row.Attention)
	}
	if row.OpenAlerts != 1 {
		t.Fatalf("open_alerts = %d, want 1", row.OpenAlerts)
	}
	if len(row.AttentionReasons) != 1 || row.AttentionReasons[0] != "ecp.operation.denied" {
		t.Fatalf("attention_reasons = %+v, want [ecp.operation.denied]", row.AttentionReasons)
	}
}

func TestExecRoomCollectHumanInterventionMandate(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	journal := &execRoomTestJournal{events: map[string][]observation.Event{
		"run-1": {execRoomEventRow("e1", "run.started", now.Add(-time.Minute), "run-1", map[string]any{"title": "Задача"})},
	}}
	store := &execRoomTestStore{
		controlState: map[string]string{},
		interventions: []workspace.Intervention{
			{ID: "i1", RunID: "run-1", Status: workspace.InterventionStatusCreated},
			{ID: "i2", RunID: "run-1", Status: workspace.InterventionStatusApplied},
		},
		humanRequests: []workspace.HumanRequest{{ID: "h1", RunID: "run-1"}},
		mandates:      []workspace.Mandate{{ID: "man-9", RunID: "run-1", TargetID: "tgt-9", WorkspaceID: "ws-9"}},
	}
	runs := []desktopAgentRun{{RunID: "run-1", Title: "Задача", Status: "running"}}

	response := execRoomCollect(context.Background(), store, journal, runs, now)

	row := response.Runs[0]
	if row.OpenInterventions != 1 {
		t.Fatalf("open_interventions = %d, want 1 (применённое не считается открытым)", row.OpenInterventions)
	}
	if !row.NeedsHuman {
		t.Fatal("needs_human = false, want true")
	}
	if row.Correlation.MandateID != "man-9" || row.Correlation.TargetID != "tgt-9" || row.Correlation.WorkspaceID != "ws-9" {
		t.Fatalf("correlation = %+v, want мандат-корреляция", row.Correlation)
	}
}

func TestExecRoomCollectTerminalRunSkipsOpsWindow(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	journal := &execRoomTestJournal{events: map[string][]observation.Event{
		"run-1": {execRoomEventRow("e1", "run.completed", now.Add(-time.Hour), "run-1", map[string]any{"status": "completed"})},
	}}
	store := &execRoomTestStore{controlState: map[string]string{}}
	runs := []desktopAgentRun{{RunID: "run-1", Title: "Готово", Status: "completed", CompletedAt: now.Add(-time.Hour).Format(time.RFC3339)}}

	response := execRoomCollect(context.Background(), store, journal, runs, now)

	row := response.Runs[0]
	if row.CurrentOperation != nil {
		t.Fatalf("current_operation = %+v, want nil у завершённого рана", row.CurrentOperation)
	}
	if row.Attention != AttentionLevelNormal {
		t.Fatalf("attention = %q, want normal у терминального рана", row.Attention)
	}
	opsWindowCalls := 0
	for _, call := range journal.calls {
		if call.Get("types") != "" {
			opsWindowCalls++
		}
	}
	if opsWindowCalls != 0 {
		t.Fatalf("окно операций запрошено %d раз для терминального рана, want 0", opsWindowCalls)
	}
}

func TestExecRoomCollectToolRequestFallback(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	journal := &execRoomTestJournal{events: map[string][]observation.Event{}}
	store := &execRoomTestStore{
		controlState: map[string]string{},
		toolRequests: []workspace.DesktopToolRequest{{
			RequestID: "req-1", OperationID: "op-7", RunID: "run-2", NodeID: "node-1",
			ToolID: "files", Arguments: []byte(`{"action":"read","path":"/etc/hosts"}`),
			CreatedAt: now.Add(-3 * time.Minute),
		}},
	}
	runs := []desktopAgentRun{{RunID: "run-2", Title: "Чтение", Status: "running", StartedAt: now.Add(-5 * time.Minute).Format(time.RFC3339)}}

	response := execRoomCollect(context.Background(), store, journal, runs, now)

	row := response.Runs[0]
	if row.CurrentOperation == nil || row.CurrentOperation.OperationID != "op-7" || row.CurrentOperation.Name != "files.read" {
		t.Fatalf("current_operation = %+v, want op-7 files.read из открытого tool-запроса", row.CurrentOperation)
	}
	if row.CurrentOperation.TargetID != workstationTargetID("node-1") {
		t.Fatalf("target = %q, want workstation-таргет узла", row.CurrentOperation.TargetID)
	}
}
