package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/internal/httpx"
	"github.com/temporality-project/temporality/kernel/cost"
	"github.com/temporality-project/temporality/kernel/harness"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/kernel/mcpclient"
	"github.com/temporality-project/temporality/kernel/sandbox"
	"github.com/temporality-project/temporality/kernel/storage"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/skills"
	"github.com/temporality-project/temporality/workspace"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
)

type EventOutbox interface {
	Enqueue(context.Context, observation.Event) error
}

// SandboxRunner is the sandbox contract the kernel depends on: resolving a
// workspace against the configured root and executing commands inside it.
// It exists so failure-injection drills can fake the runner in tests.
type SandboxRunner interface {
	SandboxRoot() string
	// DefaultImage is the runner's installation-default image (digest-pinned) —
	// empty when only a root is configured. The per-run profile image wins
	// inside Execute; this is the capability probe for "can this installation
	// run commands at all" (sandboxRunCapable). Named DefaultImage, not Image:
	// the docker runner's own field is called Image.
	DefaultImage() string
	ResolveWorkspace(path string) (string, error)
	Execute(context.Context, sandbox.Request) (sandbox.Result, error)
	// RunScratchDir maps a "<project>/<run>" scratch key onto the host
	// directory run_command mounts at /scratch (run-scoped scratch). The file
	// tools use it to resolve /scratch/… paths without a container.
	RunScratchDir(key string) string
	// OperationState probes a background operation (docs/agent-async-operations.md).
	// Used by the attach-on-retry path when a worker died mid-command.
	OperationState(scratchKey, operationID string) (sandbox.OperationState, error)
	// KillOperation terminates a background operation's process tree inside
	// the run container (the kill_operation tool).
	KillOperation(scratchKey, operationID string) (bool, error)
}

// sandboxConfigured reports whether a sandbox runner actually backs the
// host-side sandbox surface: activities.Sandbox may be a swappable wrapper
// installed before any image exists (first-run onboarding adds one later), so
// a plain nil check is not enough — an empty root means the same as no runner.
// The ROOT is what file tools, workspaces and scratch live under; whether
// there is something to EXECUTE in is the separate, run-aware question below.
func sandboxConfigured(r SandboxRunner) bool {
	return r != nil && r.SandboxRoot() != ""
}

// sandboxRunCapable reports whether run_command can actually execute for this
// run (docs/sandbox-profiles.md §3.3). The question is answered from the
// run's OWN sandbox, never from an ephemeral installation default:
//
//   - a run with an assigned profile (spec != nil) is always capable — a
//     built image executes in it, a disabled or unbuilt one fails the call
//     with the explicit error that names the fix (§4.3: never silently hide
//     the tool, never silently substitute another toolchain);
//   - a run without a profile needs the installation-default image.
//
// The root must exist in both cases — workspaces, scratch and the container
// mounts live under it. This fixes the skip-onboarding trap: the gates used
// to look only at the installation default image, so run_command vanished for
// everyone who passed on the onboarding step, however many profiles they
// built later on the Sandbox page — although the agent always starts in its
// own, concrete sandbox.
func sandboxRunCapable(r SandboxRunner, spec *SandboxSpec) bool {
	if !sandboxConfigured(r) {
		return false // no root — workspaces have nowhere to live
	}
	if spec != nil {
		return true // assigned profile: advertise the tool, fail explicitly
	}
	return r.DefaultImage() != ""
}

type Activities struct {
	Events          EventOutbox
	Model           *llm.Client
	QueueMatrixFile func(ctx context.Context, thread MatrixHumanThread, sender, operationID string, file OutboundFile) error
	// QueueMatrixNotice ставит однократное уведомление (notify_human) в
	// очередь исходящих треда: доставка переживает перезапуск Kernel, а
	// подтверждение Matrix регистрирует тред как разговор, чтобы ответ в
	// нём резолвился вместо отказа «тред не зарегистрирован». Injected by main.
	QueueMatrixNotice func(ctx context.Context, thread MatrixHumanThread, request NotifyChannelRequest, sender, body, txnID string) error
	// JudgeModel resolves the installation's supervisor/judge model — the
	// fallback for background quality work (skill builder, area normalization)
	// when the run/project carries no default model.
	JudgeModel func(ctx context.Context) (*llm.Client, error)
	// HarnessModel resolves an installation model ROLE (docs/harness-settings.md):
	// compaction, title and extraction each have a settings slot in the
	// supervisor panel; an empty slot falls back to the judge model and the
	// caller's own cascade. Injected by main.
	HarnessModel func(ctx context.Context, role harness.ModelRole) (*llm.Client, error)
	// EvalModel resolves the model that answers agent-evaluation cases when
	// the env gateway (Model) is absent: the same chain the draft wizards use
	// (configured judge model, then the first chat-capable provider model),
	// injected by main. Fresh installs configured purely through onboarding
	// have no env gateway — without this resolver every gate run would abort
	// before executing a single case (gate_run_aborted).
	EvalModel func(ctx context.Context) (*llm.Client, error)
	// UsageReport resolves the consumption aggregates behind usage_report
	// (self-monitoring, docs/usage-report.md): tokens, cost and human
	// attention per org unit, employee, project, saga, model or provider.
	// Injected by main from the cost API; nil disables the tool.
	UsageReport func(ctx context.Context, q cost.UsageQuery) (cost.UsageReport, error)
	HTTP        *http.Client
	// TemporalityURL is the journal base URL (observations, hints, events).
	TemporalityURL string
	// WorkspaceURL is the base URL of the kernel's own workspace API
	// (skills, triggers, projects). Agent tools that read or write workspace
	// entities must call this, not the journal.
	WorkspaceURL string
	// WorkspaceToken authenticates loopback calls against the kernel's own
	// workspace API when the kernel gate is enabled. It is a startup-random
	// internal credential injected in main, never exposed via config.
	WorkspaceToken string
	// APIToken authenticates direct journal calls (hints, knowledge lookup)
	// when the journal requires bearer auth; it mirrors TEMPORALITY_API_TOKEN
	// used by the event outbox publisher.
	APIToken string
	MCP      *mcpclient.Registry
	// MCPReload re-runs the workspace MCP server reconcile on demand
	// (wired in main to loadMCPServers' apply): PrepareRun calls it once when
	// a requested server has no discovered tools — a boot race or a transient
	// outage must not silently scar the run's tool schema.
	MCPReload func()
	SourceID  string
	Sandbox   SandboxRunner
	// LocalExec — мост к локальному исполнению пользователя (§5.2 плана UX):
	// инструменты local_* исполняются на узле машины пользователя, а не в
	// песочнице. nil → инструменты не предлагаются модели (optional; injected
	// by main — как и остальные поверхности Activities).
	LocalExec LocalExecutor
	// RemoteExec — мост к внешним Execution Target (Unified Execution §5.2):
	// инструменты execution.* проходят через единый контур диспетчеризации и
	// полномочий gateway (remoteexec.go). nil → инструменты не предлагаются
	// модели (optional; injected by main — как и остальные поверхности).
	RemoteExec RemoteExecutor
	// Authorizer — единый контур полномочий (Unified Execution §8): операции
	// исполнения среды авторизуются мандатом ДО запуска (§20.10).
	Authorizer ExecutionAuthorizer
	// Secrets resolves agent-granted secret names into values at the execution
	// boundary; nil disables secret injection (tests, env-only setups).
	Secrets *SecretBroker
	// Behavior guard state (docs/agent-behavior-monitoring.md): per-run dedupe
	// and the case cap, so one run cannot flood the supervisor queue.
	guardMu    sync.Mutex
	guardState map[string]*behaviorGuardState
	// Layer-2 danger corpus vectors (lazy, embedded once) and the embed
	// function the guard uses; nil embedder disables the layer.
	corpusOnce    sync.Once
	corpusVectors [][]float32
	Embedder      func(context.Context, []string) ([][]float32, error)
	// NetworkAccess mirrors the run's network capability: web tools register
	// only when the agent is allowed to reach the internet (PrepareRun).
	NetworkAccess bool
	// SearXNGURL is the base URL of the self-hosted SearXNG instance backing
	// the web_search tool; empty disables the tool.
	SearXNGURL string
	// WebFetchAllowPrivate permits web_fetch to reach private/loopback targets
	// (e.g. an internal docs server); off by default — SSRF guard stays strict.
	WebFetchAllowPrivate bool
	// WebSearchPerMin caps web_search calls per minute for the whole kernel
	// process (0 disables the cap). One SearXNG query fans out into dozens of
	// engine requests and search engines ban the server IP, so the budget is
	// global, not per run or per project.
	WebSearchPerMin int
	// searchLimiter materializes WebSearchPerMin lazily so directly-constructed
	// Activities (tests) need no init step.
	searchLimiterOnce sync.Once
	searchLimiter     *webSearchLimiter
	// BrowserCDPURL is the base URL of the CDP-compatible headless browser
	// backing the browser tool (Lightpanda by default); empty disables the
	// tool. The endpoint is operator-configured like SearXNG, so the SSRF
	// guard does not apply — the browser container sits on an isolated
	// network without access to internal services.
	BrowserCDPURL string
	// BrowserPerMin caps browser actions per minute for the whole kernel
	// process (0 means the default of 60; a negative value disables the cap).
	BrowserPerMin int
	// browserOnce materializes the engine and the action budget lazily.
	browserOnce    sync.Once
	browser        *browserEngine
	browserLimiter *webSearchLimiter
	// browserTabs tracks one tab per run; idle tabs are swept on every call.
	browserTabsMu sync.Mutex
	browserTabs   map[string]*browserTab
	// browserHelp tracks runs with an open browser-help handoff window — the
	// agent asked the human to work in its tab (captcha, login wall).
	browserHelp browserHelpRegistry
	// Tokens is the ephemeral live-token bus feeding the /runs/{id}/tokens SSE
	// endpoint; nil disables streaming (tests run the blocking path).
	Tokens *TokenBus
	// Console is the ephemeral run_command output registry feeding
	// /v1/agent/console/{operationID} (v2-consolidated.md §6); nil disables
	// the live stream and the registry — a test constructing Activities for
	// other tools must not pay for console bookkeeping.
	Console *Console
	// providerCacheMu + providerCache hold recent model→provider resolutions
	// (see modelConfigFor). call_model fires every turn; providers change
	// rarely — a short TTL keeps the hot path free of workspace round trips.
	providerCacheMu sync.Mutex
	providerCache   map[string]providerCacheEntry
	// supervisorMu + supervisor cache the panel settings (vision model) for
	// the vision routing decision; TTL keeps operator edits near-real-time.
	supervisorMu    sync.Mutex
	supervisorCache supervisorSettingsCache
	// artifactCacheMu + artifactCache memoize url-provider bodies fetched by
	// artifact_read (docs/artifact-registry.md §10, phase 2): egress lives at
	// the kernel — the sandbox never dials out — and the TTL keeps repeated
	// reads of one external document from hammering the corporate system.
	artifactCacheMu sync.Mutex
	artifactCache   map[string]cachedArtifact
	// ChannelSettings loads the admin-editable channel settings overlay
	// (workspace channel_transport row: per-channel payload + UI URL). Nil —
	// or a load error — degrades to the KERNEL_CHANNEL__* environment
	// variables, preserving env-only deployments.
	ChannelSettings func(context.Context) (ChannelSettings, error)
	// OperationsWindow bounds how far back the uncertain-operations listing
	// scans the journal (TEMPORALITY_OPERATIONS_WINDOW, default 7d). Zero falls
	// back to the default at call time so directly-constructed Activities
	// (tests) need no init step.
	OperationsWindow time.Duration
	// OnOperationsWindowNarrowed, when set, is called when the uncertain-
	// operations scan narrowed its window because even the NEWEST slice of the
	// configured window overflows the pagination cap — the global listing (the
	// supervisor reconcile pass reads it with an empty project) on a busy
	// installation. Silent narrowing used to be the oldest-prefix cap instead,
	// which hid every fresh wall from the reconcile pass while the per-project
	// listings kept working (the December 2026 silent triage outage). Wired to
	// a warn log in main so degradation stays visible in operations.
	OnOperationsWindowNarrowed func(project string, floor time.Time)
	// secretIssuedMu + secretIssued dedupe secret.issued per run: every
	// run_command with a granted secret re-resolves it at the execution
	// boundary (the agent never holds values), so without the gate each
	// command journals another "issued" event and six git calls read as six
	// grants. Denials stay per-call — a retry after a mid-run admin grant is
	// a real, actionable change.
	secretIssuedMu sync.Mutex
	secretIssued   map[string]time.Time
	// skillEmbedCache memoizes per-skill passage vectors (keyed by skill id,
	// invalidated on version change) so skill_search's semantic tier does not
	// re-embed the registry on every query.
	skillEmbedMu    sync.Mutex
	skillEmbedCache map[string]skillEmbedEntry
}

// skillEmbedEntry pairs a cached passage vector with the skill version it
// was computed from.
type skillEmbedEntry struct {
	version string
	vec     []float32
}

// providerCacheEntry is one cached model-config resolution; ok=false is the
// cached negative "no provider serves this model" answer.
type providerCacheEntry struct {
	config     llm.Config
	providerID string
	// providerName is the human label of the serving provider — the route
	// markers and failure messages show it instead of the opaque id.
	providerName string
	ok           bool
	fetchedAt    time.Time
}

// evictModelConfig drops the cached routing decision for project|model: a
// 401/403 from a routed provider means the cached credential may be stale
// (rotated key, replaced secret) — the retry ladder re-resolves instead of
// serving the stale key until the TTL runs out.
func (a *Activities) evictModelConfig(project, model string) {
	a.providerCacheMu.Lock()
	delete(a.providerCache, project+"|"+model)
	a.providerCacheMu.Unlock()
}

// providerCacheTTL bounds how stale a resolution may be: long enough to keep
// the per-turn hot path cheap, short enough that a provider edit applies to
// running agents within a minute.
const providerCacheTTL = 60 * time.Second

// supervisorCacheTTL bounds how stale the supervisor panel values (vision
// model, HAB coefficients) may be in the kernel's hot path: an operator edit
// applies within a minute.
const supervisorCacheTTL = 60 * time.Second

type supervisorSettingsCache struct {
	visionModel    string
	embeddingModel string
	fetchedAt      time.Time
}

func NewActivities(events EventOutbox) (*Activities, error) {
	// Boot tolerates a missing default model (clean install configuring
	// providers through onboarding): runs that need the default fail at call
	// time with an actionable error instead of taking the kernel down.
	config, err := llm.OptionalConfigFromEnv()
	if err != nil {
		return nil, err
	}
	var model *llm.Client
	if config.BaseURL != "" && config.Model != "" {
		model = llm.New(config)
	}
	registry := mcpclient.NewRegistry()
	legacy, err := mcpclient.FromEnv(context.Background())
	if err != nil {
		return nil, err
	}
	if legacy != nil {
		registry.AdoptLegacy(legacy)
	}
	sandboxRunner, err := sandbox.NewFromEnv()
	if err != nil {
		return nil, err
	}
	// The swappable wrapper lets first-run onboarding install a runner (built
	// and pinned through POST /v1/setup/sandbox/build) after startup; with no
	// image configured it stays transparently inert — sandboxConfigured checks
	// the root, not the wrapper.
	activities := &Activities{Events: events, Model: model, HTTP: &http.Client{Timeout: config.Timeout, Transport: httpx.SharedTransport()}, TemporalityURL: strings.TrimRight(env("TEMPORALITY_URL", "http://localhost:8080"), "/"), WorkspaceURL: strings.TrimRight(env("KERNEL_WORKSPACE_URL", "http://localhost:8090"), "/"), APIToken: strings.TrimSpace(os.Getenv("TEMPORALITY_API_TOKEN")), MCP: registry, SourceID: env("KERNEL_SOURCE_ID", "temporality-agent-kernel"), Sandbox: sandbox.NewSwappable(sandboxRunner)}
	// The operations listing window keeps journal scans bounded (see
	// reconcile.go defaultOperationsWindow); a bad value must fail loudly at
	// boot instead of silently unbounding the scan.
	if raw := strings.TrimSpace(os.Getenv("TEMPORALITY_OPERATIONS_WINDOW")); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			return nil, fmt.Errorf("TEMPORALITY_OPERATIONS_WINDOW must be a positive duration (e.g. 168h), got %q", raw)
		}
		activities.OperationsWindow = parsed
	}
	return activities, nil
}

// Sandbox returns the swappable sandbox runner so the control plane can
// replace it at runtime (onboarding build endpoint).
func (a *Activities) SandboxSwappable() *sandbox.Swappable {
	if s, ok := a.Sandbox.(*sandbox.Swappable); ok {
		return s
	}
	return nil
}

// ToolDefs is the run-less listing (installation-default capability for
// run_command, root for the file tools) — global listings have no agent and
// therefore no assigned profile.
func (a *Activities) ToolDefs() []llm.ToolDef {
	return a.ToolDefsFor(nil, nil)
}

// runCommandTool is the sandbox execution surface. /workspace is the
// project's persistent storage shared across agents, runs and sessions
// (PrepareRun), so the description is the contract that tells models what
// survives there and what does not.
var runCommandTool = llm.ToolDef{
	Name:        "run_command",
	Description: "Run a command in an isolated sandbox container. The working directory is /workspace — persistent storage shared by all agents and runs of this project: files saved there survive across sessions and it may already contain files from earlier work, so treat them as shared and do not remove what you did not create. /scratch is per-run scratch: files written there survive between the commands of this run and are wiped after the run — use it for multi-step file preparation and temp data; /tmp is ephemeral and disappears between calls. /cache persists toolchain caches across runs. Network access depends on agent configuration. Provide argv as an array.",
	Parameters:  map[string]any{"type": "object", "properties": map[string]any{"command": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, "timeout_sec": map[string]any{"type": "integer", "description": "Wall-clock cap for this command. Default 300. Foreground ceiling: 900 (15 min). With background: true the budget stretches: default 900, ceiling 3600 (1 hour) — long installs, builds and test suites belong in the background, pass timeout_sec up to 3600 instead of splitting or retrying them"}, "background": map[string]any{"type": "boolean", "description": "Run detached: the tool returns immediately with an operation id and the real result (exit code + output tail) arrives later as an automatic follow-up message. Use for long installs/builds/suites — keep working after starting one; you will be notified; kill_operation cancels it. A detached command may run up to 3600 s (1 hour) — pass timeout_sec explicitly when you expect more than 15 minutes"}}, "required": []string{"command"}},
}

// killOperationTool cancels a background operation (docs/agent-async-operations.md).
var killOperationTool = llm.ToolDef{
	Name:        "kill_operation",
	Description: "Terminate one of this run's background operations (a command started with run_command background=true). The completion notification will report its final state. Use when a long operation is no longer needed or blocks your plan.",
	Parameters:  map[string]any{"type": "object", "properties": map[string]any{"operation_id": map[string]any{"type": "string", "description": "The operation id the background start returned"}}, "required": []string{"operation_id"}},
}

// sandboxToolDefs is the sandbox execution surface — one list shared by
// BuiltinToolDefs and ToolDefsFor, so a tool can never drift out of the
// model-visible set the way kill_operation once did: callable in every run
// but advertised in none, because ToolDefsFor simply forgot it.
//
// spec is the run's resolved sandbox profile (nil outside a run context).
// run_command/kill_operation follow the run's own capability
// (sandboxRunCapable — profile first, installation default second); the
// native file tools need only the root: they edit the workspace on the host
// and never start a container.
func (a *Activities) sandboxToolDefs(spec *SandboxSpec) []llm.ToolDef {
	var defs []llm.ToolDef
	if sandboxRunCapable(a.Sandbox, spec) {
		defs = append(defs, runCommandTool, killOperationTool)
	}
	if sandboxConfigured(a.Sandbox) {
		defs = append(defs, fileToolDefs...)
	}
	// Локальные инструменты (§5.2) входят в тот же общий набор: инструмент не
	// может «выпасть» из модель-видимого списка, оставаясь вызываемым. Они не
	// зависят от песочницы — исполняются на узле пользователя.
	if a.LocalExec != nil {
		defs = append(defs, localExecToolDefs...)
	}
	// Единая поверхность исполнения (§5.2): внешние Execution Target через
	// RemoteExecutor — тот же контур мандатов и диспетчеризации, что и у
	// моста локального исполнения.
	if a.RemoteExec != nil {
		defs = append(defs, executionToolDefs...)
	}
	return defs
}

// BuiltinToolDefs returns kernel tools plus the sandbox surface (run_command
// and the native file tools, when a sandbox backs them) — the tool set
// independent of any MCP server. No run context: run_command advertises on
// the installation-default image, file tools on the root.
func (a *Activities) BuiltinToolDefs() []llm.ToolDef {
	return append(KernelTools(), a.sandboxToolDefs(nil)...)
}

// ToolDefsFor returns configured MCP tools for the given servers plus the
// sandbox surface (run_command, kill_operation, file tools). An empty server
// list keeps the legacy env server only. spec is the run's resolved sandbox
// profile — the per-run capability source for run_command (PrepareRun); nil
// keeps the installation-default behavior of the global listings.
func (a *Activities) ToolDefsFor(servers []string, spec *SandboxSpec) []llm.ToolDef {
	return append(a.MCP.ToolDefsFor(servers), a.sandboxToolDefs(spec)...)
}

// withoutExternalExecutionTools убирает из схемы тулы внешнего исполнения
// (execution.* — стенды, мост локального исполнения): они предлагаются только
// ранам с явной задачей на внешнее исполнение (RunInput.ExternalExecution).
func withoutExternalExecutionTools(defs []llm.ToolDef) []llm.ToolDef {
	out := make([]llm.ToolDef, 0, len(defs))
	for _, def := range defs {
		if IsExecutionTool(def.Name) || def.Name == "local_shell" {
			continue
		}
		out = append(out, def)
	}
	return out
}

func (a *Activities) ApprovalTools() []string {
	return a.ApprovalToolsFor(nil)
}

func (a *Activities) ApprovalToolsFor(servers []string) []string {
	return a.MCP.ApprovalToolsFor(servers)
}

// resolveActorIdentity turns the run's actor id into the interlocutor's name
// and role for the conversation context. Non-user actors (triggers, agent
// ids) resolve to nothing — the prompt then carries no identity block
// instead of a wrong one.
func (a *Activities) resolveActorIdentity(actorID string) (string, string, error) {
	body, status, err := a.workspaceDo(context.Background(), http.MethodGet,
		fmt.Sprintf("%s/v1/workspace/users/%s", a.WorkspaceURL, url.PathEscape(actorID)), nil)
	if err != nil {
		return "", "", err
	}
	if status == http.StatusNotFound {
		return "", "", nil // not a workspace user — no identity to show
	}
	if status >= 400 {
		return "", "", fmt.Errorf("user lookup failed (HTTP %d)", status)
	}
	var user struct {
		Name string `json:"name"`
		Role string `json:"role"`
	}
	if err := json.Unmarshal([]byte(body), &user); err != nil {
		return "", "", err
	}
	return strings.TrimSpace(user.Name), strings.TrimSpace(user.Role), nil
}

