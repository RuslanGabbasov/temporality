package execstream

import "strings"

// Классификация событий (docs/execution-control-plane.md §4.4): полный
// словарь типов Execution Event Stream и их разбор на семейства, стадии
// намерения/факта (§4.5) и уровень важности. Словарь закрытый: событие с
// неизвестным типом не проходит Validate (новые типы добавляются сюда).

// Семейства событий (§4.4).
const (
	FamilyRun          = "run"
	FamilyOperation    = "operation"
	FamilyTarget       = "target"
	FamilySession      = "session"
	FamilyMandate      = "mandate"
	FamilyFile         = "file"
	FamilyProcess      = "process"
	FamilyGit          = "git"
	FamilyNetwork      = "network"
	FamilyIntervention = "intervention"
	FamilyAlert        = "alert"
)

// События Run.
const (
	TypeRunCreated   = "run.created"
	TypeRunStarted   = "run.started"
	TypeRunProgress  = "run.progress"
	TypeRunWaiting   = "run.waiting"
	TypeRunPaused    = "run.paused"
	TypeRunResumed   = "run.resumed"
	TypeRunCompleted = "run.completed"
	TypeRunFailed    = "run.failed"
	TypeRunCancelled = "run.cancelled"
	TypeRunStalled   = "run.stalled"
)

// События Operation.
const (
	TypeOperationRequested       = "operation.requested"
	TypeOperationAuthorized      = "operation.authorized"
	TypeOperationDenied          = "operation.denied"
	TypeOperationStarted         = "operation.started"
	TypeOperationProgress        = "operation.progress"
	TypeOperationOutput          = "operation.output"
	TypeOperationCompleted       = "operation.completed"
	TypeOperationFailed          = "operation.failed"
	TypeOperationCancelRequested = "operation.cancel_requested"
	TypeOperationCancelled       = "operation.cancelled"
	TypeOperationTimeout         = "operation.timeout"
	TypeOperationDetached        = "operation.detached"
)

// События Target.
const (
	TypeTargetRegistered       = "target.registered"
	TypeTargetOnline           = "target.online"
	TypeTargetOffline          = "target.offline"
	TypeTargetDegraded         = "target.degraded"
	TypeTargetDisabled         = "target.disabled"
	TypeTargetRevoked          = "target.revoked"
	// TypeTargetDeleted — безвозвратное удаление отозванной среды из реестра
	// (docs/web-desktop-parity.md, §3.5): запись удалена, история событий и
	// мандатов сохраняется как аудиторский след.
	TypeTargetDeleted = "target.deleted"
	TypeTargetEmergencyStopped = "target.emergency_stopped"
)

// События Session.
const (
	TypeSessionCreated      = "session.created"
	TypeSessionConnecting   = "session.connecting"
	TypeSessionConnected    = "session.connected"
	TypeSessionHeartbeat    = "session.heartbeat"
	TypeSessionDegraded     = "session.degraded"
	TypeSessionDisconnected = "session.disconnected"
	TypeSessionClosed       = "session.closed"
	TypeSessionFailed       = "session.failed"
)

// События Mandate.
const (
	TypeMandateRequested  = "mandate.requested"
	TypeMandateReviewed   = "mandate.reviewed"
	TypeMandateAuthorized = "mandate.authorized"
	TypeMandateRestricted = "mandate.restricted"
	TypeMandateSuspended  = "mandate.suspended"
	TypeMandateResumed    = "mandate.resumed"
	TypeMandateRevoked    = "mandate.revoked"
	TypeMandateExpired    = "mandate.expired"
)

// События файловых изменений.
const (
	TypeFileCreated      = "file.created"
	TypeFileModified     = "file.modified"
	TypeFileDeleted      = "file.deleted"
	TypeFileRenamed      = "file.renamed"
	TypeFileRead         = "file.read"
	TypeFileAccessDenied = "file.access_denied"
)

