package main

// Тесты Execution Sessions API (docs/execution-control-plane.md §3.5, §14.3,
// §15.3, §22.5): список/деталь сессий из реестра и журнала закрытий,
// деривативные состояния §14.3 и владение (§16.2 — чужие сессии не отдаются).

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// executionControlSessionEvent — строка журнала события session.* (§4.4).
func executionControlSessionEvent(eventType, sessionID, targetID, mandateID, reason string, at time.Time) observation.Event {
	payload := map[string]any{
		"session_id":             sessionID,
		"target_id":              targetID,
		"mandate_id":             mandateID,
		"severity":               "info",
		"observation_method":     "dispatcher",
		"observation_confidence": "confirmed",
	}
	if reason != "" {
		payload["reason"] = reason
	}
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    "obs/" + eventType + "/" + sessionID + "/" + at.Format(time.RFC3339Nano),
		OccurredAt: at,
		ReceivedAt: at,
		Source:     observation.Source{ID: "session_manager", Integration: "ssh", Version: "1"},
		Context:    observation.Context{Actor: observation.Actor{ID: "session_manager", Type: "system"}},
		Type:       eventType,
		Data:       payload,
	}
}

type executionSessionsBody struct {
	Sessions []ExecutionSessionInfo `json:"sessions"`
	Session  ExecutionSessionInfo   `json:"session"`
}

func TestExecutionSessionsListAndDetail(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addUser(workspace.User{ID: "alice"})
	env.store.addTarget(workspace.ExecutionTarget{
		ID: "target-1", OwnerID: "alice", Name: "staging", Type: workspace.TargetTypeServer,
		Adapter: "ssh", Enabled: true,
	})
	env.store.addMandate(workspace.Mandate{
		ID: "mand-1", UserID: "alice", RunID: "run-1", TargetID: "target-1", WorkspaceID: "ws-1",
		Status: workspace.MandateStatusActive,
	})
	env.sessions.open("mand-1", "target-1")

	// Список: живая сессия видна владельцу среды (§15.3).
	status, raw := desktopGet(t, env.server, "alicetoken", "/v1/desktop/sessions?target_id=target-1")
	require.Equal(t, http.StatusOK, status, raw)
	var list executionSessionsBody
	require.NoError(t, json.Unmarshal([]byte(raw), &list), raw)
	require.Len(t, list.Sessions, 1)
	session := list.Sessions[0]
	require.Equal(t, "ses-mand-1", session.ID)
	require.Equal(t, "target-1", session.TargetID)
	require.Equal(t, "mand-1", session.MandateID)
	require.Equal(t, "run-1", session.RunID, "run_id выводится из мандата")
	require.Equal(t, "ws-1", session.WorkspaceID)
	require.Equal(t, executionSessionStateConnected, session.State, "§14.3: состояние производное")
	require.False(t, session.Closed)
	require.Empty(t, session.CloseReason)

	// Фильтры: run_id и mandate_id (§15.3).
	status, raw = desktopGet(t, env.server, "alicetoken", "/v1/desktop/sessions?run_id=run-1")
	require.Equal(t, http.StatusOK, status)
	require.NoError(t, json.Unmarshal([]byte(raw), &list), raw)
	require.Len(t, list.Sessions, 1)
	status, raw = desktopGet(t, env.server, "alicetoken", "/v1/desktop/sessions?run_id=run-x")
	require.Equal(t, http.StatusOK, status)
	require.NoError(t, json.Unmarshal([]byte(raw), &list), raw)
	require.Empty(t, list.Sessions)

	// Деталь сессии (§15.3).
	status, raw = desktopGet(t, env.server, "alicetoken", "/v1/desktop/sessions/ses-mand-1")
	require.Equal(t, http.StatusOK, status, raw)
	var detail executionSessionsBody
	require.NoError(t, json.Unmarshal([]byte(raw), &detail), raw)
	require.Equal(t, "ses-mand-1", detail.Session.ID)
	require.Equal(t, executionSessionStateConnected, detail.Session.State)

	// §16.2: чужие сессии не отдаются — список пуст, деталь — отказ.
	status, raw = desktopGet(t, env.server, "caroltoken", "/v1/desktop/sessions?target_id=target-1")
	require.Equal(t, http.StatusOK, status)
	require.NoError(t, json.Unmarshal([]byte(raw), &list), raw)
	require.Empty(t, list.Sessions)
	status, raw = desktopGet(t, env.server, "caroltoken", "/v1/desktop/sessions/ses-mand-1")
	require.Equal(t, http.StatusForbidden, status)
	require.Contains(t, raw, "another user")

	// Роль admin видит сессии любой среды (§16.2).
	status, _ = desktopGet(t, env.server, "admintoken", "/v1/desktop/sessions/ses-mand-1")
	require.Equal(t, http.StatusOK, status)
}

