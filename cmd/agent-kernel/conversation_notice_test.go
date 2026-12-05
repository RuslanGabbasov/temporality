package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

// noticeTestStore is the conversation test store for the one-way notice
// pipeline: the runtime-first conversation surface plus the ask/notice
// queue probes the ingress consults before bouncing a thread reply.
// GetRun/GetTask disambiguate the two embedded fakes — the conversation
// store wins (both grew task-runtime rows for the task-control routes).
func (s *noticeTestStore) GetRun(ctx context.Context, id string) (workspace.Run, error) {
	return s.memoryConversationStore.GetRun(ctx, id)
}

func (s *noticeTestStore) GetTask(ctx context.Context, id string) (workspace.Task, error) {
	return s.memoryConversationStore.GetTask(ctx, id)
}

type noticeTestStore struct {
	*fakeInboundStore
	*memoryConversationStore
	outbox map[string]workspace.ConversationOutboxEvent

	mu             sync.Mutex
	leads          []string
	asks           map[string]workspace.HumanRequest // owner + "\x00" + reply event id
	pendingNotices []matrixNoticeProbe
}

type matrixNoticeProbe struct {
	OwnerID string
	RoomID  string
	BotID   string
}

func newNoticeTestStore(users []workspace.User) *noticeTestStore {
	return &noticeTestStore{
		fakeInboundStore:        &fakeInboundStore{users: users},
		memoryConversationStore: newMemoryConversationStore(),
		outbox:                  map[string]workspace.ConversationOutboxEvent{},
		asks:                    map[string]workspace.HumanRequest{},
	}
}

func (s *noticeTestStore) EnqueueConversationOutboxEvent(_ context.Context, event *workspace.ConversationOutboxEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	event.Status = "pending"
	s.outbox[event.ID] = *event
	return nil
}

func (s *noticeTestStore) AppendConversationMessageWithOutbox(ctx context.Context, message *workspace.ConversationMessage, event *workspace.ConversationOutboxEvent) (workspace.ConversationMessage, bool, error) {
	stored, duplicate, err := s.AppendConversationMessage(ctx, message)
	if err == nil && !duplicate && event != nil {
		s.mu.Lock()
		event.Status = "pending"
		event.ConversationID = message.ConversationID
		s.outbox[event.ID] = *event
		s.mu.Unlock()
	}
	return stored, duplicate, err
}

func (s *noticeTestStore) FindConversationMessageBySource(_ context.Context, org, source, eventID string) (workspace.ConversationMessage, error) {
	s.memoryConversationStore.mu.Lock()
	defer s.memoryConversationStore.mu.Unlock()
	for _, messages := range s.messages {
		for _, message := range messages {
			if message.OrganizationID == org && message.Source == source && message.SourceMessageID == eventID {
				return message, nil
			}
		}
	}
	return workspace.ConversationMessage{}, workspace.ErrNotFound
}

func (s *noticeTestStore) AttachConversationLead(_ context.Context, conversationID, agentID, projectID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leads = append(s.leads, conversationID+"|"+agentID+"|"+projectID)
	return nil
}

func (s *noticeTestStore) FindConversationTaskByRunID(_ context.Context, runID string) (workspace.ConversationTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, tasks := range s.tasks {
		for _, task := range tasks {
			if task.RunID == runID {
				return task, nil
			}
		}
	}
	return workspace.ConversationTask{}, workspace.ErrNotFound
}

func (s *noticeTestStore) LinkConversationTask(_ context.Context, conversationID, originMessageID, taskID, runID, projectID, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks[conversationID] = append(s.tasks[conversationID], workspace.ConversationTask{
		ConversationID: conversationID, OriginMessageID: originMessageID,
		TaskID: taskID, RunID: runID, ProjectID: projectID, Status: status,
	})
	return nil
}

func (s *noticeTestStore) setAsk(owner, replyEvent string, ask workspace.HumanRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asks[owner+"\x00"+replyEvent] = ask
}

func (s *noticeTestStore) FindMatrixHumanRequestByEvent(_ context.Context, owner, eventID string) (workspace.HumanRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ask, ok := s.asks[owner+"\x00"+eventID]; ok {
		return ask, nil
	}
	return workspace.HumanRequest{}, workspace.ErrNotFound
}

func (s *noticeTestStore) ListOpenMatrixHumanRequests(context.Context, string, string, string) ([]workspace.HumanRequest, error) {
	return nil, nil
}

func (s *noticeTestStore) HasQueuedMatrixQuestion(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func (s *noticeTestStore) setPendingNotice(probe matrixNoticeProbe) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pendingNotices = append(s.pendingNotices, probe)
}

