package main

// Desktop Gateway: серверная сторона протокола `temporality.desktop/1`
// (docs/temporality-desktop.md §16). Монтируется рядом с Personal Work OS API:
// те же gate и self-scope (requestUserID), те же доменные модели workspace.Store.
//
// Поверхность:
//   GET  /v1/desktop/state            — снимок состояния пользователя
//   POST /v1/desktop/*                — команды (задачи, inbox, календарь, HITL, ...)
//   GET  /v1/desktop/events           — WS-канал событий (hello/subscribe/ack/resume)
//   GET  /v1/desktop/execution        — WS-канал потокового вывода исполнения
//
// События журнала читаются с кортеж-курсором observation.EncodeCursor; живая
// доставка — через eventWake (PG LISTEN → in-process пробуждение), поллинг —
// истина, NOTIFY — хинт. Workspace-мутации эмитят события в durable outbox
// (desktopEventSink), чтобы попадать в тот же поток.

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// desktopStore — поверхность хранилища для Desktop Gateway; *workspace.Store
// удовлетворяет ей, тесты подменяют фейками.
type desktopStore interface {
	GetUser(ctx context.Context, id string) (workspace.User, error)
	ListUsers(ctx context.Context) ([]workspace.User, error)

	ListWorkTasks(ctx context.Context, f workspace.WorkTaskFilter) ([]workspace.WorkTask, error)
	GetWorkTask(ctx context.Context, id string) (*workspace.WorkTask, error)
	CreateWorkTask(ctx context.Context, t *workspace.WorkTask) error
	UpdateWorkTask(ctx context.Context, t *workspace.WorkTask) error
	RecordWorkTaskEvent(ctx context.Context, e *workspace.WorkTaskEvent) error
	ListWorkTaskEvents(ctx context.Context, taskID string, limit int) ([]workspace.WorkTaskEvent, error)

	ListWorkProjects(ctx context.Context) ([]workspace.WorkProject, error)
	GetWorkProject(ctx context.Context, id string) (*workspace.WorkProject, error)

	ListWorkInboxItems(ctx context.Context, userID, state string) ([]workspace.WorkInboxItem, error)
	GetWorkInboxItem(ctx context.Context, id string) (*workspace.WorkInboxItem, error)
	CreateWorkInboxItem(ctx context.Context, item *workspace.WorkInboxItem) error
	UpdateWorkInboxItem(ctx context.Context, item *workspace.WorkInboxItem) error

	CreateWorkTaskBlock(ctx context.Context, b *workspace.WorkTaskBlock) error
	ListWorkTaskBlocks(ctx context.Context, taskID string) ([]workspace.WorkTaskBlock, error)
	ListWorkTaskBlocksBetween(ctx context.Context, start, end time.Time) ([]workspace.WorkTaskBlock, error)
	UpdateWorkTaskBlock(ctx context.Context, b *workspace.WorkTaskBlock) error
	DeleteWorkTaskBlock(ctx context.Context, id string) error

	ListWorkspaceCalendarEvents(ctx context.Context, userID string, from, to time.Time) ([]workspace.WorkspaceCalendarEvent, error)

	ListHumanRequests(ctx context.Context, project, status, resolvedUser string, onlyOpen bool) ([]workspace.HumanRequest, error)
	GetHumanRequest(ctx context.Context, id string) (workspace.HumanRequest, error)
	AnswerHumanRequest(ctx context.Context, id, response, answeredBy string) (workspace.HumanRequest, bool, error)

	ListArtifactsVisible(ctx context.Context, units []string) ([]workspace.Artifact, error)
	GetArtifactRange(ctx context.Context, id string, offset, limit int) (workspace.Artifact, error)
	ListArtifactVersions(ctx context.Context, id string) ([]workspace.ArtifactVersion, error)

	ListRunsByActor(ctx context.Context, actorID string, limit int) ([]workspace.Run, error)
	ListRunsByAgent(ctx context.Context, agentID string, limit int) ([]workspace.Run, error)

	// Рабочие сессии (§12 этап 1, §6.4): сессия — общее пространство команды, и
	// git-активность её запусков собирается на уровне сессии.
	GetWorkSession(ctx context.Context, id string) (*workspace.WorkSession, error)

	RecordAccessAudit(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error
}

var _ desktopStore = (*workspace.Store)(nil)

// desktopEventSink — durable outbox событий журнала (kernel/outbox.Store).
type desktopEventSink interface {
	Enqueue(ctx context.Context, ev observation.Event) error
}

// desktopWake — in-process пробуждение «журнал изменился» (eventWake).
type desktopWake interface {
	Wait(ctx context.Context, project string, maxWait time.Duration) bool
	Notify(project string)
}

// desktopAPI несёт wiring и разделяемое состояние gateway.
type desktopAPI struct {
	store  desktopStore
	events desktopEventSink // optional: nil → события журнала не эмитятся
	wake   desktopWake      // optional: nil → WS-цикл только поллит
	log    *slog.Logger

	// journalURL — базовый URL журнала событий (GET /v1/observations/events).
	journalURL string

	// sagas — список живых саг для целей/контекста (optional).
	sagas workOSSagaLister

	// approvalHook — прокидывание HITL-решения в Temporal-workflow рана
	// (optional; nil → закрывается только строка human_request).
	approvalHook func(ctx context.Context, runID, operationID string, approved bool, values map[string]any, reason, actorID string) error

	// cancelRun — отмена исполнения рана (Temporal cancel, §9.2 плана UX;
	// optional; nil → отменяются только ходы conversation-движка).
	cancelRun func(ctx context.Context, runID, project string) error

	// turns — диспетчер conversation-ходов: сообщения диалога запускают
	// реальную работу агента (nil → fallback без conversation-движка).
	turns *webTurnDispatcher
	// conv — поверхность conversation-движка (та же БД, что и store).
	conv conversationStore

	// nodes: реестр Local Execution Nodes (store-backed, переживает рестарт).
	nodes desktopNodeRegistry

	// cost — журнал стоимости для Team OS cost/summary (§12); optional:
	// nil → сводка отвечает complete:false с пояснением.
	cost desktopCostSource

	// tokens — шина живого текста модели (TokenBus): WS-сессии событий
	// ретранслируют дельты ранов, на которые встали по событиям журнала
	// (optional: nil → token_stream не шлётся).
	tokens *kernelagent.TokenBus

	// activities — исполнение ядра: модель для смыслового обобщения сессии
	// (§8.1). Optional: nil → обобщение честно недоступно, факты остаются.
	activities *kernelagent.Activities
}

type desktopRoutesDeps struct {
	mux          *http.ServeMux
	gate         *controlplane.Gate
	store        desktopStore
	events       desktopEventSink
	wake         desktopWake
	journalURL   string
	sagas        workOSSagaLister
	console      desktopExecConsoleTap
	turns        *webTurnDispatcher
	approvalHook func(ctx context.Context, runID, operationID string, approved bool, values map[string]any, reason, actorID string) error
	cancelRun    func(ctx context.Context, runID, project string) error
	// signal — сигналы workflow рана (temporal client) для Execution Control
	// Service (docs/execution-control-plane.md §7): pause/resume и доставка
	// инструкций Intervention; optional: nil → эти действия фиксируют отказ.
	signal nudgeSignaler
	cost   desktopCostSource
	tokens *kernelagent.TokenBus
	// activities — исполнение ядра для смыслового обобщения сессии (§8.1);
	// optional: nil → обобщение недоступно, формальные факты остаются.
	activities *kernelagent.Activities
	log        *slog.Logger
}

// SetDesktopActivities подключает исполнение ядра к уже смонтированным
// desktop-ручкам: так обобщение сессии (§8.1) получает модель, не раздувая
// общую сигнатуру registerDesktopRoutes, от которой зависят все вызовы.
func SetDesktopActivities(activities *kernelagent.Activities) {
	if currentDesktopAPI != nil {
		currentDesktopAPI.activities = activities
	}
}

// currentDesktopAPI — смонтированный gateway: нужен точкам, которым модель
// доступна позже сборки маршрутов (смысловое обобщение сессии, §8.1).
var currentDesktopAPI *desktopAPI

// registerDesktopRoutes монтирует Desktop-протокол рядом с workOS-роутером.
func registerDesktopRoutes(mux *http.ServeMux, gate *controlplane.Gate, ws desktopStore,
	events desktopEventSink, wake desktopWake, journalURL string, console desktopExecConsoleTap,
	approvalHook func(ctx context.Context, runID, operationID string, approved bool, values map[string]any, reason, actorID string) error,
	cancelRun func(ctx context.Context, runID, project string) error,
	signal nudgeSignaler,
	turns *webTurnDispatcher,
	costAPI desktopCostSource,
	tokens *kernelagent.TokenBus,
	log *slog.Logger) {
	registerDesktopRoutesWith(desktopRoutesDeps{
		mux: mux, gate: gate, store: ws, events: events, wake: wake, journalURL: journalURL,
		console: console, approvalHook: approvalHook, cancelRun: cancelRun, signal: signal,
		turns: turns, cost: costAPI, tokens: tokens, log: log,
	})
}

func registerDesktopRoutesWith(deps desktopRoutesDeps) {
	d := &desktopAPI{
		store:        deps.store,
		events:       deps.events,
		wake:         deps.wake,
		journalURL:   deps.journalURL,
		sagas:        deps.sagas,
		turns:        deps.turns,
		approvalHook: deps.approvalHook,
		cancelRun:    deps.cancelRun,
		cost:         deps.cost,
		tokens:       deps.tokens,
		activities:   deps.activities,
		log:          deps.log,
	}
	currentDesktopAPI = d
	if conv, ok := deps.store.(conversationStore); ok {
		d.conv = conv
	}
	if deps.console != nil {
		desktopExecAgentConsole = deps.console
	}
	d.nodes.init()

	d.registerDesktopStateRoutes(deps.mux, deps.gate)
	d.registerDesktopTaskRoutes(deps.mux, deps.gate)
	d.registerDesktopInboxRoutes(deps.mux, deps.gate)
	d.registerDesktopCalendarRoutes(deps.mux, deps.gate)
	d.registerDesktopAgentRoutes(deps.mux, deps.gate)
	d.registerDesktopArtifactRoutes(deps.mux, deps.gate)
	d.registerDesktopHitlRoutes(deps.mux, deps.gate)
	d.registerDesktopNodeRoutes(deps.mux, deps.gate)
	d.registerDesktopRegistryRoutes(deps.mux, deps.gate)
	d.registerDesktopMandateRoutes(deps.mux, deps.gate)
	d.registerDesktopNotifyRoutes(deps.mux, deps.gate)
	d.registerDesktopRecurrenceRoutes(deps.mux, deps.gate)
	d.registerDesktopEventRoutes(deps.mux, deps.gate)
	d.registerDesktopExecutionRoutes(deps.mux, deps.gate)
	// Execution Control Plane (docs/execution-control-plane.md): поток
	// Execution Events + Intervention Management и Runtime Control. Control
	// Service требует поверхность хранилища ECP (*workspace.Store) — без неё
	// маршруты управления не монтируются (fail-closed, §17.5).
	d.RegisterExecutionEventRoutes(deps.mux, deps.gate)
	if ctrlStore, ok := deps.store.(executionControlStore); ok {
		RegisterExecutionControlRoutes(deps.mux, ExecutionControlDeps{
			Gate:      deps.gate,
			Store:     ctrlStore,
			Signal:    deps.signal,
			Journal:   deps.events,
			Wake:      deps.wake,
			CancelRun: deps.cancelRun,
			// Единый сервисный путь отмены операций (§2.2): фактическая
			// остановка через механику localruntime, а не запись статуса в БД.
			ToolCancel: d.executionToolCancel,
			Sessions:   executionSessionRegistry,
			Log:        deps.log,
		})
	}
	// Аналитика исполнения (§5.2, §12.4; docs/execution-control-plane.md §21
	// «Этап 7») и Alerts/Watch (§12–13, «Этап 6»). Fail-closed: без нужной
	// поверхности хранилища маршруты не монтируются (§17.5).
	if eventReader, ok := deps.store.(execstream.EventReader); ok {
		var users desktopUserResolver
		if resolver, ok := deps.store.(desktopUserResolver); ok {
			users = resolver
		}
		RegisterExecutionAnalyticsRoutes(deps.mux, ExecutionAnalyticsDeps{
			Gate: deps.gate, Events: eventReader, Users: users, Log: deps.log,
		})
		// Evidence Package (§12.4 Unified Execution Environment): пакет
		// свидетельств по рану. Без workspace-хранилища — только журнал (§2.5).
		var evidenceStore execEvidenceStore
		if store, ok := deps.store.(execEvidenceStore); ok {
			evidenceStore = store
		}
		RegisterExecutionEvidenceRoutes(deps.mux, ExecutionEvidenceDeps{
			Gate: deps.gate, Events: eventReader, Store: evidenceStore, Users: users, Log: deps.log,
		})
	}
	if alertStore, ok := deps.store.(execAlertStore); ok {
		RegisterExecutionAlertRoutes(deps.mux, AlertEngineDeps{
			Gate:    deps.gate,
			Store:   alertStore,
			Journal: deps.events,
			Signal:  deps.signal,
			Log:     deps.log,
		})
	}
	// Control Room (§8): сводное состояние исполнений для списка ранов.
	d.registerDesktopControlRoomRoutes(deps.mux, deps.gate)
	d.registerTeamOSRoutes(deps.mux, deps.gate)
}

// ---------------------------------------------------------------------------
// Общие хелперы
// ---------------------------------------------------------------------------

func (d *desktopAPI) user(req *http.Request) (string, bool) {
	userID := requestUserID(req)
	return userID, userID != ""
}

// emitDesktopEvent публикует событие в журнал через durable outbox.
// Происхождение: source.id = "desktop", тип из семейств protocol::events.
func (d *desktopAPI) emitDesktopEvent(ctx context.Context, userID, eventType, entityID string, data map[string]any) {
	d.emitDesktopEventIn(ctx, userID, eventType, entityID, "", "", data)
}

// emitDesktopEventIn — событие с контекстом рана/проекта: привязка к трейсу
// рана в журнале наблюдений (без run событие не попадает в трейс).
func (d *desktopAPI) emitDesktopEventIn(ctx context.Context, userID, eventType, entityID, runID, project string, data map[string]any) {
	if d.events == nil {
		return
	}
	if data == nil {
		data = map[string]any{}
	}
	data["user_id"] = userID
	ev := observation.Event{
		Schema:     observation.Schema,
		EventID:    "desktop/" + eventType + "/" + entityID + "/" + time.Now().UTC().Format("20060102T150405.000000000"),
		OccurredAt: time.Now().UTC(),
		Source:     observation.Source{ID: "desktop", Integration: "temporality-desktop", Version: "1"},
		Context:    observation.Context{Task: entityID, Run: runID, Project: project, Actor: observation.Actor{ID: userID, Type: "user"}},
		Type:       eventType,
		Data:       data,
	}
	if err := d.events.Enqueue(ctx, ev); err != nil {
		d.log.Warn("desktop: event enqueue failed", "type", eventType, "err", err)
	}
	if d.wake != nil {
		d.wake.Notify("")
	}
}

// decodeDesktopBody разбирает JSON-тело команды.
func decodeDesktopBody(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return false
	}
	return true
}
