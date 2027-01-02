package main

// Тесты Agent Workspace Desktop-протокола (§6): задачи агентов, каталог,
// активность из журнала, сообщения и история диалога.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

func desktopSeedAgents(t *testing.T, store *desktopTestStore) {
	t.Helper()
	base := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	store.execTasks["wtask-1"] = &workspace.Task{
		ID: "wtask-1", ProjectID: "proj-1", AgentID: "agent-1",
		Title: "Собрать материалы", Prompt: "собери материалы",
	}
	store.agents["agent-1"] = workspace.Agent{
		ID: "agent-1", Name: "Research Agent", Description: "Демо-агент",
		Model: "mimo-v2", ProjectID: "proj-1",
	}
	store.agents["agent-2"] = workspace.Agent{ID: "agent-2", Name: "Отчётный", ProjectID: "proj-1"}

	store.addRun(workspace.Run{
		ID: "wr-1", RunID: "run-1", TaskID: "wtask-1", ProjectID: "proj-1", AgentID: "agent-1",
		Status: "running", ExecContext: map[string]any{"actor": "alice"},
		CreatedAt: base, UpdatedAt: base.Add(time.Minute),
	})
	store.addRun(workspace.Run{
		ID: "wr-2", RunID: "run-2", TaskID: "wtask-2", ProjectID: "proj-1", AgentID: "agent-2",
		Status: "failed", Error: "модель недоступна", ExecContext: map[string]any{"actor": "alice"},
		CreatedAt: base, UpdatedAt: base.Add(2 * time.Minute),
	})
	store.addRun(workspace.Run{
		ID: "wr-3", RunID: "run-3", ProjectID: "proj-1", AgentID: "agent-1",
		Status: "cancelled", ExecContext: map[string]any{"actor": "alice"},
		CreatedAt: base, UpdatedAt: base.Add(3 * time.Minute),
	})
	// Чужой ран не должен попадать в списки пользователя.
	store.addRun(workspace.Run{
		ID: "wr-9", RunID: "run-foreign", AgentID: "agent-1",
		Status: "completed", ExecContext: map[string]any{"actor": "bob"},
	})

	now := base.Add(4 * time.Minute)
	store.workTasks["task-1"] = &workspace.WorkTask{
		ID: "task-1", Title: "Делегированная работа", OwnerID: "alice", CreatedBy: "alice",
		Status: workspace.WorkStatusInProgress, SagaID: "saga-1",
		Delegation: &workspace.WorkDelegation{
			Kind: "agent", AgentID: "agent-3", WorkspaceTaskID: "wtask-9",
			ExpectedResult: "таблица со сводкой",
		},
		CreatedAt: now, UpdatedAt: now,
	}
}

