package main

// Локальное исполнение из агентского хода (§5 плана UX): инструменты local_*
// (состав и схемы — kernel/agent/localexec.go) создают канонический Tool
// Request локального узла (та же механика desktop_execution.go — payload_hash,
// идемпотентность вставки, ограничение срока) и дожидаются терминального
// результата, который нормализуется в ответ инструмента. Политика, Supervision
// и Result Inspection остаются на стороне узла и сервера — здесь нет обходного
// пути мимо механизма разрешений (§5.3).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// localExecToolVersion — версия контракта аргументов (каноническая часть
// payload_hash; схемы соответствуют исполнителям desktop/crates/localruntime).
// 1.1 — аргумент `cwd` (явный рабочий каталог shell) и его канонизация в
// working_directory запроса; старые запросы с версией 1.0 валидируются
// своей версией и продолжают работать.
const localExecToolVersion = "1.1"

// localExecToolTimeout — бюджет одного локального вызова в ходе диалога:
// это операция, а не lookup (2 с); её предел — таймаут хода (webTurnTimeout).
const localExecToolTimeout = 5 * time.Minute

// desktopLocalExec — мост «вызов инструмента → Tool Request → результат».
type desktopLocalExec struct {
	runtime desktopRuntimeStore
	// poll — период опроса терминального статуса (тесты уменьшают).
	poll time.Duration
}

func newDesktopLocalExec(runtime desktopRuntimeStore) *desktopLocalExec {
	return &desktopLocalExec{runtime: runtime, poll: time.Second}
}

// desktopLocalExecutor отдаёт локальные инструменты ранов ядру: kernel/agent
// получает только поверхность LocalExecutor (инверсия зависимости §5.2).
type desktopLocalExecutor struct{ x *desktopLocalExec }

var _ agent.LocalExecutor = desktopLocalExecutor{}

func (a desktopLocalExecutor) RunLocalTool(ctx context.Context, call agent.LocalToolCall) (string, error) {
	return a.x.runLocal(ctx, call.OwnerID, call.Project,
		agent.LocalExecToolID(call.ToolName), call.Arguments, call.OperationID, call.RunID)
}

// buildLocalExecTools — инструменты локального исполнения для тира хода.
// Без узла исполнения инструменты не предлагаются модели: агенту незачем
// звать то, что заведомо не выполнится.
func buildLocalExecTools(runtime desktopRuntimeStore, ownerID, projectID string) []directTool {
	if runtime == nil || ownerID == "" {
		return nil
	}
	nodes, err := runtime.ListExecutionNodes(context.Background(), ownerID)
	if err != nil || !localExecHasNode(nodes) {
		return nil
	}
	x := newDesktopLocalExec(runtime)
	defs := agent.LocalExecToolDefs()
	tools := make([]directTool, 0, len(defs))
	for _, def := range defs {
		def := def
		tools = append(tools, directTool{
			def:     def,
			timeout: localExecToolTimeout,
			run: func(ctx context.Context, args map[string]any) (string, error) {
				return x.runLocal(ctx, ownerID, projectID, agent.LocalExecToolID(def.Name), args, "", "")
			},
		})
	}
	return tools
}

func localExecHasNode(nodes []workspace.DesktopExecutionNode) bool {
	for _, node := range nodes {
		if node.RevokedAt == nil {
			return true
		}
	}
	return false
}

// desktopExecSafeID — URL-безопасный фрагмент идентификатора. id запроса
// живёт в путях API (/v1/desktop/tool-requests/{id}/result|cancel|stream):
// слеши и спецсимволы ломают маршрутизацию — результат не доходит до
// сервера и запрос «виснет» до таймаута. Детерминированность сохраняется:
// одинаковый operation_id даёт одинаковый id (идемпотентность повторов).
func desktopExecSafeID(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 120 {
		// Составные id (bgtask-…/run/turn/…/call_…) длинные: читаемый префикс
		// + хеш хвоста — коллизии исключены, строка остаётся стабильной.
		sum := sha256.Sum256([]byte(raw))
		s = s[:88] + "-" + hex.EncodeToString(sum[:8])
	}
	if s == "" {
		s = desktopExecID("op-")
	}
	return s
}

