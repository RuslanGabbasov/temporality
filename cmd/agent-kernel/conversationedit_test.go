package main

// Правка сообщения человеком и перезапуск разговора с этого шага.
//
// «Я не могу исправить сообщение в чате, чтобы перезапустить цикл разговора
// с этого шага, как это сделано сейчас во всех харнесах.»
//
// Главное, что здесь закреплено: правка действительно перезапускает разговор,
// а не делает вид. Всё, что было после исправленного сообщения, уходит из
// активной ветки — и из ленты, и из контекста модели, — прежний ответ агента
// больше не считается данным, и ход идёт заново. При этом история не
// удаляется: вытесненные сообщения остаются в базе.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// Правка переписывает текст, вытесняет хвост и возвращает новый ход.
func TestEditConversationMessageRewindsAndRestarts(t *testing.T) {
	store := newMemoryConversationStore()
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "user-1", Status: "active"}
	require.NoError(t, store.CreateConversation(context.Background(), &conversation))

	first, _, err := store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "m1", ConversationID: "conv-1", SenderType: "human", SenderID: "user-1",
		MessageType: "text", Content: json.RawMessage(`{"text":"первый вопрос"}`), Status: "received",
	})
	require.NoError(t, err)
	answer, _, err := store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "m2", ConversationID: "conv-1", ParentMessageID: "m1", SenderType: "agent",
		MessageType: "text", Content: json.RawMessage(`{"text":"первый ответ"}`), Status: "completed",
	})
	require.NoError(t, err)
	second, _, err := store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "m3", ConversationID: "conv-1", ParentMessageID: "m2", SenderType: "human", SenderID: "user-1",
		MessageType: "text", Content: json.RawMessage(`{"text":"второй вопрос"}`), Status: "received",
	})
	require.NoError(t, err)
	require.Greater(t, second.Sequence, first.Sequence)

	// До правки в активной ветке три сообщения и ответ на первый вопрос есть.
	active, err := store.ListConversationMessages(context.Background(), "conv-1", 0, 100)
	require.NoError(t, err)
	require.Len(t, active, 3)
	_, answered := findWebTurnResponse(context.Background(), store, "conv-1", "m1")
	require.True(t, answered, "до правки ответ на первый вопрос найден")

	// Правка первого сообщения.
	edited, err := store.UpdateConversationMessageContent(context.Background(), "conv-1", "m1", "user-1", json.RawMessage(`{"text":"исправленный вопрос"}`))
	require.NoError(t, err)
	require.Equal(t, workspace.MessageStatusEdited, edited.Status)
	require.JSONEq(t, `{"text":"исправленный вопрос"}`, string(edited.Content))

	superseded, err := store.SupersedeConversationMessagesAfter(context.Background(), "conv-1", edited.Sequence)
	require.NoError(t, err)
	require.Equal(t, 2, superseded, "вытеснены ответ и второй вопрос")

	// Активная ветка — только исправленное сообщение.
	active, err = store.ListConversationMessages(context.Background(), "conv-1", 0, 100)
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, "m1", active[0].ID)
	require.JSONEq(t, `{"text":"исправленный вопрос"}`, string(active[0].Content))

	// Прежний ответ больше не считается данным — иначе модель ответила бы
	// «ответ уже есть» и перезапуска не случилось бы.
	_, answered = findWebTurnResponse(context.Background(), store, "conv-1", "m1")
	require.False(t, answered, "вытесненный ответ не должен считаться готовым")

	// История при этом НЕ удалена: разбор видит всё, включая вытесненное.
	all, err := store.ListAllConversationMessages(context.Background(), "conv-1", 0, 100)
	require.NoError(t, err)
	require.Len(t, all, 3)
	var statuses []string
	for _, message := range all {
		statuses = append(statuses, message.Status)
	}
	require.Contains(t, statuses, workspace.MessageStatusSuperseded)
	require.Contains(t, statuses, workspace.MessageStatusEdited)
	require.Equal(t, answer.ID, all[1].ID, "вытесненный ответ остался в базе")
}

