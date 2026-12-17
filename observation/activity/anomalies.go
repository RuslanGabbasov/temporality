package activity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/temporality-project/temporality/observation"
)

// Продюсер событий health.anomaly_detected (docs/agent-observability.md §8.3:
// «Обнаружение аномалии должно создавать отдельное событие»). On-read агрегаты
// (ComputeHealth, Fold) остаются чистыми функциями — публикация идёт отдельным
// шагом «эмиссии перехода» (EmitHealthAnomalies): аномалии считаются по
// журналу, сверяются с уже записанными и дописываются новые.
//
// Дедупликация. Детерминированный event_id вида
// health-anomaly/<run>/<issue-key> и уникальный ключ (source_id,event_id) в
// журнале подавляют повторные обнаружения (ON CONFLICT DO NOTHING): пока
// аномалия «жива», повторные проходы не создают событий. Исчезновение
// аномалии («затухание») фиксируется маркером resolved — health.changed с
// {"issue_key", "resolved": true}, event_id health-anomaly-resolved/<run>/<key>;
// следующее появление аномалии — это новый эпизод с новым якорем issue-key и
// получает новое событие. Ограничение: вид аномалии со стабильным ключом,
// который может затухнуть и появиться снова, дедуплицируется по ключу —
// контракт ключа (AnomalyIssueKey) требует нести якорь эпизода.
const (
	anomalyEventPrefix    = "health-anomaly/"
	anomalyResolvedPrefix = "health-anomaly-resolved/"
	// anomalySource — источник производных событий в журнале наблюдений.
	anomalySourceID          = "observation-health"
	anomalySourceIntegration = "temporality-observation"
	// anomalyResolvedReason — причина маркера затухания.
	anomalyResolvedReason = "anomaly_cleared"
)

// AnomalyIssueKey — детерминированный issue-key аномалии (§8.3): вид + якорь
// эпизода. Пока эпизод жив, ключ стабилен (повторные обнаружения
// дедуплицируются); после затухания следующий эпизод получает другой якорь —
// и, соответственно, новое событие.
func AnomalyIssueKey(anomaly HealthAnomaly) string {
	switch anomaly.Kind {
	case AnomalyNoProgress:
		// «нет существенного прогресса с момента X»: якорь эпизода — последнее
		// событие существенного прогресса (новый прогресс = новый эпизод).
		return anomaly.Kind + "/" + anomalyAnchor(anomaly)
	case AnomalyRepeatedToolCalls:
		// Отпечаток повторяющегося вызова стабилен в рамках эпизода; растущий
		// список вызовов в ключ не входит.
		return anomaly.Kind + "/" + shortFingerprint(anomaly.Label)
	default:
		// Открытый словарь видов (§8.3): якорь — доказательства, затем ярлык.
		return anomaly.Kind + "/" + anomalyAnchor(anomaly)
	}
}

func anomalyAnchor(anomaly HealthAnomaly) string {
	if len(anomaly.Evidence) > 0 && anomaly.Evidence[0] != "" {
		return anomaly.Evidence[0]
	}
	if anomaly.Label != "" {
		return shortFingerprint(anomaly.Label)
	}
	return "all"
}

// shortFingerprint — короткий детерминированный отпечаток произвольной
// строки (отпечаток вызова может содержать что угодно — в event_id идёт хэш).
func shortFingerprint(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}

// stableEvidence — события-основания, стабильные в рамках эпизода: список
// повторных вызовов растёт со временем, событие упоминает только пороговые
// первые (иначе его содержимое менялось бы между проходами и мирало бы с
// детерминированным id).
func stableEvidence(anomaly HealthAnomaly) []string {
	evidence := append([]string(nil), anomaly.Evidence...)
	sort.Strings(evidence)
	if anomaly.Kind == AnomalyRepeatedToolCalls && len(evidence) > repeatedCallThreshold {
		evidence = evidence[:repeatedCallThreshold]
	}
	return evidence
}

// anomalyDetail — описание аномалии для события (§8.3 «описание»): ярлык
// (отпечаток вызова) несёт отдельное поле label.
func anomalyDetail(anomaly HealthAnomaly) string {
	switch anomaly.Kind {
	case AnomalyNoProgress:
		return "нет существенного прогресса исполнения (отсутствие новых LLM-токенов не считается зависанием)"
	case AnomalyRepeatedToolCalls:
		return "повторяющиеся одинаковые вызовы инструмента"
	default:
		return anomaly.Kind
	}
}

