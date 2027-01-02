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

	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

// The `@folder:` mention of the user's own message must survive the Lead's
// paraphrase: the brief carries the objective in the model's words, the
// folder is appended verbatim (docs/chat-mentions.md §6).
func TestBackgroundBriefKeepsTheUsersWorkingFolder(t *testing.T) {
	origin := workspace.ConversationMessage{
		SenderType: "human",
		Content:    json.RawMessage(`{"text":"собери отчёт в @folder:src/backend"}`),
	}
	brief := kernelagent.AppendFolderMentions(
		buildBackgroundTaskPrompt(StartBackgroundTaskRequest{Objective: "Собрать отчёт по продажам"}),
		conversationOriginFolderText(origin),
	)
	require.Contains(t, brief, "Собрать отчёт по продажам")
	require.Contains(t, brief, "@folder:src/backend")

	// An agent message is not the user's instruction: nothing is carried.
	agent := workspace.ConversationMessage{SenderType: "agent", Content: json.RawMessage(`{"text":"в @folder:src/backend"}`)}
	require.Empty(t, conversationOriginFolderText(agent))
}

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
	task1, run1 := conversationLaunchIDs("conv-1", "msg-1", "")
	task2, run2 := conversationLaunchIDs("conv-1", "msg-1", "")
	require.Equal(t, task1, task2, "a replayed launch converges on the same task")
	require.Equal(t, run1, run2)
	require.Equal(t, task1+"-run", run1)
	task3, _ := conversationLaunchIDs("conv-1", "msg-2", "")
	require.NotEqual(t, task1, task3, "a different message is a different launch key")
	task4, _ := conversationLaunchIDs("conv-2", "msg-1", "")
	require.NotEqual(t, task1, task4, "a different conversation is a different launch key")

	// §7.2: one turn may carry several independent delegation intents — each
	// is its own task; the same intent replays onto the same reservation.
	taskA, runA := conversationLaunchIDs("conv-1", "msg-1", "intent-a")
	taskB, _ := conversationLaunchIDs("conv-1", "msg-1", "intent-b")
	require.NotEqual(t, taskA, taskB, "a different intent of the same turn is a different task")
	require.NotEqual(t, task1, taskA, "an intent-scoped launch never collides with the legacy key")
	taskA2, runA2 := conversationLaunchIDs("conv-1", "msg-1", "intent-a")
	require.Equal(t, taskA, taskA2, "the same intent converges on the same task")
	require.Equal(t, runA, runA2)
	require.Equal(t, taskA+"-run", runA)
}

// TestDelegationIntentIDIsDerivedFromTheRequest (§7.2 «Не полагаться
// исключительно на генерируемый моделью идентификатор»): the intent identity
// follows WHAT is delegated, so a retried turn reproduces it, while three
// different assignments in one message get three different intents.
func TestDelegationIntentIDIsDerivedFromTheRequest(t *testing.T) {
	base := StartBackgroundTaskRequest{Title: "Аудит API", Objective: "проверить контракт", ProjectID: "p1"}
	same := base
	same.Title = "  Аудит API  "
	require.Equal(t, delegationIntentID(base), delegationIntentID(same), "whitespace never splits one intent")
	for name, mutate := range map[string]func(*StartBackgroundTaskRequest){
		"title": func(r *StartBackgroundTaskRequest) { r.Title = "Аудит БД" },
		"objective": func(r *StartBackgroundTaskRequest) {
			r.Objective = "проверить производительность"
		},
		"project":     func(r *StartBackgroundTaskRequest) { r.ProjectID = "p2" },
		"parent_task": func(r *StartBackgroundTaskRequest) { r.ParentTaskID = "parent-1" },
	} {
		other := base
		mutate(&other)
		require.NotEqual(t, delegationIntentID(base), delegationIntentID(other), "a different %s is a different intent", name)
	}
}

