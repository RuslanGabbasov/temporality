package workspace

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// ListAllProjects sits under the auth gate and is polled from every open tab;
// the `SELECT DISTINCT project_id` behind it is the single most expensive query
// on the production stand (469 ms, 83% of DB time at 88k calls/month). The
// cache must answer from memory inside the TTL without touching the pool — a
// nil pool here makes any query attempt panic, which is the tripwire.
func TestJournalProjectIDsServedFromCacheInsideTTL(t *testing.T) {
	s := &Store{
		journalProjects:      []string{"omni", "rd"},
		journalProjectsAt:    time.Now(),
		journalProjectsValid: true,
	}
	for i := 0; i < 3; i++ {
		ids, err := s.journalProjectIDs(context.Background())
		require.NoError(t, err)
		require.Equal(t, []string{"omni", "rd"}, ids)
	}
}

// Live round-trip: the refresh really hits the database once the TTL elapses,
// and a freshly ingested project shows up on the next read past the TTL.
// Skipped unless TEMPORALITY_TEST_DATABASE_URL points at a migrated database.
func TestJournalProjectIDsRefreshAfterTTL(t *testing.T) {
	dsn := testDatabaseURL(t)
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	require.NoError(t, err)
	defer store.Close()

	ctx := context.Background()
	project := "journal-cache-" + time.Now().Format("150405.000000000")
	_, err = store.pool.Exec(ctx,
		`INSERT INTO observation_events (source_id,event_id,schema,occurred_at,received_at,integration,source_version,project_id,type,data)
		 VALUES ('cache-test',$1,'temporality.event/1',now(),now(),'test','1',$2,'run.started','{}'::jsonb)
		 ON CONFLICT DO NOTHING`, project, project)
	require.NoError(t, err)

	first, err := store.journalProjectIDs(ctx)
	require.NoError(t, err)
	require.Contains(t, first, project)

	// Inside the TTL the cached slice is returned as-is.
	again, err := store.journalProjectIDs(ctx)
	require.NoError(t, err)
	require.Equal(t, first, again)

	// Past the TTL the refresh runs again and still sees the project.
	store.journalProjectsMu.Lock()
	store.journalProjectsAt = time.Now().Add(-journalProjectsTTL - time.Second)
	store.journalProjectsMu.Unlock()
	refreshed, err := store.journalProjectIDs(ctx)
	require.NoError(t, err)
	require.Contains(t, refreshed, project)

	// observation_events is append-only (trigger rejects DELETE); the only
	// legal way out is the retention sweeper's session GUC on the ONE
	// connection that runs the DELETE, reset before it goes back to the pool
	// so the escape hatch never leaks to another caller.
	conn, err := store.pool.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	_, err = conn.Exec(ctx, `SET temporality.retention_sweep = 'on'`)
	require.NoError(t, err)
	defer conn.Exec(ctx, `RESET temporality.retention_sweep`) //nolint:errcheck // best effort; the session ends anyway
	_, err = conn.Exec(ctx, `DELETE FROM observation_events WHERE source_id='cache-test' AND project_id=$1`, project)
	require.NoError(t, err)
}

func testDatabaseURL(t *testing.T) string {
	t.Helper()
	return os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
}
