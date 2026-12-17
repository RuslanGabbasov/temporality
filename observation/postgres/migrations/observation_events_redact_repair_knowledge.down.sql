-- Rollback of observation_events_redact_repair_knowledge.up.sql: drops the
-- applied marker only, so the repair pass would run again on the next boot.
-- The recovered knowledge ids stay — they are reconstructed from the
-- journal's own run_id column and are authoritative.
DROP TABLE IF EXISTS observation_redact_repair_knowledge;
