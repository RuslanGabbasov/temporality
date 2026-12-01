package workspace

// A live-database test for the conversation outbox — the delivery pipeline's
// SQL shapes cannot be seen by the fake-store unit tests, and production
// proved it (2026-11-27): a bare `now()-$2` with a pgx-encoded time.Duration
// resolved the parameter to the datetime category's PREFERRED type
// (timestamptz), so every claim died with 42883 «timestamp with time zone <=
// interval» and run answers sat pending forever (matrix never heard back).
// Pins claim/retry/fail/stale-turn round-trips against a real migrated
// schema. Skipped unless TEMPORALITY_TEST_DATABASE_URL points at one.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestConversationOutboxLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	require.NoError(t, err)
	// Путь от каталога пакета workspace/, как во всех live-тестах файла.
	require.NoError(t, store.MigrateAll(context.Background(), "../migrations/workspace", func(string, ...any) {}))
	ctx := context.Background()
	run := fmt.Sprintf("outbox-live-%d", time.Now().UnixNano())

	event := &ConversationOutboxEvent{
		ID: "outbox-live-" + run, EventType: OutboxRunAnswer,
		Payload: json.RawMessage(`{"run_id":"` + run + `","channel":"matrix","address":"!live:hs"}`),
	}
	require.NoError(t, store.EnqueueConversationOutboxEvent(ctx, event))
	// Уборка defer'ом, а не t.Cleanup: cleanup выполняется после defer'ов,
	// то есть после store.Close(), когда пул уже закрыт — DELETE молча
	// подыхал и pending-строка утекала в общую БД, отравляя следующие
	// запуски (чужой claim поднимал её вместе со своей).
	defer func() { _, _ = store.pool.Exec(ctx, `DELETE FROM conversation_outbox WHERE id=$1`, event.ID) }()

	// Due immediately: the claim must take it (the broken shape claimed NOTHING).
	claimed, err := store.ClaimDueConversationOutboxEvents(ctx, 10, time.Minute)
	require.NoError(t, err)
	require.Len(t, claimed, 1, "a due pending event must be claimable — an empty claim here is the 42883 regression")
	require.Equal(t, event.ID, claimed[0].ID)
	require.Equal(t, "processing", claimed[0].Status)

	// RetrySoon: back to pending, due in the future — not claimable right away.
	require.NoError(t, store.RetryConversationOutboxEvent(ctx, event.ID, time.Hour))
	again, err := store.ClaimDueConversationOutboxEvents(ctx, 10, time.Minute)
	require.NoError(t, err)
	require.Empty(t, again, "a retried event with a future next_attempt must stay parked")

	// A failed attempt charges the ladder, stays pending; past the ceiling parks failed.
	require.NoError(t, store.FailConversationOutboxEvent(ctx, event.ID, 1, errors.New("matrix send boom")))
	row, err := outboxRowByID(ctx, store, event.ID)
	require.NoError(t, err)
	require.Equal(t, 1, row.Attempts)
	require.Equal(t, "pending", row.Status)
	require.Contains(t, row.LastError, "matrix send boom")

	require.NoError(t, store.FailConversationOutboxEvent(ctx, event.ID, MaxOutboxAttempts, errors.New("give up")))
	row, err = outboxRowByID(ctx, store, event.ID)
	require.NoError(t, err)
	require.Equal(t, "failed", row.Status)

	// The stale-turn scan shares the duration shape — must run clean.
	_, err = store.ListStaleConversationTurns(ctx, 5*time.Minute, 5)
	require.NoError(t, err)
}

