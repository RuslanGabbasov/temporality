package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
// by a debounced invalidation (invalidateKnowledge) — as opposed to dropped
// entirely (invalidateKnowledgeNow) or left clean by an overlay ride.
func sentinelDirty(s *Server, project string) bool {
	entry, ok := s.sentinelState(project)
	return ok && entry.dirty
}

// sentinelPending counts the overlay telemetry buffered on the sentinel entry.
func sentinelPending(s *Server, project string) int {
	entry, ok := s.sentinelState(project)
	if !ok {
		return -1
	}
	return len(entry.pending)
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

// cachedEntry returns the project's cache entry as-is — for tests that run
// against the real projection instead of a planted sentinel.
func (s *Server) cachedEntry(project string) (knowledgeCacheEntry, bool) {
	s.knowledgeMu.Lock()
	defer s.knowledgeMu.Unlock()
	entry, ok := s.knowledgeCache[project]
	return entry, ok
}

// The projection consumes only knowledge lifecycle events and the four hint
// telemetry types (observation/knowledge.go ApplyHintCounters/applyTransition)
// — every other ingest batch must leave the cache clean, or an active run
// (dozens of tool/run batches per turn) keeps it permanently cold.
// knowledge.extraction.* markers are explicitly skipped by the projection and
// must not invalidate. Within the relevant types, machine-written state
// changes mark the entry dirty (one debounced recompute per window) and the
// hint telemetry trio rides the overlay into the warm entry (see
// TestIngestOverlaysHintTelemetry).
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

	// Machine-written state changes are debounced: a run's steady stream of
	// transitions marks the entry dirty instead of dropping it, so the batch
	// costs one recompute per window rather than one per event. Human-driven
	// mutations (challenge, promote, invalidate…) still drop the entry at once
	// via invalidateKnowledgeNow — those keep read-your-writes.
	debounced := []struct {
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
	for _, tc := range debounced {
		plantSentinel(s, "lighthouse")
		ingest(tc.eventType, tc.data)
		if !sentinelPresent(s, "lighthouse") || !sentinelDirty(s, "lighthouse") {
			t.Fatalf("%s must mark the project's knowledge cache dirty: the projection consumes it", tc.eventType)
		}
	}

	// The hint telemetry trio only moves counters: it lands in the entry's
	// pending overlay buffer — no dirty mark, no drop.
	overlay := []struct {
		eventType string
		data      map[string]any
	}{
		{"hint.offered", map[string]any{"hint_id": "h1", "knowledge_id": "K1"}},
		{"hint.used", map[string]any{"hint_id": "h1"}},
		{"hint.ignored", map[string]any{"hint_id": "h1"}},
	}
	for _, tc := range overlay {
		plantSentinel(s, "lighthouse")
		ingest(tc.eventType, tc.data)
		if !sentinelPresent(s, "lighthouse") || sentinelDirty(s, "lighthouse") {
			t.Fatalf("%s must ride the overlay: the entry stays warm and clean", tc.eventType)
		}
		if got := sentinelPending(s, "lighthouse"); got != 1 {
			t.Fatalf("%s must append one pending overlay event, got %d", tc.eventType, got)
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

// Machine-written state changes (knowledge.* transitions and hint.outcome
// arriving through ingest) are debounced: they mark the entry dirty but the
// read path keeps serving it for knowledgeInvalidateDebounce, so a run's
// steady stream of transitions costs ONE recompute per window instead of one
// per event (the stand: every turn's extraction emits transitions and hint
// outcomes, each drop an 8.8 s full replay — the cache never lived to be
// warm). Past the window the next read recomputes. The hint telemetry trio
// never takes this path at all — it rides the overlay (see
// TestIngestOverlayFoldsHintTelemetryWithoutRecompute) — and human-driven
// handlers bypass the debounce via invalidateKnowledgeNow.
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
	confirmed := func(eventID string) observation.Event {
		return observation.Event{
			Schema: observation.Schema, EventID: eventID, OccurredAt: time.Now().UTC(),
			Source:  observation.Source{ID: "kernel-test", Integration: "agent-kernel", Version: "1"},
			Context: observation.Context{Project: "lighthouse", Run: "run-1"},
			Type:    "knowledge.confirmed", Data: map[string]any{"knowledge_id": "K1", "reason": "verified"},
		}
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
		ingest(confirmed("evt-confirm-1"))
	if !sentinelDirty(s, "lighthouse") {
		t.Fatal("a state-change ingest must mark the cache entry dirty")
	}

	// Inside the debounce window the stale (sentinel) projection is served and
	// the entry is left in place: no recompute, no drop.
	list()
	if !sentinelDirty(s, "lighthouse") {
		t.Fatal("a read inside the debounce window must serve the stale entry, not drop it")
	}

	// A second state change must NOT restart the window: dirtySince is set
	// on the first mark only, otherwise a steady stream never reaches the
	// recompute.
	first := s.sentinelDirtySince("lighthouse")
	ingest(confirmed("evt-confirm-2"))
	if got := s.sentinelDirtySince("lighthouse"); !got.Equal(first) {
		t.Fatalf("a second mark moved dirtySince: %v -> %v", first, got)
	}

	// Hint telemetry rides the overlay, not the dirty mark: it must not move
	// dirtySince either, and it lands in the pending buffer.
	ingest(hintUsed("evt-used-1"))
	if got := s.sentinelDirtySince("lighthouse"); !got.Equal(first) {
		t.Fatalf("an overlay event moved dirtySince: %v -> %v", first, got)
	}
	if got := sentinelPending(s, "lighthouse"); got != 1 {
		t.Fatalf("hint telemetry must land in the overlay buffer, got %d pending", got)
	}

	// Age a mark past the window: the next read recomputes and the sentinel
	// is gone, replaced by the real projection with the confirmations folded in.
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
		ID       string `json:"id"`
		State    string `json:"state"`
		HintUses int    `json:"hint_uses"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("decode knowledge: %v", err)
	}
	// hint_id h1 was never offered, so the hint.used event targets nothing and
	// only the confirmation is visible; what matters here is that the
	// recompute ran and replaced the sentinel.
	if len(items) != 1 || items[0].ID != "K1" || items[0].State != "confirmed" || items[0].HintUses != 0 {
		t.Fatalf("recomputed projection = %+v, want K1 confirmed with no hint uses", items)
	}
	if sentinelDirty(s, "lighthouse") {
		t.Fatal("a fresh recompute must clear the dirty mark")
	}

	// The human path still drops the entry: a person must see their write on
	// the very next read, debounce or not.
	plantSentinel(s, "lighthouse")
	s.invalidateKnowledgeNow("lighthouse")
	if sentinelPresent(s, "lighthouse") {
		t.Fatal("invalidateKnowledgeNow must drop the entry immediately")
	}
}

// The overlay: hint telemetry ingested against a warm cache never invalidates
// it. The next read folds the buffered events into a copy of the items —
// counters move and the listing re-sorts — while the entry itself stays put
// (no recompute: computed unchanged; no drop: the entry survives). A used
// event without knowledge_id resolves through the batch's own offer.
func TestIngestOverlayFoldsHintTelemetryWithoutRecompute(t *testing.T) {
	s, _ := newCacheTestServer(t)
	base := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	events := []observation.Event{
		proposedAtEvent("lighthouse", "evt-old", "K-old", "older rule", base, nil),
		proposedAtEvent("lighthouse", "evt-new", "K-new", "newer rule", base.Add(time.Hour), nil),
	}
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": events}); res.StatusCode != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %v", res.StatusCode, body)
	}
	decode := func(body map[string]any) []struct {
		ID         string `json:"id"`
		HintOffers int    `json:"hint_offers"`
		HintUses   int    `json:"hint_uses"`
		ReuseCount int    `json:"reuse_count"`
	} {
		t.Helper()
		raw, _ := json.Marshal(body["knowledge"])
		var items []struct {
			ID         string `json:"id"`
			HintOffers int    `json:"hint_offers"`
			HintUses   int    `json:"hint_uses"`
			ReuseCount int    `json:"reuse_count"`
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			t.Fatalf("decode knowledge: %v", err)
		}
		return items
	}
	list := func() map[string]any {
		t.Helper()
		res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("list status = %d", res.StatusCode)
		}
		return body
	}

	// Warm the cache and pin the pre-overlay order: newer first.
	if items := decode(list()); len(items) != 2 || items[0].ID != "K-new" || items[0].HintOffers != 0 {
		t.Fatalf("warm list = %+v, want [K-new K-old] with no offers", items)
	}
	before, ok := s.cachedEntry("lighthouse")
	if !ok {
		t.Fatal("warm cache entry missing")
	}
	offer := func(eventID, hintID, knowledgeID string, at time.Time) observation.Event {
		return observation.Event{
			Schema: observation.Schema, EventID: eventID, OccurredAt: at,
			Source:  observation.Source{ID: "kernel-test", Integration: "agent-kernel", Version: "1"},
			Context: observation.Context{Project: "lighthouse", Run: "run-1"},
			Type:    "hint.offered", Data: map[string]any{"hint_id": hintID, "knowledge_id": knowledgeID},
		}
	}
	batch := []observation.Event{
		// K-old is offered twice and then USED (the used event carries no
		// knowledge_id — it must resolve through the batch's own offer of the
		// same hint), making it the newest item despite the older proposal.
		offer("evt-offer-1", "h1", "K-old", base.Add(2*time.Hour)),
		offer("evt-offer-2", "h2", "K-new", base.Add(2*time.Hour).Add(time.Minute)),
		offer("evt-offer-3", "h3", "K-old", base.Add(2*time.Hour).Add(2*time.Minute)),
		func() observation.Event {
			e := offer("evt-use-1", "h1", "K-old", base.Add(2*time.Hour).Add(3*time.Minute))
			e.Type = "hint.used"
			delete(e.Data, "knowledge_id")
			return e
		}(),
	}
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": batch}); res.StatusCode != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %v", res.StatusCode, body)
	}
	// The ingest must not touch the entry beyond the overlay buffer.
	after, ok := s.cachedEntry("lighthouse")
	if !ok || !after.computed.Equal(before.computed) || after.dirty || len(after.pending) != 4 {
		t.Fatalf("ingest must only buffer overlay events: dirty = %v, pending = %d, ok = %v", after.dirty, len(after.pending), ok)
	}
	// The read folds: counters applied, order re-sorted (K-old now newest),
	// and no replay happened (computed unchanged).
	items := decode(list())
	if len(items) != 2 || items[0].ID != "K-old" || items[1].ID != "K-new" {
		t.Fatalf("folded order = %+v, want K-old first (its use is the newest update)", items)
	}
	if items[0].HintOffers != 2 || items[0].HintUses != 1 || items[0].ReuseCount != 1 || items[1].HintOffers != 1 {
		t.Fatalf("folded counters = %+v, want K-old offered×2 used×1, K-new offered×1", items)
	}
	entry, ok := s.cachedEntry("lighthouse")
	if !ok || !entry.computed.Equal(before.computed) {
		t.Fatalf("fold must not recompute: computed %v -> %v", before.computed, entry.computed)
	}
	if len(entry.pending) != 0 {
		t.Fatalf("fold must drain the overlay buffer, %d events left", len(entry.pending))
	}
	// The cached slice must never be mutated in place: the serve captured
	// before the fold still shows the pre-fold counters and order.
	if before.items[0].ID != "K-new" || before.items[0].HintOffers != 0 {
		t.Fatalf("the fold must copy, not mutate the shared slice: pre-fold entry = %+v", before.items)
	}
	// (The concurrent invariant is enforced by the -race tripwire:
	// TestKnowledgeCacheSortedOnceConcurrentReadSafe interleaves folds with
	// concurrent readers.)
}

// Overlay events that resolve to nothing (unknown knowledge_id, a used event
// whose hint was never offered) are skipped by the fold — they would apply
// nothing in a full replay either — without disturbing the entry.
func TestIngestOverlaySkipsUnresolvableTelemetry(t *testing.T) {
	s, _ := newCacheTestServer(t)
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{
		"events": []observation.Event{proposedEvent("lighthouse", "evt-k1", "K1", "the only rule")},
	}); res.StatusCode != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %v", res.StatusCode, body)
	}
	if res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil); res.StatusCode != http.StatusOK {
		t.Fatalf("warm list status = %d, body = %v", res.StatusCode, body)
	}
	batch := []observation.Event{
		func() observation.Event {
			e := proposedEvent("lighthouse", "evt-orphan-offer", "K-missing", "irrelevant")
			e.Type = "hint.offered"
			e.Data = map[string]any{"hint_id": "hx", "knowledge_id": "K-missing"}
			return e
		}(),
		{
			Schema: observation.Schema, EventID: "evt-orphan-used", OccurredAt: time.Now().UTC(),
			Source:  observation.Source{ID: "kernel-test", Integration: "agent-kernel", Version: "1"},
			Context: observation.Context{Project: "lighthouse", Run: "run-1"},
			Type:    "hint.used", Data: map[string]any{"hint_id": "h-never-offered"},
		},
	}
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": batch}); res.StatusCode != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %v", res.StatusCode, body)
	}
	if res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil); res.StatusCode != http.StatusOK {
		t.Fatalf("post-fold list status = %d, body = %v", res.StatusCode, body)
	}
	entry, ok := s.cachedEntry("lighthouse")
	if !ok {
		t.Fatal("a fold with no applicable events must keep the entry")
	}
	if len(entry.pending) != 0 {
		t.Fatalf("the fold must consume pending even when nothing applies, %d left", len(entry.pending))
	}
	if len(entry.items) != 1 || entry.items[0].ID != "K1" || entry.items[0].HintOffers != 0 || entry.items[0].HintUses != 0 {
		t.Fatalf("unresolvable telemetry must not move counters: %+v", entry.items)
	}
}

// Past knowledgeOverlayCap the overlay falls back to the debounced-dirty path:
// the buffer is dropped and the entry marked dirty, so one recompute replays
// the whole backlog — a telemetry flood must not pin unbounded memory.
func TestIngestOverlayOverflowFallsBackToDebounce(t *testing.T) {
	s, _ := newCacheTestServer(t)
	if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{
		"events": []observation.Event{proposedEvent("lighthouse", "evt-k1", "K1", "the only rule")},
	}); res.StatusCode != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %v", res.StatusCode, body)
	}
	if res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil); res.StatusCode != http.StatusOK {
		t.Fatalf("warm list status = %d, body = %v", res.StatusCode, body)
	}
	// Swap in a sentinel so the flood rides a known entry (the real projection
	// was computed by the warm read; K1 stays in the store for the final
	// replay check).
	plantSentinel(s, "lighthouse")
	offer := func(i int) observation.Event {
		return observation.Event{
			Schema: observation.Schema, EventID: fmt.Sprintf("evt-flood-%06d", i), OccurredAt: time.Now().UTC(),
			Source:  observation.Source{ID: "kernel-test", Integration: "agent-kernel", Version: "1"},
			Context: observation.Context{Project: "lighthouse", Run: "run-1"},
			Type:    "hint.offered", Data: map[string]any{"hint_id": fmt.Sprintf("hf-%d", i), "knowledge_id": "K1"},
		}
	}
	// doJSON's ingest accepts at most 100 events per request — chunk the flood.
	ingestChunked := func(events []observation.Event) {
		t.Helper()
		for start := 0; start < len(events); start += 100 {
			end := start + 100
			if end > len(events) {
				end = len(events)
			}
			if res, body := doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": events[start:end]}); res.StatusCode != http.StatusOK {
				t.Fatalf("flood ingest status = %d, body = %v", res.StatusCode, body)
			}
		}
	}
	// Fill the buffer to exactly the cap (100 events per request)...
	first := make([]observation.Event, knowledgeOverlayCap)
	for i := range first {
		first[i] = offer(i)
	}
	ingestChunked(first)
	if got := sentinelPending(s, "lighthouse"); got != knowledgeOverlayCap {
		t.Fatalf("pending = %d, want %d", got, knowledgeOverlayCap)
	}
	// ...then overflow with one more: the buffer is dropped, the entry goes
	// dirty.
	ingestChunked([]observation.Event{offer(knowledgeOverlayCap)})
	if !sentinelDirty(s, "lighthouse") {
		t.Fatal("an overlay overflow must mark the entry dirty")
	}
	if got := sentinelPending(s, "lighthouse"); got != 0 {
		t.Fatalf("an overlay overflow must drop the buffer, %d events left", got)
	}
	// The next read past the debounce window replays everything: the real
	// projection carries the full offer count.
	s.knowledgeMu.Lock()
	entry := s.knowledgeCache["lighthouse"]
	entry.dirtySince = time.Now().Add(-knowledgeInvalidateDebounce - time.Second)
	s.knowledgeCache["lighthouse"] = entry
	s.knowledgeMu.Unlock()
	res, body := doJSON(t, s, "GET", "/v1/observations/knowledge?project=lighthouse", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("post-overflow list status = %d", res.StatusCode)
	}
	raw, _ := json.Marshal(body["knowledge"])
	var items []struct {
		ID         string `json:"id"`
		HintOffers int    `json:"hint_offers"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("decode knowledge: %v", err)
	}
	total := knowledgeOverlayCap + 1
	if len(items) != 1 || items[0].ID != "K1" || items[0].HintOffers != total {
		t.Fatalf("replayed projection = %+v, want K1 with %d offers", items, total)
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
		// knowledge transitions mark it dirty, hint telemetry folds into the
		// warm entry — all while readers run. The fold path is the dangerous
		// one for the shared-slice invariant, so it runs every iteration.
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
			offer := observation.Event{
				Schema: observation.Schema, EventID: fmt.Sprintf("evt-offer-%d-%06d", time.Now().UnixNano(), i), OccurredAt: time.Now().UTC(),
				Source:  observation.Source{ID: "kernel-test", Integration: "agent-kernel", Version: "1"},
				Context: observation.Context{Project: "lighthouse", Run: "run-1"},
				Type:    "hint.offered", Data: map[string]any{"hint_id": fmt.Sprintf("hr-%d-%d", time.Now().UnixNano(), i), "knowledge_id": "K-a"},
			}
			doJSON(t, s, "POST", "/v1/observations/events", map[string]any{"events": []observation.Event{offer}})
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
