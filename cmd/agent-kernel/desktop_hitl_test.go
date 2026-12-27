package main

// Тесты HITL Desktop-протокола (§8): список Waiting for Me, все ветки
// решений, defer не решает, идемпотентный повтор того же решения (двойной
// submit/ответ после reconnect) и typed stale_request для устаревших
// запросов (docs/web-desktop-parity.md §4.4 H-07..H-10).

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

func desktopSeedHitl(t *testing.T, store *desktopTestStore) {
	t.Helper()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	store.human["ask-1"] = workspace.HumanRequest{
		ID: "ask-1", RunID: "run-1", ProjectID: "proj-1", AgentID: "agent-1",
		Question: "Отправить письмо клиенту?", Context: "Внешний email на client@example.com",
		Options: []string{"да, отправить", "нет, отменить"},
		Status:  workspace.HumanStatusPending, ResolvedUser: "alice",
		TimeoutPolicy: "escalate", TimeoutSeconds: 3600,
		CreatedAt: base, ExpiresAt: desktopTimePtr(t, "2026-12-07T11:00:00Z"),
	}
	store.human["ask-2"] = workspace.HumanRequest{
		ID: "ask-2", RunID: "run-2", ProjectID: "proj-1", AgentID: "agent-2",
		Question: "Уточнить формат отчёта", Status: workspace.HumanStatusDelivered,
		ResolvedUser: "alice", TimeoutPolicy: "retry",
		CreatedAt: base.Add(time.Minute),
	}
	// Чужой и закрытый запросы в «Waiting for Me» не попадают.
	store.human["ask-3"] = workspace.HumanRequest{
		ID: "ask-3", RunID: "run-3", Status: workspace.HumanStatusPending, ResolvedUser: "bob",
		CreatedAt: base.Add(2 * time.Minute),
	}
	store.human["ask-4"] = workspace.HumanRequest{
		ID: "ask-4", RunID: "run-4", Status: workspace.HumanStatusAnswered, ResolvedUser: "alice",
		CreatedAt: base.Add(3 * time.Minute),
	}
}

func TestDesktopHitlListMapsHumanRequests(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	server := newDesktopTestServer(t, store, "")

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/hitl")
	require.Equal(t, 200, status, body)

	var payload struct {
		Requests []desktopHitlRequestCtx `json:"requests"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Len(t, payload.Requests, 2)

	byID := map[string]desktopHitlRequestCtx{}
	for _, item := range payload.Requests {
		byID[item.Request.ID] = item
	}

	first := byID["ask-1"]
	require.Equal(t, "pending", first.State)
	require.Equal(t, "Отправить письмо клиенту?", first.Request.Reason)
	require.Equal(t, "Внешний email на client@example.com", first.Request.EffectSummary)
	require.Equal(t, []string{"да, отправить", "нет, отменить"}, first.Request.AffectedResources)
	require.Equal(t, []string{"да, отправить", "нет, отменить"}, first.Request.Risks)
	require.Equal(t, "run-1", first.Request.RunID)
	require.Equal(t, "ask-1", first.Request.OperationID)
	require.Equal(t, "agent-1", first.Request.Requester)
	require.True(t, first.Request.Critical, "timeout_policy=escalate критичен")
	require.Equal(t, "R3", first.Request.Risk)
	require.Equal(t, "2026-12-07T11:00:00Z", first.Request.Deadline.Format(time.RFC3339))

	second := byID["ask-2"]
	require.Equal(t, "pending", second.State)
	require.False(t, second.Request.Critical)
	require.Equal(t, "R2", second.Request.Risk)
	require.Nil(t, second.Request.Deadline)
}

func TestDesktopHitlDecisionApproveSignalsHookAndClosesRow(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	server := newDesktopTestServer(t, store, "")
	hook := server.installApprovalHook()

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision",
		`{"decision":"approve","comment":"согласовано","reason":"все проверки пройдены"}`)
	require.Equal(t, 200, status, body)

	// Строка human_request закрыта ответом-решением.
	row, err := store.GetHumanRequest(nil, "ask-1")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusAnswered, row.Status)
	require.Equal(t, "alice", row.AnsweredBy)
	var response map[string]any
	require.NoError(t, json.Unmarshal([]byte(row.Response), &response))
	require.Equal(t, "approve", response["decision"])

	// Хук прокинул решение в Temporal-workflow рана.
	calls := hook.all()
	require.Len(t, calls, 1)
	require.Equal(t, "run-1", calls[0].RunID)
	require.Equal(t, "ask-1", calls[0].OperationID)
	require.True(t, calls[0].Approved)
	require.Equal(t, "alice", calls[0].ActorID)

	// События протокола + hitl.verdict.recorded (только при transitioned).
	require.Contains(t, server.outbox.types(), "human.approval_granted")
	require.Contains(t, server.outbox.types(), "hitl.verdict.recorded")
	require.Len(t, store.auditsBy(workspace.AuditHumanAnswered), 1)

	var payload struct {
		Request desktopHitlRequestCtx `json:"request"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Equal(t, "decided", payload.Request.State)
}

func TestDesktopHitlDecisionRejectSignalsHook(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	server := newDesktopTestServer(t, store, "")
	hook := server.installApprovalHook()

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision",
		`{"decision":"reject","comment":"не отправлять"}`)
	require.Equal(t, 200, status, body)

	calls := hook.all()
	require.Len(t, calls, 1)
	require.False(t, calls[0].Approved)
	require.Equal(t, "не отправлять", calls[0].Reason)
	require.Contains(t, server.outbox.types(), "human.approval_rejected")

	row, err := store.GetHumanRequest(nil, "ask-1")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusAnswered, row.Status)
}

