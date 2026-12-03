package workspace

import (
	"strings"
	"testing"
	"time"
)

func TestNormalizeWorkVocabularies(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Ready", WorkStatusReady}, {" in_progress ", WorkStatusInProgress},
		{"bogus", WorkStatusInbox}, {"", WorkStatusInbox},
	}
	for _, c := range cases {
		if got := NormalizeWorkStatus(c.in); got != c.want {
			t.Fatalf("NormalizeWorkStatus(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := NormalizeWorkPriority("HIGH"); got != "high" {
		t.Fatalf("priority fold = %q", got)
	}
	if got := NormalizeWorkPriority("urgent"); got != "medium" {
		t.Fatalf("unknown priority must fold to medium, got %q", got)
	}
	// A suggested deadline is a first-class value; the empty string folds to
	// none and NEVER to hard (a recommendation is not an obligation).
	if got := NormalizeDeadlineType("Suggested"); got != "suggested" {
		t.Fatalf("deadline type fold = %q", got)
	}
	if got := NormalizeDeadlineType(""); got != "none" {
		t.Fatalf("empty deadline type must fold to none, got %q", got)
	}
	if got := NormalizeParticipantRole("Reviewer"); got != "reviewer" {
		t.Fatalf("role fold = %q", got)
	}
	// The legacy «owner» is the task field, not a participant role — the row
	// folds to contributor (§4.3, one responsible on the task row).
	if got := NormalizeParticipantRole("owner"); got != "contributor" {
		t.Fatalf("owner role fold = %q, want contributor", got)
	}
	if got := NormalizeDependencyKind("depends_on"); got != "depends_on" {
		t.Fatalf("kind fold = %q", got)
	}
	if got := NormalizeDependencyKind("blocks"); got != "blocks" {
		t.Fatalf("kind fold = %q", got)
	}
}

// The legacy GTD projection must round-trip the groups the old todo board
// speaks; someday survives in the group column and folds to ready.
func TestWorkGTDGroupRoundTrip(t *testing.T) {
	for _, status := range []string{
		WorkStatusInbox, WorkStatusProposed, WorkStatusReady, WorkStatusScheduled,
		WorkStatusInProgress, WorkStatusWaiting, WorkStatusBlocked, WorkStatusReview,
		WorkStatusDone, WorkStatusCancelled, WorkStatusArchived,
	} {
		group := WorkGTDGroup(status)
		if group != "inbox" && group != "next" && group != "waiting" && group != "done" {
			t.Fatalf("status %s projected to unknown group %q", status, group)
		}
	}
	if WorkGTDGroup(WorkStatusWaiting) != "waiting" || WorkGTDGroup(WorkStatusBlocked) != "waiting" {
		t.Fatal("waiting/blocked must project to the waiting group")
	}
	if WorkGTDGroup(WorkStatusDone) != "done" || WorkGTDGroup(WorkStatusArchived) != "done" {
		t.Fatal("done/cancelled/archived must project to the done group")
	}
	if WorkStatusFromGroup("someday") != WorkStatusReady {
		t.Fatal("someday folds to ready — the group column preserves it")
	}
	if WorkStatusFromGroup("inbox") != WorkStatusInbox {
		t.Fatal("inbox group maps to inbox status")
	}
}

func TestWorkTaskFilterWhere(t *testing.T) {
	f := WorkTaskFilter{
		UserID:    "u1",
		Statuses:  []string{"ready", "Bogus"},
		ProjectID: "p1",
		Tags:      []string{"х"},
		Query:     "отчёт",
		Due:       "overdue",
	}
	where, args := f.where()
	if len(args) != 6 {
		t.Fatalf("args = %d, want 6 (user, 2 statuses, project, tags, query)", len(args))
	}
	// statuses normalize: Bogus folds to inbox and must NOT be dropped.
	if !strings.HasPrefix(where, " WHERE ") {
		t.Fatalf("where = %q", where)
	}
	for _, frag := range []string{"owner_id = $1", "t.status IN", "t.project_id", "t.tags @>", "ILIKE", "deadline IS NOT NULL"} {
		if !strings.Contains(where, frag) {
			t.Fatalf("where %q misses %q", where, frag)
		}
	}
	if got := f.order(); !strings.Contains(got, "t.updated_at DESC") {
		t.Fatalf("default order = %q", got)
	}
	f.Sort = "deadline"
	if got := f.order(); !strings.Contains(got, "NULLS LAST") {
		t.Fatalf("deadline order must push undated last: %q", got)
	}
	f.Sort = "priority"
	if got := f.order(); !strings.Contains(got, "WHEN 'critical' THEN 0") {
		t.Fatalf("priority order = %q", got)
	}
}

func TestJSONBHelpers(t *testing.T) {
	if got := jsonbBytes([]string{}); string(got) != "[]" {
		t.Fatalf("empty slice must store an empty array (NOT NULL columns), got %s", got)
	}
	if jsonbBytes((*WorkExpectation)(nil)) != nil {
		t.Fatal("nil pointer must store NULL")
	}
	raw := jsonbBytes([]string{"a", "b"})
	if len(raw) == 0 {
		t.Fatal("non-empty slice must marshal")
	}
	if got := jsonbStrings(raw); len(got) != 2 || got[0] != "a" {
		t.Fatalf("jsonbStrings = %v", got)
	}
	if got := jsonbStrings(nil); got == nil || len(got) != 0 {
		t.Fatalf("NULL must degrade to an empty list, got %v", got)
	}
	if got := jsonbStrings([]byte("garbage")); len(got) != 0 {
		t.Fatalf("garbage must degrade to an empty list, got %v", got)
	}
	at := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	exp := &WorkExpectation{ExpectedResult: "отчёт", ExpectedAt: &at}
	rawExp := jsonbBytes(exp)
	got := &WorkExpectation{}
	jsonbStruct(rawExp, got)
	if got.ExpectedResult != "отчёт" || got.ExpectedAt == nil || !got.ExpectedAt.Equal(at) {
		t.Fatalf("expectation round-trip = %+v", got)
	}
	var nilExp *WorkExpectation
	jsonbStruct(nil, nilExp) // must not panic on NULL
}

// One tag vocabulary shared with the artifact catalog: lowercase, trimmed,
// deduped and sorted, so filters always match.
func TestNormalizeWorkTags(t *testing.T) {
	got := NormalizeWorkTags([]string{"  База ", "база", "API", "", "api", "Отчёт"})
	want := []string{"api", "база", "отчёт"}
	if len(got) != len(want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("tags = %v, want %v", got, want)
		}
	}
	if len(NormalizeWorkTags(nil)) != 0 {
		t.Fatal("nil tags must normalize to an empty list")
	}
}
