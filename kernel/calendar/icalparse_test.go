package calendar

import (
	"fmt"
	"testing"
	"time"
)

// Golden expectations are UTC instants; tzdata must be available (Go loads
// IANA zones from the host, macOS ships them).

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("bad fixture time %q: %v", s, err)
	}
	return v
}

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("no tzdata for %q: %v", name, err)
	}
	return loc
}

func parseWindow(t *testing.T, ics string, from, to time.Time, loc *time.Location) []Event {
	t.Helper()
	if loc == nil {
		loc = time.UTC
	}
	return parseICalendar([]byte(ics), from, to, loc)
}

func assertStarts(t *testing.T, events []Event, want []string) {
	t.Helper()
	if len(events) != len(want) {
		t.Fatalf("got %d events, want %d: %+v", len(events), len(want), events)
	}
	for i, w := range want {
		if !events[i].Start.Equal(mustTime(t, w)) {
			t.Errorf("event %d start = %s, want %s", i, events[i].Start, w)
		}
	}
}

func wrapEvents(body string) string {
	return "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//test//EN\n" + body + "END:VCALENDAR\n"
}

func TestParseFoldingAndEscapes(t *testing.T) {
	ics := wrapEvents("BEGIN:VEVENT\n" +
		"UID:fold-1\n" +
		"DTSTAMP:20260101T000000Z\n" +
		"DTSTART:20261202T090000Z\n" +
		"DTEND:20261202T100000Z\n" +
		"SUMMARY:Первая стро\n" +
		" ка и\n" +
		"\t вторая\n" +
		"LOCATION:Комната 1\\, 2-й этаж\\; окно\\\\с\n" +
		"END:VEVENT\n" +
		"BEGIN:VEVENT\n" +
		"UID:notitle-1\n" +
		"DTSTART:20261202T110000Z\n" +
		"DTEND:20261202T120000Z\n" +
		"END:VEVENT\n" +
		"BEGIN:VEVENT\n" +
		"UID:esc-1\n" +
		"DTSTART:20261202T130000Z\n" +
		"DTEND:20261202T140000Z\n" +
		"SUMMARY:line1\\nline2\n" +
		"END:VEVENT\n")
	from := mustTime(t, "2026-12-01T00:00:00Z")
	to := mustTime(t, "2026-12-03T00:00:00Z")
	events := parseWindow(t, ics, from, to, nil)

	if len(events) != 3 {
		t.Fatalf("got %d events, want 3", len(events))
	}
	assertStarts(t, events, []string{
		"2026-12-02T09:00:00Z",
		"2026-12-02T11:00:00Z",
		"2026-12-02T13:00:00Z",
	})
	if want := "Первая строка и вторая"; events[0].Title != want {
		t.Errorf("folded title = %q, want %q", events[0].Title, want)
	}
	if want := "Комната 1, 2-й этаж; окно\\с"; events[0].Location != want {
		t.Errorf("location = %q, want %q", events[0].Location, want)
	}
	if want := unnamedEventTitle; events[1].Title != want {
		t.Errorf("missing summary title = %q, want %q", events[1].Title, want)
	}
	if want := "line1\nline2"; events[2].Title != want {
		t.Errorf("escaped title = %q, want %q", events[2].Title, want)
	}
}