func (s *noticeTestStore) clearPendingNotices() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pendingNotices = nil
}

func (s *noticeTestStore) HasQueuedMatrixNotice(_ context.Context, owner, room, bot string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, probe := range s.pendingNotices {
		if probe.OwnerID == owner && probe.RoomID == room && probe.BotID == bot {
			return true, nil
		}
	}
	return false, nil
}

func noticeThreadEvent(id, root, body string) map[string]any {
	event := matrixTextEvent(id, "!r1:hs", "@sergey:hs", body)
	event["content"].(map[string]any)["m.relates_to"] = map[string]any{
		"rel_type": "m.thread", "event_id": root,
	}
	return event
}

func noticeOrigin(root string) matrixConversationOrigin {
	return matrixConversationOrigin{RoomID: "!r1:hs", BotID: "@bot:hs", RootEventID: root}
}

// TestEnqueueMatrixThreadNotice: the notice rides the thread's outbound
// queue with the transaction id as the idempotent event id; a thread whose
// conversation row is missing still enqueues (the delivery handler registers
// the talk), and an origin mismatch is a conflict, not a silent drop.
func TestEnqueueMatrixThreadNotice(t *testing.T) {
	ctx := context.Background()
	store := newNoticeTestStore(nil)
	origin := noticeOrigin("$root")
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{
		ID: origin.conversationID(), OwnerID: "sergey", OrganizationID: "org-1", Metadata: mustRawJSON(t, origin),
	}))
	thread := agent.MatrixHumanThread{ConversationID: origin.conversationID(), RoomID: origin.RoomID, RootEventID: origin.RootEventID, BotID: origin.BotID, OwnerID: "sergey"}
	request := agent.NotifyChannelRequest{Project: "repo-a", RunID: "run-1", AgentID: "agent-1", OperationID: "run-1/turn/02/notify-1"}

	require.NoError(t, enqueueMatrixThreadNotice(ctx, store, thread, request, "@sergey:hs", "текст уведомления", "temporality-notify-a1"))
	event, ok := store.outbox["temporality-notify-a1"]
	require.True(t, ok, "notice queued by its transaction id")
	require.Equal(t, origin.conversationID(), event.ConversationID)
	require.Equal(t, "org-1", event.OrganizationID)
	var payload conversationMessagePayload
	require.NoError(t, json.Unmarshal(event.Payload, &payload))
	require.True(t, payload.Notice)
	require.Equal(t, "repo-a", payload.NoticeProject)
	require.Equal(t, "agent-1", payload.NoticeAgentID)
	require.Equal(t, "run-1", payload.NoticeRunID)
	require.Equal(t, "!r1:hs", payload.Address)
	require.Equal(t, "$root", payload.Thread)
	require.Equal(t, "@sergey:hs", payload.MatrixSender)

	// Повтор с тем же txn id не создаёт вторую доставку.
	require.NoError(t, enqueueMatrixThreadNotice(ctx, store, thread, request, "@sergey:hs", "текст уведомления", "temporality-notify-a1"))
	require.Len(t, store.outbox, 1)

	// Тред без строки разговора всё равно ставится: корень известен, строку
	// дозарегистрирует обработчик доставки.
	orphan := thread
	orphan.ConversationID = "conv-missing"
	orphan.RootEventID = "$legacy"
	require.NoError(t, enqueueMatrixThreadNotice(ctx, store, orphan, request, "@sergey:hs", "текст", "temporality-notify-b1"))
	event, ok = store.outbox["temporality-notify-b1"]
	require.True(t, ok)
	require.Empty(t, event.ConversationID, "неизвестный разговор не пишется в событие")

	// Несовпадение origin существующего разговора — конфликт.
	wrong := thread
	wrong.RootEventID = "$other"
	require.ErrorIs(t, enqueueMatrixThreadNotice(ctx, store, wrong, request, "@sergey:hs", "текст", "temporality-notify-c1"), workspace.ErrConflict)
}

