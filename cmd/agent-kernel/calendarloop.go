package main

// Calendar sync engine (docs/personal-work-os-audit.md §8.3): the sliding
// busy-occurrence cache of every connected calendar. Read-only occupancy —
// events land in workspace_calendar_event and are never work items.
//
// One sync = unseal the stored credential → build the provider → fetch the
// window [now−7d, now+30d) → replace the cached occurrences of that exact
// window (deterministic ids make re-syncs idempotent) → record the outcome in
// last_sync_at/last_sync_error. A fetch failure keeps the previous cache and
// only records the error — «Мой день» degrades to the last known occupancy,
// never to a hole.

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/temporality-project/temporality/kernel/calendar"
	"github.com/temporality-project/temporality/workspace"
)

const (
	calendarSyncWindowPast   = 7 * 24 * time.Hour  // cache starts a week back
	calendarSyncWindowFuture = 30 * 24 * time.Hour // and runs 30 days forward
	calendarSyncTimeout      = 60 * time.Second    // per-calendar ceiling
	calendarSyncLoopTick     = 5 * time.Minute
	calendarSyncErrorMax     = 500
	calendarLazySyncThrottle = 5 * time.Minute // at most one lazy sync per calendar per 5 min
)

// calendarSyncEngine runs calendar syncs for one wiring (store + master key +
// provider factory). The routes' /sync endpoint, the background loop and the
// workday's first-view lazy trigger all share it.
type calendarSyncEngine struct {
	store     calendarStore
	masterKey []byte
	factory   calendarProviderFactory
	log       *slog.Logger

	lazyMu    sync.Mutex
	lazyFired map[string]time.Time
}

func newCalendarSyncEngine(ws calendarStore, masterKey []byte, factory calendarProviderFactory, log *slog.Logger) *calendarSyncEngine {
	if factory == nil {
		factory = defaultCalendarProviderFactory
	}
	return &calendarSyncEngine{
		store: ws, masterKey: masterKey, factory: factory, log: log,
		lazyFired: map[string]time.Time{},
	}
}

// calendarSyncDefault is the engine wired by registerCalendarRoutes /
// StartCalendarSyncLoop; TriggerCalendarSyncLazy runs through it.
var calendarSyncDefault atomic.Pointer[calendarSyncEngine]

// SyncCalendarNow runs one calendar's sync immediately (§8.3's «синхронизировать
// сейчас»): fetch the sliding window and swap the cache, recording the outcome
// either way. Per-calendar timeout: calendarSyncTimeout.
func (e *calendarSyncEngine) SyncCalendarNow(ctx context.Context, cal *workspace.WorkspaceCalendar) error {
	ctx, cancel := context.WithTimeout(ctx, calendarSyncTimeout)
	defer cancel()
	now := time.Now().UTC()
	windowStart, windowEnd := now.Add(-calendarSyncWindowPast), now.Add(calendarSyncWindowFuture)

	events, err := e.fetchWindow(ctx, cal, windowStart, windowEnd)
	if err != nil {
		e.markSync(ctx, cal.ID, time.Now().UTC(), truncateRunes(err.Error(), calendarSyncErrorMax))
		return err
	}
	rows := mapCalendarEvents(cal.ID, events)
	if err := e.store.ReplaceWorkspaceCalendarEvents(ctx, cal.ID, windowStart, windowEnd, rows); err != nil {
		e.markSync(ctx, cal.ID, time.Now().UTC(), truncateRunes(err.Error(), calendarSyncErrorMax))
		return err
	}
	e.markSync(ctx, cal.ID, time.Now().UTC(), "")
	return nil
}

// providerFor resolves the sealed credential and builds the provider client.
// Shared by sync fetch and assistant-side event creation (EventWriter).
func (e *calendarSyncEngine) providerFor(ctx context.Context, cal *workspace.WorkspaceCalendar) (calendarProvider, error) {
	cfg := calendar.Config{
		Provider:      cal.Provider,
		URL:           cal.URL,
		Username:      cal.Username,
		AuthKind:      cal.AuthKind,
		OAuthTenant:   cal.OAuthTenant,
		OAuthClientID: cal.OAuthClientID,
		Timezone:      cal.Timezone,
	}
	if len(cal.PasswordCiphertext) > 0 {
		if e.masterKey == nil {
			return nil, errors.New("KERNEL_SECRET_MASTER_KEY is not configured: сохранённый пароль календаря нельзя расшифровать")
		}
		plaintext, err := workspace.OpenSecret(e.masterKey, cal.PasswordCiphertext, cal.PasswordNonce)
		if err != nil {
			return nil, err
		}
		cfg.Password = string(plaintext)
	}
	return e.factory(cfg)
}

// fetchWindow resolves the provider and pulls the provider window.
func (e *calendarSyncEngine) fetchWindow(ctx context.Context, cal *workspace.WorkspaceCalendar, from, to time.Time) ([]calendar.Event, error) {
	provider, err := e.providerFor(ctx, cal)
	if err != nil {
		return nil, err
	}
	return provider.Fetch(ctx, from, to)
}

// markSync records the outcome; the write must survive a timed-out fetch ctx.
func (e *calendarSyncEngine) markSync(ctx context.Context, id string, at time.Time, syncErr string) {
	if err := e.store.MarkWorkspaceCalendarSync(context.WithoutCancel(ctx), id, at, syncErr); err != nil && e.log != nil {
		e.log.Warn("calendar sync mark", "calendar", id, "error", err)
	}
}

