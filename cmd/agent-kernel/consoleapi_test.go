package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/agent"
)

// consoleAuditCapture — захват аудита чтения консоли (§5.3).
type consoleAuditCapture struct {
	mu     sync.Mutex
	action []string
}

func (c *consoleAuditCapture) record(_ context.Context, actor, action, entityKind, entityID string, details map[string]any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.action = append(c.action, actor+"/"+action+"/"+entityKind+"/"+entityID+"/"+fmt.Sprint(details["read_type"]))
	return nil
}

func (c *consoleAuditCapture) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.action...)
}

// consoleTestServer mounts the console routes the way main wires them: the
// real RBAC gate in front, a registry seeded by the test behind it.
// readertoken несёт явный grant «View Sensitive Output» (§5.1/§5.2): вывод
// консоли — чувствительный stdout/stderr, и ни одна роль не даёт его
// автоматически (admin — тоже нет).
func consoleTestServer(t *testing.T, console *agent.Console) *httptest.Server {
	t.Helper()
	server, _ := consoleTestServerAudited(t, console)
	return server
}

func consoleTestServerAudited(t *testing.T, console *agent.Console) (*httptest.Server, *consoleAuditCapture) {
	t.Helper()
	gate, err := controlplane.NewGate(
		"admintoken:admin:admin:*\n" +
			"readertoken:reader:reader:*:View Sensitive Output\n" +
			"plainreader:plain:reader:*\n" +
			"sensitiveadmin:admin:admin:*:View Sensitive Output\n" +
			"projecttoken:scoped:reader:proj-a")
	require.NoError(t, err)
	mux := http.NewServeMux()
	audits := &consoleAuditCapture{}
	registerConsoleRoutes(mux, consoleDeps{console: console, gate: gate, audit: audits.record})
	server := httptest.NewServer(gate.Authenticate(mux))
	t.Cleanup(server.Close)
	return server, audits
}

func consoleGet(t *testing.T, server *httptest.Server, token, path string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
	require.NoError(t, err)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, string(raw)
}

func TestConsoleSnapshotEndpointContract(t *testing.T) {
	console := agent.NewConsole()
	console.Write("p1", "op-json", "stdout", []byte("out-line\n"))
	console.Write("p1", "op-json", "stderr", []byte("err-line\n"))
	code := 3
	console.Done("p1", "op-json", code)
	server := consoleTestServer(t, console)

	status, body := consoleGet(t, server, "readertoken", "/v1/agent/console/op-json?project=p1")
	require.Equal(t, 200, status, body)
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &payload), body)
	require.Equal(t, "op-json", payload["operation_id"])
	require.Equal(t, "console://op-json", payload["console_uri"], "the approved §2 scheme must ride the response")
	require.Equal(t, "out-line\n", payload["stdout_tail"])
	require.Equal(t, "err-line\n", payload["stderr_tail"])
	require.InDelta(t, float64(len("out-line\n")+len("err-line\n")), payload["bytes"], 0)
	require.InDelta(t, float64(2), payload["lines"], 0)
	require.Equal(t, false, payload["truncated"])
	require.Equal(t, true, payload["done"])
	require.InDelta(t, float64(code), payload["exit_code"], 0)
}

func TestConsoleSnapshotUnknownOperationIs404(t *testing.T) {
	server := consoleTestServer(t, agent.NewConsole())
	status, body := consoleGet(t, server, "readertoken", "/v1/agent/console/missing?project=p1")
	require.Equal(t, 404, status, body)
}

func TestConsoleStreamDeliversFramesAndDoneWithExitCode(t *testing.T) {
	console := agent.NewConsole()
	console.Write("p1", "op-live", "stdout", []byte("first\n"))
	server := consoleTestServer(t, console)

	responseCh := make(chan string, 1)
	go func() {
		request, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/agent/console/op-live/stream?project=p1", nil)
		request.Header.Set("Authorization", "Bearer readertoken")
		response, err := server.Client().Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		responseCh <- string(raw)
	}()
	// Give the handler time to attach its subscription, then stream and finish.
	time.Sleep(200 * time.Millisecond)
	console.Write("p1", "op-live", "stderr", []byte("boom\n"))
	console.Done("p1", "op-live", 7)

	select {
	case body := <-responseCh:
		require.Contains(t, body, "event: stdout\ndata: {\"chunk\":\"first\\n\",\"seq\":1}", body)
		require.Contains(t, body, "event: stderr\ndata: {\"chunk\":\"boom\\n\",\"seq\":2}", body)
		require.Contains(t, body, "event: done\ndata: {\"exit_code\":7,\"last_seq\":2}", body)
		// done must close the stream: it is the last frame.
		require.True(t, strings.HasSuffix(body, "event: done\ndata: {\"exit_code\":7,\"last_seq\":2}\n\n"))
	case <-time.After(5 * time.Second):
		t.Fatal("the stream must end once the operation is done")
	}
}

