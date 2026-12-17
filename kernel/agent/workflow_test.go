package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/observation"
	enums "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

// registerExtraction registers a stub knowledge-extraction activity so
// completed runs exercise the extraction phase without a model.
// eventRecorder accumulates observation events from RecordEvent mocks.
// Activity mocks run on separate goroutines, so the shared slice is guarded
// by a mutex; assertions read a snapshot after the workflow completes.
type eventRecorder struct {
	mu     sync.Mutex
	events []observation.Event
}

func (r *eventRecorder) record(event observation.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

// snapshot returns a copy of the recorded events; assertions index and take
// pointers into the returned slice freely, the recorder keeps working.
func (r *eventRecorder) snapshot() []observation.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	events := make([]observation.Event, len(r.events))
	copy(events, r.events)
	return events
}

func newEventRecorder() *eventRecorder { return &eventRecorder{} }

// callCounter is a mutex-guarded invocation counter for activity mocks: the
// Temporal test environment runs activity mocks on separate goroutines, so a
// bare `calls++` shared across invocations is the same lost-update race the
// eventRecorder guards against.
type callCounter struct {
	mu    sync.Mutex
	calls int
}

// bump records one invocation and returns its 1-based ordinal.
func (c *callCounter) bump() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return c.calls
}

// count reads the counter after the workflow has settled.
func (c *callCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func newCallCounter() *callCounter { return &callCounter{} }

// durationLog accumulates ordered duration samples (activity-mock probes of
// ScheduleToCloseTimeout); guarded for the same reason as callCounter.
type durationLog struct {
	mu     sync.Mutex
	values []time.Duration
}

// add records one duration sample.
func (l *durationLog) add(value time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.values = append(l.values, value)
}

// snapshot returns a copy of the recorded samples.
func (l *durationLog) snapshot() []time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	values := make([]time.Duration, len(l.values))
	copy(values, l.values)
	return values
}

// promptLog accumulates prompts captured by activity mocks (e.g. plan task
// prompts); guarded for the same reason as callCounter: parallel plan tasks
// run the mock on separate goroutines, so a bare append to a shared slice
// races.
type promptLog struct {
	mu      sync.Mutex
	prompts []string
}

// add records one prompt.
func (p *promptLog) add(prompt string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prompts = append(p.prompts, prompt)
}

// snapshot returns a copy of the recorded prompts; assertions read it after
// the workflow has settled.
func (p *promptLog) snapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	prompts := make([]string, len(p.prompts))
	copy(prompts, p.prompts)
	return prompts
}

func newPromptLog() *promptLog { return &promptLog{} }

// resolvedRuns is a mutex-guarded set of child run ids recorded by the
// ResolveAgent mock: plan tasks resolve on parallel goroutines, so a bare
// map write races like a bare slice append.
type resolvedRuns struct {
	mu   sync.Mutex
	runs map[string]bool
}

// mark records one resolved run id.
func (r *resolvedRuns) mark(runID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs[runID] = true
}

// marked reads whether the run id was resolved; assertions call it after the
// workflow has settled.
func (r *resolvedRuns) marked(runID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runs[runID]
}

func newResolvedRuns() *resolvedRuns { return &resolvedRuns{runs: map[string]bool{}} }

func registerExtraction(env *testsuite.TestWorkflowEnvironment, result KnowledgeExtractResult, err error) {
	env.RegisterActivityWithOptions(func(context.Context, KnowledgeExtractRequest) (KnowledgeExtractResult, error) {
		return result, err
	}, activity.RegisterOptions{Name: ActivityExtractKnowledge})
}

// registerExtractionChild wires a no-op KnowledgeExtraction child workflow so
// finished AgentRun tests can hand off without dragging the extraction
// pipeline (and its activity mocks) into every environment. Tests that
// execute KnowledgeExtractionWorkflow top-level must NOT use this helper —
// the mock would swallow the real execution.
func registerExtractionChild(env *testsuite.TestWorkflowEnvironment) {
	env.RegisterWorkflowWithOptions(KnowledgeExtractionWorkflow, workflow.RegisterOptions{Name: KnowledgeExtractionWorkflowName})
	env.OnWorkflow(KnowledgeExtractionWorkflowName, mock.Anything, mock.Anything).Return(nil)
}

func TestMCPToolFailureDoesNotExposeRemoteError(t *testing.T) {
	message := toolFailureMessage("mcp__write_file", errors.New("response lost; token=secret"))
	if strings.Contains(message, "secret") || !strings.Contains(message, "uncertain") {
		t.Fatalf("unexpected MCP failure message: %q", message)
	}
}

func TestRejectedToolArgumentsAreReportedAsFixable(t *testing.T) {
	rejected := temporal.NewNonRetryableApplicationError("command must be an array of strings", "InvalidToolArguments", nil)
	message := toolFailureMessage("run_command", rejected)
	if !strings.Contains(message, "no effect") || !strings.Contains(message, "array of strings") {
		t.Fatalf("argument rejection must explain the fix: %q", message)
	}
	uncertain := toolFailureMessage("run_command", errors.New("docker daemon gone"))
	if !strings.Contains(uncertain, "uncertain") {
		t.Fatalf("execution failures keep the uncertain-effect caution: %q", uncertain)
	}
}

func TestRuntimeActivationKeysNormalizeVolatileErrorDetails(t *testing.T) {
	first := runtimeActivation{Trigger: "tool.failed", Tool: "mcp__github__issues", ErrorClass: "activity_failed", ToolResult: "request 19382 timed out for 550e8400-e29b-41d4-a716-446655440000"}
	second := runtimeActivation{Trigger: "tool.failed", Tool: "mcp__github__issues", ErrorClass: "activity_failed", ToolResult: "request 98765 timed out for 123e4567-e89b-12d3-a456-426614174000"}
	if runtimeActivationKey(first) != runtimeActivationKey(second) {
		t.Fatal("volatile request ids must not defeat situation deduplication")
	}
	second.ToolResult = "permission denied by repository policy"
	if runtimeActivationKey(first) == runtimeActivationKey(second) {
		t.Fatal("distinct failure situations must have distinct activation keys")
	}
	second.ToolResult = first.ToolResult
	second.MCPServer = "another-server"
	if runtimeActivationKey(first) == runtimeActivationKey(second) {
		t.Fatal("identical tool failures on different MCP servers must remain distinct")
	}
	if runtimeActivationID("run-a", runtimeActivationKey(first)) == runtimeActivationID("run-b", runtimeActivationKey(first)) {
		t.Fatal("activation ids must be scoped to their run")
	}
	if runtimeActivationErrorClass(errors.New("provider returned 429: rate limit exceeded")) != "rate_limited" || runtimeActivationErrorClass(errors.New("provider returned 500: service failed")) == "rate_limited" {
		t.Fatal("failure classes must retain actionable distinctions when numeric details are normalized")
	}
}

func TestRuntimeActivationBlocksPolicyAndArgumentErrors(t *testing.T) {
	for _, kind := range []string{"InvalidToolArguments", "ToolNotAllowed", "FilesystemDenied", "NetworkDisabled"} {
		if !runtimeActivationBlocked(temporal.NewNonRetryableApplicationError("rejected before execution", kind, nil)) {
			t.Errorf("%s must not trigger knowledge activation", kind)
		}
	}
	if runtimeActivationBlocked(errors.New("remote service unavailable")) {
		t.Fatal("execution failures should remain eligible for activation")
	}
}

func TestRuntimeActivationSeparatesRetrievalTimeoutFromFailure(t *testing.T) {
	status, reason := runtimeActivationRetrievalFailure(errors.New("activity timeout: context deadline exceeded"))
	if status != "timeout" || reason != "retrieval_timeout" {
		t.Fatalf("timeout classification = %s/%s", status, reason)
	}
	status, reason = runtimeActivationRetrievalFailure(errors.New("connection refused"))
	if status != "error" || reason != "retrieval_failed" {
		t.Fatalf("error classification = %s/%s", status, reason)
	}
}

func TestRuntimeHintBudgetIsStrictAndTracksInjectedHintsOnly(t *testing.T) {
	hints := []Hint{{KnowledgeID: "k1", Proposition: "The deployment token expires every hour and requires refresh", State: "confirmed", MatchedBy: []string{"term:deployment"}}}
	for _, used := range []int{maxDynamicActivationTokens, maxDynamicActivationTokens + 1} {
		if got := renderRuntimeHints(hints, used, maxDynamicActivationTokens, maxDynamicActivationTokensEach); got.Block != "" || got.Tokens != 0 || len(got.KeptIDs) != 0 {
			t.Errorf("tokens already used %d: unexpected render %#v", used, got)
		}
	}
	first := renderRuntimeHints(hints, maxDynamicActivationTokens-maxDynamicActivationTokensEach, maxDynamicActivationTokens, maxDynamicActivationTokensEach)
	if first.Block == "" || first.Tokens > maxDynamicActivationTokensEach || len(first.KeptIDs) != 1 {
		t.Fatalf("first hint should fit the remaining per-activation budget: %#v", first)
	}
	remaining := 150
	last := renderRuntimeHints(hints, maxDynamicActivationTokens-remaining, maxDynamicActivationTokens, maxDynamicActivationTokensEach)
	if last.Tokens > remaining {
		t.Fatalf("last hint exceeded remaining run budget: %d > %d", last.Tokens, remaining)
	}
}

func TestRuntimeActivationTextIsRedactedAndBounded(t *testing.T) {
	input := strings.Repeat("diagnostic ", 8100) + " token=private-value"
	got := boundedActivationText(input)
	if len([]rune(got)) > 8000 || strings.Contains(got, "private-value") {
		t.Fatalf("activation text exceeded limit or retained a credential (runes=%d)", len([]rune(got)))
	}
}

func TestEventScopeIncludesProjectAndRun(t *testing.T) {
	first := eventScope("source-a", "project-a", "run-1")
	if first != eventScope("source-a", "project-a", "run-1") {
		t.Fatal("event scope must be stable")
	}
	if first == eventScope("source-a", "project-b", "run-1") || first == eventScope("source-a", "project-a", "run-2") || first == eventScope("source-b", "project-a", "run-1") {
		t.Fatal("event IDs must be isolated by project and run")
	}
}

// TestAgentRunRememberManyRecordsAtomicItems: the bulk-knowledge tool records
// one knowledge.proposed per non-empty candidate and reports the honest count.
func TestAgentRunRememberManyRecordsAtomicItems(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		if err := event.Validate(); err != nil {
			return err
		}
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	modelCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		names := map[string]bool{}
		for _, tool := range request.Tools {
			names[tool.Name] = true
		}
		if !names["remember_many"] {
			t.Fatalf("model request missing bulk tool remember_many: %#v", request.Tools)
		}
		modelCalls++
		if modelCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "remember-many-1", Name: "remember_many", Args: map[string]any{"items": []any{
				map[string]any{"proposition": "The billing domain is covered by tests A, B, C in e2e/billing/"},
				map[string]any{"proposition": "Auth uses JWT with 15-minute expiry"},
				map[string]any{"proposition": "   "}, // empty after trim: skipped
			}}}}}, nil
		}
		return llm.Completion{Content: "memorized"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-2", Project: "repo-a", TaskID: "task-2", ActorID: "lead", Prompt: "memorize the test map", MaxTurns: 3})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())

	proposed := 0
	recorded := recorder.snapshot()
	for _, event := range recorded {
		if event.Type == "knowledge.proposed" {
			proposed++
		}
	}
	require.Equal(t, 2, proposed, "exactly the two non-empty candidates must be proposed")
}

func TestAgentRunRecordsApprovalAndKnowledgeTrajectory(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		if err := event.Validate(); err != nil {
			return err
		}
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	modelCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if len(request.Messages) == 0 {
			t.Fatalf("unexpected model request: %#v", request)
		}
		// Kernel tools grow over time (triggers, skills); assert the ones this
		// trajectory exercises instead of an exact count.
		names := make(map[string]bool, len(request.Tools))
		for _, tool := range request.Tools {
			names[tool.Name] = true
		}
		for _, required := range []string{"remember", "request_approval", "skill_inspect"} {
			if !names[required] {
				t.Fatalf("model request missing kernel tool %q: %#v", required, request.Tools)
			}
		}
		modelCalls++
		switch modelCalls {
		case 1:
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "approval-1", Name: "request_approval", Args: map[string]any{"action": "apply patch", "reason": "write change"}}}}, nil
		case 2:
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "remember-1", Name: "remember", Args: map[string]any{"proposition": "The fix is verified", "evidence": []any{"test-run-1"}}}}}, nil
		default:
			return llm.Completion{Content: "completed"}, nil
		}
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(ApprovalSignal, Approval{OperationID: "run-1/turn/01/approval-1", Approved: true, ActorID: "reviewer-1", Reason: "reviewed"})
	}, time.Second)
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-1", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "verify the fix", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status)
	require.Equal(t, "completed", result.Answer)
	require.Equal(t, 3, result.Turns)

	types := make(map[string]bool)
	recorded := recorder.snapshot()
	for index, event := range recorded {
		types[event.Type] = true
		if index > 0 {
			require.Equal(t, recorded[index-1].EventID, event.Context.ParentEventID)
		}
		require.Equal(t, "repo-a", event.Context.Project)
		require.NotEmpty(t, event.Context.Run)
	}
	for _, expected := range []string{"run.started", "model.started", "model.completed", "approval.requested", "approval.granted", "knowledge.proposed", "tool.completed", "run.completed"} {
		require.True(t, types[expected], "missing %s in recorded event stream", expected)
	}
}

func TestAgentRunNudgeCancelsStuckModelCallAndRetries(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		if err := event.Validate(); err != nil {
			return err
		}
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	modelCalls := newCallCounter()
	env.RegisterActivityWithOptions(func(ctx context.Context, request ModelRequest) (llm.Completion, error) {
		if modelCalls.bump() == 1 {
			// A stuck provider: the call parks until the kernel cancels it.
			<-ctx.Done()
			return llm.Completion{}, ctx.Err()
		}
		return llm.Completion{Content: "completed"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(NudgeSignal, Nudge{Turn: 1, ActorID: "human-1"})
	}, time.Second)
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-nudge", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "verify the fix", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status)
	require.Equal(t, 2, modelCalls.count(), "the stuck attempt must be cancelled and retried exactly once")

	var nudged []observation.Event
	recorded := recorder.snapshot()
	for _, event := range recorded {
		if event.Type == "model.nudged" {
			nudged = append(nudged, event)
		}
	}
	require.NotEmpty(t, nudged, "the applied nudge must be journaled as model.nudged")
	require.Equal(t, "1", fmt.Sprintf("%v", nudged[0].Data["turn"]))
	require.Equal(t, "human-1", nudged[0].Data["actor_id"])
}

// budgetProbeWorkflow drives executeModelWithNudge directly with tiny
// timeouts so the nudge budget semantics can be asserted without the full
// AgentRun ladder (the fixed +5m schedule-to-close padding makes the real
// options far too slow for a wall-clock-paced test environment).
func budgetProbeWorkflow(ctx workflow.Context, opts workflow.ActivityOptions) error {
	recordCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 2 * time.Second, ScheduleToCloseTimeout: 2 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	state := &eventState{run: RunInput{RunID: "probe-run", Project: "repo-a", ActorID: "lead", SourceID: "probe-src"}, eventScope: eventScope("probe-src", "repo-a", "probe-run")}
	var completion llm.Completion
	return executeModelWithNudge(ctx, recordCtx, state, opts, ModelRequest{RunID: "probe-run", Turn: 1, Project: "repo-a"}, 1, &completion)
}

// Nudging must not extend the total patience of a model call: every retry
// gets only the remaining ScheduleToClose budget, so two nudges cannot turn a
// 6s budget into 6+6+6s of life support for a dead provider. The parked
// provider never answers; the probe measures the mock-clock time the whole
// ladder was allowed to run — with the budget honored it dies by the original
// deadline, with a per-retry reset it would run past it.
func TestNudgeDoesNotResetScheduleToCloseBudget(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(budgetProbeWorkflow, workflow.RegisterOptions{Name: "budgetProbeWorkflow"})
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		return event.Validate()
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	modelCalls := newCallCounter()
	var scheduleToClose durationLog
	env.RegisterActivityWithOptions(func(ctx context.Context, request ModelRequest) (llm.Completion, error) {
		modelCalls.bump()
		if activity.IsActivity(ctx) {
			scheduleToClose.add(activity.GetInfo(ctx).ScheduleToCloseTimeout)
		}
		// A provider that never answers: every attempt parks until cancelled.
		<-ctx.Done()
		return llm.Completion{}, ctx.Err()
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(NudgeSignal, Nudge{Turn: 1, ActorID: "human-1"})
	}, 2*time.Second)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(NudgeSignal, Nudge{Turn: 1, ActorID: "human-2"})
	}, 3*time.Second)

	const budget = 6 * time.Second
	// StartToClose must outlive the first nudge (t=2s): with both timers due at
	// the same mock instant the activity timeout can win the race and end the
	// probe before any nudge is applied, which is not what this test is about.
	opts := workflow.ActivityOptions{StartToCloseTimeout: 4 * time.Second, ScheduleToCloseTimeout: budget, RetryPolicy: &temporal.RetryPolicy{InitialInterval: 100 * time.Millisecond, MaximumInterval: time.Second, MaximumAttempts: 5}}
	env.ExecuteWorkflow("budgetProbeWorkflow", opts)
	require.True(t, env.IsWorkflowCompleted())
	require.Error(t, env.GetWorkflowError(), "a provider that never answers must fail the model call")
	scheduleToCloseValues := scheduleToClose.snapshot()
	require.Equal(t, 3, modelCalls.count(), "first call + two nudged retries")
	require.Len(t, scheduleToCloseValues, 3)
	// The first call gets the whole budget; every nudge retry must get only
	// the REMAINING budget (second retry at mock t=3s: 6s-3s=3s left), never
	// a fresh full-budget window.
	require.Equal(t, budget, scheduleToCloseValues[0])
	require.LessOrEqual(t, scheduleToCloseValues[1], budget-2*time.Second, "first nudge retry must inherit the remaining budget, not a fresh one")
	require.LessOrEqual(t, scheduleToCloseValues[2], budget-3*time.Second, "second nudge retry must inherit the remaining budget, not a fresh one")
}