// События процессов.
const (
	TypeProcessStarted    = "process.started"
	TypeProcessExited     = "process.exited"
	TypeProcessTerminated = "process.terminated"
	TypeProcessObserved   = "process.observed"
	TypeProcessUnknown    = "process.unknown"
	// TypeProcessFailed — процесс завершился ошибкой (exit code != 0 или ошибка
	// запуска); TypeProcessTimeout — превышен бюджет времени (§6.3).
	TypeProcessFailed  = "process.failed"
	TypeProcessTimeout = "process.timeout"
)

// События Git.
const (
	TypeGitBranchCreated   = "git.branch_created"
	TypeGitBranchChanged   = "git.branch_changed"
	TypeGitCommitCreated   = "git.commit_created"
	TypeGitCheckout        = "git.checkout"
	TypeGitDiffAvailable   = "git.diff_available"
	TypeGitPush            = "git.push"
	TypeGitOperationFailed = "git.operation_failed"
	// Дополнение словаря §4.4 семейством git.* из §6.4: status/diff/pull/merge/
	// conflict — наблюдаемые git-команды на границах исполнения.
	TypeGitStatus   = "git.status"
	TypeGitDiff     = "git.diff"
	TypeGitPull     = "git.pull"
	TypeGitMerge    = "git.merge"
	TypeGitConflict = "git.conflict"
)

// Сетевые события.
const (
	TypeNetworkRequested          = "network.requested"
	TypeNetworkAllowed            = "network.allowed"
	TypeNetworkDenied             = "network.denied"
	TypeNetworkConnectionObserved = "network.connection_observed"
	TypeNetworkForwardCreated     = "network.forward_created"
	TypeNetworkForwardClosed      = "network.forward_closed"
	// TypeNetworkFailed — сетевая операция не удалась (транспортная ошибка,
	// §6.5): наблюдаемый факт, а не решение политики (network.denied).
	TypeNetworkFailed = "network.failed"
)

// События вмешательства.
const (
	TypeInterventionCreated      = "intervention.created"
	TypeInterventionDelivered    = "intervention.delivered"
	TypeInterventionAcknowledged = "intervention.acknowledged"
	TypeInterventionApplied      = "intervention.applied"
	TypeInterventionFailed       = "intervention.failed"
	TypeInterventionExpired      = "intervention.expired"
	// TypeInterventionCancelled — отмена вмешательства инициатором (§6.5):
	// стадия жизненного цикла есть в workspace.Intervention, событие дописано
	// в словарь для полноты жизненного цикла §4.4.
	TypeInterventionCancelled = "intervention.cancelled"
	// TypeInterventionPlanUpdated — агент обновил план после инструкции
	// (docs/uee-execution-control-fixes.md §11): применение ещё не подтверждено.
	TypeInterventionPlanUpdated = "intervention.plan_updated"
)

// События Alert.
const (
	TypeAlertCreated      = "alert.created"
	TypeAlertUpdated      = "alert.updated"
	TypeAlertAcknowledged = "alert.acknowledged"
	TypeAlertResolved     = "alert.resolved"
	TypeAlertDismissed    = "alert.dismissed"
)

