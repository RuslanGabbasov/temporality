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

// Fold сворачивает упорядоченные события в Activity Snapshot (§4.2 шаг 7,
// §4.3). Чистая функция: снапшот воспроизводим из журнала, повторная свёртка
// идемпотентна.
func Fold(events []Event) Snapshot {
	snapshot := Snapshot{
		Status:              RunStatusUnknown,
		Health:              Health{Status: HealthHealthy},
		ActiveAgents:        []string{},
		ActiveTargets:       []Target{},
		Artifacts:           []string{},
		PendingHumanActions: []string{},
	}
	if len(events) == 0 {
		return snapshot
	}
	openTools := map[string]string{}   // operation_id → agent
	targetState := map[string]Target{} // type:id → последнее состояние
	steps := map[string]string{}       // step id → статус
	pending := map[string]bool{}       // открытые запросы человеку
	artifacts := map[string]bool{}     // известные артефакты
	openAnomalies := map[string]bool{} // issue_key → открытая аномалия
	openActivity := (*Activity)(nil)
	openActivityAgent := ""
	openActivityAt := time.Time{}
	failureAt := time.Time{}
	failureID := ""
	health := snapshot.Health
	warnings := 0 // предупреждения источника (warnings из health.changed)

	for _, event := range events {
		snapshot.RunID = event.RunID
		if event.Sequence > snapshot.Version {
			snapshot.Version = event.Sequence
		}
		at := event.Timestamp
		snapshot.UpdatedAt = &at

		switch event.Type {
		case RunStarted:
			snapshot.Status = RunStatusRunning
			if snapshot.StartedAt == nil {
				started := at
				snapshot.StartedAt = &started
			}
		case RunPaused:
			snapshot.Status = RunStatusPaused
		case RunResumed:
			snapshot.Status = RunStatusRunning
		case RunCompleted:
			snapshot.Status = RunStatusCompleted
		case RunFailed:
			snapshot.Status = RunStatusFailed
		case RunCancelled:
			snapshot.Status = RunStatusCancelled
		case ActivityStarted, ActivityUpdated:
			if event.Activity != nil {
				activity := *event.Activity
				if activity.Status == "" {
					activity.Status = StatusRunning
				}
				openActivity = &activity
				openActivityAgent = event.AgentID
				openActivityAt = at
			}
		case ActivityCompleted, ActivityFailed, ActivityAbandoned:
			if event.Activity != nil && openActivity != nil && event.Activity.ID == openActivity.ID {
				openActivity = nil
			}
		case PlanStepStarted:
			steps[stepID(event)] = StatusRunning
		case PlanStepCompleted, PlanStepSkipped:
			steps[stepID(event)] = StatusCompleted
		case PlanStepFailed:
			steps[stepID(event)] = StatusFailed
		case ToolStarted:
			if op := dataString(event.Data, "operation_id"); op != "" {
				openTools[op] = event.AgentID
			}
		case ToolCompleted, ToolFailed:
			delete(openTools, dataString(event.Data, "operation_id"))
		case HealthChanged:
			if status := dataString(event.Data, "status"); status != "" {
				health.Status = status
			}
			// data.issues/data.warnings — переоценка счётчиков источником, а не
			// прирост: присваиваем (последняя переоценка главнее), иначе повторные
			// переоценки одного и того же состояния накапливаются и счётчики
			// дрейфуют. Отсутствующее поле счётчик не трогает.
			if value, ok := dataNumber(event.Data, "issues"); ok {
				health.Issues = int(value)
			}
			if value, ok := dataNumber(event.Data, "warnings"); ok {
				warnings = int(value)
			}
			// Маркер затухания аномалии (§8.3): {"issue_key":…, "resolved":true}
			// закрывает аномалию — открытых предупреждений становится меньше.
			if key := dataString(event.Data, "issue_key"); key != "" && dataBool(event.Data, "resolved") {
				delete(openAnomalies, key)
			}
		case HealthAnomalyDetected:
			// Одна неразрешённая аномалия — одно предупреждение (§8.3):
			// повторные обнаружения того же issue_key счётчик не двигают.
			key := dataString(event.Data, "issue_key")
			if key == "" {
				key = event.EventID
			}
			openAnomalies[key] = true
			if health.Status == HealthHealthy {
				health.Status = HealthDegraded
			}
		case HealthRecovered:
			// Общее восстановление («Аномалия устранена») закрывает открытые
			// аномалии без разбора ключей.
			for key := range openAnomalies {
				delete(openAnomalies, key)
			}
			health.Status = HealthHealthy
		case HumanInputRequired, HumanApprovalRequired:
			pending[humanActionID(event)] = true
		case HumanInputReceived, HumanApproved, HumanRejected, HumanIntervention:
			delete(pending, humanActionID(event))
		case ArtifactCreated, ArtifactUpdated, ArtifactValidated:
			if id := artifactID(event); id != "" {
				artifacts[id] = true
			}
		case ArtifactDeleted:
			delete(artifacts, artifactID(event))
		}

		for _, target := range event.Targets {
			targetState[target.Type+":"+target.ID] = target
		}
		// Факты отказов (§5.2): последний по времени факт перечёркивает
		// более ранние заявления об успехе.
		switch event.Type {
		case ToolFailed, ProcessFailed, PlanStepFailed, NodeFailed, RunFailed, ActivityFailed:
			failureAt = at
			failureID = event.EventID
		}
	}

	// §5.2 «Приоритет источников»: заявление об успехе, опровергнутое более
	// поздним фактом отказа, показывается как ошибка («модель сообщает
	// „Тесты пройдены“, runtime сообщает exit code 1 → показываем ошибку»);
	// подтверждение — сам факт (evidence, §5.1).
	if openActivity != nil && openActivity.Status == StatusCompleted && failureAt.After(openActivityAt) {
		openActivity.Status = StatusFailed
		if failureID != "" {
			known := false
			for _, id := range openActivity.Evidence {
				if id == failureID {
					known = true
					break
				}
			}
			if !known {
				openActivity.Evidence = append(openActivity.Evidence, failureID)
			}
		}
	}

	snapshot.CurrentActivity = openActivity
	// Предупреждения: переоценённые источником (warnings из health.changed)
	// плюс открытые аномалии — по одному на уникальный issue_key.
	health.Warnings = warnings + len(openAnomalies)
	snapshot.Health = health
	for _, agent := range openTools {
		if agent != "" {
			snapshot.ActiveAgents = append(snapshot.ActiveAgents, agent)
		}
	}
	if openActivity != nil && openActivity.Status == StatusRunning {
		// Агент текущей активности активен, даже если его инструмент уже
		// закрылся (например, активность ожидания).
		snapshot.ActiveAgents = append(snapshot.ActiveAgents, openActivityAgent)
	}
	snapshot.ActiveAgents = uniqueNonEmpty(snapshot.ActiveAgents)
	for _, target := range targetState {
		if target.Status == StatusRunning {
			snapshot.ActiveTargets = append(snapshot.ActiveTargets, target)
		}
	}
	sort.Slice(snapshot.ActiveTargets, func(i, j int) bool {
		return snapshot.ActiveTargets[i].Type+snapshot.ActiveTargets[i].ID <
			snapshot.ActiveTargets[j].Type+snapshot.ActiveTargets[j].ID
	})
	for id := range artifacts {
		snapshot.Artifacts = append(snapshot.Artifacts, id)
	}
	sort.Strings(snapshot.Artifacts)
	for id := range pending {
		snapshot.PendingHumanActions = append(snapshot.PendingHumanActions, id)
	}
	sort.Strings(snapshot.PendingHumanActions)

	completed := 0
	for _, status := range steps {
		if status == StatusCompleted {
			completed++
		}
	}
	snapshot.Progress = Progress{CompletedSteps: completed, TotalSteps: len(steps)}
	if len(steps) > 0 {
		percentage := float64(completed) / float64(len(steps)) * 100
		snapshot.Progress.Percentage = &percentage
	}
	return snapshot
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
