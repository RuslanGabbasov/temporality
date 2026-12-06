package main

// Tests for the Desktop inbox surface (§3.4): intake, the read projection of
// the supervisor inbox and the triage state machine over the workOS КА.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

// ---- intake ----

func TestDesktopInboxCreate(t *testing.T) {
	store := newFakeDesktopStore()
	events := &fakeDesktopEvents{}
	server := newDesktopServer(t, store, events, nil)
	defer server.Close()

	status, body := workPost(t, server, "readertoken", "/v1/desktop/inbox",
		`{"text":"Позвонить в типографию","source_kind":"email","source_ref":"msg-1","source_title":"Письмо"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Item desktopInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	item := created.Item
	require.True(t, len(item.ID) > 3 && item.ID[:3] == "wi-", item.ID)
	require.Equal(t, "Позвонить в типографию", item.Title)
	require.Equal(t, "Позвонить в типографию", item.Body)
	require.Equal(t, "email", item.SourceKind)
	require.Equal(t, "msg-1", item.SourceRef)
	require.Equal(t, "new", item.State)
	require.Equal(t, "", item.Classification) // no analysis yet — the proposal comes later
	require.False(t, item.ReceivedAt.IsZero())

	ev, ok := events.last("inbox.created")
	require.True(t, ok)
	require.Equal(t, item.ID, ev.Context.Task)

	// A multi-line capture titles after its first line and keeps the whole text.
	status, body = workPost(t, server, "readertoken", "/v1/desktop/inbox",
		`{"text":"Первая строка\nВторая строка"}`)
	require.Equal(t, 201, status, body)
	var multi struct {
		Item desktopInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &multi))
	require.Equal(t, "Первая строка", multi.Item.Title)
	require.Equal(t, "Первая строка\nВторая строка", multi.Item.Body)
	require.Equal(t, "manual", multi.Item.SourceKind)
}

func TestDesktopInboxCreateValidation(t *testing.T) {
	store := newFakeDesktopStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	status, _ := workPost(t, server, "readertoken", "/v1/desktop/inbox", `{"text":"  "}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/inbox", `{not json`)
	require.Equal(t, 400, status)
	status, _ = workPost(t, server, "", "/v1/desktop/inbox", `{"text":"x"}`)
	require.Equal(t, 401, status)
}

// ---- read projection ----

func TestDesktopInboxSnapshotMapping(t *testing.T) {
	store := newFakeDesktopStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	proposal := WorkProposal{
		Task: WorkProposalTask{Title: "Сдать отчёт", Deadline: "2026-12-10"},
		Fields: []WorkProposalField{
			{Field: "obligation", Value: "Сдать отчёт", Source: "model", Confidence: "high"},
			{Field: "deadline", Value: "2026-12-10", Source: "model", Confidence: "medium"},
		},
		Links: WorkProposalLinks{
			ProjectID:    "proj-1",
			Participants: []WorkProposalParticipant{{UserID: "writer", Name: "Мария", Confidence: "high"}},
		},
	}
	raw, err := json.Marshal(proposal)
	require.NoError(t, err)
	decided := time.Now().UTC()
	items := []*workspace.WorkInboxItem{
		{ID: "wi-1", UserID: "reader", Text: "Новое", State: workspace.WorkInboxProcessing},
		{ID: "wi-2", UserID: "reader", Text: "Надо сдать отчёт", State: workspace.WorkInboxProposalReady,
			Classification: "commitment", Proposal: raw},
		{ID: "wi-3", UserID: "reader", Text: "Готово", State: workspace.WorkInboxApplied,
			AppliedTaskID: "task-9", DecidedAt: &decided},
		{ID: "wi-4", UserID: "reader", Text: "Мусор", State: workspace.WorkInboxRejected},
		{ID: "wi-5", UserID: "reader", Text: "Позже", State: workspace.WorkInboxDeferred},
		{ID: "wi-6", UserID: "writer", Text: "Чужое", State: workspace.WorkInboxProcessing},
	}
	for _, item := range items {
		require.NoError(t, store.CreateWorkInboxItem(context.Background(), item))
	}

	status, body := workGet(t, server, "readertoken", "/v1/desktop/state")
	require.Equal(t, 200, status, body)
	var snapshot desktopStateSnapshot
	require.NoError(t, json.Unmarshal([]byte(body), &snapshot))

	byID := map[string]desktopInboxItem{}
	for _, item := range snapshot.Inbox {
		byID[item.ID] = item
	}
	require.Len(t, byID, 5) // wi-6 belongs to another user
	require.Equal(t, "new", byID["wi-1"].State)
	require.Equal(t, "triaging", byID["wi-2"].State)
	require.Equal(t, "processed", byID["wi-3"].State)
	require.Equal(t, "task-9", byID["wi-3"].ExtractedTaskID)
	require.Equal(t, "dismissed", byID["wi-4"].State)
	require.Equal(t, "triaging", byID["wi-5"].State) // deferred stays open

	// The classification and the proposal drive the triage hints.
	hints := map[string]desktopTriageHint{}
	for _, hint := range byID["wi-2"].TriageHints {
		hints[hint.Kind] = hint
	}
	require.Equal(t, "commitment", hints["type"].Value)
	require.Equal(t, "Сдать отчёт", hints["obligation"].Value)
	require.NotNil(t, hints["obligation"].Confidence)
	require.InDelta(t, 0.9, float64(*hints["obligation"].Confidence), 0.0001)
	require.NotNil(t, hints["deadline"].DueAt)
	require.Equal(t, "2026-12-10", hints["deadline"].DueAt.UTC().Format("2006-01-02"))
	require.Equal(t, "proj-1", hints["project"].Value)
	require.Equal(t, "Мария", hints["person"].Value)
}

// ---- triage: accept ----

func TestDesktopInboxTriageAccept(t *testing.T) {
	store := newFakeDesktopStore()
	events := &fakeDesktopEvents{}
	server := newDesktopServer(t, store, events, nil)
	defer server.Close()

	proposal := WorkProposal{
		Task:  WorkProposalTask{Title: "Сдать отчёт", Priority: "high", Deadline: "2026-12-10", ProjectID: "proj-1"},
		Links: WorkProposalLinks{ProjectID: "proj-1"},
	}
	raw, err := json.Marshal(proposal)
	require.NoError(t, err)
	require.NoError(t, store.CreateWorkInboxItem(context.Background(), &workspace.WorkInboxItem{
		ID: "wi-1", UserID: "reader", Text: "Надо сдать отчёт до пятницы",
		State: workspace.WorkInboxProposalReady, Proposal: raw,
	}))

	status, body := workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-1/triage", `{"action":"accept"}`)
	require.Equal(t, 200, status, body)
	var accepted struct {
		Item desktopInboxItem `json:"item"`
		Task *desktopTask     `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &accepted))
	require.NotNil(t, accepted.Task)
	require.Equal(t, "Сдать отчёт", accepted.Task.Title)
	require.Equal(t, "planned", accepted.Task.Status)
	require.Equal(t, "high", accepted.Task.Priority)
	require.NotNil(t, accepted.Task.DueAt)
	taskID := accepted.Task.ID
	require.Equal(t, taskID, accepted.Item.ExtractedTaskID)
	require.Equal(t, "processed", accepted.Item.State)

	// The proposal became a real work row carrying the item as its source.
	stored, err := store.GetWorkTask(context.Background(), taskID)
	require.NoError(t, err)
	require.Equal(t, "proj-1", stored.ProjectID)
	require.Len(t, stored.SourceRefs, 1)
	require.Equal(t, "inbox", stored.SourceRefs[0].Kind)
	require.Equal(t, "wi-1", stored.SourceRefs[0].Ref)
	require.Contains(t, store.eventKinds(taskID), "task.created")

	types := events.types()
	require.Contains(t, types, "task.created")
	require.Contains(t, types, "inbox.triaged")

	// Accepting again is idempotent: the same task comes back.
	status, body = workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-1/triage", `{"action":"accept"}`)
	require.Equal(t, 200, status, body)
	var again struct {
		Item desktopInboxItem `json:"item"`
		Task *desktopTask     `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &again))
	require.NotNil(t, again.Task)
	require.Equal(t, taskID, again.Task.ID)

	// An empty proposal has no task to apply — the user gets a clear refusal.
	require.NoError(t, store.CreateWorkInboxItem(context.Background(), &workspace.WorkInboxItem{
		ID: "wi-2", UserID: "reader", Text: "Без разбора", State: workspace.WorkInboxProcessing,
	}))
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-2/triage", `{"action":"accept"}`)
	require.Equal(t, 422, status)
}

