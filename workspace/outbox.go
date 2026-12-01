package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
)

// ConversationOutboxEvent is one outbound delivery unit
// (docs/conversational-runtime.md §13): the durable record of an answer that
// must reach a transport. Producers enqueue it in the same logical moment the
// answer becomes authoritative; the delivery loop drains it independently, so
// a kernel restart or a transport outage delays delivery instead of losing it.
type ConversationOutboxEvent struct {
	ID             string
	OrganizationID string
	ConversationID string
	EventType      string
	Payload        json.RawMessage
	Status         string // pending | processing | delivered | failed
	Attempts       int
	LastError      string
	CreatedAt      time.Time
	DeliveredAt    *time.Time
	NextAttemptAt  time.Time
}

// Outbox event kinds. Each kind names the delivery step that consumes it.
const (
	MatrixBodyRetention  = 30 * 24 * time.Hour
	MatrixPayloadExpired = "payload_expired"
	// OutboxRunAnswer carries an agent run's final answer to the chat the
	// work was requested from (intake verdicts and routed target runs).
	OutboxRunAnswer = "run_answer"
	// OutboxConversationMessage carries a conversational answer (the lead
	// agent's direct turn) to the transport chat of its conversation.
	OutboxConversationMessage = "conversation_message"
)

// PurgeMatrixBodies удаляет содержимое, сохраняя адреса, связи и состояние обработки.
func (s *Store) PurgeMatrixBodies(ctx context.Context, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	cutoff := now.Add(-MatrixBodyRetention)
	// Просроченная доставка не должна мешать продолжению завершённой задачи.
	if _, err := tx.Exec(ctx, `
		UPDATE conversation_task t
		SET status=CASE WHEN r.status='cancelled' THEN 'cancelled'
			WHEN r.status IN ('completed','turn_limit','time_limit','token_limit','budget_limit')
				AND btrim(r.answer) <> '' THEN 'completed' ELSE 'failed' END,
			completed_at=$2
		FROM workspace_run r, conversation_message m, conversation c
		WHERE c.id=t.conversation_id AND c.metadata ? 'matrix_room_id' AND c.metadata ? 'root_event_id'
		  AND r.id=t.run_id AND r.task_id=t.task_id AND r.project_id=t.project_id
		  AND r.status NOT IN ('','pending','started','running') AND t.status IN ('starting','active')
		  AND m.conversation_id=t.conversation_id AND m.source='task_result'
		  AND m.source_message_id=t.run_id AND m.created_at <= $1`, cutoff, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE conversation_message m
		SET content='{}', attachments='[]',
			metadata=jsonb_set(m.metadata, '{body_purged_at}', to_jsonb($2::timestamptz))
		FROM conversation c
		WHERE c.id=m.conversation_id AND c.metadata ? 'matrix_room_id'
		  AND c.metadata ? 'root_event_id' AND m.created_at <= $1
		  AND NOT (m.metadata ? 'body_purged_at')`, cutoff, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE human_request SET question='', context='', options='[]', schema=NULL,
			response=CASE WHEN answered_at IS NULL OR answered_at <= $1 THEN '' ELSE response END
		WHERE matrix_conversation_id <> '' AND created_at <= $1
		  AND (question <> '' OR (response <> '' AND answered_at <= $1))`, cutoff); err != nil {
		return err
	}
	// Запись ожидания итога создаётся раньше самого текста. Срок итога берём из транскрипта.
	if _, err := tx.Exec(ctx, `
		UPDATE conversation_outbox o SET
			payload=CASE WHEN o.payload ? 'matrix_reply'
				THEN o.payload #- '{matrix_reply,text}' #- '{matrix_reply,file}'
				ELSE o.payload - 'text' - 'file' END,
			status=CASE WHEN o.status='delivered' THEN o.status ELSE 'failed' END,
			last_error=CASE WHEN o.status='delivered' THEN '' ELSE $2 END
		WHERE ((o.status <> 'delivered' AND o.last_error <> $2)
		  OR o.payload ? 'text' OR o.payload ? 'file'
		  OR (o.payload->'matrix_reply') ? 'text' OR (o.payload->'matrix_reply') ? 'file')
		  AND ((o.payload ? 'matrix_transaction_id' AND o.created_at <= $1)
			OR (o.payload ? 'matrix_reply' AND EXISTS (
				SELECT 1 FROM conversation_message m WHERE m.conversation_id=o.conversation_id
				AND m.source='task_result' AND m.source_message_id=o.payload->>'run_id'
				AND m.created_at <= $1
			)))`, cutoff, MatrixPayloadExpired); err != nil {
		return err
	}
	// У раннего Reply удаляем только тело и файлы. ID сохраняется для дедупликации.
	if _, err := tx.Exec(ctx, `
		UPDATE conversation_outbox SET payload=payload #- '{message,Text}' #- '{message,Files}',
			status=CASE WHEN status='delivered' THEN status ELSE 'failed' END,
			last_error=CASE WHEN status='delivered' THEN '' ELSE $2 END
		WHERE event_type='matrix_pending_reply'
			AND (created_at <= $1 OR NULLIF(payload->'message'->>'Timestamp','0001-01-01T00:00:00Z')::timestamptz <= $1)
			AND ((payload->'message') ? 'Text' OR (payload->'message') ? 'Files')
	`, cutoff, MatrixPayloadExpired); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const outboxColumns = `id, organization_id, conversation_id, event_type, payload, status, attempts,
last_error, created_at, delivered_at, next_attempt_at`

// HasQueuedMatrixNotice проверяет недоставленные однократные уведомления
// (notify_human) владельца в комнате бота: ответ в тред такого уведомления
// должен подождать подтверждения доставки вместо отказа «тред не
// зарегистрирован». Окно ограничено часом: уведомление, не доставленное за
// час, означает сломанный транспорт — пользователю честнее отказ, чем
// многочасовая тишина (вопросы живут дольше и ждут 30 дней).
func (s *Store) HasQueuedMatrixNotice(ctx context.Context, ownerID, roomID, botID string) (bool, error) {
	var pending bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM conversation_outbox
		WHERE event_type='conversation_message' AND status IN ('pending','processing')
		  AND payload->>'notice'='true'
		  AND payload->>'matrix_owner_id'=$1 AND payload->>'address'=$2
		  AND payload->>'matrix_bot_id'=$3
		  AND created_at > now()-interval '1 hour'
	)`, ownerID, roomID, botID).Scan(&pending)
	return pending, err
}

// ConversationOutboxStatus возвращает состояние доставки для диагностики разговора.
func (s *Store) ConversationOutboxStatus(ctx context.Context, conversationID, eventID string) (string, error) {
	var status string
	err := s.pool.QueryRow(ctx, `SELECT COALESCE((SELECT status FROM conversation_outbox WHERE conversation_id=$1 AND id=$2), '')`,
		conversationID, eventID).Scan(&status)
	if err == nil && status == "" {
		err = ErrNotFound
	}
	return status, err
}

func scanOutboxEvent(scanner interface{ Scan(...any) error }) (ConversationOutboxEvent, error) {
	var e ConversationOutboxEvent
	var delivered *time.Time
	if err := scanner.Scan(&e.ID, &e.OrganizationID, &e.ConversationID, &e.EventType, &e.Payload,
		&e.Status, &e.Attempts, &e.LastError, &e.CreatedAt, &delivered, &e.NextAttemptAt); err != nil {
		return ConversationOutboxEvent{}, err
	}
	e.DeliveredAt = delivered
	return e, nil
}

// EnqueueConversationOutboxEvent persists one delivery unit. Idempotent by
// event id: a producer that retried after an unclear failure does not double
// the delivery.
func (s *Store) EnqueueConversationOutboxEvent(ctx context.Context, e *ConversationOutboxEvent) error {
	if strings.TrimSpace(e.ID) == "" || strings.TrimSpace(e.EventType) == "" {
		return errors.New("outbox event id and event_type are required")
	}
	if e.Status == "" {
		e.Status = "pending"
	}
	payload := e.Payload
	if len(payload) == 0 {
		payload = json.RawMessage(`{}`)
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO conversation_outbox (id, organization_id, conversation_id, event_type, payload, status)
		 VALUES ($1,$2,$3,$4,$5,$6)
		 ON CONFLICT (id) DO NOTHING`,
		e.ID, e.OrganizationID, e.ConversationID, e.EventType, payload, e.Status)
	return err
}