func TestDesktopAgentTasksList(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	server := newDesktopTestServer(t, store, "")

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-tasks")
	require.Equal(t, 200, status, body)

	var payload struct {
		AgentTasks []desktopAgentTask `json:"agent_tasks"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))

	byID := map[string]desktopAgentTask{}
	for _, task := range payload.AgentTasks {
		byID[task.ID] = task
	}
	require.Len(t, byID, 4)

	running := byID["run-1"]
	require.Equal(t, "running", running.Status)
	require.Equal(t, "agent-1", running.AgentID)
	require.Equal(t, "Собрать материалы", running.Title, "заголовок берётся из workspace_task")
	require.NotNil(t, running.ArtifactIDs)

	failed := byID["run-2"]
	require.Equal(t, "failed", failed.Status)
	require.Equal(t, "модель недоступна", failed.BlockedReason)
	require.NotNil(t, failed.CompletedAt)

	cancelled := byID["run-3"]
	require.Equal(t, "blocked", cancelled.Status, "cancelled → blocked (в протоколе нет cancelled)")
	require.Equal(t, "cancelled", cancelled.BlockedReason)

	delegated := byID["wtask-9"]
	require.Equal(t, "agent-3", delegated.AgentID)
	require.Equal(t, "Делегированная работа", delegated.Title)
	require.Equal(t, "running", delegated.Status)
	require.Equal(t, "таблица со сводкой", delegated.ExpectedResult)
	require.Equal(t, "task-1", delegated.SourceTaskID)
	require.Equal(t, "saga-1", delegated.SagaID)

	require.NotContains(t, byID, "run-foreign", "чужие раны не показываются")
}

func TestDesktopAgentsCatalog(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	// Агенты реестра без единого запуска — тоже в каталоге выбора.
	store.agents["agent-4"] = workspace.Agent{ID: "agent-4", Name: "Ночной аналитик", Model: "mimo-v2"}
	store.agents["agent-5"] = workspace.Agent{ID: "agent-5", Name: "QA-агент"}
	store.human["ask-1"] = workspace.HumanRequest{
		ID: "ask-1", RunID: "run-2", AgentID: "agent-2", Question: "жду ответа",
		Status: workspace.HumanStatusPending, ResolvedUser: "alice",
	}
	server := newDesktopTestServer(t, store, "")

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agents")
	require.Equal(t, 200, status, body)

	var payload struct {
		Agents []desktopAgent `json:"agents"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))

	byID := map[string]desktopAgent{}
	for _, agent := range payload.Agents {
		byID[agent.ID] = agent
	}
	require.Len(t, byID, 5, "каталог = активность + весь реестр агентов")

	require.Equal(t, "Research Agent", byID["agent-1"].Name)
	require.Equal(t, "mimo-v2", byID["agent-1"].Model)
	require.Equal(t, "running", byID["agent-1"].Status)
	require.Equal(t, "waiting", byID["agent-2"].Status, "открытый запрос к человеку ждёт решения")
	require.Equal(t, "agent-3", byID["agent-3"].ID)
	require.Equal(t, "agent-3", byID["agent-3"].Name, "без каталога имя = id")
	require.Equal(t, "running", byID["agent-3"].Status, "делегирование в работе")
	require.Equal(t, "Ночной аналитик", byID["agent-4"].Name, "агент без запусков берёт имя из реестра")
	require.Equal(t, "idle", byID["agent-4"].Status)
	require.Equal(t, "QA-агент", byID["agent-5"].Name)
}

