package main

// Этап 7 Execution Control Plane — аналитика исполнения
// (docs/execution-control-plane.md §5.2 Intent Map, §12.4 план-факт,
// §14.2 состояния операций, §5.3 Operation Details: только данные).
//
// Read-only деривативы поверх журнала наблюдений (§19.4): новые хранилища и
// таблицы не создаются, вывод строится только из зафиксированных событий
// цепочки рана. Это НЕ раскрытие chain-of-thought (§5.2): заявленные действия
// берутся из структурированных планов (plan.started/plan.task.*), цель — из
// run.started.request/title и plan.started.goal, фактические действия — из
// цепочек operation.*/tool.*. Тексты модели заявленными действиями не являются.
//
// Маршруты (регистрация — RegisterExecutionAnalyticsRoutes; точка подключения
// рядом с RegisterExecutionControlRoutes в desktopapi.go):
//
//	GET /v1/desktop/execution/analytics/runs/{id}/intent-map  — Intent Map (§5.2)
//	GET /v1/desktop/execution/analytics/runs/{id}/deviations — находки план-факт (§12.4)
//	GET /v1/desktop/execution/analytics/runs/{id}/operations — операции с таймлайном (§5.3)
//
// Права (§2.3): только чтение — RoleReader. Владельческая проверка — как у
// collectAgentRunDetail: владельцем рана считается актор run.started, ран
// другого пользователя отвечает 404 (не раскрывая существование). Видимость
// проектов — правило desktop-канала (desktopAllowedProjects): событие без
// project видно всем, событие с project — в рамках проектов principal'а.
//
// Контракты ответов (для UI) описаны у каждого маршрута ниже и в
// observation/execstream/analytics.go (типы IntentMap/DeviationReport/
// OperationReport).

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// execAnalyticsMaxRunEvents — потолок событий одного рана в деривативе.
// Свёртка ограничена размером ответа: превышение честно помечается
// events_truncated (§2.5), а не молча обрезается.
const execAnalyticsMaxRunEvents = 5000

// execAnalyticsPageSize — страница курсорного чтения журнала.
const execAnalyticsPageSize = 500

// ExecutionAnalyticsDeps — коллабораторы маршрутов аналитики (по образцу
// ExecutionControlDeps): всё опциональное отсутствует честно — без журнала
// маршруты не монтируются (§17.5 fail-closed).
type ExecutionAnalyticsDeps struct {
	// Gate — RBAC: просмотр требует RoleReader (§2.3).
	Gate *controlplane.Gate
	// Events — журнал наблюдений (execstream.EventReader; *workspace.Store).
	Events execstream.EventReader
	// Users — резолвер владельца запроса по bearer-токену и логину
	// (desktopUserResolver; *workspace.Store). nil — владельцы резолвятся
	// только по идентификатору principal'а.
	Users desktopUserResolver
	Log   *slog.Logger
	// Now — время (тесты); nil → time.Now.
	Now func() time.Time
}

// execAnalyticsService — аналитика исполнения: чтение цепочки событий рана и
// владельческая проверка; сами деривативы — чистые функции execstream.
type execAnalyticsService struct {
	deps ExecutionAnalyticsDeps
	log  *slog.Logger
	now  func() time.Time
}

func newExecAnalyticsService(deps ExecutionAnalyticsDeps) *execAnalyticsService {
	log := deps.Log
	if log == nil {
		log = slog.Default()
	}
	now := deps.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &execAnalyticsService{deps: deps, log: log, now: now}
}

// errExecAnalyticsRunNotFound — ран неизвестен или принадлежит другому
// пользователю: единый ответ 404, не раскрывающий существование (как у
// collectAgentRunDetail).
var errExecAnalyticsRunNotFound = workspace.ErrNotFound

