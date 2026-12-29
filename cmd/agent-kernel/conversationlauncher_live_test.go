package main

// Launch recovery fault injection (docs/conversational-runtime-refactoring.md
// §6.4, §13.2): the crash window between the durable reservation and
// ExecuteWorkflow, the AlreadyStarted convergence of the recovery redo, the
// retry of a lost Temporal start and the terminal 'failed' flip of a stranded
// reservation — against the real migrated schema and a faulting Temporal stub.
// Skipped unless the scratch database is reachable (liveDiagStore).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	agent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// redriveTemporalStub is the Temporal half of the launch chain: it records
// every ExecuteWorkflow and answers with the production fault modes — a lost
// start (hard error) or a workflow that already started (the recovery redo's
// expected answer). The embedded interface covers the surface the launcher
// never touches on the redrive path.
type redriveTemporalStub struct {
	client.Client
	mu      sync.Mutex
	started []client.StartWorkflowOptions
	already bool
	err     error
}

func (s *redriveTemporalStub) ExecuteWorkflow(_ context.Context, options client.StartWorkflowOptions, _ interface{}, _ ...interface{}) (client.WorkflowRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, options)
	if s.already {
		return nil, &serviceerror.WorkflowExecutionAlreadyStarted{}
	}
	return nil, s.err
}

func (s *redriveTemporalStub) launches() []client.StartWorkflowOptions {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]client.StartWorkflowOptions(nil), s.started...)
}

// captureConversationOutbox journals the §10.2 lifecycle events the launch
// path emits, so the test can pin the task.* vocabulary to each fault mode.
type captureConversationOutbox struct {
	mu     sync.Mutex
	events []observation.Event
}

func (c *captureConversationOutbox) Enqueue(_ context.Context, event observation.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, event)
	return nil
}

func (c *captureConversationOutbox) typesFor(taskID string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var types []string
	for _, event := range c.events {
		if id, _ := event.Data["task_id"].(string); id == taskID {
			types = append(types, event.Type)
		}
	}
	return types
}

func (c *captureConversationOutbox) last(taskID string) (observation.Event, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.events) - 1; i >= 0; i-- {
		if id, _ := c.events[i].Data["task_id"].(string); id == taskID {
			return c.events[i], true
		}
	}
	return observation.Event{}, false
}

