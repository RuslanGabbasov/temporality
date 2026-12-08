package workspace

// Team OS storage (docs/team-os.md §17, этапы 2–7) on top of the Personal
// Work OS tables: goals, stages, discussions, the unified activity feed,
// budget limits, the workspace member roster and the task↔artifact links.
//
// Source-of-truth rules (spec §2.2/§5.3): the saga journal stays the source
// of execution state — work_goal owns the goal metadata and its progress
// definition and links to the saga via saga_id. Mutable user entities
// (goals, stages, discussions, budgets, members) are transactional CRUD per
// spec §2.3; the activity feed is an append-only projection written by the
// same server paths that mutate the objects.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Goal lifecycle (§5.2). achieved/missed/cancelled may reopen to active —
// a missed deadline goal gets re-planned, not resurrected from nothing.
const (
	GoalStatusDraft     = "draft"
	GoalStatusActive    = "active"
	GoalStatusPaused    = "paused"
	GoalStatusAchieved  = "achieved"
	GoalStatusMissed    = "missed"
	GoalStatusCancelled = "cancelled"
)

var goalStatuses = map[string]bool{
	GoalStatusDraft: true, GoalStatusActive: true, GoalStatusPaused: true,
	GoalStatusAchieved: true, GoalStatusMissed: true, GoalStatusCancelled: true,
}

// goalTransitions is the formal state machine of §5.3 («смену состояния»).
var goalTransitions = map[string][]string{
	GoalStatusDraft:     {GoalStatusActive, GoalStatusCancelled},
	GoalStatusActive:    {GoalStatusPaused, GoalStatusAchieved, GoalStatusMissed, GoalStatusCancelled},
	GoalStatusPaused:    {GoalStatusActive, GoalStatusCancelled},
	GoalStatusAchieved:  {GoalStatusActive},
	GoalStatusMissed:    {GoalStatusActive},
	GoalStatusCancelled: {GoalStatusActive},
}

// Progress sources (§5.2: «Способ вычисления должен быть определён для
// каждого типа Goal»).
const (
	GoalProgressCriteria = "criteria"
	GoalProgressTasks    = "tasks"
	GoalProgressManual   = "manual"
)

var goalProgressKinds = map[string]bool{
	GoalProgressCriteria: true, GoalProgressTasks: true, GoalProgressManual: true,
}

func NormalizeGoalStatus(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if goalStatuses[v] {
		return v
	}
	return GoalStatusDraft
}

// GoalStatusTransition reports whether status → to is a legal move.
func GoalStatusTransition(status, to string) bool {
	status, to = NormalizeGoalStatus(status), NormalizeGoalStatus(to)
	if status == to {
		return false
	}
	for _, next := range goalTransitions[status] {
		if next == to {
			return true
		}
	}
	return false
}

func NormalizeGoalProgressKind(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if goalProgressKinds[v] {
		return v
	}
	return GoalProgressCriteria
}

// WorkGoalCriterion is one measurable achievement criterion (§5.2). kind:
// checkbox (done/undone), count (current/target), percent (current 0–100).
// Weight balances the criteria share (default 1).
type WorkGoalCriterion struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Kind    string   `json:"kind"`
	Target  *float64 `json:"target,omitempty"`
	Current *float64 `json:"current,omitempty"`
	Done    bool     `json:"done,omitempty"`
	Weight  *float64 `json:"weight,omitempty"`
}

func (c WorkGoalCriterion) weight() float64 {
	if c.Weight != nil && *c.Weight > 0 && !math.IsInf(*c.Weight, 0) {
		return *c.Weight
	}
	return 1
}

// criterionShare folds one criterion to 0..1. Unknown shapes contribute 0 —
// progress never invents completion.
func (c WorkGoalCriterion) criterionShare() float64 {
	switch c.Kind {
	case "checkbox":
		if c.Done {
			return 1
		}
	case "count":
		if c.Target != nil && *c.Target > 0 {
			current := 0.0
			if c.Current != nil {
				current = *c.Current
			}
			return math.Min(math.Max(current / *c.Target, 0), 1)
		}
	case "percent":
		if c.Target != nil && *c.Target > 0 {
			current := 0.0
			if c.Current != nil {
				current = *c.Current
			}
			return math.Min(math.Max(current / *c.Target, 0), 1)
		}
		if c.Current != nil {
			return math.Min(math.Max(*c.Current/100, 0), 1)
		}
	}
	return 0
}

// ComputeGoalProgress is the single server-side progress definition (§5.2:
// no arbitrary percents without a formal source). nil = not computable —
// the client shows «—», never a made-up number.
func ComputeGoalProgress(kind string, criteria []WorkGoalCriterion, stored *float64, tasksDone, tasksTotal int) *float64 {
	switch NormalizeGoalProgressKind(kind) {
	case GoalProgressTasks:
		if tasksTotal <= 0 {
			return nil
		}
		v := float64(tasksDone) / float64(tasksTotal)
		return &v
	case GoalProgressManual:
		if stored == nil {
			return nil
		}
		v := math.Min(math.Max(*stored, 0), 1)
		return &v
	default: // criteria
		if len(criteria) == 0 {
			return nil
		}
		total, sum := 0.0, 0.0
		for _, c := range criteria {
			total += c.weight()
			sum += c.weight() * c.criterionShare()
		}
		if total == 0 {
			return nil
		}
		v := sum / total
		return &v
	}
}

