package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

// channelDirectThreadEvent — тредовая реплика владельца комнаты (m.thread без
// явного in_reply_to, как шлёт Element с is_falling_back).
func channelDirectThreadEvent(id, root, body string) map[string]any {
	event := matrixTextEvent(id, "!r1:hs", "@human:hs", body)
	event["content"].(map[string]any)["m.relates_to"] = map[string]any{
		"rel_type": "m.thread", "event_id": root,
	}
	return event
}

// Вопросы фоновых ранов доставляются в чат напрямую (NotifyChannel без
// Matrix-разговора): у аска нет matrix_conversation_id, его тред нигде не
// зарегистрирован. channelDirectAsk строит такую строку, newChannelDirectStore
// — стор с владельцем комнаты и этими асками.
func channelDirectAsk(id, sourceRef, threadRef string, age time.Duration) workspace.HumanRequest {
	return workspace.HumanRequest{
		ID: id, RunID: "run/bg", ProjectID: "proj", ResolvedUser: "u1",
		Channel: "matrix", Status: "delivered", Question: "Продолжить?",
		SourceMessageRef: sourceRef, ThreadRef: threadRef,
		CreatedAt: time.Now().Add(-age),
	}
}

func newChannelDirectStore(requests []workspace.HumanRequest) *matrixTestConversationStore {
	return &matrixTestConversationStore{
		fakeInboundStore: &fakeInboundStore{
			requests: requests,
			users: []workspace.User{{
				ID: "u1", Name: "Human",
				Channels: []workspace.UserChannel{{Type: "matrix", Address: "!r1:hs", SenderID: "@human:hs", Enabled: true}},
			}},
		},
		memoryConversationStore: newMemoryConversationStore(),
		outbox:                  map[string]workspace.ConversationOutboxEvent{},
	}
}

// TestChannelDirectAskResolvesThreadReply: ответ «в треде» на сам вопрос
// фонового рана резолвит ask. Element шлёт тредовую реплику без явного
// in_reply_to (только is_falling_back), парсер даёт ReplyTo == SourceThreadID
// == корень треда — раньше такой ответ получал отказ «тред не зарегистрирован».
func TestChannelDirectAskResolvesThreadReply(t *testing.T) {
	store := newChannelDirectStore([]workspace.HumanRequest{
		channelDirectAsk("op", "$q1", "$q1", 5*time.Minute),
	})
	sig := &recordedSignal{}
	loop := newInboundLoop(t, matrixHomeServer(t, nil), store.fakeInboundStore, sig)
	loop.store = store
	loop.selfID = "@bot:hs"

	handled := loop.routeMessages(context.Background(), []agent.InboundMessage{{
		ID: "m1", Channel: "matrix", ChatID: "!r1:hs", Sender: "@human:hs", Text: "да, продолжай",
		Timestamp: time.Now(), ReplyTo: "$q1", SourceThreadID: "$q1",
	}}, nil)
	require.True(t, handled)
	require.Equal(t, 1, sig.count())
	require.Equal(t, "op", sig.calls[0].OperationID)
	require.Equal(t, "да, продолжай", sig.calls[0].Response)
	require.Equal(t, "u1", sig.calls[0].ActorID)
	require.Equal(t, "да, продолжай", store.answered["op"])
}

// Реплика в треде вопроса на другое сообщение треда (например, на отчёт
// агента) тоже резолвит ask: корень треда однозначно указывает на вопрос.
func TestChannelDirectAskResolvesReplyToInnerMessage(t *testing.T) {
	store := newChannelDirectStore([]workspace.HumanRequest{
		channelDirectAsk("op", "$q1", "$q1", 5*time.Minute),
	})
	sig := &recordedSignal{}
	loop := newInboundLoop(t, matrixHomeServer(t, nil), store.fakeInboundStore, sig)
	loop.store = store
	loop.selfID = "@bot:hs"

	handled := loop.routeMessages(context.Background(), []agent.InboundMessage{{
		ID: "m2", Channel: "matrix", ChatID: "!r1:hs", Sender: "@human:hs", Text: "принято",
		Timestamp: time.Now(), ReplyTo: "$agent-report", SourceThreadID: "$q1",
	}}, nil)
	require.True(t, handled)
	require.Equal(t, 1, sig.count())
	require.Equal(t, "op", sig.calls[0].OperationID)
	require.Equal(t, "принято", store.answered["op"])
}

