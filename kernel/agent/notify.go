package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Notification delivery for human interactions
// (docs/triggers-and-escalations.md §6-7, §14). The agent addresses a user;
// the kernel resolves the recipient's profile, picks the preferred channel
// and hands the message to the matching transport adapter. Delivery problems
// never fail the run — they surface as notification.sent events with a
// failed status and a bounded detail.

// ActivityNotifyChannel delivers one ask_human request to the recipient's
// preferred channel. The web channel is a no-op: the UI inbox already
// renders pending questions from the event stream.
const ActivityNotifyChannel = "kernel.notify_channel"

type MatrixHumanThread struct {
	ConversationID, RoomID, RootEventID, BotID, OwnerID string
}

// NotifyChannelRequest is the workflow-side input for one delivery attempt.
type NotifyChannelRequest struct {
	MatrixThread       *MatrixHumanThread
	MatrixApprovalHash string
	// OneWay marks a notification (notify_human): a message with no answer
	// expected — no human_request row, no buttons/forms, honest failures when
	// the recipient has no outbound channel. Question carries the text.
	OneWay         bool
	Project        string
	RunID          string
	OperationID    string
	Recipient      string // logical recipient: user:id, role:x, org:unit, project_owner, or ''
	ActorID        string // run actor, used when the agent named no recipient
	AgentID        string
	Question       string
	Context        string
	Options        []string
	TimeoutSeconds int
	TimeoutPolicy  string
	// Schema is the optional form the human fills instead of free text
	// (docs/interactive-HITL.md §7): a bounded JSON Schema object delivered
	// with the question and enforced server-side on submission. nil = plain
	// question (options + free text).
	Schema json.RawMessage
	// FormURL is the minted hosted-form link for this ask (docs/interactive-
	// HITL.md §6.2) — filled by the notify activity before the channel pick;
	// outboundText forwards it so channels render the fill-the-form button.
	FormURL string
	// ExecutionIdentityID scopes whom this run may address (§30); empty for
	// manual runs without an identity.
	ExecutionIdentityID string
}

// NotificationDelivery is the outcome recorded on the notification.sent
// event: which transport carried (or would have carried) the message.
type NotificationDelivery struct {
	Recipient string `json:"recipient"`
	Channel   string `json:"channel"`
	Status    string `json:"status"` // delivered | skipped | failed
	Detail    string `json:"detail,omitempty"`
	// ThreadRef is the conversation thread the question landed in on
	// thread-capable transports (slack ts; docs/channels.md §9): the posted
	// message id, or the thread a follow-up joined. Empty otherwise.
	ThreadRef string `json:"thread_ref,omitempty"`
	// SourceMessageRef is the exact message id of the posted interaction.
	SourceMessageRef   string `json:"source_message_ref,omitempty"`
	matrixQuestionBody string
	matrixSender       string
	matrixTransaction  string
	// DeliveredTo is the team fan-out breakdown (docs/inbound-messages.md §8):
	// one entry per unit member. Empty for single-recipient requests.
	DeliveredTo []DeliveryTarget `json:"delivered_to,omitempty"`
}

// DeliveryTarget is one member's outcome inside an org: fan-out.
type DeliveryTarget struct {
	UserID  string `json:"user_id"`
	Channel string `json:"channel"`
	Status  string `json:"status"` // delivered | skipped | failed
	Detail  string `json:"detail,omitempty"`
	// ThreadRef is this member's conversation thread on thread-capable
	// transports — slack-style threads are per posted copy.
	ThreadRef        string `json:"thread_ref,omitempty"`
	SourceMessageRef string `json:"source_message_ref,omitempty"`
}

// recipientChannels is the profile slice the delivery resolution needs.
type recipientChannels struct {
	Channels  []recipientChannel `json:"channels"`
	Preferred string             `json:"preferred_channel"`
}

type recipientChannel struct {
	Type    string `json:"type"`
	Address string `json:"address"`
	Enabled bool   `json:"enabled"`
	// SenderID is the owner's own identity in this channel (mxid for matrix):
	// the input for DM resolution when the address is left empty.
	SenderID string `json:"sender_id"`
}

// NotifyChannel is the activity entry point. It never returns an error:
// delivery failures are part of the result so a broken transport cannot
// take the paused run down with it.
func (a *Activities) NotifyChannel(ctx context.Context, request NotifyChannelRequest) (NotificationDelivery, error) {
	if request.MatrixThread != nil {
		if request.OneWay {
			return a.notifyMatrixThreadNotice(ctx, request)
		}
		return a.notifyMatrixHumanThread(ctx, request)
	}
	// Одностороннее уведомление адресует одного человека: fan-out по org-unit
	// и должности — контракт вопроса (ask_human), там и остаётся.
	if request.OneWay && (strings.HasPrefix(request.Recipient, "org:") || strings.HasPrefix(request.Recipient, "title:")) {
		return NotificationDelivery{Recipient: strings.TrimPrefix(request.Recipient, "org:"), Channel: "web", Status: "rejected", Detail: "one-way notices address one person; group asks go through ask_human"}, nil
	}
	delivery := a.resolveAndDeliver(ctx, request)
	// One-way notices carry no answerable question — no entity row; the inbox
	// lists asks only.
	if !request.OneWay {
		_ = a.recordHumanRequest(ctx, request, delivery)
	}
	return delivery, nil
}

