package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
)

type stubLiveness struct {
	running map[string]bool
	err     error
}

func (s stubLiveness) IsWorkflowRunning(_ context.Context, _, _, runID string) (bool, error) {
	if s.err != nil {
		return false, s.err
	}
	return s.running[runID], nil
}

func journalStub(t *testing.T, events ...observation.Event) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/observations/events":
			if r.Method == http.MethodPost {
				var payload struct {
					Events []observation.Event `json:"events"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
				require.NotEmpty(t, payload.Events)
				results := make([]map[string]string, 0, len(payload.Events))
				for _, event := range payload.Events {
					require.NoError(t, event.Validate())
					results = append(results, map[string]string{"event_id": event.EventID, "status": "accepted"})
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
				return
			}
			var matching []observation.Event
			eventType := r.URL.Query().Get("type")
			run := r.URL.Query().Get("run")
			// Mirror the journal's since filter (occurred_at >= since) so tests
			// exercise the operations scan window exactly as the server does.
			var since time.Time
			if raw := r.URL.Query().Get("since"); raw != "" {
				parsed, err := time.Parse(time.RFC3339Nano, raw)
				require.NoError(t, err)
				since = parsed
			}
			for _, event := range events {
				if eventType != "" && event.Type != eventType {
					continue
				}
				if run != "" && event.Context.Run != run {
					continue
				}
				if !since.IsZero() && event.OccurredAt.Before(since) {
					continue
				}
				matching = append(matching, event)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"events": matching, "count": len(matching)})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func toolEvent(project, run, operationID, eventType string, occurredAt time.Time) observation.Event {
	data := map[string]any{"operation_id": operationID, "tool": "run_command", "arguments_hash": "sha256:abc", "arguments": `{"command":"go test ./..."}`}
	if eventType == "tool.started" {
		data["server"] = ""
	}
	if eventType == "tool.failed" {
		data["error_type"] = "activity_failed"
		data["effect"] = "uncertain"
		data["error"] = "context deadline exceeded"
	}
	if eventType == "operation.reconciled" {
		data["effect"] = "unknown"
		data["reconciled_by"] = "operator-1"
		data["derived"] = true
	}
	return observation.Event{
		Schema: "temporality.event/1", EventID: eventType + "/" + operationID, OccurredAt: occurredAt,
		Source:  observation.Source{ID: "kernel", Integration: "agent-kernel"},
		Context: observation.Context{Project: project, Run: run},
		Type:    eventType, Data: data,
	}
}

// runStartedEvent builds a run.started event carrying the run header fields
// the operations listing joins in: agent, parent run and task title.
func runStartedEvent(project, run, agentID, parentRunID, title string, occurredAt time.Time) observation.Event {
	data := map[string]any{"task_id": "task-1", "role": "executor"}
	if agentID != "" {
		data["agent_id"] = agentID
	}
	if parentRunID != "" {
		data["parent_run_id"] = parentRunID
	}
	if title != "" {
		data["title"] = title
	}
	return observation.Event{
		Schema: "temporality.event/1", EventID: "run.started/" + run, OccurredAt: occurredAt,
		Source:  observation.Source{ID: "kernel", Integration: "agent-kernel"},
		Context: observation.Context{Project: project, Run: run},
		Type:    "run.started", Data: data,
	}
}

func TestUncertainOperationsCrashWindow(t *testing.T) {
	resetOpsCache()
	old := time.Now().Add(-time.Hour)
	recent := time.Now().Add(-time.Minute)
	rejected := toolEvent("repo", "run-6", "op-rejected", "tool.failed", old)
	rejected.Data["effect"] = "none"
	rejected.Data["error_type"] = "argument_rejected"
	server := journalStub(t,
		toolEvent("repo", "run-1", "op-done", "tool.started", old),
		toolEvent("repo", "run-1", "op-done", "tool.completed", old),
		toolEvent("repo", "run-2", "op-crashed", "tool.started", old),
		toolEvent("repo", "run-3", "op-live", "tool.started", recent),
		toolEvent("repo", "run-4", "op-stale", "tool.started", old),
		toolEvent("repo", "run-5", "op-failed", "tool.started", old),
		toolEvent("repo", "run-5", "op-failed", "tool.failed", old),
		toolEvent("repo", "run-6", "op-rejected", "tool.started", old),
		rejected,
		toolEvent("repo", "run-7", "op-reconciled", "tool.started", old),
		toolEvent("repo", "run-7", "op-reconciled", "operation.reconciled", old),
		toolEvent("repo", "run-8", "op-failed-recon", "tool.started", old),
		toolEvent("repo", "run-8", "op-failed-recon", "tool.failed", old),
		toolEvent("repo", "run-8", "op-failed-recon", "operation.reconciled", old),
	)
	// op-rejected was refused before execution (effect=none) — settled.
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "writer"}
	liveness := stubLiveness{running: map[string]bool{"run-3": true, "run-4": true}}

	operations, err := activities.UncertainOperations(context.Background(), "repo", liveness)
	require.NoError(t, err)

	ids := map[string]UncertainOperation{}
	for _, operation := range operations {
		ids[operation.OperationID] = operation
	}
	require.NotContains(t, ids, "op-done", "operations with terminal events are settled")
	require.Contains(t, ids, "op-crashed", "missing terminal event after workflow end is the crash window")
	require.Equal(t, "crash_window", ids["op-crashed"].Reason)
	require.Equal(t, UncertainOperation{State: "uncertain", Reason: "crash_window"}, UncertainOperation{State: ids["op-crashed"].State, Reason: ids["op-crashed"].Reason})
	require.Contains(t, ids, "op-failed", "an activity failure at the execution boundary leaves the effect uncertain")
	require.Equal(t, "failed_uncertain", ids["op-failed"].Reason)
	require.NotContains(t, ids, "op-rejected", "pre-execution rejection (effect=none) is settled")
	require.NotContains(t, ids, "op-reconciled", "a recorded reconciliation verdict settles the operation")
	require.NotContains(t, ids, "op-failed-recon", "an operator verdict settles even an uncertain failure")
	require.NotContains(t, ids, "op-live", "fresh tool.started inside a running workflow is still in flight")
	require.Contains(t, ids, "op-stale", "a tool.started older than the activity budget inside a running workflow went uncertain")
	require.Equal(t, "stale_in_flight", ids["op-stale"].Reason)
	require.Equal(t, "run-2", ids["op-crashed"].RunID)
	require.Equal(t, "tool.started/op-crashed", ids["op-crashed"].StartedEvent)
	require.Equal(t, "kernel", ids["op-crashed"].SourceID)
	// Investigation context: the literal arguments from tool.started must be
	// carried so the operator sees what ran, not just a hash.
	require.Equal(t, `{"command":"go test ./..."}`, ids["op-crashed"].Arguments)
	require.Equal(t, `{"command":"go test ./..."}`, ids["op-failed"].Arguments)
	// The failure text from the terminal tool.failed is the "why".
	require.Equal(t, "context deadline exceeded", ids["op-failed"].ErrorDetail)
}

// A kernel-recorded verdict settles an operation whose tool events carry a
// foreign journal source (external agents, docs/external-agents.md): the
// operation identity is (project, run, operation_id), not the event source —
// a source-qualified match stranded foreign-source verdicts forever.
func TestUncertainOperationsForeignSourceReconciliationSettles(t *testing.T) {
	resetOpsCache()
	started := toolEvent("repo", "run-1", "op-foreign", "tool.started", time.Now().Add(-time.Hour))
	started.Source.ID = "external-sdk"
	reconciled := toolEvent("repo", "run-1", "op-foreign", "operation.reconciled", time.Now().Add(-time.Minute))
	reconciled.Source.ID = "temporality-agent-kernel"
	server := journalStub(t, started, reconciled)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "writer"}

	operations, err := activities.UncertainOperations(context.Background(), "repo", stubLiveness{running: map[string]bool{}})
	require.NoError(t, err)
	for _, operation := range operations {
		require.NotEqual(t, "op-foreign", operation.OperationID, "a verdict recorded under the kernel source settles a foreign-source operation")
	}
}

// A detached background run_command carries its own activity budget
// (timeout_sec + the scheduling slack, docs/agent-async-operations.md): inside
// a running workflow it is progress, not a stale question, until that budget
// is genuinely exceeded. The 10-minute heuristic stays for regular calls.
func TestUncertainOperationsBackgroundCommandGetsItsOwnStalenessBound(t *testing.T) {
	resetOpsCache()
	live := toolEvent("repo", "run-1", "op-bg-live", "tool.started", time.Now().Add(-30*time.Minute))
	live.Data["tool"] = "run_command"
	live.Data["arguments"] = `{"command":"npm run build","background":true,"timeout_sec":3600}`
	overBudget := toolEvent("repo", "run-1", "op-bg-dead", "tool.started", time.Now().Add(-2*time.Hour))
	overBudget.Data["tool"] = "run_command"
	overBudget.Data["arguments"] = `{"command":"npm run build","background":true,"timeout_sec":3600}`
	regular := toolEvent("repo", "run-1", "op-regular", "tool.started", time.Now().Add(-30*time.Minute))
	regular.Data["tool"] = "run_command"
	regular.Data["arguments"] = `{"command":"npm test"}`
	server := journalStub(t, live, overBudget, regular)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "operator"}

	operations, err := activities.UncertainOperations(context.Background(), "repo", stubLiveness{running: map[string]bool{"run-1": true}})
	require.NoError(t, err)
	ids := map[string]UncertainOperation{}
	for _, operation := range operations {
		ids[operation.OperationID] = operation
	}
	require.NotContains(t, ids, "op-bg-live", "a detached build inside its own timeout budget is still in flight")
	require.Contains(t, ids, "op-bg-dead", "a background command past its budget is a stale question")
	require.Equal(t, "stale_in_flight", ids["op-bg-dead"].Reason)
	require.Contains(t, ids, "op-regular", "a regular tool call keeps the 10-minute heuristic")
	require.Equal(t, "stale_in_flight", ids["op-regular"].Reason)
}

// A long-running plan/delegate call is orchestration, not a stuck tool
// activity: the DAG (rework rounds, review gates) legitimately outlives the
// tool-activity timeout the staleness heuristic assumes, and its effect —
// the child runs — is fully visible in the journal. While the workflow
// runs it must stay in flight; only a dead workflow without a terminal
// event is a real crash-window question.
func TestUncertainOperationsOrchestrationToolsAreNotStale(t *testing.T) {
	resetOpsCache()
	old := time.Now().Add(-time.Hour)
	planStarted := toolEvent("repo", "run-1", "op-plan", "tool.started", old)
	planStarted.Data["tool"] = "plan"
	planStarted.Data["arguments"] = `{"goal":"patch audit","tasks":[]}`
	delegateStarted := toolEvent("repo", "run-1", "op-delegate", "tool.started", old)
	delegateStarted.Data["tool"] = "delegate"
	// An MCP tool that happens to be named "plan" is NOT kernel orchestration
	// and must keep the regular staleness classification.
	mcpPlanStarted := toolEvent("repo", "run-4", "op-mcp-plan", "tool.started", old)
	mcpPlanStarted.Data["tool"] = "mcp__server__plan"
	// The same plan call inside a dead workflow stays a crash-window question.
	deadPlanStarted := toolEvent("repo", "run-5", "op-plan-dead", "tool.started", old)
	deadPlanStarted.Data["tool"] = "plan"

	server := journalStub(t, planStarted, delegateStarted, mcpPlanStarted, deadPlanStarted)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "operator"}
	liveness := stubLiveness{running: map[string]bool{"run-1": true, "run-4": true}}

	operations, err := activities.UncertainOperations(context.Background(), "repo", liveness)
	require.NoError(t, err)

	ids := map[string]UncertainOperation{}
	for _, operation := range operations {
		ids[operation.OperationID] = operation
	}
	require.NotContains(t, ids, "op-plan", "an open plan call inside a running workflow is DAG progress, not an operator question")
	require.NotContains(t, ids, "op-delegate", "an open delegate call inside a running workflow is a live child run")
	require.Contains(t, ids, "op-mcp-plan", "a same-named MCP tool keeps the staleness classification")
	require.Equal(t, "stale_in_flight", ids["op-mcp-plan"].Reason)
	require.Contains(t, ids, "op-plan-dead", "a plan call in a dead workflow without a terminal event is the crash window")
	require.Equal(t, "crash_window", ids["op-plan-dead"].Reason)
}

// Read-only calls (a fetch that died mid-transfer, an observing browser
// action) must never surface as operator reconciliation questions — including
// legacy events recorded before the effect classification existed.
func TestUncertainOperationsSkipsReadOnlyCalls(t *testing.T) {
	resetOpsCache()
	stamp := time.Now().UTC()

	fetchStarted := toolEvent("repo", "run-1", "op-fetch", "tool.started", stamp)
	fetchStarted.Data["tool"] = "web_fetch"
	fetchFailed := toolEvent("repo", "run-1", "op-fetch", "tool.failed", stamp)
	fetchFailed.Data["tool"] = "web_fetch"

	shotStarted := toolEvent("repo", "run-1", "op-shot", "tool.started", stamp)
	shotStarted.Data["tool"] = "browser"
	shotStarted.Data["arguments"] = `{"action":"screenshot"}`
	shotFailed := toolEvent("repo", "run-1", "op-shot", "tool.failed", stamp)
	shotFailed.Data["tool"] = "browser"
	shotFailed.Data["arguments"] = `{"action":"screenshot"}`

	clickStarted := toolEvent("repo", "run-1", "op-click", "tool.started", stamp)
	clickStarted.Data["tool"] = "browser"
	clickStarted.Data["arguments"] = `{"action":"click","selector":"#submit"}`
	clickFailed := toolEvent("repo", "run-1", "op-click", "tool.failed", stamp)
	clickFailed.Data["tool"] = "browser"
	clickFailed.Data["arguments"] = `{"action":"click","selector":"#submit"}`

	server := journalStub(t, fetchStarted, fetchFailed, shotStarted, shotFailed, clickStarted, clickFailed)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "operator"}

	operations, err := activities.UncertainOperations(context.Background(), "repo", stubLiveness{})
	require.NoError(t, err)

	ids := map[string]UncertainOperation{}
	for _, operation := range operations {
		ids[operation.OperationID] = operation
	}
	require.NotContains(t, ids, "op-fetch", "a dead fetch leaves nothing to reconcile")
	require.NotContains(t, ids, "op-shot", "an observing browser action has no external effect")
	require.Contains(t, ids, "op-click", "a mutating browser action may still have landed")
}

func TestUncertainOperationsCarryRunHeader(t *testing.T) {
	resetOpsCache()
	stamp := time.Now().UTC()
	failed := toolEvent("repo", "run-child", "op-x", "tool.failed", stamp)
	server := journalStub(t,
		runStartedEvent("repo", "run-child", "qa", "run-root", "Проверить релиз", stamp),
		runStartedEvent("repo", "run-root", "analyst", "", "Анализ рынка", stamp),
		toolEvent("repo", "run-child", "op-x", "tool.started", stamp),
		failed,
	)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "operator"}

	operations, err := activities.UncertainOperations(context.Background(), "repo", stubLiveness{})
	require.NoError(t, err)
	require.Len(t, operations, 1)
	operation := operations[0]
	require.Equal(t, "qa", operation.AgentID)
	require.Equal(t, "run-root", operation.ParentRunID)
	require.Equal(t, "Проверить релиз", operation.Title)
}

// A Temporal failure while checking one workflow's liveness must degrade to
// that single operation surfacing as uncertain — the listing itself must not
// 500 and blank the panel for every other operation.
func TestUncertainOperationsLivenessErrorDegrades(t *testing.T) {
	resetOpsCache()
	old := time.Now().Add(-time.Hour)
	server := journalStub(t,
		toolEvent("repo", "run-1", "op-degraded", "tool.started", old),
		toolEvent("repo", "run-2", "op-crashed", "tool.started", old),
	)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "writer"}
	liveness := erroringLiveness{failFor: map[string]bool{"run-1": true}, running: map[string]bool{"run-2": true}}

	operations, err := activities.UncertainOperations(context.Background(), "repo", liveness)
	require.NoError(t, err, "one liveness failure must not fail the listing")

	ids := map[string]UncertainOperation{}
	for _, operation := range operations {
		ids[operation.OperationID] = operation
	}
	require.Contains(t, ids, "op-degraded")
	require.Equal(t, "uncertain", ids["op-degraded"].State)
	require.Equal(t, "liveness_error", ids["op-degraded"].Reason)
	require.Contains(t, ids["op-degraded"].ErrorDetail, "temporal unavailable")
	// The healthy sibling operation is still classified normally (old
	// tool.started inside a running workflow → stale_in_flight).
	require.Contains(t, ids, "op-crashed")
	require.Equal(t, "stale_in_flight", ids["op-crashed"].Reason)
}

type erroringLiveness struct {
	failFor map[string]bool
	running map[string]bool
}

func (e erroringLiveness) IsWorkflowRunning(_ context.Context, _, _, runID string) (bool, error) {
	if e.failFor[runID] {
		return false, errors.New("temporal unavailable")
	}
	return e.running[runID], nil
}

func TestRecordReconciliationWritesDerivedEvent(t *testing.T) {
	server := journalStub(t)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "writer", SourceID: "kernel"}

	event, err := activities.RecordReconciliation(context.Background(), ReconcileRequest{
		Project: "repo", RunID: "run-2", OperationID: "op-crashed",
		Effect: "occurred", Note: "issue #7 exists downstream", ActorID: "operator-1",
		StartedEventID: "tool.started/op-crashed",
		Evidence:       []observation.Evidence{{Ref: "issues/7", Type: "external"}},
	})
	require.NoError(t, err)
	require.Equal(t, "operation.reconciled", event.Type)
	require.Equal(t, "occurred", event.Data["effect"])
	require.Equal(t, "op-crashed", event.Data["operation_id"])
	require.Equal(t, true, event.Data["derived"])
	require.Equal(t, "tool.started/op-crashed", event.Context.ParentEventID)
	require.Equal(t, "operator-1", event.Context.Actor.ID)
	require.NotEmpty(t, event.EventID)

	_, err = activities.RecordReconciliation(context.Background(), ReconcileRequest{
		Project: "repo", RunID: "run-2", OperationID: "op-crashed", Effect: "maybe", ActorID: "operator-1",
	})
	require.Error(t, err, "effect must be a closed vocabulary")

	_, err = activities.RecordReconciliation(context.Background(), ReconcileRequest{
		Project: "repo", RunID: "run-2", OperationID: "", Effect: "none", ActorID: "operator-1",
	})
	require.Error(t, err, "operation identity is required")
}

func TestClassifyChildOperations(t *testing.T) {
	stamp := time.Now().UTC()
	newEvent := func(eventType, operationID string) observation.Event {
		event := toolEvent("repo", "run-child", operationID, eventType, stamp)
		return event
	}
	// op-done: started + completed → settled.
	// op-failed-uncertain: started + failed(effect=uncertain) → unresolved.
	// op-crashed: started, no terminal → unresolved.
	// op-blocked: started + blocked → settled.
	// op-reconciled: started + failed(uncertain) + reconciled → settled by verdict.
	events := []observation.Event{
		newEvent("tool.started", "op-done"),
		newEvent("tool.completed", "op-done"),
		newEvent("tool.started", "op-failed-uncertain"),
		newEvent("tool.failed", "op-failed-uncertain"),
		newEvent("tool.started", "op-crashed"),
		newEvent("tool.started", "op-blocked"),
		newEvent("tool.blocked", "op-blocked"),
		newEvent("tool.started", "op-reconciled"),
		newEvent("tool.failed", "op-reconciled"),
		newEvent("operation.reconciled", "op-reconciled"),
	}
	summary := classifyChildOperations(events)
	require.Equal(t, ChildRunSummary{Total: 5, Unresolved: 2}, summary)
	require.Equal(t, ChildRunSummary{}, classifyChildOperations(nil), "a child that failed before any tool call has no operations")
}

func TestSummarizeChildRun(t *testing.T) {
	stamp := time.Now().UTC()
	server := journalStub(t,
		toolEvent("repo", "run-child", "op-1", "tool.started", stamp),
		toolEvent("repo", "run-child", "op-1", "tool.completed", stamp),
		toolEvent("repo", "run-child", "op-2", "tool.started", stamp),
		toolEvent("repo", "other-run", "op-3", "tool.started", stamp),
	)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "writer"}

	summary, err := activities.SummarizeChildRun(context.Background(), ChildRunSummaryRequest{Project: "repo", RunID: "run-child"})
	require.NoError(t, err)
	require.Equal(t, ChildRunSummary{Total: 2, Unresolved: 1}, summary, "op-2 has no terminal event; op-3 of other-run must not leak into the summary")

	_, err = activities.SummarizeChildRun(context.Background(), ChildRunSummaryRequest{Project: "repo"})
	require.Error(t, err, "run identity is required")
}

func TestUncertainOperationsCarryDelegationContext(t *testing.T) {
	resetOpsCache()
	stamp := time.Now().UTC()
	failed := toolEvent("repo", "run-parent", "op-delegate", "tool.failed", stamp)
	failed.Data["error_type"] = "delegated_run_failed"
	failed.Data["effect"] = "uncertain"
	failed.Data["child_run_id"] = "run-parent/delegate/01"
	failed.Data["child_ops_total"] = float64(3)
	failed.Data["child_ops_unresolved"] = float64(1)
	server := journalStub(t,
		toolEvent("repo", "run-parent", "op-delegate", "tool.started", stamp),
		failed,
	)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "operator"}

	operations, err := activities.UncertainOperations(context.Background(), "repo", stubLiveness{})
	require.NoError(t, err)
	require.Len(t, operations, 1)
	operation := operations[0]
	require.Equal(t, "failed_uncertain", operation.Reason)
	require.Equal(t, "delegated_run_failed", operation.ErrorType)
	require.Equal(t, "run-parent/delegate/01", operation.ChildRunID)
	require.Equal(t, 3, operation.ChildOpsTotal)
	require.Equal(t, 1, operation.ChildOpsUnresolved)
}

func TestUncertainOperationsWindowExcludesAncientHistory(t *testing.T) {
	resetOpsCache()
	// Two identical unresolved crash-window operations: one recent, one far
	// beyond the default 7d scan window. The ancient one must not surface —
	// the window is what keeps the per-poll listing bounded (see
	// defaultOperationsWindow).
	old := time.Now().UTC().Add(-30 * 24 * time.Hour)
	recent := time.Now().UTC().Add(-time.Hour)
	server := journalStub(t,
		toolEvent("omni", "run-ancient", "op-ancient", "tool.started", old),
		toolEvent("omni", "run-fresh", "op-fresh", "tool.started", recent),
	)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "operator"}

	operations, err := activities.UncertainOperations(context.Background(), "omni", stubLiveness{})
	require.NoError(t, err)
	require.Len(t, operations, 1)
	require.Equal(t, "op-fresh", operations[0].OperationID)
}

func TestUncertainOperationsWindowIsConfigurable(t *testing.T) {
	resetOpsCache()
	// A shorter configured window must exclude events the default would keep:
	// proof the Activities field, not just the constant, drives the scan.
	old := time.Now().UTC().Add(-72 * time.Hour)
	server := journalStub(t,
		toolEvent("omni", "run-old", "op-old", "tool.started", old),
	)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "operator", OperationsWindow: 24 * time.Hour}

	operations, err := activities.UncertainOperations(context.Background(), "omni", stubLiveness{})
	require.NoError(t, err)
	require.Empty(t, operations)
}

func TestToolEventsStopsAtPageCap(t *testing.T) {
	// A journal that always answers with another page (pathological cursor or
	// bug) must not turn one listing call into an endless walk.
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		_ = json.NewEncoder(w).Encode(map[string]any{"events": []observation.Event{}, "count": 0, "next_cursor": "more"})
	}))
	t.Cleanup(server.Close)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "operator"}

	events, truncated, err := activities.toolEvents(context.Background(), "omni", "tool.started", time.Now().UTC().Add(-time.Hour))
	require.NoError(t, err)
	require.Empty(t, events)
	require.True(t, truncated)
	require.Equal(t, toolEventsMaxPages, requests)
}

// resetOpsCache isolates the shared uncertain-operations cache between tests:
// the cache is process-global, and every test uses the same "repo" project.
func resetOpsCache() {
	opsCacheMu.Lock()
	opsCache = map[string]opsCacheEntry{}
	opsCacheMu.Unlock()
}
