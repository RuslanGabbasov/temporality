package workspace

// Personal Work OS storage (docs/personal-work-os.md; contract in
// docs/personal-work-os-audit.md): the one activity model for personal and
// shared work — tasks (evolved from the GTD todo), participants, dependencies,
// the change history, projects-as-work-context and the supervisor inbox of
// incoming proposals.
//
// Scope rules live in the callers: every read path here filters by the viewer
// (owner, creator or participant of a task); a forged id of somebody else's
// row updates nothing (the WHERE pins the row identity where it matters).

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Task statuses (docs/personal-work-os.md §4.1). Overdue is derived from the
// deadline and status — it is never a status of its own.
const (
	WorkStatusInbox      = "inbox"
	WorkStatusProposed   = "proposed"
	WorkStatusReady      = "ready"
	WorkStatusScheduled  = "scheduled"
	WorkStatusInProgress = "in_progress"
	WorkStatusWaiting    = "waiting"
	WorkStatusBlocked    = "blocked"
	WorkStatusReview     = "review"
	WorkStatusDone       = "done"
	WorkStatusCancelled  = "cancelled"
	WorkStatusArchived   = "archived"
)

var workStatuses = map[string]bool{
	WorkStatusInbox: true, WorkStatusProposed: true, WorkStatusReady: true,
	WorkStatusScheduled: true, WorkStatusInProgress: true, WorkStatusWaiting: true,
	WorkStatusBlocked: true, WorkStatusReview: true, WorkStatusDone: true,
	WorkStatusCancelled: true, WorkStatusArchived: true,
}

var workPriorities = map[string]bool{
	"critical": true, "high": true, "medium": true, "low": true,
}

var workDeadlineTypes = map[string]bool{
	"hard": true, "target": true, "suggested": true, "none": true,
}

// Participant roles (§4.3): collaboration functions only. Responsibility is
// the task row's owner_id — a participant row never carries an owner role
// (that would be a second, disagreeing source of truth), so «owner» folds to
// contributor exactly like an unknown value.
var workParticipantRoles = map[string]bool{
	"contributor": true, "reviewer": true,
	"stakeholder": true, "requester": true,
}

var workDependencyKinds = map[string]bool{
	"blocks": true, "depends_on": true, "related": true, "duplicate": true,
}

// NormalizeWorkStatus folds unknown values to inbox instead of failing the
// write — a task must never be lost to a typo.
func NormalizeWorkStatus(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if workStatuses[v] {
		return v
	}
	return WorkStatusInbox
}

// NormalizeWorkPriority folds unknown values to medium.
func NormalizeWorkPriority(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if workPriorities[v] {
		return v
	}
	return "medium"
}

// NormalizeDeadlineType folds unknown values to none. A suggested deadline is
// never silently promoted to an obligation (§4.1 «Типы сроков»).
func NormalizeDeadlineType(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if workDeadlineTypes[v] {
		return v
	}
	return "none"
}

// NormalizeParticipantRole folds unknown values — and the legacy «owner»,
// which is the task field, not a participant role — to contributor (MVP roles
// are contributor/reviewer; the rest is reserved for §4.3 extension).
func NormalizeParticipantRole(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if workParticipantRoles[v] {
		return v
	}
	return "contributor"
}

// NormalizeDependencyKind folds unknown values to related.
func NormalizeDependencyKind(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if workDependencyKinds[v] {
		return v
	}
	return "related"
}

// NormalizeWorkTags folds a tag list to the artifact tag catalog semantics
// (docs/artifact-registry.md): lowercased, trimmed, deduped and sorted — the
// filters narrow by lowercase tags, so a mixed-case tag would silently never
// match. Shared vocabulary: artifacts, tasks and projects speak one system.
func NormalizeWorkTags(tags []string) []string {
	clean := make([]string, 0, len(tags))
	seen := map[string]bool{}
	for _, tag := range tags {
		tag = strings.ToLower(strings.TrimSpace(tag))
		if tag == "" || seen[tag] {
			continue
		}
		seen[tag] = true
		clean = append(clean, tag)
	}
	sort.Strings(clean)
	return clean
}

// WorkGTDGroup projects a status onto the legacy GTD group vocabulary of the
// deprecated todo adapters (group column kept for them only).
func WorkGTDGroup(status string) string {
	switch NormalizeWorkStatus(status) {
	case WorkStatusInbox, WorkStatusProposed:
		return "inbox"
	case WorkStatusWaiting, WorkStatusBlocked:
		return "waiting"
	case WorkStatusDone, WorkStatusCancelled, WorkStatusArchived:
		return "done"
	default:
		return "next"
	}
}

// WorkStatusFromGroup maps a legacy GTD group onto the status vocabulary.
// "someday" (a note for later, not a commitment) folds to ready — the group
// column preserves it for the old board until the row is touched again.
func WorkStatusFromGroup(group string) string {
	switch strings.ToLower(strings.TrimSpace(group)) {
	case "inbox":
		return WorkStatusInbox
	case "waiting":
		return WorkStatusWaiting
	case "done":
		return WorkStatusDone
	default:
		return WorkStatusReady
	}
}

// WorkContextRef is one link to the origin or the context of a task (§4.5):
// chat messages, journal entries, saga events, agent runs, documents, meetings,
// knowledge entities — anything the card should open.
type WorkContextRef struct {
	Kind  string `json:"kind"`
	Ref   string `json:"ref"`
	Title string `json:"title,omitempty"`
	URL   string `json:"url,omitempty"`
}

// WorkExpectation is the «what am I waiting for» slice (§3.4) of a task that
// somebody else must move: expected result, when, the next event and the
// blocker.
type WorkExpectation struct {
	ExpectedResult string     `json:"expected_result,omitempty"`
	ExpectedAt     *time.Time `json:"expected_at,omitempty"`
	NextEvent      string     `json:"next_event,omitempty"`
	Blocker        string     `json:"blocker,omitempty"`
}