func TestAgentRunAskHumanDeliversResponseAndRecordsTrajectory(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		if err := event.Validate(); err != nil {
			return err
		}
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	notified := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request NotifyChannelRequest) (NotificationDelivery, error) {
		notified++
		require.Equal(t, "run-1", request.RunID)
		require.Equal(t, "postgres", request.Options[0])
		return NotificationDelivery{Recipient: "lead", Channel: "web", Status: "delivered"}, nil
	}, activity.RegisterOptions{Name: ActivityNotifyChannel})
	closed := 0
	env.RegisterActivityWithOptions(func(_ context.Context, input CloseHumanRequestInput) error {
		closed++
		require.Equal(t, "run-1/turn/01/ask-1", input.OperationID)
		require.Equal(t, "answered", input.Status)
		require.Equal(t, "postgres", input.Response)
		return nil
	}, activity.RegisterOptions{Name: ActivityCloseHumanRequest})
	modelCalls := 0
	var answerSeen string
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		modelCalls++
		if modelCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "ask-1", Name: "ask_human", Args: map[string]any{"question": "Which database should I use?", "context": "Setting up the service", "options": []any{"postgres", "sqlite"}, "timeout_sec": 120}}}}, nil
		}
		// The tool result from turn 1 must carry the human's answer verbatim.
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "Human response:") {
				answerSeen = message.Content
			}
		}
		return llm.Completion{Content: "completed"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(ApprovalSignal, Approval{OperationID: "run-1/turn/01/ask-1", Approved: true, ActorID: "human-1", Response: "postgres"})
	}, time.Second)
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-1", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "set up the database", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status)
	require.Contains(t, answerSeen, "Human response: postgres")

	types := make(map[string]bool)
	recorded := recorder.snapshot()
	for _, event := range recorded {
		types[event.Type] = true
	}
	for _, expected := range []string{"human.requested", "human.answered", "notification.sent", "tool.completed", "run.completed"} {
		require.True(t, types[expected], "missing %s in recorded event stream", expected)
	}
	for _, forbidden := range []string{"approval.requested", "approval.granted"} {
		require.False(t, types[forbidden], "ask_human must not emit approval events, found %s", forbidden)
	}
	require.Equal(t, 1, notified, "the question is delivered exactly once")
	require.Equal(t, 1, closed, "the request row is closed exactly once")
}

// execution.mandate.request (§7): тулза создаёт мандат и карточку, затем ран
// останавливается до решения человека. Решение прилетает ApprovalSignal по
// ключу карточки (hreq-<mandate_id>) — как из веба, так и из десктопа.
func TestAgentRunMandateRequestBlocksUntilDecision(t *testing.T) {
	const mandateID = "mand-req-1"
	toolText := "Запрос полномочий создан и ожидает решения пользователя (§7). Полномочия НЕ выданы.\n" +
		"target_handle: " + mandateID + "\nstatus: requested\ntarget: Стенд 99 (target-1)\noperations: shell.exec\n"
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		if err := event.Validate(); err != nil {
			return err
		}
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	var asked bool
	env.RegisterActivityWithOptions(func(_ context.Context, request ToolRequest) (ToolResult, error) {
		require.Equal(t, "execution.mandate.request", request.Name)
		return ToolResult{Content: toolText}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	env.RegisterActivityWithOptions(func(_ context.Context, request NotifyChannelRequest) (NotificationDelivery, error) {
		asked = true
		require.Equal(t, mandateRequestWaitKey(mandateID), request.OperationID)
		require.Equal(t, "run-1", request.RunID)
		require.Equal(t, "fail", request.TimeoutPolicy)
		return NotificationDelivery{Recipient: "lead", Channel: "web", Status: "delivered"}, nil
	}, activity.RegisterOptions{Name: ActivityNotifyChannel})
	closed := 0
	env.RegisterActivityWithOptions(func(_ context.Context, input CloseHumanRequestInput) error {
		closed++
		return nil
	}, activity.RegisterOptions{Name: ActivityCloseHumanRequest})
	var answerSeen string
	modelCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		modelCalls++
		if modelCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "mand-1", Name: "execution.mandate.request", Args: map[string]any{"target_id": "target-1", "operations": []any{"shell.exec"}, "timeout_sec": 120}}}}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "Решение пользователя по мандату") {
				answerSeen = message.Content
			}
		}
		return llm.Completion{Content: "completed"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(ApprovalSignal, Approval{OperationID: mandateRequestWaitKey(mandateID), Approved: true, ActorID: "human-1", Values: map[string]any{"decision": "grant_scoped_permission", "granted_mandate_id": mandateID, "mandate_status": "active"}})
	}, time.Second)
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-1", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the tests on the stand", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status)
	require.True(t, asked, "the mandate card is delivered once")
	require.Contains(t, answerSeen, "выдан")
	require.Contains(t, answerSeen, mandateID)

	types := make(map[string]bool)
	for _, event := range recorder.snapshot() {
		types[event.Type] = true
	}
	for _, expected := range []string{"human.requested", "human.answered", "notification.sent", "tool.completed", "run.completed"} {
		require.True(t, types[expected], "missing %s in recorded event stream", expected)
	}
	// Мандат-запрос — не approval-запрос: сигналов approval.* быть не должно.
	for _, forbidden := range []string{"approval.requested", "approval.granted"} {
		require.False(t, types[forbidden], "mandate request must not emit approval events, found %s", forbidden)
	}
	require.Equal(t, 0, closed, "the decision endpoint closes the card, not the workflow")
}

// Отказ человека: ран возобновляется с human.rejected, тулза завершается без
// сбоя (решение получено), модель получает прямой запрет на обход.
func TestAgentRunMandateRequestRejected(t *testing.T) {
	const mandateID = "mand-req-2"
	toolText := "Запрос полномочий создан и ожидает решения пользователя (§7). Полномочия НЕ выданы.\n" +
		"target_handle: " + mandateID + "\nstatus: requested\ntarget: Стенд 99 (target-1)\noperations: shell.exec\n"
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		return ToolResult{Content: toolText}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	env.RegisterActivityWithOptions(func(context.Context, NotifyChannelRequest) (NotificationDelivery, error) {
		return NotificationDelivery{Recipient: "lead", Channel: "web", Status: "delivered"}, nil
	}, activity.RegisterOptions{Name: ActivityNotifyChannel})
	var answerSeen string
	modelCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		modelCalls++
		if modelCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "mand-2", Name: "execution.mandate.request", Args: map[string]any{"target_id": "target-1", "operations": []any{"shell.exec"}}}}}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "Решение пользователя по мандату") {
				answerSeen = message.Content
			}
		}
		return llm.Completion{Content: "completed"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(ApprovalSignal, Approval{OperationID: mandateRequestWaitKey(mandateID), Approved: false, ActorID: "human-1", Reason: "не в этом ране"})
	}, time.Second)
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-1", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the tests", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status)
	require.Contains(t, answerSeen, "отказ")

	types := make(map[string]bool)
	for _, event := range recorder.snapshot() {
		types[event.Type] = true
	}
	for _, expected := range []string{"human.requested", "human.rejected", "notification.sent", "tool.completed", "run.completed"} {
		require.True(t, types[expected], "missing %s in recorded event stream", expected)
	}
	require.False(t, types["tool.failed"], "a rejected mandate is a completed tool call with a decision, not a failure")
}

// Нет решения за отведённое время: карточка закрывается expired, тулза
// завершается сбоем — среда остаётся заблокированной (fail-closed), модель
// получает прямой запрет на повторные попытки доступа.
func TestAgentRunMandateRequestTimeout(t *testing.T) {
	const mandateID = "mand-req-3"
	toolText := "Запрос полномочий создан и ожидает решения пользователя (§7). Полномочия НЕ выданы.\n" +
		"target_handle: " + mandateID + "\nstatus: requested\ntarget: Стенд 99 (target-1)\noperations: shell.exec\n"
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		return ToolResult{Content: toolText}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	env.RegisterActivityWithOptions(func(context.Context, NotifyChannelRequest) (NotificationDelivery, error) {
		return NotificationDelivery{Recipient: "lead", Channel: "web", Status: "delivered"}, nil
	}, activity.RegisterOptions{Name: ActivityNotifyChannel})
	closed := ""
	env.RegisterActivityWithOptions(func(_ context.Context, input CloseHumanRequestInput) error {
		closed = input.Status
		return nil
	}, activity.RegisterOptions{Name: ActivityCloseHumanRequest})
	modelCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		modelCalls++
		if modelCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "mand-3", Name: "execution.mandate.request", Args: map[string]any{"target_id": "target-1", "operations": []any{"shell.exec"}, "timeout_sec": 1}}}}, nil
		}
		return llm.Completion{Content: "completed"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-1", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the tests", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status)
	require.Equal(t, "expired", closed)

	types := make(map[string]bool)
	for _, event := range recorder.snapshot() {
		types[event.Type] = true
	}
	require.True(t, types["human.timed_out"], "missing human.timed_out")
	// Как у ask_human с policy=fail: сбой фиксируется флагом траектории
	// (turnActivations), журнал завершается tool.completed с текстом отказа.
	require.True(t, types["tool.completed"], "missing tool.completed")
	require.False(t, types["tool.failed"], "timeout mirrors the ask_human fail policy: no separate tool.failed event")
}

// Отмена рана в ожидании ответа ask_human: вопрос уже никому не решить —
// строка закрывается «cancelled» и журналируется human.cancelled, чтобы
// плитка веба и «Waiting for Me» десктопа не висели открытыми вечно
// (решение по такой карточке отвечает 409 run_finished).
func TestAgentRunAskHumanCancelledWithRunClosesQuestion(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		if err := event.Validate(); err != nil {
			return err
		}
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	env.RegisterActivityWithOptions(func(context.Context, NotifyChannelRequest) (NotificationDelivery, error) {
		return NotificationDelivery{Recipient: "lead", Channel: "web", Status: "delivered"}, nil
	}, activity.RegisterOptions{Name: ActivityNotifyChannel})
	var closedID, closedStatus string
	env.RegisterActivityWithOptions(func(_ context.Context, input CloseHumanRequestInput) error {
		closedID, closedStatus = input.OperationID, input.Status
		return nil
	}, activity.RegisterOptions{Name: ActivityCloseHumanRequest})
	modelCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		modelCalls++
		if modelCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "ask-1", Name: "ask_human", Args: map[string]any{"question": "Which database should I use?", "options": []any{"postgres", "sqlite"}, "timeout_sec": 120}}}}, nil
		}
		return llm.Completion{Content: "completed"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	// Ответа не шлём: ран отменяют, пока вопрос висит открытым.
	env.RegisterDelayedCallback(func() {
		env.CancelWorkflow()
	}, time.Second)
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-1", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "set up the database", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.Error(t, env.GetWorkflowError(), "the run was cancelled — it must not complete as successful")
	require.Equal(t, "run-1/turn/01/ask-1", closedID)
	require.Equal(t, "cancelled", closedStatus)

	types := make(map[string]bool)
	for _, event := range recorder.snapshot() {
		types[event.Type] = true
	}
	require.True(t, types["human.cancelled"], "missing human.cancelled — the open question tile would hang in web trace/chat and the desktop inbox")
	require.True(t, types["run.cancelled"], "missing run.cancelled")
	require.False(t, types["tool.completed"], "a cancelled wait never completes the tool")
}

// Отмена рана в ожидании решения по мандату: карточка согласования закрывается
// «cancelled» и журналируется human.cancelled по ключу карточки — и веб, и
// десктоп перестают показывать живой запрос. Сам мандат остаётся «requested»
// (fail-closed): его догоняет ленивый sweep терминальных ранов.
func TestAgentRunMandateRequestCancelledWithRunClosesCard(t *testing.T) {
	const mandateID = "mand-req-cancel"
	toolText := "Запрос полномочий создан и ожидает решения пользователя (§7). Полномочия НЕ выданы.\n" +
		"target_handle: " + mandateID + "\nstatus: requested\ntarget: Стенд 99 (target-1)\noperations: shell.exec\n"
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		return ToolResult{Content: toolText}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	env.RegisterActivityWithOptions(func(context.Context, NotifyChannelRequest) (NotificationDelivery, error) {
		return NotificationDelivery{Recipient: "lead", Channel: "web", Status: "delivered"}, nil
	}, activity.RegisterOptions{Name: ActivityNotifyChannel})
	var closedID, closedStatus string
	env.RegisterActivityWithOptions(func(_ context.Context, input CloseHumanRequestInput) error {
		closedID, closedStatus = input.OperationID, input.Status
		return nil
	}, activity.RegisterOptions{Name: ActivityCloseHumanRequest})
	modelCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		modelCalls++
		if modelCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "mand-c", Name: "execution.mandate.request", Args: map[string]any{"target_id": "target-1", "operations": []any{"shell.exec"}, "timeout_sec": 120}}}}, nil
		}
		return llm.Completion{Content: "completed"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterDelayedCallback(func() {
		env.CancelWorkflow()
	}, time.Second)
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-1", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the tests", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.Error(t, env.GetWorkflowError())
	require.Equal(t, mandateRequestWaitKey(mandateID), closedID)
	require.Equal(t, "cancelled", closedStatus)

	var cancelledData map[string]any
	for _, event := range recorder.snapshot() {
		if event.Type == "human.cancelled" {
			cancelledData = event.Data
		}
	}
	require.NotNil(t, cancelledData, "missing human.cancelled — the mandate card would hang open everywhere")
	require.Equal(t, mandateID, cancelledData["mandate_id"])
	require.Equal(t, mandateRequestWaitKey(mandateID), cancelledData["operation_id"])
}

func TestMatrixAskHumanWaitDoesNotSpendRunDeadline(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.RegisterActivityWithOptions(func(context.Context, observation.Event) error { return nil }, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	env.RegisterActivityWithOptions(func(_ context.Context, request NotifyChannelRequest) (NotificationDelivery, error) {
		require.Equal(t, 0, request.TimeoutSeconds)
		require.Equal(t, "$root", request.MatrixThread.RootEventID)
		return NotificationDelivery{Recipient: "owner", Channel: "matrix", Status: "delivered"}, nil
	}, activity.RegisterOptions{Name: ActivityNotifyChannel})
	env.RegisterActivityWithOptions(func(_ context.Context, input CloseHumanRequestInput) error {
		require.Equal(t, "answer", input.Response)
		return nil
	}, activity.RegisterOptions{Name: ActivityCloseHumanRequest})
	var calls int
	env.RegisterActivityWithOptions(func(context.Context, ModelRequest) (llm.Completion, error) {
		calls++
		if calls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "ask", Name: "ask_human", Args: map[string]any{
				// Без timeout_sec: тредовый вопрос ждёт владельца без дедлайна.
				"question": "Which version?",
			}}}}, nil
		}
		return llm.Completion{Content: "done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(ApprovalSignal, Approval{OperationID: "run-1/turn/01/ask", ActorID: "other", Approved: true, Response: "ignored"})
	}, time.Second)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(ApprovalSignal, Approval{OperationID: "run-1/turn/01/ask", ActorID: "owner", Approved: true, Response: "answer"})
	}, 48*time.Hour)
	env.ExecuteWorkflow("AgentRun", RunInput{
		RunID: "run-1", Project: "repo", TaskID: "task", ActorID: "owner", Prompt: "check version",
		MaxTurns: 4, TimeoutSeconds: 30, ApprovalTimeoutSeconds: 5,
		MatrixHumanThread: &MatrixHumanThread{OwnerID: "owner", RootEventID: "$root"},
	})
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status)
	require.Equal(t, 2, calls)
}

// Явный timeout_sec в тредовом вопросе даёт дедлайн: по истечении срабатывает
// timeout_policy (fallback) и ран продолжается вместо вечного ожидания.
func TestMatrixAskHumanExplicitTTLTimesOutAndContinues(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	env.RegisterActivityWithOptions(func(_ context.Context, request NotifyChannelRequest) (NotificationDelivery, error) {
		require.Equal(t, 1, request.TimeoutSeconds, "explicit TTL must reach the delivery (waiting hint + expires_at)")
		return NotificationDelivery{Recipient: "owner", Channel: "matrix", Status: "delivered"}, nil
	}, activity.RegisterOptions{Name: ActivityNotifyChannel})
	closed := ""
	env.RegisterActivityWithOptions(func(_ context.Context, input CloseHumanRequestInput) error {
		closed = input.Status
		return nil
	}, activity.RegisterOptions{Name: ActivityCloseHumanRequest})
	var calls int
	env.RegisterActivityWithOptions(func(context.Context, ModelRequest) (llm.Completion, error) {
		calls++
		if calls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "ask", Name: "ask_human", Args: map[string]any{
				"question": "Which variant?", "timeout_sec": 1, "timeout_policy": "fallback",
			}}}}, nil
		}
		return llm.Completion{Content: "done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{
		RunID: "run-ttl", Project: "repo", TaskID: "task", ActorID: "owner", Prompt: "work",
		MaxTurns: 4, TimeoutSeconds: 30, ApprovalTimeoutSeconds: 3600,
		MatrixHumanThread: &MatrixHumanThread{OwnerID: "owner", RootEventID: "$root"},
	})
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status, "TTL timeout with fallback must not park the run forever")
	require.Equal(t, 2, calls, "the run continues after the TTL timeout")
	require.Equal(t, "expired", closed)
	types := map[string]bool{}
	for _, event := range recorder.snapshot() {
		types[event.Type] = true
	}
	require.True(t, types["human.timed_out"], "missing human.timed_out")
}

