package main

// Execution Control Room (docs/execution-control-plane.md §8): сводное
// состояние исполнений для Control Room UI. Один запрос отдаёт раны
// пользователя (§8.2) с текущей операцией, последней активностью,
// корреляцией сред и уровнем внимания (§8.6, §14.4).
//
// Точка подключения: d.registerDesktopControlRoomRoutes в
// registerDesktopRoutesWith (desktopapi.go).
//
// Уровень внимания считается из активных Alert (AttentionLevelFor,
// execution_alerts.go) плюс честный «unknown» при потере наблюдаемости:
// тишина от running-рана — не признак нормальной работы (§8.6 «нельзя
// автоматически считать отсутствие событий признаком нормальной работы»).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

const (
	// execRoomStaleAfter — окно «нет активности»: running-ран без свежих
	// событий дольше окна получает attention=unknown (observability_lost).
	execRoomStaleAfter = 10 * time.Minute
	// execRoomOpsWindow — размер desc-окна операционных событий рана для
	// поиска незавершённой операции (текущая операция, §8.2).
	execRoomOpsWindow = 60
	// execRoomListLimit — потолок одноразовых списков сводки (алерты,
	// вмешательства, tool-запросы, мандаты).
	execRoomListLimit = 500
)

// execRoomStore — поверхность хранилища Control Room: поверх ECP-контура
// (вмешательства, tool-запросы, мандаты) алерты (§14.4) и human-запросы
// («необходимость участия человека», §8.2). *workspace.Store удовлетворяет.
type execRoomStore interface {
	executionControlStore
	ListAlerts(ctx context.Context, f workspace.AlertFilter) ([]workspace.Alert, error)
	ListHumanRequests(ctx context.Context, project, status, resolvedUser string, onlyOpen bool) ([]workspace.HumanRequest, error)
}

var _ execRoomStore = (*workspace.Store)(nil)

// execRoomJournalReader — чтение журнала наблюдений рана (дескриптор
// desktopJournalEvents). *desktopAPI удовлетворяет; тесты — фейком.
type execRoomJournalReader interface {
	desktopJournalEvents(ctx context.Context, query url.Values) []observation.Event
}

var _ execRoomJournalReader = (*desktopAPI)(nil)

// execRoomCorrelation — связанные объекты рана (§3 «связи объектов»):
// заполняется из корреляции последних событий и активных мандатов.
type execRoomCorrelation struct {
	TargetID    string `json:"target_id,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	MandateID   string `json:"mandate_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
}

