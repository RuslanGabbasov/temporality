package main

// Conversation runtime events (docs/conversational-runtime-refactoring.md
// §10.2, §15): the turn.* / task.* lifecycle vocabulary through the durable
// outbox — the observability projection of conversational execution and its
// background work. These events feed the admin surface and the metrics (§15:
// routing/escalation rates, task runtime health); they are NOT replayed into
// the model context (§10.3 — progress must not pollute the conversation
// history the Lead reads).

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/temporality-project/temporality/observation"
)

// conversationEventOutbox is the durable-outbox surface (the same one the
// saga lifecycle uses). The runtime asserts it off the store, so fakes and
// older stores simply skip telemetry.
type conversationEventOutbox interface {
	Enqueue(context.Context, observation.Event) error
}

// emitConversationRuntimeEvent journals one lifecycle transition. Telemetry
// is best-effort by design: a failed enqueue must never fail the turn or the
// launch it describes (the delivery pipeline has its own error logging).
//
// context.project is REQUIRED here even though the envelope allows it to be
// empty: every consumer of these events — the web «Запуски»/«Мой день» views,
// the project-scoped journal listings, the knowledge projection — filters by
// project (`project_id=$1` in observationFilterSQL). An event without a
// project is invisible to all of them, so launches that really happened read
// as «запусков нет» (живой случай 2026-12-28: в журнале лежало 23 настоящих
// task.started за день, и ни один не находился фильтром по проекту omni).
func emitConversationRuntimeEvent(ctx context.Context, outbox conversationEventOutbox, eventType, conversationID, turnID, taskID, runID string, extra map[string]any) {
	if outbox == nil {
		return
	}
	data := map[string]any{"conversation_id": conversationID}
	if turnID != "" {
		data["turn_id"] = turnID
	}
	if taskID != "" {
		data["task_id"] = taskID
	}
	if runID != "" {
		data["run_id"] = runID
	}
	for key, value := range extra {
		data[key] = value
	}
	project := conversationEventProject(extra)
	_ = outbox.Enqueue(ctx, observation.Event{
		Schema:     observation.Schema,
		EventID:    fmt.Sprintf("conversation-runtime/%s/%s/%d", conversationID, eventType, time.Now().UnixNano()),
		OccurredAt: time.Now().UTC(),
		Source:     observation.Source{ID: "agent-kernel", Integration: "temporality-agent-kernel", Version: "1"},
		Context: observation.Context{
			Project: project, Task: taskID, Run: runID,
		},
		Type: eventType,
		Data: data,
	})
}

// conversationEventProject reads the project a lifecycle event belongs to.
// Callers already pass it as data.project_id (the value every one of them
// knows server-side), so the event context is filled from there instead of
// asking for a new argument at nine call sites. An explicit context.project
// wins when a caller supplies one; the empty string stays empty only when the
// conversation genuinely has no project bound.
func conversationEventProject(extra map[string]any) string {
	if extra == nil {
		return ""
	}
	if project, ok := extra["project"].(string); ok {
		if project = strings.TrimSpace(project); project != "" {
			return project
		}
	}
	project, _ := extra["project_id"].(string)
	return strings.TrimSpace(project)
}

// The §10.2 vocabulary this runtime emits:
//
//	turn.started / turn.completed / turn.failed — conversational turns
//	task.starting / task.started / task.failed / task.cancelled / task.amended
//	— background task launches (task.created rides task.starting: the
//	reservation and the launch are one operation here)
//
// task.progress / task.waiting_for_human / task.result ride the existing
// AgentRun projection (run events → conversation delivery) — their source of
// truth stays the Task/Run ledger (§10.1).
const (
	turnStarted   = "turn.started"
	turnCompleted = "turn.completed"
	turnFailed    = "turn.failed"

	taskStarting  = "task.starting"
	taskStarted   = "task.started"
	taskFailed    = "task.failed"
	taskCancelled = "task.cancelled"
	taskAmended   = "task.amended"
)
