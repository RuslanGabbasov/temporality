package agent

// Unified Execution Environment (docs/unified-execution-enviroment.md §5):
// единый набор инструментов агента для работы со средами исполнения. Разницы
// «local/remote» для модели нет (§20.1): агент работает с Execution Target,
// Workspace и target_handle (§5.4), а транспорт (мост узла, SSH-адаптер)
// скрыт за RemoteExecutor. Встроенная среда текущего Run (та же, что sandbox)
// — цель по умолчанию, внешние цели используются явно (§5.3): скрытого
// глобального выбора «текущей машины» нет (§20.9).

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

// Имена инструментов единой поверхности (§5.2).
const (
	ExecutionToolTargetsList       = "execution.targets.list"
	ExecutionToolTargetsInspect    = "execution.targets.inspect"
	ExecutionToolTargetsCaps       = "execution.targets.capabilities"
	ExecutionToolWorkspacesList    = "execution.workspaces.list"
	ExecutionToolWorkspacesInspect = "execution.workspaces.inspect"
	ExecutionToolMandateRequest    = "execution.mandate.request"
	ExecutionToolSessionsOpen      = "execution.sessions.open"
	ExecutionToolSessionsClose     = "execution.sessions.close"
	ExecutionToolExec              = "execution.exec"
	ExecutionToolFilesRead         = "execution.files.read"
	ExecutionToolFilesWrite        = "execution.files.write"
	ExecutionToolFilesList         = "execution.files.list"
	ExecutionToolProcessesTerm     = "execution.processes.terminate"
	ExecutionToolArtifactsTransfer = "execution.artifacts.transfer"
	ExecutionToolPortsForward      = "execution.ports.forward"
)

// Имена единых операций (§5.2/§6.2; совпадают со словарём адаптеров,
// kernel/agent/execadapter): проверяются Mandate и PolicyView адаптера.
const (
	ExecutionOpExec = "shell.exec"
	// ExecutionOpExecPTY — исполнение с псевдотерминалом (§4.3): отдельное
	// разрешение мандата; обычный shell.exec PTY не покрывает (fail-closed).
	ExecutionOpExecPTY          = "shell.exec.pty"
	ExecutionOpFilesRead        = "files.read"
	ExecutionOpFilesWrite       = "files.write"
	ExecutionOpFilesList        = "files.list"
	ExecutionOpProcessTerminate = "process.terminate"
	ExecutionOpArtifactTransfer = "artifact.transfer"
	ExecutionOpPortsForward     = "ports.forward"
)

// executionToolOperations — канонические операции исполнения (§6.2
// allowed_operations). Управляющие вызовы (реестр, мандаты, сессии) операциями
// исполнения не являются и не входят в allowed_operations мандата.
var executionToolOperations = []string{
	ExecutionOpExec, ExecutionOpExecPTY, ExecutionOpFilesRead, ExecutionOpFilesWrite,
	ExecutionOpFilesList, ExecutionOpProcessTerminate, ExecutionOpArtifactTransfer,
	ExecutionOpPortsForward,
}

// ExecutionToolOperation — имя единой операции для инструмента поверхности.
// ok=false — инструмент не исполняет операцию в среде (реестр, мандаты,
// сессии) и не входит в allowed_operations мандата.
func ExecutionToolOperation(name string) (string, bool) {
	switch name {
	case ExecutionToolExec:
		return ExecutionOpExec, true
	case ExecutionToolFilesRead:
		return ExecutionOpFilesRead, true
	case ExecutionToolFilesWrite:
		return ExecutionOpFilesWrite, true
	case ExecutionToolFilesList:
		return ExecutionOpFilesList, true
	case ExecutionToolProcessesTerm:
		return ExecutionOpProcessTerminate, true
	case ExecutionToolArtifactsTransfer:
		return ExecutionOpArtifactTransfer, true
	case ExecutionToolPortsForward:
		return ExecutionOpPortsForward, true
	default:
		return "", false
	}
}

// IsExecutionTool — относится ли имя к единой поверхности исполнения (§5.2).
func IsExecutionTool(name string) bool {
	_, ok := executionToolDefsIndex[name]
	return ok
}

// ExecutionToolOperationNames — канонический перечень операций исполнения
// (для карты запроса полномочий §7 и валидации allowed_operations).
func ExecutionToolOperationNames() []string {
	return append([]string(nil), executionToolOperations...)
}