func TestExecutionSessionsClosedFromEvents(t *testing.T) {
	env := newExecutionControlEnv(t)
	env.store.addUser(workspace.User{ID: "alice"})
	env.store.addTarget(workspace.ExecutionTarget{
		ID: "target-1", OwnerID: "alice", Name: "staging", Type: workspace.TargetTypeServer,
		Adapter: "ssh", Enabled: true,
	})
	env.store.addMandate(workspace.Mandate{
		ID: "mand-1", UserID: "alice", RunID: "run-1", TargetID: "target-1",
		Status: workspace.MandateStatusActive,
	})
	// Закрытые сессии живут только в журнале событий (§2.5: второго хранилища
	// истории нет) — состояние из причины разрыва (§14.3).
	opened := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	closed := opened.Add(2 * time.Minute)
	env.store.addEvent(executionControlSessionEvent("session.connected", "ses-old", "target-1", "mand-1", "", opened))
	env.store.addEvent(executionControlSessionEvent("session.disconnected", "ses-old", "target-1", "mand-1",
		"target_emergency_stopped", closed))

	status, raw := desktopGet(t, env.server, "alicetoken", "/v1/desktop/sessions?target_id=target-1")
	require.Equal(t, http.StatusOK, status, raw)
	var list executionSessionsBody
	require.NoError(t, json.Unmarshal([]byte(raw), &list), raw)
	require.Len(t, list.Sessions, 1)
	session := list.Sessions[0]
	require.Equal(t, "ses-old", session.ID)
	require.True(t, session.Closed)
	require.Equal(t, "target_emergency_stopped", session.CloseReason)
	require.Equal(t, executionSessionStateRevoked, session.State, "§14.3: отзыв среды — revoked")
	require.NotNil(t, session.ClosedAt)

	// Деталь закрытой сессии и честный 404 для неизвестной (§2.5).
	status, raw = desktopGet(t, env.server, "alicetoken", "/v1/desktop/sessions/ses-old")
	require.Equal(t, http.StatusOK, status, raw)
	var detail executionSessionsBody
	require.NoError(t, json.Unmarshal([]byte(raw), &detail), raw)
	require.Equal(t, "ses-old", detail.Session.ID)
	require.True(t, detail.Session.Closed)
	status, _ = desktopGet(t, env.server, "alicetoken", "/v1/desktop/sessions/ses-unknown")
	require.Equal(t, http.StatusNotFound, status)
}

func TestExecutionSessionStateDerivation(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	connected := &executionSession{
		ID: "ses-1", OpenedAt: now.Add(-time.Minute), LastActive: now,
	}
	require.Equal(t, executionSessionStateConnected, executionSessionLiveState(connected, now))

	degraded := &executionSession{
		ID: "ses-2", OpenedAt: now.Add(-time.Hour), LastActive: now.Add(-executionSessionDegradedAfter - time.Minute),
	}
	require.Equal(t, executionSessionStateDegraded, executionSessionLiveState(degraded, now))

	connecting := &executionSession{ID: "ses-3", OpenedAt: now}
	require.Equal(t, executionSessionStateConnecting, executionSessionLiveState(connecting, now))

	// §14.3: причина закрытия → состояние.
	require.Equal(t, executionSessionStateRevoked,
		executionSessionClosedState(execstream.TypeSessionClosed, "mandate_revoked"))
	require.Equal(t, executionSessionStateRevoked,
		executionSessionClosedState(execstream.TypeSessionClosed, "target_emergency_stopped"))
	require.Equal(t, executionSessionStateFailed,
		executionSessionClosedState(execstream.TypeSessionFailed, "connect_failed"))
	require.Equal(t, executionSessionStateDisconnected,
		executionSessionClosedState(execstream.TypeSessionClosed, "closed_by_user"))
}
