// Package activity — Unified Activity Event Protocol (docs/agent-observability.md
// §3) и агрегированное состояние запуска (§4.3). Нормализация событий журнала
// наблюдений (temporality.event/1) в единый протокол и свёртка в Activity
// Snapshot — достоверный слой наблюдаемости поверх существующего хранилища
// (§4.1: отдельная база не создаётся, порядок и дедупликация — журнал).
package activity

import (
	"encoding/json"
	"fmt"
	"time"
)

// Schema — версия протокола: новые типы событий не ломают старые клиенты
// (§3.1 «Схема должна быть версионируемой»).
const Schema = "temporality.activity/1"

// Visibility — уровень видимости события (§3.1, словарь §14:
// user|team|internal|restricted). Семантика доступа — в visibility.go
// (NormalizeVisibility/VisibleTo/FilterVisible).
type Visibility string

const (
	// VisibilityUser — доступно пользователю: Activity UI показывает всегда.
	VisibilityUser Visibility = "user"
	// VisibilityTeam — доступно участникам команды. Полноценной модели
	// членства команды в системе нет: team-события показываются в пределах
	// ACL рана наравне с user (доступ к run — текущая граница «команды»).
	// Ограничение задокументировано: при появлении модели членства фильтр
	// нужно сузить в FilterVisible/VisibleTo.
	VisibilityTeam Visibility = "team"
	// VisibilityInternal — только внутренние сервисы (шум эксплуатации): в
	// пользовательской ленте скрыто, остаётся в журнале и в раскрытии трассы.
	VisibilityInternal Visibility = "internal"
	// VisibilityRestricted — только при специальных полномочиях (§14):
	// сервер не отдаёт событие читателю без допуска, UI скрывает его как
	// raw-данные.
	VisibilityRestricted Visibility = "restricted"
	// VisibilityDebug — уровень до приведения словаря к §14.
	//
	// Deprecated: принимается для обратной совместимости и нормализуется в
	// VisibilityInternal (NormalizeVisibility); новые события debug не
	// назначают.
	VisibilityDebug Visibility = "debug"
)

// Event — событие Unified Activity Protocol (§3.1). Структура поверх журнала
// наблюдений: event_id/run_id/parent/timestamp приходят оттуда, sequence
// назначается нормализатором (устойчивый порядок внутри run), activity/targets
// извлекаются из data по §3.3–3.4.
type Event struct {
	EventID       string          `json:"event_id"`
	RunID         string          `json:"run_id"`
	Sequence      int             `json:"sequence"`
	ParentEventID string          `json:"parent_event_id,omitempty"`
	Timestamp     time.Time       `json:"timestamp"`
	Type          string          `json:"type"`
	Source        string          `json:"source"`
	AgentID       string          `json:"agent_id,omitempty"`
	TaskID        string          `json:"task_id,omitempty"`
	Data          json.RawMessage `json:"data,omitempty"`
	Visibility    Visibility      `json:"visibility"`
	Metadata      json.RawMessage `json:"metadata,omitempty"`
	// Activity — семантическая структура деятельности (§3.3).
	Activity *Activity `json:"activity,omitempty"`
	// Targets — целевые объекты, с которыми работает агент (§3.4).
	Targets []Target `json:"targets,omitempty"`
}

// Activity — семантическое описание деятельности (§3.3). Описание — на языке
// интерфейса пользователя (§3.3: русский/английский первой версии).
type Activity struct {
	ID          string  `json:"id"`
	Category    string  `json:"category"`
	Label       string  `json:"label"`
	Description string  `json:"description,omitempty"`
	Status      string  `json:"status"`
	Confidence  float64 `json:"confidence,omitempty"`
	// Source — ранг источника описания (§5.2 «Приоритет источников»):
	// факты runtime важнее заявлений модели и summarizer'а.
	Source string `json:"source,omitempty"`
	// Evidence — события, подтверждающие описание (§5.1 «ссылка на
	// подтверждающие события»).
	Evidence []string `json:"evidence,omitempty"`
}

// Источники описаний (§5.2): порядок перечисления — убывание приоритета
// (фактические события важнее семантических аннотаций).
const (
	SourceRuntime    = "runtime"
	SourceHarness    = "harness"
	SourceValidator  = "validator"
	SourceModel      = "model"
	SourceSummarizer = "summarizer"
)

// SourceRank — приоритет источника описания (§5.2): меньше — ближе к фактам.
// Неизвестный источник читается как заявление модели (самый низкий приоритет
// у проверяемых заявлений).
func SourceRank(source string) int {
	switch source {
	case SourceRuntime:
		return 1
	case SourceHarness:
		return 2
	case SourceValidator:
		return 3
	case SourceModel, SourceSummarizer:
		return 4
	default:
		return 4
	}
}

// Категории активности (§3.3). Расширяемы: неизвестная категория валидна.
const (
	CategoryPlanning      = "planning"
	CategoryResearch      = "research"
	CategoryAnalysis      = "analysis"
	CategoryExecution     = "execution"
	CategoryValidation    = "validation"
	CategoryCommunication = "communication"
	CategoryWaiting       = "waiting"
	CategoryRecovery      = "recovery"
	CategoryCompleted     = "completed"
)

// Статусы активности и целевых объектов (§3.3–3.4).
const (
	StatusRunning   = "running"
	StatusCompleted = "completed"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
	StatusSkipped   = "skipped"
)