// NormalizeGoalCriteria validates the criterion list: titles required, kinds
// known, count/percent criteria need a positive target. Returns an error
// message the handler maps to 422.
func NormalizeGoalCriteria(raw []WorkGoalCriterion) ([]WorkGoalCriterion, error) {
	out := make([]WorkGoalCriterion, 0, len(raw))
	seen := map[string]bool{}
	for _, c := range raw {
		c.Title = strings.TrimSpace(c.Title)
		if c.Title == "" {
			return nil, errors.New("criterion title is required")
		}
		switch c.Kind {
		case "checkbox":
		case "count", "percent":
			if c.Target == nil || *c.Target <= 0 {
				return nil, errors.New("criterion of kind " + c.Kind + " requires a positive target")
			}
		default:
			return nil, errors.New("criterion kind must be checkbox, count or percent")
		}
		if c.ID == "" {
			c.ID = fmt.Sprintf("c-%d", len(out)+1)
		}
		if seen[c.ID] {
			return nil, errors.New("criterion ids must be unique")
		}
		seen[c.ID] = true
		out = append(out, c)
	}
	return out, nil
}

// WorkGoal is the Team OS goal (§5): the metadata source of truth; saga_id
// links the execution view (the saga journal stays the kernel's business).
type WorkGoal struct {
	ID          string               `json:"id"`
	ProjectID   string               `json:"project_id"`
	ParentGoalID string              `json:"parent_goal_id,omitempty"`
	SagaID      string               `json:"saga_id,omitempty"`
	Title       string               `json:"title"`
	Description string               `json:"description"`
	OwnerID     string               `json:"owner_id"`
	OwnerName   string               `json:"owner_name,omitempty"` // filled by handlers
	Status      string               `json:"status"`
	Priority    string               `json:"priority"`
	DueAt       *time.Time           `json:"due_at"`
	ProgressKind string              `json:"progress_kind"`
	Progress    *float64             `json:"progress,omitempty"` // stored value (manual) / last computed
	Criteria    []WorkGoalCriterion  `json:"criteria"`
	CreatedBy   string               `json:"created_by,omitempty"`
	Archived    bool                 `json:"archived"`
	CreatedAt   time.Time            `json:"created_at"`
	UpdatedAt   time.Time            `json:"updated_at"`
}

const workGoalColumns = `id, project_id, parent_goal_id, saga_id, title, description, owner_id,
	status, priority, due_at, progress_kind, progress, criteria, created_by, archived, created_at, updated_at`

func scanWorkGoal(row pgx.Row) (*WorkGoal, error) {
	var g WorkGoal
	var criteria []byte
	err := row.Scan(&g.ID, &g.ProjectID, &g.ParentGoalID, &g.SagaID, &g.Title, &g.Description,
		&g.OwnerID, &g.Status, &g.Priority, &g.DueAt, &g.ProgressKind, &g.Progress,
		&criteria, &g.CreatedBy, &g.Archived, &g.CreatedAt, &g.UpdatedAt)
	if err != nil {
		return nil, err
	}
	g.Status = NormalizeGoalStatus(g.Status)
	g.Priority = NormalizeWorkPriority(g.Priority)
	g.ProgressKind = NormalizeGoalProgressKind(g.ProgressKind)
	g.Criteria = []WorkGoalCriterion{}
	jsonbStruct(criteria, &g.Criteria)
	if g.Criteria == nil {
		g.Criteria = []WorkGoalCriterion{}
	}
	return &g, nil
}

// WorkGoalFilter scopes goal lists.
type WorkGoalFilter struct {
	ProjectID       string
	OwnerID         string
	SagaID          string
	Statuses        []string
	IncludeArchived bool
	Limit           int
	Offset          int
}

