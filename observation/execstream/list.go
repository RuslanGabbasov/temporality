package execstream

import (
	"context"
	"errors"
	"time"

	"github.com/temporality-project/temporality/observation"
)

// EventReader — чтение журнала наблюдений (§19.4). *workspace.Store реализует
// поверхность ListDesktopEvents (workspace/desktopevents.go); тесты подменяют
// фейками. after — кортеж-курсор (occurred_at, received_at, source_id, event_id),
// types — точные имена типов, limit ≤ 0 → 100.
type EventReader interface {
	ListDesktopEvents(ctx context.Context, after [4]string, types []string, limit int) ([]observation.Event, error)
}

// Query — фильтры «Получение событий» (§15.3). Пустое поле — без ограничения.
type Query struct {
	RunID       string
	TargetID    string
	WorkspaceID string
	MandateID   string
	SessionID   string
	OperationID string
	Type        string
	Since       *time.Time
	// Cursor — позиция продолжения (next_cursor предыдущей страницы).
	Cursor string
	// Limit — размер страницы (1..500; 0 → 100).
	Limit int
	// AllowedProjects — проекты principal'а (правило видимости desktop-канала:
	// событие без project видно всем); nil — без ограничений.
	AllowedProjects map[string]bool
}

// Page — страница событий с курсором продолжения (§15.4: переподключение
// передаёт последний полученный cursor).
type Page struct {
	Events     []ExecutionEvent `json:"events"`
	NextCursor string           `json:"next_cursor,omitempty"`
}

// List читает события журнала по фильтрам с курсорной пагинацией (как
// observations/desktop-events). Порядок — кортеж-курсор журнала; NextCursor
// выставляется, когда страница заполнена и продолжение возможно.
func List(ctx context.Context, reader EventReader, q Query) (Page, error) {
	if reader == nil {
		return Page{}, errors.New("execution events: journal reader is required")
	}
	limit, err := observation.NormalizeLimit(q.Limit)
	if err != nil {
		return Page{}, err
	}
	after, err := CursorTuple(q.Cursor)
	if err != nil {
		return Page{}, err
	}
	var types []string
	if q.Type != "" {
		types = []string{q.Type}
	}
	pageSize := limit * 2
	if pageSize < 200 {
		pageSize = 200
	}
	if pageSize > 500 {
		pageSize = 500
	}
	events := make([]ExecutionEvent, 0, limit)
	var last observation.Event
	exhausted := false
	for len(events) < limit {
		rows, err := reader.ListDesktopEvents(ctx, after, types, pageSize)
		if err != nil {
			return Page{}, err
		}
		if len(rows) == 0 {
			exhausted = true
			break
		}
		full := len(rows) == pageSize
		moreInBatch := false
		for i, row := range rows {
			// Курсор двигается по каждой просмотренной строке: отброшенные
			// фильтром события не перечитываются на следующей странице.
			after = rowTuple(row)
			if !matches(q, row) {
				continue
			}
			last = row
			events = append(events, FromObservation(row))
			if len(events) == limit {
				moreInBatch = i < len(rows)-1
				break
			}
		}
		if len(events) == limit {
			// Кончился бюджет страницы: продолжение есть, если пачка не
			// доработана или была полной (за её краем может быть ещё).
			exhausted = !moreInBatch && !full
			break
		}
		if !full {
			exhausted = true
			break
		}
	}
	page := Page{Events: events}
	if len(events) == limit && !exhausted {
		page.NextCursor = CursorOf(last)
	}
	return page, nil
}

// matches — предикат фильтров Query поверх строки журнала.
func matches(q Query, row observation.Event) bool {
	if q.Type != "" && row.Type != q.Type {
		return false
	}
	if q.Since != nil && row.OccurredAt.Before(*q.Since) {
		return false
	}
	if project := row.Context.Project; project != "" && q.AllowedProjects != nil && !q.AllowedProjects[project] {
		return false
	}
	event := FromObservation(row)
	if q.RunID != "" && event.Correlation.RunID != q.RunID {
		return false
	}
	if q.TargetID != "" && event.Correlation.TargetID != q.TargetID {
		return false
	}
	if q.WorkspaceID != "" && event.Correlation.WorkspaceID != q.WorkspaceID {
		return false
	}
	if q.MandateID != "" && event.Correlation.MandateID != q.MandateID {
		return false
	}
	if q.SessionID != "" && event.Correlation.SessionID != q.SessionID {
		return false
	}
	if q.OperationID != "" && event.Correlation.OperationID != q.OperationID {
		return false
	}
	return true
}

// CursorOf — позиция события в кортеж-курсоре (received_at ?? occurred_at —
// тот же приём, что у desktop-канала событий).
func CursorOf(ev observation.Event) string {
	receivedAt := ev.ReceivedAt
	if receivedAt.IsZero() {
		receivedAt = ev.OccurredAt
	}
	return observation.EncodeCursor(observation.Event{
		OccurredAt: ev.OccurredAt,
		ReceivedAt: receivedAt,
		Source:     observation.Source{ID: ev.Source.ID},
		EventID:    ev.EventID,
	})
}

// rowTuple — кортеж позиции строки журнала (для сравнений и SQL-чтения).
func rowTuple(ev observation.Event) [4]string {
	receivedAt := ev.ReceivedAt
	if receivedAt.IsZero() {
		receivedAt = ev.OccurredAt
	}
	return [4]string{
		ev.OccurredAt.UTC().Format(time.RFC3339Nano),
		receivedAt.UTC().Format(time.RFC3339Nano),
		ev.Source.ID,
		ev.EventID,
	}
}

// CursorTuple — кортеж позиции из клиентского курсора (пустой/нулевой — с
// начала журнала). Невалидный курсор — ошибка (клиенту нужен явный gap).
func CursorTuple(value string) ([4]string, error) {
	if value == "" {
		return [4]string{}, nil
	}
	cursor, err := observation.DecodeCursor(value)
	if err != nil {
		return [4]string{}, err
	}
	return [4]string{
		cursor.OccurredAt.UTC().Format(time.RFC3339Nano),
		cursor.ReceivedAt.UTC().Format(time.RFC3339Nano),
		cursor.SourceID,
		cursor.EventID,
	}, nil
}

// TupleCursor — обратное преобразование (для фейков и сравнений).
func TupleCursor(tuple [4]string) string {
	if tuple == ([4]string{}) {
		return ""
	}
	occurredAt, _ := time.Parse(time.RFC3339Nano, tuple[0])
	receivedAt, _ := time.Parse(time.RFC3339Nano, tuple[1])
	return observation.EncodeCursor(observation.Event{
		OccurredAt: occurredAt,
		ReceivedAt: receivedAt,
		Source:     observation.Source{ID: tuple[2]},
		EventID:    tuple[3],
	})
}
