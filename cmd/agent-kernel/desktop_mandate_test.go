package main

// Тесты мандатов Desktop-протокола (§9 Budget of Autonomy): выдача с
// проверкой наследования, сужение, отзыв с событием mandate.changed,
// self-scope, срок действия; точечные сценарии HITL grant/revoke_permission
// создают и отзывают мандат (desktop_hitl.go → desktop_mandate.go).

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// desktopMandateTestStore — desktopTestStore + поверхность мандатов
// (workspace/desktopmandate.go).
type desktopMandateTestStore struct {
	*desktopTestStore
	mandateMu sync.Mutex
	mandates  map[string]*workspace.Mandate
}

var _ desktopStore = (*desktopMandateTestStore)(nil)

// GetWorkSession — рабочая сессия (§12 этап 1): фейк отвечает «не найдено»,
// git-активность сессии в этих тестах не проверяется.
func (*desktopMandateTestStore) GetWorkSession(context.Context, string) (*workspace.WorkSession, error) {
	return nil, workspace.ErrNotFound
}
var _ desktopMandateStore = (*desktopMandateTestStore)(nil)

func newDesktopMandateTestStore() *desktopMandateTestStore {
	return &desktopMandateTestStore{
		desktopTestStore: newDesktopTestStore(),
		mandates:         map[string]*workspace.Mandate{},
	}
}

func (s *desktopMandateTestStore) CreateMandate(_ context.Context, m *workspace.Mandate) error {
	s.mandateMu.Lock()
	defer s.mandateMu.Unlock()
	if m.ID == "" || m.UserID == "" || m.ScopeKind == "" || m.ScopeID == "" {
		return workspace.ErrConflict
	}
	clone := *m
	s.mandates[m.ID] = &clone
	return nil
}

func (s *desktopMandateTestStore) GetMandate(_ context.Context, id string) (workspace.Mandate, error) {
	s.mandateMu.Lock()
	defer s.mandateMu.Unlock()
	m, ok := s.mandates[id]
	if !ok {
		return workspace.Mandate{}, workspace.ErrNotFound
	}
	return *m, nil
}

func (s *desktopMandateTestStore) ListMandates(_ context.Context, userID string, activeOnly bool) ([]workspace.Mandate, error) {
	s.mandateMu.Lock()
	defer s.mandateMu.Unlock()
	now := time.Now().UTC()
	out := []workspace.Mandate{}
	for _, m := range s.mandates {
		if m.UserID != userID {
			continue
		}
		if activeOnly && !m.ActiveAt(now) {
			continue
		}
		out = append(out, *m)
	}
	sortMandates(out)
	return out, nil
}

func (s *desktopMandateTestStore) RevokeMandate(_ context.Context, id string, at time.Time) (bool, error) {
	s.mandateMu.Lock()
	defer s.mandateMu.Unlock()
	m, ok := s.mandates[id]
	if !ok {
		return false, workspace.ErrNotFound
	}
	if m.RevokedAt != nil {
		return false, nil
	}
	m.RevokedAt = &at
	return true, nil
}

func (s *desktopMandateTestStore) NarrowMandate(_ context.Context, id string, limits map[string]any) error {
	s.mandateMu.Lock()
	defer s.mandateMu.Unlock()
	m, ok := s.mandates[id]
	if !ok {
		return workspace.ErrNotFound
	}
	m.Limits = limits
	return nil
}

// NarrowMandateUntil — сужение лимитов и (опционально) срока (§7.2): срок
// только сокращается.
func (s *desktopMandateTestStore) NarrowMandateUntil(_ context.Context, id string, limits map[string]any, expiresAt *time.Time) error {
	s.mandateMu.Lock()
	defer s.mandateMu.Unlock()
	m, ok := s.mandates[id]
	if !ok {
		return workspace.ErrNotFound
	}
	m.Limits = limits
	if expiresAt != nil && (m.ExpiresAt == nil || expiresAt.Before(*m.ExpiresAt)) {
		m.ExpiresAt = expiresAt
	}
	return nil
}

