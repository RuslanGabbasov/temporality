package main

// Рабочие сессии (docs/worksession-improvments.md §12 этап 1): сессия —
// долговременный рабочий контекст и общее пространство команды. Фейковый store
// + реальный RBAC-гейт, как в projectrepositories_test.go.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

type fakeWorkSessionStore struct {
	mu       sync.Mutex
	sessions map[string]workspace.WorkSession
	order    []string
	members  map[string][]workspace.SessionMember
}

func newFakeWorkSessionStore() *fakeWorkSessionStore {
	return &fakeWorkSessionStore{sessions: map[string]workspace.WorkSession{}, members: map[string][]workspace.SessionMember{}}
}

func (f *fakeWorkSessionStore) AddWorkSessionMember(_ context.Context, member workspace.SessionMember) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	member.AddedAt = time.Now().UTC()
	if member.Role != workspace.SessionMemberOwner {
		member.Role = workspace.SessionMemberMember
	}
	existing := f.members[member.SessionID]
	for i := range existing {
		if existing[i].UserID == member.UserID {
			existing[i] = member
			f.members[member.SessionID] = existing
			return nil
		}
	}
	f.members[member.SessionID] = append(existing, member)
	return nil
}

func (f *fakeWorkSessionStore) RemoveWorkSessionMember(_ context.Context, sessionID, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	kept := []workspace.SessionMember{}
	for _, member := range f.members[sessionID] {
		if member.UserID != userID {
			kept = append(kept, member)
		}
	}
	f.members[sessionID] = kept
	return nil
}

func (f *fakeWorkSessionStore) ListWorkSessionMembers(_ context.Context, sessionID string) ([]workspace.SessionMember, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]workspace.SessionMember{}, f.members[sessionID]...), nil
}

func (f *fakeWorkSessionStore) CreateWorkSession(_ context.Context, session *workspace.WorkSession) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.TrimSpace(session.Title) == "" {
		return context.Canceled
	}
	now := time.Now().UTC()
	session.CreatedAt, session.UpdatedAt, session.LastActivityAt = now, now, now
	session.Title = strings.TrimSpace(session.Title)
	f.sessions[session.ID] = *session
	f.order = append([]string{session.ID}, f.order...)
	return nil
}

func (f *fakeWorkSessionStore) GetWorkSession(_ context.Context, id string) (*workspace.WorkSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	session, ok := f.sessions[id]
	if !ok {
		return nil, workspace.ErrNotFound
	}
	return &session, nil
}

func (f *fakeWorkSessionStore) ListWorkSessions(_ context.Context, filter workspace.WorkSessionFilter) ([]workspace.WorkSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkSession{}
	for _, id := range f.order {
		session, ok := f.sessions[id]
		if !ok {
			continue
		}
		if filter.ProjectID != "" && session.ProjectID != filter.ProjectID {
			continue
		}
		if filter.Archived != (session.ArchivedAt != nil) {
			continue
		}
		if filter.Query != "" &&
			!strings.Contains(strings.ToLower(session.Title), strings.ToLower(filter.Query)) &&
			!strings.Contains(strings.ToLower(session.Description), strings.ToLower(filter.Query)) {
			continue
		}
		out = append(out, session)
	}
	return out, nil
}

func (f *fakeWorkSessionStore) UpdateWorkSession(_ context.Context, session *workspace.WorkSession) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	existing, ok := f.sessions[session.ID]
	if !ok {
		return workspace.ErrNotFound
	}
	session.UpdatedAt = time.Now().UTC()
	session.LastActivityAt = session.UpdatedAt
	session.Links = existing.Links
	f.sessions[session.ID] = *session
	return nil
}

func (f *fakeWorkSessionStore) ArchiveWorkSession(_ context.Context, id string, archived bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	session, ok := f.sessions[id]
	if !ok {
		return workspace.ErrNotFound
	}
	if archived {
		now := time.Now().UTC()
		session.ArchivedAt = &now
	} else {
		session.ArchivedAt = nil
	}
	f.sessions[id] = session
	return nil
}

