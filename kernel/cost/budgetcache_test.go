package cost

// The project-budget rollup scans a project's whole journal history — for a
// long-lived project that is hundreds of journal round-trips per request, and
// the dashboard's Sagas tab paid it on EVERY load. The handler now fetches
// the per-type paginations concurrently and caches per project (single-flight
// + short TTL). These tests pin both halves:
//   - the parallel fetch feeds the same aggregate as the sequential one;
//   - repeated loads inside the TTL share one journal scan, an expired one
//     re-scans.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
)

// budgetTestJournal serves every budget event type with a page of generated
// events (50 model calls over 5 runs) and counts the requests per type.
func budgetTestJournal(t *testing.T) (*httptest.Server, *map[string]int) {
	t.Helper()
	var hitsMu sync.Mutex
	hits := map[string]int{}
	base := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	journal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		eventType := r.URL.Query().Get("type")
		hitsMu.Lock()
		hits[eventType]++
		hitsMu.Unlock()
		events := []observation.Event{}
		for i := 0; i < 5; i++ {
			run := fmt.Sprintf("root/delegate/%02d", i)
			switch eventType {
			case "run.started":
				events = append(events, observation.Event{
					Type: "run.started", OccurredAt: base.Add(time.Duration(i) * time.Minute),
					Context: observation.Context{Project: "omni", Task: "t1", Run: run},
				})
			case "model.completed":
				for turn := 0; turn < 10; turn++ {
					events = append(events, observation.Event{
						Type: "model.completed", OccurredAt: base.Add(time.Duration(i) * time.Minute).Add(time.Duration(turn) * time.Second),
						Context: observation.Context{Project: "omni", Task: "t1", Run: run},
						Data:    map[string]any{"prompt_tokens": 100, "completion_tokens": 10},
					})
				}
			case "run.completed":
				events = append(events, observation.Event{
					Type: "run.completed", OccurredAt: base.Add(time.Duration(i) * time.Minute).Add(time.Minute),
					Context: observation.Context{Project: "omni", Task: "t1", Run: run},
				})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"events": events, "next_cursor": ""})
	}))
	t.Cleanup(journal.Close)
	return journal, &hits
}

func TestProjectBudgetParallelFetchMatchesSequential(t *testing.T) {
	journal, _ := budgetTestJournal(t)
	cfg, err := ParsePrices("m:1.00:2.00")
	require.NoError(t, err)

	ctx := t.Context()

	// The sequential reference: the classic one-type-block-at-a-time scan.
	sequential := NewCostAPI(cfg, journal.URL, "")
	seqEvents, err := sequential.queryEventsFilteredCtx(ctx, "omni", "", "", budgetEventTypes...)
	require.NoError(t, err)
	seqBudget := sequential.aggregateProjectBudget("omni", seqEvents)

	parallel := NewCostAPI(cfg, journal.URL, "")
	parallelEvents, err := parallel.queryEventsFilteredParallel(ctx, "omni", "", "", budgetEventTypes...)
	require.NoError(t, err)
	require.NotEmpty(t, parallelEvents)
	parallelBudget := parallel.aggregateProjectBudget("omni", parallelEvents)

	// 5 runs × 10 turns × 100+10 tokens — one task row, all its spend folded;
	// the fetch order must not move a single token.
	require.Len(t, parallelBudget.Tasks, 1)
	require.Equal(t, 50, parallelBudget.ModelCalls)
	require.Equal(t, 5, parallelBudget.RunCount)
	require.Equal(t, 50*100, parallelBudget.TotalPromptTokens)
	require.Equal(t, 50*10, parallelBudget.TotalCompletionTokens)
	require.Equal(t, seqBudget, parallelBudget)
}

func TestProjectBudgetHandlerCachesWithinTTL(t *testing.T) {
	journal, hits := budgetTestJournal(t)
	cfg, err := ParsePrices("m:1.00:2.00")
	require.NoError(t, err)
	api := NewCostAPI(cfg, journal.URL, "")

	load := func() ProjectBudget {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/v1/agent/cost/project-budget?project=omni", nil)
		api.ProjectBudgetHandler(recorder, request)
		require.Equal(t, http.StatusOK, recorder.Code)
		var budget ProjectBudget
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &budget))
		return budget
	}

	first := load()
	second := load()
	// The TTL collapsed the second load: not one extra journal round-trip,
	// byte-identical rollup. Each type was scanned exactly once.
	for eventType, count := range *hits {
		require.Equal(t, 1, count, "type %s re-scanned within the TTL", eventType)
	}
	require.Equal(t, first, second)

	// An expired window re-scans.
	entry := api.budgetEntry("omni")
	entry.mu.Lock()
	entry.fetchedAt = time.Now().Add(-2 * budgetCacheTTL)
	entry.mu.Unlock()
	load()
	require.Greater(t, (*hits)["model.completed"], 1, "an expired cache must re-scan the journal")
}