// TestMatrixNoticeRegistersUnregisteredThread: delivering the notice creates
// the conversation row rooted at the thread, pins the receipt message and
// stamps the lead voice — so a reply in the thread resolves.
func TestMatrixNoticeRegistersUnregisteredThread(t *testing.T) {
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, &sent)
	store := newNoticeTestStore([]workspace.User{{
		ID: "sergey", Name: "Сергей",
		Channels: []workspace.UserChannel{{Type: "matrix", Address: "!r1:hs", SenderID: "@sergey:hs", Enabled: true}},
	}})
	loop := newInboundLoop(t, server, store.fakeInboundStore, &recordedSignal{})
	loop.store = store

	origin := noticeOrigin("$legacy-root")
	payload := conversationMessagePayload{
		Text: "Готово: отчёт собран", Channel: "matrix", Address: origin.RoomID, Thread: origin.RootEventID,
		MatrixBotID: origin.BotID, MatrixOwnerID: "sergey", MatrixSender: "@sergey:hs",
		MatrixTransactionID: "temporality-notify-r1", Notice: true,
		NoticeProject: "repo-a", NoticeAgentID: "agent-1", NoticeRunID: "run-9",
	}
	store.tasks["conv-other"] = []workspace.ConversationTask{{ConversationID: "conv-other", TaskID: "task-1", RunID: "run-9", ProjectID: "repo-a", Status: "active"}}

	step, err := loop.deliverMatrixNotice(context.Background(), payload)
	require.NoError(t, err)
	require.Equal(t, outboxDone, step)

	conversation, err := store.GetConversation(context.Background(), origin.conversationID())
	require.NoError(t, err, "unregistered thread registered by the receipt")
	require.Equal(t, "sergey", conversation.OwnerID)
	var saved matrixConversationOrigin
	require.NoError(t, json.Unmarshal(conversation.Metadata, &saved))
	require.Equal(t, origin, saved)

	receipt := "$temporality-event-" + payload.MatrixTransactionID
	messages := store.messages[origin.conversationID()]
	require.Len(t, messages, 1)
	require.Equal(t, receipt, messages[0].SourceMessageID)
	require.Equal(t, origin.RootEventID, messages[0].SourceThreadID)
	require.Equal(t, "agent", messages[0].SenderType)
	require.Equal(t, "agent-1", messages[0].SenderID)
	var content map[string]string
	require.NoError(t, json.Unmarshal(messages[0].Content, &content))
	require.Contains(t, content["text"], "отчёт собран")

	require.Equal(t, []string{origin.conversationID() + "|agent-1|repo-a"}, store.leads)
	linked := store.tasks[origin.conversationID()]
	require.Len(t, linked, 1)
	require.Equal(t, "task-1", linked[0].TaskID)
	require.Equal(t, receipt, linked[0].OriginMessageID)
}

// TestMatrixThreadReplyWaitsForNoticeDelivery: a reply typed into a thread
// whose conversation is not registered yet parks (no rejection, message not
// consumed) while the notice is still in flight, and lands once the receipt
// registered the talk.
func TestMatrixThreadReplyWaitsForNoticeDelivery(t *testing.T) {
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", []any{
		noticeThreadEvent("$reply-1", "$notice-root", "а что именно собрано?"),
	}, &sent)
	store := newNoticeTestStore([]workspace.User{{
		ID: "sergey", Name: "Сергей",
		Channels: []workspace.UserChannel{{Type: "matrix", Address: "!r1:hs", SenderID: "@sergey:hs", Enabled: true}},
	}})
	loop := newInboundLoop(t, server, store.fakeInboundStore, &recordedSignal{})
	loop.store = store
	origin := noticeOrigin("$notice-root")

	// Уведомление ещё летит: парковка вместо отказа (незавершённый батч —
	// курсор ждёт следующего опроса).
	store.setPendingNotice(matrixNoticeProbe{OwnerID: "sergey", RoomID: origin.RoomID, BotID: origin.BotID})
	for range 2 {
		_, err := loop.cycle(context.Background())
		require.ErrorContains(t, err, "cursor retained for retry", "parked batch keeps the cursor")
	}
	for _, body := range sent.all() {
		require.NotEqual(t, matrixUnknownThread, body, "parked reply must not bounce")
	}
	_, err := store.GetConversation(context.Background(), origin.conversationID())
	require.ErrorIs(t, err, workspace.ErrNotFound)

	// Доставка состоялась: подтверждение регистрирует тред, парковка снята —
	// та же реплика принимается уже из очереди Matrix.
	store.clearPendingNotices()
	step, err := loop.deliverMatrixNotice(context.Background(), conversationMessagePayload{
		Text: "Готово: отчёт собран", Channel: "matrix", Address: origin.RoomID, Thread: origin.RootEventID,
		MatrixBotID: origin.BotID, MatrixOwnerID: "sergey", MatrixSender: "@sergey:hs",
		MatrixTransactionID: "temporality-notify-root", Notice: true,
		NoticeProject: "repo-a", NoticeAgentID: "agent-1",
	})
	require.NoError(t, err)
	require.Equal(t, outboxDone, step)

	for range 2 {
		_, err := loop.cycle(context.Background())
		require.NoError(t, err)
	}
	messages := store.messages[origin.conversationID()]
	require.Len(t, messages, 2, "уведомление и принятая реплика")
	require.Equal(t, "$reply-1", messages[1].SourceMessageID)
	require.Equal(t, "human", messages[1].SenderType)
}

