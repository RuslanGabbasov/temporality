package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Human request storage (docs/org-structure.md §28). Rows are created by the
// notification activity at ask_human time, closed by the approval endpoint
// (answered/cancelled) or by the expiry sweep/activity (expired). Team
// requests (recipient org:<unit>, docs/inbound-messages.md §8) carry one
// delivery row per member; the first answer wins and supersedes the rest.

const humanRequestColumns = `id, run_id, project_id, agent_id, agent_version, recipient, resolved_user, question, context,
options, schema, status, channel, thread_ref, source_message_ref, response, answered_by, timeout_seconds, timeout_policy,
execution_identity_id, created_at, delivered_at, answered_at, expires_at, matrix_conversation_id, matrix_approval_hash,
goal_id, task_id, artifact_id`

func scanHumanRequest(scanner interface{ Scan(dest ...any) error }) (HumanRequest, error) {
	var r HumanRequest
	var options, schema []byte
	var deliveredAt, answeredAt, expiresAt *time.Time
	err := scanner.Scan(&r.ID, &r.RunID, &r.ProjectID, &r.AgentID, &r.AgentVersion, &r.Recipient, &r.ResolvedUser,
		&r.Question, &r.Context, &options, &schema, &r.Status, &r.Channel, &r.ThreadRef, &r.SourceMessageRef, &r.Response, &r.AnsweredBy,
		&r.TimeoutSeconds, &r.TimeoutPolicy, &r.ExecutionIdentityID,
		&r.CreatedAt, &deliveredAt, &answeredAt, &expiresAt, &r.MatrixConversationID, &r.MatrixApprovalHash,
		&r.GoalID, &r.TaskID, &r.ArtifactID)
	if err != nil {
		return r, err
	}
	if len(options) > 0 {
		_ = json.Unmarshal(options, &r.Options)
	}
	if len(schema) > 0 {
		r.Schema = json.RawMessage(schema)
	}
	r.DeliveredAt = deliveredAt
	r.AnsweredAt = answeredAt
	r.ExpiresAt = expiresAt
	return r, nil
}

// CreateHumanRequest inserts a new pending request. Id collisions (activity
// retry after a partial failure) update nothing — the row already exists.
// project_id is optional: ask_human rows always carry one, while out-of-run
// requests (artifact review rounds, docs/artifact-lifecycle.md §6 Phase 2)
// are installation-scoped and carry only the orphan run marker.
func (s *Store) CreateHumanRequest(ctx context.Context, r *HumanRequest) error {
	return insertHumanRequest(ctx, s.pool, r)
}

func insertHumanRequest(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, r *HumanRequest) error {
	if r.ID == "" || r.RunID == "" || r.Question == "" {
		return errors.New("id, run_id and question are required")
	}
	if r.Status == "" {
		r.Status = HumanStatusPending
	}
	if r.Options == nil {
		r.Options = []string{}
	}
	var expiresAt any
	if r.ExpiresAt != nil {
		expiresAt = *r.ExpiresAt
	}
	_, err := db.Exec(ctx,
		`INSERT INTO human_request
		 (id, run_id, project_id, agent_id, agent_version, recipient, resolved_user, question, context, options, schema,
		  status, channel, thread_ref, source_message_ref, timeout_seconds, timeout_policy, execution_identity_id, created_at, expires_at,
		  matrix_conversation_id, matrix_approval_hash, goal_id, task_id, artifact_id)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,now(),$19,$20,$21,$22,$23,$24)
		 ON CONFLICT (id) DO NOTHING`,
		r.ID, r.RunID, r.ProjectID, r.AgentID, r.AgentVersion, r.Recipient, r.ResolvedUser, r.Question, r.Context,
		marshalStrings(r.Options), nullableJSON(r.Schema), r.Status, r.Channel, r.ThreadRef, r.SourceMessageRef, r.TimeoutSeconds, r.TimeoutPolicy,
		r.ExecutionIdentityID, expiresAt, r.MatrixConversationID, r.MatrixApprovalHash, r.GoalID, r.TaskID, r.ArtifactID)
	return err
}

