package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Intake tool tests: identity flows from the activity (ActorID, RunID), never
// from model arguments; API failures surface as tool errors, not payloads.

func TestIntakeSearchProjectsSendsSenderFromActor(t *testing.T) {
	var gotSender, gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/intake/projects" {
			http.NotFound(w, r)
			return
		}
		gotSender = r.URL.Query().Get("sender")
		gotQuery = r.URL.Query().Get("query")
		_ = json.NewEncoder(w).Encode(map[string]any{"projects": []any{
			map[string]any{"id": "graphmap", "name": "GraphMap"},
		}})
	}))
	defer server.Close()
	activities := &Activities{HTTP: server.Client(), WorkspaceURL: server.URL, WorkspaceToken: "internal"}

	result, err := activities.RunTool(context.Background(), ToolRequest{
		RunID: "intake-m1", Project: "intake", ActorID: "u1", Name: "search_projects",
		Arguments: map[string]any{"query": "граф"},
	})
	if err != nil {
		t.Fatalf("search_projects: %v", err)
	}
	if gotSender != "u1" {
		t.Fatalf("sender = %q, want the run actor u1", gotSender)
	}
	if gotQuery != "граф" {
		t.Fatalf("query = %q", gotQuery)
	}
	if !strings.Contains(result.Content, "graphmap") {
		t.Fatalf("unexpected content: %q", result.Content)
	}

	// No actor (a non-intake run borrowing the tool): the model gets an error,
	// not a sender-less listing.
	result, err = activities.RunTool(context.Background(), ToolRequest{
		RunID: "r", Project: "p", Name: "search_projects", Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("search_projects without actor: %v", err)
	}
	if !strings.Contains(result.Content, "error:") {
		t.Fatalf("expected error without actor, got %q", result.Content)
	}
}

func TestIntakeDecideValidatesClassificationLocally(t *testing.T) {
	activities := &Activities{HTTP: http.DefaultClient, WorkspaceURL: "http://unused"}
	result, err := activities.RunTool(context.Background(), ToolRequest{
		RunID: "intake-m1", Project: IntakeProjectID, Name: "intake_decide",
		Arguments: map[string]any{"classification": "urgent"},
	})
	if err != nil {
		t.Fatalf("intake_decide: %v", err)
	}
	if !strings.Contains(result.Content, "error:") {
		t.Fatalf("expected local validation error, got %q", result.Content)
	}
}

