package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// sweepStore fakes the store face the sweep needs.
type sweepStore struct {
	runs        []workspace.Run
	missing     []workspace.RunRef
	terminal    map[string]string
	sources     map[string]string
	updated     map[string]string
	settled     map[string]string
	settleErrOn map[string]error
	updateErrOn map[string]error
	probed      []string
}

func (s *sweepStore) ListStartedRuns(ctx context.Context, limit int) ([]workspace.Run, error) {
	return s.runs, nil
}

func (s *sweepStore) RunsMissingTerminal(ctx context.Context, limit int) ([]workspace.RunRef, error) {
	return s.missing, nil
}

func (s *sweepStore) RunTerminalStatuses(ctx context.Context, runIDs []string) (map[string]string, error) {
	return s.terminal, nil
}

func (s *sweepStore) RunSourceID(ctx context.Context, project, runID string) (string, error) {
	source, ok := s.sources[runID]
	if !ok {
		return "", errors.New("no journal events")
	}
	s.probed = append(s.probed, runID)
	return source, nil
}

func (s *sweepStore) UpdateRunStatus(ctx context.Context, id, status, answer string, turns int, runErr string) error {
	if err, ok := s.updateErrOn[id]; ok {
		return err
	}
	s.updated[id] = status
	return nil
}

func (s *sweepStore) SettleRunStatus(ctx context.Context, id, status string) error {
	if err, ok := s.settleErrOn[id]; ok {
		return err
	}
	if s.settled == nil {
		s.settled = map[string]string{}
	}
	s.settled[id] = status
	return nil
}

// sweepLiveness fakes the Temporal outcome resolution.
type sweepLiveness struct {
	running map[string]bool
	errOn   map[string]bool
	results map[string]runOutcome
}

func (l *sweepLiveness) ResolveRunOutcome(ctx context.Context, sourceID, project, runID string) (runOutcome, error) {
	if l.errOn[runID] {
		return runOutcome{}, errors.New("temporal rpc deadline")
	}
	if outcome, ok := l.results[runID]; ok {
		return outcome, nil
	}
	if l.running[runID] {
		return runOutcome{Found: true, Running: true}, nil
	}
	return runOutcome{}, nil // not found — the workflow is gone
}

func TestSweepOrphanedRuns(t *testing.T) {
	var mu sync.Mutex
	var failedEvents []map[string]any
	journal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Events []map[string]any `json:"events"`
		}
		_ = json.Unmarshal(body, &payload)
		mu.Lock()
		failedEvents = append(failedEvents, payload.Events...)
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer journal.Close()

	store := &sweepStore{
		runs: []workspace.Run{
			{ID: "lost-run", ProjectID: "proj", Status: "started"},
			{ID: "live-run", ProjectID: "proj", Status: "started"},
			{ID: "already-ended", ProjectID: "proj", Status: "started"},
			{ID: "probe-error", ProjectID: "proj", Status: "started"},
			{ID: "no-journal", ProjectID: "proj", Status: "started"},
		},
		terminal: map[string]string{"already-ended": "completed"},
		sources: map[string]string{
			"lost-run":    "kernel-source",
			"live-run":    "kernel-source",
			"probe-error": "kernel-source",
		},
		updated: map[string]string{},
	}
	liveness := &sweepLiveness{running: map[string]bool{"live-run": true}, errOn: map[string]bool{"probe-error": true}}

	sweepOrphanedRuns(context.Background(), store, liveness, journal.URL, "token", "kernel-source", slog.New(slog.NewTextHandler(io.Discard, nil)))

	// Only the truly lost run closes: live ones stay, probe errors stay (next
	// restart decides), journal-less runs are never probed. The
	// terminal-journaled run's ROW settles to the journaled status — the row
	// used to lie "started" forever (and the sandbox janitor trusted it),
	// while the journal already held the verdict.
	require.Equal(t, map[string]string{"lost-run": "failed"}, store.updated)
	require.Equal(t, map[string]string{"already-ended": "completed"}, store.settled)
	require.NotContains(t, store.probed, "no-journal")
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, failedEvents, 1)
	event := failedEvents[0]
	require.Equal(t, "run.failed", event["type"])
	data := event["data"].(map[string]any)
	require.Equal(t, true, data["orphaned"])
	require.Contains(t, data["error"], "restart")
	require.Equal(t, "lost-run", event["context"].(map[string]any)["run"])
}

