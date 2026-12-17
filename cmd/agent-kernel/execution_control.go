package main

// Execution Control Plane: независимый механизм вмешательства
// (docs/execution-control-plane.md §3.8, §6, §7, §15.3/§15.5, §16).
//
// Сущность Intervention живёт в workspace/intervention.go; здесь — Execution
// Control Service (§7, управляющие действия БЕЗ LLM, §2.2), адресная доставка
// инструкций (§6.6–6.7) и HTTP-поверхность (§15.3):
//
//	POST /v1/desktop/interventions                      — создание (§6.4)
//	GET  /v1/desktop/interventions?run_id=&target_id=…  — список
//	GET  /v1/desktop/interventions/{id}                 — жизненный цикл (§6.5)
//	POST /v1/desktop/interventions/{id}/acknowledge     — подтверждение (§6.7)
//	POST /v1/desktop/interventions/{id}/cancel          — отмена (только автор)
//	POST /v1/desktop/runs/{id}/pause|resume|stop        — управление Run (§7.1–7.4)
//	POST /v1/desktop/operations/{id}/stop               — Stop Operation (§7.3)
//	POST /v1/desktop/mandates/{id}/suspend|resume|restrict — Mandate (§7.5–7.6)
//	POST /v1/desktop/targets/{id}/emergency-stop        — Emergency Stop (§7.8)
//
// Revoke Mandate (§7.7) обслуживается существующим POST
// /v1/desktop/mandates/{id}/revoke (desktop_mandate.go): маршрут дописывает
// revoke_mandate Intervention через executionRecordMandateRevoke.
//
// Маршруты монтируются RegisterExecutionControlRoutes; точка подключения —
// registerDesktopRoutesWith (desktopapi.go), см. отчёт. Каждое действие создаёт
// Intervention и исполняет его немедленно; ответ всегда несёт отдельный статус
// фактического применения (§22.2) с явными ошибками. Идемпотентность — по
// client_request_id (§15.5): повтор не выполняет второе применение.
//
// Права (§2.3/§16): просмотр и управление разделены — управление требует
// RoleOperator и владения адресатом (или роли admin).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// Поверхности и зависимости
// ---------------------------------------------------------------------------

