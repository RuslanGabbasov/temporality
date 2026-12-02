package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/memory"
)

func newCacheTestServer(t *testing.T) (*Server, *memory.Store) {
	t.Helper()
	store := memory.New()
	server := NewServer(store, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	return server, store
}

// plantSentinel swaps the project's cache entry for a marker so a test can see
// what an ingest or a handler did to the entry without re-reading the
// projection. The marker is a warm (TTL-fresh, clean) entry, so a read inside
// the debounce window serves it as-is.
func plantSentinel(s *Server, projects ...string) {
	s.knowledgeMu.Lock()
	defer s.knowledgeMu.Unlock()
	s.knowledgeCache = map[string]knowledgeCacheEntry{}
	for _, project := range projects {
		s.knowledgeCache[project] = knowledgeCacheEntry{items: []observation.Knowledge{{ID: "cache-sentinel"}}, computed: time.Now()}
	}
}

func sentinelPresent(s *Server, project string) bool {
	_, ok := s.sentinelState(project)
	return ok
}

// sentinelDirty reports whether the project's sentinel entry is marked dirty
// by a debounced invalidation (invalidateKnowledge) — as opposed to dropped by
// an immediate one (invalidateKnowledgeNow).
func sentinelDirty(s *Server, project string) bool {
	entry, ok := s.sentinelState(project)
	return ok && entry.dirty
}

func (s *Server) sentinelState(project string) (knowledgeCacheEntry, bool) {
	s.knowledgeMu.Lock()
	defer s.knowledgeMu.Unlock()
	entry, ok := s.knowledgeCache[project]
	if !ok || len(entry.items) != 1 || entry.items[0].ID != "cache-sentinel" {
		return knowledgeCacheEntry{}, false
	}
	return entry, true
}

func cacheSize(s *Server) int {
	s.knowledgeMu.Lock()
	defer s.knowledgeMu.Unlock()
	return len(s.knowledgeCache)
}

// The projection consumes only knowledge lifecycle events and the four hint
// telemetry types (observation/knowledge.go applyHint/applyTransition) — every
// other ingest batch must leave the cache clean, or an active run (dozens of
// tool/run batches per turn) keeps it permanently cold. knowledge.extraction.*
// markers are explicitly skipped by the projection and must not invalidate.
// Within the relevant types, state changes drop the entry at once (read-your-
// writes), and only hint.offered/used/ignored are debounced: they mark it
// dirty and the read path recomputes once the window elapses (see
// TestIngestDebouncesKnowledgeInvalidation).
func TestIngestInvalidatesKnowledgeCacheOnlyOnRelevantTypes(t *testing.T) {
	s, _ := newCacheTestServer(t)
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{
		"events": []observation.Event{proposedEvent("lighthouse", "evt-k1", "K1", "gatekeeper v2 authenticates via token file")},
	}); res.StatusCode != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %v", res.StatusCode, body)
	}
	// Warm the cache so the entry exists before the matrix below.
	if res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil); res.StatusCode != http.StatusOK {
		t.Fatalf("list status = %d, body = %v", res.StatusCode, body)
	}

	ingest := func(eventType string, data map[string]any) *http.Response {
		t.Helper()
		if data == nil {
			data = map[string]any{}
		}
		event := observation.Event{
			Schema: observation.Schema, EventID: "evt-" + eventType, OccurredAt: time.Now().UTC(),
			Source:  observation.Source{ID: "kernel-test", Integration: "agent-kernel", Version: "1"},
			Context: observation.Context{Project: "lighthouse", Run: "run-1"},
			Type:    eventType, Data: data,
		}
		res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": []observation.Event{event}})
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s ingest status = %d, body = %v", eventType, res.StatusCode, body)
		}
		return res
	}

	irrelevant := []struct {
		eventType string
		data      map[string]any
	}{
		{"run.started", map[string]any{"status": "running"}},
		{"tool.called", map[string]any{"tool": "web_search"}},
		{"knowledge.extraction.started", nil},
		{"knowledge.extraction.completed", map[string]any{"items": 3}},
		{"hint.query", map[string]any{"activation_id": "act-1"}},
	}
	for _, tc := range irrelevant {
		plantSentinel(s, "lighthouse")
		ingest(tc.eventType, tc.data)
		if !sentinelPresent(s, "lighthouse") || sentinelDirty(s, "lighthouse") {
			t.Fatalf("%s must not touch the knowledge cache", tc.eventType)
		}
	}

	// Lifecycle state changes are read-your-writes: a client that just
	// recorded a transition (kernel outbox, batch tool, test) must see it on the
	// very next read — the entry is dropped, not debounced.
	immediate := []struct {
		eventType string
		data      map[string]any
	}{
		{"knowledge.proposed", map[string]any{"knowledge_id": "K2", "proposition": "fresh rule"}},
		{"knowledge.used", map[string]any{"knowledge_id": "K1"}},
		{"knowledge.confirmed", map[string]any{"knowledge_id": "K1"}},
		{"knowledge.invalidated", map[string]any{"knowledge_id": "K1", "reason": "wrong"}},
		{"knowledge.linked", map[string]any{"knowledge_id": "K1", "target_id": "K2", "relation": "related_to"}},
		// hint.outcome moves the lifecycle too: helpful → confirmed,
		// harmful×2 → challenged.
		{"hint.outcome", map[string]any{"hint_id": "h1", "knowledge_id": "K1", "outcome": "helpful"}},
	}
	for _, tc := range immediate {
		plantSentinel(s, "lighthouse")
		ingest(tc.eventType, tc.data)
		if sentinelPresent(s, "lighthouse") {
			t.Fatalf("%s must drop the project's knowledge cache at once: it changes projection state", tc.eventType)
		}
	}

	// The hint telemetry stream only moves counters: it marks the entry dirty
	// instead of dropping it.
	debounced := []struct {
		eventType string
		data      map[string]any
	}{
		{"hint.offered", map[string]any{"hint_id": "h1", "knowledge_id": "K1"}},
		{"hint.used", map[string]any{"hint_id": "h1"}},
		{"hint.ignored", map[string]any{"hint_id": "h1"}},
	}
	for _, tc := range debounced {
		plantSentinel(s, "lighthouse")
		ingest(tc.eventType, tc.data)
		if !sentinelDirty(s, "lighthouse") {
			t.Fatalf("%s must mark the project's knowledge cache dirty: the projection consumes it", tc.eventType)
		}
	}

	// Rejected (conflicting) events do not invalidate: nothing changed.
	plantSentinel(s, "lighthouse")
	conflict := proposedEvent("lighthouse", "evt-k1", "K1", "rewritten proposition")
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": []observation.Event{conflict}}); res.StatusCode != http.StatusMultiStatus {
		t.Fatalf("conflicting re-ingest status = %d, want 207, body = %v", res.StatusCode, body)
	}
	if !sentinelPresent(s, "lighthouse") || sentinelDirty(s, "lighthouse") {
		t.Fatal("a rejected event must not touch the knowledge cache")
	}

	// Shared-scope knowledge changes what EVERY project sees: one promotion
	// must drop the whole map, not just the origin project.
	plantSentinel(s, "lighthouse", "forge")
	promoted := observation.Event{
		Schema: observation.Schema, EventID: "evt-promote", OccurredAt: time.Now().UTC(),
		Source:  observation.Source{ID: "kernel-test", Integration: "agent-kernel", Version: "1"},
		Context: observation.Context{Project: "lighthouse"},
		Type:    "knowledge.promoted",
		Data:    map[string]any{"knowledge_id": "K1", "scope_kind": "organization", "reason": "shared platform rule"},
	}
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": []observation.Event{promoted}}); res.StatusCode != http.StatusOK {
		t.Fatalf("promote ingest status = %d, body = %v", res.StatusCode, body)
	}
	if got := cacheSize(s); got != 0 {
		t.Fatalf("shared-scope promotion must drop every project's cache, %d entries left", got)
	}
}