func TestConsoleStreamTailTrueSkipsBacklog(t *testing.T) {
	console := agent.NewConsole()
	console.Write("p1", "op-tail", "stdout", []byte("old\n"))
	server := consoleTestServer(t, console)

	responseCh := make(chan string, 1)
	go func() {
		request, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/agent/console/op-tail/stream?project=p1&tail=true", nil)
		request.Header.Set("Authorization", "Bearer readertoken")
		response, err := server.Client().Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		responseCh <- string(raw)
	}()
	time.Sleep(200 * time.Millisecond)
	console.Write("p1", "op-tail", "stdout", []byte("new\n"))
	console.Done("p1", "op-tail", 0)

	select {
	case body := <-responseCh:
		require.NotContains(t, body, "old\n", "tail=true must not replay the backlog")
		require.Contains(t, body, "event: stdout\ndata: {\"chunk\":\"new\\n\",\"seq\":2}", body)
		// Exit code 0 is a real result, not "unknown": the done frame must
		// carry it explicitly (the §6 contract — done-фрейм c exit_code), а
		// вместе с ним — финальный cursor потока (§9.1).
		require.Contains(t, body, "event: done\ndata: {\"exit_code\":0,\"last_seq\":2}", body)
	case <-time.After(5 * time.Second):
		t.Fatal("the stream must end once the operation is done")
	}
}

