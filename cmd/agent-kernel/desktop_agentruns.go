package main

// Фоновые раны пользователя из журнала наблюдений (§6.3, веб-аналог —
// debugger/src/AgentRuns.tsx). Список agent-tasks строится на workspace_run
// (ListRunsByActor) и не видит conversation-запуски, когда токен десктопа —
// статический: principal.Subject («ruslan») не совпадает с actor ранов
// (id пользователя БД из exec_context/journal), и всё фоновое невидимо из
// клиента. Здесь список читается из журнала: run.started по актору + всё ещё
// живые раны (state=running, без терминального близнеца где бы то ни было) +
// терминальные события для статусов. Актор запроса резолвится в пользователя
// БД тем же способом, что и в точках запуска (GetUserByToken), поэтому ран,
// запущенный из Matrix/DM тем же человеком, виден.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/activity"
	"github.com/temporality-project/temporality/workspace"
)

const (
	// Свежее окно списка: как RUNS_LIMIT веб-отладчика.
	desktopAgentRunsLimit = 100
	// Всё ещё бегущие раны любого возраста (state=running): зависший вчерашний
	// ран не должен выпадать из списка — именно их и ищут, «что там происходит».
	desktopAgentRunsRunningLimit = 200
	// Терминальные события (одна desc-страница на все три типа): статусы строк.
	desktopAgentRunsTerminalLimit = 400
	// Трейс карточки рана: журнал читается целиком, asc-пагинацией (как в
	// collectAgentRunActivity) — на длинных ранах ходы больше не выпадают и
	// нумерация «Ход N» идёт с первого, а окно не открывается в середине
	// хода. Потолок сырых событий ограничивает бесконечный ран;
	// desktopAgentRunTraceLimit — потолок записей трейса (после слияния
	// tool-пар): при переполнении срез по границе хода и честная пометка
	// trace_truncated в карточке.
	desktopAgentRunTracePageSize    = 500
	desktopAgentRunTraceEventsLimit = 5000
	desktopAgentRunTraceLimit       = 1200
	// Пагинация событий для Activity UI: страница журнала за один проход.
	desktopAgentRunActivityPageSize = 500
	// Потолок событий рана в ответе Activity UI: свёртка видит весь журнал,
	// но запрос обязан быть ограничен.
	desktopAgentRunActivityLimit = 5000
	// Потолок разворачиваемого тела записи трейса: output run_command
	// обрезается до хвоста (ошибки в конце информативнее), тексты модели ядро
	// само держит в пределах 4096 (workflow.go, emit model.text_delta).
	desktopAgentRunTraceDetailLimit = 4000
)

// desktopUserResolver — резолв bearer-токена и логина в пользователя БД
// (workspace.Store удовлетворяет; тестовые фейки — нет, там работает subject).
type desktopUserResolver interface {
	GetUserByToken(ctx context.Context, token string) (workspace.User, error)
	GetUserByLogin(ctx context.Context, login string) (workspace.User, error)
}

// desktopAgentRun — строка списка фоновых ранов.
type desktopAgentRun struct {
	RunID       string `json:"run_id"`
	TaskID      string `json:"task_id,omitempty"`
	Project     string `json:"project,omitempty"`
	AgentID     string `json:"agent_id,omitempty"`
	Title       string `json:"title"`
	Status      string `json:"status"` // running | blocked | completed | failed | cancelled
	Actor       string `json:"actor,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	CompletedAt string `json:"completed_at,omitempty"`
	Error       string `json:"error,omitempty"`
	// Поток диалога, из которого запущен ран (пусто — ран не из разговора):
	// кнопка «открыть диалог» в панели «Работа агентов» ведёт в беседу-родитель.
	DialogID string `json:"dialog_id,omitempty"`
}

// desktopRunThreadResolver — хранилище, умеющее отвечать «из какого диалога
// запущен ран» (workspace.Store; тестовым фейкам поле остаётся пустым).
type desktopRunThreadResolver interface {
	ConversationThreadIDsByTasks(ctx context.Context, taskIDs, runIDs []string) (map[string]string, error)
}

// desktopRunThreads — диалоги-родители ранов одним запросом; ошибка не
// роняет список — раны остаются без dialog_id (кнопка не рисуется).
func (d *desktopAPI) desktopRunThreads(ctx context.Context, runs []desktopAgentRun) map[string]string {
	resolver, ok := d.store.(desktopRunThreadResolver)
	if !ok || len(runs) == 0 {
		return nil
	}
	taskIDs := make([]string, 0, len(runs))
	runIDs := make([]string, 0, len(runs))
	for _, run := range runs {
		if run.TaskID != "" {
			taskIDs = append(taskIDs, run.TaskID)
		}
		if run.RunID != "" {
			runIDs = append(runIDs, run.RunID)
		}
	}
	threads, err := resolver.ConversationThreadIDsByTasks(ctx, taskIDs, runIDs)
	if err != nil {
		d.log.Warn("desktop agent runs: thread lookup failed", "err", err)
		return nil
	}
	return threads
}

// desktopAgentRunTraceEntry — событие трейса карточки рана: заголовок строки
// (Text) и разворачиваемое тело (Detail). Как в веб-трейсе (TraceLayers):
// тексты модели — markdown (кумулятивный text_delta хода, тот же источник,
// что responsesByTurn), tool-операции слиты в одну запись по operation_id
// (started + completed/failed) с длительностью; незакрытая операция остаётся
// записью tool.running до следующего обновления карточки.
type desktopAgentRunTraceEntry struct {
	OccurredAt string `json:"occurred_at"`
	Event      string `json:"event"`
	Text       string `json:"text,omitempty"`
	Detail     string `json:"detail,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Turn       int    `json:"turn,omitempty"`
	Tokens     int    `json:"tokens,omitempty"`
	ExitCode   int    `json:"exit_code,omitempty"`
	Markdown   bool   `json:"markdown,omitempty"`
	Running    bool   `json:"running,omitempty"`
	// Идентификатор операции консоли: по нему клиент запрашивает живой
	// вывод run_command (GET /v1/agent/console/{operationID}).
	OperationID string `json:"operation_id,omitempty"`
	// Превью вызова инструмента: nil, если показывать нечего.
	Preview *desktopTracePreview `json:"preview,omitempty"`
}

