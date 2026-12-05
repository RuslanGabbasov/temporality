package workspace

// Live-database regression for Conversation Turn 2.0 (docs/conversational-
// runtime-refactoring.md §8): the claim/lease SQL, the idempotent
// registration and the atomic result commit run against the real migrated
// schema. Skipped unless TEMPORALITY_TEST_DATABASE_URL points at one.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func turnLiveStore(t *testing.T) *Store {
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

func TestConversationTurnLiveClaimAndComplete(t *testing.T) {
	store := turnLiveStore(t)
	ctx := context.Background()
	stamp := fmt.Sprintf("turn-live-%d", time.Now().UnixNano())
	convID := "conv-" + stamp
	msgID := "msg-" + stamp

	t.Cleanup(func() {
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation_turn WHERE conversation_id=$1`, convID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation_message WHERE conversation_id=$1`, convID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation_transport WHERE conversation_id=$1`, convID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation WHERE id=$1`, convID)
	})

	require.NoError(t, store.CreateConversation(ctx, &Conversation{ID: convID, OwnerID: "alice", AgentID: "lead"}))
	message, _, err := store.AppendConversationMessage(ctx, &ConversationMessage{
		ID: msgID, ConversationID: convID, SenderType: "human", Source: "workspace_chat",
		Status: "queued", Content: json.RawMessage(`{"text":"вопрос"}`),
	})
	require.NoError(t, err)

	// Idempotent registration: the same message never grows a second turn.
	turn := ConversationTurn{
		ID: "turn-" + stamp, ConversationID: convID, MessageID: msgID,
		Sequence: message.Sequence, ThroughSeq: message.Sequence,
		ContextVersion: 1, ContextSnapshot: json.RawMessage(`{"through_seq":1}`),
	}
	createdRow, created, err := store.CreateConversationTurn(ctx, &turn)
	require.NoError(t, err)
	require.True(t, created)
	dupRow, created, err := store.CreateConversationTurn(ctx, &ConversationTurn{
		ID: "turn-dup-" + stamp, ConversationID: convID, MessageID: msgID,
		Sequence: message.Sequence, ThroughSeq: message.Sequence,
	})
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, createdRow.ID, dupRow.ID)

	// The claim SQL: one live lease per row, expired leases re-admit.
	claimed, err := store.ClaimConversationTurn(ctx, createdRow.ID, "worker-a", time.Minute)
	require.NoError(t, err)
	require.Equal(t, 1, claimed.Attempt)
	_, err = store.ClaimConversationTurn(ctx, createdRow.ID, "worker-b", time.Minute)
	require.ErrorIs(t, err, ErrNotFound, "a live lease is not claimable")
	require.ErrorIs(t, store.RenewConversationTurnLease(ctx, createdRow.ID, "worker-b", time.Minute), ErrNotFound)
	require.NoError(t, store.RenewConversationTurnLease(ctx, createdRow.ID, "worker-a", time.Minute))

	// A retryable failure releases the lease; the recovery claim re-admits.
	require.NoError(t, store.FailConversationTurn(ctx, createdRow.ID, TurnRetryableFailed, "model exploded"))
	reclaimed, err := store.ClaimConversationTurn(ctx, createdRow.ID, "worker-b", time.Minute)
	require.NoError(t, err)
	require.Equal(t, 2, reclaimed.Attempt)

	// The atomic result commit (§8.4): response + human message completion +
	// turn closure in one transaction; a redo converges on the stable id.
	response := &ConversationMessage{
		ID: "resp-" + stamp, ConversationID: convID, ParentMessageID: msgID,
		SenderType: "agent", SenderID: "lead", MessageType: "text",
		Content: json.RawMessage(`{"text":"ответ"}`),
		Source: "workspace_chat_response", SourceMessageID: msgID,
	}
	first, dup, err := store.CompleteConversationTurnResponse(ctx, createdRow.ID, response)
	require.NoError(t, err)
	require.False(t, dup)
	second, dup, err := store.CompleteConversationTurnResponse(ctx, createdRow.ID, response)
	require.NoError(t, err)
	require.True(t, dup)
	require.Equal(t, first.ID, second.ID)

	final, err := store.GetConversationTurn(ctx, createdRow.ID)
	require.NoError(t, err)
	require.Equal(t, TurnCompleted, final.Status)
	require.NotNil(t, final.CompletedAt)
	require.Empty(t, final.LeaseOwner, "completion closes the lease")
	human, err := store.GetConversationMessage(ctx, convID, msgID)
	require.NoError(t, err)
	require.Equal(t, "completed", human.Status, "the human message completes atomically with the answer")
}