// knownTypes — полный словарь §4.4 (валидация и классификация).
var knownTypes = map[string]bool{
	TypeRunCreated: true, TypeRunStarted: true, TypeRunProgress: true,
	TypeRunWaiting: true, TypeRunPaused: true, TypeRunResumed: true,
	TypeRunCompleted: true, TypeRunFailed: true, TypeRunCancelled: true,
	TypeRunStalled: true,

	TypeOperationRequested: true, TypeOperationAuthorized: true,
	TypeOperationDenied: true, TypeOperationStarted: true,
	TypeOperationProgress: true, TypeOperationOutput: true,
	TypeOperationCompleted: true, TypeOperationFailed: true,
	TypeOperationCancelRequested: true, TypeOperationCancelled: true,
	TypeOperationTimeout: true, TypeOperationDetached: true,

	TypeTargetRegistered: true, TypeTargetOnline: true, TypeTargetOffline: true,
	TypeTargetDegraded: true, TypeTargetDisabled: true, TypeTargetRevoked: true,
	TypeTargetDeleted: true,
	TypeTargetEmergencyStopped: true,

	TypeSessionCreated: true, TypeSessionConnecting: true,
	TypeSessionConnected: true, TypeSessionHeartbeat: true,
	TypeSessionDegraded: true, TypeSessionDisconnected: true,
	TypeSessionClosed: true, TypeSessionFailed: true,

	TypeMandateRequested: true, TypeMandateReviewed: true,
	TypeMandateAuthorized: true, TypeMandateRestricted: true,
	TypeMandateSuspended: true, TypeMandateResumed: true,
	TypeMandateRevoked: true, TypeMandateExpired: true,

	TypeFileCreated: true, TypeFileModified: true, TypeFileDeleted: true,
	TypeFileRenamed: true, TypeFileRead: true, TypeFileAccessDenied: true,

	TypeProcessStarted: true, TypeProcessExited: true,
	TypeProcessTerminated: true, TypeProcessObserved: true, TypeProcessUnknown: true,
	TypeProcessFailed: true, TypeProcessTimeout: true,

	TypeGitBranchCreated: true, TypeGitBranchChanged: true,
	TypeGitCommitCreated: true, TypeGitCheckout: true,
	TypeGitDiffAvailable: true, TypeGitPush: true, TypeGitOperationFailed: true,
	TypeGitStatus: true, TypeGitDiff: true, TypeGitPull: true,
	TypeGitMerge: true, TypeGitConflict: true,

	TypeNetworkRequested: true, TypeNetworkAllowed: true, TypeNetworkDenied: true,
	TypeNetworkConnectionObserved: true, TypeNetworkForwardCreated: true,
	TypeNetworkForwardClosed: true, TypeNetworkFailed: true,

	TypeInterventionCreated: true, TypeInterventionDelivered: true,
	TypeInterventionAcknowledged: true, TypeInterventionPlanUpdated: true,
	TypeInterventionApplied: true,
	TypeInterventionFailed:  true, TypeInterventionExpired: true,
	TypeInterventionCancelled: true,

	TypeAlertCreated: true, TypeAlertUpdated: true, TypeAlertAcknowledged: true,
	TypeAlertResolved: true, TypeAlertDismissed: true,
}

// IsKnownType — тип входит в словарь §4.4.
func IsKnownType(eventType string) bool { return knownTypes[eventType] }

// FamilyOf — семейство типа («operation.started» → "operation").
func FamilyOf(eventType string) string {
	family, _, ok := strings.Cut(eventType, ".")
	if !ok {
		return ""
	}
	return family
}

// IsKnownFamily — тип принадлежит одному из семейств §4.4. Чужие события
// журнала (например «tool.*» прежнего протокола) валидацию не проходят и
// читаются только проекцией FromObservation.
func IsKnownFamily(eventType string) bool {
	switch FamilyOf(eventType) {
	case FamilyRun, FamilyOperation, FamilyTarget, FamilySession, FamilyMandate,
		FamilyFile, FamilyProcess, FamilyGit, FamilyNetwork,
		FamilyIntervention, FamilyAlert:
		return true
	}
	return false
}

// Stage — стадия «намерение → факт» (§4.5). Намерение агента и запрос в
// Dispatcher, решение политики, фактический запуск, результат и подтверждённое
// последствие — разные вещи и не должны смешиваться в представлении.
type Stage string

