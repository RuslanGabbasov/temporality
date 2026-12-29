package agent

// Локальные инструменты пользователя (§5 плана UX): агент вызывает
// инструменты, которые исполняются на локальном узле машины пользователя, а
// не в серверной песочнице. Ядро владеет только моделью вызова и схемами
// инструментов; канонический Tool Request, политика, Supervision и Result
// Inspection живут в gateway/на узле (LocalExecutor реализуется в
// cmd/agent-kernel) — обходного пути мимо механизма разрешений нет (§5.3).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/temporality-project/temporality/kernel/llm"
)

// LocalToolCall — вызов локального инструмента из хода агента.
type LocalToolCall struct {
	// ToolName — имя инструмента в тире (local_shell; legacy-имена
	// local_docker/local_compose/local_http/local_files — для старых вызовов).
	ToolName  string
	Arguments map[string]any
	// OwnerID — владелец локального узла: актор диалога или стартер рана.
	OwnerID string
	// Project, TaskID, AgentID, OperationID — корреляция запроса исполнения.
	Project     string
	TaskID      string
	AgentID     string
	OperationID string
	// RunID — ран-владелец вызова: события инструмента привязываются к
	// трейсу рана (иначе вызовы local_* невидимы в трейсах).
	RunID string
	// NodeID — явный узел исполнения, когда вызов адресован конкретной машине
	// (execution.* с target_id = ws-<node>). Пусто — «своя машина» владельца:
	// мост выбирает самый свежий узел. Явный узел не подменяется другим
	// (docs/universal-workstation-model.md §6.3–§6.4: скрытого failover нет).
	NodeID string
}

// LocalExecutor — мост к локальному исполнению пользователя. Результат —
// текст ответа инструмента; ошибки возвращаются как есть (вызывающий слой
// показывает их модели, которая адаптируется).
type LocalExecutor interface {
	RunLocalTool(ctx context.Context, call LocalToolCall) (string, error)
}

// ExecutorUnavailableError — среда исполнения временно недоступна
// (docs/universal-workstation-model.md §7.3): heartbeat узла протух, машина
// отключена или приложение не забирает запрос. Это НЕ отказ полномочий и НЕ
// результат выполнения: операция не исполнялась — либо (если соединение
// оборвалось уже в ходе работы) её исход неизвестен. Агент получает
// машинно-читаемый код и решает сам, продолжать ли работу другими
// инструментами (§7.5).
//
// Формулировки не пересекаются с IsExecutionDenial: повтор после
// восстановления соединения возможен, ход не завершается NonRetryable.
type ExecutorUnavailableError struct {
	// ExecutorID — идентификатор недоступной среды (узел исполнения).
	ExecutorID string
	// TargetID — цель реестра (ws-<node>), если известна.
	TargetID string
	// Name — понятное имя машины, если известно.
	Name string
	// Retryable — временная недоступность: повтор после восстановления
	// соединения безопасен (операция точно не исполнялась). False — исход
	// неизвестен (§16.3): повторять автоматически нельзя.
	Retryable bool
	// Message — описание для агента.
	Message string
}

func (e *ExecutorUnavailableError) Error() string { return e.Message }

// ExecutorUnavailableCode — машинно-читаемый код состояния инструмента (§7.3).
const ExecutorUnavailableCode = "executor_unavailable"

// Result — структурированный результат инструмента для агента (§7.3): тот же
// тип результата, что и у прочих инструментов, с явными полями состояния
// среды. Отдельного wire-протокола нет.
func (e *ExecutorUnavailableError) Result() string {
	name := e.Name
	if name == "" {
		name = e.ExecutorID
	}
	payload := map[string]any{
		"status":       "error",
		"code":         ExecutorUnavailableCode,
		"executor_id":  e.ExecutorID,
		"retryable":    e.Retryable,
		"message":      e.Message,
		"workstation":  name,
		"server_tools": "available",
		"state":        "preserved",
	}
	if e.TargetID != "" {
		payload["target_id"] = e.TargetID
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Sprintf("{\"status\":\"error\",\"code\":%q,\"message\":%q}", ExecutorUnavailableCode, e.Message)
	}
	return string(raw)
}