// Hint telemetry invalidation is debounced: hint.offered/used/ignored mark the
// entry dirty but the read path keeps serving it for knowledgeInvalidateDebounce
// so that a run's steady stream of hint events costs ONE recompute per window
// instead of one per event (the stand: ~1 300 hint ingests/day, each an 8.8 s
// full replay — the cache never lived to be warm). Past the window the next
// read recomputes. State changes and human-driven handlers bypass the debounce.
func TestIngestDebouncesKnowledgeInvalidation(t *testing.T) {
	s, _ := newCacheTestServer(t)
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{
		"events": []observation.Event{proposedEvent("lighthouse", "evt-k1", "K1", "gatekeeper v2 authenticates via token file")},
	}); res.StatusCode != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %v", res.StatusCode, body)
	}
	list := func() map[string]any {
		t.Helper()
		res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("list status = %d", res.StatusCode)
		}
		return body
	}
	hintUsed := func(eventID string) observation.Event {
		return observation.Event{
			Schema: observation.Schema, EventID: eventID, OccurredAt: time.Now().UTC(),
			Source:  observation.Source{ID: "kernel-test", Integration: "agent-kernel", Version: "1"},
			Context: observation.Context{Project: "lighthouse", Run: "run-1"},
			Type:    "hint.used", Data: map[string]any{"hint_id": "h1"},
		}
	}
	ingest := func(event observation.Event) {
		t.Helper()
		if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": []observation.Event{event}}); res.StatusCode != http.StatusOK {
			t.Fatalf("ingest %s status = %d, body = %v", event.EventID, res.StatusCode, body)
		}
	}

	plantSentinel(s, "lighthouse")
	ingest(hintUsed("evt-used-1"))
	if !sentinelDirty(s, "lighthouse") {
		t.Fatal("a hint telemetry ingest must mark the cache entry dirty")
	}

	// Inside the debounce window the stale (sentinel) projection is served and
	// the entry is left in place: no recompute, no drop.
	list()
	if !sentinelDirty(s, "lighthouse") {
		t.Fatal("a read inside the debounce window must serve the stale entry, not drop it")
	}

	// A second telemetry event must NOT restart the window: dirtySince is set
	// on the first mark only, otherwise a steady stream never reaches the
	// recompute.
	first := s.sentinelDirtySince("lighthouse")
	ingest(hintUsed("evt-used-2"))
	if got := s.sentinelDirtySince("lighthouse"); !got.Equal(first) {
		t.Fatalf("a second mark moved dirtySince: %v -> %v", first, got)
	}

	// A state change landing on a dirty entry drops it right away: read-your-
	// writes is not held hostage by an open telemetry window.
	plantSentinel(s, "lighthouse")
	ingest(hintUsed("evt-used-3"))
	confirmed := observation.Event{
		Schema: observation.Schema, EventID: "evt-confirm-1", OccurredAt: time.Now().UTC(),
		Source:  observation.Source{ID: "kernel-test", Integration: "agent-kernel", Version: "1"},
		Context: observation.Context{Project: "lighthouse", Run: "run-1"},
		Type:    "knowledge.confirmed", Data: map[string]any{"knowledge_id": "K1", "reason": "verified"},
	}
	ingest(confirmed)
	if sentinelPresent(s, "lighthouse") {
		t.Fatal("a state change must drop the entry even while a telemetry debounce is open")
	}

	// Age a mark past the window: the next read recomputes and the sentinel
	// is gone, replaced by the real projection with the hint events folded in.
	plantSentinel(s, "lighthouse")
	ingest(hintUsed("evt-used-4"))
	s.knowledgeMu.Lock()
	entry := s.knowledgeCache["lighthouse"]
	entry.dirtySince = time.Now().Add(-knowledgeInvalidateDebounce - time.Second)
	s.knowledgeCache["lighthouse"] = entry
	s.knowledgeMu.Unlock()
	body := list()
	if sentinelPresent(s, "lighthouse") {
		t.Fatal("a read past the debounce window must recompute, not keep serving the sentinel")
	}
	raw, _ := json.Marshal(body["knowledge"])
	var items []struct {
		ID         string `json:"id"`
		State      string `json:"state"`
		HintUses   int    `json:"hint_uses"`
		ReuseCount int    `json:"reuse_count"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("decode knowledge: %v", err)
	}
	// hint_id h1 was never offered, so the hint.used events target nothing and
	// only the confirmation is visible; what matters here is that the
	// recompute ran and replaced the sentinel.
	if len(items) != 1 || items[0].ID != "K1" || items[0].State != "confirmed" || items[0].HintUses != 0 {
		t.Fatalf("recomputed projection = %+v, want K1 confirmed with no hint uses", items)
	}
	if sentinelDirty(s, "lighthouse") {
		t.Fatal("a fresh recompute must clear the dirty mark")
	}

	// The immediate path still drops the entry: a human action must be visible
	// on the very next read, debounce or not.
	plantSentinel(s, "lighthouse")
	s.invalidateKnowledgeNow("lighthouse")
	if sentinelPresent(s, "lighthouse") {
		t.Fatal("invalidateKnowledgeNow must drop the entry immediately")
	}
}

func (s *Server) sentinelDirtySince(project string) time.Time {
	entry, ok := s.sentinelState(project)
	if !ok {
		return time.Time{}
	}
	return entry.dirtySince
}

// The cached slice is shared between requests: it is sorted exactly once at
// projection time (updated_at DESC, id ASC), and handlers only read it. The
// concurrent readers + invalidating writer below is the -race tripwire for a
// per-handler in-place sort regression.
func TestKnowledgeCacheSortedOnceConcurrentReadSafe(t *testing.T) {
	s, _ := newCacheTestServer(t)
	base := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	event := func(eventID, knowledgeID, proposition string, at time.Time) observation.Event {
		e := proposedEvent("lighthouse", eventID, knowledgeID, proposition)
		e.OccurredAt = at
		return e
	}
	seed := []observation.Event{
		event("evt-a", "K-a", "oldest rule", base),
		event("evt-c", "K-c", "newest rule", base.Add(3*time.Hour)),
		// Tie pair: identical UpdatedAt, broken by ID ascending.
		event("evt-tie-1", "K-tie-1", "tied rule one", base.Add(2*time.Hour)),
		event("evt-tie-2", "K-tie-2", "tied rule two", base.Add(2*time.Hour)),
		event("evt-b", "K-b", "middle rule", base.Add(time.Hour)),
	}
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": seed}); res.StatusCode != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %v", res.StatusCode, body)
	}

	listIDs := func(query string) []string {
		t.Helper()
		res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse"+query, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("list status = %d", res.StatusCode)
		}
		raw, _ := json.Marshal(body["knowledge"])
		var items []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			t.Fatalf("decode knowledge: %v", err)
		}
		ids := make([]string, 0, len(items))
		for _, item := range items {
			ids = append(ids, item.ID)
		}
		return ids
	}

	// Warm the cache, then pin the deterministic order: updated_at DESC with
	// the ID tie-break inside the tied pair.
	if got := listIDs(""); len(got) != 5 {
		t.Fatalf("warm list = %v, want 5 items", got)
	}
	want := []string{"K-c", "K-tie-1", "K-tie-2", "K-b", "K-a"}
	if got := listIDs(""); !equalStrings(got, want) {
		t.Fatalf("cached list order = %v, want %v (updated_at DESC, id ASC)", got, want)
	}

	var wg sync.WaitGroup
	for reader := 0; reader < 8; reader++ {
		wg.Add(1)
		go func(reader int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				if reader%2 == 0 {
					_ = listIDs("") // cache-hit path
				} else {
					// Fresh-compute path (bitemporal slice bypasses the cache).
					_ = listIDs("&as_of=2026-09-26T12:00:00Z")
				}
			}
		}(reader)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		// A live run's batches: irrelevant telemetry leaves the cache alone,
		// knowledge transitions drop it, hint telemetry marks it dirty — all
		// while readers run.
		for i := 0; i < 20; i++ {
			noise := observation.Event{
				Schema: observation.Schema, EventID: time.Now().Format("evt-noise-150405.000000000"), OccurredAt: time.Now().UTC(),
				Source:  observation.Source{ID: "kernel-test", Integration: "agent-kernel", Version: "1"},
				Context: observation.Context{Project: "lighthouse", Run: "run-1"},
				Type:    "tool.called", Data: map[string]any{"tool": "web_search"},
			}
			doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": []observation.Event{noise}})
			used := observation.Event{
				Schema: observation.Schema, EventID: time.Now().Format("evt-used-150405.000000000"), OccurredAt: time.Now().UTC(),
				Source:  observation.Source{ID: "kernel-test", Integration: "agent-kernel", Version: "1"},
				Context: observation.Context{Project: "lighthouse", Run: "run-1"},
				Type:    "knowledge.used", Data: map[string]any{"knowledge_id": "K-a"},
			}
			doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": []observation.Event{used}})
		}
	}()
	wg.Wait()
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// flakyListStore serves real reads until it is told to fail — the stale-on-
// failure tests need a projection that warmed once and then lost its storage
// (the stand mode: a long event history re-projects for minutes while the
// store hiccups).
type flakyListStore struct {
	observation.Store
	mu   sync.Mutex
	fail bool
}

func (f *flakyListStore) setFail(fail bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = fail
}

func (f *flakyListStore) storageErr() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("boom: storage unavailable")
	}
	return nil
}

func (f *flakyListStore) ListObservationPage(ctx context.Context, filter observation.Filter, cursor string) (observation.Page, error) {
	if err := f.storageErr(); err != nil {
		return observation.Page{}, err
	}
	return f.Store.ListObservationPage(ctx, filter, cursor)
}

// The projection reads through ProjectionEvents (one unpaginated query per
// filter), so the fake must fail that path too — otherwise the stale-on-failure
// tests below would keep hitting the real store and never exercise the failure.
func (f *flakyListStore) ProjectionEvents(ctx context.Context, filter observation.Filter) ([]observation.Event, error) {
	if err := f.storageErr(); err != nil {
		return nil, err
	}
	return f.Store.ProjectionEvents(ctx, filter)
}

// A failed recompute must serve the stale projection instead of a 500: the
// listing stays usable while a long history keeps failing to re-project. The
// entry is only stale because its TTL elapsed (or its debounce passed) — every
// state change deletes it — so this never serves data from before the last
// state change.
func TestKnowledgeRecomputeFailureServesStale(t *testing.T) {
	store := &flakyListStore{Store: memory.New()}
	s := NewServer(store, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{
		"events": []observation.Event{proposedEvent("lighthouse", "evt-stale-1", "K-stale", "the one rule")},
	}); res.StatusCode != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %v", res.StatusCode, body)
	}
	if res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil); res.StatusCode != http.StatusOK {
		t.Fatalf("warm list status = %d, body = %v", res.StatusCode, body)
	}
	store.setFail(true)
	// Within the TTL the cache answers without touching the store at all.
	if res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil); res.StatusCode != http.StatusOK {
		t.Fatalf("fresh cache hit status = %d, body = %v", res.StatusCode, body)
	}
	// Age the entry past the TTL: the recompute fails, the stale projection
	// is served. Before this contract the request 500-ed.
	s.knowledgeMu.Lock()
	entry := s.knowledgeCache["lighthouse"]
	entry.computed = time.Now().Add(-knowledgeCacheTTL - time.Minute)
	s.knowledgeCache["lighthouse"] = entry
	s.knowledgeMu.Unlock()
	if res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil); res.StatusCode != http.StatusOK {
		t.Fatalf("stale serve status = %d, want 200, body = %v", res.StatusCode, body)
	}
}

// A project that was never projected cannot serve stale data: the listing
// still fails honestly — but the hints endpoint degrades to empty instead of
// a 500, because the kernel only turns a hints error into a failed chat turn.
func TestHintsDegradeToEmptyWhenProjectionUnavailable(t *testing.T) {
	store := &flakyListStore{Store: memory.New()}
	s := NewServer(store, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	store.setFail(true)
	if res, _ := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil); res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("cold listing with dead storage status = %d, want 500", res.StatusCode)
	}
	res, body := doJSON(t, s, "POST", "/v1/observations/hints", map[string]any{
		"project": "lighthouse", "query": "how do I authenticate to gatekeeper v2",
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("hints status = %d, want 200, body = %v", res.StatusCode, body)
	}
	if count, _ := body["count"].(float64); count != 0 {
		t.Fatalf("hints count = %v, want 0", body["count"])
	}
}

// countingStore records how the projection reaches storage: every read must go
// through the single-pass ProjectionEvents, never through the paged
// ListObservationPage — the paged walk (one round trip per 500 rows) was the
// bulk of the stand's 8.8 s cold projection.
type countingStore struct {
	observation.Store
	mu         sync.Mutex
	projection []observation.Filter
	listed     int
}

func (c *countingStore) ProjectionEvents(ctx context.Context, filter observation.Filter) ([]observation.Event, error) {
	c.mu.Lock()
	c.projection = append(c.projection, filter)
	c.mu.Unlock()
	return c.Store.ProjectionEvents(ctx, filter)
}

func (c *countingStore) ListObservationPage(ctx context.Context, filter observation.Filter, cursor string) (observation.Page, error) {
	c.mu.Lock()
	c.listed++
	c.mu.Unlock()
	return c.Store.ListObservationPage(ctx, filter, cursor)
}

func (c *countingStore) counts() (projection int, listed int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.projection), c.listed
}

// The projection must read the project in ONE unpaginated query, restricted to
// the projection vocabulary (noise types never reach the store) and ordered
// chronologically.
func TestKnowledgeProjectionReadsSinglePass(t *testing.T) {
	store := &countingStore{Store: memory.New()}
	s := NewServer(store, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	base := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	events := []observation.Event{
		proposedAtEvent("lighthouse", "evt-k1", "K1", "first statement", base, nil),
		lifecycleEvent("model.text_delta", "evt-noise", base.Add(time.Second), map[string]any{"delta": "x"}),
		lifecycleEvent("knowledge.confirmed", "evt-k2", base.Add(2*time.Second), map[string]any{"knowledge_id": "K1"}),
	}
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": events}); res.StatusCode != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %v", res.StatusCode, body)
	}
	res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("list status = %d, body = %v", res.StatusCode, body)
	}
	requireIDs(t, body, "K1")
	if state := body["knowledge"].([]any)[0].(map[string]any)["state"]; state != "confirmed" {
		t.Fatalf("state = %v, want confirmed", state)
	}
	projection, listed := store.counts()
	// project stream + organization scope; no org_unit chain, no shared items.
	if projection != 2 || listed != 0 {
		t.Fatalf("storage reads: ProjectionEvents = %d (want 2: project + organization), ListObservationPage = %d (want 0)", projection, listed)
	}
	filter := store.projection[0]
	if filter.Project != "lighthouse" || filter.Limit != 0 {
		t.Fatalf("filter = %+v, want project=lighthouse with no page limit", filter)
	}
	if len(filter.Types) != len(knowledgeProjectionTypes) {
		t.Fatalf("filter.Types = %v, want the full projection vocabulary", filter.Types)
	}
	for _, typ := range []string{"knowledge.proposed", "knowledge.confirmed", "hint.used"} {
		found := false
		for _, want := range filter.Types {
			found = found || want == typ
		}
		if !found {
			t.Fatalf("filter.Types missing %q: %v", typ, filter.Types)
		}
	}
}

// Shared knowledge adds exactly one single-pass read per scope: the project's
// own stream plus organization and org_unit scoped events. No paged reads.
func TestKnowledgeProjectionSharedScopesSinglePass(t *testing.T) {
	store := &countingStore{Store: memory.New()}
	s := NewServer(store, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		WithProjectUnits(func(_ context.Context, _ string) ([]string, error) { return []string{"unit-1"}, nil }),
	)
	base := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	shared := lifecycleEvent("knowledge.proposed", "evt-shared", base, map[string]any{
		"knowledge_id": "K-shared", "proposition": "shared rule", "scope_kind": "org_unit", "scope_id": "unit-1",
	})
	shared.Context.Project = "other"
	events := []observation.Event{
		proposedAtEvent("lighthouse", "evt-k1", "K1", "first statement", base, nil),
		shared,
		lifecycleEvent("knowledge.confirmed", "evt-k2", base.Add(time.Second), map[string]any{"knowledge_id": "K1"}),
	}
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": events}); res.StatusCode != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %v", res.StatusCode, body)
	}
	res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("list status = %d, body = %v", res.StatusCode, body)
	}
	requireIDs(t, body, "K1", "K-shared")
	projection, listed := store.counts()
	// project + organization + org_unit, plus the lifecycle read for K-shared
	// (born in project "other", so it is shared from the listing's view).
	if projection != 4 || listed != 0 {
		t.Fatalf("storage reads: ProjectionEvents = %d (want 4: project + organization + org_unit + shared lifecycle), ListObservationPage = %d (want 0)", projection, listed)
	}
	if store.projection[1].ScopeKind != "organization" || store.projection[2].ScopeKind != "org_unit" {
		t.Fatalf("scope reads = %q, %q; want organization then org_unit", store.projection[1].ScopeKind, store.projection[2].ScopeKind)
	}
	if got := store.projection[2].ScopeIDs; len(got) != 1 || got[0] != "unit-1" {
		t.Fatalf("org_unit read ScopeIDs = %v, want [unit-1]", got)
	}
}

// A shared item pulls its cross-project lifecycle with one extra single-pass
// read keyed by knowledge ids.
func TestKnowledgeProjectionSharedLifecycleSinglePass(t *testing.T) {
	store := &countingStore{Store: memory.New()}
	s := NewServer(store, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		WithProjectUnits(func(_ context.Context, _ string) ([]string, error) { return []string{"unit-1"}, nil }),
	)
	base := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	shared := lifecycleEvent("knowledge.proposed", "evt-shared", base, map[string]any{
		"knowledge_id": "K-shared", "proposition": "shared rule", "scope_kind": "org_unit", "scope_id": "unit-1",
	})
	shared.Context.Project = "other"
	used := lifecycleEvent("knowledge.used", "evt-used", base.Add(time.Second), map[string]any{"knowledge_id": "K-shared"})
	used.Context.Project = "other"
	events := []observation.Event{shared, used, proposedAtEvent("lighthouse", "evt-k1", "K1", "first statement", base, nil)}
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": events}); res.StatusCode != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %v", res.StatusCode, body)
	}
	res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("list status = %d, body = %v", res.StatusCode, body)
	}
	requireIDs(t, body, "K-shared", "K1")
	for _, item := range body["knowledge"].([]any) {
		entry := item.(map[string]any)
		if entry["id"] == "K-shared" && entry["reuse_count"] != float64(1) {
			t.Fatalf("K-shared reuse_count = %v, want 1 (lifecycle from the origin project must apply)", entry["reuse_count"])
		}
	}
	projection, listed := store.counts()
	if projection != 4 || listed != 0 {
		t.Fatalf("storage reads: ProjectionEvents = %d (want 4: project + organization + org_unit + shared lifecycle), ListObservationPage = %d (want 0)", projection, listed)
	}
	if ids := store.projection[3].KnowledgeIDs; len(ids) != 1 || ids[0] != "K-shared" {
		t.Fatalf("lifecycle read KnowledgeIDs = %v, want [K-shared]", ids)
	}
}
