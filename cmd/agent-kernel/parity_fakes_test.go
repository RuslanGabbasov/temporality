package main

// Фейки parity-тестов серверной семантики (docs/web-desktop-parity-audit.md,
// docs/canonical-interaction-contract.md). Существующие фейки пакета
// (desktop_fakes_test.go, desktop_hitl_test.go) переиспользуются как есть:
// desktopTestStore, newDesktopTestServer, desktopPost, desktopSeedHitl,
// desktopTestOutbox, desktopEventStub, а также WS-обвязка desktop_events_test.go
// (fakeDesktopEventStore, newDesktopEventsServer, dialDesktopEvents,
// helloDesktop, testJournalEvent). Здесь — только новые фейки:

//   - parityRaceStore: гонка «строка закрылась между проверкой и записью»
//     HITL-решения (serveHitlDecision, ветка !transitioned);
//   - parityNudgeStore/Journal/Signaler: самодостаточные фейки POST
//     /v1/agent/runs/{runID}/nudge (nudgeDeps), фиксирующие, что продолжение
//     не создаёт Run и не пишет в журнал.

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
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// HITL: гонка закрытия строки
// ---------------------------------------------------------------------------

// parityRaceStore моделирует конкурентного писателя: когда обработчик решения
// доходит до AnswerHumanRequest, строка УЖЕ отвечена другим писателем
// (winner), перехода нет (transitioned=false) — та же семантика, что у
// workspace.Store.AnswerHumanRequest.
type parityRaceStore struct {
	*desktopTestStore
	winner string
}

var _ desktopStore = (*parityRaceStore)(nil)

// GetWorkSession — рабочая сессия (§12 этап 1): фейк отвечает «не найдено»,
// git-активность сессии в этих тестах не проверяется.
func (*parityRaceStore) GetWorkSession(context.Context, string) (*workspace.WorkSession, error) {
	return nil, workspace.ErrNotFound
}

func (s *parityRaceStore) AnswerHumanRequest(_ context.Context, id, response, answeredBy string) (workspace.HumanRequest, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.human[id]
	if !ok {
		return workspace.HumanRequest{}, false, workspace.ErrNotFound
	}
	// Строка закрылась конкурентным писателем — его ответ итоговый.
	now := time.Now().UTC()
	row.Status = workspace.HumanStatusAnswered
	row.Response = s.winner
	row.AnsweredBy = "bob"
	row.AnsweredAt = &now
	s.human[id] = row
	_ = response
	_ = answeredBy
	return row, false, nil
}

// parityDesktopServer — тот же сервер, что newDesktopTestServerWith, но с
// desktopStore-интерфейсом вместо конкретного фейка (нужен parityRaceStore).
func parityDesktopServer(t *testing.T, store desktopStore) *desktopTestServer {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nalicetoken:alice:operator:*\nbobtoken:bob:writer:*")
	require.NoError(t, err)
	outbox := &desktopTestOutbox{}
	d := &desktopAPI{
		store:  store,
		events: outbox,
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	d.nodes.init()
	mux := http.NewServeMux()
	d.registerDesktopHitlRoutes(mux, gate)
	server := &desktopTestServer{
		Server: httptest.NewServer(gate.Authenticate(mux)),
		api:    d,
		outbox: outbox,
	}
	t.Cleanup(server.Close)
	return server
}

// ---------------------------------------------------------------------------
// Nudge (continue_run): фейки nudgeDeps
// ---------------------------------------------------------------------------

// parityNudgeStore — nudgeStore: авторитетный резолв source рана из «журнала»,
// терминальные статусы и guard settle. Новые раны не создаются никогда —
// поверхность nudgeStore их не содержит (контракт continue_run).
type parityNudgeStore struct {
	mu        sync.Mutex
	source    string
	sourceErr error
	terminal  map[string]string
	settled   []string
	taskOf    map[string]string
}

func (s *parityNudgeStore) RunSourceID(_ context.Context, project, runID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sourceErr != nil {
		return "", s.sourceErr
	}
	return s.source, nil
}

func (s *parityNudgeStore) RunTerminalStatuses(_ context.Context, runIDs []string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(runIDs))
	for _, id := range runIDs {
		if status, ok := s.terminal[id]; ok && status != "" {
			out[id] = status
		}
	}
	return out, nil
}

func (s *parityNudgeStore) SettleRunCancelled(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settled = append(s.settled, id)
	return nil
}

func (s *parityNudgeStore) GetRun(_ context.Context, id string) (workspace.Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return workspace.Run{ID: id, TaskID: s.taskOf[id]}, nil
}

// parityNudgeJournal — дурable-журнал heal-пути: фиксирует терминальные события.
type parityNudgeJournal struct {
	mu     sync.Mutex
	events []observation.Event
}

func (j *parityNudgeJournal) Enqueue(_ context.Context, event observation.Event) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.events = append(j.events, event)
	return nil
}

func (j *parityNudgeJournal) all() []observation.Event {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]observation.Event{}, j.events...)
}

// parityNudgeSignaler — фиксирует сигналы существующему workflow (и только им:
// создание ранов этой поверхности не существует).
type parityNudgeSignaler struct {
	mu    sync.Mutex
	err   error
	calls []parityNudgeCall
}

type parityNudgeCall struct {
	workflowID string
	signalName string
	turn       int
}

func (s *parityNudgeSignaler) SignalWorkflow(_ context.Context, workflowID, _ string, signalName string, arg any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	nudge, _ := arg.(agent.Nudge)
	s.calls = append(s.calls, parityNudgeCall{workflowID: workflowID, signalName: signalName, turn: nudge.Turn})
	return s.err
}

func (s *parityNudgeSignaler) all() []parityNudgeCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]parityNudgeCall{}, s.calls...)
}

// parityNudgeServer монтирует продакшен-маршрут registerNudgeRoute тем же
// способом, что main: реальный RBAC gate, фейки за интерфейсами.
func parityNudgeServer(t *testing.T, store *parityNudgeStore, journal *parityNudgeJournal, signaler *parityNudgeSignaler) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("admintoken:admin:admin:*\nreadertoken:reader:reader:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	registerNudgeRoute(mux, nudgeDeps{
		gate:     gate,
		store:    store,
		journal:  journal,
		signaler: signaler,
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	server := httptest.NewServer(gate.Authenticate(mux))
	t.Cleanup(server.Close)
	return server
}

// parityNudgePost шлёт nudge указанному рану и возвращает статус и JSON-тело.
func parityNudgePost(t *testing.T, server *httptest.Server, token, runID, query, body string) (int, map[string]any) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, server.URL+"/v1/agent/runs/"+runID+"/nudge"+query, strings.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(raw, &payload), "response must be JSON: %s", string(raw))
	return response.StatusCode, payload
}

// ---------------------------------------------------------------------------
// Журнал: события для observation/memory
// ---------------------------------------------------------------------------

// parityJournalEvent — валидное событие журнала (Schema/Source/EventID
// обязательны — Event.Validate) с явным ReceivedAt: курсор кодирует оба
// момента, нулевой ReceivedAt ломал бы DecodeCursor.
func parityJournalEvent(eventID, eventType, runID string, at time.Time) observation.Event {
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    eventID,
		OccurredAt: at,
		ReceivedAt: at,
		Source:     observation.Source{ID: "kernel-test", Integration: "test", Version: "1"},
		Context:    observation.Context{Project: "proj-1", Run: runID, Actor: observation.Actor{ID: "alice", Type: "human"}},
		Type:       eventType,
		Data:       map[string]any{},
	}
}
