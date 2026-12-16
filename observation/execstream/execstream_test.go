package execstream

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/memory"
)

func sampleEvent(at time.Time) ExecutionEvent {
	received := at.Add(2 * time.Second)
	return ExecutionEvent{
		EventID:    EventID(TypeOperationCompleted, "op-1", at),
		EventType:  TypeOperationCompleted,
		Timestamp:  at,
		ReceivedAt: &received,
		Source:     Source{Component: ComponentDispatcher, Adapter: AdapterDesktopConnector},
		Correlation: Correlation{
			RunID:       "run-1",
			TargetID:    "ws-node-1",
			WorkspaceID: "ws-789",
			MandateID:   "mandate-111",
			SessionID:   "session-222",
			OperationID: "op-1",
		},
		Actor:        Actor{Type: "agent", ID: "agent-123"},
		Payload:      map[string]any{"operation": "shell.exec", "exit_code": float64(0)},
		Severity:     SeverityInfo,
		EvidenceRefs: []EvidenceRef{{Ref: "evidence-1", Type: "log"}},
		Observation:  Observation{Method: MethodDispatcher, Confidence: ConfidenceConfirmed},
	}
}

// Round-trip §19.4: все поля корреляции и слой наблюдения переживают
// проекцию в observation.Event и обратно без потерь.
func TestExecutionEventRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 16, 10, 30, 0, 0, time.UTC)
	event := sampleEvent(at)

	observed, err := event.ToObservation(at.Add(3 * time.Second))
	require.NoError(t, err)
	require.Equal(t, observation.Schema, observed.Schema)
	require.Equal(t, event.EventID, observed.EventID)
	require.Equal(t, "operation.completed", observed.Type)
	require.Equal(t, event.Timestamp, observed.OccurredAt)
	require.Equal(t, "execution_dispatcher", observed.Source.ID)
	require.Equal(t, "desktop_connector", observed.Source.Integration)
	// Корреляция: run в Context, остальные идентификаторы — в Data (§4.2).
	require.Equal(t, "run-1", observed.Context.Run)
	require.Equal(t, "ws-node-1", observed.Data["target_id"])
	require.Equal(t, "ws-789", observed.Data["workspace_id"])
	require.Equal(t, "mandate-111", observed.Data["mandate_id"])
	require.Equal(t, "session-222", observed.Data["session_id"])
	require.Equal(t, "op-1", observed.Data["operation_id"])
	require.Equal(t, "info", observed.Data["severity"])
	require.Equal(t, "dispatcher", observed.Data["observation_method"])
	require.Equal(t, "confirmed", observed.Data["observation_confidence"])
	require.Len(t, observed.Evidence, 1)

	back := FromObservation(observed)
	require.Equal(t, event, back)
}

// Адаптер-заглушка (Integration == ID) не превращается в выдуманный адаптер.
func TestRoundTripWithoutAdapter(t *testing.T) {
	at := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	event := sampleEvent(at)
	event.Source = Source{Component: ComponentMandateService}
	event.EventType = TypeMandateRevoked
	event.EventID = EventID(TypeMandateRevoked, "mandate-111", at)

	observed, err := event.ToObservation(at)
	require.NoError(t, err)
	require.Equal(t, ComponentMandateService, observed.Source.Integration)
	require.Equal(t, event, FromObservation(observed))
}

// Чужие события журнала (run.* Agent Runtime, §19.2) читаются как Execution
// Events: недостающий слой наблюдения получает честные значения по умолчанию.
func TestFromObservationForeignRunEvent(t *testing.T) {
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	foreign := observation.Event{
		Schema:     observation.Schema,
		EventID:    "agent-1/run-42/started",
		OccurredAt: at,
		Source:     observation.Source{ID: "agent-1", Integration: "agent-kernel", Version: "1"},
		Context:    observation.Context{Project: "proj", Run: "run-42", Actor: observation.Actor{ID: "agent-1", Type: "agent"}},
		Type:       "run.started",
		Data:       map[string]any{"turn": float64(1)},
	}
	event := FromObservation(foreign)
	require.Equal(t, "run.started", event.EventType)
	require.Equal(t, "run-42", event.Correlation.RunID)
	require.Equal(t, "agent", event.Actor.Type)
	require.Equal(t, "agent-kernel", event.Source.Adapter)
	require.Equal(t, MethodAdapter, event.Observation.Method)
	require.Equal(t, ConfidenceReported, event.Observation.Confidence)
	require.Equal(t, SeverityInfo, event.Severity)
	require.Equal(t, "proj", event.Payload["project"])
	// run.failed чужого рана не выглядит как info.
	require.Equal(t, SeverityWarning, FromObservation(observation.Event{
		Schema: observation.Schema, EventID: "x", OccurredAt: at,
		Source: observation.Source{ID: "agent-1", Integration: "agent-kernel"},
		Type:   "run.failed", Data: map[string]any{},
	}).Severity)
}

