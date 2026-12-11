package main

// Артефакты Desktop-протокола (§6.4): просмотр, версии и согласование.
//
// Модели сервера: workspace.Artifact (workspace_artifact) + версии
// (workspace_artifact_version) и раунды ревью (workspace_artifact_review,
// cmd/agent-kernel/artifactlifecycle.go). Статус артефакта — per-версия
// (docs/artifact-lifecycle.md §3): draft|in_review|approved|rejected|deprecated;
// approve/reject закрывают раунд, request_changes возвращает черновик.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// desktopArtifactReviewStore — опциональная поверхность ревью артефактов;
// *workspace.Store её предоставляет. Без неё решение фиксируется аудитом и
// событием, но статус артефакта не меняется.
type desktopArtifactReviewStore interface {
	ListArtifactReviews(ctx context.Context, artifactID string) ([]workspace.ArtifactReview, error)
	SubmitArtifactReview(ctx context.Context, artifactID string, reviewers []string, mode, note, requestedBy string) (workspace.ArtifactReview, error)
	ResolveArtifactReview(ctx context.Context, reviewID string, entries []string, decidedBy string, approve bool, comment string) (workspace.ArtifactReview, workspace.Artifact, error)
	CancelArtifactReview(ctx context.Context, reviewID string, by string, moderator bool) (workspace.ArtifactReview, workspace.Artifact, error)
}

// desktopArtifactReviewActions — команды согласования артефакта.
var desktopArtifactReviewActions = map[string]bool{
	"approve":         true,
	"reject":          true,
	"request_changes": true,
}

