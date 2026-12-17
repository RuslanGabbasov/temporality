package main

// Execution Sessions API (docs/execution-control-plane.md §3.5, §14.3, §15.3,
// §22.5): HTTP-поверхность адаптерных сессий. SSH-сессии живут в
// executionSessionRegistry (execution_remote.go — файл не редактируется),
// поэтому методы списка/детали объявлены здесь, поверх того же реестра:
//
//	GET /v1/desktop/sessions?target_id=&mandate_id=&run_id=&limit=
//	GET /v1/desktop/sessions/{session_id}
//
// Состояние §14.3 деривативно (§2.5 — наблюдение не выдумывает данные):
// живая сессия определяется полями реестра (активность/heartbeat), закрытая —
// причиной разрыва из события session.* (§4.4). Второго хранилища истории нет:
// закрытые сессии читаются из журнала событий.
//
// Владение (§2.3/§16.2, как в requireTarget/executionActor): сессию видит
// владелец target или владелец мандат-рана (или роль admin); чужие сессии
// не отдаются.

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation/execstream"
)

// Состояния Session (§14.3).
const (
	executionSessionStateCreated       = "created"
	executionSessionStateConnecting    = "connecting"
	executionSessionStateConnected     = "connected"
	executionSessionStateDegraded      = "degraded"
	executionSessionStateDisconnecting = "disconnecting"
	executionSessionStateDisconnected  = "disconnected"
	executionSessionStateFailed        = "failed"
	executionSessionStateRevoked       = "revoked"
	executionSessionStateUnknown       = "unknown"
)

// executionSessionDegradedAfter — порог состояния degraded (§14.3): сессия без
// активности дольше трёх интервалов heartbeat (execution_remote.go).
const executionSessionDegradedAfter = 3 * executionSessionHeartbeatEvery

// executionSessionEventLimit — бюджет чтения событий жизненного цикла сессий
// для деривативной истории закрытий.
const executionSessionEventLimit = 500

// ExecutionSessionInfo — карточка сессии адаптера (§3.5) для API: идентификаторы
// корреляции (§4.3), состояние §14.3, времена и причина закрытия.
type ExecutionSessionInfo struct {
	ID          string `json:"id"`
	TargetID    string `json:"target_id"`
	WorkspaceID string `json:"workspace_id"`
	MandateID   string `json:"mandate_id,omitempty"`
	RunID       string `json:"run_id,omitempty"`
	Adapter     string `json:"adapter,omitempty"`
	// State — состояние §14.3 (производное, см. executionSessionLiveState /
	// executionSessionClosedState).
	State       string     `json:"state"`
	OpenedAt    time.Time  `json:"opened_at"`
	LastActive  time.Time  `json:"last_active"`
	Closed      bool       `json:"closed"`
	CloseReason string     `json:"close_reason,omitempty"`
	ClosedAt    *time.Time `json:"closed_at,omitempty"`
}

// ListExecutionSessions — живые сессии реестра (§15.3 GET /v1/desktop/sessions).
// Метод объявлен здесь: execution_remote.go не редактируется.
func (m *executionSessionManager) ListExecutionSessions() []ExecutionSessionInfo {
	m.mu.Lock()
	out := make([]ExecutionSessionInfo, 0, len(m.sessions))
	for _, sess := range m.sessions {
		out = append(out, executionSessionInfoOf(sess))
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].OpenedAt.Equal(out[j].OpenedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].OpenedAt.Before(out[j].OpenedAt)
	})
	return out
}

// GetExecutionSession — живая сессия по идентификатору (закрытые живут только
// в журнале событий — их достраивает executionControlService.sessionByID).
func (m *executionSessionManager) GetExecutionSession(id string) (ExecutionSessionInfo, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, sess := range m.sessions {
		if sess.ID == id {
			return executionSessionInfoOf(sess), true
		}
	}
	return ExecutionSessionInfo{}, false
}

func executionSessionInfoOf(sess *executionSession) ExecutionSessionInfo {
	info := ExecutionSessionInfo{
		ID:          sess.ID,
		TargetID:    sess.TargetID,
		WorkspaceID: sess.WorkspaceID,
		MandateID:   sess.MandateID,
		Adapter:     executionSessionAdapterName(sess),
		OpenedAt:    sess.OpenedAt,
		LastActive:  sess.LastActive,
	}
	info.State = executionSessionLiveState(sess, time.Now().UTC())
	return info
}

// executionSessionAdapterName — адаптер сессии (§3.5). Реестр ведёт сессии
// адаптера исполнения; имя берётся у именованного адаптера, иначе — как в
// событиях session.* (executionSessionRef).
func executionSessionAdapterName(sess *executionSession) string {
	if named, ok := any(sess.Adapter).(interface{ Name() string }); ok {
		if name := strings.TrimSpace(named.Name()); name != "" {
			return name
		}
	}
	return execstream.AdapterSSH
}

