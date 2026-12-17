package main

// Tests for the Team OS gateway surface (team-os.md §19): the fakeDesktopStore
// pattern of desktop_tasks_test.go extended with an in-memory teamOSStore
// implementation. The plain fakeDesktopStore stays Team OS-free — those tests
// exercise the legacy/501 paths; fakeTeamOSStore switches the same routes to
// the team model (work_goal, stages, discussions, activity, budgets).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

// fakeTeamOSStore оборачивает fakeDesktopStore полной Team OS-поверхностью
// (§3: сервер — источник истины; фейк повторяет семантику реального стора).
type fakeTeamOSStore struct {
	*fakeDesktopStore

	mu          sync.Mutex
	goals       map[string]*workspace.WorkGoal
	stages      map[string]*workspace.WorkStage
	members     map[string][]workspace.WorkProjectMember
	discussions map[string]*workspace.WorkDiscussion
	messages    map[string][]workspace.WorkDiscussionMessage
	msgSeq      int64
	activity    []workspace.WorkActivity
	actSeq      int64
	budgets     map[string]*workspace.WorkBudget
	taskLinks   map[string][]string // taskID → artifactIDs
	artifactTks map[string][]string // artifactID → taskIDs
	annotations map[string]map[string]bool
	requests    map[string]*workspace.HumanRequest
}

var _ teamOSStore = (*fakeTeamOSStore)(nil)

func newFakeTeamOSStore() *fakeTeamOSStore {
	return &fakeTeamOSStore{
		fakeDesktopStore: newFakeDesktopStore(),
		goals:            map[string]*workspace.WorkGoal{},
		stages:           map[string]*workspace.WorkStage{},
		members:          map[string][]workspace.WorkProjectMember{},
		discussions:      map[string]*workspace.WorkDiscussion{},
		messages:         map[string][]workspace.WorkDiscussionMessage{},
		budgets:          map[string]*workspace.WorkBudget{},
		taskLinks:        map[string][]string{},
		artifactTks:      map[string][]string{},
		annotations:      map[string]map[string]bool{},
		requests:         map[string]*workspace.HumanRequest{},
	}
}

func (f *fakeTeamOSStore) id(prefix string, seq int) string {
	return fmt.Sprintf("%s-fake-%d", prefix, seq)
}

// ---- Goals (§5) ----

func (f *fakeTeamOSStore) CreateWorkGoal(_ context.Context, g *workspace.WorkGoal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.goals[g.ID]; ok {
		return workspace.ErrConflict
	}
	now := time.Now().UTC()
	g.CreatedAt, g.UpdatedAt = now, now
	g.Status = workspace.NormalizeGoalStatus(g.Status)
	if g.Criteria == nil {
		g.Criteria = []workspace.WorkGoalCriterion{}
	}
	cp := *g
	f.goals[g.ID] = &cp
	return nil
}

func (f *fakeTeamOSStore) GetWorkGoal(_ context.Context, id string) (*workspace.WorkGoal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	g, ok := f.goals[id]
	if !ok {
		return nil, workspace.ErrNotFound
	}
	cp := *g
	return &cp, nil
}

func (f *fakeTeamOSStore) UpdateWorkGoal(_ context.Context, g *workspace.WorkGoal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.goals[g.ID]; !ok {
		return workspace.ErrNotFound
	}
	g.UpdatedAt = time.Now().UTC()
	cp := *g
	f.goals[g.ID] = &cp
	return nil
}