// desktopTracePreview — источник превью для UI: картинки и фрагменты файлов
// у вызова инструмента. Что именно показать, решает клиент (общий
// tracePreviewOf в packages/ui-core/src/trace/preview.ts — тот же код в
// веб-трейсе), ядро лишь пересылает поля события как есть.
type desktopTracePreview struct {
	Run       string                 `json:"run,omitempty"`
	Tool      string                 `json:"tool,omitempty"`
	Arguments string                 `json:"arguments,omitempty"`
	Images    []desktopTraceImageRef `json:"images,omitempty"`
}

// desktopTraceImageRef — ссылка на сохранённую картинку (originals в
// data.images): имя и тип, остальное клиент достаёт из журнала сами.
type desktopTraceImageRef struct {
	Name     string `json:"name"`
	MIMEType string `json:"mime_type,omitempty"`
}

// desktopAgentRunDetail — карточка рана: итог работы + компактный трейс.
// Ответ агента берётся из agent.summary (data.answer) — тот же текст, что
// доставляется в диалог; workspace_run.answer и get_task_details здесь не
// участвуют, чтобы карточка работала и для ранов без conversation-линка.
type desktopAgentRunDetail struct {
	RunID       string                      `json:"run_id"`
	TaskID      string                      `json:"task_id,omitempty"`
	Project     string                      `json:"project,omitempty"`
	AgentID     string                      `json:"agent_id,omitempty"`
	Title       string                      `json:"title"`
	Status      string                      `json:"status"`
	StartedAt   string                      `json:"started_at,omitempty"`
	CompletedAt string                      `json:"completed_at,omitempty"`
	Answer      string                      `json:"answer,omitempty"`
	Error       string                      `json:"error,omitempty"`
	Trace       []desktopAgentRunTraceEntry `json:"trace"`
	// Журнал длиннее потолка (событий или записей): трейс урезан по границе
	// хода, старые ходы выпали — UI показывает пометку «показаны последние
	// ходы» вместо молчаливой потери начала.
	TraceTruncated bool `json:"trace_truncated,omitempty"`
}

func (d *desktopAPI) registerDesktopAgentRunRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("GET /v1/desktop/agent-runs", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		owners := d.desktopRunActors(req)
		if len(owners) == 0 {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		runs := d.collectAgentRuns(req.Context(), owners)
		writeJSON(w, http.StatusOK, map[string]any{"agent_runs": runs})
	})

	mux.HandleFunc("GET /v1/desktop/agent-runs/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		owners := d.desktopRunActors(req)
		if len(owners) == 0 {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		detail, ok := d.collectAgentRunDetail(req.Context(), owners, req.PathValue("id"))
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		writeJSON(w, http.StatusOK, detail)
	})

	mux.HandleFunc("GET /v1/desktop/agent-runs/{id}/activity", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		owners := d.desktopRunActors(req)
		if len(owners) == 0 {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		payload, ok := d.collectAgentRunActivity(req.Context(), owners, req.PathValue("id"))
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		writeJSON(w, http.StatusOK, payload)
	})
}

