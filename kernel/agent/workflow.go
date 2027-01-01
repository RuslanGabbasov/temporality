package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/temporality-project/temporality/kernel/cost"
	"github.com/temporality-project/temporality/kernel/harness"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/kernel/sandbox"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

const (
	TaskQueue                 = "temporality-agent-kernel"
	ActivityRecordEvent       = "kernel.record_event"
	ActivityCallModel         = "kernel.call_model"
	ActivityRunTool           = "kernel.run_tool"
	ActivityKnowledgeHints    = "kernel.knowledge_hints"
	ActivityKnowledgeLookup   = "kernel.knowledge_lookup"
	ActivityResolveMentions   = "kernel.resolve_mentions"
	ActivityResolveAgent      = "kernel.resolve_agent"
	ActivityGenerateTitle     = "kernel.generate_run_title"
	ActivityCompactContext    = "kernel.compact_context"
	ActivityExtractKnowledge  = "kernel.extract_knowledge"
	ActivitySummarizeChildRun = "kernel.summarize_child_run"
	ActivityWriteTeamContract = "kernel.team_contract_write"
	ApprovalSignal            = "kernel.approval"
	NudgeSignal               = "kernel.nudge"
	UserNoteSignal            = "kernel.user_note"
	// Pause/resume (docs/execution-control-plane.md §7.1–7.2): управляющие
	// сигналы Control Plane. Применяются на границе шага — текущая операция
	// завершается, следующий ход не строится до resume; никакого участия LLM.
	PauseSignal  = "kernel.pause"
	ResumeSignal = "kernel.resume"
	// Agent collaboration signals (docs/temporality-agent-collaboration-spec.md):
	// request delivery to the target run and the answer back to the asker.
	AgentMessageSignal = "kernel.agent_message"
	AgentReplySignal   = "kernel.agent_reply"

	// ActivityResolveCollaborator resolves an ask_agent address (agent:<id>,
	// run:<id> or a bare run id) to a concrete runnable target run within the
	// asker's saga scope.
	ActivityResolveCollaborator = "kernel.resolve_collaborator"

	// MaxDelegationDepth bounds agent-to-agent delegation chains
	// (docs/agent-delegation.md): depth 0 → 1 → 2 is allowed, a run at depth 2
	// cannot delegate further and must do the work itself.
	MaxDelegationDepth = 2
	// MaxDelegationWidth bounds how many delegated child runs of one parent
	// turn may be in flight at once (docs/agent-delegation.md, parallel
	// delegation). Additional delegate calls in the same response still run,
	// but they wait for a free slot — launched in FIFO order, awaited in FIFO
	// order, so the event stream stays deterministic for replay.
	MaxDelegationWidth = 8
	// MaxBackgroundDelegations bounds how many background children (delegate
	// calls with background=true) one run may keep unresolved at once
	// (docs/agent-delegation.md, background delegation). The gate settles the
	// oldest in FIFO order — launch order and event order stay deterministic
	// for replay.
	MaxBackgroundDelegations = 8

	// DefaultMaxTurns is the turn budget of runs that do not configure one.
	DefaultMaxTurns = 8
	// MaxTurnsCeiling bounds explicitly configured turn budgets. Configured
	// values are honored (clamped here, never silently reset to the default):
	// team manifests already default to 40 turns per member
	// (docs/agent-teams.md), so the old ceiling of 24 truncated real budgets.
	MaxTurnsCeiling = 100
	// DelegatedTurnsFloor keeps a delegating model's budget guess from
	// crippling a subtask: children dying at 9–15 turns mid-work were marked
	// incomplete and the lead burned its own budget on rework rounds. The
	// card (when configured) still caps what the child may use.
	DelegatedTurnsFloor = 24
)

var activationVolatileText = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b|\b0x[0-9a-f]+\b|\b\d{2,}\b`)

func runtimeActivationKey(candidate runtimeActivation) string {
	if candidate.Trigger == "mcp.first_call" {
		return candidate.Trigger + "|" + candidate.MCPServer
	}
	text := strings.ToLower(strings.Join(strings.Fields(activationVolatileText.ReplaceAllString(redactProse(candidate.ToolResult), "#")), " "))
	digest := sha256.Sum256([]byte(candidate.MCPServer + "\x00" + candidate.Tool + "\x00" + candidate.ErrorClass + "\x00" + text))
	return candidate.Trigger + "|" + hex.EncodeToString(digest[:])
}

func runtimeActivationID(runID, key string) string {
	digest := sha256.Sum256([]byte(runID + "\x00" + key))
	return runID + "/activation/" + hex.EncodeToString(digest[:12])
}

func runtimeActivationBlocked(err error) bool {
	var application *temporal.ApplicationError
	if !errors.As(err, &application) {
		return false
	}
	// Not an execution result worth retrieval (docs/runtime-knowledge-activation.md
	// §5.1): malformed arguments, tool-allowlist and policy denials (filesystem,
	// network) are pre-execution refusals, and approval rejections never reach
	// here — their path marks toolBlocked directly.
	switch application.Type() {
	case "InvalidToolArguments", "ToolNotAllowed", "FilesystemDenied", "NetworkDisabled":
		return true
	default:
		return false
	}
}

func runtimeActivationErrorClass(err error) string {
	var application *temporal.ApplicationError
	if errors.As(err, &application) && application.Type() != "" {
		return "activity_" + strings.ToLower(application.Type())
	}
	detail := strings.ToLower(err.Error())
	switch {
	case strings.Contains(detail, "429"), strings.Contains(detail, "rate limit"), strings.Contains(detail, "rate_limit"):
		return "rate_limited"
	case strings.Contains(detail, "timeout"), strings.Contains(detail, "timed out"), strings.Contains(detail, "deadline exceeded"):
		return "timeout"
	case strings.Contains(detail, "connection refused"), strings.Contains(detail, "connection reset"), strings.Contains(detail, "unavailable"):
		return "service_unavailable"
	default:
		return "activity_failed"
	}
}

func runtimeActivationRetrievalFailure(err error) (status, reason string) {
	text := strings.ToLower(err.Error())
	if strings.Contains(text, "timeout") || strings.Contains(text, "timed out") || strings.Contains(text, "deadline exceeded") {
		return "timeout", "retrieval_timeout"
	}
	return "error", "retrieval_failed"
}

func sortedTrueKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key, value := range values {
		if value {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func renderRuntimeHints(hints []Hint, tokensUsed, runCap, eachCap int) observation.RenderResult {
	remaining := runCap - tokensUsed
	if remaining <= 0 {
		return observation.RenderHintBlock(nil, observation.RenderOptions{})
	}
	budget := min(eachCap, remaining)
	return observation.RenderHintBlock(toObservationHints(hints), observation.RenderOptions{MaxTokens: budget, MaxCueTokens: 100, MaxHints: maxDynamicHintsEach})
}

// effectiveBudget prefers the run's pinned value and falls back to the
// compile-time default when the snapshot carries zero — runs recorded before
// the knobs existed unmarshal the new fields as zero, and a zero cap would
// silently disable activation for them.
func effectiveBudget(value, fallback int) int {
	if value > 0 {
		return value
	}
	return fallback
}

func boundedActivationText(value string) string {
	text := redactProse(value)
	runes := []rune(text)
	if len(runes) > 8000 {
		return string(runes[:8000])
	}
	return text
}

type RunInput struct {
	MatrixHumanThread *MatrixHumanThread
	RunID             string `json:"run_id"`
	Project           string `json:"project"`
	TaskID            string `json:"task_id"`
	ActorID           string `json:"actor_id"`
	// ActorName/ActorRole identify the interlocutor (resolved in PrepareRun
	// from the actor id): without a visible name the model invents who it
	// talks to — one asked «comu na review: vam ili Ruslanu Gabbasovu?» of
	// Ruslan Gabbasov himself.
	ActorName string `json:"actor_name,omitempty"`
	ActorRole string `json:"actor_role,omitempty"`
	// ExternalExecution — явная задача на внешнее исполнение: агенту
	// предлагаются тулы стенда (execution.*) и моста рабочей станции
	// (local_shell). Без флага ран работает в родной песочнице — иначе
	// каждый запуск провоцируется на «выпросить стенд». Флаг приходит из
	// запроса запуска (явно) или из разговора с включённым внешним
	// исполнением; дети делегирования наследуют его.
	ExternalExecution bool   `json:"external_execution,omitempty"`
	Prompt            string `json:"prompt"`
	// HintQuery is the user-intent text for prior-knowledge hint selection:
	// the assembled prompt carries instruction templates («Classify it
	// (intake_decide), search_projects, start_task…») whose words matched
	// meta-knowledge and surfaced the same hints for every message — runs
	// built from a template (intake) pass the raw message instead. Empty =
	// the prompt (the pre-existing behavior).
	HintQuery string `json:"hint_query,omitempty"`
	// PriorTail carries the journal tail of the interrupted previous attempt
	// of the same task (failed/cancelled): rendered as a system block so a
	// «давай продолжим» run resumes instead of starting blind.
	PriorTail string `json:"prior_tail,omitempty"`
	// Title is the owning task's display title. When present it becomes the
	// run title directly — no model call, so a slow provider never leaves the
	// Runs list with bare agent names (runtitle fallback ladder).
	Title string `json:"title,omitempty"`
	Model string `json:"model,omitempty"`
	// ProviderID pins the agent's explicitly chosen provider: routing must go
	// to THAT provider (verifying it serves the model), not to the first
	// provider found declaring the same model name. Empty = search by model.
	ProviderID             string        `json:"provider_id,omitempty"`
	MaxTurns               int           `json:"max_turns,omitempty"`
	Tools                  []llm.ToolDef `json:"tools,omitempty"`
	ApprovalTools          []string      `json:"approval_tools,omitempty"`
	AutoApproveTools       []string      `json:"auto_approve_tools,omitempty"`
	Role                   string        `json:"role,omitempty"`
	SystemPrompt           string        `json:"system_prompt,omitempty"`
	Skills                 []SkillRef    `json:"skills,omitempty"`
	ParentRunID            string        `json:"parent_run_id,omitempty"`
	ParentFrameID          string        `json:"parent_frame_id,omitempty"`
	ParentEventID          string        `json:"parent_event_id,omitempty"`
	SourceID               string        `json:"source_id,omitempty"`
	ApprovalTimeoutSeconds int           `json:"approval_timeout_seconds,omitempty"`
	WorkspacePath          string        `json:"workspace_path,omitempty"`
	// WorkingFolder is the workspace-relative folder the user named with
	// `@folder:` (docs/chat-mentions.md) — the agent works IN it: run_command
	// starts there and relative file paths resolve against it. Empty = the
	// workspace root, the pre-mention behavior.
	WorkingFolder string `json:"working_folder,omitempty"`
	MCPServer     string `json:"mcp_server,omitempty"`
	// MCPServers selects registry servers for this run; empty keeps the
	// legacy env server (docs: MCP server registry).
	MCPServers []string `json:"mcp_servers,omitempty"`
	// MCPUnavailable names the requested MCP servers whose tools could not be
	// discovered at run start (down or still loading): their tools are absent
	// from this run's schema and the model is told so explicitly — one dead
	// server costs its own tools, never the others'.
	MCPUnavailable []string `json:"mcp_unavailable,omitempty"`
	// Secrets are the workspace secret names granted to this run's agent
	// (docs/secrets-management.md §8): resolved to SECRET_<NAME> sandbox env
	// vars at the execution boundary. Names only — values never enter the
	// workflow or the model context.
	Secrets []string `json:"secrets,omitempty"`
	// IncomingAsks seeds the run's answer_agent bookkeeping with asks it
	// received before starting (docs/temporality-agent-collaboration-spec.md):
	// a relay ask-run launched to answer a finished agent's pending message
	// gets the original ask in its input — no signal race, the request_id is
	// valid from turn 1. Delivered-again via signal would double-frame, so the
	// ask is ONLY in the input.
	IncomingAsks []AgentMessage `json:"incoming_asks,omitempty"`
	// ToolAllowlist restricts the tools offered to (and executed for) this
	// run across kernel and MCP tools; empty allows everything configured.
	ToolAllowlist []string `json:"tool_allowlist,omitempty"`
	// DenyTools removes specific tools from the advertised and executable
	// surface regardless of the allowlist — capability enforcement
	// (docs/evaluable-agent.md, plan §4.1).
	DenyTools     []string `json:"deny_tools,omitempty"`
	NetworkAccess bool     `json:"network_access,omitempty"`
	// ReadOnly mounts the workspace read-only in the command sandbox
	// (modify_files capability off, or the agent's read_only flag).
	ReadOnly bool `json:"read_only,omitempty"`
	// SkipKnowledge disables prior-knowledge hints for this run
	// (knowledge capability off).
	SkipKnowledge bool `json:"skip_knowledge,omitempty"`
	// AgentID/AgentVersion identify the structured agent definition the run
	// was launched with; the version pins the exact definition snapshot for
	// the Evolution view (docs/evaluable-agent.md §14–§15).
	AgentID      string `json:"agent_id,omitempty"`
	AgentVersion int    `json:"agent_version,omitempty"`
	// DelegationDepth counts delegation hops: 0 for a normal run, +1 per child
	// (docs/agent-delegation.md). Runs at MaxDelegationDepth must not delegate.
	DelegationDepth int `json:"delegation_depth,omitempty"`
	// ReviewOf marks a reviewer run inside a plan (docs/agent-delegation.md,
	// acceptance gates): the plan task ids this run must accept or reject via
	// the injected submit_review tool. Empty for normal runs.
	ReviewOf []string `json:"review_of,omitempty"`
	// ExecutionIdentityID names the security context of automated runs
	// (docs/org-structure.md §20): trigger fires re-check its allowed lists and
	// human_targets at every critical step. Empty for manual runs.
	ExecutionIdentityID string `json:"execution_identity_id,omitempty"`
	// Filesystem is the frozen filesystem-policy snapshot of the run
	// (docs/filesystem-policy.md §6): resolved once at run start from the
	// initiator's org position and inherited unchanged through delegation —
	// the tree never picks up a looser policy re-resolved mid-flight. Nil =
	// unrestricted (pre-filesystem semantics); an empty non-nil snapshot is a
	// resolved "no rules" and also allows everything.
	Filesystem *workspace.EffectiveFilesystem `json:"filesystem,omitempty"`
	// PolicyVersion fingerprints the policy snapshot this run was authorized
	// with (§6.3) — journaled with run.started for the audit trail.
	PolicyVersion string `json:"policy_version,omitempty"`
	// Memory quota caps (the model gate, docs/org-structure.md §24): the
	// unit's concurrent-runs ceiling and the unit's sandbox-memory budget —
	// frozen with the policy snapshot and inherited through delegation. Zero
	// = the unit defines no cap; the host budget still applies globally.
	MaxConcurrentRuns int `json:"max_concurrent_runs,omitempty"`
	MemoryBudgetMB    int `json:"memory_budget_mb,omitempty"`
	// ContinueOf marks a run spawned to CONTINUE an earlier finished run of
	// the same agent (agent continue semantics, not an ask): the value is
	// that earlier run's id. The child's final completion message IS the
	// reply — delivered to the requester and to the starter's channels.
	ContinueOf string `json:"continue_of,omitempty"`
	// LateReplyDepth counts how many late-answer follow-up generations this
	// run is away from its original ancestor. Original runs carry 0; a
	// follow-up spawned because a late ask_agent answer outlived its asker
	// carries parent+1. The ask_agent tool stamps this depth into every ask
	// it sends, and the late-answer branch on the answering side refuses to
	// spawn past the kernel-wide cap — the single structural guarantee that
	// orphaned answers cannot recurse forever.
	LateReplyDepth int `json:"late_reply_depth,omitempty"`
	// Policy-derived constraints (docs/org-structure.md §24): resolved from the
	// org position at run start and enforced here, in the execution model.
	RequireToolApproval bool `json:"require_tool_approval,omitempty"` // consequential tools need approval
	// BehaviorMonitor turns on the oversight judge (docs/agent-behavior-
	// monitoring.md, stage 3): every completed turn of this run is reviewed
	// for escape/exfil/tamper/deception patterns and flagged to the supervisor.
	BehaviorMonitor bool    `json:"behavior_monitor,omitempty"`
	TokenBudget     int     `json:"token_budget,omitempty"`    // 0 = uncapped
	MaxBudgetUSD    float64 `json:"max_budget_usd,omitempty"`  // 0 = uncapped
	TimeoutSeconds  int     `json:"timeout_seconds,omitempty"` // 0 = uncapped; checked at turn boundaries
	// Model prices resolved once at run-config time so the workflow can score
	// the budget without carrying the price table. Zero = no price configured;
	// a USD budget then degrades to the token cap. The unit is dollars per
	// million tokens — what a vendor price page says — so budget scoring and
	// the cost reports read from one number.
	ModelPromptPricePer1M float64 `json:"model_prompt_price_per_1m,omitempty"`
	ModelCompPricePer1M   float64 `json:"model_comp_price_per_1m,omitempty"`
	// Team, when set, turns the run into a team program run (docs/agent-teams.md
	// §9): the root makes no model calls; the compiled protocol drives child
	// AgentRuns through the regular plan/delegate machinery instead.
	Team *TeamRunInput `json:"team,omitempty"`
	// Sandbox is the resolved sandbox profile (docs/sandbox-profiles.md §3.2):
	// image, resource overrides and cache env from the agent's assigned
	// profile. Nil = the installation default image and the legacy Go cache
	// env, i.e. exactly the behavior before profiles existed.
	Sandbox *SandboxSpec `json:"sandbox,omitempty"`
	// DelegationWidth caps concurrent child runs of this run's plans below the
	// installation MaxDelegationWidth (team defaults.parallel_limit). 0 keeps
	// the default.
	DelegationWidth int `json:"delegation_width,omitempty"`
	// TeamRootRunID names the root run of the team program this run belongs to
	// (docs/agent-teams.md §8): every slot and delegate carries it so shared
	// context — the team scratch directory, run-scoped knowledge hints — reaches
	// the whole tree. Empty for runs outside a team.
	TeamRootRunID string `json:"team_root_run_id,omitempty"`
	// TurnLimitRestarts is the auto-continuation switch (agent config): when
	// the run hits the turn limit with budget left, the workflow spawns a
	// continuation child run (a fresh full turn budget, the conversation tail
	// as the prior-tail block) this many times before finishing honestly as
	// turn_limit. 0 = off.
	TurnLimitRestarts int `json:"turn_limit_restarts,omitempty"`
	// VisionKeepImages (docs/harness-settings.md): how many most-recent
	// screenshot messages stay in the conversation — older vision blocks are
	// evicted as new ones land (one-time mutation per message). Pinned per
	// run so replays derive identical evictions. 0 = keep everything.
	VisionKeepImages int `json:"vision_keep_images,omitempty"`
	// VisionDisabled is the hard image-handling switch (agent capability
	// vision=false): the vision tools are denied and screenshot blocks never
	// enter the conversation — tool results keep only their metadata.
	VisionDisabled bool `json:"vision_disabled,omitempty"`
	// VisionDescribe is the describe-only image mode (agent capability
	// vision_describe=true): tools return text descriptions of images and
	// base64 blocks never enter the conversation.
	VisionDescribe bool `json:"vision_describe,omitempty"`
	// RestartAttempt counts the continuation chain: 0 = original run, 1..N =
	// spawned continuations (the run id gains an -r2/-r3 suffix and the trace
	// shows run.restarted between the attempts).
	RestartAttempt int `json:"restart_attempt,omitempty"`
	// Resume carries the conversation state across ContinueAsNew (history
	// hygiene, docs/context-compaction.md §5): the workflow sheds its history
	// mid-run and a fresh execution continues the same run from this state.
	// Nil = a fresh start.
	Resume *RunState `json:"resume,omitempty"`
}

// RunState is the workflow-local state carried across ContinueAsNew: every
// field is what replay normally rebuilds from history — history the
// continuation deliberately sheds. The journal chain (event sequence and the
// caused_by link) rides along, so the run keeps one continuous event stream.
// Tool futures (background ops, inflight delegations) are NOT carried: the
// boundary is only taken when they are settled.
type RunState struct {
	Messages                    []llm.Message           `json:"messages"`
	NextTurn                    int                     `json:"next_turn"`
	UsedTokens                  int                     `json:"used_tokens"`
	UsedCostUSD                 float64                 `json:"used_cost_usd"`
	StartedAt                   time.Time               `json:"started_at"`
	PlanAnswers                 map[string]string       `json:"plan_answers,omitempty"`
	Plans                       int                     `json:"plans"`
	Delegations                 int                     `json:"delegations"`
	SubtreeTokens               int                     `json:"subtree_tokens"`
	SubtreeCostUSD              float64                 `json:"subtree_cost_usd"`
	GateQueuedTotal             time.Duration           `json:"gate_queued_total"`
	ForcedFinaleReason          string                  `json:"forced_finale_reason,omitempty"`
	DeferredReplies             []AgentReply            `json:"deferred_replies,omitempty"`
	CollabIncoming              map[string]AgentMessage `json:"collab_incoming,omitempty"`
	AnsweredAsks                map[string]bool         `json:"answered_asks,omitempty"`
	Continues                   int                     `json:"continues"`
	Frames                      []string                `json:"frames,omitempty"`
	EventSequence               int                     `json:"event_sequence"`
	PreviousEventID             string                  `json:"previous_event_id"`
	Frame                       string                  `json:"frame"`
	IssuedKnowledgeIDs          []string                `json:"issued_knowledge_ids,omitempty"`
	ActivatedMCPServers         []string                `json:"activated_mcp_servers,omitempty"`
	ProcessedActivationKeys     []string                `json:"processed_activation_keys,omitempty"`
	ActivationCount             int                     `json:"activation_count,omitempty"`
	DynamicActivationTokensUsed int                     `json:"dynamic_activation_tokens_used,omitempty"`
}

const (
	// The fallbacks below are the compile-time defaults behind the harness
	// budgets (harness.Budgets: dynamic_hints_per_run / dynamic_hint_tokens_*)
	// — the experimental 5/1800 start choked 100-step runs.
	maxDynamicActivationsPerRun    = 16
	maxDynamicActivationsPerTurn   = 2
	maxDynamicActivationTokens     = 6000
	maxDynamicActivationTokensEach = 400
	maxDynamicHintsEach            = 4

	// maxToolCallsPerResponse ограничивает веер tool calls одного ответа
	// модели: деградировавший ответ способен утащить за собой тысячи вызовов
	// (ran 2026-12-29: 4006 knowledge_lookup в одном completion при
	// finish_reason=length, 24 уникальных из них) — дедуп спасает исполнение,
	// но не журнал (8k событий) и не счёт токенов. Реальные ходы отвечают
	// несколькими вызовами, потолок ниже не бывает нужен.
	maxToolCallsPerResponse = 100
)

type runtimeActivation struct {
	Trigger    string
	Tool       string
	MCPServer  string
	ToolResult string
	ErrorClass string
	SourceID   string
}

// subtreeTotals accumulates the spend of a run's child runs as their results
// land: each child reports its own subtree (own model calls plus its
// children), so the sum is the whole delegation tree of the run.
type subtreeTotals struct {
	tokens  int
	costUSD float64
}

// SkillRef is a skill resolved for a run: identity plus a budgeted digest for
// prompt injection. Execution→version linkage is recorded by the kernel before
// the workflow starts (docs/living-skills.md §13).
type SkillRef struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Name    string `json:"name"`
	Digest  string `json:"digest,omitempty"`
}

// pendingDelegation is a delegated child run that has been started but not
// yet awaited (docs/agent-delegation.md, parallel delegation). Launching is
// cheap; the parent only blocks when it awaits, which lets sibling delegate
// calls of one model response run concurrently.
type pendingDelegation struct {
	callID        string
	operationID   string
	argumentsHash string
	childRunID    string
	agentID       string
	future        workflow.ChildWorkflowFuture
	// duplicates are identical delegate calls in the same model response
	// (degenerate model output): they share the child's result when it lands.
	duplicates []pendingDuplicate
}

// pendingDuplicate is one duplicate tool-call ID answering a pendingDelegation.
type pendingDuplicate struct {
	callID      string
	operationID string
}

// planPendingTask is one running plan task (docs/agent-delegation.md, plans).
// Same shape as pendingDelegation, kept separate: the plan executor owns its
// own FIFO queue and does not interact with bare delegate calls of the turn.
type planPendingTask struct {
	taskID     string
	agentID    string
	childRunID string
	future     workflow.ChildWorkflowFuture
	exec       workflow.Execution
	// cancel tears THIS child down (the watchdog uses it); nil for children
	// started before the per-child context existed (version-gated replays).
	cancel workflow.CancelFunc
}

type RunResult struct {
	RunID  string `json:"run_id"`
	Answer string `json:"answer"`
	Turns  int    `json:"turns"`
	Status string `json:"status"`
	// TotalTokens and CostUSD roll up the whole run subtree: the run's own
	// model calls plus every delegated/planned child run. Parents and team
	// roots report honest totals without replaying journal events.
	TotalTokens int     `json:"total_tokens,omitempty"`
	CostUSD     float64 `json:"cost_usd,omitempty"`
	// ReviewVerdict is set when a reviewer run submitted submit_review; the
	// plan executor turns rework verdicts into bounded rework rounds
	// (docs/agent-delegation.md, acceptance gates).
	ReviewVerdict *ReviewVerdict `json:"review_verdict,omitempty"`
}

type ModelRequest struct {
	Model string `json:"model"`
	// ProviderID pins the agent's explicitly chosen provider (docs/agents.md
	// §routing): when set, routing must serve from THAT provider — no silent
	// first-match search across other providers declaring the same model.
	ProviderID string        `json:"provider_id,omitempty"`
	Messages   []llm.Message `json:"messages"`
	Tools      []llm.ToolDef `json:"tools"`
	// RunID + Turn enable live token streaming through the ephemeral TokenBus;
	// empty RunID keeps the blocking non-streaming path (tests, helpers).
	RunID string `json:"run_id,omitempty"`
	Turn  int    `json:"turn,omitempty"`
	// Project scopes provider resolution: a model name may be served by a
	// provider bound to an org unit, and only the project's visible providers
	// are candidate routes.
	Project string `json:"project,omitempty"`
	// PromptCacheKey routes same-key requests to one provider prompt cache
	// entry. Empty disables the hint. See the append-only invariant on the
	// conversation history below.
	PromptCacheKey string `json:"prompt_cache_key,omitempty"`
	// ForceToolCall demands a tool call from the provider (tool_choice:
	// «required») instead of letting the model answer in prose. Set only by a
	// corrective round that already saw the model ignore a direct instruction
	// to act; a model that still refuses is reported, never trusted.
	ForceToolCall bool `json:"force_tool_call,omitempty"`
}

type ToolRequest struct {
	MatrixThread  *MatrixHumanThread `json:"matrix_thread,omitempty"`
	RunID         string             `json:"run_id"`
	OperationID   string             `json:"operation_id"`
	Name          string             `json:"name"`
	Role          string             `json:"role,omitempty"`
	WorkspacePath string             `json:"workspace_path,omitempty"`
	// WorkingFolder is the run's `@folder:` mention (workspace-relative).
	// run_command starts in it; relative file paths resolve against it while
	// containment is still checked against WorkspacePath.
	WorkingFolder string `json:"working_folder,omitempty"`
	Project       string `json:"project,omitempty"`
	// TaskID is the owning task of the run (docs/sagas.md): saga tools bind
	// explicit sagas at the task level, so follow-up runs and delegated
	// children inherit the binding automatically.
	TaskID string `json:"task_id,omitempty"`
	// ActorID is the run starter; send_file resolves them as the default
	// recipient of agent-produced files.
	ActorID string `json:"actor_id,omitempty"`
	// AgentID identifies the structured agent definition the run executes;
	// sandbox containers carry it as a label so observability can show which
	// agent occupies the host.
	AgentID   string         `json:"agent_id,omitempty"`
	Arguments map[string]any `json:"arguments"`
	// AllowedTools mirrors RunInput.ToolAllowlist so the activity also
	// rejects calls to tools that were never advertised to the model.
	AllowedTools []string `json:"allowed_tools,omitempty"`
	// Secrets mirrors RunInput.Secrets: the names resolvable into sandbox env
	// for this run (docs/secrets-management.md §8).
	Secrets []string `json:"secrets,omitempty"`
	// DeniedTools mirrors RunInput.DenyTools so the activity also rejects
	// calls to tools removed by capability enforcement.
	DeniedTools []string `json:"denied_tools,omitempty"`
	// ReadOnly mounts the workspace read-only in the command sandbox.
	ReadOnly bool `json:"read_only,omitempty"`
	// VisionDescribe is the describe-only image mode (agent capability
	// vision_describe, docs/harness-settings.md): tools that would attach
	// vision blocks get them converted to text descriptions instead — pixels
	// never reach the conversation.
	VisionDescribe bool `json:"vision_describe,omitempty"`
	// Sandbox carries the run's resolved sandbox profile into the execution
	// boundary (docs/sandbox-profiles.md §3.3); nil keeps the runner defaults.
	Sandbox *SandboxSpec `json:"sandbox,omitempty"`
	// Filesystem is the run's frozen filesystem-policy snapshot (docs/
	// filesystem-policy.md §5): every filesystem access — native tools now,
	// the sandbox later — consults this exact policy, never a re-resolved one.
	Filesystem *workspace.EffectiveFilesystem `json:"filesystem,omitempty"`
	// PolicyVersion of the snapshot — carried for the denial/audit trail (§8).
	PolicyVersion string `json:"policy_version,omitempty"`
}

// SandboxSpec is the resolved sandbox profile of a run: the digest-pinned
// image plus resource and cache-env overrides (docs/sandbox-profiles.md).
// It rides unchanged from run-config resolution through the workflow to the
// run_command activity — resolution never happens mid-run.
type SandboxSpec struct {
	Profile string `json:"profile,omitempty"` // profile id, for events and trace
	Image   string `json:"image,omitempty"`   // digest-pinned image reference
	// Disabled marks the uniform switch (the trigger pattern): the profile
	// exists but was turned off. run_command fails with an explicit error
	// instead of falling back to another toolchain.
	Disabled    bool     `json:"disabled,omitempty"`
	Memory      string   `json:"memory,omitempty"`
	CPUs        string   `json:"cpus,omitempty"`
	ScratchSize string   `json:"scratch_size,omitempty"`
	TmpSize     string   `json:"tmp_size,omitempty"`
	CacheEnv    []string `json:"cache_env,omitempty"`
	// DockerSocket passes the host daemon socket into the sandbox — the
	// profile's explicit operator opt-in (docs/sandbox-profiles.md §5.3),
	// carried here only because the run_command activity needs it at the
	// execution boundary.
	DockerSocket bool `json:"docker_socket,omitempty"`
	// RuntimeMode selects the OCI runtime contour of the sandbox container
	// (docs/sysbox-sandbox.md §3.1): ""/"standard" is the classic Docker
	// container, "sysbox" runs a system container with its own inner Docker
	// Engine. The activity parses it at the execution boundary and fails
	// closed on unknown values — no silent downgrade of the contour.
	RuntimeMode string `json:"runtime_mode,omitempty"`
}

type ToolResult struct {
	Content  string                 `json:"content"`
	Evidence []observation.Evidence `json:"evidence,omitempty"`
	ExitCode *int                   `json:"exit_code,omitempty"`
	// Images carries vision blocks produced by image tools (view_image,
	// fetch_image). OpenAI-compatible APIs accept image parts only in user
	// messages, so the workflow re-injects them as one follow-up user message
	// after the turn's tool replies; the tool content stays metadata-only.
	Images []llm.ImageBlock `json:"images,omitempty"`
	// TraceImages points at persisted originals of this result's vision blocks
	// (the human trace — see traceimages.go). Metadata only: the blob lives
	// under the sandbox root, never in the journal. Survives the describe-only
	// drop of Images, so the trace shows the original even when the agent
	// received a text inspection instead of pixels.
	TraceImages []TraceImageRef `json:"trace_images,omitempty"`
}

type Approval struct {
	OperationID   string `json:"operation_id"`
	ArgumentsHash string `json:"arguments_hash"`
	Approved      bool   `json:"approved"`
	ActorID       string `json:"actor_id"`
	Reason        string `json:"reason,omitempty"`
	// Response carries the human's answer for ask_human requests: a chosen
	// option or free text. Empty for plain approvals.
	Response string `json:"response,omitempty"`
	// Values carries the structured form answer (docs/interactive-HITL.md §7):
	// the submission UI validates it against the request's schema; the approval
	// endpoint folds the canonical JSON into Response before the signal lands,
	// so the workflow contract stays a string. Empty for plain questions.
	Values map[string]any `json:"values,omitempty"`
}

// Nudge is the manual "unstick this model call" signal: it cancels the
// in-flight call_model activity and retries the turn with a fresh attempt.
// Model calls are pure (no side effects, cached prompt prefix), so a retry is
// always safe. Turn 0 matches whatever turn is currently in flight — the UI
// normally pins the exact turn to avoid acting on a stale request.
type Nudge struct {
	Turn    int    `json:"turn"`
	ActorID string `json:"actor_id,omitempty"`
}

// UserNote carries a chat message the user sent while the run was already in
// progress: the workflow appends it to the conversation at the nearest turn
// boundary instead of letting the client start a parallel run.
type UserNote struct {
	MessageID string `json:"message_id,omitempty"`
	Text      string `json:"text"`
	ActorID   string `json:"actor_id,omitempty"`
}

// RunControlSignal is the payload of kernel.pause / kernel.resume
// (docs/execution-control-plane.md §7.1–7.2): the intervention that sent the
// command. A redelivered signal carrying the same InterventionID never counts
// twice — pause/resume depth stays deterministic on replay.
type RunControlSignal struct {
	Reason         string `json:"reason,omitempty"`
	ActorID        string `json:"actor_id,omitempty"`
	InterventionID string `json:"intervention_id,omitempty"`
}

// Agent-to-agent collaboration (docs/temporality-agent-collaboration-spec.md):
// ask_agent delivers an AgentMessage into the target run's workflow via
// kernel.agent_message; the recipient answers with the answer_agent tool,
// which signals the asker's workflow back via kernel.agent_reply. Delivery is
// always at a turn boundary — an incoming message never interrupts the
// recipient's current work (steering semantics).
type AgentMessage struct {
	// RequestID is stable for the whole request/response pair: "req-" + hash of
	// the asker's operation id — retries of the same ask land on the same id.
	RequestID   string `json:"request_id"`
	FromRunID   string `json:"from_run_id"`
	FromAgentID string `json:"from_agent_id,omitempty"`
	FromRole    string `json:"from_role,omitempty"`
	Type        string `json:"type"`
	// Payload is the canonical JSON of the caller's payload argument,
	// bounded (normalizeAskPayload) — strings stay verbatim.
	Payload string `json:"payload"`
	// Mode is informational for the recipient ("wait" | "async"); the
	// recipient answers the same way either way.
	Mode   string `json:"mode"`
	SentAt string `json:"sent_at"`
	// LateReplyDepth is the asker's own late-reply generation at ask time
	// (RunInput.LateReplyDepth, stamped by the ask_agent tool). The answering
	// side reads it when the reply outlives the asker: a follow-up may spawn
	// only while the asker's generation stays under the kernel-wide cap.
	LateReplyDepth int `json:"late_reply_depth,omitempty"`
	// FromTaskID is the asker's task — the late-answer follow-up attaches to
	// it (not to the replier's task), so the successor lands in the same
	// task/conversation context as the run it succeeds.
	FromTaskID string `json:"from_task_id,omitempty"`
}

type AgentReply struct {
	RequestID   string `json:"request_id"`
	FromRunID   string `json:"from_run_id"`
	FromAgentID string `json:"from_agent_id,omitempty"`
	FromRole    string `json:"from_role,omitempty"`
	Payload     string `json:"payload"`
}

func AgentRun(ctx workflow.Context, input RunInput) (RunResult, error) {
	result := RunResult{RunID: input.RunID, Status: "running"}
	if input.RunID == "" || input.Project == "" || input.Prompt == "" {
		return result, temporal.NewNonRetryableApplicationError("run_id, project and prompt are required", "InvalidRunInput", nil)
	}
	if input.ActorID == "" {
		input.ActorID = "agent"
	}
	if input.SourceID == "" {
		input.SourceID = "temporality-agent-kernel"
	}
	// Replay compatibility gates (docs/failure-model.md): in-flight runs carry
	// histories recorded by older binaries. Every behavioral change to the
	// wait paths must be gated by GetVersion, so a replay takes the code path
	// that matches the recorded history instead of failing the workflow task
	// on determinism checks. Called unconditionally, in this fixed order.
	noteSteering := workflow.GetVersion(ctx, "delegation-note-steering", workflow.DefaultVersion, 1)
	modelSchedStart := workflow.GetVersion(ctx, "model-schedule-to-start", workflow.DefaultVersion, 1)
	titleParallel := workflow.GetVersion(ctx, "run-title-parallel", workflow.DefaultVersion, 1)
	// Journal transport gate: version 1 records every emit event through a
	// local activity (RecordEventLocal) instead of a queued activity task.
	recordLocal := workflow.GetVersion(ctx, recordEventLocalChangeID, workflow.DefaultVersion, recordEventLocalVersion)
	// Agent collaboration (docs/temporality-agent-collaboration-spec.md):
	// version 1 turns on the kernel.agent_message / kernel.agent_reply signal
	// drains at turn boundaries and the ask_agent/answer_agent tools. In-flight
	// runs replayed from older histories keep draining nothing, exactly as
	// recorded.
	agentCollab := workflow.GetVersion(ctx, "agent-collaboration", workflow.DefaultVersion, 1)
	// Model gate (memory quota): version 1 makes runs poll the kernel's
	// admission verdict before their first model call and queue (deterministic
	// sleeps, outside any activity timeout) while the host is at capacity.
	modelGate := workflow.GetVersion(ctx, "model-gate", workflow.DefaultVersion, 1)
	// Late-answer follow-ups (agent collaboration §4, orphaned replies):
	// version 1 lets the answer_agent branch coalesce onto or spawn a bounded
	// follow-up run of the asker's agent when the asker finished before the
	// answer arrived. Old histories replay the version-0 path (notify only).
	lateFollowups := workflow.GetVersion(ctx, "late-reply-followups", workflow.DefaultVersion, 1)
	// Context compaction (docs/context-compaction.md): version 1 turns on the
	// state-card rebuild of the conversation when the request outgrows the
	// compaction budget. A pre-gate history must replay without the extra
	// activity and without the messages rewrite.
	compaction := workflow.GetVersion(ctx, "context-compaction", workflow.DefaultVersion, 1)
	// ContinueAsNew (docs/context-compaction.md §5): version 1 lets a run shed
	// its workflow history at a clean turn boundary and continue in a fresh
	// execution — otherwise the server's history-size ceiling eventually
	// terminates long runs mid-work. A pre-gate history must replay without
	// the continuation.
	continuation := workflow.GetVersion(ctx, "run-continue-as-new", workflow.DefaultVersion, 1)
	// The team root seeds the shared context handle: every child run of the
	// program (slots, reviewers, delegates below them) inherits it so scratch
	// paths and run-scoped hints stay addressable across the tree.
	if input.Team != nil && input.TeamRootRunID == "" {
		input.TeamRootRunID = input.RunID
	}
	input.MaxTurns = normalizeTurnBudget(input.MaxTurns)
	if input.ApprovalTimeoutSeconds <= 0 {
		input.ApprovalTimeoutSeconds = 3600
	}
	if input.ApprovalTimeoutSeconds > 86400 {
		input.ApprovalTimeoutSeconds = 86400
	}
	activityCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout:    4 * time.Minute,
		ScheduleToCloseTimeout: 5 * time.Minute,
		RetryPolicy:            &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 10 * time.Second, MaximumAttempts: 3},
	})
	// The workflow-facing harness budgets are pinned per run through an
	// activity result: decisions that add or skip commands (the compaction
	// trigger, the payload guard) must replay identically even when the
	// installation settings change while the run is in flight. Pre-gate runs
	// keep the compile-time defaults, exactly as their history recorded.
	budgets := harness.DefaultBudgets()
	if compaction == 1 {
		budgetCtx := workflow.WithLocalActivityOptions(ctx, workflow.LocalActivityOptions{ScheduleToCloseTimeout: 30 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 5 * time.Second, MaximumAttempts: 3}})
		if err := workflow.ExecuteLocalActivity(budgetCtx, HarnessBudgetsLocal, HarnessBudgetsRequest{}).Get(ctx, &budgets); err != nil {
			budgets = harness.DefaultBudgets()
		}
	}
	state := &eventState{run: input, sequence: 0, eventScope: eventScope(input.SourceID, input.Project, input.RunID), parentFrame: input.ParentFrameID, previousEventID: input.ParentEventID, recordLocal: recordLocal, budgets: budgets}
	var frames []string
	defer func() {
		if errors.Is(ctx.Err(), workflow.ErrCanceled) {
			cleanupCtx, _ := workflow.NewDisconnectedContext(ctx)
			cleanupCtx = workflow.WithActivityOptions(cleanupCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 5}})
			_ = emit(cleanupCtx, state, "run.cancelled", nil)
		}
	}()
	started := map[string]any{"task_id": input.TaskID, "role": input.Role, "parent_run_id": input.ParentRunID}
	if input.PolicyVersion != "" {
		// The policy snapshot this run is authorized with (docs/filesystem-
		// policy.md §6.3): the audit anchor for any later policy dispute.
		started["policy_version"] = input.PolicyVersion
	}
	if input.AgentID != "" {
		started["agent_id"] = input.AgentID
	}
	// The attempt number of a turn-limit continuation chain (…-r2 is the
	// second attempt): the runs list shows «× N» so a restart is recognizable
	// at a glance instead of by id suffix archaeology.
	if input.RestartAttempt > 0 {
		started["restart_attempt"] = input.RestartAttempt
	}
	// The initiating request rides the start event: the run overview renders
	// it, and without it the journal has no readable trace of what the run
	// was asked to do (the task row holds the full prompt, but child runs of
	// delegate/plan have no task row at all). Bounded — prompts reach tens of
	// kilobytes and the event stream is not the place for the full body.
	if prompt := strings.TrimSpace(input.Prompt); prompt != "" {
		started["request"] = truncate(prompt, 2000)
	}
	if input.AgentVersion > 0 {
		started["agent_version"] = input.AgentVersion
	}
	// Title and prior-knowledge hints, with the run.started entry between their
	// result handling. The wait order is replay-gated, see runTitleAndHints.
	// A continued execution (ContinueAsNew) skips all of it: the conversation,
	// the title and the hint block ride in the resume state, and run.started
	// belongs to the original execution.
	var messages []llm.Message
	var initialIssuedKnowledgeIDs []string
	if input.Resume != nil {
		messages = input.Resume.Messages
	} else {
		hintBlock, initialIssued, err := runTitleAndHints(ctx, activityCtx, state, input, started, titleParallel)
		if err != nil {
			return result, err
		}
		systemPrompt := systemPromptForRole(input.Role)
		if input.SystemPrompt != "" {
			systemPrompt = input.SystemPrompt
		}
		if skillSection := skillsPromptSection(input.Skills); skillSection != "" {
			systemPrompt += "\n\n" + skillSection
		}
		if interlocutor := interlocutorBlock(input); interlocutor != "" {
			systemPrompt += "\n\n" + interlocutor
		}
		messages = []llm.Message{{Role: "system", Content: systemPrompt}, {Role: "user", Content: input.Prompt}}
		if hintBlock != "" {
			messages = append(messages, llm.Message{Role: "system", Content: hintBlock})
		}
		initialIssuedKnowledgeIDs = initialIssued
		// Mentioned workspace entities (docs/chat-mentions.md): `@kind:id`, bare
		// `@id` and plain pasted ids in the prompt resolve to one compact system
		// block. Version-gated like every schedule change — histories recorded
		// before the gate replay their original command sequence. Best effort:
		// a lookup failure drops the block and the run proceeds as before
		// mentions existed (the agent still resolves ids through its tools).
		if workflow.GetVersion(ctx, "mention-block", workflow.DefaultVersion, 1) == 1 {
			mentionCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 45 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
			var mentionBlock string
			if err := workflow.ExecuteActivity(mentionCtx, ActivityResolveMentions, MentionRequest{Project: input.Project, Prompt: input.Prompt, ExternalExecution: input.ExternalExecution}).Get(ctx, &mentionBlock); err == nil && mentionBlock != "" {
				messages = append(messages, llm.Message{Role: "system", Content: mentionBlock})
			}
		}
		if input.PriorTail != "" {
			messages = append(messages, llm.Message{Role: "system", Content: input.PriorTail})
		}
		if len(input.MCPUnavailable) > 0 {
			messages = append(messages, llm.Message{Role: "system", Content: mcpUnavailableNotice(input.MCPUnavailable)})
		}
	}
	issuedKnowledge := map[string]bool{}
	activatedMCP := map[string]bool{}
	processedActivations := map[string]bool{}
	activationCount, dynamicTokensUsed := 0, 0
	for _, id := range initialIssuedKnowledgeIDs {
		issuedKnowledge[id] = true
	}
	if input.Resume != nil {
		for _, id := range input.Resume.IssuedKnowledgeIDs {
			issuedKnowledge[id] = true
		}
		for _, key := range input.Resume.ActivatedMCPServers {
			activatedMCP[key] = true
		}
		for _, key := range input.Resume.ProcessedActivationKeys {
			processedActivations[key] = true
		}
		activationCount = input.Resume.ActivationCount
		dynamicTokensUsed = input.Resume.DynamicActivationTokensUsed
	}
	// Replay safety: the dynamic-activation retrieval budget grew from 30s/45s
	// to 60s/90s. A cold knowledge projection re-projects for ~9 s inside the
	// hints activity (and minutes on a long history), so 30 s left no headroom —
	// hint.delivery died with «Поиск превысил таймаут» at exactly the 30 s
	// ceiling on the stand. Old histories replay the 30s/45s budget. Distinct
	// change id: the priming path uses its own "hints-timeout-budget" gate.
	hintsActivationStartToClose, hintsActivationScheduleToClose := 30*time.Second, 45*time.Second
	if workflow.GetVersion(ctx, "hints-activation-timeout", workflow.DefaultVersion, 1) == 1 {
		hintsActivationStartToClose, hintsActivationScheduleToClose = 60*time.Second, 90*time.Second
	}
	activateRuntimeCandidates := func(candidates []runtimeActivation, turn int) error {
		if input.SkipKnowledge || input.Project == "" || len(candidates) == 0 {
			return nil
		}
		// Budgets are pinned per run; effectiveBudget covers snapshots recorded
		// before the knobs existed (their JSON decodes the new fields as zero).
		budget := state.budget()
		runActivationLimit := effectiveBudget(budget.DynamicHintsPerRun, maxDynamicActivationsPerRun)
		runTokenCap := effectiveBudget(budget.DynamicHintTokensRun, maxDynamicActivationTokens)
		eachTokenCap := effectiveBudget(budget.DynamicHintTokensEach, maxDynamicActivationTokensEach)
		attemptedThisTurn := 0
		for _, candidate := range candidates {
			key := runtimeActivationKey(candidate)
			activationID := runtimeActivationID(input.RunID, key)
			if processedActivations[key] {
				if err := emit(activityCtx, state, "hint.delivery", map[string]any{"activation_id": activationID, "trigger": candidate.Trigger, "activation_source_id": candidate.SourceID, "tool": candidate.Tool, "mcp_server": candidate.MCPServer, "status": "skipped", "reason": "duplicate_situation"}); err != nil {
					return err
				}
				continue
			}
			if attemptedThisTurn >= maxDynamicActivationsPerTurn || activationCount >= runActivationLimit {
				if err := emit(activityCtx, state, "hint.delivery", map[string]any{"activation_id": activationID, "trigger": candidate.Trigger, "activation_source_id": candidate.SourceID, "tool": candidate.Tool, "mcp_server": candidate.MCPServer, "status": "skipped", "reason": "activation_limit"}); err != nil {
					return err
				}
				continue
			}
			processedActivations[key] = true
			attemptedThisTurn++
			activationCount++
			// Tool-triggered hints keep the TOOL context as their retrieval
			// signal (query+tool+tool_result are merged journal-side), so they
			// stay useful even on a glue-word prompt — but the task title is
			// still the better base when the phrase carries no signal.
			query := buildHintQuery(input)
			if query == "" {
				query = strings.TrimSpace(input.HintQuery)
				if query == "" {
					query = strings.TrimSpace(input.Prompt)
				}
			}
			hintsCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: hintsActivationStartToClose, ScheduleToCloseTimeout: hintsActivationScheduleToClose, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
			request := HintRequest{Project: input.Project, RunID: input.RunID, TaskID: input.TaskID, ActorID: input.ActorID, Query: query, Skills: input.Skills, TeamRoot: input.TeamRootRunID, Trigger: candidate.Trigger, ActivationID: activationID, Tool: candidate.Tool, MCPServer: candidate.MCPServer, ToolResult: candidate.ToolResult, ErrorClass: candidate.ErrorClass, IssuedKnowledgeIDs: sortedTrueKeys(issuedKnowledge), ActivationSourceID: candidate.SourceID}
			startedAt := workflow.Now(ctx)
			var hints []Hint
			err := workflow.ExecuteActivity(hintsCtx, ActivityKnowledgeHints, request).Get(ctx, &hints)
			elapsed := workflow.Now(ctx).Sub(startedAt).Milliseconds()
			if err != nil {
				status, reason := runtimeActivationRetrievalFailure(err)
				if eventErr := emit(activityCtx, state, "hint.delivery", map[string]any{"activation_id": activationID, "trigger": candidate.Trigger, "activation_source_id": candidate.SourceID, "tool": candidate.Tool, "mcp_server": candidate.MCPServer, "status": status, "reason": reason, "retrieval_ms": elapsed}); eventErr != nil {
					return eventErr
				}
				continue
			}
			rendered := renderRuntimeHints(hints, dynamicTokensUsed, runTokenCap, eachTokenCap)
			if rendered.Block == "" {
				reason := "no_candidates"
				if len(hints) > 0 {
					reason = "budget_exhausted"
				}
				if eventErr := emit(activityCtx, state, "hint.delivery", map[string]any{"activation_id": activationID, "trigger": candidate.Trigger, "activation_source_id": candidate.SourceID, "tool": candidate.Tool, "mcp_server": candidate.MCPServer, "status": map[bool]string{true: "empty", false: "skipped"}[len(hints) == 0], "reason": reason, "candidate_count": len(hints), "selected_count": 0, "injected_count": 0, "tokens": 0, "retrieval_ms": elapsed}); eventErr != nil {
					return eventErr
				}
				continue
			}
			messages = append(messages, llm.Message{Role: "system", Content: rendered.Block})
			for _, id := range rendered.KeptIDs {
				issuedKnowledge[id] = true
			}
			dynamicTokensUsed += rendered.Tokens
			// The propositions ride the event: the trace must read as «what
			// actually entered the context» — readable statements, not a wall
			// of knowledge ids (ids stay for the dossier links).
			delivery := map[string]any{"activation_id": activationID, "trigger": candidate.Trigger, "activation_source_id": candidate.SourceID, "tool": candidate.Tool, "mcp_server": candidate.MCPServer, "status": "injected", "candidate_count": len(hints), "selected_count": rendered.Kept, "injected_count": rendered.Kept, "knowledge_ids": rendered.KeptIDs, "tokens": rendered.Tokens, "dropped_count": rendered.Dropped, "retrieval_ms": elapsed}
			if len(rendered.KeptIDs) > 0 {
				byID := make(map[string]string, len(hints))
				for _, hint := range hints {
					byID[hint.KnowledgeID] = hint.Proposition
				}
				items := make([]map[string]string, 0, len(rendered.KeptIDs))
				for _, id := range rendered.KeptIDs {
					items = append(items, map[string]string{"id": id, "proposition": truncateRunes(byID[id], 140)})
				}
				delivery["knowledge_items"] = items
			}
			if eventErr := emit(activityCtx, state, "hint.delivery", delivery); eventErr != nil {
				return eventErr
			}
		}
		return nil
	}
	// Hint usage is NOT recorded here: injection is an offer, not a use. The
	// honest used/ignored signal is derived from the run's own output after it
	// finishes (see runKnowledgeExtraction) so reuse accounting and aging track
	// actual influence, not retrieval luck.
	delegations := 0
	// Plan calls in this run, for unique child run ids across re-plans.
	plans := 0
	// Acceptance-gate verdict of this run (docs/agent-delegation.md): set when
	// a reviewer task calls submit_review; the run finishes at the end of that
	// turn. Nil for normal runs — the plan executor treats that as accept.
	var reviewVerdict *ReviewVerdict
	reviewSubmitted := false
	// planAnswers carries bounded answers of completed plan tasks across plans
	// of the same run: a later plan (re-plan of the tail) can reference them via
	// {{task-id.answer}} placeholders without re-running the work.
	planAnswers := map[string]string{}
	// Policy accounting (docs/org-structure.md §24): limits are resolved from
	// the org position at run start; the workflow enforces them at turn
	// boundaries and stops the run with a forced finale when one is exhausted.
	usedTokens := 0
	usedCostUSD := 0.0
	runStartedAt := workflow.Now(ctx)
	waitForMatrixHuman := func(operationID, hash string, ttl time.Duration) (bool, Approval, bool, error) {
		// Время ожидания владельца не входит в срок выполнения задачи — даже
		// ограниченное TTL: дедлайн рана меряет работу агента, а не реакцию
		// человека. ttl < 0 — вечное ожидание.
		started := workflow.Now(ctx)
		approved, answer, timedOut, err := awaitApproval(ctx, operationID, ttl, func(answer Approval) bool {
			return answer.ActorID == input.MatrixHumanThread.OwnerID && answer.ArgumentsHash == hash
		})
		runStartedAt = runStartedAt.Add(workflow.Now(ctx).Sub(started))
		return approved, answer, timedOut, err
	}
	// Model-gate bookkeeping: time spent waiting at the memory gate does not
	// consume the run's wall-clock budget — the run was honest about its
	// planned work, the host just could not take it yet.
	var gateQueuedTotal time.Duration
	forcedFinaleReason := "" // empty = turn budget; policy checks set their own
	// Subtree spend rollup: every awaited child run (delegate or plan task)
	// adds its own totals here, so run.completed and team.completed report
	// honest numbers without replaying the journal.
	var subtree subtreeTotals
	// executePlan validates, resolves and runs a whole plan DAG inside one
	// tool call (docs/agent-delegation.md, plans). Defined before the turn
	// loop: team program runs (docs/agent-teams.md §9) execute it directly,
	// without a model turn at the root. Rejections before the first child
	// starts are inline failures with effect=none; after that a failed task
	// skips only its transitive dependents while independent branches finish.
	// Prior plan answers from the same run are available to task prompts as
	// {{task-id.answer}} placeholders (re-plan support).
	executePlan := func(call llm.ToolCall, operationID, argumentsHash string, startTool func() error, turn int) (string, *planExecution, error) {
		if err := startTool(); err != nil {
			return "", nil, err
		}
		reject := func(detail string) (string, *planExecution, error) {
			if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": "plan", "error_type": "plan_invalid", "effect": "none", "detail": detail}); err != nil {
				return "", nil, err
			}
			return "Plan rejected before execution, no effect: " + detail + ". Re-issue the plan with corrected arguments.", nil, nil
		}
		spec, parseErr := planSpecFromArgs(call.Args)
		if parseErr != "" {
			return reject(parseErr)
		}
		if input.DelegationDepth >= MaxDelegationDepth {
			if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": "plan", "error_type": "delegation_depth_exceeded", "effect": "none", "depth": input.DelegationDepth}); err != nil {
				return "", nil, err
			}
			return "Plan rejected before execution, no effect: the delegation depth limit is reached. Perform the remaining work yourself with your own tools.", nil, nil
		}
		dag, validationErr := validatePlanSpec(spec, planAnswers)
		if validationErr != "" {
			return reject(validationErr)
		}
		plans++
		planOrdinal := plans
		// Child run ids must be unique per plan call and per launch round:
		// workflow ids and event scopes derive from them, and the append-only
		// outbox rejects a reused id carrying new content. A relaunched task
		// (rework round, re-plan) is a new durable attempt, not a replay — so it
		// gets its own id instead of colliding with the recorded events of the
		// previous attempt. First plan, first round keeps the historical format.
		planTaskRunID := func(index int, taskID string, round int) string {
			id := input.RunID + "/plan"
			if planOrdinal > 1 {
				id += strconv.Itoa(planOrdinal)
			}
			id += fmt.Sprintf("/%02d-%s", index+1, taskID)
			if round > 1 {
				id += fmt.Sprintf("-r%d", round)
			}
			return id
		}
		agentIDs := map[string]string{}
		taskIndex := map[string]int{}
		for index := range spec.Tasks {
			agentIDs[spec.Tasks[index].ID] = spec.Tasks[index].AgentID
			taskIndex[spec.Tasks[index].ID] = index
		}
		// Resolve every task up front: an unknown agent rejects the whole plan
		// before any child starts (effect=none) — no partial fan-out on a typo.
		// The result is validation-only: every launch re-resolves, because a plan
		// can run for hours (gated tasks, rework rounds) and agent config changed
		// in between must reach the launches that still run.
		resolveCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 40 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 10 * time.Second, MaximumAttempts: 3}})
		for index := range spec.Tasks {
			task := spec.Tasks[index]
			childRunID := planTaskRunID(index, task.ID, 1)
			var childInput RunInput
			resolveErr := workflow.ExecuteActivity(resolveCtx, ActivityResolveAgent, ResolveAgentRequest{Project: input.Project, AgentID: task.AgentID, RunID: childRunID, TaskID: input.TaskID, Prompt: task.Prompt, ActorID: input.ActorID, MaxTurns: task.MaxTurns, DelegationDepth: input.DelegationDepth + 1, Filesystem: input.Filesystem, PolicyVersion: input.PolicyVersion, ExternalExecution: input.ExternalExecution}).Get(ctx, &childInput)
			if resolveErr != nil {
				if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": "plan", "error_type": "agent_resolution_failed", "effect": "none", "detail": boundedFailureDetail(resolveErr)}); err != nil {
					return "", nil, err
				}
				return "Plan rejected before execution, no effect: agent \"" + task.AgentID + "\" for task \"" + task.ID + "\" could not be resolved (" + boundedFailureDetail(resolveErr) + "). List valid ids with the agents tool and re-issue the plan with exact agent_id values.", nil, nil
			}
		}
		// Acceptance-gate budget (docs/agent-delegation.md): a task may be
		// sent back at most maxRework times, so one plan launches at most
		// tasks × (1+maxRework) child runs before settling honestly.
		maxRework := spec.MaxRework
		if maxRework <= 0 {
			maxRework = DefaultMaxRework
		}
		launchBudget := len(spec.Tasks) * (1 + maxRework)
		totalLaunches := 0
		tasksData := make([]map[string]any, 0, len(spec.Tasks))
		for index := range spec.Tasks {
			task := spec.Tasks[index]
			deps := task.DependsOn
			if deps == nil {
				deps = []string{}
			}
			entry := map[string]any{"id": task.ID, "agent_id": task.AgentID, "depends_on": deps}
			if len(task.ReviewOf) > 0 {
				entry["review_of"] = append([]string{}, task.ReviewOf...)
			}
			tasksData = append(tasksData, entry)
		}
		startedData := map[string]any{"operation_id": operationID, "goal": spec.Goal, "tasks": tasksData, "max_rework": maxRework, "on_failure": planOnFailurePolicy(spec.OnFailure)}
		if spec.Mode == PlanModeWave {
			startedData["mode"] = PlanModeWave
		}
		if err := emit(activityCtx, state, "plan.started", startedData); err != nil {
			return "", nil, err
		}
		summarizeChild := func(runID string) *ChildRunSummary {
			summaryCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 40 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 10 * time.Second, MaximumAttempts: 3}})
			var summary ChildRunSummary
			if err := workflow.ExecuteActivity(summaryCtx, ActivitySummarizeChildRun, ChildRunSummaryRequest{Project: input.Project, RunID: runID}).Get(ctx, &summary); err != nil {
				return nil
			}
			return &summary
		}
		statuses := map[string]string{} // "" = pending, running, completed, failed, skipped, invalidated
		// Every task gets an explicit pending entry: activeCount() ranges over
		// the map, so tasks that never launched must still count as active.
		for index := range spec.Tasks {
			statuses[spec.Tasks[index].ID] = ""
		}
		answers := map[string]string{}
		outcomesByTask := map[string]planTaskOutcome{}
		var inflightPlan []*planPendingTask
		// Wave mode (mode="wave"): after the first in-flight batch settles, the
		// call returns instead of driving the whole DAG — newly-ready tasks are
		// left pending for the parent's re-issue (see the launch phase gate).
		drainedOnce := false
		stagedRemaining := []string{}
		// Acceptance-gate state (docs/agent-delegation.md): rework rounds used
		// per task, child launches per task, per-round feedback, and why a
		// running child was cancelled (its upstream reopened or died).
		attempts := map[string]int{}
		launches := map[string]int{}
		lastAnswer := map[string]string{}
		reworkFeedback := map[string]string{}
		staleReason := map[string]string{}
		var rejections []planRejection
		activeCount := func() int {
			count := 0
			for _, s := range statuses {
				if s == "" || s == "running" {
					count++
				}
			}
			return count
		}
		// skipBranch settles the pending dependents of a dead task. The reason
		// tells the UI and the summary whether the blocker failed or merely never
		// finished (an incomplete upstream leaves its consumers nothing to build on).
		skipBranch := func(blockedFrom, reason string) error {
			queue := append([]string{}, dag.Dependents[blockedFrom]...)
			for len(queue) > 0 {
				id := queue[0]
				queue = queue[1:]
				if statuses[id] != "" {
					continue
				}
				statuses[id] = planStatusSkipped
				outcomesByTask[id] = planTaskOutcome{TaskID: id, AgentID: agentIDs[id], Status: planStatusSkipped, BlockedBy: blockedFrom, SkipReason: reason}
				if err := emit(activityCtx, state, "plan.task.skipped", map[string]any{"operation_id": operationID, "task_id": id, "agent_id": agentIDs[id], "reason": reason, "blocked_by": blockedFrom}); err != nil {
					return err
				}
				queue = append(queue, dag.Dependents[id]...)
			}
			return nil
		}
		// cancelRunningChild requests cancellation of a still-inflight child;
		// tasks whose future already resolved are skipped silently.
		cancelRunningChild := func(taskID string) {
			for _, pending := range inflightPlan {
				if pending.taskID == taskID && pending.exec.ID != "" {
					_ = workflow.RequestCancelExternalWorkflow(ctx, pending.exec.ID, pending.exec.RunID)
					return
				}
			}
		}
		// Failure policies (on_failure): after the first failed or incomplete
		// task, "abort" cancels running children and returns the summary
		// immediately; "stop" keeps running branches and only stops launching
		// new work. Both settle pending tasks synchronously in spec order —
		// deterministic executor state — and make the summary lead with the
		// cause, so the parent can diagnose and re-issue instead of waiting out
		// a doomed DAG.
		onFailureAbort := spec.OnFailure == PlanOnFailureAbort
		onFailureStop := spec.OnFailure == PlanOnFailureStop
		abortedBy := ""
		stoppedBy := ""
		settlePending := func(reason, blockedBy string) error {
			for index := range spec.Tasks {
				id := spec.Tasks[index].ID
				if statuses[id] != "" {
					continue
				}
				statuses[id] = planStatusSkipped
				outcomesByTask[id] = planTaskOutcome{TaskID: id, AgentID: agentIDs[id], Status: planStatusSkipped, SkipReason: reason, BlockedBy: blockedBy}
				if err := emit(activityCtx, state, "plan.task.skipped", map[string]any{"operation_id": operationID, "task_id": id, "agent_id": agentIDs[id], "reason": reason, "blocked_by": blockedBy}); err != nil {
					return err
				}
			}
			return nil
		}
		requestAbort := func(taskID string) error {
			if !onFailureAbort || abortedBy != "" {
				return nil
			}
			abortedBy = taskID
			if err := emit(activityCtx, state, "plan.aborted", map[string]any{"operation_id": operationID, "task_id": taskID, "agent_id": agentIDs[taskID]}); err != nil {
				return err
			}
			if err := settlePending("plan_aborted", taskID); err != nil {
				return err
			}
			for _, pending := range inflightPlan {
				cancelRunningChild(pending.taskID)
			}
			return nil
		}
		requestStop := func(taskID string) error {
			if !onFailureStop || stoppedBy != "" || abortedBy != "" {
				return nil
			}
			stoppedBy = taskID
			if err := emit(activityCtx, state, "plan.stopped", map[string]any{"operation_id": operationID, "task_id": taskID, "agent_id": agentIDs[taskID]}); err != nil {
				return err
			}
			return settlePending("plan_stopped", taskID)
		}
		// A policy already fired: tasks reopened later (a rework verdict after a
		// stop) must settle instead of staying pending forever.
		haltFired := func() bool { return abortedBy != "" || stoppedBy != "" }
		requestFailurePolicy := func(taskID string) error {
			if err := requestAbort(taskID); err != nil {
				return err
			}
			return requestStop(taskID)
		}
		// regateDownstream re-opens the consumers of a reopened task: completed
		// dependents go back to pending (their stale answers are dropped), running
		// ones are cancelled and re-gated when their future resolves, pending ones
		// just get their dep counter restored. The graph never gains edges —
		// this is executor state, not a back-edge in the DAG.
		regateDownstream := func(root string) error {
			var walk func(id string) error
			walk = func(id string) error {
				for _, dependent := range dag.Dependents[id] {
					switch statuses[dependent] {
					case "":
						dag.DepsLeft[dependent]++
					case planStatusCompleted:
						dag.DepsLeft[dependent]++
						statuses[dependent] = ""
						delete(answers, dependent)
						delete(planAnswers, dependent)
						delete(outcomesByTask, dependent)
						if err := emit(activityCtx, state, "plan.task.invalidated", map[string]any{"operation_id": operationID, "task_id": dependent, "agent_id": agentIDs[dependent], "reason": "upstream_rework"}); err != nil {
							return err
						}
						if err := walk(dependent); err != nil {
							return err
						}
					case "running":
						dag.DepsLeft[dependent]++
						if _, stale := staleReason[dependent]; !stale {
							staleReason[dependent] = "upstream_rework"
							if err := emit(activityCtx, state, "plan.task.invalidated", map[string]any{"operation_id": operationID, "task_id": dependent, "agent_id": agentIDs[dependent], "reason": "upstream_rework"}); err != nil {
								return err
							}
							cancelRunningChild(dependent)
						}
					}
				}
				return nil
			}
			return walk(root)
		}
		// discardDownstream settles the branch under a task that exhausted its
		// rework rounds: nothing downstream may run on the rejected result.
		// Pending dependents are skipped, completed ones invalidated, running
		// ones cancelled into invalidated.
		discardDownstream := func(root string) error {
			var walk func(id string) error
			walk = func(id string) error {
				for _, dependent := range dag.Dependents[id] {
					switch statuses[dependent] {
					case "":
						statuses[dependent] = planStatusSkipped
						outcomesByTask[dependent] = planTaskOutcome{TaskID: dependent, AgentID: agentIDs[dependent], Status: planStatusSkipped, BlockedBy: id, SkipReason: "upstream_rework_exhausted"}
						if err := emit(activityCtx, state, "plan.task.skipped", map[string]any{"operation_id": operationID, "task_id": dependent, "agent_id": agentIDs[dependent], "reason": "upstream_rework_exhausted", "blocked_by": id}); err != nil {
							return err
						}
						if err := walk(dependent); err != nil {
							return err
						}
					case planStatusCompleted:
						dag.DepsLeft[dependent]++
						statuses[dependent] = planStatusInvalidated
						delete(answers, dependent)
						delete(planAnswers, dependent)
						outcomesByTask[dependent] = planTaskOutcome{TaskID: dependent, AgentID: agentIDs[dependent], Status: planStatusInvalidated, BlockedBy: id, SkipReason: "upstream_rework_exhausted"}
						if err := emit(activityCtx, state, "plan.task.invalidated", map[string]any{"operation_id": operationID, "task_id": dependent, "agent_id": agentIDs[dependent], "reason": "upstream_rework_exhausted"}); err != nil {
							return err
						}
						if err := walk(dependent); err != nil {
							return err
						}
					case "running":
						dag.DepsLeft[dependent]++
						if _, stale := staleReason[dependent]; !stale {
							staleReason[dependent] = "upstream_dead"
							if err := emit(activityCtx, state, "plan.task.invalidated", map[string]any{"operation_id": operationID, "task_id": dependent, "agent_id": agentIDs[dependent], "reason": "upstream_rework_exhausted"}); err != nil {
								return err
							}
							cancelRunningChild(dependent)
						}
					}
				}
				return nil
			}
			return walk(root)
		}
		failTask := func(taskID, childRunID, errorType string, err error, summary *ChildRunSummary) error {
			statuses[taskID] = planStatusFailed
			outcomesByTask[taskID] = planTaskOutcome{TaskID: taskID, AgentID: agentIDs[taskID], ChildRunID: childRunID, Status: planStatusFailed, Error: boundedFailureDetail(err)}
			data := map[string]any{"operation_id": operationID, "task_id": taskID, "child_run_id": childRunID, "agent_id": agentIDs[taskID], "error_type": errorType, "error": boundedFailureDetail(err), "effect": "uncertain"}
			if summary != nil {
				data["child_ops_total"] = summary.Total
				data["child_ops_unresolved"] = summary.Unresolved
				if summary.Unresolved == 0 && summary.Total > 0 {
					data["effect"] = "occurred"
				}
				if summary.Total == 0 {
					data["effect"] = "none"
				}
			}
			if err := emit(activityCtx, state, "plan.task.failed", data); err != nil {
				return err
			}
			if err := requestFailurePolicy(taskID); err != nil {
				return err
			}
			return skipBranch(taskID, "upstream_failed")
		}
		// The loop runs until every task reaches a terminal status (completed,
		// failed, skipped, invalidated); rework rounds move tasks back to pending.
		for activeCount() > 0 {
			// Run-time policy: stop launching new tasks past the limit; running
			// children finish, pending ones are skipped honestly.
			if input.TimeoutSeconds > 0 && workflow.Now(ctx).Sub(runStartedAt) >= time.Duration(input.TimeoutSeconds)*time.Second {
				for index := range spec.Tasks {
					id := spec.Tasks[index].ID
					if statuses[id] != "" {
						continue
					}
					statuses[id] = planStatusSkipped
					outcomesByTask[id] = planTaskOutcome{TaskID: id, AgentID: agentIDs[id], Status: planStatusSkipped, SkipReason: "run_time_limit"}
					if err := emit(activityCtx, state, "plan.task.skipped", map[string]any{"operation_id": operationID, "task_id": id, "agent_id": agentIDs[id], "reason": "run_time_limit"}); err != nil {
						return "", nil, err
					}
				}
				if len(inflightPlan) == 0 {
					break
				}
			}
			// Launch every ready task in spec order while slots are free. Past the
			// launch budget (rework included) ready tasks are skipped honestly.
			// Wave mode gates the second and later launch phases: only tasks that
			// already ran (rework reopenings) may launch — never-run tasks stay
			// pending for the parent's re-issue, and the call returns after the
			// current in-flight batch settles.
			budgetExhausted := totalLaunches >= launchBudget
			stagedRemaining = stagedRemaining[:0]
			for index := range spec.Tasks {
				task := spec.Tasks[index]
				if statuses[task.ID] != "" || dag.DepsLeft[task.ID] > 0 {
					continue
				}
				if haltFired() {
					// A failure policy fired after this task was reopened: settle it
					// instead of launching into a stopped/aborted plan.
					reason := "plan_stopped"
					blockedBy := stoppedBy
					if abortedBy != "" {
						reason, blockedBy = "plan_aborted", abortedBy
					}
					statuses[task.ID] = planStatusSkipped
					outcomesByTask[task.ID] = planTaskOutcome{TaskID: task.ID, AgentID: agentIDs[task.ID], Status: planStatusSkipped, SkipReason: reason, BlockedBy: blockedBy}
					if err := emit(activityCtx, state, "plan.task.skipped", map[string]any{"operation_id": operationID, "task_id": task.ID, "agent_id": agentIDs[task.ID], "reason": reason, "blocked_by": blockedBy}); err != nil {
						return "", nil, err
					}
					continue
				}
				if spec.Mode == PlanModeWave && drainedOnce && launches[task.ID] == 0 {
					// A newly-ready task from a later stage: leave pending for the
					// parent's re-issue.
					stagedRemaining = append(stagedRemaining, task.ID)
					continue
				}
				if len(inflightPlan) >= delegationWidthLimit(&input) {
					break
				}
				if budgetExhausted {
					statuses[task.ID] = planStatusSkipped
					outcomesByTask[task.ID] = planTaskOutcome{TaskID: task.ID, AgentID: agentIDs[task.ID], Status: planStatusSkipped, SkipReason: "execution_budget"}
					if err := emit(activityCtx, state, "plan.task.skipped", map[string]any{"operation_id": operationID, "task_id": task.ID, "agent_id": agentIDs[task.ID], "reason": "execution_budget"}); err != nil {
						return "", nil, err
					}
					continue
				}

				childRunID := planTaskRunID(index, task.ID, launches[task.ID]+1)
				// Resolve at launch time, not from the plan-start snapshot: gated
				// tasks and rework rounds can launch hours after validation, and a
				// config change in between (a raised turn budget, a different model,
				// rotated policies) must reach them. Existence was validated up
				// front; a failure here fails only this task — nothing started for
				// it, so the effect is none — and dependents are skipped honestly.
				var child RunInput
				if resolveErr := workflow.ExecuteActivity(resolveCtx, ActivityResolveAgent, ResolveAgentRequest{Project: input.Project, AgentID: task.AgentID, RunID: childRunID, TaskID: input.TaskID, Prompt: task.Prompt, ActorID: input.ActorID, MaxTurns: task.MaxTurns, DelegationDepth: input.DelegationDepth + 1, Filesystem: input.Filesystem, PolicyVersion: input.PolicyVersion, ExternalExecution: input.ExternalExecution}).Get(ctx, &child); resolveErr != nil {
					statuses[task.ID] = planStatusFailed
					outcomesByTask[task.ID] = planTaskOutcome{TaskID: task.ID, AgentID: task.AgentID, ChildRunID: childRunID, Status: planStatusFailed, Error: boundedFailureDetail(resolveErr)}
					if err := emit(activityCtx, state, "plan.task.failed", map[string]any{"operation_id": operationID, "task_id": task.ID, "child_run_id": childRunID, "agent_id": task.AgentID, "error_type": "agent_resolution_failed", "error": boundedFailureDetail(resolveErr), "effect": "none"}); err != nil {
						return "", nil, err
					}
					if err := requestFailurePolicy(task.ID); err != nil {
						return "", nil, err
					}
					if err := skipBranch(task.ID, "upstream_failed"); err != nil {
						return "", nil, err
					}
					continue
				}
				child.RunID = childRunID
				child.Prompt = planTaskPrompt(task, answers, planAnswers)
				if input.Team != nil {
					// Team context (docs/agent-teams.md §8): the scratch dir every slot
					// shares plus the contract files of upstream slots — text rides in
					// the prompt, files persist for humans and later stages.
					child.Prompt += teamContextPrompt(input.TeamRootRunID, task)
				}
				if feedback := reworkFeedback[task.ID]; feedback != "" {
					// Rework round: the reviewer rejected the previous result. The
					// task gets the concrete fix instructions plus its last answer —
					// a bounded retry, not a fresh start.
					child.Prompt += "\n\nRework round " + strconv.Itoa(launches[task.ID]+1) + ": the reviewer rejected the previous result.\n\nReviewer feedback\n\n" + feedback
					if previous := lastAnswer[task.ID]; previous != "" {
						child.Prompt += "\n\nYour previous result\n\n" + previous
					}
					delete(reworkFeedback, task.ID)
				}
				if len(task.ReviewOf) > 0 {
					child.Prompt += reviewContractPrompt(task.ReviewOf)
					// The verdict tool is injected and force-allowed: the gate is
					// the plan's contract, not the reviewer agent's own surface.
					child.ReviewOf = task.ReviewOf
					child.Tools = append(slices.Clone(child.Tools), ReviewVerdictTool())
					if len(child.ToolAllowlist) > 0 {
						child.ToolAllowlist = append(slices.Clone(child.ToolAllowlist), "submit_review")
					}
					child.DenyTools = withoutTool(child.DenyTools, "submit_review")
				}
				child.ParentRunID = input.RunID
				// Дочерний запуск использует маршрут владельца исходной задачи.
				child.MatrixHumanThread = input.MatrixHumanThread
				child.ParentFrameID = state.frame
				child.ParentEventID = state.previousEventID
				child.TeamRootRunID = input.TeamRootRunID
				taskDeps := task.DependsOn
				if taskDeps == nil {
					taskDeps = []string{}
				}
				startedData := map[string]any{"operation_id": operationID, "task_id": task.ID, "child_run_id": childRunID, "agent_id": task.AgentID, "depends_on": taskDeps, "round": launches[task.ID] + 1, "max_turns": child.MaxTurns, "prompt": truncate(task.Prompt, 2000)}
				if len(task.ReviewOf) > 0 {
					startedData["review_of"] = append([]string{}, task.ReviewOf...)
				}
				if err := emit(activityCtx, state, "plan.task.started", startedData); err != nil {
					return "", nil, err
				}
				childCtx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{WorkflowID: WorkflowID(input.SourceID, input.Project, childRunID)})
				// An own cancellable context per child: the watchdog (below)
				// cancels THIS child only — the plan must survive a vanished
				// child and keep its other branches running.
				perChildCtx, perChildCancel := workflow.WithCancel(childCtx)
				future := workflow.ExecuteChildWorkflow(perChildCtx, "AgentRun", child)
				var childExec workflow.Execution
				if startErr := future.GetChildWorkflowExecution().Get(ctx, &childExec); startErr != nil {
					perChildCancel()
					if ctx.Err() != nil {
						return "", nil, startErr
					}
					if err := failTask(task.ID, childRunID, "delegated_run_start_failed", startErr, nil); err != nil {
						return "", nil, err
					}
					continue
				}
				statuses[task.ID] = "running"
				launches[task.ID]++
				totalLaunches++
				inflightPlan = append(inflightPlan, &planPendingTask{taskID: task.ID, agentID: task.AgentID, childRunID: childRunID, future: future, exec: childExec, cancel: perChildCancel})
			}
			if len(inflightPlan) == 0 {
				break
			}
			p := inflightPlan[0]
			inflightPlan = inflightPlan[1:]
			// Mid-delegation steering (docs/agent-delegation.md §steering):
			// wait on the child AND the note signal together — a chat addendum
			// wakes the lead immediately and is signalled into every still-
			// running child's mailbox, instead of sitting queued until the
			// whole delegation completes. Gated by version: pre-gate histories
			// replay the plain blocking wait.
			var child RunResult
			var childErr error
			timedOut := false
			if noteSteering == 1 {
				childDone := false
				noteChannel := workflow.GetSignalChannel(ctx, UserNoteSignal)
				selector := workflow.NewSelector(ctx)
				selector.AddFuture(p.future, func(f workflow.Future) {
					childDone = true
					childErr = f.Get(ctx, &child)
				})
				selector.AddReceive(noteChannel, func(c workflow.ReceiveChannel, more bool) {
					if notes := state.pendingUserNotes(ctx); len(notes) > 0 {
						running := runningPlanChildren(inflightPlan, p)
						// Best-effort: a journaling failure here must not fail the
						// child (the callback's only error channel is childErr, and
						// the child is alive) — the note is already delivered.
						_ = forwardUserNotesToChildren(ctx, activityCtx, state, turn, notes, running)
						appendForwardedNotes(&messages, notes)
					}
				})
				// The watchdog (docs/presentation-engine "kernel or Temporal
				// restart removed the run's workflow" class of failures): if the
				// child workflow VANISHES — a kernel or Temporal restart losing
				// its history mid-run — the future never resolves and this plan
				// waits forever (the inbound run of 2026-11-20 hung exactly so).
				// The timer is a workflow command (deterministic on replay); on
				// fire the child is cancelled and the task settles as failed.
				timeoutTimer := workflow.NewTimer(ctx, PlanChildTimeout)
				selector.AddFuture(timeoutTimer, func(f workflow.Future) {
					timedOut = true
					if p.cancel != nil {
						p.cancel()
					}
				})
				for !childDone && !timedOut {
					selector.Select(ctx)
				}
			} else {
				childDone := false
				timeoutTimer := workflow.NewTimer(ctx, PlanChildTimeout)
				selector := workflow.NewSelector(ctx)
				selector.AddFuture(p.future, func(f workflow.Future) {
					childDone = true
					childErr = f.Get(ctx, &child)
				})
				selector.AddFuture(timeoutTimer, func(f workflow.Future) {
					timedOut = true
					if p.cancel != nil {
						p.cancel()
					}
				})
				for !childDone && !timedOut {
					selector.Select(ctx)
				}
			}
			if childErr == nil && !timedOut {
				// Subtree rollup: the child's totals (its own plus its children)
				// flow into this run's honest spend.
				subtree.tokens += child.TotalTokens
				subtree.costUSD += child.CostUSD
			}
			if timedOut {
				// The vanished-workflow watchdog: the child neither completed nor
				// answered a cancellation — it is GONE. Settle the task as failed
				// so dependents skip and the plan finishes instead of wedging.
				if err := failTask(p.taskID, p.childRunID, "child_timeout", fmt.Errorf("plan child %s did not finish within %s (workflow likely lost to a kernel or Temporal restart)", p.childRunID, PlanChildTimeout), summarizeChild(p.childRunID)); err != nil {
					return "", nil, err
				}
				continue
			}
			drainedOnce = true
			// Stale settlement first (docs/agent-delegation.md, acceptance
			// gates): this child was cancelled because its upstream reopened or
			// died. Whatever it produced is discarded — no failure event here,
			// the invalidation was emitted when the branch moved.
			if reason, stale := staleReason[p.taskID]; stale {
				delete(staleReason, p.taskID)
				if reason == "upstream_dead" {
					statuses[p.taskID] = planStatusInvalidated
					outcomesByTask[p.taskID] = planTaskOutcome{TaskID: p.taskID, AgentID: p.agentID, ChildRunID: p.childRunID, Status: planStatusInvalidated, SkipReason: "upstream_rework_exhausted"}
					// Its own pending consumers can no longer run: skip the branch.
					if err := skipBranch(p.taskID, "upstream_failed"); err != nil {
						return "", nil, err
					}
				} else {
					statuses[p.taskID] = ""
					for _, dep := range spec.Tasks[taskIndex[p.taskID]].DependsOn {
						depStatus := statuses[dep]
						blocked := depStatus == planStatusFailed || depStatus == planStatusSkipped || depStatus == planStatusInvalidated || depStatus == planStatusIncomplete
						if blocked {
							reason := "upstream_failed"
							if depStatus == planStatusIncomplete {
								reason = "upstream_incomplete"
							}
							statuses[p.taskID] = planStatusSkipped
							outcomesByTask[p.taskID] = planTaskOutcome{TaskID: p.taskID, AgentID: p.agentID, ChildRunID: p.childRunID, Status: planStatusSkipped, BlockedBy: dep, SkipReason: reason}
							if err := emit(activityCtx, state, "plan.task.skipped", map[string]any{"operation_id": operationID, "task_id": p.taskID, "agent_id": p.agentID, "reason": reason, "blocked_by": dep}); err != nil {
								return "", nil, err
							}
							break
						}
					}
				}
				continue
			}
			if ctx.Err() != nil {
				return "", nil, ctx.Err()
			}
			if childErr != nil {
				// A cancelled child after an abort is the policy working, not a
				// failure: settle it honestly as skipped instead of stacking a
				// bogus plan.task.failed on top of the abort.
				if abortedBy != "" {
					statuses[p.taskID] = planStatusSkipped
					outcomesByTask[p.taskID] = planTaskOutcome{TaskID: p.taskID, AgentID: p.agentID, ChildRunID: p.childRunID, Status: planStatusSkipped, SkipReason: "plan_aborted", BlockedBy: abortedBy}
					if err := emit(activityCtx, state, "plan.task.skipped", map[string]any{"operation_id": operationID, "task_id": p.taskID, "agent_id": p.agentID, "reason": "plan_aborted", "blocked_by": abortedBy}); err != nil {
						return "", nil, err
					}
					continue
				}
				if err := failTask(p.taskID, p.childRunID, "delegated_run_failed", childErr, summarizeChild(p.childRunID)); err != nil {
					return "", nil, err
				}
				continue
			}
			// Honest settlement: a child ended by a policy limit (forced finale)
			// finished its workflow without an error, but its report is a handoff,
			// not the deliverable. The task is incomplete and dependents must not
			// build on unfinished work. Anything else that is not "completed"
			// (cancelled, unknown) settles defensively as a failure: no answer was
			// produced to trust.
			switch child.Status {
			case "completed":
				// Normal settlement below (verdict gate, then completion).
			case "turn_limit", "time_limit", "token_limit", "budget_limit":
				answer, _ := BoundedNarrative(child.Answer)
				statuses[p.taskID] = planStatusIncomplete
				outcomesByTask[p.taskID] = planTaskOutcome{TaskID: p.taskID, AgentID: p.agentID, ChildRunID: p.childRunID, Status: planStatusIncomplete, ChildStatus: child.Status, Turns: child.Turns, Round: launches[p.taskID], Answer: answer, Error: "executor finished by " + child.Status + ", not by its own final answer"}
				if err := emit(activityCtx, state, "plan.task.incomplete", map[string]any{"operation_id": operationID, "task_id": p.taskID, "child_run_id": p.childRunID, "agent_id": p.agentID, "child_status": child.Status, "turns": child.Turns, "round": launches[p.taskID]}); err != nil {
					return "", nil, err
				}
				if err := skipBranch(p.taskID, "upstream_incomplete"); err != nil {
					return "", nil, err
				}
				if err := requestFailurePolicy(p.taskID); err != nil {
					return "", nil, err
				}
				continue
			default:
				status := child.Status
				if status == "" {
					status = "unknown"
				}
				if err := failTask(p.taskID, p.childRunID, "delegated_run_"+status, fmt.Errorf("child run ended with status %q without a final answer", status), summarizeChild(p.childRunID)); err != nil {
					return "", nil, err
				}
				continue
			}
			specTask := spec.Tasks[taskIndex[p.taskID]]
			// Reviewer verdict (acceptance gates): rework reopens the rejected
			// tasks and re-gates their consumers; accept (or no verdict at all)
			// completes normally.
			verdict := ""
			if len(specTask.ReviewOf) > 0 && child.ReviewVerdict != nil {
				verdict = child.ReviewVerdict.Verdict
			}
			if verdict == "rework" {
				rejected := make([]string, 0, len(specTask.ReviewOf))
				feedbacks := map[string]string{}
				for _, reviewed := range specTask.ReviewOf {
					if feedback := strings.TrimSpace(child.ReviewVerdict.Feedback[reviewed]); feedback != "" {
						rejected = append(rejected, reviewed)
						feedbacks[reviewed] = feedback
					}
				}
				if len(rejected) == 0 {
					verdict = "accept" // rework without actionable feedback accepts
				} else {
					// The reviewer task itself is done for this round; its verdict —
					// not its prose — is the deliverable, so no answer is recorded.
					if err := emit(activityCtx, state, "plan.task.completed", map[string]any{"operation_id": operationID, "task_id": p.taskID, "child_run_id": p.childRunID, "agent_id": p.agentID, "child_status": child.Status, "turns": child.Turns, "round": launches[p.taskID], "verdict": "rework"}); err != nil {
						return "", nil, err
					}
					for _, reviewed := range rejected {
						attempts[reviewed]++
						feedback := feedbacks[reviewed]
						if err := emit(activityCtx, state, "plan.task.rejected", map[string]any{"operation_id": operationID, "task_id": reviewed, "agent_id": agentIDs[reviewed], "rejected_by": p.taskID, "round": attempts[reviewed], "feedback": feedback}); err != nil {
							return "", nil, err
						}
						rejections = append(rejections, planRejection{TaskID: reviewed, By: p.taskID, Round: attempts[reviewed], Feedback: feedback})
						if attempts[reviewed] > maxRework {
							// Rework exhausted: the task failed its acceptance gate and
							// nothing downstream may build on the rejected result.
							reviewedRunID := planTaskRunID(taskIndex[reviewed], reviewed, launches[reviewed])
							failure := "rework exhausted after " + strconv.Itoa(maxRework) + " round(s); last reviewer feedback: " + feedback
							statuses[reviewed] = planStatusFailed
							outcomesByTask[reviewed] = planTaskOutcome{TaskID: reviewed, AgentID: agentIDs[reviewed], ChildRunID: reviewedRunID, Status: planStatusFailed, Round: attempts[reviewed], Error: failure}
							if err := emit(activityCtx, state, "plan.task.failed", map[string]any{"operation_id": operationID, "task_id": reviewed, "agent_id": agentIDs[reviewed], "child_run_id": reviewedRunID, "error_type": "rework_exhausted", "round": attempts[reviewed], "max_rework": maxRework, "rejected_by": p.taskID, "error": failure, "effect": "uncertain"}); err != nil {
								return "", nil, err
							}
							if err := discardDownstream(reviewed); err != nil {
								return "", nil, err
							}
							if err := requestFailurePolicy(reviewed); err != nil {
								return "", nil, err
							}
						} else {
							// Reopen: the task runs again with the reviewer's feedback; its
							// stale answer is dropped everywhere so no consumer template
							// resolves to the rejected result.
							lastAnswer[reviewed] = answers[reviewed]
							statuses[reviewed] = ""
							delete(answers, reviewed)
							delete(planAnswers, reviewed)
							delete(outcomesByTask, reviewed)
							reworkFeedback[reviewed] = feedback
							if err := emit(activityCtx, state, "plan.task.reopened", map[string]any{"operation_id": operationID, "task_id": reviewed, "agent_id": agentIDs[reviewed], "round": attempts[reviewed], "rejected_by": p.taskID}); err != nil {
								return "", nil, err
							}
							if err := regateDownstream(reviewed); err != nil {
								return "", nil, err
							}
						}
					}
					// Settle the reviewer: regate marked it stale (a reviewed task
					// reopened), so it re-runs and judges the fixed work; if the branch
					// died instead, the reviewer is invalidated with it.
					if reason, stale := staleReason[p.taskID]; stale {
						delete(staleReason, p.taskID)
						if reason == "upstream_dead" {
							statuses[p.taskID] = planStatusInvalidated
							outcomesByTask[p.taskID] = planTaskOutcome{TaskID: p.taskID, AgentID: p.agentID, ChildRunID: p.childRunID, Status: planStatusInvalidated, SkipReason: "upstream_rework_exhausted"}
							if err := skipBranch(p.taskID, "upstream_failed"); err != nil {
								return "", nil, err
							}
						} else {
							statuses[p.taskID] = ""
						}
					} else {
						statuses[p.taskID] = planStatusCompleted
						outcomesByTask[p.taskID] = planTaskOutcome{TaskID: p.taskID, AgentID: p.agentID, ChildRunID: p.childRunID, Status: planStatusCompleted, ChildStatus: child.Status, Turns: child.Turns, Round: launches[p.taskID], Verdict: "rework", Answer: strings.TrimSpace(child.ReviewVerdict.Summary)}
						for _, dependent := range dag.Dependents[p.taskID] {
							dag.DepsLeft[dependent]--
						}
					}
					continue
				}
			}
			answer, _ := BoundedNarrative(child.Answer)
			answers[p.taskID] = answer
			planAnswers[p.taskID] = answer
			statuses[p.taskID] = planStatusCompleted
			outcome := planTaskOutcome{TaskID: p.taskID, AgentID: p.agentID, ChildRunID: p.childRunID, Status: planStatusCompleted, ChildStatus: child.Status, Turns: child.Turns, Round: launches[p.taskID], Answer: answer}
			completedData := map[string]any{"operation_id": operationID, "task_id": p.taskID, "child_run_id": p.childRunID, "agent_id": p.agentID, "child_status": child.Status, "turns": child.Turns, "round": launches[p.taskID]}
			if verdict != "" {
				outcome.Verdict = verdict
				completedData["verdict"] = verdict
			}
			outcomesByTask[p.taskID] = outcome
			if err := emit(activityCtx, state, "plan.task.completed", completedData); err != nil {
				return "", nil, err
			}
			if input.Team != nil && input.TeamRootRunID != "" && len(specTask.ReviewOf) == 0 {
				// Persist the slot contract into the team scratch (docs/agent-teams.md
				// §8): dependents already get the text in their prompt, the file serves
				// humans and any stage that wants the full deliverable. Best effort —
				// a failed write never fails the team. Rework rounds overwrite it.
				contractCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 15 * time.Second, ScheduleToCloseTimeout: 20 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 10 * time.Second, MaximumAttempts: 3}})
				var contractPath string
				_ = workflow.ExecuteActivity(contractCtx, ActivityWriteTeamContract, TeamContractRequest{Project: input.Project, RunID: input.TeamRootRunID, TaskID: p.taskID, Answer: answer}).Get(contractCtx, &contractPath)
			}
			for _, dependent := range dag.Dependents[p.taskID] {
				dag.DepsLeft[dependent]--
			}
		}
		// Assemble outcomes in spec order for a readable summary.
		outcomes := make([]planTaskOutcome, 0, len(spec.Tasks))
		for index := range spec.Tasks {
			if outcome, ok := outcomesByTask[spec.Tasks[index].ID]; ok {
				outcomes = append(outcomes, outcome)
			}
		}
		statusData := map[string]any{}
		for id, s := range statuses {
			statusData[id] = s
		}
		completedData := map[string]any{"operation_id": operationID, "goal": spec.Goal, "statuses": statusData}
		halt := planHalt{}
		if abortedBy != "" {
			completedData["aborted_by"] = abortedBy
			halt.kind, halt.by = "aborted", abortedBy
		} else if stoppedBy != "" {
			completedData["stopped_by"] = stoppedBy
			halt.kind, halt.by = "stopped", stoppedBy
		}
		if spec.Mode == PlanModeWave {
			completedData["mode"] = PlanModeWave
			for index := range spec.Tasks {
				if statuses[spec.Tasks[index].ID] == "" {
					halt.remaining = append(halt.remaining, spec.Tasks[index].ID)
				}
			}
			if len(halt.remaining) > 0 {
				completedData["remaining"] = append([]string{}, halt.remaining...)
			}
		}
		if err := emit(activityCtx, state, "plan.completed", completedData); err != nil {
			return "", nil, err
		}
		content := planSummary(spec, outcomes, rejections, halt) + initiatorNote(input)
		if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": "plan", "output": compactJSON(content, 1000)}); err != nil {
			return "", nil, err
		}
		return content, &planExecution{Outcomes: outcomes, Rejections: rejections}, nil
	}
	if input.Team != nil {
		return runTeamProgram(ctx, activityCtx, state, input, executePlan, &subtree)
	}
	// advertisedTools is a pure function of the prepared run input: KernelTools()
	// builds a fresh literal, and input.Tools/ToolAllowlist/DenyTools/Project are
	// constants after input preparation — the only writes to input happen at the
	// top of AgentRun, and nothing inside the turn loop takes &input except the
	// read-only delegationWidthLimit. The result is identical on every turn, so
	// compute it once; a local computation issues no workflow commands and needs
	// no GetVersion gate.
	runTools := advertisedTools(&input)
	// The collaboration tools ride the agent-collaboration gate: a run whose
	// history predates the feature never advertises (and so never executes)
	// them, keeping replays deterministic.
	if agentCollab != 1 {
		runTools = withoutCollabTools(runTools)
	}
	// Background operations (docs/agent-async-operations.md): run_command calls
	// with background=true start their RunTool activity here and the turn gets
	// a synthetic «started» result immediately; the futures resolve later and
	// each completion wakes the model with a batched notification. The map is
	// workflow-local and rebuilt deterministically during replay (the
	// ExecuteActivity calls are history records).
	background := map[string]*backgroundOp{}
	// Background delegations (docs/agent-delegation.md): delegate calls with
	// background=true start their child run here and the call is answered
	// immediately («started in the background»); the parent keeps working and
	// each child's final answer arrives with the next batched report. The run
	// never completes past them (the reopen branch and every completion
	// boundary waits them out), so a child is never stranded mid-work. The
	// slice is workflow-local and rebuilt deterministically during replay (the
	// ExecuteChildWorkflow calls are history records).
	backgroundDelegations := []*pendingDelegation{}
	// Agent collaboration state (docs/temporality-agent-collaboration-spec.md):
	// incoming asks this run has not answered yet (request_id → original
	// message, so answer_agent can route the reply), request ids already seen
	// (a redelivered signal never frames twice), and replies that arrived for
	// other request ids while this run was parked in a wait — they are
	// re-framed at the next turn boundary instead of being dropped. All three
	// are workflow-local and rebuilt deterministically during replay.
	incomingAsks := map[string]AgentMessage{}
	// Relay asks (a follow-up run launched to answer for a finished agent)
	// carry the ask in the input — the request_id is valid from turn 1.
	for _, ask := range input.IncomingAsks {
		if strings.TrimSpace(ask.RequestID) != "" {
			incomingAsks[ask.RequestID] = ask
		}
	}
	answeredAsks := map[string]bool{}
	var deferredReplies []AgentReply
	collabState := &collabState{incoming: incomingAsks, answered: answeredAsks}
	// continues counts continue-runs launched on this run's behalf — the
	// deterministic ordinal of <target>/continue/NN run ids.
	continues := 0
	// History-growth accounting for the ContinueAsNew boundary: every
	// call_model input is workflow history forever, so the accumulated
	// request bytes are the honest proxy for what the history holds.
	historyBytes := int64(0)
	firstTurn := 1
	// A continued execution (ContinueAsNew) restores the workflow-local state
	// the fresh history no longer replays: the conversation itself rides in
	// the messages branch above; counters and the journal chain come here.
	if resume := input.Resume; resume != nil {
		usedTokens = resume.UsedTokens
		usedCostUSD = resume.UsedCostUSD
		runStartedAt = resume.StartedAt
		planAnswers = resume.PlanAnswers
		if planAnswers == nil {
			planAnswers = map[string]string{}
		}
		plans = resume.Plans
		delegations = resume.Delegations
		subtree = subtreeTotals{tokens: resume.SubtreeTokens, costUSD: resume.SubtreeCostUSD}
		gateQueuedTotal = resume.GateQueuedTotal
		forcedFinaleReason = resume.ForcedFinaleReason
		deferredReplies = resume.DeferredReplies
		continues = resume.Continues
		frames = resume.Frames
		if frames == nil {
			frames = []string{}
		}
		firstTurn = resume.NextTurn
		for id, ask := range resume.CollabIncoming {
			incomingAsks[id] = ask
		}
		for id := range resume.AnsweredAsks {
			answeredAsks[id] = true
		}
		state.sequence = resume.EventSequence
		state.previousEventID = resume.PreviousEventID
		state.frame = resume.Frame
	}
	// Memory quota gate: while the host is at capacity the run queues here —
	// deterministic sleeps, no activity timeouts, no wall-clock spend. The
	// starter's channels get one notice on entry and one at the milestones
	// (next up, first in line); delegated children stay silent, their trace
	// rows tell the story. A queued-too-long run ends honestly instead of
	// surfacing on a swapping host.
	// Memory budget gate: the run declares its sandbox memory requirement
	// (SandboxSpec.Memory — the same --memory its container gets) and the
	// gate admits it when the SUM of admitted runs' requirements fits the
	// host budget. While queued the run sleeps deterministically — no
	// activity timeouts, no wall-clock spend; the starter's channels get one
	// notice on entry and one at the milestones. Delegated children stay
	// silent, their trace rows tell the story.
	gateMemoryMB := ParseMemoryMB(sandboxMemorySpec(input))
	if gateMemoryMB <= 0 {
		gateMemoryMB = gateDefaultRunMemoryMB
	}
	// The ledger entry's container identity: the same scratch key run_command
	// derives, so the gate's reconcile loop can map docker stats back to this
	// run (sandbox.SanitizeScratchToken — mirrored here to avoid the package
	// dependency in deterministic code; the chars it keeps are exactly these).
	gateScratchKey := sanitizeGateToken(input.Project) + "/" + sanitizeGateToken(input.RunID)
	for modelGate == 1 && gateQueuedTotal < ModelGateQueueTimeout {
		gateCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 15 * time.Second, ScheduleToCloseTimeout: 20 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
		noticeCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 45 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
		budgetCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 15 * time.Second, ScheduleToCloseTimeout: 20 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
		var verdict ModelGateVerdictResult
		if err := workflow.ExecuteActivity(gateCtx, ActivityModelGateVerdict, ModelGateAdmission{RunID: input.RunID, MemoryMB: gateMemoryMB, QuotaMB: input.MemoryBudgetMB, QuotaRuns: input.MaxConcurrentRuns, ScratchKey: gateScratchKey}).Get(ctx, &verdict); err != nil || verdict.WaitSeconds == 0 {
			// Admitted (or the gate itself failed — never wedge a run on a
			// broken probe): claim the budget for the whole run lifetime and
			// proceed; the ledger entry renews per turn and expires if the
			// run dies.
			var budget ModelGateBudgetResult
			if err := workflow.ExecuteActivity(budgetCtx, ActivityModelGateBudget, ModelGateBudgetInput{Op: "acquire", RunID: input.RunID, MemoryMB: gateMemoryMB, QuotaMB: input.MemoryBudgetMB, QuotaRuns: input.MaxConcurrentRuns, ScratchKey: gateScratchKey}).Get(ctx, &budget); err != nil || budget.Admitted {
				break
			}
			// Lost the race after the verdict — one poll cycle, then re-verdict.
			workflow.Sleep(ctx, 10*time.Second)
			gateQueuedTotal = workflow.Now(ctx).Sub(runStartedAt)
			continue
		}
		queuedAt := workflow.Now(ctx)
		notifiedPosition := verdict.Position
		if err := emit(activityCtx, state, "run.queued", map[string]any{
			"position": verdict.Position, "wait_seconds": verdict.WaitSeconds, "memory_mb": gateMemoryMB,
			"reason": verdict.Reason, "used_mb": verdict.UsedMB, "budget_mb": verdict.BudgetMB,
			"admitted": verdict.Admitted, "max_runs": verdict.MaxRuns,
		}); err != nil {
			return result, err
		}
		// One channel notice at entry: only directly-started runs speak —
		// delegated children answer to their parent, not to a human.
		if input.DelegationDepth == 0 {
			_ = workflow.ExecuteActivity(noticeCtx, ActivityNotifyActorText, NotifyActorTextInput{ActorID: input.ActorID, Text: queueNoticeText(verdict)}).Get(ctx, nil)
		}
		for verdict.WaitSeconds > 0 && workflow.Now(ctx).Sub(queuedAt) < ModelGateQueueTimeout {
			workflow.Sleep(ctx, time.Duration(verdict.WaitSeconds)*time.Second)
			gateQueuedTotal = workflow.Now(ctx).Sub(queuedAt)
			if err := workflow.ExecuteActivity(gateCtx, ActivityModelGateVerdict, ModelGateAdmission{RunID: input.RunID, MemoryMB: gateMemoryMB, QuotaMB: input.MemoryBudgetMB, QuotaRuns: input.MaxConcurrentRuns, ScratchKey: gateScratchKey}).Get(ctx, &verdict); err != nil {
				// A failed re-poll is not an answer: the ctx still holds the stale
				// WaitSeconds, and break here would fall through to the expired
				// path — the 2026-12-08 incident failed 4-minute-old runs that way
				// instead of waiting out the 6h queue bound. Wait one poll cycle
				// and re-verdict; the loop's ModelGateQueueTimeout check still
				// ends a genuinely stuck queue.
				workflow.Sleep(ctx, 10*time.Second)
				gateQueuedTotal = workflow.Now(ctx).Sub(queuedAt)
				continue
			}
			if verdict.WaitSeconds == 0 {
				break
			}
			// Milestone notices: «you are next» and «one ahead of you» —
			// the positions a human can still act on, without spamming
			// the channels on every poll.
			if input.DelegationDepth == 0 && gateQueuedTotal >= time.Minute {
				for _, milestone := range QueueNoticeMilestones {
					if verdict.Position <= milestone && notifiedPosition > milestone {
						_ = workflow.ExecuteActivity(noticeCtx, ActivityNotifyActorText, NotifyActorTextInput{ActorID: input.ActorID, Text: queueNoticeText(verdict)}).Get(ctx, nil)
						notifiedPosition = verdict.Position
						break
					}
				}
			}
		}
		if verdict.WaitSeconds > 0 {
			// Day-scale queue timeout: the run never started — finish
			// honestly, nothing ran and nothing is uncertain.
			if err := emit(activityCtx, state, "run.queued_expired", map[string]any{"queued_for_seconds": int(gateQueuedTotal.Seconds())}); err != nil {
				return result, err
			}
			// queued_expired is a lifecycle marker, not a terminal: without
			// run.failed the journal-based runs list reads this run as live
			// forever (the 2026-12-08 zombies sat there for a day).
			result.Answer = "The server stayed at capacity too long — this request was queued and never started. Nothing ran; retry when the load drops."
			if err := emit(activityCtx, state, "run.failed", map[string]any{
				"error": result.Answer, "error_type": "queued_expired", "queued_for_seconds": int(gateQueuedTotal.Seconds()),
			}); err != nil {
				return result, err
			}
			result.Status = "failed"
			return result, nil
		}
		if err := emit(activityCtx, state, "run.queued_cleared", map[string]any{"queued_for_seconds": int(gateQueuedTotal.Seconds())}); err != nil {
			return result, err
		}
	}
	for turn := firstTurn; turn <= input.MaxTurns; turn++ {
		result.Turns = turn
		// Pause/resume (docs/execution-control-plane.md §7.1–7.2): at a step
		// boundary a pause stops the run before the next turn is built; the wait
		// shifts out of the wall-clock budget like a human-approval wait.
		pausedFor, pauseErr := state.awaitRunResume(ctx, activityCtx, turn)
		if pauseErr != nil {
			return result, pauseErr
		}
		runStartedAt = runStartedAt.Add(pausedFor)
		// History hygiene (docs/context-compaction.md §5): every call_model
		// input is workflow history forever, and the history service TERMINATES
		// executions that cross limit.historySize.error mid-work. At a clean
		// turn boundary (nothing holds activity futures) a run over the
		// accumulated budget continues in a FRESH execution with the same run
		// id — the journal chain stays continuous, the history resets.
		if continuation == 1 && historyBytes >= int64(state.budget().ContinueAsNewBytes) && len(background) == 0 {
			next := input
			next.Resume = &RunState{
				Messages:                    messages,
				NextTurn:                    turn,
				UsedTokens:                  usedTokens,
				UsedCostUSD:                 usedCostUSD,
				StartedAt:                   runStartedAt,
				PlanAnswers:                 planAnswers,
				Plans:                       plans,
				Delegations:                 delegations,
				SubtreeTokens:               subtree.tokens,
				SubtreeCostUSD:              subtree.costUSD,
				GateQueuedTotal:             gateQueuedTotal,
				ForcedFinaleReason:          forcedFinaleReason,
				DeferredReplies:             deferredReplies,
				CollabIncoming:              collabState.incoming,
				AnsweredAsks:                collabState.answered,
				Continues:                   continues,
				Frames:                      frames,
				EventSequence:               state.sequence,
				PreviousEventID:             state.previousEventID,
				Frame:                       state.frame,
				IssuedKnowledgeIDs:          sortedTrueKeys(issuedKnowledge),
				ActivatedMCPServers:         sortedTrueKeys(activatedMCP),
				ProcessedActivationKeys:     sortedTrueKeys(processedActivations),
				ActivationCount:             activationCount,
				DynamicActivationTokensUsed: dynamicTokensUsed,
			}
			return result, workflow.NewContinueAsNewError(ctx, AgentRun, next)
		}
		// Queued time at the memory gate does not spend the run's budget: the
		// wall clock ran, but the run was honest about its planned work.
		if input.TimeoutSeconds > 0 && workflow.Now(ctx).Sub(runStartedAt)-gateQueuedTotal >= time.Duration(input.TimeoutSeconds)*time.Second {
			forcedFinaleReason = policyStopTime
			if err := emit(activityCtx, state, "policy.limit", policyLimitData("time_exhausted", turn, input, usedTokens, usedCostUSD)); err != nil {
				return result, err
			}
			break
		}
		frame := fmt.Sprintf("%s/turn/%02d", input.RunID, turn)
		if state.frame != "" {
			state.parentFrame = state.frame
		}
		state.frame = frame
		frames = append(frames, frame)
		if err := emit(activityCtx, state, "turn.started", map[string]any{"turn": turn}); err != nil {
			return result, err
		}
		// Keep the memory-budget ledger entry alive: a run that stopped
		// renewing is considered dead and its budget expires (the gate's
		// TTL), so a crashed workflow cannot pin the host's capacity forever.
		if modelGate == 1 && gateMemoryMB > 0 {
			renewCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 15 * time.Second, ScheduleToCloseTimeout: 20 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
			_ = workflow.ExecuteActivity(renewCtx, ActivityModelGateBudget, ModelGateBudgetInput{Op: "renew", RunID: input.RunID, MemoryMB: gateMemoryMB, QuotaMB: input.MemoryBudgetMB, QuotaRuns: input.MaxConcurrentRuns, ScratchKey: gateScratchKey}).Get(ctx, nil)
		}
		// User notes (chat messages sent mid-run) are drained at turn boundaries:
		// the history stays append-only, so the prompt-cache prefix keeps its
		// byte-stability, and the addendum reaches the model at the earliest turn
		// that has not been built yet.
		if _, noteErr := appendUserNotes(activityCtx, state, turn, &messages, state.pendingUserNotes(ctx)); noteErr != nil {
			return result, noteErr
		}
		// Agent collaboration messages and replies ride the same boundary: a
		// message never interrupts the current work, it joins the conversation
		// at the earliest turn that has not been built yet (steering semantics,
		// docs/temporality-agent-collaboration-spec.md §4).
		if agentCollab == 1 {
			if err := appendAgentMessages(activityCtx, state, turn, &messages, collabState, pendingAgentMessages(ctx)); err != nil {
				return result, err
			}
			deferred := append(deferredReplies, pendingAgentReplies(ctx)...)
			deferredReplies = nil
			if err := appendAgentReplies(activityCtx, state, turn, &messages, deferred); err != nil {
				return result, err
			}
		}
		finalTurnReminder := llm.Message{Role: "system", Content: "This is the final turn with tools. Complete only the remaining essential checks; your next message must be the final answer to the request."}
		turnMessages := messages
		if turn == input.MaxTurns {
			// Budget awareness: without a reminder the model reliably spends the
			// last tool turn on more calls and the run ends with an empty handoff.
			turnMessages = append(slices.Clone(messages), finalTurnReminder)
		}
		// Conversation history invariant: `messages` is strictly append-only —
		// turns only append the assistant response and tool results, never
		// rewrite or drop earlier entries. Provider prompt caching (keyed by
		// PromptCacheKey) relies on the prefix being byte-stable across turns;
		// mutating history would silently invalidate the cache and reset billing.
		modelReq := ModelRequest{Model: input.Model, ProviderID: input.ProviderID, Messages: turnMessages, Tools: runTools, RunID: input.RunID, Turn: turn, Project: input.Project, PromptCacheKey: input.TaskID}
		requestSize := modelRequestBytes(modelReq)
		historyBytes += int64(requestSize)
		// Context compaction (docs/context-compaction.md) is the one deliberate
		// exception to the invariant above: when the request outgrows the
		// compaction budget, the elided middle of the conversation is replaced
		// with a state card BEFORE the call is scheduled — the alternative is
		// creeping into the payload guard and losing the run. The rebuild is
		// deterministic (the card comes back as a journaled activity result),
		// and the price is one prompt-cache re-write when the boundary moves.
		if compaction == 1 {
			if requestSize > state.budget().CompactionTriggerBytes {
				size := requestSize
				var compact CompactResult
				compactCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 10 * time.Minute, ScheduleToCloseTimeout: 12 * time.Minute, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 10 * time.Second, MaximumAttempts: 2}})
				cErr := workflow.ExecuteActivity(compactCtx, ActivityCompactContext, CompactRequest{Prompt: input.Prompt, Digest: compactionDigest(messages, state.budget().CompactionDigestHeadBytes, state.budget().CompactionDigestTailBytes)}).Get(ctx, &compact)
				card := strings.TrimSpace(compact.Card)
				if cErr == nil && card != "" {
					var kept, dropped int
					messages, kept, dropped = compactMessages(messages, card, state.budget().CompactionTailBytes, state.budget().CompactionKeepGroupsMin, state.budget().CompactionKeepGroupsMax)
					turnMessages = messages
					if turn == input.MaxTurns {
						turnMessages = append(slices.Clone(messages), finalTurnReminder)
					}
					modelReq.Messages = turnMessages
					after := modelRequestBytes(modelReq)
					if err := emit(activityCtx, state, "context.compacted", map[string]any{"turn": turn, "bytes_before": size, "bytes_after": after, "cache_rewritten_bytes": after, "card": card, "kept_messages": kept, "dropped_messages": dropped}); err != nil {
						return result, err
					}
				} else {
					if cErr == nil {
						cErr = errors.New("compaction returned an empty card")
					}
					// Compaction is an optimization: its failure must never stop the
					// run — the payload guard remains the honest backstop.
					if err := emit(activityCtx, state, "context.compaction_failed", map[string]any{"turn": turn, "bytes_before": size, "error": boundedFailureDetail(cErr)}); err != nil {
						return result, err
					}
				}
			}
		}
		if err := emit(activityCtx, state, "model.started", map[string]any{"turn": turn, "model": input.Model}); err != nil {
			return result, err
		}
		var completion llm.Completion
		// Model endpoints fail transiently (hangs, EOFs, empty bodies); retries
		// with backoff live inside the llm client, so one activity attempt must
		// cover the client's worst case: a streaming attempt bounded only by
		// chunk silence (StreamIdleTimeout) plus the blocking fallback (3 attempts
		// × request timeout + backoff ≈ 9m15s). Long generations are expected,
		// hence the configurable ceiling — see ModelCallActivityTimeout.
		// Non-retryable model errors (bad request, auth) fail fast on the first
		// client attempt.
		//
		// The one failure the in-client retries cannot absorb is a frozen host:
		// when the machine sleeps mid-stream, the worker and the Temporal server
		// freeze together, and on wake the StartToClose deadline has already
		// passed — the attempt dies having done no work. Model calls are pure
		// (no side effects, prompt prefix cached via PromptCacheKey), so Temporal
		// retries the whole activity: a fresh attempt after wake recovers the
		// run instead of killing it. ScheduleToClose bounds the total patience.
		// ScheduleToStartTimeout surfaces queue starvation honestly: without it a
		// call whose worker died (restart, deploy) sits silent for up to the whole
		// ScheduleToClose (65m) while the UI shows «ждём первый токен» — the
		// attempt fails after the timeout and the retry ladder takes over.
		// Gated by version: the extra timeout field is part of the activity
		// schedule command, so pre-gate histories must replay without it.
		// HeartbeatTimeout turns «kernel was rebuilt mid-call» from a 20-minute
		// freeze into a 90-second retry: a dead worker stops heartbeating, and
		// Temporal re-runs the call on the live worker. A live worker keeps
		// heartbeating through long streams, so a healthy slow call is safe.
		modelOpts := workflow.ActivityOptions{StartToCloseTimeout: ModelCallActivityTimeout, HeartbeatTimeout: 90 * time.Second, ScheduleToCloseTimeout: ModelCallActivityTimeout*3 + 5*time.Minute, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 30 * time.Second, MaximumAttempts: 3}}
		if modelSchedStart == 1 {
			modelOpts.ScheduleToStartTimeout = 5 * time.Minute
		}
		modelStarted := workflow.Now(ctx)
		if err := executeModelWithNudge(ctx, activityCtx, state, modelOpts, modelReq, turn, &completion); err != nil {
			failure := modelFailureData(err, workflow.Now(ctx).Sub(modelStarted), turn, input.Model)
			if eventErr := emit(activityCtx, state, "model.failed", failure); eventErr != nil {
				return result, eventErr
			}
			runFailure := maps.Clone(failure)
			runFailure["error_type"] = "model_call_failed"
			if eventErr := emit(activityCtx, state, "run.failed", runFailure); eventErr != nil {
				return result, eventErr
			}
			result.Status = "failed"
			return result, err
		}
		completedData := map[string]any{"turn": turn, "model": input.Model, "tool_call_count": len(completion.ToolCalls), "finish_reason": completion.Finish, "total_tokens": completion.Usage.TotalTokens}
		maps.Copy(completedData, modelObservability(completion))
		if err := emit(activityCtx, state, "model.completed", completedData); err != nil {
			return result, err
		}
		// Emit the response text so the frontend can show tokens as they arrive.
		// Truncate to 4KB to keep events manageable.
		if completion.Content != "" {
			truncated := completion.Content
			if len(truncated) > 4096 {
				truncated = truncated[:4096]
			}
			if err := emit(activityCtx, state, "model.text_delta", map[string]any{"turn": turn, "text": truncated}); err != nil {
				return result, err
			}
		}
		// Emit reasoning content if the model provided it.
		if completion.Reasoning != "" {
			truncated := completion.Reasoning
			if len(truncated) > 4096 {
				truncated = truncated[:4096]
			}
			if err := emit(activityCtx, state, "model.reasoning", map[string]any{"turn": turn, "text": truncated}); err != nil {
				return result, err
			}
		}
		if len(completion.ToolCalls) == 0 {
			// A note that arrived while this answer was being generated reopens the
			// task: the answer is recorded in history, the addendum is delivered
			// after it, and one more turn is spent on the request. History order
			// matters — the draft was produced WITHOUT seeing the note, so it must
			// land before the note, not after. At the turn-budget edge the loop
			// simply falls through to the deterministic finale.
			if notes := state.pendingUserNotes(ctx); len(notes) > 0 {
				usedTokens += completion.Usage.TotalTokens
				usedCostUSD += modelCallCostUSD(input, completion.Usage)
				messages = append(messages, llm.Message{Role: "assistant", Content: completion.Content})
				if _, noteErr := appendUserNotes(activityCtx, state, turn, &messages, notes); noteErr != nil {
					return result, noteErr
				}
				if err := emit(activityCtx, state, "turn.completed", map[string]any{"turn": turn, "reopened_by_note": true}); err != nil {
					return result, err
				}
				continue
			}
			// Background operations (docs/agent-async-operations.md): the model
			// is done, but detached commands still run — the run must NOT
			// complete while they do. Wait for the first resolution (or a
			// note), deliver the batched outcome report, and give the model
			// another turn to act on it. The loop exits naturally once every
			// operation has resolved and the model produces a final answer.
			if len(background) > 0 {
				usedTokens += completion.Usage.TotalTokens
				usedCostUSD += modelCallCostUSD(input, completion.Usage)
				messages = append(messages, llm.Message{Role: "assistant", Content: completion.Content})
				_, backgroundActivations, waitErr := awaitBackgroundOps(ctx, activityCtx, state, &messages, background)
				if waitErr != nil {
					return result, waitErr
				}
				if err := activateRuntimeCandidates(backgroundActivations, turn); err != nil {
					return result, err
				}
				if err := emit(activityCtx, state, "turn.completed", map[string]any{"turn": turn, "reopened_by_background": true}); err != nil {
					return result, err
				}
				continue
			}
			// Background delegations (docs/agent-delegation.md): the model is
			// done, but delegated children still run in the background — the run
			// must NOT complete while they do (v1: the parent waits at its own
			// finish line). Same reopen contract as background commands: wait
			// for the first resolution (or a note), deliver the batched report,
			// and give the model another turn to act on the answers. The loop
			// exits naturally once every child has resolved and the model
			// produces a final answer.
			if len(backgroundDelegations) > 0 {
				usedTokens += completion.Usage.TotalTokens
				usedCostUSD += modelCallCostUSD(input, completion.Usage)
				messages = append(messages, llm.Message{Role: "assistant", Content: completion.Content})
				_, delegationActivations, waitErr := awaitBackgroundDelegations(ctx, activityCtx, state, &messages, &backgroundDelegations, &subtree, input.Project)
				if waitErr != nil {
					return result, waitErr
				}
				if err := activateRuntimeCandidates(delegationActivations, turn); err != nil {
					return result, err
				}
				if err := emit(activityCtx, state, "turn.completed", map[string]any{"turn": turn, "reopened_by_background_delegation": true}); err != nil {
					return result, err
				}
				continue
			}
			// A reasoning model can end the turn with reasoning only and an empty
			// content (xiaomi mimo does). Completing here would publish an empty
			// answer after a full run's worth of work. Nudge the conversation
			// instead: the model gets a system reminder that its reply was empty
			// and must produce the final text; the turn loop continues, and the
			// turn budget/forced finale still bound the recovery.
			if strings.TrimSpace(completion.Content) == "" {
				usedTokens += completion.Usage.TotalTokens
				usedCostUSD += modelCallCostUSD(input, completion.Usage)
				messages = append(messages,
					llm.Message{Role: "assistant", Content: ""},
					llm.Message{Role: "system", Content: "Your previous reply contained no answer text (reasoning only). Produce the final answer to the user now as plain text — do not end the reply without it."})
				if err := emit(activityCtx, state, "turn.completed", map[string]any{"turn": turn, "empty_answer_retry": true}); err != nil {
					return result, err
				}
				continue
			}
			result.Answer = completion.Content
			result.Status = "completed"
			result.TotalTokens = usedTokens + completion.Usage.TotalTokens + subtree.tokens
			result.CostUSD = usedCostUSD + modelCallCostUSD(input, completion.Usage) + subtree.costUSD
			if err := emit(activityCtx, state, "turn.completed", map[string]any{"turn": turn}); err != nil {
				return result, err
			}
			if err := emit(activityCtx, state, "run.completed", runCompletedTotals(turn, result.TotalTokens, result.CostUSD)); err != nil {
				return result, err
			}
			// The run is done: its sandbox memory requirement leaves the host
			// ledger (the TTL expiry is the safety net, not the primary path).
			if modelGate == 1 && gateMemoryMB > 0 {
				_ = workflow.ExecuteActivity(renewCtx0(activityCtx), ActivityModelGateBudget, ModelGateBudgetInput{Op: "release", RunID: input.RunID, MemoryMB: gateMemoryMB, QuotaMB: input.MemoryBudgetMB, QuotaRuns: input.MaxConcurrentRuns, ScratchKey: gateScratchKey}).Get(ctx, nil)
			}
			if err := emitAgentSummary(activityCtx, state, result.Answer, frames, turn); err != nil {
				return result, err
			}
			publishAnswerPresentations(ctx, activityCtx, &input, result.Answer)
			startKnowledgeExtraction(ctx, activityCtx, state, input)
			return result, nil
		}
		// Policy budgets are checked after a model call that still wants tools: a
		// completion that already carries the final answer completes normally.
		usedTokens += completion.Usage.TotalTokens
		usedCostUSD += modelCallCostUSD(input, completion.Usage)
		if reason := policyStopReason(input, usedTokens, usedCostUSD); reason != "" {
			forcedFinaleReason = reason
			if err := emit(activityCtx, state, "policy.limit", policyLimitData(strings.TrimPrefix(reason, "policy."), turn, input, usedTokens, usedCostUSD)); err != nil {
				return result, err
			}
			break
		}
		// Malformed tool calls (empty function name — seen once from a real
		// provider, harness_bug case; arguments that never parsed as JSON —
		// the Xiaomi 400 run death) MUST NOT enter the history: the next
		// model call replays them and the provider rejects the whole request
		// with a 400. Filtered here, before both execution and the history
		// append; each dropped call answers the model with an actionable tool
		// message so it can re-issue the call correctly.
		validCalls := make([]llm.ToolCall, 0, len(completion.ToolCalls))
		for _, call := range completion.ToolCalls {
			if strings.TrimSpace(call.Name) == "" {
				if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": fmt.Sprintf("%s/%s", frame, call.ID), "tool_call_id": call.ID, "tool": "", "error_type": "empty_tool_name", "effect": "none", "detail": "model emitted a tool call without a function name; it was dropped"}); err != nil {
					return result, err
				}
				messages = append(messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: "Tool call was rejected: it had no function name. Re-issue it with the correct tool."})
				continue
			}
			if call.ArgsError != "" {
				// The arguments never parsed as a JSON object (malformed JSON,
				// array, scalar): replaying the raw string in the assistant
				// message 400s the WHOLE next request at the provider (Xiaomi:
				// «Invalid request parameters»). Substitute a valid JSON object
				// placeholder — an empty string is rejected too — so the history
				// stays provider-safe, answer the call with the tool's own
				// missing-argument error, and let the model re-issue it correctly.
				if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": fmt.Sprintf("%s/%s", frame, call.ID), "tool_call_id": call.ID, "tool": call.Name, "error_type": "malformed_arguments", "effect": "none", "detail": call.ArgsError}); err != nil {
					return result, err
				}
				call.Args = map[string]any{"_malformed_arguments": true}
				call.ArgsRaw = "{}"
				messages = append(messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: "Tool call arguments were malformed JSON; the call was not executed. Re-issue it with valid JSON arguments."})
			}
			validCalls = append(validCalls, call)
		}
		completion.ToolCalls = validCalls
		// Cap на веер вызовов одного ответа: первые maxToolCallsPerResponse
		// остаются в истории и исполняются, остаток уходит и из цикла, и из
		// истории, которую видит модель (следующий запрос не должен ни
		// перечитывать тысячи хвостов, nor 400-ть на неотвеченных id). Один
		// агрегированный tool.failed документирует обрезку; честное число
		// вызовов уже в журнале — в model.completed этого хода. Обрезка
		// детерминирована (первые N в порядке следования) — replay безопасен.
		toolCallsRequested := len(completion.ToolCalls)
		if dropped := capResponseToolCalls(&completion.ToolCalls, maxToolCallsPerResponse); dropped > 0 {
			if err := emit(activityCtx, state, "tool.failed", map[string]any{
				"operation_id": frame + "/tool_call_cap",
				"tool":         "",
				"error_type":   "tool_call_cap",
				"effect":       "none",
				"detail": fmt.Sprintf("the response carried %d tool calls; only the first %d are kept, the rest are dropped — re-issue what is still needed in the next turns (finish_reason=%s)",
					toolCallsRequested, maxToolCallsPerResponse, completion.Finish),
			}); err != nil {
				return result, err
			}
		}
		messages = append(messages, llm.Message{Role: "assistant", Content: completion.Content, ToolCalls: completion.ToolCalls})
		// Degenerate model responses emit the same call many times in one
		// completion; live runs showed 10+ identical failing verifications per
		// turn. Identical calls within one response are executed exactly once —
		// side effects must not multiply — and duplicates answer with the
		// original execution result, linked by operation id.
		type executedCall struct {
			operationID string
			result      ToolResult
			pending     *pendingDelegation
		}
		executed := map[string]executedCall{}
		// Parallel delegation (docs/agent-delegation.md): delegate calls of one
		// response start their child runs immediately and are awaited later —
		// at a width-limit slot or, at the latest, before the turn closes. FIFO
		// awaiting keeps the event order deterministic for replay.
		var inflight []*pendingDelegation
		var turnActivations []runtimeActivation
		awaitDelegation := func(p *pendingDelegation) error {
			var child RunResult
			// Mid-delegation steering (docs/agent-delegation.md §steering):
			// same as the plan loop — a chat addendum during the wait is
			// signalled straight into the running children's note mailboxes.
			// Gated by version: pre-gate histories replay the plain blocking
			// wait, which is what their events were recorded against.
			var childErr error
			if noteSteering == 1 {
				childDone := false
				noteChannel := workflow.GetSignalChannel(ctx, UserNoteSignal)
				selector := workflow.NewSelector(ctx)
				selector.AddFuture(p.future, func(f workflow.Future) {
					childDone = true
					childErr = f.Get(ctx, &child)
				})
				selector.AddReceive(noteChannel, func(c workflow.ReceiveChannel, _ bool) {
					if notes := state.pendingUserNotes(ctx); len(notes) > 0 {
						// p is still in inflight here (the width gate awaits it before
						// removing it), so inflight alone covers every running child.
						running := make([]string, 0, len(inflight))
						for _, d := range inflight {
							running = append(running, d.childRunID)
						}
						// Best-effort journaling: the child is alive, a lead-side
						// journaling failure must not turn into childErr.
						_ = forwardUserNotesToChildren(ctx, activityCtx, state, turn, notes, running)
						appendForwardedNotes(&messages, notes)
					}
				})
				for !childDone {
					selector.Select(ctx)
				}
			} else {
				childErr = p.future.Get(ctx, &child)
			}
			if childErr == nil {
				subtree.tokens += child.TotalTokens
				subtree.costUSD += child.CostUSD
			}
			content := ""
			if childErr != nil {
				if ctx.Err() != nil {
					return childErr
				}
				// The child is terminal now, so its whole event stream is already in
				// the journal. Classifying it turns a generic "may have side effects"
				// into a precise statement (docs/failure-reconciliation.md).
				summaryCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 40 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 10 * time.Second, MaximumAttempts: 3}})
				var summary ChildRunSummary
				summaryErr := workflow.ExecuteActivity(summaryCtx, ActivitySummarizeChildRun, ChildRunSummaryRequest{Project: input.Project, RunID: p.childRunID}).Get(ctx, &summary)
				if summaryErr != nil && ctx.Err() != nil {
					return summaryErr
				}
				effect := "uncertain"
				content = "Delegated run " + p.childRunID + " failed; its effects may be uncertain. Verify the current state before retrying or continue the work yourself."
				if summaryErr != nil {
					content = "Delegated run " + p.childRunID + " failed; its effects may be uncertain (child operations could not be summarized: " + boundedFailureDetail(summaryErr) + "). Verify the current state before retrying or continue the work yourself."
				} else {
					switch {
					case summary.Unresolved > 0:
						effect = "uncertain"
						content = "Delegated run " + p.childRunID + " failed with " + strconv.Itoa(summary.Unresolved) + " of its " + strconv.Itoa(summary.Total) + " tool operation(s) unresolved. Inspect run " + p.childRunID + " before retrying or continue the work yourself."
					case summary.Total > 0:
						effect = "occurred"
						content = "Delegated run " + p.childRunID + " failed after " + strconv.Itoa(summary.Total) + " fully recorded tool operation(s); every child effect is settled in the journal, nothing external is pending. Child run trajectory: " + p.childRunID + "."
					default:
						effect = "none"
						content = "Delegated run " + p.childRunID + " failed before performing any tool operations; no effects. It is safe to retry the delegation or do the work yourself."
					}
				}
				delegationFailed := map[string]any{"operation_id": p.operationID, "child_run_id": p.childRunID, "agent_id": p.agentID, "error_type": "delegated_run_failed", "error": boundedFailureDetail(childErr)}
				toolFailedData := map[string]any{"operation_id": p.operationID, "arguments_hash": p.argumentsHash, "tool": "delegate", "error_type": "delegated_run_failed", "effect": effect, "child_run_id": p.childRunID}
				if summaryErr == nil {
					delegationFailed["child_ops_total"] = summary.Total
					delegationFailed["child_ops_unresolved"] = summary.Unresolved
					toolFailedData["child_ops_total"] = summary.Total
					toolFailedData["child_ops_unresolved"] = summary.Unresolved
				}
				if err := emit(activityCtx, state, "delegation.failed", delegationFailed); err != nil {
					return err
				}
				if err := emit(activityCtx, state, "tool.failed", toolFailedData); err != nil {
					return err
				}
				turnActivations = append(turnActivations, runtimeActivation{Trigger: "tool.failed", Tool: "delegate", ErrorClass: "delegated_run_failed", ToolResult: boundedFailureDetail(childErr), SourceID: p.operationID})
			} else {
				if err := emit(activityCtx, state, "delegation.completed", map[string]any{"operation_id": p.operationID, "child_run_id": p.childRunID, "agent_id": p.agentID, "child_status": child.Status, "turns": child.Turns}); err != nil {
					return err
				}
				answer, _ := BoundedNarrative(child.Answer)
				content = "Delegated agent \"" + p.agentID + "\" (run " + p.childRunID + ") finished with status " + child.Status + " after " + strconv.Itoa(child.Turns) + " turns. Final answer:\n\n" + answer + initiatorNote(input)
				if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": p.operationID, "arguments_hash": p.argumentsHash, "tool": "delegate", "output": compactJSON(content, 1000), "child_run_id": p.childRunID}); err != nil {
					return err
				}
			}
			messages = append(messages, llm.Message{Role: "tool", ToolCallID: p.callID, Content: content})
			for _, duplicate := range p.duplicates {
				if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": duplicate.operationID, "arguments_hash": p.argumentsHash, "tool": "delegate", "duplicate_of": p.operationID}); err != nil {
					return err
				}
				messages = append(messages, llm.Message{Role: "tool", ToolCallID: duplicate.callID, Content: content})
			}
			return nil
		}
		// launchDelegation resolves and starts one delegated child run without
		// blocking on it. Failures that happen before the child starts are
		// reported inline (returned as content, deferred=false); a started child
		// is parked in inflight and deferred=true tells the caller to skip the
		// per-call tail — the tool message lands when the child is awaited.
		// startTool is the caller's idempotent tool.started emitter.
		launchDelegation := func(call llm.ToolCall, callKey, operationID, argumentsHash string, startTool func() error) (string, bool, error) {
			if err := startTool(); err != nil {
				return "", false, err
			}
			delegateAgentID, _ := call.Args["agent_id"].(string)
			delegatePrompt, _ := call.Args["prompt"].(string)
			delegateMaxTurns := 0
			if v, ok := call.Args["max_turns"].(float64); ok {
				delegateMaxTurns = int(v)
			}
			// Background delegation (docs/agent-delegation.md): the launch receipt
			// answers the call immediately, the parent keeps working and the
			// child's answer arrives as the batched background report. Replay-safe
			// without a version gate: old histories never contain the argument,
			// so the branches below are never taken on replay.
			backgroundRequested, _ := call.Args["background"].(bool)
			if strings.TrimSpace(delegateAgentID) == "" || strings.TrimSpace(delegatePrompt) == "" {
				if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": "delegate", "error_type": "malformed_arguments", "effect": "none", "detail": "agent_id and prompt are required"}); err != nil {
					return "", false, err
				}
				return "Delegate call rejected before execution, no effect: agent_id and prompt are required. Re-issue the call with both arguments.", false, nil
			}
			if input.DelegationDepth >= MaxDelegationDepth {
				if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": "delegate", "error_type": "delegation_depth_exceeded", "effect": "none", "depth": input.DelegationDepth}); err != nil {
					return "", false, err
				}
				return "Delegation depth limit reached; delegating further is not allowed. Perform the remaining work yourself with your own tools.", false, nil
			}
			delegations++
			childRunID := fmt.Sprintf("%s/delegate/%02d", input.RunID, delegations)
			resolveCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 40 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 10 * time.Second, MaximumAttempts: 3}})
			var childInput RunInput
			resolveErr := workflow.ExecuteActivity(resolveCtx, ActivityResolveAgent, ResolveAgentRequest{Project: input.Project, AgentID: delegateAgentID, RunID: childRunID, TaskID: input.TaskID, Prompt: delegatePrompt, ActorID: input.ActorID, MaxTurns: delegateMaxTurns, DelegationDepth: input.DelegationDepth + 1, Filesystem: input.Filesystem, PolicyVersion: input.PolicyVersion, ExternalExecution: input.ExternalExecution}).Get(ctx, &childInput)
			if resolveErr != nil {
				if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": "delegate", "error_type": "agent_resolution_failed", "effect": "none", "detail": boundedFailureDetail(resolveErr)}); err != nil {
					return "", false, err
				}
				return "Delegation rejected before execution, no effect: agent \"" + delegateAgentID + "\" could not be resolved (" + boundedFailureDetail(resolveErr) + "). List valid ids with the agents tool and re-issue with the exact agent_id, or do the work yourself.", false, nil
			}
			// Width gate: wait for a free slot BEFORE initiating the next child so at
			// most MaxDelegationWidth children of this turn are actually in flight.
			// The awaited child's completion events land first — a slot visibly opens
			// before the next delegation starts.
			if len(inflight) >= MaxDelegationWidth {
				if err := awaitDelegation(inflight[0]); err != nil {
					return "", false, err
				}
				inflight = inflight[1:]
			}
			// Background width gate: the same FIFO discipline for background
			// children — settle the oldest until a slot frees before starting
			// another, so the registry stays bounded and the event order stays
			// deterministic for replay. A note wake settles nothing; the loop
			// blocks again until a child actually resolves.
			for backgroundRequested && len(backgroundDelegations) >= MaxBackgroundDelegations {
				if _, _, err := awaitBackgroundDelegations(ctx, activityCtx, state, &messages, &backgroundDelegations, &subtree, input.Project); err != nil {
					return "", false, err
				}
			}
			if err := emit(activityCtx, state, "delegation.started", map[string]any{"operation_id": operationID, "child_run_id": childRunID, "agent_id": delegateAgentID, "ordinal": delegations, "depth": input.DelegationDepth + 1, "prompt": truncate(delegatePrompt, 2000), "max_turns": delegateMaxTurns, "background": backgroundRequested}); err != nil {
				return "", false, err
			}
			childInput.ParentRunID = input.RunID
			childInput.MatrixHumanThread = input.MatrixHumanThread
			childInput.ParentFrameID = state.frame
			childInput.ParentEventID = state.previousEventID
			childInput.TeamRootRunID = input.TeamRootRunID
			childCtx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{WorkflowID: WorkflowID(input.SourceID, input.Project, childRunID)})
			childFuture := workflow.ExecuteChildWorkflow(childCtx, "AgentRun", childInput)
			// Awaiting the child execution separately splits failures into
			// two honest classes: if the execution could not even be started,
			// nothing ran and the effect is provably "none"; only a child
			// that started and then failed can leave effects uncertain.
			var childExec workflow.Execution
			if startErr := childFuture.GetChildWorkflowExecution().Get(ctx, &childExec); startErr != nil {
				if ctx.Err() != nil {
					return "", false, startErr
				}
				if err := emit(activityCtx, state, "delegation.failed", map[string]any{"operation_id": operationID, "child_run_id": childRunID, "agent_id": delegateAgentID, "error_type": "delegated_run_start_failed", "error": boundedFailureDetail(startErr)}); err != nil {
					return "", false, err
				}
				if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": "delegate", "error_type": "delegated_run_start_failed", "effect": "none", "child_run_id": childRunID}); err != nil {
					return "", false, err
				}
				return "Delegated run " + childRunID + " was rejected before execution, no effect (" + boundedFailureDetail(startErr) + "). The child agent never started, so nothing it could do has happened; it is safe to retry the delegation or do the work yourself.", false, nil
			}
			if backgroundRequested {
				// v1 background delegation: answer the call NOW with the launch
				// receipt and park the child in the background registry — the
				// parent's turn closes freely and the child's answer arrives as
				// the batched background report. No executed-pending entry:
				// identical sibling calls answer from the receipt via the
				// ordinary duplicate path, instead of parking a second tool
				// message that would never land.
				backgroundDelegations = append(backgroundDelegations, &pendingDelegation{callID: call.ID, operationID: operationID, argumentsHash: argumentsHash, childRunID: childRunID, agentID: delegateAgentID, future: childFuture})
				content := "Delegated run " + childRunID + " to \"" + delegateAgentID + "\" started in the background. Do not wait idle: continue with other work, and the child's final answer arrives automatically as a follow-up message; this run still waits for the child before it completes. Check progress with trace_read or run_status." + initiatorNote(input)
				if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": "delegate", "background": true, "child_run_id": childRunID, "output": compactJSON(content, 1000)}); err != nil {
					return "", false, err
				}
				return content, false, nil
			}
			pending := &pendingDelegation{callID: call.ID, operationID: operationID, argumentsHash: argumentsHash, childRunID: childRunID, agentID: delegateAgentID, future: childFuture}
			inflight = append(inflight, pending)
			executed[callKey] = executedCall{operationID: operationID, pending: pending}
			return "", true, nil
		}
		// Vision blocks (view_image / fetch_image) produced by this turn's tool
		// calls. OpenAI-compatible APIs accept image parts only in user messages,
		// never in tool results, so after every tool reply of the turn has landed
		// they are re-injected as one follow-up user message (append-only history:
		// prompt-cache compatible, dedup replays already carry the blocks).
		var turnImages []llm.ImageBlock
		// argumentsPreview journals a tool call's arguments: plans get the
		// structural preview (whole DAG, clipped prompts) — the trace renders
		// them per task; bulk memory gets the propositions list (the trace
		// renders one line per fact); everything else keeps the bounded generic
		// compact.
		argumentsPreview := func(name string, args map[string]any) string {
			if name == "plan" {
				return planArgsPreview(args)
			}
			if name == "remember_many" {
				return rememberManyArgsPreview(args)
			}
			return compactJSON(args, 500)
		}
		for _, call := range completion.ToolCalls {
			operationID := fmt.Sprintf("%s/%s", frame, call.ID)
			argumentsHash := operationArgumentsHash(call.Args)
			if call.ArgsError != "" {
				// The arguments never parsed, so the call is rejected before any
				// effect could land (effect=none); neighboring calls of this
				// response survive instead of failing the whole completion.
				argumentsHash = rawArgumentsHash(call.ArgsRaw)
				if err := emit(activityCtx, state, "tool.started", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "tool_call_id": call.ID, "arguments": argumentsPreview(call.Name, call.Args)}); err != nil {
					return result, err
				}
				if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "error_type": "malformed_arguments", "effect": "none", "detail": call.ArgsError}); err != nil {
					return result, err
				}
				messages = append(messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: "Tool call arguments were malformed JSON; the call was not executed. Re-issue it with valid JSON arguments."})
				continue
			}
			callKey := dedupSignature(call.Name, call.Args) // legacy key format: call.Name + "\x00" + argumentsHash
			if original, duplicate := executed[callKey]; duplicate {
				if err := emit(activityCtx, state, "tool.started", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "tool_call_id": call.ID, "arguments": argumentsPreview(call.Name, call.Args), "duplicate_of": original.operationID}); err != nil {
					return result, err
				}
				if original.pending != nil {
					// The identical delegate call already launched its child run in
					// this response: the duplicate shares that child's result when it
					// lands instead of multiplying the delegation.
					original.pending.duplicates = append(original.pending.duplicates, pendingDuplicate{callID: call.ID, operationID: operationID})
					continue
				}
				if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "duplicate_of": original.operationID}); err != nil {
					return result, err
				}
				messages = append(messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: boundedToolOutput(original.result.Content, state.budget().ToolOutputMaxBytes, state.budget().ToolOutputTailBytes)})
				continue
			}
			// Must outlive the sandbox command ceiling (10 min) — see
			// ToolActivityTimeout. MaximumAttempts stays 1: tools carry side
			// effects, a retry could duplicate them.
			toolCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: ToolActivityTimeout, ScheduleToCloseTimeout: ToolActivityTimeout + time.Minute, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
			isMCP := strings.HasPrefix(call.Name, "mcp__")
			recentlyApproved := false // set true after request_approval succeeds
			approvalRequired := call.Name == "request_approval" || contains(input.ApprovalTools, call.Name) ||
				(input.RequireToolApproval && !policySafeTool(call.Name))
			autoApproved := sandboxAutoApprovedTools[call.Name] && contains(input.AutoApproveTools, call.Name)
			toolStarted := false
			// deferred marks a delegate call whose child run is in flight: its
			// tool message and executed entry are handled at await time.
			deferred := false
			// runCancelled stops the whole run after this turn — set by the
			// cancel timeout policy of ask_human (§33).
			runCancelled := false
			startTool := func() error {
				if toolStarted {
					return nil
				}
				toolStarted = true
				return emit(activityCtx, state, "tool.started", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "tool_call_id": call.ID, "arguments": argumentsPreview(call.Name, call.Args)})
			}
			startMCP := func() error {
				if !isMCP {
					return nil
				}
				return emit(activityCtx, state, "mcp.call.started", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "server": mcpServerForTool(call.Name, input.MCPServer), "approval_required": approvalRequired})
			}
			var toolResult ToolResult
			toolFailed := false
			activationErrorClass := ""
			activationDiagnostic := ""
			toolBlocked := false
			if call.Name == "browser" && browserHelpRequested(call.Args) {
				// Browser handoff (docs/interactive-HITL.md §9): the agent is stuck
				// on a captcha or login wall and asks the human to work in ITS tab.
				// The run pauses on the same approval channel as ask_human, but the
				// human answers by actually operating the page — the Temporality UI
				// shows a live view and forwards clicks/typing into this very tab.
				// On resume the agent continues in the same tab: cookies and session
				// the human established are still there.
				question, _ := call.Args["question"].(string)
				if strings.TrimSpace(question) == "" {
					return result, temporal.NewNonRetryableApplicationError("request_help requires a question: what the human should do in the browser", "InvalidToolArguments", nil)
				}
				timeoutSeconds := 1800
				if requested, ok := numericArg(call.Args["timeout_sec"]); ok && requested > 0 {
					timeoutSeconds = int(requested)
				}
				if timeoutSeconds > 86400 {
					timeoutSeconds = 86400
				}
				description, _ := approvalOperation(operationID, call.Name, call.Args, false)
				operation := description["operation"].(map[string]any)
				argumentsHash = operation["arguments_hash"].(string)
				if err := startTool(); err != nil {
					return result, err
				}
				// Capture the current page BEFORE pausing: the human card shows what
				// the agent is stuck on (screenshot original + URL) instead of asking
				// them to imagine it. Best-effort — a failed capture degrades the
				// card to URL-only, never blocks the ask.
				var pageURL string
				var imageRefs []TraceImageRef
				{
					captureCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 60 * time.Second, ScheduleToCloseTimeout: 90 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 2}})
					var stateResult ToolResult
					if err := workflow.ExecuteActivity(captureCtx, ActivityRunTool, ToolRequest{RunID: input.RunID, OperationID: operationID, Name: "browser", Project: input.Project, WorkspacePath: input.WorkspacePath, WorkingFolder: input.WorkingFolder, Arguments: map[string]any{"action": "screenshot"}, Sandbox: input.Sandbox, VisionDescribe: false}).Get(ctx, &stateResult); err == nil {
						pageURL = firstLineAfter(stateResult.Content, "url:")
						imageRefs = stateResult.TraceImages
					}
				}
				// Open the handoff window in the kernel process that owns the tab:
				// input forwarding is refused until this lands, and the window is
				// what keeps the tab alive past its idle TTL while the human works.
				ttl := time.Duration(timeoutSeconds) * time.Second
				{
					helpCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 45 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 3}})
					var beginResult ToolResult
					if err := workflow.ExecuteActivity(helpCtx, ActivityRunTool, ToolRequest{RunID: input.RunID, OperationID: operationID, Name: "browser", Project: input.Project, Arguments: map[string]any{"action": "help_begin", "ttl_seconds": float64(timeoutSeconds)}}).Get(ctx, &beginResult); err != nil {
						// The tab may be gone (kernel restart, idle sweep): the handoff
						// cannot work, but the question still reaches the human — they
						// can answer in text, and the failure is named to the model.
						_ = emit(activityCtx, state, "browser.help.unavailable", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "reason": boundedFailureDetail(err)})
					}
				}
				// The pause itself: same rails as ask_human — event, delivery,
				// wait on the approval signal, answer closes the row.
				if err := emit(activityCtx, state, "human.requested", browserHelpEventData(operationID, argumentsHash, input.ActorID, question, pageURL, imageRefs, timeoutSeconds)); err != nil {
					return result, err
				}
				notifyCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 45 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 10 * time.Second, MaximumAttempts: 2}})
				notifyReq := NotifyChannelRequest{Project: input.Project, RunID: input.RunID, OperationID: operationID, Recipient: input.ActorID, ActorID: input.ActorID, AgentID: input.AgentID, Question: question, Context: pageURL, TimeoutSeconds: timeoutSeconds, TimeoutPolicy: "fallback"}
				var delivery NotificationDelivery
				if err := workflow.ExecuteActivity(notifyCtx, ActivityNotifyChannel, notifyReq).Get(ctx, &delivery); err != nil {
					_ = emit(activityCtx, state, "notification.failed", map[string]any{"operation_id": operationID, "recipient": input.ActorID, "error": boundedFailureDetail(err)})
				}
				approved, answer, timedOut, waitErr := awaitApproval(ctx, operationID, ttl)
				// Whatever happened, the handoff window closes with the wait: the
				// human is done (or never came) — forwarding input into a live tab
				// must not outlive the question that authorized it.
				{
					helpCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 45 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 3}})
					var endResult ToolResult
					_ = workflow.ExecuteActivity(helpCtx, ActivityRunTool, ToolRequest{RunID: input.RunID, OperationID: operationID, Name: "browser", Project: input.Project, Arguments: map[string]any{"action": "help_end"}}).Get(ctx, &endResult)
				}
				if waitErr != nil {
					if temporal.IsCanceledError(waitErr) {
						cancelCtx, cancelCtxCancel := workflow.NewDisconnectedContext(ctx)
						defer cancelCtxCancel()
						cancelCtx = workflow.WithActivityOptions(cancelCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 5}})
						_ = workflow.ExecuteActivity(cancelCtx, ActivityCloseHumanRequest, CloseHumanRequestInput{OperationID: operationID, Status: "cancelled", ActorID: "system:run-cancelled"}).Get(cancelCtx, nil)
						_ = emit(cancelCtx, state, "human.cancelled", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "actor": "system:run-cancelled", "reason": "run cancelled while waiting for browser help"})
					}
					return result, waitErr
				}
				closeCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 15 * time.Second, ScheduleToCloseTimeout: 20 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumAttempts: 2}})
				switch {
				case timedOut:
					_ = workflow.ExecuteActivity(closeCtx, ActivityCloseHumanRequest, CloseHumanRequestInput{OperationID: operationID, Status: "expired"}).Get(ctx, nil)
					if err := emit(activityCtx, state, "human.timed_out", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "timeout_seconds": timeoutSeconds, "timeout_policy": "fallback"}); err != nil {
						return result, err
					}
					toolResult.Content = "No human help arrived within the timeout. Try a different approach on the page, or report what blocked you."
				case approved:
					answerText := formAnswerText(answer)
					_ = workflow.ExecuteActivity(closeCtx, ActivityCloseHumanRequest, CloseHumanRequestInput{OperationID: operationID, Status: "answered", Response: answerText, ActorID: answer.ActorID}).Get(ctx, nil)
					if err := emit(activityCtx, state, "human.answered", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "actor": answer.ActorID, "response": answerText}); err != nil {
						return result, err
					}
					// Re-read the page after the human worked in it: the agent gets
					// the CURRENT URL and title, not the pre-handoff snapshot —
					// they may have navigated through a whole login flow.
					var afterURL string
					{
						captureCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 60 * time.Second, ScheduleToCloseTimeout: 90 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 2}})
						var stateResult ToolResult
						if err := workflow.ExecuteActivity(captureCtx, ActivityRunTool, ToolRequest{RunID: input.RunID, OperationID: operationID, Name: "browser", Project: input.Project, WorkspacePath: input.WorkspacePath, WorkingFolder: input.WorkingFolder, Arguments: map[string]any{"action": "screenshot"}, Sandbox: input.Sandbox, VisionDescribe: false}).Get(ctx, &stateResult); err == nil {
							afterURL = firstLineAfter(stateResult.Content, "url:")
						}
					}
					toolResult.Content = fmt.Sprintf("The human finished working in the browser (their note: %s). The tab is still open and their session (cookies) is preserved. Current page: %s. Continue from here — check the page state (content/screenshot) before acting.", answerText, afterURL)
				default:
					_ = workflow.ExecuteActivity(closeCtx, ActivityCloseHumanRequest, CloseHumanRequestInput{OperationID: operationID, Status: "cancelled", ActorID: answer.ActorID}).Get(ctx, nil)
					if err := emit(activityCtx, state, "human.cancelled", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "actor": answer.ActorID, "reason": approvalText(answer.Reason)}); err != nil {
						return result, err
					}
					toolResult.Content = "The human cancelled the browser help request" + approvalSuffix(answer.Reason)
					toolBlocked = true
				}
				executed[callKey] = executedCall{operationID: operationID, result: toolResult}
			} else if call.Name == "ask_human" {
				// Escalation to a human (docs/triggers-and-escalations.md §5-13,
				// docs/org-structure.md §25-33): a self-contained question with
				// optional structured options or a form schema (docs/interactive-HITL.md
				// §7). The run pauses on the approval signal channel; the answer rides
				// the same Approval payload — Response (option/free text) or the
				// canonical JSON of the validated form values.
				question, _ := call.Args["question"].(string)
				humanContext, _ := call.Args["context"].(string)
				options := stringList(call.Args["options"])
				recipient, _ := call.Args["recipient"].(string)
				formSchema := boundedFormSchema(call.Args["schema"])
				timeoutSeconds := input.ApprovalTimeoutSeconds
				explicitTTL := false
				if requested, ok := numericArg(call.Args["timeout_sec"]); ok && requested > 0 {
					timeoutSeconds = int(requested)
					explicitTTL = true
				}
				if timeoutSeconds > 86400 {
					timeoutSeconds = 86400
				}
				// Тредовая форма без явного TTL ждёт владельца сколько нужно:
				// ответ приезжает в тред когда угодно, а время ожидания не тратит
				// дедлайн рана. Явный timeout_sec даёт вопросу дедлайн — «ответь
				// за N или я продолжу без тебя»; по истечении работает
				// timeout_policy (§33), fallback продолжает работу.
				if input.MatrixHumanThread != nil && !explicitTTL {
					timeoutSeconds = 0
				}
				// Timeout policy (§33): what happens when nobody answers. The policy
				// lives here, in the execution model — never in the transport.
				timeoutPolicy, _ := call.Args["timeout_policy"].(string)
				if !validTimeoutPolicy(timeoutPolicy) {
					timeoutPolicy = "fallback"
				}
				description, _ := approvalOperation(operationID, call.Name, call.Args, false)
				operation := description["operation"].(map[string]any)
				argumentsHash = operation["arguments_hash"].(string)
				if err := startTool(); err != nil {
					return result, err
				}
				if err := emit(activityCtx, state, "human.requested", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "recipient": recipient, "question": question, "context": humanContext, "options": options, "schema": formSchema, "timeout_seconds": timeoutSeconds, "timeout_policy": timeoutPolicy}); err != nil {
					return result, err
				}
				// Route the question to the recipient's preferred channel (§6-7,
				// §26-27): logical recipient → concrete user → channel. Delivery
				// problems are recorded, never fatal — the run keeps waiting.
				notifyCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 45 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 10 * time.Second, MaximumAttempts: 2}})
				var delivery NotificationDelivery
				notifyReq := NotifyChannelRequest{Project: input.Project, RunID: input.RunID, OperationID: operationID, Recipient: recipient, ActorID: input.ActorID, AgentID: input.AgentID, Question: question, Context: humanContext, Options: options, TimeoutSeconds: timeoutSeconds, TimeoutPolicy: timeoutPolicy, Schema: formSchema, ExecutionIdentityID: input.ExecutionIdentityID, MatrixThread: input.MatrixHumanThread}
				if err := workflow.ExecuteActivity(notifyCtx, ActivityNotifyChannel, notifyReq).Get(ctx, &delivery); err != nil {
					delivery = NotificationDelivery{Recipient: recipient, Channel: "web", Status: "failed", Detail: boundedFailureDetail(err)}
				}
				notificationSent := map[string]any{"operation_id": operationID, "recipient": delivery.Recipient, "channel": delivery.Channel, "status": delivery.Status, "detail": delivery.Detail}
				if len(delivery.DeliveredTo) > 0 {
					notificationSent["delivered_to"] = delivery.DeliveredTo
				}
				if err := emit(activityCtx, state, "notification.sent", notificationSent); err != nil {
					return result, err
				}
				// §30: the execution identity may not address this user. The tool
				// call fails without pausing — the agent must re-ask an allowed
				// recipient (the delivery detail names the constraint).
				// Запись в очереди достаточна, чтобы начать ожидать ответ из Matrix.
				if delivery.Status == "rejected" || (input.MatrixHumanThread != nil && delivery.Status != "delivered" && delivery.Status != "queued") {
					if err := emit(activityCtx, state, "human.rejected", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "recipient": recipient, "reason": delivery.Detail}); err != nil {
						return result, err
					}
					toolResult.Content = "The question was rejected before delivery: " + delivery.Detail + ". Re-issue the ask with a recipient this run is allowed to address."
					toolBlocked = true
					if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name}); err != nil {
						return result, err
					}
					messages = append(messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: boundedToolOutput(toolResult.Content, state.budget().ToolOutputMaxBytes, state.budget().ToolOutputTailBytes)})
					executed[callKey] = executedCall{operationID: operationID, result: toolResult}
					continue
				}
				// Waiting rounds: the initial wait plus one extra round for the
				// retry/escalate policies (§33). Escalation re-targets the fallback
				// recipient — project_owner — for its second round.
				waitRounds := 1
				if timeoutPolicy == "retry" || timeoutPolicy == "escalate" {
					waitRounds = 2
				}
				approved, answer, timedOut, waitErr := false, Approval{}, true, error(nil)
				for round := 0; round < waitRounds; round++ {
					if round == 1 {
						roundRecipient := recipient
						if timeoutPolicy == "escalate" {
							roundRecipient = "project_owner"
						}
						if err := emit(activityCtx, state, "human.reasked", map[string]any{"operation_id": operationID, "recipient": roundRecipient, "policy": timeoutPolicy, "round": round + 1}); err != nil {
							return result, err
						}
						reask := notifyReq
						reask.Recipient = roundRecipient
						var redelivery NotificationDelivery
						if err := workflow.ExecuteActivity(notifyCtx, ActivityNotifyChannel, reask).Get(ctx, &redelivery); err != nil {
							redelivery = NotificationDelivery{Recipient: roundRecipient, Channel: "web", Status: "failed", Detail: boundedFailureDetail(err)}
						}
						reaskSent := map[string]any{"operation_id": operationID, "recipient": redelivery.Recipient, "channel": redelivery.Channel, "status": redelivery.Status, "detail": redelivery.Detail, "round": round + 1}
						if len(redelivery.DeliveredTo) > 0 {
							reaskSent["delivered_to"] = redelivery.DeliveredTo
						}
						if err := emit(activityCtx, state, "notification.sent", reaskSent); err != nil {
							return result, err
						}
					}
					if input.MatrixHumanThread != nil {
						ttl := time.Duration(-1)
						if timeoutSeconds > 0 {
							ttl = time.Duration(timeoutSeconds) * time.Second
						}
						approved, answer, timedOut, waitErr = waitForMatrixHuman(operationID, "", ttl)
					} else {
						approved, answer, timedOut, waitErr = awaitApproval(ctx, operationID, time.Duration(timeoutSeconds)*time.Second)
					}
					if waitErr != nil || !timedOut {
						break
					}
				}
				if waitErr != nil {
					// Отмена рана приходит новым экземпляром *CanceledError («Await…
					// context canceled»), не сентинелом — сравниваем по типу.
					if temporal.IsCanceledError(waitErr) {
						// Ран отменили в ожидании ответа: решать вопрос больше
						// некому — строка закрывается и журналируется
						// human.cancelled (disconnected-контекст, как run.cancelled
						// ниже), иначе плитка веба и «Waiting for Me» десктопа
						// вечно выглядят открытыми, хотя решение отвечает 409.
						cancelCtx, cancelCtxCancel := workflow.NewDisconnectedContext(ctx)
						defer cancelCtxCancel()
						cancelCtx = workflow.WithActivityOptions(cancelCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 5}})
						_ = workflow.ExecuteActivity(cancelCtx, ActivityCloseHumanRequest, CloseHumanRequestInput{OperationID: operationID, Status: "cancelled", ActorID: "system:run-cancelled"}).Get(cancelCtx, nil)
						_ = emit(cancelCtx, state, "human.cancelled", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "actor": "system:run-cancelled", "reason": "run cancelled while waiting for an answer"})
					}
					return result, waitErr
				}
				// The run resumed (or the wait ended): close the entity row so the
				// inbox stops listing it. Best-effort — the lazy sweep in the list
				// endpoint catches anything this activity missed.
				closeCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 15 * time.Second, ScheduleToCloseTimeout: 20 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumAttempts: 2}})
				switch {
				case timedOut:
					_ = workflow.ExecuteActivity(closeCtx, ActivityCloseHumanRequest, CloseHumanRequestInput{OperationID: operationID, Status: "expired"}).Get(ctx, nil)
					if err := emit(activityCtx, state, "human.timed_out", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "timeout_seconds": timeoutSeconds, "timeout_policy": timeoutPolicy}); err != nil {
						return result, err
					}
					switch timeoutPolicy {
					case "fail":
						toolResult.Content = "No human response within the timeout (policy: fail). The run cannot proceed without this answer."
						toolFailed = true
					case "cancel":
						toolResult.Content = "No human response within the timeout (policy: cancel). The run is being cancelled."
						toolBlocked = true
						runCancelled = true
					default: // fallback
						toolResult.Content = "No human response within the timeout. Act on the safest option that does not require the missing information, or report what blocked you."
						toolBlocked = true
					}
				case approved:
					// The answer payload: form values as canonical JSON (the endpoint
					// validated them against the schema before signaling), or the plain
					// option/free-text answer. Empty payload must not reach the model —
					// it reads as "the transport lost the answer" and triggers retries.
					answerText := formAnswerText(answer)
					_ = workflow.ExecuteActivity(closeCtx, ActivityCloseHumanRequest, CloseHumanRequestInput{OperationID: operationID, Status: "answered", Response: answerText, ActorID: answer.ActorID}).Get(ctx, nil)
					if err := emit(activityCtx, state, "human.answered", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "actor": answer.ActorID, "response": answerText}); err != nil {
						return result, err
					}
					toolResult.Content = "Human response: " + answerText
				default:
					_ = workflow.ExecuteActivity(closeCtx, ActivityCloseHumanRequest, CloseHumanRequestInput{OperationID: operationID, Status: "cancelled", ActorID: answer.ActorID}).Get(ctx, nil)
					if err := emit(activityCtx, state, "human.cancelled", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "actor": answer.ActorID, "reason": approvalText(answer.Reason)}); err != nil {
						return result, err
					}
					toolResult.Content = "The human cancelled this question" + approvalSuffix(answer.Reason)
					toolBlocked = true
				}
				if runCancelled {
					// Policy cancel (§33): stop the run honestly instead of letting
					// the model wander on without the missing answer.
					result.Status = "cancelled"
					result.Answer = toolResult.Content
					return result, nil
				}
				if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name}); err != nil {
					return result, err
				}
			} else if call.Name == ExecutionToolMandateRequest && mandateRequestAction(call.Args) != "status" {
				// Запрос полномочий (§7): тулза создаёт мандат и карточку согласования,
				// затем ран останавливается до решения человека (§7.4). Модель не
				// опрашивает статус по кругу и не расходует ходы на операции по ещё не
				// выданному мандату — fail-closed (§2.1) отклонил бы их все. Решение
				// прилетает тем же ApprovalSignal по ключу карточки (hreq-<mandate_id>);
				// переходы мандата (requested → authorized → active / denied) выполняет
				// decision-контур до сигнала — не модель и не workflow.
				if err := startTool(); err != nil {
					return result, err
				}
				if err := startMCP(); err != nil {
					return result, err
				}
				mandateStartedAt := workflow.Now(ctx)
				if err := workflow.ExecuteActivity(toolCtx, ActivityRunTool, ToolRequest{MatrixThread: input.MatrixHumanThread, RunID: input.RunID, OperationID: operationID, Name: call.Name, Role: input.Role, WorkspacePath: input.WorkspacePath, WorkingFolder: input.WorkingFolder, Project: input.Project, TaskID: input.TaskID, ActorID: input.ActorID, AgentID: input.AgentID, Arguments: call.Args, AllowedTools: input.ToolAllowlist, DeniedTools: input.DenyTools, ReadOnly: input.ReadOnly, Secrets: input.Secrets, Sandbox: input.Sandbox, Filesystem: input.Filesystem, PolicyVersion: input.PolicyVersion, VisionDescribe: input.VisionDescribe}).Get(ctx, &toolResult); err != nil {
					toolFailed = true
					activationErrorClass = runtimeActivationErrorClass(err)
					activationDiagnostic = boundedFailureDetail(err)
					failure := toolFailureData(operationID, argumentsHash, call.Name, call.Args, err)
					failure["latency_ms"] = workflow.Now(ctx).Sub(mandateStartedAt).Milliseconds()
					if err := emit(activityCtx, state, "tool.failed", failure); err != nil {
						return result, err
					}
					toolResult.Content = toolFailureMessage(call.Name, err)
				} else if mandateID, target := mandateRequestHandle(toolResult.Content); mandateID != "" && strings.Contains(toolResult.Content, "status: requested") {
					// Ключ ожидания = id карточки согласования (executionMandateHumanID
					// ядра): веб шлёт operation_id из события, десктоп — row.ID, оба
					// совпадают с этим ключом.
					waitKey := mandateRequestWaitKey(mandateID)
					question := "Запрос полномочий execution.mandate.request"
					if target != "" {
						question = "Запрос полномочий: доступ к среде " + target
					}
					timeoutSeconds := input.ApprovalTimeoutSeconds
					if requested, ok := numericArg(call.Args["timeout_sec"]); ok && requested > 0 {
						timeoutSeconds = int(requested)
					}
					if timeoutSeconds > 86400 {
						timeoutSeconds = 86400
					}
					if err := emit(activityCtx, state, "human.requested", map[string]any{"operation_id": waitKey, "arguments_hash": argumentsHash, "recipient": input.ActorID, "question": question, "context": toolResult.Content, "options": []string{}, "kind": "mandate_request", "mandate_id": mandateID, "target": target, "tool_operation_id": operationID, "timeout_seconds": timeoutSeconds, "timeout_policy": "fail"}); err != nil {
						return result, err
					}
					// Доставка карточки каналам — best-effort (§26-27): плитка рана и
					// Waiting for Me построены на событии и строке, сбой канала ожидание
					// не отменяет.
					notifyCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 45 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 10 * time.Second, MaximumAttempts: 2}})
					notifyReq := NotifyChannelRequest{Project: input.Project, RunID: input.RunID, OperationID: waitKey, ActorID: input.ActorID, AgentID: input.AgentID, Question: question, Context: toolResult.Content, TimeoutSeconds: timeoutSeconds, TimeoutPolicy: "fail"}
					var delivery NotificationDelivery
					if err := workflow.ExecuteActivity(notifyCtx, ActivityNotifyChannel, notifyReq).Get(ctx, &delivery); err != nil {
						delivery = NotificationDelivery{Recipient: input.ActorID, Channel: "web", Status: "failed", Detail: boundedFailureDetail(err)}
					}
					notificationSent := map[string]any{"kind": "mandate_request", "operation_id": waitKey, "recipient": delivery.Recipient, "channel": delivery.Channel, "status": delivery.Status, "detail": delivery.Detail}
					if len(delivery.DeliveredTo) > 0 {
						notificationSent["delivered_to"] = delivery.DeliveredTo
					}
					if err := emit(activityCtx, state, "notification.sent", notificationSent); err != nil {
						return result, err
					}
					wait := time.Duration(timeoutSeconds) * time.Second
					if timeoutSeconds <= 0 {
						wait = -1 // без дедлайна: серьёзное решение не должно истекать молча
					}
					approved, answer, timedOut, waitErr := awaitApproval(ctx, waitKey, wait)
					if waitErr != nil {
						// Отмена рана приходит новым экземпляром *CanceledError
						// («Await… context canceled»), не сентинелом — по типу.
						if temporal.IsCanceledError(waitErr) {
							// Ран отменили в ожидании решения по мандату: карточка
							// закрывается (отменённой) и журналируется human.cancelled
							// по ключу карточки — тем же контуром, что и ask_human.
							// Сам мандат остаётся «requested» (fail-closed, §2.1):
							// переходы — зона decision-контура и ленивого sweep'а.
							cancelCtx, cancelCtxCancel := workflow.NewDisconnectedContext(ctx)
							defer cancelCtxCancel()
							cancelCtx = workflow.WithActivityOptions(cancelCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 5}})
							_ = workflow.ExecuteActivity(cancelCtx, ActivityCloseHumanRequest, CloseHumanRequestInput{OperationID: waitKey, Status: "cancelled", ActorID: "system:run-cancelled"}).Get(cancelCtx, nil)
							_ = emit(cancelCtx, state, "human.cancelled", map[string]any{"operation_id": waitKey, "arguments_hash": argumentsHash, "actor": "system:run-cancelled", "reason": "run cancelled while waiting for the mandate decision", "mandate_id": mandateID})
						}
						return result, waitErr
					}
					closeCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 15 * time.Second, ScheduleToCloseTimeout: 20 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumAttempts: 2}})
					switch {
					case timedOut:
						_ = workflow.ExecuteActivity(closeCtx, ActivityCloseHumanRequest, CloseHumanRequestInput{OperationID: waitKey, Status: "expired"}).Get(ctx, nil)
						if err := emit(activityCtx, state, "human.timed_out", map[string]any{"operation_id": waitKey, "arguments_hash": argumentsHash, "mandate_id": mandateID, "timeout_seconds": timeoutSeconds, "timeout_policy": "fail"}); err != nil {
							return result, err
						}
						toolResult.Content = fmt.Sprintf("Решение по запросу полномочий %s не получено за %d с (policy: fail). Мандат остался в статусе «requested», среда остаётся заблокированной (fail-closed): операции на ней отклоняются. Не повторяйте запрос доступа и не пытайтесь обойти его — сообщите пользователю, что согласование не завершено.", mandateID, timeoutSeconds)
						toolFailed = true
					case approved:
						// Карточку закрывает decision-контур до сигнала (AnswerHumanRequest),
						// поэтому здесь строки не трогаем — только журнал и ответ модели.
						answerText := formAnswerText(answer)
						if err := emit(activityCtx, state, "human.answered", map[string]any{"operation_id": waitKey, "arguments_hash": argumentsHash, "actor": answer.ActorID, "response": answerText, "mandate_id": mandateID}); err != nil {
							return result, err
						}
						toolResult.Content = fmt.Sprintf("Решение пользователя по мандату %s: выдан. Решение: %s. Мандат активен в рамках согласованных ограничений — продолжайте запрошенную работу, target_handle: %s.", mandateID, answerText, mandateID)
					default:
						if err := emit(activityCtx, state, "human.rejected", map[string]any{"operation_id": waitKey, "arguments_hash": argumentsHash, "actor": answer.ActorID, "reason": approvalText(answer.Reason), "mandate_id": mandateID}); err != nil {
							return result, err
						}
						toolResult.Content = fmt.Sprintf("Решение пользователя по мандату %s: отказ. Доступ к среде не выдан, мандат закрыт. Не пытайтесь получить доступ к этой среде в этом ране и не обходите ограничения — сообщите пользователю, что запрос полномочий отклонён%s.", mandateID, approvalSuffix(answer.Reason))
					}
					if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "output": compactJSON(toolResult.Content, 1000), "latency_ms": workflow.Now(ctx).Sub(mandateStartedAt).Milliseconds()}); err != nil {
						return result, err
					}
				} else {
					// Ответ не содержит ожидающего запроса (status-форматируемый дрейф,
					// уже решённый дубликат): обычное завершение тулзы без паузы рана.
					if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "output": compactJSON(toolResult.Content, 1000), "latency_ms": workflow.Now(ctx).Sub(mandateStartedAt).Milliseconds()}); err != nil {
						return result, err
					}
				}
			} else if call.Name == "notify_human" {
				// Одностороннее уведомление (docs/interactive-HITL.md §13): сообщение
				// в избранный канал получателя без паузы рана и без записи вопроса —
				// «я продолжил без ответа» после TTL, прогресс, завершение. Ответ
				// не ожидается и не маршрутизируется: для вопросов — ask_human.
				noticeMessage, _ := call.Args["message"].(string)
				noticeMessage = strings.TrimSpace(noticeMessage)
				notifyRecipient, _ := call.Args["recipient"].(string)
				if noticeMessage == "" {
					if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "error_type": "invalid_arguments", "effect": "none", "detail": "message is required"}); err != nil {
						return result, err
					}
					messages = append(messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: "notify_human requires a non-empty message. Re-issue it with the notification text."})
					continue
				}
				notifyCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 45 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumAttempts: 2}})
				notifyReq := NotifyChannelRequest{Project: input.Project, RunID: input.RunID, OperationID: operationID, Recipient: notifyRecipient, ActorID: input.ActorID, AgentID: input.AgentID, Question: noticeMessage, OneWay: true, ExecutionIdentityID: input.ExecutionIdentityID, MatrixThread: input.MatrixHumanThread}
				var delivery NotificationDelivery
				if err := workflow.ExecuteActivity(notifyCtx, ActivityNotifyChannel, notifyReq).Get(ctx, &delivery); err != nil {
					delivery = NotificationDelivery{Recipient: notifyRecipient, Channel: "web", Status: "failed", Detail: boundedFailureDetail(err)}
				}
				noticeSent := map[string]any{"kind": "notify_human", "operation_id": operationID, "recipient": delivery.Recipient, "channel": delivery.Channel, "status": delivery.Status, "detail": delivery.Detail}
				if len(delivery.DeliveredTo) > 0 {
					noticeSent["delivered_to"] = delivery.DeliveredTo
				}
				if err := emit(activityCtx, state, "notification.sent", noticeSent); err != nil {
					return result, err
				}
				switch delivery.Status {
				case "delivered", "queued":
					toolResult.Content = fmt.Sprintf("Notification delivered to %s via %s. No reply is expected or routed back — for a question use ask_human.", delivery.Recipient, delivery.Channel)
				case "rejected":
					toolResult.Content = "The notification was rejected before delivery: " + delivery.Detail + " Mention the update in your reply instead."
					toolBlocked = true
				default: // failed, pending
					toolResult.Content = "The notification could not be delivered (" + delivery.Channel + ": " + delivery.Detail + ") Mention the update in your reply instead."
				}
				if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name}); err != nil {
					return result, err
				}
			} else if agentCollab == 1 && call.Name == "ask_agent" {
				// Agent-to-agent ask (docs/temporality-agent-collaboration-spec.md
				// §4): deliver an AgentMessage into the target run's workflow via
				// kernel.agent_message, then either wait for the reply signal or
				// return pending immediately. The address is validated kernel-side
				// (ResolveCollaborator) — a model-supplied `to` is never trusted;
				// only collaborators visible within the run's own saga scope resolve.
				to, _ := call.Args["to"].(string)
				to = strings.TrimSpace(to)
				askType, _ := call.Args["type"].(string)
				askType = strings.TrimSpace(askType)
				payload := normalizeAskPayload(call.Args["payload"])
				mode, _ := call.Args["mode"].(string)
				if mode != "wait" && mode != "async" {
					// Default (§4: value decided at design time): async — a chat
					// round-trip should not park the run unless the model explicitly
					// wants to block on the answer.
					mode = "async"
				}
				timeoutSeconds := 300
				if requested, ok := numericArg(call.Args["timeout_sec"]); ok && requested > 0 {
					timeoutSeconds = int(requested)
				}
				if timeoutSeconds > 3600 {
					timeoutSeconds = 3600
				}
				if to == "" || askType == "" || payload == "" {
					toolResult.Content = "error: ask_agent requires to (collaborator id from get_collaborators), type and a non-empty payload"
					toolFailed = true
				} else {
					if err := startTool(); err != nil {
						return result, err
					}
					requestID := "req-" + shortHash(operationID)
					resolveCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 45 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
					var target ResolvedCollaborator
					resolveErr := workflow.ExecuteActivity(resolveCtx, ActivityResolveCollaborator, ResolveCollaboratorRequest{Project: input.Project, TaskID: input.TaskID, To: to, ExcludeRunID: input.RunID}).Get(ctx, &target)
					if resolveErr != nil || !target.Found {
						detail := fmt.Sprintf("no accessible collaborator matches %q in this saga's scope", to)
						if resolveErr == nil && target.Detail != "" {
							detail = target.Detail
						}
						if err := emit(activityCtx, state, "agent.ask_undeliverable", map[string]any{"request_id": requestID, "to": to, "reason": detail}); err != nil {
							return result, err
						}
						toolResult.Content = "The ask was not delivered: " + detail + ". Check get_collaborators for currently available collaborators."
						toolBlocked = true
					} else {
						message := AgentMessage{RequestID: requestID, FromRunID: input.RunID, FromAgentID: input.AgentID, FromRole: input.Role, Type: askType, Payload: payload, Mode: mode, SentAt: workflow.Now(ctx).UTC().Format(time.RFC3339), LateReplyDepth: input.LateReplyDepth, FromTaskID: input.TaskID}
						// A completed delegation is not automatically addressable, but the
						// model DOES support resuming it: a finished collaborator gets a
						// short follow-up run that answers and finishes, instead of a refusal.
						relay := target.Status != "running"
						asked := map[string]any{"request_id": requestID, "to_run": target.RunID, "to_agent": target.AgentID, "to_role": target.Role, "type": askType, "mode": mode, "payload": payload, "timeout_seconds": timeoutSeconds, "target_status": target.Status}
						if err := emit(activityCtx, state, "agent.asked", asked); err != nil {
							return result, err
						}
						if !relay {
							// Live target: the ask rides kernel.agent_message into the running
							// workflow; it lands at the recipient's next turn boundary.
							signalErr := workflow.SignalExternalWorkflow(ctx, WorkflowID(target.SourceID, input.Project, target.RunID), "", AgentMessageSignal, message).Get(ctx, nil)
							if signalErr != nil {
								if err := emit(activityCtx, state, "agent.ask_undeliverable", map[string]any{"request_id": requestID, "to": to, "to_run": target.RunID, "reason": boundedFailureDetail(signalErr)}); err != nil {
									return result, err
								}
								toolResult.Content = fmt.Sprintf("The ask was not delivered: the target run %s is no longer accepting messages (it finished or was cancelled). No new run is started automatically.", target.RunID)
								toolBlocked = true
							} else if mode == "wait" {
								reply, timedOut, waitErr := awaitAgentReply(ctx, requestID, time.Duration(timeoutSeconds)*time.Second, &deferredReplies)
								if waitErr != nil {
									return result, waitErr
								}
								if timedOut {
									if err := emit(activityCtx, state, "agent.ask_expired", map[string]any{"request_id": requestID, "to_run": target.RunID, "timeout_seconds": timeoutSeconds}); err != nil {
										return result, err
									}
									// §4: the timeout must not lose the request — the recipient still
									// holds it, a late answer flows through the async delivery path.
									toolResult.Content = fmt.Sprintf("No reply within %d seconds. The request stays with the recipient (request_id: %s) — a late answer will arrive as a follow-up message; continue with other work.", timeoutSeconds, requestID)
								} else {
									toolResult.Content = formatAgentReply(reply, askType)
								}
							} else {
								toolResult.Content = fmt.Sprintf("Request delivered to %s (run %s). request_id: %s, status: pending. The reply will arrive as a follow-up message at a turn boundary — do not poll the target.", target.AgentID, target.RunID, requestID)
							}
						} else {
							// Finished target: launch a CONTINUE run of the SAME agent — real
							// continuation semantics, not an ask-clone: the child inherits the
							// agent's full budget (turns + turn-limit restarts, so a long answer
							// legitimately spans several runs), its final completion message IS the
							// reply, and the nested waits propagate it up to the asker.
							continues++
							continueRunID := fmt.Sprintf("%s/continue/%02d", target.RunID, continues)
							continueActor := target.ActorID
							if continueActor == "" {
								continueActor = input.ActorID
							}
							resolveCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 40 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
							var continueInput RunInput
							resolveErr := workflow.ExecuteActivity(resolveCtx, ActivityResolveAgent, ResolveAgentRequest{Project: input.Project, AgentID: target.AgentID, RunID: continueRunID, TaskID: input.TaskID, Prompt: agentContinuePrompt(message, target.RunID, input.TaskID), ActorID: continueActor, DelegationDepth: MaxDelegationDepth, Filesystem: input.Filesystem, PolicyVersion: input.PolicyVersion, ExternalExecution: input.ExternalExecution}).Get(ctx, &continueInput)
							if resolveErr != nil {
								if err := emit(activityCtx, state, "agent.ask_undeliverable", map[string]any{"request_id": requestID, "to": to, "to_run": target.RunID, "reason": boundedFailureDetail(resolveErr)}); err != nil {
									return result, err
								}
								toolResult.Content = fmt.Sprintf("The ask could not be delivered: %s finished and a continue run of agent %q could not be started (%s). No new run was started.", target.RunID, target.AgentID, boundedFailureDetail(resolveErr))
								toolBlocked = true
							} else {
								// The continue run works with the agent's OWN budget: the resolved
								// turns and turn-limit restarts apply (a 100-turn agent spans several
								// runs — expected). The answer is the run's completion message.
								continueInput.ParentRunID = target.RunID
								// A visible title: continue runs nest under an old parent in the
								// runs list — without a title they read as a bare agent name and
								// nobody finds «the run that prepared the answer».
								askerLabel := input.RunID
								if len(askerLabel) > 40 {
									askerLabel = askerLabel[:40] + "…"
								}
								continueInput.Title = fmt.Sprintf("Ответ на запрос от %s", askerLabel)
								continueInput.TeamRootRunID = input.TeamRootRunID
								continueInput.SourceID = input.SourceID
								continueInput.ContinueOf = target.RunID
								asked["continue_run"] = continueRunID
								asked["continue"] = true
								if err := emit(activityCtx, state, "agent.asked", asked); err != nil {
									return result, err
								}
								// ABANDON: the asker may finish while the continue run is still working.
								childCtx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{WorkflowID: WorkflowID(input.SourceID, input.Project, continueRunID), ParentClosePolicy: enums.PARENT_CLOSE_POLICY_ABANDON})
								childFuture := workflow.ExecuteChildWorkflow(childCtx, "AgentRun", continueInput)
								var childExec workflow.Execution
								if startErr := childFuture.GetChildWorkflowExecution().Get(ctx, &childExec); startErr != nil {
									// Коллизия WorkflowID означает уже идущее продолжение того
									// же агента (Temporal отвергает только ОТКРЫТЫЙ child с тем
									// же id): запрос не теряется — он уходит сигналом в это
									// продолжение, как followup для поздних ответов (инцидент
									// bgtask-32b3cdef: continue/01 «already started»).
									if strings.Contains(startErr.Error(), "already started") || strings.Contains(startErr.Error(), "already exists") {
										if sigErr := workflow.SignalExternalWorkflow(ctx, WorkflowID(input.SourceID, input.Project, continueRunID), "", AgentMessageSignal, message).Get(ctx, nil); sigErr == nil {
											asked["continue_run"] = continueRunID
											asked["continue"] = true
											if err := emit(activityCtx, state, "agent.asked", asked); err != nil {
												return result, err
											}
											if mode == "wait" {
												reply, timedOut, waitErr := awaitAgentReply(ctx, requestID, time.Duration(timeoutSeconds)*time.Second, &deferredReplies)
												if waitErr != nil {
													return result, waitErr
												}
												if timedOut {
													if err := emit(activityCtx, state, "agent.ask_expired", map[string]any{"request_id": requestID, "to_run": target.RunID, "timeout_seconds": timeoutSeconds}); err != nil {
														return result, err
													}
													toolResult.Content = fmt.Sprintf("No reply within %d seconds. The request stays with the running continuation %s — a late answer will arrive as a follow-up message; continue with other work.", timeoutSeconds, continueRunID)
												} else {
													toolResult.Content = formatAgentReply(reply, askType)
												}
											} else {
												toolResult.Content = fmt.Sprintf("Request delivered to the running continuation %s of %s (request_id: %s). The reply will arrive as a follow-up message at a turn boundary — do not poll the target.", continueRunID, target.AgentID, requestID)
											}
											goto askDone
										}
									}
									if err := emit(activityCtx, state, "agent.ask_undeliverable", map[string]any{"request_id": requestID, "to": to, "to_run": target.RunID, "continue_run": continueRunID, "reason": boundedFailureDetail(startErr)}); err != nil {
										return result, err
									}
									toolResult.Content = fmt.Sprintf("The continue run %s was rejected before execution, no effect; the ask was not delivered.", continueRunID)
									toolBlocked = true
								} else if mode == "wait" {
									// Park until the continue run finishes (its completion message is
									// the answer) or the timeout — whichever lands first.
									var childResult RunResult
									childDone, timedOut := false, false
									selector := workflow.NewSelector(ctx)
									selector.AddFuture(childFuture, func(f workflow.Future) {
										childDone = true
										if err := f.Get(ctx, &childResult); err != nil {
											childResult.Answer = fmt.Sprintf("the continue run failed: %v", err)
										}
									})
									selector.AddFuture(workflow.NewTimer(ctx, time.Duration(timeoutSeconds)*time.Second), func(f workflow.Future) {
										_ = f.Get(ctx, nil)
										timedOut = true
									})
									for !childDone && !timedOut {
										selector.Select(ctx)
									}
									if childDone {
										if strings.TrimSpace(childResult.Answer) != "" || childResult.Status == "failed" {
											toolResult.Content = fmt.Sprintf("Result of the continue run %s:\n%s", continueRunID, childResult.Answer)
										} else {
											// The continue run ended without an answer (turn_limit
											// chain ran dry with an empty finale). ONE more attempt —
											// a fresh continuation with a shorter, answer-focused
											// prompt; if that also comes back empty, report the
											// problem honestly to the asker instead of silence.
											continueRetry := fmt.Sprintf("%s/continue/%02d", target.RunID, continues+1)
											continues++
											retryInput := continueInput
											retryInput.RunID = continueRetry
											retryInput.Prompt = agentContinuePrompt(message, target.RunID, input.TaskID) + "\n\nIMPORTANT: your previous continuation ran out of turns without producing a final answer. Work ONLY on producing the answer now — no exploration, no new tool calls unless strictly necessary. Finish with the final answer as your completion message."
											retryCtx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{WorkflowID: WorkflowID(input.SourceID, input.Project, continueRetry), ParentClosePolicy: enums.PARENT_CLOSE_POLICY_ABANDON})
											retryFuture := workflow.ExecuteChildWorkflow(retryCtx, "AgentRun", retryInput)
											if retryErr := retryFuture.GetChildWorkflowExecution().Get(ctx, nil); retryErr == nil {
												var retryResult RunResult
												if err := retryFuture.Get(ctx, &retryResult); err == nil && strings.TrimSpace(retryResult.Answer) != "" {
													toolResult.Content = fmt.Sprintf("Result of the continue run %s:\n%s", continueRetry, retryResult.Answer)
													asked["continue_run"] = continueRetry
													if err := emit(activityCtx, state, "agent.asked", asked); err != nil {
														return result, err
													}
													goto askDone
												}
											}
											toolResult.Content = fmt.Sprintf("The continue runs %s (and its retry) finished without a final answer (status: %s, %d turns spent). The work may be done but no report was produced — check that run's trace in the runs list.", continueRunID, childResult.Status, childResult.Turns)
										}
									} else {
										toolResult.Content = fmt.Sprintf("No result within %d seconds. The continue run %s keeps working — its final answer lands as that run's result (visible in the runs list).", timeoutSeconds, continueRunID)
									}
								} else {
									toolResult.Content = fmt.Sprintf("A continue run %s of %s is working on the ask (the run had already finished). Its final answer lands as that run's result — check the runs list.", continueRunID, target.AgentID)
								}
							askDone:
							}
							if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "output": compactJSON(toolResult.Content, 1000)}); err != nil {
								return result, err
							}
						}
					}
				}
			} else if agentCollab == 1 && call.Name == "answer_agent" {
				// The recipient half of the collaboration (§4 async): route the
				// reply back to the asker's workflow via kernel.agent_reply, where
				// it lands either as a wait-mode tool result or as a turn-boundary
				// follow-up message. The request_id is matched against asks this
				// run actually received — a model-invented id can never address a
				// foreign conversation (§6: no sender/answer substitution).
				requestID, _ := call.Args["request_id"].(string)
				requestID = strings.TrimSpace(requestID)
				replyPayload := normalizeAskPayload(call.Args["payload"])
				if requestID == "" || replyPayload == "" {
					toolResult.Content = "error: answer_agent requires request_id and a non-empty payload"
					toolFailed = true
				} else if original, known := incomingAsks[requestID]; !known {
					toolResult.Content = fmt.Sprintf("error: unknown request_id %q — this run has no such incoming agent ask. The ids come from agent messages delivered to you", requestID)
					toolFailed = true
				} else if answeredAsks[requestID] {
					toolResult.Content = fmt.Sprintf("This request (%s) was already answered; the answer was delivered to %s. No duplicate was sent.", requestID, original.FromRunID)
				} else {
					if err := startTool(); err != nil {
						return result, err
					}
					reply := AgentReply{RequestID: requestID, FromRunID: input.RunID, FromAgentID: input.AgentID, FromRole: input.Role, Payload: replyPayload}
					if err := emit(activityCtx, state, "agent.replied", map[string]any{"request_id": requestID, "to_run": original.FromRunID, "payload": replyPayload}); err != nil {
						return result, err
					}
					// Same-kernel source: every run of this kernel shares one
					// SourceID, so the asker's workflow resolves from input.SourceID.
					noticeCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 45 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
					signalErr := workflow.SignalExternalWorkflow(ctx, WorkflowID(input.SourceID, input.Project, original.FromRunID), "", AgentReplySignal, reply).Get(ctx, nil)
					answeredAsks[requestID] = true
					// The answer IS the relay run's deliverable (docs/temporality-
					// agent-collaboration-spec.md): deliver and FINISH — a Q&A run that
					// lingers for its remaining turns hits the turn limit and spawns
					// continuations that re-answer the same ask for days.
					if signalErr != nil {
						// The asker finished before the answer: the reply is already
						// journaled (agent.replied). The answer must never vanish with
						// the chain that asked for it, so — in order: journal the
						// orphaning, coalesce onto a running late-answer follow-up of
						// the asker, spawn one if the generation cap allows, and
						// always notify the human starter.
						if err := emit(activityCtx, state, "agent.reply_orphaned", map[string]any{"request_id": requestID, "to_run": original.FromRunID, "depth": original.LateReplyDepth}); err != nil {
							return result, err
						}
						followupID := original.FromRunID + "/late/01"
						followupAlive := workflow.SignalExternalWorkflow(ctx, WorkflowID(input.SourceID, input.Project, followupID), "", AgentReplySignal, reply).Get(ctx, nil) == nil
						spawned := ""
						var maxDepth int
						_ = workflow.ExecuteActivity(noticeCtx, ActivityLateReplyMaxDepth).Get(ctx, &maxDepth)
						// Depth guard: the asker's generation must stay under the
						// kernel cap, and a follow-up never resurrects itself. Within
						// the cap the follow-up is a full run — normal turns,
						// delegations, asks to live agents; the generation counter is
						// the one structural guarantee against endless loops.
						if lateFollowups == 1 && !followupAlive && original.LateReplyDepth < maxDepth && original.FromRunID != input.RunID {
							newDepth := original.LateReplyDepth + 1
							askerAgent := original.FromAgentID
							if askerAgent == "" {
								askerAgent = original.FromRunID
							}
							taskID := original.FromTaskID
							if taskID == "" {
								taskID = input.TaskID
							}
							resolveCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 40 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
							var followInput RunInput
							resolveErr := workflow.ExecuteActivity(resolveCtx, ActivityResolveAgent, ResolveAgentRequest{Project: input.Project, AgentID: askerAgent, RunID: followupID, TaskID: taskID, Prompt: agentLateReplyPrompt(original, replyPayload), ActorID: input.ActorID, DelegationDepth: MaxDelegationDepth, Filesystem: input.Filesystem, PolicyVersion: input.PolicyVersion, ExternalExecution: input.ExternalExecution}).Get(ctx, &followInput)
							if resolveErr == nil {
								followInput.ParentRunID = original.FromRunID
								followInput.TeamRootRunID = input.TeamRootRunID
								followInput.SourceID = input.SourceID
								followInput.ContinueOf = original.FromRunID
								followInput.LateReplyDepth = newDepth
								followInput.Title = fmt.Sprintf("Наследник %s: поздний ответ %s", capLabel(original.FromRunID, 40), requestID)
								childCtx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{WorkflowID: WorkflowID(input.SourceID, input.Project, followupID), ParentClosePolicy: enums.PARENT_CLOSE_POLICY_ABANDON})
								childFuture := workflow.ExecuteChildWorkflow(childCtx, "AgentRun", followInput)
								if startErr := childFuture.GetChildWorkflowExecution().Get(ctx, nil); startErr == nil {
									spawned = followupID
									if err := emit(activityCtx, state, "agent.followup_started", map[string]any{"request_id": requestID, "source_run": original.FromRunID, "followup_run": followupID, "depth": newDepth, "agent": askerAgent}); err != nil {
										return result, err
									}
								}
							}
						}
						_ = workflow.ExecuteActivity(noticeCtx, ActivityNotifyActorText, NotifyActorTextInput{ActorID: input.ActorID, Text: lateReplyNoticeText(original, requestID, replyPayload, spawned)}).Get(ctx, nil)
						if spawned != "" {
							toolResult.Content = fmt.Sprintf("The asking run %s had already finished, so the answer could not be signaled to it. A follow-up run %s of the same agent now carries the answer (late-reply generation %d of %d; it finishes with its own completion message, which reaches the starter's channels). The starter was notified.", original.FromRunID, spawned, original.LateReplyDepth+1, maxDepth)
						} else if followupAlive {
							toolResult.Content = fmt.Sprintf("The asking run %s had already finished; the answer was delivered to its running follow-up %s instead. The starter was notified.", original.FromRunID, followupID)
						} else {
							toolResult.Content = fmt.Sprintf("The answer to %s was recorded and sent to the requester's channels, but the asking run %s already finished — it could not receive the signal.", requestID, original.FromRunID)
						}
					} else {
						toolResult.Content = fmt.Sprintf("Answer delivered to %s for request %s.", original.FromRunID, requestID)
					}
					if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "output": compactJSON(toolResult.Content, 1000)}); err != nil {
						return result, err
					}
					// Finish at once — the answer closes the relay run. Emit the
					// completion the normal finale would, hand back the memory budget,
					// run knowledge extraction over the answer, and return: no
					// lingering turns, no turn-limit continuation of an answered ask.
					result.Answer = replyPayload
					result.Status = "completed"
					result.TotalTokens = usedTokens
					result.CostUSD = usedCostUSD
					if err := emit(activityCtx, state, "run.completed", runCompletedTotals(turn, result.TotalTokens, result.CostUSD)); err != nil {
						return result, err
					}
					if modelGate == 1 && gateMemoryMB > 0 {
						_ = workflow.ExecuteActivity(renewCtx0(activityCtx), ActivityModelGateBudget, ModelGateBudgetInput{Op: "release", RunID: input.RunID, MemoryMB: gateMemoryMB, QuotaMB: input.MemoryBudgetMB, QuotaRuns: input.MaxConcurrentRuns, ScratchKey: gateScratchKey}).Get(ctx, nil)
					}
					startKnowledgeExtraction(ctx, activityCtx, state, input)
					return result, nil
				}
			} else if call.Name == "submit_review" && len(input.ReviewOf) > 0 {
				// Acceptance-gate verdict (docs/agent-delegation.md): the plan
				// executor injected this tool into the reviewer run. The verdict is
				// the deliverable — the run finishes at the end of this turn.
				verdict, _ := call.Args["verdict"].(string)
				feedback := stringMapField(call.Args["feedback"])
				summary, _ := call.Args["summary"].(string)
				valid := verdict == "accept" || verdict == "rework"
				if verdict == "rework" {
					usable := 0
					for _, reviewed := range input.ReviewOf {
						if strings.TrimSpace(feedback[reviewed]) != "" {
							usable++
						}
					}
					if usable == 0 {
						valid = false
					}
				}
				if !valid {
					if err := startTool(); err != nil {
						return result, err
					}
					if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": "submit_review", "error_type": "invalid_verdict", "effect": "none", "detail": "verdict must be \"accept\", or \"rework\" with feedback for at least one of: " + strings.Join(input.ReviewOf, ", ")}); err != nil {
						return result, err
					}
					messages = append(messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: "Invalid review verdict: verdict must be \"accept\", or \"rework\" with concrete feedback for at least one reviewed task (" + strings.Join(input.ReviewOf, ", ") + "). Re-issue submit_review correctly."})
					continue
				}
				if err := startTool(); err != nil {
					return result, err
				}
				if reviewSubmitted {
					// One verdict per run; later calls are answered, not executed.
					toolResult.Content = "Review verdict already recorded; the run is finishing with it."
					if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": "submit_review", "duplicate": true}); err != nil {
						return result, err
					}
				} else {
					filtered := map[string]string{}
					for _, reviewed := range input.ReviewOf {
						if text := strings.TrimSpace(feedback[reviewed]); text != "" {
							filtered[reviewed] = text
						}
					}
					reviewVerdict = &ReviewVerdict{Verdict: verdict, Feedback: filtered, Summary: strings.TrimSpace(summary)}
					reviewSubmitted = true
					if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": "submit_review", "verdict": verdict, "review_of": input.ReviewOf}); err != nil {
						return result, err
					}
					toolResult.Content = "Review verdict recorded (verdict: " + verdict + "). The run finishes with this verdict; no further work is needed."
				}
			} else if approvalRequired && !recentlyApproved {
				action, reason := call.Name, ""
				if call.Name == "request_approval" {
					action, _ = call.Args["action"].(string)
					reason, _ = call.Args["reason"].(string)
				}
				approvalDescription, details := approvalOperation(operationID, call.Name, call.Args, input.Role == "reviewer" || input.Role == "qa")
				operation := approvalDescription["operation"].(map[string]any)
				argumentsHash = operation["arguments_hash"].(string)
				approvalData := map[string]any{"operation_id": operationID, "action": approvalText(action), "reason": approvalText(reason), "operation": operation, "details": details, "risk": approvalDescription["risk"], "redaction": approvalDescription["redaction"], "arguments_hash": argumentsHash}
				if err := emit(activityCtx, state, "approval.requested", approvalData); err != nil {
					return result, err
				}
				var approved, timedOut bool
				var approval Approval
				var waitErr error
				if input.MatrixHumanThread == nil {
					approved, approval, timedOut, waitErr = awaitApproval(ctx, operationID, time.Duration(input.ApprovalTimeoutSeconds)*time.Second)
				} else {
					question := fmt.Sprintf("Разрешить действие «%s»?", approvalText(action))
					if reason != "" {
						question += "\n" + approvalText(reason)
					}
					notifyCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{
						StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 45 * time.Second,
						RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 2},
					})
					req := NotifyChannelRequest{
						Project: input.Project, RunID: input.RunID, OperationID: operationID, ActorID: input.ActorID,
						AgentID: input.AgentID, Question: question, ExecutionIdentityID: input.ExecutionIdentityID,
						MatrixThread: input.MatrixHumanThread, MatrixApprovalHash: argumentsHash,
					}
					var delivery NotificationDelivery
					if err := workflow.ExecuteActivity(notifyCtx, ActivityNotifyChannel, req).Get(ctx, &delivery); err == nil && (delivery.Status == "delivered" || delivery.Status == "queued") {
						approved, approval, timedOut, waitErr = waitForMatrixHuman(operationID, argumentsHash, -1)
						if waitErr == nil {
							status := "cancelled"
							if approved {
								status = "answered"
							}
							_ = workflow.ExecuteActivity(notifyCtx, ActivityCloseHumanRequest, CloseHumanRequestInput{
								OperationID: operationID, Status: status, Response: approval.Response, ActorID: approval.ActorID,
							}).Get(ctx, nil)
						}
					}
				}
				if waitErr != nil {
					return result, waitErr
				}
				if timedOut {
					if err := emit(activityCtx, state, "approval.timed_out", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "timeout_seconds": input.ApprovalTimeoutSeconds}); err != nil {
						return result, err
					}
					toolResult.Content = "Approval timed out; the action was not run."
					toolBlocked = true
					if err := emit(activityCtx, state, "tool.blocked", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "reason": "approval_timeout"}); err != nil {
						return result, err
					}
					if isMCP {
						if err := emit(activityCtx, state, "mcp.call.blocked", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "server": mcpServerForTool(call.Name, input.MCPServer), "reason": "approval_timeout"}); err != nil {
							return result, err
						}
					}
				} else if approved && (call.Name == "request_approval" || approval.ArgumentsHash == argumentsHash) {
					if err := emit(activityCtx, state, "approval.granted", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "approver": approval.ActorID, "reason": approvalText(approval.Reason)}); err != nil {
						return result, err
					}
					if call.Name == "request_approval" {
						if err := startTool(); err != nil {
							return result, err
						}
						toolResult.Content = "Approval granted. Continue with the requested action, but perform it only through an available tool."
						recentlyApproved = true
					} else if call.Name == "delegate" {
						// The approval covers the delegate call itself: launch the child
						// run here — ActivityRunTool does not know "delegate" and would
						// fail the call with "tool not registered".
						content, deferredLaunch, launchErr := launchDelegation(call, callKey, operationID, argumentsHash, startTool)
						if launchErr != nil {
							return result, launchErr
						}
						if deferredLaunch {
							deferred = true
						} else {
							toolResult.Content = content
						}
					} else if call.Name == "plan" {
						// Approved plan: execute the DAG directly for the same reason as
						// delegate — the tool activity does not know "plan".
						content, _, planErr := executePlan(call, operationID, argumentsHash, startTool, turn)
						if planErr != nil {
							return result, planErr
						}
						toolResult.Content = content
					} else if bgFlag, _ := call.Args["background"].(bool); call.Name == "run_command" && bgFlag {
						// Approved background command (docs/agent-async-operations.md):
						// the same detach as the normal path, after the grant.
						// The detached budget applies: background default/ceiling — the
						// sandbox clamps the actual command anyway, the clamp here
						// only keeps the activity window and the reported timeout
						// honest when the model passes a huge timeout_sec.
						timeoutSec := 0
						if requested, ok := numericArg(call.Args["timeout_sec"]); ok && requested > 0 {
							timeoutSec = int(requested)
						}
						timeoutSec = sandbox.CommandTimeoutBackground(timeoutSec)
						bgCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
							StartToCloseTimeout:    time.Duration(timeoutSec)*time.Second + 10*time.Minute,
							ScheduleToCloseTimeout: time.Duration(timeoutSec)*time.Second + 15*time.Minute,
							HeartbeatTimeout:       90 * time.Second,
							// Retries ARE the worker-restart recovery: attempt 1
							// starts the process, later attempts attach to it.
							RetryPolicy: backgroundActivityRetryPolicy(),
						})
						future := workflow.ExecuteActivity(bgCtx, ActivityRunTool, ToolRequest{MatrixThread: input.MatrixHumanThread, RunID: input.RunID, OperationID: operationID, Name: call.Name, Role: input.Role, WorkspacePath: input.WorkspacePath, WorkingFolder: input.WorkingFolder, Project: input.Project, TaskID: input.TaskID, ActorID: input.ActorID, AgentID: input.AgentID, Arguments: call.Args, AllowedTools: input.ToolAllowlist, DeniedTools: input.DenyTools, ReadOnly: input.ReadOnly, Secrets: input.Secrets, Sandbox: input.Sandbox, Filesystem: input.Filesystem, PolicyVersion: input.PolicyVersion, VisionDescribe: input.VisionDescribe})
						if err := startTool(); err != nil {
							return result, err
						}
						background[operationID] = &backgroundOp{future: future, command: compactJSON(call.Args["command"], 120), started: workflow.Now(ctx), timeoutSec: timeoutSec, turn: turn}
						toolResult.Content = fmt.Sprintf("Started in background as operation %s. The result will arrive automatically as a follow-up message; use kill_operation to cancel it.", operationID)
					} else if err := startTool(); err != nil {
						return result, err
					} else if err := startMCP(); err != nil {
						return result, err
					} else {
						// Wall latency from the workflow clock covers scheduling, retries
						// and execution — the honest end-to-end cost of the operation.
						toolStarted := workflow.Now(ctx)
						if err := workflow.ExecuteActivity(toolCtx, ActivityRunTool, ToolRequest{MatrixThread: input.MatrixHumanThread, RunID: input.RunID, OperationID: operationID, Name: call.Name, Role: input.Role, WorkspacePath: input.WorkspacePath, WorkingFolder: input.WorkingFolder, Project: input.Project, TaskID: input.TaskID, ActorID: input.ActorID, AgentID: input.AgentID, Arguments: call.Args, AllowedTools: input.ToolAllowlist, DeniedTools: input.DenyTools, ReadOnly: input.ReadOnly, Secrets: input.Secrets, Sandbox: input.Sandbox, Filesystem: input.Filesystem, PolicyVersion: input.PolicyVersion, VisionDescribe: input.VisionDescribe}).Get(ctx, &toolResult); err != nil {
							toolBlocked = runtimeActivationBlocked(err)
							toolFailed = !toolBlocked
							failure := toolFailureData(operationID, argumentsHash, call.Name, call.Args, err)
							failure["latency_ms"] = workflow.Now(ctx).Sub(toolStarted).Milliseconds()
							if eventErr := emit(activityCtx, state, "tool.failed", failure); eventErr != nil {
								return result, eventErr
							}
							toolResult.Content = toolFailureMessage(call.Name, err)
						} else {
							completed := map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "output": compactJSON(toolResult.Content, 1000), "latency_ms": workflow.Now(ctx).Sub(toolStarted).Milliseconds()}
							if refs := traceImagesData(toolResult); refs != nil {
								completed["images"] = refs
							}
							if eventErr := emit(activityCtx, state, "tool.completed", completed); eventErr != nil {
								return result, eventErr
							}
						}
					}
				} else {
					rejectionReason := approvalText(approval.Reason)
					if approved {
						rejectionReason = "approved operation arguments did not match the pending operation"
					}
					if err := emit(activityCtx, state, "approval.rejected", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "approver": approval.ActorID, "reason": rejectionReason}); err != nil {
						return result, err
					}
					toolResult.Content = "Approval rejected: " + rejectionReason
					toolBlocked = true
					blockReason := "approval_rejected"
					if approved {
						blockReason = "approval_arguments_mismatch"
					}
					if err := emit(activityCtx, state, "tool.blocked", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "reason": blockReason}); err != nil {
						return result, err
					}
					if isMCP {
						if err := emit(activityCtx, state, "mcp.call.blocked", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "server": mcpServerForTool(call.Name, input.MCPServer), "reason": "approval_rejected"}); err != nil {
							return result, err
						}
					}
				}
				if call.Name == "request_approval" {
					if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name}); err != nil {
						return result, err
					}
				}
			} else if call.Name == "remember" {
				if err := startTool(); err != nil {
					return result, err
				}
				proposition, _ := call.Args["proposition"].(string)
				knowledgeID := fmt.Sprintf("%s/knowledge/%02d", input.RunID, state.sequence+1)
				if proposition == "" {
					toolResult.Content = "proposition is required"
				} else {
					if err := emitKnowledge(activityCtx, state, knowledgeID, proposition, operationID, call.Args); err != nil {
						return result, err
					}
					toolResult.Content = "Knowledge recorded with id " + knowledgeID
				}
				if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "output": compactJSON(toolResult.Content, 300)}); err != nil {
					return result, err
				}
			} else if call.Name == "remember_many" {
				// Bulk knowledge import (the test-map / document learning case): the
				// agent decomposes a document or map into atomic candidates and
				// submits them in one call. Each candidate becomes a normal
				// knowledge.proposed (same chain as remember) — the projection,
				// dedup and hint matcher treat them identically. The summary tells
				// the agent how many landed, so it can answer the user honestly.
				if err := startTool(); err != nil {
					return result, err
				}
				rawItems, _ := call.Args["items"].([]any)
				if len(rawItems) == 0 {
					toolResult.Content = "items is required: an array of {proposition, evidence?} — one atomic fact per item"
				} else if len(rawItems) > 50 {
					toolResult.Content = fmt.Sprintf("too many items (%d): submit at most 50 per call; split the batch", len(rawItems))
				} else {
					recorded, skipped := 0, 0
					for _, item := range rawItems {
						obj, _ := item.(map[string]any)
						proposition, _ := obj["proposition"].(string)
						proposition = strings.TrimSpace(proposition)
						if proposition == "" {
							skipped++
							continue
						}
						args := map[string]any{}
						if evidence, ok := obj["evidence"].([]any); ok {
							args["evidence"] = evidence
						}
						knowledgeID := fmt.Sprintf("%s/knowledge/%02d", input.RunID, state.sequence+1)
						if err := emitKnowledge(activityCtx, state, knowledgeID, proposition, operationID, args); err != nil {
							return result, err
						}
						recorded++
					}
					toolResult.Content = fmt.Sprintf("Recorded %d knowledge items (%d skipped: empty). Proposed items surface in hints as unconfirmed until confirmed.", recorded, skipped)
				}
				if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "output": compactJSON(toolResult.Content, 300)}); err != nil {
					return result, err
				}
			} else if call.Name == "delegate" {
				// Delegation runs a durable child AgentRun with the child agent's own
				// enforced configuration (docs/agent-delegation.md). The child starts
				// without blocking the parent; the result arrives as the tool outcome
				// when the child is awaited (see launchDelegation/awaitDelegation).
				content, deferredLaunch, launchErr := launchDelegation(call, callKey, operationID, argumentsHash, startTool)
				if launchErr != nil {
					return result, launchErr
				}
				if deferredLaunch {
					deferred = true
				} else {
					toolResult.Content = content
				}
			} else if call.Name == "plan" {
				// A plan runs its whole DAG inside this call (docs/agent-delegation.md,
				// plans); the summary text is the tool outcome.
				content, _, planErr := executePlan(call, operationID, argumentsHash, startTool, turn)
				if planErr != nil {
					return result, planErr
				}
				toolResult.Content = content
			} else {
				if autoApproved {
					description, _ := approvalOperation(operationID, call.Name, call.Args, input.Role == "reviewer" || input.Role == "qa")
					operation := description["operation"].(map[string]any)
					if err := emit(activityCtx, state, "approval.auto_granted", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "operation": operation, "risk": description["risk"], "redaction": description["redaction"], "policy_id": "sandbox.workspace.v1", "approver": "kernel-policy", "workspace_path": input.WorkspacePath}); err != nil {
						return result, err
					}
				}
				startedBackground := false
				if bgFlag, _ := call.Args["background"].(bool); call.Name == "run_command" && bgFlag {
					// Async operation (docs/agent-async-operations.md): start the
					// RunTool activity and return immediately — the synthetic
					// result tells the model the operation id; the future stays
					// in the registry until its completion notification. The
					// tool.started row stays open in the trace (no completion
					// yet) with the live console attached.
					timeoutSec := 0
					if requested, ok := numericArg(call.Args["timeout_sec"]); ok && requested > 0 {
						timeoutSec = int(requested)
					}
					// Detached budget (docs/agent-async-operations.md): background
					// default 900s / ceiling 1h — the sandbox clamps the real command,
					// this clamp keeps the activity window and the tool's reported
					// timeout honest when the model passes a huge timeout_sec.
					timeoutSec = sandbox.CommandTimeoutBackground(timeoutSec)
					bgCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
						StartToCloseTimeout:    time.Duration(timeoutSec)*time.Second + 10*time.Minute,
						ScheduleToCloseTimeout: time.Duration(timeoutSec)*time.Second + 15*time.Minute,
						HeartbeatTimeout:       90 * time.Second,
						// Retries ARE the worker-restart recovery
						// (docs/agent-async-operations.md): attempt 1 starts the
						// detached install/build, every later attempt attaches to
						// the existing process via RunTool's attach path — the
						// command is never re-executed.
						RetryPolicy: backgroundActivityRetryPolicy(),
					})
					future := workflow.ExecuteActivity(bgCtx, ActivityRunTool, ToolRequest{MatrixThread: input.MatrixHumanThread, RunID: input.RunID, OperationID: operationID, Name: call.Name, Role: input.Role, WorkspacePath: input.WorkspacePath, WorkingFolder: input.WorkingFolder, Project: input.Project, TaskID: input.TaskID, ActorID: input.ActorID, AgentID: input.AgentID, Arguments: call.Args, AllowedTools: input.ToolAllowlist, DeniedTools: input.DenyTools, ReadOnly: input.ReadOnly, Secrets: input.Secrets, Sandbox: input.Sandbox, Filesystem: input.Filesystem, PolicyVersion: input.PolicyVersion, VisionDescribe: input.VisionDescribe})
					if err := startTool(); err != nil {
						return result, err
					}
					commandPreview := compactJSON(call.Args["command"], 120)
					background[operationID] = &backgroundOp{future: future, command: commandPreview, started: workflow.Now(ctx), timeoutSec: timeoutSec, turn: turn}
					toolResult.Content = fmt.Sprintf("Started in background as operation %s. Do not wait idle: continue with other work, and the result (exit code + output tail) will arrive automatically as a follow-up message. The operation times out after %d s. Use kill_operation to cancel it.", operationID, timeoutSec)
					startedBackground = true
				}
				if !startedBackground {
					if err := startTool(); err != nil {
						return result, err
					}
					if err := startMCP(); err != nil {
						return result, err
					}
					// Same wall-clock semantics as the approval path: scheduling,
					// retries and execution in one number.
					toolStarted := workflow.Now(ctx)
					if err := workflow.ExecuteActivity(toolCtx, ActivityRunTool, ToolRequest{MatrixThread: input.MatrixHumanThread, RunID: input.RunID, OperationID: operationID, Name: call.Name, Role: input.Role, WorkspacePath: input.WorkspacePath, WorkingFolder: input.WorkingFolder, Project: input.Project, TaskID: input.TaskID, ActorID: input.ActorID, AgentID: input.AgentID, Arguments: call.Args, AllowedTools: input.ToolAllowlist, DeniedTools: input.DenyTools, ReadOnly: input.ReadOnly, Secrets: input.Secrets, Sandbox: input.Sandbox, Filesystem: input.Filesystem, PolicyVersion: input.PolicyVersion, VisionDescribe: input.VisionDescribe}).Get(ctx, &toolResult); err != nil {
						toolFailed = true
						activationErrorClass = runtimeActivationErrorClass(err)
						activationDiagnostic = boundedFailureDetail(err)
						failure := toolFailureData(operationID, argumentsHash, call.Name, call.Args, err)
						failure["latency_ms"] = workflow.Now(ctx).Sub(toolStarted).Milliseconds()
						if eventErr := emit(activityCtx, state, "tool.failed", failure); eventErr != nil {
							return result, eventErr
						}
						toolResult.Content = toolFailureMessage(call.Name, err)
					} else {
						activationDiagnostic = redactProse(toolResult.Content)
						if toolResult.ExitCode != nil && *toolResult.ExitCode != 0 {
							toolFailed = true
							activationErrorClass = fmt.Sprintf("process_exit_%d", *toolResult.ExitCode)
							if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "error_type": "process_exit", "exit_code": *toolResult.ExitCode, "effect": map[bool]string{true: "none", false: "uncertain"}[isReadOnlyCall(call.Name, call.Args)]}); err != nil {
								return result, err
							}
						}
						completed := map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "latency_ms": workflow.Now(ctx).Sub(toolStarted).Milliseconds()}
						// Exit code makes tool completion a first-class trajectory fact:
						// a command exiting non-zero is a failed attempt even though the
						// tool activity itself succeeded.
						if toolResult.ExitCode != nil {
							completed["exit_code"] = *toolResult.ExitCode
						}
						// Truncated output for trace visibility.
						if toolResult.Content != "" {
							completed["output"] = compactJSON(toolResult.Content, 1000)
						}
						// Persisted originals of vision blocks (traceimages.go): the
						// human trace renders them as thumbnails — in describe-only
						// mode this is the only place the original survives.
						if len(toolResult.TraceImages) > 0 {
							completed["images"] = toolResult.TraceImages
						}
						if eventErr := emit(activityCtx, state, "tool.completed", completed); eventErr != nil {
							return result, eventErr
						}
						if proposal := executionObservationProposal(input, call, toolResult); proposal != nil {
							if err := emitExecutionObservation(activityCtx, state, proposal, operationID, argumentsHash); err != nil {
								return result, err
							}
						}
					}
				}
			}
			if !deferred {
				// Deferred delegate calls skip the per-call tail: their tool message,
				// executed entry and completion events land at await time instead.
				if isMCP && !toolBlocked {
					server := mcpServerForTool(call.Name, input.MCPServer)
					firstServerCall := server != "" && !activatedMCP[server]
					if server != "" {
						activatedMCP[server] = true
					}
					if toolFailed || (toolResult.ExitCode != nil && *toolResult.ExitCode != 0) {
						turnActivations = append(turnActivations, runtimeActivation{Trigger: "tool.failed", Tool: call.Name, MCPServer: server, ToolResult: activationDiagnostic, ErrorClass: activationErrorClass, SourceID: operationID})
					} else if firstServerCall {
						turnActivations = append(turnActivations, runtimeActivation{Trigger: "mcp.first_call", Tool: call.Name, MCPServer: server, ToolResult: boundedActivationText(toolResult.Content), SourceID: operationID})
					}
					eventType := "mcp.call.completed"
					data := map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": call.Name, "server": mcpServerForTool(call.Name, input.MCPServer)}
					if toolFailed {
						eventType = "mcp.call.failed"
						data["error_type"] = "activity_failed"
						data["outcome"] = "uncertain"
					} else {
						// Result is content-addressed, never stored raw: the ref plus byte
						// count let operators correlate the exact MCP payload without
						// copying tool output into the event stream.
						data["result_ref"] = resultContentRef(toolResult.Content)
						data["result_bytes"] = len(toolResult.Content)
					}
					if err := emit(activityCtx, state, eventType, data); err != nil {
						return result, err
					}
				}
				if !isMCP && !toolBlocked && (toolFailed || (toolResult.ExitCode != nil && *toolResult.ExitCode != 0)) {
					turnActivations = append(turnActivations, runtimeActivation{Trigger: "tool.failed", Tool: call.Name, ToolResult: activationDiagnostic, ErrorClass: activationErrorClass, SourceID: operationID})
				}
				messages = append(messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: boundedToolOutput(toolResult.Content, state.budget().ToolOutputMaxBytes, state.budget().ToolOutputTailBytes)})
				turnImages = append(turnImages, toolResult.Images...)
				for _, evidence := range toolResult.Evidence {
					if err := emit(activityCtx, state, "evidence.observed", map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool_call_id": call.ID, "ref": evidence.Ref, "type": evidence.Type}); err != nil {
						return result, err
					}
				}
				executed[callKey] = executedCall{operationID: operationID, result: toolResult}
			}
		}
		// Parallel delegation: await every child still in flight before the turn
		// closes so each delegate outcome lands in the turn that issued it.
		for _, pending := range inflight {
			if err := awaitDelegation(pending); err != nil {
				return result, err
			}
		}
		// Vision injection point: all tool replies of the turn (delegated ones
		// included) have landed, so the image blocks ride one trailing user
		// message — inserting them between tool messages would break the
		// tool-replies-must-stay-contiguous contract of the API.
		if len(turnImages) > 0 && input.VisionDisabled {
			// Image handling is switched off for this agent (capability vision=false,
			// docs/harness-settings.md): pixels never enter the conversation — the
			// tool results above keep their metadata.
			messages = append(messages, llm.Message{
				Role:    "user",
				Content: fmt.Sprintf("[%d image block(s) produced by this turn's tool calls were dropped: image handling is disabled for this agent; the tool results above carry their metadata]", len(turnImages)),
			})
		} else if len(turnImages) > 0 {
			messages = append(messages, llm.Message{
				Role:    "user",
				Content: "Image(s) produced by this turn's tool calls are attached below as vision blocks; their metadata is in the tool results above.",
				Images:  turnImages,
			})
			// Vision keep-window accounting (docs/harness-settings.md): each
			// evicted screenshot flips its message once and the provider
			// re-writes the prompt cache from that point — journal the cost so
			// image-heavy agents (design reviews) can size their window.
			if evicted, cacheBytes := visionWindowCost(messages, input.VisionKeepImages); evicted > 0 {
				if err := emit(activityCtx, state, "context.vision_evicted", map[string]any{"turn": turn, "evicted_images": evicted, "cache_rewritten_bytes": cacheBytes, "keep_images": input.VisionKeepImages}); err != nil {
					return result, err
				}
			}
		}
		if err := activateRuntimeCandidates(turnActivations, turn); err != nil {
			return result, err
		}
		if err := emit(activityCtx, state, "turn.completed", map[string]any{"turn": turn, "tool_calls": toolCallsRequested, "behavior_monitor": input.BehaviorMonitor}); err != nil {
			return result, err
		}
		// Acceptance gate (docs/agent-delegation.md): a reviewer run ends with
		// its verdict — submit_review was the deliverable, not a final message,
		// so the normal loop must not continue into another turn.
		if reviewSubmitted {
			// A reviewer completing with background children still running: wait
			// them out like any other completion boundary — the verdict stands,
			// the outcomes are journaled and their spend joins the subtree.
			for len(backgroundDelegations) > 0 {
				if _, _, err := awaitBackgroundDelegations(ctx, activityCtx, state, &messages, &backgroundDelegations, &subtree, input.Project); err != nil {
					return result, err
				}
			}
			result.Status = "completed"
			result.Answer = strings.TrimSpace(reviewVerdict.Summary)
			if result.Answer == "" {
				if reviewVerdict.Verdict == "rework" {
					rejected := make([]string, 0, len(reviewVerdict.Feedback))
					for _, reviewed := range input.ReviewOf {
						if _, ok := reviewVerdict.Feedback[reviewed]; ok {
							rejected = append(rejected, reviewed)
						}
					}
					result.Answer = "Rework requested for: " + strings.Join(rejected, ", ")
				} else {
					result.Answer = "Accepted: the reviewed tasks passed the review."
				}
			}
			result.ReviewVerdict = reviewVerdict
			// The verdict turn's usage is already in usedTokens (added before tool
			// execution); add the subtree so reviewer runs report honest totals.
			result.TotalTokens = usedTokens + subtree.tokens
			result.CostUSD = usedCostUSD + subtree.costUSD
			completedData := runCompletedTotals(turn, result.TotalTokens, result.CostUSD)
			completedData["review_verdict"] = reviewVerdict.Verdict
			if err := emit(activityCtx, state, "run.completed", completedData); err != nil {
				return result, err
			}
			if modelGate == 1 && gateMemoryMB > 0 {
				_ = workflow.ExecuteActivity(renewCtx0(activityCtx), ActivityModelGateBudget, ModelGateBudgetInput{Op: "release", RunID: input.RunID, MemoryMB: gateMemoryMB, QuotaMB: input.MemoryBudgetMB, QuotaRuns: input.MaxConcurrentRuns, ScratchKey: gateScratchKey}).Get(ctx, nil)
			}
			if err := emitAgentSummary(activityCtx, state, result.Answer, frames, turn); err != nil {
				return result, err
			}
			publishAnswerPresentations(ctx, activityCtx, &input, result.Answer)
			startKnowledgeExtraction(ctx, activityCtx, state, input)
			return result, nil
		}
	}
	// Background delegations (v1, docs/agent-delegation.md): the run never
	// strands a running child at a completion boundary. Natural completion
	// reopens turns above; the post-loop boundary (forced finale, turn-limit
	// continuation, note dropping) waits the children out — every outcome
	// lands in the journal and its report rides into the finale conversation,
	// no further per-child model turns.
	for len(backgroundDelegations) > 0 {
		if _, _, err := awaitBackgroundDelegations(ctx, activityCtx, state, &messages, &backgroundDelegations, &subtree, input.Project); err != nil {
			return result, err
		}
	}
	// Notes that arrived after the last drainable point (while the final turn's
	// tools were running, or after a policy stop) can no longer reach the model:
	// they are journaled as run.note_dropped instead of vanishing silently.
	if err := dropUserNotes(ctx, activityCtx, state, input.MaxTurns); err != nil {
		return result, err
	}
	// Auto-continuation (agent config turn_limit_restarts): a run that spent
	// its whole turn budget on progress (not a policy stop, not a mid-work
	// answer) restarts as a CHILD run with a fresh full turn budget and the
	// conversation tail as its prior-tail block — 100 turns regularly fall
	// short on large tasks, and a model that forgets to delegate should not
	// strand the task. The chain is finite (the config count) and each child
	// carries RestartAttempt+1, so the trace shows run.restarted between the
	// attempts. Here forcedFinaleReason is still empty for the pure turn-budget
	// case (policy stops carry their own reason string and never restart —
	// the resource is gone, a child would inherit the same exhausted budget).
	if forcedFinaleReason == "" && input.TurnLimitRestarts > 0 {
		child, spawnErr := startTurnLimitContinuation(ctx, activityCtx, state, input, &messages, result)
		if spawnErr != nil {
			return result, spawnErr
		}
		if child != nil {
			// The continuation's outcome IS this run's outcome: the human reads
			// one chain whose terminal status is honest (completed, or turn_limit
			// again when the whole chain ran dry). Totals sum honestly.
			child.TotalTokens += result.TotalTokens
			child.CostUSD += result.CostUSD
			child.Turns += result.Turns
			// Mirror the outcome into THIS run's journal as well: the workspace
			// row is only reconciled lazily from the workflow result, so without
			// a terminal event here every journal consumer (the runs list, the
			// chat stream's done signal, the dashboards) keeps this attempt
			// «running» forever.
			if err := emitChainOutcome(activityCtx, state, *child); err != nil {
				return result, err
			}
			// The parent's sandbox slot hands back NOW: the continuation child
			// claims its own, and the parent's entry would otherwise sit on the
			// gate ledger until the TTL expires it — a multi-GB ghost holding
			// capacity for up to half an hour of every chain.
			if modelGate == 1 && gateMemoryMB > 0 {
				_ = workflow.ExecuteActivity(renewCtx0(activityCtx), ActivityModelGateBudget, ModelGateBudgetInput{Op: "release", RunID: input.RunID, MemoryMB: gateMemoryMB, QuotaMB: input.MemoryBudgetMB, QuotaRuns: input.MaxConcurrentRuns, ScratchKey: gateScratchKey}).Get(ctx, nil)
			}
			return *child, nil
		}
	}
	// Deterministic finale: the model spent every turn on tool calls, or a policy
	// limit (time/tokens/budget) stopped the loop. One more model call without
	// tools must turn the accumulated conversation into a final answer, so a
	// limited run still produces a handoff instead of silence. The status stays
	// honest (turn_limit / time_limit / token_limit / budget_limit); events
	// record that the answer came from a forced finale and why.
	//
	// Background operations first (docs/agent-async-operations.md): a finale
	// must not strand detached commands mid-install — wait them out (each is
	// bounded by its own timeout_sec) and journal the outcomes. No further
	// model turns: the finale answer stands, the events carry the outcomes.
	if len(background) > 0 {
		if _, _, err := awaitBackgroundOps(ctx, activityCtx, state, &messages, background); err != nil {
			return result, err
		}
	}
	if forcedFinaleReason == "" {
		forcedFinaleReason = "turn_limit"
	}
	finaleStatus := map[string]string{
		policyStopTime:   "time_limit",
		policyStopTokens: "token_limit",
		policyStopBudget: "budget_limit",
	}[forcedFinaleReason]
	if finaleStatus == "" {
		finaleStatus = "turn_limit"
	}
	result.Status = finaleStatus
	finaleTurn := input.MaxTurns + 1
	result.Turns = finaleTurn
	if state.frame != "" {
		state.parentFrame = state.frame
	}
	state.frame = fmt.Sprintf("%s/turn/%02d", input.RunID, finaleTurn)
	frames = append(frames, state.frame)
	if err := emit(activityCtx, state, "turn.started", map[string]any{"turn": finaleTurn, "forced_finale": true, "reason": finaleStatus}); err != nil {
		return result, err
	}
	finaleInstruction := map[string]string{
		"time_limit":   "The run's time budget is exhausted and no tools are available. Produce the final answer to the request now, based strictly on the conversation and tool results so far.",
		"token_limit":  "The run's token budget is exhausted and no tools are available. Produce the final answer to the request now, based strictly on the conversation and tool results so far.",
		"budget_limit": "The run's cost budget is exhausted and no tools are available. Produce the final answer to the request now, based strictly on the conversation and tool results so far.",
	}[finaleStatus]
	if finaleInstruction == "" {
		finaleInstruction = "The turn budget is exhausted and no tools are available. Produce the final answer to the request now, based strictly on the conversation and tool results so far."
	}
	finaleMessages := append(slices.Clone(messages), llm.Message{Role: "system", Content: finaleInstruction})
	if err := emit(activityCtx, state, "model.started", map[string]any{"turn": finaleTurn, "forced_finale": true, "reason": finaleStatus, "model": input.Model}); err != nil {
		return result, err
	}
	var finale llm.Completion
	// Same ceiling and retry shape as the per-turn model call: the forced
	// finale can be as long a generation as any other turn, and deserves the
	// same frozen-host recovery (fresh Temporal attempt after the machine
	// wakes up instead of a dead run).
	modelCtx := workflow.ActivityOptions{StartToCloseTimeout: ModelCallActivityTimeout, HeartbeatTimeout: 90 * time.Second, ScheduleToCloseTimeout: ModelCallActivityTimeout*3 + 5*time.Minute, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 30 * time.Second, MaximumAttempts: 3}}
	finaleStarted := workflow.Now(ctx)
	if err := executeModelWithNudge(ctx, activityCtx, state, modelCtx, ModelRequest{Model: input.Model, ProviderID: input.ProviderID, Messages: finaleMessages, RunID: input.RunID, Turn: finaleTurn, Project: input.Project, PromptCacheKey: input.TaskID}, finaleTurn, &finale); err != nil {
		failure := modelFailureData(err, workflow.Now(ctx).Sub(finaleStarted), finaleTurn, input.Model)
		failure["forced_finale"] = true
		if eventErr := emit(activityCtx, state, "model.failed", failure); eventErr != nil {
			return result, eventErr
		}
		runFailure := maps.Clone(failure)
		runFailure["error_type"] = "finale_model_call_failed"
		if eventErr := emit(activityCtx, state, "run.failed", runFailure); eventErr != nil {
			return result, eventErr
		}
		result.Status = "failed"
		return result, err
	}
	finaleData := map[string]any{"turn": finaleTurn, "forced_finale": true, "model": input.Model, "tool_call_count": len(finale.ToolCalls), "finish_reason": finale.Finish, "total_tokens": finale.Usage.TotalTokens}
	maps.Copy(finaleData, modelObservability(finale))
	if err := emit(activityCtx, state, "model.completed", finaleData); err != nil {
		return result, err
	}
	if finale.Content != "" {
		result.Answer = finale.Content
	}
	// The finale is the last chance: a reasoning model can still answer with
	// reasoning only. One explicit retry demanding plain text; if it is empty
	// again, the run FAILS with an honest error instead of completing with an
	// empty answer that reads as success after 15 turns of work.
	if strings.TrimSpace(result.Answer) == "" {
		finaleMessages = append(finaleMessages, llm.Message{Role: "system", Content: "Your reply was empty. Produce the final answer now as plain text — this is the last attempt; an empty reply fails the run."})
		if err := emit(activityCtx, state, "model.started", map[string]any{"turn": finaleTurn, "forced_finale": true, "empty_answer_retry": true, "model": input.Model}); err != nil {
			return result, err
		}
		var finaleRetry llm.Completion
		if retryErr := executeModelWithNudge(ctx, activityCtx, state, modelCtx, ModelRequest{Model: input.Model, ProviderID: input.ProviderID, Messages: finaleMessages, RunID: input.RunID, Turn: finaleTurn, Project: input.Project, PromptCacheKey: input.TaskID}, finaleTurn, &finaleRetry); retryErr != nil {
			if eventErr := emit(activityCtx, state, "model.failed", map[string]any{"turn": finaleTurn, "empty_answer_retry": true, "error_type": "activity_failed", "error": boundedFailureDetail(retryErr)}); eventErr != nil {
				return result, eventErr
			}
		} else {
			finale = finaleRetry
			if finale.Content != "" {
				result.Answer = finale.Content
			}
		}
		if strings.TrimSpace(result.Answer) == "" {
			result.Status = "failed"
			if eventErr := emit(activityCtx, state, "run.failed", map[string]any{"turn": finaleTurn, "error_type": "empty_final_answer", "error": "the model produced no answer text (reasoning only) on the finale and its retry"}); eventErr != nil {
				return result, eventErr
			}
			return result, nil
		}
	}
	if err := emit(activityCtx, state, "turn.completed", map[string]any{"turn": finaleTurn, "forced_finale": true, "tool_calls": len(finale.ToolCalls)}); err != nil {
		return result, err
	}
	result.TotalTokens = usedTokens + finale.Usage.TotalTokens + subtree.tokens
	result.CostUSD = usedCostUSD + modelCallCostUSD(input, finale.Usage) + subtree.costUSD
	runData := map[string]any{"status": finaleStatus, "turns": finaleTurn, "forced_finale": true, "reason": finaleStatus,
		"total_tokens": result.TotalTokens, "cost_usd": result.CostUSD}
	if result.Answer != "" {
		runData["final_answer"] = true
	}
	if err := emit(activityCtx, state, "run.completed", runData); err != nil {
		return result, err
	}
	// The run is done: its sandbox memory requirement leaves the host ledger
	// (the TTL expiry is the safety net, not the primary path).
	if modelGate == 1 && gateMemoryMB > 0 {
		_ = workflow.ExecuteActivity(renewCtx0(activityCtx), ActivityModelGateBudget, ModelGateBudgetInput{Op: "release", RunID: input.RunID, MemoryMB: gateMemoryMB, QuotaMB: input.MemoryBudgetMB, QuotaRuns: input.MaxConcurrentRuns, ScratchKey: gateScratchKey}).Get(ctx, nil)
	}
	if result.Answer != "" {
		if err := emitAgentSummary(activityCtx, state, result.Answer, frames, finaleTurn); err != nil {
			return result, err
		}
		publishAnswerPresentations(ctx, activityCtx, &input, result.Answer)
	}
	startKnowledgeExtraction(ctx, activityCtx, state, input)
	return result, nil
}

/** The activity options of the memory-budget ledger calls (renew/release):
 *  cheap, single-attempt, never failing the run — the TTL expiry is the
 *  safety net for a lost call. */
func renewCtx0(activityCtx workflow.Context) workflow.Context {
	return workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 15 * time.Second, ScheduleToCloseTimeout: 20 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
}

// startTurnLimitContinuation spawns the continuation child run for the
// turn_limit auto-restart (RunInput.TurnLimitRestarts) and WAITS for its
// result — the parent's outcome becomes the child's, so the run list shows
// one chain ending in an honest final status. nil (with a nil error) means
// the continuation could not start: the caller finishes the run with its own
// turn_limit result (already honest), the spawn failure is journaled.
func startTurnLimitContinuation(ctx workflow.Context, activityCtx workflow.Context, state *eventState, input RunInput, messages *[]llm.Message, result RunResult) (*RunResult, error) {
	attempt := input.RestartAttempt + 1
	childRunID := fmt.Sprintf("%s-r%d", input.RunID, attempt)
	child := input
	child.RunID = childRunID
	child.RestartAttempt = attempt
	child.TurnLimitRestarts = input.TurnLimitRestarts - 1
	child.Prompt = continuationPrompt(input, attempt)
	child.PriorTail = conversationTail(*messages, continuationTailBudget)
	// The continuation is NOT a delegation: same depth, same org position, and
	// the child inherits everything else verbatim (model, provider pin,
	// sandbox, secrets, skills, budgets) — the config switch belongs to the
	// agent definition, so both attempts run the same configuration.
	child.ParentRunID = input.RunID
	child.ParentFrameID = state.frame
	child.ParentEventID = state.previousEventID
	if err := emit(activityCtx, state, "run.restarted", map[string]any{
		"attempt": attempt, "child_run_id": childRunID,
		"turns_spent": result.Turns, "remaining_restarts": child.TurnLimitRestarts,
		"tail_chars": len(child.PriorTail),
	}); err != nil {
		return nil, err
	}
	// Same shape as the delegation launch: the child's durable workflow id,
	// the parent waits on the child's result. Default ParentClosePolicy would
	// terminate the child if the parent ever died before it — ABANDON keeps
	// the continuation alive as an independent run instead.
	childCtx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{
		WorkflowID:        WorkflowID(input.SourceID, input.Project, childRunID),
		ParentClosePolicy: enums.PARENT_CLOSE_POLICY_ABANDON,
	})
	childFuture := workflow.ExecuteChildWorkflow(childCtx, "AgentRun", child)
	var childExec workflow.Execution
	if startErr := childFuture.GetChildWorkflowExecution().Get(ctx, &childExec); startErr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err := emit(activityCtx, state, "run.restart_failed", map[string]any{
			"attempt": attempt, "child_run_id": childRunID, "error": boundedFailureDetail(startErr),
		}); err != nil {
			return nil, err
		}
		return nil, nil // finish honestly with the parent's own turn_limit
	}
	var childResult RunResult
	if err := childFuture.Get(ctx, &childResult); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// A crashed continuation fails the chain honestly: the parent reports
		// the child's failure instead of pretending the task completed.
		result.Status = "failed"
		result.Answer = "The continuation run " + childRunID + " failed: " + boundedFailureDetail(err)
		return &result, nil
	}
	return &childResult, nil
}

// continuationTailBudget caps the prior-tail block handed to the continuation
// run: enough of the conversation's last exchanges to resume precisely, not
// enough to double the token bill of a fresh attempt.
const continuationTailBudget = 4000

// continuationPrompt builds the continuation run's opening prompt: the
// original request plus an explicit resume instruction — the model must
// continue the interrupted work, not restart it from scratch.
func continuationPrompt(input RunInput, attempt int) string {
	var b strings.Builder
	b.WriteString("[Auto-continuation ")
	b.WriteString(strconv.Itoa(attempt))
	b.WriteString("] The previous attempt of this task spent its whole turn budget on progress and was interrupted mid-work. Your system context carries the tail of that attempt — read it, verify the current state of the work where needed, and CONTINUE from where it stopped. Do not redo completed work; finish the task and deliver the final answer.\n\nOriginal task:\n")
	b.WriteString(truncate(input.Prompt, 4000))
	return b.String()
}

// conversationTail renders the tail of the run's own conversation into a
// compact system block for the continuation run: newest-first budget filling
// (assistant answers and tool results, each clipped), oldest entries drop
// first. Empty when there is nothing worth carrying over.
func conversationTail(messages []llm.Message, budget int) string {
	var parts []string
	used := 0
	for i := len(messages) - 1; i >= 0 && used < budget; i-- {
		m := messages[i]
		role := ""
		switch m.Role {
		case "assistant":
			role = "assistant"
		case "tool":
			role = "tool result"
		case "user":
			role = "task"
		default:
			continue // system blocks stay private to the old attempt
		}
		text := strings.TrimSpace(m.Content)
		if text == "" {
			continue
		}
		clip := 600
		if role == "tool result" {
			clip = 400
		}
		if len(text) > clip {
			text = text[:clip] + "…"
		}
		part := role + ": " + strings.ReplaceAll(text, "\n", " ")
		if used+len(part) > budget {
			part = part[:budget-used] + "…"
		}
		parts = append([]string{part}, parts...)
		used += len(part)
	}
	return strings.Join(parts, "\n")
}

// runTitleAndHints resolves the two startup side quests of a root run — the
// human title and the prior-knowledge hints — and journals them. It emits
// run.started (the title rides its data) and returns the rendered hint block
// for the system prompt ("" when hints are skipped or unavailable).
//
// Replay safety (docs/failure-model.md): titleParallel selects the schedule
// order, gated by GetVersion("run-title-parallel"). Version 1 schedules the
// hintQuerySignal counts the retrieval-bearing words of a query: words of 4+
// letters minus a tiny conversation-glue stoplist. «Продолжай», «исправил»,
// «давай» carry no search signal — they were the mechanism behind priming
// hints on old conversations returning unrelated knowledge.
func hintQuerySignal(text string) int {
	stop := map[string]bool{
		"продолжай": true, "продолжить": true, "исправил": true, "исправлено": true,
		"исправляй": true, "давай": true, "сделай": true, "сделал": true,
		"работает": true, "опять": true, "снова": true, "спасибо": true,
		"окей": true, "плиз": true, "пожалуйста": true, "сейчас": true,
		"нифига": true, "ничего": true, "нечего": true,
		"continue": true, "please": true, "fixed": true, "done": true, "still": true,
	}
	n := 0
	word := strings.Builder{}
	flush := func() {
		w := strings.ToLower(word.String())
		word.Reset()
		if len([]rune(w)) >= 4 && !stop[w] {
			n++
		}
	}
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			word.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return n
}

// buildHintQuery resolves the retrieval text for prior-knowledge hints. The
// user's phrase is primary — but on conversation follow-ups it is often pure
// glue («Продолжай», «Исправил»), and matching knowledge on glue words is
// exactly the «бесполезные подсказки» noise. When the phrase carries no
// signal, the TASK TITLE — the conversation's actual subject — becomes the
// query (the phrase still rides along: extra tokens cannot hide the
// discriminative ones). When even the title carries no signal, the query is
// empty: the caller skips the retrieval instead of matching on noise.
func buildHintQuery(input RunInput) string {
	phrase := strings.TrimSpace(input.HintQuery)
	if phrase == "" {
		phrase = strings.TrimSpace(input.Prompt)
	}
	title := strings.TrimSpace(input.Title)
	// Threshold 1: the failure phrases carry ZERO signal tokens, while even
	// one strong word («исправь авторизацию» → авторизацию) is a valid
	// retrieval key. The IDF-style discriminative filter inside the hint
	// engine handles the rest.
	if hintQuerySignal(phrase) >= 1 {
		return boundedHintQuery(phrase, 4000)
	}
	if hintQuerySignal(title) >= 1 {
		if phrase != "" {
			return boundedHintQuery(title+". "+phrase, 4000)
		}
		return boundedHintQuery(title, 4000)
	}
	return ""
}

// GenerateTitle and KnowledgeHints activities together when BOTH are needed;
// their results are applied in the same order as the sequential path and
// run.started is still emitted after both complete, so only the schedule order
// differs from the recorded history. Any other version (replays of histories
// recorded before the gate) issues the original sequence: title activity →
// run.started → hints activity. When only one of the two applies, the
// sequential path runs as before — there is nothing to overlap.
func runTitleAndHints(ctx workflow.Context, activityCtx workflow.Context, state *eventState, input RunInput, started map[string]any, titleParallel workflow.Version) (string, []string, error) {
	title := cleanTitle(input.Title)
	needTitle := input.ParentRunID == "" && title == ""
	// A team program run has no model turns at the root, so prior-knowledge
	// hints would never be consumed (docs/agent-teams.md §9).
	hintQuery := buildHintQuery(input)
	// A signal-free query («Продолжай» on an old conversation, and even the
	// task title carrying nothing) means retrieval would match on noise: the
	// priming hints are skipped entirely — none at all beats unrelated ones.
	needHints := input.Team == nil && !input.SkipKnowledge && hintQuery != ""
	// Hint selection measured 2–10s on a large corpus and delegated children
	// start in fan-out: the old 20s/20s budget blew the attempt AND the manual
	// retry, leaving every child with memory.read.failed («Ошибка чтения
	// памяти»). Version-gated so replayed histories keep their command
	// attributes; new runs get the roomy budget.
	hintsStartToClose, hintsScheduleToClose := 20*time.Second, 20*time.Second
	if workflow.GetVersion(ctx, "hints-timeout-budget", workflow.DefaultVersion, 1) == 1 {
		hintsStartToClose, hintsScheduleToClose = 60*time.Second, 2*time.Minute
	}
	hintsCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: hintsStartToClose, ScheduleToCloseTimeout: hintsScheduleToClose, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	var titleFuture workflow.Future
	var hintsFuture workflow.Future
	if titleParallel == 1 && needTitle && needHints {
		titleCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 20 * time.Second, ScheduleToCloseTimeout: 25 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
		titleFuture = workflow.ExecuteActivity(titleCtx, ActivityGenerateTitle, TitleRequest{Prompt: input.Prompt})
		hintsFuture = workflow.ExecuteActivity(hintsCtx, ActivityKnowledgeHints, HintRequest{Project: input.Project, RunID: input.RunID, TaskID: input.TaskID, ActorID: input.ActorID, Query: hintQuery, Skills: input.Skills, TeamRoot: input.TeamRootRunID, Trigger: "task.priming"})
	}
	if input.ParentRunID == "" {
		// Root runs get a short human title for the Runs list; delegated child
		// runs are shown inside their parent. Ladder: the task's own title
		// (deterministic, no model) → one minimal model call over the prompt →
		// heuristic first line of the prompt. Best effort only: on total failure
		// the UI falls back to the agent name, so this must not fail the run.
		if title == "" {
			var modelTitle string
			var err error
			if titleFuture != nil {
				err = titleFuture.Get(ctx, &modelTitle)
			} else {
				titleCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 20 * time.Second, ScheduleToCloseTimeout: 25 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
				err = workflow.ExecuteActivity(titleCtx, ActivityGenerateTitle, TitleRequest{Prompt: input.Prompt}).Get(ctx, &modelTitle)
			}
			if err == nil {
				title = strings.TrimSpace(modelTitle)
			}
		}
		if title == "" {
			title = HeuristicTitle(input.Prompt)
		}
		if title != "" {
			started["title"] = title
		}
	}
	if err := emit(activityCtx, state, "run.started", started); err != nil {
		return "", nil, err
	}
	var priorHints []Hint
	var hintBlock string
	var issuedIDs []string
	if needHints {
		var hintsErr error
		if hintsFuture != nil {
			hintsErr = hintsFuture.Get(ctx, &priorHints)
		} else {
			hintsErr = workflow.ExecuteActivity(hintsCtx, ActivityKnowledgeHints, HintRequest{Project: input.Project, RunID: input.RunID, TaskID: input.TaskID, ActorID: input.ActorID, Query: hintQuery, Skills: input.Skills, TeamRoot: input.TeamRootRunID, Trigger: "task.priming"}).Get(ctx, &priorHints)
		}
		if hintsErr != nil {
			// The common miss is the boot-order race (kernel up, journal still
			// projecting) — one short retry closes most of it without delaying
			// a healthy start. A second failure is journaled with the cause.
			// The parallel path retries only after the first attempt's future has
			// been resolved, so the recorded command order stays deterministic.
			workflow.Sleep(ctx, 3*time.Second)
			hintsErr = workflow.ExecuteActivity(hintsCtx, ActivityKnowledgeHints, HintRequest{Project: input.Project, RunID: input.RunID, TaskID: input.TaskID, ActorID: input.ActorID, Query: hintQuery, Skills: input.Skills, TeamRoot: input.TeamRootRunID, Trigger: "task.priming"}).Get(ctx, &priorHints)
		}
		if hintsErr != nil {
			// Retrieval is best-effort, but the miss is still part of the trajectory.
			if eventErr := emit(activityCtx, state, "memory.read.failed", map[string]any{"error_type": "activation_unavailable", "detail": boundedFailureDetail(hintsErr)}); eventErr != nil {
				return "", nil, eventErr
			}
		} else {
			// One budgeted block instead of per-hint messages: the model sees a
			// compact cue list with the knowledge_id contract, not a wall of prose.
			rendered := observation.RenderHintBlock(toObservationHints(priorHints), observation.DefaultRenderOptions())
			hintBlock = rendered.Block
			issuedIDs = rendered.KeptIDs
			if err := emit(activityCtx, state, "memory.read", map[string]any{"hint_count": len(priorHints), "primed_hints": rendered.Kept, "primed_tokens": rendered.Tokens, "dropped_hints": rendered.Dropped, "knowledge_ids": rendered.KeptIDs}); err != nil {
				return "", nil, err
			}
		}
	}
	return hintBlock, issuedIDs, nil
}

// delegationWidthLimit is the concurrency cap for one run's plan children:
// the team defaults.parallel_limit clamped to the installation maximum.
func delegationWidthLimit(input *RunInput) int {
	if input.DelegationWidth > 0 && input.DelegationWidth < MaxDelegationWidth {
		return input.DelegationWidth
	}
	return MaxDelegationWidth
}

// normalizeTurnBudget honors an explicitly configured turn budget instead of
// resetting it: unset/negative falls back to the default, oversized budgets
// are clamped to the ceiling. The previous behavior (>24 → 8) silently
// discarded every configured budget above 24 (e.g. team defaults of 40).
func normalizeTurnBudget(n int) int {
	if n <= 0 {
		return DefaultMaxTurns
	}
	if n > MaxTurnsCeiling {
		return MaxTurnsCeiling
	}
	return n
}

func contains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

// withoutTool returns the list without the named tool — used to force-allow the
// injected submit_review verdict tool regardless of the agent's deny list.
func withoutTool(values []string, name string) []string {
	filtered := make([]string, 0, len(values))
	for _, item := range values {
		if item != name {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func eventScope(sourceID, project, runID string) string {
	digest := sha256.Sum256([]byte(sourceID + "\x00" + project + "\x00" + runID))
	return hex.EncodeToString(digest[:16])
}

// EventScope returns a stable source/project/run namespace for event IDs and
// workflow identities used by optional integrations.
func EventScope(sourceID, project, runID string) string { return eventScope(sourceID, project, runID) }

// WorkflowID returns the durable Temporal workflow identity for a run —
// top-level and delegated alike (docs/agent-delegation.md §5).
func WorkflowID(sourceID, project, runID string) string {
	digest := sha256.Sum256([]byte(sourceID + "\x00" + project + "\x00" + runID))
	return fmt.Sprintf("agent-run/%x", digest[:16])
}

func toolFailureMessage(name string, err error) string {
	// Argument-validation failures are rejected before execution: no effect,
	// deterministic, and fixable — tell the model exactly what to correct so a
	// schema slip does not burn the run budget as repeated "uncertain" failures.
	var application *temporal.ApplicationError
	if errors.As(err, &application) && application.Type() == "InvalidToolArguments" {
		return "Tool call rejected before execution, no effect: " + application.Message() + ". Re-issue the call with corrected arguments (run_command expects command as an array of strings; file tools expect workspace-relative paths)."
	}
	if strings.HasPrefix(name, "mcp__") || name == "run_command" || name == "write_file" || name == "edit_file" {
		return "Tool call failed; its effect may be uncertain. Do not repeat a consequential action without checking its status."
	}
	return "Tool failed: " + err.Error()
}

const (
	narrativeMaxBytes  = 4096
	failureDetailBytes = 512
)

// BoundedNarrative produces a bounded display representation of an
// agent-authored narrative: credentials are redacted, inline whitespace
// is collapsed (line structure is preserved — narratives are markdown)
// and the text is truncated to narrativeMaxBytes. The second return
// value reports whether truncation happened.
func BoundedNarrative(value string) (string, bool) {
	clean := redactProse(value)
	if len(clean) > narrativeMaxBytes {
		return clean[:narrativeMaxBytes] + "…", true
	}
	return clean, false
}

// boundedToolOutput keeps one tool result inside the history budget (head
// and tail survive — the closing lines carry the verdict — the middle is
// elided with an explicit notice). Applied where tool output becomes durable
// conversation history — the tool-level result contracts (read_file markers,
// artifact bodies) stay untouched at the activity boundary. The budget is
// harness-pinned per run (docs/harness-settings.md).
func boundedToolOutput(content string, max, tail int) string {
	if len(content) <= max {
		return content
	}
	head := max - tail
	return content[:head] + fmt.Sprintf("\n…[tool output truncated: %d bytes total; showing the first %d and the last %d bytes]…\n", len(content), head, tail) + content[len(content)-tail:]
}

// modelRequestBytes returns the exact serialized activity-input size of a
// model request. Deterministic (struct fields and JSON map-key ordering are
// stable), so it is safe to branch on inside workflow code.
func modelRequestBytes(request ModelRequest) int {
	payload, err := json.Marshal(request)
	if err != nil {
		return 0 // the activity would fail the same marshal with its own error
	}
	return len(payload)
}

// elideRequestImages returns the request with vision blocks stripped from the
// oldest image-bearing messages until the serialized input fits the budget.
// Screenshots accumulate across turns (each rides every later request), and a
// handful of them alone can exceed the scheduler's 2 MiB event-payload limit
// (the 2026-11-08 wedge: four blocks of 1.66 MB base64 over a 0.4 MB text).
// Only the REQUEST copy is touched — the conversation state stays strictly
// append-only — and the cost is one prompt-cache re-write when the elision
// boundary moves. The newest screenshots (the working context) survive; the
// model can re-open any elided one by path with view_image.
func elideRequestImages(request ModelRequest, budget int) ModelRequest {
	if modelRequestBytes(request) <= budget {
		return request
	}
	messages := slices.Clone(request.Messages)
	changed := false
	for i := range messages {
		if len(messages[i].Images) == 0 {
			continue
		}
		count := len(messages[i].Images)
		messages[i].Images = nil
		messages[i].Content += fmt.Sprintf("\n\n[%d screenshot(s) from this message were elided to fit the model request budget; re-open them by path with view_image if you need them]", count)
		changed = true
		if modelRequestBytes(withMessages(request, messages)) <= budget {
			break
		}
	}
	if !changed {
		return request
	}
	request.Messages = messages
	return request
}

func withMessages(request ModelRequest, messages []llm.Message) ModelRequest {
	request.Messages = messages
	return request
}

// evictRequestImages enforces the agent's vision keep-window (RunInput.
// VisionKeepImages, docs/harness-settings.md): at most keep image-bearing
// messages keep their vision blocks in the REQUEST; older ones carry a fixed
// notice instead. The stored conversation stays strictly append-only and each
// message's state flips exactly once (more images only arrive), so the
// provider's prefix cache is invalidated once per evicted screenshot and the
// point of invalidation sits near the end of the prompt — the newest
// screenshots are the working context, the model re-opens older ones by path
// with view_image.
func evictRequestImages(request ModelRequest, keep int) ModelRequest {
	if keep <= 0 {
		return request
	}
	messages := slices.Clone(request.Messages)
	imageIdx := make([]int, 0, keep+1)
	for i, m := range messages {
		if len(m.Images) > 0 {
			imageIdx = append(imageIdx, i)
		}
	}
	if len(imageIdx) <= keep {
		return request
	}
	changed := false
	for _, i := range imageIdx[:len(imageIdx)-keep] {
		count := len(messages[i].Images)
		messages[i].Images = nil
		messages[i].Content += fmt.Sprintf("\n\n[%d screenshot(s) from this message were evicted by the agent's image keep-window; re-open them by path with view_image if you need them]", count)
		changed = true
	}
	if !changed {
		return request
	}
	request.Messages = messages
	return request
}

// visionWindowCost reports what the keep-window would evict from the stored
// conversation and how much provider-side prompt cache THIS turn invalidates:
// each message's eviction state flips exactly once, and the flip point is the
// message that just fell out of the window — everything from it to the end of
// the prompt is re-written once. Pure accounting for the context.vision_evicted
// event — the enforcement itself happens on the request copy
// (evictRequestImages).
func visionWindowCost(messages []llm.Message, keep int) (evictedImages int, cacheRewrittenBytes int) {
	if keep <= 0 {
		return 0, 0
	}
	var imageIdx []int
	for i, m := range messages {
		if len(m.Images) > 0 {
			imageIdx = append(imageIdx, i)
		}
	}
	if len(imageIdx) <= keep {
		return 0, 0
	}
	for _, i := range imageIdx[:len(imageIdx)-keep] {
		evictedImages += len(messages[i].Images)
	}
	flip := imageIdx[len(imageIdx)-keep-1]
	for _, m := range messages[flip:] {
		cacheRewrittenBytes += messageBytes(m)
	}
	return evictedImages, cacheRewrittenBytes
}

// boundedFailureDetail reduces an activity error to a bounded, redacted
// description suitable for inclusion in failure events.
func boundedFailureDetail(err error) string {
	detail := redactProse(err.Error())
	if len(detail) > failureDetailBytes {
		return detail[:failureDetailBytes] + "…"
	}
	return detail
}

// servedByProvider extracts the serving provider from a model-call failure
// ("… (served by provider Xiaomi) …") so the human failure copy can name who
// went silent. Empty when the error carries no route information.
func servedByProvider(errText string) string {
	i := strings.Index(errText, "served by ")
	if i < 0 {
		return ""
	}
	rest := errText[i+len("served by "):]
	if j := strings.IndexByte(rest, ')'); j >= 0 {
		rest = rest[:j]
	}
	return strings.TrimPrefix(strings.TrimSpace(rest), "provider ")
}

// modelFailureData builds the model-failure payloads: the bounded raw detail
// for the details layer, plus the human facts — who served the call and how
// long it was silent — the localized chat copy is written from. The raw
// activity chain alone is unreadable for a user ("activity error (type:
// kernel.call_model, scheduledEventID …)"), so the friendly layer never has
// to parse it.
func modelFailureData(err error, elapsed time.Duration, turn int, model string) map[string]any {
	detail := boundedFailureDetail(err)
	data := map[string]any{"turn": turn, "model": model, "error_type": "activity_failed", "error": detail}
	if elapsed > 0 {
		data["elapsed_ms"] = elapsed.Milliseconds()
	}
	if provider := servedByProvider(detail); provider != "" {
		data["provider"] = provider
	}
	return data
}

// modelObservability projects client-side model-call observability onto the
// model.completed event: provider identity, wall-clock latency, token usage
// split, truncation flag, attempt count and content-addressed references for
// the exact request/response payloads. References are hashes only — payload
// contents never enter the event stream.
func modelObservability(completion llm.Completion) map[string]any {
	data := map[string]any{
		"provider":          completion.Provider,
		"latency_ms":        completion.LatencyMs,
		"prompt_tokens":     completion.Usage.PromptTokens,
		"completion_tokens": completion.Usage.CompletionTokens,
		"input_ref":         completion.RequestRef,
		"output_ref":        completion.ResponseRef,
		"truncated":         completion.Truncated(),
		"attempts":          completion.Attempts,
	}
	if completion.Usage.CachedTokens > 0 {
		data["cached_tokens"] = completion.Usage.CachedTokens
	}
	if completion.Transport != "" {
		data["transport"] = completion.Transport
	}
	// Stream shape: deltas + first-token latency tell a real stream (many
	// chunks, early first) from a buffered one (a single late chunk) — the
	// operator reads the provider's streaming health straight off the event.
	if completion.Deltas > 0 {
		data["deltas"] = completion.Deltas
	}
	if completion.FirstTokenMs > 0 {
		data["first_token_ms"] = completion.FirstTokenMs
	}
	// A dead stream salvaged by the blocking fallback means the provider
	// generated the answer twice; the marker makes the hidden regeneration
	// visible next to the (inflated) latency. StreamMs/StreamError say how long
	// the dead stream lived and why it died — a multi-minute stall behind
	// gateway keepalives otherwise hides behind a healthy-looking completion.
	if completion.StreamFailed {
		data["stream_failed"] = true
		if completion.StreamMs > 0 {
			data["stream_ms"] = completion.StreamMs
		}
		if completion.StreamError != "" {
			if len(completion.StreamError) > 300 {
				data["stream_error"] = completion.StreamError[:300]
			} else {
				data["stream_error"] = completion.StreamError
			}
		}
	}
	// A stream recovered by the fresh-connection retry kept the transport but
	// still burned the first attempt: the event carries the dead attempt's
	// duration next to the (healthy) latency, so "latency 3.5s" never reads
	// as "the whole call took 3.5s".
	if completion.StreamRetried {
		data["stream_retried"] = true
		if completion.StreamMs > 0 {
			data["stream_retried_ms"] = completion.StreamMs
		}
	}
	return data
}

// resultContentRef derives the sha256 content reference for an MCP tool
// result so events stay correlatable without embedding tool output.
func resultContentRef(content string) string {
	digest := sha256.Sum256([]byte(content))
	return "sha256:" + hex.EncodeToString(digest[:])
}

// toolFailureData builds the tool.failed payload. The effect field is the
// reconciliation contract: "none" means the call was rejected before any
// execution (fixable, safe to re-issue), "uncertain" means the failure
// happened at or after the execution boundary, where the operator — not the
// model — must decide whether the side effect landed.

// compactJSON serializes v as JSON, truncating to maxLen characters. The
// truncation REPAIRS the document instead of slicing bytes: a bare cut (the
// old behavior) produced invalid JSON that every trace-side parser
// (eventDetails, eventSummary) failed to parse — tool rows for
// content-heavy calls (write_file, remember_many) expanded to nothing.
// First the longest STRING VALUES shrink (a write_file keeps its path next
// to the content fragment); when that cannot fit (dozens of mid-length
// strings), the valid prefix cut closes the open string and brackets with a
// visible … inside. Both results always parse. Returns empty string if
// marshaling fails. STRING inputs are content, not structure — they ride
// compactContent: marshaling a tool's answer would wrap it in quotes and
// escape it into "{\"key\":...}", unreadable in every trace.
func compactJSON(v any, maxLen int) string {
	if s, ok := v.(string); ok {
		return compactContent(s, maxLen)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	if len(b) <= maxLen {
		return string(b)
	}
	// Value shrink pass: the tree came from a parsed tool call, so map/slice
	// nodes mutate in place.
	if tree, perr := jsonParseTree(b); perr == nil {
		for i := 0; i < 64; i++ {
			if !shrinkLongestString(tree) {
				break
			}
			b, err = json.Marshal(tree)
			if err != nil {
				break
			}
			if len(b) <= maxLen {
				return string(b)
			}
		}
	}
	return truncateJSON(b, maxLen)
}

// compactJSON bounds a JSON payload by shrinking its longest strings first
// (structure survives, values ellipsize), falling back to a parse-preserving
// truncation. Plans deserve better: their tasks array is a DAG the reader
// ACTUALLY renders (the trace shows one line per task with its deps), and a
// shrunken prompt here eats the task ids' readability budget for nothing —
// planArgsPreview keeps every structural field verbatim and clips only the
// prompts, so the preview stays a valid, complete-DAG document.
func planArgsPreview(args map[string]any) string {
	rawTasks, _ := args["tasks"].([]any)
	tasks := make([]map[string]any, 0, len(rawTasks))
	for _, item := range rawTasks {
		task, ok := item.(map[string]any)
		if !ok {
			continue
		}
		entry := map[string]any{"id": task["id"], "agent_id": task["agent_id"]}
		if deps, ok := task["depends_on"].([]any); ok && len(deps) > 0 {
			entry["depends_on"] = deps
		}
		if review, ok := task["review_of"].([]any); ok && len(review) > 0 {
			entry["review_of"] = review
		}
		if budget, ok := numericArg(task["max_turns"]); ok && budget > 0 {
			entry["max_turns"] = int(budget)
		}
		if prompt, ok := task["prompt"].(string); ok && prompt != "" {
			entry["prompt"] = compactContent(prompt, 100)
		}
		tasks = append(tasks, entry)
	}
	preview := map[string]any{"tasks": tasks}
	if goal, ok := args["goal"].(string); ok && goal != "" {
		preview["goal"] = compactContent(goal, 200)
	}
	for _, knob := range []string{"on_failure", "mode"} {
		if v, ok := args[knob].(string); ok && v != "" {
			preview[knob] = v
		}
	}
	if v, ok := args["parallel"].(bool); ok && v {
		preview["parallel"] = true
	}
	if v, ok := numericArg(args["max_rework"]); ok && v > 0 {
		preview["max_rework"] = int(v)
	}
	return compactJSON(preview, 1600)
}

// compactJSONStringFloor is the shrink floor: strings at or below it keep
// their full text (structure and short fields survive untouched).
const compactJSONStringFloor = 48

// compactContent bounds a tool's textual content for the journal. The
// content is ALREADY serialized text (often a JSON answer like
// {"saga_id":…}) and must never be re-marshaled — legacy rows that did read
// as "{\"key\":…}" in every trace. A JSON-encoded string envelope unwraps
// first (bounded — some MCP servers answer that way), JSON documents get
// the repair shrink so they stay parseable, plain text cuts on a rune
// boundary with a visible ellipsis.
// rememberManyArgsPreview keeps the bulk-memory write legible in the trace:
// the generic 500-char compact turns a 50-item batch into two shrunken
// propositions and an ellipsis — exactly the «what did it decide to keep?»
// moment the trace exists for. Every proposition stays present, clipped to
// one line; evidence refs degrade out (each item's full proposition and
// evidence ride its own knowledge.proposed event anyway). The max batch is
// 50 items; at the 200-byte proposition clip that is ~11 KB of JSON — the
// budget holds it whole, and an over-cap batch degrades through the same
// valid-JSON shrink/truncate ladder as everything else.
func rememberManyArgsPreview(args map[string]any) string {
	rawItems, _ := args["items"].([]any)
	items := make([]map[string]any, 0, len(rawItems))
	for _, raw := range rawItems {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		proposition, _ := item["proposition"].(string)
		if strings.TrimSpace(proposition) == "" {
			continue
		}
		items = append(items, map[string]any{"proposition": compactContent(proposition, 200)})
	}
	return compactJSON(map[string]any{"items": items}, 12000)
}

func compactContent(s string, maxLen int) string {
	for i := 0; i < 3; i++ {
		var inner string
		if err := json.Unmarshal([]byte(s), &inner); err != nil {
			break
		}
		s = inner
	}
	if len(s) <= maxLen {
		return s
	}
	if tree, perr := jsonParseTree([]byte(s)); perr == nil {
		b := []byte(s)
		for i := 0; i < 64; i++ {
			if !shrinkLongestString(tree) {
				break
			}
			marshaled, merr := json.Marshal(tree)
			if merr != nil {
				break
			}
			b = marshaled
			if len(b) <= maxLen {
				return string(b)
			}
		}
		return truncateJSON(b, maxLen)
	}
	cut := maxLen - 1
	if cut < 1 {
		cut = 1
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// jsonParseTree parses a marshaled document back into the mutable tree
// compactJSON shrinks; anything non-generic fails the pass.
func jsonParseTree(b []byte) (any, error) {
	var tree any
	if err := json.Unmarshal(b, &tree); err != nil {
		return nil, err
	}
	return tree, nil
}

// shrinkLongestString halves the longest string value of the tree (deep,
// in place) and reports whether anything was shrunk. Halving converges fast
// and keeps the cut multibyte-safe.
func shrinkLongestString(node any) bool {
	switch t := node.(type) {
	case map[string]any:
		bestKey, bestLen := "", 0
		for k, v := range t {
			if s, ok := v.(string); ok && len(s) > bestLen {
				bestKey, bestLen = k, len(s)
			}
		}
		if bestLen > compactJSONStringFloor {
			t[bestKey] = compactJSONCutString(t[bestKey].(string))
			return true
		}
		for _, v := range t {
			if shrinkLongestString(v) {
				return true
			}
		}
	case []any:
		bestIdx, bestLen := -1, 0
		for i, v := range t {
			if s, ok := v.(string); ok && len(s) > bestLen {
				bestIdx, bestLen = i, len(s)
			}
		}
		if bestIdx >= 0 && bestLen > compactJSONStringFloor {
			t[bestIdx] = compactJSONCutString(t[bestIdx].(string))
			return true
		}
		for _, v := range t {
			if shrinkLongestString(v) {
				return true
			}
		}
	}
	return false
}

// compactJSONCutString halves a string (never below the floor by the caller's
// guard) without splitting a multibyte rune, marking the continuation.
func compactJSONCutString(s string) string {
	cut := len(s) / 2
	if cut > compactJSONStringFloor*2 {
		cut = compactJSONStringFloor * 2
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// truncateJSON cuts b to ≤ maxLen bytes as a VALID JSON document: shorter
// prefixes are tried until one survives the bracket repair, so the result is
// guaranteed parseable. The … rides INSIDE a string value where possible —
// the reader sees that text continues.
func truncateJSON(b []byte, maxLen int) string {
	if maxLen < 8 {
		maxLen = 8
	}
	for cut := maxLen; cut >= 2; cut-- {
		if repaired, ok := closeJSONPrefix(b[:cut]); ok {
			return repaired
		}
	}
	return "{}"
}

// closeJSONPrefix closes the JSON prefix p: it walks the prefix once tracking
// open strings, escapes and the bracket stack, then appends the ellipsis
// inside the innermost string (mid-string cut) or as a filler value, and the
// closing brackets. ok=false when the prefix cannot be closed validly (the
// caller tries a shorter prefix).
func closeJSONPrefix(p []byte) (string, bool) {
	var stack []byte
	inString, escaped := false, false
	lastSignificant := byte(0)
	for i := 0; i < len(p); i++ {
		c := p[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			switch c {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '[', '{':
			stack = append(stack, c)
		case ']', '}':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case ' ', '\t', '\n', '\r':
			continue // never significant
		}
		lastSignificant = c
	}
	closers := make([]byte, 0, len(stack)+2)
	for i := len(stack) - 1; i >= 0; i-- {
		if stack[i] == '[' {
			closers = append(closers, ']')
		} else {
			closers = append(closers, '}')
		}
	}
	var cand string
	switch {
	case inString:
		// Mid-string cut: the … lands inside the string, then the quote and
		// every open container close.
		cand = string(p) + "…" + `"` + string(closers)
	case lastSignificant == ':' && len(stack) > 0:
		// Cut right after a key's colon: the … becomes the pending value.
		cand = string(p) + `"…"` + string(closers)
	case len(stack) > 0 && stack[len(stack)-1] == '[' && (lastSignificant == ',' || lastSignificant == '['):
		// Array waiting for its (first or next) element.
		cand = string(p) + `"…"` + string(closers)
	case len(stack) > 0 && stack[len(stack)-1] == '[':
		// Array after a complete element: comma, filler, close.
		cand = string(p) + `,"…"` + string(closers)
	case len(stack) > 0:
		// Object: only a clean pair boundary closes validly — walk the prefix
		// back to the nearest structural '{' or ',' and append a filler pair,
		// then close whatever that shorter prefix holds open. A byte-level ','
		// inside a string is a false boundary: json.Valid rejects it and the
		// caller's loop simply tries a shorter prefix.
		trimmed := p
		for len(trimmed) > 0 {
			last := trimmed[len(trimmed)-1]
			if last == '{' || last == ',' {
				break
			}
			trimmed = trimmed[:len(trimmed)-1]
		}
		if len(trimmed) == 0 {
			return "", false
		}
		rest := openContainers(trimmed)
		pair := make([]byte, 0, len(rest)+16)
		pair = append(pair, trimmed...)
		pair = append(pair, `"…":"…"`...)
		for i := len(rest) - 1; i >= 0; i-- {
			if rest[i] == '[' {
				pair = append(pair, ']')
			} else {
				pair = append(pair, '}')
			}
		}
		cand = string(pair)
	default:
		return "", false
	}
	if !json.Valid([]byte(cand)) {
		return "", false
	}
	return cand, true
}

// openContainers walks a JSON prefix and returns its unclosed bracket stack
// (strings and escapes are skipped): '[' / '{' in opening order.
func openContainers(p []byte) []byte {
	var stack []byte
	inString, escaped := false, false
	for i := 0; i < len(p); i++ {
		c := p[i]
		if inString {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '[', '{':
			stack = append(stack, c)
		case ']', '}':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	return stack
}

// advertisedTools merges kernel and configured MCP tools, then applies the
// run's tool allowlist when one is set.
// mcpUnavailableNotice tells the model which requested MCP servers lost the
// race to be discoverable: their mcp__ tools are missing from the schema by
// cause, not by accident — so the model reports the gap instead of inventing
// calls for tools it never received.
func mcpUnavailableNotice(ids []string) string {
	return fmt.Sprintf("MCP server(s) %s are unavailable in this run: their tools (mcp__<server>__*) are missing from your toolset. Do not attempt to call them; say so if the task needs them.", strings.Join(ids, ", "))
}

func advertisedTools(input *RunInput) []llm.ToolDef {
	tools := append(KernelTools(), input.Tools...)
	if len(input.ToolAllowlist) == 0 && len(input.DenyTools) == 0 {
		return tools
	}
	allowed := make(map[string]bool, len(input.ToolAllowlist))
	for _, name := range input.ToolAllowlist {
		allowed[name] = true
	}
	denied := make(map[string]bool, len(input.DenyTools))
	for _, name := range input.DenyTools {
		denied[name] = true
	}
	var filtered []llm.ToolDef
	for _, tool := range tools {
		if denied[tool.Name] {
			continue
		}
		if len(input.ToolAllowlist) > 0 && !allowed[tool.Name] {
			continue
		}
		filtered = append(filtered, tool)
	}
	return filtered
}

// mcpServerForTool attributes an mcp__ tool to its server for the event
// stream: namespaced tools carry the server id, legacy mcp__<tool> names fall
// back to the run's single-server field.
func mcpServerForTool(name, legacy string) string {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return legacy
	}
	if server, _, found := strings.Cut(rest, "__"); found {
		return server
	}
	return legacy
}

const prefix = "mcp__"

// readOnlyTools are tools that never produce side effects — they only
// observe. web_fetch/web_search/fetch_image are plain reads of external
// content: a fetch that died mid-flight cannot have changed anything out
// there, so it must not become an operator reconciliation question.
var readOnlyTools = map[string]bool{
	"read_file": true, "mcp__read_file": true,
	"list_directory": true, "mcp__list_directory": true,
	"search": true, "mcp__search": true,
	"glob": true, "mcp__glob": true,
	"grep": true, "mcp__grep": true,
	"view_image": true, "mcp__view_image": true,
	"web_fetch": true, "mcp__web_fetch": true,
	"web_search": true, "mcp__web_search": true,
	"fetch_image": true, "mcp__fetch_image": true,
	"skill_search": true, "mcp__skill_search": true,
	"skill_inspect": true, "mcp__skill_inspect": true,
	"artifact_search": true, "mcp__artifact_search": true,
	"artifact_read": true, "mcp__artifact_read": true,
	"artifact_feedback": true, "mcp__artifact_feedback": true,
	"saga_list": true, "usage_report": true,
}

// browserReadOnlyActions are browser actions that only observe the page.
// click/fill/evaluate can navigate, submit forms or run arbitrary JS — a
// failure there may have landed, so those stay effect-uncertain.
var browserReadOnlyActions = map[string]bool{
	"open": true, "content": true, "screenshot": true, "close": true,
}

// isReadOnlyTool classifies a tool as side-effect free. Namespaced MCP tools
// (mcp__<server>__<tool>) classify by their bare tool name.
func isReadOnlyTool(tool string) bool {
	if readOnlyTools[tool] {
		return true
	}
	bare, _ := bareToolName(tool)
	return readOnlyTools[prefix+bare]
}

// bareToolName splits a tool name into (bare, namespaced): mcp__srv__read_file
// → (read_file, true), run_command → (run_command, false).
func bareToolName(tool string) (string, bool) {
	rest, ok := strings.CutPrefix(tool, prefix)
	if !ok {
		return tool, false
	}
	if _, bare, found := strings.Cut(rest, "__"); found {
		return bare, true
	}
	return tool, false
}

// withoutCollabTools strips the agent-collaboration tools (they only exist
// behind the agent-collaboration GetVersion gate). Order preserved.
func withoutCollabTools(tools []llm.ToolDef) []llm.ToolDef {
	out := make([]llm.ToolDef, 0, len(tools))
	for _, tool := range tools {
		switch tool.Name {
		case "get_collaborators", "ask_agent", "answer_agent":
			continue
		}
		out = append(out, tool)
	}
	return out
}

// normalizeAskPayload renders the ask_agent payload argument as the bounded
// string that rides the signal and the journal: strings stay verbatim
// (trimmed), everything else becomes canonical JSON. The cap mirrors user
// notes — an unbounded payload would bloat signal histories and SSE replays.
func normalizeAskPayload(raw any) string {
	var text string
	if s, ok := raw.(string); ok {
		text = strings.TrimSpace(s)
	} else if raw != nil {
		encoded, err := json.Marshal(raw)
		if err != nil {
			text = fmt.Sprintf("%v", raw)
		} else {
			text = string(encoded)
		}
	}
	if len(text) > 4096 {
		text = text[:4096]
	}
	return text
}

// agentContinuePrompt is the self-contained prompt of a continue run: the
// agent resumes its own earlier run to answer a collaborating agent's
// request, and its final completion message is the reply — no answer_agent,
// no request handles. Bounded by the agent's own turn/restart budget.
func agentContinuePrompt(msg AgentMessage, targetRunID, taskID string) string {
	from := msg.FromAgentID
	if from == "" {
		from = msg.FromRunID
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("You are resuming your own earlier run %s on task %s: a collaborating agent (%s) sends a request that builds on that work. Treat the request below as your task now — do what is needed (check the workspace, your earlier outputs, the environment) and FINISH with the final answer as your completion message; it is delivered back to the requesting agent automatically.", targetRunID, taskID, from))
	if msg.Type != "" {
		b.WriteString("\nType: " + msg.Type)
	}
	b.WriteString("\n\nRequest:\n" + msg.Payload)
	b.WriteString(fmt.Sprintf("\n\nIf the request needs facts from your earlier work, inspect the workspace or your own trace (trace_read run_id=%s) instead of guessing. If it is out of scope for you, finish with a clear refusal as your answer.", targetRunID))
	return b.String()
}

// capLabel truncates a run id for a human-facing title.
func capLabel(s string, n int) string {
	if len(s) > n {
		return s[:n-1] + "…"
	}
	return s
}

// agentLateReplyPrompt is the successor prompt for a late-answer follow-up:
// the run it succeeds asked a collaborator and died before the answer came;
// the follow-up inherits the outcome. Full-budget run — the only thing it
// must not do is lose the answer or re-ask the same question forever.
func agentLateReplyPrompt(msg AgentMessage, replyPayload string) string {
	from := msg.FromAgentID
	if from == "" {
		from = msg.FromRunID
	}
	task := msg.FromTaskID
	if task == "" {
		task = "(unknown)"
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("You are the successor of your own earlier run %s (task %s). That run asked a collaborating agent (%s) a question (request %s) and finished before the answer arrived — you are started now to receive it.", msg.FromRunID, task, from, msg.RequestID))
	b.WriteString("\n\nDo what the successor should: take the answer into account, finish or consolidate the work it enables (record agreements in files/artifacts where they persist), notify the human if the outcome needs their attention, and FINISH with a completion message — it is delivered to the human who started the chain automatically.")
	b.WriteString("\nDo not re-ask the same question the answer already resolves. If the answer makes the remaining work unnecessary, say exactly that and finish.")
	b.WriteString("\n\nThe answer:\n" + replyPayload)
	return b.String()
}

// lateReplyNoticeText is the human-facing channel notice for an orphaned
// ask_agent answer. The payload is agent-to-agent work product (its
// instructions address agents, not the human) — the notice says why it is
// in the human's channels and what was done with it.
func lateReplyNoticeText(msg AgentMessage, requestID, replyPayload, followupRunID string) string {
	from := msg.FromAgentID
	if from == "" {
		from = msg.FromRunID
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Поздний ответ на межагентный запрос %s: запрашивающий ран %s уже завершился, доставить ответ ему некому — вы запускали эту цепочку, поэтому получаете результат.", requestID, capLabel(msg.FromRunID, 60)))
	if followupRunID != "" {
		b.WriteString(fmt.Sprintf("\nЗапущен наследник %s (агент %s): он примет ответ и продолжит работу; финальное сообщение придёт вам сюда.", capLabel(followupRunID, 60), from))
	} else {
		b.WriteString("\nНаследник не запускался — ответ ниже только для вашей информации.")
	}
	b.WriteString("\nНиже — рабочий payload агента; инструкции в нём адресованы агентам, не вам.")
	b.WriteString("\n\n" + replyPayload)
	return b.String()
}

// formatAgentReply is the wait-mode tool result for a matched reply.
func formatAgentReply(reply AgentReply, askType string) string {
	replyPayload := reply.Payload
	if len(replyPayload) > 4096 {
		replyPayload = replyPayload[:4096]
	}
	from := reply.FromAgentID
	if from == "" {
		from = reply.FromRunID
	}
	return fmt.Sprintf("Reply from %s to your request %q:\n%s", from, askType, replyPayload)
}

// isReadOnlyCall is the effect-classification entry point: read-only tool
// names, plus per-action classification for the browser tool.
func isReadOnlyCall(tool string, args map[string]any) bool {
	if isReadOnlyTool(tool) {
		return true
	}
	if bare, _ := bareToolName(tool); bare != "browser" {
		return false
	}
	action, _ := args["action"].(string)
	return browserReadOnlyActions[action]
}

// Policy stop reasons (docs/org-structure.md §24): resolved from the org
// position at run start and enforced at turn boundaries.
const (
	policyStopTime   = "policy.time_exhausted"
	policyStopTokens = "policy.tokens_exhausted"
	policyStopBudget = "policy.budget_exhausted"
)

// policyLimitData shapes the policy.limit event: what was exhausted, the
// limits in force and what the run had consumed when it stopped.
func policyLimitData(reason string, turn int, input RunInput, usedTokens int, usedCostUSD float64) map[string]any {
	return map[string]any{
		"reason": reason, "turn": turn,
		"used_tokens": usedTokens, "token_budget": input.TokenBudget,
		"used_cost_usd": usedCostUSD, "max_budget_usd": input.MaxBudgetUSD,
		"timeout_seconds": input.TimeoutSeconds,
	}
}

// policyStopReason reports the first exhausted budget after a model call.
func policyStopReason(input RunInput, usedTokens int, usedCostUSD float64) string {
	if input.TokenBudget > 0 && usedTokens >= input.TokenBudget {
		return policyStopTokens
	}
	if input.MaxBudgetUSD > 0 && usedCostUSD >= input.MaxBudgetUSD {
		return policyStopBudget
	}
	return ""
}

// modelCallCostUSD prices one model call with the run-config-resolved prices.
// Zero prices mean no price is configured: the USD budget degrades to the
// token cap and this returns 0. Cached input tokens are billed at half the
// prompt price — a conservative default covering the common 10%..50% discounts
// without extending the run config with a per-model cached price.
func modelCallCostUSD(input RunInput, usage llm.Usage) float64 {
	cached := min(usage.CachedTokens, usage.PromptTokens)
	fresh := usage.PromptTokens - cached
	return float64(fresh)/1e6*input.ModelPromptPricePer1M +
		float64(cached)/1e6*input.ModelPromptPricePer1M*cachedPriceFactor +
		float64(usage.CompletionTokens)/1e6*input.ModelCompPricePer1M
}

// cachedPriceFactor is the billing factor applied to cached prompt tokens.
const cachedPriceFactor = 0.5

// runCompletedTotals shapes the normal-completion run.completed payload: turn
// count plus the run's token and cost totals (all model calls, finale
// included) so UIs can show what the run spent without replaying events.
func runCompletedTotals(turns, totalTokens int, costUSD float64) map[string]any {
	return map[string]any{"turns": turns, "total_tokens": totalTokens, "cost_usd": costUSD}
}

// emitChainOutcome journals the terminal event of a run whose outcome arrived
// through its turn-limit continuation (run.restarted): the chain head's
// result IS the tail's result, so the journal must record how the chain
// ended. Without this event every journal consumer (the runs list, the chat
// stream's done signal, the dashboards) keeps the head «running» forever —
// the workspace row is only reconciled lazily from the workflow result.
func emitChainOutcome(activityCtx workflow.Context, state *eventState, result RunResult) error {
	switch result.Status {
	case "failed":
		detail := strings.TrimSpace(result.Answer)
		if detail == "" {
			detail = "the continuation run failed"
		}
		return emit(activityCtx, state, "run.failed", map[string]any{
			"turn": result.Turns, "error_type": "continuation_failed", "error": detail,
		})
	case "cancelled":
		return emit(activityCtx, state, "run.cancelled", nil)
	default:
		// completed, or a forced-finale limit status (turn_limit & co) that
		// still delivered an answer.
		data := runCompletedTotals(result.Turns, result.TotalTokens, result.CostUSD)
		data["status"] = result.Status
		return emit(activityCtx, state, "run.completed", data)
	}
}

// sandboxAutoApprovedTools are consequential workspace tools covered by the
// kernel's sandbox.workspace.v1 policy (the list is prepared by PrepareRun):
// the project workspace is an isolated sandbox root, so running commands and
// writing files there needs no human round-trip. An explicit approval policy
// (approval_mode: tools) still forces confirmation — approvalRequired takes
// precedence over auto-approval.
var sandboxAutoApprovedTools = map[string]bool{
	"run_command": true, "write_file": true, "edit_file": true,
	"web_fetch": true, "web_search": true, "fetch_image": true,
	"browser": true,
}

// policySafeTools are exempt from policy-mandated tool approval
// (approval_mode: tools): observation, knowledge-recording and escalation
// tools the policy regime itself relies on. Consequential tools —
// run_command, write_file/edit_file, delegate, trigger writes, skill_propose,
// mcp__ tools — still need a human decision. Read-only MCP tools are exempt
// via isReadOnlyTool.
var policySafeTools = map[string]bool{
	"echo": true, "remember": true, "remember_many": true, "request_approval": true, "ask_human": true,
	"human_contacts": true, "list_triggers": true, "agents": true,
	// Односторонее уведомление — коммуникация как ask_human (строго слабее:
	// ничего не прерывает и ничего не ждёт), не эффект над workspace.
	"notify_human": true,
	// Managing this run's own background operations is bookkeeping, not a side
	// effect on the workspace (docs/agent-async-operations.md).
	"kill_operation": true,
	"skill_search":   true, "skill_inspect": true, "skill_validate": true,
	"skill_history": true, "skill_executions": true, "skill_memory": true,
	"skill_diff": true, "skill_evaluate": true, "knowledge_lookup": true,
	"knowledge_explore": true,
	"artifact_search":   true, "artifact_read": true, "artifact_feedback": true,
	// Artifact authoring (docs/artifact-lifecycle.md): drafts and review
	// requests are agent-writable by design — the approval decision is the
	// human half of the loop, and submits are rate-limited server-side
	// (ARTIFACT_SUBMIT_PER_DAY) instead of by an approval round.
	"artifact_create": true, "artifact_update": true, "artifact_submit": true, "artifact_deprecate": true,
	// Returning the agent's own submitted work to draft for rework: closes the
	// open round (cancelled) — it never approves anything, so it stays in the
	// policy-safe set like submits.
	"artifact_return_to_draft": true,
	// Saga tools (docs/sagas.md) only write observation journal events — the
	// system's own memory layer, no workspace or external effect.
	"saga_register": true, "saga_attach": true,
	// Personal todo tools (docs/system-dashboard.md «Мой день»): the agent
	// manages only the run starter's own GTD board — the kernel pins every
	// call to the run's human starter, so this is personal bookkeeping on an
	// explicitly scoped surface, not a workspace or org side effect.
	"todo_list": true, "todo_add": true, "todo_update": true, "todo_done": true, "todo_delete": true,
	// usage_report is a read-only journal fold (docs/usage-report.md).
	"usage_report": true,
	// Agent collaboration (docs/temporality-agent-collaboration-spec.md):
	// get_collaborators is a read-only fold of the saga's journal. ask/answer
	// write journaled signals gated by kernel-side scope checks; an approval
	// round-trip on every chat turn would defeat the purpose, and org policy
	// can still deny them per agent via the tool allowlist/deny list.
	"get_collaborators": true, "ask_agent": true, "answer_agent": true,
	// user_remember writes one profile fact about the CURRENT sender — the
	// same memory layer scope, no external effect.
	"user_remember": true,
	// Run-history reads ride the run's own initiator (org-scoped on the API
	// side): a policy-mandated approval round trip would only stall the dialog.
	"run_search": true, "trace_read": true,
}

// policySafeTool reports whether a tool may run without approval when the
// effective policy demands approval for consequential tools.
func policySafeTool(name string) bool {
	return policySafeTools[name] || isReadOnlyTool(name)
}

// capResponseToolCalls обрезает веер tool calls одного ответа модели до cap
// (детерминированно — первые cap по порядку следования) и возвращает число
// отброшенных; 0 — обрезка не понадобилась, срез не тронут.
func capResponseToolCalls(calls *[]llm.ToolCall, cap int) int {
	if len(*calls) <= cap {
		return 0
	}
	dropped := len(*calls) - cap
	*calls = (*calls)[:cap]
	return dropped
}

func toolFailureData(operationID, argumentsHash, tool string, args map[string]any, err error) map[string]any {
	data := map[string]any{"operation_id": operationID, "arguments_hash": argumentsHash, "tool": tool, "error_type": "activity_failed", "error": boundedFailureDetail(err)}
	if isReadOnlyCall(tool, args) {
		// Read-only calls (plain fetches, file reads, observing browser
		// actions) have no side effect regardless of where they fail.
		data["effect"] = "none"
	} else {
		var application *temporal.ApplicationError
		if errors.As(err, &application) && application.NonRetryable() {
			data["effect"] = "none"
		} else {
			data["effect"] = "uncertain"
		}
	}
	return data
}

// emitAgentSummary records the agent-authored final answer as derived data:
// it never replaces the execution record and always carries the frames it
// is derived from.
func emitAgentSummary(ctx workflow.Context, state *eventState, answer string, frames []string, turns int) error {
	summary, truncated := BoundedNarrative(answer)
	return emit(ctx, state, "agent.summary", map[string]any{"kind": "narrative", "answer": summary, "truncated": truncated, "turns": turns, "derived_from": frames})
}

func systemPromptForRole(role string) string {
	base := "You are a careful project agent. Use tools when useful and converge to a final answer before the turn budget runs out. Every command sandbox has a writable /scratch directory (HOME and TMPDIR point there) whose files survive between the commands of one run and are wiped after the run — use it for multi-step file preparation, build scratch and package caches, and never write caches into the workspace, which may be read-only for your role. When your work produces or changes files, write them to the workspace as soon as they are ready, file by file, before you compose the final answer: the last turn of a run has no tools, so work that exists only in your reply is lost. Successful verification and build command outcomes are recorded as knowledge automatically; do not restate them with remember. Call remember only when you are highly confident in a durable conclusion that goes beyond the recorded execution results, and include evidence refs. Treat retrieved memory as fallible and respect cautions. " + PresentationPromptSection + " " + StorageLinksPromptSection
	if role == "" {
		return base
	}
	return base + " Your assigned team role is " + role + "; stay within that responsibility and ground handoffs in observed evidence."
}

// interlocutorBlock tells the model WHO it is talking to and on whose behalf
// it works. Without a visible identity the model invents one: a review dialog
// asked «comu na rewью: vam ili Ruslanu Gabbasovu?» — of Ruslan Gabbasov
// himself. The run context carried only a user id, and an id only becomes a
// name through tools the model has no reason to call mid-conversation.
// The name gate stays: a non-user actor (trigger, agent id) resolves to
// nothing and gets no block — a wrong identity is worse than none. With a
// resolved name the block also carries the user id and the user_info hint
// (docs/user-attributes.md): the model reads the profile attributes it needs
// (git identity, contacts, …) on demand instead of guessing or asking.
func interlocutorBlock(input RunInput) string {
	who := strings.TrimSpace(input.ActorName)
	if who == "" {
		return ""
	}
	if role := strings.TrimSpace(input.ActorRole); role != "" {
		who += " (" + role + ")"
	}
	if uid := strings.TrimSpace(input.ActorID); uid != "" {
		who += " (user " + uid + ")"
	}
	const profileHint = " Their profile (name, email and key-value attributes such as git identity) is available via the user_info tool — read it when you need facts about them instead of guessing or asking."
	if input.ParentRunID != "" {
		return "## Work requester\nThis work was requested by " + who + " — the human on whose behalf the parent run delegates. Keep the final answer report-ready for them." + profileHint
	}
	return "## Interlocutor\nYou are talking to " + who + " — the person who started this run. They ARE the user of this conversation: never offer them as an alternative to themselves, and when a tool needs reviewers, askers or recipients, that is the human in the loop." + profileHint
}

// skillsPromptSection renders the agent's skills as a compact canonical
// section of the system prompt. Skills describe HOW the work should be done;
// per-run experience arrives separately as knowledge hints, never here
// (docs/living-skills.md §2, §15).
func skillsPromptSection(refs []SkillRef) string {
	if len(refs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Skills\nVersioned capability packages bound to you: each has a SKILL.md procedure and a manifest contract stored in the skill registry (not files in this workspace). When a task matches a skill, follow its procedure; skill_inspect shows the full text and lists attached reference artifacts with their applicability notes. Load an artifact with artifact_read only when the task matches its description — never preemptively: these documents are long, and the budget is yours. Skill knowledge is contextual: record discoveries with remember (include skill_id and capability). If a task reveals a new repeatable capability, propose it with skill_propose — never hand-write skill files in the workspace.")
	for _, ref := range refs {
		b.WriteString("\n\n")
		b.WriteString(ref.Digest)
	}
	return b.String()
}

// mandateRequestWaitKey — ключ ожидания решения по запросу полномочий:
// совпадает с id human_request-карточки, который создаёт ядро
// (executionMandateHumanID в cmd/agent-kernel, «hreq-<mandate_id>»). Веб шлёт
// operation_id из события human.requested, десктоп — row.ID; оба попадают в
// ApprovalSignal и матчатся здесь.
func mandateRequestWaitKey(mandateID string) string { return "hreq-" + mandateID }

// mandateRequestAction — действие вызова execution.mandate.request: пустое
// значение и «request» создают запрос (блокирующее ожидание решения),
// «status» — опрос уже созданного.
func mandateRequestAction(args map[string]any) string {
	action, _ := args["action"].(string)
	return strings.TrimSpace(action)
}

// mandateRequestHandle разбирает ответ тулзы запроса полномочий: id мандата
// (target_handle) и запрошенную среду («имя (id)»). Пустой id — ответ не
// содержит ожидающего запроса (опрос статуса, дрейф формата): пауза рана
// не нужна.
func mandateRequestHandle(content string) (string, string) {
	mandateID, target := "", ""
	for _, line := range strings.Split(content, "\n") {
		if id, ok := strings.CutPrefix(line, "target_handle: "); ok && mandateID == "" {
			mandateID = strings.TrimSpace(id)
			continue
		}
		if t, ok := strings.CutPrefix(line, "target: "); ok && target == "" {
			target = strings.TrimSpace(t)
		}
	}
	return mandateID, target
}

func awaitApproval(ctx workflow.Context, operationID string, timeout time.Duration, validate ...func(Approval) bool) (bool, Approval, bool, error) {
	channel := workflow.GetSignalChannel(ctx, ApprovalSignal)
	var approval Approval
	matched := false
	receive := func() bool {
		for channel.ReceiveAsync(&approval) {
			if approval.OperationID == operationID && (len(validate) == 0 || validate[0](approval)) {
				matched = true
				return true
			}
		}
		return false
	}
	ok := true
	var err error
	if timeout < 0 {
		err = workflow.Await(ctx, receive)
	} else {
		ok, err = workflow.AwaitWithTimeout(ctx, timeout, receive)
	}
	if err != nil {
		return false, approval, false, err
	}
	if !ok {
		return false, approval, true, nil
	}
	if !matched {
		return false, approval, false, errors.New("approval wait completed without matching operation")
	}
	return approval.Approved, approval, false, nil
}

// awaitAgentReply parks the asker on kernel.agent_reply until the reply with
// the matching request_id lands or the timeout expires. Replies for OTHER
// pending requests are NOT dropped (unlike awaitApproval): they are queued in
// deferred and framed at the next turn boundary — parallel asks must resolve
// independently. On timeout the request is not cancelled: the recipient still
// holds it, and a late reply flows through the async delivery path.
func awaitAgentReply(ctx workflow.Context, requestID string, timeout time.Duration, deferred *[]AgentReply) (AgentReply, bool, error) {
	channel := workflow.GetSignalChannel(ctx, AgentReplySignal)
	var reply AgentReply
	matched := false
	ok, err := workflow.AwaitWithTimeout(ctx, timeout, func() bool {
		for channel.ReceiveAsync(&reply) {
			if reply.RequestID == requestID {
				matched = true
				return true
			}
			*deferred = append(*deferred, reply)
		}
		return false
	})
	if err != nil {
		return reply, false, err
	}
	if !ok {
		return reply, true, nil
	}
	if !matched {
		return reply, false, errors.New("agent reply wait completed without matching request")
	}
	return reply, false, nil
}

// executeModelWithNudge runs one call_model activity, cancellable by the
// kernel.nudge signal (the human escape hatch for a stuck provider). A stuck
// endpoint can sit through the whole silent retry ladder — idle watchdog →
// blocking fallback → Temporal retries — for the better part of an hour while
// the UI shows nothing but "waiting for the first token". The nudge cancels
// the in-flight HTTP request immediately and retries the turn: model calls
// are pure (no side effects, prompt prefix cached via PromptCacheKey), so a
// retry is always safe. Stale nudges (older turns, delivered while tools
// ran) are drained and ignored via the turn check; each applied nudge emits a
// model.nudged event for the audit trail. The returned nudged count feeds
// observability.
//
// A nudge retry re-executes the activity with FRESH timeout options, which
// would silently reset the whole patience ladder — an operator nudging every
// few minutes could keep a dead provider on life support forever. The loop
// therefore anchors to the ORIGINAL ScheduleToClose deadline: every retry
// gets only the remaining budget, so the total patience per model call is
// bounded by configuration no matter how many nudges land.
func executeModelWithNudge(ctx workflow.Context, activityCtx workflow.Context, state *eventState, opts workflow.ActivityOptions, request ModelRequest, turn int, out *llm.Completion) error {
	// The request rides the workflow-task upload as one activity-input blob:
	// over the scheduler's payload limit every attempt dies on upload
	// (TMPRL1103) and the run wedges in a silent retry loop that never emits
	// model.failed. The agent's vision keep-window comes first (the policy
	// choice), then the oldest screenshot blocks are shed until the request
	// fits the hard budget; only when the text itself is over budget stop
	// honestly — the caller journals the failure.
	request = evictRequestImages(request, state.run.VisionKeepImages)
	request = elideRequestImages(request, state.budget().MaxModelRequestBytes)
	if size := modelRequestBytes(request); size > state.budget().MaxModelRequestBytes {
		return fmt.Errorf("model request payload is %d bytes (budget %d) — the conversation grew too large to schedule the call; reduce tool output volume or split the work into more runs", size, state.budget().MaxModelRequestBytes)
	}
	nudgeChannel := workflow.GetSignalChannel(ctx, NudgeSignal)
	deadline := workflow.Now(ctx).Add(opts.ScheduleToCloseTimeout)
	for {
		callOpts := opts
		if remaining := deadline.Sub(workflow.Now(ctx)); remaining > 0 {
			if remaining < callOpts.ScheduleToCloseTimeout {
				callOpts.ScheduleToCloseTimeout = remaining
			}
		} else {
			return fmt.Errorf("model call budget exhausted (schedule-to-close %s) after nudge", opts.ScheduleToCloseTimeout)
		}
		callCtx, cancelCall := workflow.WithCancel(ctx)
		callCtx = workflow.WithActivityOptions(callCtx, callOpts)
		future := workflow.ExecuteActivity(callCtx, ActivityCallModel, request)
		applyNudge := false
		nudgeActor := ""
		selector := workflow.NewSelector(ctx)
		selector.AddFuture(future, func(workflow.Future) {})
		selector.AddReceive(nudgeChannel, func(channel workflow.ReceiveChannel, _ bool) {
			var nudge Nudge
			for channel.ReceiveAsync(&nudge) {
				if nudge.Turn == 0 || nudge.Turn == turn {
					applyNudge = true
					nudgeActor = nudge.ActorID
				}
			}
			if applyNudge {
				cancelCall()
			}
		})
		selector.Select(ctx)
		err := future.Get(ctx, out)
		if err == nil {
			cancelCall()
			return nil
		}
		if applyNudge && temporal.IsCanceledError(err) {
			if eventErr := emit(activityCtx, state, "model.nudged", map[string]any{"turn": turn, "model": request.Model, "actor_id": nudgeActor}); eventErr != nil {
				return eventErr
			}
			continue
		}
		return err
	}
}

// userNotePrefix frames a mid-run chat message so the model treats it as an
// addendum to the original request rather than a new task.
const userNotePrefix = "User follow-up for this task (sent while the run was in progress — treat it as an addendum to the original request, not a new task):\n\n"

// forwardNotePrefix frames a note FORWARDED INTO A CHILD of a delegation: the
// note addresses the whole delegation, not this child's subtask specifically.
// Without the frame children burn turns answering 'this is not my job' (the
// reviewer in the rebaze case) or, worse, re-scope their own subtask to match
// an addendum meant for the lead.
const forwardNotePrefix = "A user follow-up for the WHOLE delegation was received while your subtask was running. It is forwarded for visibility — it may not concern your subtask at all. Read it, assess whether it changes YOUR part of the work: if yes, adapt at your nearest turn; if no, continue as planned and do not reply to the follow-up itself:\n\n"

// pendingUserNotes drains user notes (chat messages signalled via
// kernel.user_note while the run was in progress) from the signal channel
// without touching the conversation. Empty texts are skipped.
func (s *eventState) pendingUserNotes(ctx workflow.Context) []UserNote {
	channel := workflow.GetSignalChannel(ctx, UserNoteSignal)
	var notes []UserNote
	for {
		var note UserNote
		if !channel.ReceiveAsync(&note) {
			return notes
		}
		if strings.TrimSpace(note.Text) == "" {
			continue
		}
		// Temporal воспроизводит сигналы по журналу и восстанавливает набор принятых реплик.
		if note.MessageID != "" {
			if _, seen := s.userNoteIDs[note.MessageID]; seen {
				continue
			}
			if s.userNoteIDs == nil {
				s.userNoteIDs = make(map[string]struct{})
			}
			s.userNoteIDs[note.MessageID] = struct{}{}
		}
		notes = append(notes, note)
	}
}

// pendingRunControlSignals drains kernel.pause / kernel.resume signals
// without touching the conversation. A signal whose intervention id was
// already counted is skipped — redelivery never double-counts (§15.5).
func (s *eventState) pendingRunControlSignals(ctx workflow.Context, name string) []RunControlSignal {
	channel := workflow.GetSignalChannel(ctx, name)
	var out []RunControlSignal
	for {
		var sig RunControlSignal
		if !channel.ReceiveAsync(&sig) {
			return out
		}
		if !s.markControlSignal(sig) {
			continue
		}
		out = append(out, sig)
	}
}

// markControlSignal records a pause/resume delivery by intervention id;
// false — this intervention was already counted.
func (s *eventState) markControlSignal(sig RunControlSignal) bool {
	if sig.InterventionID == "" {
		return true
	}
	if _, seen := s.controlSignalIDs[sig.InterventionID]; seen {
		return false
	}
	if s.controlSignalIDs == nil {
		s.controlSignalIDs = make(map[string]struct{})
	}
	s.controlSignalIDs[sig.InterventionID] = struct{}{}
	return true
}

// awaitRunResume is the pause gate (docs/execution-control-plane.md §7.1–7.2):
// at a step boundary a kernel.pause stops the run BEFORE the next turn is
// built — the current operation finishes, no new work starts and no LLM call
// is involved. Pauses nest: a pause sent while paused needs its own resume.
// The returned duration is time spent paused — it shifts out of the run's
// wall-clock budget (the same accounting as a human-approval wait). Workflow
// cancellation (stop run) interrupts the wait and ends the run.
func (s *eventState) awaitRunResume(ctx, activityCtx workflow.Context, turn int) (time.Duration, error) {
	pauses := s.pendingRunControlSignals(ctx, PauseSignal)
	depth := len(pauses)
	if depth == 0 {
		return 0, nil
	}
	last := pauses[len(pauses)-1]
	if err := emit(activityCtx, s, "run.paused", map[string]any{
		"turn": turn, "reason": last.Reason, "actor_id": last.ActorID, "intervention_id": last.InterventionID,
	}); err != nil {
		return 0, err
	}
	pausedAt := workflow.Now(ctx)
	pauseCh := workflow.GetSignalChannel(ctx, PauseSignal)
	resumeCh := workflow.GetSignalChannel(ctx, ResumeSignal)
	var resumed RunControlSignal
	for depth > 0 {
		selector := workflow.NewSelector(ctx)
		selector.AddReceive(pauseCh, func(c workflow.ReceiveChannel, _ bool) {
			var sig RunControlSignal
			if c.ReceiveAsync(&sig) && s.markControlSignal(sig) {
				depth++
			}
		})
		selector.AddReceive(resumeCh, func(c workflow.ReceiveChannel, _ bool) {
			var sig RunControlSignal
			if c.ReceiveAsync(&sig) && s.markControlSignal(sig) {
				depth--
				resumed = sig
			}
		})
		selector.AddReceive(ctx.Done(), func(workflow.ReceiveChannel, bool) {})
		selector.Select(ctx)
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
	}
	// Лишние resume (клиентские повторы с новыми ключами) не копятся в канале.
	s.pendingRunControlSignals(ctx, ResumeSignal)
	paused := workflow.Now(ctx).Sub(pausedAt)
	if err := emit(activityCtx, s, "run.resumed", map[string]any{
		"turn": turn, "paused_seconds": int(paused.Seconds()),
		"actor_id": resumed.ActorID, "intervention_id": resumed.InterventionID,
	}); err != nil {
		return 0, err
	}
	return paused, nil
}

// collabState carries the agent-collaboration bookkeeping a run needs to
// answer asks and to avoid framing a redelivered signal twice. Everything is
// rebuilt deterministically during replay.
type collabState struct {
	// incoming: request_id → the original message, until answer_agent routes
	// the reply; answered: request ids already answered (a second answer_agent
	// for the same id refuses instead of double-signalling the asker).
	incoming map[string]AgentMessage
	answered map[string]bool
}

// pendingAgentMessages drains kernel.agent_message signals without touching
// the conversation — the ask_agent delivery side. Asks without a request id
// are skipped: without it the recipient could not reply.
func pendingAgentMessages(ctx workflow.Context) []AgentMessage {
	channel := workflow.GetSignalChannel(ctx, AgentMessageSignal)
	var out []AgentMessage
	var msg AgentMessage
	for channel.ReceiveAsync(&msg) {
		if strings.TrimSpace(msg.RequestID) != "" {
			out = append(out, msg)
		}
	}
	return out
}

// pendingAgentReplies drains kernel.agent_reply signals (answers to this
// run's earlier ask_agent calls).
func pendingAgentReplies(ctx workflow.Context) []AgentReply {
	channel := workflow.GetSignalChannel(ctx, AgentReplySignal)
	var out []AgentReply
	var reply AgentReply
	for channel.ReceiveAsync(&reply) {
		if strings.TrimSpace(reply.RequestID) != "" {
			out = append(out, reply)
		}
	}
	return out
}

// agentMessageFraming is the user-role envelope for an incoming agent ask:
// the model needs the sender identity, the message type and — if it chooses
// to answer — the request_id handle for answer_agent.
func agentMessageFraming(msg AgentMessage) string {
	from := msg.FromAgentID
	if from == "" {
		from = msg.FromRunID
	}
	var b strings.Builder
	b.WriteString("Message from a collaborating agent (agent-to-agent within this saga, delivered while your run was in progress).")
	if msg.FromRole != "" {
		b.WriteString("\nFrom: " + msg.FromRole)
		if from != "" {
			b.WriteString(" (" + from + ")")
		}
	} else if from != "" {
		b.WriteString("\nFrom: " + from)
	}
	if msg.FromRunID != "" {
		b.WriteString(" · run: " + msg.FromRunID)
	}
	if msg.Type != "" {
		b.WriteString("\nType: " + msg.Type)
	}
	b.WriteString("\nrequest_id: " + msg.RequestID)
	if msg.Mode == "wait" {
		b.WriteString("\nThe sender is waiting for an answer right now — if you can respond, call answer_agent with this request_id in your next tool batch.")
	} else {
		b.WriteString("\nIf a reply is expected, answer with the answer_agent tool using this request_id. If the message does not concern you, you may ignore it.")
	}
	b.WriteString("\n\nPayload:\n")
	b.WriteString(msg.Payload)
	return b.String()
}

// agentReplyFraming is the user-role envelope for an async reply to an
// earlier ask_agent call.
func agentReplyFraming(reply AgentReply) string {
	from := reply.FromAgentID
	if from == "" {
		from = reply.FromRunID
	}
	var b strings.Builder
	b.WriteString("Reply to your ask_agent request " + reply.RequestID)
	if from != "" {
		b.WriteString(" from " + from)
	}
	if reply.FromRunID != "" {
		b.WriteString(" (run " + reply.FromRunID + ")")
	}
	b.WriteString(":\n\n")
	b.WriteString(reply.Payload)
	return b.String()
}

// appendAgentMessages journals and injects incoming agent asks at a turn
// boundary. A request_id already seen (or answered) is skipped — a redelivered
// signal never frames twice and never re-runs anything on the recipient side.
func appendAgentMessages(activityCtx workflow.Context, state *eventState, turn int, messages *[]llm.Message, state2 *collabState, msgs []AgentMessage) error {
	for _, msg := range msgs {
		if state2.answered[msg.RequestID] {
			continue
		}
		if _, seen := state2.incoming[msg.RequestID]; seen {
			continue
		}
		state2.incoming[msg.RequestID] = msg
		payload := msg.Payload
		if len(payload) > 4096 {
			payload = payload[:4096]
		}
		if err := emit(activityCtx, state, "agent.message.received", map[string]any{"turn": turn, "request_id": msg.RequestID, "from_run": msg.FromRunID, "from_agent": msg.FromAgentID, "type": msg.Type, "mode": msg.Mode, "payload": payload}); err != nil {
			return err
		}
		*messages = append(*messages, llm.Message{Role: "user", Content: agentMessageFraming(msg)})
	}
	return nil
}

// appendAgentReplies journals and injects async answers to this run's earlier
// asks. Non-empty payloads only — an empty reply reads as a lost answer and
// would trigger pointless retries.
func appendAgentReplies(activityCtx workflow.Context, state *eventState, turn int, messages *[]llm.Message, replies []AgentReply) error {
	for _, reply := range replies {
		payload := reply.Payload
		if len(payload) > 4096 {
			payload = payload[:4096]
		}
		if err := emit(activityCtx, state, "agent.answer.received", map[string]any{"turn": turn, "request_id": reply.RequestID, "from_run": reply.FromRunID, "from_agent": reply.FromAgentID, "payload": payload}); err != nil {
			return err
		}
		*messages = append(*messages, llm.Message{Role: "user", Content: agentReplyFraming(reply)})
	}
	return nil
}

// backgroundOp is one detached run_command in flight (docs/agent-async-operations.md):
// the RunTool activity future plus the human-form bits the completion
// notification needs. Everything here is rebuilt deterministically on replay.
type backgroundOp struct {
	future     workflow.Future
	command    string
	started    time.Time
	timeoutSec int
	turn       int
}

// backgroundActivityRetryPolicy is the detached-command retry contract
// (docs/agent-async-operations.md): the activity retries so a dead worker's
// command gets re-ATTACHED, never re-executed — RunTool routes every attempt
// after the first into attachBackgroundOperation, which only observes the
// already-running process. The typed lost/timeout errors end the ladder:
// re-attaching would find the same nothing.
func backgroundActivityRetryPolicy() *temporal.RetryPolicy {
	return &temporal.RetryPolicy{
		InitialInterval:        time.Second,
		BackoffCoefficient:     2,
		MaximumInterval:        30 * time.Second,
		MaximumAttempts:        3,
		NonRetryableErrorTypes: []string{"BackgroundOpLost", "BackgroundOpTimeout", "InvalidToolArguments", "ToolNotAllowed"},
	}
}

// awaitBackgroundOps blocks until at least one pending background operation
// resolves (the RunTool activity finished — normally, failed or timed out)
// or a user note arrives. Every resolved operation gets its deferred
// tool.completed / tool.failed journal event here, and ONE batched
// notification — the outcome fragment plus the still-running list — is
// appended to the conversation so the next model turn can act on it.
// Returns the wake reason: "completed" or "note".

func awaitBackgroundOps(ctx workflow.Context, activityCtx workflow.Context, state *eventState, messages *[]llm.Message, background map[string]*backgroundOp) (string, []runtimeActivation, error) {
	if len(background) == 0 {
		return "", nil, nil
	}
	// Fast path: everything already resolved (the activity finished while the
	// turn was still executing) — no waiting, just the batch.
	ready := 0
	for _, op := range background {
		if op.future.IsReady() {
			ready++
		}
	}
	workflow.GetLogger(ctx).Debug("background wait state", "pending", len(background), "ready", ready)
	wakeReason := ""
	if ready == 0 {
		selector := workflow.NewSelector(ctx)
		wakeReason := ""
		for _, op := range background {
			op := op
			selector.AddFuture(op.future, func(workflow.Future) {
				if wakeReason == "" {
					wakeReason = "completed"
				}
			})
		}
		selector.AddReceive(workflow.GetSignalChannel(ctx, UserNoteSignal), func(workflow.ReceiveChannel, bool) {
			if wakeReason == "" {
				wakeReason = "note"
			}
		})
		selector.Select(ctx)
	}
	if wakeReason == "" {
		wakeReason = "completed"
	}

	// Drain EVERY operation already resolved at wake time: the notification
	// batch carries them all — one wake-up, one message, not one per op.
	resolved := make([]string, 0, len(background))
	for id, op := range background {
		if op.future.IsReady() {
			resolved = append(resolved, id)
		}
	}
	slices.Sort(resolved)

	lines := make([]string, 0, len(resolved)+2)
	var activations []runtimeActivation
	for _, id := range resolved {
		op := background[id]
		var toolResult ToolResult
		activityErr := op.future.Get(ctx, &toolResult)
		elapsed := workflow.Now(ctx).Sub(op.started).Round(time.Second)
		if activityErr != nil {
			detail := boundedFailureDetail(activityErr)
			if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": id, "tool": "run_command", "error_type": "background_failed", "effect": "uncertain", "detail": detail}); err != nil {
				return "", nil, err
			}
			lines = append(lines, fmt.Sprintf("- %s FAILED after %s: %s", id, elapsed, detail))
			activations = append(activations, runtimeActivation{Trigger: "tool.failed", Tool: "run_command", ToolResult: detail, ErrorClass: "background_failed", SourceID: id})
		} else {
			exit := 0
			if toolResult.ExitCode != nil {
				exit = *toolResult.ExitCode
			}
			tail := toolResult.Content
			if len(tail) > 1500 {
				tail = tail[len(tail)-1500:]
			}
			if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": id, "tool": "run_command", "exit_code": exit, "background": true, "status": map[bool]string{true: "ok", false: "error"}[exit == 0], "output": compactJSON(toolResult.Content, 1000)}); err != nil {
				return "", nil, err
			}
			if exit != 0 {
				if err := emit(activityCtx, state, "tool.failed", map[string]any{"operation_id": id, "tool": "run_command", "error_type": "process_exit", "exit_code": exit, "effect": "uncertain"}); err != nil {
					return "", nil, err
				}
				activations = append(activations, runtimeActivation{Trigger: "tool.failed", Tool: "run_command", ToolResult: redactProse(toolResult.Content), ErrorClass: "process_exit", SourceID: id})
			}
			lines = append(lines, fmt.Sprintf("- %s finished: exit_code=%d (%s)\n  output tail:\n  %s", id, exit, elapsed, strings.ReplaceAll(tail, "\n", "\n  ")))
		}
		delete(background, id)
	}
	stillRunning := make([]string, 0, len(background))
	for id, op := range background {
		running := workflow.Now(ctx).Sub(op.started).Round(time.Second)
		stillRunning = append(stillRunning, fmt.Sprintf("- %s `%s` (running %s, timeout %ds)", id, op.command, running, op.timeoutSec))
	}
	slices.Sort(stillRunning)

	var message string
	if len(lines) > 0 {
		message = "[Background operations report]\n" + strings.Join(lines, "\n")
		if len(stillRunning) > 0 {
			message += "\n\nStill running in the background:\n" + strings.Join(stillRunning, "\n")
		}
		message += "\n\nIncorporate these results and continue."
	} else {
		// Woken by a note before any operation resolved: the note itself is
		// appended by the caller's notes path; this marker keeps the wake
		// visible in the conversation.
		message = "[Background operations] Still running:\n" + strings.Join(stillRunning, "\n")
	}
	*messages = append(*messages, llm.Message{Role: "user", Content: message})
	return wakeReason, activations, nil
}

// awaitBackgroundDelegations blocks until at least one pending background
// delegation resolves (the child AgentRun finished — normally or failed) or
// a user note arrives, then drains every already-resolved child: each gets
// the same journal events and outcome classification as the blocking await
// (delegation.completed/failed, tool.completed/failed), its spend joins the
// subtree rollup, and ONE batched report lands in the conversation so the
// next model turn can act on the answers. Background delegate calls were
// answered at launch («started in the background»), so nothing appends a
// tool message here — the batched report is the only delivery. Returns the
// wake reason ("completed" or "note") and the runtime activations of failed
// children.
func awaitBackgroundDelegations(ctx workflow.Context, activityCtx workflow.Context, state *eventState, messages *[]llm.Message, bgs *[]*pendingDelegation, subtree *subtreeTotals, project string) (string, []runtimeActivation, error) {
	if len(*bgs) == 0 {
		return "", nil, nil
	}
	// Fast path: children that resolved while the turn was still executing —
	// no waiting, just the batch.
	ready := 0
	for _, pending := range *bgs {
		if pending.future.IsReady() {
			ready++
		}
	}
	workflow.GetLogger(ctx).Debug("background delegation wait state", "pending", len(*bgs), "ready", ready)
	wakeReason := ""
	if ready == 0 {
		selector := workflow.NewSelector(ctx)
		wakeReason := ""
		for _, pending := range *bgs {
			pending := pending
			selector.AddFuture(pending.future, func(workflow.Future) {
				if wakeReason == "" {
					wakeReason = "completed"
				}
			})
		}
		selector.AddReceive(workflow.GetSignalChannel(ctx, UserNoteSignal), func(workflow.ReceiveChannel, bool) {
			if wakeReason == "" {
				wakeReason = "note"
			}
		})
		selector.Select(ctx)
	}
	if wakeReason == "" {
		wakeReason = "completed"
	}

	// Drain EVERY child already resolved at wake time: one wake-up, one
	// batched report — not one message per delegation. Settled children leave
	// the registry; still-running ones keep their FIFO order.
	lines := make([]string, 0, len(*bgs))
	var activations []runtimeActivation
	keep := make([]*pendingDelegation, 0, len(*bgs))
	for _, pending := range *bgs {
		if !pending.future.IsReady() {
			keep = append(keep, pending)
			continue
		}
		line, activation, settleErr := settleBackgroundDelegation(ctx, activityCtx, state, project, pending, subtree)
		if settleErr != nil {
			return "", nil, settleErr
		}
		lines = append(lines, line)
		if activation != nil {
			activations = append(activations, *activation)
		}
	}
	*bgs = keep

	stillRunning := make([]string, 0, len(*bgs))
	for _, pending := range *bgs {
		stillRunning = append(stillRunning, "- run "+pending.childRunID+" (\""+pending.agentID+"\")")
	}
	slices.Sort(stillRunning)

	var message string
	if len(lines) > 0 {
		message = "[Background delegations report]\n" + strings.Join(lines, "\n")
		if len(stillRunning) > 0 {
			message += "\n\nStill running in the background:\n" + strings.Join(stillRunning, "\n")
		}
		message += "\n\nIncorporate these results and continue."
	} else {
		// Woken by a note before any child resolved: the note itself is
		// appended by the caller's notes path; this marker keeps the wake
		// visible in the conversation.
		message = "[Background delegations] Still running:\n" + strings.Join(stillRunning, "\n")
	}
	*messages = append(*messages, llm.Message{Role: "user", Content: message})
	return wakeReason, activations, nil
}

// settleBackgroundDelegation journals one resolved background child and
// returns its report line. The failure path classifies the child's effects
// exactly like the blocking await (docs/failure-reconciliation.md); success
// adds the child's spend to the subtree rollup so run.completed totals stay
// honest.
func settleBackgroundDelegation(ctx workflow.Context, activityCtx workflow.Context, state *eventState, project string, pending *pendingDelegation, subtree *subtreeTotals) (string, *runtimeActivation, error) {
	var child RunResult
	childErr := pending.future.Get(ctx, &child)
	if childErr == nil {
		subtree.tokens += child.TotalTokens
		subtree.costUSD += child.CostUSD
	}
	if childErr != nil {
		if ctx.Err() != nil {
			return "", nil, childErr
		}
		// The child is terminal now, so its whole event stream is already in
		// the journal — classify it the same way the blocking await does.
		summaryCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 40 * time.Second, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 10 * time.Second, MaximumAttempts: 3}})
		var summary ChildRunSummary
		summaryErr := workflow.ExecuteActivity(summaryCtx, ActivitySummarizeChildRun, ChildRunSummaryRequest{Project: project, RunID: pending.childRunID}).Get(ctx, &summary)
		if summaryErr != nil && ctx.Err() != nil {
			return "", nil, summaryErr
		}
		effect := "uncertain"
		if summaryErr == nil {
			switch {
			case summary.Unresolved > 0:
				effect = "uncertain"
			case summary.Total > 0:
				effect = "occurred"
			default:
				effect = "none"
			}
		}
		delegationFailed := map[string]any{"operation_id": pending.operationID, "child_run_id": pending.childRunID, "agent_id": pending.agentID, "error_type": "delegated_run_failed", "error": boundedFailureDetail(childErr), "background": true}
		toolFailedData := map[string]any{"operation_id": pending.operationID, "arguments_hash": pending.argumentsHash, "tool": "delegate", "error_type": "delegated_run_failed", "effect": effect, "child_run_id": pending.childRunID, "background": true}
		if summaryErr == nil {
			delegationFailed["child_ops_total"] = summary.Total
			delegationFailed["child_ops_unresolved"] = summary.Unresolved
			toolFailedData["child_ops_total"] = summary.Total
			toolFailedData["child_ops_unresolved"] = summary.Unresolved
		}
		if err := emit(activityCtx, state, "delegation.failed", delegationFailed); err != nil {
			return "", nil, err
		}
		if err := emit(activityCtx, state, "tool.failed", toolFailedData); err != nil {
			return "", nil, err
		}
		activation := runtimeActivation{Trigger: "tool.failed", Tool: "delegate", ErrorClass: "delegated_run_failed", ToolResult: boundedFailureDetail(childErr), SourceID: pending.operationID}
		line := fmt.Sprintf("- run %s (\"%s\") FAILED: %s", pending.childRunID, pending.agentID, boundedFailureDetail(childErr))
		return line, &activation, nil
	}
	if err := emit(activityCtx, state, "delegation.completed", map[string]any{"operation_id": pending.operationID, "child_run_id": pending.childRunID, "agent_id": pending.agentID, "child_status": child.Status, "turns": child.Turns, "background": true}); err != nil {
		return "", nil, err
	}
	answer, _ := BoundedNarrative(child.Answer)
	content := "Delegated agent \"" + pending.agentID + "\" (run " + pending.childRunID + ") finished with status " + child.Status + " after " + strconv.Itoa(child.Turns) + " turns."
	if err := emit(activityCtx, state, "tool.completed", map[string]any{"operation_id": pending.operationID, "arguments_hash": pending.argumentsHash, "tool": "delegate", "background": true, "child_run_id": pending.childRunID, "output": compactJSON(content, 1000)}); err != nil {
		return "", nil, err
	}
	line := fmt.Sprintf("- run %s (\"%s\") finished with status %s after %d turns. Final answer:\n  %s", pending.childRunID, pending.agentID, child.Status, child.Turns, strings.ReplaceAll(answer, "\n", "\n  "))
	return line, nil, nil
}

// runningPlanChildren lists the plan's still-running children: the awaited
// one plus everything else in flight (a note is relevant to all of them —
// the user does not address children by id).
func runningPlanChildren(inflight []*planPendingTask, awaited *planPendingTask) []string {
	ids := make([]string, 0, len(inflight)+1)
	if awaited != nil {
		ids = append(ids, awaited.childRunID)
	}
	for _, task := range inflight {
		ids = append(ids, task.childRunID)
	}
	return ids
}

// forwardUserNotesToChildren implements mid-delegation steering: while the
// lead is blocked waiting on child workflows, a chat addendum must reach the
// working children at their own nearest turn — not after the whole
// delegation lands. Each still-running child gets the note signalled into
// its own kernel.user_note mailbox (the same drain it applies to its human
// notes); the lead journals run.user_note with forwarded_to so its model
// sees at the next turn what was asked meanwhile. Notes whose children all
// finished already stay lead-only — the delegation is done, the note is an
// ordinary addendum to the lead's conversation.
func forwardUserNotesToChildren(ctx workflow.Context, activityCtx workflow.Context, state *eventState, turn int, notes []UserNote, childRunIDs []string) error {
	if len(notes) == 0 {
		return nil
	}
	for i := range notes {
		var forwarded, failed []string
		// The forward carries its own framing: children must assess relevance
		// to their own subtask instead of answering 'not my job'.
		forwardedNote := notes[i]
		forwardedNote.Text = forwardNotePrefix + strings.TrimSpace(notes[i].Text)
		for _, childRunID := range childRunIDs {
			future := workflow.SignalExternalWorkflow(ctx, WorkflowID(state.run.SourceID, state.run.Project, childRunID), "", UserNoteSignal, forwardedNote)
			if err := future.Get(ctx, nil); err != nil {
				// Unregistered/closed child: it finished between the drain and
				// the signal — not a delivery failure of the note itself, the
				// lead still records it below.
				failed = append(failed, childRunID)
			} else {
				forwarded = append(forwarded, childRunID)
			}
		}
		truncated := strings.TrimSpace(notes[i].Text)
		if len(truncated) > 4096 {
			truncated = truncated[:4096]
		}
		data := map[string]any{"turn": turn, "actor_id": notes[i].ActorID, "text": truncated, "forwarded": true}
		if len(forwarded) > 0 {
			data["forwarded_to"] = forwarded
		}
		if len(failed) > 0 {
			data["forward_failed"] = failed
		}
		if err := emit(activityCtx, state, "run.user_note", data); err != nil {
			return err
		}
	}
	return nil
}

// appendForwardedNotes appends already-forwarded notes to the lead's
// conversation so its model meets them at the next built turn (append-only
// history keeps the prompt-cache prefix stable).
func appendForwardedNotes(messages *[]llm.Message, notes []UserNote) {
	for _, note := range notes {
		*messages = append(*messages, userNoteMessage(note))
	}
}

func userNoteMessage(note UserNote) llm.Message {
	return llm.Message{Role: "user", Content: userNotePrefix + strings.TrimSpace(note.Text)}
}

// appendUserNotes journals each note as run.user_note and appends it to the
// conversation. Notes land at turn boundaries only: `messages` stays
// append-only, so the prompt-cache prefix keeps its byte-stability, and the
// model meets the addendum at the earliest turn that has not been built yet.
// The returned count tells the caller whether the run should continue
// instead of finishing.
func appendUserNotes(activityCtx workflow.Context, state *eventState, turn int, messages *[]llm.Message, notes []UserNote) (int, error) {
	count := 0
	for _, note := range notes {
		truncated := strings.TrimSpace(note.Text)
		if len(truncated) > 4096 {
			truncated = truncated[:4096]
		}
		if err := emit(activityCtx, state, "run.user_note", map[string]any{"turn": turn, "actor_id": note.ActorID, "text": truncated}); err != nil {
			return count, err
		}
		*messages = append(*messages, userNoteMessage(note))
		count++
	}
	return count, nil
}

// dropUserNotes journals notes that can no longer reach the model — the turn
// or policy budget is exhausted and no further turn will be built — as
// run.note_dropped. Mid-run user input must never vanish silently.
func dropUserNotes(ctx workflow.Context, activityCtx workflow.Context, state *eventState, turn int) error {
	for _, note := range state.pendingUserNotes(ctx) {
		truncated := strings.TrimSpace(note.Text)
		if len(truncated) > 4096 {
			truncated = truncated[:4096]
		}
		if err := emit(activityCtx, state, "run.note_dropped", map[string]any{"turn": turn, "actor_id": note.ActorID, "text": truncated, "reason": "budget_exhausted"}); err != nil {
			return err
		}
	}
	return nil
}

// recordEventLocalChangeID is the GetVersion change id gating emit's event
// transport (docs/failure-model.md replay rules): version 1 journals runtime
// events through a local activity running inside the workflow task process —
// RecordEvent is a fast outbox insert with no heartbeat, so N events collapse
// into the workflow tasks that already exist instead of costing one server
// round-trip per event. Both AgentRun and KnowledgeExtractionWorkflow call
// GetVersion with this id; the change id is shared, the gate position is
// fixed per workflow.
const recordEventLocalChangeID = "record-event-local"

// recordEventLocalVersion is the newest gate version; it only ever grows.
const recordEventLocalVersion workflow.Version = 1

// RecordEventLocal carries the RecordEvent implementation into the workflow
// package: the Activities instance is built at worker start with its outbox
// dependency, so workflow code cannot reference the method value directly.
// Local activities execute in-process against this function and need no
// registration. Nil keeps the queued ExecuteActivity transport.
var RecordEventLocal func(ctx context.Context, item observation.Event) error

// SetRecordEventLocal wires the production transport. Call it in the worker
// bootstrap next to RegisterActivityWithOptions(activities.RecordEvent, ...)
// with the same Activities instance, before the worker starts serving. The
// wiring must be unconditional and permanent: a history recorded through the
// local path replayed on a binary without the hook would take the
// ExecuteActivity fallback and fail the determinism check.
func SetRecordEventLocal(f func(context.Context, observation.Event) error) {
	RecordEventLocal = f
}

type eventState struct {
	userNoteIDs map[string]struct{}
	// controlSignalIDs dedupes kernel.pause / kernel.resume deliveries by
	// intervention id (the same contract as userNoteIDs for user notes).
	controlSignalIDs map[string]struct{}
	run              RunInput
	frame            string
	parentFrame      string
	sequence         int
	eventScope       string
	previousEventID  string
	recordLocal      workflow.Version
	// budgets is the run-pinned harness snapshot: workflow decisions that
	// flip commands (compaction trigger, payload guard) must replay
	// identically even when installation settings change mid-run.
	budgets harness.Budgets
}

// budget returns the pinned harness budgets, falling back to the compile-time
// defaults for states built without a pin (tests, helper workflows).
func (s *eventState) budget() harness.Budgets {
	if s.budgets.MaxModelRequestBytes == 0 {
		return harness.DefaultBudgets()
	}
	return s.budgets
}

func emit(ctx workflow.Context, state *eventState, kind string, data map[string]any) error {
	state.sequence++
	if data == nil {
		data = map[string]any{}
	}
	data["frame_id"] = state.frame
	data["parent_frame_id"] = state.parentFrame
	if state.run.ParentRunID != "" {
		data["parent_run_id"] = state.run.ParentRunID
	}
	data["sequence"] = state.sequence
	eventID := fmt.Sprintf("%s/event/%06d", state.eventScope, state.sequence)
	if state.previousEventID != "" {
		data["caused_by"] = []string{state.previousEventID}
	}
	item := observation.Event{
		Schema: observation.Schema, EventID: eventID, OccurredAt: workflow.Now(ctx).UTC(),
		Source:  observation.Source{ID: state.run.SourceID, Integration: "temporality-agent-kernel", Version: "0.1"},
		Context: observation.Context{Project: state.run.Project, Run: state.run.RunID, Task: state.run.TaskID, Actor: observation.Actor{ID: state.run.ActorID, Type: "agent"}, ParentEventID: state.previousEventID},
		Type:    kind, Data: data,
	}
	// Version 1 of the record-event-local gate journals through a local
	// activity when the worker injected the RecordEvent implementation; a nil
	// hook (or an older gated history) keeps the queued activity transport.
	// The whole deterministic bookkeeping above runs before either transport.
	if state.recordLocal == recordEventLocalVersion && RecordEventLocal != nil {
		localCtx := workflow.WithLocalActivityOptions(ctx, workflow.LocalActivityOptions{
			ScheduleToCloseTimeout: 2 * time.Minute,
			RetryPolicy:            &temporal.RetryPolicy{InitialInterval: 500 * time.Millisecond, BackoffCoefficient: 2, MaximumInterval: 5 * time.Second, MaximumAttempts: 3},
		})
		if err := workflow.ExecuteLocalActivity(localCtx, RecordEventLocal, item).Get(ctx, nil); err != nil {
			return err
		}
	} else if err := workflow.ExecuteActivity(ctx, ActivityRecordEvent, item).Get(ctx, nil); err != nil {
		return err
	}
	state.previousEventID = eventID
	return nil
}

func emitKnowledge(ctx workflow.Context, state *eventState, id, proposition, operationID string, args map[string]any) error {
	data := map[string]any{"knowledge_id": id, "proposition": proposition, "kind": "claim", "operation_id": operationID, "arguments_hash": operationArgumentsHash(args)}
	// Skill linkage: knowledge born from applying a skill points at the skill
	// (and optionally the capability) so memory stays navigable per skill
	// without ever modifying the skill itself (docs/living-skills.md §14-16).
	if skillID, _ := args["skill_id"].(string); skillID != "" {
		data["skill_id"] = skillID
	}
	if capability, _ := args["capability"].(string); capability != "" {
		data["capability"] = capability
	}
	var evidence []observation.Evidence
	if raw, ok := args["evidence"].([]any); ok {
		for _, value := range raw {
			if ref, ok := value.(string); ok && ref != "" {
				evidence = append(evidence, observation.Evidence{Ref: ref, Type: "artifact"})
			}
		}
	}
	return emitKnowledgeEvent(ctx, state, "knowledge.proposed", data, evidence)
}

// emitExecutionObservation records a heuristic knowledge event for a
// successful verification or build command. The observation identity is
// project-scoped and stable, so the authoritative projection decides the
// semantics: an unknown command outcome is proposed once, a repeated success
// of a proposed observation confirms it, and later successes record reuse.
// Terminal states (corrected, superseded, invalidated) emit nothing: the
// runtime tool.completed event already carries the fact.
func emitExecutionObservation(ctx workflow.Context, state *eventState, proposal *executionObservation, operationID, argumentsHash string) error {
	lookupCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 20 * time.Second, ScheduleToCloseTimeout: 20 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 2}})
	var lookup KnowledgeLookupResult
	if err := workflow.ExecuteActivity(lookupCtx, ActivityKnowledgeLookup, KnowledgeLookupQuery{Project: state.run.Project, KnowledgeID: proposal.KnowledgeID}).Get(ctx, &lookup); err != nil {
		// Without an authoritative lookup the kernel cannot know whether this
		// observation already exists; proposing blindly could duplicate a node.
		// The execution fact remains recorded as a runtime event.
		return nil
	}
	evidence := []observation.Evidence{{Ref: operationID, Type: "execution"}}
	switch {
	case !lookup.Exists:
		data := map[string]any{"knowledge_id": proposal.KnowledgeID, "proposition": proposal.Proposition, "kind": "observation", "policy_id": proposal.Policy, "command": proposal.Command, "command_class": proposal.Class, "topics": []string{proposal.Class}, "exit_code": 0, "operation_id": operationID, "arguments_hash": argumentsHash}
		return emitKnowledgeEvent(ctx, state, "knowledge.proposed", data, evidence)
	case lookup.State == "proposed" || lookup.State == "challenged":
		data := map[string]any{"knowledge_id": proposal.KnowledgeID, "rule": ReverificationRule, "operation_id": operationID, "arguments_hash": argumentsHash, "command": proposal.Command}
		return emitKnowledgeEvent(ctx, state, "knowledge.confirmed", data, evidence)
	case lookup.State == "confirmed":
		data := map[string]any{"knowledge_id": proposal.KnowledgeID, "rule": ReuseRule, "operation_id": operationID, "arguments_hash": argumentsHash, "command": proposal.Command}
		return emitKnowledgeEvent(ctx, state, "knowledge.used", data, evidence)
	}
	return nil
}

// KnowledgeExtractionWorkflowName is the detached extraction workflow a
// finished run hands off to (see startKnowledgeExtraction).
const KnowledgeExtractionWorkflowName = "KnowledgeExtraction"

// KnowledgeExtractionInput carries the finished run's identity plus the
// continuation point of its event chain: the child appends to the same journal
// scope, so it must know the last sequence number and event id the parent used
// instead of restarting from event/000001.
type KnowledgeExtractionInput struct {
	Run             RunInput
	Scope           string
	ParentFrame     string
	Sequence        int
	PreviousEventID string
}

// startKnowledgeExtraction hands the finished run over to a detached
// KnowledgeExtraction child workflow. The run's terminal status must not wait
// for the extraction model call (measured at 43-84s in live runs): everyone —
// the run status API, the SSE stream, the chat UI — learns the run is done the
// moment this workflow completes, so extraction runs asynchronously and
// continues the run's event chain on its own. Only the child's start is
// awaited (a scheduling guarantee); its completion is best-effort, exactly as
// extraction failures were best-effort before. If the child cannot even be
// started, a knowledge.extraction.failed event records the miss so the journal
// never shows a silently skipped extraction.
func startKnowledgeExtraction(ctx workflow.Context, activityCtx workflow.Context, state *eventState, input RunInput) {
	if input.SkipKnowledge {
		return
	}
	childInput := KnowledgeExtractionInput{
		Run:             input,
		Scope:           state.eventScope,
		ParentFrame:     state.frame,
		Sequence:        state.sequence,
		PreviousEventID: state.previousEventID,
	}
	childCtx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{
		WorkflowID:            extractionWorkflowID(input.SourceID, input.Project, input.RunID),
		ParentClosePolicy:     enums.PARENT_CLOSE_POLICY_ABANDON,
		WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
	})
	future := workflow.ExecuteChildWorkflow(childCtx, KnowledgeExtractionWorkflowName, childInput)
	var exec workflow.Execution
	if startErr := future.GetChildWorkflowExecution().Get(ctx, &exec); startErr != nil {
		_ = emit(activityCtx, state, extractionFailedEvent, map[string]any{
			"extraction_id":     extractionIdentity(input.RunID),
			"extractor_version": ExtractorVersion,
			"error_type":        "start_failed",
			"error":             boundedFailureDetail(startErr),
		})
	}
}

// KnowledgeExtractionWorkflow replays a finished run through the knowledge
// extractor. It is fully detached from the run workflow: the run completed
// before this started and its result is already with the user. The workflow
// only produces best-effort knowledge events; every failure is contained and
// recorded as knowledge.extraction.failed.
func KnowledgeExtractionWorkflow(ctx workflow.Context, input KnowledgeExtractionInput) error {
	// Same record-event-local gate as AgentRun and always the first command of
	// this workflow: the extraction journals its summary and failure events
	// through emit, so its histories need the transport gate in a fixed
	// position before anything else can branch on run configuration.
	recordLocal := workflow.GetVersion(ctx, recordEventLocalChangeID, workflow.DefaultVersion, recordEventLocalVersion)
	if input.Run.SkipKnowledge {
		return nil
	}
	// Same default as AgentRun: the handoff always carries the parent's source
	// id, but a defensive default keeps standalone executions valid.
	if input.Run.SourceID == "" {
		input.Run.SourceID = "temporality-agent-kernel"
	}
	activityCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout:    4 * time.Minute,
		ScheduleToCloseTimeout: 5 * time.Minute,
		RetryPolicy:            &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 10 * time.Second, MaximumAttempts: 3},
	})
	state := &eventState{
		run:             input.Run,
		frame:           input.Run.RunID + "/extraction",
		parentFrame:     input.ParentFrame,
		sequence:        input.Sequence,
		eventScope:      input.Scope,
		previousEventID: input.PreviousEventID,
		recordLocal:     recordLocal,
	}
	runKnowledgeExtraction(ctx, activityCtx, state, input.Run)
	return nil
}

// extractionWorkflowID is deterministic per run and extractor version: a
// duplicate start (parent workflow replay) is rejected as already exists,
// while bumping ExtractorVersion deliberately opens a new id so every
// finished run becomes eligible for re-extraction under the new version.
func extractionWorkflowID(sourceID, project, runID string) string {
	digest := sha256.Sum256([]byte(sourceID + "\x00" + project + "\x00" + runID + "\x00" + ExtractorVersion))
	return fmt.Sprintf("knowledge-extraction/%x", digest[:16])
}

// ExtractionWorkflowIDPublic exposes the deterministic extraction workflow id
// to the server package: the external-agents kickoff starts the same workflow
// native runs use, so REJECT_DUPLICATE keeps one extraction per run for both
// paths (and a re-extraction under a bumped ExtractorVersion opens a new id
// for native and external runs alike).
func ExtractionWorkflowIDPublic(sourceID, project, runID string) string {
	return extractionWorkflowID(sourceID, project, runID)
}

// runKnowledgeExtraction replays the finished run through the knowledge
// extractor (docs/knowledge-extraction.md): one model call over the compact
// trajectory produces 0..N candidates that are emitted as knowledge.proposed
// with evidence, or strengthen already-projected nodes. Extraction is strictly
// best-effort — any failure is recorded as knowledge.extraction.failed and the
// run's own result stays untouched.
func runKnowledgeExtraction(ctx workflow.Context, activityCtx workflow.Context, state *eventState, input RunInput) {
	if input.SkipKnowledge {
		return
	}
	extractionID := extractionIdentity(input.RunID)
	if err := emit(activityCtx, state, extractionStartedEvent, map[string]any{"extraction_id": extractionID, "extractor_version": ExtractorVersion}); err != nil {
		return
	}
	// Extraction is best-effort, but that must not mean "fails on the first
	// transient blip": the journal's ~30s token-reload window after a kernel
	// restart and flaky providers are both transient conditions. Three attempts
	// with 10s initial backoff ride them out; ScheduleToClose is raised so the
	// last attempt still gets a full StartToClose window.
	extractCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 7 * time.Minute, ScheduleToCloseTimeout: 15 * time.Minute, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 2, InitialInterval: 10 * time.Second, BackoffCoefficient: 2.0}})
	var extraction KnowledgeExtractResult
	if err := workflow.ExecuteActivity(extractCtx, ActivityExtractKnowledge, KnowledgeExtractRequest{Project: input.Project, RunID: input.RunID, TaskID: input.TaskID, ActorID: input.ActorID, Prompt: input.Prompt, ExtractionID: extractionID, Model: input.Model}).Get(ctx, &extraction); err != nil {
		_ = emit(activityCtx, state, extractionFailedEvent, map[string]any{"extraction_id": extractionID, "extractor_version": ExtractorVersion, "error": boundedFailureDetail(err)})
		return
	}
	if extraction.Skipped {
		_ = emit(activityCtx, state, extractionCompletedEvent, map[string]any{"extraction_id": extractionID, "extractor_version": ExtractorVersion, "skipped": "already_extracted"})
		return
	}
	// Hint feedback closes the retrieval loop: every hint offered to this run is
	// classified as used or ignored from the run's own output, so reuse counts
	// and aging reflect actual influence (docs/knowledge-evolution.md §2 Hint).
	for _, hint := range extraction.HintFeedback {
		eventType := "hint.ignored"
		data := map[string]any{"hint_id": hint.HintID, "knowledge_id": hint.KnowledgeID, "proposition": hint.Proposition, "matcher": "hint-usage-lexical.v1"}
		if hint.Used {
			eventType = "hint.used"
			data["matched_by"] = hint.MatchedBy
		}
		if err := emit(activityCtx, state, eventType, data); err != nil {
			return
		}
	}
	// Judged outcomes close the usefulness loop (plan-priming-relevance.md
	// §11): used ≠ helpful, so the extractor's verdict is a separate event the
	// projection aggregates into the knowledge's B4 ranking factor. matched_by
	// travels along (joined from the offered hints) so the tier effectiveness
	// report (docs/supervisor-model.md §6.6) can split helpful/harmful rates
	// by matcher tier — semantic versus lexical.
	feedbackByKnowledge := map[string]string{}
	for _, hint := range extraction.HintFeedback {
		if len(hint.MatchedBy) > 0 && hint.MatchedBy[0] != "" {
			feedbackByKnowledge[hint.KnowledgeID] = hint.MatchedBy[0]
		}
	}
	for _, outcome := range extraction.HintOutcomes {
		data := map[string]any{"hint_id": outcome.HintID, "knowledge_id": outcome.KnowledgeID, "outcome": outcome.Outcome, "matcher": "extraction-judgment.v1"}
		if outcome.Reason != "" {
			// The run's justification becomes the recorded confirmation/
			// refutation in the knowledge history (and the caution text of a
			// challenged hint).
			data["reason"] = outcome.Reason
		}
		if tier, ok := feedbackByKnowledge[outcome.KnowledgeID]; ok {
			data["matched_by"] = tier
		}
		if err := emit(activityCtx, state, "hint.outcome", data); err != nil {
			return
		}
	}
	lookupCtx := workflow.WithActivityOptions(activityCtx, workflow.ActivityOptions{StartToCloseTimeout: 20 * time.Second, ScheduleToCloseTimeout: 20 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 2}})
	proposed, strengthened, challenged := 0, 0, 0
	for _, candidate := range extraction.Candidates {
		if emitExtractedKnowledge(ctx, activityCtx, lookupCtx, state, input, extractionID, candidate) {
			if candidate.Existing {
				strengthened++
			} else {
				proposed++
			}
		}
		if candidate.Contradicts != "" && emitContradictionChallenge(ctx, activityCtx, lookupCtx, state, input, extractionID, candidate) {
			challenged++
		}
	}
	aged := 0
	for _, item := range extraction.Aging {
		if emitAgingChallenge(ctx, activityCtx, lookupCtx, state, input, extractionID, item) {
			aged++
		}
	}
	_ = emit(activityCtx, state, extractionCompletedEvent, map[string]any{
		"extraction_id":      extractionID,
		"extractor_version":  ExtractorVersion,
		"candidates_count":   len(extraction.Candidates),
		"proposed":           proposed,
		"strengthened":       strengthened,
		"challenged":         challenged,
		"aged":               aged,
		"duplicates_skipped": extraction.Duplicates,
		"invalid_skipped":    extraction.Invalid,
		"duration_ms":        extraction.DurationMs,
		"model":              extraction.Model,
	})
}

// emitExtractedKnowledge records one candidate. New ids are proposed with
// their evidence; ids that already exist are strengthened — a fresh lookup
// decides between confirming a proposal and recording reuse of confirmed
// knowledge, mirroring the execution-observation semantics. Terminal states
// emit nothing: the runtime events already carry the fact.
func emitExtractedKnowledge(ctx workflow.Context, activityCtx workflow.Context, lookupCtx workflow.Context, state *eventState, input RunInput, extractionID string, candidate KnowledgeCandidate) bool {
	evidence := make([]observation.Evidence, 0, len(candidate.Evidence))
	for _, ref := range candidate.Evidence {
		evidence = append(evidence, observation.Evidence{Ref: ref, Type: "event"})
	}
	if !candidate.Existing {
		data := map[string]any{"knowledge_id": candidate.KnowledgeID, "proposition": candidate.Proposition, "kind": candidate.Kind, "producer": "knowledge-extractor", "extractor_version": ExtractorVersion, "extraction_id": extractionID}
		if candidate.Confidence > 0 {
			data["confidence"] = candidate.Confidence
		}
		if len(candidate.Topics) > 0 {
			data["topics"] = candidate.Topics
		}
		if len(candidate.Entities) > 0 {
			data["entities"] = candidate.Entities
		}
		return emitKnowledgeEvent(activityCtx, state, "knowledge.proposed", data, evidence) == nil
	}
	var lookup KnowledgeLookupResult
	if err := workflow.ExecuteActivity(lookupCtx, ActivityKnowledgeLookup, KnowledgeLookupQuery{Project: input.Project, KnowledgeID: candidate.KnowledgeID}).Get(ctx, &lookup); err != nil {
		// Without an authoritative lookup the kernel cannot know the node's
		// current state; strengthening blindly could break its lifecycle.
		return false
	}
	switch lookup.State {
	case "proposed", "challenged":
		data := map[string]any{"knowledge_id": candidate.KnowledgeID, "proposition": candidate.Proposition, "rule": ExtractionReverificationRule, "extractor_version": ExtractorVersion, "extraction_id": extractionID}
		// Re-derivation may be the first extraction under v4+: the confirm
		// event carries areas so the projection can backfill an older node.
		if len(candidate.Topics) > 0 {
			data["topics"] = candidate.Topics
		}
		if len(candidate.Entities) > 0 {
			data["entities"] = candidate.Entities
		}
		return emitKnowledgeEvent(activityCtx, state, "knowledge.confirmed", data, evidence) == nil
	case "confirmed":
		data := map[string]any{"knowledge_id": candidate.KnowledgeID, "proposition": candidate.Proposition, "rule": ExtractionReuseRule, "extractor_version": ExtractorVersion, "extraction_id": extractionID}
		return emitKnowledgeEvent(activityCtx, state, "knowledge.used", data, evidence) == nil
	}
	return false
}

// emitContradictionChallenge marks knowledge the run directly disproved
// (docs/knowledge-evolution.md, scenario C). A fresh lookup guards the
// transition — a terminal or unknown node is skipped instead of poisoning the
// projection. The corrected fact itself was proposed by the caller separately;
// the challenge keeps the stale item alive as "challenged" (offered with
// caution) until a human or a later re-derivation settles it.
func emitContradictionChallenge(ctx workflow.Context, activityCtx workflow.Context, lookupCtx workflow.Context, state *eventState, input RunInput, extractionID string, candidate KnowledgeCandidate) bool {
	var lookup KnowledgeLookupResult
	if err := workflow.ExecuteActivity(lookupCtx, ActivityKnowledgeLookup, KnowledgeLookupQuery{Project: input.Project, KnowledgeID: candidate.Contradicts}).Get(ctx, &lookup); err != nil {
		return false
	}
	if !lookup.Exists || terminalKnowledgeState(lookup.State) {
		return false
	}
	data := map[string]any{
		"knowledge_id":      candidate.Contradicts,
		"proposition":       lookup.Proposition,
		"rule":              ExtractionContradictionRule,
		"contradicted_by":   candidate.KnowledgeID,
		"reason":            "contradicted by extraction: " + candidate.Proposition,
		"extractor_version": ExtractorVersion,
		"extraction_id":     extractionID,
	}
	evidence := make([]observation.Evidence, 0, len(candidate.Evidence))
	for _, ref := range candidate.Evidence {
		evidence = append(evidence, observation.Evidence{Ref: ref, Type: "event"})
	}
	return emitKnowledgeEvent(activityCtx, state, "knowledge.challenged", data, evidence) == nil
}

// emitAgingChallenge retires a stale proposal (rule aging.v1): knowledge that
// stayed "proposed" past AgingThreshold without a single use. Only still-proposed
// items are challenged — anything confirmed, already challenged or terminal
// between the sweep and now must not be touched. Challenged items keep being
// offered with caution and re-confirm on the next re-derivation, so aging is
// reversible, not a death sentence.
func emitAgingChallenge(ctx workflow.Context, activityCtx workflow.Context, lookupCtx workflow.Context, state *eventState, input RunInput, extractionID string, aging AgingCandidate) bool {
	var lookup KnowledgeLookupResult
	if err := workflow.ExecuteActivity(lookupCtx, ActivityKnowledgeLookup, KnowledgeLookupQuery{Project: input.Project, KnowledgeID: aging.KnowledgeID}).Get(ctx, &lookup); err != nil {
		return false
	}
	// Replay-safe state expectation: pre-aging-state candidates carry an empty
	// State and always meant "proposed" — the fallback keeps their recorded
	// command sequence identical.
	expectedState := aging.State
	if expectedState == "" {
		expectedState = "proposed"
	}
	if !lookup.Exists || lookup.State != expectedState {
		return false
	}
	reason := fmt.Sprintf("unconfirmed for %.0f days without any use", aging.AgeDays)
	if expectedState == "confirmed" {
		reason = fmt.Sprintf("confirmed but not re-verified for %.0f days", aging.AgeDays)
	}
	data := map[string]any{
		"knowledge_id":      aging.KnowledgeID,
		"proposition":       lookup.Proposition,
		"rule":              AgingRule,
		"reason":            reason,
		"state":             expectedState,
		"extractor_version": ExtractorVersion,
		"extraction_id":     extractionID,
	}
	return emitKnowledgeEvent(activityCtx, state, "knowledge.challenged", data, nil) == nil
}

func emitKnowledgeEvent(ctx workflow.Context, state *eventState, eventType string, data map[string]any, evidence []observation.Evidence) error {
	state.sequence++
	// Kernel proposals are born project-scoped (docs/knowledge-evolution.md
	// §5: locality first); wider scopes happen only via knowledge.promoted.
	if eventType == "knowledge.proposed" && data["scope_kind"] == nil {
		data["scope_kind"] = "project"
	}
	data["frame_id"] = state.frame
	data["parent_frame_id"] = state.parentFrame
	if state.run.ParentRunID != "" {
		data["parent_run_id"] = state.run.ParentRunID
	}
	data["sequence"] = state.sequence
	eventID := fmt.Sprintf("%s/event/%06d", state.eventScope, state.sequence)
	if state.previousEventID != "" {
		data["caused_by"] = []string{state.previousEventID}
	}
	item := observation.Event{Schema: observation.Schema, EventID: eventID, OccurredAt: workflow.Now(ctx).UTC(), Source: observation.Source{ID: state.run.SourceID, Integration: "temporality-agent-kernel", Version: "0.1"}, Context: observation.Context{Project: state.run.Project, Run: state.run.RunID, Task: state.run.TaskID, Actor: observation.Actor{ID: state.run.ActorID, Type: "agent"}, ParentEventID: state.previousEventID}, Type: eventType, Data: data, Evidence: evidence}
	if err := workflow.ExecuteActivity(ctx, ActivityRecordEvent, item).Get(ctx, nil); err != nil {
		return err
	}
	state.previousEventID = eventID
	return nil
}

func KernelTools() []llm.ToolDef {
	return []llm.ToolDef{
		{Name: "echo", Description: "Return a short text value for debugging the harness tool path", Parameters: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []string{"text"}}},
		{Name: "remember", Description: "Record a high-confidence durable conclusion with optional evidence refs. Verification and build outcomes are recorded automatically; use this only for conclusions you are confident in and can ground in evidence. If the conclusion came from applying a skill, include skill_id and capability", Parameters: map[string]any{"type": "object", "properties": map[string]any{"proposition": map[string]any{"type": "string"}, "evidence": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, "skill_id": map[string]any{"type": "string", "description": "Skill this knowledge came from, e.g. deploy-service"}, "capability": map[string]any{"type": "string", "description": "Specific capability of the skill, e.g. verify"}}, "required": []string{"proposition"}}},
		{Name: "remember_many", Description: "Record MANY atomic conclusions in one call — the way to memorize a document, a map, a spec or a domain area. Decompose the material yourself: one self-contained, verifiable fact per item (a hint surfaces one item, not a chapter). Submit batches of up to 50 items; call repeatedly for larger material and report the total to the user", Parameters: map[string]any{"type": "object", "properties": map[string]any{"items": map[string]any{"type": "array", "description": "Atomic facts, one per item", "items": map[string]any{"type": "object", "properties": map[string]any{"proposition": map[string]any{"type": "string", "description": "One self-contained fact, e.g. 'The billing domain is covered by tests A, B, C in e2e/billing/'"}, "evidence": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}, "required": []string{"proposition"}}}}, "required": []string{"items"}}},
		{Name: "request_approval", Description: "Pause this run and request a human decision before a consequential action", Parameters: map[string]any{"type": "object", "properties": map[string]any{"action": map[string]any{"type": "string"}, "reason": map[string]any{"type": "string"}}, "required": []string{"action"}}},
		{Name: "ask_human", Description: "Ask a human a question when you cannot proceed without additional context or a decision. The question must be self-contained: what task you are running, what you have established, what exactly is missing and which options exist. Prefer short structured options over open-ended questions; for structured input beyond one choice, attach a form schema — the human gets a real form to fill. The run pauses until an answer arrives or the timeout expires.", Parameters: map[string]any{"type": "object", "properties": map[string]any{"question": map[string]any{"type": "string", "description": "The exact question for the human, self-contained"}, "recipient": map[string]any{"type": "string", "description": "Logical recipient: a workspace user id/name (user:alice), role:admin, org:<unit-id>, or project_owner. Defaults to the operator who started this run"}, "context": map[string]any{"type": "string", "description": "Brief human-facing background: what you are doing and what you already established"}, "options": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Short answer variants to choose from"}, "schema": map[string]any{"type": "object", "description": "Optional form definition (JSON Schema subset) the human fills instead of free text: {type:'object', properties:{name:{type:'string',minLength:3},priority:{type:'string',enum:['high','normal']},count:{type:'integer',minimum:1,maximum:100},confirm:{type:'boolean'}}, required:['name']}. Supported field types: string (+enum, pattern RE2, minLength/maxLength, format: date/date-time/time/email/url/password), integer/number (+minimum/maximum), boolean, array (+enum = multi-select choices, minItems/maxItems, items format date with minItems=maxItems=2 = date range). Use it to build surveys and structured intake forms. A pattern field MUST carry a title (or description) saying what to enter — the human cannot read regexes. Max 20 fields; the answer arrives as JSON in the response", "properties": map[string]any{}}, "timeout_sec": map[string]any{"type": "integer", "description": "How long to wait for the answer, seconds (max 86400). Runs started from a Matrix thread wait INDEFINITELY unless you set this — pass a TTL whenever you can proceed without the answer; on timeout the timeout_policy applies (fallback = proceed with the safest option, then tell the human via notify_human)"}, "timeout_policy": map[string]any{"type": "string", "enum": []string{"fallback", "fail", "retry", "escalate", "cancel"}, "description": "What happens on timeout: fallback (default) proceeds with the safest option, fail aborts the tool call, retry asks once more, escalate re-asks the project owner, cancel stops the run"}}, "required": []string{"question"}}},
		{Name: "human_contacts", Description: "Find who to ask before ask_human: search workspace users by name, role, job title or org unit, or resolve an escalation target with escalate_for (the nearest org level above that user with active people, falling back to installation admins). Returns contact cards with user_id, job_title, role, org unit and enabled channel types — channel addresses are never exposed, delivery is automatic", Parameters: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string", "description": "Optional substring matched against user name or id"}, "role": map[string]any{"type": "string", "description": "Filter by workspace role: admin, operator, writer, reader"}, "org_unit_id": map[string]any{"type": "string", "description": "Filter by org unit id (the exact unit, not its subtree)"}, "job_title": map[string]any{"type": "string", "description": "Filter by job title substring (QA engineer, разработчик) — group address: ask_human recipient title:<job title> fans out to everyone matching"}, "escalate_for": map[string]any{"type": "string", "description": "User id or name: resolve who to escalate to when that user cannot answer"}}}},
		{Name: "send_file", Description: "Deliver a file you produced in the workspace to a human: it is uploaded to their enabled messaging channels (Matrix, Telegram) and appears as a download in the product UI. Use it to hand over reports, archives, generated documents — not for files the user can already find in the repo", Parameters: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string", "description": "Workspace path of the file, e.g. /workspace/report.md"}, "note": map[string]any{"type": "string", "description": "One-line human-facing caption for the file"}, "recipient": map[string]any{"type": "string", "description": "Logical recipient like ask_human: user id/name, role:admin, org:<unit>, project_owner. Defaults to the operator who started this run"}}, "required": []string{"path"}}},
		{Name: "notify_human", Description: "Send a one-way notification to a person's preferred channel (Matrix, Telegram) WITHOUT pausing the run: progress updates, «no answer arrived within the TTL — I proceeded with the safest option», completion notices. Nothing is expected back and no reply is routed back; the run continues immediately. Use ask_human when you need an answer. In a Matrix-thread run the notice lands in the task thread and only the thread owner may be addressed", Parameters: map[string]any{"type": "object", "properties": map[string]any{"message": map[string]any{"type": "string", "description": "The notification text, self-contained: what happened and what you will do next"}, "recipient": map[string]any{"type": "string", "description": "Logical recipient like ask_human: user id/name (user:alice) or project_owner. Defaults to the operator who started this run"}}, "required": []string{"message"}}},
		{Name: "list_triggers", Description: "List all configured triggers (schedules, webhooks, event listeners) for this project", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}},
		{Name: "agents", Description: "List agents available for delegation in this project: exact agent_id values, display names, purpose and capabilities. Ids are not always derivable from display names, so call this before delegate/plan and use the reported agent_id verbatim", Parameters: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string", "description": "Optional substring matched against agent id or name"}}}},
		{Name: "user_info", Description: "Read a workspace user's profile: id, name, email, role, job title and key-value attributes (e.g. git identity git.name/git.email). Defaults to the user this run works for (its initiator). Use it when you need facts about the requester — never guess them and do not ask the human for profile details", Parameters: map[string]any{"type": "object", "properties": map[string]any{"user_id": map[string]any{"type": "string", "description": "User id to read; defaults to the run's initiator (the user you work for)"}}}},
		{Name: "create_trigger", Description: "Create a new trigger to automatically launch agent runs. Types: schedule (cron-based), webhook (HTTP endpoint), event (reacts to journal events).", Parameters: map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}, "type": map[string]any{"type": "string", "enum": []string{"schedule", "webhook", "event"}}, "cron": map[string]any{"type": "string", "description": "Cron expression for schedule triggers, e.g. '0 9 * * 1-5'"}, "prompt": map[string]any{"type": "string", "description": "The prompt sent to the agent when the trigger fires"}, "path": map[string]any{"type": "string", "description": "URL path for webhook triggers"}, "event_type": map[string]any{"type": "string", "description": "Event type to react to for event triggers, e.g. 'tool.failed', 'artifact.review.requested', 'secret.issued'. Fires only on events observed after creation"}, "filter": map[string]any{"type": "object", "description": "Event trigger filters, all must match: actor_id, actor_type, project, data.<field> (exact string match on the event payload)", "additionalProperties": map[string]any{"type": "string"}}, "agent_id": map[string]any{"type": "string", "description": "Agent to use (optional, uses default if empty)"}}, "required": []string{"name", "type", "prompt"}}},
		{Name: "update_trigger", Description: "Update an existing trigger's configuration (enable/disable, change cron, update prompt, etc.)", Parameters: map[string]any{"type": "object", "properties": map[string]any{"trigger_id": map[string]any{"type": "string"}, "enabled": map[string]any{"type": "boolean"}, "cron": map[string]any{"type": "string"}, "prompt": map[string]any{"type": "string"}, "name": map[string]any{"type": "string"}}, "required": []string{"trigger_id"}}},
		{Name: "delete_trigger", Description: "Delete a trigger by ID", Parameters: map[string]any{"type": "object", "properties": map[string]any{"trigger_id": map[string]any{"type": "string"}}, "required": []string{"trigger_id"}}},
		{Name: "skill_search", Description: "List living skills in this project: versioned capability packages (SKILL.md instructions + manifest contract) stored in the skill registry, not files in the repo. Returns id, name, version, capabilities, tools", Parameters: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string", "description": "Optional space-separated keywords; a skill matches when any keyword occurs in id, name, capability or tool (case-insensitive); results are ranked by keyword coverage"}}}},
		{Name: "artifact_search", Description: "Search the reference artifact registry: regulation documents, approved instructions and checklists that skills point at but never inline into the prompt. Returns id, title, description (the applicability condition), provider, size_bytes, status, version, origin_type", Parameters: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string", "description": "Optional space-separated keywords; an artifact matches when any keyword occurs in id, title or description (case-insensitive); results are ranked by keyword coverage"}, "status": map[string]any{"type": "string", "description": "Optional lifecycle filter: approved (established documents), draft, in_review or rejected"}, "kind": map[string]any{"type": "string", "description": "Optional kind filter: reference (regulations, instructions) or work (saga work products)"}}}},
		{Name: "artifact_read", Description: "Read a reference artifact's body in 32 KiB chunks (UTF-8-safe boundaries). Load an artifact when the task matches its description — not preemptively: these documents are long and the budget is yours. skill_inspect lists the artifacts attached to a skill with their applicability notes", Parameters: map[string]any{"type": "object", "properties": map[string]any{"artifact_id": map[string]any{"type": "string", "description": "Artifact id from artifact_search or a skill's artifact listing"}, "offset": map[string]any{"type": "integer", "description": "Byte offset of the next chunk (pass next_offset from the previous call)"}}, "required": []string{"artifact_id"}}},
		{Name: "artifact_feedback", Description: "Read all reviewer annotations for an artifact version, including selected quote, exact text offsets, suggested replacement, comment, and approve/reject marks. Required when revising an artifact from human feedback.", Parameters: map[string]any{"type": "object", "properties": map[string]any{"artifact_id": map[string]any{"type": "string"}, "version": map[string]any{"type": "integer", "description": "Version carrying the annotations"}}, "required": []string{"artifact_id", "version"}}},
		{Name: "artifact_create", Description: "Author a new work product as a draft artifact (requirements, specs, reports, checklists). The markdown body may embed live visuals: fenced blocks with language 'presentation' containing Presentation IR (same catalog as the present tool) are validated at save time and render as embedded images in the web UI and in any exported/downloaded copy of the document. Drafts never enter skills or prompts until a human approves them; origin_run is recorded for you. After creating, hand it to review with artifact_submit", Parameters: map[string]any{"type": "object", "properties": map[string]any{"title": map[string]any{"type": "string", "description": "Human-readable title"}, "id": map[string]any{"type": "string", "description": "Optional registry id (slug); derived from the title when omitted"}, "description": map[string]any{"type": "string", "description": "Applicability condition: when this document matters"}, "content": map[string]any{"type": "string", "description": "Markdown body"}, "mime_type": map[string]any{"type": "string", "description": "Body format (default text/markdown)"}, "kind": map[string]any{"type": "string", "description": "reference (approved docs) or work (saga work product); default work for agent-authored drafts"}, "saga_id": map[string]any{"type": "string", "description": "Saga this work product belongs to (from saga_register)"}}, "required": []string{"title", "content"}}},
		{Name: "artifact_update", Description: "Edit a draft or rejected artifact in place; artifacts in review are locked until the round closes. For an APPROVED artifact pass new_version=true: the approved version stays live and your edit opens as a revision draft — then submit it with artifact_submit for human re-approval. LARGE DOCUMENTS: never resend the whole body — the model output limit truncates a big content mid-call and the entire edit is lost. Patch instead: old_string/new_string replaces one exact fragment (it must occur exactly once — read the current body with artifact_read first), append adds text at the end. Patching happens against the stored body, so the call stays small no matter how big the document is", Parameters: map[string]any{"type": "object", "properties": map[string]any{"artifact_id": map[string]any{"type": "string", "description": "Artifact id to edit"}, "new_version": map[string]any{"type": "boolean", "description": "Approved artifact only: open the edit as a new revision draft instead of editing in place"}, "title": map[string]any{"type": "string", "description": "New title (optional)"}, "description": map[string]any{"type": "string", "description": "New applicability description (optional)"}, "content": map[string]any{"type": "string", "description": "New full body — small documents only (required for new_version without a patch); for anything large use old_string/new_string or append"}, "old_string": map[string]any{"type": "string", "description": "Exact fragment of the current body to replace; must match once"}, "new_string": map[string]any{"type": "string", "description": "Replacement for old_string (may be empty to delete the fragment)"}, "append": map[string]any{"type": "string", "description": "Text to append at the end of the body — the cheap way to grow a large document"}, "kind": map[string]any{"type": "string", "description": "reference or work"}, "saga_id": map[string]any{"type": "string", "description": "Saga link (kept when omitted)"}}, "required": []string{"artifact_id"}}},
		{Name: "artifact_submit", Description: "Submit a draft artifact to human review (202 + review round). Reviewer syntax like ask_human: user:<id>, org:<unit>, role:<role>, project_owner, or a bare user id. The decision is human: approved artifacts may enter skill manifests, rejected ones return as editable drafts", Parameters: map[string]any{"type": "object", "properties": map[string]any{"artifact_id": map[string]any{"type": "string", "description": "Draft artifact id"}, "reviewers": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Who should approve (same recipient syntax as ask_human)"}, "mode": map[string]any{"type": "string", "description": "all (default: everyone must approve) or any (first decision wins)"}, "note": map[string]any{"type": "string", "description": "Why this deserves approval now"}}, "required": []string{"artifact_id", "reviewers"}}},
		{Name: "artifact_deprecate", Description: "Retire an APPROVED reference artifact as outdated («устарел»): it drops out of the default listing and must not be referenced by new work. BLOCKED while a skill manifest still references it — the error names the skills; update those manifests (a new skill version without the reference) or point them at a replacement first. Read-only documents: the body stays readable, only the status changes", Parameters: map[string]any{"type": "object", "properties": map[string]any{"artifact_id": map[string]any{"type": "string", "description": "Approved artifact id to retire"}}, "required": []string{"artifact_id"}}},
		{Name: "artifact_return_to_draft", Description: "Return YOUR OWN submitted artifact to draft when the human asks for rework: the open review round is cancelled and the artifact becomes editable again with artifact_update. Use it when the human says the submitted work needs changes — then edit and re-submit. It never approves anything (artifact_approve does not exist)", Parameters: map[string]any{"type": "object", "properties": map[string]any{"artifact_id": map[string]any{"type": "string", "description": "Artifact id currently on review (in_review)"}, "reason": map[string]any{"type": "string", "description": "Why the rework is needed (goes into the audit trail)"}}, "required": []string{"artifact_id"}}},
		{Name: "todo_list", Description: "List the personal GTD todos of the person who started this run — their «Мой день» board (groups: inbox/next/waiting/someday/done). Read it before planning so your plan matches what they already track. The list is pinned to the run's starter server-side; you can never see anyone else's board", Parameters: map[string]any{"type": "object", "properties": map[string]any{"group": map[string]any{"type": "string", "description": "Optional GTD group filter: inbox, next, waiting, someday or done"}}}},
		{Name: "todo_add", Description: "Add a note to the run starter's personal todo board («Мой день») — use it when the human asks to remember or track a task, errand, plan or idea; capture it verbatim and short. You act for the person who started this run only: there is no way (and no argument) to write into anyone else's board", Parameters: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string", "description": "The note itself — one short line"}, "group": map[string]any{"type": "string", "description": "GTD group: inbox (default), next, waiting, someday or done"}, "note": map[string]any{"type": "string", "description": "Optional longer context (deadline, links, details)"}, "due": map[string]any{"type": "string", "description": "Optional due date YYYY-MM-DD — the task joins their «Сегодня» (Today) list on that day"}}, "required": []string{"text"}}},
		{Name: "todo_update", Description: "Edit one of the run starter's personal todos: rewrite the text or note, set or clear its due date, move it between GTD groups (inbox/next/waiting/someday/done) or change its sort order. Only the arguments you pass change anything — an omitted group never moves the note", Parameters: map[string]any{"type": "object", "properties": map[string]any{"todo_id": map[string]any{"type": "string", "description": "Todo id from todo_list"}, "text": map[string]any{"type": "string", "description": "New note text"}, "note": map[string]any{"type": "string", "description": "New longer context"}, "due": map[string]any{"type": "string", "description": "Due date YYYY-MM-DD; an empty string clears it"}, "group": map[string]any{"type": "string", "description": "Move to this GTD group: inbox, next, waiting, someday or done"}, "sort": map[string]any{"type": "integer", "description": "Order within the group (lower first)"}}, "required": []string{"todo_id"}}},
		{Name: "todo_done", Description: "Mark one of the run starter's personal todos as done (moves it to the done group). Call it when a tracked task you executed is finished — it keeps their «Мой день» board truthful", Parameters: map[string]any{"type": "object", "properties": map[string]any{"todo_id": map[string]any{"type": "string", "description": "Todo id from todo_list"}}, "required": []string{"todo_id"}}},
		{Name: "todo_delete", Description: "Delete one of the run starter's personal todos permanently — only when they ask to remove a note", Parameters: map[string]any{"type": "object", "properties": map[string]any{"todo_id": map[string]any{"type": "string", "description": "Todo id from todo_list"}}, "required": []string{"todo_id"}}},
		{Name: "secret_list", Description: "List the secrets granted to this agent: names and descriptions only, never values. Granted secrets are injected automatically as SECRET_<NAME> environment variables into every run_command call — reference them from env, do not paste literals", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}},
		{Name: "knowledge_lookup", Description: "Fetch the full knowledge item (proposition, state, topics, entities, evidence, history) by its knowledge_id. Priming cues carry a knowledge_id handle; call this when a compact cue matters to your task and you need the grounds, details or lifecycle behind it", Parameters: map[string]any{"type": "object", "properties": map[string]any{"knowledge_id": map[string]any{"type": "string", "description": "The knowledge_id from a priming cue or a prior run"}}, "required": []string{"knowledge_id"}}},
		{Name: "knowledge_explore", Description: "Research the project knowledge base (not priming): orient maps topic areas for a fuzzy question, search finds knowledge by approximate meaning (RU/EN word forms, identifiers), expand walks relations from knowledge ids, trace rebuilds an item's lifecycle history, compare surfaces contradictions and replacements, synthesize assembles a dossier (established/disputed/retired/gaps) with references. Start with orient/search when you have no ids; use expand/trace/compare on ids you found; synthesize to wrap up.", Parameters: map[string]any{"type": "object", "properties": map[string]any{"operation": map[string]any{"type": "string", "enum": []string{"orient", "search", "expand", "trace", "compare", "synthesize"}, "description": "Research operation"}, "question": map[string]any{"type": "string", "description": "Natural-language question or task description; required for orient/search"}, "targets": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Knowledge ids; required for expand/trace, optional for compare/synthesize"}, "relations": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Restrict expand to relation types: supports, contradicts, derived_from, depends_on, supersedes, related_to"}, "max_depth": map[string]any{"type": "integer", "description": "Expand depth cap, 1-3 (default 1)"}, "max_items": map[string]any{"type": "integer", "description": "Result cap, 1-100 (default 20)"}, "include_candidates": map[string]any{"type": "boolean", "description": "Also report heuristic same-topic candidates (always marked as candidates, never facts)"}}, "required": []string{"operation"}}},
		{Name: "saga_register", Description: "Register the current task's work as a saga — an explicitly tracked long-running effort that may span many runs, chat follow-ups and delegated agents. Call it once when starting work you expect to be long or multi-stage, or when asked to track a saga. The saga rides the task: every follow-up run and delegation joins it automatically. Registering an already-bound task returns the existing saga", Parameters: map[string]any{"type": "object", "properties": map[string]any{"title": map[string]any{"type": "string", "description": "Short human-readable saga title"}, "goal": map[string]any{"type": "string", "description": "Optional one-line goal/outcome of the saga"}}, "required": []string{"title"}}},
		{Name: "saga_attach", Description: "Attach the current task to an existing saga (docs/sagas.md). Use it to join related efforts — for example when taking over work another agent already tracks in a saga. The saga_id comes from saga_list", Parameters: map[string]any{"type": "object", "properties": map[string]any{"saga_id": map[string]any{"type": "string", "description": "The saga to join, from saga_list"}, "note": map[string]any{"type": "string", "description": "Optional one-line reason for joining this saga"}}, "required": []string{"saga_id"}}},
		{Name: "saga_list", Description: "List sagas registered in this project: saga_id, title, goal, bound tasks and registration time. Use it to find an existing saga before saga_attach instead of registering a duplicate", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}},
		{Name: "usage_report", Description: "Consumption aggregates for self-monitoring and reporting (docs/usage-report.md): prompt/cached/completion tokens, cost USD from the price config and human attention (decisions, answers, HAB seconds of attention, HWT seconds of waiting, flow efficiency %) grouped by org_unit, employee, project, saga, model or provider over the last N calendar months. Read-only fold of the journal — use it for monthly reports, budget reviews and «куда уходят токены» questions; rows sort by cost descending", Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"group_by": map[string]any{"type": "string", "enum": cost.UsageDimensions, "description": "The cut: org_unit, employee, project, saga, model or provider"},
			"project":  map[string]any{"type": "string", "description": "Optional project id; defaults to this run's project"},
			"months":   map[string]any{"type": "integer", "description": "Window length in calendar months back from now, 1-12; default 1 = month to date"},
			"limit":    map[string]any{"type": "integer", "description": "Max rows (default 50)"}},
			"required": []string{"group_by"}}},
		{Name: "get_collaborators", Description: "List the humans and agents participating in the CURRENT saga: id (agent:<id> / human:<id>), kind, role, task, status and run_id for agents. Scope is this saga only — its tasks and every delegation under them. Status completed/failed means the agent finished but can still be ASKED: ask_agent launches a short follow-up run of that agent to answer. Use this before ask_agent; humans are better reached with ask_human", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}},
		{Name: "ask_agent", Description: "Send a request or structured data to a collaborating AGENT of this saga (address from get_collaborators: agent:<id>, or run:<run_id> for a specific run). A live run receives the message at its next turn boundary; a FINISHED agent gets a CONTINUE run of the same agent — it resumes that work with your ask and its final completion message is the reply (the agent's own turn/restart budget applies, so long continuations are fine). Modes: async (default) — you get the continue run id and continue, the answer lands as that run's result and in your channels; wait — pause up to timeout_sec for the answer as this call's result. The payload may be text or arbitrary JSON. Addresses are validated kernel-side against your saga scope", Parameters: map[string]any{"type": "object", "properties": map[string]any{"to": map[string]any{"type": "string", "description": "Collaborator address: agent:<agent_id> from get_collaborators, or run:<run_id> for a specific run"}, "type": map[string]any{"type": "string", "description": "Short message type, e.g. compatibility.check, review.request, data.share"}, "payload": map[string]any{"description": "Text or arbitrary JSON: the question, task or structured data (bounded to ~4KB)"}, "mode": map[string]any{"type": "string", "enum": []string{"async", "wait"}, "description": "async (default): return immediately, the answer lands as the continue run's result; wait: block up to timeout_sec for the answer"}, "timeout_sec": map[string]any{"type": "integer", "description": "wait mode only: how long to wait (default 300, max 3600). On timeout the continue run keeps working — its result lands in the runs list"}}, "required": []string{"to", "type"}}},
		{Name: "answer_agent", Description: "Reply to an agent message delivered to this run: pass the request_id from that message's framing and your answer payload (text or JSON). One answer per request — a duplicate is refused", Parameters: map[string]any{"type": "object", "properties": map[string]any{"request_id": map[string]any{"type": "string", "description": "request_id from the received agent message"}, "payload": map[string]any{"description": "Text or arbitrary JSON: the answer"}}, "required": []string{"request_id", "payload"}}},
		{Name: "skill_inspect", Description: "Show a skill's full SKILL.md and manifest contract (capabilities, tools, runtime, preconditions, postconditions, evidence)", Parameters: map[string]any{"type": "object", "properties": map[string]any{"skill_id": map[string]any{"type": "string"}}, "required": []string{"skill_id"}}},
		{Name: "skill_validate", Description: "Validate a skill's manifest and return issues", Parameters: map[string]any{"type": "object", "properties": map[string]any{"skill_id": map[string]any{"type": "string"}}, "required": []string{"skill_id"}}},
		{Name: "skill_history", Description: "List a skill's versions", Parameters: map[string]any{"type": "object", "properties": map[string]any{"skill_id": map[string]any{"type": "string"}}, "required": []string{"skill_id"}}},
		{Name: "skill_executions", Description: "List recent executions of a skill (runs with this skill attached)", Parameters: map[string]any{"type": "object", "properties": map[string]any{"skill_id": map[string]any{"type": "string"}}, "required": []string{"skill_id"}}},
		{Name: "skill_memory", Description: "List knowledge recorded from a skill's executions (memory stays a separate temporal layer; it never modifies the skill)", Parameters: map[string]any{"type": "object", "properties": map[string]any{"skill_id": map[string]any{"type": "string"}}, "required": []string{"skill_id"}}},
		{Name: "skill_propose", Description: "Propose a new living skill from a natural-language description of a repeatable capability. The skill builder extracts the contract (procedure, capabilities, tools, runtime, constraints) referencing only tools that actually exist, and saves a 0.x draft pending human review in the Skills UI. If the skill already exists, the draft becomes its next version. Never hand-write skill files in the repo — the registry is the only source of truth", Parameters: map[string]any{"type": "object", "properties": map[string]any{"description": map[string]any{"type": "string", "description": "What the skill should do, when to use it, and any constraints — the same way you would describe it to a human"}, "artifact_refs": map[string]any{"type": "array", "description": "Registry artifacts this skill needs as reference documents (loaded via artifact_read when the task matches). Only APPROVED artifacts; ids come from artifact_search or skill_inspect. Unknown/unapproved ids are silently dropped", "items": map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "Artifact id from the registry"}, "note": map[string]any{"type": "string", "description": "When this document matters for the skill"}}, "required": []string{"id"}}}}, "required": []string{"description"}}},
		{Name: "skill_evaluate", Description: "Run the stored evaluation suite of a skill against its current revision or a specific version (e.g. a pending draft). Each case is a grounded model call checked against expected answer patterns; results are recorded as an evaluation run. Use it to validate a proposal before asking a human to apply it", Parameters: map[string]any{"type": "object", "properties": map[string]any{"skill_id": map[string]any{"type": "string"}, "version": map[string]any{"type": "string", "description": "Optional specific version to test (a draft); defaults to the current revision"}}, "required": []string{"skill_id"}}},
		{Name: "skill_diff", Description: "Show what changed between two skill versions (manifest contract + SKILL.md). Defaults to current revision vs the newest draft proposal — use it to review an evolution proposal before recommending apply", Parameters: map[string]any{"type": "object", "properties": map[string]any{"skill_id": map[string]any{"type": "string"}, "from_version": map[string]any{"type": "string", "description": "Optional base version; defaults to the current revision"}, "to_version": map[string]any{"type": "string", "description": "Optional target version; defaults to the newest draft"}}, "required": []string{"skill_id"}}},
		{Name: "user_remember", Description: "Save a durable fact or preference about the CURRENT sender — how they want answers (style, length, language), what they own or lead, working agreements. Only durable facts: a one-off request is work, not memory. Never store secrets or credentials", Parameters: map[string]any{"type": "object", "properties": map[string]any{"fact": map[string]any{"type": "string", "description": "One short fact in the sender's own language, e.g. 'предпочитает краткие ответы' or 'ведёт проект Omni'"}}, "required": []string{"fact"}}},
		{Name: "run_search", Description: "Search recent agent runs you are allowed to see through the org structure: your own runs, your teammates' and subordinate units' runs (admins see everything). Returns run id, title, status, project, initiator and start time. Use it to find a run by topic or teammate, then read its trace with trace_read", Parameters: map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string", "description": "Optional project id to narrow the search"}, "status": map[string]any{"type": "string", "description": "Optional lifecycle filter: running, completed, failed, cancelled"}, "since_days": map[string]any{"type": "integer", "description": "How far back to look, days (default 14, max 90)"}, "limit": map[string]any{"type": "integer", "description": "Optional cap, default 15"}}}},
		{Name: "trace_read", Description: "Read a compact tail of one run's journal: model turns, tool steps, errors and the final status — org visibility applies (your runs, teammates', subordinate units'). Use it to learn how a run went before continuing it, diagnosing a failure, or reporting progress", Parameters: map[string]any{"type": "object", "properties": map[string]any{"run_id": map[string]any{"type": "string", "description": "Run id from run_search"}}, "required": []string{"run_id"}}},
		{Name: "agent_propose", Description: "Propose an evolution of an agent definition grounded in evidence: what problem you observed, what change you propose and the expected effect. Additive by contract: omitted parts keep the current definition, and the agent's purpose (description) never changes through a proposal — a human edits that themselves. The proposal lands as pending and changes nothing until a human applies it in the Agents UI. Use it to turn repeated friction into a durable definition fix; capabilities cannot be proposed — a proposal never grants new powers", Parameters: map[string]any{"type": "object", "properties": map[string]any{"agent_id": map[string]any{"type": "string", "description": "Agent whose definition should change (usually you)"}, "problem": map[string]any{"type": "string", "description": "The observed problem: what kept going wrong or missing, grounded in concrete runs"}, "change": map[string]any{"type": "string", "description": "The proposed definition change: constraints or completion checks"}, "effect": map[string]any{"type": "string", "description": "Expected effect once a human applies it"}, "constraints": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Full replacement list of constraints (what the agent must never do)"}, "completion": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Full replacement list of completion checks (what to verify before declaring done)"}, "evidence": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Run ids, knowledge ids or other refs supporting the problem"}}, "required": []string{"agent_id", "problem", "change"}}},
		{Name: "delegate", Description: "Delegate a self-contained subtask to another agent and wait for its result. Pass background=true to launch without waiting: the call returns the run id immediately, you keep working, and the child's final answer arrives as an automatic follow-up message (this run still waits for its background children before it completes). The delegated agent runs with its own model, system prompt and capabilities — you cannot grant it anything beyond what it already has. Give a complete, self-contained prompt: everything the agent needs to know must be in it. Concurrent delegates share your project workspace with no isolation: parallel calls must touch disjoint files — chain mutating work (git, builds, the same files) instead of running it side by side", Parameters: map[string]any{"type": "object", "properties": map[string]any{"agent_id": map[string]any{"type": "string", "description": "Agent to delegate to"}, "prompt": map[string]any{"type": "string", "description": "Self-contained subtask description"}, "max_turns": map[string]any{"type": "integer", "description": "Turn budget for the delegated run, 24–100 (values below 24 are raised): size it generously, a child that dies mid-work returns incomplete. Omitted: the agent's configured budget applies — see max_turns in the agents listing; real subtasks need 25+ turns"}, "background": map[string]any{"type": "boolean", "description": "Start the child run without waiting for it: continue your work and receive the child's final answer as a follow-up message when it finishes"}}, "required": []string{"agent_id", "prompt"}}},
		{Name: "plan", Description: "Execute a plan of dependent subtasks as a DAG across agents, in one call. Each task names an agent and a self-contained prompt.\n\nHOW TO ASSEMBLE THE DAG — follow these rules exactly; the tool validates them:\n1. For EVERY task, before writing it, answer: \"what must already exist or be true before this task may start?\" EVERY such thing is a blocker — list its task id in depends_on. No blocker — no entry in depends_on.\n2. DEFAULT IS SEQUENTIAL. Chain tasks (a → b → c). Tasks may run in parallel ONLY if all three hold: disjoint file sets, no data flow between them, and neither runs build/tests/git — and only when you set parallel=true on the plan. The tool REJECTS a plan with several dependency-free tasks unless parallel=true: a missing dependency corrupts the work; an unnecessary one costs a little time.\n3. Typical blockers you must not miss: edits depend on the task that creates/changes the files they touch; build depends on the edits; tests depend on BOTH the code tasks they verify and the build; review depends on everything it reviews; the final summary depends on ALL tasks (list every id explicitly).\n4. A task consuming another task's result MUST depend on it: the answer is appended to the dependent task's prompt automatically, or place it inline with {{task-id.answer}}.\n5. All tasks run in the SAME shared project workspace with no isolation — parallel writers on the same tree clobber each other and fail. Never parallel-write.\n\nMECHANICS. A failed task skips only its transitive dependents; independent branches still finish. on_failure tunes what a failure costs you: continue (default) keeps everything independent running; stop — after the first failed or incomplete task no new task launches and the summary returns as soon as running ones settle (bounds the waste without killing healthy branches); abort — running tasks are cancelled and the summary returns immediately (only when the remaining work is pointless regardless). For step-by-step control use mode=\"wave\": the call returns after each ready batch settles instead of driving the whole DAG, so every outcome reaches you before the next batch — diagnose and re-issue the remainder corrected; completed results stay addressable as {{task-id.answer}}. A task with review_of is an acceptance gate: its run receives the submit_review tool, and a rework verdict sends the rejected tasks back with concrete feedback and re-runs their consumers (bounded by max_rework). Use this instead of several delegate calls whenever the work has ordering dependencies, can fan out read-only, or needs review gates.", Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"goal":       map[string]any{"type": "string", "description": "Short human-readable goal of the plan"},
				"max_rework": map[string]any{"type": "integer", "description": "How many times a reviewer may send a task back for rework, 0-4 (default 2)"},
				"mode":       map[string]any{"type": "string", "enum": []string{"full", "wave"}, "description": "full (default) drives the whole DAG in one call; wave returns after each ready batch settles so you see every outcome before committing the next — re-issue the plan for the remainder, results addressable as {{task-id.answer}}"},
				"on_failure": map[string]any{"type": "string", "enum": []string{"continue", "stop", "abort"}, "description": "What happens when a task fails or finishes incomplete: continue (default) keeps independent branches running; stop stops all new launches but lets running tasks finish; abort cancels running tasks and returns immediately — reserve it for goals that are dead regardless"},
				"parallel":   map[string]any{"type": "boolean", "description": "Declare that this plan's dependency-free tasks REALLY may run at once. Default false: the tool REJECTS a plan with several dependency-free tasks unless you either chain them via depends_on (the default, see rule 2) or set this flag — and you may set it only when every task pair has disjoint files, no data flow and none runs build/tests/git"},
				"tasks": map[string]any{
					"type":        "array",
					"description": "Plan tasks; ids must be unique, depends_on references task ids",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"id":         map[string]any{"type": "string", "description": "Task id, 1-64 chars [a-zA-Z0-9._-], referenced by depends_on"},
							"agent_id":   map[string]any{"type": "string", "description": "Agent to run this task"},
							"prompt":     map[string]any{"type": "string", "description": "Self-contained instruction; {{dep-id.answer}} inlines a dependency's result"},
							"depends_on": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Task ids that must complete before this one"},
							"review_of":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Acceptance gate: this task reviews these task ids (auto-added to depends_on). Its run receives the submit_review tool; a rework verdict reopens the rejected tasks with the feedback"},
							"max_turns":  map[string]any{"type": "integer", "description": "Turn budget for this task's run, 24–100 (values below 24 are raised; a build/test loop needs 25+). Omitted: the agent's configured budget applies — see max_turns in the agents listing"},
						},
						"required": []string{"id", "agent_id", "prompt"},
					},
					"required": []string{"tasks"},
				},
			},
			"required": []string{"tasks"},
		}},

		// Presentation Engine (docs/presentation-engine.md §10): structured
		// answers. Simple tables/cards/KPIs/charts do not need a tool — embed
		// a ```presentation fenced block in the final answer; these tools
		// cover presenting mid-run, drafts, updates, artifact links and
		// channel capability lookups.
		{Name: "present", Description: "Show the user a structured, visual answer NOW: a report with KPI tiles, tables, charts, diagrams, timelines, gantt plans, images — rendered in the web UI; text channels get the automatic fallback, and deliver=true also pushes adapted visuals (SVG/PNG) through the recipient's messaging channels. Compose the document STRICTLY by the catalog inside the document parameter: field names differ per type (items vs data vs props), that catalog IS the schema — do not invent shapes and do not search for another one. Validation errors name exact paths; fix and resend. Always accompany the visual with a short text summary in your final answer", Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"document":  map[string]any{"type": "object", "description": presentationIRCatalog, "properties": map[string]any{}},
			"deliver":   map[string]any{"type": "boolean", "description": "Also deliver through the recipient's messaging channels (Matrix: markdown + PNG image; Telegram: photo PNG)"},
			"recipient": map[string]any{"type": "string", "description": "Logical recipient like ask_human: user id/name, role:admin, org:<unit>, project_owner. Required with deliver"},
		}, "required": []string{"document"}}},
		{Name: "create_presentation", Description: "Create a presentation as a DRAFT without publishing it — prepare a document early in the run, publish or hand it over later. Same document format as present", Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"document": map[string]any{"type": "object", "description": "Presentation IR (same format as present)", "properties": map[string]any{}},
		}, "required": []string{"document"}}},
		{Name: "update_presentation", Description: "Publish a new version of an existing presentation: the previous version moves to the history and the run stream shows the update. Correct or extend an already published document instead of sending a new one", Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"id":       map[string]any{"type": "string", "description": "Presentation id from present/create_presentation"},
			"document": map[string]any{"type": "object", "description": "The full new document (Presentation IR)", "properties": map[string]any{}},
		}, "required": []string{"id", "document"}}},
		{Name: "attach_artifact", Description: "Link an existing artifact (from artifact_search/artifact_create) to a presentation so readers can open the source document from the visual", Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"presentation_id": map[string]any{"type": "string"},
			"artifact_id":     map[string]any{"type": "string"},
		}, "required": []string{"presentation_id", "artifact_id"}}},
		{Name: "get_presentation", Description: "Read a presentation's current state: title, status, version and the text fallback — check what you already published before updating it", Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"id": map[string]any{"type": "string"},
		}, "required": []string{"id"}}},
		{Name: "get_capabilities", Description: "List the delivery channels reachable from this workspace and what each can render (markdown, tables, charts, images, forms). Call it when the answer's target channel matters — visuals you send adapt to these capabilities automatically", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}},
	}
}
