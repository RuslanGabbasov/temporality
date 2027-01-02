package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/presentation"
	"github.com/temporality-project/temporality/workspace"
)

// conversationTurnStore is the surface the runtime-first channel dispatch
// needs from the workspace store: the turn lifecycle plus the outbox write.
// The production *workspace.Store satisfies it wholesale; narrow test fakes
// opt out and keep the legacy intake path.
type conversationTurnStore interface {
	TryAcquireConversationTurn(context.Context, string, int64) (func(), bool, error)
	GetConversation(context.Context, string) (workspace.Conversation, error)
	GetAgent(context.Context, string) (workspace.Agent, error)
	ConversationTransportSource(context.Context, string) (string, string, error)
	ListConversationMessages(context.Context, string, int64, int) ([]workspace.ConversationMessage, error)
	AppendConversationMessage(context.Context, *workspace.ConversationMessage) (workspace.ConversationMessage, bool, error)
	AppendConversationMessageWithOutbox(context.Context, *workspace.ConversationMessage, *workspace.ConversationOutboxEvent) (workspace.ConversationMessage, bool, error)
	SetConversationMessageStatus(context.Context, string, string) error
	LinkConversationTask(context.Context, string, string, string, string, string, string) error
	FinishMatrixConversationTask(context.Context, string, string, string, string) error
	FindConversationTaskByRunID(context.Context, string) (workspace.ConversationTask, error)
	ListConversationTasks(context.Context, string) ([]workspace.ConversationTask, error)
	AttachConversationLead(context.Context, string, string, string) error
}

// workspaceConversationChannel is the transport of web conversations: they
// have no channel driver — a run answer «delivered» there is the record
// itself (the task_result message and the settled task link).
const workspaceConversationChannel = "workspace"

// isWorkspaceConversationChannel reports whether channel names an in-process
// conversation transport without an external channel driver (web/desktop
// talks). External drivers (matrix, telegram, slack, …) still go through
// lookup so a temporarily offline driver keeps its retry backlog.
func isWorkspaceConversationChannel(channel string) bool {
	switch strings.TrimSpace(channel) {
	case "", workspaceConversationChannel, "desktop", "workspace_chat":
		return true
	default:
		return false
	}
}

// runLimitReasonRU returns a short Russian description for a run terminal
// status caused by hitting a runtime budget cap.
func runLimitReasonRU(status string) string {
	switch status {
	case "turn_limit":
		return "лимиту ходов (turn_limit)"
	case "time_limit":
		return "лимиту времени (time_limit)"
	case "token_limit":
		return "лимиту токенов (token_limit)"
	case "budget_limit":
		return "лимиту бюджета (budget_limit)"
	default:
		return ""
	}
}

// runAnswerPayload carries an outbox run_answer event: the durable promise to
// deliver one agent run's final answer to the chat it was requested from.
type runAnswerPayload struct {
	RunID          string                      `json:"run_id"`
	Project        string                      `json:"project,omitempty"`
	Channel        string                      `json:"channel"`
	Address        string                      `json:"address"`
	InboundRowID   string                      `json:"inbound_row_id,omitempty"`
	MarkAnswered   bool                        `json:"mark_answered,omitempty"`
	ConversationID string                      `json:"conversation_id,omitempty"`
	MatrixReply    *conversationMessagePayload `json:"matrix_reply,omitempty"`
}

// conversationMessagePayload carries an outbox conversation_message event:
// one lead-agent direct turn answer for the transport chat of the talk.
type conversationMessagePayload struct {
	HumanRequestID      string              `json:"human_request_id,omitempty"`
	ApprovalHash        string              `json:"approval_hash,omitempty"`
	File                *agent.OutboundFile `json:"file,omitempty"`
	Text                string              `json:"text"`
	Channel             string              `json:"channel"`
	Address             string              `json:"address"`
	Thread              string              `json:"thread,omitempty"`
	SourceMessageID     string              `json:"source_message_id,omitempty"`
	MatrixBotID         string              `json:"matrix_bot_id,omitempty"`
	MatrixOwnerID       string              `json:"matrix_owner_id,omitempty"`
	MatrixSender        string              `json:"matrix_sender,omitempty"`
	MatrixTransactionID string              `json:"matrix_transaction_id,omitempty"`
	// Notice marks a one-way notify_human delivery: no answer is expected,
	// but the delivery receipt must register the thread as a conversation so
	// replies in it resolve instead of bouncing as unknown.
	Notice        bool   `json:"notice,omitempty"`
	NoticeProject string `json:"notice_project,omitempty"`
	NoticeAgentID string `json:"notice_agent_id,omitempty"`
	NoticeRunID   string `json:"notice_run_id,omitempty"`
}

// noticeConversationStore is the delivery-side surface for a one-way notice:
// the Matrix receipt must resolve-or-create the talk, stamp the lead voice
// and pin the receipt message, so a later reply in the thread resolves like
// any registered conversation.
type noticeConversationStore interface {
	GetConversation(context.Context, string) (workspace.Conversation, error)
	CreateConversation(context.Context, *workspace.Conversation) error
	AppendConversationMessage(context.Context, *workspace.ConversationMessage) (workspace.ConversationMessage, bool, error)
	AttachConversationLead(context.Context, string, string, string) error
	FindConversationTaskByRunID(context.Context, string) (workspace.ConversationTask, error)
	LinkConversationTask(context.Context, string, string, string, string, string, string) error
}

// conversationRunResultStore is the narrow surface that lands a finished run
// inside its conversation (recordConversationRunResult): settle the task link
// and append the idempotent task_result message. GetConversation достаёт
// полную строку разговора — владелец и метаданные потока десктопа нужны
// оповещению открытого диалога. The production *workspace.Store satisfies it
// wholesale — and so do the §11.3 task-detail readers, which use the same
// surface to self-heal a link stuck non-terminal over a finished run.
type conversationRunResultStore interface {
	GetConversation(context.Context, string) (workspace.Conversation, error)
	AttachConversationLead(context.Context, string, string, string) error
	FindConversationTaskByRunID(context.Context, string) (workspace.ConversationTask, error)
	LinkConversationTask(context.Context, string, string, string, string, string, string) error
	AppendConversationMessage(context.Context, *workspace.ConversationMessage) (workspace.ConversationMessage, bool, error)
}

// outboxStore is the delivery loop's persistence surface.
type outboxStore interface {
	ClaimDueConversationOutboxEvents(ctx context.Context, limit int, lease time.Duration) ([]workspace.ConversationOutboxEvent, error)
	CompleteConversationOutboxEvent(ctx context.Context, id string) error
	FailConversationOutboxEvent(ctx context.Context, id string, attempt int, reason error) error
	RetryConversationOutboxEvent(ctx context.Context, id string, delay time.Duration) error
	ListStaleConversationTurns(ctx context.Context, olderThan time.Duration, limit int) ([]workspace.ConversationMessage, error)
}

// outboxStep is the outcome of one delivery cycle.
type outboxStep int

const (
	outboxDone      outboxStep = iota // delivered — mark terminal
	outboxRetrySoon                   // not due yet (run still live) — recheck shortly
	outboxFailed                      // attempt failed — exponential backoff
)

