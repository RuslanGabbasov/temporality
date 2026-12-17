package main

// Тесты Execution Control Service (docs/execution-control-plane.md §6–7,
// §15.5, §16, §22.2–22.3): управляющие действия без LLM (моки cancel/
// terminate/mandate-переходов), идемпотентность по client_request_id,
// адресная доставка инструкций только в указанный Run, разделение прав
// (observer не может стопать), Emergency Stop по всем подсистемам и явные
// ошибки в статусе применения. Методы фейков — в этом файле.

import (
	"context"
	"encoding/json"
	"errors"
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
	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// Фейки
// ---------------------------------------------------------------------------

// executionControlFakeStore — in-memory реализация executionControlStore.
type executionControlFakeStore struct {
	mu            sync.Mutex
	interventions map[string]*workspace.Intervention
	order         []string
	byClient      map[string]string
	mandates      map[string]*workspace.Mandate
	requests      map[string]*workspace.DesktopToolRequest
	targets       map[string]*workspace.ExecutionTarget
	runs          map[string]*workspace.Run
	runOwners     map[string]string
	audits        []storedAudit
	alerts        map[string]*workspace.Alert
	alertsByDedup map[string]string
	users         map[string]workspace.User
	events        []observation.Event

	narrowCalls      []string
	transitionCalls  []string
	cancelReqCalls   []string
	revokeMandates   []string
	revokeTargets    []string
	toolStatusWrites int

	controlState    string
	controlStateErr error
}

func newExecutionControlFakeStore() *executionControlFakeStore {
	return &executionControlFakeStore{
		interventions: map[string]*workspace.Intervention{},
		byClient:      map[string]string{},
		mandates:      map[string]*workspace.Mandate{},
		requests:      map[string]*workspace.DesktopToolRequest{},
		targets:       map[string]*workspace.ExecutionTarget{},
		runs:          map[string]*workspace.Run{},
		runOwners:     map[string]string{},
		alerts:        map[string]*workspace.Alert{},
		alertsByDedup: map[string]string{},
		users:         map[string]workspace.User{},
	}
}

func (s *executionControlFakeStore) CreateIntervention(_ context.Context, i *workspace.Intervention) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i.ClientRequestID != "" {
		key := i.CreatedBy + "|" + i.ClientRequestID
		if _, ok := s.byClient[key]; ok {
			return nil
		}
		s.byClient[key] = i.ID
	}
	if _, ok := s.interventions[i.ID]; ok {
		return nil
	}
	now := time.Now().UTC()
	clone := *i
	if clone.Status == "" {
		clone.Status = workspace.InterventionStatusCreated
	}
	clone.CreatedAt, clone.UpdatedAt = now, now
	s.interventions[i.ID] = &clone
	s.order = append(s.order, i.ID)
	*i = clone
	return nil
}

func (s *executionControlFakeStore) GetIntervention(_ context.Context, id string) (workspace.Intervention, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.interventions[id]
	if !ok {
		return workspace.Intervention{}, workspace.ErrNotFound
	}
	return *it, nil
}

func (s *executionControlFakeStore) GetInterventionByClientRequestID(_ context.Context, createdBy, clientRequestID string) (workspace.Intervention, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byClient[createdBy+"|"+clientRequestID]
	if !ok {
		return workspace.Intervention{}, workspace.ErrNotFound
	}
	return *s.interventions[id], nil
}

func (s *executionControlFakeStore) ListInterventions(_ context.Context, f workspace.InterventionFilter) ([]workspace.Intervention, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	match := func(it *workspace.Intervention) bool {
		if f.CreatedBy != "" && it.CreatedBy != f.CreatedBy {
			return false
		}
		if f.RunID != "" && it.RunID != f.RunID {
			return false
		}
		if f.TargetID != "" && it.TargetID != f.TargetID {
			return false
		}
		if f.OperationID != "" && it.OperationID != f.OperationID {
			return false
		}
		if f.SessionID != "" && it.SessionID != f.SessionID {
			return false
		}
		if f.MandateID != "" && it.MandateID != f.MandateID {
			return false
		}
		if f.Status != "" && it.Status != f.Status {
			return false
		}
		return true
	}
	out := []workspace.Intervention{}
	for idx := len(s.order) - 1; idx >= 0; idx-- {
		it := s.interventions[s.order[idx]]
		if match(it) {
			out = append(out, *it)
		}
	}
	return out, nil
}

func (s *executionControlFakeStore) TransitionIntervention(_ context.Context, id, to string, p workspace.InterventionPatch) (workspace.Intervention, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.interventions[id]
	if !ok {
		return workspace.Intervention{}, false, workspace.ErrNotFound
	}
	transition := it.Status != to
	if transition && !workspace.InterventionTransitionAllowed(it.Status, to) {
		return workspace.Intervention{}, false, errors.New("intervention transition not allowed: " + it.Status + " -> " + to)
	}
	if !transition && p.FailedReason == "" && p.Result == nil && p.Understanding == "" && p.PlanChanges == "" && p.AppliedEvidence == "" {
		return *it, false, nil
	}
	now := time.Now().UTC()
	if p.FailedReason != "" {
		it.FailedReason = p.FailedReason
	}
	if p.Result != nil {
		// JSON-раунд-трип как у SQL-хранилища (JSONB): Result всегда map[string]any.
		encoded, _ := json.Marshal(p.Result)
		var roundTrip map[string]any
		_ = json.Unmarshal(encoded, &roundTrip)
		it.Result = roundTrip
	}
	if p.Understanding != "" {
		it.Understanding = p.Understanding
	}
	if p.PlanChanges != "" {
		it.PlanChanges = p.PlanChanges
	}
	if p.AppliedEvidence != "" {
		it.AppliedEvidence = p.AppliedEvidence
	}
	it.Status = to
	it.UpdatedAt = now
	switch to {
	case workspace.InterventionStatusDelivered:
		if it.DeliveredAt == nil {
			it.DeliveredAt = &now
		}
	case workspace.InterventionStatusAcknowledged:
		if it.AcknowledgedAt == nil {
			it.AcknowledgedAt = &now
		}
	case workspace.InterventionStatusApplied:
		if it.AppliedAt == nil {
			it.AppliedAt = &now
		}
	}
	return *it, transition, nil
}

func (s *executionControlFakeStore) InterventionRunControlState(_ context.Context, runID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.controlStateErr != nil {
		return "", s.controlStateErr
	}
	if s.controlState != "" {
		return s.controlState, nil
	}
	state := ""
	for _, id := range s.order {
		it := s.interventions[id]
		if it.RunID != runID || it.Status != workspace.InterventionStatusApplied {
			continue
		}
		switch it.Type {
		case workspace.InterventionTypePauseRun:
			state = "paused"
		case workspace.InterventionTypeStopRun:
			state = "stopped"
		case workspace.InterventionTypeResumeRun:
			state = ""
		}
	}
	return state, nil
}

func (s *executionControlFakeStore) GetMandate(_ context.Context, id string) (workspace.Mandate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.mandates[id]
	if !ok {
		return workspace.Mandate{}, workspace.ErrNotFound
	}
	return *m, nil
}

func (s *executionControlFakeStore) CreateMandate(_ context.Context, m *workspace.Mandate) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.ID == "" {
		return errors.New("id is required")
	}
	if _, ok := s.mandates[m.ID]; ok {
		return nil
	}
	clone := *m
	s.mandates[m.ID] = &clone
	return nil
}

func (s *executionControlFakeStore) ListMandates(_ context.Context, userID string, activeOnly bool) ([]workspace.Mandate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.Mandate{}
	for _, m := range s.mandates {
		if m.UserID != userID {
			continue
		}
		if activeOnly && m.Revoked() {
			continue
		}
		out = append(out, *m)
	}
	return out, nil
}

func (s *executionControlFakeStore) TransitionMandate(_ context.Context, id, to string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.mandates[id]
	if !ok {
		return false, workspace.ErrNotFound
	}
	s.transitionCalls = append(s.transitionCalls, id+":"+to)
	if m.Status == to {
		return false, nil
	}
	if !workspace.MandateTransitionAllowed(m.Status, to) {
		return false, errors.New("mandate transition not allowed: " + m.Status + " -> " + to)
	}
	m.Status = to
	return true, nil
}

func (s *executionControlFakeStore) NarrowMandate(_ context.Context, id string, limits map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.mandates[id]
	if !ok {
		return workspace.ErrNotFound
	}
	s.narrowCalls = append(s.narrowCalls, id)
	m.Limits = limits
	return nil
}

func (s *executionControlFakeStore) RevokeMandate(_ context.Context, id string, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.mandates[id]
	if !ok {
		return false, workspace.ErrNotFound
	}
	s.revokeMandates = append(s.revokeMandates, id)
	if m.Revoked() {
		return false, nil
	}
	m.RevokedAt = &at
	m.Status = workspace.MandateStatusRevoked
	for _, req := range s.requests {
		if req.MandateID == id && !desktopExecIsTerminal(req.Status) {
			req.Status = desktopExecStatusCancelled
			finished := at
			req.FinishedAt = &finished
		}
	}
	return true, nil
}

