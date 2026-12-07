package main

// Тесты календаря и time blocking Desktop-протокола (§4): маппинг collect*,
// команды блоков (POST/PATCH/DELETE) с событиями и зеркалом расписания,
// конфликты и предложения планирования поверх математики «Мой день».
// Паттерн workos_test.go: фейк-стор (fakeWorkOSStore + календарная
// поверхность), реальный RBAC gate и httptest.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// fakeDesktopCalendarStore — desktopStore поверх fakeWorkOSStore: задачи и
// блоки ведёт фейк Work OS (включая workOSStore-поверхность для зеркала
// расписания), календарные вхождения — по пользователю.
type fakeDesktopCalendarStore struct {
	*fakeWorkOSStore
	cal map[string][]workspace.WorkspaceCalendarEvent
}

var _ desktopStore = (*fakeDesktopCalendarStore)(nil)
var _ workOSStore = (*fakeDesktopCalendarStore)(nil)

func newFakeDesktopCalendarStore() *fakeDesktopCalendarStore {
	return &fakeDesktopCalendarStore{
		fakeWorkOSStore: newFakeWorkOSStore(),
		cal:             map[string][]workspace.WorkspaceCalendarEvent{},
	}
}

// ListWorkspaceCalendarEvents — фильтр по пользователю и окну, как в
// workspace.Store (пересечение [from, to), порядок по start).
func (f *fakeDesktopCalendarStore) ListWorkspaceCalendarEvents(_ context.Context, userID string, from, to time.Time) ([]workspace.WorkspaceCalendarEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkspaceCalendarEvent{}
	for _, e := range f.cal[userID] {
		if e.Start.Before(to) && e.End.After(from) {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out, nil
}

// Остальные разделы desktopStore календарю не касаются — пустые заглушки.
func (f *fakeDesktopCalendarStore) ListHumanRequests(context.Context, string, string, string, bool) ([]workspace.HumanRequest, error) {
	return []workspace.HumanRequest{}, nil
}

func (f *fakeDesktopCalendarStore) GetHumanRequest(context.Context, string) (workspace.HumanRequest, error) {
	return workspace.HumanRequest{}, workspace.ErrNotFound
}

func (f *fakeDesktopCalendarStore) AnswerHumanRequest(context.Context, string, string, string) (workspace.HumanRequest, bool, error) {
	return workspace.HumanRequest{}, false, workspace.ErrNotFound
}

func (f *fakeDesktopCalendarStore) ListArtifactsVisible(context.Context, []string) ([]workspace.Artifact, error) {
	return []workspace.Artifact{}, nil
}

func (f *fakeDesktopCalendarStore) GetArtifactRange(context.Context, string, int, int) (workspace.Artifact, error) {
	return workspace.Artifact{}, workspace.ErrNotFound
}

func (f *fakeDesktopCalendarStore) ListArtifactVersions(context.Context, string) ([]workspace.ArtifactVersion, error) {
	return []workspace.ArtifactVersion{}, nil
}

func (f *fakeDesktopCalendarStore) ListRunsByActor(context.Context, string, int) ([]workspace.Run, error) {
	return []workspace.Run{}, nil
}

func (f *fakeDesktopCalendarStore) ListRunsByAgent(context.Context, string, int) ([]workspace.Run, error) {
	return []workspace.Run{}, nil
}

// fakeDesktopCalendarSink — журнал событий Desktop (durable outbox).
type fakeDesktopCalendarSink struct {
	mu     sync.Mutex
	events []observation.Event
}

func (f *fakeDesktopCalendarSink) Enqueue(_ context.Context, ev observation.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, ev)
	return nil
}

func (f *fakeDesktopCalendarSink) types() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.events))
	for _, ev := range f.events {
		out = append(out, ev.Type)
	}
	return out
}

func (f *fakeDesktopCalendarSink) last() observation.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.events) == 0 {
		return observation.Event{}
	}
	return f.events[len(f.events)-1]
}

func newDesktopCalendarServer(t *testing.T, store desktopStore, sink desktopEventSink) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nwritertoken:writer:writer:*\ninternaltoken:kernel-internal:operator:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	d := &desktopAPI{store: store, events: sink, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	d.registerDesktopCalendarRoutes(mux, gate)
	return httptest.NewServer(gate.Authenticate(mux))
}

// ---- фикстуры ----

// calTestDay — «сегодня» в UTC с границами и почасовыми помощниками.
type calTestDay struct {
	date  string
	start time.Time
	end   time.Time
}

func newCalTestDay() calTestDay {
	now := time.Now().UTC()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return calTestDay{date: start.Format("2006-01-02"), start: start, end: start.AddDate(0, 0, 1)}
}

func (d calTestDay) at(hour, min int) time.Time {
	return time.Date(d.start.Year(), d.start.Month(), d.start.Day(), hour, min, 0, 0, time.UTC)
}

