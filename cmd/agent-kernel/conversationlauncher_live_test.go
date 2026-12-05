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
		taskID, runID := conversationLaunchIDs(convID, originID)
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

func mustConversationTasks(t *testing.T, ctx context.Context, store *workspace.Store, convID string) []workspace.ConversationTask {
	t.Helper()
	links, err := store.ListConversationTasks(ctx, convID)
	require.NoError(t, err)
	return links
}
