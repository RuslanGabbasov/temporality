package main

// Календарь и time blocking Desktop-протокола (§4): события календаря, блоки,
// конфликты и предложения планирования.
//
// Поверхность:
//
//	POST   /v1/desktop/time-blocks                   — создать блок (задачи или свободный)
//	PATCH  /v1/desktop/time-blocks/{id}              — перенести/изменить блок
//	DELETE /v1/desktop/time-blocks/{id}              — удалить блок
//	GET    /v1/desktop/calendar/conflicts            — конфликты дня
//	GET    /v1/desktop/calendar/planning-suggestions — предложения replan
//
// Блоки — строки work_task_block: блоки задач (task_id) и свободные блоки
// без задачи (§4.4 «выделение времени для сосредоточенной работы»,
// kind focus|buffer) — владение через user_id. Конфликты и предложения
// собираются детерминированной математикой «Мой день» (workos.go:
// buildWorkdayView / buildWorkdayReplan) — той же арифметикой, что живёт
// /v1/dashboard/workday.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// desktopCalendarWindowDays — окно календарного снимка: ±90 дней от сейчас.
const desktopCalendarWindowDays = 90

func (d *desktopAPI) registerDesktopCalendarRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("POST /v1/desktop/time-blocks", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var cmd desktopCreateTimeBlockCommand
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		start, end, err := desktopBlockWindow(cmd.Start, cmd.End)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err)
			return
		}
		block := &workspace.WorkTaskBlock{
			ID: "blk-" + shortID(), Start: start, End: end,
			Note: workTruncate(cmd.Title, workCapValue), CreatedBy: userID, UserID: userID,
		}
		var task *workspace.WorkTask
		if taskID := strings.TrimSpace(cmd.TaskID); taskID == "" {
			// Свободный блок (§4.4 «выделение времени для сосредоточенной
			// работы»): без задачи, self-scope по user_id, kind focus|buffer.
			if strings.TrimSpace(cmd.Title) == "" {
				writeError(w, http.StatusUnprocessableEntity,
					workOSInvalid("title обязателен для блока без задачи"))
				return
			}
			block.Kind = desktopTimeBlockKind(cmd.Focus, true)
		} else {
			var ok bool
			task, ok = d.calOwnedTask(req.Context(), taskID, userID)
			if !ok {
				writeError(w, http.StatusUnprocessableEntity,
					workOSInvalid("задача не найдена или недоступна"))
				return
			}
			block.TaskID = task.ID
			block.Kind = desktopTimeBlockKind(cmd.Focus, false)
		}
		if err := d.store.CreateWorkTaskBlock(req.Context(), block); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		d.calSyncMirror(req.Context(), userID, task)
		out := desktopTimeBlockFromRow(block, desktopTaskTitle(task))
		d.emitDesktopEvent(req.Context(), userID, "calendar.time_block_created", block.ID, map[string]any{
			"time_block_id": block.ID, "task_id": block.TaskID, "time_block": out,
		})
		writeJSON(w, http.StatusCreated, map[string]any{"time_block": out})
	})

	mux.HandleFunc("PATCH /v1/desktop/time-blocks/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		block, ok := d.calFindBlock(req.Context(), req.PathValue("id"))
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		task, ok := d.calBlockAccess(req.Context(), block, userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		var cmd desktopUpdateTimeBlockCommand
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		start, end := block.Start, block.End
		if cmd.Start != nil {
			start = *cmd.Start
		}
		if cmd.End != nil {
			end = *cmd.End
		}
		start, end, err := desktopBlockWindow(start, end)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err)
			return
		}
		block.Start, block.End = start, end
		if cmd.Title != nil {
			if block.TaskID == "" && strings.TrimSpace(*cmd.Title) == "" {
				writeError(w, http.StatusUnprocessableEntity,
					workOSInvalid("title обязателен для блока без задачи"))
				return
			}
			block.Note = workTruncate(*cmd.Title, workCapValue)
		}
		if cmd.Focus != nil {
			block.Kind = desktopTimeBlockKind(*cmd.Focus, block.TaskID == "")
		}
		if err := d.store.UpdateWorkTaskBlock(req.Context(), block); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		d.calSyncMirror(req.Context(), userID, task)
		out := desktopTimeBlockFromRow(block, desktopTaskTitle(task))
		d.emitDesktopEvent(req.Context(), userID, "calendar.time_block_updated", block.ID, map[string]any{
			"time_block_id": block.ID, "task_id": block.TaskID, "time_block": out,
		})
		writeJSON(w, http.StatusOK, map[string]any{"time_block": out})
	})

	mux.HandleFunc("DELETE /v1/desktop/time-blocks/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		block, ok := d.calFindBlock(req.Context(), req.PathValue("id"))
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		task, ok := d.calBlockAccess(req.Context(), block, userID)
		if !ok {
			writeError(w, http.StatusNotFound, workspace.ErrNotFound)
			return
		}
		if err := d.store.DeleteWorkTaskBlock(req.Context(), block.ID); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		// Последний удалённый блок снимает зеркальное расписание задачи (§7.2).
		d.calSyncMirror(req.Context(), userID, task)
		d.emitDesktopEvent(req.Context(), userID, "calendar.time_block_deleted", block.ID, map[string]any{
			"time_block_id": block.ID, "task_id": block.TaskID,
		})
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "time_block_id": block.ID})
	})

	mux.HandleFunc("GET /v1/desktop/calendar/conflicts", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		loc, err := workdayTZParam(req.URL.Query().Get("tz"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		date, err := calDateParam(req, loc)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		conflicts, err := d.calDayConflicts(req.Context(), userID, date, loc)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, conflicts)
	})

	mux.HandleFunc("GET /v1/desktop/calendar/planning-suggestions", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		loc, err := workdayTZParam(req.URL.Query().Get("tz"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		date, err := calDateParam(req, loc)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		suggestions, err := d.calDaySuggestions(req.Context(), userID, date, loc)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, suggestions)
	})
}

