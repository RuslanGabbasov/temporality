package agent

import (
	"strings"
	"testing"

	"github.com/temporality-project/temporality/workspace"
)

func boolPtr(v bool) *bool { return &v }

func TestCompileAgentPromptFullDefinition(t *testing.T) {
	prompt := CompileAgentPrompt(AgentPromptInput{
		Name:        "Coder",
		Description: "Implements code changes, fixes bugs and verifies the result.",
		Definition: workspace.AgentDefinition{
			Constraints: []string{"Never touch infrastructure configuration.", "Never delete files."},
			Completion:  []string{"Run the relevant tests.", "Make sure the build passes."},
		},
	})

	want := `You are Coder. Responsibility: Implements code changes, fixes bugs and verifies the result.

Do not claim a result is achieved unless it is confirmed by available evidence. Distinguish what is done and verified, done but unverified, assumed, and impossible to verify; state which one applies when you report outcomes. Use provided prior knowledge when it is relevant, but prefer current evidence when the two conflict. When the task touches a subject the project knowledge base may already cover — or a priming cue carries a knowledge_id — research it proactively: knowledge_explore searches and orients the base, knowledge_lookup expands one item to its grounds and history.
Never: Never touch infrastructure configuration.
Never: Never delete files.
Before declaring the work done, verify:
- Run the relevant tests.
- Make sure the build passes.

Environment: use the available tools to inspect and modify the workspace when needed. Choose your own trajectory; converge to a final answer before the turn budget runs out. When your work produces or changes files, write them to the workspace as soon as they are ready, file by file, before you compose the final answer: the last turn of a run has no tools, so work that exists only in your reply is lost. Every command sandbox has a writable /scratch directory (HOME and TMPDIR point there) whose files survive between the commands of one run and are wiped after the run — use it for multi-step file preparation, build scratch and package caches, and never write caches into the workspace, which may be read-only for your role. Successful verification and build command outcomes are recorded as knowledge automatically; do not restate them with remember. Call remember only when you are highly confident in a durable conclusion that goes beyond the recorded execution results, and include evidence refs. ` + PresentationPromptSection + " " + StorageLinksPromptSection
	if prompt != want {
		t.Fatalf("compiled prompt mismatch:\n%q\nwant:\n%q", prompt, want)
	}
}

func TestCompileAgentPromptTeachesWriteBeforeFinale(t *testing.T) {
	// Forced finale (workflow.go: последний ход без инструментов) возвращал код
	// текстом вместо файла на диске — ран bgtask-61504248, 9 ходов, 0 файлов.
	// Правило обязано жить в обоих путях системного промпта.
	const rule = "the last turn of a run has no tools, so work that exists only in your reply is lost"
	for name, prompt := range map[string]string{
		"role base": systemPromptForRole(""),
		"compiled":  CompileAgentPrompt(AgentPromptInput{Name: "Coder", Description: "Writes code."}),
	} {
		if !strings.Contains(prompt, rule) {
			t.Fatalf("%s: system prompt lost the write-before-finale rule", name)
		}
	}
}

func TestCompileAgentPromptTeachesStorageLinks(t *testing.T) {
	prompt := CompileAgentPrompt(AgentPromptInput{Name: "Coder", Description: "Writes code."})
	// Схема ссылок на файлы песочницы (docs/sandbox-storage.md §7.5): формат
	// без проекта (клиент подставит текущий), запрет ссылок на /scratch.
	for _, want := range []string{
		"[title](storage://workspace/relative/path)",
		"storage://project-id/workspace/path",
		"never link /scratch files",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestCompileAgentPromptRestrictedCapabilities(t *testing.T) {
	prompt := CompileAgentPrompt(AgentPromptInput{
		Name:        "Reviewer",
		Description: "Finds defects and assesses evidence sufficiency.",
		Definition: workspace.AgentDefinition{
			Capabilities: workspace.AgentCapabilities{
				ModifyFiles: boolPtr(false),
				RunCommands: boolPtr(false),
				Network:     boolPtr(false),
			},
		},
	})

	for _, want := range []string{
		"This run is read-only: analyze and report, do not attempt to change anything",
		"Command execution is not available to you",
		"Network access is disabled",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "/scratch") {
		t.Errorf("read-only prompt should not mention command sandbox caches:\n%s", prompt)
	}
}

func TestCompileAgentPromptOmitsToolAndSkillDetails(t *testing.T) {
	prompt := CompileAgentPrompt(AgentPromptInput{
		Name:        "Coder",
		Description: "Writes code.",
		Definition:  workspace.AgentDefinition{Completion: []string{"Run tests."}},
	})
	// Generator rules (§8–§10): the prompt must not describe tool mechanics,
	// skill procedures, mandate memory usage or prescribe steps. Generic
	// guidance like "use the available tools" is explicitly allowed by §8.
	for _, banned := range []string{
		"use the tool", "with the parameter", "call the function", // tool mechanics (§8)
		"skill", "always use", "memory", // skills/memory mandates (§9, §10)
		"first", "then", "after that", "step 1", // step-by-step instructions (§7)
	} {
		if banned != "" && strings.Contains(strings.ToLower(prompt), strings.ToLower(banned)) {
			t.Errorf("prompt should not contain %q (tool/skill mechanics, step-by-step, forced memory):\n%s", banned, prompt)
		}
	}
}

func TestEffectiveSystemPromptFallbacks(t *testing.T) {
	// Empty definition with no manual prompt: the workflow falls back to the
	// role prompt (empty result signals that).
	legacy := EffectiveSystemPrompt(AgentPromptInput{Name: "old"}, "reviewer", "")
	if legacy != "" {
		t.Fatalf("empty definition without manual prompt should defer to role prompt, got:\n%s", legacy)
	}
	// Legacy agent (empty definition) with a stored manual prompt keeps it.
	manual := "Manual legacy prompt."
	if got := EffectiveSystemPrompt(AgentPromptInput{Name: "old"}, "reviewer", manual); got != manual {
		t.Fatalf("legacy manual prompt should be kept, got %q", got)
	}
	override := "Custom override prompt."
	got := EffectiveSystemPrompt(AgentPromptInput{
		Name:        "x",
		Description: "d",
		Definition:  workspace.AgentDefinition{PromptOverride: override},
	}, "", "ignored manual")
	if got != override {
		t.Fatalf("override should win, got %q", got)
	}
}
