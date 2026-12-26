package main

// Общие репозитории проекта (docs/temporality-desktop.md §20): у проекта
// НЕСКОЛЬКО репозиториев, запись общая для команды, права — по проекту.
// Фейковый store + реальный RBAC-гейт, как в desktop_tasks_test.go.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

type fakeRepositoryStore struct {
	mu           sync.Mutex
	repositories []workspace.ProjectRepository
	byID         map[string]workspace.ProjectRepository
}

func newFakeRepositoryStore() *fakeRepositoryStore {
	return &fakeRepositoryStore{byID: map[string]workspace.ProjectRepository{}}
}

func (f *fakeRepositoryStore) ListProjectRepositories(_ context.Context, projectID string) ([]workspace.ProjectRepository, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.ProjectRepository{}
	for _, repository := range f.repositories {
		if repository.ProjectID == projectID {
			out = append(out, repository)
		}
	}
	return out, nil
}

func (f *fakeRepositoryStore) CreateProjectRepository(_ context.Context, repository *workspace.ProjectRepository) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	remote := workspace.NormalizeRepositoryRemote(repository.RemoteURL)
	for _, existing := range f.repositories {
		if existing.ProjectID == repository.ProjectID && remote != "" &&
			workspace.NormalizeRepositoryRemote(existing.RemoteURL) == remote {
			return workspace.ErrDuplicateRemote
		}
	}
	repository.RemoteURL = remote
	if repository.DefaultBranch == "" {
		repository.DefaultBranch = "main"
	}
	f.repositories = append(f.repositories, *repository)
	f.byID[repository.ID] = *repository
	return nil
}

func (f *fakeRepositoryStore) GetProjectRepository(_ context.Context, id string) (*workspace.ProjectRepository, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	repository, ok := f.byID[id]
	if !ok {
		return nil, workspace.ErrNotFound
	}
	return &repository, nil
}

func (f *fakeRepositoryStore) UpdateProjectRepository(_ context.Context, repository *workspace.ProjectRepository) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.byID[repository.ID]; !ok {
		return workspace.ErrNotFound
	}
	repository.RemoteURL = workspace.NormalizeRepositoryRemote(repository.RemoteURL)
	f.byID[repository.ID] = *repository
	for i := range f.repositories {
		if f.repositories[i].ID == repository.ID {
			f.repositories[i] = *repository
		}
	}
	return nil
}

func (f *fakeRepositoryStore) DeleteProjectRepository(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.byID[id]; !ok {
		return workspace.ErrNotFound
	}
	delete(f.byID, id)
	kept := f.repositories[:0]
	for _, repository := range f.repositories {
		if repository.ID != id {
			kept = append(kept, repository)
		}
	}
	f.repositories = kept
	return nil
}

func newRepositoryServer(t *testing.T, store repositoryStore) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nwritertoken:writer:writer:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterProjectRepositoryRoutes(mux, gate, store)
	return httptest.NewServer(gate.Authenticate(mux))
}

func repositoryRequestJSON(t *testing.T, method, url, token, body string) (int, string) {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	request, err := http.NewRequest(method, url, reader)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	var out strings.Builder
	_, _ = io.Copy(&out, response.Body)
	return response.StatusCode, out.String()
}

// ---- несколько репозиториев на проект ----

