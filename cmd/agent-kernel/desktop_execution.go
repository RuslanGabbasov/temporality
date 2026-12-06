package main

// Tool Requests и WS-канал исполнения Desktop-протокола (§10.5–§10.7, §17.2):
//
//   POST /v1/desktop/tool-requests             — приём ToolRequest (от ядра/агента)
//   GET  /v1/desktop/tool-requests             — очередь запросов для узла
//   POST /v1/desktop/tool-requests/{id}/result — завершение (ToolResult)
//   POST /v1/desktop/tool-requests/{id}/cancel — отмена (немедленная остановка)
//   POST /v1/desktop/tool-requests/{id}/stream — приём чанков вывода от узла
//   GET  /v1/desktop/execution                 — WS-канал ExecutionStreamChunk
//
// Инварианты §17.2: разрешение привязано к точному запросу (payload_hash =
// sha256 канонического JSON в точности как ToolRequest::compute_payload_hash
// в desktop/crates/protocol/src/execution.rs), запрос неизменяем после
// авторизации (изменение аргументов — новый запрос), ограниченный срок
// действия, немедленная остановка через cancel/отзыв узла, журналирование
// всех операций. Вывод считается уже маскированным клиентом (Result
// Inspection §17.3); сервер дополнительно ограничивает размер output.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/agent"
)

const (
	desktopExecProtocolVersion = "temporality.desktop/1"
	desktopExecBodyLimit       = 1 << 20   // тело HTTP-команды
	desktopExecWSReadLimit     = 64 << 10  // кадр WS от клиента
	desktopExecOutputLimit     = 256 << 10 // жёсткий предел output результата
	desktopExecSubBuffer       = 512       // бюджет кадров на подписчика (медленный потребитель теряет кадры)

	desktopExecHandshakeTimeout = 15 * time.Second
	desktopExecWriteTimeout     = 5 * time.Second
)

// Статусы ToolRequest (protocol::execution::ToolRequestStatus, snake_case).
const (
	desktopExecStatusAuthorized = "authorized"
	desktopExecStatusAwaiting   = "awaiting_human"
	desktopExecStatusRunning    = "running"
	desktopExecStatusCompleted  = "completed"
	desktopExecStatusFailed     = "failed"
	desktopExecStatusDenied     = "denied"
	desktopExecStatusCancelled  = "cancelled"
)

func desktopExecIsTerminal(status string) bool {
	switch status {
	case desktopExecStatusCompleted, desktopExecStatusFailed, desktopExecStatusDenied, desktopExecStatusCancelled:
		return true
	}
	return false
}

// errDesktopExecPayloadMismatch — §17.2: разрешение привязано к точному
// запросу, изменение содержимого под тем же request_id отклоняется.
var errDesktopExecPayloadMismatch = &desktopAPIError{
	Code: "payload_mismatch", Message: "payload_hash does not match the request payload",
}

// ---------------------------------------------------------------------------
// Модели (protocol::execution): недостающие поля §10.6 живут рядом с
// неизменяемой desktopmodel.go.
// ---------------------------------------------------------------------------

// desktopToolRequestPayload — тело POST /v1/desktop/tool-requests:
// desktopToolRequest плюс поля §10.6, отсутствующие в базовой модели, и
// привязка tool_request_id↔operation_id для моста с agent.Console.
type desktopToolRequestPayload struct {
	desktopToolRequest
	ExpectedResultSchema  json.RawMessage `json:"expected_result_schema,omitempty"`
	RiskContext           json.RawMessage `json:"risk_context,omitempty"`
	RequestedCapabilities []string        `json:"requested_capabilities,omitempty"`
	OperationID           string          `json:"operation_id,omitempty"`
	Project               string          `json:"project,omitempty"`
}

// desktopToolRequestView — вид запроса в очереди узла: payload плюс
// состояние жизненного цикла.
type desktopToolRequestView struct {
	desktopToolRequestPayload
	SessionID  string             `json:"session_id"`
	Status     string             `json:"status"`
	StartedAt  time.Time          `json:"started_at"`
	FinishedAt *time.Time         `json:"finished_at,omitempty"`
	Result     *desktopToolResult `json:"result,omitempty"`
}

// desktopToolResult — результат локального инструмента
// (protocol::execution::ToolResult). Недоверенные данные: клиент маскирует
// их до отправки, сервер ограничивает размер output.
type desktopToolResult struct {
	RequestID       string                 `json:"request_id"`
	Status          string                 `json:"status"`
	ExitCode        *int                   `json:"exit_code,omitempty"`
	Output          string                 `json:"output,omitempty"`
	OutputTruncated bool                   `json:"output_truncated,omitempty"`
	ResultData      json.RawMessage        `json:"result_data,omitempty"`
	Redactions      []desktopToolRedaction `json:"redactions,omitempty"`
	Provenance      *desktopToolProvenance `json:"provenance,omitempty"`
	FinishedAt      *time.Time             `json:"finished_at,omitempty"`
}

type desktopToolRedaction struct {
	Kind  string `json:"kind"`
	Count uint32 `json:"count"`
}