// QueueMatrixHumanRequest сохраняет вопрос вместе с адресом доставки.
func (s *Store) QueueMatrixHumanRequest(ctx context.Context, r *HumanRequest, e ConversationOutboxEvent) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := insertHumanRequest(ctx, tx, r); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO conversation_outbox (id, organization_id, conversation_id, event_type, payload)
		SELECT $1,$2,$3,$4,$5 FROM human_request h WHERE h.id=$6
			AND h.matrix_conversation_id=$3 AND h.run_id=$7 AND h.resolved_user=$8
			AND h.thread_ref=$9 AND h.matrix_approval_hash=$10 AND h.status='pending'
			AND h.source_message_ref='' AND h.question<>''
			AND h.created_at > now()-interval '720 hours'
			AND (h.expires_at IS NULL OR h.expires_at > now())
		ON CONFLICT (id) DO NOTHING`, e.ID, e.OrganizationID, e.ConversationID, e.EventType, e.Payload,
		r.ID, r.RunID, r.ResolvedUser, r.ThreadRef, r.MatrixApprovalHash)
	if err != nil {
		return err
	}
	var queued bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM conversation_outbox WHERE id=$1 AND conversation_id=$2
			AND event_type=$3 AND payload->>'human_request_id'=$4
	) OR EXISTS (
		SELECT 1 FROM human_request WHERE id=$4 AND matrix_conversation_id=$2
			AND run_id=$5 AND resolved_user=$6 AND source_message_ref<>''
	)`, e.ID, e.ConversationID, e.EventType, r.ID, r.RunID, r.ResolvedUser).Scan(&queued)
	if err != nil {
		return err
	}
	if !queued {
		return ErrConflict
	}
	return tx.Commit(ctx)
}

// CompleteMatrixQuestionDelivery связывает ID события с вопросом и завершает доставку атомарно.
func (s *Store) CompleteMatrixQuestionDelivery(ctx context.Context, e ConversationOutboxEvent, requestID, receipt string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Как при очистке тел, блокируем сначала вопрос, затем запись доставки.
	tag, err := tx.Exec(ctx, `
		UPDATE human_request SET source_message_ref=$3, delivered_at=COALESCE(delivered_at,now()),
			status=CASE WHEN status='pending' THEN 'delivered' ELSE status END
		WHERE id=$1 AND matrix_conversation_id=$2 AND (source_message_ref='' OR source_message_ref=$3)
	`, requestID, e.ConversationID, receipt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	tag, err = tx.Exec(ctx, `
		UPDATE conversation_outbox SET status='delivered', delivered_at=now(), attempts=attempts+1, last_error=''
		WHERE id=$1 AND status='processing' AND next_attempt_at=$2
	`, e.ID, e.NextAttemptAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return tx.Commit(ctx)
}

// FindMatrixHumanRequestByEvent ищет точное событие вопроса, в том числе закрытого.
func (s *Store) FindMatrixHumanRequestByEvent(ctx context.Context, ownerID, eventID string) (HumanRequest, error) {
	row, err := scanHumanRequest(s.pool.QueryRow(ctx, `SELECT `+humanRequestColumns+`
		FROM human_request WHERE matrix_conversation_id <> '' AND source_message_ref <> ''
		AND source_message_ref = $1 AND resolved_user = $2`, eventID, ownerID))
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrNotFound
	}
	return row, err
}

// FindMatrixHumanRequestByThread ищет вопрос по корню его треда — в том числе
// закрытый: тред channel-direct вопроса после его закрытия остаётся живым в
// Matrix, и поздняя реплика в нём восстанавливает разговор. Комнаты в строке
// нет — event id глобально уникален, поэтому матч по thread_ref или точному
// событию вопроса без фильтра статуса (failed-строки в БД вне констант тоже
// должны исцеляться).
func (s *Store) FindMatrixHumanRequestByThread(ctx context.Context, ownerID, eventID string) (HumanRequest, error) {
	row, err := scanHumanRequest(s.pool.QueryRow(ctx, `SELECT `+humanRequestColumns+`
		FROM human_request WHERE channel = 'matrix' AND resolved_user = $1
		AND (thread_ref = $2 OR source_message_ref = $2)
		ORDER BY created_at DESC LIMIT 1`, ownerID, eventID))
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrNotFound
	}
	return row, err
}

