// Package execstream — Execution Event Stream (docs/execution-control-plane.md
// §4): нормализованная событийная модель исполнения для всех представлений ECP.
//
// Хранение — существующий журнал наблюдений Temporality (§19.4): второй
// механизм хранения истории не создаётся. Логическая структура §4.2
// проецируется в observation.Event (temporality.event/1) и обратно, поэтому
// события потока живут в одном журнале с run.*/tool.* и читаются теми же
// курсорными механизмами (desktop-events, observations API).
package execstream

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/temporality-project/temporality/observation"
)

// Уровни важности (§4.2).
const (
	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

// Способы наблюдения (§2.5): что именно видело событие. Словарь совмещает
// прежние способы (dispatcher/adapter/detector/supervisor) и источники §6.1
// (docs/uee-execution-control-fixes.md): событие обязано честно называть, кто
// его наблюдал — Dispatcher, адаптер, Desktop Connector, Runtime, агент
// (заявление), модель (вывод) или внешняя система.
const (
	// MethodDispatcher — непосредственно зафиксировано Dispatcher.
	MethodDispatcher = "dispatcher"
	// MethodAdapter — сообщено адаптером (мост, SSH, connector).
	MethodAdapter = "adapter"
	// MethodDetector — обнаружено дополнительным средством наблюдения.
	MethodDetector = "detector"
	// MethodSupervisor — вывод/предположение Supervisor.
	MethodSupervisor = "supervisor"
	// Словарь источников §6.1: Runtime (исполнитель сам зафиксировал факт),
	// Desktop Connector (мост узла), агент (заявлено агентом), модель
	// (выведено моделью), внешняя система.
	MethodRuntime          = "runtime"
	MethodDesktopConnector = "desktop_connector"
	MethodAgent            = "agent"
	MethodModel            = "model"
	MethodExternal         = "external"
)

// validObservationMethods — закрытый словарь способов наблюдения (Validate).
var validObservationMethods = map[string]bool{
	MethodDispatcher: true, MethodAdapter: true, MethodDetector: true,
	MethodSupervisor: true, MethodRuntime: true, MethodDesktopConnector: true,
	MethodAgent: true, MethodModel: true, MethodExternal: true,
}

// Уровни достоверности (§2.5).
const (
	// ConfidenceConfirmed — подтверждённый факт (запись/переход состояния).
	ConfidenceConfirmed = "confirmed"
	// ConfidenceReported — сообщено участником, без независимого подтверждения.
	ConfidenceReported = "reported"
	// ConfidenceInferred — аналитический вывод (может быть неверным).
	ConfidenceInferred = "inferred"
)

// Источники событий (§4.1): component — компонент Temporality, adapter —
// конкретный адаптер исполнения (§4.2).
const (
	ComponentAgentRuntime   = "agent_runtime"
	ComponentDispatcher     = "execution_dispatcher"
	ComponentTargetRegistry = "execution_target_registry"
	ComponentSessionManager = "session_manager"
	ComponentMandateService = "mandate_service"
	ComponentPolicyEngine   = "policy_engine"
	ComponentIntervention   = "intervention_service"
	ComponentSupervisor     = "supervisor"
)

// Адаптеры исполнения.
const (
	AdapterDesktopConnector = "desktop_connector"
	AdapterSSH              = "ssh"
	AdapterNative           = "native"
)

// reservedDataKeys — ключи Data, занятые проекцией §4.2. Payload не должен их
// использовать: они перезаписываются полями события при записи и вырезаются
// обратно при чтении.
var reservedDataKeys = []string{
	"target_id", "workspace_id", "mandate_id", "session_id", "operation_id",
	"severity", "observation_method", "observation_confidence",
}

// Source — источник события (§4.2).
type Source struct {
	// Component — компонент Temporality (execution_dispatcher, ...).
	Component string `json:"component"`
	// Adapter — адаптер исполнения (desktop_connector, ssh); пусто, если не применим.
	Adapter string `json:"adapter,omitempty"`
}

// Correlation — идентификаторы связанных объектов (§4.3): заполняются все,
// которые применимы к событию.
type Correlation struct {
	RunID       string `json:"run_id,omitempty"`
	TargetID    string `json:"target_id,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	MandateID   string `json:"mandate_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	OperationID string `json:"operation_id,omitempty"`
}

// Actor — инициатор (§4.2): agent | user | system.
type Actor struct {
	Type string `json:"type,omitempty"`
	ID   string `json:"id,omitempty"`
}

// Observation — слой наблюдения (§2.5): как событие узнали и насколько ему
// можно верить. Обязателен: событие без способа наблюдения не отличимо от
// слуха.
type Observation struct {
	Method     string `json:"method"`
	Confidence string `json:"confidence"`
}

// EvidenceRef — ссылка на дополнительные Evidence (§4.3, §19.4).
type EvidenceRef struct {
	Ref  string `json:"ref"`
	Type string `json:"type,omitempty"`
}

// ExecutionEvent — логическая структура события потока (§4.2). Не отдельное
// хранилище: это проекция строки журнала наблюдений (см. ToObservation /
// FromObservation).
type ExecutionEvent struct {
	EventID   string    `json:"event_id"`
	EventType string    `json:"event_type"`
	Timestamp time.Time `json:"timestamp"`
	// ReceivedAt — момент получения (§4.6): у отстающих адаптеров отличается
	// от времени факта и участвует в кортеж-курсоре.
	ReceivedAt   *time.Time     `json:"received_at,omitempty"`
	Source       Source         `json:"source"`
	Correlation  Correlation    `json:"correlation"`
	Actor        Actor          `json:"actor"`
	Payload      map[string]any `json:"payload,omitempty"`
	Severity     string         `json:"severity"`
	EvidenceRefs []EvidenceRef  `json:"evidence_refs,omitempty"`
	Observation  Observation    `json:"observation"`
}

// Validate — требования §4.3 к событию: уникальный ID, метка времени, источник,
// тип из словаря, уровень важности и слой наблюдения.
func (e ExecutionEvent) Validate() error {
	if strings.TrimSpace(e.EventID) == "" {
		return errors.New("event_id is required")
	}
	if !IsKnownType(e.EventType) {
		return fmt.Errorf("unsupported execution event type %q", e.EventType)
	}
	if e.Timestamp.IsZero() {
		return errors.New("timestamp is required")
	}
	if strings.TrimSpace(e.Source.Component) == "" {
		return errors.New("source.component is required")
	}
	switch e.Severity {
	case SeverityInfo, SeverityWarning, SeverityCritical:
	default:
		return fmt.Errorf("severity must be %s, %s or %s", SeverityInfo, SeverityWarning, SeverityCritical)
	}
	switch e.Observation.Method {
	case MethodDispatcher, MethodAdapter, MethodDetector, MethodSupervisor:
	default:
		if !validObservationMethods[e.Observation.Method] {
			return fmt.Errorf("observation.method must name the observer (dispatcher, adapter, detector, supervisor, runtime, desktop_connector, agent, model, external)")
		}
	}
	switch e.Observation.Confidence {
	case ConfidenceConfirmed, ConfidenceReported, ConfidenceInferred:
	default:
		return fmt.Errorf("observation.confidence must be %s, %s or %s",
			ConfidenceConfirmed, ConfidenceReported, ConfidenceInferred)
	}
	for i, ref := range e.EvidenceRefs {
		if strings.TrimSpace(ref.Ref) == "" {
			return fmt.Errorf("evidence_refs[%d].ref is required", i)
		}
	}
	return nil
}

// ToObservation проецирует событие в строку журнала temporality.event/1
// (§19.4). Маппинг:
//
//	event_id    → EventID      уникальность/дедупликация (source_id, event_id)
//	event_type  → Type
//	timestamp   → OccurredAt   (+ ReceivedAt для отстающих адаптеров, §4.6)
//	source      → Source{ID: component, Integration: adapter|component}
//	correlation → Context.Run=run_id, Context.Project/Task из payload
//	            + Data{target_id, workspace_id, mandate_id, session_id, operation_id}
//	actor       → Context.Actor
//	payload     → Data (с зарезервированными ключами корреляции)
//	severity    → Data.severity
//	observation → Data.observation_method / Data.observation_confidence
//	evidence    → Evidence
//
// receivedAt — момент получения журналом (у нулевого берётся now).
func (e ExecutionEvent) ToObservation(receivedAt time.Time) (observation.Event, error) {
	if err := e.Validate(); err != nil {
		return observation.Event{}, err
	}
	integration := e.Source.Adapter
	if integration == "" {
		integration = e.Source.Component
	}
	received := e.ReceivedAt
	if received == nil {
		value := receivedAt.UTC()
		received = &value
	}
	data := map[string]any{}
	for key, value := range e.Payload {
		data[key] = value
	}
	if e.Correlation.TargetID != "" {
		data["target_id"] = e.Correlation.TargetID
	}
	if e.Correlation.WorkspaceID != "" {
		data["workspace_id"] = e.Correlation.WorkspaceID
	}
	if e.Correlation.MandateID != "" {
		data["mandate_id"] = e.Correlation.MandateID
	}
	if e.Correlation.SessionID != "" {
		data["session_id"] = e.Correlation.SessionID
	}
	if e.Correlation.OperationID != "" {
		data["operation_id"] = e.Correlation.OperationID
	}
	data["severity"] = e.Severity
	data["observation_method"] = e.Observation.Method
	data["observation_confidence"] = e.Observation.Confidence

	evidence := make([]observation.Evidence, 0, len(e.EvidenceRefs))
	for _, ref := range e.EvidenceRefs {
		evidence = append(evidence, observation.Evidence{Ref: ref.Ref, Type: ref.Type})
	}
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    e.EventID,
		OccurredAt: e.Timestamp.UTC(),
		ReceivedAt: received.UTC(),
		Source: observation.Source{
			ID: e.Source.Component, Integration: integration, Version: "1",
		},
		Context: observation.Context{
			Project: stringValue(e.Payload, "project"),
			Run:     e.Correlation.RunID,
			Task:    stringValue(e.Payload, "task_id"),
			Actor:   observation.Actor{ID: e.Actor.ID, Type: e.Actor.Type},
		},
		Type:     e.EventType,
		Data:     data,
		Evidence: evidence,
	}, nil
}