type desktopToolProvenance struct {
	NodeID      string     `json:"node_id"`
	SessionID   string     `json:"session_id"`
	ToolID      string     `json:"tool_id"`
	ObservedAt  *time.Time `json:"observed_at,omitempty"`
	ContentHash string     `json:"content_hash,omitempty"`
}

// desktopToolStreamInput — тело POST /v1/desktop/tool-requests/{id}/stream:
// живой вывод узла (stdout|stderr|status|progress).
type desktopToolStreamInput struct {
	Stream string `json:"stream"`
	Chunk  string `json:"chunk"`
}

// desktopExecRequestRec — серверное состояние одного tool request: запрос
// неизменяем после приёма, меняются только статус, результат и метки времени.
type desktopExecRequestRec struct {
	userID     string
	payload    desktopToolRequestPayload
	status     string
	sessionID  string
	startedAt  time.Time
	finishedAt *time.Time
	result     *desktopToolResult
}

func (rec *desktopExecRequestRec) view() desktopToolRequestView {
	return desktopToolRequestView{
		desktopToolRequestPayload: rec.payload,
		SessionID:                 rec.sessionID,
		Status:                    rec.status,
		StartedAt:                 rec.startedAt,
		FinishedAt:                rec.finishedAt,
		Result:                    rec.result,
	}
}

// desktopExecFrame — кадр bus канала исполнения. seq назначает WS-соединение
// при отправке (монотонный счётчик соединения). Terminal означает, что запрос
// перешёл в терминальный статус — подписчик одиночного запроса получает
// status-чанк и done.
type desktopExecFrame struct {
	ToolRequestID string
	SessionID     string
	Stream        string
	Chunk         string
	Terminal      bool
}

// desktopExecSub — подписчик WS-канала исполнения. requestID == "" — все
// активные запросы пользователя.
type desktopExecSub struct {
	userID    string
	requestID string
	ch        chan desktopExecFrame
}

// ---------------------------------------------------------------------------
// Payload hash: точный Go-порт ToolRequest::compute_payload_hash
// ---------------------------------------------------------------------------

// desktopExecComputeHash — sha256 канонического JSON существенных полей
// запроса с префиксом "sha256:". Формула В ТОЧНОСТИ повторяет Rust
// (desktop/crates/protocol/src/execution.rs): канонический объект
// {"tool_id","tool_version","arguments","working_directory"} сериализуется
// serde_json::to_vec, от него берётся SHA-256. serde_json без preserve_order
// печатает ключи объектов в лексикографическом порядке байт (Map = BTreeMap),
// компактно, с числовыми формами serde_json и без HTML-экранирования.
// workingDirectory == nil соответствует Rust Option::None (JSON null).
func desktopExecComputeHash(toolID, toolVersion string, arguments any, workingDirectory *string) (string, error) {
	canonical, err := desktopExecCanonicalPayload(toolID, toolVersion, arguments, workingDirectory)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonical))
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func desktopExecCanonicalPayload(toolID, toolVersion string, arguments any, workingDirectory *string) (string, error) {
	args, err := desktopExecCanonicalValue(arguments)
	if err != nil {
		return "", err
	}
	wd := "null"
	if workingDirectory != nil {
		wd = desktopExecSerdeString(*workingDirectory)
	}
	return `{"arguments":` + args +
		`,"tool_id":` + desktopExecSerdeString(toolID) +
		`,"tool_version":` + desktopExecSerdeString(toolVersion) +
		`,"working_directory":` + wd + `}`, nil
}

// desktopExecCanonicalValue сериализует значение в форме serde_json::to_vec.
func desktopExecCanonicalValue(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "null", nil
	case bool:
		if x {
			return "true", nil
		}
		return "false", nil
	case string:
		return desktopExecSerdeString(x), nil
	case json.Number:
		return desktopExecCanonicalNumber(x.String())
	case json.RawMessage:
		var parsed any
		dec := json.NewDecoder(bytes.NewReader(x))
		dec.UseNumber()
		if err := dec.Decode(&parsed); err != nil {
			return "", err
		}
		return desktopExecCanonicalValue(parsed)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return "", fmt.Errorf("non-finite number")
		}
		return desktopExecFormatFloat(x), nil
	case float32:
		return desktopExecCanonicalValue(float64(x))
	case int:
		return strconv.FormatInt(int64(x), 10), nil
	case int32:
		return strconv.FormatInt(int64(x), 10), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case uint:
		return strconv.FormatUint(uint64(x), 10), nil
	case uint32:
		return strconv.FormatUint(uint64(x), 10), nil
	case uint64:
		return strconv.FormatUint(x, 10), nil
	case map[string]any:
		keys := make([]string, 0, len(x))
		for key := range x {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		var sb strings.Builder
		sb.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(desktopExecSerdeString(key))
			sb.WriteByte(':')
			part, err := desktopExecCanonicalValue(x[key])
			if err != nil {
				return "", err
			}
			sb.WriteString(part)
		}
		sb.WriteByte('}')
		return sb.String(), nil
	case []any:
		var sb strings.Builder
		sb.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				sb.WriteByte(',')
			}
			part, err := desktopExecCanonicalValue(item)
			if err != nil {
				return "", err
			}
			sb.WriteString(part)
		}
		sb.WriteByte(']')
		return sb.String(), nil
	default:
		// Прочие Go-типы (map[string]string и т.п.) откатываются к JSON и
		// канонизируются повторно.
		raw, err := json.Marshal(x)
		if err != nil {
			return "", err
		}
		return desktopExecCanonicalValue(json.RawMessage(raw))
	}
}

