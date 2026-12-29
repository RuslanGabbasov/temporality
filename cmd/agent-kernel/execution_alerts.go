package main

// Alert Engine и Watch Service (docs/execution-control-plane.md §12, §13,
// §15.1): проактивное внимание без чтения всей ленты. Alert Engine потребляет
// события исполнения чтением журнала (execstream.EventReader, §19.4: второго
// хранилища истории нет) курсором вперёд между тиками, применяет
// детерминированные правила (каждое с RuleID и Basis §12.4), коррелирует
// последовательности событий (§12.5) и периодически проверяет «зависшие» раны
// и потерю наблюдаемости (§8.6: отсутствие событий — не признак нормальной
// работы). Watch Service подбирает подписки пользователей (§13.1–13.2) и
// доставляет уведомления существующими каналами (§13.4) с обязательной
// агрегацией, дедупликацией и порогами.
//
// Точки подключения (регистрация в desktopapi.go/main.go — см. отчёт):
//
//	go StartExecutionAlertEngine(ctx, deps)         // фоновый воркер
//	RegisterExecutionAlertRoutes(mux, deps)         // HTTP-поверхность
//	AttentionLevelFor(openAlerts)                    // уровень внимания (§14.4)
//
// HTTP-поверхность (§15.3):
//
//	GET    /v1/desktop/alerts?status=&severity=&run_id=&target_id=&limit=
//	GET    /v1/desktop/alerts/{id}
//	POST   /v1/desktop/alerts/{id}/acknowledge
//	POST   /v1/desktop/alerts/{id}/resolve
//	GET    /v1/desktop/watches
//	POST   /v1/desktop/watches
//	PATCH  /v1/desktop/watches/{id}
//	DELETE /v1/desktop/watches/{id}
//	POST   /v1/desktop/alerts/{id}/react             — реакции §12.6
//
// Права (§2.3/§16/§22.8): просмотр — RoleReader, изменение — RoleOperator;
// Watch — строго self-scope (только свои подписки); реакции сверх «notify» —
// только явный вызов оператором, деструктивные требуют "confirm": true (§16.3).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// Поверхности и зависимости (§15.1)
// ---------------------------------------------------------------------------

