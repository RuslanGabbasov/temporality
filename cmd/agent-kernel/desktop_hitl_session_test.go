package main

// Связь запроса к человеку с рабочей сессией (docs/worksession-improvments.md
// §5.2): каждый запрос несёт свою сессию, чтобы человек понимал, к КАКОЙ
// работе относится вопрос. Выводится по связям сессии одним запросом.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

// fakeSessionLinkStore отдаёт готовое соответствие «запрос → сессия».
type fakeSessionLinkStore struct {
	byRequest map[string]workspace.HumanRequestSession
	calls     int
}

func (f *fakeSessionLinkStore) ListHumanRequestSessions(_ context.Context, ids []string) (map[string]workspace.HumanRequestSession, error) {
	f.calls++
	out := map[string]workspace.HumanRequestSession{}
	for _, id := range ids {
		if session, ok := f.byRequest[id]; ok {
			out[id] = session
		}
	}
	return out, nil
}

func TestAttachHitlSessions(t *testing.T) {
	store := &fakeSessionLinkStore{byRequest: map[string]workspace.HumanRequestSession{
		"hreq-1": {RequestID: "hreq-1", SessionID: "wsess-sync", Title: "Переработка синхронизации"},
		"hreq-3": {RequestID: "hreq-3", SessionID: "wsess-defect", Title: "Сложный дефект"},
	}}
	rows := []desktopHitlRequestCtx{
		{Request: desktopHitlRequest{ID: "hreq-1"}},
		{Request: desktopHitlRequest{ID: "hreq-2"}},
		{Request: desktopHitlRequest{ID: "hreq-3"}},
	}

	attachHitlSessions(context.Background(), store, rows)

	require.Equal(t, 1, store.calls, "сессии всех запросов — одним запросом, без N+1")
	require.Equal(t, "wsess-sync", rows[0].Request.SessionID)
	require.Equal(t, "Переработка синхронизации", rows[0].Request.SessionTitle)
	require.Empty(t, rows[1].Request.SessionID, "запрос вне сессии остаётся без неё, но виден")
	require.Equal(t, "wsess-defect", rows[2].Request.SessionID)
}

// Store без поверхности сессий не ломает список: запрос просто без сессии.
func TestAttachHitlSessionsWithoutSurface(t *testing.T) {
	rows := []desktopHitlRequestCtx{{Request: desktopHitlRequest{ID: "hreq-1"}}}
	attachHitlSessions(context.Background(), struct{}{}, rows)
	require.Empty(t, rows[0].Request.SessionID)

	// Пустой список вообще не ходит в store.
	store := &fakeSessionLinkStore{}
	attachHitlSessions(context.Background(), store, nil)
	require.Zero(t, store.calls)
}
