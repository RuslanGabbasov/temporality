package main

// HITL Desktop-протокола (§8): запросы к человеку и решения пользователя.
//
// Источник истины — workspace.HumanRequest (human_request): вопрос агента
// (ask_human) и его закрытие решением человека. Waiting for Me (§6.5) видит
// проекцию desktopHitlRequestCtx; решения приходят через
// POST /v1/desktop/hitl/{id}/decision.
//
// Инварианты §8.5 + контракт HITL (docs/web-desktop-parity.md §4.4 H-07..H-10,
// cmd/agent-kernel/parity_test.go):
//   - defer ничего не разрешает: строка остаётся открытой, решение позже;
//   - истечение срока не означает автоматического разрешения (авто-решений
//     не делает ни этот модуль, ни его события);
//   - у запроса устойчивый id (human_request.id), решения разных запросов не
//     смешиваются, решения одного запроса сериализуются (H-08);
//   - повторная отправка ответа безопасна: закрытый запрос НИКОГДА не
//     принимает решения повторно — типизированный отказ 409 stale_request,
//     эффекты (хук/вердикт/аудит) применяются ровно один раз (H-07);
//   - устаревший запрос (уже отвечён/отменён/истёк/ран завершился) — тот же
//     типизированный 409 (code/state/reason в конверте), состояние не
//     перетирается (H-07/H-09).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// desktopHitlOpenStatuses — статусы human_request, ещё принимающие решения.
var desktopHitlOpenStatuses = map[string]bool{
	workspace.HumanStatusPending:   true,
	workspace.HumanStatusDelivered: true,
}

// desktopHitlDecisionKinds — решения пользователя (§8.4); narrow — третье
// действие карточки запроса полномочий «Изменить ограничения» (§7.2):
// согласованные ограничения применяются, мандат выдаётся СУЖЕННЫМ (§6.4 п.2).
var desktopHitlDecisionKinds = map[string]bool{
	"approve":                 true,
	"reject":                  true,
	"narrow":                  true,
	"request_changes":         true,
	"ask_agent":               true,
	"grant_scoped_permission": true,
	"revoke_permission":       true,
	"defer":                   true,
}

// desktopHitlEventTypes — события протокола для закрывающих решений
// (семейство human.* в журнале; имена согласованы с mock-server hitl.decide).
// narrow выдаёт суженный мандат — как grant_scoped_permission.
var desktopHitlEventTypes = map[string]string{
	"approve":                 "human.approval_granted",
	"reject":                  "human.approval_rejected",
	"narrow":                  "human.permission_granted",
	"request_changes":         "human.changes_requested",
	"ask_agent":               "human.agent_asked",
	"grant_scoped_permission": "human.permission_granted",
	"revoke_permission":       "human.permission_revoked",
}

// desktopHitlPermissionKinds — решения о полномочиях (§8.4 → §9): они
// выдают/отзывают/сужают мандат автономии, когда хранилище мандатов подключено.
var desktopHitlPermissionKinds = map[string]bool{
	"grant_scoped_permission": true,
	"revoke_permission":       true,
	"narrow":                  true,
}

