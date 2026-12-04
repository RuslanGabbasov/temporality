package main

// Инструменты ассистентского хода «люди и время» (docs/conversational-runtime.md,
// режим «собеседник-ассистент», фаза 2): планирование совместных встреч по
// календарям (find_slot) и однократное уведомление коллеги (notify_human).
//
// Границы режима: busy-данные коллег — только интервалы занятости, без
// названий и локаций (календарь коллеги читается, содержимое — нет); доставка
// notify_human — только после явного подтверждения пользователя в чате
// (получатель и текст показаны, ответ «да» получен): модель не может отправить
// уведомление молча. Адресат резолвится по справочнику организации (тот же
// каталог, что использует делегирование в UI).

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/calendar"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

// assistantPeopleStore is the directory + calendar read surface the people
// tools need. Production passes the *workspace.Store; tests wire canned rows
// (the real store needs Postgres).
type assistantPeopleStore interface {
	myDaySource
	ListUsers(ctx context.Context) ([]workspace.User, error)
}

// assistantNotifyFunc delivers one one-way notice — production wires
// Activities.NotifyChannel (the same delivery the run-level notify_human
// uses), tests capture the request.
type assistantNotifyFunc func(ctx context.Context, req kernelagent.NotifyChannelRequest) (kernelagent.NotificationDelivery, error)

// assistantNotifyTextCap bounds the notification body: a channel message is
// not a report, and long bodies get mangled by transports.
const assistantNotifyTextCap = 2000

// resolveAssistantUser maps a colleague mention («Иванов», «ivan@x»,
// «user:u-1») onto a workspace user: exact id/name/email first, then a unique
// substring match. found=false with candidates listed means ambiguous — the
// tool returns the shortlist instead of guessing.
func resolveAssistantUser(users []workspace.User, query string) (workspace.User, []workspace.User, bool) {
	q := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(query), "user:"))
	if q == "" {
		return workspace.User{}, nil, false
	}
	lower := strings.ToLower(q)
	var exact []workspace.User
	for _, u := range users {
		if !u.Active {
			continue
		}
		if strings.EqualFold(u.ID, q) || strings.EqualFold(u.Name, q) || strings.EqualFold(u.Email, q) {
			exact = append(exact, u)
		}
	}
	if len(exact) == 1 {
		return exact[0], nil, true
	}
	seen := map[string]bool{}
	var partial []workspace.User
	for _, u := range users {
		if !u.Active || seen[u.ID] {
			continue
		}
		if strings.Contains(strings.ToLower(u.Name), lower) || strings.Contains(strings.ToLower(u.Email), lower) {
			partial = append(partial, u)
			seen[u.ID] = true
		}
	}
	if len(partial) == 1 {
		return partial[0], nil, true
	}
	if len(partial) > 1 {
		return workspace.User{}, partial, false
	}
	if len(exact) > 1 {
		return workspace.User{}, exact, false
	}
	return workspace.User{}, nil, false
}

// formatAssistantUserCandidates renders an ambiguous shortlist for the model.
func formatAssistantUserCandidates(candidates []workspace.User) string {
	if len(candidates) > 5 {
		candidates = candidates[:5]
	}
	parts := make([]string, 0, len(candidates))
	for _, u := range candidates {
		entry := u.Name + " (" + u.ID
		if u.Email != "" {
			entry += ", " + u.Email
		}
		parts = append(parts, entry+")")
	}
	return strings.Join(parts, ", ")
}

