package main

// Tests for the Personal Work OS HTTP surface (audit §4): the
// fakeWorkOSStore pattern from artifactlifecycle_test.go — an in-memory
// store implementing the router's interface, a real RBAC gate and
// httptest-based requests. The supervisor analyzer is injected as a stub so
// no test ever touches an LLM.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// fakeWorkOSStore satisfies the Work OS router's storage surface without a
// database: maps keyed by row id, visibility and filters mirrored from the
// real store.
type fakeWorkOSStore struct {
	mu sync.Mutex

	tasks        map[string]*workspace.WorkTask
	projects     map[string]*workspace.WorkProject
	inbox        map[string]*workspace.WorkInboxItem
	participants map[string][]workspace.WorkTaskParticipant
	dependencies map[string][]workspace.WorkTaskDependency
	blocks       map[string]*workspace.WorkTaskBlock
	execTasks    map[string]*workspace.Task
	execProjects map[string]workspace.Project
	runs         map[string][]workspace.Run
	sessions     map[string]*workspace.WorkSession
	events       []workspace.WorkTaskEvent
	users        []workspace.User
	audits       []storedAudit
	nextEventID  int64
}

var _ workOSStore = (*fakeWorkOSStore)(nil)

func newFakeWorkOSStore() *fakeWorkOSStore {
	return &fakeWorkOSStore{
		tasks:        map[string]*workspace.WorkTask{},
		projects:     map[string]*workspace.WorkProject{},
		inbox:        map[string]*workspace.WorkInboxItem{},
		participants: map[string][]workspace.WorkTaskParticipant{},
		dependencies: map[string][]workspace.WorkTaskDependency{},
		blocks:       map[string]*workspace.WorkTaskBlock{},
		execTasks:    map[string]*workspace.Task{},
		execProjects: map[string]workspace.Project{},
		runs:         map[string][]workspace.Run{},
		sessions:     map[string]*workspace.WorkSession{},
		users: []workspace.User{
			{ID: "reader", Name: "Иван"},
			{ID: "writer", Name: "Мария"},
			{ID: "writer2", Name: "Пётр"},
		},
	}
}

func (f *fakeWorkOSStore) taskVisibleLocked(t *workspace.WorkTask, userID string) bool {
	if t.OwnerID == userID || t.CreatedBy == userID {
		return true
	}
	for _, p := range f.participants[t.ID] {
		if p.UserID == userID {
			return true
		}
	}
	return false
}

func (f *fakeWorkOSStore) CreateWorkTask(_ context.Context, t *workspace.WorkTask) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now().UTC()
	t.CreatedAt, t.UpdatedAt = now, now
	t.Status = workspace.NormalizeWorkStatus(t.Status)
	t.Priority = workspace.NormalizeWorkPriority(t.Priority)
	t.DeadlineType = workspace.NormalizeDeadlineType(t.DeadlineType)
	t.Tags = workspace.NormalizeWorkTags(t.Tags)
	if t.ContextRefs == nil {
		t.ContextRefs = []workspace.WorkContextRef{}
	}
	if t.SourceRefs == nil {
		t.SourceRefs = []workspace.WorkContextRef{}
	}
	if _, exists := f.tasks[t.ID]; exists {
		return workspace.ErrConflict
	}
	copy := *t
	f.tasks[t.ID] = &copy
	return nil
}

func (f *fakeWorkOSStore) GetWorkTask(_ context.Context, id string) (*workspace.WorkTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok {
		return nil, workspace.ErrNotFound
	}
	copy := *t
	return &copy, nil
}

func (f *fakeWorkOSStore) UpdateWorkTask(_ context.Context, t *workspace.WorkTask) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.tasks[t.ID]; !ok {
		return workspace.ErrNotFound
	}
	t.UpdatedAt = time.Now().UTC()
	t.Status = workspace.NormalizeWorkStatus(t.Status)
	t.Priority = workspace.NormalizeWorkPriority(t.Priority)
	t.DeadlineType = workspace.NormalizeDeadlineType(t.DeadlineType)
	t.Tags = workspace.NormalizeWorkTags(t.Tags)
	copy := *t
	f.tasks[t.ID] = &copy
	return nil
}

func (f *fakeWorkOSStore) DeleteWorkTask(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.tasks[id]; !ok {
		return workspace.ErrNotFound
	}
	delete(f.tasks, id)
	delete(f.participants, id)
	delete(f.dependencies, id)
	for blockID, b := range f.blocks {
		if b.TaskID == id {
			delete(f.blocks, blockID)
		}
	}
	kept := []workspace.WorkTaskEvent{}
	for _, e := range f.events {
		if e.TaskID != id {
			kept = append(kept, e)
		}
	}
	f.events = kept
	return nil
}