// notify_human: односторонее уведомление в тред владельца — доставка без
// записи вопроса, ран не паркуется.
func TestAgentRunNotifyHumanDeliversWithoutPausing(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	notices := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request NotifyChannelRequest) (NotificationDelivery, error) {
		if strings.Contains(request.Question, "продолжаю с вариантом A") {
			require.True(t, request.OneWay, "notify_human must ride the one-way path")
			require.Empty(t, request.Recipient, "raw recipient passes through; the activity resolves the actor")
			notices++
		}
		return NotificationDelivery{Recipient: "owner", Channel: "matrix", Status: "delivered"}, nil
	}, activity.RegisterOptions{Name: ActivityNotifyChannel})
	var calls int
	env.RegisterActivityWithOptions(func(context.Context, ModelRequest) (llm.Completion, error) {
		calls++
		if calls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{
				{ID: "ask", Name: "ask_human", Args: map[string]any{
					"question": "Which variant?", "timeout_sec": 1, "timeout_policy": "fallback",
				}},
				{ID: "note", Name: "notify_human", Args: map[string]any{
					"message": "Ответа нет — продолжаю с вариантом A",
				}},
			}}, nil
		}
		return llm.Completion{Content: "done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{
		RunID: "run-note", Project: "repo", TaskID: "task", ActorID: "owner", Prompt: "work",
		MaxTurns: 4, MatrixHumanThread: &MatrixHumanThread{OwnerID: "owner", RootEventID: "$root"},
	})
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status)
	require.Equal(t, 2, calls)
	require.Equal(t, 1, notices, "exactly one one-way notice")
	types := map[string]bool{}
	for _, event := range recorder.snapshot() {
		types[event.Type] = true
	}
	require.True(t, types["notification.sent"], "missing notification.sent")
}

func TestAgentRunTimesOutAnUnansweredApproval(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error { recorder.record(event); return nil }, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	modelCalls := 0
	env.RegisterActivityWithOptions(func(context.Context, ModelRequest) (llm.Completion, error) {
		modelCalls++
		if modelCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "approval-1", Name: "request_approval", Args: map[string]any{"action": "write"}}}}, nil
		}
		return llm.Completion{Content: "approval expired"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "timeout-run", Project: "repo-a", Prompt: "write", ApprovalTimeoutSeconds: 2})
	require.NoError(t, env.GetWorkflowError())
	types := map[string]bool{}
	recorded := recorder.snapshot()
	for _, event := range recorded {
		types[event.Type] = true
	}
	require.True(t, types["approval.requested"])
	require.True(t, types["approval.timed_out"])
	require.False(t, types["approval.granted"])
}

func TestAgentRunRecordsGeneratedTitle(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error { recorder.record(event); return nil }, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	env.RegisterActivityWithOptions(func(context.Context, TitleRequest) (string, error) { return "Fix login timeout", nil }, activity.RegisterOptions{Name: ActivityGenerateTitle})
	env.RegisterActivityWithOptions(func(context.Context, ModelRequest) (llm.Completion, error) {
		return llm.Completion{Content: "done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-titled", Project: "repo-a", Prompt: "please fix the login timeout", MaxTurns: 1})
	require.NoError(t, env.GetWorkflowError())
	var started *observation.Event
	recorded := recorder.snapshot()
	for index := range recorded {
		if recorded[index].Type == "run.started" {
			started = &recorded[index]
			break
		}
	}
	require.NotNil(t, started, "run.started must be recorded")
	require.Equal(t, "Fix login timeout", started.Data["title"])
}

func TestApprovedToolOperationIsVisibleAndHashBound(t *testing.T) {
	run := func(t *testing.T, signalHash string) ([]observation.Event, bool) {
		var suite testsuite.WorkflowTestSuite
		env := suite.NewTestWorkflowEnvironment()
		env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
		registerExtractionChild(env)
		recorder := newEventRecorder()
		env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
			require.NoError(t, event.Validate())
			recorder.record(event)
			return nil
		}, activity.RegisterOptions{Name: ActivityRecordEvent})
		env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
		modelCalls := 0
		env.RegisterActivityWithOptions(func(context.Context, ModelRequest) (llm.Completion, error) {
			modelCalls++
			if modelCalls > 1 {
				return llm.Completion{Content: "tests complete"}, nil
			}
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "run_command", Args: map[string]any{"command": []any{"sh", "-c", "TOKEN=top-secret go test ./..."}}}}}, nil
		}, activity.RegisterOptions{Name: ActivityCallModel})
		executed := false
		env.RegisterActivityWithOptions(func(_ context.Context, request ToolRequest) (ToolResult, error) {
			executed = true
			require.Equal(t, "run-approval/turn/01/call-1", request.OperationID)
			return ToolResult{Content: "exit_code=0"}, nil
		}, activity.RegisterOptions{Name: ActivityRunTool})
		args := map[string]any{"command": []any{"sh", "-c", "TOKEN=top-secret go test ./..."}}
		if signalHash == "<correct>" {
			signalHash = operationArgumentsHash(args)
		}
		hash := signalHash
		env.RegisterDelayedCallback(func() {
			env.SignalWorkflow(ApprovalSignal, Approval{OperationID: "run-approval/turn/01/call-1", ArgumentsHash: hash, Approved: true, ActorID: "reviewer", Reason: "approved"})
		}, time.Second)
		registerExtraction(env, KnowledgeExtractResult{}, nil)
		env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-approval", Project: "repo-a", ActorID: "coder", Prompt: "run tests", ApprovalTimeoutSeconds: 3, ApprovalTools: []string{"run_command"}})
		require.NoError(t, env.GetWorkflowError())
		return recorder.snapshot(), executed
	}

	t.Run("matching approval runs the exact operation", func(t *testing.T) {
		events, executed := run(t, "<correct>")
		require.True(t, executed)
		byType := map[string]observation.Event{}
		for _, event := range events {
			byType[event.Type] = event
		}
		requested, granted := byType["approval.requested"], byType["approval.granted"]
		started, completed := byType["tool.started"], byType["tool.completed"]
		require.NotEmpty(t, requested.EventID)
		require.Less(t, indexEvent(events, "approval.requested"), indexEvent(events, "approval.granted"))
		require.Less(t, indexEvent(events, "approval.granted"), indexEvent(events, "tool.started"))
		require.Less(t, indexEvent(events, "tool.started"), indexEvent(events, "tool.completed"))
		require.Equal(t, requested.EventID, granted.Context.ParentEventID)
		require.Equal(t, granted.EventID, started.Context.ParentEventID)
		require.Equal(t, started.EventID, completed.Context.ParentEventID)
		for _, event := range []observation.Event{requested, granted, started, completed} {
			require.Equal(t, "run-approval/turn/01/call-1", event.Data["operation_id"])
			require.Equal(t, operationArgumentsHash(map[string]any{"command": []any{"sh", "-c", "TOKEN=top-secret go test ./..."}}), event.Data["arguments_hash"])
			require.Equal(t, "run-approval", event.Context.Run)
			require.Equal(t, "run-approval/turn/01", event.Data["frame_id"])
		}
		encoded, err := json.Marshal(requested)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), "top-secret")
		display := requested.Data["operation"].(map[string]any)["arguments"]
		require.Contains(t, fmt.Sprint(display), "[REDACTED]")
	})

	t.Run("mismatched hash cannot execute", func(t *testing.T) {
		events, executed := run(t, "sha256:not-the-requested-arguments")
		require.False(t, executed)
		require.Equal(t, -1, indexEvent(events, "tool.started"))
		require.Equal(t, -1, indexEvent(events, "tool.completed"))
		require.NotEqual(t, -1, indexEvent(events, "approval.rejected"))
		require.NotEqual(t, -1, indexEvent(events, "tool.blocked"))
	})
}

func TestSandboxAutoApprovalIsRecordedAndRunsWithoutHumanSignal(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error { recorder.record(event); return nil }, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	env.RegisterActivityWithOptions(func(context.Context, KnowledgeLookupQuery) (KnowledgeLookupResult, error) {
		return KnowledgeLookupResult{}, nil
	}, activity.RegisterOptions{Name: ActivityKnowledgeLookup})
	calls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		calls++
		if calls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "sandbox-call", Name: "run_command", Args: map[string]any{"command": []any{"go", "test", "./..."}}}}}, nil
		}
		return llm.Completion{Content: "tests passed"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	run := false
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		run = true
		return ToolResult{Content: "exit_code=0"}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "sandbox-auto", Project: "repo", Prompt: "run tests", WorkspacePath: "/workspace/task", AutoApproveTools: []string{"run_command"}})
	require.NoError(t, env.GetWorkflowError())
	require.True(t, run)
	events := recorder.snapshot()
	require.Equal(t, -1, indexEvent(events, "approval.requested"))
	require.Equal(t, -1, indexEvent(events, "approval.granted"))
	auto, started, completed := indexEvent(events, "approval.auto_granted"), indexEvent(events, "tool.started"), indexEvent(events, "tool.completed")
	require.GreaterOrEqual(t, auto, 0)
	require.Less(t, auto, started)
	require.Less(t, started, completed)
	autoEvent := events[auto]
	require.Equal(t, "sandbox.workspace.v1", autoEvent.Data["policy_id"])
	require.Equal(t, "sandbox-auto/turn/01/sandbox-call", autoEvent.Data["operation_id"])
	require.Equal(t, "/workspace/task", autoEvent.Data["workspace_path"])
}

func indexEvent(events []observation.Event, kind string) int {
	for index, event := range events {
		if event.Type == kind {
			return index
		}
	}
	return -1
}

func knowledgeEvents(events []observation.Event, kind string) []observation.Event {
	var matched []observation.Event
	for _, event := range events {
		if event.Type == kind {
			matched = append(matched, event)
		}
	}
	return matched
}

func TestAgentRunForcesFinalAnswerAtTurnLimit(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	var modelRequests []ModelRequest
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		modelRequests = append(modelRequests, request)
		if len(request.Tools) == 0 {
			return llm.Completion{Content: "final report"}, nil
		}
		return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "run_command", Args: map[string]any{"command": []any{"ls"}}}}}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	exit := 1
	env.RegisterActivityWithOptions(func(_ context.Context, _ ToolRequest) (ToolResult, error) {
		return ToolResult{Content: "exit_code=1\nboom", ExitCode: &exit}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "finale-run", Project: "repo", Prompt: "work", MaxTurns: 3, AutoApproveTools: []string{"run_command"}})
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "turn_limit", result.Status)
	require.Equal(t, "final report", result.Answer)
	require.Equal(t, 4, result.Turns)

	// Three loop calls with tools (the last one budget-aware) plus one forced
	// finale call without any tools.
	require.Len(t, modelRequests, 4)
	lastLoop, finale := modelRequests[2], modelRequests[3]
	require.NotEmpty(t, lastLoop.Tools)
	require.Empty(t, finale.Tools)
	require.Contains(t, lastLoop.Messages[len(lastLoop.Messages)-1].Content, "final turn with tools")
	require.Contains(t, finale.Messages[len(finale.Messages)-1].Content, "turn budget is exhausted")

	events := recorder.snapshot()
	var finaleStarted, runCompleted, summary bool
	for _, event := range events {
		switch event.Type {
		case "turn.started":
			if event.Data["forced_finale"] == true {
				finaleStarted = true
			}
		case "run.completed":
			runCompleted = event.Data["forced_finale"] == true && event.Data["final_answer"] == true && event.Data["status"] == "turn_limit"
		case "agent.summary":
			summary = event.Data["answer"] == "final report"
		}
	}
	require.True(t, finaleStarted, "missing forced finale turn.started")
	require.True(t, runCompleted, "run.completed must record the forced finale answer")
	require.True(t, summary, "agent.summary must carry the forced finale answer")
}

func TestDuplicateToolCallsWithinOneResponseExecuteOnce(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	calls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ ModelRequest) (llm.Completion, error) {
		calls++
		if calls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{
				{ID: "dup-1", Name: "run_command", Args: map[string]any{"command": []any{"go", "test", "./..."}}},
				{ID: "dup-2", Name: "run_command", Args: map[string]any{"command": []any{"go", "test", "./..."}}},
				{ID: "dup-3", Name: "run_command", Args: map[string]any{"command": []any{"go", "test", "./..."}}},
			}}, nil
		}
		return llm.Completion{Content: "done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	executions := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ ToolRequest) (ToolResult, error) {
		executions++
		exit := 0
		return ToolResult{Content: "exit_code=0\nok", ExitCode: &exit}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	lookups := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ KnowledgeLookupQuery) (KnowledgeLookupResult, error) {
		lookups++
		return KnowledgeLookupResult{}, nil
	}, activity.RegisterOptions{Name: ActivityKnowledgeLookup})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "dedup-batch", Project: "repo", Prompt: "work", MaxTurns: 2, AutoApproveTools: []string{"run_command"}})
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status)
	require.Equal(t, "done", result.Answer)
	// The identical batch executed exactly once.
	require.Equal(t, 1, executions)
	require.Equal(t, 1, lookups)
	events := recorder.snapshot()
	var originals, duplicates int
	for _, event := range events {
		if event.Type != "tool.completed" {
			continue
		}
		if _, ok := event.Data["duplicate_of"]; ok {
			duplicates++
			require.NotEmpty(t, event.Data["duplicate_of"])
		} else {
			originals++
		}
	}
	require.Equal(t, 1, originals)
	require.Equal(t, 2, duplicates)
}

func TestSuccessfulVerificationCommandsRecordExecutionKnowledge(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		if err := event.Validate(); err != nil {
			return err
		}
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	lookups := 0
	env.RegisterActivityWithOptions(func(_ context.Context, query KnowledgeLookupQuery) (KnowledgeLookupResult, error) {
		require.NotEmpty(t, query.Project)
		require.True(t, strings.HasPrefix(query.KnowledgeID, "auto/"))
		lookups++
		switch lookups {
		case 1:
			return KnowledgeLookupResult{}, nil
		case 2:
			return KnowledgeLookupResult{Exists: true, State: "proposed"}, nil
		}
		return KnowledgeLookupResult{Exists: true, State: "confirmed"}, nil
	}, activity.RegisterOptions{Name: ActivityKnowledgeLookup})
	calls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		calls++
		switch calls {
		case 1:
			return llm.Completion{ToolCalls: []llm.ToolCall{
				{ID: "verify-1", Name: "run_command", Args: map[string]any{"command": []any{"go", "test", "./..."}}},
				{ID: "list-1", Name: "run_command", Args: map[string]any{"command": []any{"ls", "-la"}}},
			}}, nil
		case 2:
			return llm.Completion{ToolCalls: []llm.ToolCall{
				{ID: "verify-2", Name: "run_command", Args: map[string]any{"command": []any{"go", "test", "./..."}}},
			}}, nil
		}
		return llm.Completion{Content: "verification recorded"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	exit := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ToolRequest) (ToolResult, error) {
		return ToolResult{Content: "exit_code=0\nok", ExitCode: &exit}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "knowledge-auto", Project: "repo", Prompt: "run tests", WorkspacePath: "/workspace/task", AutoApproveTools: []string{"run_command"}})
	require.NoError(t, env.GetWorkflowError())
	require.Equal(t, 2, lookups)

	events := recorder.snapshot()
	proposed := knowledgeEvents(recorder.snapshot(), "knowledge.proposed")
	confirmed := knowledgeEvents(recorder.snapshot(), "knowledge.confirmed")
	require.Len(t, proposed, 1)
	require.Len(t, confirmed, 1)

	first := proposed[0]
	require.Equal(t, "observation", first.Data["kind"])
	require.Equal(t, ExecutionObservationPolicy, first.Data["policy_id"])
	require.Equal(t, "go test ./...", first.Data["command"])
	require.True(t, strings.HasPrefix(first.Data["knowledge_id"].(string), "auto/"))
	require.Contains(t, first.Data["proposition"], "`go test ./...` exited 0")
	require.NotEmpty(t, first.Evidence)
	require.Equal(t, "execution", first.Evidence[0].Type)

	second := confirmed[0]
	require.Equal(t, first.Data["knowledge_id"], second.Data["knowledge_id"])
	require.Equal(t, ReverificationRule, second.Data["rule"])

	// The proposal and confirmation must follow the tool executions that
	// justify them, and the non-verification command must not produce knowledge.
	firstTool, secondTool := -1, -1
	for index, event := range events {
		if event.Type != "tool.completed" {
			continue
		}
		if strings.HasSuffix(event.Data["operation_id"].(string), "verify-1") {
			firstTool = index
		}
		if strings.HasSuffix(event.Data["operation_id"].(string), "verify-2") {
			secondTool = index
		}
	}
	require.Greater(t, firstTool, -1)
	require.Greater(t, secondTool, -1)
	require.Less(t, firstTool, indexEvent(events, "knowledge.proposed"))
	require.Less(t, secondTool, indexEvent(events, "knowledge.confirmed"))
	require.Len(t, knowledgeEvents(recorder.snapshot(), "tool.completed"), 3)
}

func TestBoundedNarrativeRedactsCollapsesAndTruncates(t *testing.T) {
	clean, truncated := BoundedNarrative("line one\n\n   line two")
	require.False(t, truncated)
	require.Equal(t, "line one\n\nline two", clean)

	// Markdown narratives must keep their layout: headings, lists, tables.
	markdown := "## Report\n\n| Step | Result |\n|---|---|\n| Build | OK |\n\n- item one\n- item two"
	structured, _ := BoundedNarrative(markdown)
	require.Equal(t, markdown, structured)

	// Credential lookahead must survive a line break: bearer on one line,
	// the secret on the next.
	redactedLines, _ := BoundedNarrative("token is Bearer\nabcdef123456 done")
	require.NotContains(t, redactedLines, "abcdef123456")
	require.Contains(t, redactedLines, "[REDACTED]")
	require.Equal(t, "token is Bearer\n[REDACTED] done", redactedLines)

	redacted, _ := BoundedNarrative("token is Bearer abcdef123456")
	require.NotContains(t, redacted, "abcdef123456")
	require.Contains(t, redacted, "[REDACTED]")

	redacted, _ = BoundedNarrative("used token=abc and password=hunter2")
	require.NotContains(t, redacted, "hunter2")
	require.Contains(t, redacted, "token=[REDACTED]")
	require.Contains(t, redacted, "password=[REDACTED]")

	_, truncated = BoundedNarrative(strings.Repeat("a", narrativeMaxBytes+10))
	require.True(t, truncated)
}

