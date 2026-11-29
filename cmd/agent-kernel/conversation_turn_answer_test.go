package main

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/kernel/agent"
	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

// fakeJudgeConfigStore returns a canned JudgeConfig verdict.
type fakeJudgeConfigStore struct {
	config workspace.JudgeConfig
	err    error
}

func (f *fakeJudgeConfigStore) JudgeConfig(context.Context) (workspace.JudgeConfig, error) {
	return f.config, f.err
}

// TestResolveConversationThreadModelSupervisorFirst: the lead-less thread
// rides the installation's supervisor (judge) model from workspace settings —
// UI-configured, with its provider pin — so no .env edits are ever required.
func TestResolveConversationThreadModelSupervisorFirst(t *testing.T) {
	store := &fakeJudgeConfigStore{config: workspace.JudgeConfig{Model: "glm-5.3-flash", ProviderID: "prov-zai", Configured: true}}
	// env-дефолт тоже задан — приоритет у модели супервайзера из настроек.
	activities := &kernelagent.Activities{Model: llm.New(llm.Config{BaseURL: "http://unused", Model: "env-model"})}
	model, providerID, err := resolveConversationThreadModel(context.Background(), store, activities)
	require.NoError(t, err)
	require.Equal(t, "glm-5.3-flash", model)
	require.Equal(t, "prov-zai", providerID)
}

// TestResolveConversationThreadModelEnvFallback: judge не настроен — остаётся
// env-дефолт ядра без провайдер-пина (CallModel роутит по имени сам).
func TestResolveConversationThreadModelEnvFallback(t *testing.T) {
	store := &fakeJudgeConfigStore{config: workspace.JudgeConfig{}}
	activities := &kernelagent.Activities{Model: llm.New(llm.Config{BaseURL: "http://unused", Model: "env-model"})}
	model, providerID, err := resolveConversationThreadModel(context.Background(), store, activities)
	require.NoError(t, err)
	require.Equal(t, "env-model", model)
	require.Equal(t, "", providerID)
}

// TestResolveConversationThreadModelNoneIsPermanent: ни judge, ни env —
// перманентная ошибка, канал покажет пользователю actionable-подсказку.
func TestResolveConversationThreadModelNoneIsPermanent(t *testing.T) {
	store := &fakeJudgeConfigStore{config: workspace.JudgeConfig{}}
	_, _, err := resolveConversationThreadModel(context.Background(), store, &kernelagent.Activities{})
	require.ErrorIs(t, err, errConversationTurnPermanent)

	// Ошибка чтения настроек не должна маскировать env-фоллбэк.
	broken := &fakeJudgeConfigStore{err: errors.New("db down")}
	model, _, err := resolveConversationThreadModel(context.Background(), broken,
		&kernelagent.Activities{Model: llm.New(llm.Config{BaseURL: "http://unused", Model: "env-model"})})
	require.NoError(t, err)
	require.Equal(t, "env-model", model)
}

// TestApplySupervisorModelFillsExecutorRun: проект без default-агента и
// default-модели даёт пустой ран-инпут — модель супервайзера из настроек
// установки спасает запуск исполнителя без .env-правок.
func TestApplySupervisorModelFillsExecutorRun(t *testing.T) {
	store := &fakeJudgeConfigStore{config: workspace.JudgeConfig{Model: "glm-5.3-flash", ProviderID: "prov-zai", Configured: true}}
	input := &agent.RunInput{Project: "rd"}
	applySupervisorModel(context.Background(), store, input)
	require.Equal(t, "glm-5.3-flash", input.Model)
	require.Equal(t, "prov-zai", input.ProviderID)
}

// TestApplySupervisorModelRespectsExplicitConfig: агентская/проектная модель
// сильнее фоллбэка; существующий провайдер-пин не перетирается judge-пином.
func TestApplySupervisorModelRespectsExplicitConfig(t *testing.T) {
	store := &fakeJudgeConfigStore{config: workspace.JudgeConfig{Model: "glm-5.3-flash", ProviderID: "prov-zai", Configured: true}}
	withModel := &agent.RunInput{Model: "agent-model"}
	applySupervisorModel(context.Background(), store, withModel)
	require.Equal(t, "agent-model", withModel.Model)
	require.Equal(t, "", withModel.ProviderID)

	pinned := &agent.RunInput{ProviderID: "prov-agent"}
	applySupervisorModel(context.Background(), store, pinned)
	require.Equal(t, "glm-5.3-flash", pinned.Model)
	require.Equal(t, "prov-agent", pinned.ProviderID)
}

// TestApplySupervisorModelUnconfiguredLeavesEmpty: без judge-модели инпут
// остаётся пустым — env-дефолт ядра по-прежнему работает, а без него тред
// получает дружелюбный отказ вместо падающего рана.
func TestApplySupervisorModelUnconfiguredLeavesEmpty(t *testing.T) {
	store := &fakeJudgeConfigStore{config: workspace.JudgeConfig{}}
	input := &agent.RunInput{}
	applySupervisorModel(context.Background(), store, input)
	require.Equal(t, "", input.Model)
	require.Equal(t, "", input.ProviderID)

	broken := &fakeJudgeConfigStore{err: errors.New("db down")}
	applySupervisorModel(context.Background(), broken, input)
	require.Equal(t, "", input.Model)
}

