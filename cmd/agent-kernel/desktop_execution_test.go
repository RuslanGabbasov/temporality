package main

// Tests for the Tool Request lifecycle (docs/temporality-desktop.md §10.5,
// §10.6, §17.2): payload_hash привязка к точному запросу, expiration,
// авторизация → очередь узла, результат, отмена, ограничение вывода.
//
// Эталонные векторы payload_hash сгенерированы точной копией
// ToolRequest::compute_payload_hash (desktop/crates/protocol/src/execution.rs)
// на serde_json 1.0.154 + sha2 0.10.9 — тех же версиях, что в desktop/Cargo.lock.

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

// desktopExecTestReq собирает тело POST /v1/desktop/tool-requests с корректным
// payload_hash (та же каноническая формула, что и на сервере).
type desktopExecTestReq struct {
	RequestID   string
	NodeID      string
	AgentID     string
	ToolID      string
	ToolVersion string
	ArgsJSON    string
	WorkingDir  string
	WDPresent   bool
	Expiration  *time.Time
	Timeout     *int64
	OperationID string
	Project     string
	TaskID      string
}

func (r desktopExecTestReq) body(t *testing.T) string {
	t.Helper()
	agentID, toolID, toolVersion := r.AgentID, r.ToolID, r.ToolVersion
	if agentID == "" {
		agentID = "agent-1"
	}
	if toolID == "" {
		toolID = "shell"
	}
	if toolVersion == "" {
		toolVersion = "1.0"
	}
	argsJSON := r.ArgsJSON
	if argsJSON == "" {
		argsJSON = "{}"
	}
	var args any
	dec := json.NewDecoder(strings.NewReader(argsJSON))
	dec.UseNumber()
	require.NoError(t, dec.Decode(&args))
	var wd *string
	if r.WDPresent {
		wd = &r.WorkingDir
	}
	hash, err := desktopExecComputeHash(toolID, toolVersion, args, wd)
	require.NoError(t, err)
	fields := map[string]any{
		"request_id":   r.RequestID,
		"agent_id":     agentID,
		"node_id":      r.NodeID,
		"tool_id":      toolID,
		"tool_version": toolVersion,
		"arguments":    args,
		"payload_hash": hash,
	}
	if r.WDPresent {
		fields["working_directory"] = r.WorkingDir
	}
	if r.Expiration != nil {
		fields["expiration"] = r.Expiration.UTC().Format(time.RFC3339Nano)
	}
	if r.Timeout != nil {
		fields["timeout_seconds"] = *r.Timeout
	}
	if r.OperationID != "" {
		fields["operation_id"] = r.OperationID
	}
	if r.Project != "" {
		fields["project"] = r.Project
	}
	if r.TaskID != "" {
		fields["task_id"] = r.TaskID
	}
	raw, err := json.Marshal(fields)
	require.NoError(t, err)
	return string(raw)
}

