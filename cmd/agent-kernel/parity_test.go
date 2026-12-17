package main

// Acceptance-тесты серверной семантики Canonical Interaction Contract
// (docs/canonical-interaction-contract.md, Этап 5 частично —
// docs/web-desktop-parity.md §7, §10). Прогоняются фильтром Этапа 5:
//
//	go test ./cmd/agent-kernel/ -run 'TestParity|TestContract' \
//	    -skip TestRetriedBackgroundActivityAttachesWithoutRerunning
//
// Покрываемые инварианты:
//   - идемпотентность и устаревание ответа HITL (повторный submit безопасен,
//     stale → типизированный отказ 409, состояние не перетирается);
//   - единые статусы Run/операции/решений (словарь, терминальность);
//   - continue/nudge: продолжение сигнализирует существующий Run и не создаёт
//     дубликатов; heal идемпотентен;
//   - cancel_turn не смешивается со stop_run (терминальность в модели журнала);
//   - дедупликация событий при повторной доставке (семантика журнала);
//   - восстановление событий после cursor: нет потерь и дублей.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/memory"
	"github.com/temporality-project/temporality/workspace"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
)

// ---------------------------------------------------------------------------
// Единые статусы Run/операций/решений
// ---------------------------------------------------------------------------

// TestContractRunAndOperationStatusVocabulary фиксирует единый словарь
// статусов, на который опираются оба клиента (словарь статусов — предмет
// паритетного раунда; до его выноса в shared истина живёт здесь):
//
//   - Run: running|completed|failed|cancelled — Temporal-состояния сводятся
//     к этому словарю (workflowStatusName), им же живут desktop-фолд статусов
//     (desktopRunStatuses) и guard'ы workspace (SettleRunStatus —
//     WHERE status IN ('started','running'); SettleRunCancelled — терминал
//     никогда не откатывается);
//   - терминальность Run — только run.completed|run.failed|run.cancelled;
//   - HITL-запрос: pending|decided|expired|cancelled, открыт — строго
//     pending/delivered;
//   - каждое закрывающее решение имеет событие протокола, defer — нет.
func TestContractRunAndOperationStatusVocabulary(t *testing.T) {
	// 1. Run-статусы: единый словарь для Web (GET /v1/agent/runs) и Desktop.
	for status, want := range map[enums.WorkflowExecutionStatus]string{
		enums.WORKFLOW_EXECUTION_STATUS_RUNNING:          "running",
		enums.WORKFLOW_EXECUTION_STATUS_COMPLETED:        "completed",
		enums.WORKFLOW_EXECUTION_STATUS_FAILED:           "failed",
		enums.WORKFLOW_EXECUTION_STATUS_TIMED_OUT:        "failed",
		enums.WORKFLOW_EXECUTION_STATUS_CANCELED:         "cancelled",
		enums.WORKFLOW_EXECUTION_STATUS_TERMINATED:       "cancelled",
		enums.WORKFLOW_EXECUTION_STATUS_CONTINUED_AS_NEW: "running",
	} {
		require.Equal(t, want, workflowStatusName(status), status.String())
	}

	// 2. Терминальность: отмена хода/операции/решения не закрывает Run.
	require.Equal(t,
		[]string{"run.completed", "run.failed", "run.cancelled"},
		observation.TerminalRunEventTypes)
	for _, eventType := range []string{
		"run.started", "turn.completed", "model.nudged", "tool.cancelled",
		"tool.failed", "execution.cancelled", "human.requested", "hitl.verdict.recorded",
	} {
		require.False(t, observation.IsTerminalRunEvent(eventType), eventType)
	}
	for _, eventType := range []string{"run.completed", "run.failed", "run.cancelled"} {
		require.True(t, observation.IsTerminalRunEvent(eventType), eventType)
	}

	// 3. Статусы HITL-запроса: отображение тотально и согласовано с open-набором.
	for _, status := range []string{
		workspace.HumanStatusPending, workspace.HumanStatusDelivered,
		workspace.HumanStatusAnswered, workspace.HumanStatusExpired,
		workspace.HumanStatusCancelled, workspace.HumanStatusRejected,
	} {
		state := desktopHitlState(status)
		require.Contains(t, []string{"pending", "decided", "expired", "cancelled"}, state, status)
		require.Equal(t, desktopHitlOpenStatuses[status], state == "pending",
			"open-набор и маппинг статусов должны совпадать: %s", status)
	}

	// 4. Решения: каждое закрывающее решение журналируется событием протокола;
	//    defer ничего не разрешает и события не имеет (§8.5).
	for decision := range desktopHitlDecisionKinds {
		if decision == "defer" {
			require.NotContains(t, desktopHitlEventTypes, decision)
			continue
		}
		require.Contains(t, desktopHitlEventTypes, decision, decision)
	}

	// 5. Решения о полномочиях управляют Mandate, остальные — инструкция Run.
	for decision := range desktopHitlPermissionKinds {
		require.Equal(t, PermManageMandate, desktopHitlDecisionPermission(decision), decision)
	}
	require.Equal(t, PermSendInstruction, desktopHitlDecisionPermission("approve"))
	require.Equal(t, PermSendInstruction, desktopHitlDecisionPermission("defer"))
}

