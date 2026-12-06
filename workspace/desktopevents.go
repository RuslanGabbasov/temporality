package workspace

// Additive-чтение журнала observation_events для Desktop WS-канала событий
// (cmd/agent-kernel/desktop_events.go): страницы строго после кортеж-курсора
// (occurred_at, received_at, source_id, event_id) — тот же кортеж, что
// observation.EncodeCursor отдаёт клиенту, — плюс хвост/начало журнала и
// watermark-sweep по work_task_event. Существующие файлы workspace/ не
// меняются; всё здесь только читает.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/temporality-project/temporality/observation"
)

// DesktopStreamEvent — строка журнала в конверте temporality.event/1
// (колонки observation_events маппятся 1:1).
type DesktopStreamEvent = observation.Event

// desktopEventColumns — колонки observation_events в порядке полей
// observation.Event (scanDesktopEvent читает их же).
const desktopEventColumns = `source_id, event_id, schema, occurred_at, received_at, integration, source_version,
	project_id, run_id, task_id, actor_id, actor_type, parent_event_id, type, data, evidence`

// ListDesktopEvents возвращает события журнала строго после кортеж-курсора
// after = (occurred_at, received_at, source_id, event_id) (RFC3339Nano; пустой
// кортеж — с начала журнала) в порядке кортежа. types — точные имена типов
// (пусто — все), limit ≤ 0 → 100, максимум 500. Фильтрация видимости
// (task/project/id) — на стороне вызывающего: у метода нет пользователя,
// WS-сессия Desktop применяет principal.AllowedProjects и владельца задачи.
func (s *Store) ListDesktopEvents(ctx context.Context, after [4]string, types []string, limit int) ([]DesktopStreamEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	query := `SELECT ` + desktopEventColumns + ` FROM observation_events`
	clauses := []string{}
	args := []any{}
	if after != [4]string{} {
		occurredAt, err := time.Parse(time.RFC3339Nano, after[0])
		if err != nil {
			return nil, errors.New("desktop events: invalid cursor occurred_at")
		}
		receivedAt, err := time.Parse(time.RFC3339Nano, after[1])
		if err != nil {
			return nil, errors.New("desktop events: invalid cursor received_at")
		}
		args = append(args, occurredAt, receivedAt, after[2], after[3])
		clauses = append(clauses, `(occurred_at, received_at, source_id, event_id) > ($1, $2, $3, $4)`)
	}
	if len(types) > 0 {
		args = append(args, types)
		clauses = append(clauses, `type = ANY($`+itoa(len(args))+`)`)
	}
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, ` AND `)
	}
	args = append(args, limit)
	query += ` ORDER BY occurred_at, received_at, source_id, event_id LIMIT $` + itoa(len(args))
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []DesktopStreamEvent{}
	for rows.Next() {
		event, err := scanDesktopEvent(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, event)
	}
	return result, rows.Err()
}

// DesktopEventTail — последнее (новейшее) событие журнала; ok=false — журнал
// пуст. Клиентский EventCursor снимка строится отсюда.
func (s *Store) DesktopEventTail(ctx context.Context) (DesktopStreamEvent, bool, error) {
	return s.desktopEventBound(ctx, `ORDER BY occurred_at DESC, received_at DESC, source_id DESC, event_id DESC`)
}

// DesktopEventHead — самое старое живое событие; ok=false — журнал пуст.
// Позиция курсора раньше него означает retention-разрыв (события между
// курсором и head вычищены) — клиенту нужен gap и перезапрос снимка.
func (s *Store) DesktopEventHead(ctx context.Context) (DesktopStreamEvent, bool, error) {
	return s.desktopEventBound(ctx, `ORDER BY occurred_at, received_at, source_id, event_id`)
}

func (s *Store) desktopEventBound(ctx context.Context, order string) (DesktopStreamEvent, bool, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+desktopEventColumns+` FROM observation_events `+order+` LIMIT 1`)
	event, err := scanDesktopEvent(row)
	if errors.Is(err, ErrNotFound) {
		return DesktopStreamEvent{}, false, nil
	}
	if err != nil {
		return DesktopStreamEvent{}, false, err
	}
	return event, true, nil
}

// ListWorkTaskEventsAfter — события истории задач с id > afterID (watermark-
// sweep Desktop-канала), старые первыми.
func (s *Store) ListWorkTaskEventsAfter(ctx context.Context, afterID int64, limit int) ([]WorkTaskEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, task_id, actor, kind, payload, created_at
		 FROM work_task_event WHERE id > $1 ORDER BY id LIMIT $2`, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkTaskEvent{}
	for rows.Next() {
		var e WorkTaskEvent
		if err := rows.Scan(&e.ID, &e.TaskID, &e.Actor, &e.Kind, &e.Payload, &e.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, rows.Err()
}

// LatestWorkTaskEventID — текущий максимум id work_task_event (стартовый
// watermark sweep'а: история до запуска клиенту не пересылается).
func (s *Store) LatestWorkTaskEventID(ctx context.Context) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(max(id), 0) FROM work_task_event`).Scan(&id)
	return id, err
}

// scanDesktopEvent читает одну строку observation_events. pgx.Row — и
// pgx.Row (одна строка), и pgx.Rows (текущая строка курсора).
func scanDesktopEvent(row pgx.Row) (DesktopStreamEvent, error) {
	var event DesktopStreamEvent
	var data, evidence []byte
	err := row.Scan(
		&event.Source.ID, &event.EventID, &event.Schema, &event.OccurredAt, &event.ReceivedAt,
		&event.Source.Integration, &event.Source.Version,
		&event.Context.Project, &event.Context.Run, &event.Context.Task,
		&event.Context.Actor.ID, &event.Context.Actor.Type, &event.Context.ParentEventID,
		&event.Type, &data, &evidence,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return DesktopStreamEvent{}, ErrNotFound
	}
	if err != nil {
		return DesktopStreamEvent{}, err
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &event.Data); err != nil {
			return DesktopStreamEvent{}, err
		}
	}
	if len(evidence) > 0 {
		if err := json.Unmarshal(evidence, &event.Evidence); err != nil {
			return DesktopStreamEvent{}, err
		}
	}
	return event, nil
}
