package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeSyncStore records what the verdict→case sync did to the workspace.
type fakeSyncStore struct {
	watermark    time.Time
	watermarkErr error
	advanceErr   error
	upsertErrs   map[string]error

	upserted []string
	advance  []time.Time
	pruned   int
}

func (s *fakeSyncStore) SupervisorSyncWatermark(ctx context.Context) (time.Time, error) {
	return s.watermark, s.watermarkErr
}

func (s *fakeSyncStore) AdvanceSupervisorSync(ctx context.Context, at time.Time) error {
	if s.advanceErr != nil {
		return s.advanceErr
	}
	s.advance = append(s.advance, at)
	return nil
}

func (s *fakeSyncStore) PruneSupervisorCaseEvents(ctx context.Context, olderThan time.Time) (int64, error) {
	s.pruned++
	return 0, nil
}

func (s *fakeSyncStore) UpsertSupervisorCase(ctx context.Context, eventID string, family, cause, subject, project, summary, recommendation string, payload json.RawMessage, occurredAt time.Time) (bool, error) {
	s.upserted = append(s.upserted, eventID)
	if err, ok := s.upsertErrs[eventID]; ok {
		return false, err
	}
	return true, nil
}

// fakeJournal serves one canned listing page and pins the request contract:
// the bearer must ride every read (the 2026-11-18 stall sat on a headerless
// request with no deadline for hours).
type fakeJournal struct {
	server *httptest.Server
	auth   []string
	hits   int
	events []map[string]any
}

func newFakeJournal(t *testing.T, events []map[string]any) *fakeJournal {
	t.Helper()
	f := &fakeJournal{events: events}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits++
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		require.Equal(t, "Bearer test-token", r.Header.Get("Authorization"), "journal reads must carry the bearer token")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"events": f.events, "count": len(f.events)})
	}))
	t.Cleanup(f.server.Close)
	return f
}

func verdictEvent(id, at, family string) map[string]any {
	return map[string]any{
		"event_id":    id,
		"occurred_at": at,
		"context":     map[string]any{"project": "omni"},
		"type":        "supervisor.verdict",
		"data":        map[string]any{"case": family, "summary": "s", "recommendation": "r"},
	}
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// A verdict that fails to fold must park at most ITSELF: the walk continues,
// later verdicts still fold, and the watermark advances past the window so
// the next pass starts where this one ended. The old semantics returned on
// the first fold error — one poison event froze the whole queue (every family
// facet read «молчит с …» for a week, the 2026-11-27 stall) while verdicts
// kept publishing.
func TestSyncSupervisorCasesFoldsPastPoisonVerdict(t *testing.T) {
	watermark := time.Date(2026, 11, 27, 7, 28, 9, 668970000, time.UTC)
	events := []map[string]any{
		verdictEvent("supervisor-case/user_friction/a/1", "2026-11-27T07:30:00Z", "user_friction"),
		// Applied work rides the same event type — folded into runs, never a case.
		{"event_id": "supervisor-verdict/reconciled/1", "occurred_at": "2026-11-27T07:31:00Z",
			"context": map[string]any{"project": "omni"}, "data": map[string]any{"kind": "reconciliation"}},
		verdictEvent("supervisor-case/intake_audit/b/2", "2026-11-27T07:32:00Z", "intake_audit"),
		verdictEvent("supervisor-case/knowledge_conflict/c/3", "2026-11-27T07:34:00Z", "knowledge_conflict"),
	}
	journal := newFakeJournal(t, events)
	store := &fakeSyncStore{watermark: watermark, upsertErrs: map[string]error{
		"supervisor-case/intake_audit/b/2": errors.New("poison verdict"),
	}}

	syncSupervisorCases(context.Background(), store, journal.server.URL, "test-token", quietLogger())

	require.Equal(t, []string{
		"supervisor-case/user_friction/a/1",
		"supervisor-case/intake_audit/b/2",
		"supervisor-case/knowledge_conflict/c/3",
	}, store.upserted, "the poison verdict must not stop the walk")
	require.NotContains(t, store.upserted, "supervisor-verdict/reconciled/1", "reconciliation stays out of the queue")
	require.Len(t, store.advance, 1, "the watermark advances exactly once per pass")
	require.True(t, store.advance[0].Equal(time.Date(2026, 11, 27, 7, 34, 0, 0, time.UTC)),
		"the watermark tracks the newest SEEN event, folded or not")
	require.Equal(t, 1, store.pruned)
}

// A systemic workspace failure (the watermark read) must not touch the
// journal at all — the pass retries next tick from the same state.
func TestSyncSupervisorCasesWatermarkReadFails(t *testing.T) {
	journal := newFakeJournal(t, []map[string]any{})
	store := &fakeSyncStore{watermarkErr: errors.New("workspace down")}

	syncSupervisorCases(context.Background(), store, journal.server.URL, "test-token", quietLogger())

	require.Empty(t, store.upserted)
	require.Zero(t, journal.hits)
	require.Empty(t, store.advance)
}

// A verdict without a case family lands in «unknown» rather than being
// dropped — the facet for unknown families stays truthful.
func TestSyncSupervisorCasesUnknownFamily(t *testing.T) {
	events := []map[string]any{
		{"event_id": "supervisor-verdict/plan/1", "occurred_at": "2026-11-27T07:35:00Z",
			"context": map[string]any{"project": "omni"}, "data": map[string]any{"summary": "run diagnosis"}},
	}
	journal := newFakeJournal(t, events)
	store := &fakeSyncStore{watermark: time.Date(2026, 11, 27, 7, 28, 9, 668970000, time.UTC)}

	syncSupervisorCases(context.Background(), store, journal.server.URL, "test-token", quietLogger())

	require.Equal(t, []string{"supervisor-verdict/plan/1"}, store.upserted)
	require.Len(t, store.advance, 1)
}