func (f *fakeTeamOSStore) ListWorkGoals(_ context.Context, fl workspace.WorkGoalFilter) ([]workspace.WorkGoal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkGoal{}
	for _, g := range f.goals {
		if fl.ProjectID != "" && g.ProjectID != fl.ProjectID {
			continue
		}
		if fl.OwnerID != "" && g.OwnerID != fl.OwnerID {
			continue
		}
		if fl.SagaID != "" && g.SagaID != fl.SagaID {
			continue
		}
		if g.Archived && !fl.IncludeArchived {
			continue
		}
		if len(fl.Statuses) > 0 && !containsString(fl.Statuses, g.Status) {
			continue
		}
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if fl.Limit > 0 && len(out) > fl.Limit {
		out = out[fl.Offset : fl.Offset+fl.Limit]
	} else if fl.Offset > 0 && fl.Offset < len(out) {
		out = out[fl.Offset:]
	}
	return out, nil
}

func (f *fakeTeamOSStore) WorkGoalTaskStats(_ context.Context, goalID string) (int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.goals[goalID]; !ok {
		return 0, 0, workspace.ErrNotFound
	}
	// Задач цели в фейке нет: 0/0 — прогресс по tasks не вычислим (nil у клиента).
	return 0, 0, nil
}

// ---- Stages (§8) ----

func (f *fakeTeamOSStore) CreateWorkStage(_ context.Context, st *workspace.WorkStage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.stages[st.ID]; ok {
		return workspace.ErrConflict
	}
	now := time.Now().UTC()
	st.CreatedAt, st.UpdatedAt = now, now
	st.Status = workspace.NormalizeStageStatus(st.Status)
	if st.EntryCriteria == nil {
		st.EntryCriteria = []string{}
	}
	if st.ExitCriteria == nil {
		st.ExitCriteria = []string{}
	}
	cp := *st
	f.stages[st.ID] = &cp
	return nil
}

func (f *fakeTeamOSStore) GetWorkStage(_ context.Context, id string) (*workspace.WorkStage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.stages[id]
	if !ok {
		return nil, workspace.ErrNotFound
	}
	cp := *st
	return &cp, nil
}

func (f *fakeTeamOSStore) UpdateWorkStage(_ context.Context, st *workspace.WorkStage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.stages[st.ID]; !ok {
		return workspace.ErrNotFound
	}
	st.UpdatedAt = time.Now().UTC()
	cp := *st
	f.stages[st.ID] = &cp
	return nil
}

func (f *fakeTeamOSStore) ListWorkStages(_ context.Context, projectID string, includeArchived bool) ([]workspace.WorkStage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkStage{}
	for _, st := range f.stages {
		if st.ProjectID != projectID {
			continue
		}
		if st.Archived && !includeArchived {
			continue
		}
		out = append(out, *st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Position < out[j].Position })
	return out, nil
}

// ---- Members (§4.2) ----

func (f *fakeTeamOSStore) AddWorkProjectMember(_ context.Context, m *workspace.WorkProjectMember) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, existing := range f.members[m.ProjectID] {
		if existing.UserID == m.UserID {
			return workspace.ErrConflict
		}
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	f.members[m.ProjectID] = append(f.members[m.ProjectID], *m)
	return nil
}

func (f *fakeTeamOSStore) RemoveWorkProjectMember(_ context.Context, projectID, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	kept := []workspace.WorkProjectMember{}
	removed := false
	for _, m := range f.members[projectID] {
		if m.UserID == userID {
			removed = true
			continue
		}
		kept = append(kept, m)
	}
	if !removed {
		return workspace.ErrNotFound
	}
	f.members[projectID] = kept
	return nil
}

func (f *fakeTeamOSStore) ListWorkProjectMembers(_ context.Context, projectID string) ([]workspace.WorkProjectMember, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]workspace.WorkProjectMember{}, f.members[projectID]...), nil
}

func (f *fakeTeamOSStore) IsWorkProjectMember(_ context.Context, projectID, userID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.members[projectID] {
		if m.UserID == userID {
			return true, nil
		}
	}
	return false, nil
}

// ---- Discussions (§9) ----

func (f *fakeTeamOSStore) CreateWorkDiscussion(_ context.Context, dd *workspace.WorkDiscussion) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.discussions[dd.ID]; ok {
		return workspace.ErrConflict
	}
	now := time.Now().UTC()
	dd.CreatedAt, dd.UpdatedAt = now, now
	dd.State = workspace.DiscussionOpen
	cp := *dd
	f.discussions[dd.ID] = &cp
	return nil
}

func (f *fakeTeamOSStore) GetWorkDiscussion(_ context.Context, id string) (*workspace.WorkDiscussion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	dd, ok := f.discussions[id]
	if !ok {
		return nil, workspace.ErrNotFound
	}
	cp := *dd
	return &cp, nil
}

func (f *fakeTeamOSStore) UpdateWorkDiscussion(_ context.Context, dd *workspace.WorkDiscussion) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.discussions[dd.ID]; !ok {
		return workspace.ErrNotFound
	}
	if dd.State == workspace.DiscussionClosed && dd.ClosedAt == nil {
		now := time.Now().UTC()
		dd.ClosedAt = &now
	}
	if dd.State == workspace.DiscussionOpen {
		dd.ClosedAt = nil
	}
	dd.UpdatedAt = time.Now().UTC()
	cp := *dd
	f.discussions[dd.ID] = &cp
	return nil
}

func (f *fakeTeamOSStore) ListWorkDiscussions(_ context.Context, fl workspace.WorkDiscussionFilter) ([]workspace.WorkDiscussion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkDiscussion{}
	for _, dd := range f.discussions {
		if fl.ProjectID != "" && dd.ProjectID != fl.ProjectID {
			continue
		}
		if fl.GoalID != "" && dd.GoalID != fl.GoalID {
			continue
		}
		if fl.TaskID != "" && dd.TaskID != fl.TaskID {
			continue
		}
		if fl.ArtifactID != "" && dd.ArtifactID != fl.ArtifactID {
			continue
		}
		if fl.State != "" && dd.State != fl.State {
			continue
		}
		out = append(out, *dd)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeTeamOSStore) CreateWorkDiscussionMessage(_ context.Context, m *workspace.WorkDiscussionMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.discussions[m.DiscussionID]; !ok {
		return workspace.ErrNotFound
	}
	f.msgSeq++
	m.ID = f.msgSeq
	m.CreatedAt = time.Now().UTC()
	if m.AuthorKind == "" {
		m.AuthorKind = "human"
	}
	f.messages[m.DiscussionID] = append(f.messages[m.DiscussionID], *m)
	return nil
}

func (f *fakeTeamOSStore) ListWorkDiscussionMessages(_ context.Context, discussionID string, limit int, beforeID int64) ([]workspace.WorkDiscussionMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := f.messages[discussionID]
	// Хронологическая выдача; before — граница «строго старше».
	out := []workspace.WorkDiscussionMessage{}
	for _, m := range all {
		if beforeID > 0 && m.ID >= beforeID {
			continue
		}
		out = append(out, m)
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:] // новейшие из страницы
	}
	return out, nil
}