// incrementalTestJournal serves the budget event types from an append-only
// mutable store with the real journal's read semantics (inclusive since,
// filters by type) and counts the requests per type, remembering whether any
// request was bounded by since (the delta path's signature).
func incrementalTestJournal(t *testing.T) (*httptest.Server, func(observation.Event), *map[string]int, *bool) {
	t.Helper()
	var mu sync.Mutex
	var store []observation.Event
	hitsMu := &sync.Mutex{}
	hits := map[string]int{}
	sawSince := false
	journal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		eventType := r.URL.Query().Get("type")
		hitsMu.Lock()
		hits[eventType]++
		if r.URL.Query().Get("since") != "" {
			sawSince = true
		}
		hitsMu.Unlock()
		var since time.Time
		if raw := r.URL.Query().Get("since"); raw != "" {
			since, _ = time.Parse(time.RFC3339Nano, raw)
		}
		mu.Lock()
		defer mu.Unlock()
		events := []observation.Event{}
		for _, ev := range store {
			if ev.Type != eventType {
				continue
			}
			// Inclusive, like observation/execstream's list filter.
			if !since.IsZero() && ev.OccurredAt.Before(since) {
				continue
			}
			events = append(events, ev)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"events": events, "next_cursor": ""})
	}))
	t.Cleanup(journal.Close)
	return journal, func(ev observation.Event) {
		mu.Lock()
		store = append(store, ev)
		mu.Unlock()
	}, &hits, &sawSince
}

// An expired cache refreshes INCREMENTALLY: only the delta leaves the journal,
// and the merged result equals what a from-scratch rescan of the same journal
// computes — the Sagas tab pays the full-history scan once, not per refresh.
func TestProjectBudgetIncrementalRefreshMatchesFull(t *testing.T) {
	journal, publish, hits, sawSince := incrementalTestJournal(t)
	cfg, err := ParsePrices("m:1.00:2.00")
	require.NoError(t, err)
	api := NewCostAPI(cfg, journal.URL, "")
	reference := NewCostAPI(cfg, journal.URL, "")
	ctx := t.Context()
	// Near now: the checkpoint must stay inside the delta max age, or the
	// refresh would (correctly) fall back to a full scan.
	base := time.Now().UTC().Add(-time.Hour)

	mk := func(id, typ, run, task string, at time.Time, prompt, completion int) observation.Event {
		return observation.Event{
			EventID: id, Source: observation.Source{ID: "kernel"}, Type: typ, OccurredAt: at,
			Context: observation.Context{Project: "omni", Run: run, Task: task},
			Data:    map[string]any{"model": "m", "prompt_tokens": prompt, "completion_tokens": completion},
		}
	}
	// Initial history: one finished run on t1.
	publish(mk("e1", "run.started", "r1", "t1", base, 0, 0))
	publish(mk("e2", "model.completed", "r1", "t1", base.Add(time.Minute), 100, 10))
	publish(mk("e3", "run.completed", "r1", "t1", base.Add(2*time.Minute), 0, 0))

	first, err := api.ProjectBudgetData(ctx, "omni")
	require.NoError(t, err)
	for eventType, count := range *hits {
		require.Equal(t, 1, count, "type %s: the cold load is a single full scan", eventType)
	}

	// New work lands, then the TTL expires: the next load must fetch ONLY the
	// new events (every type one delta page) — the history is not re-paged.
	publish(mk("e4", "run.started", "r2", "t2", base.Add(time.Hour), 0, 0))
	publish(mk("e5", "model.completed", "r2", "t2", base.Add(time.Hour).Add(time.Minute), 200, 20))
	publish(mk("e6", "run.completed", "r2", "t2", base.Add(time.Hour).Add(2*time.Minute), 0, 0))
	entry := api.budgetEntry("omni")
	entry.mu.Lock()
	entry.fetchedAt = time.Now().Add(-2 * budgetCacheTTL)
	entry.mu.Unlock()
	second, err := api.ProjectBudgetData(ctx, "omni")
	require.NoError(t, err)
	require.True(t, *sawSince, "the refresh must take the delta path (since-bounded fetches), not a silent full rescan")
	require.Equal(t, 2, (*hits)["run.started"], "the delta refresh must not re-page the history")
	require.Equal(t, 2, (*hits)["model.completed"])
	require.Equal(t, 2, second.TaskCount)
	require.Equal(t, 2, second.RunCount)
	require.Equal(t, 300, second.TotalPromptTokens, "the overlap must not double-count")
	require.Equal(t, 30, second.TotalCompletionTokens)

	// The incremental result equals the same journal's from-scratch rollup.
	full, err := reference.ProjectBudgetData(ctx, "omni")
	require.NoError(t, err)
	require.Equal(t, full, second)
	require.Equal(t, 100, first.TotalPromptTokens)
}