func TestDesktopHitlDecisionAnswerVariants(t *testing.T) {
	cases := []struct {
		decision  string
		eventType string
	}{
		{"request_changes", "human.changes_requested"},
		{"ask_agent", "human.agent_asked"},
		{"grant_scoped_permission", "human.permission_granted"},
		{"revoke_permission", "human.permission_revoked"},
		// §7.2 «Изменить ограничения» — третье действие карточки запроса:
		// выдаёт мандат суженным (здесь — без мандат-поверхности).
		{"narrow", "human.permission_granted"},
	}
	for _, tc := range cases {
		t.Run(tc.decision, func(t *testing.T) {
			store := newDesktopTestStore()
			desktopSeedHitl(t, store)
			server := newDesktopTestServer(t, store, "")
			hook := server.installApprovalHook()

			body := `{"decision":"` + tc.decision + `","comment":"переделать шапку"`
			if tc.decision == "narrow" {
				body += `,"values":{"allowed_paths":["/srv/app/src"]}`
			}
			body += `}`
			status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision", body)
			require.Equal(t, 200, status, body)

			// Не approve/reject — хук не вызывается, строка отвечена.
			require.Empty(t, hook.all())
			row, err := store.GetHumanRequest(nil, "ask-1")
			require.NoError(t, err)
			require.Equal(t, workspace.HumanStatusAnswered, row.Status)
			require.Contains(t, row.Response, tc.decision)
			require.Contains(t, row.Response, "переделать шапку")
			require.Contains(t, server.outbox.types(), tc.eventType)

			// Мандат-модели на сервере нет — фиксируем в response.
			if tc.decision != "request_changes" && tc.decision != "ask_agent" {
				require.Contains(t, row.Response, "not_supported")
			}
		})
	}
}