// buildAssistantFindSlotTool answers «когда нам всем удобно встретиться»:
// busy intervals of the owner (calendar + own task blocks, with titles) and
// named colleagues (calendar only, intervals without titles), common free
// windows within 09:00–18:00, and candidate slots for a requested duration.
func buildAssistantFindSlotTool(store assistantPeopleStore, conversation workspace.Conversation) directTool {
	return directTool{
		def: llm.ToolDef{
			Name:        "find_slot",
			Description: "Find common free time for a meeting: busy intervals of the user and named colleagues for one day, common free windows within working hours 09:00-18:00, and candidate slots for a given duration. Call it once per day; colleague busy data shows intervals only, never titles or locations.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"date":             map[string]any{"type": "string", "description": "Day as YYYY-MM-DD (defaults to today in the user's timezone)"},
					"colleagues":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Colleague names or emails, e.g. [\"Иванов\", \"maria@x\"]"},
					"duration_minutes": map[string]any{"type": "integer", "description": "Meeting length; when given, the tool lists concrete candidate slots"},
				},
			},
		},
		run: func(ctx context.Context, args map[string]any) (string, error) {
			owner := conversation.OwnerID
			loc := myDayTimezone(ctx, store, owner)
			date := strings.TrimSpace(stringArg(args, "date"))
			if date == "" {
				date = time.Now().In(loc).Format("2006-01-02")
			}
			dayStart, dayEnd, err := workdayBounds(date, loc)
			if err != nil {
				return "", err
			}
			var colleagues []string
			if raw, ok := args["colleagues"].([]any); ok {
				for _, item := range raw {
					if name, ok := item.(string); ok && strings.TrimSpace(name) != "" {
						colleagues = append(colleagues, name)
					}
				}
			}
			users, err := store.ListUsers(ctx)
			if err != nil {
				return "", err
			}
			type participant struct {
				label     string
				self      bool
				ids       []string
				intervals []assistantInterval
				notes     []string
			}
			participants := []participant{{label: owner + " (you)", self: true}}
			for _, name := range colleagues {
				user, candidates, found := resolveAssistantUser(users, name)
				if !found {
					note := "not found in the user directory"
					if len(candidates) > 0 {
						note = "ambiguous, candidates: " + formatAssistantUserCandidates(candidates)
					}
					participants = append(participants, participant{label: name, notes: []string{note}})
					continue
				}
				participants = append(participants, participant{label: user.Name, ids: []string{user.ID}})
			}
			blocks, err := store.ListWorkTaskBlocksBetween(ctx, dayStart, dayEnd)
			if err != nil {
				blocks = nil
			}
			for i := range participants {
				p := &participants[i]
				if len(p.notes) > 0 {
					continue // unresolved colleague: nothing to read
				}
				userID := owner
				if !p.self {
					userID = p.ids[0]
				}
				calendars, err := store.ListWorkspaceCalendars(ctx, userID)
				if err != nil {
					calendars = nil
				}
				enabled := false
				for _, cal := range calendars {
					if cal.Enabled {
						enabled = true
						break
					}
				}
				if !enabled {
					p.notes = append(p.notes, "no enabled calendar sync — busy data unavailable")
					continue
				}
				events, err := store.ListWorkspaceCalendarEvents(ctx, userID, dayStart, dayEnd)
				if err != nil {
					events = nil
				}
				for _, e := range events {
					if e.AllDay || !e.End.After(e.Start) {
						continue
					}
					iv := assistantInterval{Start: e.Start, End: e.End}
					if p.self {
						iv.Title = e.Title
					}
					p.intervals = append(p.intervals, iv)
				}
				if p.self {
					for _, b := range blocks {
						if b.CreatedBy != owner || !b.End.After(b.Start) {
							continue
						}
						p.intervals = append(p.intervals, assistantInterval{Start: b.Start, End: b.End, Title: "task block"})
					}
				}
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Day %s (%s), working hours 09:00-18:00\n", date, loc.String())
			var all []assistantInterval
			for _, p := range participants {
				if len(p.notes) > 0 && len(p.intervals) == 0 {
					fmt.Fprintf(&b, "%s: %s\n", p.label, strings.Join(p.notes, "; "))
					continue
				}
				if len(p.intervals) == 0 {
					fmt.Fprintf(&b, "%s: no busy intervals\n", p.label)
					continue
				}
				sort.Slice(p.intervals, func(i, j int) bool { return p.intervals[i].Start.Before(p.intervals[j].Start) })
				parts := make([]string, 0, len(p.intervals))
				for _, iv := range p.intervals {
					entry := iv.Start.In(loc).Format("15:04") + "-" + iv.End.In(loc).Format("15:04")
					if iv.Title != "" {
						entry += " «" + iv.Title + "»"
					}
					parts = append(parts, entry)
					all = append(all, iv)
				}
				fmt.Fprintf(&b, "%s: %s\n", p.label, strings.Join(parts, ", "))
			}
			workStart := time.Date(dayStart.In(loc).Year(), dayStart.In(loc).Month(), dayStart.In(loc).Day(), 9, 0, 0, 0, loc)
			workEnd := time.Date(dayStart.In(loc).Year(), dayStart.In(loc).Month(), dayStart.In(loc).Day(), 18, 0, 0, 0, loc)
			free := assistantFreeWindows(all, workStart, workEnd)
			if len(free) == 0 {
				b.WriteString("Free windows: none within working hours\n")
			} else {
				parts := make([]string, 0, len(free))
				for _, iv := range free {
					parts = append(parts, iv.Start.In(loc).Format("15:04")+"-"+iv.End.In(loc).Format("15:04"))
				}
				b.WriteString("Free windows: " + strings.Join(parts, ", ") + "\n")
			}
			if minutes, ok := args["duration_minutes"].(float64); ok && minutes > 0 {
				duration := time.Duration(minutes) * time.Minute
				var candidates []string
				for _, iv := range free {
					for slot := iv.Start; slot.Add(duration).After(iv.Start) && !slot.Add(duration).After(iv.End) && len(candidates) < 8; slot = slot.Add(time.Hour) {
						candidates = append(candidates, slot.In(loc).Format("15:04")+"-"+slot.Add(duration).In(loc).Format("15:04"))
					}
					if len(candidates) >= 8 {
						break
					}
				}
				if len(candidates) == 0 {
					b.WriteString(fmt.Sprintf("Candidates for %.0fm: none fits the free windows\n", minutes))
				} else {
					b.WriteString(fmt.Sprintf("Candidates for %.0fm: %s\n", minutes, strings.Join(candidates, ", ")))
				}
			}
			return strings.TrimSpace(b.String()), nil
		},
	}
}