// ---------------------------------------------------------------------------
// HITL: идемпотентность и устаревание
// ---------------------------------------------------------------------------

// TestParityHitlResubmitIsSafe: повторная отправка того же решения безопасна —
// типизированный отказ 409 ({"error": "…already…"}), ни один эффект не
// применяется второй раз (approval-сигнал, вердикт, аудит — ровно по одному).
func TestParityHitlResubmitIsSafe(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedHitl(t, store)
	server := newDesktopTestServer(t, store, "")
	hook := server.installApprovalHook()

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision",
		`{"decision":"approve","comment":"согласовано"}`)
	require.Equal(t, 200, status, body)

	// Повторный submit (retry после таймаута, второй клиент) — безопасен.
	for i := 0; i < 2; i++ {
		status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision",
			`{"decision":"approve","comment":"согласовано"}`)
		require.Equal(t, 409, status, body)
		var refusal map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &refusal), body)
		require.NotEmpty(t, refusal["error"], "отказ должен быть типизированным JSON")
		require.Contains(t, refusal["error"], "already", body)
	}

	// Эффекты — ровно один раз.
	require.Len(t, hook.all(), 1, "approval-сигнал не должен повторяться")
	verdicts := 0
	for _, eventType := range server.outbox.types() {
		if eventType == "hitl.verdict.recorded" {
			verdicts++
		}
	}
	require.Equal(t, 1, verdicts, "вердикт журналируется только при реальном переходе")
	require.Len(t, store.auditsBy(workspace.AuditHumanAnswered), 1)

	// Решение в строке — первое; повтор его не перетёр.
	row, err := store.GetHumanRequest(nil, "ask-1")
	require.NoError(t, err)
	require.Equal(t, workspace.HumanStatusAnswered, row.Status)
	require.Equal(t, "alice", row.AnsweredBy)
	var response map[string]any
	require.NoError(t, json.Unmarshal([]byte(row.Response), &response))
	require.Equal(t, "approve", response["decision"])
}

