package main

// Тесты артефактов Desktop-протокола (§6.4): список, версии, согласование
// (approve/reject/request_changes) и конфликты повторного решения.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

func desktopSeedArtifacts(t *testing.T, store *desktopTestStore) {
	t.Helper()
	base := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	store.artifacts["art-1"] = &workspace.Artifact{
		ID: "art-1", Title: "Отчёт за неделю", Description: "сводка", Kind: workspace.ArtifactKindWork,
		Status: workspace.ArtifactDraft, Version: 2, MimeType: "text/markdown", SizeBytes: 42,
		Content:    "# Отчёт за неделю\n\nСодержимое отчёта.",
		OriginType: "agent", OriginRun: "run-1",
		CreatedAt: base, UpdatedAt: base,
	}
	store.versions["art-1"] = []workspace.ArtifactVersion{
		{Version: 2, Title: "Отчёт за неделю", Description: "вторая версия", ContentHash: "h2", Status: "draft", CreatedAt: base},
		{Version: 1, Title: "Отчёт за неделю", Description: "первая версия", ContentHash: "h1", Status: "approved", CreatedAt: base.Add(-time.Hour)},
	}
	store.artifacts["art-2"] = &workspace.Artifact{
		ID: "art-2", Title: "Справочник", Kind: workspace.ArtifactKindReference,
		Status: workspace.ArtifactApproved, Version: 1,
		OriginType: "human", OriginUser: "alice",
		CreatedAt: base, UpdatedAt: base,
	}
	store.artifacts["art-3"] = &workspace.Artifact{
		ID: "art-3", Title: "План работ", Kind: workspace.ArtifactKindWork,
		Status: workspace.ArtifactInReview, Version: 1,
		OriginType: "agent", OriginRun: "run-2",
		CreatedAt: base, UpdatedAt: base,
	}
	// Открытый раунд ревью по art-3.
	store.reviews["rev-3"] = &workspace.ArtifactReview{
		ID: "rev-3", ArtifactID: "art-3", ArtifactVersion: 1,
		Reviewers: []string{"alice"}, Mode: "any", Status: "open",
		RequestedBy: "bob", RequestedAt: base,
		Decisions: map[string]workspace.ReviewDecision{},
	}
	store.artifacts["art-4"] = &workspace.Artifact{
		ID: "art-4", Title: "Устаревшее", Kind: workspace.ArtifactKindReference,
		Status: workspace.ArtifactDeprecated, Version: 3,
		CreatedAt: base, UpdatedAt: base,
	}
	store.artifacts["art-5"] = &workspace.Artifact{
		ID: "art-5", Title: "Отклонённый план", Kind: workspace.ArtifactKindWork,
		Status: workspace.ArtifactRejected, Version: 1,
		CreatedAt: base, UpdatedAt: base,
	}
}

