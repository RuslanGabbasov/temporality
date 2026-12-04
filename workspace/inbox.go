package workspace

import (
	"context"
	"encoding/json"
	"strconv"
	"time"
)

// Unified inbox (Входящие): одна лента входящих инициатив из двух путей.
// workspace_inbound_message хранит только непризнанные/зашифрованные
// сообщения intake-конвейера; с волны Matrix-тредов (28.11) опознанные
// сообщения идут в conversation/conversation_message и в старую вкладку
// больше не попадают. Лента склеивает оба пути: канал → отправитель →
// что запрошено (первое human-сообщение разговора) → что породило
// (conversation_task).

// InboxProducedTask is one task a conversation or intake message produced.
type InboxProducedTask struct {
	TaskID    string    `json:"task_id"`
	RunID     string    `json:"run_id,omitempty"`
	ProjectID string    `json:"project_id,omitempty"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// UnifiedInboxRow is one entry of the unified feed.
// Kind intake keeps the intake state machine (received → routed → answered);
// thread/chat rows derive their status from the produced tasks and end up as
// «dialog» when the conversation never created work.
type UnifiedInboxRow struct {
	ID             string              `json:"id"`
	Kind           string              `json:"kind"` // intake | thread | chat
	Channel        string              `json:"channel"`
	CreatedAt      time.Time           `json:"created_at"`
	SenderUserID   string              `json:"sender_user_id,omitempty"`
	SenderRaw      string              `json:"sender_raw,omitempty"`
	Body           string              `json:"body"`
	Retired        bool                `json:"retired"`
	Status         string              `json:"status"`
	Classification string              `json:"classification,omitempty"`
	ConversationID string              `json:"conversation_id,omitempty"`
	Room           string              `json:"room,omitempty"`
	ThreadRoot     string              `json:"thread_root,omitempty"`
	Attachments    []string            `json:"attachments,omitempty"`
	IntakeRunID    string              `json:"intake_run_id,omitempty"`
	Produced       []InboxProducedTask `json:"produced,omitempty"`
}

// unifiedInboxQuery builds the feed SQL and its arguments. Split from
// ListUnifiedInbox so the shape is pinned at the source level
// (TestUnifiedInboxQueryShape): the raw-string lint catches Go comments, but
// nothing in a unit test executes the statement itself.
func unifiedInboxQuery(channel, status string, limit int) (string, []any) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	args := []any{}
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	retention := arg(MatrixBodyRetention.Seconds())
	query := `SELECT id, kind, channel, created_at, sender_user_id, sender_raw, body, retired,
		status, classification, conversation_id, room, thread_root, attachments, intake_run_id, produced
	FROM (
		SELECT w.id, 'intake' AS kind, w.channel, w.created_at,
			COALESCE(w.sender_user_id, '') AS sender_user_id, w.sender_raw, w.body,
			(w.retired_at IS NOT NULL) AS retired, w.status,
			COALESCE(w.classification, '') AS classification,
			'' AS conversation_id, w.room, '' AS thread_root, w.attachments,
			COALESCE(w.intake_run_id, '') AS intake_run_id,
			CASE WHEN COALESCE(w.target_run_id, '') <> ''
				THEN jsonb_build_array(jsonb_build_object('task_id', '', 'run_id', w.target_run_id,
						'project_id', w.project_id, 'status', w.status, 'created_at', w.created_at))
				ELSE '[]'::jsonb END AS produced
		FROM workspace_inbound_message w
		UNION ALL
		SELECT 'thread/' || c.id AS id,
			CASE WHEN c.metadata ? 'matrix_room_id' THEN 'thread' ELSE 'chat' END AS kind,
			CASE WHEN c.metadata ? 'matrix_room_id' THEN 'matrix'
				WHEN COALESCE(first.source, '') IN ('', 'workspace_chat') THEN 'webchat'
				ELSE first.source END AS channel,
			first.created_at, c.owner_id AS sender_user_id,
			COALESCE(first.metadata ->> 'matrix_sender', '') AS sender_raw,
			CASE WHEN c.metadata ? 'matrix_room_id' AND first.created_at < now() - make_interval(secs => ` + retention + `)
				THEN '' ELSE COALESCE(first.content ->> 'text', '') END AS body,
			CASE WHEN c.metadata ? 'matrix_room_id' AND first.created_at < now() - make_interval(secs => ` + retention + `)
				THEN TRUE ELSE FALSE END AS retired,
			CASE WHEN EXISTS (SELECT 1 FROM conversation_task t
					WHERE t.conversation_id = c.id AND t.status IN ('starting', 'active'))
				THEN 'active'
				ELSE COALESCE((SELECT t.status FROM conversation_task t
					WHERE t.conversation_id = c.id ORDER BY t.created_at DESC LIMIT 1), 'dialog') END AS status,
			'' AS classification, c.id AS conversation_id,
			COALESCE(c.metadata ->> 'matrix_room_id', '') AS room,
			COALESCE(c.metadata ->> 'root_event_id', '') AS thread_root,
			first.attachments, '' AS intake_run_id,
			COALESCE((SELECT jsonb_agg(jsonb_build_object('task_id', t.task_id, 'run_id', t.run_id,
					'project_id', t.project_id, 'status', t.status, 'created_at', t.created_at) ORDER BY t.created_at)
				FROM conversation_task t WHERE t.conversation_id = c.id), '[]'::jsonb) AS produced
		FROM conversation c
		JOIN LATERAL (
			SELECT m.created_at, m.content, m.attachments, m.metadata, m.source
			FROM conversation_message m
			WHERE m.conversation_id = c.id AND m.sender_type = 'human'
			ORDER BY m.sequence LIMIT 1
		) first ON TRUE
	) u WHERE 1 = 1`
	if channel != "" {
		query += " AND channel = " + arg(channel)
	}
	if status != "" {
		query += " AND status = " + arg(status)
	}
	query += " ORDER BY created_at DESC, id DESC LIMIT " + arg(limit)
	return query, args
}

// ListUnifiedInbox returns the newest feed entries first, bounded by limit
// (default 100, max 500). Filters are optional: channel is the unified name
// (matrix | webchat | telegram | …), status covers intake states and the
// conversation-derived ones (active, dialog, completed, failed, cancelled).
func (s *Store) ListUnifiedInbox(ctx context.Context, channel, status string, limit int) ([]UnifiedInboxRow, error) {
	query, args := unifiedInboxQuery(channel, status, limit)
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []UnifiedInboxRow{}
	for rows.Next() {
		var row UnifiedInboxRow
		var attachments, produced []byte
		if err := rows.Scan(&row.ID, &row.Kind, &row.Channel, &row.CreatedAt, &row.SenderUserID, &row.SenderRaw,
			&row.Body, &row.Retired, &row.Status, &row.Classification, &row.ConversationID, &row.Room,
			&row.ThreadRoot, &attachments, &row.IntakeRunID, &produced); err != nil {
			return nil, err
		}
		if len(attachments) > 0 {
			_ = json.Unmarshal(attachments, &row.Attachments)
		}
		if len(produced) > 0 {
			_ = json.Unmarshal(produced, &row.Produced)
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

// InboxChannelCounts counts feed entries per channel without a limit, so the
// filter chips show the real scale. The conversation arm mirrors the UNION
// branch above: only conversations with at least one human message are feed
// entries.
func (s *Store) InboxChannelCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT channel, COUNT(*) FROM (
		SELECT channel FROM workspace_inbound_message
		UNION ALL
		SELECT CASE WHEN c.metadata ? 'matrix_room_id' THEN 'matrix'
				WHEN COALESCE(first.source, '') IN ('', 'workspace_chat') THEN 'webchat'
				ELSE first.source END
		FROM conversation c
		JOIN LATERAL (
			SELECT m.source FROM conversation_message m
			WHERE m.conversation_id = c.id AND m.sender_type = 'human'
			ORDER BY m.sequence LIMIT 1
		) first ON TRUE
	) u GROUP BY channel`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var channel string
		var count int
		if err := rows.Scan(&channel, &count); err != nil {
			return nil, err
		}
		counts[channel] = count
	}
	return counts, rows.Err()
}
