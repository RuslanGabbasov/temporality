package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/temporality-project/temporality/internal/pgpool"
)

var ErrNotFound = errors.New("not found")

// ErrConflict reports a uniqueness collision (e.g. proposing a skill version
// that already exists).
var ErrConflict = errors.New("already exists")

type Store struct {
	pool *pgxpool.Pool
	// journalProjects caches the journal-only project ids (events exist, no
	// workspace_project row) for journalProjectsTTL. ListAllProjects sits under
	// VisibleProjectIDs in the auth gate and under the project listing polled
	// from every open tab — on the production stand 88k calls/month, and the
	// `SELECT DISTINCT project_id` behind it seq-scans the whole event table
	// (469 ms, 1.4 GB): 83% of all database time for a list that changes only
	// when a project is created. A recursive-CTE skip scan was tried and does
	// NOT work here — one project holds ~1.2 M of the rows, so every "jump to
	// the next id" is a full index walk and the planner correctly picks the
	// seq scan (3.7 s, 5 GB read — 8× worse). Caching is the fix: the scan runs
	// once per TTL, every other call answers from memory. Guarded by
	// journalProjectsMu; zero value is a valid empty cache, so &Store{} in tests
	// keeps working.
	journalProjectsMu    sync.Mutex
	journalProjects      []string
	journalProjectsAt    time.Time
	journalProjectsValid bool
}

// journalProjectsTTL bounds how stale the journal-only project list may be.
// A new project shows up within this window; the UI already polls on a slower
// cadence, so the delay is invisible.
const journalProjectsTTL = 30 * time.Second

func Open(ctx context.Context, databaseURL string) (*Store, error) {
	// Explicit pool bounds (internal/pgpool): the workspace store shares the
	// database with the journal and the kernel side-pools under one role on the
	// production stand, and 27 backends with no per-pool ceiling is how a
	// polling burst turns into connection pressure for everyone.
	pool, err := pgpool.New(ctx, databaseURL, pgpool.Default())
	if err != nil {
		return nil, err
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close() { s.pool.Close() }

func (s *Store) Migrate(ctx context.Context, path string) error {
	data, err := readFile(path)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, string(data))
	return err
}

// ListMigrations returns the up-migration file names in dir, in application
// order (the zero-padded 000NNN prefixes sort lexicographically; os.ReadDir
// already returns sorted names). The directory itself is the ownership
// boundary: migrations/workspace belongs to this store, migrations/runtime is
// the historical chain the journal carries as its embedded schema,
// migrations/outbox and migrations/quota belong to their own stores.
func ListMigrations(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read migrations directory %s: %w", dir, err)
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		names = append(names, entry.Name())
	}
	return names, nil
}

// MigrateAll applies every not-yet-applied migration in dir in file order.
// Each applied file is recorded in workspace_schema_migration and skipped on
// every later boot — a re-run of the whole idempotent set used to grow boot
// time with the data (the data-backfill UPDATEs re-scanned their tables on
// every start). The files stay idempotent as a safety net: the very first
// boot after this feature applies the whole set once to register it, and an
// operator running a file by hand remains safe. Apply + marker ride one
// transaction: a failed SQL leaves no marker, so the next boot retries it.
func (s *Store) MigrateAll(ctx context.Context, dir string, log func(msg string, args ...any)) error {
	files, err := ListMigrations(dir)
	if err != nil {
		return err
	}
	applied, err := s.appliedMigrations(ctx)
	if err != nil {
		return err
	}
	for _, name := range files {
		if applied[name] {
			continue
		}
		if err := s.applyMigrationOnce(ctx, filepath.Join(dir, name), name); err != nil {
			return fmt.Errorf("apply %s: %w", name, err)
		}
		if log != nil {
			log("migration applied", "file", name)
		}
	}
	return nil
}

// appliedMigrations reads the applied-file marker table, creating it on first
// use (installations upgrading from the re-run-everything era register their
// whole current set on that first boot).
func (s *Store) appliedMigrations(ctx context.Context) (map[string]bool, error) {
	if _, err := s.pool.Exec(ctx,
		`CREATE TABLE IF NOT EXISTS workspace_schema_migration (
			 name TEXT PRIMARY KEY,
			 applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		 )`); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT name FROM workspace_schema_migration`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	applied := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		applied[name] = true
	}
	return applied, rows.Err()
}

// applyMigrationOnce runs the file's SQL and records the file name in one
// transaction — the marker only lands when the SQL committed.
func (s *Store) applyMigrationOnce(ctx context.Context, path, name string) error {
	data, err := readFile(path)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, string(data)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO workspace_schema_migration (name) VALUES ($1) ON CONFLICT (name) DO NOTHING`, name); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Projects

func (s *Store) CreateProject(ctx context.Context, p *Project) error {
	now := time.Now().UTC()
	p.CreatedAt = now
	p.UpdatedAt = now
	p.Kind = ProjectKindProject
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_project (id, name, description, default_agent_id, default_model, intake_enabled, kind, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		p.ID, p.Name, p.Description, nullString(p.DefaultAgentID), p.DefaultModel, p.IntakeEnabled, p.Kind, p.CreatedAt, p.UpdatedAt)
	return err
}

