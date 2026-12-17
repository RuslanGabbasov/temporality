package memory

// Retention и компрессия данных журнала (docs/uee-execution-control-fixes.md
// §8.3): политика возраста/квоты, сохранность фактов при очистке тел,
// маркер payload_evicted, неудаление audit-критичного. Тесты идут на
// in-memory хранилище — без docker и без БД.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
)

func payloadTestEvent(id, eventType string, at time.Time, data map[string]any) observation.Event {
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    id,
		OccurredAt: at,
		Source:     observation.Source{ID: "test", Integration: "test", Version: "1"},
		Context:    observation.Context{Project: "alpha", Run: "run-1"},
		Type:       eventType,
		Data:       data,
	}
}

func largeText(size int) string {
	return strings.Repeat("x", size)
}

// backdateBlobs сдвигает часы тела (created/last_used) в прошлое — часы
// retention идут по последнему использованию тела, а не по occurred_at
// события (дедуплицированное тело живо, пока им пользуются).
func backdateBlobs(t *testing.T, store *Store, at time.Time) {
	t.Helper()
	for _, record := range store.payloadBlobs {
		record.createdAt = at
		record.lastUsedAt = at
	}
}

// Offload: крупные тела уходят из записи события в content-addressed хранилище
// (§8.1), мелкие строки остаются inline; гидратация возвращает текст.
func TestSplitPayloadsOffloadsLargePayloads(t *testing.T) {
	ctx := context.Background()
	store := New()
	event := payloadTestEvent("e1", "tool.completed", time.Now().UTC(), map[string]any{
		"output":  largeText(observation.PayloadInlineLimit+100),
		"tail":    "small tail",
		"diff":    largeText(observation.PayloadInlineLimit),
		"exit":    float64(0),
	})
	inserted, err := store.AppendObservation(ctx, event)
	require.NoError(t, err)
	require.True(t, inserted)

	got, err := store.GetObservation(ctx, "test", "e1")
	require.NoError(t, err)
	require.Equal(t, "small tail", got.Data["tail"], "мелкие строки остаются inline")
	require.Equal(t, float64(0), got.Data["exit"])
	require.Equal(t, largeText(observation.PayloadInlineLimit+100), got.Data["output"], "живое тело гидратируется в исходную строку")
	require.Equal(t, largeText(observation.PayloadInlineLimit), got.Data["diff"])

	// Категории: diff — diff, output — terminal_output.
	ref, ok := observation.ParsePayloadRef(func() any {
		split, _ := observation.SplitPayloads(event)
		return split.Data["diff"]
	}())
	require.True(t, ok)
	require.Equal(t, observation.PayloadCategoryDiff, ref.Category)
	require.Equal(t, observation.ComputePayloadRef([]byte(largeText(observation.PayloadInlineLimit))), ref.Ref)

	// Идемпотентность и дедуп: повторный split уже вынесенного события не
	// создаёт новых blob'ов, а split события с тем же телом даёт ту же ссылку.
	splitAgain, _ := observation.SplitPayloads(event)
	splitTwice, blobsAgain := observation.SplitPayloads(splitAgain)
	require.Equal(t, splitAgain.Data, splitTwice.Data)
	require.Empty(t, blobsAgain, "повторный split не создаёт новых blob'ов")

	event2 := payloadTestEvent("e2", "tool.completed", time.Now().UTC(), map[string]any{
		"diff": largeText(observation.PayloadInlineLimit),
	})
	inserted, err = store.AppendObservation(ctx, event2)
	require.NoError(t, err)
	require.True(t, inserted)
	blobs := 0
	for _, record := range store.payloadBlobs {
		if record.category == observation.PayloadCategoryDiff {
			blobs++
		}
	}
	require.Equal(t, 1, blobs, "одинаковый diff хранится один раз (дедупликация)")
}

