// Package postgres implements the observation journal store on PostgreSQL.
// Extracted verbatim from the frozen FRP substrate (era 1) when the journal
// became its own service — see docs/product-architecture.md.
package postgres

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/temporality-project/temporality/internal/pgpool"
	"github.com/temporality-project/temporality/observation"
)

//go:embed migrations/observation_events.up.sql
var observationEventsSchema string

//go:embed migrations/observation_events_indexes.up.sql
var observationEventsIndexes string

//go:embed migrations/observation_events_retention.up.sql
var observationEventsRetention string

//go:embed migrations/observation_events_redact_repair.up.sql
var observationEventsRedactRepair string

//go:embed migrations/observation_events_redact_repair_knowledge.up.sql
var observationEventsRedactRepairKnowledge string

//go:embed migrations/observation_events_dead_indexes.up.sql
var observationEventsDeadIndexes string

// journalMigrations lists the boot-time SQL migrations in application order.
// The retention file must come after the baseline: it CREATE OR REPLACEs the
// trigger function the baseline creates. The redact-repair file must come
// after the retention one: it DISABLEs the append-only trigger for the
// duration of its one-time data pass and re-ENABLEs it in the same
// transaction (a failure rolls both back). The dead-index file must come
// LAST: the baseline no longer builds observation_events_project_time_idx
// itself, but a database migrated before that change still has it, and the
// indexes file must have built its twin (project_occurred_idx) before the
// duplicate is dropped — so the projection never loses its index. All are
// idempotent and re-run on every boot (plain multi-statement Exec —
// PostgreSQL wraps each file in an implicit transaction). The
// knowledge-embedding column conversion runs after them in Go
// (migrateKnowledgeEmbeddingBytea): its data pass needs the same
// little-endian float32 codec the runtime uses, so there is one encoding in
// the codebase rather than a SQL re-implementation. The blob-store file
// (payload offload, §8.1/§8.3) is independent of the trigger and runs last.
var journalMigrations = []string{
	observationEventsSchema,
	observationEventsIndexes,
	observationEventsRetention,
	observationEventsRedactRepair,
	observationEventsRedactRepairKnowledge,
	observationEventsDeadIndexes,
	observationEventBlobsSchema,
}

type Store struct{ pool *pgxpool.Pool }

// journalWorkMem is the per-session work_mem the journal asks PostgreSQL for.
// The server default (4 MB) is far below what the knowledge projection needs:
// loadEvents replays the whole knowledge/hint corpus of a project (~96 K rows
// × ~800 B on the production stand) and the planner serves it as a bitmap scan
// + sort, so every recompute spilled ~100 MB of external merge onto disk across
// three workers (488 ms, measured). 64 MB keeps that sort in memory. It is set
// per connection via RuntimeParams — not ALTER ROLE or postgresql.conf — so it
// applies to this pool only: work_mem is per sort/hash node per connection, and
// a server-wide raise would multiply across every pool and every concurrent
// query. A `options=-c work_mem=…` in the URL still wins: pgx merges URL
// parameters after these defaults.
const journalWorkMem = "64MB"