// conversationOutboxLoop drains the durable outbox and drives the per-channel
// deliveries. It owns nothing transport-specific: the channel loops keep
// their drivers and settings, the outbox only sequences who delivers what
// and records how it went (docs/conversational-runtime.md §13.3 — повторная
// доставка, идемпотентность, фиксация ошибок, восстановление).
type conversationOutboxLoop struct {
	store  outboxStore
	lookup func(channel string) *channelInboundLoop
	// resolveRun merges the stored run row with its live Temporal state for
	// transports without their own loop (web conversations): the row alone
	// stays "started" forever.
	resolveRun     func(ctx context.Context, project, runID string) (workspace.Run, error)
	onTurn         func(message workspace.ConversationMessage) // stale-turn recovery hook
	log            *slog.Logger
	matrixProgress map[string]*matrixProgressAttempt
	nextBodyPurge  time.Time
}

type matrixProgressAttempt struct {
	progress runProgress
	done     chan struct{}
}

// outboxPollEvery paces both the delivery claims and the live-run rechecks:
// the old in-process watcher polled every 5s, and channel users expect the
// same delivery freshness.
const outboxPollEvery = 5 * time.Second

// outboxLease bounds one claim: a crashed kernel's 'processing' rows become
// reclaimable after it, which is the restart-recovery guarantee.
const outboxLease = time.Minute

// staleTurnGrace keeps live turns (a model call can take minutes) out of the
// recovery set; only turns that were dispatched and then orphaned requeue.
const staleTurnGrace = 5 * time.Minute

func (l *conversationOutboxLoop) run(ctx context.Context) {
	ticker := time.NewTicker(outboxPollEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		l.cycle(ctx)
	}
}

func (l *conversationOutboxLoop) cycle(ctx context.Context) {
	if store, ok := l.store.(interface {
		PurgeMatrixBodies(context.Context, time.Time) error
	}); ok {
		now := time.Now()
		if !now.Before(l.nextBodyPurge) {
			// Проверяем срок перед разбором очереди, в том числе после перезапуска.
			if err := store.PurgeMatrixBodies(ctx, now); err != nil {
				l.log.Warn("matrix body purge", "error", err)
			} else {
				l.nextBodyPurge = now.Add(time.Minute)
			}
		}
	}
	events, err := l.store.ClaimDueConversationOutboxEvents(ctx, 10, outboxLease)
	if err != nil {
		l.log.Warn("outbox claim", "error", err)
		return
	}
	for _, event := range events {
		l.deliver(ctx, event)
	}
	if l.onTurn != nil {
		stale, err := l.store.ListStaleConversationTurns(ctx, staleTurnGrace, 5)
		if err != nil {
			l.log.Warn("stale conversation turns", "error", err)
			return
		}
		for _, message := range stale {
			l.onTurn(message)
		}
	}
}

func (l *conversationOutboxLoop) deliver(ctx context.Context, event workspace.ConversationOutboxEvent) {
	loop, payload, err := l.resolveEventTransport(event)
	if err != nil {
		l.fail(ctx, event, err)
		return
	}
	var step outboxStep
	var stepErr error
	switch typed := payload.(type) {
	case matrixPendingReply:
		step, stepErr = loop.reconcileMatrixPendingReply(ctx, event, typed)
	case runAnswerPayload:
		if isWorkspaceConversationChannel(typed.Channel) {
			step, stepErr = l.deliverWorkspaceTaskResult(ctx, typed)
		} else if typed.MatrixReply != nil && loop.journal != nil {
			step, stepErr = l.deliverMatrixResultWithProgress(ctx, event.ID, loop, typed)
		} else {
			step, stepErr = loop.deliverOutboxRunAnswer(ctx, typed)
		}
	case conversationMessagePayload:
		if typed.MatrixTransactionID != "" && time.Since(event.CreatedAt) >= workspace.MatrixBodyRetention {
			step, stepErr = outboxFailed, errMatrixDeliveryExpired
		} else if typed.HumanRequestID != "" {
			stepErr = loop.deliverMatrixQuestion(ctx, event, typed)
			if stepErr != nil {
				step = outboxFailed
			}
		} else if typed.Notice {
			step, stepErr = loop.deliverMatrixNotice(ctx, typed)
		} else {
			step, stepErr = loop.deliverOutboxConversationMessage(ctx, typed)
		}
	default:
		l.fail(ctx, event, fmt.Errorf("unknown outbox event payload for %s", event.EventType))
		return
	}
	switch step {
	case outboxDone:
		if err := l.store.CompleteConversationOutboxEvent(ctx, event.ID); err != nil {
			l.log.Warn("outbox complete", "event", event.ID, "error", err)
		}
	case outboxRetrySoon:
		// Итог задачи разговора ждём до завершения запуска на любом транспорте
		// (ран может жить часами), даже после перезапуска Kernel.
		runAnswer, isRunAnswer := payload.(runAnswerPayload)
		if event.EventType != matrixPendingReplyEvent && (!isRunAnswer ||
			(runAnswer.MatrixReply == nil && !isWorkspaceConversationChannel(runAnswer.Channel))) && time.Since(event.CreatedAt) > 2*time.Hour {
			l.fail(ctx, event, errors.New("run answer delivery gave up after 2h"))
			return
		}
		if err := l.store.RetryConversationOutboxEvent(ctx, event.ID, outboxPollEvery); err != nil {
			l.log.Warn("outbox requeue", "event", event.ID, "error", err)
		}
	case outboxFailed:
		l.fail(ctx, event, stepErr)
	}
}

func (l *conversationOutboxLoop) deliverMatrixResultWithProgress(ctx context.Context, eventID string, loop *channelInboundLoop, payload runAnswerPayload) (outboxStep, error) {
	attempt := l.matrixProgress[eventID]
	if attempt != nil {
		// Итог обгоняет накопленный прогресс, но ждёт одну уже начатую отправку.
		select {
		case <-attempt.done:
		default:
			return outboxRetrySoon, nil
		}
	}
	step, err := loop.deliverMatrixTaskResult(ctx, payload)
	if step != outboxRetrySoon {
		delete(l.matrixProgress, eventID)
		return step, err
	}
	if attempt == nil {
		attempt = &matrixProgressAttempt{progress: runProgress{thread: payload.MatrixReply.Thread, lang: "ru", startedAt: time.Now()}}
		if l.matrixProgress == nil {
			l.matrixProgress = make(map[string]*matrixProgressAttempt)
		}
		l.matrixProgress[eventID] = attempt
	}
	attempt.done = make(chan struct{})
	go func() {
		defer close(attempt.done)
		progressCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		loop.announceMatrixProgress(progressCtx, payload, &attempt.progress)
	}()
	return step, err
}

