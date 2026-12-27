package main

// WS-канал событий Desktop: интеграционные тесты handshake/subscribe/ack/
// resume/gap/дедуп/фильтров через httptest + websocket.Dial (образец:
// kernel/agent/browser_test.go) и unit-тесты eventCursor.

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

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// Фейковое хранилище
// ---------------------------------------------------------------------------

// fakeDesktopEventStore — desktopStore + desktopJournalReader + видимость задач.
// Намеренно НЕ реализует workosEventSweepStore: WS-тесты не запускают фоновый
// sweep (ему посвящён desktop_emit_test.go).
type fakeDesktopEventStore struct {
	mu           sync.Mutex
	tasks        map[string]*workspace.WorkTask
	participants map[string][]workspace.WorkTaskParticipant
	journal      []observation.Event
	// conversationSources — обратная привязка разговора к транспорту
	// (ConversationTransportSource): разговор → источник и его ключ.
	conversationSources map[string]fakeConversationSource
}

type fakeConversationSource struct {
	source               string
	sourceConversationID string
}

func newFakeDesktopEventStore() *fakeDesktopEventStore {
	return &fakeDesktopEventStore{
		tasks:               map[string]*workspace.WorkTask{},
		participants:        map[string][]workspace.WorkTaskParticipant{},
		conversationSources: map[string]fakeConversationSource{},
	}
}

// bindConversationSource — привязка разговора к треду транспорта.
func (f *fakeDesktopEventStore) bindConversationSource(conversationID, source, sourceConversationID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conversationSources[conversationID] = fakeConversationSource{source, sourceConversationID}
}

// ConversationTransportSource — обратная привязка (как в workspace.Store).
func (f *fakeDesktopEventStore) ConversationTransportSource(_ context.Context, conversationID string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	binding, ok := f.conversationSources[conversationID]
	if !ok {
		return "", "", workspace.ErrNotFound
	}
	return binding.source, binding.sourceConversationID, nil
}

func (f *fakeDesktopEventStore) addEvent(ev observation.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.journal = append(f.journal, ev)
}

func (f *fakeDesktopEventStore) addTask(task *workspace.WorkTask) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tasks[task.ID] = task
}

func (f *fakeDesktopEventStore) addParticipant(taskID, userID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.participants[taskID] = append(f.participants[taskID], workspace.WorkTaskParticipant{TaskID: taskID, UserID: userID})
}

// desktopJournalReader: SQL-чтение журнала (курсор — кортеж как в
// observation.EncodeCursor).

func (f *fakeDesktopEventStore) ListDesktopEvents(_ context.Context, after [4]string, types []string, limit int) ([]workspace.DesktopStreamEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if limit <= 0 {
		limit = 100
	}
	afterCursor := desktopTupleCursor(after)
	result := []workspace.DesktopStreamEvent{}
	for _, ev := range f.journal {
		if afterCursor != "" && !desktopCursorLess(afterCursor, observation.EncodeCursor(ev)) {
			continue
		}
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
		result = append(result, ev)
		if len(result) >= limit {
			break
		}
	}
	return result, nil
}

func (f *fakeDesktopEventStore) DesktopEventTail(context.Context) (workspace.DesktopStreamEvent, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.journal) == 0 {
		return workspace.DesktopStreamEvent{}, false, nil
	}
	return f.journal[len(f.journal)-1], true, nil
}

func (f *fakeDesktopEventStore) DesktopEventHead(context.Context) (workspace.DesktopStreamEvent, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.journal) == 0 {
		return workspace.DesktopStreamEvent{}, false, nil
	}
	return f.journal[0], true, nil
}

// Видимость задачи (WorkTaskFilter.where: owner, creator or participant).

func (f *fakeDesktopEventStore) GetWorkTask(_ context.Context, id string) (*workspace.WorkTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if task, ok := f.tasks[id]; ok {
		copy := *task
		return &copy, nil
	}
	return nil, workspace.ErrNotFound
}