// desktopAgentRunActivity — ответ Activity UI (docs/agent-observability.md
// §4.3, §12): снапшот и события Unified Activity Protocol одного рана плюс
// агрегаты Focus Map (§7) и Execution Health (§8). Нормализация и свёртка —
// общий пакет observation/activity: тот же контракт, что у
// /v1/observations/runs/activity веб-журнала (§11.2 «Desktop не должен быть
// урезанной копией Web»).
type desktopAgentRunActivity struct {
	Snapshot   activity.Snapshot         `json:"snapshot"`
	Events     []activity.Event          `json:"events"`
	Focus      activity.FocusMap         `json:"focus"`
	Health     activity.ExecutionHealth  `json:"health"`
	Graph      activity.ExecutionGraph   `json:"graph"`
	Supervisor activity.SupervisorReport `json:"supervisor"`
}

// collectAgentRunActivity — события рана в порядке журнала (сквозной
// sequence назначает нормализатор) и их свёртка в снапшот. Владелец
// обязателен, как в collectAgentRunDetail: чужой ран отвечает 404.
func (d *desktopAPI) collectAgentRunActivity(ctx context.Context, owners []string, runID string) (desktopAgentRunActivity, bool) {
	result := desktopAgentRunActivity{Events: []activity.Event{}}
	if runID == "" {
		return result, false
	}
	events := []observation.Event{}
	cursor := ""
	for len(events) < desktopAgentRunActivityLimit {
		query := desktopJournalParam(map[string]string{
			"run": runID, "order": "asc", "limit": strconv.Itoa(desktopAgentRunActivityPageSize),
		})
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		page, next := d.desktopJournalEventsPage(ctx, query)
		events = append(events, page...)
		if next == "" || len(page) == 0 {
			break
		}
		cursor = next
	}
	// run.started несёт владельца и заголовок; из выборки он мог выпасть
	// только на пустом журнале — деградируем отдельным запросом (как в
	// collectAgentRunDetail).
	startedEvent, haveStarted := observation.Event{}, false
	for _, ev := range events {
		if ev.Type == "run.started" {
			startedEvent, haveStarted = ev, true
			break
		}
	}
	if !haveStarted {
		for _, ev := range d.desktopJournalEvents(ctx, desktopJournalParam(map[string]string{
			"run": runID, "type": "run.started", "limit": "1",
		})) {
			startedEvent, haveStarted = ev, true
			break
		}
	}
	if !haveStarted {
		return result, false
	}
	ownerKnown := false
	for _, owner := range owners {
		if startedEvent.Context.Actor.ID == owner {
			ownerKnown = true
			break
		}
	}
	if !ownerKnown {
		return result, false
	}
	normalized := activity.NormalizeAll(events)
	result.Events = normalized
	result.Snapshot = activity.Fold(normalized)
	result.Focus = activity.BuildFocusMap(normalized)
	result.Health = activity.ComputeHealth(normalized, time.Now())
	result.Graph = activity.BuildExecutionGraph(normalized)
	result.Supervisor = activity.AnalyzeSupervisor(normalized, time.Now())
	return result, true
}

// desktopRunActors — кандидаты владельца ранов для токена запроса: principal
// (UserID пользовательского токена или subject статического), затем
// пользователь БД по bearer-токену и по логину. Дедуп сохраняет порядок
// приоритета.
func (d *desktopAPI) desktopRunActors(req *http.Request) []string {
	owners := []string{}
	seen := map[string]bool{}
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		owners = append(owners, id)
	}
	principalID := requestUserID(req)
	add(principalID)
	if resolver, ok := d.store.(desktopUserResolver); ok {
		if token, _ := controlplane.BearerToken(req); token != "" {
			if user, err := resolver.GetUserByToken(req.Context(), token); err == nil {
				add(user.ID)
			}
		}
		if principalID != "" {
			if user, err := resolver.GetUserByLogin(req.Context(), principalID); err == nil {
				add(user.ID)
			}
		}
	}
	return owners
}

// desktopJournalParam — query одного журнального запроса.
func desktopJournalParam(params map[string]string) url.Values {
	values := url.Values{}
	for key, value := range params {
		values.Set(key, value)
	}
	return values
}

// desktopRunStatuses — статусы и моменты завершения по run_id: одна
// desc-страница терминальных событий (первая встреча в desc — последняя по
// времени, повторные завершения продолжений не перетирают её).
func (d *desktopAPI) desktopRunStatuses(ctx context.Context) (map[string]string, map[string]time.Time, map[string]string) {
	statuses := map[string]string{}
	completedAt := map[string]time.Time{}
	notes := map[string]string{}
	events := d.desktopJournalEvents(ctx, desktopJournalParam(map[string]string{
		"types": "run.completed,run.failed,run.cancelled",
		"order": "desc",
		"limit": strconv.Itoa(desktopAgentRunsTerminalLimit),
	}))
	for _, ev := range events {
		if ev.Context.Run == "" || statuses[ev.Context.Run] != "" {
			continue
		}
		switch ev.Type {
		case "run.completed":
			// Не «completed» по умолчанию: forced-finale ран (turn_limit и др.)
			// закрыл журнал run.completed, но задачу не довёл — список обязан
			// показывать это так же, как карточка (desktopRunOutcomeStatus).
			status, note := desktopRunOutcomeStatus(desktopEventText(ev, "status"))
			statuses[ev.Context.Run] = status
			if note != "" {
				notes[ev.Context.Run] = note
			}
		case "run.failed":
			statuses[ev.Context.Run] = "failed"
		case "run.cancelled":
			statuses[ev.Context.Run] = "cancelled"
		default:
			continue
		}
		completedAt[ev.Context.Run] = ev.OccurredAt
	}
	return statuses, completedAt, notes
}

