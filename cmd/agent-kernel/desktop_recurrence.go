package main

// Повторяющиеся обязательства Desktop-протокола (ТЗ temporality-desktop.md §3.5):
//
//	PUT    /v1/desktop/tasks/{id}/recurrence  — установить/обновить правило серии
//	GET    /v1/desktop/tasks/{id}/recurrence  — правило (task view с recurrence)
//	DELETE /v1/desktop/tasks/{id}/recurrence  — остановить серию (идемпотентно)
//	GET    /v1/desktop/recurrence/instances   — экземпляры серии (?task_id=)
//
// Модель выпуска: задача-шаблон — обычная WorkTask (workspace/workos.go не
// менялся), будущие выпуски — дочерние задачи (parent_task_id = шаблон) со
// сдвинутым deadline, поэтому история предыдущих выполнений неизменяема.
// Генерация идёт sweep'ом (StartWorkRecurrenceSweep, тик ~1 час): для правил
// с наступившим next_due_at создаётся копия-экземпляр (status inbox), срок
// сдвигается, generated_count++; событие task.created с payload
// {recurrence:true, series_task_id} попадает и в историю экземпляра, и в
// watermark-поток work_task_event (desktop_emit.go). Лимиты — до until /
// occurrences; дубликат на ту же дату не создаётся; DELETE правила останавливает
// серию, уже созданные экземпляры не трогаются.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// desktopRecurrenceStore — поверхность правил повторения
// (workspace/workrecurrence.go); опциональна, как и прочие расширения
// desktopStore (см. desktopTaskDeleter и др.).
type desktopRecurrenceStore interface {
	UpsertRecurrence(ctx context.Context, r *workspace.WorkRecurrence) error
	GetRecurrence(ctx context.Context, taskID string) (*workspace.WorkRecurrence, error)
	DeleteRecurrence(ctx context.Context, taskID string) (bool, error)
	ListDueRecurrences(ctx context.Context, now time.Time) ([]workspace.WorkRecurrence, error)
	IncrementGenerated(ctx context.Context, taskID string, nextDueAt time.Time) error
	ListRecurrenceInstances(ctx context.Context, seriesTaskID string) ([]workspace.WorkTask, error)
}

var _ desktopRecurrenceStore = (*workspace.Store)(nil)

// workRecurrenceStore — поверхность генерации экземпляров sweep'ом: правила
// плюс минимальная задачная поверхность workOSStore.
type workRecurrenceStore interface {
	desktopRecurrenceStore
	GetWorkTask(ctx context.Context, id string) (*workspace.WorkTask, error)
	CreateWorkTask(ctx context.Context, t *workspace.WorkTask) error
	RecordWorkTaskEvent(ctx context.Context, e *workspace.WorkTaskEvent) error
}

var _ workRecurrenceStore = (*workspace.Store)(nil)

// recurrenceCatchUpLimit — сколько пропущенных выпусков догоняет один проход
// sweep'а на серию (длинный простой не должен заливать доску).
const recurrenceCatchUpLimit = 30

func (d *desktopAPI) recurrenceStore() (desktopRecurrenceStore, bool) {
	store, ok := d.store.(desktopRecurrenceStore)
	return store, ok
}