// ---------------------------------------------------------------------------
// Сбор данных снимка
// ---------------------------------------------------------------------------

// collectCalendarEvents — события календаря снимка (окно ±90 дней): кэш
// вхождений подключённых календарей пользователя. Прозрачные (busy=false)
// события тоже входят — клиент сам решает, чем их рисовать.
func (d *desktopAPI) collectCalendarEvents(ctx context.Context, userID string) ([]desktopCalendarEvent, error) {
	now := time.Now().UTC()
	events, err := d.store.ListWorkspaceCalendarEvents(ctx, userID,
		now.AddDate(0, 0, -desktopCalendarWindowDays), now.AddDate(0, 0, desktopCalendarWindowDays))
	if err != nil {
		return nil, err
	}
	out := make([]desktopCalendarEvent, 0, len(events))
	for _, e := range events {
		out = append(out, desktopCalendarEvent{
			ID: e.ID, Title: e.Title, Start: e.Start, End: e.End,
			AllDay: e.AllDay, CalendarID: e.CalendarID,
			Location: e.Location, Recurring: e.Recurring,
		})
	}
	return out, nil
}

// collectTimeBlocks — блоки снимка (окно ±90 дней). Заголовок — note блока,
// иначе название задачи. Self-scope: free-блоки (без задачи) — по user_id,
// блоки задач — через задачу (как в «Мой день»: owner или creator).
func (d *desktopAPI) collectTimeBlocks(ctx context.Context, userID string) ([]desktopTimeBlock, error) {
	now := time.Now().UTC()
	blocks, err := d.store.ListWorkTaskBlocksBetween(ctx,
		now.AddDate(0, 0, -desktopCalendarWindowDays), now.AddDate(0, 0, desktopCalendarWindowDays))
	if err != nil {
		return nil, err
	}
	out := make([]desktopTimeBlock, 0, len(blocks))
	titles := map[string]string{}
	skipped := map[string]bool{}
	for i := range blocks {
		b := &blocks[i]
		if b.TaskID == "" {
			if b.UserID == userID {
				out = append(out, desktopTimeBlockFromRow(b, ""))
			}
			continue
		}
		if skipped[b.TaskID] {
			continue
		}
		title, ok := titles[b.TaskID]
		if !ok {
			task, err := d.store.GetWorkTask(ctx, b.TaskID)
			if err != nil || (task.OwnerID != userID && task.CreatedBy != userID) {
				skipped[b.TaskID] = true // чужая задача или осиротевший блок
				continue
			}
			title = task.Title
			titles[b.TaskID] = title
		}
		out = append(out, desktopTimeBlockFromRow(b, title))
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Маппинг и валидация
// ---------------------------------------------------------------------------

// desktopUpdateTimeBlockCommand — PATCH блока: всё опционально (nil = не трогать).
type desktopUpdateTimeBlockCommand struct {
	Title *string    `json:"title,omitempty"`
	Start *time.Time `json:"start,omitempty"`
	End   *time.Time `json:"end,omitempty"`
	Focus *bool      `json:"focus,omitempty"`
}

// desktopTimeBlockFromRow — строка work_task_block → сущность протокола.
// Заголовок: note блока, иначе название задачи.
func desktopTimeBlockFromRow(b *workspace.WorkTaskBlock, taskTitle string) desktopTimeBlock {
	title := b.Note
	if title == "" {
		title = taskTitle
	}
	return desktopTimeBlock{
		ID: b.ID, Title: title, Start: b.Start, End: b.End,
		TaskID: b.TaskID, Focus: b.Kind == "focus", Kind: b.Kind, Note: b.Note,
	}
}

// desktopTimeBlockKind — команда протокола различает фокус и обычный блок;
// свободный блок без задачи несёт kind focus|buffer.
func desktopTimeBlockKind(focus, free bool) string {
	switch {
	case focus:
		return "focus"
	case free:
		return "buffer"
	default:
		return "task"
	}
}

// desktopBlockWindow валидирует окно блока по норме workBlockWindow: границы
// обязательны, end после start, не длиннее суток.
func desktopBlockWindow(start, end time.Time) (time.Time, time.Time, error) {
	if start.IsZero() || end.IsZero() {
		return time.Time{}, time.Time{}, workOSInvalid("start и end обязательны (RFC3339)")
	}
	return workBlockWindow(start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano))
}

// calFindBlock — блок по id: хранилище перечисляет блоки по задаче или окну,
// ищем в неограниченном окне (та же норма, что у workos.findBlock).
func (d *desktopAPI) calFindBlock(ctx context.Context, id string) (*workspace.WorkTaskBlock, bool) {
	rows, err := d.store.ListWorkTaskBlocksBetween(ctx,
		time.Time{}, time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC))
	if err != nil {
		return nil, false
	}
	for i := range rows {
		if rows[i].ID == id {
			return &rows[i], true
		}
	}
	return nil, false
}