// runLocal — канонический Tool Request и ожидание результата (§5.2 шаги 2–9).
// При наличии operationID идентификатор запроса детерминирован: повтор
// активности или повторная доставка склеиваются идемпотентной вставкой —
// инструмент не исполняется дважды (§5.3).
func (x *desktopLocalExec) runLocal(
	ctx context.Context,
	ownerID, projectID, toolID string,
	args map[string]any,
	operationID string,
	runID string,
) (string, error) {
	if toolID == "" {
		return "", fmt.Errorf("unknown local tool")
	}
	// `cwd` из аргументов — явный рабочий каталог вызова (§12.1): он остаётся
	// в аргументах (контракт инструмента) и попадает в каноническое
	// working_directory запроса — проверка против разрешённых корней живёт
	// в политике узла (deny-by-default), здесь каталог только фиксируется.
	var workingDirectory *string
	if raw, ok := args["cwd"]; ok && raw != nil {
		cwd, ok := raw.(string)
		if !ok || cwd == "" {
			return "", fmt.Errorf("cwd must be a non-empty string")
		}
		workingDirectory = &cwd
	}
	node, err := x.pickNode(ctx, ownerID)
	if err != nil {
		return "", err
	}
	hash, err := desktopExecComputeHash(toolID, localExecToolVersion, args, workingDirectory)
	if err != nil {
		return "", fmt.Errorf("arguments are not canonicalizable: %w", err)
	}
	now := time.Now().UTC()
	requestID := desktopExecID("req-")
	if operationID != "" {
		requestID = "req-" + desktopExecSafeID(operationID)
	}
	timeout := int64(600)
	workingDir := ""
	if workingDirectory != nil {
		workingDir = *workingDirectory
	}
	// Единая история операции (§4.5): запрос → авторизация → …; operation_id
	// совпадает с мостом tool request (operation_id ?: request_id), чтобы
	// события запуска/результата склеивались с этой цепочкой (§4.6).
	opID := requestID
	if operationID != "" {
		opID = operationID
	}
	opCtx := execstream.OperationContext{
		OperationID: opID,
		Name:        executionOperationForTool(toolID, args),
		RunID:       runID,
		TargetID:    workstationTargetID(node.ID),
		Actor:       execstream.Actor{Type: "agent", ID: "conversation"},
		User:        node.Owner,
	}
	opDetail := map[string]any{"node_id": node.ID, "tool_id": toolID}
	if projectID != "" {
		opDetail["project"] = projectID
	}
	emitExecutionEvent(ctx, nil, execstream.OperationRequested(now, opCtx, opDetail))
	// Unified Execution Dispatcher (§8.2): операция авторизуется мандатом до
	// создания запроса — обходных путей мимо контура нет (§20.10). Отказ
	// возвращается текстом: модель видит причину (§19.4).
	auth, err := authorizeExecutionOperation(ctx, executionMandateStoreOf(x.runtime), UnifiedExecutionOperation{
		UserID:    node.Owner,
		RunID:     runID,
		AgentID:   "conversation",
		TargetID:  workstationTargetID(node.ID),
		Operation: executionOperationForTool(toolID, args),
		Path:      workingDir,
	})
	if err != nil {
		emitExecutionEvent(ctx, nil, execstream.OperationDenied(now, opCtx, err.Error(), opDetail))
		return "", err
	}
	opCtx.MandateID = auth.MandateID
	opDetail["mandate_id"] = auth.MandateID
	opDetail["outcome"] = auth.Verdict.Outcome
	if auth.Implicit {
		opDetail["implicit"] = true
	}
	emitExecutionEvent(ctx, nil, execstream.OperationAuthorized(now, opCtx, opDetail))
	payload := desktopToolRequestPayload{
		desktopToolRequest: desktopToolRequest{
			RequestID:          requestID,
			AgentID:            "conversation",
			NodeID:             node.ID,
			ToolID:             toolID,
			ToolVersion:        localExecToolVersion,
			Arguments:          args,
			WorkingDir:         workingDir,
			RequestedResources: []string{},
			ExpectedEffects:    []string{},
			TimeoutSeconds:     &timeout,
			PayloadHash:        hash,
			CreatedAt:          now,
		},
		OperationID: operationID,
		Project:     projectID,
		RunID:       runID,
		MandateID:   auth.MandateID,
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
		return "", fmt.Errorf("tool request is not serializable: %w", err)
	}
	inserted, err := x.runtime.InsertToolRequest(ctx, row)
	if err != nil {
		emitExecutionEvent(ctx, nil, execstream.OperationFailed(now, opCtx, "tool request insert failed", opDetail))
		return "", err
	}
	if !inserted {
		// Идемпотентная повторная доставка того же запроса — ок: терминал
		// будет дождан тем же опросом (другое содержимое под тем же id
		// невозможно — payload_hash привязан к точному запросу).
		_ = row
	}
	return x.await(ctx, opCtx, payload.RequestID, now.Add(time.Duration(timeout)*time.Second))
}

