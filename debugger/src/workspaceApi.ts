import { authHeaders } from './api'
import { reportKernelReachable, reportKernelTransportFailure } from './kernelAvailability'
import type { ResearchSessionPayload } from './explorer/sessions'

const KERNEL_API = '/kernel-api'

// Org structure (docs/org-structure.md): units form a tree; a resource with
// an empty org_unit_id is global, otherwise it is visible to the unit and
// its subtree.
export type OrgUnitKind = 'organization' | 'department' | 'team'

/** Per-item outcome of a transfer import (temporality.transfer/v1). */
export interface TransferResultItem {
  id: string
  name?: string
  outcome: 'created' | 'skipped' | 'version_added' | 'updated' | 'error'
  detail?: string
}
export interface TransferReport {
  created: TransferResultItem[]
  updated: TransferResultItem[]
  skipped: TransferResultItem[]
  errors: TransferResultItem[]
  ignored?: string[]
}

// Database backup (run history included) — size estimate up front and a live
// progress snapshot while pg_dump runs (cmd/agent-kernel/backup.go).
export interface BackupTopRelation {
  relation: string
  bytes: number
  pretty: string
}

export interface BackupSize {
  database_bytes: number
  database_pretty: string
  logical_bytes: number
  logical_pretty: string
  relations: number
  top: BackupTopRelation[]
}

export interface BackupStatus {
  id: string
  op: string
  state: string
  phase: string
  started_at: string
  ended_at?: string
  percent: number
  bytes_written: number
  estimated_bytes: number
  total_relations: number
  files_done: number
  elapsed_seconds: number
  eta_seconds?: number
  file?: string
  size_bytes?: number
  size_pretty?: string
  error?: string
}

export interface BackupFile {
  id: string
  file: string
  size_bytes: number
  size_pretty: string
  created_at: string
}

export interface BackupSummary {
  active: BackupStatus | null
  backups: BackupFile[]
}

export interface BackupSchedule {
  enabled: boolean
  time: string // HH:MM (UTC)
  retention: number
}

export interface OrgUnit {
  id: string
  parent_id?: string
  kind: OrgUnitKind | string
  name: string
  path?: string
  /** Explicit manager edge: escalation target and team-ask priority. */
  head_user_id?: string
  created_at: string
  updated_at: string
}

export interface NamedRef {
  id: string
  name: string
}

/** Policy (docs/org-structure.md §24): org-bound run constraints that inherit
 * top-down and merge restrictively. Empty lists mean unrestricted. */
/** The filesystem dimension of one policy row (docs/filesystem-policy.md §3,
 *  workspace/fspolicy.go): workspace-relative glob masks. An empty dimension
 *  means «not set» — the backend normalizes a submitted empty list back to
 *  nil, i.e. unrestricted. Deny is absolute; write implies read. */
export interface FilesystemRules {
  read?: string[] | null
  write?: string[] | null
  deny?: string[] | null
}

export interface Policy {
  id: string
  org_unit_id?: string // empty = installation-wide
  name: string
  allowed_models?: string[] | null
  allowed_mcp?: string[] | null
  max_tokens?: number | null
  max_budget_usd?: number | null
  timeout_seconds?: number | null
  network_mode?: string // '' | 'deny'
  sandbox_mode?: string // '' | 'standard' | 'read_only'
  approval_mode?: string // '' | 'auto' | 'tools'
  egress_allowlist?: string[] | null // centralized baseline, UNION with the agent's own list
  intake_mode?: string // '' | 'deny' — overlay that can only narrow, never widen (docs/inbound-messages.md §12)
  // Memory quota dimensions (the model gate): the unit's concurrent-runs
  // ceiling and the unit's sandbox-memory budget. 0/absent = no restriction;
  // the merge takes the minimum down the org tree.
  max_concurrent_runs?: number | null
  memory_budget_mb?: number | null
  // Calendar-month caps (§24): month-to-date usage of the unit's subtree —
  // tokens and provider cost — is gated against these at run admission.
  monthly_max_tokens?: number | null
  monthly_max_budget_usd?: number | null
  filesystem?: FilesystemRules | null
  enabled: boolean
  created_at: string
  updated_at: string
}

export interface UnitResources {
  agents: NamedRef[]
  skills: NamedRef[]
  mcp_servers: NamedRef[]
  providers: NamedRef[]
  users: NamedRef[]
  projects: NamedRef[]
}

/** Role grant on an org unit (docs/org-structure.md §13): upgrades the
 * grantee's effective role on the unit and its whole subtree. */
export interface OrgUnitRoleGrant {
  user_id: string
  org_unit_id: string
  role: string // reader | writer | operator | admin
  granted_by?: string
  granted_at: string
}

export type OrgResourceKind = 'agent' | 'skill' | 'mcp-server' | 'provider' | 'trigger' | 'team' | 'secret' | 'artifact' | 'execution_target'

export interface Project {
  id: string
  name: string
  description: string
  default_agent_id?: string
  default_model?: string
  archived?: boolean
  /** 'project' | 'workspace' — Team OS workspaces share the table
   * (docs/entity-model.md §2); a workspace is never a run target. */
  kind?: string
  org_units?: string[] // org areas the project spans; empty = org-neutral
  created_at: string
  updated_at: string
}

/** Explicit project membership (docs/org-structure.md §16): a member sees
 * the project even when their org chain does not intersect its units. */
export interface ProjectMember {
  user_id: string
  role: string
  created_at: string
  created_by?: string
}

export interface AgentCapabilities {
  read_files?: boolean
  modify_files?: boolean
  run_commands?: boolean
  network?: boolean
  skills?: boolean
  knowledge?: boolean
  delegation?: boolean
  /** Create/update/delete launch triggers — denied by default (a runaway
   *  trigger burns the token budget on every fire). */
  triggers?: boolean
  /** Image handling (docs/harness-settings.md): off denies the vision tools
   *  (view_image / fetch_image / inspect_image) and keeps screenshot blocks
   *  out of the conversation. Unset = allowed. */
  vision?: boolean
  /** Describe-only image mode: tools return text inspections of images and
   *  base64 blocks never enter the conversation. Explicit opt-in. */
  vision_describe?: boolean
}

/** Structured definition (docs/evaluable-agent.md): capabilities, hard
 * constraints and verifiable completion criteria. The system prompt is
 * compiled from these — the user never writes it by hand. */
export interface AgentDefinition {
  capabilities?: AgentCapabilities
  constraints?: string[]
  completion?: string[]
  prompt_override?: string
}

export interface Agent {
  id: string
  project_id?: string
  name: string
  description: string
  /** the uniform on/off switch: a disabled agent cannot start new runs */
  enabled?: boolean
  model: string
  provider: string
  system_prompt: string
  temperature?: number
  max_tokens?: number
  skills: string[]
  mcp_servers: string[]
  secrets?: string[]
  tools?: string[]
  definition?: AgentDefinition
  definition_version?: number
  org_unit_id?: string
  sandbox_profile: string
  network_access?: boolean
  read_only?: boolean
  max_turns?: number
  /** Auto-continuation switch (docs/agent-async-operations.md): how many
   *  times a turn-limit-exhausted run restarts with a fresh turn budget.
   *  0/absent = off. */
  turn_limit_restarts?: number
  /** Vision keep-window (docs/harness-settings.md): how many most-recent
   *  screenshot messages stay in the conversation; older vision blocks are
   *  evicted as new ones land (one-time mutation per message). 0/absent =
   *  keep everything — for image-heavy agents (design reviews) a small window
   *  keeps requests, history and the provider prompt cache small. */
  vision_keep_images?: number
  approval_mode: string
  /** Egress allowlist (docs/agent-behavior-monitoring.md §7): destinations
   *  beyond the public internet, enforced by the egress proxy. */
  egress_allowlist?: string[]
  labels: Record<string, string>
  created_at: string
  updated_at: string
}

// Sandbox profile registry row (docs/sandbox-profiles.md §3.1) plus the local
// availability flag: the digest-pinned image exists in the docker store.
/** Sandbox wizard draft (docs/sandbox-profiles.md): the supervisor model's
 *  proposal, landed in the regular profile form for editing. */
export interface SandboxDraft {
  id: string
  name: string
  description: string
  base: string
  packages?: string[]
  toolchains?: string[]
  memory?: string
  cpus?: string
  scratch_size?: string
  tmp_size?: string
  rationale?: string
}

/** Execution mode of a sandbox (docs/sysbox-sandbox.md §3.1): the plain
 *  Docker isolation vs the Sysbox sandbox carrying its own nested Docker
 *  Engine. Optional on the wire: an absent field means 'standard'. */
export type SandboxRuntimeMode = 'standard' | 'sysbox'

export interface SandboxProfile {
  id: string
  name: string
  description?: string
  /** the uniform on/off switch: a disabled profile fails runs that reference it */
  enabled?: boolean
  image?: string
  /** Build recipe: the known base the custom profile composes on; the built
   *  digest lands in image. Empty for external-image and builtin rows. */
  base?: string
  packages?: string[]
  /** Operator-authored full Dockerfile (spec D1/D6): XOR with base/packages
   *  and with a direct image; travels verbatim to docker build stdin. */
  dockerfile_override?: string
  toolchains?: string[]
  memory?: string
  cpus?: string
  scratch_size?: string
  tmp_size?: string
  cache_env?: string[]
  /** Host docker daemon socket is mounted into the sandbox (DooD). Custom
   *  profiles only; grants the agent host-root-equivalent access. */
  docker_socket?: boolean
  /** Execution mode (docs/sysbox-sandbox.md §3.1): 'sysbox' gives the sandbox
   *  its own nested Docker Engine; absent defaults to 'standard'. */
  runtime_mode?: SandboxRuntimeMode
  builtin: boolean
  available?: boolean
  created_at: string
  updated_at: string
}

export interface AgentVersion {
  agent_id: string
  version: number
  definition: AgentDefinition
  description: string
  compiled_prompt: string
  prompt_source: string
  generator_model?: string
  author?: string
  created_at: string
}

// Installation-wide judge resolution (GET/PUT /v1/workspace/evaluation-judge):
// configured=false means the judge is off; source says which knob is in
// effect — "setting" (UI) or "env".
export interface JudgeConfig {
  model: string
  provider_id?: string
  configured: boolean
  source?: string
}

/** Supervisor panel (docs/supervisor-model.md): models working for the
 *  administrator plus the human-attention estimate coefficients. Empty model
 *  = feature off; HAB values are seconds / words-per-minute. */
export interface SupervisorSettings {
  judge_model: string
  vision_model: string
  /** Harness model roles (docs/harness-settings.md): the context-compaction
   *  card, run titles and knowledge extraction. Empty = the role's cascade
   *  fallback (judge model, then the default model). */
  compaction_model: string
  title_model: string
  extraction_model: string
  /** Effective harness knobs (env-resolved snapshot — what new runs pin):
   *  one place to see what the kernel actually runs with. */
  harness?: HarnessSettings
  /** Compile-time harness budget defaults (the layer under env), same keys
   *  as harness.budgets. */
  harness_defaults?: Record<string, number>
  /** Budget keys with a saved UI override — the reset targets. */
  harness_saved?: string[]
  hab: {
    approval_seconds: number
    answer_base_seconds: number
    reading_wpm: number
  }
  /** Каденс фоновой супервайзерской лупы в секундах (Настройки →
   *  Модель-супервайзер). 0 = не задано (env KERNEL_SUPERVISOR_TRIAGE_INTERVAL,
   *  затем дефолт 5 минут). */
  interval_seconds: number
}

/** PUT payload for the supervisor panel: the harness budget map uses
 *  override semantics — a number saves an override, null resets the knob to
 *  env/default, an omitted key is untouched. */
export type SupervisorSettingsUpdate = Omit<Partial<SupervisorSettings>, 'harness'> & {
  harness?: Record<string, number | null>
}

/** Effective kernel harness settings (kernel/harness, docs/harness-settings.md). */
export interface HarnessSettings {
  budgets: Record<string, number>
  model_call_activity_timeout?: number
  tool_activity_timeout?: number
  image_max_side?: number
  image_encoded_max_bytes?: number
  image_source_max_bytes?: number
}

