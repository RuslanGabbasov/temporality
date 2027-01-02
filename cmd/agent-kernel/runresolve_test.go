package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

func TestResolveCompletedWorkflowRun(t *testing.T) {
	ctx := context.Background()

	t.Run("empty RunResult preserves stored answer and turns when journal is unavailable", func(t *testing.T) {
		store := &journalOutcomeStore{}
		fetch := func(context.Context, string) ([]observation.Event, error) {
			return nil, errors.New("journal events returned HTTP 503")
		}
		// Строка уже терминальная с ответом: не затираем и не перезаписываем БД.
		settled := workspace.Run{ID: "r-settled", Status: "turn_limit", Answer: "Полный отчёт", Turns: 9}
		got := resolveCompletedWorkflowRun(ctx, store, fetch, settled, agent.RunResult{})
		require.Equal(t, 0, store.updated)
		require.Equal(t, "turn_limit", got.Status)
		require.Equal(t, "Полный отчёт", got.Answer)
		require.Equal(t, 9, got.Turns)

		// Строка была live ("started"), но уже хранила ответ и ходы:
		// переводим статус в completed, сохраняя ответ и ходы.
		live := workspace.Run{ID: "r-live", Status: "started", Answer: "Сохранённый ответ", Turns: 5}
		gotLive := resolveCompletedWorkflowRun(ctx, store, fetch, live, agent.RunResult{})
		require.Equal(t, 1, store.updated)
		require.Equal(t, "completed", store.status)
		require.Equal(t, "Сохранённый ответ", store.answer)
		require.Equal(t, 5, store.turns)
		require.Equal(t, "completed", gotLive.Status)
		require.Equal(t, "Сохранённый ответ", gotLive.Answer)
		require.Equal(t, 5, gotLive.Turns)
	})

	t.Run("empty RunResult recovers honest status and answer from journal", func(t *testing.T) {
		events := []observation.Event{
			journalRunEvent("run.completed", map[string]any{"status": "turn_limit", "turns": float64(9)}),
			journalRunEvent("agent.summary", map[string]any{"answer": "Итог из журнала"}),
		}
		store := &journalOutcomeStore{}
		run := workspace.Run{ID: "r-empty", Status: "started"}
		got := resolveCompletedWorkflowRun(ctx, store, journalEventsFetcher(events), run, agent.RunResult{})
		require.Equal(t, 1, store.updated)
		require.Equal(t, "turn_limit", got.Status)
		require.Equal(t, 9, got.Turns)
		require.Equal(t, "Итог из журнала", got.Answer)
		require.Equal(t, "turn_limit", store.status)
		require.Equal(t, "Итог из журнала", store.answer)
	})

	t.Run("non-empty RunResult persists status, answer and turns", func(t *testing.T) {
		store := &journalOutcomeStore{}
		run := workspace.Run{ID: "r-ok", Status: "started"}
		got := resolveCompletedWorkflowRun(ctx, store, nil, run, agent.RunResult{
			Status: "completed",
			Answer: "Готовый результат",
			Turns:  4,
		})
		require.Equal(t, 1, store.updated)
		require.Equal(t, "completed", got.Status)
		require.Equal(t, "Готовый результат", got.Answer)
		require.Equal(t, 4, got.Turns)
		require.Empty(t, store.runErr)
	})

	t.Run("partial RunResult keeps stored answer and turns if missing from Temporal", func(t *testing.T) {
		store := &journalOutcomeStore{}
		run := workspace.Run{ID: "r-partial", Status: "started", Answer: "Прежний ответ", Turns: 6}
		got := resolveCompletedWorkflowRun(ctx, store, nil, run, agent.RunResult{
			Status: "turn_limit",
		})
		require.Equal(t, 1, store.updated)
		require.Equal(t, "turn_limit", got.Status)
		require.Equal(t, "Прежний ответ", got.Answer)
		require.Equal(t, 6, got.Turns)

		// Пустой Status при непустом Answer получает "completed".
		runNoStatus := workspace.Run{ID: "r-nostatus", Status: "started"}
		gotNoStatus := resolveCompletedWorkflowRun(ctx, store, nil, runNoStatus, agent.RunResult{
			Answer: "Ответ без статуса",
			Turns:  2,
		})
		require.Equal(t, "completed", gotNoStatus.Status)
		require.Equal(t, "Ответ без статуса", gotNoStatus.Answer)
		require.Equal(t, 2, gotNoStatus.Turns)
	})
}