func (d *desktopAPI) registerDesktopHitlRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// Git-активность агентов на уровне сессии (§6.4): что агент изменил, в
	// какой рабочей копии, в какой ветке, какие коммиты создал и где упёрся в
	// конфликт. Источник — фактические git.* события журнала.
	mux.HandleFunc("GET /v1/desktop/work-sessions/{id}/git-activity", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewOperations) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		sessionID := strings.TrimSpace(req.PathValue("id"))
		// Сессия видна своему проекту: та же проверка, что у остальных ручек
		// сессий, иначе состав работы команды утёк бы через git-активность.
		session, err := d.store.GetWorkSession(ctx, sessionID)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if session.ProjectID != "" {
			if _, ok := d.visibleWorkspace(ctx, session.ProjectID, userID); !ok {
				writeError(w, http.StatusNotFound, workspace.ErrNotFound)
				return
			}
		}
		activity, status, err := d.collectSessionGitActivity(ctx, sessionID)
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"activity": activity})
	})

	// Изменения других участников команды в сессии (§4.1): что коллеги
	// изменили с момента последнего посещения.
	mux.HandleFunc("GET /v1/desktop/work-sessions/{id}/member-changes", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewOperations) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		sessionID := strings.TrimSpace(req.PathValue("id"))
		session, err := d.store.GetWorkSession(ctx, sessionID)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if session.ProjectID != "" {
			if _, ok := d.visibleWorkspace(ctx, session.ProjectID, userID); !ok {
				writeError(w, http.StatusNotFound, workspace.ErrNotFound)
				return
			}
		}
		changes, status, err := d.collectSessionMemberChanges(ctx, session, memberChangesQuery{
			Since:    req.URL.Query().Get("since"),
			ViewerID: userID,
		})
		if err != nil {
			writeError(w, status, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"changes": changes})
	})

	// Смысловое обобщение состояния сессии моделью (§8.1): по запросу человека,
	// только поверх формальных фактов, с разделением фактов и предположений.
	mux.HandleFunc("POST /v1/desktop/work-sessions/{id}/summary", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewOperations) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		sessionID := strings.TrimSpace(req.PathValue("id"))
		session, err := d.store.GetWorkSession(ctx, sessionID)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if session.ProjectID != "" {
			if _, ok := d.visibleWorkspace(ctx, session.ProjectID, userID); !ok {
				writeError(w, http.StatusNotFound, workspace.ErrNotFound)
				return
			}
		}
		var body sessionSummaryRequest
		_ = json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<13)).Decode(&body)
		writeJSON(w, http.StatusOK, map[string]any{"summary": d.summarizeSession(ctx, session, body.Model)})
	})

	// Waiting for Me (§6.5): запросы, адресованные пользователю.
	mux.HandleFunc("GET /v1/desktop/hitl", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewOperations) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		q := req.URL.Query()
		// Team OS-фильтры (docs/team-os.md §11.3): запросы по workspace/goal/task.
		// Любой из фильтров переключает на контекстный запрос (§15: доступ
		// проверяется по workspace каждого найденного запроса); без фильтров —
		// прежнее личное «Waiting for Me».
		workspaceID := strings.TrimSpace(q.Get("workspace_id"))
		goalID := strings.TrimSpace(q.Get("goal_id"))
		taskID := strings.TrimSpace(q.Get("task_id"))
		stateFilter := strings.TrimSpace(q.Get("state"))
		var requests []desktopHitlRequestCtx
		if workspaceID != "" || goalID != "" || taskID != "" {
			st, hasTeam := d.teamOS()
			if !hasTeam {
				writeError(w, http.StatusNotImplemented, teamOSUnavailable())
				return
			}
			if workspaceID != "" {
				if _, ok := d.visibleWorkspace(ctx, workspaceID, userID); !ok {
					writeError(w, http.StatusNotFound, workspace.ErrNotFound)
					return
				}
			}
			rows, err := st.ListHumanRequestsByContext(ctx, workspace.HumanRequestContextFilter{
				Project: workspaceID,
				GoalID:  goalID,
				TaskID:  taskID,
			})
			if err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			// §15: контекстный список шире личного — оставляем только запросы,
			// адресованные пользователю или доступному ему workspace.
			for _, row := range rows {
				if !desktopHitlAddressedTo(row, userID) &&
					(row.ProjectID == "" || !d.canReadWorkspace(ctx, row.ProjectID, userID)) {
					continue
				}
				state := desktopHitlState(row.Status)
				if stateFilter != "" && state != stateFilter {
					continue
				}
				requests = append(requests, desktopHitlRequestCtx{Request: desktopHitlRequestFrom(row), State: state})
			}
		} else {
			rows, err := d.collectHitlRequests(ctx, userID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			for _, r := range rows {
				if stateFilter != "" && r.State != stateFilter {
					continue
				}
				requests = append(requests, r)
			}
		}
		if requests == nil {
			requests = []desktopHitlRequestCtx{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"requests": requests})
	})

	// Решение пользователя (§8.4). Право зависит от решения (§5.1): выдача,
	// сужение и отзыв полномочий — Manage Mandate; согласование/ответ агенту —
	// Send Instruction. Роль ниже оператора решать не может (наборы ролей).
	mux.HandleFunc("POST /v1/desktop/hitl/{id}/decision", func(w http.ResponseWriter, req *http.Request) {
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		decision, ok := decodeDesktopHitlDecision(w, req)
		if !ok {
			return
		}
		if !allowPermission(w, req, gate, desktopHitlDecisionPermission(decision.Decision)) {
			return
		}
		d.serveHitlDecision(w, req, userID, decision)
	})
}