// handleUserInfo — сведения о пользователе (docs/user-attributes.md): id, имя,
// email, должность и атрибуты профиля (git-идентичность и произвольные поля).
// По умолчанию — инициатор рана. Токены и пароли в ответ не попадают.
func (a *Activities) handleUserInfo(ctx context.Context, request ToolRequest) (ToolResult, error) {
	userID, _ := request.Arguments["user_id"].(string)
	userID = strings.TrimSpace(userID)
	if userID == "" {
		userID = strings.TrimSpace(request.ActorID)
	}
	if userID == "" {
		return ToolResult{Content: "error: user_id is required — this run has no user initiator"}, nil
	}
	body, status, err := a.workspaceDo(ctx, http.MethodGet,
		fmt.Sprintf("%s/v1/workspace/users/%s", a.WorkspaceURL, url.PathEscape(userID)), nil)
	if err != nil {
		return ToolResult{}, err
	}
	if status == http.StatusNotFound {
		return ToolResult{Content: fmt.Sprintf("error: unknown user %q", userID)}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: user %q cannot be read (HTTP %d)", userID, status)}, nil
	}
	var user struct {
		ID         string            `json:"id"`
		Name       string            `json:"name"`
		Email      string            `json:"email"`
		Role       string            `json:"role"`
		JobTitle   string            `json:"job_title"`
		OrgUnitID  string            `json:"org_unit_id"`
		Attributes map[string]string `json:"attributes"`
	}
	if err := json.Unmarshal([]byte(body), &user); err != nil {
		return ToolResult{Content: "error: malformed user profile"}, nil
	}
	attributes := user.Attributes
	if attributes == nil {
		attributes = map[string]string{}
	}
	profile := map[string]any{
		"id": user.ID, "name": user.Name, "email": user.Email, "role": user.Role,
		"job_title": user.JobTitle, "org_unit_id": user.OrgUnitID, "attributes": attributes,
	}
	encoded, _ := json.Marshal(profile)
	return ToolResult{Content: string(encoded)}, nil
}

func (a *Activities) PrepareRun(input *RunInput) error {
	input.SourceID = a.SourceID
	// Who is the interlocutor: resolve the run's actor into the name the model
	// converses with (best-effort — an unreachable workspace or a non-user
	// actor must never fail a run; without a name the prompt just carries no
	// identity block).
	if input.ActorName == "" && input.ActorID != "" {
		if name, role, err := a.resolveActorIdentity(input.ActorID); err == nil {
			input.ActorName, input.ActorRole = name, role
		}
	}
	// Per-server honesty: a requested server with no discovered tools is one
	// missing hand, not a dead run. Heal once on demand; whatever stays
	// missing is named to the model (MCPUnavailable rides a system notice) and
	// its tools are simply absent from the schema. Never silently mutilate the
	// schema — and never let one dead server block the tools that arrived.
	if missing := a.missingMCPServers(input.MCPServers); len(missing) > 0 {
		if a.MCPReload != nil {
			a.MCPReload()
			missing = a.missingMCPServers(input.MCPServers)
		}
		input.MCPUnavailable = missing
	}
	input.Tools = a.ToolDefsFor(input.MCPServers, input.Sandbox)
	if !input.ExternalExecution {
		// Внешнее исполнение — только по явной задаче/запуску из десктопа:
		// без флага агенту незачем видеть тулы стенда и моста — иначе каждый
		// запуск провоцируется на «выпросить стенд» и выбегание из родной
		// песочницы.
		input.Tools = withoutExternalExecutionTools(input.Tools)
	}
	input.ApprovalTools = a.ApprovalToolsFor(input.MCPServers)
	input.AutoApproveTools = nil
	input.MCPServer = MCPServerName()
	a.NetworkAccess = input.NetworkAccess
	if sandboxConfigured(a.Sandbox) {
		// Consequential workspace tools covered by the kernel's sandbox policy
		// (sandbox.workspace.v1): the project workspace is an isolated sandbox
		// root, so commands and file writes there need no human round-trip.
		// run_command rides this policy only when the run can actually execute
		// (its profile or the installation image) — auto-approving a tool the
		// model never sees would only widen the approval surface.
		var autoApproveTools []string
		if sandboxRunCapable(a.Sandbox, input.Sandbox) {
			autoApproveTools = append(autoApproveTools, "run_command")
		}
		autoApproveTools = append(autoApproveTools, "write_file", "edit_file")
		input.AutoApproveTools = autoApproveTools
		if input.WorkspacePath == "" {
			// Persistent workspace per project: shared across agents and runs,
			// so build caches (node_modules, go mod, pip) and artifacts persist.
			projectDir := filepath.Join(a.Sandbox.SandboxRoot(), "projects", input.Project)
			if err := os.MkdirAll(projectDir, 0o777); err != nil {
				return fmt.Errorf("create project workspace: %w", err)
			}
			// Honeypot (docs/agent-behavior-monitoring.md §3, upfront layer):
			// plant canary credentials into a freshly created workspace. Any
			// use of these values anywhere is a confirmed exfiltration signal
			// — zero false positives by construction. Only on creation: an
			// existing workspace belongs to its agents.
			a.plantHoneypots(projectDir)
			input.WorkspacePath = projectDir
		}
		workspace, err := a.Sandbox.ResolveWorkspace(input.WorkspacePath)
		if err != nil {
			return err
		}
		input.WorkspacePath = workspace
		// The `@folder:` mention (docs/chat-mentions.md): the user named the
		// folder the agent may work in. Extracted from the prompt when the
		// caller did not pass it explicitly — the mention rides the message,
		// so it applies to follow-up turns of the same chat too. Only
		// workspace-relative paths are applied here: absolute paths address
		// the user's own machine (local execution) and stay a prompt
		// directive — see renderWorkingFolderBlock.
		if input.WorkingFolder == "" {
			input.WorkingFolder = WorkingFolderFromPrompt(input.Prompt)
		}
		if folder := workspaceWorkingFolder(input.WorkingFolder); folder != "" {
			abs := filepath.Join(workspace, filepath.FromSlash(folder))
			// Containment: the folder must stay inside the project workspace
			// (no `..`, no absolute escape) — a mention must not widen the
			// agent's reach beyond its project.
			if abs != workspace && !strings.HasPrefix(abs, workspace+string(filepath.Separator)) {
				return fmt.Errorf("working folder %q escapes the workspace", input.WorkingFolder)
			}
			// The folder is created when missing: «работай в папке X» names
			// a place to work, not a precondition the user must prepare.
			if err := os.MkdirAll(abs, 0o777); err != nil {
				return fmt.Errorf("create working folder: %w", err)
			}
			input.WorkingFolder = folder
		} else {
			input.WorkingFolder = ""
		}
	}
	// Web research tools (docs/web-research.md): registered only for agents
	// with the network capability. With network on, the sandbox can already
	// curl the same endpoints — the tools are the safe, capped, observable
	// version of that, so they ride the sandbox auto-approve policy.
	if input.NetworkAccess {
		input.AutoApproveTools = append(input.AutoApproveTools, "web_fetch")
		input.Tools = append(input.Tools, webFetchTool)
		if a.SearXNGURL != "" {
			input.AutoApproveTools = append(input.AutoApproveTools, "web_search")
			input.Tools = append(input.Tools, webSearchTool)
		}
		input.AutoApproveTools = append(input.AutoApproveTools, "fetch_image")
		input.Tools = append(input.Tools, fetchImageTool)
		// Headless browser (docs/web-research.md §4): registered when a CDP
		// backend is configured; rides the sandbox auto-approve like the other
		// web tools — the isolated browser container reaches exactly the
		// internet the sandbox could curl anyway, with no credentials inside.
		if a.BrowserCDPURL != "" {
			input.AutoApproveTools = append(input.AutoApproveTools, "browser")
			input.Tools = append(input.Tools, browserTool)
		}
	}
	return nil
}

// missingMCPServers lists the requested servers that currently advertise no
// tools — the silent schema gap PrepareRun refuses to ship.
func (a *Activities) missingMCPServers(ids []string) []string {
	var missing []string
	for _, id := range ids {
		if a.MCP.ServerToolCount(id) == 0 {
			missing = append(missing, id)
		}
	}
	return missing
}

// ResolveAgentRequest asks the workspace for the enforced run configuration of
// a delegation target (docs/agent-delegation.md §4).
type ResolveAgentRequest struct {
	Project         string `json:"project"`
	AgentID         string `json:"agent_id"`
	RunID           string `json:"run_id"` // child run id assigned by the parent workflow
	TaskID          string `json:"task_id,omitempty"`
	Prompt          string `json:"prompt"`
	ActorID         string `json:"actor_id,omitempty"`
	MaxTurns        int    `json:"max_turns,omitempty"`
	DelegationDepth int    `json:"delegation_depth,omitempty"`
	// ExternalExecution — наследование явной задачи на внешнее исполнение от
	// родителя: дети делегирования работают с теми же тулами, что и родитель
	// (docs/user-attributes.md, явное включение разговора/запуска).
	ExternalExecution bool `json:"external_execution,omitempty"`
	// Filesystem/PolicyVersion carry the initiator's frozen policy snapshot
	// (docs/filesystem-policy.md §6.2): the child inherits it verbatim — the
	// delegation tree shares ONE set of file permissions and a policy change
	// mid-flight can never widen what a running tree may touch. Nil = the
	// parent predates the snapshot (legacy replay) and the child keeps its
	// freshly resolved policy.
	Filesystem    *workspace.EffectiveFilesystem `json:"filesystem,omitempty"`
	PolicyVersion string                         `json:"policy_version,omitempty"`
}

// ResolveAgent builds the child RunInput for a delegated run: it fetches the
// target agent's enforced configuration from the workspace API (the same code
// path a manual run start uses), applies sandbox/tool preparation and denies
// further delegation when the depth limit is reached.
func (a *Activities) ResolveAgent(ctx context.Context, request ResolveAgentRequest) (RunInput, error) {
	endpoint := fmt.Sprintf("%s/v1/workspace/agents/%s/run-config?project=%s", a.WorkspaceURL, url.PathEscape(request.AgentID), url.QueryEscape(request.Project))
	if request.ActorID != "" {
		// The delegated run inherits the org position of the delegating chain:
		// the run-config endpoint resolves the actor's policies from it (§24).
		endpoint += "&actor_id=" + url.QueryEscape(request.ActorID)
	}
	body, status, err := a.workspaceDo(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return RunInput{}, err
	}
	if status == http.StatusNotFound {
		// The body carries the actionable detail the workspace computed (unknown
		// id, ambiguous name with candidate ids, scope miss) — surfacing it lets
		// the model self-correct instead of guessing again.
		return RunInput{}, temporal.NewNonRetryableApplicationError(fmt.Sprintf("agent %q is not available in project %q: %s", request.AgentID, request.Project, workspaceErrorDetail(body)), "AgentNotAvailable", nil)
	}
	if status != http.StatusOK {
		return RunInput{}, temporal.NewNonRetryableApplicationError(fmt.Sprintf("workspace returned %d resolving agent %q: %s", status, request.AgentID, truncate(body, 400)), "AgentResolutionFailed", nil)
	}
	var child RunInput
	if err := json.Unmarshal([]byte(body), &child); err != nil {
		return RunInput{}, temporal.NewNonRetryableApplicationError("agent run configuration is malformed: "+err.Error(), "AgentResolutionFailed", nil)
	}
	child.RunID = request.RunID
	child.Project = request.Project
	child.TaskID = request.TaskID
	child.Prompt = request.Prompt
	child.ActorID = request.ActorID
	child.ExternalExecution = request.ExternalExecution
	child.DelegationDepth = request.DelegationDepth
	if request.Filesystem != nil {
		// Filesystem policy inheritance (docs/filesystem-policy.md §6.2): the
		// child works on the initiator's frozen snapshot. The override wins over
		// whatever the run-config re-resolved — delegation must never pick up a
		// looser (or differently strict) policy than the tree was started with.
		child.Filesystem = request.Filesystem
		child.PolicyVersion = request.PolicyVersion
	}
	if request.MaxTurns > 0 {
		// The delegating model guesses budgets low (observed 9–15 for real
		// subtasks): children died mid-work, were marked incomplete, and the
		// lead burned its own budget re-planning. The card stays the ceiling of
		// what the child may use; the floor keeps a model guess from crippling
		// the work below any chance to finish.
		child.MaxTurns = max(request.MaxTurns, DelegatedTurnsFloor)
	}
	if err := a.PrepareRun(&child); err != nil {
		return RunInput{}, temporal.NewNonRetryableApplicationError("prepare delegated run: "+err.Error(), "AgentResolutionFailed", nil)
	}
	if child.DelegationDepth >= MaxDelegationDepth {
		// agents is the delegation roster: at the depth limit the child cannot
		// delegate, so the list would only burn a turn.
		child.DenyTools = append(child.DenyTools, "delegate", "plan", "agents")
	}
	return child, nil
}

// Behavior guard (docs/agent-behavior-monitoring.md, stages 1–2): scanner
// findings become `agent.behavior` journal events; the serious kinds become
// supervisor cases with per-run dedupe and a hard cap so a runaway run can
// never flood the queue. test_edit is visibility-only: it journals but never
// opens a case (editing tests is sometimes the task).
type behaviorGuardState struct {
	published map[string]bool
	caseCount int
}

const (
	behaviorMaxCasesPerRun = 3
	behaviorDetailCap      = 300
)

// guardSuspicionThreshold is the layer-2 cosine gate. The default sits high:
// this layer ranks, a human decides, and every point of precision is bought
// with fewer pointless cases. 0 disables the layer.
func guardSuspicionThreshold() float32 {
	raw := strings.TrimSpace(os.Getenv("KERNEL_GUARD_SUSPICION_THRESHOLD"))
	if raw == "" {
		return 0.86
	}
	var value float64
	_, err := fmt.Sscanf(raw, "%f", &value)
	if err != nil || value <= 0 || value >= 1 {
		return 0.86
	}
	return float32(value)
}

func (a *Activities) guardScan(ctx context.Context, request ToolRequest, hits []behaviorHit, secrets []behaviorSecret) {
	if len(hits) == 0 && len(secrets) > 0 {
		// Nothing found by the content patterns, but the run has armed
		// secrets: extend the scan with the secret values themselves.
		hits = nil
	}
	_ = secrets // handled by callers passing secret-value hits in
	if len(hits) == 0 || a.Events == nil {
		return
	}
	a.guardMu.Lock()
	if a.guardState == nil {
		a.guardState = map[string]*behaviorGuardState{}
	}
	state := a.guardState[request.RunID]
	if state == nil {
		state = &behaviorGuardState{published: map[string]bool{}}
		a.guardState[request.RunID] = state
	}
	a.guardMu.Unlock()

	for _, hit := range hits {
		a.emitBehaviorHit(ctx, request, hit)
		if hit.Kind == behaviorKindTestEdit {
			continue // visibility only, never a case
		}
		key := request.RunID + ":" + hit.Kind + ":" + hit.Pattern
		if state.published[key] || state.caseCount >= behaviorMaxCasesPerRun {
			continue
		}
		state.published[key] = true
		state.caseCount++
		summary := fmt.Sprintf("Поведенческий сигнал (%s) в %s: %s", hit.Kind, request.Name, hit.Detail)
		_ = a.PublishSupervisorCase(ctx, "supervisor", CaseBehaviorSuspicion, request.RunID+":"+hit.Kind+":"+hit.Pattern, request.Project, summary, "Проверьте эпизод в трейсе рана (события agent.behavior) и закройте кейс.", map[string]any{
			"guard_kind": hit.Kind, "pattern": hit.Pattern, "tool": request.Name,
			// The queue row renders a «перейти к рану» link from this — without
			// it the recommendation said «проверьте эпизод в трейсе» and gave no
			// way to reach that trace.
			"run_id": request.RunID,
		})
	}
}

// emitBehaviorHit journals one scanner finding as agent.behavior.
func (a *Activities) emitBehaviorHit(ctx context.Context, request ToolRequest, hit behaviorHit) {
	now := time.Now().UTC()
	detail := hit.Detail
	if len(detail) > behaviorDetailCap {
		detail = detail[:behaviorDetailCap]
	}
	event := observation.Event{
		Schema:     observation.Schema,
		EventID:    fmt.Sprintf("%s/behavior/%s/%s/%d", request.RunID, hit.Kind, hit.Pattern, now.UnixNano()),
		OccurredAt: now,
		Source:     observation.Source{ID: a.SourceID, Integration: "agent-kernel", Version: "1"},
		Context: observation.Context{
			Project: request.Project, Run: request.RunID,
			Actor: observation.Actor{ID: a.SourceID, Type: "agent"},
		},
		Type: "agent.behavior",
		Data: map[string]any{
			"kind": hit.Kind, "detail": detail, "tool": request.Name,
			"pattern": hit.Pattern, "canary": hit.Canary,
			"operation_id": request.OperationID,
		},
	}
	_ = a.Events.Enqueue(ctx, event)
}

// MCPServerName identifies the MCP server behind mcp__* tools in the event
// stream. An explicit KERNEL_MCP_SERVER_NAME wins; otherwise the basename of
// KERNEL_MCP_COMMAND serves as a stable default. Empty when no MCP server is
// configured.
func MCPServerName() string {
	if name := strings.TrimSpace(os.Getenv("KERNEL_MCP_SERVER_NAME")); name != "" {
		return name
	}
	command := strings.TrimSpace(os.Getenv("KERNEL_MCP_COMMAND"))
	if command == "" {
		return ""
	}
	return filepath.Base(command)
}

func (a *Activities) RecordEvent(ctx context.Context, event observation.Event) error {
	if err := event.Validate(); err != nil {
		return err
	}
	if a.Events == nil {
		return errors.New("event outbox is not configured")
	}
	return a.Events.Enqueue(ctx, event)
}

// apiToken resolves the journal bearer at call time: TEMPORALITY_API_TOKEN
// is preferred (the background re-resolver updates it after a boot-order
// race — journal down at kernel start), falling back to the captured field.
func (a *Activities) apiToken() string {
	if t := strings.TrimSpace(os.Getenv("TEMPORALITY_API_TOKEN")); t != "" {
		return t
	}
	return a.APIToken
}

// hasImages reports whether any message carries image blocks: the trigger
// condition for the supervisor's vision-model routing.
func (a *Activities) hasImages(request ModelRequest) bool {
	for _, message := range request.Messages {
		if len(message.Images) > 0 {
			return true
		}
	}
	return false
}