// TestParityHitlStaleDecisionIsTypedException: устаревший запрос (уже отвечен,
// отменён, истёк) не принимает ни одно решение — типизированный отказ 409,
// состояние не меняется; неизвестный запрос — 404.
func TestParityHitlStaleDecisionIsTypedException(t *testing.T) {
	store := newDesktopTestStore()
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	store.human["stale-answered"] = workspace.HumanRequest{
		ID: "stale-answered", RunID: "run-1", Status: workspace.HumanStatusAnswered,
		ResolvedUser: "alice", Response: `{"decision":"reject"}`, AnsweredBy: "bob",
		CreatedAt: base,
	}
	store.human["stale-cancelled"] = workspace.HumanRequest{
		ID: "stale-cancelled", RunID: "run-2", Status: workspace.HumanStatusCancelled,
		ResolvedUser: "alice", CreatedAt: base,
	}
	store.human["stale-expired"] = workspace.HumanRequest{
		ID: "stale-expired", RunID: "run-3", Status: workspace.HumanStatusExpired,
		ResolvedUser: "alice", CreatedAt: base,
	}
	server := newDesktopTestServer(t, store, "")
	hook := server.installApprovalHook()

	for _, id := range []string{"stale-answered", "stale-cancelled", "stale-expired"} {
		for _, decision := range []string{"approve", "reject", "defer"} {
			status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/"+id+"/decision",
				`{"decision":"`+decision+`"}`)
			require.Equal(t, 409, status, "%s/%s: %s", id, decision, body)
			var refusal map[string]any
			require.NoError(t, json.Unmarshal([]byte(body), &refusal), body)
			require.Contains(t, refusal["error"], "already", "%s/%s: %s", id, decision, body)
		}
	}

	// Состояния не изменились, эффектов нет.
	row, err := store.GetHumanRequest(nil, "stale-answered")
	require.NoError(t, err)
	require.Equal(t, `{"decision":"reject"}`, row.Response, "устаревший submit не перетирает решение")
	require.Equal(t, "bob", row.AnsweredBy)
	require.Empty(t, hook.all(), "устаревший submit не шлёт approval-сигнал")
	require.NotContains(t, server.outbox.types(), "hitl.verdict.recorded")

	// Неизвестный запрос — 404 (типизированный), не 500.
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/nope/decision", `{"decision":"approve"}`)
	require.Equal(t, 404, status, body)
}

// TestParityHitlCloseRaceRefusesSecondSubmit: строка закрылась конкурентным
// писателем между проверкой и записью — обработчик обязан ответить 409 и не
// применить чужое решение (guard !transitioned в serveHitlDecision).
func TestParityHitlCloseRaceRefusesSecondSubmit(t *testing.T) {
	base := newDesktopTestStore()
	desktopSeedHitl(t, base)
	store := &parityRaceStore{desktopTestStore: base, winner: `{"decision":"reject","comment":"другой оператор"}`}
	server := parityDesktopServer(t, store)
	hook := server.installApprovalHook()

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/hitl/ask-1/decision",
		`{"decision":"approve","comment":"опоздал"}`)
	require.Equal(t, 409, status, body)
	var refusal map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &refusal), body)
	require.Contains(t, refusal["error"], "already", body)

	// Победившее решение — от конкурентного писателя; опоздавший не перетёр.
	row, err := base.GetHumanRequest(nil, "ask-1")
	require.NoError(t, err)
	require.Equal(t, store.winner, row.Response)
	require.Equal(t, "bob", row.AnsweredBy)

	// Вердикт и аудит не дублируются проигравшим submit.
	require.NotContains(t, server.outbox.types(), "hitl.verdict.recorded")
	require.Empty(t, base.auditsBy(workspace.AuditHumanAnswered))
	require.Len(t, hook.all(), 1, "approval-сигнал шлётся до записи — клиент обязан откатить оптимизм по 409")
}

// ---------------------------------------------------------------------------
// continue/nudge: продолжение без дубликата Run
// ---------------------------------------------------------------------------

