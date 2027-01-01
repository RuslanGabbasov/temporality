package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

// scriptedTurnCall replays canned completions and records every request so
// the test can assert what the loop advertised and what it fed back.
func scriptedTurnCall(responses ...llm.Completion) (conversationTurnModelCall, *[]kernelagent.ModelRequest) {
	requests := &[]kernelagent.ModelRequest{}
	i := 0
	return func(_ context.Context, request kernelagent.ModelRequest) (llm.Completion, error) {
		var completion llm.Completion
		if i < len(responses) {
			completion = responses[i]
		}
		i++
		*requests = append(*requests, request)
		return completion, nil
	}, requests
}

func toolCallRound(id, name string, args map[string]any) llm.Completion {
	return llm.Completion{ToolCalls: []llm.ToolCall{{ID: id, Name: name, Args: args}}}
}

// Repair rounds (incident 2026-12-05): a round where EVERY tool call failed
// (empty/malformed arguments, missing required fields) must not eat the
// round budget — the model packs the arguments and retries. The incident
// that made this rule: start_background_task went out with empty arguments
// and the spent budget left no room to retry, so the requested work never
// launched.
func TestToolErrorRoundEarnsRepair(t *testing.T) {
	deps := directToolDeps{
		knowledgeSearch: func(_ context.Context, query string) (string, error) {
			return "нашли: " + query, nil
		},
	}
	tools := buildDirectTools(deps)
	limits := directToolLimits{phase: time.Minute, timeout: time.Second, rounds: 1}
	// Round 0 goes out with empty arguments (the packaging error); the free
	// repair retries with complete ones; then the final answer.
	call, requests := scriptedTurnCall(
		toolCallRound("c1", "knowledge_search", nil),
		toolCallRound("c2", "knowledge_search", map[string]any{"query": "смета"}),
		llm.Completion{Content: "Смета найдена."},
	)
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, tools, limits, "")
	require.NoError(t, err)
	require.Equal(t, "Смета найдена.", answer)
	require.Len(t, *requests, 3)
	require.NotNil(t, (*requests)[1].Tools, "the repair round must still advertise the tool schema")
	require.Nil(t, (*requests)[2].Tools, "the budgeted round was spent — the last round answers without tools")
	require.Equal(t, directToolBudgetNudge, (*requests)[2].Messages[len((*requests)[2].Messages)-1].Content)
}

// The repair gift is bounded: a permanently broken tool must not spin the
// loop — two free repairs, then the budget is spent like any other round.
func TestToolRepairRoundsAreCapped(t *testing.T) {
	deps := directToolDeps{
		knowledgeSearch: func(_ context.Context, query string) (string, error) {
			return "нашли: " + query, nil
		},
	}
	tools := buildDirectTools(deps)
	limits := directToolLimits{phase: time.Minute, timeout: time.Second, rounds: 1}
	call, requests := scriptedTurnCall(
		toolCallRound("c1", "knowledge_search", nil),
		toolCallRound("c2", "knowledge_search", nil),
		toolCallRound("c3", "knowledge_search", nil),
		llm.Completion{Content: "Не смог разобраться — честно говорю."},
	)
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, tools, limits, "")
	require.NoError(t, err)
	require.Equal(t, "Не смог разобраться — честно говорю.", answer)
	require.Len(t, *requests, 4, "two free repairs, then the budget is spent")
	require.Nil(t, (*requests)[3].Tools)
}

// Three strikes end the tool spiral early (incident 2026-12-05: a
// degenerate model streamed garbage through attempt after attempt): the
// third consecutive all-error round forces the final answer round
// immediately — the remaining budget is NOT spent on more garbage.
func TestToolSpiralForcesFinalAnswerEarly(t *testing.T) {
	deps := directToolDeps{
		knowledgeSearch: func(_ context.Context, query string) (string, error) {
			return "нашли: " + query, nil
		},
	}
	tools := buildDirectTools(deps)
	limits := directToolLimits{phase: time.Minute, timeout: time.Second, rounds: 5}
	call, requests := scriptedTurnCall(
		toolCallRound("c1", "knowledge_search", nil),
		toolCallRound("c2", "knowledge_search", nil),
		toolCallRound("c3", "knowledge_search", nil),
		llm.Completion{Content: "Не смог запустить — честно говорю."},
	)
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, tools, limits, "")
	require.NoError(t, err)
	require.Equal(t, "Не смог запустить — честно говорю.", answer)
	require.Len(t, *requests, 4, "two repairs + one strike — then the final answer, the other budget rounds never run")
	require.Nil(t, (*requests)[3].Tools, "the spiral cut ends tools; the model answers from what it has")
	require.Equal(t, directToolBudgetNudge, (*requests)[3].Messages[len((*requests)[3].Messages)-1].Content)
}