func TestLiveConversationLaunchRedriveFaultInjection(t *testing.T) {
	store, db := liveDiagStore(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, agentID, projectID := "redrive-user-"+suffix, "redrive-agent-"+suffix, "redrive-project-"+suffix
	convID := "redrive-conv-" + suffix

	_, err := db.ExecContext(ctx, `INSERT INTO workspace_user (id, name, role, active) VALUES ($1, 'Redrive owner', 'admin', true)`, owner)
	require.NoError(t, err)
	require.NoError(t, store.CreateAgent(ctx, &workspace.Agent{ID: agentID, Name: "Redrive executor", Model: "redrive-model", Provider: "redrive-test", Enabled: true}))
	require.NoError(t, store.CreateProject(ctx, &workspace.Project{ID: projectID, Name: "Redrive", DefaultAgentID: agentID, IntakeEnabled: true}))
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{ID: convID, OwnerID: owner, AgentID: "lead"}))
	t.Cleanup(func() {
		for _, stmt := range []string{
			`DELETE FROM conversation_task WHERE conversation_id=$1`,
			`DELETE FROM conversation_turn WHERE conversation_id=$1`,
			`DELETE FROM conversation_message WHERE conversation_id=$1`,
			`DELETE FROM conversation WHERE id=$1`,
		} {
			_, _ = db.ExecContext(ctx, stmt, convID)
		}
		for _, stmt := range []string{
			`DELETE FROM workspace_run WHERE project_id=$1`,
			`DELETE FROM workspace_task WHERE project_id=$1`,
			`DELETE FROM workspace_project WHERE id=$1`,
		} {
			_, _ = db.ExecContext(ctx, stmt, projectID)
		}
		_, _ = db.ExecContext(ctx, `DELETE FROM workspace_agent WHERE id=$1`, agentID)
		_, _ = db.ExecContext(ctx, `DELETE FROM workspace_user WHERE id=$1`, owner)
	})

	temporal := &redriveTemporalStub{}
	outbox := &captureConversationOutbox{}
	launcher := &conversationTaskLauncher{
		ws: store, temporal: temporal, events: outbox,
		sourceID: "live-redrive", taskQueue: "test-task-queue", log: slog.Default(),
	}
	conversation := workspace.Conversation{ID: convID, OwnerID: owner, AgentID: "lead"}

	// crashState reproduces the §6.4 crash window exactly: the durable
	// reservation exists, Temporal never heard of it, no run row was written.
	crashState := func(seq int) (string, string) {
		t.Helper()
		originID := fmt.Sprintf("redrive-origin-%d-%s", seq, suffix)
		_, _, err := store.AppendConversationMessage(ctx, &workspace.ConversationMessage{
			ID: originID, ConversationID: convID, SenderType: "human", SenderID: owner,
			Source: "workspace_chat", Status: "queued", Content: json.RawMessage(`{"text":"нужна работа"}`),
		})
		require.NoError(t, err)
		taskID, runID := conversationLaunchIDs(convID, originID, "")
		require.NoError(t, store.ReserveConversationTask(ctx, conversation, originID,
			workspace.Task{ID: taskID, ProjectID: projectID, AgentID: agentID, Title: "Работа", Prompt: "Цель работы"}, runID, ""))
		// The recovery scan only sees reservations older than its grace window.
		_, err = db.ExecContext(ctx, `UPDATE conversation_task SET created_at = now() - interval '10 minutes'
			WHERE conversation_id=$1 AND task_id=$2`, convID, taskID)
		require.NoError(t, err)
		return taskID, runID
	}
	assertActive := func(taskID, runID string) {
		t.Helper()
		run, err := store.GetRun(ctx, runID)
		require.NoError(t, err, "the recovery redo must create the run row")
		require.Equal(t, taskID, run.TaskID)
		for _, link := range mustConversationTasks(t, ctx, store, convID) {
			if link.TaskID == taskID {
				require.Equal(t, "active", link.Status)
				require.Equal(t, runID, link.RunID)
				return
			}
		}
		t.Fatalf("no conversation_task link for %s", taskID)
	}
	assertStatus := func(taskID, want string) {
		t.Helper()
		for _, link := range mustConversationTasks(t, ctx, store, convID) {
			if link.TaskID == taskID {
				require.Equal(t, want, link.Status)
				return
			}
		}
		t.Fatalf("no conversation_task link for %s", taskID)
	}

	// (a) The crash before ExecuteWorkflow: the scan re-drives the launch with
	// the SAME WorkflowID and REJECT_DUPLICATE — never a second identity.
	taskA, runA := crashState(1)
	workflowA := workflowIDFor("live-redrive", projectID, runA)
	launcher.RedriveStarting(ctx)
	launches := temporal.launches()
	require.Len(t, launches, 1)
	require.Equal(t, workflowA, launches[0].ID)
	require.Equal(t, "test-task-queue", launches[0].TaskQueue)
	require.Equal(t, enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE, launches[0].WorkflowIDReusePolicy)
	assertActive(taskA, runA)
	require.Equal(t, []string{taskStarting, taskStarted}, outbox.typesFor(taskA))

	// The recovery is idempotent: an activated reservation is never re-driven.
	launcher.RedriveStarting(ctx)
	require.Len(t, temporal.launches(), 1)

	// (b) The crash after ExecuteWorkflow: the workflow is live and answers
	// AlreadyStarted to the redo — the reservation converges without a second
	// workflow.
	temporal.already = true
	taskB, runB := crashState(2)
	launcher.RedriveStarting(ctx)
	launches = temporal.launches()
	require.Len(t, launches, 2)
	require.Equal(t, workflowIDFor("live-redrive", projectID, runB), launches[1].ID)
	assertActive(taskB, runB)
	require.Equal(t, []string{taskStarting, taskStarted}, outbox.typesFor(taskB))
	temporal.already = false

	// (c) Temporal is down: the launch fails, the reservation stays 'starting'
	// (never silently failed) and the NEXT scan retries it with the same
	// identity.
	temporal.err = errors.New("temporal down")
	taskC, runC := crashState(3)
	launcher.RedriveStarting(ctx)
	assertStatus(taskC, "starting")
	_, err = store.GetRun(ctx, runC)
	require.ErrorIs(t, err, workspace.ErrNotFound, "a failed launch creates no run row")

	temporal.err = nil
	launcher.RedriveStarting(ctx)
	launches = temporal.launches()
	require.Len(t, launches, 4, "the failed attempt and its retry")
	require.Equal(t, launches[3].ID, launches[2].ID, "the retry reuses the same WorkflowID")
	assertActive(taskC, runC)
	require.Equal(t, []string{taskStarting, taskStarting, taskStarted}, outbox.typesFor(taskC))

	// (d) A stranded reservation (its task is gone) cannot be continued: the
	// scan flips it to 'failed' with a task.failed event instead of retrying
	// it forever — the admin sees why it died.
	taskD, runD := crashState(4)
	_, err = db.ExecContext(ctx, `DELETE FROM workspace_task WHERE id=$1`, taskD)
	require.NoError(t, err)
	launcher.RedriveStarting(ctx)
	assertStatus(taskD, "failed")
	require.Len(t, temporal.launches(), 4, "a stranded reservation never reaches Temporal")
	require.Equal(t, []string{taskFailed}, outbox.typesFor(taskD))
	event, ok := outbox.last(taskD)
	require.True(t, ok)
	require.Equal(t, runD, event.Data["run_id"])
	require.NotEmpty(t, event.Data["reason"], "the failure names its reason")

	// A terminal reservation never comes back to the recovery scan.
	launcher.RedriveStarting(ctx)
	assertStatus(taskD, "failed")
	require.Len(t, temporal.launches(), 4)
}

