package memory

// Retention и компрессия payload-хранилища in-memory хранилища событий
// (docs/uee-execution-control-fixes.md §8.3): зеркало postgres-поверхности
// (observation.PayloadStore / observation.EventRetentionStore) для тестов и
// single-binary развёртываний. Ключевой инвариант общий для обоих
// хранилищ: свип удаляет только крупные тела и производные события — факты
// событий, от которых зависят обязательный аудит или восстановление
// состояний, остаются (защищённые типы — observation.IsProtectedEventType).

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"sort"
	"time"

	"github.com/temporality-project/temporality/observation"
)

const (
	payloadEncodingIdentity = "identity"
	payloadEncodingGzip     = "gzip"
	// payloadCompressMinBytes — компрессия тел мельче порога не окупает CPU.
	payloadCompressMinBytes = 1024
)

// hydrateEventLocked восстанавливает тела события из blob-хранилища (вызов
// под блокировкой): живое тело → строка, отсутствующее/вытесненное → маркер
// payload_evicted.
func (s *Store) hydrateEventLocked(event observation.Event) observation.Event {
	hydrated, err := observation.HydratePayloads(event, func(refs []string) (map[string][]byte, error) {
		out := make(map[string][]byte, len(refs))
		for _, ref := range refs {
			record := s.payloadBlobs[ref]
			if record == nil || record.evictedAt != nil || record.content == nil {
				continue
			}
			content, err := decodePayloadContent(record)
			if err != nil {
				continue // повреждённое тело честно выглядит как вытесненное
			}
			out[ref] = content
		}
		return out, nil
	})
	if err != nil {
		return event
	}
	return hydrated
}

// decodePayloadContent распаковывает тело по его кодировке.
func decodePayloadContent(record *memoryPayloadBlob) ([]byte, error) {
	if record.encoding != payloadEncodingGzip {
		return record.content, nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(record.content))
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

// alivePayloadRecords — живые тела, отсортированные по last_used_at
// (старейшие первыми — порядок вытеснения при квоте).
func (s *Store) alivePayloadRecords() []*memoryPayloadBlob {
	out := make([]*memoryPayloadBlob, 0, len(s.payloadBlobs))
	for _, record := range s.payloadBlobs {
		if record.evictedAt == nil && record.content != nil {
			out = append(out, record)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].lastUsedAt.Before(out[j].lastUsedAt) })
	return out
}

// CompressPayloadBlobs запаковывает gzip'ом живые тела старше cutoff (§8.3
// «компрессия»): текстовые хвосты вывода хранятся сжатыми, чтение прозрачно.
func (s *Store) CompressPayloadBlobs(_ context.Context, olderThan time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var compressed int64
	for _, record := range s.payloadBlobs {
		if record.evictedAt != nil || record.content == nil || record.encoding != payloadEncodingIdentity ||
			!record.lastUsedAt.Before(olderThan) || record.plainBytes < payloadCompressMinBytes {
			continue
		}
		if packed, ok := gzipPayload(record.content); ok {
			record.content = packed
			record.encoding = payloadEncodingGzip
			record.storedBytes = int64(len(packed))
			compressed++
		}
	}
	return compressed, nil
}

// EvictPayloadBlobs вытесняет тела категории старше cutoff: событие остаётся,
// его ссылка становится payload_evicted (факты не удаляются — §8.3).
func (s *Store) EvictPayloadBlobs(_ context.Context, category string, olderThan time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var evicted int64
	now := time.Now().UTC()
	for _, record := range s.payloadBlobs {
		if record.evictedAt != nil || record.content == nil || record.category != category ||
			!record.lastUsedAt.Before(olderThan) {
			continue
		}
		record.content = nil
		record.storedBytes = 0
		record.evictedAt = &now
		evicted++
	}
	return evicted, nil
}

