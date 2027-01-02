package main

// Tests for the Local Execution Nodes surface (docs/temporality-desktop.md
// §10.2): the workos_test.go pattern — a fake store implementing the persistent
// Local Runtime surface (desktopRuntimeStore, SQL semantics), a real RBAC gate
// and httptest-based requests. One fake runtime instance is shared across
// kernel «restarts» (a new store over the same data): the node registry and the
// tool request queue must survive them.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// desktopExecFakeRuntime — in-memory реализация desktopRuntimeStore с
// семантикой SQL-методов *workspace.Store (upsert с отзывом, атомарный
// статус-переход, ErrNotFound). Инстанс разделяется между «рестартами» ядра.
type desktopExecFakeRuntime struct {
	mu       sync.Mutex
	nodes    map[string]workspace.DesktopExecutionNode
	requests map[string]workspace.DesktopToolRequest
}

var _ desktopRuntimeStore = (*desktopExecFakeRuntime)(nil)

func newDesktopExecFakeRuntime() *desktopExecFakeRuntime {
	return &desktopExecFakeRuntime{
		nodes:    map[string]workspace.DesktopExecutionNode{},
		requests: map[string]workspace.DesktopToolRequest{},
	}
}

func (r *desktopExecFakeRuntime) UpsertExecutionNode(_ context.Context, node workspace.DesktopExecutionNode) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, existed := r.nodes[node.ID]
	r.nodes[node.ID] = node
	return existed, nil
}

func (r *desktopExecFakeRuntime) GetExecutionNode(_ context.Context, id string) (workspace.DesktopExecutionNode, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.nodes[id]
	if !ok {
		return workspace.DesktopExecutionNode{}, workspace.ErrNotFound
	}
	return node, nil
}

func (r *desktopExecFakeRuntime) ListExecutionNodes(_ context.Context, owner string) ([]workspace.DesktopExecutionNode, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []workspace.DesktopExecutionNode{}
	for _, node := range r.nodes {
		if node.Owner == owner {
			out = append(out, node)
		}
	}
	return out, nil
}

func (r *desktopExecFakeRuntime) RevokeExecutionNode(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.nodes[id]
	if !ok {
		return workspace.ErrNotFound
	}
	now := time.Now().UTC()
	node.RevokedAt = &now
	r.nodes[id] = node
	return nil
}

func (r *desktopExecFakeRuntime) ReinstateExecutionNode(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.nodes[id]
	if !ok {
		return workspace.ErrNotFound
	}
	node.RevokedAt = nil
	r.nodes[id] = node
	return nil
}

func (r *desktopExecFakeRuntime) TouchNodeHeartbeat(_ context.Context, id string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.nodes[id]
	if !ok {
		return workspace.ErrNotFound
	}
	node.LastSeenAt = &at
	r.nodes[id] = node
	return nil
}

func (r *desktopExecFakeRuntime) InsertToolRequest(_ context.Context, req workspace.DesktopToolRequest) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.requests[req.RequestID]; exists {
		return false, nil
	}
	r.requests[req.RequestID] = req
	return true, nil
}

func (r *desktopExecFakeRuntime) GetToolRequest(_ context.Context, requestID string) (workspace.DesktopToolRequest, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	req, ok := r.requests[requestID]
	if !ok {
		return workspace.DesktopToolRequest{}, workspace.ErrNotFound
	}
	return req, nil
}

func (r *desktopExecFakeRuntime) ListToolRequests(_ context.Context, f workspace.DesktopToolRequestFilter) ([]workspace.DesktopToolRequest, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []workspace.DesktopToolRequest{}
	for _, req := range r.requests {
		if f.UserID != "" && req.UserID != f.UserID {
			continue
		}
		if f.NodeID != "" && req.NodeID != f.NodeID {
			continue
		}
		if f.Status != "" && req.Status != f.Status {
			continue
		}
		if f.Open && desktopExecIsTerminal(req.Status) {
			continue
		}
		out = append(out, req)
	}
	return out, nil
}

func (r *desktopExecFakeRuntime) UpdateToolRequestStatus(_ context.Context, requestID, status string,
	finishedAt *time.Time, result *workspace.DesktopToolResult) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	req, ok := r.requests[requestID]
	if !ok || desktopExecIsTerminal(req.Status) || req.Status == status {
		return false, nil
	}
	req.Status = status
	req.FinishedAt = finishedAt
	if status == desktopExecStatusRunning && req.StartedAt == nil {
		now := time.Now().UTC()
		req.StartedAt = &now
	}
	if result != nil {
		clone := *result
		req.Result = &clone
	}
	r.requests[requestID] = req
	return true, nil
}

