package workspace

// Персистентность Local Runtime Desktop-протокола (temporality.desktop/1,
// docs/temporality-desktop.md §10.2, §10.5–§10.7): реестр Local Execution
// Nodes и очередь tool requests живут в базе (миграция 0052), чтобы состояние
// исполнения переживало рестарт ядра. Сессии исполнения — те же строки
// desktop_tool_request (session_id и метки времени жизненного цикла).
//
// Скоуп-правила живут у вызывающих (self-scope по user_id/owner_id): строка
// чужого пользователя не видна и не изменяется — WHERE пинит идентичность
// строки там, где это важно (workos.go).

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// DesktopExecutionNode — строка desktop_execution_node. RevokedAt — источник
// состояния подключения: непустой → узел отозван; протухание heartbeat
// отражает читатель (connection_state=unavailable при чтении).
type DesktopExecutionNode struct {
	ID             string
	Owner          string
	OS             string
	ClientVersion  string
	AvailableTools []string
	SecurityStatus string
	RegisteredAt   time.Time
	LastSeenAt     *time.Time
	RevokedAt      *time.Time
}

// DesktopToolResult — результат локального инструмента (колонки результата
// desktop_tool_request). Nil-указатель на результат — результата нет
// (запрос закрыт отменой/восстановлением, а не результатом узла).
type DesktopToolResult struct {
	Status          string
	ExitCode        *int
	Output          string
	OutputTruncated bool
	ResultData      json.RawMessage
	Redactions      json.RawMessage
	Provenance      json.RawMessage
	FinishedAt      *time.Time
}

// DesktopToolRequest — строка desktop_tool_request: payload запроса плюс
// состояние жизненного цикла сессии исполнения. Запрос неизменяем после
// авторизации: меняются только Status/StartedAt/FinishedAt и Result.
type DesktopToolRequest struct {
	RequestID             string
	UserID                string
	NodeID                string
	TaskID                string
	SagaID                string
	AgentID               string
	SupervisorContextID   string
	ToolID                string
	ToolVersion           string
	Arguments             json.RawMessage
	WorkingDirectory      string
	RequestedResources    []string
	ExpectedEffects       []string
	ExpectedResultSchema  json.RawMessage
	RiskContext           json.RawMessage
	RequestedCapabilities []string
	Project               string
	OperationID           string
	// RunID — ран-владелец вызова: события инструмента привязываются к
	// трейсу рана в журнале наблюдений (context.run).
	RunID string
	// MandateID — мандат, которым авторизована операция (Unified Execution
	// Dispatcher §8): проверка полномочий до выполнения, связь с Run и
	// отзывом (§12.3). Пустой — легаси-запрос без мандата.
	MandateID      string
	PayloadHash    string
	TimeoutSeconds *int64
	ExpiresAt      *time.Time
	CreatedAt      time.Time
	AuthorizedAt   time.Time
	StartedAt      *time.Time
	FinishedAt     *time.Time
	SessionID      string
	Status         string
	Result         *DesktopToolResult
}

// DesktopToolRequestFilter сужает выборку запросов; пустое поле — без фильтра.
type DesktopToolRequestFilter struct {
	UserID string
	NodeID string
	Status string
	Open   bool // только незавершённые (не терминальный статус)
}

// Терминальные статусы ToolRequest — в точности desktopExecIsTerminal ядра;
// SQL ниже обязан делить этот список (guard финального перехода).
const desktopTerminalStatusesSQL = `'completed','failed','denied','cancelled'`

const desktopNodeColumns = `id, owner_id, os, client_version, available_tools, security_status,
	registered_at, last_seen_at, revoked_at`

const desktopToolRequestColumns = `request_id, user_id, node_id, task_id, saga_id, agent_id,
	supervisor_context_id, tool_id, tool_version, arguments, working_directory, requested_resources,
	expected_effects, expected_result_schema, risk_context, requested_capabilities,
	project, operation_id, run_id, mandate_id, payload_hash, timeout_seconds, expires_at,
	created_at, authorized_at, started_at, finished_at, session_id, status,
	result_status, exit_code, output, output_truncated, result_data, redactions, provenance`

