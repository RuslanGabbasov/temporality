package main

// Запись встречи в календарь владельца (режим «собеседник-ассистент», фаза 3).
// Синхронизация остаётся read-only: создание события идёт в почтовый ящик
// владельца через EventWriter провайдера (только EWS в этой фазе), а в кэш
// оно возвращается обычным Fetch — фоновым ресинком сразу после записи или
// ближайшим циклом. Чужие ящики и приглашения не адресуются: ассистент
// пишет только в свой календарь (SendToNone на проводе).

import (
	"context"
	"errors"
	"strings"

	"github.com/temporality-project/temporality/kernel/calendar"
	"github.com/temporality-project/temporality/workspace"
)

// assistantMeetingFunc creates one event in a user's connected calendar; the
// seam the assistant tool injects (production: calendarSyncEngine method).
type assistantMeetingFunc func(ctx context.Context, userID string, ev calendar.NewEvent) (string, error)

// CreateCalendarEvent создаёт событие в первом включённом календаре
// пользователя с поддержкой записи (EWS). Распечатка креденшела — та же, что
// у синхронизации; успех запускает фоновый ресинк, чтобы встреча сразу
// появилась в плане дня.
func (e *calendarSyncEngine) CreateCalendarEvent(ctx context.Context, userID string, ev calendar.NewEvent) (string, error) {
	calendars, err := e.store.ListWorkspaceCalendars(ctx, userID)
	if err != nil {
		return "", err
	}
	var target *workspace.WorkspaceCalendar
	for i := range calendars {
		if calendars[i].Enabled && strings.EqualFold(strings.TrimSpace(calendars[i].Provider), "ews") {
			target = &calendars[i]
			break
		}
	}
	if target == nil {
		return "", errors.New("для записи встречи нужен включённый календарь Exchange (EWS) — подключите его в настройках синхронизации календаря")
	}
	provider, err := e.providerFor(ctx, target)
	if err != nil {
		return "", err
	}
	writer, ok := provider.(calendar.EventWriter)
	if !ok {
		return "", errors.New("провайдер календаря не поддерживает запись встреч")
	}
	uid, err := writer.CreateEvent(ctx, ev)
	if err != nil {
		return "", err
	}
	_ = e.store.RecordAccessAudit(ctx, userID, "calendar.event.created", "workspace_calendar", target.ID,
		map[string]any{"uid": uid, "title": ev.Title, "start": ev.Start.UTC().Format("2006-01-02T15:04:05Z")})
	// Созданное событие должно быть видно в плане дня сразу: фоновый ресинк
	// без привязки к ctx хода (переживает ответ модели).
	go func() {
		bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), calendarSyncTimeout)
		defer cancel()
		if err := e.SyncCalendarNow(bgCtx, target); err != nil && e.log != nil {
			e.log.Warn("calendar resync after create", "calendar", target.ID, "error", err)
		}
	}()
	return uid, nil
}