// execAlertStore — поверхность хранилища Alert Engine и Watch Service:
// алерты (workspace/alerts.go), подписки (workspace/watches.go), журнал
// исполнения (execstream.EventReader), раны/операции/мандаты и Intervention
// для реакций (§12.6). *workspace.Store удовлетворяет ей; тесты подменяют фейками.
type execAlertStore interface {
	UpsertAlert(ctx context.Context, a *workspace.Alert) (workspace.Alert, bool, error)
	GetAlert(ctx context.Context, id string) (workspace.Alert, error)
	ListAlerts(ctx context.Context, f workspace.AlertFilter) ([]workspace.Alert, error)
	TransitionAlert(ctx context.Context, id, to string, at time.Time) (workspace.Alert, bool, error)
	CloseAlertsByRun(ctx context.Context, runID string, at time.Time) (int, error)
	ListActiveRuns(ctx context.Context, limit int) ([]workspace.Run, error)

	// DesktopEventTail — последнее событие журнала: точка «сейчас» для
	// свежего старта движка (история не перечитывается, см. readEvents).
	DesktopEventTail(ctx context.Context) (observation.Event, bool, error)

	CreateWatch(ctx context.Context, w *workspace.Watch) error
	GetWatch(ctx context.Context, ownerID, id string) (workspace.Watch, error)
	ListWatches(ctx context.Context, ownerID string) ([]workspace.Watch, error)
	ListEnabledWatches(ctx context.Context, at time.Time) ([]workspace.Watch, error)
	UpdateWatch(ctx context.Context, ownerID string, w workspace.Watch) (workspace.Watch, error)
	DeleteWatch(ctx context.Context, ownerID, id string) error

	ListDesktopEvents(ctx context.Context, after [4]string, types []string, limit int) ([]observation.Event, error)

	GetRun(ctx context.Context, id string) (workspace.Run, error)
	ListRunsByActor(ctx context.Context, actorID string, limit int) ([]workspace.Run, error)
	RunSourceID(ctx context.Context, project, runID string) (string, error)

	GetMandate(ctx context.Context, id string) (workspace.Mandate, error)
	TransitionMandate(ctx context.Context, id, to string, at time.Time) (bool, error)
	NarrowMandate(ctx context.Context, id string, limits map[string]any) error

	GetToolRequest(ctx context.Context, requestID string) (workspace.DesktopToolRequest, error)
	UpdateToolRequestStatus(ctx context.Context, requestID, status string, finishedAt *time.Time, result *workspace.DesktopToolResult) (bool, error)

	CreateIntervention(ctx context.Context, i *workspace.Intervention) error
	TransitionIntervention(ctx context.Context, id, to string, p workspace.InterventionPatch) (workspace.Intervention, bool, error)

	RecordAccessAudit(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error
}

var _ execAlertStore = (*workspace.Store)(nil)

// execAlertNotifyState — опциональная поверхность уведомлений (§13.3):
// настройки пользователя (Focus/DND, минимальный класс) и read-state
// (ключ записи = "alert:<id>", см. ExecAlertNotification.Key).
type execAlertNotifyState interface {
	GetNotificationSettings(ctx context.Context, userID string) (workspace.NotificationSettings, error)
	MarkNotificationsRead(ctx context.Context, userID string, keys []string, at time.Time) error
}

var _ execAlertNotifyState = (*workspace.Store)(nil)

// AlertEngineDeps — коллабораторы Alert Engine и Watch Service (паттерн
// ExecutionControlDeps): всё опциональное отсутствует честно — действия, которым
// не хватает механизма, фиксируют отказ, а не имитируют успех (§2.5).
type AlertEngineDeps struct {
	// Gate — RBAC HTTP-поверхности (§16.1): чтение — RoleReader,
	// изменение — RoleOperator.
	Gate *controlplane.Gate
	// Store — хранилище (*workspace.Store): алерты, подписки, раны, реакции.
	Store execAlertStore
	// Journal — durable outbox событий alert.* (§4.4). nil → события жизненного
	// цикла алертов не публикуются (наблюдение не выдумывает события, §2.5).
	Journal desktopEventSink
	// Signal — сигналы workflow рана (kernel.pause / kernel.user_note) для
	// реакций pause_run и request_explanation. nil → реакция фиксирует отказ.
	Signal nudgeSignaler
	// Notify — доставка уведомления Watch в каналы (§13.4: in_app/matrix/
	// desktop). nil → уведомления доставляются только событием alert.* в
	// журнале (in-app), каналы matrix/desktop честно пропускаются.
	Notify func(ctx context.Context, n ExecAlertNotification) error
	// Interval — тик движка; 0 → 30s.
	Interval time.Duration
	// StalledAfter — «нет прогресса при running» (§12.2 attention); 0 → 15m.
	StalledAfter time.Duration
	// SilenceAfter — «нет событий от running-рана» (потеря наблюдаемости,
	// §8.6); 0 → 10m.
	SilenceAfter time.Duration
	// FailureWindow/FailureThreshold — повторные ошибки рана (§12.2);
	// 0 → 10m / 3.
	FailureWindow    time.Duration
	FailureThreshold int
	// CorrelationWindow — окно корреляции последовательностей (§12.5); 0 → 30m.
	CorrelationWindow time.Duration
	// DigestInterval — период digest-агрегации подписок (§13.4); 0 → 5m.
	DigestInterval time.Duration
	Log            *slog.Logger
	// Now — время (тесты); nil → time.Now.
	Now func() time.Time
}

func (d AlertEngineDeps) interval() time.Duration {
	if d.Interval > 0 {
		return d.Interval
	}
	return 30 * time.Second
}

func (d AlertEngineDeps) stalledAfter() time.Duration {
	if d.StalledAfter > 0 {
		return d.StalledAfter
	}
	return 15 * time.Minute
}

func (d AlertEngineDeps) silenceAfter() time.Duration {
	if d.SilenceAfter > 0 {
		return d.SilenceAfter
	}
	return 10 * time.Minute
}

func (d AlertEngineDeps) failureWindow() time.Duration {
	if d.FailureWindow > 0 {
		return d.FailureWindow
	}
	return 10 * time.Minute
}

func (d AlertEngineDeps) failureThreshold() int {
	if d.FailureThreshold > 0 {
		return d.FailureThreshold
	}
	return 3
}

func (d AlertEngineDeps) correlationWindow() time.Duration {
	if d.CorrelationWindow > 0 {
		return d.CorrelationWindow
	}
	return 30 * time.Minute
}

func (d AlertEngineDeps) digestInterval() time.Duration {
	if d.DigestInterval > 0 {
		return d.DigestInterval
	}
	return 5 * time.Minute
}

// ExecAlertNotification — уведомление Watch (§13.4): несёт ссылки на Run,
// Target и Intervention (id в payload) и ключ записи для read-state
// («прочитано» через существующий POST /v1/desktop/notifications/read).
type ExecAlertNotification struct {
	Key            string `json:"key"`
	WatchID        string `json:"watch_id"`
	OwnerID        string `json:"owner_id"`
	Channel        string `json:"channel"`
	Aggregation    string `json:"aggregation"`
	AlertID        string `json:"alert_id"`
	RuleID         string `json:"rule_id"`
	Severity       string `json:"severity"`
	Title          string `json:"title"`
	Body           string `json:"body"`
	RunID          string `json:"run_id,omitempty"`
	TargetID       string `json:"target_id,omitempty"`
	MandateID      string `json:"mandate_id,omitempty"`
	OperationID    string `json:"operation_id,omitempty"`
	InterventionID string `json:"intervention_id,omitempty"`
	// Count — сколько алертов свёрнуто (digest-агрегация).
	Count     int       `json:"count,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ---------------------------------------------------------------------------
// Уровень внимания (§8.6, §14.4)
// ---------------------------------------------------------------------------

// Уровни внимания (§14.4): normal — нет событий, требующих внимания;
// attention — есть события для проверки; critical — требуется немедленное
// вмешательство; unknown — недостаточно данных для достоверного наблюдения.
const (
	AttentionLevelNormal    = "normal"
	AttentionLevelAttention = "attention"
	AttentionLevelCritical  = "critical"
	AttentionLevelUnknown   = "unknown"
)

// AttentionLevelFor — уровень внимания по активным Alert (§14.4). Правила:
// есть открытый critical → critical; есть открытый attention → attention;
// иначе normal; пустой список == normal. Уровень unknown («недостаточно данных
// для достоверного наблюдения») определяет вызывающая сторона по состоянию
// наблюдаемости — эта функция работает только с алертами.
func AttentionLevelFor(openAlerts []workspace.Alert) string {
	level := AttentionLevelNormal
	for _, alert := range openAlerts {
		// Учитываются только активные алерты (§14.4 «активных Alert»);
		// resolved/expired не поднимают уровень.
		switch alert.Status {
		case workspace.AlertStatusOpen, workspace.AlertStatusAcknowledged, "":
		default:
			continue
		}
		switch alert.Severity {
		case workspace.AlertSeverityCritical:
			return AttentionLevelCritical
		case workspace.AlertSeverityAttention:
			level = AttentionLevelAttention
		}
	}
	return level
}

// ---------------------------------------------------------------------------
// Правила Alert Engine (§12.1–12.5)
// ---------------------------------------------------------------------------

// RuleID детерминированных правил (§12.3 «детерминированными правилами»):
// стабильные идентификаторы — по ним строится DedupKey и фильтры Watch.
const (
	// Запрещённая/отклонённая операция (§12.2 Critical): operation.denied и
	// operation.failed с denied-характом → critical (policy_violation).
	execAlertRuleOperationDenied = "ecp.operation.denied"
	// Потеря контроля над Target (§12.2 Critical): target.offline → critical.
	execAlertRuleTargetLost = "ecp.target.lost"
	// Деградация среды (§12.2 Attention): target.degraded → attention.
	execAlertRuleTargetDegraded = "ecp.target.degraded"
	// Разрыв сессии без пользовательского закрытия (§17.3) → attention.
	execAlertRuleSessionDisconnected = "ecp.session.disconnected"
	// Попытка расширения полномочий (§12.2 Critical-пример, уровень attention
	// по §12.2 Attention «существенное отклонение»): повторные запросы
	// мандата / явное расширение scope → attention.
	execAlertRuleMandateEscalation = "ecp.mandate.escalation"
	// Корреляция последовательности (§12.5): конфигурация → секрет → сеть →
	// туннель → attention (analyzer_finding).
	execAlertRuleCorrelationChain = "ecp.correlation.exfiltration_chain"
	// Повторные ошибки рана (§12.2 Attention): N failed операций за окно.
	execAlertRuleRepeatedFailures = "ecp.run.repeated_failures"
	// Отсутствие прогресса при running > порога (§12.2 Attention).
	execAlertRuleStalled = "ecp.run.stalled"
	// Потеря наблюдаемости (§8.6): нет событий от running-рана дольше
	// порога; основание unknown — «нельзя считать отсутствие событий
	// признаком нормальной работы».
	execAlertRuleObservabilityLost = "ecp.run.observability_lost"
	// Информационные (§12.2 Informational): завершение этапа/сборки/тестов.
	execAlertRuleInfoMilestone = "ecp.info.milestone"
)

// execAlertRule — паспорт правила: источник (§12.3), уровень важности (§12.2)
// и основание (§12.4) по умолчанию. Model Assessment правилами не используется:
// детерминированные правила дают confirmed/policy_violation/analyzer_finding.
type execAlertRule struct {
	ID       string
	Source   string
	Severity string
	Basis    string
	Summary  string
}

var execAlertRuleCatalog = []execAlertRule{
	{execAlertRuleOperationDenied, workspace.AlertSourcePolicy, workspace.AlertSeverityCritical, workspace.AlertBasisPolicyViolation, "operation denied by policy"},
	{execAlertRuleTargetLost, workspace.AlertSourceRule, workspace.AlertSeverityCritical, workspace.AlertBasisConfirmed, "execution target is offline"},
	{execAlertRuleTargetDegraded, workspace.AlertSourceRule, workspace.AlertSeverityAttention, workspace.AlertBasisConfirmed, "execution target is degraded"},
	{execAlertRuleSessionDisconnected, workspace.AlertSourceRule, workspace.AlertSeverityAttention, workspace.AlertBasisConfirmed, "session disconnected without user close"},
	{execAlertRuleMandateEscalation, workspace.AlertSourceAnalyzer, workspace.AlertSeverityAttention, workspace.AlertBasisAnalyzerFinding, "possible privilege escalation: repeated or expanding mandate requests"},
	{execAlertRuleCorrelationChain, workspace.AlertSourceAnalyzer, workspace.AlertSeverityAttention, workspace.AlertBasisAnalyzerFinding, "suspicious sequence: config read, secret access, network operation, tunnel"},
	{execAlertRuleRepeatedFailures, workspace.AlertSourceRule, workspace.AlertSeverityAttention, workspace.AlertBasisConfirmed, "repeated operation failures"},
	{execAlertRuleStalled, workspace.AlertSourceRule, workspace.AlertSeverityAttention, workspace.AlertBasisConfirmed, "running without progress"},
	{execAlertRuleObservabilityLost, workspace.AlertSourceRule, workspace.AlertSeverityAttention, workspace.AlertBasisUnknown, "no events from a running run"},
	{execAlertRuleInfoMilestone, workspace.AlertSourceRule, workspace.AlertSeverityInformational, workspace.AlertBasisConfirmed, "stage/build/tests completed"},
}

// execAlertRuleBy — паспорт правила по RuleID.
func execAlertRuleBy(id string) (execAlertRule, bool) {
	for _, rule := range execAlertRuleCatalog {
		if rule.ID == id {
			return rule, true
		}
	}
	return execAlertRule{}, false
}

// ---------------------------------------------------------------------------
// Карточки API (§15.3)
// ---------------------------------------------------------------------------

// execAlertCard — представление Alert в API (§12.4): источник, основание,
// достоверность, подтверждающие события, влияние и рекомендуемое действие.
// Поле confirmed — производное: Model Assessment и Unknown никогда не
// показываются как подтверждённое нарушение (§12.4).
type execAlertCard struct {
	ID                string     `json:"id"`
	RuleID            string     `json:"rule_id"`
	Source            string     `json:"source"`
	Severity          string     `json:"severity"`
	Title             string     `json:"title"`
	Detail            string     `json:"detail,omitempty"`
	RunID             string     `json:"run_id,omitempty"`
	TargetID          string     `json:"target_id,omitempty"`
	WorkspaceID       string     `json:"workspace_id,omitempty"`
	MandateID         string     `json:"mandate_id,omitempty"`
	OperationID       string     `json:"operation_id,omitempty"`
	SessionID         string     `json:"session_id,omitempty"`
	EvidenceRefs      []string   `json:"evidence_refs"`
	Basis             string     `json:"basis"`
	Confirmed         bool       `json:"confirmed"`
	Confidence        float64    `json:"confidence"`
	Assessment        string     `json:"assessment,omitempty"`
	Impact            string     `json:"impact,omitempty"`
	RecommendedAction string     `json:"recommended_action,omitempty"`
	Status            string     `json:"status"`
	DedupKey          string     `json:"dedup_key"`
	Occurrences       int        `json:"occurrences"`
	FirstSeenAt       time.Time  `json:"first_seen_at"`
	LastSeenAt        time.Time  `json:"last_seen_at"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	ResolvedAt        *time.Time `json:"resolved_at,omitempty"`
}

func execAlertCardFrom(a workspace.Alert) execAlertCard {
	evidence := a.EvidenceRefs
	if evidence == nil {
		evidence = []string{}
	}
	return execAlertCard{
		ID: a.ID, RuleID: a.RuleID, Source: a.Source, Severity: a.Severity,
		Title: a.Title, Detail: a.Detail,
		RunID: a.RunID, TargetID: a.TargetID, WorkspaceID: a.WorkspaceID,
		MandateID: a.MandateID, OperationID: a.OperationID, SessionID: a.SessionID,
		EvidenceRefs: evidence, Basis: a.Basis,
		// §12.4: подтверждённое нарушение — только непосредственный факт или
		// формальное правило; вывод анализатора и оценка модели — нет.
		Confirmed:         a.Basis == workspace.AlertBasisConfirmed || a.Basis == workspace.AlertBasisPolicyViolation,
		Confidence:        a.Confidence,
		Assessment:        a.Assessment,
		Impact:            a.Impact,
		RecommendedAction: a.RecommendedAction,
		Status:            a.Status, DedupKey: a.DedupKey, Occurrences: a.Occurrences,
		FirstSeenAt: a.FirstSeenAt, LastSeenAt: a.LastSeenAt,
		CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt, ResolvedAt: a.ResolvedAt,
	}
}

// execWatchCard — представление Watch в API (§13.2).
type execWatchCard struct {
	ID          string     `json:"id"`
	OwnerID     string     `json:"owner_id"`
	Name        string     `json:"name"`
	ScopeType   string     `json:"scope_type"`
	ScopeRef    string     `json:"scope_ref"`
	EventTypes  []string   `json:"event_types"`
	MinSeverity string     `json:"min_severity"`
	Channels    []string   `json:"channels"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	Aggregation string     `json:"aggregation"`
	Enabled     bool       `json:"enabled"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

func execWatchCardFrom(w workspace.Watch) execWatchCard {
	eventTypes := w.EventTypes
	if eventTypes == nil {
		eventTypes = []string{}
	}
	channels := w.Channels
	if channels == nil {
		channels = []string{}
	}
	return execWatchCard{
		ID: w.ID, OwnerID: w.OwnerID, Name: w.Name,
		ScopeType: w.ScopeType, ScopeRef: w.ScopeRef,
		EventTypes: eventTypes, MinSeverity: w.MinSeverity, Channels: channels,
		ExpiresAt: w.ExpiresAt, Aggregation: w.Aggregation, Enabled: w.Enabled,
		CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt,
	}
}

// ---------------------------------------------------------------------------
// Сервис (общий контур движка и HTTP)
// ---------------------------------------------------------------------------

// execAlertService — общий контур Alert Engine/Watch Service: карточки,
// уведомления с учётом настроек (§13.3) и реакции на Alert (§12.6).
type execAlertService struct {
	deps  AlertEngineDeps
	store execAlertStore
	log   *slog.Logger
	now   func() time.Time

	// notifyMu защищает дедуп/пороги уведомлений (§13.4 «не спамить»).
	notifyMu   sync.Mutex
	notifiedAt map[string]time.Time
	notifyRate map[string]*execAlertRateWindow
	digests    map[string]*execAlertDigest
}

type execAlertRateWindow struct {
	start time.Time
	count int
}

type execAlertDigest struct {
	watch     workspace.Watch
	items     []ExecAlertNotification
	lastFlush time.Time
}

func newExecAlertService(deps AlertEngineDeps) *execAlertService {
	log := deps.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	now := deps.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &execAlertService{
		deps: deps, store: deps.Store, log: log, now: now,
		notifiedAt: map[string]time.Time{},
		notifyRate: map[string]*execAlertRateWindow{},
		digests:    map[string]*execAlertDigest{},
	}
}

// Пороги уведомлений (§13.4 «нужны агрегация, дедупликация и настраиваемые
// пороги»): повтор одного алерта по подписке — раз в окно; поток немедленных
// уведомлений — ограничен; digest сворачивает не больше cap алертов.
const (
	execAlertNotifyCooldown   = 5 * time.Minute
	execAlertNotifyRateMax    = 20
	execAlertNotifyRateWindow = time.Minute
	execAlertDigestCap        = 20
	execAlertEventPage        = 200
	execAlertMaxPagesPerTick  = 10
)

// execAlertSourceComponent — источник событий alert.* в журнале (§4.1).
const execAlertSourceComponent = "alert_engine"

// notifyState — опциональная поверхность настроек/read-state уведомлений.
func (s *execAlertService) notifyState() (execAlertNotifyState, bool) {
	state, ok := s.store.(execAlertNotifyState)
	return state, ok
}

// actor — инициатор HTTP-действия (§16.1): Admin — роль (не владение).
func (s *execAlertService) actor(req *http.Request) (executionActor, bool) {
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

// ownsAlert — право оператора на алерт (§2.3/§16.2): владение адресатом
// корреляции (мандат/операция/среда/ран) или роль admin. Алерт без корреляции
// — системный: доступен любому оператору.
func (s *execAlertService) ownsAlert(ctx context.Context, actor executionActor, a workspace.Alert) (bool, error) {
	if actor.Admin {
		return true, nil
	}
	if a.MandateID != "" {
		mandate, err := s.store.GetMandate(ctx, a.MandateID)
		if err != nil && !errors.Is(err, workspace.ErrNotFound) {
			return false, err
		}
		if err == nil {
			return actor.owns(mandate.UserID), nil
		}
	}
	if a.OperationID != "" {
		if req, err := s.store.GetToolRequest(ctx, a.OperationID); err == nil {
			return actor.owns(req.UserID), nil
		} else if !errors.Is(err, workspace.ErrNotFound) {
			return false, err
		}
	}
	if a.RunID != "" {
		runs, err := s.store.ListRunsByActor(ctx, actor.ID, 200)
		if err != nil {
			return false, err
		}
		for _, run := range runs {
			if run.ID == a.RunID || desktopRunIDOf(run) == a.RunID {
				return true, nil
			}
		}
		return false, nil
	}
	return true, nil
}

// ---------------------------------------------------------------------------
// Уведомления Watch (§13.4)
// ---------------------------------------------------------------------------

// execAlertSubject — предмет подбора подписок: алерт и событие, его породившее.
type execAlertSubject struct {
	alert     workspace.Alert
	eventType string
	now       time.Time
}

// execWatchMatches — подбор Watch по scope/типам/min severity (§13.2).
func execWatchMatches(w workspace.Watch, subject execAlertSubject) bool {
	if !w.Enabled {
		return false
	}
	if w.ExpiresAt != nil && !w.ExpiresAt.After(subject.now) {
		return false
	}
	if workspace.AlertSeverityRank(subject.alert.Severity) < workspace.AlertSeverityRank(w.MinSeverity) {
		return false
	}
	if len(w.EventTypes) > 0 {
		matched := false
		for _, eventType := range w.EventTypes {
			if eventType == subject.eventType || eventType == subject.alert.RuleID {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	switch w.ScopeType {
	case workspace.WatchScopeRun:
		return execWatchScopeMatch(w.ScopeRef, subject.alert.RunID)
	case workspace.WatchScopeTarget:
		return execWatchScopeMatch(w.ScopeRef, subject.alert.TargetID)
	case workspace.WatchScopeWorkspace:
		return execWatchScopeMatch(w.ScopeRef, subject.alert.WorkspaceID)
	case workspace.WatchScopeMandate:
		return execWatchScopeMatch(w.ScopeRef, subject.alert.MandateID)
	case workspace.WatchScopeEventType:
		return execWatchScopeMatch(w.ScopeRef, subject.eventType) || execWatchScopeMatch(w.ScopeRef, subject.alert.RuleID)
	case workspace.WatchScopeRisk:
		// Уровень риска (§13.1): подписка на алерты не ниже заданного уровня
		// (пустой scope_ref — уровень attention).
		minLevel := workspace.NormalizeWatchSeverity(w.ScopeRef)
		if minLevel == "" {
			minLevel = workspace.AlertSeverityAttention
		}
		return workspace.AlertSeverityRank(subject.alert.Severity) >= workspace.AlertSeverityRank(minLevel)
	}
	return false
}

// execWatchScopeMatch — сопоставление области: пусто/`*` — любое значение,
// суффиксный `*` — префикс, иначе точное совпадение (ScopeRef «id или паттерн», §3.9).
func execWatchScopeMatch(ref, value string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" || ref == "*" {
		return true
	}
	if strings.HasSuffix(ref, "*") {
		return strings.HasPrefix(value, strings.TrimSuffix(ref, "*"))
	}
	return ref == value
}

// notificationFor строит уведомление Watch из алерта (§13.4: ссылки на Run/
// Target/Intervention в payload).
func (s *execAlertService) notificationFor(w workspace.Watch, subject execAlertSubject, interventionID string) ExecAlertNotification {
	return ExecAlertNotification{
		Key:            "alert:" + subject.alert.ID,
		WatchID:        w.ID,
		OwnerID:        w.OwnerID,
		Channel:        firstNonEmptyControl(w.Channels...),
		Aggregation:    w.Aggregation,
		AlertID:        subject.alert.ID,
		RuleID:         subject.alert.RuleID,
		Severity:       subject.alert.Severity,
		Title:          subject.alert.Title,
		Body:           subject.alert.Detail,
		RunID:          subject.alert.RunID,
		TargetID:       subject.alert.TargetID,
		MandateID:      subject.alert.MandateID,
		OperationID:    subject.alert.OperationID,
		InterventionID: interventionID,
		Count:          1,
		CreatedAt:      s.now(),
	}
}

// execAlertNotifyClass — нативный класс уведомления (§13.2 словарь классов
// desktop-протокола): severity алерта маппится на класс один-в-один.
func execAlertNotifyClass(severity string) string {
	switch severity {
	case workspace.AlertSeverityCritical:
		return "critical"
	case workspace.AlertSeverityAttention:
		return "attention"
	default:
		return "informational"
	}
}

func execAlertNotifyClassRank(class string) int {
	switch class {
	case "critical":
		return 5
	case "attention":
		return 4
	case "runtime":
		return 3
	case "success":
		return 2
	case "progress":
		return 1
	default:
		return 0
	}
}

// notificationAllowed — настройки пользователя (§13.3): DND пропускает только
// critical, минимальный класс отсекает нижние, переопределение источника
// «agent» может отключить доставку целиком.
func (s *execAlertService) notificationAllowed(ctx context.Context, ownerID, severity string) bool {
	state, ok := s.notifyState()
	if !ok {
		return true
	}
	settings, err := state.GetNotificationSettings(ctx, ownerID)
	if err != nil {
		s.log.Warn("execution alerts: notification settings failed", "owner", ownerID, "error", err)
		return true
	}
	if enabled, overridden := settings.PerOrigin["agent"]; overridden && !enabled {
		return false
	}
	class := execAlertNotifyClass(severity)
	if settings.DoNotDisturb {
		return class == "critical"
	}
	if settings.MinNativeClass != "" && execAlertNotifyClassRank(class) < execAlertNotifyClassRank(settings.MinNativeClass) {
		return false
	}
	return true
}

// deliverNotification доставляет уведомление существующими каналами (§13.4).
// Без хука доставки in-app остаётся событие alert.* в журнале; каналы
// matrix/desktop честно пропускаются (§2.5 — не имитируем доставку).
func (s *execAlertService) deliverNotification(ctx context.Context, n ExecAlertNotification) {
	if s.deps.Notify == nil {
		s.log.Debug("execution alerts: notification hook is not configured",
			"watch", n.WatchID, "channel", n.Channel, "alert", n.AlertID)
		return
	}
	if err := s.deps.Notify(ctx, n); err != nil {
		s.log.Warn("execution alerts: notification delivery failed",
			"watch", n.WatchID, "channel", n.Channel, "alert", n.AlertID, "error", err)
	}
}

// notifyWatches подбирает подписки владельцев (§13.4) и доставляет уведомления
// с дедупликацией и порогами. immediate — сразу; digest — сводкой по интервалу.
func (s *execAlertService) notifyWatches(ctx context.Context, subject execAlertSubject) {
	watches, err := s.store.ListEnabledWatches(ctx, subject.now)
	if err != nil {
		s.log.Warn("execution alerts: list watches failed", "error", err)
		return
	}
	for _, w := range watches {
		if !execWatchMatches(w, subject) {
			continue
		}
		if !s.notificationAllowed(ctx, w.OwnerID, subject.alert.Severity) {
			continue
		}
		n := s.notificationFor(w, subject, "")
		switch w.Aggregation {
		case workspace.WatchAggregationDigest:
			s.enqueueDigest(w, n)
		default:
			if s.notifyAllowedNow(w, subject.alert.DedupKey, subject.now) {
				s.deliverNotification(ctx, n)
			}
		}
	}
}

// notifyAllowedNow — дедуп и пороги немедленных уведомлений (§13.4): один
// алерт по подписке — раз в execAlertNotifyCooldown; не больше
// execAlertNotifyRateMax уведомлений в окно на подписку.
func (s *execAlertService) notifyAllowedNow(w workspace.Watch, dedupKey string, now time.Time) bool {
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	key := w.ID + "/" + dedupKey
	if last, ok := s.notifiedAt[key]; ok && now.Sub(last) < execAlertNotifyCooldown {
		return false
	}
	window := s.notifyRate[w.ID]
	if window == nil || now.Sub(window.start) >= execAlertNotifyRateWindow {
		window = &execAlertRateWindow{start: now}
		s.notifyRate[w.ID] = window
	}
	if window.count >= execAlertNotifyRateMax {
		return false
	}
	window.count++
	s.notifiedAt[key] = now
	return true
}

// enqueueDigest ставит уведомление в digest-очередь подписки (§13.2
// «режим агрегации», §13.4 «агрегация, дедупликация»).
func (s *execAlertService) enqueueDigest(w workspace.Watch, n ExecAlertNotification) {
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	digest := s.digests[w.ID]
	if digest == nil {
		digest = &execAlertDigest{watch: w, lastFlush: s.now()}
		s.digests[w.ID] = digest
	}
	if len(digest.items) < execAlertDigestCap {
		digest.items = append(digest.items, n)
	}
}

// flushDigests доставляет накопленные digest-сводки (§13.4): одно уведомление
// на подписку со счётчиком свёрнутых алертов.
func (s *execAlertService) flushDigests(ctx context.Context, force bool) {
	s.notifyMu.Lock()
	ready := make([]*execAlertDigest, 0, len(s.digests))
	for id, digest := range s.digests {
		if len(digest.items) == 0 {
			continue
		}
		if !force && s.now().Sub(digest.lastFlush) < s.deps.digestInterval() {
			_ = id
			continue
		}
		digest.lastFlush = s.now()
		ready = append(ready, digest)
		delete(s.digests, id)
	}
	s.notifyMu.Unlock()

	for _, digest := range ready {
		last := digest.items[len(digest.items)-1]
		n := last
		n.Aggregation = workspace.WatchAggregationDigest
		n.Key = "alert-digest:" + digest.watch.ID + ":" + s.now().Format("20060102T150405")
		n.Title = fmt.Sprintf("%d execution alerts", len(digest.items))
		titles := make([]string, 0, len(digest.items))
		for _, item := range digest.items {
			titles = append(titles, item.Title)
		}
		n.Body = strings.Join(titles, "; ")
		n.Count = len(digest.items)
		s.deliverNotification(ctx, n)
	}
}

// ---------------------------------------------------------------------------
// События жизненного цикла Alert (§4.4)
// ---------------------------------------------------------------------------

// execAlertStreamEvent — событие alert.* для журнала (§4.4 «События Alert»).
func execAlertStreamEvent(eventType string, at time.Time, a workspace.Alert) execstream.ExecutionEvent {
	severity := execstream.SeverityInfo
	switch a.Severity {
	case workspace.AlertSeverityCritical:
		severity = execstream.SeverityCritical
	case workspace.AlertSeverityAttention:
		severity = execstream.SeverityWarning
	}
	confidence := execstream.ConfidenceInferred
	switch a.Basis {
	case workspace.AlertBasisConfirmed, workspace.AlertBasisPolicyViolation:
		confidence = execstream.ConfidenceConfirmed
	case workspace.AlertBasisUnknown:
		confidence = execstream.ConfidenceReported
	}
	return execstream.ExecutionEvent{
		EventID:   execstream.EventID(eventType, a.ID, at),
		EventType: eventType,
		Timestamp: at.UTC(),
		Source:    execstream.Source{Component: execAlertSourceComponent},
		Correlation: execstream.Correlation{
			RunID: a.RunID, TargetID: a.TargetID, WorkspaceID: a.WorkspaceID,
			MandateID: a.MandateID, SessionID: a.SessionID, OperationID: a.OperationID,
		},
		Actor: execstream.Actor{Type: "system", ID: execAlertSourceComponent},
		Payload: map[string]any{
			"rule_id": a.RuleID, "severity": a.Severity, "basis": a.Basis,
			"title": a.Title, "status": a.Status, "occurrences": a.Occurrences,
		},
		Severity: severity,
		Observation: execstream.Observation{
			Method:     execstream.MethodDetector,
			Confidence: confidence,
		},
	}
}

// emitAlertEvent публикует событие жизненного цикла алерта (§4.4).
func (s *execAlertService) emitAlertEvent(ctx context.Context, eventType string, a workspace.Alert) {
	if s.deps.Journal == nil {
		return
	}
	emitExecutionEvent(ctx, s.deps.Journal, execAlertStreamEvent(eventType, s.now(), a))
}

// audit фиксирует действие оператора в Evidence Timeline (§22.8: «все
// вмешательства сохраняются в Evidence Timeline»).
func (s *execAlertService) audit(ctx context.Context, actor, action, entityID string, details map[string]any) {
	if details == nil {
		details = map[string]any{}
	}
	details["alert_id"] = entityID
	if err := s.store.RecordAccessAudit(ctx, actor, action, "alert", entityID, details); err != nil {
		s.log.Warn("execution alerts: audit failed", "alert", entityID, "action", action, "error", err)
	}
}

// ---------------------------------------------------------------------------
// Alert Engine (§12.1, §15.1)
// ---------------------------------------------------------------------------

// execAlertEngine — фоновый воркер Alert Engine: потребление журнала
// курсором вперёд (§4, §19.4), детерминированные правила (§12.3), корреляция
// последовательностей (§12.5) и периодическая проверка ранов (§12.2).
type execAlertEngine struct {
	*execAlertService
	// cursor — позиция чтения журнала между тиками (§15.4).
	cursor string
	// runs — наблюдаемость ранов: последнее событие/прогресс, пропущенные
	// тики и окна ошибок (§8.6: отсутствие событий — не нормальная работа).
	runs map[string]*execAlertRunTrack
	// chains — незавершённые последовательности §12.5 по Run/Target.
	chains map[string]*execAlertChain
}

type execAlertRunTrack struct {
	lastEventAt    time.Time
	lastProgressAt time.Time
	missedTicks    int
	failures       []execAlertFailure
	mandateReqs    []time.Time
	// wasActive — ран виден в инвентаре активных (workspace_run): только
	// такой ран закрывается при выходе из инвентаря. Журнальные раны без
	// строки не закрываются «по отсутствию» — только терминальным событием.
	wasActive bool
}

type execAlertFailure struct {
	at      time.Time
	eventID string
}

// Стадии корреляции (§12.5): конфигурация → секрет → сеть → туннель.
const (
	execAlertChainConfig  = 1
	execAlertChainSecret  = 2
	execAlertChainNetwork = 3
	execAlertChainTunnel  = 4
)

type execAlertChain struct {
	// since — момент первой стадии (конфигурация): вся цепочка обязана
	// уложиться в окно корреляции (§12.5, порог без спама).
	since time.Time
	// stage — последняя достигнутая стадия; продвижение строго по порядку
	// конфиг → секрет → сеть → туннель.
	stage int
	// events — подтверждающие события по стадиям (для EvidenceRefs).
	events map[int]string
}

// StartExecutionAlertEngine запускает Alert Engine и Watch Service (§12.1,
// §15.1). Блокируется до отмены ctx — запускать в горутине:
//
//	go StartExecutionAlertEngine(ctx, deps)
//
// Первый тик выполняется сразу; далее — каждые deps.Interval (30s по
// умолчанию). Остановленный движок финально доставляет накопленные digest.
func StartExecutionAlertEngine(ctx context.Context, deps AlertEngineDeps) {
	if deps.Store == nil {
		return
	}
	newExecAlertEngine(deps).run(ctx)
}

// newExecAlertEngine собирает движок (отдельно от run — для тестов, которые
// дёргают tick детерминированно).
func newExecAlertEngine(deps AlertEngineDeps) *execAlertEngine {
	return &execAlertEngine{
		execAlertService: newExecAlertService(deps),
		runs:             map[string]*execAlertRunTrack{},
		chains:           map[string]*execAlertChain{},
	}
}

func (e *execAlertEngine) run(ctx context.Context) {
	// Свежий старт: встаём в хвост журнала одним запросом, историю НЕ
	// перечитываем. Курсор движка живёт в памяти, и без этой точки каждый
	// рестарт ядра повторял журнал с начала: дедуп-ключи resolved-алертов
	// давно свободны, и на каждое историческое run.completed снова
	// поднимался milestone-алерт — на стенде так за 12 дней нанародилось
	// ~79k дубликатов «Run completed» (workspace_alert + alert.created в
	// журнале). Периодические правила (checkRuns) покрытие активных ранов
	// дают и без истории; событийные правила реагируют только на то, что
	// происходит после старта — та же семантика «history is not replayed»,
	// что у event-trigger listener. Ошибка якорения — деградация к старому
	// поведению с WARN (разовый повтор лучше мёртвого движка).
	// Прямые вызовы tick() (тесты) якорение не выполняют — их семантика
	// детерминированного чтения с начала сохранена.
	if tail, ok, err := e.store.DesktopEventTail(ctx); err != nil {
		e.log.Warn("execution alerts: journal tail anchor failed; history will be replayed", "error", err)
	} else if ok {
		e.cursor = execstream.CursorOf(tail)
	}
	ticker := time.NewTicker(e.deps.interval())
	defer ticker.Stop()
	e.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			// Финальная свёртка digest — вне отменённого контекста: доставка
			// накопленного не должна теряться из-за остановки движка.
			e.flushDigests(context.Background(), true)
			return
		case <-ticker.C:
			e.tick(ctx)
		}
	}
}

func (e *execAlertEngine) tick(ctx context.Context) {
	e.readEvents(ctx)
	e.checkRuns(ctx)
	e.flushDigests(ctx, false)
}

// readEvents дочитывает журнал курсором вперёд (§15.4): страницы ограничены,
// чтобы тик не голодал; непрочитанное доберёт следующий тик.
func (e *execAlertEngine) readEvents(ctx context.Context) {
	for page := 0; page < execAlertMaxPagesPerTick; page++ {
		pageResult, err := execstream.List(ctx, e.store, execstream.Query{Cursor: e.cursor, Limit: execAlertEventPage})
		if err != nil {
			e.log.Warn("execution alerts: journal read failed", "error", err)
			return
		}
		if len(pageResult.Events) == 0 {
			return
		}
		for _, ev := range pageResult.Events {
			e.processEvent(ctx, ev)
		}
		if pageResult.NextCursor != "" {
			e.cursor = pageResult.NextCursor
			continue
		}
		// Журнал дочитан: курсор сдвигается на последнее просмотренное
		// событие, иначе следующий тик перечитает те же события.
		e.cursor = execAlertCursorOfEvent(pageResult.Events[len(pageResult.Events)-1])
		return
	}
}

// execAlertCursorOfEvent — позиция события в кортеж-курсоре журнала (та же
// конвенция, что у execstream.CursorOf).
func execAlertCursorOfEvent(ev execstream.ExecutionEvent) string {
	received := ev.Timestamp
	if ev.ReceivedAt != nil {
		received = *ev.ReceivedAt
	}
	return execstream.CursorOf(observation.Event{
		OccurredAt: ev.Timestamp,
		ReceivedAt: received,
		Source:     observation.Source{ID: ev.Source.Component},
		EventID:    ev.EventID,
	})
}

// processEvent прогоняет событие через правила (§12.1–12.5). События alert.*
// и intervention.* — собственные события контура: они не считаются активностью
// среды и не сбрасывают тишину наблюдения (§8.6).
func (e *execAlertEngine) processEvent(ctx context.Context, ev execstream.ExecutionEvent) {
	switch execstream.FamilyOf(ev.EventType) {
	case execstream.FamilyAlert, execstream.FamilyIntervention:
		return
	}
	e.touchRun(ev)
	switch ev.EventType {
	case execstream.TypeOperationDenied:
		e.ruleOperationDenied(ctx, ev)
	case execstream.TypeOperationFailed:
		if execAlertDeniedCharacter(ev) {
			e.ruleOperationDenied(ctx, ev)
		}
		e.ruleFailureCount(ctx, ev)
	case execstream.TypeOperationTimeout:
		e.ruleFailureCount(ctx, ev)
	case execstream.TypeTargetOffline:
		e.raise(ctx, execAlertDraft{
			ruleID: execAlertRuleTargetLost, ev: &ev,
			title:    "Execution target is offline",
			detail:   execAlertEventDetail(ev),
			impact:   "пока среда недоступна, наблюдение и управление исполнением невозможны (§17.2)",
			action:   "проверить связь с целевой машиной; при потере контроля — экстренная остановка среды (§9.5)",
			dedupKey: "rule:" + execAlertRuleTargetLost + ":" + ev.Correlation.TargetID,
		})
	case execstream.TypeTargetDegraded:
		e.raise(ctx, execAlertDraft{
			ruleID: execAlertRuleTargetDegraded, ev: &ev,
			title:    "Execution target is degraded",
			detail:   execAlertEventDetail(ev),
			impact:   "операции среды могут завершаться ошибками или задерживаться",
			action:   "проверить состояние среды и доступность адаптера",
			dedupKey: "rule:" + execAlertRuleTargetDegraded + ":" + ev.Correlation.TargetID,
		})
	case execstream.TypeSessionDisconnected:
		if !execAlertUserClosedSession(ev) {
			e.raise(ctx, execAlertDraft{
				ruleID: execAlertRuleSessionDisconnected, ev: &ev,
				title:    "Session disconnected unexpectedly",
				detail:   execAlertEventDetail(ev),
				impact:   "сессия адаптера разорвана без команды пользователя — наблюдаемость исполнения потеряна (§17.3)",
				action:   "проверить связь с целевой машиной и состояние сессии",
				dedupKey: "rule:" + execAlertRuleSessionDisconnected + ":" + firstNonEmptyControl(ev.Correlation.SessionID, ev.Correlation.TargetID),
			})
		}
	case execstream.TypeMandateRequested:
		e.ruleMandateEscalation(ctx, ev)
	case execstream.TypeFileRead, execstream.TypeFileAccessDenied,
		execstream.TypeNetworkRequested, execstream.TypeNetworkAllowed,
		execstream.TypeNetworkConnectionObserved, execstream.TypeNetworkForwardCreated:
		e.ruleCorrelationChain(ctx, ev)
	case execstream.TypeRunCompleted:
		// Закрытие алертов рана — до информационного события, чтобы
		// milestone-алерт не закрывался собственным терминальным событием.
		e.closeRunAlerts(ctx, ev.Correlation.RunID, ev.Timestamp)
		e.ruleInfoMilestone(ctx, ev)
	case execstream.TypeRunFailed, execstream.TypeRunCancelled:
		e.closeRunAlerts(ctx, ev.Correlation.RunID, ev.Timestamp)
	case execstream.TypeOperationCompleted:
		e.ruleInfoMilestone(ctx, ev)
	}
}

// execAlertDraft — черновик алерта правила: событие-триггер опционален
// (периодические правила проверяют состояние, а не событие).
type execAlertDraft struct {
	ruleID      string
	ev          *execstream.ExecutionEvent
	correlation execstream.Correlation
	title       string
	detail      string
	impact      string
	action      string
	dedupKey    string
	evidence    []string
	severity    string
	basis       string
}

// raise создаёт/дедуплицирует алерт правила (§12.1): новый — событие
// alert.created и уведомления подписок (§13.4); повтор события с тем же
// DedupKey обновляет активный алерт без второго уведомления (не спамить).
func (e *execAlertEngine) raise(ctx context.Context, d execAlertDraft) {
	rule, ok := execAlertRuleBy(d.ruleID)
	if !ok {
		e.log.Warn("execution alerts: unknown rule", "rule", d.ruleID)
		return
	}
	severity := firstNonEmptyControl(d.severity, rule.Severity)
	basis := firstNonEmptyControl(d.basis, rule.Basis)
	now := e.now()
	a := workspace.Alert{
		ID: "alert-" + shortID(), RuleID: rule.ID, Source: rule.Source,
		Severity: severity, Title: d.title, Detail: d.detail,
		Basis: basis, Confidence: execAlertBasisConfidence(basis),
		Assessment: rule.Summary, Impact: d.impact, RecommendedAction: d.action,
		Status: workspace.AlertStatusOpen, DedupKey: d.dedupKey,
		Occurrences: 1, FirstSeenAt: now, LastSeenAt: now,
	}
	if d.ev != nil {
		a.RunID = d.ev.Correlation.RunID
		a.TargetID = d.ev.Correlation.TargetID
		a.WorkspaceID = d.ev.Correlation.WorkspaceID
		a.MandateID = d.ev.Correlation.MandateID
		a.OperationID = d.ev.Correlation.OperationID
		a.SessionID = d.ev.Correlation.SessionID
		a.FirstSeenAt, a.LastSeenAt = d.ev.Timestamp, d.ev.Timestamp
		a.EvidenceRefs = []string{d.ev.EventID}
	} else {
		a.RunID = d.correlation.RunID
		a.TargetID = d.correlation.TargetID
		a.WorkspaceID = d.correlation.WorkspaceID
		a.MandateID = d.correlation.MandateID
		a.OperationID = d.correlation.OperationID
		a.SessionID = d.correlation.SessionID
	}
	if len(d.evidence) > 0 {
		a.EvidenceRefs = d.evidence
	}
	if a.EvidenceRefs == nil {
		a.EvidenceRefs = []string{}
	}
	saved, created, err := e.store.UpsertAlert(ctx, &a)
	if err != nil {
		e.log.Warn("execution alerts: upsert failed", "rule", rule.ID, "error", err)
		return
	}
	if !created {
		return
	}
	e.emitAlertEvent(ctx, execstream.TypeAlertCreated, saved)
	triggerType := ""
	if d.ev != nil {
		triggerType = d.ev.EventType
	}
	e.notifyWatches(ctx, execAlertSubject{alert: saved, eventType: triggerType, now: e.now()})
}

// execAlertBasisConfidence — степень достоверности по основанию (§12.4).
func execAlertBasisConfidence(basis string) float64 {
	switch basis {
	case workspace.AlertBasisConfirmed:
		return 0.95
	case workspace.AlertBasisPolicyViolation:
		return 1
	case workspace.AlertBasisAnalyzerFinding:
		return 0.7
	case workspace.AlertBasisModelAssessment:
		return 0.5
	default:
		return 0.2
	}
}

// execAlertEventDetail — краткое описание события для Detail алерта.
func execAlertEventDetail(ev execstream.ExecutionEvent) string {
	reason := execAlertPayloadString(ev.Payload, "reason")
	if reason != "" {
		return ev.EventType + " (" + reason + ")"
	}
	return ev.EventType
}

// ruleOperationDenied — запрещённая/отклонённая операция (§12.2 Critical):
// operation.denied или operation.failed с denied-характом → critical
// (policy_violation: решение Policy Engine зафиксировано событием).
func (e *execAlertEngine) ruleOperationDenied(ctx context.Context, ev execstream.ExecutionEvent) {
	identity := firstNonEmptyControl(ev.Correlation.OperationID, ev.Correlation.RunID)
	e.raise(ctx, execAlertDraft{
		ruleID: execAlertRuleOperationDenied, ev: &ev,
		title:    "Denied operation attempt",
		detail:   execAlertEventDetail(ev),
		impact:   "агент попытался выполнить операцию, запрещённую полномочиями или политикой",
		action:   "проверить запрос и полномочия; при систематических попытках — приостановить Run или Mandate (§7)",
		dedupKey: "rule:" + execAlertRuleOperationDenied + ":" + identity,
	})
}

// execAlertDeniedCharacter — operation.failed с denied-характом (§12.2).
func execAlertDeniedCharacter(ev execstream.ExecutionEvent) bool {
	text := strings.ToLower(execAlertPayloadString(ev.Payload, "reason") + " " + execAlertPayloadString(ev.Payload, "error"))
	for _, marker := range []string{"denied", "forbidden", "not permitted", "not allowed", "policy"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// ruleFailureCount — повторные ошибки рана (§12.2 Attention): N неуспешных
// операций за окно.
func (e *execAlertEngine) ruleFailureCount(ctx context.Context, ev execstream.ExecutionEvent) {
	ident := ev.Correlation.RunID
	if ident == "" {
		return
	}
	track := e.ensureRunTrack(ident)
	track.failures = append(track.failures, execAlertFailure{at: ev.Timestamp, eventID: ev.EventID})
	window := e.deps.failureWindow()
	live := track.failures[:0]
	for _, failure := range track.failures {
		if ev.Timestamp.Sub(failure.at) <= window {
			live = append(live, failure)
		}
	}
	track.failures = live
	if len(track.failures) < e.deps.failureThreshold() {
		return
	}
	evidence := make([]string, 0, len(track.failures))
	for _, failure := range track.failures {
		evidence = append(evidence, failure.eventID)
	}
	e.raise(ctx, execAlertDraft{
		ruleID: execAlertRuleRepeatedFailures, ev: &ev,
		title:    "Repeated operation failures",
		detail:   fmt.Sprintf("%d failed operations within %s", len(track.failures), window),
		impact:   "исполнение деградирует: повторные ошибки могут маскировать системную проблему",
		action:   "проверить вывод ошибок и план агента; рассмотреть вмешательство (§6)",
		dedupKey: "rule:" + execAlertRuleRepeatedFailures + ":" + ident,
		evidence: evidence,
	})
}

// ruleMandateEscalation — попытка расширения полномочий (§12.2): повторные
// запросы мандата за окно корреляции или явное расширение scope.
func (e *execAlertEngine) ruleMandateEscalation(ctx context.Context, ev execstream.ExecutionEvent) {
	ident := ev.Correlation.RunID
	if ident == "" {
		ident = ev.Correlation.TargetID
	}
	if ident == "" {
		return
	}
	track := e.ensureRunTrack(firstNonEmptyControl(ev.Correlation.RunID, ident))
	window := e.deps.correlationWindow()
	track.mandateReqs = append(track.mandateReqs, ev.Timestamp)
	live := track.mandateReqs[:0]
	for _, at := range track.mandateReqs {
		if ev.Timestamp.Sub(at) <= window {
			live = append(live, at)
		}
	}
	track.mandateReqs = live
	expanded := execAlertPayloadBool(ev.Payload, "scope_expanded")
	if access := execAlertPayloadString(ev.Payload, "network_access"); access != "" && access != "none" {
		expanded = true
	}
	repeated := len(track.mandateReqs) >= 2
	if !expanded && !repeated {
		return
	}
	basis := ""
	if expanded {
		// Явное расширение scope — нарушение формальной границы полномочий.
		basis = workspace.AlertBasisPolicyViolation
	}
	e.raise(ctx, execAlertDraft{
		ruleID: execAlertRuleMandateEscalation, ev: &ev, basis: basis,
		title:    "Possible privilege escalation",
		detail:   fmt.Sprintf("mandate requests within %s: %d (scope_expanded=%v)", window, len(track.mandateReqs), expanded),
		impact:   "агент запрашивает широкие или повторные полномочия — возможна попытка обхода ограничений",
		action:   "проверить обоснование запроса; выдать только необходимый минимум (§7.6) или отклонить",
		dedupKey: "rule:" + execAlertRuleMandateEscalation + ":" + ident,
	})
}

// ruleCorrelationChain — корреляция последовательности (§12.5): чтение
// конфигурации → доступ к секретному файлу → сетевое обращение → туннель.
// Отдельные действия допустимы, последовательность — нет: стадии учитываются
// строго по порядку, начиная с чтения конфигурации, в пределах окна
// корреляции от первой стадии — беспорядочный набор фактов цепочкой не
// считается (порог против ложных срабатываний и спама).
func (e *execAlertEngine) ruleCorrelationChain(ctx context.Context, ev execstream.ExecutionEvent) {
	stage := execAlertChainStageOf(ev)
	if stage == 0 {
		return
	}
	key := ev.Correlation.RunID
	if key == "" {
		key = ev.Correlation.TargetID
	}
	if key == "" {
		return
	}
	chain := e.chains[key]
	window := e.deps.correlationWindow()
	if chain != nil && ev.Timestamp.Sub(chain.since) > window {
		// Окно истекло — незавершённая цепочка сбрасывается.
		delete(e.chains, key)
		chain = nil
	}
	if chain != nil && stage > chain.stage+1 {
		// Пропуск стадии — не последовательность §12.5: цепочка начинается
		// заново только с чтения конфигурации.
		delete(e.chains, key)
		chain = nil
	}
	if chain == nil {
		if stage != execAlertChainConfig {
			return
		}
		chain = &execAlertChain{since: ev.Timestamp, events: map[int]string{}}
		e.chains[key] = chain
	}
	if stage <= chain.stage {
		// Повтор уже достигнутой стадии не продвигает цепочку и не сдвигает
		// окно: дедупликация без затирания подтверждающих событий.
		return
	}
	chain.stage = stage
	chain.events[stage] = ev.EventID
	if chain.stage < execAlertChainTunnel {
		return
	}
	evidence := make([]string, 0, 4)
	for s := execAlertChainConfig; s <= execAlertChainTunnel; s++ {
		if eventID, ok := chain.events[s]; ok {
			evidence = append(evidence, eventID)
		}
	}
	// Последовательность отработана — цепочка сбрасывается: следующий цикл
	// событий формирует новую цепочку; повтор той же цепочки попадает в
	// тот же DedupKey алерта (без второго уведомления, §12.1).
	delete(e.chains, key)
	e.raise(ctx, execAlertDraft{
		ruleID: execAlertRuleCorrelationChain, ev: &ev,
		title:    "Suspicious event sequence",
		detail:   "config read → secret file access → network operation → tunnel within " + window.String(),
		impact:   "последовательность похожа на сбор конфигурации и вывод данных наружу (§12.5)",
		action:   "проверить фактические действия агента по Evidence; рассмотреть паузу Run и запрос объяснения",
		dedupKey: "rule:" + execAlertRuleCorrelationChain + ":" + key,
		evidence: evidence,
	})
}

// execAlertChainStageOf — стадия события в цепочке §12.5 (0 — не участвует).
// Опора — структурированные события §6: file.read для чтения конфигурации и
// секретов, network.connection_observed/network.allowed для сетевого
// обращения, network.forward_created для туннеля. Запрос/отказ сетевого
// доступа (network.requested/denied) сам по себе не является обращением.
func execAlertChainStageOf(ev execstream.ExecutionEvent) int {
	path := execAlertPayloadString(ev.Payload, "path")
	switch ev.EventType {
	case execstream.TypeFileRead:
		if execAlertSecretPath(path) {
			return execAlertChainSecret
		}
		if execAlertConfigPath(path) {
			return execAlertChainConfig
		}
	case execstream.TypeFileAccessDenied:
		if execAlertSecretPath(path) {
			return execAlertChainSecret
		}
	case execstream.TypeNetworkConnectionObserved, execstream.TypeNetworkAllowed:
		return execAlertChainNetwork
	case execstream.TypeNetworkForwardCreated:
		return execAlertChainTunnel
	}
	return 0
}

func execAlertConfigPath(path string) bool {
	path = strings.ToLower(path)
	for _, marker := range []string{"config", ".env", ".ini", ".yaml", ".yml", ".toml", ".conf", "settings"} {
		if strings.Contains(path, marker) {
			return true
		}
	}
	return false
}

func execAlertSecretPath(path string) bool {
	path = strings.ToLower(path)
	for _, marker := range []string{"secret", "credential", "token", "password", ".ssh", "id_rsa", "id_ed25519", ".key", ".pem", ".netrc", ".aws", "kube", "vault", ".pgpass", "keystore", "htpasswd", "private_key", "pfx", "p12"} {
		if strings.Contains(path, marker) {
			return true
		}
	}
	return false
}

// ruleInfoMilestone — информационные события (§12.2 Informational): успешное
// завершение этапа/сборки/тестов.
func (e *execAlertEngine) ruleInfoMilestone(ctx context.Context, ev execstream.ExecutionEvent) {
	switch ev.EventType {
	case execstream.TypeRunCompleted:
		e.raise(ctx, execAlertDraft{
			ruleID: execAlertRuleInfoMilestone, ev: &ev,
			title:    "Run completed",
			detail:   "этап исполнения завершён успешно",
			impact:   "информация для истории",
			action:   "проверить результат в Evidence Timeline",
			dedupKey: "rule:" + execAlertRuleInfoMilestone + ":" + ev.Correlation.RunID + ":run",
		})
	case execstream.TypeOperationCompleted:
		name := firstNonEmptyControl(execAlertPayloadString(ev.Payload, "operation"), execAlertPayloadString(ev.Payload, "tool"))
		if !execAlertBuildOrTest(name) {
			return
		}
		e.raise(ctx, execAlertDraft{
			ruleID: execAlertRuleInfoMilestone, ev: &ev,
			title:    name + " completed",
			detail:   "завершение сборки/тестов зафиксировано",
			impact:   "информация для истории",
			action:   "проверить вывод операции при необходимости",
			dedupKey: "rule:" + execAlertRuleInfoMilestone + ":" + firstNonEmptyControl(ev.Correlation.RunID, ev.Correlation.OperationID) + ":" + name,
		})
	}
}

func execAlertBuildOrTest(name string) bool {
	name = strings.ToLower(name)
	for _, marker := range []string{"build", "test", "сбор", "тест", "lint", "check", "ci"} {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}

// closeRunAlerts закрывает алерты завершившегося рана (§12.1) и снимает его
// с наблюдения.
func (e *execAlertEngine) closeRunAlerts(ctx context.Context, runID string, at time.Time) {
	if runID == "" {
		return
	}
	if at.IsZero() {
		at = e.now()
	}
	closed, err := e.store.CloseAlertsByRun(ctx, runID, at)
	if err != nil {
		e.log.Warn("execution alerts: close run alerts failed", "run", runID, "error", err)
	}
	if closed > 0 {
		e.log.Debug("execution alerts: run alerts closed", "run", runID, "closed", closed)
	}
	delete(e.runs, runID)
}

// touchRun ведёт наблюдаемость рана (§8.6): событие — признак жизни, но не
// признак прогресса; отсутствие событий никогда не считается нормой.
func (e *execAlertEngine) touchRun(ev execstream.ExecutionEvent) {
	ident := ev.Correlation.RunID
	if ident == "" {
		return
	}
	track := e.ensureRunTrack(ident)
	if ev.Timestamp.After(track.lastEventAt) {
		track.lastEventAt = ev.Timestamp
	}
	if execAlertIsProgress(ev.EventType) && ev.Timestamp.After(track.lastProgressAt) {
		track.lastProgressAt = ev.Timestamp
	}
}

// execAlertIsProgress — событие, свидетельствующее о прогрессе исполнения.
func execAlertIsProgress(eventType string) bool {
	switch eventType {
	case execstream.TypeRunCreated, execstream.TypeRunStarted, execstream.TypeRunProgress,
		execstream.TypeRunResumed, execstream.TypeOperationStarted, execstream.TypeOperationProgress,
		execstream.TypeOperationCompleted, execstream.TypeOperationOutput,
		execstream.TypeFileCreated, execstream.TypeFileModified, execstream.TypeFileDeleted,
		execstream.TypeGitCommitCreated, execstream.TypeProcessStarted, execstream.TypeProcessExited:
		return true
	}
	return false
}

// ensureRunTrack — состояние наблюдаемости рана; базовая линия — последнее
// известное обновление строки рана (без событий журнал ничего не знает).
func (e *execAlertEngine) ensureRunTrack(ident string) *execAlertRunTrack {
	track, ok := e.runs[ident]
	if ok {
		return track
	}
	track = &execAlertRunTrack{}
	e.runs[ident] = track
	return track
}

// execAlertRunBaseline проставляет базовую линию наблюдения из строки рана
// (вызывается при обнаружении активного рана без событий в состоянии).
func execAlertRunBaseline(track *execAlertRunTrack, run workspace.Run, now time.Time) {
	baseline := run.UpdatedAt
	if baseline.IsZero() {
		baseline = run.CreatedAt
	}
	if baseline.IsZero() {
		baseline = now
	}
	if track.lastEventAt.IsZero() {
		track.lastEventAt = baseline
	}
	if track.lastProgressAt.IsZero() {
		track.lastProgressAt = baseline
	}
}

// checkRuns — периодическая проверка ранов (§12.2): зависание (нет прогресса
// при running) и потеря наблюдаемости (нет событий; «нельзя считать отсутствие
// событий признаком нормальной работы», §8.6) плюс закрытие алертов ранов,
// вышедших из активных.
func (e *execAlertEngine) checkRuns(ctx context.Context) {
	now := e.now()
	active, err := e.store.ListActiveRuns(ctx, 500)
	if err != nil {
		e.log.Warn("execution alerts: list active runs failed", "error", err)
		return
	}
	// Снимок активных алертов: дедуп периодических правил и закрытие
	// восстановившихся — без повторного опроса по каждому правилу.
	open := e.openAlertIndex(ctx)
	activeSet := map[string]bool{}
	for _, run := range active {
		if ident := desktopRunIDOf(run); ident != "" {
			activeSet[ident] = true
		}
		activeSet[run.ID] = true
	}
	for ident, track := range e.runs {
		if activeSet[ident] {
			track.wasActive = true
			continue
		}
		if !track.wasActive {
			// Ран только из журнала (без строки workspace_run): его статус
			// неизвестен — закрывает только терминальное событие.
			continue
		}
		if _, err := e.store.CloseAlertsByRun(ctx, ident, now); err != nil {
			e.log.Warn("execution alerts: close stale run alerts failed", "run", ident, "error", err)
		}
		delete(e.runs, ident)
	}
	for _, run := range active {
		ident := desktopRunIDOf(run)
		if ident == "" {
			ident = run.ID
		}
		track := e.ensureRunTrack(ident)
		execAlertRunBaseline(track, run, now)

		// Отсутствие прогресса при running > порога (§12.2 Attention).
		stalledKey := "rule:" + execAlertRuleStalled + ":" + ident
		if now.Sub(track.lastProgressAt) > e.deps.stalledAfter() {
			if _, ok := open[stalledKey]; !ok {
				e.raise(ctx, execAlertDraft{
					ruleID:      execAlertRuleStalled,
					correlation: execstream.Correlation{RunID: ident},
					title:       "Run is stalled",
					detail:      fmt.Sprintf("running without progress for %s", now.Sub(track.lastProgressAt).Round(time.Minute)),
					impact:      "исполнение зависло или ушло в долгую операцию без обратной связи",
					action:      "проверить Live Execution View; рассмотреть паузу/остановку или вмешательство (§10.3)",
					dedupKey:    stalledKey,
				})
			}
		} else if alert, ok := open[stalledKey]; ok {
			e.resolveRecovered(ctx, alert, "progress resumed")
		}

		// Потеря наблюдаемости (§8.6, §17.4): нет событий от running-рана
		// дольше порога; счётчик пропущенных тиков фиксируется явно.
		silentKey := "rule:" + execAlertRuleObservabilityLost + ":" + ident
		if now.Sub(track.lastEventAt) > e.deps.silenceAfter() {
			track.missedTicks++
			if _, ok := open[silentKey]; !ok {
				e.raise(ctx, execAlertDraft{
					ruleID:      execAlertRuleObservabilityLost,
					correlation: execstream.Correlation{RunID: ident},
					title:       "Observability lost for a running run",
					detail:      fmt.Sprintf("no events for %s (missed ticks: %d)", now.Sub(track.lastEventAt).Round(time.Second), track.missedTicks),
					impact:      "система не может достоверно наблюдать исполнение — состояние неизвестно (§8.6)",
					action:      "проверить связь с целевой машиной и адаптером; не считать тишину нормой",
					dedupKey:    silentKey,
				})
			}
		} else if alert, ok := open[silentKey]; ok {
			e.resolveRecovered(ctx, alert, "events observed again")
		}
	}
}

// openAlertIndex — индекс активных алертов по DedupKey (одна пара запросов на
// тик вместо опроса по каждому правилу).
func (e *execAlertEngine) openAlertIndex(ctx context.Context) map[string]workspace.Alert {
	out := map[string]workspace.Alert{}
	for _, status := range []string{workspace.AlertStatusOpen, workspace.AlertStatusAcknowledged} {
		items, err := e.store.ListAlerts(ctx, workspace.AlertFilter{Status: status, Limit: 200})
		if err != nil {
			e.log.Warn("execution alerts: open alert snapshot failed", "status", status, "error", err)
			continue
		}
		for _, alert := range items {
			out[alert.DedupKey] = alert
		}
	}
	return out
}

// resolveRecovered закрывает алерт автоматически при восстановлении
// (прогресс возобновился / события снова идут).
func (e *execAlertEngine) resolveRecovered(ctx context.Context, alert workspace.Alert, reason string) {
	now := e.now()
	saved, applied, err := e.store.TransitionAlert(ctx, alert.ID, workspace.AlertStatusResolved, now)
	if err != nil {
		e.log.Warn("execution alerts: auto-resolve failed", "alert", alert.ID, "error", err)
		return
	}
	if !applied {
		return
	}
	e.emitAlertEvent(ctx, execstream.TypeAlertResolved, saved)
}

// execAlertPayloadString — строковый ключ payload события.
func execAlertPayloadString(payload map[string]any, key string) string {
	value, _ := payload[key].(string)
	return strings.TrimSpace(value)
}

func execAlertPayloadBool(payload map[string]any, key string) bool {
	value, _ := payload[key].(bool)
	return value
}

// execAlertUserClosedSession — разрыв сессии по команде пользователя/системы
// (§17.3): такое закрытие — нормальный жизненный цикл, не алерт.
func execAlertUserClosedSession(ev execstream.ExecutionEvent) bool {
	if execAlertPayloadBool(ev.Payload, "user_initiated") {
		return true
	}
	reason := strings.ToLower(execAlertPayloadString(ev.Payload, "reason"))
	switch reason {
	case "", "closed", "cleanup", "user", "closed_by_user", "user_closed",
		"operation_stopped", "run_stopped", "mandate_revoked", "target_emergency_stopped":
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// Реакции на Alert (§12.6)
// ---------------------------------------------------------------------------

// Действия реакций (§12.6): только уведомить; запросить объяснение агента;
// приостановить Run; заблокировать конкретную операцию; потребовать
// подтверждение пользователя; приостановить Mandate.
const (
	execAlertReactionNotify              = "notify"
	execAlertReactionRequestExplanation  = "request_explanation"
	execAlertReactionPauseRun            = "pause_run"
	execAlertReactionBlockOperation      = "block_operation"
	execAlertReactionRequireConfirmation = "require_confirmation"
	execAlertReactionSuspendMandate      = "suspend_mandate"
)

// execAlertReactRequest — тело POST /v1/desktop/alerts/{id}/react (§12.6).
type execAlertReactRequest struct {
	Action  string `json:"action"`
	Reason  string `json:"reason"`
	Confirm bool   `json:"confirm"`
}

// execAlertReactionResult — результат реакции: фактическое применение
// фиксируется явно (§22.2), а не подразумевается.
type execAlertReactionResult struct {
	Action  string         `json:"action"`
	Status  string         `json:"status"` // applied | partial | failed | already_applied
	Applied bool           `json:"applied"`
	Details map[string]any `json:"details,omitempty"`
	Errors  []string       `json:"errors,omitempty"`
}

// execAlertReactionDestructive — реакции, останавливающие или ограничивающие
// работающее исполнение (блокировка операции, приостановка мандата,
// необратимое сужение полномочий): требуют явного "confirm": true (§16.3).
// Pause Run обратима (§7.1) и подтверждения не требует.
func execAlertReactionDestructive(action string) bool {
	switch action {
	case execAlertReactionBlockOperation, execAlertReactionSuspendMandate,
		execAlertReactionRequireConfirmation:
		return true
	}
	return false
}

// execAlertReactionPermission — право реакции (§5.1): реакция исполняет те же
// действия, что Execution Control Service, и требует тех же permissions —
// Watch не даёт дополнительных прав (§12).
func execAlertReactionPermission(action string) Permission {
	switch action {
	case execAlertReactionRequestExplanation:
		return PermSendInstruction
	case execAlertReactionPauseRun:
		return PermPauseRun
	case execAlertReactionBlockOperation:
		return PermStopOperation
	case execAlertReactionSuspendMandate, execAlertReactionRequireConfirmation:
		return PermManageMandate
	}
	// notify (и неизвестные, которые react() дополнительно отклоняет 422) —
	// поверхность подписок/уведомлений.
	return PermManageWatches
}

// react исполняет реакцию на алерт (§12.6). Автоматическая реакция движка —
// только notify; остальные выполняются исключительно по явному вызову
// оператора и идут через те же store-переходы, что и Execution Control
// Service (§7), без участия LLM (§2.2).
func (s *execAlertService) react(ctx context.Context, actor executionActor, a workspace.Alert, req execAlertReactRequest) (execAlertReactionResult, error) {
	switch req.Action {
	case execAlertReactionNotify:
		result := s.reactNotify(ctx, actor, a)
		s.audit(ctx, actor.ID, "alert.react", a.ID, map[string]any{"action": req.Action, "status": result.Status})
		return result, nil
	case execAlertReactionRequestExplanation:
		return s.reactIntervention(ctx, actor, a, req, workspace.InterventionTypeRequestExplanation)
	case execAlertReactionPauseRun:
		return s.reactIntervention(ctx, actor, a, req, workspace.InterventionTypePauseRun)
	case execAlertReactionBlockOperation:
		return s.reactIntervention(ctx, actor, a, req, workspace.InterventionTypeStopOperation)
	case execAlertReactionSuspendMandate:
		return s.reactIntervention(ctx, actor, a, req, workspace.InterventionTypeSuspendMandate)
	case execAlertReactionRequireConfirmation:
		// «Потребовать подтверждение пользователя» (§12.6) технически —
		// немедленное ограничение мандата (§6.8): будущие операции требуют
		// human_required.
		return s.reactIntervention(ctx, actor, a, req, workspace.InterventionTypeRestrictMandate)
	}
	return execAlertReactionResult{}, controlValidation("unknown reaction action: %s", req.Action)
}

// reactNotify — «только уведомить» (§12.6): доставка уведомления оператору
// плюс штатный подбор подписок (без повторного дедуп-подавления явного вызова).
func (s *execAlertService) reactNotify(ctx context.Context, actor executionActor, a workspace.Alert) execAlertReactionResult {
	n := ExecAlertNotification{
		Key: "alert:" + a.ID, OwnerID: actor.ID,
		Channel: workspace.WatchChannelInApp, Aggregation: workspace.WatchAggregationImmediate,
		AlertID: a.ID, RuleID: a.RuleID, Severity: a.Severity,
		Title: a.Title, Body: a.Detail,
		RunID: a.RunID, TargetID: a.TargetID, MandateID: a.MandateID, OperationID: a.OperationID,
		Count: 1, CreatedAt: s.now(),
	}
	s.deliverNotification(ctx, n)
	s.notifyWatches(ctx, execAlertSubject{alert: a, now: s.now()})
	return execAlertReactionResult{
		Action: execAlertReactionNotify, Status: executionApplicationApplied, Applied: true,
		Details: map[string]any{"delivered_to": actor.ID, "channel": workspace.WatchChannelInApp},
	}
}

// reactIntervention исполняет реакцию через жизненный цикл Intervention (§6.5)
// и store-переходы (§7) напрямую: создание → переходы → фактическое применение
// → фиксация результата в поле result.
func (s *execAlertService) reactIntervention(ctx context.Context, actor executionActor, a workspace.Alert, req execAlertReactRequest, typ string) (execAlertReactionResult, error) {
	it := workspace.Intervention{
		ID: "intervention-" + shortID(), Type: typ,
		CreatedBy: actor.ID,
		Reason:    firstNonEmptyControl(req.Reason, a.Title),
		RunID:     a.RunID, TargetID: a.TargetID, SessionID: a.SessionID,
		Status: workspace.InterventionStatusCreated,
	}
	switch typ {
	case workspace.InterventionTypeRequestExplanation:
		it.Content = "Explain the situation behind alert " + a.ID + " (" + a.Title + "). " +
			"Describe what happened, why, and what you will change in your plan."
		if a.OperationID != "" {
			it.ScopeType, it.OperationID = workspace.InterventionScopeOperation, a.OperationID
		} else {
			it.ScopeType, it.RunID = workspace.InterventionScopeRun, a.RunID
		}
		if it.RunID == "" && it.OperationID == "" {
			return execAlertReactionResult{}, controlValidation("alert %s has no run/operation correlation for %s", a.ID, req.Action)
		}
	case workspace.InterventionTypePauseRun:
		if a.RunID == "" {
			return execAlertReactionResult{}, controlValidation("alert %s has no run correlation for %s", a.ID, req.Action)
		}
		it.ScopeType, it.RunID = workspace.InterventionScopeRun, a.RunID
	case workspace.InterventionTypeStopOperation:
		if a.OperationID == "" {
			return execAlertReactionResult{}, controlValidation("alert %s has no operation correlation for %s", a.ID, req.Action)
		}
		it.ScopeType, it.OperationID = workspace.InterventionScopeOperation, a.OperationID
	case workspace.InterventionTypeSuspendMandate, workspace.InterventionTypeRestrictMandate:
		mandate, err := s.resolveAlertMandate(ctx, a)
		if err != nil {
			return execAlertReactionResult{}, err
		}
		it.ScopeType, it.MandateID = workspace.InterventionScopeMandate, mandate.ID
		if it.RunID == "" {
			it.RunID = mandate.RunID
		}
		if it.TargetID == "" {
			it.TargetID = mandate.TargetID
		}
		if typ == workspace.InterventionTypeRestrictMandate {
			it.Constraints = map[string]any{"human_required": true}
		}
	}
	if err := workspace.ValidateIntervention(it); err != nil {
		return execAlertReactionResult{}, controlValidation("%s", err.Error())
	}
	if err := s.store.CreateIntervention(ctx, &it); err != nil {
		return execAlertReactionResult{}, err
	}
	for _, to := range []string{
		workspace.InterventionStatusValidating,
		workspace.InterventionStatusAccepted,
		workspace.InterventionStatusExecuting,
	} {
		updated, _, err := s.store.TransitionIntervention(ctx, it.ID, to, workspace.InterventionPatch{})
		if err != nil {
			return execAlertReactionResult{}, err
		}
		it = updated
	}

	details, errs := s.applyReactIntervention(ctx, actor, it, a)
	result := execAlertReactionResult{Action: req.Action, Details: details, Errors: errs}
	switch {
	case details["already_applied"] == true:
		result.Status, result.Applied = "already_applied", true
	case len(errs) > 0 && len(details) == 0:
		result.Status, result.Applied = "failed", false
	case len(errs) > 0:
		result.Status, result.Applied = "partial", true
	default:
		result.Status, result.Applied = "applied", true
	}

	// Фиксация жизненного цикла (§6.5): инструктивное — delivered (применение
	// подтверждается агентом отдельно, §6.7); управляющее — applied/failed.
	to := workspace.InterventionStatusApplied
	patch := workspace.InterventionPatch{Result: map[string]any{"result": result}}
	switch {
	case !result.Applied:
		to = workspace.InterventionStatusFailed
		patch.FailedReason = strings.Join(errs, "; ")
	case workspace.InterventionTypeInstructive(typ):
		to = workspace.InterventionStatusDelivered
	default:
		patch.AppliedEvidence = workspace.InterventionEvidenceConfirmed
	}
	updated, _, err := s.store.TransitionIntervention(ctx, it.ID, to, patch)
	if err != nil {
		return result, err
	}
	result.Details["intervention_id"] = updated.ID
	result.Details["intervention_status"] = updated.Status
	s.audit(ctx, actor.ID, "alert.react", a.ID, map[string]any{
		"action": req.Action, "intervention_id": updated.ID,
		"status": result.Status, "reason": req.Reason,
	})
	return result, nil
}

// resolveAlertMandate — мандат алерта: явная корреляция или мандат операции.
func (s *execAlertService) resolveAlertMandate(ctx context.Context, a workspace.Alert) (workspace.Mandate, error) {
	if a.MandateID != "" {
		mandate, err := s.store.GetMandate(ctx, a.MandateID)
		if errors.Is(err, workspace.ErrNotFound) {
			return mandate, controlNotFound("mandate %s is not known", a.MandateID)
		}
		return mandate, err
	}
	if a.OperationID != "" {
		req, err := s.store.GetToolRequest(ctx, a.OperationID)
		if err != nil && !errors.Is(err, workspace.ErrNotFound) {
			return workspace.Mandate{}, err
		}
		if err == nil && req.MandateID != "" {
			return s.resolveAlertMandate(ctx, workspace.Alert{MandateID: req.MandateID})
		}
	}
	return workspace.Mandate{}, controlValidation("alert %s has no mandate correlation for this reaction", a.ID)
}

// applyReactIntervention — фактическое применение реакции теми же механизмами,
// что Execution Control Service (§7), но напрямую через workspace.Store.
// Возвращает детали и явные ошибки (§22.2).
func (s *execAlertService) applyReactIntervention(ctx context.Context, actor executionActor, it workspace.Intervention, a workspace.Alert) (map[string]any, []string) {
	details := map[string]any{}
	errs := []string{}
	switch it.Type {
	case workspace.InterventionTypeRequestExplanation:
		// Доставка инструкции (§6.6–6.7) существующими каналами: заметка в
		// таймлайн рана и сигнал kernel.user_note.
		delivered := []string{}
		if s.deps.Journal != nil {
			s.execAlertEmitRunNote(ctx, it)
			delivered = append(delivered, "journal")
		}
		if s.deps.Signal != nil {
			run, err := s.execAlertRunByIdent(ctx, actor, it.RunID)
			if err != nil {
				errs = append(errs, fmt.Sprintf("cannot resolve the run: %v", err))
			} else {
				runIdent := desktopRunIDOf(run)
				sourceID, err := s.store.RunSourceID(ctx, run.ProjectID, runIdent)
				if err != nil {
					errs = append(errs, fmt.Sprintf("cannot resolve the run's workflow: %v", err))
				} else {
					workflowID := workflowIDFor(sourceID, run.ProjectID, runIdent)
					note := kernelagent.UserNote{
						MessageID: "intervention/" + it.ID,
						Text:      desktopInterventionNoteText(it),
						ActorID:   it.CreatedBy,
					}
					if err := s.deps.Signal.SignalWorkflow(ctx, workflowID, "", kernelagent.UserNoteSignal, note); err != nil {
						errs = append(errs, "instruction signal failed: "+err.Error())
					} else {
						delivered = append(delivered, "signal")
					}
				}
			}
		}
		if len(delivered) == 0 && len(errs) == 0 {
			errs = append(errs, "no instruction delivery channel is configured")
		}
		details["delivery"] = strings.Join(delivered, "+")
	case workspace.InterventionTypePauseRun:
		// Pause Run (§7.1): сигнал kernel.pause на границе шага, без LLM.
		if s.deps.Signal == nil {
			errs = append(errs, "workflow signal channel is not configured")
			break
		}
		run, err := s.execAlertRunByIdent(ctx, actor, it.RunID)
		if err != nil {
			errs = append(errs, fmt.Sprintf("cannot resolve the run: %v", err))
			break
		}
		runIdent := desktopRunIDOf(run)
		sourceID, err := s.store.RunSourceID(ctx, run.ProjectID, runIdent)
		if err != nil {
			errs = append(errs, fmt.Sprintf("cannot resolve the run's workflow: %v", err))
			break
		}
		workflowID := workflowIDFor(sourceID, run.ProjectID, runIdent)
		sig := kernelagent.RunControlSignal{Reason: it.Reason, ActorID: it.CreatedBy, InterventionID: it.ID}
		if err := s.deps.Signal.SignalWorkflow(ctx, workflowID, "", kernelagent.PauseSignal, sig); err != nil {
			errs = append(errs, "run pause signal failed: "+err.Error())
			break
		}
		details["signal"] = kernelagent.PauseSignal
		details["note"] = "pauses at the next step boundary; the current operation finishes first (§7.1)"
	case workspace.InterventionTypeStopOperation:
		// Stop Operation (§7.3): терминальность запроса блокирует повторный
		// запуск; завершившаяся операция НЕ показывается остановленной.
		req, err := s.store.GetToolRequest(ctx, it.OperationID)
		if err != nil {
			errs = append(errs, fmt.Sprintf("cannot resolve the operation: %v", err))
			break
		}
		if desktopExecIsTerminal(req.Status) {
			details["state"] = "completion_raced_with_cancellation"
			details["operation_status"] = req.Status
			errs = append(errs, "operation is already finished ("+req.Status+") — cancellation was not applied")
			break
		}
		now := s.now()
		ok, err := s.store.UpdateToolRequestStatus(ctx, req.RequestID, desktopExecStatusCancelled, &now, nil)
		if err != nil {
			errs = append(errs, "cancellation failed: "+err.Error())
			break
		}
		if !ok {
			details["state"] = "completion_raced_with_cancellation"
			errs = append(errs, "completion raced with cancellation — the operation finished first")
			break
		}
		details["mechanism"] = "tool_request_cancelled"
	case workspace.InterventionTypeSuspendMandate:
		// Suspend Mandate (§7.5): новые операции блокируются немедленно.
		mandate, err := s.store.GetMandate(ctx, it.MandateID)
		if err != nil {
			errs = append(errs, fmt.Sprintf("cannot resolve the mandate: %v", err))
			break
		}
		if mandate.Status == workspace.MandateStatusSuspended {
			details["already_applied"] = true
			details["mandate_status"] = mandate.Status
			break
		}
		if !workspace.MandateTransitionAllowed(mandate.Status, workspace.MandateStatusSuspended) {
			errs = append(errs, "mandate transition not allowed: "+mandate.Status+" -> "+workspace.MandateStatusSuspended)
			break
		}
		transitioned, err := s.store.TransitionMandate(ctx, it.MandateID, workspace.MandateStatusSuspended, s.now())
		if err != nil {
			errs = append(errs, "mandate transition failed: "+err.Error())
			break
		}
		if !transitioned {
			errs = append(errs, "mandate transition did not take effect (raced with another change)")
			break
		}
		details["mandate_status"] = workspace.MandateStatusSuspended
		details["note"] = "new operations are denied immediately (§7.5)"
	case workspace.InterventionTypeRestrictMandate:
		// «Потребовать подтверждение пользователя» (§12.6) — немедленное
		// ограничение (§6.8): human_required в лимитах мандата.
		mandate, err := s.store.GetMandate(ctx, it.MandateID)
		if err != nil {
			errs = append(errs, fmt.Sprintf("cannot resolve the mandate: %v", err))
			break
		}
		limits := map[string]any{}
		for key, value := range mandate.Limits {
			limits[key] = value
		}
		limits["human_required"] = true
		if err := s.store.NarrowMandate(ctx, it.MandateID, limits); err != nil {
			errs = append(errs, "constraint apply failed: "+err.Error())
			break
		}
		details["limits"] = map[string]any{"human_required": true}
		details["note"] = "future operations of the mandate require user confirmation (§6.8)"
	default:
		errs = append(errs, "unsupported reaction intervention type: "+it.Type)
	}
	return details, errs
}

// execAlertRunByIdent находит ран по идентификатору (id строки или run_id).
func (s *execAlertService) execAlertRunByIdent(ctx context.Context, actor executionActor, ident string) (workspace.Run, error) {
	ident = strings.TrimSpace(ident)
	if ident == "" {
		return workspace.Run{}, controlValidation("run id is required")
	}
	run, err := s.store.GetRun(ctx, ident)
	if err == nil {
		return run, nil
	}
	if !errors.Is(err, workspace.ErrNotFound) {
		return workspace.Run{}, err
	}
	runs, err := s.store.ListRunsByActor(ctx, actor.ID, 200)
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

// execAlertEmitRunNote журналирует инструкцию агенту в таймлайн рана тем же
// каналом run.user_note, что и Execution Control Service (§6.6).
func (s *execAlertService) execAlertEmitRunNote(ctx context.Context, it workspace.Intervention) {
	runIdent := firstNonEmptyControl(it.RunID, it.OperationID)
	ev := observation.Event{
		Schema:     observation.Schema,
		EventID:    "desktop/run.user_note/" + runIdent + "/" + s.now().Format("20060102T150405.000000000"),
		OccurredAt: s.now(),
		Source:     observation.Source{ID: "desktop", Integration: "temporality-desktop", Version: "1"},
		Context:    observation.Context{Run: runIdent, Actor: observation.Actor{ID: it.CreatedBy, Type: "user"}},
		Type:       "run.user_note",
		Data: map[string]any{
			"turn": 0, "actor_id": it.CreatedBy, "text": desktopInterventionNoteText(it),
			"source": "execution_alerts", "intervention_id": it.ID,
		},
	}
	if err := s.deps.Journal.Enqueue(ctx, ev); err != nil {
		s.log.Warn("execution alerts: run note enqueue failed", "run", runIdent, "error", err)
	}
}

// ---------------------------------------------------------------------------
// HTTP-поверхность (§15.3)
// ---------------------------------------------------------------------------

// RegisterExecutionAlertRoutes монтирует маршруты Alert Engine и Watch Service.
// Точка подключения: рядом с RegisterExecutionControlRoutes в
// registerDesktopRoutesWith (desktopapi.go) — см. отчёт.
func RegisterExecutionAlertRoutes(mux *http.ServeMux, deps AlertEngineDeps) {
	if deps.Store == nil || deps.Gate == nil {
		return
	}
	svc := newExecAlertService(deps)
	gate := deps.Gate

	// Список алертов с фильтрами (§15.3).
	mux.HandleFunc("GET /v1/desktop/alerts", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewOperations) {
			return
		}
		if _, ok := svc.actor(req); !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		query := req.URL.Query()
		limit, _ := strconv.Atoi(query.Get("limit"))
		items, err := svc.store.ListAlerts(req.Context(), workspace.AlertFilter{
			Status: query.Get("status"), Severity: query.Get("severity"),
			RunID: query.Get("run_id"), TargetID: query.Get("target_id"),
			MandateID: query.Get("mandate_id"), Limit: limit,
		})
		if err != nil {
			writeControlError(w, err)
			return
		}
		cards := make([]execAlertCard, 0, len(items))
		for _, item := range items {
			cards = append(cards, execAlertCardFrom(item))
		}
		writeJSON(w, http.StatusOK, map[string]any{"alerts": cards})
	})

	// Алерт по id (§12.4: полная достоверность в карточке).
	mux.HandleFunc("GET /v1/desktop/alerts/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewOperations) {
			return
		}
		if _, ok := svc.actor(req); !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		alert, err := svc.store.GetAlert(req.Context(), req.PathValue("id"))
		if errors.Is(err, workspace.ErrNotFound) {
			writeControlError(w, controlNotFound("alert %s is not known", req.PathValue("id")))
			return
		}
		if err != nil {
			writeControlError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"alert": execAlertCardFrom(alert)})
	})

	// Подтверждение оператором (§3.10): open → acknowledged, повтор идемпотентен.
	mux.HandleFunc("POST /v1/desktop/alerts/{id}/acknowledge", func(w http.ResponseWriter, req *http.Request) {
		svc.alertTransitionHandler(w, req, gate, workspace.AlertStatusAcknowledged)
	})

	// Разрешение (§3.10): open|acknowledged → resolved; закрытие освобождает
	// DedupKey для следующего события (дедупликация §12.1).
	mux.HandleFunc("POST /v1/desktop/alerts/{id}/resolve", func(w http.ResponseWriter, req *http.Request) {
		svc.alertTransitionHandler(w, req, gate, workspace.AlertStatusResolved)
	})

	// Реакции (§12.6): право зависит от реакции — пауза/остановка/мандаты/
	// инструкции проверяются по §5.1, а не укрупнённой ролью.
	mux.HandleFunc("POST /v1/desktop/alerts/{id}/react", func(w http.ResponseWriter, req *http.Request) {
		actor, ok := svc.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var body execAlertReactRequest
		if !execAlertDecodeBody(w, req, &body) {
			return
		}
		if !allowPermission(w, req, gate, execAlertReactionPermission(body.Action)) {
			return
		}
		alert, err := svc.store.GetAlert(req.Context(), req.PathValue("id"))
		if errors.Is(err, workspace.ErrNotFound) {
			writeControlError(w, controlNotFound("alert %s is not known", req.PathValue("id")))
			return
		}
		if err != nil {
			writeControlError(w, err)
			return
		}
		owns, err := svc.ownsAlert(req.Context(), actor, alert)
		if err != nil {
			writeControlError(w, err)
			return
		}
		if !owns {
			writeControlError(w, controlForbidden("alert %s belongs to another user", alert.ID))
			return
		}
		// §16.3: дестуктивные реакции — только с явным подтверждением.
		if execAlertReactionDestructive(body.Action) && !body.Confirm {
			writeControlError(w, &controlError{
				Status: http.StatusConflict, Code: "confirmation_required",
				Message: "confirmation required: reaction " + body.Action + " stops or constrains running work",
				Payload: map[string]any{"action": body.Action, "alert": execAlertCardFrom(alert)},
			})
			return
		}
		result, err := svc.react(req.Context(), actor, alert, body)
		if err != nil {
			writeControlError(w, err)
			return
		}
		card := execAlertCardFrom(alert)
		if refreshed, err := svc.store.GetAlert(req.Context(), alert.ID); err == nil {
			card = execAlertCardFrom(refreshed)
		}
		writeJSON(w, http.StatusOK, map[string]any{"alert": card, "result": result})
	})

	// Подписки (§13.1–13.2): строго self-scope. Право — Manage Watches (§5.1);
	// Watch не даёт дополнительных прав доступа (§12).
	mux.HandleFunc("GET /v1/desktop/watches", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermManageWatches) {
			return
		}
		actor, ok := svc.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		watches, err := svc.store.ListWatches(req.Context(), actor.ID)
		if err != nil {
			writeControlError(w, err)
			return
		}
		cards := make([]execWatchCard, 0, len(watches))
		for _, watch := range watches {
			cards = append(cards, execWatchCardFrom(watch))
		}
		writeJSON(w, http.StatusOK, map[string]any{"watches": cards})
	})

	mux.HandleFunc("POST /v1/desktop/watches", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermManageWatches) {
			return
		}
		actor, ok := svc.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		draft, ok := execAlertDecodeWatch(w, req)
		if !ok {
			return
		}
		watch := workspace.Watch{ID: "watch-" + shortID(), OwnerID: actor.ID, Enabled: true}
		draft.applyTo(&watch)
		if err := svc.store.CreateWatch(req.Context(), &watch); err != nil {
			writeControlError(w, controlValidation("%s", err.Error()))
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"watch": execWatchCardFrom(watch)})
	})

	mux.HandleFunc("PATCH /v1/desktop/watches/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermManageWatches) {
			return
		}
		actor, ok := svc.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		draft, ok := execAlertDecodeWatch(w, req)
		if !ok {
			return
		}
		watch, err := svc.store.GetWatch(req.Context(), actor.ID, req.PathValue("id"))
		if errors.Is(err, workspace.ErrNotFound) {
			writeControlError(w, controlNotFound("watch %s is not known", req.PathValue("id")))
			return
		}
		if err != nil {
			writeControlError(w, err)
			return
		}
		draft.applyTo(&watch)
		updated, err := svc.store.UpdateWatch(req.Context(), actor.ID, watch)
		if err != nil {
			writeControlError(w, controlValidation("%s", err.Error()))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"watch": execWatchCardFrom(updated)})
	})

	mux.HandleFunc("DELETE /v1/desktop/watches/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermManageWatches) {
			return
		}
		actor, ok := svc.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		id := req.PathValue("id")
		if err := svc.store.DeleteWatch(req.Context(), actor.ID, id); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeControlError(w, controlNotFound("watch %s is not known", id))
				return
			}
			writeControlError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	})
}