// Править можно только своё человеческое сообщение: ответ агента не
// редактируется, чужое сообщение не редактируется.
func TestEditConversationMessageRefusesAgentAndForeign(t *testing.T) {
	store := newMemoryConversationStore()
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "user-1", Status: "active"}
	require.NoError(t, store.CreateConversation(context.Background(), &conversation))
	_, _, err := store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "a1", ConversationID: "conv-1", SenderType: "agent",
		MessageType: "text", Content: json.RawMessage(`{"text":"ответ"}`), Status: "completed",
	})
	require.NoError(t, err)
	_, _, err = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "h1", ConversationID: "conv-1", SenderType: "human", SenderID: "user-2",
		MessageType: "text", Content: json.RawMessage(`{"text":"чужое"}`), Status: "received",
	})
	require.NoError(t, err)

	_, err = store.UpdateConversationMessageContent(context.Background(), "conv-1", "a1", "user-1", json.RawMessage(`{"text":"подмена"}`))
	require.ErrorIs(t, err, workspace.ErrMessageNotEditable, "ответ агента править нельзя")
	_, err = store.UpdateConversationMessageContent(context.Background(), "conv-1", "h1", "user-1", json.RawMessage(`{"text":"подмена"}`))
	require.ErrorIs(t, err, workspace.ErrMessageNotEditable, "чужое сообщение править нельзя")
	_, err = store.UpdateConversationMessageContent(context.Background(), "conv-1", "нет-такого", "user-1", json.RawMessage(`{"text":"x"}`))
	require.ErrorIs(t, err, workspace.ErrMessageNotEditable)
	_, err = store.UpdateConversationMessageContent(context.Background(), "conv-1", "h1", "user-2", json.RawMessage(`не json`))
	require.Error(t, err, "испорченное содержимое не принимается")
}

// Сообщение человека другого пользователя не правится даже через маршрут.
func TestEditMessageRouteChecksOwnership(t *testing.T) {
	store := newMemoryConversationStore()
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "user-1", Status: "active"}
	require.NoError(t, store.CreateConversation(context.Background(), &conversation))
	_, _, err := store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "m1", ConversationID: "conv-1", SenderType: "human", SenderID: "user-1",
		MessageType: "text", Content: json.RawMessage(`{"text":"вопрос"}`), Status: "received",
	})
	require.NoError(t, err)

	gate, err := controlplane.NewGate("owner-token:user-1:writer:*;stranger-token:user-2:writer:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterConversationRoutes(mux, gate, store, nil, nil, nil)
	handler := gate.Authenticate(mux)

	patch := func(token, payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/v1/conversations/conv-1/messages/m1", strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+token)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}

	// Чужой пользователь не имеет доступа к разговору.
	recorder := patch("stranger-token", `{"content":{"text":"подмена"}}`)
	require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())

	// Владелец — правит.
	recorder = patch("owner-token", `{"content":{"text":"исправлено"}}`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Message    workspace.ConversationMessage `json:"message"`
		Superseded int                           `json:"superseded"`
		Restarted  bool                          `json:"restarted"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.JSONEq(t, `{"text":"исправлено"}`, string(response.Message.Content))
	require.Equal(t, workspace.MessageStatusEdited, response.Message.Status)
	// Ходы в этом ядре не запущены, поэтому честно restarted=false, а не
	// притворный успех.
	require.False(t, response.Restarted)

	// Чужое сообщение не правится: подмена не применилась.
	stored, err := store.GetConversationMessage(context.Background(), "conv-1", "m1")
	require.NoError(t, err)
	require.JSONEq(t, `{"text":"исправлено"}`, string(stored.Content))

	// Ответ агента через маршрут тоже не правится.
	_, _, err = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "a1", ConversationID: "conv-1", SenderType: "agent",
		MessageType: "text", Content: json.RawMessage(`{"text":"ответ"}`), Status: "completed",
	})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPatch, "/v1/conversations/conv-1/messages/a1", strings.NewReader(`{"content":{"text":"подмена"}}`))
	req.Header.Set("Authorization", "Bearer owner-token")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	require.Equal(t, http.StatusUnprocessableEntity, recorder.Code, recorder.Body.String())
}

// Вытеснение хвоста не трогает сообщения до исправленного и не трогает
// вытесненное повторно.
func TestSupersedeConversationMessagesAfterIsIdempotent(t *testing.T) {
	store := newMemoryConversationStore()
	conversation := workspace.Conversation{ID: "conv-1", Status: "active"}
	require.NoError(t, store.CreateConversation(context.Background(), &conversation))
	for i, id := range []string{"m1", "m2", "m3"} {
		_, _, err := store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
			ID: id, ConversationID: "conv-1", SenderType: "human", SenderID: "user-1",
			MessageType: "text", Content: json.RawMessage(`{"text":"x"}`), Status: "received",
			Sequence: int64(i + 1),
		})
		require.NoError(t, err)
	}

	first, err := store.SupersedeConversationMessagesAfter(context.Background(), "conv-1", 1)
	require.NoError(t, err)
	require.Equal(t, 2, first)

	second, err := store.SupersedeConversationMessagesAfter(context.Background(), "conv-1", 1)
	require.NoError(t, err)
	require.Zero(t, second, "повторное вытеснение ничего не меняет")

	active, err := store.ListConversationMessages(context.Background(), "conv-1", 0, 100)
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, "m1", active[0].ID, "сообщение до исправленного не тронуто")
}