// calOwnedTask — задача в self-scope пользователя (как «Мой день»: owner
// или creator).
func (d *desktopAPI) calOwnedTask(ctx context.Context, taskID, userID string) (*workspace.WorkTask, bool) {
	task, err := d.store.GetWorkTask(ctx, taskID)
	if err != nil {
		return nil, false
	}
	if task.OwnerID == userID || task.CreatedBy == userID {
		return task, true
	}
	return nil, false
}

// calBlockAccess — владение блоком: free-блок (без задачи) принадлежит
// создателю (user_id), блок задачи — через задачу (owner или creator).
// Возвращает задачу блока (nil для free-блока).
func (d *desktopAPI) calBlockAccess(ctx context.Context, b *workspace.WorkTaskBlock, userID string) (*workspace.WorkTask, bool) {
	if b.TaskID == "" {
		return nil, b.UserID == userID
	}
	return d.calOwnedTask(ctx, b.TaskID, userID)
}

// desktopTaskTitle — название задачи блока; free-блок несёт только note.
func desktopTaskTitle(task *workspace.WorkTask) string {
	if task == nil {
		return ""
	}
	return task.Title
}

// calSyncMirror — зеркало ScheduledStart/ScheduledEnd задачи после мутации
// блока (§7.2): та же норма, что у /v1/dashboard/blocks/*, — её держит
// workos.syncTaskScheduleMirror, вызываем её поверх того же хранилища.
// Free-блоки (без задачи) зеркала не имеют.
func (d *desktopAPI) calSyncMirror(ctx context.Context, userID string, task *workspace.WorkTask) {
	if task == nil {
		return
	}
	ws, ok := d.store.(workOSStore)
	if !ok {
		return
	}
	(&workOSRoutes{store: ws, log: d.log}).syncTaskScheduleMirror(ctx, userID, task)
}

// ---------------------------------------------------------------------------
// Конфликты и планирование (математика «Мой день», workos.go)
// ---------------------------------------------------------------------------

// desktopDayInputs — данные одного дня для workday-математики.
type desktopDayInputs struct {
	tasks     []workspace.WorkTask
	blocks    []workspace.WorkTaskBlock
	calEvents []workspace.WorkspaceCalendarEvent
	deps      func(string) []workspace.WorkTaskDependency
}

// calDayInputs собирает задачи, блоки и календарные вхождения дня.
func (d *desktopAPI) calDayInputs(ctx context.Context, userID, date string, loc *time.Location) (desktopDayInputs, error) {
	tasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, Limit: 1000})
	if err != nil {
		return desktopDayInputs{}, err
	}
	dayStart, dayEnd, err := workdayBounds(date, loc)
	if err != nil {
		return desktopDayInputs{}, err
	}
	blocks, err := d.store.ListWorkTaskBlocksBetween(ctx, dayStart, dayEnd)
	if err != nil {
		return desktopDayInputs{}, err
	}
	calEvents, err := d.store.ListWorkspaceCalendarEvents(ctx, userID, dayStart, dayEnd)
	if err != nil {
		return desktopDayInputs{}, err
	}
	return desktopDayInputs{
		tasks: tasks, blocks: blocks, calEvents: calEvents,
		deps: d.calDepLookup(ctx),
	}, nil
}