func TestDirectToolsLoopAnswersFromToolResult(t *testing.T) {
	deps := directToolDeps{
		workspaceSearch: func(_ context.Context, pattern, glob string) (string, error) {
			require.Equal(t, "IUserBase", pattern)
			require.Equal(t, "*.ts", glob)
			return "src/services/user.ts:42: class Employee implements IUserBase", nil
		},
		taskStatus: func(context.Context) (string, error) { return "no tasks in this conversation yet", nil },
	}
	tools := buildDirectTools(deps)
	require.Len(t, tools, 2, "workspace + task tools only: no knowledge dep wired")

	// Round 1: the model asks for a workspace search; round 2 answers from
	// the tool result.
	call, requests := scriptedTurnCall(
		toolCallRound("call-1", "workspace_search", map[string]any{"pattern": "IUserBase", "glob": "*.ts"}),
		llm.Completion{Content: "Ищите в src/services/user.ts:42."},
	)
	request := kernelagent.ModelRequest{Messages: []llm.Message{{Role: "user", Content: "где IUserBase?"}}}
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, request, tools, lightweightToolLimits, "")
	require.NoError(t, err)
	require.Equal(t, "Ищите в src/services/user.ts:42.", answer)

	require.Len(t, *requests, 2)
	first, second := (*requests)[0], (*requests)[1]
	require.Len(t, first.Tools, 2, "tool schema advertised on the first round")
	// The transcript the second round sees: assistant tool call + the tool
	// result keyed by the call ID.
	require.Len(t, second.Messages, 3)
	require.Equal(t, "assistant", second.Messages[1].Role)
	require.Len(t, second.Messages[1].ToolCalls, 1)
	require.Equal(t, "tool", second.Messages[2].Role)
	require.Equal(t, "call-1", second.Messages[2].ToolCallID)
	require.Contains(t, second.Messages[2].Content, "src/services/user.ts:42")
}

func TestDirectToolsRoundCapForcesFinalAnswer(t *testing.T) {
	deps := directToolDeps{
		knowledgeSearch: func(context.Context, string) (string, error) { return "- [k1] правило", nil },
	}
	tools := buildDirectTools(deps)
	// Both tool rounds ask for more knowledge; the cap then demands a final
	// answer without tools, with the budget nudge in the transcript.
	call, requests := scriptedTurnCall(
		toolCallRound("c1", "knowledge_search", map[string]any{"query": "а"}),
		toolCallRound("c2", "knowledge_search", map[string]any{"query": "б"}),
		llm.Completion{Content: "Финальный ответ по собранному."},
	)
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, tools, lightweightToolLimits, "")
	require.NoError(t, err)
	require.Equal(t, "Финальный ответ по собранному.", answer)
	final := (*requests)[2]
	require.Nil(t, final.Tools, "the final round must not advertise the schema again")
	require.Equal(t, directToolBudgetNudge, final.Messages[len(final.Messages)-1].Content)
}

// TestDirectToolsBudgetNudge: the budget nudge closes the tool phase with a
// demand to answer from what was gathered. The DISPATCH_TASK marker and its
// reminder are retired (docs/conversational-runtime-refactoring.md §12.5) —
// launching work lives in start_background_task, not in marker lines.
func TestDirectToolsBudgetNudge(t *testing.T) {
	deps := directToolDeps{
		taskStatus: func(context.Context) (string, error) { return "no tasks", nil },
	}
	tools := buildDirectTools(deps)
	run := func(reminder string) llm.Message {
		call, requests := scriptedTurnCall(
			toolCallRound("c1", "task_status", nil),
			toolCallRound("c2", "task_status", nil),
			llm.Completion{Content: "Готово."},
		)
		_, err := resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, tools, lightweightToolLimits, reminder)
		require.NoError(t, err)
		final := (*requests)[2]
		return final.Messages[len(final.Messages)-1]
	}
	plain := run("")
	require.Equal(t, "user", plain.Role)
	require.Equal(t, directToolBudgetNudge, plain.Content)
	require.NotContains(t, plain.Content, "DISPATCH_TASK")

	withSuffix := run(". Ответь по-русски.")
	require.Equal(t, directToolBudgetNudge+". Ответь по-русски.", withSuffix.Content)
}

// TestAssistantLimitsFinishLookupThenWrite: ассистентская цепочка
// lookup→lookup→write (my_day → find_slot → create_meeting) требует три
// тул-раунда — лёгкий лимит в два раунда резал её ровно перед записью
// («посмотрела расписание, но забронировать не успела», 2026-12-04).
// Ассистентский бюджет доводит цепочку до записи и отвечает после неё.
func TestAssistantLimitsFinishLookupThenWrite(t *testing.T) {
	tools := []directTool{
		{def: llm.ToolDef{Name: "my_day"}, run: func(context.Context, map[string]any) (string, error) {
			return "свободно после обеда", nil
		}},
		{def: llm.ToolDef{Name: "find_slot"}, run: func(context.Context, map[string]any) (string, error) { return "слот 14:00", nil }},
		{def: llm.ToolDef{Name: "create_meeting"}, run: func(context.Context, map[string]any) (string, error) { return "встреча создана", nil }},
	}
	script := []llm.Completion{
		toolCallRound("c1", "my_day", nil),
		toolCallRound("c2", "find_slot", nil),
		toolCallRound("c3", "create_meeting", nil),
		llm.Completion{Content: "Забронировал 14:00."},
	}

	call, requests := scriptedTurnCall(script...)
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, tools, assistantToolLimits, "")
	require.NoError(t, err)
	require.Equal(t, "Забронировал 14:00.", answer)
	require.Len(t, *requests, 4)
	require.NotNil(t, (*requests)[3].Tools, "the write round answers with the schema still on")

	// Тот же flow на лёгком бюджете: запись не доезжает — финальный раунд
	// без тулов и с нуджем вместо третьего вызова.
	call, requests = scriptedTurnCall(script...)
	_, err = resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, tools, lightweightToolLimits, "")
	require.NoError(t, err)
	require.Len(t, *requests, 3)
	capped := (*requests)[2]
	require.Nil(t, capped.Tools, "the lightweight cap forces the final round before the write")
	require.Equal(t, directToolBudgetNudge, capped.Messages[len(capped.Messages)-1].Content)
}

