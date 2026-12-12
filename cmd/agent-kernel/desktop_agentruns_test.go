package main

// Тесты списка и карточки фоновых ранов (desktop_agentruns.go): владелец по
// актору журнала, статусы из терминальных событий, живые раны (state=running),
// ответ агента в карточке и отказ по чужому рану.

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
)

func desktopRunEvent(eventType, runID, actor, project, task string, at time.Time, data map[string]any) observation.Event {
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    eventType + "/" + runID + "/" + task + "/" + strconv.FormatInt(at.UnixNano(), 10),
		OccurredAt: at,
		Source:     observation.Source{ID: "kernel", Integration: "agent-kernel", Version: "1"},
		Context:    observation.Context{Run: runID, Project: project, Task: task, Actor: observation.Actor{ID: actor, Type: "human"}},
		Type:       eventType,
		Data:       data,
	}
}

func desktopAgentRunsJournal(base time.Time) *desktopTestJournal {
	return &desktopTestJournal{events: []observation.Event{
		// Мой завершённый фоновой ран с итогом.
		desktopRunEvent("run.started", "bgtask-1-run", "alice", "rd", "bgtask-1", base.Add(time.Minute), map[string]any{"title": "Минимальные тесты к PR 2519", "agent_id": "agent-1", "task_id": "bgtask-1"}),
		desktopRunEvent("tool.failed", "bgtask-1-run", "alice", "rd", "bgtask-1", base.Add(2*time.Minute), map[string]any{"tool": "run_command", "error": "command_not_allowed"}),
		desktopRunEvent("run.completed", "bgtask-1-run", "alice", "rd", "bgtask-1", base.Add(3*time.Minute), map[string]any{"turns": 2}),
		desktopRunEvent("agent.summary", "bgtask-1-run", "agent-1", "rd", "bgtask-1", base.Add(3*time.Minute+time.Second), map[string]any{"answer": "Тесты написаны, всё зелёное"}),
		// Мой всё ещё живой ран.
		desktopRunEvent("run.started", "bgtask-2-run", "alice", "rd", "bgtask-2", base.Add(2*time.Minute), map[string]any{"title": "Поднять dev-сервер", "agent_id": "agent-1", "task_id": "bgtask-2"}),
		// Старый ран без терминального близнеца (в производстве достаёт state=running).
		desktopRunEvent("run.started", "bgtask-old-run", "alice", "rd", "bgtask-old", base.Add(-72*time.Hour), map[string]any{"agent_id": "agent-1", "task_id": "bgtask-old"}),
		// Чужой ран — не показывается.
		desktopRunEvent("run.started", "bgtask-foreign-run", "bob", "rd", "bgtask-foreign", base.Add(3*time.Minute), map[string]any{"task_id": "bgtask-foreign"}),
		desktopRunEvent("run.completed", "bgtask-foreign-run", "bob", "rd", "bgtask-foreign", base.Add(4*time.Minute), nil),
	}}
}

