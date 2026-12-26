package main

// Рабочие сессии (docs/worksession-improvments.md §2, §3.1, §12 этап 1).
//
// Сессия — долговременный рабочий контекст и общее пространство команды: её
// состояние хранится на сервере, а персональное рабочее место (выбранный
// диалог, позиция просмотра, локальные пути) остаётся на машине человека.
//
//	GET    /v1/workspace/sessions                список (поиск, архив, проект)
//	POST   /v1/workspace/sessions                создать
//	GET    /v1/workspace/sessions/{id}           одна сессия со связями
//	PATCH  /v1/workspace/sessions/{id}           правка, в том числе архив
//	DELETE /v1/workspace/sessions/{id}           удалить
//	POST   /v1/workspace/sessions/{id}/links     добавить связь
//	DELETE /v1/workspace/sessions/{id}/links     убрать связь
//	GET    /v1/workspace/sessions/by-link        сессии этой сущности
//
// Права — по проекту, если сессия с ним связана; самостоятельная сессия
// проверяется глобальной ролью. Невидимая сессия отвечает 404: состав работы
// команды не утекает.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// workSessionStore — часть store, нужная этим ручкам. Интерфейс, а не
// *workspace.Store, держит ручки тестируемыми без Postgres.
type workSessionStore interface {
	CreateWorkSession(ctx context.Context, session *workspace.WorkSession) error
	GetWorkSession(ctx context.Context, id string) (*workspace.WorkSession, error)
	ListWorkSessions(ctx context.Context, filter workspace.WorkSessionFilter) ([]workspace.WorkSession, error)
	UpdateWorkSession(ctx context.Context, session *workspace.WorkSession) error
	ArchiveWorkSession(ctx context.Context, id string, archived bool) error
	DeleteWorkSession(ctx context.Context, id string) error
	TouchWorkSession(ctx context.Context, id string) error
	SetWorkSessionSummary(ctx context.Context, id, summary string) error
	AddWorkSessionLink(ctx context.Context, link workspace.SessionLink) error
	RemoveWorkSessionLink(ctx context.Context, sessionID, kind, refID string) error
	ListSessionsByLink(ctx context.Context, kind, refID string) ([]workspace.WorkSession, error)
	AddWorkSessionMember(ctx context.Context, member workspace.SessionMember) error
	RemoveWorkSessionMember(ctx context.Context, sessionID, userID string) error
	ListWorkSessionMembers(ctx context.Context, sessionID string) ([]workspace.SessionMember, error)
}

type workSessionRequest struct {
	Title             string `json:"title"`
	Description       string `json:"description"`
	ProjectID         string `json:"project_id"`
	SagaID            string `json:"saga_id"`
	LastChangeSummary string `json:"last_change_summary"`
	Archived          *bool  `json:"archived"`
}

type workSessionLinkRequest struct {
	Kind  string `json:"kind"`
	RefID string `json:"ref_id"`
}

type workSessionMemberRequest struct {
	UserID string `json:"user_id"`
	Role   string `json:"role"`
}

