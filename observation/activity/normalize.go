package activity

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/temporality-project/temporality/observation"
)

// eventSource — источник события по §2.1 (Harness/LLM Adapter/Tool Runtime/
// Sandbox/Orchestrator/Validator/HITL/Supervisor). Словарь открытый: события
// неизвестных типов несут источник своего журнала.
func eventSource(eventType, journalSource string) string {
	switch {
	case strings.HasPrefix(eventType, "tool."):
		return "tool_runtime"
	case strings.HasPrefix(eventType, "process.") ||
		strings.HasPrefix(eventType, "resource.") ||
		strings.HasPrefix(eventType, "network."):
		return "sandbox"
	case strings.HasPrefix(eventType, "human.") || strings.HasPrefix(eventType, "approval.") ||
		strings.HasPrefix(eventType, "hitl."):
		return "hitl"
	case strings.HasPrefix(eventType, "plan.") ||
		strings.HasPrefix(eventType, "node.") ||
		strings.HasPrefix(eventType, "edge."):
		return "orchestrator"
	case strings.HasPrefix(eventType, "model."):
		return "llm_adapter"
	case strings.HasPrefix(eventType, "health.") ||
		strings.HasPrefix(eventType, "knowledge.") ||
		strings.HasPrefix(eventType, "hint."):
		return "supervisor"
	case strings.HasPrefix(eventType, "run.") || strings.HasPrefix(eventType, "turn.") ||
		strings.HasPrefix(eventType, "agent.") || strings.HasPrefix(eventType, "activity."):
		return "harness"
	}
	if journalSource == "" {
		return "harness"
	}
	return journalSource
}

// typeAliases — переименования словаря журнала в словарь протокола (§3.2):
// остальные типы проходят как есть (словарь открытый, §3.2).
var typeAliases = map[string]string{
	"plan.task.started":   PlanStepStarted,
	"plan.task.completed": PlanStepCompleted,
	"plan.task.failed":    PlanStepFailed,
	"plan.task.skipped":   PlanStepSkipped,
	"human.requested":     HumanInputRequired,
	"human.answered":      HumanInputReceived,
	"approval.requested":  HumanApprovalRequired,
	"approval.granted":    HumanApproved,
	"approval.rejected":   HumanRejected,
}

// internalNoise — служебный шум эксплуатации: в пользовательской ленте
// скрыт (та же граница, что у свёртки трассы в клиентах).
var internalNoise = map[string]bool{
	"storage.snapshot":     true,
	"notification.sent":    true,
	"memory.read":          true,
	"memory.read.failed":   true,
	"operation.reconciled": true,
}

// Normalize приводит событие журнала наблюдений (temporality.event/1) к
// Unified Activity Protocol (§3): назначает sequence, источник, уровень
// видимости и извлекает семантические поля activity/targets из data (§3.3–3.4).
// Неизвестные типы проходят как есть — словарь событий расширяем (§3.2).
//
// Видимость (§14): сервер не доверяет заявлению источника (data.visibility) —
// заявленный уровень только ужимает видимость, служебный шум остаётся
// internal независимо от заявления, устаревший debug нормализуется в internal.
func Normalize(ev observation.Event, sequence int) Event {
	typeName := ev.Type
	if alias, ok := typeAliases[typeName]; ok {
		typeName = alias
	}
	declared, _ := ev.Data["visibility"].(string)
	visibility := NormalizeVisibility(Visibility(declared))
	if internalNoise[ev.Type] {
		visibility = tighterVisibility(visibility, VisibilityInternal)
	}
	event := Event{
		EventID:       ev.EventID,
		RunID:         ev.Context.Run,
		Sequence:      sequence,
		ParentEventID: ev.Context.ParentEventID,
		Timestamp:     ev.OccurredAt,
		Type:          typeName,
		Source:        eventSource(typeName, ev.Source.Integration),
		AgentID:       agentIDOf(ev),
		TaskID:        ev.Context.Task,
		Visibility:    visibility,
	}
	if len(ev.Data) > 0 {
		if raw, err := json.Marshal(ev.Data); err == nil {
			event.Data = raw
		}
	}
	if meta, err := json.Marshal(map[string]any{
		"journal_source": ev.Source,
		"received_at":    ev.ReceivedAt,
		"journal_type":   ev.Type,
	}); err == nil {
		event.Metadata = meta
	}
	event.Activity = activityFromData(typeName, ev.Data)
	event.Targets = targetsFromData(typeName, ev.Data)
	return event
}

// NormalizeAll нормализует события журнала, назначая sequence по порядку
// следования (устойчивый порядок журнала внутри run — §4.1).
func NormalizeAll(events []observation.Event) []Event {
	return NormalizeAllFrom(events, 0)
}

// NormalizeAllFrom — то же с базой нумерации: страница событий продолжает
// сквозной sequence (клиент передаёт последнюю известную позицию — §12.1).
func NormalizeAllFrom(events []observation.Event, start int) []Event {
	out := make([]Event, 0, len(events))
	for i, ev := range events {
		out = append(out, Normalize(ev, start+i+1))
	}
	return out
}

func agentIDOf(ev observation.Event) string {
	if id := strings.TrimSpace(ev.Context.Actor.ID); id != "" && ev.Context.Actor.Type == "agent" {
		return id
	}
	if id, _ := ev.Data["agent_id"].(string); id != "" {
		return id
	}
	return ""
}

