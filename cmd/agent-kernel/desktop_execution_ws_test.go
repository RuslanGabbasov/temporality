package main

// WS-канал исполнения (GET /v1/desktop/execution): рукопожатие hello →
// hello_ack, поток ExecutionStreamChunk с монотонным seq соединения,
// терминальный статус → status-чанк + done (по образцу desktop/mock-server).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/kernel/agent"
)

func desktopExecDial(t *testing.T, server *httptest.Server, token, path string) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + path
	conn, _, err := websocket.Dial(context.Background(), url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}},
	})
	require.NoError(t, err)
	t.Cleanup(func() { conn.CloseNow() })
	return conn
}

func desktopExecReadMessage(t *testing.T, conn *websocket.Conn) []byte {
	t.Helper()
	readCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, data, err := conn.Read(readCtx)
	require.NoError(t, err)
	return data
}

func desktopExecExpectClose(t *testing.T, conn *websocket.Conn, want websocket.StatusCode) {
	t.Helper()
	readCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := conn.Read(readCtx)
	require.Error(t, err)
	require.Equal(t, want, websocket.CloseStatus(err))
}

// desktopExecHello выполняет упрощённое рукопожатие канала и возвращает
// ответ сервера.
func desktopExecHello(t *testing.T, conn *websocket.Conn, version string) desktopServerMessage {
	t.Helper()
	helloPayload, err := json.Marshal(desktopHelloRequest{
		ProtocolVersion: version, ClientID: "test-client", ClientVersion: "0.1",
	})
	require.NoError(t, err)
	raw, err := json.Marshal(desktopClientMessage{Type: "hello", Payload: helloPayload})
	require.NoError(t, err)
	require.NoError(t, conn.Write(context.Background(), websocket.MessageText, raw))
	var msg desktopServerMessage
	require.NoError(t, json.Unmarshal(desktopExecReadMessage(t, conn), &msg))
	return msg
}

func desktopExecReadChunk(t *testing.T, conn *websocket.Conn) desktopExecutionStreamChunk {
	t.Helper()
	var chunk desktopExecutionStreamChunk
	require.NoError(t, json.Unmarshal(desktopExecReadMessage(t, conn), &chunk))
	return chunk
}

func TestDesktopExecutionWSStreamsChunksAndDone(t *testing.T) {
	server, _, _, _ := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	body := desktopExecTestReq{RequestID: "req-1", NodeID: "node-1", ArgsJSON: `{"command":"echo hi"}`}.body(t)
	status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status, resp)
	var created struct {
		ToolRequest desktopToolRequestView `json:"tool_request"`
	}
	require.NoError(t, json.Unmarshal([]byte(resp), &created))
	sessionID := created.ToolRequest.SessionID

	conn := desktopExecDial(t, server, "operatortoken", "/v1/desktop/execution?tool_request_id=req-1")
	ack := desktopExecHello(t, conn, "temporality.desktop/1")
	require.Equal(t, "hello_ack", ack.Type)
	payload, ok := ack.Payload.(map[string]any)
	require.True(t, ok)
	require.Equal(t, "temporality.desktop/1", payload["protocol_version"])
	require.NotEmpty(t, payload["session_id"])
	require.Equal(t, false, payload["resume_supported"])

	// Живой вывод узла идёт подписчикам сырыми ExecutionStreamChunk.
	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/stream",
		`{"stream":"stdout","chunk":"$ echo hi"}`)
	require.Equal(t, 200, status, resp)
	chunk := desktopExecReadChunk(t, conn)
	require.Equal(t, "req-1", chunk.ToolRequestID)
	require.Equal(t, sessionID, chunk.SessionID)
	require.Equal(t, "stdout", chunk.Stream)
	require.Equal(t, "$ echo hi", chunk.Chunk)
	require.NotNil(t, chunk.Seq)
	require.Equal(t, int64(0), *chunk.Seq)

	status, _ = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/stream",
		`{"stream":"stderr","chunk":"oops"}`)
	require.Equal(t, 200, status)
	chunk = desktopExecReadChunk(t, conn)
	require.Equal(t, "stderr", chunk.Stream)
	require.Equal(t, int64(1), *chunk.Seq)

	// Терминальный статус → status-чанк + done.
	status, _ = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/result",
		`{"request_id":"req-1","status":"completed","exit_code":0}`)
	require.Equal(t, 200, status)
	chunk = desktopExecReadChunk(t, conn)
	require.Equal(t, "status", chunk.Stream)
	require.Equal(t, "completed", chunk.Chunk)
	require.Equal(t, int64(2), *chunk.Seq)
	desktopExecExpectClose(t, conn, websocket.StatusNormalClosure)
}

