-- One-time repair of knowledge ids mangled by the same 2026-12-01
-- redaction incident as observation_events_redact_repair.up.sql. The openai
-- pattern ate the "sk-<hex…>" span INSIDE ids of the kernel's minted form
-- "<proposing run id>/knowledge/NN" (kernel/agent/workflow.go) and left
-- "matrix-ta<redacted:openai_key>/knowledge/NN". The rewrite was many-to-one:
-- ids of DIFFERENT runs collapsed into one, and the knowledge projection saw
-- the survivor "proposed twice with different propositions" — every human
-- verdict button answered 422.
--
-- The recovery is exact and uses nothing external: the minted id is the
-- event's own run_id (never redacted — context columns were untouched) plus
-- the "/knowledge/NN" tail that survives the rewrite (the slash ends the
-- eaten span; for delegate runs the tail is still just "/knowledge/NN",
-- the /delegate/NN prefix lives inside run_id itself). Guards refuse to
-- invent: a non-empty surviving prefix must be a prefix of run_id, run_id
-- itself must be clean, and only knowledge.proposed rows are touched —
-- references from other events (hint telemetry, verdicts, relations) name
-- the PROPOSING run and cannot be tied to one here, so they stay as they
-- are; the lenient projection already tolerates the orphaned references,
-- and a wrong guess would attach a human verdict to the wrong item.
--
-- Discipline is the original pass's: the append-only trigger is disabled for
-- one transaction (failure rolls both back), and a marker table turns later
-- boots into a metadata check instead of a full-table scan forever.
CREATE TABLE IF NOT EXISTS observation_redact_repair_knowledge (
    applied_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

DO $redact_repair_knowledge$
BEGIN
    IF EXISTS (SELECT 1 FROM observation_redact_repair_knowledge) THEN
        RETURN;
    END IF;

    ALTER TABLE observation_events DISABLE TRIGGER observation_events_append_only;

    -- knowledge.proposed: <run_id>/knowledge/NN — reconstruct from the clean
    -- run_id column and the surviving tail. The prefix guard (a non-empty
    -- surviving prefix must lead run_id) keeps other id schemes out.
    UPDATE observation_events e
    SET    data = jsonb_set(e.data, '{knowledge_id}',
               to_jsonb(e.run_id || substring(e.data->>'knowledge_id' from '/knowledge/[0-9]+$')))
    WHERE  e.type = 'knowledge.proposed'
      AND  e.data->>'knowledge_id' LIKE '%<redacted:%'
      AND  e.data->>'knowledge_id' ~ '/knowledge/[0-9]+$'
      AND  e.run_id <> ''
      AND  e.run_id NOT LIKE '%<redacted:%'
      AND  regexp_replace(e.data->>'knowledge_id', '<redacted:.*$', '') <> ''
      AND  e.run_id LIKE regexp_replace(e.data->>'knowledge_id', '<redacted:.*$', '') || '%';

    ALTER TABLE observation_events ENABLE TRIGGER observation_events_append_only;

    INSERT INTO observation_redact_repair_knowledge DEFAULT VALUES;
END
$redact_repair_knowledge$;