// notifyMatrixThreadNotice delivers a one-way notice into the owner's Matrix
// thread (notify_human). Unlike notifyMatrixHumanThread it records no
// human_request row and expects no answer: the text rides the thread's
// outbound queue, so delivery survives a kernel restart, and the Matrix
// receipt registers the thread as a conversation — a reply in it resolves
// instead of bouncing with «тред не зарегистрирован».
func (a *Activities) notifyMatrixThreadNotice(ctx context.Context, request NotifyChannelRequest) (NotificationDelivery, error) {
	thread := request.MatrixThread
	delivery := NotificationDelivery{Recipient: thread.OwnerID, Channel: "matrix", ThreadRef: thread.RootEventID, Status: "failed"}
	users, ok := a.fetchWorkspaceUsers(ctx)
	if !ok {
		return delivery, fmt.Errorf("workspace user list unavailable")
	}
	target, found := ResolveRecipient(request.Recipient, request.ActorID, users)
	if !found || target.ID != thread.OwnerID {
		// Тред не спамим: отказ видит модель — она упомянет обновление в ответе.
		delivery.Status = "rejected"
		delivery.Detail = "Уведомление в треде может быть адресовано только его владельцу."
		return delivery, nil
	}
	if request.ExecutionIdentityID != "" {
		if allowed, detail := a.identityAllowsHuman(ctx, request.ExecutionIdentityID, target.ID); !allowed {
			delivery.Status, delivery.Detail = "rejected", detail
			return delivery, nil
		}
	}
	for _, channel := range target.Channels {
		if channel.Type == "matrix" && channel.Enabled && channel.Address == thread.RoomID && channel.SenderID != "" {
			if a.QueueMatrixNotice == nil {
				return delivery, errors.New("Matrix notice queue is unavailable")
			}
			transports := a.transports(ctx)
			body := notificationNoticeText(request, transports.UIURL)
			txnID := "temporality-notify-" + transactionFingerprint(thread.RoomID, request.OperationID)
			// Ставим в очередь, а не шлём напрямую: подтверждение доставки
			// запишет обработчик Outbox и зарегистрирует тред как разговор.
			if err := a.QueueMatrixNotice(ctx, *thread, request, channel.SenderID, body, txnID); err != nil {
				delivery.Detail = truncate(err.Error(), 300)
				return delivery, err
			}
			delivery.Status = "queued"
			return delivery, nil
		}
	}
	delivery.Detail = "Matrix room is no longer enabled for the thread owner"
	return delivery, nil
}

func (a *Activities) notifyMatrixHumanThread(ctx context.Context, request NotifyChannelRequest) (NotificationDelivery, error) {
	thread := request.MatrixThread
	delivery := NotificationDelivery{Recipient: thread.OwnerID, Channel: "matrix", ThreadRef: thread.RootEventID, Status: "pending"}
	users, ok := a.fetchWorkspaceUsers(ctx)
	if !ok {
		return delivery, fmt.Errorf("workspace user list unavailable")
	}
	target, found := ResolveRecipient(request.Recipient, request.ActorID, users)
	txnID := "temporality-ask-" + transactionFingerprint(thread.RoomID, request.OperationID)
	if !found || target.ID != thread.OwnerID {
		delivery.Status = "rejected"
		delivery.Detail = "В этом треде ответ может дать только его владелец. Запросы другим людям пока не поддерживаются."
		settings := a.transports(ctx).Channels["matrix"]
		botID, err := matrixBotID(ctx, a.HTTP, strings.TrimRight(setting(settings, "homeserver"), "/"), TrimBearerPrefix(setting(settings, "access_token")))
		if err != nil || botID != thread.BotID {
			return delivery, nil
		}
		_, err = (matrixDriver{}).SendTextWithTransaction(ctx, a.HTTP, settings, thread.RoomID, delivery.Detail, thread.RootEventID, txnID)
		return delivery, err
	}
	// Перед отправкой вопроса проверяем, что владелец по-прежнему зарегистрировал эту комнату.
	for _, channel := range target.Channels {
		if channel.Type == "matrix" && channel.Enabled && channel.Address == thread.RoomID && channel.SenderID != "" {
			delivery.matrixSender = channel.SenderID
			break
		}
	}
	if delivery.matrixSender == "" {
		return delivery, fmt.Errorf("Matrix room is no longer enabled for the thread owner")
	}
	if request.ExecutionIdentityID != "" {
		if allowed, detail := a.identityAllowsHuman(ctx, request.ExecutionIdentityID, target.ID); !allowed {
			delivery.Status, delivery.Detail = "rejected", detail
			return delivery, nil
		}
	}
	body := notificationText(request, "")
	if request.MatrixApprovalHash != "" {
		body += "\n\nОтветьте «да» через Reply на это сообщение или «отмена», чтобы отклонить запрос."
	} else if len(request.Options) > 0 || len(request.Schema) > 0 {
		body += "\n\nОтветьте через Reply на это сообщение."
	}
	// Activity завершает только постановку. Matrix ID запишет обработчик Outbox.
	delivery.matrixQuestionBody, delivery.matrixTransaction = body, txnID
	if err := a.recordHumanRequest(ctx, request, delivery); err != nil {
		return delivery, err
	}
	delivery.Status = "queued"
	return delivery, nil
}

// validTimeoutPolicy reports whether s is one of the §33 policies. The
// empty string is valid (the workflow defaults it to fallback).
func validTimeoutPolicy(s string) bool {
	switch s {
	case "", "fail", "retry", "fallback", "escalate", "cancel":
		return true
	}
	return false
}

// ActivityCloseHumanRequest closes a human_request row when its wait ends
// (docs/org-structure.md §28): answered, cancelled or expired. Called from
// the workflow after awaitApproval resolves; the lazy sweep in the list
// endpoint is the safety net.
const ActivityCloseHumanRequest = "kernel.close_human_request"

// CloseHumanRequestInput is the workflow-side input for the close activity.
type CloseHumanRequestInput struct {
	OperationID string
	Status      string // answered | cancelled | expired
	Response    string
	ActorID     string
}

// CloseHumanRequest never fails the run: a storage problem leaves the row to
// the lazy expiry sweep (expired) or keeps it delivered (answered rows keep
// pointing at the resolved answer in events).
func (a *Activities) CloseHumanRequest(ctx context.Context, input CloseHumanRequestInput) error {
	endpoint := fmt.Sprintf("%s/v1/workspace/human-requests/%s/close", a.WorkspaceURL, url.PathEscape(input.OperationID))
	body := map[string]any{"status": input.Status, "response": input.Response, "actor_id": input.ActorID}
	_, _, err := a.workspaceDo(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		slog.Error("close human request", "operation", input.OperationID, "status", input.Status, "error", err)
	}
	return nil
}

func (a *Activities) deliverNotification(ctx context.Context, request NotifyChannelRequest) NotificationDelivery {
	delivery := a.resolveAndDeliver(ctx, request)
	// Persist the request as a first-class entity (§28): pending → delivered
	// (or rejected when §30 forbids the recipient). Delivery problems never
	// fail the run — they are part of the recorded outcome.
	_ = a.recordHumanRequest(ctx, request, delivery)
	return delivery
}

