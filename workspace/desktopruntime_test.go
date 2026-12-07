package workspace

// Персистентность Local Runtime Desktop-протокола (desktopruntime.go): SQL-форма
// фильтра очереди (чистый тест) и live round-trip реестра узлов и tool requests
// по TEMPORALITY_TEST_DATABASE_URL (как workos_live_test.go), включая
// пересоздание Store поверх той же базы — «рестарт» ядра не теряет очередь.

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDesktopToolRequestFilterWhere(t *testing.T) {
	where, args := DesktopToolRequestFilter{}.where()
	require.Empty(t, where)
	require.Empty(t, args)

	where, args = DesktopToolRequestFilter{UserID: "u1", NodeID: "n1", Status: "running", Open: true}.where()
	require.Equal(t,
		" WHERE user_id = $1 AND node_id = $2 AND status = $3 AND status NOT IN ('completed','failed','denied','cancelled')",
		where)
	require.Equal(t, []any{"u1", "n1", "running"}, args)

	// Только незавершённые: guard терминальности есть и без остальных фильтров.
	where, args = DesktopToolRequestFilter{Open: true}.where()
	require.Equal(t, " WHERE status NOT IN ('completed','failed','denied','cancelled')", where)
	require.Empty(t, args)
}

func desktopRuntimeLiveStore(t *testing.T) *Store {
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

func TestDesktopRuntimeNodesLive(t *testing.T) {
	store := desktopRuntimeLiveStore(t)
	ctx := context.Background()
	// Фиксированные id: прошлые прогоны не должны ломать следующие.
	_, _ = store.pool.Exec(ctx, `DELETE FROM desktop_execution_node WHERE id IN ('dsk-node-live-1','dsk-node-live-2')`)

	now := time.Now().UTC().Truncate(time.Microsecond)
	node := DesktopExecutionNode{
		ID: "dsk-node-live-1", Owner: "u1", OS: "macos", ClientVersion: "0.1",
		AvailableTools: []string{"shell", "docker"}, SecurityStatus: "ok",
		RegisteredAt: now, LastSeenAt: &now,
	}

	// Первая регистрация — новая, повторная — идемпотентна (без дубликата).
	existed, err := store.UpsertExecutionNode(ctx, node)
	require.NoError(t, err)
	require.False(t, existed)
	existed, err = store.UpsertExecutionNode(ctx, node)
	require.NoError(t, err)
	require.True(t, existed)

	got, err := store.GetExecutionNode(ctx, node.ID)
	require.NoError(t, err)
	require.Equal(t, "u1", got.Owner)
	require.Equal(t, []string{"shell", "docker"}, got.AvailableTools)
	require.Nil(t, got.RevokedAt)
	require.WithinDuration(t, now, *got.LastSeenAt, time.Microsecond)

	// Heartbeat двигает last_seen_at.
	later := now.Add(time.Minute)
	require.NoError(t, store.TouchNodeHeartbeat(ctx, node.ID, later))
	got, err = store.GetExecutionNode(ctx, node.ID)
	require.NoError(t, err)
	require.WithinDuration(t, later, *got.LastSeenAt, time.Microsecond)

	// Изоляция владельцев: чужой список пуст.
	other, err := store.ListExecutionNodes(ctx, "u2")
	require.NoError(t, err)
	require.Empty(t, other)

	// Отзыв фиксируется в revoked_at; перерегистрация его снимает.
	require.NoError(t, store.RevokeExecutionNode(ctx, node.ID))
	got, err = store.GetExecutionNode(ctx, node.ID)
	require.NoError(t, err)
	require.NotNil(t, got.RevokedAt)
	node.RegisteredAt = later
	_, err = store.UpsertExecutionNode(ctx, node)
	require.NoError(t, err)
	got, err = store.GetExecutionNode(ctx, node.ID)
	require.NoError(t, err)
	require.Nil(t, got.RevokedAt)

	// ErrNotFound для неизвестного узла.
	_, err = store.GetExecutionNode(ctx, "dsk-node-absent")
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, store.TouchNodeHeartbeat(ctx, "dsk-node-absent", now), ErrNotFound)
	require.ErrorIs(t, store.RevokeExecutionNode(ctx, "dsk-node-absent"), ErrNotFound)
}