// assistantInterval is one busy span. Titles ride only on the owner's own
// entries — colleague data stays title-free.
type assistantInterval struct {
	Start, End time.Time
	Title      string
}

// assistantFreeWindows subtracts the merged busy spans from the working day.
func assistantFreeWindows(busy []assistantInterval, workStart, workEnd time.Time) []assistantInterval {
	spans := make([]assistantInterval, 0, len(busy))
	for _, iv := range busy {
		start, end := iv.Start, iv.End
		if end.Before(workStart) || !start.Before(workEnd) {
			continue
		}
		if start.Before(workStart) {
			start = workStart
		}
		if end.After(workEnd) {
			end = workEnd
		}
		spans = append(spans, assistantInterval{Start: start, End: end})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].Start.Before(spans[j].Start) })
	var merged []assistantInterval
	for _, iv := range spans {
		if n := len(merged); n > 0 && !iv.Start.After(merged[n-1].End) {
			if iv.End.After(merged[n-1].End) {
				merged[n-1].End = iv.End
			}
			continue
		}
		merged = append(merged, iv)
	}
	var free []assistantInterval
	cursor := workStart
	for _, iv := range merged {
		if iv.Start.After(cursor) {
			free = append(free, assistantInterval{Start: cursor, End: iv.Start})
		}
		if iv.End.After(cursor) {
			cursor = iv.End
		}
	}
	if cursor.Before(workEnd) {
		free = append(free, assistantInterval{Start: cursor, End: workEnd})
	}
	return free
}

// buildAssistantNotifyTool sends a one-way notification to a named colleague
// through their preferred channel (the run-level notify_human delivery).
// Подтверждение — контракт тула, не только промпта: без confirmed=true тул
// возвращает предложение на подтверждение, а не отправляет.
func buildAssistantNotifyTool(store assistantPeopleStore, conversation workspace.Conversation, projectID string, notify assistantNotifyFunc) directTool {
	return directTool{
		def: llm.ToolDef{
			Name:        "notify_human",
			Description: "Send a one-way notification to a named colleague through their preferred channel (Matrix, Telegram). CONFIRMATION REQUIRED: first show the user the recipient and the exact text in the chat; call with confirmed=true only after an explicit yes. Without confirmed=true nothing is sent — the tool returns the proposal.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"recipient": map[string]any{"type": "string", "description": "Colleague name or email, e.g. «Иванов» or maria@x"},
					"message":   map[string]any{"type": "string", "description": "The notification text, self-contained: what happened and what it means for the recipient"},
					"confirmed": map[string]any{"type": "boolean", "description": "True only after the user explicitly approved this exact recipient and text in the chat"},
				},
				"required": []string{"recipient", "message"},
			},
		},
		run: func(ctx context.Context, args map[string]any) (string, error) {
			recipient := strings.TrimSpace(stringArg(args, "recipient"))
			message := strings.TrimSpace(stringArg(args, "message"))
			if recipient == "" {
				return "", fmt.Errorf("recipient is required")
			}
			if message == "" {
				return "", fmt.Errorf("message is required")
			}
			if len([]rune(message)) > assistantNotifyTextCap {
				message = string([]rune(message)[:assistantNotifyTextCap])
			}
			users, err := store.ListUsers(ctx)
			if err != nil {
				return "", err
			}
			user, candidates, found := resolveAssistantUser(users, recipient)
			if !found {
				if len(candidates) > 0 {
					return fmt.Sprintf("recipient %q is ambiguous, ask the user to choose: %s", recipient, formatAssistantUserCandidates(candidates)), nil
				}
				return fmt.Sprintf("recipient %q not found in the user directory", recipient), nil
			}
			if args["confirmed"] != true {
				return fmt.Sprintf("NOT SENT — awaiting user confirmation. Recipient: %s. Text: «%s». Show this in the chat and re-issue notify_human with confirmed=true only after the user explicitly agrees.", user.Name, message), nil
			}
			if notify == nil {
				return "", fmt.Errorf("notification delivery is not available in this turn")
			}
			delivery, err := notify(ctx, kernelagent.NotifyChannelRequest{
				OneWay: true, Project: projectID,
				Recipient: "user:" + user.ID, ActorID: conversation.OwnerID,
				Question: message,
			})
			if err != nil {
				return "", err
			}
			switch delivery.Status {
			case "delivered", "queued":
				return fmt.Sprintf("sent to %s via %s (%s)", user.Name, delivery.Channel, delivery.Status), nil
			default:
				detail := delivery.Detail
				if detail == "" {
					detail = delivery.Status
				}
				return fmt.Sprintf("delivery to %s failed: %s — tell the user; do not retry silently", user.Name, detail), nil
			}
		},
	}
}