func (d calTestDay) rfc3339(t time.Time) string { return t.Format(time.RFC3339) }

// seedCalTask кладёт задачу в фейк напрямую (HTTP-create тут не нужен).
func seedCalTask(f *fakeDesktopCalendarStore, task workspace.WorkTask) {
	copy := task
	f.tasks[task.ID] = &copy
}

func seedCalBlock(f *fakeDesktopCalendarStore, b workspace.WorkTaskBlock) {
	copy := b
	f.blocks[b.ID] = &copy
}

func desktopCalendarAPI(store desktopStore, sink desktopEventSink) *desktopAPI {
	return &desktopAPI{store: store, events: sink, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// ---- collect: маппинг снимка ----

func TestDesktopCalendarCollectEvents(t *testing.T) {
	store := newFakeDesktopCalendarStore()
	day := newCalTestDay()
	store.cal["reader"] = []workspace.WorkspaceCalendarEvent{
		{ID: "ce-1", CalendarID: "cal-work", UID: "u1", Title: "Стендап",
			Start: day.at(10, 0), End: day.at(10, 30), Busy: true},
		// прозрачное (busy=false) повторяющееся событие — тоже в снимке
		{ID: "ce-2", CalendarID: "cal-life", UID: "u2", Title: "День рождения",
			Location: "дома", Start: day.at(0, 0), End: day.end, AllDay: true, Recurring: true},
		// за окном ±90 дней — не возвращается
		{ID: "ce-far", CalendarID: "cal-work", UID: "u3", Title: "Далёкое",
			Start: day.end.AddDate(0, 0, 200), End: day.end.AddDate(0, 0, 200).Add(time.Hour), Busy: true},
	}
	store.cal["writer"] = []workspace.WorkspaceCalendarEvent{
		{ID: "ce-foreign", CalendarID: "cal-w", UID: "u4", Title: "Чужое",
			Start: day.at(11, 0), End: day.at(12, 0), Busy: true},
	}

	events, err := desktopCalendarAPI(store, nil).collectCalendarEvents(context.Background(), "reader")
	require.NoError(t, err)
	require.Len(t, events, 2)

	require.Equal(t, "ce-2", events[0].ID) // порядок по start
	require.Equal(t, "День рождения", events[0].Title)
	require.Equal(t, "cal-life", events[0].CalendarID)
	require.Equal(t, "дома", events[0].Location)
	require.True(t, events[0].AllDay)
	require.True(t, events[0].Recurring)

	require.Equal(t, "ce-1", events[1].ID)
	require.Equal(t, "Стендап", events[1].Title)
	require.Equal(t, "cal-work", events[1].CalendarID)
	require.True(t, events[1].Start.Equal(day.at(10, 0)))
	require.True(t, events[1].End.Equal(day.at(10, 30)))
	require.False(t, events[1].AllDay)
	require.False(t, events[1].Recurring)
}

func TestDesktopCalendarCollectTimeBlocks(t *testing.T) {
	store := newFakeDesktopCalendarStore()
	day := newCalTestDay()
	seedCalTask(store, workspace.WorkTask{ID: "task-a", Title: "Отчёт",
		Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader"})
	seedCalTask(store, workspace.WorkTask{ID: "task-f", Title: "Чужая",
		Status: workspace.WorkStatusReady, OwnerID: "writer", CreatedBy: "writer"})
	seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-1", TaskID: "task-a",
		Start: day.at(10, 0), End: day.at(11, 0), Kind: "task", Note: "Черновик отчёта"})
	seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-2", TaskID: "task-a",
		Start: day.at(11, 0), End: day.at(12, 0), Kind: "focus"})
	seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-3", TaskID: "task-f",
		Start: day.at(10, 0), End: day.at(11, 0), Kind: "task"})
	seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-4", TaskID: "task-gone",
		Start: day.at(13, 0), End: day.at(14, 0), Kind: "task"})
	seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-5", TaskID: "task-a",
		Start: day.end.AddDate(0, 0, 200), End: day.end.AddDate(0, 0, 200).Add(time.Hour), Kind: "task"})

	blocks, err := desktopCalendarAPI(store, nil).collectTimeBlocks(context.Background(), "reader")
	require.NoError(t, err)
	require.Len(t, blocks, 2)

	require.Equal(t, "blk-1", blocks[0].ID)
	require.Equal(t, "Черновик отчёта", blocks[0].Title) // note в приоритете
	require.Equal(t, "task-a", blocks[0].TaskID)
	require.Equal(t, "task", blocks[0].Kind)
	require.Equal(t, "Черновик отчёта", blocks[0].Note)
	require.False(t, blocks[0].Focus)

	require.Equal(t, "blk-2", blocks[1].ID)
	require.Equal(t, "Отчёт", blocks[1].Title) // note пуст — название задачи
	require.Equal(t, "focus", blocks[1].Kind)
	require.True(t, blocks[1].Focus)
}

