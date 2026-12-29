package main

// Execution Event Stream (docs/execution-control-plane.md §4, §19.4):
// нормализованные события исполнения поверх журнала наблюдений. Второго
// хранилища истории не создаётся: события публикуются тем же durable outbox
// (kernel/outbox → observation_events), что и tool.*/execution.*, и читаются
// теми же кортеж-курсорами.
//
// Точки подключения (регистрация маршрутов и outbox — в main.go/desktopapi.go):
//
//	d.RegisterExecutionEventRoutes(mux, gate)  // GET /v1/desktop/execution-events
//	SetExecutionEventSink(events)              // durable outbox ядра + хук мандатов
//
// Без подключённого sink события ECP теряются честно (не выдумываются): пути
// со своим outbox (desktopAPI.events) публикуют и без него.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// execEventOutbox — процессный durable outbox ECP. Подключается один раз при
// старте ядра (рядом с outbox.Open): его нет у desktop_dispatcher и
// execution_remote, а события им нужны.
var (
	execEventSinkMu sync.RWMutex
	execEventSink   execstream.Sink
)

// SetExecutionEventSink подключает durable outbox к потоку Execution Events и
// подписывается на жизненный цикл мандатов (workspace.MandateLifecycleHook):
// все переходы мандатов, включая пути desktop_mandate.go, попадают в поток
// событий mandate.* (§4.4). sink == nil — отключение (тесты).
func SetExecutionEventSink(sink execstream.Sink) {
	execEventSinkMu.Lock()
	execEventSink = sink
	execEventSinkMu.Unlock()
	installMandateLifecycleHook()
}

func currentExecEventSink() execstream.Sink {
	execEventSinkMu.RLock()
	defer execEventSinkMu.RUnlock()
	return execEventSink
}

// executionEventEmitBudget — верхняя граница durable-публикации события:
// outbox пишет в Postgres через bounded pool, который при деградации control
// plane может стоять минутами. Эмиссия — наблюдение (§2.5), а не критический
// путь операции: событие теряется честно с WARN вместо того, чтобы держать
// активность Temporal до её StartToClose-убийства с effect=uncertain.
var executionEventEmitBudget = 10 * time.Second

// emitExecutionEvent публикует событие ECP в журнал. Явный sink вызывающего
// (desktopAPI.events) приоритетнее процессного; без обоих событие не
// публикуется — наблюдение не выдумывает события (§2.5).
func emitExecutionEvent(ctx context.Context, sink execstream.Sink, ev execstream.ExecutionEvent) {
	target := sink
	if target == nil {
		target = currentExecEventSink()
	}
	if target == nil {
		return
	}
	emitCtx, cancel := context.WithTimeout(ctx, executionEventEmitBudget)
	defer cancel()
	if err := execstream.NewEmitter(target).Emit(emitCtx, ev); err != nil {
		slog.Warn("execution events: emit failed", "type", ev.EventType, "err", err)
	}
}

// ---------------------------------------------------------------------------
// Жизненный цикл мандатов (§4.4)
// ---------------------------------------------------------------------------

// installMandateLifecycleHook подписывает ECP на переходы мандатов в
// workspace.Store (единственный контур Mandate Service): события mandate.*
// эмитятся из фактических переходов, а не из мест вызова.
func installMandateLifecycleHook() {
	workspace.MandateLifecycleHook = func(ctx context.Context, m workspace.Mandate, from, to string, at time.Time) {
		ev, ok := mandateLifecycleEvent(m, from, to, at)
		if !ok {
			return
		}
		emitExecutionEvent(ctx, nil, ev)
	}
}

// mandateLifecycleEvent маппит переход мандата на событие потока (§4.4):
// создание в «requested» — запрос полномочий; выдача — авторизация; и т.д.
// Второй шаг выдачи (authorized→active) событием не является — это одна
// выдача. ok=false — переход без события потока (completed, reviewing).
func mandateLifecycleEvent(m workspace.Mandate, from, to string, at time.Time) (execstream.ExecutionEvent, bool) {
	ref := execstream.MandateContext{
		MandateID:   m.ID,
		RunID:       m.RunID,
		TargetID:    m.TargetID,
		WorkspaceID: m.WorkspaceID,
		Actor:       execstream.Actor{Type: "user", ID: m.UserID},
		User:        m.UserID,
	}
	payload := map[string]any{
		"from": from, "to": to,
		"issued_by":  m.IssuedBy,
		"scope_kind": m.ScopeKind,
		"scope_id":   m.ScopeID,
	}
	implicit, _ := m.Limits["implicit"].(bool)
	if implicit {
		payload["implicit"] = true
	}
	eventType := ""
	switch to {
	case workspace.MandateStatusRequested:
		eventType = execstream.TypeMandateRequested
	case workspace.MandateStatusAuthorized, workspace.MandateStatusActive:
		if from == workspace.MandateStatusSuspended {
			eventType = execstream.TypeMandateResumed
		} else if from == workspace.MandateStatusAuthorized || from == workspace.MandateStatusActive {
			// Второй шаг выдачи (§7.5): событие уже зафиксировано первым.
			return execstream.ExecutionEvent{}, false
		} else {
			eventType = execstream.TypeMandateAuthorized
		}
	case workspace.MandateStatusSuspended:
		eventType = execstream.TypeMandateSuspended
	case workspace.MandateStatusRevoked:
		eventType = execstream.TypeMandateRevoked
	case workspace.MandateStatusExpired:
		eventType = execstream.TypeMandateExpired
	case workspace.MandateStatusDenied:
		// Словарь §4.4 не содержит mandate.denied: отказ по запросу фиксируется
		// как mandate.reviewed с решением (payload.decision) — событие решения,
		// а не события выдачи.
		eventType = execstream.TypeMandateReviewed
		payload["decision"] = "rejected"
	case "restricted":
		eventType = execstream.TypeMandateRestricted
	default:
		return execstream.ExecutionEvent{}, false
	}
	return execstream.MandateEvent(eventType, at, ref, payload), true
}