func TestAgentSummaryIsDerivedDataWithFrameProvenance(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	env.RegisterActivityWithOptions(func(context.Context, ModelRequest) (llm.Completion, error) {
		return llm.Completion{Content: "No approval was required."}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "summary-run", Project: "repo-a", Prompt: "summarize"})
	require.NoError(t, env.GetWorkflowError())

	events := recorder.snapshot()
	summaryIndex := indexEvent(events, "agent.summary")
	require.GreaterOrEqual(t, summaryIndex, 0, "agent.summary must be recorded")
	require.Greater(t, summaryIndex, indexEvent(events, "run.completed"), "agent.summary is derived data and follows run.completed")
	summary := events[summaryIndex]
	require.Equal(t, "narrative", summary.Data["kind"])
	require.Equal(t, "No approval was required.", summary.Data["answer"])
	require.Equal(t, false, summary.Data["truncated"])
	derived, ok := summary.Data["derived_from"].([]any)
	require.True(t, ok, "derived_from must be a frame list")
	require.Equal(t, []any{"summary-run/turn/01"}, derived)
	require.Equal(t, summary.Data["frame_id"], derived[0])
}

func TestModelFailureRecordsBoundedErrorDetail(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	env.RegisterActivityWithOptions(func(context.Context, ModelRequest) (llm.Completion, error) {
		return llm.Completion{}, errors.New("provider status 403: access denied by security policy")
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "fail-run", Project: "repo-a", Prompt: "work"})
	require.Error(t, env.GetWorkflowError())

	events := recorder.snapshot()
	modelFailure := events[indexEvent(events, "model.failed")]
	require.Contains(t, modelFailure.Data["error"], "provider status 403")
	runFailure := events[indexEvent(events, "run.failed")]
	require.Contains(t, runFailure.Data["error"], "provider status 403")
	require.Less(t, indexEvent(events, "model.failed"), indexEvent(events, "run.failed"))
}

func TestToolFailureDataEffectSemantics(t *testing.T) {
	rejected := temporal.NewNonRetryableApplicationError("command must be an array of strings", "InvalidToolArguments", nil)
	data := toolFailureData("op-1", "sha256:x", "run_command", nil, rejected)
	require.Equal(t, "none", data["effect"], "argument rejection happens before execution")

	crashed := errors.New("docker daemon gone")
	data = toolFailureData("op-2", "sha256:y", "run_command", nil, crashed)
	require.Equal(t, "uncertain", data["effect"], "execution-boundary failures leave the effect unknown")
	require.Equal(t, "activity_failed", data["error_type"])

	timeout := temporal.NewTimeoutError(enums.TIMEOUT_TYPE_START_TO_CLOSE, nil)
	data = toolFailureData("op-3", "sha256:z", "mcp__github__create_issue", nil, timeout)
	require.Equal(t, "uncertain", data["effect"], "timeouts after dispatch leave the effect unknown")
}

func TestToolFailureDataReadOnlyEffects(t *testing.T) {
	crashed := errors.New("connection reset by peer")

	// Plain reads: no side effect regardless of where they die.
	for _, tool := range []string{"web_fetch", "web_search", "fetch_image", "skill_search", "skill_inspect", "mcp__docs__search"} {
		data := toolFailureData("op-1", "sha256:x", tool, nil, crashed)
		require.Equal(t, "none", data["effect"], "%s is a read-only call", tool)
	}

	// Observing browser actions never mutate anything outside the tab.
	for _, action := range []string{"open", "content", "screenshot", "close"} {
		data := toolFailureData("op-2", "sha256:y", "browser", map[string]any{"action": action}, crashed)
		require.Equal(t, "none", data["effect"], "browser %s is read-only", action)
	}

	// Mutating browser actions can leave effects behind.
	for _, action := range []string{"click", "fill", "evaluate"} {
		data := toolFailureData("op-3", "sha256:z", "browser", map[string]any{"action": action}, crashed)
		require.Equal(t, "uncertain", data["effect"], "browser %s may submit or navigate", action)
	}
}

func TestMCPServerNameEnvResolution(t *testing.T) {
	t.Setenv("KERNEL_MCP_SERVER_NAME", "")
	t.Setenv("KERNEL_MCP_COMMAND", "")
	require.Empty(t, MCPServerName())

	t.Setenv("KERNEL_MCP_COMMAND", "/usr/local/bin/github-mcp-server")
	require.Equal(t, "github-mcp-server", MCPServerName())

	t.Setenv("KERNEL_MCP_COMMAND", "go")
	require.Equal(t, "go", MCPServerName())

	t.Setenv("KERNEL_MCP_SERVER_NAME", "github-prod")
	require.Equal(t, "github-prod", MCPServerName())
}

func TestMCPCallEventsCarryServerAndResultRef(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	modelCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ ModelRequest) (llm.Completion, error) {
		modelCalls++
		if modelCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "mcp-1", Name: "mcp__create_issue", Args: map[string]any{"title": "flaky test"}}}}, nil
		}
		return llm.Completion{Content: "issue filed"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ToolRequest) (ToolResult, error) {
		require.Equal(t, "mcp__create_issue", request.Name)
		return ToolResult{Content: "issue created: #42"}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-mcp", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "file the issue", MaxTurns: 3, MCPServer: "github-mcp"})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())

	events := recorder.snapshot()
	started, completed := 0, 0
	for _, event := range events {
		switch event.Type {
		case "mcp.call.started":
			started++
			require.Equal(t, "github-mcp", event.Data["server"])
			require.Equal(t, "mcp__create_issue", event.Data["tool"])
			require.Equal(t, "run-mcp/turn/01/mcp-1", event.Data["operation_id"])
		case "mcp.call.completed":
			completed++
			require.Equal(t, "github-mcp", event.Data["server"])
			ref, ok := event.Data["result_ref"].(string)
			require.True(t, ok, "result_ref must be a string")
			require.Len(t, ref, len("sha256:")+64)
			require.True(t, strings.HasPrefix(ref, "sha256:"))
			require.EqualValues(t, len("issue created: #42"), event.Data["result_bytes"])
			require.Equal(t, resultContentRef("issue created: #42"), ref)
		}
	}
	require.Equal(t, 1, started)
	require.Equal(t, 1, completed)
}

func TestRuntimeMCPActivationIsInjectedBeforeNextModelCall(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	var hintRequests []HintRequest
	env.RegisterActivityWithOptions(func(_ context.Context, request HintRequest) ([]Hint, error) {
		hintRequests = append(hintRequests, request)
		if request.Trigger != "mcp.first_call" {
			return nil, nil
		}
		proposition := "GitHub pagination uses cursor tokens"
		if request.MCPServer == "gitlab" {
			proposition = "GitLab projects use numeric project ids"
		}
		return []Hint{{KnowledgeID: "knowledge-" + request.MCPServer, Proposition: proposition, State: "confirmed", MatchedBy: []string{"term:repository"}}}, nil
	}, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	modelCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		modelCalls++
		if modelCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{
				{ID: "mcp-runtime-1", Name: "mcp__github__list_issues", Args: map[string]any{}},
				{ID: "mcp-runtime-2", Name: "mcp__gitlab__list_projects", Args: map[string]any{}},
				{ID: "mcp-runtime-3", Name: "mcp__github__list_issues", Args: map[string]any{}},
			}}, nil
		}
		var githubCue, gitlabCue bool
		lastToolReply, toolReplies, githubHint, gitlabHint := -1, 0, -1, -1
		for index, message := range request.Messages {
			if message.Role == "tool" {
				lastToolReply = index
				toolReplies++
			}
			if message.Role == "system" {
				if strings.Contains(message.Content, "GitHub pagination uses cursor tokens") {
					githubCue, githubHint = true, index
				}
				if strings.Contains(message.Content, "GitLab projects use numeric project ids") {
					gitlabCue, gitlabHint = true, index
				}
			}
		}
		require.True(t, githubCue && gitlabCue, "both MCP activations must reach the next model request")
		require.Equal(t, 3, toolReplies, "all tool replies must remain present before activation messages")
		require.Greater(t, githubHint, lastToolReply, "knowledge must follow all replies from the tool-call batch")
		require.Greater(t, gitlabHint, lastToolReply, "knowledge must follow all replies from the tool-call batch")
		return llm.Completion{Content: "completed"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(context.Context, observation.Event) error { return nil }, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		return ToolResult{Content: "429 rate limit"}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "runtime-mcp", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "list issues", MaxTurns: 3})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	require.Len(t, hintRequests, 3)
	require.Equal(t, "task.priming", hintRequests[0].Trigger)
	require.Equal(t, "mcp.first_call", hintRequests[1].Trigger)
	require.Equal(t, "github", hintRequests[1].MCPServer)
	require.Equal(t, "mcp__github__list_issues", hintRequests[1].Tool)
	require.Equal(t, "runtime-mcp/turn/01/mcp-runtime-1", hintRequests[1].ActivationSourceID)
	require.Equal(t, "mcp.first_call", hintRequests[2].Trigger)
	require.Equal(t, "gitlab", hintRequests[2].MCPServer)
	require.Equal(t, "runtime-mcp/turn/01/mcp-runtime-2", hintRequests[2].ActivationSourceID)
	for _, request := range hintRequests[1:] {
		require.NotEqual(t, "runtime-mcp/turn/01/mcp-runtime-3", request.ActivationSourceID, "repeat server calls must not retrigger MCP priming")
	}
}

func TestRuntimeToolFailureActivationReachesNextModelCall(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	var dynamicRequest HintRequest
	env.RegisterActivityWithOptions(func(_ context.Context, request HintRequest) ([]Hint, error) {
		if request.Trigger == "tool.failed" {
			dynamicRequest = request
			return []Hint{{KnowledgeID: "knowledge-permission", Proposition: "Refresh the deployment token before retrying", State: "confirmed", MatchedBy: []string{"term:permission"}}}, nil
		}
		return nil, nil
	}, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	modelCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		modelCalls++
		if modelCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "failed-command", Name: "run_command", Args: map[string]any{"command": []any{"deploy"}}}}}, nil
		}
		var prompt string
		for _, message := range request.Messages {
			if message.Role == "system" {
				prompt += message.Content
			}
		}
		require.Contains(t, prompt, "Refresh the deployment token before retrying")
		return llm.Completion{Content: "reported"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(context.Context, observation.Event) error { return nil }, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		exitCode := 1
		return ToolResult{Content: "permission denied; token=secret-value", ExitCode: &exitCode}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "runtime-failure", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "deploy the project", MaxTurns: 3})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	require.Equal(t, "tool.failed", dynamicRequest.Trigger)
	require.Equal(t, "run_command", dynamicRequest.Tool)
	require.Equal(t, "process_exit_1", dynamicRequest.ErrorClass)
	require.NotContains(t, dynamicRequest.ToolResult, "secret-value")
}

func TestAgentRunDelegatesToAnotherAgent(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	// The model mock serves both runs: the child is recognized by its resolved
	// system prompt, the parent delegates once and then answers.
	sawChildAnswer := false
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if len(request.Messages) == 0 {
			t.Fatalf("unexpected model request: %#v", request)
		}
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			return llm.Completion{Content: "child done"}, nil
		}
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "delegate-1", Name: "delegate", Args: map[string]any{"agent_id": "repo-a-reviewer", "prompt": "review the diff"}}}}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "child done") {
				sawChildAnswer = true
			}
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	resolveCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		resolveCalls++
		require.Equal(t, "repo-a", request.Project)
		require.Equal(t, "repo-a-reviewer", request.AgentID)
		require.Equal(t, "run-del/delegate/01", request.RunID)
		require.Equal(t, 1, request.DelegationDepth)
		require.Equal(t, "review the diff", request.Prompt)
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: "repo-a-reviewer", DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		t.Fatalf("delegate must not reach the tool activity")
		return ToolResult{}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-del", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "delegate the review", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	require.Equal(t, 1, resolveCalls)
	var parentResult RunResult
	require.NoError(t, env.GetWorkflowResult(&parentResult))
	require.Equal(t, "completed", parentResult.Status)
	require.Equal(t, "parent done", parentResult.Answer)
	var delegationStarted, delegationCompleted, childRunStarted *observation.Event
	recorded := recorder.snapshot()
	for index := range recorded {
		event := recorded[index]
		switch {
		case event.Type == "delegation.started" && delegationStarted == nil:
			delegationStarted = &recorded[index]
		case event.Type == "delegation.completed" && delegationCompleted == nil:
			delegationCompleted = &recorded[index]
		case event.Type == "run.started" && event.Context.Run == "run-del/delegate/01":
			childRunStarted = &recorded[index]
		}
	}
	require.NotNil(t, delegationStarted, "delegation.started missing")
	require.NotNil(t, delegationCompleted, "delegation.completed missing")
	require.NotNil(t, childRunStarted, "child run.started missing")
	require.Equal(t, "run-del/delegate/01", delegationStarted.Data["child_run_id"])
	require.Equal(t, "repo-a-reviewer", delegationStarted.Data["agent_id"])
	require.Equal(t, float64(1), delegationStarted.Data["ordinal"])
	require.Equal(t, float64(1), delegationStarted.Data["depth"])
	require.Equal(t, "completed", delegationCompleted.Data["child_status"])
	// Causal chain: the child run chains to the delegation event that started it.
	require.Equal(t, delegationStarted.EventID, childRunStarted.Context.ParentEventID)
	require.Equal(t, delegationStarted.Context.Run, childRunStarted.Data["parent_run_id"])
	require.True(t, sawChildAnswer, "parent must receive the child answer as the tool result")
}

// Background delegation (docs/agent-delegation.md, v1): the delegate call is
// answered immediately with a launch receipt, the parent keeps working, and
// the child's final answer arrives as a batched report. The run must NOT
// complete on an answer produced before the child settled — the reopen
// contract forces one more turn after the report lands.
// Background delegation (docs/agent-delegation.md, v1): the delegate call is
// answered immediately with a launch receipt, the parent keeps working, and
// the child's final answer arrives as a batched report. The run must NOT
// complete on an answer produced before the child settled — the reopen
// contract forces one more turn after the report lands.
func TestAgentRunBackgroundDelegationKeepsParentWorking(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	parentCalls := 0
	sawReport := false
	sawPremature := false
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if len(request.Messages) == 0 {
			t.Fatalf("unexpected model request: %#v", request)
		}
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			return llm.Completion{Content: "child done"}, nil
		}
		parentCalls++
		for _, message := range request.Messages {
			if message.Role == "user" && strings.Contains(message.Content, "Background delegations report") {
				sawReport = true
			}
		}
		if sawReport {
			return llm.Completion{Content: "parent done"}, nil
		}
		// The model believes it is done while the child is still running: this
		// answer must NOT complete the run — the reopen branch waits for the
		// report and forces another turn.
		sawPremature = true
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "delegate-1", Name: "delegate", Args: map[string]any{"agent_id": "repo-a-reviewer", "prompt": "review the diff", "background": true}}}}, nil
		}
		return llm.Completion{Content: "premature done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		require.Equal(t, "run-bgd/delegate/01", request.RunID)
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: "repo-a-reviewer", DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		t.Fatalf("delegate must not reach the tool activity")
		return ToolResult{}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-bgd", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "delegate the review in the background", MaxTurns: 5})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status)
	// The premature answer never becomes the run's outcome: the report came
	// first and the parent answered with it in the conversation.
	require.Equal(t, "parent done", result.Answer)
	require.True(t, sawPremature, "precondition: the model must have tried to finish early")
	require.True(t, sawReport, "the parent must receive the batched background report")

	recorded := recorder.snapshot()
	var started, receipt, completed, reopened *observation.Event
	for index := range recorded {
		event := &recorded[index]
		switch {
		case event.Type == "delegation.started" && started == nil:
			started = event
		case event.Type == "tool.completed" && event.Data["tool"] == "delegate" && event.Data["background"] == true && receipt == nil:
			receipt = event
		case event.Type == "delegation.completed" && completed == nil:
			completed = event
		case event.Type == "turn.completed" && event.Data["reopened_by_background_delegation"] == true && reopened == nil:
			reopened = event
		}
	}
	require.NotNil(t, started, "delegation.started missing")
	require.Equal(t, true, started.Data["background"])
	require.NotNil(t, receipt, "the background call must be completed immediately with a launch receipt")
	require.NotNil(t, reopened, "the premature finish must reopen the turn for the report")
	require.NotNil(t, completed, "delegation.completed missing")
	// The receipt precedes the child's completion: the call was answered
	// without waiting, unlike the blocking delegate.
	require.Less(t, receipt.EventID, completed.EventID, "launch receipt must land before the child completes")
}

// The forced-finale boundary must not strand a running background child: the
// post-loop wait settles it, journals the outcome and the report rides into
// the finale conversation.
func TestAgentRunWaitsBackgroundDelegationsAtForcedFinale(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	finaleSawReport := false
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if len(request.Messages) == 0 {
			t.Fatalf("unexpected model request: %#v", request)
		}
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			return llm.Completion{Content: "child done"}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "system" && strings.Contains(message.Content, "turn budget is exhausted") {
				for _, inner := range request.Messages {
					if inner.Role == "user" && strings.Contains(inner.Content, "Background delegations report") && strings.Contains(inner.Content, "child done") {
						finaleSawReport = true
					}
				}
				return llm.Completion{Content: "final answer"}, nil
			}
		}
		return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "delegate-1", Name: "delegate", Args: map[string]any{"agent_id": "repo-a-reviewer", "prompt": "review the diff", "background": true}}}}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: "repo-a-reviewer", DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-bgf", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "delegate and run out of turns", MaxTurns: 1})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "turn_limit", result.Status)
	require.Equal(t, "final answer", result.Answer)
	require.True(t, finaleSawReport, "the finale conversation must carry the settled background report")

	completed := false
	for _, event := range recorder.snapshot() {
		if event.Type == "delegation.completed" {
			completed = true
		}
	}
	require.True(t, completed, "the child must settle before the run completes")
}

