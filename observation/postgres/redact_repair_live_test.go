package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// Live-database validation of the redact-repair migration: corrupted fixture
// rows (the 2026-12-01 incident shapes) go in, the boot migration chain runs,
// the recovered linkage values come out — and the append-only guarantee holds
// after the pass (UPDATE rejected again, second boot a no-op). Skipped unless
// TEMPORALITY_TEST_DATABASE_URL points at one (same contract as
// workspace/agentevolution_live_test.go).
func TestRedactRepairMigrationLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	store, err := Open(ctx, dsn)
	require.NoError(t, err)
	defer store.Close()
	require.NoError(t, store.Migrate(ctx))

	// A private schema per run would be cleaner, but the migration files
	// hardcode the table — so drop both tables and rebuild through the boot
	// chain (the container is disposable; on a shared database this test
	// must not run at all).
	_, err = store.pool.Exec(ctx, `DROP TABLE observation_events CASCADE`)
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, `DROP TABLE IF EXISTS observation_redact_repair`)
	require.NoError(t, err)

	// Boot one: the schema (and an empty repair pass, which inserts its
	// marker) — the marker goes again, so boot two below runs the repairs
	// against the corrupted fixtures.
	require.NoError(t, store.Migrate(ctx))
	_, err = store.pool.Exec(ctx, `DROP TABLE observation_redact_repair`)
	require.NoError(t, err)

	insert := func(eventID, eventType, runID, taskID, parentEventID, data string) {
		_, err := store.pool.Exec(ctx, `
			INSERT INTO observation_events
				(source_id, event_id, schema, occurred_at, integration, project_id,
				 run_id, task_id, actor_id, actor_type, parent_event_id, type, data)
			VALUES ('kernel', $1, 'temporality.event/1', now(), 'agent-kernel', 'omni',
				 $2, $3, 'user-1', 'agent', $4, $5, $6::jsonb)`,
			eventID, runID, taskID, parentEventID, eventType, data)
		require.NoError(t, err)
	}

	const corrupted = "matrix-ta<redacted:openai_key>"
	const parentRun = "matrix-task-299fead2b3ffffedc2922413f0df242c-run-r1"
	const delegate1 = parentRun + "/delegate/01"
	const delegate2 = parentRun + "/delegate/02"

	// The root's own started event (clean — what the redactor never touched).
	insert("hex/event/000001", "run.started", parentRun, "matrix-task-299fead2b3ffffedc2922413f0df242c", "", `{"role":"lead"}`)
	// The delegation event the first child's parent_event_id points at.
	insert("hex/event/000002", "delegation.started", parentRun, "matrix-task-299fead2b3ffffedc2922413f0df242c", "",
		fmt.Sprintf(`{"operation_id":"op1","child_run_id":"%s","prompt":"token sk-abcdefghijklmnopqrstuvwx kept redacted","max_turns":30}`, corrupted+"/delegate/01"))
	// Child one: corrupted parent_run_id, witness recoverable.
	insert("hex/event/000003", "run.started", delegate1, "matrix-task-299fead2b3ffffedc2922413f0df242c", "hex/event/000002",
		fmt.Sprintf(`{"role":"agent","task_id":"%s","parent_run_id":"%s"}`, corrupted, corrupted))
	// A restart: child two's parent_event_id points at the run.restarted
	// event, whose child_run_id lost its whole -r2 tail to the redactor.
	insert("hex/event/000004", "run.restarted", delegate1, "matrix-task-299fead2b3ffffedc2922413f0df242c", "",
		fmt.Sprintf(`{"attempt":2,"child_run_id":"%s"}`, corrupted+"-r2"))
	insert("hex/event/000005", "run.started", delegate1+"-r2", "matrix-task-299fead2b3ffffedc2922413f0df242c", "hex/event/000004",
		fmt.Sprintf(`{"role":"agent","parent_run_id":"%s"}`, corrupted))
	// A second delegation child whose witness row is missing (retention):
	// the /delegate/02 suffix survives in the corrupted value and the parent
	// run id comes from the child's own run id.
	insert("hex/event/000006", "run.started", delegate2, "matrix-task-299fead2b3ffffedc2922413f0df242c", "",
		fmt.Sprintf(`{"role":"agent","parent_run_id":"%s"}`, corrupted))
	// Clean rows must not move: a legit secret redaction in free text, and a
	// clean root event.
	insert("hex/event/000007", "journal.appended", parentRun, "matrix-task-299fead2b3ffffedc2922413f0df242c", "",
		`{"text":"provider key <redacted:openai_key> in the transcript"}`)

	require.NoError(t, store.Migrate(ctx)) // the repair pass runs here

	dataOf := func(eventID string) map[string]any {
		row := store.pool.QueryRow(ctx, `SELECT data FROM observation_events WHERE event_id = $1`, eventID)
		var raw []byte
		require.NoError(t, row.Scan(&raw))
		var data map[string]any
		require.NoError(t, json.Unmarshal(raw, &data))
		return data
	}

	// Witness join: the first child's parent came from event 000002's column.
	require.Equal(t, parentRun, dataOf("hex/event/000003")["parent_run_id"])
	// The corruption also ate the whole task_id — the column mirror restores it.
	require.Equal(t, "matrix-task-299fead2b3ffffedc2922413f0df242c", dataOf("hex/event/000003")["task_id"])
	// Suffix fallback: child two never had a witness, its run id embeds the
	// parent — stripping /delegate/02 yields the root run.
	require.Equal(t, parentRun, dataOf("hex/event/000006")["parent_run_id"])
	// Reverse join: delegation.started gets the launched child's clean id…
	require.Equal(t, delegate1, dataOf("hex/event/000002")["child_run_id"])
	// …and run.restarted the same way — no surviving suffix needed.
	require.Equal(t, delegate1+"-r2", dataOf("hex/event/000004")["child_run_id"])
	// The continuation child itself rides the witness join too.
	require.Equal(t, delegate1, dataOf("hex/event/000005")["parent_run_id"])
	// Legitimate secret redaction in free text is none of the repair's business.
	require.Contains(t, dataOf("hex/event/000007")["text"], "<redacted:openai_key>")

	// Second boot: the marker makes the pass a no-op — a clean journal stays
	// byte-identical (nothing left matches the guards anyway, but the marker
	// is what keeps the later boots scan-free).
	require.NoError(t, store.Migrate(ctx))
	require.Equal(t, parentRun, dataOf("hex/event/000003")["parent_run_id"])

	// The append-only guarantee is back: UPDATE must be rejected again.
	_, err = store.pool.Exec(ctx, `UPDATE observation_events SET actor_id = 'x' WHERE event_id = 'hex/event/000001'`)
	require.Error(t, err)
	require.Contains(t, err.Error(), "append-only")

	// DELETE outside the retention GUC stays banned too.
	_, err = store.pool.Exec(ctx, `DELETE FROM observation_events WHERE event_id = 'hex/event/000001'`)
	require.Error(t, err)
	require.Contains(t, err.Error(), "append-only")
}
