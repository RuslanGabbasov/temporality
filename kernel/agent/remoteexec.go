package agent

// Unified Execution Environment (docs/unified-execution-enviroment.md §5):
// мост к внешним Execution Target (сервер, VM, контейнер, машина пользователя).
// Ядро владеет только моделью вызова (как у LocalExecutor): маршрутизация по
// типу среды, адаптеры (§4), Mandate-контур (§8) и Session Manager (§14.3)
// живут в gateway (cmd/agent-kernel) — обходного пути мимо контура полномочий
// нет (§20.10). Встроенная среда текущего Run (та же, что sandbox) остаётся
// за sandbox-инструментами: вызов без target_id означает именно её, а не
// «текущую машину» (§20.9 — скрытого глобального выбора среды нет).

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// RemoteToolCall — вызов единого инструмента исполнения (§5.2) из хода агента.
// TargetID/WorkspaceID дублируют аргументы вызова: активность заполняет их из
// аргументов формы (§5.3), чтобы контур событий видел явную привязку к среде.
type RemoteToolCall struct {
	ToolName  string
	Arguments map[string]any
	UserID    string
	RunID     string
	AgentID   string
	// TargetID — явная среда исполнения; пусто — встроенная среда текущего Run.
	TargetID string
	// WorkspaceID — явная рабочая область внутри среды.
	WorkspaceID string
	// OperationID — корреляция операции (события/идемпотентность).
	OperationID string
	// Project — пространство живого вывода (реестр консоли §8.4): чанки
	// долгих операций адресуются парой (project, operation_id).
	Project string
}

// RemoteExecutor — мост к внешним Execution Target. Результат — текст ответа
// инструмента; ошибки возвращаются как есть (вызывающий слой показывает их
// модели, которая адаптируется). Секреты подключения в результат и ошибки не
// попадают никогда (§9.1).
type RemoteExecutor interface {
	RunRemoteTool(ctx context.Context, call RemoteToolCall) (string, error)
}

// RunExecutionTool — единый вызов инструмента исполнения (§5.2): проверка
// имени и формы аргументов (§5.3) до диспетчеризации. target_id/workspace_id
// из аргументов пополняют вызов — контур событий и Mandate-проверки видят явную
// привязку, а не «подразумеваемую» среду (§20.9).
func RunExecutionTool(ctx context.Context, exec RemoteExecutor, call RemoteToolCall) (string, error) {
	if exec == nil {
		return "", errors.New("execution tools are not configured for this kernel")
	}
	if !IsExecutionTool(call.ToolName) {
		return "", fmt.Errorf("unknown execution tool %q", call.ToolName)
	}
	form, err := ParseExecutionToolCall(call.ToolName, call.Arguments)
	if err != nil {
		return "", err
	}
	if call.TargetID == "" {
		call.TargetID = form.TargetID
	}
	if call.WorkspaceID == "" {
		call.WorkspaceID = form.WorkspaceID
	}
	return exec.RunRemoteTool(ctx, call)
}

// IsExecutionDenial — окончательный отказ контура полномочий (§8.2): повтор
// без нового мандата не поможет, поэтому такой исход завершает ход
// NonRetryable, а не текстом для модели. Прочие ошибки (форма аргументов,
// транспорт, конфигурация) возвращаются текстом — модель адаптируется.
// Классификация по формулировке отказа: контур полномочий живёт в gateway и
// возвращает текстовые ошибки (единый контур §8.2).
func IsExecutionDenial(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "denied by mandate") ||
		strings.Contains(msg, "policy denied") ||
		strings.Contains(msg, "target_handle belongs to")
}
