package main

// Фейк-стор и HTTP-хелперы тестов Desktop-протокола (R3: HITL, агенты,
// артефакты). Паттерн workos_test.go: in-memory реализация desktopStore с
// опциональными поверхностями (exec-задачи, каталог агентов, ревью
// артефактов), реальный RBAC gate и httptest.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// desktopTestStore — in-memory desktopStore + опциональные поверхности
// *workspace.Store (GetTask/CreateTask, GetAgent, ArtifactReview).
type desktopTestStore struct {
	mu sync.Mutex

	users      map[string]workspace.User
	human      map[string]workspace.HumanRequest
	artifacts  map[string]*workspace.Artifact
	versions   map[string][]workspace.ArtifactVersion
	reviews    map[string]*workspace.ArtifactReview
	runs       []workspace.Run
	workTasks  map[string]*workspace.WorkTask
	execTasks  map[string]*workspace.Task
	agents     map[string]workspace.Agent
	taskEvents []workspace.WorkTaskEvent
	audits     []storedAudit

	// artifactRefs — ссылки манифестов скиллов (guard удаления артефакта).
	artifactRefs map[string][]string
	// hidden — скрытые потоки диалогов по пользователям (архивирование).
	hidden map[string]map[string]bool
}

var _ desktopStore = (*desktopTestStore)(nil)

// GetWorkSession — рабочая сессия (§12 этап 1): фейк отвечает «не найдено»,
// git-активность сессии в этих тестах не проверяется.
func (*desktopTestStore) GetWorkSession(context.Context, string) (*workspace.WorkSession, error) {
	return nil, workspace.ErrNotFound
}
var _ desktopRunTaskStore = (*desktopTestStore)(nil)
var _ desktopAgentDirectory = (*desktopTestStore)(nil)
var _ desktopArtifactReviewStore = (*desktopTestStore)(nil)
var _ desktopArtifactDeleter = (*desktopTestStore)(nil)
var _ desktopDialogHider = (*desktopTestStore)(nil)

func newDesktopTestStore() *desktopTestStore {
	return &desktopTestStore{
		users: map[string]workspace.User{
			"alice":  {ID: "alice", Name: "Алиса", Email: "alice@example.com", Role: "operator", Active: true},
			"bob":    {ID: "bob", Name: "Борис", Email: "bob@example.com", Role: "operator", Active: true},
			"reader": {ID: "reader", Name: "Читатель", Role: "viewer", Active: true},
		},
		human:        map[string]workspace.HumanRequest{},
		artifacts:    map[string]*workspace.Artifact{},
		versions:     map[string][]workspace.ArtifactVersion{},
		reviews:      map[string]*workspace.ArtifactReview{},
		workTasks:    map[string]*workspace.WorkTask{},
		execTasks:    map[string]*workspace.Task{},
		agents:       map[string]workspace.Agent{},
		artifactRefs: map[string][]string{},
		hidden:       map[string]map[string]bool{},
	}
}

func (s *desktopTestStore) addRun(run workspace.Run) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs = append(s.runs, run)
}

// GetRun — строка Run для проверки «завершившийся Run» (desktop_hitl.go,
// §4.4 H-07): ищем по обеим идентичностям строки, как workspace.Store.
func (s *desktopTestStore) GetRun(_ context.Context, id string) (workspace.Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, run := range s.runs {
		if run.ID == id || run.RunID == id {
			return run, nil
		}
	}
	return workspace.Run{}, workspace.ErrNotFound
}

// ---- пользователи ----

func (s *desktopTestStore) GetUser(_ context.Context, id string) (workspace.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	user, ok := s.users[id]
	if !ok {
		return workspace.User{}, workspace.ErrNotFound
	}
	return user, nil
}

func (s *desktopTestStore) ListUsers(_ context.Context) ([]workspace.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.User{}
	for _, user := range s.users {
		out = append(out, user)
	}
	return out, nil
}

