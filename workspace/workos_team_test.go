package workspace

// Юнит-тесты чистых функций Team OS (team-os.md §19): машина состояний цели и
// этапа, серверный расчёт прогресса, нормализация критериев, курсор ленты.
// Без базы — для интеграционных сценариев см. workos_live_test.go (env-gated).

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeGoalStatus(t *testing.T) {
	require.Equal(t, GoalStatusActive, NormalizeGoalStatus(" Active "))
	require.Equal(t, GoalStatusDraft, NormalizeGoalStatus(""))
	require.Equal(t, GoalStatusDraft, NormalizeGoalStatus("bogus"))
}

func TestGoalStatusTransition(t *testing.T) {
	// Прямые переходы §5.3.
	require.True(t, GoalStatusTransition(GoalStatusDraft, GoalStatusActive))
	require.True(t, GoalStatusTransition(GoalStatusActive, GoalStatusAchieved))
	require.True(t, GoalStatusTransition(GoalStatusActive, GoalStatusMissed))
	require.True(t, GoalStatusTransition(GoalStatusPaused, GoalStatusActive))
	// Переоткрытие: achieved/missed/cancelled → active, но не «с нуля».
	require.True(t, GoalStatusTransition(GoalStatusAchieved, GoalStatusActive))
	require.True(t, GoalStatusTransition(GoalStatusMissed, GoalStatusActive))
	require.True(t, GoalStatusTransition(GoalStatusCancelled, GoalStatusActive))
	// Запрещённые.
	require.False(t, GoalStatusTransition(GoalStatusDraft, GoalStatusAchieved))
	require.False(t, GoalStatusTransition(GoalStatusActive, GoalStatusDraft))
	require.False(t, GoalStatusTransition(GoalStatusAchieved, GoalStatusPaused))
	// Тот же статус — не переход.
	require.False(t, GoalStatusTransition(GoalStatusActive, GoalStatusActive))
}

func TestStageStatusTransition(t *testing.T) {
	require.True(t, StageStatusTransition(StageStatusPlanned, StageStatusActive))
	require.True(t, StageStatusTransition(StageStatusActive, StageStatusDone))
	require.True(t, StageStatusTransition(StageStatusDone, StageStatusActive))
	require.True(t, StageStatusTransition(StageStatusActive, StageStatusSkipped))
	require.True(t, StageStatusTransition(StageStatusSkipped, StageStatusPlanned))
	require.False(t, StageStatusTransition(StageStatusPlanned, StageStatusDone))
	require.False(t, StageStatusTransition(StageStatusDone, StageStatusSkipped))
	require.False(t, StageStatusTransition(StageStatusActive, StageStatusActive))
}

func fl(v float64) *float64 { return &v }

func TestComputeGoalProgressCriteria(t *testing.T) {
	// Без критериев прогресс не вычислим — nil, а не ноль (§5.2).
	require.Nil(t, ComputeGoalProgress(GoalProgressCriteria, nil, nil, 0, 0))

	criteria := []WorkGoalCriterion{
		{ID: "c1", Title: "Обзор", Kind: "checkbox", Done: true},
		{ID: "c2", Title: "Прототипы", Kind: "count", Target: fl(4), Current: fl(2)},
		{ID: "c3", Title: "Приёмка", Kind: "percent", Current: fl(50)},
	}
	// Равные веса: (1 + 0.5 + 0.5) / 3 = 2/3.
	got := ComputeGoalProgress(GoalProgressCriteria, criteria, nil, 0, 0)
	require.NotNil(t, got)
	require.InDelta(t, 2.0/3.0, *got, 1e-9)

	// Вес 3 у выполненного чекбокса: (3 + 0.5 + 0.5) / 5 = 0.8.
	w := 3.0
	criteria[0].Weight = &w
	got = ComputeGoalProgress(GoalProgressCriteria, criteria, nil, 0, 0)
	require.InDelta(t, 0.8, *got, 1e-9)

	// share зажимается в 0..1: count с current > target не даёт >1.
	criteria[1].Current = fl(99)
	got = ComputeGoalProgress(GoalProgressCriteria, criteria, nil, 0, 0)
	require.LessOrEqual(t, *got, 1.0)
}

func TestComputeGoalProgressTasks(t *testing.T) {
	// Нет задач — вычислять не из чего.
	require.Nil(t, ComputeGoalProgress(GoalProgressTasks, nil, nil, 0, 0))
	got := ComputeGoalProgress(GoalProgressTasks, nil, nil, 3, 4)
	require.NotNil(t, got)
	require.InDelta(t, 0.75, *got, 1e-9)
}

