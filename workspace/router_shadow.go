package workspace

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// RouterShadowRow is one shadow-mode comparison unit
// (docs/conversational-runtime.md §23): what the Conversational Runtime
// router WOULD do with an inbound channel message, and — when the message
// ended up on the legacy intake pipeline — what the intake verdict was.
// The runtime half is written at dispatch time; the verdict half is patched
// in when the intake workflow posts its classification. Nothing in this
// table drives behavior: it exists to measure agreement before migrating a
// channel away from legacy intake.
type RouterShadowRow struct {
	InboundMessageID string    `json:"inbound_message_id"`
	OrganizationID   string    `json:"organization_id,omitempty"`
	Channel          string    `json:"channel"`
	ChatID           string    `json:"chat_id"`
	ConversationID   string    `json:"conversation_id,omitempty"`
	TextExcerpt      string    `json:"text_excerpt"`
	HasAttachments   bool      `json:"has_attachments"`
	RuntimeIntent    string    `json:"runtime_intent"`
	RuntimeExecution string    `json:"runtime_execution"`
	RuntimeConfidence float64  `json:"runtime_confidence"`
	RuntimeLevel     string    `json:"runtime_level"`
	RuntimeServed    bool      `json:"runtime_served"`
	LegacyClassification string `json:"legacy_classification,omitempty"`
	Agreement        string    `json:"agreement,omitempty"` // agree|disagree|incomparable
	CreatedAt        time.Time `json:"created_at"`
	VerdictAt        *time.Time `json:"verdict_at,omitempty"`
}

// RecordRouterShadow writes (or refreshes) the runtime half of a shadow row.
// Idempotent per inbound message: a redelivered webhook recomputes the same
// deterministic decision and overwrites only runtime fields, never the
// legacy verdict. conversation_id travels as '' when unknown — the column is
// NOT NULL (0046), and a NULL there used to kill the INSERT and disable the
// recorder for the whole loop on the first attachment-only or unbound
// message (the exact population shadow mode exists to measure).
func (s *Store) RecordRouterShadow(ctx context.Context, row *RouterShadowRow) error {
	if strings.TrimSpace(row.InboundMessageID) == "" {
		return errors.New("shadow row inbound_message_id is required")
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO conversation_router_shadow (
			inbound_message_id, organization_id, channel, chat_id, conversation_id,
			text_excerpt, has_attachments, runtime_intent, runtime_execution,
			runtime_confidence, runtime_level, runtime_served
		 ) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		 ON CONFLICT (inbound_message_id) DO UPDATE SET
			organization_id = EXCLUDED.organization_id,
			conversation_id = EXCLUDED.conversation_id,
			runtime_intent = EXCLUDED.runtime_intent,
			runtime_execution = EXCLUDED.runtime_execution,
			runtime_confidence = EXCLUDED.runtime_confidence,
			runtime_level = EXCLUDED.runtime_level,
			runtime_served = EXCLUDED.runtime_served`,
		row.InboundMessageID, row.OrganizationID, row.Channel, row.ChatID, row.ConversationID,
		row.TextExcerpt, row.HasAttachments, row.RuntimeIntent, row.RuntimeExecution,
		row.RuntimeConfidence, row.RuntimeLevel, row.RuntimeServed)
	return err
}

// RecordRouterShadowVerdict attaches the legacy intake verdict to a shadow
// row. Rows without a runtime half (channels whose loop never scored the
// message, e.g. a kernel running an older binary) get one with a
// not_evaluated level, so the verdict never rides a guessed comparison.
func (s *Store) RecordRouterShadowVerdict(ctx context.Context, inboundMessageID, classification, agreement string) error {
	if strings.TrimSpace(inboundMessageID) == "" || strings.TrimSpace(classification) == "" {
		return errors.New("shadow verdict message id and classification are required")
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO conversation_router_shadow (
			inbound_message_id, legacy_classification, agreement, verdict_at
		 ) VALUES ($1,$2,NULLIF($3,''),now())
		 ON CONFLICT (inbound_message_id) DO UPDATE SET
			legacy_classification = EXCLUDED.legacy_classification,
			agreement = EXCLUDED.agreement,
			verdict_at = now()`,
		inboundMessageID, classification, agreement)
	return err
}

// GetRouterShadow reads one shadow row; ErrNotFound when the message never
// reached a runtime-first loop.
func (s *Store) GetRouterShadow(ctx context.Context, inboundMessageID string) (RouterShadowRow, error) {
	row := RouterShadowRow{}
	var verdict *time.Time
	err := s.pool.QueryRow(ctx,
		`SELECT inbound_message_id, organization_id, channel, chat_id, COALESCE(conversation_id,''),
			text_excerpt, has_attachments, runtime_intent, runtime_execution, runtime_confidence,
			runtime_level, runtime_served, COALESCE(legacy_classification,''), COALESCE(agreement,''),
			created_at, verdict_at
		 FROM conversation_router_shadow WHERE inbound_message_id=$1`, inboundMessageID).
		Scan(&row.InboundMessageID, &row.OrganizationID, &row.Channel, &row.ChatID, &row.ConversationID,
			&row.TextExcerpt, &row.HasAttachments, &row.RuntimeIntent, &row.RuntimeExecution, &row.RuntimeConfidence,
			&row.RuntimeLevel, &row.RuntimeServed, &row.LegacyClassification, &row.Agreement,
			&row.CreatedAt, &verdict)
	if errors.Is(err, pgx.ErrNoRows) {
		return RouterShadowRow{}, ErrNotFound
	}
	row.VerdictAt = verdict
	return row, nil
}