// resolveAndDeliver runs recipient resolution (§26) and channel delivery.
// Team recipients (org:<unit>, docs/inbound-messages.md §8) take the fan-out
// path: every active member gets their own copy, any member may answer.
func (a *Activities) resolveAndDeliver(ctx context.Context, request NotifyChannelRequest) NotificationDelivery {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	denied := func(reason string) NotificationDelivery {
		return NotificationDelivery{Recipient: strings.TrimPrefix(request.Recipient, "user:"), Channel: "web", Status: "rejected", Detail: reason}
	}
	users, ok := a.fetchWorkspaceUsers(ctx)
	if !ok {
		return denied("workspace user list unavailable")
	}
	if strings.HasPrefix(request.Recipient, "org:") {
		return a.deliverToUnit(ctx, request, users, strings.TrimSpace(strings.TrimPrefix(request.Recipient, "org:")))
	}
	// Job-title fan-out (docs/org-structure.md §3.3): `title:qa` reaches every
	// active user whose job title matches the substring (case-insensitive) —
	// the natural address for «позови всех тестировщиков» without a unit that
	// mirrors the function.
	if strings.HasPrefix(request.Recipient, "title:") {
		return a.deliverToJobTitle(ctx, request, users, strings.TrimSpace(strings.TrimPrefix(request.Recipient, "title:")))
	}
	target, found := ResolveRecipient(request.Recipient, request.ActorID, users)
	if !found {
		return denied("recipient could not be resolved to a workspace user")
	}
	// §30: an execution identity restricts whom the run may address. The
	// check runs at ask time with the identity's current human_targets.
	if request.ExecutionIdentityID != "" {
		allowed, detail := a.identityAllowsHuman(ctx, request.ExecutionIdentityID, target.ID)
		if !allowed {
			return denied(detail)
		}
	}
	settings := a.transports(ctx)
	channel, mode := pickChannel(recipientChannels{Channels: target.Channels, Preferred: target.Preferred}, settings.Configured)
	// When every channel fell away, the web inbox tile must say WHY — the
	// silent fallback read to users as «the bot ignores my messages» (a
	// deleted transport config with the personal row still present was the
	// report that motivated this). Skips name each enabled channel and its
	// reason.
	if mode == "web" {
		// One-way notices have no web surface: the inbox lists answerable asks
		// only. An honest failure beats a fake «delivered» the model would
		// report to a user who never saw anything.
		if request.OneWay {
			return NotificationDelivery{Recipient: target.ID, Channel: "web", Status: "failed", Detail: "recipient has no outbound channel; a one-way notice has no web surface — mention this update in the run's reply instead"}
		}
		if detail := channelSkipDetail(target.Channels, settings.Configured); detail != "" {
			slog.Warn("notify: all channels unavailable, falling back to web inbox", "recipient", target.ID, "skips", detail)
			if target.Preferred != "" && target.Preferred != "web" {
				return NotificationDelivery{Recipient: target.ID, Channel: "web", Status: "delivered", Detail: fmt.Sprintf("preferred channel %s unavailable (%s); fell back to web inbox", target.Preferred, detail)}
			}
			return NotificationDelivery{Recipient: target.ID, Channel: "web", Status: "delivered", Detail: fmt.Sprintf("no deliverable channel (%s); fell back to web inbox", detail)}
		}
	}
	// A channel delivery failure must never turn an ANSWERABLE question into a
	// closed one (the 2026-12-25 incident: the matrix send failed, the row was
	// born «failed», and the human — looking at the web card, with the
	// workflow still waiting — could not answer: «request is failed — the
	// answer is not applied again»). The web inbox renders the card from the
	// human.requested event and is a first-class delivery surface: on any
	// channel failure the ask lands THERE, delivered, with the failure named
	// in the detail. One-way notices stay failed — there is nothing to answer
	// anywhere and no card to show.
	channelFailedFallback := func(channelType string, sendErr error) NotificationDelivery {
		if request.OneWay {
			return NotificationDelivery{Recipient: target.ID, Channel: channelType, Status: "failed", Detail: truncate(sendErr.Error(), 300)}
		}
		slog.Warn("notify: channel delivery failed, falling back to web inbox",
			"recipient", target.ID, "channel", channelType, "error", truncate(sendErr.Error(), 300))
		return NotificationDelivery{
			Recipient: target.ID, Channel: "web", Status: "delivered",
			Detail: truncate(fmt.Sprintf("channel %s failed (%s); answer in the web inbox", channelType, sendErr.Error()), 300),
		}
	}
	// Hosted form link (docs/interactive-HITL.md §6.2): a schema ask mints a
	// scoped-secret page URL — one per ask, before the channel pick, so every
	// delivery (channel retries included) carries the same link. The base is
	// the same public UI URL the notification links already use; the page and
	// the answer API live behind /kernel-api on the kernel (the form routes
	// are token-authed, no harness login).
	if len(request.Schema) > 0 && strings.TrimSpace(settings.UIURL) != "" {
		if link, err := a.mintFormLink(ctx, request); err == nil {
			request.FormURL = strings.TrimRight(settings.UIURL, "/") + "/kernel-api/forms/" + link
		} else {
			slog.Warn("notify: mint form link", "operation", request.OperationID, "error", err.Error())
		}
	}
	if mode != "web" {
		// An empty address means the transport resolves the conversation itself
		// (matrix: the user's DM room with the bot, from their registered mxid).
		deliveryAddress := channel.Address
		if strings.TrimSpace(deliveryAddress) == "" {
			resolved, rErr := a.resolveChannelAddress(ctx, channel.Type, "", channel.SenderID)
			if rErr != nil {
				return channelFailedFallback(channel.Type, rErr)
			}
			deliveryAddress = resolved
		}
		// Follow-ups of the same run join the previous ask's conversation
		// thread (docs/channels.md §9) — new threads only for new runs.
		thread := a.channelThread(ctx, channel.Type, request, target.ID)
		postedID, err := a.sendToChannel(ctx, channel.Type, deliveryAddress, request, settings, thread)
		if err != nil {
			return channelFailedFallback(channel.Type, err)
		}
		return NotificationDelivery{Recipient: target.ID, Channel: channel.Type, Status: "delivered", ThreadRef: conversationThreadRef(channel.Type, thread, postedID), SourceMessageRef: postedID}
	}
	detail := "web inbox"
	if target.Preferred != "" && target.Preferred != "web" {
		detail = fmt.Sprintf("preferred channel %s unavailable, fell back to web inbox", target.Preferred)
	}
	if request.OneWay {
		return NotificationDelivery{Recipient: target.ID, Channel: "web", Status: "failed", Detail: "recipient has no outbound channel; a one-way notice has no web surface — mention this update in the run's reply instead"}
	}
	return NotificationDelivery{Recipient: target.ID, Channel: "web", Status: "delivered", Detail: detail}
}

