package main

// Conversation Turn 2.0 (docs/conversational-runtime-refactoring.md §3, §8):
// turns are independent execution units — two messages of ONE conversation
// run concurrently and never wait for each other; the per-row claim with a
// lease replaces the conversation-wide advisory lock; the answer and the turn
// completion commit atomically. These tests pin the Phase 1 acceptance
// criterion: «Два сообщения одного Conversation обрабатываются одновременно.
// Их ответы сохраняются корректно, не теряются и не блокируют друг друга».

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

func seedTurnConversation(t *testing.T, store *memoryConversationStore, convID string, messageIDs ...string) workspace.Conversation {
	t.Helper()
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: convID, OwnerID: "alice", AgentID: "lead"}))
	for _, id := range messageIDs {
		_, _, err := store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
			ID: id, ConversationID: convID, SenderType: "human", Source: "workspace_chat",
			Status: "queued", Content: json.RawMessage(`{"text":"вопрос"}`),
		})
		require.NoError(t, err)
	}
	conv, err := store.GetConversation(context.Background(), convID)
	require.NoError(t, err)
	return conv
}

// The Phase 1 acceptance criterion: both turns must START before either
// finishes. The old conversation-wide lock serialized model calls — this gate
// would deadlock it (the second call never arrives before the first returns).
func TestConversationTurnsRunConcurrently(t *testing.T) {
	store := newMemoryConversationStore()
	conv := seedTurnConversation(t, store, "conv-par", "q-1", "q-2")
	m1, err := store.GetConversationMessage(context.Background(), "conv-par", "q-1")
	require.NoError(t, err)
	m2, err := store.GetConversationMessage(context.Background(), "conv-par", "q-2")
	require.NoError(t, err)

	started := make(chan string, 2)
	release := make(chan struct{})
	dispatcher := &webTurnDispatcher{store: store, log: slog.Default(), turn: func(_ context.Context, _ workspace.Conversation, _ []workspace.ConversationMessage, tokenKey string) (string, error) {
		started <- tokenKey
		<-release
		return "ответ готов", nil
	}}
	go dispatcher.runTurn(conv, m1)
	go dispatcher.runTurn(conv, m2)

	var seen []string
	for i := 0; i < 2; i++ {
		select {
		case key := <-started:
			seen = append(seen, key)
		case <-time.After(5 * time.Second):
			t.Fatalf("turn %d never started while the other was running — turns are serialized again (%v)", i+1, seen)
		}
	}
	close(release)

	require.Eventually(t, func() bool {
		a, err1 := store.GetConversationMessage(context.Background(), "conv-par", "q-1")
		b, err2 := store.GetConversationMessage(context.Background(), "conv-par", "q-2")
		return err1 == nil && err2 == nil && a.Status == "completed" && b.Status == "completed"
	}, 5*time.Second, 10*time.Millisecond, "both answers must commit")

	// Both responses are durable and each hangs under ITS OWN message.
	for _, id := range []string{"q-1", "q-2"} {
		response, found := findWebTurnResponse(context.Background(), store, "conv-par", id)
		require.True(t, found, "response of %s", id)
		require.Equal(t, id, response.ParentMessageID)
	}
	// …and both turns are closed exactly once (attempt 1 — no double run).
	for _, id := range []string{"q-1", "q-2"} {
		turn, err := store.GetConversationTurnByMessage(context.Background(), "conv-par", id)
		require.NoError(t, err)
		require.Equal(t, workspace.TurnCompleted, turn.Status)
		require.Equal(t, 1, turn.Attempt)
	}
}

