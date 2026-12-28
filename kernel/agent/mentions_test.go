package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseMentions(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []MentionRef
	}{
		{
			name: "explicit kind refs",
			text: "возьми @artifact:otchet-2026 и @skill:razbor-incidentov",
			want: []MentionRef{
				{Kind: "artifact", ID: "otchet-2026", Explicit: true},
				{Kind: "skill", ID: "razbor-incidentov", Explicit: true},
			},
		},
		{
			name: "bare at-mention and plain pasted id",
			text: "сверь @otchet-2026 с sozday-pr-20261021-142015",
			want: []MentionRef{
				{ID: "otchet-2026", Explicit: true},
				{ID: "sozday-pr-20261021-142015"},
			},
		},
		{
			name: "explicit span masks the weaker patterns",
			text: "@artifact:otchet-2026 и otchet-2026",
			want: []MentionRef{
				{Kind: "artifact", ID: "otchet-2026", Explicit: true},
				{ID: "otchet-2026"},
			},
		},
		{
			name: "kind case folds, scaffold and e-mail are not refs",
			text: "оставь @Artifact:Otchet-1 как есть, @artifact: допиши, напиши user@example-com",
			want: []MentionRef{{Kind: "artifact", ID: "Otchet-1", Explicit: true}},
		},
		{
			name: "plain prose has no candidates",
			text: "просто обнови отчёт и пришли результат",
			want: nil,
		},
		{
			name: "dashes in prose stay silent candidates",
			text: "long-running задача не резолвится",
			want: []MentionRef{{ID: "long-running"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseMentions(tt.text)
			if len(got) != len(tt.want) {
				t.Fatalf("ParseMentions(%q) = %v, want %v", tt.text, got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("ParseMentions(%q)[%d] = %+v, want %+v", tt.text, i, got[i], tt.want[i])
				}
			}
		})
	}
}

// The mention registry fake serves the same metadata sources the activity
// reads: workspace lists (authed), the journal knowledge projection and the
// saga event stream that liveSagas projects.
func mentionTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/workspace/artifacts", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"artifacts": []any{
			map[string]any{"id": "otchet-2026", "title": "Отчёт по продажам", "status": "approved", "version": 3},
		}})
	})
	mux.HandleFunc("GET /v1/workspace/skills", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"skills": []any{
			map[string]any{"id": "razbor", "name": "Разбор инцидентов", "enabled": true},
		}})
	})
	mux.HandleFunc("GET /v1/workspace/teams", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"teams": []any{
			map[string]any{"id": "platforma", "name": "Платформа", "enabled": false},
		}})
	})
	mux.HandleFunc("GET /v1/workspace/agents", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"agents": []any{
			map[string]any{"id": "researcher", "name": "Ресёрчер", "enabled": true},
		}})
	})
	mux.HandleFunc("GET /v1/workspace/projects/demo/tasks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"tasks": []any{
			map[string]any{"id": "sozday-pr-1", "title": "Создай PR"},
		}})
	})
	mux.HandleFunc("GET /v1/observations/knowledge", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"knowledge": []any{
			map[string]any{"id": "kn-42", "proposition": "Релиз выходит по вторникам", "state": "live"},
		}})
	})
	mux.HandleFunc("GET /v1/observations/events", func(w http.ResponseWriter, r *http.Request) {
		events := []any{}
		if r.URL.Query().Get("type") == "saga.registered" {
			events = append(events, map[string]any{
				"type": "saga.registered", "occurred_at": "2026-11-01T10:00:00Z",
				"context": map[string]any{"project": "demo", "run": "r1", "task": "t1"},
				"data":    map[string]any{"saga_id": "migraciya", "title": "Миграция", "goal": "перенести сервис", "task_id": "t1"},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"events": events, "next_cursor": ""})
	})
	return httptest.NewServer(mux)
}

func mentionTestActivities(server *httptest.Server) *Activities {
	return &Activities{HTTP: server.Client(), WorkspaceURL: server.URL, TemporalityURL: server.URL, WorkspaceToken: "internal"}
}

