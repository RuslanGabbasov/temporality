package execstream

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// Источники событий по умолчанию для конструкторов (§4.1).

// EventID — детерминированный id события (§4.3, §4.7): «ecp/<тип>/<сущность>/
// <момент>». Повторная доставка того же события (те же входы) даёт тот же id и
// не создаёт дубликата ни в outbox, ни в журнале (уникальность
// (source_id, event_id)); другое событие — другой момент — другая запись.
func EventID(eventType, entity string, at time.Time) string {
	id := "ecp/" + eventType
	if entity != "" {
		id += "/" + entity
	}
	return id + "/" + at.UTC().Format(time.RFC3339Nano)
}

// DeriveOperationID — id операции без явного operation_id (встроенный
// sandbox-контур, §19.3): стабилен в рамках одного вызова, различает разные
// вызовы (в момент входит в производную).
func DeriveOperationID(op OperationContext, at time.Time) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		op.RunID, op.TargetID, op.WorkspaceID, op.Name,
		at.UTC().Format(time.RFC3339Nano),
	}, "\x00")))
	return "op-" + hex.EncodeToString(sum[:8])
}

// ---------------------------------------------------------------------------
// Operation (§3.6)
// ---------------------------------------------------------------------------

// OperationContext — контекст операции (§3.6) для событий operation.*.
// Заполняются все применимые идентификаторы корреляции (§4.3).
type OperationContext struct {
	// OperationID — идентификатор операции; пусто — выводится из контекста.
	OperationID string
	// Name — единое имя операции (shell.exec, files.read, ...; §5.2).
	Name        string
	RunID       string
	TargetID    string
	WorkspaceID string
	MandateID   string
	SessionID   string
	// Adapter — адаптер исполнения (desktop_connector, ssh).
	Adapter string
	// Actor — инициатор операции.
	Actor Actor
	// User — владелец операции (payload.user_id, self-scope desktop-канала).
	User string
}

func (op OperationContext) resolved(at time.Time) (string, Correlation) {
	id := op.OperationID
	if id == "" {
		id = DeriveOperationID(op, at)
	}
	return id, Correlation{
		RunID:       op.RunID,
		TargetID:    op.TargetID,
		WorkspaceID: op.WorkspaceID,
		MandateID:   op.MandateID,
		SessionID:   op.SessionID,
		OperationID: id,
	}
}

func operationEvent(eventType string, at time.Time, op OperationContext, payload map[string]any) ExecutionEvent {
	id, correlation := op.resolved(at)
	return ExecutionEvent{
		EventID:     EventID(eventType, id, at),
		EventType:   eventType,
		Timestamp:   at.UTC(),
		Source:      Source{Component: ComponentDispatcher, Adapter: op.Adapter},
		Correlation: correlation,
		Actor:       op.Actor,
		Payload:     mergeOperationPayload(op, payload),
		Severity:    defaultSeverity(eventType),
		Observation: Observation{Method: MethodDispatcher, Confidence: ConfidenceConfirmed},
	}
}

// mergeOperationPayload — payload плюс служебные поля контекста (имя операции
// и владелец) без перезаписи явных значений.
func mergeOperationPayload(op OperationContext, payload map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range payload {
		out[key] = value
	}
	if op.Name != "" {
		if _, exists := out["operation"]; !exists {
			out["operation"] = op.Name
		}
	}
	if op.User != "" {
		if _, exists := out["user_id"]; !exists {
			out["user_id"] = op.User
		}
	}
	return out
}

// OperationRequested — запрос операции в Dispatcher (§4.5 п.2).
func OperationRequested(at time.Time, op OperationContext, payload map[string]any) ExecutionEvent {
	return operationEvent(TypeOperationRequested, at, op, payload)
}

// OperationAuthorized — решение Policy Engine: операция разрешена (§4.5 п.3).
func OperationAuthorized(at time.Time, op OperationContext, payload map[string]any) ExecutionEvent {
	return operationEvent(TypeOperationAuthorized, at, op, payload)
}

// OperationDenied — решение Policy Engine: операция отклонена (§4.5 п.3).
// Это НЕ факт действия: «operation.denied» не должен выглядеть как
// «file.modified» или даже как «operation.completed».
func OperationDenied(at time.Time, op OperationContext, reason string, payload map[string]any) ExecutionEvent {
	return operationEvent(TypeOperationDenied, at, op, withReason(payload, reason))
}

// OperationStarted — фактический запуск операции (§4.5 п.4).
func OperationStarted(at time.Time, op OperationContext, payload map[string]any) ExecutionEvent {
	return operationEvent(TypeOperationStarted, at, op, payload)
}

// OperationCompleted — результат операции: успешно (§4.5 п.5).
func OperationCompleted(at time.Time, op OperationContext, payload map[string]any) ExecutionEvent {
	return operationEvent(TypeOperationCompleted, at, op, payload)
}

