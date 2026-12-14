package observation

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

type KnowledgeTransition struct {
	EventID  string     `json:"event_id"`
	SourceID string     `json:"source_id"`
	Type     string     `json:"type"`
	State    string     `json:"state"`
	Rule     string     `json:"rule,omitempty"`
	At       time.Time  `json:"at"`
	Actor    Actor      `json:"actor,omitempty"`
	Evidence []Evidence `json:"evidence,omitempty"`
	Reason   string     `json:"reason,omitempty"`
}

type Knowledge struct {
	ID          string `json:"id"`
	Proposition string `json:"proposition"`
	// Kind distinguishes model-authored claims from kernel heuristic
	// observations ("claim" vs "observation"). Events recorded before kinds
	// existed project as claims, which is the original authorship model.
	Kind     string   `json:"kind,omitempty"`
	Topics   []string `json:"topics,omitempty"`
	Entities []string `json:"entities,omitempty"`
	State    string   `json:"state"`
	Project  string   `json:"project,omitempty"`
	// ScopeKind/ScopeID carry the effective visibility of the item
	// (docs/knowledge-evolution.md §5). Empty ScopeKind means "project", the
	// default birth scope; org_unit and organization are widened only through
	// explicit knowledge.promoted events (or by being proposed that way).
	ScopeKind string `json:"scope_kind,omitempty"`
	ScopeID   string `json:"scope_id,omitempty"`
	// PromotedBy/PromotedAt record the latest scope widening provenance.
	PromotedBy      Actor               `json:"promoted_by,omitempty"`
	PromotedAt      *time.Time          `json:"promoted_at,omitempty"`
	CreatedAt       time.Time           `json:"created_at"`
	UpdatedAt       time.Time           `json:"updated_at"`
	CreatedBy       Actor               `json:"created_by,omitempty"`
	ReuseCount      int                 `json:"reuse_count"`
	HintOffers      int                 `json:"hint_offers"`
	HintUses        int                 `json:"hint_uses"`
	HintIgnores     int                 `json:"hint_ignores"`
	HelpfulOutcomes int                 `json:"helpful_outcomes"`
	HarmfulOutcomes int                 `json:"harmful_outcomes"`
	Relationships   []KnowledgeRelation `json:"relationships,omitempty"`
	// RelationDismissed holds negative curator reviews: candidate pairs a
	// human or the judge rejected must stop being suggested. Not an edge —
	// the absence of one.
	DismissedRelations []KnowledgeRelation   `json:"dismissed_relations,omitempty"`
	AtRisk             bool                  `json:"at_risk,omitempty"`
	RiskSources        []string              `json:"risk_sources,omitempty"`
	LastUsedAt         *time.Time            `json:"last_used_at,omitempty"`
	Replacement        string                `json:"replacement_id,omitempty"`
	Evidence           []Evidence            `json:"evidence,omitempty"`
	History            []KnowledgeTransition `json:"history"`
}

type KnowledgeRelation struct {
	Type     string `json:"type"`
	TargetID string `json:"target_id"`
	EventID  string `json:"event_id"`
}

func ProjectKnowledge(events []Event) ([]Knowledge, error) {
	return projectKnowledge(events, nil, false)
}

// ProjectKnowledgeLenient projects the same stream but, instead of failing,
// skips poisoned events — a relation to a knowledge that was never proposed,
// an orphaned lifecycle reference, a conflicting re-proposal, an invalid
// transition — reporting each skip through observe (nil discards). The
// full-history paths (listing, hints, diff, chain) must survive one bad event
// in months of history: the 2026-12-01 omni incident had a single
// relation_dismissed to a never-proposed id bricking the whole projection —
// the 500 on the knowledge listing and, through the hints call, every chat
// turn. Hard invariants stay hard in both modes: a project-boundary crossing
// still fails. The operator action validators (invalidate, challenge, promote)
// deliberately keep the strict variant: their event window is short, and a
// manual action on a visibly corrupted stream deserves the loud 422.
func ProjectKnowledgeLenient(events []Event, observe func(msg string)) ([]Knowledge, error) {
	return projectKnowledge(events, observe, true)
}

