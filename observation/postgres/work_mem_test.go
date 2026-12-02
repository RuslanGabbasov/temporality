package postgres

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The knowledge projection replays ~96 K rows per recompute and the planner
// sorts them; at the server default work_mem (4 MB) that sort spilled ~100 MB
// to disk on the production stand. Open must raise work_mem for this pool's
// sessions only — and a URL `options` override must still win, so an operator
// can tune it without a code change. Skipped unless
// TEMPORALITY_TEST_DATABASE_URL points at a database.
func TestOpenSetsSessionWorkMem(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	sessionWorkMem := func(store *Store) string {
		t.Helper()
		var v string
		require.NoError(t, store.pool.QueryRow(ctx, `SHOW work_mem`).Scan(&v))
		return v
	}

	store, err := Open(ctx, dsn)
	require.NoError(t, err)
	require.Equal(t, journalWorkMem, sessionWorkMem(store))
	store.Close()

	// URL parameters are merged after the defaults, so an explicit value wins.
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	override, err := Open(ctx, dsn+sep+"options=-c%20work_mem%3D16MB")
	require.NoError(t, err)
	defer override.Close()
	require.Equal(t, "16MB", sessionWorkMem(override))
}
