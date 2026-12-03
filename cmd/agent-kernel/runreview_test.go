package main

import (
	"strings"
	"testing"
)

func reviewEvent(kind, at string, data map[string]any) map[string]any {
	return map[string]any{"type": kind, "occurred_at": at, "data": data}
}

func TestBuildRunReviewTraceNumbersStepsAndSkipsNoise(t *testing.T) {
	events := []map[string]any{
		reviewEvent("run.started", "10:00:00", map[string]any{"request": "do x", "max_turns": 12}),
		reviewEvent("turn.started", "10:00:01", map[string]any{"turn": 1}),
		reviewEvent("model.reasoning", "10:00:02", map[string]any{"text": "thinking…"}),
		reviewEvent("tool.started", "10:00:03", map[string]any{"tool": "read_file", "arguments": map[string]any{"path": "a.go"}}),
		reviewEvent("tool.completed", "10:00:04", map[string]any{"tool": "read_file", "output": "package a"}),
		reviewEvent("model.text_delta", "10:00:05", map[string]any{"turn": 1, "text": "I will "}),
		reviewEvent("model.text_delta", "10:00:06", map[string]any{"turn": 1, "text": "stop now."}),
		reviewEvent("tool.failed", "10:00:07", map[string]any{"tool": "run_command", "error_type": "nonzero", "detail": "exit 1"}),
		reviewEvent("run.failed", "10:00:08", map[string]any{"error_type": "tool_error", "error": "gave up"}),
	}
	trace := buildRunReviewTrace(events)
	// Numbering is contiguous over the events that carry a line.
	for _, want := range []string{"1. [10:00:00] max_turns=12", "2. [10:00:01] turn 1", "→ read_file {\"path\":\"a.go\"}", "← read_file ok package a", "← run_command FAILED (nonzero) exit 1"} {
		if !strings.Contains(trace, want) {
			t.Errorf("trace missing %q in:\n%s", want, trace)
		}
	}
	for _, unwanted := range []string{"thinking", "text_delta", "run.failed", "gave up", "stop now"} {
		if strings.Contains(trace, unwanted) {
			t.Errorf("trace must not carry %q (noise / reported elsewhere)", unwanted)
		}
	}
	// Four steps: run.started, turn.started, tool.started, tool.completed, tool.failed = 5.
	if got := strings.Count(trace, "\n") + 1; got != 5 {
		t.Errorf("expected 5 trace lines, got %d:\n%s", got, trace)
	}
}

// A long run must not push the prompt past the budget: the head and the
// tail are kept, the middle collapses to one marker that keeps the original
// step numbers — a citation must still be findable in the real trace.
func TestBuildRunReviewTraceCollapsesMiddle(t *testing.T) {
	var events []map[string]any
	events = append(events, reviewEvent("run.started", "10:00:00", map[string]any{"max_turns": 999}))
	for i := 0; i < 400; i++ {
		events = append(events, reviewEvent("tool.started", "10:00:01", map[string]any{"tool": "read_file", "arguments": map[string]any{"path": strings.Repeat("x", 300)}}))
	}
	events = append(events, reviewEvent("run.failed", "10:59:00", map[string]any{"error": "late"}))
	trace := buildRunReviewTrace(events)
	if len(trace) > runReviewMaxTraceChars+2000 {
		t.Errorf("trace is %d chars, budget is %d", len(trace), runReviewMaxTraceChars)
	}
	if !strings.Contains(trace, "steps omitted") {
		t.Errorf("a collapsed trace must say so:\n%s", trace[:min(400, len(trace))])
	}
	// Head starts at step 1 and keeps the task frame; tail carries the last
	// step with its original number. run.failed is not a trace line (it is
	// reported as OUTCOME), so step 401 is the last tool.started.
	if !strings.HasPrefix(trace, "1. [10:00:00] max_turns=999") {
		t.Errorf("head must open with the run frame")
	}
	if !strings.Contains(trace, "\n401. [10:00:01] → read_file") {
		t.Errorf("tail must carry the last step with its original number:\n…%s", trace[max(0, len(trace)-200):])
	}
	if strings.Contains(trace, "[10:59:00]") {
		t.Errorf("run.failed must not spend trace budget (reported as OUTCOME)")
	}
}

func TestRunReviewOutcomeAndAnswer(t *testing.T) {
	events := []map[string]any{
		reviewEvent("run.started", "10:00:00", map[string]any{"request": "do x"}),
		reviewEvent("model.text_delta", "10:00:01", map[string]any{"turn": 1, "text": "partial "}),
		reviewEvent("model.text_delta", "10:00:02", map[string]any{"turn": 2, "text": "final "}),
		reviewEvent("model.text_delta", "10:00:03", map[string]any{"turn": 2, "text": "answer"}),
		reviewEvent("run.completed", "10:00:04", map[string]any{"turns": 2, "status": "turn_limit"}),
	}
	if got := runReviewOutcome(events); got != "turn_limit" {
		t.Errorf("outcome = %q, want turn_limit (a non-completed status is kept)", got)
	}
	if got := runReviewAnswer(events); got != "final answer" {
		t.Errorf("answer = %q, want the last turn's deltas concatenated", got)
	}
	if got := runReviewTask(events); got != "do x" {
		t.Errorf("task = %q", got)
	}

	failed := []map[string]any{
		reviewEvent("run.started", "10:00:00", map[string]any{"request": "do x"}),
		reviewEvent("run.failed", "10:00:09", map[string]any{"error_type": "model_call_failed", "error": "401 from provider"}),
	}
	if got := runReviewOutcome(failed); got != "failed: 401 from provider" {
		t.Errorf("outcome = %q", got)
	}
	if got := runReviewAnswer(failed); got != "" {
		t.Errorf("a run that never answered must have no answer, got %q", got)
	}

	running := []map[string]any{reviewEvent("run.started", "10:00:00", map[string]any{})}
	if got := runReviewOutcome(running); got != "still running" {
		t.Errorf("outcome = %q", got)
	}
}

func TestClipReview(t *testing.T) {
	if got := clipReview("short", 10); got != "short" {
		t.Errorf("got %q", got)
	}
	long := strings.Repeat("a", 50)
	if got := clipReview(long, 10); got != strings.Repeat("a", 10)+"…" {
		t.Errorf("long input must be clipped with an ellipsis, got %q", got)
	}
	if got := clipReview("   ", 10); got != "" {
		t.Errorf("blank input must clip to empty, got %q", got)
	}
}

func TestStringifyReview(t *testing.T) {
	if got := stringifyReview(nil); got != "" {
		t.Errorf("nil → %q", got)
	}
	if got := stringifyReview(map[string]any{"path": "a.go"}); got != `{"path":"a.go"}` {
		t.Errorf("map → %q", got)
	}
	if got := stringifyReview(12); got != "12" {
		t.Errorf("number → %q", got)
	}
}