func TestAssistantToolPromptLineCompletesInTurn(t *testing.T) {
	tools := buildConversationAssistantTools(nil, &workspace.Store{}, workspace.Conversation{ID: "c1", OwnerID: "u1"}, "", workspace.ConversationMessage{}, nil, nil)
	line := assistantToolPromptLine(tools)
	require.Contains(t, line, "start_background_task")
	require.Contains(t, line, "add_run_instruction")
	require.Contains(t, line, "IN THIS TURN", "the line must counter the halfway stop: «бронь — следующим ходом»")
	require.NotContains(t, line, "create_meeting", "no direct writes are announced to the model (§5.2)")
	require.NotContains(t, line, "notify_human")
	require.NotContains(t, line, "read-only", "the Task Runtime entries are real actions")
}

// Инцидент 2026-12-05: ход упирался в бюджет и финальный раунд честно
// отвечал «Инструментальный бюджет исчерпан — запустить фоновую задачу не
// могу» — поручение оставалось незапускаемым, из раза в раз. Гарантия:
// последний раунд хода сохраняет семейство запуска (start/amend) ровно
// одной попыткой — исчерпание бюджета отнимает лукапы, но не последний
// шанс запустить работу.
func TestFinalRoundStillLaunchesTheTask(t *testing.T) {
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "alice"}
	origin := workspace.ConversationMessage{ID: "msg-1", ConversationID: "conv-1", SenderType: "human", SenderID: "alice"}
	stub := &stubLaunchStarter{}
	tools := []directTool{buildAssistantStartBackgroundTaskTool(stub, conversation, origin)}
	tools = append(tools, buildDirectTools(directToolDeps{
		taskStatus: func(context.Context) (string, error) { return "нет задач", nil },
	})...)
	limits := directToolLimits{phase: time.Minute, timeout: time.Second, rounds: 1}
	call, requests := scriptedTurnCall(
		toolCallRound("c1", "task_status", nil), // единственный бюджетный раунд — лукап
		toolCallRound("c2", "start_background_task", map[string]any{"title": "Отчёт", "objective": "Собрать отчёт"}),
		llm.Completion{Content: "Запустил задачу t-1."},
	)
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, tools, limits, "")
	require.NoError(t, err)
	require.Equal(t, "Запустил задачу t-1.", answer)
	require.Len(t, *requests, 3)
	require.Equal(t, "Отчёт", stub.gotRequest.Title, "the launch reached the launcher from the final round")
	names := []string{}
	for _, def := range (*requests)[1].Tools {
		names = append(names, def.Name)
	}
	require.Equal(t, []string{"start_background_task"}, names, "the final launch round advertises ONLY the launch family")
	require.Nil(t, (*requests)[2].Tools, "after the launch attempt — one clean answer round")
	require.Contains(t, (*requests)[1].Messages[len((*requests)[1].Messages)-1].Content, "LAST chance")
	require.NotContains(t, (*requests)[2].Messages[len((*requests)[2].Messages)-1].Content, "suggest sending a task", "the closing nudge reports the launch, it does not send the user packing")
}

// Инцидент 2026-12-05: модель упорно не стартовала фоновую задачу с
// первого хода — поручение проговаривали по 2–3 реплики («приступаю»,
// «начать?"). Контракт директивы: поручение = заказ, запуск в этом же
// ходе, без подтверждений и без обещаний вместо вызова. Пины держат эти
// фразы — их исчезновение возвращает инцидент.
func TestAssistantDirectiveDrivesFirstTurnLaunch(t *testing.T) {
	require.Contains(t, conversationAssistantDirective, "already the ORDER to start")
	require.Contains(t, conversationAssistantDirective, "START NOW in this turn")
	require.Contains(t, conversationAssistantDirective, "WITHOUT the tool call is a failure of this turn")
	require.Contains(t, conversationAssistantDirective, "must never have to repeat")
	require.Contains(t, conversationAssistantDirective, "never answer with «начать?»")
	line := assistantToolPromptLine([]directTool{{def: llm.ToolDef{Name: "start_background_task"}}})
	require.Contains(t, line, "An assignment never needs confirmation")
}

func TestDirectToolsUnknownToolAndUnparsedArgs(t *testing.T) {
	deps := directToolDeps{
		taskStatus: func(context.Context) (string, error) { return "ok", nil },
	}
	tools := buildDirectTools(deps)
	call, requests := scriptedTurnCall(
		llm.Completion{ToolCalls: []llm.ToolCall{
			{ID: "c1", Name: "teleport"},
			{ID: "c2", Name: "task_status", ArgsError: "bad json"},
		}},
		llm.Completion{Content: "готово"},
	)
	request := kernelagent.ModelRequest{Messages: []llm.Message{{Role: "user", Content: "вопрос"}}}
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, request, tools, lightweightToolLimits, "")
	require.NoError(t, err)
	require.Equal(t, "готово", answer)
	second := (*requests)[1]
	require.Contains(t, second.Messages[2].Content, "unknown tool teleport")
	require.Contains(t, second.Messages[3].Content, "arguments did not parse")
}