func (l *channelInboundLoop) announceMatrixProgress(ctx context.Context, payload runAnswerPayload, progress *runProgress) {
	reply := payload.MatrixReply
	if reply.Thread == "" || reply.MatrixBotID == "" || l.settings == nil {
		return
	}
	run, err := l.currentRun(ctx, payload.Project, payload.RunID)
	if err != nil || !liveRunStatus(run.Status) {
		return
	}
	stored, err := l.settings(ctx)
	if err != nil {
		return
	}
	settings := stored.OverlayEnv()
	channelSettings := settings.Channels[reply.Channel]
	botID, err := l.driver.Poller().Self(ctx, l.httpClient, channelSettings)
	if err != nil || botID != reply.MatrixBotID {
		return
	}
	authorized, err := l.matrixSenderAuthorized(ctx, reply.MatrixOwnerID, reply.Address, reply.MatrixSender)
	if err != nil || !authorized {
		return
	}
	if ws, ok := l.store.(*workspace.Store); ok {
		allowed, err := matrixProjectAuthorized(ctx, ws, reply.MatrixOwnerID, payload.Project)
		if err != nil || !allowed {
			return
		}
	}
	if !run.CreatedAt.IsZero() {
		progress.startedAt = run.CreatedAt
	}
	l.announceProgress(ctx, settings, reply.Address, payload.RunID, progress)
}

// resolveEventTransport finds the channel loop and decodes the payload for
// one event. An event without a live transport fails permanently only after
// the normal retry ladder — a channel configured a minute later must still
// get its backlog.
func (l *conversationOutboxLoop) resolveEventTransport(event workspace.ConversationOutboxEvent) (*channelInboundLoop, any, error) {
	var channel string
	var payload any
	switch event.EventType {
	case matrixPendingReplyEvent:
		var p matrixPendingReply
		if err := json.Unmarshal(event.Payload, &p); err != nil {
			return nil, nil, err
		}
		channel, payload = "matrix", p
	case workspace.OutboxRunAnswer:
		var p runAnswerPayload
		if err := json.Unmarshal(event.Payload, &p); err != nil {
			return nil, nil, fmt.Errorf("decode run_answer payload: %w", err)
		}
		if isWorkspaceConversationChannel(p.Channel) {
			// Web and desktop conversations have no external transport loop:
			// the delivery is the conversation record itself (see
			// deliverWorkspaceTaskResult).
			return nil, p, nil
		}
		channel, payload = p.Channel, p
	case workspace.OutboxConversationMessage, "question":
		var p conversationMessagePayload
		if err := json.Unmarshal(event.Payload, &p); err != nil {
			return nil, nil, fmt.Errorf("decode conversation_message payload: %w", err)
		}
		channel, payload = p.Channel, p
	default:
		return nil, nil, fmt.Errorf("unknown outbox event_type %q", event.EventType)
	}
	loop := l.lookup(channel)
	if loop == nil {
		return nil, nil, fmt.Errorf("%w: %q", errOutboxChannelUnavailable, channel)
	}
	return loop, payload, nil
}

func (l *conversationOutboxLoop) fail(ctx context.Context, event workspace.ConversationOutboxEvent, reason error) {
	if store, ok := l.store.(interface {
		FailMatrixOutboxEvent(context.Context, workspace.ConversationOutboxEvent, bool, string) error
	}); ok && isMatrixOutboxEvent(event) {
		var status agent.MatrixHTTPError
		permanent := errors.Is(reason, workspace.ErrConflict) || errors.Is(reason, errMatrixDeliveryExpired)
		detail := "Не удалось отправить сообщение или сохранить подтверждение Matrix."
		if errors.As(reason, &status) {
			detail = status.Error()
			permanent = status >= 400 && status < 500 && status != http.StatusTooManyRequests && status != http.StatusRequestTimeout
		} else if permanent {
			detail = reason.Error()
		}
		if err := store.FailMatrixOutboxEvent(ctx, event, permanent, detail); err != nil {
			l.log.Warn("matrix outbox fail", "event", event.ID, "error", err)
		}
		l.log.Warn("matrix delivery failed", "event", event.ID, "attempt", event.Attempts+1, "permanent", permanent, "detail", detail)
		return
	}
	if err := l.store.FailConversationOutboxEvent(ctx, event.ID, event.Attempts+1, reason); err != nil {
		l.log.Warn("outbox fail", "event", event.ID, "error", err)
	}
	l.log.Warn("outbox delivery attempt failed", "event", event.ID, "type", event.EventType, "attempt", event.Attempts+1, "error", reason)
}

func isMatrixOutboxEvent(event workspace.ConversationOutboxEvent) bool {
	if event.EventType == matrixPendingReplyEvent {
		return true
	}
	var payload struct {
		MatrixTransactionID string                      `json:"matrix_transaction_id"`
		MatrixReply         *conversationMessagePayload `json:"matrix_reply"`
	}
	return json.Unmarshal(event.Payload, &payload) == nil && (payload.MatrixTransactionID != "" || payload.MatrixReply != nil)
}

// reconcileMatrixPendingReply применяет сохранённый Reply только к точному событию вопроса или уведомления.
func (l *channelInboundLoop) reconcileMatrixPendingReply(ctx context.Context, event workspace.ConversationOutboxEvent, pending matrixPendingReply) (outboxStep, error) {
	ws, ok := l.store.(matrixHumanRequestStore)
	if !ok {
		return outboxFailed, errors.New("early Matrix reply requires durable ask storage")
	}
	message := pending.Message
	if matrixBodyExpired(event.CreatedAt) || matrixBodyExpired(message.Timestamp) {
		return outboxFailed, errMatrixDeliveryExpired
	}
	allowed, err := l.matrixSenderAuthorized(ctx, pending.OwnerID, message.ChatID, message.Sender)
	if err != nil {
		return outboxFailed, err
	}
	if !allowed {
		return outboxFailed, workspace.ErrConflict
	}
	ask, err := ws.FindMatrixHumanRequestByEvent(ctx, pending.OwnerID, message.ReplyTo)
	missing := errors.Is(err, workspace.ErrNotFound)
	if err != nil && !missing {
		return outboxFailed, err
	}
	if missing {
		waiting, err := l.matrixDeliveryPending(ctx, pending.OwnerID, message.ChatID, pending.BotID)
		if err != nil {
			return outboxFailed, err
		}
		if waiting {
			return outboxRetrySoon, nil
		}
		// Подтверждение могло попасть в БД между двумя чтениями.
		ask, err = ws.FindMatrixHumanRequestByEvent(ctx, pending.OwnerID, message.ReplyTo)
		missing = errors.Is(err, workspace.ErrNotFound)
		if err != nil && !missing {
			return outboxFailed, err
		}
	}
	stored, err := l.settings(ctx)
	if err != nil {
		return outboxFailed, err
	}
	settings := stored.OverlayEnv().Channels["matrix"]
	sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	botID, err := l.driver.Poller().Self(sendCtx, l.httpClient, settings)
	if err != nil {
		return outboxFailed, err
	}
	if botID != pending.BotID {
		return outboxFailed, workspace.ErrConflict
	}
	if missing {
		// Ответ мог адресовать однократное уведомление: его подтверждение
		// живёт в conversation_message, а не в human_request.
		root, err := l.resolveMatrixReplyRoot(ctx, message, pending.OwnerID)
		if errors.Is(err, errMatrixQuestionReceiptPending) {
			return outboxRetrySoon, nil
		}
		if err != nil {
			return outboxFailed, err
		}
		if root != "" {
			message.SourceThreadID = root
			// Фоновый ход имеет собственный таймаут и переживает сбой после записи реплики.
			if err := l.acceptMatrixMessageForBot(ctx, settings, message, pending.OwnerID, botID, ""); err != nil {
				return outboxFailed, err
			}
			return outboxDone, nil
		}
		txn := stableConversationMessageID("matrix-unknown-reply", matrixThreadSource(botID, message.ChatID), message.ID)
		if _, err := l.sendMatrixTextWithTransaction(sendCtx, settings, message.ChatID, matrixUnknownReply, message.SourceThreadID, txn); err != nil {
			return outboxFailed, err
		}
		return outboxDone, nil
	}
	origin := matrixConversationOrigin{RoomID: message.ChatID, BotID: botID, RootEventID: ask.ThreadRef}
	if origin.conversationID() != ask.MatrixConversationID ||
		(message.SourceThreadID != "" && message.SourceThreadID != ask.ThreadRef) {
		txn := stableConversationMessageID("matrix-unknown-reply", matrixThreadSource(botID, message.ChatID), message.ID)
		if _, err := l.sendMatrixTextWithTransaction(sendCtx, settings, message.ChatID, matrixUnknownReply, message.SourceThreadID, txn); err != nil {
			return outboxFailed, err
		}
		return outboxDone, nil
	}
	message.SourceThreadID = ask.ThreadRef
	// Фоновый ход имеет собственный таймаут и переживает сбой после записи реплики.
	if err := l.acceptMatrixMessageForBot(ctx, settings, message, pending.OwnerID, botID, ask.ID); err != nil {
		return outboxFailed, err
	}
	return outboxDone, nil
}