// Events inside the overlap window (retro timestamps, a retried id) must be
// deduplicated by identity, not summed twice.
func TestProjectBudgetDeltaDeduplicatesOverlap(t *testing.T) {
	journal, publish, hits, _ := incrementalTestJournal(t)
	cfg, err := ParsePrices("m:1.00:2.00")
	require.NoError(t, err)
	api := NewCostAPI(cfg, journal.URL, "")
	ctx := t.Context()
	base := time.Now().UTC().Add(-time.Hour)
	mk := func(id, typ, run, task string, at time.Time, prompt int) observation.Event {
		return observation.Event{
			EventID: id, Source: observation.Source{ID: "kernel"}, Type: typ, OccurredAt: at,
			Context: observation.Context{Project: "omni", Run: run, Task: task},
			Data:    map[string]any{"model": "m", "prompt_tokens": prompt, "completion_tokens": 0},
		}
	}
	publish(mk("e1", "run.started", "r1", "t1", base, 0))
	publish(mk("e2", "model.completed", "r1", "t1", base.Add(time.Minute), 100))
	_, err = api.ProjectBudgetData(ctx, "omni")
	require.NoError(t, err)

	// The writer retries e2 (same id, lands again) and adds a genuinely new
	// call; the next refresh's since window covers BOTH (the checkpoint is
	// e2's own timestamp, inclusive) — only the new call may move the sums.
	publish(mk("e2", "model.completed", "r1", "t1", base.Add(time.Minute), 100))
	publish(mk("e3", "model.completed", "r1", "t1", base.Add(2*time.Minute), 50))
	entry := api.budgetEntry("omni")
	entry.mu.Lock()
	entry.fetchedAt = time.Now().Add(-2 * budgetCacheTTL)
	entry.mu.Unlock()
	refreshed, err := api.ProjectBudgetData(ctx, "omni")
	require.NoError(t, err)
	require.Greater(t, (*hits)["model.completed"], 1)
	require.Equal(t, 150, refreshed.TotalPromptTokens, "the retried event must be dropped, the new one counted once")
	require.Equal(t, 1, refreshed.RunCount)

	// A retro-timestamped straggler (inside the overhang, before the
	// checkpoint) is picked up exactly once.
	publish(mk("e0", "model.completed", "r1", "t1", base.Add(30*time.Second), 25))
	entry.mu.Lock()
	entry.fetchedAt = time.Now().Add(-2 * budgetCacheTTL)
	entry.mu.Unlock()
	final, err := api.ProjectBudgetData(ctx, "omni")
	require.NoError(t, err)
	require.Equal(t, 175, final.TotalPromptTokens)
}

// A checkpoint older than the max age falls back to the full scan, so deltas
// missed during downtime self-heal instead of diverging forever.
func TestProjectBudgetStaleCheckpointFallsBackToFullScan(t *testing.T) {
	journal, publish, hits, _ := incrementalTestJournal(t)
	cfg, err := ParsePrices("m:1.00:2.00")
	require.NoError(t, err)
	api := NewCostAPI(cfg, journal.URL, "")
	base := time.Now().UTC().Add(-time.Hour)
	publish(observation.Event{
		EventID: "e1", Source: observation.Source{ID: "kernel"}, Type: "model.completed", OccurredAt: base,
		Context: observation.Context{Project: "omni", Run: "r1", Task: "t1"},
		Data:    map[string]any{"model": "m", "prompt_tokens": 10, "completion_tokens": 1},
	})
	_, err = api.ProjectBudgetData(t.Context(), "omni")
	require.NoError(t, err)
	entry := api.budgetEntry("omni")
	entry.mu.Lock()
	entry.fetchedAt = time.Now().Add(-2 * budgetCacheTTL)
	entry.checkpoint = entry.checkpoint.Add(-25 * time.Hour)
	entry.mu.Unlock()
	_, err = api.ProjectBudgetData(t.Context(), "omni")
	require.NoError(t, err)
	// The full scan (no since bound) swept every type again.
	for eventType, count := range *hits {
		require.Equal(t, 2, count, "type %s: the stale checkpoint must fall back to a full scan", eventType)
	}
}