// Вытеснение тел по возрасту: факт события остаётся, ссылка становится
// честным маркером payload_evicted (§8.3 — факты не удаляются).
func TestEvictPayloadBlobsKeepsFactsAndMarksEvicted(t *testing.T) {
	ctx := context.Background()
	store := New()
	old := time.Now().UTC().Add(-72 * time.Hour)
	event := payloadTestEvent("e1", "run.started", old, map[string]any{
		"output": largeText(observation.PayloadInlineLimit),
		"phase":  "build",
		"diff":   strings.Repeat("d", observation.PayloadInlineLimit),
	})
	_, err := store.AppendObservation(ctx, event)
	require.NoError(t, err)
	backdateBlobs(t, store, old)

	// Cutoff старше самих тел ничего не трогает (политика возраста).
	n, err := store.EvictPayloadBlobs(ctx, observation.PayloadCategoryTerminalOutput, time.Now().UTC().Add(-7*24*time.Hour))
	require.NoError(t, err)
	require.Zero(t, n)

	evicted, err := store.EvictPayloadBlobs(ctx, observation.PayloadCategoryTerminalOutput, time.Now().UTC().Add(-time.Hour))
	require.NoError(t, err)
	require.Equal(t, int64(1), evicted, "тело вывода вытеснено, diff — нет (другая категория)")

	got, err := store.GetObservation(ctx, "test", "e1")
	require.NoError(t, err, "событие-факт не удаляется")
	require.Equal(t, "run.started", got.Type)
	require.Equal(t, "build", got.Data["phase"], "мелкие поля факта целы")

	marker, ok := observation.ParsePayloadRef(got.Data["output"])
	require.True(t, ok)
	require.True(t, marker.Evicted, "ссылка несёт payload_evicted")
	require.Equal(t, observation.PayloadCategoryTerminalOutput, marker.Category)
	require.Positive(t, marker.Bytes)

	require.Equal(t, strings.Repeat("d", observation.PayloadInlineLimit), got.Data["diff"], "diff своей категорией ещё жив")

	// Повторная доставка того же события после вытеснения — не конфликт:
	// факты-то те же (SameEventFacts игнорирует маркеры).
	inserted, err := store.AppendObservation(ctx, event)
	require.NoError(t, err)
	require.False(t, inserted)
}

// Квота blob-хранилища: старейшие тела уходят первыми, суммарный объём
// удерживается в пределах квоты (§8.3 «лимит объёма»).
func TestEvictOldestPayloadBlobsQuota(t *testing.T) {
	ctx := context.Background()
	store := New()
	for i := 0; i < 3; i++ {
		event := payloadTestEvent("e"+string(rune('a'+i)), "tool.completed", time.Now().UTC(), map[string]any{
			"output": strings.Repeat(string(rune('a'+i)), observation.PayloadInlineLimit),
		})
		_, err := store.AppendObservation(ctx, event)
		require.NoError(t, err)
	}
	// Разные часы использования: старейшее — 'a'-тело, свежайшее — 'c'-тело.
	for _, record := range store.payloadBlobs {
		minutes := 30 - 10*int(record.content[0]-'a')
		record.lastUsedAt = time.Now().UTC().Add(-time.Duration(minutes) * time.Minute)
	}
	total, err := store.PayloadStoreBytes(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(3*observation.PayloadInlineLimit), total)

	evicted, err := store.EvictOldestPayloadBlobs(ctx, observation.PayloadInlineLimit)
	require.NoError(t, err)
	require.Equal(t, int64(2), evicted, "два старейших тела вытеснены ради квоты")
	after, err := store.PayloadStoreBytes(ctx)
	require.NoError(t, err)
	require.LessOrEqual(t, after, int64(observation.PayloadInlineLimit))

	// Самое свежее тело осталось живым.
	got, err := store.GetObservation(ctx, "test", "ec")
	require.NoError(t, err)
	require.Equal(t, strings.Repeat("c", observation.PayloadInlineLimit), got.Data["output"])
}

