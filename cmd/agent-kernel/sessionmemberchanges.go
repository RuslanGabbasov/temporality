package main

// Изменения других участников команды в сессии
// (docs/worksession-improvments.md §4.1, §13 «Восстановление»).
//
// «Система должна определить, что изменилось с момента последнего посещения:
// … что изменили другие участники.» Критерий приёмки: «Учитываются действия
// агентов и других участников.»
//
// Источник — журнал наблюдений: там у каждого события есть актор. Берутся
// события проекта сессии, где актор — человек, и это НЕ текущий пользователь,
// после момента последнего посещения, и событие связано с сессией (её
// запуск, её work item или явная отметка session_id).
//
// Ничего не выдумывается: журнал недоступен — честная ошибка, а не пустой
// список, похожий на «коллеги ничего не делали».

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// memberChange — действие другого участника команды в сессии.
type memberChange struct {
	EventID    string    `json:"event_id"`
	OccurredAt time.Time `json:"occurred_at"`
	// Actor — кто изменил: имя, если известно, иначе его id.
	Actor string `json:"actor"`
	// ActorID — идентификатор участника для ссылки и аватара.
	ActorID string `json:"actor_id"`
	// Type — тип события журнала: task.updated, artifact.reviewed, …
	Type string `json:"type"`
	// Text — что произошло, человеческим языком.
	Text string `json:"text"`
	// Ref — на что ссылается изменение: id сущности.
	Ref string `json:"ref,omitempty"`
	// RunID — запуск, если изменение связано с ним.
	RunID string `json:"run_id,omitempty"`
}

// memberChangesQuery — параметры выборки.
type memberChangesQuery struct {
	// Since — момент последнего посещения (ISO): берём изменения после него.
	Since string
	// ViewerID — кто смотрит: его собственные действия в «изменениях других
	// участников» не нужны.
	ViewerID string
}

// collectSessionMemberChanges читает изменения других участников сессии.
func (d *desktopAPI) collectSessionMemberChanges(ctx context.Context, session *workspace.WorkSession, query memberChangesQuery) ([]memberChange, int, error) {
	if strings.TrimSpace(d.journalURL) == "" {
		return nil, http.StatusBadGateway, errors.New("event journal is not configured")
	}
	// События проекта сессии: журнал фильтрует по проекту, дальше отбираем
	// сами — по актору и по связи с сессией.
	events, status, err := d.journalEventsForProject(ctx, session.ProjectID)
	if err != nil {
		return nil, status, err
	}
	return filterMemberChanges(events, session, query), http.StatusOK, nil
}

// filterMemberChanges отбирает чужие действия, относящиеся к сессии.
func filterMemberChanges(events []observation.Event, session *workspace.WorkSession, query memberChangesQuery) []memberChange {
	since := parseMoment(query.Since)
	runIDs := map[string]bool{}
	taskIDs := map[string]bool{}
	for _, link := range session.Links {
		switch link.Kind {
		case "run":
			runIDs[link.RefID] = true
		case "task":
			taskIDs[link.RefID] = true
		}
	}
	out := []memberChange{}
	for _, event := range events {
		// Только люди: действия агентов и системы считаются отдельно и уже
		// показаны в сводке как работа агентов.
		if event.Context.Actor.Type != "human" {
			continue
		}
		actorID := event.Context.Actor.ID
		if actorID == "" || actorID == query.ViewerID {
			continue
		}
		if since != nil && !event.OccurredAt.After(*since) {
			continue
		}
		if !eventBelongsToSession(event, session, runIDs, taskIDs) {
			continue
		}
		out = append(out, memberChange{
			EventID:    event.EventID,
			OccurredAt: event.OccurredAt,
			Actor:      actorID,
			ActorID:    actorID,
			Type:       event.Type,
			Text:       memberChangeText(event),
			Ref:        memberChangeRef(event),
			RunID:      event.Context.Run,
		})
	}
	return out
}

// eventBelongsToSession связывает событие с сессией: её запуск, её work item
// или явная отметка session_id в данных события.
func eventBelongsToSession(event observation.Event, session *workspace.WorkSession, runIDs, taskIDs map[string]bool) bool {
	if event.Context.Run != "" && runIDs[event.Context.Run] {
		return true
	}
	if event.Context.Task != "" && taskIDs[event.Context.Task] {
		return true
	}
	if marked, ok := event.Data["session_id"].(string); ok && marked != "" && marked == session.ID {
		return true
	}
	return false
}

// memberChangeText — что произошло, человеческим языком.
func memberChangeText(event observation.Event) string {
	switch {
	case strings.HasPrefix(event.Type, "task."):
		return "изменил задачу"
	case strings.HasPrefix(event.Type, "artifact."):
		return "работал с результатом"
	case strings.HasPrefix(event.Type, "run."):
		return "работал над запуском"
	case strings.HasPrefix(event.Type, "human."):
		return "принял решение"
	case strings.HasPrefix(event.Type, "conversation.") || strings.HasPrefix(event.Type, "message."):
		return "обновил диалог"
	default:
		return "внёс изменение"
	}
}

// memberChangeRef — на что ссылается изменение.
func memberChangeRef(event observation.Event) string {
	if event.Context.Task != "" {
		return event.Context.Task
	}
	if event.Context.Run != "" {
		return event.Context.Run
	}
	if id, ok := event.Data["artifact_id"].(string); ok && id != "" {
		return id
	}
	return event.EventID
}

// parseMoment разбирает момент времени из запроса; пусто или мусор — nil,
// то есть «без ограничения по времени», а не «ничего не показывать».
func parseMoment(raw string) *time.Time {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339, trimmed)
	if err != nil {
		return nil
	}
	return &parsed
}

// journalEventsForProject читает события проекта из журнала (с ограничением по
// страницам, чтобы не вычитывать весь журнал сессии).
func (d *desktopAPI) journalEventsForProject(ctx context.Context, project string) ([]observation.Event, int, error) {
	var collected []observation.Event
	cursor := ""
	for page := 0; page < 5; page++ {
		events, next, status, err := d.journalPage(ctx, project, "", cursor)
		if err != nil {
			return nil, status, err
		}
		collected = append(collected, events...)
		if next == "" {
			break
		}
		cursor = next
	}
	return collected, http.StatusOK, nil
}
