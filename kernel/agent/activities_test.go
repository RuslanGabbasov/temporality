package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rostamlabs/rembed"
	"github.com/temporality-project/temporality/kernel/mcpclient"
	"github.com/temporality-project/temporality/kernel/sandbox"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestKnowledgeHintsRuntimeRequestIsBoundedAndCarriesActivation(t *testing.T) {
	var got map[string]any
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != "/v1/observations/hints" {
			t.Errorf("path = %s", request.URL.Path)
		}
		if err := json.NewDecoder(request.Body).Decode(&got); err != nil {
			return nil, err
		}
		responseBody := `{"activation_id":"run-1/activation/abc","hints":[]}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(responseBody)), Header: make(http.Header)}, nil
	})}
	activities := &Activities{HTTP: client, TemporalityURL: "http://observation.invalid"}
	toolResult := strings.Repeat("x", 8100) + " token=super-secret"
	hints, err := activities.KnowledgeHints(context.Background(), HintRequest{
		Project: "demo", RunID: "run-1", Query: "the task", Trigger: "tool.failed",
		ActivationID: "run-1/activation/abc", Tool: "mcp__git__status", MCPServer: "git",
		ToolResult: toolResult, ErrorClass: "timeout", IssuedKnowledgeIDs: []string{"k1"},
		ActivationSourceID: "run-1/turn/1/op-1",
	})
	if err != nil {
		t.Fatalf("KnowledgeHints: %v", err)
	}
	if len(hints) != 0 {
		t.Fatalf("hints = %#v", hints)
	}
	for key, want := range map[string]string{
		"trigger": "tool.failed", "activation_id": "run-1/activation/abc", "tool": "mcp__git__status",
		"mcp_server": "git", "error_class": "timeout", "activation_source_id": "run-1/turn/1/op-1",
	} {
		if got[key] != want {
			t.Errorf("payload[%s] = %v, want %s", key, got[key], want)
		}
	}
	if got["issued_knowledge_ids"].([]any)[0] != "k1" {
		t.Errorf("issued ids = %v", got["issued_knowledge_ids"])
	}
	result, ok := got["tool_result"].(string)
	if !ok || len([]rune(result)) > 8000 || strings.Contains(result, "super-secret") {
		t.Errorf("tool_result was not bounded/redacted (runes=%d)", len([]rune(result)))
	}
}

// A deadline-free caller (web-chat turn, knowledge search) must not inherit
// the Activities HTTP client's model-sized timeout (180s): hints are advisory
// context, and a journal busy recomputing a cold projection may hold the
// call for its whole recompute.
func TestKnowledgeHintsBoundsDeadlineFreeCall(t *testing.T) {
	bounded := false
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		_, bounded = request.Context().Deadline()
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"hints":[]}`)), Header: make(http.Header)}, nil
	})}
	activities := &Activities{HTTP: client, TemporalityURL: "http://observation.invalid"}
	if _, err := activities.KnowledgeHints(context.Background(), HintRequest{Project: "demo", Query: "the task"}); err != nil {
		t.Fatalf("KnowledgeHints: %v", err)
	}
	if !bounded {
		t.Fatal("deadline-free caller: the hints request carries no deadline")
	}
}

// The hint query is bounded to what the journal accepts, and both ends carry
// signal: a task brief states the assignment at the head, a chat transcript
// appends the NEW request at the tail. A head-only trim dropped the request a
// chat run actually starts from, so the hints matched the history instead.
func TestBoundedHintQueryKeepsHeadAndTail(t *testing.T) {
	newest := "the newest request names gatekeeper tokens"
	long := strings.Repeat("earlier dialogue line\n", 400) + newest

	bounded := boundedHintQuery(long, 4000)
	if runes := len([]rune(bounded)); runes > 4000 {
		t.Fatalf("bounded query = %d runes, want <= 4000", runes)
	}
	if !strings.HasPrefix(bounded, "earlier dialogue line") {
		t.Errorf("head lost: %q", bounded)
	}
	if !strings.HasSuffix(bounded, newest) {
		t.Errorf("tail lost: %q", bounded)
	}
	if short := "the task"; boundedHintQuery(short, 4000) != short {
		t.Errorf("short query was rewritten: %q", boundedHintQuery(short, 4000))
	}
}

