package main

// Tests for delegation (audit §7.4): the fake-store pattern from
// workos_test.go — delegate-human's inbox hand-off with accept/reject side
// effects, delegate-agent's execution unit, and the run-reconciliation sweep.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func countEventKind(store *fakeWorkOSStore, taskID, kind string) int {
	store.mu.Lock()
	defer store.mu.Unlock()
	n := 0
	for _, e := range store.events {
		if e.TaskID == taskID && e.Kind == kind {
			n++
		}
	}
	return n
}

// workTaskDelegationWire is the derived delegation slice of the task JSON.
type workTaskDelegationWire struct {
	Kind            string `json:"kind"`
	UserID          string `json:"user_id"`
	Name            string `json:"name"`
	Status          string `json:"status"`
	AgentID         string `json:"agent_id"`
	WorkspaceTaskID string `json:"workspace_task_id"`
	ExpectedResult  string `json:"expected_result"`
}

type workTaskWire struct {
	workspace.WorkTask
	Delegation *workTaskDelegationWire `json:"delegation"`
}

type workTaskResponse struct {
	Task workTaskWire `json:"task"`
}

// ---- delegate-human (§7.4) ----

func TestWorkDelegateHumanAccept(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"Отправить отчёт клиенту"}`)
	var created workTaskResponse
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	status, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/delegate-human",
		`{"user_id":"writer","expected_result":"письмо клиенту","expected_at":"2026-12-10T18:00:00Z","note":"сегодня же"}`)
	require.Equal(t, 201, status, body)
	var delegated struct {
		Item workspace.WorkInboxItem `json:"item"`
		Task workTaskWire            `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &delegated))

	// The offer lands in the TARGET's inbox as a ready delegation_offer.
	require.Equal(t, "writer", delegated.Item.UserID)
	require.Equal(t, "delegation_offer", delegated.Item.Classification)
	require.Equal(t, workspace.WorkInboxProposalReady, delegated.Item.State)
	require.Equal(t, "task", delegated.Item.SourceKind)
	require.Equal(t, id, delegated.Item.SourceRef)
	require.Equal(t, id, delegated.Item.GroupKey)
	require.Contains(t, delegated.Item.Text, "Вам передают задачу")
	require.Contains(t, delegated.Item.Text, "сегодня же")
	proposal := decodeWorkProposal(delegated.Item.Proposal)
	require.Equal(t, id, proposal.DedupeTaskID)
	require.Equal(t, "writer", proposal.Task.OwnerID)
	require.Equal(t, "ready", proposal.Task.Status)
	require.NotNil(t, proposal.Task.Expectation)
	require.Equal(t, "письмо клиенту", proposal.Task.Expectation.ExpectedResult)
	require.NotEmpty(t, proposal.Fields)
	require.Equal(t, "user", proposal.Fields[0].Source)

	// The task waits on the answer and keeps the initiator as owner.
	require.Equal(t, "waiting", delegated.Task.Status)
	require.Equal(t, "reader", delegated.Task.OwnerID)
	require.NotNil(t, delegated.Task.Expectation)
	require.Equal(t, "письмо клиенту", delegated.Task.Expectation.ExpectedResult)
	require.NotNil(t, delegated.Task.Delegation)
	require.Equal(t, "human", delegated.Task.Delegation.Kind)
	require.Equal(t, "writer", delegated.Task.Delegation.UserID)
	require.Equal(t, "pending", delegated.Task.Delegation.Status)
	require.Contains(t, store.eventKinds(id), "task.delegated")
	require.Contains(t, store.eventKinds(id), "task.status_changed")

	// The target sees the offer in their inbox.
	status, body = workGet(t, server, "writertoken", "/v1/dashboard/inbox")
	require.Equal(t, 200, status, body)
	var inbox struct {
		Items []workspace.WorkInboxItem `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &inbox))
	found := false
	for _, item := range inbox.Items {
		if item.ID == delegated.Item.ID {
			found = true
		}
	}
	require.True(t, found)

	// Accept transfers ownership (created_by stays the initiator) and marks
	// the delegation accepted.
	status, body = workPost(t, server, "writertoken", "/v1/dashboard/inbox/"+delegated.Item.ID+"/accept", `{}`)
	require.Equal(t, 200, status, body)
	var accepted workTaskResponse
	require.NoError(t, json.Unmarshal([]byte(body), &accepted))
	require.Equal(t, "writer", accepted.Task.OwnerID)
	require.Equal(t, "reader", accepted.Task.CreatedBy)
	require.Equal(t, "ready", accepted.Task.Status)
	require.NotNil(t, accepted.Task.Delegation)
	require.Equal(t, "accepted", accepted.Task.Delegation.Status)
	require.Contains(t, store.eventKinds(id), "task.assigned")

	// Validation: unknown or self targets are refused.
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/delegate-human", `{"user_id":"reader"}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/delegate-human", `{"user_id":"ghost"}`)
	require.Equal(t, 422, status)
}

