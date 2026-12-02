package main

// Pure tests for the supervisor analysis engine: the proposal sanitizer
// (strict parse, caps, vocabulary folding) and the deterministic dedupe —
// both run without an LLM and without a store.

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

func TestSanitizeWorkProposalParsesModelAnswer(t *testing.T) {
	classification, proposal, err := sanitizeWorkProposal("```json\n" + `{
		"classification": "task",
		"task": {"title": "Разобрать производительность базы знаний",
		         "description": "найти узкое место", "intent": "ускорить выдачу",
		         "priority": "high", "deadline": "2026-12-05", "deadline_type": "target",
		         "estimated_minutes": 120, "tags": ["база-знаний", "perf"],
		         "project_id": "p-1", "saga_id": "s-1"},
		"fields": [{"field": "deadline", "value": "2026-12-05", "source": "user",
		            "confidence": "high", "justification": "срок назван пользователем",
		            "needs_confirmation": false}],
		"links": {"project_id": "p-1", "project_reason": "упомянута база знаний",
		          "duplicates": [{"task_id": "task-1", "title": "Похожая", "reason": "похожий заголовок"}],
		          "participants": [{"user_id": "writer", "name": "Мария", "role": "reviewer",
		                            "reason": "вела тему", "confidence": "medium"}]},
		"question": ""
	}` + "\n```")
	require.NoError(t, err)
	require.Equal(t, "task", classification)
	require.Equal(t, "Разобрать производительность базы знаний", proposal.Task.Title)
	require.Equal(t, "high", proposal.Task.Priority)
	require.Equal(t, "2026-12-05T18:00:00Z", proposal.Task.Deadline, "date-only deadlines mean 18:00 UTC")
	require.Equal(t, "target", proposal.Task.DeadlineType)
	require.Equal(t, 120, *proposal.Task.EstimatedMinutes)
	require.Len(t, proposal.Fields, 1)
	require.Equal(t, "user", proposal.Fields[0].Source)
	require.Equal(t, "p-1", proposal.Links.ProjectID)
	require.Len(t, proposal.Links.Duplicates, 1)
	require.Len(t, proposal.Links.Participants, 1)
	require.Equal(t, "reviewer", proposal.Links.Participants[0].Role)
}

func TestSanitizeWorkProposalSuggestedStaysSuggested(t *testing.T) {
	// Explicitly suggested → suggested; no type at all → suggested, never an
	// invented obligation (§4.1 «Типы сроков»).
	_, proposal, err := sanitizeWorkProposal(`{"classification":"reminder",
		"task":{"title":"Подумать о миграции","deadline":"2026-12-05T10:00:00Z","deadline_type":"suggested"}}`)
	require.NoError(t, err)
	require.Equal(t, "suggested", proposal.Task.DeadlineType)

	_, proposal, err = sanitizeWorkProposal(`{"classification":"reminder",
		"task":{"title":"Подумать о миграции","deadline":"2026-12-05T10:00:00Z"}}`)
	require.NoError(t, err)
	require.Equal(t, "suggested", proposal.Task.DeadlineType)

	_, proposal, err = sanitizeWorkProposal(`{"classification":"reminder",
		"task":{"title":"Без срока"}}`)
	require.NoError(t, err)
	require.Equal(t, "none", proposal.Task.DeadlineType)
}

func TestSanitizeWorkProposalMalformedIsError(t *testing.T) {
	for _, answer := range []string{
		"",
		"не json вовсе",
		"{\"task\": {",
		"[]",
		`{"task":{"title":"x","deadline":"когда-нибудь"}}`, // invalid deadline → strict error
	} {
		classification, proposal, err := sanitizeWorkProposal(answer)
		require.Error(t, err, answer)
		require.Nil(t, proposal)
		require.Empty(t, classification)
	}
}