func TestParseDateVsDateTimeAndFallbacks(t *testing.T) {
	ics := wrapEvents(`BEGIN:VEVENT
UID:allday-excl
DTSTART;VALUE=DATE:20261202
DTEND;VALUE=DATE:20261203
SUMMARY:All day explicit
END:VEVENT
BEGIN:VEVENT
UID:allday-noend
DTSTART;VALUE=DATE:20261205
SUMMARY:All day fallback
END:VEVENT
BEGIN:VEVENT
UID:timed-noend
DTSTART:20261202T090000Z
SUMMARY:Timed fallback
END:VEVENT
BEGIN:VEVENT
UID:timed-duration
DTSTART:20261202T090000Z
DURATION:PT2H30M
SUMMARY:Timed duration
END:VEVENT
BEGIN:VEVENT
UID:bare-date
DTSTART:20261206
SUMMARY:Bare date value
END:VEVENT
`)
	from := mustTime(t, "2026-12-01T00:00:00Z")
	to := mustTime(t, "2026-12-10T00:00:00Z")
	events := parseWindow(t, ics, from, to, nil)

	byUID := map[string]Event{}
	for _, ev := range events {
		byUID[ev.UID] = ev
	}
	if ev := byUID["allday-excl"]; !ev.AllDay ||
		!ev.Start.Equal(mustTime(t, "2026-12-02T00:00:00Z")) ||
		!ev.End.Equal(mustTime(t, "2026-12-03T00:00:00Z")) {
		t.Errorf("allday-excl = %+v, want AllDay with exclusive end 2026-12-03", ev)
	}
	if ev := byUID["allday-noend"]; !ev.AllDay ||
		!ev.End.Equal(mustTime(t, "2026-12-06T00:00:00Z")) {
		t.Errorf("allday-noend = %+v, want end +1 day", ev)
	}
	if ev := byUID["timed-noend"]; ev.AllDay ||
		!ev.End.Equal(mustTime(t, "2026-12-02T10:00:00Z")) {
		t.Errorf("timed-noend = %+v, want end +1h", ev)
	}
	if ev := byUID["timed-duration"]; !ev.End.Equal(mustTime(t, "2026-12-02T11:30:00Z")) {
		t.Errorf("timed-duration end = %s, want 11:30Z", ev.End)
	}
	if ev := byUID["bare-date"]; !ev.AllDay ||
		!ev.End.Equal(mustTime(t, "2026-12-07T00:00:00Z")) {
		t.Errorf("bare-date = %+v, want all-day with end +1 day", ev)
	}
}

func TestTZIDResolution(t *testing.T) {
	moscow := mustLoc(t, "Europe/Moscow")
	const evt = `BEGIN:VEVENT
UID:tz-1
DTSTART;TZID=%s:20261202T120000
DTEND;TZID=%s:20261202T130000
SUMMARY:tz
END:VEVENT
`
	from := mustTime(t, "2026-12-01T00:00:00Z")
	to := mustTime(t, "2026-12-03T00:00:00Z")

	cases := []struct {
		name  string
		tzid  string
		extra string // VTIMEZONE block
		loc   *time.Location
		want  string // UTC instant of the 12:00 local start
	}{
		{name: "iana", tzid: "Europe/Moscow", want: "2026-12-02T09:00:00Z"},
		{name: "windows-map", tzid: "Russian Standard Time", want: "2026-12-02T09:00:00Z"},
		{name: "windows-map-eastern", tzid: "Eastern Standard Time", want: "2026-12-02T17:00:00Z"},
		{
			name: "vtimezone-fallback",
			tzid: "Customized Time Zone",
			extra: "BEGIN:VTIMEZONE\r\nTZID:Customized Time Zone\r\nBEGIN:STANDARD\r\n" +
				"DTSTART:19700101T000000\r\nTZOFFSETFROM:+0200\r\nTZOFFSETTO:+0200\r\n" +
				"END:STANDARD\r\nEND:VTIMEZONE\r\n",
			want: "2026-12-02T10:00:00Z",
		},
		{name: "unknown-falls-to-cfg", tzid: "No Such Zone", loc: moscow, want: "2026-12-02T09:00:00Z"},
		{name: "unknown-default-utc", tzid: "No Such Zone", want: "2026-12-02T12:00:00Z"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ics := "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//test//EN\n" +
				tc.extra + fmt.Sprintf(evt, tc.tzid, tc.tzid) + "END:VCALENDAR\n"
			loc := tc.loc
			if loc == nil {
				loc = time.UTC
			}
			events := parseWindow(t, ics, from, to, loc)
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			if !events[0].Start.Equal(mustTime(t, tc.want)) {
				t.Errorf("start = %s, want %s", events[0].Start, tc.want)
			}
		})
	}

	t.Run("floating-uses-config-zone", func(t *testing.T) {
		ics := wrapEvents(`BEGIN:VEVENT
UID:float-1
DTSTART:20261202T120000
DTEND:20261202T130000
SUMMARY:floating
END:VEVENT
`)
		events := parseWindow(t, ics, from, to, moscow)
		if len(events) != 1 || !events[0].Start.Equal(mustTime(t, "2026-12-02T09:00:00Z")) {
			t.Errorf("floating start = %+v, want 09:00Z (Moscow wall noon)", events)
		}
	})

	t.Run("floating-defaults-to-utc", func(t *testing.T) {
		ics := wrapEvents(`BEGIN:VEVENT
UID:float-2
DTSTART:20261202T120000
DTEND:20261202T130000
SUMMARY:floating
END:VEVENT
`)
		events := parseWindow(t, ics, from, to, nil)
		if len(events) != 1 || !events[0].Start.Equal(mustTime(t, "2026-12-02T12:00:00Z")) {
			t.Errorf("floating start = %+v, want 12:00Z", events)
		}
	})
}