// errOutboxChannelUnavailable marks a permanent transport gap; the retry
// ladder still applies (a channel registered after the event was enqueued
// must receive its backlog), but the error is logged distinctly.
var errOutboxChannelUnavailable = errors.New("no transport loop for channel")
var errMatrixDeliveryExpired = errors.New(workspace.MatrixPayloadExpired)

// deliverOutboxRunAnswer runs ONE poll/deliver cycle for a run_answer event.
// A live run asks for a timed recheck; a terminal run delivers — the send is
// the shared channel send with its rich-text fallback, presentations and
// file links, and the conversation record lands before the transport attempt
// so the result is durable in the talk even when the chat hiccups.
func (l *channelInboundLoop) deliverOutboxRunAnswer(ctx context.Context, payload runAnswerPayload) (outboxStep, error) {
	if payload.MatrixReply != nil {
		return l.deliverMatrixTaskResult(ctx, payload)
	}
	stored, sErr := l.settings(ctx)
	if sErr != nil {
		return outboxFailed, sErr
	}
	settings := stored.OverlayEnv()
	project := payload.Project
	if project == "" {
		project = IntakeProjectID
	}
	run, err := l.currentRun(ctx, project, payload.RunID)
	if err != nil {
		// A missing run row means the workflow has not persisted state yet —
		// poll again; anything else is a resolver outage, also retryable.
		return outboxRetrySoon, nil
	}
	if liveRunStatus(run.Status) {
		return outboxRetrySoon, nil
	}
	if run.Answer == "" {
		l.log.Warn("run finished without an answer", "run", payload.RunID, "status", run.Status)
		l.recordConversationRunResult(ctx, payload, run)
		if payload.MarkAnswered && payload.InboundRowID != "" {
			_ = l.store.UpdateInboundMessage(ctx, payload.InboundRowID, workspace.InboundMessageUpdate{Status: workspace.InboundStatusAnswered})
		}
		return outboxDone, nil
	}
	l.recordConversationRunResult(ctx, payload, run)
	address := payload.Address
	if err := l.sendRunAnswer(ctx, settings, address, project, payload, run); err != nil {
		return outboxFailed, err
	}
	l.log.Info("run answer delivered", "channel", payload.Channel, "chat", address, "run", payload.RunID)
	return outboxDone, nil
}

func (l *channelInboundLoop) deliverMatrixTaskResult(ctx context.Context, payload runAnswerPayload) (outboxStep, error) {
	run, err := l.currentRun(ctx, payload.Project, payload.RunID)
	if err != nil || liveRunStatus(run.Status) {
		return outboxRetrySoon, nil
	}
	taskStatus := "completed"
	switch run.Status {
	case "cancelled":
		taskStatus = "cancelled"
		run.Answer = "Задача отменена."
	case "completed":
	default:
		taskStatus = "failed"
	}
	// Пустой итог завершённого запуска тоже доставляем в тред.
	if strings.TrimSpace(run.Answer) == "" {
		if reason := runLimitReasonRU(run.Status); reason != "" {
			run.Answer = fmt.Sprintf("Задача остановлена по %s без итогового ответа.", reason)
		} else if taskStatus == "completed" {
			run.Answer = "Запуск завершился без итогового ответа."
		} else {
			run.Answer = "Запуск завершился с ошибкой без итогового ответа."
		}
		taskStatus = "failed"
	} else if reason := runLimitReasonRU(run.Status); reason != "" {
		run.Answer = fmt.Sprintf("Задача остановлена по %s, результат может быть неполным.\n\n%s", reason, run.Answer)
	} else if taskStatus == "failed" {
		run.Answer = "Запуск завершился с ошибкой.\n\n" + run.Answer
	}
	store, ok := l.store.(conversationTurnStore)
	if !ok {
		return outboxFailed, errors.New("matrix task result requires a conversation store")
	}
	task, err := store.FindConversationTaskByRunID(ctx, payload.RunID)
	if errors.Is(err, workspace.ErrNotFound) {
		return outboxDone, nil
	}
	if err != nil {
		return outboxFailed, err
	}
	if task.ConversationID != payload.ConversationID || task.ProjectID != payload.Project || task.TaskID != run.TaskID {
		return outboxFailed, workspace.ErrConflict
	}
	conversation, err := store.GetConversation(ctx, task.ConversationID)
	if err != nil {
		return outboxFailed, err
	}
	reply := *payload.MatrixReply
	thread, valid := matrixOriginForTurn(conversation, reply.Channel)
	if !valid || thread.RoomID != reply.Address || thread.RootEventID != reply.Thread ||
		thread.BotID != reply.MatrixBotID || conversation.OwnerID != reply.MatrixOwnerID || reply.MatrixTransactionID == "" {
		return outboxFailed, workspace.ErrConflict
	}
	// Сохраняем тот же текст, который отобразится в треде, с ключом повтора по ID запуска.
	content, err := json.Marshal(map[string]string{"text": run.Answer})
	if err != nil {
		return outboxFailed, err
	}
	result, _, err := store.AppendConversationMessage(ctx, &workspace.ConversationMessage{
		ID:             stableConversationMessageID("task-result", conversation.ID, payload.RunID),
		OrganizationID: conversation.OrganizationID, ConversationID: conversation.ID, ParentMessageID: task.OriginMessageID,
		SenderType: "agent", SenderID: run.AgentID, MessageType: "text", Content: content,
		Source: "task_result", SourceMessageID: payload.RunID, SourceThreadID: thread.RootEventID, Status: "completed",
	})
	if err != nil {
		return outboxFailed, err
	}
	reply.Text = conversationMessageText(result.Content)
	if matrixBodyExpired(result.CreatedAt) || reply.Text == "" {
		if task.Status != taskStatus {
			if err := store.FinishMatrixConversationTask(ctx, task.ConversationID, task.TaskID, task.RunID, taskStatus); err != nil {
				return outboxFailed, err
			}
		}
		return outboxFailed, errMatrixDeliveryExpired
	}
	step, err := l.deliverOutboxConversationMessage(ctx, reply)
	if step != outboxDone || err != nil {
		return step, err
	}
	if task.Status != taskStatus {
		if err := store.FinishMatrixConversationTask(ctx, task.ConversationID, task.TaskID, task.RunID, taskStatus); err != nil {
			return outboxFailed, err
		}
	}
	return outboxDone, nil
}