// desktopExecCanonicalNumber печатает числовой литерал в форме serde_json:
// целый литерал в диапазоне u64/i64 остаётся целым, всё остальное (включая
// "-0" — serde сохраняет знак через f64) проходит через f64 и кратчайшее
// представление ryu (см. desktopExecFormatFloat).
func desktopExecCanonicalNumber(literal string) (string, error) {
	if literal == "" {
		return "", fmt.Errorf("empty number")
	}
	if !strings.ContainsAny(literal, ".eE") && literal != "-0" {
		if !strings.HasPrefix(literal, "-") {
			if u, err := strconv.ParseUint(literal, 10, 64); err == nil {
				return strconv.FormatUint(u, 10), nil
			}
		} else if i, err := strconv.ParseInt(literal, 10, 64); err == nil {
			return strconv.FormatInt(i, 10), nil
		}
	}
	f, err := strconv.ParseFloat(literal, 64)
	if err != nil {
		return "", fmt.Errorf("number %q out of range", literal)
	}
	return desktopExecFormatFloat(f), nil
}

// desktopExecFormatFloat печатает f64 в точной форме ryu::Buffer::format_finite
// (serde_json): "1.0", "0.001", "1e-6", "1.234e+16". Свёртка числа коротким
// 'e'-представлением strconv даёт те же кратчайшие цифры, что и ryu.
func desktopExecFormatFloat(f float64) string {
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}
	s := strconv.FormatFloat(f, 'e', -1, 64)
	negative := s[0] == '-'
	if negative {
		s = s[1:]
	}
	mantissa, expPart, _ := strings.Cut(s, "e")
	exp, err := strconv.Atoi(expPart)
	if err != nil {
		return s // недостижимо: FormatFloat всегда даёт целый показатель
	}
	digits := strings.Replace(mantissa, ".", "", 1)
	length := len(digits)
	kk := exp + 1 // 10^(kk-1) <= |f| < 10^kk
	k := kk - length
	var out string
	switch {
	case k >= 0 && kk <= 16:
		out = digits + strings.Repeat("0", k) + ".0"
	case kk > 0 && kk <= 16:
		out = digits[:kk] + "." + digits[kk:]
	case kk > -5 && kk <= 0:
		out = "0." + strings.Repeat("0", -kk) + digits
	case length == 1:
		out = digits + "e" + desktopExecExponent(kk-1)
	default:
		out = digits[:1] + "." + digits[1:] + "e" + desktopExecExponent(kk-1)
	}
	if negative {
		out = "-" + out
	}
	return out
}

func desktopExecExponent(n int) string {
	if n >= 0 {
		return "+" + strconv.Itoa(n)
	}
	return "-" + strconv.Itoa(-n)
}

// desktopExecSerdeString экранирует строку как serde_json: \", \\,
// \b \f \n \r \t, \u00xx для прочих управляющих; остальное — сырой UTF-8
// (в отличие от HTML-экранирования encoding/json).
func desktopExecSerdeString(s string) string {
	var sb strings.Builder
	sb.Grow(len(s) + 2)
	sb.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			sb.WriteString(`\"`)
		case '\\':
			sb.WriteString(`\\`)
		case '\b':
			sb.WriteString(`\b`)
		case '\f':
			sb.WriteString(`\f`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		default:
			if r < 0x20 {
				const hexDigits = "0123456789abcdef"
				sb.WriteString(`\u00`)
				sb.WriteByte(hexDigits[r>>4])
				sb.WriteByte(hexDigits[r&0xf])
			} else {
				sb.WriteRune(r)
			}
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// ---------------------------------------------------------------------------
// Bus канала исполнения
// ---------------------------------------------------------------------------

func (r *desktopNodeRegistry) subscribeExec(userID, requestID string) *desktopExecSub {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensureLocked()
	sub := &desktopExecSub{
		userID:    userID,
		requestID: requestID,
		ch:        make(chan desktopExecFrame, desktopExecSubBuffer),
	}
	r.subs[sub] = struct{}{}
	return sub
}

func (r *desktopNodeRegistry) unsubscribeExec(sub *desktopExecSub) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.subs, sub)
}

// broadcastExecLocked раздаёт кадр подписчикам владельца запроса. Медленный
// потребитель теряет кадры, но никогда не блокирует публикатор.
func (r *desktopNodeRegistry) broadcastExecLocked(frame desktopExecFrame, owner string) {
	for sub := range r.subs {
		if sub.userID != owner {
			continue
		}
		if sub.requestID != "" && sub.requestID != frame.ToolRequestID {
			continue
		}
		select {
		case sub.ch <- frame:
		default:
		}
	}
}