func (s *executionControlFakeStore) GetToolRequest(_ context.Context, requestID string) (workspace.DesktopToolRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	req, ok := s.requests[requestID]
	if !ok {
		return workspace.DesktopToolRequest{}, workspace.ErrNotFound
	}
	return *req, nil
}

func (s *executionControlFakeStore) ListToolRequests(_ context.Context, f workspace.DesktopToolRequestFilter) ([]workspace.DesktopToolRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.DesktopToolRequest{}
	for _, req := range s.requests {
		if f.UserID != "" && req.UserID != f.UserID {
			continue
		}
		if f.NodeID != "" && req.NodeID != f.NodeID {
			continue
		}
		if f.Status != "" && req.Status != f.Status {
			continue
		}
		if f.Open && desktopExecIsTerminal(req.Status) {
			continue
		}
		out = append(out, *req)
	}
	return out, nil
}

func (s *executionControlFakeStore) UpdateToolRequestStatus(_ context.Context, requestID, status string, finishedAt *time.Time, _ *workspace.DesktopToolResult) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	req, ok := s.requests[requestID]
	if !ok {
		return false, workspace.ErrNotFound
	}
	s.toolStatusWrites++
	if desktopExecIsTerminal(req.Status) || req.Status == status {
		return false, nil
	}
	req.Status = status
	if desktopExecIsTerminal(status) {
		req.FinishedAt = finishedAt
	}
	return true, nil
}

func (s *executionControlFakeStore) CancelToolRequestsByMandate(_ context.Context, mandateID string, at time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancelReqCalls = append(s.cancelReqCalls, mandateID)
	count := 0
	for _, req := range s.requests {
		if req.MandateID == mandateID && !desktopExecIsTerminal(req.Status) {
			req.Status = desktopExecStatusCancelled
			finished := at
			req.FinishedAt = &finished
			count++
		}
	}
	return count, nil
}

func (s *executionControlFakeStore) GetExecutionTarget(_ context.Context, id string) (workspace.ExecutionTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.targets[id]
	if !ok {
		return workspace.ExecutionTarget{}, workspace.ErrNotFound
	}
	return *t, nil
}

func (s *executionControlFakeStore) RevokeExecutionTarget(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.targets[id]
	if !ok {
		return workspace.ErrNotFound
	}
	s.revokeTargets = append(s.revokeTargets, id)
	t.Enabled = false
	now := time.Now().UTC()
	t.RevokedAt = &now
	return nil
}

func (s *executionControlFakeStore) GetRun(_ context.Context, id string) (workspace.Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[id]
	if !ok {
		return workspace.Run{}, workspace.ErrNotFound
	}
	return *r, nil
}

func (s *executionControlFakeStore) ListRunsByActor(_ context.Context, actorID string, _ int) ([]workspace.Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.Run{}
	for id, owner := range s.runOwners {
		if owner == actorID {
			out = append(out, *s.runs[id])
		}
	}
	return out, nil
}

func (s *executionControlFakeStore) RunSourceID(_ context.Context, _, _ string) (string, error) {
	return "src-1", nil
}

func (s *executionControlFakeStore) RecordAccessAudit(_ context.Context, actor, action, entityKind, entityID string, details map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.audits = append(s.audits, storedAudit{actor: actor, action: action, entityKind: entityKind, entityID: entityID, details: details})
	return nil
}

func (s *executionControlFakeStore) UpsertAlert(_ context.Context, a *workspace.Alert) (workspace.Alert, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.alertsByDedup[a.DedupKey]; ok {
		existing := s.alerts[id]
		existing.Occurrences++
		existing.LastSeenAt = time.Now().UTC()
		return *existing, false, nil
	}
	clone := *a
	if clone.Status == "" {
		clone.Status = workspace.AlertStatusOpen
	}
	s.alerts[clone.ID] = &clone
	s.alertsByDedup[clone.DedupKey] = clone.ID
	return clone, true, nil
}

func (s *executionControlFakeStore) GetUser(_ context.Context, id string) (workspace.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	user, ok := s.users[id]
	if !ok {
		return workspace.User{}, workspace.ErrNotFound
	}
	return user, nil
}