// Политика dispatch (жалоба «второе сообщение во время раздумий порождает
// новый контекст»): реплика, отправленная пока ход в полёте, докидывается в
// контекст этого хода на границе шага (как run.user_note) — собственный ход
// ей не нужен. Сам runTurn при этом остаётся независимым (критерий Phase 1
// выше — про отсутствие разговорной блокировки — не меняется).
func TestConversationTurnDispatchAbsorbsMidFlightMessages(t *testing.T) {
	store := newMemoryConversationStore()
	conv := seedTurnConversation(t, store, "conv-absorb", "q-1")
	m1, err := store.GetConversationMessage(context.Background(), "conv-absorb", "q-1")
	require.NoError(t, err)

	started := make(chan struct{})
	release := make(chan struct{})
	notesSeen := make(chan []string, 1)
	dispatcher := &webTurnDispatcher{store: store, log: slog.Default(), turn: func(ctx context.Context, _ workspace.Conversation, _ []workspace.ConversationMessage, _ string) (string, error) {
		close(started)
		<-release
		// Граница шага: ход забирает докинутые реплики в свой контекст.
		absorb := conversationAbsorbFrom(ctx)
		var texts []string
		for _, note := range absorb() {
			texts = append(texts, note.Content)
		}
		notesSeen <- texts
		return "ответ по обеим репликам", nil
	}}

	require.False(t, dispatcher.dispatch(conv, m1), "первая реплика уходит в ход")
	<-started
	// Вторая реплика во время «раздумий»: поглощается, своего хода не порождает.
	_, _, err = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "q-2", ConversationID: conv.ID, SenderType: "human", Source: "workspace_chat",
		Status: "queued", Content: json.RawMessage(`{"text":"и ещё ссылка"}`),
	})
	require.NoError(t, err)
	m2, err := store.GetConversationMessage(context.Background(), "conv-absorb", "q-2")
	require.NoError(t, err)
	require.True(t, dispatcher.dispatch(conv, m2), "реплика во время хода поглощается")

	close(release)
	select {
	case notes := <-notesSeen:
		require.Len(t, notes, 1)
		require.Contains(t, notes[0], "и ещё ссылка")
	case <-time.After(5 * time.Second):
		t.Fatal("ход не дождался докидки")
	}
	// Ответ ложится под первую реплику; поглощённая закрыта как исполненная.
	require.Eventually(t, func() bool {
		a, err1 := store.GetConversationMessage(context.Background(), "conv-absorb", "q-1")
		b, err2 := store.GetConversationMessage(context.Background(), "conv-absorb", "q-2")
		return err1 == nil && err2 == nil && a.Status == "completed" && b.Status == "completed"
	}, 5*time.Second, 10*time.Millisecond, "обе реплики закрыты одним ответом")
	response, found := findWebTurnResponse(context.Background(), store, "conv-absorb", "q-1")
	require.True(t, found, "ответ закреплён за исходной репликой")
	require.Equal(t, "q-1", response.ParentMessageID)
}

// Phase 6 load check (§16.4 «Параллельность»): fan out N=6 turns of ONE
// conversation — every turn must be in flight before any of them completes,
// and all six answers must land under their own messages without loss or a
// second run. The old conversation-wide lock serialized this fan-out.
func TestConversationTurnsFanOut(t *testing.T) {
	const fan = 6
	store := newMemoryConversationStore()
	ids := make([]string, fan)
	for i := range ids {
		ids[i] = fmt.Sprintf("q-%d", i+1)
	}
	conv := seedTurnConversation(t, store, "conv-fan", ids...)
	messages := make([]workspace.ConversationMessage, fan)
	for i, id := range ids {
		message, err := store.GetConversationMessage(context.Background(), "conv-fan", id)
		require.NoError(t, err)
		messages[i] = message
	}

	started := make(chan string, fan)
	release := make(chan struct{})
	dispatcher := &webTurnDispatcher{store: store, log: slog.Default(), turn: func(_ context.Context, _ workspace.Conversation, _ []workspace.ConversationMessage, tokenKey string) (string, error) {
		started <- tokenKey
		<-release
		return "ответ готов", nil
	}}
	for _, message := range messages {
		go dispatcher.runTurn(conv, message)
	}

	seen := make(map[string]bool, fan)
	for i := 0; i < fan; i++ {
		select {
		case key := <-started:
			seen[key] = true
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of %d turns started before the first completed — turns are serialized again (%v)", len(seen), fan, seen)
		}
	}
	require.Len(t, seen, fan, "each turn runs on its own token stream")
	close(release)

	require.Eventually(t, func() bool {
		for _, id := range ids {
			message, err := store.GetConversationMessage(context.Background(), "conv-fan", id)
			if err != nil || message.Status != "completed" {
				return false
			}
		}
		return true
	}, 5*time.Second, 10*time.Millisecond, "all %d answers must commit", fan)

	for _, id := range ids {
		response, found := findWebTurnResponse(context.Background(), store, "conv-fan", id)
		require.True(t, found, "response of %s", id)
		require.Equal(t, id, response.ParentMessageID)
		turn, err := store.GetConversationTurnByMessage(context.Background(), "conv-fan", id)
		require.NoError(t, err)
		require.Equal(t, workspace.TurnCompleted, turn.Status)
		require.Equal(t, 1, turn.Attempt, "turn of %s must run exactly once", id)
	}
}