func (r *desktopNodeRegistry) broadcastExec(frame desktopExecFrame, owner string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensureLocked()
	r.broadcastExecLocked(frame, owner)
}

// ---------------------------------------------------------------------------
// Вспомогательные хелперы
// ---------------------------------------------------------------------------

// desktopExecReadBody читает тело команды с жёстким пределом размера.
func desktopExecReadBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, desktopExecBodyLimit)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return nil, false
	}
	return raw, true
}

// desktopExecDecodeRequest разбирает запрос с сохранением числовых литералов
// (json.Number): payload_hash сверяется по канонической форме serde_json, где
// 1 и 1.0 — разные значения.
func desktopExecDecodeRequest(w http.ResponseWriter, raw []byte) (desktopToolRequestPayload, bool) {
	var payload desktopToolRequestPayload
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return desktopToolRequestPayload{}, false
	}
	return payload, true
}

// desktopExecTruncateOutput ограничивает размер вывода на сервере (§17.3).
func desktopExecTruncateOutput(s string) (string, bool) {
	if len(s) <= desktopExecOutputLimit {
		return s, false
	}
	cut := desktopExecOutputLimit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// desktopExecCanManage — управление операцией доступно владельцу узла и ядру.
func desktopExecCanManage(owner, actorID string) bool {
	return actorID == owner || actorID == "kernel-internal"
}

// desktopExecConsoleTap — поверхность agent.Console для моста живого вывода
// server-side run_command в канал исполнения.
type desktopExecConsoleTap interface {
	Subscribe(project, operationID string, tail bool) (agent.ConsoleSubscription, bool)
}

// desktopExecAgentConsole — реестр живого вывода run_command
// (kernel/agent.Console). desktopAPI и main.go не несут этого wiring, поэтому
// мост читает реестр отсюда: nil → вывод не подмешивается (по ТЗ — «при
// наличии agent.Console»).
var desktopExecAgentConsole desktopExecConsoleTap

// bridgeConsoleOutput подмешивает живой вывод agent.Console операции сессии
// (маппинг tool_request_id↔operation_id живёт в сессии запроса) в bus
// канала исполнения.
func (d *desktopAPI) bridgeConsoleOutput(rec *desktopExecRequestRec) {
	tap := desktopExecAgentConsole
	if tap == nil || rec.payload.Project == "" || rec.payload.OperationID == "" {
		return
	}
	project, operationID := rec.payload.Project, rec.payload.OperationID
	userID, requestID, sessionID := rec.userID, rec.payload.RequestID, rec.sessionID
	sub, ok := tap.Subscribe(project, operationID, true)
	if !ok {
		return
	}
	go func() {
		defer sub.Cancel()
		for chunk := range sub.Events {
			d.nodes.broadcastExec(desktopExecFrame{
				ToolRequestID: requestID,
				SessionID:     sessionID,
				Stream:        chunk.Stream,
				Chunk:         chunk.Chunk,
			}, userID)
		}
	}()
}

// emitToolEvent журналирует операцию жизненного цикла tool request (§17.2:
// все операции журналируются).
func (d *desktopAPI) emitToolEvent(ctx context.Context, userID string, payload desktopToolRequestPayload, sessionID, status, eventType string, extra map[string]any) {
	data := map[string]any{
		"request_id":   payload.RequestID,
		"node_id":      payload.NodeID,
		"tool_id":      payload.ToolID,
		"tool_version": payload.ToolVersion,
		"agent_id":     payload.AgentID,
		"session_id":   sessionID,
		"status":       status,
	}
	if payload.TaskID != "" {
		data["task_id"] = payload.TaskID
	}
	if payload.SagaID != "" {
		data["saga_id"] = payload.SagaID
	}
	if payload.OperationID != "" {
		data["operation_id"] = payload.OperationID
	}
	for key, value := range extra {
		data[key] = value
	}
	d.emitDesktopEvent(ctx, userID, eventType, payload.RequestID, data)
}

// finalizeToolRequest переводит запрос в терминальный статус и рассылает
// подписчикам WS terminal-кадр (status-чанк + done). Идемпотентно: повторный
// вызов возвращает false.
func (d *desktopAPI) finalizeToolRequest(ctx context.Context, rec *desktopExecRequestRec, status string, extra map[string]any) bool {
	now := time.Now().UTC()
	d.nodes.mu.Lock()
	if desktopExecIsTerminal(rec.status) {
		d.nodes.mu.Unlock()
		return false
	}
	rec.status = status
	rec.finishedAt = &now
	d.nodes.broadcastExecLocked(desktopExecFrame{
		ToolRequestID: rec.payload.RequestID,
		SessionID:     rec.sessionID,
		Stream:        "status",
		Chunk:         status,
		Terminal:      true,
	}, rec.userID)
	userID, payload, sessionID := rec.userID, rec.payload, rec.sessionID
	d.nodes.mu.Unlock()

	switch status {
	case desktopExecStatusCompleted:
		d.emitToolEvent(ctx, userID, payload, sessionID, status, "execution.completed", extra)
		d.emitToolEvent(ctx, userID, payload, sessionID, status, "tool.completed", extra)
	case desktopExecStatusFailed:
		d.emitToolEvent(ctx, userID, payload, sessionID, status, "execution.failed", extra)
		d.emitToolEvent(ctx, userID, payload, sessionID, status, "tool.failed", extra)
	case desktopExecStatusCancelled:
		d.emitToolEvent(ctx, userID, payload, sessionID, status, "execution.cancelled", extra)
		d.emitToolEvent(ctx, userID, payload, sessionID, status, "tool.cancelled", extra)
	default:
		d.emitToolEvent(ctx, userID, payload, sessionID, status, "tool.denied", extra)
	}
	return true
}

// cancelNodeToolRequests отменяет незавершённые запросы узла (отзыв узла —
// немедленная остановка, §17.2).
func (d *desktopAPI) cancelNodeToolRequests(ctx context.Context, nodeID string) int {
	d.nodes.mu.Lock()
	d.nodes.ensureLocked()
	targets := []*desktopExecRequestRec{}
	for _, rec := range d.nodes.requests {
		if rec.payload.NodeID == nodeID && !desktopExecIsTerminal(rec.status) {
			targets = append(targets, rec)
		}
	}
	d.nodes.mu.Unlock()
	count := 0
	for _, rec := range targets {
		if d.finalizeToolRequest(ctx, rec, desktopExecStatusCancelled, map[string]any{"reason": "node_revoked"}) {
			count++
		}
	}
	return count
}

// ---------------------------------------------------------------------------
// HTTP-поверхность
// ---------------------------------------------------------------------------

func (d *desktopAPI) registerDesktopExecutionRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("POST /v1/desktop/tool-requests", d.handleToolRequestCreate(gate))
	mux.HandleFunc("GET /v1/desktop/tool-requests", d.handleToolRequestList(gate))
	mux.HandleFunc("POST /v1/desktop/tool-requests/{id}/result", d.handleToolRequestResult(gate))
	mux.HandleFunc("POST /v1/desktop/tool-requests/{id}/cancel", d.handleToolRequestCancel(gate))
	mux.HandleFunc("POST /v1/desktop/tool-requests/{id}/stream", d.handleToolRequestStream(gate))
	mux.HandleFunc("GET /v1/desktop/execution", d.handleExecutionStream(gate))
}

