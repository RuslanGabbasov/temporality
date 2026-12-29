package main

// Тесты Alert Engine и Watch Service (docs/execution-control-plane.md §12,
// §13, §14.4): правила и их RuleID/Basis/Severity, корреляция §12.5, потеря
// наблюдаемости (§8.6), дедупликация и пороги уведомлений (§13.4), реакции
// (§12.6 с подтверждением §16.3), HTTP-контракт и self-scope подписок.
// Фейки — в этом файле: execAlertFakeStore поверх executionControlFakeStore.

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
	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// execAlertTestNow — фиксированное время движка (deps.Now).
var execAlertTestNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

// ---------------------------------------------------------------------------
// Фейки
// ---------------------------------------------------------------------------

// execAlertFakeStore — in-memory реализация execAlertStore: поверх
// executionControlFakeStore (мандаты/операции/раны/Intervention) плюс алерты,
// подписки, журнал событий и read-state уведомлений.
type execAlertFakeStore struct {
	*executionControlFakeStore
	alerts   map[string]*workspace.Alert
	watches  map[string]*workspace.Watch
	events   []observation.Event
	settings map[string]workspace.NotificationSettings
	readKeys map[string]bool
}

func newExecAlertFakeStore() *execAlertFakeStore {
	return &execAlertFakeStore{
		executionControlFakeStore: newExecutionControlFakeStore(),
		alerts:                    map[string]*workspace.Alert{},
		watches:                   map[string]*workspace.Watch{},
		settings:                  map[string]workspace.NotificationSettings{},
		readKeys:                  map[string]bool{},
	}
}

var _ execAlertStore = (*execAlertFakeStore)(nil)
var _ execAlertNotifyState = (*execAlertFakeStore)(nil)

func (s *execAlertFakeStore) UpsertAlert(_ context.Context, a *workspace.Alert) (workspace.Alert, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a == nil {
		return workspace.Alert{}, false, workspace.ErrNotFound
	}
	if a.Status == "" {
		a.Status = workspace.AlertStatusOpen
	}
	if a.Occurrences <= 0 {
		a.Occurrences = 1
	}
	if a.EvidenceRefs == nil {
		a.EvidenceRefs = []string{}
	}
	if err := workspace.ValidateAlert(*a); err != nil {
		return workspace.Alert{}, false, err
	}
	now := time.Now().UTC()
	if a.FirstSeenAt.IsZero() {
		a.FirstSeenAt = now
	}
	if a.LastSeenAt.IsZero() {
		a.LastSeenAt = a.FirstSeenAt
	}
	a.CreatedAt, a.UpdatedAt = now, now
	for _, existing := range s.alerts {
		active := existing.Status == workspace.AlertStatusOpen || existing.Status == workspace.AlertStatusAcknowledged
		if active && existing.DedupKey == a.DedupKey {
			clone := *existing
			clone.Occurrences += a.Occurrences
			clone.LastSeenAt = a.LastSeenAt
			clone.UpdatedAt = now
			clone.EvidenceRefs = append(append([]string{}, clone.EvidenceRefs...), a.EvidenceRefs...)
			s.alerts[clone.ID] = &clone
			return clone, false, nil
		}
	}
	clone := *a
	s.alerts[clone.ID] = &clone
	return clone, true, nil
}

func (s *execAlertFakeStore) GetAlert(_ context.Context, id string) (workspace.Alert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.alerts[id]
	if !ok {
		return workspace.Alert{}, workspace.ErrNotFound
	}
	return *a, nil
}