func TestDesktopHitlDecisionDeferDoesNotResolve(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	server := newDesktopTestServer(t, store, "")
	hook := server.installApprovalHook()

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision",
		`{"decision":"defer","comment":"решу вечером"}`)
	require.Equal(t, 200, status, body)

	// §8.5: состояние остаётся pending, ничего не разрешено.
	row, err := store.GetHumanRequest(nil, "ask-1")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusPending, row.Status)
	require.Empty(t, row.Response)
	require.Nil(t, row.AnsweredAt)
	require.Empty(t, hook.all())
	require.NotContains(t, server.outbox.types(), "hitl.verdict.recorded")
	require.Contains(t, server.outbox.types(), "human.decision_deferred")
	require.Len(t, store.auditsBy("human_request.deferred"), 1)

	// Ответ несёт срок ожидания (deadline), состояние pending.
	var payload struct {
		Request  desktopHitlRequestCtx `json:"request"`
		Deadline *string               `json:"deadline"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Equal(t, "pending", payload.Request.State)
	require.NotNil(t, payload.Deadline)
	require.Equal(t, "2026-12-07T11:00:00Z", *payload.Deadline)
}

func TestDesktopHitlDecisionResubmitIsTypedAndSafe(t *testing.T) {
	// Повторная отправка ответа безопасна (§4.4: двойной submit, ответ после
	// reconnect): закрытый запрос отвечает типизированным 409 stale_request,
	// эффекты НЕ применяются повторно — ни хук, ни события, ни аудит;
	// зафиксированное решение не перетирается.
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	server := newDesktopTestServer(t, store, "")
	hook := server.installApprovalHook()

	body := `{"decision":"approve","comment":"ок"}`
	status, first := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision", body)
	require.Equal(t, 200, status, first)

	// Двойной submit и «ответ после reconnect» — ровно один и тот же случай.
	for i := 0; i < 2; i++ {
		status, second := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision", body)
		require.Equal(t, 409, status, second)
		var payload struct {
			Code   string `json:"code"`
			State  string `json:"state"`
			Reason string `json:"reason"`
			Error  string `json:"error"`
		}
		require.NoError(t, json.Unmarshal([]byte(second), &payload), second)
		require.Equal(t, "stale_request", payload.Code, second)
		require.Equal(t, "decided", payload.State, second)
		require.Equal(t, "already_decided", payload.Reason, second)
		require.Contains(t, payload.Error, "already", second)
	}

	// Эффекты применены ровно один раз.
	require.Len(t, hook.all(), 1, "хук не прокачивается повторно")
	require.Len(t, desktopOutboxCount(server.outbox.types(), "human.approval_granted"), 1)
	require.Len(t, desktopOutboxCount(server.outbox.types(), "hitl.verdict.recorded"), 1)
	require.Len(t, store.auditsBy(workspace.AuditHumanAnswered), 1)

	// Решение в строке — первое; повтор его не перетёр (H-10: решение/субъект).
	row, err := store.GetHumanRequest(nil, "ask-1")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusAnswered, row.Status)
	require.Equal(t, "alice", row.AnsweredBy)
	var recorded map[string]any
	require.NoError(t, json.Unmarshal([]byte(row.Response), &recorded))
	require.Equal(t, "approve", recorded["decision"])
	require.Equal(t, "ок", recorded["comment"])
}

func TestDesktopHitlDecisionStaleAfterDifferentAnswer(t *testing.T) {
	// Устаревший запрос (H-07): уже отвечён ДРУГИМ решением — typed-ответ
	// 409 stale_request, повторного применения нет, состояние не перетирается.
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	server := newDesktopTestServer(t, store, "")
	hook := server.installApprovalHook()

	status, _ := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision", `{"decision":"approve"}`)
	require.Equal(t, 200, status)

	for _, decision := range []string{"reject", "defer", "request_changes"} {
		status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision",
			`{"decision":"`+decision+`"}`)
		require.Equal(t, 409, status, decision+": "+body)
		var payload struct {
			Code   string `json:"code"`
			State  string `json:"state"`
			Reason string `json:"reason"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &payload), body)
		require.Equal(t, "stale_request", payload.Code, body)
		require.Equal(t, "decided", payload.State, body)
		require.Equal(t, "already_decided", payload.Reason, body)
	}
	// Хук срабатывал ровно один раз — на первом решении.
	require.Len(t, hook.all(), 1)
}