func TestConsoleStreamFinishedOperationStillEndsWithDone(t *testing.T) {
	// A subscriber arriving after completion gets the tail backlog and the
	// done frame — no hang, no error (the §6 "buffer tail after completion").
	console := agent.NewConsole()
	console.Write("p1", "op-finished", "stdout", []byte("final\n"))
	console.Done("p1", "op-finished", 2)
	server := consoleTestServer(t, console)

	request, err := http.NewRequest(http.MethodGet, server.URL+"/v1/agent/console/op-finished/stream?project=p1", nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer readertoken")
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	body := string(raw)
	require.Contains(t, body, "event: stdout\ndata: {\"chunk\":\"final\\n\",\"seq\":1}", body)
	require.Contains(t, body, "event: done\ndata: {\"exit_code\":2,\"last_seq\":1}", body)
}

func TestConsoleStreamSubscribesBeforeFirstChunk(t *testing.T) {
	// §6 lazy flow: the UI attaches when the run_command row expands —
	// typically before the command has produced any output (the journal
	// event only appears after the tool returns). The subscription must
	// register the operation and go live with the first chunk; a framed
	// error here would break the primary "watch it run" scenario.
	console := agent.NewConsole()
	server := consoleTestServer(t, console)

	responseCh := make(chan string, 1)
	go func() {
		request, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/agent/console/op-early/stream?project=p1", nil)
		request.Header.Set("Authorization", "Bearer readertoken")
		response, err := server.Client().Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		responseCh <- string(raw)
	}()
	time.Sleep(200 * time.Millisecond)
	console.Write("p1", "op-early", "stdout", []byte("live\n"))
	console.Done("p1", "op-early", 0)

	select {
	case body := <-responseCh:
		require.Contains(t, body, "event: stdout\ndata: {\"chunk\":\"live\\n\",\"seq\":1}", body)
		require.Contains(t, body, "event: done\ndata: {\"exit_code\":0,\"last_seq\":1}", body)
	case <-time.After(5 * time.Second):
		t.Fatal("the stream must end once the operation is done")
	}
}

func TestConsoleStreamTailParamAcceptsClientSpelling(t *testing.T) {
	// The stream client sends ?tail=1 (consoleStream.ts); the contract
	// spelling "true" must behave identically — the backlog stays out.
	console := agent.NewConsole()
	console.Write("p1", "op-one", "stdout", []byte("old\n"))
	server := consoleTestServer(t, console)

	responseCh := make(chan string, 1)
	go func() {
		request, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/agent/console/op-one/stream?project=p1&tail=1", nil)
		request.Header.Set("Authorization", "Bearer readertoken")
		response, err := server.Client().Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		responseCh <- string(raw)
	}()
	time.Sleep(200 * time.Millisecond)
	console.Write("p1", "op-one", "stdout", []byte("new\n"))
	console.Done("p1", "op-one", 0)

	select {
	case body := <-responseCh:
		require.NotContains(t, body, "old\n", "?tail=1 must skip the backlog like ?tail=true")
		require.Contains(t, body, "event: stdout\ndata: {\"chunk\":\"new\\n\",\"seq\":2}", body)
	case <-time.After(5 * time.Second):
		t.Fatal("the stream must end once the operation is done")
	}
}

func TestConsoleStreamNilRegistryFramedError(t *testing.T) {
	// Only a nil registry can fail a subscribe now (an unknown operation
	// auto-registers); SSE headers are already out, so the miss is a framed
	// error event.
	server := consoleTestServer(t, nil)
	request, err := http.NewRequest(http.MethodGet, server.URL+"/v1/agent/console/missing/stream?project=p1", nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer readertoken")
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Contains(t, string(raw), "event: error")
}

// ── Authorization: the same wall as GET /v1/agent/runs ───────────────────────

func TestConsoleAuthorization(t *testing.T) {
	console := agent.NewConsole()
	console.Write("p1", "op-auth", "stdout", []byte("secret-ish output"))
	server := consoleTestServer(t, console)

	t.Run("enabled gate rejects anonymous", func(t *testing.T) {
		status, _ := consoleGet(t, server, "", "/v1/agent/console/op-auth?project=p1")
		require.Equal(t, 401, status)
	})
	t.Run("foreign project token is forbidden", func(t *testing.T) {
		status, _ := consoleGet(t, server, "projecttoken", "/v1/agent/console/op-auth?project=p1")
		require.Equal(t, 403, status)
	})
	t.Run("missing project parameter is 400", func(t *testing.T) {
		status, _ := consoleGet(t, server, "readertoken", "/v1/agent/console/op-auth")
		require.Equal(t, 400, status)
	})
	t.Run("authorized reader sees the tail", func(t *testing.T) {
		status, body := consoleGet(t, server, "readertoken", "/v1/agent/console/op-auth?project=p1")
		require.Equal(t, 200, status)
		require.Contains(t, body, "secret-ish output")
	})
	t.Run("reader without View Sensitive Output is forbidden", func(t *testing.T) {
		// §5.5: наличие/факт операции ≠ чтение вывода: без права — 403.
		status, body := consoleGet(t, server, "plainreader", "/v1/agent/console/op-auth?project=p1")
		require.Equal(t, 403, status, body)
		require.NotContains(t, body, "secret-ish output")
	})
	t.Run("admin role does not carry View Sensitive Output", func(t *testing.T) {
		// §5.2: администраторская роль ≠ автоматический доступ к содержимому:
		// без явного grant — 403.
		status, body := consoleGet(t, server, "admintoken", "/v1/agent/console/op-auth?project=p1")
		require.Equal(t, 403, status, body)
		require.NotContains(t, body, "secret-ish output")
	})
	t.Run("explicit grant works for any role", func(t *testing.T) {
		status, body := consoleGet(t, server, "sensitiveadmin", "/v1/agent/console/op-auth?project=p1")
		require.Equal(t, 200, status, body)
		require.Contains(t, body, "secret-ish output")
	})
	t.Run("stream endpoint enforces the same wall", func(t *testing.T) {
		status, _ := consoleGet(t, server, "projecttoken", "/v1/agent/console/op-auth/stream?project=p1")
		require.Equal(t, 403, status)
		status, _ = consoleGet(t, server, "", "/v1/agent/console/op-auth/stream?project=p1")
		require.Equal(t, 401, status)
	})
}

func TestConsoleProjectIsolationOverHTTP(t *testing.T) {
	console := agent.NewConsole()
	console.Write("p1", "op-shared", "stdout", []byte("from-p1"))
	server := consoleTestServer(t, console)
	status, body := consoleGet(t, server, "readertoken", "/v1/agent/console/op-shared?project=p2")
	require.Equal(t, 404, status, "another project's operation id must not resolve: %s", body)
}

// ── §5.3 Аудит и §5.4 маскирование ─────────────────────────────────────

func TestConsoleSensitiveViewIsAuditedAndRedacted(t *testing.T) {
	resetSensitiveAuditDedupe()
	console := agent.NewConsole()
	// Вывод с секретом: маскируется до передачи клиенту (§5.4).
	console.Write("p1", "op-audit", "stdout", []byte("key ghp_abcdefghijklmnopqrstuvwxyz123456 done"))
	console.Done("p1", "op-audit", 0)
	server, audits := consoleTestServerAudited(t, console)

	status, body := consoleGet(t, server, "readertoken", "/v1/agent/console/op-audit?project=p1")
	require.Equal(t, 200, status, body)
	require.NotContains(t, body, "ghp_abcdefghijklmnopqrstuvwxyz123456", "секрет маскируется до передачи клиенту")
	require.Contains(t, body, "redacted:github_token", "< и > экранируются JSON-кодировщиком")

	// §5.3: фактическое чтение вывода создаёт запись аудита.
	require.Equal(t, []string{"reader/sensitive_output.viewed/operation/op-audit/open"}, audits.all())

	// Повторный UI-кадр с тем же содержимым не создаёт новую запись.
	status, _ = consoleGet(t, server, "readertoken", "/v1/agent/console/op-audit?project=p1")
	require.Equal(t, 200, status)
	require.Len(t, audits.all(), 1, "повторный просмотр того же содержимого не спамит аудит")

	// Отказ по праву — без чтения и без записи аудита.
	status, _ = consoleGet(t, server, "plainreader", "/v1/agent/console/op-audit?project=p1")
	require.Equal(t, 403, status)
	require.Len(t, audits.all(), 1)
}

// ── §9 Terminal Output: потоковое обновление (cursor/resume/потери) ─────────

// consoleSSEFrame — один прочитанный SSE-фрейм потока консоли.
type consoleSSEFrame struct {
	Event string
	Data  map[string]any
}

// openConsoleSSE открывает поток и возвращает reader фреймов.
func openConsoleSSE(t *testing.T, server *httptest.Server, token, path string) (*http.Response, *bufio.Reader) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	return response, bufio.NewReader(response.Body)
}

// readConsoleSSE читает один SSE-фрейм (блокирующе; тест синхронно управляет
// записью — зависание ловит общий timeout go test).
func readConsoleSSE(t *testing.T, reader *bufio.Reader) consoleSSEFrame {
	t.Helper()
	frame := consoleSSEFrame{}
	for {
		line, err := reader.ReadString('\n')
		require.NoError(t, err, "stream must not end before the done frame")
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if frame.Event != "" {
				return frame
			}
			continue
		}
		if rest, ok := strings.CutPrefix(line, "event: "); ok {
			frame.Event = rest
		} else if rest, ok := strings.CutPrefix(line, "data: "); ok {
			require.NoError(t, json.Unmarshal([]byte(rest), &frame.Data), rest)
		}
	}
}