// TransitionMandate — детерминированный жизненный цикл (§6.3).
func (s *desktopMandateTestStore) TransitionMandate(_ context.Context, id, to string, at time.Time) (bool, error) {
	s.mandateMu.Lock()
	defer s.mandateMu.Unlock()
	m, ok := s.mandates[id]
	if !ok {
		return false, workspace.ErrNotFound
	}
	if m.Status == to || !workspace.MandateTransitionAllowed(m.Status, to) {
		return false, nil
	}
	m.Status = to
	if to == workspace.MandateStatusRevoked {
		now := at
		m.RevokedAt = &now
	}
	return true, nil
}

func (s *desktopMandateTestStore) seedMandate(m workspace.Mandate) {
	s.mandateMu.Lock()
	defer s.mandateMu.Unlock()
	clone := m
	s.mandates[m.ID] = &clone
}

func sortMandates(mandates []workspace.Mandate) {
	for i := 1; i < len(mandates); i++ {
		for j := i; j > 0 && mandates[j].CreatedAt.After(mandates[j-1].CreatedAt); j-- {
			mandates[j], mandates[j-1] = mandates[j-1], mandates[j]
		}
	}
}

// newDesktopMandateTestServer — сервер с HITL- и мандат-роутами; bob здесь
// оператор (иначе self-scope чужих мандатов не проверить через gate).
func newDesktopMandateTestServer(t *testing.T, store *desktopMandateTestStore) *desktopTestServer {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nalicetoken:alice:operator:*\nbobtoken:bob:operator:*")
	require.NoError(t, err)
	outbox := &desktopTestOutbox{}
	d := &desktopAPI{
		store:  store,
		events: outbox,
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	d.nodes.init()
	mux := http.NewServeMux()
	d.registerDesktopHitlRoutes(mux, gate)
	d.registerDesktopMandateRoutes(mux, gate)
	server := &desktopTestServer{
		Server: httptest.NewServer(gate.Authenticate(mux)),
		api:    d,
		outbox: outbox,
	}
	t.Cleanup(server.Close)
	return server
}

// desktopMandateEventActions — действия событий mandate.changed в порядке эмиссии.
func desktopMandateEventActions(server *desktopTestServer) []string {
	server.outbox.mu.Lock()
	defer server.outbox.mu.Unlock()
	actions := []string{}
	for _, ev := range server.outbox.events {
		if ev.Type != "mandate.changed" {
			continue
		}
		action, _ := ev.Data["action"].(string)
		actions = append(actions, action)
	}
	return actions
}

func desktopMandateFromBody(t *testing.T, body string) desktopMandate {
	t.Helper()
	var payload struct {
		Mandate desktopMandate `json:"mandate"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	return payload.Mandate
}

func TestDesktopMandateIssueAndInheritance(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)

	// Родитель: инструменты, ресурсы-паттерны и бюджет токенов.
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/mandates",
		`{"scope_kind":"agent","scope_id":"agent-1","issued_by":"boss",
		   "limits":{"allowed_tools":["shell","http","db:*"],"allowed_resources":["repo:*"],"max_tokens":1000}}`)
	require.Equal(t, 200, status, body)
	parent := desktopMandateFromBody(t, body)
	require.NotEmpty(t, parent.ID)
	require.Equal(t, "agent", parent.ScopeKind)
	require.Equal(t, "agent-1", parent.ScopeID)
	require.Equal(t, "alice", parent.IssuedBy, "issued_by — пользователь, а не поле тела")
	require.False(t, parent.Revoked)

	// Дочерний ⊆ родительского: подмножества и паттерны проходят.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/mandates",
		`{"scope_kind":"task","scope_id":"task-1","parent_id":"`+parent.ID+`",
		   "limits":{"allowed_tools":["shell","db:orders"],"allowed_resources":["repo:backend"],"max_tokens":500}}`)
	require.Equal(t, 200, status, body)
	child := desktopMandateFromBody(t, body)
	require.Equal(t, parent.ID, child.ParentID)

	// Дочерний шире родителя — 422 с деталями по каждому нарушению.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/mandates",
		`{"scope_kind":"task","scope_id":"task-2","parent_id":"`+parent.ID+`",
		   "limits":{"allowed_tools":["docker"],"max_tokens":2000}}`)
	require.Equal(t, 422, status, body)
	var violations struct {
		Error      string   `json:"error"`
		Violations []string `json:"violations"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &violations))
	require.Contains(t, violations.Error, "child mandate exceeds parent limits")
	require.Len(t, violations.Violations, 2)
	require.Contains(t, violations.Violations[0], "'docker' not permitted")
	require.Contains(t, violations.Violations[1], "max_tokens 2000 exceeds parent 1000")
}