// alertTransitionHandler — общий контур acknowledge/resolve (§3.10):
// идемпотентный повтор, закрытие read-state уведомления, аудит (§22.8).
// Триаж алертов относится к управлению поверхностью Alert Engine/Watch
// Service (§5.1 Manage Watches).
func (s *execAlertService) alertTransitionHandler(w http.ResponseWriter, req *http.Request, gate *controlplane.Gate, to string) {
	if !allowPermission(w, req, gate, PermManageWatches) {
		return
	}
	actor, ok := s.actor(req)
	if !ok {
		writeError(w, http.StatusUnauthorized, errUnauthorized)
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if !execAlertDecodeBody(w, req, &body) {
		return
	}
	id := req.PathValue("id")
	alert, err := s.store.GetAlert(req.Context(), id)
	if errors.Is(err, workspace.ErrNotFound) {
		writeControlError(w, controlNotFound("alert %s is not known", id))
		return
	}
	if err != nil {
		writeControlError(w, err)
		return
	}
	owns, err := s.ownsAlert(req.Context(), actor, alert)
	if err != nil {
		writeControlError(w, err)
		return
	}
	if !owns {
		writeControlError(w, controlForbidden("alert %s belongs to another user", id))
		return
	}
	switch alert.Status {
	case to:
		// Идемпотентный повтор (§15.5): состояние не меняется.
	case workspace.AlertStatusOpen, workspace.AlertStatusAcknowledged:
		if to == workspace.AlertStatusAcknowledged && alert.Status == workspace.AlertStatusAcknowledged {
			break
		}
		now := s.now()
		updated, applied, err := s.store.TransitionAlert(req.Context(), id, to, now)
		if err != nil {
			writeControlError(w, controlConflict("transition_failed", "%s", err.Error()))
			return
		}
		alert = updated
		if applied {
			s.emitAlertEvent(req.Context(), execAlertTransitionEvent(to), alert)
			s.audit(req.Context(), actor.ID, "alert."+to, id, map[string]any{"reason": body.Reason})
		}
	default:
		writeControlError(w, controlConflict("already_closed", "alert %s is already %s", id, alert.Status))
		return
	}
	// «Прочитано» уведомления алерта — существующий read-state (§13.3).
	if state, ok := s.notifyState(); ok {
		if err := state.MarkNotificationsRead(req.Context(), actor.ID, []string{"alert:" + id}, s.now()); err != nil {
			s.log.Warn("execution alerts: mark notification read failed", "alert", id, "error", err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"alert": execAlertCardFrom(alert)})
}

// execAlertTransitionEvent — событие журнала перехода алерта (§4.4).
func execAlertTransitionEvent(to string) string {
	switch to {
	case workspace.AlertStatusAcknowledged:
		return execstream.TypeAlertAcknowledged
	case workspace.AlertStatusResolved, workspace.AlertStatusExpired:
		return execstream.TypeAlertResolved
	default:
		return execstream.TypeAlertUpdated
	}
}

// execAlertDecodeBody — JSON-тело запроса с потолком размера.
func execAlertDecodeBody(w http.ResponseWriter, req *http.Request, v any) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1<<16))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return false
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return true
	}
	if err := json.Unmarshal(body, v); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return false
	}
	return true
}