// Claim semantics (§8.2): one live lease per turn, expired leases re-admit,
// terminal turns never run again.
func TestConversationTurnClaimLifecycle(t *testing.T) {
	store := newMemoryConversationStore()
	conv := seedTurnConversation(t, store, "conv-claim", "m-1")
	message, err := store.GetConversationMessage(context.Background(), "conv-claim", "m-1")
	require.NoError(t, err)
	turn, created, err := store.CreateConversationTurn(context.Background(), &workspace.ConversationTurn{
		ID: "turn-1", ConversationID: conv.ID, MessageID: message.ID,
		Sequence: message.Sequence, ThroughSeq: message.Sequence,
	})
	require.NoError(t, err)
	require.True(t, created)

	// Idempotent registration: the same message never grows a second turn.
	dup, created, err := store.CreateConversationTurn(context.Background(), &workspace.ConversationTurn{
		ID: "turn-2", ConversationID: conv.ID, MessageID: message.ID,
		Sequence: message.Sequence, ThroughSeq: message.Sequence,
	})
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, "turn-1", dup.ID)

	// First claim wins; a second worker is refused while the lease lives.
	claimed, err := store.ClaimConversationTurn(context.Background(), turn.ID, "worker-a", time.Minute)
	require.NoError(t, err)
	require.Equal(t, 1, claimed.Attempt)
	_, err = store.ClaimConversationTurn(context.Background(), turn.ID, "worker-b", time.Minute)
	require.ErrorIs(t, err, workspace.ErrNotFound)

	// Heartbeat belongs to the lease owner only.
	require.ErrorIs(t, store.RenewConversationTurnLease(context.Background(), turn.ID, "worker-b", time.Minute), workspace.ErrNotFound)
	require.NoError(t, store.RenewConversationTurnLease(context.Background(), turn.ID, "worker-a", time.Minute))

	// A retryable failure releases the lease and re-admits the turn.
	require.NoError(t, store.FailConversationTurn(context.Background(), turn.ID, workspace.TurnRetryableFailed, "model exploded"))
	reclaimed, err := store.ClaimConversationTurn(context.Background(), turn.ID, "worker-b", time.Minute)
	require.NoError(t, err)
	require.Equal(t, 2, reclaimed.Attempt, "the recovery claim is a new attempt")

	// Terminal turns never run again.
	require.NoError(t, store.FailConversationTurn(context.Background(), turn.ID, workspace.TurnFailed, "permanent"))
	_, err = store.ClaimConversationTurn(context.Background(), turn.ID, "worker-a", time.Minute)
	require.ErrorIs(t, err, workspace.ErrNotFound)
}