// desktopRunStarted — run.started кандидата-владельца: свежее окно плюс всё
// ещё бегущие раны любого возраста (state=running матчится журналом по всему
// корпусу). Дедуп по run_id, новая страница перезаписывает старую.
func (d *desktopAPI) desktopRunStarted(ctx context.Context, actor string) map[string]observation.Event {
	started := map[string]observation.Event{}
	for _, params := range []map[string]string{
		{"type": "run.started", "actor": actor, "order": "desc", "limit": strconv.Itoa(desktopAgentRunsLimit)},
		{"type": "run.started", "actor": actor, "state": "running", "order": "desc", "limit": strconv.Itoa(desktopAgentRunsRunningLimit)},
	} {
		for _, ev := range d.desktopJournalEvents(ctx, desktopJournalParam(params)) {
			if ev.Context.Run != "" {
				started[ev.Context.Run] = ev
			}
		}
	}
	return started
}

// collectAgentRuns — список фоновых ранов владельца, новые вперёд.
func (d *desktopAPI) collectAgentRuns(ctx context.Context, owners []string) []desktopAgentRun {
	statuses, completedAt, notes := d.desktopRunStatuses(ctx)
	started := map[string]observation.Event{}
	for _, actor := range owners {
		for run, ev := range d.desktopRunStarted(ctx, actor) {
			started[run] = ev
		}
	}
	pendingApprovals := d.desktopPendingApprovalsForOwners(ctx, owners)
	runs := []desktopAgentRun{}
	for runID, ev := range started {
		status := statuses[runID]
		if status == "" {
			status = "running"
		}
		errNote := notes[runID]
		if status == "running" {
			if hreq, ok := desktopPendingApprovalForRun(pendingApprovals, runID); ok {
				status = "blocked"
				if reason := desktopTruncateReason(desktopHumanRequestReason(hreq), 180); reason != "" {
					errNote = reason
				}
			}
		}
		runs = append(runs, desktopAgentRun{
			RunID:       runID,
			TaskID:      desktopRunTaskID(ev),
			Project:     ev.Context.Project,
			AgentID:     desktopEventText(ev, "agent_id"),
			Title:       desktopRunTitleOf(ev),
			Status:      status,
			Actor:       ev.Context.Actor.ID,
			StartedAt:   ev.OccurredAt.Format(time.RFC3339Nano),
			CompletedAt: desktopRFC3339(completedAt[runID]),
			Error:       errNote,
		})
	}
	sort.SliceStable(runs, func(i, k int) bool {
		return runs[i].StartedAt > runs[k].StartedAt
	})
	// Ран знает свой диалог-родитель: «открыть диалог» в панели ранов ведёт
	// к беседе, из которой запущена работа (§8.2 «перейти к агенту»).
	threads := d.desktopRunThreads(ctx, runs)
	for i := range runs {
		if id := threads[runs[i].RunID]; id != "" {
			runs[i].DialogID = desktopThreadIDFromKey(id)
		} else if id := threads[runs[i].TaskID]; id != "" {
			runs[i].DialogID = desktopThreadIDFromKey(id)
		}
	}
	return runs
}

