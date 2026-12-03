package workspace

// Live smoke for the Personal Work OS model (docs/personal-work-os-audit.md
// §3): migration 0048/0049 plus store round-trips against a real schema.
// Skipped unless TEMPORALITY_TEST_DATABASE_URL points at an empty database —
// the migration is the thing under test, so the schema must start clean.

import (
	"context"
	"os"
	"testing"
	"time"
)

func workOSLiveStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(store.Close)
	if err := store.MigrateAll(context.Background(), "../migrations/workspace", func(string, ...any) {}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return store
}

func TestWorkOSLiveRoundTrip(t *testing.T) {
	store := workOSLiveStore(t)
	ctx := context.Background()

	// Re-runs share one database: wipe the fixed-id fixtures first (the
	// house pattern — leftovers of a past run must never break the next).
	for _, id := range []string{"task-live-1", "task-live-2"} {
		_ = store.DeleteWorkTask(ctx, id)
	}
	_, _ = store.pool.Exec(ctx, `DELETE FROM work_task_event WHERE task_id IN ('task-live-1','task-live-2')`)
	_, _ = store.pool.Exec(ctx, `DELETE FROM work_inbox_item WHERE id = 'wi-live-1'`)
	_, _ = store.pool.Exec(ctx, `DELETE FROM workspace_project WHERE id = 'prj-live-1'`)

	// The empty-collection case is the schema trap: tags/context_refs/source_refs
	// are NOT NULL, so an empty list must store '{}'/'[]', never NULL.
	task := &WorkTask{
		ID: "task-live-1", Title: "Разобрать производительность базы знаний",
		OwnerID: "u1", CreatedBy: "u1", Status: "ready", Priority: "high",
		DeadlineType: "target",
		Tags:         []string{"  База ", "база", "API"},
	}
	due := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	task.Deadline = &due
	if err := store.CreateWorkTask(ctx, task); err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(task.Tags) != 2 || task.Tags[0] != "api" || task.Tags[1] != "база" {
		t.Fatalf("tags must normalize (lowercase, dedupe, sort): %v", task.Tags)
	}

	got, err := store.GetWorkTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Title != task.Title || got.OwnerID != "u1" || got.Deadline == nil {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
	if len(got.Tags) != 2 || len(got.ContextRefs) != 0 || len(got.SourceRefs) != 0 {
		t.Fatalf("collections must round-trip empty, not NULL: %v / %v / %v", got.Tags, got.ContextRefs, got.SourceRefs)
	}
	// Legacy todo projection: user_id/grp/due stay in sync for the adapters.
	var legacyGroup string
	if err := store.pool.QueryRow(ctx, `SELECT grp FROM work_task WHERE id = $1`, task.ID).Scan(&legacyGroup); err != nil {
		t.Fatalf("legacy columns: %v", err)
	}
	if legacyGroup != "next" {
		t.Fatalf("grp sync = %q, want next", legacyGroup)
	}

	// Update round-trip — the «выполнение задачи» path (status → done) rewrites
	// the row through UpdateWorkTask. deadline (TIMESTAMPTZ) and due (DATE)
	// carry the same value but need their own parameters: one shared parameter
	// made Postgres deduce conflicting types (SQLSTATE 42P08) and EVERY task
	// update 500'd (2026-12-02).
	doneAt := time.Date(2026, 12, 6, 9, 30, 0, 0, time.UTC)
	got.Status = "done"
	got.CompletedAt = &doneAt
	if err := store.UpdateWorkTask(ctx, got); err != nil {
		t.Fatalf("update (the task-completion path): %v", err)
	}
	updated, err := store.GetWorkTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("get after update: %v", err)
	}
	if updated.Status != "done" || updated.CompletedAt == nil {
		t.Fatalf("update mismatch: %+v", updated)
	}
	var legacyDue *time.Time
	if err := store.pool.QueryRow(ctx, `SELECT due FROM work_task WHERE id = $1`, task.ID).Scan(&legacyDue); err != nil {
		t.Fatalf("legacy due: %v", err)
	}
	if legacyDue == nil {
		t.Fatal("due must stay synced with the deadline on update")
	}

	// AND tag filter: only tasks carrying every requested tag match.
	other := &WorkTask{ID: "task-live-2", Title: "Отчёт", OwnerID: "u1", CreatedBy: "u1", Tags: []string{"api"}}
	if err := store.CreateWorkTask(ctx, other); err != nil {
		t.Fatalf("create 2: %v", err)
	}
	list, err := store.ListWorkTasks(ctx, WorkTaskFilter{UserID: "u1", Tags: []string{"api", "база"}})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 || list[0].ID != task.ID {
		t.Fatalf("AND tag filter = %d rows, want only task-live-1", len(list))
	}
	count, err := store.CountWorkTasks(ctx, WorkTaskFilter{UserID: "u1", Tags: []string{"api"}})
	if err != nil || count != 2 {
		t.Fatalf("count = %d, err = %v, want 2", count, err)
	}

	// Tag catalog: usage counts over the viewer's tasks.
	catalog, err := store.ListWorkTaskTags(ctx, "u1")
	if err != nil {
		t.Fatalf("tag catalog: %v", err)
	}
	if len(catalog) == 0 || catalog[0].Tag != "api" || catalog[0].Count != 2 {
		t.Fatalf("catalog = %+v, want api×2 first", catalog)
	}

	// Blocks: one task may split into several sessions.
	if err := store.CreateWorkTaskBlock(ctx, &WorkTaskBlock{
		ID: "blk-1", TaskID: task.ID, Kind: "focus",
		Start: due.Add(-2 * time.Hour), End: due.Add(-time.Hour), CreatedBy: "u1",
	}); err != nil {
		t.Fatalf("block: %v", err)
	}
	if err := store.CreateWorkTaskBlock(ctx, &WorkTaskBlock{
		ID: "blk-2", TaskID: task.ID,
		Start: due.Add(-time.Hour), End: due,
	}); err != nil {
		t.Fatalf("block 2: %v", err)
	}
	blocks, err := store.ListWorkTaskBlocks(ctx, task.ID)
	if err != nil || len(blocks) != 2 {
		t.Fatalf("blocks = %d, err = %v, want 2", len(blocks), err)
	}
	if blocks[0].Kind != "focus" || blocks[1].Kind != "task" {
		t.Fatalf("block kinds = %q/%q", blocks[0].Kind, blocks[1].Kind)
	}
	window, err := store.ListWorkTaskBlocksBetween(ctx, due.Add(-90*time.Minute), due)
	if err != nil || len(window) != 2 {
		t.Fatalf("window blocks = %d, err = %v, want 2 overlapping", len(window), err)
	}

	// Participants + events.
	if err := store.AddWorkTaskParticipant(ctx, &WorkTaskParticipant{TaskID: task.ID, UserID: "u2", Role: "Reviewer"}); err != nil {
		t.Fatalf("participant: %v", err)
	}
	if err := store.AddWorkTaskParticipant(ctx, &WorkTaskParticipant{TaskID: task.ID, UserID: "u2", Role: "reviewer"}); err != nil {
		t.Fatalf("duplicate participant must be a no-op: %v", err)
	}
	parts, err := store.ListWorkTaskParticipants(ctx, task.ID)
	if err != nil || len(parts) != 1 || parts[0].Role != "reviewer" {
		t.Fatalf("participants = %+v, err = %v", parts, err)
	}
	// Visibility: the participant sees the task in their own list.
	seen, err := store.ListWorkTasks(ctx, WorkTaskFilter{UserID: "u2"})
	if err != nil || len(seen) != 1 || seen[0].ID != task.ID {
		t.Fatalf("participant visibility = %d rows, err = %v", len(seen), err)
	}
	if err := store.RecordWorkTaskEvent(ctx, &WorkTaskEvent{TaskID: task.ID, Actor: "u1", Kind: "task.status_changed"}); err != nil {
		t.Fatalf("event: %v", err)
	}
	events, err := store.ListWorkTaskEvents(ctx, task.ID, 10)
	if err != nil || len(events) != 1 || events[0].Kind != "task.status_changed" {
		t.Fatalf("events = %+v, err = %v", events, err)
	}

	// Inbox round-trip incl. nullable proposal.
	item := &WorkInboxItem{ID: "wi-live-1", UserID: "u1", Text: "до пятницы"}
	if err := store.CreateWorkInboxItem(ctx, item); err != nil {
		t.Fatalf("inbox: %v", err)
	}
	item.State, item.Proposal = WorkInboxProposalReady, []byte(`{"task":{"title":"x"}}`)
	if err := store.UpdateWorkInboxItem(ctx, item); err != nil {
		t.Fatalf("inbox update: %v", err)
	}
	items, err := store.ListWorkInboxItems(ctx, "u1", "open")
	if err != nil || len(items) == 0 {
		t.Fatalf("inbox list = %d, err = %v", len(items), err)
	}

	// Project with empty collections + tag normalization.
	proj := &WorkProject{ID: "prj-live-1", Name: "База знаний", OwnerID: "u1", Tags: []string{"База"}}
	if err := store.CreateWorkProject(ctx, proj); err != nil {
		t.Fatalf("project: %v", err)
	}
	pg, err := store.GetWorkProject(ctx, proj.ID)
	if err != nil || pg.Tags[0] != "база" {
		t.Fatalf("project = %+v, err = %v", pg, err)
	}

	// Task deletion cleans satellites.
	if err := store.DeleteWorkTask(ctx, task.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := store.GetWorkTask(ctx, task.ID); err != ErrNotFound {
		t.Fatalf("deleted task must 404, got %v", err)
	}
	var n int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM work_task_block WHERE task_id = $1`, task.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("blocks after delete = %d, err = %v", n, err)
	}
}

// TestUserTodoLiveDueSync: the legacy personal-todo adapters write the SAME due
// value into deadline (TIMESTAMPTZ) and due (DATE). Both writes need their own
// parameter — a shared one made Postgres deduce conflicting types
// (SQLSTATE 42P08) and every todo create/update failed (2026-12-02, the twin
// of the UpdateWorkTask bug).
func TestUserTodoLiveDueSync(t *testing.T) {
	store := workOSLiveStore(t)
	ctx := context.Background()
	_ = store.DeleteUserTodo(ctx, "u1", "todo-live-1")

	due := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	todo := &UserTodo{ID: "todo-live-1", UserID: "u1", Group: "next", Text: "Позвонить по смете", Due: &due, Sort: 1}
	if err := store.CreateUserTodo(ctx, todo); err != nil {
		t.Fatalf("create todo: %v", err)
	}
	// The completion path: group → done rewrites the row through UpdateUserTodo.
	todo.Group = "done"
	if err := store.UpdateUserTodo(ctx, todo); err != nil {
		t.Fatalf("update todo (the completion path): %v", err)
	}
	var group string
	if err := store.pool.QueryRow(ctx, `SELECT grp FROM work_task WHERE id = $1`, todo.ID).Scan(&group); err != nil || group != "done" {
		t.Fatalf("grp after update = %q, err = %v, want done", group, err)
	}
}