func (d *desktopAPI) registerDesktopArtifactRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("POST /v1/desktop/artifacts", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var body struct {
			Title       string `json:"title"`
			Description string `json:"description,omitempty"`
			Content     string `json:"content"`
			MimeType    string `json:"mime_type"`
		}
		if !decodeDesktopBody(w, req, &body) {
			return
		}
		title := strings.TrimSpace(body.Title)
		if title == "" {
			writeError(w, http.StatusUnprocessableEntity, errors.New("title is required"))
			return
		}
		createStore, ok := d.store.(desktopArtifactCreateStore)
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("artifact store unavailable"))
			return
		}
		id := fmt.Sprintf("art-%s-%d", slugify(title), time.Now().UnixMilli())
		artifact, err := (artifactRequest{
			ID:          id,
			Title:       title,
			Description: body.Description,
			Content:     body.Content,
			MimeType:    body.MimeType,
			Kind:        workspace.ArtifactKindWork,
			Actor:       userID,
		}).toArtifact("")
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err)
			return
		}
		// Создание человеком — акт согласования (см. POST /v1/workspace/artifacts).
		artifact.Status = workspace.ArtifactApproved
		artifact.OriginType = "human"
		artifact.OriginUser = userID
		if err := createStore.CreateArtifact(req.Context(), &artifact); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"artifact": desktopArtifactFrom(artifact, nil)})
	})

	mux.HandleFunc("GET /v1/desktop/artifacts", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		artifacts, err := d.collectArtifacts(req.Context(), userID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"artifacts": artifacts})
	})

	mux.HandleFunc("GET /v1/desktop/artifacts/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		if _, ok := d.user(req); !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		ctx := req.Context()
		artifact, err := d.store.GetArtifactRange(ctx, req.PathValue("id"), 0, 0)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if !workspace.OrgVisible(artifact.OrgUnitID, desktopArtifactUnits(ctx)) {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		versions, err := d.store.ListArtifactVersions(ctx, artifact.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		mapped := desktopArtifactFrom(artifact, versions)
		mapped.Content = artifact.Content
		writeJSON(w, http.StatusOK, map[string]any{"artifact": mapped})
	})

	// Редактирование артефакта (§6.4): черновик/отклонённый правится на месте,
	// approved открывает новую редакцию (draft v+1), тело в ревью заблокировано.
	// Мета-правка (заголовок/описание) не открывает редакцию ни в каком статусе.
	mux.HandleFunc("PATCH /v1/desktop/artifacts/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var body struct {
			Title       *string `json:"title,omitempty"`
			Description *string `json:"description,omitempty"`
			Content     *string `json:"content,omitempty"`
		}
		if !decodeDesktopBody(w, req, &body) {
			return
		}
		if body.Content == nil && body.Title == nil && body.Description == nil {
			writeError(w, http.StatusUnprocessableEntity, errors.New("nothing to update"))
			return
		}
		if body.Title != nil && strings.TrimSpace(*body.Title) == "" {
			writeError(w, http.StatusUnprocessableEntity, errors.New("title must not be empty"))
			return
		}
		ctx := req.Context()
		artifact, err := d.store.GetArtifactRange(ctx, req.PathValue("id"), 0, 0)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if !workspace.OrgVisible(artifact.OrgUnitID, desktopArtifactUnits(ctx)) {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		editor, ok := d.store.(desktopArtifactEditor)
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("artifact editing is not supported by the store"))
			return
		}
		if body.Title != nil {
			artifact.Title = strings.TrimSpace(*body.Title)
		}
		if body.Description != nil {
			artifact.Description = *body.Description
		}
		newVersion := false
		if body.Content != nil {
			artifact.Content = *body.Content
			if artifact.Status == workspace.ArtifactApproved {
				newVersion = true
				err = editor.SaveArtifactNewVersion(ctx, artifact)
			} else {
				err = editor.SaveArtifactEdit(ctx, artifact)
			}
		} else {
			err = editor.UpdateArtifactMeta(ctx, artifact)
		}
		if err != nil {
			writeError(w, artifactReviewErrorStatus(err), err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "artifact.updated", "artifact", artifact.ID, map[string]any{
			"title": artifact.Title, "new_version": newVersion,
		})
		d.emitDesktopEvent(ctx, userID, "artifact.updated", artifact.ID, map[string]any{
			"artifact_id": artifact.ID, "new_version": newVersion, "actor": userID,
		})
		fresh, err := d.store.GetArtifactRange(ctx, artifact.ID, 0, 0)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		versions, err := d.store.ListArtifactVersions(ctx, artifact.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		mapped := desktopArtifactFrom(fresh, versions)
		mapped.Content = fresh.Content
		writeJSON(w, http.StatusOK, map[string]any{"artifact": mapped})
	})

	// Согласование артефакта (§6.4, §8.1): решение — оператор, только человек.
	mux.HandleFunc("POST /v1/desktop/artifacts/{id}/review", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleOperator) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var cmd desktopArtifactReviewCommand
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		d.serveArtifactReview(w, req, userID, cmd)
	})

	// Удаление артефакта (§3.2 редизайна UX): зеркало
	// DELETE /v1/workspace/artifacts в desktop-поверхности. Роль writer — как
	// у создания/правки артефактов; орг-видимость и защита ссылок манифестов
	// скиллов — как у соседних роутов и веб-пути.
	mux.HandleFunc("DELETE /v1/desktop/artifacts/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		d.serveDeleteArtifact(w, req, userID, req.PathValue("id"))
	})
}

// collectArtifacts — артефакты, видимые пользователю (орг-цепочка юнитов).
// TaskID заполняется из связей задач ↔ артефакты (docs/team-os.md §13),
// если хранилище поддерживает командные связи; первая связь — каноничная.
func (d *desktopAPI) collectArtifacts(ctx context.Context, _ string) ([]desktopArtifact, error) {
	artifacts, err := d.store.ListArtifactsVisible(ctx, desktopArtifactUnits(ctx))
	if err != nil {
		return nil, err
	}
	out := []desktopArtifact{}
	for _, artifact := range artifacts {
		view := desktopArtifactFrom(artifact, nil)
		if st, ok := d.store.(interface {
			ListTasksForArtifact(ctx context.Context, artifactID string) ([]string, error)
		}); ok {
			if taskIDs, err := st.ListTasksForArtifact(ctx, artifact.ID); err == nil && len(taskIDs) > 0 {
				view.TaskID = taskIDs[0]
			}
		}
		out = append(out, view)
	}
	return out, nil
}

// desktopArtifactUnits — орг-единицы видимости артефактов текущего
// principal: цепочка VisibleUnits, иначе собственный юнит; nil (без фильтра)
// для admin/анонимных/безюнитовых — как в candidateVisibleUnits.
func desktopArtifactUnits(ctx context.Context) []string {
	principal, ok := controlplane.FromContext(ctx)
	if !ok || principal.Role >= controlplane.RoleAdmin {
		return nil
	}
	if len(principal.VisibleUnits) > 0 {
		return principal.VisibleUnits
	}
	if principal.OrgUnitID != "" {
		return []string{principal.OrgUnitID}
	}
	return nil
}