// TestWorkDelegateHumanSurvivesHistoryLoss is a regression: the human target
// used to live ONLY in the `task.delegated` event, so delegationView read it
// from the newest 100 events — on a busy task that event falls out of the
// window and the card shows «передано: —». The target is now stored on the
// row; the name is resolved from the user directory.
func TestWorkDelegateHumanSurvivesHistoryLoss(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"Подготовить презентацию"}`)
	var created workTaskResponse
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	status, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/delegate-human",
		`{"user_id":"writer","expected_result":"слайды к среде"}`)
	require.Equal(t, 201, status, body)

	// The target is resolved to a name, not left as a bare id.
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/tasks/"+id)
	require.Equal(t, 200, status, body)
	var fetched workTaskResponse
	require.NoError(t, json.Unmarshal([]byte(body), &fetched))
	require.NotNil(t, fetched.Task.Delegation)
	require.Equal(t, "human", fetched.Task.Delegation.Kind)
	require.Equal(t, "writer", fetched.Task.Delegation.UserID)
	require.Equal(t, "Мария", fetched.Task.Delegation.Name)
	require.Equal(t, "pending", fetched.Task.Delegation.Status)

	// Wipe the event history: the target must survive on the row alone.
	store.mu.Lock()
	kept := make([]workspace.WorkTaskEvent, 0, len(store.events))
	for _, e := range store.events {
		if e.TaskID != id {
			kept = append(kept, e)
		}
	}
	store.events = kept
	store.mu.Unlock()

	status, body = workGet(t, server, "readertoken", "/v1/dashboard/tasks/"+id)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &fetched))
	require.NotNil(t, fetched.Task.Delegation)
	require.Equal(t, "writer", fetched.Task.Delegation.UserID)
	require.Equal(t, "Мария", fetched.Task.Delegation.Name)
}

func TestWorkDelegateHumanReject(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"Проверить договор"}`)
	var created workTaskResponse
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	status, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/delegate-human",
		`{"user_id":"writer","expected_result":"правки в договоре"}`)
	require.Equal(t, 201, status, body)
	var delegated struct {
		Item workspace.WorkInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &delegated))

	status, body = workPost(t, server, "writertoken", "/v1/dashboard/inbox/"+delegated.Item.ID+"/reject",
		`{"reason":"нет времени"}`)
	require.Equal(t, 200, status, body)

	// The task returns to ready with the expectation cleared and the outcome
	// recorded as delegation rejected.
	task := getWorkTask(t, server, "readertoken", id)
	require.Equal(t, "ready", task.Status)
	require.Nil(t, task.Expectation)
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/tasks/"+id)
	require.Equal(t, 200, status, body)
	var fetched workTaskResponse
	require.NoError(t, json.Unmarshal([]byte(body), &fetched))
	require.NotNil(t, fetched.Task.Delegation)
	require.Equal(t, "rejected", fetched.Task.Delegation.Status)
	require.Contains(t, store.eventKinds(id), "task.updated")
}

// ---- delegate-agent (§7.4) ----