func (s *desktopTestStore) ListAgentsVisible(_ context.Context, _ []string) ([]workspace.Agent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]workspace.Agent, 0, len(s.agents))
	for _, agent := range s.agents {
		out = append(out, agent)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// ---- work-задачи ----

func (s *desktopTestStore) ListWorkTasks(_ context.Context, f workspace.WorkTaskFilter) ([]workspace.WorkTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.WorkTask{}
	for _, task := range s.workTasks {
		if f.UserID != "" && task.OwnerID != f.UserID && task.CreatedBy != f.UserID {
			continue
		}
		if len(f.Statuses) > 0 {
			found := false
			for _, status := range f.Statuses {
				if task.Status == status {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		out = append(out, *task)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (s *desktopTestStore) GetWorkTask(_ context.Context, id string) (*workspace.WorkTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.workTasks[id]
	if !ok {
		return nil, workspace.ErrNotFound
	}
	clone := *task
	return &clone, nil
}

func (s *desktopTestStore) CreateWorkTask(_ context.Context, t *workspace.WorkTask) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	t.CreatedAt, t.UpdatedAt = now, now
	clone := *t
	s.workTasks[t.ID] = &clone
	return nil
}

func (s *desktopTestStore) UpdateWorkTask(_ context.Context, t *workspace.WorkTask) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workTasks[t.ID]; !ok {
		return workspace.ErrNotFound
	}
	t.UpdatedAt = time.Now().UTC()
	clone := *t
	s.workTasks[t.ID] = &clone
	return nil
}

func (s *desktopTestStore) RecordWorkTaskEvent(_ context.Context, e *workspace.WorkTaskEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e.ID = int64(len(s.taskEvents) + 1)
	e.CreatedAt = time.Now().UTC()
	s.taskEvents = append(s.taskEvents, *e)
	return nil
}

func (s *desktopTestStore) ListWorkTaskEvents(_ context.Context, taskID string, limit int) ([]workspace.WorkTaskEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.WorkTaskEvent{}
	for _, event := range s.taskEvents {
		if event.TaskID == taskID {
			out = append(out, event)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *desktopTestStore) ListWorkProjects(_ context.Context) ([]workspace.WorkProject, error) {
	return []workspace.WorkProject{}, nil
}

func (s *desktopTestStore) GetWorkProject(_ context.Context, id string) (*workspace.WorkProject, error) {
	return nil, workspace.ErrNotFound
}

func (s *desktopTestStore) ListWorkInboxItems(_ context.Context, userID, state string) ([]workspace.WorkInboxItem, error) {
	return []workspace.WorkInboxItem{}, nil
}

func (s *desktopTestStore) GetWorkInboxItem(_ context.Context, id string) (*workspace.WorkInboxItem, error) {
	return nil, workspace.ErrNotFound
}

func (s *desktopTestStore) CreateWorkInboxItem(_ context.Context, item *workspace.WorkInboxItem) error {
	return nil
}

func (s *desktopTestStore) UpdateWorkInboxItem(_ context.Context, item *workspace.WorkInboxItem) error {
	return nil
}

func (s *desktopTestStore) CreateWorkTaskBlock(_ context.Context, b *workspace.WorkTaskBlock) error {
	return nil
}

func (s *desktopTestStore) ListWorkTaskBlocks(_ context.Context, taskID string) ([]workspace.WorkTaskBlock, error) {
	return []workspace.WorkTaskBlock{}, nil
}

func (s *desktopTestStore) ListWorkTaskBlocksBetween(_ context.Context, start, end time.Time) ([]workspace.WorkTaskBlock, error) {
	return []workspace.WorkTaskBlock{}, nil
}

func (s *desktopTestStore) UpdateWorkTaskBlock(_ context.Context, b *workspace.WorkTaskBlock) error {
	return nil
}

func (s *desktopTestStore) DeleteWorkTaskBlock(_ context.Context, id string) error {
	return nil
}

func (s *desktopTestStore) ListWorkspaceCalendarEvents(_ context.Context, userID string, from, to time.Time) ([]workspace.WorkspaceCalendarEvent, error) {
	return []workspace.WorkspaceCalendarEvent{}, nil
}

// ---- human_request ----

func (s *desktopTestStore) ListHumanRequests(_ context.Context, project, status, resolvedUser string, onlyOpen bool) ([]workspace.HumanRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.HumanRequest{}
	for _, row := range s.human {
		if project != "" && row.ProjectID != project {
			continue
		}
		if status != "" && row.Status != status {
			continue
		}
		if resolvedUser != "" && row.ResolvedUser != resolvedUser {
			continue
		}
		if onlyOpen && row.Status != workspace.HumanStatusPending && row.Status != workspace.HumanStatusDelivered {
			continue
		}
		out = append(out, row)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (s *desktopTestStore) GetHumanRequest(_ context.Context, id string) (workspace.HumanRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.human[id]
	if !ok {
		return workspace.HumanRequest{}, workspace.ErrNotFound
	}
	return row, nil
}

// AnswerHumanRequest повторяет семантику workspace.Store: переход только из
// pending/delivered; закрытая строка возвращает transitioned=false.
func (s *desktopTestStore) AnswerHumanRequest(_ context.Context, id, response, answeredBy string) (workspace.HumanRequest, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.human[id]
	if !ok {
		return workspace.HumanRequest{}, false, workspace.ErrNotFound
	}
	transitioned := row.Status == workspace.HumanStatusPending || row.Status == workspace.HumanStatusDelivered
	if transitioned {
		now := time.Now().UTC()
		row.Status = workspace.HumanStatusAnswered
		row.Response = response
		row.AnsweredBy = answeredBy
		row.AnsweredAt = &now
		s.human[id] = row
	}
	return row, transitioned, nil
}

// ---- артефакты ----

func (s *desktopTestStore) ListArtifactsVisible(_ context.Context, units []string) ([]workspace.Artifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.Artifact{}
	for _, artifact := range s.artifacts {
		if units != nil && artifact.OrgUnitID != "" && !desktopTestContains(units, artifact.OrgUnitID) {
			continue
		}
		out = append(out, *artifact)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func desktopTestContains(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}

func (s *desktopTestStore) GetArtifactRange(_ context.Context, id string, offset, limit int) (workspace.Artifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	artifact, ok := s.artifacts[id]
	if !ok {
		return workspace.Artifact{}, workspace.ErrNotFound
	}
	return *artifact, nil
}

// ---- правка артефактов (жизненный цикл редакций, упрощённый) ----

var _ desktopArtifactEditor = (*desktopTestStore)(nil)

func (s *desktopTestStore) SaveArtifactEdit(_ context.Context, artifact workspace.Artifact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.artifacts[artifact.ID]
	if !ok {
		return workspace.ErrNotFound
	}
	if current.Status != workspace.ArtifactDraft && current.Status != workspace.ArtifactRejected {
		return fmt.Errorf("%w: artifact is %s", workspace.ErrArtifactLocked, current.Status)
	}
	current.Title = artifact.Title
	current.Description = artifact.Description
	current.Content = artifact.Content
	current.Status = workspace.ArtifactDraft
	return nil
}

func (s *desktopTestStore) SaveArtifactNewVersion(_ context.Context, artifact workspace.Artifact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.artifacts[artifact.ID]
	if !ok {
		return workspace.ErrNotFound
	}
	if current.Status != workspace.ArtifactApproved {
		return fmt.Errorf("%w: artifact is %s", workspace.ErrArtifactLocked, current.Status)
	}
	// Упрощённо: ревизия — новая строка версии, живая approved остаётся.
	s.versions[artifact.ID] = append([]workspace.ArtifactVersion{{
		Version: current.Version + 1, Title: artifact.Title, Description: artifact.Description,
		Content: artifact.Content, Status: workspace.ArtifactDraft, CreatedAt: time.Now().UTC(),
	}}, s.versions[artifact.ID]...)
	return nil
}

func (s *desktopTestStore) UpdateArtifactMeta(_ context.Context, artifact workspace.Artifact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.artifacts[artifact.ID]
	if !ok {
		return workspace.ErrNotFound
	}
	current.Title = artifact.Title
	current.Description = artifact.Description
	return nil
}

func (s *desktopTestStore) ListArtifactVersions(_ context.Context, id string) ([]workspace.ArtifactVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]workspace.ArtifactVersion{}, s.versions[id]...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Version > out[j].Version })
	return out, nil
}

func (s *desktopTestStore) DeleteArtifact(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.artifacts[id]; !ok {
		return workspace.ErrNotFound
	}
	delete(s.artifacts, id)
	delete(s.versions, id)
	return nil
}

func (s *desktopTestStore) ArtifactReferencedBy(_ context.Context, artifactID string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.artifactRefs[artifactID]...), nil
}

// ---- скрытые потоки диалогов ----

func (s *desktopTestStore) HideDesktopDialog(_ context.Context, userID, threadID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hidden[userID] == nil {
		s.hidden[userID] = map[string]bool{}
	}
	s.hidden[userID][threadID] = true
	return nil
}

func (s *desktopTestStore) ListHiddenDesktopDialogs(_ context.Context, userID string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for threadID := range s.hidden[userID] {
		out = append(out, threadID)
	}
	sort.Strings(out)
	return out, nil
}

// ---- ревью артефактов (семантика workspace/artifactlifecycle.go) ----

func (s *desktopTestStore) ListArtifactReviews(_ context.Context, artifactID string) ([]workspace.ArtifactReview, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.ArtifactReview{}
	for _, review := range s.reviews {
		if review.ArtifactID == artifactID {
			out = append(out, *review)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].RequestedAt.After(out[j].RequestedAt) })
	return out, nil
}

func (s *desktopTestStore) SubmitArtifactReview(_ context.Context, artifactID string, reviewers []string, mode, note, requestedBy string) (workspace.ArtifactReview, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	artifact, ok := s.artifacts[artifactID]
	if !ok {
		return workspace.ArtifactReview{}, workspace.ErrNotFound
	}
	for _, review := range s.reviews {
		if review.ArtifactID == artifactID && review.ArtifactVersion == artifact.Version && review.Status == "open" {
			return *review, nil
		}
	}
	if artifact.Status != workspace.ArtifactDraft && artifact.Status != workspace.ArtifactRejected {
		return workspace.ArtifactReview{}, workspace.ErrArtifactLocked
	}
	if mode == "" {
		mode = "all"
	}
	now := time.Now().UTC()
	review := &workspace.ArtifactReview{
		ID:              artifactID + "-v" + strconv.Itoa(artifact.Version) + "-" + strconv.FormatInt(now.UnixNano(), 10),
		ArtifactID:      artifactID,
		ArtifactVersion: artifact.Version,
		Reviewers:       append([]string{}, reviewers...),
		Mode:            mode,
		Status:          "open",
		Note:            note,
		RequestedBy:     requestedBy,
		RequestedAt:     now,
		Decisions:       map[string]workspace.ReviewDecision{},
	}
	artifact.Status = workspace.ArtifactInReview
	s.reviews[review.ID] = review
	return *review, nil
}

func (s *desktopTestStore) ResolveArtifactReview(_ context.Context, reviewID string, entries []string, decidedBy string, approve bool, comment string) (workspace.ArtifactReview, workspace.Artifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	review, ok := s.reviews[reviewID]
	if !ok {
		return workspace.ArtifactReview{}, workspace.Artifact{}, workspace.ErrNotFound
	}
	if review.Status != "open" {
		return workspace.ArtifactReview{}, workspace.Artifact{}, workspace.ErrConflict
	}
	if len(entries) == 0 && review.RequestedBy != "" && review.RequestedBy != "kernel-internal" && review.RequestedBy == decidedBy {
		entries = []string{workspace.ArtifactRequestedByKey}
	}
	if len(entries) == 0 {
		return workspace.ArtifactReview{}, workspace.Artifact{}, workspace.ErrConflict
	}
	for _, entry := range entries {
		if !desktopTestContains(review.Reviewers, entry) {
			return workspace.ArtifactReview{}, workspace.Artifact{}, workspace.ErrConflict
		}
	}
	decision := "reject"
	if approve {
		decision = "approve"
	}
	for _, entry := range entries {
		review.Decisions[entry] = workspace.ReviewDecision{Decision: decision, Comment: comment, At: time.Now().UTC(), DecidedBy: decidedBy}
	}
	closes, closedStatus := false, ""
	if !approve {
		closes, closedStatus = true, workspace.ArtifactRejected
	} else if review.Mode == "any" {
		closes, closedStatus = true, workspace.ArtifactApproved
	} else {
		allApproved := len(review.Reviewers) > 0
		for _, who := range review.Reviewers {
			if d, ok := review.Decisions[who]; !ok || d.Decision != "approve" {
				allApproved = false
				break
			}
		}
		if allApproved {
			closes, closedStatus = true, workspace.ArtifactApproved
		}
	}
	artifact := workspace.Artifact{}
	if closes {
		now := time.Now().UTC()
		review.Status = closedStatus
		review.ResolvedBy = decidedBy
		review.ResolvedAt = &now
		if a, ok := s.artifacts[review.ArtifactID]; ok {
			a.Status = closedStatus
			artifact = *a
		}
	}
	return *review, artifact, nil
}

func (s *desktopTestStore) CancelArtifactReview(_ context.Context, reviewID string, by string, moderator bool) (workspace.ArtifactReview, workspace.Artifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	review, ok := s.reviews[reviewID]
	if !ok {
		return workspace.ArtifactReview{}, workspace.Artifact{}, workspace.ErrNotFound
	}
	if review.Status != "open" {
		return workspace.ArtifactReview{}, workspace.Artifact{}, workspace.ErrConflict
	}
	if !moderator && review.RequestedBy != by {
		return workspace.ArtifactReview{}, workspace.Artifact{}, workspace.ErrConflict
	}
	now := time.Now().UTC()
	review.Status = "cancelled"
	review.ResolvedBy = by
	review.ResolvedAt = &now
	artifact := workspace.Artifact{}
	if a, ok := s.artifacts[review.ArtifactID]; ok {
		a.Status = workspace.ArtifactDraft
		artifact = *a
	}
	return *review, artifact, nil
}

// ---- раны ----

func desktopTestRunActor(run workspace.Run) string {
	if actor, _ := run.ExecContext["actor"].(string); actor != "" {
		return actor
	}
	if authorized, _ := run.ExecContext["authorized_by"].(map[string]any); authorized != nil {
		if userID, _ := authorized["user_id"].(string); userID != "" {
			return userID
		}
	}
	return ""
}

func (s *desktopTestStore) ListRunsByActor(_ context.Context, actorID string, limit int) ([]workspace.Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.Run{}
	for _, run := range s.runs {
		if desktopTestRunActor(run) == actorID {
			out = append(out, run)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *desktopTestStore) ListRunsByAgent(_ context.Context, agentID string, limit int) ([]workspace.Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.Run{}
	for _, run := range s.runs {
		if run.AgentID == agentID {
			out = append(out, run)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *desktopTestStore) RecordAccessAudit(_ context.Context, actor, action, entityKind, entityID string, details map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.audits = append(s.audits, storedAudit{actor: actor, action: action, entityKind: entityKind, entityID: entityID, details: details})
	return nil
}

// ---- опциональные поверхности ----

func (s *desktopTestStore) GetTask(_ context.Context, id string) (workspace.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.execTasks[id]
	if !ok {
		return workspace.Task{}, workspace.ErrNotFound
	}
	return *task, nil
}

func (s *desktopTestStore) CreateTask(_ context.Context, t *workspace.Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	t.CreatedAt, t.UpdatedAt = now, now
	clone := *t
	s.execTasks[t.ID] = &clone
	return nil
}

func (s *desktopTestStore) GetAgent(_ context.Context, id string) (workspace.Agent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	agent, ok := s.agents[id]
	if !ok {
		return workspace.Agent{}, workspace.ErrNotFound
	}
	return agent, nil
}

func (s *desktopTestStore) auditsBy(action string) []storedAudit {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []storedAudit{}
	for _, audit := range s.audits {
		if audit.action == action {
			out = append(out, audit)
		}
	}
	return out
}

// ---- outbox: события журнала ----

type desktopTestOutbox struct {
	mu     sync.Mutex
	events []observation.Event
}

func (o *desktopTestOutbox) Enqueue(_ context.Context, ev observation.Event) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, ev)
	return nil
}

func (o *desktopTestOutbox) types() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := []string{}
	for _, ev := range o.events {
		out = append(out, ev.Type)
	}
	return out
}

func (o *desktopTestOutbox) find(eventType string) (observation.Event, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, ev := range o.events {
		if ev.Type == eventType {
			return ev, true
		}
	}
	return observation.Event{}, false
}

// ---- журнал наблюдений ----

// desktopTestJournal — httptest-журнал: GET /v1/observations/events с
// фильтрами run/type/types/actor как у observation/httpapi.listObservations.
type desktopTestJournal struct {
	events []observation.Event
}

func (j *desktopTestJournal) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/observations/events" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		query := r.URL.Query()
		types := map[string]bool{}
		for _, value := range strings.Split(query.Get("types"), ",") {
			if value != "" {
				types[value] = true
			}
		}
		if single := query.Get("type"); single != "" {
			types[single] = true
		}
		out := []observation.Event{}
		for _, ev := range j.events {
			if len(types) > 0 && !types[ev.Type] {
				continue
			}
			if run := query.Get("run"); run != "" && ev.Context.Run != run && !strings.HasPrefix(ev.Context.Run, run+"/") {
				continue
			}
			if actor := query.Get("actor"); actor != "" && ev.Context.Actor.ID != actor {
				continue
			}
			out = append(out, ev)
		}
		if query.Get("order") == "desc" {
			sort.SliceStable(out, func(i, k int) bool { return out[i].OccurredAt.After(out[k].OccurredAt) })
		} else {
			sort.SliceStable(out, func(i, k int) bool { return out[i].OccurredAt.Before(out[k].OccurredAt) })
		}
		// Курсорная пагинация как в проде (cursor здесь — смещение в
		// отсортированном списке, внутреннее соглашение фейка), limit
		// ограничивает страницу; next_cursor означает продолжение.
		offset := 0
		if cursor := query.Get("cursor"); cursor != "" {
			if parsed, err := strconv.Atoi(cursor); err == nil && parsed > 0 {
				offset = parsed
			}
		}
		if offset > 0 {
			if offset >= len(out) {
				out = out[:0]
			} else {
				out = out[offset:]
			}
		}
		nextCursor := ""
		if limit, err := strconv.Atoi(query.Get("limit")); err == nil && limit > 0 && limit < len(out) {
			out = out[:limit]
			nextCursor = strconv.Itoa(offset + limit)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"events": out, "count": len(out), "next_cursor": nextCursor})
	}))
}

// ---- сервер ----

type desktopTestServer struct {
	*httptest.Server
	api    *desktopAPI
	outbox *desktopTestOutbox
}

func newDesktopTestServer(t *testing.T, store *desktopTestStore, journalURL string) *desktopTestServer {
	t.Helper()
	return newDesktopTestServerWith(t, store, journalURL, nil)
}

// newDesktopTestServerWith — сервер с опциональной conversation-поверхностью
// (d.conv): тесты диалогов и разговоров.
func newDesktopTestServerWith(t *testing.T, store *desktopTestStore, journalURL string, conv conversationStore) *desktopTestServer {
	t.Helper()
	// Второй operator нужен тестам совместной обработки (§9.5): командный
	// запрос разбирают два участника, и отказ называет того, кто успел первым.
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nalicetoken:alice:operator:*\nbobtoken:bob:writer:*\ncaroltoken:carol:operator:*")
	require.NoError(t, err)
	outbox := &desktopTestOutbox{}
	d := &desktopAPI{
		store:      store,
		events:     outbox,
		log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		journalURL: journalURL,
		conv:       conv,
	}
	d.nodes.init()
	mux := http.NewServeMux()
	d.registerDesktopHitlRoutes(mux, gate)
	d.registerDesktopAgentRoutes(mux, gate)
	d.registerDesktopArtifactRoutes(mux, gate)
	result := &desktopTestServer{
		Server: httptest.NewServer(gate.Authenticate(mux)),
		api:    d,
		outbox: outbox,
	}
	t.Cleanup(result.Close)
	return result
}

// installApprovalHook подключает capture-хук approvalHook (Temporal в тестах
// отсутствует: фиксируем только аргументы вызова).
func (s *desktopTestServer) installApprovalHook() *desktopHookCapture {
	capture := &desktopHookCapture{}
	s.api.approvalHook = capture.call
	return capture
}

type desktopHookCapture struct {
	mu       sync.Mutex
	calls    []desktopHookCall
	failWith error
}

type desktopHookCall struct {
	RunID       string
	OperationID string
	Approved    bool
	Reason      string
	ActorID     string
}

func (c *desktopHookCapture) call(_ context.Context, runID, operationID string, approved bool, _ map[string]any, reason, actorID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, desktopHookCall{
		RunID: runID, OperationID: operationID, Approved: approved, Reason: reason, ActorID: actorID,
	})
	return c.failWith
}

