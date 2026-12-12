package main

// Доставка workspace-мутаций в Desktop-канал событий: локальный in-process
// bus синтетических событий + watermark-sweep по work_task_event (паттерн
// supervisorqueue.go: периодический проход ~15-30s, on-demand при wake).
// WS-цикл слушает и bus, и журнал: журнал — истина для журнальных событий,
// bus — для workos-синтетики; дедуп по event_id (desktop_events.go).

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// desktopEventNames — имена типов событий Desktop (§15.3 ТЗ,
// protocol::events::event_types). Хелперы типов для других модулей: константы
// + enqueueWorkosEvent публикуют событие в тот же поток, что и журнал.
const (
	desktopEventTaskCreated            = "task.created"
	desktopEventTaskUpdated            = "task.updated"
	desktopEventCalendarChanged        = "calendar.event_changed"
	desktopEventAgentStarted           = "agent.started"
	desktopEventAgentBlocked           = "agent.blocked"
	desktopEventAgentCompleted         = "agent.completed"
	desktopEventAgentMessage           = "agent.message"
	desktopEventToolRequested          = "tool.requested"
	desktopEventToolAuthorized         = "tool.authorized"
	desktopEventToolDenied             = "tool.denied"
	desktopEventExecutionStarted       = "execution.started"
	desktopEventExecutionCompleted     = "execution.completed"
	desktopEventResultInspected        = "result.inspected"
	desktopEventHumanApprovalRequested = "human.approval_requested"
	desktopEventHumanApprovalGranted   = "human.approval_granted"
	desktopEventHumanApprovalRejected  = "human.approval_rejected"
	desktopEventMandateChanged         = "mandate.changed"
	desktopEventSupervisorIntervention = "supervisor.intervention"
)

// workosDesktopSourceID — source.id синтетических событий workspace-мутаций.
const workosDesktopSourceID = "kernel-workos"

// desktopBusBuffer — глубина канала подписчика: медленная WS-сессия теряет
// транзитные bus-события (буфер ограничен), но не блокирует публикаторов.
const desktopBusBuffer = 256

// desktopWorkosBus — локальный bus синтетических событий. Поле desktopAPI
// недоступно (desktopapi.go не меняется), поэтому bus — пакетный синглтон.
var desktopWorkosBus = newDesktopEventBus()

type desktopEventBus struct {
	mu   sync.Mutex
	subs map[chan desktopEventEnvelope]struct{}
}

func newDesktopEventBus() *desktopEventBus {
	return &desktopEventBus{subs: make(map[chan desktopEventEnvelope]struct{})}
}

// subscribe возвращает канал доставки и функцию отписки.
func (b *desktopEventBus) subscribe() (<-chan desktopEventEnvelope, func()) {
	ch := make(chan desktopEventEnvelope, desktopBusBuffer)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, ch)
			b.mu.Unlock()
		})
	}
}

// publish рассылает событие всем подписчикам неблокирующе.
func (b *desktopEventBus) publish(env desktopEventEnvelope) {
	b.mu.Lock()
	targets := make([]chan desktopEventEnvelope, 0, len(b.subs))
	for ch := range b.subs {
		targets = append(targets, ch)
	}
	b.mu.Unlock()
	for _, ch := range targets {
		select {
		case ch <- env:
		default: // подписчик не успевает — событие транзитное
		}
	}
}

// enqueueWorkosEvent публикует синтетическое событие workspace-мутаций в bus
// WS-канала событий Desktop. Идемпотентность — по event_id: повторная
// публикация того же события не доставляется дважды.
func enqueueWorkosEvent(env desktopEventEnvelope) {
	desktopWorkosBus.publish(env)
}

// workosDesktopEvent собирает синтетическое событие. eventID стабилен для
// повторных проходов sweep'а; data дополняется метаданными строки истории.
func workosDesktopEvent(eventID, eventType, taskID, actor string, occurredAt time.Time, data map[string]any) desktopEventEnvelope {
	payload := map[string]any{}
	for key, value := range data {
		payload[key] = value
	}
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	}
	receivedAt := time.Now().UTC()
	return desktopEventEnvelope{
		Version:    observation.Schema,
		EventID:    eventID,
		EventType:  eventType,
		OccurredAt: occurredAt.UTC(),
		ReceivedAt: &receivedAt,
		Source: desktopEventSource{
			ID:      workosDesktopSourceID,
			Kind:    "workos",
			Version: "1",
		},
		Context: desktopEventContext{
			Task:  taskID,
			Actor: actor,
		},
		Data:     payload,
		Evidence: []desktopEvidenceRef{},
	}
}

// workosDesktopEventType маппит kind истории work_task_event в семейство
// протокола: task.created остаётся, готовность результата агентской задачи —
// agent.completed, остальные мутации задачи — task.updated. Исходный kind
// всегда остаётся в data.kind.
func workosDesktopEventType(kind string) string {
	switch kind {
	case "task.created":
		return desktopEventTaskCreated
	case "agent.result_available", "agent.completed":
		return desktopEventAgentCompleted
	default:
		return desktopEventTaskUpdated
	}
}

// workosEventEnvelope — строка work_task_event → конверт Desktop-события.
// eventID стабилен (workos/<task>/<id>): повторный sweep того же события
// отбрасывается дедупом по event_id.
func workosEventEnvelope(e workspace.WorkTaskEvent) desktopEventEnvelope {
	payload := map[string]any{}
	if len(e.Payload) > 0 {
		if err := json.Unmarshal(e.Payload, &payload); err != nil {
			payload = map[string]any{}
		}
	}
	payload["kind"] = e.Kind
	payload["task_id"] = e.TaskID
	payload["work_task_event_id"] = e.ID
	if e.Actor != "" {
		payload["actor"] = e.Actor
	}
	eventID := "workos/" + e.TaskID + "/" + strconv.FormatInt(e.ID, 10)
	return workosDesktopEvent(eventID, workosDesktopEventType(e.Kind), e.TaskID, e.Actor, e.CreatedAt, payload)
}