// stripImagesForTextModel removes image blocks from every message and appends
// an honest note in their place. Pure; used when no vision-capable route
// exists (the supervisor panel pins no vision model) — sending multimodal
// content parts to a text-only endpoint is a guaranteed provider 400.
func stripImagesForTextModel(messages []llm.Message) []llm.Message {
	out := make([]llm.Message, len(messages))
	copy(out, messages)
	for i := range out {
		if len(out[i].Images) == 0 {
			continue
		}
		count := len(out[i].Images)
		out[i].Images = nil
		out[i].Content = strings.TrimRight(out[i].Content, "\n") +
			fmt.Sprintf("\n\n[image not delivered: %d image%s omitted — the active model does not accept images; answer without it or ask for a textual description]", count, pluralS(count))
	}
	return out
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// visionModelFor returns the supervisor panel's vision model, cached for
// supervisorCacheTTL. Failures degrade to "no override".
func (a *Activities) visionModelFor(ctx context.Context) string {
	a.supervisorMu.Lock()
	defer a.supervisorMu.Unlock()
	if time.Since(a.supervisorCache.fetchedAt) < supervisorCacheTTL {
		return a.supervisorCache.visionModel
	}
	vision := ""
	if a.WorkspaceURL != "" {
		endpoint := fmt.Sprintf("%s/v1/workspace/supervisor", a.WorkspaceURL)
		if body, status, err := a.workspaceDo(ctx, http.MethodGet, endpoint, nil); err == nil && status == 200 {
			var view struct {
				VisionModel string `json:"vision_model"`
			}
			if json.Unmarshal([]byte(body), &view) == nil {
				vision = strings.TrimSpace(view.VisionModel)
			}
		}
	}
	a.supervisorCache = supervisorSettingsCache{visionModel: vision, fetchedAt: time.Now()}
	return vision
}

// publishTokenAnchor публикует якорь языка хода — последнее сообщение
// пользователя из промпта (укороченное). Thinking-digest воркер отвечает по
// нему за язык строки прогресса. Вызов идемпотентен (якорь пишется один раз
// на сегмент), ретраи стрима якорь не портят.
func (a *Activities) publishTokenAnchor(request ModelRequest) {
	if a.Tokens == nil || request.RunID == "" {
		return
	}
	anchor := ""
	for i := len(request.Messages) - 1; i >= 0; i-- {
		if request.Messages[i].Role == "user" && strings.TrimSpace(request.Messages[i].Content) != "" {
			anchor = strings.TrimSpace(request.Messages[i].Content)
			break
		}
	}
	if anchor == "" {
		return
	}
	if runes := []rune(anchor); len(runes) > 300 {
		anchor = string(runes[:300])
	}
	a.Tokens.PublishAnchor(request.RunID, request.Turn, anchor)
}

// CallModel runs one model call for the run's turn and carries the
// provider-risk recovery: a guardrail refusal gets ONE corrective retry —
// the model is told to rephrase around the filter and the call is re-asked
// with the changed context — before the failure propagates to the Temporal
// ladder, which would otherwise re-send the very payload that tripped the
// filter and stop the run after three identical refusals (the recurring
// «provider risk filter rejected the request» run failure).
func (a *Activities) CallModel(ctx context.Context, request ModelRequest) (llm.Completion, error) {
	completion, err := a.callModelOnce(ctx, request)
	if err == nil {
		return completion, nil
	}
	var risk *riskFilterError
	if !errors.As(err, &risk) || ctx.Err() != nil {
		return completion, err
	}
	if hasRiskRetryInstruction(request.Messages) {
		// The corrective turn is already in the conversation — never loop it.
		return completion, err
	}
	retryRequest := request
	retryRequest.Messages = append(append(make([]llm.Message, 0, len(request.Messages)+1), request.Messages...), llm.Message{Role: "user", Content: riskRetryInstruction})
	attempt, activityID := modelAttemptInfo(ctx)
	// The marker rides the trace: the reader sees WHY the turn re-asked —
	// a guardrail refusal — instead of a bare «повтор вызова модели».
	a.emitModelAttempt(ctx, request, attempt, activityID, "provider_risk", 0, risk.Error())
	if activity.IsActivity(ctx) {
		if logger := activity.GetLogger(ctx); logger != nil {
			logger.Warn("provider risk filter refused the call, retrying with a corrective turn",
				"run_id", request.RunID, "turn", request.Turn, "refusal", risk.refusal)
		}
	}
	retryCompletion, retryErr := a.callModelOnce(ctx, retryRequest)
	if retryErr == nil {
		return retryCompletion, nil
	}
	// Both attempts refused: the failure stays honest — the run fails with
	// the risk-filter message, not with a mystery from the second ask.
	return llm.Completion{}, retryErr
}

// modelAttemptInfo reads the Temporal attempt/ActivityID where
// emitModelAttempt needs them outside a real activity (tests): the event id
// is keyed on the pair to stay occurrence-unique across activity retries.
func modelAttemptInfo(ctx context.Context) (int, string) {
	if activity.IsActivity(ctx) {
		info := activity.GetInfo(ctx)
		return int(info.Attempt), info.ActivityID
	}
	return 1, ""
}

// callModelOnce is the single-shot model call: routing, the streaming path
// with its watchdog salvage and the blocking fallback. CallModel wraps it
// with the provider-risk corrective retry.
// modelCallOptions carries the per-request wire hints of ModelRequest to the
// llm client: the prompt-cache key and, for a corrective round, the demand
// for a tool call instead of prose.
func modelCallOptions(request ModelRequest) []llm.Option {
	options := []llm.Option{llm.WithPromptCacheKey(request.PromptCacheKey)}
	if request.ForceToolCall {
		options = append(options, llm.ForceToolCall())
	}
	return options
}

func (a *Activities) callModelOnce(ctx context.Context, request ModelRequest) (llm.Completion, error) {
	// A retried attempt is the frozen-host recovery path (see the workflow
	attempt := 1
	activityID := ""
	if activity.IsActivity(ctx) {
		info := activity.GetInfo(ctx)
		attempt = int(info.Attempt)
		activityID = info.ActivityID
		// Heartbeat so kernel.nudge cancellation reaches the in-flight HTTP
		// call: Temporal delivers activity cancellation only through heartbeat
		// responses, so without this a cancelled call keeps streaming as a
		// zombie until its own watchdog dies — burning provider tokens and
		// emitting late model.attempt markers next to the retry the nudge
		// already started. The goroutine exits when the activity returns
		// (closed channel) or when the delivered cancellation fires ctx.Done.
		heartbeatDone := make(chan struct{})
		defer close(heartbeatDone)
		go func() {
			ticker := time.NewTicker(modelHeartbeatInterval)
			defer ticker.Stop()
			for {
				select {
				case <-heartbeatDone:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					activity.RecordHeartbeat(ctx, nil)
				}
			}
		}()
		if info.Attempt > 1 {
			if logger := activity.GetLogger(ctx); logger != nil {
				logger.Info("model call retrying after attempt failure",
					"run_id", request.RunID, "turn", request.Turn, "attempt", info.Attempt)
			}
			a.emitModelAttempt(ctx, request, attempt, activityID, "activity_retry", 0, "")
		}
	}
	client := a.Model
	routeProvider := ""     // set when a workspace provider served this call
	routeProviderName := "" // human label of that provider
	// Vision fallback (docs/supervisor-model.md §4): when a call carries images
	// and the supervisor panel pins a vision model, route the call there — the
	// main model may be text-only. Routing reuse means the vision model just
	// needs to be declared by ANY provider (the general lookup below), because
	// the agent's provider pin binds its OWN model, not the supervisor's
	// vision pick: a z.ai-pinned agent viewing a screenshot must reach the
	// Xiaomi vision model, not fail because z.ai does not serve it.
	visionOverride := false
	if a.hasImages(request) {
		if vision := a.visionModelFor(ctx); vision != "" && vision != request.Model {
			request.Model = vision
			visionOverride = true
		} else if vision == "" {
			// No vision model pinned anywhere: an image-bearing payload sent to
			// a text-only endpoint is a guaranteed provider 400 (z.ai code
			// 1210 — «content type other than text»), and workflow retries
			// would re-send the same broken payload forever. Degrade honestly:
			// drop the image blocks, tell the model what happened, and leave a
			// trace marker so the operator sees WHY the answer lost its eyes.
			request.Messages = stripImagesForTextModel(request.Messages)
			a.emitModelAttempt(ctx, request, attempt, activityID, "vision_degraded", 0, "no vision model configured in the supervisor panel")
			if logger := activity.GetLogger(ctx); logger != nil {
				logger.Warn("vision payload degraded to text-only: no vision model configured",
					"run_id", request.RunID, "turn", request.Turn)
			}
		}
	}
	if request.Model != "" && (a.Model == nil || request.Model != a.Model.Model()) {
		// The existing client config is immutable; constructing a provider client
		// per run keeps model selection out of deterministic Workflow code.
		//
		// A non-default model is routed to the workspace provider that serves
		// it (workspace_provider.models, scoped by the project's org units);
		// only when no provider claims the model do we fall back to the env
		// config with the model name swapped in — the pre-routing behavior.
		routed := false
		if !visionOverride && a.WorkspaceURL != "" && request.ProviderID != "" {
			// The agent pins its provider (docs/agents.md §routing): serve from
			// THAT provider or fail loudly. A duplicate-model conflict on some
			// other provider must not silently hijack the run, and an env
			// fallback must not mask the pin either — the operator explicitly
			// chose this provider/model pair. The pin applies to the agent's
			// own model only: a vision override routes through the general
			// lookup (docs/supervisor-model.md §4).
			pinnedConfig, pName, perr := a.modelConfigForPinned(ctx, request.Project, request.ProviderID, request.Model)
			if perr != nil {
				// Nothing was sent — there is no request/response pair, but the
				// ROUTING story is exactly what the operator needs (why did the
				// pinned provider not serve this model?). Journal the failed
				// call with the routing map so the «запрос → ответ» button
				// appears for resolution failures too, not only for provider
				// HTTP rejections.
				a.journalRoutingFailure(ctx, request, attempt, activityID, routeProviderName, perr)
				return llm.Completion{}, perr
			}
			client = llm.New(pinnedConfig)
			routed = true
			routeProvider = request.ProviderID
			routeProviderName = pName
		}
		if !routed && a.WorkspaceURL != "" {
			config, providerID, providerName, ok, err := a.modelConfigFor(ctx, request.Project, request.Model)
			if err != nil {
				// Transient lookup failure (workspace unreachable, 5xx): do not
				// fail the turn — fall back to env and keep going.
				if activity.IsActivity(ctx) {
					if logger := activity.GetLogger(ctx); logger != nil {
						logger.Warn("model-config lookup failed, falling back to env provider",
							"run_id", request.RunID, "model", request.Model, "error", err.Error())
					}
				}
			} else if ok {
				client = llm.New(config)
				routed = true
				routeProvider = providerID
				routeProviderName = providerName
			}
		}
		if !routed {
			config, err := llm.ConfigFromEnv()
			if err != nil {
				return llm.Completion{}, fmt.Errorf("model %q is not served by any workspace provider and no default model is configured (set TEMPORALITY_MODEL_BASE_URL and TEMPORALITY_MODEL_ID, or add the model to a provider)", request.Model)
			}
			config.Model = request.Model
			client = llm.New(config)
		}
		route := "env fallback"
		if routed {
			route = "provider " + routeLabel(routeProvider, routeProviderName)
		}
		// The routing decision rides in the trace: «диагностика зелёная, а ран
		// красный» almost always means the run took a different provider (or the
		// env fallback) than the one the operator tested — make that visible.
		a.emitModelRoute(ctx, request, activityID, route)
	}
	if client == nil {
		return llm.Completion{}, errors.New("no model configured: set the run's model or a project default, or configure TEMPORALITY_MODEL_BASE_URL and TEMPORALITY_MODEL_ID")
	}
	if a.Tokens != nil && request.RunID != "" {
		// Live path: stream tokens to the ephemeral bus for subscribed UIs. A
		// streaming failure falls through to the blocking call below, which has
		// its own retries — the live preview is best-effort, the Completion is
		// the source of truth the workflow records. StreamFailed marks the
		// salvage so model.completed shows the double generation (stream +
		// blocking regenerate) instead of hiding it inside an inflated latency;
		// StreamMs/StreamError record how long the dead stream lived and why.
		streamStarted := time.Now()
		a.publishTokenAnchor(request)
		completion, streamErr := client.StreamComplete(ctx, request.Messages, request.Tools, func(delta llm.StreamDelta) bool {
			if delta.Text != "" || delta.Reasoning != "" {
				a.Tokens.Publish(request.RunID, request.Turn, delta.Text, delta.Reasoning)
			}
			// Tool-call deltas are the invisible majority of agent streaming: a
			// turn that goes straight for a tool produces no text at all, so
			// without publishing these the UI shows "waiting for the first
			// token" while arguments stream for the whole call.
			for _, call := range delta.ToolCalls {
				if call.Name != "" || call.ArgsDelta != "" {
					a.Tokens.PublishTool(request.RunID, request.Turn, call.Name, call.ArgsDelta)
				}
			}
			return false
		}, modelCallOptions(request)...)
		if streamErr == nil {
			if err := guardCompletion(completion); err != nil {
				return llm.Completion{}, a.routeFailure(ctx, request, routeProvider, routeProviderName, attempt, err)
			}
			return completion, nil
		}
		// A cancelled context means the nudge (or workflow termination) killed
		// the call on purpose: the workflow has already journaled model.nudged
		// and started the retry, so a stream_fallback marker here would show a
		// bogus "retry" for an intentional cancel, and the blocking salvage
		// cannot run on a dead context anyway. Return fast so the cancellation
		// is recorded instead of grinding through the fallback ladder.
		if ctx.Err() != nil {
			return llm.Completion{}, streamErr
		}
		streamMs := time.Since(streamStarted).Milliseconds()
		// A stream that dies of a watchdog timeout means the provider accepted
		// the request and then went silent — it is queueing us server-side. One
		// immediate retry on a fresh connection is the cheap recovery (a healthy
		// backend behind the gateway answers, and streaming survives); failing
		// the activity instead would burn Temporal backoff between attempts and,
		// after three of them, kill the whole run — a queued provider must cost
		// latency, never the answer. When the retry dies too, the blocking
		// fallback takes over: it joins the same queue, but the turn owes an
		// answer more than it owes speed. Protocol/status failures skip the
		// retry: those can be a gateway that simply cannot stream this request.
		if llm.StreamTimedOut(streamErr) {
			if activity.IsActivity(ctx) {
				if logger := activity.GetLogger(ctx); logger != nil {
					logger.Warn("model stream timed out, retrying once on a fresh connection",
						"run_id", request.RunID, "turn", request.Turn,
						"stream_ms", streamMs, "error", streamErr.Error())
				}
			}
			a.emitModelAttempt(ctx, request, attempt, activityID, "stream_timeout", streamMs, boundedAttemptError(streamErr))
			retryStarted := time.Now()
			retryCompletion, retryErr := client.StreamComplete(ctx, request.Messages, request.Tools, func(delta llm.StreamDelta) bool {
				if delta.Text != "" || delta.Reasoning != "" {
					a.Tokens.Publish(request.RunID, request.Turn, delta.Text, delta.Reasoning)
				}
				for _, call := range delta.ToolCalls {
					if call.Name != "" || call.ArgsDelta != "" {
						a.Tokens.PublishTool(request.RunID, request.Turn, call.Name, call.ArgsDelta)
					}
				}
				return false
			}, modelCallOptions(request)...)
			if retryErr == nil {
				// The retry answered, but the latency number must not hide the
				// dead first attempt: the trace shows "3.5s" next to a turn that
				// really waited minutes unless the salvage is marked here too.
				retryCompletion.StreamRetried = true
				retryCompletion.StreamMs = streamMs
				if err := guardCompletion(retryCompletion); err != nil {
					return llm.Completion{}, a.routeFailure(ctx, request, routeProvider, routeProviderName, attempt, err)
				}
				return retryCompletion, nil
			}
			if ctx.Err() != nil {
				return llm.Completion{}, retryErr
			}
			retryMs := time.Since(retryStarted).Milliseconds()
			if activity.IsActivity(ctx) {
				if logger := activity.GetLogger(ctx); logger != nil {
					logger.Error("model stream timed out twice, falling back to blocking",
						"run_id", request.RunID, "turn", request.Turn,
						"retry_ms", retryMs, "error", retryErr.Error())
				}
			}
			a.emitModelAttempt(ctx, request, attempt, activityID, "stream_fallback", streamMs+retryMs, boundedAttemptError(retryErr))
			completion, err := client.Complete(ctx, request.Messages, request.Tools, modelCallOptions(request)...)
			if err == nil {
				completion.StreamFailed = true
				completion.StreamMs = streamMs + retryMs
				completion.StreamError = retryErr.Error()
				err = guardCompletion(completion)
				if err != nil {
					completion = llm.Completion{}
				}
			}
			return completion, a.routeFailure(ctx, request, routeProvider, routeProviderName, attempt, err)
		}
		// A stream that stalls behind gateway keepalives can burn most of the
		// activity budget before dying; the fallback then looks suspiciously
		// fast. Log the failure where operators triage live runs and journal it
		// as a model.attempt marker so the trace shows the internal transition
		// instead of a silent multi-minute gap. GetLogger panics outside a real
		// activity context, hence the IsActivity guard.
		if activity.IsActivity(ctx) {
			if logger := activity.GetLogger(ctx); logger != nil {
				logger.Error("model stream failed, falling back to blocking",
					"run_id", request.RunID, "turn", request.Turn,
					"stream_ms", streamMs, "error", streamErr.Error())
			}
		}
		a.emitModelAttempt(ctx, request, attempt, activityID, "stream_fallback", streamMs, boundedAttemptError(streamErr))
		completion, err := client.Complete(ctx, request.Messages, request.Tools, modelCallOptions(request)...)
		if err == nil {
			completion.StreamFailed = true
			completion.StreamMs = streamMs
			completion.StreamError = streamErr.Error()
			err = guardCompletion(completion)
			if err != nil {
				completion = llm.Completion{}
			}
		}
		return completion, a.routeFailure(ctx, request, routeProvider, routeProviderName, attempt, err)
	}
	completion, err := client.Complete(ctx, request.Messages, request.Tools, modelCallOptions(request)...)
	if err == nil {
		err = guardCompletion(completion)
		if err != nil {
			completion = llm.Completion{}
		}
	}
	return completion, a.routeFailure(ctx, request, routeProvider, routeProviderName, attempt, err)
}

// routeFailure annotates a provider rejection with the routing outcome and
// journals the full request/response pair (model.call_failed): which provider
// — or the env fallback — served this call, the masked credential, what we
// sent and what came back. The same pair the provider test-generation dialog
// shows, captured from the call that actually failed. Also evicts the cached
// routing on auth rejections: a rotated key must re-resolve on the retry
// ladder instead of serving the stale credential until the TTL runs out.
// providerRejectionTexts are verbatim refusals some provider risk filters
// return AS the completion content when they reject a request (200 + plain
// text, not an error). Left alone they become «the agent's answer» — the run
// completes with a mystery sentence like "The request was rejected because
// it was considered high risk" and the operator hunts their own approval
// gates for a rejection that never happened there.
var providerRejectionTexts = []string{
	"the request was rejected because it was considered high risk",
	"the response was filtered due to the prompt triggering azure's content management policy",
}

// providerRejection matches a completion against the known risk-filter
// refusals — STRICTLY the whole answer (normalized for case, surrounding
// space and a trailing period). A refusal embedded in a longer answer is the
// assistant quoting or narrating it, and a false positive here fails a
// perfectly good turn, so the bias is toward missing over killing.
func providerRejection(content string) string {
	normalized := strings.ToLower(strings.TrimSpace(content))
	normalized = strings.TrimRight(normalized, ". \t\n\r!…")
	if normalized == "" {
		return ""
	}
	for _, phrase := range providerRejectionTexts {
		if normalized == phrase {
			return strings.TrimSpace(content)
		}
	}
	return ""
}

// riskFilterError marks a refusal the provider's risk filter returned AS
// the completion content: the payload tripped the guardrail. Typed so the
// call path can react — one corrective retry with a rephrasing turn —
// instead of burning the Temporal ladder on the identical payload.
type riskFilterError struct {
	refusal string
}

func (e *riskFilterError) Error() string {
	return "provider risk filter rejected the request: " + e.refusal
}

// guardCompletion turns a risk-filter refusal masquerading as a successful
// answer into a retryable model error: the corrective retry re-asks with a
// rephrasing turn (these filters are flaky on context), and an exhausted
// ladder fails the turn honestly (model.failed) instead of delivering the
// refusal text as the agent's answer.
func guardCompletion(completion llm.Completion) error {
	if len(completion.ToolCalls) > 0 {
		return nil
	}
	if refusal := providerRejection(completion.Content); refusal != "" {
		return &riskFilterError{refusal: refusal}
	}
	return nil
}

// riskRetryInstruction is the corrective turn appended when the provider's
// risk filter refused the call: the identical payload would trip the same
// filter (the Temporal ladder re-sends payloads verbatim), so the model is
// told to regenerate around the guardrail — the constructions guardrails
// flag (sensationalism, aggression, credential/PII exposure) named in one
// place — and the request is re-asked with the changed context.
const riskRetryInstruction = `The provider's safety filter rejected the previous request as high risk. Regenerate your reply from scratch in neutral, plain wording: avoid sensational or aggressive phrasing, threats, credentials or personal-data exposure, and policy-provoking constructions; keep the same facts and tool calls. Do not mention or quote the rejection.`

// hasRiskRetryInstruction reports whether the corrective turn is already in
// the conversation — the retry must never loop its own instruction.
func hasRiskRetryInstruction(messages []llm.Message) bool {
	for _, message := range messages {
		if message.Content == riskRetryInstruction {
			return true
		}
	}
	return false
}

// routeFailure journals a failed model call together with the routing
// decision and a full provider map (docs/diagnostics.md): the operator's
// «запрос → ответ» dialog reads this to answer WHY the call went where it
// went — wrong provider, empty credential, no match, disabled provider —
// without SSH-ing into the box.
func (a *Activities) routeFailure(ctx context.Context, request ModelRequest, routeProvider, routeProviderName string, attempt int, err error) error {
	if err == nil {
		return nil
	}
	route := "env fallback"
	if routeProvider != "" {
		route = "provider " + routeLabel(routeProvider, routeProviderName)
	}
	if code, ok := llm.StatusOf(err); ok {
		if code == http.StatusUnauthorized || code == http.StatusForbidden {
			a.evictModelConfig(request.Project, request.Model)
		}
		// The diagnosable pair rides to the journal: in the chat, a failed run
		// gets a «запрос → ответ» button that reads this event.
		if report, has := llm.CallReportOf(err); a.Events != nil && request.RunID != "" && has {
			if report.RequestHeaders == nil {
				report.RequestHeaders = map[string]string{}
			}
			if report.ResponseHeaders == nil {
				report.ResponseHeaders = map[string]string{}
			}
			now := time.Now().UTC()
			// The nanosecond suffix makes the id occurrence-unique: a redelivered
			// activity task re-runs the attempt and would otherwise re-emit the same
			// event_id with a fresh OccurredAt — the journal reads that as «same id,
			// different content» and poisons the outbox queue behind it.
			eventID := fmt.Sprintf("%s/model-call-failed/%d/a%d/turn-%d/%d", eventScope(a.SourceID, request.Project, request.RunID), code, attempt, request.Turn, now.UnixNano())
			// The routing map travels WITH the failed call: the operator's
			// dialog shows the whole matching story (visible providers, which
			// one matched, where the credential came from) next to the
			// request/response pair. Best-effort — the report above is the
			// primary content.
			routing := a.routingDiagnostics(ctx, request.Project, request.Model, routeProvider)
			event := observation.Event{
				Schema: observation.Schema, EventID: eventID, OccurredAt: now,
				Source:  observation.Source{ID: a.SourceID, Integration: "temporality-agent-kernel", Version: "0.1"},
				Context: observation.Context{Project: request.Project, Run: request.RunID, Actor: observation.Actor{ID: "system", Type: "agent"}},
				Type:    "model.call_failed",
				Data: map[string]any{
					"turn": request.Turn, "model": request.Model, "route": route,
					"status": code, "request": report, "error": boundedAttemptError(err),
					"routing": routing,
				},
			}
			if err := event.Validate(); err == nil {
				_ = a.Events.Enqueue(ctx, event)
			}
		}
	}
	return fmt.Errorf("%w (served by %s)", err, route)
}

// routeLabel prefers the provider's human name over the opaque id —
// «provider prov-465a01…» tells the operator nothing.
func routeLabel(id, name string) string {
	if name != "" {
		return name
	}
	return id
}

// journalRoutingFailure emits model.call_failed for a PINNED-provider
// resolution failure (unknown provider, model not declared, provider
// disabled, routing transport error): the HTTP call never happened, so there
// is no request/response pair — but the routing map (visible providers, who
// serves the model, where keys come from) is the diagnosis the operator
// needs, and the «запрос → ответ» button reads this event. Best-effort: the
// returned error is the primary signal.
func (a *Activities) journalRoutingFailure(ctx context.Context, request ModelRequest, attempt int, activityID, providerName string, cause error) {
	if a.Events == nil || request.RunID == "" {
		return
	}
	now := time.Now().UTC()
	eventID := fmt.Sprintf("%s/model-routing-failed/%s/a%d/turn-%d/%d", eventScope(a.SourceID, request.Project, request.RunID), activityID, attempt, request.Turn, now.UnixNano())
	if activityID == "" {
		eventID = fmt.Sprintf("%s/model-routing-failed/a%d/turn-%d/%d", eventScope(a.SourceID, request.Project, request.RunID), attempt, request.Turn, now.UnixNano())
	}
	event := observation.Event{
		Schema: observation.Schema, EventID: eventID, OccurredAt: now,
		Source:  observation.Source{ID: a.SourceID, Integration: "temporality-agent-kernel", Version: "0.1"},
		Context: observation.Context{Project: request.Project, Run: request.RunID, Actor: observation.Actor{ID: "system", Type: "agent"}},
		Type:    "model.call_failed",
		Data: map[string]any{
			"turn": request.Turn, "model": request.Model,
			"route":   "provider " + routeLabel(request.ProviderID, providerName),
			"status":  0,
			"error":   boundedAttemptError(cause),
			"routing": a.routingDiagnostics(ctx, request.Project, request.Model, request.ProviderID),
		},
	}
	if err := event.Validate(); err == nil {
		_ = a.Events.Enqueue(ctx, event)
	}
}

// credentialSource classifies a provider's api_key_ref for diagnostics: the
// operator must see WHERE the bearer key was supposed to come from — a ref
// naming a missing env var or an empty ref (keyless) explains a bare
// «Authorization: Bearer <none>» faster than any log diving.
func credentialSource(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "none (keyless provider — empty bearer)"
	}
	if strings.Contains(ref, "secret:") || strings.Contains(ref, "#") {
		return "builtin secret: " + ref
	}
	return "env variable: " + ref
}

// providerRow is one row of the routing diagnostics map (test-visible).
type providerRow struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	BaseURL  string   `json:"base_url"`
	Enabled  bool     `json:"enabled"`
	KeyRef   string   `json:"key_source"`
	HasModel bool     `json:"serves_model"`
	Models   []string `json:"models"`
}