func (f *fakeTeamOSStore) CountWorkDiscussionMessages(_ context.Context, discussionID string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.discussions[discussionID]; !ok {
		return 0, workspace.ErrNotFound
	}
	return len(f.messages[discussionID]), nil
}

// ---- Activity (§10) ----

func (f *fakeTeamOSStore) RecordWorkActivity(_ context.Context, a *workspace.WorkActivity) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actSeq++
	a.ID = f.actSeq
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}
	f.activity = append(f.activity, *a)
	return nil
}

func (f *fakeTeamOSStore) ListWorkActivity(_ context.Context, fl workspace.WorkActivityFilter) ([]workspace.WorkActivity, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	limit := fl.Limit
	if limit <= 0 {
		limit = 50
	}
	var matched []workspace.WorkActivity
	for _, a := range f.activity {
		if fl.ProjectID != "" && a.ProjectID != fl.ProjectID {
			continue
		}
		if fl.GoalID != "" && a.GoalID != fl.GoalID {
			continue
		}
		if fl.TaskID != "" && a.TaskID != fl.TaskID {
			continue
		}
		if fl.Actor != "" && a.Actor != fl.Actor {
			continue
		}
		if len(fl.Kinds) > 0 && !containsString(fl.Kinds, a.Kind) {
			continue
		}
		if fl.From != nil && a.CreatedAt.Before(*fl.From) {
			continue
		}
		if fl.To != nil && a.CreatedAt.After(*fl.To) {
			continue
		}
		matched = append(matched, a)
	}
	// descending (свежие впереди) или ascending для инкрементальной синхронизации
	if fl.SinceID > 0 {
		sort.Slice(matched, func(i, j int) bool { return matched[i].ID < matched[j].ID })
	} else {
		sort.Slice(matched, func(i, j int) bool { return matched[i].ID > matched[j].ID })
	}
	out := []workspace.WorkActivity{}
	for _, a := range matched {
		if fl.BeforeID > 0 && a.ID >= fl.BeforeID {
			continue
		}
		if fl.SinceID > 0 && a.ID <= fl.SinceID {
			continue
		}
		out = append(out, a)
	}
	next := int64(0)
	if len(out) > limit {
		out = out[:limit]
		next = out[len(out)-1].ID
	}
	return out, next, nil
}

// ---- Budgets (§12.3): валидация зеркалит workspace.CreateWorkBudget ----

func (f *fakeTeamOSStore) CreateWorkBudget(_ context.Context, b *workspace.WorkBudget) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now().UTC()
	b.CreatedAt, b.UpdatedAt = now, now
	if b.ScopeKind = workspace.NormalizeBudgetScopeKind(b.ScopeKind); b.ScopeKind == "" {
		return errors.New("budget scope_kind must be workspace, goal or task")
	}
	if strings.TrimSpace(b.ScopeID) == "" {
		return errors.New("budget scope_id is required")
	}
	b.ScopeID = strings.TrimSpace(b.ScopeID)
	if b.LimitUSD == nil && b.LimitTokens == nil {
		return errors.New("budget requires limit_usd or limit_tokens")
	}
	if (b.LimitUSD != nil && *b.LimitUSD < 0) || (b.LimitTokens != nil && *b.LimitTokens < 0) {
		return errors.New("budget limits must be non-negative")
	}
	b.PeriodKind = workspace.NormalizeBudgetPeriodKind(b.PeriodKind)
	b.OnExceed = workspace.NormalizeBudgetAction(b.OnExceed)
	if b.WarnThresholdPct <= 0 || b.WarnThresholdPct > 100 {
		b.WarnThresholdPct = 80
	}
	if _, ok := f.budgets[b.ID]; ok {
		return workspace.ErrConflict
	}
	cp := *b
	f.budgets[b.ID] = &cp
	return nil
}

func (f *fakeTeamOSStore) GetWorkBudget(_ context.Context, id string) (*workspace.WorkBudget, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.budgets[id]
	if !ok {
		return nil, workspace.ErrNotFound
	}
	cp := *b
	return &cp, nil
}

func (f *fakeTeamOSStore) UpdateWorkBudget(_ context.Context, b *workspace.WorkBudget) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.budgets[b.ID]; !ok {
		return workspace.ErrNotFound
	}
	b.UpdatedAt = time.Now().UTC()
	cp := *b
	f.budgets[b.ID] = &cp
	return nil
}

