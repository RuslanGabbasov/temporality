package main

// Общие репозитории проекта (docs/temporality-desktop.md §20): у проекта
// несколько репозиториев, и они общие для команды — каноническая запись
// (имя, адрес, ветка по умолчанию) живёт на сервере. Локально у каждого
// разработчика лежит только его копия, и она в эти ручки не попадает.
//
//	GET    /v1/workspace/projects/{projectID}/repositories   список (reader)
//	POST   /v1/workspace/projects/{projectID}/repositories   завести (writer)
//	PATCH  /v1/workspace/repositories/{id}                    правка (writer)
//	DELETE /v1/workspace/repositories/{id}                    удалить (writer)
//
// Видимость проекта проверяется на каждой ручке: невидимый и несуществующий
// проект отвечают одинаково 404, чтобы состав проекта не утекал.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// repositoryStore — та часть store, которая нужна этим ручкам. Интерфейс
// (а не *workspace.Store) держит ручки тестируемыми без Postgres.
type repositoryStore interface {
	ListProjectRepositories(ctx context.Context, projectID string) ([]workspace.ProjectRepository, error)
	CreateProjectRepository(ctx context.Context, repository *workspace.ProjectRepository) error
	GetProjectRepository(ctx context.Context, id string) (*workspace.ProjectRepository, error)
	UpdateProjectRepository(ctx context.Context, repository *workspace.ProjectRepository) error
	DeleteProjectRepository(ctx context.Context, id string) error
}

type repositoryRequest struct {
	Name          string `json:"name"`
	RemoteURL     string `json:"remote_url"`
	DefaultBranch string `json:"default_branch"`
	Description   string `json:"description"`
}

// RegisterProjectRepositoryRoutes mounts the shared project repository surface.
func RegisterProjectRepositoryRoutes(mux *http.ServeMux, gate *controlplane.Gate, store repositoryStore) {
	// Доступ к проекту: чтение для списка, запись для мутаций. Ответ 404 на
	// невидимый проект — тот же контракт, что у списка саг.
	allow := func(w http.ResponseWriter, r *http.Request, role controlplane.Role, project string) bool {
		if project == "" {
			writeError(w, http.StatusBadRequest, errors.New("project is required"))
			return false
		}
		if !gate.Allow(w, r, role, project) {
			return false
		}
		return true
	}

	mux.HandleFunc("GET /v1/workspace/projects/{projectID}/repositories", func(w http.ResponseWriter, r *http.Request) {
		project := strings.TrimSpace(r.PathValue("projectID"))
		if !allow(w, r, controlplane.RoleReader, project) {
			return
		}
		if store == nil {
			writeError(w, http.StatusBadGateway, errors.New("repository store is not configured"))
			return
		}
		repositories, err := store.ListProjectRepositories(r.Context(), project)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"repositories": repositories, "project": project})
	})

	mux.HandleFunc("POST /v1/workspace/projects/{projectID}/repositories", func(w http.ResponseWriter, r *http.Request) {
		project := strings.TrimSpace(r.PathValue("projectID"))
		if !allow(w, r, controlplane.RoleWriter, project) {
			return
		}
		if store == nil {
			writeError(w, http.StatusBadGateway, errors.New("repository store is not configured"))
			return
		}
		var req repositoryRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			// Имя можно вывести из адреса: «git@host:me/backend.git» → backend.
			name = repositoryNameFromRemote(req.RemoteURL)
		}
		if name == "" {
			writeError(w, http.StatusUnprocessableEntity, errors.New("name or remote_url is required"))
			return
		}
		repository := &workspace.ProjectRepository{
			ID:            "repo-" + shortID(),
			ProjectID:     project,
			Name:          name,
			RemoteURL:     req.RemoteURL,
			DefaultBranch: req.DefaultBranch,
			Description:   strings.TrimSpace(req.Description),
			CreatedBy:     repositoryActor(r),
		}
		if err := store.CreateProjectRepository(r.Context(), repository); err != nil {
			if errors.Is(err, workspace.ErrDuplicateRemote) {
				writeError(w, http.StatusConflict, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"repository": repository})
	})

	// Правится и удаляется конкретный репозиторий — проект берём из самой
	// записи, но права всё равно проверяются против её проекта: чужой
	// репозиторий невидим так же, как чужой проект.
	resolve := func(w http.ResponseWriter, r *http.Request) (*workspace.ProjectRepository, bool) {
		if store == nil {
			writeError(w, http.StatusBadGateway, errors.New("repository store is not configured"))
			return nil, false
		}
		repository, err := store.GetProjectRepository(r.Context(), strings.TrimSpace(r.PathValue("id")))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return nil, false
			}
			writeError(w, http.StatusInternalServerError, err)
			return nil, false
		}
		if !allow(w, r, controlplane.RoleWriter, repository.ProjectID) {
			return nil, false
		}
		return repository, true
	}

	mux.HandleFunc("PATCH /v1/workspace/repositories/{id}", func(w http.ResponseWriter, r *http.Request) {
		repository, ok := resolve(w, r)
		if !ok {
			return
		}
		var req repositoryRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if name := strings.TrimSpace(req.Name); name != "" {
			repository.Name = name
		}
		if remote := strings.TrimSpace(req.RemoteURL); remote != "" || req.Name != "" {
			// Пустой remote в правке имени не стирает адрес: поле присылают
			// не все клиенты, а потеря адреса делает запись неузнаваемой.
			if remote != "" {
				repository.RemoteURL = remote
			}
		}
		if branch := strings.TrimSpace(req.DefaultBranch); branch != "" {
			repository.DefaultBranch = branch
		}
		repository.Description = strings.TrimSpace(req.Description)
		if err := store.UpdateProjectRepository(r.Context(), repository); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"repository": repository})
	})

	mux.HandleFunc("DELETE /v1/workspace/repositories/{id}", func(w http.ResponseWriter, r *http.Request) {
		repository, ok := resolve(w, r)
		if !ok {
			return
		}
		if err := store.DeleteProjectRepository(r.Context(), repository.ID); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": repository.ID})
	})
}

// repositoryNameFromRemote выводит имя репозитория из адреса:
// `git@github.com:me/backend.git` → `backend`, `https://host/me/infra` → `infra`.
func repositoryNameFromRemote(remote string) string {
	trimmed := workspace.NormalizeRepositoryRemote(remote)
	if trimmed == "" {
		return ""
	}
	// SCP-подобная форма `host:path` и обычный URL — режем и по `/`, и по `:`.
	if index := strings.LastIndexAny(trimmed, "/:"); index >= 0 && index+1 < len(trimmed) {
		return strings.TrimSpace(trimmed[index+1:])
	}
	return trimmed
}

// repositoryActor — автор записи для аудита: пользователь за токеном, иначе
// пусто (анонимная запись остаётся валидной, просто без автора).
func repositoryActor(r *http.Request) string {
	if principal, ok := controlplane.FromContext(r.Context()); ok {
		return principal.UserID
	}
	return ""
}