// Result of the judge-driven knowledge-area normalization sweep: how many
// raw values were merged into canonical ones and how many were hidden.
export interface AreaNormalizationResult {
  areas: number
  merged: number
  hidden: number
}

/** Evolution proposal (plan §2.2 stage 10): a pending definition change with
 * full provenance. Apply is human-only and goes through the regular version
 * path — capabilities are never part of a proposal. */
export interface AgentProposal {
  id: number
  agent_id: string
  base_version: number
  definition: AgentDefinition
  description: string
  problem: string
  change: string
  effect: string
  evidence: string[]
  status: 'pending' | 'applied' | 'rejected' | string
  author: string
  generator_model?: string
  created_at: string
  decided_at?: string
  decided_by?: string
}

export interface BuiltinAgentSpec {
  slug: string
  name: string
  description: string
  definition: AgentDefinition
  network_access?: boolean
  read_only?: boolean
  labels?: Record<string, string>
}

export interface AgentDraftQuestion { field: string; question: string }

export interface AgentDraft {
  name: string
  description: string
  capabilities: AgentCapabilities
  constraints?: string[]
  completion?: string[]
  suggested: { model?: string; sandbox?: string; network?: boolean }
  questions?: AgentDraftQuestion[]
}

export interface Task {
  id: string
  project_id: string
  agent_id: string
  title: string
  prompt: string
  created_at: string
  updated_at: string
}

export interface Run {
  id: string
  task_id: string
  project_id: string
  agent_id: string
  agent_version?: number
  run_id: string
  status: string
  model: string
  answer: string
  turns: number
  error: string
  created_at: string
  updated_at: string
}

export interface Trigger {
  id: string
  project_id: string
  agent_id?: string
  name: string
  type: 'schedule' | 'webhook' | 'event'
  enabled: boolean
  config: any
  org_unit_id?: string
  execution_identity_id?: string
  created_at: string
  updated_at: string
}

// Execution identity (docs/org-structure.md §20): the security context of
// automated runs — which agents, MCP servers, providers, projects and human
// request targets a trigger-driven run may touch.
export interface ExecutionIdentity {
  id: string
  name: string
  description: string
  org_unit_id?: string
  allowed_agents: string[]
  allowed_mcp: string[]
  allowed_providers: string[]
  allowed_projects: string[]
  human_targets: string[]
  created_at: string
  updated_at: string
}

export interface Skill {
  id: string
  name: string
  description: string
  version: string
  markdown: string
  manifest: Record<string, unknown>
  /** the uniform on/off switch: a disabled skill is never served to agents */
  enabled?: boolean
  org_unit_id?: string
  /** draft = the current version awaits human apply; never served to agents */
  version_status?: string
  /** Agent evolution proposals awaiting human apply (not the current
   * version): the list badge makes them discoverable without opening every
   * skill. pending_version names the newest such draft. */
  pending_drafts?: number
  pending_version?: string
  created_at: string
  updated_at: string
}

export interface SkillVersion {
  skill_id: string
  version: string
  markdown: string
  manifest: Record<string, unknown>
  origin?: string
  source_runs?: string[]
  evidence_refs?: string[]
  knowledge_ids?: string[]
  change_summary?: string
  /** Evolution proposal anatomy (docs/living-skills.md §21). */
  observed_problem?: string
  proposed_change?: string
  expected_effect?: string
  /** draft | active | rejected */
  status?: string
  created_at: string
}

/** One case of a skill evaluation suite: a task input + expected patterns. */
export interface SkillEvaluationCase {
  name: string
  input: string
  must_contain?: string[]
  must_not_contain?: string[]
}

export interface SkillEvaluationSuite {
  skill_id: string
  cases: SkillEvaluationCase[]
  updated_at?: string
}

export interface SkillEvaluationCaseResult {
  name: string
  passed: boolean
  answer?: string
  missed?: string[]
  unexpected?: string[]
}

export interface SkillEvaluationRun {
  id: number
  skill_id: string
  skill_version: string
  passed: number
  failed: number
  cases: SkillEvaluationCaseResult[]
  created_at: string
}

export interface SkillExecution {
  id: string
  skill_id: string
  skill_version: string
  project_id: string
  run_id: string
  agent_id: string
  started_at: string
}

export interface SkillMemoryItem {
  knowledge_id: string
  proposition: string
  capability: string
  state: string
  run_id: string
  occurred_at: string
}

export interface SkillValidationIssue {
  field: string
  message: string
}

export interface SkillValidation {
  valid: boolean
  issues: SkillValidationIssue[]
}

export interface SkillDraftQuestion {
  field: string
  question: string
}

export interface SkillDraft {
  name: string
  description: string
  markdown: string
  manifest: Record<string, unknown>
  questions?: SkillDraftQuestion[]
}

/** agentskills.io import result: a draft plus notes about what the importer
 * could not carry over verbatim (license, unknown files, tool names). */
export interface SkillImportResult extends SkillDraft {
  version?: string
  warnings?: string[]
}

export interface SkillInput {
  name: string
  description: string
  version: string
  markdown: string
  manifest_yaml: string
  org_unit_id?: string // honored on create; updates keep the stored binding
}

// Agent teams (docs/agent-teams.md). A team is a versioned definition of a
// multi-agent composition; the manifest is structured data — team.yaml never
// appears in the API surface, the UI edits protocol/slots/defaults directly.

/** Team protocol kinds — the small topology vocabulary (§6). */
export type TeamProtocolKind = 'pipeline' | 'lead_workers' | 'fan_out' | 'review_gate' | 'dag'
export const TEAM_PROTOCOL_KINDS: TeamProtocolKind[] = ['pipeline', 'lead_workers', 'fan_out', 'review_gate', 'dag']

export interface TeamStep {
  id: string
  slot_id: string
  depends_on?: string[]
  review_of?: string[]
}

export interface TeamProtocol {
  kind: TeamProtocolKind
  max_rework?: number
  steps?: TeamStep[]
}

/** The seven canonical capabilities (write_files aliases modify_files
 *  server-side; the UI offers the canonical names only). */
export const TEAM_CAPABILITIES = ['read_files', 'modify_files', 'run_commands', 'network', 'skills', 'knowledge', 'delegation'] as const

export interface TeamRequirements {
  capabilities?: string[]
  skills?: string[]
}

export interface TeamBinding {
  mode: 'fixed' | 'role'
  agent_id?: string
  preferred_agent_id?: string
}

export interface TeamSlot {
  id: string
  title: string
  responsibility?: string
  requirements?: TeamRequirements
  contract?: string
  binding: TeamBinding
}

export interface TeamDefaults {
  max_turns?: number
  budget_usd?: number
  parallel_limit?: number
}

export interface TeamManifest {
  protocol: TeamProtocol
  slots: TeamSlot[]
  defaults?: TeamDefaults
}

export interface Team {
  id: string
  name: string
  description: string
  version: string
  manifest: TeamManifest
  /** the uniform on/off switch: a disabled team cannot be launched */
  enabled?: boolean
  org_unit_id?: string
  /** Lifecycle status of the current version row: "draft" awaits a human
   *  apply and is never launched; empty when no version row matches. */
  version_status?: string
  created_at: string
  updated_at: string
}

export interface TeamVersion {
  team_id: string
  version: string
  manifest: TeamManifest
  origin?: string
  change_summary?: string
  observed_problem?: string
  proposed_change?: string
  expected_effect?: string
  source_runs?: string[]
  status: string
  created_at: string
}

/** One slot's resolution from the launch preview (wave C): who fills it,
 *  why, and — when ambiguous — which candidates existed. */
export interface TeamSlotChoice {
  slot_id: string
  agent_id?: string
  mode?: string // fixed | matched
  reason?: string
  candidates?: string[]
  requirements?: string[]
}

export interface TeamResolvePreview {
  team_id: string
  version: string
  project: string
  slots: TeamSlotChoice[]
  resolvable: boolean
  reason?: string
  slot_id?: string
  candidates?: string[]
  requirements?: string[]
}

/** Team builder wizard result (wave E): a prefilled team definition plus
 *  clarifying questions the model could not resolve on its own. */
export interface TeamDraft {
  name: string
  description: string
  manifest: TeamManifest
  questions?: SkillDraftQuestion[]
}

/** Honest rollup of one team program run: every event of the run tree folded
 *  into totals, a per-run breakdown and approvals (wave G). */
export interface TeamRunCost {
  project: string
  run_id: string
  team_id?: string
  version?: string
  status?: string
  rework_rounds?: number
  run_count: number
  model_calls: number
  first_started_at?: string
  last_ended_at?: string
  elapsed_ms: number
  active_ms: number
  total_prompt_tokens: number
  total_cached_tokens?: number
  total_completion_tokens: number
  total_tokens: number
  total_cost_usd: number
  approvals?: { requested: number; granted: number; rejected: number; timed_out: number; auto_granted: number; pending: number; wait_ms: number; max_wait_ms: number }
  human?: { decisions: number; answers: number; hab_seconds: number; hwt_seconds: number; flow_efficiency: number }
  runs: Array<{
    run_id: string
    parent_run_id?: string
    agent_id?: string
    status: string
    started_at: string
    ended_at?: string
    duration_ms: number
    model_calls: number
    total_tokens: number
    cost_usd: number
  }>
}

/** Reviewer rejections of one executor slot across a team's runs (wave G). */
export interface TeamSlotDispute {
  slot_id: string
  rejected_by: string
  rejections: number
  runs: number
  last_round?: number
  last_feedback?: string
  source_runs?: string[]
}

/** Per-version telemetry of one team (wave G). */
export interface TeamVersionMetrics {
  version: string
  runs: number
  completed: number
  failed: number
  accept_first_try: number
  total_rework_rounds: number
  avg_rework_rounds: number
  total_tokens: number
  total_cost_usd: number
  duration_ms: number
  disputes?: TeamSlotDispute[]
}

export interface TeamMetrics {
  team_id: string
  project: string
  versions: TeamVersionMetrics[]
}

export interface TeamRunStartResult {
  run_id: string
  project: string
  team_id: string
  workflow_id: string
  temporal_run_id: string
  status: string
}

export interface Secret {
  id: string
  name: string
  provider: 'builtin' | 'env'
  external_ref?: string
  description?: string
  has_value: boolean
  /** the uniform on/off switch: a disabled secret stops resolving */
  enabled?: boolean
  org_unit_id?: string
  created_at: string
  updated_at: string
}

/** Reference artifact (docs/artifact-registry.md §3.1): a regulation,
 * approved instruction or checklist that skill manifests point at but never
 * inline into the prompt — the agent loads the body on demand. Description
 * is the applicability condition, not a content summary. */
export interface Artifact {
  id: string
  title: string
  description: string
  /** catalog labels: filter tens of thousands by topic/product/team */
  tags?: string[]
  provider: 'builtin' | 'url'
  external_ref?: string
  /** Builtin bodies are stripped from list responses; the editor fetches
   * the full document via getArtifact. */
  content?: string
  content_hash?: string
  size_bytes: number
  mime_type?: string
  org_unit_id?: string
  /** Project attribution: non-empty pins the artifact to one project's
   *  catalog view; empty = registry-global (visible everywhere, labeled
   *  as global in the UI). */
  project_id?: string
  /** Lifecycle (docs/artifact-lifecycle.md): draft → in_review →
   * approved/rejected; agent-created rows start as drafts, human creates land
   * approved. kind separates reference documents from saga work products. */
  status?: 'draft' | 'in_review' | 'approved' | 'rejected' | 'deprecated'
  kind?: 'reference' | 'work'
  version?: number
  origin_type?: 'human' | 'agent'
  origin_user?: string
  origin_run?: string
  contributors?: string[]
  saga_id?: string
  created_at: string
  updated_at: string
}

/** One archived revision of an artifact (docs/artifact-lifecycle.md §12):
 * the approved body, snapshotted when a new draft revision opened. */
export interface ArtifactVersion {
  version: number
  title: string
  description?: string
  content?: string
  content_hash?: string
  size_bytes: number
  mime_type: string
  status: string
  origin_type?: 'human' | 'agent'
  origin_user?: string
  created_at: string
  superseded_at?: string
  /** Draft-revision fields: the open revision carries the full document. */
  provider?: 'builtin' | 'url'
  external_ref?: string
  kind?: 'reference' | 'work'
  saga_id?: string
}