func TestDesktopMandateNarrowOnlyShrinks(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/mandates",
		`{"scope_kind":"workspace","scope_id":"ws-1","limits":{"allowed_tools":["shell","http"],"max_tokens":1000}}`)
	require.Equal(t, 200, status, body)
	mandate := desktopMandateFromBody(t, body)

	// Сужение множеств и бюджета допустимо.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/mandates/"+mandate.ID+"/narrow",
		`{"limits":{"allowed_tools":["shell"],"max_tokens":500}}`)
	require.Equal(t, 200, status, body)
	narrowed := desktopMandateFromBody(t, body)
	require.Equal(t, map[string]any{"allowed_tools": []any{"shell"}, "max_tokens": float64(500)}, narrowed.Limits)

	// Расширение — 422 с деталями: и новое множество, и рост бюджета.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/mandates/"+mandate.ID+"/narrow",
		`{"limits":{"allowed_tools":["docker"],"max_tokens":2000}}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "'docker' not permitted")
	require.Contains(t, body, "max_tokens 2000 exceeds parent 500")

	// Лимиты после отказа не изменились (сужение до [shell], 500 сохранилось).
	current, err := store.GetMandate(nil, mandate.ID)
	require.NoError(t, err)
	require.Equal(t, float64(500), current.Limits["max_tokens"])
	require.Equal(t, []any{"shell"}, current.Limits["allowed_tools"])
}

func TestDesktopMandateRevokeEmitsChangedEvent(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/mandates",
		`{"scope_kind":"agent","scope_id":"agent-1","limits":{"allowed_tools":["shell"]}}`)
	require.Equal(t, 200, status, body)
	mandate := desktopMandateFromBody(t, body)

	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/mandates/"+mandate.ID+"/revoke", "")
	require.Equal(t, 200, status, body)
	revoked := desktopMandateFromBody(t, body)
	require.True(t, revoked.Revoked)
	require.Equal(t, []string{"grant", "revoke"}, desktopMandateEventActions(server))

	// Повторный отзыв идемпотентен и не шлёт второе событие.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/mandates/"+mandate.ID+"/revoke", "")
	require.Equal(t, 200, status, body)
	require.True(t, desktopMandateFromBody(t, body).Revoked)
	require.Equal(t, []string{"grant", "revoke"}, desktopMandateEventActions(server))
}

func TestDesktopMandateListActiveAndSelfScope(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)
	now := time.Now().UTC()
	past := now.Add(-time.Hour)

	store.seedMandate(workspace.Mandate{
		ID: "mand-live", UserID: "alice", ScopeKind: "agent", ScopeID: "agent-1",
		Limits: map[string]any{}, IssuedBy: "alice", CreatedAt: now,
	})
	store.seedMandate(workspace.Mandate{
		ID: "mand-revoked", UserID: "alice", ScopeKind: "agent", ScopeID: "agent-2",
		Limits: map[string]any{}, IssuedBy: "alice", CreatedAt: now.Add(-time.Minute), RevokedAt: &past,
	})
	store.seedMandate(workspace.Mandate{
		ID: "mand-expired", UserID: "alice", ScopeKind: "agent", ScopeID: "agent-3",
		Limits: map[string]any{}, IssuedBy: "alice", CreatedAt: now.Add(-2 * time.Minute), ExpiresAt: &past,
	})

	// Список — только действительные: без отозванных и истёкших.
	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/mandates")
	require.Equal(t, 200, status, body)
	var list struct {
		Mandates []desktopMandate `json:"mandates"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Mandates, 1)
	require.Equal(t, "mand-live", list.Mandates[0].ID)

	// Self-scope: чужие мандаты не видны и закрыты по id.
	status, body = desktopGet(t, server, "bobtoken", "/v1/desktop/mandates")
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Empty(t, list.Mandates)

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/mandates/mand-live")
	require.Equal(t, 200, status, body)
	require.Equal(t, "mand-live", desktopMandateFromBody(t, body).ID)

	status, body = desktopGet(t, server, "bobtoken", "/v1/desktop/mandates/mand-live")
	require.Equal(t, 403, status, body)

	// Отозванный доступен по id и несёт revoked.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/mandates/mand-revoked")
	require.Equal(t, 200, status, body)
	require.True(t, desktopMandateFromBody(t, body).Revoked)
}