// deliverWorkspaceTaskResult lands a conversation task's final answer in the
// web talk (docs/conversational-runtime.md §13.3): there is no transport —
// the record IS the delivery. The answer appends as an idempotent
// task_result message, the lead binding sticks and the task link settles to
// its terminal status, which re-opens continuations of the task.
func (l *conversationOutboxLoop) deliverWorkspaceTaskResult(ctx context.Context, payload runAnswerPayload) (outboxStep, error) {
	if l.resolveRun == nil {
		return outboxFailed, errors.New("workspace task result requires a run resolver")
	}
	run, err := l.resolveRun(ctx, payload.Project, payload.RunID)
	if errors.Is(err, workspace.ErrNotFound) {
		// The launcher writes the run row before the delivery promise, so a
		// missing row means the launch died: settle the link failed — an
		// honest terminal state keeps the task continuable.
		if store, canStore := l.store.(conversationTurnStore); canStore {
			if task, tErr := store.FindConversationTaskByRunID(ctx, payload.RunID); tErr == nil {
				if err := store.FinishMatrixConversationTask(ctx, task.ConversationID, task.TaskID, task.RunID, "failed"); err != nil {
					return outboxFailed, err
				}
			}
		}
		l.log.Warn("workspace task result without a run", "run", payload.RunID, "conversation", payload.ConversationID)
		return outboxDone, nil
	}
	if err != nil || liveRunStatus(run.Status) {
		// A resolver outage or a live run — recheck on the next cycle.
		return outboxRetrySoon, nil
	}
	store, canStore := l.store.(conversationTurnStore)
	if !canStore {
		return outboxFailed, errors.New("workspace task result requires a conversation store")
	}
	recordConversationRunResult(ctx, store, l.log, payload, run)
	return outboxDone, nil
}

// sendRunAnswer posts the final answer with the rich-text-then-plain
// fallback (docs/channels.md §13) and rides the visual/file extras. A send
// failure is retryable: the outbox redelivers with backoff instead of the
// old watcher's log-and-drop.
func (l *channelInboundLoop) sendRunAnswer(ctx context.Context, settings agent.ChannelSettings, address, project string, payload runAnswerPayload, run workspace.Run) error {
	answerBody := presentation.StripFences(run.Answer)
	deliverCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	var dErr error
	rich, canRich := l.driver.(agent.RichTextPoster)
	if canRich {
		_, dErr = rich.SendTextRich(deliverCtx, l.httpClient, settings.Channels[payload.Channel], address, agent.OutboundText{Body: answerBody})
		if dErr != nil {
			l.log.Warn("rich answer delivery, falling back to text", "channel", payload.Channel, "error", dErr)
		}
	}
	if !canRich || dErr != nil {
		dErr = l.driver.SendText(deliverCtx, l.httpClient, settings.Channels[payload.Channel], address, agent.OutboundText{Body: answerBody})
	}
	cancel()
	if dErr != nil {
		return dErr
	}
	l.deliverRunPresentations(ctx, settings, address, payload.RunID)
	l.deliverRunFileLinks(ctx, settings, address, project, answerBody)
	if payload.MarkAnswered && payload.InboundRowID != "" {
		_ = l.store.UpdateInboundMessage(ctx, payload.InboundRowID, workspace.InboundMessageUpdate{Status: workspace.InboundStatusAnswered})
	}
	return nil
}

// recordConversationRunResult closes the conversation side of a linked run
// (docs/conversational-runtime.md Phase 4 — task events, результаты в том же
// Conversation): the link flips to its terminal status, the answer lands as
// an agent message (idempotent by the run id), and the lead agent that did
// the work becomes the conversation's voice for future direct turns.
func (l *channelInboundLoop) recordConversationRunResult(ctx context.Context, payload runAnswerPayload, run workspace.Run) {
	store, canStore := l.store.(conversationTurnStore)
	if !canStore {
		return
	}
	recordConversationRunResult(ctx, store, l.log, payload, run)
}

func recordConversationRunResult(ctx context.Context, store conversationRunResultStore, log *slog.Logger, payload runAnswerPayload, run workspace.Run) {
	conversation := workspace.Conversation{}
	if payload.Address != "" && !isWorkspaceConversationChannel(payload.Channel) {
		if resolver, canResolve := any(store).(conversationIngressStore); canResolve {
			if resolved, err := resolver.ResolveConversationSource(ctx, "", payload.Channel, payload.Address); err == nil {
				conversation = resolved
			}
		}
	}
	if payload.ConversationID != "" && conversation.ID == "" {
		conversation.ID = payload.ConversationID
	}
	if conversation.ID == "" {
		return
	}
	// Полная строка разговора: резолвер привязки иногда даёт только ID
	// (workspace-канал адресует разговор напрямую), а оповещению десктопа
	// нужны владелец и метаданные потока.
	if row, err := store.GetConversation(ctx, conversation.ID); err == nil {
		conversation = row
	}
	// The lead binding is fill-only: the first agent that served this chat
	// keeps the voice (a later routed run from a different project must not
	// silently re-target the conversation).
	if run.AgentID != "" {
		if err := store.AttachConversationLead(ctx, conversation.ID, run.AgentID, run.ProjectID); err != nil && !errors.Is(err, workspace.ErrNotFound) {
			log.Warn("conversation lead attach", "conversation", conversation.ID, "run", payload.RunID, "error", err)
		}
	}
	task, err := store.FindConversationTaskByRunID(ctx, payload.RunID)
	if err == nil {
		status := conversationTaskStatusForRun(run.Status)
		if task.Status != status {
			if err := store.LinkConversationTask(ctx, conversation.ID, task.OriginMessageID, task.TaskID, task.RunID, task.ProjectID, status); err != nil {
				log.Warn("conversation task settle", "conversation", conversation.ID, "run", payload.RunID, "error", err)
			}
		}
	} else if !errors.Is(err, workspace.ErrNotFound) {
		log.Warn("conversation task lookup", "conversation", conversation.ID, "run", payload.RunID, "error", err)
		return
	}
	// The result message: the answer itself when the run produced one, an
	// honest status line when it did not. Idempotent — the (source,
	// source_message_id) pair pins it to the run.
	text := run.Answer
	limitReason := runLimitReasonRU(run.Status)
	if strings.TrimSpace(text) == "" {
		if limitReason != "" {
			text = fmt.Sprintf("Задача остановлена по %s без итогового ответа.", limitReason)
			if strings.TrimSpace(run.Error) != "" {
				text += "\n\n" + strings.TrimSpace(run.Error)
			}
		} else {
			text = fmt.Sprintf("Задача завершилась со статусом %s", run.Status)
			if strings.TrimSpace(run.Error) != "" {
				text += ": " + strings.TrimSpace(run.Error)
			}
		}
	} else if limitReason != "" {
		text = fmt.Sprintf("Задача остановлена по %s, результат может быть неполным.\n\n%s", limitReason, text)
	}
	content, err := json.Marshal(map[string]string{"text": presentation.StripFences(text)})
	if err != nil {
		return
	}
	if _, _, err := store.AppendConversationMessage(ctx, &workspace.ConversationMessage{
		ID:              stableConversationMessageID("task-result", conversation.ID, payload.RunID),
		OrganizationID:  conversation.OrganizationID,
		ConversationID:  conversation.ID,
		SenderType:      "agent",
		SenderID:        run.AgentID,
		MessageType:     "text",
		Content:         content,
		Source:          "task_result",
		SourceMessageID: payload.RunID,
		Status:          "completed",
	}); err != nil && !errors.Is(err, workspace.ErrConflict) {
		log.Warn("conversation result message", "conversation", conversation.ID, "run", payload.RunID, "error", err)
	}
	// Живое оповещение десктопа (§6 UI: события — основной механизм обновления,
	// поллинг диалога — лишь страховка): доставка итога в web-разговор публикует
	// bus-событие, и открытый диалог перечитывает историю сразу. Все пути
	// долечивания (outbox, amend, чтение §11.3) проходят через эту точку —
	// оповещение не зависит от того, какая из них сработала.
	if isWorkspaceConversationChannel(payload.Channel) {
		desktopNotifyConversationResult(conversation, task.TaskID, payload, run)
	}
}