// ClaimDueConversationOutboxEvents atomically leases due events to one
// caller: rows flip to 'processing' under a SKIP LOCKED take, so concurrent
// kernels (or loop iterations) never double-deliver. Events stuck in
// 'processing' past the lease are re-claimed — the crash that orphaned them
// is exactly the failure the outbox exists to survive.
// The lease rides as $2::interval: pgx v5 encodes time.Duration as interval,
// but the bare `now()-$2` shape lets Postgres resolve the parameter to the
// datetime category's PREFERRED type (timestamptz), turning `now()-$2` into
// an interval and the comparison into `timestamptz <= interval` — 42883 on
// EVERY claim, the whole delivery pipeline silently dead (only warn logs).
// The explicit cast pins interval (same pattern as observation retention
// sweep); a rehearsal against production caught it before any row ever
// claimed.
func (s *Store) ClaimDueConversationOutboxEvents(ctx context.Context, limit int, lease time.Duration) ([]ConversationOutboxEvent, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := s.pool.Query(ctx, `
		UPDATE conversation_outbox SET status='processing', next_attempt_at=now()+$2::interval
		WHERE id IN (
			SELECT id FROM conversation_outbox
			WHERE (status='pending' AND next_attempt_at <= now())
			   OR (status='processing' AND next_attempt_at <= now())
			ORDER BY next_attempt_at
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		RETURNING `+outboxColumns, limit, lease)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]ConversationOutboxEvent, 0)
	for rows.Next() {
		event, scanErr := scanOutboxEvent(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, event)
	}
	return result, rows.Err()
}

