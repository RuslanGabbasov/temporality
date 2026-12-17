package activity

import "strings"

// Семантическая обработка (docs/agent-observability.md §5.1 «Категоризация
// активности»): единая привязка типов событий к категориям §3.3 и
// унификация категорий, заявленных источниками (аннотации модели могут
// писать что угодно — словарь расширяем, но синонимы сводятся к канону).

// categoryAliases — синонимы категорий из аннотаций источников к каноническим
// категориям §3.3. Неизвестная категория проходит как есть (расширяемая).
var categoryAliases = map[string]string{
	"plan":      CategoryPlanning,
	"planner":   CategoryPlanning,
	"code":      CategoryExecution,
	"coding":    CategoryExecution,
	"implement": CategoryExecution,
	"test":      CategoryValidation,
	"testing":   CategoryValidation,
	"debug":     CategoryValidation,
	"debugging": CategoryValidation,
	"search":    CategoryResearch,
	"explore":   CategoryResearch,
	"think":     CategoryAnalysis,
	"reasoning": CategoryAnalysis,
	"chat":      CategoryCommunication,
	"idle":      CategoryWaiting,
	"wait":      CategoryWaiting,
	"fix":       CategoryRecovery,
	"done":      CategoryCompleted,
}

// UnifyCategory приводит категорию аннотации к канону (§18.2 «Категории
// активности унифицированы»): синоним → канон, неизвестная категория —
// как есть, пустая — остаётся пустой.
func UnifyCategory(category string) string {
	if canonical, ok := categoryAliases[category]; ok {
		return canonical
	}
	return category
}

// categoryByType — категория события по его типу (§3.2 → §3.3): события
// без явной аннотации получают категорию из фактической семантики.
var categoryByType = map[string]string{
	RunStarted:          CategoryExecution,
	RunUpdated:          CategoryExecution,
	RunPaused:           CategoryWaiting,
	RunResumed:          CategoryExecution,
	RunCompleted:        CategoryCompleted,
	RunFailed:           CategoryRecovery,
	RunCancelled:        CategoryCompleted,
	ActivityStarted:     CategoryPlanning,
	ActivityUpdated:     CategoryPlanning,
	ActivityCompleted:   CategoryCompleted,
	ActivityFailed:      CategoryRecovery,
	ActivityAbandoned:   CategoryCompleted,
	PlanCreated:         CategoryPlanning,
	PlanUpdated:         CategoryPlanning,
	PlanStepStarted:     CategoryExecution,
	PlanStepCompleted:   CategoryValidation,
	PlanStepFailed:      CategoryValidation,
	PlanStepSkipped:     CategoryPlanning,
	NodeCreated:         CategoryPlanning,
	NodeUpdated:         CategoryPlanning,
	NodeCompleted:       CategoryCompleted,
	NodeFailed:          CategoryRecovery,
	NodeCancelled:       CategoryCompleted,
	EdgeCreated:         CategoryPlanning,
	EdgeRemoved:         CategoryPlanning,
	HypothesisCreated:   CategoryResearch,
	HypothesisConfirmed: CategoryAnalysis,
	HypothesisRejected:  CategoryAnalysis,
	HypothesisRevised:   CategoryAnalysis,
	FindingCreated:      CategoryAnalysis,
	FindingUpdated:      CategoryAnalysis,
	ArtifactCreated:     CategoryExecution,
	ArtifactUpdated:     CategoryExecution,
	ArtifactDeleted:     CategoryExecution,
	ArtifactValidated:   CategoryValidation,
	ToolStarted:         CategoryExecution,
	ToolCompleted:       CategoryExecution,
	ToolFailed:          CategoryExecution,
	ProcessStarted:      CategoryExecution,
	ProcessCompleted:    CategoryExecution,
	ProcessFailed:       CategoryExecution,
	ResourceAccessed:    CategoryExecution,
	ResourceModified:    CategoryExecution,
	NetworkRequested:    CategoryCommunication,
	NetworkBlocked:      CategoryRecovery,
	// Факты среды (docs/uee-execution-control-fixes.md §6): файлы/git/процессы
	// — исполнение; сетевые отказы — восстановление внимания.
	"file.read":                   CategoryExecution,
	"file.created":                CategoryExecution,
	"file.modified":               CategoryExecution,
	"file.changed":                CategoryExecution,
	"file.deleted":                CategoryExecution,
	"file.renamed":                CategoryExecution,
	"file.access_denied":          CategoryRecovery,
	"process.exited":              CategoryExecution,
	"process.terminated":          CategoryRecovery,
	"process.timeout":             CategoryRecovery,
	"process.unknown":             CategoryRecovery,
	"git.status":                  CategoryExecution,
	"git.diff":                    CategoryExecution,
	"git.checkout":                CategoryExecution,
	"git.branch_created":          CategoryExecution,
	"git.branch_changed":          CategoryExecution,
	"git.commit_created":          CategoryExecution,
	"git.push":                    CategoryExecution,
	"git.pull":                    CategoryExecution,
	"git.merge":                   CategoryExecution,
	"git.conflict":                CategoryRecovery,
	"git.operation_failed":        CategoryRecovery,
	"git.diff_available":          CategoryExecution,
	"network.connected":           CategoryCommunication,
	"network.connection_observed": CategoryCommunication,
	"network.allowed":             CategoryCommunication,
	"network.failed":              CategoryRecovery,
	"network.forward_created":     CategoryCommunication,
	"network.forward_closed":      CategoryCommunication,
	HealthChanged:                 CategoryValidation,
	HealthAnomalyDetected:         CategoryRecovery,
	HealthRecovered:               CategoryValidation,
	HumanInputRequired:            CategoryWaiting,
	HumanInputReceived:            CategoryWaiting,
	HumanApprovalRequired:         CategoryWaiting,
	HumanApproved:                 CategoryWaiting,
	HumanRejected:                 CategoryWaiting,
	HumanIntervention:             CategoryCommunication,
	BudgetUpdated:                 CategoryPlanning,
	BudgetWarning:                 CategoryPlanning,
	BudgetExceeded:                CategoryRecovery,
	// LLM-аннотации Activity (§7): тип события annotation.<тип> → категория
	// AnnotationCategory (зеркало для событий без явной data.activity).
	"annotation.progress":         CategoryExecution,
	"annotation.summary":          CategoryAnalysis,
	"annotation.explanation":      CategoryAnalysis,
	"annotation.warning":          CategoryRecovery,
	"annotation.decision_context": CategoryPlanning,
	"annotation.result":           CategoryCompleted,
}