func (f *fakeTeamOSStore) ListWorkBudgets(_ context.Context, scopeKind, scopeID string) ([]workspace.WorkBudget, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkBudget{}
	for _, b := range f.budgets {
		if b.ScopeKind != scopeKind || b.ScopeID != scopeID || b.Archived {
			continue
		}
		out = append(out, *b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// ---- Task ↔ Artifact links (§13) ----

func (f *fakeTeamOSStore) LinkWorkTaskArtifact(_ context.Context, taskID, artifactID, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range f.taskLinks[taskID] {
		if id == artifactID {
			return nil // идемпотентно
		}
	}
	f.taskLinks[taskID] = append(f.taskLinks[taskID], artifactID)
	f.artifactTks[artifactID] = append(f.artifactTks[artifactID], taskID)
	return nil
}

func (f *fakeTeamOSStore) UnlinkWorkTaskArtifact(_ context.Context, taskID, artifactID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	kept := []string{}
	found := false
	for _, id := range f.taskLinks[taskID] {
		if id == artifactID {
			found = true
			continue
		}
		kept = append(kept, id)
	}
	if !found {
		return workspace.ErrNotFound
	}
	f.taskLinks[taskID] = kept
	keptT := []string{}
	for _, id := range f.artifactTks[artifactID] {
		if id != taskID {
			keptT = append(keptT, id)
		}
	}
	f.artifactTks[artifactID] = keptT
	return nil
}

func (f *fakeTeamOSStore) ListArtifactsForTask(_ context.Context, taskID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.taskLinks[taskID]...), nil
}

func (f *fakeTeamOSStore) ListTasksForArtifact(_ context.Context, artifactID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.artifactTks[artifactID]...), nil
}

func (f *fakeTeamOSStore) SetArtifactAnnotationResolved(_ context.Context, artifactID, annotationID, _ string, resolved bool) (workspace.ArtifactAnnotation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	perArtifact, ok := f.annotations[artifactID]
	if !ok {
		return workspace.ArtifactAnnotation{}, workspace.ErrNotFound
	}
	if _, ok := perArtifact[annotationID]; !ok {
		return workspace.ArtifactAnnotation{}, workspace.ErrNotFound
	}
	perArtifact[annotationID] = resolved
	return workspace.ArtifactAnnotation{ID: annotationID, Resolved: resolved}, nil
}

// ---- HITL context (§11.2) ----

func (f *fakeTeamOSStore) SetHumanRequestContext(_ context.Context, id, project, goalID, taskID, artifactID string) (workspace.HumanRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.requests[id]
	if !ok {
		return workspace.HumanRequest{}, workspace.ErrNotFound
	}
	if project != "" && r.ProjectID == "" {
		r.ProjectID = project
	}
	if goalID != "" && r.GoalID == "" {
		r.GoalID = goalID
	}
	if taskID != "" && r.TaskID == "" {
		r.TaskID = taskID
	}
	if artifactID != "" && r.ArtifactID == "" {
		r.ArtifactID = artifactID
	}
	cp := *r
	f.requests[id] = &cp
	return cp, nil
}

func (f *fakeTeamOSStore) ListHumanRequestsByContext(_ context.Context, fl workspace.HumanRequestContextFilter) ([]workspace.HumanRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.HumanRequest{}
	for _, r := range f.requests {
		if fl.Project != "" && r.ProjectID != fl.Project {
			continue
		}
		if fl.GoalID != "" && r.GoalID != fl.GoalID {
			continue
		}
		if fl.TaskID != "" && r.TaskID != fl.TaskID {
			continue
		}
		if fl.OnlyOpen && r.Status == "answered" {
			continue
		}
		out = append(out, *r)
	}
	return out, nil
}

// seedGoal создаёт work_goal напрямую через стор (без HTTP).
func (f *fakeTeamOSStore) seedGoal(t *testing.T, id, projectID, title string) *workspace.WorkGoal {
	t.Helper()
	g := &workspace.WorkGoal{
		ID: id, ProjectID: projectID, Title: title, OwnerID: "writer",
		Status: workspace.NormalizeGoalStatus(""), Criteria: []workspace.WorkGoalCriterion{},
	}
	require.NoError(t, f.CreateWorkGoal(context.Background(), g))
	return g
}

// ---- Workspace lifecycle (§4.3) ----

func TestTeamOSWorkspaceLifecycle(t *testing.T) {
	store := newFakeTeamOSStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()

	status, body := workPost(t, server, "writertoken", "/v1/desktop/workspaces", `{"name":"Запуск","description":"командный"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		WorkspaceID string `json:"workspace_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.NotEmpty(t, created.WorkspaceID)

	// Список workspace виден владельцу.
	status, body = workGet(t, server, "writertoken", "/v1/desktop/workspaces")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, "Запуск")

	// Переименование и архивирование.
	status, body = workPatch(t, server, "writertoken", "/v1/desktop/workspaces/"+created.WorkspaceID, `{"name":"Релиз"}`)
	require.Equal(t, 200, status, body)
	status, _ = workPatch(t, server, "writertoken", "/v1/desktop/workspaces/"+created.WorkspaceID, `{"archived":true}`)
	require.Equal(t, 200, status)

	// Участники: добавление, список, удаление owner → 422.
	status, body = workPost(t, server, "writertoken", "/v1/desktop/workspaces/"+created.WorkspaceID+"/members", `{"user_id":"reader","role":"member"}`)
	require.Equal(t, 200, status, body)
	status, body = workGet(t, server, "writertoken", "/v1/desktop/workspaces/"+created.WorkspaceID+"/members")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, "reader")
	status, _ = workDelete(t, server, "writertoken", "/v1/desktop/workspaces/"+created.WorkspaceID+"/members/writer")
	require.Equal(t, 422, status)
	status, _ = workDelete(t, server, "writertoken", "/v1/desktop/workspaces/"+created.WorkspaceID+"/members/reader")
	require.Equal(t, 200, status)
}

// ---- Goals (§5.3): teamOS-путь, переходы, архив ----