// desktopExecFakeStore satisfies the desktop gateway storage surface without a
// database: RecordAccessAudit is exercised by the execution nodes flow, the
// Local Runtime state lives in the shared desktopExecFakeRuntime. Human
// requests (карточки HITL локального исполнения) захватываются для ассертов.
type desktopExecFakeStore struct {
	desktopStore
	runtime *desktopExecFakeRuntime

	mu     sync.Mutex
	audits []desktopExecAudit
	human  []*workspace.HumanRequest
}

type desktopExecAudit struct {
	Actor      string
	Action     string
	EntityKind string
	EntityID   string
}

var _ desktopStore = (*desktopExecFakeStore)(nil)

// GetWorkSession — рабочая сессия (§12 этап 1): фейк отвечает «не найдено»,
// git-активность сессии в этих тестах не проверяется.
func (*desktopExecFakeStore) GetWorkSession(context.Context, string) (*workspace.WorkSession, error) {
	return nil, workspace.ErrNotFound
}

var _ desktopRuntimeStore = (*desktopExecFakeStore)(nil)

func (f *desktopExecFakeStore) RecordAccessAudit(_ context.Context, actor, action, entityKind, entityID string, _ map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audits = append(f.audits, desktopExecAudit{
		Actor: actor, Action: action, EntityKind: entityKind, EntityID: entityID,
	})
	return nil
}

func (f *desktopExecFakeStore) CreateHumanRequest(_ context.Context, r *workspace.HumanRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.human = append(f.human, r)
	return nil
}

func (f *desktopExecFakeStore) ListHumanRequests(_ context.Context, project, status, resolvedUser string, onlyOpen bool) ([]workspace.HumanRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.HumanRequest{}
	for _, row := range f.human {
		if project != "" && row.ProjectID != project {
			continue
		}
		if status != "" && row.Status != status {
			continue
		}
		if resolvedUser != "" && row.ResolvedUser != resolvedUser {
			continue
		}
		if onlyOpen && row.Status != workspace.HumanStatusPending && row.Status != workspace.HumanStatusDelivered {
			continue
		}
		out = append(out, *row)
	}
	return out, nil
}

func (f *desktopExecFakeStore) actions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.audits))
	for _, audit := range f.audits {
		out = append(out, audit.Action)
	}
	return out
}

func (f *desktopExecFakeStore) UpsertExecutionNode(ctx context.Context, node workspace.DesktopExecutionNode) (bool, error) {
	return f.runtime.UpsertExecutionNode(ctx, node)
}

func (f *desktopExecFakeStore) GetExecutionNode(ctx context.Context, id string) (workspace.DesktopExecutionNode, error) {
	return f.runtime.GetExecutionNode(ctx, id)
}

func (f *desktopExecFakeStore) ListExecutionNodes(ctx context.Context, owner string) ([]workspace.DesktopExecutionNode, error) {
	return f.runtime.ListExecutionNodes(ctx, owner)
}

func (f *desktopExecFakeStore) RevokeExecutionNode(ctx context.Context, id string) error {
	return f.runtime.RevokeExecutionNode(ctx, id)
}

func (f *desktopExecFakeStore) ReinstateExecutionNode(ctx context.Context, id string) error {
	return f.runtime.ReinstateExecutionNode(ctx, id)
}

func (f *desktopExecFakeStore) TouchNodeHeartbeat(ctx context.Context, id string, at time.Time) error {
	return f.runtime.TouchNodeHeartbeat(ctx, id, at)
}

func (f *desktopExecFakeStore) InsertToolRequest(ctx context.Context, req workspace.DesktopToolRequest) (bool, error) {
	return f.runtime.InsertToolRequest(ctx, req)
}

func (f *desktopExecFakeStore) GetToolRequest(ctx context.Context, requestID string) (workspace.DesktopToolRequest, error) {
	return f.runtime.GetToolRequest(ctx, requestID)
}

func (f *desktopExecFakeStore) ListToolRequests(ctx context.Context, f2 workspace.DesktopToolRequestFilter) ([]workspace.DesktopToolRequest, error) {
	return f.runtime.ListToolRequests(ctx, f2)
}

