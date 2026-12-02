package calendar

// Shared iCalendar (RFC 5545) text parsing and recurrence expansion for the
// ICS subscription and CalDAV providers. The parser is hand-rolled (line
// unfolding, property parameters, component blocks) because the exact
// behaviors below — Windows TZID fallbacks, VTIMEZONE fixed-offset hints,
// floating times, DTEND/DURATION fallbacks — are easier to guarantee against
// a small purpose-built model than through a generic iCalendar library.
// Recurrence rules are expanded with teambition/rrule-go.

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/teambition/rrule-go"
)

// unnamedEventTitle is the SUMMARY fallback per the kernel contract.
const unnamedEventTitle = "(без названия)"

const (
	// maxOccurrencesPerEvent caps recurrence expansion for a single event;
	// series that would produce more are truncated at the window edge.
	maxOccurrencesPerEvent = 1000
	// maxRecurrenceIterations is a safety valve against pathological rules
	// (e.g. SECONDLY series started decades ago): total generator steps per
	// event, including occurrences skipped before the window.
	maxRecurrenceIterations = 200000
)

// windowsTZIDMap maps Windows time zone names (as found in TZID parameters of
// Outlook-produced ICS) to IANA zones. Used when the TZID itself is not an
// IANA name and no VTIMEZONE block describes it.
var windowsTZIDMap = map[string]string{
	"Russian Standard Time":          "Europe/Moscow",
	"GMT Standard Time":              "Europe/London",
	"W. Europe Standard Time":        "Europe/Berlin",
	"Central Europe Standard Time":   "Europe/Warsaw",
	"FLE Standard Time":              "Europe/Kiev",
	"Pacific Standard Time":          "America/Los_Angeles",
	"Mountain Standard Time":         "America/Denver",
	"Central Standard Time":          "America/Chicago",
	"Eastern Standard Time":          "America/New_York",
	"SA Pacific Standard Time":       "America/Bogota",
	"E. South America Standard Time": "America/Sao_Paulo",
	"Greenwich Standard Time":        "UTC",
	"Israel Standard Time":           "Asia/Jerusalem",
	"Turkey Standard Time":           "Europe/Istanbul",
	"Arabian Standard Time":          "Asia/Dubai",
	"India Standard Time":            "Asia/Kolkata",
	"China Standard Time":            "Asia/Shanghai",
	"Singapore Standard Time":        "Asia/Singapore",
	"Tokyo Standard Time":            "Asia/Tokyo",
	"AUS Eastern Standard Time":      "Australia/Sydney",
	"Korea Standard Time":            "Asia/Seoul",
}

// ---------------------------------------------------------------------------
// raw content lines

type icalProp struct {
	Name   string
	Params map[string][]string
	Value  string
}

// param returns the first value of a (case-insensitive) parameter.
func (p icalProp) param(name string) string {
	if vs := p.Params[name]; len(vs) > 0 {
		return vs[0]
	}
	return ""
}

// unfoldICalLines performs RFC 5545 line unfolding for CRLF and LF endings:
// continuation lines start with a single space or tab.
func unfoldICalLines(data []byte) []string {
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	raw := strings.Split(s, "\n")
	lines := make([]string, 0, len(raw))
	for _, l := range raw {
		if l == "" {
			continue
		}
		if (l[0] == ' ' || l[0] == '\t') && len(lines) > 0 {
			lines[len(lines)-1] += l[1:]
			continue
		}
		lines = append(lines, l)
	}
	return lines
}

// parseICalLine splits one unfolded line into name, parameters (quotes
// stripped, names upper-cased) and the raw (still escaped) value.
func parseICalLine(line string) (icalProp, bool) {
	i := 0
	for i < len(line) && line[i] != ';' && line[i] != ':' {
		i++
	}
	if i == 0 {
		return icalProp{}, false
	}
	name := strings.ToUpper(line[:i])
	params := map[string][]string{}
	for i < len(line) && line[i] == ';' {
		i++
		k := i
		for i < len(line) && line[i] != '=' && line[i] != ';' && line[i] != ':' {
			i++
		}
		if i >= len(line) || line[i] != '=' {
			return icalProp{}, false
		}
		key := strings.ToUpper(line[k:i])
		i++
		for {
			var v string
			if i < len(line) && line[i] == '"' {
				i++
				start := i
				for i < len(line) && line[i] != '"' {
					i++
				}
				v = line[start:i]
				if i < len(line) {
					i++
				}
			} else {
				start := i
				for i < len(line) && line[i] != ',' && line[i] != ';' && line[i] != ':' {
					i++
				}
				v = line[start:i]
			}
			params[key] = append(params[key], v)
			if i < len(line) && line[i] == ',' {
				i++
				continue
			}
			break
		}
	}
	if i >= len(line) || line[i] != ':' {
		return icalProp{}, false
	}
	return icalProp{Name: name, Params: params, Value: line[i+1:]}, true
}

