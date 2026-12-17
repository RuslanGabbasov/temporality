package main

// Блокирующий запрос полномочий в conversation-ходе
// (docs/execution-control-plane.md §7.4): ход дожидается решения человека и
// продолжает работу с выданным мандатом, а не заканчивается на «тулза
// дёрнута»; время ожидания решения не расходует инструментальный бюджет фазы.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

// grantAllRequested переводит все запрошенные мандаты фейка в active и
// закрывает их карточки — как это делает контур решения пользователя.
func grantAllRequested(store *fakeExecutionRemoteStore) {
	store.mu.Lock()
	defer store.mu.Unlock()
	for id, mandate := range store.mandates {
		if mandate.Status != workspace.MandateStatusRequested {
			continue
		}
		mandate.Status = workspace.MandateStatusActive
		store.mandates[id] = mandate
		row := store.human[executionMandateHumanID(id)]
		row.Status = workspace.HumanStatusAnswered
		row.Response = `{"decision":"grant_scoped_permission"}`
		store.human[executionMandateHumanID(id)] = row
	}
}

func TestConversationMandateToolWaitsForDecision(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	x := newTestExecutionRemote(store, nil, nil, nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), "mandate-")

	tools := x.blockMandateRequests(buildExecutionToolsFor(x, execTestUser, "conversation:conv-1:msg-1", "proj-1"))
	var mandateRun func(ctx context.Context, args map[string]any) (string, error)
	for _, tool := range tools {
		if tool.def.Name == kernelagent.ExecutionToolMandateRequest {
			mandateRun = tool.run
		}
	}
	require.NotNil(t, mandateRun, "тулза запроса полномочий должна быть в наборе хода")

	// Решение приходит через паузу: до него ход ждёт (не завершается на
	// «status: requested»), после — продолжает работу с выданным мандатом.
	done := make(chan string, 1)
	go func() {
		out, err := mandateRun(context.Background(), map[string]any{
			"target_id":    execTestTarget,
			"workspace_id": execTestWS,
			"operations":   []any{"shell.exec", "files.read"},
			"justification": map[string]any{
				"goal":            "прогнать тесты проекта",
				"why_not_builtin": "нужен тулчейн сборочного сервера",
				"planned_actions": []any{"запуск dotnet test"},
				"resources":       []any{"/srv/app"},
				"alternatives":    []any{"собрать локально"},
			},
			"timeout_sec": float64(10),
		})
		if err != nil {
			done <- "error: " + err.Error()
			return
		}
		done <- out
	}()
	time.Sleep(150 * time.Millisecond)
	grantAllRequested(store)

	var out string
	select {
	case out = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("тулза не вернулась после решения пользователя")
	}
	require.Contains(t, out, "status: requested", "исходный ответ запроса сохраняется")
	require.Contains(t, out, "РЕШЕНИЕ ПОЛЬЗОВАТЕЛЯ: полномочия выданы", "ход продолжает работу после выдачи")
}

func TestConversationMandateWaitReject(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	x := newTestExecutionRemote(store, nil, nil, nil)
	store.mandates["m-rej"] = workspace.Mandate{ID: "m-rej", UserID: execTestUser, Status: workspace.MandateStatusRequested}
	store.human[executionMandateHumanID("m-rej")] = workspace.HumanRequest{ID: executionMandateHumanID("m-rej"), Status: workspace.HumanStatusPending}

	go func() {
		time.Sleep(100 * time.Millisecond)
		store.mu.Lock()
		mandate := store.mandates["m-rej"]
		mandate.Status = workspace.MandateStatusDenied
		store.mandates["m-rej"] = mandate
		row := store.human[executionMandateHumanID("m-rej")]
		row.Status = workspace.HumanStatusAnswered
		row.Response = "доступ не нужен"
		store.human[executionMandateHumanID("m-rej")] = row
		store.mu.Unlock()
	}()

	out := x.awaitMandateDecision(context.Background(), "m-rej", 3*time.Second, "Запрос полномочий создан")
	require.Contains(t, out, "запрос отклонён")
	require.Contains(t, out, "доступ не нужен", "комментарий человека доходит до модели")
}

func TestConversationMandateWaitTimesOutHonestly(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	x := newTestExecutionRemote(store, nil, nil, nil)
	store.mandates["m-slow"] = workspace.Mandate{ID: "m-slow", UserID: execTestUser, Status: workspace.MandateStatusRequested}
	store.human[executionMandateHumanID("m-slow")] = workspace.HumanRequest{ID: executionMandateHumanID("m-slow"), Status: workspace.HumanStatusPending}

	out := x.awaitMandateDecision(context.Background(), "m-slow", 150*time.Millisecond, "Запрос полномочий создан")
	// Без решения — честное «ещё не принято», никакого выдуманного доступа.
	require.Contains(t, out, "ещё не принято")
	require.NotContains(t, out, "полномочия выданы")
}

// TestConversationToolPhaseRefundsHumanWait — ожидание решения человека не
// сжигает инструментальный бюджет фазы: после выдачи мандата у модели остаются
// инструменты, чтобы ПРОДОЛЖИТЬ работу (иначе «бюджет исчерпан» на пустом
// месте — тулза дёрнута, работа не сделана).
func TestConversationToolPhaseRefundsHumanWait(t *testing.T) {
	waiting := directTool{
		def: llm.ToolDef{Name: kernelagent.ExecutionToolMandateRequest, Parameters: map[string]any{"type": "object"}},
		run: func(_ context.Context, _ map[string]any) (string, error) {
			time.Sleep(300 * time.Millisecond)
			return "target_handle: m-1\nstatus: requested", nil
		},
	}
	probe := directTool{
		def: llm.ToolDef{Name: "probe.after", Parameters: map[string]any{"type": "object"}},
		run: func(_ context.Context, _ map[string]any) (string, error) { return "probed", nil },
	}
	round := 0
	call := func(_ context.Context, request kernelagent.ModelRequest) (llm.Completion, error) {
		round++
		switch round {
		case 1:
			return llm.Completion{ToolCalls: []llm.ToolCall{{
				ID: "c1", Name: kernelagent.ExecutionToolMandateRequest,
				Args: map[string]any{"action": "request"},
			}}}, nil
		case 2:
			// Фазовый бюджет (50ms) сгорел бы на ожидании (300ms) без
			// компенсации — и раунд стал бы финальным без инструментов.
			if len(request.Tools) == 0 {
				return llm.Completion{Content: "budget-exhausted"}, nil
			}
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "c2", Name: "probe.after", Args: map[string]any{}}}}, nil
		default:
			return llm.Completion{Content: "worked-after-wait"}, nil
		}
	}
	answer, err := resolveConversationTurnAnswerWithTools(
		context.Background(),
		call,
		kernelagent.ModelRequest{Messages: []llm.Message{{Role: "user", Content: "go"}}},
		[]directTool{waiting, probe},
		directToolLimits{phase: 50 * time.Millisecond, timeout: time.Second, rounds: 4},
		"",
	)
	require.NoError(t, err)
	require.Equal(t, "worked-after-wait", answer, "после ожидания человека ход продолжает работу инструментами")
}
