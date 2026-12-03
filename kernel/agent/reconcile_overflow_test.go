package agent

// Regression tests for the uncertain-operations scan on a volume-overflowed
// window: the journal pages forward from the OLDEST event, so a capped ASC
// walk returns the oldest prefix — and on the global listing (the supervisor
// reconcile pass reads it with an empty project) that prefix hid every fresh
// wall below the cut while the per-project listings kept working. The scan
// must narrow its window to the reachable NEWEST slice instead.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
)

// pagedJournalStub emulates the journal's pagination contract: events sorted
// by occurred_at, ASC by default, order=desc walks the window newest-first,
// cursor is an opaque position in the filtered slice, `since` filters
// inclusively, `limit` bounds the page and next_cursor is empty on exhaustion.
func pagedJournalStub(t *testing.T, events []observation.Event) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		eventType := query.Get("type")
		var since time.Time
		if raw := query.Get("since"); raw != "" {
			parsed, err := time.Parse(time.RFC3339Nano, raw)
			require.NoError(t, err)
			since = parsed
		}
		var matching []observation.Event
		for _, event := range events {
			if eventType != "" && event.Type != eventType {
				continue
			}
			if !since.IsZero() && event.OccurredAt.Before(since) {
				continue
			}
			matching = append(matching, event)
		}
		sort.Slice(matching, func(i, j int) bool {
			if !matching[i].OccurredAt.Equal(matching[j].OccurredAt) {
				return matching[i].OccurredAt.Before(matching[j].OccurredAt)
			}
			return matching[i].EventID < matching[j].EventID
		})
		if query.Get("order") == "desc" {
			for i, j := 0, len(matching)-1; i < j; i, j = i+1, j-1 {
				matching[i], matching[j] = matching[j], matching[i]
			}
		}
		limit := len(matching)
		if raw := query.Get("limit"); raw != "" {
			var parsed int
			_, _ = fmt.Sscanf(raw, "%d", &parsed)
			if parsed > 0 && parsed < limit {
				limit = parsed
			}
		}
		start := 0
		if cursor := query.Get("cursor"); cursor != "" {
			_, _ = fmt.Sscanf(cursor, "%d", &start)
		}
		end := start + limit
		if end > len(matching) {
			end = len(matching)
		}
		next := ""
		if end < len(matching) {
			next = fmt.Sprint(end)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"events": matching[start:end], "count": end - start, "next_cursor": next})
	}))
	t.Cleanup(server.Close)
	return server
}

// TestUncertainOperationsGlobalScanSurfacesFreshWallsWhenWindowOverflows:
// the global listing (project="") on a busy installation — tool.started
// volume past the pagination cap — must still surface a fresh uncertain
// operation. The pre-fix scan walked ASC and kept the OLDEST 20k, so the
// fresh wall sat below the cut and the supervisor reconcile pass saw nothing.
func TestUncertainOperationsGlobalScanSurfacesFreshWallsWhenWindowOverflows(t *testing.T) {
	resetOpsCache()
	now := time.Now().UTC()
	// Overflow tool.started: toolEventsMaxPages full pages of settled old
	// pairs (started + completed so none of them reads as uncertain).
	var events []observation.Event
	total := toolEventsMaxPages * 500
	for i := 0; i < total; i++ {
		at := now.Add(-6 * 24 * time.Hour).Add(time.Duration(i) * time.Second)
		run := fmt.Sprintf("bulk-%d", i%50)
		events = append(events,
			toolEvent("omni", run, fmt.Sprintf("op-bulk-%d", i), "tool.started", at),
			toolEvent("omni", run, fmt.Sprintf("op-bulk-%d", i), "tool.completed", at.Add(time.Second)),
		)
	}
	// One fresh uncertain wall above the cap boundary — the run the
	// supervisor must reconcile.
	freshStarted := now.Add(-2 * time.Hour)
	events = append(events,
		toolEvent("omni", "run-fresh", "op-fresh", "tool.started", freshStarted),
		toolEvent("omni", "run-fresh", "op-fresh", "tool.failed", freshStarted.Add(time.Minute)),
	)
	server := pagedJournalStub(t, events)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "operator"}

	var narrowed []string
	activities.OnOperationsWindowNarrowed = func(project string, floor time.Time) {
		narrowed = append(narrowed, project)
	}

	operations, err := activities.UncertainOperations(context.Background(), "", stubLiveness{})
	require.NoError(t, err)
	require.Len(t, operations, 1, "the fresh wall must surface on the overflowed global listing")
	require.Equal(t, "op-fresh", operations[0].OperationID)
	require.Equal(t, OperationStateUncertain, operations[0].State)
	require.Len(t, narrowed, 1, "the narrowing must be reported once")
}

// TestUncertainOperationsProjectScanUnderCapKeepsFullWindow: a per-project
// listing that fits the pagination budget must not narrow the window — every
// uncertain operation inside the configured window stays in the answer.
func TestUncertainOperationsProjectScanUnderCapKeepsFullWindow(t *testing.T) {
	resetOpsCache()
	now := time.Now().UTC()
	var events []observation.Event
	for i := 0; i < 3*toolEventsMaxPages; i++ {
		at := now.Add(-24 * time.Hour).Add(time.Duration(i) * time.Second)
		events = append(events,
			toolEvent("omni", "run-bulk", fmt.Sprintf("op-bulk-%d", i), "tool.started", at),
			toolEvent("omni", "run-bulk", fmt.Sprintf("op-bulk-%d", i), "tool.completed", at.Add(time.Second)),
		)
	}
	oldStarted := now.Add(-5 * 24 * time.Hour)
	events = append(events,
		toolEvent("omni", "run-old", "op-old", "tool.started", oldStarted),
		toolEvent("omni", "run-old", "op-old", "tool.failed", oldStarted.Add(time.Minute)),
	)
	server := pagedJournalStub(t, events)
	activities := &Activities{HTTP: server.Client(), TemporalityURL: server.URL, APIToken: "operator"}

	activities.OnOperationsWindowNarrowed = func(project string, floor time.Time) {
		t.Errorf("window must not narrow for an under-cap listing, got floor %v for %q", floor, project)
	}

	operations, err := activities.UncertainOperations(context.Background(), "omni", stubLiveness{})
	require.NoError(t, err)
	require.Len(t, operations, 1)
	require.Equal(t, "op-old", operations[0].OperationID)
}
