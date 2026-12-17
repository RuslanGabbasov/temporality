package main

// Единый реестр канонических операций исполнения (docs/uee-execution-control-
// fixes.md §2.3). Классификация — по фактическому воздействию, а не по имени
// legacy-инструмента: docker/compose не «shell», неизвестное действие — отказ,
// а не автоматически разрешённая операция. Имена операций совпадают со
// словарём execution.* инструментов (kernel/agent/executiontools.go) и
// allowed_operations мандатов; семейства дают укрупнённую гранулярность
// (shell.* и т.д.) для мандатов, алертов, аудита и аналитики.
//
// Legacy-инструменты переводятся в канон явными адаптерами ниже; обратная
// совместимость — через них, а не через «всё подряд = shell.exec».

import "errors"

// execOpFamily — семейство канонической операции (§2.3 «минимальные семейства»).
type execOpFamily string

const (
	execFamilyShell     execOpFamily = "shell"
	execFamilyFiles     execOpFamily = "files"
	execFamilyProcess   execOpFamily = "process"
	execFamilyGit       execOpFamily = "git"
	execFamilyNetwork   execOpFamily = "network"
	execFamilyContainer execOpFamily = "container"
	execFamilyArtifact  execOpFamily = "artifact"
	execFamilySession   execOpFamily = "session"
)

// execOpCatalog — канонические операции с семействами. Всё, что вне
// каталога, не является операцией исполнения и не получает полномочий.
var execOpCatalog = map[string]execOpFamily{
	"shell.exec":        execFamilyShell,
	"shell.exec.pty":    execFamilyShell,
	"files.read":        execFamilyFiles,
	"files.write":       execFamilyFiles,
	"files.list":        execFamilyFiles,
	"files.delete":      execFamilyFiles,
	"files.rename":      execFamilyFiles,
	"process.terminate": execFamilyProcess,
	"process.inspect":   execFamilyProcess,
	"git.read":          execFamilyGit,
	"git.write":         execFamilyGit,
	"network.request":   execFamilyNetwork,
	"ports.forward":     execFamilyNetwork,
	"container.run":     execFamilyContainer,
	"container.compose": execFamilyContainer,
	"artifact.transfer": execFamilyArtifact,
	"session.open":      execFamilySession,
	"session.close":     execFamilySession,
}

// execOpFamilyOf — семейство канонической операции; ok=false — операция не
// из каталога (неизвестное действие не должно получать полномочий).
func execOpFamilyOf(operation string) (execOpFamily, bool) {
	family, ok := execOpCatalog[operation]
	return family, ok
}

// execOpForTool классифицирует вызов legacy-инструмента по фактическому
// воздействию. ok=false — неизвестный инструмент или неизвестное действие:
// классификация невозможна, авторизация обязана отказать (§2.3 п.3), а не
// молча присвоить разрешённую операцию (как было: files.* default → files.write).
func execOpForTool(toolID string, arguments map[string]any) (string, bool) {
	action, _ := arguments["action"].(string)
	switch toolID {
	// Файлы: действие определяет операцию; неизвестное действие — отказ.
	case "files", "local_files", "edit":
		switch action {
		case "read", "cat", "preview":
			return "files.read", true
		case "write", "create", "edit", "patch", "str_replace", "insert", "upsert":
			return "files.write", true
		case "list", "glob", "grep", "search", "find":
			return "files.list", true
		case "delete", "remove", "rm":
			return "files.delete", true
		case "rename", "move", "mv":
			return "files.rename", true
		}
		// edit без действия — исторически запись; явный адаптер (§2.3 п.4).
		if toolID == "edit" && action == "" {
			return "files.write", true
		}
		return "", false
	// Исполнение команд.
	case "shell", "local_shell", "run_command", "bash", "terminal":
		return "shell.exec", true
	// Контейнеры — отдельное семейство, не shell (§2.3 «Docker Compose не
	// должен обходить ограничения контейнерных операций»).
	case "docker":
		return "container.run", true
	case "docker_compose", "compose":
		return "container.compose", true
	// Сеть.
	case "http", "local_http", "web_fetch", "fetch", "websearch", "web_search":
		return "network.request", true
	// Процессы.
	case "kill_operation", "kill", "process", "ps":
		return "process.terminate", true
	// Артефакты.
	case "transfer_artifact", "artifact", "artifacts":
		return "artifact.transfer", true
	// Сессии исполнения.
	case "sessions", "session":
		switch action {
		case "open", "create":
			return "session.open", true
		case "close", "terminate", "end":
			return "session.close", true
		}
		return "", false
	}
	// Уже канонические имена (execution.* поверхность передаёт их напрямую).
	if _, ok := execOpCatalog[toolID]; ok {
		return toolID, true
	}
	return "", false
}

// execOpUnclassified — операция от неизвестного действия: именуется явно,
// авторизацию не проходит (вместо прежнего молчаливого files.write).
const execOpUnclassified = "unclassified"

// errExecOpUnclassified — классификация невозможна: операция не получает
// полномочий (§2.3 п.3 «отказ, а не автоматически преобразовываться»).
var errExecOpUnclassified = errors.New("unclassified tool action: unknown operation kind is denied")

// executionOperationForTool — имя операции для событий, аудита и анализа.
// Неизвестное действие получает явное имя «unclassified» (не разрешённая
// операция); авторизация отдельно отклоняет его через execOpForTool.
func executionOperationForTool(toolID string, arguments map[string]any) string {
	if op, ok := execOpForTool(toolID, arguments); ok {
		return op
	}
	return execOpUnclassified
}

// execOpClassify — классификация для авторизации: неизвестное действие —
// ошибка (отказ), а не операция.
func execOpClassify(toolID string, arguments map[string]any) (string, error) {
	op, ok := execOpForTool(toolID, arguments)
	if !ok {
		return "", errExecOpUnclassified
	}
	return op, nil
}
