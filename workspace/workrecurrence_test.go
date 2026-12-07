package workspace

// Тесты повторяющихся обязательств (ТЗ temporality-desktop.md §3.5):
// нормализация словаря правила, математика следующего срока
// (NextRecurrenceDue: daily / weekly с by_weekday / monthly с обрезкой месяца)
// и live round-trip стора (skipped без TEMPORALITY_TEST_DATABASE_URL —
// паттерн workos_live_test.go).

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestNormalizeRecurrence(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"Daily", WorkRecurrenceDaily}, {" weekly ", WorkRecurrenceWeekly},
		{"monthly", WorkRecurrenceMonthly},
	} {
		got, ok := NormalizeRecurrenceFrequency(c.in)
		if !ok || got != c.want {
			t.Fatalf("NormalizeRecurrenceFrequency(%q) = %q, %v, want %q", c.in, got, ok, c.want)
		}
	}
	if _, ok := NormalizeRecurrenceFrequency("yearly"); ok {
		t.Fatal("yearly is not a rule frequency")
	}
	if _, ok := NormalizeRecurrenceFrequency(""); ok {
		t.Fatal("empty frequency is invalid")
	}

	days, ok := NormalizeRecurrenceWeekdays([]string{"Mon", " wed ", "mon", "sun"})
	if !ok {
		t.Fatal("weekdays must fold")
	}
	if len(days) != 3 || days[0] != "mon" || days[1] != "wed" || days[2] != "sun" {
		t.Fatalf("days = %v, want [mon wed sun]", days)
	}
	if days, ok := NormalizeRecurrenceWeekdays([]string{"monday", "Tuesday"}); !ok || days[0] != "mon" || days[1] != "tue" {
		t.Fatalf("full names must normalize: days = %v ok = %v", days, ok)
	}
	if _, ok := NormalizeRecurrenceWeekdays([]string{"funday"}); ok {
		t.Fatal("unknown weekday must be rejected")
	}
}

func TestNextRecurrenceDueDaily(t *testing.T) {
	from := time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC)
	rule := &WorkRecurrence{Frequency: WorkRecurrenceDaily, Interval: 1}
	next, ok := NextRecurrenceDue(rule, from)
	if !ok || !next.Equal(time.Date(2026, 7, 2, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("daily+1 = %v, %v", next, ok)
	}
	rule.Interval = 3
	next, ok = NextRecurrenceDue(rule, from)
	if !ok || !next.Equal(time.Date(2026, 7, 4, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("daily+3 = %v, %v", next, ok)
	}
	if _, ok := NextRecurrenceDue(&WorkRecurrence{Frequency: "bogus"}, from); ok {
		t.Fatal("unknown frequency has no step")
	}
}

// 2026-07-06 — понедельник, 2026-07-08 — среда.
func TestNextRecurrenceDueWeekly(t *testing.T) {
	monday := time.Date(2026, 7, 6, 9, 0, 0, 0, time.UTC)
	wednesday := monday.AddDate(0, 0, 2)
	cases := []struct {
		name     string
		from     time.Time
		interval int
		days     []string
		want     time.Time
	}{
		{"без дней — шаг неделями", monday, 2, nil, time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC)},
		{"тот же день — через неделю", monday, 1, []string{"mon"}, time.Date(2026, 7, 13, 9, 0, 0, 0, time.UTC)},
		{"второй день той же недели", monday, 2, []string{"mon", "wed"}, wednesday},
		{"со среды — следующая неделя сетки", wednesday, 2, []string{"mon", "wed"}, time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC)},
		{"нечётная неделя пропускается", wednesday, 2, []string{"mon"}, time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC)},
		{"каждую неделю по понедельникам", wednesday, 1, []string{"mon"}, time.Date(2026, 7, 13, 9, 0, 0, 0, time.UTC)},
		{"день вне списка", monday.AddDate(0, 0, 1), 1, []string{"wed"}, wednesday},
	}
	for _, c := range cases {
		rule := &WorkRecurrence{Frequency: WorkRecurrenceWeekly, Interval: c.interval, ByWeekday: c.days}
		next, ok := NextRecurrenceDue(rule, c.from)
		if !ok || !next.Equal(c.want) {
			t.Fatalf("%s: next = %v, %v, want %v", c.name, next, ok, c.want)
		}
	}
}

func TestNextRecurrenceDueMonthly(t *testing.T) {
	cases := []struct {
		from     time.Time
		interval int
		want     time.Time
	}{
		// Обрезка до конца месяца: шаг идёт от предыдущего срока.
		{time.Date(2026, 1, 31, 9, 0, 0, 0, time.UTC), 1, time.Date(2026, 2, 28, 9, 0, 0, 0, time.UTC)},
		{time.Date(2026, 2, 28, 9, 0, 0, 0, time.UTC), 1, time.Date(2026, 3, 28, 9, 0, 0, 0, time.UTC)},
		{time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC), 2, time.Date(2027, 1, 30, 9, 0, 0, 0, time.UTC)},
		{time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC), 1, time.Date(2027, 1, 15, 9, 0, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		rule := &WorkRecurrence{Frequency: WorkRecurrenceMonthly, Interval: c.interval}
		next, ok := NextRecurrenceDue(rule, c.from)
		if !ok || !next.Equal(c.want) {
			t.Fatalf("monthly(%v, %d) = %v, %v, want %v", c.from, c.interval, next, ok, c.want)
		}
	}
}