func (f *fakeWorkOSStore) matchTaskLocked(t *workspace.WorkTask, fl workspace.WorkTaskFilter) bool {
	if len(fl.Statuses) > 0 {
		found := false
		for _, st := range fl.Statuses {
			if workspace.NormalizeWorkStatus(st) == t.Status {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if fl.ProjectID != "" && t.ProjectID != fl.ProjectID {
		return false
	}
	if fl.SagaID != "" && t.SagaID != fl.SagaID {
		return false
	}
	if fl.ParticipantID != "" {
		if t.OwnerID != fl.ParticipantID {
			found := false
			for _, p := range f.participants[t.ID] {
				if p.UserID == fl.ParticipantID {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	if len(fl.Tags) > 0 {
		// The store folds filter input through NormalizeWorkTags (AND semantics).
		for _, want := range workspace.NormalizeWorkTags(fl.Tags) {
			found := false
			for _, tag := range t.Tags {
				if tag == want {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	if q := strings.ToLower(strings.TrimSpace(fl.Query)); q != "" {
		hay := strings.ToLower(t.Title + " " + t.Description + " " + t.Intent)
		if !strings.Contains(hay, q) {
			return false
		}
	}
	now := time.Now().UTC()
	switch fl.Due {
	case "overdue":
		if t.Deadline == nil || !t.Deadline.Before(now) || !workdayActive(t) {
			return false
		}
	case "today":
		if !sameWorkDay(t.Deadline, now.Format("2006-01-02"), time.UTC) {
			return false
		}
	case "week":
		if t.Deadline == nil || !t.Deadline.Before(now.Add(7*24*time.Hour)) || !workdayActive(t) {
			return false
		}
	case "none":
		if t.Deadline != nil {
			return false
		}
	}
	return true
}

func (f *fakeWorkOSStore) ListWorkTasks(_ context.Context, fl workspace.WorkTaskFilter) ([]workspace.WorkTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkTask{}
	for _, t := range f.tasks {
		if !f.taskVisibleLocked(t, fl.UserID) || !f.matchTaskLocked(t, fl) {
			continue
		}
		out = append(out, *t)
	}
	switch fl.Sort {
	case "deadline":
		sortWorkTasks(out, func(a, b workspace.WorkTask) bool {
			if a.Deadline == nil || b.Deadline == nil {
				return a.Deadline != nil
			}
			return a.Deadline.Before(*b.Deadline)
		})
	case "priority":
		rank := map[string]int{"critical": 0, "high": 1, "medium": 2, "low": 3}
		sortWorkTasks(out, func(a, b workspace.WorkTask) bool { return rank[a.Priority] < rank[b.Priority] })
	case "created":
		sortWorkTasks(out, func(a, b workspace.WorkTask) bool { return a.CreatedAt.After(b.CreatedAt) })
	default:
		sortWorkTasks(out, func(a, b workspace.WorkTask) bool { return a.UpdatedAt.After(b.UpdatedAt) })
	}
	if fl.Offset > 0 {
		if fl.Offset >= len(out) {
			return []workspace.WorkTask{}, nil
		}
		out = out[fl.Offset:]
	}
	if fl.Limit > 0 && len(out) > fl.Limit {
		out = out[:fl.Limit]
	}
	return out, nil
}

func sortWorkTasks(tasks []workspace.WorkTask, less func(a, b workspace.WorkTask) bool) {
	for i := 1; i < len(tasks); i++ {
		for j := i; j > 0 && less(tasks[j], tasks[j-1]); j-- {
			tasks[j], tasks[j-1] = tasks[j-1], tasks[j]
		}
	}
}

func (f *fakeWorkOSStore) CountWorkTasks(_ context.Context, fl workspace.WorkTaskFilter) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, t := range f.tasks {
		if f.taskVisibleLocked(t, fl.UserID) && f.matchTaskLocked(t, fl) {
			n++
		}
	}
	return n, nil
}

func (f *fakeWorkOSStore) ListWorkTaskParticipants(_ context.Context, taskID string) ([]workspace.WorkTaskParticipant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]workspace.WorkTaskParticipant{}, f.participants[taskID]...)
	return out, nil
}

// inboxList is a test-only snapshot of every stored inbox item.
func (f *fakeWorkOSStore) inboxList() []*workspace.WorkInboxItem {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*workspace.WorkInboxItem, 0, len(f.inbox))
	for _, item := range f.inbox {
		out = append(out, item)
	}
	return out
}

func (f *fakeWorkOSStore) AddWorkTaskParticipant(_ context.Context, p *workspace.WorkTaskParticipant) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p.Role = workspace.NormalizeParticipantRole(p.Role)
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	for _, existing := range f.participants[p.TaskID] {
		if existing.UserID == p.UserID && existing.Role == p.Role {
			return nil
		}
	}
	f.participants[p.TaskID] = append(f.participants[p.TaskID], *p)
	return nil
}

func (f *fakeWorkOSStore) RemoveWorkTaskParticipant(_ context.Context, taskID, userID, role string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	kept := []workspace.WorkTaskParticipant{}
	removed := false
	for _, p := range f.participants[taskID] {
		if p.UserID == userID && (role == "" || p.Role == workspace.NormalizeParticipantRole(role)) {
			removed = true
			continue
		}
		kept = append(kept, p)
	}
	if !removed {
		return workspace.ErrNotFound
	}
	f.participants[taskID] = kept
	return nil
}

func (f *fakeWorkOSStore) ListWorkTaskDependencies(_ context.Context, taskID string) ([]workspace.WorkTaskDependency, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkTaskDependency{}
	for _, d := range f.dependencies[taskID] {
		d.LinkedTitle = ""
		if linked, ok := f.tasks[d.LinkedTaskID]; ok {
			d.LinkedTitle = linked.Title
		}
		out = append(out, d)
	}
	return out, nil
}

func (f *fakeWorkOSStore) AddWorkTaskDependency(_ context.Context, d *workspace.WorkTaskDependency) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	d.Kind = workspace.NormalizeDependencyKind(d.Kind)
	// Семантика реального стора (workspace/workos.go): самоссылка запрещена,
	// упорядочивающие связи не могут создать цикл — при попытке ErrConflict.
	if d.TaskID == d.LinkedTaskID {
		return errors.New("task cannot depend on itself")
	}
	if d.Kind == "blocks" || d.Kind == "depends_on" {
		adj := map[string][]string{}
		for taskID, rows := range f.dependencies {
			for _, e := range rows {
				if e.Kind == "blocks" || e.Kind == "depends_on" {
					adj[taskID] = append(adj[taskID], e.LinkedTaskID)
				}
			}
		}
		visited := map[string]bool{}
		queue := []string{d.LinkedTaskID}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			if cur == d.TaskID {
				return workspace.ErrConflict
			}
			if visited[cur] {
				continue
			}
			visited[cur] = true
			queue = append(queue, adj[cur]...)
		}
	}
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now().UTC()
	}
	for _, existing := range f.dependencies[d.TaskID] {
		if existing.LinkedTaskID == d.LinkedTaskID && existing.Kind == d.Kind {
			return nil
		}
	}
	f.dependencies[d.TaskID] = append(f.dependencies[d.TaskID], *d)
	return nil
}

func (f *fakeWorkOSStore) RemoveWorkTaskDependency(_ context.Context, taskID, linkedTaskID, kind string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	kept := []workspace.WorkTaskDependency{}
	removed := false
	for _, d := range f.dependencies[taskID] {
		if d.LinkedTaskID == linkedTaskID && (kind == "" || d.Kind == workspace.NormalizeDependencyKind(kind)) {
			removed = true
			continue
		}
		kept = append(kept, d)
	}
	if !removed {
		return workspace.ErrNotFound
	}
	f.dependencies[taskID] = kept
	return nil
}

func (f *fakeWorkOSStore) RecordWorkTaskEvent(_ context.Context, e *workspace.WorkTaskEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextEventID++
	e.ID = f.nextEventID
	if e.Payload == nil {
		e.Payload = json.RawMessage(`{}`)
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	f.events = append(f.events, *e)
	return nil
}

func (f *fakeWorkOSStore) ListWorkTaskEvents(_ context.Context, taskID string, limit int) ([]workspace.WorkTaskEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkTaskEvent{}
	for i := len(f.events) - 1; i >= 0; i-- {
		if f.events[i].TaskID == taskID {
			out = append(out, f.events[i])
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeWorkOSStore) eventKinds(taskID string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	kinds := []string{}
	for _, e := range f.events {
		if taskID == "" || e.TaskID == taskID {
			kinds = append(kinds, e.Kind)
		}
	}
	return kinds
}

func (f *fakeWorkOSStore) CreateWorkProject(_ context.Context, p *workspace.WorkProject) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.projects[p.ID]; ok {
		return workspace.ErrConflict
	}
	now := time.Now().UTC()
	p.CreatedAt, p.UpdatedAt = now, now
	if p.Status == "" {
		p.Status = "active"
	}
	if p.Tags == nil {
		p.Tags = []string{}
	}
	if p.ContextRefs == nil {
		p.ContextRefs = []workspace.WorkContextRef{}
	}
	if p.RelatedProjects == nil {
		p.RelatedProjects = []string{}
	}
	copy := *p
	f.projects[p.ID] = &copy
	return nil
}

func (f *fakeWorkOSStore) UpdateWorkProject(_ context.Context, p *workspace.WorkProject) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.projects[p.ID]; !ok {
		return workspace.ErrNotFound
	}
	p.UpdatedAt = time.Now().UTC()
	copy := *p
	f.projects[p.ID] = &copy
	return nil
}

func (f *fakeWorkOSStore) GetWorkProject(_ context.Context, id string) (*workspace.WorkProject, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.projects[id]
	if !ok {
		return nil, workspace.ErrNotFound
	}
	copy := *p
	return &copy, nil
}

// GetWorkSession — рабочая сессия (§12 этап 1): нужна git-активности сессии.
func (f *fakeWorkOSStore) GetWorkSession(_ context.Context, id string) (*workspace.WorkSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	session, ok := f.sessions[id]
	if !ok {
		return nil, workspace.ErrNotFound
	}
	copy := *session
	return &copy, nil
}

func (f *fakeWorkOSStore) ListWorkProjects(_ context.Context) ([]workspace.WorkProject, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkProject{}
	for _, p := range f.projects {
		if !p.Archived {
			out = append(out, *p)
		}
	}
	sortProjects(out)
	return out, nil
}

func sortProjects(projects []workspace.WorkProject) {
	for i := 1; i < len(projects); i++ {
		for j := i; j > 0 && projects[j].UpdatedAt.After(projects[j-1].UpdatedAt); j-- {
			projects[j], projects[j-1] = projects[j-1], projects[j]
		}
	}
}

func (f *fakeWorkOSStore) CreateWorkInboxItem(_ context.Context, item *workspace.WorkInboxItem) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now().UTC()
	item.CreatedAt, item.UpdatedAt = now, now
	if item.State == "" {
		item.State = workspace.WorkInboxProcessing
	}
	copy := *item
	f.inbox[item.ID] = &copy
	return nil
}

func (f *fakeWorkOSStore) GetWorkInboxItem(_ context.Context, id string) (*workspace.WorkInboxItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	item, ok := f.inbox[id]
	if !ok {
		return nil, workspace.ErrNotFound
	}
	copy := *item
	return &copy, nil
}

func (f *fakeWorkOSStore) ListWorkInboxItems(_ context.Context, userID, state string) ([]workspace.WorkInboxItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkInboxItem{}
	for _, item := range f.inbox {
		if item.UserID != userID {
			continue
		}
		switch state {
		case "", "all":
		case "open":
			switch item.State {
			case workspace.WorkInboxProcessing, workspace.WorkInboxProposalReady,
				workspace.WorkInboxNeedsClarification, workspace.WorkInboxFailed, workspace.WorkInboxDeferred:
			default:
				continue
			}
		default:
			if item.State != state {
				continue
			}
		}
		out = append(out, *item)
	}
	sortInbox(out)
	return out, nil
}

func sortInbox(items []workspace.WorkInboxItem) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j].CreatedAt.After(items[j-1].CreatedAt); j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

func (f *fakeWorkOSStore) UpdateWorkInboxItem(_ context.Context, item *workspace.WorkInboxItem) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	existing, ok := f.inbox[item.ID]
	if !ok || existing.UserID != item.UserID {
		return workspace.ErrNotFound
	}
	item.UpdatedAt = time.Now().UTC()
	copy := *item
	f.inbox[item.ID] = &copy
	return nil
}

func (f *fakeWorkOSStore) ListUsers(_ context.Context) ([]workspace.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]workspace.User{}, f.users...), nil
}

func (f *fakeWorkOSStore) RecordAccessAudit(_ context.Context, actor, action, entityKind, entityID string, details map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audits = append(f.audits, storedAudit{actor: actor, action: action, entityKind: entityKind, entityID: entityID, details: details})
	return nil
}

func (f *fakeWorkOSStore) ListWorkTaskTags(_ context.Context, userID string) ([]workspace.ArtifactTagCount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	counts := map[string]int64{}
	for _, t := range f.tasks {
		if !f.taskVisibleLocked(t, userID) {
			continue
		}
		for _, tag := range t.Tags {
			counts[tag]++
		}
	}
	out := []workspace.ArtifactTagCount{}
	for tag, n := range counts {
		out = append(out, workspace.ArtifactTagCount{Tag: tag, Count: n})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Tag < out[j].Tag
	})
	return out, nil
}

func (f *fakeWorkOSStore) CreateWorkTaskBlock(_ context.Context, b *workspace.WorkTaskBlock) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b.Kind = workspace.NormalizeWorkBlockKind(b.Kind)
	if b.CreatedAt.IsZero() {
		b.CreatedAt = time.Now().UTC()
	}
	if _, exists := f.blocks[b.ID]; exists {
		return workspace.ErrConflict
	}
	copy := *b
	f.blocks[b.ID] = &copy
	return nil
}

