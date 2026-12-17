-- Retention of delivered outbox rows (docs/uee-execution-control-fixes.md
-- §8.3). The outbox is a delivery buffer, not an archive: event facts live in
-- the journal (observation_events), so delivered rows past their retention
-- term are swept by kernel/outbox.Store.SweepDelivered. Undelivered rows are
-- never swept — they remain a delivery obligation.
--
-- The index below lets the sweep pick its bounded batch (delivered_at <=
-- cutoff LIMIT n) from the index instead of scanning the table. Idempotent;
-- the same statement runs from Store.EnsureRetentionSchema, so installations
-- that apply migrations by file and installations that only wire the sweep
-- both converge on the same schema.
CREATE INDEX IF NOT EXISTS kernel_event_outbox_delivered_idx
    ON kernel_event_outbox (delivered_at)
    WHERE delivered_at IS NOT NULL;
