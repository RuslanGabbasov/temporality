package main

// Тесты Execution Event Stream (docs/execution-control-plane.md §4, §22.1):
// события диспетчера с корреляцией run/target/mandate/operation, жизненный
// цикл сред и API чтения с фильтрами и курсором. Фейки — методами этого файла
// (чужие файлы фейков не редактируются).

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// Фейки
// ---------------------------------------------------------------------------

// execEventsLocalStore — поверхность runLocal (desktopRuntimeStore +
// executionMandateStore): узел отвечает мгновенно (запрос сразу терминален).
type execEventsLocalStore struct {
	mu       sync.Mutex
	nodes    []workspace.DesktopExecutionNode
	request  workspace.DesktopToolRequest
	status   string
	mandates map[string]workspace.Mandate
}

func (f *execEventsLocalStore) UpsertExecutionNode(context.Context, workspace.DesktopExecutionNode) (bool, error) {
	return false, nil
}

func (f *execEventsLocalStore) GetExecutionNode(_ context.Context, id string) (workspace.DesktopExecutionNode, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, node := range f.nodes {
		if node.ID == id {
			return node, nil
		}
	}
	return workspace.DesktopExecutionNode{}, workspace.ErrNotFound
}

func (f *execEventsLocalStore) ListExecutionNodes(_ context.Context, owner string) ([]workspace.DesktopExecutionNode, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.DesktopExecutionNode{}
	for _, node := range f.nodes {
		if node.Owner == owner {
			out = append(out, node)
		}
	}
	return out, nil
}

func (f *execEventsLocalStore) RevokeExecutionNode(context.Context, string) error { return nil }
func (f *execEventsLocalStore) ReinstateExecutionNode(context.Context, string) error { return nil }

func (f *execEventsLocalStore) TouchNodeHeartbeat(context.Context, string, time.Time) error {
	return nil
}

func (f *execEventsLocalStore) InsertToolRequest(_ context.Context, req workspace.DesktopToolRequest) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.request = req
	f.status = desktopExecStatusCompleted // узел отвечает мгновенно
	return true, nil
}

func (f *execEventsLocalStore) GetToolRequest(context.Context, string) (workspace.DesktopToolRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.request
	row.Status = f.status
	return row, nil
}

func (f *execEventsLocalStore) ListToolRequests(context.Context, workspace.DesktopToolRequestFilter) ([]workspace.DesktopToolRequest, error) {
	return nil, nil
}

func (f *execEventsLocalStore) UpdateToolRequestStatus(_ context.Context, _, status string, _ *time.Time, _ *workspace.DesktopToolResult) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
	return true, nil
}

func (f *execEventsLocalStore) CreateMandate(_ context.Context, m *workspace.Mandate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mandates[m.ID] = *m
	return nil
}

func (f *execEventsLocalStore) GetMandate(_ context.Context, id string) (workspace.Mandate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m, ok := f.mandates[id]; ok {
		return m, nil
	}
	return workspace.Mandate{}, workspace.ErrNotFound
}