func TestDesktopExecutionWSAllActiveMonotonicSeq(t *testing.T) {
	server, _, _, _ := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	for _, id := range []string{"req-a", "req-b"} {
		body := desktopExecTestReq{RequestID: id, NodeID: "node-1", ArgsJSON: `{"command":"ls"}`}.body(t)
		status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
		require.Equal(t, 201, status, resp)
	}

	// Без tool_request_id — все активные запросы пользователя.
	conn := desktopExecDial(t, server, "operatortoken", "/v1/desktop/execution")
	desktopExecHello(t, conn, "temporality.desktop/1")

	for _, step := range []struct{ id, chunk string }{
		{"req-a", "a1"}, {"req-b", "b1"}, {"req-a", "a2"},
	} {
		status, resp := desktopExecPost(t, server, "operatortoken",
			"/v1/desktop/tool-requests/"+step.id+"/stream",
			`{"stream":"stdout","chunk":"`+step.chunk+`"}`)
		require.Equal(t, 200, status, resp)
	}

	// seq — монотонный счётчик соединения поверх всех запросов.
	seen := map[string][]string{}
	for i := 0; i < 3; i++ {
		chunk := desktopExecReadChunk(t, conn)
		require.Equal(t, int64(i), *chunk.Seq)
		seen[chunk.ToolRequestID] = append(seen[chunk.ToolRequestID], chunk.Chunk)
	}
	require.Equal(t, []string{"a1", "a2"}, seen["req-a"])
	require.Equal(t, []string{"b1"}, seen["req-b"])

	// Терминальный статус одного из запросов не закрывает общий канал.
	status, _ := desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-a/cancel", "")
	require.Equal(t, 200, status)
	chunk := desktopExecReadChunk(t, conn)
	require.Equal(t, "status", chunk.Stream)
	require.Equal(t, "cancelled", chunk.Chunk)
	require.Equal(t, "req-a", chunk.ToolRequestID)
}

func TestDesktopExecutionWSHandshakeErrors(t *testing.T) {
	server, _, _, _ := newDesktopExecTestServer(t)
	defer server.Close()

	// Несовпадение версии протокола → error + закрытие.
	conn := desktopExecDial(t, server, "operatortoken", "/v1/desktop/execution")
	msg := desktopExecHello(t, conn, "temporality.desktop/2")
	require.Equal(t, "error", msg.Type)
	payload, ok := msg.Payload.(map[string]any)
	require.True(t, ok)
	require.Equal(t, "version_mismatch", payload["code"])
	desktopExecExpectClose(t, conn, websocket.StatusPolicyViolation)

	// Без hello канал не работает.
	conn = desktopExecDial(t, server, "operatortoken", "/v1/desktop/execution")
	raw, err := json.Marshal(desktopClientMessage{Type: "ping"})
	require.NoError(t, err)
	require.NoError(t, conn.Write(context.Background(), websocket.MessageText, raw))
	var response desktopServerMessage
	require.NoError(t, json.Unmarshal(desktopExecReadMessage(t, conn), &response))
	require.Equal(t, "error", response.Type)
	desktopExecExpectClose(t, conn, websocket.StatusPolicyViolation)
}

func TestDesktopExecutionWSUnknownAndTerminalRequests(t *testing.T) {
	server, _, _, _ := newDesktopExecTestServer(t)
	defer server.Close()

	// Неизвестный tool_request_id — 404 до WebSocket upgrade.
	request, err := http.NewRequest("GET", server.URL+"/v1/desktop/execution?tool_request_id=nope", nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer operatortoken")
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	response.Body.Close()
	require.Equal(t, http.StatusNotFound, response.StatusCode)

	// Уже терминальный запрос: status-чанк и done сразу после hello.
	desktopExecRegisterNode(t, server, "node-1")
	body := desktopExecTestReq{RequestID: "req-1", NodeID: "node-1", ArgsJSON: `{}`}.body(t)
	status, _ := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status)
	status, _ = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/cancel", "")
	require.Equal(t, 200, status)

	conn := desktopExecDial(t, server, "operatortoken", "/v1/desktop/execution?tool_request_id=req-1")
	desktopExecHello(t, conn, "temporality.desktop/1")
	chunk := desktopExecReadChunk(t, conn)
	require.Equal(t, "status", chunk.Stream)
	require.Equal(t, "cancelled", chunk.Chunk)
	require.Equal(t, int64(0), *chunk.Seq)
	desktopExecExpectClose(t, conn, websocket.StatusNormalClosure)
}

