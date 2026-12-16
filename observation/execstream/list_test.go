package execstream

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
)

// journalFake — фейк журнала (workspace.Store.ListDesktopEvents): строки
// упорядочены кортеж-курсором, after — строго «после», types — точные имена.
type journalFake struct {
	rows []observation.Event
}

func (f *journalFake) ListDesktopEvents(_ context.Context, after [4]string, types []string, limit int) ([]observation.Event, error) {
	ordered := append([]observation.Event{}, f.rows...)
	for i := 0; i < len(ordered); i++ {
		for j := i + 1; j < len(ordered); j++ {
			if tupleLess(rowTuple(ordered[j]), rowTuple(ordered[i])) {
				ordered[i], ordered[j] = ordered[j], ordered[i]
			}
		}
	}
	out := []observation.Event{}
	for _, row := range ordered {
		if after != ([4]string{}) && !tupleLess(after, rowTuple(row)) {
			continue
		}
		if len(types) > 0 {
			matched := false
			for _, want := range types {
				if row.Type == want {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, row)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out, nil
}

func tupleLess(a, b [4]string) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func journalRow(eventType, runID, targetID, operationID string, at time.Time) observation.Event {
	event := OperationRequested(at, OperationContext{
		OperationID: operationID,
		RunID:       runID,
		TargetID:    targetID,
		Actor:       Actor{Type: "agent", ID: "agent-1"},
	}, nil)
	event.EventType = eventType
	event.EventID = EventID(eventType, operationID, at)
	observed, err := event.ToObservation(at)
	if err != nil {
		panic(err)
	}
	return observed
}

// Фильтры корреляции (§15.3): run/target/workspace/mandate/session/operation,
// type и since не смешивают события разных операций.
func TestListFilters(t *testing.T) {
	base := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	journal := &journalFake{rows: []observation.Event{
		journalRow(TypeOperationStarted, "run-1", "target-1", "op-1", base),
		journalRow(TypeOperationCompleted, "run-1", "target-1", "op-1", base.Add(time.Minute)),
		journalRow(TypeOperationStarted, "run-2", "target-2", "op-2", base.Add(2*time.Minute)),
		journalRow(TypeOperationDenied, "run-2", "target-2", "op-3", base.Add(3*time.Minute)),
	}}

	page, err := List(context.Background(), journal, Query{RunID: "run-1"})
	require.NoError(t, err)
	require.Len(t, page.Events, 2)
	for _, event := range page.Events {
		require.Equal(t, "run-1", event.Correlation.RunID)
	}

	page, err = List(context.Background(), journal, Query{TargetID: "target-2", OperationID: "op-3"})
	require.NoError(t, err)
	require.Len(t, page.Events, 1)
	require.Equal(t, TypeOperationDenied, page.Events[0].EventType)

	page, err = List(context.Background(), journal, Query{Type: TypeOperationStarted})
	require.NoError(t, err)
	require.Len(t, page.Events, 2)

	since := base.Add(2 * time.Minute)
	page, err = List(context.Background(), journal, Query{Since: &since})
	require.NoError(t, err)
	require.Len(t, page.Events, 2)

	// Фильтр по мандату/сессии — через корреляцию, не через текст payload.
	page, err = List(context.Background(), journal, Query{MandateID: "op-3"})
	require.NoError(t, err)
	require.Len(t, page.Events, 0)
}

// Курсорная пагинация (§15.4): страница за страницей без пропусков и
// повторов, next_cursor выставляется только при наличии продолжения.
func TestListCursorPagination(t *testing.T) {
	base := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	journal := &journalFake{}
	for i := 0; i < 5; i++ {
		journal.rows = append(journal.rows,
			journalRow(TypeOperationStarted, "run-1", "target-1", "op-"+string(rune('a'+i)), base.Add(time.Duration(i)*time.Second)))
	}

	var seen []string
	cursor := ""
	for pages := 0; ; pages++ {
		require.Less(t, pages, 5, "pagination must terminate")
		page, err := List(context.Background(), journal, Query{Limit: 2, Cursor: cursor})
		require.NoError(t, err)
		for _, event := range page.Events {
			seen = append(seen, event.Correlation.OperationID)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	require.Equal(t, []string{"op-a", "op-b", "op-c", "op-d", "op-e"}, seen)

	// Невалидный курсор — ошибка, а не тихое чтение с начала.
	_, err := List(context.Background(), journal, Query{Cursor: "not-a-cursor"})
	require.Error(t, err)
}

// Видимость проектов (правило desktop-канала): событие без project видно всем,
// событие с project — только в рамках разрешённых.
func TestListProjectVisibility(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	row := journalRow(TypeOperationStarted, "run-1", "target-1", "op-1", base)
	row.Context.Project = "proj-secret"
	journal := &journalFake{rows: []observation.Event{row}}

	page, err := List(context.Background(), journal, Query{AllowedProjects: map[string]bool{"proj-public": true}})
	require.NoError(t, err)
	require.Len(t, page.Events, 0)

	page, err = List(context.Background(), journal, Query{AllowedProjects: map[string]bool{"proj-secret": true}})
	require.NoError(t, err)
	require.Len(t, page.Events, 1)
}
