package httpapi

// Per-route request accounting for load attribution (docs/resilience-and-
// scale.md §НТ): a campaign melts the journal without ever showing WHICH
// route did it — CPU profiles come later, these counters come first. They
// ride the main handler chain and are exposed as JSON on the debug listener
// (JOURNAL_DEBUG_ADDR, off by default) next to net/http/pprof.

import (
	"encoding/json"
	"net/http"
	"sort"
	"sync"
	"time"
)

// routeCounter is one route's running totals. Durations are wall-clock
// handler time; MaxNS is the slowest single request in the window.
type routeCounter struct {
	Requests int64 `json:"requests"`
	Errors4x int64 `json:"errors_4xx"`
	Errors5x int64 `json:"errors_5xx"`
	TotalNS  int64 `json:"total_ns"`
	MaxNS    int64 `json:"max_ns"`
}

// endpointCounters totals requests per route pattern. Keyed by the Go 1.22
// mux pattern ("GET /v1/observations/events"), so unmatched requests land on
// "unmatched" — a flood of those is itself a finding.
type endpointCounters struct {
	mu      sync.Mutex
	started time.Time
	byRoute map[string]*routeCounter
	// unmatchedPaths tallies the paths behind the "unmatched" row — requests
	// that reached the mux but matched no route (method mismatches, stale
	// clients polling removed endpoints). Capped: a scanner must not grow
	// this map forever.
	unmatchedPaths map[string]int64
	// subsystem: счётчики подсистемы Event Ledger (§16 метрики):
	// events received/dropped/duplicates, latency обработки/снапшота,
	// reconnect count (возобновление потока событий с курсора).
	subsystem subsystemCounters
	// projections — источник счётчиков инкрементальных проекций (§8.2),
	// подключается сервером после сборки кэша.
	projections func() any
}

// subsystemCounters — метрики подсистемы (§16 предыдущего ТЗ Observability):
// минимально честный набор без переписывания учёта маршрутов выше.
type subsystemCounters struct {
	// EventsAccepted / EventsDropped / EventsDuplicates — получено,
	// отвергнуто («dropped») и повторно доставлено («duplicates») событий.
	EventsAccepted   int64 `json:"events_received"`
	EventsDropped    int64 `json:"events_dropped"`
	EventsDuplicates int64 `json:"events_duplicates"`
	// IngestNS/IngestMaxNS — latency обработки (приём пакета событий).
	IngestCount   int64 `json:"ingest_requests"`
	IngestTotalNS int64 `json:"ingest_total_ns"`
	IngestMaxNS   int64 `json:"ingest_max_ns"`
	// SnapshotNS — latency снапшота (агрегат Activity Snapshot).
	SnapshotCount   int64 `json:"snapshot_requests"`
	SnapshotTotalNS int64 `json:"snapshot_total_ns"`
	SnapshotMaxNS   int64 `json:"snapshot_max_ns"`
	// StreamResumes — reconnect count: чтения потока событий с курсора
	// (клиент вернулся после разрыва и продолжает без потерь).
	StreamResumes int64 `json:"stream_resumes"`
}

// maxTrackedUnmatched bounds the path map; past it new paths land nowhere
// (the counter row still counts them) until the process restarts.
const maxTrackedUnmatched = 1024

func newEndpointCounters() *endpointCounters {
	return &endpointCounters{started: time.Now(), byRoute: map[string]*routeCounter{}, unmatchedPaths: map[string]int64{}}
}

// setProjectionStats подключает источник счётчиков инкрементальных проекций.
func (c *endpointCounters) setProjectionStats(provider func() any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.projections = provider
}

// recordEventIngest учитывает судьбу одного события приёма (§16).
func (c *endpointCounters) recordEventIngest(accepted, duplicate, rejected bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if accepted {
		c.subsystem.EventsAccepted++
	}
	if duplicate {
		c.subsystem.EventsDuplicates++
	}
	if rejected {
		c.subsystem.EventsDropped++
	}
}

// recordIngestLatency — latency обработки пакета событий.
func (c *endpointCounters) recordIngestLatency(elapsed time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subsystem.IngestCount++
	c.subsystem.IngestTotalNS += int64(elapsed)
	if int64(elapsed) > c.subsystem.IngestMaxNS {
		c.subsystem.IngestMaxNS = int64(elapsed)
	}
}

// recordSnapshot — latency снапшота Activity (§16).
func (c *endpointCounters) recordSnapshot(elapsed time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subsystem.SnapshotCount++
	c.subsystem.SnapshotTotalNS += int64(elapsed)
	if int64(elapsed) > c.subsystem.SnapshotMaxNS {
		c.subsystem.SnapshotMaxNS = int64(elapsed)
	}
}

// recordStreamResume — reconnect count: продолжение потока событий с курсора.
func (c *endpointCounters) recordStreamResume() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subsystem.StreamResumes++
}

