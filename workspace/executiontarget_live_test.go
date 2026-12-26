package workspace

// Live round-trip реестра сред исполнения (executiontarget.go): scan-shape
// и SQL контрактов Create/Upsert/Sync/Get — их не видно unit-тестам. Прежде
// здесь не было покрытия вовсе, и добавление колонок host_user/host_home
// (0070) молча сломало бы scan-порядок. Пропускается без
// TEMPORALITY_TEST_DATABASE_URL (тот же контракт, что desktopruntime_test.go).

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func executionTargetLiveStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(store.Close)
	if err := store.MigrateAll(context.Background(), "../migrations/workspace", func(string, ...any) {}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return store
}

func TestExecutionTargetsLive(t *testing.T) {
	store := executionTargetLiveStore(t)
	ctx := context.Background()
	_, _ = store.pool.Exec(ctx, `DELETE FROM execution_target WHERE id IN ('exec-live-1','exec-live-2')`)
	t.Cleanup(func() {
		_, _ = store.pool.Exec(ctx, `DELETE FROM execution_target WHERE id IN ('exec-live-1','exec-live-2')`)
	})

	// Create + Get: базовые колонки и домашние пути машины (§3.2).
	target := ExecutionTarget{
		ID: "exec-live-1", OwnerID: "u1", Name: "ноутбук", Type: TargetTypeWorkstation,
		Adapter: AdapterDesktopConnector, Enabled: true, Capabilities: []string{"shell"},
		NodeID: "node-live-1", HostUser: "ruslan", HostHome: "/Users/ruslan",
	}
	require.NoError(t, store.CreateExecutionTarget(ctx, &target))
	got, err := store.GetExecutionTarget(ctx, target.ID)
	require.NoError(t, err)
	require.Equal(t, "ruslan", got.HostUser)
	require.Equal(t, "/Users/ruslan", got.HostHome)
	require.Equal(t, TargetTypeWorkstation, got.Type)
	require.True(t, got.Usable())

	// Upsert: перерегистрация обновляет host-пути (машина сообщила заново).
	target.HostUser, target.HostHome = "alice", "/Users/alice"
	require.NoError(t, store.UpsertExecutionTarget(ctx, &target))
	got, err = store.GetExecutionTarget(ctx, target.ID)
	require.NoError(t, err)
	require.Equal(t, "alice", got.HostUser)
	require.Equal(t, "/Users/alice", got.HostHome)

	// Sync liveness: пустые host-пути (узел из БД, путь reinstate) НЕ затирают
	// ранее сообщённые; непустые обновляют.
	sync := ExecutionTarget{
		ID: "exec-live-1", OwnerID: "u1", Name: "ноутбук", Type: TargetTypeWorkstation,
		Adapter: AdapterDesktopConnector, Enabled: true, Capabilities: []string{"shell"},
		NodeID: "node-live-1",
	}
	created, err := store.SyncExecutionTargetLiveness(ctx, &sync)
	require.NoError(t, err)
	require.False(t, created)
	got, err = store.GetExecutionTarget(ctx, target.ID)
	require.NoError(t, err)
	require.Equal(t, "alice", got.HostUser, "пустые host-пути не затирают сохранённые")
	require.Equal(t, "/Users/alice", got.HostHome)

	sync.HostUser, sync.HostHome = "ruslan", "/Users/ruslan"
	_, err = store.SyncExecutionTargetLiveness(ctx, &sync)
	require.NoError(t, err)
	got, err = store.GetExecutionTarget(ctx, target.ID)
	require.NoError(t, err)
	require.Equal(t, "ruslan", got.HostUser)
	require.Equal(t, "/Users/ruslan", got.HostHome)

	// Sync liveness: первая регистрация отсутствующей цели создаёт её с host-путями.
	created, err = store.SyncExecutionTargetLiveness(ctx, &ExecutionTarget{
		ID: "exec-live-2", OwnerID: "u1", Name: "студия", Type: TargetTypeWorkstation,
		Adapter: AdapterDesktopConnector, Enabled: true, Capabilities: []string{},
		NodeID: "node-live-2", HostUser: "ruslan", HostHome: "/Users/ruslan",
	})
	require.NoError(t, err)
	require.True(t, created)
	got, err = store.GetExecutionTarget(ctx, "exec-live-2")
	require.NoError(t, err)
	require.Equal(t, "ruslan", got.HostUser)
	require.Equal(t, "/Users/ruslan", got.HostHome)

	// Неизвестная цель — ErrNotFound, а не голая ошибка скана (§8.2).
	_, err = store.GetExecutionTarget(ctx, "exec-live-missing")
	require.ErrorIs(t, err, ErrNotFound)
	_, err = store.GetExecutionWorkspace(ctx, "exec-ws-missing")
	require.ErrorIs(t, err, ErrNotFound)
}