func (f *desktopExecFakeStore) UpdateToolRequestStatus(ctx context.Context, requestID, status string,
	finishedAt *time.Time, result *workspace.DesktopToolResult) (bool, error) {
	return f.runtime.UpdateToolRequestStatus(ctx, requestID, status, finishedAt, result)
}

// desktopExecFakeSink records the journal events the gateway emits.
type desktopExecFakeSink struct {
	mu     sync.Mutex
	events []observation.Event
}

var _ desktopEventSink = (*desktopExecFakeSink)(nil)

func (s *desktopExecFakeSink) Enqueue(_ context.Context, ev observation.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	return nil
}

func (s *desktopExecFakeSink) types() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.events))
	for _, ev := range s.events {
		out = append(out, ev.Type)
	}
	return out
}

func (s *desktopExecFakeSink) has(eventType string) bool {
	for _, got := range s.types() {
		if got == eventType {
			return true
		}
	}
	return false
}

// newDesktopExecTestServer wires the node registry, tool request queue and the
// execution WS channel behind a real gate. The API handle is returned so tests
// can age heartbeats and inspect sessions directly.
func newDesktopExecTestServer(t *testing.T) (*httptest.Server, *desktopAPI, *desktopExecFakeStore, *desktopExecFakeSink) {
	t.Helper()
	return desktopExecServe(t, newDesktopExecFakeRuntime())
}

// desktopExecRestart поднимает новое ядро поверх тех же данных store —
// «рестарт» сервера: реестр узлов и очередь tool requests обязаны пережить его.
func desktopExecRestart(t *testing.T, runtime *desktopExecFakeRuntime) (*httptest.Server, *desktopAPI, *desktopExecFakeStore, *desktopExecFakeSink) {
	t.Helper()
	return desktopExecServe(t, runtime)
}

func desktopExecServe(t *testing.T, runtime *desktopExecFakeRuntime) (*httptest.Server, *desktopAPI, *desktopExecFakeStore, *desktopExecFakeSink) {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\noperatortoken:operator:operator:*:View Sensitive Output\noperatortokenplain:operator:operator:*\notheroperator:other:operator:*\ninternaltoken:kernel-internal:operator:*")
	require.NoError(t, err)
	store := &desktopExecFakeStore{runtime: runtime}
	sink := &desktopExecFakeSink{}
	d := &desktopAPI{
		store:  store,
		events: sink,
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	d.nodes.init()
	mux := http.NewServeMux()
	d.registerDesktopNodeRoutes(mux, gate)
	d.registerDesktopExecutionRoutes(mux, gate)
	server := httptest.NewServer(gate.Authenticate(mux))
	t.Cleanup(server.Close)
	return server, d, store, sink
}

func desktopExecDoRequest(t *testing.T, server *httptest.Server, method, token, path, body string) (int, string) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequest(method, server.URL+path, reader)
	require.NoError(t, err)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, string(raw)
}

func desktopExecPost(t *testing.T, server *httptest.Server, token, path, body string) (int, string) {
	return desktopExecDoRequest(t, server, http.MethodPost, token, path, body)
}

func desktopExecGet(t *testing.T, server *httptest.Server, token, path string) (int, string) {
	return desktopExecDoRequest(t, server, http.MethodGet, token, path, "")
}

func desktopExecDelete(t *testing.T, server *httptest.Server, token, path string) (int, string) {
	return desktopExecDoRequest(t, server, http.MethodDelete, token, path, "")
}

// desktopExecRegisterNode registers a node for the operator identity and
// returns the registration response body.
func desktopExecRegisterNode(t *testing.T, server *httptest.Server, nodeID string) string {
	t.Helper()
	status, body := desktopExecPost(t, server, "operatortoken", "/v1/desktop/nodes",
		`{"node":{"id":"`+nodeID+`","os":"macos","client_version":"0.1","available_tools":["shell"]},"attestation":"signed-bytes"}`)
	require.Equal(t, 201, status, body)
	return body
}

// desktopExecAgeNodeLastSeen ages a node's heartbeat in the runtime store
// (the stale-heartbeat window is wall-clock based).
func desktopExecAgeNodeLastSeen(t *testing.T, rt desktopRuntimeStore, nodeID string, age time.Duration) {
	t.Helper()
	node, err := rt.GetExecutionNode(context.Background(), nodeID)
	require.NoError(t, err, "node %s must be registered", nodeID)
	old := time.Now().UTC().Add(-age)
	node.LastSeenAt = &old
	_, err = rt.UpsertExecutionNode(context.Background(), node)
	require.NoError(t, err)
}