// A dead worker is recovered per-ROW: the dispatch waits for nobody (a live
// lease keeps the turn with its owner), and an expired lease hands the turn
// to the next worker — the answer lands exactly once.
func TestConversationTurnLeaseExpiryRecoversWithoutBlocking(t *testing.T) {
	store := newMemoryConversationStore()
	conv := seedTurnConversation(t, store, "conv-lease", "m-1", "m-2")
	m1, err := store.GetConversationMessage(context.Background(), "conv-lease", "m-1")
	require.NoError(t, err)
	m2, err := store.GetConversationMessage(context.Background(), "conv-lease", "m-2")
	require.NoError(t, err)

	var runs int32
	dispatcher := &webTurnDispatcher{store: store, log: slog.Default(), turn: func(context.Context, workspace.Conversation, []workspace.ConversationMessage, string) (string, error) {
		atomic.AddInt32(&runs, 1)
		return "ответ", nil
	}}

	// (a) A LIVE lease keeps the turn with its owner: the dispatch is a no-op,
	// never a wait — the old conversation-wide lock parked this goroutine.
	turn1, ok := dispatcher.resolveTurn(context.Background(), store, conv, m1)
	require.True(t, ok)
	_, err = store.ClaimConversationTurn(context.Background(), turn1.ID, "dead-worker", time.Minute)
	require.NoError(t, err)
	done := make(chan struct{})
	go func() { dispatcher.runTurn(conv, m1); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runTurn must not wait for a live lease — it should return immediately")
	}
	require.EqualValues(t, 0, atomic.LoadInt32(&runs), "a live lease keeps the turn with its owner")

	// (b) An EXPIRED lease is recoverable: the next dispatch takes the turn
	// over and the answer lands exactly once.
	turn2, ok := dispatcher.resolveTurn(context.Background(), store, conv, m2)
	require.True(t, ok)
	_, err = store.ClaimConversationTurn(context.Background(), turn2.ID, "dead-worker", -time.Nanosecond) // expired on arrival
	require.NoError(t, err)
	dispatcher.runTurn(conv, m2)
	require.EqualValues(t, 1, atomic.LoadInt32(&runs), "the recovery claim runs the turn exactly once")
	final, err := store.GetConversationTurn(context.Background(), turn2.ID)
	require.NoError(t, err)
	require.Equal(t, workspace.TurnCompleted, final.Status)
	require.Equal(t, 2, final.Attempt, "the recovery claim is a new attempt")
}

// §11.1/§11.2: POST /messages returns the turn, GET .../turns/{id} reports
// its lifecycle — the admin-visible surface of the new runtime.
func TestConversationTurnHTTPSurface(t *testing.T) {
	store := newMemoryConversationStore()
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-api", OwnerID: "alice", AgentID: "lead"}))
	gate, err := controlplane.NewGate("writer:alice:writer:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	dispatcher := RegisterConversationRoutes(mux, gate, store, slog.Default(), kernelagent.NewTokenBus(),
		func(context.Context, workspace.Conversation, []workspace.ConversationMessage, string) (string, error) {
			return "привет", nil
		})
	require.NotNil(t, dispatcher)
	server := httptest.NewServer(gate.Authenticate(mux))
	defer server.Close()

	body := `{"id":"api-msg-1","content":{"text":"вопрос"}}`
	req, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/conversations/conv-api/messages", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer writer")
	req.Header.Set("Content-Type", "application/json")
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	require.Equal(t, 202, resp.StatusCode, string(raw))

	var accepted struct {
		Message workspace.ConversationMessage `json:"message"`
		Turn    workspace.ConversationTurn    `json:"turn"`
	}
	require.NoError(t, json.Unmarshal(raw, &accepted))
	require.Equal(t, "api-msg-1", accepted.Message.ID)
	require.NotEmpty(t, accepted.Turn.ID)
	require.Equal(t, "api-msg-1", accepted.Turn.MessageID)
	require.Equal(t, accepted.Message.Sequence, accepted.Turn.ThroughSeq, "the turn freezes its history boundary at the message")

	// The turn state endpoint (§11.2) reports the lifecycle.
	require.Eventually(t, func() bool {
		req, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/conversations/conv-api/turns/"+accepted.Turn.ID, nil)
		req.Header.Set("Authorization", "Bearer writer")
		resp, err := server.Client().Do(req)
		if err != nil || resp.StatusCode != 200 {
			return false
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var turn workspace.ConversationTurn
		if json.Unmarshal(raw, &turn) != nil {
			return false
		}
		return turn.Status == workspace.TurnCompleted && turn.CompletedAt != nil
	}, 5*time.Second, 10*time.Millisecond, "the turn completes and reports itself")

	// A turn of ANOTHER conversation is a 404, never a leak.
	req, _ = http.NewRequest(http.MethodGet, server.URL+"/v1/conversations/conv-api/turns/turn-of-someone-else", nil)
	req.Header.Set("Authorization", "Bearer writer")
	resp2, err := server.Client().Do(req)
	require.NoError(t, err)
	defer resp2.Body.Close()
	require.Equal(t, 404, resp2.StatusCode)
}