// ---- POST /v1/desktop/time-blocks ----

func TestDesktopTimeBlockCreate(t *testing.T) {
	store := newFakeDesktopCalendarStore()
	sink := &fakeDesktopCalendarSink{}
	server := newDesktopCalendarServer(t, store, sink)
	defer server.Close()
	day := newCalTestDay()
	seedCalTask(store, workspace.WorkTask{ID: "task-a", Title: "Отчёт",
		Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader"})

	body := fmt.Sprintf(`{"title":"Фокус: отчёт","start":%q,"end":%q,"task_id":"task-a","focus":true}`,
		day.rfc3339(day.at(10, 0)), day.rfc3339(day.at(12, 0)))
	status, raw := workPost(t, server, "readertoken", "/v1/desktop/time-blocks", body)
	require.Equal(t, 201, status, raw)
	var created struct {
		TimeBlock desktopTimeBlock `json:"time_block"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &created))
	tb := created.TimeBlock
	require.True(t, strings.HasPrefix(tb.ID, "blk-"))
	require.Equal(t, "Фокус: отчёт", tb.Title)
	require.Equal(t, "task-a", tb.TaskID)
	require.True(t, tb.Start.Equal(day.at(10, 0)))
	require.True(t, tb.End.Equal(day.at(12, 0)))
	require.True(t, tb.Focus)
	require.Equal(t, "focus", tb.Kind)

	// строка work_task_block
	row, ok := store.blocks[tb.ID]
	require.True(t, ok)
	require.Equal(t, "Фокус: отчёт", row.Note)
	require.Equal(t, "reader", row.CreatedBy)

	// зеркало ScheduledStart/ScheduledEnd задачи (§7.2) и lift ready → scheduled
	task := store.tasks["task-a"]
	require.NotNil(t, task.ScheduledStart)
	require.True(t, task.ScheduledStart.Equal(day.at(10, 0)))
	require.True(t, task.ScheduledEnd.Equal(day.at(12, 0)))
	require.Equal(t, workspace.WorkStatusScheduled, task.Status)

	// событие журнала
	require.Equal(t, []string{"calendar.time_block_created"}, sink.types())
	require.Equal(t, "task-a", sink.last().Data["task_id"])
	require.Equal(t, tb.ID, sink.last().Data["time_block_id"])

	// обычный (не фокус) блок: kind "task"
	body = fmt.Sprintf(`{"title":"Подготовка","start":%q,"end":%q,"task_id":"task-a"}`,
		day.rfc3339(day.at(13, 0)), day.rfc3339(day.at(14, 0)))
	status, raw = workPost(t, server, "readertoken", "/v1/desktop/time-blocks", body)
	require.Equal(t, 201, status, raw)
	require.NoError(t, json.Unmarshal([]byte(raw), &created))
	require.False(t, created.TimeBlock.Focus)
	require.Equal(t, "task", created.TimeBlock.Kind)
}

func TestDesktopTimeBlockCreateValidation(t *testing.T) {
	store := newFakeDesktopCalendarStore()
	sink := &fakeDesktopCalendarSink{}
	server := newDesktopCalendarServer(t, store, sink)
	defer server.Close()
	day := newCalTestDay()
	seedCalTask(store, workspace.WorkTask{ID: "task-a", Title: "Отчёт",
		Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader"})
	seedCalTask(store, workspace.WorkTask{ID: "task-f", Title: "Чужая",
		Status: workspace.WorkStatusReady, OwnerID: "writer", CreatedBy: "writer"})
	start, end := day.rfc3339(day.at(10, 0)), day.rfc3339(day.at(11, 0))

	// блок без задачи (free) требует title — fallback на название задачи нет
	status, raw := workPost(t, server, "readertoken", "/v1/desktop/time-blocks",
		fmt.Sprintf(`{"title":"","start":%q,"end":%q}`, start, end))
	require.Equal(t, 422, status, raw)
	require.Contains(t, raw, "title")

	// пустой/пробельный task_id — тоже free-блок, title тоже обязателен
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/time-blocks",
		fmt.Sprintf(`{"title":"  ","start":%q,"end":%q,"task_id":"  "}`, start, end))
	require.Equal(t, 422, status)

	// end == start
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/time-blocks",
		fmt.Sprintf(`{"title":"X","start":%q,"end":%q,"task_id":"task-a"}`, start, start))
	require.Equal(t, 422, status)

	// end раньше start
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/time-blocks",
		fmt.Sprintf(`{"title":"X","start":%q,"end":%q,"task_id":"task-a"}`, end, start))
	require.Equal(t, 422, status)

	// границы обязательны
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/time-blocks",
		`{"title":"X","task_id":"task-a"}`)
	require.Equal(t, 422, status)

	// длиннее суток — норма workBlockWindow
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/time-blocks",
		fmt.Sprintf(`{"title":"X","start":%q,"end":%q,"task_id":"task-a"}`,
			start, day.rfc3339(day.at(10, 0).Add(25*time.Hour))))
	require.Equal(t, 422, status)

	// задача не существует
	status, raw = workPost(t, server, "readertoken", "/v1/desktop/time-blocks",
		fmt.Sprintf(`{"title":"X","start":%q,"end":%q,"task_id":"task-nope"}`, start, end))
	require.Equal(t, 422, status, raw)
	require.Contains(t, raw, "не найдена")

	// чужая задача недоступна
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/time-blocks",
		fmt.Sprintf(`{"title":"X","start":%q,"end":%q,"task_id":"task-f"}`, start, end))
	require.Equal(t, 422, status)

	// битый JSON
	status, _ = workPost(t, server, "readertoken", "/v1/desktop/time-blocks", `{not json`)
	require.Equal(t, 400, status)

	// ничего не создано и событий нет
	require.Empty(t, store.blocks)
	require.Empty(t, sink.types())
}

// ---- free-блоки (§4.4 «выделение времени для сосредоточенной работы») ----

func TestDesktopTimeBlockCreateFree(t *testing.T) {
	store := newFakeDesktopCalendarStore()
	sink := &fakeDesktopCalendarSink{}
	server := newDesktopCalendarServer(t, store, sink)
	defer server.Close()
	day := newCalTestDay()
	seedCalTask(store, workspace.WorkTask{ID: "task-a", Title: "Отчёт",
		Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader"})

	// free-блок: без task_id, kind focus (focus=true), владелец — создатель
	body := fmt.Sprintf(`{"title":"Фокус: отчёт","start":%q,"end":%q,"focus":true}`,
		day.rfc3339(day.at(9, 0)), day.rfc3339(day.at(11, 0)))
	status, raw := workPost(t, server, "readertoken", "/v1/desktop/time-blocks", body)
	require.Equal(t, 201, status, raw)
	var created struct {
		TimeBlock desktopTimeBlock `json:"time_block"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &created))
	tb := created.TimeBlock
	require.Empty(t, tb.TaskID)
	require.Equal(t, "Фокус: отчёт", tb.Title)
	require.Equal(t, "focus", tb.Kind)
	require.True(t, tb.Focus)

	row := store.blocks[tb.ID]
	require.NotNil(t, row)
	require.Empty(t, row.TaskID)
	require.Equal(t, "reader", row.UserID)
	require.Equal(t, "reader", row.CreatedBy)

	// зеркало ScheduledStart/ScheduledEnd задачи не тронуто — оно только для
	// блоков с task_id (§7.2)
	task := store.tasks["task-a"]
	require.Nil(t, task.ScheduledStart)
	require.Nil(t, task.ScheduledEnd)
	require.Equal(t, workspace.WorkStatusReady, task.Status)

	require.Equal(t, []string{"calendar.time_block_created"}, sink.types())
	require.Equal(t, "", sink.last().Data["task_id"])
	require.Equal(t, tb.ID, sink.last().Data["time_block_id"])

	// focus=false → kind "buffer"
	body = fmt.Sprintf(`{"title":"Перерыв","start":%q,"end":%q}`,
		day.rfc3339(day.at(12, 0)), day.rfc3339(day.at(12, 30)))
	status, raw = workPost(t, server, "readertoken", "/v1/desktop/time-blocks", body)
	require.Equal(t, 201, status, raw)
	require.NoError(t, json.Unmarshal([]byte(raw), &created))
	require.Equal(t, "buffer", created.TimeBlock.Kind)
	require.False(t, created.TimeBlock.Focus)
}

func TestDesktopTimeBlockFreeSelfScope(t *testing.T) {
	store := newFakeDesktopCalendarStore()
	sink := &fakeDesktopCalendarSink{}
	server := newDesktopCalendarServer(t, store, sink)
	defer server.Close()
	day := newCalTestDay()
	seedCalTask(store, workspace.WorkTask{ID: "task-a", Title: "Отчёт",
		Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader"})
	seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-mine",
		Start: day.at(9, 0), End: day.at(10, 0), Kind: "focus", Note: "Мой фокус",
		UserID: "reader", CreatedBy: "reader"})
	seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-theirs",
		Start: day.at(11, 0), End: day.at(12, 0), Kind: "buffer", Note: "Чужой фокус",
		UserID: "writer", CreatedBy: "writer"})

	// self-scope: в снимке только свой free-блок
	blocks, err := desktopCalendarAPI(store, nil).collectTimeBlocks(context.Background(), "reader")
	require.NoError(t, err)
	require.Len(t, blocks, 1)
	require.Equal(t, "blk-mine", blocks[0].ID)
	require.Equal(t, "Мой фокус", blocks[0].Title)
	require.Empty(t, blocks[0].TaskID)
	require.Equal(t, "focus", blocks[0].Kind)

	// PATCH своего free-блока: перенос + переименование + focus → buffer
	body := fmt.Sprintf(`{"start":%q,"end":%q,"title":"Глубокая работа","focus":false}`,
		day.rfc3339(day.at(14, 0)), day.rfc3339(day.at(16, 0)))
	status, raw := workPatch(t, server, "readertoken", "/v1/desktop/time-blocks/blk-mine", body)
	require.Equal(t, 200, status, raw)
	var updated struct {
		TimeBlock desktopTimeBlock `json:"time_block"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &updated))
	tb := updated.TimeBlock
	require.Empty(t, tb.TaskID)
	require.Equal(t, "Глубокая работа", tb.Title)
	require.Equal(t, "buffer", tb.Kind)
	require.True(t, tb.Start.Equal(day.at(14, 0)))
	require.Equal(t, "reader", store.blocks["blk-mine"].UserID)
	// зеркало задачи не тронуто (§7.2)
	require.Nil(t, store.tasks["task-a"].ScheduledStart)

	// пустой title free-блока недопустим — без изменений
	status, _ = workPatch(t, server, "readertoken", "/v1/desktop/time-blocks/blk-mine", `{"title":"  "}`)
	require.Equal(t, 422, status)
	require.Equal(t, "Глубокая работа", store.blocks["blk-mine"].Note)

	// чужой free-блок: PATCH/DELETE → 404, строка не тронута
	status, _ = workPatch(t, server, "readertoken", "/v1/desktop/time-blocks/blk-theirs", `{"focus":true}`)
	require.Equal(t, 404, status)
	require.Equal(t, "buffer", store.blocks["blk-theirs"].Kind)
	status, _ = workDelete(t, server, "readertoken", "/v1/desktop/time-blocks/blk-theirs")
	require.Equal(t, 404, status)
	require.NotNil(t, store.blocks["blk-theirs"])

	// DELETE своего free-блока
	status, raw = workDelete(t, server, "readertoken", "/v1/desktop/time-blocks/blk-mine")
	require.Equal(t, 200, status, raw)
	var deleted struct {
		Deleted     bool   `json:"deleted"`
		TimeBlockID string `json:"time_block_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &deleted))
	require.True(t, deleted.Deleted)
	_, ok := store.blocks["blk-mine"]
	require.False(t, ok)
	require.Contains(t, sink.types(), "calendar.time_block_deleted")
	require.Nil(t, store.tasks["task-a"].ScheduledStart)
}

// ---- PATCH /v1/desktop/time-blocks/{id} ----

func TestDesktopTimeBlockPatchMoveResize(t *testing.T) {
	store := newFakeDesktopCalendarStore()
	sink := &fakeDesktopCalendarSink{}
	server := newDesktopCalendarServer(t, store, sink)
	defer server.Close()
	day := newCalTestDay()
	seedCalTask(store, workspace.WorkTask{ID: "task-a", Title: "Отчёт",
		Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader"})
	seedCalTask(store, workspace.WorkTask{ID: "task-f", Title: "Чужая",
		Status: workspace.WorkStatusReady, OwnerID: "writer", CreatedBy: "writer"})
	seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-1", TaskID: "task-a",
		Start: day.at(10, 0), End: day.at(11, 0), Kind: "task", Note: "Черновик"})

	// перенос + resize + переименование + фокус одним PATCH
	body := fmt.Sprintf(`{"start":%q,"end":%q,"title":"Глубокая работа","focus":true}`,
		day.rfc3339(day.at(14, 0)), day.rfc3339(day.at(16, 0)))
	status, raw := workPatch(t, server, "readertoken", "/v1/desktop/time-blocks/blk-1", body)
	require.Equal(t, 200, status, raw)
	var updated struct {
		TimeBlock desktopTimeBlock `json:"time_block"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &updated))
	tb := updated.TimeBlock
	require.True(t, tb.Start.Equal(day.at(14, 0)))
	require.True(t, tb.End.Equal(day.at(16, 0)))
	require.Equal(t, "Глубокая работа", tb.Title)
	require.True(t, tb.Focus)
	require.Equal(t, "focus", tb.Kind)

	row := store.blocks["blk-1"]
	require.True(t, row.Start.Equal(day.at(14, 0)))
	require.Equal(t, "Глубокая работа", row.Note)
	// зеркало переехало вслед за блоком
	task := store.tasks["task-a"]
	require.NotNil(t, task.ScheduledStart)
	require.True(t, task.ScheduledStart.Equal(day.at(14, 0)))
	require.True(t, task.ScheduledEnd.Equal(day.at(16, 0)))
	require.Contains(t, sink.types(), "calendar.time_block_updated")
	require.Equal(t, "blk-1", sink.last().Data["time_block_id"])

	// частичный PATCH: двигаем только end
	body = fmt.Sprintf(`{"end":%q}`, day.rfc3339(day.at(16, 30)))
	status, _ = workPatch(t, server, "readertoken", "/v1/desktop/time-blocks/blk-1", body)
	require.Equal(t, 200, status)
	require.True(t, store.blocks["blk-1"].Start.Equal(day.at(14, 0)))
	require.True(t, store.blocks["blk-1"].End.Equal(day.at(16, 30)))

	// невалидное окно — 422 и без изменений
	body = fmt.Sprintf(`{"start":%q}`, day.rfc3339(day.at(17, 0)))
	status, _ = workPatch(t, server, "readertoken", "/v1/desktop/time-blocks/blk-1", body)
	require.Equal(t, 422, status)
	require.True(t, store.blocks["blk-1"].Start.Equal(day.at(14, 0)))

	// неизвестный id
	status, _ = workPatch(t, server, "readertoken", "/v1/desktop/time-blocks/blk-nope", `{}`)
	require.Equal(t, 404, status)

	// чужой блок недоступен
	seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-f", TaskID: "task-f",
		Start: day.at(9, 0), End: day.at(10, 0), Kind: "task"})
	status, _ = workPatch(t, server, "readertoken", "/v1/desktop/time-blocks/blk-f", `{"focus":true}`)
	require.Equal(t, 404, status)
	require.Equal(t, "task", store.blocks["blk-f"].Kind) // чужой блок не изменился
}

// ---- DELETE /v1/desktop/time-blocks/{id} ----

func TestDesktopTimeBlockDelete(t *testing.T) {
	store := newFakeDesktopCalendarStore()
	sink := &fakeDesktopCalendarSink{}
	server := newDesktopCalendarServer(t, store, sink)
	defer server.Close()
	day := newCalTestDay()
	seedCalTask(store, workspace.WorkTask{ID: "task-a", Title: "Отчёт",
		Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader"})
	seedCalTask(store, workspace.WorkTask{ID: "task-f", Title: "Чужая",
		Status: workspace.WorkStatusReady, OwnerID: "writer", CreatedBy: "writer"})
	seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-1", TaskID: "task-a",
		Start: day.at(10, 0), End: day.at(11, 0), Kind: "task"})
	seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-2", TaskID: "task-a",
		Start: day.at(12, 0), End: day.at(13, 0), Kind: "task"})

	// удаление первого блока: зеркало переезжает на оставшийся
	status, raw := workDelete(t, server, "readertoken", "/v1/desktop/time-blocks/blk-1")
	require.Equal(t, 200, status, raw)
	var deleted struct {
		Deleted     bool   `json:"deleted"`
		TimeBlockID string `json:"time_block_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &deleted))
	require.True(t, deleted.Deleted)
	require.Equal(t, "blk-1", deleted.TimeBlockID)
	_, ok := store.blocks["blk-1"]
	require.False(t, ok)
	task := store.tasks["task-a"]
	require.NotNil(t, task.ScheduledStart)
	require.True(t, task.ScheduledStart.Equal(day.at(12, 0)))
	require.Equal(t, []string{"calendar.time_block_deleted"}, sink.types())
	require.Equal(t, "task-a", sink.last().Data["task_id"])

	// удаление последнего блока снимает зеркальное расписание (§7.2)
	status, _ = workDelete(t, server, "readertoken", "/v1/desktop/time-blocks/blk-2")
	require.Equal(t, 200, status)
	require.Nil(t, store.tasks["task-a"].ScheduledStart)
	require.Nil(t, store.tasks["task-a"].ScheduledEnd)

	// неизвестный id
	status, _ = workDelete(t, server, "readertoken", "/v1/desktop/time-blocks/blk-nope")
	require.Equal(t, 404, status)

	// чужой блок недоступен
	seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-f", TaskID: "task-f",
		Start: day.at(9, 0), End: day.at(10, 0), Kind: "task"})
	status, _ = workDelete(t, server, "readertoken", "/v1/desktop/time-blocks/blk-f")
	require.Equal(t, 404, status)
	_, ok = store.blocks["blk-f"]
	require.True(t, ok)
}