func Open(ctx context.Context, url string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	// SetDefault honours both ways an operator may pin work_mem in the URL: a
	// bare `work_mem=` query parameter and `options=-c work_mem=`.
	pgpool.SetDefault(cfg.ConnConfig.RuntimeParams, "work_mem", journalWorkMem)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err = pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close() { s.pool.Close() }

// Migrate applies the journal schema. Idempotent: CREATE ... IF NOT EXISTS
// everywhere, so it is safe on databases that already ran the historical
// FRP migration chain (which created the same table as 000018).
func (s *Store) Migrate(ctx context.Context) error {
	for i, migration := range journalMigrations {
		if _, err := s.pool.Exec(ctx, migration); err != nil {
			return fmt.Errorf("journal migration %d: %w", i, err)
		}
	}
	if err := s.migrateKnowledgeEmbeddingBytea(ctx); err != nil {
		return fmt.Errorf("journal migration knowledge_embedding bytea: %w", err)
	}
	return nil
}

// retentionSweepGUC is the session-scoped custom GUC that marks one connection
// as the retention sweeper: the append-only trigger
// (migrations/observation_events_retention.up.sql) permits DELETE only while
// it reads 'on' on that session. Custom GUCs are settable by any role.
const retentionSweepGUC = "temporality.retention_sweep"

const (
	retentionSweepSetSQL   = `SET ` + retentionSweepGUC + ` = 'on'`
	retentionSweepResetSQL = `RESET ` + retentionSweepGUC
)

// retentionSweepSQL deletes one bounded batch of expired events. PostgreSQL
// has no DELETE ... LIMIT, so the batch is picked by ctid first; the outer
// delete then hits exactly those rows. now() - $1::interval keeps the cutoff
// on the database clock, so sweepers on skewed app servers cannot over-retain.
const retentionSweepSQL = `DELETE FROM observation_events
	WHERE ctid IN (
		SELECT ctid FROM observation_events
		WHERE occurred_at <= now() - $1::interval
		LIMIT $2
	)`

const retentionSweepDefaultBatchSize = 5000

// RetentionSweep deletes observation events older than olderThan in
// batchSize chunks and returns the total rows removed. batchSize <= 0 falls
// back to retentionSweepDefaultBatchSize. While it runs, the GUC
// temporality.retention_sweep lifts the append-only trigger for this one
// connection — DELETE only, UPDATE stays rejected. The GUC is RESET before
// the connection returns to the pool: pgxpool hands the same connection to
// the next borrower with its session state intact, so a leaked 'on' would
// poke a permanent hole in the append-only guarantee for ordinary clients.
func (s *Store) RetentionSweep(ctx context.Context, olderThan time.Duration, batchSize int) (int64, error) {
	if olderThan <= 0 {
		return 0, fmt.Errorf("retention sweep: olderThan must be positive, got %s", olderThan)
	}
	if batchSize <= 0 {
		batchSize = retentionSweepDefaultBatchSize
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	// The RESET deliberately runs on a context that survives caller
	// cancellation: a cancelled sweep must still clear the session before the
	// connection re-enters the pool.
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), retentionSweepResetSQL)
		conn.Release()
	}()
	if _, err := conn.Exec(ctx, retentionSweepSetSQL); err != nil {
		return 0, fmt.Errorf("enable %s: %w", retentionSweepGUC, err)
	}
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		tag, err := conn.Exec(ctx, retentionSweepSQL, olderThan, batchSize)
		if err != nil {
			return total, fmt.Errorf("retention sweep batch: %w", err)
		}
		deleted := tag.RowsAffected()
		total += deleted
		if deleted == 0 {
			return total, nil
		}
	}
}

// appendObservationSQL is the single-row insert shared by the one-event and
// batch append paths, so the two cannot drift apart.
const appendObservationSQL = `INSERT INTO observation_events
	(source_id,event_id,schema,occurred_at,received_at,integration,source_version,project_id,run_id,task_id,actor_id,actor_type,parent_event_id,type,data,evidence)
	VALUES ($1,$2,$3,$4,COALESCE($5::timestamptz,clock_timestamp()),$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
	ON CONFLICT (source_id,event_id) DO NOTHING`

// encodeObservationEvent marshals the JSONB columns and normalizes the
// received_at bind (NULL = let the database clock stamp it). Data and evidence
// are scrubbed of NUL bytes first: PostgreSQL rejects \u0000 escapes on JSONB
// input (SQLSTATE 22P05), and one poisoned event must never wedge the ingest.
func encodeObservationEvent(event observation.Event) (data, evidence []byte, receivedAt any, err error) {
	event = observation.ScrubNULEvent(event)
	data, err = json.Marshal(event.Data)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("encode event data: %w", err)
	}
	evidence, err = json.Marshal(event.Evidence)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("encode event evidence: %w", err)
	}
	if !event.ReceivedAt.IsZero() {
		receivedAt = event.ReceivedAt
	}
	return data, evidence, receivedAt, nil
}

const notifyEventsChangedSQL = `SELECT pg_notify('observation_events_changed', $1)`

// notifyEventsChanged wakes LISTEN/NOTIFY subscribers (the SSE wake path)
// after a successful append. Best effort by design: a dropped notification
// costs one 1.5s polling fallback, never an ingest failure.
func (s *Store) notifyEventsChanged(ctx context.Context, project string) {
	_, _ = s.pool.Exec(ctx, notifyEventsChangedSQL, project)
}

func (s *Store) AppendObservation(ctx context.Context, event observation.Event) (bool, error) {
	if err := event.Validate(); err != nil {
		return false, err
	}
	prepared, blobs := prepareObservationEvent(event)
	data, evidence, receivedAt, err := encodeObservationEvent(prepared)
	if err != nil {
		return false, err
	}
	if err := s.persistPayloadBlobs(ctx, prepared, blobs); err != nil {
		return false, err
	}
	result, err := s.pool.Exec(ctx, appendObservationSQL,
		prepared.Source.ID, prepared.EventID, prepared.Schema, prepared.OccurredAt, receivedAt,
		prepared.Source.Integration, prepared.Source.Version, prepared.Context.Project, prepared.Context.Run,
		prepared.Context.Task, prepared.Context.Actor.ID, prepared.Context.Actor.Type,
		prepared.Context.ParentEventID, prepared.Type, data, evidence)
	if err != nil {
		return false, err
	}
	if result.RowsAffected() == 1 {
		s.notifyEventsChanged(ctx, prepared.Context.Project)
		return true, nil
	}
	previous, err := s.getObservationRaw(ctx, prepared.Source.ID, prepared.EventID)
	if err != nil {
		return false, err
	}
	prepared.ReceivedAt = previous.ReceivedAt
	if observation.SameEventFacts(previous, prepared) {
		return false, nil
	}
	return false, observation.ErrConflict
}

