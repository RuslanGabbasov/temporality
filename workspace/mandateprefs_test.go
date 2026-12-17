package workspace

// Предпочтения при запросе полномочий (Unified Execution Environment §6.5):
// ключи областей и SQL-слой mandate_pref. Живой слой пропускается без
// TEMPORALITY_TEST_DATABASE_URL. Инвариант §6.5/§6.4: предпочтение — только
// подсказка карточки, оно не даёт доступа (это свойство контура запроса —
// см. cmd/agent-kernel/execution_remote_test.go).

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMandatePrefKey(t *testing.T) {
	// Три области §6.5: среда, тип операции, канал.
	key, err := MandatePrefKey(MandatePrefScopeTarget, "srv-1")
	require.NoError(t, err)
	require.Equal(t, "target:srv-1", key)
	key, err = MandatePrefKey(MandatePrefScopeOperation, "shell.exec")
	require.NoError(t, err)
	require.Equal(t, "operation:shell.exec", key)
	key, err = MandatePrefKey(MandatePrefScopeChannel, "matrix")
	require.NoError(t, err)
	require.Equal(t, "channel:matrix", key)

	// Неизвестная область и пустой id — честная ошибка, без молчаливых ключей.
	_, err = MandatePrefKey("run", "run-1")
	require.Error(t, err)
	_, err = MandatePrefKey(MandatePrefScopeTarget, "  ")
	require.Error(t, err)
}

// ---------------------------------------------------------------------------
// SQL-слой (пропускается без TEMPORALITY_TEST_DATABASE_URL)
// ---------------------------------------------------------------------------

func TestMandatePrefLiveStore(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	require.NoError(t, err)
	defer store.Close()
	ctx := context.Background()
	require.NoError(t, store.MigrateAll(ctx, "../migrations/workspace", nil))

	userID := "mandate-pref-user-live"
	key, err := MandatePrefKey(MandatePrefScopeTarget, "srv-live")
	require.NoError(t, err)
	// Фиксированный ключ: прошлые прогоны не должны ломать следующие.
	_, _ = store.pool.Exec(ctx, `DELETE FROM mandate_pref WHERE user_id = $1`, userID)

	t.Run("missing pref is ErrNotFound", func(t *testing.T) {
		_, err := store.GetMandatePref(ctx, userID, "target:missing")
		require.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("put then get roundtrip", func(t *testing.T) {
		require.NoError(t, store.PutMandatePref(ctx, MandatePref{
			UserID: userID,
			Key:    key,
			Value: map[string]any{
				"operations":     []string{"shell.exec", "files.read"},
				"allowed_paths":  []string{"/srv/app"},
				"network_access": "restricted",
				"network_policy": map[string]any{
					"allowed_hosts": []string{"db.internal"},
					"allowed_ports": []int{5432},
					"denied_hosts":  []string{},
				},
				"expires_in_seconds": 3600,
			},
		}))
		pref, err := store.GetMandatePref(ctx, userID, key)
		require.NoError(t, err)
		require.Equal(t, userID, pref.UserID)
		require.Equal(t, key, pref.Key)
		require.Equal(t, "restricted", pref.Value["network_access"])
		require.NotEmpty(t, pref.UpdatedAt)
	})

	t.Run("put is upsert by (user_id, key)", func(t *testing.T) {
		require.NoError(t, store.PutMandatePref(ctx, MandatePref{
			UserID: userID, Key: key,
			Value: map[string]any{"operations": []string{"files.read"}},
		}))
		pref, err := store.GetMandatePref(ctx, userID, key)
		require.NoError(t, err)
		// Последнее согласованное решение перезаписало предыдущее (§6.5).
		require.Equal(t, []any{"files.read"}, pref.Value["operations"])
		require.NotContains(t, pref.Value, "network_access")
	})

	t.Run("prefs are scoped per user", func(t *testing.T) {
		_, err := store.GetMandatePref(ctx, "other-user", key)
		require.ErrorIs(t, err, ErrNotFound)
	})

	// Валидация записи.
	require.Error(t, store.PutMandatePref(ctx, MandatePref{Key: key}))
	require.Error(t, store.PutMandatePref(ctx, MandatePref{UserID: userID}))
}
