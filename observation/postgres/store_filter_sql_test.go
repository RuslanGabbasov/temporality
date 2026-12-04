package postgres

// observationFilterSQL numbers its placeholders BY HAND, and callers append
// their own arg after these 22 (ListObservationPage puts the page LIMIT at
// len(args)+1). One off-by-one renumbering sent the LIMIT parameter into the
// path filter's slot — every events listing died with «argument of LIMIT must
// be type bigint, not type text» (SQLSTATE 42804) and ProjectionEvents
// bound 21 args to a 22-parameter statement (2026-12-02). These tests pin the
// numbering contract so the drift cannot come back.

import (
	"fmt"
	"regexp"
	"strconv"
	"testing"

	"github.com/temporality-project/temporality/observation"
)

var placeholderRe = regexp.MustCompile(`\$(\d+)`)

func filterSQLRefs(t *testing.T, where string) map[int]bool {
	t.Helper()
	referenced := map[int]bool{}
	for _, match := range placeholderRe.FindAllStringSubmatch(where, -1) {
		n, err := strconv.Atoi(match[1])
		if err != nil {
			t.Fatalf("placeholder %q is not numeric", match[0])
		}
		referenced[n] = true
	}
	return referenced
}

func TestObservationFilterSQLPlaceholders(t *testing.T) {
	// Both builder variants: without a cursor (ProjectionEvents — the $11..$14
	// tuple compare is simply absent) and with one (ListObservationPage).
	for _, cursorCmp := range []string{"", ">"} {
		where, args := observationFilterSQL(observation.Filter{}, cursorCmp, nil, nil, nil, nil)
		referenced := filterSQLRefs(t, where)
		// The bind count Postgres derives is max($n) — it must equal the arg
		// list length exactly, or the query errors before it runs.
		max := 0
		for n := range referenced {
			if n > len(args) {
				t.Fatalf("cursorCmp=%q: SQL references $%d but only %d filter args exist — the caller's slot ($%d) is hijacked", cursorCmp, n, len(args), len(args)+1)
			}
			if n > max {
				max = n
			}
		}
		if max != len(args) {
			t.Fatalf("cursorCmp=%q: highest referenced placeholder is $%d, want $%d — bind count would not match the %d-arg list", cursorCmp, max, len(args), len(args))
		}
		for n := 1; n <= len(args); n++ {
			if referenced[n] {
				continue
			}
			// The only legal gap: the cursor tuple when the predicate is off.
			if cursorCmp == "" && n >= 11 && n <= 14 {
				continue
			}
			t.Fatalf("cursorCmp=%q: $%d is bound but never referenced — SQL numbering drifted from the %d-arg list", cursorCmp, n, len(args))
		}
	}
}

// Every filter field must land in its own arg slot: a shift silently re-binds
// filters (scope_kind read from the scope_ids arg and so on) even when the
// placeholder COUNT happens to line up.
func TestObservationFilterSQLBindsFiltersInOrder(t *testing.T) {
	filter := observation.Filter{
		Project: "p1", SourceID: "s1", EventID: "e1", Run: "r1", Task: "t1", Actor: "a1", Type: "y1",
		ScopeKind: "sk-1", Path: "path-1", Tasks: []string{"tk-1", "tk-2"},
	}
	_, args := observationFilterSQL(filter, "", nil, nil, nil, nil)
	checks := map[int]any{
		1: "p1", 2: "s1", 3: "e1", 4: "r1", 5: "t1", 6: "a1", 7: "y1",
		15: "sk-1", 21: "path-1", 22: []string{"tk-1", "tk-2"},
	}
	for slot, want := range checks {
		if got := args[slot-1]; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("arg $%d = %#v, want %#v", slot, got, want)
		}
	}
}
