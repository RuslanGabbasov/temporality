package main

// «Изучить и предложить улучшения» (docs/agent-evolution.md §6.3, the
// run-context flow): the supervisor reads one run's trace and answers what
// would make the NEXT similar run go better, split by where the fix lands —
// the agent definition, a bound skill, or things no definition can fix. The
// endpoint only REPORTS; the reader then saves what they accept as a real
// proposal / skill draft through the existing endpoints, so the human stays
// in the loop and nothing mutates on a model's word.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// runReviewMaxPages bounds the per-run cursor walk: 500 × 8 = 4k events —
// a run that produced more is reviewed by its head, which is where the
// diagnostic signal lives anyway.
const runReviewMaxPages = 8

// runReviewMaxStepText caps one trace line's argument/output excerpt: the
// judge needs to recognise what happened, not read the whole payload.
const runReviewMaxStepText = 400

// runReviewMaxTraceChars caps the rendered digest as a whole. A run with
// hundreds of tool calls would otherwise push the prompt into the tens of
// thousands of tokens, and a slow model's time-to-first-token grows with
// the prompt — the review that never finishes is worth less than one that
// reads the head of the trace. The head keeps the task, the first tool
// traffic and the first failures, which is where the diagnosis lives.
const runReviewMaxTraceChars = 24 << 10

// runReviewMaxTraceSteps caps the number of digest lines regardless of
// their length: the tail is summarised as a count so the judge knows the
// run was longer than it reads.
const runReviewMaxTraceSteps = 160