// TestParityNudgeContinuesWithoutNewRun: продолжение (retry зависшего хода) —
// сигнал СУЩЕСТВУЮЩЕМУ workflow; ни один Run не создаётся и не появляется в
// журнале. Повторное продолжение — снова только сигнал.
func TestParityNudgeContinuesWithoutNewRun(t *testing.T) {
	store := &parityNudgeStore{source: "journal-source", taskOf: map[string]string{"run-1": "task-1"}}
	journal := &parityNudgeJournal{}
	signaler := &parityNudgeSignaler{}
	server := parityNudgeServer(t, store, journal, signaler)

	status, body := parityNudgePost(t, server, "admintoken", "run-1", "?project=proj-a", `{"turn":2,"actor_id":"alice"}`)
	require.Equal(t, 202, status)
	require.Equal(t, true, body["accepted"])

	calls := signaler.all()
	require.Len(t, calls, 1)
	require.Equal(t, agent.WorkflowID("journal-source", "proj-a", "run-1"), calls[0].workflowID,
		"продолжение адресует workflow существующего Run, а не новый")
	require.Equal(t, agent.NudgeSignal, calls[0].signalName)
	require.Equal(t, 2, calls[0].turn)

	// Ни создание, ни терминальные события не пишутся.
	require.Empty(t, journal.all(), "continue_run не пишет событий журнала")
	require.Empty(t, store.settled, "continue_run не меняет статус Run")

	// Повторное продолжение идемпотентно по идентичности: снова один сигнал
	// тому же workflow, дубликатов Run нет.
	status, _ = parityNudgePost(t, server, "admintoken", "run-1", "?project=proj-a", `{"turn":2,"actor_id":"alice"}`)
	require.Equal(t, 202, status)
	require.Len(t, signaler.all(), 2)
	require.Empty(t, journal.all())
}

// TestParityContinueHealIsIdempotent: workflow исчез из оркестратора —
// продолжение лечит Run ровно один раз: детерминированный event_id
// (run-nudge/{run}/gone), статус settle-ится один раз, повтор коротко
// замыкается тем же структурированным ответом already_gone.
func TestParityContinueHealIsIdempotent(t *testing.T) {
	store := &parityNudgeStore{source: "journal-source", taskOf: map[string]string{"run-1": "task-1"}}
	journal := &parityNudgeJournal{}
	signaler := &parityNudgeSignaler{err: serviceerror.NewNotFound("workflow not found for ID: agent-run/deadbeef")}
	server := parityNudgeServer(t, store, journal, signaler)

	status, body := parityNudgePost(t, server, "admintoken", "run-1", "?project=proj-a", `{"turn":0}`)
	require.Equal(t, 200, status)
	require.Equal(t, "run-1", body["run_id"])
	require.Equal(t, "already_gone", body["status"])

	events := journal.all()
	require.Len(t, events, 1)
	require.Equal(t, "run.cancelled", events[0].Type, "лечится терминальным событием Run, не переоткрытием")
	require.Equal(t, "run-nudge/run-1/gone", events[0].EventID,
		"детерминированный event_id: повтор дедуплицируется журналом по (source_id, event_id)")
	require.Equal(t, "task-1", events[0].Context.Task)
	require.Equal(t, []string{"run-1"}, store.settled)

	// Повтор: тот же ответ, без второго терминального события и settle.
	store.mu.Lock()
	store.terminal = map[string]string{"run-1": "cancelled"}
	store.mu.Unlock()

	status, body = parityNudgePost(t, server, "admintoken", "run-1", "?project=proj-a", `{"turn":0}`)
	require.Equal(t, 200, status)
	require.Equal(t, "already_gone", body["status"])
	require.Len(t, journal.all(), 1, "терминальное событие не пишется дважды")
	require.Equal(t, []string{"run-1"}, store.settled, "терминальный статус не откатывается и не settle-ится повторно")
}

// ---------------------------------------------------------------------------
// cancel_turn ≠ stop_run
// ---------------------------------------------------------------------------