func TestIntakeStartTaskPostsPayloadAndReportsAPIErrors(t *testing.T) {
	var posted map[string]any
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if strings.HasSuffix(r.URL.Path, "/start-task") {
			if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
				t.Errorf("decode body: %v", err)
			}
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"task_id": "inbound-matrix-m1", "run_id": "inbound-matrix-m1-20260101-000000"})
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	activities := &Activities{HTTP: server.Client(), WorkspaceURL: server.URL, WorkspaceToken: "internal"}

	result, err := activities.RunTool(context.Background(), ToolRequest{
		RunID: "intake-m1", Project: "intake", ActorID: "u1", Name: "start_task",
		Arguments: map[string]any{
			"project_id": "graphmap", "title": "Смета", "prompt": "Подготовь смету...", "agent_id": "coder",
		},
	})
	if err != nil {
		t.Fatalf("start_task: %v", err)
	}
	if want := "/v1/intake/runs/intake-m1/start-task"; gotPath != want {
		t.Fatalf("path = %q, want %q", gotPath, want)
	}
	if posted["project_id"] != "graphmap" || posted["title"] != "Смета" || posted["agent_id"] != "coder" {
		t.Fatalf("payload: %+v", posted)
	}
	if !strings.Contains(result.Content, "inbound-matrix-m1") {
		t.Fatalf("unexpected content: %q", result.Content)
	}

	// Для продолжения достаточно прошлого запуска и текста дополнения.
	result, err = activities.RunTool(context.Background(), ToolRequest{
		RunID: "intake-m1", Project: IntakeProjectID, Name: "start_task",
		Arguments: map[string]any{"amend_run_id": " prior-run ", "prompt": "Добавь раздел о рисках"},
	})
	if err != nil || !strings.Contains(result.Content, "inbound-matrix-m1") {
		t.Fatalf("start_task amendment = %q, %v", result.Content, err)
	}
	if posted["amend_run_id"] != "prior-run" || posted["prompt"] != "Добавь раздел о рисках" {
		t.Fatalf("amendment payload: %+v", posted)
	}

	// A 403 from the API (sender lacks rights) must reach the model as an
	// error: it changes the dialog (ask the user for another project).
	errorServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"effective role reader is not enough"}`, http.StatusForbidden)
	}))
	defer errorServer.Close()
	activities.WorkspaceURL = errorServer.URL
	activities.HTTP = errorServer.Client()
	result, err = activities.RunTool(context.Background(), ToolRequest{
		RunID: "intake-m1", Project: IntakeProjectID, Name: "start_task",
		Arguments: map[string]any{"project_id": "graphmap", "title": "t", "prompt": "p"},
	})
	if err != nil {
		t.Fatalf("start_task error case: %v", err)
	}
	if !strings.Contains(result.Content, "error:") || !strings.Contains(result.Content, "403") {
		t.Fatalf("expected API error surfaced, got %q", result.Content)
	}
}

func TestIntakeRunStatusSendsSenderAndCapsLimit(t *testing.T) {
	var gotSender, gotLimit, gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotSender = r.URL.Query().Get("sender")
		gotLimit = r.URL.Query().Get("limit")
		_ = json.NewEncoder(w).Encode(map[string]any{"runs": []any{
			map[string]any{"run_id": "inbound-1-20260101", "run_status": "completed", "answer": "готово"},
		}})
	}))
	defer server.Close()
	activities := &Activities{HTTP: server.Client(), WorkspaceURL: server.URL, WorkspaceToken: "internal"}

	result, err := activities.RunTool(context.Background(), ToolRequest{
		RunID: "intake-m1", Project: "intake", ActorID: "u1", Name: "run_status",
		Arguments: map[string]any{"limit": float64(5)},
	})
	if err != nil {
		t.Fatalf("run_status: %v", err)
	}
	if gotPath != "/v1/intake/runs" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotSender != "u1" || gotLimit != "5" {
		t.Fatalf("sender=%q limit=%q", gotSender, gotLimit)
	}
	if !strings.Contains(result.Content, "inbound-1-20260101") {
		t.Fatalf("unexpected content: %q", result.Content)
	}

	// No actor → error, never a sender-less listing of someone else's runs.
	result, err = activities.RunTool(context.Background(), ToolRequest{
		RunID: "r", Project: IntakeProjectID, Name: "run_status", Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("run_status without actor: %v", err)
	}
	if !strings.Contains(result.Content, "error:") {
		t.Fatalf("expected error without actor, got %q", result.Content)
	}
}

func TestIntakeCancelRunPostsRunIDAndSurfacesOwnershipError(t *testing.T) {
	var posted map[string]any
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if strings.HasSuffix(r.URL.Path, "/cancel") {
			_ = json.NewDecoder(r.Body).Decode(&posted)
			_ = json.NewEncoder(w).Encode(map[string]any{"run_id": "inbound-1-20260101", "status": "cancel_requested"})
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	activities := &Activities{HTTP: server.Client(), WorkspaceURL: server.URL, WorkspaceToken: "internal"}

	result, err := activities.RunTool(context.Background(), ToolRequest{
		RunID: "intake-m1", Project: "intake", ActorID: "u1", Name: "cancel_run",
		Arguments: map[string]any{"run_id": "inbound-1-20260101"},
	})
	if err != nil {
		t.Fatalf("cancel_run: %v", err)
	}
	if want := "/v1/intake/runs/intake-m1/cancel"; gotPath != want {
		t.Fatalf("path = %q, want %q", gotPath, want)
	}
	if posted["run_id"] != "inbound-1-20260101" {
		t.Fatalf("payload: %+v", posted)
	}
	if !strings.Contains(result.Content, "cancel_requested") {
		t.Fatalf("unexpected content: %q", result.Content)
	}

	// A 403 ownership rejection must reach the model — it changes the reply.
	errorServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"run was not started from this sender's messages"}`, http.StatusForbidden)
	}))
	defer errorServer.Close()
	activities.WorkspaceURL = errorServer.URL
	activities.HTTP = errorServer.Client()
	result, err = activities.RunTool(context.Background(), ToolRequest{
		RunID: "intake-m1", Project: IntakeProjectID, Name: "cancel_run",
		Arguments: map[string]any{"run_id": "someone-elses-run"},
	})
	if err != nil {
		t.Fatalf("cancel_run error case: %v", err)
	}
	if !strings.Contains(result.Content, "error:") || !strings.Contains(result.Content, "403") {
		t.Fatalf("expected API error surfaced, got %q", result.Content)
	}

	// Missing run_id fails locally before any HTTP call.
	result, err = activities.RunTool(context.Background(), ToolRequest{
		RunID: "intake-m1", Project: IntakeProjectID, Name: "cancel_run", Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("cancel_run missing arg: %v", err)
	}
	if !strings.Contains(result.Content, "error:") {
		t.Fatalf("expected local validation error, got %q", result.Content)
	}
}