// TestLiveConversationTaskDeliversAndContinues pins the incident contract of
// 2026-12-08 («продолжение доступно после доставки итога предыдущего
// запуска» over a finished run): the launch writes its durable delivery
// promise, the settled-out web delivery lands the answer and closes the
// link, and the continuation over a delivered result succeeds — including
// the self-heal of links stuck 'active' over a finished run.
func TestLiveConversationTaskDeliversAndContinues(t *testing.T) {
	store, db := liveDiagStore(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, agentID, projectID := "result-user-"+suffix, "result-agent-"+suffix, "result-project-"+suffix
	convID := "result-conv-" + suffix

	_, err := db.ExecContext(ctx, `INSERT INTO workspace_user (id, name, role, active) VALUES ($1, 'Result owner', 'admin', true)`, owner)
	require.NoError(t, err)
	require.NoError(t, store.CreateAgent(ctx, &workspace.Agent{ID: agentID, Name: "Result executor", Model: "result-model", Provider: "result-test", Enabled: true}))
	require.NoError(t, store.CreateProject(ctx, &workspace.Project{ID: projectID, Name: "Result", DefaultAgentID: agentID, IntakeEnabled: true}))
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{ID: convID, OwnerID: owner, AgentID: "lead"}))
	t.Cleanup(func() {
		for _, stmt := range []string{
			`DELETE FROM conversation_outbox WHERE conversation_id=$1`,
			`DELETE FROM conversation_task WHERE conversation_id=$1`,
			`DELETE FROM conversation_turn WHERE conversation_id=$1`,
			`DELETE FROM conversation_message WHERE conversation_id=$1`,
			`DELETE FROM conversation WHERE id=$1`,
		} {
			_, _ = db.ExecContext(ctx, stmt, convID)
		}
		for _, stmt := range []string{
			`DELETE FROM workspace_run WHERE project_id=$1`,
			`DELETE FROM workspace_task WHERE project_id=$1`,
			`DELETE FROM workspace_project WHERE id=$1`,
		} {
			_, _ = db.ExecContext(ctx, stmt, projectID)
		}
		_, _ = db.ExecContext(ctx, `DELETE FROM workspace_agent WHERE id=$1`, agentID)
		_, _ = db.ExecContext(ctx, `DELETE FROM workspace_user WHERE id=$1`, owner)
	})

	temporal := &redriveTemporalStub{}
	resolveRun := func(_ context.Context, _, runID string) (workspace.Run, error) {
		run, err := store.GetRun(ctx, runID)
		if err != nil {
			return workspace.Run{}, err
		}
		if run.Status == "started" {
			// The row alone stays "started" forever — merge the live state the
			// way resolveRunState does.
			run.Status, run.Answer = "completed", "Итог работы"
			require.NoError(t, store.UpdateRunStatus(ctx, run.ID, run.Status, run.Answer, run.Turns, ""))
		}
		return run, nil
	}
	launcher := &conversationTaskLauncher{
		ws: store, temporal: temporal, events: &captureConversationOutbox{},
		sourceID: "live-result", taskQueue: "test-task-queue", log: slog.Default(), resolveRun: resolveRun,
	}
	conversation := workspace.Conversation{ID: convID, OwnerID: owner, AgentID: "lead"}

	originID := "result-origin-" + suffix
	_, _, err = store.AppendConversationMessage(ctx, &workspace.ConversationMessage{
		ID: originID, ConversationID: convID, SenderType: "human", SenderID: owner,
		Source: "workspace_chat", Status: "completed", Content: json.RawMessage(`{"text":"сделай работу"}`),
	})
	require.NoError(t, err)
	taskID, runID := conversationLaunchIDs(convID, originID, "")

	// The launch reserves its durable delivery promise: the outbox row exists
	// before any answer, keyed deterministically by the run.
	_, err = launcher.StartBackgroundTask(ctx, conversation, workspace.ConversationMessage{
		ID: originID, ConversationID: convID, SenderType: "human", SenderID: owner,
	}, StartBackgroundTaskRequest{Title: "Работа", Objective: "Сделать работу", ProjectID: projectID})
	require.NoError(t, err)
	status, err := store.ConversationOutboxStatus(ctx, convID, "task-result-"+runID)
	require.NoError(t, err, "the launch enqueues its run_answer delivery")
	require.Equal(t, "pending", status)

	// The incident state: the run finished, the link never settled (the
	// delivery row of a pre-fix deployment never existed). The web delivery
	// lands the answer and closes the link.
	require.NoError(t, store.UpdateRunStatus(ctx, runID, "completed", "Итог работы", 3, ""))
	eventPayload, err := json.Marshal(runAnswerPayload{
		RunID: runID, Project: projectID, Channel: workspaceConversationChannel,
		Address: convID, ConversationID: convID,
	})
	require.NoError(t, err)
	outboxLoop := &conversationOutboxLoop{
		store: store, resolveRun: resolveRun, log: slog.Default(),
	}
	outboxLoop.deliver(ctx, workspace.ConversationOutboxEvent{
		ID: "task-result-" + runID, ConversationID: convID, EventType: workspace.OutboxRunAnswer, Payload: eventPayload,
	})
	assertStatus := func(taskID, want string, msgAndArgs ...interface{}) {
		t.Helper()
		for _, link := range mustConversationTasks(t, ctx, store, convID) {
			if link.TaskID == taskID {
				require.Equal(t, want, link.Status, msgAndArgs...)
				return
			}
		}
		t.Fatalf("no conversation_task link for %s", taskID)
	}
	assertStatus(taskID, "completed")
	messages, err := store.ListConversationMessages(ctx, convID, 0, 50)
	require.NoError(t, err)
	var delivered bool
	for _, message := range messages {
		if message.Source == "task_result" && message.SourceMessageID == runID {
			delivered = true
		}
	}
	require.True(t, delivered, "the answer lands in the talk as a task_result message")

	// A stuck pre-fix link ('active' over a finished run, no delivery row)
	// heals on the continuation attempt instead of refusing forever.
	taskID2, runID2 := conversationLaunchIDs(convID, originID+"-stuck", "")
	origin2 := originID + "-stuck"
	_, _, err = store.AppendConversationMessage(ctx, &workspace.ConversationMessage{
		ID: origin2, ConversationID: convID, SenderType: "human", SenderID: owner,
		Source: "workspace_chat", Status: "completed", Content: json.RawMessage(`{"text":"ещё работа"}`),
	})
	require.NoError(t, err)
	require.NoError(t, store.ReserveConversationTask(ctx, conversation, origin2, workspace.Task{ID: taskID2, ProjectID: projectID, AgentID: agentID, Title: "Застрявшая", Prompt: "Цель"}, runID2, ""))
	require.NoError(t, store.ActivateMatrixConversationTask(ctx, convID, taskID2, runID2))
	require.NoError(t, store.CreateRun(ctx, &workspace.Run{ID: runID2, RunID: runID2, TaskID: taskID2, ProjectID: projectID, AgentID: agentID, Status: "completed", Answer: "Итог застрявшей"}))
	temporal.already = true
	amendOriginID := origin2 + "-amend"
	_, _, err = store.AppendConversationMessage(ctx, &workspace.ConversationMessage{
		ID: amendOriginID, ConversationID: convID, SenderType: "human", SenderID: owner,
		Source: "workspace_chat", Status: "completed", Content: json.RawMessage(`{"text":"доделай пуш"}`),
	})
	require.NoError(t, err)
	_, err = launcher.AmendBackgroundTask(ctx, conversation, workspace.ConversationMessage{
		ID: amendOriginID, ConversationID: convID, SenderType: "human", SenderID: owner,
	}, taskID2, "доделай пуш")
	require.NoError(t, err, "the continuation over a healed link proceeds")
	assertStatus(taskID2, "active", "the amend flips the healed link to its new run")
	amendRunID := matrixContinuationRunID(taskID2, amendOriginID)
	status, err = store.ConversationOutboxStatus(ctx, convID, "task-result-"+amendRunID)
	require.NoError(t, err)
	require.Equal(t, "pending", status, "the amend reserves its own delivery promise")
}