func TestDesktopExecPayloadHashMatchesRust(t *testing.T) {
	wdWork := "/work"
	wdSrv := "/srv"
	wdEmpty := ""
	wdWin := `C:\Users\test`
	wdUnicode := "/путь/к/каталогу"
	vectors := []struct {
		name    string
		toolID  string
		version string
		args    string
		wd      *string
		want    string
	}{
		{"basic", "shell", "1.0", `{"command":"echo hi"}`, &wdWork,
			"sha256:e11d6ebc436e68f2a7243808af76079c21586991c75c30a61bd274f137781f27"},
		{"no-workdir", "shell", "1.0", `{"command":"echo hi"}`, nil,
			"sha256:9e8688a4dcd7ec1c4f45c9fd8ad8dd95b220ec93830f85e89b3edb2bbd62fd05"},
		{"key-sort", "docker", "2.1.0", `{"b":1,"a":{"z":1,"y":[3,2,1]},"c":true}`, &wdSrv,
			"sha256:9cd3ee59b46aa0c2e54c7b919b0a904fa78e06d3b81ac6ff4f8391d17ccf1e46"},
		{"numbers", "shell", "1.0",
			`{"int":1,"float":1.0,"trailing":1.00,"exp":1e2,"frac":0.1,"tiny":1e-7,"big":12345678901234567890,"neg":-5,"negzero":-0.0,"e16":1.234e16,"pi":3.141592653589793}`,
			nil, "sha256:e34df89faf62adf16aef165e8feac31cc8e4ed0f5b04a5ddaf809ce79a8ab10a"},
		{"strings", "browser", "0.9",
			"{\"q\":\"с \\\"кавычками\\\" и \\nпереносом\\tи \\\\слэшем\",\"u\":\"юникод 😀\",\"html\":\"<b>&</b>\",\"del\":\"\\u007f\",\"ctrl\":\"\\u0001\\u001f\"}",
			&wdWin, "sha256:2058c83af3bc82662f047809de49ab43a72139efdf7b5f5e05a088bc67f64223"},
		{"empty-args", "http", "1.0", `{}`, &wdEmpty,
			"sha256:680fbd174d3a07cab9477237df3e059d589f1e98be110436b875d4f9602dc73f"},
		{"null-args", "files", "1.0", `null`, nil,
			"sha256:c1326e42ac5d7820a2b438d6a1f50e4ae22c1f673bdb21090dedaf176f451a40"},
		{"array-args", "shell", "1.0", `[1,2.5,{"b":"x","a":"y"},null,true]`, nil,
			"sha256:67534d89bfcc526541ad5c0f765fa58ff4d2bfde273658da20ab5929aced5a4b"},
		{"scalar-args", "shell", "1.0", `"just string"`, nil,
			"sha256:f091f11d7c0b1ec4644e8af8c68ee9a75b493c4a0a3d0c18a7ee13e8a314ee38"},
		{"unicode-tool", "шелл", "1.0-β", `{"命令":"выполни"}`, &wdUnicode,
			"sha256:713681cc2c9a8224b657dd8678cf07fd913bea02f3b93d737e5871c9038c02f2"},
	}
	for _, vector := range vectors {
		t.Run(vector.name, func(t *testing.T) {
			var args any
			dec := json.NewDecoder(strings.NewReader(vector.args))
			dec.UseNumber()
			require.NoError(t, dec.Decode(&args))
			got, err := desktopExecComputeHash(vector.toolID, vector.version, args, vector.wd)
			require.NoError(t, err)
			require.Equal(t, vector.want, got)
		})
	}
}

func TestDesktopExecCanonicalPayloadStrings(t *testing.T) {
	// Канонические формы тех же векторов — байт в байт как serde_json::to_vec.
	var args any
	dec := json.NewDecoder(strings.NewReader(`{"command":"echo hi"}`))
	dec.UseNumber()
	require.NoError(t, dec.Decode(&args))
	wd := "/work"
	canonical, err := desktopExecCanonicalPayload("shell", "1.0", args, &wd)
	require.NoError(t, err)
	require.Equal(t,
		`{"arguments":{"command":"echo hi"},"tool_id":"shell","tool_version":"1.0","working_directory":"/work"}`,
		canonical)

	dec = json.NewDecoder(strings.NewReader(
		`{"int":1,"float":1.0,"trailing":1.00,"exp":1e2,"frac":0.1,"tiny":1e-7,"big":12345678901234567890,"neg":-5,"negzero":-0.0,"e16":1.234e16,"pi":3.141592653589793}`))
	dec.UseNumber()
	require.NoError(t, dec.Decode(&args))
	canonical, err = desktopExecCanonicalPayload("shell", "1.0", args, nil)
	require.NoError(t, err)
	require.Equal(t,
		`{"arguments":{"big":12345678901234567890,"e16":1.234e+16,"exp":100.0,"float":1.0,"frac":0.1,"int":1,"neg":-5,"negzero":-0.0,"pi":3.141592653589793,"tiny":1e-7,"trailing":1.0},"tool_id":"shell","tool_version":"1.0","working_directory":null}`,
		canonical)

	dec = json.NewDecoder(strings.NewReader(
		"{\"q\":\"с \\\"кавычками\\\" и \\nпереносом\\tи \\\\слэшем\",\"u\":\"юникод 😀\",\"html\":\"<b>&</b>\",\"del\":\"\\u007f\",\"ctrl\":\"\\u0001\\u001f\"}"))
	dec.UseNumber()
	require.NoError(t, dec.Decode(&args))
	wd = `C:\Users\test`
	canonical, err = desktopExecCanonicalPayload("browser", "0.9", args, &wd)
	require.NoError(t, err)
	want := "{\"arguments\":{\"ctrl\":\"\\u0001\\u001f\",\"del\":\"\u007f\",\"html\":\"<b>&</b>\"," +
		"\"q\":\"с \\\"кавычками\\\" и \\nпереносом\\tи \\\\слэшем\",\"u\":\"юникод 😀\"}," +
		"\"tool_id\":\"browser\",\"tool_version\":\"0.9\",\"working_directory\":\"C:\\\\Users\\\\test\"}"
	require.Equal(t, want, canonical)
}