// deliverToJobTitle fans one ask out to every active user whose job title
// matches the substring (case-insensitive) — the group address for functions
// that cross-cut org units («позови всех тестировщиков»). Deterministic order:
// role seniority, then name.
func (a *Activities) deliverToJobTitle(ctx context.Context, request NotifyChannelRequest, users []WorkspaceUser, title string) NotificationDelivery {
	if title == "" {
		return NotificationDelivery{Recipient: "title:", Channel: "web", Status: "rejected", Detail: "empty job title in recipient"}
	}
	settings := a.transports(ctx)
	needle := strings.ToLower(title)
	members := make([]WorkspaceUser, 0, 4)
	for _, u := range users {
		if u.Active && strings.Contains(strings.ToLower(u.JobTitle), needle) {
			members = append(members, u)
		}
	}
	if len(members) == 0 {
		return NotificationDelivery{Recipient: "title:" + title, Channel: "web", Status: "rejected", Detail: fmt.Sprintf("no active user carries job title matching %q", title)}
	}
	sort.SliceStable(members, func(i, j int) bool {
		pi, pj := rolePriority(members[i].Role), rolePriority(members[j].Role)
		if pi != pj {
			return pi < pj
		}
		return members[i].Name < members[j].Name
	})
	targets := make([]DeliveryTarget, 0, len(members))
	delivered := 0
	for _, member := range members {
		if request.ExecutionIdentityID != "" {
			allowed, detail := a.identityAllowsHuman(ctx, request.ExecutionIdentityID, member.ID)
			if !allowed {
				targets = append(targets, DeliveryTarget{UserID: member.ID, Channel: "web", Status: "skipped", Detail: detail})
				continue
			}
		}
		channel, mode := pickChannel(recipientChannels{Channels: member.Channels, Preferred: member.Preferred}, settings.Configured)
		if mode == "web" {
			targets = append(targets, DeliveryTarget{UserID: member.ID, Channel: "web", Status: "delivered", Detail: "web inbox"})
			delivered++
			continue
		}
		deliveryAddress := channel.Address
		if strings.TrimSpace(deliveryAddress) == "" {
			resolved, rErr := a.resolveChannelAddress(ctx, channel.Type, "", channel.SenderID)
			if rErr != nil {
				targets = append(targets, DeliveryTarget{UserID: member.ID, Channel: channel.Type, Status: "failed", Detail: truncate(rErr.Error(), 300)})
				continue
			}
			deliveryAddress = resolved
		}
		thread := a.channelThread(ctx, channel.Type, request, member.ID)
		postedID, sendErr := a.sendToChannel(ctx, channel.Type, deliveryAddress, request, settings, thread)
		if sendErr != nil {
			targets = append(targets, DeliveryTarget{UserID: member.ID, Channel: channel.Type, Status: "failed", Detail: truncate(sendErr.Error(), 300)})
			continue
		}
		targets = append(targets, DeliveryTarget{UserID: member.ID, Channel: channel.Type, Status: "delivered", ThreadRef: conversationThreadRef(channel.Type, thread, postedID), SourceMessageRef: postedID})
		delivered++
	}
	status := "failed"
	if delivered > 0 {
		status = "delivered"
	}
	return NotificationDelivery{
		Recipient:   "title:" + title,
		Channel:     "multi",
		Status:      status,
		Detail:      fmt.Sprintf("%d/%d users with job title ~%q reached", delivered, len(members), title),
		DeliveredTo: targets,
	}
}

// deliverToUnit fans one ask_human out to every active member of the unit
// (docs/inbound-messages.md §8). Direct members only — the subtree inherits
// visibility, not team membership. The unit's own head leads the delivery
// order (nearest explicit manager first), then role seniority, then name —
// deterministic for a given directory snapshot. "Head first" is priority in
// the list, not authority over the answer: whoever replies first closes the
// request.
func (a *Activities) deliverToUnit(ctx context.Context, request NotifyChannelRequest, users []WorkspaceUser, unitID string) NotificationDelivery {
	if unitID == "" {
		return NotificationDelivery{Recipient: unitID, Channel: "web", Status: "rejected", Detail: "empty org unit in recipient"}
	}
	settings := a.transports(ctx)
	// Members: active users placed directly in the unit.
	members := make([]WorkspaceUser, 0, len(users))
	unitKnown := false
	for _, u := range users {
		if u.OrgUnitID == unitID {
			unitKnown = true
			if u.Active {
				members = append(members, u)
			}
		}
	}
	if !unitKnown {
		return NotificationDelivery{Recipient: unitID, Channel: "web", Status: "rejected", Detail: fmt.Sprintf("org unit %q not found", unitID)}
	}
	if len(members) == 0 {
		return NotificationDelivery{Recipient: unitID, Channel: "web", Status: "rejected", Detail: fmt.Sprintf("org unit %q has no active members", unitID)}
	}
	// Head first: the unit's own head when they are a member, else nothing —
	// an ancestor's head is not part of this team's delivery list.
	headFirst := ""
	if units, ok := a.fetchOrgUnits(ctx); ok {
		for _, unit := range units {
			if unit.ID == unitID {
				headFirst = unit.HeadUserID
				break
			}
		}
	}
	sort.SliceStable(members, func(i, j int) bool {
		if (members[i].ID == headFirst) != (members[j].ID == headFirst) {
			return members[i].ID == headFirst
		}
		pi, pj := rolePriority(members[i].Role), rolePriority(members[j].Role)
		if pi != pj {
			return pi < pj
		}
		return members[i].Name < members[j].Name
	})

	targets := make([]DeliveryTarget, 0, len(members))
	delivered := 0
	for _, member := range members {
		if request.ExecutionIdentityID != "" {
			// §30 applies per member: an identity may not address someone → their
			// copy is skipped, the rest of the team still gets asked.
			allowed, detail := a.identityAllowsHuman(ctx, request.ExecutionIdentityID, member.ID)
			if !allowed {
				targets = append(targets, DeliveryTarget{UserID: member.ID, Channel: "web", Status: "skipped", Detail: detail})
				continue
			}
		}
		channel, mode := pickChannel(recipientChannels{Channels: member.Channels, Preferred: member.Preferred}, settings.Configured)
		if mode != "web" {
			// Same empty-address DM resolution as the direct path above.
			deliveryAddress := channel.Address
			if strings.TrimSpace(deliveryAddress) == "" {
				resolved, rErr := a.resolveChannelAddress(ctx, channel.Type, "", channel.SenderID)
				if rErr != nil {
					targets = append(targets, DeliveryTarget{UserID: member.ID, Channel: channel.Type, Status: "failed", Detail: truncate(rErr.Error(), 200)})
					continue
				}
				deliveryAddress = resolved
			}
			// Per-member thread: every copy opens (or joins) its own
			// conversation thread in the member's chat.
			thread := a.channelThread(ctx, channel.Type, request, member.ID)
			postedID, err := a.sendToChannel(ctx, channel.Type, deliveryAddress, request, settings, thread)
			if err != nil {
				targets = append(targets, DeliveryTarget{UserID: member.ID, Channel: channel.Type, Status: "failed", Detail: truncate(err.Error(), 200)})
				continue
			}
			targets = append(targets, DeliveryTarget{UserID: member.ID, Channel: channel.Type, Status: "delivered", ThreadRef: conversationThreadRef(channel.Type, thread, postedID), SourceMessageRef: postedID})
			delivered++
			continue
		}
		targets = append(targets, DeliveryTarget{UserID: member.ID, Channel: "web", Status: "delivered", Detail: "web inbox"})
		delivered++
	}
	status := "failed"
	if delivered > 0 {
		status = "delivered"
	}
	return NotificationDelivery{
		Recipient:   unitID,
		Channel:     "multi",
		Status:      status,
		Detail:      fmt.Sprintf("%d/%d unit members reached", delivered, len(members)),
		DeliveredTo: targets,
	}
}