func (f *fakeDesktopEventStore) ListWorkTaskParticipants(_ context.Context, taskID string) ([]workspace.WorkTaskParticipant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]workspace.WorkTaskParticipant{}, f.participants[taskID]...), nil
}

// Остальная поверхность desktopStore — заглушки (тесты канала событий её не
// трогают).

func (f *fakeDesktopEventStore) GetUser(context.Context, string) (workspace.User, error) {
	return workspace.User{}, nil
}
func (f *fakeDesktopEventStore) ListUsers(context.Context) ([]workspace.User, error) { return nil, nil }
func (f *fakeDesktopEventStore) ListWorkTasks(context.Context, workspace.WorkTaskFilter) ([]workspace.WorkTask, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) CreateWorkTask(context.Context, *workspace.WorkTask) error {
	return nil
}
func (f *fakeDesktopEventStore) UpdateWorkTask(context.Context, *workspace.WorkTask) error {
	return nil
}
func (f *fakeDesktopEventStore) RecordWorkTaskEvent(context.Context, *workspace.WorkTaskEvent) error {
	return nil
}
func (f *fakeDesktopEventStore) ListWorkTaskEvents(context.Context, string, int) ([]workspace.WorkTaskEvent, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) ListWorkProjects(context.Context) ([]workspace.WorkProject, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) GetWorkProject(context.Context, string) (*workspace.WorkProject, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) ListWorkInboxItems(context.Context, string, string) ([]workspace.WorkInboxItem, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) GetWorkInboxItem(context.Context, string) (*workspace.WorkInboxItem, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) CreateWorkInboxItem(context.Context, *workspace.WorkInboxItem) error {
	return nil
}
func (f *fakeDesktopEventStore) UpdateWorkInboxItem(context.Context, *workspace.WorkInboxItem) error {
	return nil
}
func (f *fakeDesktopEventStore) CreateWorkTaskBlock(context.Context, *workspace.WorkTaskBlock) error {
	return nil
}
func (f *fakeDesktopEventStore) ListWorkTaskBlocks(context.Context, string) ([]workspace.WorkTaskBlock, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) ListWorkTaskBlocksBetween(context.Context, time.Time, time.Time) ([]workspace.WorkTaskBlock, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) UpdateWorkTaskBlock(context.Context, *workspace.WorkTaskBlock) error {
	return nil
}
func (f *fakeDesktopEventStore) DeleteWorkTaskBlock(context.Context, string) error { return nil }
func (f *fakeDesktopEventStore) ListWorkspaceCalendarEvents(context.Context, string, time.Time, time.Time) ([]workspace.WorkspaceCalendarEvent, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) ListHumanRequests(context.Context, string, string, string, bool) ([]workspace.HumanRequest, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) GetHumanRequest(context.Context, string) (workspace.HumanRequest, error) {
	return workspace.HumanRequest{}, nil
}
func (f *fakeDesktopEventStore) AnswerHumanRequest(context.Context, string, string, string) (workspace.HumanRequest, bool, error) {
	return workspace.HumanRequest{}, false, nil
}
func (f *fakeDesktopEventStore) ListArtifactsVisible(context.Context, []string) ([]workspace.Artifact, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) GetArtifactRange(context.Context, string, int, int) (workspace.Artifact, error) {
	return workspace.Artifact{}, nil
}
func (f *fakeDesktopEventStore) ListArtifactVersions(context.Context, string) ([]workspace.ArtifactVersion, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) ListRunsByActor(context.Context, string, int) ([]workspace.Run, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) ListRunsByAgent(context.Context, string, int) ([]workspace.Run, error) {
	return nil, nil
}
func (f *fakeDesktopEventStore) RecordAccessAudit(context.Context, string, string, string, string, map[string]any) error {
	return nil
}

var _ desktopStore = (*fakeDesktopEventStore)(nil)