func TestDesktopExecFormatFloatMatchesSerde(t *testing.T) {
	cases := map[float64]string{
		0:                      "0.0",
		math.Copysign(0, -1):   "-0.0",
		1.0:                    "1.0",
		1234.0:                 "1234.0",
		1234567890123456.0:     "1234567890123456.0",
		1e15:                   "1000000000000000.0",
		1e16:                   "1e+16",
		1.2345678901234568e16:  "1.2345678901234568e+16",
		1.2e16:                 "1.2e+16",
		0.5:                    "0.5",
		0.00001:                "0.00001",
		1e-6:                   "1e-6",
		1.5e-7:                 "1.5e-7",
		2.5e-10:                "2.5e-10",
		0.00012345:             "0.00012345",
		1e30:                   "1e+30",
		1.234e30:               "1.234e+30",
		5e-324:                 "5e-324",
		3.141592653589793:      "3.141592653589793",
		-2.5:                   "-2.5",
		-1e-7:                  "-1e-7",
		1.7976931348623157e308: "1.7976931348623157e+308",
	}
	for input, want := range cases {
		require.Equal(t, want, desktopExecFormatFloat(input), "input %v", input)
	}
}

func TestDesktopExecCanonicalNumberClassification(t *testing.T) {
	cases := map[string]string{
		"0":                        "0",
		"-0":                       "-0.0",
		"1.00":                     "1.0",
		"1e2":                      "100.0",
		"0e0":                      "0.0",
		"18446744073709551615":     "18446744073709551615",
		"18446744073709551616":     "1.8446744073709552e+19",
		"-9223372036854775808":     "-9223372036854775808",
		"-9223372036854775809":     "-9.223372036854776e+18",
		"100000000000000000000000": "1e+23",
	}
	for literal, want := range cases {
		got, err := desktopExecCanonicalNumber(literal)
		require.NoError(t, err)
		require.Equal(t, want, got, "literal %s", literal)
	}
	// serde_json отвергает литерал вне диапазона f64 — сервер тоже.
	_, err := desktopExecCanonicalNumber("1e400")
	require.Error(t, err)
}

