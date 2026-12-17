package execstream

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Конструкторы событий вмешательств и экстренной остановки (§4.4, §7.8):
// корреляция §4.3, слой наблюдения §2.5 и прохождение Validate словаря.

func TestTargetEmergencyStoppedConstructor(t *testing.T) {
	at := time.Date(2026, 12, 17, 10, 30, 0, 0, time.UTC)
	target := TargetContext{
		TargetID:    "target-1",
		WorkspaceID: "ws-1",
		RunID:       "run-1",
		MandateID:   "mandate-1",
		Adapter:     AdapterSSH,
		Actor:       Actor{Type: "user", ID: "alice"},
		User:        "alice",
	}
	ev := TargetEmergencyStopped(at, target, map[string]any{
		"stopped_by": "alice", "reason": "suspicious activity",
		"operations_cancelled": 2, "sessions_closed": 1,
	})

	require.Equal(t, TypeTargetEmergencyStopped, ev.EventType)
	require.Equal(t, SeverityCritical, ev.Severity, "§7.8: событие критическое")
	require.Equal(t, "target-1", ev.Correlation.TargetID)
	require.Equal(t, "ws-1", ev.Correlation.WorkspaceID)
	require.Equal(t, "run-1", ev.Correlation.RunID)
	require.Equal(t, "mandate-1", ev.Correlation.MandateID)
	require.Equal(t, "alice", ev.Payload["stopped_by"])
	require.Equal(t, ComponentTargetRegistry, ev.Source.Component)
	require.NoError(t, ev.Validate())

	// §4.3: детерминированный id — повторная доставка не создаёт дубликат.
	again := TargetEmergencyStopped(at, target, map[string]any{
		"stopped_by": "alice", "reason": "suspicious activity",
		"operations_cancelled": 2, "sessions_closed": 1,
	})
	require.Equal(t, ev.EventID, again.EventID)
}

func TestInterventionEventConstructor(t *testing.T) {
	at := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	ref := InterventionContext{
		InterventionID: "intervention-1",
		Type:           "pause_run",
		Scope:          "run",
		Status:         "created",
		RunID:          "run-1",
		TargetID:       "target-1",
		MandateID:      "mandate-1",
		Actor:          Actor{Type: "user", ID: "alice"},
		User:           "alice",
	}

	created := InterventionEvent(TypeInterventionCreated, at, ref, nil)
	require.Equal(t, TypeInterventionCreated, created.EventType)
	require.Equal(t, "run-1", created.Correlation.RunID)
	require.Equal(t, "target-1", created.Correlation.TargetID)
	require.Equal(t, "mandate-1", created.Correlation.MandateID)
	require.Equal(t, "intervention-1", created.Payload["intervention_id"])
	require.Equal(t, "pause_run", created.Payload["intervention_type"])
	require.Equal(t, "run", created.Payload["scope"])
	require.Equal(t, "created", created.Payload["status"])
	require.Equal(t, "alice", created.Payload["user_id"])
	require.Equal(t, SeverityInfo, created.Severity)
	require.Equal(t, StageState, StageOf(created.EventType))
	require.NoError(t, created.Validate())

	// Отмена/отказ — события того же жизненного цикла; failed — внимание.
	cancelled := InterventionEvent(TypeInterventionCancelled, at, ref,
		map[string]any{"reason": "changed my mind"})
	require.Equal(t, "changed my mind", cancelled.Payload["reason"])
	require.Equal(t, SeverityInfo, cancelled.Severity)
	require.NoError(t, cancelled.Validate())

	failed := InterventionEvent(TypeInterventionFailed, at, ref,
		map[string]any{"status": "failed", "reason": "signal failed"})
	require.Equal(t, "failed", failed.Payload["status"], "явное значение не перезаписывается")
	require.Equal(t, SeverityWarning, failed.Severity)
	require.NoError(t, failed.Validate())

	// §4.3: разные типы — разные идентификаторы событий.
	require.NotEqual(t, created.EventID, cancelled.EventID)
}