// desktopHitlDecisionPermission — право для решения HITL (§5.1): решения о
// полномочиях управляют Mandate, остальные — инструкция Run.
func desktopHitlDecisionPermission(decision string) Permission {
	if desktopHitlPermissionKinds[decision] {
		return PermManageMandate
	}
	return PermSendInstruction
}

// desktopHitlDecisionLocks — решения одного запроса сериализуются: двойной
// submit и параллельные ответы после reconnect не применяют эффект дважды,
// а решения разных запросов идут независимо (H-08). Записи малочисленны
// (решения принимают люди) — чистка не требуется.
var desktopHitlDecisionLocks sync.Map // requestID → *sync.Mutex

func desktopHitlLock(requestID string) func() {
	mu, _ := desktopHitlDecisionLocks.LoadOrStore(requestID, &sync.Mutex{})
	lock := mu.(*sync.Mutex)
	lock.Lock()
	return lock.Unlock
}

// desktopHitlRunLookup — опциональный доступ к строке workspace_run.
// Запросы локального исполнения несут в RunID id запроса инструмента, а
// дочерние раны строки не имеют — проверка «завершившийся Run» применима
// только когда строка есть (H-07).
type desktopHitlRunLookup interface {
	GetRun(ctx context.Context, id string) (workspace.Run, error)
}

func desktopHitlRunRow(ctx context.Context, store any, runID string) (workspace.Run, bool) {
	if runID == "" {
		return workspace.Run{}, false
	}
	lookup, ok := store.(desktopHitlRunLookup)
	if !ok {
		return workspace.Run{}, false
	}
	run, err := lookup.GetRun(ctx, runID)
	if err != nil {
		return workspace.Run{}, false
	}
	return run, true
}

// desktopHitlRunTerminal — терминальные статусы workspace_run (единый
// словарь §4.2): ответ уже не может дойти до рана.
func desktopHitlRunTerminal(status string) bool {
	switch status {
	case "completed", "succeeded", "failed", "cancelled", "turn_limit", "time_limit", "token_limit", "budget_limit":
		return true
	}
	return false
}

// desktopHitlWriteStale — typed-ответ устаревшего запроса (§4.4 H-07/H-09):
// 409 + code=stale_request + текущее состояние запроса. Поле error сохранено
// для прежних клиентов (слово already — прежний контракт), code/state/reason —
// машиночитаемый контракт. Решение по закрытому запросу не применяется
// никогда: повторный submit безопасен именно отказом, а не повторным эффектом.
func desktopHitlWriteStale(w http.ResponseWriter, row workspace.HumanRequest, reason, detail string) {
	state := desktopHitlState(row.Status)
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":      "stale_request: " + detail,
		"code":       "stale_request",
		"state":      state,
		"reason":     reason,
		"request_id": row.ID,
		// Совместная обработка (§9.5): отказ называет того, кто уже разобрал
		// запрос. Пустая строка — не «никто», а «сервер не знает»: клиент в этом
		// случае говорит о закрытом запросе без имени.
		"answered_by": desktopStringOrNil(row.AnsweredBy),
		"answered_at": desktopTimeOrNil(row.AnsweredAt),
		"request":     desktopHitlRequestCtx{Request: desktopHitlRequestFrom(row), State: state},
	})
}

