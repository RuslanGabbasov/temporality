package main

// Go-зеркало доменных типов Desktop-протокола `temporality.desktop/1`
// (desktop/crates/protocol и desktop/ui/src/api/types.ts). JSON — snake_case,
// как в конверте temporality.event/1.

import (
	"encoding/json"
	"time"
)

// ---------------------------------------------------------------------------
// Снимок состояния
// ---------------------------------------------------------------------------

type desktopStateSnapshot struct {
	TakenAt           time.Time                 `json:"taken_at"`
	Person            *desktopPerson            `json:"person,omitempty"`
	Tasks             []desktopTask             `json:"tasks"`
	Projects          []desktopProject          `json:"projects"`
	Workspaces        []desktopWorkspace        `json:"workspaces"`
	Goals             []desktopGoal             `json:"goals"`
	CalendarEvents    []desktopCalendarEvent    `json:"calendar_events"`
	TimeBlocks        []desktopTimeBlock        `json:"time_blocks"`
	Inbox             []desktopInboxItem        `json:"inbox"`
	AgentTasks        []desktopAgentTask        `json:"agent_tasks"`
	Agents            []desktopAgent            `json:"agents"`
	Artifacts         []desktopArtifact         `json:"artifacts"`
	HitlRequests      []desktopHitlRequestCtx   `json:"hitl_requests"`
	Mandates          []desktopMandate          `json:"mandates"`
	ExecutionNodes    []desktopExecutionNode    `json:"execution_nodes"`
	ExecutionSessions []desktopExecutionSession `json:"execution_sessions"`
	Notifications     []desktopNotification     `json:"notifications"`
	EventCursor       string                    `json:"event_cursor,omitempty"`
}

type desktopPerson struct {
	ID           string `json:"id"`
	DisplayName  string `json:"display_name"`
	Email        string `json:"email,omitempty"`
	Availability string `json:"availability"`
}

// ---------------------------------------------------------------------------
// Задачи / проекты / workspace
// ---------------------------------------------------------------------------

type desktopTask struct {
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	Description     string     `json:"description,omitempty"`
	Status          string     `json:"status"`
	Priority        string     `json:"priority"`
	DueAt           *time.Time `json:"due_at,omitempty"`
	ScheduledAt     *time.Time `json:"scheduled_at,omitempty"`
	EstimateMinutes *int       `json:"estimate_minutes,omitempty"`
	Assignee        string     `json:"assignee,omitempty"`
	ProjectID       string     `json:"project_id,omitempty"`
	WorkspaceIDs    []string   `json:"workspace_ids"`
	// Team OS контекст (docs/team-os.md §6): цель и этап задачи.
	GoalID               string                 `json:"goal_id,omitempty"`
	StageID              string                 `json:"stage_id,omitempty"`
	DelegatedAgentID     string                 `json:"delegated_agent_id,omitempty"`
	DelegatedAgentTaskID string                 `json:"delegated_agent_task_id,omitempty"`
	Source               *desktopExternalSource `json:"source,omitempty"`
	CreatedAt            time.Time              `json:"created_at"`
	UpdatedAt            time.Time              `json:"updated_at"`
	Version              int64                  `json:"version,omitempty"`
	CompletedAt          *time.Time             `json:"completed_at,omitempty"`
	Recurrence           *desktopRecurrence     `json:"recurrence,omitempty"`
}

// desktopRecurrence — правило повторяющегося обязательства (§3.5): следующий
// выпуск серии (next_due_at) порождает дочернюю задачу-экземпляр.
type desktopRecurrence struct {
	Frequency   string     `json:"frequency"`
	Interval    *int       `json:"interval,omitempty"`
	ByWeekday   []string   `json:"by_weekday,omitempty"`
	Until       *time.Time `json:"until,omitempty"`
	Occurrences *int       `json:"occurrences,omitempty"`
	NextDueAt   *time.Time `json:"next_due_at,omitempty"`
}

type desktopExternalSource struct {
	System     string `json:"system"`
	ExternalID string `json:"external_id"`
	URL        string `json:"url,omitempty"`
}