// calDepLookup — memoized зависимости задач для workday-математики; без
// workOSStore-поверхности (узкий фейк) математика идёт без зависимостей.
func (d *desktopAPI) calDepLookup(ctx context.Context) func(string) []workspace.WorkTaskDependency {
	ws, ok := d.store.(workOSStore)
	if !ok {
		return nil
	}
	cache := map[string][]workspace.WorkTaskDependency{}
	return func(taskID string) []workspace.WorkTaskDependency {
		if rows, ok := cache[taskID]; ok {
			return rows
		}
		rows, err := ws.ListWorkTaskDependencies(ctx, taskID)
		if err != nil {
			rows = nil
		}
		cache[taskID] = rows
		return rows
	}
}

// calDayConflicts — конфликты дня в сущности протокола. Математика workday
// (kind overlap|meeting|deadline|capacity) маппится в ConflictKind протокола;
// «meeting» (блок перекрывает встречу) — тоже пересечение событий. Kind
// attendee_busy не вычисляется: free/busy участников в workday-математике нет.
// calDateParam — workdayDateParam с допуском полных ISO-дат: клиент может
// прислать date=2026-12-07T18:30:00Z, а математика дня требует YYYY-MM-DD.
func calDateParam(req *http.Request, loc *time.Location) (string, error) {
	q := req.URL.Query()
	if date := q.Get("date"); len(date) > 10 {
		clone := req.Clone(req.Context())
		values := clone.URL.Query()
		values.Set("date", date[:10])
		clone.URL.RawQuery = values.Encode()
		return workdayDateParam(clone, loc)
	}
	return workdayDateParam(req, loc)
}

func (d *desktopAPI) calDayConflicts(ctx context.Context, userID, date string, loc *time.Location) ([]desktopCalendarConflict, error) {
	inputs, err := d.calDayInputs(ctx, userID, date, loc)
	if err != nil {
		return nil, err
	}
	view, err := buildWorkdayView(userID, inputs.tasks, inputs.blocks, inputs.calEvents,
		inputs.deps, date, time.Now().UTC(), loc)
	if err != nil {
		return nil, err
	}
	dayStart, dayEnd, err := workdayBounds(date, loc)
	if err != nil {
		return nil, err
	}
	deadlines := map[string]time.Time{}
	for _, t := range inputs.tasks {
		if t.Deadline != nil {
			deadlines[t.ID] = *t.Deadline
		}
	}
	out := []desktopCalendarConflict{}
	for _, c := range view.Conflicts {
		kind, ok := desktopConflictKind(c.Kind)
		if !ok {
			continue
		}
		start, end := desktopConflictSpan(view.Blocks, c, deadlines, dayStart, dayEnd)
		out = append(out, desktopCalendarConflict{
			Kind:           kind,
			Subject:        desktopConflictSubject(kind, c, view.Blocks),
			Start:          start,
			End:            end,
			OverlappingIDs: append([]string{}, c.TaskIDs...),
			Message:        c.Message,
		})
	}
	return out, nil
}

// desktopConflictKind — workday kind → ConflictKind протокола.
func desktopConflictKind(kind string) (string, bool) {
	switch kind {
	case "overlap", "meeting":
		return "event_overlap", true
	case "deadline":
		return "deadline_risk", true
	case "capacity":
		return "overload", true
	}
	return "", false
}

// desktopConflictSubject — короткое имя конфликта (как у локального детектора
// клиента): заголовок первой затронутой задачи, для перегрузки — имя дня.
func desktopConflictSubject(kind string, c workdayConflict, blocks []workdayBlock) string {
	if kind == "overload" {
		return "Перегрузка дня"
	}
	for _, id := range c.TaskIDs {
		for _, b := range blocks {
			if b.TaskID == id && b.Title != "" {
				return b.Title
			}
		}
	}
	if kind == "deadline_risk" {
		return "Срок задачи"
	}
	return "Пересечение блоков"
}

