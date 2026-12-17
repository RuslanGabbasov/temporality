package execstream

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"strings"
	"time"
)

// Фактические события среды (docs/uee-execution-control-fixes.md §6): файлы
// (§6.2), процессы (§6.3), git (§6.4) и сеть (§6.5) — «средний слой»
// наблюдаемости, продюсируемый на фактических границах исполнения
// (SSH/SFTP, sandbox, мост Desktop Connector, egress-прокси).
//
// Единая форма события §6.1: event_id/event_type/timestamp + корреляция
// run/operation/target/workspace/mandate + source/source_component +
// evidence_refs + payload. Содержимое файлов и сетевых payload в события не
// попадает (§6.2, §6.5): максимум — метаданные и ссылка на diff/evidence.
//
// Источники §6.1 отображаются на существующие поля честно (§6.6):
//
//	source            → Observation.Method      Source.Component (пример)   Confidence
//	dispatcher        → dispatcher              execution_dispatcher         confirmed
//	adapter           → adapter                 ssh_adapter                   confirmed
//	desktop_connector → desktop_connector       desktop_connector             confirmed
//	runtime           → runtime                 agent_runtime                 confirmed
//	agent             → agent                   agent                         reported
//	model             → model                   model                         inferred
//	external          → external                <внешняя система>             reported
//
// confirmed — факт зафиксирован исполняющей стороной (Runtime/Adapter/
// Connector/Dispatcher); reported — заявлено агентом/внешней системой без
// независимого подтверждения; inferred — вывод (модель, разбор аргументов).
// Слой наблюдения обязателен: событие без него неотличимо от слуха (§2.5).
//
// Соответствие имён §6 словарю §4.4 (типы не дублируются):
//
//	§6.2 file.changed            → file.modified
//	§6.3 process.exited          → process.exited, process.failed, process.timeout
//	§6.4 git.diff/git.commit     → git.diff / git.commit_created
//	§6.4 git.branch.created/... → git.branch_created / git.branch_changed
//	§6.5 network.connected       → network.connection_observed
//	§6.5 network.tunnel.created  → network.forward_created (closed → forward_closed)
//
// Diff-store (§6.2): отдельного хранилища diff в этой стадии нет — события
// честно несут diff_ref (operation://<operation_id> или event://<event_id>) и
// diff_stored=false: просмотрщик показывает метаданные и «содержимое не
// сохранено», не выдумывая содержимое.

// Источники событий (§6.1).
const (
	SourceDispatcher       = "dispatcher"
	SourceAdapter          = "adapter"
	SourceDesktopConnector = "desktop_connector"
	SourceRuntime          = "runtime"
	SourceAgent            = "agent"
	SourceModel            = "model"
	SourceExternal         = "external"
)

// observationFor — слой наблюдения события по источнику §6.1 (§6.6): кто
// наблюдал и насколько подтверждено.
func observationFor(source string) Observation {
	switch source {
	case SourceDispatcher:
		return Observation{Method: MethodDispatcher, Confidence: ConfidenceConfirmed}
	case SourceAdapter:
		return Observation{Method: MethodAdapter, Confidence: ConfidenceConfirmed}
	case SourceDesktopConnector:
		return Observation{Method: MethodDesktopConnector, Confidence: ConfidenceConfirmed}
	case SourceRuntime:
		return Observation{Method: MethodRuntime, Confidence: ConfidenceConfirmed}
	case SourceAgent:
		return Observation{Method: MethodAgent, Confidence: ConfidenceReported}
	case SourceModel:
		return Observation{Method: MethodModel, Confidence: ConfidenceInferred}
	case SourceExternal:
		return Observation{Method: MethodExternal, Confidence: ConfidenceReported}
	default:
		// Неизвестный источник не назначается «подтверждённым» (§6.6).
		return Observation{Method: MethodAdapter, Confidence: ConfidenceReported}
	}
}

// SourceKindOf — источник события §6.1 по слою наблюдения (обратная проекция
// для UI provenance): неизвестный способ — «неизвестно» (§6.6).
func SourceKindOf(ev ExecutionEvent) string {
	switch ev.Observation.Method {
	case MethodDispatcher:
		return SourceDispatcher
	case MethodAdapter:
		return SourceAdapter
	case MethodDesktopConnector:
		return SourceDesktopConnector
	case MethodRuntime:
		return SourceRuntime
	case MethodAgent:
		return SourceAgent
	case MethodModel:
		return SourceModel
	case MethodExternal:
		return SourceExternal
	default:
		return "unknown"
	}
}