func TestDesktopExecutionWSConsoleBridge(t *testing.T) {
	server, _, _, _ := newDesktopExecTestServer(t)
	defer server.Close()

	// Мост tool_request_id↔operation_id: при наличии agent.Console живой
	// вывод серверной операции подмешивается в канал исполнения.
	console := agent.NewConsole()
	previous := desktopExecAgentConsole
	desktopExecAgentConsole = console
	t.Cleanup(func() { desktopExecAgentConsole = previous })

	desktopExecRegisterNode(t, server, "node-1")
	body := desktopExecTestReq{
		RequestID: "req-1", NodeID: "node-1", ArgsJSON: `{"command":"go test"}`,
		OperationID: "run-1/turn/01/call-1", Project: "proj-1",
	}.body(t)
	status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status, resp)

	conn := desktopExecDial(t, server, "operatortoken", "/v1/desktop/execution?tool_request_id=req-1")
	desktopExecHello(t, conn, "temporality.desktop/1")

	console.Write("proj-1", "run-1/turn/01/call-1", "stdout", []byte("from console"))
	chunk := desktopExecReadChunk(t, conn)
	require.Equal(t, "req-1", chunk.ToolRequestID)
	require.Equal(t, "stdout", chunk.Stream)
	require.Equal(t, "from console", chunk.Chunk)
	require.Equal(t, int64(0), *chunk.Seq)

	// Чужая операция не попадает в канал.
	console.Write("proj-2", "run-1/turn/01/call-1", "stdout", []byte("foreign"))
	status, _ = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/stream",
		`{"stream":"progress","chunk":"50%"}`)
	require.Equal(t, 200, status)
	chunk = desktopExecReadChunk(t, conn)
	require.Equal(t, "progress", chunk.Stream)
	require.Equal(t, "50%", chunk.Chunk)
	console.Done("proj-1", "run-1/turn/01/call-1", 0)
}

// Канал исполнения работает после «рестарта» ядра: узел дорабатывает запрос
// из пережившей рестарт очереди, подписчик получает живой вывод и терминальный
// статус как обычно.
func TestDesktopExecutionWSStreamsAfterRestart(t *testing.T) {
	server, _, store, _ := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")
	body := desktopExecTestReq{RequestID: "req-1", NodeID: "node-1", ArgsJSON: `{"command":"echo hi"}`}.body(t)
	status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status, resp)
	var created struct {
		ToolRequest desktopToolRequestView `json:"tool_request"`
	}
	require.NoError(t, json.Unmarshal([]byte(resp), &created))
	sessionID := created.ToolRequest.SessionID

	server2, _, _, _ := desktopExecRestart(t, store.runtime)
	defer server2.Close()

	conn := desktopExecDial(t, server2, "operatortoken", "/v1/desktop/execution?tool_request_id=req-1")
	ack := desktopExecHello(t, conn, "temporality.desktop/1")
	require.Equal(t, "hello_ack", ack.Type)

	status, resp = desktopExecPost(t, server2, "operatortoken", "/v1/desktop/tool-requests/req-1/stream",
		`{"stream":"stdout","chunk":"after restart"}`)
	require.Equal(t, 200, status, resp)
	chunk := desktopExecReadChunk(t, conn)
	require.Equal(t, "req-1", chunk.ToolRequestID)
	require.Equal(t, sessionID, chunk.SessionID)
	require.Equal(t, "after restart", chunk.Chunk)
	require.Equal(t, int64(0), *chunk.Seq)

	status, _ = desktopExecPost(t, server2, "operatortoken", "/v1/desktop/tool-requests/req-1/cancel", "")
	require.Equal(t, 200, status)
	chunk = desktopExecReadChunk(t, conn)
	require.Equal(t, "status", chunk.Stream)
	require.Equal(t, "cancelled", chunk.Chunk)
	desktopExecExpectClose(t, conn, websocket.StatusNormalClosure)
}
