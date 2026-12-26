package main

// Tests for the Desktop gateway task surface (§16.2): the fake-store + httptest
// pattern of workos_test.go — the in-memory workOS fake wrapped with the extra
// desktop store surface, a real RBAC gate, and a recording event sink so the
// mutation events of the protocol can be asserted.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// fakeDesktopStore wraps the workOS fake with the store surface the gateway
// declares beyond it (artifacts, runs, calendar, human requests). None of that
// is exercised by the task/inbox tests, so those return empty results; the
// task deletion / participant / execution-unit methods come from the embedded
// fake and satisfy the gateway's optional capabilities.
type fakeDesktopStore struct {
	*fakeWorkOSStore
}

var _ desktopStore = (*fakeDesktopStore)(nil)

func newFakeDesktopStore() *fakeDesktopStore {
	return &fakeDesktopStore{fakeWorkOSStore: newFakeWorkOSStore()}
}

func (f *fakeDesktopStore) ListWorkspaceCalendarEvents(context.Context, string, time.Time, time.Time) ([]workspace.WorkspaceCalendarEvent, error) {
	return nil, nil
}

func (f *fakeDesktopStore) ListHumanRequests(context.Context, string, string, string, bool) ([]workspace.HumanRequest, error) {
	return nil, nil
}

func (f *fakeDesktopStore) GetHumanRequest(context.Context, string) (workspace.HumanRequest, error) {
	return workspace.HumanRequest{}, workspace.ErrNotFound
}

func (f *fakeDesktopStore) AnswerHumanRequest(context.Context, string, string, string) (workspace.HumanRequest, bool, error) {
	return workspace.HumanRequest{}, false, workspace.ErrNotFound
}

func (f *fakeDesktopStore) ListArtifactsVisible(context.Context, []string) ([]workspace.Artifact, error) {
	return nil, nil
}

func (f *fakeDesktopStore) GetArtifactRange(context.Context, string, int, int) (workspace.Artifact, error) {
	return workspace.Artifact{}, workspace.ErrNotFound
}

func (f *fakeDesktopStore) ListArtifactVersions(context.Context, string) ([]workspace.ArtifactVersion, error) {
	return nil, nil
}

func (f *fakeDesktopStore) ListRunsByActor(context.Context, string, int) ([]workspace.Run, error) {
	return nil, nil
}

func (f *fakeDesktopStore) ListRunsByAgent(context.Context, string, int) ([]workspace.Run, error) {
	return nil, nil
}

// fakeDesktopEvents records the durable-outbox events of the gateway.
type fakeDesktopEvents struct {
	mu     sync.Mutex
	events []observation.Event
}

func (f *fakeDesktopEvents) Enqueue(_ context.Context, ev observation.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, ev)
	return nil
}

func (f *fakeDesktopEvents) types() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	types := make([]string, 0, len(f.events))
	for _, ev := range f.events {
		types = append(types, ev.Type)
	}
	return types
}

func (f *fakeDesktopEvents) last(eventType string) (observation.Event, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.events) - 1; i >= 0; i-- {
		if f.events[i].Type == eventType {
			return f.events[i], true
		}
	}
	return observation.Event{}, false
}