func TestResolveMentionsRendersReferencedEntities(t *testing.T) {
	server := mentionTestServer(t)
	defer server.Close()
	activities := mentionTestActivities(server)

	block, err := activities.ResolveMentions(context.Background(), MentionRequest{
		Project: "demo",
		Prompt:  "Обнови @artifact:otchet-2026 по @skill:razbor, сверь kn-42 и @saga:migraciya; про @artifact:net-takogo спроси пользователя.",
	})
	if err != nil {
		t.Fatalf("ResolveMentions: %v", err)
	}
	for _, want := range []string{
		`artifact "Отчёт по продажам" (id: otchet-2026) — status: approved, version: 3`,
		`skill "Разбор инцидентов" (id: razbor)`,
		`knowledge "Релиз выходит по вторникам" (id: kn-42) — state: live`,
		`saga "Миграция" (id: migraciya) — goal: перенести сервис`,
		"artifact_read",
		"No workspace entity matches @artifact:net-takogo",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("block missing %q:\n%s", want, block)
		}
	}
	// The block is identity only — bodies stay behind the agent's chunked tools.
	if strings.Contains(block, "перенести сервис, а потом") {
		t.Errorf("block leaked body text:\n%s", block)
	}
}

func TestResolveMentionsDedupesAndResolvesBareIDs(t *testing.T) {
	server := mentionTestServer(t)
	defer server.Close()
	activities := mentionTestActivities(server)

	block, err := activities.ResolveMentions(context.Background(), MentionRequest{
		Project: "demo",
		Prompt:  "@artifact:otchet-2026 / otchet-2026 / @otchet-2026 — один и тот же артефакт",
	})
	if err != nil {
		t.Fatalf("ResolveMentions: %v", err)
	}
	if got := strings.Count(block, "id: otchet-2026"); got != 1 {
		t.Fatalf("want one resolved entry, got %d:\n%s", got, block)
	}
	// Bare ids resolve silently — only `@…` forms earn a "not found" note.
	if strings.Contains(block, "No workspace entity matches") {
		t.Fatalf("plain id was reported unresolved:\n%s", block)
	}
}

func TestResolveMentionsSkipsPlainProse(t *testing.T) {
	server := mentionTestServer(t)
	defer server.Close()
	activities := mentionTestActivities(server)

	block, err := activities.ResolveMentions(context.Background(), MentionRequest{
		Project: "demo",
		Prompt:  "просто обнови отчёт и пришли результат",
	})
	if err != nil {
		t.Fatalf("ResolveMentions: %v", err)
	}
	if block != "" {
		t.Fatalf("want empty block for prose, got:\n%s", block)
	}
}

func TestResolveMentionsMentionsOnlyEntitiesThatExist(t *testing.T) {
	server := mentionTestServer(t)
	defer server.Close()
	activities := mentionTestActivities(server)

	block, err := activities.ResolveMentions(context.Background(), MentionRequest{
		Project: "demo",
		Prompt:  "long-running работа с @team:platforma",
	})
	if err != nil {
		t.Fatalf("ResolveMentions: %v", err)
	}
	if !strings.Contains(block, `team "Платформа" (id: platforma) — disabled`) {
		t.Fatalf("team detail missing:\n%s", block)
	}
	// The prose dash-token matched nothing and must not be called out.
	if strings.Contains(block, "long-running") {
		t.Fatalf("prose token reported as a reference:\n%s", block)
	}
}

// The `@env:` mention: the user names WHERE the task should run — their own
// machine, the server sandbox, or a named external target. It is parsed like
// the folder mention and rendered as its own prompt block.
func TestParseEnvMentions(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []string
	}{
		{name: "sandbox", text: "прогони тесты @env:sandbox", want: []string{"sandbox"}},
		{name: "local", text: "@env:local проверь сборку", want: []string{"local"}},
		{name: "named target", text: "задеплой @env:stand-2", want: []string{"stand-2"}},
		{name: "deduplicated", text: "@env:stand-2 и ещё @env:stand-2", want: []string{"stand-2"}},
		{name: "case kept as written", text: "@env:Stand-2", want: []string{"Stand-2"}},
		{name: "none", text: "обычная просьба без среды", want: nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := EnvMentionsFromText(test.text)
			if len(got) != len(test.want) {
				t.Fatalf("EnvMentionsFromText(%q) = %v, want %v", test.text, got, test.want)
			}
			for i := range got {
				if got[i] != test.want[i] {
					t.Fatalf("EnvMentionsFromText(%q) = %v, want %v", test.text, got, test.want)
				}
			}
		})
	}
}