// executionToolDefs — модель-видимый набор (§5.2). Форма вызова (§5.3):
// target_handle (мандат, §5.4) + явные target_id/workspace_id для внешних
// сред; без target_id операция адресована встроенной среде текущего Run — той
// же, что sandbox (§20.9: не «текущая машина»). Секреты подключения агенту
// недоступны никогда: host/пароль/ключ в аргументах не предусмотрены.
var executionToolDefs = []llm.ToolDef{
	{
		Name: ExecutionToolTargetsList,
		Description: "List the Execution Targets available to you (§5.2): environments registered for this user — " +
			"the built-in environment, the user's workstation(s), servers, VMs, containers. Availability is not access: " +
			"running anything on a target still requires a mandate (execution.mandate.request).",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name: ExecutionToolTargetsInspect,
		Description: "Inspect one Execution Target: type, adapter, trust level, capabilities and whether it is enabled. " +
			"Connection settings and credentials are never returned.",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"target_id": map[string]any{"type": "string", "description": "Target id from execution.targets.list"}},
			"required":   []string{"target_id"},
		},
	},
	{
		Name: ExecutionToolTargetsCaps,
		Description: "List the operations an Execution Target's adapter supports (§4.6). Adapters differ honestly: " +
			"do not assume an operation works on a target until its capability list says so (e.g. pty appears only " +
			"when the target supports it AND your mandate grants shell.exec.pty).",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target_id":     map[string]any{"type": "string", "description": "Target id from execution.targets.list"},
				"target_handle": map[string]any{"type": "string", "description": "Optional mandate id (target_handle): with it the capability list reflects what your mandate actually allows"},
				"workspace_id":  map[string]any{"type": "string", "description": "Workspace id on the target; needed with target_handle when the mandate is bound to one workspace"},
			},
			"required": []string{"target_id"},
		},
	},
	{
		Name: ExecutionToolWorkspacesList,
		Description: "List Execution Workspaces (§2.2) of a target, or all your workspaces when target_id is omitted. " +
			"A workspace is a working area (repository/directory/project) inside one target.",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"target_id": map[string]any{"type": "string", "description": "Optional target id to filter by"}},
		},
	},
	{
		Name: ExecutionToolWorkspacesInspect,
		Description: "Inspect one Execution Workspace: its target, kind, root path and project. Connection settings and " +
			"credentials are never returned.",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"workspace_id": map[string]any{"type": "string", "description": "Workspace id from execution.workspaces.list"}},
			"required":   []string{"workspace_id"},
		},
	},
	{
		Name: ExecutionToolMandateRequest,
		Description: "Request execution mandate (§7) for an external Execution Target — the only way to get access. " +
			"You MUST provide a structured justification (goal, why the built-in environment is not enough, planned " +
			"actions, resources, alternatives) and the exact operations and path limits you need. The request goes to " +
			"the user for approval; no permission is granted without their decision (§7.4) — saved user preferences " +
			"only pre-fill the request card and never grant access by themselves (§6.5). The user may approve as " +
			"requested, modify the constraints (the mandate is then issued narrowed), or reject (§7.2). Use " +
			"action=\"status\" with target_handle to check a pending request. The approved mandate id is your " +
			"target_handle for later calls.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action":             map[string]any{"type": "string", "description": "request (default) or status"},
				"target_handle":      map[string]any{"type": "string", "description": "For action=status: the requested mandate id"},
				"target_id":          map[string]any{"type": "string", "description": "Target to request access to"},
				"workspace_id":       map[string]any{"type": "string", "description": "Optional workspace to limit the mandate to"},
				"operations":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Needed operations: shell.exec, shell.exec.pty (PTY execution, separate permission §4.3), files.read, files.write, files.list, process.terminate, artifact.transfer, ports.forward"},
				"allowed_paths":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Path prefixes the mandate is limited to. Absolute paths are the norm; a leading ~ is accepted and resolved against the target's registered home directory (see host_home in execution.targets.inspect)"},
				"denied_paths":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Path prefixes that stay forbidden"},
				"network_access":     map[string]any{"type": "string", "description": "Network is a separate capability (§11.1): none (default) | restricted | full. Without it port forwarding (ports.forward) is denied"},
				"allowed_hosts":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Egress allowlist (§11.3) for restricted/full: hosts, IP addresses, CIDR networks or wildcard domains like *.example.com. Empty with network_access=restricted denies everything at execution time"},
				"allowed_ports":      map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Egress allowlist (§11.3): destination ports; omitted = any port of an allowed host"},
				"denied_hosts":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Egress denylist (§11.3): always denied hosts/networks (sensitive networks), wins over allowed_hosts even with network_access=full"},
				"expires_in_seconds": map[string]any{"type": "integer", "description": "Requested lifetime; the user may shorten it"},
				"justification":      map[string]any{"type": "object", "description": "Structured justification: goal, why_not_builtin, planned_actions[], resources[], alternatives[]"},
				"restrictions":       map[string]any{"type": "string", "description": "Extra constraints to record with the request"},
			},
		},
	},
	{
		Name: ExecutionToolSessionsOpen,
		Description: "Open a Session (§2.4) to a target within your mandate — establishes and pins the adapter connection " +
			"(e.g. SSH) so follow-up operations reuse it. Optional: operations open a session implicitly. " +
			"The session never widens the mandate and closes on mandate revocation.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target_handle": map[string]any{"type": "string", "description": "Mandate id (target_handle) the session is bound to"},
				"target_id":     map[string]any{"type": "string", "description": "Target id"},
				"workspace_id":  map[string]any{"type": "string", "description": "Workspace id on the target"},
			},
			"required": []string{"target_id"},
		},
	},
	{
		Name: ExecutionToolSessionsClose,
		Description: "Close the Session(s) opened for a mandate (§14.3). Without target_id all sessions of the " +
			"target_handle are closed. Safe to call after revocation — cleanup never needs permissions.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target_handle": map[string]any{"type": "string", "description": "Mandate id (target_handle) whose sessions to close"},
				"target_id":     map[string]any{"type": "string", "description": "Optional: close only this target's session"},
			},
			"required": []string{"target_handle"},
		},
	},
	{
		Name: ExecutionToolExec,
		Description: "Execute a command on an Execution Target (§5.3) — an EXTERNAL machine: a server, VM or container. Always pass target_id and target_handle — the mandate id from execution.mandate.request. " +
			"FOR THE USER'S OWN WORKSTATION (ws-…) DO NOT USE THIS TOOL: call local_shell instead — it is the single shell tool for the user's machine and needs no mandate or target_id. " +
			"Never call both local_shell and execution.exec for the same command — they reach the same machine and the command would run twice. " +
			"If you already have a command running on a target, poll it with execution.status instead of issuing it again. " +
			"Never pass SSH hosts, passwords or keys here — connection details are configured server-side and secrets are never visible to you. " +
			"Command semantics follow the target's shell (§4.4): sh on POSIX targets, PowerShell on windows targets — " +
			"they are NOT interchangeable. pty=true runs the command under a PTY (§4.3) and requires the shell.exec.pty " +
			"operation in your mandate; PTY output is a single merged stream.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target_handle":   map[string]any{"type": "string", "description": "Mandate id (target_handle) for external targets"},
				"target_id":       map[string]any{"type": "string", "description": "External target id; omit for the run's built-in environment"},
				"workspace_id":    map[string]any{"type": "string", "description": "Workspace id on the target"},
				"command":         map[string]any{"type": "string", "description": "Command line to execute (syntax of the target's shell)"},
				"cwd":             map[string]any{"type": "string", "description": "Working directory on the target; must be inside the mandate's allowed paths. On workstation targets a leading ~ resolves to the target's registered home (host_home)"},
				"timeout_seconds": map[string]any{"type": "integer", "description": "Wall-clock cap for this command (default 300, max 600)"},
				"pty":             map[string]any{"type": "boolean", "description": "Run under a PTY (§4.3); requires the shell.exec.pty operation in the mandate and adapter support (ssh yes, windows/desktop-connector no)"},
				"terminal_cols":   map[string]any{"type": "integer", "description": "PTY terminal width in columns (0 → 80); requires pty=true"},
				"terminal_rows":   map[string]any{"type": "integer", "description": "PTY terminal height in rows (0 → 24); requires pty=true"},
			},
			"required": []string{"command"},
		},
	},
	{
		Name: ExecutionToolFilesRead,
		Description: "Read a file from an Execution Target (§10.2). The path must be inside the mandate's allowed paths. " +
			"On workstation targets a leading ~ in the path resolves to the target's registered home directory " +
			"(host_home in execution.targets.inspect).",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target_handle": map[string]any{"type": "string", "description": "Mandate id (target_handle) for external targets"},
				"target_id":     map[string]any{"type": "string", "description": "External target id; omit for the run's built-in environment"},
				"workspace_id":  map[string]any{"type": "string", "description": "Workspace id on the target"},
				"path":          map[string]any{"type": "string", "description": "Absolute path of the file on the target"},
			},
			"required": []string{"path"},
		},
	},
	{
		Name: ExecutionToolFilesWrite,
		Description: "Write a text file on an Execution Target (§10.2). The path must be inside the mandate's allowed " +
			"paths; the write replaces the file content. On workstation targets a leading ~ in the path resolves to " +
			"the target's registered home directory (host_home in execution.targets.inspect).",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target_handle": map[string]any{"type": "string", "description": "Mandate id (target_handle) for external targets"},
				"target_id":     map[string]any{"type": "string", "description": "External target id; omit for the run's built-in environment"},
				"workspace_id":  map[string]any{"type": "string", "description": "Workspace id on the target"},
				"path":          map[string]any{"type": "string", "description": "Absolute path of the file on the target"},
				"content":       map[string]any{"type": "string", "description": "Full file content to write"},
			},
			"required": []string{"path", "content"},
		},
	},
	{
		Name:        ExecutionToolFilesList,
		Description: "List a directory on an Execution Target (§10.2). The path must be inside the mandate's allowed paths. " +
			"On workstation targets a leading ~ in the path resolves to the target's registered home directory " +
			"(host_home in execution.targets.inspect) — never guess a home path from a username.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target_handle": map[string]any{"type": "string", "description": "Mandate id (target_handle) for external targets"},
				"target_id":     map[string]any{"type": "string", "description": "External target id; omit for the run's built-in environment"},
				"workspace_id":  map[string]any{"type": "string", "description": "Workspace id on the target"},
				"path":          map[string]any{"type": "string", "description": "Absolute directory path on the target"},
			},
			"required": []string{"path"},
		},
	},
	{
		Name: ExecutionToolProcessesTerm,
		Description: "Terminate a process on an Execution Target by pid (§8.4). Requires the process.terminate operation " +
			"in your mandate; support depends on the target's adapter.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target_handle": map[string]any{"type": "string", "description": "Mandate id (target_handle) for external targets"},
				"target_id":     map[string]any{"type": "string", "description": "External target id; omit for the run's built-in environment"},
				"workspace_id":  map[string]any{"type": "string", "description": "Workspace id on the target"},
				"pid":           map[string]any{"type": "integer", "description": "Process id on the target"},
			},
			"required": []string{"pid"},
		},
	},
	{
		Name: ExecutionToolArtifactsTransfer,
		Description: "Transfer an artifact to an Execution Target (§10.2): write content (text or base64) to a path on " +
			"the target through the adapter's artifact channel. The destination must be inside the mandate's allowed paths. " +
			"On workstation targets a leading ~ in the path resolves to the target's registered home directory (host_home).",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target_handle":  map[string]any{"type": "string", "description": "Mandate id (target_handle) for external targets"},
				"target_id":      map[string]any{"type": "string", "description": "External target id; omit for the run's built-in environment"},
				"workspace_id":   map[string]any{"type": "string", "description": "Workspace id on the target"},
				"path":           map[string]any{"type": "string", "description": "Destination path on the target"},
				"content":        map[string]any{"type": "string", "description": "Text payload (mutually exclusive with content_base64)"},
				"content_base64": map[string]any{"type": "string", "description": "Base64 payload for binary artifacts"},
			},
			"required": []string{"path"},
		},
	},
	{
		Name: ExecutionToolPortsForward,
		Description: "Open an allowed port-forwarding tunnel to a service inside the target environment (§11.2): a local " +
			"listener on this kernel host proxies connections to remote_host:remote_port through the target's adapter. " +
			"Network is a separate capability (§11.1): the mandate must carry the ports.forward operation AND " +
			"network_access=restricted|full, otherwise the tunnel is denied. The tunnel is bound to the session: " +
			"execution.sessions.close or mandate revocation closes the listener and every connection. State the purpose " +
			"(dev server, test DB, staging app) — it is recorded with the tunnel.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target_handle": map[string]any{"type": "string", "description": "Mandate id (target_handle) for external targets"},
				"target_id":     map[string]any{"type": "string", "description": "External target id (port forwarding targets external environments)"},
				"workspace_id":  map[string]any{"type": "string", "description": "Workspace id on the target"},
				"remote_host":   map[string]any{"type": "string", "description": "Host of the service as seen from the target environment"},
				"remote_port":   map[string]any{"type": "integer", "description": "Remote service port (1-65535)"},
				"local_port":    map[string]any{"type": "integer", "description": "Local port on the kernel host to listen on; omitted or 0 picks a free port (returned in the answer)"},
				"purpose":       map[string]any{"type": "string", "description": "Why the tunnel is needed (§11.2): e.g. 'dev server', 'test database', 'staging app'"},
			},
			"required": []string{"target_id", "remote_host", "remote_port", "purpose"},
		},
	},
}