// collectAgentRunDetail — карточка рана: запуск (владелец обязателен — чужой
// ран отвечает 404, не раскрывая существование), терминальное событие,
// ответ агента из agent.summary и трейс по всему журналу рана.
func (d *desktopAPI) collectAgentRunDetail(ctx context.Context, owners []string, runID string) (desktopAgentRunDetail, bool) {
	detail := desktopAgentRunDetail{RunID: runID, Trace: []desktopAgentRunTraceEntry{}}
	if runID == "" {
		return detail, false
	}
	// Журнал рана читается целиком, asc-пагинацией (как в
	// collectAgentRunActivity). Хвостовое окно на длинном ране открывалось в
	// середине хода: старые ходы выпадали, нумерация «Ход N» начиналась с
	// середины, верхняя строка трейса была обрезанной.
	events := []observation.Event{}
	cursor := ""
	rawTruncated := false
	for {
		query := desktopJournalParam(map[string]string{
			"run": runID, "order": "asc", "limit": strconv.Itoa(desktopAgentRunTracePageSize),
		})
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		page, next := d.desktopJournalEventsPage(ctx, query)
		events = append(events, page...)
		if next == "" || len(page) == 0 {
			break
		}
		cursor = next
		if len(events) >= desktopAgentRunTraceEventsLimit {
			rawTruncated = true
			break
		}
	}
	// В полном журнале run.started есть всегда; отдельный запрос — защита от
	// журнала, потерявшего старт (он несёт владельца, заголовок и момент).
	var startedEvent observation.Event
	haveStarted := false
	for _, ev := range events {
		if ev.Type == "run.started" {
			startedEvent, haveStarted = ev, true
			break
		}
	}
	if !haveStarted {
		for _, ev := range d.desktopJournalEvents(ctx, desktopJournalParam(map[string]string{
			"run": runID, "type": "run.started", "limit": "1",
		})) {
			startedEvent, haveStarted = ev, true
			break
		}
	}
	if !haveStarted {
		return detail, false
	}
	ownerKnown := false
	for _, owner := range owners {
		if startedEvent.Context.Actor.ID == owner {
			ownerKnown = true
			break
		}
	}
	if !ownerKnown {
		return detail, false
	}

	detail.TaskID = desktopRunTaskID(startedEvent)
	detail.Project = startedEvent.Context.Project
	detail.AgentID = desktopEventText(startedEvent, "agent_id")
	detail.Title = desktopRunTitleOf(startedEvent)
	detail.StartedAt = startedEvent.OccurredAt.Format(time.RFC3339Nano)
	detail.Status = "running"
	// asc-журнал: последние по времени терминальное событие и agent.summary
	// перетирают более ранние — тот же итог, что «первая встреча в desc».
	for _, ev := range events {
		switch ev.Type {
		case "run.completed":
			// Статус — из события, а не по умолчанию «completed»: forced-finale
			// раны (turn_limit и др.) завершились с отчётом, но не выполнили задачу
			// до конца — карточка обязана это показывать.
			status, note := desktopRunOutcomeStatus(desktopEventText(ev, "status"))
			detail.Status = status
			if note != "" {
				detail.Error = note
			}
			detail.CompletedAt = desktopRFC3339(ev.OccurredAt)
		case "run.failed":
			detail.Status = "failed"
			detail.CompletedAt = desktopRFC3339(ev.OccurredAt)
			detail.Error = desktopEventText(ev, "error_type", "error")
		case "run.cancelled":
			detail.Status = "cancelled"
			detail.CompletedAt = desktopRFC3339(ev.OccurredAt)
		case "agent.summary":
			detail.Answer = desktopEventText(ev, "answer")
		}
	}
	if detail.Status == "running" {
		pendingApprovals := d.desktopPendingApprovalsForOwners(ctx, owners)
		if hreq, ok := desktopPendingApprovalForRun(pendingApprovals, runID); ok {
			detail.Status = "blocked"
			if reason := desktopTruncateReason(desktopHumanRequestReason(hreq), 180); reason != "" {
				detail.Error = reason
			}
		}
	}
	// Трейс, старые сверху: сырые события (уже asc) сливаются в записи
	// карточки (tool-парные операции — в одну строку с длительностью, тексты
	// модели — кумулятивный дельта хода); при переполнении — срез по границе
	// хода и пометка trace_truncated.
	var traceTruncated bool
	detail.Trace, traceTruncated = desktopRunTrace(events, startedEvent, runID, desktopAgentRunTraceLimit)
	detail.TraceTruncated = rawTruncated || traceTruncated
	return detail, true
}