func desktopExecDecodeNode(t *testing.T, body string) desktopExecutionNode {
	t.Helper()
	var envelope struct {
		Node desktopExecutionNode `json:"node"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &envelope))
	return envelope.Node
}

func TestDesktopNodeRegistrationAndList(t *testing.T) {
	server, _, _, sink := newDesktopExecTestServer(t)
	defer server.Close()

	// Аттестация обязательна, id обязателен.
	status, body := desktopExecPost(t, server, "operatortoken", "/v1/desktop/nodes",
		`{"node":{"id":"node-1"},"attestation":""}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "attestation_required")

	status, body = desktopExecPost(t, server, "operatortoken", "/v1/desktop/nodes",
		`{"node":{"os":"macos"},"attestation":"sig"}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "invalid_node")

	// Регистрация: владелец = requestUserID, connection_state="connected".
	status, body = desktopExecPost(t, server, "operatortoken", "/v1/desktop/nodes",
		`{"node":{"id":"node-1","os":"macos","client_version":"0.1","available_tools":["shell","docker"]},"attestation":"sig"}`)
	require.Equal(t, 201, status, body)
	node := desktopExecDecodeNode(t, body)
	require.Equal(t, "operator", node.Owner)
	require.Equal(t, "connected", node.ConnectionState)
	require.Equal(t, "ok", node.SecurityStatus)
	require.NotNil(t, node.LastSeenAt)
	require.Equal(t, []string{"shell", "docker"}, node.AvailableTools)
	require.Contains(t, sink.types(), "execution.node_registered")

	// Перерегистрация того же id — 200.
	status, _ = desktopExecPost(t, server, "operatortoken", "/v1/desktop/nodes",
		`{"node":{"id":"node-1","os":"macos"},"attestation":"sig"}`)
	require.Equal(t, 200, status)

	// Узел видит только владелец.
	status, body = desktopExecGet(t, server, "operatortoken", "/v1/desktop/nodes")
	require.Equal(t, 200, status)
	var list struct {
		Nodes []desktopExecutionNode `json:"nodes"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Nodes, 1)
	require.Equal(t, "node-1", list.Nodes[0].ID)

	status, body = desktopExecGet(t, server, "readertoken", "/v1/desktop/nodes")
	require.Equal(t, 200, status)
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Empty(t, list.Nodes)

	// Чужой владелец не может перерегистрировать узел под тем же id.
	status, body = desktopExecPost(t, server, "otheroperator", "/v1/desktop/nodes",
		`{"node":{"id":"node-1","os":"linux"},"attestation":"sig"}`)
	require.Equal(t, 409, status, body)
	require.Contains(t, body, "node_conflict")
}

func TestDesktopNodeHeartbeatStaleness(t *testing.T) {
	server, _, store, _ := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	// Свежая регистрация — узел connected.
	status, body := desktopExecGet(t, server, "operatortoken", "/v1/desktop/nodes")
	require.Equal(t, 200, status)
	require.Contains(t, body, `"connection_state":"connected"`)

	// Протухший heartbeat > 2 мин при чтении отражается явно (§2.2).
	desktopExecAgeNodeLastSeen(t, store, "node-1", 3*time.Minute)
	status, body = desktopExecGet(t, server, "operatortoken", "/v1/desktop/nodes")
	require.Equal(t, 200, status)
	require.Contains(t, body, `"connection_state":"unavailable"`)

	// Heartbeat возвращает узел в connected.
	status, body = desktopExecPost(t, server, "operatortoken", "/v1/desktop/nodes/node-1/heartbeat", "")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, `"connection_state":"connected"`)
	status, body = desktopExecGet(t, server, "operatortoken", "/v1/desktop/nodes")
	require.Equal(t, 200, status)
	require.Contains(t, body, `"connection_state":"connected"`)

	// Heartbeat чужого владельца — 404.
	status, _ = desktopExecPost(t, server, "otheroperator", "/v1/desktop/nodes/node-1/heartbeat", "")
	require.Equal(t, 404, status)
}