/** One review round of one artifact version (docs/artifact-lifecycle.md §3.3):
 * mode=all closes when every reviewer approved (a reject closes immediately),
 * mode=any closes on the first decision. */
export interface ArtifactReview {
  id: string
  artifact_id: string
  artifact_version: number
  reviewers: string[]
  mode: 'all' | 'any'
  status: 'open' | 'approved' | 'rejected' | 'cancelled'
  note?: string
  requested_by: string
  requested_at: string
  decisions?: Record<string, { decision: 'approve' | 'reject'; comment?: string; at: string; decided_by?: string }>
  resolved_by?: string
  resolved_at?: string
}

export interface ArtifactAnnotation {
  id: string
  version: number
  kind: 'comment' | 'change' | 'approve' | 'reject'
  quote: string
  start_offset: number
  end_offset: number
  replacement?: string
  comment?: string
  created_by: string
  created_at: string
}

/** One open review round addressed to the caller (the approvals inbox). */
export interface ArtifactInboxEntry {
  review: ArtifactReview
  artifact_id: string
  artifact_title: string
  kind?: string
  status: string
  version: number
  origin_type?: string
  origin_user?: string
  origin_run?: string
  tags?: string[]
  created_at: string
  updated_at: string
  matched: string[]
}

export interface MCPServer {
  id: string
  name: string
  type: 'stdio' | 'sse' | 'http'
  url?: string
  command?: string
  args: string[]
  env: string[]
  headers: Record<string, string>
  allowed_tools: string[]
  approval_tools: string[]
  enabled: boolean
  /** Max tool-call timeout against this server, ms; 0/absent = the kernel default. */
  timeout_ms?: number
  org_unit_id?: string
  created_at: string
  updated_at: string
}

export interface MCPToolInfo {
  name: string
  description?: string
  model_name: string
  requires_approval: boolean
}

export interface MCPServerTools {
  id: string
  name: string
  type: string
  tools: MCPToolInfo[]
}

export interface MCPDiscoverResult {
  tools: MCPToolInfo[]
}

export interface Provider {
  id: string
  name: string
  /** the uniform on/off switch: a disabled provider does not serve model calls */
  enabled?: boolean
  base_url: string
  api_key_ref: string
  /** credential kind: absent = an API key on the OpenAI-compatible wire;
   *  'anthropic_oauth' = a Claude subscription token (claude setup-token)
   *  that must speak the native /v1/messages surface */
  auth?: string
  models: string[]
  labels: Record<string, string>
  /** optional per-model call caps (docs/agents.md §routing):
   *  {"mimo-v2.6-pro": {"max_output_tokens": 32768}} — the kernel default
   *  output ceiling is a conservative floor, a capable model carries its own */
  model_limits?: Record<string, { max_output_tokens?: number }>
  /** maximum number of in-flight model requests sent to this provider */
  max_concurrent_requests: number
  org_unit_id?: string
  created_at: string
  updated_at: string
}

export interface UserChannel {
  // Transport slug from the kernel's channel registry (matrix, telegram,
  // slack, webhook, …) — see channelTypes().
  type: string
  address: string
  enabled: boolean
  // The owner's identity inside the channel (mxid, chat id): initiative
  // messages are accepted only from exactly this identity (closed world,
  // docs/inbound-messages.md §5). Empty = receive only.
  sender_id?: string
}

/** One transport from the kernel's channel registry: what it is, what the
 * address means and whether the kernel can deliver through it right now. */
export interface ChannelTypeSpec {
  type: string
  label: string
  address_hint: string
  configured: boolean
  not_configured_hint?: string
}

// One recorded channel-initiated message and its intake state machine
// (docs/inbound-messages.md §4.1): received → classified/clarifying → routed,
// or rejected/expired.
// Диагностика Matrix содержит метаданные доставки без текста вопроса и ответа.
export interface MatrixInboxConversation {
  conversation_id: string
  room_id: string
  root_event_id: string
  updated_at: string
  task_id: string | null
  run_id: string | null
  project_id: string | null
  deliveries: {
    id: string
    kind: string
    status: string
    attempts: number
    last_error: string
    created_at: string
    delivered_at: string | null
    next_attempt_at: string | null
  }[]
}

// Unified inbox feed (GET /v1/workspace/inbox): both inbound paths in one
// row — the intake state machine (kind: intake) and conversations (kind:
// thread/chat) that never land in workspace_inbound_message. Row = channel →
// sender → what was requested (first human message) → what it produced.
export interface InboxProducedTask {
  task_id: string
  run_id?: string
  project_id?: string
  status: string
  created_at: string
}

export interface UnifiedInboxRow {
  id: string
  kind: 'intake' | 'thread' | 'chat'
  channel: string
  created_at: string
  sender_user_id?: string
  sender_raw?: string
  body: string
  retired: boolean
  status: string
  classification?: string
  conversation_id?: string
  room?: string
  thread_root?: string
  attachments?: string[]
  intake_run_id?: string
  produced?: InboxProducedTask[]
}

export interface InboundMessage {
  id: string
  channel: string
  message_id: string
  sender_raw: string
  sender_user_id?: string
  room: string
  body: string
  attachments?: string[]
  status: 'received' | 'classified' | 'clarifying' | 'routed' | 'rejected' | 'expired'
  classification?: 'task' | 'amendment' | 'status' | 'cancel' | 'chatter' | 'reply'
  intake_run_id?: string
  target_run_id?: string
  project_id?: string
  // Retention (docs/inbound-messages.md §12): set when the body was wiped
  // after KERNEL_INTAKE_RETENTION_DAYS; only the audit shell remains.
  retired_at?: string
  created_at: string
  updated_at: string
}

/** Admin channel settings (channel_transport payload over env), rendered
 * generically from the driver registry schema. Non-secrets come back as
 * {value, source}, secrets as {set, hint, source} — the value itself never
 * leaves the kernel. Source says who wins: database | env | none. */
export interface ChannelSettingsField {
  value?: string
  set?: boolean
  hint?: string
  source: 'database' | 'env' | 'none'
}

/** One channel's settings schema entry — the admin form renders from this,
 * so a new channel needs no UI work. */
export interface ChannelSettingsFieldSchema {
  name: string
  label: string
  secret: boolean
}

export interface ChannelSettingsGroupSchema {
  type: string
  label: string
  fields: ChannelSettingsFieldSchema[]
}

export interface ChannelSettings {
  schema: ChannelSettingsGroupSchema[]
  channels: Record<string, Record<string, ChannelSettingsField>>
  ui_url: ChannelSettingsField
  updated_at?: string
}

export interface ChannelSettingsUpdate {
  ui_url?: string // present (even "") sets/clears the plain field
  channels?: Record<string, Record<string, string>> // plain fields always sent; secrets only when non-empty
  clear?: string[] // "type.field" names (or "ui_url") to wipe
}

// Human-in-the-loop request (docs/org-structure.md §28): a question an agent
// paused on, delivered to a resolved recipient. The inbox lists open rows;
// answers ride the existing approval endpoint.
export type HumanRequestStatus = 'pending' | 'delivered' | 'answered' | 'expired' | 'cancelled' | 'rejected'

export interface HumanRequest {
  id: string // operation id — stable across redeliveries
  run_id: string
  project_id: string
  agent_id?: string
  recipient: string // logical recipient as requested (§26)
  resolved_user?: string // concrete user after resolution
  question: string
  context?: string
  options?: string[]
  status: HumanRequestStatus | string
  channel?: string
  response?: string
  answered_by?: string
  timeout_seconds: number
  timeout_policy?: string
  execution_identity_id?: string
  created_at: string
  delivered_at?: string
  answered_at?: string
  expires_at?: string
}

export interface UserFact {
  id: number
  user_id: string
  fact: string
  origin?: string
  created_at: string
}

export interface UserLastRun {
  project: string
  status: string
  title?: string
  run_id: string
}

export interface UserMetricsRow {
  id: string
  name: string
  role?: string
  active: boolean
  org_unit_id?: string
  runs_total: number
  runs_week: number
  last_run_at?: string
  last_run?: UserLastRun
  failed_runs: number
  timed_out_asks: number
  asks_open: number
  asks_total: number
  wait_seconds: number
  hab_seconds: number
  last_ask_at?: string
  last_ask_question?: string
}

/** Per-period run rollup + model spend of one user (Users tab dossier). */
export interface UserRunsStats {
  total: number
  succeeded: number
  failed: number
  cancelled: number
  turn_limit: number
  other: number
  tokens: number
  cost_usd: number
  model_calls: number
  projects: number
  agents: number
}

export interface UserProjectStat {
  project_id: string
  runs: number
  failed: number
  tokens: number
  cost_usd: number
}

export interface UserAgentStat {
  agent_id: string
  runs: number
  failed: number
  tokens: number
  cost_usd: number
}

/** A saga the user registered/attached or ran bound tasks inside. */
export interface UserSagaStat {
  saga_id: string
  title?: string
  project?: string
  runs: number
  role: string // registered | attached | work
}

export interface UserKnowledgeStat {
  knowledge_id: string
  proposition?: string
  project?: string
  at: string
}

export interface UserKnowledgeStats {
  proposed: number
  items: UserKnowledgeStat[]
}

export interface UserAskRecent {
  question: string
  status: string
  at: string
  run_id?: string
}

export interface UserAsksStats {
  open: number
  answered: number
  timed_out: number
  wait_seconds: number
  hab_seconds: number
  recent: UserAskRecent[]
}

export interface UserFailedRun {
  run_id: string
  title?: string
  project?: string
  status: string
  error?: string
  at: string
}

export interface UserSupervisorProblem {
  family: string
  cause?: string
  subject: string
  summary?: string
  status: string
  project?: string
  last_seen: string
}

export interface UserProblemsStats {
  failed_runs: UserFailedRun[]
  timed_out_asks: UserAskRecent[]
  supervisor: UserSupervisorProblem[]
  supervisor_all: number
}

/** The expanded Users-row dossier: everything attributable to one person
 *  inside the requested window — runs, spend, sagas, knowledge, asks and
 *  problems (GET /v1/workspace/users/{id}/stats). */
export interface UserStats {
  user_id: string
  window: string
  from?: string
  runs: UserRunsStats
  by_project: UserProjectStat[]
  by_agent: UserAgentStat[]
  sagas: UserSagaStat[]
  knowledge: UserKnowledgeStats
  asks: UserAsksStats
  problems: UserProblemsStats
}

export interface User {
  id: string
  name: string
  email: string
  role: string
  token?: string
  has_token?: boolean // list responses: whether a token exists (value is never exposed)
  password?: string // create/update only: set or replace the password login
  has_password?: boolean // responses: whether password login is configured
  org_unit_id?: string // primary unit; empty = unassigned (sees everything, transition)
  job_title?: string // employee's function — the natural group address (title:<substring>)
  attributes?: Record<string, string> // универсальные атрибуты (git.name, git.email, …)
  active: boolean
  channels?: UserChannel[]
  preferred_channel?: string // '' / 'web', or an enabled channel type
  created_at: string
  updated_at: string
}

const headers = () => ({ 'Content-Type': 'application/json', ...authHeaders() })

/** Saved knowledge-explorer investigation (docs/human-knowledge-explorer.md
 *  §11). `payload` is present on get/create/update responses; the list
 *  endpoint omits it to stay light. */
export interface ResearchSession {
  id: number
  project: string
  title: string
  created_by: string
  payload?: ResearchSessionPayload | null
  created_at: string
  updated_at: string
}

/** Uploaded project file: `path` is inside the agent sandbox (/workspace/uploads/…). */
export interface UploadedFile {
  name: string
  path: string
  size: number
}

/** API error with the structured body intact: `code` is the machine-readable
 * `error` field (e.g. `gate_blocked`, `suite_not_ready`) and `body` carries
 * the details (`failed_cases`, `stale_cases`, versions) callers render. */