func TestDesktopMandateValidationAndAccess(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)

	// Неизвестная область действия, пустая область, истёкший срок.
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/mandates",
		`{"scope_kind":"cluster","scope_id":"c-1"}`)
	require.Equal(t, 422, status, body)
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/mandates", `{"scope_kind":"agent"}`)
	require.Equal(t, 422, status, body)
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/mandates",
		`{"scope_kind":"agent","scope_id":"a-1","expires_at":"2020-01-01T00:00:00Z"}`)
	require.Equal(t, 422, status, body)

	// Родитель: не существует, чужой, недействительный.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/mandates",
		`{"scope_kind":"agent","scope_id":"a-1","parent_id":"nope"}`)
	require.Equal(t, 404, status, body)

	now := time.Now().UTC()
	store.seedMandate(workspace.Mandate{
		ID: "mand-bob", UserID: "bob", ScopeKind: "agent", ScopeID: "agent-9",
		Limits: map[string]any{}, IssuedBy: "bob", CreatedAt: now,
	})
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/mandates",
		`{"scope_kind":"agent","scope_id":"a-1","parent_id":"mand-bob"}`)
	require.Equal(t, 403, status, body)

	store.seedMandate(workspace.Mandate{
		ID: "mand-dead", UserID: "alice", ScopeKind: "agent", ScopeID: "agent-8",
		Limits: map[string]any{}, IssuedBy: "alice", CreatedAt: now, RevokedAt: &now,
	})
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/mandates",
		`{"scope_kind":"agent","scope_id":"a-1","parent_id":"mand-dead"}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "parent mandate is not active")

	// Роль ниже оператора не выдаёт и не отзывает мандаты.
	status, _ = desktopPost(t, server, "readertoken", "/v1/desktop/mandates", `{"scope_kind":"agent","scope_id":"a-1"}`)
	require.Equal(t, 403, status)
	status, _ = desktopPost(t, server, "readertoken", "/v1/desktop/mandates/mand-bob/revoke", "")
	require.Equal(t, 403, status)

	// Пустое тело отклоняется.
	status, _ = desktopPost(t, server, "alicetoken", "/v1/desktop/mandates", `{"limits":{"allowed_tools":["shell"]}}`)
	require.Equal(t, 422, status, "без scope мандат не выдаётся")

	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/mandates/nope/revoke", "")
	require.Equal(t, 404, status, body)
}

// desktopMandateSeedAsk — открытый HITL-запрос с дедлайном (или без него).
func desktopMandateSeedAsk(t *testing.T, store *desktopMandateTestStore, id string, deadline *time.Time) {
	t.Helper()
	store.human[id] = workspace.HumanRequest{
		ID: id, RunID: "run-" + id, ProjectID: "proj-1", AgentID: "agent-1",
		Question: "Разрешить операцию?", Context: "Операция над ресурсом",
		Options: []string{"mail:client@example.com"},
		Status:  workspace.HumanStatusPending, ResolvedUser: "alice",
		TimeoutPolicy: "fail", CreatedAt: time.Now().UTC(), ExpiresAt: deadline,
	}
}

func TestDesktopHitlGrantCreatesScopedMandate(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)
	deadline := time.Now().UTC().Add(2 * time.Hour)
	desktopMandateSeedAsk(t, store, "ask-g", &deadline)

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-g/decision",
		`{"decision":"grant_scoped_permission","comment":"разрешаю одну операцию"}`)
	require.Equal(t, 200, status, body)

	// Ответ несёт id выданного мандата.
	var payload struct {
		GrantedMandateID *string `json:"granted_mandate_id"`
		MandateStatus    string  `json:"mandate_status"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.NotNil(t, payload.GrantedMandateID)
	require.Equal(t, "active", payload.MandateStatus)

	// Мандат ограничен запросом: область, срок дедлайна, ресурсы, без делегаций.
	mandate, err := store.GetMandate(nil, *payload.GrantedMandateID)
	require.NoError(t, err)
	require.Equal(t, "human_request", mandate.ScopeKind)
	require.Equal(t, "ask-g", mandate.ScopeID)
	require.Equal(t, "alice", mandate.IssuedBy)
	require.Equal(t, "alice", mandate.UserID)
	require.WithinDuration(t, deadline, *mandate.ExpiresAt, time.Second)
	require.Equal(t, []string{"mail:client@example.com"}, mandate.Limits["allowed_resources"])
	require.Equal(t, 0, mandate.Limits["max_delegations"])
	require.True(t, mandate.ActiveAt(time.Now().UTC()))

	// Событие выдачи и запись в human_request.response.
	require.Equal(t, []string{"grant"}, desktopMandateEventActions(server))
	row, err := store.GetHumanRequest(nil, "ask-g")
	require.NoError(t, err)
	require.Contains(t, row.Response, *payload.GrantedMandateID)
	require.Contains(t, row.Response, "grant_scoped_permission")
}