// ---- GET /v1/desktop/calendar/conflicts ----

func TestDesktopCalendarConflicts(t *testing.T) {
	day := newCalTestDay()
	path := "/v1/desktop/calendar/conflicts?date=" + day.date

	t.Run("overlap", func(t *testing.T) {
		store := newFakeDesktopCalendarStore()
		server := newDesktopCalendarServer(t, store, nil)
		defer server.Close()
		seedCalTask(store, workspace.WorkTask{ID: "task-a", Title: "Отчёт",
			Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader"})
		seedCalTask(store, workspace.WorkTask{ID: "task-b", Title: "Созвон",
			Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader"})
		seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-a", TaskID: "task-a",
			Start: day.at(10, 0), End: day.at(12, 0), Kind: "task"})
		seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-b", TaskID: "task-b",
			Start: day.at(11, 0), End: day.at(13, 0), Kind: "task"})

		status, raw := workGet(t, server, "readertoken", path)
		require.Equal(t, 200, status, raw)
		var conflicts []desktopCalendarConflict
		require.NoError(t, json.Unmarshal([]byte(raw), &conflicts))
		require.Len(t, conflicts, 1)
		c := conflicts[0]
		require.Equal(t, "event_overlap", c.Kind)
		require.Equal(t, "Отчёт", c.Subject)
		require.Equal(t, []string{"task-a", "task-b"}, c.OverlappingIDs)
		require.True(t, c.Start.Equal(day.at(11, 0)), c.Start)
		require.True(t, c.End.Equal(day.at(12, 0)), c.End)
		require.Contains(t, c.Message, "пересекаются")
	})

	t.Run("meeting", func(t *testing.T) {
		store := newFakeDesktopCalendarStore()
		server := newDesktopCalendarServer(t, store, nil)
		defer server.Close()
		seedCalTask(store, workspace.WorkTask{ID: "task-a", Title: "Отчёт",
			Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader"})
		seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-a", TaskID: "task-a",
			Start: day.at(10, 0), End: day.at(12, 0), Kind: "task"})
		store.cal["reader"] = []workspace.WorkspaceCalendarEvent{
			{ID: "ce-1", CalendarID: "cal-work", UID: "u1", Title: "Планировка",
				Start: day.at(11, 0), End: day.at(13, 0), Busy: true},
		}

		status, raw := workGet(t, server, "readertoken", path)
		require.Equal(t, 200, status, raw)
		var conflicts []desktopCalendarConflict
		require.NoError(t, json.Unmarshal([]byte(raw), &conflicts))
		require.Len(t, conflicts, 1)
		c := conflicts[0]
		// блок перекрывает встречу — тоже пересечение событий
		require.Equal(t, "event_overlap", c.Kind)
		require.Equal(t, "Отчёт", c.Subject)
		require.Equal(t, []string{"task-a"}, c.OverlappingIDs)
		require.True(t, c.Start.Equal(day.at(11, 0)))
		require.True(t, c.End.Equal(day.at(12, 0)))
		require.Contains(t, c.Message, "перекрывает встречу")
	})

	t.Run("deadline", func(t *testing.T) {
		store := newFakeDesktopCalendarStore()
		server := newDesktopCalendarServer(t, store, nil)
		defer server.Close()
		deadline := day.at(12, 30)
		seedCalTask(store, workspace.WorkTask{ID: "task-c", Title: "Сдать отчёт",
			Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader",
			Deadline: &deadline, DeadlineType: "hard"})
		seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-c", TaskID: "task-c",
			Start: day.at(11, 0), End: day.at(13, 0), Kind: "task"})

		status, raw := workGet(t, server, "readertoken", path)
		require.Equal(t, 200, status, raw)
		var conflicts []desktopCalendarConflict
		require.NoError(t, json.Unmarshal([]byte(raw), &conflicts))
		require.Len(t, conflicts, 1)
		c := conflicts[0]
		require.Equal(t, "deadline_risk", c.Kind)
		require.Equal(t, "Сдать отчёт", c.Subject)
		require.Equal(t, []string{"task-c"}, c.OverlappingIDs)
		require.True(t, c.Start.Equal(day.start))
		require.True(t, c.End.Equal(day.at(12, 30)))
		require.Contains(t, c.Message, "после срока")
	})

	t.Run("overload", func(t *testing.T) {
		store := newFakeDesktopCalendarStore()
		server := newDesktopCalendarServer(t, store, nil)
		defer server.Close()
		seedCalTask(store, workspace.WorkTask{ID: "task-d", Title: "Марафон",
			Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader"})
		// 240 + 330 минут при ёмкости 480 — день перегружен
		seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-d1", TaskID: "task-d",
			Start: day.at(9, 0), End: day.at(13, 0), Kind: "task"})
		seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-d2", TaskID: "task-d",
			Start: day.at(13, 0), End: day.at(18, 30), Kind: "task"})

		status, raw := workGet(t, server, "readertoken", path)
		require.Equal(t, 200, status, raw)
		var conflicts []desktopCalendarConflict
		require.NoError(t, json.Unmarshal([]byte(raw), &conflicts))
		require.Len(t, conflicts, 1)
		c := conflicts[0]
		require.Equal(t, "overload", c.Kind)
		require.Equal(t, "Перегрузка дня", c.Subject)
		require.Equal(t, []string{"task-d"}, c.OverlappingIDs)
		require.True(t, c.Start.Equal(day.start))
		require.True(t, c.End.Equal(day.end))
		require.Contains(t, c.Message, "перегружен")
	})

	t.Run("empty", func(t *testing.T) {
		store := newFakeDesktopCalendarStore()
		server := newDesktopCalendarServer(t, store, nil)
		defer server.Close()
		status, raw := workGet(t, server, "readertoken", path)
		require.Equal(t, 200, status, raw)
		require.Equal(t, "[]", strings.TrimSpace(raw))
	})

	t.Run("bad date", func(t *testing.T) {
		store := newFakeDesktopCalendarStore()
		server := newDesktopCalendarServer(t, store, nil)
		defer server.Close()
		status, _ := workGet(t, server, "readertoken", "/v1/desktop/calendar/conflicts?date=7-12-2026")
		require.Equal(t, 400, status)
	})
}