// humanRequestStaleReason решает, можно ли применить ответ по строке
// human_request (чистая функция — юнит-тестирована). Пустая строка = ответ
// принимается; иначе — причина отказа для typed stale_request.
//
// «failed» — особый случай (инцидент 2026-12-25): статус означает провал
// ДОСТАВКИ уведомления по каналу, а не закрытие вопроса. Карточка вопроса
// показана в вебе из события human.requested, и workflow всё ещё ждёт
// сигнала — ответ принимается, пока не истёк срок.
func humanRequestStaleReason(row workspace.HumanRequest, now time.Time) (reason string, stale bool) {
	switch row.Status {
	case workspace.HumanStatusPending, workspace.HumanStatusDelivered:
		return "", false
	case "failed":
		if row.ExpiresAt != nil && !row.ExpiresAt.IsZero() && now.After(*row.ExpiresAt) {
			return "expired", true
		}
		return "", false
	default:
		switch row.Status {
		case workspace.HumanStatusAnswered:
			return "already_decided", true
		case workspace.HumanStatusCancelled:
			return "cancelled", true
		case workspace.HumanStatusExpired:
			return "expired", true
		case workspace.HumanStatusRejected:
			return "rejected", true
		}
		return "already_closed", true
	}
}

func (d *desktopAPI) serveHitlDecision(w http.ResponseWriter, req *http.Request, userID string, decision desktopHitlDecision) {
	requestID := req.PathValue("id")
	// Решения одного запроса сериализуются (H-08): конкурентный двойной
	// submit не прокачивает хук дважды, параллельные разные запросы идут
	// независимо.
	defer desktopHitlLock(requestID)()
	row, err := d.store.GetHumanRequest(req.Context(), requestID)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if !desktopHitlAddressedTo(row, userID) {
		writeError(w, http.StatusForbidden, errors.New("this human request is addressed to another user"))
		return
	}
	// Закрытый запрос не принимает ни одно решение, включая defer (H-07).
	// Повторная отправка (двойной submit, ответ после reconnect) безопасна
	// именно типизированным отказом: эффект уже применён, повторное
	// применение запрещено (§4.4, §8.1 «Нет повторного применения»).
	if !desktopHitlOpenStatuses[row.Status] {
		reason := "already_decided"
		switch row.Status {
		case workspace.HumanStatusCancelled, workspace.HumanStatusRejected:
			reason = "cancelled"
		case workspace.HumanStatusExpired:
			reason = "expired"
		}
		desktopHitlWriteStale(w, row, reason, "the request is already "+desktopHitlState(row.Status))
		return
	}
	// Завершившийся Run (H-07): ответ уже не может дойти до рана — запрос
	// устарел, решение не применяется и не притворяется принятым.
	if runRow, ok := desktopHitlRunRow(req.Context(), d.store, row.RunID); ok && desktopHitlRunTerminal(runRow.Status) {
		desktopHitlWriteStale(w, row, "run_finished", "the run is already "+runRow.Status)
		return
	}

	now := time.Now().UTC()
	decision.RequestID = requestID
	decision.DecidedBy = userID
	decision.DecidedAt = now

	// Карточка запроса полномочий (execution.mandate.request): обычные
	// approve/reject маппятся в мандат-эффект (выдача запрошенного мандата /
	// отказ), решение уходит сигналом в ждущий workflow рана (ниже).
	_, isMandateCard := execPrefNarrowMandateID(row.RunID)
	if isMandateCard {
		switch decision.Decision {
		case "approve":
			decision.Decision = "grant_scoped_permission"
		case "reject":
			decision.Decision = "revoke_permission"
		}
	}

	// §8.5: defer ничего не разрешает — ни строка, ни ран не меняются.
	if decision.Decision == "defer" {
		d.recordTeamActivity(req.Context(), &workspace.WorkActivity{
			Kind: "decision.deferred", Actor: userID, ProjectID: row.ProjectID,
			GoalID: row.GoalID, TaskID: row.TaskID, ArtifactID: row.ArtifactID, RunID: row.RunID,
			Summary: "решение отложено: " + truncSummary(row.Question, 60),
			Payload: mustJSON(map[string]any{"request_id": requestID, "decision": "defer"}),
		})
		d.emitDesktopEvent(req.Context(), userID, "human.decision_deferred", requestID, map[string]any{
			"request_id": requestID,
			"run_id":     row.RunID,
			"decision":   decision.Decision,
			"comment":    decision.Comment,
			"reason":     decision.Reason,
		})
		_ = d.store.RecordAccessAudit(req.Context(), userID, "human_request.deferred", "human_request", requestID, map[string]any{
			"run_id": row.RunID, "deadline": desktopTimeOrNil(row.ExpiresAt),
		})
		writeJSON(w, http.StatusOK, map[string]any{
			"request":  desktopHitlRequestCtx{Request: desktopHitlRequestFrom(row), State: desktopHitlState(row.Status)},
			"decision": decision,
			"deadline": desktopTimeOrNil(row.ExpiresAt),
		})
		return
	}

	// Решение по запросу локального исполнения (§5.2 шаг 5 плана UX): approve
	// возвращает запрос узлу (повторный запуск с решением), отказ закрывает
	// его. Workflow тут нет — RunID несёт Tool Request, сигнал рана неприменим.
	localExecApproval := d.closeLocalExecApproval(req.Context(), row, decision.Decision)

	// approve/reject прокидываются в Temporal-workflow рана (main.go:1436),
	// когда хук подключён. Хук идёт до закрытия строки, чтобы сбой сигнала не
	// оставил закрытый запрос без возобновления рана (409 → повтор позже).
	if !localExecApproval && d.approvalHook != nil && (decision.Decision == "approve" || decision.Decision == "reject") {
		approved := decision.Decision == "approve"
		if err := d.approvalHook(req.Context(), row.RunID, row.ID, approved, decision.Values, desktopHitlDecisionReason(decision), userID); err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}
	}

	response := desktopHitlResponseJSON(decision)
	// §9: grant_scoped_permission выдаёт ограниченный мандат, revoke_permission
	// отзывает последний мандат запроса (desktop_mandate.go). Мандат-поверхность
	// опциональна, как и прочие расширения desktopStore; без неё полномочия
	// фиксируются в response без мандата. Мандат создаётся до закрытия строки,
	// чтобы сбой не оставил отвеченное решение без полномочий.
	outcome := desktopMandateOutcome{Status: "not_supported"}
	if desktopHitlPermissionKinds[decision.Decision] {
		if store, ok := d.mandateStore(); ok {
			outcome, err = d.applyHitlMandate(req.Context(), store, row, decision, userID, now)
			if err != nil {
				// Расширение сужением (§6.4 п.2) — ошибка формы (422), не сервера:
				// запрос остаётся открытым, решение не зафиксировано.
				status := http.StatusInternalServerError
				if errors.Is(err, errExecPrefNarrowViolation) {
					status = http.StatusUnprocessableEntity
				}
				writeError(w, status, err)
				return
			}
		}
		payload := desktopHitlResponsePayload(decision, outcome)
		encoded, _ := json.Marshal(payload)
		response = string(encoded)
	}
	// Решение по карточке запроса полномочий возобновляет ждущий workflow
	// рана (блокирующий execution.mandate.request): сигнал — до закрытия
	// строки, чтобы сбой сигнала не оставил решённую карточку без
	// возобновления рана (409 → повтор позже). Реальный RunID хук резолвит
	// сам из мандата (main.go desktopApprovalHook).
	if isMandateCard && d.approvalHook != nil {
		approved := decision.Decision == "grant_scoped_permission" || decision.Decision == "narrow"
		values := map[string]any{"decision": decision.Decision, "mandate_status": outcome.Status}
		if outcome.GrantedID != "" {
			values["granted_mandate_id"] = outcome.GrantedID
		}
		if outcome.RevokedID != "" {
			values["revoked_mandate_id"] = outcome.RevokedID
		}
		if err := d.approvalHook(req.Context(), row.RunID, row.ID, approved, values, desktopHitlDecisionReason(decision), userID); err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}
	}
	answered, transitioned, err := d.store.AnswerHumanRequest(req.Context(), requestID, response, userID)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if !transitioned {
		// Строка закрылась между проверкой и записью (гонка с workflow или
		// параллельный submit из другого процесса) — типизированный отказ,
		// чужое решение не перетирается (H-07).
		desktopHitlWriteStale(w, answered, "already_decided", "the request is already "+desktopHitlState(answered.Status))
		return
	}
	// Только реальный переход журналирует вердикт и событие — как в
	// POST /v1/agent/runs/{runID}/approval (main.go). Решение также попадает
	// в ленту Team OS (§10.2 «принятие решений») с контекстом запроса.
	emitHitlVerdict(req.Context(), d.events, answered)
	d.recordTeamActivity(req.Context(), &workspace.WorkActivity{
		Kind: "decision.recorded", Actor: userID, ProjectID: answered.ProjectID,
		GoalID: answered.GoalID, TaskID: answered.TaskID, ArtifactID: answered.ArtifactID, RunID: answered.RunID,
		Summary: "решение (" + decision.Decision + "): " + truncSummary(answered.Question, 60),
		Payload: mustJSON(map[string]any{"request_id": requestID, "decision": decision.Decision}),
	})
	d.emitDesktopEvent(req.Context(), userID, desktopHitlEventTypes[decision.Decision], requestID, map[string]any{
		"request_id":   requestID,
		"run_id":       row.RunID,
		"decision":     decision.Decision,
		"comment":      decision.Comment,
		"reason":       decision.Reason,
		"effect":       row.Question,
		"operation_id": row.ID,
	})
	_ = d.store.RecordAccessAudit(req.Context(), userID, workspace.AuditHumanAnswered, "human_request", requestID, map[string]any{
		"decision": decision.Decision, "run_id": row.RunID,
	})
	body := map[string]any{
		"request":  desktopHitlRequestCtx{Request: desktopHitlRequestFrom(answered), State: desktopHitlState(answered.Status)},
		"decision": decision,
	}
	if desktopHitlPermissionKinds[decision.Decision] {
		body["granted_mandate_id"] = desktopStringOrNil(outcome.GrantedID)
		body["mandate_status"] = outcome.Status
		if outcome.RevokedID != "" {
			body["revoked_mandate_id"] = outcome.RevokedID
		}
	}
	writeJSON(w, http.StatusOK, body)
}