func TestResolveMissingWorkflowRun(t *testing.T) {
	ctx := context.Background()
	events := []observation.Event{
		journalRunEvent("run.completed", map[string]any{"status": "turn_limit", "turns": float64(9)}),
		journalRunEvent("agent.summary", map[string]any{"answer": "Восстановленный отчёт"}),
	}

	t.Run("recovers stuck started row when workflow is gone", func(t *testing.T) {
		store := &journalOutcomeStore{}
		got := resolveMissingWorkflowRun(ctx, store, journalEventsFetcher(events), workspace.Run{
			ID: "r-stuck", Status: "started",
		})
		require.Equal(t, 1, store.updated)
		require.Equal(t, "turn_limit", got.Status)
		require.Equal(t, 9, got.Turns)
		require.Equal(t, "Восстановленный отчёт", got.Answer)
	})

	t.Run("recovers completed row with empty answer", func(t *testing.T) {
		store := &journalOutcomeStore{}
		got := resolveMissingWorkflowRun(ctx, store, journalEventsFetcher(events), workspace.Run{
			ID: "r-blank", Status: "completed", Answer: "",
		})
		require.Equal(t, 1, store.updated)
		require.Equal(t, "turn_limit", got.Status)
		require.Equal(t, "Восстановленный отчёт", got.Answer)
	})

	t.Run("recovers failed row with empty error", func(t *testing.T) {
		failEvents := []observation.Event{
			journalRunEvent("run.failed", map[string]any{"turns": float64(2), "error_type": "empty_final_answer"}),
		}
		store := &journalOutcomeStore{}
		got := resolveMissingWorkflowRun(ctx, store, journalEventsFetcher(failEvents), workspace.Run{
			ID: "r-noerr", Status: "failed",
		})
		require.Equal(t, 1, store.updated)
		require.Equal(t, "failed", got.Status)
		require.Equal(t, "empty_final_answer", got.Error)
	})

	t.Run("skips journal lookup when row is already populated or cancelled", func(t *testing.T) {
		called := 0
		fetch := func(context.Context, string) ([]observation.Event, error) {
			called++
			return events, nil
		}
		store := &journalOutcomeStore{}

		done := resolveMissingWorkflowRun(ctx, store, fetch, workspace.Run{
			ID: "r-done", Status: "completed", Answer: "Уже есть",
		})
		require.Equal(t, "Уже есть", done.Answer)

		cancelled := resolveMissingWorkflowRun(ctx, store, fetch, workspace.Run{
			ID: "r-cancel", Status: "cancelled",
		})
		require.Equal(t, "cancelled", cancelled.Status)
		require.Equal(t, 0, called, "populated or cancelled rows must not query the journal")
		require.Equal(t, 0, store.updated)
	})

	t.Run("leaves row untouched when journal is unavailable or has no terminal event", func(t *testing.T) {
		store := &journalOutcomeStore{}
		fetch := func(context.Context, string) ([]observation.Event, error) {
			return nil, errors.New("HTTP 503")
		}
		got := resolveMissingWorkflowRun(ctx, store, fetch, workspace.Run{ID: "r-live", Status: "started"})
		require.Equal(t, "started", got.Status)
		require.Equal(t, 0, store.updated)

		gotNil := resolveMissingWorkflowRun(ctx, store, nil, workspace.Run{ID: "r-live", Status: "started"})
		require.Equal(t, "started", gotNil.Status)
		require.Equal(t, 0, store.updated)
	})
}

