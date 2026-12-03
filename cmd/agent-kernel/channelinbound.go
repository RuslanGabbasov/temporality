package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/presentation"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
	"go.temporal.io/api/serviceerror"
)

// channelInboundLoop turns a two-way channel driver into inbound routing: it
// long-polls the driver's poller and maps chat replies back into paused runs
// via the same Approval signal the web inbox uses — one loop per driver with
// a poller, no channel-specific code here. Transport settings are reloaded
// every cycle, so admin changes take effect without a restart; when the
// channel is not configured the loop idles and re-checks. The cursor and the
// account identity survive restarts in workspace_channel_cursor.
//
// Security note (MVP): matching is per chat — anyone in the recipient's chat
// answers on the owner's behalf. Finer sender verification (channel identity
// mapping to workspace users) arrives with the intake pipeline
// (docs/inbound-messages.md).
type channelInboundLoop struct {
	driver     agent.ChannelDriver
	poller     agent.ChannelPoller
	httpClient *http.Client
	settings   func(context.Context) (agent.ChannelSettings, error)
	store      channelInboundStore
	// resolveRun returns the run's live state: the stored row alone stays
	// "started" forever (the AgentRun workflow does not write its result
	// back), so the answer watcher needs the Temporal resolver to ever see a
	// terminal status and the answer. nil (tests) falls back to the raw row.
	resolveRun func(ctx context.Context, project, runID string) (workspace.Run, error)
	// journal returns the run's journal events, oldest first (one page per
	// call). The watcher tails them to announce phase changes in the chat —
	// the typing marker alone says nothing about what is happening or how
	// long is left. nil (tests) disables progress updates.
	journal  func(ctx context.Context, runID string) ([]observation.Event, error)
	sourceID string
	log      *slog.Logger
	// signal routes one approval into a waiting workflow; production wraps
	// temporal SignalWorkflow, tests record calls.
	signal func(ctx context.Context, workflowID string, approval agent.Approval) error
	// intake starts the intake run for a fresh initiative message from an
	// identified sender and returns its run id; nil disables the intake
	// pipeline (messages are still recorded and rejected, never lost).
	intake func(ctx context.Context, message agent.InboundMessage, senderUserID string) (string, error)
	// turn runs one lead-agent conversational turn for a runtime-first chat
	// (docs/conversational-runtime.md Phase 7); nil keeps every message on the
	// legacy intake dispatch.
	turn func(ctx context.Context, conversation workspace.Conversation, history []workspace.ConversationMessage, tokenKey string, directives []string) (string, error)
	// classifyFor builds the level-2 fast-model stage for one conversation
	// (docs/conversational-runtime.md §11.1): the classifier is bound to the
	// talk's lead agent (its model serves the classification); nil degrades
	// routing to the deterministic level only.
	classifyFor func(conversation workspace.Conversation, lead workspace.Agent) ConversationMessageClassifier
	// emit journals one intake.* event (docs/inbound-messages.md §11); nil
	// drops events (tests).
	emit func(ctx context.Context, eventType string, message agent.InboundMessage, senderUserID string, data map[string]any)
	// note routes a user note into a live run's workflow (the UI's
	// "дополнение" mechanism); nil disables the follow-up-while-running path
	// (tests).
	note      func(ctx context.Context, workflowID string, note agent.UserNote) error
	cancelRun func(ctx context.Context, workflowID string) error
	// events receives hitl.verdict.recorded emissions when a channel reply
	// answers a human request (specs/quality-loop.md §9); nil disables them
	// (tests run without an outbox).
	events hitlOutbox
	// intakeEnabled gates the pipeline: messages are still deduplicated and
	// recorded when off, but no run starts and no rejection is delivered.
	intakeEnabled bool
	// ratePerHour caps how many initiative messages one sender may push per
	// hour (docs/inbound-messages.md §12 phase 4); 0 disables the check.
	ratePerHour int
	// widgetThrottle state: interaction budget per sender (5 per window),
	// mirroring the transport's own widget query cap (Bot API 10.4). A pointer
	// because the loop struct is value-copied per webhook routing pass — the
	// budget must not copy a lock (telegram is a poller, so copies never
	// contend; the pointer only keeps vet honest).
	widgetThrottleState *interactionBudget
	// shadowBroken latches the shadow recorder off after a persistence error
	// (missing 0046 migration): one warn, then the loop stops paying for it.
	// A pointer like widgetThrottleState — the loop struct is value-copied per
	// webhook routing pass and must not copy a lock.
	shadowBroken *atomic.Bool

	cursor            string // opaque driver cursor; "" → fresh start (bounded history)
	identityKey       string // persisted cursor scope
	matrixSettingsKey string // fingerprint of the credentials verified by whoami
	selfID            string // the channel account's own identity; never matched
}

// interactionBudget is the per-sender sliding-window counter.
type interactionBudget struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

