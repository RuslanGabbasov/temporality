package workspace

// Тесты read-only методов Evidence Package (docs/unified-execution-enviroment.md
// §12.4). SQL-слой — live-ветка, пропускается без TEMPORALITY_TEST_DATABASE_URL
// (тот же контракт, что у alerts_test.go).

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestListArtifactsByRunEmptyRunID(t *testing.T) {
	// Пустой run_id не ходит в SQL: пустой результат без обращения к пулу.
	var store Store
	artifacts, err := store.ListArtifactsByRun(context.Background(), "  ")
	require.NoError(t, err)
	require.Empty(t, artifacts)
}

func TestListArtifactsByRunLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	require.NoError(t, err)
	defer store.Close()
	ctx := context.Background()
	require.NoError(t, store.MigrateAll(ctx, "../migrations/workspace", nil))

	runID := "evidence-live-run-" + itoa(int(time.Now().UnixNano()))
	created := &Artifact{
		ID:          "evidence-live-art-" + itoa(int(time.Now().UnixNano())),
		Title:       "живой артефакт",
		Provider:    "url",
		ExternalRef: "https://example.com/doc",
		OriginType:  "agent",
		OriginRun:   runID,
		Kind:        "work",
	}
	require.NoError(t, store.CreateArtifact(ctx, created))
	defer func() { _ = store.DeleteArtifact(ctx, created.ID) }()

	other := &Artifact{
		ID:          created.ID + "-other",
		Title:       "чужой артефакт",
		Provider:    "url",
		ExternalRef: "https://example.com/other",
		OriginType:  "human",
		OriginUser:  "someone",
		Kind:        "reference",
	}
	require.NoError(t, store.CreateArtifact(ctx, other))
	defer func() { _ = store.DeleteArtifact(ctx, other.ID) }()

	artifacts, err := store.ListArtifactsByRun(ctx, runID)
	require.NoError(t, err)
	require.Len(t, artifacts, 1)
	require.Equal(t, created.ID, artifacts[0].ID)
	require.Equal(t, runID, artifacts[0].OriginRun)
	// Тела не выгружаются: пакет свидетельств — каталог.
	require.Empty(t, artifacts[0].Content)

	// Неизвестный ран — пустой список, не ошибка.
	none, err := store.ListArtifactsByRun(ctx, runID+"-absent")
	require.NoError(t, err)
	require.Empty(t, none)
}
