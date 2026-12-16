package workspace

// Тесты Intervention (docs/execution-control-plane.md §3.8, §6.2–6.5):
// детерминированный жизненный цикл, типы/адресация и валидация структуры.
// SQL-слой (создание, переходы, идемпотентность) живёт в *_live_test.

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInterventionLifecycleTransitions(t *testing.T) {
	// §6.5: детерминированный граф created → validating → accepted → executing
	// → delivered → acknowledged → applied | failed | expired | cancelled.
	require.True(t, InterventionTransitionAllowed(InterventionStatusCreated, InterventionStatusValidating))
	require.True(t, InterventionTransitionAllowed(InterventionStatusCreated, InterventionStatusCancelled))
	require.True(t, InterventionTransitionAllowed(InterventionStatusValidating, InterventionStatusAccepted))
	require.True(t, InterventionTransitionAllowed(InterventionStatusAccepted, InterventionStatusExecuting))
	require.True(t, InterventionTransitionAllowed(InterventionStatusExecuting, InterventionStatusDelivered))
	require.True(t, InterventionTransitionAllowed(InterventionStatusDelivered, InterventionStatusAcknowledged))
	require.True(t, InterventionTransitionAllowed(InterventionStatusAcknowledged, InterventionStatusApplied))
	// Управляющие команды пропускают Delivered/Acknowledged (§6.5).
	require.True(t, InterventionTransitionAllowed(InterventionStatusExecuting, InterventionStatusApplied))
	// Каждое состояние сверху может провалиться; подтверждённое — истечь.
	require.True(t, InterventionTransitionAllowed(InterventionStatusExecuting, InterventionStatusFailed))
	require.True(t, InterventionTransitionAllowed(InterventionStatusDelivered, InterventionStatusExpired))

	// Прыжки через состояния запрещены.
	require.False(t, InterventionTransitionAllowed(InterventionStatusCreated, InterventionStatusApplied))
	require.False(t, InterventionTransitionAllowed(InterventionStatusCreated, InterventionStatusExecuting))
	require.False(t, InterventionTransitionAllowed(InterventionStatusAccepted, InterventionStatusApplied))
	require.False(t, InterventionTransitionAllowed(InterventionStatusValidating, InterventionStatusDelivered))

	// Терминальные состояния финальны (§15.5: повтор — не второе применение).
	for _, terminal := range []string{
		InterventionStatusApplied, InterventionStatusFailed,
		InterventionStatusExpired, InterventionStatusCancelled,
	} {
		require.True(t, InterventionStatusTerminal(terminal), terminal)
		for to := range InterventionTransitions {
			require.False(t, InterventionTransitionAllowed(terminal, to), "%s -> %s", terminal, to)
		}
	}
	for _, open := range []string{
		InterventionStatusCreated, InterventionStatusValidating, InterventionStatusAccepted,
		InterventionStatusExecuting, InterventionStatusDelivered, InterventionStatusAcknowledged,
	} {
		require.False(t, InterventionStatusTerminal(open), open)
	}
}

func TestInterventionTypesAndAddressing(t *testing.T) {
	// §6.3: инструктивные требуют доставки; управляющие исполняются сами.
	for _, typ := range []string{
		InterventionTypeInstruction, InterventionTypeClarification,
		InterventionTypeReplan, InterventionTypeRequestExplanation,
	} {
		require.True(t, InterventionTypeInstructive(typ), typ)
		require.True(t, InterventionTypeKnown(typ), typ)
	}
	for _, typ := range []string{
		InterventionTypePauseRun, InterventionTypeResumeRun, InterventionTypeStopRun,
		InterventionTypeStopOperation, InterventionTypeCloseSession,
		InterventionTypeSuspendMandate, InterventionTypeResumeMandate,
		InterventionTypeRestrictMandate, InterventionTypeRevokeMandate,
		InterventionTypeEmergencyStopTarget,
	} {
		require.False(t, InterventionTypeInstructive(typ), typ)
		require.True(t, InterventionTypeKnown(typ), typ)
	}
	require.False(t, InterventionTypeKnown("fly_to_the_moon"))
}

func TestValidateInterventionScopeMatrix(t *testing.T) {
	base := Intervention{ID: "intervention-1", CreatedBy: "alice", Status: InterventionStatusCreated}

	// §6.2: каждый тип адресуется только своему уровню.
	ok := func(mutate func(*Intervention)) Intervention {
		it := base
		mutate(&it)
		require.NoError(t, ValidateIntervention(it), it.Type)
		return it
	}
	bad := func(mutate func(*Intervention)) {
		it := base
		mutate(&it)
		require.Error(t, ValidateIntervention(it), it.Type)
	}

	ok(func(it *Intervention) {
		it.Type, it.ScopeType, it.RunID = InterventionTypePauseRun, InterventionScopeRun, "run-1"
	})
	bad(func(it *Intervention) {
		it.Type, it.ScopeType, it.RunID = InterventionTypePauseRun, InterventionScopeMandate, "run-1"
	})
	bad(func(it *Intervention) {
		// Scope run без run_id.
		it.Type, it.ScopeType = InterventionTypeStopRun, InterventionScopeRun
	})
	ok(func(it *Intervention) {
		it.Type, it.ScopeType, it.OperationID = InterventionTypeStopOperation, InterventionScopeOperation, "op-1"
	})
	bad(func(it *Intervention) {
		it.Type, it.ScopeType = InterventionTypeStopOperation, InterventionScopeOperation
	})
	ok(func(it *Intervention) {
		it.Type, it.ScopeType, it.MandateID = InterventionTypeRevokeMandate, InterventionScopeMandate, "mandate-1"
	})
	ok(func(it *Intervention) {
		it.Type, it.ScopeType, it.TargetID = InterventionTypeEmergencyStopTarget, InterventionScopeTarget, "target-1"
	})
	ok(func(it *Intervention) {
		it.Type, it.ScopeType, it.SessionID = InterventionTypeCloseSession, InterventionScopeSession, "ses-1"
	})
	bad(func(it *Intervention) {
		it.Type, it.ScopeType = "not_a_type", InterventionScopeRun
	})
	bad(func(it *Intervention) {
		// Нет инициатора — вмешательство не имеет автора (§16).
		it.Type, it.ScopeType, it.RunID, it.CreatedBy = InterventionTypeStopRun, InterventionScopeRun, "run-1", ""
	})
}

func TestValidateInterventionInstructionContent(t *testing.T) {
	// §6.6: инструктивное вмешательство несёт текст; управляющей команде
	// content не нужен (§2.2: Pause/Stop не сообщения).
	instruction := Intervention{
		ID: "intervention-2", Type: InterventionTypeInstruction,
		ScopeType: InterventionScopeRun, RunID: "run-1", CreatedBy: "alice",
	}
	require.Error(t, ValidateIntervention(instruction))
	instruction.Content = "Не изменяй deployment."
	require.NoError(t, ValidateIntervention(instruction))

	control := Intervention{
		ID: "intervention-3", Type: InterventionTypeStopRun,
		ScopeType: InterventionScopeRun, RunID: "run-1", CreatedBy: "alice",
	}
	require.NoError(t, ValidateIntervention(control))
}