const (
	// StageRequest — запрос операции в Dispatcher (§4.5 п.2).
	StageRequest Stage = "request"
	// StageDecision — решение Policy Engine: авторизация или отказ (§4.5 п.3).
	StageDecision Stage = "decision"
	// StageExecution — фактический запуск/ход операции (§4.5 п.4).
	StageExecution Stage = "execution"
	// StageResult — результат операции (§4.5 п.5).
	StageResult Stage = "result"
	// StageConsequence — подтверждённое последствие в среде (§4.5 п.6):
	// файловые изменения, процессы, git, сеть.
	StageConsequence Stage = "consequence"
	// StageState — изменение состояния объекта контроля (Run/Target/Session/
	// Mandate/Intervention/Alert).
	StageState Stage = "state"
	// StageUnknown — тип вне словаря (чужое событие журнала).
	StageUnknown Stage = "unknown"
)

// operationStages — стадии жизненного цикла операции (§4.5): намерение и запрос
// отделены от решения, решения — от запуска, запуск — от результата.
var operationStages = map[string]Stage{
	TypeOperationRequested:       StageRequest,
	TypeOperationCancelRequested: StageRequest,
	TypeOperationAuthorized:      StageDecision,
	TypeOperationDenied:          StageDecision,
	TypeOperationStarted:         StageExecution,
	TypeOperationProgress:        StageExecution,
	TypeOperationOutput:          StageExecution,
	TypeOperationCompleted:       StageResult,
	TypeOperationFailed:          StageResult,
	TypeOperationCancelled:       StageResult,
	TypeOperationTimeout:         StageResult,
	TypeOperationDetached:        StageResult,
}

// StageOf — стадия события в паре «намерение → факт». «operation.denied» —
// решение, «operation.completed» — результат, «file.modified» — факт: события
// разных стадий не выглядят одинаково.
func StageOf(eventType string) Stage {
	if stage, ok := operationStages[eventType]; ok {
		return stage
	}
	switch FamilyOf(eventType) {
	case FamilyFile, FamilyProcess, FamilyGit, FamilyNetwork:
		return StageConsequence
	case FamilyRun, FamilyTarget, FamilySession, FamilyMandate,
		FamilyIntervention, FamilyAlert:
		return StageState
	}
	return StageUnknown
}

// IsFact — событие фиксирует подтверждённое изменение среды (файл, процесс,
// git, сеть), а не намерение или решение. «Отсутствие события не означает
// отсутствия действия» (§2.5) — и наоборот: факт рисуется только по факту.
func IsFact(eventType string) bool { return StageOf(eventType) == StageConsequence }

// IsDecision — событие фиксирует решение Policy Engine (авторизация/отказ),
// а не фактическое действие.
func IsDecision(eventType string) bool { return StageOf(eventType) == StageDecision }

// IsTerminalOperation — событие закрывает операцию (§14.2).
func IsTerminalOperation(eventType string) bool {
	switch eventType {
	case TypeOperationCompleted, TypeOperationFailed, TypeOperationDenied,
		TypeOperationCancelled, TypeOperationTimeout:
		return true
	}
	return false
}

// defaultSeverity — производный уровень важности события (§4.3): типы,
// требующие внимания, получают warning без дополнительных подсказок источника.
func defaultSeverity(eventType string) string {
	switch eventType {
	case TypeRunFailed, TypeRunStalled,
		TypeOperationDenied, TypeOperationFailed, TypeOperationTimeout,
		TypeTargetOffline, TypeTargetDegraded, TypeTargetDisabled, TypeTargetRevoked,
		TypeSessionDegraded, TypeSessionDisconnected, TypeSessionFailed,
		TypeMandateRestricted, TypeMandateSuspended, TypeMandateRevoked, TypeMandateExpired,
		TypeFileAccessDenied,
		TypeProcessTerminated, TypeProcessUnknown, TypeProcessFailed, TypeProcessTimeout,
		TypeGitOperationFailed, TypeGitConflict,
		TypeNetworkDenied, TypeNetworkFailed,
		TypeInterventionFailed, TypeInterventionExpired,
		TypeAlertCreated:
		return SeverityWarning
	case TypeTargetEmergencyStopped:
		return SeverityCritical
	}
	return SeverityInfo
}
