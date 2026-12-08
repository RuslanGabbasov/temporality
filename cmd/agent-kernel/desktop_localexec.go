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
	"fmt"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

// localExecToolVersion — версия контракта аргументов (каноническая часть
// payload_hash; схемы соответствуют исполнителям desktop/crates/localruntime).
const localExecToolVersion = "1.0"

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
		agent.LocalExecToolID(call.ToolName), call.Arguments, call.OperationID)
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
				return x.runLocal(ctx, ownerID, projectID, agent.LocalExecToolID(def.Name), args, "")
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

// runLocal — канонический Tool Request и ожидание результата (§5.2 шаги 2–9).
// При наличии operationID идентификатор запроса детерминирован: повтор
// активности или повторная доставка склеиваются идемпотентной вставкой —
// инструмент не исполняется дважды (§5.3).
func (x *desktopLocalExec) runLocal(
	ctx context.Context,
	ownerID, projectID, toolID string,
	args map[string]any,
	operationID string,
) (string, error) {
	if toolID == "" {
		return "", fmt.Errorf("unknown local tool")
	}
	node, err := x.pickNode(ctx, ownerID)
	if err != nil {
		return "", err
	}
	hash, err := desktopExecComputeHash(toolID, localExecToolVersion, args, nil)
	if err != nil {
		return "", fmt.Errorf("arguments are not canonicalizable: %w", err)
	}
	now := time.Now().UTC()
	requestID := desktopExecID("req-")
	if operationID != "" {
		requestID = "req-" + operationID
	}
	timeout := int64(600)
	payload := desktopToolRequestPayload{
		desktopToolRequest: desktopToolRequest{
			RequestID:          requestID,
			AgentID:            "conversation",
			NodeID:             node.ID,
			ToolID:             toolID,
			ToolVersion:        localExecToolVersion,
			Arguments:          args,
			RequestedResources: []string{},
			ExpectedEffects:    []string{},
			TimeoutSeconds:     &timeout,
			PayloadHash:        hash,
			CreatedAt:          now,
		},
		OperationID: operationID,
		Project:     projectID,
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
		return "", err
	}
	if !inserted {
		// Идемпотентная повторная доставка того же запроса — ок: терминал
		// будет дождан тем же опросом (другое содержимое под тем же id
		// невозможно — payload_hash привязан к точному запросу).
		_ = row
	}
	return x.await(ctx, payload.RequestID, now.Add(time.Duration(timeout)*time.Second))
}

// await — опрос терминального статуса; отмена контекста останавливает и
// запрос на узле (§5.3 «корректная отмена»).
func (x *desktopLocalExec) await(ctx context.Context, requestID string, deadline time.Time) (string, error) {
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
			return "", fmt.Errorf("local tool %s cancelled: %w", requestID, ctx.Err())
		case <-ticker.C:
			if time.Now().After(deadline) {
				finished := time.Now().UTC()
				_, _ = x.runtime.UpdateToolRequestStatus(context.Background(), requestID,
					desktopExecStatusFailed, &finished, nil)
				return "", fmt.Errorf("local tool %s timed out on the execution node", requestID)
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
		return "", fmt.Errorf("local tool %s finished with status %s", row.RequestID, row.Status)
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

// pickNode — узел исполнения владельца диалога: первый неотозванный.
func (x *desktopLocalExec) pickNode(ctx context.Context, ownerID string) (workspace.DesktopExecutionNode, error) {
	nodes, err := x.runtime.ListExecutionNodes(ctx, ownerID)
	if err != nil {
		return workspace.DesktopExecutionNode{}, err
	}
	for _, node := range nodes {
		if node.RevokedAt == nil {
			return node, nil
		}
	}
	return workspace.DesktopExecutionNode{}, fmt.Errorf("no local execution node is registered for this user")
}