func (s *executionControlFakeStore) ListDesktopEvents(_ context.Context, _ [4]string, types []string, limit int) ([]observation.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []observation.Event{}
	for _, ev := range s.events {
		if len(types) > 0 {
			matched := false
			for _, want := range types {
				if ev.Type == want {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, ev)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *executionControlFakeStore) addUser(user workspace.User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[user.ID] = user
}

func (s *executionControlFakeStore) addEvent(ev observation.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
}

func (s *executionControlFakeStore) alertList() []workspace.Alert {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.Alert{}
	for _, alert := range s.alerts {
		out = append(out, *alert)
	}
	return out
}

func (s *executionControlFakeStore) auditActions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for _, audit := range s.audits {
		out = append(out, audit.action)
	}
	return out
}

// addRun регистрирует ран с владельцем (self-scope §2.3).
func (s *executionControlFakeStore) addRun(id, owner string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run := workspace.Run{ID: id, RunID: id, ProjectID: "proj", Status: "active"}
	s.runs[id] = &run
	s.runOwners[id] = owner
}

func (s *executionControlFakeStore) addMandate(m workspace.Mandate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	clone := m
	s.mandates[m.ID] = &clone
}

func (s *executionControlFakeStore) addRequest(req workspace.DesktopToolRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	clone := req
	s.requests[req.RequestID] = &clone
}

func (s *executionControlFakeStore) addTarget(t workspace.ExecutionTarget) {
	s.mu.Lock()
	defer s.mu.Unlock()
	clone := t
	s.targets[t.ID] = &clone
}

func (s *executionControlFakeStore) requestStatus(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[id].Status
}

func (s *executionControlFakeStore) mandate(id string) workspace.Mandate {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *s.mandates[id]
}

// executionControlFakeSessions — фейк адаптерных сессий.
type executionControlFakeSessions struct {
	mu              sync.Mutex
	mandateSessions map[string]int
	targetSessions  map[string]int
	ids             map[string]bool
	infos           map[string]ExecutionSessionInfo
	closedMandates  []string
	closedTargets   []string
	closedIDs       []string
}

func newExecutionControlFakeSessions() *executionControlFakeSessions {
	return &executionControlFakeSessions{
		mandateSessions: map[string]int{},
		targetSessions:  map[string]int{},
		ids:             map[string]bool{},
		infos:           map[string]ExecutionSessionInfo{},
	}
}

func (f *executionControlFakeSessions) open(mandateID, targetID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mandateSessions[mandateID]++
	f.targetSessions[targetID]++
	f.ids["ses-"+mandateID] = true
	now := time.Now().UTC()
	f.infos["ses-"+mandateID] = ExecutionSessionInfo{
		ID: "ses-" + mandateID, TargetID: targetID, MandateID: mandateID,
		Adapter: "ssh", State: executionSessionStateConnected,
		OpenedAt: now, LastActive: now,
	}
}

func (f *executionControlFakeSessions) closeByMandate(_ context.Context, mandateID string, reason ...string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := f.mandateSessions[mandateID]
	delete(f.mandateSessions, mandateID)
	if count > 0 {
		f.closedMandates = append(f.closedMandates, mandateID+"/"+sessionReason(reason))
		delete(f.infos, "ses-"+mandateID)
	}
	return count
}

func (f *executionControlFakeSessions) closeByTarget(_ context.Context, targetID string, reason ...string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := f.targetSessions[targetID]
	delete(f.targetSessions, targetID)
	if count > 0 {
		f.closedTargets = append(f.closedTargets, targetID+"/"+sessionReason(reason))
		for id, info := range f.infos {
			if info.TargetID == targetID {
				delete(f.infos, id)
			}
		}
	}
	return count
}

func (f *executionControlFakeSessions) closeByID(_ context.Context, sessionID string, reason ...string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ids[sessionID] {
		return false
	}
	delete(f.ids, sessionID)
	delete(f.infos, sessionID)
	f.closedIDs = append(f.closedIDs, sessionID+"/"+sessionReason(reason))
	return true
}

func (f *executionControlFakeSessions) ListExecutionSessions() []ExecutionSessionInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []ExecutionSessionInfo{}
	for _, info := range f.infos {
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (f *executionControlFakeSessions) GetExecutionSession(id string) (ExecutionSessionInfo, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	info, ok := f.infos[id]
	return info, ok
}

func (f *executionControlFakeSessions) countByMandate(_ context.Context, mandateID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mandateSessions[mandateID]
}

func (f *executionControlFakeSessions) countByTarget(_ context.Context, targetID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.targetSessions[targetID]
}

// executionControlFakeSignal — фейк сигналов workflow (nudgeSignaler).
type executionControlFakeSignal struct {
	mu    sync.Mutex
	calls []executionControlSignalCall
	err   error
}

type executionControlSignalCall struct {
	workflowID string
	signal     string
	arg        any
}

func (f *executionControlFakeSignal) SignalWorkflow(_ context.Context, workflowID, _, signalName string, arg any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.calls = append(f.calls, executionControlSignalCall{workflowID: workflowID, signal: signalName, arg: arg})
	return nil
}

func (f *executionControlFakeSignal) names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for _, call := range f.calls {
		out = append(out, call.signal)
	}
	return out
}

// executionControlCancelCapture — фейк отмены workflow рана (desktopCancelRun).
type executionControlCancelCapture struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (c *executionControlCancelCapture) call(_ context.Context, runID, project string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.calls = append(c.calls, runID+"@"+project)
	return nil
}

// runNotes — события run.user_note, записанные фейк-журналом.
func (o *desktopTestOutbox) runNotes() []observation.Event {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := []observation.Event{}
	for _, ev := range o.events {
		if ev.Type == "run.user_note" {
			out = append(out, ev)
		}
	}
	return out
}

var executionControlTestTokens = strings.Join([]string{
	"readertoken:reader:reader:*",
	"alicetoken:alice:operator:*",
	"caroltoken:carol:operator:*",
	"bobtoken:bob:writer:*",
	"admintoken:root:admin:*",
}, "\n")

// ---------------------------------------------------------------------------
// Harness
// ---------------------------------------------------------------------------

type executionControlEnv struct {
	server     *desktopTestServer
	store      *executionControlFakeStore
	sessions   *executionControlFakeSessions
	signal     *executionControlFakeSignal
	outbox     *desktopTestOutbox
	cancel     *executionControlCancelCapture
	toolCancel *executionControlToolCancel
}

// executionControlToolCancel — фейк сервисной отмены операций (§2.2):
// закрывает запись запроса, как это делает desktop-путь отмены, и возвращает
// настраиваемый результат контракта отмены (дефолт — подтверждённая
// остановка; results — построчные исключения для смешанных сценариев).
type executionControlToolCancel struct {
	store    *executionControlFakeStore
	mu       sync.Mutex
	requests []string
	status   string
	detail   string
	results  map[string]executionCancelResult
}

func (f *executionControlToolCancel) call(ctx context.Context, requestID, actorID, reason string) (executionCancelResult, error) {
	f.mu.Lock()
	f.requests = append(f.requests, requestID)
	status, detail, override := f.status, f.detail, executionCancelResult{}
	if f.results != nil {
		override = f.results[requestID]
	}
	f.mu.Unlock()
	if override.Status != "" {
		status, detail = override.Status, override.Detail
	}
	if status == "" {
		status = execCancelCancelled
	}
	switch status {
	case execCancelCancelled, execCancelRequested, execCancelAcknowledged:
		now := time.Now().UTC()
		ok, err := f.store.UpdateToolRequestStatus(ctx, requestID, desktopExecStatusCancelled, &now, nil)
		if err != nil {
			return executionCancelResult{Status: execCancelFailed, Detail: err.Error()}, err
		}
		if !ok {
			return executionCancelResult{Status: execCancelRaced, Detail: "completion raced with cancellation"}, nil
		}
	}
	return executionCancelResult{Status: status, Detail: detail}, nil
}

func newExecutionControlEnv(t *testing.T) *executionControlEnv {
	t.Helper()
	return newExecutionControlEnvWithTokens(t, executionControlTestTokens)
}

// newExecutionControlEnvWithTokens — тот же контур с произвольным набором
// токенов (тесты гранулярных permissions, §5).
func newExecutionControlEnvWithTokens(t *testing.T, tokens string) *executionControlEnv {
	t.Helper()
	store := newExecutionControlFakeStore()
	sessions := newExecutionControlFakeSessions()
	signal := &executionControlFakeSignal{}
	outbox := &desktopTestOutbox{}
	cancel := &executionControlCancelCapture{}
	toolCancel := &executionControlToolCancel{store: store}
	gate, err := controlplane.NewGate(tokens)
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterExecutionControlRoutes(mux, ExecutionControlDeps{
		Gate:       gate,
		Store:      store,
		Signal:     signal,
		Journal:    outbox,
		Sessions:   sessions,
		CancelRun:  cancel.call,
		ToolCancel: toolCancel.call,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:        func() time.Time { return time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) },
	})
	server := &desktopTestServer{Server: httptest.NewServer(gate.Authenticate(mux)), outbox: outbox}
	t.Cleanup(server.Close)
	return &executionControlEnv{
		server: server, store: store, sessions: sessions,
		signal: signal, outbox: outbox, cancel: cancel, toolCancel: toolCancel,
	}
}

type executionControlBody struct {
	Intervention desktopInterventionCard `json:"intervention"`
	Application  executionApplication    `json:"application"`
	Idempotent   bool                    `json:"idempotent"`
}

func executionControlPost(t *testing.T, env *executionControlEnv, token, path, body string) (int, executionControlBody) {
	t.Helper()
	status, raw := desktopPost(t, env.server, token, path, body)
	var decoded executionControlBody
	require.NoError(t, json.Unmarshal([]byte(raw), &decoded), raw)
	return status, decoded
}

// seedRun1 — типовой набор: ран run-1 (alice), мандат и открытая операция.
func (env *executionControlEnv) seedRun1() {
	env.store.addRun("run-1", "alice")
	env.store.addMandate(workspace.Mandate{
		ID: "mandate-1", UserID: "alice", ScopeKind: "run", ScopeID: "run-1",
		RunID: "run-1", TargetID: "target-1", Status: workspace.MandateStatusActive,
		Limits:    map[string]any{"allowed_tools": []any{"shell", "files"}},
		CreatedAt: time.Now().UTC(),
	})
}

// ---------------------------------------------------------------------------
// §7.3 Stop Operation
// ---------------------------------------------------------------------------

func TestExecutionControlStopOperationApplies(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "op-1", UserID: "alice", RunID: "run-1", ToolID: "shell",
		Status: desktopExecStatusRunning,
	})

	status, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/operations/op-1/stop", `{"reason":"too slow"}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, workspace.InterventionTypeStopOperation, body.Intervention.Type)
	require.Equal(t, workspace.InterventionScopeOperation, body.Intervention.Scope.Type)
	require.Equal(t, workspace.InterventionStatusApplied, body.Intervention.Status)
	require.Equal(t, "applied", body.Application.Status)
	require.True(t, body.Application.Applied)
	require.Equal(t, "tool_request_cancelled", body.Application.Details["mechanism"])
	// Фактическое состояние операции зафиксировано (§22.2).
	require.Equal(t, desktopExecStatusCancelled, env.store.requestStatus("op-1"))
	// Аудит каждой операции (§6).
	actions := env.store.auditActions()
	require.Contains(t, actions, "intervention.created")
	require.Contains(t, actions, "intervention.applied")
}

// TestExecutionControlCancelContractRequested — §2.2: отправка команды
// отмены фиксируется контрактом cancel_requested и НЕ выдаётся за
// подтверждённую остановку (подтверждение — отчёт исполнителя).
func TestExecutionControlCancelContractRequested(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.toolCancel.status = execCancelRequested
	env.toolCancel.detail = "delivered to the connector"
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "op-req", UserID: "alice", RunID: "run-1", ToolID: "shell",
		Status: desktopExecStatusRunning,
	})

	_, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/operations/op-req/stop", `{}`)
	require.Equal(t, "cancel_requested", body.Application.Details["cancel_status"])
	require.Equal(t, "cancellation_requested", body.Application.Details["mechanism"])
}

// TestExecutionControlCancelUnconfirmedIsNotSuccess — §2.2: отсутствие
// подтверждения остановки не считается успехом — действие помечается
// неуспешным с честной причиной.
func TestExecutionControlCancelUnconfirmedIsNotSuccess(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.toolCancel.status = execCancelUnconfirmed
	env.toolCancel.detail = "connector did not answer"
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "op-unc", UserID: "alice", RunID: "run-1", ToolID: "shell",
		Status: desktopExecStatusRunning,
	})

	_, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/operations/op-unc/stop", `{}`)
	require.Equal(t, "failed", body.Application.Status)
	require.Equal(t, "cancel_unconfirmed", body.Application.Details["cancel_status"])
	require.False(t, body.Application.Applied, "неподтверждённая остановка не успех")
}