// Несколько вопросов одного рана живут в одном треде: реплика без точного
// адреса вопроса продолжает последний открытый обмен.
func TestChannelDirectAskThreadReplyTargetsLatestAsk(t *testing.T) {
	store := newChannelDirectStore([]workspace.HumanRequest{
		channelDirectAsk("op-old", "$q1", "$root", 10*time.Minute),
		channelDirectAsk("op-new", "$q2", "$root", 5*time.Minute),
	})
	sig := &recordedSignal{}
	loop := newInboundLoop(t, matrixHomeServer(t, nil), store.fakeInboundStore, sig)
	loop.store = store
	loop.selfID = "@bot:hs"

	handled := loop.routeMessages(context.Background(), []agent.InboundMessage{{
		ID: "m3", Channel: "matrix", ChatID: "!r1:hs", Sender: "@human:hs", Text: "так тоже можно",
		Timestamp: time.Now(), ReplyTo: "$inner", SourceThreadID: "$root",
	}}, nil)
	require.True(t, handled)
	require.Equal(t, 1, sig.count())
	require.Equal(t, "op-new", sig.calls[0].OperationID)
	require.Len(t, store.answered, 1)
}

// Тред, не связанный ни с одним вопросом, продолжает отклоняться: ask не
// может быть перехвачен репликой из чужого треда.
func TestChannelDirectAskIgnoresUnrelatedThread(t *testing.T) {
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", []any{
		channelDirectThreadEvent("$ignored", "$unknown", "привет из чужого треда"),
	}, &sent)
	store := newChannelDirectStore([]workspace.HumanRequest{
		channelDirectAsk("op", "$q1", "$q1", 5*time.Minute),
	})
	sig := &recordedSignal{}
	loop := newInboundLoop(t, server, store.fakeInboundStore, sig)
	loop.store = store

	_, err := loop.cycle(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, sig.count())
	require.Empty(t, store.answered)
	require.Equal(t, []string{matrixUnknownThread}, sent.all())
}

// Зарегистрированный разговор не меняет поведения: тред с существующей строкой
// conversation обслуживается разговорным приёмом, даже если ссылки аска
// формально указывают на его корень.
func TestRegisteredThreadReplyStaysConversational(t *testing.T) {
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", []any{
		channelDirectThreadEvent("$reply-1", "$conv-root", "ответ в разговоре"),
	}, &sent)
	store := newChannelDirectStore([]workspace.HumanRequest{
		channelDirectAsk("op", "$q1", "$conv-root", 5*time.Minute),
	})
	sig := &recordedSignal{}
	loop := newInboundLoop(t, server, store.fakeInboundStore, sig)
	loop.store = store

	ctx := context.Background()
	origin := matrixConversationOrigin{RoomID: "!r1:hs", BotID: "@bot:hs", RootEventID: "$conv-root"}
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{
		ID: origin.conversationID(), OwnerID: "u1", Metadata: mustRawJSON(t, origin),
	}))

	_, err := loop.cycle(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, sig.count())
	require.Empty(t, store.answered)
	require.Empty(t, sent.all(), "реплика разговора не должна получать отказов")
	messages := store.messages[origin.conversationID()]
	require.Len(t, messages, 1, "реплика принята в разговор")
}