// HasQueuedMatrixQuestion проверяет ожидающие подтверждения вопросы владельца в комнате бота.
func (s *Store) HasQueuedMatrixQuestion(ctx context.Context, ownerID, roomID, botID string) (bool, error) {
	var pending bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM human_request h JOIN conversation c ON c.id=h.matrix_conversation_id
		WHERE h.resolved_user=$1 AND c.owner_id=$1 AND h.status='pending'
		AND c.metadata->>'matrix_room_id'=$2 AND c.metadata->>'matrix_bot_id'=$3
		AND h.created_at > now()-interval '30 days'
		AND (h.expires_at IS NULL OR h.expires_at > now())
	)`, ownerID, roomID, botID).Scan(&pending)
	return pending, err
}

// ListOpenMatrixHumanRequests ищет вопросы текущего запуска треда и его дочерних запусков.
func (s *Store) ListOpenMatrixHumanRequests(ctx context.Context, conversationID, runID, ownerID string) ([]HumanRequest, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+humanRequestColumns+`
		FROM human_request WHERE matrix_conversation_id = $1 AND (run_id = $2 OR starts_with(run_id, $2 || '/'))
		AND resolved_user = $3 AND status IN ('pending','delivered') LIMIT 2`, conversationID, runID, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var requests []HumanRequest
	for rows.Next() {
		row, err := scanHumanRequest(rows)
		if err != nil {
			return nil, err
		}
		requests = append(requests, row)
	}
	return requests, rows.Err()
}

// nullableJSON maps an empty raw message to SQL NULL — an absent form must
// read back as NULL, not as the JSON literal "null".
func nullableJSON(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return raw
}

// DeliverHumanRequest records the resolution and delivery outcome: the
// concrete user the logical recipient resolved to and the channel used.
func (s *Store) DeliverHumanRequest(ctx context.Context, id, resolvedUser, status, channel, detail string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE human_request
		 SET resolved_user = $2, status = $3, channel = $4,
		     delivered_at = CASE WHEN $3 = 'delivered' THEN now() ELSE delivered_at END
		 WHERE id = $1 AND status = 'pending'`,
		id, resolvedUser, status, channel)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	_ = detail // reserved for future delivery diagnostics on the row
	return nil
}

// Delivery row statuses: delivered while answerable, failed when the
// transport rejected it, superseded once another member answered first.
const (
	HumanDeliveryDelivered  = "delivered"
	HumanDeliveryFailed     = "failed"
	HumanDeliverySuperseded = "superseded"
)

// AddHumanRequestDeliveries records the team fan-out (one row per member,
// upsert so an activity retry refreshes rather than duplicates).
func (s *Store) AddHumanRequestDeliveries(ctx context.Context, requestID string, deliveries []HumanRequestDelivery) error {
	if len(deliveries) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, d := range deliveries {
		if d.Status == "" {
			d.Status = HumanDeliveryDelivered
		}
		batch.Queue(`INSERT INTO human_request_delivery (request_id, user_id, channel, status, thread_ref, source_message_ref)
				 VALUES ($1, $2, $3, $4, $5, $6)
				 ON CONFLICT (request_id, user_id) DO UPDATE SET channel = EXCLUDED.channel, status = EXCLUDED.status,
				 thread_ref = EXCLUDED.thread_ref, source_message_ref = EXCLUDED.source_message_ref`,
			requestID, d.UserID, d.Channel, d.Status, d.ThreadRef, d.SourceMessageRef)
	}
	return s.pool.SendBatch(ctx, batch).Close()
}

