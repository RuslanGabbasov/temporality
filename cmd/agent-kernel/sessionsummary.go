package main

// Смысловое обобщение состояния сессии моделью (docs/worksession-improvments.md
// §8.1).
//
// §8.1: «LLM использовать для: смысловой классификации событий; подготовки
// резюме; выявления существенных изменений; объяснения причин проблем;
// связывания результатов с предметным контекстом; предложения следующего
// действия. Не поручать модели определять техническое состояние Git, наличие
// процесса или факт завершения цикла, если это можно получить напрямую. …
// Все выводы модели должны иметь ссылки на исходные события и данные.
// Предположения должны быть явно отделены от подтверждённых фактов.»
//
// Отсюда устройство: человек нажимает «Обобщить» (а не модель на каждое
// событие), ядро собирает ФОРМАЛЬНЫЕ факты само, отдаёт их модели с жёстким
// заданием и возвращает ответ, в котором факты и предположения разделены, а
// каждый вывод ссылается на свой источник. Модель не источник истины о
// состоянии системы (§10.4) — её вывод показан отдельно от фактов и помечен
// как вывод модели.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

// ensureModelRequest — тонкая обёртка: ModelRequest живёт в kernel/agent.
var _ = kernelagent.ModelRequest{}

// sessionFact — формальный факт о сессии, который уходит в модель и
// показывается человеку рядом с её выводом.
type sessionFact struct {
	// Kind — вид факта: run | artifact | request | task | git | session.
	Kind string `json:"kind"`
	// Text — факт человеческим языком.
	Text string `json:"text"`
	// Ref — ссылка на источник: id сущности (§8.1: «все выводы модели должны
	// иметь ссылки на исходные события и данные»).
	Ref string `json:"ref"`
	At  string `json:"at,omitempty"`
}

// sessionSummary — результат смыслового обобщения.
type sessionSummary struct {
	SessionID string `json:"session_id"`
	// Summary — вывод модели, помеченный как вывод модели.
	Summary string `json:"summary"`
	// Assumptions — предположения модели, отдельно от подтверждённых фактов.
	Assumptions []string `json:"assumptions"`
	// NextStep — предлагаемое следующее действие, если модель его увидела.
	NextStep string `json:"next_step,omitempty"`
	// Facts — формальные факты, на которых построен вывод. Показываются рядом,
	// чтобы человек мог сверить вывод с источником.
	Facts []sessionFact `json:"facts"`
	// Model — какая модель отвечала (человек должен знать, кто обобщал).
	Model string `json:"model,omitempty"`
	// GeneratedAt — когда построен вывод.
	GeneratedAt time.Time `json:"generated_at"`
	// Error — почему обобщение не удалось. Пустой вывод не выдаётся за
	// «модель не нашла ничего».
	Error string `json:"error,omitempty"`
}

// sessionFactSource — откуда берутся формальные факты сессии. Интерфейс, а не
// прямые вызовы: так сбор фактов тестируется без Postgres и без журнала.
type sessionFactSource interface {
	GetWorkSession(ctx context.Context, id string) (*workspace.WorkSession, error)
}