// Компрессия: старые текстовые тела запаковываются gzip'ом, чтение
// прозрачно (§8.3 «компрессия текстовых хвостов вывода старше N дней»).
func TestCompressPayloadBlobs(t *testing.T) {
	ctx := context.Background()
	store := New()
	old := time.Now().UTC().Add(-72 * time.Hour)
	text := strings.Repeat("log line\n", 500) // хорошо сжимается
	event := payloadTestEvent("e1", "tool.completed", old, map[string]any{"output": text})
	_, err := store.AppendObservation(ctx, event)
	require.NoError(t, err)

	// Свежие тела не трогаются.
	n, err := store.CompressPayloadBlobs(ctx, time.Now().UTC().Add(-time.Hour))
	require.NoError(t, err)
	require.Zero(t, n)

	backdateBlobs(t, store, old)
	n, err = store.CompressPayloadBlobs(ctx, time.Now().UTC().Add(-24*time.Hour))
	require.NoError(t, err)
	require.Equal(t, int64(1), n)

	var record *memoryPayloadBlob
	for _, candidate := range store.payloadBlobs {
		record = candidate
	}
	require.Equal(t, payloadEncodingGzip, record.encoding)
	require.Less(t, record.storedBytes, record.plainBytes, "сжатый размер меньше исходного")

	got, err := store.GetObservation(ctx, "test", "e1")
	require.NoError(t, err)
	require.Equal(t, text, got.Data["output"], "гидратация прозрачно распаковывает тело")
}

// Производные события (LLM-аннотации) удаляются целиком; защищённые факты
// (обязательный аудит, восстановление состояний) не удаляются никогда —
// даже просроченные (§8.3).
func TestDeleteDerivedEventsKeepsProtectedFacts(t *testing.T) {
	ctx := context.Background()
	store := New()
	old := time.Now().UTC().Add(-30 * 24 * time.Hour)
	recent := time.Now().UTC().Add(-time.Hour)
	events := []observation.Event{
		payloadTestEvent("a-old", "annotation.summary", old, map[string]any{"text": "derived"}),
		payloadTestEvent("a-new", "annotation.summary", recent, map[string]any{"text": "derived"}),
		payloadTestEvent("r-old", "run.started", old, nil),
		payloadTestEvent("m-old", "mandate.authorized", old, nil),
		payloadTestEvent("c-old", "custom.integration", old, nil),
	}
	for _, event := range events {
		_, err := store.AppendObservation(ctx, event)
		require.NoError(t, err)
	}

	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	deleted, err := store.DeleteDerivedEvents(ctx, []string{"annotation."}, cutoff, 100)
	require.NoError(t, err)
	require.Equal(t, int64(1), deleted, "удалена только просроченная аннотация")

	// Срок фактов задан явно: незащищённые просроченные удаляются,
	// защищённые — никогда.
	deleted, err = store.DeleteExpiredFacts(ctx, cutoff, 100)
	require.NoError(t, err)
	require.Equal(t, int64(1), deleted, "удалён только незащищённый custom.integration")

	_, err = store.GetObservation(ctx, "test", "r-old")
	require.NoError(t, err, "run.started — аудит-критичный факт, не удалён")
	_, err = store.GetObservation(ctx, "test", "m-old")
	require.NoError(t, err, "mandate.authorized — аудит-критичный факт, не удалён")
	_, err = store.GetObservation(ctx, "test", "a-new")
	require.NoError(t, err, "свежая аннотация ещё в сроке")
	_, err = store.GetObservation(ctx, "test", "a-old")
	require.ErrorIs(t, err, observation.ErrNotFound, "просроченная аннотация удалена")
}

// Защищённый тип нельзя удалить даже «производным» удалением: набор
// защищённых префиксов перекрывает настройку производных.
func TestProtectedTypesNeverDeletedEvenIfDerived(t *testing.T) {
	ctx := context.Background()
	store := New()
	old := time.Now().UTC().Add(-30 * 24 * time.Hour)
	_, err := store.AppendObservation(ctx, payloadTestEvent("r1", "run.completed", old, nil))
	require.NoError(t, err)
	deleted, err := store.DeleteDerivedEvents(ctx, []string{"run.", "annotation."}, time.Now().UTC(), 100)
	require.NoError(t, err)
	require.Zero(t, deleted, "run.* не удаляется даже при совпадении с derived-префиксом")
	_, err = store.GetObservation(ctx, "test", "r1")
	require.NoError(t, err)
}