func TestSanitizeWorkProposalCaps(t *testing.T) {
	long := strings.Repeat("ю", 500)
	classification, proposal, err := sanitizeWorkProposal(`{
		"classification": "хз что",
		"task": {"title": "` + strings.Repeat("я", 500) + `",
		         "description": "` + strings.Repeat("д", 5000) + `",
		         "estimated_minutes": -7,
		         "tags": ["` + strings.Repeat("т", 100) + `", "a", "a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"],
		         "priority": "сверхвысокий"},
		"fields": [{"field": "` + long + `", "value": "` + long + `", "source": "выдумка", "confidence": "абсолютно"}],
		"links": {"participants": [{"user_id": "writer", "role": "сверх-эксперт", "confidence": "?"}]},
		"question": "` + long + `"
	}`)
	require.NoError(t, err)
	require.Equal(t, "info", classification, "unknown classification folds to info, never an obligation")
	require.Len(t, []rune(proposal.Task.Title), workCapTitle)
	require.Len(t, []rune(proposal.Task.Description), workCapDescription)
	require.Nil(t, proposal.Task.EstimatedMinutes, "negative estimates are dropped")
	require.Len(t, proposal.Task.Tags, workCapTags)
	for _, tag := range proposal.Task.Tags {
		require.LessOrEqual(t, len([]rune(tag)), workCapTag)
	}
	require.Equal(t, "medium", proposal.Task.Priority, "unknown priority folds to medium")
	require.Len(t, proposal.Fields, 1)
	require.Equal(t, "model", proposal.Fields[0].Source, "unknown source folds to model")
	require.Equal(t, "low", proposal.Fields[0].Confidence, "unknown confidence folds to low")
	require.Equal(t, "contributor", proposal.Links.Participants[0].Role)
	require.Len(t, []rune(proposal.Question), workCapQuestion)
}

func TestWorkOSTitleMatch(t *testing.T) {
	score, ok := workOSTitleMatch("Разобрать производительность базы знаний", "разобраться с производительностью базы знаний!")
	require.True(t, ok)
	require.GreaterOrEqual(t, score, 0.5)

	score, ok = workOSTitleMatch("Написать отчёт по продажам", "Починить тесты сборки")
	require.False(t, ok)
	require.Less(t, score, 0.5)

	// Containment counts even below the Jaccard threshold.
	_, ok = workOSTitleMatch("Отчёт", "Годовой отчёт по продажам за 2026")
	require.True(t, ok)

	_, ok = workOSTitleMatch("", "Что-то")
	require.False(t, ok)
}

func TestWorkOSApplyDedupeDeterministic(t *testing.T) {
	candidates := []workspace.WorkTask{
		{ID: "task-1", Title: "Разобрать производительность базы знаний", Status: "ready"},
		{ID: "task-2", Title: "Совсем другое дело", Status: "ready"},
	}

	// Near-identical titles → dedupe_task_id and a Russian reason.
	p := &WorkProposal{Task: WorkProposalTask{Title: "разобраться с производительностью базы знаний"}}
	workOSApplyDedupe(p, candidates)
	require.Equal(t, "task-1", p.DedupeTaskID)
	require.Len(t, p.Links.Duplicates, 1)
	require.NotEmpty(t, p.Links.Duplicates[0].Reason)

	// Unrelated titles → no dedupe at all.
	p = &WorkProposal{Task: WorkProposalTask{Title: "Купить билеты в отпуск"}}
	workOSApplyDedupe(p, candidates)
	require.Empty(t, p.DedupeTaskID)
	require.Empty(t, p.Links.Duplicates)

	// Deterministic wins over the model on conflicts; unknown model ids are
	// never trusted.
	p = &WorkProposal{
		Task:         WorkProposalTask{Title: "разобраться с производительностью базы знаний"},
		DedupeTaskID: "task-unknown",
		Links: WorkProposalLinks{Duplicates: []WorkProposalDuplicate{
			{TaskID: "task-1", Title: "модель думает иначе", Reason: "модельная причина"},
			{TaskID: "task-unknown", Title: "нет такой", Reason: "выдумка"},
		}},
	}
	workOSApplyDedupe(p, candidates)
	require.Equal(t, "task-1", p.DedupeTaskID)
	require.Equal(t, "task-1", p.Links.Duplicates[0].TaskID)
	require.NotEqual(t, "модельная причина", p.Links.Duplicates[0].Reason, "deterministic entry wins")
	require.Len(t, p.Links.Duplicates, 2)
	require.Equal(t, "task-unknown", p.Links.Duplicates[1].TaskID)

	// A model-only id that names a real task survives when deterministic
	// finds nothing.
	p = &WorkProposal{Task: WorkProposalTask{Title: "Ничего похожего"}, DedupeTaskID: "task-2"}
	workOSApplyDedupe(p, candidates)
	require.Equal(t, "task-2", p.DedupeTaskID)
}

