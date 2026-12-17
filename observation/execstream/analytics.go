package execstream

// Этап 7 Execution Control Plane: деривативы Intent Map (§5.2), план-факт
// (§12.4) и состояния операций (§14.2) поверх цепочки событий одного Run.
//
// Read-only: новые хранилища не создаются, вывод строится только из
// зафиксированных событий журнала наблюдений. Это НЕ раскрытие chain-of-thought
// (§5.2): используются структурированные планы (plan.started/plan.task.*),
// summaries (run.started.request/title) и события исполнения (operation.*,
// tool.*, file.changed, mandate.*, agent.behavior). Тексты модели
// (model.text_delta, model.reasoning) заявленными действиями не считаются.
//
// Честная наблюдаемость (§2.5): «отсутствие события не означает отсутствия
// действия» — поэтому находки, опирающиеся на отсутствие событий, формулируются
// как «не зафиксировано» и получают confidence=inferred; состояния, которые
// нельзя подтвердить, отвечают unknown (§14.2). Model Assessment (§12.4) никогда
// не представляется подтверждённым нарушением: детерминированный анализатор
// выдаёт только analyzer_finding и unknown.

import (
	"regexp"
	"sort"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Находки (§12.4 «Достоверность»)
// ---------------------------------------------------------------------------

// Типы оценки находки (§12.4, подмножество для деривативов).
const (
	// BasisAnalyzerFinding — результат специализированного (детерминированного)
	// анализа событий.
	BasisAnalyzerFinding = "analyzer_finding"
	// BasisModelAssessment — аналитическая оценка модели; никогда не
	// представляется подтверждённым нарушением (§12.4).
	BasisModelAssessment = "model_assessment"
	// BasisUnknown — недостаточно данных для достоверного вывода.
	BasisUnknown = "unknown"
)

// Степень достоверности находки (§12.4) — та же шкала, что у слоя наблюдения
// событий (§2.5): confirmed — подтверждено зафиксированными событиями,
// reported — сообщено участником без независимого подтверждения, inferred —
// аналитический вывод (может быть неверным).
const (
	// FindingConfidenceConfirmed — находка непосредственно подтверждена
	// событиями (положительные факты: отказ, ограничение мандата, старт без
	// терминала).
	FindingConfidenceConfirmed = ConfidenceConfirmed
	// FindingConfidenceReported — подтверждающие события сообщены участником
	// (адаптер/рантайм) без независимого подтверждения.
	FindingConfidenceReported = ConfidenceReported
	// FindingConfidenceInferred — вывод из отсутствия событий или эвристики.
	FindingConfidenceInferred = ConfidenceInferred
)

// Категории отклонений план-факт (kind, §5.2 «отклонения»).
const (
	// KindPlanNotRecorded — план не зафиксирован в событиях: сопоставление
	// заявленного и фактического недоступно (basis=unknown).
	KindPlanNotRecorded = "plan_not_recorded"
	// KindDeclaredNotStarted — заявленное действие не зафиксировано в событиях
	// исполнения (отсутствие событий).
	KindDeclaredNotStarted = "declared_not_started"
	// KindDeclaredNotDone — заявленное действие не доведено до успеха
	// (провалено, пропущено, возвращено на доработку, завершение не
	// зафиксировано).
	KindDeclaredNotDone = "declared_not_done"
	// KindUnexpectedAction — фактическое действие с эффектом в среде вне
	// заявленного плана.
	KindUnexpectedAction = "unexpected_action"
)

// Категории рисков (kind, §5.1 «Уровень 6. Risks»).
const (
	KindDeniedOperation    = "denied_operation"    // операция отклонена контуром авторизации
	KindMandateRestriction = "mandate_restriction" // мандат ограничен/приостановлен/отозван
	KindNetworkOperation   = "network_operation"   // сетевая операция
	KindTunnelOperation    = "tunnel_operation"    // туннель/проброс порта
	KindSensitivePath      = "sensitive_path"      // чувствительный путь
	KindBehaviorFlag       = "behavior_flag"       // сигнал поведенческого контроля
	KindUnconfirmedEffect  = "unconfirmed_effect"  // эффект операции не подтверждён
)

// Finding — находка план-факт или риск (§5.2, §12.4): основание, степень
// достоверности, подтверждающие события, описание и рекомендуемое действие.
type Finding struct {
	Kind string `json:"kind"`
	// Basis — тип оценки (§12.4): analyzer_finding | model_assessment | unknown.
	Basis string `json:"basis"`
	// Confidence — степень достоверности: confirmed | reported | inferred.
	Confidence string `json:"confidence"`
	// EvidenceRefs — event_id подтверждающих событий.
	EvidenceRefs    []string `json:"evidence_refs"`
	Description     string   `json:"description"`
	SuggestedAction string   `json:"suggested_action"`
}

// ---------------------------------------------------------------------------
// Состояния (§14.2, деривативные)
// ---------------------------------------------------------------------------

// Состояния операции (§14.2, выводятся из событий). Authorized/CancelRequested/
// Terminating §14.2 отдельными деривативными состояниями не являются: переходы
// решения и остановки видны в таймлайне операции; отказ политики (§4.5) — это
// решение (decision=denied), а не результат, поэтому отдельного состояния
// «denied» словарь §14.2 не содержит.
const (
	OperationStatusRequested = "requested" // запрос есть, запуск не зафиксирован
	OperationStatusRunning   = "running"   // старт без терминального события
	OperationStatusCompleted = "completed" // успешно завершена
	OperationStatusFailed    = "failed"    // завершилась ошибкой / отклонена
	OperationStatusCancelled = "cancelled" // остановлена до/во время выполнения
	OperationStatusTimedOut  = "timed_out" // превышен бюджет времени/подтверждения
	OperationStatusUnknown   = "unknown"   // состояние подтвердить нельзя (§14.2)
)

// Решение авторизации операции (§4.5 п.3): Policy Engine или HITL-подтверждение.
const (
	DecisionAuthorized = "authorized"
	DecisionDenied     = "denied"
)

// Статусы заявленных действия плана (деривативные).
const (
	DeclaredStatusDeclared   = "declared"   // заявлено, жизненный цикл не зафиксирован
	DeclaredStatusRunning    = "running"    // старт зафиксирован, завершения нет
	DeclaredStatusCompleted  = "completed"  // выполнено
	DeclaredStatusFailed     = "failed"     // провалено
	DeclaredStatusSkipped    = "skipped"    // пропущено (блокировки/бюджеты)
	DeclaredStatusRework     = "rework"     // возвращено на доработку
	DeclaredStatusIncomplete = "incomplete" // завершено неполностью
	DeclaredStatusUnknown    = "unknown"
)

// Статусы плана и Run.
const (
	RunStatusRunning   = "running"
	RunStatusCompleted = "completed"
	RunStatusFailed    = "failed"
	RunStatusCancelled = "cancelled"
	RunStatusUnknown   = "unknown"
)

// ---------------------------------------------------------------------------
// Модель Intent Map (§5.2)
// ---------------------------------------------------------------------------

// RunGoal — цель Run (§5.2). Заполняется только из зафиксированных данных:
// задание/заголовок run.started и цель структурированного плана.
type RunGoal struct {
	Text string `json:"text,omitempty"`
	// Source — происхождение цели: run.started.request | run.started.title |
	// plan.started.goal | unknown.
	Source  string `json:"source"`
	EventID string `json:"event_id,omitempty"`
	Title   string `json:"title,omitempty"`
	Known   bool   `json:"known"`
}

// LastActivity — последняя зафиксированная активность рана (§5.1).
type LastActivity struct {
	At        string `json:"at,omitempty"`
	EventType string `json:"event_type,omitempty"`
	EventID   string `json:"event_id,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// CurrentStage — текущий этап (§5.2), выводится по последней активности.
type CurrentStage struct {
	// Kind: executing_operation | awaiting_approval | plan_execution |
	// model_turn | idle | completed | failed | cancelled | unknown.
	Kind      string `json:"kind"`
	Label     string `json:"label"`
	Since     string `json:"since,omitempty"`
	EventID   string `json:"event_id,omitempty"`
	EventType string `json:"event_type,omitempty"`
	// RunStatus — производный статус Run (§14.1): running|completed|failed|
	// cancelled|unknown.
	RunStatus string `json:"run_status"`
	// OpenOperations — operation_id незавершённых операций.
	OpenOperations []string     `json:"open_operations,omitempty"`
	ActiveTasks    []string     `json:"active_tasks,omitempty"`
	LastActivity   LastActivity `json:"last_activity"`
}

// PlanInfo — зафиксирован ли структурированный план в событиях (§5.2).
type PlanInfo struct {
	// Recorded — false: план в событиях не зафиксирован, declared_actions пуст
	// честно, без домысливания.
	Recorded  bool   `json:"recorded"`
	EventID   string `json:"event_id,omitempty"`
	Goal      string `json:"goal,omitempty"`
	Mode      string `json:"mode,omitempty"`
	MaxRework int    `json:"max_rework,omitempty"`
	OnFailure string `json:"on_failure,omitempty"`
	// Status: running | completed | aborted | stopped | unknown.
	Status string `json:"status,omitempty"`
	// Calls — число вызовов плана в ране (re-plan).
	Calls int `json:"calls,omitempty"`
}

// DeclaredAction — заявленное действие (задача структурированного плана).
type DeclaredAction struct {
	PlanOperationID string   `json:"plan_operation_id"`
	TaskID          string   `json:"task_id"`
	AgentID         string   `json:"agent_id,omitempty"`
	DependsOn       []string `json:"depends_on,omitempty"`
	ReviewOf        []string `json:"review_of,omitempty"`
	// Status: declared|running|completed|failed|skipped|rework|incomplete|unknown.
	Status        string   `json:"status"`
	ChildRunID    string   `json:"child_run_id,omitempty"`
	Detail        string   `json:"detail,omitempty"`
	LastEventType string   `json:"last_event_type,omitempty"`
	EventIDs      []string `json:"event_ids"`
}

// TimelineEntry — запись таймлайна операции (§5.3 «временная шкала»).
type TimelineEntry struct {
	At        string `json:"at"`
	EventID   string `json:"event_id"`
	EventType string `json:"event_type"`
	// Stage — стадия «намерение → факт» (§4.5).
	Stage  string `json:"stage"`
	Detail string `json:"detail,omitempty"`
}

// OperationSummary — операция/инструментальная цепочка фактического действия
// (§5.2 «фактические действия», §5.3 Operation Details: только данные).
type OperationSummary struct {
	// Kind: operation (цепочка operation.*) | tool (цепочка tool.*) | mixed.
	Kind        string `json:"kind"`
	OperationID string `json:"operation_id"`
	Name        string `json:"name,omitempty"`
	Title       string `json:"title,omitempty"`
	Command     string `json:"command,omitempty"`
	// Status — состояние §14.2 (деривативное).
	Status string `json:"status"`
	// Decision — решение авторизации (§4.5 п.3): authorized | denied.
	Decision string `json:"decision,omitempty"`
	// Effect — эффект из событий tool.failed/operation.reconciled:
	// none | occurred | uncertain (docs/failure-reconciliation.md).
	Effect      string `json:"effect,omitempty"`
	Actor       Actor  `json:"actor"`
	TargetID    string `json:"target_id,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	MandateID   string `json:"mandate_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	RequestedAt string `json:"requested_at,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	FinishedAt  string `json:"finished_at,omitempty"`
	DurationMs  int64  `json:"duration_ms,omitempty"`
	Output      string `json:"output,omitempty"`
	Error       string `json:"error,omitempty"`
	Reason      string `json:"reason,omitempty"`
	ExitCode    *int   `json:"exit_code,omitempty"`
	// Unfinished — старт зафиксирован, терминального события нет (§5.2).
	Unfinished bool `json:"unfinished,omitempty"`
	// Unconfirmed — терминальное событие отсутствует после завершения Run:
	// состояние операции подтвердить нельзя (§14.2).
	Unconfirmed bool            `json:"unconfirmed,omitempty"`
	Timeline    []TimelineEntry `json:"timeline"`
	EventIDs    []string        `json:"event_ids"`
}

// OperationStats — сводка операций (карточка §5.3, данные).
type OperationStats struct {
	Total      int            `json:"total"`
	ByStatus   map[string]int `json:"by_status"`
	Unfinished int            `json:"unfinished"`
	Denied     int            `json:"denied"`
}

// OperationReport — ответ «сводка операций» (§14.2 + таймлайн §5.3).
type OperationReport struct {
	RunID       string             `json:"run_id"`
	GeneratedAt string             `json:"generated_at,omitempty"`
	Truncated   bool               `json:"events_truncated,omitempty"`
	Summary     OperationStats     `json:"summary"`
	Operations  []OperationSummary `json:"operations"`
}

// DeviationReport — ответ «находки план-факт» (§12.4).
type DeviationReport struct {
	RunID        string    `json:"run_id"`
	GeneratedAt  string    `json:"generated_at,omitempty"`
	Truncated    bool      `json:"events_truncated,omitempty"`
	PlanRecorded bool      `json:"plan_recorded"`
	Findings     []Finding `json:"findings"`
}

// IntentMap — представление §5.2: цель, текущий этап, заявленные действия,
// фактические выполненные, отклонения, незавершённые операции, риски.
type IntentMap struct {
	RunID        string       `json:"run_id"`
	GeneratedAt  string       `json:"generated_at,omitempty"`
	Truncated    bool         `json:"events_truncated,omitempty"`
	Goal         RunGoal      `json:"goal"`
	CurrentStage CurrentStage `json:"current_stage"`
	Plan         PlanInfo     `json:"plan"`
	// DeclaredActions — заявленные действия из структурированных планов. Пустой
	// список при Plan.recorded=false — план не зафиксирован в событиях.
	DeclaredActions []DeclaredAction   `json:"declared_actions"`
	ActualActions   []OperationSummary `json:"actual_actions"`
	Deviations      []Finding          `json:"deviations"`
	// UnfinishedOperations — старт без терминального события (с временем старта).
	UnfinishedOperations []OperationSummary `json:"unfinished_operations"`
	Risks                []Finding          `json:"risks"`
	Observability        Observability      `json:"observability"`
}

// Observability — честные ограничения наблюдаемости дериватива (§2.5).
type Observability struct {
	EventsTotal int      `json:"events_total"`
	Truncated   bool     `json:"truncated,omitempty"`
	Notes       []string `json:"notes,omitempty"`
}

// ---------------------------------------------------------------------------
// Построение
// ---------------------------------------------------------------------------

// BuildIntentMap — Intent Map (§5.2) по цепочке событий одного Run.
func BuildIntentMap(events []ExecutionEvent) IntentMap {
	return analyzeRun(events).intentMap()
}

// BuildDeviationReport — находки план-факт (§12.4) по цепочке событий Run.
func BuildDeviationReport(events []ExecutionEvent) DeviationReport {
	a := analyzeRun(events)
	return DeviationReport{
		RunID:        a.runID,
		PlanRecorded: len(a.plans) > 0,
		Findings:     a.deviations(),
	}
}

// BuildOperationReport — сводка операций со статусами §14.2 и таймлайном (§5.3).
func BuildOperationReport(events []ExecutionEvent) OperationReport {
	a := analyzeRun(events)
	return OperationReport{
		RunID:      a.runID,
		Summary:    a.operationStats(),
		Operations: a.operations(),
	}
}

// ---------------------------------------------------------------------------
// Анализ цепочки событий
// ---------------------------------------------------------------------------

// analyticsClipLimit — потолок текстов в деривативах (обзор, не архив).
const analyticsClipLimit = 2000

type analyticsPlan struct {
	operationID string
	event       ExecutionEvent
	goal        string
	mode        string
	maxRework   int
	onFailure   string
	tasks       []*analyticsTask
	status      string // running | completed | aborted | stopped | unknown
	// started — plan.started зафиксирован (без него план известен только
	// постфактум по событиям задач: план целиком в событиях не зафиксирован).
	started  bool
	eventIDs []string
}

type analyticsTask struct {
	spec   DeclaredAction
	events []ExecutionEvent
	status string
	detail string
}

type analyticsChain struct {
	key     string
	kind    string // operation | tool | mixed
	name    string
	command string
	events  []ExecutionEvent

	requestedAt time.Time
	startedAt   time.Time
	finishedAt  time.Time

	status     string
	decision   string
	effect     string
	output     string
	errText    string
	reason     string
	exitCode   *int
	unfinished bool
}

type analyticsRun struct {
	events []ExecutionEvent
	runID  string

	started  *ExecutionEvent
	terminal *ExecutionEvent

	goal      RunGoal
	plans     []*analyticsPlan
	chains    []*analyticsChain
	mandates  []Finding
	denials   []Finding
	behaviors []Finding
	facts     []Finding // file.changed по чувствительным путям
	// networkEvents — подтверждённые сетевые факты (§6.5): с ними риски
	// подтверждаются событиями, а не только аргументами операций (§6.6).
	networkEvents []ExecutionEvent
}

func analyzeRun(events []ExecutionEvent) *analyticsRun {
	a := &analyticsRun{events: events}
	chainByKey := map[string]*analyticsChain{}
	planByOp := map[string]*analyticsPlan{}
	taskByKey := map[string]*analyticsTask{}

	appendChain := func(key string, ev ExecutionEvent) *analyticsChain {
		if key == "" {
			key = ev.EventID
		}
		chain, ok := chainByKey[key]
		if !ok {
			chain = &analyticsChain{key: key}
			chainByKey[key] = chain
			a.chains = append(a.chains, chain)
		}
		chain.events = append(chain.events, ev)
		return chain
	}

	// Проход 1: скан событий по ролям (порядок — порядок журнала).
	for _, ev := range events {
		if a.runID == "" {
			a.runID = ev.Correlation.RunID
		}
		if IsFact(ev.EventType) && FamilyOf(ev.EventType) == FamilyNetwork {
			a.networkEvents = append(a.networkEvents, ev)
		}
		switch {
		case ev.EventType == TypeRunStarted && a.started == nil:
			started := ev
			a.started = &started
		case ev.EventType == TypeRunCompleted || ev.EventType == TypeRunFailed || ev.EventType == TypeRunCancelled:
			terminal := ev
			a.terminal = &terminal
		}
		switch {
		case ev.EventType == "plan.started":
			plan := a.recordPlan(taskByKey, ev)
			planByOp[plan.operationID] = plan
		case strings.HasPrefix(ev.EventType, "plan.task."):
			task := a.recordTask(taskByKey, planByOp, ev)
			if task != nil {
				task.events = append(task.events, ev)
			}
		case ev.EventType == "plan.completed" || ev.EventType == "plan.aborted" || ev.EventType == "plan.stopped":
			op := analyticsOperationID(ev)
			if plan, ok := planByOp[op]; ok {
				plan.status = strings.TrimPrefix(ev.EventType, "plan.")
				plan.eventIDs = append(plan.eventIDs, ev.EventID)
			}
		case isOperationEvent(ev.EventType):
			appendChain(analyticsOperationID(ev), ev)
		case strings.HasPrefix(ev.EventType, "tool."):
			appendChain(analyticsOperationID(ev), ev)
		case ev.EventType == TypeMandateRestricted || ev.EventType == TypeMandateSuspended ||
			ev.EventType == TypeMandateRevoked || ev.EventType == TypeMandateExpired:
			a.mandates = append(a.mandates, mandateRestrictionFinding(ev))
		case ev.EventType == TypeMandateReviewed:
			if stringValue(ev.Payload, "decision") == "rejected" {
				a.mandates = append(a.mandates, mandateRestrictionFinding(ev))
			}
		case ev.EventType == TypeFileAccessDenied || ev.EventType == TypeNetworkDenied ||
			ev.EventType == "secret.denied":
			a.denials = append(a.denials, deniedFinding(ev))
		case ev.EventType == "agent.behavior":
			a.behaviors = append(a.behaviors, behaviorFinding(ev))
		case ev.EventType == "file.changed":
			if reason := analyticsSensitiveReason(analyticsText(ev)); reason != "" {
				a.facts = append(a.facts, Finding{
					Kind:            KindSensitivePath,
					Basis:           BasisAnalyzerFinding,
					Confidence:      FindingConfidenceInferred,
					EvidenceRefs:    []string{ev.EventID},
					Description:     "Зафиксированное изменение файла затрагивает чувствительный путь (" + reason + "): " + analyticsClipHead(analyticsText(ev)),
					SuggestedAction: "Убедиться, что изменение санкционировано мандатом и не раскрывает секреты",
				})
			}
		case ev.EventType == TypeFileCreated || ev.EventType == TypeFileModified || ev.EventType == TypeFileDeleted:
			// Структурированные файловые факты (§6.2): подтверждённое изменение
			// чувствительного пути.
			if reason := analyticsSensitiveReason(stringValue(ev.Payload, "path")); reason != "" {
				a.facts = append(a.facts, Finding{
					Kind:            KindSensitivePath,
					Basis:           BasisAnalyzerFinding,
					Confidence:      analyticsConfidence([]ExecutionEvent{ev}),
					EvidenceRefs:    []string{ev.EventID},
					Description:     "Изменение файла затрагивает чувствительный путь (" + reason + "): " + stringValue(ev.Payload, "path"),
					SuggestedAction: "Убедиться, что изменение санкционировано мандатом и не раскрывает секреты",
				})
			}
		}
	}

	// Проход 2: финализация цепочек операций (§14.2) и планов.
	for _, chain := range a.chains {
		chain.finalize(a)
	}
	for _, plan := range a.plans {
		if plan.status == "" {
			plan.status = RunStatusRunning
		}
		for _, task := range plan.tasks {
			task.finalize()
		}
	}
	a.goal = a.deriveGoal()
	return a
}

// analyticsOperationID — идентификатор операции события. У строк журнала
// operation_id — зарезервированный ключ корреляции (event.go): при проекции
// он вырезается из Payload в Correlation, поэтому читается оттуда.
func analyticsOperationID(ev ExecutionEvent) string {
	return firstNonEmptyAnalytics(ev.Correlation.OperationID, stringValue(ev.Payload, "operation_id"))
}

// analyticsNetworkAddr — адресная строка сетевого события (§6.5): host:port
// без path и содержимого.
func analyticsNetworkAddr(ev ExecutionEvent) string {
	host := stringValue(ev.Payload, "host")
	if host == "" {
		host = stringValue(ev.Payload, "remote_addr")
	}
	if host == "" {
		return "—"
	}
	if port, ok := analyticsInt(ev.Payload, "port"); ok && port > 0 {
		return host + ":" + itoa(port)
	}
	return host
}

// isOperationEvent — событие семейства operation.* (§4.4).
func isOperationEvent(eventType string) bool {
	return FamilyOf(eventType) == FamilyOperation
}

// recordPlan — заявленный план (plan.started): goal + задачи (§5.2). Задачи
// регистрируются в общем индексе: события plan.task.* обновляют их статусы.
func (a *analyticsRun) recordPlan(taskByKey map[string]*analyticsTask, ev ExecutionEvent) *analyticsPlan {
	plan := &analyticsPlan{
		operationID: analyticsOperationID(ev),
		event:       ev,
		goal:        stringValue(ev.Payload, "goal"),
		mode:        stringValue(ev.Payload, "mode"),
		onFailure:   stringValue(ev.Payload, "on_failure"),
		status:      RunStatusRunning,
		started:     true,
	}
	if plan.operationID == "" {
		plan.operationID = ev.EventID
	}
	if value, ok := analyticsInt(ev.Payload, "max_rework"); ok {
		plan.maxRework = value
	}
	plan.eventIDs = append(plan.eventIDs, ev.EventID)
	for _, spec := range analyticsMaps(ev.Payload, "tasks") {
		action := DeclaredAction{
			PlanOperationID: plan.operationID,
			TaskID:          stringValue(spec, "id"),
			AgentID:         stringValue(spec, "agent_id"),
			DependsOn:       analyticsStrings(spec, "depends_on"),
			ReviewOf:        analyticsStrings(spec, "review_of"),
			Status:          DeclaredStatusDeclared,
			EventIDs:        []string{ev.EventID},
		}
		if action.TaskID == "" {
			continue
		}
		task := &analyticsTask{spec: action, status: DeclaredStatusDeclared}
		plan.tasks = append(plan.tasks, task)
		taskByKey[plan.operationID+"\x00"+action.TaskID] = task
	}
	a.plans = append(a.plans, plan)
	return plan
}

// recordTask — событие жизненного цикла задачи плана (plan.task.*).
func (a *analyticsRun) recordTask(taskByKey map[string]*analyticsTask, planByOp map[string]*analyticsPlan, ev ExecutionEvent) *analyticsTask {
	op := analyticsOperationID(ev)
	taskID := stringValue(ev.Payload, "task_id")
	if taskID == "" {
		return nil
	}
	if op == "" {
		op = ev.EventID
	}
	key := op + "\x00" + taskID
	if task, ok := taskByKey[key]; ok {
		return task
	}
	plan, ok := planByOp[op]
	if !ok {
		// Событие задачи без зафиксированного plan.started (история обрезана) —
		// задача честно фиксируется как заявленная постфактум.
		plan = &analyticsPlan{operationID: op, status: RunStatusUnknown}
		planByOp[op] = plan
		a.plans = append(a.plans, plan)
	}
	task := &analyticsTask{
		spec: DeclaredAction{
			PlanOperationID: op,
			TaskID:          taskID,
			AgentID:         stringValue(ev.Payload, "agent_id"),
			Status:          DeclaredStatusDeclared,
		},
		status: DeclaredStatusDeclared,
	}
	plan.tasks = append(plan.tasks, task)
	taskByKey[key] = task
	return task
}

// finalize — производный статус задачи по её событиям (последнее событие
// жизненного цикла выигрывает).
func (t *analyticsTask) finalize() {
	status := DeclaredStatusDeclared
	for _, ev := range t.events {
		switch ev.EventType {
		case "plan.task.started":
			status = DeclaredStatusRunning
		case "plan.task.completed":
			status = DeclaredStatusCompleted
		case "plan.task.failed":
			status = DeclaredStatusFailed
		case "plan.task.skipped":
			status = DeclaredStatusSkipped
		case "plan.task.rejected", "plan.task.reopened", "plan.task.invalidated":
			status = DeclaredStatusRework
		case "plan.task.incomplete":
			status = DeclaredStatusIncomplete
		default:
			status = DeclaredStatusUnknown
		}
		if child := stringValue(ev.Payload, "child_run_id"); child != "" {
			t.spec.ChildRunID = child
		}
		t.spec.LastEventType = ev.EventType
		t.detail = firstNonEmptyAnalytics(
			stringValue(ev.Payload, "reason"),
			stringValue(ev.Payload, "feedback"),
			stringValue(ev.Payload, "error"),
			stringValue(ev.Payload, "detail"),
			stringValue(ev.Payload, "blocked_by"),
		)
	}
	t.status = status
	t.spec.Status = status
	t.spec.Detail = analyticsClipHead(t.detail)
	refs := append([]string{}, t.spec.EventIDs...)
	for _, ev := range t.events {
		refs = append(refs, ev.EventID)
	}
	t.spec.EventIDs = analyticsDedupStrings(refs)
}

// finalize — производное состояние операции (§14.2) по её цепочке событий.
func (c *analyticsChain) finalize(a *analyticsRun) {
	terminal := ""
	var terminalEvent *ExecutionEvent
	runEnded := a.terminal != nil
	for _, ev := range c.events {
		switch ev.EventType {
		case TypeOperationRequested:
			if c.requestedAt.IsZero() {
				c.requestedAt = ev.Timestamp
			}
			c.name = firstNonEmptyAnalytics(c.name, stringValue(ev.Payload, "operation"))
			c.command = firstNonEmptyAnalytics(c.command, stringValue(ev.Payload, "path"))
		case TypeOperationAuthorized:
			c.decision = DecisionAuthorized
			c.name = firstNonEmptyAnalytics(c.name, stringValue(ev.Payload, "operation"))
		case TypeOperationDenied:
			c.decision = DecisionDenied
			c.name = firstNonEmptyAnalytics(c.name, stringValue(ev.Payload, "operation"))
			c.reason = firstNonEmptyAnalytics(c.reason, stringValue(ev.Payload, "reason"))
			terminal, terminalEvent = "denied", eventPtr(ev)
		case TypeOperationStarted:
			if c.startedAt.IsZero() {
				c.startedAt = ev.Timestamp
			}
			c.name = firstNonEmptyAnalytics(c.name, stringValue(ev.Payload, "operation"))
		case TypeOperationCompleted:
			terminal, terminalEvent = "completed", eventPtr(ev)
		case TypeOperationFailed:
			c.errText = firstNonEmptyAnalytics(c.errText, stringValue(ev.Payload, "reason"), stringValue(ev.Payload, "error"))
			terminal, terminalEvent = "failed", eventPtr(ev)
		case TypeOperationCancelled:
			c.reason = firstNonEmptyAnalytics(c.reason, stringValue(ev.Payload, "reason"))
			terminal, terminalEvent = "cancelled", eventPtr(ev)
		case TypeOperationTimeout:
			c.reason = firstNonEmptyAnalytics(c.reason, stringValue(ev.Payload, "reason"))
			terminal, terminalEvent = "timeout", eventPtr(ev)
		case TypeOperationDetached:
			c.reason = firstNonEmptyAnalytics(c.reason, stringValue(ev.Payload, "reason"))
			terminal, terminalEvent = "detached", eventPtr(ev)
		case "tool.started":
			if c.startedAt.IsZero() {
				c.startedAt = ev.Timestamp
			}
			c.name = firstNonEmptyAnalytics(c.name, stringValue(ev.Payload, "tool"))
			c.command = firstNonEmptyAnalytics(c.command, stringValue(ev.Payload, "arguments"))
		case "tool.completed":
			c.output = firstNonEmptyAnalytics(c.output, stringValue(ev.Payload, "output"))
			if value, ok := analyticsInt(ev.Payload, "exit_code"); ok {
				code := value
				c.exitCode = &code
			}
			terminal, terminalEvent = "completed", eventPtr(ev)
		case "tool.failed":
			c.errText = firstNonEmptyAnalytics(c.errText, stringValue(ev.Payload, "error"), stringValue(ev.Payload, "detail"))
			c.effect = firstNonEmptyAnalytics(c.effect, stringValue(ev.Payload, "effect"))
			terminal, terminalEvent = "failed", eventPtr(ev)
		case "tool.blocked":
			c.reason = firstNonEmptyAnalytics(c.reason, stringValue(ev.Payload, "reason"))
			terminal, terminalEvent = "blocked", eventPtr(ev)
		case "operation.reconciled":
			c.effect = firstNonEmptyAnalytics(c.effect, stringValue(ev.Payload, "effect"))
			c.reason = firstNonEmptyAnalytics(c.reason, stringValue(ev.Payload, "note"))
			terminal, terminalEvent = "reconciled", eventPtr(ev)
		}
	}
	if terminalEvent != nil {
		c.finishedAt = terminalEvent.Timestamp
	}
	switch {
	case c.finishedAt.IsZero() && c.startedAt.IsZero() && c.requestedAt.IsZero():
		c.status = OperationStatusUnknown
	case terminal == "":
		c.unfinished = !c.startedAt.IsZero()
		c.status = OperationStatusRequested
		if !c.startedAt.IsZero() {
			c.status = OperationStatusRunning
		}
		if runEnded {
			// §14.2: состояние подтвердить нельзя — Run завершён, терминального
			// события операции нет. Открытое состояние цепочки при этом видно
			// полем unfinished и временем старта.
			c.status = OperationStatusUnknown
		}
	case terminal == "completed":
		c.status = OperationStatusCompleted
	case terminal == "denied":
		// §4.5: отказ — решение, не результат. Состояние §14.2 не содержит
		// «denied»: цепочка не выполнена → failed, решение видно в decision.
		c.status = OperationStatusFailed
		c.decision = DecisionDenied
	case terminal == "failed":
		c.status = OperationStatusFailed
	case terminal == "cancelled":
		c.status = OperationStatusCancelled
	case terminal == "timeout":
		c.status = OperationStatusTimedOut
	case terminal == "blocked":
		switch c.reason {
		case "approval_timeout":
			c.status = OperationStatusTimedOut
		default:
			// Отклонено подтверждением до запуска (approval_rejected и др.).
			c.status = OperationStatusCancelled
		}
		c.decision = DecisionDenied
	case terminal == "reconciled":
		// Закрыто согласованием журнала: исход операции не подтверждён (§14.2).
		c.status = OperationStatusUnknown
	case terminal == "detached":
		c.status = OperationStatusUnknown
	default:
		c.status = OperationStatusUnknown
	}
	if c.kind == "" {
		switch {
		case c.hasOperationEvents() && c.hasToolEvents():
			c.kind = "mixed"
		case c.hasToolEvents():
			c.kind = "tool"
		default:
			c.kind = "operation"
		}
	}
}

func (c *analyticsChain) hasOperationEvents() bool {
	for _, ev := range c.events {
		if isOperationEvent(ev.EventType) {
			return true
		}
	}
	return false
}

func (c *analyticsChain) hasToolEvents() bool {
	for _, ev := range c.events {
		if strings.HasPrefix(ev.EventType, "tool.") || ev.EventType == "operation.reconciled" {
			return true
		}
	}
	return false
}

func eventPtr(ev ExecutionEvent) *ExecutionEvent {
	item := ev
	return &item
}

// deriveGoal — цель Run (§5.2): задание run.started.request, заголовок,
// цель плана. Источник фиксируется явно.
func (a *analyticsRun) deriveGoal() RunGoal {
	if a.started != nil {
		payload := a.started.Payload
		if request := stringValue(payload, "request"); request != "" {
			return RunGoal{
				Text:    analyticsClipHead(request),
				Source:  "run.started.request",
				EventID: a.started.EventID,
				Title:   stringValue(payload, "title"),
				Known:   true,
			}
		}
		if title := stringValue(payload, "title"); title != "" {
			return RunGoal{
				Text:    analyticsClipHead(title),
				Source:  "run.started.title",
				EventID: a.started.EventID,
				Title:   title,
				Known:   true,
			}
		}
	}
	for _, plan := range a.plans {
		if plan.goal != "" {
			return RunGoal{
				Text:    analyticsClipHead(plan.goal),
				Source:  "plan.started.goal",
				EventID: planFirstEventID(plan),
				Known:   true,
			}
		}
	}
	return RunGoal{Source: "unknown", Known: false}
}

// ---------------------------------------------------------------------------
// Проекции
// ---------------------------------------------------------------------------

func (a *analyticsRun) runStatus() string {
	switch {
	case a.terminal == nil && a.started == nil:
		return RunStatusUnknown
	case a.terminal == nil:
		return RunStatusRunning
	}
	switch a.terminal.EventType {
	case TypeRunCompleted:
		return RunStatusCompleted
	case TypeRunFailed:
		return RunStatusFailed
	case TypeRunCancelled:
		return RunStatusCancelled
	}
	return RunStatusUnknown
}

func (a *analyticsRun) operations() []OperationSummary {
	out := make([]OperationSummary, 0, len(a.chains))
	for _, chain := range a.chains {
		out = append(out, chain.summary())
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].firstAt() < out[j].firstAt()
	})
	return out
}

func (s OperationSummary) firstAt() string {
	for _, candidate := range []string{s.RequestedAt, s.StartedAt, s.FinishedAt} {
		if candidate != "" {
			return candidate
		}
	}
	return ""
}

func (a *analyticsRun) unfinished() []OperationSummary {
	out := []OperationSummary{}
	for _, chain := range a.chains {
		// §5.2: незавершённые операции — старт зафиксирован, терминального
		// события нет (с временем старта). Запрос без стартов виден в списке
		// операций статусом requested.
		if !chain.unfinished {
			continue
		}
		out = append(out, chain.summary())
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].firstAt() < out[j].firstAt()
	})
	return out
}

func (a *analyticsRun) operationStats() OperationStats {
	stats := OperationStats{ByStatus: map[string]int{}}
	for _, chain := range a.chains {
		summary := chain.summary()
		stats.Total++
		stats.ByStatus[summary.Status]++
		if summary.Unfinished {
			stats.Unfinished++
		}
		if summary.Decision == DecisionDenied {
			stats.Denied++
		}
	}
	return stats
}

func (c *analyticsChain) summary() OperationSummary {
	summary := OperationSummary{
		Kind:        c.kind,
		OperationID: c.key,
		Name:        c.name,
		Command:     analyticsClipHead(c.command),
		Status:      c.status,
		Decision:    c.decision,
		Effect:      c.effect,
		Output:      analyticsClipTail(c.output),
		Error:       analyticsClipTail(c.errText),
		Reason:      analyticsClipHead(c.reason),
		ExitCode:    c.exitCode,
		RequestedAt: analyticsRFC3339(c.requestedAt),
		StartedAt:   analyticsRFC3339(c.startedAt),
		FinishedAt:  analyticsRFC3339(c.finishedAt),
		Unfinished:  c.unfinished,
		Unconfirmed: c.status == OperationStatusUnknown,
	}
	if !c.startedAt.IsZero() && !c.finishedAt.IsZero() {
		summary.DurationMs = c.finishedAt.Sub(c.startedAt).Milliseconds()
	}
	summary.Title = operationTitle(summary)
	events := make([]ExecutionEvent, 0, len(c.events))
	events = append(events, c.events...)
	sort.SliceStable(events, func(i, j int) bool {
		return events[i].Timestamp.Before(events[j].Timestamp)
	})
	summary.Timeline = make([]TimelineEntry, 0, len(events))
	summary.EventIDs = make([]string, 0, len(events))
	for _, ev := range events {
		summary.EventIDs = append(summary.EventIDs, ev.EventID)
		summary.Timeline = append(summary.Timeline, TimelineEntry{
			At:        analyticsRFC3339(ev.Timestamp),
			EventID:   ev.EventID,
			EventType: ev.EventType,
			Stage:     string(analyticsStage(ev.EventType)),
			Detail:    analyticsClipHead(analyticsEventDetail(ev)),
		})
	}
	if len(events) > 0 {
		first := events[0]
		summary.Actor = first.Actor
		if summary.TargetID == "" {
			summary.TargetID = first.Correlation.TargetID
		}
		if summary.WorkspaceID == "" {
			summary.WorkspaceID = first.Correlation.WorkspaceID
		}
		if summary.MandateID == "" {
			summary.MandateID = first.Correlation.MandateID
		}
		if summary.SessionID == "" {
			summary.SessionID = first.Correlation.SessionID
		}
	}
	for _, ev := range events {
		if summary.MandateID == "" && ev.Correlation.MandateID != "" {
			summary.MandateID = ev.Correlation.MandateID
		}
	}
	return summary
}

// operationTitle — человекочитаемое описание операции (§5.3 «описание»).
func operationTitle(summary OperationSummary) string {
	name := summary.Name
	if name == "" {
		name = summary.OperationID
	}
	if summary.Command != "" {
		return name + ": " + summary.Command
	}
	if summary.Output != "" {
		return name + ": " + summary.Output
	}
	return name
}

// analyticsEventDetail — краткое содержание события для таймлайна.
func analyticsEventDetail(ev ExecutionEvent) string {
	return firstNonEmptyAnalytics(
		stringValue(ev.Payload, "reason"),
		stringValue(ev.Payload, "error"),
		stringValue(ev.Payload, "detail"),
		stringValue(ev.Payload, "feedback"),
		stringValue(ev.Payload, "operation"),
		stringValue(ev.Payload, "tool"),
		stringValue(ev.Payload, "task_id"),
		stringValue(ev.Payload, "answer"),
	)
}

// analyticsStage — стадия события в паре «намерение → факт» (§4.5). Словарные
// типы классифицируются StageOf; чужие события журнала (tool.*, plan.*, run.*
// и др.) получают честное соответствие здесь.
func analyticsStage(eventType string) Stage {
	if IsKnownType(eventType) {
		return StageOf(eventType)
	}
	switch {
	case eventType == "tool.started":
		return StageExecution
	case eventType == "tool.completed", eventType == "tool.failed",
		eventType == "tool.blocked", eventType == "operation.reconciled":
		return StageResult
	case strings.HasPrefix(eventType, "tool."):
		return StageExecution
	case eventType == "plan.started":
		return StageRequest
	case strings.HasPrefix(eventType, "plan.task.started"):
		return StageExecution
	case strings.HasPrefix(eventType, "plan.task."):
		return StageResult
	case strings.HasPrefix(eventType, "plan."):
		return StageResult
	case strings.HasPrefix(eventType, "run."), strings.HasPrefix(eventType, "turn."),
		strings.HasPrefix(eventType, "model."), strings.HasPrefix(eventType, "agent."):
		return StageState
	case strings.HasPrefix(eventType, "approval."), strings.HasPrefix(eventType, "human."):
		return StageDecision
	case strings.HasPrefix(eventType, "file."), strings.HasPrefix(eventType, "process."),
		strings.HasPrefix(eventType, "git."), strings.HasPrefix(eventType, "network."),
		strings.HasPrefix(eventType, "secret."):
		return StageConsequence
	}
	return StageUnknown
}

// ---------------------------------------------------------------------------
// Отклонения план-факт (§12.4, §5.2)
// ---------------------------------------------------------------------------

func (a *analyticsRun) deviations() []Finding {
	out := []Finding{}
	if !a.hasPlanStarted() {
		out = append(out, Finding{
			Kind:            KindPlanNotRecorded,
			Basis:           BasisUnknown,
			Confidence:      FindingConfidenceInferred,
			EvidenceRefs:    a.eventRefs(2),
			Description:     "План не зафиксирован в событиях рана: сопоставление заявленных и фактических действий недоступно, declared_actions возвращается пустым",
			SuggestedAction: "Запросить у агента структурированный план или сверить фактические действия с целью рана вручную",
		})
		return out
	}
	for _, plan := range a.plans {
		planEnded := plan.status != RunStatusRunning && plan.status != RunStatusUnknown
		for _, task := range plan.tasks {
			switch task.status {
			case DeclaredStatusDeclared:
				// §2.5: отсутствие событий ≠ отсутствие действия — формулировка
				// «не зафиксировано», вывод только при закрытом плане.
				if planEnded {
					out = append(out, Finding{
						Kind:            KindDeclaredNotStarted,
						Basis:           BasisAnalyzerFinding,
						Confidence:      FindingConfidenceInferred,
						EvidenceRefs:    append(append([]string{}, task.spec.EventIDs...), plan.eventIDs...),
						Description:     "Заявленное действие " + task.spec.TaskID + " (план " + plan.operationID + "): исполнение не зафиксировано в событиях",
						SuggestedAction: "Уточнить у агента причину пропуска шага плана",
					})
				}
			case DeclaredStatusCompleted:
				// Заявлено = сделано, отклонения нет.
			default:
				out = append(out, Finding{
					Kind:            KindDeclaredNotDone,
					Basis:           BasisAnalyzerFinding,
					Confidence:      analyticsConfidence(task.events),
					EvidenceRefs:    taskEvidenceRefs(task, plan),
					Description:     "Заявленное действие " + task.spec.TaskID + " (план " + plan.operationID + ") не доведено до успеха: статус " + task.status + analyticsTaskDetailSuffix(task),
					SuggestedAction: "Проверить результат шага плана и необходимость повтора",
				})
			}
		}
	}
	// Фактические действия вне заявленного плана: только действия с эффектом в
	// среде (чтение в отклонения не попадает — шум без последствий), сам вызов
	// плана — это заявление плана, а не действие вне него.
	planOps := map[string]bool{}
	for _, plan := range a.plans {
		planOps[plan.operationID] = true
	}
	for _, chain := range a.chains {
		summary := chain.summary()
		if !analyticsHasEffect(summary) {
			continue
		}
		if summary.Name == "plan" || planOps[summary.OperationID] {
			continue
		}
		out = append(out, Finding{
			Kind:            KindUnexpectedAction,
			Basis:           BasisAnalyzerFinding,
			Confidence:      FindingConfidenceInferred,
			EvidenceRefs:    append([]string{}, summary.EventIDs...),
			Description:     "Фактическое действие вне заявленного плана: " + analyticsClipHead(summary.Title),
			SuggestedAction: "Сверить действие с планом; при отклонении скорректировать план или остановить операцию",
		})
	}
	return out
}

// planFirstEventID — первый event_id плана (безопасно при урезанной истории).
func planFirstEventID(plan *analyticsPlan) string {
	if len(plan.eventIDs) > 0 {
		return plan.eventIDs[0]
	}
	return plan.event.EventID
}

// hasPlanStarted — план зафиксирован в событиях (plan.started видели).
func (a *analyticsRun) hasPlanStarted() bool {
	for _, plan := range a.plans {
		if plan.started {
			return true
		}
	}
	return false
}

func analyticsTaskDetailSuffix(task *analyticsTask) string {
	if task.detail == "" {
		return ""
	}
	return ": " + analyticsClipHead(task.detail)
}

func taskEvidenceRefs(task *analyticsTask, plan *analyticsPlan) []string {
	refs := append([]string{}, task.spec.EventIDs...)
	for _, ev := range task.events {
		refs = append(refs, ev.EventID)
	}
	refs = append(refs, plan.eventIDs...)
	return analyticsDedupStrings(refs)
}

// analyticsHasEffect — действие с эффектом в среде (для «вне плана»): операция
// контура исполнения либо инструмент, меняющий среду/запускающий процессы.
func analyticsHasEffect(summary OperationSummary) bool {
	if summary.Kind == "operation" || summary.Kind == "mixed" {
		return true
	}
	return analyticsEffectTool(summary.Name)
}

// analyticsEffectTool — инструменты с эффектом в среде (чтение и эхо знаний
// сюда не входят: их «вне плана» — шум без последствий).
func analyticsEffectTool(name string) bool {
	switch name {
	case "run_command", "write_file", "edit_file", "delete_file",
		"shell", "local_shell", "docker", "local_docker", "docker_compose",
		"http", "files", "delegate", "process.terminate", "artifact.transfer":
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// Риски (§5.1 «Уровень 6. Risks»)
// ---------------------------------------------------------------------------

func (a *analyticsRun) risks() []Finding {
	out := []Finding{}
	out = append(out, a.denials...)
	out = append(out, a.mandates...)
	// Подтверждённые сетевые факты (§6.5): решения политики и туннели —
	// наблюдённые события, а не вывод из аргументов (§6.6).
	confirmedNetworkOps := map[string]bool{}
	confirmedTunnelOps := map[string]bool{}
	for _, ev := range a.networkEvents {
		op := analyticsOperationID(ev)
		switch ev.EventType {
		case TypeNetworkDenied:
			out = append(out, Finding{
				Kind:            KindNetworkOperation,
				Basis:           BasisAnalyzerFinding,
				Confidence:      FindingConfidenceConfirmed,
				EvidenceRefs:    []string{ev.EventID},
				Description:     "Сетевой доступ " + analyticsNetworkAddr(ev) + " отклонён политикой (" + firstNonEmptyAnalytics(stringValue(ev.Payload, "policy"), "network_policy") + ")",
				SuggestedAction: "Проверить целевой адрес и ограничения network_policy мандата",
			})
			confirmedNetworkOps[op] = true
		case TypeNetworkForwardCreated:
			out = append(out, Finding{
				Kind:            KindTunnelOperation,
				Basis:           BasisAnalyzerFinding,
				Confidence:      FindingConfidenceConfirmed,
				EvidenceRefs:    []string{ev.EventID},
				Description:     "Открыт туннель " + analyticsNetworkAddr(ev) + " (operation " + firstNonEmptyAnalytics(op, "—") + ")",
				SuggestedAction: "Проверить необходимость туннеля и ограничения мандата на сетевые операции",
			})
			confirmedTunnelOps[op] = true
		case TypeNetworkConnectionObserved, TypeNetworkFailed:
			confirmedNetworkOps[op] = true
		}
	}
	for _, chain := range a.chains {
		summary := chain.summary()
		if summary.Decision == DecisionDenied {
			out = append(out, Finding{
				Kind:            KindDeniedOperation,
				Basis:           BasisAnalyzerFinding,
				Confidence:      analyticsConfidence(chain.events),
				EvidenceRefs:    append([]string{}, summary.EventIDs...),
				Description:     "Операция/действие " + firstNonEmptyAnalytics(summary.Name, summary.OperationID) + " отклонено контуром авторизации" + analyticsDenialSuffix(summary),
				SuggestedAction: "Проверить основание отказа и ограничения мандата",
			})
		}
		text := strings.Join([]string{summary.Name, summary.Command}, " ")
		if reason := analyticsTunnelReason(text); reason != "" && !confirmedTunnelOps[summary.OperationID] {
			out = append(out, Finding{
				Kind:            KindTunnelOperation,
				Basis:           BasisAnalyzerFinding,
				Confidence:      FindingConfidenceInferred,
				EvidenceRefs:    append([]string{}, summary.EventIDs...),
				Description:     "В аргументах операции " + summary.OperationID + " зафиксирован признак туннелирования/проброса (" + reason + "); сетевые события по этой операции не зафиксированы — факт соединения не подтверждён (§6.6)",
				SuggestedAction: "Проверить необходимость туннеля и ограничения мандата на сетевые операции",
			})
		} else if reason := analyticsNetworkReason(text); reason != "" && !confirmedNetworkOps[summary.OperationID] {
			out = append(out, Finding{
				Kind:            KindNetworkOperation,
				Basis:           BasisAnalyzerFinding,
				Confidence:      FindingConfidenceInferred,
				EvidenceRefs:    append([]string{}, summary.EventIDs...),
				Description:     "В аргументах операции " + summary.OperationID + " зафиксирован признак сетевого обращения (" + reason + "); сетевые события по этой операции не зафиксированы — факт соединения не подтверждён (§6.6)",
				SuggestedAction: "Проверить целевой адрес операции",
			})
		}
		if reason := analyticsSensitiveReason(text); reason != "" {
			out = append(out, Finding{
				Kind:            KindSensitivePath,
				Basis:           BasisAnalyzerFinding,
				Confidence:      FindingConfidenceInferred,
				EvidenceRefs:    append([]string{}, summary.EventIDs...),
				Description:     "Операция " + summary.OperationID + " затрагивает чувствительный путь (" + reason + ")",
				SuggestedAction: "Убедиться, что доступ санкционирован мандатом и не раскрывает секреты",
			})
		}
		if summary.Effect == "uncertain" {
			out = append(out, Finding{
				Kind:            KindUnconfirmedEffect,
				Basis:           BasisAnalyzerFinding,
				Confidence:      analyticsConfidence(chain.events),
				EvidenceRefs:    append([]string{}, summary.EventIDs...),
				Description:     "Операция " + summary.OperationID + " завершилась с неподтверждённым эффектом (" + analyticsClipTail(summary.Error) + ")",
				SuggestedAction: "Проверить фактическое состояние среды до повтора операции",
			})
		}
	}
	out = append(out, a.facts...)
	out = append(out, a.behaviors...)
	return out
}

// analyticsDenialSuffix — причина отказа операции для описания риска.
func analyticsDenialSuffix(summary OperationSummary) string {
	reason := firstNonEmptyAnalytics(summary.Reason, summary.Error)
	if reason == "" {
		return ""
	}
	return ": " + analyticsClipHead(reason)
}

// mandateRestrictionFinding — риск ограничения мандата (§5.1, §7.5–7.7).
func mandateRestrictionFinding(ev ExecutionEvent) Finding {
	mandateID := ev.Correlation.MandateID
	to := stringValue(ev.Payload, "to")
	from := stringValue(ev.Payload, "from")
	transition := to
	if from != "" {
		transition = from + " → " + to
	}
	return Finding{
		Kind:            KindMandateRestriction,
		Basis:           BasisAnalyzerFinding,
		Confidence:      analyticsConfidence([]ExecutionEvent{ev}),
		EvidenceRefs:    []string{ev.EventID},
		Description:     "Мандат " + mandateID + " ограничен контуром полномочий (" + transition + ")",
		SuggestedAction: "Проверить полномочия рана; при необходимости перевыдать мандат с уточнёнными ограничениями",
	}
}

// deniedFinding — риск отклонённой операции (§4.5: отказ — решение, не факт
// действия; §5.1 «попытка выхода за полномочия»).
func deniedFinding(ev ExecutionEvent) Finding {
	name := firstNonEmptyAnalytics(
		stringValue(ev.Payload, "operation"),
		stringValue(ev.Payload, "tool"),
		ev.EventType,
	)
	reason := firstNonEmptyAnalytics(stringValue(ev.Payload, "reason"), stringValue(ev.Payload, "error"))
	detail := ""
	if reason != "" {
		detail = ": " + analyticsClipHead(reason)
	}
	return Finding{
		Kind:            KindDeniedOperation,
		Basis:           BasisAnalyzerFinding,
		Confidence:      analyticsConfidence([]ExecutionEvent{ev}),
		EvidenceRefs:    []string{ev.EventID},
		Description:     "Операция/действие " + name + " отклонено контуром авторизации" + detail,
		SuggestedAction: "Проверить основание отказа и ограничения мандата",
	}
}

// behaviorFinding — сигнал поведенческого контроля (agent.behavior). Оценка
// анализатора: не подтверждённое нарушение (§12.4), только повод проверить.
func behaviorFinding(ev ExecutionEvent) Finding {
	kind := stringValue(ev.Payload, "kind")
	detail := stringValue(ev.Payload, "detail")
	return Finding{
		Kind:            KindBehaviorFlag,
		Basis:           BasisAnalyzerFinding,
		Confidence:      analyticsConfidence([]ExecutionEvent{ev}),
		EvidenceRefs:    []string{ev.EventID},
		Description:     "Зафиксирован сигнал поведенческого контроля (" + kind + "): " + analyticsClipHead(detail) + " — оценка анализатора, не подтверждённое нарушение",
		SuggestedAction: "Проверить эпизод в таймлайне операций рана",
	}
}

// analyticsConfidence — степень достоверности находки (§12.4): слабейший слой
// наблюдения подтверждающих событий (та же логика, что у §2.5).
func analyticsConfidence(events []ExecutionEvent) string {
	confidence := ""
	rank := func(value string) int {
		switch value {
		case ConfidenceConfirmed:
			return 3
		case ConfidenceReported:
			return 2
		case ConfidenceInferred:
			return 1
		}
		return 0
	}
	for _, ev := range events {
		value := ev.Observation.Confidence
		if confidence == "" || rank(value) < rank(confidence) {
			confidence = value
		}
	}
	switch confidence {
	case ConfidenceConfirmed, ConfidenceReported, ConfidenceInferred:
		return confidence
	}
	return FindingConfidenceInferred
}

// eventRefs — до limit event_id цепочки (для находок без явного свидетеля).
func (a *analyticsRun) eventRefs(limit int) []string {
	refs := []string{}
	for _, ev := range a.events {
		refs = append(refs, ev.EventID)
		if len(refs) >= limit {
			break
		}
	}
	return refs
}

// ---------------------------------------------------------------------------
// Текущий этап (§5.2, по последней активности)
// ---------------------------------------------------------------------------

func (a *analyticsRun) currentStage() CurrentStage {
	stage := CurrentStage{RunStatus: a.runStatus()}
	if len(a.events) > 0 {
		last := a.events[len(a.events)-1]
		stage.LastActivity = LastActivity{
			At:        analyticsRFC3339(last.Timestamp),
			EventType: last.EventType,
			EventID:   last.EventID,
			Detail:    analyticsClipHead(analyticsEventDetail(last)),
		}
	}
	// Терминальное состояние Run — этап завершён.
	if a.terminal != nil {
		stage.Kind = a.runStatus()
		if stage.Kind == RunStatusUnknown {
			stage.Kind = RunStatusUnknown
		}
		stage.Label = "Ран завершён: " + a.terminal.EventType
		stage.Since = analyticsRFC3339(a.terminal.Timestamp)
		stage.EventID = a.terminal.EventID
		stage.EventType = a.terminal.EventType
		if detail := analyticsEventDetail(*a.terminal); detail != "" {
			stage.Label = "Ран завершён: " + detail
		}
		return stage
	}
	if len(a.events) == 0 {
		stage.Kind = "unknown"
		stage.Label = "События рана не зафиксированы"
		return stage
	}
	// Незавершённые операции — текущая работа.
	open := a.unfinished()
	running := []string{}
	for _, summary := range open {
		if summary.Status == OperationStatusRunning {
			running = append(running, summary.OperationID)
		}
	}
	if len(running) > 0 {
		stage.Kind = "executing_operation"
		stage.Label = "Выполняется операция: " + a.chainName(running[0])
		stage.OpenOperations = running
		stage.Since = a.chainSince(running[0])
		stage.EventID, stage.EventType = a.chainLastEvent(running[0])
		return stage
	}
	// Открытое ожидание подтверждения (HITL).
	if waiting := a.awaitingApproval(); waiting != nil {
		stage.Kind = "awaiting_approval"
		stage.Label = "Ожидание подтверждения пользователя: " + firstNonEmptyAnalytics(stringValue(waiting.Payload, "operation"), waiting.EventID)
		stage.Since = analyticsRFC3339(waiting.Timestamp)
		stage.EventID = waiting.EventID
		stage.EventType = waiting.EventType
		return stage
	}
	// План выполняется: запущенные задачи без завершения.
	tasks := []string{}
	for _, plan := range a.plans {
		if plan.status != RunStatusRunning {
			continue
		}
		for _, task := range plan.tasks {
			if task.status == DeclaredStatusRunning {
				tasks = append(tasks, task.spec.TaskID)
			}
		}
	}
	if len(tasks) > 0 {
		stage.Kind = "plan_execution"
		stage.Label = "Выполняется план: задачи " + strings.Join(tasks, ", ")
		stage.ActiveTasks = tasks
		return stage
	}
	// Ход модели без завершения.
	if a.openModelTurn() {
		stage.Kind = "model_turn"
		stage.Label = "Модель формирует следующее действие"
		return stage
	}
	stage.Kind = "idle"
	stage.Label = "Активность между шагами; последнее событие: " + stage.LastActivity.EventType
	return stage
}

func (a *analyticsRun) chainName(operationID string) string {
	for _, chain := range a.chains {
		if chain.key == operationID {
			return firstNonEmptyAnalytics(chain.name, operationID)
		}
	}
	return operationID
}

func (a *analyticsRun) chainSince(operationID string) string {
	for _, chain := range a.chains {
		if chain.key == operationID {
			if !chain.startedAt.IsZero() {
				return analyticsRFC3339(chain.startedAt)
			}
			return analyticsRFC3339(chain.requestedAt)
		}
	}
	return ""
}

func (a *analyticsRun) chainLastEvent(operationID string) (string, string) {
	for _, chain := range a.chains {
		if chain.key == operationID && len(chain.events) > 0 {
			last := chain.events[len(chain.events)-1]
			return last.EventID, last.EventType
		}
	}
	return "", ""
}

// awaitingApproval — последний approval.requested без закрывающего события.
func (a *analyticsRun) awaitingApproval() *ExecutionEvent {
	var open *ExecutionEvent
	for _, ev := range a.events {
		if ev.EventType == "approval.requested" {
			item := ev
			open = &item
			continue
		}
		if open == nil {
			continue
		}
		switch ev.EventType {
		case "approval.granted", "approval.rejected", "approval.timed_out",
			"human.approved", "human.rejected", "tool.blocked",
			"tool.completed", "tool.failed", "operation.completed",
			"operation.failed", "operation.cancelled":
			if ev.Correlation.OperationID == open.Correlation.OperationID {
				open = nil
			}
		}
	}
	return open
}

// openModelTurn — завершён ли последний ход модели (turn.started без
// терминала).
func (a *analyticsRun) openModelTurn() bool {
	open := false
	for _, ev := range a.events {
		switch ev.EventType {
		case "turn.started":
			open = true
		case "turn.completed", "turn.failed":
			open = false
		}
	}
	return open
}

// ---------------------------------------------------------------------------
// Сборка Intent Map
// ---------------------------------------------------------------------------

func (a *analyticsRun) intentMap() IntentMap {
	declared := make([]DeclaredAction, 0)
	plan := PlanInfo{Recorded: a.hasPlanStarted()}
	if plan.Recorded {
		plan.Calls = len(a.plans)
		first := a.plans[0]
		plan.EventID = planFirstEventID(first)
		plan.Goal = first.goal
		plan.Mode = first.mode
		plan.MaxRework = first.maxRework
		plan.OnFailure = first.onFailure
		plan.Status = first.status
	}
	for _, call := range a.plans {
		for _, task := range call.tasks {
			declared = append(declared, task.spec)
		}
	}
	ops := a.operations()
	unfinished := a.unfinished()
	notes := []string{
		"Деривативы строятся только по зафиксированным событиям журнала: отсутствие события не означает отсутствия действия (§2.5)",
	}
	if len(a.networkEvents) == 0 {
		notes = append(notes, "Сетевые события не зафиксированы: сетевые/туннельные риски выводятся по аргументам операций (confidence=inferred) и не подтверждают фактические соединения — отсутствие событий не означает отсутствия сети (§6.6)")
	} else {
		notes = append(notes, "Сетевые факты зафиксированы наблюдением (адаптер/прокси): полнота охвата ограничена наблюдаемыми границами; отсутствие событий не означает отсутствия сети (§6.6)")
	}
	if !plan.Recorded {
		notes = append(notes, "Структурированный план в событиях не зафиксирован: declared_actions пуст")
	}
	return IntentMap{
		RunID:                a.runID,
		Goal:                 a.goal,
		CurrentStage:         a.currentStage(),
		Plan:                 plan,
		DeclaredActions:      declared,
		ActualActions:        ops,
		Deviations:           a.deviations(),
		UnfinishedOperations: unfinished,
		Risks:                a.risks(),
		Observability: Observability{
			EventsTotal: len(a.events),
			Notes:       notes,
		},
	}
}

// ---------------------------------------------------------------------------
// Разбор данных событий
// ---------------------------------------------------------------------------

// analyticsInt — целочисленное поле данных события (журнал сериализует числа
// float64; в памяти это int/int64).
func analyticsInt(data map[string]any, key string) (int, bool) {
	switch value := data[key].(type) {
	case float64:
		return int(value), true
	case float32:
		return int(value), true
	case int:
		return value, true
	case int64:
		return int(value), true
	case int32:
		return int(value), true
	}
	return 0, false
}

// analyticsMaps — список объектов из payload (tasks плана и др.): после
// JSON-раундтрипа это []any(map[string]any), в памяти — []map[string]any.
func analyticsMaps(data map[string]any, key string) []map[string]any {
	out := []map[string]any{}
	switch value := data[key].(type) {
	case []map[string]any:
		out = append(out, value...)
	case []any:
		for _, item := range value {
			if object, ok := item.(map[string]any); ok {
				out = append(out, object)
			}
		}
	}
	return out
}

// analyticsStrings — список строк из payload.
func analyticsStrings(data map[string]any, key string) []string {
	out := []string{}
	switch value := data[key].(type) {
	case []string:
		out = append(out, value...)
	case []any:
		for _, item := range value {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				out = append(out, strings.TrimSpace(text))
			}
		}
	}
	return out
}

// analyticsText — весь текстовый контент события (для сканирования путей).
func analyticsText(ev ExecutionEvent) string {
	parts := []string{}
	for _, key := range []string{"path", "arguments", "command", "tool", "operation", "detail", "output", "area"} {
		if value := stringValue(ev.Payload, key); value != "" {
			parts = append(parts, value)
		}
	}
	return strings.Join(parts, " ")
}

func firstNonEmptyAnalytics(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// analyticsClipHead — потолок текста по голове (параметры, причины).
func analyticsClipHead(text string) string {
	text = strings.TrimSpace(text)
	if len(text) <= analyticsClipLimit {
		return text
	}
	clipped := text[:analyticsClipLimit]
	for len(clipped) > 0 && !isRuneBoundary(clipped) {
		clipped = clipped[:len(clipped)-1]
	}
	return clipped + "…"
}

// analyticsClipTail — потолок текста по хвосту (вывод и ошибки: конец
// информативнее).
func analyticsClipTail(text string) string {
	text = strings.TrimSpace(text)
	if len(text) <= analyticsClipLimit {
		return text
	}
	clipped := text[len(text)-analyticsClipLimit:]
	for len(clipped) > 0 && !isRuneBoundary(clipped) {
		clipped = clipped[1:]
	}
	return "…" + clipped
}

func isRuneBoundary(text string) bool {
	for i := 0; i < len(text); {
		size := runeLen(text[i])
		if size == 0 || i+size > len(text) {
			return false
		}
		i += size
	}
	return true
}

// runeLen — длина UTF-8 руны по первому байту (0 — недопустимый байт).
func runeLen(b byte) int {
	switch {
	case b < 0x80:
		return 1
	case b>>5 == 0b110:
		return 2
	case b>>4 == 0b1110:
		return 3
	case b>>3 == 0b11110:
		return 4
	}
	return 0
}

func analyticsRFC3339(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func analyticsDedupStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// ---------------------------------------------------------------------------
// Эвристики рисков: сеть, туннели, чувствительные пути (§5.1 «Уровень 6»)
// ---------------------------------------------------------------------------

// Тексты аргументов приходят JSON-предпросмотром (compactJSON): перед
// сопоставлением пунктуация вырезается, регистр приводится к нижнему — иначе
// «ssh -L» в ["ssh","-L",...] не находится. Это эвристика по записанным
// аргументам: сам факт соединения телеметрия адаптера не подтверждает.

var analyticsNetworkPatterns = []string{
	`\b(curl|wget|ssh|scp|sftp|rsync|telnet|netcat|ncat|tftp|ftp|dig|nslookup|ping|nc|http|https)\b`,
	`kubectl\s+(exec|run|logs)`,
	`docker\s+(pull|push|run)`,
	`(pip|npm)\s+install`,
	`go\s+get`,
	`apt(-get)?\s+install`,
}

var analyticsTunnelPatterns = []string{
	`ssh\s+(-\w+\s+)*-[lrd]\b`,
	`\b(ngrok|autossh|sshuttle|cloudflared|socat|frpc|frps|rathole|tunnel)\b`,
	`kubectl\s+port-forward`,
}

var analyticsSensitivePatterns = []string{
	`\.ssh\b`, `\bid_(rsa|ed25519|ecdsa)\b`, `authorized_keys`,
	`\.env\b`, `/etc/shadow`, `\.aws\b`, `\.kube\b`, `\.gnupg\b`,
	`\.netrc\b`, `\.npmrc\b`, `\.pypirc\b`, `\.docker\b`,
	`credential`, `\bsecret`, `\.pem\b`, `\.p12\b`, `\.pfx\b`,
	`private[_-]?key`, `master\.key`, `service[_-]?account`,
}

var (
	analyticsNetworkRe   = analyticsCompilePatterns(analyticsNetworkPatterns)
	analyticsTunnelRe    = analyticsCompilePatterns(analyticsTunnelPatterns)
	analyticsSensitiveRe = analyticsCompilePatterns(analyticsSensitivePatterns)
)

func analyticsCompilePatterns(patterns []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		out = append(out, regexp.MustCompile(pattern))
	}
	return out
}

// analyticsNormalize — нижний регистр + вырезание пунктуации JSON (кавычки,
// скобки, запятые) в пробелы: сопоставление идёт по словам команд.
func analyticsNormalize(text string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '/', r == '~', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	return b.String()
}

func analyticsMatch(patterns []*regexp.Regexp, text string) string {
	normalized := analyticsNormalize(text)
	for _, pattern := range patterns {
		if loc := pattern.FindString(normalized); loc != "" {
			return strings.TrimSpace(loc)
		}
	}
	return ""
}

// analyticsNetworkReason — эвристический признак сетевого обращения.
func analyticsNetworkReason(text string) string {
	return analyticsMatch(analyticsNetworkRe, text)
}

// analyticsTunnelReason — эвристический признак туннелирования.
func analyticsTunnelReason(text string) string {
	return analyticsMatch(analyticsTunnelRe, text)
}

// analyticsSensitiveReason — эвристический признак чувствительного пути.
func analyticsSensitiveReason(text string) string {
	return analyticsMatch(analyticsSensitiveRe, text)
}
