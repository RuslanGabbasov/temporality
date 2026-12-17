-- Content-addressed payload blob store (docs/uee-execution-control-fixes.md
-- §8.1, §8.3): large stdout/stderr/diff bodies live HERE, never inside the
-- main event record. observation_events stays append-only facts; its data
-- column carries a controlled reference (payload_ref) instead of the body.
-- Eviction tombstones the body (content NULL, evicted_at set) and readers
-- render an honest payload_evicted marker — the event fact itself is never
-- deleted by payload cleanup. ref is the sha256 of the plain bytes, so
-- identical diffs/outputs are stored once (diff dedup, §8.3).
CREATE TABLE IF NOT EXISTS observation_event_blobs (
    ref TEXT PRIMARY KEY,
    category TEXT NOT NULL DEFAULT 'terminal_output',
    encoding TEXT NOT NULL DEFAULT 'identity',
    content BYTEA,
    plain_bytes BIGINT NOT NULL DEFAULT 0,
    stored_bytes BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    last_used_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    evicted_at TIMESTAMPTZ
);

-- Retention/quota scans walk alive blobs oldest-first; orphan GC and quota
-- eviction select on last_used_at.
CREATE INDEX IF NOT EXISTS observation_event_blobs_alive_idx
    ON observation_event_blobs (last_used_at)
    WHERE evicted_at IS NULL;
CREATE INDEX IF NOT EXISTS observation_event_blobs_category_idx
    ON observation_event_blobs (category, last_used_at)
    WHERE evicted_at IS NULL;

-- Which events reference which bodies: precise orphan GC and project purge
-- without scanning event payloads (data is JSONB — a ref scan would be a seq
-- scan of the journal).
CREATE TABLE IF NOT EXISTS observation_event_blob_refs (
    ref TEXT NOT NULL,
    source_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (ref, source_id, event_id)
);
CREATE INDEX IF NOT EXISTS observation_event_blob_refs_event_idx
    ON observation_event_blob_refs (source_id, event_id);
