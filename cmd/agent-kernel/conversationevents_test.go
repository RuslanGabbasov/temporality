package main

// Conversation runtime events must carry context.project (docs/
// conversational-runtime-refactoring.md §10.2). Every consumer of this
// vocabulary — the web «Запуски»/«Мой день» views, the project-scoped journal
// listings, the knowledge projection — filters by project, so an event
// without one is invisible to all of them. Живой случай 2026-12-28: в журнале
// omni лежало 23 настоящих task.started за день, и запрос с project=omni не
// возвращал ни одного — «не вижу ни одного запущенного рана».

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// recordingEventOutbox captures the events instead of journaling them.
type recordingEventOutbox struct {
	events []observation.Event
}

func (r *recordingEventOutbox) Enqueue(_ context.Context, event observation.Event) error {
	r.events = append(r.events, event)
	return nil
}

// The launcher's task.* events already knew the project and passed it as
// data.project_id — the envelope's context.project must be filled from the
// same value instead of staying empty.
func TestConversationRuntimeEventCarriesProjectInContext(t *testing.T) {
	outbox := &recordingEventOutbox{}
	emitConversationRuntimeEvent(context.Background(), outbox, taskStarted,
		"conv-1", "", "bgtask-abc", "bgtask-abc-run",
		map[string]any{"project_id": "omni", "title": "Починить сборку"})

	require.Len(t, outbox.events, 1)
	event := outbox.events[0]
	require.Equal(t, taskStarted, event.Type)
	require.Equal(t, "omni", event.Context.Project, "иначе событие невидимо для выборки по проекту")
	require.Equal(t, "bgtask-abc", event.Context.Task)
	require.Equal(t, "bgtask-abc-run", event.Context.Run)
	require.Equal(t, "conv-1", event.Data["conversation_id"])
	// data.project_id остаётся на месте: существующие читатели берут его оттуда.
	require.Equal(t, "omni", event.Data["project_id"])
	require.NoError(t, event.Validate())
}

// An explicit context.project wins over data.project_id, and a conversation
// without a bound project keeps a project-less event instead of inventing one.
func TestConversationEventProjectResolution(t *testing.T) {
	require.Equal(t, "alpha", conversationEventProject(map[string]any{"project_id": "alpha"}))
	require.Equal(t, "beta", conversationEventProject(map[string]any{"project_id": "alpha", "project": "beta"}))
	require.Equal(t, "alpha", conversationEventProject(map[string]any{"project_id": "  alpha  "}))
	require.Empty(t, conversationEventProject(map[string]any{}))
	require.Empty(t, conversationEventProject(nil))
	require.Empty(t, conversationEventProject(map[string]any{"project_id": ""}))
}

func TestConversationProjectIDFromMetadata(t *testing.T) {
	bound := workspace.Conversation{Metadata: json.RawMessage(`{"project_id":"omni"}`)}
	require.Equal(t, "omni", conversationProjectID(bound))

	personal := workspace.Conversation{Metadata: json.RawMessage(`{"external_execution":true}`)}
	require.Empty(t, conversationProjectID(personal), "личный разговор проекта не имеет")

	require.Empty(t, conversationProjectID(workspace.Conversation{}))
	require.Empty(t, conversationProjectID(workspace.Conversation{Metadata: json.RawMessage(`{broken`)}),
		"испорченные метаданные не повод падать")
}

// A turn event of a project-bound conversation is findable by project too —
// this is the half that was missing entirely: turn.started/completed/failed
// went out with no project at all.
func TestConversationTurnEventsCarryProject(t *testing.T) {
	conversation := workspace.Conversation{
		ID:       "conv-2",
		Metadata: json.RawMessage(`{"project_id":"omni"}`),
	}
	project := conversationProjectID(conversation)
	require.Equal(t, "omni", project)

	outbox := &recordingEventOutbox{}
	emitConversationRuntimeEvent(context.Background(), outbox, turnCompleted,
		conversation.ID, "turn-1", "", "token-key",
		map[string]any{"message_id": "msg-1", "project_id": project})

	require.Len(t, outbox.events, 1)
	require.Equal(t, "omni", outbox.events[0].Context.Project)
	require.Equal(t, "turn-1", outbox.events[0].Data["turn_id"])
	require.NoError(t, outbox.events[0].Validate())
}

// A nil outbox must stay a no-op, not a panic: telemetry never breaks a turn.
func TestConversationRuntimeEventWithoutOutbox(t *testing.T) {
	require.NotPanics(t, func() {
		emitConversationRuntimeEvent(context.Background(), nil, turnStarted, "conv", "turn", "", "run", map[string]any{"project_id": "omni"})
	})
}
