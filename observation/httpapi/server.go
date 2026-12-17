// Package httpapi serves the Temporality observation journal API: the
// universal event ingestion endpoint, knowledge projection and hint
// retrieval. Handlers carry the exact semantics they had inside the FRP
// runtime server (era 1) at the moment of extraction.
package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/activity"
)

type Server struct {
	store observation.Store
	gate  *controlplane.Gate
	log   *slog.Logger
	now   func() time.Time
	// projectUnits resolves a project to the org-unit chain its visibility
	// covers (the project's own units plus all their ancestors). Shared
	// org_unit-scoped knowledge is only offered to projects whose chain
	// contains the knowledge's scope unit (docs/knowledge-evolution.md §5–6).
	projectUnits func(ctx context.Context, project string) ([]string, error)
	// unitExists validates org-unit IDs on scope promotion. Both hooks are
	// optional: without them the journal serves project-local and
	// organization-scoped knowledge, but org_unit targeting is unavailable.
	unitExists func(ctx context.Context, unitID string) bool
	// topicAliases resolves the project's judge-normalized area map. Optional:
	// without it areas render with their raw topic/entity values.
	topicAliases func(ctx context.Context, project string) (map[string]AreaAlias, error)
	// humanFactors resolves the HAB estimate coefficients. Optional.
	humanFactors func(ctx context.Context) (observation.HumanFactors, error)
	// runVisibility resolves the run-initiator scope of a principal (docs/
	// activity-scoping.md, the operator model). Optional: without the hook the
	// journal does not restrict runs (single-binary/dev). Fails CLOSED on
	// resolver errors — a broken resolver must not widen visibility.
	runVisibility func(ctx context.Context, p controlplane.Principal) ([]string, error)
	// counters: per-route request accounting, read by the debug listener.
	counters *endpointCounters
	// projections: инкрементальные проекции Activity UI (§8.2) — checkpoint,
	// применение новых событий и периодическая сверка с полным replay. Полный
	// replay остаётся контрольным способом (Fold/ProjectionEvents).
	projections *activity.ProjectionCache
	// handler: the middleware-wrapped mux, built by NewServer.
	handler http.Handler
	// knowledge projection cache (project → visible+aliased items), TTL-bound
	// and invalidated by the knowledge-mutating handlers. Guarded by its own
	// mutex: the projection is the journal's most expensive read path.
	knowledgeMu    sync.Mutex
	knowledgeCache map[string]knowledgeCacheEntry
	// knowledgeLocks serializes projection recomputes PER PROJECT: parallel
	// computes of the same corpus multiply the scan cost and saturate the
	// journal (see cachedKnowledge). Per project, not global: the global lock
	// let one pathological project's minutes-long recompute hold every other
	// project's hints and listings hostage — every web chat priming queues
	// behind a corpus it never shares.
	knowledgeLocks map[string]*sync.Mutex
}

// Option customizes the journal server.
type Option func(*Server)

// WithProjectUnits wires the project → org-unit-chain resolver used for
// shared-knowledge visibility. The resolver must return the project's own
// units and every ancestor; an error degrades to project-only visibility.
func WithProjectUnits(fn func(ctx context.Context, project string) ([]string, error)) Option {
	return func(s *Server) { s.projectUnits = fn }
}

// WithUnitExists wires org-unit existence validation for scope promotion.
func WithUnitExists(fn func(ctx context.Context, unitID string) bool) Option {
	return func(s *Server) { s.unitExists = fn }
}

// AreaAlias is one judge decision about a raw topic/entity value: which
// canonical area it belongs to (empty = keep as-is) or that it is not an
// area at all (hidden). Applied when aggregating areas and facets; the
// knowledge records themselves stay untouched.
type AreaAlias struct {
	Canonical string `json:"canonical,omitempty"`
	Hidden    bool   `json:"hidden,omitempty"`
}

// WithTopicAliases wires the project → alias-map reader (the normalized map
// the kernel's judge sweep stores in the workspace KV). An error or a nil
// hook degrades to raw values — normalization is a lens, never a hard
// dependency.
func WithTopicAliases(fn func(ctx context.Context, project string) (map[string]AreaAlias, error)) Option {
	return func(s *Server) { s.topicAliases = fn }
}

// WithHumanFactors wires the human-attention estimate coefficients for the
// health stats (docs/supervisor-model.md §5). Nil or an error degrades to the
// built-in defaults.
func WithHumanFactors(fn func(ctx context.Context) (observation.HumanFactors, error)) Option {
	return func(s *Server) { s.humanFactors = fn }
}

// WithRunVisibility wires the principal → allowed-run-initiators resolver
// (docs/activity-scoping.md, the operator visibility model). Nil result = no
// restriction (admin); empty non-nil = the principal sees no runs. A missing
// hook keeps the journal open (single-binary/dev stores); a resolver error
// degrades to the empty scope — visibility must fail closed.
func WithRunVisibility(fn func(ctx context.Context, p controlplane.Principal) ([]string, error)) Option {
	return func(s *Server) { s.runVisibility = fn }
}

// WithProjectionCheckpoints подключает персист checkpoint-маркеров
// инкрементальных проекций (§8.2 «восстановление после рестарта»). Без опции
// используется activity.CheckpointStoreFromEnv (env
// TEMPORALITY_PROJECTION_CHECKPOINT_DIR), иначе кэш живёт в памяти.
func WithProjectionCheckpoints(store activity.CheckpointStore) Option {
	return func(s *Server) {
		s.projections = activity.NewProjectionCache(
			activity.WithProjectionLog(s.log),
			activity.WithProjectionCheckpoints(store),
		)
	}
}

// humanFactorsFor resolves the coefficients with the documented fallback:
// a missing hook or a failed read never breaks the dashboard.
func (s *Server) humanFactorsFor(ctx context.Context) observation.HumanFactors {
	if s.humanFactors == nil {
		return observation.DefaultHumanFactors
	}
	factors, err := s.humanFactors(ctx)
	if err != nil {
		s.log.Warn("load human factors; using defaults", "error", err)
		return observation.DefaultHumanFactors
	}
	return factors
}

// applyAreaAliases rewrites the topic/entity lists through the alias map:
// hidden values are dropped, aliased values collapse into their canonical
// name. Duplicate entries after the mapping are removed; order of survivors
// is preserved.
func applyAreaAliases(items []observation.Knowledge, aliases map[string]AreaAlias) []observation.Knowledge {
	if len(aliases) == 0 || items == nil {
		return items
	}
	remap := func(values []string) []string {
		if len(values) == 0 {
			return nil
		}
		result := make([]string, 0, len(values))
		seen := make(map[string]bool, len(values))
		for _, value := range values {
			alias, ok := aliases[strings.ToLower(strings.TrimSpace(value))]
			if ok && alias.Hidden {
				continue
			}
			if ok && alias.Canonical != "" {
				value = alias.Canonical
			}
			trimmed := strings.TrimSpace(value)
			if trimmed == "" || seen[trimmed] {
				continue
			}
			seen[trimmed] = true
			result = append(result, trimmed)
		}
		if len(result) == 0 {
			return nil
		}
		return result
	}
	for i := range items {
		items[i].Topics = remap(items[i].Topics)
		items[i].Entities = remap(items[i].Entities)
	}
	return items
}

// NewServer builds the journal API server with access to its non-handler
// surfaces (the debug counters). New is the handler-only convenience form.
func NewServer(store observation.Store, log *slog.Logger, gate *controlplane.Gate, opts ...Option) *Server {
	s := &Server{store: store, gate: gate, log: log, now: time.Now, knowledgeCache: map[string]knowledgeCacheEntry{}}
	for _, opt := range opts {
		opt(s)
	}
	counters := newEndpointCounters()
	s.counters = counters
	if s.projections == nil {
		// Инкрементальные проекции (§8.2): персист checkpoint — либо сам store
		// (например, БД с реализацией activity.CheckpointStore), либо файловый
		// каталог из env; без них — честный in-memory кэш (рестарт = rebuild).
		cacheOpts := []activity.ProjectionCacheOption{activity.WithProjectionLog(log)}
		if persistent, ok := store.(activity.CheckpointStore); ok {
			cacheOpts = append(cacheOpts, activity.WithProjectionCheckpoints(persistent))
		}
		s.projections = activity.NewProjectionCache(cacheOpts...)
	}
	counters.setProjectionStats(func() any { return s.projections.Stats() })
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("POST /v1/observations/events", s.appendObservations)
	mux.HandleFunc("GET /v1/observations/events", s.listObservations)
	mux.HandleFunc("GET /v1/observations/events/{id...}", s.getObservationEvent)
	mux.HandleFunc("GET /v1/observations/stats/health", s.observationHealthStats)
	mux.HandleFunc("GET /v1/observations/knowledge", s.listObservationKnowledge)
	mux.HandleFunc("GET /v1/observations/knowledge/resolve", s.resolveObservationKnowledge)
	mux.HandleFunc("POST /v1/observations/knowledge/resolve-batch", s.resolveObservationKnowledgeBatch)
	mux.HandleFunc("GET /v1/observations/knowledge/diff", s.diffKnowledge)
	mux.HandleFunc("GET /v1/observations/knowledge/chain", s.knowledgeChain)
	mux.HandleFunc("GET /v1/observations/runs/state", s.runState)
	mux.HandleFunc("GET /v1/observations/runs/compare", s.compareRuns)
	mux.HandleFunc("GET /v1/observations/runs/activity", s.runActivity)
	mux.HandleFunc("GET /v1/observations/runs/activity/events", s.runActivityEvents)
	mux.HandleFunc("GET /v1/observations/runs/focus", s.runFocus)
	mux.HandleFunc("GET /v1/observations/runs/health", s.runHealth)
	mux.HandleFunc("GET /v1/observations/runs/graph", s.runGraph)
	mux.HandleFunc("GET /v1/observations/runs/supervisor", s.runSupervisor)
	mux.HandleFunc("POST /v1/observations/knowledge/invalidate", s.invalidateObservationKnowledge)
	mux.HandleFunc("POST /v1/observations/knowledge/challenge", s.challengeObservationKnowledge)
	mux.HandleFunc("POST /v1/observations/knowledge/bulk", s.bulkObservationKnowledge)
	mux.HandleFunc("POST /v1/observations/knowledge/relations/dismiss", s.dismissKnowledgeRelation)
	mux.HandleFunc("POST /v1/observations/knowledge/promote", s.promoteObservationKnowledge)
	mux.HandleFunc("POST /v1/observations/knowledge/explore", s.exploreObservationKnowledge)
	mux.HandleFunc("POST /v1/observations/hints", s.activateObservationHints)
	mux.HandleFunc("PUT /v1/observations/knowledge/embeddings", s.putKnowledgeEmbeddings)
	mux.HandleFunc("GET /v1/observations/knowledge/embeddings/missing", s.getKnowledgeEmbeddingGaps)
	mux.HandleFunc("GET /v1/observations/knowledge/embeddings/neighbors", s.getKnowledgeEmbeddingNeighbors)
	mux.HandleFunc("GET /v1/observations/knowledge/embeddings/map", s.getKnowledgeEmbeddingMap)
	mux.HandleFunc("GET /v1/observations/hints/effectiveness", s.getHintEffectiveness)
	s.handler = logRequests(log, s.gate.Authenticate(counters.gateMiddleware(counters.middleware(mux))))
	return s
}

// ServeHTTP delegates to the middleware-wrapped mux (NewServer wires it).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

// New serves the journal API. A nil gate disables authentication (local
// development); team deployments pass a gate configured from
// JOURNAL_AUTH_TOKENS.
func New(store observation.Store, log *slog.Logger, gate *controlplane.Gate, opts ...Option) http.Handler {
	return NewServer(store, log, gate, opts...)
}

// DebugCounters serves the per-route request accounting for the journal's
// debug listener (JOURNAL_DEBUG_ADDR). Public so main can wire it next to
// net/http/pprof without exposing either on the authenticated API.
func (s *Server) DebugCounters() http.Handler {
	return http.HandlerFunc(s.counters.writeCounters)
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "temporality-journal"})
}

func logRequests(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		log.Info("request", "method", r.Method, "path", r.URL.Path, "remote", r.RemoteAddr)
	})
}

type observationBatch struct {
	Events []observation.Event `json:"events"`
}

type observationIngestResult struct {
	Accepted int                      `json:"accepted"`
	Repeated int                      `json:"repeated"`
	Results  []observationEventResult `json:"results"`
}