func TestWorkDelegateAgentAndSweep(t *testing.T) {
	store := newFakeWorkOSStore()
	store.execProjects["pr-1"] = workspace.Project{ID: "pr-1", Name: "Рабочий проект"}
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks",
		`{"title":"Исследовать рынок","project_id":"pr-1","description":"краткий обзор","source_refs":[{"kind":"chat","ref":"m-1","title":"сообщение"}]}`)
	var created workTaskResponse
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	// Validation: mode vocabulary and project resolution.
	status, _ := workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/delegate-agent",
		`{"agent_id":"agent-1","mode":"dance"}`)
	require.Equal(t, 422, status)
	_, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"Без проекта"}`)
	var bare workTaskResponse
	require.NoError(t, json.Unmarshal([]byte(body), &bare))
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+bare.Task.ID+"/delegate-agent",
		`{"agent_id":"agent-1","mode":"execute"}`)
	require.Equal(t, 422, status)
	require.Contains(t, body, "проект не выбран")
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/delegate-agent",
		`{"agent_id":"agent-1","mode":"execute","project_id":"no-such"}`)
	require.Equal(t, 404, status)

	// The execution unit is created exactly like eventtriggers.go does.
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/delegate-agent",
		`{"agent_id":"agent-1","mode":"research","prompt":"с фокусом на безопасность","expected_result":"записка"}`)
	require.Equal(t, 201, status, body)
	var delegated struct {
		Delegation      workTaskDelegationWire `json:"delegation"`
		WorkspaceTaskID string                 `json:"workspace_task_id"`
		ProjectID       string                 `json:"project_id"`
		AgentID         string                 `json:"agent_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &delegated))
	require.NotEmpty(t, delegated.WorkspaceTaskID)
	require.Equal(t, "pr-1", delegated.ProjectID)
	require.Equal(t, "agent-1", delegated.AgentID)
	require.Equal(t, "agent", delegated.Delegation.Kind)
	require.Equal(t, "pending", delegated.Delegation.Status)
	require.Equal(t, delegated.WorkspaceTaskID, delegated.Delegation.WorkspaceTaskID)

	execTask, ok := store.execTasks[delegated.WorkspaceTaskID]
	require.True(t, ok)
	require.Equal(t, "Исследовать рынок", execTask.Title)
	require.Equal(t, "agent-1", execTask.AgentID)
	require.Contains(t, execTask.Prompt, "Исследуй")
	require.Contains(t, execTask.Prompt, "Исследовать рынок")
	require.Contains(t, execTask.Prompt, "краткий обзор")
	require.Contains(t, execTask.Prompt, "chat m-1")
	require.Contains(t, execTask.Prompt, "с фокусом на безопасность")

	task := getWorkTask(t, server, "readertoken", id)
	require.Equal(t, "in_progress", task.Status)
	require.NotNil(t, task.Delegation)
	require.Equal(t, "agent", task.Delegation.Kind)
	require.Equal(t, delegated.WorkspaceTaskID, task.Delegation.WorkspaceTaskID)
	require.Contains(t, store.eventKinds(id), "task.delegated")

	// Sweep: one successful run → review + agent.result_available.
	store.runs[delegated.WorkspaceTaskID] = []workspace.Run{
		{ID: "r1", RunID: "run-1", TaskID: delegated.WorkspaceTaskID, Status: "succeeded", UpdatedAt: time.Now().UTC()},
	}
	SweepDelegations(context.Background(), testLogger(), store)
	task = getWorkTask(t, server, "readertoken", id)
	require.Equal(t, "review", task.Status)
	require.NotNil(t, task.Expectation)
	require.Equal(t, "проверить результат агента", task.Expectation.ExpectedResult)
	require.Equal(t, 1, countEventKind(store, id, "agent.result_available"))
	var fetched workTaskResponse
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/tasks/"+id)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &fetched))
	require.Equal(t, "result_ready", fetched.Task.Delegation.Status)

	// Idempotent: the same run set is never swept twice.
	store.mu.Lock()
	store.tasks[id].Status = workspace.WorkStatusInProgress
	store.mu.Unlock()
	SweepDelegations(context.Background(), testLogger(), store)
	require.Equal(t, 1, countEventKind(store, id, "agent.result_available"))
	require.Equal(t, "in_progress", getWorkTask(t, server, "readertoken", id).Status)

	// Sweep: all runs failed → blocked with the last error as the blocker.
	_, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks",
		`{"title":"Вторая задача","project_id":"pr-1"}`)
	var second workTaskResponse
	require.NoError(t, json.Unmarshal([]byte(body), &second))
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+second.Task.ID+"/delegate-agent",
		`{"agent_id":"agent-1","mode":"execute"}`)
	require.Equal(t, 201, status, body)
	var secondDelegated struct {
		WorkspaceTaskID string `json:"workspace_task_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &secondDelegated))
	now := time.Now().UTC()
	store.runs[secondDelegated.WorkspaceTaskID] = []workspace.Run{
		{ID: "r3", RunID: "run-3", TaskID: secondDelegated.WorkspaceTaskID, Status: "cancelled", UpdatedAt: now.Add(-time.Minute)},
		{ID: "r2", RunID: "run-2", TaskID: secondDelegated.WorkspaceTaskID, Status: "failed", Error: "boom: план упал", UpdatedAt: now},
	}
	SweepDelegations(context.Background(), testLogger(), store)
	blocked := getWorkTask(t, server, "readertoken", second.Task.ID)
	require.Equal(t, "blocked", blocked.Status)
	require.NotNil(t, blocked.Expectation)
	require.Contains(t, blocked.Expectation.Blocker, "boom: план упал")
	require.Equal(t, 1, countEventKind(store, second.Task.ID, "task.blocked"))
	SweepDelegations(context.Background(), testLogger(), store)
	require.Equal(t, 1, countEventKind(store, second.Task.ID, "task.blocked"))

	// A run still going is never reconciled.
	_, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks",
		`{"title":"Третья задача","project_id":"pr-1"}`)
	var third workTaskResponse
	require.NoError(t, json.Unmarshal([]byte(body), &third))
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+third.Task.ID+"/delegate-agent",
		`{"agent_id":"agent-1","mode":"execute"}`)
	require.Equal(t, 201, status, body)
	var thirdDelegated struct {
		WorkspaceTaskID string `json:"workspace_task_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &thirdDelegated))
	store.runs[thirdDelegated.WorkspaceTaskID] = []workspace.Run{
		{ID: "r4", RunID: "run-4", TaskID: thirdDelegated.WorkspaceTaskID, Status: "running", UpdatedAt: time.Now().UTC()},
	}
	SweepDelegations(context.Background(), testLogger(), store)
	running := getWorkTask(t, server, "readertoken", third.Task.ID)
	require.Equal(t, "in_progress", running.Status)
	require.Zero(t, countEventKind(store, third.Task.ID, "agent.result_available"))
	require.Zero(t, countEventKind(store, third.Task.ID, "task.blocked"))

	// Finished tasks are never touched by the sweep.
	store.mu.Lock()
	store.tasks[second.Task.ID].Status = workspace.WorkStatusDone
	store.runs[secondDelegated.WorkspaceTaskID] = []workspace.Run{
		{ID: "r5", RunID: "run-5", TaskID: secondDelegated.WorkspaceTaskID, Status: "succeeded", UpdatedAt: time.Now().UTC()},
	}
	store.mu.Unlock()
	SweepDelegations(context.Background(), testLogger(), store)
	done := getWorkTask(t, server, "readertoken", second.Task.ID)
	require.Equal(t, "done", done.Status)
	require.Zero(t, countEventKind(store, second.Task.ID, "agent.result_available"))
}

