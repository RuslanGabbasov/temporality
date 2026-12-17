package activity

import (
	"encoding/json"
	"sort"
	"time"
)

// Статусы здоровья исполнения (§8.1).
const (
	HealthHealthy      = "healthy"
	HealthDegraded     = "degraded"
	HealthBlocked      = "blocked"
	HealthWaitingHuman = "waiting_human"
	HealthFailed       = "failed"
	HealthCompleted    = "completed"
)

// Статусы запуска (Lifecycle, §3.2) для снапшота.
const (
	RunStatusRunning   = "running"
	RunStatusPaused    = "paused"
	RunStatusCompleted = "completed"
	RunStatusFailed    = "failed"
	RunStatusCancelled = "cancelled"
	RunStatusUnknown   = "unknown"
)

// Progress — выполнение плана (§4.3): процент существует только при
// известных этапах; без плана клиент видит счётчик этапов, а не выдуманный
// процент («Процент прогресса нельзя вычислять из произвольного количества
// событий»).
type Progress struct {
	CompletedSteps int      `json:"completed_steps"`
	TotalSteps     int      `json:"total_steps"`
	Percentage     *float64 `json:"percentage"`
}

// Health — состояние здоровья исполнения (§4.3, §8).
type Health struct {
	Status   string `json:"status"`
	Issues   int    `json:"issues"`
	Warnings int    `json:"warnings"`
}

// Snapshot — агрегированное состояние запуска (§4.3): восстанавливается из
// журнала событий, никакого состояния вне журнала не хранится.
type Snapshot struct {
	RunID               string     `json:"run_id"`
	Version             int        `json:"version"`
	Status              string     `json:"status"`
	StartedAt           *time.Time `json:"started_at,omitempty"`
	UpdatedAt           *time.Time `json:"updated_at,omitempty"`
	CurrentActivity     *Activity  `json:"current_activity,omitempty"`
	Progress            Progress   `json:"progress"`
	Health              Health     `json:"health"`
	ActiveAgents        []string   `json:"active_agents"`
	ActiveTargets       []Target   `json:"active_targets"`
	Artifacts           []string   `json:"artifacts"`
	PendingHumanActions []string   `json:"pending_human_actions"`
}

// FoldState — инкрементальное состояние свёртки (§8.2 «Инкрементальный
// Snapshot»): тот же конечный автомат, что Fold применяет за один проход,
// но событие за событием (Apply) с чтением результата в любой момент
// (Snapshot). Состояние переносится между запросами и между рестартами
// процесса (checkpoint) — полный replay журнала остаётся контрольным
// способом восстановления и сверки.
//
// Инварианты:
//   - Apply идемпотентен по отношению к дублям событий — дедупликацией
//     занимается владелец состояния (ProjectionCache по event_id), но и
//     повторное применение идентичного события не двигает счётчики, кроме
//     Version/UpdatedAt (позиционных полей);
//   - Snapshot не мутирует состояние: повторный вызов после дозаписи
//     событий даёт тот же результат, что и полный replay тех же событий.
type FoldState struct {
	runID     string
	version   int
	status    string
	startedAt *time.Time
	updatedAt *time.Time

	openTools         map[string]string // operation_id → agent
	targetState       map[string]Target // type:id → последнее состояние
	steps             map[string]string // step id → статус
	pending           map[string]bool   // открытые запросы человеку
	artifacts         map[string]bool   // известные артефакты
	openAnomalies     map[string]bool   // issue_key → открытая аномалия
	openActivity      *Activity         // текущая (незакрытая) активность
	openActivityAgent string
	openActivityAt    time.Time
	failureAt         time.Time
	failureID         string
	health            Health
	warnings          int // переоценённые источником предупреждения (health.changed)
}

// NewFoldState — пустое состояние свёртки (эквивалент Fold(nil)).
func NewFoldState() *FoldState {
	return &FoldState{
		status:            RunStatusUnknown,
		health:            Health{Status: HealthHealthy},
		openTools:         map[string]string{},
		targetState:       map[string]Target{},
		steps:             map[string]string{},
		pending:           map[string]bool{},
		artifacts:         map[string]bool{},
		openAnomalies:     map[string]bool{},
		openActivity:      nil,
		openActivityAgent: "",
	}
}