type observationEventResult struct {
	SourceID string `json:"source_id"`
	EventID  string `json:"event_id"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
}

func (s *Server) appendObservations(w http.ResponseWriter, r *http.Request) {
	var input observationBatch
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if len(input.Events) == 0 || len(input.Events) > 100 {
		writeError(w, http.StatusUnprocessableEntity, errors.New("events must contain between 1 and 100 items"))
		return
	}
	for i := range input.Events {
		// Second line of defense (docs/secrets-management.md §4.3): recognized
		// secret patterns are rewritten before validation and storage, so a
		// leaked token in a tool output never lands in the journal.
		observation.RedactEvent(&input.Events[i])
		if err := input.Events[i].Validate(); err != nil {
			writeError(w, http.StatusUnprocessableEntity, errors.New("events["+strconv.Itoa(i)+"]: "+err.Error()))
			return
		}
	}
	projects := make([]string, 0, len(input.Events))
	seen := map[string]bool{}
	for _, event := range input.Events {
		if project := event.Context.Project; project != "" && !seen[project] {
			seen[project] = true
			projects = append(projects, project)
		}
	}
	if !s.gate.Allow(w, r, controlplane.RoleWriter, projects...) {
		return
	}
	result := observationIngestResult{Results: make([]observationEventResult, 0, len(input.Events))}
	partialFailure := false
	ingestStarted := time.Now()
	// The two buckets partition the projection-relevant ingest by cache
	// strategy: machine-written state changes mark the entry dirty (one
	// debounced recompute per window), the hint telemetry trio is collected per
	// project to be folded into the warm entry without any recompute (see
	// overlayHintTelemetry).
	stateChangeProjects := map[string]bool{}
	hintOverlayProjects := map[string][]observation.Event{}
	for _, event := range input.Events {
		event.ReceivedAt = s.now().UTC()
		inserted, err := s.store.AppendObservation(r.Context(), event)
		if inserted && err == nil && event.Context.Project != "" && affectsKnowledgeProjection(event.Type) {
			if hintOverlayEvent(event.Type) {
				hintOverlayProjects[event.Context.Project] = append(hintOverlayProjects[event.Context.Project], event)
			} else {
				stateChangeProjects[event.Context.Project] = true
			}
		}
		entry := observationEventResult{SourceID: event.Source.ID, EventID: event.EventID}
		switch {
		case err != nil:
			entry.Status = "rejected"
			if errors.Is(err, observation.ErrConflict) {
				entry.Error = observation.ErrConflict.Error()
			} else {
				entry.Error = "storage error"
			}
			partialFailure = true
			s.counters.recordEventIngest(false, false, true)
		case inserted:
			entry.Status = "accepted"
			result.Accepted++
			s.counters.recordEventIngest(true, false, false)
		default:
			entry.Status = "repeated"
			result.Repeated++
			s.counters.recordEventIngest(false, true, false)
		}
		result.Results = append(result.Results, entry)
	}
	s.counters.recordIngestLatency(time.Since(ingestStarted))
	// Инвалидация инкрементальных проекций по новым событиям (§8.2): поздняя
	// вставка раньше позиции курсора сбрасывает кэш run немедленно, обычное
	// продолжение подхватывается следующим инкрементом бесплатно.
	s.projections.NotifyAppended(input.Events...)
	status := http.StatusOK
	if partialFailure {
		status = http.StatusMultiStatus
	}
	// Only batches carrying projection-relevant events touch the project's
	// cache (affectsKnowledgeProjection): during an active run most batches
	// are tool/run telemetry the projection never reads, and a per-batch drop
	// kept the cache permanently cold. Within the relevant ones, machine
	// state changes (knowledge.*, hint.outcome) mark the entry dirty — a
	// steady run stream costs one recompute per debounce window — and the
	// hint telemetry trio rides the overlay into the warm entry without a
	// recompute at all. Human-driven mutations (challenge, promote,
	// invalidate…) bypass both paths via invalidateKnowledgeNow in their own
	// handlers.
	for project := range stateChangeProjects {
		s.invalidateKnowledge(project)
	}
	for project, events := range hintOverlayProjects {
		s.overlayHintTelemetry(project, events)
	}
	// Shared-scope events (proposals born shared, promotions) change what
	// every project sees — a per-project debounce would leave stale neighbors,
	// so these drop the whole map at once.
	for _, event := range input.Events {
		if strings.HasPrefix(event.Type, "knowledge.") && (event.Data["scope_kind"] == "organization" || event.Data["scope_kind"] == "org_unit" || event.Type == "knowledge.promoted") {
			s.invalidateAllKnowledge()
			break
		}
	}
	writeJSON(w, status, result)
}

// actorScope resolves the principal's run-visibility scope. The second
// return is false when runs are unrestricted (admin, service principal, or
// no hook wired). Resolver errors fail CLOSED: the caller gets an empty
// scope and sees no runs until the resolver recovers.
func (s *Server) actorScope(ctx context.Context, p controlplane.Principal) ([]string, bool) {
	if s.runVisibility == nil {
		return nil, false
	}
	if p.Role >= controlplane.RoleAdmin {
		return nil, false
	}
	// Service principals (kernel loopback, static env tokens) have no user —
	// the runtime must not depend on one person's visibility.
	if p.UserID == "" {
		return nil, false
	}
	actors, err := s.runVisibility(ctx, p)
	if err != nil {
		s.log.Warn("run visibility resolver failed; failing closed", "error", err, "user", p.UserID)
		return []string{}, true
	}
	if actors == nil {
		return nil, false
	}
	return actors, true
}

func (s *Server) listObservations(w http.ResponseWriter, r *http.Request) {
	// The project filter may be empty: the listing is global then, constrained
	// server-side to the principal's visible projects (docs/activity-scoping.md
	// §5) — a scoped token no longer needs to know the project list up front.
	principal, allowed := s.gate.AllowQuery(w, r, controlplane.RoleReader, r.URL.Query().Get("project"))
	if !allowed {
		return
	}
	limit := 100
	if value := r.URL.Query().Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > 500 {
			writeError(w, http.StatusBadRequest, errors.New("limit must be between 1 and 500"))
			return
		}
		limit = parsed
	}
	cursor := r.URL.Query().Get("cursor")
	if _, err := observation.DecodeCursor(cursor); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	var since, until, knownAt *time.Time
	for name, target := range map[string]**time.Time{"since": &since, "until": &until, "known_at": &knownAt} {
		if value := r.URL.Query().Get(name); value != "" {
			parsed, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				writeError(w, http.StatusBadRequest, errors.New(name+" must be RFC3339"))
				return
			}
			*target = &parsed
		}
	}
	state := r.URL.Query().Get("state")
	if state != "" && state != "running" {
		// The virtual run-state filter has exactly one useful value: anything
		// else is a client bug and must fail loudly instead of silently
		// degrading to an unconstrained listing.
		writeError(w, http.StatusBadRequest, errors.New("state must be empty or running"))
		return
	}
	filter := observation.Filter{
		Project: r.URL.Query().Get("project"), SourceID: r.URL.Query().Get("source_id"), EventID: r.URL.Query().Get("event_id"), Run: r.URL.Query().Get("run"),
		Task: r.URL.Query().Get("task"), Actor: r.URL.Query().Get("actor"),
		Type: r.URL.Query().Get("type"), Since: since, Until: until, KnownAt: knownAt, Limit: limit,
		Order: r.URL.Query().Get("order"),
		State: state,
		Types: commaList(r.URL.Query().Get("types"), 32),
		// The saga-scoped experience timeline passes its bound task ids here
		// (docs/sagas.md): the journal narrows to that saga's events server-side
		// instead of shipping the whole project window. 150 ids ≈ 3 KB of URI —
		// a saga with more tasks than that is pathological, and truncation only
		// costs speedup, not correctness (the client re-filters by saga anyway).
		Tasks: commaList(r.URL.Query().Get("tasks"), 150),
		Path:  r.URL.Query().Get("path"),
	}
	if filter.Project == "" {
		// Global listing: constrain to the principal's visible set. Run-scoped
		// queries pass through the same constraint — the run's own events carry
		// its project, so an any-of filter yields them for a visible project and
		// an empty page for someone else's run (no access widening by run id).
		if projects, all := principal.AllowedProjects(); !all {
			if len(projects) == 0 {
				writeJSON(w, http.StatusOK, map[string]any{"events": []observation.Event{}, "count": 0, "next_cursor": ""})
				return
			}
			filter.Projects = projects
		}
	}
	// Run visibility (docs/activity-scoping.md): a scoped principal sees only
	// the runs they have a stake in — their own (delegation children inherit
	// the initiating actor), their triggers' and their granted units' people's.
	if actors, restricted := s.actorScope(r.Context(), principal); restricted {
		filter.ActorScope = actors
	}
	page, err := s.store.ListObservationPage(r.Context(), filter, cursor)
	if err != nil {
		// The 500 body is what /v1/agent/operations surfaces in its error
		// banner — a bare "could not list" is undiagnosable. Keep the cause in
		// both the server log and the response.
		s.log.Error("list observation events", "error", err, "project", filter.Project, "type", filter.Type)
		writeError(w, http.StatusInternalServerError, fmt.Errorf("could not list observation events: %w", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": page.Events, "count": len(page.Events), "next_cursor": page.NextCursor})
}

// healthStatsSource is the optional store capability behind the dashboard
// aggregation: stores that can load a whole window in one pass implement it,
// the rest answer 501 rather than degrade to a single listing page.
type healthStatsSource interface {
	HealthEvents(ctx context.Context, since time.Time, projects []string) ([]observation.Event, error)
}

// observationHealthStats serves the system-dashboard health aggregation
// (docs/system-dashboard.md §3.1): one window, aggregated server-side.
func (s *Server) observationHealthStats(w http.ResponseWriter, r *http.Request) {
	// Same auth and scoping as the event listing: a concrete project is checked
	// by the gate, an empty one aggregates the principal's visible projects
	// (docs/activity-scoping.md §5).
	principal, allowed := s.gate.AllowQuery(w, r, controlplane.RoleReader, r.URL.Query().Get("project"))
	if !allowed {
		return
	}
	// The aggregation needs a whole window in one pass; stores that cannot do
	// that say so instead of silently degrading to the first listing page.
	source, ok := s.store.(healthStatsSource)
	if !ok {
		writeError(w, http.StatusNotImplemented, errors.New("health stats not supported by this store"))
		return
	}
	now := s.now()
	since := now.Add(-time.Hour)
	if value := r.URL.Query().Get("since"); value != "" {
		parsed, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			writeError(w, http.StatusBadRequest, errors.New("since must be RFC3339"))
			return
		}
		// Longer windows would scan the journal beyond any dashboard need; the
		// 31-day cap keeps the unbounded single-pass query bounded.
		if now.Sub(parsed) > 31*24*time.Hour {
			writeError(w, http.StatusBadRequest, errors.New("since must be within the last 31 days"))
			return
		}
		since = parsed
	}
	// until bounds the window's end (supervisor insights compare the current
	// hour against the previous one); events after it are dropped server-side
	// so the stores' window queries stay unchanged.
	until := now
	if value := r.URL.Query().Get("until"); value != "" {
		parsed, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			writeError(w, http.StatusBadRequest, errors.New("until must be RFC3339"))
			return
		}
		if parsed.Before(since) {
			writeError(w, http.StatusBadRequest, errors.New("until must not precede since"))
			return
		}
		until = parsed
	}
	var projects []string
	if project := r.URL.Query().Get("project"); project != "" {
		projects = []string{project}
	} else if visible, all := principal.AllowedProjects(); !all {
		if len(visible) == 0 {
			// Nothing visible: zeroed counters with the window fields, not an
			// error — the dashboard renders an empty but well-formed state.
			writeJSON(w, http.StatusOK, observation.ComputeHealthStats(nil, since, now, s.humanFactorsFor(r.Context())))
			return
		}
		projects = visible
	}
	events, err := source.HealthEvents(r.Context(), since, projects)
	if err != nil {
		s.log.Error("health stats window query", "error", err, "project", r.URL.Query().Get("project"))
		writeError(w, http.StatusInternalServerError, fmt.Errorf("could not compute health stats: %w", err))
		return
	}
	if !until.Equal(now) {
		kept := events[:0]
		for _, event := range events {
			if !event.OccurredAt.After(until) {
				kept = append(kept, event)
			}
		}
		events = kept
	}
	writeJSON(w, http.StatusOK, observation.ComputeHealthStats(events, since, until, s.humanFactorsFor(r.Context())))
}

func (s *Server) getObservationEvent(w http.ResponseWriter, r *http.Request) {
	// Direct evidence lookup for the knowledge dossier (docs/human-knowledge-
	// explorer.md §8): refs like r/event/000001 carry only the event id, so the
	// resolution goes through the event_id filter instead of the (source, id)
	// primary key. The optional source_id query param disambiguates when two
	// producers reuse an id.
	eventID := strings.TrimSpace(r.PathValue("id"))
	if eventID == "" {
		writeError(w, http.StatusBadRequest, errors.New("event id is required"))
		return
	}
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	principal, allowed := s.gate.AllowQuery(w, r, controlplane.RoleReader, project)
	if !allowed {
		return
	}
	filter := observation.Filter{
		Project: project, SourceID: strings.TrimSpace(r.URL.Query().Get("source_id")),
		EventID: eventID, Limit: 2,
	}
	if filter.Project == "" {
		// Same visibility rule as the listing: a global lookup stays inside the
		// principal's visible projects.
		if projects, all := principal.AllowedProjects(); !all {
			if len(projects) == 0 {
				writeJSON(w, http.StatusNotFound, observation.ErrNotFound)
				return
			}
			filter.Projects = projects
		}
	}
	if actors, restricted := s.actorScope(r.Context(), principal); restricted {
		filter.ActorScope = actors
	}
	page, err := s.store.ListObservationPage(r.Context(), filter, "")
	if err != nil {
		s.log.Error("get observation event", "error", err, "event_id", eventID)
		writeError(w, http.StatusInternalServerError, fmt.Errorf("could not load observation event: %w", err))
		return
	}
	if len(page.Events) == 0 {
		writeError(w, http.StatusNotFound, observation.ErrNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"event": page.Events[0]})
}

type invalidateObservationRequest struct {
	KnowledgeID   string                 `json:"knowledge_id"`
	Project       string                 `json:"project"`
	Run           string                 `json:"run,omitempty"`
	Actor         observation.Actor      `json:"actor"`
	Reason        string                 `json:"reason"`
	ReplacementID string                 `json:"replacement_id,omitempty"`
	Evidence      []observation.Evidence `json:"evidence,omitempty"`
}

// visibleKnowledgeEvents loads everything the knowledge projection for a
// project needs: the project's own event stream, plus shared knowledge —
// events whose data carries an org_unit/organization scope (proposed directly
// or via knowledge.promoted) together with the full cross-project lifecycle
// of those knowledge items (docs/knowledge-evolution.md §5–6). Post-projection,
// knowledgeVisibleTo still filters by effective scope.
//
// Every load is limited to knowledgeProjectionTypes (the projection's exact
// vocabulary): without the allow-list the scan walks every event of the
// project — including model.text_delta streams. The type filter rides the
// type_time index, so the store reads only the events the projection actually
// consumes.
//
// Each filter is read in ONE unpaginated query (Store.ProjectionEvents): the
// paged walk cost a round trip per 500 rows — ~190 pages × up to 4 scans per
// recompute ≈ 8 of the 8.8 s cold projection on the stand, against ~0.5 s for
// the same rows in a single pass.
func (s *Server) visibleKnowledgeEvents(ctx context.Context, project string, asOf, knownAt *time.Time) ([]observation.Event, []string, error) {
	projectEvents, err := s.store.ProjectionEvents(ctx, observation.Filter{Project: project, Until: asOf, KnownAt: knownAt, Types: knowledgeProjectionTypes})
	if err != nil {
		return nil, nil, err
	}
	var chain []string
	if s.projectUnits != nil {
		chain, err = s.projectUnits(ctx, project)
		if err != nil {
			s.log.Warn("resolve project org units; shared org-unit knowledge hidden", "project", project, "error", err)
			chain = nil
		}
	}
	// Shared-scope markers: knowledge.proposed born shared plus every
	// knowledge.promoted event (they restate the target scope in data).
	globalShared, err := s.store.ProjectionEvents(ctx, observation.Filter{ScopeKind: "organization", Until: asOf, KnownAt: knownAt, Types: knowledgeProjectionTypes})
	if err != nil {
		return nil, nil, err
	}
	merged := mergeObservationEvents(projectEvents, globalShared)
	if len(chain) > 0 {
		unitShared, err := s.store.ProjectionEvents(ctx, observation.Filter{ScopeKind: "org_unit", ScopeIDs: chain, Until: asOf, KnownAt: knownAt, Types: knowledgeProjectionTypes})
		if err != nil {
			return nil, nil, err
		}
		merged = mergeObservationEvents(merged, unitShared)
	}
	// Pull the complete lifecycle (lifecycle + hint telemetry from any
	// project) for knowledge discovered through the shared path, so state and
	// reuse stats stay correct outside the origin project.
	sharedIDs := make(map[string]bool)
	for _, event := range merged {
		if event.Type == "knowledge.proposed" || event.Type == "knowledge.promoted" {
			if id := stringData(event.Data, "knowledge_id"); id != "" && event.Context.Project != project {
				sharedIDs[id] = true
			}
		}
	}
	if len(sharedIDs) > 0 {
		ids := make([]string, 0, len(sharedIDs))
		for id := range sharedIDs {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		related, err := s.store.ProjectionEvents(ctx, observation.Filter{KnowledgeIDs: ids, Until: asOf, KnownAt: knownAt, Types: knowledgeProjectionTypes})
		if err != nil {
			return nil, nil, err
		}
		merged = mergeObservationEvents(merged, related)
	}
	return merged, chain, nil
}

func mergeObservationEvents(groups ...[]observation.Event) []observation.Event {
	var total int
	for _, group := range groups {
		total += len(group)
	}
	merged := make([]observation.Event, 0, total)
	seen := make(map[string]bool, total)
	for _, group := range groups {
		for _, event := range group {
			key := event.Source.ID + "\x00" + event.EventID
			if seen[key] {
				continue
			}
			seen[key] = true
			merged = append(merged, event)
		}
	}
	sort.Slice(merged, func(i, j int) bool {
		if !merged[i].OccurredAt.Equal(merged[j].OccurredAt) {
			return merged[i].OccurredAt.Before(merged[j].OccurredAt)
		}
		if !merged[i].ReceivedAt.Equal(merged[j].ReceivedAt) {
			return merged[i].ReceivedAt.Before(merged[j].ReceivedAt)
		}
		if merged[i].Source.ID != merged[j].Source.ID {
			return merged[i].Source.ID < merged[j].Source.ID
		}
		return merged[i].EventID < merged[j].EventID
	})
	return merged
}

// withAreaAliases projects the knowledge topics/entities through the
// judge-normalized alias map. A missing hook or a read error keeps the raw
// values — normalization must never break the listing.
func (s *Server) withAreaAliases(ctx context.Context, project string, knowledge []observation.Knowledge) []observation.Knowledge {
	if s.topicAliases == nil || len(knowledge) == 0 {
		return knowledge
	}
	aliases, err := s.topicAliases(ctx, project)
	if err != nil {
		s.log.Warn("load area aliases; areas stay raw", "project", project, "error", err)
		return knowledge
	}
	return applyAreaAliases(knowledge, aliases)
}

// knowledgeVisibleTo decides whether a projected knowledge item is visible to
// a project: its own items always are, organization scope is global, and an
// org_unit scope requires the unit to be in the project's visibility chain.
func knowledgeVisibleTo(item observation.Knowledge, project string, unitChain []string) bool {
	if item.Project == project {
		return true
	}
	switch item.ScopeKind {
	case "organization":
		return true
	case "org_unit":
		for _, unit := range unitChain {
			if unit == item.ScopeID {
				return true
			}
		}
	}
	return false
}

func stringData(data map[string]any, key string) string {
	value, _ := data[key].(string)
	return value
}

// knowledgeComputeTimeout caps one projection recompute: a pathological
// dataset must fail a request after minutes, not hold the journal's
// knowledge endpoints hostage forever.
const knowledgeComputeTimeout = 5 * time.Minute

// knowledgeCacheTTL bounds how long a projected knowledge listing stays
// warm. The projection is rebuilt from the knowledgeProjectionTypes allow-list
// scan — cheap — so the TTL is only a backstop for changes that arrive
// outside the invalidating paths. Every projection-relevant write goes through
// one of them (machine-written state changes mark the entry dirty for at most
// knowledgeInvalidateDebounce, hint telemetry folds into the warm entry via
// the overlay, human handlers drop it via invalidateKnowledgeNow), so live
// data is never much staler than the write that changed it; the TTL exists so
// a journal restart or a missed invalidation cannot pin a wrong projection
// forever.
const knowledgeCacheTTL = 2 * time.Minute

type knowledgeCacheEntry struct {
	items    []observation.Knowledge
	chain    []string
	computed time.Time
	// dirty marks a projection whose machine-written state changes (every
	// knowledge.* transition and hint.outcome arriving through ingest) have
	// touched it since the last compute. Instead of dropping the entry on each
	// such event (the original contract kept the cache permanently cold during
	// active runs: every turn of every run transitions knowledge, each drop
	// costing a 9 s full replay), the entry is kept and served stale for up to
	// knowledgeInvalidateDebounce; the first read past that window pays one
	// recompute for the whole batch of events. Human-driven mutations
	// (challenge, promote, invalidate…) still drop the entry at once via
	// invalidateKnowledgeNow.
	dirty      bool
	dirtySince time.Time
	// pending holds hint telemetry (hint.offered/used/ignored) ingested since
	// the last compute. These events only move counters and the listing's
	// updated_at key, never lifecycle state, so the read path folds them into
	// a copy of items without a replay (foldHintTelemetry) — the cache stays
	// warm and the counters stay live during active runs. Capped at
	// knowledgeOverlayCap: past it the buffer is dropped and the entry marked
	// dirty, so one recompute picks up the whole backlog.
	pending []observation.Event
}

// knowledgeInvalidateDebounce bounds how long a dirty projection is served
// stale before a read recomputes it. Visibility delay of at most this window
// for machine-written state changes (knowledge.* transitions and hint.outcome
// arriving through ingest — a steady stream during active runs) — well inside
// the 2-minute TTL the cache already tolerates, and far shorter than the
// queueing a cold cache caused. Hint telemetry (the offered/used/ignored
// trio) never takes this path at all: it is folded into the warm entry
// without any recompute (see knowledgeCacheEntry.pending). Human actions
// (challenge, promote, invalidate…) bypass the debounce entirely via
// invalidateKnowledgeNow.
const knowledgeInvalidateDebounce = 30 * time.Second

// knowledgeOverlayCap bounds one entry's pending telemetry buffer. A run
// emits a handful of hint events per turn, so the cap is never hit in
// practice; it exists so a telemetry flood (a misbehaving emitter, a replay
// backfill) cannot pin unbounded memory per project. Past the cap the pending
// buffer is dropped and the entry marked dirty — one recompute replays the
// whole backlog from the store, exactly as before the overlay existed.
const knowledgeOverlayCap = 2000

// cachedKnowledge returns the project's visible, alias-normalized knowledge —
// the projection the listing (and every filter/pagination on top of it)
// builds on. Bitemporal queries skip the cache: their inputs are the
// timestamps themselves. The returned slice is shared between requests — it
// is already in the deterministic listing order (updated_at DESC, id ASC,
// sorted once at projection time), and callers must not sort or filter it in
// place.
func (s *Server) cachedKnowledge(ctx context.Context, project string, asOf, knownAt *time.Time) ([]observation.Knowledge, []string, error) {
	if asOf != nil || knownAt != nil {
		return s.computeKnowledge(ctx, project, asOf, knownAt)
	}
	// Serialize projection recomputes PER PROJECT (singleflight): every waiting
	// request used to spawn its own full scan of the project's events, and a
	// burst of them (map + list + explore + supervisor queue) piled up into
	// CPU saturation of the journal — the «everything hangs» mode. The lock is
	// per project: one project's slow recompute must not block another
	// project's chat priming behind a corpus it never shares.
	lock := s.knowledgeProjectLock(project)
	lock.Lock()
	defer lock.Unlock()
	// Another goroutine may have finished the compute while we waited for the
	// mutex: re-check the cache before paying for the scan again.
	s.knowledgeMu.Lock()
	entry, ok := s.knowledgeCache[project]
	// Recompute when the entry is missing, when its TTL ran out, or when a
	// dirty mark's debounce window has elapsed (one recompute per window for
	// the whole batch of machine state changes). Hint telemetry never triggers
	// a recompute: its pending buffer is folded into the entry below.
	recompute := !ok ||
		time.Since(entry.computed) >= knowledgeCacheTTL ||
		(entry.dirty && time.Since(entry.dirtySince) >= knowledgeInvalidateDebounce)
	var pending []observation.Event
	if ok && !recompute && len(entry.pending) > 0 {
		// Take the pending telemetry in the same critical section that clears
		// it: exactly one reader folds a given batch — a concurrent reader
		// serves the entry as-is until the fold is stored back.
		pending = entry.pending
		entry.pending = nil
		s.knowledgeCache[project] = entry
	}
	s.knowledgeMu.Unlock()
	if recompute {
		computeStarted := time.Now()
		// The recompute survives its requester: the scan rode the request context,
		// so a client that disconnected (proxy timeout, page reload) aborted it
		// mid-flight, the cache never filled, and every new request re-paid the
		// full minutes-long history scan — a cold projection stayed cold forever.
		// WithoutCancel keeps request-scoped values but drops the disconnect.
		computeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), knowledgeComputeTimeout)
		defer cancel()
		items, chain, err := s.computeKnowledge(computeCtx, project, nil, nil)
		if err != nil {
			// A failed recompute serves the stale projection instead of failing:
			// the listing and the advisory hints stay usable while a long history
			// keeps failing to re-project. State changes only mark the entry
			// dirty and human actions drop it (invalidateKnowledgeNow), so this
			// is never data from before the last state change — stale here means
			// «TTL elapsed or debounce passed, recompute failed».
			if ok {
				if s.log != nil {
					s.log.Warn("knowledge projection recompute failed; serving stale", "project", project,
						"age", time.Since(entry.computed).Round(time.Second), "error", err)
				}
				return entry.items, entry.chain, nil
			}
			return nil, nil, err
		}
		// The recompute duration is the number one remote-diagnosis datum for
		// «карта/знания не грузятся»: on installations with a long event history
		// the projection scan runs for minutes without an index, and every cache
		// miss (journal restart, TTL) repeats it.
		if s.log != nil {
			s.log.Info("knowledge projection computed", "project", project,
				"items", len(items), "duration", time.Since(computeStarted).Round(time.Millisecond))
		}
		s.knowledgeMu.Lock()
		// Cap the cache: an installation with hundreds of projects must not grow
		// it unbounded; a full map drop on overflow is fine (next reads recompute).
		if len(s.knowledgeCache) >= 64 && !ok {
			s.knowledgeCache = map[string]knowledgeCacheEntry{}
		}
		// The replay covers everything ingested up to the scan, so any pending
		// telemetry is dropped here; an event that slipped in past the scan is
		// picked up by the next fold or, at the latest, by the TTL backstop.
		s.knowledgeCache[project] = knowledgeCacheEntry{items: items, chain: chain, computed: time.Now()}
		s.knowledgeMu.Unlock()
		return items, chain, nil
	}
	if len(pending) == 0 {
		return entry.items, entry.chain, nil
	}
	// Fold the telemetry into a copy of the items: the cached slice is shared
	// between requests and must never be mutated in place.
	items := foldHintTelemetry(entry.items, pending)
	s.knowledgeMu.Lock()
	if cur, curOK := s.knowledgeCache[project]; curOK && cur.computed.Equal(entry.computed) {
		// Same epoch (no recompute landed while we folded): swap the folded
		// items in and keep everything the entry accumulated mid-fold — state
		// changes' dirty mark and telemetry that arrived after our take (it
		// rides the next fold).
		s.knowledgeCache[project] = knowledgeCacheEntry{items: items, chain: cur.chain, computed: cur.computed, dirty: cur.dirty, dirtySince: cur.dirtySince, pending: cur.pending}
	}
	// else: the entry was replaced or dropped meanwhile — leave it alone; this
	// request still serves the correctly folded projection.
	s.knowledgeMu.Unlock()
	return items, entry.chain, nil
}

// knowledgeProjectLock returns the recompute lock of one project, creating it
// on first use. The map grows with the number of distinct projects ever
// projected — a few pointers each, bounded in practice by the same install
// size as the cache itself.
func (s *Server) knowledgeProjectLock(project string) *sync.Mutex {
	s.knowledgeMu.Lock()
	defer s.knowledgeMu.Unlock()
	if s.knowledgeLocks == nil {
		s.knowledgeLocks = make(map[string]*sync.Mutex)
	}
	lock, ok := s.knowledgeLocks[project]
	if !ok {
		lock = &sync.Mutex{}
		s.knowledgeLocks[project] = lock
	}
	return lock
}

// knowledgeProjectionTypes is the exact event vocabulary the knowledge
// projection consumes (observation/knowledge.go: applyHint, applyTransition,
// relation handling) — the scan allow-list for visibleKnowledgeEvents and the
// inventory affectsKnowledgeProjection is checked against. Both directions
// depend on this list staying in sync with ProjectKnowledge's type switch:
// a consumed type missing here is silently dropped from every projection, and
// a listed type that stops being consumed only costs a redundant read. When
// ProjectKnowledge learns a new event type, add it here (and to the
// consistency test in knowledge_projection_types_test.go).
var knowledgeProjectionTypes = []string{
	"knowledge.proposed", "knowledge.promoted", "knowledge.confirmed",
	"knowledge.challenged", "knowledge.corrected", "knowledge.invalidated",
	"knowledge.disproved", "knowledge.superseded", "knowledge.used",
	"knowledge.linked", "knowledge.relation_confirmed",
	"knowledge.relation_dismissed",
	"hint.offered", "hint.used", "hint.ignored", "hint.outcome",
}

// affectsKnowledgeProjection reports whether an ingested event type can
// change the ProjectKnowledge output (observation/knowledge.go), and therefore
// whether the ingest batch must touch the projection cache (folded into the
// warm entry, or debounced — see hintOverlayEvent). The projection
// consumes exactly knowledgeProjectionTypes:
//   - hint.offered / hint.used / hint.ignored / hint.outcome (applyHint:
//     HintOffers/ReuseCount/LastUsedAt and UpdatedAt — the listing order key);
//   - every knowledge.* lifecycle type (proposed/promoted/confirmed/challenged/
//     corrected/invalidated/disproved/superseded/used/linked/
//     relation_confirmed/relation_dismissed);
//
// but skips knowledge.extraction.* markers explicitly (they carry no
// knowledge_id) and never reads hint.query (activation telemetry). Everything
// else — run/tool/task telemetry — cannot move the projection, so it must not
// invalidate.
func affectsKnowledgeProjection(eventType string) bool {
	switch eventType {
	case "hint.offered", "hint.used", "hint.ignored", "hint.outcome":
		return true
	}
	return strings.HasPrefix(eventType, "knowledge.") && !strings.HasPrefix(eventType, "knowledge.extraction.")
}

// hintOverlayEvent reports whether an ingested projection-relevant event is
// pure hint telemetry (the offered/used/ignored trio): it only moves counters
// (HintOffers/HintUses/HintIgnores, ReuseCount, LastUsedAt) and the listing's
// updated_at key, never lifecycle state, so instead of invalidating anything
// it is appended to the warm entry's pending buffer (overlayHintTelemetry) and
// folded in by the next read. Everything else — every knowledge.* transition
// and hint.outcome (helpful → confirmed, harmful → challenged) — is a state
// change: it marks the entry dirty for a debounced recompute (machine writes
// tolerate at most knowledgeInvalidateDebounce of delay), while human-driven
// handlers keep read-your-writes via invalidateKnowledgeNow.
func hintOverlayEvent(eventType string) bool {
	switch eventType {
	case "hint.offered", "hint.used", "hint.ignored":
		return true
	}
	return false
}

// overlayHintTelemetry appends ingested hint telemetry (the trio from
// hintOverlayEvent) to the project's cached projection instead of invalidating
// it: the read path folds the counters in without paying a replay, so an
// active run's telemetry stream never costs a recompute. Events for a cold
// cache are ignored — the next compute replays the whole stream from the
// store anyway. Past knowledgeOverlayCap the buffer is dropped and the entry
// marked dirty: one recompute picks up the backlog.
func (s *Server) overlayHintTelemetry(project string, events []observation.Event) {
	s.knowledgeMu.Lock()
	defer s.knowledgeMu.Unlock()
	entry, ok := s.knowledgeCache[project]
	if !ok {
		return
	}
	if len(entry.pending)+len(events) > knowledgeOverlayCap {
		if !entry.dirty {
			entry.dirty = true
			entry.dirtySince = time.Now()
		}
		entry.pending = nil
		s.knowledgeCache[project] = entry
		return
	}
	entry.pending = append(entry.pending, events...)
	s.knowledgeCache[project] = entry
}

// foldHintTelemetry applies pending hint telemetry (the trio that arrived
// through ingest since the entry was computed) to a COPY of the cached
// projection — the cached slice is shared between requests and must never be
// mutated in place. Counters and the updated_at key only: overlay events never
// carry lifecycle state (hint.outcome and every knowledge.* transition go the
// debounced-dirty route instead). used/ignored events without data.knowledge_id
// resolve against the batch's own offers (the kernel emits knowledge_id
// explicitly; the hint_id fallback covers legacy emitters); anything still
// unresolved is skipped — it applies nothing in a full replay either (the
// lenient projection drops it), so dropping it from pending cannot drift the
// counters.
func foldHintTelemetry(items []observation.Knowledge, pending []observation.Event) []observation.Knowledge {
	folded := make([]observation.Knowledge, len(items))
	copy(folded, items)
	byID := make(map[string]*observation.Knowledge, len(folded))
	for i := range folded {
		byID[folded[i].ID] = &folded[i]
	}
	// Same pre-pass as the full replay (observation/knowledge.go): every offer
	// registers its hint_id → knowledge_id, even one whose knowledge is not in
	// this cache entry.
	hintKnowledge := make(map[string]string)
	for _, event := range pending {
		if event.Type != "hint.offered" {
			continue
		}
		hintID := observation.StringValue(event.Data, "hint_id")
		knowledgeID := observation.StringValue(event.Data, "knowledge_id")
		if hintID != "" && knowledgeID != "" {
			hintKnowledge[hintID] = knowledgeID
		}
	}
	touched := false
	for _, event := range pending {
		id := observation.StringValue(event.Data, "knowledge_id")
		if id == "" {
			id = hintKnowledge[observation.StringValue(event.Data, "hint_id")]
		}
		item := byID[id]
		if item == nil {
			continue
		}
		observation.ApplyHintCounters(item, event)
		touched = true
	}
	if !touched {
		return items
	}
	// The counters rewrite updated_at — the listing order key — so the folded
	// entry re-sorts exactly like a recomputed one.
	observation.SortKnowledge(folded)
	return folded
}

// invalidateKnowledge marks the project's projection dirty. Called from the
// ingest handler for machine-written state changes (knowledge.* transitions
// and hint.outcome): during an active run that is a steady stream (every
// turn's extraction emits them, see knowledgeCacheEntry), and an immediate
// drop kept the cache permanently cold. The read path serves the stale entry
// for up to knowledgeInvalidateDebounce and then recomputes once. Hint
// telemetry (the trio) never reaches this — it rides the overlay — and
// human-initiated mutations use invalidateKnowledgeNow instead: a person who
// just challenged an item expects to see it now.
func (s *Server) invalidateKnowledge(project string) {
	s.knowledgeMu.Lock()
	if entry, ok := s.knowledgeCache[project]; ok {
		if !entry.dirty {
			entry.dirty = true
			entry.dirtySince = time.Now()
			s.knowledgeCache[project] = entry
		}
	}
	s.knowledgeMu.Unlock()
}

// invalidateKnowledgeNow drops the project's cached projection immediately:
// the next read recomputes it. Reserved for the knowledge-mutating paths a
// human drives — invalidate, challenge, bulk, relation dismiss — so the write
// is visible without waiting out the debounce. Machine-written state changes
// (knowledge.*, hint.outcome through ingest) take the debounced-dirty route
// instead, and hint telemetry the overlay: only a person expects read-your-
// writes.
func (s *Server) invalidateKnowledgeNow(project string) {
	s.knowledgeMu.Lock()
	delete(s.knowledgeCache, project)
	s.knowledgeMu.Unlock()
}

// invalidateAllKnowledge drops every project's projection: scope changes
// (promotion to org_unit/organization, shared-scope proposals) change what
// OTHER projects see, so a single-project drop would leave stale listings
// everywhere else.
func (s *Server) invalidateAllKnowledge() {
	s.knowledgeMu.Lock()
	s.knowledgeCache = map[string]knowledgeCacheEntry{}
	s.knowledgeMu.Unlock()
}

func (s *Server) computeKnowledge(ctx context.Context, project string, asOf, knownAt *time.Time) ([]observation.Knowledge, []string, error) {
	events, chain, err := s.visibleKnowledgeEvents(ctx, project, asOf, knownAt)
	if err != nil {
		return nil, nil, err
	}
	// Lenient projection: one poisoned event in months of history (the omni
	// relation_dismissed to a never-proposed id) must not brick the listing
	// and, through the hints call, every chat turn. Skips land in the log.
	knowledge, err := observation.ProjectKnowledgeLenient(events, func(msg string) {
		if s.log != nil {
			s.log.Warn("knowledge projection skipped events", "project", project, "detail", msg)
		}
	})
	if err != nil {
		return nil, nil, err
	}
	knowledge = filterKnowledgeVisible(knowledge, project, chain)
	knowledge = s.withAreaAliases(ctx, project, knowledge)
	// Sort exactly once, here: the slice is shared between requests (cache
	// hits return it verbatim), and a per-handler in-place sort would be a
	// data race. Every consumer — listing cursor pagination, facets, hint
	// matching — relies on this deterministic updated_at DESC, id ASC order.
	sortKnowledgeList(knowledge)
	return knowledge, chain, nil
}

// writeKnowledgeHistoryError keeps the client-facing 500 generic, but logs
// the underlying projection failure: a bare «could not load project knowledge
// history» made the recurring knowledge_explore 500s undiagnosable (журнал
// 2026-12-04 — холодная проекция падала, причина терялась).
func (s *Server) writeKnowledgeHistoryError(w http.ResponseWriter, project string, err error) {
	if s.log != nil {
		s.log.Error("knowledge projection load failed", "project", project, "error", err)
	}
	writeError(w, http.StatusInternalServerError, errors.New("could not load project knowledge history"))
}

func (s *Server) listObservationKnowledge(w http.ResponseWriter, r *http.Request) {
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	if project == "" {
		writeError(w, http.StatusBadRequest, errors.New("project is required"))
		return
	}
	if !s.gate.Allow(w, r, controlplane.RoleReader, project) {
		return
	}
	var asOf, knownAt *time.Time
	for name, target := range map[string]**time.Time{"as_of": &asOf, "known_at": &knownAt} {
		if value := r.URL.Query().Get(name); value != "" {
			parsed, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				writeError(w, http.StatusBadRequest, errors.New(name+" must be RFC3339"))
				return
			}
			*target = &parsed
		}
	}
	query, err := parseKnowledgeListQuery(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	knowledge, _, err := s.cachedKnowledge(r.Context(), project, asOf, knownAt)
	if err != nil {
		s.writeKnowledgeHistoryError(w, project, err)
		return
	}
	if knowledgeID := r.URL.Query().Get("knowledge_id"); knowledgeID != "" {
		// NOT knowledge[:0]: filtering in place would corrupt the shared
		// cached slice — an append into the zeroed head overwrites entries
		// other readers still hold.
		filtered := make([]observation.Knowledge, 0, len(knowledge))
		for _, item := range knowledge {
			if item.ID == knowledgeID {
				filtered = append(filtered, item)
			}
		}
		if len(filtered) == 0 {
			writeError(w, http.StatusNotFound, observation.ErrKnowledgeNotFound)
			return
		}
		knowledge = filtered
	}
	// The cached projection arrives in the deterministic listing order (sorted
	// once at projection time) — the shared slice must not be sorted or
	// filtered in place. Post-projection filters (state/scope/text are
	// projection outputs, so they cannot live in SQL) and cursor pagination
	// run on top. Without a limit the full filtered set is returned — the
	// legacy callers (run inspector, kernel skill memory) rely on that shape.
	facets := knowledgeFacetsFor(knowledge, query)
	filtered := filterKnowledgeList(knowledge, query)
	page, nextCursor := paginateKnowledgeList(filtered, query.Cursor, query.Limit)
	writeJSON(w, http.StatusOK, map[string]any{
		"knowledge": page, "count": len(page), "total": len(filtered),
		"next_cursor": nextCursor, "facets": facets,
	})
}

// resolveObservationKnowledge answers «which project owns this knowledge id?»
// in ONE request (GET /v1/observations/knowledge/resolve?knowledge_id=X
// [&project=Y]): the supervisor panel used to probe every visible project
// serially, and each miss surfaced as a 404 in access logs and dashboards.
// A concrete project behaves exactly like the listing endpoint; an omitted
// one walks the principal's visible knowledge-bearing projects (same scoping
// rules as the global event listing, docs/activity-scoping.md §5).
func (s *Server) resolveObservationKnowledge(w http.ResponseWriter, r *http.Request) {
	knowledgeID := strings.TrimSpace(r.URL.Query().Get("knowledge_id"))
	if knowledgeID == "" {
		writeError(w, http.StatusBadRequest, errors.New("knowledge_id is required"))
		return
	}
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	var projects []string
	if project != "" {
		if _, allowed := s.gate.AllowQuery(w, r, controlplane.RoleReader, project); !allowed {
			return
		}
		projects = []string{project}
	} else {
		principal, allowed := s.gate.AllowQuery(w, r, controlplane.RoleReader, "")
		if !allowed {
			return
		}
		if visible, all := principal.AllowedProjects(); !all {
			projects = visible
		}
	}
	if project == "" && len(projects) == 0 {
		// Either the principal sees every project or nothing is scoped yet:
		// enumerate the knowledge-bearing projects so the walk stays O(projects
		// with knowledge) instead of loading unrelated projections.
		lister, ok := s.store.(knowledgeProjectLister)
		if !ok {
			writeError(w, http.StatusNotImplemented, errors.New("the store cannot enumerate knowledge projects; pass ?project="))
			return
		}
		all, err := lister.ListKnowledgeProjects(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Errorf("could not enumerate knowledge projects: %w", err))
			return
		}
		projects = all
	}
	for _, candidate := range projects {
		knowledge, _, err := s.cachedKnowledge(r.Context(), candidate, nil, nil)
		if err != nil {
			continue // a broken projection must not hide the item in other projects
		}
		for _, item := range knowledge {
			if item.ID != knowledgeID {
				continue
			}
			writeJSON(w, http.StatusOK, map[string]any{"knowledge": []observation.Knowledge{item}, "count": 1, "project": candidate})
			return
		}
	}
	writeError(w, http.StatusNotFound, observation.ErrKnowledgeNotFound)
}

// maxResolveBatchIDs bounds one batch resolve: the supervisor queue tops out
// at a few hundred conflict sides (200 cases × 2), and a runaway client must
// not ask the journal to index unbounded corpora in one request.
const maxResolveBatchIDs = 500

// resolveObservationKnowledgeBatch answers «which project owns each of these
// knowledge ids?» in ONE request (POST /v1/observations/knowledge/resolve-batch,
// {"knowledge_ids": [...]}): the supervisor panel resolved every conflict side
// with a separate GET, and a backlog of conflict cases opened the tab with
// 350+ requests — each walking the caller's visible projects serially. Here
// the visible projects are enumerated once and each project's projection is
// loaded once (the shared cache absorbs repeats); every requested id indexes
// against the accumulated corpus. The ids ride the JSON body: hundreds of
// ~100-char ids exceed sane query-string limits. Same scoping rules as the
// single resolve; ids found in no visible project come back as null entries —
// the caller distinguishes «resolved missing» from «not asked».
func (s *Server) resolveObservationKnowledgeBatch(w http.ResponseWriter, r *http.Request) {
	principal, allowed := s.gate.AllowQuery(w, r, controlplane.RoleReader, "")
	if !allowed {
		return
	}
	var body struct {
		KnowledgeIDs []string `json:"knowledge_ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid body: %w", err))
		return
	}
	requested := make([]string, 0, len(body.KnowledgeIDs))
	seen := map[string]bool{}
	for _, id := range body.KnowledgeIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		requested = append(requested, id)
	}
	if len(requested) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("knowledge_ids is required"))
		return
	}
	if len(requested) > maxResolveBatchIDs {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Errorf("at most %d ids per batch, got %d", maxResolveBatchIDs, len(requested)))
		return
	}
	var projects []string
	if visible, all := principal.AllowedProjects(); !all {
		projects = visible
	}
	if len(projects) == 0 {
		// Same rule as the single resolve: unscoped principals walk only the
		// knowledge-bearing projects, not every projection.
		lister, ok := s.store.(knowledgeProjectLister)
		if !ok {
			writeError(w, http.StatusNotImplemented, errors.New("the store cannot enumerate knowledge projects"))
			return
		}
		all, err := lister.ListKnowledgeProjects(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Errorf("could not enumerate knowledge projects: %w", err))
			return
		}
		projects = all
	}
	index := map[string]observation.Knowledge{}
	owner := map[string]string{}
	for _, candidate := range projects {
		if len(index) == len(requested) {
			break // every id already found — stop walking projects
		}
		knowledge, _, err := s.cachedKnowledge(r.Context(), candidate, nil, nil)
		if err != nil {
			continue // a broken projection must not hide items in other projects
		}
		for _, item := range knowledge {
			if seen[item.ID] {
				if _, have := index[item.ID]; !have {
					index[item.ID] = item
					owner[item.ID] = candidate
				}
			}
		}
	}
	items := make(map[string]any, len(requested))
	found := 0
	for _, id := range requested {
		item, ok := index[id]
		if !ok {
			items[id] = nil
			continue
		}
		found++
		items[id] = map[string]any{"knowledge": item, "project": owner[id]}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "requested": len(requested), "found": found})
}