// desktopRawJSONB сохраняет сырой JSON без перекодирования: пустой — SQL NULL
// (поле отсутствует в JSON-ответе), «null» остаётся JSON-null как в запросе.
func desktopRawJSONB(raw json.RawMessage) []byte {
	if len(raw) == 0 {
		return nil
	}
	return raw
}

// desktopJSONBNullable обратен desktopRawJSONB: SQL NULL → nil.
func desktopJSONBNullable(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	return json.RawMessage(raw)
}

// ---------------------------------------------------------------------------
// Реестр узлов
// ---------------------------------------------------------------------------

// UpsertExecutionNode регистрирует/перерегистрирует узел и возвращает факт
// предыдущего существования идентификатора. Перерегистрация сбрасывает отзыв
// (revoked_at = NULL) — полная замена строки, как и вложенный реестр.
func (s *Store) UpsertExecutionNode(ctx context.Context, node DesktopExecutionNode) (bool, error) {
	tools := node.AvailableTools
	if tools == nil {
		tools = []string{}
	}
	args := []any{node.ID, node.Owner, node.OS, node.ClientVersion, jsonbBytes(tools),
		node.SecurityStatus, node.RegisteredAt, node.LastSeenAt}
	tag, err := s.pool.Exec(ctx,
		`INSERT INTO desktop_execution_node (id, owner_id, os, client_version, available_tools,
			security_status, registered_at, last_seen_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		 ON CONFLICT (id) DO NOTHING`, args...)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() > 0 {
		return false, nil
	}
	_, err = s.pool.Exec(ctx,
		`UPDATE desktop_execution_node SET owner_id = $2, os = $3, client_version = $4,
			available_tools = $5, security_status = $6, registered_at = $7, last_seen_at = $8
		 WHERE id = $1`, args...)
	return true, err
}