// recordHumanRequest upserts the human_request row with the delivery
// outcome. Best-effort: storage problems surface in logs but never break the
// paused run — the entity tracks the question, not the delivery logistics.
func (a *Activities) recordHumanRequest(ctx context.Context, request NotifyChannelRequest, delivery NotificationDelivery) error {
	var expiresAt any
	if request.TimeoutSeconds > 0 {
		expiresAt = time.Now().UTC().Add(time.Duration(request.TimeoutSeconds) * time.Second)
	}
	if request.Options == nil {
		request.Options = []string{}
	}
	// Team fan-out: resolved_user/channel mirror the first reached member for
	// backward-compatible display, while the delivery rows carry every member.
	// thread_ref follows the same mirror — one conversation anchor per request.
	resolvedUser, channel := delivery.Recipient, delivery.Channel
	threadRef := delivery.ThreadRef
	sourceMessageRef := delivery.SourceMessageRef
	var deliveries []map[string]any
	firstPicked := false
	for _, target := range delivery.DeliveredTo {
		if target.Status == "delivered" && !firstPicked {
			resolvedUser, channel = target.UserID, target.Channel
			threadRef = target.ThreadRef
			sourceMessageRef = target.SourceMessageRef
			firstPicked = true
		}
		status := target.Status
		if status == "skipped" {
			status = "failed" // no copy was sent — nothing to answer
		}
		entry := map[string]any{"user_id": target.UserID, "channel": target.Channel, "status": status}
		if target.ThreadRef != "" {
			entry["thread_ref"] = target.ThreadRef
		}
		if target.SourceMessageRef != "" {
			entry["source_message_ref"] = target.SourceMessageRef
		}
		if target.Detail != "" && status == "failed" {
			entry["detail"] = target.Detail
		}
		deliveries = append(deliveries, entry)
	}
	body := map[string]any{
		"id":                    request.OperationID,
		"run_id":                request.RunID,
		"project_id":            request.Project,
		"agent_id":              request.AgentID,
		"recipient":             request.Recipient,
		"resolved_user":         resolvedUser,
		"question":              request.Question,
		"context":               request.Context,
		"options":               request.Options,
		"status":                delivery.Status,
		"channel":               channel,
		"thread_ref":            threadRef,
		"source_message_ref":    sourceMessageRef,
		"timeout_seconds":       request.TimeoutSeconds,
		"timeout_policy":        request.TimeoutPolicy,
		"execution_identity_id": request.ExecutionIdentityID,
		"expires_at":            expiresAt,
	}
	if len(request.Schema) > 0 {
		body["schema"] = request.Schema
	}
	if request.MatrixThread != nil {
		body["matrix_conversation_id"] = request.MatrixThread.ConversationID
		body["matrix_approval_hash"] = request.MatrixApprovalHash
		body["matrix_question_body"] = delivery.matrixQuestionBody
		body["matrix_sender"] = delivery.matrixSender
		body["matrix_transaction_id"] = delivery.matrixTransaction
		body["matrix_bot_id"] = request.MatrixThread.BotID
	}
	if deliveries != nil {
		body["deliveries"] = deliveries
	}
	return a.postHumanRequest(ctx, body)
}

func (a *Activities) postHumanRequest(ctx context.Context, body map[string]any) error {
	endpoint := fmt.Sprintf("%s/v1/workspace/human-requests", a.WorkspaceURL)
	_, status, err := a.workspaceDo(ctx, http.MethodPost, endpoint, body)
	// Для Matrix запись тела должна пройти до отправки, включая проверку срока.
	if err == nil && body["matrix_conversation_id"] != nil && status != http.StatusCreated {
		err = fmt.Errorf("workspace rejected Matrix human request: HTTP %d", status)
	}
	if err != nil {
		slog.Error("record human request", "operation", body["id"], "error", err)
	}
	return err
}

// WorkspaceUser is the resolution input: one user's identity, position and
// communication channels.
type WorkspaceUser struct {
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	Role      string             `json:"role"`
	Active    bool               `json:"active"`
	OrgUnitID string             `json:"org_unit_id"`
	JobTitle  string             `json:"job_title"`
	Channels  []recipientChannel `json:"channels"`
	Preferred string             `json:"preferred_channel"`
}

// fetchWorkspaceUsers pulls the resolution input once per delivery.
func (a *Activities) fetchWorkspaceUsers(ctx context.Context) ([]WorkspaceUser, bool) {
	endpoint := fmt.Sprintf("%s/v1/workspace/users", a.WorkspaceURL)
	body, status, err := a.workspaceDo(ctx, http.MethodGet, endpoint, nil)
	if err != nil || status != http.StatusOK {
		return nil, false
	}
	var list struct {
		Users []WorkspaceUser `json:"users"`
	}
	if json.Unmarshal([]byte(body), &list) != nil {
		return nil, false
	}
	return list.Users, true
}