func (f *fakeWorkOSStore) blockRowsLocked(taskID string) []workspace.WorkTaskBlock {
	out := []workspace.WorkTaskBlock{}
	for _, b := range f.blocks {
		if taskID == "" || b.TaskID == taskID {
			out = append(out, *b)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

func (f *fakeWorkOSStore) ListWorkTaskBlocks(_ context.Context, taskID string) ([]workspace.WorkTaskBlock, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.blockRowsLocked(taskID), nil
}

func (f *fakeWorkOSStore) ListWorkTaskBlocksBetween(_ context.Context, start, end time.Time) ([]workspace.WorkTaskBlock, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkTaskBlock{}
	for _, b := range f.blocks {
		if b.Start.Before(end) && b.End.After(start) {
			out = append(out, *b)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out, nil
}

func (f *fakeWorkOSStore) UpdateWorkTaskBlock(_ context.Context, b *workspace.WorkTaskBlock) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.blocks[b.ID]; !ok {
		return workspace.ErrNotFound
	}
	b.Kind = workspace.NormalizeWorkBlockKind(b.Kind)
	copy := *b
	f.blocks[b.ID] = &copy
	return nil
}

func (f *fakeWorkOSStore) DeleteWorkTaskBlock(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.blocks[id]; !ok {
		return workspace.ErrNotFound
	}
	delete(f.blocks, id)
	return nil
}

func (f *fakeWorkOSStore) DeleteWorkTaskBlocks(_ context.Context, taskID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, b := range f.blocks {
		if b.TaskID == taskID {
			delete(f.blocks, id)
		}
	}
	return nil
}

func (f *fakeWorkOSStore) GetUser(_ context.Context, id string) (workspace.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID == id {
			return u, nil
		}
	}
	return workspace.User{}, workspace.ErrNotFound
}

func (f *fakeWorkOSStore) GetProject(_ context.Context, id string) (workspace.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.execProjects[id]
	if !ok {
		return workspace.Project{}, workspace.ErrNotFound
	}
	return p, nil
}

func (f *fakeWorkOSStore) CreateTask(_ context.Context, t *workspace.Task) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.execTasks[t.ID]; exists {
		return workspace.ErrConflict
	}
	now := time.Now().UTC()
	t.CreatedAt, t.UpdatedAt = now, now
	copy := *t
	f.execTasks[t.ID] = &copy
	return nil
}

func (f *fakeWorkOSStore) ListRuns(_ context.Context, taskID string) ([]workspace.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]workspace.Run{}, f.runs[taskID]...)
	// The real store orders by created_at DESC — newest first.
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

// ---- HTTP helpers ----

func newWorkOSServer(t *testing.T, store workOSStore, analyzer workOSAnalyzer) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nwritertoken:writer:writer:*\ninternaltoken:kernel-internal:operator:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	registerWorkOSRoutesWith(workOSRoutesDeps{
		mux: mux, gate: gate, store: store, analyzer: analyzer,
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return httptest.NewServer(gate.Authenticate(mux))
}

func workRequest(t *testing.T, server *httptest.Server, method, token, path, body string) (int, string) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequest(method, server.URL+path, reader)
	require.NoError(t, err)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, string(raw)
}

func workPost(t *testing.T, server *httptest.Server, token, path, body string) (int, string) {
	return workRequest(t, server, http.MethodPost, token, path, body)
}

func workGet(t *testing.T, server *httptest.Server, token, path string) (int, string) {
	return workRequest(t, server, http.MethodGet, token, path, "")
}

func workPatch(t *testing.T, server *httptest.Server, token, path, body string) (int, string) {
	return workRequest(t, server, http.MethodPatch, token, path, body)
}

func workDelete(t *testing.T, server *httptest.Server, token, path string) (int, string) {
	return workRequest(t, server, http.MethodDelete, token, path, "")
}

func intPtr(n int) *int { return &n }

// ---- tasks ----

func TestWorkTaskCreateEmitsCreatedEvent(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	status, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks",
		`{"title":"Разобрать отчёт","priority":"high","estimated_minutes":90}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.True(t, strings.HasPrefix(created.Task.ID, "task-"), created.Task.ID)
	require.Equal(t, "reader", created.Task.OwnerID)
	require.Equal(t, "reader", created.Task.CreatedBy)
	require.Equal(t, "ready", created.Task.Status)
	require.Equal(t, "Иван", created.Task.OwnerName)

	kinds := store.eventKinds(created.Task.ID)
	require.Contains(t, kinds, "task.created")
	require.Len(t, store.audits, 1)
	require.Equal(t, "work_task.created", store.audits[0].action)
}

func TestWorkTaskCreateValidation(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	status, _ := workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"  "}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{not json`)
	require.Equal(t, 400, status)
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"x","estimated_minutes":-5}`)
	require.Equal(t, 422, status)
}

func TestWorkTaskPatchEmitsDiffEvents(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"Отчёт"}`)
	var created struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	// status → done stamps completed_at and records task.completed.
	status, body := workPatch(t, server, "readertoken", "/v1/dashboard/tasks/"+id, `{"status":"done"}`)
	require.Equal(t, 200, status, body)
	var done struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &done))
	require.NotNil(t, done.Task.CompletedAt)
	kinds := store.eventKinds(id)
	require.Contains(t, kinds, "task.status_changed")
	require.Contains(t, kinds, "task.completed")

	// a deadline change records task.deadline_changed (date-only = 18:00 UTC).
	status, body = workPatch(t, server, "readertoken", "/v1/dashboard/tasks/"+id, `{"deadline":"2026-12-05"}`)
	require.Equal(t, 200, status, body)
	var dl struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &dl))
	require.NotNil(t, dl.Task.Deadline)
	require.Equal(t, "2026-12-05T18:00:00Z", dl.Task.Deadline.UTC().Format(time.RFC3339))
	require.Equal(t, "target", dl.Task.DeadlineType)
	found := false
	for _, e := range store.events {
		if e.Kind == "task.deadline_changed" && e.TaskID == id {
			found = true
			payload := map[string]string{}
			require.NoError(t, json.Unmarshal(e.Payload, &payload))
			require.Equal(t, "2026-12-05T18:00:00Z", payload["to"])
		}
	}
	require.True(t, found, "task.deadline_changed must be recorded")

	// an owner change records task.assigned.
	status, body = workPatch(t, server, "readertoken", "/v1/dashboard/tasks/"+id, `{"owner_id":"writer"}`)
	require.Equal(t, 200, status, body)
	require.Contains(t, store.eventKinds(id), "task.assigned")

	// leaving done clears completed_at.
	status, body = workPatch(t, server, "readertoken", "/v1/dashboard/tasks/"+id, `{"status":"ready"}`)
	require.Equal(t, 200, status, body)
	var back struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &back))
	require.Nil(t, back.Task.CompletedAt)

	// no diff → no new events.
	before := len(store.events)
	status, _ = workPatch(t, server, "readertoken", "/v1/dashboard/tasks/"+id, `{"title":"Отчёт"}`)
	require.Equal(t, 200, status)
	require.Len(t, store.events, before)
}

func TestWorkTaskVisibility(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	_, body := workPost(t, server, "writertoken", "/v1/dashboard/tasks", `{"title":"Задача Марии"}`)
	var created struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	// Another user gets 404 on read and on mutation.
	status, _ := workGet(t, server, "readertoken", "/v1/dashboard/tasks/"+id)
	require.Equal(t, 404, status)
	status, _ = workPatch(t, server, "readertoken", "/v1/dashboard/tasks/"+id, `{"title":"взлом"}`)
	require.Equal(t, 404, status)
	status, _ = workDelete(t, server, "readertoken", "/v1/dashboard/tasks/"+id)
	require.Equal(t, 404, status)

	// The list only shows own/participating tasks.
	_, _ = workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"Задача Ивана"}`)
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/tasks")
	require.Equal(t, 200, status, body)
	var list struct {
		Tasks []workspace.WorkTask `json:"tasks"`
		Total int                  `json:"total"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Tasks, 1)
	require.Equal(t, "Задача Ивана", list.Tasks[0].Title)
	require.Equal(t, 1, list.Total)

	// A participant gains visibility.
	status, body = workPost(t, server, "writertoken", "/v1/dashboard/tasks/"+id+"/participants",
		`{"user_id":"reader","role":"reviewer"}`)
	require.Equal(t, 201, status, body)
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/tasks/"+id)
	require.Equal(t, 200, status, body)
}

func TestWorkTaskParticipantsAndDependencies(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"A"}`)
	var a struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &a))
	_, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"B"}`)
	var b struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &b))

	status, body := workPost(t, server, "readertoken",
		"/v1/dashboard/tasks/"+a.Task.ID+"/participants", `{"user_id":"writer"}`)
	require.Equal(t, 201, status, body)
	require.Contains(t, store.eventKinds(a.Task.ID), "task.participant_added")

	status, body = workPost(t, server, "readertoken",
		"/v1/dashboard/tasks/"+a.Task.ID+"/dependencies",
		fmt.Sprintf(`{"linked_task_id":%q,"kind":"blocks"}`, b.Task.ID))
	require.Equal(t, 201, status, body)
	require.Contains(t, store.eventKinds(a.Task.ID), "task.dependency_created")

	status, body = workGet(t, server, "readertoken", "/v1/dashboard/tasks/"+a.Task.ID)
	require.Equal(t, 200, status, body)
	require.Contains(t, body, `"dependencies"`)
	require.Contains(t, body, `"linked_title":"B"`)

	status, _ = workDelete(t, server, "readertoken",
		"/v1/dashboard/tasks/"+a.Task.ID+"/participants/writer")
	require.Equal(t, 200, status)
	status, _ = workDelete(t, server, "readertoken",
		"/v1/dashboard/tasks/"+a.Task.ID+"/dependencies/"+b.Task.ID)
	require.Equal(t, 200, status)
}

// ---- inbox ----

// waitInboxState polls the fake store until the item settles in the wanted
// state (the analysis is async by contract, §11.4).
func waitInboxState(t *testing.T, store *fakeWorkOSStore, itemID, state string) *workspace.WorkInboxItem {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		item := store.inbox[itemID]
		store.mu.Unlock()
		if item != nil && item.State == state {
			copy := *item
			return &copy
		}
		time.Sleep(5 * time.Millisecond)
	}
	store.mu.Lock()
	item := store.inbox[itemID]
	store.mu.Unlock()
	if item == nil {
		t.Fatalf("inbox item %s vanished", itemID)
	}
	t.Fatalf("inbox item %s stuck in %s, want %s", itemID, item.State, state)
	return nil
}

func stubAnalyzer(proposal *WorkProposal, classification string, err error) workOSAnalyzer {
	return func(context.Context, *workspace.WorkInboxItem, *workspace.User) ([]workProposalItem, error) {
		if err != nil {
			return nil, err
		}
		return []workProposalItem{{Classification: classification, Proposal: proposal}}, nil
	}
}

// stubMultiAnalyzer answers with several proposals — what the supervisor model
// returns for one message carrying several commitments.
func stubMultiAnalyzer(items ...workProposalItem) workOSAnalyzer {
	return func(context.Context, *workspace.WorkInboxItem, *workspace.User) ([]workProposalItem, error) {
		return items, nil
	}
}