func TestDirectToolsWithoutToolsDegradesToPlainTurn(t *testing.T) {
	// The plain path (no tools) keeps the markup-nudge semantics.
	call, requests := scriptedTurnCall(
		toolCallRound("c1", "run_command", nil),
		llm.Completion{Content: "просто ответ"},
	)
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, nil, lightweightToolLimits, "")
	require.NoError(t, err)
	require.Equal(t, "просто ответ", answer)
	require.Len(t, *requests, 2)
}

func TestDirectToolTimeoutIsReportedNotFatal(t *testing.T) {
	deps := directToolDeps{
		knowledgeSearch: func(ctx context.Context, _ string) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		},
	}
	tools := buildDirectTools(deps)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	result := tools[0].execute(ctx, llm.ToolCall{ID: "c1", Args: map[string]any{"query": "x"}}, directToolTimeout)
	require.Contains(t, result, "timed out", "a slow lookup degrades to text, the turn keeps going")
}

// Инцидент 2026-12-30: «Коммит — передаю его в фоновую задачу прямо сейчас»
// — и задача не создалась. Лаунчер пишет задачу, run, доставку ответа и
// делает Temporal-enqueue: его собственный RPC-предел (15 с) больше
// assistantToolTimeout (8 с). Обрыв на 8-й секунде возвращал модели «the
// lookup timed out — answer without it», и ход закрывался обещанием запуска.
// Launch-инструменты — операции со своим бюджетом, и они обязаны пережить
// предел lookup-таймаута.
func TestLaunchToolsOutliveTheLookupTimeout(t *testing.T) {
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "alice"}
	origin := workspace.ConversationMessage{ID: "msg-1", ConversationID: "conv-1", SenderType: "human", SenderID: "alice"}
	stub := &stubLaunchStarter{}
	tools := []directTool{
		buildAssistantStartBackgroundTaskTool(stub, conversation, origin),
		buildAssistantContinueBackgroundTaskTool(stub, conversation, origin),
		buildAssistantAmendBackgroundTaskAliasTool(stub, conversation, origin),
		buildAssistantAddRunInstructionTool(stub, conversation, origin),
	}
	for _, tool := range tools {
		require.Greater(t, tool.timeout, assistantToolTimeout,
			"%s is an operation and must outlive the lookup timeout", tool.def.Name)
		require.GreaterOrEqual(t, tool.timeout, defaultTemporalRPCTimeout,
			"%s must give the launcher its own RPC budget", tool.def.Name)
	}
	// Медленный лаунчер: дольше lookup-предела, но в пределах операции.
	stub.start = func(ctx context.Context) {
		select {
		case <-time.After(assistantToolTimeout + 150*time.Millisecond):
		case <-ctx.Done():
		}
	}
	started := time.Now()
	result := tools[0].execute(context.Background(), llm.ToolCall{ID: "c1", Args: map[string]any{"title": "Коммит", "objective": "Закоммитить правки"}}, assistantToolTimeout)
	require.WithinDuration(t, started.Add(assistantToolTimeout+150*time.Millisecond), time.Now(), 2*time.Second,
		"the launch ran on its own budget, not the lookup's")
	require.Contains(t, result, `"task_id":"t-1"`, "the slow launch completed and reported its identifiers")
	require.Equal(t, "Коммит", stub.gotRequest.Title)
}

// Таймаут операции — неизвестный исход, а не «нет данных»: модель обязана
// сказать, что запуск не подтверждён, и не утверждать, что задача создана.
func TestLaunchToolTimeoutReportsUnconfirmedOutcome(t *testing.T) {
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "alice"}
	origin := workspace.ConversationMessage{ID: "msg-1", ConversationID: "conv-1", SenderType: "human", SenderID: "alice"}
	stub := &stubLaunchStarter{}
	stub.start = func(ctx context.Context) {
		<-ctx.Done() // дольше тестового бюджета операции
	}
	tool := buildAssistantStartBackgroundTaskTool(stub, conversation, origin)
	tool.timeout = 20 * time.Millisecond
	result := tool.execute(context.Background(), llm.ToolCall{ID: "c1", Args: map[string]any{"title": "Коммит", "objective": "Закоммитить правки"}}, assistantToolTimeout)
	require.Contains(t, result, "NOT confirmed", "a timed-out operation is an unknown outcome")
	require.Contains(t, result, "Do NOT claim it was launched")
	require.NotContains(t, result, "answer without it", "an operation timeout is not a lookup miss")
	require.Contains(t, result, "task_status", "the model is pointed at the task list before any retry")
}

// Инцидент 2026-12-30: модель напечатала тул-калл текстом
// («…прямо сейчас.start_background_tasktitleКоммит…objective…»), а в
// следующих ходах копировала этот пример из истории вместо вызова
// инструмента. Для модели такая реплика — нейтральная заметка.
func TestSanitizeAssistantHistoryCutsPrintedToolCalls(t *testing.T) {
	incident := "Коммит — это выполнение в репозитории, поэтому передаю его в фоновую задачу прямо сейчас.start_background_tasktitleКоммит накопленных правок тестов в fix/flaky-e2e-port (без push)objectiveВ репозитории /workspace/ai-omni-autotests-clone"
	cases := map[string]string{
		"incident (name glued to title)": incident,
		"json braces":                    "Запускаю.start_background_task{\"title\": \"X\", \"objective\": \"Y\"}",
		"parens":                         "start_background_task(title=\"X\", objective=\"Y\")",
		"continue glued":                 "Продолжаю.continue_background_tasktask_idabcinstruction Dodелать",
		"add_run_instruction glued":      "add_run_instructionrun_idabcinstruction text",
		"cancel glued":                   "cancel_background_tasktask_idabc",
	}
	for name, text := range cases {
		require.Equal(t, assistantHistoryPlaceholder, sanitizeAssistantHistoryText(text), name)
	}
}