// The turn snapshot (§3.3/§3.4) freezes through_seq and the task state at
// decision time — later answers of parallel turns never rewrite it.
func TestConversationTurnContextSnapshotFreezesThroughSeq(t *testing.T) {
	store := newMemoryConversationStore()
	conv := seedTurnConversation(t, store, "conv-snap", "m-1", "m-2")
	message, err := store.GetConversationMessage(context.Background(), "conv-snap", "m-2")
	require.NoError(t, err)
	snapshot := buildTurnContext(context.Background(), store, conv, message)
	var parsed struct {
		ThroughSeq     int64 `json:"through_seq"`
		ActiveTasks    []any `json:"active_tasks"`
		ExplicitTarget any   `json:"explicit_target"`
	}
	require.NoError(t, json.Unmarshal(snapshot, &parsed))
	require.Equal(t, message.Sequence, parsed.ThroughSeq)
	require.NotNil(t, parsed.ActiveTasks)
	require.Nil(t, parsed.ExplicitTarget)
}

// A lost race on the response commit must not produce a second answer: the
// stable response id converges and the turn still closes (§8.4).
func TestConversationTurnCompleteIsIdempotent(t *testing.T) {
	store := newMemoryConversationStore()
	conv := seedTurnConversation(t, store, "conv-idem", "m-1")
	message, err := store.GetConversationMessage(context.Background(), "conv-idem", "m-1")
	require.NoError(t, err)
	turn, ok := (&webTurnDispatcher{store: store, log: slog.Default()}).resolveTurn(context.Background(), store, conv, message)
	require.True(t, ok)
	_, err = store.ClaimConversationTurn(context.Background(), turn.ID, "w", time.Minute)
	require.NoError(t, err)

	response := &workspace.ConversationMessage{
		ID: stableConversationMessageID("response", conv.ID, message.ID), ConversationID: conv.ID,
		ParentMessageID: message.ID, SenderType: "agent", SenderID: "lead",
		Source: "workspace_chat_response", SourceMessageID: message.ID,
		Content: json.RawMessage(`{"text":"ответ"}`),
	}
	first, dup, err := store.CompleteConversationTurnResponse(context.Background(), turn.ID, response)
	require.NoError(t, err)
	require.False(t, dup)
	require.Equal(t, response.ID, first.ID)

	second, dup, err := store.CompleteConversationTurnResponse(context.Background(), turn.ID, response)
	require.NoError(t, err)
	require.True(t, dup)
	require.Equal(t, first.ID, second.ID)
	// Exactly one response row exists and the turn is closed.
	require.Equal(t, 1, func() int {
		rows, _ := store.ListConversationMessages(context.Background(), conv.ID, 0, 100)
		count := 0
		for _, row := range rows {
			if row.SenderType == "agent" {
				count++
			}
		}
		return count
	}())
	final, err := store.GetConversationTurn(context.Background(), turn.ID)
	require.NoError(t, err)
	require.Equal(t, workspace.TurnCompleted, final.Status)
}