func projectKnowledge(events []Event, observe func(msg string), lenient bool) ([]Knowledge, error) {
	note := func(format string, args ...any) {
		if observe != nil {
			observe(fmt.Sprintf(format, args...))
		}
	}
	byID := make(map[string]*Knowledge)
	hintKnowledge := make(map[string]string)
	// The journal emits promotions, manual invalidations, and hint telemetry
	// on its own clock while proposals come from kernels: skew between the two
	// (or a backdated proposal) can sort a journal event before the proposal
	// it targets in a merged stream. Any event referencing a not-yet-proposed
	// knowledge defers until the proposal lands, replaying in stream order.
	// Strict mode (ProjectKnowledge) still fails at the end if it never does;
	// lenient mode drops the leftovers with a note.
	pending := make(map[string][]Event)
	applyPromoted := func(item *Knowledge, event Event) {
		// Scope widening is not a lifecycle state change: it re-targets
		// visibility while leaving the state machine untouched, so it is
		// handled before the transition guards (like knowledge.linked).
		item.ScopeKind = knowledgeScopeKind(event.Data)
		item.ScopeID = knowledgeScopeID(event.Data)
		item.PromotedBy = event.Context.Actor
		promotedAt := event.OccurredAt
		item.PromotedAt = &promotedAt
		item.UpdatedAt = event.OccurredAt
		item.Evidence = appendUniqueEvidence(item.Evidence, event.Evidence...)
		appendKnowledgeTransition(item, event)
	}
	for _, event := range events {
		if event.Type == "hint.offered" {
			hintID := stringValue(event.Data, "hint_id")
			knowledgeID := stringValue(event.Data, "knowledge_id")
			if hintID != "" && knowledgeID != "" {
				hintKnowledge[hintID] = knowledgeID
			}
		}
	}
	// applyHint delegates to the shared ApplyHintCounters: the journal's
	// incremental overlay (observation/httpapi knowledge cache) folds the same
	// events outside a replay, so the counter logic must live in one place.
	applyHint := func(item *Knowledge, event Event) {
		ApplyHintCounters(item, event)
	}
	// applyTransition applies a non-proposal knowledge.* event to an existing
	// item. Deferred events already sorted before the proposal in stream
	// order, so the creation-order guard does not apply to them.
	applyTransition := func(item *Knowledge, event Event, deferred bool) error {
		switch event.Type {
		case "hint.offered", "hint.used", "hint.ignored", "hint.outcome":
			applyHint(item, event)
			return nil
		}
		if event.Type == "knowledge.promoted" {
			applyPromoted(item, event)
			return nil
		}
		if event.Type == "knowledge.linked" || event.Type == "knowledge.relation_confirmed" {
			targetID := stringValue(event.Data, "target_id")
			target := byID[targetID]
			if target == nil {
				if lenient {
					note("%s event %s skipped: unknown target %q", event.Type, event.EventID, targetID)
					return nil
				}
				return fmt.Errorf("%s event %s refers to unknown target %q", event.Type, event.EventID, targetID)
			}
			if target.Project != "" && item.Project != "" && target.Project != item.Project {
				return fmt.Errorf("knowledge relation %q crosses project boundary", event.EventID)
			}
			relation := KnowledgeRelation{Type: stringValue(event.Data, "relation"), TargetID: targetID, EventID: event.EventID}
			item.Relationships = appendUniqueRelation(item.Relationships, relation)
			item.UpdatedAt = event.OccurredAt
			appendKnowledgeTransition(item, event)
			return nil
		}
		if event.Type == "knowledge.relation_dismissed" {
			// The negative review lives on both endpoints so a candidate pair is
			// suppressed whichever side an expand/compare starts from.
			targetID := stringValue(event.Data, "target_id")
			if byID[targetID] == nil {
				if lenient {
					note("knowledge.relation_dismissed event %s skipped: unknown target %q", event.EventID, targetID)
					return nil
				}
				return fmt.Errorf("knowledge.relation_dismissed event %s refers to unknown target %q", event.EventID, targetID)
			}
			relation := KnowledgeRelation{Type: stringValue(event.Data, "relation"), TargetID: targetID, EventID: event.EventID}
			item.DismissedRelations = appendUniqueRelation(item.DismissedRelations, relation)
			if other := byID[targetID]; other != nil {
				other.DismissedRelations = appendUniqueRelation(other.DismissedRelations, KnowledgeRelation{Type: relation.Type, TargetID: item.ID, EventID: event.EventID})
			}
			item.UpdatedAt = event.OccurredAt
			return nil
		}
		if event.Context.Project != "" && item.Project != "" && event.Context.Project != item.Project && item.ScopeKind != "org_unit" && item.ScopeKind != "organization" {
			// Knowledge may move between runs, but project boundaries are explicit.
			// Widened-scope knowledge is the deliberate exception: once promoted,
			// its lifecycle legitimately continues in other projects
			// (docs/knowledge-evolution.md §5).
			return fmt.Errorf("knowledge %q event crosses project boundary", item.ID)
		}
		if !deferred && event.OccurredAt.Before(item.CreatedAt) {
			if lenient {
				// A clock skew the deferral window did not cover: the transition
				// really happened, its timestamp is just wrong — apply it, say so.
				note("knowledge %q transition %s predates creation by %s; applying anyway",
					item.ID, event.Type, item.CreatedAt.Sub(event.OccurredAt).Round(time.Second))
			} else {
				return fmt.Errorf("knowledge %q transition precedes creation", item.ID)
			}
		}
		if event.Type != "knowledge.used" && !canTransitionKnowledge(item.State, event.Type) {
			if lenient {
				note("knowledge %q transition skipped: cannot transition from %s via %s", item.ID, item.State, event.Type)
				return nil
			}
			return fmt.Errorf("knowledge %q cannot transition from %s via %s", item.ID, item.State, event.Type)
		}
		item.UpdatedAt = event.OccurredAt
		switch event.Type {
		case "knowledge.used":
			item.ReuseCount++
			usedAt := event.OccurredAt
			item.LastUsedAt = &usedAt
		case "knowledge.confirmed":
			item.State = "confirmed"
			// A re-derivation under a newer extractor may be the first event
			// carrying topics/entities; merge them so pre-v4 nodes gradually
			// gain areas instead of staying invisible on the explorer map.
			item.Topics = appendUniqueStrings(item.Topics, stringList(event.Data["topics"]))
			item.Entities = appendUniqueStrings(item.Entities, stringList(event.Data["entities"]))
		case "knowledge.challenged":
			item.State = "challenged"
		case "knowledge.corrected":
			item.State = "corrected"
			item.Replacement = stringValue(event.Data, "replacement_id")
		case "knowledge.invalidated":
			item.State = "invalidated"
		case "knowledge.disproved":
			item.State = "invalidated"
		case "knowledge.superseded":
			item.State = "superseded"
			item.Replacement = stringValue(event.Data, "replacement_id")
		default:
			if lenient {
				note("unsupported knowledge lifecycle event %q skipped", event.Type)
				return nil
			}
			return fmt.Errorf("unsupported knowledge lifecycle event %q", event.Type)
		}
		item.Evidence = appendUniqueEvidence(item.Evidence, event.Evidence...)
		appendKnowledgeTransition(item, event)
		return nil
	}
	for _, event := range events {
		if event.Type == "hint.offered" {
			id := stringValue(event.Data, "knowledge_id")
			item := byID[id]
			if item == nil {
				pending[id] = append(pending[id], event)
				continue
			}
			applyHint(item, event)
			continue
		}
		if event.Type == "hint.used" || event.Type == "hint.ignored" || event.Type == "hint.outcome" {
			hintID := stringValue(event.Data, "hint_id")
			id := stringValue(event.Data, "knowledge_id")
			if id == "" {
				id = hintKnowledge[hintID]
			}
			item := byID[id]
			if item == nil {
				pending[id] = append(pending[id], event)
				continue
			}
			applyHint(item, event)
			continue
		}
		if len(event.Type) < len("knowledge.") || event.Type[:len("knowledge.")] != "knowledge." {
			continue
		}
		// Extraction markers are run observability (§24 of the extraction
		// design): they carry no knowledge_id and are not lifecycle transitions.
		if strings.HasPrefix(event.Type, "knowledge.extraction.") {
			continue
		}
		id := stringValue(event.Data, "knowledge_id")
		if id == "" {
			if lenient {
				note("event %s skipped: no knowledge_id", event.EventID)
				continue
			}
			return nil, fmt.Errorf("event %s has no knowledge_id", event.EventID)
		}
		item := byID[id]
		if event.Type == "knowledge.proposed" {
			proposition := stringValue(event.Data, "proposition")
			if item != nil {
				if item.Proposition != proposition {
					if lenient {
						// First wins: a re-proposal with a different text reuses a
						// live id (producer bug), rewriting mid-stream would make
						// the projection order-dependent.
						note("knowledge %q re-proposed with a different proposition; keeping the first", id)
						continue
					}
					return nil, fmt.Errorf("knowledge %q was proposed twice with different propositions", id)
				}
				// An identical re-proposal is idempotent: concurrent producers may
				// race past their lookups, and re-observing the same fact must
				// strengthen the existing node, not duplicate it.
				item.UpdatedAt = event.OccurredAt
				item.Evidence = appendUniqueEvidence(item.Evidence, event.Evidence...)
				appendKnowledgeTransition(item, event)
				continue
			}
			if proposition == "" {
				if lenient {
					note("knowledge %q proposal skipped: empty proposition (%d deferred events dropped)", id, len(pending[id]))
					delete(pending, id)
					continue
				}
				return nil, fmt.Errorf("knowledge %q has an empty proposition", id)
			}
			item = &Knowledge{ID: id, Proposition: proposition, Kind: knowledgeKind(event.Data), Topics: stringList(event.Data["topics"]), Entities: stringList(event.Data["entities"]), State: "proposed", Project: event.Context.Project, ScopeKind: knowledgeScopeKind(event.Data), ScopeID: knowledgeScopeID(event.Data), CreatedAt: event.OccurredAt, UpdatedAt: event.OccurredAt, CreatedBy: event.Context.Actor, Evidence: append([]Evidence(nil), event.Evidence...)}
			byID[id] = item
			appendKnowledgeTransition(item, event)
			// Journal-emitted events that sorted before this proposal now replay
			// in stream order on the freshly created item.
			for _, deferred := range pending[id] {
				if err := applyTransition(item, deferred, true); err != nil {
					return nil, err
				}
			}
			delete(pending, id)
			continue
		}
		if item == nil {
			pending[id] = append(pending[id], event)
			continue
		}
		if err := applyTransition(item, event, false); err != nil {
			return nil, err
		}
	}
	if len(pending) > 0 {
		unknown := make([]string, 0, len(pending))
		for id := range pending {
			unknown = append(unknown, id)
		}
		sort.Strings(unknown)
		if lenient {
			note("events referencing never-proposed knowledge dropped: %v", unknown)
			// The healthy items still project; the unresolved references die here
			// instead of taking the whole corpus down.
		} else {
			return nil, fmt.Errorf("knowledge events refer to unknown knowledge %v", unknown)
		}
	}
	result := make([]Knowledge, 0, len(byID))
	for _, item := range byID {
		result = append(result, *item)
	}
	markAtRisk(result)
	SortKnowledge(result)
	return result, nil
}