// desktopArtifactFrom — workspace.Artifact → артефакт протокола.
// kind: reference→document, work→report; review_state — из статуса версии.
func desktopArtifactFrom(artifact workspace.Artifact, versions []workspace.ArtifactVersion) desktopArtifact {
	kind := "document"
	if artifact.Kind == workspace.ArtifactKindWork {
		kind = "report"
	}
	createdBy := artifact.OriginUser
	if createdBy == "" && artifact.OriginRun != "" {
		createdBy = artifact.OriginRun
	}
	size := artifact.SizeBytes
	out := desktopArtifact{
		ID:             artifact.ID,
		Kind:           kind,
		Title:          artifact.Title,
		Description:    artifact.Description,
		MimeType:       artifact.MimeType,
		SizeBytes:      &size,
		CreatedAt:      artifact.CreatedAt,
		CreatedBy:      createdBy,
		CurrentVersion: desktopArtifactVersionID(artifact.Version),
		Versions:       []desktopArtifactVersion{},
		AgentTaskID:    artifact.OriginRun,
		ReviewState:    desktopArtifactReviewState(artifact.Status),
	}
	for _, version := range versions {
		summary := version.Description
		if summary == "" {
			summary = version.Title
		}
		out.Versions = append(out.Versions, desktopArtifactVersion{
			ID:        desktopArtifactVersionID(version.Version),
			Version:   version.Version,
			Hash:      version.ContentHash,
			Summary:   summary,
			Content:   version.Content,
			Status:    version.Status,
			CreatedAt: version.CreatedAt,
		})
		// Открытая ревизия (draft/in_review/rejected) — решение ещё не принято.
		if out.ReviewState == "approved" && desktopVersionNeedsReview(version.Status) {
			out.ReviewState = "pending"
		}
	}
	return out
}

// desktopVersionNeedsReview — версия ждёт решения (черновик ревизии).
func desktopVersionNeedsReview(status string) bool {
	switch status {
	case workspace.ArtifactDraft, workspace.ArtifactInReview, workspace.ArtifactRejected:
		return true
	}
	return false
}

// desktopArtifactVersionID — идентификатор версии в форме протокола ("v3").
func desktopArtifactVersionID(version int) string {
	return fmt.Sprintf("v%d", version)
}