// Намерение/факт (§4.5): «denied» — решение, «completed» — результат,
// «file.modified» — подтверждённое последствие. Пары стадий не смешиваются.
func TestClassificationIntentVsFact(t *testing.T) {
	require.Equal(t, StageRequest, StageOf(TypeOperationRequested))
	require.Equal(t, StageRequest, StageOf(TypeOperationCancelRequested))
	require.Equal(t, StageDecision, StageOf(TypeOperationAuthorized))
	require.Equal(t, StageDecision, StageOf(TypeOperationDenied))
	require.Equal(t, StageExecution, StageOf(TypeOperationStarted))
	require.Equal(t, StageResult, StageOf(TypeOperationCompleted))
	require.Equal(t, StageResult, StageOf(TypeOperationFailed))
	require.Equal(t, StageResult, StageOf(TypeOperationCancelled))
	require.Equal(t, StageConsequence, StageOf(TypeFileModified))
	require.Equal(t, StageState, StageOf(TypeTargetRevoked))

	// «operation.denied» не выглядит как «operation.completed».
	require.NotEqual(t, StageOf(TypeOperationDenied), StageOf(TypeOperationCompleted))
	require.True(t, IsDecision(TypeOperationDenied))
	require.False(t, IsFact(TypeOperationDenied))
	require.False(t, IsFact(TypeOperationCompleted))
	require.True(t, IsFact(TypeFileModified))
	require.True(t, IsFact(TypeGitCommitCreated))
	require.False(t, IsFact(TypeMandateRevoked))

	require.True(t, IsTerminalOperation(TypeOperationCompleted))
	require.True(t, IsTerminalOperation(TypeOperationDenied))
	require.False(t, IsTerminalOperation(TypeOperationStarted))

	require.True(t, IsKnownType(TypeOperationRequested))
	require.False(t, IsKnownType("tool.requested"))
	require.True(t, IsKnownFamily("run.queued")) // семейство известно, тип — нет
	require.Equal(t, FamilyOperation, FamilyOf(TypeOperationStarted))
	require.Equal(t, StageUnknown, StageOf("tool.requested"))
}

// Валидация §4.3: событие без слоя наблюдения или с неизвестным типом не
// публикуется — наблюдение не смешивает слухи с фактами (§2.5).
func TestValidateRequiresObservationLayer(t *testing.T) {
	at := time.Now().UTC()
	event := sampleEvent(at)
	event.Observation = Observation{}
	require.Error(t, event.Validate())

	event = sampleEvent(at)
	event.Severity = "loud"
	require.Error(t, event.Validate())

	event = sampleEvent(at)
	event.EventType = "tool.requested"
	require.Error(t, event.Validate())

	event = sampleEvent(at)
	event.EventID = ""
	require.Error(t, event.Validate())
}

// dedupSink — адаптер журнала: дедупликация происходит на уникальном ключе
// (source_id, event_id), как в kernel_event_outbox и observation_events.
type dedupSink struct {
	store *memory.Store
}

func (s dedupSink) Enqueue(ctx context.Context, ev observation.Event) error {
	_, err := s.store.AppendObservation(ctx, ev)
	return err
}

// Повторная доставка события (тот же детерминированный event_id) не создаёт
// дубликатов в журнале (§4.7).
func TestEmitterDedupByEventID(t *testing.T) {
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	store := memory.New()
	emitter := NewEmitterWithClock(dedupSink{store: store}, func() time.Time { return at })
	event := sampleEvent(at)

	require.NoError(t, emitter.Emit(context.Background(), event))
	// Повторная доставка того же события (тот же at → тот же event_id).
	require.NoError(t, emitter.Emit(context.Background(), sampleEvent(at)))

	page, err := store.ListObservationPage(context.Background(), observation.Filter{}, "")
	require.NoError(t, err)
	require.Len(t, page.Events, 1)
	require.Equal(t, event.EventID, page.Events[0].EventID)

	// Другое событие (другой момент) — другая запись.
	other := sampleEvent(at.Add(time.Second))
	require.NoError(t, emitter.Emit(context.Background(), other))
	page, err = store.ListObservationPage(context.Background(), observation.Filter{}, "")
	require.NoError(t, err)
	require.Len(t, page.Events, 2)
}