func TestTransparencyAndCancelled(t *testing.T) {
	ics := wrapEvents(`BEGIN:VEVENT
UID:transparent-1
DTSTART:20261202T090000Z
DTEND:20261202T100000Z
TRANSP:TRANSPARENT
SUMMARY:transparent
END:VEVENT
BEGIN:VEVENT
UID:free-1
DTSTART:20261202T110000Z
DTEND:20261202T120000Z
TRANSP:FREE
SUMMARY:free
END:VEVENT
BEGIN:VEVENT
UID:opaque-1
DTSTART:20261202T130000Z
DTEND:20261202T140000Z
TRANSP:OPAQUE
SUMMARY:opaque
END:VEVENT
BEGIN:VEVENT
UID:default-1
DTSTART:20261202T150000Z
DTEND:20261202T160000Z
SUMMARY:default
END:VEVENT
BEGIN:VEVENT
UID:cancelled-1
DTSTART:20261202T170000Z
DTEND:20261202T180000Z
STATUS:CANCELLED
SUMMARY:cancelled
END:VEVENT
`)
	from := mustTime(t, "2026-12-01T00:00:00Z")
	to := mustTime(t, "2026-12-03T00:00:00Z")
	events := parseWindow(t, ics, from, to, nil)

	if len(events) != 4 {
		t.Fatalf("got %d events, want 4 (cancelled skipped)", len(events))
	}
	busy := map[string]bool{}
	for _, ev := range events {
		busy[ev.UID] = ev.Busy
	}
	if busy["transparent-1"] || busy["free-1"] {
		t.Errorf("TRANSPARENT/FREE must be non-busy: %v", busy)
	}
	if !busy["opaque-1"] || !busy["default-1"] {
		t.Errorf("OPAQUE/default must be busy: %v", busy)
	}
	if _, ok := busy["cancelled-1"]; ok {
		t.Errorf("cancelled event must be skipped")
	}
}

func TestRRuleWeeklyByDay(t *testing.T) {
	ics := wrapEvents(`BEGIN:VEVENT
UID:weekly-1
DTSTART;TZID=Europe/Moscow:20260302T100000
DTEND;TZID=Europe/Moscow:20260302T110000
RRULE:FREQ=WEEKLY;BYDAY=MO,WE
SUMMARY:Планёрка
END:VEVENT
`)
	from := mustTime(t, "2026-03-01T00:00:00Z")
	to := mustTime(t, "2026-03-31T00:00:00Z")
	events := parseWindow(t, ics, from, to, nil)

	assertStarts(t, events, []string{
		"2026-03-02T07:00:00Z", "2026-03-04T07:00:00Z",
		"2026-03-09T07:00:00Z", "2026-03-11T07:00:00Z",
		"2026-03-16T07:00:00Z", "2026-03-18T07:00:00Z",
		"2026-03-23T07:00:00Z", "2026-03-25T07:00:00Z",
		"2026-03-30T07:00:00Z",
	})
	for i, ev := range events {
		if !ev.Recurring {
			t.Errorf("event %d not marked Recurring", i)
		}
		if !ev.End.Equal(ev.Start.Add(time.Hour)) {
			t.Errorf("event %d end = %s, want start+1h", i, ev.End)
		}
	}
}