var executionToolDefsIndex = func() map[string]llm.ToolDef {
	out := make(map[string]llm.ToolDef, len(executionToolDefs))
	for _, def := range executionToolDefs {
		out[def.Name] = def
	}
	return out
}()

// ExecutionToolDefs — модель-видимый набор инструментов исполнения.
func ExecutionToolDefs() []llm.ToolDef {
	return append([]llm.ToolDef(nil), executionToolDefs...)
}

// ---------------------------------------------------------------------------
// Форма вызова (§5.3) и target_handle (§5.4)
// ---------------------------------------------------------------------------

// ExecutionCall — разобранные аргументы вызова инструмента поверхности (§5.3).
type ExecutionCall struct {
	// TargetHandle — id мандата (§5.4): привязан к Run и Mandate, не
	// переиспользуется между Run и умирает вместе с мандатом.
	TargetHandle string
	TargetID     string
	WorkspaceID  string
	// Action — режим execution.mandate.request: request | status.
	Action string
	// Command/Cwd/Timeout — execution.exec.
	Command string
	Cwd     string
	Timeout time.Duration
	// PTY/TermCols/TermRows — исполнение с псевдотерминалом (§4.3): PTY
	// требует операции shell.exec.pty в мандате и поддержки адаптером.
	PTY      bool
	TermCols int
	TermRows int
	// Path/Content — файловые операции и передача артефакта.
	Path    string
	Content string
	// PID — execution.processes.terminate.
	PID int
	// RemoteHost/RemotePort/LocalPort/Purpose — execution.ports.forward (§11.2):
	// туннель к сервису внутри целевой среды; LocalPort 0 — свободный порт.
	RemoteHost string
	RemotePort int
	LocalPort  int
	Purpose    string
	// Запрос полномочий (§7): операции, ограничения, обоснование.
	Operations    []string
	AllowedPaths  []string
	DeniedPaths   []string
	NetworkAccess string
	// AllowedHosts/AllowedPorts/DeniedHosts — egress-политика запроса (§11.3):
	// хранится в Limits мандата под network_policy; осмысленна только вместе с
	// network_access=restricted|full.
	AllowedHosts  []string
	AllowedPorts  []int
	DeniedHosts   []string
	ExpiresIn     time.Duration
	Justification map[string]any
	Restrictions  string
}