// registerRunReviewRoute mounts POST /v1/workspace/agents/{agentID}/proposals/from-run.
// toolsSummary is the inventory the agent could choose from (the same text
// the skill wizard sees); journalToken is read per request because the
// boot-resolved bearer goes stale on rotation.
func registerRunReviewRoute(mux *http.ServeMux, gate *controlplane.Gate, ws *workspace.Store, modelFor func(http.ResponseWriter, *http.Request) *llm.Client, visibleUnits func(*http.Request) []string, observationURL, toolsSummary string, journalToken func() string) {
	mux.HandleFunc("POST /v1/workspace/agents/{agentID}/proposals/from-run", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		// R2 exemption, same as the SSE routes: the judge reads a whole run
		// and a long trace takes minutes to review, while the server-wide
		// WriteTimeout (120s) covers the connection from the moment headers
		// arrive. Without this the handler finishes its work, tries to write
		// the answer and finds the write deadline gone — the connection is
		// severed and nginx answers 502 for a review that actually succeeded.
		// The hang safety stays with the model budget (backgroundModelCallBudget)
		// and the journal read deadlines, not with the write budget.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		var req struct {
			RunID string `json:"run_id"`
			Focus string `json:"focus"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		runID := strings.TrimSpace(req.RunID)
		if runID == "" {
			writeError(w, 422, errors.New("run_id is required"))
			return
		}
		a, err := ws.GetAgent(r.Context(), r.PathValue("agentID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, errors.New("agent not found"))
			} else {
				writeError(w, 500, err)
			}
			return
		}
		if !workspace.OrgVisible(a.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		events, err := fetchRunEventsForReview(r.Context(), observationURL, journalToken(), runID)
		if err != nil {
			writeError(w, 502, fmt.Errorf("read run trace: %w", err))
			return
		}
		if len(events) == 0 {
			writeError(w, 404, errors.New("run not found"))
			return
		}
		// The run must belong to this agent: a run id typed by hand must not
		// review someone else's trace against this agent's definition.
		if started := runReviewStarted(events); started != nil {
			if agentID, _ := started["agent_id"].(string); agentID != "" && agentID != a.ID {
				writeError(w, 422, fmt.Errorf("run %s was started by agent %q, not %q", runID, agentID, a.ID))
				return
			}
		}
		model := modelFor(w, r)
		if model == nil {
			return // modelFor already answered with the resolution error
		}
		skills, err := loadBoundSkills(r.Context(), ws, a)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		outcome := runReviewOutcome(events)
		verdict, err := agent.RunReviewCase(r.Context(), model, agent.RunReviewInput{
			RunID:       runID,
			Task:        runReviewTask(events),
			Outcome:     outcome,
			Trace:       buildRunReviewTrace(events),
			AgentName:   a.Name,
			AgentDesc:   a.Description,
			Constraints: definitionOf(a).Constraints,
			Completion:  definitionOf(a).Completion,
			BoundSkills: skills,
			Tools:       toolsSummary,
			FinalAnswer: runReviewAnswer(events),
			Focus:       strings.TrimSpace(req.Focus),
		})
		if err != nil {
			writeError(w, 502, fmt.Errorf("review run: %w", err))
			return
		}
		writeJSON(w, 200, map[string]any{
			"run_id":   runID,
			"agent_id": a.ID,
			"outcome":  outcome,
			"summary":  verdict.Summary,
			"agent":    verdict.Agent,
			"skills":   verdict.Skills,
			"findings": verdict.Findings,
		})
	})
}

func definitionOf(a workspace.Agent) workspace.AgentDefinition {
	if a.Definition != nil {
		return *a.Definition
	}
	return workspace.AgentDefinition{}
}

// fetchRunEventsForReview walks the run's whole event stream in
// chronological order (the journal caps one page at 500). Reasoning is
// dropped here — it carries no step the judge can cite; text deltas are
// kept because the final answer is reconstructed from them (run.completed
// does not carry the answer text).
func fetchRunEventsForReview(ctx context.Context, observationURL, token, runID string) ([]map[string]any, error) {
	var out []map[string]any
	cursor := ""
	for page := 0; page < runReviewMaxPages; page++ {
		query := url.Values{"run": {runID}, "limit": {"500"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		events, next, err := runReviewEventPage(ctx, observationURL, token, query)
		if err != nil {
			return nil, err
		}
		for _, ev := range events {
			if ev.Type == "model.reasoning" {
				continue
			}
			out = append(out, eventToMap(ev))
		}
		if next == "" || len(events) == 0 {
			return out, nil
		}
		cursor = next
	}
	return out, nil
}

func runReviewEventPage(ctx context.Context, observationURL, token string, query url.Values) ([]observation.Event, string, error) {
	var page struct {
		Events     []observation.Event `json:"events"`
		NextCursor string              `json:"next_cursor"`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimRight(observationURL, "/")+"/v1/observations/events?"+query.Encode(), nil)
	if err != nil {
		return nil, "", err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := journalReadClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("journal events returned HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return nil, "", err
	}
	return page.Events, page.NextCursor, nil
}

// eventToMap flattens an Event into the loose map the digest builders read
// (same shape fetchJournalEvents produces, so the helpers stay uniform).
func eventToMap(ev observation.Event) map[string]any {
	data := map[string]any{}
	for k, v := range ev.Data {
		data[k] = v
	}
	return map[string]any{
		"event_id":    ev.EventID,
		"occurred_at": ev.OccurredAt.Format("15:04:05"),
		"context":     map[string]any{"run": ev.Context.Run, "project": ev.Context.Project, "actor": map[string]any{"id": ev.Context.Actor.ID}},
		"type":        ev.Type,
		"data":        data,
	}
}

func runReviewStarted(events []map[string]any) map[string]any {
	for _, ev := range events {
		if ev["type"] == "run.started" {
			data, _ := ev["data"].(map[string]any)
			return data
		}
	}
	return nil
}

func runReviewTask(events []map[string]any) string {
	data := runReviewStarted(events)
	if data == nil {
		return "(task prompt not recorded)"
	}
	if req, ok := data["request"].(string); ok && strings.TrimSpace(req) != "" {
		return req
	}
	return "(task prompt not recorded)"
}

// runReviewOutcome is the one-line ending: the terminal event's status or
// failure, or «still running».
func runReviewOutcome(events []map[string]any) string {
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		data, _ := ev["data"].(map[string]any)
		switch ev["type"] {
		case "run.completed":
			if status, ok := data["status"].(string); ok && status != "" && status != "completed" {
				return status
			}
			return "completed"
		case "run.failed":
			errType, _ := data["error_type"].(string)
			errText, _ := data["error"].(string)
			if errText != "" {
				return "failed: " + clipReview(errText, 200)
			}
			return "failed: " + errType
		case "run.cancelled":
			return "cancelled"
		}
	}
	return "still running"
}

// reviewTurnOf reads data.turn whatever its numeric type: JSON decoding
// yields float64, hand-built maps in tests yield int.
func reviewTurnOf(data map[string]any) (int, bool) {
	switch v := data["turn"].(type) {
	case float64:
		return int(v), true
	case int:
		return v, true
	case json.Number:
		n, err := v.Int64()
		return int(n), err == nil
	}
	return 0, false
}

// runReviewAnswer is the run's final text. run.completed does not carry the
// answer, so it is reconstructed from the text deltas of the LAST turn that
// produced prose (the finale): the deltas of one turn are concatenated in
// order. A run that never answered returns "".
func runReviewAnswer(events []map[string]any) string {
	lastTurn := -1
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev["type"] != "model.text_delta" {
			continue
		}
		data, _ := ev["data"].(map[string]any)
		if turn, ok := reviewTurnOf(data); ok && turn > lastTurn {
			lastTurn = turn
		}
		break
	}
	if lastTurn < 0 {
		return ""
	}
	var parts []string
	for _, ev := range events {
		if ev["type"] != "model.text_delta" {
			continue
		}
		data, _ := ev["data"].(map[string]any)
		if turn, ok := reviewTurnOf(data); !ok || turn != lastTurn {
			continue
		}
		if text, ok := data["text"].(string); ok && text != "" {
			parts = append(parts, text)
		}
	}
	return clipReview(strings.Join(parts, ""), 2000)
}

// buildRunReviewTrace renders the chronological, numbered digest the judge
// cites by step number. Each step is one meaningful event; tool calls carry
// their arguments, tool completions their output head, failures their error.
// The original step numbers are kept even when the middle is collapsed, so
// a citation still points at the real position in the trace.
func buildRunReviewTrace(events []map[string]any) string {
	type line struct {
		step int
		text string
	}
	var lines []line
	total := 0
	appendLine := func(text string) {
		if text == "" {
			return
		}
		total++
		lines = append(lines, line{step: total, text: text})
	}
	for _, ev := range events {
		eventType, _ := ev["type"].(string)
		data, _ := ev["data"].(map[string]any)
		line := ""
		switch eventType {
		case "run.started":
			// The task is reported separately; here only the frame facts.
			line = fmt.Sprintf("max_turns=%v", data["max_turns"])
		case "turn.started":
			line = fmt.Sprintf("turn %v", data["turn"])
		case "model.completed":
			line = fmt.Sprintf("turn %v done · tool_calls=%v · finish=%v", data["turn"], data["tool_call_count"], data["finish_reason"])
		case "tool.started":
			line = fmt.Sprintf("→ %v %s", data["tool"], clipReview(stringifyReview(data["arguments"]), runReviewMaxStepText))
		case "tool.completed":
			line = fmt.Sprintf("← %v ok %s", data["tool"], clipReview(stringifyReview(data["output"]), runReviewMaxStepText))
		case "tool.failed":
			line = fmt.Sprintf("← %v FAILED (%v) %s", data["tool"], data["error_type"], clipReview(stringifyReview(data["detail"]), runReviewMaxStepText))
		case "model.failed", "model.call_failed":
			line = fmt.Sprintf("model call failed (%v) %s", data["error_type"], clipReview(stringifyReview(data["error"]), runReviewMaxStepText))
		case "model.text_delta":
			// The final answer is reported separately; the per-turn prose is
			// noise next to the tool traffic the diagnosis hangs on.
			continue
		case "run.completed", "run.failed", "run.cancelled":
			// Reported as OUTCOME; a duplicate line only spends budget.
			continue
		case "approval.requested", "human.requested":
			line = fmt.Sprintf("? %v %s", eventType, clipReview(stringifyReview(data["prompt"]), 200))
		case "hint.used", "knowledge.proposed", "skill.loaded", "delegation.started", "plan.started", "context.compacted":
			line = fmt.Sprintf("%v %s", eventType, clipReview(stringifyReview(firstReviewOf(data, "skill_id", "knowledge_id", "child_run_id", "hint")), 200))
		default:
			if strings.HasPrefix(eventType, "model.") || strings.HasPrefix(eventType, "approval.") || strings.HasPrefix(eventType, "human.") {
				continue
			}
			line = eventType
		}
		if line == "" {
			continue
		}
		at, _ := ev["occurred_at"].(string)
		appendLine(fmt.Sprintf("[%s] %s", at, line))
	}
	if len(lines) == 0 {
		return "(no journaled events)"
	}
	// Keep the head (task frame, first tool traffic, first failures) and the
	// tail (how it ended); collapse the middle by budget. Step numbers stay
	// original so a citation is still findable in the real trace.
	render := func(l line) string { return fmt.Sprintf("%d. %s", l.step, l.text) }
	chars := 0
	for _, l := range lines {
		chars += len(l.text) + 12
	}
	if len(lines) <= runReviewMaxTraceSteps && chars <= runReviewMaxTraceChars {
		out := make([]string, 0, len(lines))
		for _, l := range lines {
			out = append(out, render(l))
		}
		return strings.Join(out, "\n")
	}
	// Two thirds of the budget to the head, one third to the tail.
	headBudget := runReviewMaxTraceChars * 2 / 3
	tailBudget := runReviewMaxTraceChars / 3
	// head indexes into lines (never re-slices lines itself: an in-place
	// head would overwrite the tail it still has to read).
	headEnd := 0
	used := 0
	for _, l := range lines {
		cost := len(l.text) + 12
		if used+cost > headBudget || headEnd >= runReviewMaxTraceSteps*2/3 {
			break
		}
		headEnd++
		used += cost
	}
	tailStart := len(lines)
	used = 0
	for i := len(lines) - 1; i >= headEnd; i-- {
		cost := len(lines[i].text) + 12
		if used+cost > tailBudget || len(lines)-tailStart >= runReviewMaxTraceSteps/3 {
			break
		}
		tailStart = i
		used += cost
	}
	out := make([]string, 0, len(lines))
	for _, l := range lines[:headEnd] {
		out = append(out, render(l))
	}
	if tailStart > headEnd {
		out = append(out, fmt.Sprintf("… (%d steps omitted: %d..%d) …", tailStart-headEnd, lines[headEnd].step, lines[tailStart-1].step))
	}
	for _, l := range lines[tailStart:] {
		out = append(out, render(l))
	}
	return strings.Join(out, "\n")
}

func firstReviewOf(data map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := data[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

// stringifyReview renders an argument/output value compactly: maps and lists
// as JSON, strings as-is, nil as empty.
func stringifyReview(v any) string {
	switch s := v.(type) {
	case nil:
		return ""
	case string:
		return s
	case map[string]any, []any:
		payload, err := json.Marshal(s)
		if err != nil {
			return fmt.Sprint(s)
		}
		return string(payload)
	default:
		return fmt.Sprint(s)
	}
}

func clipReview(s string, max int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// loadBoundSkills resolves the agent's skill bindings to the refs the judge
// may propose a change for. A missing skill row is skipped, not fatal —
// the review still runs for the rest.
func loadBoundSkills(ctx context.Context, ws *workspace.Store, a workspace.Agent) ([]agent.RunReviewSkillRef, error) {
	refs := make([]agent.RunReviewSkillRef, 0, len(a.Skills))
	for _, id := range a.Skills {
		sk, err := ws.GetSkill(ctx, id)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				continue
			}
			return nil, err
		}
		refs = append(refs, agent.RunReviewSkillRef{ID: sk.ID, Name: sk.Name, Description: sk.Description})
	}
	return refs, nil
}