// handleToolRequestCreate — приём ToolRequest от ядра/агента. Запрос
// неизменяем после авторизации: содержимое запечатывается payload_hash,
// повторная отправка того же request_id с другим содержимым отклоняется.
func (d *desktopAPI) handleToolRequestCreate(gate *controlplane.Gate) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleOperator) {
			return
		}
		actorID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		raw, ok := desktopExecReadBody(w, req)
		if !ok {
			return
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		payload, ok := desktopExecDecodeRequest(w, raw)
		if !ok {
			return
		}

		// Обязательные поля Tool Request (§10.6).
		if payload.RequestID == "" || payload.AgentID == "" || payload.NodeID == "" ||
			payload.ToolID == "" || payload.ToolVersion == "" || payload.PayloadHash == "" {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code:    "invalid_request",
				Message: "request_id, agent_id, node_id, tool_id, tool_version and payload_hash are required",
			})
			return
		}
		if _, present := fields["arguments"]; !present {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_request", Message: "arguments field is required",
			})
			return
		}
		if payload.TimeoutSeconds != nil && *payload.TimeoutSeconds <= 0 {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_timeout", Message: "timeout_seconds must be positive",
			})
			return
		}
		now := time.Now().UTC()
		if payload.Expiration != nil && !payload.Expiration.After(now) {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "expired", Message: "request expiration has passed; issue a new request",
			})
			return
		}

		// payload_hash: разрешение привязано к точному запросу (§17.2).
		wdRaw, wdField := fields["working_directory"]
		wdPresent := wdField && string(wdRaw) != "null"
		var wdPointer *string
		if wdPresent {
			wdPointer = &payload.WorkingDir
		}
		expected, err := desktopExecComputeHash(payload.ToolID, payload.ToolVersion, payload.Arguments, wdPointer)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_request", Message: "arguments are not canonicalizable: " + err.Error(),
			})
			return
		}
		if expected != payload.PayloadHash {
			writeError(w, http.StatusUnprocessableEntity, errDesktopExecPayloadMismatch)
			return
		}

		// Узел должен существовать и не быть отозванным.
		node, exists := d.nodes.getNode(payload.NodeID)
		if !exists {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "unknown_node", Message: "node_id is not registered",
			})
			return
		}
		if node.ConnectionState == desktopNodeRevoked {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "node_revoked", Message: "node has been revoked",
			})
			return
		}
		if !desktopExecCanManage(node.Owner, actorID) {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "node_forbidden", Message: "node belongs to another user",
			})
			return
		}

		d.nodes.mu.Lock()
		d.nodes.ensureLocked()
		if existing, dup := d.nodes.requests[payload.RequestID]; dup {
			same := existing.payload.PayloadHash == payload.PayloadHash
			view := existing.view()
			d.nodes.mu.Unlock()
			// Идемпотентная повторная доставка — ок; другое содержимое под
			// тем же id — нарушение привязки разрешения к точному запросу.
			if !same {
				writeError(w, http.StatusUnprocessableEntity, errDesktopExecPayloadMismatch)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"tool_request": view})
			return
		}
		if payload.CreatedAt.IsZero() {
			payload.CreatedAt = now
		}
		if payload.RequestedResources == nil {
			payload.RequestedResources = []string{}
		}
		if payload.ExpectedEffects == nil {
			payload.ExpectedEffects = []string{}
		}
		rec := &desktopExecRequestRec{
			userID:    node.Owner,
			payload:   payload,
			status:    desktopExecStatusAuthorized,
			sessionID: desktopExecID("session-"),
			startedAt: now,
		}
		d.nodes.requests[payload.RequestID] = rec
		// authorized → pending в очереди узла: запрос ждёт исполнения.
		d.nodes.broadcastExecLocked(desktopExecFrame{
			ToolRequestID: rec.payload.RequestID,
			SessionID:     rec.sessionID,
			Stream:        "status",
			Chunk:         desktopExecStatusAuthorized,
		}, rec.userID)
		view := rec.view()
		userID, sessionID := rec.userID, rec.sessionID
		d.nodes.mu.Unlock()

		d.emitToolEvent(req.Context(), userID, payload, sessionID, desktopExecStatusAuthorized, "tool.requested", nil)
		d.emitToolEvent(req.Context(), userID, payload, sessionID, desktopExecStatusAuthorized, "tool.authorized", nil)
		if err := d.store.RecordAccessAudit(req.Context(), actorID, "tool_request.created", "tool_request",
			payload.RequestID, map[string]any{"node_id": payload.NodeID, "tool_id": payload.ToolID}); err != nil {
			d.log.Warn("desktop: tool request audit failed", "request", payload.RequestID, "err", err)
		}
		d.bridgeConsoleOutput(rec)
		writeJSON(w, http.StatusCreated, map[string]any{"tool_request": view})
	}
}