func (d *desktopAPI) registerDesktopRecurrenceRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// Установить/обновить правило серии. Self-scope: своя задача (visibleTask).
	mux.HandleFunc("PUT /v1/desktop/tasks/{id}/recurrence", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.recurrenceStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("recurrence storage is not available"))
			return
		}
		var cmd desktopRecurrence
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		task, ok := d.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		rule, err := desktopRecurrenceInput(&cmd)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err)
			return
		}
		now := time.Now().UTC()
		// Первый выпуск — шаг от текущего срока шаблона (он же текущий
		// экземпляр серии); без срока — от сейчас.
		base := now
		if task.Deadline != nil && task.Deadline.After(now) {
			base = *task.Deadline
		}
		next, ok := workspace.NextRecurrenceDue(&rule, base)
		if !ok {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("frequency must be daily, weekly or monthly"))
			return
		}
		rule.TaskID = task.ID
		rule.NextDueAt = next
		rule.CreatedAt = now
		// Обновление того же расписания не сбрасывает позицию серии.
		if existing, err := store.GetRecurrence(req.Context(), task.ID); err == nil {
			rule.CreatedAt = existing.CreatedAt
			rule.GeneratedCount = existing.GeneratedCount
			if sameRecurrenceSchedule(existing, &rule) {
				rule.NextDueAt = existing.NextDueAt
			}
		}
		if err := store.UpsertRecurrence(req.Context(), &rule); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		saved, err := store.GetRecurrence(req.Context(), task.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		d.recordTaskEvent(req.Context(), userID, task.ID, "task.recurrence_set", map[string]any{
			"frequency": saved.Frequency, "interval": saved.Interval,
			"by_weekday": saved.ByWeekday, "until": saved.Until,
			"occurrences": saved.Occurrences, "next_due_at": saved.NextDueAt,
		})
		_ = d.store.RecordAccessAudit(req.Context(), userID, "work_task.recurrence_set", "work_task", task.ID,
			map[string]any{"frequency": saved.Frequency, "interval": saved.Interval})
		d.emitDesktopEvent(req.Context(), userID, "task.recurrence_set", task.ID,
			map[string]any{"task_id": task.ID, "recurrence": desktopRecurrenceFrom(saved)})
		writeJSON(w, http.StatusOK, map[string]any{"recurrence": desktopRecurrenceFrom(saved)})
	})

	// Правило серии: отдельный GET, потому что desktopTaskView/collectTasks
	// (desktop_tasks.go) не ходят в стор за recurrence.
	mux.HandleFunc("GET /v1/desktop/tasks/{id}/recurrence", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.recurrenceStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("recurrence storage is not available"))
			return
		}
		task, ok := d.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		rule, err := store.GetRecurrence(req.Context(), task.ID)
		if err != nil {
			writeError(w, workOSErrStatus(err), err)
			return
		}
		view := desktopTaskView(task)
		view.Recurrence = desktopRecurrenceFrom(rule)
		writeJSON(w, http.StatusOK, map[string]any{"recurrence": desktopRecurrenceFrom(rule), "task": view})
	})

	// Снятие правила останавливает серию; существующие экземпляры не трогаются.
	mux.HandleFunc("DELETE /v1/desktop/tasks/{id}/recurrence", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.recurrenceStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("recurrence storage is not available"))
			return
		}
		task, ok := d.visibleTask(req.Context(), req.PathValue("id"), userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		deleted, err := store.DeleteRecurrence(req.Context(), task.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if deleted {
			d.recordTaskEvent(req.Context(), userID, task.ID, "task.recurrence_removed", map[string]any{})
			_ = d.store.RecordAccessAudit(req.Context(), userID, "work_task.recurrence_removed", "work_task", task.ID, nil)
			d.emitDesktopEvent(req.Context(), userID, "task.recurrence_removed", task.ID,
				map[string]any{"task_id": task.ID})
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
	})

	// Экземпляры серии: дочерние задачи шаблона (parent_task_id).
	mux.HandleFunc("GET /v1/desktop/recurrence/instances", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.recurrenceStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("recurrence storage is not available"))
			return
		}
		taskID := strings.TrimSpace(req.URL.Query().Get("task_id"))
		if taskID == "" {
			writeError(w, http.StatusUnprocessableEntity, workOSInvalid("task_id is required"))
			return
		}
		task, ok := d.visibleTask(req.Context(), taskID, userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		instances, err := store.ListRecurrenceInstances(req.Context(), task.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		out := make([]desktopTask, 0, len(instances))
		for i := range instances {
			out = append(out, desktopTaskView(&instances[i]))
		}
		writeJSON(w, http.StatusOK, map[string]any{"task_id": task.ID, "instances": out})
	})
}