// Apply применяет одно нормализованное событие к состоянию. Порядок вызовов
// значим (как порядок событий в журнале).
func (s *FoldState) Apply(event Event) {
	if s.openTools == nil {
		// Восстановленное из checkpoint состояние инициализировано явно, но
		// защита от нулевых карт дешевле, чем ошибка в каждом месте сборки.
		*s = *NewFoldState()
	}
	s.runID = event.RunID
	if event.Sequence > s.version {
		s.version = event.Sequence
	}
	at := event.Timestamp
	s.updatedAt = &at

	switch event.Type {
	case RunStarted:
		s.status = RunStatusRunning
		if s.startedAt == nil {
			started := at
			s.startedAt = &started
		}
	case RunPaused:
		s.status = RunStatusPaused
	case RunResumed:
		s.status = RunStatusRunning
	case RunCompleted:
		s.status = RunStatusCompleted
	case RunFailed:
		s.status = RunStatusFailed
	case RunCancelled:
		s.status = RunStatusCancelled
	case ActivityStarted, ActivityUpdated:
		if event.Activity != nil {
			activity := *event.Activity
			if activity.Status == "" {
				activity.Status = StatusRunning
			}
			s.openActivity = &activity
			s.openActivityAgent = event.AgentID
			s.openActivityAt = at
		}
	case ActivityCompleted, ActivityFailed, ActivityAbandoned:
		if event.Activity != nil && s.openActivity != nil && event.Activity.ID == s.openActivity.ID {
			s.openActivity = nil
		}
	case PlanStepStarted:
		s.steps[stepID(event)] = StatusRunning
	case PlanStepCompleted, PlanStepSkipped:
		s.steps[stepID(event)] = StatusCompleted
	case PlanStepFailed:
		s.steps[stepID(event)] = StatusFailed
	case ToolStarted:
		if op := dataString(event.Data, "operation_id"); op != "" {
			s.openTools[op] = event.AgentID
		}
	case ToolCompleted, ToolFailed:
		delete(s.openTools, dataString(event.Data, "operation_id"))
	case HealthChanged:
		if status := dataString(event.Data, "status"); status != "" {
			s.health.Status = status
		}
		// data.issues/data.warnings — переоценка счётчиков источником, а не
		// прирост: присваиваем (последняя переоценка главнее), иначе повторные
		// переоценки одного и того же состояния накапливаются и счётчики
		// дрейфуют. Отсутствующее поле счётчик не трогает.
		if value, ok := dataNumber(event.Data, "issues"); ok {
			s.health.Issues = int(value)
		}
		if value, ok := dataNumber(event.Data, "warnings"); ok {
			s.warnings = int(value)
		}
		// Маркер затухания аномалии (§8.3): {"issue_key":…, "resolved":true}
		// закрывает аномалию — открытых предупреждений становится меньше.
		if key := dataString(event.Data, "issue_key"); key != "" && dataBool(event.Data, "resolved") {
			delete(s.openAnomalies, key)
		}
	case HealthAnomalyDetected:
		// Одна неразрешённая аномалия — одно предупреждение (§8.3):
		// повторные обнаружения того же issue_key счётчик не двигают.
		key := dataString(event.Data, "issue_key")
		if key == "" {
			key = event.EventID
		}
		s.openAnomalies[key] = true
		if s.health.Status == HealthHealthy {
			s.health.Status = HealthDegraded
		}
	case HealthRecovered:
		// Общее восстановление («Аномалия устранена») закрывает открытые
		// аномалии без разбора ключей.
		for key := range s.openAnomalies {
			delete(s.openAnomalies, key)
		}
		s.health.Status = HealthHealthy
	case HumanInputRequired, HumanApprovalRequired:
		s.pending[humanActionID(event)] = true
	case HumanInputReceived, HumanApproved, HumanRejected, HumanIntervention:
		delete(s.pending, humanActionID(event))
	case ArtifactCreated, ArtifactUpdated, ArtifactValidated:
		if id := artifactID(event); id != "" {
			s.artifacts[id] = true
		}
	case ArtifactDeleted:
		delete(s.artifacts, artifactID(event))
	}

	for _, target := range event.Targets {
		s.targetState[target.Type+":"+target.ID] = target
	}
	// Факты отказов (§5.2): последний по времени факт перечёркивает
	// более ранние заявления об успехе.
	switch event.Type {
	case ToolFailed, ProcessFailed, PlanStepFailed, NodeFailed, RunFailed, ActivityFailed:
		s.failureAt = at
		s.failureID = event.EventID
	}
}