func (s *Server) diffKnowledge(w http.ResponseWriter, r *http.Request) {
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	if project == "" {
		writeError(w, http.StatusBadRequest, errors.New("project is required"))
		return
	}
	if !s.gate.Allow(w, r, controlplane.RoleReader, project) {
		return
	}
	var from, to *time.Time
	for name, target := range map[string]**time.Time{"from": &from, "to": &to} {
		value := r.URL.Query().Get(name)
		if value == "" {
			writeError(w, http.StatusBadRequest, errors.New(name+" is required"))
			return
		}
		parsed, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			writeError(w, http.StatusBadRequest, errors.New(name+" must be RFC3339"))
			return
		}
		*target = &parsed
	}
	if !from.Before(*to) {
		writeError(w, http.StatusBadRequest, errors.New("from must be before to"))
		return
	}
	eventsFrom, chain, err := s.visibleKnowledgeEvents(r.Context(), project, from, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("could not load knowledge at from"))
		return
	}
	eventsTo, _, err := s.visibleKnowledgeEvents(r.Context(), project, to, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("could not load knowledge at to"))
		return
	}
	projectLog := func(msg string) {
		if s.log != nil {
			s.log.Warn("knowledge projection skipped events", "project", project, "detail", msg)
		}
	}
	knowledgeFrom, err := observation.ProjectKnowledgeLenient(eventsFrom, projectLog)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	knowledgeTo, err := observation.ProjectKnowledgeLenient(eventsTo, projectLog)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	knowledgeFrom = filterKnowledgeVisible(knowledgeFrom, project, chain)
	knowledgeTo = filterKnowledgeVisible(knowledgeTo, project, chain)
	fromByID := make(map[string]*observation.Knowledge, len(knowledgeFrom))
	for i := range knowledgeFrom {
		fromByID[knowledgeFrom[i].ID] = &knowledgeFrom[i]
	}
	toByID := make(map[string]*observation.Knowledge, len(knowledgeTo))
	for i := range knowledgeTo {
		toByID[knowledgeTo[i].ID] = &knowledgeTo[i]
	}
	var added, removed, changed []observation.Knowledge
	for id, toItem := range toByID {
		if fromItem, existed := fromByID[id]; !existed {
			added = append(added, *toItem)
		} else if fromItem.State != toItem.State || fromItem.Proposition != toItem.Proposition {
			changed = append(changed, *toItem)
		}
	}
	for id, fromItem := range fromByID {
		if _, exists := toByID[id]; !exists {
			removed = append(removed, *fromItem)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"project": project, "from": from, "to": to,
		"added": added, "removed": removed, "changed": changed,
		"count": map[string]int{"added": len(added), "removed": len(removed), "changed": len(changed)},
	})
}

