package postgres

// Retention-слой (docs/uee-execution-control-fixes.md §8.1, §8.3): проверки
// SQL-контрактов без БД — схема blob-хранилища, идемпотентность миграции,
// безопасный предикат «соответствие префиксам» (без LIKE ANY — в PostgreSQL
// LIKE не является оператором ANY-конструкции). Поведение на живой БД
// (append-only триггер, GUC, вытеснение) — в *_live_test.go.

import (
	"strings"
	"testing"
)

func TestObservationEventBlobsMigration(t *testing.T) {
	sql := observationEventBlobsSchema
	if strings.TrimSpace(sql) == "" {
		t.Fatal("blob migration must not be empty")
	}
	for _, fragment := range []string{
		"CREATE TABLE IF NOT EXISTS observation_event_blobs",
		"ref TEXT PRIMARY KEY",
		"category TEXT NOT NULL",
		"encoding TEXT NOT NULL",
		"content BYTEA",
		"evicted_at TIMESTAMPTZ",
		"last_used_at TIMESTAMPTZ",
		"CREATE TABLE IF NOT EXISTS observation_event_blob_refs",
		"PRIMARY KEY (ref, source_id, event_id)",
		"CREATE INDEX IF NOT EXISTS observation_event_blobs_alive_idx",
		"CREATE INDEX IF NOT EXISTS observation_event_blob_refs_event_idx",
	} {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("blob migration misses %q:\n%s", fragment, sql)
		}
	}
}

// Схема blob-хранилища применяется на каждом старте после базовой цепочки —
// смещение порядка сломало бы триггерную ретеншн-миграцию.
func TestBlobSchemaInJournalMigrations(t *testing.T) {
	found := false
	for i, migration := range journalMigrations {
		if migration == observationEventBlobsSchema {
			found = true
			if i != len(journalMigrations)-1 {
				t.Fatalf("blob schema at %d, want last of %d", i, len(journalMigrations))
			}
		}
	}
	if !found {
		t.Fatal("observationEventBlobsSchema missing from journalMigrations")
	}
}

// Предикат префиксов обязан быть разборимым на любой версии PostgreSQL:
// LIKE ANY(...) не разбирается (LIKE не оператор), используется EXISTS +
// unnest. Слом этой формы = 500 на каждом listing'е.
func TestLikeAnyPredicateForm(t *testing.T) {
	got := likeAny("type", "$1")
	want := `EXISTS (SELECT 1 FROM unnest($1::text[]) AS p WHERE type LIKE p)`
	if got != want {
		t.Fatalf("likeAny drifted:\n got: %s\nwant: %s", got, want)
	}
}

// Классификация защищённых типов определяет, что свип не имеет права
// удалить: префиксы фактов аудита/восстановления должны остаться полными.
func TestProtectedPrefixCoverage(t *testing.T) {
	for _, prefix := range []string{"run.", "mandate.", "execution.", "audit.", "knowledge.", "storage."} {
		found := false
		for _, have := range protectedTypePattern() {
			if have == prefix+"%" {
				found = true
			}
		}
		if !found {
			t.Fatalf("protected prefix %q missing from %v", prefix, protectedTypePattern())
		}
	}
}
