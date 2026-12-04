package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

func TestMatrixProjectReply(t *testing.T) {
	projects := []workspace.Project{
		{ID: "alpha", Name: "Смета"},
		{ID: "beta", Name: "Смета"},
		{ID: "report", Name: "Отчёт"},
	}
	for _, test := range []struct{ reply, wantID string }{
		{" alpha ", "alpha"},
		{"ОТЧЁТ", "report"},
		{"Смета", ""},
		{"неизвестный", ""},
	} {
		t.Run(test.reply, func(t *testing.T) {
			project, ok := matrixProjectReply(projects, test.reply)
			require.Equal(t, test.wantID != "", ok)
			require.Equal(t, test.wantID, project.ID)
		})
	}
}

// TestResolveConversationIntentDeterministicCorpus pins the level-1 routing
// on a bilingual corpus (docs/conversational-runtime.md §20): the regression
// corpus starts here, every future router change re-runs it.
func TestResolveConversationIntentDeterministicCorpus(t *testing.T) {
	cases := []struct {
		name          string
		text          string
		attachments   bool
		wantIntent    string
		wantExecution string
	}{
		{"explicit en task", "please implement a new export endpoint", false, "task_request", "agent_execution"},
		{"explicit en research", "could you research the flaky test?", false, "task_request", "agent_execution"},
		{"explicit ru task", "Пожалуйста, реализуй новый endpoint", false, "task_request", "agent_execution"},
		{"explicit ru fix", "Исправь падающий тест в раннере", false, "task_request", "agent_execution"},
		// Регрессия инцидента 2026-12-02: упоминание в начале съедало якорь ^,
		// и «Разберись…» уходило в прямой ответ без старта рана.
		{"mention-prefixed ru investigation", "@saga:saga-cli-synapse-tenant-destroy-storage-report-cf89c1 Разберись в текущей ситуации и почини это", false, "task_request", "agent_execution"},
		{"mention-prefixed plural imperative", "@agent:ops Разберитесь, почему падает стенд", false, "task_request", "agent_execution"},
		{"ru investigate verb", "проверь логи деплоя", false, "task_request", "agent_execution"},
		{"ru find verb", "найди утечку в планировщике", false, "task_request", "agent_execution"},
		{"ru prepare verb", "подготовь смету на разработку", false, "task_request", "agent_execution"},
		{"en phrasal investigation", "look into the outbox redelivery", false, "task_request", "agent_execution"},
		{"en find out", "find out why the queue stalls", false, "task_request", "agent_execution"},
		{"attachments mean work", "", true, "task_request", "agent_execution"},
		{"en question", "What does this error mean?", false, "question", "direct"},
		{"ru question", "Почему сборка падает только ночью?", false, "question", "direct"},
		{"ru smalltalk", "Привет! Как дела?", false, "question", "direct"},
		{"not a task verb mid-sentence", "I read about the way they implement deploys", false, "question", "direct"},
		// Вопросная форма: глагола в начале нет, инфинитив не императив.
		{"ru question about a fix", "Почему не могут сделать удаление медиа по админскому API?", false, "question", "direct"},
		{"ru infinitive", "проверить статус задачи", false, "question", "direct"},
		// «сделай» и «добавь» сознательно не в списке: корпус (§20) пиннит
		// «ну сделай как-нибудь» как ambiguous, «добавь к задаче…» — как
		// amendment; оба решает ассистентский ход, а не детерминистский уровень.
		{"ambiguous imperative stays direct", "ну сделай как-нибудь", false, "question", "direct"},
		{"amendment verb stays direct", "добавь к задаче ещё и дашборд", false, "question", "direct"},
		// Инцидент 2026-12-04: вопрос про личный план дня — не проектная
		// задача. Глагол с персональным объектом («проверь мой календарь»)
		// детерминистски не пинок; смесь («…и запусти отчёт») решает модель
		// ассистентского хода.
		{"personal day question", "Что мне сегодня еще осталось сделать?", false, "question", "direct"},
		{"ru verb aimed at my calendar", "проверь мой календарь на завтра", false, "question", "direct"},
		{"ru verb aimed at my tasks", "проверь мои задачи", false, "question", "direct"},
		{"ru find verb aimed at my meetings", "найди мои встречи на неделю", false, "question", "direct"},
		{"en personal calendar", "check my calendar", false, "question", "direct"},
		{"ru what is planned for me", "что у меня запланировано на завтра?", false, "question", "direct"},
		// Планирование совместного времени — работа ассистента (find_slot), не
		// интейк-рана: глагол пинка рядом с темой встречи/слота уступает ход.
		{"ru scheduling slot lookup", "найди слот для встречи с Ивановым на неделе", false, "question", "direct"},
		{"ru create meeting gated", "создай встречу с командой в четверг в 15:00", false, "question", "direct"},
		{"ru colleague calendar lookup", "посмотри календарь Иванова на пятницу", false, "question", "direct"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decision := resolveConversationIntent("c-1", tc.text, tc.attachments)
			require.Equal(t, tc.wantIntent, decision.Intent)
			require.Equal(t, tc.wantExecution, decision.Execution)
			require.Equal(t, "deterministic", decision.RouterLevel)
			require.Equal(t, ConversationTarget{Type: "conversation", ID: "c-1"}, decision.Target)
		})
	}
}

