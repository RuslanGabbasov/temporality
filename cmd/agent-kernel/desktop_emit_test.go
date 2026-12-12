package main

// Доставка workspace-мутаций: unit-тесты маппинга observation.Event →
// desktopEventEnvelope, типов событий workos и watermark-sweep (фейк store).

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// Маппинг конверта журнала
// ---------------------------------------------------------------------------

func TestDesktopThreadFromMetadata(t *testing.T) {
	meta := func(value map[string]string) json.RawMessage {
		raw, err := json.Marshal(value)
		require.NoError(t, err)
		return raw
	}
	// Ключ привязки «task:<id>»/«agent:<id>» — UI знает поток без префикса.
	require.Equal(t, "dlg-1", desktopThreadFromMetadata(meta(map[string]string{"desktop_thread": "task:dlg-1"})))
	require.Equal(t, "agent-9", desktopThreadFromMetadata(meta(map[string]string{"desktop_thread": "agent:agent-9"})))
	// «adhoc» и разговоры не из десктопа id потока не дают.
	require.Equal(t, "", desktopThreadFromMetadata(meta(map[string]string{"desktop_thread": "adhoc"})))
	require.Equal(t, "", desktopThreadFromMetadata(meta(map[string]string{})))
	require.Equal(t, "", desktopThreadFromMetadata(meta(map[string]string{"other": "x"})))
	require.Equal(t, "", desktopThreadFromMetadata(json.RawMessage("not json")))
	require.Equal(t, "", desktopThreadFromMetadata(nil))
}

func TestDesktopEnvelopeFromEvent(t *testing.T) {
	occurredAt := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	receivedAt := occurredAt.Add(2 * time.Second)
	ev := observation.Event{
		Schema:     observation.Schema,
		EventID:    "evt-1",
		OccurredAt: occurredAt,
		ReceivedAt: receivedAt,
		Source:     observation.Source{ID: "src-1", Integration: "harness", Version: "3"},
		Context: observation.Context{
			Project:       "proj-1",
			Run:           "run-1",
			Task:          "task-1",
			Actor:         observation.Actor{ID: "user-1", Type: "user"},
			ParentEventID: "evt-0",
		},
		Type: "task.updated",
		Data: map[string]any{"status": "done"},
		Evidence: []observation.Evidence{
			{Ref: "ev-1", Type: "log"},
		},
	}

	env := desktopEnvelopeFromEvent(ev)
	require.Equal(t, observation.Schema, env.Version)
	require.Equal(t, "evt-1", env.EventID)
	require.Equal(t, "task.updated", env.EventType)
	require.True(t, env.OccurredAt.Equal(occurredAt))
	require.NotNil(t, env.ReceivedAt)
	require.True(t, env.ReceivedAt.Equal(receivedAt))
	require.Equal(t, desktopEventSource{ID: "src-1", Kind: "harness", Version: "3"}, env.Source)
	require.Equal(t, desktopEventContext{
		Project: "proj-1", Run: "run-1", Task: "task-1",
		Actor: "user-1", ParentEventID: "evt-0",
	}, env.Context)
	require.Equal(t, "evt-0", env.CausationID)
	require.Equal(t, map[string]any{"status": "done"}, env.Data)
	require.Equal(t, []desktopEvidenceRef{{EvidenceID: "ev-1", Kind: "log"}}, env.Evidence)

	// Курсор конверта совпадает с курсором исходного события журнала.
	require.Equal(t, observation.EncodeCursor(ev), desktopEnvelopeCursor(env))
}

func TestDesktopEnvelopeFromEventDefaults(t *testing.T) {
	occurredAt := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	env := desktopEnvelopeFromEvent(observation.Event{
		Schema:     observation.Schema,
		EventID:    "evt-2",
		OccurredAt: occurredAt,
		Source:     observation.Source{ID: "src-2", Integration: "other"},
		Type:       "run.started",
	})
	require.Nil(t, env.ReceivedAt) // нет received_at — не сериализуется
	require.NotNil(t, env.Data)    // data всегда объект
	require.NotNil(t, env.Evidence)
	require.Empty(t, env.Evidence)
}

// ---------------------------------------------------------------------------
// Типы workos-событий
// ---------------------------------------------------------------------------

func TestWorkosDesktopEventType(t *testing.T) {
	cases := map[string]string{
		"task.created":           desktopEventTaskCreated,
		"task.status_changed":    desktopEventTaskUpdated,
		"task.deadline_changed":  desktopEventTaskUpdated,
		"task.completed":         desktopEventTaskUpdated,
		"task.delegated":         desktopEventTaskUpdated,
		"task.blocked":           desktopEventTaskUpdated,
		"agent.result_available": desktopEventAgentCompleted,
		"":                       desktopEventTaskUpdated, // неизвестный kind
	}
	for kind, want := range cases {
		require.Equal(t, want, workosDesktopEventType(kind), "kind %q", kind)
	}
}