// The intake dialog tools resolve the inbound message by the CURRENT run id,
// so outside the intake project they are guaranteed 404s: the catalog must
// not advertise them there (the amendment-run incident), and the activity
// refuses them as defense in depth.
func TestAdvertisedToolsCutIntakeDialogToolsOutsideIntake(t *testing.T) {
	outside := advertisedTools(&RunInput{RunID: "r", Project: "omni"})
	for _, tool := range outside {
		if intakeDialogTools[tool.Name] {
			t.Errorf("tool %q must not be advertised outside the intake project", tool.Name)
		}
	}
	inside := advertisedTools(&RunInput{RunID: "r", Project: IntakeProjectID})
	found := map[string]bool{}
	for _, tool := range inside {
		found[tool.Name] = true
	}
	for _, name := range []string{"intake_decide", "start_task", "run_status"} {
		if !found[name] {
			t.Errorf("intake run must still see %q; advertised = %v", name, names(found))
		}
	}
}

func TestAdvertisedToolsCutIntakeDialogToolsEvenWhenAllowlisted(t *testing.T) {
	input := &RunInput{
		RunID: "r", Project: "omni",
		ToolAllowlist: []string{"intake_decide", "read_file", "run_command"},
	}
	for _, tool := range advertisedTools(input) {
		if intakeDialogTools[tool.Name] {
			t.Errorf("allowlisted %q must still be cut outside the intake project", tool.Name)
		}
	}
}

func names(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	return out
}

func TestRunToolRefusesIntakeDialogToolsOutsideIntake(t *testing.T) {
	activities := &Activities{}
	result, err := activities.RunTool(context.Background(), ToolRequest{
		RunID: "r", Project: "omni", Name: "intake_decide",
		Arguments: map[string]any{"classification": "task"},
	})
	if err != nil {
		t.Fatalf("expected a tool-result refusal, got activity error: %v", err)
	}
	if !strings.Contains(result.Content, "intake project") {
		t.Fatalf("refusal = %q", result.Content)
	}
}

// Run history is NOT intake-dialog-only: run_search and trace_read read the
// org-scoped run history through the run's own initiator and work in EVERY
// run — the review-run trace lookup was their whole point. The intake-only
// guard once lumped them with run_status/cancel_run (which really do resolve
// the inbound message by the CURRENT run id) and refused them everywhere
// else with «only works in the intake project's dialog».
func TestRunHistoryToolsWorkOutsideIntake(t *testing.T) {
	var gotActor string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/agent/run-search" {
			http.NotFound(w, r)
			return
		}
		gotActor = r.URL.Query().Get("actor")
		_ = json.NewEncoder(w).Encode(map[string]any{"runs": []any{}, "count": 0, "visible_actors": 1})
	}))
	defer server.Close()
	activities := &Activities{HTTP: server.Client(), WorkspaceURL: server.URL, WorkspaceToken: "internal"}

	result, err := activities.RunTool(context.Background(), ToolRequest{
		RunID: "review-1", Project: "omni", ActorID: "u1", Name: "run_search",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("run_search: %v", err)
	}
	if strings.Contains(result.Content, "only works in the intake") {
		t.Fatalf("run_search must work outside intake, got %q", result.Content)
	}
	if gotActor != "u1" {
		t.Fatalf("actor = %q, want the run initiator u1", gotActor)
	}

	// run_status stays intake-bound — outside intake there is no inbound
	// message whose sender history it could list.
	result, err = activities.RunTool(context.Background(), ToolRequest{
		RunID: "review-1", Project: "omni", ActorID: "u1", Name: "run_status",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("run_status: %v", err)
	}
	if !strings.Contains(result.Content, "only works in the intake") {
		t.Fatalf("run_status must stay intake-only, got %q", result.Content)
	}
}

// And the catalog agrees: a non-intake run sees the history tools and never
// the inbound-message pair.
func TestAdvertisedToolsIncludeRunHistoryOutsideIntake(t *testing.T) {
	names := map[string]bool{}
	for _, tool := range advertisedTools(&RunInput{RunID: "r", Project: "omni"}) {
		names[tool.Name] = true
	}
	if !names["run_search"] || !names["trace_read"] {
		t.Fatal("run_search/trace_read must be advertised outside intake")
	}
	if names["run_status"] || names["cancel_run"] {
		t.Fatal("inbound-message tools must stay cut outside intake")
	}
}
