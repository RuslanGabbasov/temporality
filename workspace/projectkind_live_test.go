package workspace

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Team OS workspaces live in the same workspace_project table as classic
// projects (0048/0057). Since 0060 the kind column separates them, and the
// classic project list must not show workspaces: a same-named workspace reads
// as a duplicate project there (the «two Omni» stand incident of 2026-12-08 —
// a TeamOS workspace proj-184169cd… named «Omni» listed next to the real omni
// project). The work OS surface keeps listing every row.
// Skipped unless TEMPORALITY_TEST_DATABASE_URL points at a migrated database.
func TestListProjectsExcludesWorkspaces(t *testing.T) {
	dsn := testDatabaseURL(t)
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	require.NoError(t, err)
	defer store.Close()
	require.NoError(t, store.MigrateAll(context.Background(), "../migrations/workspace", func(string, ...any) {}))

	ctx := context.Background()
	suffix := time.Now().Format("150405.000000000")
	project := &Project{ID: "kindtest-proj-" + suffix, Name: "Kind Test Project"}
	require.NoError(t, store.CreateProject(ctx, project))
	work := &WorkProject{ID: "kindtest-ws-" + suffix, Name: "Kind Test Workspace", OwnerID: "kindtest-owner"}
	require.NoError(t, store.CreateWorkProject(ctx, work))
	t.Cleanup(func() {
		_, _ = store.pool.Exec(ctx,
			`DELETE FROM workspace_project WHERE id IN ($1, $2)`, project.ID, work.ID)
	})

	classic, err := store.ListProjects(ctx)
	require.NoError(t, err)
	classicIDs := map[string]bool{}
	for _, p := range classic {
		classicIDs[p.ID] = true
	}
	require.Truef(t, classicIDs[project.ID], "classic project %s must stay in the list", project.ID)
	require.Falsef(t, classicIDs[work.ID], "workspace %s must not appear in the classic project list", work.ID)

	workList, err := store.ListWorkProjects(ctx)
	require.NoError(t, err)
	found := false
	for _, p := range workList {
		if p.ID == work.ID {
			found = true
		}
	}
	require.True(t, found, "workspace must stay visible to the work OS list")
}

// The kind column must round-trip through the store and the classic list
// carries it so clients can tell a run target from a workspace
// (docs/entity-model.md §9 P1: kind в JSON Project/WorkProject).
func TestProjectKindRoundTripAndNameLookup(t *testing.T) {
	dsn := testDatabaseURL(t)
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	require.NoError(t, err)
	defer store.Close()
	require.NoError(t, store.MigrateAll(context.Background(), "../migrations/workspace", func(string, ...any) {}))

	ctx := context.Background()
	suffix := time.Now().Format("150405.000000000")
	sharedName := "Kind Lookup «" + suffix + "»"
	wsOnlyName := "Kind WS Only «" + suffix + "»"
	project := &Project{ID: "kindrt-proj-" + suffix, Name: sharedName}
	require.NoError(t, store.CreateProject(ctx, project))
	work := &WorkProject{ID: "kindrt-ws-" + suffix, Name: wsOnlyName, OwnerID: "kindrt-owner"}
	require.NoError(t, store.CreateWorkProject(ctx, work))
	t.Cleanup(func() {
		_, _ = store.pool.Exec(ctx,
			`DELETE FROM workspace_project WHERE id IN ($1, $2)`, project.ID, work.ID)
	})

	// Round trip: both kinds come back stamped.
	got, err := store.GetProject(ctx, project.ID)
	require.NoError(t, err)
	require.Equal(t, ProjectKindProject, got.Kind)
	gotWork, err := store.GetWorkProject(ctx, work.ID)
	require.NoError(t, err)
	require.Equal(t, ProjectKindWorkspace, gotWork.Kind)

	// Name lookup prefers the classic project when both kinds share a name.
	found, err := store.FindProjectByName(ctx, sharedName)
	require.NoError(t, err)
	require.Equal(t, project.ID, found.ID)
	require.Equal(t, ProjectKindProject, found.Kind)

	// Case-insensitive.
	found, err = store.FindProjectByName(ctx, strings.ToUpper(sharedName))
	require.NoError(t, err)
	require.Equal(t, project.ID, found.ID)

	// A name only the workspace owns resolves to the workspace row.
	found, err = store.FindProjectByName(ctx, wsOnlyName)
	require.NoError(t, err)
	require.Equal(t, work.ID, found.ID)
	require.Equal(t, ProjectKindWorkspace, found.Kind)

	// Missing name → ErrNotFound.
	_, err = store.FindProjectByName(ctx, "kind lookup no such name "+suffix)
	require.ErrorIs(t, err, ErrNotFound)
}