// identityAllowsHuman checks the identity's human_targets (§30): "*" or an
// empty list allows anyone; otherwise the resolved user must be listed. Fails
// closed when the policy source is unavailable.
func (a *Activities) identityAllowsHuman(ctx context.Context, identityID, userID string) (bool, string) {
	endpoint := fmt.Sprintf("%s/v1/workspace/execution-identities", a.WorkspaceURL)
	body, status, err := a.workspaceDo(ctx, http.MethodGet, endpoint, nil)
	if err != nil || status != http.StatusOK {
		return false, fmt.Sprintf("execution identity %q could not be loaded", identityID)
	}
	var list struct {
		Identities []struct {
			ID           string   `json:"id"`
			HumanTargets []string `json:"human_targets"`
		} `json:"identities"`
	}
	if json.Unmarshal([]byte(body), &list) != nil {
		return false, fmt.Sprintf("execution identity %q could not be parsed", identityID)
	}
	for _, identity := range list.Identities {
		if identity.ID != identityID {
			continue
		}
		if len(identity.HumanTargets) == 0 {
			return true, ""
		}
		for _, allowed := range identity.HumanTargets {
			if allowed == "*" || allowed == userID {
				return true, ""
			}
		}
		return false, fmt.Sprintf("execution identity %q may not address user %q", identityID, userID)
	}
	return false, fmt.Sprintf("execution identity %q no longer exists", identityID)
}

// ResolveRecipient maps a logical recipient (§26) to a concrete workspace
// user: explicit user id/name, role:, org:, project_owner, or the run actor
// as the default. Tie-breaking picks the first active match — deterministic
// for a given users list.
func ResolveRecipient(recipient, actor string, users []WorkspaceUser) (WorkspaceUser, bool) {
	normalize := func(raw string) string {
		value := strings.TrimSpace(raw)
		value = strings.TrimPrefix(value, "user:")
		return strings.TrimSpace(value)
	}
	byName := func(id string) (WorkspaceUser, bool) {
		for _, u := range users {
			if u.Active && (u.ID == id || u.Name == id) {
				return u, true
			}
		}
		return WorkspaceUser{}, false
	}
	switch {
	case strings.HasPrefix(recipient, "role:"):
		role := strings.TrimSpace(strings.TrimPrefix(recipient, "role:"))
		for _, u := range users {
			if u.Active && u.Role == role {
				return u, true
			}
		}
		return WorkspaceUser{}, false
	case strings.HasPrefix(recipient, "org:"):
		unit := strings.TrimSpace(strings.TrimPrefix(recipient, "org:"))
		for _, u := range users {
			if u.Active && u.OrgUnitID == unit {
				return u, true
			}
		}
		return WorkspaceUser{}, false
	case recipient == "project_owner":
		// Projects carry no owner field yet (docs/org-structure.md §14); the
		// installation admin is the steward until explicit ownership lands.
		for _, u := range users {
			if u.Active && u.Role == "admin" {
				return u, true
			}
		}
		return WorkspaceUser{}, false
	case normalize(recipient) != "":
		return byName(normalize(recipient))
	default:
		if id := normalize(actor); id != "" {
			if u, ok := byName(id); ok {
				return u, true
			}
		}
		return WorkspaceUser{}, false
	}
}

// ChannelResolvesDM reports whether the channel type can locate the user's
// conversation from their registered sender identity alone (matrix: the
// bot's shared DM room with the user's mxid). Such a channel row is
// deliverable WITHOUT an explicit address — the address is resolved per
// delivery (resolveChannelAddress), exactly as the personal-settings dialog
// promises («optional — your bot DM is used»).
func ChannelResolvesDM(channelType string) bool {
	driver := channelDriverByType(channelType)
	if driver == nil {
		return false
	}
	_, ok := driver.(DMResolver)
	return ok
}

// pickChannel applies the recipient policy (§6): preferred channel when it is
// enabled and configured, otherwise the first enabled+configured channel,
// otherwise the web inbox. The second return value is the delivery mode.
// A channel without an explicit address still counts when its transport can
// resolve the DM from the sender identity — excluding it here sent every ask
// to the web inbox for the documented «matrix by mxid» pattern, which read
// as the bot ignoring the user's channel after another transport went away.
func pickChannel(profile recipientChannels, configured func(string) bool) (recipientChannel, string) {
	enabled := make([]recipientChannel, 0, len(profile.Channels))
	for _, channel := range profile.Channels {
		if channel.Enabled && (channel.Address != "" || ChannelResolvesDM(channel.Type)) && configured(channel.Type) {
			enabled = append(enabled, channel)
		}
	}
	if profile.Preferred != "" && profile.Preferred != "web" {
		for _, channel := range enabled {
			if channel.Type == profile.Preferred {
				return channel, channel.Type
			}
		}
	}
	if len(enabled) > 0 {
		return enabled[0], enabled[0].Type
	}
	return recipientChannel{}, "web"
}

// channelSkipDetail explains why each enabled channel row was skipped by
// pickChannel: the transport lost its config, or the row carries neither an
// address nor a DM-resolvable sender identity. Empty when nothing was
// skipped (the web pick came from an empty profile, and no explanation
// applies).
func channelSkipDetail(channels []recipientChannel, configured func(string) bool) string {
	var reasons []string
	for _, channel := range channels {
		if !channel.Enabled {
			continue
		}
		if !configured(channel.Type) {
			reasons = append(reasons, fmt.Sprintf("%s: transport not configured", channel.Type))
			continue
		}
		if channel.Address == "" && !ChannelResolvesDM(channel.Type) {
			reasons = append(reasons, fmt.Sprintf("%s: no address registered", channel.Type))
		}
	}
	return strings.Join(reasons, "; ")
}

// sendToChannel dispatches one delivery to its channel driver
// (channeldriver.go). Unknown types fall back to the web inbox via the
// caller's failed status. thread asks the driver to post into an existing
// conversation thread; the return is the posted message's channel id when the
// driver can report it (slack ts — ThreadedTextPoster), "" otherwise.