func TestAgentRunDelegationDepthLimit(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	modelCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ ModelRequest) (llm.Completion, error) {
		modelCalls++
		if modelCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "delegate-1", Name: "delegate", Args: map[string]any{"agent_id": "repo-a-reviewer", "prompt": "review"}}}}, nil
		}
		return llm.Completion{Content: "did it myself"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(context.Context, ResolveAgentRequest) (RunInput, error) {
		t.Fatalf("resolve must not be called at the depth limit")
		return RunInput{}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-deep", Project: "repo-a", Prompt: "review", MaxTurns: 3, DelegationDepth: MaxDelegationDepth})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status)
	require.Equal(t, "did it myself", result.Answer)

	var depthBlocked *observation.Event
	recorded := recorder.snapshot()
	for index := range recorded {
		if recorded[index].Type == "tool.failed" && recorded[index].Data["error_type"] == "delegation_depth_exceeded" {
			depthBlocked = &recorded[index]
			break
		}
	}
	require.NotNil(t, depthBlocked, "delegation at the depth limit must fail the tool call")
	require.Equal(t, "none", depthBlocked.Data["effect"])
	for _, event := range recorded {
		require.NotEqual(t, "delegation.started", event.Type, "no child run may start at the depth limit")
	}
}

func TestAgentRunDelegationChildFailureClassification(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	// The model mock serves both runs: the child is recognized by its resolved
	// system prompt and fails on its first model call; the parent delegates
	// twice (first child leaves an unresolved operation, second is fully
	// settled) and then answers.
	parentCalls := 0
	sawUnresolved := false
	sawSettled := false
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if len(request.Messages) == 0 {
			t.Fatalf("unexpected model request: %#v", request)
		}
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			return llm.Completion{}, fmt.Errorf("child model unavailable")
		}
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "delegate-1", Name: "delegate", Args: map[string]any{"agent_id": "repo-a-reviewer", "prompt": "review the diff"}}}}, nil
		}
		if parentCalls == 2 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "delegate-2", Name: "delegate", Args: map[string]any{"agent_id": "repo-a-reviewer", "prompt": "review again"}}}}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "unresolved") {
				sawUnresolved = true
			}
			if message.Role == "tool" && strings.Contains(message.Content, "fully recorded") {
				sawSettled = true
			}
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		require.Equal(t, "repo-a-reviewer", request.AgentID)
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	summarizeCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ChildRunSummaryRequest) (ChildRunSummary, error) {
		summarizeCalls++
		require.Equal(t, "repo-a", request.Project)
		require.Contains(t, request.RunID, "/delegate/")
		if summarizeCalls == 1 {
			return ChildRunSummary{Total: 3, Unresolved: 1}, nil
		}
		return ChildRunSummary{Total: 2, Unresolved: 0}, nil
	}, activity.RegisterOptions{Name: ActivitySummarizeChildRun})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-del-fail", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "delegate the review", MaxTurns: 6})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	require.Equal(t, 2, summarizeCalls)
	var parentResult RunResult
	require.NoError(t, env.GetWorkflowResult(&parentResult))
	require.Equal(t, "completed", parentResult.Status)
	require.Equal(t, "parent done", parentResult.Answer)
	require.True(t, sawUnresolved, "the parent must see which child operations are unresolved")
	require.True(t, sawSettled, "the parent must see when all child effects are settled")

	var uncertain, occurred *observation.Event
	delegationFailures := 0
	recorded := recorder.snapshot()
	for index := range recorded {
		event := recorded[index]
		switch {
		case event.Type == "tool.failed" && event.Data["error_type"] == "delegated_run_failed" && event.Data["effect"] == "uncertain":
			require.Nil(t, uncertain, "only the first delegation may be uncertain")
			uncertain = &recorded[index]
		case event.Type == "tool.failed" && event.Data["error_type"] == "delegated_run_failed" && event.Data["effect"] == "occurred":
			require.Nil(t, occurred, "only the second delegation may be occurred")
			occurred = &recorded[index]
		case event.Type == "delegation.failed":
			delegationFailures++
		}
	}
	require.NotNil(t, uncertain, "first child failure with unresolved ops must stay uncertain")
	require.NotNil(t, occurred, "second child failure with settled ops must be classified as occurred")
	require.Equal(t, "run-del-fail/delegate/01", uncertain.Data["child_run_id"])
	require.Equal(t, float64(3), uncertain.Data["child_ops_total"])
	require.Equal(t, float64(1), uncertain.Data["child_ops_unresolved"])
	require.Equal(t, "run-del-fail/delegate/02", occurred.Data["child_run_id"])
	require.Equal(t, float64(2), occurred.Data["child_ops_total"])
	require.Equal(t, float64(0), occurred.Data["child_ops_unresolved"])
	require.Equal(t, 2, delegationFailures)
}

func TestAgentRunParallelDelegation(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	// The parent issues three delegate calls in one model response; the three
	// children must all start before the parent awaits any of them.
	sawAnswers := map[string]bool{}
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if len(request.Messages) == 0 {
			t.Fatalf("unexpected model request: %#v", request)
		}
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			return llm.Completion{Content: "child done: " + request.Messages[1].Content}, nil
		}
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{
				{ID: "delegate-1", Name: "delegate", Args: map[string]any{"agent_id": "repo-a-reviewer", "prompt": "part one"}},
				{ID: "delegate-2", Name: "delegate", Args: map[string]any{"agent_id": "repo-a-reviewer", "prompt": "part two"}},
				{ID: "delegate-3", Name: "delegate", Args: map[string]any{"agent_id": "repo-a-reviewer", "prompt": "part three"}},
			}}, nil
		}
		for _, message := range request.Messages {
			if message.Role != "tool" {
				continue
			}
			for _, part := range []string{"part one", "part two", "part three"} {
				if strings.Contains(message.Content, "child done: "+part) {
					sawAnswers[part] = true
				}
			}
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	resolveCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		resolveCalls++
		require.Equal(t, "repo-a", request.Project)
		require.Equal(t, "repo-a-reviewer", request.AgentID)
		require.Equal(t, 1, request.DelegationDepth)
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		t.Fatalf("delegate must not reach the tool activity")
		return ToolResult{}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-par", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "split the work", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	require.Equal(t, 3, resolveCalls)
	var parentResult RunResult
	require.NoError(t, env.GetWorkflowResult(&parentResult))
	require.Equal(t, "completed", parentResult.Status)
	require.Equal(t, "parent done", parentResult.Answer)

	var startedIdx, completedIdx []int
	ordinals := map[float64]string{}
	recorded := recorder.snapshot()
	for index := range recorded {
		switch recorded[index].Type {
		case "delegation.started":
			startedIdx = append(startedIdx, index)
			ordinals[recorded[index].Data["ordinal"].(float64)] = recorded[index].Data["child_run_id"].(string)
		case "delegation.completed":
			completedIdx = append(completedIdx, index)
		}
	}
	require.Len(t, startedIdx, 3, "three children must start")
	require.Len(t, completedIdx, 3, "three children must be awaited")
	require.Equal(t, "run-par/delegate/01", ordinals[1])
	require.Equal(t, "run-par/delegate/02", ordinals[2])
	require.Equal(t, "run-par/delegate/03", ordinals[3])
	// Every child starts before the parent awaits the first one: that is the
	// concurrency guarantee parallel delegation exists for.
	for _, completed := range completedIdx {
		require.Greater(t, completed, startedIdx[len(startedIdx)-1], "all delegation.started must precede every delegation.completed")
	}
	// The turn closes only after every child outcome landed. Children emit their
	// own turn.completed into the same stream, so scope to the parent run.
	parentTurnCompleted := -1
	for index := range recorded {
		if recorded[index].Type == "turn.completed" && recorded[index].Context.Run == "run-par" {
			parentTurnCompleted = index
			break
		}
	}
	require.NotEqual(t, -1, parentTurnCompleted)
	for _, index := range startedIdx {
		require.Less(t, index, parentTurnCompleted)
	}
	for _, index := range completedIdx {
		require.Less(t, index, parentTurnCompleted)
	}
	require.True(t, sawAnswers["part one"], "parent must receive child answer for part one")
	require.True(t, sawAnswers["part two"], "parent must receive child answer for part two")
	require.True(t, sawAnswers["part three"], "parent must receive child answer for part three")
}

func TestAgentRunDelegationWidthLimit(t *testing.T) {
	if MaxDelegationWidth < 2 {
		t.Fatal("width limit test needs MaxDelegationWidth >= 2")
	}
	const delegates = 10 // MaxDelegationWidth + 2
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	toolAnswers := 0
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			return llm.Completion{Content: "child done"}, nil
		}
		parentCalls++
		if parentCalls == 1 {
			calls := make([]llm.ToolCall, 0, delegates)
			for i := 1; i <= delegates; i++ {
				calls = append(calls, llm.ToolCall{ID: fmt.Sprintf("delegate-%02d", i), Name: "delegate", Args: map[string]any{"agent_id": "repo-a-reviewer", "prompt": fmt.Sprintf("work item %02d", i)}})
			}
			return llm.Completion{ToolCalls: calls}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "child done") {
				toolAnswers++
			}
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		t.Fatalf("delegate must not reach the tool activity")
		return ToolResult{}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-wide", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "fan out", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	require.Equal(t, delegates, toolAnswers, "every delegated result must reach the parent")

	var startedIdx, completedIdx []int
	recorded := recorder.snapshot()
	for index := range recorded {
		switch recorded[index].Type {
		case "delegation.started":
			startedIdx = append(startedIdx, index)
		case "delegation.completed":
			completedIdx = append(completedIdx, index)
		}
	}
	require.Len(t, startedIdx, delegates)
	require.Len(t, completedIdx, delegates)
	// The first MaxDelegationWidth children start without waiting.
	require.Less(t, startedIdx[MaxDelegationWidth-1], completedIdx[0], "the first width-limit children must start before any await")
	// Launching beyond the width limit waits for a free slot: the 9th child
	// starts only after the 1st was awaited, and the 10th after the 2nd.
	require.Greater(t, startedIdx[MaxDelegationWidth], completedIdx[0])
	require.Greater(t, startedIdx[MaxDelegationWidth+1], completedIdx[1])
	// Every await frees exactly one slot: the completions stay FIFO.
	require.Less(t, completedIdx[0], completedIdx[1])
}

// A chat addendum arriving while the lead is blocked on a delegation must be
// steered into the running child immediately (docs/agent-delegation.md
// §steering): the lead journals run.user_note with forwarded_to and the
// child's model meets the note at its own nearest turn — not after the whole
// delegation lands.
func TestAgentRunDelegationNoteSteering(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})

	// The child runs two tool turns (turns 1-2) and parks inside its turn-3
	// model call until the test releases it — the lead is blocked in
	// awaitDelegation the whole time. The note must reach the child's mailbox
	// while it is parked and be drained at the turn-3 request.
	releaseChild := make(chan struct{})
	childCalls := 0
	var childThirdTurnMessages []llm.Message
	noteSeenByChild := false
	childToolTurns := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if len(request.Messages) == 0 {
			t.Fatalf("unexpected model request: %#v", request)
		}
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			childCalls++
			if childCalls <= 2 {
				childToolTurns++
				return llm.Completion{ToolCalls: []llm.ToolCall{{ID: fmt.Sprintf("child-tool-%d", childCalls), Name: "run_command", Args: map[string]any{"command": "sleep 1"}}}}, nil
			}
			<-releaseChild
			childThirdTurnMessages = request.Messages
			for _, message := range request.Messages {
				if message.Role == "user" && strings.Contains(message.Content, "also check the tests") {
					noteSeenByChild = true
				}
			}
			return llm.Completion{Content: "child done"}, nil
		}
		parentCalls := 0
		_ = parentCalls
		// The lead: delegate, then finish after the child's answer arrives.
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "child done") {
				return llm.Completion{Content: "parent done"}, nil
			}
		}
		return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "delegate-1", Name: "delegate", Args: map[string]any{"agent_id": "worker", "prompt": "do the work", "max_turns": 4}}}}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt, MaxTurns: request.MaxTurns}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(_ context.Context, request ToolRequest) (ToolResult, error) {
		return ToolResult{Content: "ok"}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})

	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(UserNoteSignal, UserNote{Text: "also check the tests", ActorID: "user-1"})
	}, time.Second)
	env.RegisterDelayedCallback(func() {
		close(releaseChild)
	}, 2*time.Second)

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-steer", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "delegate the work", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var lead RunResult
	require.NoError(t, env.GetWorkflowResult(&lead))
	require.Equal(t, "completed", lead.Status)
	require.Equal(t, 2, childToolTurns, "the child must run its two tool turns before parking")

	// The lead journals the note with the forwarding evidence; the child
	// journals its own run.user_note when it drains the note at turn 3.
	forwarded := -1
	drainedByChild := false
	recorded := recorder.snapshot()
	for i, event := range recorded {
		if event.Type != "run.user_note" {
			continue
		}
		if event.Context.Run == "run-steer" {
			forwarded = i
			require.Equal(t, "user-1", event.Data["actor_id"])
			require.Equal(t, true, event.Data["forwarded"])
			targets, ok := event.Data["forwarded_to"].([]any)
			require.True(t, ok, "forwarded_to must list the running children")
			require.Len(t, targets, 1)
			require.Contains(t, targets[0], "run-steer/delegate")
		} else {
			drainedByChild = true
		}
	}
	require.NotEqual(t, -1, forwarded, "the lead must journal the mid-delegation note")
	require.True(t, drainedByChild, "the child must journal the drained note at its nearest turn")

	// The child's third-turn request carries the note as a user message.
	require.True(t, noteSeenByChild, "the steered note must reach the child's model at its nearest turn")
	require.NotEmpty(t, childThirdTurnMessages)
}

func TestAgentRunDelegationWithApproval(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	sawChildAnswer := false
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			return llm.Completion{Content: "child done"}, nil
		}
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "delegate-1", Name: "delegate", Args: map[string]any{"agent_id": "repo-a-reviewer", "prompt": "review the diff"}}}}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "child done") {
				sawChildAnswer = true
			}
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		require.Equal(t, "repo-a-reviewer", request.AgentID)
		require.Equal(t, "run-approve-del/delegate/01", request.RunID)
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		t.Fatalf("delegate must not reach the tool activity")
		return ToolResult{}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	// The approval signal answers the delegate operation exactly as the UI does;
	// before the parallel-delegation fix this path executed ActivityRunTool and
	// failed with `tool "delegate" is not registered`.
	args := map[string]any{"agent_id": "repo-a-reviewer", "prompt": "review the diff"}
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(ApprovalSignal, Approval{OperationID: "run-approve-del/turn/01/delegate-1", ArgumentsHash: operationArgumentsHash(args), Approved: true, ActorID: "lead", Reason: "go ahead"})
	}, time.Second)

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-approve-del", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "delegate the review", MaxTurns: 4, RequireToolApproval: true, ApprovalTimeoutSeconds: 5})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var parentResult RunResult
	require.NoError(t, env.GetWorkflowResult(&parentResult))
	require.Equal(t, "completed", parentResult.Status)
	require.Equal(t, "parent done", parentResult.Answer)
	require.True(t, sawChildAnswer, "the approved delegation must run and its answer must reach the parent")

	require.Less(t, indexEvent(recorder.snapshot(), "approval.requested"), indexEvent(recorder.snapshot(), "approval.granted"))
	require.Less(t, indexEvent(recorder.snapshot(), "approval.granted"), indexEvent(recorder.snapshot(), "delegation.started"))
	require.Less(t, indexEvent(recorder.snapshot(), "delegation.started"), indexEvent(recorder.snapshot(), "delegation.completed"))
	completed := indexEvent(recorder.snapshot(), "tool.completed")
	require.NotEqual(t, -1, completed, "the delegate call must complete as a tool outcome")
	recorded := recorder.snapshot()
	for _, event := range recorded {
		require.NotEqual(t, "tool.blocked", event.Type, "the approved delegate call must not be blocked")
	}
}

func TestAgentRunPlanExecutesDAG(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	// The model mock serves every run: children are recognized by their resolved
	// system prompt and answer by marker; the parent issues one plan call and
	// then reads the summary. DAG: a and b in parallel, mid after both, end last.
	childPrompts := newPromptLog()
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if len(request.Messages) == 0 {
			t.Fatalf("unexpected model request: %#v", request)
		}
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			prompt := request.Messages[1].Content
			childPrompts.add(prompt)
			switch {
			case strings.Contains(prompt, "work a"):
				return llm.Completion{Content: "A-DONE"}, nil
			case strings.Contains(prompt, "work b"):
				return llm.Completion{Content: "B-DONE"}, nil
			case strings.Contains(prompt, "merge work"):
				return llm.Completion{Content: "MID-DONE"}, nil
			case strings.Contains(prompt, "final work"):
				return llm.Completion{Content: "END-DONE"}, nil
			}
			t.Fatalf("unexpected child prompt: %s", prompt)
		}
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-1", Name: "plan", Args: map[string]any{
				"goal": "ship the feature",
				// a and b are an honest read-only fan-out — the parallel declaration
				// the validator now requires for dependency-free roots.
				"parallel": true,
				"tasks": []any{
					map[string]any{"id": "a", "agent_id": "repo-a-coder", "prompt": "work a"},
					map[string]any{"id": "b", "agent_id": "repo-a-coder", "prompt": "work b"},
					map[string]any{"id": "mid", "agent_id": "repo-a-reviewer", "prompt": "merge work", "depends_on": []any{"a", "b"}},
					map[string]any{"id": "end", "agent_id": "repo-a-qa", "prompt": "final work", "depends_on": []any{"mid"}},
				},
			}}}}, nil
		}
		sawSummary := false
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "MID-DONE") && strings.Contains(message.Content, "END-DONE") {
				sawSummary = true
			}
		}
		require.True(t, sawSummary, "the parent must receive the plan summary with every answer")
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	resolveRuns := newResolvedRuns()
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		require.Equal(t, "repo-a", request.Project)
		require.Equal(t, 1, request.DelegationDepth)
		resolveRuns.mark(request.RunID)
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt, MaxTurns: 4}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		t.Fatalf("plan must not reach the tool activity")
		return ToolResult{}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-plan", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the plan", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var parentResult RunResult
	require.NoError(t, env.GetWorkflowResult(&parentResult))
	require.Equal(t, "completed", parentResult.Status)
	require.Equal(t, "parent done", parentResult.Answer)

	// Every task is resolved up front, before any child starts.
	for _, id := range []string{"run-plan/plan/01-a", "run-plan/plan/02-b", "run-plan/plan/03-mid", "run-plan/plan/04-end"} {
		require.True(t, resolveRuns.marked(id), "task run %s must be resolved up front", id)
	}
	// Dependent prompts are composed from upstream answers.
	var midPrompt, endPrompt string
	for _, prompt := range childPrompts.snapshot() {
		if strings.Contains(prompt, "merge work") {
			midPrompt = prompt
		}
		if strings.Contains(prompt, "final work") {
			endPrompt = prompt
		}
	}
	require.Contains(t, midPrompt, "Upstream results")
	require.Contains(t, midPrompt, "## a\nA-DONE")
	require.Contains(t, midPrompt, "## b\nB-DONE")
	require.Contains(t, endPrompt, "Upstream results")
	require.Contains(t, endPrompt, "## mid\nMID-DONE")

	planIdx := map[string]int{}
	taskStarted := map[string]int{}
	taskCompleted := map[string]int{}
	childRunIDs := map[string]string{"a": "run-plan/plan/01-a", "b": "run-plan/plan/02-b", "mid": "run-plan/plan/03-mid", "end": "run-plan/plan/04-end"}
	recorded := recorder.snapshot()
	for index := range recorded {
		event := recorded[index]
		switch event.Type {
		case "plan.started", "plan.completed":
			if _, ok := planIdx[event.Type]; !ok {
				planIdx[event.Type] = index
			}
		case "plan.task.started":
			taskID := event.Data["task_id"].(string)
			taskStarted[taskID] = index
			require.Equal(t, childRunIDs[taskID], event.Data["child_run_id"])
		case "plan.task.completed":
			taskCompleted[event.Data["task_id"].(string)] = index
		}
	}
	require.Contains(t, planIdx, "plan.started")
	require.Contains(t, planIdx, "plan.completed")
	require.Len(t, taskStarted, 4)
	require.Len(t, taskCompleted, 4)
	// Ordering: the DAG gates are respected.
	require.Less(t, planIdx["plan.started"], taskStarted["a"])
	require.Less(t, taskCompleted["a"], taskStarted["mid"])
	require.Less(t, taskCompleted["b"], taskStarted["mid"])
	require.Less(t, taskCompleted["mid"], taskStarted["end"])
	require.Less(t, taskCompleted["end"], planIdx["plan.completed"])
}