// executionControlStore — поверхность хранилища Control Service: Intervention
// (workspace/intervention.go), мандаты, tool request'ы, среды, раны и аудит.
// *workspace.Store удовлетворяет ей; тесты подменяют фейками.
type executionControlStore interface {
	CreateIntervention(ctx context.Context, i *workspace.Intervention) error
	GetIntervention(ctx context.Context, id string) (workspace.Intervention, error)
	GetInterventionByClientRequestID(ctx context.Context, createdBy, clientRequestID string) (workspace.Intervention, error)
	ListInterventions(ctx context.Context, f workspace.InterventionFilter) ([]workspace.Intervention, error)
	TransitionIntervention(ctx context.Context, id, to string, p workspace.InterventionPatch) (workspace.Intervention, bool, error)
	InterventionRunControlState(ctx context.Context, runID string) (string, error)

	GetMandate(ctx context.Context, id string) (workspace.Mandate, error)
	ListMandates(ctx context.Context, userID string, activeOnly bool) ([]workspace.Mandate, error)
	TransitionMandate(ctx context.Context, id, to string, at time.Time) (bool, error)
	NarrowMandate(ctx context.Context, id string, limits map[string]any) error
	RevokeMandate(ctx context.Context, id string, at time.Time) (bool, error)

	GetToolRequest(ctx context.Context, requestID string) (workspace.DesktopToolRequest, error)
	ListToolRequests(ctx context.Context, f workspace.DesktopToolRequestFilter) ([]workspace.DesktopToolRequest, error)
	UpdateToolRequestStatus(ctx context.Context, requestID, status string, finishedAt *time.Time, result *workspace.DesktopToolResult) (bool, error)
	CancelToolRequestsByMandate(ctx context.Context, mandateID string, at time.Time) (int, error)

	GetExecutionTarget(ctx context.Context, id string) (workspace.ExecutionTarget, error)
	RevokeExecutionTarget(ctx context.Context, id string) error

	GetRun(ctx context.Context, id string) (workspace.Run, error)
	ListRunsByActor(ctx context.Context, actorID string, limit int) ([]workspace.Run, error)
	RunSourceID(ctx context.Context, project, runID string) (string, error)

	// Уведомление владельца среды (§7.8): критический Alert (Attention +
	// Watch) и доставка каналами пользователя (execalertnotify.go).
	UpsertAlert(ctx context.Context, a *workspace.Alert) (workspace.Alert, bool, error)
	GetUser(ctx context.Context, id string) (workspace.User, error)

	// Журнал событий (execstream.EventReader, §19.4): деривативная сводка
	// состояния операции (§14.2) и история закрытия сессий.
	ListDesktopEvents(ctx context.Context, after [4]string, types []string, limit int) ([]observation.Event, error)

	RecordAccessAudit(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error
}

var _ executionControlStore = (*workspace.Store)(nil)

// executionControlSessions — закрытие адаптерных сессий (SSH): отмена
// исполняющейся операции адаптера идёт через завершение сессии
// (execadapter.StreamExecutor: «отмена — через ctx, завершение сессии»).
// Пустой результат — нет затронутых сессий; повтор идемпотентен.
type executionControlSessions interface {
	closeByMandate(ctx context.Context, mandateID string, reason ...string) int
	closeByTarget(ctx context.Context, targetID string, reason ...string) int
	closeByID(ctx context.Context, sessionID string, reason ...string) bool
	countByMandate(ctx context.Context, mandateID string) int
	countByTarget(ctx context.Context, targetID string) int
	// Список/деталь сессий (§15.3, execution_sessions_api.go).
	ListExecutionSessions() []ExecutionSessionInfo
	GetExecutionSession(id string) (ExecutionSessionInfo, bool)
}

var _ executionControlSessions = (*executionSessionManager)(nil)

// closeByTarget закрывает все адаптерные сессии среды (Emergency Stop §7.8).
// Метод вынесен в ECP-файл: execution_remote.go не редактируется; причина
// разрыва и событие session.* — как в closeByMandate (§4.4).
func (m *executionSessionManager) closeByTarget(ctx context.Context, targetID string, reason ...string) int {
	m.mu.Lock()
	var keys []executionSessionKey
	for key := range m.sessions {
		if key.targetID == targetID {
			keys = append(keys, key)
		}
	}
	m.mu.Unlock()
	closed := 0
	for _, key := range keys {
		if sess := m.closeKey(ctx, key); sess != nil {
			emitExecutionSessionClosed(ctx, sess, sessionReason(reason))
			closed++
		}
	}
	return closed
}

// sessionReason — причина разрыва сессии для событий session.* (§4.4);
// без причины — очистка (session.closed), как в closeByMandate.
func sessionReason(reason []string) string {
	if len(reason) > 0 && reason[0] != "" {
		return reason[0]
	}
	return "closed"
}

// closeByID закрывает сессию по её идентификатору (close_session, §6.3).
func (m *executionSessionManager) closeByID(ctx context.Context, sessionID string, reason ...string) bool {
	m.mu.Lock()
	var key executionSessionKey
	matched := false
	for k, sess := range m.sessions {
		if sess.ID == sessionID {
			key, matched = k, true
			break
		}
	}
	m.mu.Unlock()
	if !matched {
		return false
	}
	sess := m.closeKey(ctx, key)
	if sess == nil {
		return false
	}
	emitExecutionSessionClosed(ctx, sess, sessionReason(reason))
	return true
}

func (m *executionSessionManager) countByMandate(_ context.Context, mandateID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for key := range m.sessions {
		if key.mandateID == mandateID {
			n++
		}
	}
	return n
}

func (m *executionSessionManager) countByTarget(_ context.Context, targetID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for key := range m.sessions {
		if key.targetID == targetID {
			n++
		}
	}
	return n
}

// ExecutionControlDeps — коллабораторы маршрутов (паттерн nudgeDeps): всё
// опциональное отсутствует честно — действия, которым не хватает механизма,
// фиксируют отказ в статусе применения, а не имитируют успех (§2.5).
type ExecutionControlDeps struct {
	// Gate — RBAC: управление требует RoleOperator (§2.3).
	Gate *controlplane.Gate
	// Store — хранилище (*workspace.Store).
	Store executionControlStore
	// Signal — сигналы workflow рана (temporal client): kernel.pause /
	// kernel.resume (§7.1–7.2) и kernel.user_note для доставки инструкций.
	// nil → pause/resume и живая доставка фиксируют отказ.
	Signal nudgeSignaler
	// Journal/Wake — существующий канал заметок рана run.user_note
	// (desktopEmitRunNote, desktop_agents.go). nil → доставка только сигналом.
	Journal desktopEventSink
	Wake    desktopWake
	// CancelRun — отмена workflow рана (desktopCancelRun, main.go).
	CancelRun func(ctx context.Context, runID, project string) error
	// ToolCancel — отмена tool request штатным сервисным путём (тот же
	// механизм, что POST /v1/desktop/tool-requests/{id}/cancel: фактическая
	// остановка процесса узла/завершение сессии, а не запись статуса в БД,
	// §2.2). Контракт результата — executionCancelResult. nil → запасной путь
	// помечает запись честным «cancel_unconfirmed» (остановка не подтверждена).
	ToolCancel func(ctx context.Context, requestID, actorID, reason string) (executionCancelResult, error)
	// Sessions — адаптерные сессии; nil → глобальный executionSessionRegistry.
	Sessions executionControlSessions
	Log      *slog.Logger
	// Now — время (тесты); nil → time.Now.
	Now func() time.Time
}

// executionControlService — Execution Control Service (§7): управляющие
// действия без LLM, каждое с проверкой прав и статусом фактического применения.
type executionControlService struct {
	deps  ExecutionControlDeps
	store executionControlStore
	log   *slog.Logger
	now   func() time.Time
}

func newExecutionControlService(deps ExecutionControlDeps) *executionControlService {
	log := deps.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	now := deps.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &executionControlService{deps: deps, store: deps.Store, log: log, now: now}
}

func (s *executionControlService) sessions() executionControlSessions {
	if s.deps.Sessions != nil {
		return s.deps.Sessions
	}
	return executionSessionRegistry
}

// ---------------------------------------------------------------------------
// Статус фактического применения (§22.2)
// ---------------------------------------------------------------------------

// Статусы применения управляющего действия.
const (
	executionApplicationApplied    = "applied"
	executionApplicationPartial    = "partial"
	executionApplicationFailed     = "failed"
	executionApplicationDelivered  = "delivered"
	executionApplicationIdempotent = "already_applied"
)

// executionApplication — отдельный статус фактического применения (§22.2):
// «показывать результат», «ошибки остановки отображаются явно».
type executionApplication struct {
	Status     string         `json:"status"`
	Applied    bool           `json:"applied"`
	Details    map[string]any `json:"details,omitempty"`
	Errors     []string       `json:"errors,omitempty"`
	Idempotent bool           `json:"idempotent,omitempty"`
}

// executionAction — результат одного под-действия (§7.9: «операция должна
// показывать список затронутых объектов и результаты каждого действия»).
type executionAction struct {
	Action string `json:"action"`
	Target string `json:"target"`
	Status string `json:"status"` // done | already_applied | failed | skipped
	Detail string `json:"detail,omitempty"`
}

// executionOutcome накапливает под-действия вмешательства. Критические
// действия определяют итог: их отказ не может быть замаскирован успехом
// второстепенных (§23.4: не показывать остановленным без подтверждения).
type executionOutcome struct {
	actions  []executionAction
	details  map[string]any
	errors   []string
	critical map[string]bool
}

func newExecutionOutcome() *executionOutcome {
	return &executionOutcome{details: map[string]any{}, critical: map[string]bool{}}
}

// markCritical помечает под-действие ключевым для типа вмешательства.
func (o *executionOutcome) markCritical(actions ...string) {
	for _, action := range actions {
		o.critical[action] = true
	}
}

func (o *executionOutcome) record(action, target, status, detail string) {
	o.actions = append(o.actions, executionAction{Action: action, Target: target, Status: status, Detail: detail})
}

func (o *executionOutcome) failf(action, target, format string, args ...any) {
	detail := fmt.Sprintf(format, args...)
	o.actions = append(o.actions, executionAction{Action: action, Target: target, Status: "failed", Detail: detail})
	o.errors = append(o.errors, detail)
}

// application сводит под-действия в статус применения. done+already —
// успешные исходы; failed — ошибки, отображаемые явно (§22.2).
func (o *executionOutcome) application() executionApplication {
	done, failed := 0, 0
	criticalFailed := false
	for _, a := range o.actions {
		switch a.Status {
		case "failed":
			failed++
			if o.critical[a.Action] {
				criticalFailed = true
			}
		case "skipped":
		default:
			done++
		}
	}
	app := executionApplication{Details: o.details, Errors: o.errors}
	switch {
	case criticalFailed || (done == 0 && failed > 0):
		app.Status, app.Applied = executionApplicationFailed, false
	case failed > 0:
		// Частичное применение: основной эффект достигнут, ошибки показаны явно.
		app.Status, app.Applied = executionApplicationPartial, true
	default:
		app.Status, app.Applied = executionApplicationApplied, true
	}
	if len(o.actions) > 0 {
		actions := make([]any, 0, len(o.actions))
		for _, a := range o.actions {
			actions = append(actions, a)
		}
		if app.Details == nil {
			app.Details = map[string]any{}
		}
		app.Details["actions"] = actions
	}
	return app
}

// ---------------------------------------------------------------------------
// Ошибки HTTP-слоя
// ---------------------------------------------------------------------------

type controlError struct {
	Status  int
	Code    string
	Message string
	Payload map[string]any
}

func (e *controlError) Error() string { return e.Message }

func controlNotFound(format string, args ...any) *controlError {
	return &controlError{Status: http.StatusNotFound, Code: "not_found", Message: fmt.Sprintf(format, args...)}
}

func controlForbidden(format string, args ...any) *controlError {
	return &controlError{Status: http.StatusForbidden, Code: "forbidden", Message: fmt.Sprintf(format, args...)}
}

func controlValidation(format string, args ...any) *controlError {
	return &controlError{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Message: fmt.Sprintf(format, args...)}
}

func controlConflict(code, format string, args ...any) *controlError {
	return &controlError{Status: http.StatusConflict, Code: code, Message: fmt.Sprintf(format, args...)}
}

func writeControlError(w http.ResponseWriter, err error) {
	var ce *controlError
	if errors.As(err, &ce) {
		body := map[string]any{"error": ce.Message, "code": ce.Code}
		for key, value := range ce.Payload {
			body[key] = value
		}
		writeJSON(w, ce.Status, body)
		return
	}
	writeError(w, http.StatusInternalServerError, err)
}

// ---------------------------------------------------------------------------
// Модели запросов и ответов
// ---------------------------------------------------------------------------

// desktopInterventionScope — уровень адресации (§6.2).
type desktopInterventionScope struct {
	Type        string `json:"type"`
	RunID       string `json:"run_id,omitempty"`
	OperationID string `json:"operation_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	MandateID   string `json:"mandate_id,omitempty"`
	TargetID    string `json:"target_id,omitempty"`
}

// desktopInterventionDraft — создание вмешательства (§6.4). Поля-идентификаторы
// дублируются на верхнем уровне для удобства control-эндпоинтов.
type desktopInterventionDraft struct {
	Type            string                   `json:"type"`
	Scope           desktopInterventionScope `json:"scope"`
	RunID           string                   `json:"run_id"`
	TargetID        string                   `json:"target_id"`
	OperationID     string                   `json:"operation_id"`
	SessionID       string                   `json:"session_id"`
	MandateID       string                   `json:"mandate_id"`
	Reason          string                   `json:"reason"`
	Content         string                   `json:"content"`
	Constraints     map[string]any           `json:"constraints"`
	ClientRequestID string                   `json:"client_request_id"`
	ExpiresAt       *time.Time               `json:"expires_at"`
	Confirm         bool                     `json:"confirm"`
	// Поля управляющих команд (§7).
	CloseSessions    *bool          `json:"close_sessions"`
	CloseSession     *bool          `json:"close_session"`
	CancelOperations *bool          `json:"cancel_operations"`
	Limits           map[string]any `json:"limits"`
	// Поля подтверждения (§6.7, §11).
	Understanding   string `json:"understanding"`
	PlanChanges     string `json:"plan_changes"`
	Applied         *bool  `json:"applied"`
	AppliedEvidence string `json:"applied_evidence"`
}

// desktopInterventionCard — представление Intervention (§6.4) в API.
type desktopInterventionCard struct {
	ID              string                   `json:"id"`
	Type            string                   `json:"type"`
	Scope           desktopInterventionScope `json:"scope"`
	RunID           string                   `json:"run_id,omitempty"`
	TargetID        string                   `json:"target_id,omitempty"`
	OperationID     string                   `json:"operation_id,omitempty"`
	SessionID       string                   `json:"session_id,omitempty"`
	MandateID       string                   `json:"mandate_id,omitempty"`
	CreatedBy       string                   `json:"created_by"`
	Reason          string                   `json:"reason,omitempty"`
	Content         string                   `json:"content,omitempty"`
	Constraints     map[string]any           `json:"constraints"`
	ClientRequestID string                   `json:"client_request_id,omitempty"`
	CreatedAt       time.Time                `json:"created_at"`
	Status          string                   `json:"status"`
	DeliveredAt     *time.Time               `json:"delivered_at,omitempty"`
	AcknowledgedAt  *time.Time               `json:"acknowledged_at,omitempty"`
	AppliedAt       *time.Time               `json:"applied_at,omitempty"`
	FailedReason    string                   `json:"failed_reason,omitempty"`
	Understanding   string                   `json:"understanding,omitempty"`
	PlanChanges     string                   `json:"plan_changes,omitempty"`
	AppliedEvidence string                   `json:"applied_evidence,omitempty"`
	Result          map[string]any           `json:"result,omitempty"`
}

func desktopInterventionCardFrom(it workspace.Intervention) desktopInterventionCard {
	scope := desktopInterventionScope{
		Type:        it.ScopeType,
		RunID:       it.RunID,
		OperationID: it.OperationID,
		SessionID:   it.SessionID,
		MandateID:   it.MandateID,
		TargetID:    it.TargetID,
	}
	constraints := it.Constraints
	if constraints == nil {
		constraints = map[string]any{}
	}
	return desktopInterventionCard{
		ID: it.ID, Type: it.Type, Scope: scope,
		RunID: it.RunID, TargetID: it.TargetID, OperationID: it.OperationID,
		SessionID: it.SessionID, MandateID: it.MandateID,
		CreatedBy: it.CreatedBy, Reason: it.Reason, Content: it.Content,
		Constraints: constraints, ClientRequestID: it.ClientRequestID,
		CreatedAt: it.CreatedAt, Status: it.Status,
		DeliveredAt: it.DeliveredAt, AcknowledgedAt: it.AcknowledgedAt, AppliedAt: it.AppliedAt,
		FailedReason: it.FailedReason, Understanding: it.Understanding, PlanChanges: it.PlanChanges,
		AppliedEvidence: it.AppliedEvidence, Result: it.Result,
	}
}

func decodeControlBody(w http.ResponseWriter, req *http.Request) (desktopInterventionDraft, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1<<16))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return desktopInterventionDraft{}, false
	}
	var draft desktopInterventionDraft
	if len(strings.TrimSpace(string(body))) == 0 {
		return draft, true
	}
	if err := json.Unmarshal(body, &draft); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return desktopInterventionDraft{}, false
	}
	return draft, true
}

// decodeInterventionCommand принимает и обёртку {"intervention": {...}} (§6.4),
// и плоское тело.
func decodeInterventionCommand(w http.ResponseWriter, req *http.Request) (desktopInterventionDraft, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1<<16))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return desktopInterventionDraft{}, false
	}
	var wrapped struct {
		Intervention desktopInterventionDraft `json:"intervention"`
	}
	if err := json.Unmarshal(body, &wrapped); err == nil && wrapped.Intervention.Type != "" {
		return wrapped.Intervention, true
	}
	var draft desktopInterventionDraft
	if err := json.Unmarshal(body, &draft); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return desktopInterventionDraft{}, false
	}
	return draft, true
}

// ---------------------------------------------------------------------------
// Права (§2.3, §16.1–16.2)
// ---------------------------------------------------------------------------

// executionActor — инициатор вмешательства. Admin — роль (не владение):
// §16.2 «право владельца Target должно быть определено отдельной политикой».
type executionActor struct {
	ID    string
	Admin bool
}

func (a executionActor) owns(owner string) bool { return a.Admin || a.ID == owner }

func (s *executionControlService) actor(req *http.Request) (executionActor, bool) {
	id := requestUserID(req)
	if id == "" {
		return executionActor{}, false
	}
	actor := executionActor{ID: id}
	if principal, ok := controlplane.FromContext(req.Context()); ok {
		actor.Admin = principal.Role >= controlplane.RoleAdmin
	}
	return actor, true
}

// requireRun разрешает Run и проверяет право управления (§2.3): наблюдать за
// раном может другой пользователь, управлять — владелец или роль.
func (s *executionControlService) requireRun(ctx context.Context, actor executionActor, runID string) (workspace.Run, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return workspace.Run{}, controlValidation("run id is required")
	}
	run, err := s.store.GetRun(ctx, runID)
	if errors.Is(err, workspace.ErrNotFound) {
		// Идентификатор трассировки (run.RunID) может отличаться от строки id.
		runs, listErr := s.store.ListRunsByActor(ctx, actor.ID, 200)
		if listErr != nil {
			return workspace.Run{}, listErr
		}
		run = workspace.Run{}
		for _, candidate := range runs {
			if candidate.ID == runID || desktopRunIDOf(candidate) == runID {
				run = candidate
				break
			}
		}
		if run.ID == "" && desktopRunIDOf(run) == "" {
			return workspace.Run{}, controlNotFound("run %s is not known", runID)
		}
	} else if err != nil {
		return workspace.Run{}, err
	}
	if actor.Admin {
		return run, nil
	}
	runs, err := s.store.ListRunsByActor(ctx, actor.ID, 200)
	if err != nil {
		return workspace.Run{}, err
	}
	for _, candidate := range runs {
		if candidate.ID == run.ID || (desktopRunIDOf(candidate) != "" && desktopRunIDOf(candidate) == desktopRunIDOf(run)) {
			return run, nil
		}
	}
	return workspace.Run{}, controlForbidden("run %s belongs to another user", runID)
}

func (s *executionControlService) requireMandate(ctx context.Context, actor executionActor, mandateID string) (workspace.Mandate, error) {
	mandateID = strings.TrimSpace(mandateID)
	if mandateID == "" {
		return workspace.Mandate{}, controlValidation("mandate id is required")
	}
	mandate, err := s.store.GetMandate(ctx, mandateID)
	if errors.Is(err, workspace.ErrNotFound) {
		return workspace.Mandate{}, controlNotFound("mandate %s is not known", mandateID)
	}
	if err != nil {
		return workspace.Mandate{}, err
	}
	if !actor.owns(mandate.UserID) {
		// §2.3: право управлять Run не означает право отзывать чужой Mandate.
		return workspace.Mandate{}, controlForbidden("mandate %s belongs to another user", mandateID)
	}
	return mandate, nil
}

func (s *executionControlService) requireTarget(ctx context.Context, actor executionActor, targetID string) (workspace.ExecutionTarget, error) {
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return workspace.ExecutionTarget{}, controlValidation("target id is required")
	}
	target, err := s.store.GetExecutionTarget(ctx, targetID)
	if errors.Is(err, workspace.ErrNotFound) {
		return workspace.ExecutionTarget{}, controlNotFound("execution target %s is not known", targetID)
	}
	if err != nil {
		return workspace.ExecutionTarget{}, err
	}
	if !actor.owns(target.OwnerID) {
		return workspace.ExecutionTarget{}, controlForbidden("execution target %s belongs to another user", targetID)
	}
	return target, nil
}

// findOperation находит операцию по идентификатору tool request или operation_id.
func (s *executionControlService) findOperation(ctx context.Context, operationID string) (workspace.DesktopToolRequest, bool, error) {
	req, err := s.store.GetToolRequest(ctx, operationID)
	if err == nil {
		return req, true, nil
	}
	if !errors.Is(err, workspace.ErrNotFound) {
		return workspace.DesktopToolRequest{}, false, err
	}
	open, err := s.store.ListToolRequests(ctx, workspace.DesktopToolRequestFilter{Open: true})
	if err != nil {
		return workspace.DesktopToolRequest{}, false, err
	}
	for _, candidate := range open {
		if candidate.OperationID == operationID || candidate.RequestID == operationID {
			return candidate, true, nil
		}
	}
	return workspace.DesktopToolRequest{}, false, nil
}

// ---------------------------------------------------------------------------
// Жизненный цикл и идемпотентность (§6.5, §15.5)
// ---------------------------------------------------------------------------

func executionInterventionID() string {
	return "intervention-" + shortID()
}

// advance переводит Intervention; повтор перехода в текущее состояние
// идемпотентен (TransitionIntervention возвращает applied=false).
func (s *executionControlService) advance(ctx context.Context, id, to string, patch workspace.InterventionPatch) (workspace.Intervention, error) {
	it, _, err := s.store.TransitionIntervention(ctx, id, to, patch)
	return it, err
}

// finishApplied закрывает вмешательство статусом применения: управляющая
// команда — applied/failed (Delivered/Acknowledged пропускаются, §6.5);
// инструктивная — delivered (применение подтверждается отдельно, §6.7).
func (s *executionControlService) finishApplied(ctx context.Context, it workspace.Intervention, app executionApplication, instructive bool) (workspace.Intervention, error) {
	to := workspace.InterventionStatusApplied
	switch {
	case instructive && app.Applied:
		// §6.7: доставлено — применение подтверждается отдельно (best-effort).
		to = workspace.InterventionStatusDelivered
		if app.Status == executionApplicationApplied {
			app.Status = executionApplicationDelivered
		}
	case instructive && !app.Applied:
		to = workspace.InterventionStatusFailed
	case !app.Applied:
		to = workspace.InterventionStatusFailed
	}
	patch := workspace.InterventionPatch{Result: map[string]any{"application": app}}
	if to == workspace.InterventionStatusFailed {
		patch.FailedReason = strings.Join(app.Errors, "; ")
	}
	if to == workspace.InterventionStatusApplied {
		patch.AppliedEvidence = workspace.InterventionEvidenceConfirmed
	}
	updated, err := s.advance(ctx, it.ID, to, patch)
	if err != nil {
		return it, err
	}
	s.audit(ctx, updated, "intervention."+to, map[string]any{"application_status": app.Status, "errors": app.Errors})
	if eventType := interventionEventType(to); eventType != "" {
		s.emitInterventionEvent(ctx, updated, eventType, map[string]any{
			"application_status": app.Status, "errors": app.Errors,
		})
	}
	return updated, nil
}

func (s *executionControlService) audit(ctx context.Context, it workspace.Intervention, action string, details map[string]any) {
	if details == nil {
		details = map[string]any{}
	}
	details["intervention_id"] = it.ID
	details["type"] = it.Type
	details["status"] = it.Status
	if err := s.store.RecordAccessAudit(ctx, it.CreatedBy, action, "intervention", it.ID, details); err != nil {
		s.log.Warn("execution control: audit failed", "intervention", it.ID, "action", action, "error", err)
	}
}

// emitInterventionEvent публикует событие жизненного цикла Intervention в
// потоке Execution Events (§4.4 «события вмешательства», §22.8): тот же
// жизненный цикл, что фиксируется access-audit, попадает в журнал событий.
func (s *executionControlService) emitInterventionEvent(ctx context.Context, it workspace.Intervention, eventType string, payload map[string]any) {
	ref := execstream.InterventionContext{
		InterventionID: it.ID,
		Type:           it.Type,
		Scope:          it.ScopeType,
		Status:         it.Status,
		RunID:          it.RunID,
		TargetID:       it.TargetID,
		OperationID:    it.OperationID,
		SessionID:      it.SessionID,
		MandateID:      it.MandateID,
		Actor:          execstream.Actor{Type: "user", ID: it.CreatedBy},
		User:           it.CreatedBy,
	}
	emitExecutionEvent(ctx, s.deps.Journal, execstream.InterventionEvent(eventType, s.now(), ref, payload))
}

// interventionEventType — событие потока по состоянию жизненного цикла (§6.5);
// "" — переход без события (executing/accepted — служебные стадии).
func interventionEventType(status string) string {
	switch status {
	case workspace.InterventionStatusCreated:
		return execstream.TypeInterventionCreated
	case workspace.InterventionStatusDelivered:
		return execstream.TypeInterventionDelivered
	case workspace.InterventionStatusAcknowledged:
		return execstream.TypeInterventionAcknowledged
	case workspace.InterventionStatusPlanUpdated:
		return execstream.TypeInterventionPlanUpdated
	case workspace.InterventionStatusApplied:
		return execstream.TypeInterventionApplied
	case workspace.InterventionStatusFailed:
		return execstream.TypeInterventionFailed
	case workspace.InterventionStatusExpired:
		return execstream.TypeInterventionExpired
	case workspace.InterventionStatusCancelled:
		return execstream.TypeInterventionCancelled
	}
	return ""
}

// applicationFromResult восстанавливает статус применения из сохранённого
// результата (ответ на идемпотентный повтор — без второго применения).
func applicationFromResult(it workspace.Intervention) executionApplication {
	raw, ok := it.Result["application"]
	if !ok {
		app := executionApplication{Status: executionApplicationFailed}
		if it.Status == workspace.InterventionStatusApplied {
			app.Status, app.Applied = executionApplicationApplied, true
		} else if it.Status == workspace.InterventionStatusDelivered || it.Status == workspace.InterventionStatusAcknowledged {
			app.Status, app.Applied = executionApplicationDelivered, true
		}
		return app
	}
	// JSON-раунд-трип: и хранилище (JSONB), и in-memory фейк отдают один контракт.
	encoded, err := json.Marshal(raw)
	if err != nil {
		return executionApplication{Status: executionApplicationFailed}
	}
	var app executionApplication
	if err := json.Unmarshal(encoded, &app); err != nil {
		return executionApplication{Status: executionApplicationFailed}
	}
	return app
}

// ---------------------------------------------------------------------------
// Исполнение Intervention по типам (§6.3, §7)
// ---------------------------------------------------------------------------

// executeIntervention — полный цикл: валидация → создание → переходы §6.5 →
// исполнение → фиксация результата. Повтор с тем же client_request_id
// возвращает ранее созданное вмешательство без второго применения (§15.5).
func (s *executionControlService) executeIntervention(ctx context.Context, actor executionActor, draft desktopInterventionDraft) (workspace.Intervention, executionApplication, error) {
	it, err := s.interventionFrom(actor, draft)
	if err != nil {
		return workspace.Intervention{}, executionApplication{}, err
	}
	// Права на адресат проверяются до создания (§16.1).
	if err := s.authorizeScope(ctx, actor, it, draft); err != nil {
		return workspace.Intervention{}, executionApplication{}, err
	}
	// §16.3: опасные действия — подтверждение с показом затрагиваемых объектов.
	if err := s.confirmDangerous(ctx, actor, it, draft); err != nil {
		return workspace.Intervention{}, executionApplication{}, err
	}
	if draft.ClientRequestID != "" {
		existing, err := s.store.GetInterventionByClientRequestID(ctx, actor.ID, draft.ClientRequestID)
		if err == nil {
			app := applicationFromResult(existing)
			app.Idempotent = true
			return existing, app, nil
		}
		if !errors.Is(err, workspace.ErrNotFound) {
			return workspace.Intervention{}, executionApplication{}, err
		}
	}
	if err := s.store.CreateIntervention(ctx, &it); err != nil {
		return workspace.Intervention{}, executionApplication{}, err
	}
	s.audit(ctx, it, "intervention.created", map[string]any{"run_id": it.RunID, "target_id": it.TargetID})
	// §4.4/§22.8: создание вмешательства — событие потока (не только audit).
	s.emitInterventionEvent(ctx, it, execstream.TypeInterventionCreated, nil)
	for _, to := range []string{
		workspace.InterventionStatusValidating,
		workspace.InterventionStatusAccepted,
		workspace.InterventionStatusExecuting,
	} {
		if it, err = s.advance(ctx, it.ID, to, workspace.InterventionPatch{}); err != nil {
			return it, executionApplication{}, err
		}
	}

	app := s.applyIntervention(ctx, actor, it, draft)
	instructive := workspace.InterventionTypeInstructive(it.Type)
	it, err = s.finishApplied(ctx, it, app, instructive)
	if err != nil {
		return it, app, err
	}
	app = applicationFromResult(it)
	return it, app, nil
}

// confirmDangerous — подтверждение опасных действий (§16.3): Stop Run при
// активных операциях/сессиях, Revoke Mandate с затрагиваемыми сессиями,
// Emergency Stop — всегда с перечнем затрагиваемых Run. Без confirm — 409 с
// списком затрагиваемых объектов; вмешательство не создаётся.
func (s *executionControlService) confirmDangerous(ctx context.Context, actor executionActor, it workspace.Intervention, draft desktopInterventionDraft) error {
	if draft.Confirm {
		return nil
	}
	switch it.Type {
	case workspace.InterventionTypeStopRun:
		run, err := s.runByIdent(ctx, it.CreatedBy, it.RunID)
		if err != nil {
			return err
		}
		affected := s.stopRunPreview(ctx, actor, run)
		if len(affected["operations"].([]map[string]any)) == 0 && affected["sessions"].(int) == 0 {
			return nil // нечего останавливать — подтверждение не требуется
		}
		return &controlError{Status: http.StatusConflict, Code: "confirmation_required",
			Message: "confirmation required: the run has active operations or sessions",
			Payload: map[string]any{"affected": affected}}
	case workspace.InterventionTypeRevokeMandate:
		open, err := s.store.ListToolRequests(ctx, workspace.DesktopToolRequestFilter{Open: true})
		if err != nil {
			return err
		}
		operations := []map[string]any{}
		for _, req := range open {
			if req.MandateID == it.MandateID {
				operations = append(operations, map[string]any{
					"request_id": req.RequestID, "run_id": req.RunID, "tool_id": req.ToolID, "status": req.Status,
				})
			}
		}
		sessions := s.sessions().countByMandate(ctx, it.MandateID)
		if len(operations) == 0 && sessions == 0 {
			return nil
		}
		return &controlError{Status: http.StatusConflict, Code: "confirmation_required",
			Message: "confirmation required: revoking the mandate affects operations and sessions",
			Payload: map[string]any{"affected": map[string]any{
				"mandate_id": it.MandateID, "operations": operations, "sessions": sessions,
			}}}
	case workspace.InterventionTypeEmergencyStopTarget:
		target, err := s.requireTarget(ctx, actor, it.TargetID)
		if err != nil {
			return err
		}
		return &controlError{Status: http.StatusConflict, Code: "confirmation_required",
			Message: "confirmation required: emergency stop blocks the execution target",
			Payload: map[string]any{"affected": map[string]any{
				"target_id":  target.ID,
				"operations": executionOperationCards(s.targetAffectedOperations(ctx, target)),
				"sessions":   s.sessions().countByTarget(ctx, target.ID),
			}}}
	}
	return nil
}

// interventionFrom нормализует черновик (§6.4) и вычисляет scope (§6.2).
func (s *executionControlService) interventionFrom(actor executionActor, draft desktopInterventionDraft) (workspace.Intervention, error) {
	scopeType := strings.TrimSpace(draft.Scope.Type)
	it := workspace.Intervention{
		ID:              executionInterventionID(),
		Type:            strings.TrimSpace(draft.Type),
		ScopeType:       scopeType,
		RunID:           firstNonEmptyControl(draft.Scope.RunID, draft.RunID),
		TargetID:        firstNonEmptyControl(draft.Scope.TargetID, draft.TargetID),
		OperationID:     firstNonEmptyControl(draft.Scope.OperationID, draft.OperationID),
		SessionID:       firstNonEmptyControl(draft.Scope.SessionID, draft.SessionID),
		MandateID:       firstNonEmptyControl(draft.Scope.MandateID, draft.MandateID),
		CreatedBy:       actor.ID,
		Reason:          draft.Reason,
		Content:         draft.Content,
		Constraints:     draft.Constraints,
		ClientRequestID: draft.ClientRequestID,
		ExpiresAt:       draft.ExpiresAt,
	}
	if scopeType == "" {
		switch {
		case it.OperationID != "":
			it.ScopeType = workspace.InterventionScopeOperation
		case it.SessionID != "":
			it.ScopeType = workspace.InterventionScopeSession
		case it.MandateID != "":
			it.ScopeType = workspace.InterventionScopeMandate
		case it.TargetID != "":
			it.ScopeType = workspace.InterventionScopeTarget
		case it.RunID != "":
			it.ScopeType = workspace.InterventionScopeRun
		}
	}
	if !workspace.InterventionTypeKnown(it.Type) {
		return it, controlValidation("unknown intervention type: %s", it.Type)
	}
	it.Status = workspace.InterventionStatusCreated
	if err := workspace.ValidateIntervention(it); err != nil {
		return it, controlValidation("%s", err.Error())
	}
	return it, nil
}

// authorizeScope — право управления адресатом (§2.3/§16.2) до создания.
func (s *executionControlService) authorizeScope(ctx context.Context, actor executionActor, it workspace.Intervention, draft desktopInterventionDraft) error {
	var err error
	switch it.ScopeType {
	case workspace.InterventionScopeRun:
		_, err = s.requireRun(ctx, actor, it.RunID)
	case workspace.InterventionScopeOperation:
		// Владение операцией — по строке запроса; ран проверяется только если
		// задан явно (§2.3: право управления операцией ≠ право на весь ран).
		if it.OperationID != "" {
			if req, ok, findErr := s.findOperation(ctx, it.OperationID); findErr != nil {
				return findErr
			} else if ok && !actor.owns(req.UserID) {
				return controlForbidden("operation %s belongs to another user", it.OperationID)
			}
		}
		if it.RunID != "" {
			_, err = s.requireRun(ctx, actor, it.RunID)
		}
	case workspace.InterventionScopeMandate:
		_, err = s.requireMandate(ctx, actor, it.MandateID)
	case workspace.InterventionScopeTarget:
		_, err = s.requireTarget(ctx, actor, it.TargetID)
	case workspace.InterventionScopeSession:
		if draft.SessionID == "" && it.SessionID == "" {
			err = controlValidation("scope session requires session_id")
		}
	}
	return err
}

// applyIntervention диспетчеризует управляющие действия (§7) и доставку
// инструкций (§6.6–6.8). Никакого участия LLM (§2.2).
func (s *executionControlService) applyIntervention(ctx context.Context, actor executionActor, it workspace.Intervention, draft desktopInterventionDraft) executionApplication {
	switch it.Type {
	case workspace.InterventionTypePauseRun:
		return s.applyRunSignal(ctx, it, draft, kernelagent.PauseSignal)
	case workspace.InterventionTypeResumeRun:
		return s.applyRunSignal(ctx, it, draft, kernelagent.ResumeSignal)
	case workspace.InterventionTypeStopRun:
		return s.applyStopRun(ctx, actor, it, draft)
	case workspace.InterventionTypeStopOperation:
		return s.applyStopOperation(ctx, actor, it, draft)
	case workspace.InterventionTypeCloseSession:
		return s.applyCloseSession(ctx, it)
	case workspace.InterventionTypeSuspendMandate:
		return s.applyMandateTransition(ctx, it, workspace.MandateStatusSuspended, draft)
	case workspace.InterventionTypeResumeMandate:
		return s.applyMandateTransition(ctx, it, workspace.MandateStatusActive, draft)
	case workspace.InterventionTypeRestrictMandate:
		return s.applyRestrictMandate(ctx, it, draft)
	case workspace.InterventionTypeRevokeMandate:
		return s.applyRevokeMandate(ctx, it, draft)
	case workspace.InterventionTypeEmergencyStopTarget:
		return s.applyEmergencyStopTarget(ctx, actor, it, draft)
	default:
		// Инструктивные (§6.3): смешанные сначала применяют constraints (§6.8).
		return s.applyInstruction(ctx, actor, it, draft)
	}
}

// applyRunSignal — Pause/Resume Run (§7.1–7.2) сигналом kernel.pause/resume:
// пауза на границе шага, без вызова LLM. Текущая операция завершается;
// следующий ход не строится до resume.
func (s *executionControlService) applyRunSignal(ctx context.Context, it workspace.Intervention, draft desktopInterventionDraft, signalName string) executionApplication {
	out := newExecutionOutcome()
	out.markCritical("run_signal")
	if s.deps.Signal == nil {
		out.failf("run_signal", it.RunID, "workflow signal channel is not configured")
		return out.application()
	}
	run, err := s.store.GetRun(ctx, it.RunID)
	if err != nil {
		// GetRun принимает только id строки — запасной путь через список рана.
		run, err = s.runByIdent(ctx, it.CreatedBy, it.RunID)
	}
	if err != nil {
		out.failf("run_signal", it.RunID, "cannot resolve the run: %v", err)
		return out.application()
	}
	sourceID, err := s.store.RunSourceID(ctx, run.ProjectID, desktopRunIDOf(run))
	if err != nil {
		out.failf("run_signal", desktopRunIDOf(run), "cannot resolve the run's workflow: %v", err)
		return out.application()
	}
	workflowID := workflowIDFor(sourceID, run.ProjectID, desktopRunIDOf(run))
	sig := kernelagent.RunControlSignal{Reason: it.Reason, ActorID: it.CreatedBy, InterventionID: it.ID}
	if err := s.deps.Signal.SignalWorkflow(ctx, workflowID, "", signalName, sig); err != nil {
		if isWorkflowGone(err) {
			out.failf("run_signal", desktopRunIDOf(run), "the run's workflow is gone (the run has finished)")
		} else {
			out.failf("run_signal", desktopRunIDOf(run), "run signal failed: %v", err)
		}
		return out.application()
	}
	out.details["signal"] = signalName
	out.details["workflow_id"] = workflowID
	if signalName == kernelagent.PauseSignal {
		out.details["note"] = "pauses at the next step boundary; the current operation finishes first (§7.1)"
		out.record("run_signal", desktopRunIDOf(run), "done", "kernel.pause delivered")
	} else {
		out.record("run_signal", desktopRunIDOf(run), "done", "kernel.resume delivered")
		// §7.2: проверки актуальности полномочий перед возобновлением.
		mandates, err := s.store.ListMandates(ctx, it.CreatedBy, true)
		active := 0
		if err == nil {
			for _, m := range mandates {
				if m.RunID == desktopRunIDOf(run) || m.RunID == run.ID {
					active++
				}
			}
		}
		out.details["active_mandates"] = active
		if active == 0 {
			out.details["warnings"] = []string{"no active mandate for this run: the agent must request a new one (§7.2)"}
		}
	}
	return out.application()
}

// runByIdent — Run по любому из идентификаторов (id или run.RunID).
func (s *executionControlService) runByIdent(ctx context.Context, actorID, ident string) (workspace.Run, error) {
	runs, err := s.store.ListRunsByActor(ctx, actorID, 200)
	if err != nil {
		return workspace.Run{}, err
	}
	for _, candidate := range runs {
		if candidate.ID == ident || desktopRunIDOf(candidate) == ident {
			return candidate, nil
		}
	}
	return workspace.Run{}, controlNotFound("run %s is not known", ident)
}

// applyStopRun — Stop Run (§7.4): запрет новых операций (workflow отменён +
// guard диспетчера), отмена активных операций, завершение сессий по политике.
func (s *executionControlService) applyStopRun(ctx context.Context, actor executionActor, it workspace.Intervention, draft desktopInterventionDraft) executionApplication {
	out := newExecutionOutcome()
	out.markCritical("run_cancel")
	run, err := s.runByIdent(ctx, it.CreatedBy, it.RunID)
	if err != nil {
		out.failf("stop_run", it.RunID, "cannot resolve the run: %v", err)
		return out.application()
	}
	runIdent := desktopRunIDOf(run)

	// §7.4: отмена исполнения без LLM — существующий cancel-путь рана.
	if s.deps.CancelRun == nil {
		out.failf("run_cancel", runIdent, "run cancel hook is not configured")
	} else if err := s.deps.CancelRun(ctx, runIdent, run.ProjectID); err != nil {
		if isWorkflowGone(err) {
			// §23.4: «уже gone» подтверждён оркестратором — не показываем успех
			// отмены, но и не выдаём за ошибку.
			out.details["run_cancel"] = "workflow_already_gone"
			out.record("run_cancel", runIdent, "already_applied", "the run's workflow is gone")
		} else {
			out.failf("run_cancel", runIdent, "run cancel failed: %v", err)
		}
	} else {
		out.details["run_cancel"] = "cancelling"
		out.record("run_cancel", runIdent, "done", "workflow cancel requested")
	}

	// Отмена активных операций Run (§2.4: фактический результат по каждой).
	open := s.openRunOperations(ctx, run)
	tally := &execCancelTally{}
	for _, req := range open {
		tally.add(s.cancelToolRequest(ctx, req, actor.ID, "run_stopped"))
	}
	for key, value := range tally.details() {
		out.details[key] = value
	}
	if tally.Raced > 0 || tally.AlreadyCompleted > 0 {
		out.record("stop_operations", runIdent, "done", fmt.Sprintf(
			"%d operations finished before cancellation", tally.Raced+tally.AlreadyCompleted))
	}
	out.record("stop_operations", runIdent, "done", fmt.Sprintf(
		"%d operations processed: %d cancelled, %d cancel requested, %d unconfirmed",
		tally.Affected, tally.Cancelled, tally.Requested+tally.Acknowledged, tally.Unconfirmed))

	// Сессии: политика задаётся вызывающим (§7.4 «если предусмотрено политикой»).
	closeSessions := true
	if draft.CloseSessions != nil {
		closeSessions = *draft.CloseSessions
	}
	sessionsClosed := 0
	if closeSessions {
		for _, mandateID := range runMandateIDs(ctx, s.store, actor.ID, run, open) {
			sessionsClosed += s.sessions().closeByMandate(ctx, mandateID, "run_stopped")
		}
	}
	out.details["sessions_closed"] = sessionsClosed
	out.record("close_sessions", runIdent, "done", fmt.Sprintf("%d sessions closed", sessionsClosed))
	out.details["affected_runs"] = []map[string]any{{
		"run_id": runIdent, "sessions_closed": sessionsClosed,
	}}
	// Показатели операций Run — те же, что в общих деталях (§2.4).
	runEntry := out.details["affected_runs"].([]map[string]any)[0]
	for key, value := range tally.details() {
		runEntry[key] = value
	}
	return out.application()
}

// openRunOperations — открытые операции Run (§7.4 «отмена активных операций»).
func (s *executionControlService) openRunOperations(ctx context.Context, run workspace.Run) []workspace.DesktopToolRequest {
	open, err := s.store.ListToolRequests(ctx, workspace.DesktopToolRequestFilter{Open: true})
	if err != nil {
		s.log.Warn("execution control: list open operations failed", "run", desktopRunIDOf(run), "error", err)
		return nil
	}
	out := []workspace.DesktopToolRequest{}
	for _, req := range open {
		if req.RunID == run.ID || req.RunID == desktopRunIDOf(run) {
			out = append(out, req)
		}
	}
	return out
}

// runMandateIDs — мандаты Run: из открытых операций и явные мандаты рана.
func runMandateIDs(ctx context.Context, store executionControlStore, actorID string, run workspace.Run, open []workspace.DesktopToolRequest) []string {
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
		}
	}
	for _, req := range open {
		add(req.MandateID)
	}
	if mandates, err := store.ListMandates(ctx, actorID, true); err == nil {
		for _, m := range mandates {
			if m.RunID == run.ID || m.RunID == desktopRunIDOf(run) {
				add(m.ID)
			}
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	return ids
}

// executionCancelResult — результат отмены операции (§2.2 «Контракт отмены»):
// изменение статуса записи в БД не является доказательством остановки.
type executionCancelResult struct {
	// Status: cancel_requested | cancel_acknowledged | cancelled |
	// already_completed | cancel_failed | cancel_unconfirmed.
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

const (
	execCancelRequested    = "cancel_requested"    // запрос отмены отправлен исполнителю
	execCancelAcknowledged = "cancel_acknowledged" // исполнитель подтвердил получение
	execCancelCancelled    = "cancelled"           // выполнение действительно остановлено
	execCancelAlreadyDone  = "already_completed"   // операция завершилась раньше
	execCancelFailed       = "cancel_failed"       // исполнитель сообщил об ошибке
	execCancelUnconfirmed  = "cancel_unconfirmed"  // подтверждение остановки не получено
	execCancelRaced        = "raced"               // завершение обогнало отмену (§7.3)
)

// execCancelTally — показатели отмены операций (§2.4): фактический результат
// по каждой операции; «затронуто» ≠ «отменено».
type execCancelTally struct {
	Affected         int
	Requested        int
	Acknowledged     int
	Cancelled        int
	AlreadyCompleted int
	Raced            int
	Failed           int
	Unconfirmed      int
}

func (t *execCancelTally) add(result executionCancelResult) {
	t.Affected++
	switch result.Status {
	case execCancelCancelled:
		t.Cancelled++
	case execCancelRequested:
		t.Requested++
	case execCancelAcknowledged:
		t.Acknowledged++
	case execCancelAlreadyDone:
		t.AlreadyCompleted++
	case execCancelRaced:
		t.Raced++
	case execCancelFailed:
		t.Failed++
	default:
		t.Unconfirmed++
	}
}

// details — показатели в итоговом сообщении (§2.4 «Итоговое сообщение должно
// отражать фактический результат»): acknowledged/requested свёрнуты в
// operations_cancel_requested (отправлено, не подтверждено как остановлено).
func (t execCancelTally) details() map[string]any {
	return map[string]any{
		"operations_affected":          t.Affected,
		"operations_cancel_requested":  t.Requested + t.Acknowledged,
		"operations_cancelled":         t.Cancelled,
		"operations_already_completed": t.AlreadyCompleted,
		"operations_raced":             t.Raced,
		"operations_failed":            t.Failed,
		"operations_unconfirmed":       t.Unconfirmed,
	}
}

// execEventPayloadMerge — payload события с показателями отмены (§2.4).
func execEventPayloadMerge(base map[string]any, extra map[string]any) map[string]any {
	for key, value := range extra {
		base[key] = value
	}
	return base
}

// cancelToolRequest отменяет операцию сервисным путём (§2.2): результат
// честный — «raced»/«already_completed» не выдаются за успех отмены,
// отсутствие подтверждения не считается успешной остановкой.
func (s *executionControlService) cancelToolRequest(ctx context.Context, req workspace.DesktopToolRequest, actorID, reason string) executionCancelResult {
	now := s.now()
	if desktopExecIsTerminal(req.Status) {
		return executionCancelResult{Status: execCancelAlreadyDone, Detail: "operation is already finished (" + req.Status + ")"}
	}
	if s.deps.ToolCancel != nil {
		result, err := s.deps.ToolCancel(ctx, req.RequestID, actorID, reason)
		if err != nil {
			s.log.Warn("execution control: operation cancel failed", "request", req.RequestID, "error", err)
			return executionCancelResult{Status: execCancelFailed, Detail: err.Error()}
		}
		if result.Status == "" {
			result.Status = execCancelUnconfirmed
		}
		return result
	}
	// Запасной путь без сервисной отмены: запись статуса в БД не является
	// доказательством остановки (§2.2) — подтверждение не получено.
	ok, err := s.store.UpdateToolRequestStatus(ctx, req.RequestID, desktopExecStatusCancelled, &now, nil)
	if err != nil {
		s.log.Warn("execution control: operation cancel failed", "request", req.RequestID, "error", err)
		return executionCancelResult{Status: execCancelFailed, Detail: err.Error()}
	}
	if !ok {
		return executionCancelResult{Status: execCancelRaced, Detail: "completion raced with cancellation"}
	}
	return executionCancelResult{Status: execCancelUnconfirmed,
		Detail: "tool request marked cancelled; process termination is not confirmed (no cancel service wired)"}
}

// applyStopOperation — Stop Operation (§7.3): запрет повторного запуска
// (терминальность запроса), отмена через существующий механизм, для
// адаптерных (SSH) операций — завершение сессии (единственный механизм отмены
// execadapter). Уже завершившаяся операция НЕ показывается остановленной.
func (s *executionControlService) applyStopOperation(ctx context.Context, actor executionActor, it workspace.Intervention, draft desktopInterventionDraft) executionApplication {
	out := newExecutionOutcome()
	out.markCritical("stop_operation")
	req, found, err := s.findOperation(ctx, it.OperationID)
	if err != nil {
		out.failf("stop_operation", it.OperationID, "operation lookup failed: %v", err)
		return out.application()
	}
	if !found {
		out.failf("stop_operation", it.OperationID, "operation %s is not a stoppable tool request", it.OperationID)
		return out.application()
	}
	if !actor.owns(req.UserID) {
		out.failf("stop_operation", it.OperationID, "operation %s belongs to another user", it.OperationID)
		return out.application()
	}
	if desktopExecIsTerminal(req.Status) {
		out.details["state"] = "completion_raced_with_cancellation"
		out.details["operation_status"] = req.Status
		out.failf("stop_operation", it.OperationID, "operation is already finished (%s) — cancellation was not applied", req.Status)
		return out.application()
	}
	result := s.cancelToolRequest(ctx, req, actor.ID, "stopped_by_intervention")
	out.details["cancel_status"] = result.Status
	if result.Detail != "" {
		out.details["cancel_detail"] = result.Detail
	}
	switch result.Status {
	case execCancelCancelled:
		out.details["mechanism"] = "tool_request_cancelled"
		out.record("stop_operation", it.OperationID, "done", "operation cancelled; repeat runs are blocked (terminal state)")
	case execCancelRequested, execCancelAcknowledged:
		out.details["mechanism"] = "cancellation_requested"
		out.record("stop_operation", it.OperationID, "done",
			"cancellation command delivered to the executor ("+result.Status+"); termination is confirmed by the executor report")
	case execCancelAlreadyDone, execCancelRaced:
		out.details["state"] = "completion_raced_with_cancellation"
		out.details["operation_status"] = req.Status
		out.failf("stop_operation", it.OperationID, "completion raced with cancellation — the operation finished first (%s)", result.Detail)
		return out.application()
	default:
		// Отсутствие подтверждения — не успех (§2.2).
		out.failf("stop_operation", it.OperationID, "cancellation is not confirmed: %s", result.Detail)
		return out.application()
	}
	// SSH/адаптерные операции: отмена идёт через завершение сессии адаптера
	// (execadapter: «отмена — через ctx (завершение сессии адаптера)») —
	// только по явному запросу, честно фиксируя побочный эффект.
	closeSession := draft.CloseSession != nil && *draft.CloseSession
	if closeSession {
		if req.MandateID == "" {
			out.failf("close_session", it.OperationID, "the operation has no mandate-bound adapter session to close")
		} else {
			closed := s.sessions().closeByMandate(ctx, req.MandateID, "operation_stopped")
			out.details["sessions_closed"] = closed
			out.details["session_note"] = "ssh adapters cancel a running operation by closing its session; other operations of the same mandate are interrupted too"
			out.record("close_session", req.MandateID, "done", fmt.Sprintf("%d adapter sessions closed", closed))
		}
	}
	return out.application()
}

func (s *executionControlService) applyCloseSession(ctx context.Context, it workspace.Intervention) executionApplication {
	out := newExecutionOutcome()
	out.markCritical("close_session")
	if s.sessions().closeByID(ctx, it.SessionID, "closed_by_user") {
		out.details["sessions_closed"] = 1
		out.record("close_session", it.SessionID, "done", "adapter session closed")
	} else {
		out.failf("close_session", it.SessionID, "session %s is not open (already closed or unknown)", it.SessionID)
	}
	return out.application()
}

// applyMandateTransition — Suspend/Resume Mandate (§7.5–7.6): новые операции
// блокируются немедленно (CheckMandate отклоняет недействительные мандаты).
func (s *executionControlService) applyMandateTransition(ctx context.Context, it workspace.Intervention, to string, draft desktopInterventionDraft) executionApplication {
	out := newExecutionOutcome()
	out.markCritical("mandate_transition")
	mandate, err := s.store.GetMandate(ctx, it.MandateID)
	if err != nil {
		out.failf("mandate_transition", it.MandateID, "cannot resolve the mandate: %v", err)
		return out.application()
	}
	if mandate.Status == to {
		out.details["mandate_status"] = to
		out.record("mandate_transition", it.MandateID, "already_applied", "mandate is already "+to)
		return out.application()
	}
	if !workspace.MandateTransitionAllowed(mandate.Status, to) {
		out.failf("mandate_transition", it.MandateID, "mandate transition not allowed: %s -> %s (terminal mandates cannot be changed)", mandate.Status, to)
		return out.application()
	}
	// §7.5: существующие операции обрабатываются согласно политике — политика
	// задаётся вызывающим (cancel_operations); по умолчанию они сохраняются.
	if to == workspace.MandateStatusSuspended && draft.CancelOperations != nil && *draft.CancelOperations {
		now := s.now()
		if count, err := s.store.CancelToolRequestsByMandate(ctx, it.MandateID, now); err == nil {
			out.details["operations_cancelled"] = count
		}
	}
	transitioned, err := s.store.TransitionMandate(ctx, it.MandateID, to, s.now())
	if err != nil {
		out.failf("mandate_transition", it.MandateID, "mandate transition failed: %v", err)
		return out.application()
	}
	if !transitioned {
		out.failf("mandate_transition", it.MandateID, "mandate transition did not take effect (raced with another change)")
		return out.application()
	}
	out.details["mandate_status"] = to
	out.record("mandate_transition", it.MandateID, "done", "mandate is "+to)
	if to == workspace.MandateStatusSuspended {
		out.details["note"] = "new operations are denied immediately; the run may stay active awaiting resume (§7.5)"
	}
	return out.application()
}

// applyRestrictMandate — Restrict Mandate (§7.6): сужение лимитов без отзыва.
// Новые лимиты обязаны быть ⊆ текущих (MandateLimitsViolations); применяются
// к будущим операциям немедленно (контур полномочий диспетчера).
func (s *executionControlService) applyRestrictMandate(ctx context.Context, it workspace.Intervention, draft desktopInterventionDraft) executionApplication {
	out := newExecutionOutcome()
	out.markCritical("restrict_mandate")
	limits := draft.Limits
	if len(limits) == 0 {
		limits = it.Constraints
	}
	if len(limits) == 0 {
		out.failf("restrict_mandate", it.MandateID, "limits are required")
		return out.application()
	}
	mandate, err := s.store.GetMandate(ctx, it.MandateID)
	if err != nil {
		out.failf("restrict_mandate", it.MandateID, "cannot resolve the mandate: %v", err)
		return out.application()
	}
	if violations := workspace.MandateLimitsViolations(limits, mandate.Limits); len(violations) > 0 {
		out.details["violations"] = violations
		out.failf("restrict_mandate", it.MandateID, "narrowed limits exceed current mandate limits")
		return out.application()
	}
	if err := s.store.NarrowMandate(ctx, it.MandateID, limits); err != nil {
		out.failf("restrict_mandate", it.MandateID, "narrow failed: %v", err)
		return out.application()
	}
	out.details["limits"] = limits
	out.record("restrict_mandate", it.MandateID, "done", "mandate limits narrowed")
	return out.application()
}

// applyRevokeMandate — Revoke Mandate (§7.7): запрет новых операций (мандат
// недействителен), завершение открытых операций (RevokeMandate →
// CancelToolRequestsByMandate), прекращение сессий, фиксация результата.
func (s *executionControlService) applyRevokeMandate(ctx context.Context, it workspace.Intervention, draft desktopInterventionDraft) executionApplication {
	out := newExecutionOutcome()
	out.markCritical("revoke_mandate")
	mandate, err := s.store.GetMandate(ctx, it.MandateID)
	if err != nil {
		out.failf("revoke_mandate", it.MandateID, "cannot resolve the mandate: %v", err)
		return out.application()
	}
	if mandate.Revoked() {
		out.details["mandate_revoked"] = true
		out.record("revoke_mandate", it.MandateID, "already_applied", "mandate is already revoked")
		out.details["sessions_closed"] = s.sessions().closeByMandate(ctx, it.MandateID, "mandate_revoked")
		return out.application()
	}
	// §7.7: блокировка действующих handles и попытка остановить операции.
	open, err := s.store.ListToolRequests(ctx, workspace.DesktopToolRequestFilter{Open: true})
	openCount := 0
	if err == nil {
		for _, req := range open {
			if req.MandateID == it.MandateID {
				openCount++
			}
		}
	}
	transitioned, err := s.store.RevokeMandate(ctx, it.MandateID, s.now())
	if err != nil {
		out.failf("revoke_mandate", it.MandateID, "revoke failed: %v", err)
		return out.application()
	}
	if !transitioned {
		out.failf("revoke_mandate", it.MandateID, "revoke did not take effect (raced with another change)")
		return out.application()
	}
	out.details["mandate_revoked"] = true
	out.details["operations_cancelled"] = openCount
	out.record("revoke_mandate", it.MandateID, "done", "mandate revoked; new operations are denied")
	closed := s.sessions().closeByMandate(ctx, it.MandateID, "mandate_revoked")
	out.details["sessions_closed"] = closed
	out.record("close_sessions", it.MandateID, "done", fmt.Sprintf("%d adapter sessions closed", closed))
	return out.application()
}

// applyEmergencyStopTarget — Emergency Stop (§7.8): блокировка среды
// (enabled=false), отмена активных операций на Target, закрытие сессий,
// результат по каждому Run (§7.9/§22.5). Не трогает посторонние процессы ОС.
func (s *executionControlService) applyEmergencyStopTarget(ctx context.Context, actor executionActor, it workspace.Intervention, draft desktopInterventionDraft) executionApplication {
	out := newExecutionOutcome()
	out.markCritical("revoke_target")
	target, err := s.store.GetExecutionTarget(ctx, it.TargetID)
	if err != nil {
		out.failf("emergency_stop_target", it.TargetID, "cannot resolve the target: %v", err)
		return out.application()
	}
	// Блокировка среды: новые операции и сессии невозможны.
	if target.Revoked() && !target.Enabled {
		out.details["target_revoked"] = true
		out.record("revoke_target", it.TargetID, "already_applied", "target is already revoked")
	} else if err := s.store.RevokeExecutionTarget(ctx, it.TargetID); err != nil {
		out.failf("revoke_target", it.TargetID, "target revoke failed: %v", err)
	} else {
		out.details["target_revoked"] = true
		out.record("revoke_target", it.TargetID, "done", "target blocked: new operations and sessions are denied")
	}

	affected := s.targetAffectedOperations(ctx, target)
	total := &execCancelTally{}
	perRun := map[string]*execCancelTally{}
	for _, req := range affected {
		tally, ok := perRun[req.RunID]
		if !ok {
			tally = &execCancelTally{}
			perRun[req.RunID] = tally
		}
		result := s.cancelToolRequest(ctx, req, actor.ID, "target_emergency_stopped")
		tally.add(result)
		total.add(result)
	}
	runs := make([]map[string]any, 0, len(perRun))
	for runID, tally := range perRun {
		entry := map[string]any{"run_id": runID}
		for key, value := range tally.details() {
			entry[key] = value
		}
		runs = append(runs, entry)
	}
	sort.Slice(runs, func(i, j int) bool {
		return runs[i]["run_id"].(string) < runs[j]["run_id"].(string)
	})
	out.details["affected_runs"] = runs
	for key, value := range total.details() {
		out.details[key] = value
	}
	out.record("stop_operations", it.TargetID, "done", fmt.Sprintf(
		"%d operations on the target processed: %d cancelled, %d cancel requested, %d already completed, %d unconfirmed",
		total.Affected, total.Cancelled, total.Requested+total.Acknowledged, total.AlreadyCompleted, total.Unconfirmed))

	closed := s.sessions().closeByTarget(ctx, it.TargetID, "target_emergency_stopped")
	out.details["sessions_closed"] = closed
	out.record("close_sessions", it.TargetID, "done", fmt.Sprintf("%d adapter sessions closed", closed))
	out.details["note"] = "the machine itself and unrelated OS processes are untouched (§7.8)"

	// §7.8/§4.4: критическое событие target.emergency_stopped — кто остановил,
	// затронутые Run/мандаты/сессии/операции. Корреляция target/run/mandate:
	// однозначный адресат попадает в correlation, множественные — в payload.
	workspaceID, mandateIDs := targetEventRefs(ctx, s.store, affected)
	targetRef := execstream.TargetContext{
		TargetID:    target.ID,
		WorkspaceID: workspaceID,
		Adapter:     target.Adapter,
		Actor:       execstream.Actor{Type: "user", ID: actor.ID},
		User:        target.OwnerID,
	}
	if len(runs) == 1 {
		if runID, ok := runs[0]["run_id"].(string); ok {
			targetRef.RunID = runID
		}
	}
	if len(mandateIDs) == 1 {
		targetRef.MandateID = mandateIDs[0]
	}
	emitExecutionEvent(ctx, s.deps.Journal, execstream.TargetEmergencyStopped(s.now(), targetRef, execEventPayloadMerge(map[string]any{
		"stopped_by":        actor.ID,
		"reason":            it.Reason,
		"intervention_id":   it.ID,
		"target_name":       target.Name,
		"affected_runs":     runs,
		"affected_mandates": mandateIDs,
		"sessions_closed":   closed,
	}, total.details())))

	// §7.8/сценарий 4 п.7: уведомление владельца среды (Alert + каналы).
	s.notifyTargetOwner(ctx, actor, target, it, out, runs, mandateIDs)
	return out.application()
}

// targetEventRefs — корреляция события остановки (§4.3): мандаты операций
// среды (отсортированы для стабильного события) и их рабочая область
// (DesktopToolRequest не несёт workspace явно — берётся из мандата).
func targetEventRefs(ctx context.Context, store executionControlStore, affected []workspace.DesktopToolRequest) (string, []string) {
	seen := map[string]bool{}
	workspaceID := ""
	for _, req := range affected {
		if req.MandateID == "" || seen[req.MandateID] {
			continue
		}
		seen[req.MandateID] = true
		if mandate, err := store.GetMandate(ctx, req.MandateID); err == nil && mandate.WorkspaceID != "" && workspaceID == "" {
			workspaceID = mandate.WorkspaceID
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return workspaceID, ids
}

// execAlertRuleTargetEmergencyStopped — детерминированное правило алерта
// экстренной остановки среды (§7.8/§12.3); дедуп — по среде.
const execAlertRuleTargetEmergencyStopped = "ecp.target.emergency_stopped"

// notifyTargetOwner — уведомление владельца среды об Emergency Stop (§7.8,
// сценарий 4 п.7): критический Alert правила ecp.target.emergency_stopped
// (дедуп по среде) попадает в Attention и события alert.* в журнале; прямая
// доставка — каналами владельца через execalertnotify.go (§13.4). Best-effort:
// сбой фиксируется явно (§22.2), но не отменяет саму остановку.
func (s *executionControlService) notifyTargetOwner(ctx context.Context, actor executionActor, target workspace.ExecutionTarget, it workspace.Intervention, out *executionOutcome, runs []map[string]any, mandateIDs []string) {
	now := s.now()
	alert := workspace.Alert{
		ID:       "alert-" + shortID(),
		RuleID:   execAlertRuleTargetEmergencyStopped,
		Source:   workspace.AlertSourceRule,
		Severity: workspace.AlertSeverityCritical,
		Title: fmt.Sprintf("Emergency stop: target %s (%s) was blocked by %s",
			target.Name, target.ID, actor.ID),
		Detail:            execEmergencyStopAlertDetail(it, runs, mandateIDs),
		TargetID:          target.ID,
		MandateID:         firstStringOf(mandateIDs),
		Basis:             workspace.AlertBasisConfirmed,
		Confidence:        execAlertBasisConfidence(workspace.AlertBasisConfirmed),
		Assessment:        "emergency stop of an execution target (§7.8)",
		Impact:            "new operations and sessions on the target are denied; active ones were stopped",
		RecommendedAction: "review the target's recent operations and re-enable or revoke it explicitly",
		Status:            workspace.AlertStatusOpen,
		DedupKey:          execAlertRuleTargetEmergencyStopped + ":" + target.ID,
		Occurrences:       1,
		FirstSeenAt:       now,
		LastSeenAt:        now,
	}
	if len(runs) == 1 {
		if runID, ok := runs[0]["run_id"].(string); ok {
			alert.RunID = runID
		}
	}
	saved, created, err := s.store.UpsertAlert(ctx, &alert)
	if err != nil {
		out.failf("notify_owner", target.OwnerID, "owner alert create failed: %v", err)
		return
	}
	out.details["owner_alert_id"] = saved.ID
	out.details["owner_alert"] = execAlertRuleTargetEmergencyStopped
	if created {
		// Событие alert.* — доставка in-app фида уведомлений (§13.4).
		emitExecutionEvent(ctx, s.deps.Journal, execAlertStreamEvent(execstream.TypeAlertCreated, now, saved))
	}
	user, err := s.store.GetUser(ctx, target.OwnerID)
	if err != nil {
		out.failf("notify_owner", target.OwnerID, "owner lookup failed: %v", err)
		return
	}
	notifier := NewExecAlertChannelNotifier(s.store, s.log)
	note := ExecAlertNotification{
		Key:            "alert:" + saved.ID,
		OwnerID:        user.ID,
		AlertID:        saved.ID,
		RuleID:         saved.RuleID,
		Severity:       saved.Severity,
		Title:          saved.Title,
		Body:           saved.Detail,
		TargetID:       target.ID,
		RunID:          saved.RunID,
		MandateID:      saved.MandateID,
		InterventionID: it.ID,
		Count:          1,
		CreatedAt:      now,
	}
	sent := 0
	for _, channel := range user.Channels {
		if !channel.Enabled || channel.Address == "" {
			continue
		}
		delivery := note
		delivery.Channel = channel.Type
		if err := notifier.Notify(ctx, delivery); err != nil {
			out.failf("notify_owner", channel.Type, "owner notification via %s failed: %v", channel.Type, err)
			continue
		}
		sent++
	}
	out.details["owner_notified"] = user.ID
	out.details["owner_notification_channels"] = sent
	out.record("notify_owner", user.ID, "done",
		fmt.Sprintf("critical alert %s created; %d external channel(s)", saved.ID, sent))
}

// execEmergencyStopAlertDetail — текст алерта владельца: ссылки на Target/Run
// и перечень затронутых объектов (§13.4 «ссылка непосредственно на Run»).
func execEmergencyStopAlertDetail(it workspace.Intervention, runs []map[string]any, mandateIDs []string) string {
	var b strings.Builder
	b.WriteString("Execution target was emergency stopped (§7.8). ")
	if it.Reason != "" {
		fmt.Fprintf(&b, "Reason: %s. ", it.Reason)
	}
	fmt.Fprintf(&b, "Affected runs: %d, mandates: %d. Intervention: %s.",
		len(runs), len(mandateIDs), it.ID)
	return b.String()
}

func firstStringOf(values []string) string {
	if len(values) > 0 {
		return values[0]
	}
	return ""
}

// targetAffectedOperations — операции на среде: запросы узла Target и запросы,
// авторизованные мандатами этой среды.
func (s *executionControlService) targetAffectedOperations(ctx context.Context, target workspace.ExecutionTarget) []workspace.DesktopToolRequest {
	open, err := s.store.ListToolRequests(ctx, workspace.DesktopToolRequestFilter{Open: true})
	if err != nil {
		s.log.Warn("execution control: list target operations failed", "target", target.ID, "error", err)
		return nil
	}
	out := []workspace.DesktopToolRequest{}
	mandateTarget := map[string]string{}
	for _, req := range open {
		if target.NodeID != "" && req.NodeID == target.NodeID {
			out = append(out, req)
			continue
		}
		if req.MandateID == "" {
			continue
		}
		owner, seen := mandateTarget[req.MandateID]
		if !seen {
			if mandate, err := s.store.GetMandate(ctx, req.MandateID); err == nil {
				owner = mandate.TargetID
			}
			mandateTarget[req.MandateID] = owner
		}
		if owner == target.ID {
			out = append(out, req)
		}
	}
	return out
}

// applyInstruction — адресная доставка инструкции (§6.3 инструктивные,
// §6.6–6.7). Доставка — существующий канал run.user_note (заметка в ран,
// «в следующий ход») плюс сигнал kernel.user_note; только в контекст указанного
// Run (§6.6: распространение на другие Run запрещено). Смешанный тип сначала
// применяет constraints технически (§6.8).
func (s *executionControlService) applyInstruction(ctx context.Context, actor executionActor, it workspace.Intervention, draft desktopInterventionDraft) executionApplication {
	out := newExecutionOutcome()
	// Доставка — ключевой эффект инструкции; constraints — второстепенное
	// действие (§6.8), его отказ не маскирует доставку, но показывается явно.
	out.markCritical("instruction_delivery")
	// §6.8: техническое ограничение применяется немедленно; текстовая
	// инструкция не подменяет запрет.
	if len(it.Constraints) > 0 {
		s.applyConstraints(ctx, actor, it, out)
	}
	run, err := s.runByIdent(ctx, it.CreatedBy, it.RunID)
	if err != nil {
		out.failf("instruction_delivery", it.RunID, "cannot resolve the run: %v", err)
		return out.application()
	}
	runIdent := desktopRunIDOf(run)
	text := desktopInterventionNoteText(it)

	delivered := []string{}
	if s.deps.Journal != nil {
		// Существующий канал (desktopEmitRunNote, desktop_agents.go): заметка
		// журналируется в таймлайн рана и попадает в контекст на ближайшем ходе.
		s.emitRunNote(ctx, it, runIdent, text)
		delivered = append(delivered, "journal")
	}
	if s.deps.Signal != nil {
		sourceID, err := s.store.RunSourceID(ctx, run.ProjectID, runIdent)
		if err != nil {
			out.failf("instruction_delivery", runIdent, "cannot resolve the run's workflow: %v", err)
		} else {
			workflowID := workflowIDFor(sourceID, run.ProjectID, runIdent)
			note := kernelagent.UserNote{
				MessageID: "intervention/" + it.ID,
				Text:      text,
				ActorID:   it.CreatedBy,
			}
			if err := s.deps.Signal.SignalWorkflow(ctx, workflowID, "", kernelagent.UserNoteSignal, note); err != nil {
				out.failf("instruction_delivery", runIdent, "instruction signal failed: %v", err)
			} else {
				delivered = append(delivered, "signal")
			}
		}
	}
	if len(delivered) == 0 {
		out.failf("instruction_delivery", runIdent, "no instruction delivery channel is configured")
		return out.application()
	}
	out.details["delivery"] = strings.Join(delivered, "+")
	out.details["delivered_to_run"] = runIdent
	if s.deps.Signal == nil {
		out.details["warnings"] = []string{
			"live delivery to the running workflow requires the signal channel; the note is journal-only",
		}
	}
	out.record("instruction_delivery", runIdent, "done", "instruction delivered to the addressed run only")
	return out.application()
}

// emitRunNote журналирует заметку в таймлайн рана тем же событием и формой,
// что существующий канал run.user_note (desktopEmitRunNote).
func (s *executionControlService) emitRunNote(ctx context.Context, it workspace.Intervention, runID, text string) {
	data := map[string]any{
		"turn": 0, "actor_id": it.CreatedBy, "text": text,
		"source": "execution_control", "intervention_id": it.ID,
	}
	ev := observation.Event{
		Schema:     observation.Schema,
		EventID:    "desktop/run.user_note/" + runID + "/" + s.now().Format("20060102T150405.000000000"),
		OccurredAt: s.now(),
		Source:     observation.Source{ID: "desktop", Integration: "temporality-desktop", Version: "1"},
		Context:    observation.Context{Run: runID, Actor: observation.Actor{ID: it.CreatedBy, Type: "user"}},
		Type:       "run.user_note",
		Data:       data,
	}
	if err := s.deps.Journal.Enqueue(ctx, ev); err != nil {
		s.log.Warn("execution control: run note enqueue failed", "run", runID, "error", err)
	}
	if s.deps.Wake != nil {
		s.deps.Wake.Notify("")
	}
}

// desktopInterventionNoteText — текст инструкции для агента: явная адресация
// (§6.6) и запрос подтверждения понимания (§6.7).
func desktopInterventionNoteText(it workspace.Intervention) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Operator intervention %s — %s]", it.ID, it.Type)
	if it.Reason != "" {
		fmt.Fprintf(&b, " (reason: %s)", it.Reason)
	}
	b.WriteString("\n\n")
	b.WriteString(strings.TrimSpace(it.Content))
	if workspace.InterventionTypeInstructive(it.Type) {
		b.WriteString("\n\nAcknowledge this intervention briefly: state how you understand the requirement and what you will change in your plan, then continue with it.")
	}
	return b.String()
}

// applyConstraints — немедленные ограничения (§6.8): constraints переводятся в
// сужение лимитов мандата(-ов) Run и применяются технически (контур полномочий
// диспетчера блокирует запрещённые операции), не дожидаясь LLM.
func (s *executionControlService) applyConstraints(ctx context.Context, actor executionActor, it workspace.Intervention, out *executionOutcome) {
	mandates := []workspace.Mandate{}
	if it.MandateID != "" {
		if mandate, err := s.store.GetMandate(ctx, it.MandateID); err == nil {
			mandates = append(mandates, mandate)
		}
	} else {
		run, err := s.runByIdent(ctx, it.CreatedBy, it.RunID)
		if err == nil {
			for _, id := range runMandateIDs(ctx, s.store, actor.ID, run, s.openRunOperations(ctx, run)) {
				if mandate, err := s.store.GetMandate(ctx, id); err == nil && !mandate.Revoked() {
					mandates = append(mandates, mandate)
				}
			}
		}
	}
	if len(mandates) == 0 {
		out.failf("apply_constraints", it.RunID, "no active mandate to constrain — the restriction could not be applied technically")
		return
	}
	for _, mandate := range mandates {
		merged, violations := mergeNarrowedLimits(mandate.Limits, it.Constraints)
		if len(violations) > 0 {
			out.details["violations"] = violations
			out.failf("apply_constraints", mandate.ID, "constraints exceed current mandate limits")
			continue
		}
		if err := s.store.NarrowMandate(ctx, mandate.ID, merged); err != nil {
			out.failf("apply_constraints", mandate.ID, "constraint apply failed: %v", err)
			continue
		}
		out.record("apply_constraints", mandate.ID, "done", "technical restriction applied to the mandate")
	}
	// §6.8: активные связанные операции анализируются на предмет остановки.
	if run, err := s.runByIdent(ctx, it.CreatedBy, it.RunID); err == nil {
		out.details["open_operations_for_review"] = len(s.openRunOperations(ctx, run))
		out.details["constraints_note"] = "restrictions apply to future operations; open operations are listed for review (§7.6)"
	}
}

// mergeNarrowedLimits сужает лимиты по ключам constraints: каждый ключ обязан
// быть ⊆ текущего (MandateLimitsViolations), остальные лимиты сохраняются.
func mergeNarrowedLimits(current, constraints map[string]any) (map[string]any, []string) {
	violations := []string{}
	for key, value := range constraints {
		violations = append(violations, workspace.MandateLimitsViolations(map[string]any{key: value}, current)...)
	}
	if len(violations) > 0 {
		return nil, violations
	}
	merged := map[string]any{}
	for key, value := range current {
		merged[key] = value
	}
	for key, value := range constraints {
		merged[key] = value
	}
	return merged, nil
}

func firstNonEmptyControl(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// Точка подключения существующего маршрута отзыва мандата (§7.7)
// ---------------------------------------------------------------------------

// executionRecordMandateRevoke дописывает revoke_mandate Intervention к уже
// выполненному отзыву (desktop_mandate.go, POST /v1/desktop/mandates/{id}/
// revoke). Идемпотентно: повтор отзыва не создаёт второго вмешательства (§15.5).
// ok=false — поверхность Control Service не подключена, маршрут работает
// как раньше.
func executionRecordMandateRevoke(ctx context.Context, store any, actorID, mandateID, reason string) (desktopInterventionCard, executionApplication, bool) {
	ctrlStore, ok := store.(executionControlStore)
	if !ok {
		return desktopInterventionCard{}, executionApplication{}, false
	}
	svc := newExecutionControlService(ExecutionControlDeps{Store: ctrlStore})
	actor := executionActor{ID: actorID, Admin: actorID == "kernel-internal"}
	existing, err := ctrlStore.ListInterventions(ctx, workspace.InterventionFilter{MandateID: mandateID})
	if err == nil {
		for _, candidate := range existing {
			if candidate.Type == workspace.InterventionTypeRevokeMandate && candidate.Status == workspace.InterventionStatusApplied {
				return desktopInterventionCardFrom(candidate), applicationFromResult(candidate), true
			}
		}
	}
	draft := desktopInterventionDraft{
		Type:      workspace.InterventionTypeRevokeMandate,
		Scope:     desktopInterventionScope{Type: workspace.InterventionScopeMandate, MandateID: mandateID},
		MandateID: mandateID,
		Reason:    reason,
	}
	it, app, err := svc.executeIntervention(ctx, actor, draft)
	if err != nil {
		svc.log.Warn("execution control: revoke_mandate record failed", "mandate", mandateID, "error", err)
		return desktopInterventionCard{}, executionApplication{}, true
	}
	return desktopInterventionCardFrom(it), app, true
}

// ---------------------------------------------------------------------------
// HTTP-поверхность (§15.3)
// ---------------------------------------------------------------------------

// RegisterExecutionControlRoutes монтирует маршруты Intervention Management и
// Runtime Control. Точка подключения: registerDesktopRoutesWith (desktopapi.go)
// рядом с остальными desktop-роутами — см. отчёт.
func RegisterExecutionControlRoutes(mux *http.ServeMux, deps ExecutionControlDeps) {
	if deps.Store == nil || deps.Gate == nil {
		return
	}
	svc := newExecutionControlService(deps)
	gate := deps.Gate

	// Создание вмешательства (§6.4); идемпотентность по client_request_id (§15.5).
	// Право зависит от типа вмешательства (§5.1): инструкция — Send Instruction,
	// пауза — Pause Run, остановка — Stop/Manage Mandate/Emergency Stop.
	mux.HandleFunc("POST /v1/desktop/interventions", func(w http.ResponseWriter, req *http.Request) {
		actor, ok := svc.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		draft, ok := decodeInterventionCommand(w, req)
		if !ok {
			return
		}
		if !allowPermission(w, req, gate, interventionPermission(draft.Type)) {
			return
		}
		it, app, err := svc.executeIntervention(req.Context(), actor, draft)
		if err != nil {
			writeControlError(w, err)
			return
		}
		// 201 — вмешательство создано и исполнено; 200 — идемпотентный повтор
		// (без второго применения, §15.5).
		status := http.StatusCreated
		if app.Idempotent {
			status = http.StatusOK
		}
		writeJSON(w, status, map[string]any{
			"intervention": desktopInterventionCardFrom(it),
			"application":  app,
			"idempotent":   app.Idempotent,
		})
	})

	// Список: адресация фильтрами §6.2.
	mux.HandleFunc("GET /v1/desktop/interventions", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewRun) {
			return
		}
		actor, ok := svc.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		query := req.URL.Query()
		limit, _ := strconv.Atoi(query.Get("limit"))
		createdBy := query.Get("created_by")
		if createdBy == "" || (createdBy != actor.ID && !actor.Admin) {
			createdBy = actor.ID
		}
		filter := workspace.InterventionFilter{
			CreatedBy:   createdBy,
			RunID:       query.Get("run_id"),
			TargetID:    query.Get("target_id"),
			OperationID: query.Get("operation_id"),
			SessionID:   query.Get("session_id"),
			MandateID:   query.Get("mandate_id"),
			Status:      query.Get("status"),
			Limit:       limit,
		}
		items, err := svc.store.ListInterventions(req.Context(), filter)
		if err != nil {
			writeControlError(w, err)
			return
		}
		out := make([]desktopInterventionCard, 0, len(items))
		for _, it := range items {
			out = append(out, desktopInterventionCardFrom(it))
		}
		writeJSON(w, http.StatusOK, map[string]any{"interventions": out})
	})

	mux.HandleFunc("GET /v1/desktop/interventions/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewRun) {
			return
		}
		actor, ok := svc.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		it, err := svc.store.GetIntervention(req.Context(), req.PathValue("id"))
		if errors.Is(err, workspace.ErrNotFound) {
			writeControlError(w, controlNotFound("intervention %s is not known", req.PathValue("id")))
			return
		}
		if err != nil {
			writeControlError(w, err)
			return
		}
		if !actor.owns(it.CreatedBy) {
			writeControlError(w, controlForbidden("intervention %s belongs to another user", it.ID))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"intervention": desktopInterventionCardFrom(it),
			"application":  applicationFromResult(it),
		})
	})

	// Подтверждение получения и применения (§6.7): агент кратко объясняет, как
	// понял требование и что меняет в плане. applied=true — best-effort вывод о
	// применении (evidence=inferred, §2.5).
	mux.HandleFunc("POST /v1/desktop/interventions/{id}/acknowledge", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermSendInstruction) {
			return
		}
		actor, ok := svc.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		draft, ok := decodeControlBody(w, req)
		if !ok {
			return
		}
		it, err := svc.getInterventionOwned(req.Context(), actor, req.PathValue("id"))
		if err != nil {
			writeControlError(w, err)
			return
		}
		switch it.Status {
		case workspace.InterventionStatusDelivered:
			it, err = svc.advance(req.Context(), it.ID, workspace.InterventionStatusAcknowledged, workspace.InterventionPatch{
				Understanding: draft.Understanding, PlanChanges: draft.PlanChanges,
			})
			if err == nil {
				svc.emitInterventionEvent(req.Context(), it, execstream.TypeInterventionAcknowledged, map[string]any{
					"understanding": draft.Understanding, "plan_changes": draft.PlanChanges,
				})
			}
		case workspace.InterventionStatusAcknowledged, workspace.InterventionStatusPlanUpdated:
			if draft.Understanding != "" || draft.PlanChanges != "" {
				it, err = svc.advance(req.Context(), it.ID, it.Status, workspace.InterventionPatch{
					Understanding: draft.Understanding, PlanChanges: draft.PlanChanges,
				})
			}
		case workspace.InterventionStatusApplied:
			// Уже применено — подтверждение идемпотентно (§15.5).
		default:
			writeControlError(w, controlConflict("not_delivered", "intervention %s is %s: only a delivered instruction can be acknowledged", it.ID, it.Status))
			return
		}
		if err != nil {
			writeControlError(w, err)
			return
		}
		// §11: обновление плана фиксируется отдельным состоянием — получение
		// подтверждено, но применение ещё нет.
		if draft.PlanChanges != "" && it.Status == workspace.InterventionStatusAcknowledged {
			if planUpdated, planErr := svc.advance(req.Context(), it.ID, workspace.InterventionStatusPlanUpdated, workspace.InterventionPatch{
				PlanChanges: draft.PlanChanges,
			}); planErr == nil {
				it = planUpdated
				svc.emitInterventionEvent(req.Context(), it, execstream.TypeInterventionPlanUpdated, map[string]any{
					"plan_changes": draft.PlanChanges,
				})
			}
		}
		// §11: applied — только по подтверждающему evidence (явное подтверждение
		// с соответствующими основаниями); сам факт подтверждения получения
		// или заявления «применил» без оснований НЕ переводит в applied.
		appliedNote := ""
		if draft.Applied != nil && *draft.Applied && (it.Status == workspace.InterventionStatusAcknowledged || it.Status == workspace.InterventionStatusPlanUpdated) {
			evidenceRef := strings.TrimSpace(draft.AppliedEvidence)
			if evidenceRef == "" {
				appliedNote = "applied is not confirmed: §11 requires confirming evidence (applied_evidence — ссылка на событие/результат операции)"
			} else {
				it, err = svc.advance(req.Context(), it.ID, workspace.InterventionStatusApplied, workspace.InterventionPatch{
					AppliedEvidence: workspace.InterventionEvidenceInferred,
					Result:          map[string]any{"applied_evidence_ref": evidenceRef},
				})
				if err != nil {
					writeControlError(w, err)
					return
				}
				svc.audit(req.Context(), it, "intervention.applied", map[string]any{"evidence": workspace.InterventionEvidenceInferred, "evidence_ref": evidenceRef})
				svc.emitInterventionEvent(req.Context(), it, execstream.TypeInterventionApplied, map[string]any{
					"evidence": workspace.InterventionEvidenceInferred, "evidence_ref": evidenceRef,
				})
			}
		}
		response := map[string]any{"intervention": desktopInterventionCardFrom(it)}
		if appliedNote != "" {
			response["applied"] = false
			response["applied_note"] = appliedNote
		}
		writeJSON(w, http.StatusOK, response)
	})

	// Отмена: только инициатор (агент не отменяет пользовательское
	// вмешательство, §22.8); применённое вмешательство не отменяется.
	mux.HandleFunc("POST /v1/desktop/interventions/{id}/cancel", func(w http.ResponseWriter, req *http.Request) {
		actor, ok := svc.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		draft, ok := decodeControlBody(w, req)
		if !ok {
			return
		}
		it, err := svc.getInterventionOwned(req.Context(), actor, req.PathValue("id"))
		if err != nil {
			writeControlError(w, err)
			return
		}
		// Право отмены — то же, что требовалось для создания (§5.1).
		if !allowPermission(w, req, gate, interventionPermission(it.Type)) {
			return
		}
		if it.Status == workspace.InterventionStatusCancelled {
			writeJSON(w, http.StatusOK, map[string]any{"intervention": desktopInterventionCardFrom(it)})
			return
		}
		if workspace.InterventionStatusTerminal(it.Status) {
			writeControlError(w, controlConflict("already_final", "intervention %s is already %s and cannot be cancelled", it.ID, it.Status))
			return
		}
		it, err = svc.advance(req.Context(), it.ID, workspace.InterventionStatusCancelled, workspace.InterventionPatch{
			FailedReason: draft.Reason,
		})
		if err != nil {
			writeControlError(w, err)
			return
		}
		svc.audit(req.Context(), it, "intervention.cancelled", map[string]any{"reason": draft.Reason})
		svc.emitInterventionEvent(req.Context(), it, execstream.TypeInterventionCancelled, map[string]any{"reason": draft.Reason})
		writeJSON(w, http.StatusOK, map[string]any{"intervention": desktopInterventionCardFrom(it)})
	})

	// Управление Run (§7.1–7.4).
	svc.registerRunControlRoutes(mux, gate)
	// Stop Operation (§7.3).
	svc.registerOperationControlRoutes(mux, gate)
	// Управление Mandate (§7.5–7.7).
	svc.registerMandateControlRoutes(mux, gate)
	// Emergency Stop Target (§7.8) и составное управление (§7.9).
	svc.registerTargetControlRoutes(mux, gate)
	// Сессии адаптеров (§3.5/§15.3).
	svc.registerSessionRoutes(mux, gate)
}

// getInterventionOwned — вмешательство с проверкой права (§16.1).
func (s *executionControlService) getInterventionOwned(ctx context.Context, actor executionActor, id string) (workspace.Intervention, error) {
	it, err := s.store.GetIntervention(ctx, id)
	if errors.Is(err, workspace.ErrNotFound) {
		return it, controlNotFound("intervention %s is not known", id)
	}
	if err != nil {
		return it, err
	}
	if !actor.owns(it.CreatedBy) {
		return it, controlForbidden("intervention %s belongs to another user", id)
	}
	return it, nil
}

// runControlAction — общий контур управляющего действия: создать Intervention,
// исполнить немедленно, вернуть статус применения (§22.2).
func (s *executionControlService) runControlAction(w http.ResponseWriter, req *http.Request, actor executionActor, draft desktopInterventionDraft) {
	it, app, err := s.executeIntervention(req.Context(), actor, draft)
	if err != nil {
		writeControlError(w, err)
		return
	}
	// 201 — вмешательство создано и исполнено; 200 — идемпотентный повтор
	// (§15.5). Статус фактического применения — в application (§22.2).
	status := http.StatusCreated
	if app.Idempotent {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{
		"intervention": desktopInterventionCardFrom(it),
		"application":  app,
		"idempotent":   app.Idempotent,
	})
}

func (s *executionControlService) registerRunControlRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	handle := func(pattern, typ string, perm Permission) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, req *http.Request) {
			if !allowPermission(w, req, gate, perm) {
				return
			}
			actor, ok := s.actor(req)
			if !ok {
				writeError(w, http.StatusUnauthorized, errUnauthorized)
				return
			}
			draft, ok := decodeControlBody(w, req)
			if !ok {
				return
			}
			runID := req.PathValue("id")
			draft.Type = typ
			draft.Scope = desktopInterventionScope{Type: workspace.InterventionScopeRun, RunID: runID}
			draft.RunID = runID
			// §16.3: подтверждение опасных действий — в общем контуре
			// (confirmDangerous), до создания вмешательства.
			s.runControlAction(w, req, actor, draft)
		})
	}
	handle("POST /v1/desktop/runs/{id}/pause", workspace.InterventionTypePauseRun, PermPauseRun)
	handle("POST /v1/desktop/runs/{id}/resume", workspace.InterventionTypeResumeRun, PermPauseRun)
	handle("POST /v1/desktop/runs/{id}/stop", workspace.InterventionTypeStopRun, PermStopRun)
}

// stopRunPreview — затрагиваемые объекты Stop Run (§16.3 подтверждение).
func (s *executionControlService) stopRunPreview(ctx context.Context, actor executionActor, run workspace.Run) map[string]any {
	open := s.openRunOperations(ctx, run)
	operations := executionOperationCards(open)
	sessions := 0
	for _, mandateID := range runMandateIDs(ctx, s.store, actor.ID, run, open) {
		sessions += s.sessions().countByMandate(ctx, mandateID)
	}
	return map[string]any{"run_id": desktopRunIDOf(run), "operations": operations, "sessions": sessions}
}

// executionOperationCards — карточки операций для подтверждения (§16.5:
// аргументы и вывод в ответах не ретранслируются).
func executionOperationCards(reqs []workspace.DesktopToolRequest) []map[string]any {
	cards := make([]map[string]any, 0, len(reqs))
	for _, req := range reqs {
		cards = append(cards, map[string]any{
			"request_id": req.RequestID, "operation_id": req.OperationID,
			"tool_id": req.ToolID, "status": req.Status, "run_id": req.RunID,
		})
	}
	return cards
}

func (s *executionControlService) registerOperationControlRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("POST /v1/desktop/operations/{id}/stop", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermStopOperation) {
			return
		}
		actor, ok := s.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		draft, ok := decodeControlBody(w, req)
		if !ok {
			return
		}
		operationID := req.PathValue("id")
		draft.Type = workspace.InterventionTypeStopOperation
		draft.Scope = desktopInterventionScope{Type: workspace.InterventionScopeOperation, OperationID: operationID}
		draft.OperationID = operationID
		s.runControlAction(w, req, actor, draft)
	})

	// Карточка состояния операции (§5.3/§15.3): read-only сводка деривативно
	// из tool request и событий operation.* (§14.2). Аргументы и вывод не
	// ретранслируются (§16.5) — только результат и причина ошибки.
	mux.HandleFunc("GET /v1/desktop/operations/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewOperations) {
			return
		}
		actor, ok := s.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		card, err := s.operationCard(req.Context(), actor, req.PathValue("id"))
		if err != nil {
			writeControlError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"operation": card})
	})
}

// ---------------------------------------------------------------------------
// Состояние операции (§5.3/§14.2)
// ---------------------------------------------------------------------------

// executionOperationCard — короткая карточка состояния операции (§5.3):
// идентификаторы корреляции (§4.3), производный статус §14.2, времена и
// результат. Вывод/аргументы операции в ответ не попадают (§16.5).
type executionOperationCard struct {
	OperationID  string         `json:"operation_id"`
	RequestID    string         `json:"request_id,omitempty"`
	Name         string         `json:"name"`
	Status       string         `json:"status"`
	RawStatus    string         `json:"raw_status,omitempty"`
	RunID        string         `json:"run_id,omitempty"`
	TargetID     string         `json:"target_id,omitempty"`
	WorkspaceID  string         `json:"workspace_id,omitempty"`
	MandateID    string         `json:"mandate_id,omitempty"`
	SessionID    string         `json:"session_id,omitempty"`
	UserID       string         `json:"user_id,omitempty"`
	Project      string         `json:"project,omitempty"`
	CreatedAt    *time.Time     `json:"created_at,omitempty"`
	AuthorizedAt *time.Time     `json:"authorized_at,omitempty"`
	StartedAt    *time.Time     `json:"started_at,omitempty"`
	FinishedAt   *time.Time     `json:"finished_at,omitempty"`
	Error        string         `json:"error,omitempty"`
	Result       map[string]any `json:"result,omitempty"`
}

// operationCard — сводка операции из событий + tool request (§5.3).
func (s *executionControlService) operationCard(ctx context.Context, actor executionActor, operationID string) (executionOperationCard, error) {
	operationID = strings.TrimSpace(operationID)
	if operationID == "" {
		return executionOperationCard{}, controlValidation("operation id is required")
	}
	req, found, err := s.findOperation(ctx, operationID)
	if err != nil {
		return executionOperationCard{}, err
	}
	events := s.operationEvents(ctx, operationID, &req, found)
	if !found && len(events) == 0 {
		return executionOperationCard{}, controlNotFound("operation %s is not known", operationID)
	}
	owner := ""
	if found {
		owner = req.UserID
	} else {
		for _, ev := range events {
			if user := execOperationEventUser(ev); user != "" {
				owner = user
				break
			}
		}
	}
	if owner != "" && !actor.owns(owner) {
		return executionOperationCard{}, controlForbidden("operation %s belongs to another user", operationID)
	}
	card := executionOperationCard{OperationID: firstNonEmptyControl(operationEventID(events), operationID)}
	if found {
		card.RequestID = req.RequestID
		card.Name = firstNonEmptyControl(req.ToolID, operationEventName(events))
		card.RunID = req.RunID
		card.MandateID = req.MandateID
		card.SessionID = req.SessionID
		card.UserID = req.UserID
		card.Project = req.Project
		card.CreatedAt = executionTimePtr(req.CreatedAt)
		card.AuthorizedAt = executionTimePtr(req.AuthorizedAt)
		card.StartedAt = req.StartedAt
		card.FinishedAt = req.FinishedAt
		card.RawStatus = req.Status
		if req.Result != nil {
			card.Result = executionOperationResultSummary(req.Result)
		}
	} else {
		card.Name = operationEventName(events)
	}
	for _, ev := range events {
		if card.RunID == "" {
			card.RunID = ev.Correlation.RunID
		}
		if card.TargetID == "" {
			card.TargetID = ev.Correlation.TargetID
		}
		if card.WorkspaceID == "" {
			card.WorkspaceID = ev.Correlation.WorkspaceID
		}
		if card.MandateID == "" {
			card.MandateID = ev.Correlation.MandateID
		}
		if card.SessionID == "" {
			card.SessionID = ev.Correlation.SessionID
		}
		if card.UserID == "" {
			card.UserID = execOperationEventUser(ev)
		}
	}
	if card.TargetID == "" || card.WorkspaceID == "" {
		if mandate, err := s.store.GetMandate(ctx, card.MandateID); err == nil {
			if card.TargetID == "" {
				card.TargetID = mandate.TargetID
			}
			if card.WorkspaceID == "" {
				card.WorkspaceID = mandate.WorkspaceID
			}
		}
	}
	card.Status, card.Error = executionOperationState(found, &req, events)
	return card, nil
}

// operationEvents — события operation.* операции (§4): идентификатор запроса
// и operation_id могут различаться — читаются оба ключа без дублей.
func (s *executionControlService) operationEvents(ctx context.Context, ident string, req *workspace.DesktopToolRequest, found bool) []execstream.ExecutionEvent {
	keys := []string{ident}
	if found {
		if req.OperationID != "" && req.OperationID != ident {
			keys = append(keys, req.OperationID)
		}
		if req.RequestID != "" && req.RequestID != ident {
			keys = append(keys, req.RequestID)
		}
	}
	seen := map[string]bool{}
	out := []execstream.ExecutionEvent{}
	for _, key := range keys {
		page, err := execstream.List(ctx, s.store, execstream.Query{OperationID: key, Limit: 200})
		if err != nil {
			s.log.Warn("execution control: operation events read failed", "operation", key, "error", err)
			continue
		}
		for _, ev := range page.Events {
			if execstream.FamilyOf(ev.EventType) != execstream.FamilyOperation || seen[ev.EventID] {
				continue
			}
			seen[ev.EventID] = true
			out = append(out, ev)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Timestamp.Before(out[j].Timestamp) })
	return out
}

// executionOperationState — производный статус §14.2: терминальные события
// приоритетнее состояния запроса (§4: событийный поток — источник истины);
// без данных — честный unknown (§2.5).
func executionOperationState(found bool, req *workspace.DesktopToolRequest, events []execstream.ExecutionEvent) (string, string) {
	state, reason := "", ""
	for _, ev := range events {
		switch ev.EventType {
		case execstream.TypeOperationRequested:
			state, reason = "requested", ""
		case execstream.TypeOperationAuthorized:
			state, reason = "authorized", ""
		case execstream.TypeOperationStarted, execstream.TypeOperationProgress,
			execstream.TypeOperationOutput, execstream.TypeOperationDetached:
			state, reason = "running", ""
		case execstream.TypeOperationCancelRequested:
			state, reason = "cancel_requested", ""
		case execstream.TypeOperationCompleted:
			state, reason = "completed", ""
		case execstream.TypeOperationCancelled:
			state, reason = "cancelled", ""
		case execstream.TypeOperationTimeout:
			state, reason = "timed_out", execOperationEventReason(ev)
		case execstream.TypeOperationFailed:
			state, reason = "failed", execOperationEventReason(ev)
		case execstream.TypeOperationDenied:
			state, reason = "failed", firstNonEmptyControl(execOperationEventReason(ev), "denied by policy")
		}
	}
	if !found {
		if state == "" {
			return "unknown", reason
		}
		return state, reason
	}
	reqState := executionRequestOperationState(req.Status)
	switch {
	case desktopExecIsTerminal(req.Status) && !executionOperationStateTerminal(state):
		// Запрос уже завершён, терминального события нет — состояние запроса новее.
		return reqState, reason
	case executionOperationStateTerminal(state):
		return state, reason
	case req.Status == desktopExecStatusRunning:
		return "running", reason
	case state != "":
		return state, reason
	default:
		return reqState, reason
	}
}

func executionOperationStateTerminal(state string) bool {
	switch state {
	case "completed", "failed", "cancelled", "timed_out":
		return true
	}
	return false
}

// executionRequestOperationState — статус tool request → §14.2 (denied —
// частный случай failed с причиной; raw_status сохраняется в карточке).
func executionRequestOperationState(status string) string {
	switch status {
	case desktopExecStatusAuthorized, desktopExecStatusAwaiting:
		return "authorized"
	case desktopExecStatusRunning:
		return "running"
	case desktopExecStatusCompleted:
		return "completed"
	case desktopExecStatusFailed, desktopExecStatusDenied:
		return "failed"
	case desktopExecStatusCancelled:
		return "cancelled"
	}
	return "unknown"
}

// executionOperationResultSummary — результат операции без вывода (§16.5).
func executionOperationResultSummary(result *workspace.DesktopToolResult) map[string]any {
	out := map[string]any{}
	if result.Status != "" {
		out["status"] = result.Status
	}
	if result.ExitCode != nil {
		out["exit_code"] = *result.ExitCode
	}
	if result.OutputTruncated {
		out["output_truncated"] = true
	}
	if result.FinishedAt != nil {
		out["finished_at"] = result.FinishedAt.UTC().Format(time.RFC3339Nano)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func execOperationEventUser(ev execstream.ExecutionEvent) string {
	if ev.Payload != nil {
		if user, ok := ev.Payload["user_id"].(string); ok {
			return user
		}
	}
	return ev.Actor.ID
}

func execOperationEventReason(ev execstream.ExecutionEvent) string {
	if ev.Payload != nil {
		if reason, ok := ev.Payload["reason"].(string); ok {
			return reason
		}
	}
	return ""
}

func operationEventName(events []execstream.ExecutionEvent) string {
	for _, ev := range events {
		if ev.Payload != nil {
			if name, ok := ev.Payload["operation"].(string); ok && name != "" {
				return name
			}
		}
	}
	return ""
}

func operationEventID(events []execstream.ExecutionEvent) string {
	for _, ev := range events {
		if ev.Correlation.OperationID != "" {
			return ev.Correlation.OperationID
		}
	}
	return ""
}

func executionTimePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	value := t
	return &value
}

func (s *executionControlService) registerMandateControlRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	handle := func(pattern, typ string) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, req *http.Request) {
			if !allowPermission(w, req, gate, PermManageMandate) {
				return
			}
			actor, ok := s.actor(req)
			if !ok {
				writeError(w, http.StatusUnauthorized, errUnauthorized)
				return
			}
			draft, ok := decodeControlBody(w, req)
			if !ok {
				return
			}
			mandateID := req.PathValue("id")
			draft.Type = typ
			draft.Scope = desktopInterventionScope{Type: workspace.InterventionScopeMandate, MandateID: mandateID}
			draft.MandateID = mandateID
			s.runControlAction(w, req, actor, draft)
		})
	}
	handle("POST /v1/desktop/mandates/{id}/suspend", workspace.InterventionTypeSuspendMandate)
	handle("POST /v1/desktop/mandates/{id}/resume", workspace.InterventionTypeResumeMandate)
	handle("POST /v1/desktop/mandates/{id}/restrict", workspace.InterventionTypeRestrictMandate)
	// Revoke Mandate (§7.7) обслуживается существующим POST
	// /v1/desktop/mandates/{id}/revoke (desktop_mandate.go) — тот же путь
	// нельзя регистрировать дважды; маршрут дописывает Intervention через
	// executionRecordMandateRevoke.
}

func (s *executionControlService) registerTargetControlRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("POST /v1/desktop/targets/{id}/emergency-stop", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermEmergencyStopTarget) {
			return
		}
		actor, ok := s.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		draft, ok := decodeControlBody(w, req)
		if !ok {
			return
		}
		targetID := req.PathValue("id")
		draft.Type = workspace.InterventionTypeEmergencyStopTarget
		draft.Scope = desktopInterventionScope{Type: workspace.InterventionScopeTarget, TargetID: targetID}
		draft.TargetID = targetID
		// §16.3: подтверждение с перечнем затрагиваемых Run — в общем контуре
		// (confirmDangerous), до создания вмешательства.
		s.runControlAction(w, req, actor, draft)
	})

	// Составное управление (§7.9): «приостановить все исполнения среды» —
	// серверная команда находит активные Run среды и выполняет тот же pause,
	// что POST /v1/desktop/runs/{id}/pause, по каждому. Не деструктивно —
	// confirm не требуется; ответ несёт результат по каждому Run (§22.5).
	mux.HandleFunc("POST /v1/desktop/targets/{id}/pause", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermPauseRun) {
			return
		}
		actor, ok := s.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		draft, ok := decodeControlBody(w, req)
		if !ok {
			return
		}
		target, err := s.requireTarget(req.Context(), actor, req.PathValue("id"))
		if err != nil {
			writeControlError(w, err)
			return
		}
		results, app := s.pauseTargetRuns(req.Context(), actor, target, draft)
		writeJSON(w, http.StatusOK, map[string]any{
			"target_id":   target.ID,
			"application": app,
			"results":     results,
		})
	})
}

// targetRunPauseResult — результат паузы одного Run (§7.9 «результаты каждого
// действия»): статус отдельного применения (§22.2) и явные ошибки.
type targetRunPauseResult struct {
	RunID          string   `json:"run_id"`
	InterventionID string   `json:"intervention_id,omitempty"`
	Status         string   `json:"status"` // applied | already_applied | failed | skipped
	Applied        bool     `json:"applied"`
	Detail         string   `json:"detail,omitempty"`
	Errors         []string `json:"errors,omitempty"`
}

// pauseTargetRuns — «приостановить все исполнения среды» (§7.9): активные Run
// находятся по открытым операциям, сессиям (через мандаты) и активным мандатам
// среды (образец — affected_runs в applyEmergencyStopTarget); для каждого
// выполняется тот же pause_run, что POST /v1/desktop/runs/{id}/pause.
// Права: пауза чужого Run требует владения Run (или роли admin) — владение
// средой не выдаёт полномочий на чужие исполнения (§2.3/§16.2); такие Run
// попадают в результат явным отказом, а не пропускаются молча.
func (s *executionControlService) pauseTargetRuns(ctx context.Context, actor executionActor, target workspace.ExecutionTarget, draft desktopInterventionDraft) ([]targetRunPauseResult, executionApplication) {
	out := newExecutionOutcome()
	// Составное действие (§7.9): итог сводится по всем Run — частичное
	// применение показывается как partial с явными ошибками (§22.2), а не
	// маскируется и не ломается из-за одного отказа.
	results := []targetRunPauseResult{}
	for _, runIdent := range s.targetActiveRuns(ctx, target) {
		if run, err := s.store.GetRun(ctx, runIdent); err == nil && !executionRunLive(run) {
			detail := "the run is not active (" + run.Status + ")"
			results = append(results, targetRunPauseResult{RunID: runIdent, Status: "skipped", Detail: detail})
			out.record("pause_run", runIdent, "skipped", detail)
			continue
		}
		state, stateErr := s.store.InterventionRunControlState(ctx, runIdent)
		if stateErr == nil {
			switch state {
			case "paused":
				results = append(results, targetRunPauseResult{RunID: runIdent, Status: executionApplicationIdempotent, Applied: true, Detail: "the run is already paused"})
				out.record("pause_run", runIdent, "already_applied", "the run is already paused")
				continue
			case "stopped":
				results = append(results, targetRunPauseResult{RunID: runIdent, Status: "skipped", Detail: "the run is stopped"})
				out.record("pause_run", runIdent, "skipped", "the run is stopped")
				continue
			}
		}
		pause := desktopInterventionDraft{
			Type:   workspace.InterventionTypePauseRun,
			Scope:  desktopInterventionScope{Type: workspace.InterventionScopeRun, RunID: runIdent},
			RunID:  runIdent,
			Reason: draft.Reason,
		}
		if draft.ClientRequestID != "" {
			pause.ClientRequestID = draft.ClientRequestID + "/" + runIdent
		}
		it, app, err := s.executeIntervention(ctx, actor, pause)
		if err != nil {
			message := err.Error()
			var ce *controlError
			if errors.As(err, &ce) {
				message = ce.Message
			}
			results = append(results, targetRunPauseResult{RunID: runIdent, Status: executionApplicationFailed, Errors: []string{message}})
			out.failf("pause_run", runIdent, "%s", message)
			continue
		}
		status := app.Status
		if status == executionApplicationDelivered {
			status = executionApplicationApplied
		}
		results = append(results, targetRunPauseResult{
			RunID: runIdent, InterventionID: it.ID, Status: status, Applied: app.Applied, Errors: app.Errors,
		})
		switch {
		case !app.Applied:
			out.failf("pause_run", runIdent, "pause failed: %s", strings.Join(app.Errors, "; "))
		case app.Status == executionApplicationIdempotent:
			out.record("pause_run", runIdent, "already_applied", "repeat request, pause was already applied")
		default:
			out.record("pause_run", runIdent, "done", "kernel.pause delivered to the run")
		}
	}
	app := out.application()
	if len(results) == 0 {
		// Нечего приостанавливать — идемпотентный успех, а не ложное «применено».
		app.Status, app.Applied = executionApplicationIdempotent, true
		app.Details["note"] = "no active runs on the target"
	}
	app.Details["affected_runs"] = results
	app.Details["runs_paused"] = len(results)
	return results, app
}

// executionRunLive — Run ещё идёт (статусы started/running — workspace.Store).
// Неизвестный статус считается живым: останавливать лишнее нельзя, а
// отсутствие данных не повод притворяться, что Run завершён (§2.5).
func executionRunLive(run workspace.Run) bool {
	switch strings.ToLower(strings.TrimSpace(run.Status)) {
	case "completed", "failed", "cancelled", "canceled", "stopped":
		return false
	}
	return true
}

// targetActiveRuns — активные Run среды (§7.9): открытые операции узла/мандатов
// среды, сессии среды (через их мандаты) и активные мандаты на эту среду.
func (s *executionControlService) targetActiveRuns(ctx context.Context, target workspace.ExecutionTarget) []string {
	seen := map[string]bool{}
	out := []string{}
	add := func(runID string) {
		runID = strings.TrimSpace(runID)
		if runID == "" || seen[runID] {
			return
		}
		seen[runID] = true
		out = append(out, runID)
	}
	for _, req := range s.targetAffectedOperations(ctx, target) {
		add(req.RunID)
	}
	for _, session := range s.sessions().ListExecutionSessions() {
		if session.TargetID != target.ID || session.MandateID == "" {
			continue
		}
		if mandate, err := s.store.GetMandate(ctx, session.MandateID); err == nil {
			add(mandate.RunID)
		}
	}
	if mandates, err := s.store.ListMandates(ctx, target.OwnerID, true); err == nil {
		for _, mandate := range mandates {
			if mandate.TargetID == target.ID {
				add(mandate.RunID)
			}
		}
	}
	sort.Strings(out)
	return out
}
