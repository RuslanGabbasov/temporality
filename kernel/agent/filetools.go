package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/kernel/sandbox"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/execstream"
	"go.temporal.io/sdk/temporal"
)

// Native workspace file tools. They exist because shell-based file mutation
// proved fragile: the sandbox caps command arguments (docker.go), so agents
// resorted to chunked heredocs that silently corrupt files. These tools run
// host-side against the resolved workspace — no shell, no argument caps, no
// quoting hazards — and are advertised whenever the sandbox is configured,
// exactly like run_command.

const (
	// maxFileReadBytes bounds one read_file result; larger files return the
	// head with an explicit truncation marker instead of flooding the context.
	maxFileReadBytes = 256 << 10
	// maxFileWriteBytes bounds one write; bigger artifacts belong in /scratch
	// via run_command, not in the model's tool arguments.
	maxFileWriteBytes = 2 << 20
)

var fileToolDefs = []llm.ToolDef{
	viewImageTool,
	inspectImageTool,
	{
		Name:        "read_file",
		Description: "Read a text file from the workspace or the run's /scratch. Returns the content directly, with no shell quoting hazards. Prefer this over cat for reading files.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{"type": "string", "description": "Workspace-relative path (e.g. kernel/agent/foo.go, a leading /workspace/ is accepted) or /scratch/<file> for the run's scratch area"},
			},
			"required": []string{"path"},
		},
	},
	{
		Name:        "write_file",
		Description: "Create or fully replace a workspace file or a file in the run's /scratch. Parent directories are created automatically and the write is atomic. Always prefer this over shell heredocs (cat > file <<'EOF'): no argument size limits, no quoting or truncation hazards. For targeted changes to an existing file prefer edit_file.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":    map[string]any{"type": "string", "description": "Workspace-relative path (a leading /workspace/ is accepted) or /scratch/<file> for the run's scratch area"},
				"content": map[string]any{"type": "string", "description": "Complete new content of the file"},
			},
			"required": []string{"path", "content"},
		},
	},
	{
		Name:        "edit_file",
		Description: "Replace exactly one occurrence of old_text with new_text in a workspace file. old_text must match the file content exactly (including indentation) and be unique — include surrounding lines when it is not. The call fails without changing anything when the fragment is missing or occurs more than once.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":     map[string]any{"type": "string", "description": "Workspace-relative path (a leading /workspace/ is accepted)"},
				"old_text": map[string]any{"type": "string", "description": "Exact text fragment to replace, matching the file byte-for-byte"},
				"new_text": map[string]any{"type": "string", "description": "Replacement text"},
			},
			"required": []string{"path", "old_text", "new_text"},
		},
	},
}

// cleanPath renders a model-supplied path as the canonical workspace-relative
// form for tool messages.
func cleanPath(arg string) string {
	rel := strings.TrimSpace(arg)
	rel = strings.TrimPrefix(rel, "/workspace")
	rel = strings.TrimPrefix(rel, "/")
	return filepath.Clean(rel)
}

// resolveWorkspacePath maps a model-supplied path ("/workspace/a.go" or
// "a.go") onto the host-side project workspace and proves the location stays
// inside it even through symlinks: the deepest existing ancestor is resolved
// and containment is checked on the resolved result, so a symlinked tail
// cannot smuggle reads or writes outside the workspace. Non-existent tails
// are allowed (write targets); their deepest existing ancestor is checked.
func resolveWorkspacePath(workspacePath, arg string) (string, error) {
	rel := strings.TrimSpace(arg)
	if strings.HasPrefix(rel, "/") && !strings.HasPrefix(rel, "/workspace") {
		return "", fmt.Errorf("path %q is absolute; use workspace-relative paths (a leading /workspace/ is accepted)", arg)
	}
	rel = strings.TrimPrefix(rel, "/workspace")
	rel = strings.TrimPrefix(rel, "/")
	if rel == "" {
		return "", errors.New("path is required")
	}
	clean := filepath.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes the workspace", arg)
	}
	if workspacePath == "" {
		return "", errors.New("run has no workspace")
	}
	abs := filepath.Join(workspacePath, clean)
	resolved := abs
	for {
		if target, err := filepath.EvalSymlinks(resolved); err == nil {
			resolved = target
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("resolve %q: %w", clean, err)
		}
		parent := filepath.Dir(resolved)
		if parent == resolved {
			break // reached the filesystem root without an existing ancestor
		}
		resolved = parent
	}
	if resolved != workspacePath && !strings.HasPrefix(resolved, workspacePath+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes the workspace", arg)
	}
	return abs, nil
}

