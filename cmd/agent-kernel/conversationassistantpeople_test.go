package main

// Тесты тулов «люди и время» ассистентского хода: резолв коллеги по
// справочнику, find_slot (занятость, свободные окна, кандидаты, приватность —
// у коллег только интервалы), notify_human (подтверждение до отправки,
// честный отчёт о доставке).

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

// fakePeopleStore feeds the people tools canned rows: calendars and events
// are per-user (find_slot reads colleagues), the rest degrades to the plain
// my-day fake.
type fakePeopleStore struct {
	fakeMyDaySource
	users     []workspace.User
	calendars map[string][]workspace.WorkspaceCalendar
	events    map[string][]workspace.WorkspaceCalendarEvent
	blocks    []workspace.WorkTaskBlock
}

func (f *fakePeopleStore) ListUsers(context.Context) ([]workspace.User, error) {
	return f.users, nil
}

func (f *fakePeopleStore) ListWorkspaceCalendars(_ context.Context, userID string) ([]workspace.WorkspaceCalendar, error) {
	return f.calendars[userID], nil
}

func (f *fakePeopleStore) ListWorkspaceCalendarEvents(_ context.Context, userID string, _, _ time.Time) ([]workspace.WorkspaceCalendarEvent, error) {
	return f.events[userID], nil
}

func (f *fakePeopleStore) ListWorkTaskBlocksBetween(context.Context, time.Time, time.Time) ([]workspace.WorkTaskBlock, error) {
	return f.blocks, nil
}

func newFakePeopleStore() *fakePeopleStore {
	return &fakePeopleStore{
		users: []workspace.User{
			{ID: "u1", Name: "Габбасов Руслан", Email: "ruslan@x", Active: true},
			{ID: "u2", Name: "Иванов Иван", Email: "ivanov@x", Active: true},
			{ID: "u3", Name: "Иванова Мария", Email: "maria@x", Active: true},
			{ID: "u4", Name: "Уволенный", Email: "gone@x", Active: false},
		},
		calendars: map[string][]workspace.WorkspaceCalendar{},
		events:    map[string][]workspace.WorkspaceCalendarEvent{},
	}
}

func TestResolveAssistantUser(t *testing.T) {
	store := newFakePeopleStore()
	user, candidates, found := resolveAssistantUser(store.users, "Иванов Иван")
	require.True(t, found)
	require.Equal(t, "u2", user.ID)
	require.Empty(t, candidates)

	// Фамилия с несколькими активными совпадениями — неоднозначно, список кандидатов.
	_, candidates, found = resolveAssistantUser(store.users, "Иванов")
	require.False(t, found)
	require.Len(t, candidates, 2)

	// Email точным совпадением; неактивные не резолвятся.
	user, _, found = resolveAssistantUser(store.users, "maria@x")
	require.True(t, found)
	require.Equal(t, "u3", user.ID)
	_, _, found = resolveAssistantUser(store.users, "gone@x")
	require.False(t, found)

	// Префикс user: и пустой запрос.
	user, _, found = resolveAssistantUser(store.users, "user:u2")
	require.True(t, found)
	require.Equal(t, "u2", user.ID)
	_, _, found = resolveAssistantUser(store.users, "  ")
	require.False(t, found)
}