// A journal-only candidate — a delegation child with no workspace row — must
// still get its derived terminal event: the store cannot close a row that
// does not exist, but the Sagas and the runs list count the run live until
// the journal event lands. Skipping the emit re-enqueued the same zombie on
// every pass forever (the «orphan sweep: close run row … not found» flood).
func TestSweepOrphanedRunsEmitsVerdictForJournalOnlyRuns(t *testing.T) {
	var mu sync.Mutex
	var events []map[string]any
	journal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Events []map[string]any `json:"events"`
		}
		_ = json.Unmarshal(body, &payload)
		mu.Lock()
		events = append(events, payload.Events...)
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer journal.Close()

	store := &sweepStore{
		missing:  []workspace.RunRef{{RunID: "root/delegate/01", ProjectID: "proj", TaskID: "task-delegate"}},
		terminal: map[string]string{},
		sources:  map[string]string{"root/delegate/01": "kernel-source"},
		updated:  map[string]string{},
		// The row is missing: UpdateRunStatus answers ErrNotFound.
		updateErrOn: map[string]error{"root/delegate/01": workspace.ErrNotFound},
	}
	liveness := &sweepLiveness{}
	sweepOrphanedRuns(context.Background(), store, liveness, journal.URL, "token", "kernel-source", slog.New(slog.NewTextHandler(io.Discard, nil)))

	require.Empty(t, store.updated, "no row to update")
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, events, 1, "the journal verdict must land even without a workspace row")
	require.Equal(t, "run.failed", events[0]["type"])
	context := events[0]["context"].(map[string]any)
	require.Equal(t, "root/delegate/01", context["run"])
	// The task re-rides the derived verdict: the saga fold routes terminal
	// events by Context.Task — a taskless one left the run «в работе» on the
	// Sagas tab forever even after the sweep closed the row.
	require.Equal(t, "task-delegate", context["task"])
}

// A turn-limit continuation chain head whose workflow FINISHED (the outcome
// arrived through its child run) must be journaled with the honest outcome —
// declaring it lost would fail a run that actually completed.
func TestSweepOrphanedRunsRepairsContinuationChain(t *testing.T) {
	var mu sync.Mutex
	var events []map[string]any
	journal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Events []map[string]any `json:"events"`
		}
		_ = json.Unmarshal(body, &payload)
		mu.Lock()
		events = append(events, payload.Events...)
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer journal.Close()

	store := &sweepStore{
		missing:  []workspace.RunRef{{RunID: "chain-head", ProjectID: "proj"}},
		terminal: map[string]string{},
		sources:  map[string]string{"chain-head": "kernel-source"},
		updated:  map[string]string{},
	}
	liveness := &sweepLiveness{results: map[string]runOutcome{
		"chain-head": {Found: true, Status: "completed", Answer: "the tail's final answer", Turns: 42, Tokens: 900, CostUSD: 1.5},
	}}
	sweepOrphanedRuns(context.Background(), store, liveness, journal.URL, "token", "kernel-source", slog.New(slog.NewTextHandler(io.Discard, nil)))

	require.Equal(t, map[string]string{"chain-head": "completed"}, store.updated)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, events, 1)
	event := events[0]
	require.Equal(t, "run.completed", event["type"])
	data := event["data"].(map[string]any)
	require.Equal(t, "completed", data["status"])
	require.Equal(t, true, data["derived"])
	require.Equal(t, float64(900), data["total_tokens"])
}