func (f *execEventsLocalStore) ListMandates(_ context.Context, userID string, activeOnly bool) ([]workspace.Mandate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.Mandate{}
	for _, m := range f.mandates {
		if m.UserID != userID {
			continue
		}
		if activeOnly && !m.ActiveAt(time.Now().UTC()) {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

var _ desktopRuntimeStore = (*execEventsLocalStore)(nil)
var _ executionMandateStore = (*execEventsLocalStore)(nil)

// execEventsTestStore — desktopTestStore + журнал событий (поверхность
// execstream.EventReader для API чтения).
type execEventsTestStore struct {
	*desktopTestStore
	mu      sync.Mutex
	journal []observation.Event
}

func (s *execEventsTestStore) addEvent(ev observation.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.journal = append(s.journal, ev)
}

func (s *execEventsTestStore) ListDesktopEvents(_ context.Context, after [4]string, types []string, limit int) ([]observation.Event, error) {
	s.mu.Lock()
	rows := append([]observation.Event{}, s.journal...)
	s.mu.Unlock()
	sort.SliceStable(rows, func(i, j int) bool {
		return execTupleLess(execTupleOf(rows[i]), execTupleOf(rows[j]))
	})
	out := []observation.Event{}
	for _, row := range rows {
		if after != ([4]string{}) && !execTupleLess(after, execTupleOf(row)) {
			continue
		}
		if len(types) > 0 {
			matched := false
			for _, want := range types {
				if row.Type == want {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, row)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out, nil
}

func execTupleOf(row observation.Event) [4]string {
	tuple, _ := execstream.CursorTuple(execstream.CursorOf(row))
	return tuple
}

func execTupleLess(a, b [4]string) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

var _ execstream.EventReader = (*execEventsTestStore)(nil)

// ---------------------------------------------------------------------------
// Диспетчер: операция порождает события с полной корреляцией (§22.1)
// ---------------------------------------------------------------------------

func TestExecutionEventsOperationCorrelation(t *testing.T) {
	outbox := &desktopTestOutbox{}
	SetExecutionEventSink(outbox)
	t.Cleanup(func() { SetExecutionEventSink(nil) })

	now := time.Now().UTC()
	store := &execEventsLocalStore{mandates: map[string]workspace.Mandate{
		// Явный мандат Run-1 на среду узла (§2.1: implicit на внешние среды
		// не выдаётся — требуется пользовательское разрешение).
		"mandate-bridge": {
			ID: "mandate-bridge", UserID: "alice", Status: workspace.MandateStatusActive,
			ScopeKind: "run", ScopeID: "run-1", RunID: "run-1", TargetID: "ws-node-1",
			Limits: map[string]any{"allowed_operations": []any{"shell.exec"}},
		},
		// Явный мандат Run не покрывает цель — авторизация откажет (fail-closed).
		"mandate-explicit": {
			ID: "mandate-explicit", UserID: "alice", Status: workspace.MandateStatusActive,
			ScopeKind: "run", ScopeID: "run-2", RunID: "run-2", TargetID: "ws-other",
			Limits: map[string]any{"allowed_operations": []any{"shell.exec"}},
		},
	}}
	store.nodes = []workspace.DesktopExecutionNode{{ID: "node-1", Owner: "alice", LastSeenAt: &now}}
	x := newDesktopLocalExec(store)
	x.poll = time.Millisecond

	out, err := x.runLocal(context.Background(), "alice", "proj-1", "shell",
		map[string]any{"command": "ls"}, "op-1", "run-1")
	require.NoError(t, err)
	require.Equal(t, "ok", out)

	requested, ok := outbox.find(execstream.TypeOperationRequested)
	require.True(t, ok, "operation.requested must be emitted")
	require.Equal(t, "run-1", requested.Context.Run)
	require.Equal(t, "op-1", requested.Data["operation_id"])
	require.Equal(t, "ws-node-1", requested.Data["target_id"])
	require.Equal(t, "dispatcher", requested.Data["observation_method"])
	require.Equal(t, "confirmed", requested.Data["observation_confidence"])

	authorized, ok := outbox.find(execstream.TypeOperationAuthorized)
	require.True(t, ok, "operation.authorized must be emitted")
	require.Equal(t, "run-1", authorized.Context.Run)
	require.Equal(t, "op-1", authorized.Data["operation_id"])
	require.Equal(t, "ws-node-1", authorized.Data["target_id"])
	// Мандат Run идентифицируется в корреляции (§6.5): явный мандат
	// рабочей станции (§2.1 — implicit на внешние среды не выдаётся).
	require.Equal(t, "mandate-bridge", authorized.Data["mandate_id"])
	require.NotEqual(t, true, authorized.Data["implicit"])

	// Отказ контура полномочий — operation.denied (решение, не факт, §4.5).
	_, err = x.runLocal(context.Background(), "alice", "proj-1", "shell",
		map[string]any{"command": "ls"}, "op-2", "run-2")
	require.Error(t, err)
	denied, ok := outbox.find(execstream.TypeOperationDenied)
	require.True(t, ok, "operation.denied must be emitted")
	require.Equal(t, "run-2", denied.Context.Run)
	require.Equal(t, "op-2", denied.Data["operation_id"])
	require.Equal(t, "warning", denied.Data["severity"])
	require.Equal(t, execstream.StageDecision, execstream.StageOf(denied.Type))
}

// ---------------------------------------------------------------------------
// Реестр сред: target.* (§4.4)
// ---------------------------------------------------------------------------

func TestExecutionEventsTargetLifecycle(t *testing.T) {
	outbox := &desktopTestOutbox{}
	SetExecutionEventSink(outbox)
	t.Cleanup(func() { SetExecutionEventSink(nil) })

	store := newDesktopTestStore()
	d := &desktopAPI{
		store:  store,
		events: outbox,
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	d.nodes.init()
	node := desktopExecutionNode{ID: "node-1", Owner: "alice", OS: "macOS", SecurityStatus: "ok"}

	d.syncWorkstationTarget(context.Background(), node, false)
	require.Contains(t, outbox.types(), execstream.TypeTargetRegistered)
	require.Contains(t, outbox.types(), execstream.TypeTargetOnline)
	registered, ok := outbox.find(execstream.TypeTargetRegistered)
	require.True(t, ok)
	require.Equal(t, "ws-node-1", registered.Data["target_id"])

	d.revokeWorkstationTarget(context.Background(), node.ID)
	require.Contains(t, outbox.types(), execstream.TypeTargetOffline)
	require.Contains(t, outbox.types(), execstream.TypeTargetRevoked)

	// Повторный отзыв идемпотентен: второго события нет (§4.7).
	before := len(outbox.types())
	d.revokeWorkstationTarget(context.Background(), node.ID)
	require.Len(t, outbox.types(), before)

	// §3.5: перерегистрация машины не отменяет отзыв — целевая запись
	// остаётся отозванной и не «воскресает» событием registered.
	d.syncWorkstationTarget(context.Background(), node, false)
	target, err := store.GetExecutionTarget(context.Background(), "ws-node-1")
	require.NoError(t, err)
	require.True(t, target.Revoked(), "отзыв переживает перерегистрацию")
	require.False(t, target.Enabled)

	// Отозванный узел не воссоздаёт среду вообще (удалённая машина).
	d.syncWorkstationTarget(context.Background(), desktopExecutionNode{ID: "node-9", Owner: "alice", OS: "macOS"}, true)
	_, err = store.GetExecutionTarget(context.Background(), "ws-node-9")
	require.ErrorIs(t, err, workspace.ErrNotFound, "отозванный узел не создаёт среду")
}

// ---------------------------------------------------------------------------
// Мандаты: маппинг переходов жизненного цикла (§4.4)
// ---------------------------------------------------------------------------

func TestMandateLifecycleEventMapping(t *testing.T) {
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	m := workspace.Mandate{
		ID: "mandate-1", UserID: "alice", Status: workspace.MandateStatusActive,
		RunID: "run-1", TargetID: "target-1", WorkspaceID: "ws-1", IssuedBy: "agent:agent-1",
		Limits: map[string]any{"implicit": true},
	}
	cases := []struct {
		from, to string
		want     string
		ok       bool
	}{
		{"", workspace.MandateStatusRequested, execstream.TypeMandateRequested, true},
		{workspace.MandateStatusRequested, workspace.MandateStatusAuthorized, execstream.TypeMandateAuthorized, true},
		// Второй шаг выдачи — без события (одна выдача, не две).
		{workspace.MandateStatusAuthorized, workspace.MandateStatusActive, "", false},
		{workspace.MandateStatusActive, workspace.MandateStatusSuspended, execstream.TypeMandateSuspended, true},
		{workspace.MandateStatusSuspended, workspace.MandateStatusActive, execstream.TypeMandateResumed, true},
		{"", "restricted", execstream.TypeMandateRestricted, true},
		{"", workspace.MandateStatusRevoked, execstream.TypeMandateRevoked, true},
		{"", workspace.MandateStatusExpired, execstream.TypeMandateExpired, true},
		// Словарь §4.4 без mandate.denied: отказ — решение mandate.reviewed.
		{workspace.MandateStatusRequested, workspace.MandateStatusDenied, execstream.TypeMandateReviewed, true},
		{workspace.MandateStatusActive, workspace.MandateStatusCompleted, "", false},
	}
	for _, tc := range cases {
		ev, ok := mandateLifecycleEvent(m, tc.from, tc.to, at)
		require.Equal(t, tc.ok, ok, "transition %q -> %q", tc.from, tc.to)
		if !ok {
			continue
		}
		require.Equal(t, tc.want, ev.EventType, "transition %q -> %q", tc.from, tc.to)
		require.Equal(t, "mandate-1", ev.Correlation.MandateID)
		require.Equal(t, "run-1", ev.Correlation.RunID)
		require.Equal(t, "target-1", ev.Correlation.TargetID)
		require.NoError(t, ev.Validate())
	}
	_, ok := mandateLifecycleEvent(m, workspace.MandateStatusRequested, workspace.MandateStatusDenied, at)
	require.True(t, ok)
}

// ---------------------------------------------------------------------------
// API чтения (§15.3): фильтры и курсор
// ---------------------------------------------------------------------------

func newExecEventsAPI(t *testing.T) (*desktopTestServer, *execEventsTestStore) {
	t.Helper()
	// sensitivetoken — оператор с явным grant «View Sensitive Output» (§5.2):
	// только он получает сырые payload событий.
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nalicetoken:alice:operator:*\nsensitivetoken:alice:operator:*:View Sensitive Output")
	require.NoError(t, err)
	resetSensitiveAuditDedupe()
	store := &execEventsTestStore{desktopTestStore: newDesktopTestStore()}
	outbox := &desktopTestOutbox{}
	d := &desktopAPI{
		store:  store,
		events: outbox,
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	mux := http.NewServeMux()
	d.RegisterExecutionEventRoutes(mux, gate)
	server := &desktopTestServer{
		Server: httptest.NewServer(gate.Authenticate(mux)),
		api:    d,
		outbox: outbox,
	}
	t.Cleanup(server.Close)
	return server, store
}

func seedOperationEvent(t *testing.T, store *execEventsTestStore,
	eventType string, at time.Time, op execstream.OperationContext) {
	t.Helper()
	var ev execstream.ExecutionEvent
	switch eventType {
	case execstream.TypeOperationRequested:
		ev = execstream.OperationRequested(at, op, nil)
	case execstream.TypeOperationStarted:
		ev = execstream.OperationStarted(at, op, nil)
	case execstream.TypeOperationCompleted:
		ev = execstream.OperationCompleted(at, op, nil)
	case execstream.TypeOperationDenied:
		ev = execstream.OperationDenied(at, op, "denied by mandate", nil)
	default:
		t.Fatalf("unsupported seed type %s", eventType)
	}
	observed, err := ev.ToObservation(at)
	require.NoError(t, err)
	store.addEvent(observed)
}

func execEventsAPIFixture(t *testing.T) (*desktopTestServer, *execEventsTestStore) {
	t.Helper()
	server, store := newExecEventsAPI(t)
	base := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	op1 := execstream.OperationContext{
		OperationID: "op-1", Name: "shell.exec", RunID: "run-1",
		TargetID: "target-1", MandateID: "mandate-1", SessionID: "session-1",
		Actor: execstream.Actor{Type: "agent", ID: "agent-1"},
	}
	op2 := execstream.OperationContext{
		OperationID: "op-2", Name: "files.write", RunID: "run-2",
		TargetID: "target-2", MandateID: "mandate-2",
		Actor: execstream.Actor{Type: "agent", ID: "agent-2"},
	}
	seedOperationEvent(t, store, execstream.TypeOperationRequested, base, op1)
	seedOperationEvent(t, store, execstream.TypeOperationStarted, base.Add(time.Minute), op1)
	seedOperationEvent(t, store, execstream.TypeOperationCompleted, base.Add(2*time.Minute), op1)
	seedOperationEvent(t, store, execstream.TypeOperationDenied, base.Add(3*time.Minute), op2)
	return server, store
}

func TestExecutionEventsAPIFilters(t *testing.T) {
	server, _ := execEventsAPIFixture(t)

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/execution-events")
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, `"event_type":"operation.completed"`)
	require.Contains(t, body, `"events"`)

	cases := []struct {
		query string
		want  int
	}{
		{"run_id=run-1", 3},
		{"run_id=run-2", 1},
		{"target_id=target-1", 3},
		{"target_id=target-2", 1},
		{"operation_id=op-2", 1},
		{"mandate_id=mandate-1", 3},
		{"session_id=session-1", 3},
		{"session_id=session-none", 0},
		{"type=operation.completed", 1},
		{"since=2026-12-16T14:02:00Z", 2},
	}
	for _, tc := range cases {
		status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/execution-events?"+tc.query)
		require.Equal(t, http.StatusOK, status, tc.query)
		require.Equal(t, tc.want, countJSONEvents(body), tc.query)
	}

	// Плохие параметры — 400, не тихое чтение с начала.
	status, _ = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-events?type=bogus.event")
	require.Equal(t, http.StatusBadRequest, status)
	status, _ = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-events?cursor=bogus")
	require.Equal(t, http.StatusBadRequest, status)
	status, _ = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-events?since=yesterday")
	require.Equal(t, http.StatusBadRequest, status)
	status, _ = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-events?limit=9999")
	require.Equal(t, http.StatusBadRequest, status)
}

func TestExecutionEventsAPICursor(t *testing.T) {
	server, _ := execEventsAPIFixture(t)

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/execution-events?limit=2")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, 2, countJSONEvents(body))
	cursor := jsonField(t, body, "next_cursor")
	require.NotEmpty(t, cursor)

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-events?limit=2&cursor="+cursor)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, 2, countJSONEvents(body))
	// Вторая страница — продолжение без повторов первой.
	require.NotContains(t, body, "operation.requested")

	// Курсор сохраняет фильтры: события других операций не подмешиваются.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-events?run_id=run-1&limit=1")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, 1, countJSONEvents(body))
	cursor = jsonField(t, body, "next_cursor")
	require.NotEmpty(t, cursor)
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-events?run_id=run-1&limit=5&cursor="+cursor)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, 2, countJSONEvents(body))
	require.NotContains(t, body, "run-2")
}

// countJSONEvents — число событий в ответе API (без полного анмаршала).
func countJSONEvents(body string) int {
	count := 0
	for i := 0; i+17 < len(body); i++ {
		if body[i:i+13] == `"event_type":` {
			count++
		}
	}
	return count
}

func jsonField(t *testing.T, body, field string) string {
	t.Helper()
	key := `"` + field + `":"`
	start := -1
	for i := 0; i+len(key) <= len(body); i++ {
		if body[i:i+len(key)] == key {
			start = i + len(key)
			break
		}
	}
	require.GreaterOrEqual(t, start, 0, "field %s not found", field)
	end := start
	for end < len(body) && body[end] != '"' {
		end++
	}
	return body[start:end]
}

// ---------------------------------------------------------------------------
// §5.3–5.5: payload событий — чувствительное содержимое
// ---------------------------------------------------------------------------

func TestExecutionEventsPayloadRequiresSensitivePermission(t *testing.T) {
	server, store := execEventsAPIFixture(t)
	base := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	op := execstream.OperationContext{
		OperationID: "op-secret", Name: "shell.exec", RunID: "run-3",
		Actor: execstream.Actor{Type: "agent", ID: "agent-1"},
	}
	ev := execstream.OperationCompleted(base, op, map[string]any{
		"output": "token ghp_abcdefghijklmnopqrstuvwxyz123456",
	})
	observed, err := ev.ToObservation(base)
	require.NoError(t, err)
	store.addEvent(observed)

	// Без View Sensitive Output: наличие и факт события видны (View
	// Operations), payload — нет (§5.4).
	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/execution-events?run_id=run-3")
	require.Equal(t, http.StatusOK, status, body)
	require.Contains(t, body, `"event_type":"operation.completed"`)
	require.NotContains(t, body, "ghp_")
	require.NotContains(t, body, `"payload"`, "чувствительный payload опускается, метаданные остаются")
	require.Empty(t, execEventsAuditActions(store), "без отданного содержимого аудит чтения не пишется")

	// С явным grant payload отдаётся маскированным (§5.4), чтение — под
	// аудитом (§5.3).
	status, body = desktopGet(t, server, "sensitivetoken", "/v1/desktop/execution-events?run_id=run-3")
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, `"payload"`)
	require.NotContains(t, body, "ghp_abcdefghijklmnopqrstuvwxyz123456", "секреты маскируются до передачи клиенту")
	require.Contains(t, body, "redacted:github_token", "< и > экранируются JSON-кодировщиком")
	require.Equal(t, []string{"alice/sensitive_output.viewed/execution_events/run-3"}, execEventsAuditActions(store))
}

func execEventsAuditActions(store *execEventsTestStore) []string {
	store.mu.Lock()
	defer store.mu.Unlock()
	out := []string{}
	for _, audit := range store.audits {
		out = append(out, audit.actor+"/"+audit.action+"/"+audit.entityKind+"/"+audit.entityID)
	}
	return out
}

// ---------------------------------------------------------------------------
// Bounded-эмиссия и fail-closed авторизация (§2.5, §14.4)
// ---------------------------------------------------------------------------

// blockingExecSink — sink, чья Enqueue блокируется до отмены контекста:
// имитация bounded pgx pool при деградации control plane.
type blockingExecSink struct {
	entered chan struct{}
}

func (s *blockingExecSink) Enqueue(ctx context.Context, _ observation.Event) error {
	s.entered <- struct{}{}
	<-ctx.Done()
	return ctx.Err()
}

func TestEmitExecutionEventBoundedByBudget(t *testing.T) {
	sink := &blockingExecSink{entered: make(chan struct{}, 1)}
	prev := executionEventEmitBudget
	executionEventEmitBudget = 50 * time.Millisecond
	t.Cleanup(func() { executionEventEmitBudget = prev })

	op := execstream.OperationContext{
		OperationID: "op-stuck", Name: "shell.exec", RunID: "run-stuck",
		Actor: execstream.Actor{Type: "agent", ID: "agent-1"},
	}
	start := time.Now()
	emitExecutionEvent(context.Background(), sink, execstream.OperationRequested(time.Now().UTC(), op, nil))
	elapsed := time.Since(start)

	<-sink.entered // Enqueue реально выполнялся и блокировался до бюджета
	require.Less(t, elapsed, 5*time.Second, "эмиссия обязана вернуться по бюджету, а не висеть на перегруженном Postgres")
}

// hangingMandateStore — ListMandates блокируется до отмены контекста: мандаты
// лежат в Postgres, control plane деградировал.
type hangingMandateStore struct {
	mu       sync.Mutex
	mandates map[string]workspace.Mandate
}

func (f *hangingMandateStore) CreateMandate(_ context.Context, m *workspace.Mandate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mandates[m.ID] = *m
	return nil
}

func (f *hangingMandateStore) GetMandate(_ context.Context, id string) (workspace.Mandate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m, ok := f.mandates[id]; ok {
		return m, nil
	}
	return workspace.Mandate{}, workspace.ErrNotFound
}

func (f *hangingMandateStore) ListMandates(ctx context.Context, _ string, _ bool) ([]workspace.Mandate, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

var _ executionMandateStore = (*hangingMandateStore)(nil)

func TestAuthorizeExecutionTimesOutFailClosed(t *testing.T) {
	prevAuth := executionAuthorizeBudget
	executionAuthorizeBudget = 100 * time.Millisecond
	t.Cleanup(func() { executionAuthorizeBudget = prevAuth })
	prevEmit := executionEventEmitBudget
	executionEventEmitBudget = 50 * time.Millisecond
	t.Cleanup(func() { executionEventEmitBudget = prevEmit })

	SetExecutionEventSink(&blockingExecSink{entered: make(chan struct{}, 8)})
	t.Cleanup(func() { SetExecutionEventSink(nil) })

	a := executionAuthorizer{store: &hangingMandateStore{mandates: map[string]workspace.Mandate{}}}
	start := time.Now()
	_, err := a.AuthorizeExecution(context.Background(), agent.ExecutionOp{
		Actor: "alice", RunID: "run-hang", AgentID: "agent-1",
		Operation: "files.list", Path: "/tmp",
	})
	elapsed := time.Since(start)

	require.Error(t, err)
	require.Less(t, elapsed, 5*time.Second, "авторизация обязана отказать по бюджету, а не висеть до StartToClose-убийства")
	require.Contains(t, err.Error(), "authorization did not complete")
	require.Contains(t, err.Error(), "control plane degraded")
}