func (s *Store) GetProject(ctx context.Context, id string) (Project, error) {
	var p Project
	var agentID *string
	err := s.pool.QueryRow(ctx,
		`SELECT id, name, description, default_agent_id, default_model, kind, archived, intake_enabled, created_at, updated_at FROM workspace_project WHERE id = $1`, id).
		Scan(&p.ID, &p.Name, &p.Description, &agentID, &p.DefaultModel, &p.Kind, &p.Archived, &p.IntakeEnabled, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.DefaultAgentID = derefPtr(agentID)
	if units, err := s.ProjectOrgUnits(ctx, id); err == nil {
		p.OrgUnitIDs = units
	}
	return p, nil
}

// FindProjectByName returns the non-archived project matching name
// case-insensitively (docs/entity-model.md §9 P1 name-check). When both kinds
// share a name the classic project wins: a run target colliding with a
// workspace is the dangerous direction. ErrNotFound when nothing matches.
func (s *Store) FindProjectByName(ctx context.Context, name string) (Project, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, name, kind FROM workspace_project
		 WHERE archived = false AND lower(name) = lower($1)
		 ORDER BY kind ASC, id ASC`, name)
	if err != nil {
		return Project{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var p Project
		if err := rows.Scan(&p.ID, &p.Name, &p.Kind); err != nil {
			return Project{}, err
		}
		return p, nil
	}
	if err := rows.Err(); err != nil {
		return Project{}, err
	}
	return Project{}, ErrNotFound
}

func (s *Store) ListProjects(ctx context.Context) ([]Project, error) {
	// kind = 'project' hides Team OS workspaces (the same table, see 0048/0060):
	// a workspace is an aggregation surface for people, not a run target, and
	// listing it here made a same-named workspace read as a duplicate project
	// (the «two Omni» stand incident of 2026-12-08). The work OS list
	// (ListWorkProjects) keeps reading every row.
	rows, err := s.pool.Query(ctx, `SELECT id, name, description, default_agent_id, default_model, kind, archived, intake_enabled, created_at, updated_at FROM workspace_project WHERE kind = $1 ORDER BY created_at DESC`, ProjectKindProject)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Project
	for rows.Next() {
		var p Project
		var agentID *string
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &agentID, &p.DefaultModel, &p.Kind, &p.Archived, &p.IntakeEnabled, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.DefaultAgentID = derefPtr(agentID)
		result = append(result, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	orgLinks, err := s.allProjectOrgUnits(ctx)
	if err != nil {
		return nil, err
	}
	for i := range result {
		result[i].OrgUnitIDs = orgLinks[result[i].ID]
	}
	return result, nil
}

func (s *Store) UpdateProject(ctx context.Context, p Project) error {
	p.UpdatedAt = time.Now().UTC()
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_project SET name = $2, description = $3, default_agent_id = $4, default_model = $5, intake_enabled = $6, updated_at = $7 WHERE id = $1`,
		p.ID, p.Name, p.Description, nullString(p.DefaultAgentID), p.DefaultModel, p.IntakeEnabled, p.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteProject(ctx context.Context, id string) error {
	// Try deleting from workspace_project first
	tag, err := s.pool.Exec(ctx, `DELETE FROM workspace_project WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	// Project only exists in observation_events (append-only, can't delete).
	// Create an archived workspace_project entry so ListAllProjects hides it.
	now := time.Now().UTC()
	_, _ = s.pool.Exec(ctx,
		`INSERT INTO workspace_project (id, name, description, archived, created_at, updated_at) VALUES ($1, $2, '', true, $3, $3) ON CONFLICT (id) DO UPDATE SET archived = true, updated_at = $3`,
		id, id, now)
	return nil
}

// Agents — top-level entities, project_id is optional.

func (s *Store) CreateAgent(ctx context.Context, a *Agent) error {
	now := time.Now().UTC()
	a.CreatedAt = now
	a.UpdatedAt = now
	skills, _ := json.Marshal(a.Skills)
	mcp, _ := json.Marshal(a.MCPServers)
	tools, _ := json.Marshal(a.Tools)
	secrets, _ := json.Marshal(a.Secrets)
	labels, _ := json.Marshal(a.Labels)
	definition, _ := json.Marshal(a.Definition)
	egress, _ := json.Marshal(a.EgressAllowlist)
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_agent
		 (id, project_id, name, description, model, provider, system_prompt, skills, mcp_servers, tools, secrets,
		  sandbox_profile, temperature, max_tokens, network_access, read_only, max_turns, turn_limit_restarts, vision_keep_images, approval_mode, labels,
		  definition, definition_version, org_unit_id, egress_allowlist, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27)`,
		a.ID, nullString(a.ProjectID), a.Name, a.Description, a.Model, a.Provider,
		a.SystemPrompt, skills, mcp, tools, secrets, a.SandboxProfile,
		a.Temperature, a.MaxTokens, a.NetworkAccess, a.ReadOnly,
		a.MaxTurns, a.TurnLimitRestarts, a.VisionKeepImages, a.ApprovalMode, labels, definition, a.DefinitionVersion, nullString(a.OrgUnitID), egress, a.CreatedAt, a.UpdatedAt)
	return err
}

func (s *Store) GetAgent(ctx context.Context, id string) (Agent, error) {
	var a Agent
	var skills, mcp, tools, secrets, labels, definition, egress []byte
	var projectID, orgUnitID *string
	err := s.pool.QueryRow(ctx,
		`SELECT id, project_id, name, description, model, provider, system_prompt, skills, mcp_servers, tools, secrets,
		        sandbox_profile, temperature, max_tokens, network_access, read_only, max_turns, turn_limit_restarts, vision_keep_images, approval_mode, labels,
		        definition, definition_version, org_unit_id, egress_allowlist, enabled,
		        observation_days, observation_min_runs, created_at, updated_at
		 FROM workspace_agent WHERE id = $1`, id).
		Scan(&a.ID, &projectID, &a.Name, &a.Description, &a.Model, &a.Provider,
			&a.SystemPrompt, &skills, &mcp, &tools, &secrets, &a.SandboxProfile,
			&a.Temperature, &a.MaxTokens, &a.NetworkAccess, &a.ReadOnly,
			&a.MaxTurns, &a.TurnLimitRestarts, &a.VisionKeepImages, &a.ApprovalMode, &labels, &definition, &a.DefinitionVersion, &orgUnitID, &egress, &a.Enabled,
			&a.ObservationDays, &a.ObservationMinRuns, &a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, err
	}
	a.ProjectID = derefPtr(projectID)
	a.OrgUnitID = derefPtr(orgUnitID)
	_ = json.Unmarshal(skills, &a.Skills)
	_ = json.Unmarshal(mcp, &a.MCPServers)
	_ = json.Unmarshal(tools, &a.Tools)
	_ = json.Unmarshal(secrets, &a.Secrets)
	_ = json.Unmarshal(labels, &a.Labels)
	a.Definition = decodeAgentDefinition(definition)
	return a, nil
}

func (s *Store) ListAllAgents(ctx context.Context) ([]Agent, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, project_id, name, description, model, provider, system_prompt, skills, mcp_servers, tools, secrets,
		        sandbox_profile, temperature, max_tokens, network_access, read_only, max_turns, turn_limit_restarts, vision_keep_images, approval_mode, labels,
		        definition, definition_version, org_unit_id, egress_allowlist, enabled,
		        observation_days, observation_min_runs, created_at, updated_at
		 FROM workspace_agent ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAgents(rows)
}

// ListAgentsVisible returns agents visible to a viewer whose org chain is
// units: org-neutral agents plus those bound inside the chain. nil units
// disables filtering (admin and service tokens).
func (s *Store) ListAgentsVisible(ctx context.Context, units []string) ([]Agent, error) {
	if units == nil {
		return s.ListAllAgents(ctx)
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, project_id, name, description, model, provider, system_prompt, skills, mcp_servers, tools, secrets,
		        sandbox_profile, temperature, max_tokens, network_access, read_only, max_turns, turn_limit_restarts, vision_keep_images, approval_mode, labels,
		        definition, definition_version, org_unit_id, egress_allowlist, enabled,
		        observation_days, observation_min_runs, created_at, updated_at
		 FROM workspace_agent WHERE org_unit_id IS NULL OR org_unit_id = ANY($1) ORDER BY created_at`, units)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAgents(rows)
}

func (s *Store) ListAgentsByProject(ctx context.Context, projectID string) ([]Agent, error) {
	// Agents are cross-functional (docs/evaluable-agent.md §16): globals are
	// usable in every project, project-bound ones only in their project.
	rows, err := s.pool.Query(ctx,
		`SELECT id, project_id, name, description, model, provider, system_prompt, skills, mcp_servers, tools, secrets,
		        sandbox_profile, temperature, max_tokens, network_access, read_only, max_turns, turn_limit_restarts, vision_keep_images, approval_mode, labels,
		        definition, definition_version, org_unit_id, egress_allowlist, enabled,
		        observation_days, observation_min_runs, created_at, updated_at
		 FROM workspace_agent WHERE project_id = $1 OR project_id IS NULL ORDER BY created_at`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAgents(rows)
}

// FindAgentsByName resolves agents whose display name matches case-
// insensitively, within the project scope (globals + the project's own agents).
// It backs the run-config name fallback: delegation targets arrive as model-
// supplied refs that are often display names, not exact ids. Ordered by id so
// ambiguity errors are deterministic.
func (s *Store) FindAgentsByName(ctx context.Context, name, projectID string) ([]Agent, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, project_id, name, description, model, provider, system_prompt, skills, mcp_servers, tools, secrets,
		        sandbox_profile, temperature, max_tokens, network_access, read_only, max_turns, turn_limit_restarts, vision_keep_images, approval_mode, labels,
		        definition, definition_version, org_unit_id, egress_allowlist, enabled,
		        observation_days, observation_min_runs, created_at, updated_at
		 FROM workspace_agent WHERE (project_id IS NULL OR project_id = $1) AND lower(name) = lower($2) ORDER BY id`,
		projectID, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAgents(rows)
}

func scanAgents(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}) ([]Agent, error) {
	var result []Agent
	for rows.Next() {
		var a Agent
		var skills, mcp, tools, secrets, labels, definition, egress []byte
		var projectID, orgUnitID *string
		if err := rows.Scan(&a.ID, &projectID, &a.Name, &a.Description, &a.Model, &a.Provider,
			&a.SystemPrompt, &skills, &mcp, &tools, &secrets, &a.SandboxProfile,
			&a.Temperature, &a.MaxTokens, &a.NetworkAccess, &a.ReadOnly,
			&a.MaxTurns, &a.TurnLimitRestarts, &a.VisionKeepImages, &a.ApprovalMode, &labels, &definition, &a.DefinitionVersion, &orgUnitID, &egress, &a.Enabled,
			&a.ObservationDays, &a.ObservationMinRuns, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		a.ProjectID = derefPtr(projectID)
		a.OrgUnitID = derefPtr(orgUnitID)
		_ = json.Unmarshal(skills, &a.Skills)
		_ = json.Unmarshal(mcp, &a.MCPServers)
		_ = json.Unmarshal(tools, &a.Tools)
		_ = json.Unmarshal(secrets, &a.Secrets)
		_ = json.Unmarshal(labels, &a.Labels)
		_ = json.Unmarshal(egress, &a.EgressAllowlist)
		a.Definition = decodeAgentDefinition(definition)
		result = append(result, a)
	}
	return result, rows.Err()
}

// decodeAgentDefinition keeps Definition nil for empty/absent JSON so legacy
// agents (prompt-only, pre-definition) stay distinguishable.
func decodeAgentDefinition(raw []byte) *AgentDefinition {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "{}" {
		return nil
	}
	var def AgentDefinition
	if err := json.Unmarshal(raw, &def); err != nil {
		return nil
	}
	return &def
}

func (s *Store) UpdateAgent(ctx context.Context, a Agent) error {
	return updateAgentRow(ctx, s.pool, a)
}

// agentExecer is the statement executor the agent row update runs against:
// the pool directly, or the transaction of the atomic proposal apply
// (specs/quality-loop.md §10.1a). *pgxpool.Pool and pgx.Tx both satisfy it.
type agentExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// updateAgentRow is the single agent UPDATE statement, shared by the plain
// UpdateAgent path and the transactional proposal apply so the two can never
// drift apart.
func updateAgentRow(ctx context.Context, ex agentExecer, a Agent) error {
	a.UpdatedAt = time.Now().UTC()
	skills, _ := json.Marshal(a.Skills)
	mcp, _ := json.Marshal(a.MCPServers)
	tools, _ := json.Marshal(a.Tools)
	secrets, _ := json.Marshal(a.Secrets)
	labels, _ := json.Marshal(a.Labels)
	definition, _ := json.Marshal(a.Definition)
	egress, _ := json.Marshal(a.EgressAllowlist)
	tag, err := ex.Exec(ctx,
		`UPDATE workspace_agent
		 SET project_id=$2, name=$3, description=$4, model=$5, provider=$6, system_prompt=$7,
		     skills=$8, mcp_servers=$9, tools=$10, secrets=$11, sandbox_profile=$12, temperature=$13, max_tokens=$14,
		     network_access=$15, read_only=$16, max_turns=$17, turn_limit_restarts=$18, vision_keep_images=$19, approval_mode=$20, labels=$21,
		     definition=$22, definition_version=$23, org_unit_id=$24, egress_allowlist=$25, updated_at=$26
		 WHERE id=$1`,
		a.ID, nullString(a.ProjectID), a.Name, a.Description, a.Model, a.Provider,
		a.SystemPrompt, skills, mcp, tools, secrets, a.SandboxProfile,
		a.Temperature, a.MaxTokens, a.NetworkAccess, a.ReadOnly,
		a.MaxTurns, a.TurnLimitRestarts, a.VisionKeepImages, a.ApprovalMode, labels, definition, a.DefinitionVersion, nullString(a.OrgUnitID), egress, a.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetAgentEnabled flips the uniform on/off switch without touching the rest
// of the configuration: the config PUT never carries enabled, so a normal
// save cannot disable an agent by omission.
func (s *Store) SetAgentEnabled(ctx context.Context, id string, enabled bool) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_agent SET enabled=$2, updated_at=now() WHERE id=$1`, id, enabled)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// InsertAgentVersion writes an immutable definition snapshot. The compiled
// prompt is recorded for reproducibility even though runs recompile it fresh
// (docs/plan-evaluable-agent.md, decision 2).
func (s *Store) InsertAgentVersion(ctx context.Context, v AgentVersion) error {
	return insertAgentVersionRow(ctx, s.pool, v)
}

// insertAgentVersionRow writes the snapshot against the given executor —
// the pool for standalone writes, the apply transaction for proposals
// (specs/quality-loop.md §10.1a: agent mutation and snapshot land together).
// An empty kind is a manual edit; absent lineage columns are stored NULL.
func insertAgentVersionRow(ctx context.Context, ex agentExecer, v AgentVersion) error {
	definition, _ := json.Marshal(v.Definition)
	kind := v.Kind
	if kind == "" {
		kind = "edit"
	}
	_, err := ex.Exec(ctx,
		`INSERT INTO workspace_agent_version
		 (agent_id, version, definition, description, compiled_prompt, prompt_source, generator_model, author, created_at,
		  kind, baseline_version, rollback_of, change_summary)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		 ON CONFLICT (agent_id, version) DO NOTHING`,
		v.AgentID, v.Version, definition, v.Description, v.CompiledPrompt, v.PromptSource, v.GeneratorModel, v.Author, v.CreatedAt,
		kind, nullInt(v.BaselineVersion), nullInt(v.RollbackOf), v.ChangeSummary)
	return err
}

func (s *Store) ListAgentVersions(ctx context.Context, agentID string) ([]AgentVersion, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+agentVersionColumns+` FROM workspace_agent_version WHERE agent_id = $1 ORDER BY version DESC`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []AgentVersion
	for rows.Next() {
		v, err := scanAgentVersion(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

func (s *Store) DeleteAgent(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM workspace_agent WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Tasks

func (s *Store) CreateTask(ctx context.Context, t *Task) error {
	now := time.Now().UTC()
	t.CreatedAt = now
	t.UpdatedAt = now
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_task (id, project_id, agent_id, title, prompt, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		t.ID, t.ProjectID, nullString(t.AgentID), t.Title, t.Prompt, t.CreatedAt, t.UpdatedAt)
	return err
}

func (s *Store) GetTask(ctx context.Context, id string) (Task, error) {
	var t Task
	var agentID *string
	err := s.pool.QueryRow(ctx,
		`SELECT id, project_id, agent_id, title, prompt, created_at, updated_at FROM workspace_task WHERE id = $1`, id).
		Scan(&t.ID, &t.ProjectID, &agentID, &t.Title, &t.Prompt, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, err
	}
	t.AgentID = derefPtr(agentID)
	return t, nil
}

func (s *Store) ListTasks(ctx context.Context, projectID string) ([]Task, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, project_id, agent_id, title, prompt, created_at, updated_at FROM workspace_task WHERE project_id = $1 ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Task
	for rows.Next() {
		var t Task
		var agentID *string
		if err := rows.Scan(&t.ID, &t.ProjectID, &agentID, &t.Title, &t.Prompt, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		t.AgentID = derefPtr(agentID)
		result = append(result, t)
	}
	return result, rows.Err()
}

// ListTasksBrief lists task identity without the prompt bodies: chat
// transcripts live in workspace_task.prompt (up to 1MB each), and pickers —
// the @-mention menu, the kernel's mention resolver — need id/title only.
// The lean SELECT keeps the big TOASTed rows out of the database roundtrip
// entirely, not just out of the JSON payload.
func (s *Store) ListTasksBrief(ctx context.Context, projectID string) ([]Task, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, project_id, agent_id, title, created_at, updated_at FROM workspace_task WHERE project_id = $1 ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Task
	for rows.Next() {
		var t Task
		var agentID *string
		if err := rows.Scan(&t.ID, &t.ProjectID, &agentID, &t.Title, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		t.AgentID = derefPtr(agentID)
		result = append(result, t)
	}
	return result, rows.Err()
}

func (s *Store) UpdateTaskPrompt(ctx context.Context, id, prompt, title string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_task SET prompt = $2, title = COALESCE(NULLIF($3, ''), title), updated_at = $4 WHERE id = $1`,
		id, prompt, title, time.Now().UTC())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteTask(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM workspace_task WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Runs

func (s *Store) CreateRun(ctx context.Context, r *Run) error {
	now := time.Now().UTC()
	r.CreatedAt = now
	r.UpdatedAt = now
	execContext, _ := json.Marshal(execContextOrEmpty(r.ExecContext))
	// Task-less runs (intake, docs/inbound-messages.md) carry no task id: it
	// must travel as SQL NULL — the FK constrains only non-NULL values, so an
	// empty string would violate it.
	var taskID any
	if r.TaskID != "" {
		taskID = r.TaskID
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_run (id, task_id, project_id, agent_id, agent_version, exec_context, run_id, status, model, answer, turns, error, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		r.ID, taskID, r.ProjectID, nullString(r.AgentID), r.AgentVersion, execContext, r.RunID, r.Status, r.Model, r.Answer, r.Turns, r.Error, r.CreatedAt, r.UpdatedAt)
	return err
}

// execContextOrEmpty keeps nil maps out of the JSON column ({} not null).
func execContextOrEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// decodeExecContext unmarshals the exec_context column; corrupt rows decode
// to nil rather than failing the whole list.
func decodeExecContext(raw []byte) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

// LatestInterruptedRun returns the most recent failed or cancelled run of a
// task, if any — the continuation context for a «давай продолжим» follow-up.
func (s *Store) LatestInterruptedRun(ctx context.Context, taskID string) (string, string, error) {
	var id, status string
	err := s.pool.QueryRow(ctx,
		`SELECT id, status FROM workspace_run WHERE task_id = $1 AND status IN ('failed','cancelled') ORDER BY created_at DESC LIMIT 1`, taskID).
		Scan(&id, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return id, status, nil
}

func (s *Store) GetRun(ctx context.Context, id string) (Run, error) {
	var r Run
	var agentID *string
	var execContext []byte
	err := s.pool.QueryRow(ctx,
		`SELECT id, COALESCE(task_id, '') AS task_id, project_id, agent_id, agent_version, exec_context, run_id, status, model, answer, turns, error, created_at, updated_at
		 FROM workspace_run WHERE id = $1`, id).
		Scan(&r.ID, &r.TaskID, &r.ProjectID, &agentID, &r.AgentVersion, &execContext, &r.RunID, &r.Status, &r.Model, &r.Answer, &r.Turns, &r.Error, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	r.AgentID = derefPtr(agentID)
	r.ExecContext = decodeExecContext(execContext)
	return r, nil
}

func (s *Store) UpdateRunStatus(ctx context.Context, id, status, answer string, turns int, runErr string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_run SET status = $2, answer = $3, turns = $4, error = $5, updated_at = $6 WHERE id = $1`,
		id, status, answer, turns, runErr, time.Now().UTC())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SettleRunStatus moves a still-live row to a terminal status WITHOUT
// touching its answer — the journal-verdict heal of the orphan sweep: the run
// ended (a terminal event exists in the journal) but the row never heard
// about it and no view-heal can fire (the workflow is gone from Temporal, so
// resolveRunState has nothing to resolve). The guard keeps a terminal status
// intact. ErrNotFound means no row (journal-only delegated children) or
// nothing to settle.
func (s *Store) SettleRunStatus(ctx context.Context, id, status string) error {
	if status == "" {
		return nil
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_run SET status = $2, updated_at = $3
			 WHERE id = $1 AND status IN ('started', 'running')`,
		id, status, time.Now().UTC())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SettleRunCancelled moves a still-active run to "cancelled" — the heal path
// of POST /v1/agent/runs/{runID}/nudge when the workflow is gone from the
// orchestrator. The guard keeps a terminal status intact: a completed or
// failed run must never be rolled back to cancelled by a late heal, and a
// repeated heal settles nothing twice. ErrNotFound means no workspace row
// (delegated child runs) or nothing to settle — a no-op for the caller.
func (s *Store) SettleRunCancelled(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_run SET status = 'cancelled', answer = '', turns = 0, error = '', updated_at = $2
		 WHERE id = $1 AND status NOT IN ('completed', 'failed', 'cancelled')`,
		id, time.Now().UTC())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ListRuns(ctx context.Context, taskID string) ([]Run, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, COALESCE(task_id, '') AS task_id, project_id, agent_id, agent_version, exec_context, run_id, status, model, answer, turns, error, created_at, updated_at
		 FROM workspace_run WHERE task_id = $1 ORDER BY created_at DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Run
	for rows.Next() {
		var r Run
		var agentID *string
		var execContext []byte
		if err := rows.Scan(&r.ID, &r.TaskID, &r.ProjectID, &agentID, &r.AgentVersion, &execContext, &r.RunID, &r.Status, &r.Model, &r.Answer, &r.Turns, &r.Error, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.AgentID = derefPtr(agentID)
		r.ExecContext = decodeExecContext(execContext)
		result = append(result, r)
	}
	return result, rows.Err()
}

// ListRunsByActor returns the most recent runs the given user started —
// across every project. The actor is matched in exec_context ('actor' and
// 'authorized_by.user_id'), which is stamped at start time by every entry
// point (API, trigger, intake). Powers the intake agent's run_status: a
// status question must see UI-started work too, not only channel-routed runs.
func (s *Store) ListRunsByActor(ctx context.Context, actorID string, limit int) ([]Run, error) {
	// 200: the per-user metrics rollup walks a whole history in one call; the
	// run_status caller passes ≤ 50 and is unaffected by the higher ceiling.
	if limit <= 0 || limit > 200 {
		limit = 10
	}
	return s.listRunsByActor(ctx, actorID, time.Time{}, limit)
}

// ListRunsByActorSince is the windowed variant for the dashboard's per-user
// stats dossier: the actor's runs created at or after `since` (zero time =
// full history), newest first, capped at `limit` (clamped to 1..2000,
// default 500). The attribution predicate is identical to ListRunsByActor.
func (s *Store) ListRunsByActorSince(ctx context.Context, actorID string, since time.Time, limit int) ([]Run, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	return s.listRunsByActor(ctx, actorID, since, limit)
}

func (s *Store) listRunsByActor(ctx context.Context, actorID string, since time.Time, limit int) ([]Run, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, COALESCE(task_id, '') AS task_id, project_id, agent_id, agent_version, exec_context, run_id, status, model, answer, turns, error, created_at, updated_at
		 FROM workspace_run
		 WHERE (exec_context->>'actor' = $1 OR exec_context->'authorized_by'->>'user_id' = $1)
		   AND created_at >= $2
		 ORDER BY created_at DESC LIMIT $3`, actorID, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Run
	for rows.Next() {
		var r Run
		var agentID *string
		var execContext []byte
		if err := rows.Scan(&r.ID, &r.TaskID, &r.ProjectID, &agentID, &r.AgentVersion, &execContext, &r.RunID, &r.Status, &r.Model, &r.Answer, &r.Turns, &r.Error, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.AgentID = derefPtr(agentID)
		r.ExecContext = decodeExecContext(execContext)
		result = append(result, r)
	}
	return result, rows.Err()
}

// ListRunsByProject returns all completed runs for a project.
func (s *Store) ListRunsByProject(ctx context.Context, projectID string) ([]Run, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, COALESCE(task_id, '') AS task_id, project_id, agent_id, agent_version, exec_context, run_id, status, model, answer, turns, error, created_at, updated_at
		 FROM workspace_run WHERE project_id = $1 AND status = 'completed' ORDER BY created_at`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Run
	for rows.Next() {
		var r Run
		var agentID *string
		var execContext []byte
		if err := rows.Scan(&r.ID, &r.TaskID, &r.ProjectID, &agentID, &r.AgentVersion, &execContext, &r.RunID, &r.Status, &r.Model, &r.Answer, &r.Turns, &r.Error, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.AgentID = derefPtr(agentID)
		r.ExecContext = decodeExecContext(execContext)
		result = append(result, r)
	}
	return result, rows.Err()
}

// ListRunsByAgent returns recent runs launched with a specific agent across
// projects, newest first — the data behind the agent Evolution view.
func (s *Store) ListRunsByAgent(ctx context.Context, agentID string, limit int) ([]Run, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, COALESCE(task_id, '') AS task_id, project_id, agent_id, agent_version, exec_context, run_id, status, model, answer, turns, error, created_at, updated_at
		 FROM workspace_run WHERE agent_id = $1 ORDER BY created_at DESC LIMIT $2`, agentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Run
	for rows.Next() {
		var r Run
		var id *string
		var execContext []byte
		if err := rows.Scan(&r.ID, &r.TaskID, &r.ProjectID, &id, &r.AgentVersion, &execContext, &r.RunID, &r.Status, &r.Model, &r.Answer, &r.Turns, &r.Error, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.AgentID = derefPtr(id)
		r.ExecContext = decodeExecContext(execContext)
		result = append(result, r)
	}
	return result, rows.Err()
}

// StreamEvent is a lightweight event representation for SSE streaming.
type StreamEvent struct {
	Type       string          `json:"type"`
	OccurredAt string          `json:"occurred_at"`
	EventID    string          `json:"event_id"`
	Data       json.RawMessage `json:"data"`
}

// StreamCursor is the full pagination tuple (occurred_at, event_id) marking
// the last journal event a stream consumer has already seen. Row-wise
// comparison on both columns keeps pagination deterministic when events share
// a timestamp — and lets Postgres seek the index instead of re-resolving the
// timestamp by event_id (a seq-scan of observation_events per poll). The zero
// cursor starts from the beginning of the run's journal; an event_id-only
// cursor (legacy callers) still works through the historical subquery path —
// correct, just slower.
type StreamCursor struct {
	OccurredAt time.Time
	EventID    string
}

// ParseStreamCursor decodes a client-supplied cursor. The tuple format is
// "<occurred_at>|<event_id>" (RFC3339Nano, as StreamRunEvents hands out);
// anything else — notably a bare event id, the historical wire format — is
// treated as the legacy event_id-only cursor.
func ParseStreamCursor(raw string) StreamCursor {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return StreamCursor{}
	}
	if at, id, ok := strings.Cut(raw, "|"); ok {
		if parsed, err := time.Parse(time.RFC3339Nano, at); err == nil {
			return StreamCursor{OccurredAt: parsed, EventID: id}
		}
	}
	return StreamCursor{EventID: raw}
}

// RunProjectID resolves a run's project from its journal events. Delegated
// child runs never get a workspace_run row (only API/trigger/intake starts
// do), so journal-derived project is the universal fallback; ErrNotFound
// means the journal has no events for the run either.
func (s *Store) RunProjectID(ctx context.Context, runID string) (string, error) {
	var project string
	err := s.pool.QueryRow(ctx,
		`SELECT project_id FROM observation_events WHERE run_id = $1 LIMIT 1`, runID).Scan(&project)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return project, err
}

// RunSourceID resolves a run's authoritative source id from its run.started
// journal row — the very source the run's Temporal workflow identity is
// digested from (agent.WorkflowID). Clients may send a source_id hint, but it
// often misses a child run's run.started in the window they loaded, so the
// journal is the only trusted answer. ErrNotFound means the journal knows no
// such run in the project.
func (s *Store) RunSourceID(ctx context.Context, project, runID string) (string, error) {
	var source string
	err := s.pool.QueryRow(ctx,
		`SELECT source_id FROM observation_events
		 WHERE type = 'run.started' AND run_id = $1 AND project_id = $2
		 ORDER BY occurred_at DESC LIMIT 1`, runID, project).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return source, nil
}

// ListStartedRuns returns runs whose status is still "started", oldest first,
// capped — the orphaned-run sweep's candidate set (cmd/agent-kernel/
// orphansweep.go). Children never appear here: delegated runs carry no
// workspace_run row (docs/agent-delegation.md).
func (s *Store) ListStartedRuns(ctx context.Context, limit int) ([]Run, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, COALESCE(task_id, '') AS task_id, project_id, agent_id, agent_version, exec_context, run_id, status, model, answer, turns, error, created_at, updated_at
		 FROM workspace_run WHERE status = 'started' ORDER BY created_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Run
	for rows.Next() {
		var r Run
		var agentID *string
		var execContext []byte
		if err := rows.Scan(&r.ID, &r.TaskID, &r.ProjectID, &agentID, &r.AgentVersion, &execContext, &r.RunID, &r.Status, &r.Model, &r.Answer, &r.Turns, &r.Error, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.AgentID = derefPtr(agentID)
		r.ExecContext = decodeExecContext(execContext)
		result = append(result, r)
	}
	return result, rows.Err()
}

// StreamRunEvents fetches observation events for a run, optionally starting
// after a cursor (the last event already delivered). Returns events ordered
// by occurred_at plus the cursor to continue from — zero when the run has no
// (further) events.
func (s *Store) StreamRunEvents(ctx context.Context, projectID, runID string, after StreamCursor, limit int) ([]StreamEvent, StreamCursor, error) {
	if limit <= 0 {
		limit = 50
	}
	pageSQL, args := streamRunEventsQuery(projectID, runID, after, limit)
	rows, err := s.pool.Query(ctx, pageSQL, args...)
	if err != nil {
		return nil, StreamCursor{}, err
	}
	defer rows.Close()
	var events []StreamEvent
	var cursor StreamCursor
	for rows.Next() {
		var ev StreamEvent
		var at time.Time
		if err := rows.Scan(&ev.EventID, &ev.Type, &at, &ev.Data); err != nil {
			return nil, StreamCursor{}, err
		}
		if ev.Data == nil {
			ev.Data = json.RawMessage("{}")
		}
		cursor = StreamCursor{OccurredAt: at, EventID: ev.EventID}
		ev.OccurredAt = at.UTC().Format(time.RFC3339Nano)
		events = append(events, ev)
	}
	return events, cursor, rows.Err()
}

// streamRunEventsQuery builds the page query for a run's journal. Three
// cursor shapes:
//   - zero cursor: the whole journal from the start;
//   - event_id only (legacy): the historical subquery resolving the cursor
//     row's occurred_at first — correct, but the subquery probes
//     observation_events by event_id alone on every poll;
//   - timestamp present (full tuple, or a partial one with an empty id —
//     event ids are never empty, so (ts, ”) positions after the whole
//     timestamp): row-wise (occurred_at, event_id) comparison — an index
//     seek, no probe.
func streamRunEventsQuery(projectID, runID string, after StreamCursor, limit int) (string, []any) {
	switch {
	case after.EventID == "" && after.OccurredAt.IsZero():
		return `SELECT event_id, type, occurred_at, data FROM observation_events
			 WHERE project_id = $1 AND run_id = $2
			 ORDER BY occurred_at, event_id LIMIT $3`, []any{projectID, runID, limit}
	case after.OccurredAt.IsZero():
		return `SELECT event_id, type, occurred_at, data FROM observation_events
			 WHERE project_id = $1 AND run_id = $2
			 AND (occurred_at, event_id) > ((SELECT occurred_at FROM observation_events WHERE event_id = $3 LIMIT 1), $3)
			 ORDER BY occurred_at, event_id LIMIT $4`, []any{projectID, runID, after.EventID, limit}
	default:
		return `SELECT event_id, type, occurred_at, data FROM observation_events
		 WHERE project_id = $1 AND run_id = $2
		 AND (occurred_at, event_id) > ($3, $4)
		 ORDER BY occurred_at, event_id LIMIT $5`, []any{projectID, runID, after.OccurredAt, after.EventID, limit}
	}
}

// StreamRunEventsTail returns the most recent limit events of a run in
// chronological order plus the cursor a live loop continues from. Reconnecting
// clients use it to restore the current state (the latest answer fragment,
// recent activity and — for a run that finished while the client was away —
// its terminal event) without replaying the entire journal: a long run's full
// replay storms the chat with hundreds of stale updates before it catches up.
func (s *Store) StreamRunEventsTail(ctx context.Context, projectID, runID string, limit int) ([]StreamEvent, StreamCursor, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx,
		`SELECT event_id, type, occurred_at, data FROM observation_events
		 WHERE project_id = $1 AND run_id = $2
		 ORDER BY occurred_at DESC, event_id DESC LIMIT $3`, projectID, runID, limit)
	if err != nil {
		return nil, StreamCursor{}, err
	}
	defer rows.Close()
	var events []StreamEvent
	var cursor StreamCursor
	for rows.Next() {
		var ev StreamEvent
		var at time.Time
		if err := rows.Scan(&ev.EventID, &ev.Type, &at, &ev.Data); err != nil {
			return nil, StreamCursor{}, err
		}
		if ev.Data == nil {
			ev.Data = json.RawMessage("{}")
		}
		cursor = StreamCursor{OccurredAt: at, EventID: ev.EventID}
		ev.OccurredAt = at.UTC().Format(time.RFC3339Nano)
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, StreamCursor{}, err
	}
	if len(events) == 0 {
		return nil, StreamCursor{}, nil
	}
	for i, j := 0, len(events)-1; i < j; i, j = i+1, j-1 {
		events[i], events[j] = events[j], events[i]
	}
	// Rows scanned DESC: the last scanned row is the tail's chronological end,
	// the position a live loop resumes from.
	return events, cursor, nil
}

// RunTerminalStatuses maps run ids to their latest terminal journal event
// (run.completed / run.failed / run.cancelled → completed / failed /
// cancelled). Ids without a terminal event are absent — the caller renders
// them as running, exactly like the old client-side status scan did.
func (s *Store) RunTerminalStatuses(ctx context.Context, runIDs []string) (map[string]string, error) {
	statuses := make(map[string]string, len(runIDs))
	if len(runIDs) == 0 {
		return statuses, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT ON (run_id) run_id, type FROM observation_events
		 WHERE type IN ('run.completed', 'run.failed', 'run.cancelled') AND run_id = ANY($1)
		 ORDER BY run_id, occurred_at DESC`, runIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var runID, eventType string
		if err := rows.Scan(&runID, &eventType); err != nil {
			return nil, err
		}
		statuses[runID] = strings.TrimPrefix(eventType, "run.")
	}
	return statuses, rows.Err()
}

// RunRef is a journal-known run identity (id + project) for runs that may
// carry no workspace_run row (continuations and delegated children).
type RunRef struct {
	RunID     string
	ProjectID string
	// The task the run's started event carries (empty for taskless runs) —
	// derived terminal events must re-carry it, or the saga fold cannot
	// attribute the verdict and the run stays «в работе» on the Sagas tab.
	TaskID string
}

// RunsMissingTerminal lists journal-known runs (run.started or run.restarted
// seen) that never journaled a terminal event, newest activity first and
// capped — the lifecycle sweep's journal-side candidate set (cmd/agent-
// kernel/orphansweep.go). A turn-limit continuation returns its outcome
// through its child run, so until the workflow journals chain outcomes the
// head projects as «running» forever no matter what the workflow result says.
func (s *Store) RunsMissingTerminal(ctx context.Context, limit int) ([]RunRef, error) {
	if limit <= 0 {
		limit = 500
	}
	// Oldest first, symmetric with ListStartedRuns: the sweep's describe
	// budget should chew through the accumulated backlog of dead runs before
	// it re-probes the (few, Running-skipped) in-flight ones. The newest-first
	// order optimized phantom detection for fresh runs, but a backlog older
	// than the window then never surfaced at all — the October zombies sat
	// below the newest-500 line forever.
	rows, err := s.pool.Query(ctx,
		`SELECT r.run_id, r.project_id, COALESCE(MAX(r.task_id), '') AS task_id FROM observation_events r
		 WHERE r.type IN ('run.started', 'run.restarted')
		   AND NOT EXISTS (
		       SELECT 1 FROM observation_events t
		       WHERE t.run_id = r.run_id
		         AND t.type IN ('run.completed', 'run.failed', 'run.cancelled'))
		 GROUP BY r.run_id, r.project_id
		 ORDER BY MAX(r.occurred_at) ASC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []RunRef
	for rows.Next() {
		var ref RunRef
		if err := rows.Scan(&ref.RunID, &ref.ProjectID, &ref.TaskID); err != nil {
			return nil, err
		}
		result = append(result, ref)
	}
	return result, rows.Err()
}

// Triggers

func (s *Store) CreateTrigger(ctx context.Context, t *Trigger) error {
	now := time.Now().UTC()
	t.CreatedAt = now
	t.UpdatedAt = now
	if len(t.Config) == 0 {
		t.Config = json.RawMessage(`{}`)
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_trigger (id, project_id, agent_id, name, type, enabled, config, org_unit_id, execution_identity_id, created_by, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		t.ID, t.ProjectID, nullString(t.AgentID), t.Name, t.Type, t.Enabled, t.Config,
		nullString(t.OrgUnitID), nullString(t.ExecutionIdentityID), t.CreatedBy, t.CreatedAt, t.UpdatedAt)
	return err
}

func (s *Store) GetTrigger(ctx context.Context, id string) (Trigger, error) {
	var t Trigger
	var agentID, orgUnitID, identityID *string
	err := s.pool.QueryRow(ctx,
		`SELECT id, project_id, agent_id, name, type, enabled, config, org_unit_id, execution_identity_id, COALESCE(created_by, ''), created_at, updated_at
		 FROM workspace_trigger WHERE id = $1`, id).
		Scan(&t.ID, &t.ProjectID, &agentID, &t.Name, &t.Type, &t.Enabled, &t.Config, &orgUnitID, &identityID, &t.CreatedBy, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	t.AgentID = derefPtr(agentID)
	t.OrgUnitID = derefPtr(orgUnitID)
	t.ExecutionIdentityID = derefPtr(identityID)
	return t, err
}

func (s *Store) ListTriggers(ctx context.Context, projectID string) ([]Trigger, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, project_id, agent_id, name, type, enabled, config, org_unit_id, execution_identity_id, COALESCE(created_by, ''), created_at, updated_at
		 FROM workspace_trigger WHERE project_id = $1 ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Trigger
	for rows.Next() {
		var t Trigger
		var agentID, orgUnitID, identityID *string
		if err := rows.Scan(&t.ID, &t.ProjectID, &agentID, &t.Name, &t.Type, &t.Enabled, &t.Config, &orgUnitID, &identityID, &t.CreatedBy, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		t.AgentID = derefPtr(agentID)
		t.OrgUnitID = derefPtr(orgUnitID)
		t.ExecutionIdentityID = derefPtr(identityID)
		result = append(result, t)
	}
	return result, rows.Err()
}

// ListTriggersScoped is the cross-project listing for the UI
// (docs/activity-scoping.md §5): projects=nil lists every trigger including
// disabled ones (unlike ListAllTriggers, which feeds the trigger engine and
// only wants enabled rows); an empty non-nil slice matches nothing — the
// caller answers for a principal who sees no projects.
func (s *Store) ListTriggersScoped(ctx context.Context, projects []string) ([]Trigger, error) {
	query := `SELECT id, project_id, agent_id, name, type, enabled, config, org_unit_id, execution_identity_id, COALESCE(created_by, ''), created_at, updated_at
		 FROM workspace_trigger`
	args := []any{}
	if projects != nil {
		args = append(args, textListArg(projects))
		query += ` WHERE project_id = ANY($1)`
	}
	query += ` ORDER BY created_at DESC`
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Trigger
	for rows.Next() {
		var t Trigger
		var agentID, orgUnitID, identityID *string
		if err := rows.Scan(&t.ID, &t.ProjectID, &agentID, &t.Name, &t.Type, &t.Enabled, &t.Config, &orgUnitID, &identityID, &t.CreatedBy, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		t.AgentID = derefPtr(agentID)
		t.OrgUnitID = derefPtr(orgUnitID)
		t.ExecutionIdentityID = derefPtr(identityID)
		result = append(result, t)
	}
	return result, rows.Err()
}

func (s *Store) ListAllTriggers(ctx context.Context) ([]Trigger, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, project_id, agent_id, name, type, enabled, config, org_unit_id, execution_identity_id, COALESCE(created_by, ''), created_at, updated_at
		 FROM workspace_trigger WHERE enabled = true ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Trigger
	for rows.Next() {
		var t Trigger
		var agentID, orgUnitID, identityID *string
		if err := rows.Scan(&t.ID, &t.ProjectID, &agentID, &t.Name, &t.Type, &t.Enabled, &t.Config, &orgUnitID, &identityID, &t.CreatedBy, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		t.AgentID = derefPtr(agentID)
		t.OrgUnitID = derefPtr(orgUnitID)
		t.ExecutionIdentityID = derefPtr(identityID)
		result = append(result, t)
	}
	return result, rows.Err()
}

func (s *Store) UpdateTrigger(ctx context.Context, t Trigger) error {
	t.UpdatedAt = time.Now().UTC()
	// project_id is part of the write so a trigger can move between projects
	// (PUT accepts an explicit project_id change): every caller loads the row
	// first, so an untouched project rewrites the same value. The webhook route
	// embeds the project — moving repoints the URL, callers must surface it.
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_trigger SET project_id=$2, name=$3, agent_id=$4, type=COALESCE(NULLIF($5,''),type), enabled=$6, config=COALESCE($7, config), execution_identity_id=COALESCE($9, execution_identity_id), updated_at=$8 WHERE id=$1`,
		t.ID, t.ProjectID, t.Name, nullString(t.AgentID), t.Type, t.Enabled, nullRawMessage(t.Config), t.UpdatedAt, nullString(t.ExecutionIdentityID))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteTrigger(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM workspace_trigger WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListAllProjects returns workspace projects merged with journal projects.
func (s *Store) ListAllProjects(ctx context.Context) ([]Project, error) {
	wp, err := s.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string]Project{}
	archived := map[string]bool{}
	for _, p := range wp {
		if p.Archived {
			archived[p.ID] = true
		} else {
			byID[p.ID] = p
		}
	}
	// Journal-only projects (events exist, no workspace_project row yet) ride
	// in as bare ids — see Store.journalProjects for why this is cached rather
	// than re-scanned per call. TeamOS workspaces never resurrect this way:
	// work-OS audit events carry the workspace id in the journal's project
	// field, and this synthesis used to re-import such ids as bare-id
	// «projects» into every picker — bypassing the kind='project' separation
	// (docs/entity-model.md §2, the «two Omni» incident).
	journalOnly, err := s.journalProjectIDs(ctx)
	if err != nil {
		return wp, nil
	}
	workspaces, err := s.workspaceProjectIDs(ctx)
	if err != nil {
		return wp, nil
	}
	for _, pid := range journalOnly {
		if workspaces[pid] {
			continue
		}
		if _, exists := byID[pid]; !exists && !archived[pid] {
			byID[pid] = Project{ID: pid, Name: pid, Kind: ProjectKindProject}
		}
	}
	result := make([]Project, 0, len(byID))
	for _, p := range byID {
		result = append(result, p)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

// workspaceProjectIDs — id TeamOS workspaces (kind='workspace', та же таблица
// workspace_project). Журнальные признаки не должны воскрешать их как
// проекты: разделение сущностей (entity-model §2) держится и на этом пути.
func (s *Store) workspaceProjectIDs(ctx context.Context) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM workspace_project WHERE kind = $1`, ProjectKindWorkspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make(map[string]bool, 16)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			continue
		}
		ids[id] = true
	}
	return ids, rows.Err()
}

// journalProjectIDs returns the distinct project ids seen in the event journal,
// served from Store.journalProjects inside journalProjectsTTL. On a recompute
// error the previous list is served (stale beats a failed project listing —
// an empty list here would hide every journal-only project from the gate).
func (s *Store) journalProjectIDs(ctx context.Context) ([]string, error) {
	s.journalProjectsMu.Lock()
	defer s.journalProjectsMu.Unlock()
	if s.journalProjectsValid && time.Since(s.journalProjectsAt) < journalProjectsTTL {
		return s.journalProjects, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT project_id FROM observation_events WHERE project_id != '' ORDER BY project_id`)
	if err != nil {
		if s.journalProjectsValid {
			return s.journalProjects, nil
		}
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0, 16)
	for rows.Next() {
		var pid string
		if err := rows.Scan(&pid); err != nil {
			continue
		}
		ids = append(ids, pid)
	}
	if err := rows.Err(); err != nil {
		if s.journalProjectsValid {
			return s.journalProjects, nil
		}
		return nil, err
	}
	s.journalProjects = ids
	s.journalProjectsAt = time.Now()
	s.journalProjectsValid = true
	return ids, nil
}

// ListProjectsForUser returns projects visible to a specific user
// (docs/org-structure.md §15-16): org-unit access OR explicit membership.
// The legacy allowed_users column was dropped by migration 000043.
func (s *Store) ListProjectsForUser(ctx context.Context, userID string, isAdmin bool, units []string) ([]Project, error) {
	allProjects, err := s.ListAllProjects(ctx)
	if err != nil {
		return nil, err
	}
	if isAdmin {
		return allProjects, nil
	}
	var orgLinks map[string][]string
	if units != nil {
		orgLinks, err = s.allProjectOrgUnits(ctx)
		if err != nil {
			return nil, err
		}
	}
	var members map[string]map[string]bool
	if userID != "" {
		members, err = s.allProjectMembers(ctx)
		if err != nil {
			return nil, err
		}
	}
	var result []Project
	for _, p := range allProjects {
		if !projectVisibleFor(orgLinks[p.ID], units, members[p.ID] != nil && members[p.ID][userID]) {
			continue
		}
		result = append(result, p)
	}
	return result, nil
}

// VisibleProjectIDs answers the project ids a user may act on: "*" when the
// set is unbounded (admins and org-unassigned users in transition mode), the
// concrete id list otherwise (org intersection plus explicit membership). It
// feeds the auth-gate token scopes, so run gates reject invisible projects
// before the workflow starts.
func (s *Store) VisibleProjectIDs(ctx context.Context, userID string, isAdmin bool, units []string) ([]string, error) {
	if isAdmin || units == nil {
		return []string{"*"}, nil
	}
	projects, err := s.ListProjectsForUser(ctx, userID, isAdmin, units)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(projects))
	for _, p := range projects {
		ids = append(ids, p.ID)
	}
	return ids, nil
}

// projectVisibleFor reports whether a project with the given org bindings is
// visible to a viewer with the given ancestor chain and membership state
// (docs/org-structure.md §15-16). Nil units disables the org check (admins,
// unassigned viewers — transition mode).
func projectVisibleFor(boundUnits, units []string, isMember bool) bool {
	if units == nil {
		return true
	}
	return orgAllowsAny(boundUnits, units) || isMember
}

// orgAllowsAny reports whether any of the project's bound units is in the
// viewer's chain. A project without bindings is org-neutral (visible).
func orgAllowsAny(boundUnits, units []string) bool {
	if len(boundUnits) == 0 {
		return true
	}
	for _, bound := range boundUnits {
		for _, u := range units {
			if bound == u {
				return true
			}
		}
	}
	return false
}

// Providers

func (s *Store) CreateProvider(ctx context.Context, p *Provider) error {
	now := time.Now().UTC()
	p.CreatedAt = now
	p.UpdatedAt = now
	labels, _ := json.Marshal(p.Labels)
	modelLimits, _ := json.Marshal(p.ModelLimits)
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_provider (id, name, base_url, api_key_ref, auth, models, labels, model_limits, max_concurrent_requests, org_unit_id, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		p.ID, p.Name, p.BaseURL, p.APIKeyRef, p.Auth, p.Models, labels, modelLimits, p.EffectiveMaxConcurrentRequests(), nullString(p.OrgUnitID), p.CreatedAt, p.UpdatedAt)
	return err
}

func (s *Store) GetProvider(ctx context.Context, id string) (Provider, error) {
	var p Provider
	var labels, modelLimits []byte
	var orgUnitID *string
	err := s.pool.QueryRow(ctx,
		`SELECT id, name, base_url, api_key_ref, auth, models, labels, model_limits, max_concurrent_requests, enabled, org_unit_id, created_at, updated_at
		 FROM workspace_provider WHERE id = $1`, id).
		Scan(&p.ID, &p.Name, &p.BaseURL, &p.APIKeyRef, &p.Auth, &p.Models, &labels, &modelLimits, &p.MaxConcurrentRequests, &p.Enabled, &orgUnitID, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.OrgUnitID = derefPtr(orgUnitID)
	_ = json.Unmarshal(labels, &p.Labels)
	_ = json.Unmarshal(modelLimits, &p.ModelLimits)
	return p, nil
}

func (s *Store) ListProviders(ctx context.Context) ([]Provider, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, base_url, api_key_ref, auth, models, labels, model_limits, max_concurrent_requests, enabled, org_unit_id, created_at, updated_at FROM workspace_provider ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Provider
	for rows.Next() {
		var p Provider
		var labels, modelLimits []byte
		var orgUnitID *string
		if err := rows.Scan(&p.ID, &p.Name, &p.BaseURL, &p.APIKeyRef, &p.Auth, &p.Models, &labels, &modelLimits, &p.MaxConcurrentRequests, &p.Enabled, &orgUnitID, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.OrgUnitID = derefPtr(orgUnitID)
		_ = json.Unmarshal(labels, &p.Labels)
		_ = json.Unmarshal(modelLimits, &p.ModelLimits)
		result = append(result, p)
	}
	return result, rows.Err()
}

// ListProvidersVisible returns providers visible to a viewer whose org chain
// is units; nil units disables filtering (admin and service tokens).
func (s *Store) ListProvidersVisible(ctx context.Context, units []string) ([]Provider, error) {
	if units == nil {
		return s.ListProviders(ctx)
	}
	rows, err := s.pool.Query(ctx, `SELECT id, name, base_url, api_key_ref, auth, models, labels, model_limits, max_concurrent_requests, enabled, org_unit_id, created_at, updated_at FROM workspace_provider WHERE org_unit_id IS NULL OR org_unit_id = ANY($1) ORDER BY created_at`, units)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Provider
	for rows.Next() {
		var p Provider
		var labels, modelLimits []byte
		var orgUnitID *string
		if err := rows.Scan(&p.ID, &p.Name, &p.BaseURL, &p.APIKeyRef, &p.Auth, &p.Models, &labels, &modelLimits, &p.MaxConcurrentRequests, &p.Enabled, &orgUnitID, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.OrgUnitID = derefPtr(orgUnitID)
		_ = json.Unmarshal(labels, &p.Labels)
		_ = json.Unmarshal(modelLimits, &p.ModelLimits)
		result = append(result, p)
	}
	return result, rows.Err()
}

func (s *Store) UpdateProvider(ctx context.Context, p Provider) error {
	p.UpdatedAt = time.Now().UTC()
	labels, _ := json.Marshal(p.Labels)
	modelLimits, _ := json.Marshal(p.ModelLimits)
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_provider SET name=$2, base_url=$3, api_key_ref=$4, auth=$5, models=$6, labels=$7, model_limits=$8, max_concurrent_requests=$9, org_unit_id=$10, updated_at=$11 WHERE id=$1`,
		p.ID, p.Name, p.BaseURL, p.APIKeyRef, p.Auth, p.Models, labels, modelLimits, p.EffectiveMaxConcurrentRequests(), nullString(p.OrgUnitID), p.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetProviderEnabled flips the uniform on/off switch without touching the
// connection config: a disabled provider refuses to serve model calls — runs
// referencing it fail loudly instead of looping on provider auth errors.
func (s *Store) SetProviderEnabled(ctx context.Context, id string, enabled bool) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_provider SET enabled=$2, updated_at=now() WHERE id=$1`, id, enabled)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteProvider(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM workspace_provider WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Users

func (s *Store) CreateUser(ctx context.Context, u *User) error {
	now := time.Now().UTC()
	u.CreatedAt = now
	u.UpdatedAt = now
	if !u.Active {
		u.Active = true
	}
	channels, _ := json.Marshal(channelList(u.Channels))
	attributes, _ := json.Marshal(attributeList(u.Attributes))
	if u.Sourced == "" {
		u.Sourced = "local"
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_user (id, name, email, role, token, password_hash, org_unit_id, job_title, attributes, active, channels, preferred_channel, external_issuer, external_id, sourced, last_login_at, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)`,
		u.ID, u.Name, u.Email, u.Role, u.Token, u.PasswordHash, nullString(u.OrgUnitID), u.JobTitle, attributes, u.Active, channels, u.PreferredChannel, u.ExternalIssuer, u.ExternalID, u.Sourced, nullTime(u.LastLoginAt), u.CreatedAt, u.UpdatedAt)
	return err
}

// attributeList keeps the attributes column an object even when empty.
func attributeList(attributes map[string]string) map[string]string {
	if attributes == nil {
		return map[string]string{}
	}
	return attributes
}

func scanAttributes(raw []byte) map[string]string {
	var attributes map[string]string
	_ = json.Unmarshal(raw, &attributes)
	if len(attributes) == 0 {
		return nil
	}
	return attributes
}

// GitIdentity — git-идентичность пользователя для атрибуции коммитов
// (docs/git-attribution.md): атрибуты git.name/git.email с фолбэком на имя и
// email профиля. Пустые строки, если идентичности нет вообще.
func (u User) GitIdentity() (name, email string) {
	name = strings.TrimSpace(u.Attributes["git.name"])
	if name == "" {
		name = strings.TrimSpace(u.Name)
	}
	email = strings.TrimSpace(u.Attributes["git.email"])
	if email == "" {
		email = strings.TrimSpace(u.Email)
	}
	return name, email
}

// channelList keeps the channels column an array even when empty.
func channelList(channels []UserChannel) []UserChannel {
	if channels == nil {
		return []UserChannel{}
	}
	return channels
}

func scanChannels(raw []byte) []UserChannel {
	var channels []UserChannel
	_ = json.Unmarshal(raw, &channels)
	return channels
}

func (s *Store) GetUser(ctx context.Context, id string) (User, error) {
	var u User
	var channels []byte
	var attributes []byte
	var orgUnitID *string
	err := s.pool.QueryRow(ctx,
		`SELECT id, name, email, role, COALESCE(token, ''), (password_hash <> '') AS has_password, org_unit_id, job_title, attributes, active, channels, preferred_channel, created_at, updated_at
		 FROM workspace_user WHERE id = $1`, id).
		Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.Token, &u.HasPassword, &orgUnitID, &u.JobTitle, &attributes, &u.Active, &channels, &u.PreferredChannel, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNotFound
	}
	if err != nil {
		return u, err
	}
	u.OrgUnitID = derefPtr(orgUnitID)
	u.Channels = scanChannels(channels)
	u.Attributes = scanAttributes(attributes)
	return u, nil
}

// ListUsers returns users for API responses: the token value is never
// included, only HasToken reporting whether one exists.
func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, email, role, (token <> '') AS has_token, (password_hash <> '') AS has_password, org_unit_id, job_title, attributes, active, channels, preferred_channel, created_at, updated_at FROM workspace_user ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []User
	for rows.Next() {
		var u User
		var channels []byte
		var attributes []byte
		var orgUnitID *string
		if err := rows.Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.HasToken, &u.HasPassword, &orgUnitID, &u.JobTitle, &attributes, &u.Active, &channels, &u.PreferredChannel, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, err
		}
		u.OrgUnitID = derefPtr(orgUnitID)
		u.Channels = scanChannels(channels)
		u.Attributes = scanAttributes(attributes)
		result = append(result, u)
	}
	return result, rows.Err()
}

// ListUsersWithTokens is the privileged variant used by the kernel auth
// gate: it returns the raw bearer tokens. Its results must never be
// serialized to API clients.
func (s *Store) ListUsersWithTokens(ctx context.Context) ([]User, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, email, role, token, org_unit_id, job_title, attributes, active, channels, preferred_channel, created_at, updated_at FROM workspace_user ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []User
	for rows.Next() {
		var u User
		var channels []byte
		var attributes []byte
		var orgUnitID *string
		if err := rows.Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.Token, &orgUnitID, &u.JobTitle, &attributes, &u.Active, &channels, &u.PreferredChannel, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, err
		}
		u.OrgUnitID = derefPtr(orgUnitID)
		u.Channels = scanChannels(channels)
		u.Attributes = scanAttributes(attributes)
		u.HasToken = u.Token != ""
		result = append(result, u)
	}
	return result, rows.Err()
}

// UpdateUserToken replaces a user's bearer token (regeneration).
func (s *Store) UpdateUserToken(ctx context.Context, id, token string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE workspace_user SET token = $2, updated_at = now() WHERE id = $1`, id, token)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetUserPassword stores a bcrypt hash for password login. An empty hash
// disables password login for the user.
func (s *Store) SetUserPassword(ctx context.Context, id, passwordHash string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE workspace_user SET password_hash = $2, updated_at = now() WHERE id = $1`, id, passwordHash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// GetUserByLogin resolves a password-login attempt: the login may be the
// user's name or email (case-insensitive). Only active users match. The
// returned User carries the bcrypt hash and the bearer token so the caller
// can verify the password and hand out the token without a second query.
func (s *Store) GetUserByLogin(ctx context.Context, login string) (User, error) {
	var u User
	var channels []byte
	var attributes []byte
	var orgUnitID *string
	err := s.pool.QueryRow(ctx,
		`SELECT id, name, email, role, COALESCE(token, ''), password_hash, org_unit_id, attributes, active, channels, preferred_channel, created_at, updated_at
		 FROM workspace_user
		 WHERE active = true AND (lower(name) = lower($1) OR (email <> '' AND lower(email) = lower($1)))`, login).
		Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.Token, &u.PasswordHash, &orgUnitID, &attributes, &u.Active, &channels, &u.PreferredChannel, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNotFound
	}
	if err != nil {
		return u, err
	}
	u.OrgUnitID = derefPtr(orgUnitID)
	u.Channels = scanChannels(channels)
	u.Attributes = scanAttributes(attributes)
	u.HasToken = u.Token != ""
	u.HasPassword = u.PasswordHash != ""
	return u, nil
}

func (s *Store) UpdateUser(ctx context.Context, u User) error {
	u.UpdatedAt = time.Now().UTC()
	channels, _ := json.Marshal(channelList(u.Channels))
	attributes, _ := json.Marshal(attributeList(u.Attributes))
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_user SET name=$2, email=$3, role=$4, org_unit_id=$5, job_title=$6, attributes=$7, active=$8, channels=$9, preferred_channel=$10, updated_at=$11 WHERE id=$1`,
		u.ID, u.Name, u.Email, u.Role, nullString(u.OrgUnitID), u.JobTitle, attributes, u.Active, channels, u.PreferredChannel, u.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateUserChannels replaces only the communication channels and the
// preferred transport. Role and tokens are intentionally out of scope:
// this backs the self-service profile endpoint.
func (s *Store) UpdateUserChannels(ctx context.Context, id string, channels []UserChannel, preferred string) error {
	raw, _ := json.Marshal(channelList(channels))
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_user SET channels=$2, preferred_channel=$3, updated_at=now() WHERE id=$1`,
		id, raw, preferred)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetUserActive flips the uniform on/off switch: an inactive user cannot
// sign in (token and password checks) and drops out of delivery resolution.
// The toggle endpoint uses this instead of the full profile PUT, so an admin
// flipping the switch cannot accidentally rewrite roles or channels.
func (s *Store) SetUserActive(ctx context.Context, id string, active bool) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_user SET active=$2, updated_at=now() WHERE id=$1`, id, active)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteUser(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM workspace_user WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Helpers

func readFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	return data, err
}

func nullString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// nullInt folds the zero value to NULL for nullable int lineage columns
// (baseline_version, rollback_of, applied_version): 0 means "absent".
func nullInt(v int) interface{} {
	if v == 0 {
		return nil
	}
	return v
}

func nullTime(t *time.Time) interface{} {
	if t == nil {
		return nil
	}
	return *t
}

func nullRawMessage(b json.RawMessage) interface{} {
	if len(b) == 0 || string(b) == "null" || string(b) == "{}" {
		return nil
	}
	return b
}

func derefPtr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// textListArg normalizes a project list so pgx always binds an array literal
// for = ANY($n): cardinality of a bound empty array is 0 (matches nothing —
// the caller's "sees no projects" case), while a SQL NULL would leave the
// condition unevaluated and leak every row.
func textListArg(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// GetUserByToken looks up a user by their bearer token.
// Returns ErrNotFound if no active user has that token.
func (s *Store) GetUserByToken(ctx context.Context, token string) (User, error) {
	var u User
	var channels []byte
	var orgUnitID *string
	err := s.pool.QueryRow(ctx,
		`SELECT id, name, email, role, '', org_unit_id, active, channels, preferred_channel, created_at, updated_at
		 FROM workspace_user WHERE token = $1 AND active = true`, token).
		Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.Token, &orgUnitID, &u.Active, &u.PreferredChannel, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNotFound
	}
	if err != nil {
		return u, err
	}
	u.OrgUnitID = derefPtr(orgUnitID)
	u.Channels = scanChannels(channels)
	return u, nil
}

// GetSetting reads an installation-level setting. Empty value = not set
// (ErrNotFound is reserved for future distinction; callers treat both alike).
func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var value string
	err := s.pool.QueryRow(ctx, `SELECT value FROM workspace_setting WHERE key = $1`, key).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return value, err
}

// SetSetting upserts an installation-level setting.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_setting (key, value, updated_at) VALUES ($1, $2, now())
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
		key, value)
	return err
}

// DeleteSetting removes a workspace_setting row; a missing row is not an
// error — "reset to default" flows are idempotent.
func (s *Store) DeleteSetting(ctx context.Context, key string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM workspace_setting WHERE key = $1`, key)
	return err
}