func (f *fakeWorkSessionStore) DeleteWorkSession(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.sessions[id]; !ok {
		return workspace.ErrNotFound
	}
	delete(f.sessions, id)
	kept := f.order[:0]
	for _, existing := range f.order {
		if existing != id {
			kept = append(kept, existing)
		}
	}
	f.order = kept
	return nil
}

func (f *fakeWorkSessionStore) TouchWorkSession(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	session, ok := f.sessions[id]
	if !ok {
		return nil
	}
	session.LastActivityAt = time.Now().UTC()
	f.sessions[id] = session
	return nil
}

func (f *fakeWorkSessionStore) SetWorkSessionSummary(_ context.Context, id, summary string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	session, ok := f.sessions[id]
	if !ok {
		return workspace.ErrNotFound
	}
	session.LastChangeSummary = summary
	f.sessions[id] = session
	return nil
}

func (f *fakeWorkSessionStore) AddWorkSessionLink(_ context.Context, link workspace.SessionLink) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	session, ok := f.sessions[link.SessionID]
	if !ok {
		return workspace.ErrNotFound
	}
	if !workspace.ValidSessionLinkKind(link.Kind) {
		return workspace.ErrNotFound
	}
	for _, existing := range session.Links {
		if existing.Kind == link.Kind && existing.RefID == link.RefID {
			return nil
		}
	}
	link.AddedAt = time.Now().UTC()
	session.Links = append(session.Links, link)
	f.sessions[link.SessionID] = session
	return nil
}

func (f *fakeWorkSessionStore) RemoveWorkSessionLink(_ context.Context, sessionID, kind, refID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	session, ok := f.sessions[sessionID]
	if !ok {
		return workspace.ErrNotFound
	}
	kept := session.Links[:0]
	for _, link := range session.Links {
		if !(link.Kind == kind && link.RefID == refID) {
			kept = append(kept, link)
		}
	}
	session.Links = kept
	f.sessions[sessionID] = session
	return nil
}

func (f *fakeWorkSessionStore) ListSessionsByLink(_ context.Context, kind, refID string) ([]workspace.WorkSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkSession{}
	for _, id := range f.order {
		session := f.sessions[id]
		for _, link := range session.Links {
			if link.Kind == kind && link.RefID == refID {
				out = append(out, session)
				break
			}
		}
	}
	return out, nil
}

func newWorkSessionServer(t *testing.T, store workSessionStore) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nwritertoken:writer:writer:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterWorkSessionRoutes(mux, gate, store)
	return httptest.NewServer(gate.Authenticate(mux))
}