// Target — целевой объект события (§3.4): тип/идентификатор/операция/статус.
// Типы и операции расширяемы («Схема должна допускать дополнительные типы»).
type Target struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Operation string `json:"operation,omitempty"`
	Status    string `json:"status,omitempty"`
}

// Типы целевых объектов (§3.4).
const (
	TargetFile          = "file"
	TargetDirectory     = "directory"
	TargetRepository    = "repository"
	TargetDocument      = "document"
	TargetDatabase      = "database"
	TargetDatabaseTable = "database_table"
	TargetAPI           = "api"
	TargetURL           = "url"
	TargetArtifact      = "artifact"
	TargetTask          = "task"
	TargetAgent         = "agent"
	TargetProcess       = "process"
	TargetService       = "service"
	TargetCustom        = "custom"
)

// Операции над целевыми объектами (§3.4).
const (
	OpRead        = "read"
	OpCreate      = "create"
	OpUpdate      = "update"
	OpDelete      = "delete"
	OpExecute     = "execute"
	OpSearch      = "search"
	OpValidate    = "validate"
	OpCommunicate = "communicate"
	OpCustom      = "custom"
)

// Словарь типов событий (§3.2). Словарь открытый: неизвестные типы валидны
// и проходят через нормализатор как есть.
const (
	// Lifecycle
	RunStarted   = "run.started"
	RunUpdated   = "run.updated"
	RunPaused    = "run.paused"
	RunResumed   = "run.resumed"
	RunCompleted = "run.completed"
	RunFailed    = "run.failed"
	RunCancelled = "run.cancelled"

	// Activity
	ActivityStarted   = "activity.started"
	ActivityUpdated   = "activity.updated"
	ActivityCompleted = "activity.completed"
	ActivityFailed    = "activity.failed"
	ActivityAbandoned = "activity.abandoned"

	// Planning
	PlanCreated       = "plan.created"
	PlanUpdated       = "plan.updated"
	PlanStepStarted   = "plan.step.started"
	PlanStepCompleted = "plan.step.completed"
	PlanStepFailed    = "plan.step.failed"
	PlanStepSkipped   = "plan.step.skipped"

	// Execution Graph
	NodeCreated   = "node.created"
	NodeUpdated   = "node.updated"
	NodeCompleted = "node.completed"
	NodeFailed    = "node.failed"
	NodeCancelled = "node.cancelled"
	EdgeCreated   = "edge.created"
	EdgeRemoved   = "edge.removed"

	// Research и Analysis
	HypothesisCreated   = "hypothesis.created"
	HypothesisConfirmed = "hypothesis.confirmed"
	HypothesisRejected  = "hypothesis.rejected"
	HypothesisRevised   = "hypothesis.revised"
	FindingCreated      = "finding.created"
	FindingUpdated      = "finding.updated"

	// Artifacts
	ArtifactCreated   = "artifact.created"
	ArtifactUpdated   = "artifact.updated"
	ArtifactDeleted   = "artifact.deleted"
	ArtifactValidated = "artifact.validated"

	// Tools и Sandbox
	ToolStarted      = "tool.started"
	ToolCompleted    = "tool.completed"
	ToolFailed       = "tool.failed"
	ProcessStarted   = "process.started"
	ProcessCompleted = "process.completed"
	ProcessFailed    = "process.failed"
	ResourceAccessed = "resource.accessed"
	ResourceModified = "resource.modified"
	NetworkRequested = "network.requested"
	NetworkBlocked   = "network.blocked"

	// Health
	HealthChanged         = "health.changed"
	HealthAnomalyDetected = "health.anomaly_detected"
	HealthRecovered       = "health.recovered"

	// HITL
	HumanInputRequired    = "human.input_required"
	HumanInputReceived    = "human.input_received"
	HumanApprovalRequired = "human.approval_required"
	HumanApproved         = "human.approved"
	HumanRejected         = "human.rejected"
	HumanIntervention     = "human.intervention"

	// Budget
	BudgetUpdated  = "budget.updated"
	BudgetWarning  = "budget.warning"
	BudgetExceeded = "budget.exceeded"
)

// Validate проверяет обязательные поля и перечисления события (§3.1):
// расширяемые словари (категории, типы объектов, операции, типы событий)
// не проверяются на принадлежность — только enum-поля с закрытым списком.
func (e Event) Validate() error {
	switch {
	case e.EventID == "":
		return fmt.Errorf("event_id is required")
	case e.RunID == "":
		return fmt.Errorf("run_id is required")
	case e.Timestamp.IsZero():
		return fmt.Errorf("timestamp is required")
	case e.Type == "":
		return fmt.Errorf("type is required")
	case e.Source == "":
		return fmt.Errorf("source is required")
	}
	switch e.Visibility {
	case VisibilityUser, VisibilityTeam, VisibilityInternal, VisibilityRestricted, VisibilityDebug:
	default:
		return fmt.Errorf("unknown visibility %q", e.Visibility)
	}
	if e.Activity != nil && e.Activity.Label == "" && e.Activity.ID == "" {
		return fmt.Errorf("activity requires id or label")
	}
	for _, target := range e.Targets {
		if target.Type == "" || target.ID == "" {
			return fmt.Errorf("target requires type and id")
		}
	}
	return nil
}
