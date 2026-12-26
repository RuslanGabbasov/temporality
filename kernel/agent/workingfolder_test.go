package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The `@folder:` mention (docs/chat-mentions.md): parse, normalize, apply.

func TestParseMentionsFolder(t *testing.T) {
	refs := ParseMentions("работай в @folder:src/backend и поправь тесты")
	if len(refs) != 1 {
		t.Fatalf("expected one ref, got %+v", refs)
	}
	if refs[0].Kind != "folder" || refs[0].ID != "src/backend" || !refs[0].Explicit {
		t.Fatalf("folder ref parsed wrong: %+v", refs[0])
	}
}

func TestParseMentionsFolderMasksBareAt(t *testing.T) {
	// `@folder:src/backend` must NOT also produce a bare `@folder` ref.
	refs := ParseMentions("@folder:src/backend")
	if len(refs) != 1 || refs[0].Kind != "folder" {
		t.Fatalf("folder mention must mask its own bare form, got %+v", refs)
	}
	// A bare `@folder` with no path is a dropped scaffold, not a broken mention.
	if refs := ParseMentions("про @folder и всё"); len(refs) != 0 {
		t.Fatalf("bare @folder must not resolve, got %+v", refs)
	}
	// A trailing sentence mark is prose, not part of the path.
	if got := WorkingFolderFromPrompt("работай в @folder:src/backend."); got != "src/backend" {
		t.Fatalf("trailing dot must be trimmed, got %q", got)
	}
}

func TestWorkingFolderFromPromptTakesFirst(t *testing.T) {
	prompt := "@folder:a/b потом @folder:c/d"
	if got := WorkingFolderFromPrompt(prompt); got != "a/b" {
		t.Fatalf("first folder wins, got %q", got)
	}
	if got := WorkingFolderFromPrompt("без папки"); got != "" {
		t.Fatalf("no mention must yield empty, got %q", got)
	}
}

// workspaceWorkingFolder keeps only safe workspace-relative paths: absolute
// and home paths address the user's machine (prompt directive), traversal
// normalizes to empty (the run keeps the workspace root).
func TestWorkspaceWorkingFolderNormalization(t *testing.T) {
	cases := map[string]string{
		"src/backend":            "src/backend",
		"/workspace/src/backend": "src/backend",
		"/workspace/":            "",
		"":                       "",
		"/Users/me/proj":         "", // absolute — local machine, not workspace
		"~/Projects/foo":         "", // home — local machine
		"../escape":              "", // traversal — refused
		"a/../../b":              "", // traversal — refused
		"/workspace/../etc":      "", // traversal — refused
		".":                      "",
	}
	for input, want := range cases {
		if got := workspaceWorkingFolder(input); got != want {
			t.Errorf("workspaceWorkingFolder(%q) = %q, want %q", input, got, want)
		}
	}
}

// The prompt block: workspace paths and absolute paths get different
// directives — one is applied to the run, the other names local execution.
// `/workspace/src` is a workspace path even though it starts with a slash.
func TestRenderWorkingFolderBlock(t *testing.T) {
	workspace := renderWorkingFolderBlock([]string{"src/backend"}, false)
	if !strings.Contains(workspace, "/workspace/src/backend") {
		t.Fatalf("workspace folder must name the /workspace path, got %q", workspace)
	}
	if !strings.Contains(workspace, "run_command starts there") {
		t.Fatalf("workspace folder must state it is applied, got %q", workspace)
	}
	if strings.Contains(workspace, "local_shell") {
		t.Fatalf("a workspace run must not be steered to local_shell, got %q", workspace)
	}
	// The explicit /workspace form is the SAME workspace folder, never a
	// folder on the user's machine (the bug this pins).
	explicit := renderWorkingFolderBlock([]string{"/workspace/src/backend"}, false)
	if !strings.Contains(explicit, "/workspace/src/backend") || strings.Contains(explicit, "on their machine") {
		t.Fatalf("/workspace/... must render as a workspace folder, got %q", explicit)
	}
	local := renderWorkingFolderBlock([]string{"~/Projects/foo"}, false)
	if !strings.Contains(local, "local_shell") {
		t.Fatalf("absolute folder must direct local execution, got %q", local)
	}
	if strings.Contains(local, "run_command starts there") {
		t.Fatalf("absolute folder must NOT claim it is applied to the workspace, got %q", local)
	}
	// A run that may execute locally (the desktop chat) is steered to the
	// same folder on the user's machine even for a workspace-relative path.
	desktop := renderWorkingFolderBlock([]string{"src/backend"}, true)
	if !strings.Contains(desktop, "local_shell") {
		t.Fatalf("external execution must steer local_shell to the same folder, got %q", desktop)
	}
	// A refused path says so instead of naming a folder that was never applied.
	refused := renderWorkingFolderBlock([]string{"../escape"}, false)
	if !strings.Contains(refused, "not a usable folder") {
		t.Fatalf("refused folder must be reported, got %q", refused)
	}
	if block := renderWorkingFolderBlock(nil, false); block != "" {
		t.Fatalf("no folders must render nothing, got %q", block)
	}
}