// TestExecutionControlCancelBreakdown — §2.4: итоговые показатели отмены
// отражают фактический результат по каждой операции («затронуто» ≠
// «отменено»), для каждого показателя — своя операция.
func TestExecutionControlCancelBreakdown(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addRun("run-1", "alice")
	env.toolCancel.results = map[string]executionCancelResult{
		"op-done":  {Status: execCancelCancelled},
		"op-req":   {Status: execCancelRequested},
		"op-unc":   {Status: execCancelUnconfirmed, Detail: "no answer"},
		"op-race":  {Status: execCancelRaced, Detail: "completion raced with cancellation"},
		"op-again": {Status: execCancelAlreadyDone, Detail: "operation is already finished"},
	}
	env.store.addRequest(workspace.DesktopToolRequest{RequestID: "op-done", UserID: "alice", RunID: "run-1", ToolID: "shell", Status: desktopExecStatusRunning})
	env.store.addRequest(workspace.DesktopToolRequest{RequestID: "op-req", UserID: "alice", RunID: "run-1", ToolID: "shell", Status: desktopExecStatusRunning})
	env.store.addRequest(workspace.DesktopToolRequest{RequestID: "op-unc", UserID: "alice", RunID: "run-1", ToolID: "shell", Status: desktopExecStatusRunning})
	env.store.addRequest(workspace.DesktopToolRequest{RequestID: "op-race", UserID: "alice", RunID: "run-1", ToolID: "shell", Status: desktopExecStatusRunning})
	env.store.addRequest(workspace.DesktopToolRequest{RequestID: "op-again", UserID: "alice", RunID: "run-1", ToolID: "shell", Status: desktopExecStatusRunning})

	_, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/runs/run-1/stop", `{"confirm":true}`)
	details := body.Application.Details
	require.Equal(t, float64(5), details["operations_affected"], "затронуто — все открытые операции Run")
	require.Equal(t, float64(1), details["operations_cancelled"], "фактически остановлена одна")
	require.Equal(t, float64(1), details["operations_cancel_requested"], "по одной — отправлен запрос")
	require.Equal(t, float64(1), details["operations_unconfirmed"], "по одной — без подтверждения")
	require.Equal(t, float64(1), details["operations_raced"], "по одной — завершение обогнало отмену")
	require.Equal(t, float64(1), details["operations_already_completed"], "по одной — завершилась до отмены")
	require.Equal(t, float64(0), details["operations_failed"])
}

func TestExecutionControlStopOperationFinishedIsNotSuccess(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "op-2", UserID: "alice", RunID: "run-1", ToolID: "shell",
		Status: desktopExecStatusCompleted,
	})

	_, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/operations/op-2/stop", `{}`)
	// §7.3: завершившаяся операция не показывается остановленной —
	// «completion raced with cancellation» отображается явно (§22.2).
	require.Equal(t, "failed", body.Application.Status)
	require.False(t, body.Application.Applied)
	require.NotEmpty(t, body.Application.Errors)
	require.Contains(t, strings.Join(body.Application.Errors, " "), "already finished")
	require.Equal(t, "completion_raced_with_cancellation", body.Application.Details["state"])
	require.Equal(t, workspace.InterventionStatusFailed, body.Intervention.Status)
	require.NotEmpty(t, body.Intervention.FailedReason)
}

// ---------------------------------------------------------------------------
// §7.4 Stop Run + §16.3 подтверждение
// ---------------------------------------------------------------------------

func TestExecutionControlStopRunRequiresConfirmationAndCancels(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.seedRun1()
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "op-1", UserID: "alice", RunID: "run-1", MandateID: "mandate-1",
		ToolID: "shell", Status: desktopExecStatusRunning,
	})
	env.sessions.open("mandate-1", "target-1")

	// Без confirm — 409 с перечнем затрагиваемых объектов; вмешательство не создано.
	status, raw := desktopPost(t, env.server, "alicetoken", "/v1/desktop/runs/run-1/stop", `{"reason":"wrong branch"}`)
	require.Equal(t, http.StatusConflict, status)
	require.Contains(t, raw, "confirmation_required")
	require.Empty(t, env.cancel.calls)

	status, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/runs/run-1/stop",
		`{"reason":"wrong branch","confirm":true}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, workspace.InterventionTypeStopRun, body.Intervention.Type)
	require.Equal(t, "applied", body.Application.Status)
	// Отмена workflow — без LLM, существующим cancel-путём рана.
	require.Equal(t, []string{"run-1@proj"}, env.cancel.calls)
	require.Equal(t, desktopExecStatusCancelled, env.store.requestStatus("op-1"))
	require.Contains(t, env.sessions.closedMandates, "mandate-1/run_stopped")
	require.Equal(t, float64(1), body.Application.Details["operations_cancelled"])
	require.Equal(t, float64(1), body.Application.Details["sessions_closed"])
	affected, ok := body.Application.Details["affected_runs"].([]any)
	require.True(t, ok)
	require.Len(t, affected, 1)
	require.Equal(t, "run-1", affected[0].(map[string]any)["run_id"])
}

func TestExecutionControlStopRunReportsCancelFailure(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.seedRun1()
	env.cancel.err = errors.New("temporal rpc timeout")

	_, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/runs/run-1/stop", `{"confirm":true}`)
	// §22.2: ошибки остановки отображаются явно.
	require.Contains(t, body.Application.Status, "failed")
	require.NotEmpty(t, body.Application.Errors)
	require.Contains(t, body.Application.Errors[0], "run cancel failed")
}

// ---------------------------------------------------------------------------
// §7.1–7.2 Pause/Resume Run
// ---------------------------------------------------------------------------

func TestExecutionControlPauseAndResumeRunSignals(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.seedRun1()

	status, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/runs/run-1/pause", `{"reason":"review"}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, "applied", body.Application.Status)
	require.Equal(t, "kernel.pause", body.Application.Details["signal"])
	require.Contains(t, body.Application.Details["note"], "next step boundary")
	require.Equal(t, []string{kernelagent.PauseSignal}, env.signal.names())
	pauseArg := env.signal.calls[0].arg.(kernelagent.RunControlSignal)
	require.Equal(t, body.Intervention.ID, pauseArg.InterventionID)
	require.Equal(t, "review", pauseArg.Reason)
	require.Equal(t, workflowIDFor("src-1", "proj", "run-1"), env.signal.calls[0].workflowID)

	status, body = executionControlPost(t, env, "alicetoken", "/v1/desktop/runs/run-1/resume", `{}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, "kernel.resume", body.Application.Details["signal"])
	require.Equal(t, []string{kernelagent.PauseSignal, kernelagent.ResumeSignal}, env.signal.names())
	// §7.2: состояние полномочий фиксируется в результате.
	require.Equal(t, float64(1), body.Application.Details["active_mandates"])
}

func TestExecutionControlPauseRunSignalFailureIsExplicit(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.seedRun1()
	env.signal.err = errors.New("workflow not found")

	_, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/runs/run-1/pause", `{}`)
	require.Equal(t, "failed", body.Application.Status)
	require.NotEmpty(t, body.Application.Errors)
	require.Contains(t, body.Application.Errors[0], "gone")
}

// ---------------------------------------------------------------------------
// §15.5 Идемпотентность
// ---------------------------------------------------------------------------

func TestExecutionControlIdempotentClientRequestID(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "op-1", UserID: "alice", RunID: "run-1", Status: desktopExecStatusRunning,
	})

	status, first := executionControlPost(t, env, "alicetoken", "/v1/desktop/operations/op-1/stop",
		`{"client_request_id":"key-1"}`)
	require.Equal(t, http.StatusCreated, status)
	require.False(t, first.Idempotent)
	require.Equal(t, 1, env.store.toolStatusWrites)

	// Повтор той же команды — не второе применение (§15.5).
	status, second := executionControlPost(t, env, "alicetoken", "/v1/desktop/operations/op-1/stop",
		`{"client_request_id":"key-1"}`)
	require.Equal(t, http.StatusOK, status)
	require.True(t, second.Idempotent)
	require.Equal(t, first.Intervention.ID, second.Intervention.ID)
	require.Equal(t, first.Intervention.Status, second.Intervention.Status)
	require.Equal(t, 1, env.store.toolStatusWrites)
}

// ---------------------------------------------------------------------------
// §6.6–6.7, §22.3 Адресные инструкции
// ---------------------------------------------------------------------------

func TestExecutionControlInstructionDeliveredToAddressedRunOnly(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addRun("run-a", "alice")
	env.store.addRun("run-b", "alice")

	status, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/interventions",
		`{"intervention":{"type":"instruction","scope":{"type":"run","run_id":"run-a"},`+
			`"reason":"wrong directory","content":"Продолжай только в исходном модуле."}}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, workspace.InterventionStatusDelivered, body.Intervention.Status)
	require.Equal(t, "delivered", body.Application.Status)

	// Доставка только в контекст указанного Run (§6.6): ни в run-b, ни в другие
	// раны пользователя сообщение не уходит (§22.3).
	notes := env.outbox.runNotes()
	require.Len(t, notes, 1)
	require.Equal(t, "run-a", notes[0].Context.Run)
	require.Len(t, env.signal.calls, 1)
	require.Equal(t, kernelagent.UserNoteSignal, env.signal.calls[0].signal)
	// Сигнал уходит в workflow именно рана A — не run-b и не другие раны
	// пользователя (§22.3).
	require.Equal(t, workflowIDFor("src-1", "proj", "run-a"), env.signal.calls[0].workflowID)
	require.NotEqual(t, workflowIDFor("src-1", "proj", "run-b"), env.signal.calls[0].workflowID)
	note := env.signal.calls[0].arg.(kernelagent.UserNote)
	require.Equal(t, "intervention/"+body.Intervention.ID, note.MessageID)
	require.Contains(t, note.Text, "Продолжай только в исходном модуле.")
}