type ChainEntry struct {
	Type    string         `json:"type"` // appeared, recalled, injected, decided, acted, outcome
	EventID string         `json:"event_id"`
	At      time.Time      `json:"at"`
	Details map[string]any `json:"details,omitempty"`
}

func (s *Server) knowledgeChain(w http.ResponseWriter, r *http.Request) {
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	knowledgeID := strings.TrimSpace(r.URL.Query().Get("knowledge_id"))
	if project == "" || knowledgeID == "" {
		writeError(w, http.StatusBadRequest, errors.New("project and knowledge_id are required"))
		return
	}
	if !s.gate.Allow(w, r, controlplane.RoleReader, project) {
		return
	}
	// Shared knowledge chains cross projects: use the merged visible loader so
	// promoted knowledge shows its full lifecycle regardless of origin project.
	allEvents, chainUnits, err := s.visibleKnowledgeEvents(r.Context(), project, nil, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("could not load events"))
		return
	}
	// The chain must not leak knowledge the project cannot see: verify the
	// target projects into the visible set before walking its events.
	knowledgeAll, err := observation.ProjectKnowledgeLenient(allEvents, func(msg string) {
		if s.log != nil {
			s.log.Warn("knowledge projection skipped events", "project", project, "detail", msg)
		}
	})
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	visible := false
	for _, item := range knowledgeAll {
		if item.ID == knowledgeID && knowledgeVisibleTo(item, project, chainUnits) {
			visible = true
			break
		}
	}
	if !visible {
		writeError(w, http.StatusNotFound, observation.ErrKnowledgeNotFound)
		return
	}
	var chain []ChainEntry
	// Index hint_offered events by hint_id for linking.
	hintByID := map[string]observation.Event{}
	for _, ev := range allEvents {
		if ev.Type == "hint.offered" {
			hintID, _ := ev.Data["hint_id"].(string)
			if hintID != "" {
				hintByID[hintID] = ev
			}
		}
	}
	for _, ev := range allEvents {
		switch ev.Type {
		case "knowledge.proposed":
			if kid, _ := ev.Data["knowledge_id"].(string); kid == knowledgeID {
				chain = append(chain, ChainEntry{Type: "appeared", EventID: ev.EventID, At: ev.OccurredAt, Details: map[string]any{"proposition": ev.Data["proposition"]}})
			}
		case "hint.offered":
			if kid, _ := ev.Data["knowledge_id"].(string); kid == knowledgeID {
				chain = append(chain, ChainEntry{Type: "recalled", EventID: ev.EventID, At: ev.OccurredAt, Details: map[string]any{"hint_id": ev.Data["hint_id"], "matched_by": ev.Data["matched_by"]}})
			}
		case "hint.used":
			if kid, _ := ev.Data["knowledge_id"].(string); kid == knowledgeID {
				chain = append(chain, ChainEntry{Type: "injected", EventID: ev.EventID, At: ev.OccurredAt, Details: map[string]any{"hint_id": ev.Data["hint_id"]}})
			}
		case "hint.outcome":
			if kid, _ := ev.Data["knowledge_id"].(string); kid == knowledgeID {
				chain = append(chain, ChainEntry{Type: "outcome", EventID: ev.EventID, At: ev.OccurredAt, Details: map[string]any{"outcome": ev.Data["outcome"], "hint_id": ev.Data["hint_id"]}})
			}
		case "knowledge.confirmed", "knowledge.invalidated", "knowledge.superseded", "knowledge.corrected", "knowledge.promoted":
			if kid, _ := ev.Data["knowledge_id"].(string); kid == knowledgeID {
				details := map[string]any{"event_type": ev.Type, "reason": ev.Data["reason"]}
				if ev.Type == "knowledge.promoted" {
					details["scope_kind"] = ev.Data["scope_kind"]
					details["scope_id"] = ev.Data["scope_id"]
				}
				if replacement, _ := ev.Data["replacement_id"].(string); replacement != "" {
					details["replacement_id"] = replacement
				}
				chain = append(chain, ChainEntry{Type: "lifecycle", EventID: ev.EventID, At: ev.OccurredAt, Details: details})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"knowledge_id": knowledgeID, "project": project, "chain": chain, "count": len(chain)})
}