func TestConsoleStreamResumesWithFromSeqAfterReconnect(t *testing.T) {
	console := agent.NewConsole()
	console.Write("p1", "op-resume", "stdout", []byte("one\n"))
	console.Write("p1", "op-resume", "stderr", []byte("two\n"))
	server := consoleTestServer(t, console)

	// Клиент читает первые два чанка и «теряет сеть».
	response, reader := openConsoleSSE(t, server, "readertoken", "/v1/agent/console/op-resume/stream?project=p1&from_seq=0")
	first := readConsoleSSE(t, reader)
	require.Equal(t, "stdout", first.Event)
	require.EqualValues(t, 1, first.Data["seq"])
	second := readConsoleSSE(t, reader)
	require.Equal(t, "stderr", second.Event)
	require.EqualValues(t, 2, second.Data["seq"])
	response.Body.Close()

	// Операция продолжается и завершается во время разрыва.
	console.Write("p1", "op-resume", "stdout", []byte("three\n"))
	console.Done("p1", "op-resume", 0)

	// Переподключение с курсора: без дублей и без потерь (§9.1).
	response, reader = openConsoleSSE(t, server, "readertoken", "/v1/agent/console/op-resume/stream?project=p1&from_seq=2")
	defer response.Body.Close()
	third := readConsoleSSE(t, reader)
	require.Equal(t, "stdout", third.Event)
	require.EqualValues(t, 3, third.Data["seq"])
	require.Equal(t, "three\n", third.Data["chunk"])
	done := readConsoleSSE(t, reader)
	require.Equal(t, "done", done.Event)
	require.EqualValues(t, 3, done.Data["last_seq"])
	require.EqualValues(t, 0, done.Data["exit_code"])
}