type desktopProject struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Outcome     string     `json:"outcome,omitempty"`
	Members     []string   `json:"members"`
	DueAt       *time.Time `json:"due_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type desktopWorkspace struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Purpose         string `json:"purpose,omitempty"`
	ExpectedOutcome string `json:"expected_outcome,omitempty"`
	OwnerID         string `json:"owner_id,omitempty"`
	// Status — жизненный цикл Team OS (§4.2): active | archived.
	Status  string                   `json:"status,omitempty"`
	Members []desktopWorkspaceMember `json:"members"`
	GoalIDs []string                 `json:"goal_ids"`
	TaskIDs []string                 `json:"task_ids"`
	// StageIDs — этапы workspace (§8); порядок = позиция этапа.
	StageIDs []string `json:"stage_ids,omitempty"`
	// Progress считается сервером по статистике задач (§14.4); nil = задач нет.
	Progress  *float32  `json:"progress,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type desktopWorkspaceMember struct {
	PersonID    string `json:"person_id"`
	Role        string `json:"role"`
	DisplayName string `json:"display_name,omitempty"`
}

type desktopGoal struct {
	ID          string     `json:"id"`
	WorkspaceID string     `json:"workspace_id"`
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	Status      string     `json:"status"`
	DueAt       *time.Time `json:"due_at,omitempty"`
	Progress    *float32   `json:"progress,omitempty"`
	UpdatedAt   time.Time  `json:"updated_at"`
	// Team OS расширения (docs/team-os.md §5.2): рабочая модель цели.
	OwnerID      string `json:"owner_id,omitempty"`
	Priority     string `json:"priority,omitempty"`
	ParentGoalID string `json:"parent_goal_id,omitempty"`
	// SagaID — связь с исполнительным представлением (сага); SagaID у легаси-целей
	// (только сага) совпадает с ID.
	SagaID string `json:"saga_id,omitempty"`
	// ProgressKind — как считается прогресс: criteria | tasks | manual (§5.2).
	ProgressKind string                 `json:"progress_kind,omitempty"`
	Criteria     []desktopGoalCriterion `json:"criteria,omitempty"`
	// CreatedAt — указатель: легаси saga-only цели времени создания не несут.
	CreatedAt *time.Time `json:"created_at,omitempty"`
	TaskIDs   []string   `json:"task_ids,omitempty"`
}

// desktopGoalCriterion — критерий достижения цели (§5.2).
type desktopGoalCriterion struct {
	ID      string  `json:"id"`
	Kind    string  `json:"kind"` // checkbox | count | percent
	Title   string  `json:"title"`
	Weight  float64 `json:"weight"`
	Done    bool    `json:"done"`
	Current float64 `json:"current,omitempty"`
	Target  float64 `json:"target,omitempty"`
}

// desktopUser — участник для выбора исполнителя (делегирование человеку).
type desktopUser struct {
	ID           string `json:"id"`
	DisplayName  string `json:"display_name"`
	Email        string `json:"email,omitempty"`
	Availability string `json:"availability"`
}

// ---------------------------------------------------------------------------
// Календарь / time blocking
// ---------------------------------------------------------------------------

type desktopCalendarEvent struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	AllDay     bool      `json:"all_day"`
	CalendarID string    `json:"calendar_id"`
	Location   string    `json:"location,omitempty"`
	MeetingURL string    `json:"meeting_url,omitempty"`
	Recurring  bool      `json:"recurring"`
}

type desktopTimeBlock struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	TaskID     string    `json:"task_id,omitempty"`
	CalendarID string    `json:"calendar_id,omitempty"`
	Focus      bool      `json:"focus"`
	Kind       string    `json:"kind,omitempty"`
	Note       string    `json:"note,omitempty"`
}

type desktopCalendarConflict struct {
	Kind           string    `json:"kind"`
	Subject        string    `json:"subject"`
	Start          time.Time `json:"start"`
	End            time.Time `json:"end"`
	OverlappingIDs []string  `json:"overlapping_ids"`
	Message        string    `json:"message"`
}

type desktopPlanningSuggestion struct {
	ID                string   `json:"id"`
	Kind              string   `json:"kind"`
	Summary           string   `json:"summary"`
	Rationale         string   `json:"rationale,omitempty"`
	TargetIDs         []string `json:"target_ids"`
	RequiresAuthority bool     `json:"requires_authority"`
}

// ---------------------------------------------------------------------------
// Inbox
// ---------------------------------------------------------------------------

type desktopInboxItem struct {
	ID              string              `json:"id"`
	Source          desktopInboxSource  `json:"source"`
	SourceKind      string              `json:"source_kind,omitempty"`
	SourceRef       string              `json:"source_ref,omitempty"`
	SourceTitle     string              `json:"source_title,omitempty"`
	Title           string              `json:"title"`
	Body            string              `json:"body,omitempty"`
	Classification  string              `json:"classification"`
	ReceivedAt      time.Time           `json:"received_at"`
	State           string              `json:"state"`
	TriageHints     []desktopTriageHint `json:"triage_hints"`
	ExtractedTaskID string              `json:"extracted_task_id,omitempty"`
}