// ParseExecutionToolCall разбирает и валидирует аргументы вызова (§5.3).
// Аргументы связи (host/порт/пароль/ключ) не предусмотрены вовсе — агент не
// управляет транспортом подключения (§9.1, §20.5).
func ParseExecutionToolCall(name string, args map[string]any) (ExecutionCall, error) {
	var form ExecutionCall
	if !IsExecutionTool(name) {
		return form, fmt.Errorf("unknown execution tool %q", name)
	}
	form.TargetHandle = executionArgString(args, "target_handle")
	form.TargetID = executionArgString(args, "target_id")
	form.WorkspaceID = executionArgString(args, "workspace_id")
	form.Action = executionArgString(args, "action")
	switch name {
	case ExecutionToolTargetsInspect, ExecutionToolTargetsCaps:
		if form.TargetID == "" {
			return form, errors.New("target_id is required")
		}
	case ExecutionToolWorkspacesInspect:
		if executionArgString(args, "workspace_id") == "" {
			return form, errors.New("workspace_id is required")
		}
	case ExecutionToolMandateRequest:
		if err := parseMandateRequestArgs(args, &form); err != nil {
			return form, err
		}
	case ExecutionToolSessionsOpen:
		if form.TargetID == "" {
			return form, errors.New("target_id is required")
		}
	case ExecutionToolSessionsClose:
		if form.TargetHandle == "" {
			return form, errors.New("target_handle is required")
		}
	case ExecutionToolExec:
		form.Command = strings.TrimSpace(executionArgString(args, "command"))
		if form.Command == "" {
			return form, errors.New("command is required")
		}
		form.Cwd = executionArgString(args, "cwd")
		timeout, err := executionArgSeconds(args, "timeout_seconds")
		if err != nil {
			return form, err
		}
		form.Timeout = timeout
		if err := parsePTYArgs(args, &form); err != nil {
			return form, err
		}
	case ExecutionToolFilesRead, ExecutionToolFilesList:
		form.Path = executionArgString(args, "path")
		if form.Path == "" {
			return form, errors.New("path is required")
		}
	case ExecutionToolFilesWrite:
		form.Path = executionArgString(args, "path")
		if form.Path == "" {
			return form, errors.New("path is required")
		}
		if args["content"] == nil && args["content_base64"] == nil {
			return form, errors.New("content is required")
		}
		content, err := executionArgContent(args, false)
		if err != nil {
			return form, err
		}
		form.Content = content
	case ExecutionToolProcessesTerm:
		pid, ok := executionArgInt(args, "pid")
		if !ok || pid <= 0 {
			return form, errors.New("pid must be a positive integer")
		}
		form.PID = pid
	case ExecutionToolArtifactsTransfer:
		form.Path = executionArgString(args, "path")
		if form.Path == "" {
			return form, errors.New("path is required")
		}
		content, err := executionArgContent(args, true)
		if err != nil {
			return form, err
		}
		form.Content = content
	case ExecutionToolPortsForward:
		if err := parsePortsForwardArgs(args, &form); err != nil {
			return form, err
		}
	}
	return form, nil
}

