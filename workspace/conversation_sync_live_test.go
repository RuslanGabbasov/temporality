package workspace

// Live-database regression for the direct-chat send path: the workspace chat
// UI addresses a message by its CLIENT id — the token stream subscribes to
// /conversations/{id}/messages/{clientID}/stream and the durable-response
// poll matches parent_message_id == clientID. SyncLegacyChat (the PUT
// /v1/workspace/chats dual-write) must therefore keep that exact id as the
// normalized row id, so the POST /v1/conversations/{id}/messages append (same
// client id, deduped by the source key) converges to the row the stream can
// find. The wave-1 import assigned a server-side msg-hash instead: every
// direct-chat send 404'd its stream and spun forever (the 2026-12-01 stand
// incident). Pins the contract against a real migrated schema. Skipped unless
// TEMPORALITY_TEST_DATABASE_URL points at one.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSyncLegacyChatConvergesWithClientAppendLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	require.NoError(t, err)
	require.NoError(t, store.MigrateAll(context.Background(), "../migrations/workspace", func(string, ...any) {}))
	defer store.Close()
	ctx := context.Background()
	stamp := fmt.Sprintf("sync-live-%d", time.Now().UnixNano())
	chatID := "chat-" + stamp
	clientMsgID := "9a8227f0-" + stamp[len(stamp)-12:] // uuid-shaped client id

	t.Cleanup(func() {
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation_message WHERE conversation_id=$1`, chatID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation_transport WHERE conversation_id=$1`, chatID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation WHERE id=$1`, chatID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM workspace_chat WHERE id=$1`, chatID)
	})

	// The send-order transcript: the UI pushes the transcript (user message
	// already included, running placeholders excluded) BEFORE the POST append.
	transcript := []map[string]any{{
		"id": clientMsgID, "role": "user", "content": "привет из регрессии",
		"at": time.Now().UTC().Format(time.RFC3339Nano),
	}}
	raw, err := json.Marshal(transcript)
	require.NoError(t, err)
	require.NoError(t, store.SyncLegacyChat(ctx, Chat{
		ID: chatID, ProjectID: "omni", AgentID: "lead", OwnerUserID: "alice",
		Title: "sync legacy live", Transcript: raw,
	}))

	// The imported row must be addressable by the CLIENT id — this is exactly
	// what the token-stream handler's GetConversationMessage does.
	imported, err := store.GetConversationMessage(ctx, chatID, clientMsgID)
	require.NoError(t, err, "the imported row must carry the client message id as its primary id")
	require.Equal(t, clientMsgID, imported.SourceMessageID)
	require.Equal(t, "human", imported.SenderType)

	// The POST /messages append with the same client id must dedup to THAT
	// row (duplicate=true) — not create a second event under another id.
	appended, duplicate, err := store.AppendConversationMessage(ctx, &ConversationMessage{
		ID: clientMsgID, ConversationID: chatID, SenderType: "human", SenderID: "alice",
		Source: "workspace_chat", SourceMessageID: clientMsgID, Status: "received",
		Content: json.RawMessage(`{"text":"привет из регрессии"}`),
	})
	require.NoError(t, err)
	require.True(t, duplicate, "the append must dedup onto the imported row")
	require.Equal(t, clientMsgID, appended.ID, "the deduped row must keep the client id — a server-side hash here strands the stream and the durable poll")

	// Entries WITHOUT a client id keep the stable legacy fallback id.
	require.NoError(t, store.SyncLegacyChat(ctx, Chat{
		ID: chatID, ProjectID: "omni", AgentID: "lead", OwnerUserID: "alice",
		Title: "sync legacy live",
		Transcript: json.RawMessage(`[{"role":"assistant","content":"legacy answer without id","at":"` + time.Now().UTC().Format(time.RFC3339Nano) + `"}]`),
	}))
	page, err := store.ListConversationMessages(ctx, chatID, 0, 10)
	require.NoError(t, err)
	require.Len(t, page, 2)
	var legacyID string
	for _, m := range page {
		if m.ID != clientMsgID {
			legacyID = m.ID
		}
	}
	require.NotEmpty(t, legacyID)
	require.True(t, len(legacyID) > len("msg-") && legacyID[:4] == "msg-", "an id-less legacy entry must fall back to the msg-hash id")
}