func TestAgentRunPlanReworkLoop(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	// DAG: build -> gate(review_of build) -> ship. The gate rejects the first
	// build result; the rework round fixes it and the gate accepts on rerun.
	buildLaunches, gateLaunches := 0, 0
	var buildPrompts, gatePrompts []string
	var gateTools []string
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			prompt := request.Messages[1].Content
			switch {
			case strings.Contains(prompt, "build the feature"):
				buildLaunches++
				buildPrompts = append(buildPrompts, prompt)
				if buildLaunches == 1 {
					return llm.Completion{Content: "BUILD-V1"}, nil
				}
				return llm.Completion{Content: "BUILD-V2"}, nil
			case strings.Contains(prompt, "review the build"):
				gateLaunches++
				gatePrompts = append(gatePrompts, prompt)
				for _, tool := range request.Tools {
					gateTools = append(gateTools, tool.Name)
				}
				if gateLaunches == 1 {
					return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "verdict-1", Name: "submit_review", Args: map[string]any{"verdict": "rework", "feedback": map[string]any{"build": "deliver V2 instead"}, "summary": "v1 is not acceptable"}}}}, nil
				}
				return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "verdict-2", Name: "submit_review", Args: map[string]any{"verdict": "accept", "summary": "v2 passes the review"}}}}, nil
			case strings.Contains(prompt, "ship the result"):
				return llm.Completion{Content: "SHIP-DONE"}, nil
			}
			t.Fatalf("unexpected child prompt: %s", prompt)
		}
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-1", Name: "plan", Args: map[string]any{
				"goal": "ship with a gate",
				"tasks": []any{
					map[string]any{"id": "build", "agent_id": "repo-a-coder", "prompt": "build the feature"},
					map[string]any{"id": "gate", "agent_id": "repo-a-reviewer", "prompt": "review the build", "review_of": []any{"build"}},
					map[string]any{"id": "ship", "agent_id": "repo-a-qa", "prompt": "ship the result", "depends_on": []any{"gate"}},
				},
			}}}}, nil
		}
		sawSummary := false
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "BUILD-V2") && strings.Contains(message.Content, "SHIP-DONE") && strings.Contains(message.Content, "Rework history") {
				sawSummary = true
			}
		}
		require.True(t, sawSummary, "the parent must receive the summary with the rework history")
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt, MaxTurns: 4}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		t.Fatalf("plan must not reach the tool activity")
		return ToolResult{}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-rework", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the plan", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var parentResult RunResult
	require.NoError(t, env.GetWorkflowResult(&parentResult))
	require.Equal(t, "completed", parentResult.Status)

	require.Equal(t, 2, buildLaunches, "build must run twice: initial + rework round")
	require.Equal(t, 2, gateLaunches, "the gate must re-judge the fixed work")
	// The rework prompt carries the reviewer feedback and the previous result.
	require.Len(t, buildPrompts, 2)
	require.Contains(t, buildPrompts[1], "Rework round 2")
	require.Contains(t, buildPrompts[1], "deliver V2 instead")
	require.Contains(t, buildPrompts[1], "BUILD-V1")
	// The gate got the verdict contract and the injected tool on every run.
	for _, prompt := range gatePrompts {
		require.Contains(t, prompt, "Acceptance gate")
	}
	require.Contains(t, gateTools, "submit_review")

	started := map[string]int{}
	taskRuns := map[string][]string{}
	completed := 0
	rejected, reopened, invalidated := 0, 0, 0
	gateAcceptAt, shipStartedAt := -1, -1
	recorded := recorder.snapshot()
	for index := range recorded {
		event := recorded[index]
		switch event.Type {
		case "plan.task.started":
			started[event.Data["task_id"].(string)]++
			taskRuns[event.Data["task_id"].(string)] = append(taskRuns[event.Data["task_id"].(string)], event.Data["child_run_id"].(string))
			if event.Data["task_id"] == "ship" {
				shipStartedAt = index
			}
		case "plan.task.completed":
			completed++
			if event.Data["task_id"] == "gate" && event.Data["verdict"] == "accept" {
				gateAcceptAt = index
			}
		case "plan.task.rejected":
			rejected++
			require.Equal(t, "build", event.Data["task_id"])
			require.Equal(t, "gate", event.Data["rejected_by"])
			require.Equal(t, "1", fmt.Sprint(event.Data["round"]))
			require.Contains(t, event.Data["feedback"], "deliver V2 instead")
		case "plan.task.reopened":
			reopened++
			require.Equal(t, "build", event.Data["task_id"])
		case "plan.task.invalidated":
			invalidated++
		case "plan.task.failed":
			t.Fatalf("no task may fail inside a bounded rework loop: %#v", event.Data)
		}
	}
	require.Equal(t, 2, started["build"])
	require.Equal(t, 2, started["gate"])
	require.Equal(t, 1, started["ship"])
	// Every launch is its own durable run: workflow ids and event scopes derive
	// from the run id, so a rework round must not reuse the previous attempt's
	// id (the append-only outbox rejects a reused id with new content).
	require.Equal(t, []string{"run-rework/plan/01-build", "run-rework/plan/01-build-r2"}, taskRuns["build"])
	require.Equal(t, []string{"run-rework/plan/02-gate", "run-rework/plan/02-gate-r2"}, taskRuns["gate"])
	require.Equal(t, []string{"run-rework/plan/03-ship"}, taskRuns["ship"])
	require.Equal(t, 5, completed) // build ×2, gate ×2 (rework + accept), ship
	require.Equal(t, 1, rejected)
	require.Equal(t, 1, reopened)
	require.Equal(t, 1, invalidated) // the gate itself while build was reopened
	require.Less(t, gateAcceptAt, shipStartedAt)
}

// TestAgentRunPlanResolvesFreshConfigAtLaunch encodes the stale-snapshot
// incident: a plan resolves all agents up front, but gated tasks and rework
// rounds launch much later — config changed in between (a raised turn budget,
// a different model) must reach the launch, not the plan-start snapshot. The
// resolve mock answers the validation pass with one budget and every launch
// with another; the launched run and its plan.task.started event must carry
// the launch-time value.
func TestAgentRunPlanResolvesFreshConfigAtLaunch(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	const taskCount = 2 // build + gate; the gate launches only after build completes
	resolveCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		resolveCalls++
		budget := 11
		if resolveCalls <= taskCount { // the up-front validation pass
			budget = 4
		}
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt, MaxTurns: budget}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			return llm.Completion{Content: "DONE"}, nil
		}
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-1", Name: "plan", Args: map[string]any{
				"goal": "fresh config at launch",
				"tasks": []any{
					map[string]any{"id": "build", "agent_id": "repo-a-coder", "prompt": "work"},
					map[string]any{"id": "gate", "agent_id": "repo-a-reviewer", "prompt": "review", "depends_on": []any{"build"}},
				},
			}}}}, nil
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		t.Fatalf("plan must not reach the tool activity")
		return ToolResult{}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-fresh-config", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the plan", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())

	startedBudgets := map[string]any{}
	recorded := recorder.snapshot()
	for index := range recorded {
		event := recorded[index]
		if event.Type == "plan.task.started" {
			startedBudgets[event.Data["task_id"].(string)] = event.Data["max_turns"]
		}
	}
	// Both launches carry the launch-time budget, not the validation snapshot —
	// build launches immediately after validation, gate launches only after
	// build completes, and both must see the same fresh value.
	require.Equal(t, 2, resolveCalls-taskCount, "every launch re-resolves")
	require.Equal(t, "11", fmt.Sprint(startedBudgets["build"]))
	require.Equal(t, "11", fmt.Sprint(startedBudgets["gate"]))
}

func TestAgentRunPlanFailureSkipsDependents(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	// DAG: a completes, b fails on its first model call, mid depends on a+b and
	// must be skipped, independent c still finishes.
	sawSummary := false
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			prompt := request.Messages[1].Content
			switch {
			case strings.Contains(prompt, "sabotage"):
				return llm.Completion{}, fmt.Errorf("child model unavailable")
			case strings.Contains(prompt, "work a"):
				return llm.Completion{Content: "A-DONE"}, nil
			case strings.Contains(prompt, "work c"):
				return llm.Completion{Content: "C-DONE"}, nil
			}
			t.Fatalf("unexpected child prompt: %s", prompt)
		}
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-1", Name: "plan", Args: map[string]any{
				"goal": "resilient plan",
				// a, b and c are independent branches — the failure semantics the
				// test drives need them parallel.
				"parallel": true,
				"tasks": []any{
					map[string]any{"id": "a", "agent_id": "repo-a-coder", "prompt": "work a"},
					map[string]any{"id": "b", "agent_id": "repo-a-coder", "prompt": "sabotage the build"},
					map[string]any{"id": "mid", "agent_id": "repo-a-reviewer", "prompt": "merge work", "depends_on": []any{"a", "b"}},
					map[string]any{"id": "c", "agent_id": "repo-a-qa", "prompt": "work c"},
				},
			}}}}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "A-DONE") && strings.Contains(message.Content, "skipped") && strings.Contains(message.Content, "C-DONE") {
				sawSummary = true
			}
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	resolveCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		resolveCalls++
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt, MaxTurns: 4}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(_ context.Context, request ChildRunSummaryRequest) (ChildRunSummary, error) {
		require.Contains(t, request.RunID, "/plan/")
		return ChildRunSummary{Total: 0, Unresolved: 0}, nil
	}, activity.RegisterOptions{Name: ActivitySummarizeChildRun})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-plan-fail", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the plan", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var parentResult RunResult
	require.NoError(t, env.GetWorkflowResult(&parentResult))
	require.Equal(t, "completed", parentResult.Status)
	require.Equal(t, "parent done", parentResult.Answer)
	require.Equal(t, 7, resolveCalls, "every task resolves up front (4), and every launched task re-resolves at launch time (a, b, c) to pick up fresh config; the skipped one never launches")
	require.True(t, sawSummary, "the summary must carry completed, failed and skipped outcomes")

	var failed, skipped, planDone *observation.Event
	childRuns := map[string]bool{}
	recorded := recorder.snapshot()
	for index := range recorded {
		event := recorded[index]
		switch {
		case event.Type == "run.started" && strings.HasPrefix(event.Context.Run, "run-plan-fail/plan/"):
			childRuns[event.Context.Run] = true
		case event.Type == "plan.task.failed":
			failed = &recorded[index]
		case event.Type == "plan.task.skipped":
			skipped = &recorded[index]
		case event.Type == "plan.completed":
			planDone = &recorded[index]
		}
	}
	require.NotNil(t, failed, "the failed task must be recorded")
	require.Equal(t, "b", failed.Data["task_id"])
	require.Equal(t, "run-plan-fail/plan/02-b", failed.Data["child_run_id"])
	require.Equal(t, "delegated_run_failed", failed.Data["error_type"])
	require.Equal(t, "none", failed.Data["effect"], "a child with zero operations has no effect")
	require.NotNil(t, skipped, "the dependent task must be skipped")
	require.Equal(t, "mid", skipped.Data["task_id"])
	require.Equal(t, "upstream_failed", skipped.Data["reason"])
	require.Equal(t, "b", skipped.Data["blocked_by"])
	require.NotNil(t, planDone)
	statuses, ok := planDone.Data["statuses"].(map[string]any)
	require.True(t, ok, "plan.completed must carry per-task statuses")
	require.Equal(t, "completed", statuses["a"])
	require.Equal(t, "failed", statuses["b"])
	require.Equal(t, "skipped", statuses["mid"])
	require.Equal(t, "completed", statuses["c"])
	// The skipped task never runs.
	require.False(t, childRuns["run-plan-fail/plan/03-mid"], "the skipped task must not start a child run")
	require.True(t, childRuns["run-plan-fail/plan/01-a"])
	require.True(t, childRuns["run-plan-fail/plan/02-b"])
	require.True(t, childRuns["run-plan-fail/plan/04-c"])
}

// on_failure="abort": the first failed task must end the plan immediately —
// the still-running independent branch is cancelled (settled as skipped
// plan_aborted, NOT completed), no new task launches, and the summary leads
// with the abort so the parent can diagnose and re-issue instead of waiting
// out the doomed DAG.
func TestAgentRunPlanAbortOnFailure(t *testing.T) {
	if raceEnabled {
		t.Skip("temporal sdk v1.46.0: internal workflow-channel race (channelImpl.Close vs removeReceiveCallback), pre-existing on main @ 99c85b2 (see docs/reports/2026-10-23-kernel-agent-race-fix-dev.md)")
	}
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	// DAG: a fails on its first model call; independent b keeps issuing tool
	// calls (a long-running branch the abort must cut short, never complete).
	sawSummary := false
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			prompt := request.Messages[1].Content
			switch {
			case strings.Contains(prompt, "sabotage"):
				// Non-retryable: the failing branch must settle on its first model
				// call, before the spinning branch can burn its turn budget.
				return llm.Completion{}, temporal.NewNonRetryableApplicationError("child model unavailable", "model_unavailable", nil)
			case strings.Contains(prompt, "spin the branch"):
				if len(request.Tools) == 0 {
					t.Fatal("the spinning branch must be cancelled before its forced finale")
				}
				return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "spin-" + strconv.Itoa(request.Turn), Name: "run_command", Args: map[string]any{"command": []any{"ls"}}}}}, nil
			}
			t.Fatalf("unexpected child prompt: %s", prompt)
		}
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-1", Name: "plan", Args: map[string]any{
				"goal":       "cut losses fast",
				"on_failure": "abort",
				"parallel":   true, // the failing and spinning branches run concurrently
				"tasks": []any{
					map[string]any{"id": "a", "agent_id": "repo-a-coder", "prompt": "sabotage the build"},
					map[string]any{"id": "b", "agent_id": "repo-a-qa", "prompt": "spin the branch", "max_turns": 40},
				},
			}}}}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "aborted") {
				sawSummary = true
			}
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt, MaxTurns: request.MaxTurns}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(context.Context, ChildRunSummaryRequest) (ChildRunSummary, error) {
		return ChildRunSummary{Total: 0, Unresolved: 0}, nil
	}, activity.RegisterOptions{Name: ActivitySummarizeChildRun})
	// The abort cancels the still-running branch. Depending on the simulated
	// interleaving the child may already be gone from the env registry when the
	// cancel lands — the mock covers that case (the running-child fast path
	// needs no mock).
	env.OnRequestCancelExternalWorkflow(mock.Anything, mock.Anything, mock.Anything).Return(nil)
	env.RegisterActivityWithOptions(func(_ context.Context, request ToolRequest) (ToolResult, error) {
		require.Equal(t, "run_command", request.Name)
		return ToolResult{Content: "ok", ExitCode: exitCode(0)}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-plan-abort", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the plan", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var parentResult RunResult
	require.NoError(t, env.GetWorkflowResult(&parentResult))
	require.Equal(t, "completed", parentResult.Status)
	require.True(t, sawSummary, "the parent must see the abort summary")

	var aborted, planDone *observation.Event
	recorded := recorder.snapshot()
	for index := range recorded {
		event := recorded[index]
		switch {
		case event.Type == "plan.aborted":
			aborted = &recorded[index]
		case event.Type == "plan.completed":
			planDone = &recorded[index]
		}
	}
	require.NotNil(t, aborted, "the abort must be recorded")
	require.Equal(t, "a", aborted.Data["task_id"])
	require.NotNil(t, planDone)
	require.Equal(t, "a", planDone.Data["aborted_by"])
	statuses, ok := planDone.Data["statuses"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "failed", statuses["a"])
	require.NotEqual(t, "completed", statuses["b"], "the surviving branch must not read as a deliverable after an abort")
}

// on_failure="stop" bounds the waste without the abort's cruelty: the failed
// branch settles, no new task launches (pending ones skip with plan_stopped),
// but the already-running independent branch finishes and its result lands in
// the summary. No cancellation events.
func TestAgentRunPlanStopOnFailure(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	// DAG: a fails immediately; independent b completes normally; c depends on
	// b — still pending when the stop fires, so it never launches.
	sawSummary := false
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			prompt := request.Messages[1].Content
			switch {
			case strings.Contains(prompt, "sabotage"):
				return llm.Completion{}, temporal.NewNonRetryableApplicationError("child model unavailable", "model_unavailable", nil)
			case strings.Contains(prompt, "work b"):
				return llm.Completion{Content: "B-DONE"}, nil
			}
			t.Fatalf("unexpected child prompt: %s", prompt)
		}
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-1", Name: "plan", Args: map[string]any{
				"goal":       "bound the damage",
				"on_failure": "stop",
				"parallel":   true, // the failing branch and b's branch run concurrently
				"tasks": []any{
					map[string]any{"id": "a", "agent_id": "repo-a-coder", "prompt": "sabotage the build"},
					map[string]any{"id": "b", "agent_id": "repo-a-qa", "prompt": "work b"},
					map[string]any{"id": "c", "agent_id": "repo-a-reviewer", "prompt": "use b", "depends_on": []any{"b"}},
				},
			}}}}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "B-DONE") && strings.Contains(message.Content, "stopped launching") {
				sawSummary = true
			}
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt, MaxTurns: 4}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(context.Context, ChildRunSummaryRequest) (ChildRunSummary, error) {
		return ChildRunSummary{Total: 0, Unresolved: 0}, nil
	}, activity.RegisterOptions{Name: ActivitySummarizeChildRun})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-plan-stop", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the plan", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	require.True(t, sawSummary, "the summary must carry the stop and the surviving branch result")

	var stopped, planDone *observation.Event
	childRuns := map[string]bool{}
	recorded := recorder.snapshot()
	for index := range recorded {
		event := recorded[index]
		switch {
		case event.Type == "run.started" && strings.HasPrefix(event.Context.Run, "run-plan-stop/plan/"):
			childRuns[event.Context.Run] = true
		case event.Type == "plan.stopped":
			stopped = &recorded[index]
		case event.Type == "plan.completed":
			planDone = &recorded[index]
		}
	}
	require.NotNil(t, stopped, "the stop must be recorded")
	require.Equal(t, "a", stopped.Data["task_id"])
	require.Nil(t, planDone.Data["aborted_by"], "stop must not read as an abort")
	require.Equal(t, "a", planDone.Data["stopped_by"])
	statuses, ok := planDone.Data["statuses"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "failed", statuses["a"])
	require.Equal(t, "completed", statuses["b"], "a running healthy branch must finish")
	require.Equal(t, "skipped", statuses["c"])
	require.True(t, childRuns["run-plan-stop/plan/02-b"], "the healthy branch must have run")
	require.False(t, childRuns["run-plan-stop/plan/03-c"], "a stopped task must not start a child run")
}