func TestDesktopToolRequestLifecycle(t *testing.T) {
	resetSensitiveAuditDedupe()
	server, _, store, sink := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	// Приём запроса ядра: статус authorized, запрос в очереди узла.
	body := desktopExecTestReq{
		RequestID: "req-1", NodeID: "node-1",
		ArgsJSON: `{"command":"echo hi"}`, WorkingDir: "/work", WDPresent: true,
	}.body(t)
	status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status, resp)
	var created struct {
		ToolRequest desktopToolRequestView `json:"tool_request"`
	}
	require.NoError(t, json.Unmarshal([]byte(resp), &created))
	require.Equal(t, "authorized", created.ToolRequest.Status)
	require.NotEmpty(t, created.ToolRequest.SessionID)
	require.Equal(t, "/work", created.ToolRequest.WorkingDir)
	require.Contains(t, sink.types(), "tool.requested")
	require.Contains(t, sink.types(), "tool.authorized")
	require.Contains(t, store.actions(), "tool_request.created")

	// Очередь для узла с фильтрами.
	status, resp = desktopExecGet(t, server, "operatortoken", "/v1/desktop/tool-requests?node_id=node-1&status=authorized")
	require.Equal(t, 200, status, resp)
	var queue struct {
		ToolRequests []desktopToolRequestView `json:"tool_requests"`
	}
	require.NoError(t, json.Unmarshal([]byte(resp), &queue))
	require.Len(t, queue.ToolRequests, 1)
	require.Equal(t, "req-1", queue.ToolRequests[0].RequestID)

	// Живой вывод и переход в running.
	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/stream", `{"stream":"stdout","chunk":"$ echo hi"}`)
	require.Equal(t, 200, status, resp)
	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/stream", `{"stream":"status","chunk":"running"}`)
	require.Equal(t, 200, status, resp)
	require.Contains(t, resp, `"status":"running"`)
	require.Contains(t, sink.types(), "tool.started")
	require.Contains(t, sink.types(), "execution.started")

	// Некорректный stream — 422.
	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/stream", `{"stream":"weird","chunk":"x"}`)
	require.Equal(t, 422, status, resp)
	require.Contains(t, resp, "invalid_stream")

	// Результат завершает запрос; вывод считается маскированным клиентом.
	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/result",
		`{"request_id":"req-1","status":"completed","exit_code":0,"output":"hi\n","redactions":[{"kind":"api_key","count":1}]}`)
	require.Equal(t, 200, status, resp)
	require.Contains(t, sink.types(), "execution.completed")
	require.Contains(t, sink.types(), "tool.completed")
	require.Contains(t, store.actions(), "tool_request.result")

	// operatortoken несёт явный grant «View Sensitive Output» (§5.1/§5.2) —
	// вывод результатов отдаётся, и факт чтения фиксируется аудитом (§5.3).
	status, resp = desktopExecGet(t, server, "operatortoken", "/v1/desktop/tool-requests?node_id=node-1")
	require.Equal(t, 200, status)
	require.NoError(t, json.Unmarshal([]byte(resp), &queue))
	require.Len(t, queue.ToolRequests, 1)
	require.Equal(t, "completed", queue.ToolRequests[0].Status)
	require.NotNil(t, queue.ToolRequests[0].FinishedAt)
	require.NotNil(t, queue.ToolRequests[0].Result)
	require.Equal(t, "hi\n", queue.ToolRequests[0].Result.Output)
	require.Len(t, queue.ToolRequests[0].Result.Redactions, 1)
	require.Contains(t, store.actions(), workspace.AuditOperationOutputViewed)

	// §5.5: тот же пользователь БЕЗ View Sensitive Output (тот же subject,
	// роль operator, но без явного grant) получает метаданные без stdout/stderr.
	var plain struct {
		ToolRequests []desktopToolRequestView `json:"tool_requests"`
	}
	status, resp = desktopExecGet(t, server, "operatortokenplain", "/v1/desktop/tool-requests?node_id=node-1")
	require.Equal(t, 200, status)
	require.NoError(t, json.Unmarshal([]byte(resp), &plain))
	require.Len(t, plain.ToolRequests, 1)
	require.NotNil(t, plain.ToolRequests[0].Result)
	require.Empty(t, plain.ToolRequests[0].Result.Output, "без View Sensitive Output вывод не отдаётся")
	require.Equal(t, "completed", plain.ToolRequests[0].Result.Status, "метаданные результата остаются видны")
	require.Len(t, plain.ToolRequests[0].Result.Redactions, 1)

	// Терминальное состояние финально: повторный результат/отмена/вывод — 409.
	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/result", `{"status":"failed"}`)
	require.Equal(t, 409, status, resp)
	require.Contains(t, resp, "already_finished")
	status, _ = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/cancel", "")
	require.Equal(t, 409, status)
	status, _ = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/stream", `{"stream":"stdout","chunk":"late"}`)
	require.Equal(t, 409, status)
}

