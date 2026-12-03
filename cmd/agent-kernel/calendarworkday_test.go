package main

// Tests for the calendar's «Мой день» integration (audit §8.4): meetings on
// the day/week timeline — calendar list, read-only meeting blocks, free/load
// math and the meeting conflict kind — plus the first-view lazy sync trigger.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/kernel/calendar"
	"github.com/temporality-project/temporality/workspace"
)

func newCalendarWorkOSStore() *fakeCalendarWorkOSStore {
	return &fakeCalendarWorkOSStore{fakeWorkOSStore: newFakeWorkOSStore(), cal: newFakeCalendarStore()}
}

// calendarRow is a minimal enabled connection owned by userID.
func calendarRow(id, userID string) workspace.WorkspaceCalendar {
	return workspace.WorkspaceCalendar{
		ID: id, UserID: userID, Name: "Рабочий " + id, Provider: "caldav",
		URL: "https://cal.example/dav/" + id, Enabled: true, SyncIntervalMinutes: 15,
	}
}

func mustCreateWorkdayCalendar(t *testing.T, store *fakeCalendarWorkOSStore, id, userID string) {
	t.Helper()
	cal := calendarRow(id, userID)
	require.NoError(t, store.cal.CreateWorkspaceCalendar(context.Background(), &cal))
}

// workTaskRow is a scheduled task with one session window.
func workTaskRow(id, title string, start, end time.Time) *workspace.WorkTask {
	return &workspace.WorkTask{
		ID: id, Title: title, Status: "scheduled", Priority: "medium",
		OwnerID: "reader", CreatedBy: "reader",
		ScheduledStart: &start, ScheduledEnd: &end, Tags: []string{},
	}
}

func seedWorkdayCalEvent(t *testing.T, store *fakeCalendarWorkOSStore, calID, uid, title string, start, end time.Time, allDay, busy bool) workspace.WorkspaceCalendarEvent {
	t.Helper()
	event := workspace.WorkspaceCalendarEvent{
		ID: workspace.CalendarEventID(calID, uid, start), CalendarID: calID, UID: uid, Title: title,
		Start: start, End: end, AllDay: allDay, Busy: busy,
	}
	store.cal.seedEvents(calID, event)
	return event
}

