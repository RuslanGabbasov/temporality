package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/temporality-project/temporality/kernel/llm"
)

// runReviewModel answers every completion with the given content and records
// the user prompt it was asked.
func runReviewModel(t *testing.T, content string) (*llm.Client, *string) {
	t.Helper()
	prompt := ""
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		for _, m := range payload.Messages {
			if m.Role == "user" {
				prompt = m.Content
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": content}}},
		})
	}))
	t.Cleanup(model.Close)
	return llm.New(llm.Config{BaseURL: model.URL, Model: "m"}), &prompt
}

func TestRunReviewPromptCarriesContext(t *testing.T) {
	model, prompt := runReviewModel(t, `{"summary":"ok","agent":{},"skills":[],"findings":[]}`)
	_, err := RunReviewCase(context.Background(), model, RunReviewInput{
		RunID: "run-1", Task: "fix the failing test", Outcome: "failed: turn limit",
		Trace: "1. tool.started read_file", AgentName: "coder", AgentDesc: "writes code",
		Constraints: []string{"never force-push"}, Completion: []string{"tests green"},
		BoundSkills: []RunReviewSkillRef{{ID: "tdd", Name: "TDD", Description: "red-green"}},
		Tools:       "read_file, run_command", FinalAnswer: "I could not finish", Focus: "lost context after step 3",
	})
	if err != nil {
		t.Fatalf("RunReviewCase: %v", err)
	}
	for _, want := range []string{"run-1", "fix the failing test", "failed: turn limit", "tool.started read_file", "never force-push",
		"tests green", "tdd — TDD", "read_file, run_command", "I could not finish", "lost context after step 3", "coder", "writes code"} {
		if !strings.Contains(*prompt, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
}

func TestRunReviewValidation(t *testing.T) {
	// A skill change for a skill the agent was NOT bound to is dropped; a
	// finding with an unknown severity normalizes to medium; an agent change
	// without replacement lists is treated as «no definition change».
	content := `{"summary":"s","agent":{"change":"add a constraint","constraints":[],"completion":[]},
	 "skills":[{"skill_id":"ghost","markdown":"# nope"},{"skill_id":"tdd","observed_problem":"p","proposed_change":"c","expected_effect":"e","markdown":"# TDD v2"}],
	 "findings":[{"title":"a","what":"w","where":"1","likely_cause":"l","severity":"critical","fix":"f"},{"title":"","what":"untitled"},{"title":"b","severity":"HIGH"}]}`
	model, _ := runReviewModel(t, content)
	verdict, err := RunReviewCase(context.Background(), model, RunReviewInput{
		RunID: "r", Task: "t", Outcome: "completed", Trace: "x",
		BoundSkills: []RunReviewSkillRef{{ID: "tdd", Name: "TDD"}},
	})
	if err != nil {
		t.Fatalf("RunReviewCase: %v", err)
	}
	if verdict.Agent.Change != "" {
		t.Errorf("agent change without lists must be dropped, got %q", verdict.Agent.Change)
	}
	if len(verdict.Skills) != 1 || verdict.Skills[0].SkillID != "tdd" {
		t.Fatalf("expected only the bound skill change, got %+v", verdict.Skills)
	}
	if len(verdict.Findings) != 2 {
		t.Fatalf("untitled finding must be dropped, got %d", len(verdict.Findings))
	}
	if verdict.Findings[0].Severity != "medium" || verdict.Findings[1].Severity != "high" {
		t.Errorf("severities not normalized: %+v", verdict.Findings)
	}
}

func TestRunReviewCleanRun(t *testing.T) {
	// A clean run is a valid answer: empty agent/skills, no findings — only
	// the summary. It must not be reported as an error.
	model, _ := runReviewModel(t, `{"summary":"Всё прошло штатно.","agent":{},"skills":[],"findings":[]}`)
	verdict, err := RunReviewCase(context.Background(), model, RunReviewInput{RunID: "r", Task: "t", Outcome: "completed", Trace: "x"})
	if err != nil {
		t.Fatalf("clean run must parse: %v", err)
	}
	if verdict.Summary == "" || len(verdict.Findings) != 0 || len(verdict.Skills) != 0 || verdict.Agent.Change != "" {
		t.Fatalf("unexpected verdict: %+v", verdict)
	}
}

func TestRunReviewEmptyAnswerFails(t *testing.T) {
	model, _ := runReviewModel(t, `{"summary":"","agent":{},"skills":[],"findings":[]}`)
	if _, err := RunReviewCase(context.Background(), model, RunReviewInput{RunID: "r", Task: "t", Outcome: "completed", Trace: "x"}); err == nil {
		t.Fatal("an entirely empty review must fail loudly")
	}
}

func TestRunReviewProseAnswerFails(t *testing.T) {
	model, _ := runReviewModel(t, "Мне кажется, агент справился хорошо.")
	if _, err := RunReviewCase(context.Background(), model, RunReviewInput{RunID: "r", Task: "t", Outcome: "completed", Trace: "x"}); err == nil {
		t.Fatal("prose-only reply must fail")
	}
}