// handleToolRequestList — очередь запросов для узла (владелец = uid).
func (d *desktopAPI) handleToolRequestList(gate *controlplane.Gate) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		nodeID := req.URL.Query().Get("node_id")
		statusFilter := req.URL.Query().Get("status")
		if nodeID != "" {
			node, exists := d.nodes.getNode(nodeID)
			if !exists || node.Owner != userID {
				writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown node"})
				return
			}
		}
		d.nodes.mu.Lock()
		views := []desktopToolRequestView{}
		for _, rec := range d.nodes.requests {
			if rec.userID != userID {
				continue
			}
			if nodeID != "" && rec.payload.NodeID != nodeID {
				continue
			}
			if statusFilter != "" && rec.status != statusFilter {
				continue
			}
			views = append(views, rec.view())
		}
		d.nodes.mu.Unlock()
		sort.SliceStable(views, func(i, j int) bool {
			if views[i].StartedAt.Equal(views[j].StartedAt) {
				return views[i].RequestID < views[j].RequestID
			}
			return views[i].StartedAt.Before(views[j].StartedAt)
		})
		writeJSON(w, http.StatusOK, map[string]any{"tool_requests": views})
	}
}

// handleToolRequestResult — завершение запроса результатом узла. Вывод
// считается уже маскированным клиентом; сервер ограничивает его размер.
func (d *desktopAPI) handleToolRequestResult(gate *controlplane.Gate) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleOperator) {
			return
		}
		actorID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		id := req.PathValue("id")
		var result desktopToolResult
		if !decodeDesktopBody(w, req, &result) {
			return
		}
		if result.Status != desktopExecStatusCompleted && result.Status != desktopExecStatusFailed {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_status", Message: "result status must be completed or failed",
			})
			return
		}
		if result.Output != "" {
			if output, truncated := desktopExecTruncateOutput(result.Output); truncated {
				result.Output = output
				result.OutputTruncated = true
			}
		}
		result.RequestID = id

		now := time.Now().UTC()
		if result.FinishedAt == nil {
			result.FinishedAt = &now
		}
		d.nodes.mu.Lock()
		d.nodes.ensureLocked()
		rec, exists := d.nodes.requests[id]
		if !exists || !desktopExecCanManage(rec.userID, actorID) {
			d.nodes.mu.Unlock()
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown tool request"})
			return
		}
		if desktopExecIsTerminal(rec.status) {
			d.nodes.mu.Unlock()
			writeError(w, http.StatusConflict, &desktopAPIError{
				Code: "already_finished", Message: "tool request is already in a terminal state",
			})
			return
		}
		rec.result = &result
		rec.status = result.Status
		rec.finishedAt = result.FinishedAt
		d.nodes.broadcastExecLocked(desktopExecFrame{
			ToolRequestID: rec.payload.RequestID,
			SessionID:     rec.sessionID,
			Stream:        "status",
			Chunk:         result.Status,
			Terminal:      true,
		}, rec.userID)
		userID, payload, sessionID := rec.userID, rec.payload, rec.sessionID
		d.nodes.mu.Unlock()

		extra := map[string]any{}
		if result.ExitCode != nil {
			extra["exit_code"] = *result.ExitCode
		}
		if result.OutputTruncated {
			extra["output_truncated"] = true
		}
		if result.Status == desktopExecStatusCompleted {
			d.emitToolEvent(req.Context(), userID, payload, sessionID, result.Status, "execution.completed", extra)
			d.emitToolEvent(req.Context(), userID, payload, sessionID, result.Status, "tool.completed", extra)
		} else {
			d.emitToolEvent(req.Context(), userID, payload, sessionID, result.Status, "execution.failed", extra)
			d.emitToolEvent(req.Context(), userID, payload, sessionID, result.Status, "tool.failed", extra)
		}
		if err := d.store.RecordAccessAudit(req.Context(), actorID, "tool_request.result", "tool_request",
			id, map[string]any{"status": result.Status}); err != nil {
			d.log.Warn("desktop: tool result audit failed", "request", id, "err", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": result, "status": result.Status})
	}
}