func TestDesktopToolRequestFailedResult(t *testing.T) {
	server, _, _, sink := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	body := desktopExecTestReq{RequestID: "req-1", NodeID: "node-1", ArgsJSON: `{"command":"false"}`}.body(t)
	status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status, resp)

	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/result",
		`{"request_id":"req-1","status":"failed","exit_code":1,"output":"boom"}`)
	require.Equal(t, 200, status, resp)
	require.Contains(t, sink.types(), "execution.failed")
	require.Contains(t, sink.types(), "tool.failed")
	require.NotContains(t, sink.types(), "tool.completed")

	// Недопустимый статус результата.
	body = desktopExecTestReq{RequestID: "req-2", NodeID: "node-1", ArgsJSON: `{}`}.body(t)
	status, _ = desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status)
	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-2/result", `{"status":"running"}`)
	require.Equal(t, 422, status, resp)
	require.Contains(t, resp, "invalid_status")
}

func TestDesktopToolRequestDeniedResult(t *testing.T) {
	server, _, _, sink := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	body := desktopExecTestReq{RequestID: "req-1", NodeID: "node-1", ArgsJSON: `{"command":"df -h"}`}.body(t)
	status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status, resp)

	// Отказ политики узла приходит как denied с причиной (§5.2 шаг 8):
	// статус и причина сохраняются — агент видит «denied by policy or the
	// user», а не безмолвный failed без вывода.
	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/result",
		`{"request_id":"req-1","status":"denied","output":"command_not_allowed: команда df не входит в allowlist shell"}`)
	require.Equal(t, 200, status, resp)
	require.Contains(t, sink.types(), "tool.failed")

	status, resp = desktopExecGet(t, server, "operatortoken", "/v1/desktop/tool-requests?node_id=node-1")
	require.Equal(t, 200, status, resp)
	require.Contains(t, resp, `"denied"`)
	require.Contains(t, resp, "command_not_allowed")
}

func TestDesktopToolRequestValidation(t *testing.T) {
	server, _, _, _ := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	// Несовпадение payload_hash → 422 payload_mismatch (§17.2: разрешение
	// привязано к точному запросу).
	good := desktopExecTestReq{RequestID: "req-1", NodeID: "node-1", ArgsJSON: `{"command":"echo hi"}`}.body(t)
	var fields map[string]any
	require.NoError(t, json.Unmarshal([]byte(good), &fields))
	fields["arguments"] = map[string]any{"command": "rm -rf /"}
	tampered, err := json.Marshal(fields)
	require.NoError(t, err)
	status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", string(tampered))
	require.Equal(t, 422, status, resp)
	require.Contains(t, resp, "payload_mismatch")

	// Истёкший срок действия — отказ.
	expired := time.Now().UTC().Add(-time.Minute)
	status, resp = desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests",
		desktopExecTestReq{RequestID: "req-2", NodeID: "node-1", ArgsJSON: `{"command":"ls"}`, Expiration: &expired}.body(t))
	require.Equal(t, 422, status, resp)
	require.Contains(t, resp, "expired")

	// Свежий срок действия — принимается.
	fresh := time.Now().UTC().Add(time.Hour)
	status, _ = desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests",
		desktopExecTestReq{RequestID: "req-2b", NodeID: "node-1", ArgsJSON: `{"command":"ls"}`, Expiration: &fresh}.body(t))
	require.Equal(t, 201, status)

	// Неизвестный узел.
	status, resp = desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests",
		desktopExecTestReq{RequestID: "req-3", NodeID: "node-x", ArgsJSON: `{}`}.body(t))
	require.Equal(t, 422, status, resp)
	require.Contains(t, resp, "unknown_node")

	// Нулевой timeout.
	zeroTimeout := int64(0)
	status, resp = desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests",
		desktopExecTestReq{RequestID: "req-4", NodeID: "node-1", ArgsJSON: `{}`, Timeout: &zeroTimeout}.body(t))
	require.Equal(t, 422, status, resp)
	require.Contains(t, resp, "invalid_timeout")

	// Пустые обязательные поля.
	status, resp = desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", `{"request_id":"req-5"}`)
	require.Equal(t, 422, status, resp)
	require.Contains(t, resp, "invalid_request")

	// Обычный пользователь не может адресовать чужой узел (ядро — может).
	status, resp = desktopExecPost(t, server, "otheroperator", "/v1/desktop/tool-requests",
		desktopExecTestReq{RequestID: "req-6", NodeID: "node-1", ArgsJSON: `{}`}.body(t))
	require.Equal(t, 422, status, resp)
	require.Contains(t, resp, "node_forbidden")

	// Идемпотентная повторная доставка — ок; изменение содержимого под тем же
	// request_id — payload_mismatch (запрос неизменяем, §10.6).
	body := desktopExecTestReq{RequestID: "req-7", NodeID: "node-1", ArgsJSON: `{"command":"echo hi"}`}.body(t)
	status, _ = desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status)
	status, _ = desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 200, status)
	other := desktopExecTestReq{RequestID: "req-7", NodeID: "node-1", ArgsJSON: `{"command":"echo bye"}`}.body(t)
	status, resp = desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", other)
	require.Equal(t, 422, status, resp)
	require.Contains(t, resp, "payload_mismatch")
}