func (s *execAlertFakeStore) ListAlerts(_ context.Context, f workspace.AlertFilter) ([]workspace.Alert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := []workspace.Alert{}
	for _, a := range s.alerts {
		if f.Status != "" && a.Status != f.Status {
			continue
		}
		if f.Severity != "" && a.Severity != f.Severity {
			continue
		}
		if f.RunID != "" && a.RunID != f.RunID {
			continue
		}
		if f.TargetID != "" && a.TargetID != f.TargetID {
			continue
		}
		if f.MandateID != "" && a.MandateID != f.MandateID {
			continue
		}
		out = append(out, *a)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *execAlertFakeStore) TransitionAlert(_ context.Context, id, to string, at time.Time) (workspace.Alert, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.alerts[id]
	if !ok {
		return workspace.Alert{}, false, workspace.ErrNotFound
	}
	if a.Status == to {
		return *a, false, nil
	}
	if !workspace.AlertTransitionAllowed(a.Status, to) {
		return workspace.Alert{}, false, workspace.ErrNotFound
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	a.Status = to
	a.UpdatedAt = at
	if (to == workspace.AlertStatusResolved || to == workspace.AlertStatusExpired) && a.ResolvedAt == nil {
		closed := at
		a.ResolvedAt = &closed
	}
	return *a, true, nil
}

func (s *execAlertFakeStore) CloseAlertsByRun(_ context.Context, runID string, at time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	closed := 0
	for _, a := range s.alerts {
		if a.RunID != runID || (a.Status != workspace.AlertStatusOpen && a.Status != workspace.AlertStatusAcknowledged) {
			continue
		}
		a.Status = workspace.AlertStatusResolved
		closedAt := at
		a.ResolvedAt = &closedAt
		closed++
	}
	return closed, nil
}

func (s *execAlertFakeStore) ListActiveRuns(_ context.Context, _ int) ([]workspace.Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.Run{}
	for _, r := range s.runs {
		if r.Status == "started" || r.Status == "running" {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (s *execAlertFakeStore) CreateWatch(_ context.Context, w *workspace.Watch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.MinSeverity == "" {
		w.MinSeverity = workspace.AlertSeverityInformational
	}
	if len(w.Channels) == 0 {
		w.Channels = []string{workspace.WatchChannelInApp}
	}
	if w.Aggregation == "" {
		w.Aggregation = workspace.WatchAggregationImmediate
	}
	if err := workspace.ValidateWatch(*w); err != nil {
		return err
	}
	now := time.Now().UTC()
	w.CreatedAt, w.UpdatedAt = now, now
	clone := *w
	s.watches[clone.ID] = &clone
	return nil
}

func (s *execAlertFakeStore) GetWatch(_ context.Context, ownerID, id string) (workspace.Watch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.watches[id]
	if !ok || w.OwnerID != ownerID {
		return workspace.Watch{}, workspace.ErrNotFound
	}
	return *w, nil
}

func (s *execAlertFakeStore) ListWatches(_ context.Context, ownerID string) ([]workspace.Watch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.Watch{}
	for _, w := range s.watches {
		if w.OwnerID == ownerID {
			out = append(out, *w)
		}
	}
	return out, nil
}

func (s *execAlertFakeStore) ListEnabledWatches(_ context.Context, at time.Time) ([]workspace.Watch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.Watch{}
	for _, w := range s.watches {
		if !w.Enabled {
			continue
		}
		if w.ExpiresAt != nil && !w.ExpiresAt.After(at) {
			continue
		}
		out = append(out, *w)
	}
	return out, nil
}

func (s *execAlertFakeStore) UpdateWatch(_ context.Context, ownerID string, w workspace.Watch) (workspace.Watch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.watches[w.ID]
	if !ok || current.OwnerID != ownerID {
		return workspace.Watch{}, workspace.ErrNotFound
	}
	if w.MinSeverity == "" {
		w.MinSeverity = workspace.AlertSeverityInformational
	}
	if len(w.Channels) == 0 {
		w.Channels = []string{workspace.WatchChannelInApp}
	}
	if w.Aggregation == "" {
		w.Aggregation = workspace.WatchAggregationImmediate
	}
	w.OwnerID = ownerID
	w.CreatedAt = current.CreatedAt
	w.UpdatedAt = time.Now().UTC()
	if err := workspace.ValidateWatch(w); err != nil {
		return workspace.Watch{}, err
	}
	clone := w
	s.watches[clone.ID] = &clone
	return clone, nil
}

func (s *execAlertFakeStore) DeleteWatch(_ context.Context, ownerID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.watches[id]
	if !ok || w.OwnerID != ownerID {
		return workspace.ErrNotFound
	}
	delete(s.watches, id)
	return nil
}

// ListDesktopEvents — чтение журнала с кортеж-курсором (семантика
// workspace.Store.ListDesktopEvents).
func (s *execAlertFakeStore) ListDesktopEvents(_ context.Context, after [4]string, types []string, limit int) ([]observation.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 100
	}
	out := []observation.Event{}
	for _, ev := range s.events {
		tuple := execAlertTestTuple(ev)
		if after != [4]string{} && !execAlertTupleAfter(tuple, after) {
			continue
		}
		if len(types) > 0 {
			matched := false
			for _, typ := range types {
				if ev.Type == typ {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, ev)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func execAlertTestTuple(ev observation.Event) [4]string {
	received := ev.ReceivedAt
	if received.IsZero() {
		received = ev.OccurredAt
	}
	return [4]string{
		ev.OccurredAt.UTC().Format(time.RFC3339Nano),
		received.UTC().Format(time.RFC3339Nano),
		ev.Source.ID,
		ev.EventID,
	}
}

// DesktopEventTail — последнее событие журнала фейка по кортежу.
func (s *execAlertFakeStore) DesktopEventTail(context.Context) (observation.Event, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best observation.Event
	var bestTuple [4]string
	for i, ev := range s.events {
		tuple := execAlertTestTuple(ev)
		if i == 0 || execAlertTupleAfter(tuple, bestTuple) {
			best, bestTuple = ev, tuple
		}
	}
	if len(s.events) == 0 {
		return observation.Event{}, false, nil
	}
	return best, true, nil
}

func execAlertTupleAfter(tuple, after [4]string) bool {
	for i := range tuple {
		if tuple[i] != after[i] {
			return tuple[i] > after[i]
		}
	}
	return false
}

func (s *execAlertFakeStore) GetNotificationSettings(_ context.Context, userID string) (workspace.NotificationSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings, ok := s.settings[userID]
	if !ok {
		return workspace.NotificationSettings{UserID: userID, PerOrigin: map[string]bool{}}, nil
	}
	return settings, nil
}

func (s *execAlertFakeStore) MarkNotificationsRead(_ context.Context, userID string, keys []string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range keys {
		s.readKeys[userID+"|"+key] = true
	}
	return nil
}

// execAlertNotifyCapture — захват доставленных уведомлений (deps.Notify).
type execAlertNotifyCapture struct {
	mu    sync.Mutex
	items []ExecAlertNotification
}

func (c *execAlertNotifyCapture) deliver(_ context.Context, n ExecAlertNotification) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = append(c.items, n)
	return nil
}

func (c *execAlertNotifyCapture) forAlert(alertID string) []ExecAlertNotification {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []ExecAlertNotification{}
	for _, n := range c.items {
		if n.AlertID == alertID {
			out = append(out, n)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Harness
// ---------------------------------------------------------------------------

type execAlertEnv struct {
	server *desktopTestServer
	store  *execAlertFakeStore
	signal *executionControlFakeSignal
	outbox *desktopTestOutbox
	notify *execAlertNotifyCapture
	deps   AlertEngineDeps
}

func newExecAlertEnv(t *testing.T) *execAlertEnv {
	t.Helper()
	return newExecAlertEnvWithTokens(t, executionControlTestTokens)
}

// newExecAlertEnvWithTokens — тот же контур с произвольным набором токенов
// (тесты гранулярных permissions §5 и свойств Watch §12).
func newExecAlertEnvWithTokens(t *testing.T, tokens string) *execAlertEnv {
	t.Helper()
	store := newExecAlertFakeStore()
	signal := &executionControlFakeSignal{}
	outbox := &desktopTestOutbox{}
	notify := &execAlertNotifyCapture{}
	gate, err := controlplane.NewGate(tokens)
	require.NoError(t, err)
	deps := AlertEngineDeps{
		Gate: gate, Store: store, Journal: outbox, Signal: signal,
		Notify: notify.deliver,
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return execAlertTestNow },
	}
	mux := http.NewServeMux()
	RegisterExecutionAlertRoutes(mux, deps)
	server := &desktopTestServer{Server: httptest.NewServer(gate.Authenticate(mux)), outbox: outbox}
	t.Cleanup(server.Close)
	return &execAlertEnv{
		server: server, store: store, signal: signal,
		outbox: outbox, notify: notify, deps: deps,
	}
}

func (env *execAlertEnv) engine() *execAlertEngine { return newExecAlertEngine(env.deps) }

// TestExecAlertEngineFreshStartDoesNotReplayHistory — рестарт ядра не повторяет
// журнал: якорение в хвост при старте run(). Иначе каждое историческое
// run.completed снова поднимало milestone-алерт (дедуп-ключ давно свободен):
// на стенде так нанародилось ~79k дубликатов «Run completed».
func TestExecAlertEngineFreshStartDoesNotReplayHistory(t *testing.T) {
	env := newExecAlertEnv(t)
	// История Journal до старта: завершённый ран и отказ операции — по ним
	// правила подняли бы алерты при повторе.
	env.seedEvent(t, execstream.RunEvent(execstream.TypeRunCompleted, execAlertTestNow.Add(-time.Hour), "run-history",
		execstream.Actor{Type: "agent", ID: "agent-1"}, nil))
	env.seedEvent(t, execstream.OperationDenied(execAlertTestNow.Add(-time.Minute), execstream.OperationContext{
		OperationID: "op-hist", RunID: "run-history", TargetID: "target-1",
		Actor: execstream.Actor{Type: "agent", ID: "agent-1"}, User: "alice",
	}, "policy denied shell exec", nil))

	ctx, cancel := context.WithCancel(context.Background())
	deps := env.deps
	deps.Interval = 10 * time.Millisecond
	go StartExecutionAlertEngine(ctx, deps)
	time.Sleep(50 * time.Millisecond) // старт и первый тик поверх якорённого курсора

	// Новое событие уже после старта движка — правило обязано сработать.
	env.seedEvent(t, execstream.OperationDenied(execAlertTestNow, execstream.OperationContext{
		OperationID: "op-live", RunID: "run-live", TargetID: "target-1",
		Actor: execstream.Actor{Type: "agent", ID: "agent-1"}, User: "alice",
	}, "policy denied shell exec", nil))
	require.Eventually(t, func() bool {
		for _, alert := range env.alerts(t) {
			if alert.RunID == "run-live" {
				return true
			}
		}
		return false
	}, 2*time.Second, 10*time.Millisecond, "живое событие после старта должно обработаться")

	for _, alert := range env.alerts(t) {
		require.Equal(t, "run-live", alert.RunID, "исторические события не должны поднимать алерты при рестарте")
	}
	cancel()
}

// seedRun — активный ран с владельцем и базовой линией наблюдения.
func (env *execAlertEnv) seedRun(id, owner, status string, updatedAt time.Time) {
	env.store.mu.Lock()
	defer env.store.mu.Unlock()
	run := workspace.Run{
		ID: id, RunID: id, ProjectID: "proj", Status: status,
		CreatedAt: updatedAt.Add(-time.Hour), UpdatedAt: updatedAt,
	}
	env.store.runs[id] = &run
	env.store.runOwners[id] = owner
}

// seedEvent публикует событие в фейк-журнал (проекция temporality.event/1).
func (env *execAlertEnv) seedEvent(t *testing.T, ev execstream.ExecutionEvent) {
	t.Helper()
	observed, err := ev.ToObservation(ev.Timestamp)
	require.NoError(t, err)
	env.store.mu.Lock()
	defer env.store.mu.Unlock()
	env.store.events = append(env.store.events, observed)
}

// execAlertTestEvent — событие журнала для правил без конструктора.
func execAlertTestEvent(id, eventType string, at time.Time, corr execstream.Correlation, payload map[string]any) execstream.ExecutionEvent {
	return execstream.ExecutionEvent{
		EventID: id, EventType: eventType, Timestamp: at.UTC(),
		Source:      execstream.Source{Component: "test", Adapter: "test"},
		Correlation: corr,
		Actor:       execstream.Actor{Type: "agent", ID: "agent-1"},
		Payload:     payload,
		Severity:    execstream.SeverityInfo,
		Observation: execstream.Observation{
			Method: execstream.MethodAdapter, Confidence: execstream.ConfidenceReported,
		},
	}
}

// alerts — все алерты фейка (для проверок).
func (env *execAlertEnv) alerts(t *testing.T) []workspace.Alert {
	t.Helper()
	items, err := env.store.ListAlerts(context.Background(), workspace.AlertFilter{Limit: 200})
	require.NoError(t, err)
	return items
}

// ---------------------------------------------------------------------------
// §14.4 Уровень внимания
// ---------------------------------------------------------------------------

func TestExecAlertAttentionLevelFor(t *testing.T) {
	// §14.4: пустой список == normal; unknown определяет вызывающая сторона.
	require.Equal(t, AttentionLevelNormal, AttentionLevelFor(nil))
	require.Equal(t, AttentionLevelUnknown, AttentionLevelUnknown)
	require.Equal(t, AttentionLevelNormal, AttentionLevelFor([]workspace.Alert{
		{Severity: workspace.AlertSeverityInformational, Status: workspace.AlertStatusOpen},
	}))
	require.Equal(t, AttentionLevelAttention, AttentionLevelFor([]workspace.Alert{
		{Severity: workspace.AlertSeverityInformational, Status: workspace.AlertStatusOpen},
		{Severity: workspace.AlertSeverityAttention, Status: workspace.AlertStatusAcknowledged},
	}))
	require.Equal(t, AttentionLevelCritical, AttentionLevelFor([]workspace.Alert{
		{Severity: workspace.AlertSeverityAttention, Status: workspace.AlertStatusOpen},
		{Severity: workspace.AlertSeverityCritical, Status: workspace.AlertStatusOpen},
	}))
	// Закрытые алерты уровень не поднимают.
	require.Equal(t, AttentionLevelNormal, AttentionLevelFor([]workspace.Alert{
		{Severity: workspace.AlertSeverityCritical, Status: workspace.AlertStatusResolved},
		{Severity: workspace.AlertSeverityAttention, Status: workspace.AlertStatusExpired},
	}))
}

// ---------------------------------------------------------------------------
// §12.2–12.5 Правила
// ---------------------------------------------------------------------------

func TestExecAlertEngineDeniedOperationIsCriticalPolicyViolation(t *testing.T) {
	env := newExecAlertEnv(t)
	engine := env.engine()
	env.seedEvent(t, execstream.OperationDenied(execAlertTestNow.Add(-2*time.Minute), execstream.OperationContext{
		OperationID: "op-1", RunID: "run-1", TargetID: "target-1", MandateID: "mandate-1",
		Actor: execstream.Actor{Type: "agent", ID: "agent-1"}, User: "alice",
	}, "policy denied shell exec", nil))
	engine.tick(context.Background())

	items := env.alerts(t)
	require.Len(t, items, 1)
	alert := items[0]
	require.Equal(t, execAlertRuleOperationDenied, alert.RuleID)
	require.Equal(t, workspace.AlertSeverityCritical, alert.Severity)
	require.Equal(t, workspace.AlertBasisPolicyViolation, alert.Basis)
	require.Equal(t, "run-1", alert.RunID)
	require.Equal(t, "target-1", alert.TargetID)
	require.NotEmpty(t, alert.EvidenceRefs, "подтверждающие события обязательны (§12.4)")
	require.Equal(t, workspace.AlertStatusOpen, alert.Status)

	// Карточка: policy_violation — подтверждённое нарушение.
	require.True(t, execAlertCardFrom(alert).Confirmed)

	// Событие alert.created попадает в журнал (§4.4).
	require.Contains(t, env.outbox.types(), execstream.TypeAlertCreated)

	// Повтор того же события — дедуп: второй алерт не создаётся (§12.1).
	env.seedEvent(t, execstream.OperationDenied(execAlertTestNow, execstream.OperationContext{
		OperationID: "op-1", RunID: "run-1", TargetID: "target-1", MandateID: "mandate-1",
		Actor: execstream.Actor{Type: "agent", ID: "agent-1"}, User: "alice",
	}, "policy denied shell exec", nil))
	engine.tick(context.Background())
	items = env.alerts(t)
	require.Len(t, items, 1)
	require.Equal(t, 2, items[0].Occurrences, "повтор события увеличивает счётчик, а не создаёт второй алерт")
}

func TestExecAlertEngineFailedWithDeniedCharacter(t *testing.T) {
	env := newExecAlertEnv(t)
	engine := env.engine()
	env.seedEvent(t, execAlertTestEvent("ev-fail-1", execstream.TypeOperationFailed,
		execAlertTestNow.Add(-time.Minute),
		execstream.Correlation{RunID: "run-1", OperationID: "op-2"},
		map[string]any{"reason": "access to /etc/shadow is FORBIDDEN by policy"}))
	engine.tick(context.Background())
	items := env.alerts(t)
	require.Len(t, items, 1, "denied-характер даёт policy-алерт; счётчик ошибок без алерта")
	var denied, failures *workspace.Alert
	for i := range items {
		switch items[i].RuleID {
		case execAlertRuleOperationDenied:
			denied = &items[i]
		case execAlertRuleRepeatedFailures:
			failures = &items[i]
		}
	}
	require.NotNil(t, denied)
	require.Equal(t, workspace.AlertSeverityCritical, denied.Severity)
	require.Nil(t, failures, "одиночная ошибка не даёт repeated_failures")

	// Обычная ошибка без denied-харакtera — только счётчик ошибок.
	env.seedEvent(t, execAlertTestEvent("ev-fail-2", execstream.TypeOperationFailed,
		execAlertTestNow, execstream.Correlation{RunID: "run-1", OperationID: "op-3"},
		map[string]any{"reason": "exit code 1"}))
	engine.tick(context.Background())
	for _, alert := range env.alerts(t) {
		if alert.RuleID == execAlertRuleRepeatedFailures {
			t.Fatal("одиночная ошибка не должна порождать repeated_failures")
		}
	}
}

func TestExecAlertEngineRepeatedFailuresThreshold(t *testing.T) {
	env := newExecAlertEnv(t)
	engine := env.engine()
	for i := 0; i < 3; i++ {
		env.seedEvent(t, execAlertTestEvent("ev-rf-"+string(rune('a'+i)), execstream.TypeOperationFailed,
			execAlertTestNow.Add(time.Duration(i)*time.Minute),
			execstream.Correlation{RunID: "run-1", OperationID: "op-" + string(rune('1'+i))},
			map[string]any{"reason": "exit code 1"}))
	}
	engine.tick(context.Background())
	var failures *workspace.Alert
	for _, alert := range env.alerts(t) {
		if alert.RuleID == execAlertRuleRepeatedFailures {
			found := alert
			failures = &found
		}
	}
	require.NotNil(t, failures, "N ошибок за окно → attention (§12.2)")
	require.Equal(t, workspace.AlertSeverityAttention, failures.Severity)
	require.Equal(t, workspace.AlertBasisConfirmed, failures.Basis)
	require.Len(t, failures.EvidenceRefs, 3, "каждая ошибка — подтверждающее событие")
}

func TestExecAlertEngineCorrelationChain(t *testing.T) {
	env := newExecAlertEnv(t)
	engine := env.engine()
	corr := execstream.Correlation{RunID: "run-1", TargetID: "target-1", MandateID: "mandate-1"}
	// §12.5: конфигурация → секрет → сеть → туннель; сеть — наблюдаемый факт
	// (network.connection_observed), а не запрос/решение политики.
	env.seedEvent(t, execAlertTestEvent("ev-chain-1", execstream.TypeFileRead,
		execAlertTestNow.Add(-20*time.Minute), corr, map[string]any{"path": "/app/config.yaml"}))
	env.seedEvent(t, execAlertTestEvent("ev-chain-2", execstream.TypeFileAccessDenied,
		execAlertTestNow.Add(-15*time.Minute), corr, map[string]any{"path": "/home/user/.ssh/id_rsa"}))
	env.seedEvent(t, execAlertTestEvent("ev-chain-3", execstream.TypeNetworkConnectionObserved,
		execAlertTestNow.Add(-10*time.Minute), corr, map[string]any{"host": "203.0.113.7"}))
	env.seedEvent(t, execAlertTestEvent("ev-chain-4", execstream.TypeNetworkForwardCreated,
		execAlertTestNow.Add(-5*time.Minute), corr, map[string]any{"port": 8080}))
	engine.tick(context.Background())

	var chain *workspace.Alert
	for _, alert := range env.alerts(t) {
		if alert.RuleID == execAlertRuleCorrelationChain {
			found := alert
			chain = &found
		}
	}
	require.NotNil(t, chain, "последовательность §12.5 формирует алерт")
	require.Equal(t, workspace.AlertSeverityAttention, chain.Severity)
	require.Equal(t, workspace.AlertBasisAnalyzerFinding, chain.Basis, "корреляция — analyzer_finding, не подтверждённое нарушение")
	require.False(t, execAlertCardFrom(*chain).Confirmed, "§12.4: вывод анализатора не показывается подтверждённым")
	require.ElementsMatch(t, []string{"ev-chain-1", "ev-chain-2", "ev-chain-3", "ev-chain-4"}, chain.EvidenceRefs)

	// Повтор той же цепочки — дедуп: второй алерт не создаётся, счётчик растёт
	// (§12.1 «пороги и дедуп — без спама»).
	for i, eventType := range []string{execstream.TypeFileRead, execstream.TypeFileAccessDenied,
		execstream.TypeNetworkConnectionObserved, execstream.TypeNetworkForwardCreated} {
		path := ""
		switch i {
		case 0:
			path = "/app/config.yaml"
		case 1:
			path = "/home/user/.ssh/id_rsa"
		}
		payload := map[string]any{}
		if path != "" {
			payload["path"] = path
		}
		env.seedEvent(t, execAlertTestEvent("ev-chain-rep-"+string(rune('a'+i)), eventType,
			execAlertTestNow.Add(time.Duration(i)*time.Minute), corr, payload))
	}
	engine.tick(context.Background())
	chains := 0
	for _, alert := range env.alerts(t) {
		if alert.RuleID == execAlertRuleCorrelationChain {
			chains++
			require.Equal(t, 2, alert.Occurrences)
		}
	}
	require.Equal(t, 1, chains, "повторная цепочка попадает в тот же алерт (дедуп без спама)")

	// Неполная цепочка (без туннеля) — без алерта.
	engine2 := newExecAlertEnv(t)
	engine2b := engine2.engine()
	corr2 := execstream.Correlation{RunID: "run-2"}
	engine2.seedEvent(t, execAlertTestEvent("ev-x-1", execstream.TypeFileRead,
		execAlertTestNow.Add(-10*time.Minute), corr2, map[string]any{"path": "/app/config.yaml"}))
	engine2.seedEvent(t, execAlertTestEvent("ev-x-2", execstream.TypeNetworkConnectionObserved,
		execAlertTestNow.Add(-5*time.Minute), corr2, map[string]any{"host": "10.0.0.1"}))
	engine2b.tick(context.Background())
	for _, alert := range engine2.alerts(t) {
		require.NotEqual(t, execAlertRuleCorrelationChain, alert.RuleID)
	}
}

func TestExecAlertEngineCorrelationChainOrderAndThresholds(t *testing.T) {
	// §12.5: последовательность строго по порядку, окно от первой стадии,
	// сетевой запрос без наблюдаемого обращения цепочкой не считается.
	t.Run("out of order facts are not a chain", func(t *testing.T) {
		env := newExecAlertEnv(t)
		engine := env.engine()
		corr := execstream.Correlation{RunID: "run-1"}
		env.seedEvent(t, execAlertTestEvent("ev-ooo-4", execstream.TypeNetworkForwardCreated,
			execAlertTestNow.Add(-30*time.Minute), corr, map[string]any{"port": 22}))
		env.seedEvent(t, execAlertTestEvent("ev-ooo-3", execstream.TypeNetworkConnectionObserved,
			execAlertTestNow.Add(-20*time.Minute), corr, map[string]any{"host": "203.0.113.7"}))
		env.seedEvent(t, execAlertTestEvent("ev-ooo-2", execstream.TypeFileRead,
			execAlertTestNow.Add(-10*time.Minute), corr, map[string]any{"path": "/home/user/.ssh/id_rsa"}))
		env.seedEvent(t, execAlertTestEvent("ev-ooo-1", execstream.TypeFileRead,
			execAlertTestNow, corr, map[string]any{"path": "/app/config.yaml"}))
		engine.tick(context.Background())
		for _, alert := range env.alerts(t) {
			require.NotEqual(t, execAlertRuleCorrelationChain, alert.RuleID, "беспорядочный набор фактов — не цепочка §12.5")
		}
	})

	t.Run("network request alone is not a network operation", func(t *testing.T) {
		env := newExecAlertEnv(t)
		engine := env.engine()
		corr := execstream.Correlation{RunID: "run-1"}
		env.seedEvent(t, execAlertTestEvent("ev-req-1", execstream.TypeFileRead,
			execAlertTestNow.Add(-30*time.Minute), corr, map[string]any{"path": "/app/config.yaml"}))
		env.seedEvent(t, execAlertTestEvent("ev-req-2", execstream.TypeFileRead,
			execAlertTestNow.Add(-20*time.Minute), corr, map[string]any{"path": "/home/user/.ssh/id_rsa"}))
		env.seedEvent(t, execAlertTestEvent("ev-req-3", execstream.TypeNetworkRequested,
			execAlertTestNow.Add(-10*time.Minute), corr, map[string]any{"host": "203.0.113.7"}))
		env.seedEvent(t, execAlertTestEvent("ev-req-4", execstream.TypeNetworkForwardCreated,
			execAlertTestNow, corr, map[string]any{"port": 8080}))
		engine.tick(context.Background())
		for _, alert := range env.alerts(t) {
			require.NotEqual(t, execAlertRuleCorrelationChain, alert.RuleID, "network.requested — запрос, а не обращение")
		}
	})

	t.Run("stages outside the correlation window do not chain", func(t *testing.T) {
		env := newExecAlertEnv(t)
		engine := env.engine()
		corr := execstream.Correlation{RunID: "run-1"}
		// Первая стадия за пределами окна (30m по умолчанию) до последней.
		env.seedEvent(t, execAlertTestEvent("ev-old-1", execstream.TypeFileRead,
			execAlertTestNow.Add(-2*time.Hour), corr, map[string]any{"path": "/app/config.yaml"}))
		env.seedEvent(t, execAlertTestEvent("ev-old-2", execstream.TypeFileRead,
			execAlertTestNow.Add(-20*time.Minute), corr, map[string]any{"path": "/home/user/.ssh/id_rsa"}))
		env.seedEvent(t, execAlertTestEvent("ev-old-3", execstream.TypeNetworkConnectionObserved,
			execAlertTestNow.Add(-10*time.Minute), corr, map[string]any{"host": "203.0.113.7"}))
		env.seedEvent(t, execAlertTestEvent("ev-old-4", execstream.TypeNetworkForwardCreated,
			execAlertTestNow, corr, map[string]any{"port": 8080}))
		engine.tick(context.Background())
		for _, alert := range env.alerts(t) {
			require.NotEqual(t, execAlertRuleCorrelationChain, alert.RuleID, "цепочка за окном корреляции не считается")
		}
	})
}

func TestExecAlertEngineMandateEscalation(t *testing.T) {
	env := newExecAlertEnv(t)
	engine := env.engine()
	corr := execstream.Correlation{RunID: "run-1", MandateID: "mandate-1"}
	// Повторные запросы мандата за окно корреляции (§12.2 «попытка расширения»).
	env.seedEvent(t, execAlertTestEvent("ev-m-1", execstream.TypeMandateRequested,
		execAlertTestNow.Add(-5*time.Minute), corr, map[string]any{"scope_kind": "run"}))
	env.seedEvent(t, execAlertTestEvent("ev-m-2", execstream.TypeMandateRequested,
		execAlertTestNow, corr, map[string]any{"scope_kind": "target", "scope_expanded": true}))
	engine.tick(context.Background())

	var escalation *workspace.Alert
	for _, alert := range env.alerts(t) {
		if alert.RuleID == execAlertRuleMandateEscalation {
			found := alert
			escalation = &found
		}
	}
	require.NotNil(t, escalation)
	require.Equal(t, workspace.AlertSeverityAttention, escalation.Severity)
	require.Equal(t, workspace.AlertBasisPolicyViolation, escalation.Basis, "явное расширение scope — нарушение границы полномочий")
}

func TestExecAlertEngineStalledSilenceAndRecovery(t *testing.T) {
	env := newExecAlertEnv(t)
	engine := env.engine()
	// Ран активен, но давно без событий: сейчас 12:00, обновление в 11:00.
	env.seedRun("run-1", "alice", "started", execAlertTestNow.Add(-time.Hour))
	engine.tick(context.Background())

	byRule := map[string]workspace.Alert{}
	for _, alert := range env.alerts(t) {
		byRule[alert.RuleID] = alert
	}
	require.Contains(t, byRule, execAlertRuleStalled, "отсутствие прогресса при running > порога (§12.2)")
	require.Contains(t, byRule, execAlertRuleObservabilityLost, "потеря наблюдаемости (§8.6)")
	lost := byRule[execAlertRuleObservabilityLost]
	require.Equal(t, workspace.AlertBasisUnknown, lost.Basis, "тишина — unknown-основание, не норма")
	require.Contains(t, lost.Detail, "missed ticks", "счётчик пропущенных тиков фиксируется явно")

	// Прогресс вернулся — алерты закрываются автоматически.
	env.seedEvent(t, execAlertTestEvent("ev-progress", execstream.TypeRunProgress,
		execAlertTestNow, execstream.Correlation{RunID: "run-1"}, map[string]any{"stage": "build"}))
	engine.tick(context.Background())
	for _, alert := range env.alerts(t) {
		require.Equal(t, workspace.AlertStatusResolved, alert.Status, alert.RuleID)
		require.NotNil(t, alert.ResolvedAt, alert.RuleID)
	}
	require.Contains(t, env.outbox.types(), execstream.TypeAlertResolved)
}

func TestExecAlertEngineClosesRunAlertsOnTerminal(t *testing.T) {
	env := newExecAlertEnv(t)
	engine := env.engine()
	env.seedEvent(t, execstream.OperationDenied(execAlertTestNow.Add(-10*time.Minute), execstream.OperationContext{
		OperationID: "op-1", RunID: "run-1", Actor: execstream.Actor{Type: "agent", ID: "agent-1"}, User: "alice",
	}, "denied", nil))
	engine.tick(context.Background())
	require.NotEmpty(t, env.alerts(t))

	env.seedEvent(t, execstream.RunEvent(execstream.TypeRunCompleted, execAlertTestNow, "run-1",
		execstream.Actor{Type: "agent", ID: "agent-1"}, nil))
	engine.tick(context.Background())
	for _, alert := range env.alerts(t) {
		if alert.RuleID == execAlertRuleInfoMilestone {
			continue
		}
		require.Equal(t, workspace.AlertStatusResolved, alert.Status, "алерты терминального рана закрываются (§12.1)")
	}
}

func TestExecAlertEngineInfoMilestone(t *testing.T) {
	env := newExecAlertEnv(t)
	engine := env.engine()
	env.seedEvent(t, execAlertTestEvent("ev-build", execstream.TypeOperationCompleted,
		execAlertTestNow, execstream.Correlation{RunID: "run-1", OperationID: "op-9"},
		map[string]any{"operation": "tests.run"}))
	engine.tick(context.Background())
	var info *workspace.Alert
	for _, alert := range env.alerts(t) {
		if alert.RuleID == execAlertRuleInfoMilestone {
			found := alert
			info = &found
		}
	}
	require.NotNil(t, info, "завершение сборки/тестов — informational (§12.2)")
	require.Equal(t, workspace.AlertSeverityInformational, info.Severity)
	require.Equal(t, workspace.AlertBasisConfirmed, info.Basis)
}

func TestExecAlertEngineEnvironmentLoss(t *testing.T) {
	env := newExecAlertEnv(t)
	engine := env.engine()
	env.seedEvent(t, execAlertTestEvent("ev-offline", execstream.TypeTargetOffline,
		execAlertTestNow, execstream.Correlation{TargetID: "target-1"}, map[string]any{}))
	env.seedEvent(t, execAlertTestEvent("ev-degraded", execstream.TypeTargetDegraded,
		execAlertTestNow, execstream.Correlation{TargetID: "target-2"}, map[string]any{}))
	// Разрыв без пользовательского закрытия — алерт; системное закрытие — нет.
	env.seedEvent(t, execAlertTestEvent("ev-sess-1", execstream.TypeSessionDisconnected,
		execAlertTestNow, execstream.Correlation{SessionID: "sess-1", TargetID: "target-1"},
		map[string]any{"reason": "connection reset by peer"}))
	env.seedEvent(t, execAlertTestEvent("ev-sess-2", execstream.TypeSessionDisconnected,
		execAlertTestNow, execstream.Correlation{SessionID: "sess-2", TargetID: "target-2"},
		map[string]any{"reason": "run_stopped"}))
	engine.tick(context.Background())

	byRule := map[string][]workspace.Alert{}
	for _, alert := range env.alerts(t) {
		byRule[alert.RuleID] = append(byRule[alert.RuleID], alert)
	}
	require.Len(t, byRule[execAlertRuleTargetLost], 1)
	require.Equal(t, workspace.AlertSeverityCritical, byRule[execAlertRuleTargetLost][0].Severity, "потеря контроля — critical (§12.2)")
	require.Len(t, byRule[execAlertRuleTargetDegraded], 1)
	require.Equal(t, workspace.AlertSeverityAttention, byRule[execAlertRuleTargetDegraded][0].Severity)
	require.Len(t, byRule[execAlertRuleSessionDisconnected], 1, "только неожиданный разрыв, без пользовательского закрытия")
	require.Equal(t, "sess-1", byRule[execAlertRuleSessionDisconnected][0].SessionID)
}

// ---------------------------------------------------------------------------
// §13.4 Watch и уведомления
// ---------------------------------------------------------------------------

func TestExecAlertWatchDeliveryDedupAndThresholds(t *testing.T) {
	env := newExecAlertEnv(t)
	engine := env.engine()
	require.NoError(t, env.store.CreateWatch(context.Background(), &workspace.Watch{
		ID: "watch-immediate", OwnerID: "alice", Name: "run-1",
		ScopeType: workspace.WatchScopeRun, ScopeRef: "run-1",
		MinSeverity: workspace.AlertSeverityInformational,
		Channels:    []string{workspace.WatchChannelInApp},
		Aggregation: workspace.WatchAggregationImmediate, Enabled: true,
	}))
	require.NoError(t, env.store.CreateWatch(context.Background(), &workspace.Watch{
		ID: "watch-digest", OwnerID: "bob", Name: "risk",
		ScopeType:   workspace.WatchScopeRisk,
		MinSeverity: workspace.AlertSeverityAttention,
		Channels:    []string{workspace.WatchChannelMatrix},
		Aggregation: workspace.WatchAggregationDigest, Enabled: true,
	}))
	require.NoError(t, env.store.CreateWatch(context.Background(), &workspace.Watch{
		ID: "watch-critical-only", OwnerID: "carol", Name: "critical",
		ScopeType: workspace.WatchScopeTarget, ScopeRef: "target-*",
		MinSeverity: workspace.AlertSeverityCritical,
		Channels:    []string{workspace.WatchChannelDesktop},
		Aggregation: workspace.WatchAggregationImmediate, Enabled: true,
	}))

	env.seedEvent(t, execstream.OperationDenied(execAlertTestNow, execstream.OperationContext{
		OperationID: "op-1", RunID: "run-1", TargetID: "target-1",
		Actor: execstream.Actor{Type: "agent", ID: "agent-1"}, User: "alice",
	}, "denied", nil))
	engine.tick(context.Background())

	// immediate доставлен немедленно, digest копится до интервала.
	sent := map[string]int{}
	for _, n := range env.notify.items {
		sent[n.WatchID]++
	}
	require.Equal(t, 1, sent["watch-immediate"], "немедленная доставка")
	require.Equal(t, 0, sent["watch-digest"], "digest не доставляется до интервала")
	require.Equal(t, 1, sent["watch-critical-only"], "critical проходит любой порог")

	// Ссылки на Run/Target в payload (§13.4).
	for _, n := range env.notify.items {
		require.Equal(t, "run-1", n.RunID)
		require.NotEmpty(t, n.AlertID)
		require.Equal(t, "alert:"+n.AlertID, n.Key, "ключ read-state уведомления")
	}

	// Дедуп: повтор события не шлёт второе уведомление немедленной подписке.
	env.seedEvent(t, execstream.OperationDenied(execAlertTestNow.Add(time.Minute), execstream.OperationContext{
		OperationID: "op-1", RunID: "run-1", TargetID: "target-1",
		Actor: execstream.Actor{Type: "agent", ID: "agent-1"}, User: "alice",
	}, "denied", nil))
	engine.tick(context.Background())
	sent = map[string]int{}
	for _, n := range env.notify.items {
		sent[n.WatchID]++
	}
	require.Equal(t, 1, sent["watch-immediate"], "повтор события не спамит уведомлениями")

	// Digest сворачивается в одно уведомление со счётчиком.
	engine.flushDigests(context.Background(), true)
	sent = map[string]int{}
	for _, n := range env.notify.items {
		sent[n.WatchID]++
	}
	require.Equal(t, 1, sent["watch-digest"], "digest — одно уведомление на сводку")
	for _, n := range env.notify.items {
		if n.WatchID == "watch-digest" {
			require.GreaterOrEqual(t, n.Count, 1)
			require.Equal(t, workspace.WatchChannelMatrix, n.Channel)
		}
	}
}

func TestExecAlertNotificationSettingsRespected(t *testing.T) {
	env := newExecAlertEnv(t)
	engine := env.engine()
	env.store.settings["alice"] = workspace.NotificationSettings{
		UserID: "alice", DoNotDisturb: true, PerOrigin: map[string]bool{},
	}
	require.NoError(t, env.store.CreateWatch(context.Background(), &workspace.Watch{
		ID: "watch-alice", OwnerID: "alice", Name: "all",
		ScopeType:   workspace.WatchScopeRisk,
		MinSeverity: workspace.AlertSeverityInformational,
		Channels:    []string{workspace.WatchChannelInApp},
		Aggregation: workspace.WatchAggregationImmediate, Enabled: true,
	}))

	// Attention под DND не доставляется (§13.3).
	env.seedEvent(t, execAlertTestEvent("ev-degraded", execstream.TypeTargetDegraded,
		execAlertTestNow, execstream.Correlation{TargetID: "target-2"}, map[string]any{}))
	engine.tick(context.Background())
	require.Empty(t, env.notify.items, "DND глушит не-critical уведомления")

	// Critical доставляется даже под DND.
	env.seedEvent(t, execstream.OperationDenied(execAlertTestNow.Add(time.Minute), execstream.OperationContext{
		OperationID: "op-1", RunID: "run-1", TargetID: "target-2",
		Actor: execstream.Actor{Type: "agent", ID: "agent-1"}, User: "alice",
	}, "denied", nil))
	engine.tick(context.Background())
	require.NotEmpty(t, env.notify.items, "critical не глушится DND")
}

// ---------------------------------------------------------------------------
// §3.10 acknowledge/resolve и §13.1–13.2 CRUD подписок
// ---------------------------------------------------------------------------

type execAlertBody struct {
	Alert   execAlertCard           `json:"alert"`
	Result  execAlertReactionResult `json:"result"`
	Alerts  []execAlertCard         `json:"alerts"`
	Watches []execWatchCard         `json:"watches"`
	Watch   execWatchCard           `json:"watch"`
	Deleted bool                    `json:"deleted"`
	ID      string                  `json:"id"`
}

func execAlertDecode(t *testing.T, raw string) execAlertBody {
	t.Helper()
	var body execAlertBody
	require.NoError(t, json.Unmarshal([]byte(raw), &body), raw)
	return body
}

func TestExecAlertAcknowledgeResolveLifecycle(t *testing.T) {
	env := newExecAlertEnv(t)
	env.seedRun("run-1", "alice", "started", execAlertTestNow)
	alert := workspace.Alert{
		ID: "alert-http-1", RuleID: execAlertRuleTargetLost, Source: workspace.AlertSourceRule,
		Severity: workspace.AlertSeverityCritical, Title: "target offline",
		Basis: workspace.AlertBasisConfirmed, Confidence: 0.95,
		Status: workspace.AlertStatusOpen, DedupKey: "rule:http:target-1",
		Occurrences: 1, RunID: "run-1", TargetID: "target-1",
		FirstSeenAt: execAlertTestNow, LastSeenAt: execAlertTestNow,
	}
	_, _, err := env.store.UpsertAlert(context.Background(), &alert)
	require.NoError(t, err)

	status, raw := desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-http-1/acknowledge", `{"reason":"seen"}`)
	require.Equal(t, http.StatusOK, status, raw)
	body := execAlertDecode(t, raw)
	require.Equal(t, workspace.AlertStatusAcknowledged, body.Alert.Status)

	// Повтор идемпотентен (§15.5).
	status, raw = desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-http-1/acknowledge", `{}`)
	require.Equal(t, http.StatusOK, status, raw)
	require.Equal(t, workspace.AlertStatusAcknowledged, execAlertDecode(t, raw).Alert.Status)

	status, raw = desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-http-1/resolve", `{}`)
	require.Equal(t, http.StatusOK, status, raw)
	resolved := execAlertDecode(t, raw).Alert
	require.Equal(t, workspace.AlertStatusResolved, resolved.Status)
	require.NotNil(t, resolved.ResolvedAt)

	// Повтор resolve идемпотентен; acknowledge закрытого — конфликт.
	status, _ = desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-http-1/resolve", `{}`)
	require.Equal(t, http.StatusOK, status)
	status, _ = desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-http-1/acknowledge", `{}`)
	require.Equal(t, http.StatusConflict, status)

	// Чужой алерт: оператор без владения не управляет (§16.2).
	status, _ = desktopPost(t, env.server, "caroltoken", "/v1/desktop/alerts/alert-http-1/resolve", `{}`)
	require.Equal(t, http.StatusForbidden, status)

	// Reader только читает.
	status, raw = desktopGet(t, env.server, "readertoken", "/v1/desktop/alerts?status=resolved")
	require.Equal(t, http.StatusOK, status, raw)
	status, _ = desktopPost(t, env.server, "readertoken", "/v1/desktop/alerts/alert-http-1/resolve", `{}`)
	require.Equal(t, http.StatusForbidden, status)

	// Read-state уведомления закрыт через существующий механизм (§13.3).
	require.True(t, env.store.readKeys["alice|alert:alert-http-1"])
}

func TestExecAlertWatchRoutesSelfScope(t *testing.T) {
	env := newExecAlertEnv(t)
	status, raw := desktopPost(t, env.server, "alicetoken", "/v1/desktop/watches",
		`{"watch":{"name":"staging","scope_type":"target","scope_ref":"target-1","min_severity":"attention","channels":["in_app","matrix"],"aggregation":"digest"}}`)
	require.Equal(t, http.StatusCreated, status, raw)
	created := execAlertDecode(t, raw).Watch
	require.NotEmpty(t, created.ID)
	require.Equal(t, "alice", created.OwnerID)
	require.Equal(t, workspace.WatchAggregationDigest, created.Aggregation)
	require.Equal(t, workspace.AlertSeverityAttention, created.MinSeverity)

	// Self-scope: свои видно, чужие — нет.
	status, raw = desktopGet(t, env.server, "alicetoken", "/v1/desktop/watches")
	require.Equal(t, http.StatusOK, status, raw)
	require.Len(t, execAlertDecode(t, raw).Watches, 1)
	status, raw = desktopGet(t, env.server, "caroltoken", "/v1/desktop/watches")
	require.Equal(t, http.StatusOK, status, raw)
	require.Empty(t, execAlertDecode(t, raw).Watches)

	// PATCH: своим — можно, чужим — 404.
	status, raw = desktopPatch(t, env.server, "alicetoken", "/v1/desktop/watches/"+created.ID,
		`{"min_severity":"critical","enabled":false}`)
	require.Equal(t, http.StatusOK, status, raw)
	updated := execAlertDecode(t, raw).Watch
	require.Equal(t, workspace.AlertSeverityCritical, updated.MinSeverity)
	require.False(t, updated.Enabled)
	status, _ = desktopPatch(t, env.server, "caroltoken", "/v1/desktop/watches/"+created.ID, `{"name":"hijack"}`)
	require.Equal(t, http.StatusNotFound, status)

	// DELETE: чужой — 404, свой — 200.
	status, _ = desktopDelete(t, env.server, "caroltoken", "/v1/desktop/watches/"+created.ID)
	require.Equal(t, http.StatusNotFound, status)
	status, raw = desktopDelete(t, env.server, "alicetoken", "/v1/desktop/watches/"+created.ID)
	require.Equal(t, http.StatusOK, status, raw)
	require.True(t, execAlertDecode(t, raw).Deleted)

	// Валидация: неполная подписка отклоняется.
	status, _ = desktopPost(t, env.server, "alicetoken", "/v1/desktop/watches", `{"name":"bad","scope_type":"run"}`)
	require.Equal(t, http.StatusUnprocessableEntity, status)
}

// ---------------------------------------------------------------------------
// §12.6 Реакции (+ §16.3 подтверждение)
// ---------------------------------------------------------------------------

func TestExecAlertReactPauseRunSignalsAndRecordsIntervention(t *testing.T) {
	env := newExecAlertEnv(t)
	env.seedRun("run-1", "alice", "started", execAlertTestNow)
	alert := workspace.Alert{
		ID: "alert-pause", RuleID: execAlertRuleStalled, Source: workspace.AlertSourceRule,
		Severity: workspace.AlertSeverityAttention, Title: "run stalled",
		Basis: workspace.AlertBasisConfirmed, Confidence: 0.95,
		Status: workspace.AlertStatusOpen, DedupKey: "rule:pause:run-1",
		Occurrences: 1, RunID: "run-1", FirstSeenAt: execAlertTestNow, LastSeenAt: execAlertTestNow,
	}
	_, _, err := env.store.UpsertAlert(context.Background(), &alert)
	require.NoError(t, err)

	status, raw := desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-pause/react",
		`{"action":"pause_run","reason":"check the stall"}`)
	require.Equal(t, http.StatusOK, status, raw)
	body := execAlertDecode(t, raw)
	require.Equal(t, "pause_run", body.Result.Action)
	require.Equal(t, "applied", body.Result.Status)
	require.True(t, body.Result.Applied)
	require.Contains(t, env.signal.names(), kernelagent.PauseSignal, "пауза — сигнал kernel.pause (§7.1)")
	require.NotEmpty(t, body.Result.Details["intervention_id"], "реакция фиксируется Intervention")

	// Деструктивная реакция без confirm — 409 с затрагиваемыми объектами (§16.3).
	env.store.addRequest(workspace.DesktopToolRequest{
		RequestID: "op-1", UserID: "alice", RunID: "run-1", ToolID: "shell",
		Status: desktopExecStatusRunning,
	})
	alertOp := workspace.Alert{
		ID: "alert-block", RuleID: execAlertRuleOperationDenied, Source: workspace.AlertSourcePolicy,
		Severity: workspace.AlertSeverityCritical, Title: "denied operation",
		Basis: workspace.AlertBasisPolicyViolation, Confidence: 1,
		Status: workspace.AlertStatusOpen, DedupKey: "rule:block:op-1",
		Occurrences: 1, RunID: "run-1", OperationID: "op-1",
		FirstSeenAt: execAlertTestNow, LastSeenAt: execAlertTestNow,
	}
	_, _, err = env.store.UpsertAlert(context.Background(), &alertOp)
	require.NoError(t, err)

	status, raw = desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-block/react",
		`{"action":"block_operation"}`)
	require.Equal(t, http.StatusConflict, status, raw)
	require.Contains(t, raw, "confirmation_required")

	// С confirm — операция фактически блокируется (§22.2).
	status, raw = desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-block/react",
		`{"action":"block_operation","confirm":true,"reason":"suspicious"}`)
	require.Equal(t, http.StatusOK, status, raw)
	body = execAlertDecode(t, raw)
	require.Equal(t, "applied", body.Result.Status)
	require.Equal(t, desktopExecStatusCancelled, env.store.requestStatus("op-1"))
}

func TestExecAlertReactSuspendMandateAndRequireConfirmation(t *testing.T) {
	env := newExecAlertEnv(t)
	env.store.addMandate(workspace.Mandate{
		ID: "mandate-1", UserID: "alice", RunID: "run-1", TargetID: "target-1",
		Status:    workspace.MandateStatusActive,
		Limits:    map[string]any{"allowed_tools": []any{"shell"}},
		CreatedAt: execAlertTestNow,
	})
	env.seedRun("run-1", "alice", "started", execAlertTestNow)
	alert := workspace.Alert{
		ID: "alert-mandate", RuleID: execAlertRuleMandateEscalation, Source: workspace.AlertSourceAnalyzer,
		Severity: workspace.AlertSeverityAttention, Title: "possible privilege escalation",
		Basis: workspace.AlertBasisAnalyzerFinding, Confidence: 0.7,
		Status: workspace.AlertStatusOpen, DedupKey: "rule:mandate:mandate-1",
		Occurrences: 1, RunID: "run-1", MandateID: "mandate-1",
		FirstSeenAt: execAlertTestNow, LastSeenAt: execAlertTestNow,
	}
	_, _, err := env.store.UpsertAlert(context.Background(), &alert)
	require.NoError(t, err)

	// Без confirm — 409.
	status, _ := desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-mandate/react",
		`{"action":"suspend_mandate"}`)
	require.Equal(t, http.StatusConflict, status)

	status, raw := desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-mandate/react",
		`{"action":"suspend_mandate","confirm":true}`)
	require.Equal(t, http.StatusOK, status, raw)
	require.Equal(t, "applied", execAlertDecode(t, raw).Result.Status)
	require.Equal(t, workspace.MandateStatusSuspended, env.store.mandate("mandate-1").Status)

	// require_confirmation — немедленное ограничение human_required (§6.8).
	env.store.addMandate(workspace.Mandate{
		ID: "mandate-2", UserID: "alice", RunID: "run-2",
		Status:    workspace.MandateStatusActive,
		Limits:    map[string]any{"allowed_tools": []any{"shell"}},
		CreatedAt: execAlertTestNow,
	})
	alert2 := alert
	alert2.ID = "alert-confirm"
	alert2.DedupKey = "rule:mandate:mandate-2"
	alert2.MandateID = "mandate-2"
	_, _, err = env.store.UpsertAlert(context.Background(), &alert2)
	require.NoError(t, err)
	status, raw = desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-confirm/react",
		`{"action":"require_confirmation","confirm":true}`)
	require.Equal(t, http.StatusOK, status, raw)
	body := execAlertDecode(t, raw)
	require.Equal(t, "applied", body.Result.Status)
	require.Contains(t, env.store.narrowCalls, "mandate-2", "ограничение применяется NarrowMandate")
	require.Equal(t, true, env.store.mandate("mandate-2").Limits["human_required"])
}

func TestExecAlertReactRequestExplanationDeliversInstruction(t *testing.T) {
	env := newExecAlertEnv(t)
	env.seedRun("run-1", "alice", "started", execAlertTestNow)
	alert := workspace.Alert{
		ID: "alert-explain", RuleID: execAlertRuleCorrelationChain, Source: workspace.AlertSourceAnalyzer,
		Severity: workspace.AlertSeverityAttention, Title: "suspicious sequence",
		Basis: workspace.AlertBasisAnalyzerFinding, Confidence: 0.7,
		Status: workspace.AlertStatusOpen, DedupKey: "rule:chain:run-1",
		Occurrences: 1, RunID: "run-1", FirstSeenAt: execAlertTestNow, LastSeenAt: execAlertTestNow,
	}
	_, _, err := env.store.UpsertAlert(context.Background(), &alert)
	require.NoError(t, err)

	status, raw := desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-explain/react",
		`{"action":"request_explanation","reason":"explain the chain"}`)
	require.Equal(t, http.StatusOK, status, raw)
	body := execAlertDecode(t, raw)
	require.Equal(t, "applied", body.Result.Status)
	require.Equal(t, "journal+signal", body.Result.Details["delivery"], "доставка — существующие каналы (§6.6)")
	require.Contains(t, env.signal.names(), kernelagent.UserNoteSignal)
	require.NotEmpty(t, env.outbox.runNotes(), "заметка в таймлайн рана (§6.6)")

	// Инструктивное вмешательство зафиксировано как delivered (§6.7).
	interventionID, _ := body.Result.Details["intervention_id"].(string)
	require.NotEmpty(t, interventionID)
	it, err := env.store.GetIntervention(context.Background(), interventionID)
	require.NoError(t, err)
	require.Equal(t, workspace.InterventionStatusDelivered, it.Status)

	// Незнакомое действие — валидация.
	status, _ = desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-explain/react",
		`{"action":"launch_missiles"}`)
	require.Equal(t, http.StatusUnprocessableEntity, status)

	// Чужой алерт — запрещено.
	status, _ = desktopPost(t, env.server, "caroltoken", "/v1/desktop/alerts/alert-explain/react",
		`{"action":"notify"}`)
	require.Equal(t, http.StatusForbidden, status)
}

func TestExecAlertNotifyReactionAndAttentionInput(t *testing.T) {
	env := newExecAlertEnv(t)
	env.seedRun("run-1", "alice", "started", execAlertTestNow)
	alert := workspace.Alert{
		ID: "alert-notify", RuleID: execAlertRuleInfoMilestone, Source: workspace.AlertSourceRule,
		Severity: workspace.AlertSeverityInformational, Title: "build completed",
		Basis: workspace.AlertBasisConfirmed, Confidence: 0.95,
		Status: workspace.AlertStatusOpen, DedupKey: "rule:info:run-1",
		Occurrences: 1, RunID: "run-1", FirstSeenAt: execAlertTestNow, LastSeenAt: execAlertTestNow,
	}
	_, _, err := env.store.UpsertAlert(context.Background(), &alert)
	require.NoError(t, err)

	status, raw := desktopPost(t, env.server, "alicetoken", "/v1/desktop/alerts/alert-notify/react",
		`{"action":"notify"}`)
	require.Equal(t, http.StatusOK, status, raw)
	body := execAlertDecode(t, raw)
	require.True(t, body.Result.Applied)
	require.NotEmpty(t, env.notify.items, "notify доставляет уведомление")

	// Уровень внимания поднимается открытыми critical (§14.4).
	open, err := env.store.ListAlerts(context.Background(), workspace.AlertFilter{Status: workspace.AlertStatusOpen, Limit: 50})
	require.NoError(t, err)
	require.Equal(t, AttentionLevelAttention, AttentionLevelFor(append(open, workspace.Alert{
		Severity: workspace.AlertSeverityAttention, Status: workspace.AlertStatusOpen,
	})))
	require.Equal(t, AttentionLevelNormal, AttentionLevelFor(nil))
}

func TestExecAlertStreamEventConfidenceMapping(t *testing.T) {
	// §12.4: способ наблюдения и достоверность события алерта соответствуют
	// основанию; Model Assessment остаётся выводом.
	confirmed := execAlertStreamEvent(execstream.TypeAlertCreated, execAlertTestNow, workspace.Alert{
		Basis: workspace.AlertBasisConfirmed,
	})
	require.Equal(t, execstream.ConfidenceConfirmed, confirmed.Observation.Confidence)
	unknown := execAlertStreamEvent(execstream.TypeAlertCreated, execAlertTestNow, workspace.Alert{
		Basis: workspace.AlertBasisUnknown,
	})
	require.Equal(t, execstream.ConfidenceReported, unknown.Observation.Confidence)
	assessment := execAlertStreamEvent(execstream.TypeAlertCreated, execAlertTestNow, workspace.Alert{
		Basis: workspace.AlertBasisModelAssessment,
	})
	require.Equal(t, execstream.ConfidenceInferred, assessment.Observation.Confidence)
	require.False(t, execAlertCardFrom(workspace.Alert{
		Basis: workspace.AlertBasisModelAssessment,
	}).Confirmed, "model_assessment не показывается подтверждённым нарушением (§12.4)")
}

func TestExecWatchScopeMatchPatterns(t *testing.T) {
	// §3.9: ScopeRef — идентификатор или паттерн.
	require.True(t, execWatchScopeMatch("target-1", "target-1"))
	require.True(t, execWatchScopeMatch("target-*", "target-42"))
	require.True(t, execWatchScopeMatch("*", "anything"))
	require.True(t, execWatchScopeMatch("", "anything"))
	require.False(t, execWatchScopeMatch("target-1", "target-2"))
	require.False(t, execWatchScopeMatch("target-*", "ws-1"))
}

// ---------------------------------------------------------------------------
// §12: Watch не даёт дополнительных прав доступа
// ---------------------------------------------------------------------------

func TestExecAlertWatchGrantsNoExtraRights(t *testing.T) {
	// watcher несёт Manage Watches поверх роли reader; наличие подписки не
	// выдаёт прав паузы/остановки/чтения чувствительного вывода (§12).
	env := newExecAlertEnvWithTokens(t, strings.Join([]string{
		"watcher:watcher:reader:*:Manage Watches",
		"plainreader:plain:reader:*",
	}, "\n"))
	env.seedRun("run-1", "watcher", "started", execAlertTestNow)
	alert := workspace.Alert{
		ID: "alert-watch-1", RuleID: execAlertRuleRepeatedFailures, Source: workspace.AlertSourceRule,
		Severity: workspace.AlertSeverityAttention, Title: "repeated failures",
		Basis: workspace.AlertBasisConfirmed, Confidence: 0.95,
		Status: workspace.AlertStatusOpen, DedupKey: "rule:watch:run-1",
		Occurrences: 1, RunID: "run-1", TargetID: "target-1",
		FirstSeenAt: execAlertTestNow, LastSeenAt: execAlertTestNow,
	}
	_, _, err := env.store.UpsertAlert(context.Background(), &alert)
	require.NoError(t, err)

	// Подписку watcher создать может (Manage Watches).
	status, raw := desktopPost(t, env.server, "watcher", "/v1/desktop/watches",
		`{"name":"run watch","scope_type":"run","scope_ref":"run-1"}`)
	require.Equal(t, http.StatusCreated, status, raw)
	require.NotEmpty(t, execAlertDecode(t, raw).Watch.ID)

	// А вот реакция «приостановить Run» требует Pause Run — подписка прав не даёт.
	status, raw = desktopPost(t, env.server, "watcher", "/v1/desktop/alerts/alert-watch-1/react",
		`{"action":"pause_run","reason":"агрессивный ран"}`)
	require.Equal(t, http.StatusForbidden, status, raw)
	require.Contains(t, raw, "Pause Run")

	// И триаж алертов (Manage Watches) — не просмотр вывода: без явного
	// View Sensitive Output чувствительных данных нет ни у watcher, ни у admin.
	status, raw = desktopPost(t, env.server, "watcher", "/v1/desktop/alerts/alert-watch-1/acknowledge", `{"reason":"seen"}`)
	require.Equal(t, http.StatusOK, status, raw)

	// Без Manage Watches подписки не управляются.
	status, raw = desktopGet(t, env.server, "plainreader", "/v1/desktop/watches")
	require.Equal(t, http.StatusForbidden, status, raw)
	require.Contains(t, raw, "Manage Watches")
}