// RegisterExecutionAnalyticsRoutes монтирует аналитику исполнения (§5.2, §12.4,
// §14.2). Точка подключения — registerDesktopRoutesWith (desktopapi.go):
//
//	RegisterExecutionAnalyticsRoutes(mux, ExecutionAnalyticsDeps{
//		Gate: gate, Events: store, Users: store, Log: log,
//	})
//
// Без Gate/Events маршруты не монтируются (fail-closed, §17.5).
func RegisterExecutionAnalyticsRoutes(mux *http.ServeMux, deps ExecutionAnalyticsDeps) {
	if deps.Gate == nil || deps.Events == nil {
		return
	}
	svc := newExecAnalyticsService(deps)
	gate := deps.Gate

	// load — общий вход маршрутов: RBAC (просмотр операций §5.1), идентичность,
	// владение раном и вся цепочка его событий (с потолком и честной пометкой
	// усечения).
	load := func(w http.ResponseWriter, req *http.Request) (string, []execstream.ExecutionEvent, bool, bool) {
		if !allowPermission(w, req, gate, PermViewOperations) {
			return "", nil, false, false
		}
		if requestUserID(req) == "" {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return "", nil, false, false
		}
		runID := strings.TrimSpace(req.PathValue("id"))
		events, truncated, err := svc.loadRunEvents(req, runID)
		if err != nil {
			if errors.Is(err, errExecAnalyticsRunNotFound) {
				writeError(w, http.StatusNotFound, errExecAnalyticsRunNotFound)
				return "", nil, false, false
			}
			svc.log.Warn("execution analytics: run events load failed", "run", runID, "err", err)
			writeError(w, http.StatusInternalServerError, err)
			return "", nil, false, false
		}
		return runID, events, truncated, true
	}

	// Intent Map (§5.2): цель, текущий этап, заявленные действия, фактические
	// действия, отклонения, незавершённые операции, риски.
	//
	// Ответ — JSON execstream.IntentMap:
	//
	//	{
	//	  "run_id", "generated_at", "events_truncated",
	//	  "goal": {"text","source","event_id","title","known"},
	//	  "current_stage": {"kind","label","since","event_id","event_type",
	//	                   "run_status","open_operations","active_tasks",
	//	                   "last_activity":{"at","event_type","event_id","detail"}},
	//	  "plan": {"recorded","event_id","goal","mode","max_rework",
	//	           "on_failure","status","calls"},
	//	  "declared_actions": [{"plan_operation_id","task_id","agent_id",
	//	        "depends_on","review_of","status","child_run_id","detail",
	//	        "last_event_type","event_ids"}],
	//	  "actual_actions": [OperationSummary — см. /operations],
	//	  "deviations": [Finding — см. /deviations],
	//	  "unfinished_operations": [OperationSummary с started_at],
	//	  "risks": [Finding],
	//	  "observability": {"events_total","truncated","notes"}
	//	}
	//
	// plan.recorded=false — план в событиях не зафиксирован: declared_actions
	// возвращается пустым честно (§2.5), без домысливания.
	mux.HandleFunc("GET /v1/desktop/execution/analytics/runs/{id}/intent-map", func(w http.ResponseWriter, req *http.Request) {
		runID, events, truncated, ok := load(w, req)
		if !ok {
			return
		}
		report := execstream.BuildIntentMap(events)
		report.RunID = runID
		report.GeneratedAt = svc.now().Format(time.RFC3339Nano)
		report.Truncated = truncated
		report.Observability.Truncated = truncated
		// §5.4: вывод операций в фактических действиях — чувствительное
		// содержимое; без View Sensitive Output остаются метаданные.
		sensitive := requestHasPermission(req, gate, PermViewSensitiveOutput)
		report.ActualActions = execAnalyticsSanitizeSummaries(report.ActualActions, sensitive)
		report.UnfinishedOperations = execAnalyticsSanitizeSummaries(report.UnfinishedOperations, sensitive)
		if sensitive {
			execAnalyticsAuditOutput(req.Context(), req, deps, runID, append(append([]execstream.OperationSummary{}, report.ActualActions...), report.UnfinishedOperations...))
		}
		writeJSON(w, http.StatusOK, report)
	})

	// Находки план-факт (§12.4 «Достоверность»): каждая находка несёт основание
	// и подтверждающие события.
	//
	// Ответ — JSON execstream.DeviationReport:
	//
	//	{
	//	  "run_id", "generated_at", "events_truncated", "plan_recorded",
	//	  "findings": [{
	//	    "kind": "plan_not_recorded|declared_not_started|declared_not_done|
	//	           unexpected_action",
	//	    "basis": "analyzer_finding|model_assessment|unknown",
	//	    "confidence": "confirmed|reported|inferred",
	//	    "evidence_refs": ["event_id", ...],
	//	    "description", "suggested_action"
	//	  }]
	//	}
	//
	// Model Assessment никогда не представляется подтверждённым нарушением
	// (§12.4): детерминированный анализатор выдаёт analyzer_finding/unknown.
	mux.HandleFunc("GET /v1/desktop/execution/analytics/runs/{id}/deviations", func(w http.ResponseWriter, req *http.Request) {
		runID, events, truncated, ok := load(w, req)
		if !ok {
			return
		}
		report := execstream.BuildDeviationReport(events)
		report.RunID = runID
		report.GeneratedAt = svc.now().Format(time.RFC3339Nano)
		report.Truncated = truncated
		writeJSON(w, http.StatusOK, report)
	})

	// Сводка операций (§14.2 состояния, §5.3 Operation Details: данные карточки
	// без UI).
	//
	// Ответ — JSON execstream.OperationReport:
	//
	//	{
	//	  "run_id", "generated_at", "events_truncated",
	//	  "summary": {"total","by_status","unfinished","denied"},
	//	  "operations": [{
	//	    "kind": "operation|tool|mixed", "operation_id", "name", "title",
	//	    "command",
	//	    "status": "requested|running|completed|failed|cancelled|timed_out|
	//	             unknown",
	//	    "decision": "authorized|denied",   // §4.5: решение ≠ результат
	//	    "effect": "none|occurred|uncertain",
	//	    "actor": {"type","id"},
	//	    "target_id","workspace_id","mandate_id","session_id",
	//	    "requested_at","started_at","finished_at","duration_ms",
	//	    "output","error","reason","exit_code",
	//	    "unfinished",   // старт без терминального события (§5.2)
	//	    "unconfirmed",  // состояние не подтверждено (§14.2 unknown)
	//	    "timeline": [{"at","event_id","event_type","stage","detail"}],
	//	    "event_ids": ["event_id", ...]
	//	  }]
	//	}
	//
	// operation.denied (решение §4.5) отображается status=failed +
	// decision=denied: словарь §14.2 не содержит отдельного «denied», а отказ
	// не выдаётся за результат — в таймлайне остаётся событие operation.denied.
	mux.HandleFunc("GET /v1/desktop/execution/analytics/runs/{id}/operations", func(w http.ResponseWriter, req *http.Request) {
		runID, events, truncated, ok := load(w, req)
		if !ok {
			return
		}
		report := execstream.BuildOperationReport(events)
		report.RunID = runID
		report.GeneratedAt = svc.now().Format(time.RFC3339Nano)
		report.Truncated = truncated
		// §5.4: output операции — чувствительный вывод (§5.1 View Sensitive
		// Output); статус/результат/таймлайн остаются видны с View Operations.
		sensitive := requestHasPermission(req, gate, PermViewSensitiveOutput)
		report.Operations = execAnalyticsSanitizeSummaries(report.Operations, sensitive)
		if sensitive {
			execAnalyticsAuditOutput(req.Context(), req, deps, runID, report.Operations)
		}
		writeJSON(w, http.StatusOK, report)
	})
}