// CategoryOf — категория события по типу (§5.1): детерминированная привязка
// для событий без аннотации; пустая строка — тип вне словаря (категория
// остаётся за аннотацией, §3.2 словарь открытый).
func CategoryOf(eventType string) string {
	return categoryByType[eventType]
}

// categoryByPrefix — фолбэк категоризации для расширяемых типов: префикс
// словаря §3.2 → категория.
func categoryByPrefix(eventType string) string {
	switch {
	case strings.HasPrefix(eventType, "plan."), strings.HasPrefix(eventType, "node."), strings.HasPrefix(eventType, "edge."):
		return CategoryPlanning
	case strings.HasPrefix(eventType, "tool."), strings.HasPrefix(eventType, "process."), strings.HasPrefix(eventType, "resource."),
		strings.HasPrefix(eventType, "file."), strings.HasPrefix(eventType, "git."):
		return CategoryExecution
	case strings.HasPrefix(eventType, "network."):
		return CategoryCommunication
	case strings.HasPrefix(eventType, "human."), strings.HasPrefix(eventType, "approval."), strings.HasPrefix(eventType, "hitl."):
		return CategoryWaiting
	case strings.HasPrefix(eventType, "model."), strings.HasPrefix(eventType, "hypothesis."), strings.HasPrefix(eventType, "finding."):
		return CategoryAnalysis
	case strings.HasPrefix(eventType, "health."):
		return CategoryValidation
	case strings.HasPrefix(eventType, "artifact."):
		return CategoryExecution
	case strings.HasPrefix(eventType, "budget."):
		return CategoryPlanning
	case strings.HasPrefix(eventType, "run."):
		return CategoryExecution
	}
	return ""
}

// SemanticCategory — категория события: словарь типов, затем префиксный
// фолбэк (открытый словарь §3.2 не теряет события без категории).
func SemanticCategory(eventType string) string {
	if category := CategoryOf(eventType); category != "" {
		return category
	}
	return categoryByPrefix(eventType)
}

// ── LLM-аннотации Activity — механизм B (docs/uee-execution-control-fixes.md §7) ──
//
// Аннотации модели пишутся в журнал производными событиями
// annotation.<annotation_type> (§8.3: удаляемы ретеншеном по префиксу
// «annotation.», в отличие от защищённых фактов) с семантической структурой
// data.activity (§3.3) и полями аннотации §7.3. Словарь типов событий §3.2
// открытый — новые типы проходят нормализатор как есть.

// Префикс событий LLM-аннотаций (§7): производные данные журнала.
const AnnotationEventPrefix = "annotation."

// Типы аннотаций (§7.3): progress, summary, explanation, warning,
// decision_context, result.
const (
	AnnotationProgress        = "progress"
	AnnotationSummary         = "summary"
	AnnotationExplanation     = "explanation"
	AnnotationWarning         = "warning"
	AnnotationDecisionContext = "decision_context"
	AnnotationResult          = "result"
)

// AnnotationTypes — закрытый список типов аннотаций §7.3.
var AnnotationTypes = []string{
	AnnotationProgress,
	AnnotationSummary,
	AnnotationExplanation,
	AnnotationWarning,
	AnnotationDecisionContext,
	AnnotationResult,
}

// AnnotationEventType — тип события аннотации: annotation.<annotation_type>.
func AnnotationEventType(annotationType string) string {
	return AnnotationEventPrefix + annotationType
}

// AnnotationTypeOf — тип аннотации из типа события (annotation.progress →
// progress); ok=false для событий вне словаря аннотаций.
func AnnotationTypeOf(eventType string) (string, bool) {
	name, found := strings.CutPrefix(eventType, AnnotationEventPrefix)
	if !found {
		return "", false
	}
	for _, known := range AnnotationTypes {
		if name == known {
			return name, true
		}
	}
	return "", false
}

// IsAnnotationEventType — событие является LLM-аннотацией Activity (§7).
func IsAnnotationEventType(eventType string) bool {
	_, ok := AnnotationTypeOf(eventType)
	return ok
}

// AnnotationCategory — категория активности аннотации (§3.3) по её типу:
// аннотация описывает ход работы, а не сама по себе деятельность.
func AnnotationCategory(annotationType string) string {
	switch annotationType {
	case AnnotationProgress:
		return CategoryExecution
	case AnnotationSummary, AnnotationExplanation:
		return CategoryAnalysis
	case AnnotationWarning:
		return CategoryRecovery
	case AnnotationDecisionContext:
		return CategoryPlanning
	case AnnotationResult:
		return CategoryCompleted
	default:
		return CategoryAnalysis
	}
}