// desktopRunTrace — записи карточки из asc-журнала рана. run.started
// добавляется явно, turn.started/turn.completed и события без человеческого
// текста в карточку не попадают — они шум, ход читается по модельным записям
// и времени. При переполнении лимита записей срез идёт по границе хода (как
// turnAlignedWindow веба): окно, открывающееся в середине хода, рвёт секцию
// «Ход N». Второй результат — признак урезанного трейса. runID — идентификатор
// рана запроса: последний fallback для превью, когда у события и стартового
// события контекст пуст.
func desktopRunTrace(events []observation.Event, startedEvent observation.Event, runID string, limit int) ([]desktopAgentRunTraceEntry, bool) {
	entries := []desktopAgentRunTraceEntry{{
		OccurredAt: startedEvent.OccurredAt.Format(time.RFC3339Nano),
		Event:      startedEvent.Type,
		Text:       desktopEventText(startedEvent, "title"),
	}}
	type openOp struct {
		tool      string
		startedAt time.Time
		liveAt    int // индекс записи tool.running, помечается к удалению при закрытии
	}
	ops := map[string]openOp{}
	turnText := map[int]string{}
	turnReasoning := map[int]string{}
	// Текущий ход: маркеры turn.* не попадают в строки, но помечают каждую
	// запись номером хода — карточка группирует трейс по «Ход N», как веб.
	// Окно журнала может начинаться в середине хода (turn.started выпал), поэтому
	// глобальный номер берётся из события, а счётчик — fallback для старых
	// журналов без data.turn: иначе записи одного хода получают разные метки
	// (счётчик от окна против честного data.turn у model.completed) и секции
	// в карточке чередуются.
	turn := 0
	// Последний ход с известным номером: в журнале tools идут после
	// model.completed своего хода, поэтому когда окно началось в середине
	// хода (turn==0), tool-записи наследуют номер от модели.
	lastModelTurn := 0
	entryTurn := func() int {
		if turn == 0 {
			return lastModelTurn
		}
		return turn
	}
	// Run для превью: контекст события → контекст стартового события → runID
	// запроса (часть событий журнала приходит без контекста рана).
	previewRun := func(ev observation.Event) string {
		return firstNonEmptyText(firstNonEmptyText(ev.Context.Run, startedEvent.Context.Run), runID)
	}
	for _, ev := range events {
		switch ev.Type {
		case "run.started":
			continue
		case "turn.started":
			if n := desktopEventInt(ev, "turn"); n > 0 {
				turn = n
			} else {
				turn++
			}
			continue
		case "turn.completed":
			continue
		case "model.text_delta", "model.reasoning":
			// Дельты куммулятивны (последняя = финальный текст хода), в журнал
			// идут на каждый чанк — храню только последнюю, рендер на
			// model.completed.
			evTurn := desktopEventInt(ev, "turn")
			if evTurn == 0 {
				evTurn = turn
			}
			text := desktopEventText(ev, "text")
			if evTurn <= 0 || text == "" {
				continue
			}
			if ev.Type == "model.reasoning" {
				turnReasoning[evTurn] = text
			} else {
				turnText[evTurn] = text
			}
		case "model.completed":
			evTurn := desktopEventInt(ev, "turn")
			if evTurn == 0 {
				evTurn = turn
			}
			if evTurn > 0 {
				lastModelTurn = evTurn
			}
			at := ev.OccurredAt.Format(time.RFC3339Nano)
			if reasoning := turnReasoning[evTurn]; reasoning != "" {
				entries = append(entries, desktopAgentRunTraceEntry{
					OccurredAt: at, Event: "model.reasoning", Turn: evTurn,
					Detail: desktopTraceClip(reasoning), Markdown: true,
				})
				delete(turnReasoning, evTurn)
			}
			text := turnText[evTurn]
			delete(turnText, evTurn)
			entries = append(entries, desktopAgentRunTraceEntry{
				OccurredAt: at, Event: "model.completed", Turn: evTurn,
				Tokens:   desktopEventInt(ev, "total_tokens"),
				Detail:   desktopTraceClip(text),
				Markdown: text != "",
			})
		case "tool.started":
			opID := desktopEventOpID(ev)
			tool := desktopEventText(ev, "tool")
			entries = append(entries, desktopAgentRunTraceEntry{
				OccurredAt:  ev.OccurredAt.Format(time.RFC3339Nano),
				Event:       "tool.running",
				Text:        tool,
				Turn:        entryTurn(),
				Running:     true,
				OperationID: desktopEventText(ev, "operation_id"),
				Preview:     desktopTracePreviewOf(ev, previewRun(ev), tool),
			})
			ops[opID] = openOp{tool: tool, startedAt: ev.OccurredAt, liveAt: len(entries) - 1}
		case "tool.completed", "tool.failed", "tool.blocked", "operation.reconciled":
			opID := desktopEventOpID(ev)
			op, open := ops[opID]
			delete(ops, opID)
			tool := firstNonEmptyText(desktopEventText(ev, "tool"), op.tool)
			entry := desktopAgentRunTraceEntry{
				OccurredAt:  ev.OccurredAt.Format(time.RFC3339Nano),
				Event:       ev.Type,
				Text:        tool,
				Turn:        entryTurn(),
				OperationID: desktopEventText(ev, "operation_id"),
				Preview:     desktopTracePreviewOf(ev, previewRun(ev), tool),
			}
			if open {
				entry.DurationMs = ev.OccurredAt.Sub(op.startedAt).Milliseconds()
				// Живая запись старта перезаписывается завершённой строкой.
				entries[op.liveAt] = desktopAgentRunTraceEntry{}
			}
			switch ev.Type {
			case "tool.completed":
				entry.Detail = desktopTraceClip(desktopEventText(ev, "output"))
				entry.ExitCode = desktopEventInt(ev, "exit_code")
			case "tool.failed":
				entry.Detail = desktopTraceClip(desktopEventText(ev, "error"))
			}
			entries = append(entries, entry)
		case "agent.summary":
			entries = append(entries, desktopAgentRunTraceEntry{
				OccurredAt: ev.OccurredAt.Format(time.RFC3339Nano),
				Event:      ev.Type,
				Detail:     desktopTraceClip(desktopEventText(ev, "answer")),
				Markdown:   true,
			})
		default:
			// Остальное (approval.*, hint.*, saga.*, делегации) — общий вид с
			// человеческим текстом; события без текста карточку не шумят.
			text := desktopRunTraceText(ev)
			if text == "" {
				continue
			}
			entries = append(entries, desktopAgentRunTraceEntry{
				OccurredAt: ev.OccurredAt.Format(time.RFC3339Nano),
				Event:      ev.Type,
				Text:       text,
				Turn:       entryTurn(),
			})
		}
	}
	// Убрать перезаписанные живые записи; run.started закреплён первым.
	merged := entries[:0]
	for _, entry := range entries {
		if entry.Event != "" {
			merged = append(merged, entry)
		}
	}
	truncated := false
	if len(merged) > limit {
		truncated = true
		// Срез по границе хода: раздвигаем окно назад до начала хода, который
		// иначе открылся бы в середине (записи одного хода держатся вместе,
		// run.started остаётся первым). Нулевой Turn (строки вне ходов) и
		// первая запись после run.started срез не двигают.
		cut := len(merged) - limit + 1
		for cut > 1 && merged[cut-1].Turn != 0 && merged[cut-1].Turn == merged[cut].Turn {
			cut--
		}
		merged = append([]desktopAgentRunTraceEntry{merged[0]}, merged[cut:]...)
	}
	return merged, truncated
}