func mustConversationTasks(t *testing.T, ctx context.Context, store *workspace.Store, convID string) []workspace.ConversationTask {
	t.Helper()
	links, err := store.ListConversationTasks(ctx, convID)
	require.NoError(t, err)
	return links
}

// signalTemporalStub records the kernel.user_note signals of the Run
// Instruction path and answers with the production fault modes — a workflow
// that is gone (the run finished and closed) or a transport failure.
type signalRecord struct {
	workflowID string
	signal     string
}

type signalTemporalStub struct {
	client.Client
	mu       sync.Mutex
	signals  []signalRecord
	notes    []agent.UserNote
	notFound bool
	err      error
}

func (s *signalTemporalStub) SignalWorkflow(_ context.Context, workflowID, _ string, signal string, arg interface{}) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.signals = append(s.signals, signalRecord{workflowID: workflowID, signal: signal})
	if note, ok := arg.(agent.UserNote); ok {
		s.notes = append(s.notes, note)
	}
	if s.notFound {
		return &serviceerror.NotFound{}
	}
	return s.err
}

// TestLiveConversationRunInstruction pins the explicit Run Instruction
// (docs/conversation-runtime-improvement.md §3.2/§8): the run is resolved
// inside THIS conversation, a live run gets the kernel.user_note signal plus
// the traced run.user_note journal event, a finished run answers stale, and a
// foreign or unknown run is not found — never a signal.
func TestLiveConversationRunInstruction(t *testing.T) {
	store, db := liveDiagStore(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, agentID, projectID := "instruct-user-"+suffix, "instruct-agent-"+suffix, "instruct-project-"+suffix
	convID, foreignConvID := "instruct-conv-"+suffix, "instruct-conv-other-"+suffix

	_, err := db.ExecContext(ctx, `INSERT INTO workspace_user (id, name, role, active) VALUES ($1, 'Instruct owner', 'admin', true)`, owner)
	require.NoError(t, err)
	require.NoError(t, store.CreateAgent(ctx, &workspace.Agent{ID: agentID, Name: "Instruct executor", Model: "instruct-model", Provider: "instruct-test", Enabled: true}))
	require.NoError(t, store.CreateProject(ctx, &workspace.Project{ID: projectID, Name: "Instruct", DefaultAgentID: agentID, IntakeEnabled: true}))
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{ID: convID, OwnerID: owner, AgentID: "lead"}))
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{ID: foreignConvID, OwnerID: owner, AgentID: "lead"}))
	t.Cleanup(func() {
		for _, id := range []string{convID, foreignConvID} {
			for _, stmt := range []string{
				`DELETE FROM conversation_task WHERE conversation_id=$1`,
				`DELETE FROM conversation_turn WHERE conversation_id=$1`,
				`DELETE FROM conversation_message WHERE conversation_id=$1`,
				`DELETE FROM conversation WHERE id=$1`,
			} {
				_, _ = db.ExecContext(ctx, stmt, id)
			}
		}
		for _, stmt := range []string{
			`DELETE FROM workspace_run WHERE project_id=$1`,
			`DELETE FROM workspace_task WHERE project_id=$1`,
			`DELETE FROM workspace_project WHERE id=$1`,
		} {
			_, _ = db.ExecContext(ctx, stmt, projectID)
		}
		_, _ = db.ExecContext(ctx, `DELETE FROM workspace_agent WHERE id=$1`, agentID)
		_, _ = db.ExecContext(ctx, `DELETE FROM workspace_user WHERE id=$1`, owner)
	})

	temporal := &signalTemporalStub{}
	outbox := &captureConversationOutbox{}
	launcher := &conversationTaskLauncher{
		ws: store, temporal: temporal, events: outbox,
		sourceID: "live-instruct", taskQueue: "test-task-queue", log: slog.Default(),
	}
	conversation := workspace.Conversation{ID: convID, OwnerID: owner, AgentID: "lead"}
	origin := workspace.ConversationMessage{ID: "instruct-origin-" + suffix, ConversationID: convID, SenderType: "human", SenderID: owner}

	// seed reserves one task of this conversation with a run in the given
	// stored status, plus (optionally) a task of another conversation.
	seed := func(taskID, runID, status string) workspace.Task {
		t.Helper()
		task := workspace.Task{ID: taskID, ProjectID: projectID, AgentID: agentID, Title: "Диагностика", Prompt: "Цель"}
		require.NoError(t, store.ReserveConversationTask(ctx, conversation, origin.ID, task, runID, ""))
		require.NoError(t, store.ActivateMatrixConversationTask(ctx, convID, taskID, runID))
		require.NoError(t, store.CreateRun(ctx, &workspace.Run{ID: runID, RunID: runID, TaskID: taskID, ProjectID: projectID, AgentID: agentID, Status: status}))
		return task
	}
	liveTask, liveRun := "instruct-task-live-"+suffix, "instruct-run-live-"+suffix
	seed(liveTask, liveRun, "started")
	doneTask, doneRun := "instruct-task-done-"+suffix, "instruct-run-done-"+suffix
	seed(doneTask, doneRun, "completed")
	foreignTask, foreignRun := "instruct-task-foreign-"+suffix, "instruct-run-foreign-"+suffix
	foreignOrigin := workspace.ConversationMessage{ID: "instruct-origin-other-" + suffix, ConversationID: foreignConvID, SenderType: "human", SenderID: owner}
	require.NoError(t, store.ReserveConversationTask(ctx, workspace.Conversation{ID: foreignConvID, OwnerID: owner}, foreignOrigin.ID,
		workspace.Task{ID: foreignTask, ProjectID: projectID, AgentID: agentID, Title: "Чужая", Prompt: "Цель"}, foreignRun, ""))
	require.NoError(t, store.CreateRun(ctx, &workspace.Run{ID: foreignRun, RunID: foreignRun, TaskID: foreignTask, ProjectID: projectID, AgentID: agentID, Status: "started"}))

	// A running run of THIS conversation: the signal rides the existing
	// kernel.user_note boundary with the stable workflow id, and the journal
	// carries the conversation trace (§8.2).
	result, err := launcher.AddRunInstruction(ctx, conversation, origin, liveRun, "  проверь также persistence  ")
	require.NoError(t, err)
	require.True(t, result.Accepted)
	require.Equal(t, liveRun, result.RunID)
	require.Equal(t, liveTask, result.TaskID)
	require.Equal(t, "started", result.Status)
	temporal.mu.Lock()
	require.Len(t, temporal.signals, 1)
	require.Equal(t, workflowIDFor("live-instruct", projectID, liveRun), temporal.signals[0].workflowID)
	require.Equal(t, agent.UserNoteSignal, temporal.signals[0].signal)
	require.Equal(t, agent.UserNote{MessageID: origin.ID, Text: "проверь также persistence", ActorID: owner}, temporal.notes[0])
	temporal.mu.Unlock()
	event, found := outbox.last(liveTask)
	require.True(t, found, "the instruction is journaled as run.user_note")
	require.Equal(t, "run.user_note", event.Type)
	require.Equal(t, liveRun, event.Context.Run)
	require.Equal(t, convID, event.Data["conversation_id"])
	require.Equal(t, origin.ID, event.Data["message_id"])
	require.Equal(t, liveTask, event.Data["task_id"])
	require.Equal(t, "signalled", event.Data["delivery"])

	// A finished run is the domain «stale» — no signal, the conversation agent offers a continuation.
	_, err = launcher.AddRunInstruction(ctx, conversation, origin, doneRun, "ещё")
	require.ErrorIs(t, err, ErrRunNotActive)

	// A run of another conversation and an unknown run are not found — never
	// a signal to somebody else's executor.
	_, err = launcher.AddRunInstruction(ctx, conversation, origin, foreignRun, "ещё")
	require.ErrorIs(t, err, workspace.ErrNotFound)
	_, err = launcher.AddRunInstruction(ctx, conversation, origin, "instruct-run-unknown-"+suffix, "ещё")
	require.ErrorIs(t, err, workspace.ErrNotFound)

	// The owner's own message is the actor — a foreign or agent origin refuses.
	_, err = launcher.AddRunInstruction(ctx, conversation,
		workspace.ConversationMessage{ID: "x", ConversationID: convID, SenderType: "human", SenderID: "someone-else"}, liveRun, "ещё")
	require.Error(t, err)
	_, err = launcher.AddRunInstruction(ctx, conversation,
		workspace.ConversationMessage{ID: origin.ID, ConversationID: foreignConvID, SenderType: "human", SenderID: owner}, liveRun, "ещё")
	require.Error(t, err)

	// A workflow that is gone (terminal and closed) is stale, not accepted —
	// and the journal records the failed delivery (§8.2).
	temporal.notFound = true
	_, err = launcher.AddRunInstruction(ctx, conversation, origin, liveRun, "ещё")
	require.ErrorIs(t, err, ErrRunNotActive)
	event, found = outbox.last(liveTask)
	require.True(t, found)
	require.Equal(t, "failed", event.Data["delivery"])
	require.NotEmpty(t, event.Data["delivery_error"])
	temporal.mu.Lock()
	require.Len(t, temporal.signals, 2, "refusals before the signal never reached Temporal")
	temporal.mu.Unlock()
}