// EvictOldestPayloadBlobs вытесняет старейшие живые тела, пока суммарный
// объём не станет ≤ maxBytes (квота §8.3).
func (s *Store) EvictOldestPayloadBlobs(_ context.Context, maxBytes int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var total int64
	for _, record := range s.payloadBlobs {
		if record.evictedAt == nil && record.content != nil {
			total += record.storedBytes
		}
	}
	if total <= maxBytes {
		return 0, nil
	}
	var evicted int64
	now := time.Now().UTC()
	for _, record := range s.alivePayloadRecords() {
		if total <= maxBytes {
			break
		}
		total -= record.storedBytes
		record.content = nil
		record.storedBytes = 0
		record.evictedAt = &now
		evicted++
	}
	return evicted, nil
}

// GCPayloadBlobs вытесняет осиротевшие тела: на них не ссылается ни одно
// хранимое событие (после purge/удаления строк — §8.3 «поведение при удалении
// проекта или тенанта»).
func (s *Store) GCPayloadBlobs(_ context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var evicted int64
	now := time.Now().UTC()
	for ref, record := range s.payloadBlobs {
		if record.evictedAt != nil || record.content == nil || len(s.payloadRefs[ref]) > 0 {
			continue
		}
		record.content = nil
		record.storedBytes = 0
		record.evictedAt = &now
		evicted++
	}
	return evicted, nil
}

// PayloadStoreBytes — текущий объём живых тел.
func (s *Store) PayloadStoreBytes(_ context.Context) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var total int64
	for _, record := range s.payloadBlobs {
		if record.evictedAt == nil && record.content != nil {
			total += record.storedBytes
		}
	}
	return total, nil
}

// deleteMatchingEvents удаляет события по предикату (под блокировкой) и
// чистит их ссылки на тела. Возвращает число удалённых.
func (s *Store) deleteMatchingEvents(match func(observation.Event) bool) int64 {
	keys := make([]string, 0, len(s.observationEvents))
	for key, event := range s.observationEvents {
		if match(event) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var deleted int64
	for _, key := range keys {
		event := s.observationEvents[key]
		delete(s.observationEvents, key)
		eventKey := observationKey(event.Source.ID, event.EventID)
		for ref, refs := range s.payloadRefs {
			if refs[eventKey] {
				delete(refs, eventKey)
				if len(refs) == 0 {
					delete(s.payloadRefs, ref)
				}
			}
		}
		deleted++
	}
	return deleted
}

// DeleteDerivedEvents удаляет производные события (LLM-аннотации) старше
// cutoff. Защищённые факты не удаляются даже при совпадении префиксов.
// batchSize — параметр совместимости с postgres-поверхностью (порционность
// удаления); in-memory удаление атомарно.
func (s *Store) DeleteDerivedEvents(_ context.Context, derivedPrefixes []string, olderThan time.Time, batchSize int) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deleteMatchingEvents(func(event observation.Event) bool {
		return observation.IsDerivedEventType(event.Type, derivedPrefixes) && event.OccurredAt.Before(olderThan)
	}), nil
}

// DeleteExpiredFacts удаляет незащищённые события старше cutoff (только при
// явно заданном сроке фактов). Защищённые типы не удаляются никогда.
func (s *Store) DeleteExpiredFacts(_ context.Context, olderThan time.Time, batchSize int) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deleteMatchingEvents(func(event observation.Event) bool {
		return !observation.IsProtectedEventType(event.Type) && event.OccurredAt.Before(olderThan)
	}), nil
}

// PurgeProjectData — явное удаление данных проекта (удаление проекта или
// тенанта). При keepAuditFacts защищённые события остаются до истечения их
// compliance-срока (обязательный аудит переживает проект — §8.3), остальное
// удаляется вместе с осиротевшими телами.
func (s *Store) PurgeProjectData(ctx context.Context, project string, keepAuditFacts bool) (int64, int64, error) {
	s.mu.Lock()
	deleted := s.deleteMatchingEvents(func(event observation.Event) bool {
		if event.Context.Project != project {
			return false
		}
		return !keepAuditFacts || !observation.IsProtectedEventType(event.Type)
	})
	s.mu.Unlock()
	blobs, err := s.GCPayloadBlobs(ctx)
	if err != nil {
		return deleted, blobs, err
	}
	return deleted, blobs, nil
}

// Проверка на этапе компиляции, что поверхность retention реализована.
var (
	_ observation.PayloadStore        = (*Store)(nil)
	_ observation.EventRetentionStore = (*Store)(nil)
)