// ---------------------------------------------------------------------------
// component tree

type icalComp struct {
	Name     string
	Props    []icalProp
	Children []*icalComp
}

func parseICalTree(lines []string) *icalComp {
	root := &icalComp{Name: ""}
	stack := []*icalComp{root}
	for _, line := range lines {
		p, ok := parseICalLine(line)
		if !ok {
			continue
		}
		cur := stack[len(stack)-1]
		switch p.Name {
		case "BEGIN":
			c := &icalComp{Name: strings.ToUpper(p.Value)}
			cur.Children = append(cur.Children, c)
			stack = append(stack, c)
		case "END":
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		default:
			cur.Props = append(cur.Props, p)
		}
	}
	return root
}

func findComps(root *icalComp, name string) []*icalComp {
	var out []*icalComp
	var walk func(*icalComp)
	walk = func(c *icalComp) {
		if c.Name == name {
			out = append(out, c)
		}
		for _, ch := range c.Children {
			walk(ch)
		}
	}
	walk(root)
	return out
}

func firstProp(c *icalComp, name string) (icalProp, bool) {
	for _, p := range c.Props {
		if p.Name == name {
			return p, true
		}
	}
	return icalProp{}, false
}

func allProps(c *icalComp, name string) []icalProp {
	var out []icalProp
	for _, p := range c.Props {
		if p.Name == name {
			out = append(out, p)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// value decoding

// unescapeICalText undoes RFC 5545 TEXT escaping: \n \N \, \; \\. Any
// other escaped character is preserved verbatim (backslash included) so
// sloppy producers cannot silently corrupt values.
func unescapeICalText(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 'n', 'N':
				b.WriteByte('\n')
			case '\\', ',', ';':
				b.WriteByte(s[i])
			default:
				b.WriteByte('\\')
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// parseUTCOffset parses TZOFFSETTO-style offsets: [+-]HHMM[SS].
func parseUTCOffset(s string) (int, bool) {
	s = strings.TrimSpace(s)
	sign := 1
	switch {
	case strings.HasPrefix(s, "+"):
		s = s[1:]
	case strings.HasPrefix(s, "-"):
		sign = -1
		s = s[1:]
	default:
		return 0, false
	}
	if len(s) != 4 && len(s) != 6 {
		return 0, false
	}
	h, err1 := strconv.Atoi(s[0:2])
	m, err2 := strconv.Atoi(s[2:4])
	sec := 0
	var err3 error
	if len(s) == 6 {
		sec, err3 = strconv.Atoi(s[4:6])
	}
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, false
	}
	return sign * (h*3600 + m*60 + sec), true
}

// icalTimeCtx resolves TZIDs and parses DATE / DATE-TIME property values.
type icalTimeCtx struct {
	fallback *time.Location            // Config.Timezone, defaults to UTC
	tzFixed  map[string]*time.Location // VTIMEZONE-derived fixed offsets
}

// locationFor implements the TZID resolution chain: Z/UTC → IANA →
// Windows-name map → VTIMEZONE fixed offset → Config.Timezone → UTC.
func (c *icalTimeCtx) locationFor(tzid string) *time.Location {
	tzid = strings.TrimSpace(tzid)
	if tzid == "" {
		return c.fallback
	}
	switch strings.ToUpper(tzid) {
	case "UTC", "GMT", "Z":
		return time.UTC
	}
	if loc, err := time.LoadLocation(tzid); err == nil {
		return loc
	}
	if iana, ok := windowsTZIDMap[tzid]; ok {
		if loc, err := time.LoadLocation(iana); err == nil {
			return loc
		}
	} else {
		for win, iana := range windowsTZIDMap {
			if strings.EqualFold(win, tzid) {
				if loc, err := time.LoadLocation(iana); err == nil {
					return loc
				}
				break
			}
		}
	}
	if loc, ok := c.tzFixed[tzid]; ok {
		return loc
	}
	for id, loc := range c.tzFixed {
		if strings.EqualFold(id, tzid) {
			return loc
		}
	}
	return c.fallback
}

// parseDateTime parses VALUE=DATE / DATE-TIME values. DATE values yield
// all-day=true; date-times with Z are UTC, with TZID use the resolved zone,
// floating values use the fallback zone.
func (c *icalTimeCtx) parseDateTime(p icalProp) (t time.Time, allDay bool, err error) {
	value := strings.TrimSpace(p.Value)
	isDate := strings.EqualFold(p.param("VALUE"), "DATE")
	loc := c.locationFor(p.param("TZID"))

	if isDate || (len(value) == 8 && !strings.ContainsAny(value, "T:")) {
		t, err = time.ParseInLocation("20060102", value, loc)
		return t, true, err
	}
	if strings.HasSuffix(value, "Z") {
		v := value[:len(value)-1]
		if i := strings.IndexByte(v, '.'); i >= 0 {
			v = v[:i]
		}
		t, err = time.ParseInLocation("20060102T150405", v, time.UTC)
		return t, false, err
	}
	// Tolerate fractional seconds from sloppy producers.
	if i := strings.IndexByte(value, '.'); i >= 0 {
		value = value[:i]
	}
	t, err = time.ParseInLocation("20060102T150405", value, loc)
	return t, false, err
}

// ---------------------------------------------------------------------------
// VEVENT extraction

type veventData struct {
	uid, title, location string
	start, end           time.Time
	allDay, busy         bool
	cancelled            bool
	recurrenceID         *time.Time
	rruleStr             string
	rdates, exdates      []time.Time
}

// buildVEvent converts a VEVENT component into veventData; nil when the
// component cannot be placed on the timeline at all (missing/unparseable
// DTSTART outside a pure recurrence cancellation, broken RECURRENCE-ID).
func buildVEvent(c *icalComp, ctx *icalTimeCtx) *veventData {
	ve := &veventData{title: unnamedEventTitle, busy: true}

	if p, ok := firstProp(c, "UID"); ok {
		ve.uid = unescapeICalText(strings.TrimSpace(p.Value))
	}
	if p, ok := firstProp(c, "SUMMARY"); ok {
		if s := unescapeICalText(strings.TrimSpace(p.Value)); s != "" {
			ve.title = s
		}
	}
	if p, ok := firstProp(c, "LOCATION"); ok {
		ve.location = unescapeICalText(strings.TrimSpace(p.Value))
	}
	if p, ok := firstProp(c, "STATUS"); ok {
		ve.cancelled = strings.EqualFold(strings.TrimSpace(p.Value), "CANCELLED")
	}
	if p, ok := firstProp(c, "TRANSP"); ok {
		switch strings.ToUpper(strings.TrimSpace(p.Value)) {
		case "TRANSPARENT", "FREE":
			ve.busy = false
		}
	}
	if p, ok := firstProp(c, "RECURRENCE-ID"); ok {
		t, _, err := ctx.parseDateTime(p)
		if err != nil {
			return nil // broken override: dropping it is safer than misplacing it
		}
		ve.recurrenceID = &t
	}
	if p, ok := firstProp(c, "RRULE"); ok {
		ve.rruleStr = strings.TrimSpace(p.Value)
	}
	for _, p := range allProps(c, "RDATE") {
		ve.rdates = append(ve.rdates, multiTimes(p, ctx)...)
	}
	for _, p := range allProps(c, "EXDATE") {
		ve.exdates = append(ve.exdates, multiTimes(p, ctx)...)
	}

	p, ok := firstProp(c, "DTSTART")
	if !ok {
		// Cancelled components — recurrence cancellations (RECURRENCE-ID +
		// STATUS:CANCELLED, legitimately without DTSTART) and cancelled
		// masters — only carry their cancellation semantics.
		if ve.cancelled {
			return ve
		}
		return nil
	}
	start, allDay, err := ctx.parseDateTime(p)
	if err != nil {
		if ve.cancelled {
			return ve
		}
		return nil
	}
	ve.start, ve.allDay = start, allDay

	ve.end = eventEnd(c, ctx, start, allDay)
	if ve.end.Before(ve.start) {
		ve.end = ve.start
	}
	return ve
}

// eventEnd resolves DTEND (exclusive), falling back to DTSTART+DURATION and
// then +1 day for all-day / +1 hour for timed events. Unparseable DTEND or
// DURATION degrade to the fallback rather than dropping the event.
func eventEnd(c *icalComp, ctx *icalTimeCtx, start time.Time, allDay bool) time.Time {
	if p, ok := firstProp(c, "DTEND"); ok {
		if end, _, err := ctx.parseDateTime(p); err == nil {
			return end
		}
	}
	if p, ok := firstProp(c, "DURATION"); ok {
		if d, err := parseICSDuration(strings.TrimSpace(p.Value)); err == nil {
			return start.Add(d)
		}
	}
	if allDay {
		return start.AddDate(0, 0, 1)
	}
	return start.Add(time.Hour)
}

// multiTimes parses a multi-valued RDATE/EXDATE property (comma-separated;
// PERIOD values contribute their start instant).
func multiTimes(p icalProp, ctx *icalTimeCtx) []time.Time {
	var out []time.Time
	for _, part := range strings.Split(p.Value, ",") {
		part = strings.TrimSpace(part)
		if i := strings.IndexByte(part, '/'); i >= 0 {
			part = part[:i]
		}
		if part == "" {
			continue
		}
		if t, _, err := ctx.parseDateTime(icalProp{Name: p.Name, Params: p.Params, Value: part}); err == nil {
			out = append(out, t)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// recurrence expansion

// expandSeries produces concrete occurrences of base overlapping [from, to).
// overrides (keyed by RECURRENCE-ID instant) replace or remove occurrences.
func expandSeries(base *veventData, overrides map[int64]*veventData, from, to time.Time) []Event {
	dur := base.end.Sub(base.start)
	if dur < 0 {
		dur = 0
	}
	var instants []time.Time
	expanded := false
	switch {
	case base.rruleStr != "":
		var ok bool
		instants, ok = expandRule(base, dur, from, to)
		expanded = ok
	default:
		// Non-recurring: DTSTART ∪ RDATE (− EXDATE) via the same Set walk.
		set := rrule.Set{}
		set.DTStart(base.start)
		set.RDate(base.start.Truncate(time.Second))
		for _, t := range base.rdates {
			set.RDate(t)
		}
		for _, t := range base.exdates {
			set.ExDate(t)
		}
		instants = walkSet(set.Iterator(), dur, from, to)
		expanded = len(base.rdates) > 0
	}
	// A malformed RRULE degrades to the single base occurrence, which is not
	// a product of recurrence expansion.
	recurring := expanded

	events := make([]Event, 0, len(instants))
	for _, s := range instants {
		if ov, ok := overrides[s.Truncate(time.Second).Unix()]; ok {
			if ov.cancelled {
				continue // RECURRENCE-ID + STATUS:CANCELLED removes the occurrence
			}
			ev := Event{
				UID:       ov.uid,
				Title:     ov.title,
				Location:  ov.location,
				Start:     ov.start,
				End:       ov.end,
				AllDay:    ov.allDay,
				Busy:      ov.busy,
				Recurring: recurring,
			}
			// A moved override is emitted only where it actually lands.
			if eventOverlaps(ev, from, to) {
				events = append(events, ev)
			}
			continue
		}
		ev := Event{
			UID:       base.uid,
			Title:     base.title,
			Location:  base.location,
			Start:     s,
			End:       s.Add(dur),
			AllDay:    base.allDay,
			Busy:      base.busy,
			Recurring: recurring,
		}
		// walkSet already filters, but the degraded malformed-RRULE path
		// bypasses it — filter uniformly.
		if eventOverlaps(ev, from, to) {
			events = append(events, ev)
		}
	}
	return events
}

// expandRule expands an RRULE (+RDATE/EXDATE) recurrence set. On a malformed
// rule it returns the single base occurrence with ok=false.
func expandRule(base *veventData, dur time.Duration, from, to time.Time) (instants []time.Time, ok bool) {
	opt, err := rrule.StrToROptionInLocation(base.rruleStr, base.start.Location())
	if err != nil {
		return []time.Time{base.start}, false
	}
	opt.Dtstart = base.start
	rule, err := rrule.NewRRule(*opt)
	if err != nil {
		return []time.Time{base.start}, false
	}
	set := rrule.Set{}
	set.DTStart(base.start)
	set.RRule(rule)
	for _, t := range base.rdates {
		set.RDate(t)
	}
	for _, t := range base.exdates {
		set.ExDate(t)
	}
	return walkSet(set.Iterator(), dur, from, to), true
}

// walkSet collects occurrence starts overlapping [from, to) in start order,
// enforcing the hard caps. The Set iterator is monotonically ascending and
// terminates, so the walk always ends.
func walkSet(next func() (time.Time, bool), dur time.Duration, from, to time.Time) []time.Time {
	var out []time.Time
	enumerated := 0
	for len(out) < maxOccurrencesPerEvent {
		s, ok := next()
		if !ok {
			break
		}
		enumerated++
		if enumerated > maxRecurrenceIterations {
			break
		}
		if !s.Before(to) {
			break
		}
		overlaps := s.Add(dur).After(from) || (dur == 0 && !s.Before(from))
		if !overlaps {
			continue
		}
		out = append(out, s)
	}
	return out
}

// ---------------------------------------------------------------------------
// entry point

// parseICalendar turns raw iCalendar text into concrete occurrences
// overlapping [from, to), sorted by start. VTIMEZONE/VTODO/VJOURNAL blocks are
// ignored except as TZ hints; STATUS:CANCELLED events are skipped.
func parseICalendar(data []byte, from, to time.Time, fallbackLoc *time.Location) []Event {
	events := []Event{}
	if !from.Before(to) {
		return events
	}
	if fallbackLoc == nil {
		fallbackLoc = time.UTC
	}

	root := parseICalTree(unfoldICalLines(data))
	ctx := &icalTimeCtx{fallback: fallbackLoc, tzFixed: map[string]*time.Location{}}

	// VTIMEZONE blocks are TZID hints of last resort: the TZOFFSETTO of the
	// STANDARD component is used as a fixed offset year-round, which
	// tolerates ±1h of seasonal drift for DST zones.
	for _, tz := range findComps(root, "VTIMEZONE") {
		p, ok := firstProp(tz, "TZID")
		if !ok {
			continue
		}
		tzid := strings.TrimSpace(p.Value)
		if tzid == "" {
			continue
		}
		std := findComps(tz, "STANDARD")
		if len(std) == 0 {
			std = findComps(tz, "DAYLIGHT")
		}
		for _, comp := range std {
			op, ok := firstProp(comp, "TZOFFSETTO")
			if !ok {
				continue
			}
			if off, ok := parseUTCOffset(op.Value); ok {
				ctx.tzFixed[tzid] = time.FixedZone(tzid, off)
				break
			}
		}
	}

	type overrideList struct {
		base      *veventData
		overrides map[int64]*veventData
	}
	seriesByUID := map[string]*overrideList{}
	var seriesOrder []string
	cancelledUIDs := map[string]bool{}

	for _, comp := range findComps(root, "VEVENT") {
		ve := buildVEvent(comp, ctx)
		if ve == nil {
			continue
		}
		if ve.recurrenceID == nil {
			if ve.cancelled {
				// A cancelled master cancels the whole series.
				if ve.uid != "" {
					cancelledUIDs[ve.uid] = true
				}
				continue
			}
			s := seriesByUID[ve.uid]
			if s == nil {
				s = &overrideList{overrides: map[int64]*veventData{}}
				seriesByUID[ve.uid] = s
				seriesOrder = append(seriesOrder, ve.uid)
			}
			if s.base == nil {
				s.base = ve
			}
			continue
		}
		if ve.uid == "" {
			continue
		}
		s := seriesByUID[ve.uid]
		if s == nil {
			s = &overrideList{overrides: map[int64]*veventData{}}
			seriesByUID[ve.uid] = s
			seriesOrder = append(seriesOrder, ve.uid)
		}
		key := ve.recurrenceID.Truncate(time.Second).Unix()
		if _, dup := s.overrides[key]; !dup {
			s.overrides[key] = ve
		}
	}

	for _, uid := range seriesOrder {
		s := seriesByUID[uid]
		if cancelledUIDs[uid] {
			continue
		}
		if s.base == nil {
			// Orphaned RECURRENCE-ID overrides (no master in the file):
			// emit them as standalone occurrences.
			keys := make([]int64, 0, len(s.overrides))
			for k := range s.overrides {
				keys = append(keys, k)
			}
			sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
			for _, k := range keys {
				ov := s.overrides[k]
				if ov.cancelled {
					continue
				}
				ev := Event{
					UID:       ov.uid,
					Title:     ov.title,
					Location:  ov.location,
					Start:     ov.start,
					End:       ov.end,
					AllDay:    ov.allDay,
					Busy:      ov.busy,
					Recurring: true,
				}
				if eventOverlaps(ev, from, to) {
					events = append(events, ev)
				}
			}
			continue
		}
		events = append(events, expandSeries(s.base, s.overrides, from, to)...)
	}

	sortEvents(events)
	return events
}
