package workspace

// Повторяющиеся обязательства (ТЗ temporality-desktop.md §3.5): правило серии
// живёт на задаче-шаблоне (work_task_recurrence.task_id), каждый выпуск —
// отдельная дочерняя задача (parent_task_id = шаблон) со сдвинутым сроком,
// поэтому история предыдущих выполнений неизменяема. Математика сроков —
// NextRecurrenceDue; генерация экземпляров идёт sweep'ом в cmd/agent-kernel
// (desktop_recurrence.go).

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Частоты правила (§3.5).
const (
	WorkRecurrenceDaily   = "daily"
	WorkRecurrenceWeekly  = "weekly"
	WorkRecurrenceMonthly = "monthly"
)

// WorkRecurrence — правило серии. Следующий выпуск наступает в next_due_at;
// generated_count — уже созданные выпуски (лимит occurrences). Обновление
// правила не трогает счётчик и created_at — серия продолжается с того же
// места, пока не изменится расписание.
type WorkRecurrence struct {
	TaskID         string     `json:"task_id"`
	Frequency      string     `json:"frequency"`
	Interval       int        `json:"interval"`
	ByWeekday      []string   `json:"by_weekday"`
	Until          *time.Time `json:"until"`
	Occurrences    *int       `json:"occurrences"`
	NextDueAt      time.Time  `json:"next_due_at"`
	GeneratedCount int        `json:"generated_count"`
	CreatedAt      time.Time  `json:"created_at"`
}

// NormalizeRecurrenceFrequency складывает частоту в словарь правила.
func NormalizeRecurrenceFrequency(frequency string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(frequency)) {
	case WorkRecurrenceDaily:
		return WorkRecurrenceDaily, true
	case WorkRecurrenceWeekly:
		return WorkRecurrenceWeekly, true
	case WorkRecurrenceMonthly:
		return WorkRecurrenceMonthly, true
	default:
		return "", false
	}
}

// workRecurrenceWeekdays — словарь дней недели правила (three-letter, lower).
var workRecurrenceWeekdays = map[string]bool{
	"mon": true, "tue": true, "wed": true, "thu": true, "fri": true, "sat": true, "sun": true,
}

// NormalizeRecurrenceWeekdays складывает и дедуплицирует дни недели; false —
// неизвестный день.
// workRecurrenceWeekdayAliases — полные имена дней принимаются и сводятся к
// трёхбуквенным формам (клиентская модель RecurrenceRule не нормализует).
var workRecurrenceWeekdayAliases = map[string]string{
	"monday": "mon", "tuesday": "tue", "wednesday": "wed", "thursday": "thu",
	"friday": "fri", "saturday": "sat", "sunday": "sun",
}

