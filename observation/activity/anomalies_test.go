package activity

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/memory"
)

// Продюсер health.anomaly_detected (docs/agent-observability.md §8.3):
// первичное обнаружение → событие в журнале; повторный проход → без
// дубликата (детерминированный event_id, дедупликация журнала); затухание
// аномалии → маркер resolved, следующий эпизод → новое событие.

func anomalyEvents(t *testing.T, store *memory.Store, runID string) []observation.Event {
	t.Helper()
	found, err := store.ListObservations(context.Background(),
		observation.Filter{Project: "p1", Run: runID, Type: HealthAnomalyDetected})
	if err != nil {
		t.Fatalf("list anomaly events: %v", err)
	}
	return found
}

func TestEmitHealthAnomaliesPublishesDetectionOnce(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, "{}"),
		journalEvent("evt-2", "tool.started", base.Add(time.Second), `{"tool":"run_command","command":"npm test"}`),
		journalEvent("evt-3", "tool.started", base.Add(2*time.Second), `{"tool":"run_command","command":"npm test"}`),
		journalEvent("evt-4", "tool.started", base.Add(3*time.Second), `{"tool":"run_command","command":"npm test"}`),
	})
	store := memory.New()
	ctx := context.Background()

	// Первичное обнаружение: аномалия повторов попадает в журнал событием
	// health.anomaly_detected с данными §8.3.
	emitted, err := EmitHealthAnomalies(ctx, store, "p1", "run-1", events, base.Add(time.Minute))
	if err != nil {
		t.Fatalf("emit: %v", err)
	}
	if len(emitted) != 1 {
		t.Fatalf("emitted = %d, want 1: %+v", len(emitted), emitted)
	}
	item := emitted[0]
	if item.Type != HealthAnomalyDetected {
		t.Fatalf("type = %q, want %q", item.Type, HealthAnomalyDetected)
	}
	// Детерминированный event_id вида health-anomaly/<run>/<issue-key>.
	if !strings.HasPrefix(item.EventID, "health-anomaly/run-1/repeated_tool_calls/") {
		t.Fatalf("event_id = %q, want health-anomaly/run-1/repeated_tool_calls/…", item.EventID)
	}
	if dataMapString(item.Data, "run_id") != "run-1" || dataMapString(item.Data, "issue_key") == "" {
		t.Fatalf("data identity broken: %+v", item.Data)
	}
	if dataMapString(item.Data, "kind") != AnomalyRepeatedToolCalls {
		t.Fatalf("kind = %v", item.Data["kind"])
	}
	if dataMapString(item.Data, "detail") == "" {
		t.Fatalf("описание обязательно: %+v", item.Data)
	}
	evidence, _ := item.Data["evidence"].([]string)
	if len(evidence) != 3 {
		t.Fatalf("evidence = %v, want 3 события-основания", item.Data["evidence"])
	}

	// Повторный проход — событие уже в журнале, дубликатов нет.
	again, err := EmitHealthAnomalies(ctx, store, "p1", "run-1", events, base.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("emit again: %v", err)
	}
	if len(again) != 0 {
		t.Fatalf("повторный проход дописал %d событий: %+v", len(again), again)
	}
	if got := len(anomalyEvents(t, store, "run-1")); got != 1 {
		t.Fatalf("в журнале %d обнаружений, want 1", got)
	}

	// Событие проходит нормализатор как штатный тип протокола (§3.2) и
	// видно в пользовательской ленте.
	normalized := Normalize(item, 1)
	if normalized.Type != HealthAnomalyDetected || normalized.Visibility != VisibilityUser {
		t.Fatalf("normalized = %+v", normalized)
	}
	if err := normalized.Validate(); err != nil {
		t.Fatalf("нормализованное событие не проходит валидацию: %v", err)
	}
}

func TestEmitHealthAnomaliesDerivesVisibilityFromEvidence(t *testing.T) {
	// §14: производное событие не раскрывает restricted-основания читателям
	// без допуска — его видимость не шире самых узких доказательств.
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "run.started", base, "{}"),
		journalEvent("evt-2", "tool.completed", base.Add(time.Minute),
			`{"tool":"read_file","command":"cat a.ts","visibility":"restricted"}`),
	})
	if events[1].Visibility != VisibilityRestricted {
		t.Fatalf("сид сломан: visibility = %q", events[1].Visibility)
	}
	store := memory.New()
	emitted, err := EmitHealthAnomalies(context.Background(), store, "p1", "run-1", events, base.Add(7*time.Minute))
	if err != nil {
		t.Fatalf("emit: %v", err)
	}
	if len(emitted) != 1 {
		t.Fatalf("emitted = %d, want 1 (no_progress с якорем evt-2)", len(emitted))
	}
	if got := dataMapString(emitted[0].Data, "visibility"); got != string(VisibilityRestricted) {
		t.Fatalf("visibility производного события = %q, want restricted", got)
	}
	if got := Normalize(emitted[0], 1).Visibility; got != VisibilityRestricted {
		t.Fatalf("нормализованная видимость = %q, want restricted", got)
	}
}