// TestMatrixPendingReplyReconcilesToNoticeReceipt: a reply parked against an
// in-flight notice reconciles after delivery through the receipt in
// conversation_message — no ask row involved.
func TestMatrixPendingReplyReconcilesToNoticeReceipt(t *testing.T) {
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, &sent)
	store := newNoticeTestStore([]workspace.User{{
		ID: "sergey", Name: "Сергей",
		Channels: []workspace.UserChannel{{Type: "matrix", Address: "!r1:hs", SenderID: "@sergey:hs", Enabled: true}},
	}})
	loop := newInboundLoop(t, server, store.fakeInboundStore, &recordedSignal{})
	loop.store = store
	loop.selfID = "@bot:hs"
	origin := noticeOrigin("$notice1")
	ctx := context.Background()

	// Доставка состоялась до reconcile: разговор зарегистрирован, подтверждение в базе.
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{ID: origin.conversationID(), OwnerID: "sergey", Metadata: mustRawJSON(t, origin)}))
	receiptSource := matrixThreadSource("@bot:hs", origin.RoomID)
	_, _, err := store.AppendConversationMessage(ctx, &workspace.ConversationMessage{
		ID: "msg-receipt", ConversationID: origin.conversationID(),
		SenderType: "agent", SenderID: "agent-1", Content: []byte(`{"text":"Готово"}`),
		Status: "completed", Source: receiptSource, SourceMessageID: "$notice1", SourceThreadID: "$notice1",
	})
	require.NoError(t, err)

	payload, err := json.Marshal(matrixPendingReply{BotID: "@bot:hs", OwnerID: "sergey", Message: agent.InboundMessage{
		ID: "$r1", Channel: "matrix", ChatID: origin.RoomID, Sender: "@sergey:hs", ReplyTo: "$notice1", Text: "а что именно?",
	}})
	require.NoError(t, err)
	step, err := loop.reconcileMatrixPendingReply(ctx, workspace.ConversationOutboxEvent{ID: "pending-1", CreatedAt: time.Now(), Payload: payload}, matrixPendingReply{
		BotID: "@bot:hs", OwnerID: "sergey",
		Message: agent.InboundMessage{ID: "$r1", Channel: "matrix", ChatID: origin.RoomID, Sender: "@sergey:hs", ReplyTo: "$notice1", Text: "а что именно?"},
	})
	require.NoError(t, err)
	require.Equal(t, outboxDone, step)

	messages := store.messages[origin.conversationID()]
	require.Len(t, messages, 2, "подтверждение и принятый reply")
	require.Equal(t, "$r1", messages[1].SourceMessageID)
	require.Equal(t, "$notice1", messages[1].SourceThreadID)
}

// TestMatrixPendingReplyWaitsForNoticeQueue: while the targeted notice is
// still queued the parked reply requeues instead of bouncing.
func TestMatrixPendingReplyWaitsForNoticeQueue(t *testing.T) {
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, &sent)
	store := newNoticeTestStore([]workspace.User{{
		ID: "sergey", Name: "Сергей",
		Channels: []workspace.UserChannel{{Type: "matrix", Address: "!r1:hs", SenderID: "@sergey:hs", Enabled: true}},
	}})
	loop := newInboundLoop(t, server, store.fakeInboundStore, &recordedSignal{})
	loop.store = store
	loop.selfID = "@bot:hs"
	store.setPendingNotice(matrixNoticeProbe{OwnerID: "sergey", RoomID: "!r1:hs", BotID: "@bot:hs"})

	message := agent.InboundMessage{ID: "$r2", Channel: "matrix", ChatID: "!r1:hs", Sender: "@sergey:hs", ReplyTo: "$notice1", Text: "а что именно?"}
	payload, err := json.Marshal(matrixPendingReply{BotID: "@bot:hs", OwnerID: "sergey", Message: message})
	require.NoError(t, err)
	step, err := loop.reconcileMatrixPendingReply(context.Background(), workspace.ConversationOutboxEvent{ID: "pending-2", CreatedAt: time.Now(), Payload: payload}, matrixPendingReply{
		BotID: "@bot:hs", OwnerID: "sergey", Message: message,
	})
	require.NoError(t, err)
	require.Equal(t, outboxRetrySoon, step)
	require.Empty(t, sent.all(), "waiting reply must stay silent")
}

func mustRawJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return raw
}
