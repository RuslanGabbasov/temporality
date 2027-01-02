package main

// Тесты списка и карточки фоновых ранов (desktop_agentruns.go): владелец по
// актору журнала, статусы из терминальных событий, живые раны (state=running),
// ответ агента в карточке и отказ по чужому рану.

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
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

// TestDesktopRunOutcomeStatus — журнал run.completed несёт статус только у
// принудительного финала (turn_limit и др.); обычное завершение и легаси-
// написания обязаны дать контракт десктопа (running | completed | failed |
// cancelled), иначе RunsPanel индексирует тон/i18n по неизвестному ключу.
func TestDesktopRunOutcomeStatus(t *testing.T) {
	cases := []struct {
		in        string
		want      string
		wantNotes bool
	}{
		{"", "completed", false},
		{"completed", "completed", false},
		{"succeeded", "completed", false},
		{"failed", "failed", false},
		{"cancelled", "cancelled", false},
		{"canceled", "cancelled", false},
		{"turn_limit", "failed", true},
		{"time_limit", "failed", true},
		{"token_limit", "failed", true},
		{"budget_limit", "failed", true},
		{"something_new", "failed", true},
	}
	for _, tc := range cases {
		status, note := desktopRunOutcomeStatus(tc.in)
		require.Equal(t, tc.want, status, "status(%q)", tc.in)
		if tc.wantNotes {
			require.Contains(t, note, tc.in, "note(%q) должен называть причину", tc.in)
		} else {
			require.Empty(t, note, "note(%q)", tc.in)
		}
	}
	for _, limit := range []string{"turn_limit", "time_limit", "token_limit", "budget_limit"} {
		_, note := desktopRunOutcomeStatus(limit)
		require.Contains(t, note, "the task may be incomplete", limit)
	}
}