func TestEnsureWorkProposalFieldsBackfills(t *testing.T) {
	est := 45
	p := &WorkProposal{
		Task: WorkProposalTask{Title: "Задача", Priority: "high", EstimatedMinutes: &est},
		Fields: []WorkProposalField{{Field: "title", Value: "Задача",
			Source: "user", Confidence: "high", Justification: "названо явно"}},
	}
	ensureWorkProposalFields(p)
	fields := map[string]WorkProposalField{}
	for _, f := range p.Fields {
		fields[f.Field] = f
	}
	require.Equal(t, "user", fields["title"].Source)
	require.False(t, fields["title"].NeedsConfirmation)
	require.Equal(t, "low", fields["priority"].Confidence)
	require.True(t, fields["priority"].NeedsConfirmation)
	require.Contains(t, fields, "estimated_minutes")
	require.NotContains(t, fields, "deadline", "absent attributes are never invented")
}

func TestMergeWorkClarificationsKeepsHistory(t *testing.T) {
	old := []WorkProposalClarification{{Question: "Срок?", Answer: "пятница"}}
	fresh := []WorkProposalClarification{
		{Question: "Срок?", Answer: "пятница"},
		{Question: "Приоритет?", Answer: "высокий"},
	}
	merged := mergeWorkClarifications(old, fresh)
	require.Len(t, merged, 2)
	require.Equal(t, "Приоритет?", merged[1].Question)
}

// One message, several commitments (redesign §4.3): the model answers with
// items[], each element carrying its own classification and proposal.
func TestSanitizeWorkProposalsSplit(t *testing.T) {
	items, err := sanitizeWorkProposals(`{"classification":"task","items":[
		{"task":{"title":"Закончить концепцию Personal Work OS","priority":"high"},
		 "fields":[{"field":"title","value":"Закончить концепцию Personal Work OS","source":"user","confidence":"high","justification":"названо"}]},
		{"classification":"idea","task":{"title":"Согласовать сроки с командой"},
		 "fields":[{"field":"title","value":"Согласовать сроки с командой","source":"user","confidence":"high","justification":"названо"}]},
		{"task":{"title":"   "},"fields":[]}
	]}`)
	require.NoError(t, err)
	require.Len(t, items, 2, "a title-less element is a stray fragment, not a commitment")
	require.Equal(t, "task", items[0].Classification, "inherits the answer-level classification")
	require.Equal(t, "idea", items[1].Classification, "an element's own classification wins")
	require.Equal(t, "Закончить концепцию Personal Work OS", items[0].Proposal.Task.Title)
	require.Equal(t, "Согласовать сроки с командой", items[1].Proposal.Task.Title)

	// The legacy single shape is the one-element form.
	single, err := sanitizeWorkProposals(`{"classification":"task","task":{"title":"Одна задача"},"fields":[]}`)
	require.NoError(t, err)
	require.Len(t, single, 1)
	require.Equal(t, "Одна задача", single[0].Proposal.Task.Title)

	// A bad element is reported by index so the log says which one.
	_, err = sanitizeWorkProposals(`{"items":[{"task":{"title":"A"}},{"task":{"title":"B","deadline":"not-a-date"}}]}`)
	require.Error(t, err)
	require.Contains(t, err.Error(), "items[1]")

	// Only unusable elements → nothing to show.
	_, err = sanitizeWorkProposals(`{"items":[{"task":{"title":""}}]}`)
	require.Error(t, err)
}
