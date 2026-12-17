package outbox

// Retention доставленных строк outbox (docs/uee-execution-control-fixes.md
// §8.3): SQL-контракты свипа без БД — порционность, критерий по delivered_at,
// неприкосновенность недоставленных строк и совпадение миграции с
// идемпотентным EnsureRetentionSchema.

import (
	"os"
	"strings"
	"testing"
)

func TestSweepDeliveredSQLContract(t *testing.T) {
	// Удаление порциями по ctid: DELETE ... LIMIT в PostgreSQL нет, а
	// неограниченный DELETE держал бы блокировки минуточно на больших
	// таблицах.
	if !strings.Contains(sweepDeliveredSQL, "DELETE FROM kernel_event_outbox") ||
		!strings.Contains(sweepDeliveredSQL, "WHERE ctid IN (") ||
		!strings.Contains(sweepDeliveredSQL, "LIMIT $2") {
		t.Fatalf("sweepDeliveredSQL drifted:\n%s", sweepDeliveredSQL)
	}
	// Критерий — только доставленные строки: недоставленные остаются
	// обязательством доставки и не удаляются никогда.
	if !strings.Contains(sweepDeliveredSQL, "delivered_at IS NOT NULL") {
		t.Fatalf("sweep must spare undelivered rows:\n%s", sweepDeliveredSQL)
	}
	if !strings.Contains(sweepDeliveredSQL, "delivered_at <= now() - $1::interval") {
		t.Fatalf("sweep cutoff must live on the database clock:\n%s", sweepDeliveredSQL)
	}
}

// EnsureRetentionSchema и миграция 000020 обязаны создавать один и тот же
// объект: расхождение оставило бы индекс свипа без покрытия на части
// инсталляций.
func TestRetentionIndexMatchesMigration(t *testing.T) {
	raw, err := os.ReadFile("../../migrations/outbox/000020_kernel_event_outbox_retention.up.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	migration := string(raw)
	for _, fragment := range []string{
		"CREATE INDEX IF NOT EXISTS kernel_event_outbox_delivered_idx",
		"ON kernel_event_outbox (delivered_at)",
		"WHERE delivered_at IS NOT NULL",
	} {
		if !strings.Contains(migration, fragment) {
			t.Fatalf("migration misses %q:\n%s", fragment, migration)
		}
		if !strings.Contains(retentionIndexSQL, fragment) {
			t.Fatalf("EnsureRetentionSchema SQL misses %q:\n%s", fragment, retentionIndexSQL)
		}
	}
}
