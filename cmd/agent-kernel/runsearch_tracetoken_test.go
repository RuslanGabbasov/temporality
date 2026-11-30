package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// The omni incident (2026-11-30): run_search / trace_read answered
// «journal events returned 401» for hours while runs kept publishing fine.
// The routes held the boot-resolved journal token in a wiring-time snapshot;
// when the journal stopped accepting that token, the re-resolver healed every
// consumer that reads TEMPORALITY_API_TOKEN at use time — but not the
// snapshot. These tests pin the request-time read: a token rotated after
// wiring must be picked up by the next request.

const (
	traceTokenStale = "stale-token-aaaaaaaaaaaaaaaaaaaa"
	traceTokenFresh = "fresh-token-bbbbbbbbbbbbbbbbbbbb"
	traceActor      = "agent-token-test"
	traceRun        = "some-task-20261130-000000-20261130-000000/delegate/01"
)

// traceTokenJournal accepts only the fresh bearer and answers the two event
// pages the trace endpoint walks (run.started lookup + the tail).
func traceTokenJournal(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+traceTokenFresh {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"a valid bearer token is required"}` + "\n"))
			return
		}
		event := map[string]any{
			"schema":      "temporality.event/1",
			"event_id":    "src/event/000001",
			"occurred_at": "2026-11-30T10:00:00Z",
			"type":        "run.started",
			"context": map[string]any{
				"project": "omni",
				"run":     r.URL.Query().Get("run"),
				"actor":   map[string]any{"id": traceActor, "type": "agent"},
			},
			"data": map[string]any{"title": "child run"},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"events": []map[string]any{event}, "count": 1})
	}))
	t.Cleanup(server.Close)
	return server
}

func traceTokenWorkspace(t *testing.T) *workspace.Store {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open("pgx", "postgres://temporality:x@localhost:55432/temporality?sslmode=disable")
	if err != nil {
		t.Skipf("local repro db unavailable: %v", err)
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		t.Skipf("local repro db unreachable: %v", err)
	}
	store, err := workspace.Open(ctx, "postgres://temporality:x@localhost:55432/temporality?sslmode=disable")
	if err != nil {
		t.Skipf("store: %v", err)
	}
	t.Cleanup(store.Close)
	if err := store.MigrateAll(ctx, "../../migrations/workspace", func(string, ...any) {}); err != nil {
		t.Skipf("migrate: %v", err)
	}
	return store
}

func traceTokenServer(t *testing.T, store *workspace.Store, journalURL string) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("admintoken:admin:admin:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	registerRunSearchRoutes(mux, gate, store, journalURL, func(*http.Request) []string { return nil })
	return httptest.NewServer(gate.Authenticate(mux))
}

func traceTokenRequest(t *testing.T, server *httptest.Server, run string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, server.URL+"/v1/agent/trace?actor="+traceActor+"&run="+run, nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer admintoken")
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, string(raw)
}

// Wiring happens while the env still holds the stale token (the boot
// snapshot); the request must carry the CURRENT env value, so rotating the
// env between requests heals the endpoint — the re-resolver's self-heal path.
func TestTraceReadPicksUpRotatedJournalToken(t *testing.T) {
	store := traceTokenWorkspace(t)
	journal := traceTokenJournal(t)
	require.NoError(t, os.Setenv("TEMPORALITY_API_TOKEN", traceTokenStale))
	t.Cleanup(func() { os.Unsetenv("TEMPORALITY_API_TOKEN") })

	server := traceTokenServer(t, store, journal.URL)

	// The stale token is still what the env holds: the journal rejects it and
	// the endpoint surfaces the 401 as a 500 — the reported symptom.
	status, body := traceTokenRequest(t, server, traceRun)
	require.Equal(t, 500, status)
	require.Contains(t, body, "journal events returned 401")
	require.Contains(t, body, "a valid bearer token is required")

	// The re-resolver heals the env within a minute of a rotation; the very
	// next request must use the fresh value — not the wiring-time snapshot.
	require.NoError(t, os.Setenv("TEMPORALITY_API_TOKEN", traceTokenFresh))
	status, body = traceTokenRequest(t, server, traceRun)
	require.Equal(t, 200, status, "request-time env read must pick up the rotated token, body: %s", body)
	require.Contains(t, body, `"trace"`)

	// And the rotated-off token must fail again: the endpoint never keeps
	// using a value the journal already refused.
	require.NoError(t, os.Setenv("TEMPORALITY_API_TOKEN", traceTokenStale))
	status, _ = traceTokenRequest(t, server, traceRun)
	require.Equal(t, 500, status)
}
