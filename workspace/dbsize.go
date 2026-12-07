package workspace

import (
	"context"
	"fmt"
)

// Database footprint queries for the UI-triggered backup (cmd/agent-kernel/
// backup.go). The sandbox root is deliberately out of scope — it is project
// files on disk, often hundreds of gigabytes, and is backed up separately
// (scripts/backup.sh). These answer only "how much PostgreSQL data is there",
// so the operator sees the size before starting and the running dump has a
// denominator for its progress bar.

// DBSize is the on-disk size of the current database.
type DBSize struct {
	Bytes  int64  `json:"bytes"`
	Pretty string `json:"pretty"`
}

// RelationSize is one user relation's size (total = table + indexes + toast).
type RelationSize struct {
	Relation string `json:"relation"`
	Bytes    int64  `json:"bytes"`
	Pretty   string `json:"pretty"`
}

// DatabaseSize returns the total on-disk footprint of the connected database.
func (s *Store) DatabaseSize(ctx context.Context) (DBSize, error) {
	var size DBSize
	err := s.pool.QueryRow(ctx, `
		SELECT pg_database_size(current_database()),
		       pg_size_pretty(pg_database_size(current_database()))`).
		Scan(&size.Bytes, &size.Pretty)
	if err != nil {
		return DBSize{}, fmt.Errorf("database size: %w", err)
	}
	return size, nil
}

// LogicalBytes is the uncompressed data volume pg_dump writes (main forks +
// toast, without indexes): the natural denominator for a dump progress bar,
// since the COPY streams track it closely and never overshoot by much.
func (s *Store) LogicalBytes(ctx context.Context) (int64, error) {
	var n int64
	if err := s.pool.QueryRow(ctx, `
		SELECT coalesce(sum(pg_table_size(relid)), 0) FROM pg_stat_user_tables`).
		Scan(&n); err != nil {
		return 0, fmt.Errorf("logical bytes: %w", err)
	}
	return n, nil
}

// TopRelations lists the heaviest user relations by total size — the rows the
// backup screen shows so the operator knows where the gigabytes live (usually
// observation_events, the run-history journal).
func (s *Store) TopRelations(ctx context.Context, limit int) ([]RelationSize, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := s.pool.Query(ctx, `
		SELECT relid::regclass::text,
		       pg_total_relation_size(relid),
		       pg_size_pretty(pg_total_relation_size(relid))
		FROM pg_stat_user_tables
		ORDER BY pg_total_relation_size(relid) DESC
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("top relations: %w", err)
	}
	defer rows.Close()
	var out []RelationSize
	for rows.Next() {
		var r RelationSize
		if err := rows.Scan(&r.Relation, &r.Bytes, &r.Pretty); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CountRelations is how many relations pg_dump will emit — informational, and
// a coarse second progress signal next to the byte counter.
func (s *Store) CountRelations(ctx context.Context) (int, error) {
	var n int
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*)
		FROM pg_class c
		JOIN pg_namespace ns ON ns.oid = c.relnamespace
		WHERE ns.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND c.relkind IN ('r', 'p', 'm', 'S')`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count relations: %w", err)
	}
	return n, nil
}
