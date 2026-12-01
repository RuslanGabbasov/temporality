-- One-time repair of the 2026-12-01 ingest-corruption incident. The secret
-- redactor (observation/redact.go) matched its openai pattern INSIDE ordinary
-- run ids — the "sk-" of "matrix-task-<hex>-run…" — and rewrote the structured
-- linkage fields of already-ingested events: data.parent_run_id on run.started,
-- data.child_run_id on delegation.started / run.restarted, data.task_id /
-- data.run_id wherever they mirrored a context value. The redactor is fixed at
-- the source; this pass heals what it already mangled. The context columns
-- (run_id, task_id, parent_event_id) were never redacted, so every clean value
-- is recovered from the journal itself — no external state:
--
--   parent_run_id  ← the witness event context.parent_event_id points at (its
--                    run_id column IS the parent run), falling back to the
--                    child's own run id suffix (…/delegate/NN, …-rN);
--   child_run_id   ← the reverse join: the child's run.started points its
--                    parent_event_id at the delegation/restart event that
--                    launched it, falling back to the surviving /delegate/NN
--                    suffix for delegations;
--   task_id/run_id ← the homonymous columns.
--
-- The append-only trigger is disabled for the duration of this one
-- transaction — the same guarantee the retention sweep keeps (DELETE under a
-- session GUC) without widening it: UPDATE stays banned everywhere else. A
-- failure rolls the whole pass back, trigger included. The marker table makes
-- later boots scan-free: this SQL re-runs on every boot by design, and a
-- WHERE data::text LIKE '%<redacted:%' guard would cost a full-table scan
-- forever; the marker turns pass #2 into a metadata check.
CREATE TABLE IF NOT EXISTS observation_redact_repair (
    applied_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

DO $redact_repair$
BEGIN
    IF EXISTS (SELECT 1 FROM observation_redact_repair) THEN
        RETURN;
    END IF;

    ALTER TABLE observation_events DISABLE TRIGGER observation_events_append_only;

    -- parent_run_id: witness join. The child's context.parent_event_id names
    -- the parent's own event (delegation.started / run.restarted) — that row's
    -- run_id column is the clean parent run id.
    UPDATE observation_events child
    SET    data = jsonb_set(child.data, '{parent_run_id}', to_jsonb(parent.run_id))
    FROM   observation_events parent
    WHERE  child.data->>'parent_run_id' LIKE '%<redacted:%'
      AND  child.parent_event_id <> ''
      AND  parent.source_id = child.source_id
      AND  parent.event_id  = child.parent_event_id
      AND  parent.run_id <> ''
      AND  parent.run_id NOT LIKE '%<redacted:%';

    -- parent_run_id fallback for children whose witness is gone: delegation
    -- and continuation run ids embed their parent (…/delegate/NN, …-rN) —
    -- strip the suffix. Runs the kernel started with a fresh id (follow-ups)
    -- have no suffix and stay as they are; nothing is invented.
    UPDATE observation_events e
    SET    data = jsonb_set(e.data, '{parent_run_id}',
               to_jsonb(regexp_replace(e.run_id, '(/delegate/[0-9]+|-r[0-9]+)$', '')))
    WHERE  e.data->>'parent_run_id' LIKE '%<redacted:%'
      AND  e.run_id <> ''
      AND  e.run_id NOT LIKE '%<redacted:%'
      AND  e.run_id ~ '(/delegate/[0-9]+|-r[0-9]+)$'
      AND  regexp_replace(e.run_id, '(/delegate/[0-9]+|-r[0-9]+)$', '') <> '';

    -- child_run_id: reverse join — the launched child's run.started carries
    -- this event's id in its parent_event_id, and its run_id column IS the
    -- clean child id. Covers delegation.started and run.restarted: the
    -- redactor ate the whole -rN tail (no slash to stop it), so restart ids
    -- have no surviving suffix to paste back.
    UPDATE observation_events launched
    SET    data = jsonb_set(launched.data, '{child_run_id}', to_jsonb(child.run_id))
    FROM   observation_events child
    WHERE  launched.type IN ('delegation.started', 'run.restarted')
      AND  launched.data->>'child_run_id' LIKE '%<redacted:%'
      AND  child.source_id = launched.source_id
      AND  child.parent_event_id = launched.event_id
      AND  child.run_id <> ''
      AND  child.run_id NOT LIKE '%<redacted:%';

    -- child_run_id fallback for delegations whose child row is gone: the
    -- /delegate/NN suffix survives the redaction (the slash ends the eaten
    -- span) — paste it back onto the parent run id this row carries.
    UPDATE observation_events e
    SET    data = jsonb_set(e.data, '{child_run_id}',
               to_jsonb(e.run_id || regexp_replace(e.data->>'child_run_id', '^.*<redacted:[^>]*>', '')))
    WHERE  e.type = 'delegation.started'
      AND  e.data->>'child_run_id' LIKE '%<redacted:%'
      AND  e.run_id <> ''
      AND  e.run_id NOT LIKE '%<redacted:%'
      AND  e.data->>'child_run_id' ~ '<redacted:[^>]*/delegate/[0-9]+$';

    -- task_id / run_id: the data copies mirror context values the columns
    -- already hold clean.
    UPDATE observation_events e
    SET    data = jsonb_set(e.data, '{task_id}', to_jsonb(e.task_id))
    WHERE  e.data ? 'task_id'
      AND  e.data->>'task_id' LIKE '%<redacted:%'
      AND  e.task_id <> ''
      AND  e.task_id NOT LIKE '%<redacted:%';

    UPDATE observation_events e
    SET    data = jsonb_set(e.data, '{run_id}', to_jsonb(e.run_id))
    WHERE  e.data ? 'run_id'
      AND  e.data->>'run_id' LIKE '%<redacted:%'
      AND  e.run_id <> ''
      AND  e.run_id NOT LIKE '%<redacted:%';

    ALTER TABLE observation_events ENABLE TRIGGER observation_events_append_only;

    INSERT INTO observation_redact_repair DEFAULT VALUES;
END
$redact_repair$;