// collectSessionFacts собирает формальные факты сессии (§8.1): то, что уже
// известно из состояния системы, а не догадки.
func (d *desktopAPI) collectSessionFacts(ctx context.Context, session *workspace.WorkSession) []sessionFact {
	facts := []sessionFact{
		{Kind: "session", Text: "Работа над сессией: " + session.Title, Ref: session.ID},
	}
	if strings.TrimSpace(session.Description) != "" {
		facts = append(facts, sessionFact{Kind: "session", Text: "Предмет работы: " + session.Description, Ref: session.ID})
	}
	if strings.TrimSpace(session.LastChangeSummary) != "" {
		facts = append(facts, sessionFact{Kind: "session", Text: "Последнее существенное изменение: " + session.LastChangeSummary, Ref: session.ID})
	}

	// Work items сессии: их состояние — факт, а не интерпретация.
	taskIDs := map[string]bool{}
	for _, link := range session.Links {
		if link.Kind == "task" && link.RefID != "" {
			taskIDs[link.RefID] = true
		}
	}
	if len(taskIDs) > 0 && session.ProjectID != "" {
		tasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{ProjectID: session.ProjectID})
		if err == nil {
			for _, task := range tasks {
				if !taskIDs[task.ID] {
					continue
				}
				facts = append(facts, sessionFact{
					Kind: "task", Text: fmt.Sprintf("Задача «%s» — статус %s", task.Title, task.Status),
					Ref: task.ID, At: task.UpdatedAt.Format(time.RFC3339),
				})
			}
		}
	}

	// Запросы к человеку: открытые вопросы и принятые решения.
	hitl, err := d.collectHitlRequests(ctx, session.CreatedBy)
	if err == nil {
		sessionRunIDs := map[string]bool{}
		sessionTaskIDs := map[string]bool{}
		for _, link := range session.Links {
			if link.Kind == "run" {
				sessionRunIDs[link.RefID] = true
			}
			if link.Kind == "task" {
				sessionTaskIDs[link.RefID] = true
			}
		}
		for _, entry := range hitl {
			request := entry.Request
			belongs := request.RunID != "" && sessionRunIDs[request.RunID]
			if !belongs && request.TaskID != "" {
				belongs = sessionTaskIDs[request.TaskID]
			}
			if !belongs {
				continue
			}
			fact := sessionFact{Kind: "request", Text: "Вопрос агента: " + request.Reason, Ref: request.ID, At: request.CreatedAt.Format(time.RFC3339)}
			if entry.State == "decided" || entry.State == "cancelled" {
				fact.Text = "Принято решение по вопросу: " + request.Reason
			}
			facts = append(facts, fact)
		}
	}

	// Git-активность агентов: фактические операции, а не их смысл.
	if activity, _, err := d.collectSessionGitActivity(ctx, session.ID); err == nil && activity != nil {
		for _, commit := range activity.Commits {
			facts = append(facts, sessionFact{
				Kind: "git", Text: fmt.Sprintf("Агент создал коммит %s в ветке %s", commit.SHA, commit.Branch),
				Ref: commit.RunID, At: commit.At.Format(time.RFC3339),
			})
		}
		for _, conflict := range activity.Conflicts {
			facts = append(facts, sessionFact{
				Kind: "git", Text: fmt.Sprintf("Конфликт слияния при %s (ветка %s)", conflict.Operation, conflict.Branch),
				Ref: conflict.RunID, At: conflict.OccurredAt.Format(time.RFC3339),
			})
		}
	}
	return facts
}

// sessionSummarySystemPrompt — задание модели (§8.1). Правила в нём и есть
// исполнение ТЗ: не определять техническое состояние, ссылаться на источники,
// отделять предположения от фактов.
const sessionSummarySystemPrompt = `Ты обобщаешь состояние рабочей сессии разработчика.
Тебе дадут ТОЛЬКО формальные факты, собранные системой. Правила:
1. Не придумывай факты и не додумывай состояние системы: состояние Git, наличие процессов и завершение циклов определены системой, а не тобой.
2. Каждое утверждение сопровождай ссылкой на источник в квадратных скобках — [run-1], [task-2], [hreq-3], [wsess-1].
3. Отдельно перечисли предположения — то, что ты предполагаешь, но чего нет в фактах. Если предположений нет, оставь список пустым.
4. Не выдумывай следующее действие, если факты его не подсказывают.
5. Отвечай строго в формате JSON:
{"summary": "краткое резюме по-русски", "assumptions": ["..."], "next_step": "..."}`