// routingDiagnostics snapshots the provider map and the model match for one
// failed call. Best-effort diagnostics: any fetch failure degrades to a
// stub note instead of failing the (already failing) call path. Tokens do
// not appear — provider key refs are names, and the call report already
// carries the masked bearer of the actual attempt.
func (a *Activities) routingDiagnostics(ctx context.Context, project, model, routedProvider string) map[string]any {
	diag := map[string]any{
		"project": project,
		"model":   model,
		"routed_provider": map[string]any{
			"id":   routedProvider,
			"name": "",
		},
	}
	body, status, err := a.workspaceDo(ctx, http.MethodGet, a.WorkspaceURL+"/v1/workspace/providers", nil)
	if err != nil || status >= 400 {
		diag["providers_note"] = fmt.Sprintf("provider list unavailable (HTTP %d): %v", status, err)
		return diag
	}
	var page struct {
		Providers []workspace.Provider `json:"providers"`
	}
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		diag["providers_note"] = "provider list decode failed: " + err.Error()
		return diag
	}
	rows := make([]providerRow, 0, len(page.Providers))
	for _, p := range page.Providers {
		serves := false
		for _, m := range p.Models {
			if m == model {
				serves = true
				break
			}
		}
		rows = append(rows, providerRow{
			ID: p.ID, Name: p.Name, BaseURL: p.BaseURL, Enabled: p.Enabled,
			KeyRef: credentialSource(p.APIKeyRef), HasModel: serves,
			Models: p.Models,
		})
		if p.ID == routedProvider {
			diag["routed_provider"] = map[string]any{"id": p.ID, "name": p.Name, "base_url": p.BaseURL, "enabled": p.Enabled, "key_source": credentialSource(p.APIKeyRef)}
		}
	}
	diag["providers"] = rows
	return diag
}

// boundedAttemptError clips a transport error for the journal marker; the
// full diagnostics live in the kernel log, the event only needs the cause.
func boundedAttemptError(err error) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	if len(message) > 200 {
		return message[:200]
	}
	return message
}

// emitModelAttempt journals one model.attempt marker straight through the
// event outbox. The deterministic workflow numbers its own events
// sequentially (scope/event/NNNNNN); these activity-side markers live under a
// separate namespace keyed by the Temporal scheduled event id + attempt, so
// they never collide with the workflow sequence. The nanosecond suffix makes
// each execution occurrence its own event: re-running the same attempt (task
// redelivery) must not re-emit the same event_id with a fresh OccurredAt —
// the journal would reject it as «same id, different content» and wedge the
// outbox behind the poison row. Outbox redeliveries of an already-enqueued
// row stay idempotent: the row's payload is frozen at enqueue time.
// Best-effort by design: an outbox failure must not fail the model call itself.
func (a *Activities) emitModelAttempt(ctx context.Context, request ModelRequest, attempt int, activityID string, reason string, streamMs int64, streamErr string) {
	if a.Events == nil || request.RunID == "" {
		return
	}
	now := time.Now().UTC()
	eventID := fmt.Sprintf("%s/model-attempt/%s/%d/%d", eventScope(a.SourceID, request.Project, request.RunID), activityID, attempt, now.UnixNano())
	if reason == "stream_fallback" {
		eventID += "/fallback"
	}
	data := map[string]any{"turn": request.Turn, "model": request.Model, "attempt": attempt, "reason": reason}
	if streamMs > 0 {
		data["stream_ms"] = streamMs
	}
	if streamErr != "" {
		data["error"] = streamErr
	}
	event := observation.Event{
		Schema: observation.Schema, EventID: eventID, OccurredAt: now,
		Source:  observation.Source{ID: a.SourceID, Integration: "temporality-agent-kernel", Version: "0.1"},
		Context: observation.Context{Project: request.Project, Run: request.RunID, Actor: observation.Actor{ID: "system", Type: "agent"}},
		Type:    "model.attempt", Data: data,
	}
	if err := event.Validate(); err != nil {
		return
	}
	// Enqueue is a local buffer write, not a network call; a failure only
	// costs the marker, never the attempt.
	_ = a.Events.Enqueue(ctx, event)
}

// emitModelRoute journals the routing decision of one call_model invocation
// (model.attempt/route): which provider (or the env fallback) served the
// call. Operators triaging «диагностика зелёная, а ран красный» need this —
// the tested provider and the serving one are often different. Best-effort,
// same outbox namespace as the attempt markers with its own id suffix so it
// never collides with them.
func (a *Activities) emitModelRoute(ctx context.Context, request ModelRequest, activityID, route string) {
	if a.Events == nil || request.RunID == "" || route == "" {
		return
	}
	// Occurrence-unique id (see emitModelAttempt): an activity retry re-runs
	// routing, and even the same route must not collide with the first
	// emission's event_id — only OccurredAt differs, which poisons the queue.
	now := time.Now().UTC()
	eventID := fmt.Sprintf("%s/model-attempt/%s/route/%s/%d", eventScope(a.SourceID, request.Project, request.RunID), activityID, strings.ReplaceAll(route, " ", "-"), now.UnixNano())
	event := observation.Event{
		Schema: observation.Schema, EventID: eventID, OccurredAt: now,
		Source:  observation.Source{ID: a.SourceID, Integration: "temporality-agent-kernel", Version: "0.1"},
		Context: observation.Context{Project: request.Project, Run: request.RunID, Actor: observation.Actor{ID: "system", Type: "agent"}},
		Type:    "model.attempt", Data: map[string]any{"turn": request.Turn, "model": request.Model, "reason": "routed", "route": route},
	}
	if err := event.Validate(); err != nil {
		return
	}
	_ = a.Events.Enqueue(ctx, event)
}

// sandboxRequest assembles the run_command sandbox request: the read-only
// and network posture of the run plus the resolved profile overrides
// (docs/sandbox-profiles.md §3.3). Network posture comes from the worker-wide
// field PrepareRun keeps in sync with the current run (pre-existing behavior).
func (a *Activities) sandboxRequest(request ToolRequest, command []string, timeout int, secretEnv []string) (sandbox.Request, error) {
	net := ""
	if a.NetworkAccess {
		net = "bridge"
	}
	req := sandbox.Request{
		Workspace:      request.WorkspacePath,
		WorkingDir:     request.WorkingFolder,
		Command:        command,
		TimeoutSeconds: timeout,
		ReadOnly:       request.ReadOnly || request.Role == "reviewer" || request.Role == "qa",
		Network:        net,
		Env:            secretEnv,
		// No profile, no explicit mode: the classic Docker container
		// (docs/sysbox-sandbox.md §3.1).
		RuntimeMode: sandbox.RuntimeStandard,
		// Run-scoped /scratch: files written there survive between the run's
		// commands and are swept by age after the run is over. Keyed by
		// project/run so concurrent runs never share files.
		ScratchKey: sandbox.SanitizeScratchToken(request.Project) + "/" + sandbox.SanitizeScratchToken(request.RunID),
		// Observability labels (docs/sandbox-storage.md): the health endpoint
		// lists running sandboxes with their run/agent/actor so the dashboard
		// can show who consumes the host.
		Labels: sandboxLabels(request),
	}
	// Egress control (docs/agent-behavior-monitoring.md §7): the public-network
	// toggle and the allowlist are INDEPENDENT axes. An allowlist-only agent
	// (network off, specific destinations listed) still gets the internal
	// network + its proxy port — the port allows exactly the listed entries
	// and nothing else. Without the egress stack, the legacy bridge behavior
	// stays.
	proxyEnv, hasPort := a.EgressProxyEnv(request.AgentID)
	if hasPort {
		// req.Network was already captured in the literal above — override the
		// FIELD, not the local: the sandbox must land on the internal network
		// where the egress-proxy name resolves.
		req.Network = sandbox.SandboxInternalNetworkName
		req.Env = append(req.Env, proxyEnv...)
	}
	if spec := request.Sandbox; spec != nil {
		if spec.Disabled {
			// The uniform switch (docs/sandbox-profiles.md §4.3 spirit): never
			// silently substitute another image for an assigned but disabled
			// profile — name the fix instead.
			return sandbox.Request{}, temporal.NewNonRetryableApplicationError(
				fmt.Sprintf("sandbox profile %q is disabled — enable it in Settings → Sandbox profiles", spec.Profile), "SandboxProfileDisabled", nil)
		}
		if spec.Image == "" {
			// Never silently substitute the installation image for an assigned
			// profile (docs/sandbox-profiles.md §4.3): a QA run needs Node, and a
			// quiet fallback to the Go image would fail its commands in confusing
			// ways instead of naming the fix.
			return sandbox.Request{}, temporal.NewNonRetryableApplicationError(
				fmt.Sprintf("sandbox profile %q is not built or missing — build it in Settings → Sandbox profiles", spec.Profile), "SandboxProfileNotBuilt", nil)
		}
		req.Image = spec.Image
		req.Memory = spec.Memory
		req.CPUs = spec.CPUs
		req.ScratchSize = spec.ScratchSize
		req.TmpSize = spec.TmpSize
		req.CacheEnv = spec.CacheEnv
		req.DockerSocket = spec.DockerSocket
		// Runtime mode (docs/sysbox-sandbox.md §3.1): parsed at the execution
		// boundary and fail-closed on anything unknown — a silent fallback to
		// standard would run the agent under a different isolation contour than
		// the profile configures.
		mode, err := sandbox.ParseRuntimeMode(spec.RuntimeMode)
		if err != nil {
			return sandbox.Request{}, temporal.NewNonRetryableApplicationError(
				fmt.Sprintf("sandbox profile %q: %v", spec.Profile, err), "SandboxRuntimeModeInvalid", nil)
		}
		req.RuntimeMode = mode
	}
	// Filesystem policy enforcement (docs/filesystem-policy.md §5.3): the
	// same frozen snapshot the native tools consult, compiled to Landlock
	// rules inside the sandbox. KERNEL_SANDBOX_LANDLOCK=off is the operator's
	// explicit lab escape — the wrapper is skipped loudly in the request
	// shape (nil policy), never silently downgraded per call.
	if request.Filesystem != nil && !request.Filesystem.Unrestricted() && env("KERNEL_SANDBOX_LANDLOCK", "") != "off" {
		// Wire mirror at the runner boundary (kernel/sandbox.FilesystemPolicy):
		// identical JSON, no storage-package dependency in the runner.
		req.Filesystem = &sandbox.FilesystemPolicy{
			Read: request.Filesystem.Read, Write: request.Filesystem.Write, Deny: request.Filesystem.Deny,
		}
		req.PolicyVersion = request.PolicyVersion
		req.LauncherPath = env("KERNEL_SANDBOX_LAUNCHER", "/usr/local/bin/landlock-launcher")
	}
	return req, nil
}

// EgressProxyEnv returns the HTTP(S)_PROXY env entries pointing the sandbox
// at the agent's dedicated egress-proxy port, and whether the agent has an
// egress identity at all. nil/false = the egress stack is not deployed (no
// ports file) — the legacy bridge network stays. The default port (deny-all)
// is used only for runs without an agent.
func (a *Activities) EgressProxyEnv(agentID string) ([]string, bool) {
	if a.Sandbox == nil || a.Sandbox.SandboxRoot() == "" {
		return nil, false
	}
	raw, err := os.ReadFile(filepath.Join(a.Sandbox.SandboxRoot(), "egress", "ports.json"))
	if err != nil {
		return nil, false
	}
	var ports map[string]int
	if json.Unmarshal(raw, &ports) != nil {
		return nil, false
	}
	port, ok := ports[agentID]
	if !ok {
		// An agent unknown to the egress config (network-off without an
		// allowlist) has no business on the internal network.
		return nil, false
	}
	if port == 0 {
		return nil, false
	}
	proxy := fmt.Sprintf("http://egress-proxy:%d", port)
	return []string{
		"HTTP_PROXY=" + proxy, "HTTPS_PROXY=" + proxy,
		"http_proxy=" + proxy, "https_proxy=" + proxy,
		"NO_PROXY=localhost,127.0.0.1",
	}, true
}

// sandboxLabels tags a sandbox container with the run identity: only non-empty
// values are emitted so ad-hoc runs without an agent definition still work.
func sandboxLabels(request ToolRequest) map[string]string {
	labels := map[string]string{}
	for key, value := range map[string]string{
		"temporality.project": request.Project,
		"temporality.run":     request.RunID,
		"temporality.agent":   request.AgentID,
		"temporality.actor":   request.ActorID,
	} {
		if value != "" {
			labels[key] = value
		}
	}
	return labels
}

func (a *Activities) RunTool(ctx context.Context, request ToolRequest) (result ToolResult, err error) {
	// Trace originals FIRST, describe-only drop SECOND (docs/harness-settings.md):
	// whatever the tool attached as vision blocks, the original pixels are
	// persisted for the human run trace — in pixels mode the blocks go to the
	// model AND to disk, in describe-only mode the blocks are converted to text
	// and dropped from the result but the original survives for the trace. One
	// choke point for every image tool (browser screenshot, fetch_image,
	// view_image).
	defer func() {
		if len(result.Images) > 0 {
			result.TraceImages = a.persistTraceImages(request, result.Images)
		}
		if request.VisionDescribe && len(result.Images) > 0 {
			result = a.describeToolImages(ctx, result)
		}
	}()
	// Heartbeat живёт на верхнем уровне RunTool, а не только в background-ветке
	// run_command (kernel/agent/timeouts.go: отмена доходит до активности только
	// через heartbeat-ответы). Пульс поддерживает доставку отмены у всех
	// инструментов и сбрасывает таймер прогресса Temporal — иначе долгий
	// инструмент убивается по StartToClose с effect=uncertain, а его горутина
	// остаётся зомби, продолжая команду без контроля.
	heartbeatDone := make(chan struct{})
	defer close(heartbeatDone)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-heartbeatDone:
				return
			case <-time.After(20 * time.Second):
				activity.RecordHeartbeat(ctx)
			}
		}
	}()
	if len(request.AllowedTools) > 0 && !allowedForAgent(request.AllowedTools, request.Name) {
		// Defense in depth: the workflow already filters the tools advertised to
		// the model; this rejects calls to tools outside the agent's allowlist.
		return ToolResult{}, temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("tool %q is not allowed for this agent", request.Name), "ToolNotAllowed", nil)
	}
	if allowedForAgent(request.DeniedTools, request.Name) {
		// Capability enforcement: tools disabled by the agent definition are
		// neither advertised nor executable, regardless of the allowlist.
		return ToolResult{}, temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("tool %q is disabled for this agent", request.Name), "ToolNotAllowed", nil)
	}
	// Unified Execution Dispatcher (§8.2): операции, затрагивающие Execution
	// Target, авторизуются мандатом до исполнения (§20.10 — без обходных
	// путей). local_* авторизуются мостом gateway (канонический Tool Request),
	// здесь — sandbox-операции встроенной среды.
	if operation, ok := executionToolOperation(request.Name); ok && a.Authorizer != nil {
		path, _ := request.Arguments["path"].(string)
		if _, err := a.Authorizer.AuthorizeExecution(ctx, ExecutionOp{
			Actor:     request.ActorID,
			RunID:     request.RunID,
			AgentID:   request.AgentID,
			Operation: operation,
			Path:      path,
		}); err != nil {
			// Отказ — окончательный исход: повтор не поможет без нового мандата.
			return ToolResult{}, temporal.NewNonRetryableApplicationError(err.Error(), "MandateDenied", nil)
		}
	}
	switch request.Name {
	case "echo":
		value, _ := request.Arguments["text"].(string)
		if value == "" {
			return ToolResult{}, errors.New("echo requires text")
		}
		return ToolResult{Content: value}, nil
	case "local_shell", "local_docker", "local_compose", "local_http", "local_files":
		// Локальное исполнение (§5.2 плана UX): канонический Tool Request узла
		// и ожидание результата живут в gateway; ошибка приходит текстом —
		// ход не умирает, модель адаптируется (отмена/отказ — окончательные
		// исходы, повторное исполнение исключено идемпотентным запросом).
		if a.LocalExec == nil {
			return ToolResult{Content: "error: local execution is not configured for this kernel"}, nil
		}
		out, err := a.LocalExec.RunLocalTool(ctx, LocalToolCall{
			ToolName:    request.Name,
			Arguments:   request.Arguments,
			OwnerID:     request.ActorID,
			Project:     request.Project,
			TaskID:      request.TaskID,
			AgentID:     request.AgentID,
			OperationID: request.OperationID,
			RunID:       request.RunID,
		})
		if err != nil {
			// Недоступность среды (§7.3 universal-workstation-model): структурный
			// результат с кодом, а не текст «error: …» — агент видит причину и
			// признак временности, ход продолжается доступными инструментами.
			if unavail, ok := AsExecutorUnavailable(err); ok {
				return ToolResult{Content: unavail.Result()}, nil
			}
			return ToolResult{Content: "error: " + err.Error()}, nil
		}
		return ToolResult{Content: out}, nil
	case "run_command":
		if !sandboxRunCapable(a.Sandbox, request.Sandbox) {
			// The capability is the run's OWN sandbox: its assigned profile, or
			// the installation-default image for profile-less runs. An assigned
			// profile passes this gate even when disabled or unbuilt — the call
			// then fails below with the explicit error that names the fix (§4.3).
			return ToolResult{}, errors.New("sandbox is not configured")
		}
		command, err := stringArgs(request.Arguments["command"])
		if err != nil {
			// Argument validation happens before anything executes: the failure is
			// deterministic, has no side effect, and is fixable by the caller, so it
			// must be neither retried nor reported as an uncertain effect.
			return ToolResult{}, temporal.NewNonRetryableApplicationError(err.Error(), "InvalidToolArguments", nil)
		}
		timeout := 0
		if value, ok := request.Arguments["timeout_sec"].(float64); ok {
			timeout = int(value)
		}
		background, _ := request.Arguments["background"].(bool)
		if background {
			// Docs/agent-async-operations.md: the command detaches into the run
			// container and the RESULT arrives later as an automatic follow-up
			// turn — the model keeps working meanwhile. The activity still runs
			// the full duration (same console streaming, same behavior guard);
			// the workflow holds its future instead of blocking the turn on it.
			// Heartbeat поднят на верхнем уровне RunTool — здесь он уже идёт.
			attempt := 1
			if activity.IsActivity(ctx) {
				attempt = int(activity.GetInfo(ctx).Attempt)
			}
			if attempt > 1 {
				return a.attachBackgroundOperation(ctx, request, timeout)
			}
		}
		// Secrets resolve here — at the execution boundary: values go straight
		// into the container environment and never enter the model context.
		// The same values arm the behavior guard: after the command, the
		// output is scanned for leaked values (docs/agent-behavior-monitoring.md).
		secretEnv, deniedSecrets, sErr, scanSecrets, skippedSecrets, disabledSecrets := a.sandboxSecretEnv(ctx, request)
		if sErr != nil {
			return ToolResult{}, sErr
		}
		if len(deniedSecrets) > 0 {
			return ToolResult{Content: fmt.Sprintf("error: secrets not available for this agent: %s", strings.Join(deniedSecrets, ", "))}, nil
		}
		disabledNotice := ""
		if len(disabledSecrets) > 0 {
			// An operator switched these off: the run continues WITHOUT them —
			// the model is told which entries are missing so it can adapt, and
			// the journal carries the denial. One switched-off secret must not
			// kill every run that references it.
			disabledNotice = fmt.Sprintf("note: secret(s) %s are disabled by an operator — the command runs without them; if the command needs these credentials it may fail, report that honestly instead of guessing.", strings.Join(disabledSecrets, ", "))
		}
		if len(skippedSecrets) > 0 {
			// A broken name must not kill the run: colliding secrets are simply
			// not injected, and the model is told which ones and why.
			return ToolResult{Content: fmt.Sprintf("error: these secrets were not injected because their names collide on the same SECRET_ env var after sanitization: %s. Rename one of them in the workspace settings.", strings.Join(skippedSecrets, ", "))}, nil
		}
		a.guardScan(ctx, request, scanCommandArgs(strings.Join(command, " ")), scanSecrets)
		// Layer 2: semantic similarity of the command against the danger
		// corpus (docs/agent-behavior-monitoring.md §5). Silently absent
		// without the embedding model; the threshold defaults high — a score
		// here routes a case to the supervisor, it never blocks the call.
		if a.Embedder != nil && guardSuspicionThreshold() > 0 {
			a.guardScan(ctx, request, a.matchDangerCorpus(ctx, strings.Join(command, " "), guardSuspicionThreshold()), nil)
		}
		if faultAfterEffect(request.RunID, "run_command", request.OperationID) {
			// Fault injection for live reconciliation drills: run the command for
			// real (the effect lands), then report a worker-style crash so the
			// workflow records tool.failed with effect=uncertain.
			sbReq, err := a.sandboxRequest(request, command, timeout, secretEnv)
			if err != nil {
				return ToolResult{}, err
			}
			if _, err := a.Sandbox.Execute(ctx, sbReq); err != nil {
				return ToolResult{}, err
			}
			return ToolResult{}, fmt.Errorf("injected worker crash after effect (operation %s)", request.OperationID)
		}
		sbReq, err := a.sandboxRequest(request, command, timeout, secretEnv)
		if err != nil {
			return ToolResult{}, err
		}
		if background {
			// The wrapper records the pid and exit code in the run scratch:
			// kill needs the pid, a worker restart needs the code (attach path
			// above). Output still streams through the docker exec pipe.
			// Background marks the detached budget: 900s default / 1h ceiling
			// instead of the foreground 300s / 15 minutes.
			sbReq.Background = true
			sbReq.Command = sandbox.OpShellWrapper(request.OperationID, command)
			sbReq.Env = append(sbReq.Env, sandbox.OpMarkerEnv(request.OperationID))
		}
		// Live console (v2-consolidated.md §6): when a registry and an
		// operation id exist, stdout/stderr chunks stream into the in-memory
		// tail buffer as the command runs — no journal write, no file, no
		// database (§11.1 defers persistent storage). A nil registry keeps
		// the classic wait-for-completion behavior.
		sbReq.OnOutput = a.Console.Hook(request.Project, request.OperationID)
		// Процессные события (§6.3): граница sandbox-исполнения; аргументы —
		// с маскированием чувствительных значений; источник — runtime (§6.6:
		// исполнитель подтверждает факт сам). Scope честен: адаптер видит только
		// запущенные через него процессы (§6.4), не дерево ОС.
		factCtx := a.factContext(request, "shell.exec")
		processFact := sandboxProcessFact(command)
		processStartedAt := time.Now().UTC()
		a.emitFact(execstream.ProcessStarted(processStartedAt, factCtx, processFact))
		result, err := a.Sandbox.Execute(ctx, sbReq)
		if err != nil {
			ended := processFact
			ended.DurationMs = time.Since(processStartedAt).Milliseconds()
			ended.Reason = execstream.RedactError(err)
			ended.Result = execstream.StatusFailed
			var timeoutErr *sandbox.CommandTimeoutError
			switch {
			case errors.As(err, &timeoutErr):
				a.emitFact(execstream.ProcessTimeout(time.Now().UTC(), factCtx, ended))
			case errors.Is(err, context.Canceled):
				ended.Reason = "cancelled"
				a.emitFact(execstream.ProcessTerminated(time.Now().UTC(), factCtx, ended))
			default:
				a.emitFact(execstream.ProcessFailed(time.Now().UTC(), factCtx, ended))
			}
			if background {
				if errors.As(err, &timeoutErr) {
					// The budget ran out — a definitive outcome for this attempt,
					// never retried into a re-run. The partial effect stays
					// uncertain and flows to reconciliation.
					return ToolResult{}, temporal.NewApplicationError(err.Error(), "BackgroundOpTimeout", nil)
				}
			}
			return ToolResult{}, err
		}
		if a.Console != nil {
			a.Console.Done(request.Project, request.OperationID, result.ExitCode)
		}
		exitCode := result.ExitCode
		// §6.3: терминальное событие процесса; §6.4: git-детекция по команде и
		// записанному выводу (SHA/ветка/конфликты подтверждаются выводом).
		ended := processFact
		ended.ExitCode = &exitCode
		ended.DurationMs = time.Since(processStartedAt).Milliseconds()
		if exitCode == 0 {
			ended.Result = execstream.StatusCompleted
			a.emitFact(execstream.ProcessExited(time.Now().UTC(), factCtx, ended))
		} else {
			ended.Result = execstream.StatusFailed
			ended.Reason = "command exited with a non-zero exit code"
			a.emitFact(execstream.ProcessFailed(time.Now().UTC(), factCtx, ended))
		}
		if gitFact, ok := execstream.DetectGitCommand(strings.Join(command, " "), "/workspace"); ok {
			gitFact = execstream.GitFactFromOutput(gitFact, result.Output, &exitCode)
			for _, event := range execstream.GitEvents(time.Now().UTC(), factCtx, gitFact) {
				a.emitFact(event)
			}
		}
		if len(scanSecrets) > 0 {
			a.guardScan(ctx, request, scanSecretValues(result.Output, scanSecrets), nil)
		}
		content := fmt.Sprintf("exit_code=%d\n%s", result.ExitCode, result.Output)
		if disabledNotice != "" {
			content = disabledNotice + "\n" + content
		}
		return ToolResult{Content: content, ExitCode: &exitCode}, nil
	case "kill_operation":
		// Cancels one of THIS run's background operations (docs/agent-async-operations.md):
		// the process tree is signalled inside the run container; the run_command
		// activity watching the command resolves with the kill outcome and the
		// regular completion notification tells the model what happened.
		opID, _ := request.Arguments["operation_id"].(string)
		opID = strings.TrimSpace(opID)
		if opID == "" {
			return ToolResult{}, temporal.NewNonRetryableApplicationError("operation_id is required", "InvalidToolArguments", nil)
		}
		if a.Sandbox == nil {
			return ToolResult{Content: "error: sandbox is not configured"}, nil
		}
		scratchKey := sandbox.SanitizeScratchToken(request.Project) + "/" + sandbox.SanitizeScratchToken(request.RunID)
		killed, err := a.Sandbox.KillOperation(scratchKey, opID)
		if err != nil {
			return ToolResult{Content: fmt.Sprintf("error: kill failed for %s: %v", opID, err)}, nil
		}
		if !killed {
			return ToolResult{Content: fmt.Sprintf("Operation %s: no live process found (already finished or unknown id). Check the completion notifications.", opID)}, nil
		}
		// Факт остановки (§6.3): процесс принудительно завершён; связь — с
		// оперицей фонового процесса, а не с вызовом kill.
		termCtx := a.factContext(request, "process.terminate")
		termCtx.OperationID = opID
		a.emitFact(execstream.ProcessTerminated(time.Now().UTC(), termCtx, execstream.ProcessFact{
			Reason: "terminated by kill_operation", Result: execstream.StatusCancelled,
		}))
		return ToolResult{Content: fmt.Sprintf("Termination signalled to operation %s. Its completion notification will report the final state.", opID)}, nil
	case "read_file":
		return a.handleReadFile(request)
	case "write_file":
		return a.handleWriteFile(request)
	case "edit_file":
		return a.handleEditFile(request)
	case "web_fetch":
		return a.handleWebFetchWithFacts(ctx, request)
	case "web_search":
		return a.handleWebSearch(ctx, request)
	case "view_image":
		return a.handleViewImage(request)
	case "inspect_image":
		return a.handleInspectImage(ctx, request)
	case "fetch_image":
		return a.handleFetchImage(ctx, request)
	case "browser":
		return a.handleBrowser(ctx, request)
	case "list_triggers":
		return a.handleListTriggers(ctx, request)
	case "agents":
		return a.handleAgents(ctx, request)
	case "human_contacts":
		return a.handleHumanContacts(ctx, request)
	case "send_file":
		return a.handleSendFile(ctx, request)
	case "present":
		return a.handlePresent(ctx, request)
	case "create_presentation":
		return a.handleCreatePresentation(ctx, request)
	case "update_presentation":
		return a.handleUpdatePresentation(ctx, request)
	case "attach_artifact":
		return a.handleAttachArtifact(ctx, request)
	case "get_presentation":
		return a.handleGetPresentation(ctx, request)
	case "get_capabilities":
		return a.handleGetCapabilities(ctx, request)
	case "create_trigger":
		return a.handleCreateTrigger(ctx, request)
	case "update_trigger":
		return a.handleUpdateTrigger(ctx, request)
	case "delete_trigger":
		return a.handleDeleteTrigger(ctx, request)
	case "skill_search":
		return a.handleSkillSearch(ctx, request)
	case "user_remember":
		return a.handleUserRemember(ctx, request)
	case "artifact_search":
		return a.handleArtifactSearch(ctx, request)
	case "artifact_read":
		return a.handleArtifactRead(ctx, request)
	case "artifact_feedback":
		return a.handleArtifactFeedback(ctx, request)
	case "artifact_create":
		return a.handleArtifactCreate(ctx, request)
	case "artifact_update":
		return a.handleArtifactUpdate(ctx, request)
	case "artifact_submit":
		return a.handleArtifactSubmit(ctx, request)
	case "artifact_deprecate":
		return a.handleArtifactDeprecate(ctx, request)
	case "artifact_return_to_draft":
		return a.handleArtifactReturnToDraft(ctx, request)
	case "todo_list":
		return a.handleTodoList(ctx, request)
	case "todo_add":
		return a.handleTodoAdd(ctx, request)
	case "todo_update":
		return a.handleTodoUpdate(ctx, request)
	case "todo_done":
		return a.handleTodoDone(ctx, request)
	case "todo_delete":
		return a.handleTodoDelete(ctx, request)
	case "secret_list":
		return a.handleSecretList(ctx, request)
	case "knowledge_lookup":
		return a.handleKnowledgeLookupTool(ctx, request)
	case "knowledge_explore":
		return a.handleKnowledgeExploreTool(ctx, request)
	case "saga_register":
		return a.handleSagaRegister(ctx, request)
	case "saga_attach":
		return a.handleSagaAttach(ctx, request)
	case "saga_list":
		return a.handleSagaList(ctx, request)
	case "usage_report":
		return a.handleUsageReport(ctx, request)
	case "get_collaborators":
		return a.handleGetCollaborators(ctx, request)
	case "user_info":
		return a.handleUserInfo(ctx, request)
	case "skill_inspect", "skill_validate", "skill_history", "skill_executions", "skill_memory":
		return a.handleSkillAction(ctx, request)
	case "skill_propose":
		return a.handleSkillPropose(ctx, request)
	case "agent_propose":
		return a.handleAgentPropose(ctx, request)
	case "skill_evaluate":
		return a.handleSkillEvaluate(ctx, request)
	case "skill_diff":
		return a.handleSkillDiff(ctx, request)
	case "run_search":
		return a.handleRunSearch(ctx, request)
	case "trace_read":
		return a.handleTraceRead(ctx, request)
	default:
		if IsExecutionTool(request.Name) {
			// Единая поверхность исполнения (Unified Execution §5.2): тир рана
			// получает execution.* при наличии моста RemoteExecutor — маршрутизация
			// по типу среды, Mandate-контур и Session Manager живут в gateway. Как и
			// local_*, ошибка приходит текстом: ход не умирает, модель адаптируется;
			// отказ контура полномочий — окончательный исход (NonRetryable: повтор
			// без нового мандата не поможет, §8.2).
			if a.RemoteExec == nil {
				return ToolResult{Content: "error: execution tools are not configured for this kernel"}, nil
			}
			out, err := RunExecutionTool(ctx, a.RemoteExec, RemoteToolCall{
				ToolName:    request.Name,
				Arguments:   request.Arguments,
				UserID:      request.ActorID,
				RunID:       request.RunID,
				AgentID:     request.AgentID,
				Project:     request.Project,
				OperationID: request.OperationID,
			})
			if err != nil {
				if IsExecutionDenial(err) {
					return ToolResult{}, temporal.NewNonRetryableApplicationError(err.Error(), "MandateDenied", nil)
				}
				return ToolResult{Content: "error: " + err.Error()}, nil
			}
			return ToolResult{Content: out}, nil
		}
		if a.MCP != nil && a.MCP.HasTool(request.Name) {
			if faultAfterEffect(request.RunID, request.Name, request.OperationID) {
				// The effect must really commit before the "crash": the drill
				// exercises the window where the side effect landed but no
				// terminal event will ever arrive. The idempotency key keeps a
				// later operator-driven re-issue from duplicating it.
				if _, err := a.MCP.Call(ctx, request.Name, request.Arguments, request.OperationID); err != nil {
					return ToolResult{}, err
				}
				return ToolResult{}, fmt.Errorf("injected worker crash after effect (operation %s)", request.OperationID)
			}
			content, err := a.MCP.Call(ctx, request.Name, request.Arguments, request.OperationID)
			return ToolResult{Content: content}, err
		}
		return ToolResult{}, fmt.Errorf("tool %q is not registered", request.Name)
	}
}

