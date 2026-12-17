package postgres

// Retention и компрессия данных журнала (docs/uee-execution-control-fixes.md
// §8.1, §8.3). Разделение уровней хранения:
//
//   - факты исполнения — строки observation_events (append-only, неизменяемы);
//   - производные данные (LLM-аннотации) — те же строки, но удаляемые целиком;
//   - крупные тела (stdout/stderr/diff/содержимое артефактов) —
//     observation_event_blobs (content-addressed, дедупликация по sha256,
//     gzip-компрессия старых тел, вытеснение по TTL/квоте);
//   - ссылки — payload_ref в data события; вытесненное тело честно
//     отображается маркером payload_evicted (факт события остаётся).
//
// Неприкосновенное: события-факты, от которых зависят обязательный аудит или
// восстановление состояний (observation.IsProtectedEventType), не удаляются
// целиком никогда; свип меняет только тела. Audit Log (access_audit_log)
// живёт в отдельном хранилище и свипом не затрагивается вовсе.

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"fmt"
	"io"
	"time"

	"github.com/temporality-project/temporality/observation"
)

//go:embed migrations/observation_event_blobs.up.sql
var observationEventBlobsSchema string

const (
	payloadEncodingIdentity = "identity"
	payloadEncodingGzip     = "gzip"
	// payloadCompressMinBytes — компрессия тел мельше порога не окупает CPU.
	payloadCompressMinBytes = 1024
	// payloadOpsBatch — порция строк для операций с blob-хранилищем.
	payloadOpsBatch = 500
	// eventDeleteBatch — порция событий для построчного удаления.
	eventDeleteBatch = 500
)

// prepareObservationEvent чистит NUL-байты и выносит крупные payload в
// blob'и: encodeObservationEvent и идемпотентное сравнение используют одну
// подготовку, чтобы запись и проверка конфликта не разъезжались.
func prepareObservationEvent(event observation.Event) (observation.Event, []observation.Blob) {
	event = observation.ScrubNULEvent(event)
	return observation.SplitPayloads(event)
}

// persistPayloadBlobs сохраняет тела и ссылки события. Тело с уже
// вытесненным ref воскрешает содержимое: событие принесло те же байты — тело
// снова доступно (и его старым событиям тоже). Ссылки пишутся до события:
// осиротевшая ссылка безопасна (GC подчистит), а ссылка на отсутствующее
// тело — нет.
func (s *Store) persistPayloadBlobs(ctx context.Context, event observation.Event, blobs []observation.Blob) error {
	for _, blob := range blobs {
		_, err := s.pool.Exec(ctx, `INSERT INTO observation_event_blobs
			(ref, category, encoding, content, plain_bytes, stored_bytes, created_at, last_used_at, evicted_at)
			VALUES ($1, $2, $3, $4, $5, $5, clock_timestamp(), clock_timestamp(), NULL)
			ON CONFLICT (ref) DO UPDATE SET
				encoding = EXCLUDED.encoding,
				content = EXCLUDED.content,
				plain_bytes = EXCLUDED.plain_bytes,
				stored_bytes = EXCLUDED.stored_bytes,
				last_used_at = clock_timestamp(),
				evicted_at = NULL`,
			blob.Ref, blob.Category, payloadEncodingIdentity, blob.Content, len(blob.Content))
		if err != nil {
			return fmt.Errorf("persist payload blob: %w", err)
		}
		_, err = s.pool.Exec(ctx, `INSERT INTO observation_event_blob_refs (ref, source_id, event_id)
			VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			blob.Ref, event.Source.ID, event.EventID)
		if err != nil {
			return fmt.Errorf("persist payload ref: %w", err)
		}
	}
	return nil
}

// resolvePayloadBlobs возвращает живые тела ссылок (одна выборка на страницу
// событий); отсутствующие и вытесненные в map не попадают — гидратация
// превратит их в payload_evicted.
func (s *Store) resolvePayloadBlobs(ctx context.Context, refs []string) (map[string][]byte, error) {
	if len(refs) == 0 {
		return map[string][]byte{}, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT ref, content, encoding FROM observation_event_blobs
		WHERE ref = ANY($1) AND evicted_at IS NULL`, refs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]byte, len(refs))
	for rows.Next() {
		var ref, encoding string
		var content []byte
		if err := rows.Scan(&ref, &content, &encoding); err != nil {
			return nil, err
		}
		if content == nil {
			continue
		}
		decoded, err := decodePayloadContent(content, encoding)
		if err != nil {
			continue // повреждённое тело честно выглядит как вытесненное
		}
		out[ref] = decoded
	}
	return out, rows.Err()
}