// desktopEventOpID — ключ связки started+terminal; без operation_id каждая
// запись сама себе ключ (fallback event_id, как operationKey веб-трейса).
func desktopEventOpID(ev observation.Event) string {
	if id := desktopEventText(ev, "operation_id"); id != "" {
		return id
	}
	return ev.EventID
}

// desktopEventInt — целочисленное поле data (журнал сериализует числа float64).
func desktopEventInt(ev observation.Event, key string) int {
	if value, ok := ev.Data[key].(float64); ok {
		return int(value)
	}
	return 0
}

// firstNonEmptyText — первый непустой из двух кандидатов заголовка строки.
func firstNonEmptyText(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// desktopTraceClip — потолок разворачиваемого тела: у output берётся хвост
// (ошибки в конце информативнее), граница выравнивается по руне.
func desktopTraceClip(text string) string {
	if len(text) <= desktopAgentRunTraceDetailLimit {
		return text
	}
	clipped := text[len(text)-desktopAgentRunTraceDetailLimit:]
	for len(clipped) > 0 && !utf8.ValidString(clipped) {
		clipped = clipped[1:]
	}
	return "…" + clipped
}

// desktopTracePreviewOf — источник превью для UI из tool-события: картинки
// (data.images) и фрагменты файлов (data.arguments). Ядро не решает, что
// показывать, — только пересылает поля события как есть (общий tracePreviewOf
// в packages/ui-core/src/trace/preview.ts). Если непустого ни одного поля —
// nil, чтобы omitempty убрал превью из ответа целиком.
func desktopTracePreviewOf(ev observation.Event, run, tool string) *desktopTracePreview {
	preview := &desktopTracePreview{
		Run:       run,
		Tool:      tool,
		Arguments: desktopTracePreviewArguments(ev),
		Images:    desktopTracePreviewImages(ev),
	}
	if preview.Run == "" && preview.Tool == "" && preview.Arguments == "" && len(preview.Images) == 0 {
		return nil
	}
	return preview
}

// desktopTracePreviewArguments — data.arguments вызова: строка как есть,
// объект — сериализацией; затем защита размера ответа (desktopTraceClipArguments).
func desktopTracePreviewArguments(ev observation.Event) string {
	switch value := ev.Data["arguments"].(type) {
	case string:
		return desktopTraceClipArguments(value)
	case map[string]any:
		encoded, err := json.Marshal(value)
		if err != nil {
			return ""
		}
		return desktopTraceClipArguments(string(encoded))
	default:
		return ""
	}
}

// desktopTraceClipArguments — потолок размера аргументов в ответе: если это
// JSON-объект, усекаются только строковые content/new_string (файловый
// фрагмент — то, что и так длинное), объект сериализуется обратно и остаётся
// валидным JSON. Если разбор не удался (сырой текст, массив, число) — усечению
// подлежит сырая строка. Константа, не число-литерал: тот же потолок, что у
// разворачиваемого тела записи.
func desktopTraceClipArguments(text string) string {
	var object map[string]any
	if err := json.Unmarshal([]byte(text), &object); err != nil {
		return desktopTraceClipRunes(text, desktopAgentRunTraceDetailLimit)
	}
	for _, key := range []string{"content", "new_string"} {
		if value, ok := object[key].(string); ok {
			object[key] = desktopTraceClipRunes(value, desktopAgentRunTraceDetailLimit)
		}
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		// Недостижимо: объект собран из JSON — но без надёжного фолбэка
		// карточка получила бы пустое превью вместо усечённого.
		return desktopTraceClipRunes(text, desktopAgentRunTraceDetailLimit)
	}
	return string(encoded)
}

// desktopTraceClipRunes — усечение до limit рун по границе руны: байтовое
// сечение рвало бы многобайтовые символы (в контенте файла — кириллица).
func desktopTraceClipRunes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	runes := 0
	for i := range text {
		if runes == limit {
			return text[:i]
		}
		runes++
	}
	return text
}