func TestDesktopArtifactsList(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	server := newDesktopTestServer(t, store, "")

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/artifacts")
	require.Equal(t, 200, status, body)

	var payload struct {
		Artifacts []desktopArtifact `json:"artifacts"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))

	byID := map[string]desktopArtifact{}
	for _, artifact := range payload.Artifacts {
		byID[artifact.ID] = artifact
	}
	require.Len(t, byID, 5)

	first := byID["art-1"]
	require.Equal(t, "report", first.Kind, "work → report")
	require.Equal(t, "pending", first.ReviewState, "draft → pending")
	require.Equal(t, "v2", first.CurrentVersion, "current_version — id версии формы протокола")
	require.Equal(t, "run-1", first.AgentTaskID)
	require.Equal(t, "run-1", first.CreatedBy)
	require.Equal(t, "text/markdown", first.MimeType)
	require.NotNil(t, first.SizeBytes)
	require.NotNil(t, first.Versions)
	for _, version := range first.Versions {
		require.NotEmpty(t, version.ID, "у версии должен быть id")
	}

	require.Equal(t, "document", byID["art-2"].Kind, "reference → document")
	require.Empty(t, byID["art-1"].Content, "список артефактов не тащит контент")
	require.Equal(t, "approved", byID["art-2"].ReviewState)
	require.Equal(t, "alice", byID["art-2"].CreatedBy)
	require.Equal(t, "pending", byID["art-3"].ReviewState, "in_review → pending")
	require.Equal(t, "rejected", byID["art-4"].ReviewState, "deprecated → rejected")
}

func TestDesktopArtifactGetWithVersions(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	server := newDesktopTestServer(t, store, "")

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/artifacts/art-1")
	require.Equal(t, 200, status, body)

	var payload struct {
		Artifact desktopArtifact `json:"artifact"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Len(t, payload.Artifact.Versions, 2)
	require.Equal(t, 2, payload.Artifact.Versions[0].Version, "новые версии первыми")
	require.Equal(t, "h2", payload.Artifact.Versions[0].Hash)
	require.Equal(t, "вторая версия", payload.Artifact.Versions[0].Summary)
	require.Equal(t, 1, payload.Artifact.Versions[1].Version)
	require.Equal(t, "# Отчёт за неделю\n\nСодержимое отчёта.", payload.Artifact.Content,
		"GET по id отдаёт тело документа для предпросмотра")

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/artifacts/nope")
	require.Equal(t, 404, status, body)
}

func TestDesktopArtifactEditDraft(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	server := newDesktopTestServer(t, store, "")

	// Черновик правится на месте, новые версии не появляются.
	status, body := desktopPatch(t, server, "alicetoken", "/v1/desktop/artifacts/art-1",
		`{"content":"# Новая версия отчёта"}`)
	require.Equal(t, 200, status, body)
	var payload struct {
		Artifact desktopArtifact `json:"artifact"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Equal(t, "# Новая версия отчёта", payload.Artifact.Content)
	require.Len(t, payload.Artifact.Versions, 2, "правка черновика не открывает редакцию")

	// Валидация: пустой заголовок и пустая команда.
	status, _ = desktopPatch(t, server, "alicetoken", "/v1/desktop/artifacts/art-1", `{"title":"  "}`)
	require.Equal(t, 422, status)
	status, _ = desktopPatch(t, server, "alicetoken", "/v1/desktop/artifacts/art-1", `{}`)
	require.Equal(t, 422, status)
}

func TestDesktopArtifactEditApprovedOpensRevision(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	server := newDesktopTestServer(t, store, "")

	// Правка approved → новая редакция (draft v+1), живая версия остаётся.
	status, body := desktopPatch(t, server, "alicetoken", "/v1/desktop/artifacts/art-2",
		`{"content":"# Ревизия справочника"}`)
	require.Equal(t, 200, status, body)
	var payload struct {
		Artifact desktopArtifact `json:"artifact"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Len(t, payload.Artifact.Versions, 1)
	require.Equal(t, 2, payload.Artifact.Versions[0].Version)
	require.Equal(t, "draft", payload.Artifact.Versions[0].Status)
	require.Equal(t, "# Ревизия справочника", payload.Artifact.Versions[0].Content)
	require.Equal(t, "pending", payload.Artifact.ReviewState, "открытая ревизия ждёт решения")
}

func TestDesktopArtifactEditMetaAndLocks(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	server := newDesktopTestServer(t, store, "")

	// Мета-правка не открывает редакцию ни в каком статусе.
	status, body := desktopPatch(t, server, "alicetoken", "/v1/desktop/artifacts/art-2",
		`{"title":"Справочник v2"}`)
	require.Equal(t, 200, status, body)
	var payload struct {
		Artifact desktopArtifact `json:"artifact"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Equal(t, "Справочник v2", payload.Artifact.Title)
	require.Empty(t, payload.Artifact.Versions)
	require.Equal(t, "approved", payload.Artifact.ReviewState)

	// В ревью тело заблокировано (409), как и в web-версии.
	status, _ = desktopPatch(t, server, "alicetoken", "/v1/desktop/artifacts/art-3", `{"content":"x"}`)
	require.Equal(t, 409, status)

	status, _ = desktopPatch(t, server, "alicetoken", "/v1/desktop/artifacts/nope", `{"content":"x"}`)
	require.Equal(t, 404, status)
}

func TestDesktopArtifactReviewApprove(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	server := newDesktopTestServer(t, store, "")

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/artifacts/art-1/review",
		`{"artifact_id":"art-1","version":2,"action":"approve","comment":"все верно"}`)
	require.Equal(t, 200, status, body)

	var payload struct {
		Artifact desktopArtifact `json:"artifact"`
		ReviewID string          `json:"review_id"`
		Action   string          `json:"action"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Equal(t, "approve", payload.Action)
	require.NotEmpty(t, payload.ReviewID)
	require.Equal(t, "approved", payload.Artifact.ReviewState)
	require.Equal(t, workspace.ArtifactApproved, store.artifacts["art-1"].Status)

	// Раунд ревью закрыт решением пользователя.
	review := store.reviews[payload.ReviewID]
	require.NotNil(t, review)
	require.Equal(t, "approved", review.Status)
	require.Equal(t, "alice", review.ResolvedBy)
	require.Equal(t, "approve", review.Decisions["alice"].Decision)
	require.Equal(t, "все верно", review.Decisions["alice"].Comment)

	require.Len(t, store.auditsBy(workspace.AuditArtifactReviewApproved), 1)
	_, ok := server.outbox.find("artifact.reviewed")
	require.True(t, ok)
}

func TestDesktopArtifactReviewReject(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	server := newDesktopTestServer(t, store, "")

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/artifacts/art-1/review",
		`{"action":"reject","comment":"переделать"}`)
	require.Equal(t, 200, status, body)

	require.Equal(t, workspace.ArtifactRejected, store.artifacts["art-1"].Status)
	require.Len(t, store.auditsBy(workspace.AuditArtifactReviewRejected), 1)

	var payload struct {
		Artifact desktopArtifact `json:"artifact"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Equal(t, "rejected", payload.Artifact.ReviewState)
}

func TestDesktopArtifactReviewRequestChangesReturnsDraft(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	server := newDesktopTestServer(t, store, "")

	// Открытый раунд: request_changes снимает его и возвращает черновик.
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/artifacts/art-3/review",
		`{"action":"request_changes","comment":"добавь раздел рисков"}`)
	require.Equal(t, 200, status, body)

	require.Equal(t, workspace.ArtifactDraft, store.artifacts["art-3"].Status, "возврат в draft")
	require.Equal(t, "cancelled", store.reviews["rev-3"].Status, "раунд снят, не отклонён")
	require.Len(t, store.auditsBy("artifact.review.changes_requested"), 1)

	var payload struct {
		Artifact desktopArtifact `json:"artifact"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Equal(t, "pending", payload.Artifact.ReviewState)

	// Отклонённый артефакт тоже возвращается в черновик.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/artifacts/art-5/review",
		`{"action":"request_changes"}`)
	require.Equal(t, 200, status, body)
	require.Equal(t, workspace.ArtifactDraft, store.artifacts["art-5"].Status)

	// Утверждённый артефакт отправить на доработку через раунд нельзя.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/artifacts/art-2/review",
		`{"action":"request_changes"}`)
	require.Equal(t, 409, status, body)
}

func TestDesktopArtifactReviewRepeatIsConflict(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	server := newDesktopTestServer(t, store, "")

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/artifacts/art-1/review", `{"action":"approve"}`)
	require.Equal(t, 200, status, body)

	// Инвариант: повторное решение по закрытому запросу → 409.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/artifacts/art-1/review", `{"action":"approve"}`)
	require.Equal(t, 409, status, body)
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/artifacts/art-1/review", `{"action":"reject"}`)
	require.Equal(t, 409, status, body)
}

func TestDesktopArtifactReviewValidationAndAccess(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	server := newDesktopTestServer(t, store, "")

	// Неизвестное действие.
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/artifacts/art-1/review", `{"action":"merge"}`)
	require.Equal(t, 422, status, body)

	// Устаревшая версия — конфликт.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/artifacts/art-1/review",
		`{"action":"approve","version":1}`)
	require.Equal(t, 409, status, body)

	// Несуществующий артефакт.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/artifacts/nope/review", `{"action":"approve"}`)
	require.Equal(t, 404, status, body)

	// Читатель согласовывать не может.
	status, _ = desktopPost(t, server, "readertoken", "/v1/desktop/artifacts/art-1/review", `{"action":"approve"}`)
	require.Equal(t, 403, status)
}