// EmitHealthAnomalies — шаг «эмиссии перехода» (§8.3): считает аномалии по
// журналу (ComputeHealth), сверяет с уже записанными (детерминированные
// event_id + маркеры затухания) и дописывает новые события health.anomaly_
// detected и маркеры resolved. Возвращает дописанные события журнала.
//
// Повторный проход идемпотентен: обнаружение записывается один раз на эпизод
// (читание журнала по ключам), а гонка параллельной эмиссии подавляется
// дедупликацией журнала — ErrConflict значит «событие уже записано».
func EmitHealthAnomalies(ctx context.Context, store observation.Store, project, runID string, events []Event, now time.Time) ([]observation.Event, error) {
	health := ComputeHealth(events, now)
	recorded, err := store.ListObservations(ctx, observation.Filter{
		Project: project,
		Run:     runID,
		Types:   []string{HealthAnomalyDetected, HealthChanged},
	})
	if err != nil {
		return nil, err
	}
	detectedKeys := map[string]bool{} // ключи уже записанных обнаружений
	decayedKeys := map[string]bool{}  // ключи с маркером resolved
	for _, item := range recorded {
		key := dataMapString(item.Data, "issue_key")
		if key == "" {
			key = anomalyKeyFromEventID(item.EventID, runID)
		}
		if key == "" {
			continue
		}
		switch {
		case item.Type == HealthAnomalyDetected:
			detectedKeys[key] = true
		case item.Type == HealthChanged && dataMapBool(item.Data, "resolved"):
			decayedKeys[key] = true
		}
	}

	current := map[string]HealthAnomaly{}
	for _, anomaly := range health.Anomalies {
		key := AnomalyIssueKey(anomaly)
		if _, seen := current[key]; !seen {
			current[key] = anomaly
		}
	}

	byID := map[string]Event{}
	for _, event := range events {
		byID[event.EventID] = event
	}

	emitted := []observation.Event{}
	keys := make([]string, 0, len(current))
	for key := range current {
		keys = append(keys, key)
	}
	sort.Strings(keys) // детерминированный порядок записи
	for _, key := range keys {
		if detectedKeys[key] {
			continue // повторное обнаружение — дедупликация по ключу
		}
		item := anomalyJournalEvent(project, runID, key, current[key], byID, now)
		if err := appendUnlessDuplicate(ctx, store, item); err != nil {
			return emitted, err
		}
		emitted = append(emitted, item)
	}

	// Затухание: аномалия исчезла из актуального набора — фиксируем маркером
	// resolved (health.changed), чтобы счётчики и читатели видели закрытие.
	resolved := make([]string, 0, len(detectedKeys))
	for key := range detectedKeys {
		_, stillOpen := current[key]
		if !stillOpen && !decayedKeys[key] {
			resolved = append(resolved, key)
		}
	}
	sort.Strings(resolved)
	for _, key := range resolved {
		item := anomalyResolvedJournalEvent(project, runID, key, now)
		if err := appendUnlessDuplicate(ctx, store, item); err != nil {
			return emitted, err
		}
		emitted = append(emitted, item)
	}
	return emitted, nil
}

// appendUnlessDuplicate дописывает событие, считая дедупликацию журнала
// (конфликт (source_id,event_id)) штатным подавлением повтора, а не ошибкой.
func appendUnlessDuplicate(ctx context.Context, store observation.Store, item observation.Event) error {
	_, err := store.AppendObservation(ctx, item)
	if errors.Is(err, observation.ErrConflict) {
		return nil
	}
	return err
}

// anomalyJournalEvent — событие health.anomaly_detected в журнале
// наблюдений. event_id детерминирован (health-anomaly/<run>/<issue-key>).
// Видимость производного события — самая узкая из его оснований: restricted-
// доказательства не раскрываются читателям без допуска (§14).
func anomalyJournalEvent(project, runID, key string, anomaly HealthAnomaly, byID map[string]Event, now time.Time) observation.Event {
	evidence := stableEvidence(anomaly)
	visibility := VisibilityUser
	for _, id := range evidence {
		if source, ok := byID[id]; ok {
			visibility = tighterVisibility(visibility, source.Visibility)
		}
	}
	at := anomaly.At
	if at.IsZero() {
		at = now
	}
	data := map[string]any{
		"run_id":      runID,
		"issue_key":   key,
		"kind":        anomaly.Kind,
		"detail":      anomalyDetail(anomaly),
		"evidence":    evidence,
		"detected_at": at.UTC().Format(time.RFC3339Nano),
		// §14: сервер назначает уровень сам, заявление источника не читается.
		"visibility": string(visibility),
	}
	if anomaly.Label != "" {
		data["label"] = anomaly.Label
	}
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    anomalyEventPrefix + runID + "/" + key,
		OccurredAt: at.UTC(),
		Source:     observation.Source{ID: anomalySourceID, Integration: anomalySourceIntegration, Version: "1"},
		Context:    observation.Context{Project: project, Run: runID},
		Type:       HealthAnomalyDetected,
		Data:       data,
	}
}

// anomalyResolvedJournalEvent — маркер затухания аномалии (health.changed с
// resolved=true): держит счётчики Fold и читателей в согласии с актуальным
// набором аномалий. event_id детерминирован — повторные проходы подавляются
// дедупликацией журнала.
func anomalyResolvedJournalEvent(project, runID, key string, now time.Time) observation.Event {
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    anomalyResolvedPrefix + runID + "/" + key,
		OccurredAt: now.UTC(),
		Source:     observation.Source{ID: anomalySourceID, Integration: anomalySourceIntegration, Version: "1"},
		Context:    observation.Context{Project: project, Run: runID},
		Type:       HealthChanged,
		Data: map[string]any{
			"run_id":    runID,
			"issue_key": key,
			"resolved":  true,
			"reason":    anomalyResolvedReason,
		},
	}
}

// anomalyKeyFromEventID — fallback-разбор issue-key из детерминированного
// event_id (для событий без data.issue_key).
func anomalyKeyFromEventID(eventID, runID string) string {
	prefix := anomalyEventPrefix + runID + "/"
	if strings.HasPrefix(eventID, prefix) {
		return strings.TrimPrefix(eventID, prefix)
	}
	return ""
}

func dataMapString(data map[string]any, key string) string {
	value, _ := data[key].(string)
	return value
}

func dataMapBool(data map[string]any, key string) bool {
	value, _ := data[key].(bool)
	return value
}
