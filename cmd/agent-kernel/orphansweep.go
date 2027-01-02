package main

// Orphaned-run sweep (cmd startup, docs/builtin-skills.md §3 neighborhood —
// run-lifecycle resilience): rebuilding the stack while runs are in flight
// kills the kernel worker mid-activity, and a Temporal server without durable
// persistence (the dev stack ran start-dev in-memory) loses the workflow
// entirely. The journal freezes mid-turn, workspace_run stays "started" and
// the UI shows an eternal running turn — the "hangs until timeout" incident
// of 2026-10-26. Reconciliation cannot help: it only records a verdict, it
// never touches a workflow.
//
// At startup the kernel closes the gap for every run whose journal never
// recorded an outcome: the workflow's own result decides the verdict. A
// finished workflow (a turn-limit continuation chain returns its outcome
// through its child run, so its head used to journal no terminal event at
// all) is journaled with its honest outcome; only a workflow that is truly
// gone is marked failed as lost. Candidates come from both sides: workspace
// rows still "started" and journal runs without a terminal event.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"time"

	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// orphanRunCap bounds one sweep pass — a startup job must not hammer
// Temporal with unbounded describes. 2000 covers a full zombie backlog
// (the 2026-11 zombie cleanup) in one pass: a probe against a gone workflow
// is a cheap not-found, and the fresh-Postgres Temporal knows none of the
// old executions at all. In steady state the candidate list holds only the
// few runs genuinely in flight, so the cap rarely bites.
const orphanRunCap = 2000

// orphanStore is the store face the sweep needs (a *workspace.Store subset).
type orphanStore interface {
	ListStartedRuns(ctx context.Context, limit int) ([]workspace.Run, error)
	RunsMissingTerminal(ctx context.Context, limit int) ([]workspace.RunRef, error)
	RunTerminalStatuses(ctx context.Context, runIDs []string) (map[string]string, error)
	RunSourceID(ctx context.Context, project, runID string) (string, error)
	UpdateRunStatus(ctx context.Context, id, status, answer string, turns int, runErr string) error
	SettleRunStatus(ctx context.Context, id, status string) error
}

// runOutcome is the honest terminal truth of a run's workflow, resolved from
// Temporal: Found=false means the workflow is gone entirely (a lost run),
// Running means it is still in flight.
type runOutcome struct {
	Found   bool
	Running bool
	Status  string // completed / failed / cancelled (RunResult.Status mapped)
	Answer  string
	Turns   int
	Tokens  int
	CostUSD float64
	Error   string
}

// orphanSweepInterval is the periodic cycle of runOrphanSweepLoop. The
// startup pass stays immediate; later passes chew through whatever remains:
// an accumulated backlog (oldest first — see RunsMissingTerminal) and runs
// whose journal lost its terminal event AFTER boot (out-of-band terminates,
// wedged kernels, journal outages). The interval is the phantom-run
// detection window: how long a killed run can keep ticking as «live» in the
// UI before the sweep closes it with a derived terminal event.
const orphanSweepInterval = 5 * time.Minute

// runOrphanSweepLoop runs sweepOrphanedRuns at boot and then on a ticker.
// Each pass is best-effort and idempotent: a run the journal already closed
// is skipped, a live workflow is left alone, and only truly finished or
// gone workflows get their derived terminal verdict.
func runOrphanSweepLoop(ctx context.Context, store orphanStore, liveness clientSweeper, journalURL, sourceID string, log *slog.Logger) {
	// Token read per pass: the boot snapshot can go stale mid-flight (journal
	// token rotation), and the re-resolver refreshes the env within a minute —
	// a sweep holding the old value would leave phantom runs stuck forever.
	sweepOrphanedRuns(ctx, store, liveness, journalURL, os.Getenv("TEMPORALITY_API_TOKEN"), sourceID, log)
	ticker := time.NewTicker(orphanSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweepOrphanedRuns(ctx, store, liveness, journalURL, os.Getenv("TEMPORALITY_API_TOKEN"), sourceID, log)
		}
	}
}