func TestDesktopInboxTriageAcceptDedupe(t *testing.T) {
	store := newFakeDesktopStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	require.NoError(t, store.CreateWorkTask(context.Background(), &workspace.WorkTask{
		ID: "task-exist", Title: "Сдать отчёт", Status: workspace.WorkStatusReady, Priority: "medium",
		OwnerID: "reader", CreatedBy: "reader",
	}))
	proposal := WorkProposal{
		Task:         WorkProposalTask{Title: "Сдать отчёт"},
		DedupeTaskID: "task-exist",
	}
	raw, err := json.Marshal(proposal)
	require.NoError(t, err)
	require.NoError(t, store.CreateWorkInboxItem(context.Background(), &workspace.WorkInboxItem{
		ID: "wi-1", UserID: "reader", Text: "Отчёт, похоже, уже есть",
		State: workspace.WorkInboxProposalReady, Proposal: raw,
	}))

	status, body := workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-1/triage", `{"action":"accept"}`)
	require.Equal(t, 200, status, body)
	var accepted struct {
		Item desktopInboxItem `json:"item"`
		Task *desktopTask     `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &accepted))
	require.NotNil(t, accepted.Task)
	require.Equal(t, "task-exist", accepted.Task.ID)
	require.Equal(t, "task-exist", accepted.Item.ExtractedTaskID)
	require.Len(t, store.tasks, 1) // no duplicate row was created
	stored, err := store.GetWorkTask(context.Background(), "task-exist")
	require.NoError(t, err)
	require.Len(t, stored.SourceRefs, 1)
	require.Equal(t, "wi-1", stored.SourceRefs[0].Ref)
}

func TestDesktopInboxTriageRejectDelegationOffer(t *testing.T) {
	store := newFakeDesktopStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	require.NoError(t, store.CreateWorkTask(context.Background(), &workspace.WorkTask{
		ID: "task-offer", Title: "Переданная", Status: workspace.WorkStatusWaiting, Priority: "medium",
		OwnerID: "writer", CreatedBy: "writer",
	}))
	proposal := WorkProposal{DedupeTaskID: "task-offer"}
	raw, err := json.Marshal(proposal)
	require.NoError(t, err)
	require.NoError(t, store.CreateWorkInboxItem(context.Background(), &workspace.WorkInboxItem{
		ID: "wi-1", UserID: "reader", Text: "Вам передают задачу", Classification: "delegation_offer",
		State: workspace.WorkInboxProposalReady, Proposal: raw, SourceRef: "task-offer",
	}))

	status, body := workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-1/triage", `{"action":"reject"}`)
	require.Equal(t, 200, status, body)
	var rejected struct {
		Item desktopInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &rejected))
	require.Equal(t, "dismissed", rejected.Item.State)

	// The rejected offer hands the task back: ready again, outcome in history.
	stored, err := store.GetWorkTask(context.Background(), "task-offer")
	require.NoError(t, err)
	require.Equal(t, workspace.WorkStatusReady, stored.Status)
	require.Nil(t, stored.Expectation)
	require.Contains(t, store.eventKinds("task-offer"), "task.updated")
}

// ---- triage: create_task ----

func TestDesktopInboxTriageCreateTask(t *testing.T) {
	store := newFakeDesktopStore()
	events := &fakeDesktopEvents{}
	server := newDesktopServer(t, store, events, nil)
	defer server.Close()

	require.NoError(t, store.CreateWorkInboxItem(context.Background(), &workspace.WorkInboxItem{
		ID: "wi-3", UserID: "reader", Text: "Строка первая\nСтрока вторая",
		State: workspace.WorkInboxProcessing,
	}))

	status, body := workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-3/triage", `{"action":"create_task"}`)
	require.Equal(t, 200, status, body)
	var created struct {
		Item desktopInboxItem `json:"item"`
		Task *desktopTask     `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.NotNil(t, created.Task)
	require.Equal(t, "Строка первая", created.Task.Title)
	require.Equal(t, "planned", created.Task.Status)
	require.Equal(t, created.Task.ID, created.Item.ExtractedTaskID)
	require.Equal(t, "processed", created.Item.State)
	stored, err := store.GetWorkTask(context.Background(), created.Task.ID)
	require.NoError(t, err)
	require.Equal(t, "Строка первая\nСтрока вторая", stored.Description)
	require.Equal(t, "wi-3", stored.SourceRefs[0].Ref)
	types := events.types()
	require.Contains(t, types, "task.created")
	require.Contains(t, types, "inbox.triaged")
}

func TestDesktopInboxTriageLinkExistingTask(t *testing.T) {
	store := newFakeDesktopStore()
	events := &fakeDesktopEvents{}
	server := newDesktopServer(t, store, events, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/desktop/tasks", `{"title":"Существующая"}`)
	var created struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.NoError(t, store.CreateWorkInboxItem(context.Background(), &workspace.WorkInboxItem{
		ID: "wi-4", UserID: "reader", Text: "Контекст для существующей", State: workspace.WorkInboxProcessing,
	}))

	status, body := workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-4/triage",
		`{"action":"create_task","task_id":"`+created.Task.ID+`"}`)
	require.Equal(t, 200, status, body)
	var linked struct {
		Item desktopInboxItem `json:"item"`
		Task *desktopTask     `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &linked))
	require.NotNil(t, linked.Task)
	require.Equal(t, created.Task.ID, linked.Task.ID)
	require.Equal(t, created.Task.ID, linked.Item.ExtractedTaskID)
	stored, err := store.GetWorkTask(context.Background(), created.Task.ID)
	require.NoError(t, err)
	require.Len(t, stored.SourceRefs, 1)
	require.Equal(t, "wi-4", stored.SourceRefs[0].Ref)
	require.Contains(t, store.eventKinds(created.Task.ID), "task.updated")
	require.Len(t, store.tasks, 1)
}

// ---- triage: decisions ----

func TestDesktopInboxTriageDecisions(t *testing.T) {
	store := newFakeDesktopStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	for _, id := range []string{"wi-5", "wi-6", "wi-7", "wi-8"} {
		require.NoError(t, store.CreateWorkInboxItem(context.Background(), &workspace.WorkInboxItem{
			ID: id, UserID: "reader", Text: "Что-то", State: workspace.WorkInboxProcessing,
		}))
	}

	// reject records the reason and is idempotent; a decided item is final.
	status, body := workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-5/triage",
		`{"action":"reject","reason":"не актуально"}`)
	require.Equal(t, 200, status, body)
	item, err := store.GetWorkInboxItem(context.Background(), "wi-5")
	require.NoError(t, err)
	require.Equal(t, workspace.WorkInboxRejected, item.State)
	require.Equal(t, "не актуально", item.Error)
	require.NotNil(t, item.DecidedAt)
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-5/triage", `{"action":"reject"}`)
	require.Equal(t, 200, status)
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-5/triage", `{"action":"accept"}`)
	require.Equal(t, 409, status)

	// defer keeps the item open with the requested date.
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-6/triage",
		`{"action":"defer","until":"2026-12-20"}`)
	require.Equal(t, 200, status)
	item, err = store.GetWorkInboxItem(context.Background(), "wi-6")
	require.NoError(t, err)
	require.Equal(t, workspace.WorkInboxDeferred, item.State)
	require.Equal(t, "2026-12-20", item.Error)

	// dismiss is the silent discard of the same КА.
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-7/triage", `{"action":"dismiss"}`)
	require.Equal(t, 200, status)
	item, err = store.GetWorkInboxItem(context.Background(), "wi-7")
	require.NoError(t, err)
	require.Equal(t, workspace.WorkInboxRejected, item.State)

	// unknown action, missing item, foreign item.
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-8/triage", `{"action":"archive"}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-missing/triage", `{"action":"dismiss"}`)
	require.Equal(t, 404, status)
	require.NoError(t, store.CreateWorkInboxItem(context.Background(), &workspace.WorkInboxItem{
		ID: "wi-9", UserID: "writer", Text: "Чужое", State: workspace.WorkInboxProcessing,
	}))
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/inbox/wi-9/triage", `{"action":"dismiss"}`)
	require.Equal(t, 404, status)
}
