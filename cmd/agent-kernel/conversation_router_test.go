package main

import (
	"context"
	"errors"
	"testing"
	"time"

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
		// amendment, оба должна решать модель-классификатор.
		{"ambiguous imperative stays direct", "ну сделай как-нибудь", false, "question", "direct"},
		{"amendment verb stays direct", "добавь к задаче ещё и дашборд", false, "question", "direct"},
		// Инцидент 2026-12-04: вопрос про личный план дня — не проектная
		// задача. Глагол с персональным объектом («проверь мой календарь»)
		// детерминистски в direct; смесь («…и запусти отчёт») решает модель.
		{"personal day question", "Что мне сегодня еще осталось сделать?", false, "question", "direct"},
		{"ru verb aimed at my calendar", "проверь мой календарь на завтра", false, "question", "direct"},
		{"ru verb aimed at my tasks", "проверь мои задачи", false, "question", "direct"},
		{"ru find verb aimed at my meetings", "найди мои встречи на неделю", false, "question", "direct"},
		{"en personal calendar", "check my calendar", false, "question", "direct"},
		{"ru what is planned for me", "что у меня запланировано на завтра?", false, "question", "direct"},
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

// classifyOnce builds a canned level-2 classifier.
func classifyOnce(output ConversationMessageClassifyOutput, err error) ConversationMessageClassifier {
	return func(context.Context, ConversationMessageClassifyInput) (ConversationMessageClassifyOutput, error) {
		return output, err
	}
}

func TestIntentCascadeAdoptsConfidentClassifier(t *testing.T) {
	calls := 0
	classifier := func(context.Context, ConversationMessageClassifyInput) (ConversationMessageClassifyOutput, error) {
		calls++
		return ConversationMessageClassifyOutput{Intent: "task_request", Execution: "agent_execution", Confidence: 0.9}, nil
	}
	decision := resolveConversationIntentCascade(context.Background(), classifier, "c-1", "сделай отчёт по инциденту", false, false, nil)
	// «сделай» сознательно не детерминистский глагол (корпус §20 пиннит
	// «ну сделай как-нибудь» как ambiguous) — решение должна принять модель.
	require.Equal(t, "task_request", decision.Intent)
	require.Equal(t, "agent_execution", decision.Execution)
	require.Equal(t, true, decision.RequiresTools)
	require.Equal(t, 0.9, decision.Confidence)
	require.Equal(t, "fast_model", decision.RouterLevel)
	require.Equal(t, 1, calls)
}

func TestIntentCascadeKeepsDeterministicWhenConfidenceMidBand(t *testing.T) {
	decision := resolveConversationIntentCascade(context.Background(),
		classifyOnce(ConversationMessageClassifyOutput{Intent: "question", Execution: "direct", Confidence: 0.65}, nil),
		"c-1", "what about the deploy?", false, false, nil)
	require.Equal(t, "question", decision.Intent, "mid-band must not override the default")
	require.Equal(t, "direct", decision.Execution)
	require.Equal(t, "fast_model", decision.RouterLevel)
	require.False(t, decision.RequiresClarification)
}

func TestIntentCascadeAsksClarificationOnLowConfidence(t *testing.T) {
	decision := resolveConversationIntentCascade(context.Background(),
		classifyOnce(ConversationMessageClassifyOutput{Intent: "unknown", Execution: "clarification", Confidence: 0.4}, nil),
		"c-1", "ну это самое", false, false, nil)
	require.Equal(t, "unknown", decision.Intent)
	require.Equal(t, "clarification", decision.Execution)
	require.True(t, decision.RequiresClarification)
	require.Equal(t, "fast_model", decision.RouterLevel)
}

func TestIntentCascadeAsksClarificationWhenModelRequestsIt(t *testing.T) {
	decision := resolveConversationIntentCascade(context.Background(),
		classifyOnce(ConversationMessageClassifyOutput{Intent: "task_request", Execution: "agent_execution", Confidence: 0.95, RequiresClarification: true}, nil),
		"c-1", "сделай как обычно", false, false, nil)
	require.Equal(t, "clarification", decision.Execution, "requires_clarification wins even over a confident task verdict")
	require.True(t, decision.RequiresClarification)
}

func TestIntentCascadeDegradesOnClassifierFailure(t *testing.T) {
	decision := resolveConversationIntentCascade(context.Background(),
		classifyOnce(ConversationMessageClassifyOutput{}, errors.New("timeout")),
		"c-1", "что там по задаче?", false, false, nil)
	require.Equal(t, "question", decision.Intent, "deterministic default stands")
	require.Equal(t, "direct", decision.Execution)
	require.Equal(t, "fallback", decision.RouterLevel)
}

func TestIntentCascadeIgnoresMalformedClassifierOutput(t *testing.T) {
	decision := resolveConversationIntentCascade(context.Background(),
		classifyOnce(ConversationMessageClassifyOutput{Intent: "hallucinated", Execution: "direct", Confidence: 0.99}, nil),
		"c-1", "any message", false, false, nil)
	require.Equal(t, "fallback", decision.RouterLevel)
	require.Equal(t, "direct", decision.Execution)

	badConfidence := resolveConversationIntentCascade(context.Background(),
		classifyOnce(ConversationMessageClassifyOutput{Intent: "question", Execution: "direct", Confidence: 1.7}, nil),
		"c-1", "any message", false, false, nil)
	require.Equal(t, "fallback", badConfidence.RouterLevel)
}

func TestIntentCascadeLeadFirstSkipsClassifier(t *testing.T) {
	calls := 0
	classifier := func(context.Context, ConversationMessageClassifyInput) (ConversationMessageClassifyOutput, error) {
		calls++
		return ConversationMessageClassifyOutput{Intent: "task_request", Execution: "agent_execution", Confidence: 0.99}, nil
	}
	decision := resolveConversationIntentCascade(context.Background(), classifier, "c-1", "а теперь ещё вот это", false, true, nil)
	require.Equal(t, "lead_first", decision.RouterLevel)
	require.Equal(t, "direct", decision.Execution)
	require.Equal(t, 0, calls, "active work in the talk must not pay for a classification round")
}

func TestIntentCascadeDeterministicTaskSkipsClassifier(t *testing.T) {
	calls := 0
	classifier := func(context.Context, ConversationMessageClassifyInput) (ConversationMessageClassifyOutput, error) {
		calls++
		return ConversationMessageClassifyOutput{Intent: "question", Execution: "direct", Confidence: 0.99}, nil
	}
	decision := resolveConversationIntentCascade(context.Background(), classifier, "c-1", "реализуй фичу X", false, false, nil)
	require.Equal(t, "agent_execution", decision.Execution)
	require.Equal(t, "deterministic", decision.RouterLevel)
	require.Equal(t, 0, calls)
}

func TestIntentCascadeClassifierTimeoutDoesNotRoute(t *testing.T) {
	slow := func(ctx context.Context, _ ConversationMessageClassifyInput) (ConversationMessageClassifyOutput, error) {
		select {
		case <-ctx.Done():
			return ConversationMessageClassifyOutput{}, ctx.Err()
		case <-time.After(5 * time.Second):
			return ConversationMessageClassifyOutput{Intent: "question", Execution: "direct", Confidence: 0.99}, nil
		}
	}
	started := time.Now()
	decision := resolveConversationIntentCascade(context.Background(), slow, "c-1", "опрос", false, false, nil)
	require.Less(t, time.Since(started), classifierTimeout+time.Second, "the cascade must not wait past its own timeout")
	require.Equal(t, "fallback", decision.RouterLevel)
}

func TestValidIntentClassificationPinsEnums(t *testing.T) {
	require.True(t, validIntentClassification(ConversationMessageClassifyOutput{Intent: "task_request", Execution: "agent_execution", Confidence: 0.5}))
	require.False(t, validIntentClassification(ConversationMessageClassifyOutput{Intent: "hocus", Execution: "direct", Confidence: 0.5}))
	require.False(t, validIntentClassification(ConversationMessageClassifyOutput{Intent: "question", Execution: "teleport", Confidence: 0.5}))
	require.False(t, validIntentClassification(ConversationMessageClassifyOutput{Intent: "question", Execution: "direct", Confidence: -0.1}))
	require.False(t, validIntentClassification(ConversationMessageClassifyOutput{Intent: "question", Execution: "direct", Confidence: 1.1}))
}

// TestIntentCascadePassesHistoryToClassifier: продолжения («конечно,
// исключаем») маршрутизируются только с историей — каскад обязан доставить её
// в классификатор и срезать хвостовую реплику, дублирующую само сообщение
// (matrix персистит inbound-строку до роутинга).
func TestIntentCascadePassesHistoryToClassifier(t *testing.T) {
	var seen []ConversationMessageClassifyTurn
	classifier := func(_ context.Context, input ConversationMessageClassifyInput) (ConversationMessageClassifyOutput, error) {
		seen = input.History
		return ConversationMessageClassifyOutput{Intent: "instruction", Execution: "lightweight_tools", Confidence: 0.85}, nil
	}
	history := []ConversationMessageClassifyTurn{
		{Role: "user", Text: "давай настроим прокси, а не костыли"},
		{Role: "agent", Text: "согласен, штатный путь — пробросить admin-media маршруты"},
		{Role: "user", Text: "ну конечно надо прокси настраивать"},
	}
	decision := resolveConversationIntentCascade(context.Background(), classifier, "c-1", "Конечно исключаем", false, false, history)
	require.Equal(t, history, seen, "the classifier must see the recent conversation")
	require.Len(t, seen, 3)

	// Хвост, повторяющий текст сообщения (уже персистенный inbound), срезается.
	withTail := append(history, ConversationMessageClassifyTurn{Role: "user", Text: "Конечно исключаем"})
	_ = resolveConversationIntentCascade(context.Background(), classifier, "c-1", "Конечно исключаем", false, false, withTail)
	require.Equal(t, history, seen, "the persisted inbound row must not double in the prompt")
	require.Equal(t, "agent_execution", decision.Execution)
}

// TestIntentCascadeNormalizesLightweightTools: ярус lightweight_tools задуман
// (§6.5), но рантайм не реализован — без нормализации классификация тихо
// превращалась в direct без инструментов, и модель отчитывалась о
// несделанных действиях (инцидент 2026-12-03).
func TestIntentCascadeNormalizesLightweightTools(t *testing.T) {
	decision := resolveConversationIntentCascade(context.Background(),
		classifyOnce(ConversationMessageClassifyOutput{Intent: "instruction", Execution: "lightweight_tools", Confidence: 0.85}, nil),
		"c-1", "давай как правило запомним", false, false, nil)
	require.Equal(t, "instruction", decision.Intent)
	require.Equal(t, "agent_execution", decision.Execution, "lightweight_tools has no runtime yet — route to full run, not silent direct")
	require.Equal(t, "start", decision.Operation)
	require.True(t, decision.RequiresTools)
	require.Equal(t, "fast_model", decision.RouterLevel)
}

// TestRunConversationTurnWrapsPermanentFailure: the no-lead failure carries
// the permanent sentinel the recovery scan relies on (park as 'failed',
// never redrive).
func TestRunConversationTurnWrapsPermanentFailure(t *testing.T) {
	_, err := runConversationTurn(context.Background(), &kernelagent.Activities{}, nil, workspace.Conversation{ID: "c"}, nil, "", conversationClarifyDirective)
	require.Error(t, err)
	require.ErrorIs(t, err, errConversationTurnPermanent)
}