// desktopArtifactVersionNumber разбирает идентификатор версии ("v3" → 3);
// принимает и чистое число — для совместимости с прежним полем `version`.
func desktopArtifactVersionNumber(versionID string, fallback int) (int, bool) {
	s := strings.TrimPrefix(versionID, "v")
	if s == "" {
		return fallback, fallback > 0
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// desktopArtifactReviewState: статус версии → состояние согласования.
// Черновик и в ревью — «ждёт решения»; deprecated — снят с рассмотрения.
func desktopArtifactReviewState(status string) string {
	switch status {
	case workspace.ArtifactApproved:
		return "approved"
	case workspace.ArtifactRejected, workspace.ArtifactDeprecated:
		return "rejected"
	default:
		return "pending"
	}
}

// serveDeleteArtifact — DELETE /v1/desktop/artifacts/{id} (§3.2 редизайна
// UX): зеркало веб-пути с орг-видимостью desktop-поверхности. Ссылка из
// манифеста скилла блокирует удаление (409) — артефакт несущий для следа
// документов скилла (docs/artifact-lifecycle.md §8).
func (d *desktopAPI) serveDeleteArtifact(w http.ResponseWriter, req *http.Request, userID, artifactID string) {
	ctx := req.Context()
	artifact, err := d.store.GetArtifactRange(ctx, artifactID, 0, 0)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if !workspace.OrgVisible(artifact.OrgUnitID, desktopArtifactUnits(ctx)) {
		writeError(w, http.StatusNotFound, workspace.ErrNotFound)
		return
	}
	deleter, ok := d.store.(desktopArtifactDeleter)
	if !ok {
		writeError(w, http.StatusInternalServerError, errors.New("artifact deletion is not supported by the store"))
		return
	}
	refs, err := deleter.ArtifactReferencedBy(ctx, artifactID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if len(refs) > 0 {
		writeError(w, http.StatusConflict, fmt.Errorf("artifact is referenced by skills %s; remove the manifest references first", strings.Join(refs, ", ")))
		return
	}
	if err := deleter.DeleteArtifact(ctx, artifactID); err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	_ = d.store.RecordAccessAudit(ctx, userID, workspace.AuditArtifactDeleted, "artifact", artifactID, nil)
	d.emitDesktopEvent(ctx, userID, "artifact.deleted", artifactID, map[string]any{"artifact_id": artifactID, "actor": userID})
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (d *desktopAPI) serveArtifactReview(w http.ResponseWriter, req *http.Request, userID string, cmd desktopArtifactReviewCommand) {
	ctx := req.Context()
	action := strings.TrimSpace(cmd.Action)
	if !desktopArtifactReviewActions[action] {
		writeError(w, http.StatusUnprocessableEntity, errors.New("action must be approve, reject or request_changes"))
		return
	}
	artifact, err := d.store.GetArtifactRange(ctx, req.PathValue("id"), 0, 0)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if !workspace.OrgVisible(artifact.OrgUnitID, desktopArtifactUnits(ctx)) {
		writeError(w, http.StatusNotFound, workspace.ErrNotFound)
		return
	}
	if cmd.ArtifactID != "" && cmd.ArtifactID != artifact.ID {
		writeError(w, http.StatusUnprocessableEntity, errors.New("artifact_id does not match the review target"))
		return
	}
	// Ревью всегда версии текущей редакции; устаревшая команда — конфликт.
	if requestedVersion, ok := desktopArtifactVersionNumber(cmd.VersionID, cmd.Version); ok && requestedVersion != artifact.Version {
		writeError(w, http.StatusConflict, errors.New("the artifact has moved past the reviewed version"))
		return
	}

	reviewStore, hasReview := d.store.(desktopArtifactReviewStore)
	result := artifact
	reviewID := ""
	if hasReview {
		updated, id, err := d.desktopApplyArtifactReview(ctx, reviewStore, artifact, action, cmd.Comment, userID)
		if err != nil {
			writeError(w, artifactReviewErrorStatus(err), err)
			return
		}
		result, reviewID = updated, id
	}

	decision := action
	auditAction := workspace.AuditArtifactReviewApproved
	switch action {
	case "reject":
		auditAction = workspace.AuditArtifactReviewRejected
	case "request_changes":
		auditAction = "artifact.review.changes_requested"
		decision = "request_changes"
	}
	_ = d.store.RecordAccessAudit(ctx, userID, auditAction, "artifact", artifact.ID, map[string]any{
		"decision": decision, "version": artifact.Version, "comment": cmd.Comment, "review_id": reviewID,
	})
	d.emitDesktopEvent(ctx, userID, "artifact.reviewed", artifact.ID, map[string]any{
		"artifact_id": artifact.ID, "version": artifact.Version, "action": action, "comment": cmd.Comment, "review_id": reviewID,
	})

	mapped := desktopArtifactFrom(result, nil)
	if !hasReview {
		// Без поверхности ревью статус в БД не меняется — в ответе показываем
		// состояние, зафиксированное решением.
		mapped.ReviewState = desktopArtifactActionState(action)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"artifact": mapped, "review_id": reviewID, "action": action,
	})
}

// desktopApplyArtifactReview — ArtifactReview-логика поверх workspace.Store:
// approve/reject открывают раунд (submit идемпотентен по версии) и закрывают
// его решением; request_changes снимает открытый раунд — черновик возвращается
// к доработке (CancelArtifactReview, «deliberately NOT a reject»).
func (d *desktopAPI) desktopApplyArtifactReview(ctx context.Context, store desktopArtifactReviewStore, artifact workspace.Artifact, action, comment, userID string) (workspace.Artifact, string, error) {
	open := (*workspace.ArtifactReview)(nil)
	if reviews, err := store.ListArtifactReviews(ctx, artifact.ID); err == nil {
		for i := range reviews {
			if reviews[i].Status != "open" {
				continue
			}
			if open == nil || reviews[i].ArtifactVersion == artifact.Version {
				candidate := reviews[i]
				open = &candidate
			}
			if reviews[i].ArtifactVersion == artifact.Version {
				break
			}
		}
	}

	switch action {
	case "approve", "reject":
		round := open
		if round == nil {
			created, err := store.SubmitArtifactReview(ctx, artifact.ID, []string{userID}, "any", comment, userID)
			if err != nil {
				return workspace.Artifact{}, "", err
			}
			round = &created
		}
		entries := d.desktopReviewEntries(ctx, userID, *round)
		_, updated, err := store.ResolveArtifactReview(ctx, round.ID, entries, userID, action == "approve", comment)
		if err != nil {
			return workspace.Artifact{}, round.ID, err
		}
		if updated.ID == "" {
			updated = artifact
		}
		return updated, round.ID, nil

	default: // request_changes
		if open != nil {
			_, updated, err := store.CancelArtifactReview(ctx, open.ID, userID, true)
			if err != nil {
				return workspace.Artifact{}, open.ID, err
			}
			if updated.ID == "" {
				updated = artifact
			}
			return updated, open.ID, nil
		}
		switch artifact.Status {
		case workspace.ArtifactDraft:
			// Уже черновик: решение фиксируется событием и аудитом.
			return artifact, "", nil
		case workspace.ArtifactRejected:
			// rejected → draft теми же переходами, что и «вернуть на доработку»:
			// открыть раунд и снять его (submit: rejected→in_review, cancel:
			// in_review→draft).
			created, err := store.SubmitArtifactReview(ctx, artifact.ID, []string{userID}, "any", comment, userID)
			if err != nil {
				return workspace.Artifact{}, "", err
			}
			_, updated, err := store.CancelArtifactReview(ctx, created.ID, userID, true)
			if err != nil {
				return workspace.Artifact{}, created.ID, err
			}
			if updated.ID == "" {
				updated = artifact
			}
			return updated, created.ID, nil
		default:
			return workspace.Artifact{}, "", fmt.Errorf("%w: the artifact is %s; only an open review or a draft can be sent back for changes", workspace.ErrConflict, artifact.Status)
		}
	}
}

// desktopReviewEntries — записи раунда, которые решает пользователь
// (workspace.MatchArtifactReviewers); автор раунда решает свой раунд всегда.
func (d *desktopAPI) desktopReviewEntries(ctx context.Context, userID string, round workspace.ArtifactReview) []string {
	users, err := d.store.ListUsers(ctx)
	if err != nil {
		users = nil
	}
	entries := workspace.MatchArtifactReviewers(userID, users, nil, round.Reviewers)
	if len(entries) == 0 && round.RequestedBy == userID && userID != "kernel-internal" {
		entries = []string{workspace.ArtifactRequestedByKey}
	}
	return entries
}

// desktopArtifactActionState — состояние согласования по решению (для
// ответа без поверхности ревью).
func desktopArtifactActionState(action string) string {
	switch action {
	case "approve":
		return "approved"
	case "reject":
		return "rejected"
	default:
		return "pending"
	}
}

// desktopArtifactCreateStore — создание артефактов; *workspace.Store его
// предоставляет. Без него команда отвечает честной ошибкой.
type desktopArtifactCreateStore interface {
	CreateArtifact(context.Context, *workspace.Artifact) error
}

// desktopArtifactDeleter — удаление артефактов с защитой ссылок манифестов
// скиллов (workspace.Store: DeleteArtifact + ArtifactReferencedBy).
type desktopArtifactDeleter interface {
	DeleteArtifact(ctx context.Context, id string) error
	ArtifactReferencedBy(ctx context.Context, artifactID string) ([]string, error)
}

// desktopArtifactEditor — правка артефактов (жизненный цикл редакций
// workspace: правка тела и мета-правки).
type desktopArtifactEditor interface {
	SaveArtifactEdit(ctx context.Context, artifact workspace.Artifact) error
	SaveArtifactNewVersion(ctx context.Context, artifact workspace.Artifact) error
	UpdateArtifactMeta(ctx context.Context, artifact workspace.Artifact) error
}

// registerDesktopArtifactCreateRoute: POST /v1/desktop/artifacts — создание
// артефакта из файла (вложение к сообщению агента). Правила — как у
// POST /v1/workspace/artifacts: создание человеком само по себе согласование.