// collectHitlRequests — открытые запросы пользователя для Waiting for Me.
func (d *desktopAPI) collectHitlRequests(ctx context.Context, userID string) ([]desktopHitlRequestCtx, error) {
	// Ленивый sweep (§33) — тот же контур, что и GET /v1/workspace/human-requests:
	// открытые вопросы ранов, которые уже завершились (kernel пал, workflow
	// потерян), закрываются при чтении списка — иначе «Waiting for Me» вечно
	// показывает вопросы, на которые некому отвечать (решение отвечает 409).
	// Поверхность опциональна: фейковые store тестов sweep не реализуют.
	if sweeper, ok := d.store.(interface {
		ExpireHumanRequests(context.Context) ([]string, error)
	}); ok {
		if _, err := sweeper.ExpireHumanRequests(ctx); err != nil && d.log != nil {
			d.log.Warn("sweep human requests (desktop hitl list)", "error", err)
		}
	}
	rows, err := d.store.ListHumanRequests(ctx, "", "", userID, true)
	if err != nil {
		return nil, err
	}
	out := make([]desktopHitlRequestCtx, 0, len(rows))
	for _, row := range rows {
		out = append(out, desktopHitlRequestCtx{
			Request: desktopHitlRequestFrom(row),
			State:   desktopHitlState(row.Status),
		})
	}
	attachHitlSessions(ctx, d.store, out)
	return out, nil
}