// deliverMatrixQuestion повторяет отправку с прежним ID до записи подтверждения Matrix.
func (l *channelInboundLoop) deliverMatrixQuestion(ctx context.Context, event workspace.ConversationOutboxEvent, payload conversationMessagePayload) error {
	ws, ok := l.store.(*workspace.Store)
	if !ok {
		return errors.New("matrix question requires workspace storage")
	}
	ask, err := ws.GetHumanRequest(ctx, payload.HumanRequestID)
	if errors.Is(err, workspace.ErrNotFound) {
		return workspace.ErrConflict
	}
	if err != nil {
		return err
	}
	if strings.TrimSpace(ask.Question) == "" || strings.TrimSpace(payload.Text) == "" || matrixBodyExpired(ask.CreatedAt) {
		return errMatrixDeliveryExpired
	}
	origin := matrixConversationOrigin{RoomID: payload.Address, BotID: payload.MatrixBotID, RootEventID: payload.Thread}
	if ask.MatrixConversationID != event.ConversationID || event.ConversationID != origin.conversationID() ||
		ask.ResolvedUser != payload.MatrixOwnerID || ask.ThreadRef != payload.Thread ||
		ask.MatrixApprovalHash != payload.ApprovalHash || ask.Status != workspace.HumanStatusPending ||
		ask.Channel != "matrix" || ask.SourceMessageRef != "" || payload.MatrixTransactionID == "" ||
		(ask.ExpiresAt != nil && !time.Now().Before(*ask.ExpiresAt)) {
		return fmt.Errorf("%w: вопрос уже закрыт или адрес доставки изменился", workspace.ErrConflict)
	}
	tasks, err := ws.ListConversationTasks(ctx, event.ConversationID)
	if err != nil {
		return err
	}
	if len(tasks) == 0 || tasks[0].ProjectID != ask.ProjectID || !matrixTaskOwnsRun(tasks[0], ask.RunID) ||
		(tasks[0].Status != "starting" && tasks[0].Status != "active") {
		return fmt.Errorf("%w: вопрос не относится к текущему запуску треда", workspace.ErrConflict)
	}
	allowed, err := matrixProjectAuthorized(ctx, ws, ask.ResolvedUser, ask.ProjectID)
	if err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("%w: %s", workspace.ErrConflict, matrixProjectAccessDenied)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	receipt, err := l.sendOutboxConversationMessage(ctx, payload)
	if err != nil {
		return err
	}
	return ws.CompleteMatrixQuestionDelivery(ctx, event, ask.ID, receipt)
}

// deliverOutboxConversationMessage posts one lead-agent answer to the chat,
// continuing the thread the human wrote in when the transport carries one.
func (l *channelInboundLoop) deliverOutboxConversationMessage(ctx context.Context, payload conversationMessagePayload) (outboxStep, error) {
	receipt, err := l.sendOutboxConversationMessage(ctx, payload)
	if err != nil {
		return outboxFailed, err
	}
	if payload.MatrixBotID != "" {
		if err := l.recordMatrixReplyReceipt(ctx, payload, receipt); err != nil {
			return outboxFailed, err
		}
	}
	l.log.Info("conversation message delivered", "channel", payload.Channel, "chat", payload.Address)
	return outboxDone, nil
}

