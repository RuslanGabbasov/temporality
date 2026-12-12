package main

// Tests for the P1 kind guard (docs/entity-model.md §9): run starts must fail
// with 422 when the target workspace_project row is a Team OS workspace, not a
// classic project. The check itself is unit-tested against a fake (no DB);
// a source-level guard pins the wiring into all three run-start endpoints so a
// refactor cannot silently drop it.

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

type fakeKindStore struct {
	projects map[string]workspace.Project
	err      error
}

func (f *fakeKindStore) GetProject(_ context.Context, id string) (workspace.Project, error) {
	if f.err != nil {
		return workspace.Project{}, f.err
	}
	p, ok := f.projects[id]
	if !ok {
		return workspace.Project{}, workspace.ErrNotFound
	}
	return p, nil
}

// FindProjectByName mirrors the store contract: non-archived rows,
// case-insensitive, classic project preferred over a workspace.
func (f *fakeKindStore) FindProjectByName(_ context.Context, name string) (workspace.Project, error) {
	best := workspace.Project{}
	found := false
	for _, p := range f.projects {
		if p.Archived || !strings.EqualFold(p.Name, name) {
			continue
		}
		if !found || (p.Kind == workspace.ProjectKindProject && best.Kind != workspace.ProjectKindProject) {
			best, found = p, true
		}
	}
	if !found {
		return workspace.Project{}, workspace.ErrNotFound
	}
	return best, nil
}

func TestEnsureRunProjectAllowsClassicProject(t *testing.T) {
	store := &fakeKindStore{projects: map[string]workspace.Project{
		"omni": {ID: "omni", Name: "Omni", Kind: workspace.ProjectKindProject},
	}}
	require.NoError(t, ensureRunProject(context.Background(), store, "omni"))
}

func TestEnsureRunProjectRejectsWorkspace(t *testing.T) {
	store := &fakeKindStore{projects: map[string]workspace.Project{
		"proj-184169cd75843752": {ID: "proj-184169cd75843752", Name: "Omni", Kind: workspace.ProjectKindWorkspace},
	}}
	err := ensureRunProject(context.Background(), store, "proj-184169cd75843752")
	require.Error(t, err)
	require.Contains(t, err.Error(), "not a run target")
}

func TestEnsureRunProjectAllowsMissingRow(t *testing.T) {
	// Journal-only project ids are legitimate run targets until a row exists
	// (docs/entity-model.md §8.5); an unknown id must not 422.
	require.NoError(t, ensureRunProject(context.Background(), &fakeKindStore{}, "journal-only"))

	// An empty Kind (in-memory fakes, journal merges) reads as a classic project.
	store := &fakeKindStore{projects: map[string]workspace.Project{
		"legacy": {ID: "legacy", Name: "Legacy"},
	}}
	require.NoError(t, ensureRunProject(context.Background(), store, "legacy"))
}

func TestEnsureRunProjectPropagatesStoreErrors(t *testing.T) {
	boom := errors.New("db down")
	store := &fakeKindStore{err: boom}
	require.ErrorIs(t, ensureRunProject(context.Background(), store, "any"), boom)
}

// TestRunStartEndpointsCheckProjectKind pins the P1 wiring: every run-start
// endpoint must call ensureRunProject, otherwise the «two Omni» incident
// repeats through whichever path lost the check (docs/entity-model.md §9).
func TestRunStartEndpointsCheckProjectKind(t *testing.T) {
	mainSrc, err := os.ReadFile("main.go")
	require.NoError(t, err)
	src := string(mainSrc)

	require.Contains(t, src, "ensureRunProject(r.Context(), ws, input.Project)",
		"POST /v1/agent/runs must check the project kind")
	require.Contains(t, src, "ensureRunProject(r.Context(), ws, task.ProjectID)",
		"POST /v1/workspace/tasks/{taskID}/runs must check the project kind")
	require.Contains(t, src, "ensureRunProject(r.Context(), ws, req.Project)",
		"POST /v1/agent/teams/{teamID}/runs must check the project kind")
}

// TestWorkspaceCreationWarnsOnNameConflict pins the P1 warning wiring: both
// workspace-creating endpoints consult FindProjectByName and surface the
// conflict to the caller (docs/entity-model.md §9).
func TestWorkspaceCreationWarnsOnNameConflict(t *testing.T) {
	workSrc, err := os.ReadFile("workos.go")
	require.NoError(t, err)
	require.Contains(t, string(workSrc), "projectNameConflictWarnings(req.Context(), r.store, name)",
		"POST /v1/dashboard/projects must warn on a name conflict")

	teamSrc, err := os.ReadFile("desktop_teamos.go")
	require.NoError(t, err)
	require.Contains(t, string(teamSrc), "projectNameConflictWarnings(req.Context(), d.store, cmd.Name)",
		"POST /v1/desktop/workspaces must warn on a name conflict")

	mainSrc, err := os.ReadFile("main.go")
	require.NoError(t, err)
	require.Contains(t, string(mainSrc), `GET /v1/workspace/projects/name-check`,
		"the name-check endpoint must stay registered")
}

func TestProjectNameConflictWarningsShape(t *testing.T) {
	store := &fakeKindStore{projects: map[string]workspace.Project{
		"omni":  {ID: "omni", Name: "Omni", Kind: workspace.ProjectKindProject},
		"ws-om": {ID: "ws-om", Name: "Omni", Kind: workspace.ProjectKindWorkspace},
	}}

	// Classic project under the same name → warning with id and name.
	warnings := projectNameConflictWarnings(context.Background(), store, "Omni")
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], "omni")

	// Workspace-kind row with the same name → not a classic-project collision.
	wsOnly := &fakeKindStore{projects: map[string]workspace.Project{
		"ws-om": {ID: "ws-om", Name: "Omni", Kind: workspace.ProjectKindWorkspace},
	}}
	require.Empty(t, projectNameConflictWarnings(context.Background(), wsOnly, "Omni"))

	// A store without the finder capability → no warning, no panic.
	require.Empty(t, projectNameConflictWarnings(context.Background(), struct{}{}, "Omni"))
}