// ---- GET /v1/desktop/calendar/planning-suggestions ----

func TestDesktopCalendarPlanningSuggestions(t *testing.T) {
	day := newCalTestDay()
	path := "/v1/desktop/calendar/planning-suggestions?date=" + day.date

	t.Run("move", func(t *testing.T) {
		store := newFakeDesktopCalendarStore()
		server := newDesktopCalendarServer(t, store, nil)
		defer server.Close()
		// перегруженный день (540 минут при ёмкости 480) + мягкая задача
		// со сроком сегодня — replan предлагает перенос
		seedCalTask(store, workspace.WorkTask{ID: "task-big", Title: "Годовой отчёт",
			Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader"})
		seedCalBlock(store, workspace.WorkTaskBlock{ID: "blk-big", TaskID: "task-big",
			Start: day.at(9, 0), End: day.at(18, 0), Kind: "task"})
		deadline := day.at(20, 0)
		seedCalTask(store, workspace.WorkTask{ID: "task-soft", Title: "Мягкая задача",
			Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader",
			Deadline: &deadline, DeadlineType: "target", Priority: "medium",
			EstimatedMinutes: intPtr(60)})

		status, raw := workGet(t, server, "readertoken", path)
		require.Equal(t, 200, status, raw)
		var suggestions []desktopPlanningSuggestion
		require.NoError(t, json.Unmarshal([]byte(raw), &suggestions))
		require.Len(t, suggestions, 1)
		s := suggestions[0]
		require.True(t, strings.HasPrefix(s.ID, "rp-"))
		require.Equal(t, "move", s.Kind) // kind = действие replan
		require.Equal(t, []string{"task-soft"}, s.TargetIDs)
		require.False(t, s.RequiresAuthority)
		require.Contains(t, s.Summary, "«Мягкая задача»")
		require.Contains(t, s.Summary, day.start.AddDate(0, 0, 1).Format("2006-01-02"))
		require.Contains(t, s.Rationale, "перенос") // rationale = reason
	})

	t.Run("schedule", func(t *testing.T) {
		store := newFakeDesktopCalendarStore()
		server := newDesktopCalendarServer(t, store, nil)
		defer server.Close()
		// два незапланированных задания со сроком в ближайшие дни —
		// replan втискивает их в свободные окна дня
		deadline1, deadline2 := day.end.Add(12*time.Hour), day.end.Add(15*time.Hour)
		seedCalTask(store, workspace.WorkTask{ID: "task-s1", Title: "Позвонить в банк",
			Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader",
			Deadline: &deadline1, DeadlineType: "hard", EstimatedMinutes: intPtr(60)})
		seedCalTask(store, workspace.WorkTask{ID: "task-s2", Title: "Отправить письмо",
			Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader",
			Deadline: &deadline2, DeadlineType: "hard", EstimatedMinutes: intPtr(60)})

		status, raw := workGet(t, server, "readertoken", path)
		require.Equal(t, 200, status, raw)
		var suggestions []desktopPlanningSuggestion
		require.NoError(t, json.Unmarshal([]byte(raw), &suggestions))
		require.Len(t, suggestions, 2)
		require.Equal(t, "schedule", suggestions[0].Kind)
		require.Equal(t, []string{"task-s1"}, suggestions[0].TargetIDs)
		require.Contains(t, suggestions[0].Summary, "«Позвонить в банк»")
		require.Contains(t, suggestions[0].Summary, "09:00–10:00")
		require.Equal(t, "schedule", suggestions[1].Kind)
		require.Equal(t, []string{"task-s2"}, suggestions[1].TargetIDs)
		require.Contains(t, suggestions[1].Summary, "10:00–11:00")
		require.False(t, suggestions[0].RequiresAuthority)
		require.False(t, suggestions[1].RequiresAuthority)
	})

	t.Run("calm day", func(t *testing.T) {
		store := newFakeDesktopCalendarStore()
		server := newDesktopCalendarServer(t, store, nil)
		defer server.Close()
		seedCalTask(store, workspace.WorkTask{ID: "task-x", Title: "Спокойно",
			Status: workspace.WorkStatusReady, OwnerID: "reader", CreatedBy: "reader"})

		status, raw := workGet(t, server, "readertoken", path)
		require.Equal(t, 200, status, raw)
		require.Equal(t, "[]", strings.TrimSpace(raw))
	})
}