// TestHasQueuedMatrixNoticeLive pins the payload-shaped predicate that parks
// thread replies while a one-way notice is still in flight: only pending/
// processing notices of the same owner/room/bot count, delivered and failed
// ones must not stall the ingress.
func TestHasQueuedMatrixNoticeLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	store, err := Open(ctx, dsn)
	require.NoError(t, err)
	defer store.Close()
	require.NoError(t, store.MigrateAll(ctx, "../migrations/workspace", func(string, ...any) {}))

	suffix := fmt.Sprintf("notice-live-%d", time.Now().UnixNano())
	event := &ConversationOutboxEvent{
		ID: "notice-" + suffix, EventType: OutboxConversationMessage,
		Payload: json.RawMessage(fmt.Sprintf(`{"text":"готово","notice":true,"channel":"matrix",
			"address":"!room:hs","matrix_owner_id":%q,"matrix_bot_id":"@bot:hs",
			"matrix_transaction_id":%q}`, suffix, suffix)),
	}
	require.NoError(t, store.EnqueueConversationOutboxEvent(ctx, event))
	// Уборка defer'ом, а не t.Cleanup — cleanup идёт после store.Close()
	// и молча не удалял строку (см. TestConversationOutboxLive).
	defer func() { _, _ = store.pool.Exec(ctx, `DELETE FROM conversation_outbox WHERE id=$1`, event.ID) }()

	pending, err := store.HasQueuedMatrixNotice(ctx, suffix, "!room:hs", "@bot:hs")
	require.NoError(t, err)
	require.True(t, pending, "queued notice must park the ingress")

	// Чужой владелец или комната — не повод ждать.
	pending, err = store.HasQueuedMatrixNotice(ctx, "someone-else", "!room:hs", "@bot:hs")
	require.NoError(t, err)
	require.False(t, pending)

	// Доставленное уведомление парковать не должно. Терминальный статус
	// выставляет только держатель lease (WHERE status='processing'), поэтому
	// завершаем через настоящий путь claim → complete, как это делает
	// delivery-цикл, — Complete из pending был бы no-op и строка осталась бы
	// парковать ingress.
	claimed, err := store.ClaimDueConversationOutboxEvents(ctx, 10, time.Minute)
	require.NoError(t, err)
	var claimedOurs bool
	for _, c := range claimed {
		if c.ID == event.ID {
			claimedOurs = true
		}
	}
	require.True(t, claimedOurs, "queued notice must be claimable")
	require.NoError(t, store.CompleteConversationOutboxEvent(ctx, event.ID))
	pending, err = store.HasQueuedMatrixNotice(ctx, suffix, "!room:hs", "@bot:hs")
	require.NoError(t, err)
	require.False(t, pending, "delivered notice must not park the ingress")
}