// FromObservation — обратная проекция строки журнала в Execution Event.
// Чужие события журнала (run.* Agent Runtime, tool.* моста исполнения) читаются
// тем же способом: недостающий слой наблюдения получает честные значения по
// умолчанию (adapter/reported), производная важность — по типу.
func FromObservation(ev observation.Event) ExecutionEvent {
	component := ev.Source.ID
	adapter := ev.Source.Integration
	if adapter == component {
		// Интеграция-заглушка при отсутствии адаптера (см. ToObservation).
		adapter = ""
	}
	data := map[string]any{}
	for key, value := range ev.Data {
		data[key] = value
	}
	correlation := Correlation{
		RunID:       ev.Context.Run,
		TargetID:    takeString(data, "target_id"),
		WorkspaceID: takeString(data, "workspace_id"),
		MandateID:   takeString(data, "mandate_id"),
		SessionID:   takeString(data, "session_id"),
		OperationID: takeString(data, "operation_id"),
	}
	severity := takeString(data, "severity")
	if !validSeverity(severity) {
		severity = defaultSeverity(ev.Type)
	}
	observationLayer := Observation{
		Method:     takeString(data, "observation_method"),
		Confidence: takeString(data, "observation_confidence"),
	}
	if !validObservationMethods[observationLayer.Method] {
		observationLayer.Method = MethodAdapter
	}
	switch observationLayer.Confidence {
	case ConfidenceConfirmed, ConfidenceReported, ConfidenceInferred:
	default:
		observationLayer.Confidence = ConfidenceReported
	}
	if data == nil {
		data = map[string]any{}
	}
	if stringValue(data, "project") == "" && ev.Context.Project != "" {
		data["project"] = ev.Context.Project
	}
	if stringValue(data, "task_id") == "" && ev.Context.Task != "" {
		data["task_id"] = ev.Context.Task
	}
	refs := make([]EvidenceRef, 0, len(ev.Evidence))
	for _, evidence := range ev.Evidence {
		refs = append(refs, EvidenceRef{Ref: evidence.Ref, Type: evidence.Type})
	}
	var receivedAt *time.Time
	if !ev.ReceivedAt.IsZero() {
		value := ev.ReceivedAt.UTC()
		receivedAt = &value
	}
	return ExecutionEvent{
		EventID:      ev.EventID,
		EventType:    ev.Type,
		Timestamp:    ev.OccurredAt,
		ReceivedAt:   receivedAt,
		Source:       Source{Component: component, Adapter: adapter},
		Correlation:  correlation,
		Actor:        Actor{Type: ev.Context.Actor.Type, ID: ev.Context.Actor.ID},
		Payload:      data,
		Severity:     severity,
		EvidenceRefs: refs,
		Observation:  observationLayer,
	}
}

func validSeverity(value string) bool {
	switch value {
	case SeverityInfo, SeverityWarning, SeverityCritical:
		return true
	}
	return false
}

// takeString вырезает строковый ключ из Data (зарезервированные ключи
// корреляции не остаются в payload).
func takeString(data map[string]any, key string) string {
	value := stringValue(data, key)
	delete(data, key)
	return value
}

func stringValue(data map[string]any, key string) string {
	value, _ := data[key].(string)
	return strings.TrimSpace(value)
}