// handleToolRequestCancel — немедленная остановка: запрос и его сессия
// закрываются со статусом cancelled (§17.2).
func (d *desktopAPI) handleToolRequestCancel(gate *controlplane.Gate) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleOperator) {
			return
		}
		actorID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		id := req.PathValue("id")
		d.nodes.mu.Lock()
		d.nodes.ensureLocked()
		rec, exists := d.nodes.requests[id]
		if !exists || !desktopExecCanManage(rec.userID, actorID) {
			d.nodes.mu.Unlock()
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown tool request"})
			return
		}
		if desktopExecIsTerminal(rec.status) {
			d.nodes.mu.Unlock()
			writeError(w, http.StatusConflict, &desktopAPIError{
				Code: "already_finished", Message: "tool request is already in a terminal state",
			})
			return
		}
		d.nodes.mu.Unlock()

		d.finalizeToolRequest(req.Context(), rec, desktopExecStatusCancelled, map[string]any{"reason": "cancelled_by_operator"})
		if err := d.store.RecordAccessAudit(req.Context(), actorID, "tool_request.cancelled", "tool_request", id, nil); err != nil {
			d.log.Warn("desktop: tool cancel audit failed", "request", id, "err", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"request_id": id, "status": desktopExecStatusCancelled})
	}
}

// handleToolRequestStream — приём чанков живого вывода от узла. stdout/stderr/
// progress рассылаются подписчикам WS; status-чанки дополнительно журналируются.
func (d *desktopAPI) handleToolRequestStream(gate *controlplane.Gate) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleOperator) {
			return
		}
		actorID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		id := req.PathValue("id")
		var in desktopToolStreamInput
		if !decodeDesktopBody(w, req, &in) {
			return
		}
		switch in.Stream {
		case "stdout", "stderr", "progress", "status":
		default:
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_stream", Message: "stream must be one of stdout, stderr, status, progress",
			})
			return
		}
		if strings.TrimSpace(in.Chunk) == "" {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_stream", Message: "chunk must not be empty",
			})
			return
		}

		statusEvent := ""
		d.nodes.mu.Lock()
		d.nodes.ensureLocked()
		rec, exists := d.nodes.requests[id]
		if !exists || !desktopExecCanManage(rec.userID, actorID) {
			d.nodes.mu.Unlock()
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown tool request"})
			return
		}
		if desktopExecIsTerminal(rec.status) {
			d.nodes.mu.Unlock()
			writeError(w, http.StatusConflict, &desktopAPIError{
				Code: "already_finished", Message: "tool request is already in a terminal state",
			})
			return
		}
		if in.Stream == "status" {
			word := strings.TrimSpace(in.Chunk)
			if word == desktopExecStatusRunning && (rec.status == desktopExecStatusAuthorized || rec.status == desktopExecStatusAwaiting) {
				rec.status = desktopExecStatusRunning
				statusEvent = "started"
			} else {
				statusEvent = "status"
			}
		}
		d.nodes.broadcastExecLocked(desktopExecFrame{
			ToolRequestID: rec.payload.RequestID,
			SessionID:     rec.sessionID,
			Stream:        in.Stream,
			Chunk:         in.Chunk,
		}, rec.userID)
		userID, payload, sessionID, status := rec.userID, rec.payload, rec.sessionID, rec.status
		d.nodes.mu.Unlock()

		switch statusEvent {
		case "started":
			d.emitToolEvent(req.Context(), userID, payload, sessionID, status, "tool.started", nil)
			d.emitToolEvent(req.Context(), userID, payload, sessionID, status, "execution.started", nil)
		case "status":
			d.emitToolEvent(req.Context(), userID, payload, sessionID, status, "execution.status",
				map[string]any{"status": in.Chunk})
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": status})
	}
}

// ---------------------------------------------------------------------------
// WS GET /v1/desktop/execution — канал ExecutionStreamChunk
// ---------------------------------------------------------------------------

