package main

// Локальное исполнение из агентского хода (§5 плана UX): инструменты local_*
// диалоговых тиров создают канонический Tool Request локального узла (та же
// механика desktop_execution.go — payload_hash, идемпотентность вставки,
// ограничение срока) и дожидаются терминального результата, который
// нормализуется в ответ инструмента. Политика, Supervision и Result
// Inspection остаются на стороне узла и сервера — здесь нет обходного пути
// мимо механизма разрешений (§5.3).

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

// localExecToolVersion — версия контракта аргументов (каноническая часть
// payload_hash; схемы соответствуют исполнителям desktop/crates/localruntime).
const localExecToolVersion = "1.0"

// desktopLocalExec — мост «вызов инструмента → Tool Request → результат».
type desktopLocalExec struct {
	runtime desktopRuntimeStore
	// poll — период опроса терминального статуса (тесты уменьшают).
	poll time.Duration
}

func newDesktopLocalExec(runtime desktopRuntimeStore) *desktopLocalExec {
	return &desktopLocalExec{runtime: runtime, poll: time.Second}
}

// localExecToolSpec — агентское имя инструмента, его канонический tool_id
// Local Runtime и схема аргументов существующего контракта исполнителя.
type localExecToolSpec struct {
	name        string
	toolID      string
	description string
	properties  map[string]any
	required    []string
}

// localExecToolSpecs — состав по §5.2 плана UX. Имена аргументов повторяют
// контракты исполнителей desktop/crates/localruntime/src/executor — параллельный
// протокол не создаётся.
var localExecToolSpecs = []localExecToolSpec{
	{
		name:   "local_shell",
		toolID: "shell",
		description: "Run a shell command on the USER'S LOCAL MACHINE through the local execution node " +
			"(not the server sandbox). Use for work that must touch the user's own environment: local files, " +
			"installed tools, dev servers. The result returns to this conversation; dangerous commands may " +
			"require the user's approval first.",
		properties: map[string]any{
			"command": map[string]any{"type": "string", "description": "Shell command line to execute"},
			"stdin":   map[string]any{"type": "string", "description": "Optional text fed to the command's stdin"},
			"env": map[string]any{
				"type":        "object",
				"description": "Optional environment variables for the command",
			},
		},
		required: []string{"command"},
	},
	{
		name:   "local_docker",
		toolID: "docker",
		description: "Run a docker command on the user's local machine (containers, images). " +
			"Returns the command output to this conversation.",
		properties: map[string]any{
			"container": map[string]any{"type": "string", "description": "Container name or id, when the action targets one"},
			"command":   map[string]any{"type": "string", "description": "Docker command to execute"},
		},
		required: []string{"command"},
	},
	{
		name:   "local_compose",
		toolID: "docker_compose",
		description: "Run a docker compose action on the user's local machine (up, down, ps, logs...). " +
			"Returns the command output to this conversation.",
		properties: map[string]any{
			"action": map[string]any{"type": "string", "description": "Compose action: up, down, ps, logs, restart..."},
			"service": map[string]any{
				"type":        "string",
				"description": "Optional service name the action applies to",
			},
			"command": map[string]any{"type": "string", "description": "Optional extra command line for the action"},
		},
		required: []string{"action"},
	},
	{
		name:   "local_http",
		toolID: "http",
		description: "Make an HTTP request from the user's local machine (local services, intranet). " +
			"Returns status and body to this conversation.",
		properties: map[string]any{
			"method":  map[string]any{"type": "string", "description": "HTTP method: GET, POST, PUT, PATCH, DELETE"},
			"url":     map[string]any{"type": "string", "description": "Request URL"},
			"headers": map[string]any{"type": "object", "description": "Optional request headers"},
			"body":    map[string]any{"type": "string", "description": "Optional request body"},
		},
		required: []string{"url"},
	},
	{
		name:   "local_files",
		toolID: "files",
		description: "Read, write, append, list or delete files on the user's local machine. " +
			"Returns the file content or listing to this conversation.",
		properties: map[string]any{
			"action":  map[string]any{"type": "string", "description": "One of: read, write, append, list, delete"},
			"path":    map[string]any{"type": "string", "description": "Absolute path in the user's file system"},
			"content": map[string]any{"type": "string", "description": "Content for write/append actions"},
		},
		required: []string{"action", "path"},
	},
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
	tools := make([]directTool, 0, len(localExecToolSpecs))
	for _, spec := range localExecToolSpecs {
		spec := spec
		tools = append(tools, directTool{
			def: llm.ToolDef{
				Name:        spec.name,
				Description: spec.description,
				Parameters: map[string]any{
					"type":       "object",
					"properties": spec.properties,
					"required":   spec.required,
				},
			},
			run: func(ctx context.Context, args map[string]any) (string, error) {
				return x.run(ctx, ownerID, projectID, spec, args)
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

// run — канонический Tool Request и ожидание результата (§5.2 шаги 2–9).
func (x *desktopLocalExec) run(
	ctx context.Context,
	ownerID, projectID string,
	spec localExecToolSpec,
	args map[string]any,
) (string, error) {
	node, err := x.pickNode(ctx, ownerID)
	if err != nil {
		return "", err
	}
	hash, err := desktopExecComputeHash(spec.toolID, localExecToolVersion, args, nil)
	if err != nil {
		return "", fmt.Errorf("arguments are not canonicalizable: %w", err)
	}
	now := time.Now().UTC()
	timeout := int64(600)
	payload := desktopToolRequestPayload{
		desktopToolRequest: desktopToolRequest{
			RequestID:          desktopExecID("req-"),
			AgentID:            "conversation",
			NodeID:             node.ID,
			ToolID:             spec.toolID,
			ToolVersion:        localExecToolVersion,
			Arguments:          args,
			RequestedResources: []string{},
			ExpectedEffects:    []string{},
			TimeoutSeconds:     &timeout,
			PayloadHash:        hash,
			CreatedAt:          now,
		},
		OperationID: desktopExecID("op-"),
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
		// невозможно — id уникален).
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