// attachHitlSessions подмешивает к запросам их рабочую сессию (§5.2
// переработки Desktop): одна сессия на пачку запросов, без N+1. Поверхность
// опциональна — фейковые store тестов её не реализуют, и запрос просто
// остаётся без сессии, а не ломает список.
func attachHitlSessions(ctx context.Context, store any, rows []desktopHitlRequestCtx) {
	lister, ok := store.(interface {
		ListHumanRequestSessions(context.Context, []string) (map[string]workspace.HumanRequestSession, error)
	})
	if !ok || len(rows) == 0 {
		return
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.Request.ID)
	}
	sessions, err := lister.ListHumanRequestSessions(ctx, ids)
	if err != nil {
		// Сессия — контекст, а не условие показа запроса: сбой её вывода не
		// должен прятать вопросы, ждущие человека.
		return
	}
	for i := range rows {
		session, found := sessions[rows[i].Request.ID]
		if !found {
			continue
		}
		rows[i].Request.SessionID = session.SessionID
		rows[i].Request.SessionTitle = session.Title
	}
}

// desktopHitlRequestFrom проецирует human_request в запрос протокола.
// Маппинг полей: question→reason, context→effect_summary, options→риски и
// затрагиваемые ресурсы (в контракте desktop нет поля options — единственный
// список вариантов показывается в обеих секциях карточки), id операции
// ask_human→operation_id, expires_at→deadline; critical — по политике таймаута
// (эскалация или провал — это срыв срока с последствиями).
func desktopHitlRequestFrom(row workspace.HumanRequest) desktopHitlRequest {
	options := append([]string{}, row.Options...)
	risk := "R2"
	critical := row.TimeoutPolicy == "escalate" || row.TimeoutPolicy == "fail"
	if critical {
		risk = "R3" // требует человека (supervision::RiskLevel)
	}
	return desktopHitlRequest{
		ID:                row.ID,
		Requester:         desktopHitlRequester(row),
		Reason:            row.Question,
		EffectSummary:     row.Context,
		AffectedResources: options,
		Risks:             options,
		ReviewerSummaries: []string{},
		Risk:              risk,
		RunID:             row.RunID,
		OperationID:       row.ID,
		// Team OS контекст (docs/team-os.md §11.2): workspace = project_id.
		WorkspaceID: row.ProjectID,
		GoalID:      row.GoalID,
		TaskID:      row.TaskID,
		ArtifactID:  row.ArtifactID,
		CreatedAt:   row.CreatedAt,
		Deadline:    row.ExpiresAt,
		Critical:    critical,
		AnsweredBy:  row.AnsweredBy,
		AnsweredAt:  row.AnsweredAt,
	}
}

