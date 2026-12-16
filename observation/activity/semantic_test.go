package activity

import (
	"testing"
	"time"

	"github.com/temporality-project/temporality/observation"
)

// Семантическая обработка (docs/agent-observability.md §5): унификация
// категорий (§5.1), источники описаний и приоритет фактических событий над
// заявлениями (§5.2).

func TestUnifyCategoryMapsSynonymsAndPassesUnknown(t *testing.T) {
	cases := map[string]string{
		"planning":     CategoryPlanning,
		"plan":         CategoryPlanning,
		"coding":       CategoryExecution,
		"TESTING":      "TESTING", // регистр значим — словарь расширяем, не переписываем
		"testing":      CategoryValidation,
		"reasoning":    CategoryAnalysis,
		"done":         CategoryCompleted,
		"custom-thing": "custom-thing",
		"":             "",
	}
	for input, want := range cases {
		if got := UnifyCategory(input); got != want {
			t.Fatalf("UnifyCategory(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestSemanticCategoryUnifiesEventTypes(t *testing.T) {
	cases := map[string]string{
		PlanStepStarted:       CategoryExecution,
		ToolFailed:            CategoryExecution,
		HumanInputRequired:    CategoryWaiting,
		HealthAnomalyDetected: CategoryRecovery,
		RunCompleted:          CategoryCompleted,
		// Расширяемый словарь: префиксный фолбэк не теряет событие.
		"tool.custom_thing":     CategoryExecution,
		"vendor.thing.happened": "",
	}
	for eventType, want := range cases {
		if got := SemanticCategory(eventType); got != want {
			t.Fatalf("SemanticCategory(%q) = %q, want %q", eventType, got, want)
		}
	}
}

func TestNormalizeAssignsActivitySourceAndCategory(t *testing.T) {
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	// Аннотация модели: заявление об успехе, категория-синоним сводится к канону.
	claim := Normalize(journalEvent("evt-1", "model.completed", at,
		`{"activity":{"id":"act-1","category":"testing","label":"Тесты пройдены","status":"completed"}}`), 1)
	if claim.Activity == nil {
		t.Fatal("annotation must survive normalization")
	}
	if claim.Activity.Source != SourceModel {
		t.Fatalf("model annotation source = %q, want %q", claim.Activity.Source, SourceModel)
	}
	if claim.Activity.Category != CategoryValidation {
		t.Fatalf("category = %q, want %q (unified synonym)", claim.Activity.Category, CategoryValidation)
	}

	// Явный источник аннотации главнее вывода по типу события (§5.2).
	declared := Normalize(journalEvent("evt-2", "tool.completed", at,
		`{"activity":{"id":"act-2","label":"Проверка завершена","status":"completed","source":"validator"}}`), 2)
	if declared.Activity.Source != SourceValidator {
		t.Fatalf("declared source = %q, want %q", declared.Activity.Source, SourceValidator)
	}

	// Событие без аннотации получает категорию из фактической семантики.
	bare := Normalize(journalEvent("evt-3", "human.requested", at, `{"question":"?"}`), 3)
	if bare.Activity != nil {
		t.Fatalf("no annotation expected, got %+v", bare.Activity)
	}
}

// TestFoldFactFailureOverridesSuccessClaim — §5.2: если модель сообщает
// «Тесты пройдены», а runtime — exit code 1, снапшот обязан показывать
// ошибку; подтверждение — факт отказа в evidence.
func TestFoldFactFailureOverridesSuccessClaim(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "activity.updated", base,
			`{"activity":{"id":"act-1","category":"validation","label":"Тесты пройдены","status":"completed"}}`),
		journalEvent("evt-2", "tool.failed", base.Add(time.Minute),
			`{"tool":"run_command","operation_id":"op-1","error":"exit code 1"}`),
	})
	snapshot := Fold(events)

	if snapshot.CurrentActivity == nil {
		t.Fatal("current activity expected")
	}
	if snapshot.CurrentActivity.Status != StatusFailed {
		t.Fatalf("status = %q, want %q (fact wins over claim)", snapshot.CurrentActivity.Status, StatusFailed)
	}
	if len(snapshot.CurrentActivity.Evidence) != 1 || snapshot.CurrentActivity.Evidence[0] != "evt-2" {
		t.Fatalf("evidence = %+v, want [evt-2]", snapshot.CurrentActivity.Evidence)
	}
}

// TestFoldFailureBeforeClaimIsNotAFactConflict — отказ ДО заявления не
// перечёркивает его: конфликт — только более поздний факт.
func TestFoldFailureBeforeClaimIsNotAFactConflict(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	events := NormalizeAll([]observation.Event{
		journalEvent("evt-1", "tool.failed", base,
			`{"tool":"run_command","operation_id":"op-1","error":"exit code 1"}`),
		journalEvent("evt-2", "activity.updated", base.Add(time.Minute),
			`{"activity":{"id":"act-1","category":"validation","label":"Тесты пройдены","status":"completed"}}`),
	})
	snapshot := Fold(events)

	if snapshot.CurrentActivity == nil || snapshot.CurrentActivity.Status != StatusCompleted {
		t.Fatalf("claim must stay completed, got %+v", snapshot.CurrentActivity)
	}
}
