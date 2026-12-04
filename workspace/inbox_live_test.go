package workspace

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Live shape check of the unified feed SQL against a real schema: the union
// must scan on both arms and return rows ordered newest first. Skips without
// TEMPORALITY_TEST_DATABASE_URL, same as the other live suites.
func TestUnifiedInboxLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := Open(ctx, dsn)
	require.NoError(t, err)
	defer store.Close()

	rows, err := store.ListUnifiedInbox(ctx, "", "", 20)
	require.NoError(t, err)
	for i := 1; i < len(rows); i++ {
		require.False(t, rows[i-1].CreatedAt.Before(rows[i].CreatedAt),
			"feed must be newest first: row %d (%s) older than row %d (%s)", i-1, rows[i-1].ID, i, rows[i].ID)
	}
	// Channel counts must cover the same channels the feed itself returns.
	counts, err := store.InboxChannelCounts(ctx)
	require.NoError(t, err)
	for _, row := range rows {
		require.Greater(t, counts[row.Channel], 0, "channel %s must be counted", row.Channel)
	}
	t.Logf("unified inbox live: %d rows, channels %v", len(rows), counts)
}