// GetWorkSession — рабочая сессия (§12 этап 1): фейк отвечает «не найдено»,
// git-активность сессии в этих тестах не проверяется.
func (*fakeDesktopEventStore) GetWorkSession(context.Context, string) (*workspace.WorkSession, error) {
	return nil, workspace.ErrNotFound
}
var _ desktopJournalReader = (*fakeDesktopEventStore)(nil)
var _ desktopTaskParticipantLister = (*fakeDesktopEventStore)(nil)

// ---------------------------------------------------------------------------
// Тестовая обвязка WS
// ---------------------------------------------------------------------------

// Тестовый бинарь: цикл WS-сессии ускорен глобально. Параметры пишутся один
// раз до старта тестов — restore в cleanup гонялся бы с живыми горутинами
// сессий (race detector), а сессии читают их каждую итерацию.
func init() {
	desktopEventPollWait = 15 * time.Millisecond
	desktopEventFlushEvery = 5 * time.Millisecond
}

func newDesktopEventsServer(t *testing.T, store *fakeDesktopEventStore, tokens string) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate(tokens)
	require.NoError(t, err)
	require.NotNil(t, gate)
	mux := http.NewServeMux()
	d := &desktopAPI{store: store, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	d.registerDesktopEventRoutes(mux, gate)
	server := httptest.NewServer(gate.Authenticate(mux))
	t.Cleanup(server.Close)
	return server
}

func dialDesktopEvents(t *testing.T, server *httptest.Server, token string) *websocket.Conn {
	t.Helper()
	url := strings.Replace(server.URL, "http://", "ws://", 1) + "/v1/desktop/events"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}},
	})
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close(websocket.StatusNormalClosure, "") })
	return conn
}

func sendDesktopMessage(t *testing.T, conn *websocket.Conn, msgType string, payload any) {
	t.Helper()
	body := map[string]any{"type": msgType}
	if payload != nil {
		body["payload"] = payload
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	require.NoError(t, wsjson.Write(ctx, conn, body))
}

func readDesktopMessage(t *testing.T, conn *websocket.Conn) (string, map[string]any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var msg struct {
		Type    string         `json:"type"`
		Payload map[string]any `json:"payload"`
	}
	require.NoError(t, wsjson.Read(ctx, conn, &msg))
	return msg.Type, msg.Payload
}

func readDesktopEvents(t *testing.T, conn *websocket.Conn) desktopEventBatch {
	t.Helper()
	msgType, payload := readDesktopMessage(t, conn)
	require.Equal(t, "events", msgType)
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	var batch desktopEventBatch
	require.NoError(t, json.Unmarshal(raw, &batch))
	return batch
}

// collectDesktopEventIDs читает пачки событий, пока не встретит untilID
// (маркёр-барьер), и возвращает все доставленные event_id по порядку.
func collectDesktopEventIDs(t *testing.T, conn *websocket.Conn, untilID string) []string {
	t.Helper()
	ids := []string{}
	for len(ids) < 50 {
		batch := readDesktopEvents(t, conn)
		for _, env := range batch.Events {
			ids = append(ids, env.EventID)
			if env.EventID == untilID {
				return ids
			}
		}
	}
	t.Fatalf("marker event %q was not delivered", untilID)
	return nil
}

func testJournalEvent(id, eventType, project, task, actor string, at time.Time) observation.Event {
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    id,
		OccurredAt: at,
		ReceivedAt: at,
		Source:     observation.Source{ID: "kernel-test", Integration: "test", Version: "1"},
		Context: observation.Context{
			Project: project,
			Task:    task,
			Actor:   observation.Actor{ID: actor, Type: "user"},
		},
		Type: eventType,
		Data: map[string]any{},
	}
}