// TestParityCancelTurnIsNotRunStop: отмена текущего хода/операции не закрывает
// Run (терминальны только run.completed|run.failed|run.cancelled) — модель
// журнала, которой пользуются оба клиента. Stop Run закрывает ровно свой Run.
func TestParityCancelTurnIsNotRunStop(t *testing.T) {
	store := memory.New()
	ctx := context.Background()
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	require.NoError(t, store.AppendObservationBatch(ctx, []observation.Event{
		parityJournalEvent("e1", "run.started", "run-1", base),
		parityJournalEvent("e2", "turn.completed", "run-1", base.Add(time.Second)),
		parityJournalEvent("e3", "tool.cancelled", "run-1", base.Add(2*time.Second)),
		parityJournalEvent("e4", "run.started", "run-2", base.Add(3*time.Second)),
	}))

	// Оба Run живы: отмены хода/операции их не закрыли.
	running := listedRunIDs(t, store)
	require.Equal(t, []string{"run-1", "run-2"}, running)

	// Stop Run (cancel_turn так не делает) — терминальное событие.
	addedRun, err := store.AppendObservation(ctx,
		parityJournalEvent("e5", "run.cancelled", "run-1", base.Add(4*time.Second)))
	require.NoError(t, err)
	require.True(t, addedRun)
	running = listedRunIDs(t, store)
	require.Equal(t, []string{"run-2"}, running, "остановлен только run-1; run-2 не затронут")

	// Контракт терминальности.
	require.True(t, observation.IsTerminalRunEvent("run.cancelled"))
	require.False(t, observation.IsTerminalRunEvent("turn.completed"))
	require.False(t, observation.IsTerminalRunEvent("tool.cancelled"))
}

// ---------------------------------------------------------------------------
// Дедупликация и восстановление событий
// ---------------------------------------------------------------------------

// TestParityJournalRedeliveryIsDeduplicated: повторная доставка события в
// журнал (retry пайплайна, дубль из WS-шины) безопасна — дедуп по
// (source_id, event_id); повтор с другими фактами — типизированный ErrConflict.
func TestParityJournalRedeliveryIsDeduplicated(t *testing.T) {
	store := memory.New()
	ctx := context.Background()
	base := time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC)
	event := parityJournalEvent("dup-1", "run.started", "run-1", base)

	added, err := store.AppendObservation(ctx, event)
	require.NoError(t, err)
	require.True(t, added)

	// Повторная доставка того же события (включая другой ReceivedAt у
	// ретрая) — идемпотентный no-op.
	retry := event
	retry.ReceivedAt = base.Add(time.Minute)
	added, err = store.AppendObservation(ctx, retry)
	require.NoError(t, err)
	require.False(t, added, "повторная доставка не создаёт дубликат")

	// Батч с дублем внутри — тоже без дубликатов.
	require.NoError(t, store.AppendObservationBatch(ctx, []observation.Event{event, event}))
	page, err := store.ListObservationPage(ctx, observation.Filter{Limit: 10}, "")
	require.NoError(t, err)
	require.Len(t, page.Events, 1, "журнал хранит ровно одну копию события")

	// Тот же (source_id, event_id) с другими фактами — типизированный конфликт,
	// а не тихая перезапись.
	mutated := event
	mutated.Type = "run.failed"
	_, err = store.AppendObservation(ctx, mutated)
	require.ErrorIs(t, err, observation.ErrConflict)
}

