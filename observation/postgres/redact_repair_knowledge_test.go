package postgres

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The knowledge-id repair pass is pinned string-level like its parent
// (redact_repair_test.go): the append-only trigger is disabled exactly for the
// duration of the one-time pass, mutation only ever touches corrupted
// knowledge.proposed rows, and the reconstruction refuses to invent — it
// combines the clean run_id column with the surviving "/knowledge/NN" tail.
func TestObservationEventsRedactRepairKnowledgeMigration(t *testing.T) {
	sql := observationEventsRedactRepairKnowledge
	if strings.TrimSpace(sql) == "" {
		t.Fatal("knowledge redact repair migration must not be empty")
	}

	// Append-only discipline: one DISABLE, one ENABLE after it, ENABLE being
	// the last mutation before the marker insert.
	if disable := strings.Count(sql, "DISABLE TRIGGER observation_events_append_only"); disable != 1 {
		t.Fatalf("DISABLE TRIGGER count = %d, want 1", disable)
	}
	if enable := strings.Count(sql, "ENABLE TRIGGER observation_events_append_only"); enable != 1 {
		t.Fatalf("ENABLE TRIGGER count = %d, want 1", enable)
	}
	if strings.Index(sql, "DISABLE TRIGGER") > strings.Index(sql, "ENABLE TRIGGER") {
		t.Fatal("ENABLE must come after DISABLE")
	}

	// One-time pass gated by its own marker (the parent pass already claimed
	// its table; a shared marker would short-circuit before this repair).
	for _, fragment := range []string{
		"CREATE TABLE IF NOT EXISTS observation_redact_repair_knowledge",
		"IF EXISTS (SELECT 1 FROM observation_redact_repair_knowledge) THEN",
		"RETURN;",
	} {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("marker gating missing: %q", fragment)
		}
	}

	// Exactly one repair arm, and it only ever touches proposals: references
	// from other events cannot be tied to a proposing run here, and a wrong
	// guess would attach a human verdict to the wrong knowledge item.
	if got := strings.Count(sql, "UPDATE observation_events"); got != 1 {
		t.Fatalf("UPDATE count = %d, want 1", got)
	}
	for _, fragment := range []string{
		"e.type = 'knowledge.proposed'",
		"LIKE '%<redacted:%'",
	} {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("scope guard missing: %q", fragment)
		}
	}

	// Exact reconstruction (kernel mints "<run id>/knowledge/NN") plus the
	// two refusal-to-invent guards: a non-empty surviving prefix must lead
	// run_id, and run_id itself must be clean.
	for _, fragment := range []string{
		"substring(e.data->>'knowledge_id' from '/knowledge/[0-9]+$')",
		"e.run_id || substring(e.data->>'knowledge_id' from '/knowledge/[0-9]+$')",
		"regexp_replace(e.data->>'knowledge_id', '<redacted:.*$', '') <> ''",
		"e.run_id LIKE regexp_replace(e.data->>'knowledge_id', '<redacted:.*$', '') || '%'",
		"e.run_id NOT LIKE '%<redacted:%'",
	} {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("reconstruction guard missing: %q", fragment)
		}
	}
}

// Live validation against a disposable PostgreSQL (same contract as
// TestRedactRepairMigrationLive): two different runs whose knowledge ids
// collapsed into one corrupted id come out distinct again, references stay
// untouched (never invented), and the append-only trigger holds after the
// pass. Skipped unless TEMPORALITY_TEST_DATABASE_URL is set.
func TestRedactRepairKnowledgeMigrationLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	store, err := Open(ctx, dsn)
	require.NoError(t, err)
	defer store.Close()
	require.NoError(t, store.Migrate(ctx))

	// Rebuild the journal table through the boot chain (disposable database
	// only — the migration files hardcode the table name).
	_, err = store.pool.Exec(ctx, `DROP TABLE observation_events CASCADE`)
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, `DROP TABLE IF EXISTS observation_redact_repair`)
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, `DROP TABLE IF EXISTS observation_redact_repair_knowledge`)
	require.NoError(t, err)

	// Boot one: the schema (and empty repair passes) write their markers.
	require.NoError(t, store.Migrate(ctx))
	_, err = store.pool.Exec(ctx, `DROP TABLE observation_redact_repair`)
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, `DROP TABLE observation_redact_repair_knowledge`)
	require.NoError(t, err)

	insert := func(eventID, eventType, runID, data string) {
		_, err := store.pool.Exec(ctx, `
			INSERT INTO observation_events
				(source_id, event_id, schema, occurred_at, integration, project_id,
				 run_id, task_id, actor_id, actor_type, parent_event_id, type, data)
			VALUES ('kernel', $1, 'temporality.event/1', now(), 'agent-kernel', 'omni',
				 $2, 'task-1', 'user-1', 'agent', '', $3, $4::jsonb)`,
			eventID, runID, eventType, data)
		require.NoError(t, err)
	}

	// The 2026-12-01 incident shape: the openai pattern ate "sk-<hex…>" from
	// "<run id>/knowledge/NN", collapsing ids of different runs into one.
	const corrupted = "matrix-ta<redacted:openai_key>"
	runA := "matrix-task-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-run-r1"
	runB := "matrix-task-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-run-r1/delegate/01"
	insert("hex/knowledge/0001", "knowledge.proposed", runA,
		`{"knowledge_id":"`+corrupted+`/knowledge/348","proposition":"the gatekeeper reads .token-file"}`)
	insert("hex/knowledge/0002", "knowledge.proposed", runB,
		`{"knowledge_id":"`+corrupted+`/knowledge/348","proposition":"the gatekeeper reads the vault"}`)
	// A reference cannot be tied to a proposing run here — it stays as is
	// (the lenient projection tolerates the orphan; inventing is worse).
	insert("hex/hint/0003", "hint.offered", runA,
		`{"hint_id":"h1","knowledge_id":"`+corrupted+`/knowledge/348"}`)
	// An already-clean id writes nothing.
	insert("hex/knowledge/0004", "knowledge.proposed", runA,
		`{"knowledge_id":"`+runA+`/knowledge/007","proposition":"untouched"}`)

	require.NoError(t, store.Migrate(ctx))

	dataOf := func(eventID string) map[string]any {
		row := store.pool.QueryRow(ctx, `SELECT data FROM observation_events WHERE event_id = $1`, eventID)
		var raw []byte
		require.NoError(t, row.Scan(&raw))
		out := map[string]any{}
		require.NoError(t, json.Unmarshal(raw, &out))
		return out
	}
	// The collision is gone: each proposal is restored to its own run's id —
	// exact reconstruction, including the /delegate/01 run id.
	require.Equal(t, runA+"/knowledge/348", dataOf("hex/knowledge/0001")["knowledge_id"])
	require.Equal(t, runB+"/knowledge/348", dataOf("hex/knowledge/0002")["knowledge_id"])
	require.Equal(t, corrupted+"/knowledge/348", dataOf("hex/hint/0003")["knowledge_id"])
	require.Equal(t, runA+"/knowledge/007", dataOf("hex/knowledge/0004")["knowledge_id"])

	// Second boot: the marker makes the pass a no-op — a clean journal stays
	// clean and the values do not drift.
	require.NoError(t, store.Migrate(ctx))
	require.Equal(t, runA+"/knowledge/348", dataOf("hex/knowledge/0001")["knowledge_id"])

	// The append-only guarantee is back: UPDATE rejected outside the pass.
	_, err = store.pool.Exec(ctx, `UPDATE observation_events SET data = '{}'::jsonb`)
	require.Error(t, err)
}