// Инцидент 2026-12-24: channel-direct вопрос живёт только строкой human_request,
// после закрытия (истёк/ответен/отменён) его тред оставался незарегистрированным
// навсегда, и каждая поздняя реплика отскакивала «тред не зарегистрирован».
// Поздняя реплика в треде закрытого вопроса восстанавливает разговор: вопрос
// засеивается сообщением агента с честным маркером, реплика сохраняется.
func TestChannelDirectClosedAskThreadRecoversAsConversation(t *testing.T) {
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", []any{
		channelDirectThreadEvent("$late-1", "$q1", "2"),
	}, &sent)
	ask := channelDirectAsk("op", "$q1", "$q1", time.Hour)
	ask.Status = "expired"
	ask.Options = []string{"Переголосовать −5", "Оставить 10"}
	store := newChannelDirectStore([]workspace.HumanRequest{ask})
	sig := &recordedSignal{}
	loop := newInboundLoop(t, server, store.fakeInboundStore, sig)
	loop.store = store
	loop.selfID = "@bot:hs"

	_, err := loop.cycle(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, sig.count(), "закрытый ask не резолвится как reply")
	require.Empty(t, store.answered)
	require.Empty(t, sent.all(), "поздняя реплика не должна получать отказов")
	origin := matrixConversationOrigin{RoomID: "!r1:hs", BotID: "@bot:hs", RootEventID: "$q1"}
	messages := store.messages[origin.conversationID()]
	require.Len(t, messages, 2, "вопрос засеян, реплика сохранена")
	require.Equal(t, "agent", messages[0].SenderType)
	var seeded struct {
		Text string `json:"text"`
	}
	require.NoError(t, json.Unmarshal(messages[0].Content, &seeded))
	require.Contains(t, seeded.Text, "Продолжить?")
	require.Contains(t, seeded.Text, "Варианты: Переголосовать −5 / Оставить 10")
	require.Contains(t, seeded.Text, "закрылся без ответа")
	require.Equal(t, "human", messages[1].SenderType)
	require.Contains(t, string(messages[1].Content), "2")
}

// Ответенный ask восстанавливается без маркера: ответ уже прошёл, лиду не нужен
// сигнал о незавершённом вопросе.
func TestChannelDirectAnsweredAskRecoverySeedsWithoutMarker(t *testing.T) {
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", []any{
		channelDirectThreadEvent("$late-1", "$q1", "уточнение по задаче"),
	}, &sent)
	ask := channelDirectAsk("op", "$q1", "$q1", time.Hour)
	ask.Status = "answered"
	store := newChannelDirectStore([]workspace.HumanRequest{ask})
	sig := &recordedSignal{}
	loop := newInboundLoop(t, server, store.fakeInboundStore, sig)
	loop.store = store
	loop.selfID = "@bot:hs"

	_, err := loop.cycle(context.Background())
	require.NoError(t, err)
	require.Empty(t, sent.all())
	origin := matrixConversationOrigin{RoomID: "!r1:hs", BotID: "@bot:hs", RootEventID: "$q1"}
	messages := store.messages[origin.conversationID()]
	require.Len(t, messages, 2)
	var seeded struct {
		Text string `json:"text"`
	}
	require.NoError(t, json.Unmarshal(messages[0].Content, &seeded))
	require.Contains(t, seeded.Text, "Продолжить?")
	require.NotContains(t, seeded.Text, "закрылся без ответа")
}

// Повторные реплики в восстановленном треде не дублируют посев вопроса:
// вторая реплика идёт в разговор обычным порядком.
func TestChannelDirectAskRecoverySeedsQuestionOnce(t *testing.T) {
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", []any{
		channelDirectThreadEvent("$late-1", "$q1", "первая реплика"),
		channelDirectThreadEvent("$late-2", "$q1", "вторая реплика"),
	}, &sent)
	ask := channelDirectAsk("op", "$q1", "$q1", time.Hour)
	ask.Status = "expired"
	store := newChannelDirectStore([]workspace.HumanRequest{ask})
	sig := &recordedSignal{}
	loop := newInboundLoop(t, server, store.fakeInboundStore, sig)
	loop.store = store
	loop.selfID = "@bot:hs"

	_, err := loop.cycle(context.Background())
	require.NoError(t, err)
	require.Empty(t, sent.all())
	origin := matrixConversationOrigin{RoomID: "!r1:hs", BotID: "@bot:hs", RootEventID: "$q1"}
	messages := store.messages[origin.conversationID()]
	require.Len(t, messages, 3, "посев и две реплики")
	seeds := 0
	for _, message := range messages {
		if message.SenderType == "agent" {
			seeds++
		}
	}
	require.Equal(t, 1, seeds, "посев вопроса идемпотентен")
}