func helloDesktop(t *testing.T, conn *websocket.Conn, version, lastCursor string) map[string]any {
	t.Helper()
	payload := map[string]any{
		"protocol_version": version,
		"client_id":        "test-client",
		"client_version":   "0.0.1",
	}
	if lastCursor != "" {
		payload["last_event_cursor"] = lastCursor
	}
	sendDesktopMessage(t, conn, "hello", payload)
	msgType, reply := readDesktopMessage(t, conn)
	require.Equal(t, "hello_ack", msgType)
	return reply
}

// ---------------------------------------------------------------------------
// Handshake
// ---------------------------------------------------------------------------

func TestDesktopEventsHelloAck(t *testing.T) {
	server := newDesktopEventsServer(t, newFakeDesktopEventStore(), "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")

	reply := helloDesktop(t, conn, desktopProtocolVersion, "")
	require.Equal(t, desktopProtocolVersion, reply["protocol_version"])
	require.Equal(t, true, reply["resume_supported"])
	require.NotEmpty(t, reply["session_id"])
}

func TestDesktopEventsHelloVersionMismatch(t *testing.T) {
	server := newDesktopEventsServer(t, newFakeDesktopEventStore(), "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")

	sendDesktopMessage(t, conn, "hello", map[string]any{
		"protocol_version": "temporality.desktop/2",
		"client_id":        "test-client",
		"client_version":   "0.0.1",
	})
	msgType, payload := readDesktopMessage(t, conn)
	require.Equal(t, "error", msgType)
	require.Equal(t, "version_mismatch", payload["code"])
	require.Equal(t, false, payload["retryable"])
	require.Contains(t, payload["message"], "server=temporality.desktop/1")

	// Соединение закрывается с кодом 1002 (как в эталонном mock-сервере).
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var msg map[string]any
	err := wsjson.Read(ctx, conn, &msg)
	require.Error(t, err)
	require.Equal(t, websocket.StatusProtocolError, websocket.CloseStatus(err))
}

// ---------------------------------------------------------------------------
// Подписка и доставка
// ---------------------------------------------------------------------------

func TestDesktopEventsSubscribeDeliversJournalEvents(t *testing.T) {
	store := newFakeDesktopEventStore()
	server := newDesktopEventsServer(t, store, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")

	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"personal"}})
	msgType, payload := readDesktopMessage(t, conn)
	require.Equal(t, "subscribed", msgType)
	topics, _ := payload["topics"].([]any)
	require.Equal(t, []any{"personal"}, topics)

	// Позиция сессии инициализируется первым поллом (свежая сессия живёт с
	// хвоста журнала) — даём циклу пройти первый проход.
	time.Sleep(10 * desktopEventPollWait)
	at := time.Now().UTC().Add(-time.Minute)
	store.addEvent(testJournalEvent("e1", "task.updated", "p1", "", "alice", at))

	batch := readDesktopEvents(t, conn)
	require.False(t, batch.Gap)
	require.NotEmpty(t, batch.Cursor)
	require.Len(t, batch.Events, 1)
	require.Equal(t, "e1", batch.Events[0].EventID)
	require.Equal(t, "task.updated", batch.Events[0].EventType)
	require.Equal(t, observation.Schema, batch.Events[0].Version)
	require.Equal(t, "test", batch.Events[0].Source.Kind)
	require.Equal(t, "kernel-test", batch.Events[0].Source.ID)

	// Курсор пачки — EncodeCursor последнего события журнала.
	require.Equal(t, observation.EncodeCursor(store.journal[0]), batch.Cursor)
}

func TestDesktopEventsResumeFromCursor(t *testing.T) {
	store := newFakeDesktopEventStore()
	base := time.Now().UTC().Add(-time.Hour)
	store.addEvent(testJournalEvent("e1", "task.created", "", "", "alice", base))
	store.addEvent(testJournalEvent("e2", "task.updated", "", "", "alice", base.Add(time.Minute)))
	store.addEvent(testJournalEvent("e3", "task.updated", "", "", "alice", base.Add(2*time.Minute)))

	server := newDesktopEventsServer(t, store, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")
	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"personal"}})
	readDesktopMessage(t, conn) // subscribed

	sendDesktopMessage(t, conn, "resume", map[string]any{"from_cursor": observation.EncodeCursor(store.journal[0])})
	batch := readDesktopEvents(t, conn)
	require.False(t, batch.Gap)
	require.Len(t, batch.Events, 2)
	require.Equal(t, "e2", batch.Events[0].EventID)
	require.Equal(t, "e3", batch.Events[1].EventID)
	require.Equal(t, observation.EncodeCursor(store.journal[2]), batch.Cursor)
}