// Обычное упоминание инструмента словами — не вызов: «task_status: 2 задачи»
// остаётся в истории, чтобы модель видела нормальные реплики.
func TestSanitizeAssistantHistoryKeepsOrdinaryMentions(t *testing.T) {
	cases := map[string]string{
		"colon list":        "Проверил через task_status: в списке 2 задачи, обе завершены.",
		"plain word":        "Инструмент start_background_task недоступен без проекта.",
		"in code backticks": "Используй `add_run_instruction` с явным run_id.",
		"bgtask mention":    "Задача bgtask-64104b4158ab51a356f9f997dee82fdb завершена (REJECTED).",
		"no tools":          "Ветка до PASSED не доведена: 2 дефекта из 5 закрыты.",
	}
	for name, text := range cases {
		require.Equal(t, text, sanitizeAssistantHistoryText(text), name)
	}
	require.Equal(t, "", sanitizeAssistantHistoryText(""), "empty stays empty")
	require.Equal(t, "   ", sanitizeAssistantHistoryText("   "), "whitespace-only is untouched")
}

// Директива сжата (инцидент 2026-12-30: ~3000 символов правил + дублирующий
// инструмент сбивали модель на «описание» вызова вместо вызова). Потолок
// держит её короткой; контракты инструментов живут в их Description.
func TestAssistantDirectiveStaysCompact(t *testing.T) {
	require.Less(t, len(conversationAssistantDirective), 2200, "directive must stay compact")
	// Алиас amend_background_task больше не рекламируется модели: дубль с
	// идентичной сигнатурой continue_background_task сбивал выбор.
	require.NotContains(t, conversationAssistantDirective, "amend_background_task")
}

// В defs хода алиаса больше нет — только continue_background_task.
func TestAssistantToolsAdvertiseNoAmendAlias(t *testing.T) {
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "alice"}
	origin := workspace.ConversationMessage{ID: "conv-1-m", ConversationID: "conv-1", SenderType: "human", SenderID: "alice"}
	tools := []directTool{
		buildAssistantStartBackgroundTaskTool(&stubLaunchStarter{}, conversation, origin),
		buildAssistantContinueBackgroundTaskTool(&stubLaunchStarter{}, conversation, origin),
		buildAssistantAddRunInstructionTool(&stubLaunchStarter{}, conversation, origin),
	}
	for _, tool := range tools {
		require.NotEqual(t, "amend_background_task", tool.def.Name)
	}
	// Сам билдер алиаса жив (ретired-контракт, тесты §9.2 на него опираются).
	alias := buildAssistantAmendBackgroundTaskTool(&stubLaunchStarter{}, conversation, origin)
	require.Equal(t, "amend_background_task", alias.def.Name)
}

func TestDirectWorkspacePathRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "src"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "src", "a.go"), []byte("package a"), 0o644))

	_, err := directWorkspacePath(root, "../secrets.txt")
	require.Error(t, err, "path traversal must be refused")

	_, err = directWorkspacePath(root, "/workspace/src/a.go")
	require.NoError(t, err, "the /workspace/ prefix the model sees inside runs is tolerated")

	_, err = directWorkspacePath(root, "src/../../etc/passwd")
	require.Error(t, err)
}

func TestDirectWorkspaceSearchSkipsVendoredAndHonorsGlob(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, rel)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, rel), []byte(content), 0o644))
	}
	write("src/services/user.ts", "class Employee implements IUserBase {}\nclass Candidate implements IUserBase {}\nthird IUserBase match\nfourth IUserBase match\nfifth IUserBase match")
	write("node_modules/pkg/index.js", "IUserBase shim")
	write("docs/design.md", "схема карточки пользователя")
	write(".git/config", "IUserBase")
	write("big.log", strings.Repeat("IUserBase\n", 110000)+"tail IUserBase")

	out, err := runDirectWorkspaceSearch(context.Background(), root, "IUserBase", "")
	require.NoError(t, err)
	require.Contains(t, out, "src/services/user.ts:1")
	require.NotContains(t, out, "node_modules")
	require.NotContains(t, out, ".git", "hidden dirs are skipped")
	require.NotContains(t, out, "big.log", "files over 1 MB are skipped")
	// Per-file cap keeps one noisy file from eating the result.
	require.Equal(t, directSearchPerFileCap, strings.Count(out, "src/services/user.ts:"))

	filtered, err := runDirectWorkspaceSearch(context.Background(), root, "карточки", "*.md")
	require.NoError(t, err)
	require.Contains(t, filtered, "docs/design.md:1")

	literal, err := runDirectWorkspaceSearch(context.Background(), root, "implements IUserBase (", "")
	require.NoError(t, err)
	require.Contains(t, literal, "no matches", "invalid regex falls back to literal search")
}