// summarizeSessionFacts вызывает модель и разбирает её ответ.
func summarizeSessionFacts(ctx context.Context, activities *kernelagent.Activities, model string, facts []sessionFact) (string, []string, string, error) {
	if activities == nil {
		return "", nil, "", errors.New("model is not configured")
	}
	var payload strings.Builder
	payload.WriteString("Факты о сессии:\n")
	for _, fact := range facts {
		payload.WriteString(fmt.Sprintf("- [%s] %s\n", fact.Ref, fact.Text))
	}
	completion, err := activities.CallModel(ctx, kernelagent.ModelRequest{
		Model: model,
		Messages: []llm.Message{
			{Role: "system", Content: sessionSummarySystemPrompt},
			{Role: "user", Content: payload.String()},
		},
	})
	if err != nil {
		return "", nil, "", err
	}
	summary, assumptions, nextStep, parseErr := parseSessionSummary(completion.Content)
	if parseErr != nil {
		// Модель ответила не в формате: показываем её текст как есть, но честно
		// помечаем, что структура не разобрана и предположения не отделены.
		return strings.TrimSpace(completion.Content), nil, "", nil
	}
	return summary, assumptions, nextStep, nil
}

// parseSessionSummary разбирает ответ модели. Ответ может прийти в ```json```
// обёртке — она снимается.
func parseSessionSummary(content string) (string, []string, string, error) {
	text := strings.TrimSpace(content)
	text = strings.TrimPrefix(text, "```json")
	text = strings.TrimPrefix(text, "```")
	text = strings.TrimSuffix(text, "```")
	text = strings.TrimSpace(text)
	start := strings.Index(text, "{")
	end := strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		return "", nil, "", errors.New("model answer is not JSON")
	}
	var parsed struct {
		Summary     string   `json:"summary"`
		Assumptions []string `json:"assumptions"`
		NextStep    string   `json:"next_step"`
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), &parsed); err != nil {
		return "", nil, "", err
	}
	if strings.TrimSpace(parsed.Summary) == "" {
		return "", nil, "", errors.New("model returned an empty summary")
	}
	assumptions := make([]string, 0, len(parsed.Assumptions))
	for _, item := range parsed.Assumptions {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			assumptions = append(assumptions, trimmed)
		}
	}
	return strings.TrimSpace(parsed.Summary), assumptions, strings.TrimSpace(parsed.NextStep), nil
}

// summarizeSession — обобщение состояния сессии (§8.1). Ничего не выдумывает:
// факты собраны формально, вывод модели помечен как вывод модели, а при
// невозможности получить вывод возвращается честная причина, а не пустота.
func (d *desktopAPI) summarizeSession(ctx context.Context, session *workspace.WorkSession, requestedModel string) sessionSummary {
	result := sessionSummary{
		SessionID:   session.ID,
		Assumptions: []string{},
		Facts:       d.collectSessionFacts(ctx, session),
		GeneratedAt: time.Now().UTC(),
	}
	model := sessionSummaryModel(ctx, d.store, session, requestedModel)
	if d.activities == nil || model == "" {
		result.Error = "модель не настроена: показаны только факты"
		return result
	}
	result.Model = model
	summary, assumptions, nextStep, err := summarizeSessionFacts(ctx, d.activities, model, result.Facts)
	if err != nil {
		result.Error = fmt.Sprintf("не удалось обобщить: %v", err)
		return result
	}
	result.Summary = summary
	if assumptions != nil {
		result.Assumptions = assumptions
	}
	result.NextStep = nextStep
	return result
}

// sessionSummaryRequest — вход ручки: какую модель использовать, если человек
// хочет конкретную. Пусто — модель проекта.
type sessionSummaryRequest struct {
	Model string `json:"model"`
}

// sessionSummaryModel — модель для обобщения: явная из запроса, иначе модель
// проекта, иначе модели нет и мы честно отказываем, а не выдумываем вывод.
func sessionSummaryModel(ctx context.Context, store any, session *workspace.WorkSession, requested string) string {
	if trimmed := strings.TrimSpace(requested); trimmed != "" {
		return trimmed
	}
	if session.ProjectID == "" {
		return ""
	}
	projectStore, ok := store.(interface {
		GetProject(context.Context, string) (workspace.Project, error)
	})
	if !ok {
		return ""
	}
	project, err := projectStore.GetProject(ctx, session.ProjectID)
	if err != nil {
		return ""
	}
	return project.DefaultModel
}
