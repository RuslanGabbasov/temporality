package main

// Git-активность агентов на уровне сессии (docs/worksession-improvments.md
// §6.4): что агент изменил, в какой рабочей копии, в какой ветке, какие
// коммиты создал и где упёрся в конфликт. Разбор событий журнала — чистая
// логика, поэтому проверяется без самого журнала.

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
)

func gitEvent(id string, at time.Time, runID, eventType string, data map[string]any) observation.Event {
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    id,
		OccurredAt: at,
		Source:     observation.Source{ID: "desktop_connector", Integration: "desktop_connector", Version: "1"},
		Context:    observation.Context{Project: "omni", Run: runID},
		Type:       eventType,
		Data:       data,
	}
}

func TestBuildSessionGitActivity(t *testing.T) {
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	activity := &sessionGitActivity{SessionID: "wsess-sync"}
	events := []observation.Event{
		// Агент сделал коммит в ветке feature/sync и затронул два файла.
		gitEvent("e1", base.Add(2*time.Minute), "run-1", "git.commit_created", map[string]any{
			"git_command": "commit", "result": "success", "repository": "/Users/dev/Projects/temporality",
			"branch": "feature/sync", "commit_sha": "9f1c2ab", "author": "agent",
			"files": []any{"src/sync.rs", "src/state.rs"},
		}),
		// Затем агент переключился на main.
		gitEvent("e2", base.Add(5*time.Minute), "run-1", "git.checkout", map[string]any{
			"git_command": "checkout", "result": "success", "repository": "/Users/dev/Projects/temporality",
			"branch": "main",
		}),
		// Другой запуск — конфликт слияния: это работа, которую агент не
		// закончил сам.
		gitEvent("e3", base.Add(9*time.Minute), "run-2", "git.conflict", map[string]any{
			"git_command": "merge", "result": "conflict", "repository": "/Users/dev/Projects/temporality",
			"branch": "main", "files": []any{"src/state.rs"},
		}),
		// Чужой запуск в ту же сессию не попадает.
		gitEvent("e4", base.Add(11*time.Minute), "run-999", "git.commit_created", map[string]any{
			"git_command": "commit", "result": "success", "commit_sha": "deadbee",
		}),
	}

	buildSessionGitActivity(activity, events, []string{"run-1", "run-2"})

	require.Len(t, activity.Events, 3, "чужой запуск в активность сессии не попадает")
	require.Equal(t, "commit", activity.Events[0].Operation)
	require.Equal(t, "run-1", activity.Events[0].RunID)
	require.Equal(t, []string{"feature/sync", "main"}, activity.Branches)
	require.Equal(t, []string{"/Users/dev/Projects/temporality"}, activity.Repositories)
	require.Equal(t, []string{"src/sync.rs", "src/state.rs"}, activity.Files, "файлы без повторов")

	require.Len(t, activity.Commits, 1)
	require.Equal(t, "9f1c2ab", activity.Commits[0].SHA)
	require.Equal(t, "feature/sync", activity.Commits[0].Branch)
	require.Equal(t, "agent", activity.Commits[0].Author)
	require.Equal(t, "run-1", activity.Commits[0].RunID)

	require.Len(t, activity.Conflicts, 1, "конфликт виден отдельно — его разрешает человек")
	require.Equal(t, "merge", activity.Conflicts[0].Operation)
	require.Equal(t, "src/state.rs", activity.Conflicts[0].Files[0])
}

// Порядок событий — по времени факта, а не по порядку страниц журнала.
func TestBuildSessionGitActivityOrdersByTime(t *testing.T) {
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	activity := &sessionGitActivity{SessionID: "wsess-sync"}
	events := []observation.Event{
		gitEvent("late", base.Add(10*time.Minute), "run-1", "git.checkout", map[string]any{"git_command": "checkout", "result": "success"}),
		gitEvent("early", base, "run-1", "git.commit_created", map[string]any{"git_command": "commit", "result": "success", "commit_sha": "aaa1111"}),
	}

	buildSessionGitActivity(activity, events, []string{"run-1"})

	require.Equal(t, "aaa1111", activity.Commits[0].SHA)
	require.Equal(t, "commit", activity.Events[0].Operation, "сначала раннее событие")
	require.Equal(t, "checkout", activity.Events[1].Operation)
}

// Событие без git_command называет операцию типом события словаря.
func TestBuildSessionGitActivityFallsBackToEventType(t *testing.T) {
	activity := &sessionGitActivity{SessionID: "wsess-sync"}
	events := []observation.Event{
		gitEvent("e1", time.Now(), "run-1", "git.operation_failed", map[string]any{"result": "failed"}),
	}

	buildSessionGitActivity(activity, events, []string{"run-1"})

	require.Len(t, activity.Events, 1)
	require.Equal(t, "operation_failed", activity.Events[0].Operation)
	require.Equal(t, "failed", activity.Events[0].Result)
}

// Пустая активность — честно пустая, без выдуманных коммитов и веток.
func TestBuildSessionGitActivityEmpty(t *testing.T) {
	activity := &sessionGitActivity{SessionID: "wsess-empty"}
	buildSessionGitActivity(activity, nil, []string{"run-1"})
	require.Empty(t, activity.Events)
	require.Empty(t, activity.Commits)
	require.Empty(t, activity.Branches)
}
