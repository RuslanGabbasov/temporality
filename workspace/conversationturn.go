package workspace

// Conversation Turn 2.0 (docs/conversational-runtime-refactoring.md §3, §8):
// every incoming message is an INDEPENDENT execution unit. The turn row owns
// the immutable context boundary (through_seq — the snapshot of history the
// decision was made against), a recoverable lease (claim / heartbeat / expiry)
// and the atomic result commit. Turns of one conversation run CONCURRENTLY:
// the old per-conversation advisory lock serialised every model call and one
// long turn bricked the whole talk (the 2026-12 «wait for the previous turn»
// incidents). Sequence allocation stays serialised in PostgreSQL; the
// intelligence work does not.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ConversationTurn statuses (§3.2).
const (
	TurnQueued          = "queued"
	TurnProcessing      = "processing"
	TurnCompleted       = "completed"
	TurnFailed          = "failed"
	TurnCancelled       = "cancelled"
	TurnRetryableFailed = "retryable_failure"
)

// ConversationTurn is one logical processing unit of one user message
// (§3.2). The context snapshot freezes the conversation state the decision
// was made against, so later answers of parallel turns never rewrite an
// already-built prompt (§3.3).
type ConversationTurn struct {
	ID             string          `json:"id"`
	ConversationID string          `json:"conversation_id"`
	MessageID      string          `json:"message_id"`
	Sequence       int64           `json:"sequence"`
	ThroughSeq     int64           `json:"through_seq"`
	Status         string          `json:"status"`
	ContextVersion int64           `json:"context_version"`
	ContextSnapshot json.RawMessage `json:"context_snapshot,omitempty"`
	LeaseOwner     string          `json:"lease_owner,omitempty"`
	LeaseUntil     *time.Time      `json:"lease_until,omitempty"`
	Attempt        int             `json:"attempt"`
	LastError      string          `json:"last_error,omitempty"`
	StartedAt      *time.Time      `json:"started_at,omitempty"`
	CompletedAt    *time.Time      `json:"completed_at,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

const conversationTurnColumns = `id, conversation_id, message_id, sequence, through_seq, status,
 context_version, COALESCE(context_snapshot, 'null'::jsonb), COALESCE(lease_owner, ''), lease_until,
 attempt, COALESCE(last_error, ''), started_at, completed_at, created_at, updated_at`

func scanConversationTurn(row interface{ Scan(...any) error }) (ConversationTurn, error) {
	var t ConversationTurn
	var snapshot json.RawMessage
	err := row.Scan(&t.ID, &t.ConversationID, &t.MessageID, &t.Sequence, &t.ThroughSeq, &t.Status,
		&t.ContextVersion, &snapshot, &t.LeaseOwner, &t.LeaseUntil,
		&t.Attempt, &t.LastError, &t.StartedAt, &t.CompletedAt, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return t, err
	}
	if len(snapshot) > 0 && string(snapshot) != "null" {
		t.ContextSnapshot = snapshot
	}
	return t, nil
}

// CreateConversationTurn registers the turn of one accepted message.
// Idempotent per (conversation_id, message_id): a redelivered message or a
// crash between the message append and the dispatch never creates a second
// turn — the existing row is returned with created=false (§3.2).
func (s *Store) CreateConversationTurn(ctx context.Context, t *ConversationTurn) (ConversationTurn, bool, error) {
	if t == nil || t.ID == "" || t.ConversationID == "" || t.MessageID == "" {
		return ConversationTurn{}, false, errors.New("turn id, conversation_id and message_id are required")
	}
	if t.Status == "" {
		t.Status = TurnQueued
	}
	if t.ContextSnapshot == nil {
		t.ContextSnapshot = json.RawMessage(`{}`)
	}
	now := time.Now().UTC()
	created, err := scanConversationTurn(s.pool.QueryRow(ctx,
		`INSERT INTO conversation_turn (id, conversation_id, message_id, sequence, through_seq, status,
			context_version, context_snapshot, attempt, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,0,$9,$9)
		 ON CONFLICT (conversation_id, message_id) DO NOTHING
		 RETURNING `+conversationTurnColumns,
		t.ID, t.ConversationID, t.MessageID, t.Sequence, t.ThroughSeq, t.Status,
		t.ContextVersion, []byte(t.ContextSnapshot), now))
	if err == nil {
		created.CreatedAt = now
		created.UpdatedAt = now
		return created, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return ConversationTurn{}, false, err
	}
	// The turn of this message already exists — return it untouched.
	existing, err := s.GetConversationTurnByMessage(ctx, t.ConversationID, t.MessageID)
	return existing, false, err
}

// GetConversationTurn returns one turn by id.
func (s *Store) GetConversationTurn(ctx context.Context, id string) (ConversationTurn, error) {
	t, err := scanConversationTurn(s.pool.QueryRow(ctx,
		`SELECT `+conversationTurnColumns+` FROM conversation_turn WHERE id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// GetConversationTurnByMessage resolves the turn of one message.
func (s *Store) GetConversationTurnByMessage(ctx context.Context, conversationID, messageID string) (ConversationTurn, error) {
	t, err := scanConversationTurn(s.pool.QueryRow(ctx,
		`SELECT `+conversationTurnColumns+` FROM conversation_turn
		 WHERE conversation_id=$1 AND message_id=$2`, conversationID, messageID))
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// ClaimConversationTurn is the atomic per-row claim (§8.2): it re-admits
// queued/retryable turns and processing ones whose lease EXPIRED (a dead
// worker leaves exactly one recoverable row — other messages of the same
// conversation keep running). Returns ErrNotFound when another worker holds
// a live lease or the turn is terminal: turns never wait for each other.
func (s *Store) ClaimConversationTurn(ctx context.Context, turnID, worker string, lease time.Duration) (ConversationTurn, error) {
	if turnID == "" || worker == "" {
		return ConversationTurn{}, errors.New("turn id and lease owner are required")
	}
	now := time.Now().UTC()
	until := now.Add(lease)
	t, err := scanConversationTurn(s.pool.QueryRow(ctx,
		`UPDATE conversation_turn SET
			status = $2, lease_owner = $3, lease_until = $4,
			attempt = attempt + 1,
			started_at = COALESCE(started_at, $5),
			updated_at = $5
		 WHERE id = $1
		   AND (status IN ($6, $7)
		     OR (status = $8 AND lease_until IS NOT NULL AND lease_until < $5))
		 RETURNING `+conversationTurnColumns,
		turnID, TurnProcessing, worker, until, now, TurnQueued, TurnRetryableFailed, TurnProcessing))
	if errors.Is(err, pgx.ErrNoRows) {
		return ConversationTurn{}, ErrNotFound
	}
	return t, err
}

// RenewConversationTurnLease heartbeats a long model call (§8.2): only the
// current lease owner may extend, so a superseded worker cannot resurrect a
// turn another worker already recovered.
func (s *Store) RenewConversationTurnLease(ctx context.Context, turnID, worker string, lease time.Duration) error {
	now := time.Now().UTC()
	tag, err := s.pool.Exec(ctx,
		`UPDATE conversation_turn SET lease_until=$3, updated_at=$3
		 WHERE id=$1 AND status=$2 AND lease_owner=$4`,
		turnID, TurnProcessing, now.Add(lease), worker)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CompleteConversationTurnResponse is the atomic result commit (§8.4): the
// response message, the human message's completion and the turn closure land
// in ONE transaction — the gap between them was the root of the eternal
// 'processing' zombies. Keeps AppendConversationTurnResponse's idempotency:
// a stable response id re-run after a crash converges instead of duplicating.
func (s *Store) CompleteConversationTurnResponse(ctx context.Context, turnID string, response *ConversationMessage) (ConversationMessage, bool, error) {
	if err := prepareConversationMessage(response); err != nil {
		return ConversationMessage{}, false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ConversationMessage{}, false, err
	}
	// Вопрос могли вытеснить правкой, пока ход отвечал: такой ответ относится
	// к прежней формулировке — в активную ветку он попадать не должен.
	if response.ParentMessageID != "" {
		var parentStatus string
		if err := tx.QueryRow(ctx,
			`SELECT status FROM conversation_message WHERE id=$1`, response.ParentMessageID).Scan(&parentStatus); err == nil && parentStatus == MessageStatusSuperseded {
			_ = tx.Rollback(ctx)
			return ConversationMessage{}, false, ErrMessageSuperseded
		}
	}
	created, duplicate, err := s.appendConversationMessageTx(ctx, tx, response)
	if err != nil {
		// The 23505 race already rolled the tx back inside the helper.
		_ = tx.Rollback(ctx)
		return ConversationMessage{}, false, err
	}
	if duplicate {
		// The response committed earlier (a redo raced us to the same stable
		// id): close the turn in its own statement.
		_ = tx.Rollback(ctx)
		return created, true, s.closeTurn(ctx, turnID, response.ParentMessageID)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE conversation_message SET status='completed', processed_at=now()
		 WHERE id=$1 AND sender_type='human' AND status <> 'completed' AND status <> 'superseded'`, response.ParentMessageID); err != nil {
		_ = tx.Rollback(ctx)
		return ConversationMessage{}, false, err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE conversation_turn SET status=$2, completed_at=now(),
		 lease_owner=NULL, lease_until=NULL, last_error=NULL, updated_at=now()
		 WHERE id=$1`, turnID, TurnCompleted); err != nil {
		_ = tx.Rollback(ctx)
		return ConversationMessage{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ConversationMessage{}, false, err
	}
	return created, false, nil
}

// closeTurn stamps the terminal state of a turn whose answer already exists.
func (s *Store) closeTurn(ctx context.Context, turnID, humanMessageID string) error {
	if humanMessageID != "" {
		_, _ = s.pool.Exec(ctx,
			`UPDATE conversation_message SET status='completed', processed_at=now()
			 WHERE id=$1 AND sender_type='human' AND status <> 'completed' AND status <> 'superseded'`, humanMessageID)
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE conversation_turn SET status=$2, completed_at=COALESCE(completed_at, now()),
		 lease_owner=NULL, lease_until=NULL, updated_at=now()
		 WHERE id=$1`, turnID, TurnCompleted)
	return err
}

// FailConversationTurn records a terminal or retryable failure (§13.1) and
// releases the lease so the recovery scan can re-admit a retryable turn.
func (s *Store) FailConversationTurn(ctx context.Context, turnID, status, lastError string) error {
	if status != TurnRetryableFailed && status != TurnFailed && status != TurnCancelled {
		return fmt.Errorf("invalid failure status %q", status)
	}
	if len(lastError) > 2000 {
		lastError = lastError[:2000]
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE conversation_turn SET status=$2, last_error=$3,
		 lease_owner=NULL, lease_until=NULL,
		 completed_at = CASE WHEN $2 = $4 THEN now() ELSE completed_at END,
		 updated_at=now()
		 WHERE id=$1 AND status IN ($5, $6)`,
		turnID, status, lastError, TurnFailed, TurnProcessing, TurnQueued)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ActiveConversationTurn сообщает, идёт ли сейчас ход этого разговора
// (queued или processing). Нужен рабочему месту: пока агент работает, диалог
// обязан показывать это, а не числиться «ожидает» — иначе человек пишет в
// пустоту и через минуту получает готовый ответ без единого признака работы.
//
// Запрос лёгкий (одна проверка существования), поэтому его можно звать на
// каждый диалог списка.
func (s *Store) ActiveConversationTurn(ctx context.Context, conversationID string) (bool, error) {
	if conversationID == "" {
		return false, nil
	}
	var exists bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM conversation_turn
		   WHERE conversation_id = $1 AND status IN ($2, $3)
		 )`,
		conversationID, TurnQueued, TurnProcessing).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists, nil
}

// ListStaleTurns is the recovery set (§13.1): queued/retryable turns nobody
// picked up and processing turns whose lease expired (a worker died
// mid-call). The grace window keeps live turns (a model call legitimately
// runs minutes) out of the set. Distinct from ListStaleConversationTurns —
// the legacy MESSAGE-based redrive list the channel loop still uses.
func (s *Store) ListStaleTurns(ctx context.Context, olderThan time.Duration, limit int) ([]ConversationTurn, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	cutoff := time.Now().UTC().Add(-olderThan)
	rows, err := s.pool.Query(ctx,
		`SELECT `+conversationTurnColumns+` FROM conversation_turn
		 WHERE (status IN ($2, $3) AND updated_at < $4)
		    OR (status = $5 AND lease_until IS NOT NULL AND lease_until < now())
		 ORDER BY created_at LIMIT $1`,
		limit, TurnQueued, TurnRetryableFailed, cutoff, TurnProcessing)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConversationTurn
	for rows.Next() {
		t, err := scanConversationTurn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