// desktopInboxSource — источник Inbox в форме протокола (serde tag = kind).
type desktopInboxSource struct {
	Kind        string `json:"kind"`
	AgentID     string `json:"agent_id,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
}

type desktopTriageHint struct {
	Kind       string     `json:"kind"`
	Value      string     `json:"value"`
	Confidence *float32   `json:"confidence,omitempty"`
	DueAt      *time.Time `json:"due_at,omitempty"`
}

// ---------------------------------------------------------------------------
// Агенты
// ---------------------------------------------------------------------------

type desktopAgent struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Model       string `json:"model,omitempty"`
	Status      string `json:"status,omitempty"`
}

type desktopAgentTask struct {
	ID             string   `json:"id"`
	AgentID        string   `json:"agent_id"`
	SagaID         string   `json:"saga_id,omitempty"`
	SourceTaskID   string   `json:"source_task_id,omitempty"`
	WorkspaceID    string   `json:"workspace_id,omitempty"`
	Title          string   `json:"title"`
	Status         string   `json:"status"`
	Stage          string   `json:"stage,omitempty"`
	ExpectedResult string   `json:"expected_result,omitempty"`
	BlockedReason  string   `json:"blocked_reason,omitempty"`
	Progress       *float32 `json:"progress,omitempty"`
	// Turns — число завершённых ходов рана: компактный сигнал прогресса
	// карточки запуска в диалоге (§5).
	Turns       int        `json:"turns,omitempty"`
	ArtifactIDs []string   `json:"artifact_ids"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

type desktopDialogMessage struct {
	ID            string    `json:"id"`
	Role          string    `json:"role"`
	Content       string    `json:"content"`
	CreatedAt     time.Time `json:"created_at"`
	Done          bool      `json:"done"`
	AttachmentIDs []string  `json:"attachment_ids"`
	LinkedTaskIDs []string  `json:"linked_task_ids"`
	CorrelationID string    `json:"correlation_id,omitempty"`
	// Kind различает служебные сообщения: turn — прогресс хода (лента
	// активности в UI), turn_failed — сбой хода (видимое сообщение).
	Kind string `json:"kind,omitempty"`
	// Event + Data — сырое событие журнала (tool.* / human.* / прочие):
	// UI форматирует его общей семантикой ui-core (formatStreamEvent),
	// как веб-клиент; kind говорит, каким блоком его показать.
	Event string         `json:"event,omitempty"`
	Data  map[string]any `json:"data,omitempty"`
}

type desktopAgentActivity struct {
	AgentID     string    `json:"agent_id"`
	AgentTaskID string    `json:"agent_task_id,omitempty"`
	OccurredAt  time.Time `json:"occurred_at"`
	Kind        string    `json:"kind"`
	Summary     string    `json:"summary"`
	Detail      string    `json:"detail,omitempty"`
}

// ---------------------------------------------------------------------------
// Артефакты
// ---------------------------------------------------------------------------

type desktopArtifact struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mime_type,omitempty"`
	// Content — тело документа (текст или base64 для бинарных вложений).
	// Заполняется только в GET по id: списки контент не тащат.
	Content        string                   `json:"content,omitempty"`
	SizeBytes      *int64                   `json:"size_bytes,omitempty"`
	CreatedAt      time.Time                `json:"created_at"`
	CreatedBy      string                   `json:"created_by,omitempty"`
	CurrentVersion string                   `json:"current_version"`
	Versions       []desktopArtifactVersion `json:"versions"`
	AgentTaskID    string                   `json:"agent_task_id,omitempty"`
	TaskID         string                   `json:"task_id,omitempty"`
	ReviewState    string                   `json:"review_state"`
}

