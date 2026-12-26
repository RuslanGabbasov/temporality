package main

// Тесты повторяющихся обязательств Desktop-протокола (ТЗ §3.5): правило серии
// (установка/обновление/снятие, self-scope 404, валидация), генерация
// экземпляров sweep'ом (сдвиг срока, parent-связь, событие, generated_count),
// лимиты until/occurrences, отсутствие дублей на ту же дату и независимость
// экземпляров. Паттерн desktop_tasks_test.go: fake-стор + реальный RBAC gate.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// recurrenceTestStore — fakeDesktopStore + поверхность правил повторения.
type recurrenceTestStore struct {
	*fakeDesktopStore
	mu          sync.Mutex
	recurrences map[string]*workspace.WorkRecurrence
}

var _ desktopStore = (*recurrenceTestStore)(nil)

// GetWorkSession — рабочая сессия (§12 этап 1): фейк отвечает «не найдено»,
// git-активность сессии в этих тестах не проверяется.
func (*recurrenceTestStore) GetWorkSession(context.Context, string) (*workspace.WorkSession, error) {
	return nil, workspace.ErrNotFound
}
var _ workRecurrenceStore = (*recurrenceTestStore)(nil)

func newRecurrenceTestStore() *recurrenceTestStore {
	return &recurrenceTestStore{
		fakeDesktopStore: newFakeDesktopStore(),
		recurrences:      map[string]*workspace.WorkRecurrence{},
	}
}

func recurrenceClone(r *workspace.WorkRecurrence) *workspace.WorkRecurrence {
	saved := *r
	saved.ByWeekday = append([]string{}, r.ByWeekday...)
	if r.Until != nil {
		until := *r.Until
		saved.Until = &until
	}
	if r.Occurrences != nil {
		occurrences := *r.Occurrences
		saved.Occurrences = &occurrences
	}
	return &saved
}

func (s *recurrenceTestStore) UpsertRecurrence(_ context.Context, r *workspace.WorkRecurrence) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved := recurrenceClone(r)
	if existing, ok := s.recurrences[r.TaskID]; ok {
		saved.CreatedAt = existing.CreatedAt
		saved.GeneratedCount = existing.GeneratedCount
	}
	s.recurrences[r.TaskID] = saved
	return nil
}

func (s *recurrenceTestStore) GetRecurrence(_ context.Context, taskID string) (*workspace.WorkRecurrence, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recurrences[taskID]
	if !ok {
		return nil, workspace.ErrNotFound
	}
	return recurrenceClone(r), nil
}

func (s *recurrenceTestStore) DeleteRecurrence(_ context.Context, taskID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.recurrences[taskID]; !ok {
		return false, nil
	}
	delete(s.recurrences, taskID)
	return true, nil
}

func (s *recurrenceTestStore) ListDueRecurrences(_ context.Context, now time.Time) ([]workspace.WorkRecurrence, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []workspace.WorkRecurrence{}
	for _, r := range s.recurrences {
		if !r.NextDueAt.After(now) {
			out = append(out, *recurrenceClone(r))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].NextDueAt.Before(out[j].NextDueAt) })
	return out, nil
}

func (s *recurrenceTestStore) IncrementGenerated(_ context.Context, taskID string, nextDueAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recurrences[taskID]
	if !ok {
		return workspace.ErrNotFound
	}
	r.GeneratedCount++
	r.NextDueAt = nextDueAt
	return nil
}

