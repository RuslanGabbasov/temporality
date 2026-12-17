package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/memory"
)

// Activity UI endpoints (docs/agent-observability.md §12): эмиссия
// health.anomaly_detected (§8.3), сквозная нумерация страниц sequence
// (§3.1/§12.1) и серверный ACL по visibility (§14).

const runActivityTokens = "read-token-1234567890:alice:reader:p1;op-token-1234567890:op:operator:p1"

func runActivityTestServer(t *testing.T) (http.Handler, *memory.Store) {
	t.Helper()
	gate, err := controlplane.NewGate(runActivityTokens)
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}
	store := memory.New()
	return New(store, slog.New(slog.NewTextHandler(io.Discard, nil)), gate), store
}

func seedRunEvent(t *testing.T, store *memory.Store, eventID, eventType string, at time.Time, data map[string]any) {
	t.Helper()
	if data == nil {
		data = map[string]any{}
	}
	event := observation.Event{
		Schema: observation.Schema, EventID: eventID, OccurredAt: at, ReceivedAt: at,
		Source:  observation.Source{ID: "kernel", Integration: "kernel", Version: "1"},
		Context: observation.Context{Project: "p1", Run: "run-1"},
		Type:    eventType, Data: data,
	}
	if _, err := store.AppendObservation(context.Background(), event); err != nil {
		t.Fatalf("seed %s: %v", eventID, err)
	}
}

func runActivityGet(t *testing.T, handler http.Handler, token, path string) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return body
}

func TestRunHealthEmitsAnomalyEventsOnce(t *testing.T) {
	handler, store := runActivityTestServer(t)
	// Свежие метки: нехватка прогресса (§8.3) не должна срабатывать на живом
	// ране — в тесте проверяем именно аномалию повторных вызовов.
	base := time.Now().Add(-10 * time.Second)
	seedRunEvent(t, store, "evt-1", "run.started", base, nil)
	for i := 2; i <= 4; i++ {
		seedRunEvent(t, store, "evt-"+string(rune('0'+i)), "tool.started", base.Add(time.Duration(i)*time.Second),
			map[string]any{"tool": "run_command", "command": "npm test"})
	}

	// Первое чтение health — аномалия повторов публикуется в журнал.
	runActivityGet(t, handler, "read-token-1234567890", "/v1/observations/runs/health?project=p1&run=run-1")

	detected, err := store.ListObservations(context.Background(),
		observation.Filter{Project: "p1", Run: "run-1", Type: "health.anomaly_detected"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(detected) != 1 {
		t.Fatalf("обнаружений в журнале %d, want 1", len(detected))
	}
	if !strings.HasPrefix(detected[0].EventID, "health-anomaly/run-1/repeated_tool_calls/") {
		t.Fatalf("event_id = %q, want детерминированный health-anomaly/<run>/<issue-key>", detected[0].EventID)
	}

	// Повторное чтение — событие уже записано, дубликатов нет.
	body := runActivityGet(t, handler, "read-token-1234567890", "/v1/observations/runs/health?project=p1&run=run-1")
	if anomalies := body["anomalies"].([]any); len(anomalies) != 1 {
		t.Fatalf("anomalies = %v, want 1", anomalies)
	}
	detected, err = store.ListObservations(context.Background(),
		observation.Filter{Project: "p1", Run: "run-1", Type: "health.anomaly_detected"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(detected) != 1 {
		t.Fatalf("после повторного чтения обнаружений %d, want 1", len(detected))
	}
}

func TestRunActivityEventsContinuesSequenceAcrossPages(t *testing.T) {
	handler, store := runActivityTestServer(t)
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 3; i++ {
		seedRunEvent(t, store, "evt-"+string(rune('0'+i)), "tool.started", base.Add(time.Duration(i)*time.Second),
			map[string]any{"tool": "local_shell"})
	}

	first := runActivityGet(t, handler, "read-token-1234567890",
		"/v1/observations/runs/activity/events?project=p1&run=run-1&limit=2")
	firstEvents := first["events"].([]any)
	if len(firstEvents) != 2 {
		t.Fatalf("первая страница: %d событий", len(firstEvents))
	}
	if got := firstEvents[0].(map[string]any)["sequence"]; got != float64(1) {
		t.Fatalf("sequence[0] = %v, want 1", got)
	}
	if got := firstEvents[1].(map[string]any)["sequence"]; got != float64(2) {
		t.Fatalf("sequence[1] = %v, want 2", got)
	}
	cursor, _ := first["next_cursor"].(string)
	if cursor == "" {
		t.Fatalf("next_cursor обязателен для страницы: %v", first)
	}

	// Вторая страница нумеруется от after_sequence (§12.1) — без дублей.
	second := runActivityGet(t, handler, "read-token-1234567890",
		"/v1/observations/runs/activity/events?project=p1&run=run-1&limit=2&cursor="+cursor+"&after_sequence=2")
	secondEvents := second["events"].([]any)
	if len(secondEvents) != 1 {
		t.Fatalf("вторая страница: %d событий", len(secondEvents))
	}
	if got := secondEvents[0].(map[string]any)["sequence"]; got != float64(3) {
		t.Fatalf("sequence второй страницы = %v, want 3 (сквозная нумерация §3.1)", got)
	}
}

func TestRunActivityEventsHidesRestrictedWithoutPermission(t *testing.T) {
	handler, store := runActivityTestServer(t)
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	seedRunEvent(t, store, "evt-1", "tool.started", base, map[string]any{"tool": "local_shell"})
	seedRunEvent(t, store, "evt-2", "vendor.thing.happened", base.Add(time.Second),
		map[string]any{"visibility": "restricted", "detail": "секретные детали"})

	// Обычный читатель: restricted скрыто (как raw-данные, §14).
	reader := runActivityGet(t, handler, "read-token-1234567890",
		"/v1/observations/runs/activity/events?project=p1&run=run-1")
	if events := reader["events"].([]any); len(events) != 1 {
		t.Fatalf("reader events = %v, want только user-событие", events)
	}
	// Спецполномочия (роль operator+): видно всё.
	operator := runActivityGet(t, handler, "op-token-1234567890",
		"/v1/observations/runs/activity/events?project=p1&run=run-1")
	if events := operator["events"].([]any); len(events) != 2 {
		t.Fatalf("operator events = %d, want 2", len(events))
	}
	// Агрегаты считаются над тем же допуском: restricted-событие не
	// просачивается через снапшот читателя.
	snapshot := runActivityGet(t, handler, "read-token-1234567890",
		"/v1/observations/runs/activity?project=p1&run=run-1")
	if got := snapshot["version"]; got != float64(1) {
		t.Fatalf("snapshot version = %v, want 1 (только видимое событие)", got)
	}
}