// statusRecorder captures the response code the handler wrote. Header-only
// replies (401 gates) and bodyless writes both land here.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// middleware accounts requests that reach the mux. It must sit INSIDE the
// auth gate: the gate wraps requests with r.WithContext, and ServeMux sets
// Pattern on that copy — an outer middleware reads the original, whose
// Pattern stays empty, and every authorized call looks unmatched (the
// v2026.2.5 counters misattributed the whole event traffic that way).
func (c *endpointCounters) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		elapsed := time.Since(start)
		route := r.Pattern
		if route == "" {
			route = "unmatched"
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if route == "unmatched" {
			// Query string dropped: it carries cursors and filters, not identity.
			path := r.URL.Path
			if len(path) > 120 {
				path = path[:120] + "…"
			}
			if _, tracked := c.unmatchedPaths[path]; tracked || len(c.unmatchedPaths) < maxTrackedUnmatched {
				c.unmatchedPaths[path]++
			}
		}
		counter := c.byRoute[route]
		if counter == nil {
			counter = &routeCounter{}
			c.byRoute[route] = counter
		}
		counter.Requests++
		switch {
		case rec.status >= 500:
			counter.Errors5x++
		case rec.status >= 400:
			counter.Errors4x++
		}
		counter.TotalNS += int64(elapsed)
		if int64(elapsed) > counter.MaxNS {
			counter.MaxNS = int64(elapsed)
		}
	})
}

// routeReport is one row of the snapshot, totals plus derived load numbers a
// human scans directly: mean_ms and the share of the window's total time.
type routeReport struct {
	Route    string  `json:"route"`
	Requests int64   `json:"requests"`
	Errors4x int64   `json:"errors_4xx"`
	Errors5x int64   `json:"errors_5xx"`
	MeanMS   float64 `json:"mean_ms"`
	MaxMS    float64 `json:"max_ms"`
	TotalS   float64 `json:"total_s"`
}

// snapshot returns the counters sorted by cumulative handler time — the top
// row is the current prime suspect, not the noisiest route.
func (c *endpointCounters) snapshot() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	rows := make([]routeReport, 0, len(c.byRoute))
	for route, counter := range c.byRoute {
		mean := 0.0
		if counter.Requests > 0 {
			mean = float64(counter.TotalNS) / float64(counter.Requests) / 1e6
		}
		rows = append(rows, routeReport{
			Route:    route,
			Requests: counter.Requests,
			Errors4x: counter.Errors4x,
			Errors5x: counter.Errors5x,
			MeanMS:   mean,
			MaxMS:    float64(counter.MaxNS) / 1e6,
			TotalS:   float64(counter.TotalNS) / 1e9,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].TotalS > rows[j].TotalS })
	type pathMatch struct {
		Path     string `json:"path"`
		Requests int64  `json:"requests"`
	}
	top := make([]pathMatch, 0, len(c.unmatchedPaths))
	for path, requests := range c.unmatchedPaths {
		top = append(top, pathMatch{Path: path, Requests: requests})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].Requests > top[j].Requests })
	if len(top) > 10 {
		top = top[:10]
	}
	// Метрики подсистемы (§16): события, latency, reconnect + счётчики
	// инкрементальных проекций (§8.2), если подключены.
	subsystem := map[string]any{
		"events_received":   c.subsystem.EventsAccepted,
		"events_dropped":    c.subsystem.EventsDropped,
		"events_duplicates": c.subsystem.EventsDuplicates,
		"ingest_mean_ms":    meanMS(c.subsystem.IngestTotalNS, c.subsystem.IngestCount),
		"ingest_max_ms":     float64(c.subsystem.IngestMaxNS) / 1e6,
		"snapshot_mean_ms":  meanMS(c.subsystem.SnapshotTotalNS, c.subsystem.SnapshotCount),
		"snapshot_max_ms":   float64(c.subsystem.SnapshotMaxNS) / 1e6,
		"stream_resumes":    c.subsystem.StreamResumes,
	}
	result := map[string]any{"uptime_s": time.Since(c.started).Seconds(), "routes": rows, "unmatched_top": top, "subsystem": subsystem}
	if c.projections != nil {
		result["projections"] = c.projections()
	}
	return result
}

// meanMS — средняя длительность в миллисекундах (0 без замеров).
func meanMS(totalNS, count int64) float64 {
	if count == 0 {
		return 0
	}
	return float64(totalNS) / float64(count) / 1e6
}

// gateMiddleware sits OUTSIDE the auth gate and accounts only what the gate
// rejects (401/403) — everything else is already counted inside. A storm of
// rejected tokens must stay visible without polluting the route rows.
func (c *endpointCounters) gateMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if rec.status != http.StatusUnauthorized && rec.status != http.StatusForbidden {
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		counter := c.byRoute["gate-rejected"]
		if counter == nil {
			counter = &routeCounter{}
			c.byRoute["gate-rejected"] = counter
		}
		counter.Requests++
		counter.Errors4x++
	})
}

// writeCounters renders the snapshot for the debug listener.
func (c *endpointCounters) writeCounters(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(c.snapshot())
}