// TestIntentCascadeKicksSkipAssistant: явный пинок детерминистски уходит в
// интейк-ран, минуя ассистентский ход.
func TestIntentCascadeKicksSkipAssistant(t *testing.T) {
	decision := resolveConversationIntentCascade("c-1", "реализуй фичу X", false, false)
	require.Equal(t, "task_request", decision.Intent)
	require.Equal(t, "agent_execution", decision.Execution)
	require.Equal(t, "start", decision.Operation)
	require.Equal(t, "deterministic", decision.RouterLevel)
	require.False(t, decision.RequiresTools, "пинок едет в интейк-ран со своими тулами, ассистентские инструменты не нужны")
}

// TestIntentCascadeLeadFirst: активная работа в разговоре — продолжение по
// умолчанию, без ассистентского хода.
func TestIntentCascadeLeadFirst(t *testing.T) {
	decision := resolveConversationIntentCascade("c-1", "а теперь ещё вот это", false, true)
	require.Equal(t, "lead_first", decision.RouterLevel)
	require.Equal(t, "direct", decision.Execution)
}

// TestIntentCascadeDefaultsToAssistant: всё, что не пинок и не продолжение
// активной работы, едет в ассистентский ход — быстрый ход с настоящими
// инструментами, который сам ответит, запишет задачу в WorkOS или предложит
// запуск явным действием пользователя (инверсия вместо угадывания
// классификатором; инциденты 2026-12-02/03/04).
func TestIntentCascadeDefaultsToAssistant(t *testing.T) {
	for _, text := range []string{
		"что там по задаче?",
		"давай как правило запомним",
		"ну сделай как-нибудь",
		"отмени запуск, он не нужен",
		"Конечно исключаем",
	} {
		decision := resolveConversationIntentCascade("c-1", text, false, false)
		require.Equal(t, "assistant", decision.Execution, text)
		require.Equal(t, "assistant", decision.RouterLevel, text)
		require.True(t, decision.RequiresTools, text)
	}
}

// TestAssistantDirectiveSelected pins the directive detection the turn uses
// to keep dispatcher-provided assistant mode.
func TestAssistantDirectiveSelected(t *testing.T) {
	require.True(t, assistantDirectiveSelected([]string{conversationAssistantDirective}))
	require.True(t, assistantDirectiveSelected([]string{"other", conversationAssistantChannelDirective}))
	require.False(t, assistantDirectiveSelected([]string{conversationClarifyDirective}))
	require.False(t, assistantDirectiveSelected(nil))
}

// TestRunConversationTurnWrapsPermanentFailure: the no-lead failure carries
// the permanent sentinel the recovery scan relies on (park as 'failed',
// never redrive).
func TestRunConversationTurnWrapsPermanentFailure(t *testing.T) {
	_, err := runConversationTurn(context.Background(), &kernelagent.Activities{}, nil, workspace.Conversation{ID: "c"}, nil, "", conversationClarifyDirective)
	require.Error(t, err)
	require.ErrorIs(t, err, errConversationTurnPermanent)
}