func desktopHitlRequester(row workspace.HumanRequest) string {
	switch {
	case row.AgentID != "":
		return row.AgentID
	case row.RunID != "":
		return row.RunID
	default:
		return "system"
	}
}

// desktopHitlState — статус human_request в состояние протокола.
// Закрытые «отклонённые системой» строки (rejected: идентичность не может
// адресовать пользователя) показываются как cancelled: решению они не подлежат.
func desktopHitlState(status string) string {
	switch status {
	case workspace.HumanStatusAnswered:
		return "decided"
	case workspace.HumanStatusExpired:
		return "expired"
	case workspace.HumanStatusCancelled, workspace.HumanStatusRejected:
		return "cancelled"
	default:
		return "pending"
	}
}

// desktopHitlAddressedTo: запрос отвечает конкретному пользователю; командные
// запросы (пустой resolved_user) может закрыть любой участник доставки.
func desktopHitlAddressedTo(row workspace.HumanRequest, userID string) bool {
	if row.ResolvedUser == "" || row.ResolvedUser == userID {
		return true
	}
	for _, delivery := range row.Deliveries {
		if delivery.UserID == userID {
			return true
		}
	}
	return false
}

// decodeDesktopHitlDecision принимает и «плоское» тело (desktopHitlDecision),
// и обёртку HITLDecisionCommand {decision: {...}} из protocol::api.
func decodeDesktopHitlDecision(w http.ResponseWriter, req *http.Request) (desktopHitlDecision, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1<<16))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return desktopHitlDecision{}, false
	}
	var decision desktopHitlDecision
	if err := json.Unmarshal(body, &decision); err != nil || decision.Decision == "" {
		var wrapped struct {
			Decision json.RawMessage `json:"decision"`
		}
		if err := json.Unmarshal(body, &wrapped); err == nil && len(wrapped.Decision) > 0 {
			var inner desktopHitlDecision
			if err := json.Unmarshal(wrapped.Decision, &inner); err == nil && inner.Decision != "" {
				decision = inner
			}
		}
	}
	decision.Decision = strings.TrimSpace(decision.Decision)
	if !desktopHitlDecisionKinds[decision.Decision] {
		writeError(w, http.StatusUnprocessableEntity, errors.New("decision must be approve, reject, narrow, request_changes, ask_agent, grant_scoped_permission, revoke_permission or defer"))
		return desktopHitlDecision{}, false
	}
	// §7.2: «Изменить ограничения» без полей формы сужать нечего — решение
	// отклоняется, запрос остаётся открытым (авто-согласование запрещено, §6.4).
	if decision.Decision == "narrow" && workspace.MandateNarrowSpecFromValues(decision.Values).Empty() {
		writeError(w, http.StatusUnprocessableEntity, errors.New("narrow requires narrowed values: allowed_paths, denied_paths, operations, network_access, allowed_hosts, allowed_ports, denied_hosts or expires_in_seconds"))
		return desktopHitlDecision{}, false
	}
	return decision, true
}