type RunStateEntry struct {
	Type    string         `json:"type"` // run.started, turn.started, model.completed, tool.started, tool.completed, tool.failed, turn.completed, run.completed
	EventID string         `json:"event_id"`
	At      time.Time      `json:"at"`
	Details map[string]any `json:"details,omitempty"`
}

func (s *Server) runState(w http.ResponseWriter, r *http.Request) {
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	runID := strings.TrimSpace(r.URL.Query().Get("run"))
	if project == "" || runID == "" {
		writeError(w, http.StatusBadRequest, errors.New("project and run are required"))
		return
	}
	if !s.gate.Allow(w, r, controlplane.RoleReader, project) {
		return
	}
	var at *time.Time
	if value := r.URL.Query().Get("at"); value != "" {
		parsed, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			writeError(w, http.StatusBadRequest, errors.New("at must be RFC3339"))
			return
		}
		at = &parsed
	}
	filter := observation.Filter{Project: project, Run: runID, Until: at, Limit: 500}
	var allEvents []observation.Event
	cursor := ""
	for {
		page, err := s.store.ListObservationPage(r.Context(), filter, cursor)
		if err != nil {
			writeError(w, http.StatusInternalServerError, errors.New("could not load events"))
			return
		}
		allEvents = append(allEvents, page.Events...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	var entries []RunStateEntry
	for _, ev := range allEvents {
		switch ev.Type {
		case "run.started", "turn.started", "model.completed", "tool.started", "tool.completed", "tool.failed", "turn.completed", "run.completed":
			entries = append(entries, RunStateEntry{Type: ev.Type, EventID: ev.EventID, At: ev.OccurredAt, Details: ev.Data})
		}
	}
	status := "unknown"
	if len(entries) > 0 {
		last := entries[len(entries)-1]
		if last.Type == "run.completed" {
			status = "completed"
		} else if last.Type == "run.started" || last.Type == "turn.started" || last.Type == "model.completed" || last.Type == "tool.started" || last.Type == "tool.completed" || last.Type == "turn.completed" {
			status = "in_progress"
		}
	}
	// Per-run human factors (docs/supervisor-model.md §7): what this session
	// cost its humans — measured wait (HWT) and estimated attention (HAB).
	human := observation.DefaultHumanFactors
	if s.humanFactors != nil {
		if configured, err := s.humanFactors(r.Context()); err == nil {
			human = configured
		}
	}
	factors := observation.ComputeRunHumanFactors(allEvents, human)
	writeJSON(w, http.StatusOK, map[string]any{"project": project, "run": runID, "at": at, "status": status, "events": entries, "count": len(entries), "human": factors})
}

// runActivity — Activity Snapshot запуска (docs/agent-observability.md §4.3):
// агрегат восстанавливается из журнала событий. Инкрементальный Snapshot
// (docs/uee-execution-control-fixes.md §8.2): новые события применяются к
// checkpoint-состоянию один раз, ответ отдаётся за O(1); полный replay
// (Fold поверх ProjectionEvents) остаётся контрольным способом — периодическая
// сверка сама перестраивает проекцию при расхождении.
func (s *Server) runActivity(w http.ResponseWriter, r *http.Request) {
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	runID := strings.TrimSpace(r.URL.Query().Get("run"))
	if project == "" || runID == "" {
		writeError(w, http.StatusBadRequest, errors.New("project and run are required"))
		return
	}
	if !s.gate.Allow(w, r, controlplane.RoleReader, project) {
		return
	}
	started := time.Now()
	snapshot, err := s.projections.Snapshot(r.Context(), s.store, project, runID, activityClearance(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("could not load events"))
		return
	}
	s.counters.recordSnapshot(time.Since(started))
	writeJSON(w, http.StatusOK, snapshot)
}

// activityClearance — допуск читателя к уровням visibility (§14): роль
// operator+ даёт специальные полномочия (restricted и служебные детали),
// обычный читатель видит user-уровень. Ограничение модели: командной модели
// членства нет — team-события отдаются в пределах ACL рана (см.
// activity.VisibilityTeam). Анонимный доступ возможен только при выключенном
// gate (локальная разработка) — без ограничений.
func activityClearance(r *http.Request) activity.Clearance {
	principal, ok := controlplane.FromContext(r.Context())
	if !ok {
		return activity.ClearanceRestricted
	}
	if principal.Role >= controlplane.RoleOperator {
		return activity.ClearanceRestricted
	}
	return activity.ClearanceUser
}

// visibleActivityEvents — нормализация журнала с серверным фильтром видимости
// (§14 «Сервер обязан самостоятельно применять ACL»): агрегаты Activity UI
// считаются над событиями в допуске читателя.
func visibleActivityEvents(r *http.Request, events []activity.Event) []activity.Event {
	return activity.FilterVisible(events, activityClearance(r))
}

// runActivityEvents — события Unified Activity Protocol с cursor-based
// пагинацией (§12 «Получение событий»): страница нумеруется сквозным
// sequence от after_sequence — клиент знает последнюю позицию (§12.1).
func (s *Server) runActivityEvents(w http.ResponseWriter, r *http.Request) {
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	runID := strings.TrimSpace(r.URL.Query().Get("run"))
	if project == "" || runID == "" {
		writeError(w, http.StatusBadRequest, errors.New("project and run are required"))
		return
	}
	if !s.gate.Allow(w, r, controlplane.RoleReader, project) {
		return
	}
	limit := 200
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	afterSequence := 0
	if raw := r.URL.Query().Get("after_sequence"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			afterSequence = n
		}
	}
	if afterSequence > 0 || r.URL.Query().Get("cursor") != "" {
		// Возврат клиента с курсора после разрыва — reconnect без потери
		// событий (§16 метрики: reconnect count).
		s.counters.recordStreamResume()
	}
	page, err := s.store.ListObservationPage(
		r.Context(),
		observation.Filter{Project: project, Run: runID, Limit: limit},
		r.URL.Query().Get("cursor"),
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("could not load events"))
		return
	}
	// Сквозной sequence (§3.1) + серверный ACL (§14): скрытые фильтром
	// события не занимают номер — следующая страница нумеруется от
	// последнего выданного sequence, дублей между страницами нет.
	events := activity.FilterVisible(activity.NormalizeAllFrom(page.Events, afterSequence), activityClearance(r))
	for i := range events {
		events[i].Sequence = afterSequence + i + 1
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"schema":      activity.Schema,
		"events":      events,
		"next_cursor": page.NextCursor,
	})
}

// runFocus — Focus Map запуска (docs/agent-observability.md §7): ресурсы
// с историей последних обращений собираются из журнала тем же проходом.
func (s *Server) runFocus(w http.ResponseWriter, r *http.Request) {
	events, ok := s.runActivityEventsFor(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, activity.BuildFocusMap(visibleActivityEvents(r, events)))
}

// runHealth — Execution Health запуска (docs/agent-observability.md §8):
// метрики, статусы §8.1 и аномалии §8.3 с доказательствами §8.4. Агрегат
// считается на чтение, но обнаруженные аномалии публикуются в журнал
// отдельным шагом «эмиссии перехода» (§8.3): on-read агрегаты остаются
// чистыми функциями — см. activity.EmitHealthAnomalies.
func (s *Server) runHealth(w http.ResponseWriter, r *http.Request) {
	events, ok := s.runActivityEventsFor(w, r)
	if !ok {
		return
	}
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	runID := strings.TrimSpace(r.URL.Query().Get("run"))
	normalized := events
	now := s.now()
	// Эмиссия идёт по полному журналу (серверная проекция над фактом, как
	// knowledge projection); ответ — агрегат над событиями в допуске
	// читателя (§14). Сбой эмиссии не блокирует чтение (§18.1).
	if _, err := activity.EmitHealthAnomalies(r.Context(), s.store, project, runID, normalized, now); err != nil {
		s.log.Warn("health anomaly emission failed", "error", err, "run", runID)
	}
	writeJSON(w, http.StatusOK, activity.ComputeHealth(activity.FilterVisible(normalized, activityClearance(r)), now))
}

// runGraph — Execution Graph запуска (docs/agent-observability.md §6):
// дерево этапов и зависимости собираются из журнала тем же проходом.
func (s *Server) runGraph(w http.ResponseWriter, r *http.Request) {
	events, ok := s.runActivityEventsFor(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, activity.BuildExecutionGraph(visibleActivityEvents(r, events)))
}

// runSupervisor — разбор поведения запуска Supervisor (docs/agent-observability.md
// §17 «Этап 6»): циклы, отклонение от плана, прогноз бюджета, рекомендации.
func (s *Server) runSupervisor(w http.ResponseWriter, r *http.Request) {
	events, ok := s.runActivityEventsFor(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, activity.AnalyzeSupervisor(visibleActivityEvents(r, events), time.Now()))
}