export class ApiError extends Error {
  status: number
  code: string
  body: Record<string, any>
  constructor(status: number, body: Record<string, any>) {
    super(typeof body?.error === 'string' && body.error ? body.error : `HTTP ${status}`)
    this.status = status
    this.code = typeof body?.error === 'string' ? body.error : ''
    this.body = body ?? {}
  }
}

/** Overall deadline for one API call (spec R3, incident 2026-10-21): a hung
 *  kernel request must fail with a typed ApiError instead of pinning the
 *  caller forever. Response contracts are unchanged — this only adds the
 *  failure mode for requests that never answer. */
const REQUEST_TIMEOUT_MS = 60000

async function request<T>(path: string, init?: RequestInit & { timeoutMs?: number }): Promise<T> {
  // Additive guard around the existing fetch: AbortController + setTimeout
  // covers both the response headers and the body read, and a caller-supplied
  // AbortSignal (e.g. listHumanRequests) keeps working through the relay.
  // timeoutMs raises the deadline for long calls (sandbox builds).
  const timeoutMs = (init as { timeoutMs?: number } | undefined)?.timeoutMs ?? REQUEST_TIMEOUT_MS
  const deadline = new AbortController()
  let timedOut = false
  const timer = setTimeout(() => {
    timedOut = true
    deadline.abort()
  }, timeoutMs)
  const callerSignal = init?.signal
  const relayAbort = () => deadline.abort(callerSignal?.reason)
  if (callerSignal?.aborted) relayAbort()
  else callerSignal?.addEventListener('abort', relayAbort, { once: true })
  try {
    const response = await fetch(`${KERNEL_API}${path}`, { ...init, headers: headers(), signal: deadline.signal })
    if (!response.ok) {
      // A proxy-level failure (kernel container restarting) is not this
      // call's error — report it to the availability tracker (the calm
      // «kernel is restarting» overlay) and keep the per-call error honest.
      if (response.status === 502 || response.status === 503 || response.status === 504) {
        reportKernelTransportFailure('gateway')
      }
      const body = await response.json().catch(() => ({}))
      throw new ApiError(response.status, body)
    }
    reportKernelReachable()
    return await response.json()
  } catch (e) {
    if (timedOut && !(e instanceof ApiError)) {
      throw new ApiError(408, { error: `request timed out after ${Math.round(timeoutMs / 1000)}s` })
    }
    // Network-level refusal (fetch TypeError): no HTTP answer at all — the
    // server is unreachable (down network/VPN), a different story from a
    // kernel restart. Surface it to the availability tracker so the overlay
    // explains itself instead of N raw «Failed to fetch» banners.
    if (!(e instanceof ApiError)) {
      reportKernelTransportFailure('unreachable')
    }
    throw e
  } finally {
    clearTimeout(timer)
    callerSignal?.removeEventListener('abort', relayAbort)
  }
}

// SupervisorCase is one attention item: a supervisor verdict family about one
// subject, folded across re-published verdicts (docs/supervisor-model.md §3).
export interface SupervisorCase {
  id: number
  case_key: string
  family: string
  cause: string
  subject: string
  project: string
  summary: string
  recommendation: string
  payload: Record<string, unknown>
  status: 'open' | 'decided' | 'digest'
  occurrences: number
  first_seen: string
  last_seen: string
  last_event_id: string
  decided_by?: string
  decided_at?: string
  decision?: string
}

export interface SupervisorQueue {
  cases: SupervisorCase[]
  count: number
  pending: number
  facets: { families: Record<string, number>; projects: Record<string, number>; family_last_seen: Record<string, string> }
}

/** One row of a supervisor-spend breakdown (by purpose or by model). */
export interface SupervisorUsageSlice {
  key: string
  calls: number
  tokens: number
  cost_usd: number
}

/** Token/cost aggregate of the supervisor model over one window — the
 *  dashboard's «Расход модели супервизора» card (supervisor.model.completed
 *  journal events, folded server-side). */
export interface SupervisorUsage {
  window: string
  from?: string
  calls: number
  prompt_tokens: number
  completion_tokens: number
  cached_tokens: number
  tokens: number
  cost_usd: number
  by_purpose: SupervisorUsageSlice[]
  by_model: SupervisorUsageSlice[]
}

// SreRollup is one bucket of the operational series (per project; Model '' =
// the project aggregate). Version-level SLIs live in agent-evolution's
// workspace_agent_version_metrics — this is system health over time.
export interface SreRollup {
  bucket_start: string
  granularity: 'hour' | 'day'
  project: string
  model: string
  runs_started: number
  runs_completed: number
  runs_failed: number
  runs_cancelled: number
  runs_running: number
  model_calls: number
  model_failures: number
  model_retries: number
  model_nudged: number
  latency_p50_ms: number
  latency_p95_ms: number
  total_tokens: number
  cached_tokens: number
  approvals_requested: number
  approvals_granted: number
  approvals_auto: number
  ask_human_answered: number
  hab_seconds: number
  hwt_seconds: number
  flow_efficiency: number
}