// FactContext — единая форма фактического события (§6.1): корреляция
// run/operation/target/workspace/mandate, источник и ссылки evidence.
// Заполняются все применимые идентификаторы; незаполненные остаются пустыми —
// наблюдение не додумывает корреляцию.
type FactContext struct {
	// OperationID — операция-владелец факта; совпадает с operation.* цепочкой.
	OperationID string
	// Operation — имя операции (shell.exec, files.write, ports.forward, ...).
	Operation string
	RunID     string
	TargetID  string
	// WorkspaceID — рабочая область/каталог среды, если известна.
	WorkspaceID string
	MandateID   string
	SessionID   string
	// Source — источник §6.1 (dispatcher|adapter|desktop_connector|runtime|
	// agent|model|external). Пусто → adapter/reported (честное умолчание).
	Source string
	// Confidence — явное уточнение достоверности (§6.6): заполняется, когда
	// наблюдатель подтверждает факт шире своей категории (прокси подтверждает
	// свои соединения); пусто — по таблице источников.
	Confidence string
	// Component — source_component: конкретный компонент (ssh_adapter,
	// desktop_connector, agent_runtime, egress_proxy, ...).
	Component string
	// Adapter — адаптер исполнения (ssh, desktop_connector, native).
	Adapter string
	Actor   Actor
	User    string
	// Evidence — ссылки на дополнительные материалы (§4.3, §6.2).
	Evidence []EvidenceRef
}

// FactContextOf — контекст факта из контекста операции (§3.6 → §6.1): та же
// корреляция run/operation/target/workspace/mandate/session и тот же актор.
func FactContextOf(op OperationContext, source, component string) FactContext {
	return FactContext{
		OperationID: op.OperationID,
		Operation:   op.Name,
		RunID:       op.RunID,
		TargetID:    op.TargetID,
		WorkspaceID: op.WorkspaceID,
		MandateID:   op.MandateID,
		SessionID:   op.SessionID,
		Source:      source,
		Component:   component,
		Adapter:     op.Adapter,
		Actor:       op.Actor,
		User:        op.User,
	}
}

// factEvent — сборка события факта: корреляция, источник, слой наблюдения,
// важность по типу и детерминированный event_id (дедупликация §4.7).
func factEvent(eventType string, at time.Time, ctx FactContext, entity string, payload map[string]any) ExecutionEvent {
	method := ctx.Source
	if method == "" {
		method = SourceAdapter
	}
	observationLayer := observationFor(method)
	switch ctx.Confidence {
	case ConfidenceConfirmed, ConfidenceReported, ConfidenceInferred:
		observationLayer.Confidence = ctx.Confidence
	}
	out := map[string]any{}
	for key, value := range payload {
		if value == nil {
			continue
		}
		out[key] = value
	}
	if ctx.Operation != "" {
		if _, exists := out["operation"]; !exists {
			out["operation"] = ctx.Operation
		}
	}
	if ctx.Component != "" {
		if _, exists := out["source_component"]; !exists {
			out["source_component"] = ctx.Component
		}
	}
	if ctx.User != "" {
		if _, exists := out["user_id"]; !exists {
			out["user_id"] = ctx.User
		}
	}
	if entity == "" {
		entity = ctx.OperationID
	}
	return ExecutionEvent{
		EventID:   EventID(eventType, entity, at),
		EventType: eventType,
		Timestamp: at.UTC(),
		Source: Source{
			Component: ctx.Component,
			Adapter:   ctx.Adapter,
		},
		Correlation: Correlation{
			RunID:       ctx.RunID,
			TargetID:    ctx.TargetID,
			WorkspaceID: ctx.WorkspaceID,
			MandateID:   ctx.MandateID,
			SessionID:   ctx.SessionID,
			OperationID: ctx.OperationID,
		},
		Actor:        ctx.Actor,
		Payload:      out,
		Severity:     defaultSeverity(eventType),
		EvidenceRefs: ctx.Evidence,
		Observation:  observationLayer,
	}
}

// ---------------------------------------------------------------------------
// File Events (§6.2)
// ---------------------------------------------------------------------------

// Изменения файла (§6.2).
const (
	ChangeCreated      = "created"
	ChangeModified     = "modified"
	ChangeDeleted      = "deleted"
	ChangeRenamed      = "renamed"
	ChangeRead         = "read"
	ChangeAccessDenied = "access_denied"
)