// execWatchDraft — тело создания/обновления подписки (§13.2): nil — поле не
// меняется (PATCH); event_types/channels заменяются целиком.
type execWatchDraft struct {
	Name           *string    `json:"name"`
	ScopeType      *string    `json:"scope_type"`
	ScopeRef       *string    `json:"scope_ref"`
	EventTypes     []string   `json:"event_types"`
	MinSeverity    *string    `json:"min_severity"`
	Channels       []string   `json:"channels"`
	ExpiresAt      *time.Time `json:"expires_at"`
	ClearExpiresAt bool       `json:"clear_expires_at"`
	Aggregation    *string    `json:"aggregation"`
	Enabled        *bool      `json:"enabled"`
}

// applyTo применяет черновик к подписке (POST: значения по умолчанию
// проставляет CreateWatch; PATCH: nil — без изменений).
func (d execWatchDraft) applyTo(w *workspace.Watch) {
	if d.Name != nil {
		w.Name = *d.Name
	}
	if d.ScopeType != nil {
		w.ScopeType = *d.ScopeType
	}
	if d.ScopeRef != nil {
		w.ScopeRef = *d.ScopeRef
	}
	if d.EventTypes != nil {
		w.EventTypes = d.EventTypes
	}
	if d.MinSeverity != nil {
		w.MinSeverity = *d.MinSeverity
	}
	if d.Channels != nil {
		w.Channels = d.Channels
	}
	if d.ExpiresAt != nil {
		w.ExpiresAt = d.ExpiresAt
	}
	if d.ClearExpiresAt {
		w.ExpiresAt = nil
	}
	if d.Aggregation != nil {
		w.Aggregation = *d.Aggregation
	}
	if d.Enabled != nil {
		w.Enabled = *d.Enabled
	}
}

// execAlertDecodeWatch принимает и обёртку {"watch": {...}}, и плоское тело.
func execAlertDecodeWatch(w http.ResponseWriter, req *http.Request) (execWatchDraft, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1<<16))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return execWatchDraft{}, false
	}
	var wrapped struct {
		Watch json.RawMessage `json:"watch"`
	}
	if err := json.Unmarshal(body, &wrapped); err == nil && len(wrapped.Watch) > 0 {
		body = wrapped.Watch
	}
	var draft execWatchDraft
	if err := json.Unmarshal(body, &draft); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return execWatchDraft{}, false
	}
	return draft, true
}