func TestFetchRunJournalEventsPaginationAndAuth(t *testing.T) {
	ctx := context.Background()

	t.Run("empty base URL fails without HTTP call", func(t *testing.T) {
		_, err := fetchRunJournalEvents(ctx, http.DefaultClient, "   ", nil, "run-1", runJournalOutcomeTypes, 5)
		require.Error(t, err)
	})

	t.Run("paginates across next_cursor with types, order=asc, trimmed slash and live bearer", func(t *testing.T) {
		var (
			mu      sync.Mutex
			queries []string
			tokens  []string
		)
		token := "tok-v1"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			queries = append(queries, r.URL.RequestURI())
			tokens = append(tokens, r.Header.Get("Authorization"))
			currentToken := token
			mu.Unlock()
			require.Equal(t, "/v1/observations/events", r.URL.Path)
			require.Equal(t, "run-big", r.URL.Query().Get("run"))
			require.Equal(t, "asc", r.URL.Query().Get("order"))
			require.Equal(t, "500", r.URL.Query().Get("limit"))
			require.Equal(t, runJournalOutcomeTypes, r.URL.Query().Get("types"))
			require.Equal(t, "Bearer "+currentToken, r.Header.Get("Authorization"))

			switch r.URL.Query().Get("cursor") {
			case "":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"events": []observation.Event{
						journalRunEvent("tool.called", map[string]any{"n": 1}),
						journalRunEvent("tool.called", map[string]any{"n": 2}),
					},
					"count":       2,
					"next_cursor": "cur-2",
				})
			case "cur-2":
				// Ротация токена между страницами: должен подтянуться свежий bearer.
				mu.Lock()
				token = "tok-v2"
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"events": []observation.Event{
						journalRunEvent("run.completed", map[string]any{"status": "turn_limit", "turns": float64(12)}),
					},
					"count":       1,
					"next_cursor": "cur-3",
				})
			case "cur-3":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"events": []observation.Event{
						journalRunEvent("agent.summary", map[string]any{"answer": "Финальный отчёт"}),
					},
					"count":       1,
					"next_cursor": "",
				})
			default:
				t.Fatalf("unexpected cursor %q", r.URL.Query().Get("cursor"))
			}
		}))
		defer srv.Close()

		events, err := fetchRunJournalOutcome(ctx, srv.Client(), srv.URL+"/", func() string { return token }, "run-big")
		require.NoError(t, err)
		require.Len(t, events, 4)
		require.Equal(t, "tool.called", events[0].Type)
		require.Equal(t, "agent.summary", events[3].Type)
		require.Equal(t, []string{"Bearer tok-v1", "Bearer tok-v1", "Bearer tok-v2"}, tokens)
		require.Len(t, queries, 3)

		// journalRunOutcome успешно восстанавливает итог по многостраничному ответу.
		store := &journalOutcomeStore{}
		run := &workspace.Run{ID: "run-big"}
		require.True(t, journalRunOutcome(ctx, func(c context.Context, id string) ([]observation.Event, error) {
			return events, nil
		}, store, "run-big", "", run))
		require.Equal(t, "turn_limit", run.Status)
		require.Equal(t, 12, run.Turns)
		require.Equal(t, "Финальный отчёт", run.Answer)
	})

	t.Run("guards against repeating cursor, empty page with cursor, and maxPages cap", func(t *testing.T) {
		loopCalls := 0
		srvLoop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			loopCalls++
			require.Empty(t, r.Header.Get("Authorization"), "empty bearer must omit Authorization header")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"events":      []observation.Event{journalRunEvent("tool.called", nil)},
				"count":       1,
				"next_cursor": "same-cursor",
			})
		}))
		defer srvLoop.Close()

		// Первый запрос получает "same-cursor", второй — снова "same-cursor" и останавливается.
		events, err := fetchRunJournalEvents(ctx, srvLoop.Client(), srvLoop.URL, func() string { return "" }, "run-loop", "", 10)
		require.NoError(t, err)
		require.Len(t, events, 2)
		require.Equal(t, 2, loopCalls, "repeating cursor must stop pagination")

		// Цикл курсоров A -> B -> A так же останавливается без зацикливания.
		cycleCalls := 0
		srvCycle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cycleCalls++
			next := "cur-A"
			switch r.URL.Query().Get("cursor") {
			case "cur-A":
				next = "cur-B"
			case "cur-B":
				next = "cur-A"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"events":      []observation.Event{journalRunEvent("tool.called", nil)},
				"count":       1,
				"next_cursor": next,
			})
		}))
		defer srvCycle.Close()

		events, err = fetchRunJournalEvents(ctx, srvCycle.Client(), srvCycle.URL, nil, "run-cycle", "", 10)
		require.NoError(t, err)
		require.Len(t, events, 3)
		require.Equal(t, 3, cycleCalls, "cyclic cursors must stop once a previously seen cursor repeats")

		// Пустая страница с непустым курсором останавливает цикл.
		emptyCalls := 0
		srvEmpty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			emptyCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"events":      []observation.Event{},
				"count":       0,
				"next_cursor": "ghost-cursor",
			})
		}))
		defer srvEmpty.Close()

		events, err = fetchRunJournalEvents(ctx, srvEmpty.Client(), srvEmpty.URL, nil, "run-empty", "", 5)
		require.NoError(t, err)
		require.Empty(t, events)
		require.Equal(t, 1, emptyCalls)

		// Ограничение maxPages останавливает бесконечный перебор уникальных курсоров.
		pageNum := 0
		srvInfinite := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			pageNum++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"events":      []observation.Event{journalRunEvent("tool.called", map[string]any{"p": pageNum})},
				"count":       1,
				"next_cursor": "cur-" + string(rune('a'+pageNum)),
			})
		}))
		defer srvInfinite.Close()

		events, err = fetchRunJournalEvents(ctx, srvInfinite.Client(), srvInfinite.URL, nil, "run-many", "", 3)
		require.NoError(t, err)
		require.Len(t, events, 3)
		require.Equal(t, 3, pageNum)
	})

	t.Run("HTTP error on later page returns error instead of truncated events", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("cursor") == "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"events":      []observation.Event{journalRunEvent("tool.called", nil)},
					"count":       1,
					"next_cursor": "cur-2",
				})
				return
			}
			http.Error(w, "boom", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		_, err := fetchRunJournalOutcome(ctx, srv.Client(), srv.URL, nil, "run-err")
		require.ErrorContains(t, err, "HTTP 503")
	})

	t.Run("newRunJournalFetcher reads single page without types filter", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "run-prog", r.URL.Query().Get("run"))
			require.Equal(t, "asc", r.URL.Query().Get("order"))
			require.Equal(t, "500", r.URL.Query().Get("limit"))
			require.Empty(t, r.URL.Query().Get("types"))
			require.Equal(t, "Bearer prog-tok", r.Header.Get("Authorization"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"events":      []observation.Event{journalRunEvent("tool.called", nil)},
				"count":       1,
				"next_cursor": "more",
			})
		}))
		defer srv.Close()

		fetch := newRunJournalFetcher(srv.URL+"/", srv.Client(), func() string { return "prog-tok" })
		events, err := fetch(ctx, "run-prog")
		require.NoError(t, err)
		require.Len(t, events, 1)
	})
}
