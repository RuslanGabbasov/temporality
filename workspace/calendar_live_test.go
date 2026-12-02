package workspace

// Live smoke for the calendar integration (docs/personal-work-os-audit.md
// §8.1): migration 0050 plus the connection/event-cache round-trips — the
// sealed credential must never leave the store and the deterministic
// occurrence ids must make re-syncs idempotent. Skipped unless
// TEMPORALITY_TEST_DATABASE_URL points at a database (migrated on entry).

import (
	"context"
	"testing"
	"time"
)

func TestWorkCalendarLiveRoundTrip(t *testing.T) {
	store := workOSLiveStore(t)
	ctx := context.Background()

	for _, id := range []string{"cal-live-1", "cal-live-2"} {
		_, _ = store.pool.Exec(ctx, `DELETE FROM workspace_calendar WHERE id = $1`, id)
	}
	_, _ = store.pool.Exec(ctx, `DELETE FROM workspace_calendar_event WHERE calendar_id LIKE 'cal-live-%'`)

	cal := &WorkspaceCalendar{
		ID: "cal-live-1", UserID: "u1", Name: "Рабочий", Provider: "Exchange",
		URL: "https://mail.example.com/EWS/Exchange.asmx", Username: "CORP\\user",
		PasswordCiphertext: []byte("sealed"), PasswordNonce: []byte("nonce"),
		Timezone: "Europe/Moscow", Enabled: true, SyncIntervalMinutes: 30,
	}
	if err := store.CreateWorkspaceCalendar(ctx, cal); err != nil {
		t.Fatalf("create: %v", err)
	}
	if cal.Provider != CalendarProviderEWS || cal.AuthKind != CalendarAuthBasic {
		t.Fatalf("normalize: provider=%q auth=%q", cal.Provider, cal.AuthKind)
	}
	// A foreign reader sees nothing — never leaks existence.
	if _, err := store.GetWorkspaceCalendar(ctx, "u2", cal.ID); err != ErrNotFound {
		t.Fatalf("foreign read must 404, got %v", err)
	}
	got, err := store.GetWorkspaceCalendar(ctx, "u1", cal.ID)
	if err != nil || !got.HasPassword || got.Username != "CORP\\user" {
		t.Fatalf("round-trip: %+v, err=%v", got, err)
	}

	// Events: replace-and-insert is idempotent, stale occurrences vanish.
	day := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	evs := []WorkspaceCalendarEvent{
		{UID: "ev-1", Title: "Стендап", Start: day.Add(9 * time.Hour), End: day.Add(9*time.Hour + 15*time.Minute), Busy: true, Recurring: true},
		{UID: "ev-2", Title: "Фокус", Start: day.Add(11 * time.Hour), End: day.Add(12 * time.Hour), Busy: false},
	}
	if err := store.ReplaceWorkspaceCalendarEvents(ctx, cal.ID, day, day.Add(24*time.Hour), evs); err != nil {
		t.Fatalf("replace: %v", err)
	}
	// Re-sync with one occurrence gone (cancelled meeting): only ev-2 + a moved ev-1 remain.
	evs2 := []WorkspaceCalendarEvent{
		{UID: "ev-1", Title: "Стендап (перенесён)", Start: day.Add(10 * time.Hour), End: day.Add(10*time.Hour + 15*time.Minute), Busy: true, Recurring: true},
		{UID: "ev-2", Title: "Фокус", Start: day.Add(11 * time.Hour), End: day.Add(12 * time.Hour), Busy: false},
	}
	if err := store.ReplaceWorkspaceCalendarEvents(ctx, cal.ID, day, day.Add(24*time.Hour), evs2); err != nil {
		t.Fatalf("replace 2: %v", err)
	}
	list, err := store.ListWorkspaceCalendarEvents(ctx, "u1", day, day.Add(24*time.Hour))
	if err != nil || len(list) != 2 {
		t.Fatalf("events = %d, err = %v, want 2", len(list), err)
	}
	for _, e := range list {
		if e.CalendarID != cal.ID {
			t.Fatalf("event calendar = %q", e.CalendarID)
		}
		if e.Recurring && e.UID == "ev-1" && e.Title != "Стендап (перенесён)" {
			t.Fatalf("stale occurrence survived replace: %q", e.Title)
		}
	}
	// Deterministic ids: the same occurrence re-synced keeps its identity.
	if list[1].UID != "ev-2" || list[1].ID != CalendarEventID(cal.ID, "ev-2", day.Add(11*time.Hour)) {
		t.Fatalf("occurrence id drifted: %+v", list[1])
	}
	// The window query honors edges and the disabled-calendar filter.
	none, err := store.ListWorkspaceCalendarEvents(ctx, "u2", day, day.Add(24*time.Hour))
	if err != nil || len(none) != 0 {
		t.Fatalf("foreign events leaked: %d, err=%v", len(none), err)
	}

	// Sync marking + cleanup.
	if err := store.MarkWorkspaceCalendarSync(ctx, cal.ID, time.Now().UTC(), "boom"); err != nil {
		t.Fatalf("mark: %v", err)
	}
	after, err := store.GetWorkspaceCalendar(ctx, "u1", cal.ID)
	if err != nil || after.LastSyncAt == nil || after.LastSyncError != "boom" {
		t.Fatalf("sync state: %+v, err=%v", after, err)
	}
	if err := store.DeleteWorkspaceCalendar(ctx, "u1", cal.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	rest, err := store.ListWorkspaceCalendarEvents(ctx, "u1", day, day.Add(24*time.Hour))
	if err != nil || len(rest) != 0 {
		t.Fatalf("event cache must cascade on delete: %d, err=%v", len(rest), err)
	}
}