// handleExecutionStream — WS-канал потокового вывода исполнения
// (ExecutionStreamChunk{tool_request_id, session_id, stream, chunk, seq}).
// Упрощённое рукопожатие hello → hello_ack (как в /v1/desktop/events), затем
// сырые чанки как в dev-сервере mock-server; seq — монотонный счётчик
// соединения; терминальный статус → status-чанк и done (закрытие канала).
// Источники: bus чанков POST /v1/desktop/tool-requests/{id}/stream и, при
// наличии привязки operation_id, живой вывод agent.Console.
func (d *desktopAPI) handleExecutionStream(gate *controlplane.Gate) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		requestID := req.URL.Query().Get("tool_request_id")
		terminalPending := ""
		pendingSessionID := ""
		if requestID != "" {
			d.nodes.mu.Lock()
			d.nodes.ensureLocked()
			rec, found := d.nodes.requests[requestID]
			if !found || rec.userID != userID {
				d.nodes.mu.Unlock()
				writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown tool request"})
				return
			}
			if desktopExecIsTerminal(rec.status) {
				terminalPending = rec.status
				pendingSessionID = rec.sessionID
			}
			d.nodes.mu.Unlock()
		}

		// Origin-проверка не нужна: клиент — Tauri (tauri://localhost), а не
		// браузер; идентичность и права проверяет gate по bearer-токену.
		conn, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(desktopExecWSReadLimit)

		if !d.desktopExecHandshake(req, conn) {
			return
		}
		if requestID != "" && terminalPending != "" {
			// Запрос уже завершён: status-чанк и done (как терминальный).
			seq := int64(0)
			_ = desktopExecWriteWS(req.Context(), conn, desktopExecChunkMessage(desktopExecFrame{
				ToolRequestID: requestID, SessionID: pendingSessionID, Stream: "status", Chunk: terminalPending,
			}, &seq))
			conn.Close(websocket.StatusNormalClosure, "done")
			return
		}

		sub := d.nodes.subscribeExec(userID, requestID)
		defer d.nodes.unsubscribeExec(sub)

		ctx, cancel := context.WithCancel(req.Context())
		defer cancel()
		readerCh := make(chan desktopClientMessage, 4)
		go func() {
			defer cancel()
			for {
				_, raw, err := conn.Read(ctx)
				if err != nil {
					return
				}
				var msg desktopClientMessage
				if json.Unmarshal(raw, &msg) != nil {
					continue
				}
				select {
				case readerCh <- msg:
				case <-ctx.Done():
					return
				}
			}
		}()

		seq := int64(0)
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-readerCh:
				if msg.Type == "ping" {
					if err := desktopExecWriteWS(ctx, conn, desktopServerMessage{Type: "pong"}); err != nil {
						return
					}
				}
			case frame := <-sub.ch:
				if err := desktopExecWriteWS(ctx, conn, desktopExecChunkMessage(frame, &seq)); err != nil {
					return
				}
				if frame.Terminal && requestID != "" && frame.ToolRequestID == requestID {
					conn.Close(websocket.StatusNormalClosure, "done")
					return
				}
			}
		}
	}
}

// desktopExecHandshake — упрощённое рукопожатие канала: hello → hello_ack.
func (d *desktopAPI) desktopExecHandshake(req *http.Request, conn *websocket.Conn) bool {
	helloCtx, cancel := context.WithTimeout(req.Context(), desktopExecHandshakeTimeout)
	defer cancel()
	_, raw, err := conn.Read(helloCtx)
	if err != nil {
		return false
	}
	var msg desktopClientMessage
	fail := func(code, message string) bool {
		_ = desktopExecWriteWS(req.Context(), conn, desktopServerMessage{
			Type:    "error",
			Payload: desktopProtocolError{Code: code, Message: message, Retryable: false},
		})
		conn.Close(websocket.StatusPolicyViolation, message)
		return false
	}
	if err := json.Unmarshal(raw, &msg); err != nil || msg.Type != "hello" {
		return fail("bad_request", "hello handshake required")
	}
	var hello desktopHelloRequest
	if err := json.Unmarshal(msg.Payload, &hello); err != nil {
		return fail("bad_request", "invalid hello payload")
	}
	if hello.ProtocolVersion != desktopExecProtocolVersion {
		return fail("version_mismatch", "server="+desktopExecProtocolVersion+", client="+hello.ProtocolVersion)
	}
	if err := desktopExecWriteWS(req.Context(), conn, desktopServerMessage{
		Type: "hello_ack",
		Payload: desktopHelloAck{
			ProtocolVersion: desktopExecProtocolVersion,
			SessionID:       desktopExecID("wssession-"),
			ResumeSupported: false,
		},
	}); err != nil {
		return false
	}
	return true
}

// desktopExecChunkMessage формирует кадр ExecutionStreamChunk с назначенным
// seq (монотонный счётчик соединения).
func desktopExecChunkMessage(frame desktopExecFrame, seq *int64) desktopExecutionStreamChunk {
	value := *seq
	*seq = value + 1
	return desktopExecutionStreamChunk{
		ToolRequestID: frame.ToolRequestID,
		SessionID:     frame.SessionID,
		Stream:        frame.Stream,
		Chunk:         frame.Chunk,
		Seq:           &value,
	}
}

func desktopExecWriteWS(ctx context.Context, conn *websocket.Conn, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, desktopExecWriteTimeout)
	defer cancel()
	return conn.Write(writeCtx, websocket.MessageText, data)
}
