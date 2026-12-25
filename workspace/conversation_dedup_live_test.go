package workspace

// Live-database regression for the duplicate-answer bug seen on the stand
// (conversation 70a1d774…): one background run's answer reached the web chat
// TWICE — the task-result outbox appended it as source=task_result
// (source_message_id = run id) while the legacy workspace_chat sync appended
// the same text again under the client's message id (metadata.run_id = run
// id). The source-key dedup could not see the pair, so every finished
// background task's answer rendered twice. Dedupe is now on the shared run
// linkage plus identical text — this pins every arrival order against a real
// migrated schema. Skipped unless TEMPORALITY_TEST_DATABASE_URL points at one.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func dedupLiveStore(t *testing.T) (*Store, context.Context, func()) {
	t.Helper()
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	require.NoError(t, err)
	require.NoError(t, store.MigrateAll(context.Background(), "../migrations/workspace", func(string, ...any) {}))
	ctx := context.Background()
	return store, ctx, func() { store.Close() }
}

func cleanupDedupChat(t *testing.T, store *Store, chatID string) {
	t.Helper()
	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation_message WHERE conversation_id=$1`, chatID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation_transport WHERE conversation_id=$1`, chatID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation WHERE id=$1`, chatID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM workspace_chat WHERE id=$1`, chatID)
	})
}

func countAgentAnswers(t *testing.T, store *Store, chatID, text string) int {
	t.Helper()
	msgs, err := store.ListConversationMessages(context.Background(), chatID, 0, 100)
	require.NoError(t, err)
	count := 0
	for _, m := range msgs {
		if m.SenderType == "agent" && conversationMessageTextOf(m.Content) == text {
			count++
		}
	}
	return count
}

// Chat transcript first (web client sync), then the outbox delivers the same
// run's answer — the answer must exist exactly once.
func TestTaskResultAnswerDedupesOntoChatSyncedAnswerLive(t *testing.T) {
	store, ctx, done := dedupLiveStore(t)
	defer done()
	stamp := fmt.Sprintf("dedup-live-%d", time.Now().UnixNano())
	chatID := "chat-" + stamp
	runID := "bgtask-" + stamp + "-run"
	userMsgID := "9a8227f0-" + stamp[len(stamp)-12:]
	answerID := "11111111-" + stamp[len(stamp)-12:]
	answer := "Отчёт по прогону: PASSED"
	at := time.Now().UTC().Format(time.RFC3339Nano)
	cleanupDedupChat(t, store, chatID)

	transcript := `[{"id":"` + userMsgID + `","role":"user","content":"запускай","at":"` + at + `"},` +
		`{"id":"` + answerID + `","role":"assistant","content":"` + answer + `","at":"` + at + `","runId":"` + runID + `","status":"completed"}]`
	require.NoError(t, store.SyncLegacyChat(ctx, Chat{
		ID: chatID, ProjectID: "omni", AgentID: "qa", OwnerUserID: "alice",
		Title: "dedup live", Transcript: json.RawMessage(transcript),
	}))

	appended, duplicate, err := store.AppendConversationMessage(ctx, &ConversationMessage{
		ID: "msg-" + stableConversationKey("task-result", chatID, runID),
		ConversationID: chatID, SenderType: "agent", SenderID: "qa", MessageType: "text",
		Content: json.RawMessage(`{"text":"` + answer + `"}`),
		Source: "task_result", SourceMessageID: runID, Status: "completed",
	})
	require.NoError(t, err)
	require.True(t, duplicate, "the same run's answer delivered by the outbox must dedupe onto the chat-synced row")
	require.Equal(t, answerID, appended.ID, "the surviving row keeps the client id")
	require.Equal(t, 1, countAgentAnswers(t, store, chatID, answer))
}