// parsePTYArgs — форма PTY-режима execution.exec (§4.3): явный флаг pty и
// опциональные размеры терминала. Размеры без pty — ошибка формы, чтобы
// намерение не терялось молча.
func parsePTYArgs(args map[string]any, form *ExecutionCall) error {
	pty, err := executionArgBool(args, "pty")
	if err != nil {
		return err
	}
	form.PTY = pty
	cols, err := executionArgTerminalSize(args, "terminal_cols")
	if err != nil {
		return err
	}
	rows, err := executionArgTerminalSize(args, "terminal_rows")
	if err != nil {
		return err
	}
	form.TermCols, form.TermRows = cols, rows
	if !form.PTY && (cols > 0 || rows > 0) {
		return errors.New("terminal_cols/terminal_rows require pty=true")
	}
	return nil
}

// executionArgTerminalSize — размер терминала PTY: 0 — значение по умолчанию.
func executionArgTerminalSize(args map[string]any, key string) (int, error) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return 0, nil
	}
	value, ok := executionArgInt(args, key)
	if !ok {
		return 0, fmt.Errorf("%s must be an integer", key)
	}
	if value < 0 || value > 1000 {
		return 0, fmt.Errorf("%s must be between 0 and 1000", key)
	}
	return value, nil
}

func executionArgBool(args map[string]any, key string) (bool, error) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return false, nil
	}
	value, ok := raw.(bool)
	if !ok {
		return false, fmt.Errorf("%s must be a boolean", key)
	}
	return value, nil
}