// WorkDelegation is the link from a personal task to delegated work (§7): an
// agent run (execution unit) or a hand-off to another person. Completing the
// run never auto-completes the task — the result may need review.
type WorkDelegation struct {
	Kind            string     `json:"kind"` // agent | human
	AgentID         string     `json:"agent_id,omitempty"`
	RunID           string     `json:"run_id,omitempty"`
	WorkspaceTaskID string     `json:"workspace_task_id,omitempty"`
	RequestedAt     *time.Time `json:"requested_at,omitempty"`
	ExpectedResult  string     `json:"expected_result,omitempty"`
	// UserID is the human target (symmetric to AgentID). Stored on the row so a
	// read does not depend on the event history: the derived view used to pull
	// it from the `task.delegated` event, which falls out of the 100-event
	// window on a busy task and left the card with «передано: —».
	UserID string `json:"user_id,omitempty"`
}

// WorkTask is one commitment: personal or shared (docs/personal-work-os.md
// §4.1). The row evolved from user_todo — legacy columns (user_id, grp, due,
// return_grp) are kept in sync for the deprecated todo adapters only.
type WorkTask struct {
	ID               string           `json:"id"`
	Title            string           `json:"title"`
	Description      string           `json:"description"`
	Intent           string           `json:"intent"`
	Status           string           `json:"status"`
	Priority         string           `json:"priority"`
	OwnerID          string           `json:"owner_id"`
	OwnerName        string           `json:"owner_name,omitempty"` // filled by handlers
	CreatedBy        string           `json:"created_by"`
	Deadline         *time.Time       `json:"deadline"`
	DeadlineType     string           `json:"deadline_type"`
	ScheduledStart   *time.Time       `json:"scheduled_start"`
	ScheduledEnd     *time.Time       `json:"scheduled_end"`
	EstimatedMinutes *int             `json:"estimated_minutes"`
	ActualMinutes    *int             `json:"actual_minutes"`
	ProjectID        string           `json:"project_id"`
	SagaID           string           `json:"saga_id"`
	ParentTaskID     string           `json:"parent_task_id"`
	GoalID           string           `json:"goal_id"`
	StageID          string           `json:"stage_id"`
	Tags             []string         `json:"tags"`
	ContextRefs      []WorkContextRef `json:"context_refs"`
	SourceRefs       []WorkContextRef `json:"source_refs"`
	Expectation      *WorkExpectation `json:"expectation"`
	Delegation       *WorkDelegation  `json:"delegation"`
	Sort             int              `json:"sort"`
	Version          int64            `json:"version,omitempty"` // optimistic locking, bumped by every update
	CreatedAt        time.Time        `json:"created_at"`
	UpdatedAt        time.Time        `json:"updated_at"`
	CompletedAt      *time.Time       `json:"completed_at"`
}

// WorkTaskParticipant is one person with a function on the task (§4.3). The
// owner stays single and lives on the task row itself.
type WorkTaskParticipant struct {
	TaskID    string    `json:"task_id"`
	UserID    string    `json:"user_id"`
	Name      string    `json:"name,omitempty"` // filled by handlers
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by,omitempty"`
}

// WorkTaskDependency links two tasks (§4.4). Parent/child lives on
// WorkTask.ParentTaskID and is not repeated here.
type WorkTaskDependency struct {
	TaskID       string    `json:"task_id"`
	LinkedTaskID string    `json:"linked_task_id"`
	LinkedTitle  string    `json:"linked_title,omitempty"` // filled by handlers
	Kind         string    `json:"kind"`
	CreatedAt    time.Time `json:"created_at"`
	CreatedBy    string    `json:"created_by,omitempty"`
}

// WorkTaskEvent is one entry of the change history (§8, §11.3). Kind comes
// from the task.* / project.* vocabulary (task.created, task.status_changed,
// task.deadline_changed, task.assigned, task.participant_added, task.delegated,
// task.blocked, task.unblocked, task.completed, task.cancelled,
// task.review_requested, task.dependency_created, project.created,
// project.updated, agent.result_available).
type WorkTaskEvent struct {
	ID        int64           `json:"id"`
	TaskID    string          `json:"task_id"`
	Actor     string          `json:"actor"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

// WorkProject is the work-context projection of workspace_project (§4.2): the
// same table the agent execution projects use, plus the personal-work fields
// (owner, status, tags, context, related projects).
type WorkProject struct {
	ID              string           `json:"id"`
	Name            string           `json:"name"`
	Description     string           `json:"description"`
	OwnerID         string           `json:"owner_id"`
	OwnerName       string           `json:"owner_name,omitempty"` // filled by handlers
	Status          string           `json:"status"`
	Tags            []string         `json:"tags"`
	ContextRefs     []WorkContextRef `json:"context_refs"`
	RelatedProjects []string         `json:"related_projects"`
	Archived        bool             `json:"archived"`
	CreatedAt       time.Time        `json:"created_at"`
	UpdatedAt       time.Time        `json:"updated_at"`
}

// WorkInboxItem is one incoming object awaiting a human decision (§3.3). The
// original text survives every outcome; the supervisor's async analysis fills
// Classification and the Proposal JSON (the kernel-side WorkProposal type).
type WorkInboxItem struct {
	ID             string          `json:"id"`
	UserID         string          `json:"user_id"`
	Text           string          `json:"text"`
	Classification string          `json:"classification"`
	State          string          `json:"state"`
	SourceKind     string          `json:"source_kind"`
	SourceRef      string          `json:"source_ref"`
	SourceTitle    string          `json:"source_title"`
	GroupKey       string          `json:"group_key"`
	Proposal       json.RawMessage `json:"proposal"`
	AppliedTaskID  string          `json:"applied_task_id"`
	Error          string          `json:"error"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	DecidedAt      *time.Time      `json:"decided_at"`
}

