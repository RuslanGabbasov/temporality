package agent

// Unified Execution Environment (docs/unified-execution-enviroment.md §8):
// единый контур полномочий для операций, затрагивающих Execution Target.
// Ядро получает поверхность авторизации (инверсия зависимости, как у
// LocalExecutor): конкретная проверка Mandate живёт в gateway, но вызывается
// ДО любого исполнения — обходных путей нет (§20.10).

import "context"

// ExecutionOp — контекст операции, затрагивающей Execution Target.
type ExecutionOp struct {
	// Actor — владелец операции (актор хода): мандаты выдаются ему.
	Actor       string
	RunID       string
	AgentID     string
	TargetID    string
	WorkspaceID string
	// Operation — единое имя операции (shell.exec, files.read, ...; §5.2).
	Operation string
	// Path — рабочий путь операции для ограничений путей (§6.2).
	Path string
}

// ExecutionAuthorizer — единый контур полномочий (§14.4): проверка Mandate
// до выполнения операции. Ошибка — отказ (fail-closed, §8.2); возвращаемый
// id — мандат, авторизовавший операцию (связь с событиями, §12.3).
type ExecutionAuthorizer interface {
	AuthorizeExecution(ctx context.Context, op ExecutionOp) (string, error)
}

// executionToolOperation — имя единой операции для тира инструментов (§5.5
// совместимость). ok=false — инструмент не относится к исполнению среды
// (эхо, знания) либо авторизуется другим звеном (local_* — мост gateway).
func executionToolOperation(name string) (string, bool) {
	switch name {
	case "run_command":
		return "shell.exec", true
	case "write_file", "edit_file":
		return "files.write", true
	case "read_file":
		return "files.read", true
	case "list_files":
		return "files.list", true
	default:
		return "", false
	}
}