func TestWorkInboxLifecycle(t *testing.T) {
	store := newFakeWorkOSStore()
	proposal := &WorkProposal{
		Task: WorkProposalTask{Title: "Разобрать производительность базы знаний", Priority: "high",
			Deadline: "2026-12-05T18:00:00Z", DeadlineType: "target"},
		Fields: []WorkProposalField{{Field: "title", Value: "Разобрать производительность базы знаний",
			Source: "user", Confidence: "high", Justification: "названо пользователем"}},
	}
	server := newWorkOSServer(t, store, stubAnalyzer(proposal, "task", nil))
	defer server.Close()

	status, body := workPost(t, server, "readertoken", "/v1/dashboard/inbox",
		`{"text":"до пятницы разобраться с производительностью базы знаний","source_kind":"message","source_ref":"msg-1","source_title":"чат"}`)
	require.Equal(t, 202, status, body)
	var posted struct {
		Item workspace.WorkInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &posted))
	require.Equal(t, workspace.WorkInboxProcessing, posted.Item.State)

	item := waitInboxState(t, store, posted.Item.ID, workspace.WorkInboxProposalReady)
	require.Equal(t, "task", item.Classification)

	// Accept with overrides: exactly ONE task, source_refs copied, applied.
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+posted.Item.ID+"/accept",
		`{"task":{"title":"Производительность БЗ","description":"найти узкое место"}}`)
	require.Equal(t, 200, status, body)
	var accepted struct {
		Item workspace.WorkInboxItem `json:"item"`
		Task workspace.WorkTask      `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &accepted))
	require.Equal(t, workspace.WorkInboxApplied, accepted.Item.State)
	require.Equal(t, accepted.Task.ID, accepted.Item.AppliedTaskID)
	require.NotNil(t, accepted.Item.DecidedAt)
	require.Equal(t, "Производительность БЗ", accepted.Task.Title)
	require.Equal(t, "найти узкое место", accepted.Task.Description)
	require.Equal(t, "ready", accepted.Task.Status)
	require.Len(t, accepted.Task.SourceRefs, 1)
	require.Equal(t, "message", accepted.Task.SourceRefs[0].Kind)
	require.Equal(t, "msg-1", accepted.Task.SourceRefs[0].Ref)
	require.Equal(t, "чат", accepted.Task.SourceRefs[0].Title)
	require.Contains(t, store.eventKinds(accepted.Task.ID), "task.created")
	audited := []string{}
	for _, audit := range store.audits {
		audited = append(audited, audit.action)
	}
	require.Contains(t, audited, "work_inbox.accepted")

	// Second accept is a no-op returning the same task (§11.6).
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+posted.Item.ID+"/accept", `{"task":{"title":"другое"}}`)
	require.Equal(t, 200, status, body)
	var again struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &again))
	require.Equal(t, accepted.Task.ID, again.Task.ID)
	created := 0
	for _, kind := range store.eventKinds("") {
		if kind == "task.created" {
			created++
		}
	}
	require.Equal(t, 1, created, "accept must create exactly one task")
}

func TestWorkInboxAcceptDedupeUpdatesExisting(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"Существующая задача"}`)
	var existing struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &existing))

	proposal := &WorkProposal{
		Task:           WorkProposalTask{Title: "Существующая задача"},
		DedupeTaskID:   existing.Task.ID,
		Links:          WorkProposalLinks{Duplicates: []WorkProposalDuplicate{{TaskID: existing.Task.ID, Title: "Существующая задача", Reason: "похожий заголовок"}}},
		Clarifications: []WorkProposalClarification{},
	}
	store.mu.Lock()
	store.inbox["wi-dedupe"] = &workspace.WorkInboxItem{
		ID: "wi-dedupe", UserID: "reader", Text: "не забыть существующую задачу",
		State: workspace.WorkInboxProposalReady, SourceKind: "message",
		Proposal: json.RawMessage(mustMarshal(proposal)),
	}
	store.mu.Unlock()

	status, body := workPost(t, server, "readertoken", "/v1/dashboard/inbox/wi-dedupe/accept", `{"task":{}}`)
	require.Equal(t, 200, status, body)
	var accepted struct {
		Item workspace.WorkInboxItem `json:"item"`
		Task workspace.WorkTask      `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &accepted))
	require.Equal(t, existing.Task.ID, accepted.Task.ID)
	require.Len(t, accepted.Task.SourceRefs, 1)
	require.Contains(t, store.eventKinds(existing.Task.ID), "task.updated")
	created := 0
	for _, kind := range store.eventKinds("") {
		if kind == "task.created" {
			created++
		}
	}
	require.Equal(t, 1, created) // only the seeded direct create
}

func TestWorkInboxDecisions(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, stubAnalyzer(nil, "info", nil))
	defer server.Close()

	// reject keeps the reason and locks the item.
	status, body := workPost(t, server, "readertoken", "/v1/dashboard/inbox",
		`{"text":"что-то ненужное"}`)
	require.Equal(t, 202, status, body)
	var posted struct {
		Item workspace.WorkInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &posted))
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+posted.Item.ID+"/reject", `{"reason":"не актуально"}`)
	require.Equal(t, 200, status, body)
	var rejected struct {
		Item workspace.WorkInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &rejected))
	require.Equal(t, workspace.WorkInboxRejected, rejected.Item.State)
	require.Equal(t, "не актуально", rejected.Item.Error)
	require.NotNil(t, rejected.Item.DecidedAt)
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+posted.Item.ID+"/accept", `{"task":{"title":"x"}}`)
	require.Equal(t, 409, status)

	// defer.
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/inbox", `{"text":"потом подумать"}`)
	require.Equal(t, 202, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &posted))
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+posted.Item.ID+"/defer", `{"until":"2026-12-10"}`)
	require.Equal(t, 200, status, body)
	var deferred struct {
		Item workspace.WorkInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &deferred))
	require.Equal(t, workspace.WorkInboxDeferred, deferred.Item.State)

	// merge glues the item onto an existing task.
	_, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"Контекстная задача"}`)
	var task struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &task))
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/inbox", `{"text":"деталь из чата"}`)
	require.Equal(t, 202, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &posted))
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+posted.Item.ID+"/merge",
		fmt.Sprintf(`{"task_id":%q}`, task.Task.ID))
	require.Equal(t, 200, status, body)
	var merged struct {
		Item workspace.WorkInboxItem `json:"item"`
		Task workspace.WorkTask      `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &merged))
	require.Equal(t, workspace.WorkInboxApplied, merged.Item.State)
	require.Len(t, merged.Task.SourceRefs, 1)
	require.Contains(t, merged.Task.SourceRefs[0].Ref, "wi-")
}

func TestWorkInboxClarifyAndRetry(t *testing.T) {
	store := newFakeWorkOSStore()
	proposal := &WorkProposal{Question: "Какой срок у задачи?", Task: WorkProposalTask{Title: "Неясная задача"}}
	server := newWorkOSServer(t, store, stubAnalyzer(proposal, "task", nil))
	defer server.Close()

	status, body := workPost(t, server, "readertoken", "/v1/dashboard/inbox", `{"text":"надо кое-что сделать"}`)
	require.Equal(t, 202, status, body)
	var posted struct {
		Item workspace.WorkInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &posted))
	waitInboxState(t, store, posted.Item.ID, workspace.WorkInboxNeedsClarification)

	// clarify keeps the pair and re-queues the analysis.
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+posted.Item.ID+"/clarify", `{"answer":"до пятницы"}`)
	require.Equal(t, 200, status, body)
	var clarified struct {
		Item workspace.WorkInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &clarified))
	require.Equal(t, workspace.WorkInboxProcessing, clarified.Item.State)
	item := waitInboxState(t, store, posted.Item.ID, workspace.WorkInboxNeedsClarification)
	p := decodeWorkProposal(item.Proposal)
	require.Len(t, p.Clarifications, 1)
	require.Equal(t, "Какой срок у задачи?", p.Clarifications[0].Question)
	require.Equal(t, "до пятницы", p.Clarifications[0].Answer)

	// retry re-queues failed items.
	store.mu.Lock()
	store.inbox["wi-failed"] = &workspace.WorkInboxItem{
		ID: "wi-failed", UserID: "reader", Text: "исходный текст", State: workspace.WorkInboxFailed,
		Error: "model exploded", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	store.mu.Unlock()
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/inbox/wi-failed/retry", `{}`)
	require.Equal(t, 200, status, body)
	var retried struct {
		Item workspace.WorkInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &retried))
	require.Equal(t, workspace.WorkInboxProcessing, retried.Item.State)
	require.Equal(t, "исходный текст", retried.Item.Text)

	// retry on a decided item is a conflict.
	store.mu.Lock()
	store.inbox["wi-applied"] = &workspace.WorkInboxItem{
		ID: "wi-applied", UserID: "reader", Text: "решено", State: workspace.WorkInboxApplied,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	store.mu.Unlock()
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/inbox/wi-applied/retry", `{}`)
	require.Equal(t, 409, status)
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/inbox/wi-missing/retry", `{}`)
	require.Equal(t, 404, status)
}

func TestWorkInboxAnalyzerFailure(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, stubAnalyzer(nil, "", fmt.Errorf("malformed model output")))
	defer server.Close()

	status, body := workPost(t, server, "readertoken", "/v1/dashboard/inbox", `{"text":"сохранить этот текст"}`)
	require.Equal(t, 202, status, body)
	var posted struct {
		Item workspace.WorkInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &posted))
	item := waitInboxState(t, store, posted.Item.ID, workspace.WorkInboxFailed)
	require.Equal(t, "сохранить этот текст", item.Text, "the original text must survive a failed analysis")
	require.Contains(t, item.Error, "malformed model output")
}

func TestWorkInboxScopeAndList(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, stubAnalyzer(nil, "info", nil))
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/dashboard/inbox", `{"text":"моё","group_key":"g1"}`)
	var mine struct {
		Item workspace.WorkInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &mine))
	_, _ = workPost(t, server, "writertoken", "/v1/dashboard/inbox", `{"text":"чужое"}`)

	status, body := workGet(t, server, "readertoken", "/v1/dashboard/inbox?state=all")
	require.Equal(t, 200, status, body)
	var list struct {
		Items []workspace.WorkInboxItem `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Items, 1)
	require.Equal(t, "моё", list.Items[0].Text)

	// A foreign item is not readable or mutable.
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+mine.Item.ID+"/reject", `{"reason":"x"}`)
	require.Equal(t, 200, status)
	store.mu.Lock()
	var foreignID string
	for id, item := range store.inbox {
		if item.UserID == "writer" {
			foreignID = id
		}
	}
	store.mu.Unlock()
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+foreignID+"/accept", `{"task":{"title":"x"}}`)
	require.Equal(t, 404, status)
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+foreignID+"/reject", `{}`)
	require.Equal(t, 404, status)
}

// ---- projects ----