func TestDesktopEventsHelloCursorResume(t *testing.T) {
	store := newFakeDesktopEventStore()
	base := time.Now().UTC().Add(-time.Hour)
	store.addEvent(testJournalEvent("e1", "task.created", "", "", "alice", base))
	store.addEvent(testJournalEvent("e2", "task.updated", "", "", "alice", base.Add(time.Minute)))

	server := newDesktopEventsServer(t, store, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	// hello.last_event_cursor — тот же поток чтения после курсора, что resume:
	// догоняющая пачка уходит сразу после hello_ack.
	helloDesktop(t, conn, desktopProtocolVersion, observation.EncodeCursor(store.journal[0]))

	batch := readDesktopEvents(t, conn)
	require.False(t, batch.Gap)
	require.Len(t, batch.Events, 1)
	require.Equal(t, "e2", batch.Events[0].EventID)
}

// ---------------------------------------------------------------------------
// Gap
// ---------------------------------------------------------------------------

func TestDesktopEventsGapInvalidCursor(t *testing.T) {
	store := newFakeDesktopEventStore()
	server := newDesktopEventsServer(t, store, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")

	sendDesktopMessage(t, conn, "resume", map[string]any{"from_cursor": "не-курсор!"})
	batch := readDesktopEvents(t, conn)
	require.True(t, batch.Gap)
	require.Empty(t, batch.Events)

	// После gap сессия жива: ping → pong.
	sendDesktopMessage(t, conn, "ping", nil)
	msgType, _ := readDesktopMessage(t, conn)
	require.Equal(t, "pong", msgType)
}

func TestDesktopEventsGapRetention(t *testing.T) {
	store := newFakeDesktopEventStore()
	base := time.Now().UTC().Add(-time.Hour)
	// e1 вычищен retention'ом: в журнале остались только e2+.
	stale := testJournalEvent("e1", "task.created", "", "", "alice", base)
	store.addEvent(testJournalEvent("e2", "task.updated", "", "", "alice", base.Add(time.Minute)))
	store.addEvent(testJournalEvent("e3", "task.updated", "", "", "alice", base.Add(2*time.Minute)))

	server := newDesktopEventsServer(t, store, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")

	sendDesktopMessage(t, conn, "resume", map[string]any{"from_cursor": observation.EncodeCursor(stale)})
	batch := readDesktopEvents(t, conn)
	require.True(t, batch.Gap)
	require.Empty(t, batch.Events)
	// Курсор gap-пачки — хвост журнала (он же EventCursor снимка state).
	require.Equal(t, observation.EncodeCursor(store.journal[1]), batch.Cursor)
}

// ---------------------------------------------------------------------------
// Ack: сдвиг позиции
// ---------------------------------------------------------------------------

func TestDesktopEventsAckMovesPosition(t *testing.T) {
	store := newFakeDesktopEventStore()
	server := newDesktopEventsServer(t, store, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")
	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"personal"}})
	readDesktopMessage(t, conn) // subscribed
	time.Sleep(10 * desktopEventPollWait)

	now := time.Now().UTC()
	store.addEvent(testJournalEvent("e1", "task.updated", "", "", "alice", now))
	first := readDesktopEvents(t, conn)
	require.Len(t, first.Events, 1)
	require.Equal(t, "e1", first.Events[0].EventID)

	// ack с курсором ВПЕРЕДИ позиции (клиент подтвердил снимок state):
	// позиция прыгает вперёд, промежуточные события не доставляются.
	future := observation.EncodeCursor(observation.Event{
		OccurredAt: now.Add(time.Hour),
		ReceivedAt: now.Add(time.Hour),
		Source:     observation.Source{ID: "future"},
		EventID:    "f-1",
	})
	sendDesktopMessage(t, conn, "ack", map[string]any{"cursor": future})

	store.addEvent(testJournalEvent("e2", "task.updated", "", "", "alice", now.Add(time.Minute)))
	store.addEvent(testJournalEvent("e3", "task.updated", "", "", "alice", now.Add(2*time.Hour)))
	ids := collectDesktopEventIDs(t, conn, "e3")
	require.Equal(t, []string{"e3"}, ids)
}

// ---------------------------------------------------------------------------
// Дедуп по event_id
// ---------------------------------------------------------------------------

func TestDesktopEventsDedupByID(t *testing.T) {
	store := newFakeDesktopEventStore()
	server := newDesktopEventsServer(t, store, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")
	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"personal"}})
	readDesktopMessage(t, conn) // subscribed
	time.Sleep(10 * desktopEventPollWait)

	now := time.Now().UTC()
	// Журнальный дубликат: журнал — истина, его копия доставлена.
	store.addEvent(testJournalEvent("dup-1", "task.updated", "", "", "alice", now))
	first := readDesktopEvents(t, conn)
	require.Len(t, first.Events, 1)
	require.Equal(t, "dup-1", first.Events[0].EventID)

	// bus-копия того же event_id отбрасывается (дедуп по event_id);
	// повторная публикация bus-события — тоже.
	busEvent := workosDesktopEvent("dup-1", "task.updated", "", "alice", now.Add(time.Second), map[string]any{"user_id": "alice"})
	enqueueWorkosEvent(busEvent)
	once := workosDesktopEvent("bus-1", "task.updated", "", "alice", now.Add(2*time.Second), map[string]any{"user_id": "alice"})
	enqueueWorkosEvent(once)
	enqueueWorkosEvent(once)

	// В батче ровно bus-1: оба дубликата отброшены.
	busBatch := readDesktopEvents(t, conn)
	require.Len(t, busBatch.Events, 1)
	require.Equal(t, "bus-1", busBatch.Events[0].EventID)

	// Журнальные события не скипаются дедупом (журнал — истина).
	store.addEvent(testJournalEvent("mk-1", "task.updated", "", "", "alice", now.Add(3*time.Second)))
	ids := collectDesktopEventIDs(t, conn, "mk-1")
	require.Equal(t, []string{"mk-1"}, ids)
}