// buildAssistantCreateMeetingTool writes a meeting into the owner's own
// connected calendar. No confirmed flag by design: unlike notify_human this is
// a write to the user's own mailbox — the same trust level as create_task.
func buildAssistantCreateMeetingTool(create assistantMeetingFunc, conversation workspace.Conversation) directTool {
	return directTool{
		def: llm.ToolDef{
			Name:        "create_meeting",
			Description: "Create a meeting in the user's own connected calendar (Exchange). Writes the owner's calendar only — no invitations are sent to other people. For joint scheduling, agree on the time in chat (find_slot) and create one event in the user's calendar; the counterpart keeps their own planning.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title":    map[string]any{"type": "string", "description": "Meeting title as it should appear in the calendar"},
					"start":    map[string]any{"type": "string", "description": "Start time, RFC3339 with explicit offset, e.g. 2026-12-07T10:00:00+05:00"},
					"end":      map[string]any{"type": "string", "description": "End time, same format and offset as start"},
					"location": map[string]any{"type": "string", "description": "Optional location or conference link"},
					"busy":     map[string]any{"type": "boolean", "description": "Mark time as busy (default true)"},
				},
				"required": []string{"title", "start", "end"},
			},
		},
		run: func(ctx context.Context, args map[string]any) (string, error) {
			title := strings.TrimSpace(stringArg(args, "title"))
			startRaw := strings.TrimSpace(stringArg(args, "start"))
			endRaw := strings.TrimSpace(stringArg(args, "end"))
			if title == "" {
				return "", fmt.Errorf("title is required")
			}
			start, err := time.Parse(time.RFC3339, startRaw)
			if err != nil {
				return "", fmt.Errorf("start must be RFC3339 with an explicit offset, got %q", startRaw)
			}
			end, err := time.Parse(time.RFC3339, endRaw)
			if err != nil {
				return "", fmt.Errorf("end must be RFC3339 with an explicit offset, got %q", endRaw)
			}
			if !start.Before(end) {
				return "", fmt.Errorf("start must be before end")
			}
			busy := true
			if v, ok := args["busy"].(bool); ok {
				busy = v
			}
			if create == nil {
				return "", fmt.Errorf("calendar writing is not available in this turn")
			}
			uid, err := create(ctx, conversation.OwnerID, calendar.NewEvent{
				Title:    title,
				Location: strings.TrimSpace(stringArg(args, "location")),
				Start:    start,
				End:      end,
				Busy:     busy,
			})
			if err != nil {
				return "", err
			}
			endLabel := end.Format("02.01 15:04")
			if end.Format("2006-01-02") == start.Format("2006-01-02") {
				endLabel = end.Format("15:04")
			}
			return fmt.Sprintf("created: «%s» %s–%s (uid %s); появится в плане дня после ближайшей синхронизации — она запущена", title, start.Format("02.01 15:04"), endLabel, uid), nil
		},
	}
}
