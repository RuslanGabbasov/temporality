package postgres

import (
	"strings"
	"testing"
)

// The sweep SQL is pinned verbatim: the batch-bounded delete is the one
// statement that runs with the append-only trigger lifted, so a refactor that
// quietly drops the ctid LIMIT, the occurred_at cutoff or the interval cast
// must fail here, not in production.
func TestRetentionSweepSQLPinned(t *testing.T) {
	const want = `DELETE FROM observation_events
	WHERE ctid IN (
		SELECT ctid FROM observation_events
		WHERE occurred_at <= now() - $1::interval
		LIMIT $2
	)`
	if retentionSweepSQL != want {
		t.Fatalf("retentionSweepSQL drifted:\n got: %s\nwant: %s", retentionSweepSQL, want)
	}
}

// SET/RESET must address exactly the GUC the trigger checks — a renamed GUC
// on one side only would either never lift the trigger or (worse) leave the
// escape hatch stuck open on pooled connections.
func TestRetentionGUCFraming(t *testing.T) {
	if retentionSweepGUC != "temporality.retention_sweep" {
		t.Fatalf("GUC = %q, want temporality.retention_sweep", retentionSweepGUC)
	}
	if retentionSweepSetSQL != `SET temporality.retention_sweep = 'on'` {
		t.Fatalf("set SQL = %q", retentionSweepSetSQL)
	}
	if retentionSweepResetSQL != `RESET temporality.retention_sweep` {
		t.Fatalf("reset SQL = %q", retentionSweepResetSQL)
	}
	if retentionSweepDefaultBatchSize != 5000 {
		t.Fatalf("default batch size = %d, want 5000", retentionSweepDefaultBatchSize)
	}
}

// The retention migration replaces the append-only trigger so DELETE passes
// only under the GUC while UPDATE stays banned in every case. These are
// string-level checks only: the runtime behavior (trigger actually fires, the
// GUC actually lifts DELETE, RESET actually clears the session) needs a live
// PostgreSQL — verify on a staging stand before relying on retention.
func TestObservationEventsRetentionMigration(t *testing.T) {
	sql := observationEventsRetention
	if strings.TrimSpace(sql) == "" {
		t.Fatal("retention migration must not be empty")
	}
	for _, fragment := range []string{
		"CREATE OR REPLACE FUNCTION reject_observation_event_mutation()",
		"current_setting('temporality.retention_sweep', true) = 'on'",
		"TG_OP = 'DELETE'",
		"RETURN OLD",
		"RAISE EXCEPTION 'Temporality observation event log is append-only'",
		"LANGUAGE plpgsql",
	} {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("retention migration must contain %q", fragment)
		}
	}
	// The escape hatch opens exactly one way: a single DELETE-guarded RETURN
	// OLD, no RETURN NEW (that would allow UPDATE), a single exception raise.
	if n := strings.Count(sql, "RETURN OLD"); n != 1 {
		t.Fatalf("RETURN OLD count = %d, want exactly 1 (the DELETE guard)", n)
	}
	if strings.Contains(sql, "RETURN NEW") {
		t.Fatal("UPDATE must stay rejected: RETURN NEW must not appear")
	}
	if n := strings.Count(sql, "RAISE EXCEPTION"); n != 1 {
		t.Fatalf("RAISE EXCEPTION count = %d, want exactly 1", n)
	}
}

// The migration files must be registered in the boot list in dependency order:
// baseline first (it creates the trigger function retention replaces), the
// redact-repair file after retention (it disables and re-enables the
// append-only trigger), and the dead-index file last — it drops a duplicate
// the indexes file must already have a twin for, and the baseline must never
// rebuild on a later boot.
func TestJournalMigrationsRegistered(t *testing.T) {
	if len(journalMigrations) != 7 {
		t.Fatalf("journalMigrations = %d files, want 7", len(journalMigrations))
	}
	if journalMigrations[0] != observationEventsSchema {
		t.Fatal("baseline schema must run first")
	}
	if journalMigrations[1] != observationEventsIndexes {
		t.Fatal("index migration must run second")
	}
	if journalMigrations[2] != observationEventsRetention {
		t.Fatal("retention migration must run third")
	}
	if journalMigrations[3] != observationEventsRedactRepair {
		t.Fatal("redact repair migration must run fourth")
	}
	if journalMigrations[4] != observationEventsRedactRepairKnowledge {
		t.Fatal("knowledge-id redact repair must run right after its parent pass: same incident, same trigger discipline")
	}
	if journalMigrations[5] != observationEventsDeadIndexes {
		t.Fatal("dead-index migration must run after redact repair: the twin it relies on is built by the indexes file")
	}
	if journalMigrations[6] != observationEventBlobsSchema {
		t.Fatal("blob-store migration (payload offload, §8.1/§8.3) must run last: it is independent of the trigger chain")
	}
	if !strings.Contains(observationEventsSchema, "CREATE TRIGGER observation_events_append_only") {
		t.Fatal("baseline must create the trigger the retention migration replaces")
	}
}

// Step 8 of the perf audit (§9.7): observation_events_project_time_idx was an
// exact duplicate of observation_events_project_occurred_idx with zero scans
// on the production stand. The contract has three legs, and breaking any one
// of them silently undoes the saving: the baseline must not build it (it
// re-runs on every boot and would resurrect the 219 MB index), the indexes
// file must still build the twin the projection scans, and the dead-index
// file must drop it with a plain DROP (CONCURRENTLY is illegal inside the
// implicit transaction the runner uses).
func TestDeadDuplicateIndexDroppedNotRebuilt(t *testing.T) {
	const dead = "observation_events_project_time_idx"
	if strings.Contains(observationEventsSchema, "CREATE INDEX IF NOT EXISTS "+dead) {
		t.Fatalf("baseline must not build %s: it re-runs on every boot and would resurrect the dropped duplicate", dead)
	}
	if !strings.Contains(observationEventsIndexes, "CREATE INDEX IF NOT EXISTS observation_events_project_occurred_idx") {
		t.Fatal("the twin the dead duplicate is dropped in favour of must exist")
	}
	if !strings.Contains(observationEventsDeadIndexes, "DROP INDEX IF EXISTS "+dead) {
		t.Fatalf("dead-index migration must drop %s", dead)
	}
	// Statements only: the file's comments are allowed to explain why
	// CONCURRENTLY is not used.
	for _, line := range strings.Split(observationEventsDeadIndexes, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		if strings.Contains(line, "CONCURRENTLY") {
			t.Fatalf("DROP INDEX CONCURRENTLY cannot run inside the migration's implicit transaction: %q", line)
		}
	}
	// Only the measured duplicate: an index that merely showed 0 scans on a
	// stand without its data is not dead, and must not be listed here.
	for _, keep := range []string{"knowledge_id_idx", "scope_kind_idx", "scope_unit_idx", "project_occurred_idx", "run_time_idx"} {
		if strings.Contains(observationEventsDeadIndexes, "DROP INDEX IF EXISTS observation_events_"+keep) {
			t.Fatalf("%s must not be dropped: no EXPLAIN evidence it is dead", keep)
		}
	}
}