// TestConversationRunAgentPref pins the launch-executor preference chain
// (incident: a recovered Matrix ask thread answered as the reviewer while its
// start_background_task run started with the installation's default lead).
// Priority: explicitly addressed parent task → the conversation's bound agent
// → the project default (empty preference).
func TestConversationRunAgentPref(t *testing.T) {
	store := &fakeRunAgentLookup{
		agents: map[string]workspace.Agent{
			"reviewer": {ID: "reviewer", Name: "Reviewer", Enabled: true},
			"retired":  {ID: "retired", Name: "Retired", Enabled: false},
		},
	}
	ctx := context.Background()

	// A talk bound to an agent launches its background work with THAT agent.
	pref := conversationRunAgentPref(ctx, store, workspace.Conversation{ID: "c1", OwnerID: "u1", AgentID: "reviewer"}, "")
	require.Equal(t, "reviewer", pref)

	// An explicitly addressed parent task keeps priority: a continuation
	// belongs to the parent task's own agent, even in a reviewer-bound talk.
	pref = conversationRunAgentPref(ctx, store, workspace.Conversation{ID: "c1", OwnerID: "u1", AgentID: "reviewer"}, "lead")
	require.Equal(t, "lead", pref)

	// A disabled or deleted conversation agent falls back silently — the
	// launch must not die over a stale talk binding.
	require.Empty(t, conversationRunAgentPref(ctx, store, workspace.Conversation{ID: "c1", OwnerID: "u1", AgentID: "retired"}, ""))
	require.Empty(t, conversationRunAgentPref(ctx, store, workspace.Conversation{ID: "c1", OwnerID: "u1", AgentID: "gone"}, ""))

	// No binding, no preference — the project default applies as before.
	require.Empty(t, conversationRunAgentPref(ctx, store, workspace.Conversation{ID: "c1", OwnerID: "u1"}, ""))
}

