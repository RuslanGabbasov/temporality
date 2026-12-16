package workspace

// Тесты Watch (docs/execution-control-plane.md §3.9, §13.1–13.2): области
// действия, настройки подписки и нормализация значений по умолчанию. SQL-слой
// CRUD живёт ниже в live-ветке и пропускается без TEMPORALITY_TEST_DATABASE_URL.

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func execWatchTestWatch() Watch {
	return Watch{
		ID: "watch-1", OwnerID: "alice", Name: "staging operations",
		ScopeType: WatchScopeTarget, ScopeRef: "target-1",
		MinSeverity: AlertSeverityAttention,
		Channels:    []string{WatchChannelInApp, WatchChannelMatrix},
		Aggregation: WatchAggregationDigest,
		Enabled:     true,
	}
}

func TestValidateWatchContract(t *testing.T) {
	// §13.1–13.2: область действия, типы событий, минимальная важность,
	// способ доставки, срок действия, режим агрегации.
	require.NoError(t, ValidateWatch(execWatchTestWatch()))

	invalid := func(mutate func(*Watch)) error {
		watch := execWatchTestWatch()
		mutate(&watch)
		return ValidateWatch(watch)
	}
	require.Error(t, invalid(func(w *Watch) { w.ID = "" }))
	require.Error(t, invalid(func(w *Watch) { w.OwnerID = "" }))
	require.Error(t, invalid(func(w *Watch) { w.Name = " " }))
	require.Error(t, invalid(func(w *Watch) { w.ScopeType = "everything" }))
	require.Error(t, invalid(func(w *Watch) { w.ScopeRef = "" }), "run/target/mandate/event_type требуют scope_ref")
	require.Error(t, invalid(func(w *Watch) { w.MinSeverity = "loud" }))
	require.Error(t, invalid(func(w *Watch) { w.Channels = []string{"pager"} }))
	require.Error(t, invalid(func(w *Watch) { w.Channels = nil }))
	require.Error(t, invalid(func(w *Watch) { w.Aggregation = "weekly" }))
	require.Error(t, invalid(func(w *Watch) { w.EventTypes = []string{"run.started", " "} }))

	// §13.1: все шесть областей; workspace/risk допускают пустой scope_ref.
	for _, scope := range []string{
		WatchScopeRun, WatchScopeTarget, WatchScopeWorkspace,
		WatchScopeMandate, WatchScopeEventType, WatchScopeRisk,
	} {
		watch := execWatchTestWatch()
		watch.ScopeType = scope
		if scope == WatchScopeWorkspace || scope == WatchScopeRisk {
			watch.ScopeRef = ""
		}
		require.NoError(t, ValidateWatch(watch), scope)
	}
}

func TestWatchDefaultsAndSeverityNormalization(t *testing.T) {
	watch := Watch{
		ID: "watch-2", OwnerID: "alice", Name: " все события ",
		ScopeType: WatchScopeRun, ScopeRef: "run-1",
		MinSeverity: "warning",
		EventTypes:  []string{" run.started ", "run.started", ""},
	}
	normalizeWatchDefaults(&watch)
	require.Equal(t, "все события", watch.Name)
	require.Equal(t, AlertSeverityAttention, watch.MinSeverity, "алиас warning → attention")
	require.Equal(t, []string{WatchChannelInApp}, watch.Channels, "канал по умолчанию — in_app")
	require.Equal(t, WatchAggregationImmediate, watch.Aggregation, "агрегация по умолчанию — immediate")
	require.Equal(t, []string{"run.started"}, watch.EventTypes, "типы нормализуются без дублей")
	require.NoError(t, ValidateWatch(watch))

	// §13.2: словари важности и каналов.
	require.Equal(t, AlertSeverityInformational, NormalizeWatchSeverity("info"))
	require.Equal(t, AlertSeverityCritical, NormalizeWatchSeverity("CRITICAL"))
	require.Equal(t, "", NormalizeWatchSeverity("shout"))
	require.True(t, WatchChannelKnown(WatchChannelInApp))
	require.True(t, WatchChannelKnown(WatchChannelMatrix))
	require.True(t, WatchChannelKnown(WatchChannelDesktop))
	require.False(t, WatchChannelKnown("sms"))
}