func TestEmitHealthAnomaliesEpisodeLifecycle(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	runEvents := []observation.Event{
		journalEvent("evt-1", "run.started", base, "{}"),
		journalEvent("evt-2", "tool.completed", base.Add(time.Minute), `{"tool":"read_file","command":"cat a.ts"}`),
	}
	store := memory.New()
	ctx := context.Background()
	events := NormalizeAll(runEvents)

	// Стагнация дольше порога (§8.3 «отсутствие существенного прогресса»):
	// якорь эпизода — последнее событие прогресса (evt-2).
	emitted, err := EmitHealthAnomalies(ctx, store, "p1", "run-1", events, base.Add(7*time.Minute))
	if err != nil {
		t.Fatalf("emit: %v", err)
	}
	if len(emitted) != 1 {
		t.Fatalf("emitted = %d, want 1", len(emitted))
	}
	firstID := "health-anomaly/run-1/no_progress/evt-2"
	if emitted[0].EventID != firstID {
		t.Fatalf("event_id = %q, want %q", emitted[0].EventID, firstID)
	}
	if got := dataMapString(emitted[0].Data, "issue_key"); got != "no_progress/evt-2" {
		t.Fatalf("issue_key = %q", got)
	}

	// Повторный проход той же стагнации — без дубликата.
	again, err := EmitHealthAnomalies(ctx, store, "p1", "run-1", events, base.Add(8*time.Minute))
	if err != nil {
		t.Fatalf("emit again: %v", err)
	}
	if len(again) != 0 {
		t.Fatalf("повторный проход дописал %+v", again)
	}

	// Прогресс возобновился — аномалия затухает, фиксируется маркером
	// resolved (health.changed).
	progressed := NormalizeAll(append(runEvents,
		journalEvent("evt-3", "tool.completed", base.Add(9*time.Minute), `{"tool":"read_file","command":"cat b.ts"}`)))
	markers, err := EmitHealthAnomalies(ctx, store, "p1", "run-1", progressed, base.Add(9*time.Minute+30*time.Second))
	if err != nil {
		t.Fatalf("emit decay: %v", err)
	}
	if len(markers) != 1 || markers[0].Type != HealthChanged {
		t.Fatalf("decay markers = %+v, want 1 health.changed", markers)
	}
	if !dataMapBool(markers[0].Data, "resolved") || dataMapString(markers[0].Data, "issue_key") != "no_progress/evt-2" {
		t.Fatalf("маркер resolved сломан: %+v", markers[0].Data)
	}

	// Новый эпизод стагнации — якорь уже evt-3, событие создаётся новое.
	second, err := EmitHealthAnomalies(ctx, store, "p1", "run-1", progressed, base.Add(16*time.Minute))
	if err != nil {
		t.Fatalf("emit second episode: %v", err)
	}
	if len(second) != 1 || second[0].EventID != "health-anomaly/run-1/no_progress/evt-3" {
		t.Fatalf("второй эпизод = %+v, want health-anomaly/run-1/no_progress/evt-3", second)
	}
	// Журнал хранит оба обнаружения (по одному на эпизод) и один маркер.
	if got := len(anomalyEvents(t, store, "run-1")); got != 2 {
		t.Fatalf("в журнале %d обнаружений, want 2", got)
	}
	changed, err := store.ListObservations(ctx,
		observation.Filter{Project: "p1", Run: "run-1", Type: HealthChanged})
	if err != nil {
		t.Fatalf("list markers: %v", err)
	}
	if len(changed) != 1 {
		t.Fatalf("маркеров затухания %d, want 1", len(changed))
	}

	// Маркер закрывает счётчик открытых аномалий в снапшоте (§4.3): первый
	// эпизод закрыт, второй — открыт (журнал в хронологическом порядке).
	journal := []Event{
		events[0], events[1],
		Normalize(emitted[0], 3),
		progressed[2],
		Normalize(markers[0], 5),
		Normalize(second[0], 6),
	}
	snapshot := Fold(journal)
	if snapshot.Health.Warnings != 1 {
		t.Fatalf("warnings = %d, want 1 (открыта только вторая аномалия)", snapshot.Health.Warnings)
	}
}