export const workspaceApi = {
  // Projects
  listProjects: () => request<{ projects: Project[] }>('/v1/workspace/projects'),
  getProject: (id: string) => request<Project>(`/v1/workspace/projects/${id}`),
  createProject: (data: { id?: string; name: string; description?: string; org_units?: string[] }) =>
    request<Project>('/v1/workspace/projects', { method: 'POST', body: JSON.stringify(data) }),
  updateProject: (id: string, data: { name: string; description?: string; default_agent_id?: string; default_model?: string; org_units?: string[] }) =>
    request<Project>(`/v1/workspace/projects/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  deleteProject: (id: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/projects/${id}`, { method: 'DELETE' }),
  listProjectMembers: (id: string) =>
    request<{ members: ProjectMember[] }>(`/v1/workspace/projects/${id}/members`),
  addProjectMember: (id: string, data: { user_id: string; role: string }) =>
    request<{ added: boolean }>(`/v1/workspace/projects/${id}/members`, { method: 'POST', body: JSON.stringify(data) }),
  removeProjectMember: (id: string, userID: string) =>
    request<{ removed: boolean }>(`/v1/workspace/projects/${id}/members/${userID}`, { method: 'DELETE' }),

  // Files (multipart — bypasses the JSON request() helper)
  uploadFile: async (projectId: string, file: File): Promise<UploadedFile> => {
    const body = new FormData()
    body.append('file', file)
    const response = await fetch(`${KERNEL_API}/v1/workspace/projects/${projectId}/files`, {
      method: 'POST',
      body,
      headers: authHeaders(),
    })
    if (!response.ok) {
      const payload = await response.json().catch(() => ({}))
      throw new Error(payload.error ?? `HTTP ${response.status}`)
    }
    return response.json()
  },

  // File download from the project sandbox: chat messages carry /workspace/...
  // paths produced by agents; this fetches them with auth and hands the blob
  // to the browser as a download.
  // Raw authenticated fetch of the same endpoint — the preview path needs the
  // Response (blob for images, text for documents) instead of a forced save.
  fetchFile: async (projectId: string, path: string): Promise<Response> => {
    const query = new URLSearchParams({ path })
    return fetch(`${KERNEL_API}/v1/workspace/projects/${projectId}/files?${query}`, {
      headers: authHeaders(),
    })
  },
  downloadFile: async (projectId: string, path: string): Promise<void> => {
    const query = new URLSearchParams({ path })
    const response = await fetch(`${KERNEL_API}/v1/workspace/projects/${projectId}/files?${query}`, {
      headers: authHeaders(),
    })
    if (!response.ok) {
      const payload = await response.json().catch(() => ({}))
      throw new Error(payload.error ?? `HTTP ${response.status}`)
    }
    const blob = await response.blob()
    const disposition = response.headers.get('Content-Disposition') ?? ''
    const match = disposition.match(/filename\*?=(?:UTF-8'')?"?([^";]+)/i)
    const fallback = path.split('/').filter(Boolean).pop() ?? 'download'
    const name = match ? decodeURIComponent(match[1]) : fallback
    const url = URL.createObjectURL(blob)
    const anchor = document.createElement('a')
    anchor.href = url
    anchor.download = name
    document.body.appendChild(anchor)
    anchor.click()
    anchor.remove()
    URL.revokeObjectURL(url)
  },

  // Agents
  listAllAgents: () => request<{ agents: Agent[]; pending_proposals?: Record<string, number> }>('/v1/workspace/agents'),
  listAgentsByProject: (projectId: string) =>
    request<{ agents: Agent[] }>(`/v1/workspace/projects/${projectId}/agents`),
  getAgent: (id: string) => request<Agent>(`/v1/workspace/agents/${id}`),
  createAgent: (data: Partial<Agent> & { name: string }) =>
    request<Agent>('/v1/workspace/agents', { method: 'POST', body: JSON.stringify(data) }),
  updateAgent: (id: string, data: Partial<Agent>) =>
    request<Agent>(`/v1/workspace/agents/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  // The uniform enable/disable switch (the trigger pattern): a dedicated
  // POST, never part of the config PUT.
  setAgentEnabled: (id: string, enabled: boolean) =>
    request<Agent>(`/v1/workspace/agents/${id}/enabled`, { method: 'POST', body: JSON.stringify({ enabled }) }),
  deleteAgent: (id: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/agents/${id}`, { method: 'DELETE' }),
  listAgentVersions: (id: string) =>
    request<{ versions: AgentVersion[] }>(`/v1/workspace/agents/${id}/versions`),
  rollbackAgentVersion: (id: string, version: number) =>
    request<Agent>(`/v1/workspace/agents/${id}/versions/${version}/rollback`, { method: 'POST' }),
  listAgentRuns: (id: string) =>
    request<{ runs: Run[] }>(`/v1/workspace/agents/${id}/runs`),
  getAgentPrompt: (id: string) =>
    request<{ agent_id: string; version: number; source: string; prompt: string }>(`/v1/workspace/agents/${id}/prompt`),
  listAgentProposals: (id: string) =>
    request<{ proposals: AgentProposal[] }>(`/v1/workspace/agents/${id}/proposals`),
  // Installation judge model (docs/agent-evolution.md §8): the knowledge
  // contours resolve their judge model through it.
  getJudgeConfig: () =>
    request<JudgeConfig>('/v1/workspace/evaluation-judge'),
  updateJudgeConfig: (model: string) =>
    request<JudgeConfig>('/v1/workspace/evaluation-judge', { method: 'PUT', body: JSON.stringify({ model }) }),
  // Database backup (run history included): size estimate, running dump with
  // live progress, and finished artifacts. Admin-only (kernel RoleAdmin).
  backupSize: () => request<BackupSize>('/v1/backup/size'),
  backupList: () => request<BackupSummary>('/v1/backup'),
  startBackup: () => request<{ id: string; status: string }>('/v1/backup', { method: 'POST' }),
  downloadBackup: (id: string): Promise<Blob> =>
    fetch(`${KERNEL_API}/v1/backup/${encodeURIComponent(id)}/download`, { headers: { ...authHeaders() } }).then(async (resp) => {
      if (!resp.ok) throw new Error(`${resp.status} ${await resp.text()}`)
      return resp.blob()
    }),

  restoreBackup: (id: string, confirm: string) =>
    request<{ id: string; status: string }>(`/v1/backup/${encodeURIComponent(id)}/restore`, { method: 'POST', body: JSON.stringify({ confirm }) }),
  getBackupSchedule: () => request<BackupSchedule>('/v1/backup/schedule'),
  setBackupSchedule: (s: BackupSchedule) => request<BackupSchedule>('/v1/backup/schedule', { method: 'PUT', body: JSON.stringify(s) }),

  // Supervisor panel (docs/supervisor-model.md): the models that work for the
  // administrator plus the human-attention estimate coefficients.
  getSupervisorSettings: () =>
    request<SupervisorSettings>('/v1/workspace/supervisor'),
  updateSupervisorSettings: (settings: SupervisorSettingsUpdate) =>
    request<SupervisorSettings>('/v1/workspace/supervisor', { method: 'PUT', body: JSON.stringify(settings) }),
  // Close a verdict in the problem queue (journaled, audited; nothing the
  // verdict proposes is applied or reverted).
  acknowledgeSupervisorVerdict: (eventID: string) =>
    request<{ acknowledged: string }>('/v1/workspace/supervisor/verdicts/acknowledge', { method: 'POST', body: JSON.stringify({ event_id: eventID }) }),
  // Durable ack state: the full closed set for the queue, and a batch ack
  // for the bulk actions (one round-trip instead of a request per row).
  listSupervisorAcks: () =>
    request<{ ids: string[] }>('/v1/workspace/supervisor/acks'),
  ackSupervisorVerdicts: (verdictEventIDs: string[]) =>
    request<{ acknowledged: string[] }>('/v1/workspace/supervisor/acks', { method: 'POST', body: JSON.stringify({ verdict_event_ids: verdictEventIDs }) }),
  // The attention queue (docs/supervisor-model.md §3): cases server-side —
  // stable pagination, facets and one badge truth. The journal outgrew the
  // client-page windows (the empty-tab incident: the oldest 500 verdicts,
  // all decided weeks ago), so the queue is a table, not an event scan.
  listSupervisorQueue: (params?: { family?: string; project?: string; show_resolved?: boolean; limit?: number; offset?: number }) => {
    const query = new URLSearchParams()
    if (params?.family) query.set('family', params.family)
    if (params?.project) query.set('project', params.project)
    if (params?.show_resolved) query.set('show_resolved', '1')
    if (params?.limit) query.set('limit', String(params.limit))
    if (params?.offset) query.set('offset', String(params.offset))
    const qs = query.toString()
    return request<SupervisorQueue>(`/v1/workspace/supervisor/queue${qs ? `?${qs}` : ''}`)
  },
  // Decide a case: an action (invalidate the losing knowledge, …) or a plain
  // acknowledge. Decided cases never reopen — re-published verdicts only
  // bump their occurrence counter.
  decideSupervisorCase: (caseKey: string, decision: string, comment?: string) =>
    request<SupervisorCase>('/v1/workspace/supervisor/queue/decide', { method: 'POST', body: JSON.stringify({ case_key: caseKey, decision, comment }) }),
  // The operational agentSRE series (docs/supervisor-model.md §3): bucketed
  // health per project/model for the Signals panel and trend display.
  listSreRollup: (params?: { granularity?: 'hour' | 'day'; since?: string; project?: string; model?: string }) => {
    const query = new URLSearchParams()
    query.set('granularity', params?.granularity ?? 'hour')
    if (params?.since) query.set('since', params.since)
    if (params?.project) query.set('project', params.project)
    if (params?.model) query.set('model', params.model)
    return request<{ rollups: SreRollup[]; count: number }>(`/v1/workspace/sre/rollup?${query.toString()}`)
  },
  // Supervisor model spend (docs/supervisor-model.md §7): tokens/cost of the
  // background judge passes over one window, split by purpose and model.
  supervisorUsage: (window: string) =>
    request<SupervisorUsage>(`/v1/workspace/supervisor/usage?window=${encodeURIComponent(window)}`),
  // Hint tier effectiveness (docs/supervisor-model.md §6.6): helpful/harmful
  // rates per matcher tier — the semantic-vs-lexical A/B evidence.
  hintEffectiveness: (project?: string) => {
    const query = new URLSearchParams()
    if (project) query.set('project', project)
    const qs = query.toString()
    return request<{ tiers: { tier: string; helpful: number; harmful: number; helpful_rate_pct: number }[]; since: string }>(
      `/v1/observations/hints/effectiveness${qs ? `?${qs}` : ''}`)
  },
  // Judge-driven knowledge-area normalization: merge duplicate/raw topic and
  // entity values into canonical areas, hide garbage (file names etc.).
  normalizeKnowledgeAreas: (project: string) =>
    request<AreaNormalizationResult>('/v1/workspace/knowledge-areas/normalize', { method: 'POST', body: JSON.stringify({ project }) }),
  createAgentProposal: (id: string, data: { problem: string; change: string; effect?: string; description?: string; definition?: { constraints?: string[]; completion?: string[] }; evidence?: string[] }) =>
    request<AgentProposal>(`/v1/workspace/agents/${id}/proposals`, { method: 'POST', body: JSON.stringify(data) }),
  rejectAgentProposal: (id: string, proposalId: number) =>
    request<AgentProposal>(`/v1/workspace/agents/${id}/proposals/${proposalId}/reject`, { method: 'POST' }),
  listBuiltinAgents: () =>
    request<{ builtins: BuiltinAgentSpec[] }>('/v1/workspace/agents/builtins'),
  // Sandbox profiles (docs/sandbox-profiles.md §6)
  listSandboxProfiles: () =>
    request<{ profiles: SandboxProfile[] }>('/v1/workspace/sandbox-profiles'),
  // Sandbox wizard (docs/sandbox-profiles.md): plain-language task
  // description -> sandbox profile draft from the supervisor-scope model.
  sandboxBuilder: (description: string) =>
    request<SandboxDraft>('/v1/workspace/sandbox-profiles/builder', { method: 'POST', body: JSON.stringify({ description }) }),
  // Layer-builder preview (docs/sandbox-profiles.md §5.1 phase 2): the exact
  // Dockerfile a build would run, composed without touching Docker.
  previewSandboxRecipe: (base: string, packages: string[]) =>
    request<{ dockerfile: string }>('/v1/workspace/sandbox-profiles/preview', { method: 'POST', body: JSON.stringify({ base, packages }) }),
  // Operator-recipe preview (spec §4): validates dockerfile_override through
  // the same strict path a build would take and echoes the text back when
  // valid; a 422 carries the line-numbered violations the form shows.
  previewSandboxDockerfile: (dockerfile: string) =>
    request<{ dockerfile: string }>('/v1/workspace/sandbox-profiles/preview', { method: 'POST', body: JSON.stringify({ dockerfile_override: dockerfile }) }),
  // Pull an external image reference and pin its digest into the profile.
  pullSandboxProfile: (id: string, reference: string) =>
    request<SandboxProfile>(`/v1/workspace/sandbox-profiles/${encodeURIComponent(id)}/pull`, { method: 'POST', body: JSON.stringify({ reference }), timeoutMs: 15 * 60 * 1000 } as RequestInit & { timeoutMs: number }),
  // Docker builds run for minutes: 15 minutes of client patience, and the
  // server finishes the build even if the client gives up (detached context).
  buildSandboxProfile: (id: string) =>
    request<SandboxProfile>(`/v1/workspace/sandbox-profiles/${id}/build`, { method: 'POST', timeoutMs: 15 * 60 * 1000 } as RequestInit & { timeoutMs: number }),
  createSandboxProfile: (data: Partial<SandboxProfile> & { id: string; name: string }) =>
    request<SandboxProfile>('/v1/workspace/sandbox-profiles', { method: 'POST', body: JSON.stringify(data) }),
  updateSandboxProfile: (id: string, data: Partial<SandboxProfile>) =>
    request<SandboxProfile>(`/v1/workspace/sandbox-profiles/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  setSandboxProfileEnabled: (id: string, enabled: boolean) =>
    request<SandboxProfile>(`/v1/workspace/sandbox-profiles/${id}/enabled`, { method: 'POST', body: JSON.stringify({ enabled }) }),
  deleteSandboxProfile: (id: string) =>
    request<{ deleted: string }>(`/v1/workspace/sandbox-profiles/${id}`, { method: 'DELETE' }),
  draftAgent: (description: string, final?: boolean) =>
    request<AgentDraft>('/v1/workspace/agents/draft', { method: 'POST', body: JSON.stringify({ description, final: final ?? false }) }),

  // Tasks
  // brief ships id/title only — prompts carry whole chat transcripts (up to
  // 1MB each), and pickers like the @-mention menu never read them.
  listTasks: (projectId: string, brief?: boolean) =>
    request<{ tasks: Task[] }>(`/v1/workspace/projects/${projectId}/tasks${brief ? '?brief=1' : ''}`),
  getTask: (id: string) => request<Task>(`/v1/workspace/tasks/${id}`),
  createTask: (data: { id?: string; project_id: string; agent_id?: string; title: string; prompt: string }) =>
    request<Task>('/v1/workspace/tasks', { method: 'POST', body: JSON.stringify(data) }),
  updateTask: (id: string, data: { prompt?: string; title?: string }) =>
    request<{ updated: boolean }>(`/v1/workspace/tasks/${id}`, { method: 'PATCH', body: JSON.stringify(data) }),
  deleteTask: (id: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/tasks/${id}`, { method: 'DELETE' }),

  // Runs
  // Server-side chat persistence (docs/resilience-and-scale.md §4): the
  // durable copy of UI conversations — survives browser data wipes and
  // follows the user across devices. The transcript shape is owned by the
  // UI; the backend stores it opaquely.
  listServerChats: (project: string) =>
    request<{ chats: { id: string; project_id: string; agent_id: string; task_id?: string; title: string; transcript: unknown[]; updated_at: string }[] }>(
      `/v1/workspace/chats?project=${encodeURIComponent(project)}`),
  putServerChat: (id: string, data: { project_id: string; agent_id?: string; task_id?: string; title: string; transcript: unknown[] }) =>
    request<{ id: string; updated_at: string }>(`/v1/workspace/chats/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(data) }),
  createConversation: (data: { id: string; agent_id: string; project_id: string; title?: string }) =>
    request<{ id: string; owner_id: string; agent_id: string; status: string }>('/v1/conversations', { method: 'POST', body: JSON.stringify(data) }),
  getConversation: (id: string) =>
    request<{ id: string; owner_id: string; agent_id: string; status: string; last_message_sequence?: number; metadata?: Record<string, unknown> }>(`/v1/conversations/${encodeURIComponent(id)}`),
  // Явные настройки разговора (тумблер «Внешнее исполнение»): без него ход
  // работает только в родной песочнице, тулы стенда/моста агенту не
  // предлагаются (иначе каждый ход провоцируется на «выпросить стенд»).
  updateConversation: (id: string, data: { external_execution: boolean }) =>
    request<{ id: string; metadata?: Record<string, unknown> }>(`/v1/conversations/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(data) }),
  postConversationMessage: (conversationId: string, data: { id: string; content: { text: string }; attachments?: UploadedFile[] }) =>
    request<{ message: { id: string; sequence: number }; response?: { id: string; content: { text?: string } | string; metadata?: { dispatch_task?: string } }; duplicate: boolean }>(
      `/v1/conversations/${encodeURIComponent(conversationId)}/messages`, { method: 'POST', body: JSON.stringify(data) }),
  // Остановка conversational-хода (§13.1): обрывает вызов модели в полёте —
  // «зациклившуюся» генерацию можно остановить кнопкой, не дожидаясь
  // таймаута. cancelled=false честно сообщает, что ход уже не в полёте.
  cancelConversationTurn: (conversationId: string, messageId: string) =>
    request<{ cancelled: boolean }>(
      `/v1/conversations/${encodeURIComponent(conversationId)}/messages/${encodeURIComponent(messageId)}/cancel`, { method: 'POST' }),
  // Правка своего сообщения и перезапуск разговора с этого шага (как в
  // десктопе): сервер переписывает текст, убирает из активной ветки всё
  // после сообщения и запускает ход заново. Вытесненное не удаляется —
  // остаётся в базе (ListAllConversationMessages).
  editConversationMessage: (conversationId: string, messageId: string, text: string, restart = true) =>
    request<{ message: { id: string; sequence: number; content: { text?: string } | string }; turn?: { id: string; status: string }; superseded: number; restarted: boolean }>(
      `/v1/conversations/${encodeURIComponent(conversationId)}/messages/${encodeURIComponent(messageId)}`, { method: 'PATCH', body: JSON.stringify({ content: { text }, restart }) }),
  // Нормализованное хранилище сообщений: после done стрима UI дозабирает
  // durable-ответ хода (ответ и completed пишутся атомарно на бэке; стрим
  // может закрыться на долю секунды раньше записи ответа). Метаданные ответа
  // несут предложение задачи (dispatch_task) — маркер DISPATCH_TASK,
  // вырезанный ядром из видимого текста.
  getConversationMessages: (conversationId: string, afterSequence = 0, limit = 50) =>
    request<{ messages: { id: string; sequence: number; parent_message_id?: string; sender_type: string; source?: string; source_message_id?: string; status: string; content: { text?: string } | string; created_at?: string; metadata?: { dispatch_task?: string } }[] }>(
      `/v1/conversations/${encodeURIComponent(conversationId)}/messages?after_sequence=${afterSequence}&limit=${limit}`),
  routeConversationMessage: (conversationId: string, data: { text: string; has_attachments: boolean }) =>
    request<{ target: { type: string; id: string }; intent: string; operation: string; execution: string; confidence: number; requires_tools: boolean; requires_clarification: boolean }>(
      `/v1/conversations/${encodeURIComponent(conversationId)}/route`, { method: 'POST', body: JSON.stringify(data) }),
  linkConversationTask: (conversationId: string, data: { origin_message_id: string; task_id: string; run_id: string; project_id: string; status?: string }) =>
    request<{ conversation_id: string; task_id: string; run_id: string; status: string }>(
      `/v1/conversations/${encodeURIComponent(conversationId)}/tasks`, { method: 'POST', body: JSON.stringify(data) }),
  getConversationTasks: (conversationId: string) =>
    request<{ tasks: { id: string; conversation_id: string; origin_message_id?: string; task_id: string; run_id?: string; project_id?: string; status: string; created_at: string; completed_at?: string }[] }>(
      `/v1/conversations/${encodeURIComponent(conversationId)}/tasks`),
  getConversationInteractions: (conversationId: string) =>
    request<{ interactions: { id: string; interaction_type: string; domain_object_type: string; domain_object_id: string; target_version?: number; assigned_to?: string; status: string; reference: { type: string; id: string; version?: number; source_message_id?: string } }[] }>(
      `/v1/conversations/${encodeURIComponent(conversationId)}/interactions`),
  deleteServerChat: (id: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/chats/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  startRun: (taskId: string, data?: { agent_id?: string; model?: string; hint_query?: string }) =>
    request<{ run_id: string; task_id: string; project: string; status: string }>(
      `/v1/workspace/tasks/${taskId}/runs`, { method: 'POST', body: JSON.stringify(data ?? {}) }),
  getRun: (runId: string) => request<Run>(`/v1/workspace/runs/${runId}`),
  cancelRun: (runId: string) => request<{ run_id: string; status: string }>(`/v1/workspace/runs/${runId}/cancel`, { method: 'POST' }),
  // Force stop (docs/agent-delegation.md §runs ops): TerminateWorkflow kills
  // even a workflow stuck failing its determinism check; the endpoint
  // journals the terminal run.cancelled itself.
  terminateRun: (runId: string, project: string, sourceId?: string) =>
    request<{ run_id: string; status: string }>(`/v1/agent/runs/${encodeURIComponent(runId)}/terminate?project=${encodeURIComponent(project)}${sourceId ? `&source_id=${encodeURIComponent(sourceId)}` : ''}`, { method: 'POST' }),
  // Explicit Run Instruction (docs/conversation-runtime-improvement.md §3.2,
  // §12.2): the text goes to ONE running run by its id (kernel.user_note
  // signal, drained at the executor's nearest turn boundary). This is a
  // deliberate action on a specific run — never a fallback for sending a chat
  // message. A 409 means the run is already terminal.
  appendRunNote: (runId: string, text: string, project: string) =>
    request<{ accepted: boolean }>(`/v1/agent/runs/${encodeURIComponent(runId)}/note?project=${encodeURIComponent(project)}`, { method: 'POST', body: JSON.stringify({ text }) }),
  getTrajectory: (runId: string) => request<any>(`/v1/workspace/runs/${runId}/trajectory`),
  getProjection: (projectId: string) => request<any>(`/v1/workspace/projects/${projectId}/projection`),
  compareRuns: (runA: string, runB: string) => request<any>(`/v1/workspace/runs/compare?a=${runA}&b=${runB}`),
  getArtifacts: (runId: string) => request<any>(`/v1/workspace/runs/${runId}/artifacts`),
  listRuns: (taskId: string) =>
    request<{ runs: Run[] }>(`/v1/workspace/tasks/${taskId}/runs`),

  // Providers
  listProviders: () => request<{ providers: Provider[] }>('/v1/workspace/providers'),
  getProvider: (id: string) => request<Provider>(`/v1/workspace/providers/${id}`),
  createProvider: (data: { id?: string; name: string; base_url: string; api_key_ref?: string; auth?: string; models?: string[]; model_limits?: Record<string, { max_output_tokens?: number }>; max_concurrent_requests?: number; org_unit_id?: string }) =>
    request<Provider>('/v1/workspace/providers', { method: 'POST', body: JSON.stringify(data) }),
  updateProvider: (id: string, data: Partial<Provider>) =>
    request<Provider>(`/v1/workspace/providers/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  deleteProvider: (id: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/providers/${id}`, { method: 'DELETE' }),
  // Catalog sync (providermodels.go): refresh mirrors the stored provider's
  // catalog; probe previews a not-yet-saved form's catalog without persisting.
  refreshProviderModels: (id: string) =>
    request<{ models: string[]; count: number }>(`/v1/workspace/providers/${id}/refresh-models`, { method: 'POST' }),
  probeProviderModels: (data: { base_url: string; api_key_ref?: string; auth?: string }) =>
    request<{ models: string[]; count: number }>('/v1/workspace/providers/probe-models', { method: 'POST', body: JSON.stringify(data) }),
  // One minimal chat completion with the STORED credential — the runtime
  // path of call_model in one click (probe-models only authenticates
  // /models with a raw form value).
  setProviderEnabled: (id: string, enabled: boolean) =>
    request<Provider>(`/v1/workspace/providers/${id}/enabled`, { method: 'POST', body: JSON.stringify({ enabled }) }),
  testProviderGeneration: (id: string, model?: string) =>
    request<{ ok: boolean; request: { method: string; url: string; headers: Record<string, string>; body: string }; response: { status: number; headers: Record<string, string>; body: string } }>(`/v1/workspace/providers/${id}/test-generation${model ? '?model=' + encodeURIComponent(model) : ''}`, { method: 'POST', timeoutMs: 120_000 } as RequestInit & { timeoutMs: number }),

  // Triggers. listTriggers without a project hits the global listing
  // (docs/activity-scoping.md §5) — server-side constrained to the visible
  // projects — and includes a per-trigger project attribution for the UI.
  listTriggers: (projectId?: string) =>
    request<{ triggers: Trigger[] }>(projectId && projectId.trim() ? `/v1/workspace/projects/${encodeURIComponent(projectId.trim())}/triggers` : '/v1/workspace/triggers'),
  createTrigger: (data: Partial<Trigger>) =>
    request<Trigger>('/v1/workspace/triggers', { method: 'POST', body: JSON.stringify(data) }),
  updateTrigger: (id: string, data: Partial<Trigger>) =>
    request<Trigger>(`/v1/workspace/triggers/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  deleteTrigger: (id: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/triggers/${id}`, { method: 'DELETE' }),
  // Per-trigger webhook delivery token: generate returns the raw "whk_…"
  // credential exactly once; revoke clears it (deliveries fall back to the
  // regular writer authorization).
  generateWebhookToken: (id: string) =>
    request<{ trigger_id: string; token: string }>(`/v1/workspace/triggers/${id}/webhook-token`, { method: 'POST' }),
  revokeWebhookToken: (id: string) =>
    request<{ trigger_id: string; revoked: boolean }>(`/v1/workspace/triggers/${id}/webhook-token`, { method: 'DELETE' }),
  // Test fire with demo payload (202 = run started; 403/422/409 = rejection
  // with the reason the real fire would have hit).
  testTrigger: (id: string, payload?: Record<string, unknown>) =>
    request<{ trigger_id: string; run_id: string; workflow_id: string }>(`/v1/workspace/triggers/${id}/test`, { method: 'POST', body: JSON.stringify({ payload: payload ?? null }) }),

  // Execution identities (org-structure.md §20): CRUD is admin-gated; the
  // store defaults absent allowed-lists to ["*"], so an empty list = any.
  listExecutionIdentities: () =>
    request<{ identities: ExecutionIdentity[] }>('/v1/workspace/execution-identities'),
  createExecutionIdentity: (data: Partial<ExecutionIdentity> & { name: string }) =>
    request<ExecutionIdentity>('/v1/workspace/execution-identities', { method: 'POST', body: JSON.stringify(data) }),
  updateExecutionIdentity: (id: string, data: Partial<ExecutionIdentity> & { name: string }) =>
    request<ExecutionIdentity>(`/v1/workspace/execution-identities/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  deleteExecutionIdentity: (id: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/execution-identities/${id}`, { method: 'DELETE' }),

  // Skills (workspace-global registry)
  listSkills: () =>
    request<{ skills: Skill[]; count: number }>('/v1/workspace/skills'),

  // Stand-to-stand transfer (docs/user/operations.md §2): export downloads
  // the raw envelope (browser saves the file), import posts it back and
  // returns the per-item report.
  exportTransfer: (type: 'skills' | 'agents' | 'all', ids?: string[]) => {
    const params = new URLSearchParams({ type })
    if (ids && ids.length > 0) params.set('ids', ids.join(','))
    return fetch(`/kernel-api/v1/workspace/export?${params.toString()}`, { headers: { ...authHeaders() } }).then(async (resp) => {
      if (!resp.ok) throw new Error(`${resp.status} ${await resp.text()}`)
      return resp.blob()
    })
  },
  importTransfer: async (file: File, mode: 'merge' | 'overwrite'): Promise<TransferReport> => {
    const body = new FormData()
    body.append('file', file)
    const response = await fetch(`${KERNEL_API}/v1/workspace/import?mode=${mode}`, {
      method: 'POST',
      body,
      headers: authHeaders(),
    })
    if (!response.ok) {
      const payload = await response.json().catch(() => ({}))
      throw new Error(payload.error ?? `HTTP ${response.status}`)
    }
    return response.json()
  },
  getSkill: (id: string) => request<Skill>(`/v1/workspace/skills/${id}`),
  createSkill: (data: { id: string; name: string; description: string; version: string; markdown: string; manifest_yaml: string; org_unit_id?: string }) =>
    request<Skill>('/v1/workspace/skills', { method: 'POST', body: JSON.stringify(data) }),
  updateSkill: (id: string, data: SkillInput) =>
    request<Skill>(`/v1/workspace/skills/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  setSkillEnabled: (id: string, enabled: boolean) =>
    request<Skill>(`/v1/workspace/skills/${id}/enabled`, { method: 'POST', body: JSON.stringify({ enabled }) }),
  deleteSkill: (id: string) =>
    request<{ status: string }>(`/v1/workspace/skills/${id}`, { method: 'DELETE' }),
  listSkillVersions: (id: string) =>
    request<{ versions: SkillVersion[] }>(`/v1/workspace/skills/${id}/versions`),
  /** Propose a new draft version without touching the current revision (the
   * draft goes live only via applySkillVersion). manifest is the skill's
   * stored manifest object as-is; the server validates it and picks the
   * next free patch when the manifest version is taken. */
  proposeSkillVersion: (id: string, data: { markdown: string; manifest: Record<string, unknown>; origin?: string; source_runs?: string[]; change_summary?: string; observed_problem?: string; proposed_change?: string; expected_effect?: string }) => {
    // JSON is valid YAML: the stored manifest object travels as-is.
    const { manifest, ...rest } = data
    return request<SkillVersion>(`/v1/workspace/skills/${id}/versions`, { method: 'POST', body: JSON.stringify({ ...rest, manifest_yaml: JSON.stringify(manifest) }) })
  },
  applySkillVersion: (id: string, version: string) =>
    request<Skill>(`/v1/workspace/skills/${id}/versions/${version}/apply`, { method: 'POST' }),
  rejectSkillVersion: (id: string, version: string) =>
    request<SkillVersion>(`/v1/workspace/skills/${id}/versions/${version}/reject`, { method: 'POST' }),
  getSkillEvaluationSuite: (id: string) =>
    request<SkillEvaluationSuite>(`/v1/workspace/skills/${id}/evaluation-suite`),
  saveSkillEvaluationSuite: (id: string, cases: SkillEvaluationCase[]) =>
    request<SkillEvaluationSuite>(`/v1/workspace/skills/${id}/evaluation-suite`, { method: 'PUT', body: JSON.stringify({ cases }) }),
  runSkillEvaluation: (id: string, version?: string) =>
    request<SkillEvaluationRun>(`/v1/workspace/skills/${id}/evaluations`, { method: 'POST', body: JSON.stringify(version ? { version } : {}) }),
  listSkillEvaluationRuns: (id: string) =>
    request<{ runs: SkillEvaluationRun[] }>(`/v1/workspace/skills/${id}/evaluations`),
  validateSkill: (id: string, data: { markdown: string; manifest_yaml: string }) =>
    request<SkillValidation>(`/v1/workspace/skills/${id}/validate`, { method: 'POST', body: JSON.stringify(data) }),
  draftSkill: (description: string, final?: boolean) =>
    request<SkillDraft>('/v1/workspace/skills/draft', { method: 'POST', body: JSON.stringify({ description, final: final ?? false }) }),
  // agentskills.io import (multipart — bypasses the JSON request() helper).
  // `paths` mirrors `files`: Go's multipart reader strips directories from
  // filenames, so folder uploads (webkitRelativePath) travel side by side.
  importSkill: async (files: File[]): Promise<SkillImportResult> => {
    const body = new FormData()
    for (const file of files) {
      const relative = (file as File & { webkitRelativePath?: string }).webkitRelativePath
      body.append('paths', relative && relative.length > 0 ? relative : file.name)
      body.append('files', file)
    }
    const response = await fetch(`${KERNEL_API}/v1/workspace/skills/import`, {
      method: 'POST',
      body,
      headers: authHeaders(),
    })
    if (!response.ok) {
      const payload = await response.json().catch(() => ({}))
      throw new Error(payload.error ?? `HTTP ${response.status}`)
    }
    return response.json()
  },
  listSkillExecutions: (id: string) =>
    request<{ executions: SkillExecution[] }>(`/v1/workspace/skills/${id}/executions`),
  listSkillMemory: (id: string) =>
    request<{ memory: SkillMemoryItem[] }>(`/v1/workspace/skills/${id}/memory`),

  // Teams (docs/agent-teams.md). CRUD mirrors skills: a human save (PUT) is
  // itself the approval for the same version string; draft versions come from
  // the (wave E) builder / (wave G) evolution proposals and need an explicit
  // apply before they can launch.
  listTeams: () =>
    request<{ teams: Team[]; count: number }>('/v1/workspace/teams'),
  getTeam: (id: string) => request<Team>(`/v1/workspace/teams/${id}`),
  createTeam: (data: { id?: string; name: string; description?: string; version?: string; manifest: TeamManifest; org_unit_id?: string }) =>
    request<Team>('/v1/workspace/teams', { method: 'POST', body: JSON.stringify(data) }),
  updateTeam: (id: string, data: { name: string; description?: string; version?: string; manifest: TeamManifest }) =>
    request<Team>(`/v1/workspace/teams/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  setTeamEnabled: (id: string, enabled: boolean) =>
    request<Team>(`/v1/workspace/teams/${id}/enabled`, { method: 'POST', body: JSON.stringify({ enabled }) }),
  deleteTeam: (id: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/teams/${id}`, { method: 'DELETE' }),
  listTeamVersions: (id: string) =>
    request<{ versions: TeamVersion[] }>(`/v1/workspace/teams/${id}/versions`),
  applyTeamVersion: (id: string, version: string) =>
    request<Team>(`/v1/workspace/teams/${id}/versions/${version}/apply`, { method: 'POST' }),
  rejectTeamVersion: (id: string, version: string) =>
    request<TeamVersion>(`/v1/workspace/teams/${id}/versions/${version}/reject`, { method: 'POST' }),
  // Launch preview (wave C): resolves every slot against the caller's roster
  // without starting anything — a preview never fails as a whole, ambiguous
  // and unresolvable slots are reported per slot.
  resolveTeam: (id: string, project: string, version?: string) => {
    const query = new URLSearchParams({ project })
    if (version) query.set('version', version)
    return request<TeamResolvePreview>(`/v1/agent/teams/${id}/resolve?${query.toString()}`)
  },
  // Start a team run: bindings are explicit launch-time overrides (slot →
  // agent); a 409 lists candidates for an ambiguous slot, a 422 lists the
  // requirements no visible agent satisfies.
  startTeamRun: (id: string, data: { project: string; goal: string; version?: string; bindings?: Record<string, string> }) =>
    request<TeamRunStartResult>(`/v1/agent/teams/${id}/runs`, { method: 'POST', body: JSON.stringify(data) }),

  // Team telemetry (wave G): run-tree rollup, per-version metrics and the
  // deterministic evolution detector.
  teamRunCost: (project: string, runId: string) => {
    const query = new URLSearchParams({ project, run_id: runId })
    return request<TeamRunCost>(`/v1/agent/cost/team-run?${query.toString()}`)
  },
  teamMetrics: (id: string, project: string) => {
    const query = new URLSearchParams({ project })
    return request<TeamMetrics>(`/v1/workspace/teams/${id}/metrics?${query.toString()}`)
  },
  detectTeamEvolution: (id: string, project: string) =>
    request<{ detected: boolean; version?: TeamVersion; reason?: string }>(`/v1/workspace/teams/${id}/evolution/detect?project=${encodeURIComponent(project)}`, { method: 'POST' }),

  // Team creation wizard (wave E): natural language in, a validated manifest
  // draft out. Creates nothing — the draft only prefills the form.
  draftTeam: (description: string, final?: boolean) =>
    request<TeamDraft>('/v1/workspace/teams/builder', { method: 'POST', body: JSON.stringify({ description, final: final ?? false }) }),

  // MCP servers (workspace-global registry)
  listMCPServers: () =>
    request<{ servers: MCPServer[]; count: number }>('/v1/workspace/mcp-servers'),
  getMCPServer: (id: string) => request<MCPServer>(`/v1/workspace/mcp-servers/${id}`),
  createMCPServer: (data: Partial<MCPServer> & { name: string }) =>
    request<MCPServer>('/v1/workspace/mcp-servers', { method: 'POST', body: JSON.stringify(data) }),
  updateMCPServer: (id: string, data: Partial<MCPServer>) =>
    request<MCPServer>(`/v1/workspace/mcp-servers/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  setMCPServerEnabled: (id: string, enabled: boolean) =>
    request<MCPServer>(`/v1/workspace/mcp-servers/${id}/enabled`, { method: 'POST', body: JSON.stringify({ enabled }) }),
  deleteMCPServer: (id: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/mcp-servers/${id}`, { method: 'DELETE' }),
  discoverMCPServer: (data: Partial<MCPServer>) =>
    request<MCPDiscoverResult>('/v1/workspace/mcp-servers/discover', { method: 'POST', body: JSON.stringify(data) }),
  listMCPTools: () =>
    request<{ servers: Record<string, MCPServerTools>; builtins: MCPToolInfo[] }>('/v1/workspace/mcp-tools'),

  // Secrets (docs/secrets-management.md Phase 1): values are write-only.
  listSecrets: () =>
    request<{ secrets: Secret[]; count: number }>('/v1/workspace/secrets'),
  createSecret: (data: Partial<Secret> & { name: string; value?: string }) =>
    request<Secret>('/v1/workspace/secrets', { method: 'POST', body: JSON.stringify(data) }),
  updateSecret: (id: string, data: Partial<Secret> & { value?: string }) =>
    request<Secret>(`/v1/workspace/secrets/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  setSecretEnabled: (id: string, enabled: boolean) =>
    request<Secret>(`/v1/workspace/secrets/${id}/enabled`, { method: 'POST', body: JSON.stringify({ enabled }) }),
  deleteSecret: (id: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/secrets/${id}`, { method: 'DELETE' }),
  setSecretValue: (id: string, value: string) =>
    request<{ stored: boolean }>(`/v1/workspace/secrets/${id}/value`, { method: 'POST', body: JSON.stringify({ value }) }),

  // Reference artifacts (docs/artifact-registry.md phase 2): bodies load on
  // demand; lifecycle filters (status/kind/saga) narrow the listing.
  listArtifacts: (params?: { status?: string; kind?: string; saga_id?: string; q?: string; tag?: string; provider?: string; org?: string; author?: string; author_unit?: string; created_after?: string; created_before?: string; limit?: number; offset?: number }) => {
    const query = new URLSearchParams()
    if (params?.status) query.set('status', params.status)
    if (params?.kind) query.set('kind', params.kind)
    if (params?.saga_id) query.set('saga_id', params.saga_id)
    if (params?.q) query.set('q', params.q)
    if (params?.tag) query.set('tag', params.tag)
    if (params?.provider) query.set('provider', params.provider)
    if (params?.org) query.set('org_unit', params.org)
    if (params?.author) query.set('author', params.author)
    if (params?.author_unit) query.set('author_unit', params.author_unit)
    if (params?.created_after) query.set('created_after', params.created_after)
    if (params?.created_before) query.set('created_before', params.created_before)
    if (params?.limit) query.set('limit', String(params.limit))
    if (params?.offset) query.set('offset', String(params.offset))
    const suffix = query.size > 0 ? `?${query.toString()}` : ''
    return request<{ artifacts: Artifact[]; count: number }>(`/v1/workspace/artifacts${suffix}`)
  },
  // My approvals inbox: open review rounds addressed to me (or requested by
  // me), each with the artifact the round is about and WHICH reviewer
  // entries my profile satisfied.
  artifactInbox: () =>
    request<{ entries: ArtifactInboxEntry[]; count: number }>('/v1/workspace/artifacts/inbox'),
  // The tag editor: replaces the artifact's tag set (operators only).
  setArtifactTags: (id: string, tags: string[]) =>
    request<{ artifact: Artifact }>(`/v1/workspace/artifacts/${id}/tags`, { method: 'POST', body: JSON.stringify({ tags }) }),
  // Bulk «global/local»: project_id = '' releases the artifact to registry-global.
  setArtifactProject: (id: string, projectId: string) =>
    request<{ artifact: Artifact }>(`/v1/workspace/artifacts/${id}/project`, { method: 'POST', body: JSON.stringify({ project_id: projectId }) }),  // Distinct catalog tags, most-used first — the filter dropdown's options.
  artifactTags: () =>
    request<{ tags: Array<{ tag: string; count: number }> }>('/v1/workspace/artifacts/tags'),
  getArtifact: (id: string) =>
    request<{ artifact: Artifact; offset: number; next_offset: number; truncated: boolean }>(`/v1/workspace/artifacts/${id}`),
  listArtifactVersions: (id: string) =>
    request<{ versions: ArtifactVersion[] }>(`/v1/workspace/artifacts/${id}/versions`),
  getArtifactRevision: (id: string) =>
    request<{ revision: ArtifactVersion | null }>(`/v1/workspace/artifacts/${id}/revision`),
  createArtifact: (data: Partial<Artifact> & { id: string; title: string }) =>
    request<Artifact>('/v1/workspace/artifacts', { method: 'POST', body: JSON.stringify(data) }),
  updateArtifact: (id: string, data: Partial<Artifact>) =>
    request<Artifact>(`/v1/workspace/artifacts/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  startArtifactRevision: (id: string, content: string) =>
    request<Artifact>(`/v1/workspace/artifacts/${id}/revision`, { method: 'POST', body: JSON.stringify({ content }) }),
  deprecateArtifact: (id: string) =>
    request<Artifact>(`/v1/workspace/artifacts/${id}/deprecate`, { method: 'POST', body: '{}' }),
  reviveArtifact: (id: string) =>
    request<Artifact>(`/v1/workspace/artifacts/${id}/revive`, { method: 'POST', body: '{}' }),
  deleteArtifact: (id: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/artifacts/${id}`, { method: 'DELETE' }),
  submitArtifact: (id: string, data: { reviewers: string[]; mode?: string; note?: string }) =>
    request<ArtifactReview>(`/v1/workspace/artifacts/${id}/submit`, { method: 'POST', body: JSON.stringify(data) }),
  listArtifactReviews: (id: string) =>
    request<{ reviews: ArtifactReview[] }>(`/v1/workspace/artifacts/${id}/reviews`),
  listArtifactAnnotations: (id: string, version: number) =>
    request<{ annotations: ArtifactAnnotation[] }>(`/v1/workspace/artifacts/${id}/annotations?version=${version}`),
  addArtifactAnnotation: (id: string, data: Omit<ArtifactAnnotation, 'id' | 'created_by' | 'created_at'>) =>
    request<ArtifactAnnotation>(`/v1/workspace/artifacts/${id}/annotations`, { method: 'POST', body: JSON.stringify(data) }),
  deleteArtifactAnnotation: (id: string, annotationId: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/artifacts/${id}/annotations/${annotationId}`, { method: 'DELETE' }),
  resolveArtifactReview: (id: string, reviewId: string, approve: boolean, comment: string) =>
    request<{ review: ArtifactReview; artifact: Artifact }>(`/v1/workspace/artifacts/${id}/reviews/${reviewId}/${approve ? 'approve' : 'reject'}`, { method: 'POST', body: JSON.stringify({ comment }) }),
  addArtifactReviewers: (id: string, reviewId: string, reviewers: string[]) =>
    request<ArtifactReview>(`/v1/workspace/artifacts/${id}/reviews/${reviewId}/reviewers`, { method: 'POST', body: JSON.stringify({ reviewers }) }),
  delegateArtifactReview: (id: string, reviewId: string, target: string) =>
    request<ArtifactReview>(`/v1/workspace/artifacts/${id}/reviews/${reviewId}/delegate`, { method: 'POST', body: JSON.stringify({ target }) }),
  cancelArtifactReview: (id: string, reviewId: string) =>
    request<{ review: ArtifactReview; artifact: Artifact }>(`/v1/workspace/artifacts/${id}/reviews/${reviewId}/cancel`, { method: 'POST', body: '{}' }),
  setArtifactReviewMode: (id: string, reviewId: string, mode: 'all' | 'any') =>
    request<{ review: ArtifactReview; artifact?: Artifact }>(`/v1/workspace/artifacts/${id}/reviews/${reviewId}/mode`, { method: 'POST', body: JSON.stringify({ mode }) }),
  artifactReferences: () =>
    request<{ references: Record<string, string[]> }>('/v1/workspace/artifacts/references'),

  // Research sessions (docs/human-knowledge-explorer.md §11): saved
  // knowledge-explorer investigations. The payload is references only; the
  // list stays light, the full payload arrives on get.
  listResearchSessions: (project: string) =>
    request<{ sessions: ResearchSession[] }>(`/v1/workspace/research-sessions?project=${encodeURIComponent(project)}`),
  createResearchSession: (data: { project: string; title: string; payload: ResearchSessionPayload }) =>
    request<ResearchSession>('/v1/workspace/research-sessions', { method: 'POST', body: JSON.stringify(data) }),
  getResearchSession: (id: number) =>
    request<ResearchSession>(`/v1/workspace/research-sessions/${id}`),
  updateResearchSession: (id: number, data: { title: string; payload: ResearchSessionPayload }) =>
    request<ResearchSession>(`/v1/workspace/research-sessions/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  deleteResearchSession: (id: number) =>
    request<{ deleted: boolean }>(`/v1/workspace/research-sessions/${id}`, { method: 'DELETE' }),

  // Users
  listUsers: () => request<{ users: User[] }>('/v1/workspace/users'),
  userMetrics: () =>
    request<{ users: UserMetricsRow[] }>('/v1/workspace/users/metrics'),
  userStats: (userId: string, window: string) =>
    request<UserStats>(`/v1/workspace/users/${encodeURIComponent(userId)}/stats?window=${encodeURIComponent(window)}`),
  userFacts: (userId: string) =>
    request<{ facts: UserFact[] }>(`/v1/workspace/users/${encodeURIComponent(userId)}/facts`),
  addUserFact: (userId: string, fact: string) =>
    request<UserFact>(`/v1/workspace/users/${encodeURIComponent(userId)}/facts`, { method: 'POST', body: JSON.stringify({ fact }) }),
  updateUserFact: (userId: string, factId: number, fact: string) =>
    request<UserFact>(`/v1/workspace/users/${encodeURIComponent(userId)}/facts/${factId}`, { method: 'PUT', body: JSON.stringify({ fact }) }),
  deleteUserFact: (userId: string, factId: number) =>
    request<{ deleted: boolean }>(`/v1/workspace/users/${encodeURIComponent(userId)}/facts/${factId}`, { method: 'DELETE' }),
  getUser: (id: string) => request<User>(`/v1/workspace/users/${id}`),
  createUser: (data: { id?: string; name: string; email?: string; role: string; org_unit_id?: string; attributes?: Record<string, string> }) =>
    request<User>('/v1/workspace/users', { method: 'POST', body: JSON.stringify(data) }),
  updateUser: (id: string, data: Partial<User>) =>
    request<User>(`/v1/workspace/users/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  // Maps onto workspace_user.active — same switch, uniform request shape.
  setUserEnabled: (id: string, enabled: boolean) =>
    request<User>(`/v1/workspace/users/${id}/enabled`, { method: 'POST', body: JSON.stringify({ enabled }) }),
  regenerateUserToken: (id: string) =>
    request<{ id: string; token: string }>(`/v1/workspace/users/${id}/token`, { method: 'POST' }),
  updateUserChannels: (id: string, data: { channels: UserChannel[]; preferred_channel: string }) =>
    request<User>(`/v1/workspace/users/${id}/channels`, { method: 'PUT', body: JSON.stringify(data) }),
  // Kernel transport registry: the channel types users may configure
  channelTypes: () => request<{ types: ChannelTypeSpec[] }>('/v1/workspace/channel-types'),
  // Admin transport credentials (masked view + upsert)
  getChannelSettings: () => request<ChannelSettings>('/v1/workspace/channel-settings'),
  updateChannelSettings: (data: ChannelSettingsUpdate) =>
    request<ChannelSettings>('/v1/workspace/channel-settings', { method: 'PUT', body: JSON.stringify(data) }),
  deleteUser: (id: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/users/${id}`, { method: 'DELETE' }),

  // Human-in-the-loop requests (docs/org-structure.md §28, §37)
  listHumanRequests: (params?: { project?: string; status?: string; user?: string; onlyOpen?: boolean; workflowOnly?: boolean }) => {
    const query = new URLSearchParams()
    if (params?.project) query.set('project', params.project)
    if (params?.status) query.set('status', params.status)
    if (params?.user) query.set('user', params.user)
    if (params?.onlyOpen) query.set('open', '1')
    // workflow=1 — the ask-counter grain: channel notices (artifact review
    // rounds) share the table and must not count as «the run asks you».
    if (params?.workflowOnly) query.set('workflow', '1')
    const suffix = query.size > 0 ? `?${query.toString()}` : ''
    return request<{ requests: HumanRequest[] }>(`/v1/workspace/human-requests${suffix}`)
  },

  // Intake inbox (docs/inbound-messages.md §11): channel-initiated messages
  // and where the intake pipeline routed them.
  listMatrixInbox: (limit: number) => request<MatrixInboxConversation[]>(`/v1/matrix/inbox?limit=${limit}`),
  // Unified inbox: intake rows + conversations (matrix threads, web chat).
  listInbox: (params?: { channel?: string; status?: string; limit?: number }) => {
    const query = new URLSearchParams()
    if (params?.channel) query.set('channel', params.channel)
    if (params?.status) query.set('status', params.status)
    if (params?.limit) query.set('limit', String(params.limit))
    const suffix = query.size > 0 ? `?${query.toString()}` : ''
    return request<{ rows: UnifiedInboxRow[]; counts?: Record<string, number> }>(`/v1/workspace/inbox${suffix}`)
  },
  retryMatrixDelivery: (conversation: string, delivery: string) => request<{ status: string }>(
    `/v1/matrix/inbox/${encodeURIComponent(conversation)}/deliveries/${encodeURIComponent(delivery)}/retry`, { method: 'POST' },
  ),
  listInboundMessages: (params?: { status?: string; channel?: string; limit?: number }) => {
    const query = new URLSearchParams()
    if (params?.status) query.set('status', params.status)
    if (params?.channel) query.set('channel', params.channel)
    if (params?.limit) query.set('limit', String(params.limit))
    const suffix = query.size > 0 ? `?${query.toString()}` : ''
    return request<{ messages: InboundMessage[]; counts?: Record<string, number> }>(`/v1/workspace/inbound-messages${suffix}`)
  },

  // Org structure (docs/org-structure.md §38-39)
  listOrgUnits: () => request<{ units: OrgUnit[] }>('/v1/org/units'),
  createOrgUnit: (data: { kind: string; name: string; parent_id?: string }) =>
    request<OrgUnit>('/v1/org/units', { method: 'POST', body: JSON.stringify(data) }),
  updateOrgUnit: (id: string, data: { name: string; kind?: string; parent_id?: string; head_user_id?: string }) =>
    request<OrgUnit>(`/v1/org/units/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  deleteOrgUnit: (id: string) =>
    request<{ deleted: boolean }>(`/v1/org/units/${id}`, { method: 'DELETE' }),
  unitResources: (id: string) => request<UnitResources>(`/v1/org/units/${id}/resources`),
  effectivePolicy: (id: string) =>
    request<{ policy: Policy; sources: Policy[] }>(`/v1/org/units/${id}/effective-policy`),

  // Unit role grants (org-structure.md §13): mutations are admin-gated server-side.
  listUnitRoles: (unitId: string) =>
    request<{ roles: OrgUnitRoleGrant[] }>(`/v1/org/units/${unitId}/roles`),
  setUnitRole: (unitId: string, userId: string, role: string) =>
    request<{ user_id: string; org_unit_id: string; role: string }>(`/v1/org/units/${unitId}/roles/${userId}`, { method: 'PUT', body: JSON.stringify({ role }) }),
  removeUnitRole: (unitId: string, userId: string) =>
    request<{ removed: boolean }>(`/v1/org/units/${unitId}/roles/${userId}`, { method: 'DELETE' }),

  // Policies (org-structure.md §24)
  listPolicies: () => request<{ policies: Policy[] }>('/v1/workspace/policies'),
  createPolicy: (data: Partial<Policy> & { name: string }) =>
    request<Policy>('/v1/workspace/policies', { method: 'POST', body: JSON.stringify(data) }),
  updatePolicy: (id: string, data: Partial<Policy>) =>
    request<Policy>(`/v1/workspace/policies/${id}`, { method: 'PUT', body: JSON.stringify(data) }),
  deletePolicy: (id: string) =>
    request<{ deleted: boolean }>(`/v1/workspace/policies/${id}`, { method: 'DELETE' }),
  setResourceBinding: (kind: OrgResourceKind, id: string, orgUnitID: string) =>
    request<{ kind: string; resource_id: string; org_unit_id: string }>(`/v1/org/resources/${kind}/${id}/binding`, { method: 'PUT', body: JSON.stringify({ org_unit_id: orgUnitID }) }),
}
// Artifact export (docs/presentation-engine.md): downloads the compiled,
// self-contained markdown copy — presentation fences compile into embedded
// PNG data-URI images on the server, the file opens in any standalone viewer.
export async function exportArtifactMarkdown(artifactID: string, version?: number): Promise<void> {
  const query = version ? `?version=${version}` : ''
  const response = await fetch(`${KERNEL_API}/v1/workspace/artifacts/${encodeURIComponent(artifactID)}/export${query}`, {
    headers: authHeaders(),
  })
  if (!response.ok) {
    const payload = await response.json().catch(() => ({}))
    throw new Error(payload.error ?? `HTTP ${response.status}`)
  }
  const blob = await response.blob()
  const disposition = response.headers.get('Content-Disposition') ?? ''
  const match = disposition.match(/filename\*?=(?:UTF-8'')?"?([^";]+)/i)
  const fallback = `${artifactID}.md`
  const name = match ? decodeURIComponent(match[1]) : fallback
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = name
  document.body.appendChild(anchor)
  anchor.click()
  anchor.remove()
  URL.revokeObjectURL(url)
}
