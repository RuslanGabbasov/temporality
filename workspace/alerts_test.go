package workspace

// Тесты Alert (docs/execution-control-plane.md §3.10, §12.2–12.4): словари
// источника/важности/основания, достоверность, детерминированный жизненный
// цикл и правила дедупликации. SQL-слой (upsert/дедуп/закрытие) живёт ниже
// в live-ветке и пропускается без TEMPORALITY_TEST_DATABASE_URL.

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func execAlertTestAlert() Alert {
	return Alert{
		ID: "alert-1", RuleID: "ecp.operation.denied", Source: AlertSourcePolicy,
		Severity: AlertSeverityCritical, Title: "denied operation",
		Basis: AlertBasisPolicyViolation, Confidence: 1,
		Status: AlertStatusOpen, DedupKey: "rule:ecp.operation.denied:op-1",
		Occurrences: 1, FirstSeenAt: time.Now().UTC(), LastSeenAt: time.Now().UTC(),
	}
}

func TestAlertVocabularyIsClosed(t *testing.T) {
	// §12.3: источники — правило, Policy Engine, анализаторы, Supervisor, адаптеры.
	for _, source := range []string{
		AlertSourceRule, AlertSourcePolicy, AlertSourceAnalyzer,
		AlertSourceSupervisor, AlertSourceAdapter,
	} {
		require.True(t, AlertSourceKnown(source), source)
	}
	require.False(t, AlertSourceKnown("llm_magic"))

	// §12.2: critical / attention / informational.
	for _, severity := range []string{
		AlertSeverityCritical, AlertSeverityAttention, AlertSeverityInformational,
	} {
		require.True(t, AlertSeverityKnown(severity), severity)
	}
	require.False(t, AlertSeverityKnown("warning"))

	// §12.4: основания; Model Assessment — среди них, но не «подтверждение».
	for _, basis := range []string{
		AlertBasisConfirmed, AlertBasisPolicyViolation, AlertBasisAnalyzerFinding,
		AlertBasisModelAssessment, AlertBasisUnknown,
	} {
		require.True(t, AlertBasisKnown(basis), basis)
	}
	require.False(t, AlertBasisKnown("vibe"))

	// Ранги важности (§13.2: минимальный уровень подписки).
	require.Greater(t, AlertSeverityRank(AlertSeverityCritical), AlertSeverityRank(AlertSeverityAttention))
	require.Greater(t, AlertSeverityRank(AlertSeverityAttention), AlertSeverityRank(AlertSeverityInformational))
	// Ранги оснований (§12.4): подтверждённый факт тяжелее оценки модели.
	require.Greater(t, AlertBasisRank(AlertBasisConfirmed), AlertBasisRank(AlertBasisPolicyViolation))
	require.Greater(t, AlertBasisRank(AlertBasisAnalyzerFinding), AlertBasisRank(AlertBasisModelAssessment))
	require.Greater(t, AlertBasisRank(AlertBasisModelAssessment), AlertBasisRank(AlertBasisUnknown))
}

func TestValidateAlertRequiresEvidenceContract(t *testing.T) {
	// §3.10/§12.4: источник, основание, достоверность и ключ дедупликации.
	ok := execAlertTestAlert()
	require.NoError(t, ValidateAlert(ok))

	missing := func(mutate func(*Alert)) error {
		alert := execAlertTestAlert()
		mutate(&alert)
		return ValidateAlert(alert)
	}
	require.Error(t, missing(func(a *Alert) { a.ID = "" }))
	require.Error(t, missing(func(a *Alert) { a.RuleID = "" }))
	require.Error(t, missing(func(a *Alert) { a.Title = " " }))
	require.Error(t, missing(func(a *Alert) { a.DedupKey = "" }))
	require.Error(t, missing(func(a *Alert) { a.Source = "chat" }))
	require.Error(t, missing(func(a *Alert) { a.Severity = "meh" }))
	require.Error(t, missing(func(a *Alert) { a.Basis = "guess" }))
	require.Error(t, missing(func(a *Alert) { a.Confidence = 1.5 }))
	require.Error(t, missing(func(a *Alert) { a.Confidence = -0.1 }))
	require.Error(t, missing(func(a *Alert) { a.Status = "closed" }))
	require.Error(t, missing(func(a *Alert) { a.EvidenceRefs = []string{"ev-1", ""} }))

	// Model Assessment допустим как основание — но это отдельный статус
	// достоверности, а не подтверждённое нарушение (§12.4).
	assessment := missing(func(a *Alert) {
		a.Basis = AlertBasisModelAssessment
		a.Severity = AlertSeverityAttention
		a.Confidence = 0.5
	})
	require.NoError(t, assessment)
}

func TestAlertLifecycleTransitions(t *testing.T) {
	// §3.10: open → acknowledged/resolved/expired; acknowledged → resolved/
	// expired; закрытые состояния финальны (повторное событие — новый алерт).
	require.True(t, AlertTransitionAllowed(AlertStatusOpen, AlertStatusAcknowledged))
	require.True(t, AlertTransitionAllowed(AlertStatusOpen, AlertStatusResolved))
	require.True(t, AlertTransitionAllowed(AlertStatusOpen, AlertStatusExpired))
	require.True(t, AlertTransitionAllowed(AlertStatusAcknowledged, AlertStatusResolved))
	require.True(t, AlertTransitionAllowed(AlertStatusAcknowledged, AlertStatusExpired))

	require.False(t, AlertTransitionAllowed(AlertStatusAcknowledged, AlertStatusOpen))
	require.False(t, AlertTransitionAllowed(AlertStatusResolved, AlertStatusOpen))
	require.False(t, AlertTransitionAllowed(AlertStatusExpired, AlertStatusAcknowledged))
	for _, terminal := range []string{AlertStatusResolved, AlertStatusExpired} {
		require.True(t, AlertStatusTerminal(terminal), terminal)
		for to := range AlertTransitions {
			require.False(t, AlertTransitionAllowed(terminal, to), "%s -> %s", terminal, to)
		}
	}
	for _, open := range []string{AlertStatusOpen, AlertStatusAcknowledged} {
		require.False(t, AlertStatusTerminal(open), open)
	}
}