func newDesktopServer(t *testing.T, store desktopStore, events desktopEventSink, sagas workOSSagaLister) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nwritertoken:writer:writer:*\ninternaltoken:kernel-internal:operator:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	registerDesktopRoutesWith(desktopRoutesDeps{
		mux: mux, gate: gate, store: store, events: events, sagas: sagas,
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return httptest.NewServer(gate.Authenticate(mux))
}

// ---- create ----

func TestDesktopTaskCreate(t *testing.T) {
	store := newFakeDesktopStore()
	events := &fakeDesktopEvents{}
	server := newDesktopServer(t, store, events, nil)
	defer server.Close()

	status, body := workPost(t, server, "readertoken", "/v1/desktop/tasks",
		`{"text":"Купить молоко","priority":"high","estimate_minutes":30}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	task := created.Task
	require.True(t, strings.HasPrefix(task.ID, "task-"), task.ID)
	require.Equal(t, "Купить молоко", task.Title)
	require.Equal(t, "inbox", task.Status)
	require.Equal(t, "high", task.Priority)
	require.NotNil(t, task.EstimateMinutes)
	require.Equal(t, 30, *task.EstimateMinutes)
	require.Equal(t, "reader", task.Assignee)
	require.Equal(t, []string{}, task.WorkspaceIDs)

	// The work row keeps its own vocabulary and the shared change history.
	stored, err := store.GetWorkTask(context.Background(), task.ID)
	require.NoError(t, err)
	require.Equal(t, workspace.WorkStatusInbox, stored.Status)
	require.Equal(t, "reader", stored.CreatedBy)
	require.Contains(t, store.eventKinds(task.ID), "task.created")
	require.Equal(t, "work_task.created", store.audits[len(store.audits)-1].action)

	// One outbox event of the mutation family, attributed to the desktop.
	ev, ok := events.last("task.created")
	require.True(t, ok)
	require.Equal(t, task.ID, ev.Context.Task)
	require.Equal(t, "desktop", ev.Source.ID)
	require.Equal(t, "reader", ev.Data["user_id"])
}

func TestDesktopTaskCreateParsedFields(t *testing.T) {
	store := newFakeDesktopStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "reader"}))
	status, body := workPost(t, server, "readertoken", "/v1/desktop/tasks",
		`{"text":"исходный текст","title":"Разобранный заголовок","priority":"normal",
		  "estimate_minutes":45,"project_id":"proj-1",
		  "due_at":"2026-12-31T18:00:00Z","scheduled_at":"2026-12-30T10:00:00Z"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	task := created.Task
	require.Equal(t, "Разобранный заголовок", task.Title)
	require.Equal(t, "normal", task.Priority)
	require.Equal(t, "proj-1", task.ProjectID)
	require.Equal(t, []string{"proj-1"}, task.WorkspaceIDs)
	require.NotNil(t, task.DueAt)
	require.Equal(t, "2026-12-31T18:00:00Z", task.DueAt.UTC().Format(time.RFC3339))
	require.NotNil(t, task.ScheduledAt)
	require.Equal(t, "2026-12-30T10:00:00Z", task.ScheduledAt.UTC().Format(time.RFC3339))

	// "normal" is the desktop's middle level — the work row stores "medium".
	stored, err := store.GetWorkTask(context.Background(), task.ID)
	require.NoError(t, err)
	require.Equal(t, "medium", stored.Priority)
	require.Equal(t, "target", stored.DeadlineType)
	require.NotNil(t, stored.ScheduledStart)
}

// The description must survive creation: a delegated agent run builds its
// prompt from the title AND the description (workDelegationPrompt), so a
// dropped description silently dropped the task's `@folder:` too.
func TestDesktopTaskCreateKeepsDescription(t *testing.T) {
	store := newFakeDesktopStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	status, body := workPost(t, server, "readertoken", "/v1/desktop/tasks",
		`{"text":"Собрать отчёт","title":"Собрать отчёт","description":"@folder:src/backend"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))

	stored, err := store.GetWorkTask(context.Background(), created.Task.ID)
	require.NoError(t, err)
	require.Equal(t, "@folder:src/backend", stored.Description)

	// And the delegation prompt carries the mention to the executing agent.
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "reader"}))
	stored.ProjectID = "proj-1"
	require.NoError(t, store.UpdateWorkTask(context.Background(), stored))
	prompt := workDelegationPrompt("execute", stored, "по шаблону")
	require.Contains(t, prompt, "@folder:src/backend")
	require.Contains(t, prompt, "Собрать отчёт")
}

func TestDesktopTaskCreateValidation(t *testing.T) {
	store := newFakeDesktopStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	status, _ := workPost(t, server, "readertoken", "/v1/desktop/tasks", `{"text":"  "}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/tasks", `{not json`)
	require.Equal(t, 400, status)
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/tasks", `{"text":"x","estimate_minutes":-5}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/tasks", `{"text":"x","priority":"срочно"}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "", "/v1/desktop/tasks", `{"text":"x"}`)
	require.Equal(t, 401, status)
}

func TestDesktopTaskCreateFromInbox(t *testing.T) {
	store := newFakeDesktopStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	require.NoError(t, store.CreateWorkInboxItem(context.Background(), &workspace.WorkInboxItem{
		ID: "wi-7", UserID: "reader", Text: "Ответить на письмо",
		State: workspace.WorkInboxProcessing, SourceKind: "email", SourceRef: "msg-1",
	}))
	require.NoError(t, store.CreateWorkInboxItem(context.Background(), &workspace.WorkInboxItem{
		ID: "wi-8", UserID: "writer", Text: "Чужое", State: workspace.WorkInboxProcessing,
	}))

	status, body := workPost(t, server, "readertoken", "/v1/desktop/tasks",
		`{"text":"Ответить","source_inbox_item_id":"wi-7"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	// The inbox item is the task's external source on the wire.
	require.NotNil(t, created.Task.Source)
	require.Equal(t, "inbox", created.Task.Source.System)
	require.Equal(t, "wi-7", created.Task.Source.ExternalID)
	stored, err := store.GetWorkTask(context.Background(), created.Task.ID)
	require.NoError(t, err)
	require.Len(t, stored.SourceRefs, 1)
	require.Equal(t, "inbox", stored.SourceRefs[0].Kind)
	require.Equal(t, "wi-7", stored.SourceRefs[0].Ref)

	status, _ = workPost(t, server, "readertoken", "/v1/desktop/tasks",
		`{"text":"x","source_inbox_item_id":"wi-404"}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/tasks",
		`{"text":"x","source_inbox_item_id":"wi-8"}`)
	require.Equal(t, 422, status)
}

// ---- update ----

func TestDesktopTaskUpdate(t *testing.T) {
	store := newFakeDesktopStore()
	events := &fakeDesktopEvents{}
	server := newDesktopServer(t, store, events, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/desktop/tasks", `{"title":"Отчёт"}`)
	var created struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	// status → completed stamps completed_at and records the diff events.
	status, body := workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id,
		`{"status":"completed","priority":"critical","expected_version":0}`)
	require.Equal(t, 200, status, body)
	var done struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &done))
	require.Equal(t, "completed", done.Task.Status)
	require.NotNil(t, done.Task.CompletedAt)
	require.Equal(t, "critical", done.Task.Priority)
	kinds := store.eventKinds(id)
	require.Contains(t, kinds, "task.status_changed")
	require.Contains(t, kinds, "task.completed")
	types := events.types()
	require.Contains(t, types, "task.updated")
	require.Contains(t, types, "task.completed")

	// leaving completed clears completed_at again.
	status, body = workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id, `{"status":"planned"}`)
	require.Equal(t, 200, status, body)
	var back struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &back))
	require.Equal(t, "planned", back.Task.Status)
	require.Nil(t, back.Task.CompletedAt)
	stored, err := store.GetWorkTask(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, workspace.WorkStatusReady, stored.Status)

	// a due date change lands in the history with the work vocabulary.
	status, body = workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id,
		`{"due_at":"2026-12-31T18:00:00Z","scheduled_at":"2026-12-30T10:00:00Z","estimate_minutes":15}`)
	require.Equal(t, 200, status, body)
	require.Contains(t, store.eventKinds(id), "task.deadline_changed")
	stored, err = store.GetWorkTask(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, "target", stored.DeadlineType)
	require.NotNil(t, stored.ScheduledStart)
	require.NotNil(t, stored.EstimatedMinutes)
	require.Equal(t, 15, *stored.EstimatedMinutes)

	// clear_* drops the dates again; a PATCH that does not speak about them keeps them.
	status, body = workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id,
		`{"clear_due_at":true,"clear_scheduled_at":true}`)
	require.Equal(t, 200, status, body)
	stored, err = store.GetWorkTask(context.Background(), id)
	require.NoError(t, err)
	require.Nil(t, stored.Deadline)
	require.Nil(t, stored.ScheduledStart)
	require.Equal(t, "none", stored.DeadlineType)

	// validation: empty title, unknown status/priority, bad version.
	status, _ = workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id, `{"title":"  "}`)
	require.Equal(t, 422, status)
	status, _ = workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id, `{"status":"bogus"}`)
	require.Equal(t, 422, status)
	status, _ = workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id, `{"priority":"срочно"}`)
	require.Equal(t, 422, status)
	status, _ = workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id, `{"expected_version":-1}`)
	require.Equal(t, 422, status)
}

// versionedDesktopStore — fakeDesktopStore с семантикой work_task.version
// (workspace.Store): UpdateWorkTask инкрементирует версию,
// UpdateWorkTaskVersioned сверяет expected_version (оптимистическая блокировка).
type versionedDesktopStore struct {
	*fakeDesktopStore
}

var _ desktopTaskVersionedUpdater = (*versionedDesktopStore)(nil)

func (s *versionedDesktopStore) UpdateWorkTask(ctx context.Context, t *workspace.WorkTask) error {
	cur, err := s.fakeDesktopStore.GetWorkTask(ctx, t.ID)
	if err != nil {
		return err
	}
	t.Version = cur.Version + 1
	return s.fakeDesktopStore.UpdateWorkTask(ctx, t)
}

func (s *versionedDesktopStore) UpdateWorkTaskVersioned(ctx context.Context, t *workspace.WorkTask, expectedVersion int64) error {
	cur, err := s.fakeDesktopStore.GetWorkTask(ctx, t.ID)
	if err != nil {
		return err
	}
	if cur.Version != expectedVersion {
		t.Version = cur.Version
		return workspace.ErrVersionConflict
	}
	t.Version = expectedVersion + 1
	return s.fakeDesktopStore.UpdateWorkTask(ctx, t)
}

func TestDesktopTaskUpdateVersioning(t *testing.T) {
	store := &versionedDesktopStore{fakeDesktopStore: newFakeDesktopStore()}
	events := &fakeDesktopEvents{}
	server := newDesktopServer(t, store, events, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/desktop/tasks", `{"title":"Отчёт"}`)
	var created struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID
	require.Equal(t, int64(0), created.Task.Version)

	// успешный PATCH с версией: задача возвращается с версией +1
	status, body := workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id,
		`{"status":"in_progress","expected_version":0}`)
	require.Equal(t, 200, status, body)
	var updated struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &updated))
	require.Equal(t, int64(1), updated.Task.Version)
	require.Equal(t, "in_progress", updated.Task.Status)

	// устаревшая версия — 409 version_conflict с server_version
	status, body = workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id,
		`{"status":"completed","expected_version":0}`)
	require.Equal(t, 409, status, body)
	var conflict struct {
		Code          string `json:"code"`
		Message       string `json:"message"`
		Conflict      bool   `json:"conflict"`
		ServerVersion int64  `json:"server_version"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &conflict))
	require.Equal(t, "version_conflict", conflict.Code)
	require.NotEmpty(t, conflict.Message)
	require.True(t, conflict.Conflict)
	require.Equal(t, int64(1), conflict.ServerVersion)

	// конфликт ничего не изменил и не осветил события
	stored, err := store.GetWorkTask(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, workspace.WorkStatusInProgress, stored.Status)
	require.Equal(t, int64(1), stored.Version)
	require.NotContains(t, events.types(), "task.completed")

	// свежая версия работает и снова инкрементирует
	status, body = workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id,
		`{"status":"completed","expected_version":1}`)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &updated))
	require.Equal(t, int64(2), updated.Task.Version)

	// без expected_version — прежнее поведение, версия всё равно растёт
	status, body = workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id,
		`{"priority":"high"}`)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &updated))
	require.Equal(t, int64(3), updated.Task.Version)
	require.Equal(t, "high", updated.Task.Priority)
}