func TestTeamOSGoalLifecycle(t *testing.T) {
	store := newFakeTeamOSStore()
	events := &fakeDesktopEvents{}
	server := newDesktopServer(t, store, events, nil)
	defer server.Close()
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "writer"}))

	// Создание цели — теперь рабочая модель work_goal, id с префиксом goal-.
	status, body := workPost(t, server, "writertoken", "/v1/desktop/goals",
		`{"title":"Успеть к запуску","description":"все зелёное","workspace_id":"proj-1"}`)
	require.Equal(t, 201, status, body)
	var payload struct {
		Goal desktopGoal `json:"goal"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.True(t, strings.HasPrefix(payload.Goal.ID, "goal-"), payload.Goal.ID)
	require.Equal(t, "draft", payload.Goal.Status)

	// saga.registered — исполнительное представление сохраняется (§5.1).
	ev, ok := events.last("saga.registered")
	require.True(t, ok)
	require.Equal(t, "human-ui", ev.Data["origin"])
	require.Equal(t, "proj-1", ev.Context.Project)

	// Чтение и список.
	status, body = workGet(t, server, "writertoken", "/v1/desktop/goals?workspace_id=proj-1")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, "Успеть к запуску")

	// Переходы: draft → active → achieved; invalid: achieved → paused (422).
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/goals/"+payload.Goal.ID+"/status", `{"status":"active"}`)
	require.Equal(t, 200, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/goals/"+payload.Goal.ID+"/status", `{"status":"achieved"}`)
	require.Equal(t, 200, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/goals/"+payload.Goal.ID+"/status", `{"status":"paused"}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/goals/"+payload.Goal.ID+"/status", `{"status":"bogus"}`)
	require.Equal(t, 422, status)

	// Переоткрытие achieved → active легально (§5.2).
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/goals/"+payload.Goal.ID+"/status", `{"status":"active"}`)
	require.Equal(t, 200, status)

	// Архивирование убирает цель из списка по умолчанию.
	status, _ = workDelete(t, server, "writertoken", "/v1/desktop/goals/"+payload.Goal.ID)
	require.Equal(t, 200, status)
	status, body = workGet(t, server, "writertoken", "/v1/desktop/goals?workspace_id=proj-1")
	require.Equal(t, 200, status)
	require.NotContains(t, body, "Успеть к запуску")
	status, body = workGet(t, server, "writertoken", "/v1/desktop/goals?workspace_id=proj-1&include_archived=true")
	require.Equal(t, 200, status)
	require.Contains(t, body, "Успеть к запуску")
}