// TestExecutionControlInstructionAcknowledgeRequiresEvidence — §11: заявление
// «применил» без подтверждающих оснований НЕ переводит в applied; обновление
// плана фиксируется отдельным состоянием plan_updated; applied — только с
// явным подтверждением, сопровождённым evidence.
func TestExecutionControlInstructionAcknowledgeRequiresEvidence(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addRun("run-a", "alice")

	_, created := executionControlPost(t, env, "alicetoken", "/v1/desktop/interventions",
		`{"intervention":{"type":"instruction","scope":{"type":"run","run_id":"run-a"},"content":"Сделай минимальный diff."}}`)
	require.Equal(t, workspace.InterventionStatusDelivered, created.Intervention.Status)

	// §11: подтверждение с обновлением плана и заявлением применения БЕЗ
	// evidence — состояние plan_updated, применение не подтверждено.
	status, raw := desktopPost(t, env.server, "alicetoken",
		"/v1/desktop/interventions/"+created.Intervention.ID+"/acknowledge",
		`{"understanding":"Локализую проблему.","plan_changes":"Минимальный diff вместо переписывания.","applied":true}`)
	require.Equal(t, http.StatusOK, status)
	var body executionControlBody
	require.NoError(t, json.Unmarshal([]byte(raw), &body))
	require.Equal(t, workspace.InterventionStatusPlanUpdated, body.Intervention.Status)
	require.Contains(t, raw, "applied_note", "отказ от applied без evidence показан явно")
	require.Equal(t, "Локализую проблему.", body.Intervention.Understanding)

	// Явное подтверждение с evidence → applied (evidence=inferred, §2.5).
	status, raw = desktopPost(t, env.server, "alicetoken",
		"/v1/desktop/interventions/"+created.Intervention.ID+"/acknowledge",
		`{"applied":true,"applied_evidence":"run-a/evt-42"}`)
	require.Equal(t, http.StatusOK, status)
	require.NoError(t, json.Unmarshal([]byte(raw), &body))
	require.Equal(t, workspace.InterventionStatusApplied, body.Intervention.Status)
	require.Equal(t, "inferred", body.Intervention.AppliedEvidence)
	require.NotNil(t, body.Intervention.DeliveredAt)
	require.NotNil(t, body.Intervention.AcknowledgedAt)
	require.NotNil(t, body.Intervention.AppliedAt)

	// Повтор подтверждения идемпотентен (§15.5).
	status, raw = desktopPost(t, env.server, "alicetoken",
		"/v1/desktop/interventions/"+created.Intervention.ID+"/acknowledge",
		`{"understanding":"Локализую проблему.","applied":true}`)
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, raw, workspace.InterventionStatusApplied)
}

// ---------------------------------------------------------------------------
// §6.8 Немедленные ограничения
// ---------------------------------------------------------------------------

func TestExecutionControlInstructionConstraintAppliedImmediately(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.seedRun1()
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "op-1", UserID: "alice", RunID: "run-1", Status: desktopExecStatusRunning,
	})

	// Смешанное вмешательство: текст + техническое ограничение. Ограничение
	// применяется немедленно через NarrowMandate, не дожидаясь LLM (§6.8).
	_, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/interventions",
		`{"intervention":{"type":"instruction","scope":{"type":"run","run_id":"run-1"},`+
			`"content":"Не запускай миграции.","constraints":{"allowed_tools":["shell"]}}}`)
	require.Equal(t, workspace.InterventionStatusDelivered, body.Intervention.Status)
	require.Equal(t, []string{"mandate-1"}, env.store.narrowCalls)
	require.Equal(t, map[string]any{"allowed_tools": []any{"shell"}}, env.store.mandate("mandate-1").Limits)
	require.NotEmpty(t, body.Application.Details["open_operations_for_review"])
}

func TestExecutionControlInstructionConstraintViolationIsExplicit(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.seedRun1()

	// Ограничение шире текущих лимитов мандата не применяется молча.
	_, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/interventions",
		`{"intervention":{"type":"instruction","scope":{"type":"run","run_id":"run-1"},`+
			`"content":"Не используй docker.","constraints":{"allowed_tools":["docker"]}}}`)
	require.Equal(t, "partial", body.Application.Status)
	require.NotEmpty(t, body.Application.Errors)
	require.NotEmpty(t, body.Application.Details["violations"])
	require.Empty(t, env.store.narrowCalls)
	// Ограничение не подменено текстом: инструкция доставлена, но запрет
	// технически НЕ применён (§22.3 «технические ограничения не подменяются»).
	require.Equal(t, workspace.InterventionStatusDelivered, body.Intervention.Status)
}

// ---------------------------------------------------------------------------
// §7.5–7.7 Mandate
// ---------------------------------------------------------------------------

func TestExecutionControlMandateSuspendRestrictRevoke(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addRun("run-1", "alice")
	env.store.addMandate(workspace.Mandate{
		ID: "mand-1", UserID: "alice", ScopeKind: "run", ScopeID: "run-1",
		Status: workspace.MandateStatusActive, Limits: map[string]any{"allowed_tools": []any{"shell", "files"}},
	})
	env.store.addMandate(workspace.Mandate{
		ID: "mand-2", UserID: "alice", ScopeKind: "run", ScopeID: "run-1",
		Status: workspace.MandateStatusActive, Limits: map[string]any{"allowed_tools": []any{"shell", "files"}},
	})
	env.store.addMandate(workspace.Mandate{
		ID: "mand-3", UserID: "alice", ScopeKind: "run", ScopeID: "run-1",
		Status: workspace.MandateStatusActive,
	})

	// Suspend (§7.5): TransitionMandate без LLM.
	status, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/mandates/mand-1/suspend", `{"reason":"staging alert"}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, "applied", body.Application.Status)
	require.Contains(t, env.store.transitionCalls, "mand-1:suspended")
	require.Equal(t, workspace.MandateStatusSuspended, env.store.mandate("mand-1").Status)
	require.Equal(t, "suspended", body.Application.Details["mandate_status"])

	// Restrict (§7.6): сужение применяется, расширение отклоняется явно.
	status, body = executionControlPost(t, env, "alicetoken", "/v1/desktop/mandates/mand-2/restrict",
		`{"limits":{"allowed_tools":["shell"]}}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, []string{"mand-2"}, env.store.narrowCalls)
	require.Equal(t, map[string]any{"allowed_tools": []any{"shell"}}, env.store.mandate("mand-2").Limits)

	_, body = executionControlPost(t, env, "alicetoken", "/v1/desktop/mandates/mand-2/restrict",
		`{"limits":{"allowed_tools":["docker"]}}`)
	require.Equal(t, "failed", body.Application.Status)
	require.NotEmpty(t, body.Application.Details["violations"])
	require.Equal(t, []string{"mand-2"}, env.store.narrowCalls)

	// Revoke (§7.7): без активных операций/сессий подтверждение не требуется.
	status, body = executionControlPost(t, env, "alicetoken", "/v1/desktop/interventions",
		`{"intervention":{"type":"revoke_mandate","scope":{"type":"mandate","mandate_id":"mand-3"},"reason":"done"}}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, "applied", body.Application.Status)
	require.True(t, env.store.mandate("mand-3").Revoked())
	require.Contains(t, env.store.revokeMandates, "mand-3")
}

