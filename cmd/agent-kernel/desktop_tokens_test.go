package main

// Тесты живого потока токенов desktop WS (сообщение token_stream): сессия
// встаёт на TokenBus по событию с context.run, ретранслирует накопленный текст
// хода и отписывается по терминалу/событию done шины. События вне фильтра
// сессии шину не подряжают (чужие раны не ретранслируются).

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/controlplane"
	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// newDesktopTokenEventsServer — сервер WS-событий с подключённой шиной токенов.
func newDesktopTokenEventsServer(t *testing.T, store *fakeDesktopEventStore, bus *kernelagent.TokenBus, gateTokens string) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate(gateTokens)
	require.NoError(t, err)
	mux := http.NewServeMux()
	d := &desktopAPI{store: store, tokens: bus, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	d.registerDesktopEventRoutes(mux, gate)
	server := httptest.NewServer(gate.Authenticate(mux))
	t.Cleanup(server.Close)
	return server
}

func readDesktopTokenStream(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()
	msgType, payload := readDesktopMessage(t, conn)
	require.Equal(t, "token_stream", msgType)
	for _, key := range []string{"run_id", "task_id", "turn", "kind", "text", "reasoning", "tool", "args"} {
		require.Contains(t, payload, key, "контракт token_stream несёт все поля")
	}
	return payload
}

// requireDesktopSilent проверяет, что в канале нет ни одного сообщения.
func requireDesktopSilent(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	var msg map[string]any
	err := wsjson.Read(ctx, conn, &msg)
	require.Error(t, err, "ожидалась тишина, пришло сообщение %v", msg)
}

func desktopTokenTestEvent(id, eventType, runID, task, actor string, at time.Time) observation.Event {
	ev := testJournalEvent(id, eventType, "p1", task, actor, at)
	ev.Context.Run = runID
	return ev
}

// ---------------------------------------------------------------------------
// Ретрансляция и отписка
// ---------------------------------------------------------------------------

func TestDesktopEventsTokenStreamRelayAndUnsubscribe(t *testing.T) {
	store := newFakeDesktopEventStore()
	bus := kernelagent.NewTokenBus()
	server := newDesktopTokenEventsServer(t, store, bus, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")
	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"agents"}})
	readDesktopMessage(t, conn) // subscribed
	time.Sleep(10 * desktopEventPollWait)

	// Точка подписки: проходящее фильтр событие с context.run.
	now := time.Now().UTC()
	store.addEvent(desktopTokenTestEvent("run-start", "run.started", "run-1", "", "alice", now))
	collectDesktopEventIDs(t, conn, "run-start")

	bus.Publish("run-1", 1, "Привет", "тихо")
	payload := readDesktopTokenStream(t, conn)
	require.Equal(t, "run-1", payload["run_id"])
	require.Equal(t, "", payload["task_id"])
	require.Equal(t, float64(1), payload["turn"])
	require.Equal(t, "delta", payload["kind"])
	require.Equal(t, "Привет", payload["text"])
	require.Equal(t, "тихо", payload["reasoning"])

	// Каждое сообщение несёт НАКОПЛЕННЫЙ текст хода — UI заменяет текст.
	bus.Publish("run-1", 1, ", мир", "")
	payload = readDesktopTokenStream(t, conn)
	require.Equal(t, "delta", payload["kind"])
	require.Equal(t, "Привет, мир", payload["text"])
	require.Equal(t, "тихо", payload["reasoning"])

	// Терминал рана с тем же context.run снимает подписку.
	store.addEvent(desktopTokenTestEvent("run-done", "run.completed", "run-1", "", "alice", now.Add(time.Minute)))
	collectDesktopEventIDs(t, conn, "run-done")

	bus.Publish("run-1", 2, "X", "")
	requireDesktopSilent(t, conn)
}

func TestDesktopEventsTokenStreamDoneTerminatesStream(t *testing.T) {
	store := newFakeDesktopEventStore()
	bus := kernelagent.NewTokenBus()
	server := newDesktopTokenEventsServer(t, store, bus, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")
	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"agents"}})
	readDesktopMessage(t, conn) // subscribed
	time.Sleep(10 * desktopEventPollWait)

	now := time.Now().UTC()
	store.addEvent(desktopTokenTestEvent("run-start", "run.started", "run-2", "", "alice", now))
	collectDesktopEventIDs(t, conn, "run-start")

	bus.Publish("run-2", 1, "Итог", "")
	payload := readDesktopTokenStream(t, conn)
	require.Equal(t, "Итог", payload["text"])

	// done шины — терминатор потока: накопленный текст сохраняется в нём.
	bus.Close("run-2")
	payload = readDesktopTokenStream(t, conn)
	require.Equal(t, "done", payload["kind"])
	require.Equal(t, "Итог", payload["text"])

	// Оживление закрытого рана публикацией не поднимает снятую подписку.
	bus.Publish("run-2", 2, "X", "")
	requireDesktopSilent(t, conn)
}

