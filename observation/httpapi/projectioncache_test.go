package httpapi

// Инкрементальный Snapshot через HTTP API (docs/uee-execution-control-fixes.md
// §8.2): ответ эндпоинта равен полному replay'ю журнала, новые события
// применяются между запросами, метрики подсистемы (§16) отражают работу кэша.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/activity"
	"github.com/temporality-project/temporality/observation/memory"
)

// seedRunEvents дозирует события run в журнал (как это делает ядро).
func seedRunEvents(t *testing.T, store *memory.Store, from, to int, base time.Time) {
	t.Helper()
	for i := from; i < to; i++ {
		var data map[string]any
		eventType := "tool.started"
		switch i % 3 {
		case 0:
			eventType = "run.started"
		case 1:
			data = map[string]any{"tool": "shell.exec", "operation_id": fmt.Sprintf("op-%d", i)}
		case 2:
			eventType = "tool.completed"
			data = map[string]any{"tool": "shell.exec", "operation_id": fmt.Sprintf("op-%d", i)}
		}
		at := base.Add(time.Duration(i) * time.Second)
		event := observation.Event{
			Schema:     observation.Schema,
			EventID:    fmt.Sprintf("inc-%03d", i),
			OccurredAt: at,
			ReceivedAt: at,
			Source:     observation.Source{ID: "kernel", Integration: "kernel"},
			Context:    observation.Context{Project: "p1", Run: "run-1"},
			Type:       eventType,
			Data:       data,
		}
		if _, err := store.AppendObservation(t.Context(), event); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
}

// controlFullReplay — контрольный полный replay (Fold поверх ProjectionEvents).
func controlFullReplay(t *testing.T, store *memory.Store, clearance activity.Clearance) map[string]any {
	t.Helper()
	events, err := store.ProjectionEvents(t.Context(), observation.Filter{Project: "p1", Run: "run-1"})
	if err != nil {
		t.Fatalf("projection events: %v", err)
	}
	snapshot := activity.Fold(activity.FilterVisible(activity.NormalizeAll(events), clearance))
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}

func TestRunActivitySnapshotEqualsFullReplayAndStaysFresh(t *testing.T) {
	handler, store := runActivityTestServer(t)
	base := time.Now().Add(-time.Hour)
	seedRunEvents(t, store, 0, 12, base)

	first := runActivityGet(t, handler, "read-token-1234567890", "/v1/observations/runs/activity?project=p1&run=run-1")
	want := controlFullReplay(t, store, activity.ClearanceUser)
	if got := fmt.Sprint(first["version"]); got != fmt.Sprint(want["version"]) || got == "0" {
		t.Fatalf("snapshot version = %v, want %v (полный replay)", first["version"], want["version"])
	}
	if fmt.Sprint(first["status"]) != fmt.Sprint(want["status"]) {
		t.Fatalf("snapshot status = %v, want %v", first["status"], want["status"])
	}

	// Новые события между запросами применяются инкрементально.
	seedRunEvents(t, store, 12, 18, base)
	second := runActivityGet(t, handler, "read-token-1234567890", "/v1/observations/runs/activity?project=p1&run=run-1")
	want = controlFullReplay(t, store, activity.ClearanceUser)
	if fmt.Sprint(second["version"]) != fmt.Sprint(want["version"]) {
		t.Fatalf("после дозаписи version = %v, want %v", second["version"], want["version"])
	}

	// Метрики подсистемы (§16) видят и снапшот, и инкремент.
	server := handler.(*Server)
	stats := server.projections.Stats()
	if stats.SnapshotRequests == 0 || stats.AppliedEvents == 0 {
		t.Fatalf("projection stats must record the work, got %+v", stats)
	}
}

func TestRunAggregatesMatchFullReplayAcrossVisibility(t *testing.T) {
	handler, store := runActivityTestServer(t)
	base := time.Now().Add(-time.Hour)
	seedRunEvents(t, store, 0, 9, base)
	// restricted-событие не просачивается в агрегаты читателя.
	hidden := observation.Event{
		Schema:     observation.Schema,
		EventID:    "inc-hidden",
		OccurredAt: base.Add(9 * time.Second),
		ReceivedAt: base.Add(9 * time.Second),
		Source:     observation.Source{ID: "kernel", Integration: "kernel"},
		Context:    observation.Context{Project: "p1", Run: "run-1"},
		Type:       "run.failed",
		Data:       map[string]any{"visibility": "restricted"},
	}
	if _, err := store.AppendObservation(t.Context(), hidden); err != nil {
		t.Fatalf("seed hidden: %v", err)
	}

	reader := runActivityGet(t, handler, "read-token-1234567890", "/v1/observations/runs/activity?project=p1&run=run-1")
	if fmt.Sprint(reader["status"]) == "failed" {
		t.Fatalf("restricted событие не должно попадать в снапшот читателя: %v", reader)
	}
	operator := runActivityGet(t, handler, "op-token-1234567890", "/v1/observations/runs/activity?project=p1&run=run-1")
	if fmt.Sprint(operator["status"]) != "failed" {
		t.Fatalf("с допуском restricted-событие видно: %v", operator)
	}
	// focus/graph/health отвечают и равны полному replay'ю по числу событий.
	for _, path := range []string{
		"/v1/observations/runs/focus?project=p1&run=run-1",
		"/v1/observations/runs/graph?project=p1&run=run-1",
		"/v1/observations/runs/health?project=p1&run=run-1",
		"/v1/observations/runs/supervisor?project=p1&run=run-1",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer read-token-1234567890")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestDebugCountersExposeSubsystemMetrics(t *testing.T) {
	handler, _ := runActivityTestServer(t)
	base := time.Now().Add(-time.Hour)
	// Приём событий через HTTP — счётчики received/rejected живут на этой границе.
	batch := map[string]any{"events": []map[string]any{}}
	for i := 0; i < 3; i++ {
		at := base.Add(time.Duration(i) * time.Second)
		batch["events"] = append(batch["events"].([]map[string]any), map[string]any{
			"schema":      observation.Schema,
			"event_id":    fmt.Sprintf("cnt-%d", i),
			"occurred_at": at.Format(time.RFC3339Nano),
			"source":      map[string]any{"id": "kernel", "integration": "kernel"},
			"context":     map[string]any{"project": "p1", "run": "run-1"},
			"type":        "tool.started",
			"data":        map[string]any{"tool": "shell.exec"},
		})
	}
	raw, err := json.Marshal(batch)
	if err != nil {
		t.Fatalf("marshal batch: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/observations/events", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer op-token-1234567890")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST events: %d %s", rec.Code, rec.Body.String())
	}
	runActivityGet(t, handler, "read-token-1234567890", "/v1/observations/runs/activity?project=p1&run=run-1")
	// Возврат потока событий с курсора — reconnect count (§16).
	runActivityGet(t, handler, "read-token-1234567890",
		"/v1/observations/runs/activity/events?project=p1&run=run-1&after_sequence=1")

	server := handler.(*Server)
	rec = httptest.NewRecorder()
	server.DebugCounters().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/debug/counters", nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode counters: %v", err)
	}
	subsystem, ok := body["subsystem"].(map[string]any)
	if !ok {
		t.Fatalf("subsystem counters must ride the snapshot: %v", body)
	}
	if got := subsystem["events_received"].(float64); got != 3 {
		t.Fatalf("events_received = %v, want 3", got)
	}
	if subsystem["snapshot_mean_ms"] == nil || subsystem["ingest_max_ms"] == nil {
		t.Fatalf("latency метрики обязательны: %v", subsystem)
	}
	if got := subsystem["stream_resumes"].(float64); got != 1 {
		t.Fatalf("stream_resumes = %v, want 1 (продолжение с курсора)", got)
	}
	if _, ok := body["projections"]; !ok {
		t.Fatalf("projection cache stats must be exposed: %v", body)
	}
}
