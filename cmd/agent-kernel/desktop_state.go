package main

// GET /v1/desktop/state — снимок состояния пользователя (§16.2, §15.2):
// сервер — источник истины; Desktop кэширует снимок и живёт на событиях.

import (
	"context"
	"net/http"
	"time"

	"github.com/temporality-project/temporality/controlplane"
)

func (d *desktopAPI) registerDesktopStateRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("GET /v1/desktop/state", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		snapshot, err := d.buildSnapshot(req.Context(), userID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, snapshot)
	})

	mux.HandleFunc("GET /v1/desktop/ping", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"protocol_version": "temporality.desktop/1",
			"server_time":      time.Now().UTC(),
		})
	})
}

// errUnauthorized — единая ошибка отсутствия идентичности пользователя.
var errUnauthorized = &desktopAPIError{Code: "unauthorized", Message: "request has no user identity"}

type desktopAPIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *desktopAPIError) Error() string { return e.Code + ": " + e.Message }

// buildSnapshot собирает снимок из доменных моделей сервера. Каждый раздел
// собирается своим модулем (collect*); недоступные разделы дают пустой список,
// а не ошибку: клиент обязан оставаться работоспособным при частичных данных.
func (d *desktopAPI) buildSnapshot(ctx context.Context, userID string) (desktopStateSnapshot, error) {
	snapshot := desktopStateSnapshot{
		TakenAt:           time.Now().UTC(),
		Tasks:             []desktopTask{},
		Projects:          []desktopProject{},
		Workspaces:        []desktopWorkspace{},
		Goals:             []desktopGoal{},
		CalendarEvents:    []desktopCalendarEvent{},
		TimeBlocks:        []desktopTimeBlock{},
		Inbox:             []desktopInboxItem{},
		AgentTasks:        []desktopAgentTask{},
		Agents:            []desktopAgent{},
		Artifacts:         []desktopArtifact{},
		HitlRequests:      []desktopHitlRequestCtx{},
		Mandates:          []desktopMandate{},
		ExecutionNodes:    []desktopExecutionNode{},
		ExecutionSessions: []desktopExecutionSession{},
		Notifications:     []desktopNotification{},
		EventCursor:       d.eventCursor(),
	}

	if person, err := d.collectPerson(ctx, userID); err == nil {
		snapshot.Person = person
	}

	type collectFn func(context.Context, string) error
	fill := func(fn collectFn) {
		if err := fn(ctx, userID); err != nil {
			d.log.Warn("desktop: snapshot section failed", "user", userID, "err", err)
		}
	}

	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectTasks(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.Tasks = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectProjects(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.Projects = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectWorkspaces(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.Workspaces = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectGoals(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.Goals = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectCalendarEvents(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.CalendarEvents = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectTimeBlocks(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.TimeBlocks = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectInbox(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.Inbox = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectAgentTasks(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.AgentTasks = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectAgents(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.Agents = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectArtifacts(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.Artifacts = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectHitlRequests(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.HitlRequests = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectMandates(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.Mandates = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectExecutionNodes(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.ExecutionNodes = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectExecutionSessions(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.ExecutionSessions = items
		return nil
	})
	fill(func(ctx context.Context, uid string) error {
		items, err := d.collectNotifications(ctx, uid)
		if err != nil {
			return err
		}
		snapshot.Notifications = items
		return nil
	})

	return snapshot, nil
}

// collectPerson — профиль текущего пользователя.
func (d *desktopAPI) collectPerson(ctx context.Context, userID string) (*desktopPerson, error) {
	user, err := d.store.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	return &desktopPerson{
		ID:           user.ID,
		DisplayName:  user.Name,
		Email:        user.Email,
		Availability: "unknown",
	}, nil
}
