package observation

import (
	"strings"
	"testing"
	"time"
)

// The 2026-12-01 omni incident: one knowledge.relation_dismissed to a
// never-proposed id bricked the whole projection — the knowledge listing
// answered 500 and, through the per-turn hints call, every chat turn hung on
// a projection that could never complete. Lenient mode is the full-history
// contract: poisoned events are skipped and reported, healthy items still
// project. Strict mode keeps failing loudly (the operator action validators
// rely on it), and the project-boundary invariant stays hard in both.

func TestProjectKnowledgeLenientSkipsRelationToUnknownTarget(t *testing.T) {
	base := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	events := []Event{
		proposalEvent("e1", "ext/origin", "the SynapsePlugin migration record", base, nil),
		{
			Schema: Schema, EventID: "e2", OccurredAt: base.Add(time.Minute),
			Source:  Source{ID: "kernel", Integration: "temporality-agent-kernel"},
			Context: Context{Project: "repo-a", Run: "run-1", Actor: Actor{ID: "judge", Type: "agent"}},
			Type:    "knowledge.relation_dismissed",
			Data: map[string]any{
				"knowledge_id": "ext/origin", "target_id": "ext/never-proposed",
				"relation": "contradicts", "method": "judge",
			},
		},
	}
	var warnings []string
	items, err := ProjectKnowledgeLenient(events, func(msg string) { warnings = append(warnings, msg) })
	if err != nil {
		t.Fatalf("lenient projection must survive a relation to an unknown target: %v", err)
	}
	if len(items) != 1 || items[0].ID != "ext/origin" {
		t.Fatalf("healthy item lost: %v", items)
	}
	if len(items[0].DismissedRelations) != 0 {
		t.Fatalf("the unresolvable relation must not land on the item: %v", items[0].DismissedRelations)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "unknown target") {
		t.Fatalf("skip must be reported, got: %v", warnings)
	}
	// Strict mode keeps rejecting the same stream.
	if _, err := ProjectKnowledge(events); err == nil || !strings.Contains(err.Error(), "unknown target") {
		t.Fatalf("strict mode must still reject a relation to an unknown target, got: %v", err)
	}
}

func TestProjectKnowledgeLenientSkipsLinkToUnknownTarget(t *testing.T) {
	base := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	events := []Event{
		proposalEvent("e1", "auto/a", "first fact", base, nil),
		{
			Schema: Schema, EventID: "e2", OccurredAt: base.Add(time.Minute),
			Source:  Source{ID: "kernel", Integration: "temporality-agent-kernel"},
			Context: Context{Project: "repo-a", Run: "run-1", Actor: Actor{ID: "agent", Type: "agent"}},
			Type:    "knowledge.linked",
			Data:    map[string]any{"knowledge_id": "auto/a", "target_id": "auto/ghost", "relation": "related_to"},
		},
	}
	items, err := ProjectKnowledgeLenient(events, func(string) {})
	if err != nil {
		t.Fatalf("lenient projection must survive a link to an unknown target: %v", err)
	}
	if len(items) != 1 || len(items[0].Relationships) != 0 {
		t.Fatalf("the unresolvable link must not land on the item: %+v", items)
	}
}

func TestProjectKnowledgeLenientKeepsFirstConflictingReProposal(t *testing.T) {
	base := time.Date(2026, 9, 24, 10, 0, 0, 0, time.UTC)
	events := []Event{
		proposalEvent("e1", "auto/abc", "Verification command `go test ./...` exited 0", base, nil),
		proposalEvent("e2", "auto/abc", "Build command `go build ./...` exited 0", base.Add(time.Minute), nil),
	}
	var warnings []string
	items, err := ProjectKnowledgeLenient(events, func(msg string) { warnings = append(warnings, msg) })
	if err != nil {
		t.Fatalf("lenient projection must survive a conflicting re-proposal: %v", err)
	}
	if len(items) != 1 || items[0].Proposition != "Verification command `go test ./...` exited 0" {
		t.Fatalf("first proposition must win: %+v", items)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "keeping the first") {
		t.Fatalf("the conflict must be reported, got: %v", warnings)
	}
}