// Цель с критериями: сервер сам считает прогресс (§5.2 — клиент не выдумывает проценты).
func TestTeamOSGoalProgressFromCriteria(t *testing.T) {
	store := newFakeTeamOSStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "writer"}))

	status, body := workPost(t, server, "writertoken", "/v1/desktop/goals",
		`{"title":"Цель с критериями","workspace_id":"proj-1","progress_kind":"criteria",
		  "criteria":[{"title":"Обзор","kind":"checkbox","done":true},{"title":"Прототипы","kind":"count","target":4,"current":2}]}`)
	require.Equal(t, 201, status, body)
	var payload struct {
		Goal struct {
			ID       string   `json:"id"`
			Progress *float64 `json:"progress"`
		} `json:"goal"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.NotNil(t, payload.Goal.Progress)
	// (1 + 0.5) / 2 = 0.75; в desktop-проекции прогресс — проценты 0..100.
	require.InDelta(t, 75, *payload.Goal.Progress, 1e-9)

	// Некорректный критерий — 422, не частичное сохранение.
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/goals",
		`{"title":"Плохие критерии","workspace_id":"proj-1","criteria":[{"title":"X","kind":"count"}]}`)
	require.Equal(t, 422, status)
}

// Доступ (§15): не-участник не видит ни цели, ни обсуждения, ни бюджеты —
// 404-маскинг вместо 403, чтобы не раскрывать существование.
func TestTeamOSWorkspaceAccess(t *testing.T) {
	store := newFakeTeamOSStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-2", Name: "Личный", OwnerID: "writer"}))
	store.seedGoal(t, "goal-hidden", "proj-2", "Секретная цель")

	// reader — не владелец и не участник: 404.
	status, _ := workGet(t, server, "readertoken", "/v1/desktop/goals?workspace_id=proj-2")
	require.Equal(t, 404, status)
	status, _ = workGet(t, server, "readertoken", "/v1/desktop/goals/goal-hidden")
	require.Equal(t, 404, status)
	status, _ = workGet(t, server, "readertoken", "/v1/desktop/discussions?workspace_id=proj-2")
	require.Equal(t, 404, status)
	status, _ = workGet(t, server, "readertoken", "/v1/desktop/activity?workspace_id=proj-2")
	require.Equal(t, 404, status)

	// После добавления в участники — чтение открыто.
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/workspaces/proj-2/members", `{"user_id":"reader"}`)
	require.Equal(t, 200, status)
	status, body := workGet(t, server, "readertoken", "/v1/desktop/goals?workspace_id=proj-2")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, "Секретная цель")
}

// ---- Stages (§8.3) ----

func TestTeamOSStages(t *testing.T) {
	store := newFakeTeamOSStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "writer"}))
	store.seedGoal(t, "goal-1", "proj-1", "Цель этапа")

	status, body := workPost(t, server, "writertoken", "/v1/desktop/workspaces/proj-1/stages",
		`{"title":"Проектирование","goal_id":"goal-1","entry_criteria":["спека заморожена"]}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Stage workspace.WorkStage `json:"stage"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.Equal(t, "planned", created.Stage.Status)
	require.Equal(t, "goal-1", created.Stage.GoalID)

	status, body = workPost(t, server, "writertoken", "/v1/desktop/workspaces/proj-1/stages", `{"title":"Реализация"}`)
	require.Equal(t, 201, status, body)
	var second struct {
		Stage workspace.WorkStage `json:"stage"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &second))

	// Переход этапа: planned → active → completed; переоткрытие completed →
	// active → planned (§8.2: done открывается только в active).
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/stages/"+created.Stage.ID+"/transition", `{"status":"active"}`)
	require.Equal(t, 200, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/stages/"+created.Stage.ID+"/transition", `{"status":"completed"}`)
	require.Equal(t, 200, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/stages/"+created.Stage.ID+"/transition", `{"status":"planned"}`)
	require.Equal(t, 422, status) // completed → planned запрещён
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/stages/"+created.Stage.ID+"/transition", `{"status":"active"}`)
	require.Equal(t, 200, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/stages/"+created.Stage.ID+"/transition", `{"status":"planned"}`)
	require.Equal(t, 200, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/stages/"+created.Stage.ID+"/transition", `{"status":"bogus"}`)
	require.Equal(t, 422, status)

	// PATCH со сменой статуса в обход машины — тоже 422 (planned → completed).
	status, _ = workPatch(t, server, "writertoken", "/v1/desktop/stages/"+created.Stage.ID, `{"status":"completed"}`)
	require.Equal(t, 422, status)

	// Порядок: [s2, s1].
	status, body = workPost(t, server, "writertoken", "/v1/desktop/workspaces/proj-1/stages/reorder",
		`{"stage_ids":["`+second.Stage.ID+`","`+created.Stage.ID+`"]}`)
	require.Equal(t, 200, status, body)
	status, body = workGet(t, server, "writertoken", "/v1/desktop/workspaces/proj-1/stages")
	require.Equal(t, 200, status)
	var listed struct {
		Stages []workspace.WorkStage `json:"stages"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &listed))
	require.Len(t, listed.Stages, 2)
	require.Equal(t, "Реализация", listed.Stages[0].Title)
	require.Equal(t, "Проектирование", listed.Stages[1].Title)

	// Чужой workspace в stage_ids — 422.
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/workspaces/proj-1/stages/reorder", `{"stage_ids":["nope"]}`)
	require.Equal(t, 422, status)
}

// ---- Discussions (§9.3): закрытое обсуждение не принимает сообщения ----

func TestTeamOSDiscussions(t *testing.T) {
	store := newFakeTeamOSStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "writer"}))

	status, body := workPost(t, server, "writertoken", "/v1/desktop/discussions",
		`{"workspace_id":"proj-1","title":"Архитектура запросов","body":"Как режем сервисы?"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Discussion workspace.WorkDiscussion `json:"discussion"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.Equal(t, "open", created.Discussion.State)

	// Сообщение в открытом обсуждении.
	status, body = workPost(t, server, "writertoken", "/v1/desktop/discussions/"+created.Discussion.ID+"/messages", `{"body":"Делим по скоупам"}`)
	require.Equal(t, 201, status, body)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/discussions/"+created.Discussion.ID+"/messages", `{"body":"  "}`)
	require.Equal(t, 422, status)

	// Закрытие: автор может; сообщение в закрытое — 409.
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/discussions/"+created.Discussion.ID+"/close", `{}`)
	require.Equal(t, 200, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/discussions/"+created.Discussion.ID+"/messages", `{"body":"позднее сообщение"}`)
	require.Equal(t, 409, status)

	// Переоткрытие — снова можно писать.
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/discussions/"+created.Discussion.ID+"/reopen", `{}`)
	require.Equal(t, 200, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/discussions/"+created.Discussion.ID+"/messages", `{"body":"продолжаем"}`)
	require.Equal(t, 201, status)

	// Список обсуждений и сообщений.
	status, body = workGet(t, server, "writertoken", "/v1/desktop/discussions?workspace_id=proj-1")
	require.Equal(t, 200, status)
	var discussions struct {
		Discussions []workspace.WorkDiscussion `json:"discussions"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &discussions))
	require.Len(t, discussions.Discussions, 1)
	// Начальное body + «продолжаем»; заблокированное в закрытом не считано.
	require.Equal(t, 3, discussions.Discussions[0].MessageCount)

	status, body = workGet(t, server, "writertoken", "/v1/desktop/discussions/"+created.Discussion.ID+"/messages")
	require.Equal(t, 200, status)
	var messages struct {
		Messages []workspace.WorkDiscussionMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &messages))
	require.Len(t, messages.Messages, 3)
	require.Equal(t, "Как режем сервисы?", messages.Messages[0].Body)
}

// ---- Activity (§10.4): пагинация назад по курсору, фильтры ----

func TestTeamOSActivityPagination(t *testing.T) {
	store := newFakeTeamOSStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "writer"}))
	// Доступ по goal_id проверяется через существующую цель (§15).
	store.seedGoal(t, "goal-1", "proj-1", "Цель ленты")

	// 5 событий напрямую через стор; kind/goal чередуем для фильтров.
	for i := 1; i <= 5; i++ {
		kind := "task.updated"
		if i%2 == 1 {
			kind = "goal.created"
		}
		require.NoError(t, store.RecordWorkActivity(context.Background(), &workspace.WorkActivity{
			Kind: kind, Actor: "writer", ProjectID: "proj-1",
			GoalID:  map[bool]string{true: "goal-1", false: ""}[i%2 == 1],
			Summary: fmt.Sprintf("событие %d", i),
		}))
	}

	// Страница 1: limit=2, свежие впереди.
	status, body := workGet(t, server, "writertoken", "/v1/desktop/activity?workspace_id=proj-1&limit=2")
	require.Equal(t, 200, status, body)
	var page1 struct {
		Items      []workspace.WorkActivity `json:"items"`
		NextCursor string                   `json:"next_cursor"`
		HasMore    bool                     `json:"has_more"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &page1))
	require.Len(t, page1.Items, 2)
	require.Equal(t, int64(5), page1.Items[0].ID)
	require.True(t, page1.HasMore)
	require.NotEmpty(t, page1.NextCursor)

	// Страница 2 по курсору.
	status, body = workGet(t, server, "writertoken", "/v1/desktop/activity?workspace_id=proj-1&limit=2&cursor="+page1.NextCursor)
	require.Equal(t, 200, status, body)
	var page2 struct {
		Items []workspace.WorkActivity `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &page2))
	require.Len(t, page2.Items, 2)
	require.Equal(t, int64(3), page2.Items[0].ID)

	// Фильтр по kind.
	status, body = workGet(t, server, "writertoken", "/v1/desktop/activity?workspace_id=proj-1&kinds=goal.created")
	require.Equal(t, 200, status)
	var filtered struct {
		Items []workspace.WorkActivity `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &filtered))
	require.Len(t, filtered.Items, 3)
	for _, it := range filtered.Items {
		require.Equal(t, "goal.created", it.Kind)
	}

	// Фильтр по goal_id: только события с goal-1 (3 штуки).
	status, body = workGet(t, server, "writertoken", "/v1/desktop/activity?goal_id=goal-1")
	require.Equal(t, 200, status)
	require.NoError(t, json.Unmarshal([]byte(body), &filtered))
	require.Len(t, filtered.Items, 3)

	// Инкрементальная синхронизация: since=3 → 4,5 по возрастанию.
	status, body = workGet(t, server, "writertoken", "/v1/desktop/activity?workspace_id=proj-1&since=3")
	require.Equal(t, 200, status)
	var since struct {
		Items []workspace.WorkActivity `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &since))
	require.Len(t, since.Items, 2)
	require.Equal(t, int64(4), since.Items[0].ID)

	// Без scope — 422.
	status, _ = workGet(t, server, "writertoken", "/v1/desktop/activity")
	require.Equal(t, 422, status)
}