func TestDirectWorkspaceReadCapsAndListsDirs(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "a.md"), []byte("короткий файл"), 0o644))
	long := strings.Repeat("б", directReadCap+500)
	require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "long.md"), []byte(long), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "blob.bin"), []byte{0x00, 0x01, 0x02}, 0o644))

	out, err := runDirectWorkspaceRead(context.Background(), root, "/workspace/docs/a.md")
	require.NoError(t, err)
	require.Equal(t, "короткий файл", out)

	out, err = runDirectWorkspaceRead(context.Background(), root, "docs")
	require.NoError(t, err)
	require.Contains(t, out, "directory listing")
	require.Contains(t, out, "a.md")

	out, err = runDirectWorkspaceRead(context.Background(), root, "docs/long.md")
	require.NoError(t, err)
	require.Contains(t, out, "file truncated at 16 KB")

	_, err = runDirectWorkspaceRead(context.Background(), root, "docs/blob.bin")
	require.Error(t, err)
	require.Contains(t, err.Error(), "binary")

	_, err = runDirectWorkspaceRead(context.Background(), root, "docs/missing.md")
	require.Error(t, err)
}

func TestFormatConversationTaskStatusListsTasksWithTitles(t *testing.T) {
	completed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tasks := []workspace.ConversationTask{
		{TaskID: "t2", Status: "running", CreatedAt: completed},
		{TaskID: "t1", Status: "completed", CreatedAt: completed, CompletedAt: &completed},
	}
	out := formatConversationTaskStatus(tasks, func(_ context.Context, id string) (string, error) {
		if id == "t1" {
			return "Удалить медиа пользователя", nil
		}
		return "", errors.New("gone")
	})
	require.Contains(t, out, "[running] (untitled)")
	require.Contains(t, out, "[completed] Удалить медиа пользователя")
	require.Contains(t, out, "completed 2026-12-01 10:00")

	require.Equal(t, "no tasks in this conversation yet", formatConversationTaskStatus(nil, nil))
}

func TestFormatDirectKnowledgeHints(t *testing.T) {
	require.Equal(t, "no matching knowledge entries", formatDirectKnowledgeHints(nil))
	out := formatDirectKnowledgeHints([]kernelagent.Hint{
		{KnowledgeID: "k1", Proposition: "медиа удаляется админским API", State: "confirmed", MatchedBy: []string{"semantic", "lexical"}},
	})
	require.Contains(t, out, "[k1] медиа удаляется админским API")
	require.Contains(t, out, "state: confirmed")
	require.Contains(t, out, "matched by: semantic, lexical")
}

func TestBuildConversationDirectToolsGatesOnProjectAndSandbox(t *testing.T) {
	conversation := workspace.Conversation{ID: "c1", OwnerID: "u1"}
	// No project and no store — the tier stays off entirely.
	require.Nil(t, buildConversationDirectTools(&kernelagent.Activities{}, nil, conversation, ""))

	// A project without a sandbox: knowledge and task tools only.
	tools := buildConversationDirectTools(&kernelagent.Activities{}, nil, conversation, "p1")
	require.Len(t, tools, 2)
	names := []string{tools[0].def.Name, tools[1].def.Name}
	require.Contains(t, names, "knowledge_search")
	require.Contains(t, names, "task_status")

	// The personal day lookup is projectless on purpose (incident
	// 2026-12-04): with a store it rides even without a bound project.
	withDay := buildConversationDirectTools(&kernelagent.Activities{}, &workspace.Store{}, conversation, "")
	require.Len(t, withDay, 1)
	require.Equal(t, "my_day", withDay[0].def.Name)

	// With a project the day lookup rides next to the project tools.
	withBoth := buildConversationDirectTools(&kernelagent.Activities{}, &workspace.Store{}, conversation, "p1")
	require.Len(t, withBoth, 3)
	require.Equal(t, "my_day", withBoth[0].def.Name)
}

// fakeMyDaySource feeds runMyDayTool canned rows without Postgres.
type fakeMyDaySource struct {
	tasks     []workspace.WorkTask
	blocks    []workspace.WorkTaskBlock
	calendars []workspace.WorkspaceCalendar
	events    []workspace.WorkspaceCalendarEvent
}

func (f *fakeMyDaySource) ListWorkTasks(_ context.Context, _ workspace.WorkTaskFilter) ([]workspace.WorkTask, error) {
	return f.tasks, nil
}

func (f *fakeMyDaySource) ListWorkTaskBlocksBetween(_ context.Context, _, _ time.Time) ([]workspace.WorkTaskBlock, error) {
	return f.blocks, nil
}

func (f *fakeMyDaySource) ListWorkspaceCalendars(_ context.Context, _ string) ([]workspace.WorkspaceCalendar, error) {
	return f.calendars, nil
}

func (f *fakeMyDaySource) ListWorkspaceCalendarEvents(_ context.Context, _ string, _, _ time.Time) ([]workspace.WorkspaceCalendarEvent, error) {
	return f.events, nil
}

func (f *fakeMyDaySource) ListWorkTaskDependencies(_ context.Context, _ string) ([]workspace.WorkTaskDependency, error) {
	return nil, nil
}

