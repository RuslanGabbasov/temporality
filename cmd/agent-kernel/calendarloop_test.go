package main

// Tests for the calendar sync engine (audit §8.3): window replacement with
// deterministic occurrence ids, outcome marking, the loop's due logic and the
// workday's first-view lazy trigger. All providers are injected fakes.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/kernel/calendar"
	"github.com/temporality-project/temporality/workspace"
)

func newTestSyncEngine(store calendarStore, provider *fakeCalendarProvider) (*calendarSyncEngine, *fakeCalendarFactory) {
	factory := &fakeCalendarFactory{provider: provider}
	engine := newCalendarSyncEngine(store, testMasterKey(), factory.make, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return engine, factory
}

func seedSealedCalendar(t *testing.T, store *fakeCalendarStore, id, userID, password string) *workspace.WorkspaceCalendar {
	t.Helper()
	cal := &workspace.WorkspaceCalendar{
		ID: id, UserID: userID, Name: "Рабочий " + id, Provider: "caldav",
		URL: "https://cal.example/dav/" + id, Enabled: true, SyncIntervalMinutes: 15,
	}
	if password != "" {
		ciphertext, nonce, err := workspace.SealSecret(testMasterKey(), []byte(password))
		require.NoError(t, err)
		cal.PasswordCiphertext, cal.PasswordNonce = ciphertext, nonce
	}
	require.NoError(t, store.CreateWorkspaceCalendar(context.Background(), cal))
	return cal
}

// ---- one sync: window replacement, deterministic ids, outcome marking ----

func TestCalendarSyncNowReplacesWindowIdempotently(t *testing.T) {
	store := newFakeCalendarStore()
	cal := seedSealedCalendar(t, store, "cal-1", "reader", "hunter2")
	start := time.Now().UTC().Add(2 * time.Hour)
	provider := &fakeCalendarProvider{events: []calendar.Event{
		{UID: "meet-1", Title: "Стендап", Location: "Zoom", Start: start, End: start.Add(time.Hour), Busy: true},
		{UID: "meet-2", Title: "Отпуск", Start: time.Now().UTC().Add(-24 * time.Hour), End: time.Now().UTC().Add(48 * time.Hour), AllDay: true, Busy: true},
	}}
	engine, factory := newTestSyncEngine(store, provider)

	require.NoError(t, engine.SyncCalendarNow(context.Background(), cal))

	// The credential reached the provider UNSEALED.
	factory.mu.Lock()
	require.Len(t, factory.configs, 1)
	require.Equal(t, "hunter2", factory.configs[0].Password)
	factory.mu.Unlock()

	// Window [now−7d, now+30d): exactly the range the store deletes by.
	store.mu.Lock()
	require.Len(t, store.replaces, 1)
	rep := store.replaces[0]
	require.Equal(t, "cal-1", rep.calendarID)
	require.Equal(t, 37*24*time.Hour, rep.windowEnd.Sub(rep.windowStart))
	now := time.Now().UTC()
	require.WithinDuration(t, now.Add(-7*24*time.Hour), rep.windowStart, 30*time.Second)
	require.WithinDuration(t, now.Add(30*24*time.Hour), rep.windowEnd, 30*time.Second)
	require.Len(t, rep.events, 2)
	// Deterministic occurrence ids and faithful field mapping.
	require.Equal(t, workspace.CalendarEventID("cal-1", "meet-1", start), rep.events[0].ID)
	require.Equal(t, "meet-1", rep.events[0].UID)
	require.Equal(t, "Zoom", rep.events[0].Location)
	require.True(t, rep.events[0].Busy)
	require.True(t, rep.events[1].AllDay)
	// Outcome: success marker with no error.
	require.Len(t, store.marks, 1)
	require.Empty(t, store.marks[0].syncErr)
	store.mu.Unlock()

	row := store.row("cal-1")
	require.NotNil(t, row.LastSyncAt)
	require.Empty(t, row.LastSyncError)

	// Idempotent: a re-sync replaces the same window with the same ids.
	require.NoError(t, engine.SyncCalendarNow(context.Background(), cal))
	store.mu.Lock()
	require.Len(t, store.replaces, 2)
	require.Equal(t, store.replaces[0].events[0].ID, store.replaces[1].events[0].ID)
	store.mu.Unlock()
	require.Len(t, store.events["cal-1"], 2) // no duplicates
}

func TestCalendarSyncFailureKeepsCacheAndRecordsError(t *testing.T) {
	store := newFakeCalendarStore()
	cal := seedSealedCalendar(t, store, "cal-1", "reader", "")
	stale := workspace.WorkspaceCalendarEvent{
		ID: "ce-stale", CalendarID: "cal-1", UID: "stale", Title: "Старая встреча",
		Start: time.Now().UTC().Add(time.Hour), End: time.Now().UTC().Add(2 * time.Hour), Busy: true,
	}
	store.seedEvents("cal-1", stale)

	provider := &fakeCalendarProvider{err: fmt.Errorf("fetch boom: %s", strings.Repeat("х", 1000))}
	engine, _ := newTestSyncEngine(store, provider)

	require.Error(t, engine.SyncCalendarNow(context.Background(), cal))

	// The old cache is intact, the failure is recorded and truncated to 500.
	store.mu.Lock()
	require.Empty(t, store.replaces)
	require.Len(t, store.events["cal-1"], 1)
	require.Equal(t, "ce-stale", store.events["cal-1"][0].ID)
	require.Len(t, store.marks, 1)
	require.NotEmpty(t, store.marks[0].syncErr)
	require.LessOrEqual(t, len([]rune(store.marks[0].syncErr)), calendarSyncErrorMax)
	store.mu.Unlock()
	row := store.row("cal-1")
	require.NotNil(t, row.LastSyncAt)
	require.NotEmpty(t, row.LastSyncError)

	// A stored credential without a master key is an error, not a silent skip.
	other := seedSealedCalendar(t, store, "cal-2", "reader", "hunter2")
	noKey := newCalendarSyncEngine(store, nil, (&fakeCalendarFactory{provider: &fakeCalendarProvider{}}).make, nil)
	require.Error(t, noKey.SyncCalendarNow(context.Background(), other))
}

// ---- loop due logic ----

func TestCalendarSyncLoopDueLogic(t *testing.T) {
	store := newFakeCalendarStore()
	now := time.Now().UTC()
	recent := now.Add(-1 * time.Minute)
	old := now.Add(-10 * time.Minute)

	seedSealedCalendar(t, store, "cal-never", "reader", "")
	disabled := seedSealedCalendar(t, store, "cal-off", "reader", "")
	disabled.Enabled = false
	require.NoError(t, store.UpdateWorkspaceCalendar(context.Background(), disabled))
	recently := seedSealedCalendar(t, store, "cal-recent", "reader", "")
	recently.LastSyncAt = &recent
	require.NoError(t, store.MarkWorkspaceCalendarSync(context.Background(), "cal-recent", recent, ""))
	custom := seedSealedCalendar(t, store, "cal-custom", "reader", "")
	custom.SyncIntervalMinutes = 5
	require.NoError(t, store.UpdateWorkspaceCalendar(context.Background(), custom))
	require.NoError(t, store.MarkWorkspaceCalendarSync(context.Background(), "cal-custom", old, ""))
	seedSealedCalendar(t, store, "cal-foreign", "writer", "")

	provider := &fakeCalendarProvider{}
	engine, _ := newTestSyncEngine(store, provider)

	// Drop the setup's own sync marks — only the pass below counts.
	store.mu.Lock()
	store.marks = nil
	store.mu.Unlock()

	engine.syncDueCalendars(context.Background(), now)

	store.mu.Lock()
	marked := map[string]string{}
	for _, m := range store.marks {
		marked[m.id] = m.syncErr
	}
	store.mu.Unlock()

	// Due: never-synced and the custom 5-minute interval at 10 minutes.
	require.Contains(t, marked, "cal-never")
	require.Contains(t, marked, "cal-custom")
	// Not due: disabled and synced 1 minute ago on a 15-minute interval.
	require.NotContains(t, marked, "cal-off")
	require.NotContains(t, marked, "cal-recent")
	// Other users' calendars sync too (the loop is installation-wide).
	require.Contains(t, marked, "cal-foreign")

	// A second pass right after syncs nothing (everything is fresh).
	store.mu.Lock()
	store.marks = nil
	store.mu.Unlock()
	engine.syncDueCalendars(context.Background(), now.Add(time.Minute))
	store.mu.Lock()
	require.Empty(t, store.marks)
	store.mu.Unlock()

	// calendarSyncDue clamps short intervals up to the 5-minute floor.
	odd := seedSealedCalendar(t, store, "cal-odd", "reader", "")
	odd.SyncIntervalMinutes = 1
	require.NoError(t, store.UpdateWorkspaceCalendar(context.Background(), odd))
	lastSync := now.Add(-3 * time.Minute)
	require.NoError(t, store.MarkWorkspaceCalendarSync(context.Background(), "cal-odd", lastSync, ""))
	require.False(t, calendarSyncDue(store.row("cal-odd"), now))
	require.True(t, calendarSyncDue(store.row("cal-odd"), now.Add(3*time.Minute)))
}

// ---- first-view lazy trigger (throttled to one attempt per 5 min) ----

func TestCalendarLazyFirstSyncThrottled(t *testing.T) {
	store := newFakeCalendarStore()
	cal := seedSealedCalendar(t, store, "cal-1", "reader", "")
	provider := &fakeCalendarProvider{}
	engine, _ := newTestSyncEngine(store, provider)

	// First trigger: a background sync fills the cache.
	engine.triggerLazy(context.Background(), engine.log, "reader")
	require.Eventually(t, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.marks) == 1
	}, 3*time.Second, 10*time.Millisecond)
	require.NotNil(t, store.row("cal-1").LastSyncAt)

	// Within the throttle window the trigger is a no-op even for a
	// still-never-synced calendar.
	store.mu.Lock()
	store.marks = nil
	store.mu.Unlock()
	store.setLastSync("cal-1", nil)
	engine.triggerLazy(context.Background(), engine.log, "reader")
	time.Sleep(50 * time.Millisecond)
	store.mu.Lock()
	require.Empty(t, store.marks)
	store.mu.Unlock()

	// Beyond the throttle window the same calendar syncs again.
	fired := time.Now().UTC().Add(-calendarLazySyncThrottle - time.Minute)
	engine.lazyMu.Lock()
	engine.lazyFired[cal.ID] = fired
	engine.lazyMu.Unlock()
	require.Eventually(t, func() bool {
		engine.triggerLazy(context.Background(), engine.log, "reader")
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.marks) == 1
	}, 3*time.Second, 10*time.Millisecond)

	// Disabled and already-synced calendars never trigger.
	store.mu.Lock()
	store.marks = nil
	store.mu.Unlock()
	off := seedSealedCalendar(t, store, "cal-off", "reader", "")
	off.Enabled = false
	require.NoError(t, store.UpdateWorkspaceCalendar(context.Background(), off))
	engine.triggerLazy(context.Background(), engine.log, "reader")
	time.Sleep(50 * time.Millisecond)
	store.mu.Lock()
	require.Empty(t, store.marks)
	store.mu.Unlock()
}

