-- Rollback of observation_events_redact_repair.up.sql: drops the applied
-- marker only, so the repair pass would run again on the next boot. The
-- repaired values themselves stay — they are recovered from the journal's own
-- context columns and are authoritative; there is no meaningful way to
-- restore the corrupted strings, and no reason to want them back.
DROP TABLE IF EXISTS observation_redact_repair;