// Inbox item states (§11.4). The text is never lost on failed.
const (
	WorkInboxProcessing         = "processing"
	WorkInboxProposalReady      = "proposal_ready"
	WorkInboxNeedsClarification = "needs_clarification"
	WorkInboxFailed             = "failed"
	WorkInboxApplied            = "applied"
	WorkInboxRejected           = "rejected"
	WorkInboxDeferred           = "deferred"
)

// jsonbBytes marshals a value for a JSONB column; empty slices store an empty
// array (the columns are NOT NULL) and nil pointers store NULL.
func jsonbBytes(v any) []byte {
	switch t := v.(type) {
	case nil:
		return nil
	case *WorkExpectation:
		if t == nil {
			return nil
		}
	case *WorkDelegation:
		if t == nil {
			return nil
		}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return raw
}

// jsonbStrings decodes a JSONB array of strings; NULL or garbage degrades to
// an empty list instead of failing the row.
func jsonbStrings(raw []byte) []string {
	out := []string{}
	if len(raw) == 0 {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = []string{}
	}
	return out
}

// jsonbRefs decodes a JSONB array of context references.
func jsonbRefs(raw []byte) []WorkContextRef {
	out := []WorkContextRef{}
	if len(raw) == 0 {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = []WorkContextRef{}
	}
	return out
}

// jsonbStruct decodes a nullable JSONB object; empty stays nil.
func jsonbStruct(raw []byte, dst any) {
	if len(raw) == 0 {
		return
	}
	_ = json.Unmarshal(raw, dst)
}

const workTaskColumns = `id, title, description, intent, status, priority, owner_id, created_by,
	deadline, deadline_type, scheduled_start, scheduled_end, estimated_minutes, actual_minutes,
	project_id, saga_id, parent_task_id, goal_id, stage_id, tags, context_refs, source_refs, expectation, delegation,
	sort, created_at, updated_at, completed_at, version`

// scanWorkTask reads one row into a task (legacy sync columns are write-only).
func scanWorkTask(row pgx.Row) (*WorkTask, error) {
	var t WorkTask
	var contextRefs, sourceRefs, expectation, delegation []byte
	err := row.Scan(&t.ID, &t.Title, &t.Description, &t.Intent, &t.Status, &t.Priority,
		&t.OwnerID, &t.CreatedBy, &t.Deadline, &t.DeadlineType, &t.ScheduledStart, &t.ScheduledEnd,
		&t.EstimatedMinutes, &t.ActualMinutes, &t.ProjectID, &t.SagaID, &t.ParentTaskID,
		&t.GoalID, &t.StageID,
		&t.Tags, &contextRefs, &sourceRefs, &expectation, &delegation,
		&t.Sort, &t.CreatedAt, &t.UpdatedAt, &t.CompletedAt, &t.Version)
	if err != nil {
		return nil, err
	}
	if t.Tags == nil {
		t.Tags = []string{}
	}
	t.ContextRefs = jsonbRefs(contextRefs)
	t.SourceRefs = jsonbRefs(sourceRefs)
	t.Expectation = &WorkExpectation{}
	jsonbStruct(expectation, t.Expectation)
	if len(expectation) == 0 {
		t.Expectation = nil
	}
	t.Delegation = &WorkDelegation{}
	jsonbStruct(delegation, t.Delegation)
	if len(delegation) == 0 {
		t.Delegation = nil
	}
	return &t, nil
}

func scanWorkTasks(rows pgx.Rows) ([]WorkTask, error) {
	result := []WorkTask{}
	for rows.Next() {
		t, err := scanWorkTask(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *t)
	}
	return result, rows.Err()
}

// CreateWorkTask stores a new task and keeps the legacy todo columns (user_id,
// grp, due) in sync for the deprecated adapters. The row must carry its id,
// owner and a non-empty title.
func (s *Store) CreateWorkTask(ctx context.Context, t *WorkTask) error {
	now := time.Now().UTC()
	t.CreatedAt, t.UpdatedAt = now, now
	t.Status = NormalizeWorkStatus(t.Status)
	t.Priority = NormalizeWorkPriority(t.Priority)
	t.DeadlineType = NormalizeDeadlineType(t.DeadlineType)
	t.Tags = NormalizeWorkTags(t.Tags)
	if t.ContextRefs == nil {
		t.ContextRefs = []WorkContextRef{}
	}
	if t.SourceRefs == nil {
		t.SourceRefs = []WorkContextRef{}
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO work_task (id, title, description, intent, status, priority, owner_id, created_by,
			deadline, deadline_type, scheduled_start, scheduled_end, estimated_minutes, actual_minutes,
			project_id, saga_id, parent_task_id, goal_id, stage_id, tags, context_refs, source_refs, expectation, delegation,
			sort, created_at, updated_at, completed_at, user_id, grp, due)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17,
			$18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $7, $29, $30)`,
		t.ID, t.Title, t.Description, t.Intent, t.Status, t.Priority, t.OwnerID, t.CreatedBy,
		t.Deadline, t.DeadlineType, t.ScheduledStart, t.ScheduledEnd, t.EstimatedMinutes, t.ActualMinutes,
		t.ProjectID, t.SagaID, t.ParentTaskID, t.GoalID, t.StageID,
		textArray(t.Tags), jsonbBytes(t.ContextRefs), jsonbBytes(t.SourceRefs),
		jsonbBytes(t.Expectation), jsonbBytes(t.Delegation),
		t.Sort, t.CreatedAt, t.UpdatedAt, t.CompletedAt,
		WorkGTDGroup(t.Status), t.Deadline)
	return err
}

// GetWorkTask returns one task by id.
func (s *Store) GetWorkTask(ctx context.Context, id string) (*WorkTask, error) {
	t, err := scanWorkTask(s.pool.QueryRow(ctx,
		`SELECT `+workTaskColumns+` FROM work_task WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return t, err
}

// ErrVersionConflict reports an optimistic-locking failure: the row moved
// past the version the caller based its edit on.
var ErrVersionConflict = errors.New("version conflict")

// UpdateWorkTask rewrites one task by id. Callers read-modify-write the row;
// the legacy sync columns follow the model fields and work_task.version
// increments on every write (t.Version carries the new value). deadline and
// due carry the SAME value but need their own parameters: due is DATE (the
// old user_todo column) while deadline is TIMESTAMPTZ — binding one parameter
// to both made Postgres deduce conflicting types (SQLSTATE 42P08) and every
// task update 500'd (2026-12-02 «при выполнении задачи»).
func (s *Store) UpdateWorkTask(ctx context.Context, t *WorkTask) error {
	return s.updateWorkTask(ctx, t, nil)
}

// UpdateWorkTaskVersioned is the optimistic-locking variant: the rewrite only
// lands while work_task.version still equals expectedVersion, so an edit based
// on a stale read fails with ErrVersionConflict instead of silently winning.
func (s *Store) UpdateWorkTaskVersioned(ctx context.Context, t *WorkTask, expectedVersion int64) error {
	return s.updateWorkTask(ctx, t, &expectedVersion)
}

func (s *Store) updateWorkTask(ctx context.Context, t *WorkTask, expectedVersion *int64) error {
	t.UpdatedAt = time.Now().UTC()
	t.Status = NormalizeWorkStatus(t.Status)
	t.Priority = NormalizeWorkPriority(t.Priority)
	t.DeadlineType = NormalizeDeadlineType(t.DeadlineType)
	t.Tags = NormalizeWorkTags(t.Tags)
	if t.ContextRefs == nil {
		t.ContextRefs = []WorkContextRef{}
	}
	if t.SourceRefs == nil {
		t.SourceRefs = []WorkContextRef{}
	}
	q := `UPDATE work_task SET title = $2, description = $3, intent = $4, status = $5, priority = $6,
			owner_id = $7, created_by = $8, deadline = $9, deadline_type = $10,
			scheduled_start = $11, scheduled_end = $12, estimated_minutes = $13, actual_minutes = $14,
			project_id = $15, saga_id = $16, parent_task_id = $17, goal_id = $18, stage_id = $19,
			tags = $20, context_refs = $21, source_refs = $22, expectation = $23, delegation = $24,
			sort = $25, updated_at = $26, completed_at = $27, user_id = $7, grp = $28, due = $29,
			version = version + 1
		 WHERE id = $1`
	args := []any{
		t.ID, t.Title, t.Description, t.Intent, t.Status, t.Priority, t.OwnerID, t.CreatedBy,
		t.Deadline, t.DeadlineType, t.ScheduledStart, t.ScheduledEnd, t.EstimatedMinutes, t.ActualMinutes,
		t.ProjectID, t.SagaID, t.ParentTaskID, t.GoalID, t.StageID,
		textArray(t.Tags), jsonbBytes(t.ContextRefs), jsonbBytes(t.SourceRefs),
		jsonbBytes(t.Expectation), jsonbBytes(t.Delegation),
		t.Sort, t.UpdatedAt, t.CompletedAt, WorkGTDGroup(t.Status), t.Deadline,
	}
	if expectedVersion != nil {
		q += ` AND version = $30`
		args = append(args, *expectedVersion)
	}
	err := s.pool.QueryRow(ctx, q+` RETURNING version`, args...).Scan(&t.Version)
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if expectedVersion == nil {
		return ErrNotFound
	}
	// No row written: the id is wrong or the base version is stale — probe.
	var version int64
	err = s.pool.QueryRow(ctx, `SELECT version FROM work_task WHERE id = $1`, t.ID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	t.Version = version
	return ErrVersionConflict
}

// DeleteWorkTask removes one task with its satellites.
func (s *Store) DeleteWorkTask(ctx context.Context, id string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM work_task WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	for _, q := range []string{
		`DELETE FROM work_task_participant WHERE task_id = $1`,
		`DELETE FROM work_task_dependency WHERE task_id = $1 OR linked_task_id = $1`,
		`DELETE FROM work_task_event WHERE task_id = $1`,
		`DELETE FROM work_task_block WHERE task_id = $1`,
	} {
		if _, err := tx.Exec(ctx, q, id); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// WorkTaskFilter scopes the task lists (§11.5: server-side filtering). UserID
// is the viewer: visibility is owner, creator or participant. Tags narrow with
// AND semantics — every requested tag must be present (the artifact catalog
// drills down the same way).
type WorkTaskFilter struct {
	UserID        string
	Statuses      []string
	ProjectID     string
	SagaID        string
	GoalID        string
	StageID       string
	Tags          []string
	ParticipantID string // narrow to one participant's tasks (§3.5 «По участникам»)
	Query         string
	Due           string // '' | overdue | today | week | none
	Sort          string // '' | deadline | priority | updated | created
	// WorkspaceScope widens the viewer clause: besides owner/creator/participant,
	// a member of the task's workspace (work_project_member) sees the task — the
	// Team OS reads of a shared context. UserID stays the viewer.
	WorkspaceScope bool
	Limit          int
	Offset         int
}

// where renders the WHERE clause and the positional args of a filter.
func (f WorkTaskFilter) where() (string, []any) {
	args := []any{f.UserID}
	viewer := `(t.owner_id = $1 OR t.created_by = $1 OR EXISTS (
			SELECT 1 FROM work_task_participant p WHERE p.task_id = t.id AND p.user_id = $1))`
	if f.WorkspaceScope {
		viewer += ` OR EXISTS (
			SELECT 1 FROM work_project_member m WHERE m.project_id = t.project_id AND m.user_id = $1)`
	}
	clauses := []string{viewer}
	if len(f.Statuses) > 0 {
		parts := make([]string, 0, len(f.Statuses))
		for _, st := range f.Statuses {
			args = append(args, NormalizeWorkStatus(st))
			parts = append(parts, "$"+itoa(len(args)))
		}
		clauses = append(clauses, `t.status IN (`+strings.Join(parts, ", ")+`)`)
	}
	if f.ProjectID != "" {
		args = append(args, f.ProjectID)
		clauses = append(clauses, `t.project_id = $`+itoa(len(args)))
	}
	if f.SagaID != "" {
		args = append(args, f.SagaID)
		clauses = append(clauses, `t.saga_id = $`+itoa(len(args)))
	}
	if f.GoalID != "" {
		args = append(args, f.GoalID)
		clauses = append(clauses, `t.goal_id = $`+itoa(len(args)))
	}
	if f.StageID != "" {
		args = append(args, f.StageID)
		clauses = append(clauses, `t.stage_id = $`+itoa(len(args)))
	}
	if f.ParticipantID != "" {
		args = append(args, f.ParticipantID)
		clauses = append(clauses, `(t.owner_id = $`+itoa(len(args))+` OR EXISTS (
			SELECT 1 FROM work_task_participant p2 WHERE p2.task_id = t.id AND p2.user_id = $`+itoa(len(args))+`))`)
	}
	if len(f.Tags) > 0 {
		args = append(args, textArray(NormalizeWorkTags(f.Tags)))
		clauses = append(clauses, `t.tags @> $`+itoa(len(args)))
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		args = append(args, "%"+q+"%")
		clauses = append(clauses, `(t.title ILIKE $`+itoa(len(args))+
			` OR t.description ILIKE $`+itoa(len(args))+
			` OR t.intent ILIKE $`+itoa(len(args))+`)`)
	}
	// due works on the DATE of the deadline; «none» selects the undated.
	switch f.Due {
	case "overdue":
		clauses = append(clauses, `t.deadline IS NOT NULL AND t.deadline < now() AND t.status NOT IN ('done','cancelled','archived')`)
	case "today":
		clauses = append(clauses, `t.deadline::date = (now() AT TIME ZONE 'utc')::date`)
	case "week":
		clauses = append(clauses, `t.deadline IS NOT NULL AND t.deadline < now() + interval '7 days' AND t.status NOT IN ('done','cancelled','archived')`)
	case "none":
		clauses = append(clauses, `t.deadline IS NULL`)
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// ListWorkTasks returns the filtered page of tasks visible to the viewer.
// order renders the ORDER BY of a filter. deadline: undated last; priority:
// critical first; updated/created: newest first.
func (f WorkTaskFilter) order() string {
	switch f.Sort {
	case "deadline":
		return ` ORDER BY t.deadline ASC NULLS LAST, t.sort, t.created_at DESC`
	case "priority":
		return ` ORDER BY CASE t.priority WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END, t.deadline ASC NULLS LAST, t.sort`
	case "created":
		return ` ORDER BY t.created_at DESC`
	default:
		return ` ORDER BY t.updated_at DESC`
	}
}

// ListWorkTasks returns the filtered page of tasks visible to the viewer.
func (s *Store) ListWorkTasks(ctx context.Context, f WorkTaskFilter) ([]WorkTask, error) {
	where, args := f.where()
	q := `SELECT ` + workTaskColumns + ` FROM work_task t` + where + f.order()
	if f.Limit > 0 {
		args = append(args, f.Limit)
		q += " LIMIT $" + itoa(len(args))
	}
	if f.Offset > 0 {
		args = append(args, f.Offset)
		q += " OFFSET $" + itoa(len(args))
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWorkTasks(rows)
}

// CountWorkTasks returns the total matching a filter (pagination totals).
func (s *Store) CountWorkTasks(ctx context.Context, f WorkTaskFilter) (int, error) {
	where, args := f.where()
	var n int
	err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM work_task t`+where, args...).Scan(&n)
	return n, err
}

// ListWorkTaskParticipants returns the extra people of one task.
func (s *Store) ListWorkTaskParticipants(ctx context.Context, taskID string) ([]WorkTaskParticipant, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT task_id, user_id, role, created_at, created_by
		 FROM work_task_participant WHERE task_id = $1 ORDER BY created_at`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkTaskParticipant{}
	for rows.Next() {
		var p WorkTaskParticipant
		if err := rows.Scan(&p.TaskID, &p.UserID, &p.Role, &p.CreatedAt, &p.CreatedBy); err != nil {
			return nil, err
		}
		result = append(result, p)
	}
	return result, rows.Err()
}

// AddWorkTaskParticipant adds one participant; a duplicate add is a no-op
// (idempotent for retried proposals).
func (s *Store) AddWorkTaskParticipant(ctx context.Context, p *WorkTaskParticipant) error {
	p.Role = NormalizeParticipantRole(p.Role)
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO work_task_participant (task_id, user_id, role, created_at, created_by)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (task_id, user_id, role) DO NOTHING`,
		p.TaskID, p.UserID, p.Role, p.CreatedAt, p.CreatedBy)
	return err
}

// RemoveWorkTaskParticipant drops one participant row.
func (s *Store) RemoveWorkTaskParticipant(ctx context.Context, taskID, userID, role string) error {
	q := `DELETE FROM work_task_participant WHERE task_id = $1 AND user_id = $2`
	args := []any{taskID, userID}
	if role != "" {
		args = append(args, NormalizeParticipantRole(role))
		q += ` AND role = $3`
	}
	tag, err := s.pool.Exec(ctx, q, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListWorkTaskDependencies returns the dependency rows of one task with the
// linked task titles resolved.
func (s *Store) ListWorkTaskDependencies(ctx context.Context, taskID string) ([]WorkTaskDependency, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT d.task_id, d.linked_task_id, d.kind, d.created_at, d.created_by, COALESCE(t.title, '')
		 FROM work_task_dependency d LEFT JOIN work_task t ON t.id = d.linked_task_id
		 WHERE d.task_id = $1 ORDER BY d.created_at`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkTaskDependency{}
	for rows.Next() {
		var d WorkTaskDependency
		if err := rows.Scan(&d.TaskID, &d.LinkedTaskID, &d.Kind, &d.CreatedAt, &d.CreatedBy, &d.LinkedTitle); err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, rows.Err()
}

// AddWorkTaskDependency links two tasks; a duplicate link is a no-op. For
// ordering kinds (blocks/depends_on, docs/team-os.md §7.2) the link must keep
// the task graph acyclic: we reject the edge when a path already exists in the
// same direction, otherwise projections (§14) would deadlock their ordering.
func (s *Store) AddWorkTaskDependency(ctx context.Context, d *WorkTaskDependency) error {
	d.Kind = NormalizeDependencyKind(d.Kind)
	if d.TaskID == d.LinkedTaskID {
		return errors.New("task cannot depend on itself")
	}
	if d.Kind == "blocks" || d.Kind == "depends_on" {
		if cycle, err := s.hasTaskDependencyCycle(ctx, d.TaskID, d.LinkedTaskID); err != nil {
			return err
		} else if cycle {
			return ErrConflict
		}
	}
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now().UTC()
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO work_task_dependency (task_id, linked_task_id, kind, created_at, created_by)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (task_id, linked_task_id, kind) DO NOTHING`,
		d.TaskID, d.LinkedTaskID, d.Kind, d.CreatedAt, d.CreatedBy)
	return err
}

// hasTaskDependencyCycle reports whether adding task→linked (in an ordering
// kind) closes a cycle: true when linked already reaches task via ordering
// edges. self=true (task==linked) is handled by the caller.
func (s *Store) hasTaskDependencyCycle(ctx context.Context, taskID, linkedID string) (bool, error) {
	// Собираем все упорядочивающие рёбра один раз и обходим в памяти — граф
	// задач ограничен, полный BFS в SQL был бы дороже и сложнее в отладке.
	rows, err := s.pool.Query(ctx,
		`SELECT task_id, linked_task_id FROM work_task_dependency WHERE kind IN ('blocks','depends_on')`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	adj := map[string][]string{}
	for rows.Next() {
		var from, to string
		if err := rows.Scan(&from, &to); err != nil {
			return false, err
		}
		adj[from] = append(adj[from], to)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	// Направление зависимости: edges уже нормализованы к task → linked
	// (blocks) либо являются семантически тем же упорядочиванием в обратной
	// записи (depends_on = linked blocks task), поэтому обход от linked
	// покрывает оба вида: ищем путь linked → … → task.
	visited := map[string]bool{}
	queue := []string{linkedID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == taskID {
			return true, nil
		}
		if visited[cur] {
			continue
		}
		visited[cur] = true
		queue = append(queue, adj[cur]...)
	}
	return false, nil
}

// RemoveWorkTaskDependency drops one dependency row.
func (s *Store) RemoveWorkTaskDependency(ctx context.Context, taskID, linkedTaskID, kind string) error {
	q := `DELETE FROM work_task_dependency WHERE task_id = $1 AND linked_task_id = $2`
	args := []any{taskID, linkedTaskID}
	if kind != "" {
		args = append(args, NormalizeDependencyKind(kind))
		q += ` AND kind = $3`
	}
	tag, err := s.pool.Exec(ctx, q, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RecordWorkTaskEvent appends one history entry (§8) and mirrors it into the
// unified Team OS activity feed (docs/team-os.md §10) with the task's context
// (workspace/goal). The mirror is best-effort: the per-task history stays the
// source of truth, a feed failure never fails the write.
func (s *Store) RecordWorkTaskEvent(ctx context.Context, e *WorkTaskEvent) error {
	if e.Payload == nil {
		e.Payload = json.RawMessage(`{}`)
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	if err := s.pool.QueryRow(ctx,
		`INSERT INTO work_task_event (task_id, actor, kind, payload, created_at)
		 VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		e.TaskID, e.Actor, e.Kind, []byte(e.Payload), e.CreatedAt).Scan(&e.ID); err != nil {
		return err
	}
	s.mirrorTaskEventToActivity(ctx, e)
	return nil
}

// ListWorkTaskEvents returns the newest-first history of one task.
func (s *Store) ListWorkTaskEvents(ctx context.Context, taskID string, limit int) ([]WorkTaskEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, task_id, actor, kind, payload, created_at
		 FROM work_task_event WHERE task_id = $1 ORDER BY created_at DESC, id DESC LIMIT $2`,
		taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkTaskEvent{}
	for rows.Next() {
		var e WorkTaskEvent
		if err := rows.Scan(&e.ID, &e.TaskID, &e.Actor, &e.Kind, &e.Payload, &e.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, rows.Err()
}

// ListWorkTaskTags returns the distinct tag catalog over the viewer's visible
// tasks with usage counts — same shape and ordering as the artifact tag
// catalog (docs/artifact-registry.md): the filter dropdown's options,
// most-used first.
func (s *Store) ListWorkTaskTags(ctx context.Context, userID string) ([]ArtifactTagCount, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT tag, count(*) AS uses FROM (
			SELECT unnest(t.tags) AS tag FROM work_task t
			WHERE t.owner_id = $1 OR t.created_by = $1 OR EXISTS (
				SELECT 1 FROM work_task_participant p WHERE p.task_id = t.id AND p.user_id = $1)) u
		 GROUP BY tag ORDER BY uses DESC, tag LIMIT 200`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []ArtifactTagCount
	for rows.Next() {
		var entry ArtifactTagCount
		if err := rows.Scan(&entry.Tag, &entry.Count); err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

// CreateWorkProject stores a new project (the workspace_project table — the
// same entity the agent work groups under).
func (s *Store) CreateWorkProject(ctx context.Context, p *WorkProject) error {
	now := time.Now().UTC()
	p.CreatedAt, p.UpdatedAt = now, now
	if p.Status == "" {
		p.Status = "active"
	}
	if p.Tags == nil {
		p.Tags = []string{}
	}
	p.Tags = NormalizeWorkTags(p.Tags)
	if p.ContextRefs == nil {
		p.ContextRefs = []WorkContextRef{}
	}
	if p.RelatedProjects == nil {
		p.RelatedProjects = []string{}
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_project (id, name, description, owner_id, status, tags, context_refs,
			related_projects, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		p.ID, p.Name, p.Description, p.OwnerID, p.Status,
		textArray(p.Tags), jsonbBytes(p.ContextRefs), jsonbBytes(p.RelatedProjects),
		p.CreatedAt, p.UpdatedAt)
	return err
}

// UpdateWorkProject rewrites the personal-work fields of one project.
func (s *Store) UpdateWorkProject(ctx context.Context, p *WorkProject) error {
	p.UpdatedAt = time.Now().UTC()
	p.Tags = NormalizeWorkTags(p.Tags)
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_project SET name = $2, description = $3, owner_id = $4, status = $5,
			tags = $6, context_refs = $7, related_projects = $8, archived = $9, updated_at = $10
		 WHERE id = $1`,
		p.ID, p.Name, p.Description, p.OwnerID, p.Status,
		textArray(p.Tags), jsonbBytes(p.ContextRefs), jsonbBytes(p.RelatedProjects),
		p.Archived, p.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

const workProjectColumns = `id, name, description, owner_id, status, tags, context_refs,
	related_projects, archived, created_at, updated_at`

func scanWorkProject(row pgx.Row) (*WorkProject, error) {
	var p WorkProject
	var contextRefs, related []byte
	err := row.Scan(&p.ID, &p.Name, &p.Description, &p.OwnerID, &p.Status,
		&p.Tags, &contextRefs, &related, &p.Archived, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if p.Tags == nil {
		p.Tags = []string{}
	}
	p.ContextRefs = jsonbRefs(contextRefs)
	p.RelatedProjects = jsonbStrings(related)
	return &p, nil
}

// GetWorkProject returns one project by id.
func (s *Store) GetWorkProject(ctx context.Context, id string) (*WorkProject, error) {
	p, err := scanWorkProject(s.pool.QueryRow(ctx,
		`SELECT `+workProjectColumns+` FROM workspace_project WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

// ListWorkProjects returns non-archived projects, newest first.
func (s *Store) ListWorkProjects(ctx context.Context) ([]WorkProject, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+workProjectColumns+` FROM workspace_project
		 WHERE archived = false ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkProject{}
	for rows.Next() {
		var p WorkProject
		var contextRefs, related []byte
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &p.OwnerID, &p.Status,
			&p.Tags, &contextRefs, &related, &p.Archived, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		if p.Tags == nil {
			p.Tags = []string{}
		}
		p.ContextRefs = jsonbRefs(contextRefs)
		p.RelatedProjects = jsonbStrings(related)
		result = append(result, p)
	}
	return result, rows.Err()
}

// CreateWorkInboxItem stores one incoming object awaiting a decision.
func (s *Store) CreateWorkInboxItem(ctx context.Context, item *WorkInboxItem) error {
	now := time.Now().UTC()
	item.CreatedAt, item.UpdatedAt = now, now
	if item.State == "" {
		item.State = WorkInboxProcessing
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO work_inbox_item (id, user_id, text, classification, state, source_kind,
			source_ref, source_title, group_key, proposal, applied_task_id, error, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		item.ID, item.UserID, item.Text, item.Classification, item.State, item.SourceKind,
		item.SourceRef, item.SourceTitle, item.GroupKey, item.Proposal,
		item.AppliedTaskID, item.Error, item.CreatedAt, item.UpdatedAt)
	return err
}

const workInboxColumns = `id, user_id, text, classification, state, source_kind,
	source_ref, source_title, group_key, proposal, applied_task_id, error,
	created_at, updated_at, decided_at`

func scanWorkInboxItem(row pgx.Row) (*WorkInboxItem, error) {
	var it WorkInboxItem
	err := row.Scan(&it.ID, &it.UserID, &it.Text, &it.Classification, &it.State, &it.SourceKind,
		&it.SourceRef, &it.SourceTitle, &it.GroupKey, &it.Proposal, &it.AppliedTaskID, &it.Error,
		&it.CreatedAt, &it.UpdatedAt, &it.DecidedAt)
	if err != nil {
		return nil, err
	}
	return &it, nil
}

// GetWorkInboxItem returns one inbox item by id.
func (s *Store) GetWorkInboxItem(ctx context.Context, id string) (*WorkInboxItem, error) {
	it, err := scanWorkInboxItem(s.pool.QueryRow(ctx,
		`SELECT `+workInboxColumns+` FROM work_inbox_item WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return it, err
}

// ListWorkInboxItems returns one user's inbox, newest first. state="" lists
// everything; "open" lists the undecided states.
func (s *Store) ListWorkInboxItems(ctx context.Context, userID, state string) ([]WorkInboxItem, error) {
	q := `SELECT ` + workInboxColumns + ` FROM work_inbox_item WHERE user_id = $1`
	args := []any{userID}
	switch state {
	case "", "all":
	case "open":
		q += ` AND state IN ('processing', 'proposal_ready', 'needs_clarification', 'failed', 'deferred')`
	default:
		args = append(args, state)
		q += ` AND state = $2`
	}
	q += ` ORDER BY created_at DESC`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkInboxItem{}
	for rows.Next() {
		var it WorkInboxItem
		if err := rows.Scan(&it.ID, &it.UserID, &it.Text, &it.Classification, &it.State, &it.SourceKind,
			&it.SourceRef, &it.SourceTitle, &it.GroupKey, &it.Proposal, &it.AppliedTaskID, &it.Error,
			&it.CreatedAt, &it.UpdatedAt, &it.DecidedAt); err != nil {
			return nil, err
		}
		result = append(result, it)
	}
	return result, rows.Err()
}

// UpdateWorkInboxItem rewrites one OWN inbox item (state machine included).
func (s *Store) UpdateWorkInboxItem(ctx context.Context, item *WorkInboxItem) error {
	item.UpdatedAt = time.Now().UTC()
	tag, err := s.pool.Exec(ctx,
		`UPDATE work_inbox_item SET classification = $3, state = $4, source_kind = $5,
			source_ref = $6, source_title = $7, group_key = $8, proposal = $9,
			applied_task_id = $10, error = $11, updated_at = $12, decided_at = $13
		 WHERE id = $1 AND user_id = $2`,
		item.ID, item.UserID, item.Classification, item.State, item.SourceKind,
		item.SourceRef, item.SourceTitle, item.GroupKey, item.Proposal,
		item.AppliedTaskID, item.Error, item.UpdatedAt, item.DecidedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteWorkInboxItem removes one OWN inbox item.
func (s *Store) DeleteWorkInboxItem(ctx context.Context, userID, id string) error {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM work_inbox_item WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// WorkTaskBlock is one working session of a task on the timeline (§3.2): a
// task may split into several sessions, and sessions move/resize without
// touching the task row. The task's scheduled_start/scheduled_end mirror the
// FIRST block for list display; this table is the timeline's source of truth.
type WorkTaskBlock struct {
	ID        string    `json:"id"`
	TaskID    string    `json:"task_id"` // empty for free blocks (stored as NULL)
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	Kind      string    `json:"kind"` // task | focus | buffer | meeting
	Note      string    `json:"note,omitempty"`
	CreatedBy string    `json:"created_by,omitempty"`
	// UserID is the free-block owner (blocks without a task); task blocks keep
	// scoping through the task.
	UserID    string    `json:"user_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

var workBlockKinds = map[string]bool{
	"task": true, "focus": true, "buffer": true, "meeting": true,
}

// NormalizeWorkBlockKind folds unknown values to task.
func NormalizeWorkBlockKind(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if workBlockKinds[v] {
		return v
	}
	return "task"
}

// CreateWorkTaskBlock stores one working session. The row must carry its id;
// end must be after start (the handler validates). A free block carries no
// task (task_id NULL) and scopes by user_id.
func (s *Store) CreateWorkTaskBlock(ctx context.Context, b *WorkTaskBlock) error {
	if b.CreatedAt.IsZero() {
		b.CreatedAt = time.Now().UTC()
	}
	b.Kind = NormalizeWorkBlockKind(b.Kind)
	_, err := s.pool.Exec(ctx,
		`INSERT INTO work_task_block (id, task_id, start_at, end_at, kind, note, created_by, user_id, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		b.ID, nullText(b.TaskID), b.Start, b.End, b.Kind, b.Note, b.CreatedBy, b.UserID, b.CreatedAt)
	return err
}

// nullText maps the empty string to SQL NULL.
func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ListWorkTaskBlocks returns the sessions of one task in time order.
func (s *Store) ListWorkTaskBlocks(ctx context.Context, taskID string) ([]WorkTaskBlock, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, COALESCE(task_id, '') AS task_id, start_at, end_at, kind, note, created_by, user_id, created_at
		 FROM work_task_block WHERE task_id = $1 ORDER BY start_at`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWorkBlocks(rows)
}

// ListWorkTaskBlocksBetween returns the sessions overlapping a time window
// (the timeline/load reads one day or week per query).
func (s *Store) ListWorkTaskBlocksBetween(ctx context.Context, start, end time.Time) ([]WorkTaskBlock, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, COALESCE(task_id, '') AS task_id, start_at, end_at, kind, note, created_by, user_id, created_at
		 FROM work_task_block WHERE start_at < $2 AND end_at > $1 ORDER BY start_at`, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWorkBlocks(rows)
}

func scanWorkBlocks(rows pgx.Rows) ([]WorkTaskBlock, error) {
	result := []WorkTaskBlock{}
	for rows.Next() {
		var b WorkTaskBlock
		if err := rows.Scan(&b.ID, &b.TaskID, &b.Start, &b.End, &b.Kind, &b.Note, &b.CreatedBy, &b.UserID, &b.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, b)
	}
	return result, rows.Err()
}

// UpdateWorkTaskBlock moves/resizes/retypes one session.
func (s *Store) UpdateWorkTaskBlock(ctx context.Context, b *WorkTaskBlock) error {
	b.Kind = NormalizeWorkBlockKind(b.Kind)
	tag, err := s.pool.Exec(ctx,
		`UPDATE work_task_block SET start_at = $2, end_at = $3, kind = $4, note = $5 WHERE id = $1`,
		b.ID, b.Start, b.End, b.Kind, b.Note)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteWorkTaskBlock removes one session.
func (s *Store) DeleteWorkTaskBlock(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM work_task_block WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteWorkTaskBlocks removes all sessions of one task (task deletion).
func (s *Store) DeleteWorkTaskBlocks(ctx context.Context, taskID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM work_task_block WHERE task_id = $1`, taskID)
	return err
}