// RouterShadowAgreementStats is the admin projection of shadow mode
// (docs/conversational-runtime.md §23): how the legacy intake verdicts agree
// with the runtime router so far, split per channel, plus the runtime
// execution mix the routing rates (docs/conversational-runtime-refactoring.md
// §15.2) derive from. Pending counts rows whose verdict never landed — the
// population still waiting for a comparable legacy answer.
type RouterShadowAgreementStats struct {
	Total         int64                        `json:"total"`
	Agree         int64                        `json:"agree"`
	Disagree      int64                        `json:"disagree"`
	Incomparable  int64                        `json:"incomparable"`
	Pending       int64                        `json:"pending"`
	AgreementRate *float64                     `json:"agreement_rate,omitempty"`
	ByChannel     []RouterShadowChannelStats   `json:"by_channel"`
	Execution     []RouterShadowExecutionStats `json:"execution"`
}

// RouterShadowChannelStats is the per-channel agreement slice: a channel is
// the migration unit, so the decision «is this channel ready to leave legacy
// intake» reads one row.
type RouterShadowChannelStats struct {
	Channel string `json:"channel"`
	Total   int64  `json:"total"`
	Agree   int64  `json:"agree"`
	Disagree int64 `json:"disagree"`
	Pending int64  `json:"pending"`
}

// RouterShadowExecutionStats is the runtime execution mix (served vs
// declined).
type RouterShadowExecutionStats struct {
	Execution string `json:"execution"`
	Served    int64  `json:"served"`
	Declined  int64  `json:"declined"`
}

// RouterShadowAgreementStats aggregates the shadow table into the admin
// summary. One pass per group; no model calls, no behavior coupling.
func (s *Store) RouterShadowAgreementStats(ctx context.Context) (RouterShadowAgreementStats, error) {
	stats := RouterShadowAgreementStats{}
	buckets := map[string]int64{}
	rows, err := s.pool.Query(ctx, `SELECT COALESCE(agreement,''), COUNT(*) FROM conversation_router_shadow GROUP BY 1`)
	if err != nil {
		return stats, err
	}
	for rows.Next() {
		var key string
		var count int64
		if err := rows.Scan(&key, &count); err != nil {
			rows.Close()
			return stats, err
		}
		buckets[key] = count
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return stats, err
	}
	stats.Agree = buckets["agree"]
	stats.Disagree = buckets["disagree"]
	stats.Incomparable = buckets["incomparable"]
	stats.Pending = buckets[""]
	stats.Total = stats.Agree + stats.Disagree + stats.Incomparable + stats.Pending
	if compared := stats.Agree + stats.Disagree; compared > 0 {
		rate := float64(stats.Agree) / float64(compared)
		stats.AgreementRate = &rate
	}
	rows, err = s.pool.Query(ctx, `SELECT channel,
		COUNT(*), COUNT(*) FILTER (WHERE agreement='agree'),
		COUNT(*) FILTER (WHERE agreement='disagree'), COUNT(*) FILTER (WHERE agreement IS NULL)
		FROM conversation_router_shadow GROUP BY channel ORDER BY channel`)
	if err != nil {
		return stats, err
	}
	for rows.Next() {
		var channel RouterShadowChannelStats
		if err := rows.Scan(&channel.Channel, &channel.Total, &channel.Agree, &channel.Disagree, &channel.Pending); err != nil {
			rows.Close()
			return stats, err
		}
		stats.ByChannel = append(stats.ByChannel, channel)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return stats, err
	}
	rows, err = s.pool.Query(ctx, `SELECT runtime_execution,
		COUNT(*) FILTER (WHERE runtime_served), COUNT(*) FILTER (WHERE NOT runtime_served)
		FROM conversation_router_shadow GROUP BY 1 ORDER BY 1`)
	if err != nil {
		return stats, err
	}
	for rows.Next() {
		var execution RouterShadowExecutionStats
		if err := rows.Scan(&execution.Execution, &execution.Served, &execution.Declined); err != nil {
			rows.Close()
			return stats, err
		}
		stats.Execution = append(stats.Execution, execution)
	}
	rows.Close()
	return stats, rows.Err()
}

// ListRouterShadowDisagreements returns the freshest disagreements for the
// admin to read (the summary counts them; this shows WHAT went wrong).
func (s *Store) ListRouterShadowDisagreements(ctx context.Context, limit int) ([]RouterShadowRow, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx,
		`SELECT inbound_message_id, organization_id, channel, chat_id, COALESCE(conversation_id,''),
			text_excerpt, has_attachments, runtime_intent, runtime_execution, runtime_confidence,
			runtime_level, runtime_served, COALESCE(legacy_classification,''), COALESCE(agreement,''),
			created_at, verdict_at
		 FROM conversation_router_shadow WHERE agreement='disagree'
		 ORDER BY created_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RouterShadowRow
	for rows.Next() {
		var row RouterShadowRow
		var verdict *time.Time
		if err := rows.Scan(&row.InboundMessageID, &row.OrganizationID, &row.Channel, &row.ChatID, &row.ConversationID,
			&row.TextExcerpt, &row.HasAttachments, &row.RuntimeIntent, &row.RuntimeExecution, &row.RuntimeConfidence,
			&row.RuntimeLevel, &row.RuntimeServed, &row.LegacyClassification, &row.Agreement,
			&row.CreatedAt, &verdict); err != nil {
			return nil, err
		}
		row.VerdictAt = verdict
		out = append(out, row)
	}
	return out, rows.Err()
}