// ---- генерация экземпляров ----

// SweepRecurrences генерирует выпуски серий, у которых наступил next_due_at.
func SweepRecurrences(ctx context.Context, log *slog.Logger, ws workRecurrenceStore) {
	sweepRecurrencePass(ctx, log, ws, time.Now().UTC())
}

// StartWorkRecurrenceSweep запускает генерацию повторяющихся обязательств на
// тике ~1 час (ТЗ §3.5).
func StartWorkRecurrenceSweep(ctx context.Context, log *slog.Logger, ws workRecurrenceStore) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			runPassGuarded(log, "work-recurrence", ctx, func(pctx context.Context) {
				SweepRecurrences(pctx, log, ws)
			})
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func sweepRecurrencePass(ctx context.Context, log *slog.Logger, ws workRecurrenceStore, now time.Time) {
	rules, err := ws.ListDueRecurrences(ctx, now)
	if err != nil {
		if log != nil {
			log.Warn("work recurrence sweep: list due", "error", err)
		}
		return
	}
	for i := range rules {
		sweepRecurrence(ctx, log, ws, &rules[i], now)
	}
}

// sweepRecurrence догоняет выпуски одной серии: копия-шаблон со сдвинутым
// deadline (parent_task_id = шаблон), сдвиг next_due_at, generated_count++.
// Дубликат на ту же дату не создаётся (перезапуск после сбоя между созданием
// экземпляра и сдвигом срока); лимиты until/occurrences останавливают выдачу,
// но не трогают уже созданные экземпляры.
func sweepRecurrence(ctx context.Context, log *slog.Logger, ws workRecurrenceStore, r *workspace.WorkRecurrence, now time.Time) {
	template, err := ws.GetWorkTask(ctx, r.TaskID)
	if err != nil {
		if log != nil {
			log.Warn("work recurrence sweep: template", "task", r.TaskID, "error", err)
		}
		return
	}
	for n := 0; n < recurrenceCatchUpLimit && !r.NextDueAt.After(now); n++ {
		if r.Until != nil && r.NextDueAt.After(*r.Until) {
			return
		}
		if r.Occurrences != nil && r.GeneratedCount >= *r.Occurrences {
			return
		}
		due := r.NextDueAt
		next, ok := workspace.NextRecurrenceDue(r, due)
		if !ok {
			return
		}
		instances, err := ws.ListRecurrenceInstances(ctx, r.TaskID)
		if err != nil {
			if log != nil {
				log.Warn("work recurrence sweep: instances", "task", r.TaskID, "error", err)
			}
			return
		}
		if !recurrenceInstanceExists(instances, due) {
			instance := recurrenceInstance(template, due)
			if err := ws.CreateWorkTask(ctx, instance); err != nil {
				if log != nil {
					log.Warn("work recurrence sweep: create instance", "task", r.TaskID, "error", err)
				}
				return
			}
			recurrenceRecordEvent(ctx, ws, log, instance.ID, "task.created", map[string]any{
				"recurrence": true, "series_task_id": r.TaskID,
			})
		}
		if err := ws.IncrementGenerated(ctx, r.TaskID, next); err != nil {
			if log != nil {
				log.Warn("work recurrence sweep: advance series", "task", r.TaskID, "error", err)
			}
			return
		}
		r.GeneratedCount++
		r.NextDueAt = next
	}
}

// recurrenceInstance — копия шаблона на выпуск due: статус inbox, deadline
// сдвинут на срок выпуска, родитель — шаблон серии.
func recurrenceInstance(template *workspace.WorkTask, due time.Time) *workspace.WorkTask {
	deadline := due
	tags := make([]string, len(template.Tags))
	copy(tags, template.Tags)
	return &workspace.WorkTask{
		ID:               "task-" + shortID(),
		Title:            template.Title,
		Description:      template.Description,
		Status:           workspace.WorkStatusInbox,
		Priority:         template.Priority,
		OwnerID:          template.OwnerID,
		CreatedBy:        template.CreatedBy,
		Deadline:         &deadline,
		DeadlineType:     "target",
		EstimatedMinutes: template.EstimatedMinutes,
		ProjectID:        template.ProjectID,
		ParentTaskID:     template.ID,
		Tags:             tags,
		ContextRefs:      []workspace.WorkContextRef{},
		SourceRefs:       []workspace.WorkContextRef{},
	}
}

