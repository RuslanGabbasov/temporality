package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
	"github.com/stretchr/testify/require"
)

// scriptedTurnCall replays canned completions and records every request so
// the test can assert what the loop advertised and what it fed back.
func scriptedTurnCall(responses ...llm.Completion) (conversationTurnModelCall, *[]kernelagent.ModelRequest) {
	requests := &[]kernelagent.ModelRequest{}
	i := 0
	return func(_ context.Context, request kernelagent.ModelRequest) (llm.Completion, error) {
		var completion llm.Completion
		if i < len(responses) {
			completion = responses[i]
		}
		i++
		*requests = append(*requests, request)
		return completion, nil
	}, requests
}

func toolCallRound(id, name string, args map[string]any) llm.Completion {
	return llm.Completion{ToolCalls: []llm.ToolCall{{ID: id, Name: name, Args: args}}}
}

func TestDirectToolsLoopAnswersFromToolResult(t *testing.T) {
	deps := directToolDeps{
		workspaceSearch: func(_ context.Context, pattern, glob string) (string, error) {
			require.Equal(t, "IUserBase", pattern)
			require.Equal(t, "*.ts", glob)
			return "src/services/user.ts:42: class Employee implements IUserBase", nil
		},
		taskStatus: func(context.Context) (string, error) { return "no tasks in this conversation yet", nil },
	}
	tools := buildDirectTools(deps)
	require.Len(t, tools, 2, "workspace + task tools only: no knowledge dep wired")

	// Round 1: the model asks for a workspace search; round 2 answers from
	// the tool result.
	call, requests := scriptedTurnCall(
		toolCallRound("call-1", "workspace_search", map[string]any{"pattern": "IUserBase", "glob": "*.ts"}),
		llm.Completion{Content: "Ищите в src/services/user.ts:42."},
	)
	request := kernelagent.ModelRequest{Messages: []llm.Message{{Role: "user", Content: "где IUserBase?"}}}
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, request, tools)
	require.NoError(t, err)
	require.Equal(t, "Ищите в src/services/user.ts:42.", answer)

	require.Len(t, *requests, 2)
	first, second := (*requests)[0], (*requests)[1]
	require.Len(t, first.Tools, 2, "tool schema advertised on the first round")
	// The transcript the second round sees: assistant tool call + the tool
	// result keyed by the call ID.
	require.Len(t, second.Messages, 3)
	require.Equal(t, "assistant", second.Messages[1].Role)
	require.Len(t, second.Messages[1].ToolCalls, 1)
	require.Equal(t, "tool", second.Messages[2].Role)
	require.Equal(t, "call-1", second.Messages[2].ToolCallID)
	require.Contains(t, second.Messages[2].Content, "src/services/user.ts:42")
}

func TestDirectToolsRoundCapForcesFinalAnswer(t *testing.T) {
	deps := directToolDeps{
		knowledgeSearch: func(context.Context, string) (string, error) { return "- [k1] правило", nil },
	}
	tools := buildDirectTools(deps)
	// Both tool rounds ask for more knowledge; the cap then demands a final
	// answer without tools, with the budget nudge in the transcript.
	call, requests := scriptedTurnCall(
		toolCallRound("c1", "knowledge_search", map[string]any{"query": "а"}),
		toolCallRound("c2", "knowledge_search", map[string]any{"query": "б"}),
		llm.Completion{Content: "Финальный ответ по собранному."},
	)
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, tools)
	require.NoError(t, err)
	require.Equal(t, "Финальный ответ по собранному.", answer)
	final := (*requests)[2]
	require.Nil(t, final.Tools, "the final round must not advertise the schema again")
	require.Equal(t, directToolBudgetNudge, final.Messages[len(final.Messages)-1].Content)
}

func TestDirectToolsUnknownToolAndUnparsedArgs(t *testing.T) {
	deps := directToolDeps{
		taskStatus: func(context.Context) (string, error) { return "ok", nil },
	}
	tools := buildDirectTools(deps)
	call, requests := scriptedTurnCall(
		llm.Completion{ToolCalls: []llm.ToolCall{
			{ID: "c1", Name: "teleport"},
			{ID: "c2", Name: "task_status", ArgsError: "bad json"},
		}},
		llm.Completion{Content: "готово"},
	)
	request := kernelagent.ModelRequest{Messages: []llm.Message{{Role: "user", Content: "вопрос"}}}
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, request, tools)
	require.NoError(t, err)
	require.Equal(t, "готово", answer)
	second := (*requests)[1]
	require.Contains(t, second.Messages[2].Content, "unknown tool teleport")
	require.Contains(t, second.Messages[3].Content, "arguments did not parse")
}

func TestDirectToolsWithoutToolsDegradesToPlainTurn(t *testing.T) {
	// The plain path (no tools) keeps the markup-nudge semantics.
	call, requests := scriptedTurnCall(
		toolCallRound("c1", "run_command", nil),
		llm.Completion{Content: "просто ответ"},
	)
	answer, err := resolveConversationTurnAnswerWithTools(context.Background(), call, kernelagent.ModelRequest{}, nil)
	require.NoError(t, err)
	require.Equal(t, "просто ответ", answer)
	require.Len(t, *requests, 2)
}

func TestDirectToolTimeoutIsReportedNotFatal(t *testing.T) {
	deps := directToolDeps{
		knowledgeSearch: func(ctx context.Context, _ string) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		},
	}
	tools := buildDirectTools(deps)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	result := tools[0].execute(ctx, llm.ToolCall{ID: "c1", Args: map[string]any{"query": "x"}})
	require.Contains(t, result, "timed out", "a slow lookup degrades to text, the turn keeps going")
}

func TestDirectWorkspacePathRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "src"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "src", "a.go"), []byte("package a"), 0o644))

	_, err := directWorkspacePath(root, "../secrets.txt")
	require.Error(t, err, "path traversal must be refused")

	_, err = directWorkspacePath(root, "/workspace/src/a.go")
	require.NoError(t, err, "the /workspace/ prefix the model sees inside runs is tolerated")

	_, err = directWorkspacePath(root, "src/../../etc/passwd")
	require.Error(t, err)
}

func TestDirectWorkspaceSearchSkipsVendoredAndHonorsGlob(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, rel)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, rel), []byte(content), 0o644))
	}
	write("src/services/user.ts", "class Employee implements IUserBase {}\nclass Candidate implements IUserBase {}\nthird IUserBase match\nfourth IUserBase match\nfifth IUserBase match")
	write("node_modules/pkg/index.js", "IUserBase shim")
	write("docs/design.md", "схема карточки пользователя")
	write(".git/config", "IUserBase")
	write("big.log", strings.Repeat("IUserBase\n", 110000)+"tail IUserBase")

	out, err := runDirectWorkspaceSearch(context.Background(), root, "IUserBase", "")
	require.NoError(t, err)
	require.Contains(t, out, "src/services/user.ts:1")
	require.NotContains(t, out, "node_modules")
	require.NotContains(t, out, ".git", "hidden dirs are skipped")
	require.NotContains(t, out, "big.log", "files over 1 MB are skipped")
	// Per-file cap keeps one noisy file from eating the result.
	require.Equal(t, directSearchPerFileCap, strings.Count(out, "src/services/user.ts:"))

	filtered, err := runDirectWorkspaceSearch(context.Background(), root, "карточки", "*.md")
	require.NoError(t, err)
	require.Contains(t, filtered, "docs/design.md:1")

	literal, err := runDirectWorkspaceSearch(context.Background(), root, "implements IUserBase (", "")
	require.NoError(t, err)
	require.Contains(t, literal, "no matches", "invalid regex falls back to literal search")
}

func TestDirectWorkspaceReadCapsAndListsDirs(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "a.md"), []byte("короткий файл"), 0o644))
	long := strings.Repeat("б", directReadCap+500)
	require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "long.md"), []byte(long), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "blob.bin"), []byte{0x00, 0x01, 0x02}, 0o644))

	out, err := runDirectWorkspaceRead(context.Background(), root, "/workspace/docs/a.md")
	require.NoError(t, err)
	require.Equal(t, "короткий файл", out)

	out, err = runDirectWorkspaceRead(context.Background(), root, "docs")
	require.NoError(t, err)
	require.Contains(t, out, "directory listing")
	require.Contains(t, out, "a.md")

	out, err = runDirectWorkspaceRead(context.Background(), root, "docs/long.md")
	require.NoError(t, err)
	require.Contains(t, out, "file truncated at 16 KB")

	_, err = runDirectWorkspaceRead(context.Background(), root, "docs/blob.bin")
	require.Error(t, err)
	require.Contains(t, err.Error(), "binary")

	_, err = runDirectWorkspaceRead(context.Background(), root, "docs/missing.md")
	require.Error(t, err)
}

func TestFormatConversationTaskStatusListsTasksWithTitles(t *testing.T) {
	completed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tasks := []workspace.ConversationTask{
		{TaskID: "t2", Status: "running", CreatedAt: completed},
		{TaskID: "t1", Status: "completed", CreatedAt: completed, CompletedAt: &completed},
	}
	out := formatConversationTaskStatus(tasks, func(_ context.Context, id string) (string, error) {
		if id == "t1" {
			return "Удалить медиа пользователя", nil
		}
		return "", errors.New("gone")
	})
	require.Contains(t, out, "[running] (untitled)")
	require.Contains(t, out, "[completed] Удалить медиа пользователя")
	require.Contains(t, out, "completed 2026-12-01 10:00")

	require.Equal(t, "no tasks in this conversation yet", formatConversationTaskStatus(nil, nil))
}

func TestFormatDirectKnowledgeHints(t *testing.T) {
	require.Equal(t, "no matching knowledge entries", formatDirectKnowledgeHints(nil))
	out := formatDirectKnowledgeHints([]kernelagent.Hint{
		{KnowledgeID: "k1", Proposition: "медиа удаляется админским API", State: "confirmed", MatchedBy: []string{"semantic", "lexical"}},
	})
	require.Contains(t, out, "[k1] медиа удаляется админским API")
	require.Contains(t, out, "state: confirmed")
	require.Contains(t, out, "matched by: semantic, lexical")
}

func TestBuildConversationDirectToolsGatesOnProjectAndSandbox(t *testing.T) {
	conversation := workspace.Conversation{ID: "c1", OwnerID: "u1"}
	// No project — the tier stays off entirely.
	require.Nil(t, buildConversationDirectTools(&kernelagent.Activities{}, nil, conversation, ""))

	// A project without a sandbox: knowledge and task tools only.
	tools := buildConversationDirectTools(&kernelagent.Activities{}, nil, conversation, "p1")
	require.Len(t, tools, 2)
	names := []string{tools[0].def.Name, tools[1].def.Name}
	require.Contains(t, names, "knowledge_search")
	require.Contains(t, names, "task_status")
}

func TestDirectToolPromptLineListsTools(t *testing.T) {
	tools := buildDirectTools(directToolDeps{
		knowledgeSearch: func(context.Context, string) (string, error) { return "", nil },
		taskStatus:      func(context.Context) (string, error) { return "", nil },
	})
	line := directToolPromptLine(tools)
	require.Contains(t, line, "knowledge_search")
	require.Contains(t, line, "task_status")
	require.Contains(t, line, "read-only")
}