// TestWorkdayCalendarMeetingsInTimeline: every occurrence lists under
// calendar with its busy flag, busy timed ones become read-only meeting
// blocks that eat the free intervals, and load carries meeting_minutes.
func TestWorkdayCalendarMeetingsInTimeline(t *testing.T) {
	store := newCalendarWorkOSStore()
	mustCreateWorkdayCalendar(t, store, "cal-1", "reader")

	day := "2026-12-07" // Monday
	meetStart := mustTime(t, day+"T10:00:00Z")
	meetEnd := mustTime(t, day+"T11:00:00Z")
	freeStart := mustTime(t, day+"T12:00:00Z")
	freeEnd := mustTime(t, day+"T13:00:00Z")
	alldayStart := mustTime(t, day+"T00:00:00Z")
	alldayEnd := mustTime(t, day+"T23:59:00Z")
	seedWorkdayCalEvent(t, store, "cal-1", "meet-1", "Стендап", meetStart, meetEnd, false, true)
	seedWorkdayCalEvent(t, store, "cal-1", "meet-2", "Личное", freeStart, freeEnd, false, false) // transparent
	seedWorkdayCalEvent(t, store, "cal-1", "meet-3", "Отпуск", alldayStart, alldayEnd, true, true)

	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	status, body := workGet(t, server, "readertoken", "/v1/dashboard/workday?date="+day)
	require.Equal(t, 200, status, body)
	var view struct {
		Blocks []struct {
			TaskID string    `json:"task_id"`
			Title  string    `json:"title"`
			Start  time.Time `json:"start"`
			End    time.Time `json:"end"`
			Kind   string    `json:"kind"`
		} `json:"blocks"`
		Free []struct {
			Start time.Time `json:"start"`
			End   time.Time `json:"end"`
		} `json:"free"`
		Load struct {
			ScheduledMinutes int  `json:"scheduled_minutes"`
			MeetingMinutes   int  `json:"meeting_minutes"`
			CommittedMinutes int  `json:"committed_minutes"`
			Overloaded       bool `json:"overloaded"`
		} `json:"load"`
		Conflicts []struct {
			Kind    string   `json:"kind"`
			Message string   `json:"message"`
			TaskIDs []string `json:"task_ids"`
		} `json:"conflicts"`
		Calendar []struct {
			ID         string    `json:"id"`
			CalendarID string    `json:"calendar_id"`
			Title      string    `json:"title"`
			Start      time.Time `json:"start"`
			End        time.Time `json:"end"`
			AllDay     bool      `json:"all_day"`
			Busy       bool      `json:"busy"`
			Location   string    `json:"location"`
		} `json:"calendar"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &view))

	// calendar: all three occurrences with the busy flag.
	require.Len(t, view.Calendar, 3)
	byTitle := map[string]int{}
	for i, item := range view.Calendar {
		byTitle[item.Title] = i
		require.Equal(t, "cal-1", item.CalendarID)
		require.NotEmpty(t, item.ID)
	}
	require.True(t, view.Calendar[byTitle["Стендап"]].Busy)
	require.False(t, view.Calendar[byTitle["Личное"]].Busy)
	require.True(t, view.Calendar[byTitle["Отпуск"]].AllDay)

	// blocks: only the busy TIMED meeting, read-only, id "cal-"+event id.
	require.Len(t, view.Blocks, 1)
	require.Equal(t, "meeting", view.Blocks[0].Kind)
	require.Equal(t, "cal-"+view.Calendar[byTitle["Стендап"]].ID, view.Blocks[0].TaskID)
	require.Equal(t, "Стендап", view.Blocks[0].Title)
	require.Equal(t, meetStart, view.Blocks[0].Start)
	require.Equal(t, meetEnd, view.Blocks[0].End)

	// free: 09:00–10:00, 11:00–18:00 — the busy meeting eats its hour, the
	// transparent one stays free and the all-day event blocks nothing.
	require.Len(t, view.Free, 2)
	require.Equal(t, mustTime(t, day+"T09:00:00Z"), view.Free[0].Start)
	require.Equal(t, meetStart, view.Free[0].End)
	require.Equal(t, meetEnd, view.Free[1].Start)
	require.Equal(t, mustTime(t, day+"T18:00:00Z"), view.Free[1].End)

	// load: the busy meeting's overlap with 09:00–18:00.
	require.Zero(t, view.Load.ScheduledMinutes)
	require.Equal(t, 60, view.Load.MeetingMinutes)
	// …and committed carries it: the load chips read committed_minutes, and a
	// meetings-only day used to render «загрузка дня: 0:00 / 8ч» everywhere.
	require.Equal(t, 60, view.Load.CommittedMinutes, "meetings are commitments of the day")
	require.False(t, view.Load.Overloaded)
	for _, c := range view.Conflicts {
		require.NotEqual(t, "meeting", c.Kind) // nothing overlaps the meeting
	}
}

// TestWorkdayTimezoneWindow: «tz» moves the day into the viewer's zone — a
// +05:00 user gets their own day bounds and their own 09:00–18:00 working
// window (09:00+05 = 04:00Z), so a meeting the user sees at 14:00 local
// (09:00Z) lands on their calendar date, not on the UTC one. Without «tz»
// the historical UTC contract holds; an unknown zone is a 400.
func TestWorkdayTimezoneWindow(t *testing.T) {
	store := newCalendarWorkOSStore()
	mustCreateWorkdayCalendar(t, store, "cal-1", "reader")

	// Two meetings: A = 14:00–15:00 on 04.12 in Yekaterinburg (+05), stored
	// as 09:00–10:00Z; B = 20:00–21:00Z, which is already 01:00–02:00 on the
	// LOCAL 05.12 — the tz day boundary must move it out of the 04.12 view.
	meetStart := mustTime(t, "2026-12-04T09:00:00Z")
	meetEnd := mustTime(t, "2026-12-04T10:00:00Z")
	lateStart := mustTime(t, "2026-12-04T20:00:00Z")
	lateEnd := mustTime(t, "2026-12-04T21:00:00Z")
	seedWorkdayCalEvent(t, store, "cal-1", "tz-meet", "Созвон", meetStart, meetEnd, false, true)
	seedWorkdayCalEvent(t, store, "cal-1", "tz-late", "Поздний созвон", lateStart, lateEnd, false, true)

	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	day := "2026-12-04"
	status, body := workGet(t, server, "readertoken", "/v1/dashboard/workday?date="+day+"&tz=Asia/Yekaterinburg")
	require.Equal(t, 200, status, body)
	var view struct {
		Date   string `json:"date"`
		Blocks []struct {
			Title string    `json:"title"`
			Start time.Time `json:"start"`
			End   time.Time `json:"end"`
			Kind  string    `json:"kind"`
		} `json:"blocks"`
		Free []struct {
			Start time.Time `json:"start"`
			End   time.Time `json:"end"`
		} `json:"free"`
		Load struct {
			MeetingMinutes int `json:"meeting_minutes"`
		} `json:"load"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &view))
	require.Equal(t, day, view.Date)

	// The local-time meeting belongs to the viewer's 04.12 and keeps its
	// instants; the late-UTC one already belongs to the local 05.12.
	require.Len(t, view.Blocks, 1)
	require.Equal(t, "Созвон", view.Blocks[0].Title)
	require.Equal(t, meetStart, view.Blocks[0].Start)
	require.Equal(t, meetEnd, view.Blocks[0].End)

	// Free: the window 09:00–18:00 in +05 = 04:00Z–13:00Z, the meeting eats
	// 09:00–10:00Z inside it.
	require.Len(t, view.Free, 2)
	require.Equal(t, mustTime(t, day+"T04:00:00Z"), view.Free[0].Start)
	require.Equal(t, meetStart, view.Free[0].End)
	require.Equal(t, meetEnd, view.Free[1].Start)
	require.Equal(t, mustTime(t, day+"T13:00:00Z"), view.Free[1].End)
	require.Equal(t, 60, view.Load.MeetingMinutes)

	// The same day asked in UTC carries BOTH meetings — B sits on the UTC
	// 04.12 even though the +05 viewer sees it on their 05.12.
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/workday?date="+day)
	require.Equal(t, 200, status, body)
	var utcView struct {
		Blocks []struct {
			Title string `json:"title"`
		} `json:"blocks"`
		Calendar []struct {
			Title string `json:"title"`
		} `json:"calendar"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &utcView))
	require.Len(t, utcView.Blocks, 2)
	require.Len(t, utcView.Calendar, 2)

	// An unknown zone is a client error, not a silent UTC fallback.
	status, _ = workGet(t, server, "readertoken", "/v1/dashboard/workday?date="+day+"&tz=Mars/Olympus")
	require.Equal(t, 400, status)
}

// TestWorkdayMeetingConflictAndOverload: a task session overlapping a busy
// meeting raises the "meeting" conflict kind (one entry per pair), meetings
// never collide with each other in the plain overlap kind, and the load
// counts meeting minutes toward overload.
func TestWorkdayMeetingConflictAndOverload(t *testing.T) {
	store := newCalendarWorkOSStore()
	mustCreateWorkdayCalendar(t, store, "cal-1", "reader")

	day := "2026-12-07"
	meetStart := mustTime(t, day+"T10:00:00Z")
	meetEnd := mustTime(t, day+"T11:00:00Z")
	seedWorkdayCalEvent(t, store, "cal-1", "meet-1", "Совет", meetStart, meetEnd, false, true)
	// A second busy meeting overlapping the first: normal for calendars and
	// NOT an "overlap" conflict.
	seedWorkdayCalEvent(t, store, "cal-1", "meet-2", "Разбор", meetStart.Add(30*time.Minute), meetEnd.Add(30*time.Minute), false, true)
	// A long busy meeting pushing the day over capacity (clamped to the window).
	longStart := mustTime(t, day+"T12:00:00Z")
	longEnd := mustTime(t, day+"T18:00:00Z")
	seedWorkdayCalEvent(t, store, "cal-1", "meet-3", "Воркшоп", longStart, longEnd, false, true)

	blockStart := mustTime(t, day+"T10:30:00Z")
	blockEnd := mustTime(t, day+"T11:30:00Z")
	store.tasks["t-1"] = workTaskRow("t-1", "Подготовить отчёт", blockStart, blockEnd)

	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	status, body := workGet(t, server, "readertoken", "/v1/dashboard/workday?date="+day)
	require.Equal(t, 200, status, body)
	var view struct {
		Blocks []struct {
			TaskID string `json:"task_id"`
			Kind   string `json:"kind"`
		} `json:"blocks"`
		Load struct {
			ScheduledMinutes int  `json:"scheduled_minutes"`
			MeetingMinutes   int  `json:"meeting_minutes"`
			CommittedMinutes int  `json:"committed_minutes"`
			Overloaded       bool `json:"overloaded"`
		} `json:"load"`
		Conflicts []struct {
			Kind    string   `json:"kind"`
			Message string   `json:"message"`
			TaskIDs []string `json:"task_ids"`
		} `json:"conflicts"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &view))

	meetIDs := map[string]string{} // title → "cal-"+id
	for _, b := range view.Blocks {
		if b.Kind == "meeting" && b.TaskID != "" {
			meetIDs[b.TaskID] = b.TaskID
		}
	}
	require.Len(t, meetIDs, 3)

	// One meeting-kind conflict per (task, meeting) pair.
	meetings := []struct {
		kind    string
		message string
		taskIDs []string
	}{}
	for _, c := range view.Conflicts {
		if c.Kind == "meeting" {
			meetings = append(meetings, struct {
				kind    string
				message string
				taskIDs []string
			}{c.Kind, c.Message, c.TaskIDs})
		}
		require.NotEqual(t, "overlap", c.Kind, "meetings must not raise plain overlap conflicts")
	}
	// t-1 (10:30–11:30) overlaps «Совет» (10:00–11:00) and «Разбор» (10:30–11:30).
	require.Len(t, meetings, 2)
	messages := map[string]bool{}
	for _, m := range meetings {
		messages[m.message] = true
		require.Contains(t, m.message, "«Подготовить отчёт» перекрывает встречу")
		// Только настоящая задача: id встречи (cal-…) в ссылках задач рендерился
		// сырым айдишником; название встречи живёт в сообщении.
		require.Equal(t, []string{"t-1"}, m.taskIDs)
	}
	require.True(t, messages["«Подготовить отчёт» перекрывает встречу «Совет»"])
	require.True(t, messages["«Подготовить отчёт» перекрывает встречу «Разбор»"])

	// load: task block 60 + meetings clamped to 09:00–18:00 (60+60+360 = 480).
	require.Equal(t, 60, view.Load.ScheduledMinutes)
	require.Equal(t, 480, view.Load.MeetingMinutes)
	// Committed = sessions + meetings: 540 for the chips and the week cells.
	require.Equal(t, 540, view.Load.CommittedMinutes)
	// 60 + 0 + 480 > 480 → overloaded.
	require.True(t, view.Load.Overloaded)
}

