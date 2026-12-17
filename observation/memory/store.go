// Package memory provides an in-memory observation.Store for tests and
// single-binary deployments that do not want a Postgres dependency.
package memory

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/observation"
)

type Store struct {
	mu                  sync.RWMutex
	observationEvents map[string]observation.Event
	// payloadBlobs — content-addressed тела крупных payload (§8.1/§8.3):
	// большие stdout/stderr/diff не лежат в записи события, только ссылка.
	payloadBlobs map[string]*memoryPayloadBlob
	// payloadRefs: ref → множество событий, ссылающихся на тело (точный
	// orphan-GC и purge без сканирования data).
	payloadRefs map[string]map[string]bool
	// runActors mirrors workspace_run's exec_context actor stamping for tests
	// and single-binary deployments: run id → initiating actor ids (actor +
	// authorized_by). The ActorScope filter joins against it exactly like the
	// Postgres store joins workspace_run.
	runActors map[string][]string
}

// memoryPayloadBlob — тело payload: content хранится в кодировке encoding
// (identity|gzip); evictedAt != nil — тело вытеснено, факт события цел.
type memoryPayloadBlob struct {
	content     []byte
	encoding    string
	category    string
	plainBytes  int64
	storedBytes int64
	createdAt   time.Time
	lastUsedAt  time.Time
	evictedAt   *time.Time
}

func New() *Store {
	return &Store{
		observationEvents: make(map[string]observation.Event),
		payloadBlobs:      make(map[string]*memoryPayloadBlob),
		payloadRefs:       make(map[string]map[string]bool),
		runActors:         make(map[string][]string),
	}
}

// SetRunActors records one run's initiating actors (the memory-store stand-in
// for workspace_run.exec_context).
func (s *Store) SetRunActors(runID string, actors []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runActors[runID] = actors
}

func observationKey(sourceID, eventID string) string { return sourceID + "\x00" + eventID }

func stringDataValue(data map[string]any, key string) string {
	value, _ := data[key].(string)
	return value
}