// ---------------------------------------------------------------------------
// Фильтры тем и видимость
// ---------------------------------------------------------------------------

func TestDesktopEventsTopicFilter(t *testing.T) {
	store := newFakeDesktopEventStore()
	server := newDesktopEventsServer(t, store, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")
	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"calendar"}})
	readDesktopMessage(t, conn) // subscribed
	time.Sleep(10 * desktopEventPollWait)

	now := time.Now().UTC()
	store.addEvent(testJournalEvent("t-1", "task.updated", "", "", "alice", now))
	store.addEvent(testJournalEvent("c-1", "calendar.event_changed", "", "", "alice", now.Add(time.Second)))
	ids := collectDesktopEventIDs(t, conn, "c-1")
	require.Equal(t, []string{"c-1"}, ids)
}

func TestDesktopEventsProjectVisibility(t *testing.T) {
	store := newFakeDesktopEventStore()
	server := newDesktopEventsServer(t, store,
		"scopedtoken:scoped:reader:p1")
	conn := dialDesktopEvents(t, server, "scopedtoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")
	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"personal"}})
	readDesktopMessage(t, conn) // subscribed
	time.Sleep(10 * desktopEventPollWait)

	now := time.Now().UTC()
	// Проект вне principal.AllowedProjects не доставляется.
	store.addEvent(testJournalEvent("p2-1", "task.updated", "p2", "", "alice", now))
	store.addEvent(testJournalEvent("p1-1", "task.updated", "p1", "", "alice", now.Add(time.Second)))
	ids := collectDesktopEventIDs(t, conn, "p1-1")
	require.Equal(t, []string{"p1-1"}, ids)
}