func TestExecutionControlRevokeMandateConfirmation(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addMandate(workspace.Mandate{
		ID: "mand-1", UserID: "alice", ScopeKind: "run", ScopeID: "run-1",
		Status: workspace.MandateStatusActive,
	})
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "op-1", UserID: "alice", RunID: "run-1", MandateID: "mand-1", Status: desktopExecStatusRunning,
	})

	// §16.3: Revoke Mandate с затрагиваемыми операциями — подтверждение.
	status, raw := desktopPost(t, env.server, "alicetoken", "/v1/desktop/interventions",
		`{"intervention":{"type":"revoke_mandate","scope":{"type":"mandate","mandate_id":"mand-1"}}}`)
	require.Equal(t, http.StatusConflict, status)
	require.Contains(t, raw, "confirmation_required")

	status, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/interventions",
		`{"intervention":{"type":"revoke_mandate","scope":{"type":"mandate","mandate_id":"mand-1"},"confirm":true}}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, "applied", body.Application.Status)
	require.Equal(t, desktopExecStatusCancelled, env.store.requestStatus("op-1"))
}

func TestExecutionControlRecordMandateRevokeIdempotent(t *testing.T) {
	store := newExecutionControlFakeStore()
	store.addMandate(workspace.Mandate{
		ID: "mand-1", UserID: "alice", ScopeKind: "agent", ScopeID: "a",
		Status: workspace.MandateStatusActive,
	})
	_, err := store.RevokeMandate(context.Background(), "mand-1", time.Now().UTC())
	require.NoError(t, err)

	card, app, ok := executionRecordMandateRevoke(context.Background(), store, "alice", "mand-1", "reason")
	require.True(t, ok)
	require.Equal(t, workspace.InterventionTypeRevokeMandate, card.Type)
	require.Equal(t, workspace.InterventionStatusApplied, card.Status)
	require.Equal(t, "applied", app.Status)

	// Повтор отзыва не создаёт второго вмешательства (§15.5).
	again, _, ok := executionRecordMandateRevoke(context.Background(), store, "alice", "mand-1", "reason")
	require.True(t, ok)
	require.Equal(t, card.ID, again.ID)
}

// ---------------------------------------------------------------------------
// §7.8 Emergency Stop Target
// ---------------------------------------------------------------------------

func TestExecutionControlEmergencyStopTarget(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addUser(workspace.User{ID: "alice"})
	env.store.addTarget(workspace.ExecutionTarget{
		ID: "target-1", OwnerID: "alice", Name: "staging", Type: workspace.TargetTypeServer,
		Adapter: "ssh", NodeID: "node-1", Enabled: true,
	})
	env.store.addMandate(workspace.Mandate{ID: "mand-2", UserID: "alice", TargetID: "target-1", Status: workspace.MandateStatusActive})
	env.store.addMandate(workspace.Mandate{ID: "mand-3", UserID: "alice", TargetID: "target-2", Status: workspace.MandateStatusActive})
	// Операции среды: по узлу и по мандату среды; третья — чужая среда.
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "req-a", UserID: "alice", NodeID: "node-1", RunID: "run-1", Status: desktopExecStatusRunning,
	})
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "req-b", UserID: "alice", NodeID: "node-9", RunID: "run-2", MandateID: "mand-2", Status: desktopExecStatusRunning,
	})
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "req-c", UserID: "alice", NodeID: "node-7", RunID: "run-3", MandateID: "mand-3", Status: desktopExecStatusRunning,
	})
	env.sessions.open("mand-2", "target-1")

	// §16.3: подтверждение с перечнем затрагиваемых объектов.
	status, raw := desktopPost(t, env.server, "alicetoken", "/v1/desktop/targets/target-1/emergency-stop", `{}`)
	require.Equal(t, http.StatusConflict, status)
	require.Contains(t, raw, "confirmation_required")
	require.Empty(t, env.store.revokeTargets)

	status, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/targets/target-1/emergency-stop", `{"confirm":true}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, "applied", body.Application.Status)

	// Все подсистемы затронуты (§7.8): блокировка среды, операции, сессии.
	target, err := env.store.GetExecutionTarget(context.Background(), "target-1")
	require.NoError(t, err)
	require.False(t, target.Enabled)
	require.NotNil(t, target.RevokedAt)
	require.Equal(t, desktopExecStatusCancelled, env.store.requestStatus("req-a"))
	require.Equal(t, desktopExecStatusCancelled, env.store.requestStatus("req-b"))
	// Чужая среда не затронута (§23.14: остановка одного Target не трогает остальное).
	require.Equal(t, desktopExecStatusRunning, env.store.requestStatus("req-c"))
	require.Contains(t, env.sessions.closedTargets, "target-1/target_emergency_stopped")

	// Результат по каждому Run (§7.9/§22.5).
	affected, ok := body.Application.Details["affected_runs"].([]any)
	require.True(t, ok)
	runs := map[string]map[string]any{}
	for _, item := range affected {
		entry := item.(map[string]any)
		runs[entry["run_id"].(string)] = entry
	}
	require.Len(t, runs, 2)
	require.Equal(t, float64(1), runs["run-1"]["operations_cancelled"])
	require.Equal(t, float64(1), runs["run-2"]["operations_cancelled"])

	// §7.8/§4.4: критическое событие target.emergency_stopped в потоке событий.
	stopped, ok := env.outbox.find("target.emergency_stopped")
	require.True(t, ok, "событие target.emergency_stopped опубликовано")
	require.Equal(t, "alice", stopped.Data["stopped_by"])
	require.Equal(t, "target-1", stopped.Data["target_id"])
	require.Equal(t, "critical", stopped.Data["severity"])

	// §7.8/сценарий 4 п.7: уведомление владельца — критический Alert
	// (правило ecp.target.emergency_stopped, дедуп по среде) в Attention.
	alerts := env.store.alertList()
	require.Len(t, alerts, 1)
	require.Equal(t, "ecp.target.emergency_stopped", alerts[0].RuleID)
	require.Equal(t, workspace.AlertSeverityCritical, alerts[0].Severity)
	require.Equal(t, "target-1", alerts[0].TargetID)
	require.Equal(t, "ecp.target.emergency_stopped:target-1", alerts[0].DedupKey)
	alertCreated, ok := env.outbox.find("alert.created")
	require.True(t, ok)
	require.Equal(t, "ecp.target.emergency_stopped", alertCreated.Data["rule_id"])
	require.Contains(t, alertCreated.EventID, alerts[0].ID, "событие alert.* для фида уведомлений")
	require.Equal(t, "alice", body.Application.Details["owner_notified"])

	// Повторная остановка идемпотентна по дедупу алерта (без второго алерта).
	status, _ = executionControlPost(t, env, "alicetoken", "/v1/desktop/targets/target-1/emergency-stop", `{"confirm":true}`)
	require.Equal(t, http.StatusCreated, status)
	require.Len(t, env.store.alertList(), 1)
}

// ---------------------------------------------------------------------------
// §2.3/§16 Разделение прав
// ---------------------------------------------------------------------------

func TestExecutionControlSeparatesViewAndManageRights(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.seedRun1()

	// Наблюдение разрешено: читатель видит список вмешательств.
	status, _ := desktopGet(t, env.server, "readertoken", "/v1/desktop/interventions")
	require.Equal(t, http.StatusOK, status)

	// Управление запрещено: observer/reader и writer не могут стопать.
	for _, token := range []string{"readertoken", "bobtoken"} {
		status, raw := desktopPost(t, env.server, token, "/v1/desktop/runs/run-1/stop", `{"confirm":true}`)
		require.Equal(t, http.StatusForbidden, status, token)
		require.NotEmpty(t, raw)
	}

	// Оператор-не владелец не управляет чужим раном/мандатом (§16.2).
	status, raw := desktopPost(t, env.server, "caroltoken", "/v1/desktop/runs/run-1/stop", `{"confirm":true}`)
	require.Equal(t, http.StatusForbidden, status)
	require.Contains(t, raw, "another user")
	status, raw = desktopPost(t, env.server, "caroltoken", "/v1/desktop/mandates/mandate-1/suspend", `{}`)
	require.Equal(t, http.StatusForbidden, status)
	require.Contains(t, raw, "another user")

	// Владелец и роль admin — управлять могут.
	status, _ = executionControlPost(t, env, "alicetoken", "/v1/desktop/runs/run-1/pause", `{}`)
	require.Equal(t, http.StatusCreated, status)
	env.store.addRun("run-2", "carol")
	status, _ = executionControlPost(t, env, "admintoken", "/v1/desktop/runs/run-2/pause", `{}`)
	require.Equal(t, http.StatusCreated, status)
}

func TestExecutionControlAgentCannotCancelUserIntervention(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addRun("run-a", "alice")

	_, created := executionControlPost(t, env, "alicetoken", "/v1/desktop/interventions",
		`{"intervention":{"type":"instruction","scope":{"type":"run","run_id":"run-a"},"content":"Не трогай deployment."}}`)

	// §22.8: другой пользователь не отменяет чужое вмешательство.
	status, raw := desktopPost(t, env.server, "caroltoken", "/v1/desktop/interventions/"+created.Intervention.ID+"/cancel", `{}`)
	require.Equal(t, http.StatusForbidden, status)
	require.Contains(t, raw, "another user")

	// Инициатор — может; повтор отмены идемпотентен.
	status, _ = desktopPost(t, env.server, "alicetoken", "/v1/desktop/interventions/"+created.Intervention.ID+"/cancel", `{"reason":"changed my mind"}`)
	require.Equal(t, http.StatusOK, status)
	status, raw = desktopPost(t, env.server, "alicetoken", "/v1/desktop/interventions/"+created.Intervention.ID+"/cancel", `{"reason":"changed my mind"}`)
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, raw, workspace.InterventionStatusCancelled)
}

// ---------------------------------------------------------------------------
// §2.2/§17.5 Guard диспетчера: пауза/остановка блокируют новые операции
// ---------------------------------------------------------------------------