// TestSyncLegacyChatAdoptsDurableResponseIDLive pins the SECOND half of the
// direct-chat contract: the UI renders the durable turn response under its
// SERVER row id (result.response.id / the poll's found.id — a msg-hash the
// executor writes with source=workspace_chat_response), and the next chat sync
// re-states that entry under the chat's own source key. The import must
// converge onto the existing row by id — the source-key pre-check misses it
// and the insert hits the PK, which used to fail the whole SyncLegacyChat and
// turn EVERY PUT /v1/workspace/chats after the first direct answer into a 500
// (the 2026-12-02 «постоянно падает PUT» incident). Skipped unless
// TEMPORALITY_TEST_DATABASE_URL points at a migrated schema.
func TestSyncLegacyChatAdoptsDurableResponseIDLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	require.NoError(t, err)
	require.NoError(t, store.MigrateAll(context.Background(), "../migrations/workspace", func(string, ...any) {}))
	defer store.Close()
	ctx := context.Background()
	stamp := fmt.Sprintf("adopt-live-%d", time.Now().UnixNano())
	chatID := "chat-" + stamp
	clientMsgID := "9a8227f0-" + stamp[len(stamp)-12:]
	// The executor's durable response id exactly as runTurn computes it.
	responseID := "msg-" + stableConversationKey("response", chatID, clientMsgID)

	t.Cleanup(func() {
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation_message WHERE conversation_id=$1`, chatID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation_transport WHERE conversation_id=$1`, chatID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation WHERE id=$1`, chatID)
		_, _ = store.pool.Exec(ctx, `DELETE FROM workspace_chat WHERE id=$1`, chatID)
	})

	at := time.Now().UTC().Format(time.RFC3339Nano)
	require.NoError(t, store.SyncLegacyChat(ctx, Chat{
		ID: chatID, ProjectID: "omni", AgentID: "lead", OwnerUserID: "alice",
		Title: "adopt durable id", Transcript: json.RawMessage(`[{"id":"` + clientMsgID + `","role":"user","content":"привет","at":"` + at + `"}]`),
	}))

	// The turn completes exactly like the web dispatcher: the answer lands as a
	// msg-hash row under its own source key.
	_, duplicate, err := store.AppendConversationTurnResponse(ctx, clientMsgID, &ConversationMessage{
		ID: responseID, ConversationID: chatID, ParentMessageID: clientMsgID,
		SenderType: "agent", SenderID: "lead", MessageType: "text",
		Content: json.RawMessage(`{"text":"ответ хода"}`),
		Source:  "workspace_chat_response", SourceMessageID: clientMsgID,
	})
	require.NoError(t, err)
	require.False(t, duplicate)

	// The next sync re-states the transcript with the assistant entry carrying
	// the SERVER row id — the import must converge, not 500.
	transcript := json.RawMessage(`[
		{"id":"` + clientMsgID + `","role":"user","content":"привет","at":"` + at + `"},
		{"id":"` + responseID + `","role":"assistant","content":"ответ хода","at":"` + at + `"}
	]`)
	require.NoError(t, store.SyncLegacyChat(ctx, Chat{
		ID: chatID, ProjectID: "omni", AgentID: "lead", OwnerUserID: "alice",
		Title: "adopt durable id", Transcript: transcript,
	}), "the transcript import must treat the adopted server id as the same message")
	// …and stay idempotent on every later push of the same transcript.
	require.NoError(t, store.SyncLegacyChat(ctx, Chat{
		ID: chatID, ProjectID: "omni", AgentID: "lead", OwnerUserID: "alice",
		Title: "adopt durable id", Transcript: transcript,
	}))

	page, err := store.ListConversationMessages(ctx, chatID, 0, 10)
	require.NoError(t, err)
	require.Len(t, page, 2, "the imported response must not duplicate the durable row")
	response, err := store.GetConversationMessage(ctx, chatID, responseID)
	require.NoError(t, err)
	require.Equal(t, "workspace_chat_response", response.Source, "the durable row keeps its own source key")
	require.Equal(t, clientMsgID, response.ParentMessageID)
}