// ---------------------------------------------------------------------------
// SQL-слой (пропускается без TEMPORALITY_TEST_DATABASE_URL)
// ---------------------------------------------------------------------------

func TestWatchesLiveCRUD(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	require.NoError(t, err)
	defer store.Close()
	ctx := context.Background()
	require.NoError(t, store.MigrateAll(ctx, "../migrations/workspace", nil))

	suffix := itoa(int(time.Now().UnixNano()))
	watch := execWatchTestWatch()
	watch.ID = "watch-live-" + suffix
	watch.Name = "live watch " + suffix
	require.NoError(t, store.CreateWatch(ctx, &watch))

	t.Run("self-scope get and list", func(t *testing.T) {
		got, err := store.GetWatch(ctx, "alice", watch.ID)
		require.NoError(t, err)
		require.Equal(t, watch.Name, got.Name)
		require.Equal(t, []string{WatchChannelInApp, WatchChannelMatrix}, got.Channels)
		require.Empty(t, got.EventTypes, "event_types по умолчанию — пустой список")

		mine, err := store.ListWatches(ctx, "alice")
		require.NoError(t, err)
		require.NotEmpty(t, mine)

		// Чужая подписка не видна (self-scope, §16.2).
		_, err = store.GetWatch(ctx, "carol", watch.ID)
		require.ErrorIs(t, err, ErrNotFound)
		stranger, err := store.ListWatches(ctx, "carol-no-such-owner-"+suffix)
		require.NoError(t, err)
		require.Empty(t, stranger)
	})

	t.Run("update and delete stay self-scope", func(t *testing.T) {
		updated, err := store.UpdateWatch(ctx, "alice", Watch{
			ID: watch.ID, Name: "renamed", ScopeType: WatchScopeRun, ScopeRef: "run-1",
			MinSeverity: AlertSeverityCritical, Channels: []string{WatchChannelDesktop},
			Aggregation: WatchAggregationImmediate, Enabled: false,
		})
		require.NoError(t, err)
		require.Equal(t, "renamed", updated.Name)
		require.False(t, updated.Enabled)
		require.Equal(t, AlertSeverityCritical, updated.MinSeverity)

		_, err = store.UpdateWatch(ctx, "carol", updated)
		require.ErrorIs(t, err, ErrNotFound)

		require.ErrorIs(t, store.DeleteWatch(ctx, "carol", watch.ID), ErrNotFound)
		require.NoError(t, store.DeleteWatch(ctx, "alice", watch.ID))
		_, err = store.GetWatch(ctx, "alice", watch.ID)
		require.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("enabled inventory for the watch service", func(t *testing.T) {
		enabled := execWatchTestWatch()
		enabled.ID = "watch-live-enabled-" + suffix
		require.NoError(t, store.CreateWatch(ctx, &enabled))
		defer func() { _ = store.DeleteWatch(ctx, "alice", enabled.ID) }()
		expired := execWatchTestWatch()
		expired.ID = "watch-live-expired-" + suffix
		past := time.Now().UTC().Add(-time.Hour)
		expired.ExpiresAt = &past
		require.NoError(t, store.CreateWatch(ctx, &expired))
		defer func() { _ = store.DeleteWatch(ctx, "alice", expired.ID) }()

		all, err := store.ListEnabledWatches(ctx, time.Now().UTC())
		require.NoError(t, err)
		seen := map[string]bool{}
		for _, item := range all {
			seen[item.ID] = true
		}
		require.True(t, seen[enabled.ID])
		require.False(t, seen[expired.ID], "истёкшая подписка не доставляет уведомлений (§13.2)")
	})
}
