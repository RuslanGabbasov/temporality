package main

// Тесты HITL Desktop-протокола (§8): список Waiting for Me, все ветки
// решений, defer не решает, повторное решение по закрытому запросу — 409.

import (
	"encoding/json"
	"strings"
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

func TestDesktopHitlDecisionRepeatIsConflict(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	server := newDesktopTestServer(t, store, "")
	hook := server.installApprovalHook()

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision",
		`{"decision":"approve","comment":"ок"}`)
	require.Equal(t, 200, status, body)

	// Инвариант: повторное решение по закрытому запросу → 409.
	for _, decision := range []string{"approve", "reject", "defer", "request_changes"} {
		status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision",
			`{"decision":"`+decision+`"}`)
		require.Equal(t, 409, status, decision+": "+body)
	}
	// Хук срабатывал ровно один раз — на первом решении.
	require.Len(t, hook.all(), 1)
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

func TestDesktopHitlResponseJSONNotesMandateModel(t *testing.T) {
	response := desktopHitlResponseJSON(desktopHitlDecision{Decision: "grant_scoped_permission", Comment: "разрешаю деплой"})
	require.Contains(t, response, "grant_scoped_permission")
	require.Contains(t, response, "not_supported")
	require.False(t, strings.Contains(desktopHitlResponseJSON(desktopHitlDecision{Decision: "approve"}), "mandate_status"))
}