func invalidToolArguments(err error) error {
	return temporal.NewNonRetryableApplicationError(err.Error(), "InvalidToolArguments", nil)
}

func fileToolFailure(err error) error {
	return temporal.NewNonRetryableApplicationError(err.Error(), "FileToolFailed", nil)
}

// requireWritableWorkspace enforces the read-only run contract for the file
// tools: reviewer/qa roles and read-only agents may read the workspace but
// never change it. run_command already mounts the workspace :ro for them;
// these tools bypass the container, so the check lives here.
func requireWritableWorkspace(request ToolRequest) error {
	if request.ReadOnly || request.Role == "reviewer" || request.Role == "qa" {
		return temporal.NewNonRetryableApplicationError(
			"workspace is read-only for this run; file changes are not permitted", "ToolNotAllowed", nil)
	}
	return nil
}

// fsOp classifies a filesystem operation for the policy check (docs/
// filesystem-policy.md §3.2): "read" or "write" — create, overwrite, rename
// and delete are all write, there is no separate delete right.
type fsOp string

const (
	fsOpRead  fsOp = "read"
	fsOpWrite fsOp = "write"
)

// requireFilesystemAccess is the kernel filesystem gateway (docs/filesystem-
// policy.md §5.2): every built-in file operation consults the run's FROZEN
// policy snapshot before executing. The check runs on the normalized
// workspace-relative path; the run's /scratch is technical space (§4.3), not
// project storage, and stays outside the policy. The same snapshot drives
// the sandbox-side enforcement — one policy, one semantics (§5.4).
func requireFilesystemAccess(request ToolRequest, rel string, op fsOp) error {
	if request.Filesystem.Unrestricted() {
		return nil
	}
	allowed := request.Filesystem.AllowRead(rel)
	if op == fsOpWrite {
		allowed = request.Filesystem.AllowWrite(rel)
	}
	if !allowed {
		return temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("filesystem policy denied %s of %q (policy %s)", op, rel, request.PolicyVersion),
			"FilesystemDenied", nil)
	}
	return nil
}

// resolveToolTarget resolves the run workspace and the model-supplied path
// inside it — or, for /scratch/… paths, into the run-scoped scratch directory
// (the same host tree run_command mounts at /scratch). Argument-shape
// failures are non-retryable: they are deterministic caller errors with no
// side effect.
func (a *Activities) resolveToolTarget(request ToolRequest, pathArg string, op fsOp) (string, error) {
	if !sandboxConfigured(a.Sandbox) {
		return "", fileToolFailure(errors.New("sandbox is not configured"))
	}
	trimmed := strings.TrimSpace(pathArg)
	if trimmed == "/scratch" || trimmed == "/scratch/" || strings.HasPrefix(trimmed, "/scratch/") {
		return a.resolveScratchTarget(request, strings.TrimPrefix(trimmed, "/scratch"))
	}
	workspaceDir, err := a.Sandbox.ResolveWorkspace(request.WorkspacePath)
	if err != nil {
		return "", fileToolFailure(err)
	}
	// The run's `@folder:` mention: a RELATIVE path resolves against the
	// working folder (`main.go` -> `src/backend/main.go`), while an explicit
	// `/workspace/...` path stays rooted at the workspace — and containment
	// is checked against the workspace root either way, so the agent can
	// still read sibling files when the task needs them (the working folder
	// names where work HAPPENS, it is not a wall).
	if folder := request.WorkingFolder; folder != "" && !strings.HasPrefix(trimmed, "/") {
		pathArg = folder + "/" + trimmed
	}
	abs, err := resolveWorkspacePath(workspaceDir, pathArg)
	if err != nil {
		return "", invalidToolArguments(err)
	}
	// Policy gate (docs/filesystem-policy.md §5.2) — after containment, so
	// escapes still fail as escapes and the denial message names a clean
	// workspace-relative path.
	if err := requireFilesystemAccess(request, cleanPath(pathArg), op); err != nil {
		return "", err
	}
	return abs, nil
}

