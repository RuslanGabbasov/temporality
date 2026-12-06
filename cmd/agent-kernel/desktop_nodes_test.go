package main

// Tests for the Local Execution Nodes surface (docs/temporality-desktop.md
// §10.2): the workos_test.go pattern — an in-memory fake implementing the
// desktop store interface, a real RBAC gate and httptest-based requests.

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
)

// desktopExecFakeStore satisfies the desktop gateway storage surface without a
// database: only RecordAccessAudit is exercised by the execution nodes flow.
type desktopExecFakeStore struct {
	desktopStore
	mu     sync.Mutex
	audits []desktopExecAudit
}

type desktopExecAudit struct {
	Actor      string
	Action     string
	EntityKind string
	EntityID   string
}

var _ desktopStore = (*desktopExecFakeStore)(nil)

func (f *desktopExecFakeStore) RecordAccessAudit(_ context.Context, actor, action, entityKind, entityID string, _ map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audits = append(f.audits, desktopExecAudit{
		Actor: actor, Action: action, EntityKind: entityKind, EntityID: entityID,
	})
	return nil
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
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\noperatortoken:operator:operator:*\notheroperator:other:operator:*\ninternaltoken:kernel-internal:operator:*")
	require.NoError(t, err)
	store := &desktopExecFakeStore{}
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

// desktopExecAgeNodeLastSeen ages a node's heartbeat directly in the registry
// (the stale-heartbeat window is wall-clock based).
func desktopExecAgeNodeLastSeen(t *testing.T, d *desktopAPI, nodeID string, age time.Duration) {
	t.Helper()
	d.nodes.mu.Lock()
	defer d.nodes.mu.Unlock()
	node, ok := d.nodes.nodes[nodeID]
	require.True(t, ok, "node %s must be registered", nodeID)
	old := time.Now().UTC().Add(-age)
	node.LastSeenAt = &old
	d.nodes.nodes[nodeID] = node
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
	server, d, _, _ := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	// Свежая регистрация — узел connected.
	status, body := desktopExecGet(t, server, "operatortoken", "/v1/desktop/nodes")
	require.Equal(t, 200, status)
	require.Contains(t, body, `"connection_state":"connected"`)

	// Протухший heartbeat > 2 мин при чтении отражается явно (§2.2).
	desktopExecAgeNodeLastSeen(t, d, "node-1", 3*time.Minute)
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
