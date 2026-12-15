package workspace

// A live-database test for the journal-ghost admission in ListAllProjects:
// TeamOS workspace ids leak into the journal's project field (work-OS audit
// events carry the workspace id as project_id), and the ghost synthesis must
// NOT resurrect them as bare-id «projects» in the pickers — the kind='project'
// separation (docs/entity-model.md §2) has to hold on this path too (the
// «proj-…» row in the web project switcher, the «two Omni» guard's tail).
// Skipped unless TEMPORALITY_TEST_DATABASE_URL points at a migrated schema.

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestListAllProjectsSkipsWorkspaceGhostsLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	store, err := Open(ctx, dsn)
	require.NoError(t, err)
	defer store.Close()
	require.NoError(t, store.MigrateAll(ctx, "../migrations/workspace", func(string, ...any) {}))
	require.NoError(t, store.MigrateAll(ctx, "../observation/postgres/migrations", func(string, ...any) {}))

	const (
		workspaceID = "proj-ghost-live"
		unknownID   = "ghost-mystery-live"
	)
	// Остатки прошлых прогонов сносятся перед посевом.
	_, _ = store.pool.Exec(ctx, `DELETE FROM observation_events WHERE project_id IN ($1, $2)`, workspaceID, unknownID)
	_, _ = store.pool.Exec(ctx, `DELETE FROM workspace_project WHERE id IN ($1, $2)`, workspaceID, unknownID)

	require.NoError(t, store.CreateWorkProject(ctx, &WorkProject{
		ID: workspaceID, Name: "Группа-призрак", OwnerID: "user-ghost-live",
	}))
	// Аудит-событие TeamOS несёт id воркспейса в поле project журнала.
	for _, pid := range []string{workspaceID, unknownID} {
		_, err := store.pool.Exec(ctx,
			`INSERT INTO observation_events (source_id, event_id, schema, occurred_at, integration, project_id, type, data)
			 VALUES ('ghost-live', $1, 'temporality.event/1', $2, 'test', $3, 'run.started', '{}'::jsonb)`,
			"ev-"+pid, time.Now().UTC(), pid)
		require.NoError(t, err)
	}

	projects, err := store.ListAllProjects(ctx)
	require.NoError(t, err)
	byID := map[string]Project{}
	for _, p := range projects {
		byID[p.ID] = p
	}
	// Воркспейс не воскресает как проект — разделение сущностей сохраняется.
	_, exists := byID[workspaceID]
	require.False(t, exists, "workspace id must not resurrect as a journal-only project")
	// Неизвестный журнальный id по-прежнему едет как проект (группировка
	// старых ранов) — как раньше, с именем=id.
	ghost, ok := byID[unknownID]
	require.True(t, ok, "an unknown journal id still rides in as a bare-id project")
	require.Equal(t, unknownID, ghost.Name)
}