// resolveChannelAddress returns the delivery address for one user channel:
// the registered address, or — when the row leaves the address empty — the
// transport's own DM resolution from the user's sender identity (matrix:
// the bot's shared DM room with the user's mxid).
func (a *Activities) resolveChannelAddress(ctx context.Context, channelType, address, senderID string) (string, error) {
	if strings.TrimSpace(address) != "" {
		return address, nil
	}
	driver := channelDriverByType(channelType)
	if driver == nil {
		return "", fmt.Errorf("no transport for channel %q", channelType)
	}
	resolver, ok := driver.(DMResolver)
	if !ok {
		return "", fmt.Errorf("channel %q has no address and cannot resolve direct chats", channelType)
	}
	return resolver.ResolveDM(ctx, a.HTTP, a.transports(ctx).Channels[channelType], senderID)
}

func (a *Activities) sendToChannel(ctx context.Context, channelType, address string, request NotifyChannelRequest, settings ChannelSettings, thread string) (postedID string, err error) {
	driver := channelDriverByType(channelType)
	if driver == nil {
		return "", fmt.Errorf("no transport for channel %q", channelType)
	}
	msg := outboundText(request, settings.UIURL)
	// Only thread-capable transports understand the pointer; everyone else
	// would ignore it at best — drop it and post top-level.
	if driver.Spec().Capabilities.Threads {
		msg.Thread = thread
	}
	// Interactive asks (docs/interactive-HITL.md Этап D): options become
	// tappable buttons, the kernel keeps the routing tokens opaque and short.
	// The cancel button joins the row; overlong tokens degrade to the text
	// baseline (telegram callback_data carries 1-64 bytes).
	if driver.Spec().Capabilities.Interactive {
		msg.Buttons = askButtons(request.OperationID, request.Options, DetectLang(request.Question))
	}
	// Schema asks on widget-capable channels (Bot API 10.4): the form renders
	// inside the chat and the interaction routes back through the widget
	// pipeline. Best-effort with full degradation: any failure (old server,
	// group chat, oversized model) falls through to the text+hosted-form
	// delivery below — the agent never learns the difference.
	if len(msg.Schema) > 0 && driver.Spec().Capabilities.Widgets {
		if id, wErr := a.deliverSchemaWidget(ctx, driver, channelType, address, request, settings, msg); wErr == nil {
			return id, nil
		}
	}
	if poster, ok := driver.(ThreadedTextPoster); ok {
		return poster.SendTextThreaded(ctx, a.HTTP, settings.Channels[channelType], address, msg)
	}
	return "", driver.SendText(ctx, a.HTTP, settings.Channels[channelType], address, msg)
}

// askButtons builds the interactive row set for one ask: one button per
// option plus the cancel shortcut. Tokens carry the request id and the
// action (`a:<id>:<idx>` / `a:<id>:x`) — under the 64-byte callback_data cap
// or the whole surface drops (the plain body still lists the options).
func askButtons(operationID string, options []string, lang string) [][]OutboundButton {
	op := strings.TrimSpace(operationID)
	if op == "" || len(options) == 0 {
		return nil
	}
	rows := make([][]OutboundButton, 0, 2)
	row := make([]OutboundButton, 0, len(options))
	for i, option := range options {
		token := fmt.Sprintf("a:%s:%d", op, i)
		if len(token) > WidgetOpLimit {
			return nil // this ask answers by text; buttons would lie silently
		}
		label := strings.TrimSpace(option)
		if label == "" {
			label = option
		}
		row = append(row, OutboundButton{Text: truncate(label, 64), Token: token})
	}
	rows = append(rows, row)
	cancelToken := "a:" + op + ":x"
	if len(cancelToken) <= WidgetOpLimit {
		rows = append(rows, []OutboundButton{{Text: ChannelText(lang, "ask_cancel"), Token: cancelToken}})
	}
	return rows
}

// deliverSchemaWidget posts one schema ask as an interactive HTML widget and
// pins the (channel, chat, message) → request mapping in the workspace store
// so the widget's queries resolve back to the ask. Returns the posted message
// id; an error degrades the caller to the text path.
func (a *Activities) deliverSchemaWidget(ctx context.Context, driver ChannelDriver, channelType, address string, request NotifyChannelRequest, settings ChannelSettings, msg OutboundText) (string, error) {
	poster, ok := driver.(WidgetPoster)
	if !ok {
		return "", fmt.Errorf("channel %q has no widget poster", channelType)
	}
	lang := DetectLang(request.Question)
	model, err := BuildWidgetModel(request.Question, msg.Schema, WidgetState{Values: map[string]any{}})
	if err != nil {
		return "", err // unsupported schema subset: text + hosted form is the answer
	}
	encoded, err := model.Encode()
	if err != nil {
		return "", err // over the data cap: the widget cannot carry this form
	}
	messageID, err := poster.SendWidget(ctx, a.HTTP, settings.Channels[channelType], address, OutboundWidget{
		Model:   json.RawMessage(encoded),
		FormURL: msg.FormURL,
		Lang:    lang,
	})
	if err != nil {
		return "", err
	}
	// Pin the widget session: the inbound loop resolves widget queries
	// through this row. A failed pin makes the widget dead glass — degrade
	// honestly by returning the error so the ask still lands as text.
	pin := map[string]any{
		"channel":    channelType,
		"chat_id":    address,
		"message_id": messageID,
		"request_id": request.OperationID,
		"state":      encoded,
	}
	_, status, err := a.workspaceDo(ctx, http.MethodPost,
		strings.TrimRight(a.WorkspaceURL, "/")+"/v1/workspace/channel-widgets", pin)
	if err != nil {
		return "", err
	}
	if status < 200 || status > 299 {
		return "", fmt.Errorf("widget pin returned %d", status)
	}
	return messageID, nil
}

// conversationThreadRef picks the conversation anchor for thread_ref: a
// follow-up that joined an existing thread keeps it (the posted message's ts
// is only a leaf inside it); a top-level post becomes the thread root itself,
// so its ts is the ref the user's threaded replies will carry as thread_ts.
func conversationThreadRef(channel, thread, postedID string) string {
	if channel == "telegram" {
		return strings.TrimSpace(postedID)
	}
	if strings.TrimSpace(thread) != "" {
		return strings.TrimSpace(thread)
	}
	return strings.TrimSpace(postedID)
}