// ---- DELETE /v1/desktop/artifacts/{id} (§3.2 редизайна UX) ----

func TestDesktopArtifactDelete(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	server := newDesktopTestServer(t, store, "")

	status, body := desktopDelete(t, server, "alicetoken", "/v1/desktop/artifacts/art-1")
	require.Equal(t, 200, status, body)
	require.JSONEq(t, `{"deleted":true}`, body)

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/artifacts/art-1")
	require.Equal(t, 404, status, body, "удалённый артефакт не читается")
	require.Empty(t, store.versions["art-1"], "версии уходят каскадом")
	require.Len(t, store.auditsBy(workspace.AuditArtifactDeleted), 1)
	_, ok := server.outbox.find("artifact.deleted")
	require.True(t, ok, "клиенты получают событие artifact.deleted")
}

func TestDesktopArtifactDeleteRepeatAndUnknown(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	server := newDesktopTestServer(t, store, "")

	status, _ := desktopDelete(t, server, "alicetoken", "/v1/desktop/artifacts/art-1")
	require.Equal(t, 200, status)

	// Повтор и неизвестный id — 404, как у DELETE /v1/workspace/artifacts.
	status, body := desktopDelete(t, server, "alicetoken", "/v1/desktop/artifacts/art-1")
	require.Equal(t, 404, status, body)
	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/artifacts/nope")
	require.Equal(t, 404, status, body)
}

func TestDesktopArtifactDeleteSkillReferenceConflict(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	store.artifactRefs["art-2"] = []string{"skill-1"}
	server := newDesktopTestServer(t, store, "")

	// Артефакт из манифеста скилла несущий: удаление блокируется (409).
	status, body := desktopDelete(t, server, "alicetoken", "/v1/desktop/artifacts/art-2")
	require.Equal(t, 409, status, body)
	require.Contains(t, body, "skill-1")
	require.NotNil(t, store.artifacts["art-2"], "артефакт цел")
}

func TestDesktopArtifactDeleteAccess(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedArtifacts(t, store)
	server := newDesktopTestServer(t, store, "")

	// Читатель — только чтение.
	status, body := desktopDelete(t, server, "readertoken", "/v1/desktop/artifacts/art-1")
	require.Equal(t, 403, status, body)
	require.NotNil(t, store.artifacts["art-1"], "без права записи артефакт цел")

	// Роль desktop-поверхности — writer: писатель удаляет.
	status, body = desktopDelete(t, server, "bobtoken", "/v1/desktop/artifacts/art-1")
	require.Equal(t, 200, status, body)
	require.Nil(t, store.artifacts["art-1"])
}