// Live round-trip стора правил (таблица work_task_recurrence, миграция 0056).
func TestWorkRecurrenceLiveRoundTrip(t *testing.T) {
	store := workOSLiveStore(t)
	ctx := context.Background()

	// Re-runs share one database: wipe the fixed-id fixtures first.
	_, _ = store.pool.Exec(ctx, `DELETE FROM work_task_recurrence WHERE task_id IN ('rec-task-1','rec-task-2')`)
	_, _ = store.pool.Exec(ctx, `DELETE FROM work_task WHERE id IN ('rec-task-1','rec-task-2')`)

	template := &WorkTask{
		ID: "rec-task-1", Title: "Еженедельная сводка", Status: WorkStatusInbox,
		OwnerID: "u1", CreatedBy: "u1",
	}
	if err := store.CreateWorkTask(ctx, template); err != nil {
		t.Fatalf("create template: %v", err)
	}
	t.Cleanup(func() {
		_, _ = store.pool.Exec(context.Background(), `DELETE FROM work_task WHERE id IN ('rec-task-1','rec-task-2')`)
	})

	t0 := time.Date(2026, 7, 2, 9, 0, 0, 0, time.UTC)
	rule := &WorkRecurrence{
		TaskID: "rec-task-1", Frequency: WorkRecurrenceDaily, Interval: 2,
		ByWeekday: []string{}, NextDueAt: t0, CreatedAt: t0,
	}
	if err := store.UpsertRecurrence(ctx, rule); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, err := store.GetRecurrence(ctx, "rec-task-1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Frequency != WorkRecurrenceDaily || got.Interval != 2 || !got.NextDueAt.Equal(t0) {
		t.Fatalf("got = %+v", got)
	}

	// Обновление сохраняет позицию серии (created_at, generated_count).
	if err := store.IncrementGenerated(ctx, "rec-task-1", t0.AddDate(0, 0, 2)); err != nil {
		t.Fatalf("increment: %v", err)
	}
	if err := store.UpsertRecurrence(ctx, &WorkRecurrence{
		TaskID: "rec-task-1", Frequency: WorkRecurrenceWeekly, Interval: 1,
		ByWeekday: []string{"mon"}, NextDueAt: t0.AddDate(0, 0, 7), CreatedAt: t0.AddDate(0, 0, 100),
	}); err != nil {
		t.Fatalf("upsert update: %v", err)
	}
	got, err = store.GetRecurrence(ctx, "rec-task-1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.GeneratedCount != 1 {
		t.Fatalf("generated_count = %d, want 1", got.GeneratedCount)
	}
	if !got.CreatedAt.Equal(t0) {
		t.Fatalf("created_at = %v, want %v (series must survive updates)", got.CreatedAt, t0)
	}
	if len(got.ByWeekday) != 1 || got.ByWeekday[0] != "mon" {
		t.Fatalf("by_weekday = %v", got.ByWeekday)
	}

	// ListDueRecurrences видит наступивший срок (обновление передвинуло его
	// на t0+7) и не видит будущий.
	due, err := store.ListDueRecurrences(ctx, t0.AddDate(0, 0, 8))
	if err != nil {
		t.Fatalf("list due: %v", err)
	}
	if len(due) != 1 || due[0].TaskID != "rec-task-1" {
		t.Fatalf("due = %+v", due)
	}
	due, err = store.ListDueRecurrences(ctx, t0.AddDate(0, 0, 6))
	if err != nil {
		t.Fatalf("list due: %v", err)
	}
	if len(due) != 0 {
		t.Fatalf("due before the first release = %+v", due)
	}

	// Экземпляры серии — дочерние задачи шаблона.
	instance := &WorkTask{
		ID: "rec-task-2", Title: "Еженедельная сводка", Status: WorkStatusInbox,
		OwnerID: "u1", CreatedBy: "u1", ParentTaskID: "rec-task-1",
	}
	if err := store.CreateWorkTask(ctx, instance); err != nil {
		t.Fatalf("create instance: %v", err)
	}
	instances, err := store.ListRecurrenceInstances(ctx, "rec-task-1")
	if err != nil {
		t.Fatalf("instances: %v", err)
	}
	if len(instances) != 1 || instances[0].ID != "rec-task-2" {
		t.Fatalf("instances = %+v", instances)
	}

	// Снятие правила идемпотентно; экземпляры не трогаются.
	deleted, err := store.DeleteRecurrence(ctx, "rec-task-1")
	if err != nil || !deleted {
		t.Fatalf("delete = %v, %v", deleted, err)
	}
	deleted, err = store.DeleteRecurrence(ctx, "rec-task-1")
	if err != nil || deleted {
		t.Fatalf("second delete = %v, %v", deleted, err)
	}
	if _, err := store.GetRecurrence(ctx, "rec-task-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete = %v, want ErrNotFound", err)
	}
	instances, err = store.ListRecurrenceInstances(ctx, "rec-task-1")
	if err != nil || len(instances) != 1 {
		t.Fatalf("instances after rule delete = %+v, %v", instances, err)
	}
}
