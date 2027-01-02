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
	"errors"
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
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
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
	// RunID — ран-владелец вызова (для привязки событий к трейсу рана).
	RunID string `json:"run_id,omitempty"`
	// MandateID — мандат, авторизовавший операцию (Unified Execution
	// Dispatcher §8): проверка полномочий до создания запроса.
	MandateID string `json:"mandate_id,omitempty"`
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
// живой вывод узла (stdout|stderr|status|progress). risk — оценка супервайзера
// узла при переходе в awaiting_human: попадает в карточку HITL (контекст).
type desktopToolStreamInput struct {
	Stream string                 `json:"stream"`
	Chunk  string                 `json:"chunk"`
	Risk   *desktopExecRiskReport `json:"risk,omitempty"`
}

// desktopExecRiskReport — оценка риска операции от локального узла (§7.4):
// уровень R0–R4, сработавшие факторы и основания классификации.
type desktopExecRiskReport struct {
	Level   string   `json:"level,omitempty"`
	Flags   []string `json:"flags,omitempty"`
	Reasons []string `json:"reasons,omitempty"`
}

// desktopExecRequestRec — серверное состояние одного tool request: запрос
// неизменяем после приёма, меняются только статус, результат и метки времени.
// Запись персистентна (desktop_tool_request, миграция 0052) и переживает
// рестарт ядра; startedAt — момент авторизации (session start), runningAt —
// переход в running (по нему восстанавливаются «running»-сессии без живого
// процесса после рестарта).
type desktopExecRequestRec struct {
	userID     string
	payload    desktopToolRequestPayload
	status     string
	sessionID  string
	startedAt  time.Time
	runningAt  *time.Time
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

// ---------------------------------------------------------------------------
// Модель ↔ строка хранилища (desktop_tool_request)
// ---------------------------------------------------------------------------

// desktopExecReqRow — строка хранилища одного запроса (payload + lifecycle).
func desktopExecReqRow(rec *desktopExecRequestRec) (workspace.DesktopToolRequest, error) {
	p := rec.payload
	arguments, err := json.Marshal(p.Arguments)
	if err != nil {
		return workspace.DesktopToolRequest{}, err
	}
	row := workspace.DesktopToolRequest{
		RequestID:             p.RequestID,
		UserID:                rec.userID,
		NodeID:                p.NodeID,
		TaskID:                p.TaskID,
		SagaID:                p.SagaID,
		AgentID:               p.AgentID,
		SupervisorContextID:   p.SupervisorCtxID,
		ToolID:                p.ToolID,
		ToolVersion:           p.ToolVersion,
		Arguments:             arguments,
		WorkingDirectory:      p.WorkingDir,
		RequestedResources:    p.RequestedResources,
		ExpectedEffects:       p.ExpectedEffects,
		ExpectedResultSchema:  p.ExpectedResultSchema,
		RiskContext:           p.RiskContext,
		RequestedCapabilities: p.RequestedCapabilities,
		Project:               p.Project,
		OperationID:           p.OperationID,
		RunID:                 p.RunID,
		MandateID:             p.MandateID,
		PayloadHash:           p.PayloadHash,
		TimeoutSeconds:        p.TimeoutSeconds,
		ExpiresAt:             p.Expiration,
		CreatedAt:             p.CreatedAt,
		AuthorizedAt:          rec.startedAt,
		StartedAt:             rec.runningAt,
		FinishedAt:            rec.finishedAt,
		SessionID:             rec.sessionID,
		Status:                rec.status,
		Result:                desktopExecResultRow(rec.result),
	}
	return row, nil
}

// desktopExecReqRec — запись запроса из строки хранилища. Числовые литералы
// аргументов сохраняются (json.Number): payload_hash сверяется по канонической
// форме serde_json, где 1 и 1.0 — разные значения.
func desktopExecReqRec(row workspace.DesktopToolRequest) (*desktopExecRequestRec, error) {
	rec := &desktopExecRequestRec{
		userID: row.UserID,
		payload: desktopToolRequestPayload{
			desktopToolRequest: desktopToolRequest{
				RequestID:          row.RequestID,
				TaskID:             row.TaskID,
				SagaID:             row.SagaID,
				AgentID:            row.AgentID,
				SupervisorCtxID:    row.SupervisorContextID,
				NodeID:             row.NodeID,
				ToolID:             row.ToolID,
				ToolVersion:        row.ToolVersion,
				WorkingDir:         row.WorkingDirectory,
				RequestedResources: row.RequestedResources,
				ExpectedEffects:    row.ExpectedEffects,
				TimeoutSeconds:     row.TimeoutSeconds,
				Expiration:         row.ExpiresAt,
				PayloadHash:        row.PayloadHash,
				CreatedAt:          row.CreatedAt,
			},
			ExpectedResultSchema:  row.ExpectedResultSchema,
			RiskContext:           row.RiskContext,
			RequestedCapabilities: row.RequestedCapabilities,
			OperationID:           row.OperationID,
			Project:               row.Project,
			RunID:                 row.RunID,
			MandateID:             row.MandateID,
		},
		status:     row.Status,
		sessionID:  row.SessionID,
		startedAt:  row.AuthorizedAt,
		runningAt:  row.StartedAt,
		finishedAt: row.FinishedAt,
		result:     desktopExecResultModel(row.RequestID, row.Result),
	}
	if len(row.Arguments) > 0 {
		dec := json.NewDecoder(bytes.NewReader(row.Arguments))
		dec.UseNumber()
		if err := dec.Decode(&rec.payload.Arguments); err != nil {
			return nil, err
		}
	}
	return rec, nil
}

// desktopExecResultRow — строка результата из модели.
func desktopExecResultRow(res *desktopToolResult) *workspace.DesktopToolResult {
	if res == nil {
		return nil
	}
	row := &workspace.DesktopToolResult{
		Status:          res.Status,
		ExitCode:        res.ExitCode,
		Output:          res.Output,
		OutputTruncated: res.OutputTruncated,
		ResultData:      res.ResultData,
		FinishedAt:      res.FinishedAt,
	}
	if len(res.Redactions) > 0 {
		row.Redactions, _ = json.Marshal(res.Redactions)
	}
	if res.Provenance != nil {
		row.Provenance, _ = json.Marshal(res.Provenance)
	}
	return row
}

// desktopExecResultModel — модель результата из строки.
func desktopExecResultModel(requestID string, row *workspace.DesktopToolResult) *desktopToolResult {
	if row == nil {
		return nil
	}
	res := &desktopToolResult{
		RequestID:       requestID,
		Status:          row.Status,
		ExitCode:        row.ExitCode,
		Output:          row.Output,
		OutputTruncated: row.OutputTruncated,
		ResultData:      row.ResultData,
		FinishedAt:      row.FinishedAt,
	}
	if len(row.Redactions) > 0 {
		_ = json.Unmarshal(row.Redactions, &res.Redactions)
	}
	if len(row.Provenance) > 0 {
		res.Provenance = &desktopToolProvenance{}
		if err := json.Unmarshal(row.Provenance, res.Provenance); err != nil {
			res.Provenance = nil
		}
	}
	return res
}

// desktopExecRequest — один запрос реестра (false — неизвестный request_id).
func (d *desktopAPI) desktopExecRequest(ctx context.Context, requestID string) (*desktopExecRequestRec, bool, error) {
	row, err := d.desktopRuntime().GetToolRequest(ctx, requestID)
	if errors.Is(err, workspace.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	rec, err := desktopExecReqRec(row)
	if err != nil {
		return nil, false, err
	}
	d.nodes.cacheRec(rec)
	return rec, true, nil
}

// desktopExecRequests — запросы реестра по фильтру.
func (d *desktopAPI) desktopExecRequests(ctx context.Context, f workspace.DesktopToolRequestFilter) ([]*desktopExecRequestRec, error) {
	rows, err := d.desktopRuntime().ListToolRequests(ctx, f)
	if err != nil {
		return nil, err
	}
	out := make([]*desktopExecRequestRec, 0, len(rows))
	for _, row := range rows {
		rec, err := desktopExecReqRec(row)
		if err != nil {
			return nil, err
		}
		d.nodes.cacheRec(rec)
		out = append(out, rec)
	}
	return out, nil
}

// recoverDesktopExecRequests — ленивое восстановление после рестарта ядра:
// «running»-запросы, стартовавшие до старта процесса, вёл утраченный процесс —
// они закрываются как failed при чтении. Очередь (authorized/awaiting_human)
// при этом остаётся узлу и переживает рестарт без изменений.
func (d *desktopAPI) recoverDesktopExecRequests(ctx context.Context, recs []*desktopExecRequestRec) {
	for _, rec := range recs {
		if rec.status != desktopExecStatusRunning {
			continue
		}
		at := rec.runningAt
		if at == nil {
			at = &rec.startedAt
		}
		if at.Before(d.nodes.bootAt) {
			d.finalizeToolRequest(ctx, rec, desktopExecStatusFailed, map[string]any{"reason": "kernel_restart"})
		}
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

// requestHumanApproval — запрос разрешения пользователя в контексте диалога
// (§5.2 шаг 5 плана UX): карточка HITL в ленте диалога; её решение
// переворачивает Tool Request (closeLocalExecApproval). Корреляция —
// row.RunID несёт id запроса исполнения. risk — оценка супервайзера узла,
// если была прислана со статусом awaiting_human.
func (d *desktopAPI) requestHumanApproval(ctx context.Context, rec *desktopExecRequestRec, risk *desktopExecRiskReport) {
	requestID := rec.payload.RequestID
	hreqID := "hreq-" + requestID
	creator, ok := d.store.(interface {
		CreateHumanRequest(ctx context.Context, r *workspace.HumanRequest) error
	})
	if !ok {
		d.log.Warn("local exec human request unavailable: store cannot create human requests", "request", requestID)
		return
	}
	question := "Разрешить локальный инструмент «" + rec.payload.ToolID + "» на вашей машине?"
	context := desktopExecArgsSummary(rec.payload.Arguments)
	if summary := desktopRiskSummary(risk); summary != "" {
		context = strings.TrimSpace(context + "\n" + summary)
	}
	row := &workspace.HumanRequest{
		ID:           hreqID,
		RunID:        requestID,
		ProjectID:    rec.payload.Project,
		AgentID:      rec.payload.AgentID,
		TaskID:       rec.payload.TaskID,
		ResolvedUser: rec.userID,
		Question:     question,
		Context:      context,
		Options:      []string{"approve", "reject"},
		Status:       workspace.HumanStatusPending,
	}
	if err := creator.CreateHumanRequest(ctx, row); err != nil {
		d.log.Warn("local exec human request create", "request", requestID, "error", err)
		return
	}
	d.emitDesktopEvent(ctx, rec.userID, "human.requested", hreqID, map[string]any{
		"question":     question,
		"context":      row.Context,
		"operation_id": hreqID,
	})
}

// desktopExecArgsSummary — краткая сводка аргументов для карточки запроса.
func desktopExecArgsSummary(args map[string]any) string {
	parts := make([]string, 0, len(args))
	for key, value := range args {
		text := strings.TrimSpace(fmt.Sprint(value))
		if len(text) > 60 {
			text = text[:60] + "…"
		}
		parts = append(parts, key+"="+text)
	}
	sort.Strings(parts)
	return strings.Join(parts, "; ")
}

// desktopRiskSummary — строка оценки риска для карточки HITL: уровень,
// сработавшие факторы и основания классификации. Капы — карточка не
// должна превращаться в простыню (стиль desktopExecArgsSummary).
func desktopRiskSummary(risk *desktopExecRiskReport) string {
	if risk == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("Supervisor: оценка риска: ")
	b.WriteString(strings.TrimSpace(risk.Level))
	flags := make([]string, 0, len(risk.Flags))
	for _, flag := range risk.Flags {
		if flag = strings.TrimSpace(flag); flag != "" {
			flags = append(flags, flag)
		}
	}
	if len(flags) > 0 {
		b.WriteString("; факторы: ")
		b.WriteString(strings.Join(flags, ", "))
	}
	shown := 0
	for _, reason := range risk.Reasons {
		if shown >= 6 {
			break
		}
		text := strings.TrimSpace(reason)
		if text == "" {
			continue
		}
		if runes := []rune(text); len(runes) > 140 {
			text = string(runes[:140]) + "…"
		}
		b.WriteString("; ")
		b.WriteString(text)
		shown++
	}
	return b.String()
}

// closeLocalExecApproval — решение пользователя по запросу локального
// исполнения (§5.2 шаг 5): approve возвращает запрос в очередь узла
// (повторный запуск с решением), прочие решения закрывают его как denied.
// false — строка не относится к локальному исполнению.
func (d *desktopAPI) closeLocalExecApproval(ctx context.Context, row workspace.HumanRequest, decision string) bool {
	rec, found, err := d.desktopExecRequest(ctx, row.RunID)
	if err != nil || !found || rec.status != desktopExecStatusAwaiting {
		return false
	}
	target := desktopExecStatusDenied
	var finished *time.Time
	if decision == "approve" {
		target = desktopExecStatusAuthorized
	} else {
		now := time.Now().UTC()
		finished = &now
	}
	updated, err := d.desktopRuntime().UpdateToolRequestStatus(ctx, row.RunID, target, finished, nil)
	if err != nil || !updated {
		return false
	}
	rec.status = target
	d.nodes.cacheRec(rec)
	d.nodes.broadcastExec(desktopExecFrame{
		ToolRequestID: rec.payload.RequestID,
		SessionID:     rec.sessionID,
		Stream:        "status",
		Chunk:         target,
		Terminal:      target == desktopExecStatusDenied,
	}, rec.userID)
	return true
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
		"operation_id": payload.RequestID,
		"node_id":      payload.NodeID,
		"tool_id":      payload.ToolID,
		"tool":         payload.ToolID,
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
	// Контекст рана/проекта — события инструмента попадают в трейс рана
	// (список ранов/трейсы в веб-дебаггере группируют по context.run).
	d.emitDesktopEventIn(ctx, userID, eventType, payload.RequestID, payload.RunID, payload.Project, data)
}

// finalizeToolRequest переводит запрос в терминальный статус и рассылает
// подписчикам WS terminal-кадр (status-чанк + done). Идемпотентно: повторный
// вызов возвращает false.
func (d *desktopAPI) finalizeToolRequest(ctx context.Context, rec *desktopExecRequestRec, status string, extra map[string]any) bool {
	if desktopExecIsTerminal(rec.status) {
		return false
	}
	now := time.Now().UTC()
	updated, err := d.desktopRuntime().UpdateToolRequestStatus(ctx, rec.payload.RequestID, status, &now, nil)
	if err != nil {
		d.log.Warn("desktop: tool request finalize failed", "request", rec.payload.RequestID, "err", err)
		return false
	}
	if !updated {
		return false
	}
	rec.status = status
	rec.finishedAt = &now
	d.nodes.cacheRec(rec)
	d.nodes.broadcastExec(desktopExecFrame{
		ToolRequestID: rec.payload.RequestID,
		SessionID:     rec.sessionID,
		Stream:        "status",
		Chunk:         status,
		Terminal:      true,
	}, rec.userID)
	userID, payload, sessionID := rec.userID, rec.payload, rec.sessionID

	// Терминальное событие операции (§4.5): denied — решение, не результат.
	reason, _ := extra["reason"].(string)
	emitExecutionEvent(ctx, d.events, execTerminalOperationEvent(status, now,
		execToolOperationContext(payload, userID, sessionID), reason, extra))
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
	recs, err := d.desktopExecRequests(ctx, workspace.DesktopToolRequestFilter{NodeID: nodeID, Open: true})
	if err != nil {
		d.log.Warn("desktop: tool request list failed", "node", nodeID, "err", err)
		return 0
	}
	count := 0
	for _, rec := range recs {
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
		// §5.2: создание операции — право отправки инструкции (§5.1).
		if !allowPermission(w, req, gate, PermSendInstruction) {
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
		node, exists, err := d.desktopExecNode(req.Context(), payload.NodeID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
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
		// Недоступный узел (протухший heartbeat, §7.2): запрос не создаётся —
		// иначе он висел бы в очереди до pickup-timeout. Код тот же, что агент
		// получает из моста (executor_unavailable, §7.3).
		if reason := executionNodeUnavailableReason(workspace.DesktopExecutionNode{
			LastSeenAt: node.LastSeenAt,
		}, now); reason == "heartbeat_stale" {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code:    agent.ExecutorUnavailableCode,
				Message: "execution node is unavailable: heartbeat is stale; the desktop app is not connected",
			})
			return
		}
		if !desktopExecCanManage(node.Owner, actorID) {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "node_forbidden", Message: "node belongs to another user",
			})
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
		// Единая история операции (§4.5): запрос → решение → запуск → результат.
		// Дата запроса стабильна между повторными доставками — повтор того же
		// запроса не создаёт дубликатов событий (§4.7).
		opCtx := execToolOperationContext(payload, node.Owner, "")
		opAt := payload.CreatedAt
		opDetail := map[string]any{"node_id": payload.NodeID, "tool_id": payload.ToolID}
		emitExecutionEvent(req.Context(), d.events, execstream.OperationRequested(opAt, opCtx, opDetail))
		// Unified Execution Dispatcher (§8.2): операция авторизуется мандатом
		// ДО создания запроса — обходных путей нет (§20.10).
		auth, authErr := authorizeExecutionOperation(req.Context(), executionMandateStoreOf(d.store), UnifiedExecutionOperation{
			UserID:    node.Owner,
			RunID:     payload.RunID,
			AgentID:   payload.AgentID,
			TargetID:  workstationTargetID(payload.NodeID),
			Operation: executionOperationForTool(payload.ToolID, payload.Arguments),
			Path:      payload.WorkingDir,
		})
		if authErr != nil {
			emitExecutionEvent(req.Context(), d.events, execstream.OperationDenied(opAt, opCtx, authErr.Error(), opDetail))
			writeError(w, http.StatusForbidden, &desktopAPIError{
				Code: "mandate_denied", Message: authErr.Error(),
			})
			return
		}
		payload.MandateID = auth.MandateID
		opCtx.MandateID = auth.MandateID
		if auth.Implicit {
			if err := d.store.RecordAccessAudit(req.Context(), actorID, "mandate.implicit_issued", "mandate",
				auth.MandateID, map[string]any{"run_id": payload.RunID, "operation": executionOperationForTool(payload.ToolID, payload.Arguments)}); err != nil {
				d.log.Warn("desktop: implicit mandate audit failed", "mandate", auth.MandateID, "err", err)
			}
		}
		rec := &desktopExecRequestRec{
			userID:    node.Owner,
			payload:   payload,
			status:    desktopExecStatusAuthorized,
			sessionID: desktopExecID("session-"),
			startedAt: now,
		}
		row, err := desktopExecReqRow(rec)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_request", Message: "arguments are not serializable: " + err.Error(),
			})
			return
		}
		rt := d.desktopRuntime()
		// §4: fenced-создание — мандат/Run/среда перепроверяются атомарно
		// с вставкой: отменённый в момент авторизации мандат не выпускает
		// операцию (приоритет у команды управления).
		inserted, denyReason, err := desktopFenceInsertToolRequest(req.Context(), rt, row, auth.MandateID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if denyReason != "" {
			emitExecutionEvent(req.Context(), d.events, execstream.OperationDenied(opAt, opCtx, denyReason, opDetail))
			if auditErr := d.store.RecordAccessAudit(req.Context(), actorID, "execution.denied_after_mandate_end",
				"mandate", auth.MandateID, map[string]any{"run_id": payload.RunID, "reason": denyReason}); auditErr != nil {
				d.log.Warn("desktop: fence deny audit failed", "mandate", auth.MandateID, "err", auditErr)
			}
			writeError(w, http.StatusForbidden, &desktopAPIError{
				Code: "mandate_denied", Message: denyReason,
			})
			return
		}
		if !inserted {
			// Идемпотентная повторная доставка — ок; другое содержимое под тем
			// же id — нарушение привязки разрешения к точному запросу.
			existing, err := rt.GetToolRequest(req.Context(), payload.RequestID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			if existing.PayloadHash != payload.PayloadHash {
				writeError(w, http.StatusUnprocessableEntity, errDesktopExecPayloadMismatch)
				return
			}
			existingRec, err := desktopExecReqRec(existing)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"tool_request": existingRec.view()})
			return
		}
		// authorized → pending в очереди узла: запрос ждёт исполнения.
		d.nodes.cacheRec(rec)
		d.nodes.broadcastExec(desktopExecFrame{
			ToolRequestID: rec.payload.RequestID,
			SessionID:     rec.sessionID,
			Stream:        "status",
			Chunk:         desktopExecStatusAuthorized,
		}, rec.userID)
		view := rec.view()
		userID, sessionID := rec.userID, rec.sessionID

		// Авторизация фиксируется только на свежей вставке: идемпотентная
		// повторная доставка возвращается раньше и событий не создаёт.
		opCtx.SessionID = sessionID
		opDetail["mandate_id"] = payload.MandateID
		opDetail["outcome"] = auth.Verdict.Outcome
		if auth.Implicit {
			opDetail["implicit"] = true
		}
		emitExecutionEvent(req.Context(), d.events, execstream.OperationAuthorized(now, opCtx, opDetail))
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
// Вывод результатов (stdout/stderr) — только с View Sensitive Output (§5.4):
// без него список отдаёт метаданные и результат без содержимого вывода.
func (d *desktopAPI) handleToolRequestList(gate *controlplane.Gate) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewOperations) {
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
			node, exists, err := d.desktopExecNode(req.Context(), nodeID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			if !exists || node.Owner != userID {
				writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown node"})
				return
			}
		}
		recs, err := d.desktopExecRequests(req.Context(), workspace.DesktopToolRequestFilter{
			UserID: userID, NodeID: nodeID, Status: statusFilter,
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		d.recoverDesktopExecRequests(req.Context(), recs)
		// §5.4: наличие/факт операции видны с View Operations; чтение вывода —
		// отдельное право, проверяемое на сервере (UI-скрытие не считается).
		sensitive := requestHasPermission(req, gate, PermViewSensitiveOutput)
		views := []desktopToolRequestView{}
		for _, rec := range recs {
			view := desktopToolViewSanitized(rec.view(), sensitive)
			views = append(views, view)
			if sensitive && view.Result != nil && view.Result.Output != "" {
				// §5.3: аудит фактического чтения вывода операции; повторные
				// UI-кадры с тем же содержимым не записываются.
				auditSensitiveView(req.Context(), d.store, req, workspace.AuditOperationOutputViewed, workspace.SensitiveViewAccess{
					DataType: "operation_output", EntityKind: "tool_request", EntityID: view.RequestID,
					RunID: view.RunID,
				}, sensitiveFingerprint(view.Result.Output))
			}
		}
		sort.SliceStable(views, func(i, j int) bool {
			if views[i].StartedAt.Equal(views[j].StartedAt) {
				return views[i].RequestID < views[j].RequestID
			}
			return views[i].StartedAt.Before(views[j].StartedAt)
		})
		writeJSON(w, http.StatusOK, map[string]any{"tool_requests": views})
	}
}

// desktopToolViewSanitized — копия view с результатом-копией (кэш записи не
// мутируется): вывод маскируется до передачи клиенту (§5.4), а без права
// View Sensitive Output опускается полностью — остаются метаданные результата
// (статус, exit code, признак усечения, redactions).
func desktopToolViewSanitized(view desktopToolRequestView, includeOutput bool) desktopToolRequestView {
	if view.Result == nil {
		return view
	}
	result := *view.Result
	result.Output = redactSensitiveText(result.Output)
	if !includeOutput {
		result.Output = ""
	}
	view.Result = &result
	return view
}

// handleToolRequestResult — завершение запроса результатом узла. Вывод
// считается уже маскированным клиентом; сервер ограничивает его размер.
func (d *desktopAPI) handleToolRequestResult(gate *controlplane.Gate) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermSendInstruction) {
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
		// Терминальные статусы результата: completed | failed | denied |
		// cancelled. Отказ политики/пользователя приходит как denied — его
		// причина должна дойти до агента («denied by policy», §5.2 шаг 8),
		// а не деградировать до безмолвного failed.
		if !desktopExecIsTerminal(result.Status) {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_status", Message: "result status must be terminal",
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
		rec, exists, err := d.desktopExecRequest(req.Context(), id)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if !exists || !desktopExecCanManage(rec.userID, actorID) {
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown tool request"})
			return
		}
		if desktopExecIsTerminal(rec.status) {
			writeError(w, http.StatusConflict, &desktopAPIError{
				Code: "already_finished", Message: "tool request is already in a terminal state",
			})
			return
		}
		updated, err := d.desktopRuntime().UpdateToolRequestStatus(req.Context(), id,
			result.Status, result.FinishedAt, desktopExecResultRow(&result))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if !updated {
			writeError(w, http.StatusConflict, &desktopAPIError{
				Code: "already_finished", Message: "tool request is already in a terminal state",
			})
			return
		}
		rec.result = &result
		rec.status = result.Status
		rec.finishedAt = result.FinishedAt
		d.nodes.cacheRec(rec)
		d.nodes.broadcastExec(desktopExecFrame{
			ToolRequestID: rec.payload.RequestID,
			SessionID:     rec.sessionID,
			Stream:        "status",
			Chunk:         result.Status,
			Terminal:      true,
		}, rec.userID)
		userID, payload, sessionID := rec.userID, rec.payload, rec.sessionID

		extra := map[string]any{}
		if result.ExitCode != nil {
			extra["exit_code"] = *result.ExitCode
		}
		if result.OutputTruncated {
			extra["output_truncated"] = true
		}
		if result.Output != "" {
			// Лента диалога показывает результат прямо в блоке инструмента
			// (§5.4); вывод уже маскирован узлом (Result Inspection).
			extra["output"] = result.Output
		}
		if result.Status == desktopExecStatusCompleted {
			d.emitToolEvent(req.Context(), userID, payload, sessionID, result.Status, "execution.completed", extra)
			d.emitToolEvent(req.Context(), userID, payload, sessionID, result.Status, "tool.completed", extra)
		} else {
			d.emitToolEvent(req.Context(), userID, payload, sessionID, result.Status, "execution.failed", extra)
			d.emitToolEvent(req.Context(), userID, payload, sessionID, result.Status, "tool.failed", extra)
		}
		emitExecutionEvent(req.Context(), d.events, execTerminalOperationEvent(result.Status,
			time.Now().UTC(), execToolOperationContext(payload, userID, sessionID), "result", extra))
		if err := d.store.RecordAccessAudit(req.Context(), actorID, "tool_request.result", "tool_request",
			id, map[string]any{"status": result.Status}); err != nil {
			d.log.Warn("desktop: tool result audit failed", "request", id, "err", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": result, "status": result.Status})
	}
}

// handleToolRequestCancel — немедленная остановка: запрос и его сессия
// закрываются со статусом cancelled (§17.2).
// executionToolCancel — единый сервисный путь отмены tool request (§2.2):
// тот же механизм, что POST /v1/desktop/tool-requests/{id}/cancel — команда
// отмены узлу (WS-кадр статуса → localruntime убивает процесс), терминальность
// записи и события операции. Контракт результата честный: изменение записи
// в БД не выдаётся за доказательство остановки — для запущенного процесса
// команда доставлена узлу (cancel_requested), остановку подтверждает отчёт
// исполнителя; никогда не запущенный запрос отменён полностью (cancelled).
// Управление не зависит от того, открыт ли экран Execution (§2.2).
func (d *desktopAPI) executionToolCancel(ctx context.Context, requestID, actorID, reason string) (executionCancelResult, error) {
	rec, exists, err := d.desktopExecRequest(ctx, requestID)
	if err != nil {
		return executionCancelResult{Status: execCancelFailed}, err
	}
	if !exists {
		return executionCancelResult{Status: execCancelFailed}, &desktopAPIError{Code: "not_found", Message: "unknown tool request"}
	}
	if desktopExecIsTerminal(rec.status) {
		return executionCancelResult{Status: execCancelAlreadyDone,
			Detail: "tool request is already in a terminal state (" + rec.status + ")"}, nil
	}
	wasRunning := rec.runningAt != nil
	emitExecutionEvent(ctx, d.events, execstream.OperationCancelRequested(time.Now().UTC(),
		execToolOperationContext(rec.payload, rec.userID, rec.sessionID), reason,
		map[string]any{"requested_by": actorID}))
	if !d.finalizeToolRequest(ctx, rec, desktopExecStatusCancelled, map[string]any{"reason": reason, "requested_by": actorID}) {
		return executionCancelResult{Status: execCancelRaced, Detail: "completion raced with cancellation"}, nil
	}
	if err := d.store.RecordAccessAudit(ctx, actorID, "tool_request.cancelled", "tool_request", requestID, map[string]any{"reason": reason}); err != nil {
		d.log.Warn("desktop: tool cancel audit failed", "request", requestID, "err", err)
	}
	if !wasRunning {
		return executionCancelResult{Status: execCancelCancelled,
			Detail: "queued request dropped; no process was running"}, nil
	}
	return executionCancelResult{Status: execCancelRequested,
		Detail: "cancellation delivered to the connector; the connector confirms termination with its result"}, nil
}

func (d *desktopAPI) handleToolRequestCancel(gate *controlplane.Gate) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermStopOperation) {
			return
		}
		actorID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		id := req.PathValue("id")
		rec, exists, err := d.desktopExecRequest(req.Context(), id)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if !exists || !desktopExecCanManage(rec.userID, actorID) {
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown tool request"})
			return
		}
		// Единый сервисный путь (§2.2): тот же код, что у Execution Control
		// (Stop Operation / Stop Run / Emergency Stop).
		result, err := d.executionToolCancel(req.Context(), id, actorID, "cancelled_by_operator")
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if result.Status == execCancelAlreadyDone {
			writeError(w, http.StatusConflict, &desktopAPIError{
				Code: "already_finished", Message: "tool request is already in a terminal state",
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"request_id": id, "status": desktopExecStatusCancelled,
			"cancel_status": result.Status, "cancel_detail": result.Detail,
		})
	}
}

// handleToolRequestStream — приём чанков живого вывода от узла. stdout/stderr/
// progress рассылаются подписчикам WS; status-чанки дополнительно журналируются.
func (d *desktopAPI) handleToolRequestStream(gate *controlplane.Gate) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermSendInstruction) {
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
		rec, exists, err := d.desktopExecRequest(req.Context(), id)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if !exists || !desktopExecCanManage(rec.userID, actorID) {
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown tool request"})
			return
		}
		if desktopExecIsTerminal(rec.status) {
			writeError(w, http.StatusConflict, &desktopAPIError{
				Code: "already_finished", Message: "tool request is already in a terminal state",
			})
			return
		}
		if in.Stream == "status" {
			word := strings.TrimSpace(in.Chunk)
			if word == desktopExecStatusAwaiting && rec.status == desktopExecStatusAuthorized {
				// Политика узла требует решения человека (§5.2 шаг 5): запрос
				// разрешения уходит в контекст диалога (карточка HITL в ленте).
				// risk — оценка супервайзера узла, видна в карточке.
				updated, err := d.desktopRuntime().UpdateToolRequestStatus(req.Context(), id,
					desktopExecStatusAwaiting, nil, nil)
				if err == nil && updated {
					rec.status = desktopExecStatusAwaiting
					d.nodes.cacheRec(rec)
					d.requestHumanApproval(req.Context(), rec, in.Risk)
				}
				statusEvent = "status"
			} else if word == desktopExecStatusRunning && (rec.status == desktopExecStatusAuthorized || rec.status == desktopExecStatusAwaiting) {
				now := time.Now().UTC()
				updated, err := d.desktopRuntime().UpdateToolRequestStatus(req.Context(), id,
					desktopExecStatusRunning, nil, nil)
				if err != nil {
					writeError(w, http.StatusInternalServerError, err)
					return
				}
				if updated {
					rec.status = desktopExecStatusRunning
					rec.runningAt = &now
					d.nodes.cacheRec(rec)
					statusEvent = "started"
				} else {
					// Гонка с финальным переходом: терминальное состояние финально.
					if current, found, err := d.desktopExecRequest(req.Context(), id); err == nil && found && desktopExecIsTerminal(current.status) {
						writeError(w, http.StatusConflict, &desktopAPIError{
							Code: "already_finished", Message: "tool request is already in a terminal state",
						})
						return
					}
					statusEvent = "status"
				}
			} else {
				statusEvent = "status"
			}
		}
		d.nodes.broadcastExec(desktopExecFrame{
			ToolRequestID: rec.payload.RequestID,
			SessionID:     rec.sessionID,
			Stream:        in.Stream,
			Chunk:         in.Chunk,
		}, rec.userID)
		userID, payload, sessionID, status := rec.userID, rec.payload, rec.sessionID, rec.status

		switch statusEvent {
		case "started":
			d.emitToolEvent(req.Context(), userID, payload, sessionID, status, "tool.started", nil)
			d.emitToolEvent(req.Context(), userID, payload, sessionID, status, "execution.started", nil)
			// Фактический запуск операции (§4.5 п.4): один раз на переход в running.
			emitExecutionEvent(req.Context(), d.events, execstream.OperationStarted(time.Now().UTC(),
				execToolOperationContext(payload, userID, sessionID), nil))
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
		if !allowPermission(w, req, gate, PermViewOperations) {
			return
		}
		// §5.4: живой вывод stdout/stderr — чувствительное содержимое; без
		// View Sensitive Output канал отдаёт только статус/прогресс.
		sensitive := requestHasPermission(req, gate, PermViewSensitiveOutput)
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		requestID := req.URL.Query().Get("tool_request_id")
		terminalPending := ""
		pendingSessionID := ""
		if requestID != "" {
			rec, found, err := d.desktopExecRequest(req.Context(), requestID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			if !found || rec.userID != userID {
				writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown tool request"})
				return
			}
			if desktopExecIsTerminal(rec.status) {
				terminalPending = rec.status
				pendingSessionID = rec.sessionID
			}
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
		audited := false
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
				if frame.Stream == "stdout" || frame.Stream == "stderr" {
					if !sensitive {
						// Метаданные без содержимого (§5.4); терминальность
						// обрабатывается даже без отданного фрейма.
						if frame.Terminal && requestID != "" && frame.ToolRequestID == requestID {
							conn.Close(websocket.StatusNormalClosure, "done")
							return
						}
						continue
					}
					// Маскирование секретов до передачи клиенту (§5.4).
					frame.Chunk = redactSensitiveText(frame.Chunk)
					if !audited && frame.Chunk != "" {
						audited = true
						// §5.3: открытие живого вывода — фактическое чтение.
						auditSensitiveView(ctx, d.store, req, workspace.AuditSensitiveOutputViewed, workspace.SensitiveViewAccess{
							DataType: "operation_output", EntityKind: "tool_request",
							EntityID: firstNonEmpty(requestID, frame.ToolRequestID),
						}, sensitiveFingerprint("execution-stream", requestID, frame.ToolRequestID))
					}
				}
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
