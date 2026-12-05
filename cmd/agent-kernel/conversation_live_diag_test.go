package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

const liveDiagDSN = "postgres://temporality:temporality@localhost:54329/temporality?sslmode=disable"

func liveDiagStore(t *testing.T) (*workspace.Store, *sql.DB) {
	t.Helper()
	db, err := sql.Open("pgx", liveDiagDSN)
	if err != nil {
		t.Skipf("scratch db unavailable: %v", err)
	}
	if err := db.PingContext(context.Background()); err != nil {
		t.Skipf("scratch db unreachable: %v", err)
	}
	store, err := workspace.Open(context.Background(), liveDiagDSN)
	require.NoError(t, err)
	require.NoError(t, store.MigrateAll(context.Background(), "../../migrations/workspace", func(string, ...any) {}))
	t.Cleanup(func() { store.Close(); db.Close() })
	return store, db
}

func liveDiagLoop(t *testing.T, store *workspace.Store, server *httptest.Server) *channelInboundLoop {
	t.Helper()
	driver := matrixTestDriver(t)
	return &channelInboundLoop{
		driver:     driver,
		poller:     driver.Poller(),
		httpClient: server.Client(),
		settings: func(context.Context) (agent.ChannelSettings, error) {
			return agent.ChannelSettings{Channels: map[string]map[string]string{
				"matrix": {"homeserver": server.URL, "access_token": "tok"},
			}}, nil
		},
		store:    store,
		sourceID: "live-diag",
		log:      slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
	}
}

// Проверяем сохранение обращения и подтверждения в реальной БД после повторного poll.
func TestLiveMatrixDemoConversation(t *testing.T) {
	store, db := liveDiagStore(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, room, sender := "matrix-diag-"+suffix, "!diag-"+suffix+":hs", "@human:hs"
	root := "$diag-" + suffix
	origin := matrixConversationOrigin{RoomID: room, BotID: "@bot:hs", RootEventID: root}
	id := origin.conversationID()
	_, err := db.ExecContext(ctx, `INSERT INTO workspace_user (id, name, role, active, channels)
		VALUES ($1, 'Matrix diag', 'member', true, jsonb_build_array(jsonb_build_object(
		'type', 'matrix', 'address', $2::text, 'sender_id', $3::text, 'enabled', true)))`, owner, room, sender)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM conversation_outbox WHERE conversation_id=$1", id)
		_, _ = db.ExecContext(ctx, "DELETE FROM conversation WHERE id=$1", id)
		_, _ = db.ExecContext(ctx, "DELETE FROM workspace_user WHERE id=$1", owner)
	})

	var sent testSink
	server := matrixIntakeHomeServer(t, room, []any{matrixTextEvent(root, room, sender, "Смета А")}, &sent)
	for range 2 {
		loop := liveDiagLoop(t, store, server)
		loop.intakeEnabled = true
		loop.intake = func(context.Context, agent.InboundMessage, string) (string, error) {
			t.Fatal("обращение в демонстрационном режиме не запускает Intake")
			return "", nil
		}
		_, err := loop.cycle(ctx)
		require.NoError(t, err)
	}
	conversation, err := store.GetConversation(ctx, id)
	require.NoError(t, err)
	require.Equal(t, owner, conversation.OwnerID)
	messages, err := store.ListConversationMessages(ctx, id, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, root, messages[0].SourceThreadID)
	status, err := store.ConversationOutboxStatus(ctx, id, matrixConfirmationOutboxID(id))
	require.NoError(t, err)
	require.Equal(t, "pending", status)
	tasks, err := store.ListConversationTasks(ctx, id)
	require.NoError(t, err)
	require.Empty(t, tasks)
}
