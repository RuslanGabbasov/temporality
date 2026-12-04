package postgres

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/temporality-project/temporality/observation"
)

// TestFilterSQLNoCursorLive pins the ProjectionEvents path: the shared listing
// filter always binds $11..$14 (the cursor slots), but without cursorCmp the
// predicate that types them is not emitted — Postgres then answers 42P18
// «could not determine data type of parameter $11» and every caller of the
// no-cursor path (the knowledge projection replay behind the whole knowledge
// section) 500s. Live against postgres (the 42P18 is plan-time, not data
// dependent), read-only. Skipped unless TEMPORALITY_TEST_DATABASE_URL is set.
func TestFilterSQLNoCursorLive(t *testing.T) {
	dsn := os.Getenv("TEMPORALITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEMPORALITY_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)

	base := observation.Filter{Project: "test-proj", Types: []string{"knowledge.proposed"}}

	for _, tc := range []struct {
		name      string
		cursorCmp string
		limit     bool
	}{
		{name: "no cursor (ProjectionEvents)"},
		{name: "cursor (ListObservationPage)", cursorCmp: "<", limit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			where, args := observationFilterSQL(base, tc.cursorCmp, nil, nil, nil, nil)
			sql := `SELECT event_id FROM observation_events ` + where
			if tc.limit {
				sql += " LIMIT 1"
			}
			rows, err := conn.Query(ctx, sql, args...)
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			defer rows.Close()
			for rows.Next() {
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("rows: %v", err)
			}
		})
	}
}
