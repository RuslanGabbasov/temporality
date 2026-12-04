package main

// Personal-effectiveness lookup of the direct chat turn
// (docs/conversational-runtime.md §6.6): «что мне осталось сделать сегодня»
// is answered from the user's own day plan — the same deterministic «Мой
// день» view the WorkOS page renders (buildWorkdayView) — not from a project
// task run. my_day is deliberately projectless: the plan is scoped to the
// conversation owner, so the lightweight tier stays available in a matrix
// thread before any project is bound (the incident this closes: the
// classifier routed the question into a project task and asked for a
// project).

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

// myDaySource is the read surface my_day needs. Production passes the
// *workspace.Store; tests wire canned rows (the real store needs Postgres).
type myDaySource interface {
	ListWorkTasks(ctx context.Context, f workspace.WorkTaskFilter) ([]workspace.WorkTask, error)
	ListWorkTaskBlocksBetween(ctx context.Context, start, end time.Time) ([]workspace.WorkTaskBlock, error)
	ListWorkspaceCalendars(ctx context.Context, userID string) ([]workspace.WorkspaceCalendar, error)
	ListWorkspaceCalendarEvents(ctx context.Context, userID string, from, to time.Time) ([]workspace.WorkspaceCalendarEvent, error)
	ListWorkTaskDependencies(ctx context.Context, taskID string) ([]workspace.WorkTaskDependency, error)
}

// buildConversationMyDayTools wires the personal lookup. Nil without an
// owner or a store: an anonymous conversation has no day plan to read.
func buildConversationMyDayTools(store myDaySource, conversation workspace.Conversation) []directTool {
	if store == nil || conversation.OwnerID == "" {
		return nil
	}
	return []directTool{{
		def: llm.ToolDef{
			Name:        "my_day",
			Description: "The user's own day plan: focus tasks with reasons, today's tasks, overdue work, unscheduled ready work, waiting/blocked expectations, scheduled blocks, calendar meetings, free windows, load and conflicts. Answers «what is left for me today», «my tasks», «my calendar» questions.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"date": map[string]any{"type": "string", "description": "Optional day as YYYY-MM-DD (defaults to today in the user's timezone)"},
				},
			},
		},
		run: func(ctx context.Context, args map[string]any) (string, error) {
			return runMyDayTool(ctx, store, conversation.OwnerID, directToolArgString(args, "date"))
		},
	}}
}

func runMyDayTool(ctx context.Context, store myDaySource, userID, date string) (string, error) {
	loc := myDayTimezone(ctx, store, userID)
	if strings.TrimSpace(date) == "" {
		date = time.Now().In(loc).Format("2006-01-02")
	}
	dayStart, dayEnd, err := workdayBounds(date, loc)
	if err != nil {
		return "", err
	}
	tasks, err := store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, Limit: 1000})
	if err != nil {
		return "", err
	}
	blocks, err := store.ListWorkTaskBlocksBetween(ctx, dayStart, dayEnd)
	if err != nil {
		return "", err
	}
	if blocks == nil {
		blocks = []workspace.WorkTaskBlock{}
	}
	calEvents, err := store.ListWorkspaceCalendarEvents(ctx, userID, dayStart, dayEnd)
	if err != nil {
		calEvents = nil
	}
	depCache := map[string][]workspace.WorkTaskDependency{}
	depLookup := func(taskID string) []workspace.WorkTaskDependency {
		if rows, ok := depCache[taskID]; ok {
			return rows
		}
		rows, _ := store.ListWorkTaskDependencies(ctx, taskID)
		depCache[taskID] = rows
		return rows
	}
	view, err := buildWorkdayView(userID, tasks, blocks, calEvents, depLookup, date, time.Now().UTC(), loc)
	if err != nil {
		return "", err
	}
	return formatMyDayView(view, loc)
}