// ---------------------------------------------------------------------------
// Контекст операции tool request (§3.6)
// ---------------------------------------------------------------------------

// execToolOperationContext — контекст операции tool request (мост локального
// исполнения): operation_id — operation_id запроса или его request_id (та же
// нормализация, что у data.operation_id событий tool.*), target_id — цель
// реестра, связанная с узлом (ws-<node>).
func execToolOperationContext(payload desktopToolRequestPayload, userID, sessionID string) execstream.OperationContext {
	opID := payload.OperationID
	if opID == "" {
		opID = payload.RequestID
	}
	return execstream.OperationContext{
		OperationID: opID,
		Name:        executionOperationForTool(payload.ToolID, payload.Arguments),
		RunID:       payload.RunID,
		TargetID:    workstationTargetID(payload.NodeID),
		MandateID:   payload.MandateID,
		SessionID:   sessionID,
		Adapter:     execstream.AdapterDesktopConnector,
		Actor:       execstream.Actor{Type: "agent", ID: payload.AgentID},
		User:        userID,
	}
}

// execTerminalOperationEvent — терминальное событие операции по статусу tool
// request (§4.5): denied — решение, а не результат; отмена — не выполнено.
func execTerminalOperationEvent(status string, at time.Time, opCtx execstream.OperationContext, reason string, payload map[string]any) execstream.ExecutionEvent {
	switch status {
	case desktopExecStatusCompleted:
		return execstream.OperationCompleted(at, opCtx, payload)
	case desktopExecStatusDenied:
		return execstream.OperationDenied(at, opCtx, reason, payload)
	case desktopExecStatusCancelled:
		return execstream.OperationCancelled(at, opCtx, reason, payload)
	default:
		return execstream.OperationFailed(at, opCtx, reason, payload)
	}
}

// ---------------------------------------------------------------------------
// API чтения (§15.3 «Получение событий»)
// ---------------------------------------------------------------------------

// RegisterExecutionEventRoutes монтирует GET /v1/desktop/execution-events —
// курсорную выборку Execution Events с фильтрами корреляции (§15.3).
// Точка подключения: вызвать рядом с registerDesktopEventRoutes в
// registerDesktopRoutesWith (desktopapi.go) или из main.go:
//
//	d.RegisterExecutionEventRoutes(mux, gate)
//
// §5.4 «разделить наличие события / факт события / чтение содержимого»:
// View Operations получает метаданные событий (тип, корреляция, времена),
// сырой payload (включая вывод операций) — только с View Sensitive Output.
func (d *desktopAPI) RegisterExecutionEventRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("GET /v1/desktop/execution-events", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewOperations) {
			return
		}
		if _, ok := d.user(req); !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		reader, ok := d.store.(execstream.EventReader)
		if !ok {
			writeError(w, http.StatusServiceUnavailable, errors.New("execution event journal is not available"))
			return
		}
		query, ok := parseExecutionEventQuery(w, req)
		if !ok {
			return
		}
		// Видимость — правило desktop-канала: событие без project видно всем,
		// событие с project — только в рамках проектов principal'а.
		if allowed, all := desktopAllowedProjects(req); !all {
			query.AllowedProjects = allowed
		}
		page, err := execstream.List(req.Context(), reader, query)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		events := page.Events
		if requestHasPermission(req, gate, PermViewSensitiveOutput) {
			// Маскирование секретов до передачи клиенту (§5.4) — без изменения
			// хранимых событий.
			events = execEventsRedacted(events)
			if execEventsAnyPayload(events) {
				// §5.3: фактическое чтение сырых payload; повтор того же
				// диапазона (UI-кадр) не записывается.
				auditSensitiveView(req.Context(), d.store, req, workspace.AuditSensitiveOutputViewed, workspace.SensitiveViewAccess{
					DataType: "event_payload", EntityKind: "execution_events", EntityID: execEventsPageKey(query),
				}, sensitiveFingerprint(execEventsPageFingerprint(events)))
			}
		} else {
			events = execEventsWithoutPayload(events)
		}
		writeJSON(w, http.StatusOK, map[string]any{"events": events, "next_cursor": page.NextCursor})
	})
}