func NormalizeRecurrenceWeekdays(days []string) ([]string, bool) {
	out := []string{}
	seen := map[string]bool{}
	for _, day := range days {
		d := strings.ToLower(strings.TrimSpace(day))
		if alias, ok := workRecurrenceWeekdayAliases[d]; ok {
			d = alias
		}
		if !workRecurrenceWeekdays[d] {
			return nil, false
		}
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out, true
}

// NextRecurrenceDue — первый срок серии строго после from (§3.5): daily
// +interval дней; weekly — ближайший день из by_weekday в остатке текущей
// недели (неделя с понедельника), иначе первый день недели через interval
// недель (пустой список — просто +interval недель); monthly +interval месяцев
// с обрезкой до конца месяца. false — правило без шага (нормализованные
// правила этого не дают).
func NextRecurrenceDue(r *WorkRecurrence, from time.Time) (time.Time, bool) {
	step := r.Interval
	if step < 1 {
		step = 1
	}
	switch r.Frequency {
	case WorkRecurrenceDaily:
		return from.AddDate(0, 0, step), true
	case WorkRecurrenceWeekly:
		return nextWeeklyDue(from, step, r.ByWeekday), true
	case WorkRecurrenceMonthly:
		return addRecurrenceMonths(from, step), true
	default:
		return time.Time{}, false
	}
}

// nextWeeklyDue ищет следующий день из days: сначала в остатке текущей недели
// from, иначе — в неделе через interval недель (сетка недель привязана к
// неделе текущего срока, поэтому шаг устойчив при нескольких днях).
func nextWeeklyDue(from time.Time, interval int, days []string) time.Time {
	if len(days) == 0 {
		return from.AddDate(0, 0, 7*interval)
	}
	set := map[string]bool{}
	for _, d := range days {
		set[d] = true
	}
	base := from.UTC()
	midnight := time.Date(base.Year(), base.Month(), base.Day(), 0, 0, 0, 0, time.UTC)
	clock := base.Sub(midnight)
	week := recurrenceWeekStart(midnight)
	for day := midnight.AddDate(0, 0, 1); day.Before(week.AddDate(0, 0, 7)); day = day.AddDate(0, 0, 1) {
		if set[recurrenceWeekdayKey(day)] {
			return day.Add(clock)
		}
	}
	target := week.AddDate(0, 0, 7*interval)
	for i := 0; i < 7; i++ {
		day := target.AddDate(0, 0, i)
		if set[recurrenceWeekdayKey(day)] {
			return day.Add(clock)
		}
	}
	return from.AddDate(0, 0, 7*interval)
}

var recurrenceWeekdayKeys = [...]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

func recurrenceWeekdayKey(t time.Time) string {
	return recurrenceWeekdayKeys[t.Weekday()]
}

// recurrenceWeekStart — понедельник недели даты t (полночь UTC).
func recurrenceWeekStart(t time.Time) time.Time {
	offset := (int(t.Weekday()) + 6) % 7 // Monday=0 ... Sunday=6
	return t.AddDate(0, 0, -offset)
}

// addRecurrenceMonths шагает на months месяцев, обрезая день до конца месяца
// (31 января + 1 месяц = 28/29 февраля).
func addRecurrenceMonths(t time.Time, months int) time.Time {
	year, month, day := t.Date()
	total := int(month) - 1 + months
	year += total / 12
	month = time.Month(total%12 + 1)
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(year, month, day, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
}

const workRecurrenceColumns = `task_id, frequency, "interval", by_weekday, until_at, occurrences, next_due_at, generated_count, created_at`

// scanWorkRecurrence читает одно правило.
func scanWorkRecurrence(row pgx.Row) (*WorkRecurrence, error) {
	var r WorkRecurrence
	err := row.Scan(&r.TaskID, &r.Frequency, &r.Interval, &r.ByWeekday, &r.Until, &r.Occurrences,
		&r.NextDueAt, &r.GeneratedCount, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if r.ByWeekday == nil {
		r.ByWeekday = []string{}
	}
	return &r, nil
}

// UpsertRecurrence сохраняет правило серии; конфликт обновляет расписание, но
// не трогает generated_count и created_at.
func (s *Store) UpsertRecurrence(ctx context.Context, r *WorkRecurrence) error {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	if r.ByWeekday == nil {
		r.ByWeekday = []string{}
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO work_task_recurrence (task_id, frequency, "interval", by_weekday, until_at, occurrences, next_due_at, generated_count, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, 0, $8)
		 ON CONFLICT (task_id) DO UPDATE SET
			frequency = EXCLUDED.frequency, "interval" = EXCLUDED."interval",
			by_weekday = EXCLUDED.by_weekday, until_at = EXCLUDED.until_at,
			occurrences = EXCLUDED.occurrences, next_due_at = EXCLUDED.next_due_at`,
		r.TaskID, r.Frequency, r.Interval, textArray(r.ByWeekday), r.Until, r.Occurrences, r.NextDueAt, r.CreatedAt)
	return err
}

// GetRecurrence возвращает правило одной серии.
func (s *Store) GetRecurrence(ctx context.Context, taskID string) (*WorkRecurrence, error) {
	return scanWorkRecurrence(s.pool.QueryRow(ctx,
		`SELECT `+workRecurrenceColumns+` FROM work_task_recurrence WHERE task_id = $1`, taskID))
}

// DeleteRecurrence останавливает серию; созданные экземпляры не трогаются.
// false — правила уже не было (идемпотентное снятие).
func (s *Store) DeleteRecurrence(ctx context.Context, taskID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM work_task_recurrence WHERE task_id = $1`, taskID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ListDueRecurrences — серии, у которых наступил следующий выпуск.
func (s *Store) ListDueRecurrences(ctx context.Context, now time.Time) ([]WorkRecurrence, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+workRecurrenceColumns+` FROM work_task_recurrence WHERE next_due_at <= $1 ORDER BY next_due_at`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkRecurrence{}
	for rows.Next() {
		r, err := scanWorkRecurrence(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *r)
	}
	return result, rows.Err()
}

// IncrementGenerated фиксирует выпуск: generated_count+1 и новый next_due_at.
func (s *Store) IncrementGenerated(ctx context.Context, taskID string, nextDueAt time.Time) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE work_task_recurrence SET generated_count = generated_count + 1, next_due_at = $2
		 WHERE task_id = $1`, taskID, nextDueAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListRecurrenceInstances — созданные выпуски серии (дочерние задачи шаблона);
// WorkTaskFilter не фильтрует по parent_task_id — прямая выборка.
func (s *Store) ListRecurrenceInstances(ctx context.Context, seriesTaskID string) ([]WorkTask, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+workTaskColumns+` FROM work_task WHERE parent_task_id = $1 ORDER BY created_at, id`, seriesTaskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWorkTasks(rows)
}

// ListRecurrencesForTasks — правила повторения для набора задач одним запросом
// (для списков и снимка состояния; без N+1).
func (s *Store) ListRecurrencesForTasks(ctx context.Context, taskIDs []string) (map[string]WorkRecurrence, error) {
	out := make(map[string]WorkRecurrence, len(taskIDs))
	if len(taskIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT task_id, frequency, "interval", by_weekday, until_at, occurrences, next_due_at, generated_count, created_at
		 FROM work_task_recurrence WHERE task_id = ANY($1)`, taskIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r WorkRecurrence
		if err := rows.Scan(&r.TaskID, &r.Frequency, &r.Interval, &r.ByWeekday,
			&r.Until, &r.Occurrences, &r.NextDueAt, &r.GeneratedCount, &r.CreatedAt); err != nil {
			return nil, err
		}
		out[r.TaskID] = r
	}
	return out, rows.Err()
}