// desktopConflictSpan — интервал конфликта: для пересечений — фактическая
// общая часть блоков, для срока — [день, срок], для перегрузки — день.
func desktopConflictSpan(blocks []workdayBlock, c workdayConflict,
	deadlines map[string]time.Time, dayStart, dayEnd time.Time) (time.Time, time.Time) {
	switch c.Kind {
	case "overlap", "meeting":
		for i := 0; i < len(blocks); i++ {
			for j := i + 1; j < len(blocks); j++ {
				a, b := blocks[i], blocks[j]
				if !desktopSpanPairMatch(c, a, b) {
					continue
				}
				if a.Start.Before(b.End) && b.Start.Before(a.End) {
					start, end := a.Start, a.End
					if b.Start.After(start) {
						start = b.Start
					}
					if b.End.Before(end) {
						end = b.End
					}
					return start, end
				}
			}
		}
	case "deadline":
		if len(c.TaskIDs) > 0 {
			if due, ok := deadlines[c.TaskIDs[0]]; ok && due.After(dayStart) {
				if due.Before(dayEnd) {
					return dayStart, due
				}
				return dayStart, dayEnd
			}
		}
	}
	return dayStart, dayEnd
}

// desktopSpanPairMatch — блоки образуют пару конфликта: overlap — две задачи
// из task_ids, meeting — задача из task_ids и встреча (cal-…).
func desktopSpanPairMatch(c workdayConflict, a, b workdayBlock) bool {
	switch c.Kind {
	case "overlap":
		if len(c.TaskIDs) < 2 {
			return false
		}
		return (a.TaskID == c.TaskIDs[0] && b.TaskID == c.TaskIDs[1]) ||
			(a.TaskID == c.TaskIDs[1] && b.TaskID == c.TaskIDs[0])
	case "meeting":
		if len(c.TaskIDs) < 1 {
			return false
		}
		return (a.TaskID == c.TaskIDs[0] && calendarMeetingBlock(&b)) ||
			(b.TaskID == c.TaskIDs[0] && calendarMeetingBlock(&a))
	}
	return false
}

// calDaySuggestions — предложения планирования дня: серверный replan
// (buildWorkdayReplan) переводится в PlanningSuggestion протокола. Серверные
// предложения не затрагивают встречи и чужие обязательства (§4.5) —
// requires_authority всегда false; применяет их клиент отдельными PATCH
// задач/блоков.
func (d *desktopAPI) calDaySuggestions(ctx context.Context, userID, date string, loc *time.Location) ([]desktopPlanningSuggestion, error) {
	inputs, err := d.calDayInputs(ctx, userID, date, loc)
	if err != nil {
		return nil, err
	}
	proposals, err := buildWorkdayReplan(userID, inputs.tasks, inputs.blocks, inputs.calEvents,
		inputs.deps, date, time.Now().UTC(), loc)
	if err != nil {
		return nil, err
	}
	out := []desktopPlanningSuggestion{}
	for _, p := range proposals {
		out = append(out, desktopPlanningSuggestionFromProposal(p, loc))
	}
	return out, nil
}

// desktopPlanningSuggestionFromProposal — WorkReplanProposal → сущность
// протокола: kind = действие replan, summary — человекочитаемое имя действия,
// rationale = причина, target_ids = затронутые задачи.
func desktopPlanningSuggestionFromProposal(p WorkReplanProposal, loc *time.Location) desktopPlanningSuggestion {
	s := desktopPlanningSuggestion{
		ID: p.ID, Kind: p.Action, Rationale: p.Reason,
		TargetIDs: []string{}, RequiresAuthority: false,
	}
	if p.TaskID != "" {
		s.TargetIDs = append(s.TargetIDs, p.TaskID)
	}
	switch p.Action {
	case "move":
		if p.ToDate != "" {
			s.Summary = fmt.Sprintf("Перенести «%s» на %s", p.Title, p.ToDate)
		} else {
			s.Summary = fmt.Sprintf("Перенести «%s»", p.Title)
		}
	case "defer":
		if p.ToDate != "" {
			s.Summary = fmt.Sprintf("Отложить «%s» на %s", p.Title, p.ToDate)
		} else {
			s.Summary = fmt.Sprintf("Отложить «%s»", p.Title)
		}
	case "schedule":
		s.Summary = fmt.Sprintf("Запланировать «%s»", p.Title)
		if start, err := time.Parse(time.RFC3339, p.ToStart); err == nil {
			if end, err := time.Parse(time.RFC3339, p.ToEnd); err == nil {
				s.Summary = fmt.Sprintf("Запланировать «%s» на %s–%s", p.Title,
					start.In(loc).Format("15:04"), end.In(loc).Format("15:04"))
			}
		}
	default:
		s.Summary = p.Title
	}
	return s
}
