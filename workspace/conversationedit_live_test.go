package workspace

// Live-database regression for editing the FIRST message of a conversation
// with restart: the web/desktop handlers pass previous.Sequence-1 == 0 into
// SupersedeConversationMessagesAfter, and the store used to reject sequence=0
// («conversation and sequence are required» — 500 on the very first chat
// message edit, 2027-01-01). Runs against the real migrated schema; skipped
// unless TEMPORALITY_TEST_DATABASE_URL points at one.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func conversationEditLiveStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(store.Close)
	if err := store.MigrateAll(context.Background(), "../migrations/workspace", func(string, ...any) {}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return store
}

func TestConversationEditLiveSupersedeFromStart(t *testing.T) {
	store := conversationEditLiveStore(t)
	ctx := context.Background()
	stamp := fmt.Sprintf("editlive-%d", time.Now().UnixNano())
	convID := "conv-" + stamp

	t.Cleanup(func() {
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation_turn WHERE conversation_id=$1`, convID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation_message WHERE conversation_id=$1`, convID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation WHERE id=$1`, convID)
	})

	require.NoError(t, store.CreateConversation(ctx, &Conversation{ID: convID, OwnerID: "alice", AgentID: "lead"}))
	for i := 1; i <= 3; i++ {
		_, _, err := store.AppendConversationMessage(ctx, &ConversationMessage{
			ID: fmt.Sprintf("msg-%s-%d", stamp, i), ConversationID: convID,
			SenderType: "human", Content: json.RawMessage(fmt.Sprintf(`{"text":"вопрос %d"}`, i)),
		})
		require.NoError(t, err)
	}

	// Правка первого сообщения с перезапуском: вытеснить ВСЁ, включая сам
	// первый шаг (sequence=0 — раньше отклонялось guard'ом как «пустые»).
	superseded, err := store.SupersedeConversationMessagesAfter(ctx, convID, 0)
	require.NoError(t, err)
	require.Equal(t, 3, superseded, "вытеснены все сообщения, включая первое")

	active, err := store.ListConversationMessages(ctx, convID, 0, 100)
	require.NoError(t, err)
	require.Empty(t, active, "активная ветка пуста — разговор перезапускается с нуля")

	// Повторное вытеснение — идемпотентно.
	superseded, err = store.SupersedeConversationMessagesAfter(ctx, convID, 0)
	require.NoError(t, err)
	require.Zero(t, superseded)

	// Новый шаг правки: sequence продолжает счётчик, не пересекается с вытесненным.
	created, _, err := store.AppendConversationMessage(ctx, &ConversationMessage{
		ID: "msg-" + stamp + "-new", ConversationID: convID, SenderType: "human",
		Content: json.RawMessage(`{"text":"исправленный вопрос"}`),
	})
	require.NoError(t, err)
	require.Equal(t, int64(4), created.Sequence, "счётчик sequence не сбрасывается вытеснением")
	active, err = store.ListConversationMessages(ctx, convID, 0, 100)
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, created.ID, active[0].ID)

	// Границы guard'а: пустой разговор и отрицательный sequence по-прежнему отказ.
	_, err = store.SupersedeConversationMessagesAfter(ctx, "", 1)
	require.Error(t, err, "без разговора вытеснять нечего")
	_, err = store.SupersedeConversationMessagesAfter(ctx, convID, -1)
	require.Error(t, err, "отрицательный sequence — ошибка вызова")
}