// ListOpenHumanRequestDeliveries returns the delivery rows of still-open
// requests: the channel inbound loop maps each row to a member whose chat may
// answer the request.
func (s *Store) ListOpenHumanRequestDeliveries(ctx context.Context) ([]HumanRequestDelivery, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT d.request_id, d.user_id, d.channel, d.status, d.thread_ref, d.source_message_ref, d.created_at
		 FROM human_request_delivery d
		 JOIN human_request h ON h.id = d.request_id
		 WHERE h.status IN ('pending','delivered')
		 ORDER BY d.created_at, d.user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []HumanRequestDelivery{}
	for rows.Next() {
		var d HumanRequestDelivery
		if err := rows.Scan(&d.RequestID, &d.UserID, &d.Channel, &d.Status, &d.ThreadRef, &d.SourceMessageRef, &d.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, rows.Err()
}

// supersedeDeliveries is the fan-out counterpart of closing a request: the
// copies that nobody answered stop being answerable. Observability only —
// open-request matching already excludes closed requests.
func (s *Store) supersedeDeliveries(ctx context.Context, requestIDs ...string) {
	if len(requestIDs) == 0 {
		return
	}
	_, _ = s.pool.Exec(ctx,
		`UPDATE human_request_delivery SET status = $2 WHERE request_id = ANY($1) AND status = 'delivered'`,
		requestIDs, HumanDeliverySuperseded)
}

// SetHumanRequestThreadRef records the conversation thread of a delivered
// question (slack ts, docs/channels.md §9). Fill-when-empty: the thread the
// question opened (or the user's first threaded reply established) stays the
// conversation anchor — later candidates never re-point it. ErrNotFound when
// the row does not exist.
func (s *Store) SetHumanRequestThreadRef(ctx context.Context, id, threadRef string) error {
	if strings.TrimSpace(threadRef) == "" {
		return nil
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE human_request SET thread_ref = $2 WHERE id = $1 AND thread_ref = ''`,
		id, strings.TrimSpace(threadRef))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		// Either unknown id or the thread is already pinned — distinguish for
		// the caller.
		if _, err := s.GetHumanRequest(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// SetHumanRequestSourceMessageRef pins the exact question message for
// transports where a thread may contain several independently answerable
// interactions. Fill-only semantics preserve the original address on retry.
func (s *Store) SetHumanRequestSourceMessageRef(ctx context.Context, id, messageRef string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE human_request SET source_message_ref=$2 WHERE id=$1 AND source_message_ref=''`, id, messageRef)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM human_request WHERE id=$1)`, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
	}
	return nil
}

// HumanRequestSession — сессия, в контексте которой возник запрос к человеку
// (docs/worksession-improvments.md §5.2: каждый запрос несёт свою сессию).
type HumanRequestSession struct {
	RequestID string `json:"request_id"`
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
}

// ListHumanRequestSessions находит сессии для пачки запросов одним запросом,
// без N+1: запрос принадлежит сессии, если связан её диалог, запуск или work
// item. Берётся самая недавно активная сессия из подходящих — запрос мог
// попасть в несколько сессий, и человеку нужна та, в которой он работает.
//
// Выводится по связям, а не хранится в самом запросе: связи сессии меняются
// (диалог добавили в сессию позже, чем возник вопрос), и хранимая копия
// устаревала бы, показывая запрос в сессии, из которой его уже убрали.
func (s *Store) ListHumanRequestSessions(ctx context.Context, requestIDs []string) (map[string]HumanRequestSession, error) {
	result := map[string]HumanRequestSession{}
	if len(requestIDs) == 0 {
		return result, nil
	}
	rows, err := s.pool.Query(ctx,
		`WITH req AS (
			SELECT id, run_id, task_id,
			       CASE WHEN left(run_id, 4) = 'req-' THEN substr(run_id, 5) ELSE '' END AS local_req
			FROM human_request
			WHERE id = ANY($1)
		 )
		 SELECT h.id, l.session_id, ws.title
		 FROM req h
		 JOIN workspace_work_session_link l ON (
		      (l.kind IN ('run','dialog') AND h.run_id <> '' AND (
		          l.ref_id = h.run_id
		          OR (l.kind = 'dialog' AND h.local_req <> '' AND (
		              l.ref_id = 'convrun-' || substr(h.local_req, 9)
		              OR EXISTS (
		                  SELECT 1
		                  FROM conversation_task ct
		                  JOIN conversation c ON c.id = ct.conversation_id
		                  WHERE ct.run_id <> ''
		                    AND starts_with(h.local_req, ct.run_id || '-')
		                    AND COALESCE(c.metadata->>'desktop_thread', '') <> ''
		                    AND l.ref_id IN (
		                        c.metadata->>'desktop_thread',
		                        regexp_replace(c.metadata->>'desktop_thread', '^(task|agent):', '')
		                    )
		              )
		              OR (left(l.ref_id, 5) = 'task:' AND starts_with(h.local_req, substr(l.ref_id, 6) || '-'))
		          ))
		      ))
		   OR (l.kind IN ('task','dialog') AND h.task_id <> '' AND l.ref_id = h.task_id))
		 JOIN workspace_work_session ws ON ws.id = l.session_id
		 ORDER BY h.id, ws.last_activity_at DESC`, requestIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item HumanRequestSession
		if err := rows.Scan(&item.RequestID, &item.SessionID, &item.Title); err != nil {
			return nil, err
		}
		// Первая строка по каждому запросу — самая активная сессия.
		if _, seen := result[item.RequestID]; !seen {
			result[item.RequestID] = item
		}
	}
	return result, rows.Err()
}

// AnswerHumanRequest closes a request with the human's response. Only
// pending/delivered rows can be answered — a late answer after expiry is
// recorded but does not resurrect the wait. For team requests the first
// answer wins: later answers find the row closed and change nothing.
//
// The second return value reports a REAL transition (the row actually moved
// pending/delivered → answered). The approval endpoint and the workflow's
// close activity race to close the same row; a nil error alone would emit a
// hitl.verdict.recorded from BOTH — the duplicate «Решение человека» pair in
// the trace. Only the winner journals the verdict.
func (s *Store) AnswerHumanRequest(ctx context.Context, id, response, answeredBy string) (HumanRequest, bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE human_request
			 SET status = 'answered', response = $2, answered_by = $3, answered_at = now()
			 WHERE id = $1 AND status IN ('pending','delivered')`,
		id, response, answeredBy)
	if err != nil {
		return HumanRequest{}, false, err
	}
	transitioned := tag.RowsAffected() > 0
	if transitioned {
		// Team fan-out: the first answer wins, the other members' copies close.
		s.supersedeDeliveries(ctx, id)
	}
	if !transitioned {
		// Either unknown id or already closed; distinguish for the caller.
		if _, err := s.GetHumanRequest(ctx, id); err != nil {
			return HumanRequest{}, false, err
		}
	}
	row, err := s.GetHumanRequest(ctx, id)
	return row, transitioned, err
}