// Удаление проекта (§8.3): данные проекта уходят вместе с осиротевшими
// телами, но аудит-критичные факты остаются; ссылки событий (включая
// evidence-ссылки на артефакты) не переписываются — dangling остаётся честным.
func TestPurgeProjectDataKeepsAuditFactsAndHonestDangling(t *testing.T) {
	ctx := context.Background()
	store := New()
	now := time.Now().UTC()
	keep := payloadTestEvent("keep-run", "run.completed", now, map[string]any{"output": largeText(observation.PayloadInlineLimit)})
	keep.Evidence = []observation.Evidence{{Ref: "artifact://gone-artifact", Type: "artifact"}}
	drop := payloadTestEvent("drop-ann", "annotation.summary", now, map[string]any{"output": strings.Repeat("y", observation.PayloadInlineLimit)})
	other := payloadTestEvent("other-run", "run.completed", now, nil)
	other.Context.Project = "beta"
	for _, event := range []observation.Event{keep, drop, other} {
		_, err := store.AppendObservation(ctx, event)
		require.NoError(t, err)
	}

	deletedEvents, deletedBlobs, err := store.PurgeProjectData(ctx, "alpha", true)
	require.NoError(t, err)
	require.Equal(t, int64(1), deletedEvents, "удалена только незащищённая часть проекта")
	require.Equal(t, int64(1), deletedBlobs, "тело удалённого события осиротело и вытеснено")

	got, err := store.GetObservation(ctx, "test", "keep-run")
	require.NoError(t, err, "аудит-критичный факт проекта остаётся")
	require.Equal(t, []observation.Evidence{{Ref: "artifact://gone-artifact", Type: "artifact"}}, got.Evidence,
		"evidence-ссылки не переписываются: удалённый артефакт остаётся честной dangling-ссылкой")
	require.Equal(t, largeText(observation.PayloadInlineLimit), got.Data["output"], "тело живого факта не тронуто")

	_, err = store.GetObservation(ctx, "test", "drop-ann")
	require.ErrorIs(t, err, observation.ErrNotFound)

	gotOther, err := store.GetObservation(ctx, "test", "other-run")
	require.NoError(t, err, "другие проекты не затронуты")
	require.Equal(t, "beta", gotOther.Context.Project)

	// Полный purge (keepAuditFacts=false) удаляет всё, кроме чужих проектов.
	deletedEvents, _, err = store.PurgeProjectData(ctx, "alpha", false)
	require.NoError(t, err)
	require.Equal(t, int64(1), deletedEvents)
	_, err = store.GetObservation(ctx, "test", "keep-run")
	require.ErrorIs(t, err, observation.ErrNotFound)
}

// Идемпотентная повторная доставка вытесненного события не конфликтует
// (SameEventFacts нормализует маркеры), а отличающееся содержимое —
// конфликтует.
func TestSameEventFactsIgnoresEvictionMarkers(t *testing.T) {
	base := payloadTestEvent("e1", "tool.completed", time.Now().UTC(), map[string]any{"output": largeText(observation.PayloadInlineLimit)})
	split, _ := observation.SplitPayloads(base)
	evictedForm := split
	evictedForm.Data = map[string]any{"output": observation.PayloadRefValue(observation.PayloadRef{
		Ref: observation.ComputePayloadRef([]byte(largeText(observation.PayloadInlineLimit))),
		Bytes: observation.PayloadInlineLimit, Category: observation.PayloadCategoryTerminalOutput, Evicted: true,
	})}
	require.True(t, observation.SameEventFacts(split, evictedForm))

	changed := base
	changed.Data = map[string]any{"output": largeText(observation.PayloadInlineLimit) + "y"}
	require.False(t, observation.SameEventFacts(base, changed))
}