func TestWorkProjectCRUD(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	// Writes need RoleWriter.
	status, _ := workPost(t, server, "readertoken", "/v1/dashboard/projects", `{"name":"База знаний"}`)
	require.Equal(t, 403, status)

	status, body := workPost(t, server, "writertoken", "/v1/dashboard/projects",
		`{"name":"База знаний","description":"рабочий контекст","tags":["kb"]}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Project workspace.WorkProject `json:"project"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.Equal(t, "writer", created.Project.OwnerID)
	require.Equal(t, "Мария", created.Project.OwnerName)
	require.Contains(t, store.eventKinds(created.Project.ID), "project.created")

	status, body = workPatch(t, server, "writertoken", "/v1/dashboard/projects/"+created.Project.ID,
		`{"status":"paused","owner_id":"reader"}`)
	require.Equal(t, 200, status, body)
	var updated struct {
		Project workspace.WorkProject `json:"project"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &updated))
	require.Equal(t, "paused", updated.Project.Status)
	require.Equal(t, "reader", updated.Project.OwnerID)
	require.Contains(t, store.eventKinds(created.Project.ID), "project.updated")

	status, body = workGet(t, server, "readertoken", "/v1/dashboard/projects")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, "База знаний")
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/projects/"+created.Project.ID)
	require.Equal(t, 200, status, body)
	status, _ = workGet(t, server, "readertoken", "/v1/dashboard/projects/missing")
	require.Equal(t, 404, status)
}

// ---- workday ----

func TestWorkdayFocusReasonsAndLoad(t *testing.T) {
	store := newFakeWorkOSStore()
	now := time.Now().UTC()
	today := now.Format("2006-01-02")
	past := now.Add(-48 * time.Hour).Format(time.RFC3339)
	seed := func(id, title, status, priority, deadlineType string, deadline *time.Time, est *int, start, end *time.Time) {
		store.tasks[id] = &workspace.WorkTask{
			ID: id, Title: title, Status: status, Priority: priority, OwnerID: "reader", CreatedBy: "reader",
			Deadline: deadline, DeadlineType: deadlineType, EstimatedMinutes: est,
			ScheduledStart: start, ScheduledEnd: end, Tags: []string{},
		}
	}
	overdueAt := mustTime(t, past)
	hardAt := mustTime(t, today+"T12:00:00Z")
	blockStart := mustTime(t, today+"T09:30:00Z")
	blockEnd := mustTime(t, today+"T11:00:00Z")

	seed("t-overdue", "Просроченный отчёт", "ready", "medium", "target", &overdueAt, nil, nil, nil)
	seed("t-hard", "Жёсткий дедлайн", "ready", "medium", "hard", &hardAt, nil, nil, nil)
	seed("t-block", "Заблокированная", "blocked", "medium", "none", nil, nil, nil, nil)
	seed("t-scheduled", "Встреча", "scheduled", "low", "none", nil, nil, &blockStart, &blockEnd)
	store.dependencies["t-block"] = []workspace.WorkTaskDependency{
		{TaskID: "t-block", LinkedTaskID: "t-hard", Kind: "blocks"},
		{TaskID: "t-block", LinkedTaskID: "t-overdue", Kind: "blocks"},
	}

	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	status, body := workGet(t, server, "readertoken", "/v1/dashboard/workday?date="+today)
	require.Equal(t, 200, status, body)
	var view struct {
		Date  string `json:"date"`
		Focus []struct {
			TaskID string `json:"task_id"`
			Reason string `json:"reason"`
		} `json:"focus"`
		Blocks []struct {
			TaskID string    `json:"task_id"`
			Start  time.Time `json:"start"`
			End    time.Time `json:"end"`
			Kind   string    `json:"kind"`
		} `json:"blocks"`
		Free []struct {
			Start time.Time `json:"start"`
			End   time.Time `json:"end"`
		} `json:"free"`
		Load struct {
			CapacityMinutes  int  `json:"capacity_minutes"`
			ScheduledMinutes int  `json:"scheduled_minutes"`
			CommittedMinutes int  `json:"committed_minutes"`
			Overloaded       bool `json:"overloaded"`
		} `json:"load"`
		Calendar []any `json:"calendar"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &view))
	require.Equal(t, today, view.Date)

	reasons := map[string]string{}
	for _, f := range view.Focus {
		reasons[f.TaskID] = f.Reason
	}
	require.Contains(t, reasons, "t-overdue")
	require.Contains(t, reasons["t-overdue"], "просрочена")
	require.Contains(t, reasons, "t-hard")
	// late in the UTC day the hard deadline may already be overdue — both are
	// valid consequences-first reasons.
	require.Contains(t, []string{"просрочена", "жёсткий срок сегодня", "жёсткий срок истёк"}, reasons["t-hard"])
	require.Contains(t, reasons, "t-block")
	require.Contains(t, reasons["t-block"], "блокирует 2")
	require.LessOrEqual(t, len(view.Focus), 5)

	// Load math: 90 scheduled minutes, window 09:00–18:00 minus the block.
	require.Equal(t, 480, view.Load.CapacityMinutes)
	require.Equal(t, 90, view.Load.ScheduledMinutes)
	require.Equal(t, 90, view.Load.CommittedMinutes)
	require.False(t, view.Load.Overloaded)
	require.Len(t, view.Blocks, 1)
	require.Equal(t, "focus", view.Blocks[0].Kind) // on the focus list → kind=focus
	require.Len(t, view.Free, 2)                   // 09:00–09:30 and 11:00–18:00
	require.NotNil(t, view.Calendar)
}

func TestWorkdayReplanOnOverloadAndApply(t *testing.T) {
	store := newFakeWorkOSStore()
	now := time.Now().UTC()
	today := now.Format("2006-01-02")
	deadline := mustTime(t, today+"T18:00:00Z")
	// Two soft-deadline unscheduled tasks fill the day past capacity.
	store.tasks["t1"] = &workspace.WorkTask{
		ID: "t1", Title: "Разбор инцидентов", Status: "ready", Priority: "low", OwnerID: "reader", CreatedBy: "reader",
		Deadline: &deadline, DeadlineType: "suggested", EstimatedMinutes: intPtr(300), Tags: []string{},
	}
	store.tasks["t2"] = &workspace.WorkTask{
		ID: "t2", Title: "Обновить документацию", Status: "ready", Priority: "low", OwnerID: "reader", CreatedBy: "reader",
		Deadline: &deadline, DeadlineType: "suggested", EstimatedMinutes: intPtr(300), Tags: []string{},
	}
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	status, body := workPost(t, server, "readertoken", "/v1/dashboard/workday/replan", fmt.Sprintf(`{"date":%q}`, today))
	require.Equal(t, 200, status, body)
	var replan struct {
		Proposals []WorkReplanProposal `json:"proposals"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &replan))
	require.NotEmpty(t, replan.Proposals, "an overloaded day must propose moves")
	first := replan.Proposals[0]
	require.Equal(t, "move", first.Action)
	require.True(t, strings.HasPrefix(first.ID, "rp-"), first.ID)
	require.NotEmpty(t, first.Reason)
	require.Contains(t, first.Reason, "перенос")

	// Apply: the deadline moves and the history says so.
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/workday/replan/apply",
		fmt.Sprintf(`{"proposals":[%s]}`, mustMarshal(first)))
	require.Equal(t, 200, status, body)
	var applied struct {
		Updated []workspace.WorkTask `json:"updated"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &applied))
	require.Len(t, applied.Updated, 1)
	require.NotNil(t, applied.Updated[0].Deadline)
	require.Equal(t, first.ToDate, applied.Updated[0].Deadline.UTC().Format("2006-01-02"))
	require.Contains(t, store.eventKinds(first.TaskID), "task.deadline_changed")

	// Idempotent: re-applying changes nothing and records no second event.
	before := len(store.eventKinds(first.TaskID))
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/workday/replan/apply",
		fmt.Sprintf(`{"proposals":[%s]}`, mustMarshal(first)))
	require.Equal(t, 200, status)
	require.Len(t, store.eventKinds(first.TaskID), before)
}

func TestWorkdayReplanQuietWhenPlanIsFine(t *testing.T) {
	store := newFakeWorkOSStore()
	now := time.Now().UTC()
	deadline := mustTime(t, now.AddDate(0, 0, 10).Format(time.RFC3339))
	store.tasks["t1"] = &workspace.WorkTask{
		ID: "t1", Title: "Далёкая задача", Status: "ready", Priority: "low", OwnerID: "reader", CreatedBy: "reader",
		Deadline: &deadline, DeadlineType: "target", EstimatedMinutes: intPtr(60), Tags: []string{},
	}
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	status, body := workPost(t, server, "readertoken", "/v1/dashboard/workday/replan",
		fmt.Sprintf(`{"date":%q}`, now.Format("2006-01-02")))
	require.Equal(t, 200, status, body)
	var replan struct {
		Proposals []WorkReplanProposal `json:"proposals"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &replan))
	require.Empty(t, replan.Proposals)
}

func mustTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := parseWorkTimeValue(value, true)
	require.NoError(t, err)
	require.NotNil(t, parsed)
	return *parsed
}

func mustMarshal(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func getWorkTask(t *testing.T, server *httptest.Server, token, id string) workspace.WorkTask {
	t.Helper()
	status, body := workGet(t, server, token, "/v1/dashboard/tasks/"+id)
	require.Equal(t, 200, status, body)
	var parsed struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &parsed))
	return parsed.Task
}

// ---- tags catalog and list filters (§7.1, §7.6) ----

func TestWorkTasksTagsCatalogAndFilters(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	// Write-side normalization: lowercase, trimmed, deduped.
	_, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks",
		`{"title":"Первый","tags":["Team","api ","API"]}`)
	require.Contains(t, body, `"api"`)
	var first struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &first))
	require.Equal(t, []string{"api", "team"}, first.Task.Tags)

	_, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"Второй","tags":["api"]}`)
	var second struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &second))
	_, _ = workPost(t, server, "writertoken", "/v1/dashboard/tasks", `{"title":"Чужое","tags":["api"]}`)

	// The catalog counts only the viewer's visible tasks.
	status, body := workGet(t, server, "readertoken", "/v1/dashboard/tasks/tags")
	require.Equal(t, 200, status, body)
	var catalog struct {
		Tags []workspace.ArtifactTagCount `json:"tags"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &catalog))
	require.Equal(t, []workspace.ArtifactTagCount{{Tag: "api", Count: 2}, {Tag: "team", Count: 1}}, catalog.Tags)

	// Filter input is normalized too: tag=API matches the stored "api", and
	// tag=a,b narrows with AND.
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/tasks?tag=API")
	require.Equal(t, 200, status, body)
	var list struct {
		Tasks []workspace.WorkTask `json:"tasks"`
		Total int                  `json:"total"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Equal(t, 2, list.Total)
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/tasks?tag=api,team")
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Equal(t, 1, list.Total)
	require.Equal(t, first.Task.ID, list.Tasks[0].ID)

	// Participant filter (§7.6): owner or participant of one person.
	store.participants[second.Task.ID] = []workspace.WorkTaskParticipant{
		{TaskID: second.Task.ID, UserID: "writer", Role: "contributor"},
	}
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/tasks?participant=writer")
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Equal(t, 1, list.Total)
	require.Equal(t, second.Task.ID, list.Tasks[0].ID)
}

// ---- time blocks (§7.2) ----

