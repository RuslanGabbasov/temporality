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
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/controlplane"
	kernelagent "github.com/temporality-project/temporality/kernel/agent"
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

// Сообщение человека другого пользователя не правится даже через маршрут;
// правка БЕЗ перезапуска переписывает текст на месте.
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

	// Владелец правит с перезапуском (по умолчанию): старый шаг вытесняется,
	// в активной ветке появляется НОВОЕ сообщение с исправленным текстом.
	recorder = patch("owner-token", `{"content":{"text":"исправлено"}}`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var response struct {
		Message    workspace.ConversationMessage `json:"message"`
		Superseded int                           `json:"superseded"`
		Restarted  bool                          `json:"restarted"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.NotEqual(t, "m1", response.Message.ID, "перезапуск порождает новый шаг, а не переписывает старую строку")
	require.JSONEq(t, `{"text":"исправлено"}`, string(response.Message.Content))
	require.False(t, response.Restarted, "ходы в этом ядре не запущены — честно restarted=false")
	var metadata map[string]any
	require.NoError(t, json.Unmarshal(response.Message.Metadata, &metadata))
	require.Equal(t, "m1", metadata["edited_from"], "новый шаг помнит, какое сообщение он исправляет")
	require.NotEmpty(t, metadata["edited_at"])

	// Старое сообщение вытеснено, но не удалено: история сохранена.
	old, err := store.GetConversationMessage(context.Background(), "conv-1", "m1")
	require.NoError(t, err)
	require.Equal(t, workspace.MessageStatusSuperseded, old.Status)
	require.JSONEq(t, `{"text":"вопрос"}`, string(old.Content), "старая формулировка не переписывалась")
	active, err := store.ListConversationMessages(context.Background(), "conv-1", 0, 100)
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, response.Message.ID, active[0].ID)

	// Ответ агента через маршрут тоже не правится.
	_, _, err = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "a1", ConversationID: "conv-1", ParentMessageID: response.Message.ID, SenderType: "agent",
		MessageType: "text", Content: json.RawMessage(`{"text":"ответ"}`), Status: "completed",
	})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPatch, "/v1/conversations/conv-1/messages/a1", strings.NewReader(`{"content":{"text":"подмена"}}`))
	req.Header.Set("Authorization", "Bearer owner-token")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	require.Equal(t, http.StatusUnprocessableEntity, recorder.Code, recorder.Body.String())
}

// Правка БЕЗ перезапуска переписывает текст на месте: инвариант
// «сообщение → ход → ответ» не задет.
func TestEditMessageRouteWithoutRestartEditsInPlace(t *testing.T) {
	store := newMemoryConversationStore()
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "user-1", Status: "active"}
	require.NoError(t, store.CreateConversation(context.Background(), &conversation))
	_, _, err := store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "m1", ConversationID: "conv-1", SenderType: "human", SenderID: "user-1",
		MessageType: "text", Content: json.RawMessage(`{"text":"вопрос"}`), Status: "received",
	})
	require.NoError(t, err)

	gate, err := controlplane.NewGate("owner-token:user-1:writer:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterConversationRoutes(mux, gate, store, nil, nil, nil)
	handler := gate.Authenticate(mux)
	req := httptest.NewRequest(http.MethodPatch, "/v1/conversations/conv-1/messages/m1", strings.NewReader(`{"content":{"text":"опечатка исправлена"},"restart":false}`))
	req.Header.Set("Authorization", "Bearer owner-token")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	stored, err := store.GetConversationMessage(context.Background(), "conv-1", "m1")
	require.NoError(t, err)
	require.Equal(t, "m1", stored.ID, "сообщение осталось тем же шагом")
	require.Equal(t, workspace.MessageStatusEdited, stored.Status)
	require.JSONEq(t, `{"text":"опечатка исправлена"}`, string(stored.Content))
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

// ГЛАВНЫЙ РЕГРЕССОН правки: после ответа агента правка сообщения должна
// запустить НОВЫЙ ход, а не застрять навсегда.
//
// Прежняя реализация переиспользовала ту же строку сообщения: у сообщения
// может быть только один ход (UNIQUE conversation_id+message_id),
// CreateConversationTurn возвращал старый ЗАВЕРШЁННЫЙ ход, диспетчер не мог
// его claim'нуть и молча выходил — сообщение зависало в «queued» без ответа.
func TestEditMessageRouteRestartRunsANewTurn(t *testing.T) {
	store := newMemoryConversationStore()
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "user-1", AgentID: "lead", Status: "active"}
	require.NoError(t, store.CreateConversation(context.Background(), &conversation))
	first, _, err := store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "m1", ConversationID: "conv-1", SenderType: "human", SenderID: "user-1",
		MessageType: "text", Content: json.RawMessage(`{"text":"вопрос"}`), Status: "received",
	})
	require.NoError(t, err)

	// Первый ход отработал: ход завершён, ответ на сообщение есть.
	turn, _, err := store.CreateConversationTurn(context.Background(), &workspace.ConversationTurn{
		ID: stableConversationMessageID("turn", "conv-1", "m1"), ConversationID: "conv-1", MessageID: "m1",
		Sequence: first.Sequence, ThroughSeq: first.Sequence, Status: workspace.TurnQueued,
	})
	require.NoError(t, err)
	_, _, err = store.CompleteConversationTurnResponse(context.Background(), turn.ID, &workspace.ConversationMessage{
		ID: "resp-1", ConversationID: "conv-1", ParentMessageID: "m1", SenderType: "agent",
		MessageType: "text", Content: json.RawMessage(`{"text":"первый ответ"}`), Source: "workspace_chat_response", SourceMessageID: "m1",
	})
	require.NoError(t, err)
	_, answered := findWebTurnResponse(context.Background(), store, "conv-1", "m1")
	require.True(t, answered, "первый ответ дан")

	gate, err := controlplane.NewGate("owner-token:user-1:writer:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterConversationRoutes(mux, gate, store, slog.Default(), kernelagent.NewTokenBus(),
		func(_ context.Context, _ workspace.Conversation, _ []workspace.ConversationMessage, _ string) (string, error) {
			return "новый ответ", nil
		})
	server := httptest.NewServer(gate.Authenticate(mux))
	defer server.Close()

	req, _ := http.NewRequest(http.MethodPatch, server.URL+"/v1/conversations/conv-1/messages/m1", strings.NewReader(`{"content":{"text":"исправленный вопрос"}}`))
	req.Header.Set("Authorization", "Bearer owner-token")
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(raw))

	var edited struct {
		Message    workspace.ConversationMessage `json:"message"`
		Restarted  bool                          `json:"restarted"`
		Superseded int                           `json:"superseded"`
	}
	require.NoError(t, json.Unmarshal(raw, &edited))
	require.True(t, edited.Restarted, "ход перезапущен, а не изображён")
	require.NotEqual(t, "m1", edited.Message.ID, "перезапуск порождает новый шаг")
	require.EqualValues(t, 2, edited.Superseded, "вытеснены вопрос и прежний ответ")

	// Новый ход завершился ответом; старый ход остался в истории как был.
	require.Eventually(t, func() bool {
		newTurn, err := store.GetConversationTurnByMessage(context.Background(), "conv-1", edited.Message.ID)
		return err == nil && newTurn.Status == workspace.TurnCompleted
	}, 5*time.Second, 10*time.Millisecond, "новый ход существует и завершён")
	_, answered = findWebTurnResponse(context.Background(), store, "conv-1", edited.Message.ID)
	require.True(t, answered, "на исправленный вопрос дан новый ответ")
	oldTurn, err := store.GetConversationTurnByMessage(context.Background(), "conv-1", "m1")
	require.NoError(t, err)
	require.Equal(t, turn.ID, oldTurn.ID)
	require.Equal(t, workspace.TurnCompleted, oldTurn.Status, "старый ход не пострадал")

	// Активная ветка: исправленный вопрос и новый ответ; старый шаг вытеснен.
	active, err := store.ListConversationMessages(context.Background(), "conv-1", 0, 100)
	require.NoError(t, err)
	require.Len(t, active, 2)
	require.Equal(t, edited.Message.ID, active[0].ID)
	require.Equal(t, "agent", active[1].SenderType)

	// Повторная правка УЖЕ исправленного сообщения работает столько раз,
	// сколько нужно: каждый раз новый шаг, а не застрявший «queued».
	req2, _ := http.NewRequest(http.MethodPatch, server.URL+"/v1/conversations/conv-1/messages/"+edited.Message.ID, strings.NewReader(`{"content":{"text":"ещё точнее"}}`))
	req2.Header.Set("Authorization", "Bearer owner-token")
	resp2, err := server.Client().Do(req2)
	require.NoError(t, err)
	defer resp2.Body.Close()
	raw2, _ := io.ReadAll(resp2.Body)
	require.Equal(t, http.StatusOK, resp2.StatusCode, string(raw2))
	var second struct {
		Message   workspace.ConversationMessage `json:"message"`
		Restarted bool                          `json:"restarted"`
	}
	require.NoError(t, json.Unmarshal(raw2, &second))
	require.True(t, second.Restarted)
	require.NotEqual(t, edited.Message.ID, second.Message.ID)
	require.Eventually(t, func() bool {
		thirdTurn, err := store.GetConversationTurnByMessage(context.Background(), "conv-1", second.Message.ID)
		return err == nil && thirdTurn.Status == workspace.TurnCompleted
	}, 5*time.Second, 10*time.Millisecond, "повторная правка тоже завершается ответом")
}

// Вытесненное правкой сообщение защищено от смены статуса: запоздалая отмена
// умирающего хода не воскресит его в активной ветке.
func TestSetConversationMessageStatusDoesNotResurrectSuperseded(t *testing.T) {
	store := newMemoryConversationStore()
	conversation := workspace.Conversation{ID: "conv-1", Status: "active"}
	require.NoError(t, store.CreateConversation(context.Background(), &conversation))
	_, _, err := store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "m1", ConversationID: "conv-1", SenderType: "human", SenderID: "user-1",
		MessageType: "text", Content: json.RawMessage(`{"text":"вопрос"}`), Status: "received",
	})
	require.NoError(t, err)
	_, err = store.SupersedeConversationMessagesAfter(context.Background(), "conv-1", 0)
	require.NoError(t, err)

	err = store.SetConversationMessageStatus(context.Background(), "m1", "cancelled")
	require.ErrorIs(t, err, workspace.ErrNotFound, "вытесненное сообщение не меняет статус")
	message, err := store.GetConversationMessage(context.Background(), "conv-1", "m1")
	require.NoError(t, err)
	require.Equal(t, workspace.MessageStatusSuperseded, message.Status)
}