// mapCalendarEvents projects provider occurrences onto the cache rows; the
// deterministic id (calendar + uid + start) makes replace-and-insert idempotent.
func mapCalendarEvents(calendarID string, events []calendar.Event) []workspace.WorkspaceCalendarEvent {
	rows := make([]workspace.WorkspaceCalendarEvent, 0, len(events))
	for i := range events {
		ev := events[i]
		rows = append(rows, workspace.WorkspaceCalendarEvent{
			ID:         workspace.CalendarEventID(calendarID, ev.UID, ev.Start),
			CalendarID: calendarID,
			UID:        ev.UID,
			Title:      ev.Title,
			Location:   ev.Location,
			Start:      ev.Start,
			End:        ev.End,
			AllDay:     ev.AllDay,
			Busy:       ev.Busy,
			Recurring:  ev.Recurring,
		})
	}
	return rows
}

// calendarSyncDue reports whether a connection is due: never synced, or its
// interval (clamped to ≥5 minutes) has elapsed.
func calendarSyncDue(cal *workspace.WorkspaceCalendar, now time.Time) bool {
	if !cal.Enabled {
		return false
	}
	if cal.LastSyncAt == nil {
		return true
	}
	interval := cal.SyncIntervalMinutes
	if interval < calendarSyncIntervalMin {
		interval = calendarSyncIntervalMin
	}
	return now.Sub(*cal.LastSyncAt) >= time.Duration(interval)*time.Minute
}

// syncDueCalendars runs one loop pass over ALL users' enabled calendars whose
// interval has elapsed. Sequential; a failing calendar is marked and the pass
// moves on — one broken connection never stalls the others.
func (e *calendarSyncEngine) syncDueCalendars(ctx context.Context, now time.Time) {
	users, err := e.store.ListUsers(ctx)
	if err != nil {
		if e.log != nil {
			e.log.Warn("calendar sync loop: list users", "error", err)
		}
		return
	}
	for _, u := range users {
		cals, err := e.store.ListWorkspaceCalendars(ctx, u.ID)
		if err != nil {
			if e.log != nil {
				e.log.Warn("calendar sync loop: list calendars", "user", u.ID, "error", err)
			}
			continue
		}
		for i := range cals {
			cal := &cals[i]
			if !calendarSyncDue(cal, now) {
				continue
			}
			if err := e.SyncCalendarNow(ctx, cal); err != nil && e.log != nil {
				e.log.Warn("calendar sync", "calendar", cal.ID, "error", err)
			}
		}
	}
}

// StartCalendarSyncLoop sweeps the busy-occurrence cache every ~5 minutes
// (audit §8.3): ENABLED calendars that have never synced or whose own
// sync_interval_minutes elapsed. A pass that outlives the tick is skipped
// (mutex guard) instead of piling up; errors mark the calendar and never stop
// the loop.
func StartCalendarSyncLoop(ctx context.Context, log *slog.Logger, ws calendarStore,
	masterKey []byte, factory calendarProviderFactory) {
	engine := newCalendarSyncEngine(ws, masterKey, factory, log)
	calendarSyncDefault.Store(engine)
	go func() {
		var mu sync.Mutex
		runPass := func() {
			if !mu.TryLock() {
				return // previous pass still running — its turn covers this tick
			}
			runPassGuarded(log, "calendar-sync", ctx, func(pctx context.Context) {
				defer mu.Unlock()
				engine.syncDueCalendars(pctx, time.Now().UTC())
			})
		}
		runPass()
		ticker := time.NewTicker(calendarSyncLoopTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runPass()
			}
		}
	}()
}

// TriggerCalendarSyncLazy fills the cache of a user's NEVER-synced enabled
// calendars in the background on their first «Мой день» view (§8.3), throttled
// to one attempt per calendar per calendarLazySyncThrottle. No engine wired →
// no-op. Synchronous bookkeeping, asynchronous fetch.
func TriggerCalendarSyncLazy(ctx context.Context, log *slog.Logger, userID string) {
	engine := calendarSyncDefault.Load()
	if engine == nil {
		return
	}
	engine.triggerLazy(ctx, log, userID)
}

func (e *calendarSyncEngine) triggerLazy(ctx context.Context, log *slog.Logger, userID string) {
	cals, err := e.store.ListWorkspaceCalendars(ctx, userID)
	if err != nil {
		if log != nil {
			log.Warn("calendar lazy sync: list", "user", userID, "error", err)
		}
		return
	}
	now := time.Now().UTC()
	for i := range cals {
		cal := cals[i]
		if !cal.Enabled || cal.LastSyncAt != nil {
			continue
		}
		e.lazyMu.Lock()
		if last, ok := e.lazyFired[cal.ID]; ok && now.Sub(last) < calendarLazySyncThrottle {
			e.lazyMu.Unlock()
			continue
		}
		e.lazyFired[cal.ID] = now
		e.lazyMu.Unlock()
		go func(cal workspace.WorkspaceCalendar) {
			// The request's ctx is gone once the response is out.
			sctx, cancel := context.WithTimeout(context.Background(), calendarSyncTimeout+10*time.Second)
			defer cancel()
			if err := e.SyncCalendarNow(sctx, &cal); err != nil && log != nil {
				log.Warn("calendar lazy sync", "calendar", cal.ID, "error", err)
			}
		}(cal)
	}
}

// workdayCalendarEvents is the workday builder's seam onto the cached
// occurrences: stores without the calendar surface (tests' task-only fakes)
// simply contribute none, and fetch errors degrade to «no events» — the day
// view must never 500 over the calendar cache.
func workdayCalendarEvents(ctx context.Context, log *slog.Logger, store workOSStore, userID string, from, to time.Time) []workspace.WorkspaceCalendarEvent {
	cs, ok := store.(calendarStore)
	if !ok {
		return nil
	}
	events, err := cs.ListWorkspaceCalendarEvents(ctx, userID, from, to)
	if err != nil {
		if log != nil {
			log.Warn("workday calendar events", "user", userID, "error", err)
		}
		return nil
	}
	return events
}