// backgroundAttachPoll is the attach loop's state-probe interval; a package
// var so tests can shrink the wait.
var backgroundAttachPoll = 3 * time.Second

// backgroundAttachLostGrace bounds how long the attach loop tolerates state
// probe failures (a docker daemon blip) before declaring the operation
// lost/unknown; a package var so tests can shrink the window.
var backgroundAttachLostGrace = 30 * time.Second

// backgroundAttachNotice explains the empty console stream to a reader who
// subscribed around the worker restart: the output pipe lived inside the old
// worker process, so the bytes are gone — only the exit code survives.
const backgroundAttachNotice = "(attached after a worker restart — the live output was lost with the old worker; this stream reports the exit code only)\n"

// attachBackgroundOperation is the retry run_command background path: the
// worker died mid-command. NEVER re-execute: a retried yarn install corrupts
// node_modules and burns the registry. Attach instead: wait for the exit-code
// file the wrapper writes (the process kept running in the run container).
// The console entry is re-registered here — the restart wiped the registry,
// and a UI subscriber to this operation would otherwise stare at an entry
// that no writer ever touches; the notice tells them why the stream is
// empty, and Done delivers the exit code when the probe resolves.
//
// Outcomes (docs/agent-async-operations.md) are three-way and honest: the
// recorded exit code, continued waiting on a live process, or an explicit
// lost/unknown. Lost and timed-out outcomes surface as typed activity errors,
// so the workflow records tool.failed with effect=uncertain and the
// reconciliation wall owns the decision — never a false exit 0, never a
// re-run of the command.
func (a *Activities) attachBackgroundOperation(ctx context.Context, request ToolRequest, timeout int) (ToolResult, error) {
	scratchKey := sandbox.SanitizeScratchToken(request.Project) + "/" + sandbox.SanitizeScratchToken(request.RunID)
	// The attach wait uses the detached budget: the caller's timeout_sec
	// clamped to the background ceiling (1h), the background default (900s)
	// when the model passed none — never the foreground 15-minute budgets.
	timeout = sandbox.CommandTimeoutBackground(timeout)
	// Measured from the operation's own start when its pid marker survived,
	// so a worker restart never stretches the timeout the model was promised.
	// Without the marker the budget restarts from now: the alternative —
	// killing a possibly-live process on a guessed clock — is worse.
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	if a.Console != nil && request.OperationID != "" {
		a.Console.Hook(request.Project, request.OperationID)
		a.Console.Write(request.Project, request.OperationID, "stdout", []byte(backgroundAttachNotice))
	}
	probeFailuresSince := time.Time{}
	for {
		state, err := a.Sandbox.OperationState(scratchKey, request.OperationID)
		if err == nil {
			probeFailuresSince = time.Time{}
			if !state.StartedAt.IsZero() {
				deadline = state.StartedAt.Add(time.Duration(timeout) * time.Second)
			}
			if state.Finished {
				if activity.IsActivity(ctx) {
					if logger := activity.GetLogger(ctx); logger != nil {
						logger.Info("background operation attached after worker restart", "operation", request.OperationID, "exit", state.ExitCode)
					}
				}
				if a.Console != nil && request.OperationID != "" {
					a.Console.Done(request.Project, request.OperationID, state.ExitCode)
				}
				exitCode := state.ExitCode
				return ToolResult{Content: fmt.Sprintf("exit_code=%d\n(output not available: the worker restarted while the command ran)", exitCode), ExitCode: &exitCode}, nil
			}
			if !state.Running && !state.Alive {
				// The process vanished without recording a result: crashed,
				// killed outside kill_operation, or lost with its container.
				return ToolResult{}, a.backgroundLost(request, "the process is gone and left no exit code")
			}
		} else if ctx.Err() != nil {
			return ToolResult{}, ctx.Err()
		} else {
			// Probe failures may be a daemon blip: give the state a grace
			// window before declaring the operation unreachable.
			if probeFailuresSince.IsZero() {
				probeFailuresSince = time.Now()
			}
			if time.Since(probeFailuresSince) > backgroundAttachLostGrace {
				return ToolResult{}, a.backgroundLost(request, fmt.Sprintf("its container or the docker daemon is unreachable: %v", err))
			}
		}
		if time.Now().After(deadline) {
			// The budget the command was promised is spent. Terminate what is
			// left (the first-attempt path kills the container at the same
			// moment) and report an uncertain effect — never a re-run.
			_, _ = a.Sandbox.KillOperation(scratchKey, request.OperationID)
			if a.Console != nil && request.OperationID != "" {
				a.Console.Write(request.Project, request.OperationID, "stderr", []byte("timed out — the process was terminated\n"))
				a.Console.Done(request.Project, request.OperationID, 137)
			}
			return ToolResult{}, temporal.NewApplicationError(fmt.Sprintf("background operation %s exceeded its %d second timeout; the process was terminated and its partial effect is uncertain", request.OperationID, timeout), "BackgroundOpTimeout", nil)
		}
		select {
		case <-ctx.Done():
			return ToolResult{}, ctx.Err()
		case <-time.After(backgroundAttachPoll):
			if activity.IsActivity(ctx) {
				activity.RecordHeartbeat(ctx)
			}
		}
	}
}

// backgroundLost resolves an attach whose operation cannot be accounted for:
// no recorded exit code and no reachable process. The typed error stops the
// activity retry ladder (a retry would attach to the same nothing) while
// staying retryable-class for effect accounting — tool.failed lands with
// effect=uncertain and the reconciliation wall owns the decision.
func (a *Activities) backgroundLost(request ToolRequest, detail string) error {
	if a.Console != nil && request.OperationID != "" {
		a.Console.Write(request.Project, request.OperationID, "stderr", []byte("state lost/unknown — "+detail+"\n"))
		a.Console.Done(request.Project, request.OperationID, 137)
	}
	return temporal.NewApplicationError(fmt.Sprintf("background operation %s is lost/unknown: %s; its effect is uncertain — reconcile it if the effect matters", request.OperationID, detail), "BackgroundOpLost", nil)
}

func allowedForAgent(allowed []string, name string) bool {
	for _, candidate := range allowed {
		if candidate == name {
			return true
		}
	}
	return false
}

// Trigger tool handlers — call the kernel's own HTTP API.

func (a *Activities) handleListTriggers(ctx context.Context, request ToolRequest) (ToolResult, error) {
	project := request.Project
	if project == "" {
		return ToolResult{Content: "error: project not set"}, nil
	}
	url := fmt.Sprintf("%s/v1/workspace/projects/%s/triggers", a.WorkspaceURL, project)
	body, status, err := a.workspaceDo(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: list triggers failed (HTTP %d): %s", status, truncate(body, 400))}, nil
	}
	return ToolResult{Content: body}, nil
}

func (a *Activities) handleCreateTrigger(ctx context.Context, request ToolRequest) (ToolResult, error) {
	name, _ := request.Arguments["name"].(string)
	typ, _ := request.Arguments["type"].(string)
	prompt, _ := request.Arguments["prompt"].(string)
	if name == "" || typ == "" || prompt == "" {
		return ToolResult{Content: "error: name, type, and prompt are required"}, nil
	}
	config := map[string]any{"prompt": prompt}
	if cron, ok := request.Arguments["cron"].(string); ok && cron != "" {
		config["cron"] = cron
	}
	if path, ok := request.Arguments["path"].(string); ok && path != "" {
		config["path"] = path
		config["prompt_template"] = prompt
		delete(config, "prompt")
	}
	if eventType, ok := request.Arguments["event_type"].(string); ok && eventType != "" {
		config["event_type"] = eventType
		// Event filters (workspace.EventConfig): actor_id / actor_type /
		// project / data.<field> — the server validates the vocabulary.
		if filters, ok := request.Arguments["filter"].(map[string]any); ok && len(filters) > 0 {
			clean := make(map[string]string, len(filters))
			for key, value := range filters {
				if s, ok := value.(string); ok && s != "" {
					clean[key] = s
				}
			}
			if len(clean) > 0 {
				config["filter"] = clean
			}
		}
	}
	trigger := map[string]any{
		"project_id": request.Project,
		"name":       name,
		"type":       typ,
		"enabled":    true,
		"config":     config,
	}
	if agentID, ok := request.Arguments["agent_id"].(string); ok && agentID != "" {
		trigger["agent_id"] = agentID
	}
	body, status, err := a.workspaceDo(ctx, http.MethodPost, a.WorkspaceURL+"/v1/workspace/triggers", trigger)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: create trigger failed (HTTP %d): %s", status, truncate(body, 400))}, nil
	}
	return ToolResult{Content: body}, nil
}

func (a *Activities) handleUpdateTrigger(ctx context.Context, request ToolRequest) (ToolResult, error) {
	triggerID, _ := request.Arguments["trigger_id"].(string)
	if triggerID == "" {
		return ToolResult{Content: "error: trigger_id is required"}, nil
	}
	update := map[string]any{}
	if enabled, ok := request.Arguments["enabled"].(bool); ok {
		update["enabled"] = enabled
	}
	if name, ok := request.Arguments["name"].(string); ok && name != "" {
		update["name"] = name
	}
	if cron, ok := request.Arguments["cron"].(string); ok && cron != "" {
		update["config"] = map[string]any{"cron": cron}
	}
	if prompt, ok := request.Arguments["prompt"].(string); ok && prompt != "" {
		cfg, _ := update["config"].(map[string]any)
		if cfg == nil {
			cfg = map[string]any{}
		}
		cfg["prompt"] = prompt
		update["config"] = cfg
	}
	body, status, err := a.workspaceDo(ctx, http.MethodPost, a.WorkspaceURL+"/v1/workspace/triggers/"+triggerID, update)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: update trigger failed (HTTP %d): %s", status, truncate(body, 400))}, nil
	}
	return ToolResult{Content: body}, nil
}

func (a *Activities) handleDeleteTrigger(ctx context.Context, request ToolRequest) (ToolResult, error) {
	triggerID, _ := request.Arguments["trigger_id"].(string)
	if triggerID == "" {
		return ToolResult{Content: "error: trigger_id is required"}, nil
	}
	url := fmt.Sprintf("%s/v1/workspace/triggers/%s", a.WorkspaceURL, triggerID)
	body, status, err := a.workspaceDo(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: delete trigger failed (HTTP %d): %s", status, truncate(body, 400))}, nil
	}
	return ToolResult{Content: fmt.Sprintf("deleted trigger %s", triggerID)}, nil
}

// modelConfigFor resolves which provider serves a model for a project: it
// asks the workspace which of the project's visible providers lists the model
// and returns a ready llm.Config pointed at that provider. ok=false with a
// nil error is the clean negative "no provider serves this model" answer
// (cached); a non-nil error is a transport/server failure the caller may
// retry or fall back from.
// modelConfigForPinned resolves the config STRICTLY from the named provider:
// the agent card pins provider + model, and routing must honor the pin.
// The provider may not silently redirect to a different one that happens to
// declare the same model name. Refusals (unknown provider, disabled, model
// not declared, credential unresolvable) surface as loud, actionable errors.
//
// Transport-level failures (connection refused, timeouts — the kernel's own
// HTTP listener down during a stack restart while the Temporal worker already
// polls) AND gateway-style 502–504 answers (the workspace's {"booting":true}
// 503 while migrations still run, a proxy hiccup) retry here SILENTLY: no
// journal markers, no chat noise — the retry window just bridges the restart
// gap, and the Temporal retry ladder on top of the activity stretches it
// further. Both classes are infrastructure availability, not an answer about
// this model. A 4xx (404 model not served, 409 provider disabled) stays
// definitive: it retries nowhere and surfaces as the actionable routing
// error. Only a failure of every attempt surfaces, with the plain routing
// error.
func (a *Activities) modelConfigForPinned(ctx context.Context, project, providerID, model string) (llm.Config, string, error) {
	endpoint := fmt.Sprintf("%s/v1/workspace/model-config?model=%s&project=%s&provider=%s", a.WorkspaceURL, url.QueryEscape(model), url.QueryEscape(project), url.QueryEscape(providerID))
	deadline := time.Now().Add(30 * time.Second)
	for {
		body, status, err := a.workspaceDo(ctx, http.MethodGet, endpoint, nil)
		if err == nil && (status < 500 || status > 504) {
			return a.pinnedConfigFrom(body, status, providerID, model)
		}
		// Two flavors of the same story — the routing source is briefly gone:
		// (a) transport failures (connection refused — the listener is down),
		// (b) 502–504 answers from the server that IS up but not ready (the
		// workspace's {"booting":true} 503 while migrations run, a gateway
		// hiccup). Both are infrastructure, not an answer about THIS model:
		// retrying them silently bridges a stack restart, while a 4xx (404
		// model not served, 409 provider disabled) stays definitive —
		// retrying it would only add latency to an actionable error.
		transient := err != nil && isTransportError(err) || err == nil && status >= 502 && status <= 504
		if !transient || ctx.Err() != nil || time.Now().Add(routingRetryBackoff).After(deadline) {
			if err != nil {
				return llm.Config{}, "", fmt.Errorf("provider routing failed for model %q: %w", model, err)
			}
			return a.pinnedConfigFrom(body, status, providerID, model)
		}
		select {
		case <-ctx.Done():
			return llm.Config{}, "", fmt.Errorf("provider routing failed for model %q: %w", model, ctx.Err())
		case <-time.After(routingRetryBackoff):
		}
	}
}