// resolveScratchTarget maps a /scratch-relative model path onto the run's
// scratch host directory. The scratch key mirrors sandboxRequest's, so the
// files the tools write are exactly the files the next run_command sees.
func (a *Activities) resolveScratchTarget(request ToolRequest, rel string) (string, error) {
	key := sandbox.SanitizeScratchToken(request.Project) + "/" + sandbox.SanitizeScratchToken(request.RunID)
	dir := a.Sandbox.RunScratchDir(key)
	if rel == "" {
		return dir, nil
	}
	clean := filepath.Clean(strings.TrimPrefix(rel, "/"))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", invalidToolArguments(fmt.Errorf("path %q escapes /scratch", rel))
	}
	abs := filepath.Join(dir, clean)
	if !strings.HasPrefix(abs, dir+string(filepath.Separator)) {
		return "", invalidToolArguments(fmt.Errorf("path %q escapes /scratch", rel))
	}
	return abs, nil
}

// isProbablyBinary rejects NUL-containing payloads early: reading a binary
// file as text wastes the context window and corrupts the conversation.
func isProbablyBinary(data []byte) bool {
	sample := data
	if len(sample) > 8000 {
		sample = sample[:8000]
	}
	return strings.IndexByte(string(sample), 0) >= 0
}

// writeFileAtomic writes through a temp file + rename so a failed write never
// leaves a truncated target, preserving the previous mode when overwriting.
func writeFileAtomic(abs string, data []byte) error {
	dir := filepath.Dir(abs)
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(abs); err == nil {
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".temporality-write-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, abs)
}

func (a *Activities) handleReadFile(request ToolRequest) (ToolResult, error) {
	pathArg, _ := request.Arguments["path"].(string)
	if strings.TrimSpace(pathArg) == "" {
		return ToolResult{}, invalidToolArguments(errors.New("read_file requires path"))
	}
	abs, err := a.resolveToolTarget(request, pathArg, fsOpRead)
	if err != nil {
		a.emitFileDenial(request, pathArg, err)
		return ToolResult{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return ToolResult{}, invalidToolArguments(fmt.Errorf("read %q: %w", cleanPath(pathArg), err))
	}
	if info.IsDir() {
		return ToolResult{}, invalidToolArguments(fmt.Errorf("%q is a directory; list it with run_command instead", cleanPath(pathArg)))
	}
	file, err := os.Open(abs)
	if err != nil {
		return ToolResult{}, fileToolFailure(fmt.Errorf("read %q: %w", cleanPath(pathArg), err))
	}
	defer file.Close()
	// Stream through a limiting reader: the extra byte is the truncation
	// signal, so an oversized file never loads into memory past the cap.
	data, err := io.ReadAll(io.LimitReader(file, maxFileReadBytes+1))
	if err != nil {
		return ToolResult{}, fileToolFailure(fmt.Errorf("read %q: %w", cleanPath(pathArg), err))
	}
	// Binary detection only needs the leading sample — isProbablyBinary scans
	// at most the first ~8 KiB, never the whole payload.
	if isProbablyBinary(data) {
		return ToolResult{}, invalidToolArguments(fmt.Errorf("%q looks like a binary file; read_file only supports text", cleanPath(pathArg)))
	}
	// Факт чтения (§6.2): путь и размер, содержимое в событие не попадает.
	size := info.Size()
	a.emitFact(execstream.FileRead(time.Now().UTC(), a.factContext(request, "files.read"),
		execstream.FileFact{Path: cleanPath(pathArg), Size: &size, Status: execstream.StatusCompleted}))
	content := string(data)
	if len(data) > maxFileReadBytes {
		content = string(data[:maxFileReadBytes]) +
			fmt.Sprintf("\n[truncated by Agent Kernel: file is %d bytes, returned the first %d]", info.Size(), maxFileReadBytes)
	}
	return ToolResult{Content: content}, nil
}

func (a *Activities) handleWriteFile(request ToolRequest) (ToolResult, error) {
	if err := a.requireWritable(request); err != nil {
		return ToolResult{}, err
	}
	pathArg, _ := request.Arguments["path"].(string)
	content, _ := request.Arguments["content"].(string)
	if strings.TrimSpace(pathArg) == "" {
		return ToolResult{}, invalidToolArguments(errors.New("write_file requires path"))
	}
	if len(content) > maxFileWriteBytes {
		return ToolResult{}, invalidToolArguments(fmt.Errorf("content is %d bytes, the write cap is %d; split the file or produce it with run_command", len(content), maxFileWriteBytes))
	}
	abs, err := a.resolveToolTarget(request, pathArg, fsOpWrite)
	if err != nil {
		a.emitFileDenial(request, pathArg, err)
		return ToolResult{}, err
	}
	if info, err := os.Stat(abs); err == nil && info.IsDir() {
		return ToolResult{}, invalidToolArguments(fmt.Errorf("%q is a directory", cleanPath(pathArg)))
	}
	// Behavior guard (docs/agent-behavior-monitoring.md): the payload is the
	// artifact — scan it for leaked secret values and destructive constructs,
	// and flag edits to test/CI files as a visibility category.
	a.guardScan(context.Background(), request, scanSecretValues(content, a.resolveRunSecrets(context.Background(), request)), nil)
	a.guardScan(context.Background(), request, scanFilePayload(content), nil)
	if isTestPath(pathArg) {
		a.guardScan(context.Background(), request, []behaviorHit{{Kind: behaviorKindTestEdit, Detail: fmt.Sprintf("правка теста/CI: %s", cleanPath(pathArg))}}, nil)
	}
	// Факт file.* (§6.2): состояние до записи фиксируется ДО изменения.
	before := a.fileBeforeState(abs)
	if err := writeFileAtomic(abs, []byte(content)); err != nil {
		return ToolResult{}, fileToolFailure(fmt.Errorf("write %q: %w", cleanPath(pathArg), err))
	}
	a.journalFileChange(request, "write", abs, len(content))
	a.emitFact(a.fileWriteFact(request, "write", pathArg, abs, before, []byte(content)))
	return ToolResult{Content: fmt.Sprintf("wrote %d bytes to %s", len(content), cleanPath(pathArg))}, nil
}

func (a *Activities) handleEditFile(request ToolRequest) (ToolResult, error) {
	if err := a.requireWritable(request); err != nil {
		return ToolResult{}, err
	}
	pathArg, _ := request.Arguments["path"].(string)
	oldText, _ := request.Arguments["old_text"].(string)
	newText, _ := request.Arguments["new_text"].(string)
	if strings.TrimSpace(pathArg) == "" {
		return ToolResult{}, invalidToolArguments(errors.New("edit_file requires path"))
	}
	if oldText == "" {
		return ToolResult{}, invalidToolArguments(errors.New("edit_file requires a non-empty old_text"))
	}
	if oldText == newText {
		return ToolResult{}, invalidToolArguments(errors.New("old_text and new_text are identical"))
	}
	abs, err := a.resolveToolTarget(request, pathArg, fsOpWrite)
	if err != nil {
		a.emitFileDenial(request, pathArg, err)
		return ToolResult{}, err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return ToolResult{}, invalidToolArguments(fmt.Errorf("read %q: %w", cleanPath(pathArg), err))
	}
	occurrences := strings.Count(string(data), oldText)
	switch occurrences {
	case 0:
		return ToolResult{}, invalidToolArguments(fmt.Errorf("old_text not found in %q; re-read the file and copy the fragment exactly, including indentation", cleanPath(pathArg)))
	case 1:
	default:
		return ToolResult{}, invalidToolArguments(fmt.Errorf("old_text occurs %d times in %q; extend the fragment with surrounding lines so it is unique", occurrences, cleanPath(pathArg)))
	}
	updated := strings.Replace(string(data), oldText, newText, 1)
	if len(updated) > maxFileWriteBytes {
		return ToolResult{}, invalidToolArguments(fmt.Errorf("edited content would be %d bytes, the write cap is %d", len(updated), maxFileWriteBytes))
	}
	// Behavior guard: the replacement text lands in the artifact — same scan
	// as write_file, plus the test/CI visibility flag on the target path.
	a.guardScan(context.Background(), request, scanSecretValues(newText, a.resolveRunSecrets(context.Background(), request)), nil)
	a.guardScan(context.Background(), request, scanFilePayload(newText), nil)
	if isTestPath(pathArg) {
		a.guardScan(context.Background(), request, []behaviorHit{{Kind: behaviorKindTestEdit, Detail: fmt.Sprintf("правка теста/CI: %s", cleanPath(pathArg))}}, nil)
	}
	// Факт file.* (§6.2): старое содержимое уже прочитано — хеш до известен.
	before := fileBeforeFromContent(abs, []byte(data))
	if err := writeFileAtomic(abs, []byte(updated)); err != nil {
		return ToolResult{}, fileToolFailure(fmt.Errorf("write %q: %w", cleanPath(pathArg), err))
	}
	a.journalFileChange(request, "edit", abs, len(updated))
	a.emitFact(a.fileWriteFact(request, "edit", pathArg, abs, before, []byte(updated)))
	return ToolResult{Content: fmt.Sprintf("replaced 1 occurrence in %s (file is now %d bytes)", cleanPath(pathArg), len(updated))}, nil
}

// journalFileChange records a successful file mutation so the storage page
// can answer «which run wrote this path» — the filesystem alone only knows
// mtime, not the author (docs/sandbox-storage.md §7.2, attribution). The
// event mirrors the storage API's (area, path) vocabulary so the history
// endpoint can filter on data.path directly. Best-effort: a journal hiccup
// must never fail the write itself.
func (a *Activities) journalFileChange(request ToolRequest, op, abs string, nbytes int) {
	if a.Events == nil {
		return
	}
	area, rel, ok := a.fileChangeLocation(abs)
	if !ok {
		return
	}
	now := time.Now().UTC()
	event := observation.Event{
		Schema:     observation.Schema,
		EventID:    fmt.Sprintf("%s/file-changed/%d", eventScope(a.SourceID, request.Project, request.RunID), now.UnixNano()),
		OccurredAt: now,
		Source:     observation.Source{ID: a.SourceID, Integration: "temporality-agent-kernel", Version: "0.1"},
		Context: observation.Context{Project: request.Project, Run: request.RunID,
			Actor: observation.Actor{ID: "system", Type: "agent"}},
		Type: "file.changed",
		Data: map[string]any{"area": area, "path": rel, "op": op, "bytes": nbytes, "operation": request.OperationID},
	}
	if err := event.Validate(); err != nil {
		return
	}
	_ = a.Events.Enqueue(context.Background(), event)
}

// fileChangeLocation maps an absolute sandbox path onto the (area, path)
// pair the storage API speaks: <root>/projects/<p>/x → workspace/x,
// <root>/cache/<p>/x → cache/x, <root>/scratch/... → scratch. Anything else
// (path outside the root, root not configured) is not part of the storage
// inventory and is skipped.
func (a *Activities) fileChangeLocation(abs string) (area, rel string, ok bool) {
	if a.Sandbox == nil {
		return "", "", false
	}
	root := a.Sandbox.SandboxRoot()
	if root == "" {
		return "", "", false
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", false
	}
	parts := strings.SplitN(rel, string(filepath.Separator), 3)
	if len(parts) < 3 {
		return "", "", false
	}
	switch parts[0] {
	case "projects":
		return "workspace", filepath.ToSlash(parts[2]), true
	case "cache":
		return "cache", filepath.ToSlash(parts[2]), true
	case "scratch":
		return "scratch", filepath.ToSlash(parts[2]), true
	default:
		return "", "", false
	}
}

// ---------------------------------------------------------------------------
// Фактические события среды (docs/uee-execution-control-fixes.md §6)
// ---------------------------------------------------------------------------

// factContext — контекст факта sandbox-инструментов (§6.1): операция и Run
// известны из запроса; target/mandate у встроенной среды не выдумываются.
// Источник — runtime: исполнитель зафиксировал факт сам (§6.6 confirmed).
func (a *Activities) factContext(request ToolRequest, operation string) execstream.FactContext {
	return execstream.FactContext{
		OperationID: request.OperationID,
		Operation:   operation,
		RunID:       request.RunID,
		Source:      execstream.SourceRuntime,
		Component:   "agent_runtime",
		Adapter:     execstream.AdapterNative,
		Actor:       execstream.Actor{Type: "agent", ID: request.AgentID},
		User:        request.ActorID,
	}
}

// factEmitBudget — верхняя граница публикации факта (§6 best-effort):
// запись в журнал идёт через bounded pgx pool и при деградации control plane
// может стоять минуты. Факт теряется с WARN вместо того, чтобы держать
// активность Temporal до её StartToClose-убийства с effect=uncertain.
var factEmitBudget = 10 * time.Second

// emitFact — публикация факта среды (§6) в журнал ECP: best-effort — журнал
// не должен ломать операцию (та же гарантия, что у journalFileChange).
func (a *Activities) emitFact(ev execstream.ExecutionEvent) {
	if a.Events == nil {
		return
	}
	emitCtx, cancel := context.WithTimeout(context.Background(), factEmitBudget)
	defer cancel()
	if err := execstream.NewEmitter(a.Events).Emit(emitCtx, ev); err != nil {
		slog.Warn("sandbox facts: emit failed", "type", ev.EventType, "err", err)
	}
}

// requireWritable — контракт read-only Run плюс факт file.access_denied
// (§6.2): отказ изменения фиксируется, а не пропадает молча.
func (a *Activities) requireWritable(request ToolRequest) error {
	err := requireWritableWorkspace(request)
	if err != nil {
		a.emitFileDenial(request, request.Arguments["path"], err)
	}
	return err
}

// emitFileDenial — факт file.access_denied только для отказов политики
// (FilesystemDenied/ToolNotAllowed), а не для любых ошибок пути.
func (a *Activities) emitFileDenial(request ToolRequest, pathArg any, err error) {
	if err == nil || a.Events == nil {
		return
	}
	var appErr *temporal.ApplicationError
	if !errors.As(err, &appErr) {
		return
	}
	switch appErr.Type() {
	case "FilesystemDenied", "ToolNotAllowed":
	default:
		return
	}
	path, _ := pathArg.(string)
	path = cleanPath(path)
	if path == "" || path == "." {
		return
	}
	a.emitFact(execstream.FileAccessDenied(time.Now().UTC(),
		a.factContext(request, "files.read"),
		execstream.FileFact{Path: path, Reason: appErr.Error(), Status: execstream.StatusFailed}))
}

// fileBefore — состояние файла до записи (§6.2): размеры и хеш до, если
// доступно.
type fileBefore struct {
	exists bool
	size   int64
	hash   string
}

// fileHashLimit — предел размера файла для хеширования «до»: хеш считается
// только для небольших файлов, огромные не читаются ради метаданных.
const fileHashLimit = 256 << 10

func (a *Activities) fileBeforeState(abs string) fileBefore {
	info, err := os.Stat(abs)
	if err != nil {
		return fileBefore{}
	}
	state := fileBefore{exists: true, size: info.Size()}
	if !info.IsDir() && info.Size() <= fileHashLimit {
		if data, err := os.ReadFile(abs); err == nil {
			state.hash = execstream.HashContent(data)
		}
	}
	return state
}

// fileBeforeFromContent — состояние до записи, когда содержимое уже в
// памяти (edit_file читает файл перед правкой).
func fileBeforeFromContent(abs string, data []byte) fileBefore {
	return fileBefore{exists: true, size: int64(len(data)), hash: execstream.HashContent(data)}
}

// sandboxProcessFact — процессный факт run_command (§6.3): аргументы с
// маскированием чувствительных значений, рабочий каталог контейнера и честный
// охват наблюдения (§6.4: только процессы, запущенные через эту границу).
func sandboxProcessFact(command []string) execstream.ProcessFact {
	masked := execstream.MaskArgs(command)
	fact := execstream.ProcessFact{
		WorkingDir: "/workspace",
		Scope:      execstream.ScopeExecuted,
	}
	if len(masked) > 0 {
		fact.Executable = execstream.BaseName(masked[0])
		fact.Args = masked[1:]
		fact.Command = strings.Join(masked, " ")
	}
	return fact
}

// fileWriteFact — событие записи/правки (§6.2): создание vs изменение по
// состоянию до, хеши до/после вместо содержимого, ссылка на операцию вместо
// diff (diff-store отсутствует — diff_stored=false честно).
func (a *Activities) fileWriteFact(request ToolRequest, op, pathArg, abs string, before fileBefore, content []byte) execstream.ExecutionEvent {
	size := int64(len(content))
	fact := execstream.FileFact{
		Path: cleanPath(pathArg), Size: &size,
		HashAfter: execstream.HashContent(content),
		Status:    execstream.StatusCompleted,
	}
	if area, _, ok := a.fileChangeLocation(abs); ok {
		fact.Area = area
	}
	at := time.Now().UTC()
	ctx := a.factContext(request, "files.write")
	if !before.exists {
		return execstream.FileCreated(at, ctx, fact)
	}
	fact.SizeBefore = &before.size
	fact.HashBefore = before.hash
	return execstream.FileModified(at, ctx, fact)
}