func TestConsoleStreamMarksLossWhenReplayEvicted(t *testing.T) {
	// Большой объём: replay-бюджет (256 KiB) вытесняет ранние чанки —
	// подписчик со старым курсором получает честный маркер потери (§9.1).
	console := agent.NewConsole()
	const chunks = 400
	payload := strings.Repeat("x", 2048)
	for i := 0; i < chunks; i++ {
		console.Write("p1", "op-big", "stdout", []byte(payload))
	}
	console.Done("p1", "op-big", 0)
	server := consoleTestServer(t, console)

	response, reader := openConsoleSSE(t, server, "readertoken", "/v1/agent/console/op-big/stream?project=p1&from_seq=0")
	defer response.Body.Close()
	first := readConsoleSSE(t, reader)
	require.Equal(t, "dropped", first.Event, "потерянный начало вывода маркируется явно")
	require.EqualValues(t, 1, first.Data["from_seq"])
	require.Greater(t, first.Data["to_seq"].(float64), float64(0))

	last := consoleSSEFrame{}
	for {
		frame := readConsoleSSE(t, reader)
		if frame.Event == "done" {
			last = frame
			break
		}
		require.Equal(t, "stdout", frame.Event)
	}
	require.EqualValues(t, chunks, last.Data["last_seq"], "done несёт финальный cursor")
	require.EqualValues(t, 0, last.Data["exit_code"])

	// Завершение операции во время переподключения (§9.2): клиент вернулся
	// после done — получает недостающий хвост и финальный статус.
	response2, reader2 := openConsoleSSE(t, server, "readertoken",
		fmt.Sprintf("/v1/agent/console/op-big/stream?project=p1&from_seq=%d", chunks-2))
	defer response2.Body.Close()
	tail1 := readConsoleSSE(t, reader2)
	require.Equal(t, "stdout", tail1.Event)
	require.EqualValues(t, chunks-1, tail1.Data["seq"])
	tail2 := readConsoleSSE(t, reader2)
	require.EqualValues(t, chunks, tail2.Data["seq"])
	done := readConsoleSSE(t, reader2)
	require.Equal(t, "done", done.Event)
	require.EqualValues(t, chunks, done.Data["last_seq"])
}

func TestConsoleStreamMultipleSubscribersOverHTTP(t *testing.T) {
	// Несколько подписчиков (§9.2): оба потока получают весь вывод и done.
	console := agent.NewConsole()
	server := consoleTestServer(t, console)

	bodies := make(chan string, 2)
	for i := 0; i < 2; i++ {
		go func() {
			request, _ := http.NewRequest(http.MethodGet,
				server.URL+"/v1/agent/console/op-multi/stream?project=p1&from_seq=0", nil)
			request.Header.Set("Authorization", "Bearer readertoken")
			response, err := server.Client().Do(request)
			require.NoError(t, err)
			defer response.Body.Close()
			raw, _ := io.ReadAll(response.Body)
			bodies <- string(raw)
		}()
	}
	time.Sleep(200 * time.Millisecond)
	console.Write("p1", "op-multi", "stdout", []byte("shared\n"))
	console.Done("p1", "op-multi", 5)

	for i := 0; i < 2; i++ {
		select {
		case body := <-bodies:
			require.Contains(t, body, "event: stdout", body)
			require.Contains(t, body, "\"seq\":1", body)
			require.Contains(t, body, "event: done\ndata: {\"exit_code\":5,\"last_seq\":1}", body)
		case <-time.After(5 * time.Second):
			t.Fatal("both subscribers must see the stream end")
		}
	}
}

func TestConsoleStreamRejectsBadFromSeq(t *testing.T) {
	console := agent.NewConsole()
	console.Write("p1", "op-bad", "stdout", []byte("x"))
	server := consoleTestServer(t, console)
	for _, raw := range []string{"abc", "-1", "1.5"} {
		status, body := consoleGet(t, server, "readertoken",
			"/v1/agent/console/op-bad/stream?project=p1&from_seq="+raw)
		require.Equal(t, 400, status, body)
	}
}