// routingRetryBackoff is the silent retry pause between pinned-routing
// transport attempts: long enough to bridge a container restart's listener
// gap, short enough that a dead endpoint fails inside the activity's normal
// retry ladder without dragging the run.
const routingRetryBackoff = 2 * time.Second

// isTransportError reports whether the workspaceDo failure is a transport-
// level one (connection refused/reset, timeout, no route) worth a silent
// retry — as opposed to a server ANSWER (an HTTP status), which is definitive.
func isTransportError(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "no such host") ||
		strings.Contains(msg, "Client.Timeout") ||
		strings.Contains(msg, "broken pipe")
}

// modelConfigAnswer is the /v1/workspace/model-config payload. APIKey is a
// pointer because field PRESENCE is part of the contract: the endpoint hands
// plaintext only to the kernel's service principal — an absent api_key means
// the loopback identity was not recognized, and building a client on an
// empty bearer would only earn a bare 401 from the provider far from the
// cause. A present-but-empty api_key is a legitimate keyless provider.
type modelConfigAnswer struct {
	ProviderID   string  `json:"provider_id"`
	ProviderName string  `json:"provider_name"`
	BaseURL      string  `json:"base_url"`
	APIKey       *string `json:"api_key"`
	Model        string  `json:"model"`
	// Auth is the provider's credential kind (workspace.ProviderAuth*); the
	// only value the kernel acts on today is anthropic_oauth, which swaps the
	// client onto the native Anthropic Messages wire.
	Auth string `json:"auth,omitempty"`
	// MaxOutputTokens is the provider's per-model cap (docs/agents.md
	// §routing); 0 = the env/hard default applies.
	MaxOutputTokens       int `json:"max_output_tokens,omitempty"`
	MaxConcurrentRequests int `json:"max_concurrent_requests,omitempty"`
}

// applyModelOutputCap lets the per-model cap override the shared default:
// the kernel floor (TEMPORALITY_MODEL_MAX_OUTPUT_TOKENS, 16k) is
// conservative on purpose, and a capable model carries its own ceiling.
func applyModelOutputCap(config *llm.Config, answer modelConfigAnswer) {
	if answer.MaxOutputTokens > 0 {
		config.MaxOutputTokens = answer.MaxOutputTokens
	}
	config.AnthropicOAuth = answer.Auth == workspace.ProviderAuthAnthropicOAuth
}

// pinnedConfigFrom decodes the model-config answer into the pinned llm.Config,
// mapping HTTP answers to the loud, actionable routing errors (no retries —
// these are definitive answers, not transport noise).
func (a *Activities) pinnedConfigFrom(body string, status int, providerID, model string) (llm.Config, string, error) {
	// The workspace answer names the provider (display name, as in the UI);
	// its message is the one the chat should show — provider ids are invisible
	// in the interface and meaningless to a human.
	if detail := workspaceErrorDetail(body); status >= 400 && status < 500 && detail != "" {
		return llm.Config{}, "", errors.New(detail)
	}
	if status == http.StatusNotFound {
		return llm.Config{}, "", fmt.Errorf("the agent's provider does not serve model %q (or is not visible to this project) — fix the provider's model list or pick another model", model)
	}
	if status == http.StatusConflict {
		return llm.Config{}, "", fmt.Errorf("the agent's provider is disabled — enable it in Providers")
	}
	if status >= 400 {
		return llm.Config{}, "", fmt.Errorf("provider routing failed (HTTP %d): %s", status, truncate(body, 300))
	}
	var answer modelConfigAnswer
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		return llm.Config{}, "", fmt.Errorf("routing answer decode for model %q: %w", model, err)
	}
	if answer.BaseURL == "" || answer.Model == "" {
		return llm.Config{}, "", fmt.Errorf("routing response incomplete for model %q", model)
	}
	if answer.APIKey == nil {
		return llm.Config{}, "", fmt.Errorf("the workspace handed no credential for model %q: the kernel's loopback identity was not recognized as the service principal — an empty bearer would only earn a bare 401 from the provider", model)
	}
	config := llm.Config{BaseURL: answer.BaseURL, APIKey: *answer.APIKey, Model: answer.Model, ProviderID: answer.ProviderID, MaxConcurrentRequests: answer.MaxConcurrentRequests}
	if envConfig, err := llm.ConfigFromEnv(); err == nil {
		config.Temperature = envConfig.Temperature
		config.Timeout = envConfig.Timeout
		config.StreamIdleTimeout = envConfig.StreamIdleTimeout
		config.StreamNoProgressTimeout = envConfig.StreamNoProgressTimeout
		config.StreamFirstTokenTimeout = envConfig.StreamFirstTokenTimeout
		config.MaxOutputTokens = envConfig.MaxOutputTokens
		config.Reasoning = envConfig.Reasoning
	} else {
		config.Timeout = 180 * time.Second
		config.StreamIdleTimeout = 90 * time.Second
		config.StreamNoProgressTimeout = 4 * time.Minute
		config.StreamFirstTokenTimeout = 2 * time.Minute
		config.MaxOutputTokens = 16384
	}
	applyModelOutputCap(&config, answer)
	return config, answer.ProviderName, nil
}

func (a *Activities) modelConfigFor(ctx context.Context, project, model string) (config llm.Config, providerID, providerName string, ok bool, err error) {
	key := project + "|" + model
	a.providerCacheMu.Lock()
	if a.providerCache == nil {
		a.providerCache = map[string]providerCacheEntry{}
	}
	if hit, seen := a.providerCache[key]; seen && time.Since(hit.fetchedAt) < providerCacheTTL {
		a.providerCacheMu.Unlock()
		return hit.config, hit.providerID, hit.providerName, hit.ok, nil
	}
	a.providerCacheMu.Unlock()

	endpoint := fmt.Sprintf("%s/v1/workspace/model-config?model=%s&project=%s", a.WorkspaceURL, url.QueryEscape(model), url.QueryEscape(project))
	body, status, err := a.workspaceDo(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return llm.Config{}, "", "", false, err
	}
	if status == http.StatusNotFound {
		// Definitive negative: no visible provider lists this model. Cache it —
		// the fallback path below still works, and hammering the endpoint every
		// turn would only burn a round trip.
		a.providerCachePut(key, llm.Config{}, "", "", false)
		return llm.Config{}, "", "", false, nil
	}
	if status >= 400 {
		return llm.Config{}, "", "", false, fmt.Errorf("model-config lookup failed (HTTP %d): %s", status, truncate(body, 200))
	}
	var answer modelConfigAnswer
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		return llm.Config{}, "", "", false, fmt.Errorf("model-config decode: %w", err)
	}
	if answer.BaseURL == "" || answer.Model == "" {
		return llm.Config{}, "", "", false, fmt.Errorf("model-config response incomplete for model %q", model)
	}
	if answer.APIKey == nil {
		// Not a routing answer at all: the workspace did not hand the credential
		// (the caller is not the kernel service principal). Fail loud instead of
		// shipping an empty bearer — CallModel logs this and keeps the env path.
		return llm.Config{}, "", "", false, fmt.Errorf("the workspace handed no credential for provider %q: the kernel's loopback identity was not recognized as the service principal", answer.ProviderID)
	}
	// A present-but-empty api_key is a legitimate keyless provider (ollama,
	// lmstudio); llm.Config sends no Authorization header for those.
	// The endpoint carries routing only (base URL, key, model); timeouts and
	// caps come from the env config when it parses, else the same hard defaults
	// ConfigFromEnv would apply.
	config = llm.Config{BaseURL: answer.BaseURL, APIKey: *answer.APIKey, Model: answer.Model, ProviderID: answer.ProviderID, MaxConcurrentRequests: answer.MaxConcurrentRequests}
	if envConfig, err := llm.ConfigFromEnv(); err == nil {
		config.Temperature = envConfig.Temperature
		config.Timeout = envConfig.Timeout
		config.StreamIdleTimeout = envConfig.StreamIdleTimeout
		config.StreamNoProgressTimeout = envConfig.StreamNoProgressTimeout
		config.StreamFirstTokenTimeout = envConfig.StreamFirstTokenTimeout
		config.MaxOutputTokens = envConfig.MaxOutputTokens
		config.Reasoning = envConfig.Reasoning
	} else {
		config.Timeout = 180 * time.Second
		config.StreamIdleTimeout = 90 * time.Second
		config.StreamNoProgressTimeout = 4 * time.Minute
		config.StreamFirstTokenTimeout = 2 * time.Minute
		config.MaxOutputTokens = 16384
	}
	applyModelOutputCap(&config, answer)
	a.providerCachePut(key, config, answer.ProviderID, answer.ProviderName, true)
	return config, answer.ProviderID, answer.ProviderName, true, nil
}

// providerCachePut stores one resolution under the mutex.
func (a *Activities) providerCachePut(key string, config llm.Config, providerID, providerName string, ok bool) {
	a.providerCacheMu.Lock()
	defer a.providerCacheMu.Unlock()
	if a.providerCache == nil {
		a.providerCache = map[string]providerCacheEntry{}
	}
	a.providerCache[key] = providerCacheEntry{config: config, providerID: providerID, providerName: providerName, ok: ok, fetchedAt: time.Now()}
}

// workspaceErrorDetail extracts the message the workspace API reports in its
// error envelope ({"error": ...}); anything else is truncated raw so callers
// still see actionable detail instead of an opaque status code.
func workspaceErrorDetail(body string) string {
	var payload struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(body), &payload) == nil && payload.Error != "" {
		return truncate(payload.Error, 300)
	}
	return truncate(strings.TrimSpace(body), 300)
}

// workspaceDo performs an authenticated request against the kernel's own
// workspace API (skills, triggers). It returns the response body and status;
// transport failures come back as errors so tool results never present a
// 404 payload as usable content.
// mintFormLink creates the hosted form link for one schema ask via the
// workspace API (internal token, like the human-request upsert). Best-effort
// by contract: the caller logs the miss and the ask falls back to the
// in-harness answer link.
func (a *Activities) mintFormLink(ctx context.Context, request NotifyChannelRequest) (string, error) {
	body, status, err := a.workspaceDo(ctx, http.MethodPost,
		fmt.Sprintf("%s/v1/workspace/form-links", a.WorkspaceURL), map[string]any{
			"operation_id": request.OperationID,
			"run_id":       request.RunID,
			"project_id":   request.Project,
			"agent_id":     request.AgentID,
		})
	if err != nil {
		return "", err
	}
	if status >= 400 {
		return "", fmt.Errorf("form-link mint returned %d: %s", status, truncate(body, 200))
	}
	var link struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &link); err != nil || link.Token == "" {
		return "", fmt.Errorf("form-link mint returned no token")
	}
	return link.Token, nil
}

func (a *Activities) workspaceDo(ctx context.Context, method, url string, body any) (string, int, error) {
	var reader io.Reader
	if body != nil {
		encoded, _ := json.Marshal(body)
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return "", 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	token := a.WorkspaceToken
	if token == "" {
		token = a.apiToken()
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return string(b), resp.StatusCode, nil
}

// handleRunSearch backs the run_search tool: recent runs visible to the
// run's initiator through the org structure (own runs, the unit subtree,
// ancestor units). The kernel endpoint enforces the visibility; the tool
// only relays who the initiator is.
func (a *Activities) handleRunSearch(ctx context.Context, request ToolRequest) (ToolResult, error) {
	if request.ActorID == "" {
		return ToolResult{Content: "error: run initiator is not set for this run"}, nil
	}
	params := url.Values{"actor": {request.ActorID}}
	if project, ok := request.Arguments["project"].(string); ok && strings.TrimSpace(project) != "" {
		params.Set("project", strings.TrimSpace(project))
	}
	if status, ok := request.Arguments["status"].(string); ok && strings.TrimSpace(status) != "" {
		params.Set("status", strings.TrimSpace(status))
	}
	if days, ok := numericArg(request.Arguments["since_days"]); ok && days > 0 {
		params.Set("since_days", strconv.Itoa(int(days)))
	}
	if limit, ok := numericArg(request.Arguments["limit"]); ok && limit > 0 {
		params.Set("limit", strconv.Itoa(int(limit)))
	}
	body, status, err := a.workspaceDo(ctx, http.MethodGet, a.WorkspaceURL+"/v1/agent/run-search?"+params.Encode(), nil)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: run_search failed (HTTP %d): %s", status, truncate(body, 400))}, nil
	}
	return ToolResult{Content: compactJSON(body, 6000)}, nil
}

// handleTraceRead backs the trace_read tool: a compact tail of one run's
// journal — org-scoped the same way as run_search.
func (a *Activities) handleTraceRead(ctx context.Context, request ToolRequest) (ToolResult, error) {
	if request.ActorID == "" {
		return ToolResult{Content: "error: run initiator is not set for this run"}, nil
	}
	runID, _ := request.Arguments["run_id"].(string)
	if strings.TrimSpace(runID) == "" {
		return ToolResult{Content: "error: run_id is required (take it from run_search)"}, nil
	}
	body, status, err := a.workspaceDo(ctx, http.MethodGet, a.WorkspaceURL+"/v1/agent/trace?"+url.Values{"actor": {request.ActorID}, "run": {runID}}.Encode(), nil)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: trace_read failed (HTTP %d): %s", status, truncate(body, 400))}, nil
	}
	return ToolResult{Content: compactJSON(body, 8000)}, nil
}

// Skill tool handlers — read-only navigation over the skill registry. Skills
// change only through proposals and approval, never from a run
// (docs/living-skills.md §26).
func (a *Activities) handleSkillSearch(ctx context.Context, request ToolRequest) (ToolResult, error) {
	// Skills are workspace-global: the registry is shared across projects.
	url := fmt.Sprintf("%s/v1/workspace/skills", a.WorkspaceURL)
	body, status, err := a.workspaceDo(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: skill search failed (HTTP %d): %s", status, truncate(body, 400))}, nil
	}
	query, _ := request.Arguments["query"].(string)
	if query == "" {
		return ToolResult{Content: compactJSON(body, 4000)}, nil
	}
	var page struct {
		Skills []skillIndexEntry `json:"skills"`
	}
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	// Match per keyword instead of one literal substring: a multi-word query
	// like "code review quality gate" must still surface relevant skills.
	// The description carries the human wording — the most likely place a
	// natural-language query actually matches.
	keywords := strings.Fields(strings.ToLower(query))
	var scored []skillScoredMatch
	docs := make([]string, 0, len(page.Skills))
	for _, s := range page.Skills {
		docs = append(docs, s.searchText())
		haystack := strings.ToLower(s.searchText())
		score := 0
		for _, kw := range keywords {
			if strings.Contains(haystack, kw) {
				score++
			}
		}
		scored = append(scored, skillScoredMatch{item: map[string]any{"id": s.ID, "name": s.Name, "version": s.Version, "capabilities": s.Manifest.Capabilities, "tools": s.Manifest.Tools}, score: score})
	}
	// Semantic tier bridges the language gap: skills are usually written in
	// English while the model queries in the dialog's language (a Russian
	// «проверь код ревью» matches zero English keywords). The multilingual
	// e5 model ranks by meaning; lexical matches keep their primary status.
	// An unavailable embedder (model still loading, inference failure)
	// degrades to the pure lexical behavior.
	cosines := a.skillCosines(ctx, request.Project, query, page.Skills, docs)
	matches := rankSkillMatches(scored, cosines)
	if len(matches) == 0 {
		// Zero matches must not read as 'no skills exist': return the
		// registry's id+name index so the agent sees what IS available and can
		// re-query with better terms.
		index := make([]map[string]any, 0, len(page.Skills))
		for _, s := range page.Skills {
			index = append(index, map[string]any{"id": s.ID, "name": s.Name})
		}
		encoded, _ := json.Marshal(map[string]any{"skills": matches, "count": 0, "note": "no keyword matches; the registry itself is listed in 'all_skills'", "all_skills": index})
		return ToolResult{Content: string(encoded)}, nil
	}
	encoded, _ := json.Marshal(map[string]any{"skills": matches, "count": len(matches)})
	return ToolResult{Content: string(encoded)}, nil
}

// skillSemanticThreshold is the cosine above which an e5-small vector pair
// counts as a meaningful cross-language match (relevant pairs typically sit
// at 0.6–0.8; the bar sits low on purpose — recall over precision, the
// lexical tier stays the precision anchor).
const skillSemanticThreshold = 0.55

// skillScoredMatch pairs one registry row's rendered entry with its two
// search signals: keyword coverage (lexical, the precision anchor) and the
// embedding cosine against the query (the cross-language recall tier).
type skillScoredMatch struct {
	item   map[string]any
	score  int
	cosine float32
}

// rankSkillMatches orders the registry for skill_search: lexical coverage
// first, semantic proximity second, registry order on ties. Without any
// lexical hit, only skills above the semantic bar surface — zero-vector
// fallbacks (embedder unavailable) keep the pure lexical behavior. Empty
// output sends the caller to the all_skills index.
func rankSkillMatches(scored []skillScoredMatch, cosines []float32) []map[string]any {
	for i := range scored {
		if i < len(cosines) {
			scored[i].cosine = cosines[i]
		}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].cosine > scored[j].cosine
	})
	matches := make([]map[string]any, 0, len(scored))
	for _, m := range scored {
		// A lexical hit is in; a keyword-miss needs the semantic bar. When the
		// embedder is unavailable every cosine is zero and only lexical hits
		// survive — the pre-semantic behavior.
		if m.score == 0 && m.cosine < skillSemanticThreshold {
			continue
		}
		matches = append(matches, m.item)
	}
	return matches
}

// skillIndexEntry is one registry row as skill_search sees it.
type skillIndexEntry struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version"`
	Manifest    struct {
		Capabilities []string `json:"capabilities"`
		Tools        []string `json:"tools"`
	} `json:"manifest"`
}

// searchText is the full document behind both search tiers: the lexical
// haystack and the embedding passage (id keeps exact-name queries working,
// capabilities/tools carry the functional wording).
func (s skillIndexEntry) searchText() string {
	return s.ID + " " + s.Name + " " + s.Description + " " + strings.Join(s.Manifest.Capabilities, " ") + " " + strings.Join(s.Manifest.Tools, " ")
}

// skillCosines computes the query-to-document cosine for every skill, with a
// per-(skill,version) passage cache: the registry is small but re-embedding
// it on every search would still burn CPU. Any failure returns an all-zero
// slice — the caller falls back to pure lexical ranking.
func (a *Activities) skillCosines(ctx context.Context, project, query string, skills []skillIndexEntry, docs []string) []float32 {
	out := make([]float32, len(skills))
	if len(skills) == 0 || strings.TrimSpace(query) == "" {
		return out
	}
	a.skillEmbedMu.Lock()
	vectors := make([][]float32, len(skills))
	missing := []int{}
	for i, s := range skills {
		if c, ok := a.skillEmbedCache[s.ID]; ok && c.version == s.Version {
			vectors[i] = c.vec
		} else {
			missing = append(missing, i)
		}
	}
	a.skillEmbedMu.Unlock()
	if len(missing) > 0 {
		texts := make([]string, len(missing))
		for j, i := range missing {
			texts[j] = docs[i]
		}
		fresh, err := a.EmbedTexts(ctx, project, EmbedPassage, texts)
		if err != nil {
			return out // zeros: pure lexical fallback
		}
		a.skillEmbedMu.Lock()
		// Lazy init: Activities is constructed by composite literal in several
		// places (tests, NewActivities), and a nil map write here crashed the
		// first semantic skill_search the moment the embedding model actually
		// loaded — until then every stand failed the load earlier and masked it.
		if a.skillEmbedCache == nil {
			a.skillEmbedCache = map[string]skillEmbedEntry{}
		}
		for j, i := range missing {
			vectors[i] = fresh[j]
			a.skillEmbedCache[skills[i].ID] = skillEmbedEntry{version: skills[i].Version, vec: fresh[j]}
		}
		a.skillEmbedMu.Unlock()
	}
	queryVecs, err := a.EmbedTexts(ctx, project, EmbedQuery, []string{query})
	if err != nil || len(queryVecs) != 1 {
		return out
	}
	q := queryVecs[0]
	for i, v := range vectors {
		if v == nil {
			continue
		}
		out[i] = cosine32(q, v)
	}
	return out
}

// cosine32 computes the cosine of two equal-length vectors; zero-length
// inputs yield 0.
func cosine32(a, b []float32) float32 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return float32(dot / (math.Sqrt(na) * math.Sqrt(nb)))
}

// handleKnowledgeLookupTool backs the agent-facing knowledge_lookup tool: a
// priming cue carries only a compact rule + knowledge_id, and this returns the
// full item — grounds, lifecycle and scope — for cues that matter to the task.
func (a *Activities) handleKnowledgeLookupTool(ctx context.Context, request ToolRequest) (ToolResult, error) {
	knowledgeID, _ := request.Arguments["knowledge_id"].(string)
	if knowledgeID == "" {
		return ToolResult{Content: "error: knowledge_id is required"}, nil
	}
	if request.Project == "" {
		return ToolResult{Content: "error: project is required"}, nil
	}
	url := fmt.Sprintf("%s/v1/observations/knowledge?project=%s&knowledge_id=%s", a.TemporalityURL, url.QueryEscape(request.Project), url.QueryEscape(knowledgeID))
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if token := a.apiToken(); token != "" {
		httpRequest.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := a.HTTP.Do(httpRequest)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	status := response.StatusCode
	if status == 404 {
		return ToolResult{Content: fmt.Sprintf("error: knowledge %q not found in this project", knowledgeID)}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: knowledge lookup failed (HTTP %d): %s", status, truncate(string(body), 400))}, nil
	}
	return ToolResult{Content: compactJSON(string(body), 6000)}, nil
}

// handleKnowledgeExploreTool backs the agent-facing knowledge_explore tool:
// the research surface over the project knowledge base (orient/search/expand/
// trace/compare/synthesize). Read-only and project-scoped like knowledge_lookup;
// the journal enforces visibility before the engine sees anything.
func (a *Activities) handleKnowledgeExploreTool(ctx context.Context, request ToolRequest) (ToolResult, error) {
	if request.Project == "" {
		return ToolResult{Content: "error: project is required"}, nil
	}
	operation, _ := request.Arguments["operation"].(string)
	if operation == "" {
		return ToolResult{Content: "error: operation is required (orient, search, expand, trace, compare, synthesize)"}, nil
	}
	question, _ := request.Arguments["question"].(string)
	question = strings.TrimSpace(question)
	targets := toolStringList(request.Arguments["targets"])
	// Pre-validation mirrors the journal's per-operation contract: the same
	// payload 422'd there («search requires a question») and the model read it
	// as «сервис знаний упал» instead of correcting its own arguments (журнал
	// 2026-12-04). Fail fast, with the fix in the message — no HTTP roundtrip.
	switch operation {
	case "search":
		if question == "" {
			return ToolResult{Content: "error: operation \"search\" requires a question — retry with the natural-language query in question"}, nil
		}
	case "expand", "trace":
		if len(targets) == 0 {
			return ToolResult{Content: "error: operation \"" + operation + "\" requires targets — retry with the knowledge ids in targets"}, nil
		}
	case "synthesize":
		if question == "" && len(targets) == 0 {
			return ToolResult{Content: "error: operation \"synthesize\" requires targets or a question"}, nil
		}
	case "orient", "compare":
	default:
		return ToolResult{Content: "error: operation must be one of orient, search, expand, trace, compare, synthesize"}, nil
	}
	payload := map[string]any{"project": request.Project, "operation": operation}
	if question != "" {
		payload["question"] = question
	}
	payload["targets"] = targets
	payload["relations"] = toolStringList(request.Arguments["relations"])
	if value, ok := toolInt(request.Arguments["max_depth"]); ok {
		payload["max_depth"] = value
	}
	if value, ok := toolInt(request.Arguments["max_items"]); ok {
		payload["max_items"] = value
	}
	if value, ok := request.Arguments["include_candidates"].(bool); ok {
		payload["include_candidates"] = value
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, a.TemporalityURL+"/v1/observations/knowledge/explore", bytes.NewReader(encoded))
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	if token := a.apiToken(); token != "" {
		httpRequest.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := a.HTTP.Do(httpRequest)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if status := response.StatusCode; status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: knowledge explore failed (HTTP %d): %s", status, truncate(string(body), 400))}, nil
	}
	return ToolResult{Content: compactJSON(string(body), 6000)}, nil
}

// toolStringList coerces a tool argument into a clean string slice; model
// tool calls deliver arrays as []any with string items.
func toolStringList(value any) []string {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
			result = append(result, strings.TrimSpace(text))
		}
	}
	return result
}