func TestDesktopHitlGrantMandateDeadlineFallbackAndToolRequestScope(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)

	// Без дедлайна срок — +24 часа.
	desktopMandateSeedAsk(t, store, "ask-n", nil)
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-n/decision",
		`{"decision":"grant_scoped_permission"}`)
	require.Equal(t, 200, status, body)
	var payload struct {
		GrantedMandateID string `json:"granted_mandate_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.NotEmpty(t, payload.GrantedMandateID)
	mandate, err := store.GetMandate(nil, payload.GrantedMandateID)
	require.NoError(t, err)
	require.WithinDuration(t, time.Now().UTC().Add(24*time.Hour), *mandate.ExpiresAt, time.Minute)
	require.Equal(t, "human_request", mandate.ScopeKind)

	// Операция из tool request (мост tool_request_id↔operation_id) —
	// область мандата tool request.
	server.api.nodes.mu.Lock()
	server.api.nodes.requests["tr-1"] = &desktopExecRequestRec{
		userID: "alice",
		payload: desktopToolRequestPayload{
			desktopToolRequest: desktopToolRequest{RequestID: "tr-1", AgentID: "agent-1", NodeID: "node-1", ToolID: "shell"},
			OperationID:        "ask-t",
		},
	}
	server.api.nodes.mu.Unlock()
	desktopMandateSeedAsk(t, store, "ask-t", nil)

	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-t/decision",
		`{"decision":"grant_scoped_permission"}`)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	mandate, err = store.GetMandate(nil, payload.GrantedMandateID)
	require.NoError(t, err)
	require.Equal(t, "tool_request", mandate.ScopeKind)
	require.Equal(t, "tr-1", mandate.ScopeID)
}

func TestDesktopHitlRevokePermissionRevokesLastMandate(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)
	now := time.Now().UTC()
	desktopMandateSeedAsk(t, store, "ask-r", nil)

	// Два мандата запроса: отзывается последний.
	store.seedMandate(workspace.Mandate{
		ID: "mand-old", UserID: "alice", ScopeKind: "human_request", ScopeID: "ask-r",
		Limits: map[string]any{}, IssuedBy: "alice", CreatedAt: now.Add(-time.Hour),
	})
	store.seedMandate(workspace.Mandate{
		ID: "mand-last", UserID: "alice", ScopeKind: "human_request", ScopeID: "ask-r",
		Limits: map[string]any{}, IssuedBy: "alice", CreatedAt: now,
	})

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-r/decision",
		`{"decision":"revoke_permission","comment":"полномочия больше не нужны"}`)
	require.Equal(t, 200, status, body)

	var payload struct {
		RevokedMandateID *string `json:"revoked_mandate_id"`
		MandateStatus    string  `json:"mandate_status"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.NotNil(t, payload.RevokedMandateID)
	require.Equal(t, "mand-last", *payload.RevokedMandateID)
	require.Equal(t, "revoked", payload.MandateStatus)

	last, err := store.GetMandate(nil, "mand-last")
	require.NoError(t, err)
	require.True(t, last.Revoked())
	old, err := store.GetMandate(nil, "mand-old")
	require.NoError(t, err)
	require.False(t, old.Revoked())
	require.Equal(t, []string{"revoke"}, desktopMandateEventActions(server))

	// Решение закрыло запрос; ответ зафиксирован в response.
	row, err := store.GetHumanRequest(nil, "ask-r")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusAnswered, row.Status)
	require.Contains(t, row.Response, "mand-last")
}