// ApplyHintCounters applies one hint telemetry event (hint.offered / hint.used
// / hint.ignored / hint.outcome) to a projected item: the counters, the
// listing's updated_at key (which is also the listing order key) and the
// history entry. Shared by the full replay (projectKnowledge) and the
// journal's incremental overlay (observation/httpapi knowledge cache), so the
// two read paths cannot drift.
func ApplyHintCounters(item *Knowledge, event Event) {
	item.UpdatedAt = event.OccurredAt
	switch event.Type {
	case "hint.offered":
		item.HintOffers++
	case "hint.used":
		item.HintUses++
		item.ReuseCount++
		usedAt := event.OccurredAt
		item.LastUsedAt = &usedAt
	case "hint.ignored":
		item.HintIgnores++
	case "hint.outcome":
		switch stringValue(event.Data, "outcome") {
		case "helpful":
			item.HelpfulOutcomes++
			if item.State == "proposed" {
				// A run judged this hint helpful in practice — the strongest
				// confirmation short of a re-derivation.
				item.State = "confirmed"
			}
		case "harmful":
			item.HarmfulOutcomes++
			switch {
			case item.HarmfulOutcomes >= 3 && item.HelpfulOutcomes == 0:
				// Three independent refutations and zero support: the run
				// feedback loop kills the item. Re-proposing the fact later
				// creates a fresh node — no tombstones (docs/knowledge-
				// evolution.md).
				item.State = "invalidated"
			case item.HarmfulOutcomes >= 2 && item.State != "invalidated" && item.State != "superseded" && item.State != "corrected":
				// Two independent refutations: under review — the hint block
				// keeps offering it with the recorded reason as caution until a
				// later verdict or a human settles it.
				item.State = "challenged"
			}
			// A single harmful verdict changes nothing: one LLM judgment over
			// one run's 2 KB window is not a verdict, and the B4 ranking
			// (usefulTier) already demotes harmful-dominant items. The old
			// one-verdict challenge was the second-largest source of false
			// «оспорено» on a live installation.
		}
	}
	appendKnowledgeTransition(item, event)
}