// FailMatrixOutboxEvent учитывает срок аренды, чтобы старый обработчик не перезаписал новый результат.
func (s *Store) FailMatrixOutboxEvent(ctx context.Context, event ConversationOutboxEvent, permanent bool, detail string) error {
	_, err := s.pool.Exec(ctx, `UPDATE conversation_outbox SET status=CASE WHEN $3 THEN 'failed' ELSE 'pending' END,
		attempts=attempts+1, last_error=$4, next_attempt_at=CASE WHEN $3 THEN now() ELSE now()+$5::interval END
		WHERE id=$1 AND status='processing' AND next_attempt_at=$2`,
		event.ID, event.NextAttemptAt, permanent, detail, outboxBackoff(event.Attempts+1))
	return err
}

// CompleteConversationOutboxEvent marks a delivered event terminal.
func (s *Store) CompleteConversationOutboxEvent(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE conversation_outbox SET status='delivered', delivered_at=now(), attempts=attempts+1, last_error=''
		 WHERE id=$1 AND status='processing'`, id)
	return err
}

// ListMatrixInboxDiagnostics возвращает метаданные доставок только владельцу разговора.
func (s *Store) ListMatrixInboxDiagnostics(ctx context.Context, owner string, limit int) (json.RawMessage, error) {
	// Фильтруем по текущим правам до сортировки и ограничения выдачи.
	var projectIDs []string
	if principal, ok := s.PrincipalForUser(ctx, slog.Default(), owner); ok {
		projects, err := s.ListProjectsForUser(ctx, owner, principal.Role >= controlplane.RoleAdmin, principal.VisibleUnits)
		if err != nil {
			return nil, err
		}
		for _, project := range projects {
			if !project.Archived {
				projectIDs = append(projectIDs, project.ID)
			}
		}
	}
	var result json.RawMessage
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(inbox) ORDER BY updated_at DESC), '[]'::jsonb)
		FROM (
			SELECT c.id AS conversation_id, c.updated_at, c.metadata->>'matrix_room_id' AS room_id,
				c.metadata->>'root_event_id' AS root_event_id, t.task_id, t.run_id, t.project_id,
				(SELECT COALESCE(jsonb_agg(to_jsonb(d) ORDER BY created_at DESC), '[]'::jsonb) FROM (
					SELECT o.id, o.event_type AS kind, o.status, o.attempts, o.last_error, o.created_at,
						o.delivered_at, o.next_attempt_at
					FROM conversation_outbox o WHERE o.conversation_id=c.id
						AND (o.payload ? 'matrix_transaction_id' OR o.payload ? 'matrix_reply')
					UNION ALL
					SELECT h.id, 'question', CASE WHEN h.delivered_at IS NOT NULL THEN 'delivered' ELSE h.status END,
						CASE WHEN h.delivered_at IS NOT NULL THEN 1 ELSE 0 END,
						CASE WHEN h.delivered_at IS NULL AND h.question='' THEN 'payload_expired' ELSE '' END,
						h.created_at, h.delivered_at, NULL
					FROM human_request h WHERE h.matrix_conversation_id=c.id AND h.resolved_user=c.owner_id
						AND NOT EXISTS (SELECT 1 FROM conversation_outbox o WHERE o.conversation_id=c.id
							AND o.event_type='question' AND o.payload->>'human_request_id'=h.id)
					ORDER BY created_at DESC LIMIT 50
				) d) AS deliveries
			FROM conversation c
			LEFT JOIN conversation_task t ON t.conversation_id=c.id
			WHERE c.owner_id=$1 AND c.metadata ? 'matrix_room_id' AND c.metadata ? 'root_event_id'
			AND (COALESCE(NULLIF(c.metadata->>'project_id', ''), t.project_id, '') = ''
				OR COALESCE(NULLIF(c.metadata->>'project_id', ''), t.project_id) = ANY($3::text[]))
			ORDER BY c.updated_at DESC, c.id LIMIT $2
		) inbox`, owner, limit, projectIDs).Scan(&result)
	return result, err
}