// OperationFailed — результат операции: ошибка (§4.5 п.5).
func OperationFailed(at time.Time, op OperationContext, reason string, payload map[string]any) ExecutionEvent {
	return operationEvent(TypeOperationFailed, at, op, withReason(payload, reason))
}

// OperationCancelRequested — запрос остановки операции (§7.3).
func OperationCancelRequested(at time.Time, op OperationContext, reason string, payload map[string]any) ExecutionEvent {
	return operationEvent(TypeOperationCancelRequested, at, op, withReason(payload, reason))
}

// OperationCancelled — операция остановлена (§4.5 п.5).
func OperationCancelled(at time.Time, op OperationContext, reason string, payload map[string]any) ExecutionEvent {
	return operationEvent(TypeOperationCancelled, at, op, withReason(payload, reason))
}

// OperationTimeout — операция превысила бюджет времени.
func OperationTimeout(at time.Time, op OperationContext, reason string, payload map[string]any) ExecutionEvent {
	return operationEvent(TypeOperationTimeout, at, op, withReason(payload, reason))
}

func withReason(payload map[string]any, reason string) map[string]any {
	out := map[string]any{}
	for key, value := range payload {
		out[key] = value
	}
	if reason != "" {
		out["reason"] = reason
	}
	return out
}

// ---------------------------------------------------------------------------
// Target (§3.2)
// ---------------------------------------------------------------------------

// TargetContext — контекст среды исполнения для событий target.*.
type TargetContext struct {
	TargetID    string
	WorkspaceID string
	// RunID/MandateID — связанные объекты корреляции (§4.3): заполняются,
	// когда среда затрагивает конкретный Run/мандат (emergency_stop);
	// при нескольких адресатах списки идут в payload события.
	RunID     string
	MandateID string
	// Adapter — адаптер среды (desktop_connector, ssh, native).
	Adapter string
	Actor   Actor
	User    string
}

// TargetEvent — событие жизненного цикла среды (§4.4): registered/online/
// offline/degraded/disabled/revoked/emergency_stopped. Источник — Execution
// Target Registry.
func TargetEvent(eventType string, at time.Time, target TargetContext, payload map[string]any) ExecutionEvent {
	out := map[string]any{}
	for key, value := range payload {
		out[key] = value
	}
	if target.Adapter != "" {
		if _, exists := out["adapter"]; !exists {
			out["adapter"] = target.Adapter
		}
	}
	if target.User != "" {
		if _, exists := out["user_id"]; !exists {
			out["user_id"] = target.User
		}
	}
	return ExecutionEvent{
		EventID:   EventID(eventType, target.TargetID, at),
		EventType: eventType,
		Timestamp: at.UTC(),
		Source:    Source{Component: ComponentTargetRegistry, Adapter: target.Adapter},
		Correlation: Correlation{
			TargetID:    target.TargetID,
			WorkspaceID: target.WorkspaceID,
			RunID:       target.RunID,
			MandateID:   target.MandateID,
		},
		Actor:       target.Actor,
		Payload:     out,
		Severity:    defaultSeverity(eventType),
		Observation: Observation{Method: MethodDispatcher, Confidence: ConfidenceConfirmed},
	}
}

// TargetEmergencyStopped — критическое событие экстренной остановки среды
// (§7.8, §4.4 «target.emergency_stopped»): публикуется Execution Control Service
// после применения Emergency Stop. Severity — critical (defaultSeverity);
// payload несёт инициатора (stopped_by), причину и затронутые объекты:
// affected_runs/affected_mandates/operations_cancelled/sessions_closed.
func TargetEmergencyStopped(at time.Time, target TargetContext, payload map[string]any) ExecutionEvent {
	return TargetEvent(TypeTargetEmergencyStopped, at, target, payload)
}

// ---------------------------------------------------------------------------
// Intervention (§3.8)
// ---------------------------------------------------------------------------

// InterventionContext — контекст вмешательства для событий intervention.*
// (§4.4): жизненный цикл Intervention попадает в поток событий тем же
// кортеж-нормализованным проекцией, что и остальные события.
type InterventionContext struct {
	InterventionID string
	// Type/Scope/Status — тип вмешательства (§6.3), уровень адресации (§6.2)
	// и состояние жизненного цикла (§6.5).
	Type        string
	Scope       string
	Status      string
	RunID       string
	TargetID    string
	OperationID string
	SessionID   string
	MandateID   string
	WorkspaceID string
	Actor       Actor
	User        string
}