type desktopArtifactVersion struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Hash    string `json:"content_hash,omitempty"`
	Summary string `json:"summary,omitempty"`
	// Content — тело версии (для диффа и просмотра истории).
	Content   string    `json:"content,omitempty"`
	Status    string    `json:"status,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ---------------------------------------------------------------------------
// HITL
// ---------------------------------------------------------------------------

type desktopHitlRequest struct {
	ID                string   `json:"id"`
	Requester         string   `json:"requester"`
	Reason            string   `json:"reason"`
	EffectSummary     string   `json:"effect_summary"`
	AffectedResources []string `json:"affected_resources"`
	Risks             []string `json:"risks"`
	ReviewerSummaries []string `json:"reviewer_summaries"`
	OnReject          string   `json:"on_reject,omitempty"`
	GrantsPermission  string   `json:"grants_permission,omitempty"`
	Risk              string   `json:"risk"`
	ToolRequestID     string   `json:"tool_request_id,omitempty"`
	RunID             string   `json:"run_id,omitempty"`
	OperationID       string   `json:"operation_id,omitempty"`
	// Team OS контекст (docs/team-os.md §11.2): привязка запроса к объектам.
	WorkspaceID string     `json:"workspace_id,omitempty"`
	GoalID      string     `json:"goal_id,omitempty"`
	TaskID      string     `json:"task_id,omitempty"`
	ArtifactID  string     `json:"artifact_id,omitempty"`
	// Рабочая сессия, в контексте которой возник запрос (§5.2 переработки
	// Desktop): человеку важно, К КАКОЙ работе относится вопрос, и откуда его
	// открывать в полном контексте (§5.4).
	SessionID    string `json:"session_id,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
	// Совместная обработка (§9.5 переработки Desktop): запрос команды может
	// закрыть любой участник, и остальные должны видеть, кто именно это
	// сделал — иначе человек отвечает на уже разобранный вопрос и не
	// понимает, почему его ответ не принят.
	AnsweredBy string     `json:"answered_by,omitempty"`
	AnsweredAt *time.Time `json:"answered_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	Deadline   *time.Time `json:"deadline,omitempty"`
	Critical   bool       `json:"critical"`
}

type desktopHitlRequestCtx struct {
	Request desktopHitlRequest `json:"request"`
	State   string             `json:"state"`
}

type desktopHitlDecision struct {
	RequestID string         `json:"request_id"`
	Decision  string         `json:"decision"`
	DecidedBy string         `json:"decided_by"`
	DecidedAt time.Time      `json:"decided_at"`
	Comment   string         `json:"comment,omitempty"`
	Reason    string         `json:"reason,omitempty"`
	Response  string         `json:"response,omitempty"`
	Values    map[string]any `json:"values,omitempty"`
}

// desktopMandate — мандат автономии (§9 Budget of Autonomy): область
// действия и карта лимитов; дочерний мандат не шире родителя.
type desktopMandate struct {
	ID        string              `json:"id"`
	Scope     desktopMandateScope `json:"scope"`
	ScopeKind string              `json:"scope_kind,omitempty"`
	ScopeID   string              `json:"scope_id,omitempty"`
	Limits    map[string]any      `json:"limits"`
	IssuedBy  string              `json:"issued_by"`
	ParentID  string              `json:"parent_id,omitempty"`
	ExpiresAt *time.Time          `json:"expires_at,omitempty"`
	Revoked   bool                `json:"revoked"`
}

// desktopMandateScope — область действия в форме протокола (serde tag = kind:
// {kind: "task", task_id: ...} и т.д.).
type desktopMandateScope struct {
	Kind        string `json:"kind"`
	AgentID     string `json:"agent_id,omitempty"`
	TaskID      string `json:"task_id,omitempty"`
	SagaID      string `json:"saga_id,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	NodeID      string `json:"node_id,omitempty"`
}

// desktopMandateCommand — команда протокола поверх мандата
// (protocol::MandateCommand: action grant | revoke | narrow).
type desktopMandateCommand struct {
	Action  string         `json:"action,omitempty"`
	Mandate desktopMandate `json:"mandate"`
}

// ---------------------------------------------------------------------------
// Уведомления / исполнение
// ---------------------------------------------------------------------------