// mode="wave": the call returns after the first ready batch settles — gated
// tasks stay pending, and the parent re-issues the remainder as a second plan
// whose prompt consumes the first wave's answers via {{task-id.answer}}.
func TestAgentRunPlanWaveStages(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	sawStagedSummary := false
	cPrompt := ""
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			cPrompt = request.Messages[1].Content
			if strings.Contains(cPrompt, "work a") {
				return llm.Completion{Content: "A-DONE"}, nil
			}
			return llm.Completion{Content: "C-DONE"}, nil
		}
		parentCalls++
		if parentCalls == 1 {
			// Wave 1: a runs; c is gated on a and must NOT start in this call.
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-1", Name: "plan", Args: map[string]any{
				"goal": "stage by stage",
				"mode": "wave",
				"tasks": []any{
					map[string]any{"id": "a", "agent_id": "repo-a-coder", "prompt": "work a"},
					map[string]any{"id": "c", "agent_id": "repo-a-qa", "prompt": "finish {{a.answer}}", "depends_on": []any{"a"}},
				},
			}}}}, nil
		}
		if parentCalls == 2 {
			// Wave 2 (re-issue): only c, consuming the recorded answer.
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-2", Name: "plan", Args: map[string]any{
				"goal": "stage by stage, wave 2",
				"mode": "wave",
				"tasks": []any{
					map[string]any{"id": "c", "agent_id": "repo-a-qa", "prompt": "finish {{a.answer}}"},
				},
			}}}}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "not started in this call") {
				sawStagedSummary = true
			}
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt, MaxTurns: 4}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(context.Context, ChildRunSummaryRequest) (ChildRunSummary, error) {
		return ChildRunSummary{Total: 0, Unresolved: 0}, nil
	}, activity.RegisterOptions{Name: ActivitySummarizeChildRun})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-plan-wave", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the plan", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	require.True(t, sawStagedSummary, "the wave summary must name the tasks left for the re-issue")
	require.Contains(t, cPrompt, "A-DONE", "the re-issued task must consume the first wave's answer")

	var planDone *observation.Event
	childRuns := map[string]bool{}
	recorded := recorder.snapshot()
	for index := range recorded {
		event := recorded[index]
		switch {
		case event.Type == "run.started" && strings.HasPrefix(event.Context.Run, "run-plan-wave/plan"):
			childRuns[event.Context.Run] = true
		case event.Type == "plan.completed":
			planDone = &recorded[index]
		}
	}
	require.NotNil(t, planDone)
	require.True(t, childRuns["run-plan-wave/plan/01-a"], "wave 1 runs a")
	require.False(t, childRuns["run-plan-wave/plan/02-c"], "wave 1 must not start the gated task")
	require.True(t, childRuns["run-plan-wave/plan2/01-c"], "the re-issued plan runs c as a fresh staged call")
}

// A child that ends by a policy limit (forced finale: turn_limit and friends)
// finishes its workflow without an error, so the old settlement marked the
// task completed even when its report said "work NOT finished". The task must
// settle as incomplete instead, skip its dependents honestly, and keep the
// executor's handoff report readable in the summary.
func TestAgentRunPlanIncompleteTaskSkipsDependents(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	// DAG: a burns every turn on tool calls and ends by a forced finale that
	// honestly reports the work as unfinished; mid depends on a and must be
	// skipped (nothing to build on); independent c still finishes.
	sawSummary := false
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			prompt := request.Messages[1].Content
			switch {
			case strings.Contains(prompt, "exhaust turns"):
				// Loop turns carry tools; the forced finale does not.
				if len(request.Tools) == 0 {
					return llm.Completion{Content: "work NOT finished: ran out of turns"}, nil
				}
				return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "spin-" + strconv.Itoa(request.Turn), Name: "run_command", Args: map[string]any{"command": []any{"ls"}}}}}, nil
			case strings.Contains(prompt, "work c"):
				return llm.Completion{Content: "C-DONE"}, nil
			}
			t.Fatalf("unexpected child prompt: %s", prompt)
		}
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-1", Name: "plan", Args: map[string]any{
				"goal":     "honest plan",
				"parallel": true, // a's branch and c run concurrently
				"tasks": []any{
					map[string]any{"id": "a", "agent_id": "repo-a-coder", "prompt": "exhaust turns"},
					map[string]any{"id": "mid", "agent_id": "repo-a-reviewer", "prompt": "merge work", "depends_on": []any{"a"}},
					map[string]any{"id": "c", "agent_id": "repo-a-qa", "prompt": "work c"},
				},
			}}}}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "incomplete") && strings.Contains(message.Content, "work NOT finished") && strings.Contains(message.Content, "C-DONE") {
				sawSummary = true
			}
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	resolveCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		resolveCalls++
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt, MaxTurns: 4, AutoApproveTools: []string{"run_command"}}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(_ context.Context, request ChildRunSummaryRequest) (ChildRunSummary, error) {
		require.Contains(t, request.RunID, "/plan/")
		return ChildRunSummary{Total: 0, Unresolved: 0}, nil
	}, activity.RegisterOptions{Name: ActivitySummarizeChildRun})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		return ToolResult{Content: "exit_code=0"}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-plan-inc", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the plan", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var parentResult RunResult
	require.NoError(t, env.GetWorkflowResult(&parentResult))
	require.Equal(t, "completed", parentResult.Status)
	require.Equal(t, "parent done", parentResult.Answer)
	require.True(t, sawSummary, "the summary must carry the incomplete outcome with the executor's honest report")

	var incomplete, skipped, planDone *observation.Event
	childRuns := map[string]bool{}
	recorded := recorder.snapshot()
	for index := range recorded {
		event := recorded[index]
		switch {
		case event.Type == "run.started" && strings.HasPrefix(event.Context.Run, "run-plan-inc/plan/"):
			childRuns[event.Context.Run] = true
		case event.Type == "plan.task.incomplete":
			incomplete = &recorded[index]
		case event.Type == "plan.task.skipped":
			skipped = &recorded[index]
		case event.Type == "plan.completed":
			planDone = &recorded[index]
		}
	}
	require.NotNil(t, incomplete, "the limited task must settle as incomplete, not completed")
	require.Equal(t, "a", incomplete.Data["task_id"])
	require.Equal(t, "run-plan-inc/plan/01-a", incomplete.Data["child_run_id"])
	require.Equal(t, "turn_limit", incomplete.Data["child_status"])
	require.NotNil(t, skipped, "the dependent task must be skipped")
	require.Equal(t, "mid", skipped.Data["task_id"])
	require.Equal(t, "upstream_incomplete", skipped.Data["reason"])
	require.Equal(t, "a", skipped.Data["blocked_by"])
	require.NotNil(t, planDone)
	statuses, ok := planDone.Data["statuses"].(map[string]any)
	require.True(t, ok, "plan.completed must carry per-task statuses")
	require.Equal(t, "incomplete", statuses["a"])
	require.Equal(t, "skipped", statuses["mid"])
	require.Equal(t, "completed", statuses["c"])
	// The skipped task never runs; the limited one did.
	require.False(t, childRuns["run-plan-inc/plan/02-mid"], "the skipped task must not start a child run")
	require.True(t, childRuns["run-plan-inc/plan/01-a"])
	require.True(t, childRuns["run-plan-inc/plan/03-c"])
}

func TestAgentRunPlanWidthLimit(t *testing.T) {
	if MaxDelegationWidth < 2 {
		t.Fatal("width limit test needs MaxDelegationWidth >= 2")
	}
	const tasks = 10 // MaxDelegationWidth + 2
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			return llm.Completion{Content: "child done"}, nil
		}
		parentCalls++
		if parentCalls == 1 {
			planTasks := make([]any, 0, tasks)
			for i := 1; i <= tasks; i++ {
				planTasks = append(planTasks, map[string]any{"id": fmt.Sprintf("t%02d", i), "agent_id": "repo-a-coder", "prompt": fmt.Sprintf("work item %02d", i)})
			}
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-1", Name: "plan", Args: map[string]any{"goal": "fan out", "parallel": true, "tasks": planTasks}}}}, nil
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt, MaxTurns: 4}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-plan-wide", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "fan out", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())

	var startedIdx, completedIdx []int
	recorded := recorder.snapshot()
	for index := range recorded {
		switch recorded[index].Type {
		case "plan.task.started":
			startedIdx = append(startedIdx, index)
		case "plan.task.completed":
			completedIdx = append(completedIdx, index)
		}
	}
	require.Len(t, startedIdx, tasks, "every task must start")
	require.Len(t, completedIdx, tasks, "every task must complete")
	// The first MaxDelegationWidth tasks start without waiting.
	require.Less(t, startedIdx[MaxDelegationWidth-1], completedIdx[0])
	// Launching beyond the width limit waits for a free slot.
	require.Greater(t, startedIdx[MaxDelegationWidth], completedIdx[0])
	// Awaits stay FIFO.
	require.Less(t, completedIdx[0], completedIdx[1])
}

func TestAgentRunPlanValidationRejectsCycle(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	sawRejection := false
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-1", Name: "plan", Args: map[string]any{
				"tasks": []any{
					map[string]any{"id": "a", "agent_id": "repo-a-coder", "prompt": "work a", "depends_on": []any{"b"}},
					map[string]any{"id": "b", "agent_id": "repo-a-coder", "prompt": "work b", "depends_on": []any{"a"}},
				},
			}}}}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "Plan rejected before execution") && strings.Contains(message.Content, "cycle") {
				sawRejection = true
			}
		}
		return llm.Completion{Content: "did it myself"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(context.Context, ResolveAgentRequest) (RunInput, error) {
		t.Fatalf("an invalid plan must not resolve any agent")
		return RunInput{}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-plan-cycle", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the plan", MaxTurns: 4})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var parentResult RunResult
	require.NoError(t, env.GetWorkflowResult(&parentResult))
	require.Equal(t, "completed", parentResult.Status)
	require.Equal(t, "did it myself", parentResult.Answer)
	require.True(t, sawRejection, "the parent must see the rejection reason")

	var rejected *observation.Event
	recorded := recorder.snapshot()
	for index := range recorded {
		event := recorded[index]
		require.NotEqual(t, "plan.started", event.Type, "an invalid plan must not start")
		require.NotEqual(t, "plan.task.started", event.Type, "an invalid plan must not launch tasks")
		if event.Type == "tool.failed" && event.Data["error_type"] == "plan_invalid" {
			rejected = &recorded[index]
		}
	}
	require.NotNil(t, rejected, "the cycle must be rejected as plan_invalid")
	require.Equal(t, "none", rejected.Data["effect"])
	require.Equal(t, "plan", rejected.Data["tool"])
}

func TestAgentRunPlanWithApproval(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	sawChildAnswer := false
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			return llm.Completion{Content: "child done"}, nil
		}
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-1", Name: "plan", Args: map[string]any{
				"goal":  "approved work",
				"tasks": []any{map[string]any{"id": "a", "agent_id": "repo-a-coder", "prompt": "work a"}},
			}}}}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "child done") {
				sawChildAnswer = true
			}
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		require.Equal(t, "run-approve-plan/plan/01-a", request.RunID)
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt, MaxTurns: 4}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})
	env.RegisterActivityWithOptions(func(context.Context, ToolRequest) (ToolResult, error) {
		t.Fatalf("plan must not reach the tool activity")
		return ToolResult{}, nil
	}, activity.RegisterOptions{Name: ActivityRunTool})
	args := map[string]any{
		"goal":  "approved work",
		"tasks": []any{map[string]any{"id": "a", "agent_id": "repo-a-coder", "prompt": "work a"}},
	}
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(ApprovalSignal, Approval{OperationID: "run-approve-plan/turn/01/plan-1", ArgumentsHash: operationArgumentsHash(args), Approved: true, ActorID: "lead", Reason: "go ahead"})
	}, time.Second)

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-approve-plan", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the plan", MaxTurns: 4, RequireToolApproval: true, ApprovalTimeoutSeconds: 5})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var parentResult RunResult
	require.NoError(t, env.GetWorkflowResult(&parentResult))
	require.Equal(t, "completed", parentResult.Status)
	require.Equal(t, "parent done", parentResult.Answer)
	require.True(t, sawChildAnswer, "the approved plan must run and its answers must reach the parent")

	require.Less(t, indexEvent(recorder.snapshot(), "approval.requested"), indexEvent(recorder.snapshot(), "approval.granted"))
	require.Less(t, indexEvent(recorder.snapshot(), "approval.granted"), indexEvent(recorder.snapshot(), "plan.started"))
	require.Less(t, indexEvent(recorder.snapshot(), "plan.started"), indexEvent(recorder.snapshot(), "plan.completed"))
	recorded := recorder.snapshot()
	for _, event := range recorded {
		require.NotEqual(t, "tool.blocked", event.Type, "the approved plan must not be blocked")
	}
}

func TestAgentRunPlanTemplatesAndReplan(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	registerExtractionChild(env)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	// Turn 1: plan one runs `first`. Turn 2: a re-plan references {{first.answer}}
	// as a prior answer, and a dependency placeholder {{reuse.answer}} inline.
	sawSummary := false
	parentCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, request ModelRequest) (llm.Completion, error) {
		if strings.Contains(request.Messages[0].Content, "child-system-prompt") {
			prompt := request.Messages[1].Content
			switch {
			case strings.Contains(prompt, "do the first step"):
				return llm.Completion{Content: "FIRST-ANSWER"}, nil
			case strings.Contains(prompt, "Summarize"):
				require.Contains(t, prompt, "FIRST-ANSWER", "prior-plan placeholder must be interpolated")
				return llm.Completion{Content: "REUSE-DONE"}, nil
			case strings.Contains(prompt, "Act on"):
				require.Contains(t, prompt, "REUSE-DONE", "dependency placeholder must be interpolated")
				require.NotContains(t, prompt, "Upstream results", "explicit placeholders suppress the auto section")
				return llm.Completion{Content: "JOINED-DONE"}, nil
			}
			t.Fatalf("unexpected child prompt: %s", prompt)
		}
		parentCalls++
		if parentCalls == 1 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-1", Name: "plan", Args: map[string]any{
				"tasks": []any{map[string]any{"id": "first", "agent_id": "repo-a-coder", "prompt": "do the first step"}},
			}}}}, nil
		}
		if parentCalls == 2 {
			return llm.Completion{ToolCalls: []llm.ToolCall{{ID: "plan-2", Name: "plan", Args: map[string]any{
				"tasks": []any{
					map[string]any{"id": "reuse", "agent_id": "repo-a-coder", "prompt": "Summarize {{first.answer}} in one line"},
					map[string]any{"id": "joined", "agent_id": "repo-a-reviewer", "prompt": "Act on {{reuse.answer}} now", "depends_on": []any{"reuse"}},
				},
			}}}}, nil
		}
		for _, message := range request.Messages {
			if message.Role == "tool" && strings.Contains(message.Content, "JOINED-DONE") {
				sawSummary = true
			}
		}
		return llm.Completion{Content: "parent done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})
	env.RegisterActivityWithOptions(func(_ context.Context, request ResolveAgentRequest) (RunInput, error) {
		return RunInput{SystemPrompt: "child-system-prompt", Model: "child-model", AgentID: request.AgentID, DelegationDepth: request.DelegationDepth, RunID: request.RunID, Project: request.Project, TaskID: request.TaskID, Prompt: request.Prompt, MaxTurns: 4}, nil
	}, activity.RegisterOptions{Name: ActivityResolveAgent})

	registerExtraction(env, KnowledgeExtractResult{}, nil)
	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-plan-tmpl", Project: "repo-a", TaskID: "task-1", ActorID: "lead", Prompt: "run the plans", MaxTurns: 6})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var parentResult RunResult
	require.NoError(t, env.GetWorkflowResult(&parentResult))
	require.Equal(t, "completed", parentResult.Status)
	require.Equal(t, "parent done", parentResult.Answer)
	require.True(t, sawSummary, "the second plan summary must reach the parent")
	completedPlans := 0
	childRunIDs := map[string]bool{}
	recorded := recorder.snapshot()
	for index := range recorded {
		if recorded[index].Type == "plan.completed" {
			completedPlans++
		}
		if recorded[index].Type == "plan.task.started" {
			childRunIDs[recorded[index].Data["child_run_id"].(string)] = true
		}
	}
	require.Equal(t, 2, completedPlans, "both plans must execute")
	require.True(t, childRunIDs["run-plan-tmpl/plan/01-first"])
	require.True(t, childRunIDs["run-plan-tmpl/plan2/01-reuse"], "the second plan call must namespace its task runs")
	require.True(t, childRunIDs["run-plan-tmpl/plan2/02-joined"])
}