func TestProjectKnowledgeLenientDropsOrphanedReferences(t *testing.T) {
	base := time.Date(2026, 10, 6, 10, 0, 0, 0, time.UTC)
	events := []Event{
		{
			Schema: Schema, EventID: "e1", OccurredAt: base.Add(time.Minute),
			Source:  Source{ID: "journal", Integration: "temporality"},
			Context: Context{Project: "repo-a", Actor: Actor{ID: "operator", Type: "human"}},
			Type:    "knowledge.promoted",
			Data:    map[string]any{"knowledge_id": "auto/orphan", "scope_kind": "organization"},
		},
		{
			Schema: Schema, EventID: "e2", OccurredAt: base.Add(2 * time.Minute),
			Source:  Source{ID: "kernel", Integration: "temporality-agent-kernel"},
			Context: Context{Project: "repo-a", Run: "run-1", Actor: Actor{ID: "agent", Type: "agent"}},
			Type:    "hint.offered",
			Data:    map[string]any{"hint_id": "h1", "knowledge_id": "auto/orphan"},
		},
	}
	var warnings []string
	items, err := ProjectKnowledgeLenient(events, func(msg string) { warnings = append(warnings, msg) })
	if err != nil {
		t.Fatalf("lenient projection must survive orphaned references: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("no item can project from orphaned references, got: %+v", items)
	}
	if len(warnings) == 0 || !strings.Contains(warnings[0], "never-proposed") {
		t.Fatalf("the drop must be reported, got: %v", warnings)
	}
}

func TestProjectKnowledgeLenientSkipsInvalidTransition(t *testing.T) {
	base := time.Date(2026, 10, 6, 10, 0, 0, 0, time.UTC)
	events := []Event{
		proposalEvent("e1", "auto/a", "the fact", base, nil),
		{
			Schema: Schema, EventID: "e2", OccurredAt: base.Add(time.Minute),
			Source:  Source{ID: "kernel", Integration: "temporality-agent-kernel"},
			Context: Context{Project: "repo-a", Run: "run-1", Actor: Actor{ID: "agent", Type: "agent"}},
			Type:    "knowledge.superseded",
			Data:    map[string]any{"knowledge_id": "auto/a", "replacement_id": "auto/b"},
		},
		// A terminal state cannot be revived: the late confirm is skipped
		// instead of failing the whole projection.
		{
			Schema: Schema, EventID: "e3", OccurredAt: base.Add(2 * time.Minute),
			Source:  Source{ID: "kernel", Integration: "temporality-agent-kernel"},
			Context: Context{Project: "repo-a", Run: "run-2", Actor: Actor{ID: "agent", Type: "agent"}},
			Type:    "knowledge.confirmed",
			Data:    map[string]any{"knowledge_id": "auto/a"},
		},
	}
	items, err := ProjectKnowledgeLenient(events, func(string) {})
	if err != nil {
		t.Fatalf("lenient projection must survive an invalid transition: %v", err)
	}
	if len(items) != 1 || items[0].State != "superseded" {
		t.Fatalf("terminal state must survive a skipped revival: %+v", items)
	}
}

func TestProjectKnowledgeLenientStillRejectsBoundaryCrossing(t *testing.T) {
	base := time.Date(2026, 10, 6, 10, 0, 0, 0, time.UTC)
	events := []Event{
		proposalEvent("e1", "auto/a", "the fact", base, nil),
		{
			Schema: Schema, EventID: "e2", OccurredAt: base.Add(time.Minute),
			Source:  Source{ID: "kernel", Integration: "temporality-agent-kernel"},
			Context: Context{Project: "repo-b", Run: "run-2", Actor: Actor{ID: "agent", Type: "agent"}},
			Type:    "knowledge.confirmed",
			Data:    map[string]any{"knowledge_id": "auto/a"},
		},
	}
	if _, err := ProjectKnowledgeLenient(events, func(string) {}); err == nil || !strings.Contains(err.Error(), "crosses project boundary") {
		t.Fatalf("lenient mode must keep the boundary invariant hard, got: %v", err)
	}
}