func TestFindSlotToolShowsBusyAndFreeWindows(t *testing.T) {
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC) // понедельник
	store := newFakePeopleStore()
	store.calendars["u1"] = []workspace.WorkspaceCalendar{{ID: "cal1", UserID: "u1", Timezone: "Asia/Tashkent", Enabled: true}}
	store.calendars["u2"] = []workspace.WorkspaceCalendar{{ID: "cal2", UserID: "u2", Enabled: true}}
	store.events["u1"] = []workspace.WorkspaceCalendarEvent{
		{ID: "e1", CalendarID: "cal1", Title: "Обед", Start: day.Add(6 * time.Hour), End: day.Add(7 * time.Hour), Busy: true}, // 11:00-12:00 +05
	}
	store.events["u2"] = []workspace.WorkspaceCalendarEvent{
		{ID: "e2", CalendarID: "cal2", Title: "СЕКРЕТНЫЙ РАЗБОР", Location: "кабинет 401", Start: day.Add(8 * time.Hour), End: day.Add(9 * time.Hour)}, // 13:00 +05
	}
	store.blocks = []workspace.WorkTaskBlock{
		{ID: "blk-1", TaskID: "t1", CreatedBy: "u1", Start: day.Add(10 * time.Hour), End: day.Add(11 * time.Hour)}, // 15:00-16:00 +05
		{ID: "blk-2", TaskID: "t1", CreatedBy: "u2", Start: day.Add(12 * time.Hour), End: day.Add(13 * time.Hour)}, // чужой блок — игнорируется
	}
	tool := buildAssistantFindSlotTool(store, workspace.Conversation{ID: "c1", OwnerID: "u1"})
	require.Equal(t, "find_slot", tool.def.Name)
	out, err := tool.run(context.Background(), map[string]any{
		"date": "2026-12-07", "colleagues": []any{"Иванов Иван"}, "duration_minutes": float64(60),
	})
	require.NoError(t, err)
	require.Contains(t, out, "Day 2026-12-07 (Asia/Tashkent)")
	// Своё — с названиями и блоками задач.
	require.Contains(t, out, "«Обед»")
	require.Contains(t, out, "«task block»")
	// Чужое — только интервалы: ни названия, ни локации.
	require.Contains(t, out, "Иванов Иван")
	require.Contains(t, out, "13:00-14:00")
	require.NotContains(t, out, "СЕКРЕТНЫЙ РАЗБОР")
	require.NotContains(t, out, "кабинет 401")
	// Свободные окна с учётом обоих календарей и своих блоков.
	require.Contains(t, out, "Free windows: 09:00-11:00, 12:00-13:00, 14:00-15:00, 16:00-18:00")
	require.Contains(t, out, "Candidates for 60m: 09:00-10:00, 10:00-11:00, 12:00-13:00, 14:00-15:00, 16:00-17:00, 17:00-18:00")
}

func TestFindSlotToolColleagueWithoutSyncAndAmbiguity(t *testing.T) {
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	store := newFakePeopleStore()
	store.calendars["u1"] = []workspace.WorkspaceCalendar{{ID: "cal1", UserID: "u1", Timezone: "Asia/Tashkent", Enabled: true}}
	store.events["u1"] = []workspace.WorkspaceCalendarEvent{
		{ID: "e1", CalendarID: "cal1", Title: "Синк", Start: day.Add(3 * time.Hour), End: day.Add(4 * time.Hour), Busy: true},
	}
	tool := buildAssistantFindSlotTool(store, workspace.Conversation{ID: "c1", OwnerID: "u1"})
	out, err := tool.run(context.Background(), map[string]any{
		"date": "2026-12-07", "colleagues": []any{"Иванов", "Несуществующий"},
	})
	require.NoError(t, err)
	require.Contains(t, out, "ambiguous")
	require.Contains(t, out, "Иванов Иван (u2")
	require.Contains(t, out, "Иванова Мария (u3")
	require.Contains(t, out, "Несуществующий: not found in the user directory")
	require.Contains(t, out, "Free windows: 09:00-18:00", "a busy owner entry plus missing colleagues still leaves the day open")
}