// A finished workflow is never declared lost: the sweep used to mark every
// not-running workflow failed, which failed chain heads that had actually
// completed through their continuation.
func TestSweepOrphanedRunsResolvesFinishedRunsHonestly(t *testing.T) {
	var mu sync.Mutex
	var events []map[string]any
	journal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Events []map[string]any `json:"events"`
		}
		_ = json.Unmarshal(body, &payload)
		mu.Lock()
		events = append(events, payload.Events...)
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer journal.Close()

	store := &sweepStore{
		runs: []workspace.Run{
			{ID: "done-run", ProjectID: "proj", Status: "started"},
			{ID: "limit-run", ProjectID: "proj", Status: "started"},
		},
		terminal: map[string]string{},
		sources: map[string]string{
			"done-run":  "kernel-source",
			"limit-run": "kernel-source",
		},
		updated: map[string]string{},
	}
	liveness := &sweepLiveness{results: map[string]runOutcome{
		"done-run":  {Found: true, Status: "completed", Answer: "done", Turns: 3},
		"limit-run": {Found: true, Status: "turn_limit", Answer: "partial report", Turns: 21},
	}}
	sweepOrphanedRuns(context.Background(), store, liveness, journal.URL, "token", "kernel-source", slog.New(slog.NewTextHandler(io.Discard, nil)))

	require.Equal(t, map[string]string{"done-run": "completed", "limit-run": "turn_limit"}, store.updated)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, events, 2)
	for _, event := range events {
		require.Equal(t, "run.completed", event["type"], "a finished workflow must never be declared lost")
		data := event["data"].(map[string]any)
		require.Equal(t, true, data["derived"])
	}
}