// CancelHumanRequest marks an open request cancelled (the human declined to
// answer or the run was cancelled outright).
func (s *Store) CancelHumanRequest(ctx context.Context, id, actor string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE human_request
		 SET status = 'cancelled', answered_by = $2, answered_at = now()
		 WHERE id = $1 AND status IN ('pending','delivered')`,
		id, actor)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		s.supersedeDeliveries(ctx, id)
	}
	if tag.RowsAffected() == 0 {
		if _, err := s.GetHumanRequest(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// ExpireHumanRequests sweeps overdue requests (docs/org-structure.md §33):
// lazy expiry for rows the workflow's close-activity could not reach. Returns
// the expired ids for audit.
func (s *Store) ExpireHumanRequests(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`UPDATE human_request
			 SET status = 'expired'
			 WHERE status IN ('pending','delivered') AND expires_at IS NOT NULL AND expires_at < now()
			 RETURNING id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.supersedeDeliveries(ctx, ids...)

	// Terminal-run hygiene (the 26-stale-asks incident): an ask whose RUN is
	// already over (crashed, failed, cancelled) can never be answered — the
	// workflow that would close it is gone. Cancel such rows so badges and
	// the waiting filter stop counting ghost questions. Best-effort sweep,
	// same cadence as the deadline pass above.
	ghostIds, gErr := s.cancelAsksOfTerminalRuns(ctx)
	if gErr != nil {
		return ids, gErr
	}
	ids = append(ids, ghostIds...)
	// Мандат-карточки (run_id «mandate-request/…») первым sweep'ом не
	// накрывались: их run_id с раном напрямую не соединяется.
	mandateIds, mErr := s.cancelMandateCardsOfTerminalRuns(ctx)
	if mErr != nil {
		return ids, mErr
	}
	return append(ids, mandateIds...), nil
}

// terminalRunStatusesSQL — словарь терминальных статусов workspace_run (§4.2,
// единый с desktopHitlRunTerminal): вопрос рана с таким статусом не может
// быть отвечен — workflow, который бы его закрыл, уже завершён.
const terminalRunStatusesSQL = `'completed','succeeded','failed','cancelled','turn_limit','time_limit','token_limit','budget_limit'`