// execRoomOperation — текущая операция строки Control Room (§8.2):
// незавершённая операция из событий либо открытый tool-запрос.
type execRoomOperation struct {
	OperationID string `json:"operation_id"`
	Name        string `json:"name,omitempty"`
	ToolID      string `json:"tool_id,omitempty"`
	MandateID   string `json:"mandate_id,omitempty"`
	TargetID    string `json:"target_id,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
}

// execRoomEvent — последняя активность рана (§8.2 «последняя активность»).
type execRoomEvent struct {
	Type    string `json:"type"`
	At      string `json:"at"`
	Summary string `json:"summary,omitempty"`
}

// execRoomRun — строка Control Room (§8.2).
type execRoomRun struct {
	RunID             string              `json:"run_id"`
	TaskID            string              `json:"task_id,omitempty"`
	Title             string              `json:"title"`
	Project           string              `json:"project,omitempty"`
	AgentID           string              `json:"agent_id,omitempty"`
	Status            string              `json:"status"`
	ControlState      string              `json:"control_state"`
	StartedAt         string              `json:"started_at,omitempty"`
	CompletedAt       string              `json:"completed_at,omitempty"`
	LastActivityAt    string              `json:"last_activity_at,omitempty"`
	Error             string              `json:"error,omitempty"`
	CurrentOperation  *execRoomOperation  `json:"current_operation"`
	Correlation       execRoomCorrelation `json:"correlation"`
	LastEvent         *execRoomEvent      `json:"last_event"`
	Attention         string              `json:"attention"`
	AttentionReasons  []string            `json:"attention_reasons"`
	OpenAlerts        int                 `json:"open_alerts"`
	OpenInterventions int                 `json:"open_interventions"`
	NeedsHuman        bool                `json:"needs_human"`
}

// execRoomResponse — ответ GET /v1/desktop/control-room.
type execRoomResponse struct {
	Runs            []execRoomRun  `json:"runs"`
	AttentionCounts map[string]int `json:"attention_counts"`
	GeneratedAt     time.Time      `json:"generated_at"`
}

// registerDesktopControlRoomRoutes монтирует GET /v1/desktop/control-room.
// Fail-closed: без поверхности хранилища Control Room маршрут отвечает 503
// (состояние не выдумывается, §2.5).
func (d *desktopAPI) registerDesktopControlRoomRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("GET /v1/desktop/control-room", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		owners := d.desktopRunActors(req)
		if len(owners) == 0 {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.store.(execRoomStore)
		if !ok {
			writeError(w, http.StatusServiceUnavailable, errors.New("control room state is not available"))
			return
		}
		runs := d.collectAgentRuns(req.Context(), owners)
		writeJSON(w, http.StatusOK, execRoomCollect(req.Context(), store, d, runs, time.Now().UTC()))
	})
}

// execRoomCollect собирает сводное состояние: одноразовые списки (алерты,
// вмешательства, tool-запросы, мандаты, human-запросы) плюс события каждого
// рана. Ошибки отдельных источников деградируют честно (поле остаётся
// пустым), не ломая ответ.
func execRoomCollect(ctx context.Context, store execRoomStore, journal execRoomJournalReader, runs []desktopAgentRun, now time.Time) execRoomResponse {
	alerts := execRoomAlertsByRun(ctx, store)
	interventions := execRoomOpenInterventionsByRun(ctx, store)
	toolOps := execRoomToolOpsByRun(ctx, store)
	mandates := execRoomMandateCorrelationByRun(ctx, store)
	needsHuman := execRoomNeedsHumanByRun(ctx, store)

	response := execRoomResponse{
		Runs:            []execRoomRun{},
		AttentionCounts: map[string]int{AttentionLevelNormal: 0, AttentionLevelAttention: 0, AttentionLevelCritical: 0, AttentionLevelUnknown: 0},
		GeneratedAt:     now,
	}
	for _, run := range runs {
		active := run.Status == "running"
		last, current, corr, lastAt := execRoomRunEvents(ctx, journal, run.RunID, active)
		if current == nil {
			if op, ok := toolOps[run.RunID]; ok {
				current = &op
			}
		}
		if corr == (execRoomCorrelation{}) {
			corr = mandates[run.RunID]
		} else if corr.MandateID == "" {
			corr.MandateID = mandates[run.RunID].MandateID
		}
		if current != nil {
			if corr.MandateID == "" {
				corr.MandateID = current.MandateID
			}
			if corr.TargetID == "" {
				corr.TargetID = current.TargetID
			}
		}

		row := execRoomRun{
			RunID:             run.RunID,
			TaskID:            run.TaskID,
			Title:             run.Title,
			Project:           run.Project,
			AgentID:           run.AgentID,
			Status:            run.Status,
			StartedAt:         run.StartedAt,
			CompletedAt:       run.CompletedAt,
			Error:             run.Error,
			CurrentOperation:  current,
			Correlation:       corr,
			LastEvent:         last,
			AttentionReasons:  []string{},
			OpenInterventions: interventions[run.RunID],
			NeedsHuman:        needsHuman[run.RunID],
		}
		if state, err := store.InterventionRunControlState(ctx, run.RunID); err == nil {
			row.ControlState = state
		}
		if !lastAt.IsZero() {
			row.LastActivityAt = lastAt.Format(time.RFC3339Nano)
		}
		row.Attention, row.AttentionReasons, row.OpenAlerts = execRoomAttention(run, row.ControlState, alerts[run.RunID], lastAt, now)

		response.Runs = append(response.Runs, row)
		response.AttentionCounts[row.Attention]++
	}
	return response
}

// execRoomAttention — уровень внимания строки (§8.6, §14.4): активные алерты
// (AttentionLevelFor) плюс честный «unknown» при потере наблюдаемости.
// Приоритет: critical > unknown > attention > normal. «Тишина» running-рана
// без свежих событий и без вмешательства pause — это unknown, а не норма.
func execRoomAttention(run desktopAgentRun, controlState string, runAlerts []workspace.Alert, lastAt, now time.Time) (string, []string, int) {
	level := AttentionLevelFor(runAlerts)
	reasons := []string{}
	active := 0
	for _, alert := range runAlerts {
		switch alert.Status {
		case workspace.AlertStatusOpen, workspace.AlertStatusAcknowledged, "":
		default:
			continue
		}
		active++
		if alert.RuleID != "" {
			reasons = append(reasons, alert.RuleID)
		}
	}
	if run.Status == "running" && controlState != "paused" && level != AttentionLevelCritical {
		stale := lastAt.IsZero() || now.Sub(lastAt) > execRoomStaleAfter
		if stale {
			level = AttentionLevelUnknown
			reasons = append(reasons, "observability_lost")
		}
	}
	return level, reasons, active
}

// execRoomRunEvents — последняя активность рана (одна desc-строка журнала) и
// текущая операция (desc-окно операционных событий: started/requested без
// терминала в окне). wantOps=false — терминальные раны не платят за окно.
func execRoomRunEvents(ctx context.Context, journal execRoomJournalReader, runID string, wantOps bool) (last *execRoomEvent, current *execRoomOperation, corr execRoomCorrelation, lastAt time.Time) {
	for _, ev := range journal.desktopJournalEvents(ctx, desktopJournalParam(map[string]string{
		"run": runID, "order": "desc", "limit": "1",
	})) {
		lastAt = ev.OccurredAt
		last = &execRoomEvent{Type: ev.Type, At: ev.OccurredAt.Format(time.RFC3339Nano), Summary: execRoomEventSummary(ev)}
		corr = execRoomCorrelationFrom(ev)
		break // одна desc-строка — последняя активность; остальное не нужно.
	}
	if !wantOps {
		return
	}
	done := map[string]bool{}
	for _, ev := range journal.desktopJournalEvents(ctx, desktopJournalParam(map[string]string{
		"run":   runID,
		"order": "desc",
		"limit": strconv.Itoa(execRoomOpsWindow),
		"types": strings.Join([]string{
			"operation.requested", "operation.started", "operation.completed", "operation.failed",
			"operation.cancelled", "operation.timeout", "operation.denied",
			"tool.started", "tool.completed", "tool.failed", "tool.blocked",
		}, ","),
	})) {
		opID := execRoomEventOperationID(ev)
		if opID == "" {
			continue
		}
		if execRoomOperationTerminal(ev.Type) {
			done[opID] = true
			continue
		}
		if done[opID] || current != nil {
			continue
		}
		current = &execRoomOperation{
			OperationID: opID,
			Name:        execRoomDataString(ev, "operation", "name", "tool_id"),
			ToolID:      execRoomDataString(ev, "tool_id"),
			MandateID:   execRoomDataString(ev, "mandate_id"),
			TargetID:    execRoomDataString(ev, "target_id"),
			StartedAt:   ev.OccurredAt.Format(time.RFC3339Nano),
		}
		if corr == (execRoomCorrelation{}) {
			corr = execRoomCorrelationFrom(ev)
		}
	}
	return
}

// execRoomOperationTerminal — терминальные события операции (§14.2):
// blocked (отклонено/таймаут подтверждения) тоже закрывает операцию.
func execRoomOperationTerminal(eventType string) bool {
	switch eventType {
	case "operation.completed", "operation.failed", "operation.cancelled",
		"operation.timeout", "operation.denied",
		"tool.completed", "tool.failed", "tool.blocked":
		return true
	}
	return false
}

// execRoomEventOperationID — ключ склейки событий операции: operation_id,
// у tool-событий fallback — request_id (§4.6 корреляция).
func execRoomEventOperationID(ev observation.Event) string {
	if id := execRoomDataString(ev, "operation_id"); id != "" {
		return id
	}
	return execRoomDataString(ev, "request_id")
}

// execRoomEventSummary — короткий текст события для «последней активности».
func execRoomEventSummary(ev observation.Event) string {
	return execRoomDataString(ev, "operation", "name", "command", "path", "tool_id", "status", "reason", "error")
}

// execRoomDataString — первый непустой строковый payload события.
func execRoomDataString(ev observation.Event, keys ...string) string {
	for _, key := range keys {
		if value, ok := ev.Data[key].(string); ok {
			value = strings.Join(strings.Fields(value), " ")
			if value != "" {
				runes := []rune(value)
				if len(runes) > 160 {
					value = string(runes[:160]) + "…"
				}
				return value
			}
		}
	}
	return ""
}

// execRoomCorrelationFrom — корреляция события (target/workspace/mandate/
// session из payload, §4.2 correlation).
func execRoomCorrelationFrom(ev observation.Event) execRoomCorrelation {
	return execRoomCorrelation{
		TargetID:    execRoomDataString(ev, "target_id"),
		WorkspaceID: execRoomDataString(ev, "workspace_id"),
		MandateID:   execRoomDataString(ev, "mandate_id"),
		SessionID:   execRoomDataString(ev, "session_id"),
	}
}

// execRoomAlertsByRun — активные алерты по ранам (open + acknowledged);
// остальные статусы уровень внимания не поднимают (§14.4).
func execRoomAlertsByRun(ctx context.Context, store execRoomStore) map[string][]workspace.Alert {
	result := map[string][]workspace.Alert{}
	for _, status := range []string{workspace.AlertStatusOpen, workspace.AlertStatusAcknowledged} {
		items, err := store.ListAlerts(ctx, workspace.AlertFilter{Status: status, Limit: execRoomListLimit})
		if err != nil {
			continue
		}
		for _, alert := range items {
			if alert.RunID == "" {
				continue
			}
			result[alert.RunID] = append(result[alert.RunID], alert)
		}
	}
	return result
}

// execRoomInterventionOpen — незавершённые статусы Intervention (§6.5).
func execRoomInterventionOpen(status string) bool {
	switch status {
	case workspace.InterventionStatusApplied, workspace.InterventionStatusFailed,
		workspace.InterventionStatusExpired, workspace.InterventionStatusCancelled:
		return false
	}
	return true
}

// execRoomOpenInterventionsByRun — число открытых вмешательств по ранам.
func execRoomOpenInterventionsByRun(ctx context.Context, store execRoomStore) map[string]int {
	result := map[string]int{}
	items, err := store.ListInterventions(ctx, workspace.InterventionFilter{Limit: execRoomListLimit})
	if err != nil {
		return result
	}
	for _, item := range items {
		if item.RunID == "" || !execRoomInterventionOpen(item.Status) {
			continue
		}
		result[item.RunID]++
	}
	return result
}

// execRoomToolOpsByRun — открытые tool-запросы как текущие операции (запрос
// воркстейшена: имя операции детерминируется из tool_id и аргументов).
func execRoomToolOpsByRun(ctx context.Context, store execRoomStore) map[string]execRoomOperation {
	result := map[string]execRoomOperation{}
	items, err := store.ListToolRequests(ctx, workspace.DesktopToolRequestFilter{Open: true})
	if err != nil {
		return result
	}
	for _, item := range items {
		if item.RunID == "" {
			continue
		}
		arguments := map[string]any{}
		_ = json.Unmarshal(item.Arguments, &arguments)
		started := item.CreatedAt
		if item.StartedAt != nil {
			started = *item.StartedAt
		}
		op := execRoomOperation{
			OperationID: item.OperationID,
			Name:        executionOperationForTool(item.ToolID, arguments),
			ToolID:      item.ToolID,
			MandateID:   item.MandateID,
			TargetID:    workstationTargetID(item.NodeID),
			StartedAt:   started.Format(time.RFC3339Nano),
		}
		if op.OperationID == "" {
			op.OperationID = item.RequestID
		}
		result[item.RunID] = op
	}
	return result
}

// execRoomMandateCorrelationByRun — корреляция по активным мандатам рана
// (связи объектов §2.5/§3: мандат несёт target и workspace).
func execRoomMandateCorrelationByRun(ctx context.Context, store execRoomStore) map[string]execRoomCorrelation {
	result := map[string]execRoomCorrelation{}
	items, err := store.ListMandates(ctx, "", true)
	if err != nil {
		return result
	}
	for _, item := range items {
		if item.RunID == "" {
			continue
		}
		corr := result[item.RunID]
		if corr.TargetID == "" {
			corr.TargetID = item.TargetID
		}
		if corr.WorkspaceID == "" {
			corr.WorkspaceID = item.WorkspaceID
		}
		if corr.MandateID == "" {
			corr.MandateID = item.ID
		}
		result[item.RunID] = corr
	}
	return result
}

// execRoomNeedsHumanByRun — раны с открытыми запросами к человеку (§8.2
// «необходимость участия человека»).
func execRoomNeedsHumanByRun(ctx context.Context, store execRoomStore) map[string]bool {
	result := map[string]bool{}
	items, err := store.ListHumanRequests(ctx, "", "", "", true)
	if err != nil {
		return result
	}
	for _, item := range items {
		if item.RunID != "" {
			result[item.RunID] = true
		}
	}
	return result
}