func TestDesktopAgentRunsList(t *testing.T) {
	base := time.Date(2026, 12, 11, 16, 22, 0, 0, time.UTC)
	journal := desktopAgentRunsJournal(base)
	store := newDesktopTestStore()
	server := newDesktopTestServer(t, store, journal.server(t).URL)

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs")
	require.Equal(t, 200, status, body)

	var payload struct {
		AgentRuns []desktopAgentRun `json:"agent_runs"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))

	byRun := map[string]desktopAgentRun{}
	for _, run := range payload.AgentRuns {
		byRun[run.RunID] = run
	}
	require.Len(t, byRun, 3, "чужой ран и фильтры журнала: %v", body)

	completed := byRun["bgtask-1-run"]
	require.Equal(t, "completed", completed.Status)
	require.Equal(t, "Минимальные тесты к PR 2519", completed.Title)
	require.Equal(t, "agent-1", completed.AgentID)
	require.Equal(t, "rd", completed.Project)
	require.Equal(t, "bgtask-1", completed.TaskID)
	require.NotEmpty(t, completed.StartedAt)
	require.NotEmpty(t, completed.CompletedAt)

	running := byRun["bgtask-2-run"]
	require.Equal(t, "running", running.Status)
	require.Empty(t, running.CompletedAt)

	// Старый живой ран в списке есть — достаётся state=running (фейк
	// возвращает всё, продакшн-журнал матчит по всему корпусу).
	require.Contains(t, byRun, "bgtask-old-run")
	require.Equal(t, "running", byRun["bgtask-old-run"].Status)

	// Новые вперёд.
	require.Greater(t, payload.AgentRuns[0].StartedAt, payload.AgentRuns[len(payload.AgentRuns)-1].StartedAt)
}

func TestDesktopAgentRunsListForeignToken(t *testing.T) {
	base := time.Date(2026, 12, 11, 16, 22, 0, 0, time.UTC)
	journal := desktopAgentRunsJournal(base)
	store := newDesktopTestStore()
	server := newDesktopTestServer(t, store, journal.server(t).URL)

	status, body := desktopGet(t, server, "bobtoken", "/v1/desktop/agent-runs")
	require.Equal(t, 200, status, body)

	var payload struct {
		AgentRuns []desktopAgentRun `json:"agent_runs"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Len(t, payload.AgentRuns, 1)
	require.Equal(t, "bgtask-foreign-run", payload.AgentRuns[0].RunID)
	require.Equal(t, "completed", payload.AgentRuns[0].Status)
}

func TestDesktopAgentRunsListWithoutJournal(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopTestServer(t, store, "")

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs")
	require.Equal(t, 200, status, body)
	require.JSONEq(t, `{"agent_runs": []}`, body)
}

func TestDesktopAgentRunDetail(t *testing.T) {
	base := time.Date(2026, 12, 11, 16, 22, 0, 0, time.UTC)
	journal := desktopAgentRunsJournal(base)
	store := newDesktopTestStore()
	server := newDesktopTestServer(t, store, journal.server(t).URL)

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs/bgtask-1-run")
	require.Equal(t, 200, status, body)

	var detail desktopAgentRunDetail
	require.NoError(t, json.Unmarshal([]byte(body), &detail))
	require.Equal(t, "bgtask-1-run", detail.RunID)
	require.Equal(t, "completed", detail.Status)
	require.Equal(t, "Минимальные тесты к PR 2519", detail.Title)
	require.Equal(t, "Тесты написаны, всё зелёное", detail.Answer)
	require.Equal(t, "rd", detail.Project)
	require.Equal(t, "bgtask-1", detail.TaskID)
	require.NotEmpty(t, detail.StartedAt)
	require.NotEmpty(t, detail.CompletedAt)
	require.NotEmpty(t, detail.Trace)
	// Трейс старые сверху.
	require.True(t, detail.Trace[0].OccurredAt <= detail.Trace[len(detail.Trace)-1].OccurredAt)
	// Хвост трейса несёт и запуск, и итог.
	require.Equal(t, "run.started", detail.Trace[0].Event)
	require.Equal(t, "agent.summary", detail.Trace[len(detail.Trace)-1].Event)
}

func TestDesktopAgentRunDetailForeignRun(t *testing.T) {
	base := time.Date(2026, 12, 11, 16, 22, 0, 0, time.UTC)
	journal := desktopAgentRunsJournal(base)
	store := newDesktopTestStore()
	server := newDesktopTestServer(t, store, journal.server(t).URL)

	// Чужой ран: 404 без раскрытия содержимого.
	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs/bgtask-foreign-run")
	require.Equal(t, 404, status, body)

	// Неизвестный ран — тоже 404.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs/bgtask-missing-run")
	require.Equal(t, 404, status, body)
}

func TestDesktopRunTitleOfFallsBackToTaskAndRun(t *testing.T) {
	base := time.Date(2026, 12, 11, 16, 0, 0, 0, time.UTC)
	ev := desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil)
	require.Equal(t, "task-x", desktopRunTitleOf(ev))

	ev.Context.Task = ""
	require.Equal(t, "run-x", desktopRunTitleOf(ev))

	ev.Data = map[string]any{"title": "Именованный ран"}
	require.Equal(t, "Именованный ран", desktopRunTitleOf(ev))
}