func TestDesktopHitlDecisionNamesWhoAlreadyAnswered(t *testing.T) {
	// Совместная обработка (§9.5 переработки Desktop): командный запрос может
	// закрыть любой участник, и остальные должны видеть, КТО уже разобрал
	// вопрос. Ответ на уже разрешённый запрос невозможен (409), а отказ несёт
	// имя разобравшего и время — иначе человек не понимает, почему его ответ
	// не принят.
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	// Командный запрос: адресат не задан, закрыть может любой участник доставки.
	store.human["ask-team"] = workspace.HumanRequest{
		ID: "ask-team", RunID: "run-9", ProjectID: "proj-1", AgentID: "agent-1",
		Question: "Какую ветку использовать для релиза?", Status: workspace.HumanStatusPending,
		ResolvedUser: "", CreatedAt: base,
	}
	server := newDesktopTestServer(t, store, "")
	hook := server.installApprovalHook()

	status, body := desktopPost(t, server, "caroltoken", "/v1/desktop/hitl/ask-team/decision", `{"decision":"approve"}`)
	require.Equal(t, 200, status, body)

	status, second := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-team/decision", `{"decision":"reject"}`)
	require.Equal(t, 409, status, second)
	var payload struct {
		Code       string                `json:"code"`
		State      string                `json:"state"`
		Reason     string                `json:"reason"`
		AnsweredBy *string               `json:"answered_by"`
		AnsweredAt *string               `json:"answered_at"`
		Request    desktopHitlRequestCtx `json:"request"`
	}
	require.NoError(t, json.Unmarshal([]byte(second), &payload), second)
	require.Equal(t, "stale_request", payload.Code, second)
	require.Equal(t, "already_decided", payload.Reason, second)
	require.NotNil(t, payload.AnsweredBy, second)
	require.Equal(t, "carol", *payload.AnsweredBy, second)
	require.NotNil(t, payload.AnsweredAt, second)
	// Тот же факт внутри конверта запроса: карточка может показать его без
	// отдельного разбора тела отказа.
	require.Equal(t, "carol", payload.Request.Request.AnsweredBy)
	require.NotNil(t, payload.Request.Request.AnsweredAt)
	// Чужое решение не перетёрто, эффект применён один раз.
	row, err := store.GetHumanRequest(nil, "ask-team")
	require.NoError(t, err)
	require.Equal(t, "carol", row.AnsweredBy)
	require.Len(t, hook.all(), 1)
}

func TestDesktopHitlDecisionOnCancelledAndExpiredRequests(t *testing.T) {
	// Ответ на отменённый/истёкший запрос (H-07): typed stale_request,
	// состояние запроса в ответе, никакого применения.
	for _, tc := range []struct {
		status string
		state  string
		reason string
	}{
		{workspace.HumanStatusCancelled, "cancelled", "cancelled"},
		{workspace.HumanStatusExpired, "expired", "expired"},
		{workspace.HumanStatusRejected, "cancelled", "cancelled"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			store := newDesktopTestStore()
			desktopSeedHitl(t, store)
			row := store.human["ask-1"]
			row.Status = tc.status
			store.human["ask-1"] = row
			server := newDesktopTestServer(t, store, "")
			hook := server.installApprovalHook()

			status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision", `{"decision":"approve"}`)
			require.Equal(t, 409, status, body)
			var payload struct {
				Code   string `json:"code"`
				State  string `json:"state"`
				Reason string `json:"reason"`
			}
			require.NoError(t, json.Unmarshal([]byte(body), &payload), body)
			require.Equal(t, "stale_request", payload.Code)
			require.Equal(t, tc.state, payload.State)
			require.Equal(t, tc.reason, payload.Reason)
			require.Empty(t, hook.all(), "устаревшее решение не применяется")
		})
	}
}

