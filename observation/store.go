package observation

import (
	"context"
	"errors"
	"time"
)

var (
	ErrNotFound = errors.New("observation event not found")
	ErrConflict = errors.New("source event ID already exists with different content")
)

func NormalizeLimit(limit int) (int, error) {
	if limit == 0 {
		return 100, nil
	}
	if limit < 1 || limit > 500 {
		return 0, errors.New("limit must be between 1 and 500")
	}
	return limit, nil
}

type Filter struct {
	Project  string
	SourceID string
	EventID  string
	Run      string
	Task     string
	Actor    string
	Type     string
	Since    *time.Time
	Until    *time.Time
	KnownAt  *time.Time
	Limit    int
	// Projects restricts to events whose project_id is one of the listed —
	// the any-of companion to Project used by cross-project listings that a
	// scoped principal sees (docs/activity-scoping.md §5). Empty means no
	// constraint; it never widens anything on its own.
	Projects []string
	// ScopeKind restricts to events whose data.scope_kind matches exactly.
	// Used to load shared (org_unit / organization) knowledge regardless of
	// which project originated it.
	ScopeKind string
	// ScopeIDs restricts to events whose data.scope_id is one of the listed
	// org units; meaningful together with ScopeKind="org_unit".
	ScopeIDs []string
	// KnowledgeIDs restricts to events whose data.knowledge_id is listed;
	// used to pull the full lifecycle of shared knowledge across projects.
	KnowledgeIDs []string
	// Path restricts to events whose data.path matches exactly — the storage
	// page reads file.changed history per path (docs/sandbox-storage.md §7.2).
	// Empty means no constraint; pair it with Type="file.changed".
	Path string
	// Order: "desc" walks the window newest-first (the experience timeline's
	// progressive load paints the newest activity first, then extends into
	// the past). Empty or "asc" — the default chronological order.
	Order string
	// Types is an any-of allow-list on the event type (exact match). The
	// experience timeline uses it to load only its lifecycle vocabulary —
	// supervision verdicts and acks would otherwise fill whole pages of the
	// newest-first window with events the timeline cannot render.
	Types []string
	// Tasks is an any-of allow-list on context.task (exact match) — the
	// companion to the singular Task. The experience timeline's saga filter
	// passes the saga's bound task ids here: the journal then returns only the
	// events of that saga's tasks (delegation children inherit the task, so
	// whole chains come through) instead of the whole project window. Empty
	// means no constraint.
	Tasks []string
	// ActorScope restricts run-carrying events (run_id <> '') to runs whose
	// initiating actor is in the list (docs/activity-scoping.md, the operator
	// visibility model): the journal joins workspace_run's exec_context.actor /
	// authorized_by.user_id. Nil = no restriction (admins, service principals);
	// an empty non-nil slice matches no runs at all.
	ActorScope []string
	// State is a virtual run-state filter — the only supported value is
	// "running": it narrows to run.started events with a non-empty run and no
	// terminal twin (run.completed / run.failed / run.cancelled) for the same
	// run. The runs-list page merges these into its newest-first window so
	// long-lived unfinished runs never fall out of the visible page — terminal
	// statuses are matched server-side, where the whole history is reachable,
	// instead of in a bounded client window. Empty means no constraint.
	State string
}

// TerminalRunEventTypes are the lifecycle events that close a run. The virtual
// State="running" filter (Filter.State) excludes run.started rows whose run
// has any of these twins; the memory store and the SQL predicate must stay in
// agreement — TestObservationEventsStateRunning pins the contract.
var TerminalRunEventTypes = []string{"run.completed", "run.failed", "run.cancelled"}

// IsTerminalRunEvent reports whether the event type closes its run.
func IsTerminalRunEvent(eventType string) bool {
	for _, t := range TerminalRunEventTypes {
		if t == eventType {
			return true
		}
	}
	return false
}

type Page struct {
	Events     []Event `json:"events"`
	NextCursor string  `json:"next_cursor,omitempty"`
}

type Store interface {
	AppendObservation(context.Context, Event) (inserted bool, err error)
	GetObservation(context.Context, string, string) (Event, error)
	ListObservations(context.Context, Filter) ([]Event, error)
	ListObservationPage(context.Context, Filter, string) (Page, error)
	// ProjectionEvents loads a whole filter in ONE query, in cursor order,
	// with no page limit — for the knowledge projection's full replay. The
	// paginated path costs one round trip (plus planning, plus the cursor
	// index's overscan) per 500 rows; on the production stand that was ~190
	// pages × up to 4 scans per recompute ≈ 8 of the 8.8 s cold projection,
	// against 0.5 s for the same rows in a single pass. Implementations apply
	// the same Filter semantics as ListObservationPage minus Order/cursor.
	ProjectionEvents(context.Context, Filter) ([]Event, error)
}