func TestExecutionControlRunStateBlocksNewOperations(t *testing.T) {
	ctx := context.Background()
	op := UnifiedExecutionOperation{UserID: "alice", RunID: "run-1", Operation: "shell.exec"}

	// Приостановленный Run не получает новых операций — до создания запроса,
	// без участия LLM (§2.2).
	store := newExecutionControlFakeStore()
	store.controlState = "paused"
	auth, err := authorizeExecutionOperation(ctx, store, op)
	require.Error(t, err)
	require.Contains(t, err.Error(), "paused")
	require.Equal(t, workspace.MandateDeny, auth.Verdict.Outcome)

	// Fail-closed (§17.5): состояние контроля неизвестно — операция не запускается.
	store.controlState = ""
	store.controlStateErr = errors.New("database is down")
	_, err = authorizeExecutionOperation(ctx, store, op)
	require.Error(t, err)
	require.Contains(t, err.Error(), "control check failed")

	// Без контроля поведение не меняется: операция авторизуется как раньше.
	store.controlStateErr = nil
	auth, err = authorizeExecutionOperation(ctx, store, op)
	require.NoError(t, err)
	require.Equal(t, workspace.MandateAllow, auth.Verdict.Outcome)
}

// ---------------------------------------------------------------------------
// Close session (§6.3)
// ---------------------------------------------------------------------------

func TestExecutionControlCloseSession(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.sessions.open("mandate-1", "target-1")

	status, body := executionControlPost(t, env, "alicetoken", "/v1/desktop/interventions",
		`{"intervention":{"type":"close_session","scope":{"type":"session","session_id":"ses-mandate-1"}}}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, "applied", body.Application.Status)
	require.Contains(t, env.sessions.closedIDs, "ses-mandate-1/closed_by_user")

	// Уже закрытая сессия — честный отказ, не успех.
	_, body = executionControlPost(t, env, "alicetoken", "/v1/desktop/interventions",
		`{"intervention":{"type":"close_session","scope":{"type":"session","session_id":"ses-mandate-1"}}}`)
	require.Equal(t, "failed", body.Application.Status)
}

// ---------------------------------------------------------------------------
// §4.4/§22.8 Жизненный цикл Intervention в потоке событий
// ---------------------------------------------------------------------------

func TestExecutionControlInterventionLifecycleEvents(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.seedRun1()

	status, created := executionControlPost(t, env, "alicetoken", "/v1/desktop/interventions",
		`{"intervention":{"type":"instruction","scope":{"type":"run","run_id":"run-1"},"content":"Не трогай deployment."}}`)
	require.Equal(t, http.StatusCreated, status)

	// Создание и доставка — события потока, а не только access-audit.
	require.Contains(t, env.outbox.types(), "intervention.created")
	require.Contains(t, env.outbox.types(), "intervention.delivered")
	createdEv, ok := env.outbox.find("intervention.created")
	require.True(t, ok)
	require.Equal(t, created.Intervention.ID, createdEv.Data["intervention_id"])
	require.Equal(t, "instruction", createdEv.Data["intervention_type"])
	require.Equal(t, "run-1", createdEv.Context.Run)

	// §6.7/§11: подтверждение получения и применение — applied только с
	// подтверждающим evidence; цепочка acknowledged → plan_updated → applied.
	status, _ = desktopPost(t, env.server, "alicetoken",
		"/v1/desktop/interventions/"+created.Intervention.ID+"/acknowledge",
		`{"understanding":"не трогаю deploy","plan_changes":"исключаю deployment","applied":true,"applied_evidence":"run-1/evt-77"}`)
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, env.outbox.types(), "intervention.acknowledged")
	require.Contains(t, env.outbox.types(), "intervention.plan_updated")
	require.Contains(t, env.outbox.types(), "intervention.applied")

	// Отмена инициатором — intervention.cancelled (словарь §4.4).
	status, other := executionControlPost(t, env, "alicetoken", "/v1/desktop/interventions",
		`{"intervention":{"type":"instruction","scope":{"type":"run","run_id":"run-1"},"content":"Ещё одна."}}`)
	require.Equal(t, http.StatusCreated, status)
	status, _ = desktopPost(t, env.server, "alicetoken",
		"/v1/desktop/interventions/"+other.Intervention.ID+"/cancel", `{"reason":"передумал"}`)
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, env.outbox.types(), "intervention.cancelled")
	cancelledEv, ok := env.outbox.find("intervention.cancelled")
	require.True(t, ok)
	require.Equal(t, "передумал", cancelledEv.Data["reason"])
}

// ---------------------------------------------------------------------------
// §7.9 Составное управление: POST /v1/desktop/targets/{id}/pause
// ---------------------------------------------------------------------------

type executionTargetPauseBody struct {
	TargetID    string                 `json:"target_id"`
	Application executionApplication   `json:"application"`
	Results     []targetRunPauseResult `json:"results"`
}

func TestExecutionControlPauseAllTargetPerRunResults(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addUser(workspace.User{ID: "alice"})
	env.store.addTarget(workspace.ExecutionTarget{
		ID: "target-1", OwnerID: "alice", Name: "staging", Type: workspace.TargetTypeServer,
		Adapter: "ssh", NodeID: "node-1", Enabled: true,
	})
	env.store.addRun("run-1", "alice")
	env.store.addRun("run-2", "alice")
	env.store.addRun("run-3", "carol")
	env.store.addMandate(workspace.Mandate{ID: "mand-1", UserID: "alice", RunID: "run-1", TargetID: "target-1", Status: workspace.MandateStatusActive})
	env.store.addMandate(workspace.Mandate{ID: "mand-2", UserID: "alice", RunID: "run-2", TargetID: "target-1", Status: workspace.MandateStatusActive})
	env.store.addMandate(workspace.Mandate{ID: "mand-3", UserID: "carol", RunID: "run-3", TargetID: "target-1", Status: workspace.MandateStatusActive})
	env.sessions.open("mand-2", "target-1")
	// Чужой Run на общей среде виден по открытой операции среды (§7.9).
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "req-3", UserID: "carol", RunID: "run-3", MandateID: "mand-3",
		Status: desktopExecStatusRunning,
	})

	postPause := func(targetID string) executionTargetPauseBody {
		t.Helper()
		status, raw := desktopPost(t, env.server, "alicetoken", "/v1/desktop/targets/"+targetID+"/pause", `{"reason":"пауза на ночь"}`)
		require.Equal(t, http.StatusOK, status, raw)
		var decoded executionTargetPauseBody
		require.NoError(t, json.Unmarshal([]byte(raw), &decoded), raw)
		return decoded
	}

	// §7.9: подтверждение не требуется (действие не деструктивно),
	// результат — по каждому Run (§22.5).
	first := postPause("target-1")
	require.Equal(t, "target-1", first.TargetID)
	require.Len(t, first.Results, 3)
	byRun := map[string]targetRunPauseResult{}
	for _, result := range first.Results {
		byRun[result.RunID] = result
	}
	require.Equal(t, "applied", byRun["run-1"].Status)
	require.NotEmpty(t, byRun["run-1"].InterventionID)
	require.Equal(t, "applied", byRun["run-2"].Status)
	// Чужой Run на общей среде — явный отказ, не молчаливый пропуск (§2.3/§16.2).
	require.Equal(t, "failed", byRun["run-3"].Status)
	require.Contains(t, strings.Join(byRun["run-3"].Errors, " "), "another user")
	require.Equal(t, "partial", first.Application.Status)

	// §7.9: per-action результат в details.actions.
	actions, ok := first.Application.Details["actions"].([]any)
	require.True(t, ok)
	require.Len(t, actions, 3)
	affected, ok := first.Application.Details["affected_runs"].([]any)
	require.True(t, ok)
	require.Len(t, affected, 3)

	// Пауза доставлена тем же сигналом kernel.pause (§7.1), что и
	// POST /v1/desktop/runs/{id}/pause — только своим Run.
	require.Equal(t, []string{kernelagent.PauseSignal, kernelagent.PauseSignal}, env.signal.names())

	// Повтор идемпотентен (§15.5): pause не применяется второй раз.
	second := postPause("target-1")
	byRun = map[string]targetRunPauseResult{}
	for _, result := range second.Results {
		byRun[result.RunID] = result
	}
	require.Equal(t, executionApplicationIdempotent, byRun["run-1"].Status)
	require.Equal(t, executionApplicationIdempotent, byRun["run-2"].Status)
	require.Len(t, env.signal.names(), 2, "повтор не шлёт второй сигнал")

	// Нечего приостанавливать — идемпотентный no-op, а не ложное «применено».
	env.store.addTarget(workspace.ExecutionTarget{
		ID: "target-2", OwnerID: "alice", Name: "empty", Type: workspace.TargetTypeServer, Enabled: true,
	})
	empty := postPause("target-2")
	require.Empty(t, empty.Results)
	require.Equal(t, executionApplicationIdempotent, empty.Application.Status)
}

// ---------------------------------------------------------------------------
// §5.3/§14.2 Карточка состояния операции: GET /v1/desktop/operations/{id}
// ---------------------------------------------------------------------------

// executionControlOperationEvent — строка журнала события operation.*.
func executionControlOperationEvent(eventType, operationID, runID string, at time.Time, data map[string]any) observation.Event {
	payload := map[string]any{
		"operation_id":           operationID,
		"severity":               "info",
		"observation_method":     "dispatcher",
		"observation_confidence": "confirmed",
		"operation":              "shell.exec",
		"user_id":                "alice",
	}
	for key, value := range data {
		payload[key] = value
	}
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    "obs/" + eventType + "/" + operationID + "/" + at.Format(time.RFC3339Nano),
		OccurredAt: at,
		ReceivedAt: at,
		Source:     observation.Source{ID: "execution_dispatcher", Integration: "execution_dispatcher", Version: "1"},
		Context:    observation.Context{Run: runID, Actor: observation.Actor{ID: "agent-1", Type: "agent"}},
		Type:       eventType,
		Data:       payload,
	}
}

func TestExecutionControlOperationCard(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addMandate(workspace.Mandate{
		ID: "mand-1", UserID: "alice", RunID: "run-1", TargetID: "target-1", WorkspaceID: "ws-1",
		Status: workspace.MandateStatusActive,
	})
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "req-1", OperationID: "op-1", UserID: "alice", RunID: "run-1",
		MandateID: "mand-1", SessionID: "ses-1", ToolID: "shell.exec",
		Status: desktopExecStatusRunning, CreatedAt: time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC),
		AuthorizedAt: time.Date(2026, 12, 17, 8, 0, 1, 0, time.UTC),
	})

	card := func(token string) (int, executionOperationCard) {
		t.Helper()
		status, raw := desktopGet(t, env.server, token, "/v1/desktop/operations/op-1")
		var decoded struct {
			Operation executionOperationCard `json:"operation"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &decoded), raw)
		return status, decoded.Operation
	}

	// Без событий состояние деривативно из tool request (§14.2).
	status, operation := card("alicetoken")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "op-1", operation.OperationID)
	require.Equal(t, "shell.exec", operation.Name)
	require.Equal(t, "running", operation.Status)
	require.Equal(t, desktopExecStatusRunning, operation.RawStatus)
	require.Equal(t, "run-1", operation.RunID)
	require.Equal(t, "ses-1", operation.SessionID)
	require.Equal(t, "mand-1", operation.MandateID)
	require.Equal(t, "target-1", operation.TargetID)
	require.Equal(t, "ws-1", operation.WorkspaceID)
	require.NotNil(t, operation.CreatedAt)
	require.NotNil(t, operation.AuthorizedAt)

	// События потока приоритетнее (§4): завершение — completed (§14.2).
	env.store.addEvent(executionControlOperationEvent("operation.started", "op-1", "run-1",
		time.Date(2026, 12, 17, 8, 1, 0, 0, time.UTC), nil))
	env.store.addEvent(executionControlOperationEvent("operation.completed", "op-1", "run-1",
		time.Date(2026, 12, 17, 8, 2, 0, 0, time.UTC), nil))
	_, operation = card("alicetoken")
	require.Equal(t, "completed", operation.Status)

	// Отказ политики — failed с причиной (§4.5: denied ≠ факт действия).
	env.store.addEvent(executionControlOperationEvent("operation.denied", "op-1", "run-1",
		time.Date(2026, 12, 17, 8, 3, 0, 0, time.UTC), map[string]any{"reason": "write is not allowed"}))
	_, operation = card("alicetoken")
	require.Equal(t, "failed", operation.Status)
	require.Equal(t, "write is not allowed", operation.Error)

	// §2.3: чужая операция не отдаётся; неизвестная — честный 404 (§2.5).
	status, raw := desktopGet(t, env.server, "caroltoken", "/v1/desktop/operations/op-1")
	require.Equal(t, http.StatusForbidden, status)
	require.Contains(t, raw, "another user")
	status, _ = desktopGet(t, env.server, "alicetoken", "/v1/desktop/operations/op-none")
	require.Equal(t, http.StatusNotFound, status)
}

