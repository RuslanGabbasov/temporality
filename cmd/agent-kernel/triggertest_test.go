package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

// The demo-fire contract: the test prompt must equal what a live delivery of
// the same trigger would send. Schedule and event reuse the configured prompt
// (event appends the demo event context), webhook renders the template against
// the demo payload — empty payload renders empty placeholders, which is why the
// route substitutes an honest default. Broken/empty configs are 422-grade
// errors, never a silent empty prompt; unknown types are rejected.
func TestTriggerTestPrompt(t *testing.T) {
	schedule, _ := json.Marshal(workspace.ScheduleConfig{Cron: "0 9 * * 1-5", Prompt: "Daily brief", Timezone: "UTC"})
	prompt, err := triggerTestPrompt(workspace.Trigger{ID: "t1", Type: "schedule", Config: schedule}, nil, "user-1")
	require.NoError(t, err)
	require.Equal(t, "Daily brief", prompt)

	webhook, _ := json.Marshal(workspace.WebhookConfig{Path: "pr-created", PromptTemplate: "PR {{body.number}}: {{body.title}}"})
	prompt, err = triggerTestPrompt(workspace.Trigger{ID: "t2", Type: "webhook", Config: webhook},
		map[string]any{"number": 7, "title": "Fix login"}, "user-1")
	require.NoError(t, err)
	require.Equal(t, "PR 7: Fix login", prompt)

	event, _ := json.Marshal(workspace.EventConfig{EventType: "artifact.review.requested", Prompt: "Nudge the reviewers"})
	prompt, err = triggerTestPrompt(workspace.Trigger{ID: "t3", ProjectID: "omni", Type: "event", Config: event},
		map[string]any{"status": "draft"}, "user-1")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(prompt, "Nudge the reviewers\n\n--- Trigger event ---\n"), "event prompt must keep the configured prompt first, got %q", prompt)
	require.Contains(t, prompt, `"artifact.review.requested"`)
	require.Contains(t, prompt, `"status": "draft"`, "demo payload must land in the event context")
	require.Contains(t, prompt, `"project": "omni"`)

	// Config problems fail loudly, mirroring the route's 422.
	_, err = triggerTestPrompt(workspace.Trigger{ID: "t4", Type: "schedule", Config: json.RawMessage(`{"cron":"* * * * *"}`)}, nil, "u")
	require.ErrorContains(t, err, "no prompt configured")
	_, err = triggerTestPrompt(workspace.Trigger{ID: "t5", Type: "schedule", Config: json.RawMessage(`{broken`)}, nil, "u")
	require.Error(t, err)
	_, err = triggerTestPrompt(workspace.Trigger{ID: "t6", Type: "event", Config: json.RawMessage(`{"event_type":"run.completed"}`)}, nil, "u")
	require.ErrorContains(t, err, "no prompt configured")
	_, err = triggerTestPrompt(workspace.Trigger{ID: "t7", Type: "webhook", Config: json.RawMessage(`{broken`)}, nil, "u")
	require.ErrorContains(t, err, "malformed")
	_, err = triggerTestPrompt(workspace.Trigger{ID: "t8", Type: "cron-ish", Config: json.RawMessage(`{}`)}, nil, "u")
	require.ErrorContains(t, err, "unknown trigger type")
}