// SortKnowledge orders items in the deterministic listing order: updated_at
// DESC, id ASC. The full replay and the incremental overlay share it, so a
// folded cache entry is indistinguishable from a recomputed one.
func SortKnowledge(items []Knowledge) {
	sort.Slice(items, func(i, j int) bool {
		if !items[i].UpdatedAt.Equal(items[j].UpdatedAt) {
			return items[i].UpdatedAt.After(items[j].UpdatedAt)
		}
		return items[i].ID < items[j].ID
	})
}

// StringValue reads a trimmed string field off an event's data map — the
// exported form of the projection's field reader, so the journal's incremental
// overlay resolves ids with exactly the semantics of the full replay.
func StringValue(data map[string]any, key string) string {
	return stringValue(data, key)
}

func appendUniqueRelation(existing []KnowledgeRelation, relation KnowledgeRelation) []KnowledgeRelation {
	for _, item := range existing {
		if item.Type == relation.Type && item.TargetID == relation.TargetID {
			return existing
		}
	}
	return append(existing, relation)
}

// pairHasRelation reports an explicit edge in either direction — a candidate
// suggestion would duplicate a recorded fact.
func pairHasRelation(item Knowledge, otherID string) bool {
	for _, relation := range item.Relationships {
		if relation.TargetID == otherID {
			return true
		}
	}
	return false
}