func TestDesktopNodeRevokeCancelsSessions(t *testing.T) {
	server, d, store, sink := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	// Запрос ядра на узел: authorized → в очереди.
	body := desktopExecTestReq{RequestID: "req-1", NodeID: "node-1", ArgsJSON: `{"command":"ls"}`}.body(t)
	status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status, resp)

	// Отзыв узла: незавершённые сессии → cancelled (§17.2 немедленная остановка).
	status, resp = desktopExecDelete(t, server, "operatortoken", "/v1/desktop/nodes/node-1")
	require.Equal(t, 200, status, resp)
	require.Contains(t, resp, `"connection_state":"revoked"`)
	require.Contains(t, sink.types(), "execution.node_revoked")
	require.Contains(t, sink.types(), "tool.cancelled")
	require.Contains(t, store.actions(), "execution_node.revoked")

	status, resp = desktopExecGet(t, server, "operatortoken", "/v1/desktop/tool-requests?node_id=node-1")
	require.Equal(t, 200, status, resp)
	require.Contains(t, resp, `"status":"cancelled"`)

	sessions, err := d.collectExecutionSessions(context.Background(), "operator")
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.Equal(t, "cancelled", sessions[0].Status)
	require.NotNil(t, sessions[0].FinishedAt)

	// Новый запрос на отозванный узел отклоняется.
	status, resp = desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests",
		desktopExecTestReq{RequestID: "req-2", NodeID: "node-1", ArgsJSON: `{"command":"ls"}`}.body(t))
	require.Equal(t, 422, status, resp)
	require.Contains(t, resp, "node_revoked")

	// Heartbeat отозванного узла — конфликт.
	status, _ = desktopExecPost(t, server, "operatortoken", "/v1/desktop/nodes/node-1/heartbeat", "")
	require.Equal(t, 409, status)
}

func TestDesktopCollectExecutionNodesAndSessions(t *testing.T) {
	server, d, _, _ := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	nodes, err := d.collectExecutionNodes(context.Background(), "operator")
	require.NoError(t, err)
	require.Len(t, nodes, 1)
	require.Equal(t, "connected", nodes[0].ConnectionState)

	foreign, err := d.collectExecutionNodes(context.Background(), "reader")
	require.NoError(t, err)
	require.Empty(t, foreign)

	body := desktopExecTestReq{RequestID: "req-1", NodeID: "node-1", ArgsJSON: `{"command":"ls"}`}.body(t)
	status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status, resp)

	sessions, err := d.collectExecutionSessions(context.Background(), "operator")
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.Equal(t, "req-1", sessions[0].RequestID)
	require.Equal(t, "node-1", sessions[0].NodeID)
	require.Equal(t, "authorized", sessions[0].Status)
	require.Nil(t, sessions[0].FinishedAt)

	own, err := d.collectExecutionSessions(context.Background(), "reader")
	require.NoError(t, err)
	require.Empty(t, own)
}

// Идемпотентность повторной регистрации: регистрация того же узла после
// рестарта ядра возвращает 200 и не плодит дубликаты реестра.
func TestDesktopNodeRegistrationIdempotentAcrossRestart(t *testing.T) {
	server, _, store, _ := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	server2, _, _, _ := desktopExecRestart(t, store.runtime)
	defer server2.Close()

	// Узел пережил рестарт и виден владельцу.
	status, body := desktopExecGet(t, server2, "operatortoken", "/v1/desktop/nodes")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, `"id":"node-1"`)
	require.Contains(t, body, `"connection_state":"connected"`)

	// Перерегистрация после рестарта — идемпотентна (200, один узел).
	status, body = desktopExecPost(t, server2, "operatortoken", "/v1/desktop/nodes",
		`{"node":{"id":"node-1","os":"macos"},"attestation":"sig"}`)
	require.Equal(t, 200, status, body)
	status, body = desktopExecGet(t, server2, "operatortoken", "/v1/desktop/nodes")
	require.Equal(t, 200, status)
	var list struct {
		Nodes []desktopExecutionNode `json:"nodes"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Nodes, 1)
	require.Equal(t, "operator", list.Nodes[0].Owner)

	// Чужой владелец по-прежнему не может занять id.
	status, body = desktopExecPost(t, server2, "otheroperator", "/v1/desktop/nodes",
		`{"node":{"id":"node-1","os":"linux"},"attestation":"sig"}`)
	require.Equal(t, 409, status, body)
	require.Contains(t, body, "node_conflict")
}