// ---------------------------------------------------------------------------
// Фильтрация
// ---------------------------------------------------------------------------

func TestDesktopEventsTokenStreamHiddenRunNotRelayed(t *testing.T) {
	store := newFakeDesktopEventStore()
	store.addTask(&workspace.WorkTask{ID: "mine", OwnerID: "alice"})
	store.addTask(&workspace.WorkTask{ID: "theirs", OwnerID: "bob"})
	bus := kernelagent.NewTokenBus()
	server := newDesktopTokenEventsServer(t, store, bus, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")
	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"agents"}})
	readDesktopMessage(t, conn) // subscribed
	time.Sleep(10 * desktopEventPollWait)

	now := time.Now().UTC()
	mine := desktopTokenTestEvent("e-mine", "tool.started", "r-mine", "mine", "alice", now)
	theirs := desktopTokenTestEvent("e-theirs", "tool.started", "r-theirs", "theirs", "bob", now.Add(time.Second))
	store.addEvent(mine)
	store.addEvent(theirs)
	ids := collectDesktopEventIDs(t, conn, "e-mine")
	require.Equal(t, []string{"e-mine"}, ids, "событие чужой задачи не проходит фильтр сессии")

	bus.Publish("r-mine", 1, "своё", "")
	bus.Publish("r-theirs", 1, "чужое", "")

	payload := readDesktopTokenStream(t, conn)
	require.Equal(t, "r-mine", payload["run_id"])
	require.Equal(t, "своё", payload["text"])
	// Чужой ран не подряжен: второй token_stream не приходит.
	requireDesktopSilent(t, conn)
}

// ---------------------------------------------------------------------------
// Основной путь: conversation-ход (POST /v1/desktop/messages)
// ---------------------------------------------------------------------------

func TestDesktopEventsTokenStreamConversationTurn(t *testing.T) {
	store := newFakeDesktopEventStore()
	bus := kernelagent.NewTokenBus()
	server := newDesktopTokenEventsServer(t, store, bus, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")
	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"agents"}})
	readDesktopMessage(t, conn) // subscribed
	time.Sleep(10 * desktopEventPollWait)

	// Разговор привязан к треду десктопа — поток обязан нести его id в task_id,
	// иначе клиент не может связать токены со своим диалогом и отбрасывает их.
	store.bindConversationSource("conv-1", "desktop", "task:at-1")

	// Ход шлёт turn.* с context.run = ключ потока токенов (webTurnDispatcher).
	tokenKey := conversationTokenStreamKey("conv-1", "dm-1")
	now := time.Now().UTC()
	started := desktopTokenTestEvent("turn-start", "turn.started", tokenKey, "", "alice", now)
	started.Data["conversation_id"] = "conv-1"
	started.Data["message_id"] = "dm-1"
	store.addEvent(started)
	collectDesktopEventIDs(t, conn, "turn-start")

	bus.Publish(tokenKey, 1, "Ответ модели", "размышление")
	payload := readDesktopTokenStream(t, conn)
	require.Equal(t, tokenKey, payload["run_id"])
	require.Equal(t, "at-1", payload["task_id"], "поток несёт id треда десктопа, а не пустую строку")
	require.Equal(t, "delta", payload["kind"])
	require.Equal(t, "Ответ модели", payload["text"])
	require.Equal(t, "размышление", payload["reasoning"])

	completed := desktopTokenTestEvent("turn-done", "turn.completed", tokenKey, "", "alice", now.Add(time.Minute))
	completed.Data["conversation_id"] = "conv-1"
	completed.Data["message_id"] = "dm-1"
	store.addEvent(completed)
	collectDesktopEventIDs(t, conn, "turn-done")

	bus.Publish(tokenKey, 2, "X", "")
	requireDesktopSilent(t, conn)
}

func TestDesktopEventsTokenStreamDerivesConversationKey(t *testing.T) {
	store := newFakeDesktopEventStore()
	bus := kernelagent.NewTokenBus()
	server := newDesktopTokenEventsServer(t, store, bus, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")
	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"agents"}})
	readDesktopMessage(t, conn) // subscribed
	time.Sleep(10 * desktopEventPollWait)

	// Старые записи turn.* без context.run: ключ потока выводится из
	// conversation_id + message_id события.
	tokenKey := conversationTokenStreamKey("conv-2", "dm-2")
	now := time.Now().UTC()
	started := desktopTokenTestEvent("turn-start", "turn.started", "", "", "alice", now)
	started.Data["conversation_id"] = "conv-2"
	started.Data["message_id"] = "dm-2"
	store.addEvent(started)
	collectDesktopEventIDs(t, conn, "turn-start")

	bus.Publish(tokenKey, 1, "Дедукция", "")
	payload := readDesktopTokenStream(t, conn)
	require.Equal(t, tokenKey, payload["run_id"])
	require.Equal(t, "Дедукция", payload["text"])
}