// deliverMatrixNotice delivers a one-way notify_human notice and registers
// its thread as a conversation: the receipt lands in conversation_message
// and the conversation row appears even if the thread predates the
// conversations system — a later reply in the thread resolves instead of
// bouncing with «тред не зарегистрирован». Повтор после сбоя отправляет тот
// же txn id, поэтому Matrix возвращает тот же event id и запись идемпотентна.
func (l *channelInboundLoop) deliverMatrixNotice(ctx context.Context, payload conversationMessagePayload) (outboxStep, error) {
	store, ok := l.store.(noticeConversationStore)
	if !ok {
		return outboxFailed, errors.New("matrix notice requires durable conversation storage")
	}
	if strings.TrimSpace(payload.Text) == "" || payload.MatrixTransactionID == "" || payload.MatrixBotID == "" || payload.MatrixOwnerID == "" {
		return outboxFailed, fmt.Errorf("%w: незаполненный маршрут уведомления", workspace.ErrConflict)
	}
	stored, sErr := l.settings(ctx)
	if sErr != nil {
		return outboxFailed, sErr
	}
	settings := stored.OverlayEnv()
	channelSettings := settings.Channels[payload.Channel]
	// При повторе проверяем, что прежний бот и владелец всё ещё обслуживают комнату.
	botID, err := l.driver.Poller().Self(ctx, l.httpClient, channelSettings)
	if err != nil {
		return outboxFailed, err
	}
	if botID != payload.MatrixBotID {
		return outboxFailed, fmt.Errorf("%w: уведомление предназначено другому боту Matrix", workspace.ErrConflict)
	}
	authorized, err := l.matrixSenderAuthorized(ctx, payload.MatrixOwnerID, payload.Address, payload.MatrixSender)
	if err != nil {
		return outboxFailed, err
	}
	if !authorized {
		return outboxFailed, fmt.Errorf("%w: у владельца нет доступа к комнате Matrix", workspace.ErrConflict)
	}
	if ws, ok := l.store.(*workspace.Store); ok {
		// Штамп проекта из payload доверяется только после проверки прав владельца.
		allowed, err := matrixProjectAuthorized(ctx, ws, payload.MatrixOwnerID, payload.NoticeProject)
		if err != nil {
			return outboxFailed, err
		}
		if !allowed {
			return outboxFailed, fmt.Errorf("%w: %s", workspace.ErrConflict, matrixProjectAccessDenied)
		}
	}
	deliverCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	receipt, err := l.sendMatrixTextWithTransaction(deliverCtx, channelSettings, payload.Address, payload.Text, payload.Thread, payload.MatrixTransactionID)
	if err != nil {
		return outboxFailed, err
	}
	root := payload.Thread
	if root == "" {
		// Уведомление создало новый тред: его корень — собственное событие.
		root = receipt
	}
	origin := matrixConversationOrigin{RoomID: payload.Address, BotID: payload.MatrixBotID, RootEventID: root}
	conversationID := origin.conversationID()
	conversation, err := store.GetConversation(ctx, conversationID)
	if errors.Is(err, workspace.ErrNotFound) {
		metadata, mErr := json.Marshal(origin)
		if mErr != nil {
			return outboxFailed, mErr
		}
		conversation = workspace.Conversation{ID: conversationID, OwnerID: payload.MatrixOwnerID, Metadata: metadata}
		cErr := store.CreateConversation(ctx, &conversation)
		if errors.Is(cErr, workspace.ErrConflict) {
			// Тот же корень параллельно зарегистрировал повтор или ответ пользователя.
			conversation, cErr = store.GetConversation(ctx, conversationID)
		}
		if cErr != nil {
			return outboxFailed, cErr
		}
	} else if err != nil {
		return outboxFailed, err
	}
	if conversation.OwnerID != payload.MatrixOwnerID {
		return outboxFailed, fmt.Errorf("%w: разговор треда принадлежит другому владельцу", workspace.ErrConflict)
	}
	// Lead и проект заполняются только если пусты: тред с активной задачей
	// сохраняет прежнего исполнителя и проект.
	if payload.NoticeAgentID != "" {
		if err := store.AttachConversationLead(ctx, conversationID, payload.NoticeAgentID, payload.NoticeProject); err != nil && !errors.Is(err, workspace.ErrNotFound) {
			return outboxFailed, err
		}
	}
	if payload.NoticeRunID != "" {
		if task, err := store.FindConversationTaskByRunID(ctx, payload.NoticeRunID); err == nil {
			if task.ConversationID != conversationID {
				// Задача другого разговора продолжается и в треде уведомления:
				// линк даёт треду статус, дополнение и отмену запуска.
				if err := store.LinkConversationTask(ctx, conversationID, receipt, task.TaskID, task.RunID, task.ProjectID, task.Status); err != nil {
					l.log.Warn("notice conversation task link", "conversation", conversationID, "run", payload.NoticeRunID, "error", err)
				}
			}
		} else if !errors.Is(err, workspace.ErrNotFound) {
			return outboxFailed, err
		}
	}
	content, err := json.Marshal(map[string]string{"text": payload.Text})
	if err != nil {
		return outboxFailed, err
	}
	sender := payload.NoticeAgentID
	if sender == "" {
		sender = payload.MatrixBotID
	}
	if _, _, err := store.AppendConversationMessage(ctx, &workspace.ConversationMessage{
		ID:              stableConversationMessageID("matrix-bot", conversationID, receipt),
		ConversationID:  conversationID,
		SenderType:      "agent",
		SenderID:        sender,
		MessageType:     "text",
		Content:         content,
		Status:          "completed",
		Source:          matrixThreadSource(payload.MatrixBotID, payload.Address),
		SourceMessageID: receipt,
		SourceThreadID:  root,
	}); err != nil && !errors.Is(err, workspace.ErrConflict) {
		return outboxFailed, err
	}
	l.log.Info("matrix notice delivered", "conversation", conversationID, "thread", root)
	return outboxDone, nil
}

func (l *channelInboundLoop) sendOutboxConversationMessage(ctx context.Context, payload conversationMessagePayload) (string, error) {
	stored, sErr := l.settings(ctx)
	if sErr != nil {
		return "", sErr
	}
	settings := stored.OverlayEnv()
	channelSettings := settings.Channels[payload.Channel]
	if payload.MatrixBotID != "" {
		// При повторе проверяем, что прежний бот и владелец всё ещё обслуживают комнату.
		_, ok := l.driver.(agent.ThreadedTextPoster)
		if !ok || payload.Thread == "" {
			return "", errors.New("matrix confirmation requires threaded delivery")
		}
		botID, err := l.driver.Poller().Self(ctx, l.httpClient, channelSettings)
		if err != nil {
			return "", err
		}
		if botID != payload.MatrixBotID {
			return "", fmt.Errorf("%w: сообщение предназначено для другого бота Matrix", workspace.ErrConflict)
		}
		authorized, err := l.matrixSenderAuthorized(ctx, payload.MatrixOwnerID, payload.Address, payload.MatrixSender)
		if err != nil {
			return "", err
		}
		if ws, ok := l.store.(*workspace.Store); authorized && ok {
			// Проверяем проект перед каждой отправкой, включая автоматический повтор.
			origin := matrixConversationOrigin{RoomID: payload.Address, BotID: payload.MatrixBotID, RootEventID: payload.Thread}
			conversation, err := ws.GetConversation(ctx, origin.conversationID())
			if err != nil {
				return "", err
			}
			if conversation.OwnerID != payload.MatrixOwnerID {
				return "", workspace.ErrConflict
			}
			allowed, err := matrixConversationProjectAuthorized(ctx, ws, conversation)
			if err != nil {
				return "", err
			}
			if !allowed {
				return "", fmt.Errorf("%w: %s", workspace.ErrConflict, matrixProjectAccessDenied)
			}
		}
		if !authorized {
			return "", fmt.Errorf("%w: у владельца нет доступа к комнате Matrix", workspace.ErrConflict)
		}
	}
	var receipt string
	var err error
	if payload.File != nil {
		poster, ok := l.driver.(interface {
			SendFileWithTransaction(context.Context, *http.Client, map[string]string, string, string, string, agent.OutboundFile) (string, error)
		})
		if !ok || payload.MatrixBotID == "" || payload.Thread == "" || payload.MatrixTransactionID == "" {
			return "", fmt.Errorf("%w: invalid Matrix file route", workspace.ErrConflict)
		}
		receipt, err = poster.SendFileWithTransaction(ctx, l.httpClient, channelSettings, payload.Address, payload.Thread, payload.MatrixTransactionID, *payload.File)
	} else if payload.MatrixTransactionID != "" {
		receipt, err = l.sendMatrixTextWithTransaction(ctx, channelSettings, payload.Address, payload.Text, payload.Thread, payload.MatrixTransactionID)
	} else if poster, ok := l.driver.(agent.ThreadedTextPoster); ok {
		receipt, err = poster.SendTextThreaded(ctx, l.httpClient, channelSettings, payload.Address, agent.OutboundText{Body: payload.Text, Thread: payload.Thread})
	} else {
		err = l.driver.SendText(ctx, l.httpClient, channelSettings, payload.Address, agent.OutboundText{Body: payload.Text})
	}
	return receipt, err
}