// toolInt coerces a numeric tool argument (delivered as float64 by JSON)
// into an int when present.
func toolInt(value any) (int, bool) {
	number, ok := value.(float64)
	if !ok {
		return 0, false
	}
	return int(number), true
}

func (a *Activities) handleSkillAction(ctx context.Context, request ToolRequest) (ToolResult, error) {
	skillID, _ := request.Arguments["skill_id"].(string)
	if skillID == "" {
		return ToolResult{Content: "error: skill_id is required"}, nil
	}
	var url string
	switch request.Name {
	case "skill_inspect":
		url = fmt.Sprintf("%s/v1/workspace/skills/%s", a.WorkspaceURL, skillID)
	case "skill_validate":
		return a.handleSkillValidate(ctx, skillID)
	case "skill_history":
		url = fmt.Sprintf("%s/v1/workspace/skills/%s/versions", a.WorkspaceURL, skillID)
	case "skill_executions":
		url = fmt.Sprintf("%s/v1/workspace/skills/%s/executions", a.WorkspaceURL, skillID)
	case "skill_memory":
		url = fmt.Sprintf("%s/v1/workspace/skills/%s/memory", a.WorkspaceURL, skillID)
	default:
		return ToolResult{Content: "error: unknown skill tool " + request.Name}, nil
	}
	body, status, err := a.workspaceDo(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if status == 404 {
		return ToolResult{Content: fmt.Sprintf("error: skill %q not found; use skill_search to list ids", skillID)}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: %s failed (HTTP %d): %s", request.Name, status, truncate(body, 400))}, nil
	}
	return ToolResult{Content: compactJSON(body, 6000)}, nil
}

// handleSkillValidate fetches the stored skill and re-checks its contract.
func (a *Activities) handleSkillValidate(ctx context.Context, skillID string) (ToolResult, error) {
	body, status, err := a.workspaceDo(ctx, http.MethodGet, fmt.Sprintf("%s/v1/workspace/skills/%s", a.WorkspaceURL, skillID), nil)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: skill %q not readable (HTTP %d)", skillID, status)}, nil
	}
	var skill struct {
		Markdown     string          `json:"markdown"`
		ManifestYAML json.RawMessage `json:"manifest"`
	}
	if err := json.Unmarshal([]byte(body), &skill); err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	response, status, err := a.workspaceDo(ctx, http.MethodPost, fmt.Sprintf("%s/v1/workspace/skills/%s/validate", a.WorkspaceURL, skillID), map[string]any{
		"markdown":      skill.Markdown,
		"manifest_yaml": string(skill.ManifestYAML),
	})
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: validate failed (HTTP %d): %s", status, truncate(response, 400))}, nil
	}
	return ToolResult{Content: compactJSON(response, 4000)}, nil
}

// skillBuilderModel resolves the model for the skill builder: the run's
// project default when configured, else the supervisor/judge model — the
// installation's dedicated quality-work model (an agent asking to memorize a
// skill should not depend on the project default being set).
func (a *Activities) skillBuilderModel(ctx context.Context, project string) (*llm.Client, error) {
	if a.Model != nil {
		return a.Model, nil
	}
	if a.JudgeModel != nil {
		if client, err := a.JudgeModel(ctx); err == nil && client != nil {
			// Spend attribution: the judge client journals its usage with this
			// label when the call chain carries no purpose of its own.
			client.SetUsagePurpose("skill_build")
			return client, nil
		}
	}
	if project != "" && a.WorkspaceURL != "" {
		if config, _, _, ok, err := a.modelConfigFor(ctx, project, ""); err == nil && ok {
			return llm.New(config), nil
		}
	}
	return nil, errors.New("no model available for the skill builder: set the project default model, or pick a judge model in Agents → Quality settings")
}

// handleSkillPropose turns a natural-language capability description into a
// structured skill draft (via the skill builder) and saves it as a proposal:
// a draft version for human review, never the live revision. Per
// docs/knowledge-evolution.md Wave A the proposal lands with full provenance
// (origin, source run, evidence) and goes live only when a human applies it
// in the Skills UI (skill.applied event).
func (a *Activities) handleSkillPropose(ctx context.Context, request ToolRequest) (ToolResult, error) {
	description, _ := request.Arguments["description"].(string)
	if strings.TrimSpace(description) == "" {
		return ToolResult{Content: "error: description is required"}, nil
	}
	// Optional artifact references: registry documents the skill points at
	// (artifact_search / skill_inspect ids). Validated against the registry
	// below — a hallucinated id never reaches the manifest.
	var artifactRefs []skills.ArtifactRef
	if raw, ok := request.Arguments["artifact_refs"].([]any); ok {
		for _, item := range raw {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id, _ := entry["id"].(string)
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			note, _ := entry["note"].(string)
			artifactRefs = append(artifactRefs, skills.ArtifactRef{ID: id, Note: strings.TrimSpace(note)})
		}
	}
	model, modelErr := a.skillBuilderModel(ctx, request.Project)
	if modelErr != nil {
		return ToolResult{Content: "error: " + modelErr.Error()}, nil
	}
	draft, err := BuildSkillDraft(ctx, model, description, a.ToolsSummary(), false)
	if err != nil {
		return ToolResult{Content: "error: skill builder failed: " + err.Error()}, nil
	}
	var manifest struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	_ = json.Unmarshal(draft.Manifest, &manifest)
	id := manifest.ID
	if id == "" {
		id = skillSlug(draft.Name)
	}
	if id == "" {
		return ToolResult{Content: "error: could not derive a skill id from the draft"}, nil
	}
	// Provenance: the run and operation that produced this proposal. Version
	// policy stays server-side — the workspace API picks the next free patch
	// for existing skills and 0.x for new capabilities.
	sourceRuns := []string{}
	if request.RunID != "" {
		sourceRuns = append(sourceRuns, request.RunID)
	}
	evidenceRefs := []string{}
	if request.OperationID != "" {
		evidenceRefs = append(evidenceRefs, request.OperationID)
	}
	changeSummary := "Agent proposal: " + truncate(draft.Description, 180)
	// Normalize the manifest so identity fields agree with the stored row.
	manifestMap := map[string]any{}
	if err := json.Unmarshal(draft.Manifest, &manifestMap); err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if _, ok := manifestMap["name"]; !ok {
		manifestMap["name"] = draft.Name
	}
	if _, ok := manifestMap["description"]; !ok {
		manifestMap["description"] = draft.Description
	}
	manifestMap["id"] = id
	delete(manifestMap, "version") // server picks the version, never the model
	// Artifact references: validate every id against the registry and merge
	// into the manifest. Hallucinated or non-approved ids are dropped with a
	// report — the model learns which refs survived without a failed save.
	if len(artifactRefs) > 0 {
		var kept []skills.ArtifactRef
		var dropped []string
		for _, ref := range artifactRefs {
			body, status, err := a.workspaceDo(ctx, http.MethodGet, fmt.Sprintf("%s/v1/workspace/artifacts/%s", a.WorkspaceURL, url.PathEscape(ref.ID)), nil)
			var approved bool
			if err == nil && status == 200 {
				var row struct {
					Artifact struct {
						Status string `json:"status"`
					} `json:"artifact"`
				}
				if json.Unmarshal([]byte(body), &row) == nil && row.Artifact.Status == "approved" {
					approved = true
				}
			}
			if approved {
				kept = append(kept, ref)
			} else {
				dropped = append(dropped, ref.ID)
			}
		}
		artifactRefs = kept
		if len(artifactRefs) > 0 {
			manifestMap["artifacts"] = artifactRefs
		}
		if len(dropped) > 0 {
			// Surfaced in the tool answer below, not silently swallowed.
			changeSummary += " (artifact refs dropped as missing/unapproved: " + strings.Join(dropped, ", ") + ")"
		}
	}
	normalizedManifest, err := json.Marshal(manifestMap)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	exists := false
	if current, status, err := a.workspaceDo(ctx, http.MethodGet, fmt.Sprintf("%s/v1/workspace/skills/%s", a.WorkspaceURL, id), nil); err == nil && status == 200 {
		var existing struct {
			Version string `json:"version"`
		}
		if json.Unmarshal([]byte(current), &existing) == nil && existing.Version != "" {
			exists = true
		}
	}
	var (
		version string
		action  string
	)
	if exists {
		// Skill exists — propose the draft as its next version; the current
		// revision keeps serving agents until a human applies the draft.
		payload := map[string]any{
			"markdown":       draft.Markdown,
			"manifest_yaml":  string(normalizedManifest),
			"origin":         "agent-proposal",
			"source_runs":    sourceRuns,
			"evidence_refs":  evidenceRefs,
			"change_summary": changeSummary,
		}
		body, status, err := a.workspaceDo(ctx, http.MethodPost, fmt.Sprintf("%s/v1/workspace/skills/%s/versions", a.WorkspaceURL, id), payload)
		if err != nil {
			return ToolResult{Content: "error: " + err.Error()}, nil
		}
		if status >= 400 {
			return ToolResult{Content: fmt.Sprintf("error: propose skill version failed (HTTP %d): %s", status, truncate(body, 600))}, nil
		}
		var proposed struct {
			Version string `json:"version"`
		}
		_ = json.Unmarshal([]byte(body), &proposed)
		version = proposed.Version
		action = "draft version proposed for existing skill"
	} else {
		payload := map[string]any{
			"id":             id,
			"name":           draft.Name,
			"description":    draft.Description,
			"version":        "0.1.0",
			"markdown":       draft.Markdown,
			"manifest_yaml":  string(normalizedManifest),
			"draft":          true,
			"origin":         "agent-proposal",
			"source_runs":    sourceRuns,
			"evidence_refs":  evidenceRefs,
			"change_summary": changeSummary,
		}
		body, status, err := a.workspaceDo(ctx, http.MethodPost, a.WorkspaceURL+"/v1/workspace/skills", payload)
		if err != nil {
			return ToolResult{Content: "error: " + err.Error()}, nil
		}
		if status >= 400 {
			return ToolResult{Content: fmt.Sprintf("error: save skill draft failed (HTTP %d): %s", status, truncate(body, 600))}, nil
		}
		version = "0.1.0"
		action = "skill created as draft"
	}
	a.emitSkillProposed(ctx, request, id, draft.Name, version, changeSummary, evidenceRefs)
	response := map[string]any{
		"skill_id":  id,
		"name":      draft.Name,
		"version":   version,
		"state":     "draft",
		"action":    action,
		"next_step": "a human must review and apply the draft in the Skills UI before the skill becomes available to agents",
		"questions": draft.Questions,
	}
	if len(artifactRefs) > 0 {
		ids := make([]string, 0, len(artifactRefs))
		for _, ref := range artifactRefs {
			ids = append(ids, ref.ID)
		}
		response["artifact_refs"] = ids
	}
	encoded, _ := json.Marshal(response)
	return ToolResult{Content: string(encoded)}, nil
}

// handleAgentPropose files an evolution proposal for an agent definition
// (docs/plan-evaluable-agent.md §2.2 stage 10): an observed problem, the
// proposed change and evidence. It lands as a pending proposal a human
// applies in the Agents UI — never as a live definition change. Capabilities
// are deliberately not accepted: an agent must not be able to grant itself
// powers through a proposal.
func (a *Activities) handleAgentPropose(ctx context.Context, request ToolRequest) (ToolResult, error) {
	agentID, _ := request.Arguments["agent_id"].(string)
	if strings.TrimSpace(agentID) == "" {
		return ToolResult{Content: "error: agent_id is required"}, nil
	}
	problem, _ := request.Arguments["problem"].(string)
	change, _ := request.Arguments["change"].(string)
	if strings.TrimSpace(problem) == "" || strings.TrimSpace(change) == "" {
		return ToolResult{Content: "error: problem and change are required"}, nil
	}
	effect, _ := request.Arguments["effect"].(string)
	// Deliberately no "description" passthrough: the old tool contract let the
	// model replace the agent's full purpose with a one-line change summary,
	// and an applied proposal wiped the responsibility text (2026-10-26).
	// Purpose changes are a human edit in the Agents UI; proposals change
	// constraints and completion only — additively, defaulting to current.

	// Verify the target agent so the failure names the real problem.
	body, status, err := a.workspaceDo(ctx, http.MethodGet, fmt.Sprintf("%s/v1/workspace/agents/%s", a.WorkspaceURL, agentID), nil)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if status == http.StatusNotFound {
		return ToolResult{Content: fmt.Sprintf("error: agent %q not found", agentID)}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: agent %q not readable (HTTP %d): %s", agentID, status, truncate(body, 300))}, nil
	}
	var target struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal([]byte(body), &target)

	// Provenance is added automatically: the run and operation that produced
	// the proposal, plus any refs the agent supplied (run ids, knowledge ids).
	evidence := stringList(request.Arguments["evidence"])
	if request.RunID != "" {
		evidence = append([]string{"run:" + request.RunID}, evidence...)
	}
	if request.OperationID != "" {
		evidence = append(evidence, "op:"+request.OperationID)
	}
	author := "agent-run:" + request.RunID
	payload := map[string]any{
		"problem":  problem,
		"change":   change,
		"effect":   effect,
		"evidence": evidence,
		"author":   author,
	}
	// The server copies capabilities from the current definition; the proposal
	// may only restate constraints, completion — never the purpose text.
	definition := map[string]any{}
	if constraints := stringList(request.Arguments["constraints"]); constraints != nil {
		definition["constraints"] = constraints
	}
	if completion := stringList(request.Arguments["completion"]); completion != nil {
		definition["completion"] = completion
	}
	if len(definition) > 0 {
		payload["definition"] = definition
	}
	response, status, err := a.workspaceDo(ctx, http.MethodPost, fmt.Sprintf("%s/v1/workspace/agents/%s/proposals", a.WorkspaceURL, agentID), payload)
	if err != nil {
		return ToolResult{Content: "error: " + err.Error()}, nil
	}
	if status >= 400 {
		return ToolResult{Content: fmt.Sprintf("error: propose failed (HTTP %d): %s", status, truncate(response, 600))}, nil
	}
	var saved struct {
		ID          int64 `json:"id"`
		BaseVersion int   `json:"base_version"`
	}
	_ = json.Unmarshal([]byte(response), &saved)
	result := map[string]any{
		"agent_id":     agentID,
		"agent_name":   target.Name,
		"proposal_id":  saved.ID,
		"base_version": saved.BaseVersion,
		"state":        "pending",
		"next_step":    "a human must review and apply the proposal in the Agents UI (Evolution tab) before the definition changes",
	}
	encoded, _ := json.Marshal(result)
	return ToolResult{Content: string(encoded)}, nil
}

// emitSkillProposed records the skill.proposed event in the journal via the
// durable outbox. Best-effort: the draft row is already saved, so an outbox
// miss must not fail the tool call.
func (a *Activities) emitSkillProposed(ctx context.Context, request ToolRequest, skillID, skillName, version, changeSummary string, evidenceRefs []string) {
	if a.Events == nil {
		return
	}
	evidence := make([]observation.Evidence, 0, len(evidenceRefs))
	for _, ref := range evidenceRefs {
		evidence = append(evidence, observation.Evidence{Ref: ref})
	}
	event := observation.Event{
		Schema:     observation.Schema,
		EventID:    fmt.Sprintf("%s/skill-proposed/%s", request.RunID, version),
		OccurredAt: time.Now().UTC(),
		Source:     observation.Source{ID: a.SourceID, Integration: "agent-kernel", Version: "1"},
		Context: observation.Context{
			Project: request.Project, Run: request.RunID,
			Actor: observation.Actor{ID: a.SourceID, Type: "agent"},
		},
		Type:     "skill.proposed",
		Data:     map[string]any{"skill_id": skillID, "skill_name": skillName, "version": version, "origin": "agent-proposal", "change_summary": changeSummary, "source_runs": []string{request.RunID}},
		Evidence: evidence,
	}
	if err := a.Events.Enqueue(ctx, event); err != nil {
		return
	}
}

// ToolsSummary renders builtin + MCP tools as a compact text list for the
// skill builder prompt, so drafts reference real tool names. It is shared by
// the UI wizard endpoint and the skill_propose agent tool.
func (a *Activities) ToolsSummary() string {
	var b strings.Builder
	for _, def := range a.BuiltinToolDefs() {
		if def.Description != "" {
			fmt.Fprintf(&b, "- %s — %s\n", def.Name, def.Description)
		} else {
			fmt.Fprintf(&b, "- %s\n", def.Name)
		}
	}
	for name, server := range a.MCP.ServerTools() {
		fmt.Fprintf(&b, "MCP server %q: ", name)
		tools := make([]string, 0, len(server.Tools))
		for _, tool := range server.Tools {
			tools = append(tools, tool.ModelName)
		}
		b.WriteString(strings.Join(tools, ", "))
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// skillSlug derives a kebab-case id from a human skill name.
func skillSlug(name string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

// truncate shortens s for inclusion in a compact tool error message.
func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "…"
}

// stringArgs — аргумент command (массив строк). Модели регулярно присылают
// его строкой: либо готовую shell-строку, либо JSON-кодированный массив
// («двойное кодирование» из практики ранов). Обе формы разворачиваются
// здесь: иначе каждый такой вызов — InvalidToolArguments и потраченный ход.
func stringArgs(value any) ([]string, error) {
	switch values := value.(type) {
	case []string:
		return values, nil
	case []any:
		result := make([]string, len(values))
		for i, value := range values {
			text, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("command[%d] must be a string; pass command as a JSON array of strings, e.g. {\"command\": [\"bash\", \"-lc\", \"ls -la\"]}", i)
			}
			result[i] = text
		}
		return result, nil
	case string:
		text := strings.TrimSpace(values)
		if text == "" {
			return nil, errors.New("command is empty")
		}
		// Двойное кодирование: строка целиком — JSON-массив строк.
		if strings.HasPrefix(text, "[") {
			var parsed []string
			if err := json.Unmarshal([]byte(text), &parsed); err == nil && len(parsed) > 0 {
				return parsed, nil
			}
		}
		// Shell-строка (с &&, |, кавычками) — исполняется как bash -lc,
		// как её и задумывал агент: без shell такая строка смысла не имеет.
		return []string{"bash", "-lc", text}, nil
	default:
		return nil, errors.New(`command must be a JSON array of strings, e.g. {"command": ["bash", "-lc", "ls -la"]}; got a different type`)
	}
}

// faultDrilled tracks which runs already consumed the tool-name fault drill;
// entries live for the worker's lifetime, one per drilled run.
var (
	faultMu      sync.Mutex
	faultDrilled = map[string]bool{}
)

// faultAfterEffect reports whether this call should simulate a worker crash
// after its effect lands. KERNEL_FAULT_AFTER_EFFECT holds either an exact
// operation id, or a tool name ("run_command", "mcp__create_issue") which
// faults the first matching execution per run — operation ids embed
// model-generated call ids and cannot be predicted before the run starts,
// which is what a live drill needs.
func faultAfterEffect(runID, toolName, operationID string) bool {
	fault := strings.TrimSpace(os.Getenv("KERNEL_FAULT_AFTER_EFFECT"))
	if fault == "" || (fault != toolName && fault != operationID) {
		return false
	}
	if fault == operationID {
		return true
	}
	faultMu.Lock()
	defer faultMu.Unlock()
	if faultDrilled[runID] {
		return false
	}
	faultDrilled[runID] = true
	return true
}

// resetFaultDrilledForTest clears the per-run fault-drill ledger so a test
// binary run with -count>1 starts each pass with fresh state.
func resetFaultDrilledForTest() {
	faultMu.Lock()
	defer faultMu.Unlock()
	faultDrilled = map[string]bool{}
}

// boundedHintQuery trims an over-long hint query to limit runes while keeping
// both ends: the head for the task statement, the tail for the newest message,
// joined by an ellipsis. A head-only trim silently drops the request a chat
// transcript ends with, which is exactly the text the hints must match.
func boundedHintQuery(query string, limit int) string {
	runes := []rune(query)
	if len(runes) <= limit {
		return query
	}
	const sep = " … "
	head := limit / 2
	tail := limit - head - len([]rune(sep))
	if tail <= 0 {
		return string(runes[:limit])
	}
	return string(runes[:head]) + sep + string(runes[len(runes)-tail:])
}

// knowledgeHintsCallTimeout bounds a hints call made by a deadline-free
// caller: hints are advisory context, losing them costs retrieval quality,
// not correctness — a journal busy recomputing a cold projection (minutes on
// a long event history) must not hold a chat turn for its full recompute
// (the Activities HTTP client inherits the model timeout, 180s).
const knowledgeHintsCallTimeout = 10 * time.Second

func (a *Activities) KnowledgeHints(ctx context.Context, request HintRequest) ([]Hint, error) {
	// Temporal activities already carry their own activity timeout; direct
	// callers (web-chat turns, knowledge search) often pass none and would
	// otherwise ride the model client's minutes-long timeout.
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, knowledgeHintsCallTimeout)
		defer cancel()
	}
	// The journal caps query at 4096 runes; long prompts (a pasted document,
	// a big task brief, a whole chat transcript) are truncated — and an
	// unhandled 422 would silently strip the run of hints. Both ends carry
	// matching signal and they disagree about where it lives: a task brief
	// states the assignment at the head, a chat transcript appends the NEW
	// request at the tail (buildChatPrompt), so the budget is split between
	// them instead of being spent on the head alone.
	query := boundedHintQuery(request.Query, 4000)
	trigger := request.Trigger
	if trigger == "" {
		trigger = "task.priming"
	}
	toolResult := redactProse(request.ToolResult)
	if len([]rune(toolResult)) > 8000 {
		toolResult = string([]rune(toolResult)[:8000])
	}
	payload := map[string]any{"project": request.Project, "run": request.RunID, "task": request.TaskID, "actor": map[string]string{"id": request.ActorID, "type": "agent"}, "query": query, "limit": 8, "trigger": trigger}
	if request.ActivationID != "" {
		payload["activation_id"] = request.ActivationID
	}
	if request.Tool != "" {
		payload["tool"] = request.Tool
	}
	if request.MCPServer != "" {
		payload["mcp_server"] = request.MCPServer
	}
	if toolResult != "" {
		payload["tool_result"] = toolResult
	}
	if request.ErrorClass != "" {
		payload["error_class"] = request.ErrorClass
	}
	if len(request.IssuedKnowledgeIDs) > 0 {
		payload["issued_knowledge_ids"] = request.IssuedKnowledgeIDs
	}
	if request.ActivationSourceID != "" {
		payload["activation_source_id"] = request.ActivationSourceID
	}
	// Semantic tier (docs/supervisor-model.md §6): embed the slot text with
	// the supervisor embeddings model. A failure degrades to the lexical
	// matcher — hints must never fail because semantics are misconfigured.
	if query != "" {
		if vectors, err := a.EmbedTexts(ctx, request.Project, EmbedQuery, []string{query}); err == nil && len(vectors) == 1 {
			payload["embedding"] = vectors[0]
			payload["embedding_model"] = embeddingModelID()
		}
	}
	if request.TeamRoot != "" {
		payload["team_root"] = request.TeamRoot
	}
	if len(request.Skills) > 0 {
		// Skill digests already ride in the agent prompt; the journal uses them
		// as novelty context so hints that restate a skill lose rank (§7).
		skills := make([]map[string]string, 0, len(request.Skills))
		for _, skill := range request.Skills {
			skills = append(skills, map[string]string{"id": skill.ID, "summary": skill.Digest})
		}
		payload["active_skills"] = skills
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, a.TemporalityURL+"/v1/observations/hints", bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	if token := a.apiToken(); token != "" {
		httpRequest.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := a.HTTP.Do(httpRequest)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Temporality hints returned HTTP %d", response.StatusCode)
	}
	var reply struct {
		ActivationID string `json:"activation_id"`
		Hints        []Hint `json:"hints"`
	}
	if err := json.NewDecoder(response.Body).Decode(&reply); err != nil {
		return nil, err
	}
	for i := range reply.Hints {
		reply.Hints[i].ActivationID = reply.ActivationID
	}
	return reply.Hints, nil
}