// ---------------------------------------------------------------------------
// §5.1–5.5 Гранулярные permissions: просмотр vs управление, право по типу
// ---------------------------------------------------------------------------

func TestExecutionControlGranularPermissions(t *testing.T) {
	// Права выдаются явно поверх роли reader (§5.2): отправка инструкций без
	// права паузы, пауза без права остановки, экстренная остановка отдельно.
	tokens := strings.Join([]string{
		"aliceinst:alice:reader:*:Send Instruction",
		"alicepause:alice:reader:*:Pause Run",
		"aliceestop:alice:reader:*:Emergency Stop Target",
		"readertoken:reader:reader:*",
	}, "\n")
	env := newExecutionControlEnvWithTokens(t, tokens)
	env.seedRun1()
	env.store.addTarget(workspace.ExecutionTarget{
		ID: "target-1", OwnerID: "alice", Name: "Машина", Enabled: true,
	})
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "op-1", UserID: "alice", RunID: "run-1", ToolID: "shell",
		Status: desktopExecStatusRunning,
	})

	// Send Instruction: инструкция создаётся.
	status, body := executionControlPost(t, env, "aliceinst", "/v1/desktop/interventions",
		`{"type":"instruction","scope":{"type":"run","run_id":"run-1"},"content":"уточни план"}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, workspace.InterventionTypeInstruction, body.Intervention.Type)
	instructionID := body.Intervention.ID

	// ...а пауза/остановка тому же пользователю запрещены (§5.5: прямой
	// HTTP-запрос с недостаточными правами отклоняется).
	status, raw := desktopPost(t, env.server, "aliceinst", "/v1/desktop/runs/run-1/pause", `{"reason":"wait"}`)
	require.Equal(t, http.StatusForbidden, status, raw)
	require.Contains(t, raw, "Pause Run")
	status, _ = desktopPost(t, env.server, "aliceinst", "/v1/desktop/interventions",
		`{"type":"pause_run","scope":{"type":"run","run_id":"run-1"}}`)
	require.Equal(t, http.StatusForbidden, status, "право проверяется по типу вмешательства")
	status, _ = desktopPost(t, env.server, "aliceinst", "/v1/desktop/operations/op-1/stop", `{"reason":"x"}`)
	require.Equal(t, http.StatusForbidden, status, "Stop Operation — отдельное право")

	// Pause Run: пауза разрешена, Stop Run — нет.
	status, body = executionControlPost(t, env, "alicepause", "/v1/desktop/runs/run-1/pause", `{"reason":"wait"}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, workspace.InterventionTypePauseRun, body.Intervention.Type)
	status, raw = desktopPost(t, env.server, "alicepause", "/v1/desktop/runs/run-1/stop", `{"reason":"enough","confirm":true}`)
	require.Equal(t, http.StatusForbidden, status, raw)
	require.Contains(t, raw, "Stop Run")

	// Emergency Stop Target — только с отдельным правом.
	status, _ = desktopPost(t, env.server, "alicepause", "/v1/desktop/targets/target-1/emergency-stop",
		`{"reason":"x","confirm":true}`)
	require.Equal(t, http.StatusForbidden, status)
	status, body = executionControlPost(t, env, "aliceestop", "/v1/desktop/targets/target-1/emergency-stop",
		`{"reason":"x","confirm":true}`)
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, workspace.InterventionTypeEmergencyStopTarget, body.Intervention.Type)
	estopID := body.Intervention.ID

	// Отмена вмешательства требует права его типа: инструкцию не отменит
	// обладатель Pause Run.
	status, _ = desktopPost(t, env.server, "alicepause", "/v1/desktop/interventions/"+instructionID+"/cancel", `{"reason":"передумал"}`)
	require.Equal(t, http.StatusForbidden, status, "отмена инструкции — право Send Instruction")
	status, body = executionControlPost(t, env, "aliceinst", "/v1/desktop/interventions/"+instructionID+"/cancel", `{"reason":"передумал"}`)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, workspace.InterventionStatusCancelled, body.Intervention.Status)
	// Экстренную остановку не отменит обладатель Send Instruction.
	status, _ = desktopPost(t, env.server, "aliceinst", "/v1/desktop/interventions/"+estopID+"/cancel", `{"reason":"передумал"}`)
	require.Equal(t, http.StatusForbidden, status, "отмена emergency_stop — право Emergency Stop Target")

	// Просмотр: View Run/View Target входят во все роли — список вмешательств
	// и сессии доступны reader'у без управленческих прав (просмотр ≠ управление).
	status, raw = desktopGet(t, env.server, "readertoken", "/v1/desktop/interventions")
	require.Equal(t, http.StatusOK, status, raw)
	status, raw = desktopGet(t, env.server, "readertoken", "/v1/desktop/sessions")
	require.Equal(t, http.StatusOK, status, raw)
}