func TestDesktopHitlDecisionRunFinishedIsStale(t *testing.T) {
	// Устаревший запрос (H-07): Run уже завершился — ответ не может дойти
	// до рана, решение не применяется и не притворяется принятым.
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	store.addRun(workspace.Run{ID: "run-1", ProjectID: "proj-1", Status: "completed"})
	server := newDesktopTestServer(t, store, "")
	hook := server.installApprovalHook()

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision", `{"decision":"approve"}`)
	require.Equal(t, 409, status, body)
	var payload struct {
		Code   string `json:"code"`
		State  string `json:"state"`
		Reason string `json:"reason"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload), body)
	require.Equal(t, "stale_request", payload.Code)
	require.Equal(t, "run_finished", payload.Reason)
	require.Equal(t, "pending", payload.State)
	require.Empty(t, hook.all())
	row, err := store.GetHumanRequest(nil, "ask-1")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusPending, row.Status, "запрос не закрывается молча")

	// Живой Run принимает решение как обычно (сервер — источник истины).
	store.addRun(workspace.Run{ID: "run-2", ProjectID: "proj-1", Status: "running"})
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-2/decision", `{"decision":"approve"}`)
	require.Equal(t, 200, status, body)
	require.Len(t, hook.all(), 1)
}

func TestDesktopHitlParallelRequestsDoNotMix(t *testing.T) {
	// Параллельные запросы не смешиваются (H-08): решения разных запросов
	// независимы и фиксируются каждый в своём запросе.
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	server := newDesktopTestServer(t, store, "")
	hook := server.installApprovalHook()

	var wg sync.WaitGroup
	statuses := make([]int, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		statuses[0], _ = desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision", `{"decision":"approve"}`)
	}()
	go func() {
		defer wg.Done()
		statuses[1], _ = desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-2/decision", `{"decision":"reject"}`)
	}()
	wg.Wait()
	require.Equal(t, 200, statuses[0])
	require.Equal(t, 200, statuses[1])

	first, err := store.GetHumanRequest(nil, "ask-1")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusAnswered, first.Status)
	require.Contains(t, first.Response, `"approve"`)
	second, err := store.GetHumanRequest(nil, "ask-2")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusAnswered, second.Status)
	require.Contains(t, second.Response, `"reject"`)
	// Хук видит оба решения — по одному на свой запрос.
	calls := hook.all()
	require.Len(t, calls, 2)
}

// desktopOutboxCount — сколько событий данного типа записал протокол.
func desktopOutboxCount(types []string, eventType string) []string {
	out := []string{}
	for _, item := range types {
		if item == eventType {
			out = append(out, item)
		}
	}
	return out
}

func TestDesktopHitlDecisionHookFailureKeepsRequestOpen(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	server := newDesktopTestServer(t, store, "")
	hook := server.installApprovalHook()
	hook.failWith = errTestTemporalDown

	status, _ := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision",
		`{"decision":"approve"}`)
	require.Equal(t, 409, status)

	row, err := store.GetHumanRequest(nil, "ask-1")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusPending, row.Status, "сбой сигнала не закрывает запрос")
}

func TestDesktopHitlDecisionValidationAndAccess(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	server := newDesktopTestServer(t, store, "")

	// Неизвестный запрос.
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/nope/decision", `{"decision":"approve"}`)
	require.Equal(t, 404, status, body)

	// Неизвестное решение.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision", `{"decision":"maybe"}`)
	require.Equal(t, 422, status, body)

	// §7.2: «Изменить ограничения» без полей формы — ошибка формы, запрос открыт.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision", `{"decision":"narrow"}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "narrow requires")
	row, err := store.GetHumanRequest(nil, "ask-1")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusPending, row.Status, "отклонённая форма не закрывает запрос")

	// Обёртка HITLDecisionCommand принимается тоже.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision",
		`{"decision":{"request_id":"ask-1","decision":"approve","decided_by":"alice"}}`)
	require.Equal(t, 200, status, body)

	// Читатель решать не может; чужой запрос закрыт 403.
	status, _ = desktopPost(t, server, "readertoken", "/v1/desktop/hitl/ask-2/decision", `{"decision":"reject"}`)
	require.Equal(t, 403, status)
	status, _ = desktopPost(t, server, "bobtoken", "/v1/desktop/hitl/ask-1/decision", `{"decision":"reject"}`)
	require.Equal(t, 403, status)
}

var errTestTemporalDown = &desktopAPIError{Code: "temporal_unavailable", Message: "temporal rpc timeout"}

// desktopSweepStore — обёртка над фейковым store с опциональной sweep-поверхностью
// (в продакшене её реализует *workspace.Store, фейки — нет).
type desktopSweepStore struct {
	*desktopTestStore
	sweeps int
}

func (s *desktopSweepStore) ExpireHumanRequests(context.Context) ([]string, error) {
	s.sweeps++
	return nil, nil
}

// Список «Waiting for Me» лениво закрывает вопросы уже завершившихся ранов —
// тот же sweep, что и GET /v1/workspace/human-requests (§33): иначе вопросы
// отменённых ранов вечно висят открытыми, хотя решение отвечает 409.
func TestDesktopHitlListRunsLazySweep(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	wrapped := &desktopSweepStore{desktopTestStore: store}
	server := newDesktopTestServer(t, store, "")
	server.api.store = wrapped

	status, _ := desktopGet(t, server, "alicetoken", "/v1/desktop/hitl")
	require.Equal(t, 200, status)
	require.Equal(t, 1, wrapped.sweeps, "the hitl list sweeps terminal-run asks on read")
}