// desktopHitlResponseJSON — тело ответа human_request: само решение целиком,
// для полномочий — мандат-статус решения (§8.4/§9). Без выданного мандата
// (мандат-поверхность не подключена) статус not_supported.
func desktopHitlResponseJSON(decision desktopHitlDecision) string {
	encoded, _ := json.Marshal(desktopHitlResponsePayload(decision, desktopMandateOutcome{Status: "not_supported"}))
	return string(encoded)
}

// desktopHitlResponsePayload — payload ответа human_request; outcome несёт
// итог мандат-операции: grant → granted_mandate_id, revoke →
// revoked_mandate_id (§9).
func desktopHitlResponsePayload(decision desktopHitlDecision, outcome desktopMandateOutcome) map[string]any {
	payload := map[string]any{
		"decision": decision.Decision,
		"comment":  decision.Comment,
		"reason":   decision.Reason,
	}
	// Ответ свободным текстом (H-05) связан с исходным запросом через
	// зафиксированный payload ответа human_request.
	if strings.TrimSpace(decision.Response) != "" {
		payload["response"] = decision.Response
	}
	// Поля формы решения (§7.2 «Изменить ограничения») фиксируются в ответе:
	// ленивое отражение решения (syncMandateRequest) применяет те же ограничения.
	if len(decision.Values) > 0 {
		payload["values"] = decision.Values
	}
	if desktopHitlPermissionKinds[decision.Decision] {
		payload["granted_mandate_id"] = desktopStringOrNil(outcome.GrantedID)
		payload["mandate_status"] = outcome.Status
		if outcome.RevokedID != "" {
			payload["revoked_mandate_id"] = outcome.RevokedID
		}
		if outcome.Status == "not_supported" {
			payload["mandate_note"] = "mandate storage is not available; the decision is recorded without a mandate"
		}
	}
	return payload
}

func desktopStringOrNil(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func desktopHitlDecisionReason(decision desktopHitlDecision) string {
	// Ответ на вопрос (вариант/текст) — основной смысл решения; reason/comment
	// — пояснение. Через хук это становится Response агенту (§10).
	if strings.TrimSpace(decision.Response) != "" {
		return decision.Response
	}
	if strings.TrimSpace(decision.Reason) != "" {
		return decision.Reason
	}
	return decision.Comment
}

func desktopTimeOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}
