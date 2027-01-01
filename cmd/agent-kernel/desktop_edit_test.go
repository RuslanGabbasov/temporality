package main

// Десктопная правка сообщения с перезапуском разговора.
//
// Регрессионная страховка того же корня, что и в conversationedit_test.go:
// правка с перезапуском обязана завести НОВЫЙ ход у НОВОГО сообщения, а не
// застрять на завершённом ходе старой строки. Плюс путь без перезапуска,
// который переписывает текст на месте.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/workspace"
)

func TestDesktopEditMessageRestartRunsANewTurn(t *testing.T) {
	conv := newDesktopTestConv()
	conv.addConversation(workspace.Conversation{ID: "conv-1", OwnerID: "alice", AgentID: "lead", Status: "active"})
	first := conv.addMessage(workspace.ConversationMessage{
		ID: "m1", ConversationID: "conv-1", SenderType: "human", SenderID: "alice",
		MessageType: "text", Content: json.RawMessage(`{"text":"вопрос"}`), Status: "received",
	})

	// Первый ход отработал: завершён, ответ на сообщение есть.
	turn, _, err := conv.CreateConversationTurn(context.Background(), &workspace.ConversationTurn{
		ID: stableConversationMessageID("turn", "conv-1", "m1"), ConversationID: "conv-1", MessageID: "m1",
		Sequence: first.Sequence, ThroughSeq: first.Sequence, Status: workspace.TurnQueued,
	})
	require.NoError(t, err)
	_, _, err = conv.CompleteConversationTurnResponse(context.Background(), turn.ID, &workspace.ConversationMessage{
		ID: "resp-1", ConversationID: "conv-1", ParentMessageID: "m1", SenderType: "agent", SenderID: "lead",
		MessageType: "text", Content: json.RawMessage(`{"text":"первый ответ"}`), Source: "workspace_chat_response", SourceMessageID: "m1",
	})
	require.NoError(t, err)

	store := newDesktopTestStore()
	server := newDesktopTestServerWith(t, store, "", conv)
	server.api.turns = &webTurnDispatcher{store: conv, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		turn: func(_ context.Context, _ workspace.Conversation, _ []workspace.ConversationMessage, _ string) (string, error) {
			return "новый ответ", nil
		}}

	status, body := desktopPatch(t, server, "alicetoken", "/v1/desktop/messages/m1",
		`{"agent_task_id":"conv-1","text":"исправлено"}`)
	require.Equal(t, http.StatusOK, status, body)

	var edited struct {
		Message   desktopDialogMessage `json:"message"`
		Restarted bool                 `json:"restarted"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &edited))
	require.True(t, edited.Restarted, "ход перезапущен, а не изображён")
	require.NotEqual(t, "m1", edited.Message.ID, "перезапуск порождает новый шаг")

	// Новый ход завершился ответом в активной ветке.
	require.Eventually(t, func() bool {
		newTurn, err := conv.GetConversationTurnByMessage(context.Background(), "conv-1", edited.Message.ID)
		return err == nil && newTurn.Status == workspace.TurnCompleted
	}, 5*time.Second, 10*time.Millisecond, "новый ход существует и завершён")

	active, err := conv.ListConversationMessages(context.Background(), "conv-1", 0, 100)
	require.NoError(t, err)
	require.Len(t, active, 2, "исправленный вопрос и новый ответ")
	require.Equal(t, edited.Message.ID, active[0].ID)
	require.Equal(t, "agent", active[1].SenderType)
	require.Contains(t, string(active[1].Content), "новый ответ")

	// Старое сообщение вытеснено, но в базе: история не удалена.
	old, err := conv.GetConversationMessage(context.Background(), "conv-1", "m1")
	require.NoError(t, err)
	require.Equal(t, workspace.MessageStatusSuperseded, old.Status)

	// Повторная правка исправленного сообщения работает: снова новый шаг.
	status, body = desktopPatch(t, server, "alicetoken", "/v1/desktop/messages/"+edited.Message.ID,
		`{"agent_task_id":"conv-1","text":"ещё точнее"}`)
	require.Equal(t, http.StatusOK, status, body)
	var second struct {
		Message   desktopDialogMessage `json:"message"`
		Restarted bool                 `json:"restarted"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &second))
	require.True(t, second.Restarted)
	require.NotEqual(t, edited.Message.ID, second.Message.ID)
	require.Eventually(t, func() bool {
		thirdTurn, err := conv.GetConversationTurnByMessage(context.Background(), "conv-1", second.Message.ID)
		return err == nil && thirdTurn.Status == workspace.TurnCompleted
	}, 5*time.Second, 10*time.Millisecond, "повторная правка тоже завершается ответом")
}

// Правка без перезапуска переписывает текст на месте и честно отвечает
// restarted=false, когда диспетчера ходов нет.
func TestDesktopEditMessageWithoutRestartEditsInPlace(t *testing.T) {
	conv := newDesktopTestConv()
	conv.addConversation(workspace.Conversation{ID: "conv-1", OwnerID: "alice", AgentID: "lead", Status: "active"})
	conv.addMessage(workspace.ConversationMessage{
		ID: "m1", ConversationID: "conv-1", SenderType: "human", SenderID: "alice",
		MessageType: "text", Content: json.RawMessage(`{"text":"вопрос"}`), Status: "received",
	})

	store := newDesktopTestStore()
	server := newDesktopTestServerWith(t, store, "", conv)

	status, body := desktopPatch(t, server, "alicetoken", "/v1/desktop/messages/m1",
		`{"agent_task_id":"conv-1","text":"опечатка исправлена","restart":false}`)
	require.Equal(t, http.StatusOK, status, body)

	var edited struct {
		Message   desktopDialogMessage `json:"message"`
		Restarted bool                 `json:"restarted"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &edited))
	require.False(t, edited.Restarted)
	require.Equal(t, "m1", edited.Message.ID, "сообщение осталось тем же шагом")
	require.Contains(t, edited.Message.Content, "опечатка исправлена")

	stored, err := conv.GetConversationMessage(context.Background(), "conv-1", "m1")
	require.NoError(t, err)
	require.Equal(t, workspace.MessageStatusEdited, stored.Status)
}