// ---------------------------------------------------------------------------
// Оповещение десктопа о доставленном итоге задачи в разговоре
// ---------------------------------------------------------------------------

// desktopThreadFromMetadata достаёт id потока десктоп-диалога из метаданных
// разговора: desktopConversationFor привязывает разговор ключом «task:<id>» /
// «agent:<id>» / «adhoc» (desktopThreadKeys), а UI знает поток без префикса.
// «adhoc» и разговоры не из десктопа id потока не дают.
func desktopThreadFromMetadata(metadata json.RawMessage) string {
	var meta struct {
		DesktopThread string `json:"desktop_thread"`
	}
	if err := json.Unmarshal(metadata, &meta); err != nil {
		return ""
	}
	for _, prefix := range []string{"task:", "agent:"} {
		if strings.HasPrefix(meta.DesktopThread, prefix) {
			return strings.TrimPrefix(meta.DesktopThread, prefix)
		}
	}
	return ""
}

// desktopNotifyConversationResult публикует в bus WS-канала событий Desktop
// синтетическое событие о доставленном итоге фоновой задачи в web-разговоре
// (тип agent.completed, data.kind conversation.task_result): открытый диалог
// и панель фоновых ранов перечитываются сразу, не дожидаясь страховочного
// поллинга. Получатель один — владелец разговора (само-скоуп по data.user_id
// в visible, §15.3). Context.Task остаётся пустым: workspace_task фоновых
// задач пишется без владельца, и проверка видимости задачи отфильтровала бы
// событие у всех. Идемпотентность — стабильный event_id по id рана: повторная
// доставка или долечивание не доставляют событие дважды (дедуп сессии).
func desktopNotifyConversationResult(conversation workspace.Conversation, taskID string, payload runAnswerPayload, run workspace.Run) {
	thread := desktopThreadFromMetadata(conversation.Metadata)
	if conversation.OwnerID == "" || thread == "" {
		return // разговор не из десктопа — его диалоги этого события не ждут
	}
	data := map[string]any{
		"kind":            "conversation.task_result",
		"conversation_id": conversation.ID,
		"thread_id":       thread,
		"run_id":          payload.RunID,
		"status":          conversationTaskStatusForRun(run.Status),
		"user_id":         conversation.OwnerID,
	}
	if taskID != "" {
		data["task_id"] = taskID
	}
	enqueueWorkosEvent(workosDesktopEvent(
		"workos/conversation-task-result/"+payload.RunID,
		desktopEventAgentCompleted,
		"", // Context.Task пуст — workspace_task фоновых задач без владельца (см. выше)
		run.AgentID,
		time.Now(),
		data,
	))
}

// ---------------------------------------------------------------------------
// Watermark-sweep work_task_event
// ---------------------------------------------------------------------------

// workosEventSweepStore — поверхность sweep'а (*workspace.Store реализует её
// в workspace/desktopevents.go; тесты — фейками).
type workosEventSweepStore interface {
	ListWorkTaskEventsAfter(ctx context.Context, afterID int64, limit int) ([]workspace.WorkTaskEvent, error)
	LatestWorkTaskEventID(ctx context.Context) (int64, error)
}

const (
	workosSweepTick     = 20 * time.Second // периодический проход (15-30s)
	workosSweepPage     = 200
	workosSweepMaxPages = 20
)

// workosSweepState — watermark sweep'а (в памяти процесса): история до
// запуска клиенту не пересылается (снимок state её и так даёт).
type workosSweepState struct {
	mu        sync.Mutex
	primed    bool
	watermark int64
}

// sweepWorkosTaskEvents — один проход: новые строки work_task_event
// превращаются в события Desktop и публикуются в bus. Watermark двигается по
// каждой просмотренной строке (паттерн supervisorqueue.go: «ядовитая» строка
// паркует только себя), eventID стабилен — повторный проход не дублирует.
func sweepWorkosTaskEvents(ctx context.Context, store workosEventSweepStore, state *workosSweepState, log *slog.Logger) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.primed {
		id, err := store.LatestWorkTaskEventID(ctx)
		if err != nil {
			log.Warn("workos sweep: watermark init failed", "err", err)
			return
		}
		state.watermark = id
		state.primed = true
		return
	}
	for page := 0; page < workosSweepMaxPages; page++ {
		rows, err := store.ListWorkTaskEventsAfter(ctx, state.watermark, workosSweepPage)
		if err != nil {
			log.Warn("workos sweep: read work_task_event failed", "err", err)
			return
		}
		if len(rows) == 0 {
			return
		}
		for _, row := range rows {
			enqueueWorkosEvent(workosEventEnvelope(row))
			if row.ID > state.watermark {
				state.watermark = row.ID
			}
		}
		if len(rows) < workosSweepPage {
			return
		}
	}
}

// startWorkosEventSweep запускает watermark-sweep в фоне: периодический тик
// (поллинг — истина) плюс раннее пробуждение по eventWake.
func (d *desktopAPI) startWorkosEventSweep() {
	store, ok := d.store.(workosEventSweepStore)
	if !ok {
		return // фейки без sweep-поверхности не запускают фоновый цикл
	}
	state := &workosSweepState{}
	go func() {
		ctx := context.Background()
		for {
			sweepWorkosTaskEvents(ctx, store, state, d.log)
			if d.wake != nil {
				d.wake.Wait(ctx, "", workosSweepTick)
			} else {
				timer := time.NewTimer(workosSweepTick)
				<-timer.C
			}
		}
	}()
}