func TestDesktopHitlRevokePermissionWithoutMandateIsNone(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)
	desktopMandateSeedAsk(t, store, "ask-x", nil)

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-x/decision",
		`{"decision":"revoke_permission"}`)
	require.Equal(t, 200, status, body)
	require.Contains(t, body, `"mandate_status":"none"`)
	require.Empty(t, desktopMandateEventActions(server), "без мандата отзывать нечего и событий нет")
}

// ---------------------------------------------------------------------------
// «Изменить ограничения» (§7.2) — третье действие карточки запроса
// ---------------------------------------------------------------------------

// desktopMandateSeedMandateRequest — карточка execution.mandate.request (RunID
// "mandate-request/«id»") и запрошенный мандат в статусе requested.
func desktopMandateSeedMandateRequest(t *testing.T, store *desktopMandateTestStore, mandateID string) {
	t.Helper()
	store.human["hreq-"+mandateID] = workspace.HumanRequest{
		ID: "hreq-" + mandateID, RunID: "mandate-request/" + mandateID,
		ProjectID: "proj-1", AgentID: "agent-1",
		Question: "Разрешить агенту доступ к среде?", Context: "Карточка запроса (§7.2)",
		Options: []string{"approve", "narrow", "reject"},
		Status:  workspace.HumanStatusPending, ResolvedUser: "alice",
		TimeoutPolicy: "fail", CreatedAt: time.Now().UTC(),
	}
	store.seedMandate(workspace.Mandate{
		ID: mandateID, UserID: "alice", ScopeKind: "run", ScopeID: "run-1",
		Subject: "agent-1", RunID: "run-1", TargetID: "srv-1", WorkspaceID: "ws-1",
		IssuedBy: "agent:agent-1", Status: workspace.MandateStatusRequested,
		Limits: map[string]any{
			"allowed_operations": []string{"shell.exec", "files.read"},
			"allowed_paths":      []string{"/srv/app"},
			"network_access":     "restricted",
			"network_policy": map[string]any{
				"allowed_hosts": []string{"db.internal", "api.internal.test"},
				"allowed_ports": []int{5432},
			},
			"human_required": true,
		},
		CreatedAt: time.Now().UTC(),
	})
}