func TestWorkTaskBlocksCRUDAndMirror(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"Подготовить отчёт"}`)
	var created struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	// Window validation: end after start, at most 24 hours.
	status, _ := workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/blocks",
		`{"start":"2026-12-07T10:00:00Z","end":"2026-12-07T09:00:00Z"}`)
	require.Equal(t, 422, status)
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/blocks",
		`{"start":"2026-12-07T10:00:00Z","end":"2026-12-08T11:00:00Z"}`)
	require.Equal(t, 422, status)

	// Two sessions: the schedule mirrors the FIRST (earliest) block and
	// lifts ready → scheduled.
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/blocks",
		`{"start":"2026-12-07T14:00:00Z","end":"2026-12-07T15:30:00Z","kind":"focus","note":"первая часть"}`)
	require.Equal(t, 201, status, body)
	var first struct {
		Block workspace.WorkTaskBlock `json:"block"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &first))
	require.Equal(t, "focus", first.Block.Kind)
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/blocks",
		`{"start":"2026-12-07T10:00:00Z","end":"2026-12-07T11:00:00Z"}`)
	require.Equal(t, 201, status, body)
	var second struct {
		Block workspace.WorkTaskBlock `json:"block"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &second))

	task := getWorkTask(t, server, "readertoken", id)
	require.Equal(t, "scheduled", task.Status)
	require.Equal(t, "2026-12-07T10:00:00Z", task.ScheduledStart.UTC().Format(time.RFC3339))
	require.Equal(t, "2026-12-07T11:00:00Z", task.ScheduledEnd.UTC().Format(time.RFC3339))

	// PATCH moves the early block past the other: the mirror flips to the
	// new earliest block.
	status, body = workPatch(t, server, "readertoken", "/v1/dashboard/blocks/"+second.Block.ID,
		`{"start":"2026-12-07T16:00:00Z","end":"2026-12-07T17:00:00Z"}`)
	require.Equal(t, 200, status, body)
	task = getWorkTask(t, server, "readertoken", id)
	require.Equal(t, "2026-12-07T14:00:00Z", task.ScheduledStart.UTC().Format(time.RFC3339))

	// Deleting re-mirrors to the remaining block; the last delete clears the
	// mirrored schedule.
	status, _ = workDelete(t, server, "readertoken", "/v1/dashboard/blocks/"+first.Block.ID)
	require.Equal(t, 200, status)
	task = getWorkTask(t, server, "readertoken", id)
	require.Equal(t, "2026-12-07T16:00:00Z", task.ScheduledStart.UTC().Format(time.RFC3339))
	status, _ = workDelete(t, server, "readertoken", "/v1/dashboard/blocks/"+second.Block.ID)
	require.Equal(t, 200, status)
	task = getWorkTask(t, server, "readertoken", id)
	require.Nil(t, task.ScheduledStart)
	require.Nil(t, task.ScheduledEnd)

	// Blocks are visible only through a visible task.
	status, _ = workGet(t, server, "writertoken", "/v1/dashboard/tasks/"+id+"/blocks")
	require.Equal(t, 404, status)

	// Cap: at most 64 blocks per task.
	for i := 0; i < 64; i++ {
		status, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/blocks",
			fmt.Sprintf(`{"start":"2026-12-07T%02d:00:00Z","end":"2026-12-07T%02d:30:00Z"}`, i%24, i%24))
		require.Equal(t, 201, status, body)
	}
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/blocks",
		`{"start":"2026-12-08T10:00:00Z","end":"2026-12-08T11:00:00Z"}`)
	require.Equal(t, 422, status)
}

func TestWorkTaskPatchScheduleKeepsBlocksConsistent(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	_, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks", `{"title":"Синтетический блок"}`)
	var created struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	// Without explicit blocks a scheduled PATCH stays block-less — the workday
	// renders the synthetic block from the row.
	status, _ := workPatch(t, server, "readertoken", "/v1/dashboard/tasks/"+id,
		`{"scheduled_start":"2026-12-07T09:00:00Z","scheduled_end":"2026-12-07T10:00:00Z"}`)
	require.Equal(t, 200, status)
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/blocks")
	require.Equal(t, 200, status, body)
	var blocks struct {
		Blocks []workspace.WorkTaskBlock `json:"blocks"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &blocks))
	require.Empty(t, blocks.Blocks)
	task := getWorkTask(t, server, "readertoken", id)
	require.Equal(t, "2026-12-07T09:00:00Z", task.ScheduledStart.UTC().Format(time.RFC3339))

	// With explicit blocks the mirror follows the first block.
	_, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/blocks",
		`{"start":"2026-12-07T11:00:00Z","end":"2026-12-07T12:00:00Z"}`)
	var b1 struct {
		Block workspace.WorkTaskBlock `json:"block"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &b1))
	_, body = workPost(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/blocks",
		`{"start":"2026-12-07T14:00:00Z","end":"2026-12-07T15:00:00Z"}`)
	var b2 struct {
		Block workspace.WorkTaskBlock `json:"block"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &b2))
	task = getWorkTask(t, server, "readertoken", id)
	require.Equal(t, "2026-12-07T11:00:00Z", task.ScheduledStart.UTC().Format(time.RFC3339))

	// A scheduled PATCH replaces the FIRST block's window instead of
	// drifting away from it.
	status, _ = workPatch(t, server, "readertoken", "/v1/dashboard/tasks/"+id,
		`{"scheduled_start":"2026-12-07T09:00:00Z","scheduled_end":"2026-12-07T10:00:00Z"}`)
	require.Equal(t, 200, status)
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/tasks/"+id+"/blocks")
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &blocks))
	require.Len(t, blocks.Blocks, 2)
	byID := map[string]workspace.WorkTaskBlock{}
	for _, b := range blocks.Blocks {
		byID[b.ID] = b
	}
	require.Equal(t, "2026-12-07T09:00:00Z", byID[b1.Block.ID].Start.UTC().Format(time.RFC3339))
	require.Equal(t, "2026-12-07T10:00:00Z", byID[b1.Block.ID].End.UTC().Format(time.RFC3339))
	require.Equal(t, "2026-12-07T14:00:00Z", byID[b2.Block.ID].Start.UTC().Format(time.RFC3339))
	task = getWorkTask(t, server, "readertoken", id)
	require.Equal(t, "2026-12-07T09:00:00Z", task.ScheduledStart.UTC().Format(time.RFC3339))
}

// ---- workday week, conflicts, load (§7.3) ----

func TestWorkdayWeekConflictsAndActualLoad(t *testing.T) {
	store := newFakeWorkOSStore()
	day := "2026-12-07" // Monday
	deadline := mustTime(t, day+"T10:00:00Z")
	seed := func(id, title, status string, deadline *time.Time, est *int, start, end *time.Time) {
		store.tasks[id] = &workspace.WorkTask{
			ID: id, Title: title, Status: status, Priority: "medium", OwnerID: "reader", CreatedBy: "reader",
			Deadline: deadline, DeadlineType: "target", EstimatedMinutes: est,
			ScheduledStart: start, ScheduledEnd: end, Tags: []string{},
		}
	}
	aStart, aEnd := mustTime(t, day+"T09:00:00Z"), mustTime(t, day+"T11:00:00Z")
	bStart, bEnd := mustTime(t, day+"T10:00:00Z"), mustTime(t, day+"T12:00:00Z")
	cStart, cEnd := mustTime(t, day+"T13:00:00Z"), mustTime(t, day+"T20:00:00Z")
	completedAt := mustTime(t, day+"T12:00:00Z")
	seed("t-a", "Согласовать макет", "scheduled", &deadline, nil, &aStart, &aEnd)
	seed("t-b", "Позвонить клиенту", "scheduled", nil, nil, &bStart, &bEnd)
	seed("t-c", "Длинная сессия", "scheduled", nil, nil, &cStart, &cEnd) // synthetic block
	seed("t-done", "Закрытая задача", "done", nil, nil, nil, nil)
	store.tasks["t-done"].CompletedAt = &completedAt
	store.tasks["t-done"].ActualMinutes = intPtr(120)
	store.blocks["ba"] = &workspace.WorkTaskBlock{
		ID: "ba", TaskID: "t-a", Start: aStart, End: aEnd, Kind: "task",
	}
	store.blocks["bb"] = &workspace.WorkTaskBlock{
		ID: "bb", TaskID: "t-b", Start: bStart, End: bEnd, Kind: "meeting",
	}

	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	status, body := workGet(t, server, "readertoken", "/v1/dashboard/workday?date="+day)
	require.Equal(t, 200, status, body)
	var view struct {
		Blocks []struct {
			TaskID string `json:"task_id"`
			Kind   string `json:"kind"`
		} `json:"blocks"`
		Load struct {
			ScheduledMinutes int `json:"scheduled_minutes"`
			ActualMinutes    int `json:"actual_minutes"`
		} `json:"load"`
		Conflicts []struct {
			Kind    string   `json:"kind"`
			Message string   `json:"message"`
			TaskIDs []string `json:"task_ids"`
		} `json:"conflicts"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &view))
	require.Len(t, view.Blocks, 3) // two explicit + one synthetic
	require.Equal(t, 660, view.Load.ScheduledMinutes)
	require.Equal(t, 120, view.Load.ActualMinutes)

	kinds := map[string][]string{}
	for _, c := range view.Conflicts {
		kinds[c.Kind] = c.TaskIDs
		require.NotEmpty(t, c.Message)
	}
	require.Contains(t, kinds, "overlap")
	require.ElementsMatch(t, []string{"t-a", "t-b"}, kinds["overlap"])
	require.Contains(t, kinds, "deadline")
	require.Equal(t, []string{"t-a"}, kinds["deadline"])
	require.Contains(t, kinds, "capacity")

	// span=week: Monday..Sunday, seven standard day objects without focus.
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/workday?date=2026-12-09&span=week")
	require.Equal(t, 200, status, body)
	require.NotContains(t, body, `"focus":`) // day cells are focus-less
	var week struct {
		Date string `json:"date"`
		Span string `json:"span"`
		Days []struct {
			Date string `json:"date"`
			Load struct {
				ScheduledMinutes int `json:"scheduled_minutes"`
				ActualMinutes    int `json:"actual_minutes"`
			} `json:"load"`
			Conflicts []struct {
				Kind string `json:"kind"`
			} `json:"conflicts"`
		} `json:"days"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &week))
	require.Equal(t, "2026-12-09", week.Date)
	require.Equal(t, "week", week.Span)
	require.Len(t, week.Days, 7)
	require.Equal(t, "2026-12-07", week.Days[0].Date)
	require.Equal(t, "2026-12-13", week.Days[6].Date)
	require.Equal(t, 660, week.Days[0].Load.ScheduledMinutes)
	require.Equal(t, 120, week.Days[0].Load.ActualMinutes)
	weekKinds := map[string]bool{}
	for _, c := range week.Days[0].Conflicts {
		weekKinds[c.Kind] = true
	}
	require.True(t, weekKinds["overlap"])
	require.True(t, weekKinds["deadline"])
	require.True(t, weekKinds["capacity"])
	for _, d := range week.Days[1:] {
		require.Zero(t, d.Load.ScheduledMinutes)
	}

	status, _ = workGet(t, server, "readertoken", "/v1/dashboard/workday?date="+day+"&span=month")
	require.Equal(t, 400, status)
}

// ---- daily review (§7.3) ----