func outboxRowByID(ctx context.Context, store *Store, id string) (ConversationOutboxEvent, error) {
	rows, err := store.pool.Query(ctx, `
		SELECT id, organization_id, conversation_id, event_type, payload, status, attempts,
				 last_error, created_at, delivered_at, next_attempt_at
		FROM conversation_outbox WHERE id=$1`, id)
	if err != nil {
		return ConversationOutboxEvent{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return ConversationOutboxEvent{}, fmt.Errorf("outbox event %s not found", id)
	}
	return scanOutboxEvent(rows)
}

func TestMatrixConversationTaskContinuationLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	store, err := Open(ctx, dsn)
	require.NoError(t, err)
	defer store.Close()
	require.NoError(t, store.MigrateAll(ctx, "../migrations/workspace", func(string, ...any) {}))

	key := fmt.Sprintf("matrix-continuation-%d", time.Now().UnixNano())
	conversation := Conversation{ID: key, OwnerID: key, Title: "Тред"}
	project := Project{ID: key, Name: "Проект"}
	require.NoError(t, store.CreateProject(ctx, &project))
	defer func() { _, _ = store.pool.Exec(ctx, `DELETE FROM workspace_project WHERE id=$1`, project.ID) }()
	require.NoError(t, store.CreateConversation(ctx, &conversation))
	defer func() { _, _ = store.pool.Exec(ctx, `DELETE FROM conversation WHERE id=$1`, conversation.ID) }()

	for _, id := range []string{key + "-root", key + "-amend", key + "-other", key + "-retry"} {
		_, _, err := store.AppendConversationMessage(ctx, &ConversationMessage{
			ID: id, ConversationID: conversation.ID, SenderType: "human", SenderID: conversation.OwnerID,
			MessageType: "text", Source: "matrix", SourceMessageID: id,
			Content: json.RawMessage(`{"text":"Запрос"}`),
		})
		require.NoError(t, err)
	}
	task := Task{ID: key, ProjectID: project.ID, Title: "Исходная задача"}
	first, next := key+"-run", key+"-run-2"
	require.NoError(t, store.ReserveMatrixConversationTask(ctx, conversation, key+"-root", task, first, ""))
	require.ErrorIs(t, store.ReserveMatrixConversationTask(ctx, conversation, key+"-amend", task, next, first), ErrConflict)
	require.NoError(t, store.LinkConversationTask(ctx, conversation.ID, key+"-root", task.ID, first, project.ID, "completed"))
	require.NoError(t, store.ReserveMatrixConversationTask(ctx, conversation, key+"-amend", task, next, first))
	// Повтор того же сообщения сохраняет запуск, а устаревшая цель отклоняется.
	require.NoError(t, store.ReserveMatrixConversationTask(ctx, conversation, key+"-amend", task, next, first))
	require.ErrorIs(t, store.ReserveMatrixConversationTask(ctx, conversation, key+"-other", task, key+"-run-3", first), ErrConflict)
	require.NoError(t, store.ActivateMatrixConversationTask(ctx, conversation.ID, task.ID, next))
	// Ошибка и отмена допускают новый запуск, а запоздалый итог старого не меняет привязку.
	cancelled, resumed := key+"-run-3", key+"-run-4"
	require.NoError(t, store.FinishMatrixConversationTask(ctx, conversation.ID, task.ID, next, "failed"))
	require.NoError(t, store.ReserveMatrixConversationTask(ctx, conversation, key+"-other", task, cancelled, next))
	require.NoError(t, store.ActivateMatrixConversationTask(ctx, conversation.ID, task.ID, cancelled))
	require.NoError(t, store.FinishMatrixConversationTask(ctx, conversation.ID, task.ID, cancelled, "cancelled"))
	require.NoError(t, store.ReserveMatrixConversationTask(ctx, conversation, key+"-retry", task, resumed, cancelled))
	require.NoError(t, store.ActivateMatrixConversationTask(ctx, conversation.ID, task.ID, resumed))
	require.NoError(t, store.FinishMatrixConversationTask(ctx, conversation.ID, task.ID, cancelled, "cancelled"))
	links, err := store.ListConversationTasks(ctx, conversation.ID)
	require.NoError(t, err)
	require.Len(t, links, 1)
	require.Equal(t, task.ID, links[0].TaskID)
	require.Equal(t, resumed, links[0].RunID)
	require.Equal(t, "active", links[0].Status)
	messages, err := store.ListConversationMessages(ctx, conversation.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 4)
	require.Contains(t, string(messages[1].Metadata), first)
	require.Contains(t, string(messages[2].Metadata), next)
	require.Contains(t, string(messages[3].Metadata), cancelled)
}

func TestMatrixBodyRetentionLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	store, err := Open(ctx, dsn)
	require.NoError(t, err)
	defer store.Close()
	require.NoError(t, store.MigrateAll(ctx, "../migrations/workspace", func(string, ...any) {}))

	now := time.Now().UTC().Truncate(time.Microsecond)
	cutoff := now.Add(-MatrixBodyRetention)
	id := fmt.Sprintf("matrix-retention-%d", now.UnixNano())
	conversation := Conversation{ID: id, OwnerID: id,
		Metadata: json.RawMessage(`{"matrix_room_id":"!room","root_event_id":"$root","matrix_bot_id":"@bot"}`)}
	// Диагностика доставки видна только владельцу с видимым проектом
	// (f31b3430): линковка таска привязывает разговор к проекту, поэтому
	// нужен настоящий активный владелец с ролью admin — иначе фильтр
	// видимости честно прячет разговор и диагностический assert в конце
	// увидит пустой список.
	user := User{ID: id, Name: id, Role: "admin"}
	require.NoError(t, store.CreateUser(ctx, &user))
	defer func() { _ = store.DeleteUser(ctx, user.ID) }()
	project := Project{ID: id, Name: id}
	require.NoError(t, store.CreateProject(ctx, &project))
	defer func() { _ = store.DeleteProject(ctx, project.ID) }()
	require.NoError(t, store.CreateConversation(ctx, &conversation))
	defer func() { _, _ = store.pool.Exec(ctx, `DELETE FROM conversation WHERE id=$1`, id) }()
	defer func() { _, _ = store.pool.Exec(ctx, `DELETE FROM conversation_outbox WHERE id=$1`, id) }()
	defer func() { _, _ = store.pool.Exec(ctx, `DELETE FROM human_request WHERE id=$1`, id) }()
	for _, message := range []ConversationMessage{
		{ID: id + "-old", SenderType: "human", CreatedAt: cutoff,
			Content: json.RawMessage(`{"text":"old"}`), Attachments: json.RawMessage(`[{"url":"mxc://file"}]`)},
		{ID: id + "-fresh", SenderType: "human", CreatedAt: cutoff.Add(time.Minute), Content: json.RawMessage(`{"text":"fresh"}`)},
	} {
		message.ConversationID, message.SourceThreadID = id, "$root"
		_, _, err := store.AppendConversationMessage(ctx, &message)
		require.NoError(t, err)
	}
	require.NoError(t, store.LinkConversationTask(ctx, id, id+"-old", id, id, id, "active"))
	ask := HumanRequest{ID: id, RunID: id, Recipient: id, ResolvedUser: id, Question: "old question",
		Context: "old context", Options: []string{"option"}, MatrixConversationID: id, MatrixApprovalHash: "hash"}
	require.NoError(t, store.CreateHumanRequest(ctx, &ask))
	_, err = store.pool.Exec(ctx, `UPDATE human_request SET created_at=$2 WHERE id=$1`, id, cutoff)
	require.NoError(t, err)
	event := ConversationOutboxEvent{ID: id, ConversationID: id, EventType: OutboxConversationMessage, Status: "failed",
		Payload: json.RawMessage(fmt.Sprintf(`{"text":"old delivery","address":"!room","thread":"$root",
			"matrix_bot_id":"@bot","matrix_owner_id":%q,"matrix_transaction_id":"txn"}`, id))}
	require.NoError(t, store.EnqueueConversationOutboxEvent(ctx, &event))
	require.NoError(t, store.RequeueMatrixOutboxEvent(ctx, id, id, id))
	_, err = store.pool.Exec(ctx, `UPDATE conversation_outbox SET created_at=$2 WHERE id=$1`, id, cutoff)
	require.NoError(t, err)

	// Ровно через 30 дней очищаем тела, включая ожидающий вопрос и запись на повторе.
	require.NoError(t, store.PurgeMatrixBodies(ctx, now))
	require.NoError(t, store.PurgeMatrixBodies(ctx, now))
	messages, err := store.ListConversationMessages(ctx, id, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 2)
	require.JSONEq(t, `{}`, string(messages[0].Content))
	require.JSONEq(t, `[]`, string(messages[0].Attachments))
	require.Contains(t, string(messages[0].Metadata), "body_purged_at")
	require.Equal(t, "$root", messages[0].SourceThreadID)
	require.JSONEq(t, `{"text":"fresh"}`, string(messages[1].Content))
	tasks, err := store.ListConversationTasks(ctx, id)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.Equal(t, id, tasks[0].TaskID)
	saved, err := store.GetHumanRequest(ctx, id)
	require.NoError(t, err)
	require.Equal(t, HumanStatusPending, saved.Status)
	require.Equal(t, "hash", saved.MatrixApprovalHash)
	require.Empty(t, saved.Question)
	require.Empty(t, saved.Context)
	require.Empty(t, saved.Options)
	delivery, err := outboxRowByID(ctx, store, id)
	require.NoError(t, err)
	require.Equal(t, MatrixPayloadExpired, delivery.LastError)
	require.NotContains(t, string(delivery.Payload), "old delivery")
	require.ErrorIs(t, store.RequeueMatrixOutboxEvent(ctx, id, id, id), ErrNotFound)
	diagnostics, err := store.ListMatrixInboxDiagnostics(ctx, id, 10)
	require.NoError(t, err)
	require.Contains(t, string(diagnostics), MatrixPayloadExpired)
	require.NotContains(t, string(diagnostics), "old delivery")
}