func (s *recurrenceTestStore) ListRecurrenceInstances(_ context.Context, seriesTaskID string) ([]workspace.WorkTask, error) {
	s.fakeWorkOSStore.mu.Lock()
	defer s.fakeWorkOSStore.mu.Unlock()
	out := []workspace.WorkTask{}
	for _, task := range s.fakeWorkOSStore.tasks {
		if task.ParentTaskID == seriesTaskID {
			out = append(out, *task)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// recurrenceEvent ищет запись истории вида kind на задаче.
func (s *recurrenceTestStore) recurrenceEvent(taskID, kind string) (workspace.WorkTaskEvent, bool) {
	s.fakeWorkOSStore.mu.Lock()
	defer s.fakeWorkOSStore.mu.Unlock()
	for _, e := range s.fakeWorkOSStore.events {
		if e.TaskID == taskID && e.Kind == kind {
			return e, true
		}
	}
	return workspace.WorkTaskEvent{}, false
}

func newRecurrenceTestServer(t *testing.T, store *recurrenceTestStore, events desktopEventSink) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nwritertoken:writer:writer:*\ninternaltoken:kernel-internal:operator:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	d := &desktopAPI{store: store, events: events, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	d.registerDesktopTaskRoutes(mux, gate)
	d.registerDesktopRecurrenceRoutes(mux, gate)
	server := httptest.NewServer(gate.Authenticate(mux))
	t.Cleanup(server.Close)
	return server
}

func recurrenceSeedTask(t *testing.T, store *recurrenceTestStore, id, owner string, deadline *time.Time) *workspace.WorkTask {
	t.Helper()
	task := &workspace.WorkTask{
		ID: id, Title: "Ежедневный отчёт", Status: workspace.WorkStatusInbox, Priority: "high",
		OwnerID: owner, CreatedBy: owner, Deadline: deadline, DeadlineType: "target",
	}
	require.NoError(t, store.CreateWorkTask(context.Background(), task))
	return task
}

// ---- правило: установка / обновление / снятие ----

func TestDesktopRecurrenceSetUpdateDelete(t *testing.T) {
	store := newRecurrenceTestStore()
	events := &fakeDesktopEvents{}
	server := newRecurrenceTestServer(t, store, events)
	deadline := desktopTimePtr(t, "2030-01-15T09:00:00Z")
	recurrenceSeedTask(t, store, "task-1", "reader", deadline)
	// Экземпляр серии: снятие правила его не трогает.
	instance := recurrenceSeedTask(t, store, "task-inst", "reader", desktopTimePtr(t, "2030-01-16T09:00:00Z"))
	instance.ParentTaskID = "task-1"
	require.NoError(t, store.UpdateWorkTask(context.Background(), instance))

	status, body := workRequest(t, server, http.MethodPut, "readertoken",
		"/v1/desktop/tasks/task-1/recurrence", `{"frequency":"daily","interval":2}`)
	require.Equal(t, 200, status, body)
	var put struct {
		Recurrence desktopRecurrence `json:"recurrence"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &put))
	require.Equal(t, "daily", put.Recurrence.Frequency)
	require.NotNil(t, put.Recurrence.Interval)
	require.Equal(t, 2, *put.Recurrence.Interval)
	require.NotNil(t, put.Recurrence.NextDueAt)
	// Первый выпуск — шаг от срока шаблона (текущего экземпляра серии).
	require.True(t, put.Recurrence.NextDueAt.Equal(time.Date(2030, 1, 17, 9, 0, 0, 0, time.UTC)),
		"next_due_at = %v", put.Recurrence.NextDueAt)
	_, ok := events.last("task.recurrence_set")
	require.True(t, ok)

	// GET: правило и task view с заполненным recurrence.
	status, body = workGet(t, server, "readertoken", "/v1/desktop/tasks/task-1/recurrence")
	require.Equal(t, 200, status, body)
	var get struct {
		Recurrence desktopRecurrence `json:"recurrence"`
		Task       desktopTask       `json:"task"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &get))
	require.Equal(t, "daily", get.Recurrence.Frequency)
	require.NotNil(t, get.Task.Recurrence)
	require.Equal(t, "daily", get.Task.Recurrence.Frequency)
	require.Equal(t, "task-1", get.Task.ID)

	// Обновление того же расписания не сбрасывает позицию серии.
	require.NoError(t, store.IncrementGenerated(context.Background(), "task-1",
		time.Date(2030, 1, 20, 9, 0, 0, 0, time.UTC)))
	status, body = workRequest(t, server, http.MethodPut, "readertoken",
		"/v1/desktop/tasks/task-1/recurrence", `{"frequency":"daily","interval":2}`)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &put))
	require.True(t, put.Recurrence.NextDueAt.Equal(time.Date(2030, 1, 20, 9, 0, 0, 0, time.UTC)),
		"позиция серии сохраняется, next_due_at = %v", put.Recurrence.NextDueAt)

	// Новое расписание пересчитывает следующий выпуск.
	status, body = workRequest(t, server, http.MethodPut, "readertoken",
		"/v1/desktop/tasks/task-1/recurrence", `{"frequency":"daily","interval":3}`)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &put))
	require.True(t, put.Recurrence.NextDueAt.Equal(time.Date(2030, 1, 18, 9, 0, 0, 0, time.UTC)),
		"next_due_at = %v", put.Recurrence.NextDueAt)

	// Снятие: GET — 404, экземпляры серии целы.
	status, body = workDelete(t, server, "readertoken", "/v1/desktop/tasks/task-1/recurrence")
	require.Equal(t, 200, status, body)
	_, ok = events.last("task.recurrence_removed")
	require.True(t, ok)
	status, _ = workGet(t, server, "readertoken", "/v1/desktop/tasks/task-1/recurrence")
	require.Equal(t, 404, status)
	status, body = workGet(t, server, "readertoken", "/v1/desktop/recurrence/instances?task_id=task-1")
	require.Equal(t, 200, status, body)
	var instances struct {
		Instances []desktopTask `json:"instances"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &instances))
	require.Len(t, instances.Instances, 1)

	// Повторное снятие идемпотентно.
	status, _ = workDelete(t, server, "readertoken", "/v1/desktop/tasks/task-1/recurrence")
	require.Equal(t, 200, status)
}

func TestDesktopRecurrenceValidation(t *testing.T) {
	store := newRecurrenceTestStore()
	server := newRecurrenceTestServer(t, store, nil)
	recurrenceSeedTask(t, store, "task-1", "reader", desktopTimePtr(t, "2030-01-15T09:00:00Z"))

	for _, body := range []string{
		`{}`,
		`{"frequency":"yearly"}`,
		`{"frequency":"daily","interval":0}`,
		`{"frequency":"daily","interval":-1}`,
		`{"frequency":"daily","by_weekday":["mon"]}`,
		`{"frequency":"weekly","by_weekday":["moon"]}`,
		`{"frequency":"daily","occurrences":0}`,
	} {
		status, resp := workRequest(t, server, http.MethodPut, "readertoken",
			"/v1/desktop/tasks/task-1/recurrence", body)
		require.Equal(t, 422, status, "%s → %s", body, resp)
	}
}

func TestDesktopRecurrenceForeignTask404(t *testing.T) {
	store := newRecurrenceTestStore()
	server := newRecurrenceTestServer(t, store, nil)
	recurrenceSeedTask(t, store, "task-alien", "writer", desktopTimePtr(t, "2030-01-15T09:00:00Z"))

	status, _ := workRequest(t, server, http.MethodPut, "readertoken",
		"/v1/desktop/tasks/task-alien/recurrence", `{"frequency":"daily"}`)
	require.Equal(t, 404, status)
	status, _ = workGet(t, server, "readertoken", "/v1/desktop/tasks/task-alien/recurrence")
	require.Equal(t, 404, status)
	status, _ = workDelete(t, server, "readertoken", "/v1/desktop/tasks/task-alien/recurrence")
	require.Equal(t, 404, status)
	status, _ = workGet(t, server, "readertoken", "/v1/desktop/recurrence/instances?task_id=task-alien")
	require.Equal(t, 404, status)

	// Владелец видит свою задачу.
	status, _ = workRequest(t, server, http.MethodPut, "writertoken",
		"/v1/desktop/tasks/task-alien/recurrence", `{"frequency":"daily"}`)
	require.Equal(t, 200, status)
}

// ---- генерация экземпляров sweep'ом ----

func TestSweepRecurrenceGeneratesInstance(t *testing.T) {
	store := newRecurrenceTestStore()
	recurrenceSeedTask(t, store, "task-1", "reader", desktopTimePtr(t, "2026-07-01T09:00:00Z"))
	require.NoError(t, store.UpsertRecurrence(context.Background(), &workspace.WorkRecurrence{
		TaskID: "task-1", Frequency: "daily", Interval: 1, ByWeekday: []string{},
		NextDueAt: *desktopTimePtr(t, "2026-07-02T09:00:00Z"),
	}))

	sweepRecurrencePass(context.Background(), nil, store, *desktopTimePtr(t, "2026-07-02T12:00:00Z"))

	instances, err := store.ListRecurrenceInstances(context.Background(), "task-1")
	require.NoError(t, err)
	require.Len(t, instances, 1)
	got := instances[0]
	require.NotEqual(t, "task-1", got.ID)
	require.Equal(t, "task-1", got.ParentTaskID)
	require.Equal(t, "Ежедневный отчёт", got.Title)
	require.Equal(t, workspace.WorkStatusInbox, got.Status)
	require.NotNil(t, got.Deadline)
	require.True(t, got.Deadline.Equal(*desktopTimePtr(t, "2026-07-02T09:00:00Z")), "deadline = %v", got.Deadline)

	// Событие выпуска: task.created c payload {recurrence:true, series_task_id}.
	ev, ok := store.recurrenceEvent(got.ID, "task.created")
	require.True(t, ok)
	payload := map[string]any{}
	require.NoError(t, json.Unmarshal(ev.Payload, &payload))
	require.Equal(t, true, payload["recurrence"])
	require.Equal(t, "task-1", payload["series_task_id"])

	// Серия сдвинулась: следующий выпуск и счётчик.
	rule, err := store.GetRecurrence(context.Background(), "task-1")
	require.NoError(t, err)
	require.Equal(t, 1, rule.GeneratedCount)
	require.True(t, rule.NextDueAt.Equal(*desktopTimePtr(t, "2026-07-03T09:00:00Z")), "next = %v", rule.NextDueAt)

	// Повторный проход до наступления срока ничего не создаёт.
	sweepRecurrencePass(context.Background(), nil, store, *desktopTimePtr(t, "2026-07-02T12:00:00Z"))
	instances, err = store.ListRecurrenceInstances(context.Background(), "task-1")
	require.NoError(t, err)
	require.Len(t, instances, 1)
	rule, err = store.GetRecurrence(context.Background(), "task-1")
	require.NoError(t, err)
	require.Equal(t, 1, rule.GeneratedCount)

	// Наступил следующий выпуск.
	sweepRecurrencePass(context.Background(), nil, store, *desktopTimePtr(t, "2026-07-03T10:00:00Z"))
	instances, err = store.ListRecurrenceInstances(context.Background(), "task-1")
	require.NoError(t, err)
	require.Len(t, instances, 2)
	rule, err = store.GetRecurrence(context.Background(), "task-1")
	require.NoError(t, err)
	require.Equal(t, 2, rule.GeneratedCount)
}

func TestSweepRecurrenceRespectsLimits(t *testing.T) {
	until := desktopTimePtr(t, "2026-07-02T23:59:00Z")
	store := newRecurrenceTestStore()
	recurrenceSeedTask(t, store, "task-until", "reader", desktopTimePtr(t, "2026-07-01T09:00:00Z"))
	recurrenceSeedTask(t, store, "task-count", "reader", desktopTimePtr(t, "2026-07-01T09:00:00Z"))
	require.NoError(t, store.UpsertRecurrence(context.Background(), &workspace.WorkRecurrence{
		TaskID: "task-until", Frequency: "daily", Interval: 1,
		Until: until, NextDueAt: *desktopTimePtr(t, "2026-07-02T09:00:00Z"),
	}))
	require.NoError(t, store.UpsertRecurrence(context.Background(), &workspace.WorkRecurrence{
		TaskID: "task-count", Frequency: "daily", Interval: 1,
		Occurrences: intPtr(2), NextDueAt: *desktopTimePtr(t, "2026-07-02T09:00:00Z"),
	}))

	sweepRecurrencePass(context.Background(), nil, store, *desktopTimePtr(t, "2026-07-05T00:00:00Z"))

	// until: выпущен только срок до границы.
	untilInstances, err := store.ListRecurrenceInstances(context.Background(), "task-until")
	require.NoError(t, err)
	require.Len(t, untilInstances, 1)
	require.True(t, untilInstances[0].Deadline.Equal(*desktopTimePtr(t, "2026-07-02T09:00:00Z")))
	// occurrences: ровно два выпуска, даже когда сроки уже наступили.
	countInstances, err := store.ListRecurrenceInstances(context.Background(), "task-count")
	require.NoError(t, err)
	require.Len(t, countInstances, 2)

	// Следующие проходы ничего не досоздают.
	sweepRecurrencePass(context.Background(), nil, store, *desktopTimePtr(t, "2026-07-06T00:00:00Z"))
	untilInstances, err = store.ListRecurrenceInstances(context.Background(), "task-until")
	require.NoError(t, err)
	require.Len(t, untilInstances, 1)
	countInstances, err = store.ListRecurrenceInstances(context.Background(), "task-count")
	require.NoError(t, err)
	require.Len(t, countInstances, 2)
}

func TestSweepRecurrenceNoDuplicateForSameDate(t *testing.T) {
	store := newRecurrenceTestStore()
	recurrenceSeedTask(t, store, "task-1", "reader", desktopTimePtr(t, "2026-07-01T09:00:00Z"))
	require.NoError(t, store.UpsertRecurrence(context.Background(), &workspace.WorkRecurrence{
		TaskID: "task-1", Frequency: "daily", Interval: 1,
		NextDueAt: *desktopTimePtr(t, "2026-07-02T09:00:00Z"),
	}))
	// Выпуск на ту же дату уже существует (сбой между созданием и сдвигом).
	existing := recurrenceSeedTask(t, store, "task-dupe", "reader", desktopTimePtr(t, "2026-07-02T07:00:00Z"))
	existing.ParentTaskID = "task-1"
	require.NoError(t, store.UpdateWorkTask(context.Background(), existing))

	sweepRecurrencePass(context.Background(), nil, store, *desktopTimePtr(t, "2026-07-02T12:00:00Z"))

	instances, err := store.ListRecurrenceInstances(context.Background(), "task-1")
	require.NoError(t, err)
	require.Len(t, instances, 1)
	rule, err := store.GetRecurrence(context.Background(), "task-1")
	require.NoError(t, err)
	// Серия при этом сдвинулась — дубликат не блокирует её.
	require.Equal(t, 1, rule.GeneratedCount)
	require.True(t, rule.NextDueAt.Equal(*desktopTimePtr(t, "2026-07-03T09:00:00Z")), "next = %v", rule.NextDueAt)

	// Следующая дата — новый экземпляр.
	sweepRecurrencePass(context.Background(), nil, store, *desktopTimePtr(t, "2026-07-03T12:00:00Z"))
	instances, err = store.ListRecurrenceInstances(context.Background(), "task-1")
	require.NoError(t, err)
	require.Len(t, instances, 2)
}

func TestDesktopRecurrenceInstancesRoute(t *testing.T) {
	store := newRecurrenceTestStore()
	server := newRecurrenceTestServer(t, store, nil)
	recurrenceSeedTask(t, store, "task-1", "reader", desktopTimePtr(t, "2026-07-01T09:00:00Z"))
	for _, id := range []string{"task-a", "task-b"} {
		child := recurrenceSeedTask(t, store, id, "reader", desktopTimePtr(t, "2026-07-02T09:00:00Z"))
		child.ParentTaskID = "task-1"
		require.NoError(t, store.UpdateWorkTask(context.Background(), child))
	}
	recurrenceSeedTask(t, store, "task-other", "reader", desktopTimePtr(t, "2026-07-02T09:00:00Z"))

	status, body := workGet(t, server, "readertoken", "/v1/desktop/recurrence/instances?task_id=task-1")
	require.Equal(t, 200, status, body)
	var out struct {
		Instances []desktopTask `json:"instances"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &out))
	require.Len(t, out.Instances, 2)
	for _, inst := range out.Instances {
		require.NotEqual(t, "task-other", inst.ID)
	}

	status, _ = workGet(t, server, "readertoken", "/v1/desktop/recurrence/instances")
	require.Equal(t, 422, status)
}

