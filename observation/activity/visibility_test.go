package activity

import (
	"testing"
	"time"
)

// Словарь visibility (docs/agent-observability.md §14: user|team|internal|
// restricted) и семантика доступа: restricted не показывается без права (как
// raw), team — уровень команды, internal — служебный шум.

func TestVisibilityDictionaryMatchesSpec(t *testing.T) {
	at := time.Now().UTC()
	for _, visibility := range []Visibility{VisibilityUser, VisibilityTeam, VisibilityInternal, VisibilityRestricted} {
		event := Normalize(journalEvent("evt-1", "run.started", at, "{}"), 1)
		event.Visibility = visibility
		if err := event.Validate(); err != nil {
			t.Fatalf("visibility %q должна проходить валидацию (§14): %v", visibility, err)
		}
	}
	// Обратная совместимость: debug принимается, но нормализуется в internal.
	debug := Normalize(journalEvent("evt-1", "run.started", at, "{}"), 1)
	debug.Visibility = VisibilityDebug
	if err := debug.Validate(); err != nil {
		t.Fatalf("устаревший debug принимается для совместимости: %v", err)
	}
	if got := NormalizeVisibility(VisibilityDebug); got != VisibilityInternal {
		t.Fatalf("NormalizeVisibility(debug) = %q, want internal", got)
	}
}

func TestNormalizeAppliesDeclaredVisibility(t *testing.T) {
	at := time.Now().UTC()
	// Заявление источника (data.visibility) читается, но сервер назначает
	// уровень сам (§14): неизвестное значение не открывает событие.
	cases := []struct {
		eventType string
		data      string
		want      Visibility
	}{
		{"vendor.thing.happened", `{"visibility":"team"}`, VisibilityTeam},
		{"vendor.thing.happened", `{"visibility":"restricted"}`, VisibilityRestricted},
		{"vendor.thing.happened", `{"visibility":"debug"}`, VisibilityInternal},
		{"vendor.thing.happened", `{"visibility":"nonsense"}`, VisibilityInternal},
		{"vendor.thing.happened", `{}`, VisibilityUser},
		// Служебный шум остаётся internal, даже если источник просит user…
		{"storage.snapshot", `{"visibility":"user"}`, VisibilityInternal},
		// …и не расширяется до уровня шире служебного.
		{"storage.snapshot", `{"visibility":"restricted"}`, VisibilityRestricted},
	}
	for i, testCase := range cases {
		event := Normalize(journalEvent("evt-"+string(rune('a'+i)), testCase.eventType, at, testCase.data), i+1)
		if event.Visibility != testCase.want {
			t.Fatalf("%s %s: visibility = %q, want %q", testCase.eventType, testCase.data, event.Visibility, testCase.want)
		}
	}
}

func TestVisibleToAndFilterVisibleHonourClearance(t *testing.T) {
	at := time.Now().UTC()
	events := []Event{
		{EventID: "u", RunID: "run-1", Timestamp: at, Type: RunStarted, Source: "harness", Visibility: VisibilityUser},
		{EventID: "t", RunID: "run-1", Timestamp: at, Type: RunUpdated, Source: "harness", Visibility: VisibilityTeam},
		{EventID: "i", RunID: "run-1", Timestamp: at, Type: "storage.snapshot", Source: "harness", Visibility: VisibilityInternal},
		{EventID: "r", RunID: "run-1", Timestamp: at, Type: "vendor.thing", Source: "harness", Visibility: VisibilityRestricted},
		{EventID: "d", RunID: "run-1", Timestamp: at, Type: "vendor.thing", Source: "harness", Visibility: VisibilityDebug},
	}
	// Обычный читатель: user и team (командная модель отсутствует — team
	// показывается в пределах ACL рана).
	if got := ids(FilterVisible(events, ClearanceUser)); len(got) != 2 || got[0] != "u" || got[1] != "t" {
		t.Fatalf("ClearanceUser = %v, want [u t]", got)
	}
	// Служебные представления: + internal (устаревший debug читается как
	// internal), restricted скрыто.
	if got := ids(FilterVisible(events, ClearanceInternal)); len(got) != 4 || got[2] != "i" || got[3] != "d" {
		t.Fatalf("ClearanceInternal = %v, want [u t i d]", got)
	}
	// Спецполномочия (§14): всё, включая restricted.
	if got := ids(FilterVisible(events, ClearanceRestricted)); len(got) != 5 {
		t.Fatalf("ClearanceRestricted = %v, want все 5", got)
	}
}

func ids(events []Event) []string {
	out := make([]string, 0, len(events))
	for _, event := range events {
		out = append(out, event.EventID)
	}
	return out
}