// The bound is applied to the outgoing request, not just to a local variable.
func TestKnowledgeHintsBoundsLongQueryKeepingTail(t *testing.T) {
	var got map[string]any
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(request.Body).Decode(&got); err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"hints":[]}`)), Header: make(http.Header)}, nil
	})}
	activities := &Activities{HTTP: client, TemporalityURL: "http://observation.invalid"}
	newest := "the newest request names gatekeeper tokens"
	if _, err := activities.KnowledgeHints(context.Background(), HintRequest{
		Project: "demo", RunID: "run-1", Query: strings.Repeat("earlier dialogue line\n", 400) + newest,
	}); err != nil {
		t.Fatalf("KnowledgeHints: %v", err)
	}
	query, _ := got["query"].(string)
	if runes := len([]rune(query)); runes > 4000 {
		t.Fatalf("payload query = %d runes, want <= 4000", runes)
	}
	if !strings.HasSuffix(query, newest) {
		t.Errorf("payload query lost the tail: %q", query)
	}
}

type recordingSandbox struct {
	mu       sync.Mutex
	commands [][]string
}

func (r *recordingSandbox) SandboxRoot() string                          { return os.TempDir() }
func (r *recordingSandbox) DefaultImage() string                          { return "sandbox@sha256:recording" }
func (r *recordingSandbox) ResolveWorkspace(path string) (string, error) { return path, nil }

func (r *recordingSandbox) OperationState(scratchKey, operationID string) (sandbox.OperationState, error) {
	return sandbox.OperationState{}, nil
}

func (r *recordingSandbox) KillOperation(scratchKey, operationID string) (bool, error) {
	return false, nil
}

func (r *recordingSandbox) Execute(_ context.Context, request sandbox.Request) (sandbox.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commands = append(r.commands, request.Command)
	return sandbox.Result{Output: "ok", ExitCode: 0}, nil
}

func runCommand(t *testing.T, activities *Activities, runID, operationID string) error {
	t.Helper()
	_, err := activities.RunTool(context.Background(), ToolRequest{
		RunID: runID, OperationID: operationID, Name: "run_command",
		Arguments: map[string]any{"command": []string{"touch", "evidence.txt"}},
	})
	return err
}

func TestRunToolWithoutFaultExecutesNormally(t *testing.T) {
	runner := &recordingSandbox{}
	activities := &Activities{Sandbox: runner}

	if err := runCommand(t, activities, "run-plain", "frame-1/call-1"); err != nil {
		t.Fatalf("unexpected failure without fault env: %v", err)
	}
	if len(runner.commands) != 1 {
		t.Fatalf("expected one execution, got %d", len(runner.commands))
	}
}

func TestSkillSearchReportsHTTPErrorsAsToolErrors(t *testing.T) {
	// The registry lives on the kernel's own workspace API; a miss there must
	// surface as a tool error, never as a "404 page not found" payload the
	// model could mistake for usable content.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/workspace/skills" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer internal" {
			t.Errorf("authorization = %q, want internal workspace token", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"skills": []any{}})
	}))
	defer server.Close()
	activities := &Activities{HTTP: server.Client(), WorkspaceURL: server.URL, WorkspaceToken: "internal"}

	result, err := activities.RunTool(context.Background(), ToolRequest{
		Project: "demo", Name: "skill_search", Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("skill_search: %v", err)
	}
	if !strings.Contains(result.Content, "skills") {
		t.Fatalf("unexpected content: %q", result.Content)
	}

	result, err = activities.RunTool(context.Background(), ToolRequest{
		Project: "demo", Name: "skill_inspect", Arguments: map[string]any{"skill_id": "missing"},
	})
	if err != nil {
		t.Fatalf("skill_inspect: %v", err)
	}
	if !strings.Contains(result.Content, "error:") || strings.Contains(result.Content, "404 page not found") {
		t.Fatalf("expected a tool error for missing skill, got %q", result.Content)
	}
}

func TestSkillSearchMatchesAnyKeyword(t *testing.T) {
	// The ranking under test is the lexical tier; the semantic tier is pinned
	// offline so the test never depends on the Hub (a real model load here
	// would make keyword ordering environment-dependent).
	resetEmbedderState(t)
	loadEmbedder = func(string, ...rembed.Option) (*rembed.Embedder, error) {
		return nil, errors.New("embeddings disabled for this test")
	}
	// A multi-word query must match per keyword, not as one literal substring:
	// "code review quality gate" should still surface review-related skills.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"skills": []any{
			map[string]any{"id": "code-review", "name": "Code Review", "version": "1.0.0", "manifest": map[string]any{"capabilities": []string{"review"}, "tools": []string{}}},
			map[string]any{"id": "review-quality-gate", "name": "Review Quality Gate", "version": "1.0.0", "manifest": map[string]any{"capabilities": []string{"quality"}, "tools": []string{}}},
			map[string]any{"id": "deploy", "name": "Deploy", "version": "1.0.0", "manifest": map[string]any{"capabilities": []string{"deploy"}, "tools": []string{}}},
		}})
	}))
	defer server.Close()
	activities := &Activities{HTTP: server.Client(), WorkspaceURL: server.URL, WorkspaceToken: "internal"}

	type page struct {
		Skills []struct {
			ID string `json:"id"`
		} `json:"skills"`
		Count int `json:"count"`
	}
	run := func(query string) page {
		t.Helper()
		result, err := activities.RunTool(context.Background(), ToolRequest{
			Project: "demo", Name: "skill_search", Arguments: map[string]any{"query": query},
		})
		if err != nil {
			t.Fatalf("skill_search(%q): %v", query, err)
		}
		var out page
		if err := json.Unmarshal([]byte(result.Content), &out); err != nil {
			t.Fatalf("skill_search(%q): parse result: %v (content %q)", query, err, result.Content)
		}
		return out
	}

	got := run("code review quality gate")
	if got.Count != 2 {
		t.Fatalf("want 2 skills for multi-word query, got %d", got.Count)
	}
	if ids := []string{got.Skills[0].ID, got.Skills[1].ID}; ids[0] != "review-quality-gate" || ids[1] != "code-review" {
		t.Fatalf("want [review-quality-gate code-review] ordered by keyword coverage, got %v", ids)
	}

	if got := run("deploy nothing matches here"); got.Count != 1 || got.Skills[0].ID != "deploy" {
		t.Fatalf("want deploy skill on partial keyword match, got %+v", got)
	}

	if got := run("database migration"); got.Count != 0 {
		t.Fatalf("want no skills for unrelated query, got %d", got.Count)
	}
}

func TestSkillSlug(t *testing.T) {
	for input, want := range map[string]string{
		"Deploy Service":      "deploy-service",
		"  Code Review & QA ": "code-review-qa",
		"Ревью кода":          "",
		"":                    "",
	} {
		if got := skillSlug(input); got != want {
			t.Errorf("skillSlug(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRunToolFaultByOperationIDExecutesEffectThenCrashes(t *testing.T) {
	runner := &recordingSandbox{}
	activities := &Activities{Sandbox: runner}
	t.Setenv("KERNEL_FAULT_AFTER_EFFECT", "frame-1/call-1")
	t.Cleanup(resetFaultDrilledForTest)

	err := runCommand(t, activities, "run-fault-exact", "frame-1/call-1")
	if err == nil || !strings.Contains(err.Error(), "injected worker crash") {
		t.Fatalf("expected injected crash, got %v", err)
	}
	if len(runner.commands) != 1 {
		t.Fatalf("effect must land exactly once before the crash, got %d executions", len(runner.commands))
	}
	// A different operation is not affected by the exact-id drill.
	if err := runCommand(t, activities, "run-fault-exact", "frame-2/call-2"); err != nil {
		t.Fatalf("unrelated operation must not fault: %v", err)
	}
	if len(runner.commands) != 2 {
		t.Fatalf("expected two executions total, got %d", len(runner.commands))
	}
}

func TestRunToolFaultByToolNameFaultsFirstPerRun(t *testing.T) {
	runner := &recordingSandbox{}
	activities := &Activities{Sandbox: runner}
	t.Setenv("KERNEL_FAULT_AFTER_EFFECT", "run_command")
	t.Cleanup(resetFaultDrilledForTest)

	faulted := func(runID, operationID string) bool {
		err := runCommand(t, activities, runID, operationID)
		return err != nil && strings.Contains(err.Error(), "injected worker crash")
	}
	if !faulted("run-drill-a", "frame-1/call-1") {
		t.Fatal("the first matching call in a run must fault")
	}
	if faulted("run-drill-a", "frame-2/call-2") {
		t.Fatal("only the first matching call per run may fault")
	}
	if !faulted("run-drill-b", "frame-1/call-1") {
		t.Fatal("a new run re-arms the drill")
	}
	if len(runner.commands) != 3 {
		t.Fatalf("every call still executes its effect, got %d executions", len(runner.commands))
	}
}

func TestRunToolMCPFaultCommitsEffectBeforeCrash(t *testing.T) {
	root := t.TempDir()
	t.Setenv("KERNEL_MCP_TEST_ROOT", root)
	t.Setenv("KERNEL_MCP_COMMAND", "go")
	args, _ := json.Marshal([]string{"run", "../../examples/test-mcp"})
	t.Setenv("KERNEL_MCP_ARGS", string(args))
	t.Setenv("KERNEL_MCP_ALLOW", "create_issue")
	t.Setenv("KERNEL_FAULT_AFTER_EFFECT", "mcp__create_issue")
	t.Cleanup(resetFaultDrilledForTest)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client, err := mcpclient.FromEnv(ctx)
	if err != nil {
		t.Fatalf("discover stdio MCP server: %v", err)
	}
	registry := mcpclient.NewRegistry()
	registry.AdoptLegacy(client)
	activities := &Activities{MCP: registry}

	_, err = activities.RunTool(ctx, ToolRequest{
		RunID: "run-mcp-fault", OperationID: "frame-1/call-9", Name: "mcp__create_issue",
		Arguments: map[string]any{"title": "drill", "body": "effect must land"},
	})
	if err == nil || !strings.Contains(err.Error(), "injected worker crash") {
		t.Fatalf("expected injected crash, got %v", err)
	}
	issues, err := os.ReadFile(filepath.Join(root, ".test-issues.log"))
	if err != nil || !strings.Contains(string(issues), "effect must land") {
		t.Fatalf("the MCP effect must commit before the crash: %v", err)
	}
}

// The tool list PrepareRun hands the model must advertise the whole sandbox
// surface: kill_operation was once executable but unadvertised —
// BuiltinToolDefs had it while ToolDefsFor (the list PrepareRun uses) did not,
// so the model never saw it in a standard run.
func TestPrepareRunAdvertisesKillOperation(t *testing.T) {
	activities := &Activities{MCP: mcpclient.NewRegistry(), Sandbox: &streamingSandbox{root: t.TempDir()}}
	input := &RunInput{RunID: "run-tools", Project: "proj"}
	if err := activities.PrepareRun(input); err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	names := map[string]bool{}
	for _, def := range input.Tools {
		names[def.Name] = true
	}
	for _, want := range []string{"run_command", "kill_operation"} {
		if !names[want] {
			t.Fatalf("tool %q missing from the model-visible set after PrepareRun: %v", want, names)
		}
	}
	// The two builders share one sandbox surface — they must not drift.
	builtin := map[string]bool{}
	for _, def := range activities.BuiltinToolDefs() {
		builtin[def.Name] = true
	}
	if !builtin["kill_operation"] || !builtin["run_command"] {
		t.Fatalf("BuiltinToolDefs lost a sandbox tool: %v", builtin)
	}
}

// rootOnlySandbox is the runner an installation gets when the onboarding
// default image was skipped: the root is configured (workspaces, file tools,
// scratch work) but there is no installation-default image.
type rootOnlySandbox struct {
	root string
	mu   sync.Mutex
	seen []sandbox.Request
}

func (s *rootOnlySandbox) SandboxRoot() string                          { return s.root }
func (s *rootOnlySandbox) DefaultImage() string                          { return "" } // the skip-onboarding trap
func (s *rootOnlySandbox) ResolveWorkspace(path string) (string, error) { return path, nil }
func (s *rootOnlySandbox) RunScratchDir(string) string                  { return "" }
func (s *rootOnlySandbox) OperationState(string, string) (sandbox.OperationState, error) {
	return sandbox.OperationState{}, nil
}
func (s *rootOnlySandbox) KillOperation(string, string) (bool, error) { return false, nil }
func (s *rootOnlySandbox) Execute(_ context.Context, request sandbox.Request) (sandbox.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, request)
	return sandbox.Result{Output: "ok", ExitCode: 0}, nil
}

// The skip-onboarding regression: an installation without the default image
// used to hide run_command from EVERY agent — including agents whose own
// assigned sandbox profile was built. The agent starts in its own concrete
// sandbox, so capability must be decided from THAT, not from the ephemeral
// onboarding default (docs/sandbox-profiles.md §3.3).
func TestPrepareRunServesProfileAgentWithoutDefaultImage(t *testing.T) {
	runner := &rootOnlySandbox{root: t.TempDir()}
	activities := &Activities{MCP: mcpclient.NewRegistry(), Sandbox: runner}
	input := &RunInput{
		RunID: "run-profile", Project: "proj",
		Sandbox: &SandboxSpec{Profile: "qa", Image: "temporality-sandbox-node@sha256:" + strings.Repeat("b", 64)},
	}
	if err := activities.PrepareRun(input); err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	names := map[string]bool{}
	for _, def := range input.Tools {
		names[def.Name] = true
	}
	for _, want := range []string{"run_command", "kill_operation", "write_file"} {
		if !names[want] {
			t.Fatalf("tool %q missing for a run with a built profile (skip-onboarding regression): %v", want, names)
		}
	}
	// And the command actually executes — in the PROFILE image, with no
	// installation default anywhere in sight.
	result, err := activities.RunTool(context.Background(), ToolRequest{
		RunID: "run-profile", OperationID: "frame-1/call-1", Name: "run_command",
		Arguments: map[string]any{"command": []string{"node", "-v"}},
		Sandbox:   input.Sandbox,
	})
	if err != nil {
		t.Fatalf("run_command with a built profile must execute without the default image: %v", err)
	}
	if result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("unexpected exit code %v", result.ExitCode)
	}
	runner.mu.Lock()
	defer runner.mu.Unlock()
	if len(runner.seen) != 1 {
		t.Fatalf("runner saw %d commands, want 1", len(runner.seen))
	}
	if runner.seen[0].Image != input.Sandbox.Image {
		t.Fatalf("command ran in image %q, want the profile image %q", runner.seen[0].Image, input.Sandbox.Image)
	}
}

// A profile-less run on the same root-only installation keeps the old,
// honest behavior: run_command is not advertised and a forced call fails
// with the explicit not-configured error.
func TestPrepareRunHidesRunCommandWithoutProfileAndDefaultImage(t *testing.T) {
	runner := &rootOnlySandbox{root: t.TempDir()}
	activities := &Activities{MCP: mcpclient.NewRegistry(), Sandbox: runner}
	input := &RunInput{RunID: "run-plain", Project: "proj"}
	if err := activities.PrepareRun(input); err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	for _, def := range input.Tools {
		if def.Name == "run_command" {
			t.Fatal("run_command must not be advertised without a profile and without a default image")
		}
	}
	if _, err := activities.RunTool(context.Background(), ToolRequest{
		RunID: "run-plain", OperationID: "frame-1/call-1", Name: "run_command",
		Arguments: map[string]any{"command": []string{"ls"}},
	}); err == nil || !strings.Contains(err.Error(), "sandbox is not configured") {
		t.Fatalf("forced run_command must fail with the explicit error, got %v", err)
	}
	// The file tools stay available — they need the root, not an image.
	names := map[string]bool{}
	for _, def := range input.Tools {
		names[def.Name] = true
	}
	if !names["write_file"] || !names["read_file"] {
		t.Fatalf("file tools must stay available on a root-only installation: %v", names)
	}
}

// An assigned but UNBUILT profile still advertises run_command (§4.3): the
// call fails with the explicit profile-not-built error that names the fix —
// on a root-only installation too, not just when the default image exists.
func TestRunCommandUnbuiltProfileFailsExplicitlyWithoutDefaultImage(t *testing.T) {
	runner := &rootOnlySandbox{root: t.TempDir()}
	activities := &Activities{MCP: mcpclient.NewRegistry(), Sandbox: runner}
	input := &RunInput{
		RunID: "run-unbuilt", Project: "proj",
		Sandbox: &SandboxSpec{Profile: "qa"}, // assigned, never built: Image empty
	}
	if err := activities.PrepareRun(input); err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	names := map[string]bool{}
	for _, def := range input.Tools {
		names[def.Name] = true
	}
	if !names["run_command"] {
		t.Fatal("run_command must be advertised for an assigned profile — the failure names the fix")
	}
	_, err := activities.RunTool(context.Background(), ToolRequest{
		RunID: "run-unbuilt", OperationID: "frame-1/call-1", Name: "run_command",
		Arguments: map[string]any{"command": []string{"ls"}},
		Sandbox:   input.Sandbox,
	})
	if err == nil || !strings.Contains(err.Error(), "not built") {
		t.Fatalf("unbuilt profile must fail with the explicit profile-not-built error, got %v", err)
	}
}

func TestSandboxLabelsCarryRunIdentity(t *testing.T) {
	labels := sandboxLabels(ToolRequest{
		Project: "omni", RunID: "untitled-20261016", AgentID: "lead", ActorID: "ivan",
	})
	want := map[string]string{
		"temporality.project": "omni",
		"temporality.run":     "untitled-20261016",
		"temporality.agent":   "lead",
		"temporality.actor":   "ivan",
	}
	for key, value := range want {
		if labels[key] != value {
			t.Errorf("label %q = %q, want %q", key, labels[key], value)
		}
	}
	// Ad-hoc runs without an agent definition must not get empty-valued labels.
	bare := sandboxLabels(ToolRequest{RunID: "r"})
	if _, ok := bare["temporality.agent"]; ok {
		t.Errorf("empty agent must be omitted: %v", bare)
	}
}

func (r *recordingSandbox) RunScratchDir(string) string { return "" }
