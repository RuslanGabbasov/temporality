package main

// Изменения других участников команды в сессии (§4.1, §13 «Восстановление»).
// Отбор — чистая логика поверх событий журнала, поэтому проверяется без
// самого журнала.

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

func humanEvent(id string, at time.Time, actorID, eventType, runID, taskID string, data map[string]any) observation.Event {
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    id,
		OccurredAt: at,
		Source:     observation.Source{ID: "desktop", Integration: "desktop", Version: "1"},
		Context: observation.Context{
			Project: "omni", Run: runID, Task: taskID,
			Actor: observation.Actor{ID: actorID, Type: "human"},
		},
		Type: eventType,
		Data: data,
	}
}

func TestFilterMemberChanges(t *testing.T) {
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	session := &workspace.WorkSession{
		ID:        "wsess-sync",
		ProjectID: "omni",
		Links: []workspace.SessionLink{
			{SessionID: "wsess-sync", Kind: "run", RefID: "run-1"},
			{SessionID: "wsess-sync", Kind: "task", RefID: "task-1"},
		},
	}
	events := []observation.Event{
		// Коллега изменил задачу сессии — это видно.
		humanEvent("e1", base.Add(2*time.Minute), "maria", "task.updated", "", "task-1", nil),
		// Коллега работал над запуском сессии — тоже видно.
		humanEvent("e2", base.Add(3*time.Minute), "petr", "run.noted", "run-1", "", nil),
		// Свои действия в «изменениях других участников» не нужны.
		humanEvent("e3", base.Add(4*time.Minute), "me", "task.updated", "", "task-1", nil),
		// Агенты и система — не участники команды.
		agentEvent("e4", base.Add(5*time.Minute), "agent-1", "task.updated", "task-1"),
		// Чужая задача того же проекта к сессии не относится.
		humanEvent("e5", base.Add(6*time.Minute), "anna", "task.updated", "", "task-999", nil),
		// Событие до последнего посещения не показывается.
		humanEvent("e6", base.Add(-time.Hour), "maria", "task.updated", "", "task-1", nil),
	}

	since := base
	changes := filterMemberChanges(events, session, memberChangesQuery{Since: since.Format(time.RFC3339), ViewerID: "me"})

	require.Len(t, changes, 2, "видны чужие действия в этой сессии после последнего посещения")
	require.Equal(t, "maria", changes[0].Actor)
	require.Equal(t, "изменил задачу", changes[0].Text)
	require.Equal(t, "task-1", changes[0].Ref)
	require.Equal(t, "petr", changes[1].Actor)
	require.Equal(t, "работал над запуском", changes[1].Text)
	require.Equal(t, "run-1", changes[1].RunID)
}

// Явная отметка session_id связывает событие с сессией, даже если оно не про
// её запуск и не про её work item.
func TestFilterMemberChangesByExplicitSessionMark(t *testing.T) {
	base := time.Now().UTC()
	session := &workspace.WorkSession{ID: "wsess-sync"}
	event := humanEvent("e1", base, "maria", "artifact.reviewed", "", "", map[string]any{"session_id": "wsess-sync"})

	changes := filterMemberChanges([]observation.Event{event}, session, memberChangesQuery{ViewerID: "me"})

	require.Len(t, changes, 1)
	require.Equal(t, "работал с результатом", changes[0].Text)
}

// Пустой since и мусор в нём означают «без ограничения по времени», а не
// «ничего не показывать».
func TestFilterMemberChangesWithoutSince(t *testing.T) {
	session := &workspace.WorkSession{ID: "wsess-sync", Links: []workspace.SessionLink{{SessionID: "wsess-sync", Kind: "task", RefID: "task-1"}}}
	event := humanEvent("e1", time.Now().UTC().Add(-24*time.Hour), "maria", "task.updated", "", "task-1", nil)

	require.Len(t, filterMemberChanges([]observation.Event{event}, session, memberChangesQuery{ViewerID: "me"}), 1)
	require.Len(t, filterMemberChanges([]observation.Event{event}, session, memberChangesQuery{Since: "не дата", ViewerID: "me"}), 1)
}

func agentEvent(id string, at time.Time, actorID, eventType, taskID string) observation.Event {
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    id,
		OccurredAt: at,
		Source:     observation.Source{ID: "kernel", Integration: "agent-kernel", Version: "1"},
		Context: observation.Context{
			Project: "omni", Task: taskID,
			Actor: observation.Actor{ID: actorID, Type: "agent"},
		},
		Type: eventType,
	}
}