func TestBuildBackgroundTaskPrompt(t *testing.T) {
	prompt := buildBackgroundTaskPrompt(StartBackgroundTaskRequest{
		Title:              "Исследовать модуль",
		Objective:          "Разобраться, почему падает календарный модуль",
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

// TestRunAnswerEventForTransports pins the durable delivery promise shapes
// (§13.3): the web talk delivers through the conversation record itself, the
// Matrix talk through its origin thread — both with a deterministic event id
// so a replayed launch re-enqueues the same row instead of a second delivery.
func TestRunAnswerEventForTransports(t *testing.T) {
	// Web: no transport — the record is the delivery.
	web, err := runAnswerEventFor(workspace.Conversation{ID: "conv-1", OwnerID: "u1", OrganizationID: "org-1"},
		workspaceConversationChannel, "conv-1", "omni", "run-1")
	require.NoError(t, err)
	require.Equal(t, "task-result-run-1", web.ID)
	require.Equal(t, workspace.OutboxRunAnswer, web.EventType)
	require.Equal(t, "org-1", web.OrganizationID)
	require.Equal(t, "conv-1", web.ConversationID)
	var webPayload runAnswerPayload
	require.NoError(t, json.Unmarshal(web.Payload, &webPayload))
	require.Equal(t, runAnswerPayload{RunID: "run-1", Project: "omni", Channel: "workspace", Address: "conv-1", ConversationID: "conv-1"}, webPayload)

	// Matrix: the result rides the origin thread, with the transaction id
	// carry the event id so Matrix deduplicates a replay.
	thread := matrixConversationOrigin{RoomID: "!r1:hs", BotID: "@bot:hs", RootEventID: "$a"}
	metadata, err := json.Marshal(thread)
	require.NoError(t, err)
	matrixTalk := workspace.Conversation{ID: thread.conversationID(), OwnerID: "owner", OrganizationID: "org-1", Metadata: metadata}
	matrix, err := runAnswerEventFor(matrixTalk, "matrix", thread.RoomID, "omni", "run-2")
	require.NoError(t, err)
	require.Equal(t, "matrix-task-result-run-2", matrix.ID)
	var matrixPayload runAnswerPayload
	require.NoError(t, json.Unmarshal(matrix.Payload, &matrixPayload))
	require.Equal(t, "matrix", matrixPayload.Channel)
	require.Equal(t, thread.RoomID, matrixPayload.Address)
	require.Equal(t, thread.RoomID, matrixPayload.MatrixReply.Address)
	require.Equal(t, thread.RootEventID, matrixPayload.MatrixReply.Thread)
	require.Equal(t, thread.BotID, matrixPayload.MatrixReply.MatrixBotID)
	require.Equal(t, "owner", matrixPayload.MatrixReply.MatrixOwnerID)
	require.Equal(t, matrix.ID, matrixPayload.MatrixReply.MatrixTransactionID)

	// A talk whose metadata carries a foreign thread refuses: the result must
	// not land in somebody else's thread.
	other := thread
	other.RootEventID = "$b"
	foreignMetadata, err := json.Marshal(other)
	require.NoError(t, err)
	_, err = runAnswerEventFor(workspace.Conversation{ID: "conv-other", OwnerID: "owner", Metadata: foreignMetadata}, "matrix", other.RoomID, "omni", "run-3")
	require.Error(t, err)
}

// stubLaunchStarter captures what the tool forwards — the server-side
// identity must come from the captured turn context, never from the model's
// arguments (§5.2/§14.1).
type stubLaunchStarter struct {
	gotConversation workspace.Conversation
	gotOrigin       workspace.ConversationMessage
	gotRequest      StartBackgroundTaskRequest
	gotAmendTask    string
	gotAmendText    string
	gotCancelLink   workspace.ConversationTask
	gotInstructRun  string
	gotInstructText string
	err             error
	// start — необязательный хук задержки/сбоя запуска (тесты бюджета);
	// обязан уважать ctx, как настоящий лаунчер.
	start func(ctx context.Context)
}

func (s *stubLaunchStarter) StartBackgroundTask(ctx context.Context, conversation workspace.Conversation, origin workspace.ConversationMessage, request StartBackgroundTaskRequest) (StartBackgroundTaskResult, error) {
	s.gotConversation = conversation
	s.gotOrigin = origin
	s.gotRequest = request
	if s.start != nil {
		s.start(ctx)
	}
	if err := ctx.Err(); err != nil {
		return StartBackgroundTaskResult{}, err
	}
	if s.err != nil {
		return StartBackgroundTaskResult{}, s.err
	}
	return StartBackgroundTaskResult{TaskID: "t-1", RunID: "t-1-run", ProjectID: request.ProjectID, Status: "active", Created: true, Title: request.Title}, nil
}

func (s *stubLaunchStarter) AmendBackgroundTask(_ context.Context, conversation workspace.Conversation, origin workspace.ConversationMessage, taskID, instruction string) (StartBackgroundTaskResult, error) {
	s.gotConversation = conversation
	s.gotOrigin = origin
	s.gotAmendTask = taskID
	s.gotAmendText = instruction
	if s.err != nil {
		return StartBackgroundTaskResult{}, s.err
	}
	return StartBackgroundTaskResult{TaskID: taskID, RunID: "amend-run", Status: "active", Created: true}, nil
}

func (s *stubLaunchStarter) CancelBackgroundTask(_ context.Context, _ workspace.Conversation, link workspace.ConversationTask, _ workspace.Task) ([]string, error) {
	s.gotCancelLink = link
	if s.err != nil {
		return nil, s.err
	}
	return []string{link.RunID}, nil
}

func (s *stubLaunchStarter) AddRunInstruction(_ context.Context, conversation workspace.Conversation, origin workspace.ConversationMessage, runID, text string) (RunInstructionResult, error) {
	s.gotConversation = conversation
	s.gotOrigin = origin
	s.gotInstructRun = runID
	s.gotInstructText = text
	if s.err != nil {
		return RunInstructionResult{}, s.err
	}
	return RunInstructionResult{Accepted: true, RunID: runID, TaskID: "t-1", Status: "running"}, nil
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
		"title":               "Исследовать модуль",
		"objective":           "Полный аудит календарного модуля",
		"project_id":          "alpha",
		"acceptance_criteria": []any{"отчёт готов"},
		"parent_task_id":      "parent-9",
		// Модель ПЫТАЕТСЯ подсунуть чужой контекст — сервер обязан его игнорировать.
		"conversation_id":   "conv-foreign",
		"turn_id":           "turn-foreign",
		"origin_message_id": "msg-foreign",
		"actor_id":          "mallory",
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
	// The delegation intent (§7.2) is derived server-side from the request —
	// the model cannot pin or spoof it through arguments.
	expectedIntent := delegationIntentID(StartBackgroundTaskRequest{Title: "Исследовать модуль", Objective: "Полный аудит календарного модуля", ProjectID: "alpha", ParentTaskID: "parent-9"})
	require.Equal(t, expectedIntent, stub.gotRequest.DelegationIntentID)
	require.Len(t, stub.gotRequest.DelegationIntentID, 32)

	// The model cannot spoof the server context through arguments: nothing
	// but the declared fields is forwarded.
	require.Empty(t, strings.TrimSpace(stub.gotRequest.ExecutionMode))
	_, err = tool.run(context.Background(), map[string]any{
		"title": "Проверить Redis", "objective": "диагностика", "project_id": "alpha", "delegation_intent_id": "spoofed",
	})
	require.NoError(t, err)
	require.NotEqual(t, stub.gotRequest.DelegationIntentID, expectedIntent, "a different assignment is a different intent")
	require.NotEqual(t, "spoofed", stub.gotRequest.DelegationIntentID, "the intent never comes from the model")
	_, err = tool.run(context.Background(), map[string]any{
		"title": "Исследовать модуль", "objective": "Полный аудит календарного модуля", "project_id": "alpha", "parent_task_id": "parent-9",
	})
	require.NoError(t, err)
	require.Equal(t, expectedIntent, stub.gotRequest.DelegationIntentID, "a replayed invocation reproduces the intent")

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

// The §9.2 task-control tools: get_task_details, amend_background_task and
// cancel_background_task ride the same explicit Task Reference (§7.2/§7.3)
// and the same server-pinned conversation context as the launch tool.
func TestAssistantTaskControlToolsContract(t *testing.T) {
	store := newMemoryConversationStore()
	seedMultiTaskConversation(t, store)
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "alice", AgentID: "lead"}
	origin := workspace.ConversationMessage{ID: "msg-1", ConversationID: "conv-1", SenderType: "human", SenderID: "alice"}

	// get_task_details: one task, its run and result — an explicit reference.
	read := buildAssistantGetTaskDetailsTool(store, conversation, nil)
	require.Equal(t, "get_task_details", read.def.Name)
	require.Equal(t, []string{"task_id"}, read.def.Parameters["required"])
	result, err := read.run(context.Background(), map[string]any{"task_id": "task-a"})
	require.NoError(t, err)
	require.Contains(t, result, `"task_id":"task-a"`)
	require.Contains(t, result, `"run_id":"run-a"`)
	_, err = read.run(context.Background(), map[string]any{"task_id": "task-unknown"})
	require.ErrorIs(t, err, workspace.ErrNotFound, "an unknown reference is a miss, never a guess")
	_, err = read.run(context.Background(), map[string]any{})
	require.ErrorContains(t, err, "task_id")

	// continue_background_task (ex-amend_background_task): the instruction rides
	// to the launcher's continuation path against the explicit reference.
	stub := &stubLaunchStarter{}
	amend := buildAssistantContinueBackgroundTaskTool(stub, conversation, origin)
	require.Equal(t, "continue_background_task", amend.def.Name)
	require.Equal(t, []string{"task_id", "instruction"}, amend.def.Parameters["required"])
	result, err = amend.run(context.Background(), map[string]any{"task_id": "task-a", "instruction": "добавь раздел о рисках"})
	require.NoError(t, err)
	require.Contains(t, result, `"run_id":"amend-run"`)
	require.Equal(t, "task-a", stub.gotAmendTask)
	require.Equal(t, "добавь раздел о рисках", stub.gotAmendText)
	require.Equal(t, "msg-1", stub.gotOrigin.ID, "the origin is server-pinned")
	_, err = amend.run(context.Background(), map[string]any{"task_id": "task-a"})
	require.ErrorContains(t, err, "instruction")

	// The legacy alias (§6.1) is the same continuation under the retired name.
	alias := buildAssistantAmendBackgroundTaskTool(stub, conversation, origin)
	require.Equal(t, "amend_background_task", alias.def.Name)
	require.Equal(t, alias.def.Parameters["required"], amend.def.Parameters["required"])
	stub.gotAmendTask = ""
	_, err = alias.run(context.Background(), map[string]any{"task_id": "task-b", "instruction": "ещё"})
	require.NoError(t, err)
	require.Equal(t, "task-b", stub.gotAmendTask, "the alias rides the same continuation path")

	// add_run_instruction (docs/conversation-runtime-improvement.md §3.2/§6.1):
	// an explicit run_id, the user's words, server-pinned origin — never a
	// launch and never a guess of the target.
	stub = &stubLaunchStarter{}
	instruct := buildAssistantAddRunInstructionTool(stub, conversation, origin)
	require.Equal(t, "add_run_instruction", instruct.def.Name)
	require.Equal(t, []string{"run_id", "text"}, instruct.def.Parameters["required"])
	result, err = instruct.run(context.Background(), map[string]any{"run_id": "run-a", "text": "проверь также persistence"})
	require.NoError(t, err)
	require.Contains(t, result, `"accepted":true`)
	require.Contains(t, result, `"run_id":"run-a"`)
	require.Equal(t, "run-a", stub.gotInstructRun)
	require.Equal(t, "проверь также persistence", stub.gotInstructText)
	require.Equal(t, "msg-1", stub.gotOrigin.ID, "the origin is server-pinned")
	_, err = instruct.run(context.Background(), map[string]any{"run_id": "run-a"})
	require.ErrorContains(t, err, "text")
	// A finished run is the domain «stale» answer, not a tool error the model
	// would retry: the launcher refused, the model offers a continuation.
	stub.err = ErrRunNotActive
	result, err = instruct.run(context.Background(), map[string]any{"run_id": "run-a", "text": "x"})
	require.NoError(t, err)
	require.Contains(t, result, `"status":"stale"`)
	require.Contains(t, result, `"accepted":false`)
	// Any other refusal (unknown run, no rights) stays an error for the model.
	stub.err = workspace.ErrNotFound
	_, err = instruct.run(context.Background(), map[string]any{"run_id": "run-x", "text": "x"})
	require.ErrorIs(t, err, workspace.ErrNotFound)

	// cancel_background_task: resolves the reference inside THIS conversation,
	// then rides the launcher's cancellation service.
	cancelStub := &stubLaunchStarter{}
	cancel := buildAssistantCancelBackgroundTaskTool(store, cancelStub, conversation)
	require.Equal(t, []string{"task_id"}, cancel.def.Parameters["required"])
	result, err = cancel.run(context.Background(), map[string]any{"task_id": "task-b"})
	require.NoError(t, err)
	require.Contains(t, result, `"cancelled_runs":["run-b"]`)
	require.Equal(t, "run-b", cancelStub.gotCancelLink.RunID)
	_, err = cancel.run(context.Background(), map[string]any{"task_id": "task-of-someone-else"})
	require.ErrorIs(t, err, workspace.ErrNotFound)

	// An unconfigured launcher refuses honestly instead of pretending.
	_, err = buildAssistantContinueBackgroundTaskTool(nil, conversation, origin).run(context.Background(), map[string]any{"task_id": "task-a", "instruction": "x"})
	require.ErrorContains(t, err, "not configured")
	_, err = buildAssistantAddRunInstructionTool(nil, conversation, origin).run(context.Background(), map[string]any{"run_id": "run-a", "text": "x"})
	require.ErrorContains(t, err, "not configured")
	_, err = buildAssistantCancelBackgroundTaskTool(store, nil, conversation).run(context.Background(), map[string]any{"task_id": "task-a"})
	require.ErrorContains(t, err, "not configured")
}

var errStubLaunch = errors.New("проект не определён")

type stubTransportReader struct {
	source  string
	address string
	err     error
}

func (s stubTransportReader) ConversationTransportSource(context.Context, string) (string, string, error) {
	return s.source, s.address, s.err
}

type stubOutboxEnqueuer struct {
	events []workspace.ConversationOutboxEvent
}

func (s *stubOutboxEnqueuer) EnqueueConversationOutboxEvent(_ context.Context, event *workspace.ConversationOutboxEvent) error {
	s.events = append(s.events, *event)
	return nil
}

// TestEnqueueRunAnswerDeliveryNormalizesDesktopTransport pins the fix for the
// desktop outbox bug: desktop conversations bind source="desktop" for thread
// lookup, have no external channel driver, and must land in conversation_outbox
// on the local workspace transport (while external channels keep their driver
// name so a temporarily offline driver still retries).
func TestEnqueueRunAnswerDeliveryNormalizesDesktopTransport(t *testing.T) {
	ctx := context.Background()
	conv := workspace.Conversation{ID: "conv-desktop-1", OwnerID: "alice", OrganizationID: "org-1"}

	for _, tc := range []struct {
		name        string
		reader      stubTransportReader
		wantChannel string
		wantAddress string
	}{
		{
			name:        "desktop source normalizes to workspace",
			reader:      stubTransportReader{source: "desktop", address: "task:dlg-1"},
			wantChannel: workspaceConversationChannel,
			wantAddress: conv.ID,
		},
		{
			name:        "workspace_chat source normalizes to workspace",
			reader:      stubTransportReader{source: "workspace_chat", address: "thread-x"},
			wantChannel: workspaceConversationChannel,
			wantAddress: conv.ID,
		},
		{
			name:        "empty source normalizes to workspace",
			reader:      stubTransportReader{source: "", address: ""},
			wantChannel: workspaceConversationChannel,
			wantAddress: conv.ID,
		},
		{
			name:        "missing transport row defaults to workspace",
			reader:      stubTransportReader{err: workspace.ErrNotFound},
			wantChannel: workspaceConversationChannel,
			wantAddress: conv.ID,
		},
		{
			name:        "external channel stays untouched",
			reader:      stubTransportReader{source: "slack", address: "C123"},
			wantChannel: "slack",
			wantAddress: "C123",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outbox := &stubOutboxEnqueuer{}
			require.NoError(t, enqueueRunAnswerDeliveryWith(ctx, tc.reader, outbox, conv, "omni", "run-1"))
			require.Len(t, outbox.events, 1)
			require.Equal(t, workspace.OutboxRunAnswer, outbox.events[0].EventType)
			var payload runAnswerPayload
			require.NoError(t, json.Unmarshal(outbox.events[0].Payload, &payload))
			require.Equal(t, tc.wantChannel, payload.Channel)
			require.Equal(t, tc.wantAddress, payload.Address)
			require.Equal(t, conv.ID, payload.ConversationID)
			require.Equal(t, "run-1", payload.RunID)
		})
	}
}