func TestWorkosEventEnvelopeStableID(t *testing.T) {
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	row := workspace.WorkTaskEvent{
		ID:        42,
		TaskID:    "t-1",
		Actor:     "alice",
		Kind:      "task.status_changed",
		Payload:   json.RawMessage(`{"status":"done"}`),
		CreatedAt: at,
	}

	env := workosEventEnvelope(row)
	require.Equal(t, "workos/t-1/42", env.EventID)
	require.Equal(t, desktopEventTaskUpdated, env.EventType)
	require.Equal(t, workosDesktopSourceID, env.Source.ID)
	require.Equal(t, "workos", env.Source.Kind)
	require.Equal(t, observation.Schema, env.Version)
	require.True(t, env.OccurredAt.Equal(at))
	require.Equal(t, "t-1", env.Context.Task)
	require.Equal(t, "alice", env.Context.Actor)
	require.Equal(t, "task.status_changed", env.Data["kind"])
	require.Equal(t, "t-1", env.Data["task_id"])
	require.Equal(t, "done", env.Data["status"])

	// eventID стабилен между проходами sweep'а (дедуп по event_id).
	require.Equal(t, env.EventID, workosEventEnvelope(row).EventID)
}

// ---------------------------------------------------------------------------
// Watermark-sweep
// ---------------------------------------------------------------------------

type fakeWorkosSweepStore struct {
	mu     sync.Mutex
	rows   []workspace.WorkTaskEvent
	latest int64
}

func (f *fakeWorkosSweepStore) ListWorkTaskEventsAfter(_ context.Context, afterID int64, limit int) ([]workspace.WorkTaskEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	result := []workspace.WorkTaskEvent{}
	for _, row := range f.rows {
		if row.ID <= afterID {
			continue
		}
		result = append(result, row)
		if len(result) >= limit {
			break
		}
	}
	return result, nil
}

func (f *fakeWorkosSweepStore) LatestWorkTaskEventID(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.latest, nil
}

func (f *fakeWorkosSweepStore) add(row workspace.WorkTaskEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, row)
	if row.ID > f.latest {
		f.latest = row.ID
	}
}

func TestSweepWorkosTaskEvents(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	store := &fakeWorkosSweepStore{}
	store.add(workspace.WorkTaskEvent{
		ID: 1, TaskID: "t-1", Actor: "alice", Kind: "task.created",
		Payload: json.RawMessage(`{"title":"старая история"}`), CreatedAt: base,
	})
	state := &workosSweepState{}

	bus, unsubscribe := desktopWorkosBus.subscribe()
	defer unsubscribe()

	// Первый проход только ставит watermark на текущий хвост: история до
	// запуска клиенту не пересылается.
	sweepWorkosTaskEvents(context.Background(), store, state, log)
	require.True(t, state.primed)
	require.Equal(t, int64(1), state.watermark)
	require.Empty(t, bus)

	// Новые строки превращаются в события Desktop.
	store.add(workspace.WorkTaskEvent{
		ID: 2, TaskID: "t-1", Actor: "alice", Kind: "task.status_changed",
		Payload: json.RawMessage(`{"status":"done"}`), CreatedAt: base.Add(time.Minute),
	})
	sweepWorkosTaskEvents(context.Background(), store, state, log)
	require.Equal(t, int64(2), state.watermark)

	var got []desktopEventEnvelope
	for len(bus) > 0 {
		got = append(got, <-bus)
	}
	require.Len(t, got, 1)
	require.Equal(t, "workos/t-1/2", got[0].EventID)
	require.Equal(t, desktopEventTaskUpdated, got[0].EventType)
	require.Equal(t, workosDesktopSourceID, got[0].Source.ID)
	require.Equal(t, "t-1", got[0].Context.Task)
	require.Equal(t, "task.status_changed", got[0].Data["kind"])
	require.Equal(t, "done", got[0].Data["status"])

	// Повторный проход без новых строк ничего не публикует.
	sweepWorkosTaskEvents(context.Background(), store, state, log)
	require.Empty(t, bus)
}

func TestSweepWorkosTaskEventsWatermarkAdvancesPastPoisonRow(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	store := &fakeWorkosSweepStore{}
	state := &workosSweepState{}

	bus, unsubscribe := desktopWorkosBus.subscribe()
	defer unsubscribe()

	sweepWorkosTaskEvents(context.Background(), store, state, log) // prime

	// Строка с «ядовитым» payload не паркует sweep: watermark проходит её.
	store.add(workspace.WorkTaskEvent{
		ID: 3, TaskID: "t-1", Actor: "alice", Kind: "task.updated",
		Payload: json.RawMessage(`{ это не json`), CreatedAt: base,
	})
	sweepWorkosTaskEvents(context.Background(), store, state, log)
	require.Equal(t, int64(3), state.watermark)
	require.Len(t, bus, 1)
	env := <-bus
	require.Equal(t, "workos/t-1/3", env.EventID)
	require.Equal(t, "task.updated", env.Data["kind"])
}
