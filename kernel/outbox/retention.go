package outbox

// Retention доставленных строк durable outbox
// (docs/uee-execution-control-fixes.md §8.3). Outbox — буфер доставки, а не
// архив: факты событий живут в журнале (observation_events), поэтому
// доставленные строки старше retention-срока удаляются. Недоставленные строки
// не удаляются никогда — они остаются обязательством доставки; карантинные
// (permanently rejected) помечены delivered и подлежат тому же сроку.

import (
	"context"
	"fmt"
	"time"
)

const (
	// sweepDeliveredSQL удаляет одну порцию доставленных строк. PostgreSQL не
	// умеет DELETE ... LIMIT, поэтому порция выбирается по ctid. Критерий —
	// по часам БД (clock_timestamp), чтобы разъехавшиеся приложения не
	// задерживали и не ускоряли очистку.
	sweepDeliveredSQL = `DELETE FROM kernel_event_outbox
	WHERE ctid IN (
		SELECT ctid FROM kernel_event_outbox
		WHERE delivered_at IS NOT NULL AND delivered_at <= now() - $1::interval
		LIMIT $2
	)`
	// sweepDeliveredBatch — порция удаления; индекс по delivered_at (см.
	// migrations/outbox/000020_kernel_event_outbox_retention.up.sql) держит
	// выборку порции индексной.
	sweepDeliveredBatch = 5000
	// retentionIndexSQL — идемпотентная схема retention (запускается из
	// EnsureRetentionSchema, чтобы wiring не требовал новой строки в цепочке
	// миграций main.go).
	retentionIndexSQL = `CREATE INDEX IF NOT EXISTS kernel_event_outbox_delivered_idx
	ON kernel_event_outbox (delivered_at)
	WHERE delivered_at IS NOT NULL`
)

// EnsureRetentionSchema применяет идемпотентные объекты схемы retention
// (тот же SQL, что в миграции 000020). Вызывается из стартового кода свипа
// (cmd/agent-kernel: StartStorageRetentionSweep) — существующие вызовы
// Migrate(ctx, "migrations/outbox/000019_...") продолжают работать без
// изменений.
func (s *Store) EnsureRetentionSchema(ctx context.Context) error {
	if _, err := s.pool.Exec(ctx, retentionIndexSQL); err != nil {
		return fmt.Errorf("outbox retention schema: %w", err)
	}
	return nil
}

// SweepDelivered удаляет доставленные строки старше olderThan порциями и
// возвращает суммарное число удалённых. olderThan <= 0 — ошибка: «удалить
// всё доставленное» не должно получаться неявным значением. Недоставленные
// строки (delivered_at IS NULL) не затрагиваются никогда.
func (s *Store) SweepDelivered(ctx context.Context, olderThan time.Duration, batchSize int) (int64, error) {
	if olderThan <= 0 {
		return 0, fmt.Errorf("outbox retention sweep: olderThan must be positive, got %s", olderThan)
	}
	if batchSize <= 0 {
		batchSize = sweepDeliveredBatch
	}
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		tag, err := s.pool.Exec(ctx, sweepDeliveredSQL, olderThan, batchSize)
		if err != nil {
			return total, fmt.Errorf("outbox retention sweep batch: %w", err)
		}
		deleted := tag.RowsAffected()
		total += deleted
		if deleted == 0 {
			return total, nil
		}
	}
}