// runActivityEventsFor — события запуска для агрегатов Activity UI с
// проверкой полномочий (общий контур для focus/health/graph/supervisor).
// События отдаёт инкрементальная проекция (§8.2): применены ровно один раз,
// порядок и sequence — как в журнале.
func (s *Server) runActivityEventsFor(w http.ResponseWriter, r *http.Request) ([]activity.Event, bool) {
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	runID := strings.TrimSpace(r.URL.Query().Get("run"))
	if project == "" || runID == "" {
		writeError(w, http.StatusBadRequest, errors.New("project and run are required"))
		return nil, false
	}
	if !s.gate.Allow(w, r, controlplane.RoleReader, project) {
		return nil, false
	}
	events, err := s.projections.Events(r.Context(), s.store, project, runID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("could not load events"))
		return nil, false
	}
	return events, true
}

type RunSummary struct {
	RunID         string `json:"run_id"`
	Status        string `json:"status"`
	Turns         int    `json:"turns"`
	ToolCalls     int    `json:"tool_calls"`
	MCPRequests   int    `json:"mcp_requests"`
	KnowledgeUsed int    `json:"knowledge_used"`
}

func (s *Server) compareRuns(w http.ResponseWriter, r *http.Request) {
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	run1 := strings.TrimSpace(r.URL.Query().Get("run1"))
	run2 := strings.TrimSpace(r.URL.Query().Get("run2"))
	if project == "" || run1 == "" || run2 == "" {
		writeError(w, http.StatusBadRequest, errors.New("project, run1, and run2 are required"))
		return
	}
	if !s.gate.Allow(w, r, controlplane.RoleReader, project) {
		return
	}
	// Run visibility applies to both compared runs — one scoped summary next
	// to a leaked one would defeat the point.
	var actorScope []string
	scoped := false
	if principal, ok := controlplane.FromContext(r.Context()); ok {
		if actors, restricted := s.actorScope(r.Context(), principal); restricted {
			actorScope, scoped = actors, true
		}
	}
	summarize := func(runID string) (RunSummary, error) {
		filter := observation.Filter{Project: project, Run: runID, Limit: 500, ActorScope: actorScope}
		if !scoped {
			filter.ActorScope = nil
		}
		// Run visibility: a scoped principal gets an empty state for someone
		// else's run instead of its full event wall.
		if principal, ok := controlplane.FromContext(r.Context()); ok {
			if actors, restricted := s.actorScope(r.Context(), principal); restricted {
				filter.ActorScope = actors
			}
		}
		var allEvents []observation.Event
		cursor := ""
		for {
			page, err := s.store.ListObservationPage(r.Context(), filter, cursor)
			if err != nil {
				return RunSummary{}, err
			}
			allEvents = append(allEvents, page.Events...)
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
		var summary RunSummary
		summary.RunID = runID
		for _, ev := range allEvents {
			switch ev.Type {
			case "run.started":
				summary.Status = "started"
			case "run.completed":
				summary.Status = "completed"
			case "turn.completed":
				summary.Turns++
			case "tool.started":
				summary.ToolCalls++
				if strings.HasPrefix(ev.Data["tool"].(string), "mcp__") {
					summary.MCPRequests++
				}
			case "hint.used":
				summary.KnowledgeUsed++
			}
		}
		return summary, nil
	}
	s1, err := summarize(run1)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("could not load run1 events"))
		return
	}
	s2, err := summarize(run2)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("could not load run2 events"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"project": project, "run1": s1, "run2": s2})
}

// knowledgeView — та же проекция знаний, что показывает список (lenient:
// отравленные события скипаются в лог). Действия человека применяются к тому,
// что он видит: одна конфликтующая пере-предложенная запись в истории проекта
// не должна ронять 422 на всех кнопках сразу (инвалидация, челлендж, промоут,
// снятие связи, bulk). Strict-проекция остаётся инвариантом тестов
// (observation.ProjectKnowledge), а не условием кнопок.
func (s *Server) knowledgeView(events []observation.Event, project string) ([]observation.Knowledge, error) {
	return observation.ProjectKnowledgeLenient(events, func(msg string) {
		if s.log != nil {
			s.log.Warn("knowledge projection skipped events", "project", project, "detail", msg)
		}
	})
}

func (s *Server) invalidateObservationKnowledge(w http.ResponseWriter, r *http.Request) {
	var input invalidateObservationRequest
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	input.KnowledgeID = strings.TrimSpace(input.KnowledgeID)
	input.Project = strings.TrimSpace(input.Project)
	input.Actor.ID = strings.TrimSpace(input.Actor.ID)
	input.Reason = strings.TrimSpace(input.Reason)
	input.ReplacementID = strings.TrimSpace(input.ReplacementID)
	// Reason is optional (docs/knowledge-evolution.md: a human who sees an
	// outdated rule should not have to write an essay) — the journal invariant
	// (knowledge.invalidated carries a reason) is kept with a neutral default.
	if input.Reason == "" {
		input.Reason = "outdated (human verdict, no comment)"
	}
	if input.KnowledgeID == "" || input.Project == "" || input.Actor.ID == "" {
		writeError(w, http.StatusUnprocessableEntity, errors.New("knowledge_id, project, and actor.id are required"))
		return
	}
	if !s.gate.Allow(w, r, controlplane.RoleOperator, input.Project) {
		return
	}
	projectEvents, chain, err := s.visibleKnowledgeEvents(r.Context(), input.Project, nil, nil)
	if err != nil {
		s.writeKnowledgeHistoryError(w, input.Project, err)
		return
	}
	knowledge, err := s.knowledgeView(projectEvents, input.Project)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	knowledge = filterKnowledgeVisible(knowledge, input.Project, chain)
	var target *observation.Knowledge
	for i := range knowledge {
		if knowledge[i].ID == input.KnowledgeID {
			target = &knowledge[i]
			break
		}
	}
	if target == nil {
		writeError(w, http.StatusNotFound, observation.ErrKnowledgeNotFound)
		return
	}
	if target.State == "corrected" || target.State == "superseded" || target.State == "invalidated" {
		writeError(w, http.StatusConflict, errors.New("knowledge is already retired"))
		return
	}
	// Invalidation with a successor is a supersession, not a bare retirement:
	// hints then offer the replacement in place of the retired rule
	// (docs/plan-priming-relevance.md §10, «замена предлагается вместо
	// исключения»). The successor must be a visible, live item — never itself,
	// never another retired rule.
	eventType := "knowledge.invalidated"
	eventData := map[string]any{"knowledge_id": input.KnowledgeID, "reason": input.Reason, "method": "manual"}
	if input.ReplacementID != "" {
		if input.ReplacementID == input.KnowledgeID {
			writeError(w, http.StatusUnprocessableEntity, errors.New("replacement_id must differ from knowledge_id"))
			return
		}
		var replacement *observation.Knowledge
		for i := range knowledge {
			if knowledge[i].ID == input.ReplacementID {
				replacement = &knowledge[i]
				break
			}
		}
		if replacement == nil {
			writeError(w, http.StatusNotFound, errors.New("replacement knowledge not found"))
			return
		}
		if replacement.State == "corrected" || replacement.State == "superseded" || replacement.State == "invalidated" {
			writeError(w, http.StatusConflict, errors.New("replacement knowledge is already retired"))
			return
		}
		eventType = "knowledge.superseded"
		eventData["replacement_id"] = input.ReplacementID
	}
	event := observation.Event{
		Schema: observation.Schema, EventID: newUUID(), OccurredAt: s.now().UTC(),
		Source:   observation.Source{ID: "temporality-manual", Integration: "temporality", Version: "1"},
		Context:  observation.Context{Project: input.Project, Run: input.Run, Actor: input.Actor},
		Type:     eventType,
		Data:     eventData,
		Evidence: input.Evidence,
	}
	if err = event.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	event.ReceivedAt = s.now().UTC()
	if _, err = s.store.AppendObservation(r.Context(), event); err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("could not record invalidation"))
		return
	}
	s.invalidateKnowledgeNow(input.Project)
	writeJSON(w, http.StatusCreated, event)
}

type promoteObservationRequest struct {
	KnowledgeID string                 `json:"knowledge_id"`
	Project     string                 `json:"project"`
	Run         string                 `json:"run,omitempty"`
	Actor       observation.Actor      `json:"actor"`
	ScopeKind   string                 `json:"scope_kind"`
	ScopeID     string                 `json:"scope_id,omitempty"`
	Reason      string                 `json:"reason"`
	Evidence    []observation.Evidence `json:"evidence,omitempty"`
}

type challengeObservationRequest struct {
	KnowledgeID string                 `json:"knowledge_id"`
	Project     string                 `json:"project"`
	Run         string                 `json:"run,omitempty"`
	Actor       observation.Actor      `json:"actor"`
	Reason      string                 `json:"reason"`
	Evidence    []observation.Evidence `json:"evidence,omitempty"`
}

// challengeObservationKnowledge records a manual doubt: the knowledge stays
// visible but is marked challenged, so hints offer it with a caution instead
// of presenting it as an established rule (docs/knowledge-evolution.md §4).
// Unlike invalidation it never retires the item — a later confirmation or
// correction still decides its fate.
func (s *Server) challengeObservationKnowledge(w http.ResponseWriter, r *http.Request) {
	var input challengeObservationRequest
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	input.KnowledgeID = strings.TrimSpace(input.KnowledgeID)
	input.Project = strings.TrimSpace(input.Project)
	input.Actor.ID = strings.TrimSpace(input.Actor.ID)
	input.Reason = strings.TrimSpace(input.Reason)
	// Reason is optional — a doubt is a flag, not a verdict; the journal
	// invariant (knowledge.challenged carries a reason) is kept with a
	// neutral default.
	if input.Reason == "" {
		input.Reason = "needs verification (human flag, no comment)"
	}
	if input.KnowledgeID == "" || input.Project == "" || input.Actor.ID == "" {
		writeError(w, http.StatusUnprocessableEntity, errors.New("knowledge_id, project, and actor.id are required"))
		return
	}
	if !s.gate.Allow(w, r, controlplane.RoleOperator, input.Project) {
		return
	}
	events, chain, err := s.visibleKnowledgeEvents(r.Context(), input.Project, nil, nil)
	if err != nil {
		s.writeKnowledgeHistoryError(w, input.Project, err)
		return
	}
	knowledge, err := s.knowledgeView(events, input.Project)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	knowledge = filterKnowledgeVisible(knowledge, input.Project, chain)
	var target *observation.Knowledge
	for i := range knowledge {
		if knowledge[i].ID == input.KnowledgeID {
			target = &knowledge[i]
			break
		}
	}
	if target == nil {
		writeError(w, http.StatusNotFound, observation.ErrKnowledgeNotFound)
		return
	}
	if target.State == "corrected" || target.State == "superseded" || target.State == "invalidated" {
		writeError(w, http.StatusConflict, errors.New("knowledge is already retired"))
		return
	}
	event := observation.Event{
		Schema: observation.Schema, EventID: newUUID(), OccurredAt: s.now().UTC(),
		Source:   observation.Source{ID: "temporality-manual", Integration: "temporality", Version: "1"},
		Context:  observation.Context{Project: input.Project, Run: input.Run, Actor: input.Actor},
		Type:     "knowledge.challenged",
		Data:     map[string]any{"knowledge_id": input.KnowledgeID, "reason": input.Reason, "method": "manual"},
		Evidence: input.Evidence,
	}
	if err = event.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	event.ReceivedAt = s.now().UTC()
	if _, err = s.store.AppendObservation(r.Context(), event); err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("could not record challenge"))
		return
	}
	s.invalidateKnowledgeNow(input.Project)
	writeJSON(w, http.StatusCreated, event)
}

// bulkObservationKnowledgeCap bounds one bulk call: the UI batch dialogs page
// their selections, and an unbounded id list could hold the journal append
// loop hostage.
const bulkObservationKnowledgeCap = 500

type bulkObservationRequest struct {
	Project string            `json:"project"`
	Actor   observation.Actor `json:"actor"`
	Action  string            `json:"action"` // confirm | invalidate
	Reason  string            `json:"reason,omitempty"`
	IDs     []string          `json:"ids"`
	Run     string            `json:"run,omitempty"`
}

type bulkObservationResult struct {
	KnowledgeID string `json:"knowledge_id"`
	OK          bool   `json:"ok"`
	Error       string `json:"error,omitempty"`
}

// bulkObservationKnowledge applies one verdict (confirm | invalidate) to many
// knowledge items in one call — the settle queue for a backlog of challenges
// (a live installation accumulated 2289). One projection load serves the
// whole batch: each id is checked against the same snapshot, the verdict
// events append sequentially, and the projection cache invalidates once at
// the end. Per-item errors (unknown id, already retired) do not abort the
// batch — the response names them, the UI shows what landed.
func (s *Server) bulkObservationKnowledge(w http.ResponseWriter, r *http.Request) {
	var input bulkObservationRequest
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	input.Project = strings.TrimSpace(input.Project)
	input.Actor.ID = strings.TrimSpace(input.Actor.ID)
	input.Action = strings.TrimSpace(input.Action)
	input.Reason = strings.TrimSpace(input.Reason)
	if input.Project == "" || input.Actor.ID == "" || len(input.IDs) == 0 {
		writeError(w, http.StatusUnprocessableEntity, errors.New("project, actor.id, and ids are required"))
		return
	}
	if input.Action != "confirm" && input.Action != "invalidate" {
		writeError(w, http.StatusUnprocessableEntity, errors.New("action must be confirm or invalidate"))
		return
	}
	if len(input.IDs) > bulkObservationKnowledgeCap {
		writeError(w, http.StatusUnprocessableEntity, fmt.Errorf("at most %d ids per call", bulkObservationKnowledgeCap))
		return
	}
	if !s.gate.Allow(w, r, controlplane.RoleOperator, input.Project) {
		return
	}
	projectEvents, chain, err := s.visibleKnowledgeEvents(r.Context(), input.Project, nil, nil)
	if err != nil {
		s.writeKnowledgeHistoryError(w, input.Project, err)
		return
	}
	knowledge, err := s.knowledgeView(projectEvents, input.Project)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	knowledge = filterKnowledgeVisible(knowledge, input.Project, chain)
	byID := make(map[string]observation.Knowledge, len(knowledge))
	for _, item := range knowledge {
		byID[item.ID] = item
	}

	reason := input.Reason
	if reason == "" {
		reason = "bulk human verdict (no comment)"
	}
	results := make([]bulkObservationResult, 0, len(input.IDs))
	recorded := 0
	for _, id := range input.IDs {
		id = strings.TrimSpace(id)
		result := bulkObservationResult{KnowledgeID: id}
		item, ok := byID[id]
		switch {
		case id == "":
			result.Error = "empty id"
		case !ok:
			result.Error = "not found"
		case item.State == "corrected" || item.State == "superseded" || item.State == "invalidated":
			result.Error = "already retired"
		}
		if result.Error == "" {
			eventType := "knowledge.invalidated"
			if input.Action == "confirm" {
				eventType = "knowledge.confirmed"
			}
			event := observation.Event{
				Schema: observation.Schema, EventID: newUUID(), OccurredAt: s.now().UTC(),
				Source:  observation.Source{ID: "temporality-manual", Integration: "temporality", Version: "1"},
				Context: observation.Context{Project: input.Project, Run: input.Run, Actor: input.Actor},
				Type:    eventType,
				Data:    map[string]any{"knowledge_id": id, "reason": reason, "method": "manual"},
			}
			if err := event.Validate(); err != nil {
				result.Error = err.Error()
			} else {
				event.ReceivedAt = s.now().UTC()
				if _, err := s.store.AppendObservation(r.Context(), event); err != nil {
					result.Error = "append failed"
				} else {
					result.OK = true
					recorded++
				}
			}
		}
		results = append(results, result)
	}
	if recorded > 0 {
		s.invalidateKnowledgeNow(input.Project)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results, "recorded": recorded})
}

