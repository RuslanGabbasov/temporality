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

// TestResolveConversationIntentAssistantFirst pins the assistant-first
// contract (docs/conversational-runtime-refactoring.md §4) on a bilingual
// corpus: EVERY message — task verbs, attachments, personal-day questions or
// smalltalk — rides the Assistant turn. The case list stays as the regression
// list of phrasings the old regex router used to hijack (incidents
// 2026-12-02/03/04): a failure here means semantic routing sneaked back in.
func TestResolveConversationIntentAssistantFirst(t *testing.T) {
	cases := []struct {
		name        string
		text        string
		attachments bool
	}{
		{"explicit en task", "please implement a new export endpoint", false},
		{"explicit en research", "could you research the flaky test?", false},
		{"explicit ru task", "Пожалуйста, реализуй новый endpoint", false},
		{"explicit ru fix", "Исправь падающий тест в раннере", false},
		// Регрессия инцидента 2026-12-02: упоминание в начале съедало якорь ^,
		// и «Разберись…» уходило в прямой ответ без старта рана.
		{"mention-prefixed ru investigation", "@saga:saga-cli-synapse-tenant-destroy-storage-report-cf89c1 Разберись в текущей ситуации и почини это", false},
		{"mention-prefixed plural imperative", "@agent:ops Разберитесь, почему падает стенд", false},
		{"ru investigate verb", "проверь логи деплоя", false},
		{"ru find verb", "найди утечку в планировщике", false},
		{"ru prepare verb", "подготовь смету на разработку", false},
		{"en phrasal investigation", "look into the outbox redelivery", false},
		{"en find out", "find out why the queue stalls", false},
		{"attachments ride the Lead turn", "", true},
		{"en question", "What does this error mean?", false},
		{"ru question", "Почему сборка падает только ночью?", false},
		{"ru smalltalk", "Привет! Как дела?", false},
		{"not a task verb mid-sentence", "I read about the way they implement deploys", false},
		{"ru question about a fix", "Почему не могут сделать удаление медиа по админскому API?", false},
		{"ru infinitive", "проверить статус задачи", false},
		{"ambiguous imperative", "ну сделай как-нибудь", false},
		{"amendment verb", "добавь к задаче ещё и дашборд", false},
		// Инцидент 2026-12-04: вопрос про личный план дня — не проектная
		// задача; теперь и не он один — никакой пинок не уводит из Lead-хода.
		{"personal day question", "Что мне сегодня еще осталось сделать?", false},
		{"ru verb aimed at my calendar", "проверь мой календарь на завтра", false},
		{"ru verb aimed at my tasks", "проверь мои задачи", false},
		{"ru find verb aimed at my meetings", "найди мои встречи на неделю", false},
		{"en personal calendar", "check my calendar", false},
		{"ru what is planned for me", "что у меня запланировано на завтра?", false},
		{"ru scheduling slot lookup", "найди слот для встречи с Ивановым на неделе", false},
		{"ru create meeting", "создай встречу с командой в четверг в 15:00", false},
		{"ru colleague calendar lookup", "посмотри календарь Иванова на пятницу", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decision := resolveConversationIntent("c-1", tc.text, tc.attachments)
			require.Equal(t, "question", decision.Intent)
			require.Equal(t, "assistant", decision.Execution)
			require.Equal(t, "assistant", decision.RouterLevel)
			require.True(t, decision.RequiresTools)
			require.Equal(t, ConversationTarget{Type: "conversation", ID: "c-1"}, decision.Target)
		})
	}
}

// TestIntentCascadeAssistantFirst: the cascade has exactly one level —
// explicit work verbs and active tasks no longer change the route. The
// escalation to Task Runtime is the Lead's own decision (start_background_task)
// or the user's DISPATCH_TASK click — deterministic handlers, not routing.
func TestIntentCascadeAssistantFirst(t *testing.T) {
	for _, text := range []string{
		"реализуй фичу X",       // was a deterministic kick into the task runtime
		"а теперь ещё вот это",  // was lead-first in a conversation with active work
		"что там по задаче?",
		"отмени запуск, он не нужен",
	} {
		decision := resolveConversationIntentCascade("c-1", text, false)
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