func TestNotifyToolRequiresConfirmation(t *testing.T) {
	store := newFakePeopleStore()
	var delivered []kernelagent.NotifyChannelRequest
	notify := func(_ context.Context, req kernelagent.NotifyChannelRequest) (kernelagent.NotificationDelivery, error) {
		delivered = append(delivered, req)
		return kernelagent.NotificationDelivery{Recipient: "u2", Channel: "matrix", Status: "delivered"}, nil
	}
	tool := buildAssistantNotifyTool(store, workspace.Conversation{ID: "c1", OwnerID: "u1"}, "p1", notify)
	require.Equal(t, "notify_human", tool.def.Name)

	// Без подтверждения ничего не уходит — тул возвращает предложение.
	out, err := tool.run(context.Background(), map[string]any{
		"recipient": "Иванов Иван", "message": "Я задержусь на 15 минут",
	})
	require.NoError(t, err)
	require.Contains(t, out, "NOT SENT")
	require.Contains(t, out, "Иванов Иван")
	require.Empty(t, delivered)

	// Подтверждение — доставка через ран-путь notify_human (OneWay).
	out, err = tool.run(context.Background(), map[string]any{
		"recipient": "Иванов Иван", "message": "Я задержусь на 15 минут", "confirmed": true,
	})
	require.NoError(t, err)
	require.Contains(t, out, "sent to Иванов Иван via matrix")
	require.Len(t, delivered, 1)
	require.True(t, delivered[0].OneWay)
	require.Equal(t, "user:u2", delivered[0].Recipient)
	require.Equal(t, "u1", delivered[0].ActorID)
	require.Equal(t, "p1", delivered[0].Project)
	require.Equal(t, "Я задержусь на 15 минут", delivered[0].Question)
}

func TestNotifyToolReportsDeliveryFailureAndAmbiguity(t *testing.T) {
	store := newFakePeopleStore()
	notify := func(context.Context, kernelagent.NotifyChannelRequest) (kernelagent.NotificationDelivery, error) {
		return kernelagent.NotificationDelivery{Recipient: "u2", Channel: "web", Status: "failed", Detail: "no outbound channel"}, nil
	}
	tool := buildAssistantNotifyTool(store, workspace.Conversation{ID: "c1", OwnerID: "u1"}, "", notify)
	out, err := tool.run(context.Background(), map[string]any{
		"recipient": "ivanov@x", "message": "текст", "confirmed": true,
	})
	require.NoError(t, err)
	require.Contains(t, out, "delivery to Иванов Иван failed: no outbound channel")

	// Неоднозначный получатель уходит списком кандидатов без доставки.
	out, err = tool.run(context.Background(), map[string]any{
		"recipient": "Иванов", "message": "текст", "confirmed": true,
	})
	require.NoError(t, err)
	require.Contains(t, out, "ambiguous")
	require.True(t, strings.Contains(out, "u2") && strings.Contains(out, "u3"))
}

func TestAssistantPeopleToolsRideTheAssistantTier(t *testing.T) {
	// docs/conversation-runtime-improvement.md §5.2: the conversation carries
	// READ tools and the Task Runtime entries only. Direct writes (create_task,
	// create_task_block, create_meeting, notify_human) left the conversation
	// tier — they ride a short run; the builders stay for the run-level tools.
	tools := buildConversationAssistantTools(nil, &workspace.Store{}, workspace.Conversation{ID: "c1", OwnerID: "u1"}, "", workspace.ConversationMessage{}, nil, nil)
	var names []string
	for _, tool := range tools {
		names = append(names, tool.def.Name)
	}
	require.Contains(t, names, "my_day")
	require.Contains(t, names, "find_slot")
	require.NotContains(t, names, "notify_human")
	for _, forbidden := range []string{"create_task", "create_task_block", "create_meeting", "notify_human"} {
		require.NotContains(t, names, forbidden, "no direct writes in the conversation")
	}
	for _, expected := range []string{"start_background_task", "continue_background_task", "add_run_instruction", "cancel_background_task", "get_task_details"} {
		require.Contains(t, names, expected, "the §6.1 task runtime contract")
	}
	require.NotContains(t, names, "task_status", "task_status needs a project scope")

	// With activities and no project: the projectless knowledge sweep is
	// added — and still no direct write comes back.
	tools = buildConversationAssistantTools(&kernelagent.Activities{}, &workspace.Store{}, workspace.Conversation{ID: "c1", OwnerID: "u1"}, "", workspace.ConversationMessage{}, nil, nil)
	names = names[:0]
	for _, tool := range tools {
		names = append(names, tool.def.Name)
	}
	require.Contains(t, names, "knowledge_search")
	require.NotContains(t, names, "notify_human")
	require.NotContains(t, names, "create_task")
	require.NotContains(t, names, "create_meeting")
}