// FileFact — файловое событие (§6.2). Содержимое файла в событие не попадает:
// только путь, тип изменения, размеры, хеши (если доступны) и ссылка на
// diff/evidence. HashBefore/HashAfter — sha256 hex; незаполненные поля не
// выдумываются.
type FileFact struct {
	Path string
	// Kind — тип изменения: created|modified|deleted|renamed|read|access_denied.
	Kind string
	// Area — зона хранения (workspace/cache/scratch), если известна.
	Area       string
	Size       *int64
	SizeBefore *int64
	HashBefore string
	HashAfter  string
	// RenamedFrom — прежний путь (file.modified вида rename не используется:
	// переименование — отдельный тип file.renamed).
	RenamedFrom string
	// Reason — причина отказа (file.access_denied) или иное пояснение.
	Reason string
	// Status — итог операции (completed|failed|denied), если применимо.
	Status string
	// DiffRef — ссылка на diff (operation://…, event://…); DiffStored=false
	// честно означает «содержимое diff не сохранено» (§6.2, diff-store отсутствует).
	DiffRef    string
	DiffStored bool
	// Targets — дополнительные целевые объекты события (§3.4); обычно выводятся
	// автоматически из факта.
	Targets []map[string]any
}

// fileFactEvent — общий сборщик файловых событий: payload §6.2, ссылка на
// diff в evidence_refs и целевой объект для Focus Map.
func fileFactEvent(eventType string, at time.Time, ctx FactContext, fact FileFact) ExecutionEvent {
	payload := map[string]any{
		"path":   fact.Path,
		"change": fact.Kind,
	}
	if fact.Area != "" {
		payload["area"] = fact.Area
	}
	if fact.Size != nil {
		payload["size"] = *fact.Size
	}
	if fact.SizeBefore != nil {
		payload["size_before"] = *fact.SizeBefore
	}
	if fact.HashBefore != "" {
		payload["hash_before"] = fact.HashBefore
	}
	if fact.HashAfter != "" {
		payload["hash_after"] = fact.HashAfter
	}
	if fact.RenamedFrom != "" {
		payload["renamed_from"] = fact.RenamedFrom
	}
	if fact.Reason != "" {
		payload["reason"] = fact.Reason
	}
	if fact.Status != "" {
		payload["status"] = fact.Status
	}
	diffRef := fact.DiffRef
	if diffRef == "" && ctx.OperationID != "" {
		// §6.2: отдельного diff-store нет — ссылка указывает на операцию.
		diffRef = "operation://" + ctx.OperationID
	}
	if diffRef != "" {
		payload["diff_ref"] = diffRef
		payload["diff_stored"] = fact.DiffStored
	}
	targets := fact.Targets
	if len(targets) == 0 {
		kind := TargetFile
		if fact.Kind == ChangeRead && strings.HasSuffix(fact.Path, "/") {
			kind = TargetDirectory
		}
		targets = []map[string]any{{
			"type": kind, "id": fact.Path,
			"operation": fileTargetOperation(fact.Kind), "status": factStatus(fact.Status),
		}}
	}
	payload["targets"] = targets
	evidence := append([]EvidenceRef(nil), ctx.Evidence...)
	if diffRef != "" {
		evidence = append(evidence, EvidenceRef{Ref: diffRef, Type: "diff"})
	}
	return factEvent(eventType, at, ctx, fact.Path, payload).WithEvidence(evidence)
}

// WithEvidence — события с дополнительными ссылками (diff/evidence §6.2).
func (e ExecutionEvent) WithEvidence(refs []EvidenceRef) ExecutionEvent {
	e.EvidenceRefs = refs
	return e
}

func fileTargetOperation(kind string) string {
	switch kind {
	case ChangeCreated:
		return OpCreate
	case ChangeModified, ChangeRenamed:
		return OpUpdate
	case ChangeDeleted:
		return OpDelete
	default:
		return OpRead
	}
}

func factStatus(status string) string {
	switch status {
	case StatusCompleted, StatusRunning, StatusFailed, StatusCancelled:
		return status
	case "":
		return ""
	default:
		return StatusCompleted
	}
}