// parsePortsForwardArgs — форма execution.ports.forward (§11.2): явное
// назначение (purpose), удалённый адрес и опциональный локальный порт.
// Аргументов связи (SSH host/порта) здесь нет и не будет (§9.1, §20.5).
func parsePortsForwardArgs(args map[string]any, form *ExecutionCall) error {
	form.RemoteHost = executionArgString(args, "remote_host")
	if form.RemoteHost == "" {
		return errors.New("remote_host is required")
	}
	if strings.ContainsAny(form.RemoteHost, "/ \t") || strings.ContainsRune(form.RemoteHost, 0) {
		return errors.New("remote_host is not a valid host name")
	}
	port, ok := executionArgInt(args, "remote_port")
	if !ok || port <= 0 || port > 65535 {
		return errors.New("remote_port must be an integer between 1 and 65535")
	}
	form.RemotePort = port
	if raw, ok := args["local_port"]; ok && raw != nil {
		local, ok := executionArgInt(args, "local_port")
		if !ok || local < 0 || local > 65535 {
			return errors.New("local_port must be an integer between 0 and 65535")
		}
		form.LocalPort = local
	}
	form.Purpose = executionArgString(args, "purpose")
	if form.Purpose == "" {
		return errors.New("purpose is required: port forwarding must state its purpose (section 11.2)")
	}
	return nil
}