// ---- Budgets (§12.3): валидация лимитов и архив ----

func TestTeamOSBudgets(t *testing.T) {
	store := newFakeTeamOSStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "writer"}))

	// Валидации: неизвестный scope_kind (422 от scopeWorkspaceID), нет лимита,
	// отрицательный лимит (422 от стора).
	status, _ := workPost(t, server, "writertoken", "/v1/desktop/budgets",
		`{"scope_kind":"galaxy","scope_id":"proj-1","limit_usd":10}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/budgets",
		`{"scope_kind":"workspace","scope_id":"proj-1"}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/budgets",
		`{"scope_kind":"workspace","scope_id":"proj-1","limit_usd":-5}`)
	require.Equal(t, 422, status)

	status, body := workPost(t, server, "writertoken", "/v1/desktop/budgets",
		`{"scope_kind":"workspace","scope_id":"proj-1","limit_usd":100,"warn_threshold_pct":70}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Budget workspace.WorkBudget `json:"budget"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.Equal(t, 70, created.Budget.WarnThresholdPct)
	require.Equal(t, "total", created.Budget.PeriodKind) // дефолт периода
	require.Equal(t, "warn", created.Budget.OnExceed)    // дефолт действия

	// Список по scope.
	status, body = workGet(t, server, "writertoken", "/v1/desktop/budgets?scope_kind=workspace&scope_id=proj-1")
	require.Equal(t, 200, status)
	require.Contains(t, body, created.Budget.ID)

	// PATCH лимита.
	status, _ = workPatch(t, server, "writertoken", "/v1/desktop/budgets/"+created.Budget.ID, `{"limit_usd":200}`)
	require.Equal(t, 200, status)

	// Архивирование убирает из списка.
	status, _ = workDelete(t, server, "writertoken", "/v1/desktop/budgets/"+created.Budget.ID)
	require.Equal(t, 200, status)
	status, body = workGet(t, server, "writertoken", "/v1/desktop/budgets?scope_kind=workspace&scope_id=proj-1")
	require.Equal(t, 200, status)
	require.NotContains(t, body, created.Budget.ID)

	// Бюджет по цели: scope_id цели резолвится в её workspace (§12.3).
	store.seedGoal(t, "goal-1", "proj-1", "Цель с бюджетом")
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/budgets",
		`{"scope_kind":"goal","scope_id":"goal-1","limit_tokens":50000}`)
	require.Equal(t, 201, status)
	status, body = workGet(t, server, "writertoken", "/v1/desktop/budgets?scope_kind=goal&scope_id=goal-1")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, "50000")
}

// ---- Task dependencies (§7.3): циклы запрещены ----