type knowledgeRelationVerdictRequest struct {
	Project     string                 `json:"project"`
	KnowledgeID string                 `json:"knowledge_id"`
	TargetID    string                 `json:"target_id"`
	Actor       observation.Actor      `json:"actor"`
	Reason      string                 `json:"reason,omitempty"`
	Evidence    []observation.Evidence `json:"evidence,omitempty"`
}

// dismissKnowledgeRelation records the human verdict «this pair is not a
// conflict» (knowledge.relation_dismissed): the pair leaves every future
// candidate pool for good (pairDismissed), which is the only way a curator
// can drain heuristic noise without touching either statement's lifecycle.
func (s *Server) dismissKnowledgeRelation(w http.ResponseWriter, r *http.Request) {
	var input knowledgeRelationVerdictRequest
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	input.Project = strings.TrimSpace(input.Project)
	input.KnowledgeID = strings.TrimSpace(input.KnowledgeID)
	input.TargetID = strings.TrimSpace(input.TargetID)
	input.Actor.ID = strings.TrimSpace(input.Actor.ID)
	input.Reason = strings.TrimSpace(input.Reason)
	if input.Project == "" || input.KnowledgeID == "" || input.TargetID == "" || input.Actor.ID == "" {
		writeError(w, http.StatusUnprocessableEntity, errors.New("project, knowledge_id, target_id, and actor.id are required"))
		return
	}
	if input.KnowledgeID == input.TargetID {
		writeError(w, http.StatusUnprocessableEntity, errors.New("knowledge_id and target_id must differ"))
		return
	}
	if !s.gate.Allow(w, r, controlplane.RoleOperator, input.Project) {
		return
	}
	// Both endpoints must be visible to the caller: a verdict about unseen
	// knowledge is a guess, not a decision.
	events, chain, err := s.visibleKnowledgeEvents(r.Context(), input.Project, nil, nil)
	if err != nil {
		s.writeKnowledgeHistoryError(w, input.Project, err)
		return
	}
	knowledge, err := s.knowledgeView(events, input.Project)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	knowledge = filterKnowledgeVisible(knowledge, input.Project, chain)
	seen := map[string]bool{}
	for i := range knowledge {
		if knowledge[i].ID == input.KnowledgeID || knowledge[i].ID == input.TargetID {
			seen[knowledge[i].ID] = true
		}
	}
	if !seen[input.KnowledgeID] {
		writeError(w, http.StatusNotFound, observation.ErrKnowledgeNotFound)
		return
	}
	if !seen[input.TargetID] {
		writeError(w, http.StatusNotFound, errors.New("target knowledge not found in this project"))
		return
	}
	if input.Reason == "" {
		input.Reason = "not a contradiction (human verdict, no comment)"
	}
	event := observation.Event{
		Schema: observation.Schema, EventID: newUUID(), OccurredAt: s.now().UTC(),
		Source:  observation.Source{ID: "temporality-manual", Integration: "temporality", Version: "1"},
		Context: observation.Context{Project: input.Project, Actor: input.Actor},
		Type:    "knowledge.relation_dismissed",
		Data: map[string]any{
			"knowledge_id": input.KnowledgeID, "target_id": input.TargetID,
			"relation": "unrelated", "method": "manual", "reason": input.Reason,
		},
		Evidence: input.Evidence,
	}
	if err = event.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	event.ReceivedAt = s.now().UTC()
	if _, err = s.store.AppendObservation(r.Context(), event); err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("could not record the relation verdict"))
		return
	}
	s.invalidateKnowledgeNow(input.Project)
	writeJSON(w, http.StatusCreated, event)
}