func sessionCall(t *testing.T, method, url, token, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(method, url, strings.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	var out strings.Builder
	_, _ = copyInto(&out, response.Body)
	return response.StatusCode, out.String()
}

func copyInto(dst *strings.Builder, src interface{ Read([]byte) (int, error) }) (int, error) {
	buffer := make([]byte, 4096)
	total := 0
	for {
		n, err := src.Read(buffer)
		if n > 0 {
			dst.Write(buffer[:n])
			total += n
		}
		if err != nil {
			if err.Error() == "EOF" {
				return total, nil
			}
			return total, err
		}
	}
}

func TestWorkSessionCreateListAndSearch(t *testing.T) {
	store := newFakeWorkSessionStore()
	server := newWorkSessionServer(t, store)
	defer server.Close()
	base := server.URL + "/v1/workspace/sessions"

	status, body := sessionCall(t, "POST", base, "writertoken",
		`{"title":"Переработка синхронизации","description":"разбираем очередь изменений","project_id":"omni"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Session workspace.WorkSession `json:"session"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.Equal(t, "Переработка синхронизации", created.Session.Title)
	require.Equal(t, "omni", created.Session.ProjectID)

	// Самостоятельная сессия — без проекта: исследование тоже работа (§2.1).
	status, body = sessionCall(t, "POST", base, "writertoken", `{"title":"Разбор заметок по архитектуре"}`)
	require.Equal(t, 201, status, body)

	status, body = sessionCall(t, "GET", base, "readertoken", "")
	require.Equal(t, 200, status, body)
	var listed struct {
		Sessions []workspace.WorkSession `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &listed))
	require.Len(t, listed.Sessions, 2)

	// Поиск и быстрый переход (§3.1) по названию и описанию.
	status, body = sessionCall(t, "GET", base+"?q=синхронизации", "readertoken", "")
	require.Equal(t, 200, status)
	require.NoError(t, json.Unmarshal([]byte(body), &listed))
	require.Len(t, listed.Sessions, 1)

	// Пустое название не принимается.
	status, _ = sessionCall(t, "POST", base, "writertoken", `{"title":"   "}`)
	require.Equal(t, 422, status)
}

func TestWorkSessionArchiveHidesFromActiveList(t *testing.T) {
	store := newFakeWorkSessionStore()
	server := newWorkSessionServer(t, store)
	defer server.Close()
	base := server.URL + "/v1/workspace/sessions"

	_, body := sessionCall(t, "POST", base, "writertoken", `{"title":"Временная сессия"}`)
	var created struct {
		Session workspace.WorkSession `json:"session"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Session.ID

	status, body := sessionCall(t, "PATCH", base+"/"+id, "writertoken", `{"archived":true}`)
	require.Equal(t, 200, status, body)

	var listed struct {
		Sessions []workspace.WorkSession `json:"sessions"`
	}
	_, body = sessionCall(t, "GET", base, "readertoken", "")
	require.NoError(t, json.Unmarshal([]byte(body), &listed))
	require.Empty(t, listed.Sessions, "архивная сессия уходит из активного списка")

	_, body = sessionCall(t, "GET", base+"?archived=true", "readertoken", "")
	require.NoError(t, json.Unmarshal([]byte(body), &listed))
	require.Len(t, listed.Sessions, 1)
	require.NotNil(t, listed.Sessions[0].ArchivedAt)
}

// В одной сессии несколько диалогов и work items (§2.1, §12 этап 1).
func TestWorkSessionHoldsSeveralDialogsAndTasks(t *testing.T) {
	store := newFakeWorkSessionStore()
	server := newWorkSessionServer(t, store)
	defer server.Close()
	base := server.URL + "/v1/workspace/sessions"

	_, body := sessionCall(t, "POST", base, "writertoken", `{"title":"Сложный дефект","project_id":"omni"}`)
	var created struct {
		Session workspace.WorkSession `json:"session"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Session.ID

	status, body := sessionCall(t, "POST", base+"/"+id+"/links", "writertoken", `{"kind":"dialog","ref_id":"at-1"}`)
	require.Equal(t, 200, status, body)
	status, _ = sessionCall(t, "POST", base+"/"+id+"/links", "writertoken", `{"kind":"dialog","ref_id":"at-2"}`)
	require.Equal(t, 200, status)
	status, _ = sessionCall(t, "POST", base+"/"+id+"/links", "writertoken", `{"kind":"task","ref_id":"task-9"}`)
	require.Equal(t, 200, status)
	// Повторная связь не ошибка: двое могут добавить один диалог.
	status, _ = sessionCall(t, "POST", base+"/"+id+"/links", "writertoken", `{"kind":"dialog","ref_id":"at-1"}`)
	require.Equal(t, 200, status)

	status, body = sessionCall(t, "GET", base+"/"+id, "readertoken", "")
	require.Equal(t, 200, status, body)
	var full struct {
		Session workspace.WorkSession `json:"session"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &full))
	require.Len(t, full.Session.Links, 3)

	// Чужой вид связи не принимается молча.
	status, _ = sessionCall(t, "POST", base+"/"+id+"/links", "writertoken", `{"kind":"unknown","ref_id":"x"}`)
	require.Equal(t, 422, status)

	// Один и тот же диалог находится в своей сессии (§2.3).
	status, body = sessionCall(t, "GET", base+"/by-link?kind=dialog&ref_id=at-1", "readertoken", "")
	require.Equal(t, 200, status, body)
	var found struct {
		Sessions []workspace.WorkSession `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &found))
	require.Len(t, found.Sessions, 1)
	require.Equal(t, id, found.Sessions[0].ID)

	// Связь убирается.
	status, _ = sessionCall(t, "DELETE", base+"/"+id+"/links?kind=dialog&ref_id=at-2", "writertoken", "")
	require.Equal(t, 200, status)
	_, body = sessionCall(t, "GET", base+"/"+id, "readertoken", "")
	require.NoError(t, json.Unmarshal([]byte(body), &full))
	require.Len(t, full.Session.Links, 2)
}

func TestWorkSessionReaderCannotMutate(t *testing.T) {
	store := newFakeWorkSessionStore()
	server := newWorkSessionServer(t, store)
	defer server.Close()
	base := server.URL + "/v1/workspace/sessions"

	status, _ := sessionCall(t, "GET", base, "readertoken", "")
	require.Equal(t, 200, status)
	status, _ = sessionCall(t, "POST", base, "readertoken", `{"title":"нельзя"}`)
	require.Equal(t, 403, status, "читатель не заводит общие сессии")
}

func TestWorkSessionDeleteAndMissing(t *testing.T) {
	store := newFakeWorkSessionStore()
	server := newWorkSessionServer(t, store)
	defer server.Close()
	base := server.URL + "/v1/workspace/sessions"

	_, body := sessionCall(t, "POST", base, "writertoken", `{"title":"Уходящая"}`)
	var created struct {
		Session workspace.WorkSession `json:"session"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Session.ID

	status, _ := sessionCall(t, "DELETE", base+"/"+id, "writertoken", "")
	require.Equal(t, 200, status)
	status, _ = sessionCall(t, "GET", base+"/"+id, "readertoken", "")
	require.Equal(t, 404, status, "удалённой сессии больше нет")
}

// Несколько участников работают в одной сессии (§2.2, §13 «Сессии»).
func TestWorkSessionHasSeveralMembers(t *testing.T) {
	store := newFakeWorkSessionStore()
	server := newWorkSessionServer(t, store)
	defer server.Close()
	base := server.URL + "/v1/workspace/sessions"

	_, body := sessionCall(t, "POST", base, "writertoken", `{"title":"Общая работа","project_id":"omni"}`)
	var created struct {
		Session workspace.WorkSession `json:"session"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Session.ID

	// Создатель сессии сразу её участник и владелец.
	status, body := sessionCall(t, "GET", base+"/"+id+"/members", "readertoken", "")
	require.Equal(t, 200, status, body)
	var listed struct {
		Members []workspace.SessionMember `json:"members"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &listed))
	require.Len(t, listed.Members, 1, "автор сессии участвует в ней с первой секунды")
	require.Equal(t, workspace.SessionMemberOwner, listed.Members[0].Role)

	// В сессию добавляют коллег — их может быть несколько.
	status, _ = sessionCall(t, "POST", base+"/"+id+"/members", "writertoken", `{"user_id":"maria"}`)
	require.Equal(t, 200, status)
	status, _ = sessionCall(t, "POST", base+"/"+id+"/members", "writertoken", `{"user_id":"petr"}`)
	require.Equal(t, 200, status)
	// Повторное добавление не ошибка и не понижает владельца.
	status, _ = sessionCall(t, "POST", base+"/"+id+"/members", "writertoken", `{"user_id":"writer"}`)
	require.Equal(t, 200, status)

	_, body = sessionCall(t, "GET", base+"/"+id+"/members", "readertoken", "")
	require.NoError(t, json.Unmarshal([]byte(body), &listed))
	require.Len(t, listed.Members, 3)

	// Читатель не распоряжается составом сессии.
	status, _ = sessionCall(t, "POST", base+"/"+id+"/members", "readertoken", `{"user_id":"anna"}`)
	require.Equal(t, 403, status)

	// Участника можно убрать.
	status, _ = sessionCall(t, "DELETE", base+"/"+id+"/members?user_id=petr", "writertoken", "")
	require.Equal(t, 200, status)
	_, body = sessionCall(t, "GET", base+"/"+id+"/members", "readertoken", "")
	require.NoError(t, json.Unmarshal([]byte(body), &listed))
	require.Len(t, listed.Members, 2)

	status, _ = sessionCall(t, "POST", base+"/"+id+"/members", "writertoken", `{"user_id":"  "}`)
	require.Equal(t, 422, status, "пустой участник не принимается")
}