func (c *desktopHookCapture) all() []desktopHookCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]desktopHookCall{}, c.calls...)
}

func desktopTestRequest(t *testing.T, server *desktopTestServer, method, token, path, body string) (int, string) {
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

func desktopGet(t *testing.T, server *desktopTestServer, token, path string) (int, string) {
	return desktopTestRequest(t, server, http.MethodGet, token, path, "")
}

func desktopPost(t *testing.T, server *desktopTestServer, token, path, body string) (int, string) {
	return desktopTestRequest(t, server, http.MethodPost, token, path, body)
}

func desktopPatch(t *testing.T, server *desktopTestServer, token, path, body string) (int, string) {
	return desktopTestRequest(t, server, http.MethodPatch, token, path, body)
}

func desktopDelete(t *testing.T, server *desktopTestServer, token, path string) (int, string) {
	return desktopTestRequest(t, server, http.MethodDelete, token, path, "")
}

// desktopEventStub собирает событие журнала для фейк-журнала.
func desktopEventStub(eventType, runID, actor string, at time.Time, data map[string]any) observation.Event {
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    eventType + "/" + runID + "/" + strconv.FormatInt(at.UnixNano(), 10),
		OccurredAt: at,
		Source:     observation.Source{ID: "kernel", Integration: "agent-kernel", Version: "1"},
		Context:    observation.Context{Run: runID, Actor: observation.Actor{ID: actor, Type: "human"}},
		Type:       eventType,
		Data:       data,
	}
}

func desktopTimePtr(t *testing.T, value string) *time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	require.NoError(t, err)
	return &parsed
}