func TestComputeGoalProgressManual(t *testing.T) {
	// Ручной прогресс без сохранённого значения — nil.
	require.Nil(t, ComputeGoalProgress(GoalProgressManual, nil, nil, 0, 0))
	// Сохранённое зажимается в 0..1.
	got := ComputeGoalProgress(GoalProgressManual, nil, fl(1.5), 0, 0)
	require.InDelta(t, 1.0, *got, 1e-9)
	got = ComputeGoalProgress(GoalProgressManual, nil, fl(-0.2), 0, 0)
	require.InDelta(t, 0.0, *got, 1e-9)
	// Неизвестный kind трактуется как criteria (дефолт).
	require.Nil(t, ComputeGoalProgress("bogus", nil, fl(0.5), 0, 0))
}

func TestNormalizeGoalCriteria(t *testing.T) {
	// ID проставляется, порядок сохраняется.
	out, err := NormalizeGoalCriteria([]WorkGoalCriterion{
		{Title: "Обзор", Kind: "checkbox"},
		{Title: "Прототипы", Kind: "count", Target: fl(4)},
	})
	require.NoError(t, err)
	require.Equal(t, "c-1", out[0].ID)
	require.Equal(t, "c-2", out[1].ID)

	// Пустой список валиден (цель без критериев).
	_, err = NormalizeGoalCriteria(nil)
	require.NoError(t, err)

	// Ошибки: заголовок, вид, цель, дубли ID.
	_, err = NormalizeGoalCriteria([]WorkGoalCriterion{{Kind: "checkbox"}})
	require.ErrorContains(t, err, "title is required")
	_, err = NormalizeGoalCriteria([]WorkGoalCriterion{{Title: "X", Kind: "smth"}})
	require.ErrorContains(t, err, "kind must be")
	_, err = NormalizeGoalCriteria([]WorkGoalCriterion{{Title: "X", Kind: "count"}})
	require.ErrorContains(t, err, "positive target")
	_, err = NormalizeGoalCriteria([]WorkGoalCriterion{
		{ID: "c-1", Title: "A", Kind: "checkbox"},
		{ID: "c-1", Title: "B", Kind: "checkbox"},
	})
	require.ErrorContains(t, err, "unique")
}

func TestParseActivityCursor(t *testing.T) {
	require.Zero(t, ParseActivityCursor(""))
	require.Zero(t, ParseActivityCursor("  "))
	require.Zero(t, ParseActivityCursor("abc"))
	require.Zero(t, ParseActivityCursor("-5"))
	require.Equal(t, int64(42), ParseActivityCursor("42"))
	require.Equal(t, int64(42), ParseActivityCursor(" 42 "))
}

// TestGoalCriterionShareGuards проверяет, что неизвестная форма критерия
// не изобретает прогресс (§5.2: без формального источника — никак).
func TestGoalCriterionShareGuards(t *testing.T) {
	// count без target — 0.
	require.Zero(t, WorkGoalCriterion{Kind: "count", Current: fl(3)}.criterionShare())
	// checkbox не done — 0.
	require.Zero(t, WorkGoalCriterion{Kind: "checkbox"}.criterionShare())
	// percent от current без target: 50% → 0.5.
	require.InDelta(t, 0.5, WorkGoalCriterion{Kind: "percent", Current: fl(50)}.criterionShare(), 1e-9)
	// Нулевой/отрицательный вес трактуется как 1.
	require.InDelta(t, 1.0, WorkGoalCriterion{Kind: "checkbox", Done: true, Weight: fl(0)}.weight(), 1e-9)
	require.InDelta(t, 1.0, WorkGoalCriterion{Kind: "checkbox", Done: true, Weight: fl(-2)}.weight(), 1e-9)
}

// TestNormalizeGoalProgressKind — неизвестный способ вычисления падает к
// criteria, а не к silent-нулю.
func TestNormalizeGoalProgressKind(t *testing.T) {
	require.Equal(t, GoalProgressTasks, NormalizeGoalProgressKind("TASKS"))
	require.Equal(t, GoalProgressCriteria, NormalizeGoalProgressKind(""))
	require.Equal(t, GoalProgressCriteria, NormalizeGoalProgressKind("bogus"))
}

// TestGoalTransitionsCoverAllStatuses — машина состояний полна: у каждого
// статуса есть список переходов, иначе легальный статус «застрянет».
func TestGoalTransitionsCoverAllStatuses(t *testing.T) {
	for status := range goalStatuses {
		require.Contains(t, goalTransitions, status, "no transitions defined for "+status)
	}
}