// cancelAsksOfTerminalRuns closes open asks whose workspace_run row reached
// a terminal status. Returns the closed request ids.
func (s *Store) cancelAsksOfTerminalRuns(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`UPDATE human_request h
			 SET status = 'cancelled', answered_by = 'system-sweep', answered_at = now()
			 FROM workspace_run r
			 WHERE h.run_id = r.run_id
			   AND h.status IN ('pending','delivered')
			   AND r.status IN (`+terminalRunStatusesSQL+`)
			 RETURNING h.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) > 0 {
		s.supersedeDeliveries(ctx, ids...)
	}
	return ids, nil
}

// cancelMandateCardsOfTerminalRuns — мандат-карточки запроса полномочий
// (execution.mandate.request): run_id у них «mandate-request/«id»» и с раном
// напрямую не соединяется, поэтому предыдущий sweep их не видел — карточка
// висела открытой вечно, хотя её ран уже завершён. Закрываем карточку и
// отказываем сам запрошенный мандат (requested/reviewing → denied, §6.3 —
// выдать его больше некому и нечем: workflow решения мёртв). Активные
// (выданные) мандаты не трогаем — они живут своей жизнью и истекают сами.
func (s *Store) cancelMandateCardsOfTerminalRuns(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`WITH denied AS (
			UPDATE desktop_mandate m
				SET status = 'denied', revoked_at = now()
				FROM workspace_run r
				WHERE m.run_id = r.run_id
				  AND m.status IN ('requested','reviewing')
				  AND r.status IN (`+terminalRunStatusesSQL+`)
				RETURNING m.id
		)
		UPDATE human_request h
			 SET status = 'cancelled', answered_by = 'system-sweep', answered_at = now()
			 FROM denied d
			 WHERE h.run_id = 'mandate-request/' || d.id
			   AND h.status IN ('pending','delivered')
			 RETURNING h.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) > 0 {
		s.supersedeDeliveries(ctx, ids...)
	}
	return ids, nil
}