type desktopNotification struct {
	ID          string    `json:"id"`
	Class       string    `json:"class"`
	Priority    string    `json:"priority"`
	Title       string    `json:"title"`
	Body        string    `json:"body,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	ActionRoute string    `json:"action_route,omitempty"`
	GroupKey    string    `json:"group_key,omitempty"`
	Read        bool      `json:"read"`
	Origin      string    `json:"origin,omitempty"`
}

type desktopExecutionNode struct {
	ID              string     `json:"id"`
	Owner           string     `json:"owner"`
	OS              string     `json:"os"`
	ClientVersion   string     `json:"client_version"`
	AvailableTools  []string   `json:"available_tools"`
	ConnectionState string     `json:"connection_state"`
	SecurityStatus  string     `json:"security_status"`
	// Name — отображаемое имя машины (hostname клиента) для карточки
	// среды (§3.2); опционально, в БД узла не хранится.
	// HostUser/Home — сырые $USER/$HOME машины от коннектора: цели
	// (execution_target.host_user/host_home) раскрывают ~ в путях операций.
	// В БД узла не хранятся — персистятся в цели при регистрации.
	Name       string `json:"name,omitempty"`
	HostUser   string `json:"host_user,omitempty"`
	Home       string `json:"home,omitempty"`
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
}

type desktopExecutionSession struct {
	ID         string     `json:"id"`
	RequestID  string     `json:"request_id"`
	NodeID     string     `json:"node_id"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Status     string     `json:"status"`
}

type desktopToolRequest struct {
	RequestID          string         `json:"request_id"`
	TaskID             string         `json:"task_id,omitempty"`
	SagaID             string         `json:"saga_id,omitempty"`
	AgentID            string         `json:"agent_id"`
	SupervisorCtxID    string         `json:"supervisor_context_id,omitempty"`
	NodeID             string         `json:"node_id"`
	ToolID             string         `json:"tool_id"`
	ToolVersion        string         `json:"tool_version"`
	Arguments          map[string]any `json:"arguments"`
	WorkingDir         string         `json:"working_directory,omitempty"`
	RequestedResources []string       `json:"requested_resources"`
	ExpectedEffects    []string       `json:"expected_effects"`
	TimeoutSeconds     *int64         `json:"timeout_seconds,omitempty"`
	Expiration         *time.Time     `json:"expiration,omitempty"`
	PayloadHash        string         `json:"payload_hash"`
	CreatedAt          time.Time      `json:"created_at"`
}

// ---------------------------------------------------------------------------
// События и потоковый протокол (WS /v1/desktop/events)
// ---------------------------------------------------------------------------

type desktopEventEnvelope struct {
	Version       string               `json:"version"`
	EventID       string               `json:"event_id"`
	EventType     string               `json:"event_type"`
	OccurredAt    time.Time            `json:"occurred_at"`
	ReceivedAt    *time.Time           `json:"received_at,omitempty"`
	Source        desktopEventSource   `json:"source"`
	Context       desktopEventContext  `json:"context"`
	CorrelationID string               `json:"correlation_id,omitempty"`
	CausationID   string               `json:"causation_id,omitempty"`
	Data          map[string]any       `json:"data"`
	Evidence      []desktopEvidenceRef `json:"evidence"`
}

type desktopEventSource struct {
	ID      string `json:"id"`
	Kind    string `json:"kind,omitempty"`
	Version string `json:"version,omitempty"`
}

type desktopEventContext struct {
	Project       string `json:"project,omitempty"`
	Run           string `json:"run,omitempty"`
	Task          string `json:"task,omitempty"`
	Actor         string `json:"actor,omitempty"`
	ParentEventID string `json:"parent_event_id,omitempty"`
}

type desktopEvidenceRef struct {
	EvidenceID string `json:"evidence_id"`
	Kind       string `json:"kind,omitempty"`
	Hash       string `json:"hash,omitempty"`
	URI        string `json:"uri,omitempty"`
}

// desktopClientMessage — клиент → сервер.
type desktopClientMessage struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// desktopServerMessage — сервер → клиент; тело определяется типом.
type desktopServerMessage struct {
	Type    string `json:"type"`
	Payload any    `json:"payload,omitempty"`
}

type desktopHelloRequest struct {
	ProtocolVersion string `json:"protocol_version"`
	ClientID        string `json:"client_id"`
	ClientVersion   string `json:"client_version"`
	LastEventCursor string `json:"last_event_cursor,omitempty"`
}

type desktopHelloAck struct {
	ProtocolVersion string `json:"protocol_version"`
	SessionID       string `json:"session_id"`
	ResumeSupported bool   `json:"resume_supported"`
}

type desktopSubscription struct {
	Topics []string `json:"topics"`
}

type desktopEventBatch struct {
	Cursor string                 `json:"cursor"`
	Events []desktopEventEnvelope `json:"events"`
	Gap    bool                   `json:"gap"`
}

