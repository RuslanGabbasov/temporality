package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

const (
	// runJournalOutcomeTypes narrows outcome-recovery reads to terminal run
	// events and agent.summary so long runs with hundreds of tool events still
	// resolve in a single page instead of truncating before run.completed.
	runJournalOutcomeTypes = "run.completed,run.failed,run.cancelled,agent.summary"
	runJournalPageLimit    = 500
	runJournalMaxPages     = 20
)

type runStateStore interface {
	UpdateRunStatus(ctx context.Context, id, status, answer string, turns int, runErr string) error
}

// newRunJournalFetcher returns the single-page oldest-first journal reader
// used by channel progress announcers.
func newRunJournalFetcher(baseURL string, httpClient *http.Client, bearer func() string) func(ctx context.Context, runID string) ([]observation.Event, error) {
	return func(ctx context.Context, runID string) ([]observation.Event, error) {
		return fetchRunJournalEvents(ctx, httpClient, baseURL, bearer, runID, "", 1)
	}
}

// fetchRunJournalOutcome reads terminal events and agent.summary pages for one
// run oldest-first, following next_cursor up to runJournalMaxPages pages.
func fetchRunJournalOutcome(ctx context.Context, httpClient *http.Client, baseURL string, bearer func() string, runID string) ([]observation.Event, error) {
	return fetchRunJournalEvents(ctx, httpClient, baseURL, bearer, runID, runJournalOutcomeTypes, runJournalMaxPages)
}

func fetchRunJournalEvents(
	ctx context.Context,
	httpClient *http.Client,
	baseURL string,
	bearer func() string,
	runID string,
	types string,
	maxPages int,
) ([]observation.Event, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return nil, errors.New("journal base URL is empty")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	if maxPages <= 0 {
		maxPages = 1
	}
	var all []observation.Event
	cursor := ""
	seenCursors := map[string]struct{}{"": {}}
	for pageIdx := 0; pageIdx < maxPages; pageIdx++ {
		params := url.Values{
			"run":   {runID},
			"order": {"asc"},
			"limit": {strconv.Itoa(runJournalPageLimit)},
		}
		if types != "" {
			params.Set("types", types)
		}
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet,
			base+"/v1/observations/events?"+params.Encode(), nil)
		if err != nil {
			return nil, err
		}
		if bearer != nil {
			if token := strings.TrimSpace(bearer()); token != "" {
				request.Header.Set("Authorization", "Bearer "+token)
			}
		}
		response, err := httpClient.Do(request)
		if err != nil {
			return nil, err
		}
		if response.StatusCode != http.StatusOK {
			_ = response.Body.Close()
			return nil, fmt.Errorf("journal events returned HTTP %d", response.StatusCode)
		}
		var page struct {
			Events     []observation.Event `json:"events"`
			NextCursor string              `json:"next_cursor"`
		}
		decodeErr := json.NewDecoder(response.Body).Decode(&page)
		_ = response.Body.Close()
		if decodeErr != nil {
			return nil, decodeErr
		}
		all = append(all, page.Events...)
		nextCursor := strings.TrimSpace(page.NextCursor)
		if nextCursor == "" || len(page.Events) == 0 {
			break
		}
		if _, seen := seenCursors[nextCursor]; seen {
			break
		}
		seenCursors[nextCursor] = struct{}{}
		cursor = nextCursor
	}
	return all, nil
}

// shouldRecoverRunFromJournal reports whether a stored run row without a live
// Temporal workflow execution needs journal recovery (stuck live, completed
// without an answer, or failed without an error reason).
func shouldRecoverRunFromJournal(status, answer, runErr string) bool {
	if liveRunStatus(status) {
		return true
	}
	if status == "completed" && strings.TrimSpace(answer) == "" {
		return true
	}
	if status == "failed" && strings.TrimSpace(runErr) == "" {
		return true
	}
	return false
}

// resolveMissingWorkflowRun recovers a run whose Temporal workflow execution is
// gone or unreachable (non-deadline error) when the stored row is still live or
// missing its outcome details and the journal holds a terminal event.
func resolveMissingWorkflowRun(
	ctx context.Context,
	store runStateStore,
	journalOutcome func(context.Context, string) ([]observation.Event, error),
	run workspace.Run,
) workspace.Run {
	if journalOutcome == nil || !shouldRecoverRunFromJournal(run.Status, run.Answer, run.Error) {
		return run
	}
	if journalRunOutcome(ctx, journalOutcome, store, run.ID, run.Answer, &run) {
		return run
	}
	return run
}

// resolveCompletedWorkflowRun merges a closed Temporal workflow's RunResult
// into the stored run row. An empty RunResult signals a Temporal read desync:
// recover from the journal first, and never wipe an already stored answer or
// turn count when the journal cannot help.
func resolveCompletedWorkflowRun(
	ctx context.Context,
	store runStateStore,
	journalOutcome func(context.Context, string) ([]observation.Event, error),
	run workspace.Run,
	result agent.RunResult,
) workspace.Run {
	storedStatus := run.Status
	storedAnswer := run.Answer
	storedTurns := run.Turns
	if result == (agent.RunResult{}) {
		if journalOutcome != nil && journalRunOutcome(ctx, journalOutcome, store, run.ID, storedAnswer, &run) {
			return run
		}
		if liveRunStatus(storedStatus) {
			run.Status = "completed"
			_ = store.UpdateRunStatus(ctx, run.ID, run.Status, storedAnswer, storedTurns, run.Error)
		}
		return run
	}
	if result.Status != "" {
		run.Status = result.Status
	} else {
		run.Status = "completed"
	}
	if result.Turns > 0 || storedTurns == 0 {
		run.Turns = result.Turns
	} else {
		run.Turns = storedTurns
	}
	if strings.TrimSpace(result.Answer) != "" || strings.TrimSpace(storedAnswer) == "" {
		run.Answer = result.Answer
	} else {
		run.Answer = storedAnswer
	}
	run.Error = ""
	_ = store.UpdateRunStatus(ctx, run.ID, run.Status, run.Answer, run.Turns, "")
	return run
}