func TestWorkdayReviewDigest(t *testing.T) {
	store := newFakeWorkOSStore()
	date := "2026-12-07"
	seed := func(id, title, status string, deadline, scheduled *time.Time, created, completed *time.Time) {
		store.tasks[id] = &workspace.WorkTask{
			ID: id, Title: title, Status: status, Priority: "medium", OwnerID: "reader", CreatedBy: "reader",
			Deadline: deadline, DeadlineType: "target", ScheduledStart: scheduled,
			Tags: []string{},
		}
		if created != nil {
			store.tasks[id].CreatedAt = created.UTC()
		}
		if completed != nil {
			store.tasks[id].CompletedAt = completed
		}
	}
	doneAt := mustTime(t, date+"T12:00:00Z")
	scheduled := mustTime(t, date+"T10:00:00Z")
	moveDeadline := mustTime(t, "2026-12-08T12:00:00Z") // date+1d: due tomorrow → to_move
	created := mustTime(t, date+"T09:00:00Z")
	farDeadline := mustTime(t, "2026-12-30T18:00:00Z")
	seed("t-done", "Отправить отчёт", "done", nil, nil, nil, &doneAt)
	seed("t-remaining", "Встреча с командой", "scheduled", nil, &scheduled, nil, nil)
	seed("t-move", "Просроченная мелочь", "ready", &moveDeadline, nil, nil, nil)
	seed("t-new", "Новое обязательство", "ready", &farDeadline, nil, &created, nil)
	seed("t-review", "Проверить результат", "review", nil, nil, nil, nil)
	store.tasks["t-review"].Expectation = &workspace.WorkExpectation{ExpectedResult: "проверить результат агента"}
	store.inbox["wi-1"] = &workspace.WorkInboxItem{
		ID: "wi-1", UserID: "reader", Text: "Нужно решить по бюджету",
		Classification: "task", State: workspace.WorkInboxProposalReady,
		SourceTitle: "Бюджет", CreatedAt: mustTime(t, date+"T11:00:00Z"),
	}
	store.events = []workspace.WorkTaskEvent{
		{ID: 1, TaskID: "t-done", Kind: "task.completed", CreatedAt: mustTime(t, date+"T12:00:01Z")},
		{ID: 2, TaskID: "t-done", Kind: "task.status_changed", CreatedAt: mustTime(t, date+"T12:00:02Z")},
	}

	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	status, body := workGet(t, server, "readertoken", "/v1/dashboard/workday/review?date="+date)
	require.Equal(t, 200, status, body)
	var review struct {
		Date string `json:"date"`
		Done []struct {
			ID string `json:"id"`
		} `json:"done"`
		Remaining []struct {
			ID string `json:"id"`
		} `json:"remaining"`
		ToMove []struct {
			ID string `json:"id"`
		} `json:"to_move"`
		NewCommitments []struct {
			ID string `json:"id"`
		} `json:"new_commitments"`
		NeedsConfirmation []struct {
			Kind  string `json:"kind"`
			ID    string `json:"id"`
			Title string `json:"title"`
			Text  string `json:"text"`
		} `json:"needs_confirmation"`
		Changed []struct {
			Kind  string `json:"kind"`
			Count int    `json:"count"`
		} `json:"changed"`
		Summary []string `json:"summary"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &review))
	require.Equal(t, date, review.Date)
	require.Len(t, review.Done, 1)
	require.Equal(t, "t-done", review.Done[0].ID)
	require.Len(t, review.Remaining, 1)
	require.Equal(t, "t-remaining", review.Remaining[0].ID)
	require.Len(t, review.ToMove, 1)
	require.Equal(t, "t-move", review.ToMove[0].ID)
	require.Len(t, review.NewCommitments, 1)
	require.Equal(t, "t-new", review.NewCommitments[0].ID)

	needsByKind := map[string]string{}
	for _, n := range review.NeedsConfirmation {
		needsByKind[n.Kind] = n.ID
		require.NotEmpty(t, n.Title)
		require.NotEmpty(t, n.Text)
	}
	require.Equal(t, map[string]string{"inbox": "wi-1", "review": "t-review"}, needsByKind)
	require.Equal(t, []string{"task.completed", "task.status_changed"},
		[]string{review.Changed[0].Kind, review.Changed[1].Kind})
	require.Equal(t, 1, review.Changed[0].Count)
	require.NotEmpty(t, review.Summary)
	require.Contains(t, strings.Join(review.Summary, " "), "Выполнено")
}

// ---- dependency control (§7.5) ----

func TestWorkDependencyUnblockCascadeAndBlocker(t *testing.T) {
	store := newFakeWorkOSStore()
	store.tasks["t-a"] = &workspace.WorkTask{
		ID: "t-a", Title: "Поставщик данных", Status: "ready", Priority: "medium",
		OwnerID: "reader", CreatedBy: "reader", Tags: []string{},
	}
	store.tasks["t-b"] = &workspace.WorkTask{
		ID: "t-b", Title: "Зависимая задача", Status: "blocked", Priority: "medium",
		OwnerID: "reader", CreatedBy: "reader", Tags: []string{},
	}
	// Dependents of t-a carry rows with linked_task_id = t-a (§7.5).
	store.dependencies["t-b"] = []workspace.WorkTaskDependency{
		{TaskID: "t-b", LinkedTaskID: "t-a", Kind: "blocks"},
	}
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	status, body := workPatch(t, server, "readertoken", "/v1/dashboard/tasks/t-a", `{"status":"done"}`)
	require.Equal(t, 200, status, body)
	dependent := getWorkTask(t, server, "readertoken", "t-b")
	require.Equal(t, "ready", dependent.Status)
	require.Contains(t, store.eventKinds("t-b"), "task.unblocked")

	// Turning blocked fills expectation.blocker from the unfinished
	// dependencies — only when no blocker was given.
	store.tasks["t-d"] = &workspace.WorkTask{
		ID: "t-d", Title: "Ждём ответа поставщика", Status: "waiting", Priority: "medium",
		OwnerID: "reader", CreatedBy: "reader", Tags: []string{},
	}
	store.tasks["t-c"] = &workspace.WorkTask{
		ID: "t-c", Title: "Сборка отчёта", Status: "ready", Priority: "medium",
		OwnerID: "reader", CreatedBy: "reader", Tags: []string{},
	}
	store.dependencies["t-c"] = []workspace.WorkTaskDependency{
		{TaskID: "t-c", LinkedTaskID: "t-d", Kind: "depends_on"},
	}
	store.tasks["t-e"] = &workspace.WorkTask{
		ID: "t-e", Title: "Со своим блокером", Status: "ready", Priority: "medium",
		OwnerID: "reader", CreatedBy: "reader", Tags: []string{},
		Expectation: &workspace.WorkExpectation{Blocker: "внешний блокер"},
	}
	store.dependencies["t-e"] = []workspace.WorkTaskDependency{
		{TaskID: "t-e", LinkedTaskID: "t-d", Kind: "depends_on"},
	}

	status, body = workPatch(t, server, "readertoken", "/v1/dashboard/tasks/t-c", `{"status":"blocked"}`)
	require.Equal(t, 200, status, body)
	blocked := getWorkTask(t, server, "readertoken", "t-c")
	require.Equal(t, "blocked", blocked.Status)
	require.NotNil(t, blocked.Expectation)
	require.Contains(t, blocked.Expectation.Blocker, "Ожидает:")
	require.Contains(t, blocked.Expectation.Blocker, "Ждём ответа поставщика")

	status, _ = workPatch(t, server, "readertoken", "/v1/dashboard/tasks/t-e", `{"status":"blocked"}`)
	require.Equal(t, 200, status)
	kept := getWorkTask(t, server, "readertoken", "t-e")
	require.Equal(t, "внешний блокер", kept.Expectation.Blocker)
}

// ---- notifications (§7.5) ----

func TestWorkNotificationsKinds(t *testing.T) {
	store := newFakeWorkOSStore()
	now := time.Now().UTC()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	seedTask := func(id, title, status string, updated time.Time) {
		store.tasks[id] = &workspace.WorkTask{
			ID: id, Title: title, Status: status, Priority: "medium",
			OwnerID: "reader", CreatedBy: "reader", Tags: []string{},
			CreatedAt: updated, UpdatedAt: updated,
		}
	}
	store.inbox["wi-a"] = &workspace.WorkInboxItem{
		ID: "wi-a", UserID: "reader", Text: "Есть идея по оптимизации",
		Classification: "idea", State: workspace.WorkInboxProposalReady, CreatedAt: ago(2 * time.Hour),
	}
	store.inbox["wi-b"] = &workspace.WorkInboxItem{
		ID: "wi-b", UserID: "reader", Text: "Вам передают задачу: «Отчёт».",
		Classification: "delegation_offer", State: workspace.WorkInboxProposalReady, CreatedAt: ago(90 * time.Minute),
	}
	seedTask("t-review", "Проверить агента", "review", ago(3*time.Hour))
	seedTask("t-over", "Просроченное письмо", "ready", ago(5*time.Hour))
	store.tasks["t-over"].Deadline = timePtr(ago(4 * time.Hour))
	seedTask("t-un", "Разблокированная", "ready", ago(60*time.Minute))
	seedTask("t-deleg", "Делегированная", "waiting", ago(30*time.Minute))
	store.tasks["t-deleg"].Delegation = &workspace.WorkDelegation{Kind: "human"}
	store.events = []workspace.WorkTaskEvent{
		{ID: 1, TaskID: "t-un", Kind: "task.unblocked", CreatedAt: ago(60 * time.Minute),
			Payload: json.RawMessage(`{"unblocked_by":"t-x"}`)},
		{ID: 2, TaskID: "t-deleg", Kind: "task.assigned", CreatedAt: ago(30 * time.Minute),
			Payload: json.RawMessage(`{"delegation_status":"accepted"}`)},
	}

	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	status, body := workGet(t, server, "readertoken", "/v1/dashboard/notifications")
	require.Equal(t, 200, status, body)
	var feed struct {
		Notifications []struct {
			ID        string    `json:"id"`
			Kind      string    `json:"kind"`
			Title     string    `json:"title"`
			Text      string    `json:"text"`
			TaskID    string    `json:"task_id"`
			ItemID    string    `json:"item_id"`
			CreatedAt time.Time `json:"created_at"`
		} `json:"notifications"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &feed))
	byKind := map[string]string{}
	for i, n := range feed.Notifications {
		byKind[n.Kind] = n.ID
		require.NotEmpty(t, n.Title)
		require.NotEmpty(t, n.Text)
		if i > 0 {
			require.False(t, feed.Notifications[i-1].CreatedAt.Before(n.CreatedAt), "newest first")
		}
	}
	require.Equal(t, map[string]string{
		"proposal":          "proposal:wi-a",
		"delegation_offer":  "delegation_offer:wi-b",
		"review_ready":      "review_ready:t-review",
		"overdue":           "overdue:t-over",
		"unblocked":         "unblocked:t-un",
		"delegation_result": "delegation_result:t-deleg",
	}, byKind)
}

