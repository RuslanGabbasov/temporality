package main

// Смысловое обобщение состояния сессии моделью (docs/worksession-improvments.md
// §8.1). Модель не источник истины: здесь проверяется то, что от неё требуется
// — разбор ответа, отделение предположений от фактов и честный отказ вместо
// выдуманного вывода.

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

func TestParseSessionSummary(t *testing.T) {
	parsed, err := parseSessionSummary(`{"summary":"Агент довёл синхронизацию до конца.","assumptions":["тесты прошли локально"],"next_step":"проверить результат"}`)
	require.NoError(t, err)
	require.Equal(t, "Агент довёл синхронизацию до конца.", parsed.Summary)
	require.Equal(t, []string{"тесты прошли локально"}, parsed.Assumptions)
	require.Equal(t, "проверить результат", parsed.NextStep)
}

// Классификация событий, существенные изменения, причины проблем и
// следующие действия (§8.1) разбираются и чистятся от мусора.
func TestParseSessionSummaryClassificationAndSuggestions(t *testing.T) {
	parsed, err := parseSessionSummary(`{
		"summary":"Синхронизация готова",
		"significant":[{"text":"агент завершил работу","ref":"run-1"}],
		"problems":[{"text":"тесты падали из-за таймаута","ref":"run-2"}],
		"classification":[
			{"ref":"run-1","text":"запуск завершён","class":"significant"},
			{"ref":"run-3","text":"агент переключил ветку","class":"background"},
			{"ref":"run-2","text":"конфликт слияния","class":"problem"},
			{"ref":"run-4","text":"чужой класс","class":"выдуманный"},
			{"ref":"run-5","text":"   ","class":"significant"}
		],
		"next_steps":[{"text":"применить результат в рабочую копию","ref":"run-1"}]
	}`)
	require.NoError(t, err)
	require.Len(t, parsed.Significant, 1)
	require.Equal(t, "run-1", parsed.Significant[0].Ref)
	require.Len(t, parsed.Problems, 1)
	require.Contains(t, parsed.Problems[0].Text, "таймаута")
	// Чужой класс и пустой текст отброшены, значимые сохранены.
	require.Len(t, parsed.Classification, 3)
	require.Equal(t, "significant", parsed.Classification[0].Class)
	require.Equal(t, "problem", parsed.Classification[2].Class)
	require.Len(t, parsed.NextSteps, 1)
	require.Equal(t, "run-1", parsed.NextSteps[0].Ref)
}

// Ответ в ```json``` обёртке — обычное поведение моделей, его надо снять.
func TestParseSessionSummaryStripsCodeFence(t *testing.T) {
	parsed, err := parseSessionSummary("```json\n{\"summary\":\"Готово\",\"assumptions\":[],\"next_step\":\"\"}\n```")
	require.NoError(t, err)
	require.Equal(t, "Готово", parsed.Summary)
	require.Empty(t, parsed.Assumptions)
	require.Empty(t, parsed.NextStep)
}

// Мусор вместо JSON — не повод выдумывать структуру.
func TestParseSessionSummaryRejectsGarbage(t *testing.T) {
	_, err := parseSessionSummary("не могу ответить")
	require.Error(t, err)

	_, err = parseSessionSummary(`{"summary":"   "}`)
	require.Error(t, err, "пустое резюме не принимается за ответ")
}

// Задание модели содержит правила §8.1: не выдумывать состояние, ссылаться на
// источники, отделять предположения.
func TestSessionSummaryPromptCarriesTheRules(t *testing.T) {
	for _, rule := range []string{"Не придумывай факты", "ссылкой на источник", "предположения", "состояние Git"} {
		require.True(t, strings.Contains(sessionSummarySystemPrompt, rule), "правило %q обязано быть в задании модели", rule)
	}
}

// Без модели или без настроенной модели проекта обобщение честно отказывает, а
// не выдумывает текст. Факты при этом остаются.
func TestSummarizeSessionWithoutModelKeepsFacts(t *testing.T) {
	store := newFakeDesktopStore()
	session := &workspace.WorkSession{
		ID:        "wsess-1",
		Title:     "Синхронизация",
		ProjectID: "omni",
		Links:     []workspace.SessionLink{{SessionID: "wsess-1", Kind: "run", RefID: "run-1"}},
	}
	store.sessions[session.ID] = session
	store.projects["omni"] = &workspace.WorkProject{ID: "omni", Name: "Omni"}

	d := &desktopAPI{store: store}
	result := d.summarizeSession(context.Background(), session, "")

	require.NotEmpty(t, result.Error, "без модели обязан быть честный отказ, а не пустой вывод")
	require.Empty(t, result.Summary)
	require.NotEmpty(t, result.Facts, "формальные факты доступны и без модели")
	require.Equal(t, "wsess-1", result.SessionID)
	require.False(t, result.GeneratedAt.IsZero())
}

// Модель проекта подставляется, когда человек не попросил конкретную.
func TestSessionSummaryModelResolution(t *testing.T) {
	store := newFakeWorkOSStore()
	store.projects["omni"] = &workspace.WorkProject{ID: "omni", Name: "Omni"}
	session := &workspace.WorkSession{ID: "wsess-1", ProjectID: "omni"}

	// Явная модель важнее модели проекта.
	require.Equal(t, "gpt-4o-mini", sessionSummaryModel(context.Background(), store, session, "gpt-4o-mini"))
	// Модель проекта по умолчанию пуста в фейке — значит честно пусто.
	require.Empty(t, sessionSummaryModel(context.Background(), store, session, ""))
	// Сессия без проекта не выдумывает модель.
	require.Empty(t, sessionSummaryModel(context.Background(), store, &workspace.WorkSession{ID: "wsess-2"}, ""))
}