// Snapshot финализирует состояние в агрегат. Чистая функция от состояния:
// состояние не мутируется, повторные вызовы идемпотентны.
func (s *FoldState) Snapshot() Snapshot {
	snapshot := Snapshot{
		RunID:               s.runID,
		Version:             s.version,
		Status:              s.status,
		StartedAt:           s.startedAt,
		UpdatedAt:           s.updatedAt,
		ActiveAgents:        []string{},
		ActiveTargets:       []Target{},
		Artifacts:           []string{},
		PendingHumanActions: []string{},
	}
	if s.openTools == nil {
		return snapshot
	}

	// §5.2 «Приоритет источников»: заявление об успехе, опровергнутое более
	// поздним фактом отказа, показывается как ошибка («модель сообщает
	// „Тесты пройдены“, runtime сообщает exit code 1 → показываем ошибку»);
	// подтверждение — сам факт (evidence, §5.1). Копия активности: состояние
	// остаётся нетронутым (инкрементальная свёртка читается многократно).
	currentActivity := (*Activity)(nil)
	if s.openActivity != nil {
		activity := *s.openActivity
		if activity.Status == StatusCompleted && s.failureAt.After(s.openActivityAt) {
			activity.Status = StatusFailed
			if s.failureID != "" {
				known := false
				for _, id := range activity.Evidence {
					if id == s.failureID {
						known = true
						break
					}
				}
				if !known {
					activity.Evidence = append(activity.Evidence, s.failureID)
				}
			}
		}
		currentActivity = &activity
	}
	snapshot.CurrentActivity = currentActivity

	health := s.health
	// Предупреждения: переоценённые источником (warnings из health.changed)
	// плюс открытые аномалии — по одному на уникальный issue_key.
	health.Warnings = s.warnings + len(s.openAnomalies)
	snapshot.Health = health

	for _, agent := range s.openTools {
		if agent != "" {
			snapshot.ActiveAgents = append(snapshot.ActiveAgents, agent)
		}
	}
	if currentActivity != nil && currentActivity.Status == StatusRunning {
		// Агент текущей активности активен, даже если его инструмент уже
		// закрылся (например, активность ожидания).
		snapshot.ActiveAgents = append(snapshot.ActiveAgents, s.openActivityAgent)
	}
	snapshot.ActiveAgents = uniqueNonEmpty(snapshot.ActiveAgents)
	for _, target := range s.targetState {
		if target.Status == StatusRunning {
			snapshot.ActiveTargets = append(snapshot.ActiveTargets, target)
		}
	}
	sort.Slice(snapshot.ActiveTargets, func(i, j int) bool {
		return snapshot.ActiveTargets[i].Type+snapshot.ActiveTargets[i].ID <
			snapshot.ActiveTargets[j].Type+snapshot.ActiveTargets[j].ID
	})
	for id := range s.artifacts {
		snapshot.Artifacts = append(snapshot.Artifacts, id)
	}
	sort.Strings(snapshot.Artifacts)
	for id := range s.pending {
		snapshot.PendingHumanActions = append(snapshot.PendingHumanActions, id)
	}
	sort.Strings(snapshot.PendingHumanActions)

	completed := 0
	for _, status := range s.steps {
		if status == StatusCompleted {
			completed++
		}
	}
	snapshot.Progress = Progress{CompletedSteps: completed, TotalSteps: len(s.steps)}
	if len(s.steps) > 0 {
		percentage := float64(completed) / float64(len(s.steps)) * 100
		snapshot.Progress.Percentage = &percentage
	}
	return snapshot
}

// Fold сворачивает упорядоченные события в Activity Snapshot (§4.2 шаг 7,
// §4.3). Чистая функция: снапшот воспроизводим из журнала, повторная свёртка
// идемпотентна. Остаётся контрольным способом построения (§8.2): инкременталь
// — FoldState/ProjectionCache, сверка инкремента с этим проходом ловит
// расхождения.
func Fold(events []Event) Snapshot {
	state := NewFoldState()
	for _, event := range events {
		state.Apply(event)
	}
	return state.Snapshot()
}

func uniqueNonEmpty(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func stepID(event Event) string {
	if id := dataString(event.Data, "step_id"); id != "" {
		return id
	}
	if id := dataString(event.Data, "task_id"); id != "" {
		return id
	}
	return event.EventID
}

func humanActionID(event Event) string {
	if id := dataString(event.Data, "request_id"); id != "" {
		return id
	}
	if id := dataString(event.Data, "operation_id"); id != "" {
		return id
	}
	return event.EventID
}

func artifactID(event Event) string {
	if id := dataString(event.Data, "artifact_id"); id != "" {
		return id
	}
	for _, target := range event.Targets {
		if target.Type == TargetArtifact {
			return target.ID
		}
	}
	return dataString(event.Data, "id")
}

func dataString(data []byte, key string) string {
	var envelope map[string]any
	if err := json.Unmarshal(data, &envelope); err != nil {
		return ""
	}
	value, _ := envelope[key].(string)
	return value
}

func dataFloat(data []byte, key string) float64 {
	var envelope map[string]any
	if err := json.Unmarshal(data, &envelope); err != nil {
		return 0
	}
	value, _ := envelope[key].(float64)
	return value
}

// dataNumber — числовое поле с проводкой присутствия: «0» отличается от
// отсутствующего поля (переоценка счётчика не трогает пропущенные поля).
func dataNumber(data []byte, key string) (float64, bool) {
	var envelope map[string]any
	if err := json.Unmarshal(data, &envelope); err != nil {
		return 0, false
	}
	value, ok := envelope[key].(float64)
	return value, ok
}

func dataBool(data []byte, key string) bool {
	var envelope map[string]any
	if err := json.Unmarshal(data, &envelope); err != nil {
		return false
	}
	value, _ := envelope[key].(bool)
	return value
}