// execEventsWithoutPayload — метаданные событий без чувствительного payload
// (§5.4): событие и его факт видны, содержимое — нет.
func execEventsWithoutPayload(events []execstream.ExecutionEvent) []execstream.ExecutionEvent {
	out := make([]execstream.ExecutionEvent, len(events))
	for i, ev := range events {
		clone := ev
		clone.Payload = nil
		out[i] = clone
	}
	return out
}

// execEventsRedacted — копии событий с маскированными секретами в payload
// (§5.4 «до передачи данных клиенту»).
func execEventsRedacted(events []execstream.ExecutionEvent) []execstream.ExecutionEvent {
	out := make([]execstream.ExecutionEvent, len(events))
	for i, ev := range events {
		clone := ev
		if ev.Payload != nil {
			payload := make(map[string]any, len(ev.Payload))
			for key, value := range ev.Payload {
				payload[key] = execRedactValue(value)
			}
			clone.Payload = payload
		}
		out[i] = clone
	}
	return out
}

// execRedactValue маскирует строки внутри payload события рекурсивно,
// возвращая копии (хранимые события не мутируются).
func execRedactValue(value any) any {
	switch typed := value.(type) {
	case string:
		return redactSensitiveText(typed)
	case []string:
		out := make([]string, len(typed))
		for i, s := range typed {
			out[i] = redactSensitiveText(s)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, inner := range typed {
			out[key] = execRedactValue(inner)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, inner := range typed {
			out[i] = execRedactValue(inner)
		}
		return out
	default:
		return value
	}
}

// execEventsAnyPayload — есть ли в странице события с содержимым payload.
func execEventsAnyPayload(events []execstream.ExecutionEvent) bool {
	for _, ev := range events {
		if len(ev.Payload) > 0 {
			return true
		}
	}
	return false
}

// execEventsPageKey — объект аудита: выбранный диапазон событий.
func execEventsPageKey(query execstream.Query) string {
	parts := []string{query.RunID, query.TargetID, query.OperationID, query.SessionID, query.MandateID, query.Type, query.Cursor}
	key := strings.Trim(strings.Join(parts, "/"), "/")
	if key == "" {
		return "all"
	}
	return key
}

// execEventsPageFingerprint — отпечаток содержимого страницы для дедуп-аудита.
func execEventsPageFingerprint(events []execstream.ExecutionEvent) string {
	parts := make([]string, 0, len(events)*2)
	for _, ev := range events {
		parts = append(parts, ev.EventID)
		for key, value := range ev.Payload {
			parts = append(parts, key+"="+fmt.Sprint(value))
		}
	}
	return sensitiveFingerprint(parts...)
}

// parseExecutionEventQuery разбирает фильтры запроса (§15.3):
// run_id/target_id/workspace_id/mandate_id/session_id/type/since/limit/cursor.
func parseExecutionEventQuery(w http.ResponseWriter, req *http.Request) (execstream.Query, bool) {
	values := req.URL.Query()
	query := execstream.Query{
		RunID:       values.Get("run_id"),
		TargetID:    values.Get("target_id"),
		WorkspaceID: values.Get("workspace_id"),
		MandateID:   values.Get("mandate_id"),
		SessionID:   values.Get("session_id"),
		OperationID: values.Get("operation_id"),
		Type:        values.Get("type"),
		Cursor:      values.Get("cursor"),
	}
	if raw := values.Get("type"); raw != "" && !execstream.IsKnownType(raw) {
		writeError(w, http.StatusBadRequest, &desktopAPIError{
			Code: "invalid_type", Message: "unknown execution event type: " + raw,
		})
		return execstream.Query{}, false
	}
	if raw := strings.TrimSpace(values.Get("since")); raw != "" {
		since, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, &desktopAPIError{
				Code: "invalid_since", Message: "since must be RFC3339",
			})
			return execstream.Query{}, false
		}
		query.Since = &since
	}
	if raw := strings.TrimSpace(values.Get("limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, &desktopAPIError{
				Code: "invalid_limit", Message: "limit must be an integer",
			})
			return execstream.Query{}, false
		}
		if _, err := observation.NormalizeLimit(limit); err != nil {
			writeError(w, http.StatusBadRequest, &desktopAPIError{
				Code: "invalid_limit", Message: err.Error(),
			})
			return execstream.Query{}, false
		}
		query.Limit = limit
	}
	if _, err := execstream.CursorTuple(query.Cursor); err != nil {
		writeError(w, http.StatusBadRequest, &desktopAPIError{
			Code: "invalid_cursor", Message: "cursor is not a valid event cursor",
		})
		return execstream.Query{}, false
	}
	return query, true
}