// await — опрос терминального статуса; отмена контекста останавливает и
// запрос на узле (§5.3 «корректная отмена»). Терминальные события результата
// эмитит мост tool request (handleToolRequestResult/finalizeToolRequest) —
// здесь фиксируются только синтетические завершения самого моста.
func (x *desktopLocalExec) await(ctx context.Context, opCtx execstream.OperationContext, requestID string, deadline time.Time) (string, error) {
	ticker := time.NewTicker(x.poll)
	defer ticker.Stop()
	for {
		row, err := x.runtime.GetToolRequest(ctx, requestID)
		if err == nil && desktopExecIsTerminal(row.Status) {
			return localExecNormalize(row)
		}
		select {
		case <-ctx.Done():
			// Остановка хода/отмена — запрос тоже останавливается, история
			// остаётся в хранилище запросов.
			finished := time.Now().UTC()
			_, _ = x.runtime.UpdateToolRequestStatus(context.Background(), requestID,
				desktopExecStatusCancelled, &finished, nil)
			emitExecutionEvent(context.Background(), nil, execstream.OperationCancelled(finished, opCtx,
				"cancelled", map[string]any{"request_id": requestID}))
			return "", fmt.Errorf("local tool cancelled: %w", ctx.Err())
		case <-ticker.C:
			if time.Now().After(deadline) {
				finished := time.Now().UTC()
				_, _ = x.runtime.UpdateToolRequestStatus(context.Background(), requestID,
					desktopExecStatusFailed, &finished, nil)
				emitExecutionEvent(context.Background(), nil, execstream.OperationTimeout(finished, opCtx,
					"timeout", map[string]any{"request_id": requestID}))
				return "", fmt.Errorf("local tool timed out on the execution node")
			}
		}
	}
}

// localExecNormalize — результат узла в ответ инструмента (шаг 8 §5.2).
func localExecNormalize(row workspace.DesktopToolRequest) (string, error) {
	res := row.Result
	if res == nil {
		if row.Status == desktopExecStatusCompleted {
			return "ok", nil
		}
		return "", fmt.Errorf("local tool finished with status %s", row.Status)
	}
	content := res.Output
	if res.OutputTruncated {
		content += "\n[output truncated]"
	}
	if res.ExitCode != nil {
		content = fmt.Sprintf("exit_code=%d\n%s", *res.ExitCode, content)
	}
	switch res.Status {
	case desktopExecStatusCompleted:
		return strings.TrimSpace(content), nil
	case desktopExecStatusDenied:
		return "", fmt.Errorf("local tool was denied by policy or the user: %s", strings.TrimSpace(content))
	case desktopExecStatusCancelled:
		return "", fmt.Errorf("local tool was cancelled: %s", strings.TrimSpace(content))
	default:
		return "", fmt.Errorf("local tool failed: %s", strings.TrimSpace(content))
	}
}

// pickNode — узел исполнения владельца: самый свежий по heartbeat
// (старые регистрации после переустановок не должны принимать запросы).
func (x *desktopLocalExec) pickNode(ctx context.Context, ownerID string) (workspace.DesktopExecutionNode, error) {
	nodes, err := x.runtime.ListExecutionNodes(ctx, ownerID)
	if err != nil {
		return workspace.DesktopExecutionNode{}, err
	}
	best := workspace.DesktopExecutionNode{}
	bestSeen := time.Time{}
	found := false
	for _, node := range nodes {
		if node.RevokedAt != nil {
			continue
		}
		seen := time.Time{}
		if node.LastSeenAt != nil {
			seen = *node.LastSeenAt
		}
		if !found || seen.After(bestSeen) {
			best, bestSeen, found = node, seen, true
		}
	}
	if !found {
		return workspace.DesktopExecutionNode{}, fmt.Errorf("no local execution node is registered for this user")
	}
	return best, nil
}
