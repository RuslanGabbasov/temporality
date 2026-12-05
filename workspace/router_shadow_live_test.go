package workspace

// Live-database coverage for the router shadow dashboard SQL
// (docs/conversational-runtime.md §23): the agreement aggregation and the
// disagreement listing run against the real migrated schema — FILTER
// aggregates and the NULL-pending bucket are exactly the shapes that unit
// fakes cannot see. Skipped unless TEMPORALITY_TEST_DATABASE_URL points at
// one.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRouterShadowAgreementStatsLive(t *testing.T) {
	store := turnLiveStore(t)
	ctx := context.Background()
	stamp := fmt.Sprintf("shadow-live-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = store.pool.Exec(ctx, `DELETE FROM conversation_router_shadow WHERE inbound_message_id LIKE $1`, stamp+"%")
	})

	// The scratch database is shared: assert DELTAS of the aggregates, never
	// absolute numbers.
	before, err := store.RouterShadowAgreementStats(ctx)
	require.NoError(t, err)

	seed := func(suffix, channel, execution string, served bool) string {
		id := stamp + suffix
		require.NoError(t, store.RecordRouterShadow(ctx, &RouterShadowRow{
			InboundMessageID: id, Channel: channel, ChatID: "!r:hs",
			TextExcerpt: "тест", RuntimeIntent: "question", RuntimeExecution: execution,
			RuntimeLevel: "assistant", RuntimeServed: served,
		}))
		return id
	}
	agree := seed("-agree", "matrix", "assistant", true)
	require.NoError(t, store.RecordRouterShadowVerdict(ctx, agree, "chatter", "agree"))
	disagreeMatrix := seed("-disagree-matrix", "matrix", "assistant", true)
	require.NoError(t, store.RecordRouterShadowVerdict(ctx, disagreeMatrix, "task", "disagree"))
	disagreeTelegram := seed("-disagree-telegram", "telegram", "assistant", true)
	require.NoError(t, store.RecordRouterShadowVerdict(ctx, disagreeTelegram, "task", "disagree"))
	incomparable := seed("-incomparable", "telegram", "direct", true)
	require.NoError(t, store.RecordRouterShadowVerdict(ctx, incomparable, "hologram", "incomparable"))
	seed("-pending", "matrix", "assistant", true) // runtime half only — the verdict never lands

	after, err := store.RouterShadowAgreementStats(ctx)
	require.NoError(t, err)
	require.Equal(t, before.Agree+1, after.Agree)
	require.Equal(t, before.Disagree+2, after.Disagree)
	require.Equal(t, before.Incomparable+1, after.Incomparable)
	require.Equal(t, before.Pending+1, after.Pending)
	require.Equal(t, before.Total+5, after.Total)
	require.NotNil(t, after.AgreementRate)
	require.GreaterOrEqual(t, *after.AgreementRate, 0.0)
	require.LessOrEqual(t, *after.AgreementRate, 1.0)

	channelStats := func(stats RouterShadowAgreementStats, channel string) RouterShadowChannelStats {
		for _, row := range stats.ByChannel {
			if row.Channel == channel {
				return row
			}
		}
		return RouterShadowChannelStats{Channel: channel}
	}
	beforeMatrix, afterMatrix := channelStats(before, "matrix"), channelStats(after, "matrix")
	require.Equal(t, beforeMatrix.Total+3, afterMatrix.Total, "matrix hosts the agree row, one disagreement and the pending row")
	require.Equal(t, beforeMatrix.Agree+1, afterMatrix.Agree)
	require.Equal(t, beforeMatrix.Disagree+1, afterMatrix.Disagree)
	require.Equal(t, beforeMatrix.Pending+1, afterMatrix.Pending)
	beforeTelegram, afterTelegram := channelStats(before, "telegram"), channelStats(after, "telegram")
	require.Equal(t, beforeTelegram.Total+2, afterTelegram.Total, "telegram hosts one disagreement and the incomparable row")
	require.Equal(t, beforeTelegram.Disagree+1, afterTelegram.Disagree)
	require.Equal(t, beforeTelegram.Pending, afterTelegram.Pending)

	executionDelta := func(stats RouterShadowAgreementStats, execution string) int64 {
		for _, row := range stats.Execution {
			if row.Execution == execution {
				return row.Served
			}
		}
		return 0
	}
	require.Equal(t, executionDelta(before, "assistant")+4, executionDelta(after, "assistant"))

	// The disagreements list carries the freshest disagreeing rows with both
	// halves readable.
	disagreements, err := store.ListRouterShadowDisagreements(ctx, 100)
	require.NoError(t, err)
	found := map[string]RouterShadowRow{}
	for _, row := range disagreements {
		if len(row.InboundMessageID) >= len(stamp) && row.InboundMessageID[:len(stamp)] == stamp {
			found[row.InboundMessageID] = row
		}
	}
	require.Len(t, found, 2)
	for _, id := range []string{disagreeMatrix, disagreeTelegram} {
		row, ok := found[id]
		require.True(t, ok, id)
		require.Equal(t, "task", row.LegacyClassification)
		require.Equal(t, "disagree", row.Agreement)
		require.Equal(t, "assistant", row.RuntimeExecution)
		require.NotNil(t, row.VerdictAt)
	}
}