// ---- suggest-participants (§7.4) ----

func TestWorkSuggestParticipants(t *testing.T) {
	store := newFakeWorkOSStore()
	proposal := &WorkProposal{
		Links: WorkProposalLinks{Participants: []WorkProposalParticipant{
			{UserID: "writer", Role: "reviewer", Reason: "проверяет тексты", Confidence: "high"},
			{UserID: "ghost", Role: "contributor", Reason: "нет такого человека", Confidence: "low"},
		}},
	}
	server := newWorkOSServer(t, store, stubAnalyzer(proposal, "task", nil))
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"Обновить документацию"}`)
	var created workTaskResponse
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	status, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/suggest-participants", `{}`)
	require.Equal(t, 200, status, body)
	var resp struct {
		Proposal struct {
			Participants []WorkProposalParticipant `json:"participants"`
		} `json:"proposal"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	require.Len(t, resp.Proposal.Participants, 1) // unknown people are filtered
	require.Equal(t, "writer", resp.Proposal.Participants[0].UserID)
	require.Equal(t, "Мария", resp.Proposal.Participants[0].Name)
	require.Equal(t, "reviewer", resp.Proposal.Participants[0].Role)

	// Read-only: the task row and its participants are untouched.
	participants, err := store.ListWorkTaskParticipants(context.Background(), id)
	require.NoError(t, err)
	require.Empty(t, participants)
	task := getWorkTask(t, server, "readertoken", id)
	require.Equal(t, "ready", task.Status)
	require.Empty(t, strings.TrimSpace(task.Description))
}