func TestDesktopEventsSelfScopeUserData(t *testing.T) {
	store := newFakeDesktopEventStore()
	server := newDesktopEventsServer(t, store, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")
	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"personal"}})
	readDesktopMessage(t, conn) // subscribed
	time.Sleep(10 * desktopEventPollWait)

	now := time.Now().UTC()
	other := testJournalEvent("u-bob", "task.updated", "", "", "bob", now)
	other.Data["user_id"] = "bob"
	mine := testJournalEvent("u-alice", "task.updated", "", "", "alice", now.Add(time.Second))
	mine.Data["user_id"] = "alice"
	store.addEvent(other)
	store.addEvent(mine)
	ids := collectDesktopEventIDs(t, conn, "u-alice")
	require.Equal(t, []string{"u-alice"}, ids)
}

func TestDesktopEventsTaskVisibility(t *testing.T) {
	store := newFakeDesktopEventStore()
	store.addTask(&workspace.WorkTask{ID: "mine", OwnerID: "alice"})
	store.addTask(&workspace.WorkTask{ID: "theirs", OwnerID: "bob"})
	store.addTask(&workspace.WorkTask{ID: "shared", OwnerID: "bob", CreatedBy: "carol"})
	store.addParticipant("shared", "alice")

	server := newDesktopEventsServer(t, store, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")
	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"personal"}})
	readDesktopMessage(t, conn) // subscribed
	time.Sleep(10 * desktopEventPollWait)

	now := time.Now().UTC()
	store.addEvent(testJournalEvent("v-1", "task.updated", "", "theirs", "bob", now))
	store.addEvent(testJournalEvent("v-2", "task.updated", "", "mine", "alice", now.Add(time.Second)))
	store.addEvent(testJournalEvent("v-3", "task.updated", "", "shared", "carol", now.Add(2*time.Second)))
	ids := collectDesktopEventIDs(t, conn, "v-3")
	require.Equal(t, []string{"v-2", "v-3"}, ids)
}

// ---------------------------------------------------------------------------
// ping/pong и неизвестные сообщения
// ---------------------------------------------------------------------------

func TestDesktopEventsPingPongAndUnknown(t *testing.T) {
	server := newDesktopEventsServer(t, newFakeDesktopEventStore(), "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")

	sendDesktopMessage(t, conn, "ping", nil)
	msgType, _ := readDesktopMessage(t, conn)
	require.Equal(t, "pong", msgType)

	sendDesktopMessage(t, conn, "nonsense", map[string]any{"x": 1})
	msgType, payload := readDesktopMessage(t, conn)
	require.Equal(t, "error", msgType)
	require.Equal(t, "unknown_message", payload["code"])

	// Сессия переживает неизвестное сообщение.
	sendDesktopMessage(t, conn, "ping", nil)
	msgType, _ = readDesktopMessage(t, conn)
	require.Equal(t, "pong", msgType)
}

// ---------------------------------------------------------------------------
// eventCursor
// ---------------------------------------------------------------------------

func TestDesktopEventCursorTail(t *testing.T) {
	store := newFakeDesktopEventStore()
	d := &desktopAPI{store: store, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	require.Equal(t, "", d.eventCursor())

	base := time.Now().UTC().Add(-time.Hour)
	e1 := testJournalEvent("e1", "task.updated", "", "", "alice", base)
	e2 := testJournalEvent("e2", "task.updated", "", "", "alice", base.Add(time.Minute))
	store.addEvent(e1)
	store.addEvent(e2)
	require.Equal(t, observation.EncodeCursor(e2), d.eventCursor())
}