// Независимость экземпляров: выполнение одного не влияет на серию и историю
// шаблона (§3.5 «не разрушая историю предыдущих выполнений»).
func TestRecurrenceInstanceIndependent(t *testing.T) {
	store := newRecurrenceTestStore()
	server := newRecurrenceTestServer(t, store, nil)
	template := recurrenceSeedTask(t, store, "task-1", "reader", desktopTimePtr(t, "2026-07-01T09:00:00Z"))
	require.NoError(t, store.UpsertRecurrence(context.Background(), &workspace.WorkRecurrence{
		TaskID: "task-1", Frequency: "daily", Interval: 1,
		NextDueAt: *desktopTimePtr(t, "2026-07-02T09:00:00Z"),
	}))
	sweepRecurrencePass(context.Background(), nil, store, *desktopTimePtr(t, "2026-07-02T12:00:00Z"))
	instances, err := store.ListRecurrenceInstances(context.Background(), "task-1")
	require.NoError(t, err)
	require.Len(t, instances, 1)
	instance := instances[0]

	// Выполнение экземпляра.
	status, body := workPatch(t, server, "readertoken", "/v1/desktop/tasks/"+instance.ID, `{"status":"completed"}`)
	require.Equal(t, 200, status, body)

	// Серия и шаблон не тронуты.
	rule, err := store.GetRecurrence(context.Background(), "task-1")
	require.NoError(t, err)
	require.Equal(t, 1, rule.GeneratedCount)
	require.True(t, rule.NextDueAt.Equal(*desktopTimePtr(t, "2026-07-03T09:00:00Z")), "next = %v", rule.NextDueAt)
	after, err := store.GetWorkTask(context.Background(), "task-1")
	require.NoError(t, err)
	require.Equal(t, template.Status, after.Status)
	require.Equal(t, template.Version, after.Version)

	// История экземпляра живёт своей жизнью, история шаблона не растёт.
	_, ok := store.recurrenceEvent(instance.ID, "task.created")
	require.True(t, ok)
	_, ok = store.recurrenceEvent("task-1", "task.created")
	require.False(t, ok)

	// Серия продолжается: завершённый выпуск её не останавливает.
	sweepRecurrencePass(context.Background(), nil, store, *desktopTimePtr(t, "2026-07-03T12:00:00Z"))
	instances, err = store.ListRecurrenceInstances(context.Background(), "task-1")
	require.NoError(t, err)
	require.Len(t, instances, 2)
}