// pairDismissed reports a curator/„human verdict that the pair is unrelated —
// dismissed pairs never return to the candidate pool.
func pairDismissed(item Knowledge, otherID string) bool {
	for _, relation := range item.DismissedRelations {
		if relation.TargetID == otherID {
			return true
		}
	}
	return false
}

func markAtRisk(knowledge []Knowledge) {
	byID := make(map[string]*Knowledge, len(knowledge))
	dependents := make(map[string][]string)
	for i := range knowledge {
		byID[knowledge[i].ID] = &knowledge[i]
		for _, relation := range knowledge[i].Relationships {
			if relation.Type == "depends_on" || relation.Type == "derived_from" {
				dependents[relation.TargetID] = append(dependents[relation.TargetID], knowledge[i].ID)
			}
		}
	}
	type riskPath struct{ id, root string }
	queue := make([]riskPath, 0)
	for _, item := range knowledge {
		if item.State == "invalidated" || item.State == "superseded" || item.State == "corrected" {
			queue = append(queue, riskPath{id: item.ID, root: item.ID})
		}
	}
	seen := make(map[string]bool)
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		key := path.id + "\x00" + path.root
		if seen[key] {
			continue
		}
		seen[key] = true
		for _, dependentID := range dependents[path.id] {
			dependent := byID[dependentID]
			if dependent == nil || dependent.State == "invalidated" || dependent.State == "superseded" || dependent.State == "corrected" {
				continue
			}
			dependent.AtRisk = true
			if !containsString(dependent.RiskSources, path.root) {
				dependent.RiskSources = append(dependent.RiskSources, path.root)
			}
			queue = append(queue, riskPath{id: dependentID, root: path.root})
		}
	}
	for i := range knowledge {
		sort.Strings(knowledge[i].RiskSources)
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func knowledgeKind(data map[string]any) string {
	if kind := stringValue(data, "kind"); kind != "" {
		return kind
	}
	return "claim"
}

// knowledgeScopeKind normalizes the effective scope of a knowledge item:
// absent scope on proposed events means the default "project" birth scope.
func knowledgeScopeKind(data map[string]any) string {
	if kind := stringValue(data, "scope_kind"); kind != "" {
		return kind
	}
	return "project"
}

func knowledgeScopeID(data map[string]any) string {
	return stringValue(data, "scope_id")
}

func stringList(value any) []string {
	switch values := value.(type) {
	case []string:
		return append([]string(nil), values...)
	case []any:
		result := make([]string, 0, len(values))
		for _, value := range values {
			if item, ok := value.(string); ok && item != "" {
				result = append(result, item)
			}
		}
		return result
	default:
		return nil
	}
}

func canTransitionKnowledge(state, eventType string) bool {
	switch state {
	case "proposed":
		return eventType == "knowledge.confirmed" || eventType == "knowledge.challenged" || eventType == "knowledge.corrected" || eventType == "knowledge.invalidated" || eventType == "knowledge.superseded" || eventType == "knowledge.disproved"
	case "confirmed":
		return eventType == "knowledge.confirmed" || eventType == "knowledge.challenged" || eventType == "knowledge.corrected" || eventType == "knowledge.invalidated" || eventType == "knowledge.superseded" || eventType == "knowledge.disproved"
	case "challenged":
		return eventType == "knowledge.confirmed" || eventType == "knowledge.challenged" || eventType == "knowledge.corrected" || eventType == "knowledge.invalidated" || eventType == "knowledge.superseded" || eventType == "knowledge.disproved"
	default:
		// corrected, superseded, and invalidated are terminal. Usage events
		// remain recordable so the system can reveal stale-knowledge leakage.
		return false
	}
}

func appendKnowledgeTransition(item *Knowledge, event Event) {
	// Prefer the rule the emitter recorded in the event data (extraction,
	// aging, contradiction…); fall back to deriving it from the event shape
	// for emitters that predate explicit rules.
	rule := stringValue(event.Data, "rule")
	if rule == "" && event.Type == "knowledge.disproved" {
		rule = "explicit-evidence-disproof.v1"
	} else if rule == "" && event.Type == "knowledge.invalidated" && stringValue(event.Data, "method") == "manual" {
		rule = "manual.v1"
	} else if rule == "" && event.Type == "knowledge.promoted" {
		rule = "scope-promotion.v1"
	}
	item.History = append(item.History, KnowledgeTransition{EventID: event.EventID, SourceID: event.Source.ID, Type: event.Type, State: item.State, Rule: rule, At: event.OccurredAt, Actor: event.Context.Actor, Evidence: append([]Evidence(nil), event.Evidence...), Reason: stringValue(event.Data, "reason")})
}

// LastEvidenceAt returns the timestamp of the newest confirming evidence for
// an item: creation, use, or a judged event (re-derivation, use, a hint
// outcome). Hint OFFERS are deliberately not evidence — an item that keeps
// being offered but never exercised keeps aging (aging.v1, docs/knowledge-
// evolution.md §re-verification). The aging sweep and the hint staleness
// clock both anchor on it.
func LastEvidenceAt(item Knowledge) time.Time {
	anchor := item.CreatedAt
	if item.LastUsedAt != nil && item.LastUsedAt.After(anchor) {
		anchor = *item.LastUsedAt
	}
	for _, transition := range item.History {
		switch transition.Type {
		case "knowledge.confirmed", "knowledge.used", "hint.used", "hint.outcome":
			if transition.At.After(anchor) {
				anchor = transition.At
			}
		}
	}
	return anchor
}

func appendUniqueEvidence(existing []Evidence, additions ...Evidence) []Evidence {
	seen := make(map[string]bool, len(existing)+len(additions))
	for _, item := range existing {
		seen[item.Ref] = true
	}
	for _, item := range additions {
		if item.Ref == "" || seen[item.Ref] {
			continue
		}
		existing = append(existing, item)
		seen[item.Ref] = true
	}
	return existing
}

// appendUniqueStrings merges label lists (topics, entities) case-sensitively:
// extraction normalizes spelling, so an exact match means a repeat.
func appendUniqueStrings(existing, additions []string) []string {
	if len(additions) == 0 {
		return existing
	}
	seen := make(map[string]bool, len(existing)+len(additions))
	for _, item := range existing {
		seen[item] = true
	}
	for _, item := range additions {
		if item == "" || seen[item] {
			continue
		}
		existing = append(existing, item)
		seen[item] = true
	}
	return existing
}

var ErrKnowledgeNotFound = errors.New("knowledge not found")