// TestDesktopAgentRunsForcedFinaleShowsFailed — ран, остановленный лимитом
// (workflow.go forced finale: run.completed status=turn_limit, отчёт есть,
// инструменты в финале недоступны), не должен читаться как «Завершён»: ни в
// списке, ни в карточке. Ответ агента при этом сохраняется — это и есть
// результат рана (9 ходов работы, а не 0 файлов на диске).
func TestDesktopAgentRunsForcedFinaleShowsFailed(t *testing.T) {
	base := time.Date(2026, 12, 11, 16, 22, 0, 0, time.UTC)
	journal := &desktopTestJournal{events: []observation.Event{
		desktopRunEvent("run.started", "bgtask-limit-run", "alice", "rd", "bgtask-limit", base, map[string]any{"title": "Выгрузка отчёта", "agent_id": "agent-1"}),
		desktopRunEvent("run.completed", "bgtask-limit-run", "alice", "rd", "bgtask-limit", base.Add(9*time.Minute), map[string]any{
			"status": "turn_limit", "turns": 10, "forced_finale": true, "reason": "turn_limit",
		}),
		desktopRunEvent("agent.summary", "bgtask-limit-run", "agent-1", "rd", "bgtask-limit", base.Add(9*time.Minute+time.Second), map[string]any{"answer": "Не успел записать файл — вот код"}),
	}}
	server := newDesktopTestServer(t, newDesktopTestStore(), journal.server(t).URL)

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs")
	require.Equal(t, 200, status, body)
	var list struct {
		AgentRuns []desktopAgentRun `json:"agent_runs"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.AgentRuns, 1)
	require.Equal(t, "failed", list.AgentRuns[0].Status)
	require.Contains(t, list.AgentRuns[0].Error, "turn_limit")

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs/bgtask-limit-run")
	require.Equal(t, 200, status, body)
	var detail desktopAgentRunDetail
	require.NoError(t, json.Unmarshal([]byte(body), &detail))
	require.Equal(t, "failed", detail.Status)
	require.Contains(t, detail.Error, "turn_limit")
	require.Equal(t, "Не успел записать файл — вот код", detail.Answer)
	require.NotEmpty(t, detail.CompletedAt)
}

// TestDesktopAgentRunDetailTraceMerge — слияние трейса карточки: пара
// started+terminal по operation_id даёт одну строку с длительностью и телом,
// незакрытая операция остаётся живой, дельты хода куммулятивны (последняя
// побеждает), reasoning предшествует ответу модели, итог — markdown.
func TestDesktopAgentRunDetailTraceMerge(t *testing.T) {
	base := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	asc := []observation.Event{
		desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, map[string]any{"title": "Слияние операций"}),
		desktopRunEvent("tool.started", "run-x", "alice", "rd", "task-x", base.Add(time.Minute), map[string]any{"tool": "run_command", "operation_id": "op-1"}),
		desktopRunEvent("tool.completed", "run-x", "alice", "rd", "task-x", base.Add(2*time.Minute), map[string]any{"tool": "run_command", "operation_id": "op-1", "output": "tests ok", "exit_code": float64(0)}),
		desktopRunEvent("tool.started", "run-x", "alice", "rd", "task-x", base.Add(3*time.Minute), map[string]any{"tool": "apply_patch", "operation_id": "op-2"}),
		desktopRunEvent("model.text_delta", "run-x", "alice", "rd", "task-x", base.Add(4*time.Minute), map[string]any{"turn": float64(1), "text": "Часть «"}),
		desktopRunEvent("model.text_delta", "run-x", "alice", "rd", "task-x", base.Add(5*time.Minute), map[string]any{"turn": float64(1), "text": "Часть «целиком»"}),
		desktopRunEvent("model.reasoning", "run-x", "alice", "rd", "task-x", base.Add(6*time.Minute), map[string]any{"turn": float64(1), "text": "Думаю над планом"}),
		desktopRunEvent("model.completed", "run-x", "alice", "rd", "task-x", base.Add(7*time.Minute), map[string]any{"turn": float64(1), "total_tokens": float64(321)}),
		desktopRunEvent("agent.summary", "run-x", "agent-1", "rd", "task-x", base.Add(8*time.Minute), map[string]any{"answer": "# Готово\n\nВсё зелёное"}),
		desktopRunEvent("hint.progress", "run-x", "alice", "rd", "task-x", base.Add(9*time.Minute), map[string]any{"text": "прогресс"}),
	}
	// Журнал отдаёт страницы в asc-порядке — как в проде (пагинация карточки).
	entries, _ := desktopRunTrace(asc, asc[0], "run-x", desktopAgentRunTraceLimit)

	var texts []string
	for _, entry := range entries {
		texts = append(texts, entry.Event)
	}
	// run.started добавлен явно; turn.* нет; tool.started op-1 слит с completed.
	require.Equal(t, []string{
		"run.started",
		"tool.completed",
		"tool.running",
		"model.reasoning",
		"model.completed",
		"agent.summary",
		"hint.progress",
	}, texts)

	merged := entries[1]
	require.Equal(t, "run_command", merged.Text)
	require.Equal(t, time.Minute.Milliseconds(), merged.DurationMs)
	require.Equal(t, "tests ok", merged.Detail)
	require.False(t, merged.Running)

	// Незакрытая операция остаётся живой строкой без длительности.
	live := entries[2]
	require.True(t, live.Running)
	require.Equal(t, "apply_patch", live.Text)
	require.Zero(t, live.DurationMs)

	// Reasoning предшествует ответу модели, обе записи — markdown хода 1.
	require.Equal(t, "Думаю над планом", entries[3].Detail)
	require.True(t, entries[3].Markdown)
	require.Equal(t, 1, entries[3].Turn)
	answer := entries[4]
	require.Equal(t, "Часть «целиком»", answer.Detail, "последняя дельта хода побеждает")
	require.True(t, answer.Markdown)
	require.Equal(t, 1, answer.Turn)
	require.Equal(t, 321, answer.Tokens)

	// Итог — markdown, заголовок от тулза у fallback-строки.
	require.True(t, entries[5].Markdown)
	require.Equal(t, "# Готово\n\nВсё зелёное", entries[5].Detail)
	require.Equal(t, "прогресс", entries[6].Text)
}

// TestDesktopRunTraceTailCap — записи вне ходов не спасает и потолок:
// трейс обрезается до лимита (новые сверху списка, старые выпадают), пометка
// урезанности выставлена.
func TestDesktopRunTraceTailCap(t *testing.T) {
	base := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	started := desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil)
	asc := []observation.Event{started}
	for i := 0; i < desktopAgentRunTraceLimit+30; i++ {
		asc = append(asc, desktopRunEvent("hint.progress", "run-x", "alice", "rd", "task-x",
			base.Add(time.Duration(i+1)*time.Second), map[string]any{"text": strconv.Itoa(i)}))
	}

	entries, truncated := desktopRunTrace(asc, started, "run-x", desktopAgentRunTraceLimit)
	require.True(t, truncated)
	require.Len(t, entries, desktopAgentRunTraceLimit)
	// run.started добавлен явно и выживает, самая старая hint-строка выпала:
	// новая (последняя по времени) — последняя в трейсе.
	require.Equal(t, "run.started", entries[0].Event)
	require.Equal(t, strconv.Itoa(len(asc)-2), entries[len(entries)-1].Text)
}

// TestDesktopRunTraceTurnAlignedCut — срез по границе хода: потолок записей
// рвёт ход посередине, окно раздвигается назад до его начала — записи одного
// хода не разрываются между «выпало» и «показано».
func TestDesktopRunTraceTurnAlignedCut(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	started := desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil)
	asc := []observation.Event{started}
	turns := 0
	for turn := 1; len(asc) <= 1220; turn++ {
		// Ход = ответ модели + две tool-пары (3 записи после слияния): срез
		// почти всегда придётся на середину хода.
		at := func(ms int) time.Time {
			return base.Add(time.Duration(turn)*time.Second + time.Duration(ms)*time.Millisecond)
		}
		asc = append(asc,
			desktopRunEvent("model.completed", "run-x", "alice", "rd", "task-x",
				at(0), map[string]any{"turn": float64(turn), "total_tokens": float64(100)}),
			desktopRunEvent("tool.started", "run-x", "alice", "rd", "task-x",
				at(1), map[string]any{"tool": "run_command", "operation_id": "op-" + strconv.Itoa(turn) + "a"}),
			desktopRunEvent("tool.completed", "run-x", "alice", "rd", "task-x",
				at(2), map[string]any{"tool": "run_command", "operation_id": "op-" + strconv.Itoa(turn) + "a", "output": "ok"}),
			desktopRunEvent("tool.started", "run-x", "alice", "rd", "task-x",
				at(3), map[string]any{"tool": "read_file", "operation_id": "op-" + strconv.Itoa(turn) + "b"}),
			desktopRunEvent("tool.completed", "run-x", "alice", "rd", "task-x",
				at(4), map[string]any{"tool": "read_file", "operation_id": "op-" + strconv.Itoa(turn) + "b", "output": "data"}),
		)
		turns = turn
	}

	const limit = 100
	entries, truncated := desktopRunTrace(asc, started, "run-x", limit)
	require.True(t, truncated)
	// run.started закреплён первым, окно шире лимита не более чем на ход.
	require.Equal(t, "run.started", entries[0].Event)
	require.LessOrEqual(t, len(entries), limit+3)
	// Первая запись после запуска открывает ход с начала: её Turn совпадает
	// со следующей записью (тот же ход) и отличается от выпавшего предыдущего.
	first := entries[1]
	require.NotZero(t, first.Turn)
	require.Equal(t, first.Turn, entries[2].Turn)
	// Все записи первого показанного хода дошли (нет обрывка в начале окна):
	// model.completed + обе tool-записи хода.
	turnRows := 0
	for _, entry := range entries[1:] {
		if entry.Turn != first.Turn {
			break
		}
		turnRows++
	}
	require.Equal(t, 3, turnRows, "ход %d должен быть показан целиком", first.Turn)
	// Последний ход — самый свежий.
	require.Equal(t, turns, entries[len(entries)-1].Turn)
}

// TestDesktopRunTraceTurnWindowMidTurn — ход без turn.started (старый журнал
// или ход, у которого маркер потерялся): tool-записи без data.turn не должны
// нумероваться счётчиком от начала окна, иначе один ход получает разные
// метки (model.completed — честный глобальный номер, tools — 1,2,…) и
// секции «Ход N» в карточке чередуются. Tools идут после model.completed
// своего хода, поэтому наследуют его номер; следующий turn.started с
// data.turn продолжает глобальную нумерацию.
func TestDesktopRunTraceTurnWindowMidTurn(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 39, 0, 0, time.UTC)
	started := desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil)
	asc := []observation.Event{
		started,
		desktopRunEvent("model.completed", "run-x", "alice", "rd", "task-x", base.Add(time.Second), map[string]any{"turn": float64(20), "total_tokens": float64(100)}),
		desktopRunEvent("tool.started", "run-x", "alice", "rd", "task-x", base.Add(2*time.Second), map[string]any{"tool": "run_command", "operation_id": "op-1"}),
		desktopRunEvent("tool.completed", "run-x", "alice", "rd", "task-x", base.Add(7*time.Second), map[string]any{"tool": "run_command", "operation_id": "op-1", "output": "ok", "exit_code": float64(0)}),
		desktopRunEvent("turn.started", "run-x", "alice", "rd", "task-x", base.Add(8*time.Second), map[string]any{"turn": float64(21)}),
		desktopRunEvent("model.completed", "run-x", "alice", "rd", "task-x", base.Add(9*time.Second), map[string]any{"turn": float64(21), "total_tokens": float64(110)}),
		desktopRunEvent("tool.started", "run-x", "alice", "rd", "task-x", base.Add(10*time.Second), map[string]any{"tool": "read_file", "operation_id": "op-2"}),
		desktopRunEvent("tool.completed", "run-x", "alice", "rd", "task-x", base.Add(11*time.Second), map[string]any{"tool": "read_file", "operation_id": "op-2", "output": "data"}),
	}

	entries, _ := desktopRunTrace(asc, started, "run-x", desktopAgentRunTraceLimit)

	var turns []int
	for _, entry := range entries {
		turns = append(turns, entry.Turn)
	}
	// Метки монотонны: модель и её tools одного хода — один номер,
	// чередования «глобальный/счётчик» больше нет.
	require.Equal(t, []int{0, 20, 20, 21, 21}, turns)
	require.Equal(t, []string{"run.started", "model.completed", "tool.completed", "model.completed", "tool.completed"},
		[]string{entries[0].Event, entries[1].Event, entries[2].Event, entries[3].Event, entries[4].Event})
	require.Equal(t, "run_command", entries[2].Text)
}

// TestDesktopRunTraceTurnLabelsSync — синхронизация меток: turn.started без
// data.turn (старые журналы) по-прежнему тикает счётчиком, turn.started с
// data.turn пересинхронизирует счётчик на глобальный номер.
func TestDesktopRunTraceTurnLabelsSync(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 39, 0, 0, time.UTC)
	asc := []observation.Event{
		desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil),
		desktopRunEvent("turn.started", "run-x", "alice", "rd", "task-x", base.Add(time.Second), nil),
		desktopRunEvent("model.completed", "run-x", "alice", "rd", "task-x", base.Add(2*time.Second), nil),
		desktopRunEvent("turn.started", "run-x", "alice", "rd", "task-x", base.Add(3*time.Second), map[string]any{"turn": float64(7)}),
		desktopRunEvent("model.completed", "run-x", "alice", "rd", "task-x", base.Add(4*time.Second), map[string]any{"turn": float64(7)}),
		desktopRunEvent("tool.started", "run-x", "alice", "rd", "task-x", base.Add(5*time.Second), map[string]any{"tool": "run_command", "operation_id": "op-1"}),
		desktopRunEvent("tool.completed", "run-x", "alice", "rd", "task-x", base.Add(6*time.Second), map[string]any{"tool": "run_command", "operation_id": "op-1", "output": "ok"}),
	}

	entries, _ := desktopRunTrace(asc, asc[0], "run-x", desktopAgentRunTraceLimit)

	var turns []int
	for _, entry := range entries {
		turns = append(turns, entry.Turn)
	}
	// Без data.turn счётчик даёт 1; data.turn=7 пересинхронизировал,
	// tool-запись наследует 7, а не «2» от счётчика.
	require.Equal(t, []int{0, 1, 7, 7}, turns)
}

// TestDesktopAgentRunTracePreviewImages — превью картинок: ссылки originals из
// data.images (name + mime_type) доходят до записи tool.completed как есть,
// run берётся из контекста события.
func TestDesktopAgentRunTracePreviewImages(t *testing.T) {
	base := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	started := desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil)
	asc := []observation.Event{
		started,
		desktopRunEvent("tool.completed", "run-x", "alice", "rd", "task-x", base.Add(time.Minute), map[string]any{
			"tool": "view_image",
			"images": []any{
				map[string]any{"name": "one.png", "mime_type": "image/png"},
				map[string]any{"name": "two.png", "mime_type": "image/jpeg"},
			},
		}),
	}

	entries, _ := desktopRunTrace(asc, started, "run-x", desktopAgentRunTraceLimit)

	preview := entries[1].Preview
	require.NotNil(t, preview)
	require.Equal(t, "run-x", preview.Run)
	require.Len(t, preview.Images, 2)
	require.Equal(t, "one.png", preview.Images[0].Name)
	require.Equal(t, "image/png", preview.Images[0].MIMEType)
	require.Equal(t, "two.png", preview.Images[1].Name)
	require.Equal(t, "image/jpeg", preview.Images[1].MIMEType)
}

// TestDesktopAgentRunTracePreviewArguments — превью фрагмента файла: аргументы
// вызова view_image (сырая JSON-строка, как в журнале) доходят в записи,
// остаются валидным JSON, tool берётся из события.
func TestDesktopAgentRunTracePreviewArguments(t *testing.T) {
	base := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	started := desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil)
	asc := []observation.Event{
		started,
		desktopRunEvent("tool.completed", "run-x", "alice", "rd", "task-x", base.Add(time.Minute), map[string]any{
			"tool":      "view_image",
			"arguments": `{"path":"shots/one.png"}`,
		}),
	}

	entries, _ := desktopRunTrace(asc, started, "run-x", desktopAgentRunTraceLimit)

	preview := entries[1].Preview
	require.NotNil(t, preview)
	require.Equal(t, "view_image", preview.Tool)
	require.NotEmpty(t, preview.Arguments)
	var arguments map[string]any
	require.NoError(t, json.Unmarshal([]byte(preview.Arguments), &arguments), "превью — валидный JSON: %s", preview.Arguments)
	require.Equal(t, "shots/one.png", arguments["path"])
}

// TestDesktopAgentRunTracePreviewArgumentsClip — защита размера ответа:
// content write_file длиннее лимита усекается до desktopAgentRunTraceDetailLimit
// рун (кириллица — по границе руны, не байта), а превью остаётся валидным JSON
// и не теряет остальные поля. Проверка через json.Unmarshal в map, а не
// строковый contains: contains не поймал бы ни невалидный JSON, ни перерост.
func TestDesktopAgentRunTracePreviewArgumentsClip(t *testing.T) {
	base := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	started := desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil)
	long := strings.Repeat("а", desktopAgentRunTraceDetailLimit+100)
	asc := []observation.Event{
		started,
		desktopRunEvent("tool.completed", "run-x", "alice", "rd", "task-x", base.Add(time.Minute), map[string]any{
			"tool":      "write_file",
			"arguments": map[string]any{"path": "big.txt", "content": long},
		}),
	}

	entries, _ := desktopRunTrace(asc, started, "run-x", desktopAgentRunTraceLimit)

	preview := entries[1].Preview
	require.NotNil(t, preview)
	var arguments map[string]any
	require.NoError(t, json.Unmarshal([]byte(preview.Arguments), &arguments), "превью — валидный JSON: %s", preview.Arguments)
	content, ok := arguments["content"].(string)
	require.True(t, ok, "content остаётся строкой")
	require.LessOrEqual(t, utf8.RuneCountInString(content), desktopAgentRunTraceDetailLimit,
		"content усечён до лимита рун: %d", utf8.RuneCountInString(content))
	require.Equal(t, "big.txt", arguments["path"], "прочие поля аргументов не тронуты")
}

// TestDesktopAgentRunTracePreviewNilForModel — превью только у tool-записей:
// запись model.completed остаётся без preview (nil → omitempty убирает поле
// из ответа), даже когда у события есть tool-поля.
func TestDesktopAgentRunTracePreviewNilForModel(t *testing.T) {
	base := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	started := desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil)
	asc := []observation.Event{
		started,
		desktopRunEvent("model.completed", "run-x", "alice", "rd", "task-x", base.Add(time.Minute),
			map[string]any{"turn": float64(1), "total_tokens": float64(10)}),
	}

	entries, _ := desktopRunTrace(asc, started, "run-x", desktopAgentRunTraceLimit)

	require.Len(t, entries, 2)
	require.Nil(t, entries[1].Preview)
}

// TestDesktopAgentRunTracePreviewRunning — незакрытая операция: живая запись
// tool.running тоже несёт превью, чтобы карточка показывала картинки и
// фрагменты файлов уже во время вызова, а не только после завершения.
func TestDesktopAgentRunTracePreviewRunning(t *testing.T) {
	base := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	started := desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil)
	asc := []observation.Event{
		started,
		desktopRunEvent("tool.started", "run-x", "alice", "rd", "task-x", base.Add(time.Minute), map[string]any{
			"tool":         "write_file",
			"operation_id": "op-1",
			"arguments":    map[string]any{"path": "a.txt", "new_string": "привет"},
		}),
	}

	entries, _ := desktopRunTrace(asc, started, "run-x", desktopAgentRunTraceLimit)

	require.Len(t, entries, 2)
	live := entries[1]
	require.True(t, live.Running)
	preview := live.Preview
	require.NotNil(t, preview)
	require.Equal(t, "run-x", preview.Run)
	require.Equal(t, "write_file", preview.Tool)
	var arguments map[string]any
	require.NoError(t, json.Unmarshal([]byte(preview.Arguments), &arguments), "превью — валидный JSON: %s", preview.Arguments)
	require.Equal(t, "привет", arguments["new_string"])
}

// TestDesktopAgentRunTraceOperationIDCompleted — operation_id завершённой
// tool-операции уходит в запись трейса: по нему панель консоли запрашивает
// живой вывод run_command (GET /v1/agent/console/{operationID}).
func TestDesktopAgentRunTraceOperationIDCompleted(t *testing.T) {
	base := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	started := desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil)
	asc := []observation.Event{
		started,
		desktopRunEvent("tool.completed", "run-x", "alice", "rd", "task-x", base.Add(time.Minute), map[string]any{
			"tool":         "run_command",
			"operation_id": "op-42",
			"output":       "tests ok",
			"exit_code":    float64(0),
		}),
	}

	entries, _ := desktopRunTrace(asc, started, "run-x", desktopAgentRunTraceLimit)

	require.Len(t, entries, 2)
	require.Equal(t, "op-42", entries[1].OperationID)
}

// TestDesktopAgentRunTraceOperationIDRunning — живая запись tool.running тоже
// несёт operation_id: клиент подключается к потоку консоли уже во время
// вызова, а не только после завершения.
func TestDesktopAgentRunTraceOperationIDRunning(t *testing.T) {
	base := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	started := desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil)
	asc := []observation.Event{
		started,
		desktopRunEvent("tool.started", "run-x", "alice", "rd", "task-x", base.Add(time.Minute), map[string]any{
			"tool":         "run_command",
			"operation_id": "op-42",
		}),
	}

	entries, _ := desktopRunTrace(asc, started, "run-x", desktopAgentRunTraceLimit)

	require.Len(t, entries, 2)
	require.True(t, entries[1].Running)
	require.Equal(t, "op-42", entries[1].OperationID)
}

// TestDesktopAgentRunTraceOperationIDEmptyForModel — operation_id заполняется
// только в tool-ветках: запись model.completed остаётся без него, даже если
// поле случайно попало в data события (omitempty убирает его из ответа).
func TestDesktopAgentRunTraceOperationIDEmptyForModel(t *testing.T) {
	base := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	started := desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil)
	asc := []observation.Event{
		started,
		desktopRunEvent("model.completed", "run-x", "alice", "rd", "task-x", base.Add(time.Minute),
			map[string]any{"turn": float64(1), "total_tokens": float64(10), "operation_id": "op-42"}),
	}

	entries, _ := desktopRunTrace(asc, started, "run-x", desktopAgentRunTraceLimit)

	require.Len(t, entries, 2)
	require.Empty(t, entries[1].OperationID)
}

// desktopTurnJournal — журнал рана с turn.started+model.completed на каждый
// ход (turnsTotal ходов) и терминальным завершением.
func desktopTurnJournal(base time.Time, runID string, turnsTotal int) *desktopTestJournal {
	events := []observation.Event{
		desktopRunEvent("run.started", runID, "alice", "rd", "task-x", base, map[string]any{"title": "Длинный ран"}),
	}
	for turn := 1; turn <= turnsTotal; turn++ {
		at := base.Add(time.Duration(turn) * time.Second)
		events = append(events,
			desktopRunEvent("turn.started", runID, "alice", "rd", "task-x", at, map[string]any{"turn": float64(turn)}),
			desktopRunEvent("model.completed", runID, "alice", "rd", "task-x", at.Add(time.Millisecond),
				map[string]any{"turn": float64(turn), "total_tokens": float64(100 + turn), "text": "ответ хода " + strconv.Itoa(turn)}),
		)
	}
	events = append(events, desktopRunEvent("run.completed", runID, "alice", "rd", "task-x",
		base.Add(time.Duration(turnsTotal+1)*time.Second), nil))
	return &desktopTestJournal{events: events}
}

// TestDesktopAgentRunDetailFullJournal — журнал читается целиком (несколько
// asc-страниц): на ране длиннее прежнего хвостового окна карточка всё равно
// показывает ходы с первого, и пометка урезанности не выставляется.
func TestDesktopAgentRunDetailFullJournal(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	const turnsTotal = 600 // 1201 событие: три asc-страницы по 500
	journal := desktopTurnJournal(base, "run-long", turnsTotal)
	server := newDesktopTestServer(t, newDesktopTestStore(), journal.server(t).URL)

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs/run-long")
	require.Equal(t, 200, status, body)

	var detail desktopAgentRunDetail
	require.NoError(t, json.Unmarshal([]byte(body), &detail))
	require.Equal(t, "completed", detail.Status)
	require.False(t, detail.TraceTruncated)
	// run.started + по одной записи на ход: полный трейс, ходы с первого.
	require.Len(t, detail.Trace, turnsTotal+1)
	require.Equal(t, "run.started", detail.Trace[0].Event)
	require.Equal(t, 1, detail.Trace[1].Turn)
	require.Equal(t, turnsTotal, detail.Trace[len(detail.Trace)-1].Turn)
}

// TestDesktopAgentRunDetailTraceCeilingTruncated — потолок сырых событий
// длинного рана: трейс урезан по границе хода, пометка trace_truncated
// доходит до карточки, последние ходы на месте.
func TestDesktopAgentRunDetailTraceCeilingTruncated(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	const turnsTotal = 3000 // 6001 событие > desktopAgentRunTraceEventsLimit
	journal := desktopTurnJournal(base, "run-huge", turnsTotal)
	server := newDesktopTestServer(t, newDesktopTestStore(), journal.server(t).URL)

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs/run-huge")
	require.Equal(t, 200, status, body)

	var detail desktopAgentRunDetail
	require.NoError(t, json.Unmarshal([]byte(body), &detail))
	require.True(t, detail.TraceTruncated)
	// Окно начинается с целого хода (не с середины) и несёт свежий конец.
	require.Len(t, detail.Trace, desktopAgentRunTraceLimit)
	require.Equal(t, "run.started", detail.Trace[0].Event)
	first := detail.Trace[1]
	require.NotZero(t, first.Turn)
	require.Greater(t, first.Turn, 1, "старые ходы выпали")
	require.Equal(t, first.Turn+1, detail.Trace[2].Turn, "нумерация ходов подряд, без разрывов")
	require.Less(t, detail.Trace[len(detail.Trace)-1].Turn, turnsTotal, "хвост журнала тоже не доехал")
}

// TestDesktopRunTitleOfFallsBackToTaskAndRun — заголовок карточки без
// data.title: задача, затем run_id.
func TestDesktopRunTitleOfFallsBackToTaskAndRun(t *testing.T) {
	base := time.Date(2026, 12, 11, 16, 0, 0, 0, time.UTC)
	ev := desktopRunEvent("run.started", "run-x", "alice", "rd", "task-x", base, nil)
	require.Equal(t, "task-x", desktopRunTitleOf(ev))

	ev.Context.Task = ""
	require.Equal(t, "run-x", desktopRunTitleOf(ev))

	ev.Data = map[string]any{"title": "Именованный ран"}
	require.Equal(t, "Именованный ран", desktopRunTitleOf(ev))
}

// TestDesktopAgentRunActivity — Activity UI карточки рана (§4.3, §12):
// события Unified Activity Protocol в порядке журнала со сквозным sequence,
// снапшот свёрнут из тех же событий, чужой ран — 404.
func TestDesktopAgentRunActivity(t *testing.T) {
	base := time.Date(2026, 12, 11, 16, 22, 0, 0, time.UTC)
	journal := desktopAgentRunsJournal(base)
	store := newDesktopTestStore()
	server := newDesktopTestServer(t, store, journal.server(t).URL)

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs/bgtask-1-run/activity")
	require.Equal(t, 200, status, body)

	var payload desktopAgentRunActivity
	require.NoError(t, json.Unmarshal([]byte(body), &payload))

	require.Equal(t, "bgtask-1-run", payload.Snapshot.RunID)
	require.Equal(t, "completed", payload.Snapshot.Status)
	require.NotEmpty(t, payload.Events)
	require.Equal(t, "run.started", payload.Events[0].Type)
	// Агрегаты §7–§8 приходят тем же ответом: здоровье свёрнуто из событий.
	require.Equal(t, "bgtask-1-run", payload.Focus.RunID)
	require.Equal(t, "completed", payload.Health.Status)
	// Граф исполнения (§6): корень запуска есть, завершение проставлено.
	require.Equal(t, "bgtask-1-run", payload.Graph.RunID)
	for i, event := range payload.Events {
		require.Equal(t, i+1, event.Sequence, "сквозной sequence без пропусков")
		require.Equal(t, "bgtask-1-run", event.RunID)
	}
	// Снапшот §4.3 восстановлен из журнала: запуск и завершение видны,
	// а без плана процент не выдумывается.
	require.NotNil(t, payload.Snapshot.StartedAt)
	require.NotNil(t, payload.Snapshot.UpdatedAt)
	require.Nil(t, payload.Snapshot.Progress.Percentage, "процент только при известном плане §4.3")
	require.Empty(t, payload.Snapshot.PendingHumanActions)

	// Чужой и неизвестный раны — 404 без раскрытия содержимого.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs/bgtask-foreign-run/activity")
	require.Equal(t, 404, status, body)
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs/bgtask-missing-run/activity")
	require.Equal(t, 404, status, body)
}

// TestDesktopAgentRunActivityWithoutJournal — без настроенного журнала ран
// неизвестен: 404, а не пустая карточка с выдуманным состоянием.
func TestDesktopAgentRunActivityWithoutJournal(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopTestServer(t, store, "")
	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs/bgtask-1-run/activity")
	require.Equal(t, 404, status, body)
}

func TestDesktopAgentRunsAndDetailPendingApprovalBlocked(t *testing.T) {
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	journal := &desktopTestJournal{events: []observation.Event{
		// Работающий ран с локальным подтверждением (req-<runID>-...).
		desktopRunEvent("run.started", "bgtask-ccc-run", "alice", "rd", "bgtask-ccc", base, map[string]any{"title": "Разбор инструментов", "agent_id": "agent-1", "task_id": "bgtask-ccc"}),
		// Работающий ран без запросов.
		desktopRunEvent("run.started", "bgtask-free-run", "alice", "rd", "bgtask-free", base.Add(time.Minute), map[string]any{"title": "Свободный запуск", "agent_id": "agent-1", "task_id": "bgtask-free"}),
		// Префикс без дефиса: req-bgtask-cc-run-turn-01 не должен матчить bgtask-ccc-run.
		desktopRunEvent("run.started", "bgtask-prefix-run", "alice", "rd", "bgtask-prefix", base.Add(2*time.Minute), map[string]any{"title": "Проверка префикса", "agent_id": "agent-1", "task_id": "bgtask-prefix"}),
		// Завершённый ран с висячей карточкой не откатывается в blocked.
		desktopRunEvent("run.started", "bgtask-done-run", "alice", "rd", "bgtask-done", base.Add(3*time.Minute), map[string]any{"title": "Готовый запуск", "agent_id": "agent-1", "task_id": "bgtask-done"}),
		desktopRunEvent("run.completed", "bgtask-done-run", "alice", "rd", "bgtask-done", base.Add(4*time.Minute), map[string]any{"turns": 1}),
		// Ран с уже закрытым запросом.
		desktopRunEvent("run.started", "bgtask-ans-run", "alice", "rd", "bgtask-ans", base.Add(5*time.Minute), map[string]any{"title": "После ответа", "agent_id": "agent-1", "task_id": "bgtask-ans"}),
	}}
	store := newDesktopTestStore()
	store.human["hreq-ccc-old"] = workspace.HumanRequest{
		ID: "hreq-ccc-old", RunID: "req-bgtask-ccc-run-turn-01-call_old",
		Question: "Старый вопрос", Status: workspace.HumanStatusPending,
		ResolvedUser: "alice", CreatedAt: base.Add(time.Minute),
	}
	store.human["hreq-ccc"] = workspace.HumanRequest{
		ID: "hreq-ccc", RunID: "req-bgtask-ccc-run-turn-02-call_e9a8",
		Question: "Разрешить локальный инструмент «shell» на вашей машине?",
		Status:   workspace.HumanStatusPending, ResolvedUser: "alice",
		CreatedAt: base.Add(2 * time.Minute),
	}
	// Чужой пользователь — игнорируется.
	store.human["hreq-bob"] = workspace.HumanRequest{
		ID: "hreq-bob", RunID: "req-bgtask-free-run-turn-01-call_bob",
		Question: "Чужое подтверждение", Status: workspace.HumanStatusPending,
		ResolvedUser: "bob", CreatedAt: base.Add(3 * time.Minute),
	}
	// Префикс без дефиса — не совпадает с bgtask-prefix-run, но и короткий
	// req-bgtask-cc-run не должен совпадать с bgtask-ccc-run.
	store.human["hreq-short-prefix"] = workspace.HumanRequest{
		ID: "hreq-short-prefix", RunID: "req-bgtask-cc-run-turn-01-call_1",
		Question: "Ложный префикс", Status: workspace.HumanStatusPending,
		ResolvedUser: "alice", CreatedAt: base.Add(10 * time.Minute),
	}
	// Запрос с общим префиксом без разделителя-дефиса (req-bgtask-prefix-run_extra)
	// не должен матчить bgtask-prefix-run.
	store.human["hreq-prefix-nodash"] = workspace.HumanRequest{
		ID: "hreq-prefix-nodash", RunID: "req-bgtask-prefix-run_extra-turn-01",
		Question: "Ложный префикс без дефиса", Status: workspace.HumanStatusPending,
		ResolvedUser: "alice", CreatedAt: base.Add(10 * time.Minute),
	}
	store.human["hreq-done"] = workspace.HumanRequest{
		ID: "hreq-done", RunID: "bgtask-done-run",
		Question: "Поздний вопрос", Status: workspace.HumanStatusPending,
		ResolvedUser: "alice", CreatedAt: base.Add(11 * time.Minute),
	}
	store.human["hreq-ans"] = workspace.HumanRequest{
		ID: "hreq-ans", RunID: "req-bgtask-ans-run-turn-01-call_1",
		Question: "Уже закрыто", Status: workspace.HumanStatusAnswered,
		ResolvedUser: "alice", CreatedAt: base.Add(12 * time.Minute),
	}

	server := newDesktopTestServer(t, store, journal.server(t).URL)

	// Список запусков.
	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs")
	require.Equal(t, 200, status, body)
	var list struct {
		AgentRuns []desktopAgentRun `json:"agent_runs"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	byRun := map[string]desktopAgentRun{}
	for _, run := range list.AgentRuns {
		byRun[run.RunID] = run
	}
	require.Len(t, byRun, 5)
	require.Equal(t, "blocked", byRun["bgtask-ccc-run"].Status)
	require.Equal(t, "Разрешить локальный инструмент «shell» на вашей машине?", byRun["bgtask-ccc-run"].Error)
	require.Equal(t, "running", byRun["bgtask-free-run"].Status)
	require.Empty(t, byRun["bgtask-free-run"].Error)
	require.Equal(t, "running", byRun["bgtask-prefix-run"].Status)
	require.Empty(t, byRun["bgtask-prefix-run"].Error)
	require.Equal(t, "completed", byRun["bgtask-done-run"].Status)
	require.Empty(t, byRun["bgtask-done-run"].Error)
	require.Equal(t, "running", byRun["bgtask-ans-run"].Status)

	// Детальная карточка заблокированного рана.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs/bgtask-ccc-run")
	require.Equal(t, 200, status, body)
	var detail desktopAgentRunDetail
	require.NoError(t, json.Unmarshal([]byte(body), &detail))
	require.Equal(t, "blocked", detail.Status)
	require.Equal(t, "Разрешить локальный инструмент «shell» на вашей машине?", detail.Error)

	// Детальная карточка свободного рана остаётся running.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/agent-runs/bgtask-free-run")
	require.Equal(t, 200, status, body)
	detail = desktopAgentRunDetail{}
	require.NoError(t, json.Unmarshal([]byte(body), &detail))
	require.Equal(t, "running", detail.Status)
	require.Empty(t, detail.Error)

	// Дедупликация при дублирующихся owners и изоляция чужих ResolvedUser.
	indexed := server.api.desktopPendingApprovalsForOwners(context.Background(), []string{"alice", "alice", ""})
	hreq, ok := desktopPendingApprovalForRun(indexed, "bgtask-ccc-run")
	require.True(t, ok)
	require.Equal(t, "hreq-ccc", hreq.ID)
	_, ok = desktopPendingApprovalForRun(indexed, "bgtask-free-run")
	require.False(t, ok)
	_, ok = desktopPendingApprovalForRun(indexed, "bgtask-prefix-run")
	require.False(t, ok)

	// Запрос чужого владельца подхватывается только если он передан в owners.
	withBob := server.api.desktopPendingApprovalsForOwners(context.Background(), []string{"alice", "bob"})
	bobReq, ok := desktopPendingApprovalForRun(withBob, "bgtask-free-run")
	require.True(t, ok)
	require.Equal(t, "hreq-bob", bobReq.ID)
}
