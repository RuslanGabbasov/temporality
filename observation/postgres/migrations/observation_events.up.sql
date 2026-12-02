CREATE TABLE IF NOT EXISTS observation_events (
    source_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    schema TEXT NOT NULL CHECK (schema = 'temporality.event/1'),
    occurred_at TIMESTAMPTZ NOT NULL,
    received_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    integration TEXT NOT NULL,
    source_version TEXT NOT NULL DEFAULT '',
    project_id TEXT NOT NULL DEFAULT '',
    run_id TEXT NOT NULL DEFAULT '',
    task_id TEXT NOT NULL DEFAULT '',
    actor_id TEXT NOT NULL DEFAULT '',
    actor_type TEXT NOT NULL DEFAULT '',
    parent_event_id TEXT NOT NULL DEFAULT '',
    type TEXT NOT NULL,
    data JSONB NOT NULL DEFAULT '{}'::jsonb,
    evidence JSONB NOT NULL DEFAULT '[]'::jsonb,
    PRIMARY KEY (source_id, event_id)
);

-- observation_events_project_time_idx (project_id, occurred_at, received_at,
-- source_id, event_id) used to be created here; it was an exact duplicate of
-- observation_events_project_occurred_idx in observation_events_indexes.up.sql
-- (same five columns) and the production stand never scanned it once
-- (idx_scan = 0, 219 MB). It is dropped by
-- observation_events_dead_indexes.up.sql; a fresh install must not build it.
CREATE INDEX IF NOT EXISTS observation_events_run_time_idx
    ON observation_events (project_id, run_id, occurred_at, received_at, source_id, event_id);
CREATE INDEX IF NOT EXISTS observation_events_type_time_idx
    ON observation_events (type, occurred_at);
-- Shared-knowledge lookups (docs/knowledge-evolution.md §5): scope filters run
-- across all projects, and lifecycle queries follow data.knowledge_id.
CREATE INDEX IF NOT EXISTS observation_events_scope_kind_idx
    ON observation_events ((data->>'scope_kind'), occurred_at)
    WHERE data ? 'scope_kind';
CREATE INDEX IF NOT EXISTS observation_events_scope_unit_idx
    ON observation_events ((data->>'scope_id'), occurred_at)
    WHERE data ? 'scope_id';
CREATE INDEX IF NOT EXISTS observation_events_knowledge_id_idx
    ON observation_events ((data->>'knowledge_id'), occurred_at)
    WHERE data ? 'knowledge_id';

CREATE OR REPLACE FUNCTION reject_observation_event_mutation() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'Temporality observation event log is append-only';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS observation_events_append_only ON observation_events;
CREATE TRIGGER observation_events_append_only
BEFORE UPDATE OR DELETE ON observation_events
FOR EACH ROW EXECUTE FUNCTION reject_observation_event_mutation();

-- Semantic knowledge layer (docs/supervisor-model.md §6): one vector per
-- knowledge item per embeddings model. Vectors are stored as bytea in the
-- little-endian float32 layout the journal's Go codec writes (encodeVector in
-- observation/postgres/store.go): 4 bytes per component, no JSON parsing on
-- read. The dimension stays a column, not a type parameter, so one table
-- serves several embeddings models (dim is per row); cosine is computed
-- in-process during hint matching — per-project volumes are bounded, and at
-- the measured 15 K × 384 corpus a brute-force pass is milliseconds while
-- an ANN index would only approximate it. A pgvector column + HNSW index is
-- the scale-up path once the corpus outgrows that (docs/reports/
-- 2026-12-02-performance-audit.md §3.1). knowledge_id is global across
-- sources: one kernel owns the knowledge stream in practice.
-- Databases created before this column type carry JSONB here; the boot-time
-- migrateKnowledgeEmbeddingBytea converts them in place.
CREATE TABLE IF NOT EXISTS observation_knowledge_embedding (
    knowledge_id TEXT NOT NULL,
    model        TEXT NOT NULL,
    dim          INT  NOT NULL,
    embedding    BYTEA NOT NULL,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (knowledge_id, model)
);