func TestDesktopRuntimeToolRequestsLive(t *testing.T) {
	store := desktopRuntimeLiveStore(t)
	ctx := context.Background()
	_, _ = store.pool.Exec(ctx, `DELETE FROM desktop_tool_request WHERE request_id LIKE 'dsk-req-live-%'`)

	now := time.Now().UTC().Truncate(time.Microsecond)
	expires := now.Add(time.Hour)
	finished := now.Add(2 * time.Minute)
	request := DesktopToolRequest{
		RequestID:          "dsk-req-live-1",
		UserID:             "u1",
		NodeID:             "dsk-node-live-1",
		AgentID:            "agent-1",
		ToolID:             "shell",
		ToolVersion:        "1.0",
		Arguments:          json.RawMessage(`{"command":"echo","n":1.5}`),
		WorkingDirectory:   "/work",
		RequestedResources: []string{"shell"},
		ExpectedEffects:    []string{"process spawn"},
		RiskContext:        json.RawMessage(`{"level":"low"}`),
		Project:            "proj-1",
		OperationID:        "run-1/turn/01/call-1",
		PayloadHash:        "sha256:abc",
		TimeoutSeconds:     desktopInt64Ptr(60),
		ExpiresAt:          &expires,
		CreatedAt:          now,
		AuthorizedAt:       now,
		SessionID:          "session-live-1",
		Status:             "authorized",
	}

	// Вставка идемпотентна по request_id (повторная доставка не плодит строки).
	inserted, err := store.InsertToolRequest(ctx, request)
	require.NoError(t, err)
	require.True(t, inserted)
	inserted, err = store.InsertToolRequest(ctx, request)
	require.NoError(t, err)
	require.False(t, inserted)

	got, err := store.GetToolRequest(ctx, request.RequestID)
	require.NoError(t, err)
	require.Equal(t, "session-live-1", got.SessionID)
	require.Equal(t, "/work", got.WorkingDirectory)
	require.JSONEq(t, `{"command":"echo","n":1.5}`, string(got.Arguments))
	require.JSONEq(t, `{"level":"low"}`, string(got.RiskContext))
	require.Equal(t, []string{"shell"}, got.RequestedResources)
	require.Equal(t, []string{"process spawn"}, got.ExpectedEffects)
	require.Equal(t, int64(60), *got.TimeoutSeconds)
	require.Nil(t, got.StartedAt)
	require.Nil(t, got.FinishedAt)
	require.Nil(t, got.Result)

	// Жизненный цикл: authorized → running → completed с результатом.
	updated, err := store.UpdateToolRequestStatus(ctx, request.RequestID, "running", nil, nil)
	require.NoError(t, err)
	require.True(t, updated)
	updated, err = store.UpdateToolRequestStatus(ctx, request.RequestID, "running", nil, nil)
	require.NoError(t, err)
	require.False(t, updated, "повторный переход в running не должен считаться переходом")

	exitCode := 0
	result := &DesktopToolResult{
		Status:          "completed",
		ExitCode:        &exitCode,
		Output:          "hi\n",
		OutputTruncated: false,
		ResultData:      json.RawMessage(`{"ok":true}`),
		Redactions:      json.RawMessage(`[{"kind":"api_key","count":1}]`),
		Provenance:      json.RawMessage(`{"node_id":"dsk-node-live-1","session_id":"session-live-1","tool_id":"shell"}`),
		FinishedAt:      &finished,
	}
	updated, err = store.UpdateToolRequestStatus(ctx, request.RequestID, "completed", &finished, result)
	require.NoError(t, err)
	require.True(t, updated)

	// Терминальное состояние финально.
	updated, err = store.UpdateToolRequestStatus(ctx, request.RequestID, "failed", &finished, nil)
	require.NoError(t, err)
	require.False(t, updated)

	got, err = store.GetToolRequest(ctx, request.RequestID)
	require.NoError(t, err)
	require.Equal(t, "completed", got.Status)
	require.NotNil(t, got.StartedAt, "момент перехода в running должен фиксироваться")
	require.WithinDuration(t, finished, *got.FinishedAt, time.Microsecond)
	require.NotNil(t, got.Result)
	require.Equal(t, "completed", got.Result.Status)
	require.Equal(t, 0, *got.Result.ExitCode)
	require.Equal(t, "hi\n", got.Result.Output)
	require.JSONEq(t, `{"ok":true}`, string(got.Result.ResultData))
	require.JSONEq(t, `[{"kind":"api_key","count":1}]`, string(got.Result.Redactions))

	// Запрос без результата (отмена) — Result остаётся nil.
	closed := DesktopToolRequest{
		RequestID: "dsk-req-live-2", UserID: "u1", NodeID: "dsk-node-live-1",
		AgentID: "agent-1", ToolID: "shell", ToolVersion: "1.0",
		Arguments: json.RawMessage(`{}`), PayloadHash: "sha256:def",
		CreatedAt: now, AuthorizedAt: now, SessionID: "session-live-2", Status: "authorized",
	}
	inserted, err = store.InsertToolRequest(ctx, closed)
	require.NoError(t, err)
	require.True(t, inserted)
	updated, err = store.UpdateToolRequestStatus(ctx, closed.RequestID, "cancelled", &finished, nil)
	require.NoError(t, err)
	require.True(t, updated)
	got, err = store.GetToolRequest(ctx, closed.RequestID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", got.Status)
	require.Nil(t, got.Result)

	// Фильтры очереди.
	open, err := store.ListToolRequests(ctx, DesktopToolRequestFilter{Open: true})
	require.NoError(t, err)
	require.Empty(t, open, "завершённые запросы не входят в открытую очередь")
	byNode, err := store.ListToolRequests(ctx, DesktopToolRequestFilter{NodeID: "dsk-node-live-1", UserID: "u1"})
	require.NoError(t, err)
	require.Len(t, byNode, 2)
	byStatus, err := store.ListToolRequests(ctx, DesktopToolRequestFilter{Status: "completed"})
	require.NoError(t, err)
	require.Len(t, byStatus, 1)
	require.Equal(t, "dsk-req-live-1", byStatus[0].RequestID)

	// «Рестарт» ядра: новый Store поверх той же базы видит и очередь, и узел.
	restarted, err := Open(ctx, os.Getenv("TEMPORALITY_TEST_DATABASE_URL"))
	require.NoError(t, err)
	t.Cleanup(restarted.Close)
	got, err = restarted.GetToolRequest(ctx, request.RequestID)
	require.NoError(t, err)
	require.Equal(t, "session-live-1", got.SessionID)
	require.Equal(t, "completed", got.Status)
	node, err := restarted.GetExecutionNode(ctx, "dsk-node-live-1")
	require.NoError(t, err)
	require.Equal(t, "u1", node.Owner)
}

func desktopInt64Ptr(v int64) *int64 { return &v }