// executionSessionLiveState — состояние живой сессии (§14.3): в реестре сессии
// уже подключены; по активности/heartbeat отличаются connected и degraded.
func executionSessionLiveState(sess *executionSession, now time.Time) string {
	if sess.OpenedAt.IsZero() {
		return executionSessionStateCreated
	}
	if sess.LastActive.IsZero() {
		return executionSessionStateConnecting
	}
	if now.Sub(sess.LastActive) > executionSessionDegradedAfter {
		return executionSessionStateDegraded
	}
	return executionSessionStateConnected
}

// executionSessionClosedState — состояние закрытой сессии (§14.3) из причины
// разрыва события session.* (§4.4): отзыв полномочий/среды — revoked, сбой
// подключения — failed, остальное — disconnected.
func executionSessionClosedState(eventType, reason string) string {
	if eventType == execstream.TypeSessionFailed {
		return executionSessionStateFailed
	}
	switch reason {
	case "mandate_revoked", "target_emergency_stopped":
		return executionSessionStateRevoked
	}
	if strings.HasPrefix(reason, "fail") || strings.Contains(reason, "error") {
		return executionSessionStateFailed
	}
	return executionSessionStateDisconnected
}

// closedSessionCards — закрытые сессии из журнала событий (§2.5): события
// session.* несут причину разрыва; открытые сессии ими не дублируются.
func (s *executionControlService) closedSessionCards(ctx context.Context) []ExecutionSessionInfo {
	types := []string{
		execstream.TypeSessionCreated, execstream.TypeSessionConnecting,
		execstream.TypeSessionConnected, execstream.TypeSessionDegraded,
		execstream.TypeSessionDisconnected, execstream.TypeSessionClosed,
		execstream.TypeSessionFailed,
	}
	rows, err := s.store.ListDesktopEvents(ctx, [4]string{}, types, executionSessionEventLimit)
	if err != nil {
		s.log.Warn("execution sessions: close history read failed", "error", err)
		return nil
	}
	cards := map[string]*ExecutionSessionInfo{}
	for _, row := range rows {
		ev := execstream.FromObservation(row)
		id := ev.Correlation.SessionID
		if id == "" {
			continue
		}
		card, ok := cards[id]
		if !ok {
			card = &ExecutionSessionInfo{
				ID:          id,
				TargetID:    ev.Correlation.TargetID,
				WorkspaceID: ev.Correlation.WorkspaceID,
				MandateID:   ev.Correlation.MandateID,
				Adapter:     ev.Source.Adapter,
			}
			cards[id] = card
		}
		if card.TargetID == "" {
			card.TargetID = ev.Correlation.TargetID
		}
		if card.WorkspaceID == "" {
			card.WorkspaceID = ev.Correlation.WorkspaceID
		}
		if card.MandateID == "" {
			card.MandateID = ev.Correlation.MandateID
		}
		switch ev.EventType {
		case execstream.TypeSessionCreated, execstream.TypeSessionConnecting:
			if card.OpenedAt.IsZero() {
				card.OpenedAt = ev.Timestamp
			}
		case execstream.TypeSessionConnected, execstream.TypeSessionDegraded:
			if card.OpenedAt.IsZero() {
				card.OpenedAt = ev.Timestamp
			}
			card.LastActive = ev.Timestamp
			if !card.Closed {
				card.State = executionSessionStateConnected
				if ev.EventType == execstream.TypeSessionDegraded {
					card.State = executionSessionStateDegraded
				}
			}
		case execstream.TypeSessionDisconnected, execstream.TypeSessionClosed, execstream.TypeSessionFailed:
			at := ev.Timestamp
			card.Closed = true
			card.ClosedAt = &at
			card.LastActive = ev.Timestamp
			card.CloseReason = execOperationEventReason(ev)
			card.State = executionSessionClosedState(ev.EventType, card.CloseReason)
		}
	}
	out := make([]ExecutionSessionInfo, 0, len(cards))
	for _, card := range cards {
		if card.Closed {
			out = append(out, *card)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// sessionCards — список сессий (§15.3): живые из реестра + закрытые из журнала;
// владение проверяется по target/мандат-рану (§16.2).
func (s *executionControlService) sessionCards(ctx context.Context, actor executionActor, filter executionSessionFilter) ([]ExecutionSessionInfo, error) {
	cards := map[string]ExecutionSessionInfo{}
	order := []string{}
	for _, info := range s.sessions().ListExecutionSessions() {
		cards[info.ID] = info
		order = append(order, info.ID)
	}
	for _, info := range s.closedSessionCards(ctx) {
		if _, exists := cards[info.ID]; !exists {
			cards[info.ID] = info
			order = append(order, info.ID)
		}
	}
	out := []ExecutionSessionInfo{}
	for _, id := range order {
		info := cards[id]
		if info.MandateID != "" && (info.RunID == "" || info.WorkspaceID == "") {
			if mandate, err := s.store.GetMandate(ctx, info.MandateID); err == nil {
				info.RunID = firstNonEmptyControl(info.RunID, mandate.RunID)
				info.WorkspaceID = firstNonEmptyControl(info.WorkspaceID, mandate.WorkspaceID)
			}
		}
		if !executionSessionMatches(info, filter) {
			continue
		}
		if !s.ownsSession(ctx, actor, info) {
			continue
		}
		out = append(out, info)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].LastActive.Equal(out[j].LastActive) {
			return out[i].ID < out[j].ID
		}
		return out[i].LastActive.After(out[j].LastActive)
	})
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

// sessionByID — деталь сессии (§15.3): сначала живой реестр, затем история
// закрытий журнала.
func (s *executionControlService) sessionByID(ctx context.Context, actor executionActor, id string) (ExecutionSessionInfo, error) {
	if info, ok := s.sessions().GetExecutionSession(id); ok {
		if info.MandateID != "" {
			if mandate, err := s.store.GetMandate(ctx, info.MandateID); err == nil {
				info.RunID = firstNonEmptyControl(info.RunID, mandate.RunID)
				info.WorkspaceID = firstNonEmptyControl(info.WorkspaceID, mandate.WorkspaceID)
			}
		}
		if !s.ownsSession(ctx, actor, info) {
			return ExecutionSessionInfo{}, controlForbidden("session %s belongs to another user", id)
		}
		return info, nil
	}
	for _, info := range s.closedSessionCards(ctx) {
		if info.ID != id {
			continue
		}
		if info.MandateID != "" {
			if mandate, err := s.store.GetMandate(ctx, info.MandateID); err == nil {
				info.RunID = firstNonEmptyControl(info.RunID, mandate.RunID)
				info.WorkspaceID = firstNonEmptyControl(info.WorkspaceID, mandate.WorkspaceID)
			}
		}
		if !s.ownsSession(ctx, actor, info) {
			return ExecutionSessionInfo{}, controlForbidden("session %s belongs to another user", id)
		}
		return info, nil
	}
	return ExecutionSessionInfo{}, controlNotFound("session %s is not known", id)
}

// ownsSession — право видеть сессию (§16.2): владелец target или владелец
// мандат-рана; без выводимого владельца — только роль admin (§2.5: молча не
// выдаём чужие данные).
func (s *executionControlService) ownsSession(ctx context.Context, actor executionActor, info ExecutionSessionInfo) bool {
	if actor.Admin {
		return true
	}
	if info.TargetID != "" {
		if target, err := s.store.GetExecutionTarget(ctx, info.TargetID); err == nil && actor.owns(target.OwnerID) {
			return true
		}
	}
	if info.MandateID != "" {
		if mandate, err := s.store.GetMandate(ctx, info.MandateID); err == nil && actor.owns(mandate.UserID) {
			return true
		}
	}
	return false
}

// executionSessionFilter — фильтры списка сессий (§15.3).
type executionSessionFilter struct {
	TargetID  string
	MandateID string
	RunID     string
	Limit     int
}

func executionSessionMatches(info ExecutionSessionInfo, filter executionSessionFilter) bool {
	if filter.TargetID != "" && info.TargetID != filter.TargetID {
		return false
	}
	if filter.MandateID != "" && info.MandateID != filter.MandateID {
		return false
	}
	if filter.RunID != "" && info.RunID != filter.RunID {
		return false
	}
	return true
}

// registerSessionRoutes — HTTP-поверхность сессий (§15.3). Вызывается из
// RegisterExecutionControlRoutes.
func (s *executionControlService) registerSessionRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("GET /v1/desktop/sessions", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewTarget) {
			return
		}
		actor, ok := s.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		query := req.URL.Query()
		limit, _ := strconv.Atoi(query.Get("limit"))
		filter := executionSessionFilter{
			TargetID:  query.Get("target_id"),
			MandateID: query.Get("mandate_id"),
			RunID:     query.Get("run_id"),
			Limit:     limit,
		}
		items, err := s.sessionCards(req.Context(), actor, filter)
		if err != nil {
			writeControlError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"sessions": items})
	})

	mux.HandleFunc("GET /v1/desktop/sessions/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewTarget) {
			return
		}
		actor, ok := s.actor(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		info, err := s.sessionByID(req.Context(), actor, req.PathValue("id"))
		if err != nil {
			writeControlError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"session": info})
	})
}