func TestAgentRunStartsDetachedKnowledgeExtraction(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	env.RegisterWorkflowWithOptions(KnowledgeExtractionWorkflow, workflow.RegisterOptions{Name: KnowledgeExtractionWorkflowName})
	var childInputs []KnowledgeExtractionInput
	env.OnWorkflow(KnowledgeExtractionWorkflowName, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		childInputs = append(childInputs, args.Get(1).(KnowledgeExtractionInput))
	}).Return(nil)
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	env.RegisterActivityWithOptions(func(context.Context, ModelRequest) (llm.Completion, error) {
		return llm.Completion{Content: "done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})

	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-detach", Project: "repo-a", Prompt: "work"})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status)

	// The run's own event stream ends with its terminal events: extraction
	// events come from the detached child, never from the run workflow itself.
	require.Empty(t, eventsOfType(recorder.snapshot(), "knowledge.extraction.started"))
	require.Empty(t, eventsOfType(recorder.snapshot(), "knowledge.extraction.failed"))

	// The child is started exactly once and receives the exact continuation
	// point of the run's event chain.
	require.Len(t, childInputs, 1)
	handoff := childInputs[0]
	require.Equal(t, "run-detach", handoff.Run.RunID)
	require.Equal(t, "repo-a", handoff.Run.Project)
	require.Equal(t, eventScope("temporality-agent-kernel", "repo-a", "run-detach"), handoff.Scope)
	require.NotZero(t, handoff.Sequence, "the sequence must continue after the run's own events")
	require.NotEmpty(t, handoff.PreviousEventID)
	// The last parent event is agent.summary; extraction chains onto it.
	summary := eventsOfType(recorder.snapshot(), "agent.summary")
	require.NotEmpty(t, summary)
	require.Equal(t, summary[0].EventID, handoff.PreviousEventID)
	require.EqualValues(t, summary[0].Data["sequence"], handoff.Sequence)
	require.Equal(t, "run-detach/turn/01", handoff.ParentFrame)
}

func TestAgentRunExtractionChildFailureDoesNotFailRun(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	env.RegisterWorkflowWithOptions(KnowledgeExtractionWorkflow, workflow.RegisterOptions{Name: KnowledgeExtractionWorkflowName})
	// The detached child dies right after start: the run has already handed
	// off and must complete regardless — extraction is best-effort by design,
	// and its failures are recorded inside the child, never by the run.
	env.OnWorkflow(KnowledgeExtractionWorkflowName, mock.Anything, mock.Anything).Return(errors.New("extraction worker crashed"))
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	env.RegisterActivityWithOptions(func(context.Context, HintRequest) ([]Hint, error) { return nil, nil }, activity.RegisterOptions{Name: ActivityKnowledgeHints})
	env.RegisterActivityWithOptions(func(context.Context, ModelRequest) (llm.Completion, error) {
		return llm.Completion{Content: "done"}, nil
	}, activity.RegisterOptions{Name: ActivityCallModel})

	env.ExecuteWorkflow("AgentRun", RunInput{RunID: "run-ext-fail", Project: "repo-a", Prompt: "work"})
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError(), "extraction child failure must not fail the run")
	var result RunResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, "completed", result.Status)
	require.Equal(t, "done", result.Answer)
}

// knowledgeExtractionTestEnv builds a test environment for the detached
// extraction workflow with the standard recording activity mock.
func knowledgeExtractionTestEnv(t *testing.T) (*testsuite.TestWorkflowEnvironment, *eventRecorder) {
	t.Helper()
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(KnowledgeExtractionWorkflow, workflow.RegisterOptions{Name: KnowledgeExtractionWorkflowName})
	recorder := newEventRecorder()
	env.RegisterActivityWithOptions(func(_ context.Context, event observation.Event) error {
		require.NoError(t, event.Validate())
		recorder.record(event)
		return nil
	}, activity.RegisterOptions{Name: ActivityRecordEvent})
	return env, recorder
}

// extractionHandoff mimics the continuation point a finished run hands over.
func extractionHandoff(runID, project string, sequence int) KnowledgeExtractionInput {
	scope := eventScope("temporality-agent-kernel", project, runID)
	return KnowledgeExtractionInput{
		Run:             RunInput{RunID: runID, Project: project, Prompt: "run the build"},
		Scope:           scope,
		ParentFrame:     runID + "/turn/01",
		Sequence:        sequence,
		PreviousEventID: fmt.Sprintf("%s/event/%06d", scope, sequence),
	}
}

func TestKnowledgeExtractionWorkflowProposesAndStrengthens(t *testing.T) {
	env, recordedPtr := knowledgeExtractionTestEnv(t)
	newID := extractionKnowledgeID("repo-a", "The build requires a pre-existing out directory.")
	existingID := extractionKnowledgeID("repo-a", "The fetch command accepts a -limit flag, not --count.")
	registerExtraction(env, KnowledgeExtractResult{
		Candidates: []KnowledgeCandidate{
			{KnowledgeID: newID, Kind: "observation", Proposition: "The build requires a pre-existing out directory.", Evidence: []string{"run-ext/turn/01/call-1"}, Confidence: 0.9},
			{KnowledgeID: existingID, Kind: "claim", Proposition: "The fetch command accepts a -limit flag, not --count.", Evidence: []string{"run-ext/turn/01/call-1"}, Existing: true},
		},
		Duplicates: 1,
		Invalid:    2,
		HintFeedback: []HintFeedback{
			{HintID: "hint-1", KnowledgeID: "ext/hint", Proposition: "The fetch command accepts a -limit flag.", Used: true, MatchedBy: []string{"term:fetch", "term:limit"}},
			{HintID: "hint-2", KnowledgeID: "ext/other", Proposition: "The indexer skips vendored directories.", Used: false},
		},
		HintOutcomes: []HintOutcome{
			{HintID: "hint-1", KnowledgeID: "ext/hint", Outcome: "helpful"},
			{HintID: "hint-2", KnowledgeID: "ext/other", Outcome: "harmful"},
		},
	}, nil)
	env.RegisterActivityWithOptions(func(_ context.Context, query KnowledgeLookupQuery) (KnowledgeLookupResult, error) {
		require.Equal(t, existingID, query.KnowledgeID)
		return KnowledgeLookupResult{Exists: true, State: "proposed"}, nil
	}, activity.RegisterOptions{Name: ActivityKnowledgeLookup})

	const parentSequence = 7
	env.ExecuteWorkflow(KnowledgeExtractionWorkflowName, extractionHandoff("run-ext", "repo-a", parentSequence))
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	recorded := recordedPtr.snapshot()

	var proposed, confirmed, started, completed, hintUsed, hintIgnored *observation.Event
	var hintOutcomes []*observation.Event
	for index := range recorded {
		event := &recorded[index]
		switch event.Type {
		case "knowledge.extraction.started":
			started = event
		case "knowledge.extraction.completed":
			completed = event
		case "knowledge.proposed":
			if event.Data["producer"] == "knowledge-extractor" {
				proposed = event
			}
		case "knowledge.confirmed":
			if event.Data["extraction_id"] != nil {
				confirmed = event
			}
		case "hint.used":
			hintUsed = event
		case "hint.ignored":
			hintIgnored = event
		case "hint.outcome":
			hintOutcomes = append(hintOutcomes, event)
		}
	}
	require.NotNil(t, started, "knowledge.extraction.started missing")
	require.NotNil(t, completed, "knowledge.extraction.completed missing")
	require.NotNil(t, proposed, "extraction must propose new knowledge")
	require.NotNil(t, confirmed, "extraction must strengthen existing knowledge")

	// The child continues the run's event chain: first event id continues the
	// parent's sequence and caused_by points at the parent's last event.
	handoff := extractionHandoff("run-ext", "repo-a", parentSequence)
	require.Equal(t, fmt.Sprintf("%s/event/%06d", handoff.Scope, parentSequence+1), started.EventID)
	require.Equal(t, []any{handoff.PreviousEventID}, started.Data["caused_by"])
	require.Equal(t, "run-ext/extraction", started.Data["frame_id"])
	require.Equal(t, "run-ext/turn/01", started.Data["parent_frame_id"])

	require.Equal(t, extractionIdentity("run-ext"), started.Data["extraction_id"])
	require.Equal(t, ExtractorVersion, started.Data["extractor_version"])
	require.Equal(t, newID, proposed.Data["knowledge_id"])
	require.Equal(t, "observation", proposed.Data["kind"])
	require.Equal(t, 0.9, proposed.Data["confidence"])
	require.Equal(t, "knowledge-extractor", proposed.Data["producer"])
	require.NotEmpty(t, proposed.Evidence)
	require.Equal(t, "run-ext/turn/01/call-1", proposed.Evidence[0].Ref)

	require.Equal(t, existingID, confirmed.Data["knowledge_id"])
	require.Equal(t, ExtractionReverificationRule, confirmed.Data["rule"])

	require.EqualValues(t, 2, completed.Data["candidates_count"])
	require.EqualValues(t, 1, completed.Data["proposed"])
	require.EqualValues(t, 1, completed.Data["strengthened"])
	require.EqualValues(t, 1, completed.Data["duplicates_skipped"])
	require.EqualValues(t, 2, completed.Data["invalid_skipped"])

	// Hint usage is classified from the run output, not recorded at injection time.
	require.NotNil(t, hintUsed, "hint.used missing")
	require.Equal(t, "hint-1", hintUsed.Data["hint_id"])
	require.Equal(t, "ext/hint", hintUsed.Data["knowledge_id"])
	require.Equal(t, []any{"term:fetch", "term:limit"}, hintUsed.Data["matched_by"])
	require.NotNil(t, hintIgnored, "hint.ignored missing")
	require.Equal(t, "hint-2", hintIgnored.Data["hint_id"])
	require.Equal(t, "hint-usage-lexical.v1", hintIgnored.Data["matcher"])

	// Judged outcomes are separate events: used ≠ helpful (§11), the verdict
	// is the extractor's, and it feeds the B4 ranking factor via the journal.
	require.Len(t, hintOutcomes, 2)
	require.Equal(t, "hint-1", hintOutcomes[0].Data["hint_id"])
	require.Equal(t, "ext/hint", hintOutcomes[0].Data["knowledge_id"])
	require.Equal(t, "helpful", hintOutcomes[0].Data["outcome"])
	require.Equal(t, "extraction-judgment.v1", hintOutcomes[0].Data["matcher"])
	require.Equal(t, "harmful", hintOutcomes[1].Data["outcome"])
	for _, outcome := range hintOutcomes {
		require.NoError(t, outcome.Validate())
	}
}

func TestKnowledgeExtractionWorkflowChallengesContradictedAndAged(t *testing.T) {
	env, recordedPtr := knowledgeExtractionTestEnv(t)
	staleProposition := "The fetch command accepts a -limit flag, not --count."
	newProposition := "The fetch command accepts a --count flag, not -limit."
	newID := extractionKnowledgeID("repo-a", newProposition)
	registerExtraction(env, KnowledgeExtractResult{
		Candidates: []KnowledgeCandidate{
			{KnowledgeID: newID, Kind: "observation", Proposition: newProposition, Evidence: []string{"run-ch/turn/01/call-1"}, Contradicts: "ext/stale"},
		},
		Aging: []AgingCandidate{
			{KnowledgeID: "ext/aging", Proposition: "Old unused proposal.", AgeDays: 21},
			{KnowledgeID: "ext/gone", Proposition: "Already retired.", AgeDays: 30},
		},
	}, nil)
	env.RegisterActivityWithOptions(func(_ context.Context, query KnowledgeLookupQuery) (KnowledgeLookupResult, error) {
		switch query.KnowledgeID {
		case "ext/stale":
			return KnowledgeLookupResult{Exists: true, State: "confirmed", Proposition: staleProposition}, nil
		case "ext/aging":
			return KnowledgeLookupResult{Exists: true, State: "proposed", Proposition: "Old unused proposal."}, nil
		case "ext/gone":
			return KnowledgeLookupResult{Exists: true, State: "invalidated", Proposition: "Already retired."}, nil
		}
		return KnowledgeLookupResult{}, nil
	}, activity.RegisterOptions{Name: ActivityKnowledgeLookup})

	env.ExecuteWorkflow(KnowledgeExtractionWorkflowName, extractionHandoff("run-ch", "repo-a", 3))
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	recorded := recordedPtr.snapshot()

	var proposedEvent *observation.Event
	challenged := map[string]*observation.Event{}
	var completed *observation.Event
	for index := range recorded {
		event := &recorded[index]
		switch event.Type {
		case "knowledge.proposed":
			if event.Data["producer"] == "knowledge-extractor" {
				proposedEvent = event
			}
		case "knowledge.challenged":
			challenged[event.Data["knowledge_id"].(string)] = event
		case extractionCompletedEvent:
			completed = event
		}
	}
	require.NotNil(t, proposedEvent, "the corrected fact must be proposed")
	require.Equal(t, newID, proposedEvent.Data["knowledge_id"])

	require.Len(t, challenged, 2, "the stale and the aging item are challenged, the terminal one is skipped")
	contradiction := challenged["ext/stale"]
	require.NotNil(t, contradiction)
	require.Equal(t, ExtractionContradictionRule, contradiction.Data["rule"])
	require.Equal(t, newID, contradiction.Data["contradicted_by"])
	require.Equal(t, staleProposition, contradiction.Data["proposition"], "the challenge must carry the target text, not a bare id")
	require.Contains(t, contradiction.Data["reason"], newProposition)
	require.Equal(t, "run-ch/turn/01/call-1", contradiction.Evidence[0].Ref)

	aging := challenged["ext/aging"]
	require.NotNil(t, aging)
	require.Equal(t, AgingRule, aging.Data["rule"])
	require.Equal(t, "Old unused proposal.", aging.Data["proposition"])
	require.Contains(t, aging.Data["reason"], "21 days")

	require.NotNil(t, completed)
	require.EqualValues(t, 1, completed.Data["challenged"])
	require.EqualValues(t, 1, completed.Data["aged"])
}

func TestKnowledgeExtractionWorkflowFailureIsContained(t *testing.T) {
	env, recordedPtr := knowledgeExtractionTestEnv(t)
	registerExtraction(env, KnowledgeExtractResult{}, errors.New("model returned invalid JSON"))

	env.ExecuteWorkflow(KnowledgeExtractionWorkflowName, extractionHandoff("run-ext-fail", "repo-a", 5))
	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError(), "extraction failure must not fail the workflow")

	failed := eventsOfType(recordedPtr.snapshot(), "knowledge.extraction.failed")
	require.Len(t, failed, 1)
	require.Contains(t, failed[0].Data["error"], "invalid JSON")
	require.Equal(t, extractionIdentity("run-ext-fail"), failed[0].Data["extraction_id"])
	require.Empty(t, eventsOfType(recordedPtr.snapshot(), "knowledge.extraction.completed"))
}
func eventsOfType(events []observation.Event, eventType string) []observation.Event {
	var matched []observation.Event
	for _, event := range events {
		if event.Type == eventType {
			matched = append(matched, event)
		}
	}
	return matched
}

func TestNormalizeTurnBudgetHonorsConfiguredValues(t *testing.T) {
	cases := []struct {
		in   int
		want int
	}{
		{0, DefaultMaxTurns},
		{-3, DefaultMaxTurns},
		{1, 1},
		{8, 8},
		{24, 24},
		{40, 40},
		{100, 100},
		{101, MaxTurnsCeiling},
		{1000, MaxTurnsCeiling},
	}
	for _, c := range cases {
		if got := normalizeTurnBudget(c.in); got != c.want {
			t.Fatalf("normalizeTurnBudget(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}

// The human chat copy is built from these facts: the serving provider and the
// silent wait ride the failure payload, so the localized sentence never has
// to parse the raw activity chain.
func TestModelFailureDataCarriesProviderAndElapsed(t *testing.T) {
	detail := "context deadline exceeded (Client.Timeout or context cancellation while reading body) (served by provider Xiaomi) (type: timeoutError, retryable: true)"
	if got := servedByProvider(detail); got != "Xiaomi" {
		t.Fatalf("servedByProvider = %q, want Xiaomi", got)
	}
	if got := servedByProvider("boom"); got != "" {
		t.Fatalf("servedByProvider with no route must be empty, got %q", got)
	}
	data := modelFailureData(errors.New(detail), 210*time.Second, 3, "glm-5.3")
	if data["elapsed_ms"] != int64(210_000) {
		t.Fatalf("elapsed_ms = %v, want 210000", data["elapsed_ms"])
	}
	if data["provider"] != "Xiaomi" || data["model"] != "glm-5.3" || data["turn"] != 3 {
		t.Fatalf("the payload lost its human facts: %v", data)
	}
	if !strings.Contains(data["error"].(string), "timeoutError") {
		t.Fatalf("the raw detail must survive for the details layer: %v", data["error"])
	}
}