func TestRRuleDailyIntervalCountUntil(t *testing.T) {
	t.Run("interval", func(t *testing.T) {
		ics := wrapEvents(`BEGIN:VEVENT
UID:daily-1
DTSTART:20260302T090000Z
DTEND:20260302T100000Z
RRULE:FREQ=DAILY;INTERVAL=2
SUMMARY:every other day
END:VEVENT
`)
		events := parseWindow(t, ics,
			mustTime(t, "2026-03-03T00:00:00Z"), mustTime(t, "2026-03-08T00:00:00Z"), nil)
		assertStarts(t, events, []string{
			"2026-03-04T09:00:00Z", "2026-03-06T09:00:00Z",
		})
	})

	t.Run("count", func(t *testing.T) {
		ics := wrapEvents(`BEGIN:VEVENT
UID:count-1
DTSTART:20260302T090000Z
DTEND:20260302T100000Z
RRULE:FREQ=DAILY;COUNT=3
SUMMARY:three times
END:VEVENT
`)
		events := parseWindow(t, ics,
			mustTime(t, "2026-03-01T00:00:00Z"), mustTime(t, "2026-03-31T00:00:00Z"), nil)
		assertStarts(t, events, []string{
			"2026-03-02T09:00:00Z", "2026-03-03T09:00:00Z", "2026-03-04T09:00:00Z",
		})
	})

	t.Run("until", func(t *testing.T) {
		ics := wrapEvents(`BEGIN:VEVENT
UID:until-1
DTSTART:20260302T090000Z
DTEND:20260302T100000Z
RRULE:FREQ=DAILY;UNTIL=20260304T090000Z
SUMMARY:until inclusive
END:VEVENT
`)
		events := parseWindow(t, ics,
			mustTime(t, "2026-03-01T00:00:00Z"), mustTime(t, "2026-03-31T00:00:00Z"), nil)
		assertStarts(t, events, []string{
			"2026-03-02T09:00:00Z", "2026-03-03T09:00:00Z", "2026-03-04T09:00:00Z",
		})
	})
}

func TestRRuleMonthlyByMonthDay(t *testing.T) {
	ics := wrapEvents(`BEGIN:VEVENT
UID:monthly-1
DTSTART:20260115T090000Z
DTEND:20260115T100000Z
RRULE:FREQ=MONTHLY;BYMONTHDAY=15
SUMMARY:payday
END:VEVENT
`)
	events := parseWindow(t, ics,
		mustTime(t, "2026-01-01T00:00:00Z"), mustTime(t, "2026-05-01T00:00:00Z"), nil)
	assertStarts(t, events, []string{
		"2026-01-15T09:00:00Z", "2026-02-15T09:00:00Z",
		"2026-03-15T09:00:00Z", "2026-04-15T09:00:00Z",
	})
}

func TestExdateRemoval(t *testing.T) {
	// EXDATE must match on the start instant in both Z and TZID forms.
	ics := wrapEvents(`BEGIN:VEVENT
UID:ex-1
DTSTART;TZID=Europe/Moscow:20260302T100000
DTEND;TZID=Europe/Moscow:20260302T110000
RRULE:FREQ=DAILY;COUNT=3
EXDATE;TZID=Europe/Moscow:20260303T100000
EXDATE:20260304T070000Z
SUMMARY:with exclusions
END:VEVENT
`)
	events := parseWindow(t, ics,
		mustTime(t, "2026-03-01T00:00:00Z"), mustTime(t, "2026-03-31T00:00:00Z"), nil)
	assertStarts(t, events, []string{"2026-03-02T07:00:00Z"})
}