// activitySource — источник описания (§5.2 «Приоритет источников»): явное
// поле аннотации главнее вывода по типу события; заявления модели помечаются
// как model и проигрывают фактам runtime при конфликте.
func activitySource(eventType, declared string) string {
	if declared != "" {
		return declared
	}
	switch {
	case strings.HasPrefix(eventType, "model."):
		return SourceModel
	case strings.HasPrefix(eventType, "run."), strings.HasPrefix(eventType, "turn."),
		strings.HasPrefix(eventType, "agent."), strings.HasPrefix(eventType, "activity."):
		return SourceHarness
	case strings.HasPrefix(eventType, "health."):
		return SourceValidator
	default:
		return SourceRuntime
	}
}

// activityFromData извлекает семантическую структуру activity (§3.3):
// события, несущие её явно (слой семантической аннотации), получают
// типизированное поле; остальные остаются без activity. Категория
// унифицируется (§5.1), источник назначается по §5.2.
func activityFromData(eventType string, data map[string]any) *Activity {
	raw, ok := data["activity"]
	if !ok {
		return nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var activity Activity
	if err := json.Unmarshal(encoded, &activity); err != nil {
		return nil
	}
	activity.Source = activitySource(eventType, activity.Source)
	activity.Category = UnifyCategory(activity.Category)
	if activity.Category == "" {
		activity.Category = SemanticCategory(eventType)
	}
	return &activity
}

// targetsFromData извлекает целевые объекты события (§3.4). Инструментальные
// события несут один сводный объект — сам инструмент (operation=execute):
// детальные цели добавляют источники, которым они известны. Факты среды
// (file/process/git/network — docs/uee-execution-control-fixes.md §6) получают
// ресурс даже без явных targets: файлы, процессы и хосты попадают в Focus Map.
func targetsFromData(eventType string, data map[string]any) []Target {
	if raw, ok := data["targets"]; ok {
		if encoded, err := json.Marshal(raw); err == nil {
			var targets []Target
			if err := json.Unmarshal(encoded, &targets); err == nil && len(targets) > 0 {
				return targets
			}
		}
	}
	if targets := factTargetsFromData(eventType, data); len(targets) > 0 {
		return targets
	}
	switch eventType {
	case ToolStarted, ToolCompleted, ToolFailed:
		tool, _ := data["tool"].(string)
		if tool == "" {
			return nil
		}
		status := StatusRunning
		if eventType == ToolCompleted {
			status = StatusCompleted
		} else if eventType == ToolFailed {
			status = StatusFailed
		}
		return []Target{{Type: TargetCustom, ID: tool, Operation: OpExecute, Status: status}}
	}
	return nil
}

// factTargetsFromData — ресурсы фактов среды (§6.2–§6.5) без явных targets:
// события, записанные прежними продюсерами (например file.changed журнала
// хранения), тоже попадают в Focus Map.
func factTargetsFromData(eventType string, data map[string]any) []Target {
	family := familyOf(eventType)
	switch family {
	case "file":
		path := factDataString(data, "path")
		if path == "" {
			return nil
		}
		kind := TargetFile
		if eventType == "file.read" && strings.HasSuffix(path, "/") {
			kind = TargetDirectory
		}
		return []Target{{Type: kind, ID: path, Operation: fileOperation(eventType), Status: factStatus(eventType)}}
	case "process":
		id := factDataString(data, "executable")
		if pid, ok := factDataInt(data, "pid"); ok && pid > 0 {
			id = "pid:" + strconv.Itoa(pid)
		}
		if id == "" {
			id = factDataString(data, "operation_id")
		}
		if id == "" {
			return nil
		}
		return []Target{{Type: TargetProcess, ID: id, Operation: OpExecute, Status: factStatus(eventType)}}
	case "git":
		id := factDataString(data, "repository")
		if id == "" {
			id = factDataString(data, "workspace_id")
		}
		if id == "" {
			return nil
		}
		return []Target{{Type: TargetRepository, ID: id, Operation: OpUpdate, Status: factStatus(eventType)}}
	case "network":
		host := factDataString(data, "host")
		if host == "" {
			host = factDataString(data, "remote_addr")
		}
		if host == "" {
			return nil
		}
		if port, ok := factDataInt(data, "port"); ok && port > 0 {
			host += ":" + strconv.Itoa(port)
		}
		return []Target{{Type: TargetService, ID: host, Operation: OpRead, Status: factStatus(eventType)}}
	default:
		return nil
	}
}

// familyOf — семейство типа события («file.read» → «file»).
func familyOf(eventType string) string {
	family, _, ok := strings.Cut(eventType, ".")
	if !ok {
		return ""
	}
	return family
}

func factDataString(data map[string]any, key string) string {
	value, _ := data[key].(string)
	return strings.TrimSpace(value)
}

func factDataInt(data map[string]any, key string) (int, bool) {
	switch value := data[key].(type) {
	case float64:
		return int(value), true
	case int:
		return value, true
	case int64:
		return int(value), true
	}
	return 0, false
}

// fileOperation — операция над файлом по типу события (§3.4).
func fileOperation(eventType string) string {
	switch eventType {
	case "file.read":
		return OpRead
	case "file.created", "file.changed":
		return OpCreate
	case "file.deleted":
		return OpDelete
	default:
		return OpUpdate
	}
}

// factStatus — статус объекта по факту среды: завершённые факты дают
// completed/failed, остальные — без статуса (ничего не выдумывается).
func factStatus(eventType string) string {
	switch eventType {
	case "process.started":
		return StatusRunning
	case "process.exited", "file.read", "file.created", "file.changed", "file.modified",
		"file.deleted", "file.renamed", "git.status", "git.diff", "git.commit_created",
		"network.connection_observed", "network.forward_created":
		return StatusCompleted
	case "process.failed", "process.timeout", "process.terminated", "process.unknown",
		"file.access_denied", "git.conflict", "git.operation_failed",
		"network.denied", "network.failed":
		return StatusFailed
	default:
		return StatusRunning
	}
}