func TestDesktopTaskVisibility(t *testing.T) {
	store := newFakeDesktopStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	_, body := workPost(t, server, "writertoken", "/v1/desktop/tasks", `{"title":"Задача Марии"}`)
	var created struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	status, _ := workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id, `{"title":"взлом"}`)
	require.Equal(t, 404, status)
	status, _ = workDelete(t, server, "readertoken", "/v1/desktop/tasks/"+id)
	require.Equal(t, 404, status)
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/tasks/"+id+"/delegate", `{"agent_id":"agent-1"}`)
	require.Equal(t, 404, status)

	// A participant gains access.
	require.NoError(t, store.AddWorkTaskParticipant(context.Background(), &workspace.WorkTaskParticipant{
		TaskID: id, UserID: "reader", Role: "reviewer",
	}))
	status, _ = workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+id, `{"title":"Задача Марии (review)"}`)
	require.Equal(t, 200, status)
}

// ---- delete ----

func TestDesktopTaskDelete(t *testing.T) {
	store := newFakeDesktopStore()
	events := &fakeDesktopEvents{}
	server := newDesktopServer(t, store, events, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/desktop/tasks", `{"title":"Лишняя"}`)
	var created struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	status, body := workDelete(t, server, "readertoken", "/v1/desktop/tasks/"+id)
	require.Equal(t, 200, status, body)
	require.Contains(t, body, `"deleted":true`)
	_, err := store.GetWorkTask(context.Background(), id)
	require.ErrorIs(t, err, workspace.ErrNotFound)
	ev, ok := events.last("task.deleted")
	require.True(t, ok)
	require.Equal(t, id, ev.Context.Task)
	require.Equal(t, "work_task.deleted", store.audits[len(store.audits)-1].action)

	status, _ = workDelete(t, server, "readertoken", "/v1/desktop/tasks/"+id)
	require.Equal(t, 404, status)
}

// ---- delegate ----

func TestDesktopTaskDelegate(t *testing.T) {
	store := newFakeDesktopStore()
	events := &fakeDesktopEvents{}
	server := newDesktopServer(t, store, events, nil)
	defer server.Close()

	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "reader"}))
	_, body := workPost(t, server, "readertoken", "/v1/desktop/tasks",
		`{"title":"Сводка","project_id":"proj-1"}`)
	var created struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	status, body := workPost(t, server, "readertoken", "/v1/desktop/tasks/"+id+"/delegate",
		`{"agent_id":"agent-1","instructions":"подготовить сводку"}`)
	require.Equal(t, 200, status, body)
	var delegated struct {
		AgentTask desktopAgentTask `json:"agent_task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &delegated))
	agentTask := delegated.AgentTask
	require.True(t, strings.HasPrefix(agentTask.ID, "wtask-"), agentTask.ID)
	require.Equal(t, "agent-1", agentTask.AgentID)
	require.Equal(t, id, agentTask.SourceTaskID)
	require.Equal(t, "proj-1", agentTask.WorkspaceID)
	require.Equal(t, "подготовить сводку", agentTask.ExpectedResult)
	require.Equal(t, "running", agentTask.Status)
	require.NotNil(t, agentTask.ArtifactIDs)

	// The execution unit exists; the run start is left to the runs endpoint.
	execTask, ok := store.execTasks[agentTask.ID]
	require.True(t, ok)
	require.Equal(t, "agent-1", execTask.AgentID)
	require.Contains(t, execTask.Prompt, "Дополнительные указания: подготовить сводку")

	// The work row links the delegation and the history knows the hand-off.
	stored, err := store.GetWorkTask(context.Background(), id)
	require.NoError(t, err)
	require.NotNil(t, stored.Delegation)
	require.Equal(t, "agent", stored.Delegation.Kind)
	require.Equal(t, "agent-1", stored.Delegation.AgentID)
	require.Equal(t, agentTask.ID, stored.Delegation.WorkspaceTaskID)
	require.Equal(t, workspace.WorkStatusInProgress, stored.Status)
	kinds := store.eventKinds(id)
	require.Contains(t, kinds, "task.delegated")
	require.Contains(t, kinds, "task.status_changed")
	ev, ok := events.last("task.delegated")
	require.True(t, ok)
	require.Equal(t, id, ev.Context.Task)

	// Re-delegating the same pair reuses the agent task.
	status, body = workPost(t, server, "readertoken", "/v1/desktop/tasks/"+id+"/delegate",
		`{"agent_id":"agent-1"}`)
	require.Equal(t, 200, status, body)
	var again struct {
		AgentTask desktopAgentTask `json:"agent_task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &again))
	require.Equal(t, agentTask.ID, again.AgentTask.ID)
	require.Len(t, store.execTasks, 1)
}