// FolderMentionsFromText and AppendFolderMentions carry the user's folder
// through a paraphrased brief: the Lead composes the objective, the mention
// must survive verbatim (docs/chat-mentions.md §6).
func TestFolderMentionsSurviveAParaphrasedBrief(t *testing.T) {
	if got := FolderMentionsFromText("работай в @folder:src/backend и @folder:~/Projects/foo, потом @folder:src/backend"); len(got) != 2 || got[0] != "src/backend" || got[1] != "~/Projects/foo" {
		t.Fatalf("FolderMentionsFromText = %+v", got)
	}
	brief := "Собрать отчёт по продажам"
	got := AppendFolderMentions(brief, "собери отчёт в @folder:src/backend")
	if !strings.Contains(got, "Собрать отчёт по продажам") || !strings.Contains(got, "@folder:src/backend") {
		t.Fatalf("the mention must ride the brief, got %q", got)
	}
	// Already carried — nothing is appended twice.
	full := "Отчёт\n\n@folder:src/backend"
	if again := AppendFolderMentions(full, "в @folder:src/backend"); again != full {
		t.Fatalf("an existing mention must not be duplicated, got %q", again)
	}
	if same := AppendFolderMentions("без папки", "просто текст"); same != "без папки" {
		t.Fatalf("no mention must leave the prompt untouched, got %q", same)
	}
	// RenderWorkingFolderBlock is the exported entry for the conversation turn.
	if block := RenderWorkingFolderBlock("работай в @folder:~/Projects/foo", true); !strings.Contains(block, "local_shell") {
		t.Fatalf("exported block must render the local directive, got %q", block)
	}
	if block := RenderWorkingFolderBlock("без папки", true); block != "" {
		t.Fatalf("no mention must render nothing, got %q", block)
	}
}

// PrepareRun applies a workspace-relative `@folder:`: the run's WorkingFolder
// is set and the directory is created inside the workspace.
func TestPrepareRunAppliesWorkingFolderFromPrompt(t *testing.T) {
	root := t.TempDir()
	activities := &Activities{MCP: nil, Sandbox: &rootOnlySandbox{root: root}}
	input := &RunInput{RunID: "run-folder", Project: "proj", Prompt: "поправь баг в @folder:src/backend"}
	if err := activities.PrepareRun(input); err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	if input.WorkingFolder != "src/backend" {
		t.Fatalf("WorkingFolder = %q, want src/backend", input.WorkingFolder)
	}
	abs := filepath.Join(root, "projects", "proj", "src", "backend")
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		t.Fatalf("working folder must be created at %s: %v", abs, err)
	}
}

// An absolute folder is a local-machine directive — it must NOT become the
// run's workspace folder.
func TestPrepareRunIgnoresAbsoluteWorkingFolder(t *testing.T) {
	root := t.TempDir()
	activities := &Activities{Sandbox: &rootOnlySandbox{root: root}}
	input := &RunInput{RunID: "run-local", Project: "proj", Prompt: "работай в @folder:~/Projects/foo"}
	if err := activities.PrepareRun(input); err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	if input.WorkingFolder != "" {
		t.Fatalf("absolute path must not become the workspace folder, got %q", input.WorkingFolder)
	}
}

// File tools: a relative path resolves against the working folder, an
// explicit /workspace path stays rooted at the workspace, and containment is
// still enforced against the workspace root.
func TestFileToolsResolveAgainstWorkingFolder(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "projects", "demo")
	workDir := filepath.Join(workspace, "src", "backend")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	activities := &Activities{Sandbox: &rootOnlySandbox{root: root}}

	// Relative write lands in the working folder.
	_, err := activities.RunTool(context.Background(), ToolRequest{
		RunID: "run-1", OperationID: "op-1", Name: "write_file",
		WorkspacePath: workspace, WorkingFolder: "src/backend",
		Arguments: map[string]any{"path": "main.go", "content": "package main"},
	})
	if err != nil {
		t.Fatalf("write_file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workDir, "main.go")); err != nil {
		t.Fatalf("relative path must land in the working folder: %v", err)
	}

	// An explicit /workspace path ignores the working folder.
	_, err = activities.RunTool(context.Background(), ToolRequest{
		RunID: "run-1", OperationID: "op-2", Name: "write_file",
		WorkspacePath: workspace, WorkingFolder: "src/backend",
		Arguments: map[string]any{"path": "/workspace/root.txt", "content": "x"},
	})
	if err != nil {
		t.Fatalf("write_file absolute: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "root.txt")); err != nil {
		t.Fatalf("explicit /workspace path must stay at the root: %v", err)
	}

	// Escapes still fail: the working folder is where work happens, not a wall
	// that permits leaving the workspace. (Navigating UP within the workspace
	// is fine — `../root.txt` from src/backend is still inside.)
	_, err = activities.RunTool(context.Background(), ToolRequest{
		RunID: "run-1", OperationID: "op-3", Name: "write_file",
		WorkspacePath: workspace, WorkingFolder: "src/backend",
		Arguments: map[string]any{"path": "../../../../escape.txt", "content": "x"},
	})
	if err == nil {
		t.Fatal("traversal out of the workspace must be refused even with a working folder")
	}
	if _, err := os.Stat(filepath.Join(root, "escape.txt")); err == nil {
		t.Fatal("the escaping write must not have landed")
	}
}