// ExpireHumanRequestByID expires one request if it is still open. Used by
// the workflow's close activity; ErrNotFound when the row does not exist.
func (s *Store) ExpireHumanRequestByID(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE human_request
		 SET status = 'expired'
		 WHERE id = $1 AND status IN ('pending','delivered')`, id)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() > 0 {
		s.supersedeDeliveries(ctx, id)
		return true, nil
	}
	if _, err := s.GetHumanRequest(ctx, id); err != nil {
		return false, err
	}
	return false, nil // already closed by someone else
}

// GetHumanRequest fetches one row by id (= ask operation id).
func (s *Store) GetHumanRequest(ctx context.Context, id string) (HumanRequest, error) {
	row := s.pool.QueryRow(ctx,
		`SELECT `+humanRequestColumns+` FROM human_request WHERE id = $1`, id)
	r, err := scanHumanRequest(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// ListHumanRequests returns requests filtered by project and/or status and/or
// the resolved recipient, newest first. nil filter values are skipped.
func (s *Store) ListHumanRequests(ctx context.Context, project, status, resolvedUser string, onlyOpen bool) ([]HumanRequest, error) {
	return s.listHumanRequests(ctx, project, nil, status, resolvedUser, onlyOpen, false)
}

// listHumanRequests is the shared open-listing query. workflowOnly drops the
// channel-notification rows (artifact review notices, id artifact-review/…)
// that share this table: they «wait for a human» too, but the consumers that
// count AGENT asks (the runs tab, the header badge) must not see them — the
// review notices surface in artifacts/channels instead.
func (s *Store) listHumanRequests(ctx context.Context, project string, projects []string, status, resolvedUser string, onlyOpen, workflowOnly bool) ([]HumanRequest, error) {
	query := `SELECT ` + humanRequestColumns + ` FROM human_request WHERE 1=1`
	args := []any{}
	if project != "" {
		args = append(args, project)
		query += ` AND project_id = $` + strconv.Itoa(len(args))
	}
	if projects != nil {
		args = append(args, textListArg(projects))
		query += ` AND project_id = ANY($` + strconv.Itoa(len(args)) + `)`
	}
	if status != "" {
		args = append(args, status)
		query += ` AND status = $` + strconv.Itoa(len(args))
	}
	if resolvedUser != "" {
		args = append(args, resolvedUser)
		query += ` AND resolved_user = $` + strconv.Itoa(len(args))
	}
	if onlyOpen {
		query += ` AND status IN ('pending','delivered')`
	}
	if workflowOnly {
		query += ` AND run_id NOT LIKE 'artifact-review/%'`
	}
	query += ` ORDER BY created_at DESC LIMIT 200`
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []HumanRequest{}
	for rows.Next() {
		r, err := scanHumanRequest(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// ListHumanRequestsInProjects is the any-of variant for cross-project
// listings (docs/activity-scoping.md §5): projects=nil means no constraint
// (the channel reply matcher already relied on that via the empty project),
// an empty non-nil slice matches nothing — the caller answers for a principal
// who sees no projects and must not see everyone else's rows instead.
func (s *Store) ListHumanRequestsInProjects(ctx context.Context, projects []string, status, resolvedUser string, onlyOpen bool) ([]HumanRequest, error) {
	return s.listHumanRequests(ctx, "", projects, status, resolvedUser, onlyOpen, false)
}

// ListHumanRequestsWorkflowOnly is the open-asks listing for ask counters:
// channel-notification rows (artifact review notices) never count.
func (s *Store) ListHumanRequestsWorkflowOnly(ctx context.Context, project string, projects []string, status, resolvedUser string, onlyOpen bool) ([]HumanRequest, error) {
	return s.listHumanRequests(ctx, project, projects, status, resolvedUser, onlyOpen, true)
}

// ListHumanRequestsByRun returns every request of one run, oldest first —
// the verdict projection reads the whole ask history of the run
// (specs/quality-loop.md §3; served by idx_human_request_run).
func (s *Store) ListHumanRequestsByRun(ctx context.Context, runID string) ([]HumanRequest, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+humanRequestColumns+` FROM human_request WHERE run_id = $1 ORDER BY created_at, id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []HumanRequest{}
	for rows.Next() {
		r, err := scanHumanRequest(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// HumanRequestContextFilter is the Team OS object scoping (docs/team-os.md
// §11.3): requests by workspace (project), goal or task. Only the set fields
// narrow the list.
type HumanRequestContextFilter struct {
	Project  string
	GoalID   string
	TaskID   string
	Status   string
	OnlyOpen bool
}

// ListHumanRequestsByContext serves the Team OS decision queries (§11.3):
// запросы по Workspace, Task и Goal.
func (s *Store) ListHumanRequestsByContext(ctx context.Context, f HumanRequestContextFilter) ([]HumanRequest, error) {
	query := `SELECT ` + humanRequestColumns + ` FROM human_request WHERE 1=1`
	args := []any{}
	if f.Project != "" {
		args = append(args, f.Project)
		query += ` AND project_id = $` + strconv.Itoa(len(args))
	}
	if f.GoalID != "" {
		args = append(args, f.GoalID)
		query += ` AND goal_id = $` + strconv.Itoa(len(args))
	}
	if f.TaskID != "" {
		args = append(args, f.TaskID)
		query += ` AND task_id = $` + strconv.Itoa(len(args))
	}
	if f.Status != "" {
		args = append(args, f.Status)
		query += ` AND status = $` + strconv.Itoa(len(args))
	}
	if f.OnlyOpen {
		query += ` AND status IN ('pending','delivered')`
	}
	query += ` ORDER BY created_at DESC LIMIT 200`
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []HumanRequest{}
	for rows.Next() {
		r, err := scanHumanRequest(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// SetHumanRequestContext links a request to its Team OS objects (§11.2) —
// only filling blanks; a row never loses an already recorded reference.
func (s *Store) SetHumanRequestContext(ctx context.Context, id, project, goalID, taskID, artifactID string) (HumanRequest, error) {
	r, err := s.GetHumanRequest(ctx, id)
	if err != nil {
		return r, err
	}
	if project != "" && r.ProjectID == "" {
		r.ProjectID = project
	}
	if goalID != "" && r.GoalID == "" {
		r.GoalID = goalID
	}
	if taskID != "" && r.TaskID == "" {
		r.TaskID = taskID
	}
	if artifactID != "" && r.ArtifactID == "" {
		r.ArtifactID = artifactID
	}
	_, err = s.pool.Exec(ctx,
		`UPDATE human_request SET project_id=$2, goal_id=$3, task_id=$4, artifact_id=$5 WHERE id=$1`,
		r.ID, r.ProjectID, r.GoalID, r.TaskID, r.ArtifactID)
	if err != nil {
		return r, err
	}
	return r, nil
}