func TestProjectRepositoriesHoldSeveralPerProject(t *testing.T) {
	store := newFakeRepositoryStore()
	server := newRepositoryServer(t, store)
	defer server.Close()
	base := server.URL + "/v1/workspace/projects/omni/repositories"

	status, body := repositoryRequestJSON(t, "POST", base, "writertoken",
		`{"name":"backend","remote_url":"git@github.com:me/backend.git"}`)
	require.Equal(t, 201, status, body)
	status, body = repositoryRequestJSON(t, "POST", base, "writertoken",
		`{"name":"frontend","remote_url":"https://github.com/me/frontend","default_branch":"master"}`)
	require.Equal(t, 201, status, body)
	// Имя можно не называть — оно выводится из адреса.
	status, body = repositoryRequestJSON(t, "POST", base, "writertoken",
		`{"remote_url":"git@github.com:me/infra.git"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Repository workspace.ProjectRepository `json:"repository"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.Equal(t, "infra", created.Repository.Name)

	// У проекта три репозитория — и это один список, а не три проекта.
	status, body = repositoryRequestJSON(t, "GET", base, "readertoken", "")
	require.Equal(t, 200, status, body)
	var listed struct {
		Repositories []workspace.ProjectRepository `json:"repositories"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &listed))
	require.Len(t, listed.Repositories, 3)

	// Репозитории другого проекта в список не попадают.
	status, body = repositoryRequestJSON(t, "POST", server.URL+"/v1/workspace/projects/other/repositories",
		"writertoken", `{"name":"docs","remote_url":"git@github.com:me/docs.git"}`)
	require.Equal(t, 201, status, body)
	status, body = repositoryRequestJSON(t, "GET", base, "readertoken", "")
	require.Equal(t, 200, status)
	require.NoError(t, json.Unmarshal([]byte(body), &listed))
	require.Len(t, listed.Repositories, 3, "список ограничен проектом")
}

func TestProjectRepositoriesRejectDuplicateRemote(t *testing.T) {
	store := newFakeRepositoryStore()
	server := newRepositoryServer(t, store)
	defer server.Close()
	base := server.URL + "/v1/workspace/projects/omni/repositories"

	status, body := repositoryRequestJSON(t, "POST", base, "writertoken",
		`{"name":"backend","remote_url":"git@github.com:me/backend.git"}`)
	require.Equal(t, 201, status, body)
	// Тот же адрес, записанный без .git — та же запись, а не вторая.
	status, body = repositoryRequestJSON(t, "POST", base, "writertoken",
		`{"name":"backend-снова","remote_url":"git@github.com:me/backend"}`)
	require.Equal(t, 409, status, body)
}

func TestProjectRepositoriesReaderCannotMutate(t *testing.T) {
	store := newFakeRepositoryStore()
	server := newRepositoryServer(t, store)
	defer server.Close()
	base := server.URL + "/v1/workspace/projects/omni/repositories"

	status, _ := repositoryRequestJSON(t, "GET", base, "readertoken", "")
	require.Equal(t, 200, status)
	status, _ = repositoryRequestJSON(t, "POST", base, "readertoken", `{"name":"x","remote_url":"git@h:me/x.git"}`)
	require.Equal(t, 403, status, "читатель не заводит общие репозитории")
}

func TestProjectRepositoryRenameAndDelete(t *testing.T) {
	store := newFakeRepositoryStore()
	server := newRepositoryServer(t, store)
	defer server.Close()
	base := server.URL + "/v1/workspace/projects/omni/repositories"

	status, body := repositoryRequestJSON(t, "POST", base, "writertoken",
		`{"name":"backend","remote_url":"git@github.com:me/backend.git","default_branch":"main"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Repository workspace.ProjectRepository `json:"repository"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Repository.ID

	// Правка имени не стирает адрес: поле присылают не все клиенты.
	status, body = repositoryRequestJSON(t, "PATCH", server.URL+"/v1/workspace/repositories/"+id,
		"writertoken", `{"name":"backend-core","description":"ядро"}`)
	require.Equal(t, 200, status, body)
	var updated struct {
		Repository workspace.ProjectRepository `json:"repository"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &updated))
	require.Equal(t, "backend-core", updated.Repository.Name)
	require.Equal(t, "git@github.com:me/backend", updated.Repository.RemoteURL)
	require.Equal(t, "ядро", updated.Repository.Description)

	status, body = repositoryRequestJSON(t, "DELETE", server.URL+"/v1/workspace/repositories/"+id, "writertoken", "")
	require.Equal(t, 200, status, body)
	status, _ = repositoryRequestJSON(t, "PATCH", server.URL+"/v1/workspace/repositories/"+id, "writertoken", `{"name":"x"}`)
	require.Equal(t, 404, status, "удалённого репозитория больше нет")
}

func TestRepositoryNameFromRemote(t *testing.T) {
	require.Equal(t, "backend", repositoryNameFromRemote("git@github.com:me/backend.git"))
	require.Equal(t, "infra", repositoryNameFromRemote("https://github.com/me/infra/"))
	require.Equal(t, "", repositoryNameFromRemote("   "))
}