// TestParityEventRecoveryAfterCursorIsLossless: догон по цепочке курсоров и
// resume после известной позиции не теряют и не дублируют события; tie
// (одинаковые occurred_at/received_at) разрешается детерминированно.
func TestParityEventRecoveryAfterCursorIsLossless(t *testing.T) {
	store := memory.New()
	ctx := context.Background()
	base := time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)

	events := []observation.Event{
		parityJournalEvent("e1", "run.started", "run-1", base),
		parityJournalEvent("e2", "turn.completed", "run-1", base.Add(time.Minute)),
		parityJournalEvent("e3", "tool.started", "run-1", base.Add(2*time.Minute)),
		// e4 — тот же момент времени, что e3 (tie-break по (source_id, event_id)).
		parityJournalEvent("e4", "tool.completed", "run-1", base.Add(2*time.Minute)),
		parityJournalEvent("e5", "turn.completed", "run-1", base.Add(3*time.Minute)),
		parityJournalEvent("e6", "run.completed", "run-1", base.Add(4*time.Minute)),
	}
	require.NoError(t, store.AppendObservationBatch(ctx, events))

	// Полный догон страницами по NextCursor: каждый ровно один раз, по порядку.
	var walked []string
	cursor := ""
	for pages := 0; pages < 10; pages++ {
		page, err := store.ListObservationPage(ctx, observation.Filter{Limit: 2}, cursor)
		require.NoError(t, err)
		for _, event := range page.Events {
			walked = append(walked, event.EventID)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	require.Equal(t, []string{"e1", "e2", "e3", "e4", "e5", "e6"}, walked,
		"догон по курсорам: без потерь и дублей")

	// Resume после e3 (клиент видел события до него): строго после — e4..e6,
	// включая tie-соседа e4.
	resumeFrom := observation.EncodeCursor(events[2])
	var resumed []string
	cursor = resumeFrom
	for pages := 0; pages < 10; pages++ {
		page, err := store.ListObservationPage(ctx, observation.Filter{Limit: 2}, cursor)
		require.NoError(t, err)
		for _, event := range page.Events {
			resumed = append(resumed, event.EventID)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	require.Equal(t, []string{"e4", "e5", "e6"}, resumed, "resume строго после курсора")

	// Повтор того же resume детерминирован (повторная доставка безопасна —
	// дедуп по устойчивому event_id на клиенте).
	var again []string
	cursor = resumeFrom
	for pages := 0; pages < 10; pages++ {
		page, err := store.ListObservationPage(ctx, observation.Filter{Limit: 2}, cursor)
		require.NoError(t, err)
		for _, event := range page.Events {
			again = append(again, event.EventID)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	require.Equal(t, resumed, again, "resume идемпотентен")

	// Resume после последнего события — пусто (ничего не «добирается» дважды).
	page, err := store.ListObservationPage(ctx, observation.Filter{Limit: 10}, observation.EncodeCursor(events[5]))
	require.NoError(t, err)
	require.Empty(t, page.Events)
	require.Empty(t, page.NextCursor)
}

// TestParityWSResumeDeliversMissedEventsExactlyOnce: WS-восстановление Desktop
// (hello/resume c from_cursor) доставляет пропущенные события ровно один раз
// за resume, по порядку, без потерь; повторный resume детерминирован и
// доставляет те же устойчивые event_id (дедупликация — на клиенте).
func TestParityWSResumeDeliversMissedEventsExactlyOnce(t *testing.T) {
	store := newFakeDesktopEventStore()
	base := time.Now().UTC().Add(-time.Hour)
	ids := []string{"e1", "e2", "e3", "e4", "e5"}
	for i, id := range ids {
		store.addEvent(testJournalEvent(id, "task.updated", "", "", "alice", base.Add(time.Duration(i)*time.Minute)))
	}

	server := newDesktopEventsServer(t, store, "alicetoken:alice:reader:*")
	conn := dialDesktopEvents(t, server, "alicetoken")
	helloDesktop(t, conn, desktopProtocolVersion, "")
	sendDesktopMessage(t, conn, "subscribe", map[string]any{"topics": []string{"personal"}})
	readDesktopMessage(t, conn) // subscribed

	// Клиент держал курсор на e2 и потерял соединение.
	fromCursor := observation.EncodeCursor(store.journal[1])

	sendDesktopMessage(t, conn, "resume", map[string]any{"from_cursor": fromCursor})
	delivered := collectDesktopEventIDs(t, conn, "e5")
	require.Equal(t, []string{"e3", "e4", "e5"}, delivered, "пропущенные события — без потерь и дублей")

	// Повторный resume с той же позиции: те же события и те же event_id —
	// повторная доставка безопасна (дедуп по event_id).
	sendDesktopMessage(t, conn, "resume", map[string]any{"from_cursor": fromCursor})
	replayed := collectDesktopEventIDs(t, conn, "e5")
	require.Equal(t, delivered, replayed, "повторный resume детерминирован")
}

// listedRunIDs — раны, ещё видимые виртуальным фильтром state=running
// (run.started без терминального близнеца).
func listedRunIDs(t *testing.T, store *memory.Store) []string {
	t.Helper()
	events, err := store.ListObservations(context.Background(), observation.Filter{State: "running", Limit: 50})
	require.NoError(t, err)
	out := []string{}
	for _, event := range events {
		out = append(out, event.Context.Run)
	}
	return out
}