// decodePayloadContent распаковывает тело по его кодировке.
func decodePayloadContent(content []byte, encoding string) ([]byte, error) {
	if encoding != payloadEncodingGzip {
		return content, nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(content))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}

// gzipPayload запаковывает тело; false — запаковка не даёт выгоды.
func gzipPayload(content []byte) ([]byte, bool) {
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write(content); err != nil {
		return nil, false
	}
	if err := writer.Close(); err != nil {
		return nil, false
	}
	if buffer.Len() >= len(content) {
		return nil, false
	}
	return buffer.Bytes(), true
}

// hydrateObservationEvents восстанавливает тела payload страницы событий:
// живые ссылки снова становятся строками, вытесненные — маркерами
// payload_evicted. Проекционные чтения (ProjectionEvents, HealthEvents)
// гидратации не получают: им нужны факты, а не тела.
func (s *Store) hydrateObservationEvents(ctx context.Context, events []observation.Event) error {
	return observation.HydrateEvents(events, func(refs []string) (map[string][]byte, error) {
		return s.resolvePayloadBlobs(ctx, refs)
	})
}

// CompressPayloadBlobs запаковывает gzip'ом живые тела старше cutoff (§8.3:
// «компрессия крупных payload (gzip текстовых хвостов вывода старше N дней)»).
// Обход по курсору ref: тела, которые не сжимаются с выгодой, просто
// пропускаются и не пересматриваются в этом проходе.
func (s *Store) CompressPayloadBlobs(ctx context.Context, olderThan time.Time) (int64, error) {
	var compressed int64
	lastRef := ""
	for {
		rows, err := s.pool.Query(ctx, `SELECT ref, content FROM observation_event_blobs
			WHERE evicted_at IS NULL AND encoding = $1 AND plain_bytes >= $2 AND last_used_at < $3 AND ref > $4
			ORDER BY ref LIMIT `+argPlaceholder(5),
			payloadEncodingIdentity, payloadCompressMinBytes, olderThan, lastRef, payloadOpsBatch)
		if err != nil {
			return compressed, err
		}
		type compressCandidate struct {
			ref     string
			content []byte
		}
		var batch []compressCandidate
		for rows.Next() {
			var item compressCandidate
			if err := rows.Scan(&item.ref, &item.content); err != nil {
				rows.Close()
				return compressed, err
			}
			batch = append(batch, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return compressed, err
		}
		rows.Close()
		if len(batch) == 0 {
			return compressed, nil
		}
		lastRef = batch[len(batch)-1].ref
		for _, item := range batch {
			packed, ok := gzipPayload(item.content)
			if !ok {
				continue // не сжимается — остаётся в identity
			}
			if _, err := s.pool.Exec(ctx, `UPDATE observation_event_blobs
				SET content = $2, encoding = $3, stored_bytes = $4 WHERE ref = $1`,
				item.ref, packed, payloadEncodingGzip, len(packed)); err != nil {
				return compressed, err
			}
			compressed++
		}
		if len(batch) < payloadOpsBatch {
			return compressed, nil
		}
	}
}

// evictPayloadBatch вытесняет одну порцию тел по произвольному предикату
// (категория+возраст, квота, orphan): тело стирается, факт события не
// трогается. Возвращает число вытесненных.
func (s *Store) evictPayloadBatch(ctx context.Context, selectSQL string, args ...any) (int64, error) {
	tag, err := s.pool.Exec(ctx, `WITH victim AS (`+selectSQL+`)
		UPDATE observation_event_blobs b SET content = NULL, stored_bytes = 0, evicted_at = clock_timestamp()
		FROM victim WHERE b.ref = victim.ref`, args...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// EvictPayloadBlobs вытесняет тела категории старше cutoff: события с
// этими телами остаются, их ссылки становятся payload_evicted (§8.3).
func (s *Store) EvictPayloadBlobs(ctx context.Context, category string, olderThan time.Time) (int64, error) {
	var total int64
	for {
		n, err := s.evictPayloadBatch(ctx,
			`SELECT ref FROM observation_event_blobs
			 WHERE evicted_at IS NULL AND category = $1 AND last_used_at < $2
			 LIMIT `+argPlaceholder(3), category, olderThan, payloadOpsBatch)
		if err != nil {
			return total, err
		}
		total += n
		if n < payloadOpsBatch {
			return total, nil
		}
	}
}

// EvictOldestPayloadBlobs вытесняет старейшие живые тела, пока суммарный
// объём не станет ≤ maxBytes (квота §8.3).
func (s *Store) EvictOldestPayloadBlobs(ctx context.Context, maxBytes int64) (int64, error) {
	total, err := s.PayloadStoreBytes(ctx)
	if err != nil {
		return 0, err
	}
	var evicted int64
	for total > maxBytes {
		n, err := s.evictPayloadBatch(ctx,
			`SELECT ref FROM observation_event_blobs
			 WHERE evicted_at IS NULL ORDER BY last_used_at LIMIT `+argPlaceholder(1), payloadOpsBatch)
		if err != nil {
			return evicted, err
		}
		if n == 0 {
			return evicted, nil
		}
		evicted += n
		total, err = s.PayloadStoreBytes(ctx)
		if err != nil {
			return evicted, err
		}
	}
	return evicted, nil
}

// GCPayloadBlobs вытесняет осиротевшие тела: на них не ссылается ни одно
// хранимое событие (после purge проекта или построчного удаления — §8.3
// «поведение при удалении проекта или тенанта»).
func (s *Store) GCPayloadBlobs(ctx context.Context) (int64, error) {
	var total int64
	for {
		n, err := s.evictPayloadBatch(ctx,
			`SELECT ref FROM observation_event_blobs b
			 WHERE b.evicted_at IS NULL
			   AND NOT EXISTS (SELECT 1 FROM observation_event_blob_refs r WHERE r.ref = b.ref)
			 LIMIT `+argPlaceholder(1), payloadOpsBatch)
		if err != nil {
			return total, err
		}
		total += n
		if n < payloadOpsBatch {
			return total, nil
		}
	}
}

// PayloadStoreBytes — текущий объём живых тел.
func (s *Store) PayloadStoreBytes(ctx context.Context) (int64, error) {
	var total int64
	err := s.pool.QueryRow(ctx,
		`SELECT COALESCE(SUM(stored_bytes), 0) FROM observation_event_blobs WHERE evicted_at IS NULL`).Scan(&total)
	return total, err
}

// deleteEventBatch удаляет события по SQL-предикату порциями, снимая на
// время DELETE запрет append-only-триггера (тот же GUC-протокол, что у
// RetentionSweep) и вычищая ссылки на тела. DELETE по составному ключу —
// предикат выбирает (source_id, event_id) порциями.
func (s *Store) deleteEventBatch(ctx context.Context, predicate string, args []any, batchSize int) (int64, error) {
	if batchSize <= 0 {
		batchSize = eventDeleteBatch
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	// RESET выполняется на переживающем отмену контексте: соединение не должно
	// вернуться в пул с поднятым запретом (иначе дыра в append-only).
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), retentionSweepResetSQL)
		conn.Release()
	}()
	if _, err := conn.Exec(ctx, retentionSweepSetSQL); err != nil {
		return 0, fmt.Errorf("enable %s: %w", retentionSweepGUC, err)
	}
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		rows, err := conn.Query(ctx, `SELECT source_id, event_id FROM observation_events
			WHERE `+predicate+` LIMIT `+argPlaceholder(len(args)+1), append(args, batchSize)...)
		if err != nil {
			return total, err
		}
		var sourceIDs, eventIDs []string
		for rows.Next() {
			var sourceID, eventID string
			if err := rows.Scan(&sourceID, &eventID); err != nil {
				rows.Close()
				return total, err
			}
			sourceIDs = append(sourceIDs, sourceID)
			eventIDs = append(eventIDs, eventID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return total, err
		}
		rows.Close()
		if len(sourceIDs) == 0 {
			return total, nil
		}
		if _, err := conn.Exec(ctx, `DELETE FROM observation_event_blob_refs
			WHERE (source_id, event_id) IN (SELECT * FROM unnest($1::text[], $2::text[]))`,
			sourceIDs, eventIDs); err != nil {
			return total, err
		}
		tag, err := conn.Exec(ctx, `DELETE FROM observation_events
			WHERE (source_id, event_id) IN (SELECT * FROM unnest($1::text[], $2::text[]))`,
			sourceIDs, eventIDs)
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
		if len(sourceIDs) < batchSize {
			return total, nil
		}
	}
}

// protectedTypePattern — SQL-маски защищённых фактов (префикс + '%').
func protectedTypePattern() []string {
	patterns := make([]string, 0, len(observation.ProtectedEventPrefixes))
	for _, prefix := range observation.ProtectedEventPrefixes {
		patterns = append(patterns, prefix+"%")
	}
	return patterns
}

// likeAny — предикат «type соответствует одному из шаблонов» без синтаксиса
// LIKE ANY (в PostgreSQL LIKE не является оператором ANY-конструкции);
// unnest-подзапрос гарантирует разбор на любой версии.
func likeAny(column, arg string) string {
	return `EXISTS (SELECT 1 FROM unnest(` + arg + `::text[]) AS p WHERE ` + column + ` LIKE p)`
}

// DeleteDerivedEvents удаляет производные события (LLM-аннотации) старше
// cutoff; защищённые факты не удаляются даже при совпадении префиксов.
func (s *Store) DeleteDerivedEvents(ctx context.Context, derivedPrefixes []string, olderThan time.Time, batchSize int) (int64, error) {
	patterns := make([]string, 0, len(derivedPrefixes))
	for _, prefix := range derivedPrefixes {
		if prefix != "" {
			patterns = append(patterns, prefix+"%")
		}
	}
	if len(patterns) == 0 {
		return 0, nil
	}
	return s.deleteEventBatch(ctx,
		likeAny("type", "$1")+` AND NOT `+likeAny("type", "$2")+` AND occurred_at <= $3`,
		[]any{patterns, protectedTypePattern(), olderThan}, batchSize)
}

// DeleteExpiredFacts удаляет незащищённые события старше cutoff (вызывается
// только при явно заданном сроке фактов). Защищённые типы не удаляются
// никогда — обязательный аудит и восстановление состояний зависят от них.
func (s *Store) DeleteExpiredFacts(ctx context.Context, olderThan time.Time, batchSize int) (int64, error) {
	return s.deleteEventBatch(ctx,
		`NOT `+likeAny("type", "$1")+` AND occurred_at <= $2`,
		[]any{protectedTypePattern(), olderThan}, batchSize)
}

// PurgeProjectData — явное удаление данных проекта (удаление проекта или
// тенанта). При keepAuditFacts защищённые события остаются до истечения их
// compliance-срока (обязательный аудит переживает проект — §8.3); остальное
// удаляется вместе с осиротевшими телами.
func (s *Store) PurgeProjectData(ctx context.Context, project string, keepAuditFacts bool) (int64, int64, error) {
	predicate := `project_id = $1`
	args := []any{project}
	if keepAuditFacts {
		predicate = `project_id = $1 AND NOT ` + likeAny("type", "$2")
		args = append(args, protectedTypePattern())
	}
	deleted, err := s.deleteEventBatch(ctx, predicate, args, eventDeleteBatch)
	if err != nil {
		return deleted, 0, err
	}
	blobs, err := s.GCPayloadBlobs(ctx)
	return deleted, blobs, err
}

// Проверка на этапе компиляции, что поверхность retention реализована.
var (
	_ observation.PayloadStore        = (*Store)(nil)
	_ observation.EventRetentionStore = (*Store)(nil)
)
