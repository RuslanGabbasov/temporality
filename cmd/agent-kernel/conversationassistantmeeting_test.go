package main

// Тесты тула create_meeting (фаза 3): пишет встречу в календарь владельца
// беседы (без confirmed-флага — write в свой ящик уровня create_task),
// парсит RFC3339 с офсетом и валидирует интервал.

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/kernel/calendar"
	"github.com/temporality-project/temporality/workspace"
)

func TestAssistantCreateMeetingToolCreatesForOwner(t *testing.T) {
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "owner-1"}
	var mu sync.Mutex
	var capturedUserID string
	var captured calendar.NewEvent
	create := func(_ context.Context, userID string, ev calendar.NewEvent) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		capturedUserID, captured = userID, ev
		return "temporality-abc@temporality", nil
	}
	tool := buildAssistantCreateMeetingTool(create, conversation)
	require.Equal(t, "create_meeting", tool.def.Name)

	out, err := tool.run(context.Background(), map[string]any{
		"title":    "Созвон по саге",
		"start":    "2026-12-07T10:00:00+05:00",
		"end":      "2026-12-07T11:00:00+05:00",
		"location": "Zoom",
	})
	require.NoError(t, err)
	require.Contains(t, out, "Созвон по саге")
	require.Contains(t, out, "temporality-abc@temporality")

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, "owner-1", capturedUserID)
	require.Equal(t, "Созвон по саге", captured.Title)
	require.Equal(t, "Zoom", captured.Location)
	// Офсет сохранён: 10:00+05 — это 05:00 UTC.
	require.Equal(t, time.Date(2026, 12, 7, 5, 0, 0, 0, time.UTC), captured.Start.UTC())
	require.Equal(t, time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC), captured.End.UTC())
	require.True(t, captured.Busy) // дефолт
}

func TestAssistantCreateMeetingToolValidation(t *testing.T) {
	conversation := workspace.Conversation{ID: "conv-1", OwnerID: "owner-1"}
	tool := buildAssistantCreateMeetingTool(
		func(context.Context, string, calendar.NewEvent) (string, error) {
			return "", nil
		}, conversation)

	base := map[string]any{
		"title": "Созвон",
		"start": "2026-12-07T10:00:00+05:00",
		"end":   "2026-12-07T11:00:00+05:00",
	}

	_, err := tool.run(context.Background(), map[string]any{
		"start": base["start"], "end": base["end"],
	})
	require.ErrorContains(t, err, "title is required")

	_, err = tool.run(context.Background(), map[string]any{
		"title": "Созвон", "start": "завтра в 10", "end": base["end"],
	})
	require.ErrorContains(t, err, "RFC3339")

	_, err = tool.run(context.Background(), map[string]any{
		"title": "Созвон", "start": base["start"], "end": "2026-12-07T11:00:00",
	})
	require.ErrorContains(t, err, "RFC3339")

	_, err = tool.run(context.Background(), map[string]any{
		"title": "Созвон", "start": base["end"], "end": base["start"],
	})
	require.ErrorContains(t, err, "start must be before end")

	// busy=false доходит до seam без перекручивания в дефолт.
	var busyCaptured bool
	tool = buildAssistantCreateMeetingTool(
		func(_ context.Context, _ string, ev calendar.NewEvent) (string, error) {
			busyCaptured = ev.Busy
			return "uid", nil
		}, conversation)
	_, err = tool.run(context.Background(), map[string]any{
		"title": base["title"], "start": base["start"], "end": base["end"], "busy": false,
	})
	require.NoError(t, err)
	require.False(t, busyCaptured)
}