func TestDesktopToolRequestCancelAndIsolation(t *testing.T) {
	server, _, store, sink := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	body := desktopExecTestReq{RequestID: "req-1", NodeID: "node-1", ArgsJSON: `{"command":"sleep 100"}`}.body(t)
	status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status, resp)

	// Чужой пользователь не видит и не управляет запросом.
	status, resp = desktopExecGet(t, server, "readertoken", "/v1/desktop/tool-requests")
	require.Equal(t, 200, status, resp)
	require.Contains(t, resp, `"tool_requests":[]`)
	status, _ = desktopExecPost(t, server, "otheroperator", "/v1/desktop/tool-requests/req-1/cancel", "")
	require.Equal(t, 404, status)
	status, _ = desktopExecPost(t, server, "otheroperator", "/v1/desktop/tool-requests/req-1/result", `{"status":"completed"}`)
	require.Equal(t, 404, status)
	status, _ = desktopExecPost(t, server, "otheroperator", "/v1/desktop/tool-requests/req-1/stream", `{"stream":"stdout","chunk":"x"}`)
	require.Equal(t, 404, status)
	status, _ = desktopExecGet(t, server, "readertoken", "/v1/desktop/tool-requests?node_id=node-1")
	require.Equal(t, 404, status)
	// Управление операциями — RoleOperator: reader получает 403 от gate.
	status, _ = desktopExecPost(t, server, "readertoken", "/v1/desktop/tool-requests/req-1/cancel", "")
	require.Equal(t, 403, status)

	// Отмена — немедленная остановка (§17.2).
	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/cancel", "")
	require.Equal(t, 200, status, resp)
	require.Contains(t, resp, `"status":"cancelled"`)
	require.Contains(t, sink.types(), "tool.cancelled")
	require.Contains(t, sink.types(), "execution.cancelled")
	require.Contains(t, store.actions(), "tool_request.cancelled")

	status, _ = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/cancel", "")
	require.Equal(t, 409, status)
}

func TestDesktopToolResultOutputLimit(t *testing.T) {
	server, _, _, _ := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	body := desktopExecTestReq{RequestID: "req-1", NodeID: "node-1", ArgsJSON: `{}`}.body(t)
	status, _ := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status)

	huge := strings.Repeat("a", desktopExecOutputLimit+1024)
	status, resp := desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/result",
		`{"request_id":"req-1","status":"completed","output":`+strconv.Quote(huge)+`}`)
	require.Equal(t, 200, status, resp)
	var envelope struct {
		Result desktopToolResult `json:"result"`
	}
	require.NoError(t, json.Unmarshal([]byte(resp), &envelope))
	require.True(t, envelope.Result.OutputTruncated)
	require.Len(t, envelope.Result.Output, desktopExecOutputLimit)
}