func TestAlertEvidenceMergeCapsAndDedups(t *testing.T) {
	// Подтверждающие события (§12.4): без дублей, с потолком.
	merged := mergeAlertEvidence([]string{"ev-1", "ev-2"}, []string{"ev-2", "ev-3"})
	require.Equal(t, []string{"ev-1", "ev-2", "ev-3"}, merged)
	big := make([]string, 30)
	for i := range big {
		big[i] = "ev-" + itoa(i)
	}
	require.Len(t, mergeAlertEvidence(nil, big), 20)
}

// ---------------------------------------------------------------------------
// SQL-слой (пропускается без TEMPORALITY_TEST_DATABASE_URL)
// ---------------------------------------------------------------------------

func TestAlertsLiveStore(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	store, err := Open(context.Background(), dsn)
	require.NoError(t, err)
	defer store.Close()
	ctx := context.Background()
	require.NoError(t, store.MigrateAll(ctx, "../migrations/workspace", nil))

	base := execAlertTestAlert()
	base.ID = "alert-live-" + itoa(int(time.Now().UnixNano()))
	base.RunID = base.ID
	base.DedupKey = "rule:live:" + base.ID
	base.EvidenceRefs = []string{"ev-1"}

	t.Run("upsert dedups by active key", func(t *testing.T) {
		created, isNew, err := store.UpsertAlert(ctx, &base)
		require.NoError(t, err)
		require.True(t, isNew)

		// Повтор события с тем же ключом: второй алерт не создаётся,
		// LastSeenAt/Occurrences обновляются (§12.1).
		repeat := base
		repeat.ID = "alert-live-other"
		repeat.Occurrences = 1
		repeat.LastSeenAt = base.LastSeenAt.Add(time.Minute)
		repeat.EvidenceRefs = []string{"ev-2"}
		again, isNew, err := store.UpsertAlert(ctx, &repeat)
		require.NoError(t, err)
		require.False(t, isNew)
		require.Equal(t, created.ID, again.ID)
		require.Equal(t, 2, again.Occurrences)
		require.True(t, again.LastSeenAt.After(created.LastSeenAt))
		require.ElementsMatch(t, []string{"ev-1", "ev-2"}, again.EvidenceRefs)
	})

	t.Run("transition is idempotent and closes the key", func(t *testing.T) {
		ack, applied, err := store.TransitionAlert(ctx, base.ID, AlertStatusAcknowledged, time.Now().UTC())
		require.NoError(t, err)
		require.True(t, applied)
		require.Equal(t, AlertStatusAcknowledged, ack.Status)

		again, applied, err := store.TransitionAlert(ctx, base.ID, AlertStatusAcknowledged, time.Now().UTC())
		require.NoError(t, err)
		require.False(t, applied)
		require.Equal(t, AlertStatusAcknowledged, again.Status)

		_, _, err = store.TransitionAlert(ctx, base.ID, AlertStatusOpen, time.Now().UTC())
		require.Error(t, err, "закрытые переходы назад запрещены")

		resolved, applied, err := store.TransitionAlert(ctx, base.ID, AlertStatusResolved, time.Now().UTC())
		require.NoError(t, err)
		require.True(t, applied)
		require.NotNil(t, resolved.ResolvedAt)
	})

	t.Run("closed key admits a new alert", func(t *testing.T) {
		next := base
		next.ID = "alert-live-next-" + itoa(int(time.Now().UnixNano()))
		_, isNew, err := store.UpsertAlert(ctx, &next)
		require.NoError(t, err)
		require.True(t, isNew, "закрытый алерт освобождает dedup_key")
		closed, err := store.CloseAlertsByRun(ctx, base.RunID, time.Now().UTC())
		require.NoError(t, err)
		require.Equal(t, 1, closed)
	})

	t.Run("list filters", func(t *testing.T) {
		alert := base
		alert.ID = "alert-live-filter-" + itoa(int(time.Now().UnixNano()))
		alert.DedupKey = "rule:live:" + alert.ID
		alert.Severity = AlertSeverityAttention
		_, _, err := store.UpsertAlert(ctx, &alert)
		require.NoError(t, err)
		byRun, err := store.ListAlerts(ctx, AlertFilter{RunID: base.RunID, Limit: 50})
		require.NoError(t, err)
		require.NotEmpty(t, byRun)
		bySeverity, err := store.ListAlerts(ctx, AlertFilter{Severity: AlertSeverityAttention, RunID: base.RunID, Limit: 50})
		require.NoError(t, err)
		for _, item := range bySeverity {
			require.Equal(t, AlertSeverityAttention, item.Severity)
		}
		_, err = store.CloseAlertsByRun(ctx, base.RunID, time.Now().UTC())
		require.NoError(t, err)
	})
}