func TestMyDayToolAnswersFromDayPlan(t *testing.T) {
	day := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	meeting := day.Add(9 * time.Hour)
	deadline := day.Add(18 * time.Hour)
	source := &fakeMyDaySource{
		tasks: []workspace.WorkTask{
			{ID: "t1", Title: "Доклад по внедрению ИИ", Status: "scheduled", Priority: "high", OwnerID: "u1",
				ScheduledStart: &meeting, ScheduledEnd: ptrTime(meeting.Add(time.Hour)), Deadline: &deadline},
			{ID: "t2", Title: "Просроченная правка", Status: "ready", Priority: "critical", OwnerID: "u1",
				Deadline: ptrTime(day.Add(-24 * time.Hour)), EstimatedMinutes: ptrInt(45)},
		},
		calendars: []workspace.WorkspaceCalendar{{ID: "cal1", UserID: "u1", Timezone: "Asia/Tashkent", Enabled: true}},
		events: []workspace.WorkspaceCalendarEvent{
			{ID: "e1", CalendarID: "cal1", Title: "Обед", Start: day.Add(11 * time.Hour), End: day.Add(12 * time.Hour), Busy: true},
		},
	}
	tools := buildConversationMyDayTools(source, workspace.Conversation{ID: "c1", OwnerID: "u1"})
	require.Len(t, tools, 1)
	out, err := tools[0].run(context.Background(), map[string]any{"date": "2026-12-04"})
	require.NoError(t, err)
	// Times render in the user's calendar timezone, tasks as owner-scoped
	// sections with reasons.
	require.Contains(t, out, "Day 2026-12-04 (Asia/Tashkent)")
	require.Contains(t, out, "Просроченная правка")
	require.Contains(t, out, "просрочена")
	require.Contains(t, out, "Обед")
	require.Contains(t, out, "14:00") // UTC 09:00 meeting → 14:00 in +05

	// No date argument resolves to today and still answers.
	out, err = tools[0].run(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.NotEmpty(t, out)

	// Anonymous or store-less conversations get no personal tool.
	require.Nil(t, buildConversationMyDayTools(source, workspace.Conversation{ID: "c1"}))
	require.Nil(t, buildConversationMyDayTools(nil, workspace.Conversation{ID: "c1", OwnerID: "u1"}))
}

func TestMyDayToolEmptyDaySaysSo(t *testing.T) {
	source := &fakeMyDaySource{}
	tools := buildConversationMyDayTools(source, workspace.Conversation{ID: "c1", OwnerID: "u1"})
	require.Len(t, tools, 1)
	out, err := tools[0].run(context.Background(), map[string]any{"date": "2026-12-04"})
	require.NoError(t, err)
	require.Contains(t, out, "no active tasks or meetings")
}

func TestMyDayToolBadDateIsAnError(t *testing.T) {
	tools := buildConversationMyDayTools(&fakeMyDaySource{}, workspace.Conversation{ID: "c1", OwnerID: "u1"})
	_, err := tools[0].run(context.Background(), map[string]any{"date": "not-a-date"})
	require.Error(t, err)
}

func ptrTime(t time.Time) *time.Time { return &t }
func ptrInt(i int) *int              { return &i }

func TestDirectToolPromptLineListsTools(t *testing.T) {
	tools := buildDirectTools(directToolDeps{
		knowledgeSearch: func(context.Context, string) (string, error) { return "", nil },
		taskStatus:      func(context.Context) (string, error) { return "", nil },
	})
	line := directToolPromptLine(tools)
	require.Contains(t, line, "knowledge_search")
	require.Contains(t, line, "task_status")
	require.Contains(t, line, "read-only")
}

// Инцидент 2026-12-31 / 2027-01-01: qa дважды «подтвердил» запуск фоновой
// задачи идентификатором bgtask-…, которого не выдал ни один инструмент —
// задачи не существовало, пользователь ждал результат. Модель, не освоившая
// function calling, копирует формат «Запущено в фоне… task_id…» из своей же
// истории. Заземление: идентификатор запуска в ответе обязан прийти из ответа
// инструмента в этом ходу (или быть существующей задачей разговора).
func TestUngroundedLaunchClaimEarnsRepairThenRealLaunch(t *testing.T) {
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "alice"}
	origin := workspace.ConversationMessage{ID: "msg-1", ConversationID: "conv-1", SenderType: "human", SenderID: "alice"}
	stub := &stubLaunchStarter{}
	tools := []directTool{buildAssistantStartBackgroundTaskTool(stub, conversation, origin)}
	for i := range tools {
		tools[i].grounding = func(context.Context) []string { return nil }
	}
	fabricated := "Запущено в фоне (подтверждено ответом start_background_task в этом ходе):\n- **task_id:** `bgtask-9b7e19e0278a57afcd8eb2cff9ec7bb8`\n- **Статус:** `active`"
	limits := directToolLimits{phase: time.Minute, timeout: time.Second, rounds: 7}
	// Раунд 0: проза с выдуманным идентификатором, без вызова. Раунд-repair:
	// настоящий вызов. Затем ответ с идентификатором ИЗ ответа инструмента.
	call, requests := scriptedTurnCall(
		llm.Completion{Content: fabricated},
		toolCallRound("c1", "start_background_task", map[string]any{"title": "Триггер E2E", "objective": "Настроить ежедневный прогон"}),
		llm.Completion{Content: "Запущено в фоне: задача `t-1`, запуск `t-1-run`, статус active."},
	)
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, tools, limits, "")
	require.NoError(t, err)
	require.Equal(t, "Запущено в фоне: задача `t-1`, запуск `t-1-run`, статус active.", answer)
	require.Equal(t, "Триггер E2E", stub.gotRequest.Title, "the repair round reached the launcher")
	require.Len(t, *requests, 3)
	// Repair-раунд: только семейство запуска, в истории — отброшенная проза и прямой надж.
	repair := (*requests)[1]
	names := []string{}
	for _, def := range repair.Tools {
		names = append(names, def.Name)
	}
	require.Equal(t, []string{"start_background_task"}, names)
	last := repair.Messages[len(repair.Messages)-1]
	require.Equal(t, "user", last.Role)
	require.Contains(t, last.Content, "NO tool returned in this turn")
	require.Equal(t, "assistant", repair.Messages[len(repair.Messages)-2].Role)
	require.Contains(t, repair.Messages[len(repair.Messages)-2].Content, "bgtask-9b7e19e0278a57afcd8eb2cff9ec7bb8")
	// Repair-раунд требует тул-кол от провайдера: с «auto» модель ответила на
	// этот же надж новой прозой с новым выдуманным id (инцидент 2027-01-01).
	require.True(t, repair.ForceToolCall, "the repair round must demand a tool call")
	require.False(t, (*requests)[0].ForceToolCall, "ordinary rounds keep tool_choice auto")
	require.False(t, (*requests)[2].ForceToolCall)
	// Третий раунд — ответ по результату инструмента с реальным t-1.
	require.Contains(t, (*requests)[2].Messages[len((*requests)[2].Messages)-1].Content, `"task_id":"t-1"`)
}