func containsStringValue(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func (s *Store) AppendObservation(_ context.Context, event observation.Event) (bool, error) {
	if err := event.Validate(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	split, blobs := observation.SplitPayloads(event)
	key := observationKey(event.Source.ID, event.EventID)
	if previous, exists := s.observationEvents[key]; exists {
		split.ReceivedAt = previous.ReceivedAt
		if observation.SameEventFacts(previous, split) {
			return false, nil
		}
		return false, observation.ErrConflict
	}
	s.persistPayloadBlobs(split, blobs)
	s.observationEvents[key] = split
	return true, nil
}

// persistPayloadBlobs сохраняет тела и ссылки события (вызывается под
// блокировкой). Тело с уже вытесненным ref воскрешает содержимое: новый
// event принёс те же байты — тело снова доступно (и его старым событиям).
func (s *Store) persistPayloadBlobs(event observation.Event, blobs []observation.Blob) {
	eventKey := observationKey(event.Source.ID, event.EventID)
	now := time.Now().UTC()
	for _, blob := range blobs {
		record, exists := s.payloadBlobs[blob.Ref]
		if !exists {
			record = &memoryPayloadBlob{createdAt: now, category: blob.Category}
			s.payloadBlobs[blob.Ref] = record
		}
		record.content = blob.Content
		record.encoding = payloadEncodingIdentity
		// Категория — «кто первый записал»: одно контент-адресное тело,
		// используемое разными ключами, живёт по одному retention-сроку.
		record.plainBytes = int64(len(blob.Content))
		record.storedBytes = int64(len(blob.Content))
		record.lastUsedAt = now
		record.evictedAt = nil
		refs := s.payloadRefs[blob.Ref]
		if refs == nil {
			refs = make(map[string]bool)
			s.payloadRefs[blob.Ref] = refs
		}
		refs[eventKey] = true
	}
}

// AppendObservationBatch appends a group of events in one call. The memory
// store has no round trips to save, but the journal API checks for the batch
// capability and the memory store backs it, so tests exercise the same
// batched telemetry framing production uses.
func (s *Store) AppendObservationBatch(ctx context.Context, events []observation.Event) error {
	for _, event := range events {
		if _, err := s.AppendObservation(ctx, event); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) GetObservation(_ context.Context, sourceID, eventID string) (observation.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	event, ok := s.observationEvents[observationKey(sourceID, eventID)]
	if !ok {
		return observation.Event{}, observation.ErrNotFound
	}
	return s.hydrateEventLocked(event), nil
}

func (s *Store) ListObservations(ctx context.Context, filter observation.Filter) ([]observation.Event, error) {
	page, err := s.ListObservationPage(ctx, filter, "")
	return page.Events, err
}

// ProjectionEvents is the single-pass listing for the knowledge projection
// (see observation.Store): the in-memory store has no paging cost, so it is
// the full filtered walk in cursor order, Order forced ascending.
func (s *Store) ProjectionEvents(_ context.Context, filter observation.Filter) ([]observation.Event, error) {
	filter.Order = ""
	return s.listObservationsAll(filter), nil
}

func (s *Store) listObservationsAll(filter observation.Filter) []observation.Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	desc := filter.Order == "desc"
	result := make([]observation.Event, 0)
	// The virtual State="running" filter mirrors the postgres predicate: a
	// run.started row survives only when no terminal event shares its run id.
	finished := map[string]bool{}
	if filter.State == "running" {
		for _, event := range s.observationEvents {
			if event.Context.Run != "" && observation.IsTerminalRunEvent(event.Type) {
				finished[event.Context.Run] = true
			}
		}
	}
	for _, event := range s.observationEvents {
		if filter.State == "running" && (event.Type != "run.started" || event.Context.Run == "" || finished[event.Context.Run]) {
			continue
		}
		if filter.Project != "" && event.Context.Project != filter.Project ||
			len(filter.Projects) > 0 && !containsStringValue(filter.Projects, event.Context.Project) ||
			filter.SourceID != "" && event.Source.ID != filter.SourceID ||
			filter.EventID != "" && event.EventID != filter.EventID ||
			filter.Run != "" && event.Context.Run != filter.Run ||
			filter.Task != "" && event.Context.Task != filter.Task ||
			filter.Actor != "" && event.Context.Actor.ID != filter.Actor ||
			filter.Type != "" && event.Type != filter.Type ||
			len(filter.Types) > 0 && !containsStringValue(filter.Types, event.Type) ||
			len(filter.Tasks) > 0 && !containsStringValue(filter.Tasks, event.Context.Task) ||
			filter.ScopeKind != "" && stringDataValue(event.Data, "scope_kind") != filter.ScopeKind ||
			len(filter.ScopeIDs) > 0 && !containsStringValue(filter.ScopeIDs, stringDataValue(event.Data, "scope_id")) ||
			len(filter.KnowledgeIDs) > 0 && !containsStringValue(filter.KnowledgeIDs, stringDataValue(event.Data, "knowledge_id")) ||
			filter.Since != nil && event.OccurredAt.Before(*filter.Since) ||
			filter.Until != nil && event.OccurredAt.After(*filter.Until) ||
			filter.KnownAt != nil && event.ReceivedAt.After(*filter.KnownAt) {
			continue
		}
		// Run visibility (docs/activity-scoping.md): a scoped principal sees
		// only run events whose initiator is allowed; run-less events pass.
		// Initiator resolution mirrors Postgres: the event's own actor (children
		// inherit the root initiator) or the workspace_run stand-in row.
		if filter.ActorScope != nil && event.Context.Run != "" {
			visible := containsStringValue(filter.ActorScope, event.Context.Actor.ID)
			if !visible {
				for _, actor := range s.runActors[event.Context.Run] {
					if containsStringValue(filter.ActorScope, actor) {
						visible = true
						break
					}
				}
			}
			if !visible {
				continue
			}
		}
		result = append(result, event)
	}
	less := func(i, j observation.Event) bool {
		if !i.OccurredAt.Equal(j.OccurredAt) {
			return i.OccurredAt.Before(j.OccurredAt)
		}
		if !i.ReceivedAt.Equal(j.ReceivedAt) {
			return i.ReceivedAt.Before(j.ReceivedAt)
		}
		if i.Source.ID != j.Source.ID {
			return i.Source.ID < j.Source.ID
		}
		return i.EventID < j.EventID
	}
	sort.Slice(result, func(i, j int) bool {
		if desc {
			return less(result[j], result[i])
		}
		return less(result[i], result[j])
	})
	return result
}

func (s *Store) ListObservationPage(ctx context.Context, filter observation.Filter, encodedCursor string) (observation.Page, error) {
	limit, err := observation.NormalizeLimit(filter.Limit)
	if err != nil {
		return observation.Page{}, err
	}
	cursor, err := observation.DecodeCursor(encodedCursor)
	if err != nil {
		return observation.Page{}, err
	}
	events := s.listObservationsAll(filter)
	// The walk skips every row at-or-before the cursor in the page's own order:
	// asc drops rows the cursor already passed (strictly-after keeps), desc
	// drops rows at-or-newer than it (strictly-before keeps) — the same mirror
	// the postgres store applies in SQL.
	desc := filter.Order == "desc"
	if cursor != nil {
		start := 0
		for start < len(events) {
			passed := observation.AfterCursor(events[start], *cursor)
			if desc {
				passed = observation.BeforeCursor(events[start], *cursor)
			}
			if passed {
				break
			}
			start++
		}
		events = events[start:]
	}
	page := observation.Page{Events: events}
	if len(events) > limit {
		page.Events = events[:limit]
		page.NextCursor = observation.EncodeCursor(page.Events[len(page.Events)-1])
	}
	// Страница гидратируется телами payload: живые ссылки снова становятся
	// строками (потребители не видят разницы с inline-хранилищем),
	// вытесненные — честным маркером payload_evicted. Проекции
	// (ProjectionEvents) гидратации не требуют и работают с фактами как есть.
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range page.Events {
		page.Events[i] = s.hydrateEventLocked(page.Events[i])
	}
	return page, nil
}

// ListKnowledgeProjects enumerates the projects that carry knowledge events
// (same contract as the postgres store): the global semantic map and the
// knowledge resolve walk exactly these projects, so a store that cannot
// answer says 501 at the handler instead of silently returning nothing.
func (s *Store) ListKnowledgeProjects(_ context.Context) ([]string, error) {
	seen := make(map[string]bool)
	projects := []string{}
	s.mu.RLock()
	for _, event := range s.observationEvents {
		if !strings.HasPrefix(event.Type, "knowledge.") || event.Context.Project == "" || seen[event.Context.Project] {
			continue
		}
		seen[event.Context.Project] = true
		projects = append(projects, event.Context.Project)
	}
	s.mu.RUnlock()
	sort.Strings(projects)
	return projects, nil
}

// HealthEvents feeds the dashboard aggregation (docs/system-dashboard.md §3.1):
// every health-relevant event of the window in one slice, ignoring the
// listing page limit — the aggregate must see the whole window, not a page.
func (s *Store) HealthEvents(_ context.Context, since time.Time, projects []string) ([]observation.Event, error) {
	healthTypes := make(map[string]bool, len(observation.HealthEventTypes))
	for _, eventType := range observation.HealthEventTypes {
		healthTypes[eventType] = true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]observation.Event, 0)
	for _, event := range s.observationEvents {
		if event.OccurredAt.Before(since) ||
			!healthTypes[event.Type] ||
			len(projects) > 0 && !containsStringValue(projects, event.Context.Project) {
			continue
		}
		result = append(result, event)
	}
	sort.Slice(result, func(i, j int) bool {
		if !result[i].OccurredAt.Equal(result[j].OccurredAt) {
			return result[i].OccurredAt.Before(result[j].OccurredAt)
		}
		if !result[i].ReceivedAt.Equal(result[j].ReceivedAt) {
			return result[i].ReceivedAt.Before(result[j].ReceivedAt)
		}
		if result[i].Source.ID != result[j].Source.ID {
			return result[i].Source.ID < result[j].Source.ID
		}
		return result[i].EventID < result[j].EventID
	})
	return result, nil
}