// `@env:` is a surface, not a registry entity: it must not reach the entity
// lookup and must not be reported as an unresolved workspace id.
func TestEnvMentionIsNotAWorkspaceEntity(t *testing.T) {
	refs := ParseMentions("выполни @env:sandbox и @task:razbor")
	for _, ref := range refs {
		if ref.Kind == "env" && ref.ID != "sandbox" {
			t.Fatalf("unexpected env ref: %+v", ref)
		}
		if ref.Kind == "" && ref.ID == "sandbox" {
			t.Fatalf("env word leaked into the plain-id pass: %+v", ref)
		}
	}
	// A bare `@env` scaffold names nothing and must not become an entity.
	for _, ref := range ParseMentions("@env сделай это") {
		if ref.ID == "env" {
			t.Fatalf("bare @env scaffold must be masked, got %+v", ref)
		}
	}
}

func TestRenderExecutionSurfaceBlock(t *testing.T) {
	// The server sandbox: run_command, never local_shell.
	block := RenderExecutionSurfaceBlock("прогони @env:sandbox", true)
	if !strings.Contains(block, "run_command") || !strings.Contains(block, "local_shell") {
		t.Fatalf("sandbox block must name both surfaces: %q", block)
	}
	// The user's own machine: local_shell.
	block = RenderExecutionSurfaceBlock("проверь @env:local", true)
	if !strings.Contains(block, "local_shell") {
		t.Fatalf("local block must steer local_shell: %q", block)
	}
	// Without local execution the agent must say so instead of silently
	// running somewhere else.
	block = RenderExecutionSurfaceBlock("проверь @env:local", false)
	if !strings.Contains(block, "no local execution") {
		t.Fatalf("local block without local execution must refuse: %q", block)
	}
	// A named external target: resolve it in the registry and ask for a mandate.
	block = RenderExecutionSurfaceBlock("задеплой @env:stand-2", true)
	if !strings.Contains(block, "execution.targets.list") ||
		!strings.Contains(block, "execution.exec") ||
		!strings.Contains(block, "execution.mandate.request") ||
		!strings.Contains(block, "stand-2") {
		t.Fatalf("target block must steer the external tools: %q", block)
	}
	// The directive never widens reach: the kernel's access checks are named.
	if !strings.Contains(block, "access checks") {
		t.Fatalf("block must keep the mandate boundary explicit: %q", block)
	}
	// No mention, but local execution is available: the user's own machine is
	// the default, and that is stated rather than left to the model's choice.
	got := RenderExecutionSurfaceBlock("обычная задача", true)
	if !strings.Contains(got, "local_shell") || !strings.Contains(got, "default") {
		t.Fatalf("no mention with local execution must state the default: %q", got)
	}
	// No mention and no local execution: nothing to say.
	if got := RenderExecutionSurfaceBlock("обычная задача", false); got != "" {
		t.Fatalf("no mention without local execution must render nothing, got %q", got)
	}
}

// The surface named by the user must survive a paraphrased brief, like the
// folder does.
func TestAppendEnvMentions(t *testing.T) {
	got := AppendEnvMentions("Прогони тесты", "прогони тесты @env:sandbox")
	if !strings.Contains(got, "@env:sandbox") {
		t.Fatalf("surface mention must reach the prompt: %q", got)
	}
	// Already present — not repeated.
	again := AppendEnvMentions("Прогони тесты @env:sandbox", "прогони тесты @env:sandbox")
	if strings.Count(again, "@env:sandbox") != 1 {
		t.Fatalf("surface mention must not be duplicated: %q", again)
	}
	// Nothing named — prompt unchanged.
	if plain := AppendEnvMentions("Прогони тесты", "прогони тесты"); plain != "Прогони тесты" {
		t.Fatalf("prompt without mentions must stay unchanged: %q", plain)
	}
}