// execAnalyticsSanitizeSummaries — вывод операций по правилам §5.4: без
// View Sensitive Output поле output опускается, с ним — маскируется до
// передачи клиенту (§5.4). Ошибочные тексты маскируются всегда.
func execAnalyticsSanitizeSummaries(items []execstream.OperationSummary, includeOutput bool) []execstream.OperationSummary {
	out := make([]execstream.OperationSummary, len(items))
	for i, item := range items {
		item.Error = redactSensitiveText(item.Error)
		item.Output = redactSensitiveText(item.Output)
		if !includeOutput {
			item.Output = ""
		}
		out[i] = item
	}
	return out
}

// execAnalyticsAuditOutput — аудит фактического чтения вывода операций (§5.3):
// операция_output.viewed один раз на отданное содержимое (дедуп UI-кадров).
func execAnalyticsAuditOutput(ctx context.Context, req *http.Request, deps ExecutionAnalyticsDeps, runID string, items []execstream.OperationSummary) {
	parts := []string{}
	for _, item := range items {
		if item.Output != "" {
			parts = append(parts, item.OperationID, item.Output)
		}
	}
	if len(parts) == 0 {
		return
	}
	auditSensitiveView(ctx, execAnalyticsAuditor(deps), req, workspace.AuditOperationOutputViewed, workspace.SensitiveViewAccess{
		DataType: "operation_output", EntityKind: "run", EntityID: runID, RunID: runID,
	}, sensitiveFingerprint(parts...))
}