func TestDesktopHitlNarrowGrantsMandateRequestNarrowed(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)
	hook := server.installApprovalHook()
	desktopMandateSeedMandateRequest(t, store, "mand-req-1")

	// §7.2 «Изменить ограничения»: значения формы сужают ограничения запроса.
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/hreq-mand-req-1/decision",
		`{"decision":"narrow","comment":"сужаю до чтения","values":{`+
			`"operations":["files.read"],"allowed_paths":["/srv/app/src"],`+
			`"allowed_hosts":["api.internal.test"],"expires_in_seconds":600}}`)
	require.Equal(t, 200, status, body)

	// Ответ несёт id выданного мандата — самого запрошенного, но суженного.
	var payload struct {
		GrantedMandateID *string `json:"granted_mandate_id"`
		MandateStatus    string  `json:"mandate_status"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.NotNil(t, payload.GrantedMandateID)
	require.Equal(t, "mand-req-1", *payload.GrantedMandateID)
	require.Equal(t, "active", payload.MandateStatus)

	mandate, err := store.GetMandate(nil, "mand-req-1")
	require.NoError(t, err)
	require.Equal(t, workspace.MandateStatusActive, mandate.Status,
		"requested → authorized → active (§6.3)")
	// Согласованные ограничения применены (§7.2): мандат СУЖЕН (§6.4 п.2).
	require.Equal(t, []string{"files.read"}, mandate.Limits["allowed_operations"])
	require.Equal(t, []string{"/srv/app/src"}, mandate.Limits["allowed_paths"])
	policy := mandate.Limits["network_policy"].(map[string]any)
	require.Equal(t, []string{"api.internal.test"}, policy["allowed_hosts"])
	require.Equal(t, float64(600), mandate.Limits["max_duration_seconds"])
	require.NotNil(t, mandate.ExpiresAt)
	require.WithinDuration(t, time.Now().Add(600*time.Second), *mandate.ExpiresAt, 10*time.Second)

	// Событие сужения и фиксация решения в human_request.response.
	require.Equal(t, []string{"narrow"}, desktopMandateEventActions(server))
	row, err := store.GetHumanRequest(nil, "hreq-mand-req-1")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusAnswered, row.Status)
	require.Contains(t, row.Response, `"decision":"narrow"`)
	require.Contains(t, row.Response, "mand-req-1")

	// Сужение тоже возобновляет ждущий workflow рана (блокирующий запрос).
	calls := hook.all()
	require.Len(t, calls, 1)
	require.Equal(t, "mandate-request/mand-req-1", calls[0].RunID)
	require.Equal(t, "hreq-mand-req-1", calls[0].OperationID)
	require.True(t, calls[0].Approved)
}

func TestDesktopHitlNarrowRejectsWideningAndKeepsRequest(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)
	desktopMandateSeedMandateRequest(t, store, "mand-req-2")

	// «Сужение» с новой операцией и расширением сетевого доступа — расширение
	// полномочий (§6.4 п.2): отказ 422, запрос остаётся открытым.
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/hreq-mand-req-2/decision",
		`{"decision":"narrow","values":{"operations":["files.write"],"network_access":"full"}}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "exceed")

	mandate, err := store.GetMandate(nil, "mand-req-2")
	require.NoError(t, err)
	require.Equal(t, workspace.MandateStatusRequested, mandate.Status)
	require.Equal(t, []string{"shell.exec", "files.read"}, mandate.Limits["allowed_operations"])
	row, err := store.GetHumanRequest(nil, "hreq-mand-req-2")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusPending, row.Status)
	require.Empty(t, desktopMandateEventActions(server))

	// Решение narrow без полей формы — ошибка формы (422), ничего не выдаёт.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/hreq-mand-req-2/decision",
		`{"decision":"narrow"}`)
	require.Equal(t, 422, status, body)
}