func parseMandateRequestArgs(args map[string]any, form *ExecutionCall) error {
	switch form.Action {
	case "":
		form.Action = "request"
	case "request", "status":
	default:
		return fmt.Errorf("unknown action %q: expected request or status", form.Action)
	}
	if form.Action == "status" {
		if form.TargetHandle == "" {
			return errors.New("target_handle is required for action=status")
		}
		return nil
	}
	if form.TargetID == "" {
		return errors.New("target_id is required")
	}
	ops := executionArgStringList(args, "operations")
	if len(ops) == 0 {
		return errors.New("operations must list at least one operation")
	}
	known := map[string]bool{}
	for _, name := range executionToolOperations {
		known[name] = true
	}
	for _, op := range ops {
		if !known[op] {
			return fmt.Errorf("unknown operation %q: expected one of %s", op, strings.Join(executionToolOperations, ", "))
		}
	}
	form.Operations = ops
	form.AllowedPaths = executionArgStringList(args, "allowed_paths")
	form.DeniedPaths = executionArgStringList(args, "denied_paths")
	// Сетевой доступ — отдельная возможность (§11.1): только явные значения,
	// без него порт-форвардинг остаётся запрещённым (§11.3).
	switch network := executionArgString(args, "network_access"); network {
	case "", "none":
		form.NetworkAccess = ""
	case "restricted", "full":
		form.NetworkAccess = network
	default:
		return errors.New("network_access must be 'none', 'restricted' or 'full'")
	}
	// Egress-ограничения (§11.3): allowlist хостов/портов и запреты.
	form.AllowedHosts = executionArgStringList(args, "allowed_hosts")
	form.AllowedPorts = executionArgIntList(args, "allowed_ports")
	form.DeniedHosts = executionArgStringList(args, "denied_hosts")
	if form.NetworkAccess == "" && (len(form.AllowedHosts) > 0 || len(form.AllowedPorts) > 0) {
		return errors.New("allowed_hosts/allowed_ports require network_access=restricted or full (§11.3)")
	}
	if form.NetworkAccess == "restricted" && len(form.AllowedHosts) == 0 {
		// §11.3: restricted = ограниченный доступ — только явно перечисленные
		// адреса; пустой allowlist на исполнении ничего не разрешает (deny-all),
		// поэтому запрос без перечня сразу бессмыслен.
		return errors.New("network_access=restricted requires allowed_hosts (§11.3): list the permitted hosts, e.g. [\"db.internal\", \"*.example.com\"]")
	}
	expires, err := executionArgSeconds(args, "expires_in_seconds")
	if err != nil {
		return err
	}
	form.ExpiresIn = expires
	justification, ok := args["justification"].(map[string]any)
	if !ok {
		return errors.New("justification is required (goal, why_not_builtin, planned_actions, resources, alternatives)")
	}
	if strings.TrimSpace(executionArgString(justification, "goal")) == "" {
		return errors.New("justification.goal is required")
	}
	if strings.TrimSpace(executionArgString(justification, "why_not_builtin")) == "" {
		return errors.New("justification.why_not_builtin is required")
	}
	form.Justification = justification
	form.Restrictions = executionArgString(args, "restrictions")
	return nil
}

// executionArgContent — payload вызова: текст или base64 (артефакты).
func executionArgContent(args map[string]any, allowBase64 bool) (string, error) {
	raw := executionArgString(args, "content")
	encoded := executionArgString(args, "content_base64")
	if raw != "" && encoded != "" {
		return "", errors.New("provide either content or content_base64, not both")
	}
	if encoded != "" {
		if !allowBase64 {
			return "", errors.New("content_base64 is not supported here")
		}
		// Детали ошибки декодирования намеренно опускаются: данные аргументов
		// не должны протекать в сообщения об ошибках (§9.1).
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return "", errors.New("content_base64 is not valid base64")
		}
		return string(decoded), nil
	}
	return raw, nil
}

func executionArgString(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return strings.TrimSpace(value)
}