type desktopProtocolError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// desktopTokenStream — живой поток текста модели (сообщение token_stream).
// text/reasoning/tool/args — НАКОПЛЕННЫЙ текст текущего хода (семантика
// TokenBus: смена хода сбрасывает сегмент), UI заменяет текст при получении;
// kind — тип события шины (snapshot | delta | label | done). thinking_label —
// эфемерная суть размышлений хода (thinking digest, одной фразой на языке
// пользователя), обновляется воркером по мере роста рассуждения. Поток
// эфемерный: дельты могут теряться, durable-журнал и ответ хода — источник
// истины.
type desktopTokenStream struct {
	RunID         string `json:"run_id"`
	TaskID        string `json:"task_id"`
	Turn          int    `json:"turn"`
	Kind          string `json:"kind"`
	Text          string `json:"text"`
	Reasoning     string `json:"reasoning"`
	ThinkingLabel string `json:"thinking_label,omitempty"`
	Tool          string `json:"tool"`
	Args          string `json:"args"`
}

type desktopExecutionStreamChunk struct {
	ToolRequestID string `json:"tool_request_id"`
	SessionID     string `json:"session_id,omitempty"`
	Stream        string `json:"stream"`
	Chunk         string `json:"chunk"`
	Seq           *int64 `json:"seq,omitempty"`
}

// ---------------------------------------------------------------------------
// Команды
// ---------------------------------------------------------------------------

type desktopCreateTaskCommand struct {
	Text              string     `json:"text"`
	Title             string     `json:"title,omitempty"`
	Description       string     `json:"description,omitempty"`
	Priority          string     `json:"priority,omitempty"`
	EstimateMinutes   *int       `json:"estimate_minutes,omitempty"`
	ProjectID         string     `json:"project_id,omitempty"`
	DueAt             *time.Time `json:"due_at,omitempty"`
	ScheduledAt       *time.Time `json:"scheduled_at,omitempty"`
	SourceInboxItemID string     `json:"source_inbox_item_id,omitempty"`
	// Team OS (docs/team-os.md §6): привязка к цели/этапу при создании.
	GoalID  string `json:"goal_id,omitempty"`
	StageID string `json:"stage_id,omitempty"`
}

type desktopUpdateTaskCommand struct {
	Title           string     `json:"title,omitempty"`
	Description     string     `json:"description,omitempty"`
	Status          string     `json:"status,omitempty"`
	Priority        string     `json:"priority,omitempty"`
	Assignee        string     `json:"assignee,omitempty"`
	DueAt           *time.Time `json:"due_at,omitempty"`
	ScheduledAt     *time.Time `json:"scheduled_at,omitempty"`
	EstimateMinutes *int       `json:"estimate_minutes,omitempty"`
	// Team OS (docs/team-os.md §6): перенос задачи между целью/этапом.
	GoalID  string `json:"goal_id,omitempty"`
	StageID string `json:"stage_id,omitempty"`
	// Clear* — явная очистка дат: команда без этих флагов поля не трогает.
	ClearDueAt       bool   `json:"clear_due_at,omitempty"`
	ClearScheduledAt bool   `json:"clear_scheduled_at,omitempty"`
	ExpectedVersion  *int64 `json:"expected_version,omitempty"`
}

type desktopDelegateTaskCommand struct {
	AgentID      string `json:"agent_id"`
	Instructions string `json:"instructions,omitempty"`
}

type desktopCreateTimeBlockCommand struct {
	Title  string    `json:"title"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	TaskID string    `json:"task_id,omitempty"`
	Focus  bool      `json:"focus,omitempty"`
}

type desktopSendMessageCommand struct {
	AgentID       string   `json:"agent_id,omitempty"`
	AgentTaskID   string   `json:"agent_task_id,omitempty"`
	Text          string   `json:"text"`
	AttachmentIDs []string `json:"attachment_ids"`
	// ProjectID — текущий проект пользователя (§5.5): привязывается к
	// conversation как контекст для запуска фоновых работ агентом.
	ProjectID string `json:"project_id,omitempty"`
}

type desktopArtifactReviewCommand struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
	// VersionID — идентификатор версии в форме протокола ("v3"); если задан,
	// номер берётся из него.
	VersionID string `json:"version_id,omitempty"`
	Action    string `json:"action"`
	Comment   string `json:"comment,omitempty"`
}

type desktopTriageCommand struct {
	Action string `json:"action"`
	TaskID string `json:"task_id,omitempty"`
	Reason string `json:"reason,omitempty"`
	Until  string `json:"until,omitempty"`
}

type desktopNodeRegistration struct {
	Node        desktopExecutionNode `json:"node"`
	Attestation string               `json:"attestation"`
}
