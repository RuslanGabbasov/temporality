package main

// ConversationTaskLauncher tests (docs/conversational-runtime-refactoring.md
// §5–§6): the project-resolution ruleset of §5.5, the deterministic launch
// identity of §6.3, the brief composition of §5.2 and the tool contract —
// the model proposes the work, the server owns the identity.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/workspace"
)

func TestPickBackgroundProjectRules(t *testing.T) {
	visible := []workspace.Project{
		{ID: "alpha", Name: "Альфа", IntakeEnabled: true},
		{ID: "beta", Name: "Бета", IntakeEnabled: true},
		{ID: "locked", Name: "Закрытый", IntakeEnabled: false},
	}

	// 1. The explicitly named project wins.
	project, err := pickBackgroundProject(visible, nil, "beta")
	require.NoError(t, err)
	require.Equal(t, "beta", project.ID)

	// …but a locked one refuses instead of silently falling through.
	_, err = pickBackgroundProject(visible, nil, "locked")
	require.ErrorContains(t, err, "отключён запуск")

	// …and an unknown one refuses (never «the first in the list»).
	_, err = pickBackgroundProject(visible, nil, "nope")
	require.ErrorContains(t, err, "недоступен")

	// 2. The conversation's own binding (metadata project_id) — context.
	metadata, _ := json.Marshal(map[string]string{"project_id": "alpha"})
	project, err = pickBackgroundProject(visible, metadata, "")
	require.NoError(t, err)
	require.Equal(t, "alpha", project.ID)

	// 3. The single available project resolves without asking.
	project, err = pickBackgroundProject(visible[:1], nil, "")
	require.NoError(t, err)
	require.Equal(t, "alpha", project.ID)

	// 4. Several candidates → clarification, never a guess.
	_, err = pickBackgroundProject(visible, nil, "")
	require.ErrorContains(t, err, "уточните")
	require.Contains(t, err.Error(), "alpha")
	require.Contains(t, err.Error(), "beta")
	require.NotContains(t, err.Error(), "locked", "a locked project is not a launch candidate")

	// An active task never enters the decision: the ruleset has no task input.
}

func TestConversationLaunchIDsAreDeterministic(t *testing.T) {
	task1, run1 := conversationLaunchIDs("conv-1", "msg-1")
	task2, run2 := conversationLaunchIDs("conv-1", "msg-1")
	require.Equal(t, task1, task2, "a replayed launch converges on the same task")
	require.Equal(t, run1, run2)
	require.Equal(t, task1+"-run", run1)
	task3, _ := conversationLaunchIDs("conv-1", "msg-2")
	require.NotEqual(t, task1, task3, "a different message is a different launch key")
	task4, _ := conversationLaunchIDs("conv-2", "msg-1")
	require.NotEqual(t, task1, task4, "a different conversation is a different launch key")
}

func TestBuildBackgroundTaskPrompt(t *testing.T) {
	prompt := buildBackgroundTaskPrompt(StartBackgroundTaskRequest{
		Title:     "Исследовать модуль",
		Objective: "Разобраться, почему падает календарный модуль",
		AcceptanceCriteria: []string{"причина найдена", "фигма приложена"},
		Constraints:        []string{"не трогать прод"},
		ContextRefs:        []startBackgroundTaskRef{{Type: "artifact", ID: "a-1"}, {Type: "", ID: "x"}},
		ParentTaskID:       "parent-1",
	})
	require.Contains(t, prompt, "Разобраться, почему падает календарный модуль")
	require.Contains(t, prompt, "Критерии завершения:")
	require.Contains(t, prompt, "- причина найдена")
	require.Contains(t, prompt, "Ограничения:")
	require.Contains(t, prompt, "- не трогать прод")
	require.Contains(t, prompt, "artifact:a-1")
	require.NotContains(t, prompt, "x:", "a ref without a type is dropped")
	require.Contains(t, prompt, "parent-1")
}

// stubLaunchStarter captures what the tool forwards — the server-side
// identity must come from the captured turn context, never from the model's
// arguments (§5.2/§14.1).
type stubLaunchStarter struct {
	gotConversation workspace.Conversation
	gotOrigin       workspace.ConversationMessage
	gotRequest      StartBackgroundTaskRequest
	err             error
}

func (s *stubLaunchStarter) StartBackgroundTask(_ context.Context, conversation workspace.Conversation, origin workspace.ConversationMessage, request StartBackgroundTaskRequest) (StartBackgroundTaskResult, error) {
	s.gotConversation = conversation
	s.gotOrigin = origin
	s.gotRequest = request
	if s.err != nil {
		return StartBackgroundTaskResult{}, s.err
	}
	return StartBackgroundTaskResult{TaskID: "t-1", RunID: "t-1-run", ProjectID: request.ProjectID, Status: "active", Created: true, Title: request.Title}, nil
}

func TestStartBackgroundTaskToolContract(t *testing.T) {
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "alice", AgentID: "lead"}
	origin := workspace.ConversationMessage{ID: "msg-1", ConversationID: "conv-1", SenderType: "human", SenderID: "alice"}
	stub := &stubLaunchStarter{}
	tool := buildAssistantStartBackgroundTaskTool(stub, conversation, origin)
	require.Equal(t, "start_background_task", tool.def.Name)
	require.Contains(t, tool.def.Description, "Task Runtime")
	require.Equal(t, []string{"title", "objective"}, tool.def.Parameters["required"])

	result, err := tool.run(context.Background(), map[string]any{
		"title":     "Исследовать модуль",
		"objective": "Полный аудит календарного модуля",
		"project_id": "alpha",
		"acceptance_criteria": []any{"отчёт готов"},
		"parent_task_id": "parent-9",
		// Модель ПЫТАЕТСЯ подсунуть чужой контекст — сервер обязан его игнорировать.
		"conversation_id": "conv-foreign",
		"turn_id":         "turn-foreign",
		"origin_message_id": "msg-foreign",
		"actor_id":        "mallory",
	})
	require.NoError(t, err)
	require.Contains(t, result, `"task_id":"t-1"`)

	// Server-side identity: the CAPTURED conversation/origin, never the args.
	require.Equal(t, "conv-1", stub.gotConversation.ID)
	require.Equal(t, "msg-1", stub.gotOrigin.ID)
	require.Equal(t, "alice", stub.gotOrigin.SenderID)
	require.Equal(t, "Исследовать модуль", stub.gotRequest.Title)
	require.Equal(t, "alpha", stub.gotRequest.ProjectID)
	require.Equal(t, []string{"отчёт готов"}, stub.gotRequest.AcceptanceCriteria)
	require.Equal(t, "parent-9", stub.gotRequest.ParentTaskID)

	// The model cannot spoof the server context through arguments: nothing
	// but the declared fields is forwarded.
	require.Empty(t, strings.TrimSpace(stub.gotRequest.ExecutionMode))

	// Required fields are enforced by the tool itself.
	_, err = tool.run(context.Background(), map[string]any{"title": "x"})
	require.ErrorContains(t, err, "objective")

	// A refused launch surfaces the reason — the Lead must report it, not
	// pretend the work started (rule 3).
	stub.err = errStubLaunch
	out, err := tool.run(context.Background(), map[string]any{"title": "x", "objective": "y"})
	require.ErrorIs(t, err, errStubLaunch)
	require.Empty(t, out)
}

var errStubLaunch = errors.New("проект не определён")