// channelInboundStore is the workspace surface the loop needs; *workspace.Store
// satisfies it, tests provide fakes.
type channelInboundStore interface {
	ListHumanRequests(ctx context.Context, project, status, resolvedUser string, onlyOpen bool) ([]workspace.HumanRequest, error)
	ListOpenHumanRequestDeliveries(ctx context.Context) ([]workspace.HumanRequestDelivery, error)
	AnswerHumanRequest(ctx context.Context, id, response, answeredBy string) (workspace.HumanRequest, bool, error)
	CancelHumanRequest(ctx context.Context, id, actor string) error
	SetHumanRequestThreadRef(ctx context.Context, id, threadRef string) error
	ListUsers(ctx context.Context) ([]workspace.User, error)
	ListOrgUnits(ctx context.Context) ([]workspace.OrgUnit, error)
	RecordAccessAudit(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error
	ChannelCursor(ctx context.Context, channel string) (workspace.ChannelCursor, error)
	SaveChannelCursor(ctx context.Context, channel string, cursor workspace.ChannelCursor) error
	InsertInboundMessage(ctx context.Context, m *workspace.InboundMessage) (bool, error)
	UpdateInboundMessage(ctx context.Context, id string, u workspace.InboundMessageUpdate) error
	ListRoutedInboundMessages(ctx context.Context, senderUserID string, limit int) ([]workspace.InboundMessage, error)
	GetRun(ctx context.Context, id string) (workspace.Run, error)
	CountInboundMessagesSince(ctx context.Context, senderUserID string, since time.Time) (int, error)
	// Artifact review rounds (docs/artifact-lifecycle.md §6 Phase 2): replies
	// matched to an orphan-run review row resolve the round instead of a run.
	GetArtifactReview(ctx context.Context, reviewID string) (workspace.ArtifactReview, error)
	ResolveArtifactReview(ctx context.Context, reviewID string, entries []string, decidedBy string, approve bool, comment string) (workspace.ArtifactReview, workspace.Artifact, error)
	// Presentation Engine (docs/presentation-engine.md §9.3): the answer
	// watcher delivers the run's published visuals as channel-appropriate
	// static renders.
	ListPresentationsByRun(ctx context.Context, runID string, limit int) ([]workspace.Presentation, error)
	// Interactive surfaces (docs/interactive-HITL.md Этап D + widgets): the
	// callback router needs the ask row itself (option labels, schema), the
	// widget router advances the authoritative widget state.
	GetHumanRequest(ctx context.Context, id string) (workspace.HumanRequest, error)
	GetChannelWidget(ctx context.Context, channel, chatID, messageID string) (workspace.ChannelWidget, error)
	SaveChannelWidgetState(ctx context.Context, channel, chatID, messageID string, state json.RawMessage) error
}

type conversationInteractionProjector interface {
	ResolveConversationSource(context.Context, string, string, string) (workspace.Conversation, error)
	CreateConversation(context.Context, *workspace.Conversation) error
	BindConversationSource(context.Context, string, string, string, string) error
	UpsertConversationInteraction(context.Context, workspace.ConversationInteraction) error
	SetConversationInteractionStatus(context.Context, string, string, string, string) error
}

// run cycles until the context is cancelled. A cycle error is logged and the
// loop backs off briefly; the returned delay also paces idle re-checks. The
// cursor is loaded once so restarts continue where the loop left off.
func (l *channelInboundLoop) run(ctx context.Context) {
	if stored, err := l.store.ChannelCursor(ctx, l.driver.Type()); err != nil {
		l.log.Warn("channel cursor load", "channel", l.driver.Type(), "error", err)
	} else {
		l.cursor, l.identityKey = stored.Cursor, stored.Identity
	}
	for ctx.Err() == nil {
		delay, err := l.cycle(ctx)
		if err != nil {
			l.log.Warn("channel inbound", "channel", l.driver.Type(), "error", err)
			if delay < 5*time.Second {
				delay = 5 * time.Second
			}
		}
		if !sleepContext(ctx, delay) {
			return
		}
	}
}

// cycle performs one configuration check + poll pass and returns how long to
// wait before the next one. Zero delay means: loop straight into the next
// long-poll.
func (l *channelInboundLoop) cycle(ctx context.Context) (time.Duration, error) {
	// Same precedence as delivery (Activities.transports): database overlay
	// over env; a loader error degrades to env rather than silencing replies.
	settings := agent.ChannelSettingsFromEnv()
	if l.settings != nil {
		if stored, err := l.settings(ctx); err == nil {
			settings = stored.OverlayEnv()
		}
	}
	channelSettings := settings.Channels[l.driver.Type()]
	if !l.driver.IsConfigured(channelSettings) {
		return 30 * time.Second, nil // channel not configured; the admin may enable it live
	}
	if l.driver.Type() == "matrix" {
		if err := l.refreshMatrixIdentity(ctx, channelSettings); err != nil {
			return 30 * time.Second, err
		}
	} else if key := agent.ChannelFingerprint(channelSettings); key != l.identityKey {
		// Different account (credentials changed): the cursor belongs to
		// another stream and the cached self identity is stale.
		l.identityKey = key
		l.selfID = ""
		if l.cursor != "" {
			l.cursor = ""
			l.saveCursor(ctx)
		}
	}
	if l.selfID == "" {
		// The account's own sent questions come back through the poll; without
		// its identity they would match themselves. Fail safe: no self, no
		// processing.
		selfID, err := l.poller.Self(ctx, l.httpClient, channelSettings)
		if err != nil {
			return 30 * time.Second, fmt.Errorf("%s self: %w", l.driver.Type(), err)
		}
		l.selfID = selfID
		l.log.Info("channel inbound listening", "channel", l.driver.Type(), "self", selfID)
	}
	messages, next, err := l.poller.Poll(ctx, l.httpClient, channelSettings, l.cursor)
	if err != nil {
		return 5 * time.Second, fmt.Errorf("%s poll: %w", l.driver.Type(), err)
	}
	if !l.routeMessages(ctx, messages, channelSettings) {
		if l.driver.Type() == "matrix" {
			// Poller продвигает внутренний курсор до сохранения сообщений.
			l.poller = l.driver.Poller()
		}
		return 5 * time.Second, errors.New("channel messages were not durably routed; cursor retained for retry")
	}
	if next != l.cursor {
		l.cursor = next
		l.saveCursor(ctx)
	}
	return 0, nil
}

func (l *channelInboundLoop) refreshMatrixIdentity(ctx context.Context, settings map[string]string) error {
	key := agent.ChannelFingerprint(settings)
	if l.selfID != "" && key == l.matrixSettingsKey {
		return nil
	}
	botID, err := l.poller.Self(ctx, l.httpClient, settings)
	if err != nil {
		return fmt.Errorf("matrix self: %w", err)
	}
	homeserver := strings.TrimRight(strings.TrimSpace(settings["homeserver"]), "/")
	scope := "matrix:" + stableConversationKey(homeserver, botID)
	// Курсор относится к аккаунту на сервере. Старый fingerprint принимаем при первом запуске с прежними настройками.
	if scope != l.identityKey && key != l.identityKey {
		l.cursor = ""
	}
	l.poller = l.driver.Poller()
	l.selfID, l.identityKey, l.matrixSettingsKey = botID, scope, key
	l.saveCursor(ctx)
	l.log.Info("channel inbound listening", "channel", l.driver.Type(), "self", botID)
	return nil
}

// routeMessages sends one batch of normalized inbound messages through the
// shared pipeline: replies match open asks first, everything else enters the
// intake pipeline (docs/channels.md §5). The poll cycle and the webhook
// receiver both land here — one routing core, two feeds.
func (l *channelInboundLoop) routeMessages(ctx context.Context, messages []agent.InboundMessage, channelSettings map[string]string) bool {
	asks, users, senders, err := l.openAsks(ctx)
	if err != nil {
		l.log.Warn("load open asks", "channel", l.driver.Type(), "error", err)
		return false
	}
	if l.driver.Type() == "matrix" {
		return l.routeMatrixMessages(ctx, messages, channelSettings, asks, users, senders)
	}
	// Interactive events route first and never touch the reply matching or
	// the intake pipeline: a button press is not a dialog message (a group
	// callback must not start a run).
	plain := make([]agent.InboundMessage, 0, len(messages))
	for _, message := range messages {
		switch message.Kind {
		case "", "message":
			plain = append(plain, message)
		case "callback":
			l.handleCallback(ctx, channelSettings, message)
		case "widget_query":
			l.handleWidgetQuery(ctx, channelSettings, message)
		default:
			l.log.Warn("unknown inbound kind", "channel", l.driver.Type(), "kind", message.Kind)
			plain = append(plain, message)
		}
	}
	// Persist every identified human message before reply matching, intake or
	// workflow signaling. If storage fails, keep the poll cursor unchanged so
	// the transport can redeliver the event after recovery.
	for _, message := range plain {
		if message.Sender == "" || message.Sender == l.selfID {
			continue
		}
		actorID, _, _ := agent.IdentifyInboundSender(message, senders)
		if actorID == "" {
			continue // the legacy closed-world intake path records/rejects it
		}
		if err := l.persistChannelMessage(ctx, message, actorID); err != nil {
			l.log.Warn("conversation message persistence", "channel", message.Channel, "message", message.ID, "error", err)
			return false
		}
	}
	// Reply matching runs only after the normalized event has been durably
	// appended to its conversation.
	replies := agent.MatchChannelReplies(plain, asks, users, l.selfID)
	answered := make(map[string]bool, len(replies))
	for _, reply := range replies {
		// A zombie ask (its workflow is already gone) must not consume the
		// message: routeReply closes the row and reports unconsumed, so the
		// message falls through to intake instead of dying silently in a
		// dead dialog.
		if l.routeReply(ctx, channelSettings, reply) {
			answered[reply.Message.ID] = true
		}
	}
	// Everything else is an initiative message: the intake pipeline records
	// it durably, identifies the sender (closed world) and either starts the
	// intake run or rejects politely (docs/inbound-messages.md §4–5).
	for _, message := range plain {
		if answered[message.ID] || message.Sender == "" || message.Sender == l.selfID {
			continue
		}
		l.handleIntake(ctx, message, channelSettings, senders)
	}
	return true
}

// widgetRateWindow is the interaction throttle: the transport already caps
// widget queries at 5 per 5 seconds per user; the kernel mirrors it so a
// scripted client cannot squeeze state transitions between the checks.
const widgetRateWindow = 5 * time.Second

// handleCallback routes one keyboard button press: the token carries the ask
// id and the action (`a:<id>:<idx>` option select / `a:<id>:x` cancel), the
// option label comes from the ask row — the channel never sees request data.
func (l *channelInboundLoop) handleCallback(ctx context.Context, channelSettings map[string]string, message agent.InboundMessage) {
	lang := "" // refined from the ask row below (the token itself is opaque)
	ack := func(text string) {
		responder, ok := l.driver.(agent.CallbackResponder)
		if !ok || message.QueryID == "" {
			return
		}
		ackCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := responder.AnswerCallback(ackCtx, l.httpClient, channelSettings, message.QueryID, text); err != nil {
			l.log.Warn("callback ack", "channel", l.driver.Type(), "error", err)
		}
	}
	requestID, action, ok := parseAskToken(message.CallbackData)
	if !ok {
		ack(agent.ChannelText(lang, "callback_bad"))
		return
	}
	row, err := l.store.GetHumanRequest(ctx, requestID)
	if err != nil || row.Status != workspace.HumanStatusPending {
		// Closed (answered elsewhere, expired, zombie) — the tap must not
		// resurrect it; the user hears that immediately.
		ack(agent.ChannelText(lang, "callback_closed"))
		return
	}
	// The dialog language follows the question (the ask's language), matching
	// every other channel surface.
	lang = agent.DetectLang(row.Question)
	// The chat must be a registered address of the resolved user (closed
	// world): a button press from a foreign chat is refused, not routed.
	address := message.ChatID
	if row.ResolvedUser != "" && !l.userOwnsChat(ctx, row.ResolvedUser, address) {
		ack(agent.ChannelText(lang, "callback_bad"))
		return
	}
	cancelled := action == "x"
	response := ""
	if !cancelled {
		idx, parseErr := strconv.Atoi(action)
		if parseErr != nil || idx < 0 || idx >= len(row.Options) {
			ack(agent.ChannelText(lang, "callback_bad"))
			return
		}
		response = row.Options[idx]
	}
	ask := agent.PendingAsk{
		RequestID:        row.ID,
		RunID:            row.RunID,
		ProjectID:        row.ProjectID,
		UserID:           row.ResolvedUser,
		ThreadRef:        row.ThreadRef,
		SourceMessageRef: row.SourceMessageRef,
		CreatedAt:        row.CreatedAt,
	}
	if l.resolveAsk(ctx, ask, response, cancelled, message.Sender, address) {
		if cancelled {
			ack(agent.ChannelText(lang, "callback_cancel"))
		} else {
			ack(agent.ChannelText(lang, "callback_ok"))
		}
		l.resolveAskMessage(ctx, channelSettings, address, message.SourceMessageID, cancelled, lang)
	} else {
		ack(agent.ChannelText(lang, "callback_closed"))
	}
}

// parseAskToken splits the kernel's button token: a:<requestID>:<action>
// where action is an option index or "x" (cancel).
func parseAskToken(token string) (requestID, action string, ok bool) {
	parts := strings.SplitN(strings.TrimSpace(token), ":", 3)
	if len(parts) != 3 || parts[0] != "a" || parts[1] == "" || parts[2] == "" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// userOwnsChat checks the closed world for interactive events: the chat must
// be one of the user's enabled addresses on this channel. Best-effort: a
// lookup failure keeps the conservative answer (no ownership).
func (l *channelInboundLoop) userOwnsChat(ctx context.Context, userID, chat string) bool {
	users, err := l.store.ListUsers(ctx)
	if err != nil {
		return false
	}
	for _, user := range users {
		if user.ID != userID {
			continue
		}
		for _, channel := range user.Channels {
			if channel.Type == l.driver.Type() && channel.Enabled && channel.Address == chat {
				return true
			}
		}
	}
	return false
}

// resolveAskMessage edits the ask's message in place when the driver can:
// buttons out, verdict line in — the dialog keeps one readable story.
// Best-effort: an edit failure costs a log line, never the answer.
func (l *channelInboundLoop) resolveAskMessage(ctx context.Context, channelSettings map[string]string, address, messageID string, cancelled bool, lang string) {
	editor, ok := l.driver.(agent.MessageEditor)
	if !ok || address == "" || messageID == "" {
		return
	}
	text := agent.ChannelText(lang, "ask_resolved")
	if cancelled {
		text = agent.ChannelText(lang, "ask_cancelled")
	}
	editCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := editor.EditMessage(editCtx, l.httpClient, channelSettings, address, messageID, text, nil); err != nil {
		l.log.Warn("ask resolve edit", "channel", l.driver.Type(), "message", messageID, "error", err)
	}
}

// handleWidgetQuery advances one widget form interaction: the authoritative
// state lives in workspace_channel_widget, the widget is a dumb renderer.
// The ack answers within the transport's window; the state push re-renders
// the widget; a resolved submit enters the same approval path as a text
// reply — the workflow cannot tell the surfaces apart.
func (l *channelInboundLoop) handleWidgetQuery(ctx context.Context, channelSettings map[string]string, message agent.InboundMessage) {
	lang := ""
	ack := func(text string) {
		poster, ok := l.driver.(agent.WidgetPoster)
		if !ok || message.QueryID == "" {
			return
		}
		ackCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := poster.AnswerWidget(ackCtx, l.httpClient, channelSettings, message.QueryID, text); err != nil {
			l.log.Warn("widget ack", "channel", l.driver.Type(), "error", err)
		}
	}
	if !l.widgetThrottle(message.Sender) {
		ack(agent.ChannelText(lang, "widget_rate"))
		return
	}
	if message.CallbackData == "" || message.SourceMessageID == "" {
		ack(agent.ChannelText(lang, "widget_bad_op"))
		return
	}
	row, err := l.store.GetChannelWidget(ctx, l.driver.Type(), message.ChatID, message.SourceMessageID)
	if err != nil {
		ack(agent.ChannelText(lang, "widget_expired"))
		return
	}
	model, err := agent.ParseWidgetModel(string(row.State))
	if err != nil {
		l.log.Warn("widget state decode", "channel", l.driver.Type(), "error", err)
		ack(agent.ChannelText(lang, "widget_bad_op"))
		return
	}
	if model.State.Done {
		ack(agent.ChannelText(lang, "widget_expired"))
		return
	}
	op, err := agent.DecodeWidgetOp(message.CallbackData)
	if err != nil {
		ack(agent.ChannelText(lang, "widget_bad_op"))
		return
	}
	newModel, ackText, resolved, response, err := agent.ApplyWidgetOp(model, op)
	if err != nil {
		l.log.Warn("widget op apply", "channel", l.driver.Type(), "error", err)
		ack(agent.ChannelText(lang, "widget_bad_op"))
		return
	}
	encoded, err := newModel.Encode()
	if err != nil {
		// The user's values outgrew the widget data channel: surface the
		// hosted form (the widget message carries its button).
		l.log.Warn("widget state encode", "channel", l.driver.Type(), "error", err)
		ack("form too large — use the web form")
		return
	}
	if err := l.store.SaveChannelWidgetState(ctx, l.driver.Type(), message.ChatID, message.SourceMessageID, json.RawMessage(encoded)); err != nil {
		l.log.Warn("widget state save", "channel", l.driver.Type(), "error", err)
		ack(agent.ChannelText(lang, "widget_bad_op"))
		return
	}
	ack(ackText)
	// Push the new model: the widget re-renders values and field errors.
	if poster, ok := l.driver.(agent.WidgetPoster); ok {
		pushCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		pushErr := poster.EditWidgetData(pushCtx, l.httpClient, channelSettings, message.ChatID, message.SourceMessageID, encoded)
		cancel()
		if pushErr != nil {
			l.log.Warn("widget push", "channel", l.driver.Type(), "error", pushErr)
		}
	}
	if !resolved {
		return
	}
	// The form came through: resolve the ask exactly like a channel reply.
	askRow, err := l.store.GetHumanRequest(ctx, row.RequestID)
	if err != nil || askRow.Status != workspace.HumanStatusPending {
		return // the ask closed meanwhile; the widget already shows done
	}
	ask := agent.PendingAsk{
		RequestID:        askRow.ID,
		RunID:            askRow.RunID,
		ProjectID:        askRow.ProjectID,
		UserID:           askRow.ResolvedUser,
		ThreadRef:        askRow.ThreadRef,
		SourceMessageRef: askRow.SourceMessageRef,
		CreatedAt:        askRow.CreatedAt,
	}
	l.resolveAsk(ctx, ask, string(response), false, message.Sender, message.ChatID)
}

// widgetThrottle enforces the interaction budget (5 per window per sender).
// In-memory: the transport's own cap carries the enforcement; this is the
// politeness layer that keeps bursts from queuing state transitions.
func (l *channelInboundLoop) widgetThrottle(sender string) bool {
	if l.widgetThrottleState == nil {
		l.widgetThrottleState = &interactionBudget{hits: map[string][]time.Time{}}
	}
	l.widgetThrottleState.mu.Lock()
	defer l.widgetThrottleState.mu.Unlock()
	now := time.Now()
	fresh := l.widgetThrottleState.hits[sender][:0]
	for _, at := range l.widgetThrottleState.hits[sender] {
		if now.Sub(at) < widgetRateWindow {
			fresh = append(fresh, at)
		}
	}
	if len(fresh) >= 5 {
		l.widgetThrottleState.hits[sender] = fresh
		return false
	}
	l.widgetThrottleState.hits[sender] = append(fresh, now)
	return true
}

// saveCursor persists the loop state best-effort: a failed save costs a
// redelivery after restart, never a lost message.
func (l *channelInboundLoop) saveCursor(ctx context.Context) {
	if err := l.store.SaveChannelCursor(ctx, l.driver.Type(), workspace.ChannelCursor{Cursor: l.cursor, Identity: l.identityKey}); err != nil {
		l.log.Warn("channel cursor save", "channel", l.driver.Type(), "error", err)
	}
}

// openAsks loads open human requests delivered through this channel, the
// chat sets of their recipients and the sender-identity registry of every
// enabled channel of this type. Only asks delivered through the channel
// match: a reply in a chat answers the question that was asked there.
// Team requests (org:<unit>, docs/inbound-messages.md §8) match through their
// delivery rows: every member whose copy went out through this channel may
// answer from their own chat — the first reply wins.
func (l *channelInboundLoop) openAsks(ctx context.Context) ([]agent.PendingAsk, []agent.UserChats, []agent.UserSenderChannels, error) {
	rows, err := l.store.ListHumanRequests(ctx, "", "", "", true)
	if err != nil {
		return nil, nil, nil, err
	}
	deliveryRows, err := l.store.ListOpenHumanRequestDeliveries(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	users, err := l.store.ListUsers(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	chatsByUser := make(map[string]agent.UserChats, len(users))
	senders := make([]agent.UserSenderChannels, 0, len(users))
	for _, user := range users {
		entry := agent.UserChats{UserID: user.ID}
		senderEntry := agent.UserSenderChannels{UserID: user.ID}
		for _, channel := range user.Channels {
			if channel.Type != l.driver.Type() || strings.TrimSpace(channel.Address) == "" {
				continue
			}
			if channel.Enabled {
				entry.Chats = append(entry.Chats, channel.Address)
			}
			// Disabled rows ride along: the chat stays registered (a message
			// from the owner gets the «channel disabled» pointer, not silent
			// unregistered-room dead-air), but never matches replies.
			senderEntry.Channels = append(senderEntry.Channels, agent.SenderChannel{Address: channel.Address, SenderID: channel.SenderID, Enabled: channel.Enabled})
		}
		chatsByUser[user.ID] = entry
		senders = append(senders, senderEntry)
	}
	// Team fan-out index: which requests have delivery rows at all, and which
	// members received a copy through THIS channel (only their chats answer).
	isTeamAsk := make(map[string]bool, len(deliveryRows))
	membersOnChannel := make(map[string][]string, len(deliveryRows))
	deliveriesByRequestUser := make(map[string]map[string]workspace.HumanRequestDelivery, len(deliveryRows))
	for _, delivery := range deliveryRows {
		isTeamAsk[delivery.RequestID] = true
		if delivery.Channel == l.driver.Type() && delivery.Status == workspace.HumanDeliveryDelivered {
			membersOnChannel[delivery.RequestID] = append(membersOnChannel[delivery.RequestID], delivery.UserID)
			byUser := deliveriesByRequestUser[delivery.RequestID]
			if byUser == nil {
				byUser = map[string]workspace.HumanRequestDelivery{}
				deliveriesByRequestUser[delivery.RequestID] = byUser
			}
			byUser[delivery.UserID] = delivery
		}
	}
	asks := make([]agent.PendingAsk, 0, len(rows))
	chats := make([]agent.UserChats, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		if row.MatrixConversationID != "" {
			continue
		}
		if isTeamAsk[row.ID] {
			// One ask per member copy: a reply from any member's chat answers the
			// shared RequestID; MatchChannelReplies pairs messages latest-first and
			// stops at the first answer.
			for _, member := range membersOnChannel[row.ID] {
				entry, ok := chatsByUser[member]
				if !ok || len(entry.Chats) == 0 {
					continue
				}
				delivery := deliveriesByRequestUser[row.ID][member]
				threadRef := delivery.ThreadRef
				if threadRef == "" {
					threadRef = row.ThreadRef
				}
				sourceMessageRef := delivery.SourceMessageRef
				if sourceMessageRef == "" {
					sourceMessageRef = row.SourceMessageRef
				}
				asks = append(asks, agent.PendingAsk{
					RequestID:        row.ID,
					RunID:            row.RunID,
					ProjectID:        row.ProjectID,
					UserID:           member,
					ThreadRef:        threadRef,
					SourceMessageRef: sourceMessageRef,
					CreatedAt:        row.CreatedAt,
				})
				if !seen[member] {
					seen[member] = true
					chats = append(chats, entry)
				}
			}
			continue
		}
		if row.Channel != l.driver.Type() || row.ResolvedUser == "" {
			continue
		}
		entry, ok := chatsByUser[row.ResolvedUser]
		if !ok || len(entry.Chats) == 0 {
			continue
		}
		asks = append(asks, agent.PendingAsk{
			RequestID:        row.ID,
			RunID:            row.RunID,
			ProjectID:        row.ProjectID,
			UserID:           row.ResolvedUser,
			ThreadRef:        row.ThreadRef,
			SourceMessageRef: row.SourceMessageRef,
			CreatedAt:        row.CreatedAt,
		})
		if !seen[row.ResolvedUser] {
			seen[row.ResolvedUser] = true
			chats = append(chats, entry)
		}
	}
	l.projectPendingInteractions(ctx, rows, asks, chatsByUser)
	return asks, chats, senders, nil
}

// projectPendingInteractions mirrors open domain operations into the
// conversation addressed by each recipient's transport chat. The legacy
// HumanRequest / ArtifactReview rows remain authoritative for resolution.
func (l *channelInboundLoop) projectPendingInteractions(ctx context.Context, rows []workspace.HumanRequest, asks []agent.PendingAsk, chatsByUser map[string]agent.UserChats) {
	projector, ok := l.store.(conversationInteractionProjector)
	if !ok {
		return
	}
	requests := make(map[string]workspace.HumanRequest, len(rows))
	for _, row := range rows {
		requests[row.ID] = row
	}
	for _, ask := range asks {
		row, ok := requests[ask.RequestID]
		if !ok {
			continue
		}
		interactionType, objectType, objectID := "human_request", "human_request", row.ID
		var targetVersion *int
		if reviewID, isReview := artifactReviewFromRequestRun(row.RunID); isReview {
			interactionType, objectType, objectID = "artifact_review", "artifact_review", reviewID
			if reviews, ok := l.store.(interface {
				GetArtifactReview(context.Context, string) (workspace.ArtifactReview, error)
			}); ok {
				if review, err := reviews.GetArtifactReview(ctx, reviewID); err == nil {
					version := review.ArtifactVersion
					targetVersion = &version
				}
			}
		}
		for _, chatID := range chatsByUser[ask.UserID].Chats {
			conversation, err := projector.ResolveConversationSource(ctx, "", l.driver.Type(), chatID)
			if errors.Is(err, workspace.ErrNotFound) {
				conversationID := stableConversationID(l.driver.Type(), chatID)
				candidate := &workspace.Conversation{ID: conversationID, OwnerID: ask.UserID}
				if createErr := projector.CreateConversation(ctx, candidate); createErr != nil && !errors.Is(createErr, workspace.ErrConflict) {
					l.log.Warn("channel interaction conversation create", "channel", l.driver.Type(), "operation", ask.RequestID, "error", createErr)
					continue
				}
				if bindErr := projector.BindConversationSource(ctx, "", l.driver.Type(), chatID, conversationID); bindErr != nil && !errors.Is(bindErr, workspace.ErrConflict) {
					l.log.Warn("channel interaction conversation bind", "channel", l.driver.Type(), "operation", ask.RequestID, "error", bindErr)
					continue
				}
				conversation, err = projector.ResolveConversationSource(ctx, "", l.driver.Type(), chatID)
			}
			if err != nil {
				l.log.Warn("channel interaction conversation resolve", "channel", l.driver.Type(), "operation", ask.RequestID, "error", err)
				continue
			}
			interaction := workspace.ConversationInteraction{
				// The id hashes the SAME natural key the upsert conflicts on
				// (type, object, conversation) — not just (type, object). The
				// shorter hash made the same ask in a second chat of the same
				// user arrive with an id that already exists under another
				// conversation: the triple conflicts never fire, the primary
				// key does, and the inbound loop re-projected the failure on
				// every pass — the postgres container wrote a 92G json log in
				// a day and a half (the «disk is melting» incident).
				ID:              "interaction-" + stableConversationKey(interactionType, objectID, conversation.ID),
				ConversationID:  conversation.ID,
				InteractionType: interactionType, DomainObjectType: objectType, DomainObjectID: objectID,
				TargetVersion: targetVersion, AssignedTo: ask.UserID, Status: "pending", SourceMessageID: ask.SourceMessageRef,
			}
			if err := projector.UpsertConversationInteraction(ctx, interaction); err != nil {
				l.log.Warn("channel interaction projection", "channel", l.driver.Type(), "operation", ask.RequestID, "error", err)
			}
		}
	}
}

func (l *channelInboundLoop) setConversationInteractionStatus(ctx context.Context, chatID, interactionType, domainObjectID, status string) {
	projector, ok := l.store.(conversationInteractionProjector)
	if !ok {
		return
	}
	conversation, err := projector.ResolveConversationSource(ctx, "", l.driver.Type(), chatID)
	if err != nil {
		if !errors.Is(err, workspace.ErrNotFound) {
			l.log.Warn("channel interaction resolve for status", "channel", l.driver.Type(), "object", domainObjectID, "error", err)
		}
		return
	}
	if err := projector.SetConversationInteractionStatus(ctx, conversation.ID, interactionType, domainObjectID, status); err != nil && !errors.Is(err, workspace.ErrNotFound) {
		l.log.Warn("channel interaction status", "channel", l.driver.Type(), "object", domainObjectID, "status", status, "error", err)
	}
}

// routeReply signals the waiting workflow and closes the human request row.
// The signal goes first: resuming the run is the point. A transient signal
// failure keeps the row open — the workflow is still waiting and a later
// retry may yet deliver the answer. When the workflow is GONE (not found /
// already completed) resolveAsk closes the zombie row and returns false: the
// message re-enters intake as a fresh one instead of dying silently in a
// dead dialog, and the dialog hears the question is dead.
// File replies are downloaded into the project workspace first, so the
// resumed run — and every agent in the project — can read the attachment by
// path.
// uiURL resolves the public UI URL best-effort: a nil loader (tests) or a
// store error leaves it empty and notices degrade to their plain variants.
func (l *channelInboundLoop) uiURL(ctx context.Context) string {
	if l.settings == nil {
		return ""
	}
	stored, err := l.settings(ctx)
	if err != nil {
		return ""
	}
	return stored.UIURL
}

func (l *channelInboundLoop) routeReply(ctx context.Context, channelSettings map[string]string, reply agent.ChannelReply) bool {
	// The reply is consumed — the sender gets the read mark now, not when the
	// resumed run eventually answers.
	l.markRead(ctx, channelSettings, reply.Message.ChatID, reply.Message.ID)
	// A threaded reply pins the conversation thread on the ask when it has
	// none yet (docs/channels.md §9): the rest of the thread matches exactly,
	// and follow-up questions of the run join it. Best-effort — a failed pin
	// only costs the exact-match fast path, never the answer itself.
	threadRef := reply.Message.SourceThreadID
	if threadRef == "" {
		threadRef = reply.Message.ReplyTo
	}
	if threadRef != "" {
		if err := l.store.SetHumanRequestThreadRef(ctx, reply.Ask.RequestID, threadRef); err != nil && !errors.Is(err, workspace.ErrNotFound) {
			l.log.Warn("channel reply pin thread", "channel", l.driver.Type(), "operation", reply.Ask.RequestID, "error", err)
		}
	}
	if reply.Message.ReplyTo != "" && reply.Ask.SourceMessageRef == "" {
		if setter, ok := l.store.(interface {
			SetHumanRequestSourceMessageRef(context.Context, string, string) error
		}); ok {
			if err := setter.SetHumanRequestSourceMessageRef(ctx, reply.Ask.RequestID, reply.Message.ReplyTo); err != nil && !errors.Is(err, workspace.ErrNotFound) {
				l.log.Warn("channel reply pin source message", "channel", l.driver.Type(), "operation", reply.Ask.RequestID, "error", err)
			}
		}
	}
	// Orphan-run rows are artifact review rounds (docs/artifact-lifecycle.md
	// §6 Phase 2): the round resolves through the store, not through a run.
	// The review router owns consumption: a recognized decision (or an
	// explicit cancel) closes the round, any other text falls through to
	// intake as ordinary chat.
	if reviewID, ok := artifactReviewFromRequestRun(reply.Ask.RunID); ok {
		return l.routeArtifactReviewReply(ctx, channelSettings, l.uiURL(ctx), reply, reviewID)
	}
	response := truncateForLog(reply.Message.Text, 4000)
	if len(reply.Message.Files) > 0 {
		saved, err := l.saveProjectFiles(ctx, reply.Ask.ProjectID, reply.Message.Files)
		if err != nil {
			l.log.Warn("channel inbound file", "channel", l.driver.Type(), "operation", reply.Ask.RequestID, "error", err)
			response = "[File could not be received: " + err.Error() + "] " + response
		} else {
			response = strings.TrimSpace("[Attached file: " + saved + "] " + response)
		}
	}
	consumed := l.resolveAsk(ctx, reply.Ask, response, reply.Cancelled, reply.Message.Sender, reply.Message.ChatID)
	if !consumed {
		// Zombie ask: the workflow is gone, the row was closed, and the
		// message re-enters intake as a fresh one — tell the dialog why.
		l.sendRoomNotice(ctx, channelSettings, reply.Message.ChatID,
			agent.ChannelText(agent.DetectLang(response), "notice_ask_dead"))
	}
	return consumed
}

// resolveAsk is the shared answer core for every interactive surface (text
// reply, keyboard button, widget submit): one approval signal into the
// waiting workflow, one row closure, one audit record — the surface never
// leaks into the workflow's view. Returns whether the answer was consumed
// (a signal failure keeps the ask open for retry, a zombie closes it).
func (l *channelInboundLoop) resolveAsk(ctx context.Context, ask agent.PendingAsk, response string, cancelled bool, sender, chat string) bool {
	actor := ask.UserID // anyone in the chat answers as the chat owner (MVP)
	approval := agent.Approval{
		OperationID: ask.RequestID,
		Approved:    !cancelled,
		ActorID:     actor,
		Response:    response,
	}
	workflowID := agent.WorkflowID(l.sourceID, ask.ProjectID, ask.RunID)
	if err := l.signal(ctx, workflowID, approval); err != nil {
		// A finished workflow (timeout race) is expected: the row is already
		// expired and the run moved on — nothing to route.
		detail := strings.ToLower(err.Error())
		if strings.Contains(detail, "not found") || strings.Contains(detail, "already completed") {
			l.log.Info("channel reply arrived after run ended", "channel", l.driver.Type(), "operation", ask.RequestID, "run", ask.RunID)
			// The run is gone but the ask row survived it (a crash, a rebuild,
			// a close activity that never ran). Close the zombie durably —
			// otherwise every later message of this chat matches it, dies here
			// and the sender hears nothing.
			if cErr := l.store.CancelHumanRequest(ctx, ask.RequestID, "system-sweep"); cErr != nil && !errors.Is(cErr, workspace.ErrNotFound) {
				l.log.Warn("channel reply close zombie ask", "channel", l.driver.Type(), "operation", ask.RequestID, "error", cErr)
			}
			return false
		}
		l.log.Warn("channel reply signal", "channel", l.driver.Type(), "operation", ask.RequestID, "run", ask.RunID, "error", err)
		return true // consumed: the ask is still live, the row keeps waiting
	}
	if cancelled {
		if err := l.store.CancelHumanRequest(ctx, ask.RequestID, actor); err != nil && !errors.Is(err, workspace.ErrNotFound) {
			l.log.Warn("channel reply cancel request", "operation", ask.RequestID, "error", err)
		} else {
			l.setConversationInteractionStatus(ctx, chat, "human_request", ask.RequestID, "cancelled")
		}
	} else if row, transitioned, err := l.store.AnswerHumanRequest(ctx, ask.RequestID, response, actor); err == nil {
		// Terminal transition with a verdict → hitl.verdict.recorded
		// (specs/quality-loop.md §9) through the durable outbox. A reply that
		// lost the race (the web answer already closed the row) stays silent.
		if transitioned {
			emitHitlVerdict(ctx, l.events, row)
			l.setConversationInteractionStatus(ctx, chat, "human_request", ask.RequestID, "answered")
		}
	} else if !errors.Is(err, workspace.ErrNotFound) {
		l.log.Warn("channel reply answer request", "operation", ask.RequestID, "error", err)
	}
	action := workspace.AuditHumanAnswered
	if cancelled {
		action = workspace.AuditHumanCancelled
	}
	if err := l.store.RecordAccessAudit(ctx, actor, action, "human_request", ask.RequestID, map[string]any{
		"run_id":  ask.RunID,
		"project": ask.ProjectID,
		"channel": l.driver.Type(),
		"sender":  sender,
		"chat":    chat,
	}); err != nil {
		l.log.Warn("channel reply audit", "operation", ask.RequestID, "error", err)
	}
	l.log.Info("channel reply routed", "channel", l.driver.Type(), "operation", ask.RequestID, "run", ask.RunID, "sender", sender, "cancelled", cancelled)
	return true
}

// markRead gives the sender the dialog's read mark (matrix m.read receipt):
// the message was received and taken into processing. Driver-optional and
// best-effort — a failed receipt costs nothing downstream.
func (l *channelInboundLoop) markRead(ctx context.Context, channelSettings map[string]string, room, eventID string) {
	marker, ok := l.driver.(agent.ReadMarker)
	if !ok || room == "" || eventID == "" {
		return
	}
	markCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := marker.MarkRead(markCtx, l.httpClient, channelSettings, room, eventID); err != nil {
		l.log.Warn("channel read receipt", "channel", l.driver.Type(), "message", eventID, "error", err)
	}
}

// handleIntake is the intake pipeline entry (docs/inbound-messages.md §4–5):
// dedup → closed-world sender identification → intake run or polite
// rejection. The row is durable before anything side-effecting happens, so a
// crash between here and the workflow start leaves a recorded message the
// operator can replay instead of a silently lost task.
func (l *channelInboundLoop) handleIntake(ctx context.Context, message agent.InboundMessage, channelSettings map[string]string, senders []agent.UserSenderChannels) {
	body := truncateForLog(message.Text, 8000)
	if message.Encrypted && body == "" {
		body = "[m.room.encrypted]"
	}
	row := &workspace.InboundMessage{
		ID:        workspace.InboundMessageID(message.Channel, message.ID),
		Channel:   message.Channel,
		MessageID: message.ID,
		SenderRaw: message.Sender,
		Room:      message.ChatID,
		Body:      body,
		Status:    workspace.InboundStatusReceived,
	}
	inserted, err := l.store.InsertInboundMessage(ctx, row)
	if err != nil {
		// A storage failure must not block the cursor: log and skip. The
		// message redelivers only if the channel replays it; losing it to a
		// DB outage is the same tradeoff replies already make.
		l.log.Warn("intake insert", "channel", l.driver.Type(), "message", message.ID, "error", err)
		return
	}
	if !inserted {
		return // duplicate delivery — already processed or being processed
	}
	// An unreadable payload (matrix E2EE): the transport is plaintext and can
	// never process it. Refuse it loudly — silently dropping encrypted events
	// made an E2EE-enabled room look like a dead bot for that user while
	// everyone in unencrypted rooms got answers.
	if message.Encrypted {
		senderUserID, roomRegistered, _ := agent.IdentifyInboundSender(message, senders)
		_ = l.store.UpdateInboundMessage(ctx, row.ID, workspace.InboundMessageUpdate{Status: workspace.InboundStatusRejected, SenderUserID: senderUserID})
		if l.emit != nil {
			l.emit(ctx, "intake.rejected", message, senderUserID, map[string]any{"reason": "encrypted_unsupported"})
		}
		if roomRegistered && l.intakeEnabled {
			l.sendRoomNotice(ctx, channelSettings, message.ChatID,
				agent.ChannelText(agent.DetectLang(message.Text), "notice_encrypted"))
		}
		l.log.Warn("intake rejected: encrypted message cannot be read (E2EE unsupported)", "channel", l.driver.Type(), "message", message.ID, "sender", message.Sender, "room", message.ChatID)
		return
	}
	senderUserID, roomRegistered, channelDisabled := agent.IdentifyInboundSender(message, senders)
	if senderUserID == "" {
		// Closed world: an initiative message from anyone but the registered
		// identity of the room owner never creates work. A registered room
		// gets a polite pointer to the app; an unregistered room stays silent
		// (recording replies to every room the bot sits in would be spam).
		reason := "unknown_sender"
		if !roomRegistered {
			reason = "unregistered_room"
		}
		_ = l.store.UpdateInboundMessage(ctx, row.ID, workspace.InboundMessageUpdate{Status: workspace.InboundStatusRejected})
		if l.emit != nil {
			l.emit(ctx, "intake.rejected", message, "", map[string]any{"reason": reason})
		}
		if roomRegistered && l.intakeEnabled {
			l.sendRoomNotice(ctx, channelSettings, message.ChatID,
				agent.ChannelText(agent.DetectLang(message.Text), "notice_room_owner"))
		}
		l.log.Info("intake rejected", "channel", l.driver.Type(), "message", message.ID, "reason", reason, "sender", message.Sender)
		return
	}
	// The channel's owner writing from a surface they DISABLED in their
	// profile: identity still matches, but no new work starts from a switched-
	// off channel. The refusal must never be silent — a disabled channel met
	// with dead-air reads as «the service stopped processing everything»
	// (the report that motivated this branch), so the owner hears exactly
	// what happened and how to fix it.
	if channelDisabled {
		_ = l.store.UpdateInboundMessage(ctx, row.ID, workspace.InboundMessageUpdate{Status: workspace.InboundStatusRejected, SenderUserID: senderUserID})
		if l.emit != nil {
			l.emit(ctx, "intake.rejected", message, senderUserID, map[string]any{"reason": "channel_disabled"})
		}
		_ = l.store.RecordAccessAudit(ctx, senderUserID, workspace.AuditIntakeRejected, "inbound_message", row.ID, map[string]any{
			"reason": "channel_disabled", "channel": l.driver.Type(), "chat": message.ChatID,
		})
		if l.intakeEnabled {
			l.sendRoomNotice(ctx, channelSettings, message.ChatID,
				agent.ChannelText(agent.DetectLang(message.Text), "notice_channel_disabled"))
		}
		l.log.Info("intake rejected", "channel", l.driver.Type(), "message", message.ID, "reason", "channel_disabled", "sender", message.Sender)
		return
	}
	_ = l.store.UpdateInboundMessage(ctx, row.ID, workspace.InboundMessageUpdate{SenderUserID: senderUserID})
	// Sender rate limit (docs/inbound-messages.md §12 phase 4): a flooding
	// sender gets a polite refusal instead of a queue of intake runs — every
	// message burns an agent turn and a model call. The count includes this
	// row, so the limit is "messages per hour", not "messages plus one".
	if l.ratePerHour > 0 {
		if sent, cErr := l.store.CountInboundMessagesSince(ctx, senderUserID, time.Now().UTC().Add(-time.Hour)); cErr == nil && sent > l.ratePerHour {
			_ = l.store.UpdateInboundMessage(ctx, row.ID, workspace.InboundMessageUpdate{Status: workspace.InboundStatusRejected})
			if l.emit != nil {
				l.emit(ctx, "intake.rejected", message, senderUserID, map[string]any{"reason": "rate_limited"})
			}
			_ = l.store.RecordAccessAudit(ctx, senderUserID, workspace.AuditIntakeRejected, "inbound_message", row.ID, map[string]any{
				"reason": "rate_limited", "messages_last_hour": sent, "limit": l.ratePerHour,
			})
			l.sendRoomNotice(ctx, channelSettings, message.ChatID,
				agent.ChannelText(agent.DetectLang(message.Text), "notice_rate_limit", l.ratePerHour))
			l.log.Info("intake rate limited", "channel", l.driver.Type(), "message", message.ID, "sender", senderUserID, "sent", sent)
			return
		}
	}
	if l.emit != nil {
		l.emit(ctx, "intake.received", message, senderUserID, nil)
	}
	// The message is accepted into processing — the sender gets the read mark
	// now, long before the answer lands.
	l.markRead(ctx, channelSettings, message.ChatID, message.ID)
	// A follow-up written while the sender's routed run is still live is a user
	// note, not a new task: the workflow drains it at the nearest turn boundary
	// and steers the working agent. Files ride along into the project's inbox.
	// Only a message with no live run of one's own goes to classification —
	// and only after that do its attachments need the intake staging area.
	if l.deliverUserNote(ctx, channelSettings, message, senderUserID) {
		return
	}
	// Runtime-first (docs/conversational-runtime.md Phase 7): a chat whose
	// conversation carries a bound lead agent talks instead of tasking — plain
	// messages get conversational turns; task-shaped requests, files and
	// agent-less chats keep the intake dispatch below (the existing Task
	// Runtime stays the execution engine for consequential work).
	if l.dispatchConversationMessage(ctx, channelSettings, message, senderUserID, row) {
		return
	}
	// Attachments of an initiative message are saved before the intake run
	// starts (docs/inbound-messages.md §12 phase 3): the staging paths land on
	// the row, start_task copies them into the target project's inbox. A fetch
	// failure degrades to a text-only intake — the files are named in the prompt
	// either way, so the dialog can tell the user what could not be received.
	if len(message.Files) > 0 {
		if paths, err := l.saveInitiativeFiles(ctx, row.ID, message.Files); err != nil {
			l.log.Warn("intake attachment", "channel", l.driver.Type(), "message", message.ID, "error", err)
		} else {
			row.Attachments = paths
			_ = l.store.UpdateInboundMessage(ctx, row.ID, workspace.InboundMessageUpdate{Attachments: paths})
		}
	}
	if l.intake == nil || !l.intakeEnabled {
		l.log.Info("intake recorded without processing (pipeline disabled)", "channel", l.driver.Type(), "message", message.ID)
		return
	}
	runID, err := l.intake(ctx, message, senderUserID)
	if err != nil {
		// The row stays received — visible in the Входящие list as stuck; the
		// deterministic run id makes a manual retry idempotent.
		l.log.Warn("intake run start", "channel", l.driver.Type(), "message", message.ID, "error", err)
		return
	}
	_ = l.store.UpdateInboundMessage(ctx, row.ID, workspace.InboundMessageUpdate{IntakeRunID: runID})
	l.log.Info("intake run started", "channel", l.driver.Type(), "message", message.ID, "run", runID, "sender", senderUserID)
	// The whole point of the dialog: the intake agent's verdict reaches the
	// sender's chat. Delivery is durable (docs/conversational-runtime.md
	// §13.3): the answer becomes an outbox row now and the delivery loop
	// redrives it across restarts; stores without the outbox keep the legacy
	// best-effort watcher.
	l.enqueueRunAnswerDelivery(ctx, *row, runID, true)
}

// WatchTargetRun follows a start_task target run and delivers its final
// answer to the message's chat — the public face of the loop's watcher for
// the intake runner's routed-runs callback. Delivery is durable when the
// store carries the outbox: the event outlives the kernel.
func (l *channelInboundLoop) WatchTargetRun(row workspace.InboundMessage, runID string) {
	l.enqueueRunAnswerDelivery(context.Background(), row, runID, false)
}

// watchRunAnswer polls a run to its terminal state and delivers the agent's
// answer back to the sender's chat. Used for the intake verdict AND for
// start_task target runs — both must reach the same chat. ask_human pauses
// inside the dialog are delivered by the notify machinery already; this
// closes the loop on the final verdict. Bounded wait: past it the delivery
// is dropped with a log line (the answer remains in the product UI).
func (l *channelInboundLoop) watchRunAnswer(ctx context.Context, row *workspace.InboundMessage, runID string, markAnswered bool) {
	watchCtx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	const pollEvery = 5 * time.Second
	// The workflow id carries the project: intake verdicts run in the system
	// project, routed target runs in the resolved one — the intake runner pins
	// it on the row before starting this watcher.
	project := row.ProjectID
	if project == "" {
		project = IntakeProjectID
	}
	stored, sErr := l.settings(watchCtx)
	if sErr != nil {
		l.log.Warn("run answer watch", "channel", l.driver.Type(), "error", sErr)
		return
	}
	// Same precedence as the delivery loop (cycle): database overlay over env —
	// an env-configured channel must deliver without a database settings row.
	settings := stored.OverlayEnv()
	address := row.Room
	if address == "" {
		address = row.SenderRaw
	}
	// The room may be unregistered for DM-resolved channels: typing then
	// resolves through the driver's DM support per poll.
	typist, canType := l.driver.(interface {
		SendTyping(ctx context.Context, client *http.Client, settings map[string]string, address string, typing bool) error
	})
	typingLogged := false
	// setTyping best-effort sets or clears the marker with its own short
	// deadline, so clearing works even on the cancellation paths.
	setTyping := func(typing bool) {
		if !canType {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if tErr := typist.SendTyping(ctx, l.httpClient, settings.Channels[l.driver.Type()], address, typing); tErr != nil {
			l.log.Warn("intake typing", "channel", l.driver.Type(), "chat", address, "run", runID, "typing", typing, "error", tErr)
			return
		}
		if typing && !typingLogged {
			typingLogged = true
			l.log.Info("typing marker live", "channel", l.driver.Type(), "chat", address, "run", runID)
		}
	}
	// The dialog language comes from the user's own message; every canned
	// line below follows it.
	lang := agent.DetectLang(row.Body)
	// The typing marker goes up BEFORE anything else: after the read receipt
	// any silent window reads as «завис», and the journal/Temporal fetches
	// below can each take a second or two.
	setTyping(true)
	// Progress state: the watcher tails the run's journal events and announces
	// phase changes — one short chat line per distinct step, never more often
	// than every 10 seconds.
	progress := runProgress{startedAt: time.Now(), lang: lang}
	if l.journal != nil {
		l.sendProgress(watchCtx, settings, address, agent.ChannelText(lang, "on_it"), &progress)
		// The opening line must not eat the first pacing window: the run's real
		// first phase is due on the next poll.
		progress.lastSent = time.Now().Add(-progressEvery)
	}
	for {
		run, err := l.currentRun(watchCtx, project, runID)
		if err != nil {
			l.log.Warn("run answer watch", "run", runID, "error", err)
			setTyping(false)
			return
		}
		if !liveRunStatus(run.Status) && run.Answer == "" {
			l.log.Warn("run finished without an answer", "run", runID, "status", run.Status)
			setTyping(false)
			return
		}
		if !liveRunStatus(run.Status) {
			// Presentation Engine (docs/presentation-engine.md §9.3): the
			// answer text loses the ```presentation fences (raw JSON is an
			// internal transport convention), and the run's published visuals
			// ride the channel as adapted static renders — SVG files for
			// file-capable transports, PNG photos for image ones (§9.4).
			answerBody := presentation.StripFences(run.Answer)
			deliverCtx, cancel := context.WithTimeout(watchCtx, 20*time.Second)
			var dErr error
			// Rich transport (docs/channels.md §13): structured answers render
			// their markdown natively; the plain-text path stays the fallback —
			// a failed rich send never loses the answer.
			rich, canRich := l.driver.(agent.RichTextPoster)
			if canRich {
				_, dErr = rich.SendTextRich(deliverCtx, l.httpClient, settings.Channels[l.driver.Type()], address, agent.OutboundText{Body: answerBody})
				if dErr != nil {
					l.log.Warn("rich answer delivery, falling back to text", "channel", l.driver.Type(), "error", dErr)
				}
			}
			if !canRich || dErr != nil {
				dErr = l.driver.SendText(deliverCtx, l.httpClient, settings.Channels[l.driver.Type()], address, agent.OutboundText{Body: answerBody})
			}
			cancel()
			// Clear the marker before or together with the answer landing: the
			// server expires it only after the full 30s timeout.
			setTyping(false)
			if dErr != nil {
				l.log.Warn("run answer delivery", "channel", l.driver.Type(), "chat", address, "error", dErr)
				return
			}
			l.deliverRunPresentations(watchCtx, settings, address, runID)
			l.deliverRunFileLinks(watchCtx, settings, address, project, answerBody)
			if markAnswered {
				_ = l.store.UpdateInboundMessage(watchCtx, row.ID, workspace.InboundMessageUpdate{Status: workspace.InboundStatusAnswered})
			}
			l.log.Info("run answer delivered", "channel", l.driver.Type(), "chat", address, "run", runID)
			return
		}
		// Typing before the heavier journal/describe work: its latency must
		// never wait on anything else.
		setTyping(true)
		if l.journal != nil {
			l.announceProgress(watchCtx, settings, address, runID, &progress)
		}
		select {
		case <-watchCtx.Done():
			l.log.Warn("run answer watch gave up", "run", runID)
			setTyping(false)
			return
		case <-time.After(pollEvery):
		}
	}
}

// enqueueRunAnswerDelivery makes the answer durable before the run even
// starts producing it (docs/conversational-runtime.md §13.3): the outbox row
// outlives the kernel, so a restart redrives the delivery instead of the old
// watcher's silent drop. Stores without the outbox (narrow test fakes) keep
// the legacy in-process watcher. The typing/progress companion goroutine
// keeps the live chat experience — ephemeral by design, the outbox owns the
// answer itself.
func (l *channelInboundLoop) enqueueRunAnswerDelivery(ctx context.Context, row workspace.InboundMessage, runID string, markAnswered bool) {
	enqueuer, canEnqueue := l.store.(interface {
		EnqueueConversationOutboxEvent(context.Context, *workspace.ConversationOutboxEvent) error
	})
	if !canEnqueue {
		go l.watchRunAnswer(ctx, &row, runID, markAnswered)
		return
	}
	address := row.Room
	if address == "" {
		address = row.SenderRaw
	}
	payload := runAnswerPayload{
		RunID: runID, Project: row.ProjectID, Channel: l.driver.Type(), Address: address,
		InboundRowID: row.ID, MarkAnswered: markAnswered,
	}
	if resolver, ok := l.store.(conversationIngressStore); ok {
		if conversation, err := resolver.ResolveConversationSource(ctx, "", l.driver.Type(), row.Room); err == nil {
			payload.ConversationID = conversation.ID
		}
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		go l.watchRunAnswer(ctx, &row, runID, markAnswered)
		return
	}
	event := &workspace.ConversationOutboxEvent{
		ID:        "outbox-run-" + stableConversationKey(l.driver.Type(), address, runID),
		EventType: workspace.OutboxRunAnswer,
		Payload:   payloadJSON,
	}
	if err := enqueuer.EnqueueConversationOutboxEvent(ctx, event); err != nil {
		// The durable path is down; the legacy watcher still beats silence.
		l.log.Warn("outbox enqueue", "channel", l.driver.Type(), "run", runID, "error", err)
		go l.watchRunAnswer(ctx, &row, runID, markAnswered)
		return
	}
	go l.watchRunProgress(ctx, row, runID)
}

// watchRunProgress keeps the live chat experience (typing marker, paced
// phase lines) while the outbox owns the answer delivery. It sends nothing
// but progress and never delivers the answer — a crashed watcher only costs
// the chatter, never the result (docs/conversational-runtime.md §13.4:
// typing is transport indication, not the critical path).
func (l *channelInboundLoop) watchRunProgress(ctx context.Context, row workspace.InboundMessage, runID string) {
	watchCtx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	const pollEvery = 5 * time.Second
	project := row.ProjectID
	if project == "" {
		project = IntakeProjectID
	}
	stored, sErr := l.settings(watchCtx)
	if sErr != nil {
		l.log.Warn("run progress watch", "channel", l.driver.Type(), "error", sErr)
		return
	}
	settings := stored.OverlayEnv()
	address := row.Room
	if address == "" {
		address = row.SenderRaw
	}
	typist, canType := l.driver.(interface {
		SendTyping(ctx context.Context, client *http.Client, settings map[string]string, address string, typing bool) error
	})
	setTyping := func(typing bool) {
		if !canType {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if tErr := typist.SendTyping(ctx, l.httpClient, settings.Channels[l.driver.Type()], address, typing); tErr != nil {
			l.log.Warn("run progress typing", "channel", l.driver.Type(), "chat", address, "error", tErr)
		}
	}
	lang := agent.DetectLang(row.Body)
	progress := runProgress{startedAt: time.Now(), lang: lang}
	setTyping(true)
	if l.journal != nil {
		l.sendProgress(watchCtx, settings, address, agent.ChannelText(lang, "on_it"), &progress)
		progress.lastSent = time.Now().Add(-progressEvery)
	}
	for {
		run, err := l.currentRun(watchCtx, project, runID)
		if err != nil || !liveRunStatus(run.Status) {
			// Terminal (or resolver hiccup): the delivery loop takes over from
			// here; drop the marker so the chat doesn't show «печатает…» into
			// the answer landing.
			setTyping(false)
			return
		}
		setTyping(true)
		if l.journal != nil {
			l.announceProgress(watchCtx, settings, address, runID, &progress)
		}
		select {
		case <-watchCtx.Done():
			setTyping(false)
			return
		case <-time.After(pollEvery):
		}
	}
}

// channelTurnTimeout bounds one conversational turn: the model answers in
// seconds-minutes; past it the turn parks in retryable_failure and the
// recovery scan redrives it (docs/conversational-runtime.md §17.1).
const channelTurnTimeout = 8 * time.Minute

// conversationClarifyDirective turns the direct turn into a safe
// clarification (docs/conversational-runtime.md §6.6): the model asks ONE
// short question instead of guessing an ambiguous request.
const conversationClarifyDirective = "The message is ambiguous. Reply with ONE short clarifying question in the user's language. Do not start any work, do not guess."

const matrixTaskAmendment = "TASK_AMENDMENT"
const matrixTaskAmendmentDirective = "A worker is currently running the task in this Matrix thread. If the latest user message adds or changes requirements for that task or its result, reply with exactly TASK_AMENDMENT. For cancellation, general discussion or requests for separate work, answer normally. Ask a short clarification if the intent is unclear."
const matrixTaskStatus = "TASK_STATUS"
const matrixTaskStatusDirective = "If the latest user message asks for the status or progress of the task in this Matrix thread (for example, «Какой статус?»), reply with exactly TASK_STATUS so the runtime can read the run. For other intents, follow the usual instructions."
const matrixTaskCancel = "TASK_CANCEL"
const matrixOtherTask = "TASK_REQUIRES_NEW_THREAD"
const matrixOtherTaskDirective = "If the latest message explicitly asks to switch this Matrix thread to another project or to do independent work unrelated to the existing task, respond only with " + matrixOtherTask + ". Merely mentioning another project as context, or extending the current task, does not count."
const matrixOtherTaskAnswer = "Этот тред закреплён за текущей задачей. Чтобы начать отдельную работу или выбрать другой проект, отправьте новое сообщение в основном чате."
const matrixTaskCancelDirective = "If the latest user message explicitly asks to stop or cancel the task in this Matrix thread, reply with exactly TASK_CANCEL. Do not use it for another task, an ambiguous request or a question about cancellation."

// dispatchConversationMessage routes an identified plain message into the
// conversation runtime when the talk carries a bound lead agent (docs/
// conversational-runtime.md Phase 7 — «перевести каналы»). Returns true when
// the message was consumed: a direct/clarification turn is dispatched
// asynchronously and the answer reaches the chat through the durable outbox.
// Task-shaped requests, files and agent-less conversations return false —
// the legacy intake dispatch (project resolution, staging, task creation)
// stays the execution engine for consequential work.
func (l *channelInboundLoop) dispatchConversationMessage(ctx context.Context, channelSettings map[string]string, message agent.InboundMessage, senderUserID string, row *workspace.InboundMessage) bool {
	if l.turn == nil || message.Encrypted {
		return false
	}
	store, canTurn := l.store.(conversationTurnStore)
	resolver, canResolve := l.store.(conversationIngressStore)
	if !canTurn || !canResolve {
		return false
	}
	// Shadow scoring (docs/conversational-runtime.md §23) rides every decline
	// path below: the message is about to fall to legacy intake, which is
	// exactly the comparison shadow mode exists for.
	shadow := func(conversation workspace.Conversation, decision ConversationIntentDecision, served bool) {
		l.recordRouterShadow(ctx, channelSettings, message, conversation, decision, served)
	}
	if len(message.Files) > 0 {
		// Runtime policy declines attachments (they belong to the intake
		// staging area); the deterministic router still scores the message so
		// the verdict can be compared.
		shadow(workspace.Conversation{}, resolveConversationIntent("", message.Text, true), false)
		return false
	}
	conversation, err := resolver.ResolveConversationSource(ctx, "", message.Channel, message.ChatID)
	if err != nil {
		shadow(workspace.Conversation{}, resolveConversationIntent("", message.Text, len(message.Files) > 0), false)
		return false
	}
	if conversation.AgentID == "" {
		// No conversational voice bound yet — intake stays. This is the core
		// shadow population: every legacy-served chat scores here.
		shadow(conversation, resolveConversationIntent(conversation.ID, message.Text, len(message.Files) > 0), false)
		return false
	}
	lead, leadErr := store.GetAgent(ctx, conversation.AgentID)
	if leadErr != nil {
		shadow(conversation, resolveConversationIntent(conversation.ID, message.Text, len(message.Files) > 0), false)
		return false
	}
	// Lead-first shortcut: active work in this talk means the message is a
	// continuation — no classification round, the direct turn handles it.
	tasks, err := store.ListConversationTasks(ctx, conversation.ID)
	if err != nil {
		tasks = nil
	}
	hasActiveTask := false
	for _, task := range tasks {
		if task.Status == "active" {
			hasActiveTask = true
			break
		}
	}
	var classifier ConversationMessageClassifier
	if l.classifyFor != nil {
		classifier = l.classifyFor(conversation, lead)
	}
	// Хвост беседы для классификатора: продолжения без контекста не различимы
	// от болтовни (инцидент 2026-12-03). Каскад сам выкинет хвостовую реплику,
	// если это уже персистированный текст текущего сообщения.
	decision := resolveConversationIntentCascade(ctx, classifier, conversation.ID, message.Text, len(message.Files) > 0, hasActiveTask,
		conversationClassifyHistory(ctx, store, conversation))
	switch decision.Execution {
	case "agent_execution", "delegated_execution":
		// Consequential work goes through the Task Runtime dispatch; the
		// scored decision stays in the shadow table for the intake-verdict
		// comparison.
		shadow(conversation, decision, false)
		return false
	case "direct", "clarification":
	default:
		shadow(conversation, decision, false)
		return false
	}
	if err := store.SetConversationMessageStatus(ctx, stableConversationMessageID(message.Channel, message.ChatID, message.ID), "queued"); err != nil {
		l.log.Warn("conversation turn dispatch", "channel", message.Channel, "message", message.ID, "error", err)
		return false
	}
	shadow(conversation, decision, true)
	clarify := decision.Execution == "clarification"
	rowCopy := *row
	go l.runChannelConversationTurn(ctx, conversation, rowCopy, message, clarify)
	l.log.Info("conversation turn dispatched", "channel", message.Channel, "chat", message.ChatID, "message", message.ID, "route", decision.Execution, "level", decision.RouterLevel)
	return true
}

// runChannelConversationTurn executes one lead-agent turn for a channel
// message: the same keyed lock + idempotent append + recovery contract as
// the HTTP path, with the answer atomically coupled to its outbox delivery
// (docs/conversational-runtime.md §7, §13.3).
func (l *channelInboundLoop) runChannelConversationTurn(parent context.Context, conversation workspace.Conversation, row workspace.InboundMessage, message agent.InboundMessage, clarify bool) {
	l.runChannelTurnByID(parent, conversation, row, message.Channel, stableConversationMessageID(message.Channel, message.ChatID, message.ID), 0, clarify)
}

// runChannelTurnByID is the message-id form of the channel turn: recovery
// calls it with the id hashed in the original dispatch, which a sha256 id
// cannot give back.
func (l *channelInboundLoop) runChannelTurnByID(parent context.Context, conversation workspace.Conversation, row workspace.InboundMessage, channel, messageID string, sequence int64, clarify bool) {
	store, canTurn := l.store.(conversationTurnStore)
	if !canTurn {
		return
	}
	ctx, cancel := context.WithTimeout(parent, channelTurnTimeout)
	defer cancel()
	var releaseTurn func()
	deadline := time.Now().Add(90 * time.Second)
	for {
		release, acquired, lockErr := store.TryAcquireConversationTurn(ctx, conversation.ID, sequence)
		if lockErr != nil {
			_ = store.SetConversationMessageStatus(ctx, messageID, "retryable_failure")
			l.log.Warn("conversation turn lock", "conversation", conversation.ID, "error", lockErr)
			return
		}
		if acquired {
			releaseTurn = release
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			// Still a live turn in this talk: leave the message queued — the
			// recovery scan redrives it after the grace window.
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
	defer releaseTurn()
	origin, matrixThread := matrixOriginForTurn(conversation, channel)
	// A retry after a crash may already have a durable response — deliver it
	// instead of paying for another model call.
	if response, found := l.findExistingTurnResponse(ctx, store, conversation.ID, messageID); found {
		if !matrixThread {
			l.deliverChannelTurnResponse(ctx, conversation, row, channel, response)
		}
		_ = store.SetConversationMessageStatus(ctx, messageID, "completed")
		return
	}
	if err := store.SetConversationMessageStatus(ctx, messageID, "processing"); err != nil {
		l.log.Warn("conversation turn processing mark", "conversation", conversation.ID, "error", err)
		return
	}
	var history []workspace.ConversationMessage
	var matrixEventID string
	var err error
	if matrixThread {
		// Пока реплика ждала блокировку, предыдущий ход мог выбрать проект.
		conversation, err = store.GetConversation(ctx, conversation.ID)
		if err == nil {
			if ws, ok := l.store.(*workspace.Store); ok {
				// Проверяем доступ после ожидания блокировки и до чтения истории или отправки сигналов.
				allowed, accessErr := l.matrixSenderAuthorized(ctx, conversation.OwnerID, origin.RoomID, row.SenderRaw)
				if accessErr == nil && allowed {
					allowed, accessErr = matrixConversationProjectAuthorized(ctx, ws, conversation)
				}
				if accessErr == nil && !allowed {
					_ = store.SetConversationMessageStatus(ctx, messageID, "permanent_failure")
					return
				}
				err = accessErr
			}
			if err == nil {
				history, matrixEventID, err = matrixTurnHistory(ctx, store, conversation, messageID)
			}
		}
	} else {
		history, err = store.ListConversationMessages(ctx, conversation.ID, 0, 50)
	}
	if err != nil {
		_ = store.SetConversationMessageStatus(ctx, messageID, "retryable_failure")
		l.log.Warn("conversation turn history", "conversation", conversation.ID, "error", err)
		return
	}
	directives := []string(nil)
	if clarify {
		directives = append(directives, conversationClarifyDirective)
	}
	tokenKey := conversationTokenStreamKey(conversation.ID, messageID)
	var diagnostics *conversationTurnDiagnostics
	var amendmentTask workspace.ConversationTask
	var statusTask workspace.ConversationTask
	var answer string
	var historyExpired bool
	if matrixThread {
		for _, message := range history {
			historyExpired = historyExpired || matrixBodyExpired(message.CreatedAt)
			if message.ID == messageID && matrixBodyExpired(message.CreatedAt) {
				answer = "Срок хранения этой реплики истёк. Отправьте её заново в этом треде."
			}
		}
		diagnostics = &conversationTurnDiagnostics{TraceID: tokenKey}
		if len(history) > 0 {
			diagnostics.ThroughSeq = history[len(history)-1].Sequence
		}
		ctx = context.WithValue(ctx, conversationTurnDiagnosticsKey{}, diagnostics)
		if answer == "" && matrixEventID != origin.RootEventID && len(history) > 0 {
			current := history[len(history)-1]
			if current.ID == messageID && current.SenderType == "human" && current.SenderID == conversation.OwnerID {
				answer, err = l.routeMatrixHumanAnswer(ctx, store, conversation, current)
				if err == nil && answer == "" {
					statusTask, err = l.matrixStatusTask(ctx, store, conversation.ID)
				}
				if err == nil && answer == "" {
					amendmentTask, err = l.matrixAmendmentTask(ctx, store, conversation.ID)
					if amendmentTask.RunID != "" {
						directives = append(directives, matrixTaskAmendmentDirective)
					}
					if statusTask.RunID != "" {
						directives = append(directives, matrixOtherTaskDirective)
						directives = append(directives, matrixTaskStatusDirective)
						if l.cancelRun != nil {
							directives = append(directives, matrixTaskCancelDirective)
						}
					}
				}
			}
		}
	}
	started := time.Now()
	l.log.Info("conversation turn started", "conversation", conversation.ID, "message", messageID, "trace", tokenKey)
	if err == nil && answer == "" {
		answer, err = l.turn(ctx, conversation, history, tokenKey, directives)
	}
	// Запрос на другую работу получает подсказку без изменения привязки треда.
	if err == nil && statusTask.RunID != "" && strings.TrimSpace(answer) == matrixOtherTask {
		answer = matrixOtherTaskAnswer
	}
	if err == nil && statusTask.RunID != "" && strings.TrimSpace(answer) == matrixTaskStatus {
		answer, err = l.matrixTaskStatusAnswer(ctx, statusTask)
	}
	if err == nil && l.cancelRun != nil && statusTask.RunID != "" && strings.TrimSpace(answer) == matrixTaskCancel {
		answer, err = l.matrixCancelTask(ctx, store, conversation.ID, statusTask)
	}
	if err == nil && amendmentTask.RunID != "" && strings.TrimSpace(answer) == matrixTaskAmendment {
		var currentTask workspace.ConversationTask
		currentTask, err = l.matrixAmendmentTask(ctx, store, conversation.ID)
		if err == nil {
			answer = "Дополнение не передано: исполнитель уже завершил работу или ожидает ответа на открытый вопрос."
			if currentTask == amendmentTask {
				// Передаём текст и вложения только новой реплики.
				current := history[len(history)-1]
				err = l.note(ctx, workflowIDFor(l.sourceID, currentTask.ProjectID, currentTask.RunID), agent.UserNote{
					MessageID: current.ID, Text: matrixMessageWithFiles(current), ActorID: current.SenderID,
				})
				answer = "Дополнение передано исполнителю."
			}
		}
	}
	if matrixThread && errors.Is(err, errConversationTurnPermanent) {
		answer, err = matrixModelUnavailable, nil
	}
	if err != nil {
		if errors.Is(err, errConversationTurnPermanent) {
			// No retry can fix a missing/disabled lead — park the turn as
			// failed so the recovery scan stops picking it up.
			_ = store.SetConversationMessageStatus(ctx, messageID, "failed")
			l.log.Warn("conversation turn failed permanently", "conversation", conversation.ID, "message", messageID, "error", err)
			return
		}
		_ = store.SetConversationMessageStatus(ctx, messageID, "retryable_failure")
		l.log.Warn("conversation turn", "conversation", conversation.ID, "message", messageID, "error", err)
		return
	}
	if historyExpired {
		answer = "Часть истории этого треда удалена по истечении 30 дней.\n\n" + answer
	}
	content, err := json.Marshal(map[string]string{"text": answer})
	if err != nil {
		_ = store.SetConversationMessageStatus(ctx, messageID, "retryable_failure")
		return
	}
	var responseMetadata, conversationMetadataPatch json.RawMessage
	if diagnostics != nil {
		conversationMetadataPatch = diagnostics.metadataPatch
		diagnostics.LatencyMs = time.Since(started).Milliseconds()
		responseMetadata, err = json.Marshal(diagnostics)
		if err != nil {
			_ = store.SetConversationMessageStatus(ctx, messageID, "retryable_failure")
			return
		}
	}
	var thread string
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].SenderType == "human" && history[i].SourceThreadID != "" {
			thread = history[i].SourceThreadID
			break
		}
	}
	address := row.Room
	if address == "" {
		address = row.SenderRaw
	}
	eventID := "outbox-msg-" + stableConversationKey(channel, address, messageID)
	payload := conversationMessagePayload{
		Text: answer, Channel: channel, Address: address, Thread: thread,
		SourceMessageID: messageID,
	}
	if matrixThread {
		if matrixEventID == origin.RootEventID {
			eventID = matrixConfirmationOutboxID(conversation.ID)
		}
		payload.Address, payload.Thread = origin.RoomID, origin.RootEventID
		payload.MatrixBotID, payload.MatrixOwnerID = origin.BotID, conversation.OwnerID
		payload.MatrixSender, payload.MatrixTransactionID = row.SenderRaw, eventID
	}
	deliveryPayload, err := json.Marshal(payload)
	if err != nil {
		_ = store.SetConversationMessageStatus(ctx, messageID, "retryable_failure")
		return
	}
	response, _, err := store.AppendConversationMessageWithOutbox(ctx, &workspace.ConversationMessage{
		ID:                        stableConversationMessageID("response", conversation.ID, messageID),
		OrganizationID:            conversation.OrganizationID,
		ConversationID:            conversation.ID,
		ParentMessageID:           messageID,
		SenderType:                "agent",
		SenderID:                  conversation.AgentID,
		MessageType:               "text",
		Content:                   content,
		Metadata:                  responseMetadata,
		ConversationMetadataPatch: conversationMetadataPatch,
		Source:                    "conversation_turn",
		SourceMessageID:           messageID,
		SourceThreadID:            payload.Thread,
		Status:                    "completed",
	}, &workspace.ConversationOutboxEvent{
		ID:        eventID,
		EventType: workspace.OutboxConversationMessage,
		Payload:   deliveryPayload,
	})
	if err != nil {
		_ = store.SetConversationMessageStatus(ctx, messageID, "retryable_failure")
		l.log.Warn("conversation turn response", "conversation", conversation.ID, "error", err)
		return
	}
	_ = response
	if err := store.SetConversationMessageStatus(ctx, messageID, "completed"); err != nil {
		l.log.Warn("conversation turn complete", "conversation", conversation.ID, "error", err)
	}
	l.deliverChannelTurnRowAnswered(ctx, row)
}

var errMatrixQuestionReceiptPending = errors.New("ожидается подтверждение доставки вопроса Matrix")

func (l *channelInboundLoop) routeMatrixHumanAnswer(ctx context.Context, store conversationTurnStore, conversation workspace.Conversation, message workspace.ConversationMessage) (string, error) {
	asks, ok := l.store.(interface {
		matrixHumanRequestStore
		BindMatrixAnswerToQuestion(context.Context, string, string, string) error
	})
	if !ok || l.signal == nil {
		return "", nil
	}
	const staleApproval = "Этот запрос на согласование уже недействителен. Дождитесь нового запроса."
	const chooseQuestion = "Укажите, на какой вопрос вы отвечаете: используйте Reply на сообщении с вопросом."
	var metadata struct {
		ReplyTo    string `json:"reply_to"`
		QuestionID string `json:"matrix_question_id"`
	}
	if err := json.Unmarshal(message.Metadata, &metadata); err != nil {
		return "", err
	}
	var ask workspace.HumanRequest
	if metadata.QuestionID != "" {
		var err error
		ask, err = l.store.GetHumanRequest(ctx, metadata.QuestionID)
		if errors.Is(err, workspace.ErrNotFound) {
			return "Вопрос уже закрыт.", nil
		}
		if err != nil {
			return "", err
		}
		if ask.MatrixConversationID != conversation.ID || ask.ResolvedUser != conversation.OwnerID {
			return "Вопрос уже закрыт.", nil
		}
		if ask.Status == workspace.HumanStatusAnswered || ask.Status == workspace.HumanStatusCancelled {
			return "Вопрос уже закрыт.", nil
		}
	} else if metadata.ReplyTo != "" && metadata.ReplyTo != message.SourceThreadID {
		var err error
		ask, err = asks.FindMatrixHumanRequestByEvent(ctx, conversation.OwnerID, metadata.ReplyTo)
		if err != nil && !errors.Is(err, workspace.ErrNotFound) {
			return "", err
		}
		if ask.ID != "" && ask.MatrixConversationID != conversation.ID {
			return "Ответьте на вопрос в том треде, где он был задан.", nil
		}
	}
	exact := ask.ID != ""
	// Точный Reply к закрытому или просроченному вопросу не становится новым ходом.
	if exact && (ask.Status == workspace.HumanStatusExpired ||
		(ask.ExpiresAt != nil && !time.Now().Before(*ask.ExpiresAt)) ||
		ask.Status == workspace.HumanStatusAnswered || ask.Status == workspace.HumanStatusCancelled) {
		if ask.MatrixApprovalHash != "" && metadata.QuestionID == "" {
			return staleApproval, nil
		}
		return "Вопрос уже закрыт.", nil
	}
	tasks, err := store.ListConversationTasks(ctx, conversation.ID)
	if err != nil {
		return "", err
	}
	if len(tasks) == 0 || tasks[0].Status != "active" || (exact && !matrixTaskOwnsRun(tasks[0], ask.RunID)) {
		if ask.MatrixApprovalHash != "" {
			return staleApproval, nil
		}
		if exact {
			return "Вопрос уже закрыт.", nil
		}
		return "", nil
	}
	task := tasks[0]
	if !exact {
		open, err := asks.ListOpenMatrixHumanRequests(ctx, conversation.ID, task.RunID, conversation.OwnerID)
		if err != nil || len(open) == 0 {
			return "", err
		}
		// До записи receipt точный Reply может указывать на ещё не связанный вопрос.
		for _, pending := range open {
			if pending.Status == workspace.HumanStatusPending && !matrixBodyExpired(pending.CreatedAt) {
				return "", errMatrixQuestionReceiptPending
			}
		}
		// Клиенты Matrix в Reply внутри треда указывают корень треда, а не сообщение
		// вопроса, поэтому точная адресация там обычно недостижима. Единственный
		// открытый вопрос треда однозначен — формат ответа всё равно проверит
		// охрана ниже («да/отмена» для согласований, JSON для форм).
		if len(open) != 1 || matrixBodyExpired(open[0].CreatedAt) {
			return chooseQuestion, nil
		}
		ask = open[0]
	}
	expired := matrixBodyExpired(ask.CreatedAt)
	if ask.Status != workspace.HumanStatusDelivered && !(expired && ask.Status == workspace.HumanStatusPending) {
		if ask.Status == workspace.HumanStatusPending {
			return "", errMatrixQuestionReceiptPending
		}
		if ask.MatrixApprovalHash != "" {
			return staleApproval, nil
		}
		if exact {
			return "Вопрос уже закрыт.", nil
		}
		return "", nil
	}
	run, err := l.currentRun(ctx, task.ProjectID, task.RunID)
	if err != nil && !errors.Is(err, workspace.ErrNotFound) {
		return "", err
	}
	if err != nil || run.TaskID != task.TaskID || run.ProjectID != ask.ProjectID || !liveRunStatus(run.Status) {
		if ask.MatrixApprovalHash != "" {
			return staleApproval, nil
		}
		if exact {
			return "Вопрос уже закрыт.", nil
		}
		return "", nil
	}
	if ask.RunID != task.RunID {
		child, err := l.currentRun(ctx, task.ProjectID, ask.RunID)
		if err != nil && !errors.Is(err, workspace.ErrNotFound) {
			return "", err
		}
		if err != nil || child.TaskID != task.TaskID || child.ProjectID != task.ProjectID || !liveRunStatus(child.Status) {
			return "Вопрос уже закрыт.", nil
		}
	}
	response := strings.TrimSpace(conversationMessageText(message.Content))
	if response == "" && len(ask.Schema) == 0 && ask.MatrixApprovalHash == "" && len(ask.Options) == 0 {
		if strings.TrimSpace(matrixMessageWithFiles(message)) == "" {
			return chooseQuestion, nil
		}
	}
	if expired {
		const prefix = "Уточнение:"
		contextText, restated := strings.CutPrefix(response, prefix)
		contextText = strings.TrimSpace(contextText)
		if !restated || contextText == "" {
			return "Текст старого вопроса удалён. Заново опишите вопрос, действие и нужные детали сообщением «Уточнение: …». Если вопросов несколько, используйте Reply на нужном вопросе. Для действия потребуется новое согласование.", nil
		}
		// Закрываем старую операцию отказом только после явного восстановления контекста.
		if err := asks.BindMatrixAnswerToQuestion(ctx, conversation.ID, message.ID, ask.ID); err != nil {
			return "", err
		}
		if err := l.signal(ctx, workflowIDFor(l.sourceID, task.ProjectID, ask.RunID), agent.Approval{
			OperationID: ask.ID, ArgumentsHash: ask.MatrixApprovalHash, ActorID: conversation.OwnerID,
			Reason: "Контекст прежнего вопроса удалён. Владелец заново описал запрос: " + contextText +
				"\nСформулируй новый вопрос и дождись отдельного ответа перед продолжением.",
		}); err != nil {
			var gone *serviceerror.NotFound
			if !errors.As(err, &gone) {
				return "", err
			}
		}
		return "Прежний вопрос закрыт. Уточнение передано для нового запроса.", l.store.CancelHumanRequest(ctx, ask.ID, conversation.OwnerID)
	}
	decision := strings.ToLower(response)
	cancelled := decision == "cancel" || decision == "отмена" || decision == "cancelled"
	if ask.MatrixApprovalHash != "" && !cancelled && decision != "да" && decision != "yes" {
		return "Чтобы согласовать действие, ответьте «да» через Reply на запрос. Для отказа ответьте «отмена».", nil
	}
	if len(ask.Schema) > 0 && !cancelled {
		var values map[string]any
		if json.Unmarshal([]byte(response), &values) != nil || workspace.ValidateFormValues(ask.Schema, values) != nil {
			return "Ответьте на сообщение с вопросом JSON-объектом с указанными полями.", nil
		}
		response, err = workspace.CanonicalFormValues(values)
		if err != nil {
			return "", err
		}
	}
	if !cancelled && ask.MatrixApprovalHash == "" && len(ask.Schema) == 0 && len(ask.Options) == 0 {
		response = strings.TrimSpace(matrixMessageWithFiles(message))
	}
	// Сохраняем адресата до сигнала, чтобы повтор не стал ответом на другой вопрос.
	if err := asks.BindMatrixAnswerToQuestion(ctx, conversation.ID, message.ID, ask.ID); err != nil {
		return "", err
	}
	if err := l.signal(ctx, workflowIDFor(l.sourceID, task.ProjectID, ask.RunID), agent.Approval{
		OperationID: ask.ID, ArgumentsHash: ask.MatrixApprovalHash, ActorID: conversation.OwnerID,
		Approved: !cancelled, Response: response,
	}); err != nil {
		var gone *serviceerror.NotFound
		if errors.As(err, &gone) {
			if ask.MatrixApprovalHash != "" {
				return staleApproval, nil
			}
			return "Вопрос уже закрыт.", nil
		}
		return "", err
	}
	if cancelled {
		return "Вопрос отклонён.", l.store.CancelHumanRequest(ctx, ask.ID, conversation.OwnerID)
	}
	row, transitioned, err := l.store.AnswerHumanRequest(ctx, ask.ID, response, conversation.OwnerID)
	if transitioned {
		emitHitlVerdict(ctx, l.events, row)
	}
	return "Ответ передан исполнителю.", err
}

func matrixTaskOwnsRun(task workspace.ConversationTask, runID string) bool {
	// Делегирование строит ID дочернего запуска из ID родителя и сегмента пути.
	return task.RunID != "" && (runID == task.RunID || strings.HasPrefix(runID, task.RunID+"/"))
}

func (l *channelInboundLoop) matrixStatusTask(ctx context.Context, store conversationTurnStore, conversationID string) (workspace.ConversationTask, error) {
	tasks, err := store.ListConversationTasks(ctx, conversationID)
	if err != nil || len(tasks) == 0 {
		return workspace.ConversationTask{}, err
	}
	// Берём последнюю связь этого треда, включая завершённую задачу.
	task := tasks[0]
	if task.RunID == "" || task.ProjectID == "" {
		return workspace.ConversationTask{}, nil
	}
	open, err := l.matrixTaskHasOpenQuestion(ctx, task)
	if err != nil || open {
		return workspace.ConversationTask{}, err
	}
	return task, nil
}

func (l *channelInboundLoop) matrixCancelTask(ctx context.Context, store conversationTurnStore, conversationID string, task workspace.ConversationTask) (string, error) {
	// Цель берём из связи треда и повторно проверяем её после ответа модели.
	current, err := l.matrixStatusTask(ctx, store, conversationID)
	if err != nil {
		return "", err
	}
	if current.RunID != task.RunID || current.TaskID != task.TaskID || current.ProjectID != task.ProjectID {
		return "Отмена недоступна: запуск изменился или в треде появился открытый вопрос.", nil
	}
	run, err := l.currentRun(ctx, task.ProjectID, task.RunID)
	if errors.Is(err, workspace.ErrNotFound) {
		return "Запуск в этом треде недоступен.", nil
	}
	if err != nil {
		return "", err
	}
	if run.TaskID != task.TaskID || run.ProjectID != task.ProjectID {
		return "Запуск в этом треде недоступен.", nil
	}
	if !liveRunStatus(run.Status) {
		return fmt.Sprintf("Задача уже завершилась со статусом %s.", run.Status), nil
	}
	if err := l.cancelRun(ctx, workflowIDFor(l.sourceID, task.ProjectID, task.RunID)); err != nil {
		return "", err
	}
	return "Запрошена отмена задачи в этом треде.", nil
}

func (l *channelInboundLoop) matrixTaskStatusAnswer(ctx context.Context, task workspace.ConversationTask) (string, error) {
	open, err := l.matrixTaskHasOpenQuestion(ctx, task)
	if err != nil {
		return "", err
	}
	if open {
		return "В этом треде появился открытый вопрос. Ответьте на него, чтобы продолжить.", nil
	}
	run, err := l.currentRun(ctx, task.ProjectID, task.RunID)
	if errors.Is(err, workspace.ErrNotFound) {
		return "Статус запуска в этом треде недоступен.", nil
	}
	if err != nil {
		return "", err
	}
	if run.TaskID != task.TaskID || run.ProjectID != task.ProjectID {
		return "Статус запуска в этом треде недоступен.", nil
	}
	status := run.Status
	if status == "" {
		status = "running"
	}
	return fmt.Sprintf("Статус задачи %s: %s.", task.TaskID, status), nil
}

func (l *channelInboundLoop) matrixTaskHasOpenQuestion(ctx context.Context, task workspace.ConversationTask) (bool, error) {
	requests, err := l.store.ListHumanRequests(ctx, task.ProjectID, "", "", true)
	if err != nil {
		return false, err
	}
	for _, request := range requests {
		if matrixTaskOwnsRun(task, request.RunID) {
			return true, nil
		}
	}
	return false, nil
}

func (l *channelInboundLoop) matrixAmendmentTask(ctx context.Context, store conversationTurnStore, conversationID string) (workspace.ConversationTask, error) {
	if l.note == nil {
		return workspace.ConversationTask{}, nil
	}
	tasks, err := store.ListConversationTasks(ctx, conversationID)
	if err != nil {
		return workspace.ConversationTask{}, err
	}
	for _, task := range tasks {
		if task.Status != "active" || task.RunID == "" || task.ProjectID == "" {
			continue
		}
		run, err := l.currentRun(ctx, task.ProjectID, task.RunID)
		if errors.Is(err, workspace.ErrNotFound) {
			continue
		}
		if err != nil {
			return workspace.ConversationTask{}, err
		}
		if run.TaskID != task.TaskID || run.ProjectID != task.ProjectID || !liveRunStatus(run.Status) {
			continue
		}
		// Открытый вопрос запуска имеет приоритет перед дополнением.
		open, err := l.matrixTaskHasOpenQuestion(ctx, task)
		if err != nil || open {
			return workspace.ConversationTask{}, err
		}
		return task, nil
	}
	return workspace.ConversationTask{}, nil
}

// findExistingTurnResponse returns the durable response of a previous turn
// attempt, if one committed before the crash. Long talks overflow the page:
// the window rides on LastMessageSequence so the tail (where the response
// was just appended) is always inside it.
func (l *channelInboundLoop) findExistingTurnResponse(ctx context.Context, store conversationTurnStore, conversationID, messageID string) (workspace.ConversationMessage, bool) {
	after := int64(0)
	if conversation, err := store.GetConversation(ctx, conversationID); err == nil && conversation.LastMessageSequence > 100 {
		after = conversation.LastMessageSequence - 100
	}
	following, err := store.ListConversationMessages(ctx, conversationID, after, 100)
	if err != nil {
		return workspace.ConversationMessage{}, false
	}
	for i := len(following) - 1; i >= 0; i-- {
		candidate := following[i]
		if candidate.ParentMessageID == messageID && candidate.SenderType == "agent" && candidate.Source == "conversation_turn" {
			return candidate, true
		}
	}
	return workspace.ConversationMessage{}, false
}

// deliverChannelTurnResponse re-delivers an already-committed response
// through the outbox: the crash could have hit after the append but the
// outbox row is idempotent by the same event id.
func (l *channelInboundLoop) deliverChannelTurnResponse(ctx context.Context, conversation workspace.Conversation, row workspace.InboundMessage, channel string, response workspace.ConversationMessage) {
	text := conversationMessageText(response.Content)
	if text == "" {
		return
	}
	enqueuer, ok := l.store.(interface {
		EnqueueConversationOutboxEvent(context.Context, *workspace.ConversationOutboxEvent) error
	})
	if !ok {
		return
	}
	address := row.Room
	if address == "" {
		address = row.SenderRaw
	}
	payload, err := json.Marshal(conversationMessagePayload{
		Text: text, Channel: channel, Address: address, Thread: response.SourceThreadID,
		SourceMessageID: response.SourceMessageID,
	})
	if err != nil {
		return
	}
	event := &workspace.ConversationOutboxEvent{
		ID:        "outbox-msg-" + stableConversationKey(channel, address, response.SourceMessageID),
		EventType: workspace.OutboxConversationMessage,
		Payload:   payload,
	}
	if err := enqueuer.EnqueueConversationOutboxEvent(ctx, event); err != nil {
		l.log.Warn("outbox requeue on recovery", "conversation", conversation.ID, "error", err)
	}
}

// deliverChannelTurnRowAnswered closes the Входящие row of a conversational
// turn — the answer reached the conversation and its delivery is promised.
func (l *channelInboundLoop) deliverChannelTurnRowAnswered(ctx context.Context, row workspace.InboundMessage) {
	if row.ID == "" {
		return
	}
	_ = l.store.UpdateInboundMessage(ctx, row.ID, workspace.InboundMessageUpdate{Status: workspace.InboundStatusAnswered})
}

// redispatchStaleTurn redrives one orphaned channel turn — dispatched, then
// lost to a crash or a hung model call (docs/conversational-runtime.md
// §17.2): the same turn path re-acquires the lock, reuses a durable response
// if one committed, and otherwise pays for the model call again. The chat
// address comes from the transport binding, the only place the original
// chat id survives next to the hashed conversation id.
func (l *channelInboundLoop) redispatchStaleTurn(message workspace.ConversationMessage) {
	store, canTurn := l.store.(conversationTurnStore)
	if !canTurn || l.turn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conversation, err := store.GetConversation(ctx, message.ConversationID)
	if err != nil {
		return
	}
	if origin, ok := matrixOriginForTurn(conversation, l.driver.Type()); ok {
		var metadata map[string]string
		if json.Unmarshal(message.Metadata, &metadata) != nil || metadata["matrix_sender"] == "" ||
			message.Source != matrixThreadSource(origin.BotID, origin.RoomID) || message.SourceThreadID != origin.RootEventID {
			return
		}
		authorized, err := l.matrixSenderAuthorized(ctx, conversation.OwnerID, origin.RoomID, metadata["matrix_sender"])
		if err != nil {
			l.log.Warn("authorize Matrix turn recovery", "conversation", conversation.ID, "error", err)
			return
		}
		if !authorized {
			_ = store.SetConversationMessageStatus(ctx, message.ID, "failed")
			return
		}
		row := workspace.InboundMessage{Channel: "matrix", Room: origin.RoomID, SenderRaw: metadata["matrix_sender"]}
		go l.runChannelTurnByID(context.Background(), conversation, row, "matrix", message.ID, message.Sequence, false)
		return
	}
	if conversation.AgentID == "" {
		return
	}
	channel, chatID, err := store.ConversationTransportSource(ctx, conversation.ID)
	if err != nil || channel != l.driver.Type() {
		return
	}
	row := workspace.InboundMessage{Channel: channel, Room: chatID, SenderRaw: chatID}
	go l.runChannelTurnByID(context.Background(), conversation, row, channel, message.ID, 0, false)
}

// progressEvery paces the chat progress lines: a fast tool loop must not
// spam the dialog, so at most one line lands per interval.
const progressEvery = 10 * time.Second

// workspaceRefRe finds agent-produced file references in an answer — the
// same /workspace/... convention the web chat linkifies
// (debugger/src/Markdown.tsx linkifyWorkspacePaths).
var workspaceRefRe = regexp.MustCompile(`(^|[\s(\[<"'])(/?workspace/[A-Za-z0-9][A-Za-z0-9._/-]*)`)

// deliverRunFileLinks attaches the documents the answer points at: an agent
// referencing /workspace/out/report.pdf sends the report with the message
// instead of only naming it (docs/channels.md §13). Same sandbox resolution
// as the file download endpoint; bounded (≤3 files, ≤20MiB each) and
// best-effort — a missing or oversized file costs a log line, never the
// answer. Transport-less channels (no FilesOut capability) skip silently:
// the web inbox still opens the path links.
func (l *channelInboundLoop) deliverRunFileLinks(ctx context.Context, settings agent.ChannelSettings, address, project, answerBody string) {
	if !l.driver.Spec().Capabilities.FilesOut {
		return
	}
	root := strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_ROOT"))
	if root == "" || project == "" {
		return
	}
	projectRoot := filepath.Join(root, "projects", project)
	const maxFiles, maxBytes = 3, 20 << 20
	seen := map[string]bool{}
	delivered := 0
	for _, match := range workspaceRefRe.FindAllStringSubmatch(answerBody, -1) {
		if delivered >= maxFiles {
			break
		}
		ref := match[2]
		ref = strings.TrimSuffix(ref, ".") // prose punctuation glued to the path
		if seen[ref] {
			continue
		}
		seen[ref] = true
		rel := strings.TrimPrefix(strings.TrimPrefix(ref, "/workspace"), "/")
		clean := filepath.Clean(rel)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			continue
		}
		abs := filepath.Join(projectRoot, clean)
		if abs != projectRoot && !strings.HasPrefix(abs, projectRoot+string(filepath.Separator)) {
			continue
		}
		info, err := os.Stat(abs)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
			continue
		}
		payload, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		sendCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		sendErr := l.driver.SendFile(sendCtx, l.httpClient, settings.Channels[l.driver.Type()], address, agent.OutboundFile{
			Name: info.Name(), Note: "mentioned in the answer", Payload: payload,
		})
		cancel()
		if sendErr != nil {
			l.log.Warn("answer file attachment", "channel", l.driver.Type(), "file", ref, "error", sendErr)
			continue
		}
		delivered++
	}
}

// deliverRunPresentations pushes the run's published presentations into the
// channel as adapted static renders (docs/presentation-engine.md §9.3): the
// answer text (already delivered, fences stripped) is the readable layer and
// the visuals arrive as inline images — PNG for raster-capable transports,
// SVG for file-only ones. Best-effort: a failed render or upload costs a log
// line, never the answer.
func (l *channelInboundLoop) deliverRunPresentations(ctx context.Context, settings agent.ChannelSettings, address, runID string) {
	store, ok := l.store.(interface {
		ListPresentationsByRun(ctx context.Context, runID string, limit int) ([]workspace.Presentation, error)
	})
	if !ok || store == nil {
		return
	}
	rows, err := store.ListPresentationsByRun(ctx, runID, 10)
	if err != nil {
		l.log.Warn("run presentation delivery", "run", runID, "error", err)
		return
	}
	if len(rows) == 0 {
		return
	}
	presets := presentation.ChannelPresets()
	caps, ok := presets[l.driver.Type()]
	if !ok || (!caps.Files && !caps.Images) {
		return
	}
	channelSettings := settings.Channels[l.driver.Type()]
	for _, row := range rows {
		doc, perr := presentation.ParseDocument(row.Document)
		if perr != nil {
			continue
		}
		delivery := presentation.Adapt(doc, caps)
		for _, attachment := range delivery.Attachments {
			ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
			sendErr := l.driver.SendFile(ctx, l.httpClient, channelSettings, address, agent.OutboundFile{Name: attachment.Name, Note: row.Title, Payload: attachment.Data})
			cancel()
			if sendErr != nil {
				l.log.Warn("run presentation attachment", "channel", l.driver.Type(), "run", runID, "file", attachment.Name, "error", sendErr)
			}
		}
	}
}

// runProgress carries the watcher's announcement state across polls.
type runProgress struct {
	thread       string
	lastSeq      int       // highest journal sequence seen so far
	lastPhase    string    // phase currently announced in the chat
	pendingPhase string    // phase observed in the journal, not yet announced
	pendingQuote string    // a finished short turn text, voiced at the next turn start
	textBuf      string    // the current turn's model text, accumulating
	lang         string    // dialog language for every canned line
	startedAt    time.Time // run start, for the elapsed marker
	lastSent     time.Time // last progress delivery, for the pacing window
	lastDraftLen int       // length already streamed as the ephemeral draft
}

// announceProgress tails the run's journal events once per poll: the latest
// meaningful phase that has not been announced yet (and fits the pacing
// window) lands in the chat as a short line with the elapsed time.
func (l *channelInboundLoop) announceProgress(ctx context.Context, settings agent.ChannelSettings, address, runID string, p *runProgress) {
	events, err := l.journal(ctx, runID)
	if err != nil {
		l.log.Warn("run progress tail", "run", runID, "error", err)
		return
	}
	for _, event := range events {
		if seq := eventSeq(event.EventID); seq <= p.lastSeq {
			continue
		}
		p.lastSeq = eventSeq(event.EventID)
		l.foldProgressEvent(event, p)
	}
	if time.Since(p.lastSent) < progressEvery {
		l.streamDraft(ctx, settings, address, runID, p)
		return // the pacing window: everything pending survives to the next poll
	}
	// Phases first (they happen earlier in the run), interim model lines
	// second — one line per window.
	var line string
	if p.pendingPhase != "" {
		line = fmt.Sprintf("%s · %s", p.pendingPhase, agent.ElapsedLabel(time.Since(p.startedAt), p.lang))
		p.lastPhase, p.pendingPhase = p.pendingPhase, ""
	} else if p.pendingQuote != "" {
		line, p.pendingQuote = p.pendingQuote, ""
	}
	if line == "" {
		l.streamDraft(ctx, settings, address, runID, p)
		return
	}
	l.sendProgress(ctx, settings, address, line, p)
}

// draftTailLen caps the ephemeral preview: the draft shows the freshest part
// of the growing answer, not the whole buffer.
const draftTailLen = 1200

// streamDraft pushes the growing model text as an ephemeral draft preview
// (telegram sendMessageDraft, docs/channels.md): the user watches the answer
// being written instead of staring at a typing marker. The draft lives ~30
// seconds and is replaced by the real delivery; failures are silent — the
// draft is a bonus surface, never a dependency.
func (l *channelInboundLoop) streamDraft(ctx context.Context, settings agent.ChannelSettings, address, runID string, p *runProgress) {
	draft, ok := l.driver.(agent.DraftStreamer)
	if !ok {
		return
	}
	text := strings.TrimSpace(p.textBuf)
	if text == "" || len(text) <= p.lastDraftLen {
		return // nothing new since the last push
	}
	preview := text
	if len(preview) > draftTailLen {
		preview = "…" + preview[len(preview)-draftTailLen:]
	}
	draftCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := draft.SendDraft(draftCtx, l.httpClient, settings.Channels[l.driver.Type()], address, telegramDraftID(address, runID), preview); err != nil {
		return // transport rejected the draft (unsupported chat, old server) — stay quiet
	}
	p.lastDraftLen = len(text)
}

// telegramDraftID derives a stable non-zero draft id for one (chat, run):
// successive previews of the same run animate as one draft.
func telegramDraftID(address, runID string) int64 {
	h := sha256.Sum256([]byte(address + "\x00" + runID))
	id := int64(binary.BigEndian.Uint64(h[:8]) & 0x3fffffffffffffff)
	if id == 0 {
		id = 1
	}
	return id
}

// interimTextLimit caps what qualifies as an "interim one-liner": longer
// turn texts are the answer-in-progress or a real content block — voicing
// them would duplicate the final delivery.
const interimTextLimit = 300

// foldProgressEvent advances the narration state over one journal event.
// Turn texts accumulate until the turn completes; a short text is voiced
// when the NEXT turn starts — the final answer's turn is followed by the run
// completion, not another turn, so the answer never doubles as progress.
// The pending slot holds the latest meaningful line: newer narration
// replaces older (a displaced phase line repeats when its tool runs again).
func (l *channelInboundLoop) foldProgressEvent(event observation.Event, p *runProgress) {
	switch event.Type {
	case "model.text_delta":
		if text, _ := event.Data["text"].(string); text != "" && len(p.textBuf) < 2*interimTextLimit {
			p.textBuf += text
		}
	case "turn.completed":
		if text := strings.TrimSpace(p.textBuf); text != "" && len(text) <= interimTextLimit {
			p.pendingQuote = "💬 «" + strings.ReplaceAll(text, "\n", " ") + "»"
		}
		p.textBuf = ""
	case "turn.started":
		p.textBuf = "" // an unfinished fragment dies with its turn
	default:
		if phase := runPhase(event, p.lang); phase != "" && phase != p.lastPhase {
			p.pendingPhase = phase
		}
	}
}

// sendProgress delivers one progress line (no reply hint) and records the
// announcement state. Best-effort: a failed line costs nothing downstream.
func (l *channelInboundLoop) sendProgress(ctx context.Context, settings agent.ChannelSettings, address, line string, p *runProgress) {
	sendCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := l.driver.SendText(sendCtx, l.httpClient, settings.Channels[l.driver.Type()], address, agent.OutboundText{Body: line, Lang: p.lang, Thread: p.thread}); err != nil {
		l.log.Warn("run progress line", "channel", l.driver.Type(), "chat", address, "error", err)
		return
	}
	p.lastSent = time.Now()
}

// runPhase maps one journal event onto a human progress line in the dialog
// language; "" marks noise (model chatter, hint machinery, extraction) the
// chat should not hear about.
func runPhase(event observation.Event, lang string) string {
	switch event.Type {
	case "tool.started":
		tool, _ := event.Data["tool"].(string)
		switch tool {
		case "knowledge_explore":
			return agent.ChannelText(lang, "phase_explore")
		case "start_task":
			if project, _ := event.Data["project"].(string); project != "" {
				return agent.ChannelText(lang, "phase_start_task", project)
			}
			return agent.ChannelText(lang, "phase_start_task_plain")
		case "run_status":
			return agent.ChannelText(lang, "phase_status")
		case "remember", "remember_many":
			return agent.ChannelText(lang, "phase_remember")
		case "ask_human":
			return "" // the question itself arrives through the notify machinery
		default:
			if tool != "" {
				return agent.ChannelText(lang, "phase_tool", tool)
			}
			return ""
		}
	case "human.requested":
		return "" // the question itself arrives through the notify machinery
	default:
		return ""
	}
}

// eventSeq extracts the journal's monotonic sequence from an event id
// ("<source>/event/000042" → 42); unparseable ids keep the order by never
// advancing the cursor.
func eventSeq(eventID string) int {
	const sep = "/event/"
	i := strings.LastIndex(eventID, sep)
	if i < 0 {
		return 0
	}
	seq, err := strconv.Atoi(eventID[i+len(sep):])
	if err != nil {
		return 0
	}
	return seq
}

// currentRun resolves the run's live state; the raw row is the fallback when
// no Temporal resolver is wired (tests, degraded setups).
func (l *channelInboundLoop) currentRun(ctx context.Context, project, runID string) (workspace.Run, error) {
	if l.resolveRun != nil {
		return l.resolveRun(ctx, project, runID)
	}
	return l.store.GetRun(ctx, runID)
}

// liveRunStatus reports statuses that still leave the run room to produce an
// answer. Result statuses are open-ended (completed, failed, cancelled,
// turn_limit, timeout…): anything unknown with an answer stays deliverable.
func liveRunStatus(status string) bool {
	switch status {
	case "", "started", "running":
		return true
	default:
		return false
	}
}

// deliverUserNote steers a still-running routed run of this sender with the
// fresh chat message (docs/inbound-messages.md: the dialog continues while
// the work is in flight). Returns true when the message was consumed as a
// note — the intake pipeline must not start a competing classification run.
// The target run must be the sender's own (routed rows carry the ownership),
// live per the Temporal resolver, and the row keeps its routed status: the
// watcher already follows it and will deliver the final answer.
func (l *channelInboundLoop) deliverUserNote(ctx context.Context, channelSettings map[string]string, message agent.InboundMessage, senderUserID string) bool {
	if l.note == nil || l.resolveRun == nil {
		return false
	}
	text := strings.TrimSpace(message.Text)
	if text == "" && len(message.Files) == 0 {
		return false // nothing to say and nothing to hand over
	}
	routed, err := l.store.ListRoutedInboundMessages(ctx, senderUserID, 20)
	if err != nil {
		l.log.Warn("intake follow-up lookup", "channel", l.driver.Type(), "error", err)
		return false
	}
	for _, row := range routed {
		if row.TargetRunID == "" || row.ProjectID == "" {
			continue
		}
		run, err := l.resolveRun(ctx, row.ProjectID, row.TargetRunID)
		if err != nil || !liveRunStatus(run.Status) {
			continue // finished or gone — the next routed row may still be live
		}
		noteText := text
		if len(message.Files) > 0 {
			// Attachments ride into the live run's project workspace: the
			// agent reads them by path at the next turn boundary, same as
			// file answers to a direct question.
			saved, err := l.saveProjectFiles(ctx, row.ProjectID, message.Files)
			if err != nil {
				l.log.Warn("intake follow-up files", "channel", l.driver.Type(), "run", row.TargetRunID, "error", err)
				noteText = strings.TrimSpace("[File could not be received: " + err.Error() + "] " + noteText)
			} else {
				noteText = strings.TrimSpace("[Attached file: " + saved + "] " + noteText)
			}
		}
		workflowID := agent.WorkflowID(l.sourceID, row.ProjectID, row.TargetRunID)
		note := agent.UserNote{Text: noteText, ActorID: senderUserID}
		if nErr := l.note(ctx, workflowID, note); nErr != nil {
			// A terminal run (finished between the lookup and the signal) falls
			// back to classification; anything else is a real delivery failure.
			l.log.Warn("intake follow-up note", "channel", l.driver.Type(), "run", row.TargetRunID, "error", nErr)
			return false
		}
		_ = l.store.UpdateInboundMessage(ctx, workspace.InboundMessageID(message.Channel, message.ID), workspace.InboundMessageUpdate{
			SenderUserID: senderUserID, TargetRunID: row.TargetRunID, ProjectID: row.ProjectID,
			Status: workspace.InboundStatusRouted,
		})
		l.sendRoomNotice(ctx, channelSettings, message.ChatID,
			agent.ChannelText(agent.DetectLang(message.Text), "note_added"))
		l.log.Info("intake follow-up delivered", "channel", l.driver.Type(), "message", message.ID, "run", row.TargetRunID, "sender", senderUserID)
		return true
	}
	return false
}

// sendRoomNotice delivers a channel-neutral service notice to a chat.
// Best-effort by design: a failed notice costs nothing downstream.
func (l *channelInboundLoop) sendRoomNotice(ctx context.Context, channelSettings map[string]string, address, body string) {
	noticeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := l.driver.SendText(noticeCtx, l.httpClient, channelSettings, address, agent.OutboundText{Body: body}); err != nil {
		l.log.Warn("intake notice", "channel", l.driver.Type(), "chat", address, "error", err)
	}
}

// truncateForLog bounds a string by runes for logs, errors and signal payloads.
func truncateForLog(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "…"
}

// saveInboundFiles downloads the attachments of a file reply through the
// driver (only it can resolve the opaque references) into the project's
// persistent workspace ({sandbox}/projects/{project}/inbox/) and returns the
// container-side paths the run will see (/workspace/inbox/…). Multiple
// attachments land as comma-joined paths; names are transliterated like chat
// uploads, collisions get a timestamp prefix.
// saveProjectFiles downloads attachments through the driver into the
// project's persistent workspace inbox and returns the container-side paths
// the run will see (/workspace/inbox/…). Multiple attachments land as
// comma-joined paths; names are transliterated like chat uploads, collisions
// get a timestamp prefix.
func (l *channelInboundLoop) saveProjectFiles(ctx context.Context, projectID string, files []agent.InboundFile) (string, error) {
	root, err := sandboxRoot()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "projects", projectID, "inbox")
	saved, err := l.saveChannelFiles(ctx, files, dir)
	if err != nil {
		return "", err
	}
	for i, name := range saved {
		saved[i] = "/workspace/inbox/" + name
	}
	return strings.Join(saved, ", "), nil
}

// saveInitiativeFiles stores the attachments of an initiative message in a
// message-scoped staging dir ({root}/inbound/{key}/) and returns the absolute
// host paths for the row. The intake project is not used as the store: files
// move into the real project's inbox only when start_task resolves where the
// task lands — until then nothing clutters a project workspace.
func (l *channelInboundLoop) saveInitiativeFiles(ctx context.Context, rowID string, files []agent.InboundFile) ([]string, error) {
	root, err := sandboxRoot()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "inbound", inboundStagingKey(rowID))
	names, err := l.saveChannelFiles(ctx, files, dir)
	if err != nil {
		return nil, err
	}
	// Absolute host paths: the row outlives the loop cycle, and start_task
	// resolves them into the target project's inbox later.
	paths := make([]string, 0, len(names))
	for _, name := range names {
		paths = append(paths, filepath.Join(dir, name))
	}
	return paths, nil
}

// sandboxRoot resolves the persistent workspace root inbound files live under.
func sandboxRoot() (string, error) {
	root := strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_ROOT"))
	if root == "" {
		return "", errors.New("KERNEL_SANDBOX_ROOT is not configured")
	}
	return root, nil
}

// inboundStagingKey derives a filesystem-safe, deterministic dir name from the
// inbound row id (inbound/{channel}/{message_id}).
func inboundStagingKey(rowID string) string {
	digest := sha256.Sum256([]byte(rowID))
	return hex.EncodeToString(digest[:])[:16]
}

// saveChannelFiles downloads attachments through the driver (only it can
// resolve the opaque references) into dir and returns the stored file names.
func (l *channelInboundLoop) saveChannelFiles(ctx context.Context, files []agent.InboundFile, dir string) ([]string, error) {
	fetcher, ok := l.poller.(agent.ChannelFileFetcher)
	if !ok {
		return nil, fmt.Errorf("channel %s cannot receive files", l.driver.Type())
	}
	settings := agent.ChannelSettingsFromEnv()
	if l.settings != nil {
		if stored, err := l.settings(ctx); err == nil {
			settings = stored.OverlayEnv()
		}
	}
	channelSettings := settings.Channels[l.driver.Type()]
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return nil, err
	}
	saved := make([]string, 0, len(files))
	for _, file := range files {
		payload, err := fetcher.FetchFile(ctx, l.httpClient, channelSettings, file)
		if err != nil {
			return nil, err
		}
		name := safeFileName(file.Name)
		target := filepath.Join(dir, name)
		if _, err := os.Stat(target); err == nil {
			name = time.Now().UTC().Format("20060102-150405") + "-" + name
			target = filepath.Join(dir, name)
		}
		if err := os.WriteFile(target, payload, 0o666); err != nil {
			return nil, err
		}
		saved = append(saved, name)
	}
	return saved, nil
}

// safeFileName normalizes an inbound attachment name the same way chat
// uploads are: base name, transliterated, slugified, extension preserved.
func safeFileName(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	ext := strings.ToLower(filepath.Ext(name))
	if ext == "." || strings.ContainsAny(ext, " /") {
		// "..." and similar junk yield a lone-dot extension; drop it.
		ext = ""
	}
	base := strings.TrimSuffix(name, filepath.Ext(name))
	slug := slugify(translit(base))
	if slug == "" || slug == "untitled" {
		slug = "attachment"
	}
	return slug + ext
}

// sleepContext waits for d or ctx cancellation; false means the ctx is done.
func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