func enqueueMatrixThreadFile(ctx context.Context, store *workspace.Store, thread agent.MatrixHumanThread, sender, operationID string, file agent.OutboundFile) error {
	conversation, err := store.GetConversation(ctx, thread.ConversationID)
	if err != nil {
		return err
	}
	origin, ok := matrixOriginForTurn(conversation, "matrix")
	if !ok || conversation.OwnerID != thread.OwnerID || origin.RoomID != thread.RoomID ||
		origin.RootEventID != thread.RootEventID || origin.BotID != thread.BotID || sender == "" || operationID == "" {
		return workspace.ErrConflict
	}
	// Объект доставки хранит снимок файла, чтобы повтор не читал изменённый workspace.
	id := "matrix-file-" + stableConversationKey(conversation.ID, operationID)
	payload, err := json.Marshal(conversationMessagePayload{
		Channel: "matrix", Address: thread.RoomID, Thread: thread.RootEventID,
		Text: file.Note, File: &file, MatrixBotID: thread.BotID, MatrixOwnerID: thread.OwnerID,
		MatrixSender: sender, MatrixTransactionID: id,
	})
	if err != nil {
		return err
	}
	return store.EnqueueConversationOutboxEvent(ctx, &workspace.ConversationOutboxEvent{
		ID: id, OrganizationID: conversation.OrganizationID, ConversationID: conversation.ID,
		EventType: workspace.OutboxConversationMessage, Payload: payload,
	})
}

// noticeEnqueueStore is the enqueue-side surface for a one-way notice: the
// origin of a registered thread is validated before the delivery promise is
// persisted.
type noticeEnqueueStore interface {
	GetConversation(context.Context, string) (workspace.Conversation, error)
	EnqueueConversationOutboxEvent(context.Context, *workspace.ConversationOutboxEvent) error
}

// enqueueMatrixThreadNotice ставит однократное уведомление (notify_human) в
// очередь исходящих треда вместо прямой отправки: доставка переживает
// перезапуск Kernel, повтор уходит с тем же txn id (Matrix дедуплицирует), а
// подтверждение доставки регистрирует тред как разговор. Для треда без
// строки разговора (старее системы разговоров) корень известен заранее —
// строку дозарегистрирует обработчик доставки.
func enqueueMatrixThreadNotice(ctx context.Context, store noticeEnqueueStore, thread agent.MatrixHumanThread, request agent.NotifyChannelRequest, sender, body, txnID string) error {
	if sender == "" || txnID == "" || thread.RoomID == "" || thread.BotID == "" || thread.OwnerID == "" || request.OperationID == "" {
		return workspace.ErrConflict
	}
	conversationID, organizationID := thread.ConversationID, ""
	if conversationID != "" {
		conversation, err := store.GetConversation(ctx, conversationID)
		switch {
		case errors.Is(err, workspace.ErrNotFound):
			// Строки нет — регистрация произойдёт при доставке по известному корню.
			conversationID = ""
		case err != nil:
			return err
		default:
			origin, ok := matrixOriginForTurn(conversation, "matrix")
			if !ok || conversation.OwnerID != thread.OwnerID || origin.RoomID != thread.RoomID ||
				origin.RootEventID != thread.RootEventID || origin.BotID != thread.BotID {
				return workspace.ErrConflict
			}
			organizationID = conversation.OrganizationID
		}
	}
	payload, err := json.Marshal(conversationMessagePayload{
		Text: body, Channel: "matrix", Address: thread.RoomID, Thread: thread.RootEventID,
		MatrixBotID: thread.BotID, MatrixOwnerID: thread.OwnerID, MatrixSender: sender,
		MatrixTransactionID: txnID, Notice: true,
		NoticeProject: request.Project, NoticeAgentID: request.AgentID, NoticeRunID: request.RunID,
	})
	if err != nil {
		return err
	}
	// Идемпотентность по txn id: повтор после неясного сбоя не создаёт вторую доставку.
	return store.EnqueueConversationOutboxEvent(ctx, &workspace.ConversationOutboxEvent{
		ID: txnID, OrganizationID: organizationID, ConversationID: conversationID,
		EventType: workspace.OutboxConversationMessage, Payload: payload,
	})
}

// Проверяем сохранённую пару владельца и Matrix-отправителя по текущим настройкам.
func (l *channelInboundLoop) matrixSenderAuthorized(ctx context.Context, owner, room, sender string) (bool, error) {
	users, err := l.store.ListUsers(ctx)
	if err != nil {
		return false, err
	}
	for _, user := range users {
		if user.ID != owner {
			continue
		}
		if _, persisted := l.store.(*workspace.Store); persisted && !user.Active {
			return false, nil
		}
		for _, channel := range user.Channels {
			if channel.Type == "matrix" && channel.Enabled && channel.Address == room && channel.SenderID == sender {
				return true, nil
			}
		}
		break
	}
	return false, nil
}

func (l *channelInboundLoop) sendMatrixTextWithTransaction(ctx context.Context, settings map[string]string, room, body, thread, txnID string) (string, error) {
	poster, ok := l.driver.(interface {
		SendTextWithTransaction(context.Context, *http.Client, map[string]string, string, string, string, string) (string, error)
	})
	if !ok {
		return "", errors.New("matrix delivery requires a transaction ID")
	}
	receipt, err := poster.SendTextWithTransaction(ctx, l.httpClient, settings, room, body, thread, txnID)
	if err == nil && receipt == "" {
		return "", errors.New("matrix did not return an event ID")
	}
	return receipt, err
}

func (l *channelInboundLoop) recordMatrixReplyReceipt(ctx context.Context, payload conversationMessagePayload, receipt string) error {
	store, ok := l.store.(interface {
		AppendConversationMessage(context.Context, *workspace.ConversationMessage) (workspace.ConversationMessage, bool, error)
	})
	if !ok || receipt == "" {
		return errors.New("matrix reply requires a durable event ID")
	}
	origin := matrixConversationOrigin{RoomID: payload.Address, BotID: payload.MatrixBotID, RootEventID: payload.Thread}
	conversationID := origin.conversationID()
	content, err := json.Marshal(map[string]string{"text": payload.Text})
	if err != nil {
		return err
	}
	// Маркер отличает квитанцию от записи уведомления (deliverMatrixNotice):
	// текст ответа уже лежит в истории как conversation_turn, и UI не должен
	// показывать его дважды — matrixTurnHistory пропускает квитанцию и так.
	marker, err := json.Marshal(map[string]string{matrixReplyReceiptKey: payload.SourceMessageID})
	if err != nil {
		return err
	}
	// Сохраняем выданный Matrix ID до завершения доставки, чтобы принять обычный Reply на ответ бота.
	_, _, err = store.AppendConversationMessage(ctx, &workspace.ConversationMessage{
		ID: stableConversationMessageID("matrix-bot", conversationID, receipt), ConversationID: conversationID,
		SenderType: "agent", SenderID: origin.BotID, Content: content, Status: "completed",
		Source: matrixThreadSource(origin.BotID, origin.RoomID), SourceMessageID: receipt, SourceThreadID: origin.RootEventID,
		Metadata: marker,
	})
	return err
}