func TestTeamOSDependencyCycle(t *testing.T) {
	store := newFakeTeamOSStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "writer"}))

	createTask := func(title string) string {
		status, body := workPost(t, server, "writertoken", "/v1/desktop/tasks",
			fmt.Sprintf(`{"title":%q,"project_id":"proj-1"}`, title))
		require.Equal(t, 201, status, body)
		var created struct {
			Task desktopTask `json:"task"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &created))
		return created.Task.ID
	}
	t1, t2, t3 := createTask("первая"), createTask("вторая"), createTask("третья")

	// Самоссылка — 422 на уровне хендлера.
	status, _ := workPost(t, server, "writertoken", "/v1/desktop/tasks/"+t1+"/dependencies",
		`{"linked_task_id":"`+t1+`","kind":"blocks"}`)
	require.Equal(t, 422, status)

	// t1 → t2 — легально.
	status, body := workPost(t, server, "writertoken", "/v1/desktop/tasks/"+t1+"/dependencies",
		`{"linked_task_id":"`+t2+`","kind":"blocks"}`)
	require.Equal(t, 201, status, body)

	// t2 → t1 — цикл длины 2, 409.
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/tasks/"+t2+"/dependencies",
		`{"linked_task_id":"`+t1+`","kind":"blocks"}`)
	require.Equal(t, 409, status)

	// Удлинение цепочки: t2 → t3, затем t3 → t1 замкнула бы цикл — 409.
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/tasks/"+t2+"/dependencies",
		`{"linked_task_id":"`+t3+`","kind":"depends_on"}`)
	require.Equal(t, 201, status)
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/tasks/"+t3+"/dependencies",
		`{"linked_task_id":"`+t1+`","kind":"depends_on"}`)
	require.Equal(t, 409, status)

	// Связь не связывающая порядок (related) — цикл допустим семантикой вида.
	status, _ = workPost(t, server, "writertoken", "/v1/desktop/tasks/"+t2+"/dependencies",
		`{"linked_task_id":"`+t1+`","kind":"related"}`)
	require.Equal(t, 201, status)

	// Граф workspace показывает рёбра.
	status, body = workGet(t, server, "writertoken", "/v1/desktop/workspaces/proj-1/dependencies")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, `"blocks"`)
}

// ---- Cost (§12.4): без журнала стоимости — честный complete:false ----

func TestTeamOSCostSummaryWithoutJournal(t *testing.T) {
	store := newFakeTeamOSStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "writer"}))

	status, body := workGet(t, server, "writertoken", "/v1/desktop/cost/summary?scope=workspace&scope_id=proj-1")
	require.Equal(t, 200, status, body)
	var summary struct {
		Scope      string           `json:"scope"`
		Workspace  string           `json:"workspace_id"`
		Complete   bool             `json:"complete"`
		Note       string           `json:"note"`
		BudgetsRaw []map[string]any `json:"budgets"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &summary))
	require.Equal(t, "workspace", summary.Scope)
	require.Equal(t, "proj-1", summary.Workspace)
	require.False(t, summary.Complete)
	require.NotEmpty(t, summary.Note)
	require.NotNil(t, summary.BudgetsRaw) // budgets — пустой список, не null
}

// ---- Overview projections (§14): смоук формы ответа ----

func TestTeamOSOverviewProjections(t *testing.T) {
	store := newFakeTeamOSStore()
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "writer"}))
	store.seedGoal(t, "goal-1", "proj-1", "Цель для overview")

	status, body := workGet(t, server, "writertoken", "/v1/desktop/workspaces/proj-1/overview")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, "teamos.workspace_overview/1")

	status, body = workGet(t, server, "writertoken", "/v1/desktop/goals/goal-1/overview")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, "teamos.goal_overview/1")
}

// ---- 501: стор без Team OS отвечает teamOSUnavailable ----

func TestTeamOSUnavailableWithoutTeamStore(t *testing.T) {
	store := newFakeDesktopStore() // без teamOSStore
	server := newDesktopServer(t, store, &fakeDesktopEvents{}, nil)
	defer server.Close()
	require.NoError(t, store.CreateWorkProject(context.Background(), &workspace.WorkProject{ID: "proj-1", Name: "Запуск", OwnerID: "writer"}))

	// Легаси-путь создания цели продолжает работать (сага-журнал).
	status, body := workPost(t, server, "writertoken", "/v1/desktop/goals",
		`{"title":"Легаси-цель","workspace_id":"proj-1"}`)
	require.Equal(t, 201, status, body)

	// Остальные Team OS маршруты — 501.
	status, _ = workGet(t, server, "writertoken", "/v1/desktop/workspaces/proj-1/stages")
	require.Equal(t, 501, status)
	status, _ = workGet(t, server, "writertoken", "/v1/desktop/discussions?workspace_id=proj-1")
	require.Equal(t, 501, status)
	status, _ = workGet(t, server, "writertoken", "/v1/desktop/activity?workspace_id=proj-1")
	require.Equal(t, 501, status)
	status, _ = workGet(t, server, "writertoken", "/v1/desktop/budgets?scope_kind=workspace&scope_id=proj-1")
	require.Equal(t, 501, status)
	status, _ = workGet(t, server, "writertoken", "/v1/desktop/workspaces/proj-1/overview")
	require.Equal(t, 501, status)
}