// execAnalyticsAuditor — носитель аудита: журнал событий в проде —
// *workspace.Store с RecordAccessAudit; в тестах может отсутствовать.
func execAnalyticsAuditor(deps ExecutionAnalyticsDeps) any {
	if auditor, ok := any(deps.Events).(accessAuditor); ok {
		return auditor
	}
	if auditor, ok := any(deps.Users).(accessAuditor); ok {
		return auditor
	}
	return nil
}

// loadRunEvents — цепочка событий рана и владельческая проверка (как у
// collectAgentRunDetail): владельцем считается актор run.started; ран без
// run.started или чужой ран — errExecAnalyticsRunNotFound (404, не раскрывая
// существование). Второй результат — признак усечения потолком событий.
func (s *execAnalyticsService) loadRunEvents(req *http.Request, runID string) ([]execstream.ExecutionEvent, bool, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, false, errExecAnalyticsRunNotFound
	}
	query := execstream.Query{RunID: runID}
	// Видимость — правило desktop-канала событий: событие без project видно
	// всем, событие с project — только в рамках проектов principal'а.
	if allowed, all := desktopAllowedProjects(req); !all {
		query.AllowedProjects = allowed
	}
	events, truncated, err := execAnalyticsReadRun(req.Context(), s.deps.Events, query)
	if err != nil {
		return nil, truncated, err
	}
	// run.started несёт владельца и момент старта; выборка идёт с начала
	// журнала рана, поэтому событие в ней есть у каждого известного рана.
	started := -1
	for i, ev := range events {
		if ev.EventType == execstream.TypeRunStarted {
			started = i
			break
		}
	}
	if started < 0 {
		return nil, truncated, errExecAnalyticsRunNotFound
	}
	owners := execAnalyticsRunActors(req, s.deps.Users)
	owner := events[started].Actor.ID
	owned := false
	for _, candidate := range owners {
		if candidate != "" && candidate == owner {
			owned = true
			break
		}
	}
	if !owned {
		return nil, truncated, errExecAnalyticsRunNotFound
	}
	return events, truncated, nil
}

// execAnalyticsReadRun — курсорное чтение цепочки событий рана с потолком.
func execAnalyticsReadRun(ctx context.Context, reader execstream.EventReader, query execstream.Query) ([]execstream.ExecutionEvent, bool, error) {
	events := []execstream.ExecutionEvent{}
	cursor := ""
	truncated := false
	for {
		page := query
		page.Cursor = cursor
		page.Limit = execAnalyticsPageSize
		result, err := execstream.List(ctx, reader, page)
		if err != nil {
			return nil, truncated, err
		}
		events = append(events, result.Events...)
		if result.NextCursor == "" {
			break
		}
		cursor = result.NextCursor
		if len(events) >= execAnalyticsMaxRunEvents {
			truncated = true
			break
		}
	}
	if len(events) > execAnalyticsMaxRunEvents {
		events = events[:execAnalyticsMaxRunEvents]
		truncated = true
	}
	return events, truncated, nil
}

// execAnalyticsRunActors — кандидаты владельца ранов для токена запроса (та же
// лестница, что у desktopRunActors карточки рана: principal, затем пользователь
// БД по bearer-токену и по логину). Дедуп сохраняет порядок приоритета.
func execAnalyticsRunActors(req *http.Request, users desktopUserResolver) []string {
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
	if users != nil {
		if token, _ := controlplane.BearerToken(req); token != "" {
			if user, err := users.GetUserByToken(req.Context(), token); err == nil {
				add(user.ID)
			}
		}
		if principalID != "" {
			if user, err := users.GetUserByLogin(req.Context(), principalID); err == nil {
				add(user.ID)
			}
		}
	}
	return owners
}