// filterKnowledgeVisible narrows a projected knowledge list to what the
// project may see: own items, organization-scoped items, and org_unit-scoped
// items whose unit is in the project's visibility chain.
func filterKnowledgeVisible(knowledge []observation.Knowledge, project string, unitChain []string) []observation.Knowledge {
	filtered := make([]observation.Knowledge, 0, len(knowledge))
	for _, item := range knowledge {
		if knowledgeVisibleTo(item, project, unitChain) {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

// promoteObservationKnowledge records an explicit scope widening
// (project → org_unit / organization) with provenance: the actor, the reason
// and the previous scope all land in the emitted event
// (docs/knowledge-evolution.md §5: generalization is a separate deliberate
// act, never an automatic consequence of looking useful).
func (s *Server) promoteObservationKnowledge(w http.ResponseWriter, r *http.Request) {
	var input promoteObservationRequest
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	input.KnowledgeID = strings.TrimSpace(input.KnowledgeID)
	input.Project = strings.TrimSpace(input.Project)
	input.ScopeKind = strings.TrimSpace(input.ScopeKind)
	input.ScopeID = strings.TrimSpace(input.ScopeID)
	input.Actor.ID = strings.TrimSpace(input.Actor.ID)
	input.Reason = strings.TrimSpace(input.Reason)
	if input.Reason == "" {
		input.Reason = "promoted by human (no comment)"
	}
	if input.KnowledgeID == "" || input.Project == "" || input.Actor.ID == "" {
		writeError(w, http.StatusUnprocessableEntity, errors.New("knowledge_id, project, and actor.id are required"))
		return
	}
	if input.ScopeKind != "org_unit" && input.ScopeKind != "organization" {
		writeError(w, http.StatusUnprocessableEntity, errors.New("scope_kind must be org_unit or organization"))
		return
	}
	if input.ScopeKind == "org_unit" && input.ScopeID == "" {
		writeError(w, http.StatusUnprocessableEntity, errors.New("scope_id is required for org_unit scope"))
		return
	}
	if input.ScopeKind == "organization" && input.ScopeID != "" {
		writeError(w, http.StatusUnprocessableEntity, errors.New("scope_id must be empty for organization scope"))
		return
	}
	// Widening visibility affects other projects: match the invalidate gate.
	if !s.gate.Allow(w, r, controlplane.RoleOperator, input.Project) {
		return
	}
	if s.unitExists != nil && input.ScopeKind == "org_unit" && !s.unitExists(r.Context(), input.ScopeID) {
		writeError(w, http.StatusUnprocessableEntity, errors.New("scope_id refers to an unknown org unit"))
		return
	}
	events, chain, err := s.visibleKnowledgeEvents(r.Context(), input.Project, nil, nil)
	if err != nil {
		s.writeKnowledgeHistoryError(w, input.Project, err)
		return
	}
	knowledge, err := s.knowledgeView(events, input.Project)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	knowledge = filterKnowledgeVisible(knowledge, input.Project, chain)
	var target *observation.Knowledge
	for i := range knowledge {
		if knowledge[i].ID == input.KnowledgeID {
			target = &knowledge[i]
			break
		}
	}
	if target == nil {
		writeError(w, http.StatusNotFound, observation.ErrKnowledgeNotFound)
		return
	}
	if target.State == "corrected" || target.State == "superseded" || target.State == "invalidated" {
		writeError(w, http.StatusConflict, errors.New("retired knowledge cannot be promoted"))
		return
	}
	if target.ScopeKind == "organization" {
		writeError(w, http.StatusConflict, errors.New("knowledge is already organization-scoped"))
		return
	}
	if target.ScopeKind == input.ScopeKind && target.ScopeID == input.ScopeID {
		writeError(w, http.StatusConflict, errors.New("knowledge already has the requested scope"))
		return
	}
	event := observation.Event{
		Schema: observation.Schema, EventID: newUUID(), OccurredAt: s.now().UTC(),
		Source:  observation.Source{ID: "temporality-manual", Integration: "temporality", Version: "1"},
		Context: observation.Context{Project: input.Project, Run: input.Run, Actor: input.Actor},
		Type:    "knowledge.promoted",
		Data: map[string]any{
			"knowledge_id": input.KnowledgeID, "scope_kind": input.ScopeKind, "scope_id": input.ScopeID,
			"from_scope_kind": target.ScopeKind, "from_scope_id": target.ScopeID,
			"reason": input.Reason,
		},
		Evidence: input.Evidence,
	}
	if err = event.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	event.ReceivedAt = s.now().UTC()
	if _, err = s.store.AppendObservation(r.Context(), event); err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("could not record promotion"))
		return
	}
	s.invalidateAllKnowledge()
	writeJSON(w, http.StatusCreated, event)
}

type knowledgeExploreObservationRequest struct {
	Project           string   `json:"project"`
	Operation         string   `json:"operation"`
	Question          string   `json:"question,omitempty"`
	Targets           []string `json:"targets,omitempty"`
	Relations         []string `json:"relations,omitempty"`
	MaxDepth          int      `json:"max_depth,omitempty"`
	MaxItems          int      `json:"max_items,omitempty"`
	IncludeCandidates bool     `json:"include_candidates,omitempty"`
	AsOf              string   `json:"as_of,omitempty"`
	KnownAt           string   `json:"known_at,omitempty"`
}

// exploreObservationKnowledge backs the read-only research surface
// (docs/agent-knowledge-exploration.md §4): orient, search, expand, trace,
// compare and synthesize over the caller's visible knowledge. Visibility,
// bitemporal slicing and authorization resolve exactly like every other
// knowledge endpoint — the engine only ever sees what the caller may see.
func (s *Server) exploreObservationKnowledge(w http.ResponseWriter, r *http.Request) {
	var input knowledgeExploreObservationRequest
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	input.Project = strings.TrimSpace(input.Project)
	input.Operation = strings.TrimSpace(input.Operation)
	input.Question = strings.TrimSpace(input.Question)
	if input.Project == "" {
		writeError(w, http.StatusBadRequest, errors.New("project is required"))
		return
	}
	if !s.gate.Allow(w, r, controlplane.RoleReader, input.Project) {
		return
	}
	var asOf, knownAt *time.Time
	if input.AsOf != "" {
		parsed, err := time.Parse(time.RFC3339Nano, input.AsOf)
		if err != nil {
			writeError(w, http.StatusBadRequest, errors.New("as_of must be RFC3339"))
			return
		}
		asOf = &parsed
	}
	if input.KnownAt != "" {
		parsed, err := time.Parse(time.RFC3339Nano, input.KnownAt)
		if err != nil {
			writeError(w, http.StatusBadRequest, errors.New("known_at must be RFC3339"))
			return
		}
		knownAt = &parsed
	}
	switch input.Operation {
	case observation.ExploreOrient:
		// orient without a question is the full area map ranked by size — that
		// is the landing view of the knowledge explorer, not an input error.
	case observation.ExploreSearch:
		if input.Question == "" {
			writeError(w, http.StatusUnprocessableEntity, errors.New(input.Operation+" requires a question"))
			return
		}
	case observation.ExploreExpand, observation.ExploreTrace:
		if len(input.Targets) == 0 {
			writeError(w, http.StatusUnprocessableEntity, errors.New(input.Operation+" requires targets"))
			return
		}
	case observation.ExploreCompare:
		// compare without targets auto-detects conflicts across the visible
		// base — that is its discovery mode, not an input error.
	case observation.ExploreSynthesize:
		if len(input.Targets) == 0 && input.Question == "" {
			writeError(w, http.StatusUnprocessableEntity, errors.New(input.Operation+" requires targets or a question"))
			return
		}
	default:
		writeError(w, http.StatusUnprocessableEntity, fmt.Errorf("operation must be one of %s, %s, %s, %s, %s, %s", observation.ExploreOrient, observation.ExploreSearch, observation.ExploreExpand, observation.ExploreTrace, observation.ExploreCompare, observation.ExploreSynthesize))
		return
	}
	if len([]rune(input.Question)) > 4096 {
		writeError(w, http.StatusUnprocessableEntity, errors.New("question exceeds the 4096 character limit"))
		return
	}
	if len(input.Targets) > observation.ExploreMaxTargets {
		writeError(w, http.StatusUnprocessableEntity, fmt.Errorf("targets must contain at most %d ids", observation.ExploreMaxTargets))
		return
	}
	if len(input.Relations) > observation.ExploreMaxRelations {
		writeError(w, http.StatusUnprocessableEntity, fmt.Errorf("relations must contain at most %d types", observation.ExploreMaxRelations))
		return
	}
	if input.MaxItems < 0 || input.MaxItems > observation.ExploreMaxItems {
		writeError(w, http.StatusUnprocessableEntity, fmt.Errorf("max_items must be between 1 and %d", observation.ExploreMaxItems))
		return
	}
	if input.MaxDepth < 0 || input.MaxDepth > observation.ExploreMaxDepth {
		writeError(w, http.StatusUnprocessableEntity, fmt.Errorf("max_depth must be between 1 and %d", observation.ExploreMaxDepth))
		return
	}
	// Same projection cache as the listing: with as_of/known_at the cache is
	// bypassed and the slice is computed fresh (bitemporal inputs cannot be
	// cache keys), without them the cached projection is served as-is.
	knowledge, _, err := s.cachedKnowledge(r.Context(), input.Project, asOf, knownAt)
	if err != nil {
		s.writeKnowledgeHistoryError(w, input.Project, err)
		return
	}
	// Statement vectors sharpen the conflict candidates ("same fact" vs
	// "same topic words"): best-effort — a store without embeddings keeps the
	// lexical gate. Only the conflict-bearing operations pay the load.
	var embeddings map[string][]float32
	if input.Operation == observation.ExploreCompare || input.Operation == observation.ExploreSynthesize {
		if store, ok := s.store.(mapStore); ok {
			if vectors, err := store.ListKnowledgeEmbeddings(r.Context(), "", nil); err == nil {
				embeddings = vectors
			}
		}
	}
	result := observation.ExploreKnowledgeWithEmbeddings(knowledge, embeddings, observation.ExploreQuery{
		Operation: input.Operation, Question: input.Question, Targets: input.Targets,
		Relations: input.Relations, MaxDepth: input.MaxDepth, MaxItems: input.MaxItems,
		IncludeCandidates: input.IncludeCandidates,
	})
	writeJSON(w, http.StatusOK, result)
}

type observationHintRequest struct {
	Project            string            `json:"project"`
	Run                string            `json:"run,omitempty"`
	Task               string            `json:"task,omitempty"`
	Actor              observation.Actor `json:"actor,omitempty"`
	Query              string            `json:"query,omitempty"`
	Tool               string            `json:"tool,omitempty"`
	ToolResult         string            `json:"tool_result,omitempty"`
	Trigger            string            `json:"trigger,omitempty"`
	ActivationID       string            `json:"activation_id,omitempty"`
	MCPServer          string            `json:"mcp_server,omitempty"`
	ErrorClass         string            `json:"error_class,omitempty"`
	ActivationSourceID string            `json:"activation_source_id,omitempty"`
	Entities           []string          `json:"entities,omitempty"`
	Topics             []string          `json:"topics,omitempty"`
	Limit              int               `json:"limit,omitempty"`
	// ActiveSkills carries the digests of skills already attached to the
	// agent's prompt (plan-priming-relevance.md §7); duplicating candidates
	// are demoted, not excluded.
	ActiveSkills []observation.HintSkill `json:"active_skills,omitempty"`
	// IssuedKnowledgeIDs suppresses knowledge already offered in this run.
	IssuedKnowledgeIDs []string `json:"issued_knowledge_ids,omitempty"`
	// Embedding is the semantic vector of the query text, computed by the
	// kernel with the supervisor embeddings model. Optional: without it the
	// matcher runs purely lexical.
	Embedding []float32 `json:"embedding,omitempty"`
	// EmbeddingModel names the model that produced the query embedding; the
	// stored knowledge vectors stamped with the same model are the match set.
	EmbeddingModel string `json:"embedding_model,omitempty"`
	// TeamRunRoot names the team program root run (docs/agent-teams.md §8):
	// knowledge proposed or confirmed by any run under that root (the root
	// itself or ids prefixed "<root>/") is additionally admitted to the hints
	// of every slot of the team.
	TeamRunRoot string `json:"team_root,omitempty"`
}

// priorTaskIssued lists knowledge already offered to this task by earlier
// activations (docs/plan-priming-relevance.md §7): a chat task keeps one
// conversation across runs, and without this the same block is offered again
// at every run start — the run-scoped issued list dies with its run. Best
// effort: a listing failure costs the suppression, never the hints.
//
// Offers are read newest-first and capped: the API accepts at most 64 issued
// ids, and a long-lived conversation must not grow an unbounded deny list.
func (s *Server) priorTaskIssued(ctx context.Context, project, task string) []string {
	page, err := s.store.ListObservationPage(ctx, observation.Filter{
		Project: project, Task: task, Type: "hint.offered", Order: "desc", Limit: 64,
	}, "")
	if err != nil {
		s.log.Warn("load prior task hints", "error", err, "project", project, "task", task)
		return nil
	}
	seen := make(map[string]bool, len(page.Events))
	ids := make([]string, 0, len(page.Events))
	for _, event := range page.Events {
		id, _ := event.Data["knowledge_id"].(string)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}

func (s *Server) activateObservationHints(w http.ResponseWriter, r *http.Request) {
	var input observationHintRequest
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	input.Project = strings.TrimSpace(input.Project)
	input.Query = strings.TrimSpace(input.Query)
	input.Tool = strings.TrimSpace(input.Tool)
	input.Trigger = strings.TrimSpace(input.Trigger)
	input.ActivationID = strings.TrimSpace(input.ActivationID)
	input.MCPServer = strings.TrimSpace(input.MCPServer)
	input.ErrorClass = strings.TrimSpace(input.ErrorClass)
	input.ActivationSourceID = strings.TrimSpace(input.ActivationSourceID)
	if input.Trigger == "" {
		input.Trigger = "task.priming"
	}
	if input.Trigger != "task.priming" && input.Trigger != "tool.failed" && input.Trigger != "mcp.first_call" {
		writeError(w, http.StatusUnprocessableEntity, errors.New("trigger must be task.priming, tool.failed or mcp.first_call"))
		return
	}
	if len([]rune(input.Query)) > 4096 || len([]rune(input.ToolResult)) > 8192 {
		writeError(w, http.StatusUnprocessableEntity, errors.New("query exceeds the 4096 character limit or tool_result exceeds the 8192 character limit"))
		return
	}
	queryText := strings.TrimSpace(strings.Join([]string{input.Query, input.Tool, input.ToolResult}, " "))
	if input.Project == "" || (queryText == "" && len(input.Entities) == 0 && len(input.Topics) == 0) {
		writeError(w, http.StatusUnprocessableEntity, errors.New("project and at least one query/entity/topic are required"))
		return
	}
	if !s.gate.Allow(w, r, controlplane.RoleReader, input.Project) {
		return
	}
	if input.Limit < 0 || input.Limit > 20 {
		writeError(w, http.StatusUnprocessableEntity, errors.New("limit must be between 1 and 20"))
		return
	}
	if len(input.ActiveSkills) > 16 {
		writeError(w, http.StatusUnprocessableEntity, errors.New("active_skills must contain at most 16 skills"))
		return
	}
	skillSummaryRunes := 0
	for _, skill := range input.ActiveSkills {
		skillSummaryRunes += len([]rune(skill.Summary))
	}
	if skillSummaryRunes > 8192 {
		writeError(w, http.StatusUnprocessableEntity, errors.New("active_skills summaries exceed the 8192 character limit in total"))
		return
	}
	if len(input.IssuedKnowledgeIDs) > 64 {
		writeError(w, http.StatusUnprocessableEntity, errors.New("issued_knowledge_ids must contain at most 64 ids"))
		return
	}
	if len([]rune(input.TeamRunRoot)) > 256 {
		writeError(w, http.StatusUnprocessableEntity, errors.New("team_root exceeds the 256 character limit"))
		return
	}
	if len(input.ActivationID) > 256 || len(input.ActivationSourceID) > 512 || len(input.MCPServer) > 256 || len(input.ErrorClass) > 128 {
		writeError(w, http.StatusUnprocessableEntity, errors.New("activation metadata exceeds size limits"))
		return
	}
	// The plain per-turn path rides the shared projection cache (the same
	// cachedKnowledge entry the listing fills). Team-run queries keep the full
	// event-stream path: the run-tree scan below needs the raw visible events,
	// which the cache (projected items only) does not retain.
	var knowledge []observation.Knowledge
	var teamRunKnowledgeIDs []string
	if input.TeamRunRoot != "" {
		events, chain, err := s.visibleKnowledgeEvents(r.Context(), input.Project, nil, nil)
		if err != nil {
			writeError(w, http.StatusInternalServerError, errors.New("could not load project knowledge history"))
			return
		}
		// Lenient, как и в computeKnowledge: team-run hints идут по полной
		// истории проекта — одна отравленная ссылка не должна ронять ход чата.
		projected, err := observation.ProjectKnowledgeLenient(events, func(msg string) {
			if s.log != nil {
				s.log.Warn("knowledge projection skipped events", "project", input.Project, "detail", msg)
			}
		})
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err)
			return
		}
		knowledge = s.withAreaAliases(r.Context(), input.Project, filterKnowledgeVisible(projected, input.Project, chain))
		// Team-run scoping (docs/agent-teams.md §8): knowledge whose proposal or
		// confirmation originated under the team root is collected from the same
		// event stream the projection just consumed — no extra store round-trip.
		root := input.TeamRunRoot
		seenTeamRun := make(map[string]bool)
		for _, event := range events {
			if event.Type != "knowledge.proposed" && event.Type != "knowledge.confirmed" {
				continue
			}
			if run := event.Context.Run; run == root || strings.HasPrefix(run, root+"/") {
				if id, _ := event.Data["knowledge_id"].(string); id != "" && !seenTeamRun[id] {
					seenTeamRun[id] = true
					teamRunKnowledgeIDs = append(teamRunKnowledgeIDs, id)
				}
			}
		}
	} else {
		cached, _, err := s.cachedKnowledge(r.Context(), input.Project, nil, nil)
		if err != nil {
			// Hints are advisory: the kernel degrades to an empty context block
			// on any error, so a 500 here only converts a sick projection into
			// a failed chat turn. Answer honestly empty instead — the same
			// contract a brand-new project already gets.
			if s.log != nil {
				s.log.Warn("knowledge projection unavailable; hints degrade to empty", "project", input.Project, "error", err)
			}
		} else {
			knowledge = cached
		}
	}
	// Semantic tier inputs: the query embedding rides the request; knowledge
	// vectors come from the store when it supports them (postgres journal),
	// filtered to this project's visible knowledge ids so one hints call no
	// longer loads every project's vectors. Any failure degrades to the
	// lexical matcher.
	var knowledgeEmbeddings map[string][]float32
	embeddingUsed := false
	if len(input.Embedding) > 0 && input.EmbeddingModel != "" && len(knowledge) > 0 {
		if len(input.Embedding) <= 4096 {
			if store, ok := s.store.(interface {
				ListKnowledgeEmbeddings(context.Context, string, []string) (map[string][]float32, error)
			}); ok {
				ids := make([]string, 0, len(knowledge))
				for _, item := range knowledge {
					ids = append(ids, item.ID)
				}
				if vectors, err := store.ListKnowledgeEmbeddings(r.Context(), input.EmbeddingModel, ids); err != nil {
					s.log.Warn("load knowledge embeddings; semantic tier skipped", "error", err)
				} else if len(vectors) > 0 {
					knowledgeEmbeddings = vectors
					embeddingUsed = true
				}
			}
		}
	}
	// Cross-run suppression on priming: the issued ids the kernel passes cover
	// only what THIS run already saw, but a chat task starts a new run per
	// message — every one of them re-asked for the same top of the ranking.
	// The task's own offer history closes that hole at the run start; dynamic
	// activations keep relying on the in-run list.
	issuedIDs := input.IssuedKnowledgeIDs
	if input.Trigger == "task.priming" && input.Task != "" {
		issuedIDs = append(issuedIDs, s.priorTaskIssued(r.Context(), input.Project, input.Task)...)
	}
	hints := observation.FindHints(knowledge, observation.HintQuery{Text: queryText, Entities: input.Entities, Topics: input.Topics, Limit: input.Limit, ActiveSkills: input.ActiveSkills, IssuedKnowledgeIDs: issuedIDs, TeamRunKnowledgeIDs: teamRunKnowledgeIDs, Embedding: input.Embedding, KnowledgeEmbeddings: knowledgeEmbeddings, Now: time.Now()})
	activationID := input.ActivationID
	if activationID == "" {
		activationID = newUUID()
	}
	context := observation.Context{Project: input.Project, Run: input.Run, Task: input.Task, Actor: input.Actor}
	// Activation telemetry in one frame: hint.query plus one hint.offered per
	// offer, appended by a single batched store call. Hint IDs ride on the
	// hints before any write is attempted — they belong to the answer, not to
	// the journal.
	telemetry := make([]observation.Event, 0, 1+len(hints))
	telemetry = append(telemetry, observation.Event{
		Schema: observation.Schema, EventID: activationID, OccurredAt: s.now().UTC(), ReceivedAt: s.now().UTC(),
		Source:  observation.Source{ID: "temporality-activation", Integration: "temporality", Version: "1"},
		Context: context, Type: "hint.query",
		Data: map[string]any{"activation_id": activationID, "trigger": input.Trigger, "activation_source_id": input.ActivationSourceID, "tool": input.Tool, "mcp_server": input.MCPServer, "error_class": input.ErrorClass, "candidate_count": len(hints), "matcher": observation.HintsAlgorithmVersion, "algorithm_version": observation.HintsAlgorithmVersion, "has_text_query": queryText != "", "active_skill_count": len(input.ActiveSkills), "issued_knowledge_count": len(issuedIDs), "team_root": input.TeamRunRoot, "team_run_knowledge_count": len(teamRunKnowledgeIDs), "semantic_tier": embeddingUsed},
	})
	for i := range hints {
		offerID := newUUID()
		hints[i].HintID = offerID
		hints[i].OfferEventID = offerID
		telemetry = append(telemetry, observation.Event{
			Schema: observation.Schema, EventID: offerID, OccurredAt: s.now().UTC(), ReceivedAt: s.now().UTC(),
			Source:  observation.Source{ID: "temporality-activation", Integration: "temporality", Version: "1"},
			Context: context, Type: "hint.offered",
			// The proposition rides along so run timelines show what was actually
			// suggested — raw hint/knowledge ids mean nothing to a human.
			Data: map[string]any{"hint_id": offerID, "activation_id": activationID, "knowledge_id": hints[i].KnowledgeID, "state": hints[i].State, "matched_by": hints[i].MatchedBy, "proposition": hints[i].Proposition, "trigger": input.Trigger, "activation_source_id": input.ActivationSourceID, "algorithm_version": observation.HintsAlgorithmVersion},
		})
	}
	// Telemetry is advisory: a storage failure costs reuse statistics, not the
	// agent's prompt — log it and ship the hints either way.
	s.recordHintTelemetry(r, telemetry)
	writeJSON(w, http.StatusOK, map[string]any{
		"activation_id": activationID, "matcher": observation.HintsAlgorithmVersion, "algorithm_version": observation.HintsAlgorithmVersion,
		"context_block": map[string]any{"type": "temporality.memory", "activation_id": activationID, "items": hints},
		"hints":         hints, "count": len(hints),
	})
}

// recordHintTelemetry persists hint.query/hint.offered events. Stores that
// batch (postgres) take one round trip; the rest fall back to per-event
// appends. Any failure is logged and swallowed: losing telemetry must never
// turn a answered hints call into a 500.
func (s *Server) recordHintTelemetry(r *http.Request, events []observation.Event) {
	if len(events) == 0 {
		return
	}
	if batcher, ok := s.store.(interface {
		AppendObservationBatch(context.Context, []observation.Event) error
	}); ok {
		if err := batcher.AppendObservationBatch(r.Context(), events); err != nil {
			s.log.Warn("record hint telemetry", "error", err, "events", len(events))
		}
		return
	}
	for _, event := range events {
		if err := appendObservationNow(r, s.store, s.now, event); err != nil {
			s.log.Warn("record hint telemetry", "error", err, "event_type", event.Type)
		}
	}
}

func appendObservationNow(r *http.Request, store observation.Store, now func() time.Time, event observation.Event) error {
	event.ReceivedAt = now().UTC()
	if err := event.Validate(); err != nil {
		return err
	}
	_, err := store.AppendObservation(r.Context(), event)
	return err
}

func decodeJSON(r *http.Request, target any) error {
	return decodeJSONLimit(r, target, 1<<20)
}

// decodeJSONLimit is decodeJSON with an explicit body cap. Large-payload
// endpoints (embedding batches) use a bigger one: the default 1 MiB cuts a
// realistic vector batch mid-value and json answers "unexpected EOF".
func decodeJSONLimit(r *http.Request, target any, limit int64) error {
	decoder := json.NewDecoder(io.LimitReader(r.Body, limit))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// commaList splits a comma-separated query parameter into trimmed non-empty
// values, capped at max values (abuse guard: the allow-list lands in an SQL
// ANY() array, so its size must stay bounded).
func commaList(value string, max int) []string {
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	if len(parts) > max {
		parts = parts[:max]
	}
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return strings.Join([]string{h[0:8], h[8:12], h[12:16], h[16:20], h[20:32]}, "-")
}