func TestDesktopHitlResponseJSONNotesMandateModel(t *testing.T) {
	response := desktopHitlResponseJSON(desktopHitlDecision{Decision: "grant_scoped_permission", Comment: "разрешаю деплой"})
	require.Contains(t, response, "grant_scoped_permission")
	require.Contains(t, response, "not_supported")
	require.False(t, strings.Contains(desktopHitlResponseJSON(desktopHitlDecision{Decision: "approve"}), "mandate_status"))
}

// Одобрение карточки запроса полномочий: активируется сам запрошенный мандат
// (requested → authorized → active), а решение уходит сигналом в ждущий
// workflow рана (Approved=true; RunID — карточка «mandate-request/…», реальный
// ран хук резолвит из мандата — main.go desktopApprovalHook).
func TestDesktopHitlMandateCardGrantActivatesRequestedMandateAndSignals(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)
	desktopMandateSeedMandateRequest(t, store, "mand-req-grant")
	hook := server.installApprovalHook()

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/hreq-mand-req-grant/decision",
		`{"decision":"approve","comment":"согласовано"}`)
	require.Equal(t, 200, status, body)

	// Выдан сам запрошенный мандат, а не параллельный скоуп-мандат.
	var payload struct {
		GrantedMandateID *string `json:"granted_mandate_id"`
		MandateStatus    string  `json:"mandate_status"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.NotNil(t, payload.GrantedMandateID)
	require.Equal(t, "mand-req-grant", *payload.GrantedMandateID)
	require.Equal(t, "active", payload.MandateStatus)

	mandate, err := store.GetMandate(nil, "mand-req-grant")
	require.NoError(t, err)
	require.Equal(t, workspace.MandateStatusActive, mandate.Status)

	// Ждущий ран возобновляется ровно один раз, ключ — id карточки.
	calls := hook.all()
	require.Len(t, calls, 1, "the waiting run resumes exactly once")
	require.Equal(t, "mandate-request/mand-req-grant", calls[0].RunID)
	require.Equal(t, "hreq-mand-req-grant", calls[0].OperationID)
	require.True(t, calls[0].Approved)

	row, err := store.GetHumanRequest(nil, "hreq-mand-req-grant")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusAnswered, row.Status)
	require.Contains(t, row.Response, "grant_scoped_permission")
	require.Contains(t, row.Response, "mand-req-grant")
}

// Отказ: запрошенный мандат переходит в denied, ран возобновляется сигналом
// с Approved=false; повторная отправка безопасна (эффект не дублируется).
func TestDesktopHitlMandateCardRejectDeniesRequestedMandateAndSignals(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)
	desktopMandateSeedMandateRequest(t, store, "mand-req-reject")
	hook := server.installApprovalHook()

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/hreq-mand-req-reject/decision",
		`{"decision":"reject","reason":"не в этом ране"}`)
	require.Equal(t, 200, status, body)

	mandate, err := store.GetMandate(nil, "mand-req-reject")
	require.NoError(t, err)
	require.Equal(t, workspace.MandateStatusDenied, mandate.Status)

	calls := hook.all()
	require.Len(t, calls, 1)
	require.False(t, calls[0].Approved)
	require.Equal(t, "mandate-request/mand-req-reject", calls[0].RunID)
	require.Equal(t, "hreq-mand-req-reject", calls[0].OperationID)

	row, err := store.GetHumanRequest(nil, "hreq-mand-req-reject")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusAnswered, row.Status)

	// Повтор — типизированный stale, эффекты не применяются повторно.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/hreq-mand-req-reject/decision", `{"decision":"approve"}`)
	require.Equal(t, 409, status, body)
	require.Len(t, hook.all(), 1)
	mandate, err = store.GetMandate(nil, "mand-req-reject")
	require.NoError(t, err)
	require.Equal(t, workspace.MandateStatusDenied, mandate.Status)
}
