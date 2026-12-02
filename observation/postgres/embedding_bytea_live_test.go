package postgres

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// Live-database validation of the knowledge-embedding bytea migration: the
// legacy JSONB schema goes in with real float arrays, the boot chain converts
// it in place, the vectors come out bit-exact through the runtime listing, a
// corrupt legacy row is dropped for the kernel to re-embed, and the second
// boot is a no-op. Skipped unless TEMPORALITY_TEST_DATABASE_URL points at one
// (same contract as TestRedactRepairMigrationLive) — the test rebuilds the
// table, so it must only run against a disposable database.
func TestKnowledgeEmbeddingByteaMigrationLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	store, err := Open(ctx, dsn)
	require.NoError(t, err)
	defer store.Close()

	columnType := func() string {
		t.Helper()
		var typ string
		require.NoError(t, store.pool.QueryRow(ctx, `SELECT atttypid::regtype::text
			FROM pg_attribute
			WHERE attrelid = 'observation_knowledge_embedding'::regclass
			  AND attname = 'embedding' AND NOT attisdropped`).Scan(&typ))
		return typ
	}

	// Rebuild the table in its pre-bytea shape (the migration files hardcode
	// the name, so a private schema is not an option — same as the
	// redact-repair live test).
	_, err = store.pool.Exec(ctx, `DROP TABLE observation_knowledge_embedding CASCADE`)
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, `CREATE TABLE observation_knowledge_embedding (
		knowledge_id TEXT NOT NULL,
		model        TEXT NOT NULL,
		dim          INT  NOT NULL,
		embedding    JSONB NOT NULL,
		updated_at   TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
		PRIMARY KEY (knowledge_id, model)
	)`)
	require.NoError(t, err)

	legacy := map[string][]float32{
		"k-1": {0.1, -2.5, 3.25, 1e-8, float32(math.Pi), 1, -1, 0},
		"k-2": {1, 0, 0, 0, 0, 0, 0, 0},
		"k-3": {0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5, 0.5},
	}
	insert := func(id, model string, dim int, embedding string) {
		t.Helper()
		_, err := store.pool.Exec(ctx, `INSERT INTO observation_knowledge_embedding
			(knowledge_id, model, dim, embedding) VALUES ($1, $2, $3, $4::jsonb)`,
			id, model, dim, embedding)
		require.NoError(t, err)
	}
	for id, vector := range legacy {
		legacyJSON, err := json.Marshal(vector)
		require.NoError(t, err)
		insert(id, "e5-small", len(vector), string(legacyJSON))
	}
	// A row whose stored array does not match its dim: the migration must not
	// fail on it, and must not carry it into the new column.
	insert("k-corrupt", "e5-small", 8, `[1, 2, 3]`)

	require.Equal(t, "jsonb", columnType())
	require.NoError(t, store.Migrate(ctx)) // boot one: the conversion runs

	require.Equal(t, "bytea", columnType())
	var notNull bool
	require.NoError(t, store.pool.QueryRow(ctx, `SELECT attnotnull FROM pg_attribute
		WHERE attrelid = 'observation_knowledge_embedding'::regclass
		  AND attname = 'embedding' AND NOT attisdropped`).Scan(&notNull))
	require.True(t, notNull, "embedding must stay NOT NULL after the column swap")
	var columns int
	require.NoError(t, store.pool.QueryRow(ctx, `SELECT count(*) FROM pg_attribute
		WHERE attrelid = 'observation_knowledge_embedding'::regclass
		  AND attname = 'embedding_bytea' AND NOT attisdropped`).Scan(&columns))
	require.Zero(t, columns, "the helper column must be renamed away")

	loaded, err := store.ListKnowledgeEmbeddings(ctx, "e5-small", nil)
	require.NoError(t, err)
	require.Len(t, loaded, len(legacy), "the corrupt row is dropped, the rest survive")
	for id, want := range legacy {
		require.Equal(t, want, loaded[id], id)
	}

	// Boot two is a no-op: the catalog check short-circuits, no row changes.
	var updatedAt string
	require.NoError(t, store.pool.QueryRow(ctx, `SELECT max(updated_at)::text FROM observation_knowledge_embedding`).Scan(&updatedAt))
	require.NoError(t, store.Migrate(ctx))
	var again string
	require.NoError(t, store.pool.QueryRow(ctx, `SELECT max(updated_at)::text FROM observation_knowledge_embedding`).Scan(&again))
	require.Equal(t, updatedAt, again)

	// Writes after the migration take the binary path and read back equal.
	require.NoError(t, store.UpsertKnowledgeEmbeddings(ctx, "e5-small", map[string][]float32{
		"k-1":   {9, 8, 7, 6, 5, 4, 3, 2}, // overwrite
		"k-new": {-1, -1, -1, -1, -1, -1, -1, -1},
	}))
	loaded, err = store.ListKnowledgeEmbeddings(ctx, "e5-small", []string{"k-1", "k-new"})
	require.NoError(t, err)
	require.Equal(t, []float32{9, 8, 7, 6, 5, 4, 3, 2}, loaded["k-1"])
	require.Equal(t, []float32{-1, -1, -1, -1, -1, -1, -1, -1}, loaded["k-new"])

	// Stored bytes are the little-endian float32 layout, not JSON.
	var raw []byte
	require.NoError(t, store.pool.QueryRow(ctx, `SELECT embedding FROM observation_knowledge_embedding WHERE knowledge_id = 'k-2'`).Scan(&raw))
	require.Equal(t, encodeVector(legacy["k-2"]), raw)
}

// The migration must also cope with a table that is already empty but still
// in the legacy shape (a fresh install that ran the old baseline and never
// embedded anything).
func TestKnowledgeEmbeddingByteaMigrationEmptyTableLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	store, err := Open(ctx, dsn)
	require.NoError(t, err)
	defer store.Close()
	require.NoError(t, store.Migrate(ctx))

	_, err = store.pool.Exec(ctx, `DROP TABLE observation_knowledge_embedding CASCADE`)
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, `CREATE TABLE observation_knowledge_embedding (
		knowledge_id TEXT NOT NULL, model TEXT NOT NULL, dim INT NOT NULL,
		embedding JSONB NOT NULL, updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
		PRIMARY KEY (knowledge_id, model))`)
	require.NoError(t, err)

	require.NoError(t, store.Migrate(ctx))
	var typ string
	require.NoError(t, store.pool.QueryRow(ctx, `SELECT atttypid::regtype::text FROM pg_attribute
		WHERE attrelid = 'observation_knowledge_embedding'::regclass
		  AND attname = 'embedding' AND NOT attisdropped`).Scan(&typ))
	require.Equal(t, "bytea", typ)
}
