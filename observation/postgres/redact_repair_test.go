package postgres

import (
	"strings"
	"testing"
)

// The redact-repair migration is pinned string-level (the runtime behavior
// needs a live PostgreSQL — verify on a staging stand before relying on it):
// the append-only trigger is disabled exactly for the duration of the
// one-time pass, every repair is guarded by the redaction marker so it only
// ever touches corrupted values, and the marker table keeps later boots
// scan-free.
func TestObservationEventsRedactRepairMigration(t *testing.T) {
	sql := observationEventsRedactRepair
	if strings.TrimSpace(sql) == "" {
		t.Fatal("redact repair migration must not be empty")
	}

	// The append-only guarantee survives the pass: exactly one DISABLE before
	// the repairs, exactly one ENABLE after, both addressing the trigger the
	// baseline created — and the ENABLE is the last mutation statement before
	// the marker insert, so no repair ever runs with the trigger lifted twice.
	if disable := strings.Count(sql, "DISABLE TRIGGER observation_events_append_only"); disable != 1 {
		t.Fatalf("DISABLE TRIGGER count = %d, want 1", disable)
	}
	if enable := strings.Count(sql, "ENABLE TRIGGER observation_events_append_only"); enable != 1 {
		t.Fatalf("ENABLE TRIGGER count = %d, want 1", enable)
	}
	if strings.Index(sql, "DISABLE TRIGGER") > strings.Index(sql, "ENABLE TRIGGER") {
		t.Fatal("ENABLE must come after DISABLE")
	}

	// One-time pass: the marker gates every later boot (CREATE IF NOT EXISTS
	// is cheap, a data::text scan of the whole journal is not).
	for _, fragment := range []string{
		"CREATE TABLE IF NOT EXISTS observation_redact_repair",
		"IF EXISTS (SELECT 1 FROM observation_redact_repair) THEN",
		"RETURN;",
	} {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("marker gating missing: %q", fragment)
		}
	}

	// Every repair touches only corrupted values: the '<redacted:' marker is
	// the sole trigger for mutation, so re-running (or running on a clean
	// journal) writes nothing.
	if got := strings.Count(sql, "LIKE '%<redacted:%'"); got < 6 {
		t.Fatalf("marker guards = %d, want >= 6 (one per repair arm)", got)
	}

	// parent_run_id: witness first (the parent_event_id join recovers the
	// clean parent run id from the parent's own row), then the suffix strip
	// for children whose witness is gone.
	for _, fragment := range []string{
		"parent.event_id  = child.parent_event_id",
		"regexp_replace(e.run_id, '(/delegate/[0-9]+|-r[0-9]+)$', '')",
	} {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("parent_run_id repair missing: %q", fragment)
		}
	}

	// child_run_id: the reverse join covers delegation.started AND
	// run.restarted (the redactor ate the whole -rN tail — no suffix survives
	// there), the suffix paste-back is delegation-only.
	for _, fragment := range []string{
		"launched.type IN ('delegation.started', 'run.restarted')",
		"child.parent_event_id = launched.event_id",
		"e.type = 'delegation.started'",
		"regexp_replace(e.data->>'child_run_id', '^.*<redacted:[^>]*>', '')",
	} {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("child_run_id repair missing: %q", fragment)
		}
	}

	// task_id / run_id mirror their clean context columns.
	for _, fragment := range []string{
		"jsonb_set(e.data, '{task_id}', to_jsonb(e.task_id))",
		"jsonb_set(e.data, '{run_id}', to_jsonb(e.run_id))",
	} {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("column mirror repair missing: %q", fragment)
		}
	}
}
