-- Rollback of observation_events_dead_indexes.up.sql.
-- Restores the duplicate index the baseline used to build; it is redundant
-- with observation_events_project_occurred_idx — this rollback exists for
-- completeness, not because anyone should want it back.
CREATE INDEX IF NOT EXISTS observation_events_project_time_idx
    ON observation_events (project_id, occurred_at, received_at, source_id, event_id);