// ---- the /sync route: inline sync, fresh outcome on the returned row ----

func TestCalendarSyncEndpointReturnsFreshRow(t *testing.T) {
	store := newFakeCalendarStore()
	provider := &fakeCalendarProvider{events: []calendar.Event{
		{UID: "m1", Title: "Планёрка", Start: time.Now().UTC(), End: time.Now().UTC().Add(time.Hour), Busy: true},
	}}
	server := newCalendarServer(t, store, testMasterKey(), &fakeCalendarFactory{provider: provider})
	defer server.Close()

	status, body := workPost(t, server, "writertoken", "/v1/dashboard/calendars",
		`{"name":"Рабочий","url":"https://cal.example/dav"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Calendar workspace.WorkspaceCalendar `json:"calendar"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))

	status, body = workPost(t, server, "writertoken", "/v1/dashboard/calendars/"+created.Calendar.ID+"/sync", "")
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.NotNil(t, created.Calendar.LastSyncAt)
	require.Empty(t, created.Calendar.LastSyncError)
	store.mu.Lock()
	require.Len(t, store.events[created.Calendar.ID], 1)
	store.mu.Unlock()

	// A failing fetch still answers 200 with the error on the row.
	provider.mu.Lock()
	provider.err = fmt.Errorf("dial tcp: connection refused")
	provider.mu.Unlock()
	status, body = workPost(t, server, "writertoken", "/v1/dashboard/calendars/"+created.Calendar.ID+"/sync", "")
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.NotNil(t, created.Calendar.LastSyncAt)
	require.Contains(t, created.Calendar.LastSyncError, "connection refused")
}