// TestWorkdayWeekCellsCarryCalendar: the week view's day cells each get their
// day's occurrences.
func TestWorkdayWeekCellsCarryCalendar(t *testing.T) {
	store := newCalendarWorkOSStore()
	mustCreateWorkdayCalendar(t, store, "cal-1", "reader")

	monday := "2026-12-07"
	tuesday := "2026-12-08"
	seedWorkdayCalEvent(t, store, "cal-1", "m-mon", "Понедельник", mustTime(t, monday+"T09:00:00Z"), mustTime(t, monday+"T10:00:00Z"), false, true)
	seedWorkdayCalEvent(t, store, "cal-1", "m-tue", "Вторник", mustTime(t, tuesday+"T14:00:00Z"), mustTime(t, tuesday+"T15:00:00Z"), false, true)

	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	status, body := workGet(t, server, "readertoken", "/v1/dashboard/workday?date="+tuesday+"&span=week")
	require.Equal(t, 200, status, body)
	var week struct {
		Days []struct {
			Date     string `json:"date"`
			Calendar []struct {
				Title string `json:"title"`
			} `json:"calendar"`
			Load struct {
				MeetingMinutes int `json:"meeting_minutes"`
			} `json:"load"`
		} `json:"days"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &week))
	require.Len(t, week.Days, 7)
	require.Equal(t, monday, week.Days[0].Date)
	require.Len(t, week.Days[0].Calendar, 1)
	require.Equal(t, "Понедельник", week.Days[0].Calendar[0].Title)
	require.Equal(t, 60, week.Days[0].Load.MeetingMinutes)
	require.Len(t, week.Days[1].Calendar, 1)
	require.Equal(t, "Вторник", week.Days[1].Calendar[0].Title)
	for _, d := range week.Days[2:] {
		require.Empty(t, d.Calendar)
	}
}

// TestWorkdayFirstViewTriggersLazySync: a never-synced enabled calendar gets
// a background sync on the first workday GET (throttled), routed through the
// calendar engine registered in the process.
func TestWorkdayFirstViewTriggersLazySync(t *testing.T) {
	store := newCalendarWorkOSStore()
	mustCreateWorkdayCalendar(t, store, "cal-1", "reader")
	provider := &fakeCalendarProvider{events: []calendar.Event{
		{UID: "m1", Title: "Стендап", Start: mustTime(t, "2026-12-07T10:00:00Z"), End: mustTime(t, "2026-12-07T11:00:00Z"), Busy: true},
	}}
	engine := newCalendarSyncEngine(store, testMasterKey(), (&fakeCalendarFactory{provider: provider}).make, slog.New(slog.NewTextHandler(io.Discard, nil)))
	calendarSyncDefault.Store(engine)
	t.Cleanup(func() { calendarSyncDefault.Store(nil) })

	server := newWorkOSServer(t, store, nil)
	defer server.Close()

	status, body := workGet(t, server, "readertoken", "/v1/dashboard/workday?date=2026-12-07")
	require.Equal(t, 200, status, body)

	require.Eventually(t, func() bool {
		store.cal.mu.Lock()
		defer store.cal.mu.Unlock()
		return len(store.cal.marks) == 1
	}, 3*time.Second, 10*time.Millisecond)

	// The background sync filled the cache (Replace runs before the mark): a
	// fresh GET shows the meeting.
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/workday?date=2026-12-07")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, "Стендап")

	// The repeat GET is throttled — no second background sync.
	time.Sleep(50 * time.Millisecond)
	store.cal.mu.Lock()
	require.Len(t, store.cal.marks, 1)
	store.cal.mu.Unlock()
}