func TestDesktopTaskDelegateValidation(t *testing.T) {
	store := newFakeDesktopStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/desktop/tasks", `{"title":"Без проекта"}`)
	var created struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	status, _ := workPost(t, server, "readertoken", "/v1/desktop/tasks/"+id+"/delegate", `{}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/tasks/"+id+"/delegate", `{"agent_id":"agent-1"}`)
	require.Equal(t, 422, status) // the execution unit needs a project
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/tasks/wtask-missing/delegate", `{"agent_id":"agent-1"}`)
	require.Equal(t, 404, status)
}

// ---- snapshot sections ----

func TestDesktopSnapshotTasks(t *testing.T) {
	store := newFakeDesktopStore()
	sagas := workOSSagaLister(func(_ context.Context, projectID string) []WorkOSSaga {
		if projectID == "proj-1" {
			return []WorkOSSaga{{ID: "saga-1", Title: "Цель запуска", Goal: "Выйти на 100 клиентов"}}
		}
		return nil
	})
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, sagas)
	defer server.Close()

	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{
		ID: "proj-1", Name: "Запуск", Description: "Контекст запуска", OwnerID: "reader",
		Kind: workspace.ProjectKindWorkspace,
	}))
	now := time.Now().UTC()
	// Классический проект (рантаргет): в снапшоте попадает в Projects, но не
	// в Workspaces — поверхности разведены по kind (docs/entity-model.md §2.6).
	store.projects["proj-classic"] = &workspace.WorkProject{
		ID: "proj-classic", Name: "Классический", Kind: workspace.ProjectKindProject,
		OwnerID: "reader", CreatedAt: now, UpdatedAt: now,
	}
	deadline, scheduled, completed := now.Add(72*time.Hour), now.Add(24*time.Hour), now.Add(-time.Hour)
	seeds := []workspace.WorkTask{
		{ID: "task-a", Title: "Готовая", Status: workspace.WorkStatusReady, Priority: "medium",
			OwnerID: "reader", CreatedBy: "reader", ProjectID: "proj-1",
			Deadline: &deadline, ScheduledStart: &scheduled, EstimatedMinutes: intPtr(45),
			SourceRefs: []workspace.WorkContextRef{{Kind: "inbox", Ref: "wi-9"}}},
		{ID: "task-b", Title: "Закрытая", Status: workspace.WorkStatusDone, Priority: "high",
			OwnerID: "reader", CreatedBy: "reader", CompletedAt: &completed},
		{ID: "task-c", Title: "Ждущая", Status: workspace.WorkStatusWaiting, Priority: "low",
			OwnerID: "reader", CreatedBy: "reader"},
		{ID: "task-d", Title: "Архивная", Status: workspace.WorkStatusArchived, Priority: "medium",
			OwnerID: "reader", CreatedBy: "reader"},
		{ID: "task-e", Title: "Агентская", Status: workspace.WorkStatusInProgress, Priority: "critical",
			OwnerID: "reader", CreatedBy: "reader", ProjectID: "proj-1",
			Delegation: &workspace.WorkDelegation{Kind: "agent", AgentID: "agent-1", WorkspaceTaskID: "wtask-1"}},
	}
	for i := range seeds {
		seed := seeds[i]
		require.NoError(t, store.CreateWorkTask(context.Background(), &seed))
	}
	require.NoError(t, store.AddWorkTaskParticipant(context.Background(), &workspace.WorkTaskParticipant{
		TaskID: "task-a", UserID: "writer", Role: "reviewer",
	}))

	status, body := workGet(t, server, "readertoken", "/v1/desktop/state")
	require.Equal(t, 200, status, body)
	var snapshot desktopStateSnapshot
	require.NoError(t, json.Unmarshal([]byte(body), &snapshot))

	tasks := map[string]desktopTask{}
	for _, task := range snapshot.Tasks {
		tasks[task.ID] = task
	}
	require.Len(t, tasks, 4) // task-d (archived) is dropped
	require.Equal(t, "planned", tasks["task-a"].Status)
	require.Equal(t, "normal", tasks["task-a"].Priority)
	require.NotNil(t, tasks["task-a"].EstimateMinutes)
	require.Equal(t, 45, *tasks["task-a"].EstimateMinutes)
	require.NotNil(t, tasks["task-a"].DueAt)
	require.NotNil(t, tasks["task-a"].ScheduledAt)
	require.Equal(t, "proj-1", tasks["task-a"].ProjectID)
	require.Equal(t, []string{"proj-1"}, tasks["task-a"].WorkspaceIDs)
	require.NotNil(t, tasks["task-a"].Source)
	require.Equal(t, "inbox", tasks["task-a"].Source.System)
	require.Equal(t, "wi-9", tasks["task-a"].Source.ExternalID)
	require.Equal(t, "completed", tasks["task-b"].Status)
	require.NotNil(t, tasks["task-b"].CompletedAt)
	require.Equal(t, "blocked", tasks["task-c"].Status)
	require.Equal(t, "agent-1", tasks["task-e"].DelegatedAgentID)
	require.Equal(t, "wtask-1", tasks["task-e"].DelegatedAgentTaskID)

	require.Len(t, snapshot.Projects, 1)
	require.Equal(t, "proj-classic", snapshot.Projects[0].ID)
	require.Equal(t, "Классический", snapshot.Projects[0].Name)
	require.Contains(t, snapshot.Projects[0].Members, "reader")

	require.Len(t, snapshot.Workspaces, 1)
	ws := snapshot.Workspaces[0]
	require.Equal(t, "Контекст запуска", ws.Purpose)
	require.Equal(t, "reader", ws.OwnerID)
	roles := map[string]string{}
	for _, m := range ws.Members {
		roles[m.PersonID] = m.Role
	}
	require.Equal(t, "owner", roles["reader"])
	require.Equal(t, "member", roles["writer"])
	require.Contains(t, ws.TaskIDs, "task-a")
	require.Contains(t, ws.TaskIDs, "task-e")
	require.Equal(t, []string{"saga-1"}, ws.GoalIDs)

	require.Len(t, snapshot.Goals, 1)
	require.Equal(t, "saga-1", snapshot.Goals[0].ID)
	require.Equal(t, "proj-1", snapshot.Goals[0].WorkspaceID)
	require.Equal(t, "Цель запуска", snapshot.Goals[0].Title)
	require.Equal(t, "Выйти на 100 клиентов", snapshot.Goals[0].Description)
	require.Equal(t, "active", snapshot.Goals[0].Status)
}

func TestDesktopSnapshotWithoutSagas(t *testing.T) {
	store := newFakeDesktopStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	status, body := workGet(t, server, "readertoken", "/v1/desktop/state")
	require.Equal(t, 200, status, body)
	var snapshot desktopStateSnapshot
	require.NoError(t, json.Unmarshal([]byte(body), &snapshot))
	require.Empty(t, snapshot.Goals)
	require.Empty(t, snapshot.Tasks)
}

// Развесовка сущностей по kind (docs/entity-model.md §2, §8.2): классические
// проекты — только в Projects (рантаргеты), workspace-строки — только в
// Workspaces, пустой kind читается как классический проект (как в
// ensureRunProject), архив в обеих поверхностях отсутствует.
func TestDesktopSnapshotSeparatesProjectKinds(t *testing.T) {
	store := newFakeDesktopStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	now := time.Now().UTC()
	seed := func(id, name, kind string, archived bool) {
		store.projects[id] = &workspace.WorkProject{
			ID: id, Name: name, Kind: kind, Archived: archived,
			OwnerID: "reader", CreatedAt: now, UpdatedAt: now,
		}
	}
	seed("proj-run", "Рантаргет", workspace.ProjectKindProject, false)
	seed("proj-legacy", "Легаси", "", false)
	seed("proj-team", "Комната", workspace.ProjectKindWorkspace, false)
	seed("proj-gone", "Архив", workspace.ProjectKindWorkspace, true)

	status, body := workGet(t, server, "readertoken", "/v1/desktop/state")
	require.Equal(t, 200, status, body)
	var snapshot desktopStateSnapshot
	require.NoError(t, json.Unmarshal([]byte(body), &snapshot))

	projectIDs := map[string]bool{}
	for _, p := range snapshot.Projects {
		projectIDs[p.ID] = true
	}
	require.Equal(t, map[string]bool{"proj-run": true, "proj-legacy": true}, projectIDs)

	workspaceIDs := map[string]bool{}
	for _, ws := range snapshot.Workspaces {
		workspaceIDs[ws.ID] = true
	}
	require.Equal(t, map[string]bool{"proj-team": true}, workspaceIDs)
}

// ---- делегирование человеку и отмена делегирования ----

func TestDesktopTaskAssignee(t *testing.T) {
	store := newFakeDesktopStore()
	events := &fakeDesktopEvents{}
	server := newDesktopServer(t, store, events, nil)
	defer server.Close()
	store.users = append(store.users, workspace.User{ID: "alice", Name: "Алиса", Email: "alice@example.com", Active: true})
	store.users = append(store.users, workspace.User{ID: "bob", Active: false})

	// Каталог людей: только активные, пустое имя → id.
	status, body := workGet(t, server, "readertoken", "/v1/desktop/users")
	require.Equal(t, 200, status, body)
	var users struct {
		Users []desktopUser `json:"users"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &users))
	require.Len(t, users.Users, 1)
	require.Equal(t, "alice", users.Users[0].ID)
	require.Equal(t, "Алиса", users.Users[0].DisplayName)
	require.Equal(t, "alice@example.com", users.Users[0].Email)
	require.Equal(t, "unknown", users.Users[0].Availability)

	_, body = workPost(t, server, "readertoken", "/v1/desktop/tasks", `{"title":"Сводка"}`)
	var created struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))

	// Передача человеку — владелец задачи меняется.
	status, body = workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+created.Task.ID, `{"assignee":"alice"}`)
	require.Equal(t, 200, status, body)
	var updated struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &updated))
	require.Equal(t, "alice", updated.Task.Assignee)
}