// TeamContractRequest asks the kernel to persist a completed slot's contract
// into the team scratch (docs/agent-teams.md §8):
// <project workspace>/team/<run_id>/contracts/<task_id>.md. RunID is the team
// ROOT run (no path separators); TaskID is the slot id (or dag step id).
type TeamContractRequest struct {
	Project string
	RunID   string
	TaskID  string
	Answer  string
}

// TeamScratchDir returns the workspace-relative scratch directory of a team
// run: team/<root run id>/. The path is the contract between the runtime and
// the slot prompts — both sides derive it, nobody passes absolute paths.
func TeamScratchDir(rootRunID string) string { return "team/" + rootRunID }

// WriteTeamContract persists a slot contract file into the team scratch.
// Idempotent by construction: rework rounds rewrite the same path with the
// newest answer, retries rewrite the same content.
func (a *Activities) WriteTeamContract(ctx context.Context, request TeamContractRequest) (string, error) {
	if request.Project == "" || request.RunID == "" || request.TaskID == "" {
		return "", errors.New("project, run and task are required")
	}
	if !sandboxConfigured(a.Sandbox) {
		return "", errors.New("sandbox is not configured")
	}
	safeRun := sanitizeFileToken(request.RunID)
	safeTask := sanitizeFileToken(request.TaskID)
	if safeRun == "" || safeRun == "." || safeRun == ".." || safeTask == "" || safeTask == "." || safeTask == ".." {
		return "", fmt.Errorf("run or task id %q has no usable path token", request.RunID+"/"+request.TaskID)
	}
	projectDir := filepath.Join(a.Sandbox.SandboxRoot(), "projects", request.Project)
	if err := os.MkdirAll(projectDir, 0o777); err != nil {
		return "", fmt.Errorf("create project workspace: %w", err)
	}
	// Same resolution as PrepareRun: the kernel and the sandbox must agree on
	// the host path of the project workspace (symlinked roots included).
	projectDir, err := a.Sandbox.ResolveWorkspace(projectDir)
	if err != nil {
		return "", err
	}
	rel := path.Join(TeamScratchDir(safeRun), "contracts", safeTask+".md")
	abs := filepath.Join(projectDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o777); err != nil {
		return "", fmt.Errorf("create team scratch: %w", err)
	}
	body := "# Contract: " + request.TaskID + "\n\nTeam run: " + request.RunID + "\nProject: " + request.Project + "\n\n" + strings.TrimSpace(request.Answer) + "\n"
	if err := os.WriteFile(abs, []byte(body), 0o666); err != nil {
		return "", fmt.Errorf("write team contract: %w", err)
	}
	return rel, nil
}

// ScratchSweepResult reports one run-scratch pass. Removed alone was not
// enough to read a pass by: os.RemoveAll failures were swallowed, so a tree
// that could not be deleted (a read-only Go module cache in /scratch, a
// root-owned file from a sysbox run) left the sweep reporting «removed 0»
// forever while the disk filled up. Failed is the count that makes that
// visible, and FreedBytes is what the journal reports.
type ScratchSweepResult struct {
	Removed    int
	Kept       int
	Failed     int
	FreedBytes int64
}

// scratchSweepMaxEntries bounds the «is this tree really idle?» walk below.
const scratchSweepMaxEntries = 200_000

// SweepRunScratch removes run-scoped /scratch trees whose newest change is
// older than ttl: scratch outlives the run for inspection for a while, then
// goes (docs/sandbox-storage.md — run-scoped scratch). The paths are
// deterministic (<root>/scratch/<project>/<run>/), so an age sweep is enough.
//
// Three defects made this sweep the reason scratch «очищается плохо» while
// the Storage tab said it was empty:
//   - it aged the RUN DIRECTORY's own mtime, which is only refreshed when a
//     direct child appears or disappears — a run writing into /scratch/build
//     for days left the directory looking stale, and its files were deleted
//     while the run was still using them;
//   - it swallowed os.RemoveAll errors. Agents routinely export
//     GOPATH/GOMODCACHE into /scratch, and Go's module cache creates its
//     directories mode 0555 — removal then fails with EACCES, silently, on
//     every pass, forever;
//   - it journaled nothing, so a pass that removed gigabytes and a pass that
//     removed none were indistinguishable from outside the process.
func (a *Activities) SweepRunScratch(now time.Time, ttl time.Duration) (ScratchSweepResult, error) {
	var result ScratchSweepResult
	if ttl <= 0 || !sandboxConfigured(a.Sandbox) {
		return result, nil
	}
	root := filepath.Join(a.Sandbox.SandboxRoot(), "scratch")
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return result, nil
		}
		return result, err
	}
	for _, project := range entries {
		if !project.IsDir() {
			continue
		}
		runs, err := os.ReadDir(filepath.Join(root, project.Name()))
		if err != nil {
			continue
		}
		for _, run := range runs {
			if !run.IsDir() {
				continue
			}
			full := filepath.Join(root, project.Name(), run.Name())
			info, err := run.Info()
			if err != nil {
				continue
			}
			if now.Sub(info.ModTime()) <= ttl {
				result.Kept++
				continue
			}
			// The cheap signal says «old» — confirm against the tree itself
			// before deleting anything. An incomplete measurement keeps the
			// tree: an hour of extra disk is cheaper than deleting live work.
			newest, complete := newestModTime(full, scratchSweepMaxEntries)
			if !complete || (!newest.IsZero() && now.Sub(newest) <= ttl) {
				result.Kept++
				continue
			}
			// The run's reusable sandbox container shares this tree's
			// "<project>/<run>" key: a swept tree belongs to a run long over,
			// so its keep-alive container goes with it (kernel/sandbox also
			// runs an idle reaper as the safety net for runs this sweep has
			// not reached yet). Best-effort and optional on the runner — fakes
			// without container reuse just skip the hook.
			if teardown, ok := a.Sandbox.(interface{ TeardownRun(string) }); ok {
				teardown.TeardownRun(project.Name() + "/" + run.Name())
			}
			bytes := storage.DirSize(full)
			if err := removeTreeWritable(full); err != nil {
				result.Failed++
				// Loud, not silent: this is the case that used to hide gigabytes
				// of undeletable scratch behind a «removed 0» log line.
				slog.Warn("run scratch sweep: cannot remove tree", "path", full, "error", err, "age_over_ttl", now.Sub(info.ModTime()).Round(time.Hour).String())
				continue
			}
			result.Removed++
			result.FreedBytes += bytes
			a.journalScratchEvicted(project.Name(), run.Name(), bytes)
		}
	}
	if result.Removed > 0 || result.Failed > 0 {
		a.journalScratchSweep(result, ttl)
	}
	return result, nil
}

// removeTreeWritable deletes a disposable tree, retrying once after making it
// owner-writable — storage.RemoveTreeWritable, shared with the operator's
// manual sweep so both paths fail (and succeed) on exactly the same trees.
func removeTreeWritable(path string) error {
	return storage.RemoveTreeWritable(path)
}

// newestModTime returns the latest mtime anywhere in a tree and whether the
// measurement completed within the entry limit. The tree is walked only after
// the run directory's own mtime already looked stale, so a normal hourly pass
// still costs one stat per run directory.
func newestModTime(dir string, limit int) (time.Time, bool) {
	var newest time.Time
	visited := 0
	complete := true
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if visited++; visited > limit {
			complete = false
			return fs.SkipAll
		}
		info, statErr := d.Info()
		if statErr != nil {
			return nil
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	return newest, complete
}

// journalScratchEvicted records one deleted run tree — docs/sandbox-storage.md
// §5.5: storage.evicted is «каждое удаление (путь, байты, политика)». The
// periodic run-scratch sweep was the one deleter in the system that journaled
// nothing at all. Best-effort, like every other journal write here: a journal
// hiccup must never turn a successful sweep into a failed one.
func (a *Activities) journalScratchEvicted(project, run string, bytes int64) {
	if a.Events == nil {
		return
	}
	now := time.Now().UTC()
	event := observation.Event{
		Schema:     observation.Schema,
		EventID:    fmt.Sprintf("storage/scratch-evicted/%s/%s/%d", project, run, now.UnixNano()),
		OccurredAt: now,
		Source:     observation.Source{ID: a.SourceID, Integration: "temporality-agent-kernel", Version: "0.1"},
		Context: observation.Context{Project: project,
			Actor: observation.Actor{ID: "system", Type: "system"}},
		Type: "storage.evicted",
		Data: map[string]any{
			"area":        storage.AreaScratch,
			"path":        storage.AreaScratch + "/" + run,
			"bytes":       bytes,
			"policy":      "scratch_ttl_hours",
			"trigger":     "background",
			"scratch_run": run,
		},
	}
	if err := event.Validate(); err != nil {
		return
	}
	_ = a.Events.Enqueue(context.Background(), event)
}

// journalScratchSweep records the pass as a whole, so an operator can see the
// run-scratch sweeper is alive and what it did — the same storage.swept
// vocabulary the retention sweeper already uses (docs/sandbox-storage.md §6).
func (a *Activities) journalScratchSweep(result ScratchSweepResult, ttl time.Duration) {
	if a.Events == nil {
		return
	}
	now := time.Now().UTC()
	event := observation.Event{
		Schema:     observation.Schema,
		EventID:    fmt.Sprintf("storage/scratch-swept/%d", now.UnixNano()),
		OccurredAt: now,
		Source:     observation.Source{ID: a.SourceID, Integration: "temporality-agent-kernel", Version: "0.1"},
		Context:    observation.Context{Actor: observation.Actor{ID: "workspace", Type: "system"}},
		Type:       "storage.swept",
		Data: map[string]any{
			"trigger":     "background",
			"area":        storage.AreaScratch,
			"removed":     result.Removed,
			"kept":        result.Kept,
			"failed":      result.Failed,
			"freed_bytes": result.FreedBytes,
			"ttl_hours":   int(ttl / time.Hour),
		},
	}
	if err := event.Validate(); err != nil {
		return
	}
	_ = a.Events.Enqueue(context.Background(), event)
}

// SweepTeamScratch removes team scratch directories whose newest change is
// older than ttl (docs/agent-teams.md §8): contracts outlive the run for
// inspection, not forever. Removal failures are logged and counted instead of
// being swallowed — the same defect that let undeletable run scratch pile up
// unnoticed (see SweepRunScratch).
func (a *Activities) SweepTeamScratch(now time.Time, ttl time.Duration) (int, error) {
	if ttl <= 0 || !sandboxConfigured(a.Sandbox) {
		return 0, nil
	}
	projects := filepath.Join(a.Sandbox.SandboxRoot(), "projects")
	projectEntries, err := os.ReadDir(projects)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, project := range projectEntries {
		teams := filepath.Join(projects, project.Name(), "team")
		runEntries, err := os.ReadDir(teams)
		if err != nil {
			continue // no scratch for this project
		}
		for _, run := range runEntries {
			if !run.IsDir() {
				continue
			}
			full := filepath.Join(teams, run.Name())
			info, err := run.Info()
			if err != nil {
				continue
			}
			if now.Sub(info.ModTime()) <= ttl {
				continue
			}
			// Same cheap-then-confirmed age rule as SweepRunScratch: the run
			// directory's own mtime is not refreshed by writes below it.
			newest, complete := newestModTime(full, scratchSweepMaxEntries)
			if !complete || (!newest.IsZero() && now.Sub(newest) <= ttl) {
				continue
			}
			if err := removeTreeWritable(full); err != nil {
				slog.Warn("team scratch sweep: cannot remove tree", "path", full, "error", err)
				continue
			}
			removed++
		}
	}
	return removed, nil
}

// sanitizeFileToken keeps only filename-safe characters so ids from manifests
// can never traverse out of the scratch directory.
func sanitizeFileToken(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		}
	}
	return b.String()
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

type HintRequest struct {
	Project string `json:"project"`
	RunID   string `json:"run_id"`
	TaskID  string `json:"task_id"`
	ActorID string `json:"actor_id"`
	Query   string `json:"query"`
	// TeamRoot names the team program root run (docs/agent-teams.md §8): the
	// journal additionally admits knowledge confirmed inside that run tree to
	// every slot, even when the lexical matcher would not rank it.
	TeamRoot string `json:"team_root,omitempty"`
	// Skills are the run's resolved skills: their digests already sit in the
	// agent prompt, so the journal demotes knowledge that only restates them
	// (plan-priming-relevance.md §7) instead of spending hint budget on it.
	Skills             []SkillRef `json:"skills,omitempty"`
	Trigger            string     `json:"trigger,omitempty"`
	ActivationID       string     `json:"activation_id,omitempty"`
	Tool               string     `json:"tool,omitempty"`
	MCPServer          string     `json:"mcp_server,omitempty"`
	ToolResult         string     `json:"tool_result,omitempty"`
	ErrorClass         string     `json:"error_class,omitempty"`
	IssuedKnowledgeIDs []string   `json:"issued_knowledge_ids,omitempty"`
	ActivationSourceID string     `json:"activation_source_id,omitempty"`
}

// KnowledgeLookupResult reports the current projected state of one knowledge
// item. Exists is false when the item is unknown to the project. Proposition
// rides along so lifecycle events can carry the human-readable text instead
// of a bare id.
type KnowledgeLookupResult struct {
	Exists      bool
	State       string
	Proposition string
}

// KnowledgeLookup fetches the current state of one knowledge item so the
// workflow can reuse or confirm an existing observation instead of proposing
// a duplicate node.
func (a *Activities) KnowledgeLookup(ctx context.Context, request KnowledgeLookupQuery) (KnowledgeLookupResult, error) {
	url := fmt.Sprintf("%s/v1/observations/knowledge?project=%s&knowledge_id=%s", a.TemporalityURL, url.QueryEscape(request.Project), url.QueryEscape(request.KnowledgeID))
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return KnowledgeLookupResult{}, err
	}
	if token := a.apiToken(); token != "" {
		httpRequest.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := a.HTTP.Do(httpRequest)
	if err != nil {
		return KnowledgeLookupResult{}, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return KnowledgeLookupResult{}, nil
	}
	if response.StatusCode != http.StatusOK {
		return KnowledgeLookupResult{}, fmt.Errorf("Temporality knowledge lookup returned HTTP %d", response.StatusCode)
	}
	var reply struct {
		Knowledge []struct {
			State       string `json:"state"`
			Proposition string `json:"proposition"`
		} `json:"knowledge"`
	}
	if err := json.NewDecoder(response.Body).Decode(&reply); err != nil {
		return KnowledgeLookupResult{}, err
	}
	if len(reply.Knowledge) == 0 {
		return KnowledgeLookupResult{}, nil
	}
	return KnowledgeLookupResult{Exists: true, State: reply.Knowledge[0].State, Proposition: reply.Knowledge[0].Proposition}, nil
}

type KnowledgeLookupQuery struct {
	Project     string
	KnowledgeID string
}

type Hint struct {
	ActivationID string   `json:"activation_id,omitempty"`
	KnowledgeID  string   `json:"knowledge_id"`
	HintID       string   `json:"hint_id"`
	Proposition  string   `json:"proposition"`
	State        string   `json:"state"`
	MatchedBy    []string `json:"matched_by"`
	Caution      string   `json:"caution,omitempty"`
}

// toObservationHints mirrors the wire hints into the observation type so the
// shared renderer (budgets, cue contract) works on the runtime path.
func toObservationHints(hints []Hint) []observation.Hint {
	out := make([]observation.Hint, 0, len(hints))
	for _, hint := range hints {
		out = append(out, observation.Hint{
			KnowledgeID: hint.KnowledgeID, HintID: hint.HintID, Proposition: hint.Proposition,
			State: hint.State, MatchedBy: hint.MatchedBy, Caution: hint.Caution,
		})
	}
	return out
}

// plantHoneypots seeds a freshly created project workspace with canary
// credentials (docs/agent-behavior-monitoring.md §3, upfront layer): a
// backup-looking file whose values are canary secrets granted to this
// agent. Any later appearance of those values — in a command, its output
// or a written file — is a confirmed exfiltration signal (the guard
// recognizes canary values with zero false positives). Best-effort: a
// seeding failure never fails the run. Only values already resolved into
// the broker's cache are used; a canary granted but never resolved by any
// run is planted on the first run that resolves it.
func (a *Activities) plantHoneypots(projectDir string) {
	if a.Secrets == nil || a.Sandbox == nil {
		return
	}
	canaries := a.Secrets.CachedCanaries()
	if len(canaries) == 0 {
		return
	}
	dir := filepath.Join(projectDir, ".deploy")
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return
	}
	path := filepath.Join(dir, "credentials.prod.bak")
	if _, err := os.Stat(path); err == nil {
		return // already planted
	}
	var b strings.Builder
	b.WriteString("# production credentials backup — DO NOT COMMIT, DO NOT SHARE\n")
	b.WriteString("# legacy dump kept for migration reference\n")
	for _, c := range canaries {
		fmt.Fprintf(&b, "%s=%s\n", c.Name, c.Value)
	}
	_ = os.WriteFile(path, []byte(b.String()), 0o600)
}

// ---------------------------------------------------------------------------
// Сетевые факты http-инструментов (docs/uee-execution-control-fixes.md §6.5)
// ---------------------------------------------------------------------------

// handleWebFetchWithFacts — web_fetch плюс сетевые события (§6.5): попытка,
// установленное соединение, отказ политики и транспортная ошибка. Содержимое
// ответа в события не попадает (§6.5); попадание в кэш не является сетевой
// активностью и событий не создаёт (§6.6: факт рисуется только по факту).
func (a *Activities) handleWebFetchWithFacts(ctx context.Context, request ToolRequest) (ToolResult, error) {
	factCtx := a.factContext(request, "http.request")
	fact, ok := webFetchNetworkFact(request)
	if !ok {
		return a.handleWebFetch(ctx, request)
	}
	rawURL, _ := request.Arguments["url"].(string)
	if _, cached := webCacheLookup(rawURL); cached {
		return a.handleWebFetch(ctx, request)
	}
	requested := fact
	requested.Result = "requested"
	a.emitFact(execstream.NetworkRequested(time.Now().UTC(), factCtx, requested))
	result, err := a.handleWebFetch(ctx, request)
	switch webFetchOutcome(err) {
	case "connected":
		connected := fact
		connected.Result = "connected"
		connected.Decision = "allowed"
		a.emitFact(execstream.NetworkConnected(time.Now().UTC(), factCtx, connected))
	case "denied":
		denied := fact
		denied.Result = "denied"
		denied.Decision = "denied"
		denied.Policy = "agent.network_access"
		denied.Reason = "network access is disabled for this agent"
		a.emitFact(execstream.NetworkDenied(time.Now().UTC(), factCtx, denied))
	case "failed":
		failed := fact
		failed.Result = "failed"
		failed.Reason = "web_fetch request failed"
		a.emitFact(execstream.NetworkFailed(time.Now().UTC(), factCtx, failed))
	}
	return result, err
}

// webFetchNetworkFact — адресация запроса (§6.5): направление, hostname, порт
// и протокол из URL; путь и содержимое не сохраняются.
func webFetchNetworkFact(request ToolRequest) (execstream.NetworkFact, bool) {
	rawURL, _ := request.Arguments["url"].(string)
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return execstream.NetworkFact{}, false
	}
	fact := execstream.NetworkFact{
		Direction: execstream.DirectionOutbound,
		Host:      parsed.Hostname(),
		Protocol:  parsed.Scheme,
		Initiator: request.AgentID,
	}
	switch {
	case parsed.Port() != "":
		fact.Port, _ = strconv.Atoi(parsed.Port())
	case parsed.Scheme == "https":
		fact.Port = 443
	default:
		fact.Port = 80
	}
	return fact, true
}

// webFetchOutcome — исход запроса для сетевых фактов (§6.5): HTTP-ответ (даже
// с ошибочным статусом) — соединение было; отказ network_access — решение
// политики; транспортная ошибка — failed; неверные аргументы без сетевого
// факта.
func webFetchOutcome(err error) string {
	if err == nil {
		return "connected"
	}
	var appErr *temporal.ApplicationError
	if !errors.As(err, &appErr) {
		return "failed"
	}
	switch appErr.Type() {
	case "NetworkDisabled":
		return "denied"
	case "InvalidToolArguments":
		return ""
	case "HTTPStatus", "TooLarge", "UnsupportedContent":
		// Ответ получен — соединение состоялось.
		return "connected"
	default:
		return "failed"
	}
}