// sweepOrphanedRuns repairs runs whose journal never recorded an outcome.
// Best-effort end to end: a sweep error is logged and never blocks kernel
// startup.
func sweepOrphanedRuns(ctx context.Context, store orphanStore, liveness clientSweeper, journalURL, token, sourceID string, log *slog.Logger) {
	// A pass must not be able to kill the loop: one panicking candidate (bad
	// payload, nil store field) would otherwise silence the ticker forever —
	// zombie runs would sit «live» in the UI with no sweep log line at all
	// (the silence after the 2026-12-08 restart is the prime suspect).
	defer func() {
		if r := recover(); r != nil {
			log.Error("orphan sweep: panic", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	runs, err := store.ListStartedRuns(ctx, orphanRunCap)
	if err != nil {
		log.Warn("orphan sweep: list started runs", "error", err)
		return
	}
	missing, err := store.RunsMissingTerminal(ctx, orphanRunCap)
	if err != nil {
		log.Warn("orphan sweep: runs missing terminal", "error", err)
		return
	}
	seen := map[string]bool{}
	candidates := make([]workspace.Run, 0, len(runs)+len(missing))
	for _, run := range runs {
		seen[run.ID] = true
		candidates = append(candidates, run)
	}
	for _, ref := range missing {
		if seen[ref.RunID] {
			continue
		}
		seen[ref.RunID] = true
		candidates = append(candidates, workspace.Run{ID: ref.RunID, ProjectID: ref.ProjectID, TaskID: ref.TaskID})
	}
	if len(candidates) == 0 {
		return
	}
	ids := make([]string, 0, len(candidates))
	for _, run := range candidates {
		ids = append(ids, run.ID)
	}
	terminal, err := store.RunTerminalStatuses(ctx, ids)
	if err != nil {
		log.Warn("orphan sweep: terminal statuses", "error", err)
		return
	}

	var closed, settled []string
	for _, run := range candidates {
		if journalStatus := terminal[run.ID]; journalStatus != "" {
			// The journal already knows how this run ended — never re-probe or
			// re-journal. But the ROW may not know: a run whose terminal event
			// landed while the row stayed "started" (the workflow is gone from
			// Temporal, so resolveRunState's view-heal has nothing to resolve)
			// lied forever — and the run-aware sandbox janitor trusts the row,
			// so the run's containers were reaped never (the trigger runs of
			// 2026-10-21 sat with live containers for a month). Settle the row
			// to the journaled status; journal-only children have no row and
			// stay a no-op here.
			if liveRunStatus(run.Status) {
				if err := store.SettleRunStatus(ctx, run.ID, strings.TrimPrefix(journalStatus, "run.")); err == nil {
					settled = append(settled, run.ID)
				}
			}
			continue
		}
		// The workflow identity follows the run's own journal source: external
		// agents (docs/external-agents.md) may run under a source other than
		// the kernel's — a probe with the wrong id would flag a live run lost.
		runSource, err := store.RunSourceID(ctx, run.ProjectID, run.ID)
		if err != nil {
			continue // no journal events at all — nothing to probe honestly
		}
		outcome, err := liveness.ResolveRunOutcome(ctx, runSource, run.ProjectID, run.ID)
		if err != nil {
			// A Temporal hiccup must not fail healthy runs — skip the sweep
			// round for this run and let the next restart decide.
			log.Warn("orphan sweep: outcome resolve", "run", run.ID, "error", err)
			continue
		}
		if outcome.Running {
			continue
		}
		if !outcome.Found {
			// The workflow is truly gone: the old honest verdict — failed with
			// an explanatory reason.
			reason := "kernel or Temporal restart removed the run's workflow before it finished"
			if err := store.UpdateRunStatus(ctx, run.ID, "failed", "", 0, reason); err != nil {
				if !errors.Is(err, workspace.ErrNotFound) {
					log.Warn("orphan sweep: close run row", "run", run.ID, "error", err)
					continue
				}
				// A journal-only candidate (a delegation child without a
				// workspace row): there is no row to close, but the journal
				// verdict still must land — the Sagas and the runs list count a
				// run live until its terminal event arrives, and skipping the
				// emit here re-enqueued the same zombie on every pass forever.
			}
			emitSweepEvent(ctx, journalURL, token, sourceID, run, "run.failed", map[string]any{
				"error": reason, "orphaned": true, "turns": run.Turns, "derived": true,
			}, log)
			closed = append(closed, run.ID)
			continue
		}
		// The workflow FINISHED — journal its honest outcome (the turn-limit
		// continuation gap, or a final emit lost to a journal outage). A
		// declared-lost verdict here would fail a run that actually completed.
		if err := store.UpdateRunStatus(ctx, run.ID, outcome.Status, outcome.Answer, outcome.Turns, outcome.Error); err != nil {
			log.Warn("orphan sweep: close run row", "run", run.ID, "error", err)
			continue
		}
		kind, data := resolvedTerminalEvent(outcome)
		emitSweepEvent(ctx, journalURL, token, sourceID, run, kind, data, log)
		closed = append(closed, run.ID)
	}
	if len(closed) > 0 || len(settled) > 0 {
		log.Info("orphan sweep: repaired runs without a journal verdict", "runs", closed, "rows_settled", settled)
	}
}

// journalRunOutcome восстанавливает итог рана из журнала, когда Temporal
// вернул пустой результат закрытого workflow: терминальное событие даёт статус
// и число ходов, agent.summary — ответ агента. true — исход найден и строка
// обновлена; false — журнал не помог, вызывающий решает сам.
//
// storedAnswer — ответ, уже лежащий в строке до этого чтения: он не
// затирается. Ответ из agent.summary подставляется только когда в строке
// пусто, и это не выдуманный текст, а отчёт агента (BoundedNarrative, ≤4 КБ
// с «…» — ядро само эмитит его после run.completed). Для run.failed текст
// ошибки берётся из error_type/error события — строка «failed» без объяснения
// так же бесполезна, как «completed» без ответа.
func journalRunOutcome(ctx context.Context, fetch func(context.Context, string) ([]observation.Event, error), store interface {
	UpdateRunStatus(ctx context.Context, id, status, answer string, turns int, runErr string) error
}, runID, storedAnswer string, run *workspace.Run) bool {
	events, err := fetch(ctx, runID)
	if err != nil {
		return false
	}
	// Журнал oldest-first; agent.summary идёт после терминала, поэтому при
	// обходе с конца он встречается первым и запоминается до терминала.
	summary := ""
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		switch ev.Type {
		case "agent.summary":
			if summary == "" {
				if answer, ok := ev.Data["answer"].(string); ok {
					summary = strings.TrimSpace(answer)
				}
			}
		case "run.completed", "run.failed", "run.cancelled":
			status := ""
			if raw, ok := ev.Data["status"]; ok && raw != nil {
				status = strings.TrimSpace(fmt.Sprint(raw))
			}
			runErr := ""
			switch ev.Type {
			case "run.failed":
				status = "failed"
				for _, key := range []string{"error_type", "error"} {
					if text, ok := ev.Data[key].(string); ok && strings.TrimSpace(text) != "" {
						runErr = strings.TrimSpace(text)
						break
					}
				}
			case "run.cancelled":
				status = "cancelled"
			default:
				if status == "" {
					status = "completed"
				}
			}
			run.Status = status
			run.Turns = journalEventInt(ev.Data["turns"])
			if runErr != "" {
				run.Error = runErr
			}
			answer := strings.TrimSpace(storedAnswer)
			if answer == "" {
				answer = summary
			}
			run.Answer = answer
			_ = store.UpdateRunStatus(ctx, runID, run.Status, run.Answer, run.Turns, runErr)
			return true
		}
	}
	return false
}

// journalEventInt — число из данных события журнала: после JSON-декода это
// float64, но Direct-вызовы тестов и фейков дают int/int64.
func journalEventInt(value any) int {
	switch v := value.(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	}
	return 0
}

// finishedWorkflowOutcome maps a RESOLVED Temporal status name onto the
// honest terminal outcome. Failed and timed-out workflows are FINISHED, not
// in flight: the old «unknown — treat as in flight» default made every sweep
// pass walk past a dead workflow forever, so a run whose workflow died
// without journaling its terminal event stayed «live» in the UI indefinitely
// (the makety incident, 2026-11-06 — a workflow that failed mid-model-call
// hung the runs list for 12 hours while the 5-minute sweep kept skipping
// it). Anything genuinely unrecognized still stays in flight — conservative
// by design.
func finishedWorkflowOutcome(status string) (runOutcome, bool) {
	switch status {
	case "failed":
		return runOutcome{Found: true, Status: "failed", Error: "the run's workflow failed"}, true
	case "cancelled":
		return runOutcome{Found: true, Status: "cancelled"}, true
	default:
		return runOutcome{}, false
	}
}

// resolvedTerminalEvent maps a resolved workflow outcome onto the journal's
// terminal vocabulary — the same shape the workflow's own emits use.
func resolvedTerminalEvent(outcome runOutcome) (string, map[string]any) {
	switch outcome.Status {
	case "failed":
		detail := strings.TrimSpace(outcome.Error)
		if detail == "" {
			detail = "the run's workflow failed"
		}
		return "run.failed", map[string]any{"error": detail, "turns": outcome.Turns, "derived": true}
	case "cancelled":
		return "run.cancelled", map[string]any{"turns": outcome.Turns, "derived": true}
	default:
		// completed, or a forced-finale limit status (turn_limit & co) that
		// still delivered an answer.
		return "run.completed", map[string]any{
			"turns": outcome.Turns, "total_tokens": outcome.Tokens, "cost_usd": outcome.CostUSD,
			"status": outcome.Status, "derived": true,
		}
	}
}

// emitSweepEvent journals one derived lifecycle verdict so the trace shows
// why the run ended — the same ingest path RecordReconciliation uses
// (best-effort).
func emitSweepEvent(ctx context.Context, journalURL, token, sourceID string, run workspace.Run, kind string, data map[string]any, log *slog.Logger) {
	if journalURL == "" {
		return
	}
	event := observation.Event{
		Schema:     "temporality.event/1",
		EventID:    fmt.Sprintf("lifecycle-sweep/%s/%d", run.ID, time.Now().UnixNano()),
		OccurredAt: time.Now().UTC(),
		Source:     observation.Source{ID: sourceID, Integration: "agent-kernel", Version: "1"},
		// The task must ride along: the saga fold attributes a run's events by
		// Context.Task, and a taskless derived verdict left the run «в работе»
		// on the Sagas tab forever even though the row itself was long closed.
		Context: observation.Context{
			Project: run.ProjectID,
			Run:     run.ID,
			Task:    run.TaskID,
			Actor:   observation.Actor{ID: sourceID, Type: "system"},
		},
		Type: kind,
		Data: data,
	}
	if err := event.Validate(); err != nil {
		log.Warn("orphan sweep: event validate", "run", run.ID, "error", err)
		return
	}
	payload, err := json.Marshal(map[string]any{"events": []observation.Event{event}})
	if err != nil {
		return
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(journalURL, "/")+"/v1/observations/events", bytes.NewReader(payload))
	if err != nil {
		return
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		log.Warn("orphan sweep: journal ingest", "run", run.ID, "error", err)
		return
	}
	defer response.Body.Close()
	// A rejected ingest (401 after a token rotation, 5xx) must be loud: a
	// silently swallowed non-2xx leaves the run a zombie forever and the
	// sweep looking perfectly healthy — no warn, no event, eternal silence.
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 200))
		log.Warn("orphan sweep: journal ingest rejected", "run", run.ID, "status", response.StatusCode, "body", strings.TrimSpace(string(body)))
		return
	}
	_, _ = io.Copy(io.Discard, response.Body)
}

// clientSweeper is the liveness face the sweep needs — satisfied by
// temporalLiveness (the same Describe-based probe the operations listing
// uses, R1-wrapped with the RPC deadline).
type clientSweeper interface {
	ResolveRunOutcome(ctx context.Context, sourceID, project, runID string) (runOutcome, error)
}

var _ clientSweeper = (*temporalLiveness)(nil)