// recurrenceInstanceExists — дубликат на ту же дату уже существует.
func recurrenceInstanceExists(instances []workspace.WorkTask, due time.Time) bool {
	for i := range instances {
		if instances[i].Deadline != nil && recurrenceSameDay(*instances[i].Deadline, due) {
			return true
		}
	}
	return false
}

func recurrenceSameDay(a, b time.Time) bool {
	ay, am, ad := a.UTC().Date()
	by, bm, bd := b.UTC().Date()
	return ay == by && am == bm && ad == bd
}

// recurrenceRecordEvent пишет историю под актором system (sweep не имеет
// пользователя-инициатора).
func recurrenceRecordEvent(ctx context.Context, ws workRecurrenceStore, log *slog.Logger, taskID, kind string, payload map[string]any) {
	raw, _ := json.Marshal(payload)
	if err := ws.RecordWorkTaskEvent(ctx, &workspace.WorkTaskEvent{
		TaskID: taskID, Actor: "system", Kind: kind, Payload: raw,
	}); err != nil && log != nil {
		log.Warn("work recurrence event", "task", taskID, "kind", kind, "error", err)
	}
}

// ---- request shaping ----

// desktopRecurrenceInput валидирует и нормализует правило команды PUT.
func desktopRecurrenceInput(cmd *desktopRecurrence) (workspace.WorkRecurrence, error) {
	rule := workspace.WorkRecurrence{}
	frequency, ok := workspace.NormalizeRecurrenceFrequency(cmd.Frequency)
	if !ok {
		return rule, workOSInvalid("frequency must be daily, weekly or monthly")
	}
	rule.Frequency = frequency
	rule.Interval = 1
	if cmd.Interval != nil {
		if *cmd.Interval < 1 {
			return rule, workOSInvalid("interval must be >= 1")
		}
		rule.Interval = *cmd.Interval
	}
	days, ok := workspace.NormalizeRecurrenceWeekdays(cmd.ByWeekday)
	if !ok {
		return rule, workOSInvalid("by_weekday values must be mon, tue, wed, thu, fri, sat or sun")
	}
	if len(days) > 0 && frequency != workspace.WorkRecurrenceWeekly {
		return rule, workOSInvalid("by_weekday is only valid for weekly recurrence")
	}
	rule.ByWeekday = days
	rule.Until = cmd.Until
	if cmd.Occurrences != nil && *cmd.Occurrences < 1 {
		return rule, workOSInvalid("occurrences must be >= 1")
	}
	rule.Occurrences = cmd.Occurrences
	return rule, nil
}

// sameRecurrenceSchedule — расписание не менялось (позиция серии сохраняется).
func sameRecurrenceSchedule(a, b *workspace.WorkRecurrence) bool {
	if a.Frequency != b.Frequency || a.Interval != b.Interval || len(a.ByWeekday) != len(b.ByWeekday) {
		return false
	}
	for i := range a.ByWeekday {
		if a.ByWeekday[i] != b.ByWeekday[i] {
			return false
		}
	}
	return true
}

// desktopRecurrenceFrom — проекция правила на провод (desktopRecurrence).
func desktopRecurrenceFrom(r *workspace.WorkRecurrence) *desktopRecurrence {
	interval := r.Interval
	next := r.NextDueAt
	return &desktopRecurrence{
		Frequency:   r.Frequency,
		Interval:    &interval,
		ByWeekday:   r.ByWeekday,
		Until:       r.Until,
		Occurrences: r.Occurrences,
		NextDueAt:   &next,
	}
}