// Вторая фабрикация после repair-раунда не получает ещё одну попытку:
// пользователь видит честный «не подтверждено» с ошибкой инструмента, а не
// «Статус: active» по несуществующему идентификатору.
func TestUngroundedLaunchClaimTwiceYieldsHonestFallback(t *testing.T) {
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "alice"}
	origin := workspace.ConversationMessage{ID: "msg-1", ConversationID: "conv-1", SenderType: "human", SenderID: "alice"}
	stub := &stubLaunchStarter{err: errors.New("the project's daily launch limit is reached")}
	tools := []directTool{buildAssistantStartBackgroundTaskTool(stub, conversation, origin)}
	for i := range tools {
		tools[i].grounding = func(context.Context) []string { return nil }
	}
	fabricated := "Запущено в фоне: task_id bgtask-e1f761857029840906e0dd95116abb02, статус active."
	call, requests := scriptedTurnCall(
		llm.Completion{Content: fabricated},
		toolCallRound("c1", "start_background_task", map[string]any{"title": "Триггер E2E", "objective": "Настроить ежедневный прогон"}),
		llm.Completion{Content: "Всё равно запущено: bgtask-e1f761857029840906e0dd95116abb02."},
	)
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, tools, assistantToolLimits, "")
	require.NoError(t, err)
	require.Len(t, *requests, 3, "one repair round, one closing round — then the fallback, not a spiral")
	require.Contains(t, answer, "не подтверждён")
	require.Contains(t, answer, "daily launch limit is reached", "the real tool error reaches the user")
	require.Contains(t, answer, "bgtask-e1f761857029840906e0dd95116abb02")
	require.NotContains(t, answer, "active")
}

// Упоминание существующей задачи разговора (статус, обсуждение результата)
// законно: заземление не тратит на него repair-раунд.
func TestKnownTaskIDInAnswerIsGrounded(t *testing.T) {
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "alice"}
	origin := workspace.ConversationMessage{ID: "msg-1", ConversationID: "conv-1", SenderType: "human", SenderID: "alice"}
	stub := &stubLaunchStarter{}
	tools := []directTool{buildAssistantStartBackgroundTaskTool(stub, conversation, origin)}
	for i := range tools {
		tools[i].grounding = func(context.Context) []string { return []string{"bgtask-3dc2a42a46dd17f59dc019cdab9c61f1"} }
	}
	call, requests := scriptedTurnCall(
		llm.Completion{Content: "Задача `bgtask-3dc2a42a46dd17f59dc019cdab9c61f1` завершена, отчёт выше."},
	)
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, tools, assistantToolLimits, "")
	require.NoError(t, err)
	require.Equal(t, "Задача `bgtask-3dc2a42a46dd17f59dc019cdab9c61f1` завершена, отчёт выше.", answer)
	require.Len(t, *requests, 1, "no repair for a legitimate reference")
}

// Распределение идентификаторов: шаблон ловит task_id и производные run_id.
func TestUngroundedLaunchIDs(t *testing.T) {
	ledger := &launchGroundingLedger{}
	ledger.recordResult("start_background_task", `{"task_id":"bgtask-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","run_id":"x-run","status":"active"}`)
	ledger.recordResult("start_background_task", "error: quota")
	ledger.recordResult("task_status", `{"task_id":"bgtask-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}`)
	require.Equal(t, "error: quota", ledger.lastError)
	known := func(context.Context) []string { return []string{"bgtask-cccccccccccccccccccccccccccccccc"} }
	require.Empty(t, ungroundedLaunchIDs(context.Background(), "Запущено bgtask-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-run-419b", ledger, known), "returned this turn")
	require.Empty(t, ungroundedLaunchIDs(context.Background(), "Завершена bgtask-cccccccccccccccccccccccccccccccc", ledger, known), "existing conversation task")
	require.Equal(t, []string{"bgtask-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}, ungroundedLaunchIDs(context.Background(), "Запущено bgtask-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-run", ledger, known), "a non-launch tool's id is not a launch")
	require.Empty(t, ungroundedLaunchIDs(context.Background(), "Обычный ответ без идентификаторов.", ledger, known))
}