// RegisterWorkSessionRoutes mounts the work session surface.
func RegisterWorkSessionRoutes(mux *http.ServeMux, gate *controlplane.Gate, store workSessionStore) {
	// Доступ: сессия с проектом проверяется в рамках проекта, самостоятельная —
	// глобальной ролью. Возвращает false, когда ответ уже записан.
	allow := func(w http.ResponseWriter, r *http.Request, role controlplane.Role, projectID string) bool {
		project := strings.TrimSpace(projectID)
		if project == "" {
			if !gate.Allow(w, r, role) {
				return false
			}
			return true
		}
		return gate.Allow(w, r, role, project)
	}

	// Сессия по id с проверкой прав против её проекта.
	resolve := func(w http.ResponseWriter, r *http.Request, role controlplane.Role) (*workspace.WorkSession, bool) {
		if store == nil {
			writeError(w, http.StatusBadGateway, errors.New("work session store is not configured"))
			return nil, false
		}
		session, err := store.GetWorkSession(r.Context(), strings.TrimSpace(r.PathValue("id")))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return nil, false
			}
			writeError(w, http.StatusInternalServerError, err)
			return nil, false
		}
		if !allow(w, r, role, session.ProjectID) {
			return nil, false
		}
		return session, true
	}

	mux.HandleFunc("GET /v1/workspace/sessions", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		project := strings.TrimSpace(query.Get("project"))
		if !allow(w, r, controlplane.RoleReader, project) {
			return
		}
		if store == nil {
			writeError(w, http.StatusBadGateway, errors.New("work session store is not configured"))
			return
		}
		limit, _ := strconv.Atoi(query.Get("limit"))
		sessions, err := store.ListWorkSessions(r.Context(), workspace.WorkSessionFilter{
			ProjectID: project,
			Archived:  query.Get("archived") == "true",
			Query:     strings.TrimSpace(query.Get("q")),
			Limit:     limit,
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
	})

	mux.HandleFunc("POST /v1/workspace/sessions", func(w http.ResponseWriter, r *http.Request) {
		var req workSessionRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if !allow(w, r, controlplane.RoleWriter, req.ProjectID) {
			return
		}
		if store == nil {
			writeError(w, http.StatusBadGateway, errors.New("work session store is not configured"))
			return
		}
		title := strings.TrimSpace(req.Title)
		if title == "" {
			writeError(w, http.StatusUnprocessableEntity, errors.New("title is required"))
			return
		}
		session := &workspace.WorkSession{
			ID:                "wsess-" + shortID(),
			Title:             title,
			Description:       strings.TrimSpace(req.Description),
			ProjectID:         strings.TrimSpace(req.ProjectID),
			SagaID:            strings.TrimSpace(req.SagaID),
			LastChangeSummary: strings.TrimSpace(req.LastChangeSummary),
			CreatedBy:         sessionActor(r),
		}
		if err := store.CreateWorkSession(r.Context(), session); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		// Создатель сессии — её участник и владелец (§2.2): состав сессии
		// общий, и автор должен быть в нём с первой секунды.
		if actor := sessionActor(r); actor != "" {
			_ = store.AddWorkSessionMember(r.Context(), workspace.SessionMember{
				SessionID: session.ID, UserID: actor, Role: workspace.SessionMemberOwner, AddedBy: actor,
			})
		}
		writeJSON(w, http.StatusCreated, map[string]any{"session": session})
	})

	// Сессии одной сущности (§2.3): один репозиторий или work item живёт в
	// нескольких сессиях, и по нему надо попадать в его контекст.
	mux.HandleFunc("GET /v1/workspace/sessions/by-link", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		kind := strings.TrimSpace(query.Get("kind"))
		refID := strings.TrimSpace(query.Get("ref_id"))
		if !allow(w, r, controlplane.RoleReader, query.Get("project")) {
			return
		}
		if store == nil {
			writeError(w, http.StatusBadGateway, errors.New("work session store is not configured"))
			return
		}
		if !workspace.ValidSessionLinkKind(kind) || refID == "" {
			writeError(w, http.StatusUnprocessableEntity, errors.New("known kind and ref_id are required"))
			return
		}
		sessions, err := store.ListSessionsByLink(r.Context(), kind, refID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
	})

	mux.HandleFunc("GET /v1/workspace/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		session, ok := resolve(w, r, controlplane.RoleReader)
		if !ok {
			return
		}
		// Открытие сессии — это активность: сессия поднимается в списке
		// недавних, к ней человек возвращается не впервые (§3.1).
		_ = store.TouchWorkSession(r.Context(), session.ID)
		writeJSON(w, http.StatusOK, map[string]any{"session": session})
	})

	// Участники сессии (§2.2): состав общий для команды.
	mux.HandleFunc("GET /v1/workspace/sessions/{id}/members", func(w http.ResponseWriter, r *http.Request) {
		session, ok := resolve(w, r, controlplane.RoleReader)
		if !ok {
			return
		}
		members, err := store.ListWorkSessionMembers(r.Context(), session.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"members": members})
	})

	mux.HandleFunc("POST /v1/workspace/sessions/{id}/members", func(w http.ResponseWriter, r *http.Request) {
		session, ok := resolve(w, r, controlplane.RoleWriter)
		if !ok {
			return
		}
		var req workSessionMemberRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<13)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		userID := strings.TrimSpace(req.UserID)
		if userID == "" {
			writeError(w, http.StatusUnprocessableEntity, errors.New("user_id is required"))
			return
		}
		role := strings.TrimSpace(req.Role)
		if role != workspace.SessionMemberOwner {
			role = workspace.SessionMemberMember
		}
		member := workspace.SessionMember{
			SessionID: session.ID, UserID: userID, Role: role, AddedBy: sessionActor(r),
		}
		if err := store.AddWorkSessionMember(r.Context(), member); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"member": member})
	})

	mux.HandleFunc("DELETE /v1/workspace/sessions/{id}/members", func(w http.ResponseWriter, r *http.Request) {
		session, ok := resolve(w, r, controlplane.RoleWriter)
		if !ok {
			return
		}
		userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
		if userID == "" {
			writeError(w, http.StatusUnprocessableEntity, errors.New("user_id is required"))
			return
		}
		if err := store.RemoveWorkSessionMember(r.Context(), session.ID, userID); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": true})
	})

	mux.HandleFunc("PATCH /v1/workspace/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		session, ok := resolve(w, r, controlplane.RoleWriter)
		if !ok {
			return
		}
		var req workSessionRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if title := strings.TrimSpace(req.Title); title != "" {
			session.Title = title
		}
		// Пустая строка в project_id/saga_id означает «снять связь», поэтому
		// поле применяется как прислано, а не только когда непустое.
		if req.ProjectID != "" || req.Title != "" || req.Description != "" {
			if req.ProjectID != "" {
				session.ProjectID = strings.TrimSpace(req.ProjectID)
			}
		}
		if req.SagaID != "" {
			session.SagaID = strings.TrimSpace(req.SagaID)
		}
		if req.Description != "" || req.Title != "" {
			session.Description = strings.TrimSpace(req.Description)
		}
		if req.LastChangeSummary != "" {
			session.LastChangeSummary = strings.TrimSpace(req.LastChangeSummary)
		}
		if req.Archived != nil {
			if err := store.ArchiveWorkSession(r.Context(), session.ID, *req.Archived); err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			if *req.Archived {
				writeJSON(w, http.StatusOK, map[string]any{"session": session})
				return
			}
		}
		if err := store.UpdateWorkSession(r.Context(), session); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"session": session})
	})

	mux.HandleFunc("DELETE /v1/workspace/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		session, ok := resolve(w, r, controlplane.RoleWriter)
		if !ok {
			return
		}
		if err := store.DeleteWorkSession(r.Context(), session.ID); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": session.ID})
	})

	mux.HandleFunc("POST /v1/workspace/sessions/{id}/links", func(w http.ResponseWriter, r *http.Request) {
		session, ok := resolve(w, r, controlplane.RoleWriter)
		if !ok {
			return
		}
		var req workSessionLinkRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		kind := strings.TrimSpace(req.Kind)
		refID := strings.TrimSpace(req.RefID)
		if !workspace.ValidSessionLinkKind(kind) || refID == "" {
			writeError(w, http.StatusUnprocessableEntity,
				errors.New("link kind must be task, dialog, run, repository, checkout or environment, and ref_id is required"))
			return
		}
		link := workspace.SessionLink{
			SessionID: session.ID,
			Kind:      kind,
			RefID:     refID,
			AddedBy:   sessionActor(r),
		}
		if err := store.AddWorkSessionLink(r.Context(), link); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"link": link})
	})

	mux.HandleFunc("DELETE /v1/workspace/sessions/{id}/links", func(w http.ResponseWriter, r *http.Request) {
		session, ok := resolve(w, r, controlplane.RoleWriter)
		if !ok {
			return
		}
		query := r.URL.Query()
		kind := strings.TrimSpace(query.Get("kind"))
		refID := strings.TrimSpace(query.Get("ref_id"))
		if !workspace.ValidSessionLinkKind(kind) || refID == "" {
			writeError(w, http.StatusUnprocessableEntity, errors.New("known kind and ref_id are required"))
			return
		}
		if err := store.RemoveWorkSessionLink(r.Context(), session.ID, kind, refID); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": true})
	})
}

// sessionActor — автор записи для истории: пользователь за токеном, иначе
// субъект токена. У статических токенов окружения UserID пустой, а Subject
// есть — без него создатель сессии не попадал бы в её участники.
func sessionActor(r *http.Request) string {
	principal, ok := controlplane.FromContext(r.Context())
	if !ok {
		return ""
	}
	if principal.UserID != "" {
		return principal.UserID
	}
	return principal.Subject
}