// AsExecutorUnavailable — достаёт ошибку недоступности среды из цепочки.
func AsExecutorUnavailable(err error) (*ExecutorUnavailableError, bool) {
	var unavail *ExecutorUnavailableError
	if errors.As(err, &unavail) && unavail != nil {
		return unavail, true
	}
	return nil, false
}

// NewExecutorUnavailable — ошибка недоступности с описанием по фактическому
// состоянию (§7.4): среда названа, серверные инструменты остаются доступными,
// история и состояние задачи сохранены.
func NewExecutorUnavailable(executorID, targetID, name string, retryable bool) *ExecutorUnavailableError {
	subject := name
	if subject == "" {
		subject = executorID
	}
	var message string
	if retryable {
		message = fmt.Sprintf(
			"workstation %q is currently unavailable: tools on this workstation are temporarily not working. "+
				"Server tools remain available; the history and state of the current task are preserved. "+
				"You can continue with the available tools or ask the user to restore the connection (§7.4).", subject)
	} else {
		message = fmt.Sprintf(
			"workstation %q became unavailable while the operation was running: the outcome is UNKNOWN — "+
				"the command may or may not have completed. Do not repeat it automatically: check the result on the "+
				"machine once it is back before repeating (§16.3). Server tools remain available; history and state "+
				"are preserved.", subject)
	}
	return &ExecutorUnavailableError{
		ExecutorID: executorID, TargetID: targetID, Name: name, Retryable: retryable, Message: message,
	}
}

// localExecToolIDs — агентское имя → канонический tool_id контрактов
// исполнителей desktop/crates/localruntime (параллельный протокол не создаётся).
// Модель-видимый набор (§12) — только local_shell, но маппинг сохраняет
// legacy-имена: старые вызовы и раны резолвятся в канонические исполнители.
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

// localExecToolDefs — модель-видимый набор локальных инструментов (§12):
// единственный инструмент — local_shell, через команды доступны файлы, git,
// docker, compose, локальные сервисы и проекты пользователя. Отдельные
// local_docker/local_compose/local_http/local_files модели не предлагаются:
// их возможности входят в shell, а защитные проверки (allowlist контейнеров и
// compose-проектов, разрешённые каталоги) живут в политике shell на узле.
// Схема аргументов повторяет контракт исполнителя shell
// desktop/crates/localruntime/src/executor.
var localExecToolDefs = []llm.ToolDef{
	{
		Name: "local_shell",
		Description: "Run a shell command on the USER'S LOCAL MACHINE through the local execution node " +
			"(not the server sandbox). This is the ONLY shell tool for the user's own machine: local files, " +
			"installed tools, git, docker, docker compose, local services and the user's projects — all via commands. " +
			"Use it instead of execution.exec for ws-… targets — never call both for the same command, the command " +
			"would run twice. execution.* is only for EXTERNAL machines (servers, VMs, containers), where you need " +
			"target_id and a mandate from execution.mandate.request. If a command is already running, poll it with " +
			"execution.status rather than repeating it. " +
			"Set `cwd` to the project directory you work in; it must be inside the allowed roots. " +
			"The result returns to this conversation; important or dangerous commands may require the " +
			"user's approval first.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{"type": "string", "description": "Shell command line to execute"},
				"cwd": map[string]any{
					"type":        "string",
					"description": "Working directory for the command; must be inside the allowed roots. Omit to use the node's default directory",
				},
				"stdin": map[string]any{"type": "string", "description": "Optional text fed to the command's stdin"},
				"env": map[string]any{
					"type":        "object",
					"description": "Optional environment variables for the command",
				},
			},
			"required": []string{"command"},
		},
	},
}

// LocalExecToolDefs — модель-видимый набор локальных инструментов.
func LocalExecToolDefs() []llm.ToolDef {
	return append([]llm.ToolDef(nil), localExecToolDefs...)
}
