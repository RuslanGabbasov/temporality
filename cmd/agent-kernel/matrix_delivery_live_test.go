package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

func TestMatrixQuestionAndEarlyReplyRecoverAfterRestartLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	ws, err := workspace.Open(ctx, dsn)
	require.NoError(t, err)
	defer ws.Close()
	require.NoError(t, ws.MigrateAll(ctx, "../../migrations/workspace", func(string, ...any) {}))
	db, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer db.Close(ctx)

	id := fmt.Sprintf("matrix-early-%d", time.Now().UnixNano())
	origin := matrixConversationOrigin{RoomID: "!" + id + ":hs", BotID: "@bot:hs", RootEventID: "$" + id}
	conversationID := origin.conversationID()
	sender := "@" + id + ":hs"
	user := workspace.User{ID: id, Name: id, Role: "admin", Channels: []workspace.UserChannel{
		{Type: "matrix", Address: origin.RoomID, SenderID: sender, Enabled: true},
	}}
	require.NoError(t, ws.CreateUser(ctx, &user))
	defer ws.DeleteUser(ctx, user.ID)
	project := workspace.Project{ID: id, Name: id}
	require.NoError(t, ws.CreateProject(ctx, &project))
	defer ws.DeleteProject(ctx, project.ID)
	metadata, err := json.Marshal(origin)
	require.NoError(t, err)
	require.NoError(t, ws.CreateConversation(ctx, &workspace.Conversation{ID: conversationID, OwnerID: id, Metadata: metadata}))
	defer db.Exec(ctx, `DELETE FROM conversation WHERE id=$1`, conversationID)
	require.NoError(t, ws.LinkConversationTask(ctx, conversationID, "", id, id, id, "active"))

	var accepted, requests int
	var matrixMu sync.Mutex
	var modelCalls atomic.Int32
	replies := make(chan agent.Approval, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/whoami"):
			fmt.Fprintf(w, `{"user_id":%q}`, origin.BotID)
		case strings.HasSuffix(r.URL.Path, "/temporality-event-"+id):
			matrixMu.Lock()
			defer matrixMu.Unlock()
			requests++
			switch requests {
			case 1:
				w.WriteHeader(http.StatusTooManyRequests)
			case 2:
				w.WriteHeader(http.StatusBadGateway)
			case 3:
				w.WriteHeader(http.StatusForbidden)
			case 4:
				// Matrix принял событие, но процесс потерял HTTP-ответ.
				accepted++
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				conn.Close()
			default:
				fmt.Fprint(w, `{"event_id":"$question"}`)
			}
		default:
			fmt.Fprint(w, `{"event_id":"$notice"}`)
		}
	}))
	defer server.Close()

	newWorker := func() (*conversationOutboxLoop, *channelInboundLoop) {
		transport := newOutboxTransportLoop(t, server, "matrix")
		transport.store, transport.selfID = ws, origin.BotID
		transport.resolveRun = func(context.Context, string, string) (workspace.Run, error) {
			return workspace.Run{ID: id, TaskID: id, ProjectID: id, Status: "running"}, nil
		}
		transport.signal = func(_ context.Context, _ string, response agent.Approval) error {
			replies <- response
			return nil
		}
		transport.turn = func(context.Context, workspace.Conversation, []workspace.ConversationMessage, string, []string) (string, error) {
			modelCalls.Add(1)
			return "unexpected conversation turn", nil
		}
		return &conversationOutboxLoop{
			store: ws, lookup: func(string) *channelInboundLoop { return transport }, log: transport.log,
		}, transport
	}
	ask := workspace.HumanRequest{ID: id, ProjectID: id, RunID: id, ResolvedUser: id, Channel: "matrix",
		Question: "Согласовать действие?", MatrixApprovalHash: "current-version", ThreadRef: origin.RootEventID,
		MatrixConversationID: conversationID}
	event := workspace.ConversationOutboxEvent{ID: "matrix-question-" + id, ConversationID: conversationID, EventType: "question"}
	event.Payload, err = json.Marshal(conversationMessagePayload{
		Channel: "matrix", Address: origin.RoomID, Thread: ask.ThreadRef, Text: ask.Question, MatrixOwnerID: id,
		MatrixSender: sender, MatrixBotID: origin.BotID, MatrixTransactionID: id, HumanRequestID: id, ApprovalHash: ask.MatrixApprovalHash,
	})
	require.NoError(t, err)
	reply := agent.InboundMessage{ID: "$" + id + "-reply", Channel: "matrix", ChatID: origin.RoomID, Sender: sender,
		ReplyTo: "$question", Text: "да", Timestamp: time.Now()}
	pendingID := stableConversationMessageID("matrix-pending-reply", origin.BotID, reply.ID)
	defer db.Exec(ctx, `DELETE FROM human_request WHERE id=$1`, id)
	defer db.Exec(ctx, `DELETE FROM conversation_outbox WHERE conversation_id=$1 OR id=$2`, conversationID, pendingID)
	require.NoError(t, ws.QueueMatrixHumanRequest(ctx, &ask, event))
	require.NoError(t, ws.QueueMatrixHumanRequest(ctx, &ask, event))

	// Каждый новый обработчик читает состояние заново. Сдвигаем окно повтора без сна.
	try := func(worker *conversationOutboxLoop, eventID string, expected string) {
		t.Helper()
		var claimed workspace.ConversationOutboxEvent
		err := db.QueryRow(ctx, `UPDATE conversation_outbox SET status='processing', next_attempt_at=now()+interval '1 minute'
			WHERE id=$1 AND status='pending'
			RETURNING id, conversation_id, event_type, payload, attempts, created_at, next_attempt_at`, eventID).
			Scan(&claimed.ID, &claimed.ConversationID, &claimed.EventType, &claimed.Payload, &claimed.Attempts, &claimed.CreatedAt, &claimed.NextAttemptAt)
		if err == nil {
			worker.deliver(ctx, claimed)
		} else {
			require.ErrorIs(t, err, pgx.ErrNoRows)
		}
		var status string
		require.NoError(t, db.QueryRow(ctx, `SELECT status FROM conversation_outbox WHERE id=$1`, eventID).Scan(&status))
		require.Equal(t, expected, status)
	}
	worker, transport := newWorker()
	try(worker, event.ID, "pending")
	try(worker, event.ID, "pending")
	try(worker, event.ID, "failed")
	diagnostics, err := ws.ListMatrixInboxDiagnostics(ctx, id, 50)
	require.NoError(t, err)
	require.Contains(t, string(diagnostics), `"attempts": 3`)
	require.Contains(t, string(diagnostics), `"status": "failed"`)
	require.ErrorIs(t, ws.RequeueMatrixOutboxEvent(ctx, "other", conversationID, event.ID), workspace.ErrNotFound)
	require.NoError(t, ws.RequeueMatrixOutboxEvent(ctx, id, conversationID, event.ID))
	try(worker, event.ID, "pending")
	stored, err := ws.GetHumanRequest(ctx, id)
	require.NoError(t, err)
	require.Empty(t, stored.SourceMessageRef)

	require.True(t, transport.routeMessages(ctx, []agent.InboundMessage{reply, reply}, nil))
	try(worker, pendingID, "pending")
	require.Empty(t, replies)

	worker, transport = newWorker()
	try(worker, event.ID, "delivered")
	try(worker, pendingID, "delivered")
	select {
	case response := <-replies:
		require.Equal(t, agent.Approval{OperationID: id, ArgumentsHash: "current-version", ActorID: id, Approved: true, Response: "да"}, response)
	case <-time.After(5 * time.Second):
		t.Fatal("сохранённый Reply не дошёл до исполнителя")
	}
	require.Eventually(t, func() bool {
		row, err := ws.GetHumanRequest(ctx, id)
		return err == nil && row.Status == workspace.HumanStatusAnswered && row.SourceMessageRef == "$question"
	}, 5*time.Second, 20*time.Millisecond)
	require.True(t, transport.routeMessages(ctx, []agent.InboundMessage{reply}, nil))
	closedReply := reply
	closedReply.ID += "-closed"
	require.True(t, transport.routeMessages(ctx, []agent.InboundMessage{closedReply}, nil))
	require.Eventually(t, func() bool {
		messages, err := ws.ListConversationMessages(ctx, conversationID, 0, 50)
		if err != nil {
			return false
		}
		for _, message := range messages {
			if strings.Contains(conversationMessageText(message.Content), "недействителен") {
				return true
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond)
	foreignReply := reply
	foreignReply.Sender = "@foreign:hs"
	step, err := transport.reconcileMatrixPendingReply(ctx, workspace.ConversationOutboxEvent{CreatedAt: time.Now()},
		matrixPendingReply{OwnerID: id, BotID: origin.BotID, Message: foreignReply})
	require.Equal(t, outboxFailed, step)
	require.ErrorIs(t, err, workspace.ErrConflict)
	require.Empty(t, replies)
	require.Zero(t, modelCalls.Load())

	// Итог переживает две смены обработчика и ожидание дольше двух часов.
	resultID := "matrix-long-result-" + id
	resultPayload, err := json.Marshal(runAnswerPayload{Channel: "matrix", Project: id, RunID: id, ConversationID: conversationID,
		MatrixReply: &conversationMessagePayload{Channel: "matrix", Address: origin.RoomID, Thread: origin.RootEventID,
			MatrixOwnerID: id, MatrixSender: sender, MatrixBotID: origin.BotID, MatrixTransactionID: resultID}})
	require.NoError(t, err)
	require.NoError(t, ws.EnqueueConversationOutboxEvent(ctx, &workspace.ConversationOutboxEvent{
		ID: resultID, ConversationID: conversationID, EventType: workspace.OutboxRunAnswer, Payload: resultPayload,
	}))
	_, err = db.Exec(ctx, `UPDATE conversation_outbox SET created_at=now()-interval '3 hours' WHERE id=$1`, resultID)
	require.NoError(t, err)
	worker, _ = newWorker()
	try(worker, resultID, "pending")
	worker, transport = newWorker()
	transport.resolveRun = func(context.Context, string, string) (workspace.Run, error) {
		return workspace.Run{ID: id, TaskID: id, ProjectID: id, Status: "completed", Answer: "Долгий запуск завершён"}, nil
	}
	try(worker, resultID, "delivered")
	tasks, err := ws.ListConversationTasks(ctx, conversationID)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.Equal(t, "completed", tasks[0].Status)
	matrixMu.Lock()
	defer matrixMu.Unlock()
	require.Equal(t, 5, requests)
	require.Equal(t, 1, accepted)
}