// channelThread finds the conversation thread of this run's previous ask to
// the user on the same channel (human_request.thread_ref, docs/channels.md
// §9): a follow-up question joins that thread instead of scattering across
// the channel. Best-effort — lookup problems degrade to a fresh top-level
// question, never to a failed delivery.
func (a *Activities) channelThread(ctx context.Context, channelType string, request NotifyChannelRequest, userID string) string {
	driver := channelDriverByType(channelType)
	if driver == nil || !driver.Spec().Capabilities.Threads {
		return ""
	}
	endpoint := fmt.Sprintf("%s/v1/workspace/human-requests?project=%s&user=%s",
		a.WorkspaceURL, url.QueryEscape(request.Project), url.QueryEscape(userID))
	body, status, err := a.workspaceDo(ctx, http.MethodGet, endpoint, nil)
	if err != nil || status != http.StatusOK {
		return ""
	}
	var list struct {
		Requests []struct {
			RunID     string `json:"run_id"`
			Channel   string `json:"channel"`
			ThreadRef string `json:"thread_ref"`
		} `json:"requests"`
	}
	if json.Unmarshal([]byte(body), &list) != nil {
		return ""
	}
	// Newest first: the latest ask of this run carries the live conversation.
	for _, row := range list.Requests {
		if row.RunID == request.RunID && row.Channel == channelType && row.ThreadRef != "" {
			return row.ThreadRef
		}
	}
	return ""
}

// outboundText renders the channel-neutral payload: Body is what text
// transports deliver, the envelope fields feed structured ones (webhook).
func outboundText(request NotifyChannelRequest, uiURL string) OutboundText {
	body := notificationText(request, uiURL)
	if request.OneWay {
		body = notificationNoticeText(request, uiURL)
	}
	msg := OutboundText{
		Body:           body,
		Question:       request.Question,
		Context:        request.Context,
		Options:        request.Options,
		Project:        request.Project,
		RunID:          request.RunID,
		OperationID:    request.OperationID,
		AgentID:        request.AgentID,
		TimeoutSeconds: request.TimeoutSeconds,
		TimeoutPolicy:  request.TimeoutPolicy,
		Schema:         request.Schema,
		FormURL:        request.FormURL,
	}
	// The answer link points at the run's trace — the ask, its form and the
	// context live there — never at a bare project listing.
	if trimmed := strings.TrimSpace(uiURL); trimmed != "" && request.RunID != "" {
		msg.AnswerURL = strings.TrimRight(trimmed, "/") + "/agents?project=" + url.QueryEscape(request.Project) +
			"&run=" + url.QueryEscape(request.RunID) + "&view=trace"
	}
	return msg
}

// formFieldNames lists a form schema's property names for the text-channel
// hint — best-effort: a malformed schema degrades to no hint, never to a
// failed delivery.
func formFieldNames(schema json.RawMessage) []string {
	var parsed struct {
		Properties map[string]any `json:"properties"`
	}
	if json.Unmarshal(schema, &parsed) != nil {
		return nil
	}
	names := make([]string, 0, len(parsed.Properties))
	for name := range parsed.Properties {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// notificationText renders the human-facing message for external transports.
// The answer happens right in the chat (reply, buttons, in-chat widget) or on
// the hosted form; external channels carry the question, the targeted form
// link and the targeted run link. The envelope follows the question's
// language — the model writes it in the conversation's language.
func notificationText(request NotifyChannelRequest, uiURL string) string {
	lang := DetectLang(request.Question)
	var builder strings.Builder
	builder.WriteString(ChannelText(lang, "ask_header"))
	builder.WriteString("\n\n")
	builder.WriteString(request.Question)
	if request.Context != "" {
		builder.WriteString("\n\n")
		builder.WriteString(ChannelText(lang, "ask_context"))
		builder.WriteString(" ")
		builder.WriteString(request.Context)
	}
	if len(request.Options) > 0 {
		builder.WriteString("\n")
		builder.WriteString(ChannelText(lang, "ask_options"))
		builder.WriteString(" ")
		builder.WriteString(strings.Join(request.Options, " / "))
	}
	if fields := formFieldNames(request.Schema); len(fields) > 0 {
		builder.WriteString("\n")
		builder.WriteString(ChannelText(lang, "ask_form", strings.Join(fields, ", ")))
	}
	// The hosted one-click form leads when present (docs/interactive-HITL.md
	// §6.2): answerable from any browser without a harness account. Rendered
	// as a markdown link — the raw address stays out of the chat, and every
	// transport (matrix formatted_body, telegram HTML, rich markdown) turns
	// it into a proper anchor.
	if request.FormURL != "" {
		builder.WriteString("\n")
		builder.WriteString("[" + ChannelText(lang, "ask_form_button") + "](" + request.FormURL + ")")
	}
	builder.WriteString("\n")
	builder.WriteString(askProjectRunLine(request, uiURL, lang))
	if request.TimeoutSeconds > 0 {
		builder.WriteString(" · ")
		builder.WriteString(ChannelText(lang, "ask_waiting", request.TimeoutSeconds))
	}
	return builder.String()
}

// askProjectRunLine renders the context footer. When the public UI URL is
// known, the run id becomes a markdown deep link to that run's trace — the
// question, its form and the surrounding context all live there. Without the
// URL the footer stays plain text (every transport already knows the chat
// where the answer goes; no page link is invented).
func askProjectRunLine(request NotifyChannelRequest, uiURL, lang string) string {
	run := request.RunID
	if trimmed := strings.TrimSpace(uiURL); trimmed != "" && request.RunID != "" {
		link := strings.TrimRight(trimmed, "/") + "/agents?project=" + url.QueryEscape(request.Project) +
			"&run=" + url.QueryEscape(request.RunID) + "&view=trace"
		run = "[" + request.RunID + "](" + link + ")"
	}
	return ChannelText(lang, "ask_project_run", request.Project, run)
}

// notificationNoticeText renders a one-way notice (notify_human): the agent's
// message plus the project · run footer for context, the run id linked to its
// trace when the public UI URL is known. No answer hints, no waiting hint —
// nothing is expected back; ask_human owns the conversational contract.
func notificationNoticeText(request NotifyChannelRequest, uiURL string) string {
	lang := DetectLang(request.Question)
	var builder strings.Builder
	builder.WriteString(strings.TrimSpace(request.Question))
	builder.WriteString("\n\n")
	builder.WriteString(askProjectRunLine(request, uiURL, lang))
	return builder.String()
}