// Reverse order: the outbox lands first, then the chat sync re-states the same
// answer — no second row either.
func TestChatSyncAnswerDedupesOntoTaskResultLive(t *testing.T) {
	store, ctx, done := dedupLiveStore(t)
	defer done()
	stamp := fmt.Sprintf("dedup-rev-%d", time.Now().UnixNano())
	chatID := "chat-" + stamp
	runID := "bgtask-" + stamp + "-run"
	userMsgID := "9a8227f0-" + stamp[len(stamp)-12:]
	answerID := "11111111-" + stamp[len(stamp)-12:]
	answer := "Отчёт по прогону: REJECTED"
	at := time.Now().UTC().Format(time.RFC3339Nano)
	cleanupDedupChat(t, store, chatID)

	// Conversation + user message via chat sync (the answer has not happened yet).
	require.NoError(t, store.SyncLegacyChat(ctx, Chat{
		ID: chatID, ProjectID: "omni", AgentID: "qa", OwnerUserID: "alice",
		Title: "dedup reverse", Transcript: json.RawMessage(`[{"id":"` + userMsgID + `","role":"user","content":"запускай","at":"` + at + `"}]`),
	}))

	// The outbox delivers the run's answer first.
	created, duplicate, err := store.AppendConversationMessage(ctx, &ConversationMessage{
		ID: "msg-" + stableConversationKey("task-result", chatID, runID),
		ConversationID: chatID, SenderType: "agent", SenderID: "qa", MessageType: "text",
		Content: json.RawMessage(`{"text":"` + answer + `"}`),
		Source: "task_result", SourceMessageID: runID, Status: "completed",
	})
	require.NoError(t, err)
	require.False(t, duplicate)
	require.NotEmpty(t, created.ID)

	// The next chat sync carries the same answer under the client id — deduped.
	transcript := `[{"id":"` + userMsgID + `","role":"user","content":"запускай","at":"` + at + `"},` +
		`{"id":"` + answerID + `","role":"assistant","content":"` + answer + `","at":"` + at + `","runId":"` + runID + `","status":"completed"}]`
	require.NoError(t, store.SyncLegacyChat(ctx, Chat{
		ID: chatID, ProjectID: "omni", AgentID: "qa", OwnerUserID: "alice",
		Title: "dedup reverse", Transcript: json.RawMessage(transcript),
	}))
	require.Equal(t, 1, countAgentAnswers(t, store, chatID, answer), "the chat sync must not add a second copy of the run's answer")
}

// A run may legitimately post more than one message into a chat — the dedup is
// on the identical answer, not on the run alone.
func TestRunMessagesWithDifferentTextBothSurviveLive(t *testing.T) {
	store, ctx, done := dedupLiveStore(t)
	defer done()
	stamp := fmt.Sprintf("dedup-diff-%d", time.Now().UnixNano())
	chatID := "chat-" + stamp
	runID := "bgtask-" + stamp + "-run"
	userMsgID := "9a8227f0-" + stamp[len(stamp)-12:]
	interimID := "11111111-" + stamp[len(stamp)-12:]
	interim := "Промежуточный статус: 20/48"
	final := "Итоговый отчёт: PASSED"
	at := time.Now().UTC().Format(time.RFC3339Nano)
	cleanupDedupChat(t, store, chatID)

	require.NoError(t, store.SyncLegacyChat(ctx, Chat{
		ID: chatID, ProjectID: "omni", AgentID: "qa", OwnerUserID: "alice",
		Title: "dedup different text", Transcript: json.RawMessage(`[{"id":"` + userMsgID + `","role":"user","content":"запускай","at":"` + at + `"}]`),
	}))

	// Chat sync: the run posts an interim note…
	transcript := `[{"id":"` + userMsgID + `","role":"user","content":"запускай","at":"` + at + `"},` +
		`{"id":"` + interimID + `","role":"assistant","content":"` + interim + `","at":"` + at + `","runId":"` + runID + `","status":"completed"}]`
	require.NoError(t, store.SyncLegacyChat(ctx, Chat{
		ID: chatID, ProjectID: "omni", AgentID: "qa", OwnerUserID: "alice",
		Title: "dedup different text", Transcript: json.RawMessage(transcript),
	}))

	// …and the outbox delivers the run's final answer — different text, so it
	// must survive next to the interim note.
	_, duplicate, err := store.AppendConversationMessage(ctx, &ConversationMessage{
		ID: "msg-" + stableConversationKey("task-result", chatID, runID),
		ConversationID: chatID, SenderType: "agent", SenderID: "qa", MessageType: "text",
		Content: json.RawMessage(`{"text":"` + final + `"}`),
		Source: "task_result", SourceMessageID: runID, Status: "completed",
	})
	require.NoError(t, err)
	require.False(t, duplicate, "a different answer text is a new message, not a duplicate delivery")

	require.Equal(t, 1, countAgentAnswers(t, store, chatID, interim))
	require.Equal(t, 1, countAgentAnswers(t, store, chatID, final))
}