func executionArgStringList(args map[string]any, key string) []string {
	raw, ok := args[key]
	if !ok || raw == nil {
		return nil
	}
	switch list := raw.(type) {
	case []string:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			text, ok := item.(string)
			if !ok {
				continue
			}
			if text = strings.TrimSpace(text); text != "" {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

func executionArgInt(args map[string]any, key string) (int, bool) {
	switch value := args[key].(type) {
	case int:
		return value, true
	case int64:
		return int(value), true
	case float64:
		return int(value), true
	default:
		return 0, false
	}
}

// executionArgIntList — список положительных портов из аргумента формы
// (числа и строки «5432»); невалидные значения отбрасываются.
func executionArgIntList(args map[string]any, key string) []int {
	raw, ok := args[key]
	if !ok || raw == nil {
		return nil
	}
	out := []int{}
	add := func(item any) {
		switch value := item.(type) {
		case int:
			if value > 0 && value <= 65535 {
				out = append(out, value)
			}
		case int64:
			if value > 0 && value <= 65535 {
				out = append(out, int(value))
			}
		case float64:
			if value > 0 && value <= 65535 {
				out = append(out, int(value))
			}
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && n > 0 && n <= 65535 {
				out = append(out, n)
			}
		}
	}
	switch list := raw.(type) {
	case []any:
		for _, item := range list {
			add(item)
		}
	case []int:
		for _, item := range list {
			add(item)
		}
	case []string:
		for _, item := range list {
			add(item)
		}
	}
	return out
}

func executionArgSeconds(args map[string]any, key string) (time.Duration, error) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return 0, nil
	}
	seconds, ok := executionArgInt(args, key)
	if !ok {
		return 0, fmt.Errorf("%s must be an integer", key)
	}
	if seconds < 0 {
		return 0, fmt.Errorf("%s must not be negative", key)
	}
	if seconds > 3600 {
		return 0, fmt.Errorf("%s must not exceed 3600", key)
	}
	return time.Duration(seconds) * time.Second, nil
}

// ExecutionMandateLookup — чтение мандата для проверки target_handle (§5.4).
type ExecutionMandateLookup interface {
	GetMandate(ctx context.Context, id string) (workspace.Mandate, error)
}

// ExecutionHandleCheck — контекст проверки target_handle.
type ExecutionHandleCheck struct {
	UserID      string
	RunID       string
	TargetID    string
	WorkspaceID string
	// Operation/Path — проверяемая операция (§8.2); пустая операция проверяет
	// только действительность и привязки мандата.
	Operation string
	Path      string
	// Host/Port — адрес назначения сетевой операции (§11.2 port forwarding):
	// с ними перепроверяется egress-политика мандата (§11.3).
	Host string
	Port int
	Now  time.Time
}

// CheckExecutionHandle — проверка target_handle (§5.4): handle = id мандата,
// привязанного к Run и Mandate. Чужой пользователь/чужой Run/чужая среда или
// операция вне мандата — отказ (fail-closed, §8.2). Пустой handle операции не
// связывает: авторизацию такой операции целиком несёт единый контур
// (authorizeExecutionOperation, §8.2).
func CheckExecutionHandle(
	ctx context.Context,
	lookup ExecutionMandateLookup,
	handle string,
	check ExecutionHandleCheck,
) (workspace.Mandate, error) {
	if handle == "" {
		return workspace.Mandate{}, nil
	}
	if lookup == nil {
		return workspace.Mandate{}, errors.New("mandate storage is not available")
	}
	mandate, err := lookup.GetMandate(ctx, handle)
	if err != nil {
		return workspace.Mandate{}, fmt.Errorf("unknown target_handle %q", handle)
	}
	if mandate.UserID != "" && check.UserID != "" && mandate.UserID != check.UserID {
		return workspace.Mandate{}, errors.New("target_handle belongs to another user")
	}
	if mandate.RunID != "" && check.RunID != "" && mandate.RunID != check.RunID {
		return workspace.Mandate{}, errors.New("target_handle belongs to another run")
	}
	now := check.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	verdict := workspace.CheckMandate(mandate, workspace.MandateCheck{
		RunID:       check.RunID,
		TargetID:    check.TargetID,
		WorkspaceID: check.WorkspaceID,
		Operation:   check.Operation,
		Path:        check.Path,
		Host:        check.Host,
		Port:        check.Port,
		Now:         now,
	})
	if verdict.Outcome == workspace.MandateDeny {
		return workspace.Mandate{}, fmt.Errorf("access denied by mandate: %s", verdict.Reason)
	}
	return mandate, nil
}