// ReinstateExecutionNode снимает отзыв узла (§3.5): явное действие
// пользователя; перерегистрация сама отзыв не снимает (решения владельца
// переживают переподключения).
func (s *Store) ReinstateExecutionNode(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE desktop_execution_node SET revoked_at = NULL, last_seen_at = now() WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// GetExecutionNode возвращает один узел (ErrNotFound — не зарегистрирован).
func (s *Store) GetExecutionNode(ctx context.Context, id string) (DesktopExecutionNode, error) {
	node, err := scanDesktopExecutionNode(s.pool.QueryRow(ctx,
		`SELECT `+desktopNodeColumns+` FROM desktop_execution_node WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return DesktopExecutionNode{}, ErrNotFound
	}
	return node, err
}

// ListExecutionNodes отдаёт узлы владельца в детерминированном порядке.
func (s *Store) ListExecutionNodes(ctx context.Context, owner string) ([]DesktopExecutionNode, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+desktopNodeColumns+` FROM desktop_execution_node WHERE owner_id = $1
		 ORDER BY registered_at, id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DesktopExecutionNode{}
	for rows.Next() {
		node, err := scanDesktopExecutionNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, node)
	}
	return out, rows.Err()
}

// RevokeExecutionNode помечает узел отозванным (revoked_at = now).
func (s *Store) RevokeExecutionNode(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE desktop_execution_node SET revoked_at = now() WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchNodeHeartbeat фиксирует подтверждение жизни узла.
func (s *Store) TouchNodeHeartbeat(ctx context.Context, id string, at time.Time) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE desktop_execution_node SET last_seen_at = $2 WHERE id = $1`, id, at)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// scanDesktopExecutionNode читает одну строку узла.
func scanDesktopExecutionNode(row pgx.Row) (DesktopExecutionNode, error) {
	var node DesktopExecutionNode
	var tools []byte
	err := row.Scan(&node.ID, &node.Owner, &node.OS, &node.ClientVersion, &tools,
		&node.SecurityStatus, &node.RegisteredAt, &node.LastSeenAt, &node.RevokedAt)
	if err != nil {
		return DesktopExecutionNode{}, err
	}
	node.AvailableTools = jsonbStrings(tools)
	return node, nil
}

// ---------------------------------------------------------------------------
// Очередь tool requests
// ---------------------------------------------------------------------------

// InsertToolRequest вставляет запрос; false — request_id уже занят
// (идемпотентная повторная доставка возвращает существующую строку).
// insertToolRequestSQL — вставка tool request (общая для обычного и
// fenced-путей; §4 — проверки в одной транзакции с вставкой).
const insertToolRequestSQL = `INSERT INTO desktop_tool_request (request_id, user_id, node_id, task_id, saga_id, agent_id,
	supervisor_context_id, tool_id, tool_version, arguments, working_directory,
	requested_resources, expected_effects, expected_result_schema, risk_context,
	requested_capabilities, project, operation_id, run_id, mandate_id, payload_hash, timeout_seconds, expires_at,
	created_at, authorized_at, session_id, status)
	 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18,
	$19, $20, $21, $22, $23, $24, $25, $26, $27)
	 ON CONFLICT (request_id) DO NOTHING`

func toolRequestInsertArgs(req DesktopToolRequest) []any {
	resources := req.RequestedResources
	if resources == nil {
		resources = []string{}
	}
	effects := req.ExpectedEffects
	if effects == nil {
		effects = []string{}
	}
	return []any{
		req.RequestID, req.UserID, req.NodeID, req.TaskID, req.SagaID, req.AgentID,
		req.SupervisorContextID, req.ToolID, req.ToolVersion,
		desktopRawJSONB(req.Arguments), req.WorkingDirectory,
		jsonbBytes(resources), jsonbBytes(effects),
		desktopRawJSONB(req.ExpectedResultSchema), desktopRawJSONB(req.RiskContext),
		jsonbBytes(req.RequestedCapabilities),
		req.Project, req.OperationID, req.RunID, req.MandateID, req.PayloadHash, req.TimeoutSeconds, req.ExpiresAt,
		req.CreatedAt, req.AuthorizedAt, req.SessionID, req.Status,
	}
}

func (s *Store) InsertToolRequest(ctx context.Context, req DesktopToolRequest) (bool, error) {
	tag, err := s.pool.Exec(ctx, insertToolRequestSQL, toolRequestInsertArgs(req)...)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// MandateUsage — фактическое потребление бюджета мандата
// (docs/uee-execution-control-fixes.md §3.2): число операций и накопленное
// время исполнения по журналу tool request (незавершённые не считаются:
// их время ещё неизвестно, завершение добавит).
type MandateUsage struct {
	Operations     int
	RuntimeSeconds float64
}

// MandateUsage считает операции мандата и сумму (finished_at - started_at)
// завершённых запросов — для runtime-проверки бюджетов (§3.2–3.4).
func (s *Store) MandateUsage(ctx context.Context, mandateID string) (MandateUsage, error) {
	var usage MandateUsage
	err := s.pool.QueryRow(ctx,
		`SELECT COUNT(*),
		        COALESCE(SUM(EXTRACT(EPOCH FROM (finished_at - started_at))), 0)
		 FROM desktop_tool_request
		 WHERE mandate_id = $1`, mandateID).Scan(&usage.Operations, &usage.RuntimeSeconds)
	if err != nil {
		return MandateUsage{}, err
	}
	return usage, nil
}

// CreateToolRequestUnderMandate — атомарная проверка полномочий перед
// фактическим запуском (docs/uee-execution-control-fixes.md §4.1): строка
// мандата блокируется FOR UPDATE, поэтому отзыв/приостановка мандата (UPDATE
// той же строки) сериализуется с созданием — приоритет у команды управления
// (§4.2), операция по устаревшему разрешению не начинается. В той же
// транзакции перепроверяются состояние Run (ECP pause/stop) и доступность
// среды. ok=false — запрос не создан (reason — причина для пользователя).
func (s *Store) CreateToolRequestUnderMandate(ctx context.Context, req DesktopToolRequest, mandateID string) (bool, string, error) {
	if mandateID == "" {
		ok, err := s.InsertToolRequest(ctx, req)
		return ok, "", err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var status, targetID string
	err = tx.QueryRow(ctx,
		`SELECT status, COALESCE(target_id, '') FROM desktop_mandate WHERE id=$1 FOR UPDATE`,
		mandateID).Scan(&status, &targetID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "mandate " + mandateID + " is not active: it no longer exists (request a new mandate)", nil
	}
	if err != nil {
		return false, "", err
	}
	if status != MandateStatusActive {
		return false, "mandate " + mandateID + " is " + status + ": user stop/revocation wins over the new operation (§4.2)", nil
	}
	// Состояние Run: приостановленный/остановленный Run не получает операций.
	var blockType string
	err = tx.QueryRow(ctx,
		`SELECT type FROM intervention
		 WHERE run_id=$1 AND status='applied' AND type IN ('pause_run','stop_run')
		 LIMIT 1`, req.RunID).Scan(&blockType)
	if err == nil {
		return false, "run " + req.RunID + " is " + blockType + " by an execution intervention", nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, "", err
	}
	// Доступность среды: заблокированная/отозванная среда не получает операций.
	if targetID != "" {
		var enabled bool
		var revokedAt *time.Time
		err = tx.QueryRow(ctx,
			`SELECT enabled, revoked_at FROM execution_target WHERE id=$1`, targetID).Scan(&enabled, &revokedAt)
		if err == nil && (!enabled || revokedAt != nil) {
			return false, "target " + targetID + " is not available (disabled or revoked)", nil
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, "", err
		}
	}

	tag, err := tx.Exec(ctx, insertToolRequestSQL, toolRequestInsertArgs(req)...)
	if err != nil {
		return false, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, "", err
	}
	return tag.RowsAffected() > 0, "", nil
}

// GetToolRequest возвращает один запрос (ErrNotFound — неизвестный request_id).
func (s *Store) GetToolRequest(ctx context.Context, requestID string) (DesktopToolRequest, error) {
	req, err := scanDesktopToolRequest(s.pool.QueryRow(ctx,
		`SELECT `+desktopToolRequestColumns+` FROM desktop_tool_request WHERE request_id = $1`, requestID))
	if errors.Is(err, pgx.ErrNoRows) {
		return DesktopToolRequest{}, ErrNotFound
	}
	return req, err
}

// ListToolRequests отдаёт запросы фильтра в детерминированном порядке.
func (s *Store) ListToolRequests(ctx context.Context, f DesktopToolRequestFilter) ([]DesktopToolRequest, error) {
	where, args := f.where()
	rows, err := s.pool.Query(ctx,
		`SELECT `+desktopToolRequestColumns+` FROM desktop_tool_request`+where+
			` ORDER BY authorized_at, request_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DesktopToolRequest{}
	for rows.Next() {
		req, err := scanDesktopToolRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, req)
	}
	return out, rows.Err()
}