func TestDesktopAgentActivityFromJournal(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	base := time.Date(2026, 12, 7, 9, 30, 0, 0, time.UTC)
	journal := &desktopTestJournal{events: []observation.Event{
		desktopEventStub("run.started", "run-1", "alice", base, map[string]any{"title": "Собрать материалы"}),
		desktopEventStub("approval.requested", "run-1", "alice", base.Add(time.Minute), map[string]any{"action": "shell", "reason": "rm -rf"}),
		desktopEventStub("tool.blocked", "run-1", "alice", base.Add(2*time.Minute), map[string]any{"reason": "approval_timeout", "operation_id": "op-1"}),
		desktopEventStub("run.failed", "run-2", "alice", base.Add(3*time.Minute), map[string]any{"error_type": "ModelError"}),
		// Технические и чужие события не попадают в Agent Activity.
		desktopEventStub("turn.started", "run-1", "alice", base.Add(4*time.Minute), map[string]any{"turn": 1}),
		desktopEventStub("run.started", "run-foreign", "bob", base.Add(5*time.Minute), map[string]any{"title": "чужой"}),
	}}
	server := newDesktopTestServer(t, store, journal.server(t).URL)

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agents/activity")
	require.Equal(t, 200, status, body)

	var payload struct {
		Activity []desktopAgentActivity `json:"activity"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Len(t, payload.Activity, 4)

	// Лента активности — новые события первыми (order=desc).
	require.Equal(t, "run-2", payload.Activity[0].AgentTaskID)
	require.Equal(t, "failed", payload.Activity[0].Kind)
	require.Equal(t, "agent-2", payload.Activity[0].AgentID)

	require.Equal(t, "blocked", payload.Activity[1].Kind)
	require.Equal(t, "op-1", payload.Activity[1].Detail)

	require.Equal(t, "help_requested", payload.Activity[2].Kind)
	require.Contains(t, payload.Activity[2].Summary, "согласование")

	require.Equal(t, "run-1", payload.Activity[3].AgentTaskID)
	require.Equal(t, "started", payload.Activity[3].Kind)
	require.Equal(t, "Собрать материалы", payload.Activity[3].Summary)
	require.Equal(t, "agent-1", payload.Activity[3].AgentID)
}

func TestDesktopMessagesToRunJournalNote(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	server := newDesktopTestServer(t, store, "")

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/messages",
		`{"agent_id":"agent-1","agent_task_id":"run-1","text":"продолжай отчёт","attachment_ids":["art-1"]}`)
	require.Equal(t, 201, status, body)

	var payload struct {
		Message desktopDialogMessage `json:"message"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Equal(t, "user", payload.Message.Role)
	require.Equal(t, "продолжай отчёт", payload.Message.Content)
	require.Equal(t, "run-1", payload.Message.CorrelationID)
	require.Equal(t, []string{"art-1"}, payload.Message.AttachmentIDs)
	require.True(t, payload.Message.Done)

	// Заметка журналируется в таймлайн рана (run.user_note).
	event, ok := server.outbox.find("run.user_note")
	require.True(t, ok)
	require.Equal(t, "run-1", event.Context.Run)
	require.Equal(t, "продолжай отчёт", event.Data["text"])
	require.Equal(t, "alice", event.Data["actor_id"])

	// Новая exec-задача не создаётся — ран уже существует.
	require.Len(t, store.execTasks, 1)
}

func TestDesktopMessagesStartDialog(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	server := newDesktopTestServer(t, store, "")

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/messages",
		`{"agent_id":"agent-1","text":"привет, собери сводку"}`)
	require.Equal(t, 201, status, body)

	var payload struct {
		Message desktopDialogMessage `json:"message"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Equal(t, "привет, собери сводку", payload.Message.Content)

	// Новый диалог: exec-задача как в delegate-agent (проект агента).
	var created *workspace.Task
	for _, task := range store.execTasks {
		if task.Title == "привет, собери сводку" {
			created = task
		}
	}
	require.NotNil(t, created, "задача диалога создана")
	require.Equal(t, "agent-1", created.AgentID)
	require.Equal(t, "proj-1", created.ProjectID)
	require.Equal(t, created.ID, payload.Message.CorrelationID)

	event, ok := server.outbox.find("agent.message")
	require.True(t, ok)
	require.Equal(t, "agent-1", event.Data["agent_id"])
	require.Equal(t, created.ID, event.Data["agent_task_id"])
}

func TestDesktopMessagesRequireText(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	server := newDesktopTestServer(t, store, "")

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/messages", `{"agent_id":"agent-1","text":"  "}`)
	require.Equal(t, 422, status, body)
}

func TestDesktopAgentDialogHistory(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	base := time.Date(2026, 12, 7, 9, 5, 0, 0, time.UTC)
	journal := &desktopTestJournal{events: []observation.Event{
		desktopEventStub("turn.started", "run-1", "alice", base, map[string]any{"turn": 1}),
		desktopEventStub("run.user_note", "run-1", "alice", base.Add(time.Minute), map[string]any{"text": "добавь выводы", "actor_id": "alice"}),
		desktopEventStub("turn.completed", "run-1", "alice", base.Add(2*time.Minute), map[string]any{"turn": 1}),
		desktopEventStub("agent.summary", "run-1", "agent-1", base.Add(3*time.Minute), map[string]any{"answer": "выводы готовы"}),
		// Чужой ран в диалог агента не попадает.
		desktopEventStub("run.user_note", "run-foreign", "bob", base.Add(4*time.Minute), map[string]any{"text": "чужое"}),
	}}
	server := newDesktopTestServer(t, store, journal.server(t).URL)

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agents/agent-1/dialog")
	require.Equal(t, 200, status, body)

	var payload struct {
		AgentID  string                 `json:"agent_id"`
		Messages []desktopDialogMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Equal(t, "agent-1", payload.AgentID)
	require.Len(t, payload.Messages, 3, "старты ходов не пузырятся в таймлайне")

	require.Equal(t, "user", payload.Messages[0].Role)
	require.Equal(t, "добавь выводы", payload.Messages[0].Content)
	require.Equal(t, "run-1", payload.Messages[0].CorrelationID)
	require.Equal(t, "system", payload.Messages[1].Role)
	require.Equal(t, "turn", payload.Messages[1].Kind, "завершение хода — строка ленты активности")
	require.Equal(t, "Ход 1 завершён", payload.Messages[1].Content)
	require.Equal(t, "agent", payload.Messages[2].Role)
	require.Equal(t, "выводы готовы", payload.Messages[2].Content)
}

func TestDesktopDialogExecutionEvents(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	base := time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)
	journal := &desktopTestJournal{events: []observation.Event{
		desktopEventStub("tool.started", "run-1", "alice", base, map[string]any{
			"tool": "run_command", "operation_id": "op-1", "tool_call_id": "call-1",
			"arguments": `{"command":["ls"]}`,
		}),
		desktopEventStub("tool.completed", "run-1", "alice", base.Add(time.Minute), map[string]any{
			"tool": "run_command", "operation_id": "op-1", "output": "ok", "exit_code": float64(0),
		}),
		desktopEventStub("model.completed", "run-1", "alice", base.Add(2*time.Minute), map[string]any{
			"turn": float64(3), "total_tokens": float64(1200),
		}),
		desktopEventStub("human.requested", "run-1", "alice", base.Add(3*time.Minute), map[string]any{
			"question": "Продолжить?",
		}),
	}}
	server := newDesktopTestServer(t, store, journal.server(t).URL)

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agents/agent-1/dialog")
	require.Equal(t, 200, status, body)
	var payload struct {
		Messages []desktopDialogMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Len(t, payload.Messages, 4)

	// Инструменты — структурированные строки для блоков (kind tool).
	toolStart := payload.Messages[0]
	require.Equal(t, "tool", toolStart.Kind)
	require.Equal(t, "tool.started", toolStart.Event)
	require.Equal(t, "op-1", toolStart.Data["operation_id"])
	require.Equal(t, "tool", payload.Messages[1].Kind)
	require.Equal(t, "tool.completed", payload.Messages[1].Event)

	// События исполнения — сырой журнал для ленты активности (ui-core).
	require.Equal(t, "event", payload.Messages[2].Kind)
	require.Equal(t, "model.completed", payload.Messages[2].Event)

	// Вопросы HITL — карточки в контексте диалога.
	question := payload.Messages[3]
	require.Equal(t, "hitl", question.Kind)
	require.Equal(t, "human.requested", question.Event)
	require.Equal(t, "Продолжить?", question.Data["question"])
}

func TestDesktopDialogDelegationEvents(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	base := time.Date(2026, 12, 7, 11, 30, 0, 0, time.UTC)
	journal := &desktopTestJournal{events: []observation.Event{
		desktopEventStub("agent.asked", "run-1", "alice", base, map[string]any{
			"request_id": "req-1", "to_run": "run-2", "to_agent": "agent-2", "payload": "сводка",
		}),
		desktopEventStub("agent.answer.received", "run-1", "alice", base.Add(time.Minute), map[string]any{
			"request_id": "req-1", "from_run": "run-2", "from_agent": "agent-2", "payload": "готово",
		}),
	}}
	server := newDesktopTestServer(t, store, journal.server(t).URL)

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agents/agent-1/dialog")
	require.Equal(t, 200, status, body)
	var payload struct {
		Messages []desktopDialogMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Len(t, payload.Messages, 2)

	// Переписка агентов — сырой журнал для блоков делегирования (ui-core).
	require.Equal(t, "event", payload.Messages[0].Kind)
	require.Equal(t, "agent.asked", payload.Messages[0].Event)
	require.Equal(t, "agent-2", payload.Messages[0].Data["to_agent"])
	require.Equal(t, "event", payload.Messages[1].Kind)
	require.Equal(t, "agent.answer.received", payload.Messages[1].Event)
	require.Equal(t, "agent-2", payload.Messages[1].Data["from_agent"])
}

func TestDesktopCancelAgentTaskStopsRun(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	server := newDesktopTestServer(t, store, "")
	capture := &desktopCancelRunCapture{}
	server.api.cancelRun = capture.call

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/agent-tasks/run-1/cancel", `{"message_id":""}`)
	require.Equal(t, 200, status, body)
	var payload struct {
		Cancelled bool `json:"cancelled"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.True(t, payload.Cancelled)
	// Отмена уходит в workflow рана с его проектом (§9.2).
	require.Equal(t, []string{"run-1|proj-1"}, capture.calls)
}

func TestDesktopCancelAgentTaskStopsTurn(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	conv.addConversation(workspace.Conversation{ID: "conv-1", OwnerID: "alice"})
	server := newDesktopTestServerWith(t, store, "", conv)
	cancelled := false
	flight := &webTurnFlight{cancel: func() { cancelled = true }}
	dispatcher := &webTurnDispatcher{store: conv}
	dispatcher.inFlight.Store("conv-1:m-1", flight)
	server.api.turns = dispatcher

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/agent-tasks/conv-1/cancel", `{"message_id":"m-1"}`)
	require.Equal(t, 200, status, body)
	require.Contains(t, body, `"cancelled":true`)
	// Ход conversation-движка обрывается как в веб-чате (cancelTurn).
	require.True(t, flight.userCancelled.Load())
	require.True(t, cancelled)
}

func TestDesktopCancelAgentTaskNothingInFlight(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	server := newDesktopTestServer(t, store, "")

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/agent-tasks/unknown/cancel", `{"message_id":""}`)
	require.Equal(t, 200, status, body)
	// В полёте ничего нет — честный false, а не имитация успеха (§9.3).
	require.Contains(t, body, `"cancelled":false`)
}

// desktopCancelRunCapture фиксирует вызовы cancelRun (Temporal в тестах нет).
type desktopCancelRunCapture struct {
	calls []string
}

func (c *desktopCancelRunCapture) call(_ context.Context, runID, project string) error {
	c.calls = append(c.calls, runID+"|"+project)
	return nil
}

func TestDesktopFindRunMatchesRunID(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	server := newDesktopTestServer(t, store, "")

	run, ok := server.api.desktopFindRun(context.Background(), "alice", "agent-1", "run-1")
	require.True(t, ok)
	require.Equal(t, "run-1", run.RunID)

	// Ран другого агента по тому же id не подходит под фильтр агента.
	_, ok = server.api.desktopFindRun(context.Background(), "alice", "agent-9", "run-1")
	require.False(t, ok)
}

func TestHreqMatchesRun(t *testing.T) {
	require.True(t, hreqMatchesRun("run-1", "run-1"))
	require.True(t, hreqMatchesRun("req-run-1-turn-02-call_abc", "run-1"))
	require.True(t, hreqMatchesRun("req-bgtask-ccc-run-turn-02-call_x", "bgtask-ccc-run"))
	// Без разделительного дефиса после runID совпадений быть не должно.
	require.False(t, hreqMatchesRun("req-run-10-turn-01", "run-1"))
	require.False(t, hreqMatchesRun("req-run-1-turn-01", "run-10"))
	require.False(t, hreqMatchesRun("req-run-10-a", "run-1"))
	require.False(t, hreqMatchesRun("", "run-1"))
	require.False(t, hreqMatchesRun("run-1", ""))
}

func TestDesktopAgentTasksPendingApprovalMarksRunBlocked(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	base := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

	// Обычный running без открытых запросов — остаётся running.
	store.addRun(workspace.Run{
		ID: "wr-plain", RunID: "run-plain", ProjectID: "proj-1", AgentID: "agent-1",
		Status: "running", ExecContext: map[string]any{"actor": "alice"},
		CreatedAt: base, UpdatedAt: base.Add(time.Minute),
	})
	// Локальное согласование с синтетическим RunID "req-<runID>-...".
	store.addRun(workspace.Run{
		ID: "wr-local", RunID: "bgtask-local-run", ProjectID: "proj-1", AgentID: "agent-1",
		Status: "running", ExecContext: map[string]any{"actor": "alice"},
		CreatedAt: base, UpdatedAt: base.Add(2 * time.Minute),
	})
	// Граница дефиса: "req-run-10-turn-01" не должно совпадать с "run-1",
	// а "req-run-1-turn-01" не должно совпадать с "run-10".
	store.addRun(workspace.Run{
		ID: "wr-ten", RunID: "run-10", ProjectID: "proj-1", AgentID: "agent-1",
		Status: "running", ExecContext: map[string]any{"actor": "alice"},
		CreatedAt: base, UpdatedAt: base.Add(3 * time.Minute),
	})
	store.addRun(workspace.Run{
		ID: "wr-one-exact", RunID: "run-1-only", ProjectID: "proj-1", AgentID: "agent-1",
		Status: "running", ExecContext: map[string]any{"actor": "alice"},
		CreatedAt: base, UpdatedAt: base.Add(3 * time.Minute),
	})
	// Завершённый ран с висящей hreq не откатывается в blocked.
	store.addRun(workspace.Run{
		ID: "wr-done", RunID: "run-done", ProjectID: "proj-1", AgentID: "agent-1",
		Status: "completed", ExecContext: map[string]any{"actor": "alice"},
		CreatedAt: base, UpdatedAt: base.Add(4 * time.Minute),
	})
	// Ран с уже закрытой (answered) hreq остаётся running.
	store.addRun(workspace.Run{
		ID: "wr-answered", RunID: "run-answered", ProjectID: "proj-1", AgentID: "agent-1",
		Status: "running", ExecContext: map[string]any{"actor": "alice"},
		CreatedAt: base, UpdatedAt: base.Add(5 * time.Minute),
	})
	// Пустой Question — причина берётся из Context.
	store.addRun(workspace.Run{
		ID: "wr-ctx", RunID: "run-ctx", ProjectID: "proj-1", AgentID: "agent-1",
		Status: "running", ExecContext: map[string]any{"actor": "alice"},
		CreatedAt: base, UpdatedAt: base.Add(6 * time.Minute),
	})
	// Пустые Question и Context — BlockedReason остаётся пустым (не "cancelled"!).
	store.addRun(workspace.Run{
		ID: "wr-empty", RunID: "run-empty", ProjectID: "proj-1", AgentID: "agent-1",
		Status: "running", ExecContext: map[string]any{"actor": "alice"},
		CreatedAt: base, UpdatedAt: base.Add(7 * time.Minute),
	})
	// Длинный кириллический вопрос (>180 рун) обрезается по рунам UTF-8.
	store.addRun(workspace.Run{
		ID: "wr-long", RunID: "run-long", ProjectID: "proj-1", AgentID: "agent-1",
		Status: "running", ExecContext: map[string]any{"actor": "alice"},
		CreatedAt: base, UpdatedAt: base.Add(8 * time.Minute),
	})

	longQuestion := strings.Repeat("Ждёт подтверждения ", 15) // 285 рун
	store.human["hreq-direct"] = workspace.HumanRequest{
		ID: "hreq-direct", RunID: "run-1", AgentID: "agent-1",
		Question: "Подтвердите запуск команды", Status: workspace.HumanStatusPending,
		ResolvedUser: "alice", CreatedAt: base.Add(10 * time.Minute),
	}
	store.human["hreq-local"] = workspace.HumanRequest{
		ID: "hreq-local", RunID: "req-bgtask-local-run-turn-02-call_x", AgentID: "agent-1",
		Question: "Разрешить локальный инструмент «shell» на вашей машине?",
		Status:   workspace.HumanStatusDelivered, ResolvedUser: "alice",
		CreatedAt: base.Add(11 * time.Minute),
	}
	// Запрос с RunID="req-run-10-turn-01" относится к run-10 и не должен
	// ложно матчить run-1 (без разделительного дефиса).
	store.human["hreq-prefix-false"] = workspace.HumanRequest{
		ID: "hreq-prefix-false", RunID: "req-run-10-turn-01", AgentID: "agent-1",
		Question: "Запрос для run-10", Status: workspace.HumanStatusPending,
		ResolvedUser: "alice", CreatedAt: base.Add(20 * time.Minute),
	}
	store.human["hreq-done"] = workspace.HumanRequest{
		ID: "hreq-done", RunID: "run-done", AgentID: "agent-1",
		Question: "Поздний вопрос", Status: workspace.HumanStatusPending,
		ResolvedUser: "alice", CreatedAt: base.Add(12 * time.Minute),
	}
	store.human["hreq-answered"] = workspace.HumanRequest{
		ID: "hreq-answered", RunID: "run-answered", AgentID: "agent-1",
		Question: "Уже отвечено", Status: workspace.HumanStatusAnswered,
		ResolvedUser: "alice", CreatedAt: base.Add(13 * time.Minute),
	}
	store.human["hreq-ctx"] = workspace.HumanRequest{
		ID: "hreq-ctx", RunID: "req-run-ctx-turn-01", AgentID: "agent-1",
		Question: "   ", Context: "command=grep -n '^#' README.md",
		Status: workspace.HumanStatusPending, ResolvedUser: "alice",
		CreatedAt: base.Add(14 * time.Minute),
	}
	store.human["hreq-empty"] = workspace.HumanRequest{
		ID: "hreq-empty", RunID: "req-run-empty-turn-01", AgentID: "agent-1",
		Question: " ", Context: "",
		Status: workspace.HumanStatusPending, ResolvedUser: "alice",
		CreatedAt: base.Add(15 * time.Minute),
	}
	store.human["hreq-long"] = workspace.HumanRequest{
		ID: "hreq-long", RunID: "req-run-long-turn-01", AgentID: "agent-1",
		Question: longQuestion, Status: workspace.HumanStatusPending,
		ResolvedUser: "alice", CreatedAt: base.Add(16 * time.Minute),
	}
	// Чужой пользователь не влияет на список alice.
	store.human["hreq-foreign"] = workspace.HumanRequest{
		ID: "hreq-foreign", RunID: "run-plain", AgentID: "agent-1",
		Question: "Чужой запрос", Status: workspace.HumanStatusPending,
		ResolvedUser: "bob", CreatedAt: base.Add(17 * time.Minute),
	}

	server := newDesktopTestServer(t, store, "")
	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-tasks")
	require.Equal(t, 200, status, body)

	var payload struct {
		AgentTasks []desktopAgentTask `json:"agent_tasks"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	byID := map[string]desktopAgentTask{}
	for _, task := range payload.AgentTasks {
		byID[task.ID] = task
	}

	require.Equal(t, "blocked", byID["run-1"].Status)
	require.Equal(t, "Подтвердите запуск команды", byID["run-1"].BlockedReason,
		"запрос req-run-10-turn-01 не должен перебивать точный run-1")

	require.Equal(t, "blocked", byID["bgtask-local-run"].Status)
	require.Equal(t, "Разрешить локальный инструмент «shell» на вашей машине?", byID["bgtask-local-run"].BlockedReason)

	require.Equal(t, "blocked", byID["run-10"].Status)
	require.Equal(t, "Запрос для run-10", byID["run-10"].BlockedReason)
	require.Equal(t, "running", byID["run-1-only"].Status, "запрос req-run-10-turn-01 не матчит run-1-only без дефиса")
	require.Empty(t, byID["run-1-only"].BlockedReason)
	require.Equal(t, "running", byID["run-plain"].Status)
	require.Empty(t, byID["run-plain"].BlockedReason)

	require.Equal(t, "completed", byID["run-done"].Status, "терминальный статус не перезаписывается")
	require.Equal(t, "running", byID["run-answered"].Status, "закрытый запрос не блокирует")

	require.Equal(t, "blocked", byID["run-ctx"].Status)
	require.Equal(t, "command=grep -n '^#' README.md", byID["run-ctx"].BlockedReason)

	require.Equal(t, "blocked", byID["run-empty"].Status)
	require.Empty(t, byID["run-empty"].BlockedReason, "пустая причина не должна превращаться в cancelled")

	require.Equal(t, "blocked", byID["run-long"].Status)
	require.True(t, utf8.ValidString(byID["run-long"].BlockedReason))
	require.True(t, strings.HasSuffix(byID["run-long"].BlockedReason, "…"))
	require.Equal(t, 181, utf8.RuneCountInString(byID["run-long"].BlockedReason))
	require.Equal(t, string([]rune(longQuestion)[:180])+"…", byID["run-long"].BlockedReason)
}