// InterventionEvent — событие жизненного цикла вмешательства (§4.4):
// created/delivered/acknowledged/applied/failed/expired/cancelled. Источник —
// Intervention Service (§15.1); инициатор — Actor, владелец — User.
func InterventionEvent(eventType string, at time.Time, it InterventionContext, payload map[string]any) ExecutionEvent {
	out := map[string]any{}
	for key, value := range payload {
		out[key] = value
	}
	if _, exists := out["intervention_id"]; !exists {
		out["intervention_id"] = it.InterventionID
	}
	if _, exists := out["intervention_type"]; !exists && it.Type != "" {
		out["intervention_type"] = it.Type
	}
	if _, exists := out["scope"]; !exists && it.Scope != "" {
		out["scope"] = it.Scope
	}
	if _, exists := out["status"]; !exists && it.Status != "" {
		out["status"] = it.Status
	}
	if it.User != "" {
		if _, exists := out["user_id"]; !exists {
			out["user_id"] = it.User
		}
	}
	return ExecutionEvent{
		EventID:   EventID(eventType, it.InterventionID, at),
		EventType: eventType,
		Timestamp: at.UTC(),
		Source:    Source{Component: ComponentIntervention},
		Correlation: Correlation{
			RunID:       it.RunID,
			TargetID:    it.TargetID,
			WorkspaceID: it.WorkspaceID,
			MandateID:   it.MandateID,
			SessionID:   it.SessionID,
			OperationID: it.OperationID,
		},
		Actor:       it.Actor,
		Payload:     out,
		Severity:    defaultSeverity(eventType),
		Observation: Observation{Method: MethodDispatcher, Confidence: ConfidenceConfirmed},
	}
}

// ---------------------------------------------------------------------------
// Session (§3.5)
// ---------------------------------------------------------------------------

// SessionContext — контекст сессии адаптера для событий session.*.
type SessionContext struct {
	SessionID   string
	TargetID    string
	WorkspaceID string
	MandateID   string
	RunID       string
	Adapter     string
	Actor       Actor
	User        string
}

// SessionEvent — событие жизненного цикла сессии (§4.4). Источник — Session
// Manager.
func SessionEvent(eventType string, at time.Time, session SessionContext, payload map[string]any) ExecutionEvent {
	out := map[string]any{}
	for key, value := range payload {
		out[key] = value
	}
	if session.User != "" {
		if _, exists := out["user_id"]; !exists {
			out["user_id"] = session.User
		}
	}
	return ExecutionEvent{
		EventID:   EventID(eventType, session.SessionID, at),
		EventType: eventType,
		Timestamp: at.UTC(),
		Source:    Source{Component: ComponentSessionManager, Adapter: session.Adapter},
		Correlation: Correlation{
			RunID:       session.RunID,
			TargetID:    session.TargetID,
			WorkspaceID: session.WorkspaceID,
			MandateID:   session.MandateID,
			SessionID:   session.SessionID,
		},
		Actor:       session.Actor,
		Payload:     out,
		Severity:    defaultSeverity(eventType),
		Observation: Observation{Method: MethodDispatcher, Confidence: ConfidenceConfirmed},
	}
}

// ---------------------------------------------------------------------------
// Mandate (§3.4)
// ---------------------------------------------------------------------------

// MandateContext — контекст мандата для событий mandate.*.
type MandateContext struct {
	MandateID   string
	RunID       string
	TargetID    string
	WorkspaceID string
	SessionID   string
	Actor       Actor
	User        string
}

// MandateEvent — событие жизненного цикла мандата (§4.4). Источник — Mandate
// Service.
func MandateEvent(eventType string, at time.Time, mandate MandateContext, payload map[string]any) ExecutionEvent {
	out := map[string]any{}
	for key, value := range payload {
		out[key] = value
	}
	if mandate.User != "" {
		if _, exists := out["user_id"]; !exists {
			out["user_id"] = mandate.User
		}
	}
	return ExecutionEvent{
		EventID:   EventID(eventType, mandate.MandateID, at),
		EventType: eventType,
		Timestamp: at.UTC(),
		Source:    Source{Component: ComponentMandateService},
		Correlation: Correlation{
			RunID:       mandate.RunID,
			TargetID:    mandate.TargetID,
			WorkspaceID: mandate.WorkspaceID,
			MandateID:   mandate.MandateID,
			SessionID:   mandate.SessionID,
		},
		Actor:       mandate.Actor,
		Payload:     out,
		Severity:    defaultSeverity(eventType),
		Observation: Observation{Method: MethodDispatcher, Confidence: ConfidenceConfirmed},
	}
}

// ---------------------------------------------------------------------------
// Run (§3.1)
// ---------------------------------------------------------------------------

// RunEvent — событие жизненного цикла Run (§4.4). Для событий, уже
// публикуемых Agent Runtime в журнале (run.started/completed/failed), этот
// конструктор не нужен: они читаются проекцией FromObservation.
func RunEvent(eventType string, at time.Time, runID string, actor Actor, payload map[string]any) ExecutionEvent {
	out := map[string]any{}
	for key, value := range payload {
		out[key] = value
	}
	return ExecutionEvent{
		EventID:     EventID(eventType, runID, at),
		EventType:   eventType,
		Timestamp:   at.UTC(),
		Source:      Source{Component: ComponentAgentRuntime},
		Correlation: Correlation{RunID: runID},
		Actor:       actor,
		Payload:     out,
		Severity:    defaultSeverity(eventType),
		Observation: Observation{Method: MethodAdapter, Confidence: ConfidenceReported},
	}
}