func TestRdateAddition(t *testing.T) {
	ics := wrapEvents(`BEGIN:VEVENT
UID:rdate-1
DTSTART:20260302T090000Z
DTEND:20260302T100000Z
RDATE:20260305T090000Z,20260306T090000Z
SUMMARY:extra dates
END:VEVENT
`)
	events := parseWindow(t, ics,
		mustTime(t, "2026-03-01T00:00:00Z"), mustTime(t, "2026-03-31T00:00:00Z"), nil)
	assertStarts(t, events, []string{
		"2026-03-02T09:00:00Z", "2026-03-05T09:00:00Z", "2026-03-06T09:00:00Z",
	})
	for i, ev := range events {
		if !ev.Recurring {
			t.Errorf("event %d with RDATE not marked Recurring", i)
		}
		if !ev.End.Equal(ev.Start.Add(time.Hour)) {
			t.Errorf("event %d duration not preserved", i)
		}
	}
}

func TestRecurrenceIDOverride(t *testing.T) {
	ics := wrapEvents(`BEGIN:VEVENT
UID:ov-1
DTSTART:20260302T090000Z
DTEND:20260302T100000Z
RRULE:FREQ=DAILY;COUNT=3
SUMMARY:Серия
END:VEVENT
BEGIN:VEVENT
UID:ov-1
RECURRENCE-ID:20260303T090000Z
DTSTART:20260303T120000Z
DTEND:20260303T133000Z
SUMMARY:Перенесённая
END:VEVENT
BEGIN:VEVENT
UID:ov-1
RECURRENCE-ID:20260304T090000Z
STATUS:CANCELLED
END:VEVENT
`)
	events := parseWindow(t, ics,
		mustTime(t, "2026-03-01T00:00:00Z"), mustTime(t, "2026-03-31T00:00:00Z"), nil)

	if len(events) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(events), events)
	}
	assertStarts(t, events, []string{
		"2026-03-02T09:00:00Z", "2026-03-03T12:00:00Z",
	})
	if events[0].Title != "Серия" || events[0].Recurring != true {
		t.Errorf("base occurrence = %+v", events[0])
	}
	if events[1].Title != "Перенесённая" {
		t.Errorf("override title = %q", events[1].Title)
	}
	if want := mustTime(t, "2026-03-03T13:30:00Z"); !events[1].End.Equal(want) {
		t.Errorf("override end = %s, want %s", events[1].End, want)
	}
}

func TestExpansionCap(t *testing.T) {
	ics := wrapEvents(`BEGIN:VEVENT
UID:cap-1
DTSTART:20260302T000000Z
DTEND:20260302T000100Z
RRULE:FREQ=MINUTELY
SUMMARY:minutely
END:VEVENT
`)
	events := parseWindow(t, ics,
		mustTime(t, "2026-03-02T00:00:00Z"), mustTime(t, "2026-03-03T00:00:00Z"), nil)
	if len(events) != maxOccurrencesPerEvent {
		t.Fatalf("got %d events, want cap %d", len(events), maxOccurrencesPerEvent)
	}
	if !events[0].Start.Equal(mustTime(t, "2026-03-02T00:00:00Z")) {
		t.Errorf("first start = %s", events[0].Start)
	}
	// Truncated at the window edge: the earliest 1000 minute marks.
	last := mustTime(t, "2026-03-02T00:00:00Z").Add(time.Duration(maxOccurrencesPerEvent-1) * time.Minute)
	if !events[len(events)-1].Start.Equal(last) {
		t.Errorf("last start = %s, want %s", events[len(events)-1].Start, last)
	}
}