// myDayTimezone resolves the display zone from the user's calendar settings —
// the same zone their calendar sync renders in. No calendars (or an unknown
// zone) degrade to UTC instead of failing the lookup.
func myDayTimezone(ctx context.Context, store myDaySource, userID string) *time.Location {
	calendars, err := store.ListWorkspaceCalendars(ctx, userID)
	if err == nil {
		name := ""
		for _, cal := range calendars {
			if cal.Enabled && cal.Timezone != "" {
				name = cal.Timezone
				break
			}
		}
		if name == "" && len(calendars) > 0 && calendars[0].Timezone != "" {
			name = calendars[0].Timezone
		}
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return time.UTC
}

// formatMyDayView renders the workday view as compact text the model reads in
// one glance: every section one line per item, times in the display zone,
// empty sections omitted. Titles and focus reasons stay as stored (Russian in
// practice) — the answering model translates if it needs to.
func formatMyDayView(view workdayView, loc *time.Location) (string, error) {
	var b strings.Builder
	var items bool
	fmt.Fprintf(&b, "Day %s (%s)\n", view.Date, loc.String())
	fmt.Fprintf(&b, "Load: capacity %dm, scheduled %dm, meetings %dm, estimated %dm, committed %dm",
		view.Load.CapacityMinutes, view.Load.ScheduledMinutes, view.Load.MeetingMinutes,
		view.Load.EstimatedMinutes, view.Load.CommittedMinutes)
	if view.Load.Overloaded {
		b.WriteString(", OVERLOADED")
	}
	b.WriteString("\n")

	if len(view.Focus) > 0 {
		items = true
		b.WriteString("Focus (ordered by consequences):\n")
		for i, f := range view.Focus {
			line := fmt.Sprintf("%d. [%s] «%s» (%s", i+1, f.Reason, f.Title, f.Status)
			if f.Priority != "" {
				line += ", " + f.Priority
			}
			if f.Deadline != nil {
				line += ", deadline " + f.Deadline.In(loc).Format("2006-01-02 15:04")
			}
			if f.EstimatedMinutes != nil {
				line += fmt.Sprintf(", est %dm", *f.EstimatedMinutes)
			}
			b.WriteString(line + ")\n")
		}
	}
	if len(view.Blocks) > 0 {
		items = true
		b.WriteString("Timeline:\n")
		for _, blk := range view.Blocks {
			fmt.Fprintf(&b, "- %s-%s %s «%s»\n",
				blk.Start.In(loc).Format("15:04"), blk.End.In(loc).Format("15:04"), blk.Kind, blk.Title)
		}
	}
	if len(view.Free) > 0 {
		spans := make([]string, 0, len(view.Free))
		for _, free := range view.Free {
			spans = append(spans, fmt.Sprintf("%s-%s",
				free.Start.In(loc).Format("15:04"), free.End.In(loc).Format("15:04")))
		}
		b.WriteString("Free windows (09:00-18:00): " + strings.Join(spans, ", ") + "\n")
	}
	section := func(name string, tasks []workspace.WorkTask) {
		if len(tasks) == 0 {
			return
		}
		items = true
		fmt.Fprintf(&b, "%s (%d):\n", name, len(tasks))
		for _, t := range tasks {
			line := "  - «" + t.Title + "» (" + t.Status
			if t.Priority != "" {
				line += ", " + t.Priority
			}
			if t.ScheduledStart != nil && t.ScheduledEnd != nil {
				line += fmt.Sprintf(", %s-%s",
					t.ScheduledStart.In(loc).Format("15:04"), t.ScheduledEnd.In(loc).Format("15:04"))
			}
			if t.Deadline != nil {
				line += ", deadline " + t.Deadline.In(loc).Format("2006-01-02 15:04")
			}
			if t.EstimatedMinutes != nil {
				line += fmt.Sprintf(", est %dm", *t.EstimatedMinutes)
			}
			if t.ProjectID != "" {
				line += ", project " + t.ProjectID
			}
			b.WriteString(line + ")\n")
		}
	}
	section("Today", view.Today)
	section("Overdue", view.Overdue)
	section("Unscheduled ready", view.Unscheduled)
	section("Waiting/blocked/delegated", view.Expectations)
	if len(view.Calendar) > 0 {
		items = true
		b.WriteString("Calendar:\n")
		for _, item := range view.Calendar {
			line := fmt.Sprintf("  - %s-%s «%s»",
				item.Start.In(loc).Format("15:04"), item.End.In(loc).Format("15:04"), item.Title)
			if item.AllDay {
				line += " (all-day)"
			}
			if !item.Busy {
				line += " (free)"
			}
			b.WriteString(line + "\n")
		}
	}
	if len(view.Conflicts) > 0 {
		items = true
		b.WriteString("Conflicts:\n")
		for _, conflict := range view.Conflicts {
			b.WriteString("  - " + conflict.Message + "\n")
		}
	}
	if !items {
		return fmt.Sprintf("Day %s (%s): no active tasks or meetings.", view.Date, loc.String()), nil
	}
	return capDirectToolResult(strings.TrimSpace(b.String())), nil
}