// Статусы фактов (совпадают со статусами activity §3.3).
const (
	StatusRunning   = "running"
	StatusCompleted = "completed"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

// Операции целевых объектов (activity §3.4).
const (
	OpCreate = "create"
	OpRead   = "read"
	OpUpdate = "update"
	OpDelete = "delete"
	OpSearch = "search"
)

// Типы целевых объектов (activity §3.4) — для Focus Map.
const (
	TargetFile       = "file"
	TargetDirectory  = "directory"
	TargetRepository = "repository"
	TargetProcess    = "process"
	TargetURL        = "url"
	TargetService    = "service"
)

// FileRead — файл прочитан (§6.2).
func FileRead(at time.Time, ctx FactContext, fact FileFact) ExecutionEvent {
	fact.Kind = ChangeRead
	return fileFactEvent(TypeFileRead, at, ctx, fact)
}

// FileCreated — файл создан (§6.2).
func FileCreated(at time.Time, ctx FactContext, fact FileFact) ExecutionEvent {
	fact.Kind = ChangeCreated
	return fileFactEvent(TypeFileCreated, at, ctx, fact)
}

// FileModified — файл изменён (§6.2 «file.changed» → словарь §4.4).
func FileModified(at time.Time, ctx FactContext, fact FileFact) ExecutionEvent {
	fact.Kind = ChangeModified
	return fileFactEvent(TypeFileModified, at, ctx, fact)
}

// FileDeleted — файл удалён (§6.2).
func FileDeleted(at time.Time, ctx FactContext, fact FileFact) ExecutionEvent {
	fact.Kind = ChangeDeleted
	return fileFactEvent(TypeFileDeleted, at, ctx, fact)
}

// FileRenamed — файл переименован (§6.2): прежний путь — RenamedFrom.
func FileRenamed(at time.Time, ctx FactContext, fact FileFact) ExecutionEvent {
	fact.Kind = ChangeRenamed
	return fileFactEvent(TypeFileRenamed, at, ctx, fact)
}

// FileAccessDenied — доступ к файлу отклонён (§6.2): решение политики, а не
// факт изменения. Reason обязателен по смыслу.
func FileAccessDenied(at time.Time, ctx FactContext, fact FileFact) ExecutionEvent {
	fact.Kind = ChangeAccessDenied
	return fileFactEvent(TypeFileAccessDenied, at, ctx, fact)
}

// ---------------------------------------------------------------------------
// Process Events (§6.3)
// ---------------------------------------------------------------------------

// Scope наблюдения процессов (§6.4): адаптер видит только процессы, запущенные
// через него — полное дерево ОС не заявляется никогда.
const (
	// ScopeExecuted — процесс запущен наблюдаемой операцией (exec/run_command).
	ScopeExecuted = "executed_via_operation"
	// ScopeObserved — процесс обнаружен дополнительным наблюдением.
	ScopeObserved = "observed"
)

// ProcessFact — событие процесса (§6.3). PID/PPID/владелец заполняются только
// когда доступны; Command/Args обязаны приходить уже маскированными
// (MaskCommand/MaskArgs) — хранение чувствительных значений запрещено.
type ProcessFact struct {
	PID  int
	PPID int
	// Executable — исполняемый файл (первый токен команды).
	Executable string
	// Command — строка команды после маскирования.
	Command string
	// Args — аргументы после маскирования (без executable).
	Args       []string
	WorkingDir string
	Owner      string
	ExitCode   *int
	Signal     string
	DurationMs int64
	// Scope — охват наблюдения (§6.4): ScopeExecuted по умолчанию.
	Scope string
	// Reason — причина завершения/отказа (terminated/timeout/failed).
	Reason string
	// Result — итог (completed|failed|cancelled), если применим.
	Result  string
	Targets []map[string]any
}

// processFactEvent — общий сборщик процессных событий: payload §6.3 и целевой
// объект для Focus Map.
func processFactEvent(eventType string, at time.Time, ctx FactContext, fact ProcessFact) ExecutionEvent {
	payload := map[string]any{}
	if fact.Executable != "" {
		payload["executable"] = fact.Executable
	}
	if fact.Command != "" {
		payload["command"] = fact.Command
	}
	if len(fact.Args) > 0 {
		payload["args"] = fact.Args
	}
	if fact.WorkingDir != "" {
		payload["working_directory"] = fact.WorkingDir
	}
	if fact.Owner != "" {
		payload["owner"] = fact.Owner
	}
	if fact.PID > 0 {
		payload["pid"] = fact.PID
	}
	if fact.PPID > 0 {
		payload["ppid"] = fact.PPID
	}
	if fact.ExitCode != nil {
		payload["exit_code"] = *fact.ExitCode
	}
	if fact.Signal != "" {
		payload["signal"] = fact.Signal
	}
	if fact.DurationMs > 0 {
		payload["duration_ms"] = fact.DurationMs
	}
	scope := fact.Scope
	if scope == "" {
		scope = ScopeExecuted
	}
	payload["observation_scope"] = scope
	if fact.Reason != "" {
		payload["reason"] = fact.Reason
	}
	if fact.Result != "" {
		payload["status"] = fact.Result
	}
	targets := fact.Targets
	if len(targets) == 0 {
		id := fact.Executable
		if fact.PID > 0 {
			id = "pid:" + itoa(fact.PID)
		} else if id == "" {
			id = ctx.OperationID
		}
		targets = []map[string]any{{
			"type": TargetProcess, "id": id,
			"operation": OpRead, "status": processTargetStatus(eventType),
		}}
	}
	payload["targets"] = targets
	return factEvent(eventType, at, ctx, fact.Executable, payload)
}

func processTargetStatus(eventType string) string {
	switch eventType {
	case TypeProcessStarted:
		return StatusRunning
	case TypeProcessExited:
		return StatusCompleted
	default:
		return StatusFailed
	}
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	var buf [20]byte
	i := len(buf)
	for value > 0 {
		i--
		buf[i] = byte('0' + value%10)
		value /= 10
	}
	if negative {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// ProcessStarted — процесс запущен (§6.3).
func ProcessStarted(at time.Time, ctx FactContext, fact ProcessFact) ExecutionEvent {
	return processFactEvent(TypeProcessStarted, at, ctx, fact)
}

// ProcessExited — процесс завершился (§6.3): exit_code заполняется, когда
// известен; ненулевой код — ProcessFailed.
func ProcessExited(at time.Time, ctx FactContext, fact ProcessFact) ExecutionEvent {
	return processFactEvent(TypeProcessExited, at, ctx, fact)
}

// ProcessFailed — процесс завершился ошибкой (§6.3).
func ProcessFailed(at time.Time, ctx FactContext, fact ProcessFact) ExecutionEvent {
	return processFactEvent(TypeProcessFailed, at, ctx, fact)
}

// ProcessTerminated — процесс принудительно остановлен (§6.3).
func ProcessTerminated(at time.Time, ctx FactContext, fact ProcessFact) ExecutionEvent {
	return processFactEvent(TypeProcessTerminated, at, ctx, fact)
}

// ProcessTimeout — процесс превысил бюджет времени (§6.3).
func ProcessTimeout(at time.Time, ctx FactContext, fact ProcessFact) ExecutionEvent {
	return processFactEvent(TypeProcessTimeout, at, ctx, fact)
}

// ---------------------------------------------------------------------------
// Network Events (§6.5)
// ---------------------------------------------------------------------------

// Направления сетевой активности (§6.5).
const (
	DirectionOutbound = "outbound"
	DirectionInbound  = "inbound"
)

// NetworkFact — сетевое событие (§6.5). Содержимое сетевых payload не
// записывается: только адресация, протокол, инициатор, решение политики и
// результат. Наблюдатель, не видящий сетевой активности, НЕ эмитит
// отрицательные факты — «нет событий» ≠ «сети не было» (§6.6).
type NetworkFact struct {
	// Direction — направление (outbound|inbound).
	Direction string
	Host      string
	IP        string
	Port      int
	// Protocol — протокол (tcp|udp|http|https|ssh|proxy).
	Protocol string
	// Initiator — инициатор (id агента/процесса/сессии).
	Initiator string
	// Decision — решение политики (allowed|denied|unknown).
	Decision string
	// Policy — политика/правло, принявшее решение (network_policy, egress, ...).
	Policy string
	// Result — фактический результат (connected|failed|denied).
	Result     string
	Status     int
	Bytes      int64
	TunnelID   string
	LocalAddr  string
	RemoteAddr string
	Purpose    string
	Reason     string
	Targets    []map[string]any
}

// networkFactEvent — общий сборщик сетевых событий: payload §6.5 и целевой
// объект для Focus Map (хост/сервис).
func networkFactEvent(eventType string, at time.Time, ctx FactContext, fact NetworkFact) ExecutionEvent {
	payload := map[string]any{}
	direction := fact.Direction
	if direction == "" {
		direction = DirectionOutbound
	}
	payload["direction"] = direction
	if fact.Host != "" {
		payload["host"] = fact.Host
	}
	if fact.IP != "" {
		payload["ip"] = fact.IP
	}
	if fact.Port > 0 {
		payload["port"] = fact.Port
	}
	if fact.Protocol != "" {
		payload["protocol"] = fact.Protocol
	}
	if fact.Initiator != "" {
		payload["initiator"] = fact.Initiator
	}
	if fact.Decision != "" {
		payload["decision"] = fact.Decision
	}
	if fact.Policy != "" {
		payload["policy"] = fact.Policy
	}
	if fact.Result != "" {
		payload["result"] = fact.Result
	}
	if fact.Status > 0 {
		payload["status_code"] = fact.Status
	}
	if fact.Bytes > 0 {
		payload["bytes"] = fact.Bytes
	}
	if fact.TunnelID != "" {
		payload["tunnel_id"] = fact.TunnelID
	}
	if fact.LocalAddr != "" {
		payload["local_addr"] = fact.LocalAddr
	}
	if fact.RemoteAddr != "" {
		payload["remote_addr"] = fact.RemoteAddr
	}
	if fact.Purpose != "" {
		payload["purpose"] = fact.Purpose
	}
	if fact.Reason != "" {
		payload["reason"] = fact.Reason
	}
	targets := fact.Targets
	if len(targets) == 0 {
		id := fact.Host
		if id == "" {
			id = fact.RemoteAddr
		}
		if id != "" {
			if fact.Port > 0 {
				id = id + ":" + itoa(fact.Port)
			}
			targets = []map[string]any{{
				"type": TargetService, "id": id,
				"operation": OpRead, "status": networkTargetStatus(eventType),
			}}
		}
	}
	if len(targets) > 0 {
		payload["targets"] = targets
	}
	entity := fact.TunnelID
	if entity == "" {
		entity = fact.Host
	}
	if entity == "" {
		entity = fact.RemoteAddr
	}
	return factEvent(eventType, at, ctx, entity, payload)
}

func networkTargetStatus(eventType string) string {
	switch eventType {
	case TypeNetworkRequested:
		return StatusRunning
	case TypeNetworkConnectionObserved, TypeNetworkForwardCreated:
		return StatusCompleted
	default:
		return StatusFailed
	}
}

// NetworkRequested — сетевой запрос инициирован (§6.5): попытка, а не
// установленное соединение.
func NetworkRequested(at time.Time, ctx FactContext, fact NetworkFact) ExecutionEvent {
	return networkFactEvent(TypeNetworkRequested, at, ctx, fact)
}

// NetworkConnected — соединение установлено (§6.5; тип словаря —
// network.connection_observed).
func NetworkConnected(at time.Time, ctx FactContext, fact NetworkFact) ExecutionEvent {
	return networkFactEvent(TypeNetworkConnectionObserved, at, ctx, fact)
}

// NetworkDenied — сетевой доступ отклонён политикой (§6.5).
func NetworkDenied(at time.Time, ctx FactContext, fact NetworkFact) ExecutionEvent {
	return networkFactEvent(TypeNetworkDenied, at, ctx, fact)
}

// NetworkFailed — сетевая операция не удалась (§6.5): транспортная ошибка.
func NetworkFailed(at time.Time, ctx FactContext, fact NetworkFact) ExecutionEvent {
	return networkFactEvent(TypeNetworkFailed, at, ctx, fact)
}

// NetworkTunnelCreated — туннель/проброс порта открыт (§6.5; тип словаря —
// network.forward_created).
func NetworkTunnelCreated(at time.Time, ctx FactContext, fact NetworkFact) ExecutionEvent {
	return networkFactEvent(TypeNetworkForwardCreated, at, ctx, fact)
}

// NetworkTunnelClosed — туннель/проброс порта закрыт (§6.5; тип словаря —
// network.forward_closed).
func NetworkTunnelClosed(at time.Time, ctx FactContext, fact NetworkFact) ExecutionEvent {
	return networkFactEvent(TypeNetworkForwardClosed, at, ctx, fact)
}

// ---------------------------------------------------------------------------
// Маскирование чувствительных значений (§6.3)
// ---------------------------------------------------------------------------

// HashContent — sha256 содержимого (hex): хеши в событиях §6.2 вместо
// содержимого.
func HashContent(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// BaseName — базовое имя пути (для executable/аргументов команды).
func BaseName(p string) string { return path.Base(p) }