func TestMalformedRRuleDegrades(t *testing.T) {
	ics := wrapEvents(`BEGIN:VEVENT
UID:bad-1
DTSTART:20260302T090000Z
DTEND:20260302T100000Z
RRULE:FREQ=BOGUS
SUMMARY:broken rule
END:VEVENT
`)
	events := parseWindow(t, ics,
		mustTime(t, "2026-03-01T00:00:00Z"), mustTime(t, "2026-03-31T00:00:00Z"), nil)
	if len(events) != 1 {
		t.Fatalf("got %d events, want single degraded occurrence", len(events))
	}
	if !events[0].Start.Equal(mustTime(t, "2026-03-02T09:00:00Z")) {
		t.Errorf("start = %s", events[0].Start)
	}
	if events[0].Recurring {
		t.Errorf("degraded occurrence must not be marked Recurring")
	}

	// The degraded single occurrence is still window-filtered.
	events = parseWindow(t, ics,
		mustTime(t, "2026-04-01T00:00:00Z"), mustTime(t, "2026-04-30T00:00:00Z"), nil)
	if len(events) != 0 {
		t.Errorf("degraded occurrence outside the window leaked: %+v", events)
	}
}

func TestWindowOverlapAndSort(t *testing.T) {
	ics := wrapEvents(`BEGIN:VEVENT
UID:late-1
DTSTART:20260305T090000Z
DTEND:20260305T100000Z
SUMMARY:later
END:VEVENT
BEGIN:VEVENT
UID:span-1
DTSTART:20260301T200000Z
DTEND:20260302T040000Z
SUMMARY:starts before window
END:VEVENT
BEGIN:VEVENT
UID:touch-1
DTSTART:20260301T000000Z
DTEND:20260303T000000Z
SUMMARY:ends exactly at from
END:VEVENT
BEGIN:VEVENT
UID:at-to-1
DTSTART:20260310T000000Z
DTEND:20260310T010000Z
SUMMARY:starts exactly at to
END:VEVENT
`)
	// Window [Mar 3, Mar 10): span-1 ends Mar 2 (outside), touch-1 ends
	// exactly at from (excluded), at-to-1 starts exactly at to (excluded).
	events := parseWindow(t, ics,
		mustTime(t, "2026-03-03T00:00:00Z"), mustTime(t, "2026-03-10T00:00:00Z"), nil)
	assertStarts(t, events, []string{"2026-03-05T09:00:00Z"})

	// Window [Mar 2, Mar 10): touch-1 and span-1 both overlap the window
	// start (edge overlap allowed) and sort before late-1.
	events = parseWindow(t, ics,
		mustTime(t, "2026-03-02T00:00:00Z"), mustTime(t, "2026-03-10T00:00:00Z"), nil)
	assertStarts(t, events, []string{
		"2026-03-01T00:00:00Z",
		"2026-03-01T20:00:00Z",
		"2026-03-05T09:00:00Z",
	})
	if events[0].UID != "touch-1" || events[1].UID != "span-1" {
		t.Errorf("expected touch-1, span-1 sorted by Start, got %q, %q", events[0].UID, events[1].UID)
	}
}

func TestDeterministicOutput(t *testing.T) {
	ics := wrapEvents(`BEGIN:VEVENT
UID:b-1
DTSTART:20260302T100000Z
DTEND:20260302T110000Z
SUMMARY:B
END:VEVENT
BEGIN:VEVENT
UID:a-1
DTSTART:20260302T090000Z
DTEND:20260302T100000Z
SUMMARY:A
END:VEVENT
`)
	from := mustTime(t, "2026-03-01T00:00:00Z")
	to := mustTime(t, "2026-03-31T00:00:00Z")
	first := parseWindow(t, ics, from, to, nil)
	assertStarts(t, first, []string{
		"2026-03-02T09:00:00Z", "2026-03-02T10:00:00Z",
	})
	for i := 0; i < 20; i++ {
		again := parseWindow(t, ics, from, to, nil)
		for j := range first {
			a, b := first[j], again[j]
			if a.UID != b.UID || a.Title != b.Title || a.Location != b.Location ||
				a.AllDay != b.AllDay || a.Busy != b.Busy || a.Recurring != b.Recurring ||
				!a.Start.Equal(b.Start) || !a.End.Equal(b.End) {
				t.Fatalf("run %d: event %d differs: %+v vs %+v", i, j, a, b)
			}
		}
	}
}