func TestDesktopHitlNarrowScopedGrantForPlainAsk(t *testing.T) {
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)
	desktopMandateSeedAsk(t, store, "ask-n", nil)

	// Для обычного запроса narrow выдаёт ограниченный мандат области запроса с
	// суженными лимитами (каркас grant_scoped_permission).
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-n/decision",
		`{"decision":"narrow","values":{"allowed_paths":["/tmp/narrow"],"expires_in_seconds":600}}`)
	require.Equal(t, 200, status, body)
	var payload struct {
		GrantedMandateID *string `json:"granted_mandate_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.NotNil(t, payload.GrantedMandateID)
	mandate, err := store.GetMandate(nil, *payload.GrantedMandateID)
	require.NoError(t, err)
	require.Equal(t, "human_request", mandate.ScopeKind)
	require.Equal(t, "ask-n", mandate.ScopeID)
	require.Equal(t, []string{"/tmp/narrow"}, mandate.Limits["allowed_paths"])
	require.WithinDuration(t, time.Now().Add(600*time.Second), *mandate.ExpiresAt, 10*time.Second)
	require.Equal(t, []string{"grant"}, desktopMandateEventActions(server))
}

// ---------------------------------------------------------------------------
// §5.3 Аудит чтения деталей ограниченного мандата
// ---------------------------------------------------------------------------

func TestDesktopMandateDetailsViewIsAudited(t *testing.T) {
	resetSensitiveAuditDedupe()
	store := newDesktopMandateTestStore()
	server := newDesktopMandateTestServer(t, store)
	now := time.Now().UTC()
	// Ограниченная область доступа: scope + лимиты — детали под аудитом.
	store.mandates["mand-limited"] = &workspace.Mandate{
		ID: "mand-limited", UserID: "alice", ScopeKind: "tool_request", ScopeID: "req-1",
		Limits: map[string]any{"allowed_paths": []any{"/tmp"}, "network_access": "none"},
		Status: workspace.MandateStatusActive, CreatedAt: now,
	}
	// Мандат без ограничений области — чтение без записи mandate_details.
	store.mandates["mand-open"] = &workspace.Mandate{
		ID: "mand-open", UserID: "alice",
		Status: workspace.MandateStatusActive, CreatedAt: now,
	}

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/mandates/mand-limited")
	require.Equal(t, http.StatusOK, status, body)
	require.Equal(t, "mand-limited", desktopMandateFromBody(t, body).ID)

	actions := mandateAuditActions(store)
	require.Contains(t, actions, "alice/mandate_details.viewed/mandate/mand-limited",
		"§5.3: фактическое чтение деталей ограниченного мандата фиксируется")

	// Повторный UI-кадр с тем же содержимым — без новой записи.
	status, _ = desktopGet(t, server, "alicetoken", "/v1/desktop/mandates/mand-limited")
	require.Equal(t, http.StatusOK, status)
	require.Len(t, mandateAuditActions(store), 1, "гранулярность: не каждый UI-кадр")

	// Неограниченный мандат — без записи mandate_details.
	status, _ = desktopGet(t, server, "alicetoken", "/v1/desktop/mandates/mand-open")
	require.Equal(t, http.StatusOK, status)
	for _, action := range mandateAuditActions(store) {
		require.NotContains(t, action, "mand-open", "неограниченный мандат — без mandate_details.viewed")
	}
}

func mandateAuditActions(store *desktopMandateTestStore) []string {
	store.mu.Lock()
	defer store.mu.Unlock()
	out := []string{}
	for _, audit := range store.audits {
		if audit.action == workspace.AuditMandateDetailsViewed {
			out = append(out, audit.actor+"/"+audit.action+"/"+audit.entityKind+"/"+audit.entityID)
		}
	}
	return out
}
