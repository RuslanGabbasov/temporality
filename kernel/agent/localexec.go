package agent

// Локальные инструменты пользователя (§5 плана UX): агент вызывает
// инструменты, которые исполняются на локальном узле машины пользователя, а
// не в серверной песочнице. Ядро владеет только моделью вызова и схемами
// инструментов; канонический Tool Request, политика, Supervision и Result
// Inspection живут в gateway/на узле (LocalExecutor реализуется в
// cmd/agent-kernel) — обходного пути мимо механизма разрешений нет (§5.3).

import (
	"context"

	"github.com/temporality-project/temporality/kernel/llm"
)

// LocalToolCall — вызов локального инструмента из хода агента.
type LocalToolCall struct {
	// ToolName — имя инструмента в тире (local_shell, local_docker, ...).
	ToolName  string
	Arguments map[string]any
	// OwnerID — владелец локального узла: актор диалога или стартер рана.
	OwnerID string
	// Project, TaskID, AgentID, OperationID — корреляция запроса исполнения.
	Project     string
	TaskID      string
	AgentID     string
	OperationID string
}

// LocalExecutor — мост к локальному исполнению пользователя. Результат —
// текст ответа инструмента; ошибки возвращаются как есть (вызывающий слой
// показывает их модели, которая адаптируется).
type LocalExecutor interface {
	RunLocalTool(ctx context.Context, call LocalToolCall) (string, error)
}

// localExecToolIDs — агентское имя → канонический tool_id контрактов
// исполнителей desktop/crates/localruntime (параллельный протокол не создаётся).
var localExecToolIDs = map[string]string{
	"local_shell":   "shell",
	"local_docker":  "docker",
	"local_compose": "docker_compose",
	"local_http":    "http",
	"local_files":   "files",
}

// LocalExecToolID — канонический tool_id исполнителя по имени инструмента.
func LocalExecToolID(name string) string { return localExecToolIDs[name] }

// IsLocalExecTool — относится ли имя к семейству локального исполнения.
func IsLocalExecTool(name string) bool {
	_, ok := localExecToolIDs[name]
	return ok
}

// localExecToolDefs — схемы аргументов повторяют контракты исполнителей
// desktop/crates/localruntime/src/executor.
var localExecToolDefs = []llm.ToolDef{
	{
		Name: "local_shell",
		Description: "Run a shell command on the USER'S LOCAL MACHINE through the local execution node " +
			"(not the server sandbox). Use for work that must touch the user's own environment: local files, " +
			"installed tools, dev servers. The result returns to this conversation; dangerous commands may " +
			"require the user's approval first.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{"type": "string", "description": "Shell command line to execute"},
				"stdin":   map[string]any{"type": "string", "description": "Optional text fed to the command's stdin"},
				"env": map[string]any{
					"type":        "object",
					"description": "Optional environment variables for the command",
				},
			},
			"required": []string{"command"},
		},
	},
	{
		Name: "local_docker",
		Description: "Run a docker command on the user's local machine (containers, images). " +
			"Returns the command output to this conversation.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"container": map[string]any{"type": "string", "description": "Container name or id, when the action targets one"},
				"command":   map[string]any{"type": "string", "description": "Docker command to execute"},
			},
			"required": []string{"command"},
		},
	},
	{
		Name: "local_compose",
		Description: "Run a docker compose action on the user's local machine (up, down, ps, logs...). " +
			"Returns the command output to this conversation.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action":  map[string]any{"type": "string", "description": "Compose action: up, down, ps, logs, restart..."},
				"service": map[string]any{"type": "string", "description": "Optional service name the action applies to"},
				"command": map[string]any{"type": "string", "description": "Optional extra command line for the action"},
			},
			"required": []string{"action"},
		},
	},
	{
		Name: "local_http",
		Description: "Make an HTTP request from the user's local machine (local services, intranet). " +
			"Returns status and body to this conversation.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"method":  map[string]any{"type": "string", "description": "HTTP method: GET, POST, PUT, PATCH, DELETE"},
				"url":     map[string]any{"type": "string", "description": "Request URL"},
				"headers": map[string]any{"type": "object", "description": "Optional request headers"},
				"body":    map[string]any{"type": "string", "description": "Optional request body"},
			},
			"required": []string{"url"},
		},
	},
	{
		Name: "local_files",
		Description: "Read, write, append, list or delete files on the user's local machine. " +
			"Returns the file content or listing to this conversation.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action":  map[string]any{"type": "string", "description": "One of: read, write, append, list, delete"},
				"path":    map[string]any{"type": "string", "description": "Absolute path in the user's file system"},
				"content": map[string]any{"type": "string", "description": "Content for write/append actions"},
			},
			"required": []string{"action", "path"},
		},
	},
}

// LocalExecToolDefs — модель-видимый набор локальных инструментов.
func LocalExecToolDefs() []llm.ToolDef {
	return append([]llm.ToolDef(nil), localExecToolDefs...)
}