func (f WorkGoalFilter) where() (string, []any) {
	args := []any{}
	clauses := []string{}
	if f.ProjectID != "" {
		args = append(args, f.ProjectID)
		clauses = append(clauses, `project_id = $`+itoa(len(args)))
	}
	if f.OwnerID != "" {
		args = append(args, f.OwnerID)
		clauses = append(clauses, `owner_id = $`+itoa(len(args)))
	}
	if f.SagaID != "" {
		args = append(args, f.SagaID)
		clauses = append(clauses, `saga_id = $`+itoa(len(args)))
	}
	if len(f.Statuses) > 0 {
		parts := make([]string, 0, len(f.Statuses))
		for _, st := range f.Statuses {
			args = append(args, NormalizeGoalStatus(st))
			parts = append(parts, "$"+itoa(len(args)))
		}
		clauses = append(clauses, `status IN (`+strings.Join(parts, ", ")+`)`)
	}
	if !f.IncludeArchived {
		clauses = append(clauses, `archived = FALSE`)
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func (s *Store) CreateWorkGoal(ctx context.Context, g *WorkGoal) error {
	now := time.Now().UTC()
	g.CreatedAt, g.UpdatedAt = now, now
	g.Status = NormalizeGoalStatus(g.Status)
	g.Priority = NormalizeWorkPriority(g.Priority)
	g.ProgressKind = NormalizeGoalProgressKind(g.ProgressKind)
	if g.Criteria == nil {
		g.Criteria = []WorkGoalCriterion{}
	}
	if g.Progress == nil && g.ProgressKind == GoalProgressManual {
		zero := 0.0
		g.Progress = &zero
	}
	criteria, err := json.Marshal(g.Criteria)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx,
		`INSERT INTO work_goal (id, project_id, parent_goal_id, saga_id, title, description, owner_id,
			status, priority, due_at, progress_kind, progress, criteria, created_by, archived, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)`,
		g.ID, g.ProjectID, g.ParentGoalID, g.SagaID, g.Title, g.Description, g.OwnerID,
		g.Status, g.Priority, g.DueAt, g.ProgressKind, g.Progress, criteria, g.CreatedBy,
		g.Archived, g.CreatedAt, g.UpdatedAt)
	return err
}

func (s *Store) GetWorkGoal(ctx context.Context, id string) (*WorkGoal, error) {
	g, err := scanWorkGoal(s.pool.QueryRow(ctx,
		`SELECT `+workGoalColumns+` FROM work_goal WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return g, err
}

// UpdateWorkGoal rewrites one goal (read-modify-write by the handler).
func (s *Store) UpdateWorkGoal(ctx context.Context, g *WorkGoal) error {
	g.UpdatedAt = time.Now().UTC()
	g.Status = NormalizeGoalStatus(g.Status)
	g.Priority = NormalizeWorkPriority(g.Priority)
	g.ProgressKind = NormalizeGoalProgressKind(g.ProgressKind)
	if g.Criteria == nil {
		g.Criteria = []WorkGoalCriterion{}
	}
	criteria, err := json.Marshal(g.Criteria)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE work_goal SET project_id=$2, parent_goal_id=$3, saga_id=$4, title=$5, description=$6,
			owner_id=$7, status=$8, priority=$9, due_at=$10, progress_kind=$11, progress=$12,
			criteria=$13, archived=$14, updated_at=$15
		 WHERE id=$1`,
		g.ID, g.ProjectID, g.ParentGoalID, g.SagaID, g.Title, g.Description, g.OwnerID,
		g.Status, g.Priority, g.DueAt, g.ProgressKind, g.Progress, criteria,
		g.Archived, g.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ListWorkGoals(ctx context.Context, f WorkGoalFilter) ([]WorkGoal, error) {
	where, args := f.where()
	q := `SELECT ` + workGoalColumns + ` FROM work_goal` + where + ` ORDER BY created_at DESC, id DESC`
	if f.Limit > 0 {
		q += ` LIMIT ` + itoa(f.Limit)
		if f.Offset > 0 {
			q += ` OFFSET ` + itoa(f.Offset)
		}
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkGoal{}
	for rows.Next() {
		g, err := scanWorkGoal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

// WorkGoalTaskStats counts a goal's tasks for the tasks progress source.
// Cancelled tasks leave both the numerator and the denominator.
func (s *Store) WorkGoalTaskStats(ctx context.Context, goalID string) (done, total int, err error) {
	err = s.pool.QueryRow(ctx,
		`SELECT COUNT(*) FILTER (WHERE status = 'done'),
			COUNT(*) FILTER (WHERE status <> 'cancelled' AND status <> 'archived')
		 FROM work_task WHERE goal_id = $1`, goalID).Scan(&done, &total)
	return done, total, err
}

// ---------------------------------------------------------------------------
// Stages (§8)
// ---------------------------------------------------------------------------

const (
	StageStatusPlanned  = "planned"
	StageStatusActive   = "active"
	StageStatusDone     = "completed"
	StageStatusSkipped  = "skipped"
)

var stageStatuses = map[string]bool{
	StageStatusPlanned: true, StageStatusActive: true, StageStatusDone: true, StageStatusSkipped: true,
}

var stageTransitions = map[string][]string{
	StageStatusPlanned: {StageStatusActive, StageStatusSkipped},
	StageStatusActive:  {StageStatusDone, StageStatusSkipped, StageStatusPlanned},
	StageStatusDone:    {StageStatusActive},
	StageStatusSkipped: {StageStatusActive, StageStatusPlanned},
}

func NormalizeStageStatus(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if stageStatuses[v] {
		return v
	}
	return StageStatusPlanned
}

func StageStatusTransition(status, to string) bool {
	status, to = NormalizeStageStatus(status), NormalizeStageStatus(to)
	if status == to {
		return false
	}
	for _, next := range stageTransitions[status] {
		if next == to {
			return true
		}
	}
	return false
}

// WorkStage is one ordered phase of a workspace or goal (§8). Stages are
// optional: a workspace without stages is not an incomplete workspace.
type WorkStage struct {
	ID           string    `json:"id"`
	ProjectID    string    `json:"workspace_id"`
	GoalID       string    `json:"goal_id,omitempty"`
	Title        string    `json:"title"`
	Description  string    `json:"description"`
	Position     int       `json:"position"`
	Status       string    `json:"status"`
	EntryCriteria []string `json:"entry_criteria"`
	ExitCriteria  []string `json:"exit_criteria"`
	StartsAt     *time.Time `json:"starts_at"`
	EndsAt       *time.Time `json:"ends_at"`
	CreatedBy    string    `json:"created_by,omitempty"`
	Archived     bool      `json:"archived"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

const workStageColumns = `id, project_id, goal_id, title, description, position, status,
	entry_criteria, exit_criteria, starts_at, ends_at, created_by, archived, created_at, updated_at`

func scanWorkStage(row pgx.Row) (*WorkStage, error) {
	var st WorkStage
	var entry, exit []byte
	err := row.Scan(&st.ID, &st.ProjectID, &st.GoalID, &st.Title, &st.Description, &st.Position,
		&st.Status, &entry, &exit, &st.StartsAt, &st.EndsAt, &st.CreatedBy, &st.Archived,
		&st.CreatedAt, &st.UpdatedAt)
	if err != nil {
		return nil, err
	}
	st.Status = NormalizeStageStatus(st.Status)
	st.EntryCriteria = jsonbStrings(entry)
	st.ExitCriteria = jsonbStrings(exit)
	return &st, nil
}

func (s *Store) CreateWorkStage(ctx context.Context, st *WorkStage) error {
	now := time.Now().UTC()
	st.CreatedAt, st.UpdatedAt = now, now
	st.Status = NormalizeStageStatus(st.Status)
	st.EntryCriteria = NormalizeWorkTags(st.EntryCriteria)
	st.ExitCriteria = NormalizeWorkTags(st.ExitCriteria)
	return s.pool.QueryRow(ctx,
		`INSERT INTO work_stage (id, project_id, goal_id, title, description, position, status,
			entry_criteria, exit_criteria, starts_at, ends_at, created_by, archived, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) RETURNING created_at, updated_at`,
		st.ID, st.ProjectID, st.GoalID, st.Title, st.Description, st.Position, st.Status,
		jsonbBytes(st.EntryCriteria), jsonbBytes(st.ExitCriteria), st.StartsAt, st.EndsAt,
		st.CreatedBy, st.Archived, st.CreatedAt, st.UpdatedAt).Scan(&st.CreatedAt, &st.UpdatedAt)
}

func (s *Store) GetWorkStage(ctx context.Context, id string) (*WorkStage, error) {
	st, err := scanWorkStage(s.pool.QueryRow(ctx,
		`SELECT `+workStageColumns+` FROM work_stage WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return st, err
}

func (s *Store) UpdateWorkStage(ctx context.Context, st *WorkStage) error {
	st.UpdatedAt = time.Now().UTC()
	st.Status = NormalizeStageStatus(st.Status)
	st.EntryCriteria = NormalizeWorkTags(st.EntryCriteria)
	st.ExitCriteria = NormalizeWorkTags(st.ExitCriteria)
	tag, err := s.pool.Exec(ctx,
		`UPDATE work_stage SET project_id=$2, goal_id=$3, title=$4, description=$5, position=$6,
			status=$7, entry_criteria=$8, exit_criteria=$9, starts_at=$10, ends_at=$11,
			archived=$12, updated_at=$13
		 WHERE id=$1`,
		st.ID, st.ProjectID, st.GoalID, st.Title, st.Description, st.Position, st.Status,
		jsonbBytes(st.EntryCriteria), jsonbBytes(st.ExitCriteria), st.StartsAt, st.EndsAt,
		st.Archived, st.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ListWorkStages(ctx context.Context, projectID string, includeArchived bool) ([]WorkStage, error) {
	q := `SELECT ` + workStageColumns + ` FROM work_stage WHERE project_id = $1`
	if !includeArchived {
		q += ` AND archived = FALSE`
	}
	q += ` ORDER BY position, created_at`
	rows, err := s.pool.Query(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkStage{}
	for rows.Next() {
		st, err := scanWorkStage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *st)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Workspace members (§4.2)
// ---------------------------------------------------------------------------

var workMemberRoles = map[string]bool{"admin": true, "member": true, "viewer": true}

func NormalizeMemberRole(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if workMemberRoles[v] {
		return v
	}
	return "member"
}

type WorkProjectMember struct {
	ProjectID   string    `json:"workspace_id"`
	UserID      string    `json:"user_id"`
	Role        string    `json:"role"`
	DisplayName string    `json:"display_name,omitempty"` // filled by handlers
	CreatedAt   time.Time `json:"created_at"`
	CreatedBy   string    `json:"created_by,omitempty"`
}

func (s *Store) AddWorkProjectMember(ctx context.Context, m *WorkProjectMember) error {
	m.Role = NormalizeMemberRole(m.Role)
	if m.ProjectID == "" || m.UserID == "" {
		return errors.New("workspace member requires project_id and user_id")
	}
	return s.pool.QueryRow(ctx,
		`INSERT INTO work_project_member (project_id, user_id, role, created_by)
		 VALUES ($1,$2,$3,$4) ON CONFLICT (project_id, user_id)
		 DO UPDATE SET role = EXCLUDED.role RETURNING created_at`,
		m.ProjectID, m.UserID, m.Role, m.CreatedBy).Scan(&m.CreatedAt)
}

func (s *Store) RemoveWorkProjectMember(ctx context.Context, projectID, userID string) error {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM work_project_member WHERE project_id=$1 AND user_id=$2`, projectID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ListWorkProjectMembers(ctx context.Context, projectID string) ([]WorkProjectMember, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT project_id, user_id, role, created_at, created_by
		 FROM work_project_member WHERE project_id=$1 ORDER BY created_at`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkProjectMember{}
	for rows.Next() {
		var m WorkProjectMember
		if err := rows.Scan(&m.ProjectID, &m.UserID, &m.Role, &m.CreatedAt, &m.CreatedBy); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// IsWorkProjectMember — membership probe for access checks (§15).
func (s *Store) IsWorkProjectMember(ctx context.Context, projectID, userID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM work_project_member WHERE project_id=$1 AND user_id=$2)`,
		projectID, userID).Scan(&ok)
	return ok, err
}

// ---------------------------------------------------------------------------
// Discussions (§9)
// ---------------------------------------------------------------------------

const (
	DiscussionOpen   = "open"
	DiscussionClosed = "closed"
)

// WorkDiscussion is one subject thread bound to workspace objects (§9.2).
// Deliberately not a messenger: threads live next to the object they discuss
// and close when the question resolves.
type WorkDiscussion struct {
	ID          string     `json:"id"`
	ProjectID   string     `json:"workspace_id,omitempty"`
	GoalID      string     `json:"goal_id,omitempty"`
	TaskID      string     `json:"task_id,omitempty"`
	ArtifactID  string     `json:"artifact_id,omitempty"`
	Title       string     `json:"title"`
	State       string     `json:"state"`
	CreatedBy   string     `json:"created_by"`
	MessageCount int       `json:"message_count,omitempty"` // filled by handlers
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	ClosedAt    *time.Time `json:"closed_at,omitempty"`
}

type WorkDiscussionMessage struct {
	ID           int64     `json:"id"`
	DiscussionID string    `json:"discussion_id"`
	AuthorID     string    `json:"author_id"`
	AuthorKind   string    `json:"author_kind"` // human | agent
	Body         string    `json:"body"`
	CreatedAt    time.Time `json:"created_at"`
}

const workDiscussionColumns = `id, project_id, goal_id, task_id, artifact_id, title, state,
	created_by, created_at, updated_at, closed_at`

func scanWorkDiscussion(row pgx.Row) (*WorkDiscussion, error) {
	var d WorkDiscussion
	err := row.Scan(&d.ID, &d.ProjectID, &d.GoalID, &d.TaskID, &d.ArtifactID, &d.Title,
		&d.State, &d.CreatedBy, &d.CreatedAt, &d.UpdatedAt, &d.ClosedAt)
	if err != nil {
		return nil, err
	}
	if d.State != DiscussionClosed {
		d.State = DiscussionOpen
	}
	return &d, nil
}

type WorkDiscussionFilter struct {
	ProjectID  string
	GoalID     string
	TaskID     string
	ArtifactID string
	State      string // '' | open | closed
	Limit      int
	Offset     int
}

func (f WorkDiscussionFilter) where() (string, []any) {
	args := []any{}
	clauses := []string{}
	if f.ProjectID != "" {
		args = append(args, f.ProjectID)
		clauses = append(clauses, `project_id = $`+itoa(len(args)))
	}
	if f.GoalID != "" {
		args = append(args, f.GoalID)
		clauses = append(clauses, `goal_id = $`+itoa(len(args)))
	}
	if f.TaskID != "" {
		args = append(args, f.TaskID)
		clauses = append(clauses, `task_id = $`+itoa(len(args)))
	}
	if f.ArtifactID != "" {
		args = append(args, f.ArtifactID)
		clauses = append(clauses, `artifact_id = $`+itoa(len(args)))
	}
	if f.State != "" {
		args = append(args, f.State)
		clauses = append(clauses, `state = $`+itoa(len(args)))
	}
	if len(clauses) == 0 {
		return " WHERE project_id <> ''", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func (s *Store) CreateWorkDiscussion(ctx context.Context, d *WorkDiscussion) error {
	now := time.Now().UTC()
	d.CreatedAt, d.UpdatedAt = now, now
	d.State = DiscussionOpen
	return s.pool.QueryRow(ctx,
		`INSERT INTO work_discussion (id, project_id, goal_id, task_id, artifact_id, title, state, created_by, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING created_at, updated_at`,
		d.ID, d.ProjectID, d.GoalID, d.TaskID, d.ArtifactID, d.Title, d.State,
		d.CreatedBy, d.CreatedAt, d.UpdatedAt).Scan(&d.CreatedAt, &d.UpdatedAt)
}

func (s *Store) GetWorkDiscussion(ctx context.Context, id string) (*WorkDiscussion, error) {
	d, err := scanWorkDiscussion(s.pool.QueryRow(ctx,
		`SELECT `+workDiscussionColumns+` FROM work_discussion WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

// UpdateWorkDiscussion flips discussion state/touches metadata.
func (s *Store) UpdateWorkDiscussion(ctx context.Context, d *WorkDiscussion) error {
	now := time.Now().UTC()
	d.UpdatedAt = now
	if d.State != DiscussionClosed {
		d.State = DiscussionOpen
		d.ClosedAt = nil
	} else if d.ClosedAt == nil {
		d.ClosedAt = &now
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE work_discussion SET title=$2, state=$3, closed_at=$4, updated_at=$5 WHERE id=$1`,
		d.ID, d.Title, d.State, d.ClosedAt, d.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ListWorkDiscussions(ctx context.Context, f WorkDiscussionFilter) ([]WorkDiscussion, error) {
	where, args := f.where()
	q := `SELECT ` + workDiscussionColumns + ` FROM work_discussion` + where +
		` ORDER BY updated_at DESC, id DESC`
	if f.Limit > 0 {
		q += ` LIMIT ` + itoa(f.Limit)
		if f.Offset > 0 {
			q += ` OFFSET ` + itoa(f.Offset)
		}
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkDiscussion{}
	for rows.Next() {
		d, err := scanWorkDiscussion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

func (s *Store) CreateWorkDiscussionMessage(ctx context.Context, m *WorkDiscussionMessage) error {
	if strings.TrimSpace(m.Body) == "" {
		return errors.New("message body is required")
	}
	if m.AuthorKind != "agent" {
		m.AuthorKind = "human"
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	return s.pool.QueryRow(ctx,
		`INSERT INTO work_discussion_message (discussion_id, author_id, author_kind, body, created_at)
		 VALUES ($1,$2,$3,$4,$5) RETURNING id, created_at`,
		m.DiscussionID, m.AuthorID, m.AuthorKind, m.Body, m.CreatedAt).Scan(&m.ID, &m.CreatedAt)
}

// ListWorkDiscussionMessages returns newest-first messages before beforeID
// (0 = from the top) — the thread page cursor.
func (s *Store) ListWorkDiscussionMessages(ctx context.Context, discussionID string, limit int, beforeID int64) ([]WorkDiscussionMessage, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT id, discussion_id, author_id, author_kind, body, created_at
		 FROM work_discussion_message WHERE discussion_id = $1`
	args := []any{discussionID}
	if beforeID > 0 {
		q += ` AND id < $2`
		args = append(args, beforeID)
	}
	q += ` ORDER BY id DESC LIMIT ` + itoa(limit)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkDiscussionMessage{}
	for rows.Next() {
		var m WorkDiscussionMessage
		if err := rows.Scan(&m.ID, &m.DiscussionID, &m.AuthorID, &m.AuthorKind, &m.Body, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) CountWorkDiscussionMessages(ctx context.Context, discussionID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM work_discussion_message WHERE discussion_id = $1`, discussionID).Scan(&n)
	return n, err
}

// ---------------------------------------------------------------------------
// Activity (§10)
// ---------------------------------------------------------------------------

// WorkActivity is one entry of the unified Team OS chronology (§10.3). It
// carries the actor, the object and the workspace context — never full
// documents (payload stays a small detail map).
type WorkActivity struct {
	ID           int64           `json:"id"`
	Kind         string          `json:"kind"`
	Actor        string          `json:"actor"`
	ActorKind    string          `json:"actor_kind"`
	ProjectID    string          `json:"workspace_id,omitempty"`
	GoalID       string          `json:"goal_id,omitempty"`
	TaskID       string          `json:"task_id,omitempty"`
	ArtifactID   string          `json:"artifact_id,omitempty"`
	DiscussionID string          `json:"discussion_id,omitempty"`
	RunID        string          `json:"run_id,omitempty"`
	Summary      string          `json:"summary"`
	Payload      json.RawMessage `json:"payload,omitempty"`
	CreatedAt    time.Time       `json:"occurred_at"`
}

type WorkActivityFilter struct {
	ProjectID  string
	GoalID     string
	TaskID     string
	Kinds      []string
	Actor      string
	From       *time.Time
	To         *time.Time
	BeforeID   int64 // cursor: strictly older than this id
	SinceID    int64 // incremental sync: strictly newer than this id (ascending)
	Limit      int
}

func (f WorkActivityFilter) where() (string, []any) {
	args := []any{}
	clauses := []string{}
	// An empty filter would scan the whole table; require at least one scope.
	scoped := false
	if f.ProjectID != "" {
		args = append(args, f.ProjectID)
		clauses = append(clauses, `project_id = $`+itoa(len(args)))
		scoped = true
	}
	if f.GoalID != "" {
		args = append(args, f.GoalID)
		clauses = append(clauses, `goal_id = $`+itoa(len(args)))
		scoped = true
	}
	if f.TaskID != "" {
		args = append(args, f.TaskID)
		clauses = append(clauses, `task_id = $`+itoa(len(args)))
		scoped = true
	}
	if f.Actor != "" {
		args = append(args, f.Actor)
		clauses = append(clauses, `actor = $`+itoa(len(args)))
	}
	if len(f.Kinds) > 0 {
		parts := make([]string, 0, len(f.Kinds))
		for _, k := range f.Kinds {
			args = append(args, strings.TrimSpace(k))
			parts = append(parts, "$"+itoa(len(args)))
		}
		clauses = append(clauses, `kind IN (`+strings.Join(parts, ", ")+`)`)
	}
	if f.From != nil {
		args = append(args, *f.From)
		clauses = append(clauses, `created_at >= $`+itoa(len(args)))
	}
	if f.To != nil {
		args = append(args, *f.To)
		clauses = append(clauses, `created_at <= $`+itoa(len(args)))
	}
	if f.BeforeID > 0 {
		args = append(args, f.BeforeID)
		clauses = append(clauses, `id < $`+itoa(len(args)))
		scoped = true
	}
	if f.SinceID > 0 {
		args = append(args, f.SinceID)
		clauses = append(clauses, `id > $`+itoa(len(args)))
		scoped = true
	}
	if !scoped {
		return " WHERE FALSE", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// RecordWorkActivity appends one feed entry.
func (s *Store) RecordWorkActivity(ctx context.Context, a *WorkActivity) error {
	if a.Kind == "" {
		return errors.New("activity kind is required")
	}
	if a.ActorKind != "agent" && a.ActorKind != "system" {
		a.ActorKind = "human"
	}
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}
	if len(a.Payload) == 0 {
		a.Payload = json.RawMessage(`{}`)
	}
	return s.pool.QueryRow(ctx,
		`INSERT INTO work_activity (kind, actor, actor_kind, project_id, goal_id, task_id,
			artifact_id, discussion_id, run_id, summary, payload, created_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING id`,
		a.Kind, a.Actor, a.ActorKind, a.ProjectID, a.GoalID, a.TaskID,
		a.ArtifactID, a.DiscussionID, a.RunID, a.Summary, []byte(a.Payload), a.CreatedAt).Scan(&a.ID)
}

// ListWorkActivity returns a feed page. Default: newest first with BeforeID
// as the pagination cursor; SinceID flips to ascending incremental mode.
// nextCursor carries the id the client passes back as cursor (0 = end).
func (s *Store) ListWorkActivity(ctx context.Context, f WorkActivityFilter) ([]WorkActivity, int64, error) {
	where, args := f.where()
	order := ` ORDER BY id DESC`
	if f.SinceID > 0 {
		order = ` ORDER BY id ASC`
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT id, kind, actor, actor_kind, project_id, goal_id, task_id, artifact_id,
			discussion_id, run_id, summary, payload, created_at
		 FROM work_activity` + where + order + ` LIMIT ` + itoa(limit+1)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []WorkActivity{}
	for rows.Next() {
		var a WorkActivity
		if err := rows.Scan(&a.ID, &a.Kind, &a.Actor, &a.ActorKind, &a.ProjectID, &a.GoalID,
			&a.TaskID, &a.ArtifactID, &a.DiscussionID, &a.RunID, &a.Summary, &a.Payload, &a.CreatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	var next int64
	if len(out) > limit {
		out = out[:limit]
		if f.SinceID > 0 {
			next = out[len(out)-1].ID // last of the ascending page
		} else {
			next = out[len(out)-1].ID // oldest of the descending page
		}
	}
	return out, next, nil
}

// ParseActivityCursor decodes the opaque `cursor` query param.
func ParseActivityCursor(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 0 {
		return 0
	}
	return id
}

// mirrorTaskEventToActivity copies a task history event into the unified
// feed (§10.1: Task создание/изменение — часть командной хронологии).
// Best-effort: a missing task row (project events reuse the column for the
// project id) still lands with an empty workspace context.
func (s *Store) mirrorTaskEventToActivity(ctx context.Context, e *WorkTaskEvent) {
	a := &WorkActivity{
		Kind:      e.Kind,
		Actor:     e.Actor,
		TaskID:    e.TaskID,
		Payload:   e.Payload,
		CreatedAt: e.CreatedAt,
		Summary:   workActivitySummary(e.Kind, e.Payload),
	}
	if t, err := s.GetWorkTask(ctx, e.TaskID); err == nil && t != nil {
		a.ProjectID = t.ProjectID
		a.GoalID = t.GoalID
	}
	_, _ = s.pool.Exec(ctx,
		`INSERT INTO work_activity (kind, actor, actor_kind, project_id, goal_id, task_id, summary, payload, created_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		a.Kind, a.Actor, a.ActorKind, a.ProjectID, a.GoalID, a.TaskID, a.Summary, []byte(a.Payload), a.CreatedAt)
}

// workActivitySummary builds the short display line (§10.3 «краткое
// описание») from the event vocabulary and its payload — the feed stores a
// ready line so clients do not re-derive it.
func workActivitySummary(kind string, payload json.RawMessage) string {
	var p map[string]any
	_ = json.Unmarshal(payload, &p)
	title, _ := p["title"].(string)
	switch {
	case kind == "task.created" && title != "":
		return "создана задача: " + title
	case kind == "task.completed" && title != "":
		return "задача завершена: " + title
	case kind == "task.status_changed":
		from, _ := p["from"].(string)
		to, _ := p["to"].(string)
		return "статус задачи: " + from + " → " + to
	case kind == "task.deadline_changed":
		return "изменён срок задачи"
	case kind == "task.assigned":
		to, _ := p["to"].(string)
		if to != "" {
			return "исполнитель: " + to
		}
		return "изменён исполнитель"
	case kind == "task.delegated":
		agent, _ := p["agent_id"].(string)
		if agent != "" {
			return "делегировано агенту: " + agent
		}
		return "задача делегирована"
	case kind == "task.dependency_created":
		linked, _ := p["linked_task_id"].(string)
		k, _ := p["kind"].(string)
		return "связь задач (" + k + "): " + linked
	case kind == "task.participant_added":
		who, _ := p["user_id"].(string)
		return "участник добавлен: " + who
	case title != "":
		return title
	default:
		return kind
	}
}

// ---------------------------------------------------------------------------
// Budgets (§12.3)
// ---------------------------------------------------------------------------

var budgetScopeKinds = map[string]bool{"workspace": true, "goal": true, "task": true}
var budgetPeriodKinds = map[string]bool{"total": true, "day": true, "month": true}
var budgetActions = map[string]bool{"warn": true, "pause": true, "ask": true}

func NormalizeBudgetScopeKind(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if budgetScopeKinds[v] {
		return v
	}
	return ""
}

func NormalizeBudgetPeriodKind(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if budgetPeriodKinds[v] {
		return v
	}
	return "total"
}

func NormalizeBudgetAction(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if budgetActions[v] {
		return v
	}
	return "warn"
}

// WorkBudget is a budget LIMIT (§12.3) — deliberately separate from the
// actual spend the cost journal carries.
type WorkBudget struct {
	ID               string     `json:"id"`
	ScopeKind        string     `json:"scope_kind"`
	ScopeID          string     `json:"scope_id"`
	LimitUSD         *float64   `json:"limit_usd"`
	LimitTokens      *int64     `json:"limit_tokens"`
	PeriodKind       string     `json:"period_kind"`
	OwnerID          string     `json:"owner_id"`
	WarnThresholdPct int        `json:"warn_threshold_pct"`
	OnExceed         string     `json:"on_exceed"`
	CreatedBy        string     `json:"created_by,omitempty"`
	Archived         bool       `json:"archived"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

func (s *Store) CreateWorkBudget(ctx context.Context, b *WorkBudget) error {
	now := time.Now().UTC()
	b.CreatedAt, b.UpdatedAt = now, now
	if b.ScopeKind = NormalizeBudgetScopeKind(b.ScopeKind); b.ScopeKind == "" {
		return errors.New("budget scope_kind must be workspace, goal or task")
	}
	if strings.TrimSpace(b.ScopeID) == "" {
		return errors.New("budget scope_id is required")
	}
	b.ScopeID = strings.TrimSpace(b.ScopeID)
	if b.LimitUSD == nil && b.LimitTokens == nil {
		return errors.New("budget requires limit_usd or limit_tokens")
	}
	if (b.LimitUSD != nil && *b.LimitUSD < 0) || (b.LimitTokens != nil && *b.LimitTokens < 0) {
		return errors.New("budget limits must be non-negative")
	}
	b.PeriodKind = NormalizeBudgetPeriodKind(b.PeriodKind)
	b.OnExceed = NormalizeBudgetAction(b.OnExceed)
	if b.WarnThresholdPct <= 0 || b.WarnThresholdPct > 100 {
		b.WarnThresholdPct = 80
	}
	return s.pool.QueryRow(ctx,
		`INSERT INTO work_budget (id, scope_kind, scope_id, limit_usd, limit_tokens, period_kind,
			owner_id, warn_threshold_pct, on_exceed, created_by, archived, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING created_at, updated_at`,
		b.ID, b.ScopeKind, b.ScopeID, b.LimitUSD, b.LimitTokens, b.PeriodKind,
		b.OwnerID, b.WarnThresholdPct, b.OnExceed, b.CreatedBy, b.Archived,
		b.CreatedAt, b.UpdatedAt).Scan(&b.CreatedAt, &b.UpdatedAt)
}

func (s *Store) GetWorkBudget(ctx context.Context, id string) (*WorkBudget, error) {
	b, err := scanWorkBudget(s.pool.QueryRow(ctx,
		`SELECT id, scope_kind, scope_id, limit_usd, limit_tokens, period_kind, owner_id,
			warn_threshold_pct, on_exceed, created_by, archived, created_at, updated_at
		 FROM work_budget WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return b, err
}

func scanWorkBudget(row pgx.Row) (*WorkBudget, error) {
	var b WorkBudget
	err := row.Scan(&b.ID, &b.ScopeKind, &b.ScopeID, &b.LimitUSD, &b.LimitTokens, &b.PeriodKind,
		&b.OwnerID, &b.WarnThresholdPct, &b.OnExceed, &b.CreatedBy, &b.Archived, &b.CreatedAt, &b.UpdatedAt)
	if err != nil {
		return nil, err
	}
	b.ScopeKind = NormalizeBudgetScopeKind(b.ScopeKind)
	b.PeriodKind = NormalizeBudgetPeriodKind(b.PeriodKind)
	b.OnExceed = NormalizeBudgetAction(b.OnExceed)
	return &b, nil
}

// UpdateWorkBudget rewrites the mutable budget fields.
func (s *Store) UpdateWorkBudget(ctx context.Context, b *WorkBudget) error {
	b.UpdatedAt = time.Now().UTC()
	b.PeriodKind = NormalizeBudgetPeriodKind(b.PeriodKind)
	b.OnExceed = NormalizeBudgetAction(b.OnExceed)
	if b.WarnThresholdPct <= 0 || b.WarnThresholdPct > 100 {
		b.WarnThresholdPct = 80
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE work_budget SET limit_usd=$2, limit_tokens=$3, period_kind=$4, owner_id=$5,
			warn_threshold_pct=$6, on_exceed=$7, archived=$8, updated_at=$9
		 WHERE id=$1`,
		b.ID, b.LimitUSD, b.LimitTokens, b.PeriodKind, b.OwnerID,
		b.WarnThresholdPct, b.OnExceed, b.Archived, b.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ListWorkBudgets(ctx context.Context, scopeKind, scopeID string) ([]WorkBudget, error) {
	q := `SELECT id, scope_kind, scope_id, limit_usd, limit_tokens, period_kind, owner_id,
			warn_threshold_pct, on_exceed, created_by, archived, created_at, updated_at
		 FROM work_budget WHERE archived = FALSE`
	args := []any{}
	if scopeKind != "" {
		args = append(args, NormalizeBudgetScopeKind(scopeKind))
		q += fmt.Sprintf(` AND scope_kind = $%d`, len(args))
	}
	if scopeID != "" {
		args = append(args, scopeID)
		q += fmt.Sprintf(` AND scope_id = $%d`, len(args))
	}
	q += ` ORDER BY created_at DESC`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkBudget{}
	for rows.Next() {
		b, err := scanWorkBudget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Task ↔ artifact links (§13)
// ---------------------------------------------------------------------------

func (s *Store) LinkWorkTaskArtifact(ctx context.Context, taskID, artifactID, userID string) error {
	if taskID == "" || artifactID == "" {
		return errors.New("link requires task_id and artifact_id")
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO work_task_artifact (task_id, artifact_id, created_by)
		 VALUES ($1,$2,$3) ON CONFLICT (task_id, artifact_id) DO NOTHING`,
		taskID, artifactID, userID)
	return err
}

func (s *Store) UnlinkWorkTaskArtifact(ctx context.Context, taskID, artifactID string) error {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM work_task_artifact WHERE task_id=$1 AND artifact_id=$2`, taskID, artifactID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListArtifactsForTask returns the artifact ids linked to a work task.
func (s *Store) ListArtifactsForTask(ctx context.Context, taskID string) ([]string, error) {
	return s.stringsColumn(ctx,
		`SELECT artifact_id FROM work_task_artifact WHERE task_id=$1 ORDER BY created_at`, taskID)
}

// ListTasksForArtifact returns the work task ids an artifact is linked to.
func (s *Store) ListTasksForArtifact(ctx context.Context, artifactID string) ([]string, error) {
	return s.stringsColumn(ctx,
		`SELECT task_id FROM work_task_artifact WHERE artifact_id=$1 ORDER BY created_at`, artifactID)
}

func (s *Store) stringsColumn(ctx context.Context, q string, arg any) ([]string, error) {
	rows, err := s.pool.Query(ctx, q, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