// markupCompletion mimics what the transport rescue produces for a
// markup-only answer: the tags move into ToolCalls and Content arrives empty.
func markupCompletion(names ...string) llm.Completion {
	calls := make([]llm.ToolCall, 0, len(names))
	for _, name := range names {
		calls = append(calls, llm.ToolCall{ID: "textcall_" + name, Name: name})
	}
	return llm.Completion{Content: "   ", ToolCalls: calls, Finish: "tool_calls"}
}

// TestResolveConversationTurnAnswerNudgesMarkupOnly: a direct turn has no
// tool executor, so markup-only output gets one corrective retry — the retry
// must carry the nudge on top of the original messages — and its prose is
// delivered as the answer.
func TestResolveConversationTurnAnswerNudgesMarkupOnly(t *testing.T) {
	var requests []kernelagent.ModelRequest
	call := func(_ context.Context, request kernelagent.ModelRequest) (llm.Completion, error) {
		requests = append(requests, request)
		if len(requests) == 1 {
			return markupCompletion("run_status"), nil
		}
		return llm.Completion{Content: "Сейчас активных запусков нет."}, nil
	}
	answer, err := resolveConversationTurnAnswer(context.Background(), call, kernelagent.ModelRequest{
		Model: "m", Messages: []llm.Message{{Role: "system", Content: "s"}, {Role: "user", Content: "что с задачей?"}},
	})
	require.NoError(t, err)
	require.Equal(t, "Сейчас активных запусков нет.", answer)
	require.Len(t, requests, 2)
	require.Len(t, requests[1].Messages, 4)
	require.Equal(t, "system", requests[1].Messages[0].Role)
	require.Equal(t, "assistant", requests[1].Messages[2].Role)
	require.Contains(t, requests[1].Messages[2].Content, "attempted tool call: run_status")
	require.Equal(t, "user", requests[1].Messages[3].Role)
	require.Equal(t, conversationToolMarkupNudge, requests[1].Messages[3].Content)
}

// TestResolveConversationTurnAnswerProseWins: prose mixed with markup is
// already a user-visible answer — no retry, delivered verbatim.
func TestResolveConversationTurnAnswerProseWins(t *testing.T) {
	calls := 0
	call := func(_ context.Context, _ kernelagent.ModelRequest) (llm.Completion, error) {
		calls++
		return llm.Completion{Content: "Готово. <tool_call><function=run_status></tool_call>"}, nil
	}
	answer, err := resolveConversationTurnAnswer(context.Background(), call, kernelagent.ModelRequest{})
	require.NoError(t, err)
	require.Equal(t, "Готово. <tool_call><function=run_status></tool_call>", answer)
	require.Equal(t, 1, calls)
}

// TestResolveConversationTurnAnswerEmptyWithoutTools: a bare empty answer
// (no rescued tool calls) keeps the former honest failure — redrive owns it.
func TestResolveConversationTurnAnswerEmptyWithoutTools(t *testing.T) {
	calls := 0
	call := func(_ context.Context, _ kernelagent.ModelRequest) (llm.Completion, error) {
		calls++
		return llm.Completion{Content: "  "}, nil
	}
	_, err := resolveConversationTurnAnswer(context.Background(), call, kernelagent.ModelRequest{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "empty response")
	require.Equal(t, 1, calls)
}

// TestResolveConversationTurnAnswerFallbackStopsRedrive: even after the
// nudge the model insists on markup — the graceful fallback completes the
// turn so the user still receives a reply instead of silence.
func TestResolveConversationTurnAnswerFallbackStopsRedrive(t *testing.T) {
	calls := 0
	call := func(_ context.Context, _ kernelagent.ModelRequest) (llm.Completion, error) {
		calls++
		return markupCompletion("run_status", "list_tasks"), nil
	}
	answer, err := resolveConversationTurnAnswer(context.Background(), call, kernelagent.ModelRequest{})
	require.NoError(t, err)
	require.Equal(t, conversationToolMarkupFallback, answer)
	require.Equal(t, 2, calls)
}

// TestResolveConversationTurnAnswerTransportErrorsStayHonest: transport
// failures (first call or nudge retry) surface as errors — redrive may still
// get a real answer through on a later attempt.
func TestResolveConversationTurnAnswerTransportErrorsStayHonest(t *testing.T) {
	boom := errors.New("provider down")
	first := func(_ context.Context, _ kernelagent.ModelRequest) (llm.Completion, error) {
		return llm.Completion{}, boom
	}
	_, err := resolveConversationTurnAnswer(context.Background(), first, kernelagent.ModelRequest{})
	require.ErrorIs(t, err, boom)

	calls := 0
	second := func(_ context.Context, _ kernelagent.ModelRequest) (llm.Completion, error) {
		calls++
		if calls == 1 {
			return markupCompletion("run_status"), nil
		}
		return llm.Completion{}, boom
	}
	_, err = resolveConversationTurnAnswer(context.Background(), second, kernelagent.ModelRequest{})
	require.ErrorIs(t, err, boom)
	require.Equal(t, 2, calls)
}