func timePtr(t time.Time) *time.Time { return &t }

// One message carrying several commitments (redesign §4.3, the acceptance
// test): the analysis lands on the submitted item AND creates one sibling per
// extra commitment, all sharing a split: group key and the original text, so
// the Inbox shows them as one batch and each keeps the link to the intent.
func TestWorkInboxSplitCreatesSiblings(t *testing.T) {
	store := newFakeWorkOSStore()
	// The analyzer answers per message: three commitments for the long one,
	// one for the short one — the same model would.
	server := newWorkOSServer(t, store, func(_ context.Context, item *workspace.WorkInboxItem, _ *workspace.User) ([]workProposalItem, error) {
		if item.Text == "купить молоко" {
			return []workProposalItem{{Classification: "task", Proposal: &WorkProposal{Task: WorkProposalTask{Title: "Купить молоко"}}}}, nil
		}
		return []workProposalItem{
			{Classification: "task", Proposal: &WorkProposal{Task: WorkProposalTask{Title: "Закончить концепцию Personal Work OS"}}},
			{Classification: "task", Proposal: &WorkProposal{Task: WorkProposalTask{Title: "Продолжить работу над Omni"}}},
			{Classification: "delegation_offer", Proposal: &WorkProposal{Task: WorkProposalTask{Title: "Попросить Эльдара проверить архитектуру"}}},
		}, nil
	})
	defer server.Close()

	text := "На следующей неделе нужно закончить концепцию Personal Work OS, продолжить работу над Omni, попросить Эльдара проверить архитектуру"
	status, body := workPost(t, server, "readertoken", "/v1/dashboard/inbox",
		`{"text":`+fmt.Sprintf("%q", text)+`,"source_kind":"message","source_ref":"msg-7","source_title":"чат"}`)
	require.Equal(t, 202, status, body)
	var posted struct {
		Item workspace.WorkInboxItem `json:"item"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &posted))
	rootID := posted.Item.ID

	root := waitInboxState(t, store, rootID, workspace.WorkInboxProposalReady)
	group := "split:" + rootID
	require.Equal(t, group, root.GroupKey)
	require.Equal(t, "Закончить концепцию Personal Work OS", decodeWorkProposal(root.Proposal).Task.Title)

	// Siblings are created right after the root flips (same goroutine, a
	// store write apart) — poll briefly rather than assume ordering.
	var siblings []*workspace.WorkInboxItem
	require.Eventually(t, func() bool {
		siblings = siblings[:0]
		for _, item := range store.inboxList() {
			if item.SourceKind == "split" && item.SourceRef == rootID {
				siblings = append(siblings, item)
			}
		}
		return len(siblings) == 2
	}, 3*time.Second, 10*time.Millisecond, "two siblings, one per extra commitment")
	for _, s := range siblings {
		require.Equal(t, group, s.GroupKey)
		require.Equal(t, text, s.Text, "a sibling keeps the original text as its intent link")
		require.Equal(t, root.UserID, s.UserID)
		require.Equal(t, workspace.WorkInboxProposalReady, s.State)
	}
	titles := []string{decodeWorkProposal(siblings[0].Proposal).Task.Title, decodeWorkProposal(siblings[1].Proposal).Task.Title}
	require.ElementsMatch(t, []string{"Продолжить работу над Omni", "Попросить Эльдара проверить архитектуру"}, titles)
	require.ElementsMatch(t, []string{"Продолжить работу над Omni", "Попросить Эльдара проверить архитектуру"},
		[]string{siblings[0].SourceTitle, siblings[1].SourceTitle})

	// The group filter returns the whole batch.
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/inbox?state=all&group="+group)
	require.Equal(t, 200, status, body)
	var listed struct {
		Items []workspace.WorkInboxItem `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &listed))
	require.Len(t, listed.Items, 3)

	// Accepting a sibling creates a task from ITS proposal, not the root's.
	var target *workspace.WorkInboxItem
	for _, s := range siblings {
		if decodeWorkProposal(s.Proposal).Task.Title == "Продолжить работу над Omni" {
			target = s
		}
	}
	require.NotNil(t, target)
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+target.ID+"/accept", `{}`)
	require.Equal(t, 200, status, body)
	var accepted struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &accepted))
	require.Equal(t, "Продолжить работу над Omni", accepted.Task.Title)
	require.Contains(t, accepted.Task.SourceRefs[0].Ref, "msg-7")

	// A single-commitment answer stays a lone item — no group, no siblings.
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/inbox", `{"text":"купить молоко"}`)
	require.Equal(t, 202, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &posted))
	lone := waitInboxState(t, store, posted.Item.ID, workspace.WorkInboxProposalReady)
	require.Empty(t, lone.GroupKey)
	count := 0
	for _, item := range store.inboxList() {
		if item.SourceKind == "split" {
			count++
		}
	}
	require.Equal(t, 2, count, "the second message added no siblings")
}

// Proposed participants land on the task on accept (redesign §4.4): a
// confident suggestion is applied outright, a low-confidence one only when the
// user confirmed it by sending it back in the body.
func TestWorkInboxAcceptAddsProposedParticipants(t *testing.T) {
	store := newFakeWorkOSStore()
	// Two people proposed: a confident one and a low-confidence one. A fresh
	// proposal per message (the title carries the counter) so the second
	// accept is a new task, not a dedupe hit on the first.
	proposals := make(chan *WorkProposal, 4)
	server := newWorkOSServer(t, store, stubQueueAnalyzer(proposals))
	defer server.Close()

	post := func(title string) string {
		proposals <- &WorkProposal{
			Task: WorkProposalTask{Title: title},
			Links: WorkProposalLinks{Participants: []WorkProposalParticipant{
				{UserID: "writer", Name: "Мария", Role: "contributor", Confidence: "high", Reason: "ведёт архитектуру"},
				{UserID: "writer2", Name: "Пётр", Role: "reviewer", Confidence: "low", Reason: "может быть"},
			}},
		}
		status, body := workPost(t, server, "readertoken", "/v1/dashboard/inbox", `{"text":"`+title+`"}`)
		require.Equal(t, 202, status, body)
		var posted struct {
			Item workspace.WorkInboxItem `json:"item"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &posted))
		waitInboxState(t, store, posted.Item.ID, workspace.WorkInboxProposalReady)
		return posted.Item.ID
	}

	// Plain accept: the high-confidence participant only; the low-confidence
	// one waits for the user.
	status, body := workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+post("Проверить архитектуру")+"/accept", `{}`)
	require.Equal(t, 200, status, body)
	var accepted struct {
		Task workspace.WorkTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &accepted))
	participants, err := store.ListWorkTaskParticipants(context.Background(), accepted.Task.ID)
	require.NoError(t, err)
	require.Len(t, participants, 1)
	require.Equal(t, "writer", participants[0].UserID)
	require.Equal(t, "contributor", participants[0].Role)
	require.Contains(t, store.eventKinds(accepted.Task.ID), "task.participant_added")

	// Confirmed override: the user kept the low-confidence name and chose a
	// role for the confident one.
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+post("Заказать кофе")+"/accept",
		`{"participants":[{"user_id":"writer","role":"reviewer"},{"user_id":"writer2","role":"stakeholder"}]}`)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &accepted))
	participants, err = store.ListWorkTaskParticipants(context.Background(), accepted.Task.ID)
	require.NoError(t, err)
	require.Len(t, participants, 2)
	byUser := map[string]string{}
	for _, p := range participants {
		byUser[p.UserID] = p.Role
	}
	require.Equal(t, "reviewer", byUser["writer"], "the user's role wins over the proposal")
	require.Equal(t, "stakeholder", byUser["writer2"], "a confirmed low-confidence name lands with the chosen role")

	// A confirmed name the model never proposed is not added: the body gates
	// the proposal, it does not extend it.
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/inbox/"+post("Полить цветы")+"/accept",
		`{"participants":[{"user_id":"someone-else","role":"reviewer"}]}`)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &accepted))
	participants, err = store.ListWorkTaskParticipants(context.Background(), accepted.Task.ID)
	require.NoError(t, err)
	require.Len(t, participants, 1)
	require.Equal(t, "writer", participants[0].UserID)
}

// TestWorkTaskSaveCarriesParticipants pins that participants travel in the SAME
// body as the task (create and edit alike) and are stored from there — the
// form's chip row is exactly what gets persisted. A PATCH that does not mention
// participants leaves the rows alone.
func TestWorkTaskSaveCarriesParticipants(t *testing.T) {
	store := newFakeWorkOSStore()
	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	// Create with two participants.
	status, body := workPost(t, server, "readertoken", "/v1/dashboard/tasks",
		`{"title":"Подготовить релиз","participants":[{"user_id":"writer","role":"contributor"},{"user_id":"writer2","role":"reviewer"}]}`)
	require.Equal(t, 201, status, body)
	var created workTaskResponse
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Task.ID

	participants, err := store.ListWorkTaskParticipants(context.Background(), id)
	require.NoError(t, err)
	require.Len(t, participants, 2)
	require.ElementsMatch(t,
		[]string{"writer|contributor", "writer2|reviewer"},
		[]string{participants[0].UserID + "|" + participants[0].Role, participants[1].UserID + "|" + participants[1].Role},
	)

	// A PATCH with the full set syncs it: writer2 is gone, writer stays.
	status, body = workPatch(t, server, "readertoken", "/v1/dashboard/tasks/"+id,
		`{"participants":[{"user_id":"writer","role":"contributor"}]}`)
	require.Equal(t, 200, status, body)
	participants, err = store.ListWorkTaskParticipants(context.Background(), id)
	require.NoError(t, err)
	require.Len(t, participants, 1)
	require.Equal(t, "writer", participants[0].UserID)

	// A PATCH that does not mention participants leaves them untouched.
	status, body = workPatch(t, server, "readertoken", "/v1/dashboard/tasks/"+id, `{"priority":"high"}`)
	require.Equal(t, 200, status, body)
	participants, err = store.ListWorkTaskParticipants(context.Background(), id)
	require.NoError(t, err)
	require.Len(t, participants, 1, "an unrelated PATCH must not drop participants")
	require.Equal(t, "writer", participants[0].UserID)
}

// stubQueueAnalyzer hands out the queued proposals one per analysis.
func stubQueueAnalyzer(queue <-chan *WorkProposal) workOSAnalyzer {
	return func(context.Context, *workspace.WorkInboxItem, *workspace.User) ([]workProposalItem, error) {
		proposal := <-queue
		return []workProposalItem{{Classification: "delegation_offer", Proposal: proposal}}, nil
	}
}