// Персистентность Local Runtime: после «рестарта» ядра (новый store поверх тех
// же данных) узел и очередь tool requests переживают его, «running»-сессии без
// живого процесса закрываются как failed при чтении, а lifecycle запроса
// продолжается (повторная доставка идемпотентна).
func TestDesktopRuntimeSurvivesRestart(t *testing.T) {
	server, _, store, _ := newDesktopExecTestServer(t)
	defer server.Close()
	desktopExecRegisterNode(t, server, "node-1")

	// req-queue — в очереди узла, req-run уже исполняется.
	status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests",
		desktopExecTestReq{RequestID: "req-queue", NodeID: "node-1", ArgsJSON: `{"command":"ls"}`}.body(t))
	require.Equal(t, 201, status, resp)
	var created struct {
		ToolRequest desktopToolRequestView `json:"tool_request"`
	}
	require.NoError(t, json.Unmarshal([]byte(resp), &created))
	sessionID := created.ToolRequest.SessionID

	status, resp = desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests",
		desktopExecTestReq{RequestID: "req-run", NodeID: "node-1", ArgsJSON: `{"command":"sleep"}`}.body(t))
	require.Equal(t, 201, status, resp)
	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-run/stream",
		`{"stream":"status","chunk":"running"}`)
	require.Equal(t, 200, status, resp)

	// Рестарт ядра: новый store поверх тех же данных.
	server2, d2, _, sink2 := desktopExecRestart(t, store.runtime)
	defer server2.Close()

	// Узел пережил рестарт (heartbeat свежий — connected).
	status, body := desktopExecGet(t, server2, "operatortoken", "/v1/desktop/nodes")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, `"id":"node-1"`)
	require.Contains(t, body, `"connection_state":"connected"`)

	// Очередь пережила рестарт; «running» без живого процесса — failed.
	status, body = desktopExecGet(t, server2, "operatortoken", "/v1/desktop/tool-requests?node_id=node-1")
	require.Equal(t, 200, status, body)
	var queue struct {
		ToolRequests []desktopToolRequestView `json:"tool_requests"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &queue))
	require.Len(t, queue.ToolRequests, 2)
	byID := map[string]desktopToolRequestView{}
	for _, view := range queue.ToolRequests {
		byID[view.RequestID] = view
	}
	require.Equal(t, "authorized", byID["req-queue"].Status)
	require.Equal(t, "failed", byID["req-run"].Status)
	require.NotNil(t, byID["req-run"].FinishedAt)
	require.Nil(t, byID["req-run"].Result)
	require.Contains(t, sink2.types(), "tool.failed")

	// Запрос из очереди дорабатывается после рестарта: идемпотентная
	// повторная доставка возвращает тот же session_id, результат завершает.
	status, resp = desktopExecPost(t, server2, "internaltoken", "/v1/desktop/tool-requests",
		desktopExecTestReq{RequestID: "req-queue", NodeID: "node-1", ArgsJSON: `{"command":"ls"}`}.body(t))
	require.Equal(t, 200, status, resp)
	require.NoError(t, json.Unmarshal([]byte(resp), &created))
	require.Equal(t, sessionID, created.ToolRequest.SessionID)

	status, resp = desktopExecPost(t, server2, "operatortoken", "/v1/desktop/tool-requests/req-queue/result",
		`{"request_id":"req-queue","status":"completed","exit_code":0,"output":"ok"}`)
	require.Equal(t, 200, status, resp)
	require.Contains(t, resp, `"status":"completed"`)

	// Сессии исполнения видны после рестарта (снимок состояния).
	sessions, err := d2.collectExecutionSessions(context.Background(), "operator")
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	statuses := map[string]string{}
	for _, session := range sessions {
		statuses[session.RequestID] = session.Status
	}
	require.Equal(t, "completed", statuses["req-queue"])
	require.Equal(t, "failed", statuses["req-run"])
}