// RequeueMatrixOutboxEvent проверяет владельца, адрес и срок хранения перед повтором.
func (s *Store) RequeueMatrixOutboxEvent(ctx context.Context, owner, conversationID, eventID string) error {
	tag, err := s.pool.Exec(ctx, `WITH d AS (
		SELECT id, COALESCE(payload->'matrix_reply', payload) AS destination
		FROM conversation_outbox WHERE id=$3
	)
		UPDATE conversation_outbox o SET status='pending', next_attempt_at=now()
		FROM conversation c, d
		WHERE c.id=$2 AND o.conversation_id=c.id AND c.owner_id=$1 AND o.id=$3 AND o.status='failed'
			AND o.last_error <> 'payload_expired'
			AND d.id=o.id
			AND d.destination->>'address'=c.metadata->>'matrix_room_id'
			AND d.destination->>'thread'=c.metadata->>'root_event_id'
			AND d.destination->>'matrix_bot_id'=c.metadata->>'matrix_bot_id'
			AND d.destination->>'matrix_owner_id'=c.owner_id
			AND COALESCE(d.destination->>'matrix_transaction_id', '') <> ''
			-- Для вопроса проверяем актуальность записи и версии согласования.
			AND (o.event_type <> 'question' OR EXISTS (
				SELECT 1 FROM human_request h
				JOIN workspace_user u ON u.id=h.resolved_user AND u.active
				WHERE h.id=o.payload->>'human_request_id'
					AND h.matrix_conversation_id=c.id AND h.resolved_user=c.owner_id
					AND h.thread_ref=d.destination->>'thread' AND h.status='pending'
					AND h.source_message_ref='' AND btrim(h.question)<>''
					AND h.matrix_approval_hash=COALESCE(o.payload->>'approval_hash','')
					AND h.created_at > now()-interval '720 hours'
					AND (h.expires_at IS NULL OR h.expires_at > now())
					AND EXISTS (SELECT 1 FROM jsonb_array_elements(u.channels) AS configured(binding)
						WHERE configured.binding->>'type'='matrix' AND configured.binding->>'enabled'='true'
							AND configured.binding->>'address'=d.destination->>'address'
							AND configured.binding->>'sender_id'=d.destination->>'matrix_sender')
			))
			AND ((o.payload ? 'matrix_reply' AND EXISTS (
				SELECT 1 FROM conversation_message m WHERE m.conversation_id=c.id AND m.source='task_result'
					AND m.source_message_id=o.payload->>'run_id' AND COALESCE(m.content->>'text', '') <> ''
					AND m.created_at > now()-interval '720 hours'
			)) OR (NOT (o.payload ? 'matrix_reply')
				AND (COALESCE(d.destination->>'text', '') <> '' OR d.destination ? 'file')
				AND o.created_at > now()-interval '720 hours'))`, owner, conversationID, eventID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// FailConversationOutboxEvent records a failed attempt and schedules the
// retry with exponential backoff. Past the ceiling the event parks in
// 'failed' — visible, auditable, never silently retried forever.
func (s *Store) FailConversationOutboxEvent(ctx context.Context, id string, attempt int, reason error) error {
	message := ""
	if reason != nil {
		message = reason.Error()
	}
	if len(message) > 500 {
		message = message[:500]
	}
	// $2/$3 пиннуты к int явно: голые параметры в CASE-сравнении Postgres
	// резолвит в text, и тогда attempts=$2 валит весь UPDATE с 42804 — тот
	// же класс вывода типов, что 42883/interval в claim (b9bd1d58).
	_, err := s.pool.Exec(ctx,
		`UPDATE conversation_outbox SET status=CASE WHEN $2::int >= $3::int THEN 'failed' ELSE 'pending' END,
		 attempts=$2::int, last_error=$4, next_attempt_at=now()+$5::interval
		 WHERE id=$1`, id, attempt, MaxOutboxAttempts, message, outboxBackoff(attempt))
	return err
}

// RetryConversationOutboxEvent reschedules a claimed event without charging
// the attempt ladder: "the run is still live" is progress, not failure.
func (s *Store) RetryConversationOutboxEvent(ctx context.Context, id string, delay time.Duration) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE conversation_outbox SET status='pending', next_attempt_at=now()+$2::interval WHERE id=$1 AND status='processing'`, id, delay)
	return err
}

// MaxOutboxAttempts caps the delivery retry ladder. After it, the event stays
// 'failed' for the audit trail; a human (or a future requeue tool) decides.
const MaxOutboxAttempts = 8

// outboxBackoff spaces retries exponentially: 30s, 1m, 2m, 4m … capped at an
// hour so a long transport outage still gets periodic probes.
func outboxBackoff(attempt int) time.Duration {
	backoff := 30 * time.Second
	for i := 1; i < attempt && backoff < time.Hour; i++ {
		backoff *= 2
	}
	if backoff > time.Hour {
		backoff = time.Hour
	}
	return backoff
}