// desktopTracePreviewImages — ссылки на картинки originals из data.images:
// только name (обязательный) и mime_type, если он строка; без пригодных
// ссылок — nil, чтобы превью не появлялось с пустым списком.
func desktopTracePreviewImages(ev observation.Event) []desktopTraceImageRef {
	items, ok := ev.Data["images"].([]any)
	if !ok {
		return nil
	}
	var images []desktopTraceImageRef
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, ok := object["name"].(string)
		if !ok || name == "" {
			continue
		}
		ref := desktopTraceImageRef{Name: name}
		if mime, ok := object["mime_type"].(string); ok {
			ref.MIMEType = mime
		}
		images = append(images, ref)
	}
	return images
}

// desktopRunTaskID — связанная задача: контекст рана, затем данные события.
func desktopRunTaskID(ev observation.Event) string {
	if task := ev.Context.Task; task != "" {
		return task
	}
	return desktopEventText(ev, "task_id")
}

// desktopRunTitleOf — лестница заголовка: title события → задача → ран.
func desktopRunTitleOf(ev observation.Event) string {
	if title := desktopEventText(ev, "title"); title != "" {
		return title
	}
	if task := desktopRunTaskID(ev); task != "" {
		return task
	}
	return ev.Context.Run
}

// desktopRunLimitNotes — чем именно остановлен принудительный финал рана
// (ключ — статус run.completed из workflow.go).
var desktopRunLimitNotes = map[string]string{
	"turn_limit":   "the turn budget was exhausted",
	"time_limit":   "the time budget was exhausted",
	"token_limit":  "the token budget was exhausted",
	"budget_limit": "the cost budget was exhausted",
}

// desktopRunOutcomeStatus — статус рана по данным run.completed, приведённый
// к контракту десктопа (AgentRunStatus: running | completed | failed |
// cancelled; ui RunsPanel индексирует по нему тон и i18n — неизвестное
// значение роняет карточку).
//
// Пустой status — обычное завершение (runCompletedTotals его не несёт);
// succeeded — легаси-написание. Принудительный финал (turn_limit, time_limit,
// token_limit, budget_limit: workflow.go forced finale, emitChainOutcome)
// добавил ответ без инструментов, но задачу не гарантированно довёл — это
// failed с пояснением вместо «Завершена»: карточка обязана показывать, что
// ран остановлен лимитом (ран bgtask-61504248: 9 ходов, 0 файлов на диске).
// Второе значение — пояснение в error, пустое для честного завершения.
func desktopRunOutcomeStatus(status string) (string, string) {
	switch status {
	case "", "completed", "succeeded":
		return "completed", ""
	case "failed":
		return "failed", ""
	case "cancelled", "canceled":
		// canceled — американское написание Temporal (как normalizeRunStatus веба).
		return "cancelled", ""
	case "turn_limit", "time_limit", "token_limit", "budget_limit":
		return "failed", "stopped by " + status + ": " + desktopRunLimitNotes[status] +
			" — the agent gave a final answer without tools, the task may be incomplete"
	default:
		// Незнакомый терминальный статус журнала не должен ронять UI: это
		// завершение с нестандартным исходом — честнее показать failed.
		return "failed", "run finished with status " + status
	}
}

// desktopRunTraceText — человеческий текст события трейса: инструмент, ошибка,
// вопрос, заметка. Полные данные остаются в журнале; карточка — обзор.
func desktopRunTraceText(ev observation.Event) string {
	switch {
	case desktopEventText(ev, "tool") != "":
		return desktopEventText(ev, "tool")
	case desktopEventText(ev, "error") != "":
		return desktopEventText(ev, "error")
	case desktopEventText(ev, "question") != "":
		return desktopEventText(ev, "question")
	case desktopEventText(ev, "text") != "":
		return desktopEventText(ev, "text")
	default:
		return ""
	}
}

func desktopRFC3339(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.Format(time.RFC3339Nano)
}