func TestDesktopTaskUndelegate(t *testing.T) {
	store := newFakeDesktopStore()
	events := &fakeDesktopEvents{}
	server := newDesktopServer(t, store, events, nil)
	defer server.Close()
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "reader"}))
	_, body := workPost(t, server, "readertoken", "/v1/desktop/tasks", `{"title":"Сводка","project_id":"proj-1"}`)
	var created struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID
	status, body := workPost(t, server, "readertoken", "/v1/desktop/tasks/"+id+"/delegate", `{"agent_id":"agent-1"}`)
	require.Equal(t, 200, status, body)

	// Отмена: агент отвязан, статус — в планы.
	status, body = workDelete(t, server, "readertoken", "/v1/desktop/tasks/"+id+"/delegation")
	require.Equal(t, 200, status, body)
	var updated struct {
		Task desktopTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &updated))
	require.Empty(t, updated.Task.DelegatedAgentID)
	require.Equal(t, "planned", updated.Task.Status)
	require.Contains(t, events.types(), "task.updated")

	// Повторная отмена — 422.
	status, _ = workDelete(t, server, "readertoken", "/v1/desktop/tasks/"+id+"/delegation")
	require.Equal(t, 422, status)
}

// ---- goals (Goal ↔ Saga) ----

func TestDesktopGoalCreate(t *testing.T) {
	store := newFakeDesktopStore()
	events := &fakeDesktopEvents{}
	server := newDesktopServer(t, store, events, nil)
	defer server.Close()
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "writer"}))

	// Мутации workspace-объектов — владелец (§15), поэтому owner proj-1 —
	// writer: читающий токен не пройдёт и gate (роль reader).
	status, body := workPost(t, server, "writertoken", "/v1/desktop/goals",
		`{"title":"Успеть к запуску","description":"все зелёное","workspace_id":"proj-1"}`)
	require.Equal(t, 201, status, body)
	var payload struct {
		Goal desktopGoal `json:"goal"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Equal(t, "Успеть к запуску", payload.Goal.Title)
	require.Equal(t, "все зелёное", payload.Goal.Description)
	require.Equal(t, "proj-1", payload.Goal.WorkspaceID)
	require.Equal(t, "active", payload.Goal.Status)
	require.NotEmpty(t, payload.Goal.ID)

	// Цель — событие saga.registered в журнале (event-sourced, как в вебе).
	ev, ok := events.last("saga.registered")
	require.True(t, ok)
	require.Equal(t, payload.Goal.ID, ev.Data["saga_id"])
	require.Equal(t, "human-ui", ev.Data["origin"])
	require.Equal(t, "proj-1", ev.Context.Project)

	// Валидация: без названия, без проекта, неизвестный проект.
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/goals", `{"title":"  ","workspace_id":"proj-1"}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/goals", `{"title":"X"}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/goals", `{"title":"X","workspace_id":"nope"}`)
	require.Equal(t, 404, status)
}