// distinctProjects returns the unique, order-stable project ids of a batch:
// one pg_notify per project wakes exactly the watchers that can see them.
func distinctProjects(events []observation.Event) []string {
	seen := make(map[string]struct{}, len(events))
	projects := make([]string, 0, 1)
	for _, event := range events {
		project := event.Context.Project
		if _, ok := seen[project]; ok {
			continue
		}
		seen[project] = struct{}{}
		projects = append(projects, project)
	}
	return projects
}

// AppendObservationBatch appends a group of events in one round trip (pgx
// Batch, same framing as UpsertKnowledgeEmbeddings). Hint activation telemetry
// (hint.query + one hint.offered per offer) is the caller that pays per-event
// inserts today. Every event is validated and encoded up front — a rejected
// event aborts the batch before anything is written. SQL failures do not stop
// the drain: every queued statement still executes, the first error is
// returned, so a partial batch is visible to the caller.
func (s *Store) AppendObservationBatch(ctx context.Context, events []observation.Event) error {
	batch := &pgx.Batch{}
	for _, event := range events {
		if err := event.Validate(); err != nil {
			return err
		}
		prepared, blobs := prepareObservationEvent(event)
		data, evidence, receivedAt, err := encodeObservationEvent(prepared)
		if err != nil {
			return err
		}
		if err := s.persistPayloadBlobs(ctx, prepared, blobs); err != nil {
			return err
		}
		batch.Queue(appendObservationSQL,
			event.Source.ID, event.EventID, event.Schema, event.OccurredAt, receivedAt,
			event.Source.Integration, event.Source.Version, event.Context.Project, event.Context.Run,
			event.Context.Task, event.Context.Actor.ID, event.Context.Actor.Type,
			event.Context.ParentEventID, event.Type, data, evidence)
	}
	if batch.Len() == 0 {
		return nil
	}
	// Wake subscribers after the inserts: one notification per project, even
	// when the batch itself failed partially — a spurious wake is a harmless
	// extra poll, and its own error must never mask the insert result.
	notifyProjects := distinctProjects(events)
	for _, project := range notifyProjects {
		batch.Queue(notifyEventsChangedSQL, project)
	}
	br := s.pool.SendBatch(ctx, batch)
	defer br.Close()
	var firstErr error
	for range events {
		if _, err := br.Exec(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for range notifyProjects {
		_, _ = br.Exec()
	}
	return firstErr
}

func (s *Store) GetObservation(ctx context.Context, sourceID, eventID string) (observation.Event, error) {
	event, err := s.getObservationRaw(ctx, sourceID, eventID)
	if err != nil {
		return observation.Event{}, err
	}
	// Чтение гидратирует тела payload прозрачно: живая ссылка снова становится
	// строкой, вытесненная — маркером payload_evicted.
	hydrated := []observation.Event{event}
	if err := s.hydrateObservationEvents(ctx, hydrated); err != nil {
		return observation.Event{}, err
	}
	return hydrated[0], nil
}

// getObservationRaw читает событие как оно лежит (ссылки payload без
// гидратации) — для идемпотентной проверки повторной доставки.
func (s *Store) getObservationRaw(ctx context.Context, sourceID, eventID string) (observation.Event, error) {
	event, err := scanObservation(s.pool.QueryRow(ctx, `SELECT source_id,event_id,schema,occurred_at,received_at,integration,source_version,project_id,run_id,task_id,actor_id,actor_type,parent_event_id,type,data,evidence
		FROM observation_events WHERE source_id=$1 AND event_id=$2`, sourceID, eventID))
	if errors.Is(err, pgx.ErrNoRows) {
		return observation.Event{}, observation.ErrNotFound
	}
	return event, err
}

func (s *Store) ListObservations(ctx context.Context, filter observation.Filter) ([]observation.Event, error) {
	page, err := s.ListObservationPage(ctx, filter, "")
	return page.Events, err
}

func (s *Store) ListObservationPage(ctx context.Context, filter observation.Filter, encodedCursor string) (observation.Page, error) {
	limit, err := observation.NormalizeLimit(filter.Limit)
	if err != nil {
		return observation.Page{}, err
	}
	cursor, err := observation.DecodeCursor(encodedCursor)
	if err != nil {
		return observation.Page{}, err
	}
	var cursorOccurred, cursorReceived, cursorSource, cursorEvent any
	if cursor != nil {
		cursorOccurred, cursorReceived = cursor.OccurredAt, cursor.ReceivedAt
		cursorSource, cursorEvent = cursor.SourceID, cursor.EventID
	}
	// Desc mode walks the window newest-first (the experience timeline loads
	// «от свежих к старым» so the newest activity paints first). Cursor
	// comparisons flip with the order; the cursor itself is the same tuple.
	desc := filter.Order == "desc"
	order := "ASC"
	cursorCmp := ">"
	if desc {
		order = "DESC"
		cursorCmp = "<"
	}
	where, whereArgs := observationFilterSQL(filter, cursorCmp, cursorOccurred, cursorReceived, cursorSource, cursorEvent)
	rows, err := s.pool.Query(ctx, `SELECT source_id,event_id,schema,occurred_at,received_at,integration,source_version,project_id,run_id,task_id,actor_id,actor_type,parent_event_id,type,data,evidence
		FROM observation_events
		`+where+`
		ORDER BY occurred_at `+order+`,received_at `+order+`,source_id `+order+`,event_id `+order+` LIMIT `+argPlaceholder(len(whereArgs)+1),
		append(whereArgs, limit+1)...)
	if err != nil {
		return observation.Page{}, err
	}
	defer rows.Close()
	events := make([]observation.Event, 0, limit+1)
	for rows.Next() {
		event, scanErr := scanObservation(rows)
		if scanErr != nil {
			return observation.Page{}, scanErr
		}
		events = append(events, event)
	}
	if err = rows.Err(); err != nil {
		return observation.Page{}, err
	}
	// Гидратация тел payload страницы: одна выборка blob'ов на страницу.
	if err := s.hydrateObservationEvents(ctx, events); err != nil {
		return observation.Page{}, err
	}
	page := observation.Page{Events: events}
	if len(events) > limit {
		page.Events = events[:limit]
		page.NextCursor = observation.EncodeCursor(page.Events[len(page.Events)-1])
	}
	return page, nil
}

// observationFilterSQL builds the catch-all WHERE clause shared by
// ListObservationPage and ProjectionEvents — one source of truth for the filter
// semantics, so the paginated and the single-pass listings can never drift.
// The cursor predicate is emitted only when cursorCmp is non-empty (the
// paginated path); ProjectionEvents passes "" and nil cursor values.
func observationFilterSQL(filter observation.Filter, cursorCmp string, cursorOccurred, cursorReceived, cursorSource, cursorEvent any) (string, []any) {
	args := []any{
		filter.Project, filter.SourceID, filter.EventID, filter.Run, filter.Task, filter.Actor, filter.Type,
		filter.Since, filter.Until, filter.KnownAt, cursorOccurred, cursorReceived, cursorSource, cursorEvent,
		filter.ScopeKind, textList(filter.ScopeIDs), textList(filter.KnowledgeIDs), textList(filter.Projects), textList(filter.Types),
		actorScopeArg(filter.ActorScope), filter.Path, textList(filter.Tasks), filter.State,
	}
	cursorPred := ""
	if cursorCmp != "" {
		cursorPred = `AND ($11::timestamptz IS NULL OR (occurred_at,received_at,source_id,event_id) ` + cursorCmp + ` ($11,$12,$13,$14))`
	} else {
		// No cursor: $11..$14 are still positional args (the cursor path owns
		// their slots), so every one of them needs a determinable type even
		// though the predicate never uses the values — an unmentioned bound
		// param answers 42P18 «could not determine data type of parameter
		// $11» at plan time and the no-cursor callers (ProjectionEvents, the
		// knowledge projection replay) 500. The always-true predicate types
		// the slots without changing the semantics: with the nil values the
		// no-cursor callers pass, each IS NULL is true.
		cursorPred = `AND ($11::timestamptz IS NULL OR occurred_at IS NOT NULL)
			AND ($12::timestamptz IS NULL OR received_at IS NOT NULL)
			AND ($13::text IS NULL OR source_id IS NOT NULL)
			AND ($14::text IS NULL OR event_id IS NOT NULL)`
	}
	where := `WHERE ($1='' OR project_id=$1) AND ($2='' OR source_id=$2) AND ($3='' OR event_id=$3)
		AND ($4='' OR run_id=$4) AND ($5='' OR task_id=$5) AND ($6='' OR actor_id=$6) AND ($7='' OR type=$7)
		AND ($8::timestamptz IS NULL OR occurred_at >= $8) AND ($9::timestamptz IS NULL OR occurred_at <= $9)
		AND ($10::timestamptz IS NULL OR received_at <= $10)
		` + cursorPred + `
		AND ($15='' OR data->>'scope_kind'=$15)
		AND (cardinality($16::text[]) = 0 OR data->>'scope_id' = ANY($16))
		AND (cardinality($17::text[]) = 0 OR data->>'knowledge_id' = ANY($17))
		AND (cardinality($18::text[]) = 0 OR project_id = ANY($18))
		AND (cardinality($19::text[]) = 0 OR type = ANY($19))
		AND ($20::text[] IS NULL OR run_id = '' OR actor_id = ANY($20) OR EXISTS (
		    SELECT 1 FROM workspace_run vr
		    WHERE vr.id = observation_events.run_id
		      AND (vr.exec_context->>'actor' = ANY($20) OR vr.exec_context->'authorized_by'->>'user_id' = ANY($20))))
		AND ($21='' OR data->>'path'=$21)
		AND (cardinality($22::text[]) = 0 OR task_id = ANY($22))
		AND ($23='' OR ($23='running' AND type='run.started' AND run_id<>'' AND NOT EXISTS (
			SELECT 1 FROM observation_events terminal
			WHERE terminal.run_id = observation_events.run_id
			  AND terminal.type IN ('run.completed','run.failed','run.cancelled'))))`
	return where, args
}

// NOTE (2026-12-02): the block above is numbered by hand and callers append
// their own arg AFTER these 23 (ListObservationPage puts the page LIMIT at
// $24). An off-by-one here once sent LIMIT into the path filter's slot — every
// events listing died with «argument of LIMIT must be type bigint, not type
// text». TestObservationFilterSQLPlaceholders pins the numbering contract.

func argPlaceholder(n int) string { return "$" + strconv.Itoa(n) }

// ProjectionEvents loads the whole filter in a single pass for the knowledge
// projection's full replay — the same WHERE as ListObservationPage, no LIMIT
// and no cursor. See the Store interface doc for why: ~190 pages per replay,
// up to 4 replays per recompute, made paging 90% of the 8.8 s cold projection.
func (s *Store) ProjectionEvents(ctx context.Context, filter observation.Filter) ([]observation.Event, error) {
	where, args := observationFilterSQL(filter, "", nil, nil, nil, nil)
	rows, err := s.pool.Query(ctx, `SELECT source_id,event_id,schema,occurred_at,received_at,integration,source_version,project_id,run_id,task_id,actor_id,actor_type,parent_event_id,type,data,evidence
		FROM observation_events
		`+where+`
		ORDER BY occurred_at ASC,received_at ASC,source_id ASC,event_id ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]observation.Event, 0, 1024)
	for rows.Next() {
		event, scanErr := scanObservation(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

type observationScanner interface{ Scan(...any) error }

// HealthEvents loads the dashboard aggregation window in a single pass
// (docs/system-dashboard.md §3.1): the same columns as ListObservationPage but
// no page limit — the aggregate must see the whole window, and paging 500-row
// chunks per dashboard poll would dwarf the query itself.
func (s *Store) HealthEvents(ctx context.Context, since time.Time, projects []string) ([]observation.Event, error) {
	types := append([]string(nil), observation.HealthEventTypes...)
	rows, err := s.pool.Query(ctx, `SELECT source_id,event_id,schema,occurred_at,received_at,integration,source_version,project_id,run_id,task_id,actor_id,actor_type,parent_event_id,type,data,evidence
		FROM observation_events
		WHERE occurred_at >= $1 AND type = ANY($2) AND (cardinality($3::text[]) = 0 OR project_id = ANY($3))`,
		since, textList(types), textList(projects))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]observation.Event, 0)
	for rows.Next() {
		event, scanErr := scanObservation(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

// textList normalizes a filter list so pgx always binds an array literal:
// cardinality of a bound empty array is 0, which makes the ANY/ID filters
// pass-through, while a SQL NULL would leave the condition unevaluated.
func textList(values []string) []string {
	if len(values) == 0 {
		return []string{}
	}
	return values
}

// actorScopeArg keeps nil distinguishable from empty for the run-visibility
// join: nil (no restriction — admins, service principals) must reach SQL as
// NULL so the `$21::text[] IS NULL` branch short-circuits the EXISTS; an
// empty non-nil slice stays an empty array and matches no runs.
func actorScopeArg(values []string) any {
	if values == nil {
		return nil
	}
	return values
}

func scanObservation(row observationScanner) (observation.Event, error) {
	var event observation.Event
	var data, evidence []byte
	err := row.Scan(&event.Source.ID, &event.EventID, &event.Schema, &event.OccurredAt,
		&event.ReceivedAt, &event.Source.Integration, &event.Source.Version,
		&event.Context.Project, &event.Context.Run, &event.Context.Task,
		&event.Context.Actor.ID, &event.Context.Actor.Type, &event.Context.ParentEventID,
		&event.Type, &data, &evidence)
	if err != nil {
		return event, err
	}
	event.Data = decodeJSONObject(event.Source.ID, event.EventID, data)
	event.Evidence = decodeEvidence(event.Source.ID, event.EventID, evidence)
	return event, nil
}

// decodeJSONObject parses the jsonb data column, which must hold a JSON
// object. The write path only ever produces objects, but jsonb itself allows
// scalars and arrays, and one out-of-band row (direct DB write, ancient
// writer) holding e.g. an array used to fail every listing that paged
// through it — /v1/agent/operations answered HTTP 500 forever. Degrade the
// row to a marker instead of failing the page; the journal stays append-only,
// so the row itself cannot be repaired in place.
func decodeJSONObject(sourceID, eventID string, data []byte) map[string]any {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		slog.Warn("observation event data is not a JSON object; degrading to marker", "source_id", sourceID, "event_id", eventID, "error", err)
		const keep = 512
		snippet := string(trimmed)
		if len(snippet) > keep {
			snippet = snippet[:keep] + "…"
		}
		return map[string]any{"_unparsed_data": snippet}
	}
	return parsed
}

// decodeEvidence parses the jsonb evidence column the same tolerant way: a
// malformed row loses its evidence but never fails the listing.
func decodeEvidence(sourceID, eventID string, evidence []byte) []observation.Evidence {
	trimmed := bytes.TrimSpace(evidence)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var parsed []observation.Evidence
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		slog.Warn("observation event evidence is not a JSON array; dropping", "source_id", sourceID, "event_id", eventID, "error", err)
		return nil
	}
	return parsed
}

// KnowledgeEmbedding is one stored semantic vector of a knowledge item.
type KnowledgeEmbedding struct {
	KnowledgeID string
	Model       string
	Dim         int
	Vector      []float32
}

// encodeVector packs a vector as little-endian float32 — the on-disk shape of
// observation_knowledge_embedding.embedding (bytea). 4 bytes per component:
// a 384-dim vector is 1.5 KB against ~2.8 KB as a JSON float array, and the
// decode is a plain binary read with no JSON parsing (that parsing was 1.8 s
// per full-corpus load on the production stand — the whole cost of the
// semantic tier's storage reads, the Seq Scan itself was 5 ms).
func encodeVector(vector []float32) []byte {
	raw := make([]byte, 4*len(vector))
	for i, v := range vector {
		binary.LittleEndian.PutUint32(raw[4*i:], math.Float32bits(v))
	}
	return raw
}

// decodeStoredVector unpacks one stored vector. Rows written before the bytea
// migration are JSON float arrays and still read: a JSON array is always
// longer than 4*dim bytes (each component costs at least a digit and a
// separator), and always starts with '[' — so a row of exactly the binary
// length is binary unless it opens like JSON. A float32 whose first byte happens
// to be '[' (1 in 256) still lands on the binary path: the JSON parse of raw
// binary fails and the length check is the fallback. Corrupt rows of either
// shape return false.
func decodeStoredVector(raw []byte, dim int) ([]float32, bool) {
	if dim <= 0 || len(raw) != 4*dim {
		return decodeJSONVector(raw, dim)
	}
	if len(raw) > 0 && raw[0] == '[' {
		if vector, ok := decodeJSONVector(raw, dim); ok {
			return vector, true
		}
	}
	vector := make([]float32, dim)
	for i := range vector {
		vector[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
	}
	return vector, true
}

func decodeJSONVector(raw []byte, dim int) ([]float32, bool) {
	var vector []float32
	if err := json.Unmarshal(raw, &vector); err != nil || len(vector) != dim {
		return nil, false
	}
	return vector, true
}

// migrateKnowledgeEmbeddingBytea converts observation_knowledge_embedding.embedding
// from the original JSONB float arrays to bytea (little-endian float32). It is
// a one-time data pass guarded by the column type: once the column is bytea
// every later boot pays one catalog lookup. The pass runs in a single
// transaction — the column swap and the rewritten rows commit together or not
// at all, so an interrupted boot simply retries. Rows are streamed in
// primary-key order and rewritten in batches, so memory stays bounded for any
// corpus size. Decode uses the runtime codec (decodeStoredVector) so the
// conversion cannot invent a second, drifting encoding.
func (s *Store) migrateKnowledgeEmbeddingBytea(ctx context.Context) error {
	var columnType string
	err := s.pool.QueryRow(ctx, `SELECT atttypid::regtype::text
		FROM pg_attribute
		WHERE attrelid = 'observation_knowledge_embedding'::regclass
		  AND attname = 'embedding' AND NOT attisdropped`).Scan(&columnType)
	if err != nil {
		return err
	}
	if columnType == "bytea" {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after Commit
	if _, err := tx.Exec(ctx, `ALTER TABLE observation_knowledge_embedding
		ADD COLUMN embedding_bytea bytea`); err != nil {
		return err
	}
	const batch = 500
	var lastID, lastModel string
	for {
		rows, err := tx.Query(ctx, `SELECT knowledge_id, model, dim, embedding::text
			FROM observation_knowledge_embedding
			WHERE (knowledge_id, model) > ($1, $2)
			ORDER BY knowledge_id, model LIMIT $3`, lastID, lastModel, batch)
		if err != nil {
			return err
		}
		type pending struct {
			id, model string
			raw       []byte
		}
		var buffer []pending
		read := 0
		for rows.Next() {
			var id, model string
			var dim int
			var text string
			if err := rows.Scan(&id, &model, &dim, &text); err != nil {
				rows.Close()
				return err
			}
			read++
			lastID, lastModel = id, model
			vector, ok := decodeStoredVector([]byte(text), dim)
			if !ok {
				// A corrupt legacy row: keep it out of the new column and let
				// the kernel re-embed it (ListKnowledgeEmbeddingGaps lists the
				// item as missing a vector once the row is gone).
				continue
			}
			buffer = append(buffer, pending{id: id, model: model, raw: encodeVector(vector)})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, item := range buffer {
			if _, err := tx.Exec(ctx, `UPDATE observation_knowledge_embedding
				SET embedding_bytea = $3 WHERE knowledge_id = $1 AND model = $2`,
				item.id, item.model, item.raw); err != nil {
				return err
			}
		}
		if read < batch {
			break
		}
	}
	// Corrupt legacy rows have no bytea copy: drop them instead of failing the
	// NOT NULL constraint, so the kernel's gap poller re-embeds them.
	if _, err := tx.Exec(ctx, `DELETE FROM observation_knowledge_embedding WHERE embedding_bytea IS NULL`); err != nil {
		return err
	}
	// Three statements, not one: PostgreSQL resolves every column name in a
	// multi-action ALTER TABLE before executing any of them, so
	// `ALTER COLUMN embedding SET NOT NULL` cannot name the column that
	// `RENAME COLUMN embedding_bytea TO embedding` produces in the same
	// statement — it resolves to the dropped jsonb column and the parse fails
	// (42601 syntax error at or near "RENAME"; the stand's journal crash-looped
	// on this after rewriting every row, 10 restarts × 15 K updates). Same
	// transaction, so the atomicity guarantee below is unchanged.
	for _, stmt := range []string{
		`ALTER TABLE observation_knowledge_embedding DROP COLUMN embedding`,
		`ALTER TABLE observation_knowledge_embedding RENAME COLUMN embedding_bytea TO embedding`,
		`ALTER TABLE observation_knowledge_embedding ALTER COLUMN embedding SET NOT NULL`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// UpsertKnowledgeEmbeddings replaces vectors in one batch. All vectors in a
// batch must share the model and dimension (validated by the caller).
func (s *Store) UpsertKnowledgeEmbeddings(ctx context.Context, model string, items map[string][]float32) error {
	batch := &pgx.Batch{}
	for id, vector := range items {
		batch.Queue(`INSERT INTO observation_knowledge_embedding (knowledge_id, model, dim, embedding, updated_at)
			VALUES ($1, $2, $3, $4, clock_timestamp())
			ON CONFLICT (knowledge_id, model) DO UPDATE SET dim = EXCLUDED.dim, embedding = EXCLUDED.embedding, updated_at = clock_timestamp()`,
			id, model, len(vector), encodeVector(vector))
	}
	if batch.Len() == 0 {
		return nil
	}
	br := s.pool.SendBatch(ctx, batch)
	defer br.Close()
	for range items {
		if _, err := br.Exec(); err != nil {
			return err
		}
	}
	return nil
}

// ListKnowledgeEmbeddings returns vectors stored for the model, keyed by
// knowledge id. When knowledgeIDs is non-empty the listing is filtered to
// those ids (AND knowledge_id = ANY($N)) — the hints path passes its
// project's projected visible knowledge, so one hints call no longer loads
// every project's vectors. The id list is chunked in
// knowledgeEmbeddingIDChunk-sized ANY(...) arrays: chunking keeps the query
// plan and array bind small for very large corpora while preserving exact
// semantics (the documented alternative — dropping the filter above the cap —
// would reintroduce the cross-project load this filter exists to prevent).
// An empty model = the installation's single embedding space: accept any
// stored model so UI consumers (related-knowledge lookups) work without
// knowing the operator's embedding choice.
const knowledgeEmbeddingIDChunk = 5000

// knowledgeEmbeddingSelect builds the WHERE clause and arguments for one
// chunk of the vector listing. Pure so the SQL/argument framing is testable
// without a database.
func knowledgeEmbeddingSelect(model string, knowledgeIDs []string) (string, []any) {
	const base = `SELECT knowledge_id, dim, embedding FROM observation_knowledge_embedding WHERE `
	hasModel := strings.TrimSpace(model) != ""
	switch {
	case hasModel && len(knowledgeIDs) > 0:
		return base + `model = $1 AND knowledge_id = ANY($2)`, []any{model, knowledgeIDs}
	case hasModel:
		return base + `model = $1`, []any{model}
	case len(knowledgeIDs) > 0:
		return base + `model <> '' AND knowledge_id = ANY($1)`, []any{knowledgeIDs}
	default:
		return base + `model <> ''`, nil
	}
}

func (s *Store) ListKnowledgeEmbeddings(ctx context.Context, model string, knowledgeIDs []string) (map[string][]float32, error) {
	out := map[string][]float32{}
	chunks := [][]string{nil} // empty filter = one unfiltered query (legacy shape)
	if len(knowledgeIDs) > 0 {
		chunks = knowledgeEmbeddingChunks(knowledgeIDs)
	}
	for _, chunk := range chunks {
		query, args := knowledgeEmbeddingSelect(model, chunk)
		rows, err := s.pool.Query(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		if err := scanKnowledgeEmbeddings(rows, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// knowledgeEmbeddingChunks splits an id filter into ANY(...) array binds of at
// most knowledgeEmbeddingIDChunk ids, so the cap degrades to chunked queries
// instead of dropping the filter. Pure; tested without a database.
func knowledgeEmbeddingChunks(knowledgeIDs []string) [][]string {
	chunks := make([][]string, 0, (len(knowledgeIDs)+knowledgeEmbeddingIDChunk-1)/knowledgeEmbeddingIDChunk)
	for start := 0; start < len(knowledgeIDs); start += knowledgeEmbeddingIDChunk {
		end := min(start+knowledgeEmbeddingIDChunk, len(knowledgeIDs))
		chunks = append(chunks, knowledgeIDs[start:end])
	}
	return chunks
}

func scanKnowledgeEmbeddings(rows pgx.Rows, out map[string][]float32) error {
	defer rows.Close()
	for rows.Next() {
		var id string
		var dim int
		var raw []byte
		if err := rows.Scan(&id, &dim, &raw); err != nil {
			return err
		}
		vector, ok := decodeStoredVector(raw, dim)
		if !ok {
			continue // corrupt row: skip rather than break matching
		}
		out[id] = vector
	}
	return rows.Err()
}

// KnowledgeProjects enumerates the projects that carry knowledge events —
// the semantic map walks them to join vectors with the projections.
func (s *Store) ListKnowledgeProjects(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT project_id FROM observation_events
		 WHERE type LIKE 'knowledge.%' AND project_id <> ''
		 ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	projects := []string{}
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			return nil, err
		}
		projects = append(projects, project)
	}
	return projects, rows.Err()
}

// KnowledgeEmbeddingGap is the observation.KnowledgeEmbeddingGap row: id
// plus proposition text.
// ListKnowledgeEmbeddingGaps returns knowledge items without a vector for the
// model, oldest first, capped. The proposition text rides along so the caller
// (the kernel, which owns the provider keys) can embed it directly.
func (s *Store) ListKnowledgeEmbeddingGaps(ctx context.Context, model string, limit int) ([]observation.KnowledgeEmbeddingGap, error) {
	if limit <= 0 {
		limit = 256
	}
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (e.data->>'knowledge_id')
			e.data->>'knowledge_id' AS knowledge_id,
			e.data->>'proposition'  AS text
		FROM observation_events e
		WHERE e.type IN ('knowledge.proposed', 'knowledge.corrected')
		  AND COALESCE(e.data->>'knowledge_id', '') <> ''
		  AND COALESCE(e.data->>'proposition', '') <> ''
		  AND NOT EXISTS (
			SELECT 1 FROM observation_knowledge_embedding emb
			WHERE emb.knowledge_id = e.data->>'knowledge_id' AND emb.model = $1)
		ORDER BY e.data->>'knowledge_id', e.occurred_at DESC
		LIMIT $2`, model, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	gaps := []observation.KnowledgeEmbeddingGap{}
	for rows.Next() {
		var gap observation.KnowledgeEmbeddingGap
		if err := rows.Scan(&gap.KnowledgeID, &gap.Text); err != nil {
			return nil, err
		}
		gaps = append(gaps, gap)
	}
	return gaps, rows.Err()
}
