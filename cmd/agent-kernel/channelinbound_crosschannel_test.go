package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

type matrixTestConversationStore struct {
	*fakeInboundStore
	*memoryConversationStore
	outbox map[string]workspace.ConversationOutboxEvent
}

// GetRun/GetTask disambiguate the two embedded fakes (both grew task-runtime
// rows for the conversation task routes) — the conversation store wins.
func (s *matrixTestConversationStore) GetRun(ctx context.Context, id string) (workspace.Run, error) {
	return s.memoryConversationStore.GetRun(ctx, id)
}

func (s *matrixTestConversationStore) GetTask(ctx context.Context, id string) (workspace.Task, error) {
	return s.memoryConversationStore.GetTask(ctx, id)
}

func (s *matrixTestConversationStore) FindConversationMessageBySource(_ context.Context, org, source, eventID string) (workspace.ConversationMessage, error) {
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

func (s *matrixTestConversationStore) AppendConversationMessageWithOutbox(ctx context.Context, message *workspace.ConversationMessage, event *workspace.ConversationOutboxEvent) (workspace.ConversationMessage, bool, error) {
	stored, duplicate, err := s.AppendConversationMessage(ctx, message)
	if err == nil && !duplicate {
		event.Status = "pending"
		event.ConversationID = message.ConversationID
		s.outbox[event.ID] = *event
	}
	return stored, duplicate, err
}

func (s *matrixTestConversationStore) ConversationOutboxStatus(_ context.Context, conversationID, eventID string) (string, error) {
	event, ok := s.outbox[eventID]
	if !ok || event.ConversationID != conversationID {
		return "", workspace.ErrNotFound
	}
	return event.Status, nil
}

// Reproduction of the user-reported scenario (docs/channels.md §10 closed
// world): the telegram transport config was deleted in the admin settings,
// the user's personal telegram row REMAINS in their profile, and a message
// arrives in their MAIN channel (matrix). The matrix loop must process it —
// a foreign channel's leftover personal row must never cross into the
// matrix loop's registry, and the deleted telegram transport must not stall
// the shared settings loader for other channels.
func TestMatrixInboundUnaffectedByDeletedTelegramTransport(t *testing.T) {
	// В ответе внутри ветки Matrix передаёт корень и цель Reply раздельно.
	threadEvent := func(id, root, target, body string) map[string]any {
		event := matrixReplyEvent(id, "!r1:hs", "@human:hs", body, target)
		relation := event["content"].(map[string]any)["m.relates_to"].(map[string]any)
		relation["rel_type"] = "m.thread"
		relation["event_id"] = root
		return event
	}
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", []any{
		matrixTextEvent("$mx1", "!r1:hs", "@human:hs", "Смета А"),
		matrixTextEvent("$mx2", "!r1:hs", "@human:hs", "Отчёт Б"),
		matrixReplyEvent("$reply", "!r1:hs", "@human:hs", "да", "$unknown"),
		threadEvent("$a1", "$mx1", "$mx1", "Уточнение А"),
		threadEvent("$b1", "$mx2", "$mx2", "Уточнение Б"),
		threadEvent("$a2", "$mx1", "$bot-reply", "Ответ боту в А"),
		threadEvent("$ignored", "$unknown", "$mx1", "Чужой тред"),
	}, &sent)
	store := &fakeInboundStore{
		users: []workspace.User{{
			ID: "u1", Name: "Human",
			// The profile holds BOTH rows: the live matrix one and the leftover
			// telegram one (address + sender id still filled from when the
			// transport existed).
			Channels: []workspace.UserChannel{
				{Type: "matrix", Address: "!r1:hs", SenderID: "@human:hs", Enabled: true},
				{Type: "telegram", Address: "424242", SenderID: "424242", Enabled: true},
			},
		}},
	}
	intake := &recordedIntake{}
	loop := newInboundLoop(t, server, store, &recordedSignal{})
	conversations := &matrixTestConversationStore{
		fakeInboundStore: store, memoryConversationStore: newMemoryConversationStore(),
		outbox: make(map[string]workspace.ConversationOutboxEvent),
	}
	loop.store = conversations
	loop.intake = intake.record
	loop.intakeEnabled = true
	// The transport settings as they are after the telegram deletion: no
	// telegram key at all, the matrix one intact and pointing at the test
	// homeserver.
	loop.settings = func(context.Context) (agent.ChannelSettings, error) {
		return agent.ChannelSettings{Channels: map[string]map[string]string{
			"matrix": {"homeserver": server.URL, "access_token": "tok"},
		}}, nil
	}

	ctx := context.Background()
	for range 2 {
		_, err := loop.cycle(ctx)
		require.NoError(t, err)
	}
	require.Zero(t, intake.count())
	require.Len(t, conversations.conversations, 2)
	require.Len(t, conversations.outbox, 5)

	gate, err := controlplane.NewGate("owner-token:u1:reader:*;other-token:u2:admin:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterConversationRoutes(mux, gate, conversations, nil, nil, nil)
	handler := gate.Authenticate(mux)

	tails := map[string][]string{"$mx1": {"$a1", "$a2"}, "$mx2": {"$b1"}}
	targets := map[string]string{"$a1": "$mx1", "$a2": "$bot-reply", "$b1": "$mx2"}
	phrases := map[string]string{"$a1": "Уточнение А", "$a2": "Ответ боту в А", "$b1": "Уточнение Б"}
	for _, root := range []string{"$mx1", "$mx2"} {
		origin := matrixConversationOrigin{RoomID: "!r1:hs", BotID: "@bot:hs", RootEventID: root}
		conversationID := origin.conversationID()
		messages := conversations.messages[conversationID]
		require.Len(t, messages, 1+len(tails[root]))
		event := conversations.outbox[matrixConfirmationOutboxID(conversationID)]
		var payload conversationMessagePayload
		require.NoError(t, json.Unmarshal(event.Payload, &payload))
		require.Equal(t, root, payload.Thread)
		require.Equal(t, "!r1:hs", payload.Address)
		step, err := loop.deliverOutboxConversationMessage(ctx, payload)
		require.NoError(t, err)
		require.Equal(t, outboxDone, step)

		for index, id := range tails[root] {
			message := messages[index+1]
			require.Equal(t, int64(index+2), message.Sequence)
			require.Equal(t, id, message.SourceMessageID)
			require.Equal(t, root, message.SourceThreadID)
			var metadata map[string]string
			require.NoError(t, json.Unmarshal(message.Metadata, &metadata))
			require.Equal(t, targets[id], metadata["reply_to"])
			event := conversations.outbox[stableConversationMessageID("matrix-reply", conversationID, id)]
			var reply conversationMessagePayload
			require.NoError(t, json.Unmarshal(event.Payload, &reply))
			require.Equal(t, root, reply.Thread)
			require.Equal(t, matrixDemoThreadReply, reply.Text)
			step, err := loop.deliverOutboxConversationMessage(ctx, reply)
			require.NoError(t, err)
			require.Equal(t, outboxDone, step)
		}

		query := url.Values{"room_id": {origin.RoomID}, "bot_id": {origin.BotID}, "root_event_id": {root}}
		path := "/v1/matrix/conversations/diagnostics?" + query.Encode()
		for token, status := range map[string]int{"": 401, "owner-token": 200, "other-token": 404} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			require.Equal(t, status, resp.Code, resp.Body.String())
			if status == http.StatusOK {
				require.Contains(t, resp.Body.String(), conversationID)
				require.Contains(t, resp.Body.String(), root)
				for id, phrase := range phrases {
					if targets[id] == root || id == "$a2" && root == "$mx1" {
						require.Contains(t, resp.Body.String(), phrase)
					} else {
						require.NotContains(t, resp.Body.String(), phrase)
					}
				}
			}
		}
	}
	require.Equal(t, []string{matrixUnknownReply, matrixUnknownThread, matrixDemoConfirmation, matrixDemoThreadReply, matrixDemoThreadReply, matrixDemoConfirmation, matrixDemoThreadReply}, sent.all())

	originA := matrixConversationOrigin{RoomID: "!r1:hs", BotID: "@bot:hs", RootEventID: "$mx1"}
	originB := matrixConversationOrigin{RoomID: "!r1:hs", BotID: "@bot:hs", RootEventID: "$mx2"}
	idA, idB := originA.conversationID(), originB.conversationID()
	beforeA, beforeB := len(conversations.messages[idA]), len(conversations.messages[idB])
	botEvent := conversations.messages[idA][beforeA-1]
	require.Equal(t, "agent", botEvent.SenderType)
	require.Equal(t, "$mx1", botEvent.SourceThreadID)

	// У обычного Reply есть только конкретная цель. Проверяем Reply на корень и на ответ бота.
	plainReplies := []agent.InboundMessage{
		{ID: "$plain-root", Channel: "matrix", ChatID: originA.RoomID, Sender: "@human:hs", ReplyTo: "$mx1", Text: "Ответ на корень"},
		{ID: "$plain-bot", Channel: "matrix", ChatID: originA.RoomID, Sender: "@human:hs", ReplyTo: botEvent.SourceMessageID, Text: "Ответ на сообщение бота"},
		{ID: "$plain-other", Channel: "matrix", ChatID: originA.RoomID, Sender: "@human:hs", ReplyTo: "$unrelated", Text: "Ответ на постороннее событие"},
		{ID: "$thread-again", Channel: "matrix", ChatID: originA.RoomID, Sender: "@human:hs", SourceThreadID: "$mx1", Text: "Снова в треде"},
	}
	for range 2 {
		require.True(t, loop.routeMessages(ctx, plainReplies, map[string]string{"homeserver": server.URL, "access_token": "tok"}))
	}
	require.Len(t, conversations.conversations, 2)
	require.Len(t, conversations.messages[idA], beforeA+3)
	require.Len(t, conversations.messages[idB], beforeB)
	require.Len(t, conversations.outbox, 8)
	require.Zero(t, intake.count())
	for i, index := range []int{0, 1, 3} {
		inbound := plainReplies[index]
		require.Equal(t, inbound.ID, conversations.messages[idA][beforeA+i].SourceMessageID)
		event := conversations.outbox[stableConversationMessageID("matrix-reply", idA, inbound.ID)]
		var payload conversationMessagePayload
		require.NoError(t, json.Unmarshal(event.Payload, &payload))
		require.Equal(t, "$mx1", payload.Thread)
		require.Equal(t, matrixDemoThreadReply, payload.Text)
		require.Equal(t, event.ID, payload.MatrixTransactionID)
	}
	require.Equal(t, matrixUnknownReply, sent.all()[len(sent.all())-1])
	require.Len(t, sent.all(), 8)
}