// UpdateToolRequestStatus переводит запрос в новый статус: finished_at
// фиксируется терминальному переходу, started_at — переходу в running, result
// записывается вместе с завершением. false — переход не выполнен: запрос уже
// терминальный либо уже в этом статусе (терминальное состояние финально).
func (s *Store) UpdateToolRequestStatus(ctx context.Context, requestID, status string,
	finishedAt *time.Time, result *DesktopToolResult) (bool, error) {
	var resultStatus *string
	var exitCode *int
	var output *string
	var outputTruncated *bool
	var resultData, redactions, provenance []byte
	if result != nil {
		resultStatus = &result.Status
		exitCode = result.ExitCode
		output = &result.Output
		outputTruncated = &result.OutputTruncated
		resultData = desktopRawJSONB(result.ResultData)
		redactions = desktopRawJSONB(result.Redactions)
		provenance = desktopRawJSONB(result.Provenance)
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE desktop_tool_request SET status = $2, finished_at = $3,
			started_at = CASE WHEN $2 = 'running' THEN COALESCE(started_at, now()) ELSE started_at END,
			result_status = CASE WHEN $4::text IS NULL THEN result_status ELSE $4 END,
			exit_code = CASE WHEN $4::text IS NULL THEN exit_code ELSE $5 END,
			output = CASE WHEN $4::text IS NULL THEN output ELSE $6 END,
			output_truncated = CASE WHEN $4::text IS NULL THEN output_truncated ELSE $7 END,
			result_data = CASE WHEN $4::text IS NULL THEN result_data ELSE $8 END,
			redactions = CASE WHEN $4::text IS NULL THEN redactions ELSE $9 END,
			provenance = CASE WHEN $4::text IS NULL THEN provenance ELSE $10 END
		 WHERE request_id = $1 AND status NOT IN (`+desktopTerminalStatusesSQL+`) AND status <> $2`,
		requestID, status, finishedAt,
		resultStatus, exitCode, output, outputTruncated, resultData, redactions, provenance)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// scanDesktopToolRequest читает одну строку запроса.
func scanDesktopToolRequest(row pgx.Row) (DesktopToolRequest, error) {
	var req DesktopToolRequest
	var arguments, resources, effects, resultSchema, riskContext, capabilities []byte
	var resultData, redactions, provenance []byte
	var resultStatus *string
	var resultExit *int
	var resultOutput string
	var resultTruncated bool
	err := row.Scan(&req.RequestID, &req.UserID, &req.NodeID, &req.TaskID, &req.SagaID, &req.AgentID,
		&req.SupervisorContextID, &req.ToolID, &req.ToolVersion, &arguments, &req.WorkingDirectory,
		&resources, &effects, &resultSchema, &riskContext, &capabilities,
		&req.Project, &req.OperationID, &req.RunID, &req.MandateID, &req.PayloadHash, &req.TimeoutSeconds,
		&req.ExpiresAt, &req.CreatedAt, &req.AuthorizedAt, &req.StartedAt, &req.FinishedAt,
		&req.SessionID, &req.Status,
		&resultStatus, &resultExit, &resultOutput, &resultTruncated,
		&resultData, &redactions, &provenance)
	if err != nil {
		return DesktopToolRequest{}, err
	}
	req.Arguments = desktopJSONBNullable(arguments)
	if req.Arguments == nil {
		req.Arguments = json.RawMessage("null")
	}
	req.RequestedResources = jsonbStrings(resources)
	req.ExpectedEffects = jsonbStrings(effects)
	req.ExpectedResultSchema = desktopJSONBNullable(resultSchema)
	req.RiskContext = desktopJSONBNullable(riskContext)
	req.RequestedCapabilities = jsonbStrings(capabilities)
	if resultStatus != nil {
		req.Result = &DesktopToolResult{
			Status:          *resultStatus,
			ExitCode:        resultExit,
			Output:          resultOutput,
			OutputTruncated: resultTruncated,
			ResultData:      desktopJSONBNullable(resultData),
			Redactions:      desktopJSONBNullable(redactions),
			Provenance:      desktopJSONBNullable(provenance),
		}
		if req.FinishedAt != nil {
			finished := *req.FinishedAt
			req.Result.FinishedAt = &finished
		}
	}
	return req, nil
}

// where рендерит WHERE-клаузу фильтра и её позиционные аргументы.
func (f DesktopToolRequestFilter) where() (string, []any) {
	args := []any{}
	clauses := []string{}
	if f.UserID != "" {
		args = append(args, f.UserID)
		clauses = append(clauses, "user_id = $"+itoa(len(args)))
	}
	if f.NodeID != "" {
		args = append(args, f.NodeID)
		clauses = append(clauses, "node_id = $"+itoa(len(args)))
	}
	if f.Status != "" {
		args = append(args, f.Status)
		clauses = append(clauses, "status = $"+itoa(len(args)))
	}
	if f.Open {
		clauses = append(clauses, "status NOT IN ("+desktopTerminalStatusesSQL+")")
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// CancelToolRequestsByMandate отменяет открытые запросы мандата (§6.4 п.6:
// отзыв Mandate прекращает новые операции и завершает связанные Session).
// Возвращает число отменённых запросов; повтор ничего не меняет.
func (s *Store) CancelToolRequestsByMandate(ctx context.Context, mandateID string, at time.Time) (int, error) {
	if mandateID == "" {
		return 0, errors.New("mandate id is required")
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE desktop_tool_request SET status='cancelled', finished_at=$2
		 WHERE mandate_id=$1 AND status NOT IN (`+desktopTerminalStatusesSQL+`)`,
		mandateID, at)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}