// A sweep round with zero started runs must not touch the journal or liveness.
func TestSweepOrphanedRunsNoCandidates(t *testing.T) {
	store := &sweepStore{updated: map[string]string{}}
	liveness := &sweepLiveness{}
	sweepOrphanedRuns(context.Background(), store, liveness, "", "", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.Empty(t, store.updated)
	require.Empty(t, liveness.running)
}

// The omni delegate/01 incident: a workflow TERMINATED out of band (no
// deferred run.cancelled ever fires) leaves the journal frozen mid-model-call,
// and every consumer keeps the run «live» with a phantom ticking «waiting for
// first token». The periodic sweep must close it with a derived run.cancelled.
func TestSweepOrphanedRunsClosesTerminatedWorkflow(t *testing.T) {
	var mu sync.Mutex
	var events []map[string]any
	journal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Events []map[string]any `json:"events"`
		}
		_ = json.Unmarshal(body, &payload)
		mu.Lock()
		events = append(events, payload.Events...)
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer journal.Close()

	store := &sweepStore{
		missing:  []workspace.RunRef{{RunID: "task/delegate/01", ProjectID: "omni"}},
		terminal: map[string]string{},
		sources:  map[string]string{"task/delegate/01": "kernel-source"},
		updated:  map[string]string{},
	}
	liveness := &sweepLiveness{results: map[string]runOutcome{
		// Temporal maps TERMINATED onto the sweep's cancelled status.
		"task/delegate/01": {Found: true, Status: "cancelled"},
	}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sweepOrphanedRuns(context.Background(), store, liveness, journal.URL, "token", "kernel-source", log)

	require.Equal(t, map[string]string{"task/delegate/01": "cancelled"}, store.updated)
	mu.Lock()
	require.Len(t, events, 1)
	require.Equal(t, "run.cancelled", events[0]["type"])
	require.Equal(t, true, events[0]["data"].(map[string]any)["derived"])
	mu.Unlock()

	// Idempotency across the loop's cycles: once the journal knows the verdict,
	// the next pass neither re-probes nor re-journals.
	store.terminal["task/delegate/01"] = "cancelled"
	sweepOrphanedRuns(context.Background(), store, liveness, journal.URL, "token", "kernel-source", log)
	mu.Lock()
	require.Len(t, events, 1)
	mu.Unlock()
}

// Failed and timed-out workflows are FINISHED outcomes, not «in flight»: the
// old default treated them as still running, so every sweep pass skipped a
// dead workflow and the run hung in the UI forever (the makety incident,
// 2026-11-06 — 12 hours of «живой» ран с мёртвым workflow).
func TestFinishedWorkflowOutcomeTreatsFailedAsDone(t *testing.T) {
	outcome, done := finishedWorkflowOutcome("failed")
	require.True(t, done, "a failed workflow must resolve to a terminal outcome")
	require.Equal(t, "failed", outcome.Status)
	require.False(t, outcome.Running)

	outcome, done = finishedWorkflowOutcome("cancelled")
	require.True(t, done)
	require.Equal(t, "cancelled", outcome.Status)

	// Unknown statuses stay in flight — conservative by design.
	_, done = finishedWorkflowOutcome("running")
	require.False(t, done)
	_, done = finishedWorkflowOutcome("continued_as_new")
	require.False(t, done)
}

// The sweep closes a failed workflow with a derived run.failed: the row gets
// its honest status and the journal its terminal event, so the runs list and
// the live stream stop showing a phantom.
func TestSweepOrphanedRunsClosesFailedWorkflow(t *testing.T) {
	var mu sync.Mutex
	events := []map[string]any{}
	journal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Events []struct {
				Type string         `json:"type"`
				Data map[string]any `json:"data"`
			} `json:"events"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		for _, e := range payload.Events {
			events = append(events, map[string]any{"type": e.Type, "data": e.Data})
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]string{{"status": "accepted"}}})
	}))
	defer journal.Close()
	store := &sweepStore{
		runs:     []workspace.Run{{ID: "makety-run", ProjectID: "omni"}},
		terminal: map[string]string{},
		sources:  map[string]string{"makety-run": "kernel-source"},
		updated:  map[string]string{},
	}
	liveness := &sweepLiveness{results: map[string]runOutcome{
		"makety-run": {Found: true, Status: "failed", Error: "the run's workflow failed"},
	}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sweepOrphanedRuns(context.Background(), store, liveness, journal.URL, "token", "kernel-source", log)

	require.Equal(t, map[string]string{"makety-run": "failed"}, store.updated)
	mu.Lock()
	require.Len(t, events, 1)
	require.Equal(t, "run.failed", events[0]["type"])
	mu.Unlock()
}

// journalOutcomeStore фиксирует всё, что journalRunOutcome пишет в строку.
type journalOutcomeStore struct {
	status, answer, runErr string
	turns                  int
	updated                int
}

func (s *journalOutcomeStore) UpdateRunStatus(_ context.Context, _, status, answer string, turns int, runErr string) error {
	s.updated++
	s.status, s.answer, s.turns, s.runErr = status, answer, turns, runErr
	return nil
}

func journalEventsFetcher(events []observation.Event) func(context.Context, string) ([]observation.Event, error) {
	return func(context.Context, string) ([]observation.Event, error) { return events, nil }
}

func journalRunEvent(eventType string, data map[string]any) observation.Event {
	return observation.Event{Context: observation.Context{Run: "r"}, Type: eventType, Data: data}
}

// TestJournalRunOutcome — восстановление итога рана из журнала при пустом
// результате Temporal: каждый сценарий — форма журнала, встретившаяся в
// производстве (22 фоновых рана из разговоров, 2026-12..2027-01).
func TestJournalRunOutcome(t *testing.T) {
	t.Run("forced finale restores limit status, turns and answer", func(t *testing.T) {
		// Журнал oldest-first: run.completed (status=turn_limit), затем
		// agent.summary с отчётом агента.
		events := []observation.Event{
			journalRunEvent("run.started", map[string]any{"turns": nil}),
			journalRunEvent("run.completed", map[string]any{"status": "turn_limit", "turns": float64(10), "forced_finale": true}),
			journalRunEvent("agent.summary", map[string]any{"kind": "narrative", "answer": " Код готов, файл не записал ", "truncated": false}),
		}
		store := &journalOutcomeStore{}
		run := &workspace.Run{}
		require.True(t, journalRunOutcome(context.Background(), journalEventsFetcher(events), store, "r", "", run))
		require.Equal(t, "turn_limit", store.status)
		require.Equal(t, 10, store.turns)
		require.Equal(t, "Код готов, файл не записал", store.answer)
		require.Empty(t, store.runErr)
		require.Equal(t, "turn_limit", run.Status)
		require.Equal(t, "Код готов, файл не записал", run.Answer)
	})

	t.Run("plain completion without status field", func(t *testing.T) {
		// runCompletedTotals не несёт status — это обычное completed.
		events := []observation.Event{
			journalRunEvent("run.completed", map[string]any{"turns": float64(3)}),
			journalRunEvent("agent.summary", map[string]any{"answer": "Готово"}),
		}
		store := &journalOutcomeStore{}
		require.True(t, journalRunOutcome(context.Background(), journalEventsFetcher(events), store, "r", "", &workspace.Run{}))
		require.Equal(t, "completed", store.status)
		require.Equal(t, 3, store.turns)
		require.Equal(t, "Готово", store.answer)
	})

	t.Run("stored answer is never wiped", func(t *testing.T) {
		// В строке уже есть полный ответ (channel-watcher): agent.summary
		// обрезан до 4 КБ и не должен его заменять.
		events := []observation.Event{
			journalRunEvent("run.completed", map[string]any{"status": "turn_limit", "turns": float64(10)}),
			journalRunEvent("agent.summary", map[string]any{"answer": "обрезанный краткий отчёт…"}),
		}
		store := &journalOutcomeStore{}
		require.True(t, journalRunOutcome(context.Background(), journalEventsFetcher(events), store, "r", "полный ответ из строки", &workspace.Run{}))
		require.Equal(t, "полный ответ из строки", store.answer)
		require.Equal(t, "turn_limit", store.status)
	})

	t.Run("run.failed keeps error text", func(t *testing.T) {
		events := []observation.Event{
			journalRunEvent("run.failed", map[string]any{"turns": float64(2), "error_type": "empty_final_answer", "error": "the model produced no answer text"}),
		}
		store := &journalOutcomeStore{}
		run := &workspace.Run{}
		require.True(t, journalRunOutcome(context.Background(), journalEventsFetcher(events), store, "r", "", run))
		require.Equal(t, "failed", store.status)
		require.Equal(t, "empty_final_answer", store.runErr)
		require.Equal(t, "empty_final_answer", run.Error)
		require.Equal(t, 2, store.turns)
		require.Empty(t, store.answer)
	})

	t.Run("run.cancelled", func(t *testing.T) {
		events := []observation.Event{journalRunEvent("run.cancelled", nil)}
		store := &journalOutcomeStore{}
		require.True(t, journalRunOutcome(context.Background(), journalEventsFetcher(events), store, "r", "", &workspace.Run{}))
		require.Equal(t, "cancelled", store.status)
		require.Equal(t, 0, store.turns)
	})

	t.Run("int turns from a non-JSON caller", func(t *testing.T) {
		// Фейки и Direct-вызовы дают int, а не float64.
		events := []observation.Event{journalRunEvent("run.completed", map[string]any{"turns": 7})}
		store := &journalOutcomeStore{}
		require.True(t, journalRunOutcome(context.Background(), journalEventsFetcher(events), store, "r", "", &workspace.Run{}))
		require.Equal(t, 7, store.turns)
	})

	t.Run("latest terminal event wins over an earlier one", func(t *testing.T) {
		// Цепочка продолжения: голова журналирует исход хвоста позже своего
		// собственного терминала.
		events := []observation.Event{
			journalRunEvent("run.completed", map[string]any{"status": "turn_limit", "turns": float64(9)}),
			journalRunEvent("run.started", map[string]any{"sequence": 40}),
			journalRunEvent("run.completed", map[string]any{"status": "completed", "turns": float64(4)}),
		}
		store := &journalOutcomeStore{}
		require.True(t, journalRunOutcome(context.Background(), journalEventsFetcher(events), store, "r", "", &workspace.Run{}))
		require.Equal(t, "completed", store.status)
		require.Equal(t, 4, store.turns)
	})

	t.Run("journal unavailable leaves the row alone", func(t *testing.T) {
		store := &journalOutcomeStore{}
		fetch := func(context.Context, string) ([]observation.Event, error) {
			return nil, errors.New("journal events returned HTTP 503")
		}
		run := &workspace.Run{Status: "started", Answer: "прежний"}
		require.False(t, journalRunOutcome(context.Background(), fetch, store, "r", "", run))
		require.Equal(t, 0, store.updated)
		require.Equal(t, "started", run.Status)
		require.Equal(t, "прежний", run.Answer)
	})

	t.Run("no terminal event leaves the row alone", func(t *testing.T) {
		// Журнал оборвался до терминала: agent.summary без run.completed — не
		// исход, строку не трогаем.
		events := []observation.Event{
			journalRunEvent("run.started", nil),
			journalRunEvent("agent.summary", map[string]any{"answer": "промежуточный"}),
		}
		store := &journalOutcomeStore{}
		require.False(t, journalRunOutcome(context.Background(), journalEventsFetcher(events), store, "r", "", &workspace.Run{}))
		require.Equal(t, 0, store.updated)
	})
}
