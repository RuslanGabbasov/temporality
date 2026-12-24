package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

type conversationIngressStore interface {
	CreateConversation(context.Context, *workspace.Conversation) error
	GetConversation(context.Context, string) (workspace.Conversation, error)
	BindConversationSource(context.Context, string, string, string, string) error
	ResolveConversationSource(context.Context, string, string, string) (workspace.Conversation, error)
	AddConversationParticipant(context.Context, string, string, string) error
	AppendConversationMessage(context.Context, *workspace.ConversationMessage) (workspace.ConversationMessage, bool, error)
}

const matrixModelUnavailable = "Для ответа в этом треде нужна настроенная модель. Попросите администратора настроить модель и отправьте сообщение ещё раз."
const matrixDemoConfirmation = matrixModelUnavailable
const matrixDemoThreadReply = matrixModelUnavailable
const matrixUnknownReply = "Не удалось определить, к какому разговору относится ответ. Продолжите в нужном треде."
const matrixUnknownThread = "Этот тред не зарегистрирован в Temporality. Чтобы начать разговор, отправьте новое сообщение в основном чате."

type matrixConversationOrigin struct {
	RoomID      string `json:"matrix_room_id"`
	BotID       string `json:"matrix_bot_id"`
	RootEventID string `json:"root_event_id"`
}

const matrixPendingReplyEvent = "matrix_pending_reply"

type matrixPendingReply struct {
	BotID   string               `json:"bot_id"`
	OwnerID string               `json:"owner_id"`
	Message agent.InboundMessage `json:"message"`
}

func (o matrixConversationOrigin) conversationID() string {
	return stableConversationID("matrix", stableConversationKey(o.BotID, o.RoomID, o.RootEventID))
}

func (l *channelInboundLoop) routeMatrixMessages(ctx context.Context, messages []agent.InboundMessage, settings map[string]string, asks []agent.PendingAsk, users []agent.UserChats, senders []agent.UserSenderChannels) bool {
	answered := make(map[string]bool)
	for _, message := range messages {
		if message.Sender == "" || message.Sender == l.selfID {
			continue
		}
		owner, _, disabled := agent.IdentifyInboundSender(message, senders)
		if message.Encrypted || owner == "" || disabled {
			l.handleIntake(ctx, message, settings, senders)
			continue
		}
		if message.SourceThreadID != "" {
			// Тредовый ответ на вопрос фонового рана: ask доставлен в комнату
			// напрямую (вне conversations), его тред нигде не зарегистрирован, и
			// без этого шага реплика получала отказ «тред не зарегистрирован».
			handled, err := l.routeChannelDirectMatrixThreadReply(ctx, settings, message, owner, asks, users, answered)
			if err != nil {
				l.log.Warn("route channel-direct matrix thread reply", "message", message.ID, "error", err)
				return false
			}
			if handled {
				continue
			}
		}
		if message.ReplyTo != "" && message.ReplyTo != message.SourceThreadID {
			if message.SourceThreadID == "" && l.routeLegacyMatrixReply(ctx, settings, message, owner, asks, users, answered) {
				continue
			}
			root, err := l.resolveMatrixReplyRoot(ctx, message, owner)
			if errors.Is(err, errMatrixQuestionReceiptPending) {
				// Продвигаем курсор только после сохранения Reply в базе.
				if err := l.queueMatrixPendingReply(ctx, message, owner); err != nil {
					l.log.Warn("queue early matrix reply", "message", message.ID, "error", err)
					return false
				}
				continue
			}
			if err != nil {
				l.log.Warn("resolve matrix reply", "message", message.ID, "error", err)
				return false
			}
			if message.SourceThreadID == "" && root != "" {
				message.SourceThreadID = root
			} else if message.SourceThreadID == "" {
				txnID := stableConversationMessageID("matrix-unknown-reply", matrixThreadSource(l.selfID, message.ChatID), message.ID)
				if _, err := l.sendMatrixTextWithTransaction(ctx, settings, message.ChatID, matrixUnknownReply, "", txnID); err != nil {
					l.log.Warn("send matrix reply notice", "message", message.ID, "error", err)
					return false
				}
				continue
			}
		}
		if err := l.acceptMatrixMessage(ctx, settings, message, owner); err != nil {
			if errors.Is(err, errMatrixQuestionReceiptPending) {
				// Комната ждёт подтверждение доставки вопроса или уведомления:
				// реплика остаётся в Matrix до следующего опроса.
				return false
			}
			l.log.Warn("matrix conversation persistence", "message", message.ID, "error", err)
			return false
		}
	}
	return true
}

func (l *channelInboundLoop) queueMatrixPendingReply(ctx context.Context, message agent.InboundMessage, owner string) error {
	store, ok := l.store.(interface {
		EnqueueConversationOutboxEvent(context.Context, *workspace.ConversationOutboxEvent) error
	})
	if !ok || message.ID == "" || l.selfID == "" {
		return errors.New("early Matrix reply requires durable storage and transport identity")
	}
	payload, err := json.Marshal(matrixPendingReply{BotID: l.selfID, OwnerID: owner, Message: message})
	if err != nil {
		return err
	}
	return store.EnqueueConversationOutboxEvent(ctx, &workspace.ConversationOutboxEvent{
		ID:        stableConversationMessageID("matrix-pending-reply", l.selfID, message.ID),
		EventType: matrixPendingReplyEvent, Payload: payload,
	})
}

func (l *channelInboundLoop) routeLegacyMatrixReply(ctx context.Context, settings map[string]string, message agent.InboundMessage, owner string, asks []agent.PendingAsk, users []agent.UserChats, answered map[string]bool) bool {
	// Старый вопрос принимает только обычный Reply на сохранённое событие вопроса.
	var exact []agent.PendingAsk
	for _, ask := range asks {
		if !answered[ask.RequestID] && ask.UserID == owner && ask.SourceMessageRef == message.ReplyTo {
			exact = append(exact, ask)
		}
	}
	matched := false
	for _, reply := range agent.MatchChannelReplies([]agent.InboundMessage{message}, exact, users, l.selfID) {
		matched = true
		if ws, ok := l.store.(*workspace.Store); ok && reply.Ask.ProjectID != IntakeProjectID {
			// Точный Reply подтверждает адрес вопроса, а право на проект проверяем заново.
			allowed, err := matrixProjectAuthorized(ctx, ws, owner, reply.Ask.ProjectID)
			if err != nil {
				l.log.Warn("authorize legacy Matrix reply", "error", err)
				continue
			}
			if !allowed {
				l.sendRoomNotice(ctx, settings, message.ChatID, matrixProjectAccessDenied)
				continue
			}
		}
		if l.routeReply(ctx, settings, reply) {
			answered[reply.Ask.RequestID] = true
		}
	}
	return matched
}

// routeChannelDirectMatrixThreadReply доставляет тредовый ответ на ask,
// отправленный в комнату напрямую через драйвер (вопросы фоновых ранов,
// NotifyChannel без Matrix-разговора). Такой ask живёт без строки разговора:
// его тред нигде не зарегистрирован, поэтому разговорный приём отвечал
// отказом «тред не зарегистрирован», а ask повисал. Точное попадание реплики
// в вопрос или корень его треда резолвит ask тем же конвейером, что обычный
// Reply; зарегистрированные разговоры не трогаем.
func (l *channelInboundLoop) routeChannelDirectMatrixThreadReply(ctx context.Context, settings map[string]string, message agent.InboundMessage, owner string, asks []agent.PendingAsk, users []agent.UserChats, answered map[string]bool) (bool, error) {
	if message.SourceThreadID == "" {
		return false, nil
	}
	store, ok := l.store.(interface {
		GetConversation(context.Context, string) (workspace.Conversation, error)
	})
	if !ok {
		return false, nil
	}
	origin := matrixConversationOrigin{RoomID: message.ChatID, BotID: l.selfID, RootEventID: message.SourceThreadID}
	if _, err := store.GetConversation(ctx, origin.conversationID()); err == nil {
		// Тред зарегистрированного разговора обслуживается разговорным приёмом.
		return false, nil
	} else if !errors.Is(err, workspace.ErrNotFound) {
		return false, err
	}
	// Аски Matrix-разговоров отфильтрованы в openAsks, здесь остаются только
	// channel-direct вопросы; совпадать должна точная ссылка на вопрос или его
	// тред — произвольный тред комнаты перехватывать нельзя.
	var candidates []agent.PendingAsk
	for _, ask := range asks {
		if answered[ask.RequestID] || ask.UserID != owner {
			continue
		}
		if ask.SourceMessageRef == message.ReplyTo || ask.ThreadRef == message.ReplyTo ||
			ask.SourceMessageRef == message.SourceThreadID || ask.ThreadRef == message.SourceThreadID {
			candidates = append(candidates, ask)
		}
	}
	if len(candidates) == 0 {
		return false, nil
	}
	// Несколько вопросов одного рана живут в одном треде: реплика без точного
	// адреса вопроса продолжает последний открытый обмен.
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].CreatedAt.After(candidates[j].CreatedAt) })
	// Предфильтрованные аски совпадают по ссылкам точно, поэтому
	// MatchChannelReplies отвечает на точном совпадении до правила
	// «chat+latest» и переиспользует правила давности, cancel и пина thread_ref.
	handled := false
	for _, reply := range agent.MatchChannelReplies([]agent.InboundMessage{message}, candidates, users, l.selfID) {
		handled = true
		if ws, ok := l.store.(*workspace.Store); ok && reply.Ask.ProjectID != IntakeProjectID {
			// Точная ссылка подтверждает адрес вопроса, право на проект проверяем заново.
			allowed, err := matrixProjectAuthorized(ctx, ws, owner, reply.Ask.ProjectID)
			if err != nil {
				l.log.Warn("authorize channel-direct Matrix thread reply", "error", err)
				continue
			}
			if !allowed {
				l.sendRoomNotice(ctx, settings, message.ChatID, matrixProjectAccessDenied)
				continue
			}
		}
		if l.routeReply(ctx, settings, reply) {
			answered[reply.Ask.RequestID] = true
		}
	}
	return handled, nil
}

func matrixThreadSource(botID, roomID string) string {
	return "matrix_thread:" + stableConversationKey(botID, roomID)
}

// matrixDeliveryPending сообщает, что в комнату ещё не доставлен вопрос или
// однократное уведомление: реплика, адресованная в тред такого сообщения,
// должна подождать подтверждения вместо мгновенного отказа «тред не
// зарегистрирован».
func (l *channelInboundLoop) matrixDeliveryPending(ctx context.Context, owner, room, bot string) (bool, error) {
	if asks, ok := l.store.(interface {
		HasQueuedMatrixQuestion(context.Context, string, string, string) (bool, error)
	}); ok {
		queued, err := asks.HasQueuedMatrixQuestion(ctx, owner, room, bot)
		if err != nil || queued {
			return queued, err
		}
	}
	if notices, ok := l.store.(interface {
		HasQueuedMatrixNotice(context.Context, string, string, string) (bool, error)
	}); ok {
		return notices.HasQueuedMatrixNotice(ctx, owner, room, bot)
	}
	return false, nil
}

type matrixHumanRequestStore interface {
	FindMatrixHumanRequestByEvent(context.Context, string, string) (workspace.HumanRequest, error)
	ListOpenMatrixHumanRequests(context.Context, string, string, string) ([]workspace.HumanRequest, error)
}

func (l *channelInboundLoop) resolveMatrixReplyRoot(ctx context.Context, message agent.InboundMessage, owner string) (string, error) {
	store, ok := l.store.(interface {
		FindConversationMessageBySource(context.Context, string, string, string) (workspace.ConversationMessage, error)
		GetConversation(context.Context, string) (workspace.Conversation, error)
	})
	if !ok {
		return "", nil
	}
	findQuestionRoot := func() (string, bool, error) {
		asks, ok := l.store.(matrixHumanRequestStore)
		if !ok {
			return "", false, nil
		}
		ask, err := asks.FindMatrixHumanRequestByEvent(ctx, owner, message.ReplyTo)
		if err == nil {
			origin := matrixConversationOrigin{RoomID: message.ChatID, BotID: l.selfID, RootEventID: ask.ThreadRef}
			if origin.conversationID() == ask.MatrixConversationID {
				return origin.RootEventID, true, nil
			}
			return "", true, nil
		}
		if errors.Is(err, workspace.ErrNotFound) {
			return "", false, nil
		}
		return "", false, err
	}
	// Подтверждение исходящего сообщения живёт в conversation_message: ищем
	// точное событие в пределах комнаты и бота, затем проверяем владельца разговора.
	receiptRoot := func() (string, bool, error) {
		source, err := store.FindConversationMessageBySource(ctx, "", matrixThreadSource(l.selfID, message.ChatID), message.ReplyTo)
		if errors.Is(err, workspace.ErrNotFound) {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		conversation, err := store.GetConversation(ctx, source.ConversationID)
		if err != nil {
			return "", false, err
		}
		origin := matrixConversationOrigin{RoomID: message.ChatID, BotID: l.selfID, RootEventID: source.SourceThreadID}
		var saved matrixConversationOrigin
		if origin.RootEventID == "" || conversation.ID != origin.conversationID() || conversation.OwnerID != owner ||
			json.Unmarshal(conversation.Metadata, &saved) != nil || saved != origin {
			return "", true, nil
		}
		return origin.RootEventID, true, nil
	}
	if root, found, err := findQuestionRoot(); found || err != nil {
		return root, err
	}
	root, found, err := receiptRoot()
	if found || err != nil {
		return root, err
	}
	// Точный адрес ещё может появиться после подтверждения исходящей доставки:
	// ждём вопрос или уведомление из очереди вместо мгновенного отказа.
	waiting, err := l.matrixDeliveryPending(ctx, owner, message.ChatID, l.selfID)
	if err != nil {
		return "", err
	}
	if waiting {
		return "", errMatrixQuestionReceiptPending
	}
	// Доставка могла завершиться между двумя чтениями.
	if root, found, err := findQuestionRoot(); found || err != nil {
		return root, err
	}
	root, _, err = receiptRoot()
	return root, err
}

// matrixAskThreadStore — поверхность восстановления треда закрытого
// channel-direct вопроса как разговора: лукап по треду плюс та же
// регистрирующая поверхность, что у треда уведомления (noticeConversationStore).
type matrixAskThreadStore interface {
	FindMatrixHumanRequestByThread(context.Context, string, string) (workspace.HumanRequest, error)
	CreateConversation(context.Context, *workspace.Conversation) error
	AppendConversationMessage(context.Context, *workspace.ConversationMessage) (workspace.ConversationMessage, bool, error)
	AttachConversationLead(context.Context, string, string, string) error
	FindConversationTaskByRunID(context.Context, string) (workspace.ConversationTask, error)
	LinkConversationTask(context.Context, string, string, string, string, string, string) error
}

// recoverMatrixAskThread регистрирует тред закрытого channel-direct вопроса
// как разговор по образцу deliverMatrixNotice: строка conversation с origin,
// лид и задача рана, посев вопроса как сообщения агента — иначе лид не знает,
// на что отвечает пользователь. Вопрос, закрытый без ответа (истёк, отменён,
// отклонён, упал), засеивается с честным маркером. Возвращает false, если
// корень треда не указывает на вопрос этого владельца — дальше обычный отказ.
func (l *channelInboundLoop) recoverMatrixAskThread(ctx context.Context, owner string, origin matrixConversationOrigin) (bool, error) {
	store, ok := l.store.(matrixAskThreadStore)
	if !ok {
		return false, nil
	}
	ask, err := store.FindMatrixHumanRequestByThread(ctx, owner, origin.RootEventID)
	if errors.Is(err, workspace.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	metadata, err := json.Marshal(origin)
	if err != nil {
		return false, err
	}
	conversationID := origin.conversationID()
	// Тот же корень параллельно зарегистрировал повтор или ответ пользователя.
	if err := store.CreateConversation(ctx, &workspace.Conversation{ID: conversationID, OwnerID: owner, Metadata: metadata}); err != nil && !errors.Is(err, workspace.ErrConflict) {
		return false, err
	}
	// Lead и проект заполняются безусловно: у восстановленного треда ещё нет
	// исполнителя. Задача другого разговора продолжается и в треде вопроса.
	if ask.AgentID != "" {
		if err := store.AttachConversationLead(ctx, conversationID, ask.AgentID, ask.ProjectID); err != nil && !errors.Is(err, workspace.ErrNotFound) {
			return false, err
		}
	}
	if task, err := store.FindConversationTaskByRunID(ctx, ask.RunID); err == nil {
		if task.ConversationID != conversationID {
			if err := store.LinkConversationTask(ctx, conversationID, "", task.TaskID, task.RunID, task.ProjectID, task.Status); err != nil {
				l.log.Warn("ask conversation task link", "conversation", conversationID, "run", ask.RunID, "error", err)
			}
		}
	} else if !errors.Is(err, workspace.ErrNotFound) {
		return false, err
	}
	question := ask.Question
	if len(ask.Options) > 0 {
		question += "\n\nВарианты: " + strings.Join(ask.Options, " / ")
	}
	switch ask.Status {
	case workspace.HumanStatusPending, workspace.HumanStatusDelivered, workspace.HumanStatusAnswered:
	default:
		question += "\n\n(Вопрос уже закрылся без ответа — до запуска он не дошёл. Ответь пользователю с этим учётом.)"
	}
	content, err := json.Marshal(map[string]string{"text": question})
	if err != nil {
		return false, err
	}
	// Маркер отличает сид в истории turn'а (matrixTurnHistory) от записей
	// доставки, которые там фильтруются как дубликаты ответов рантайма.
	seedMetadata, err := json.Marshal(map[string]string{"matrix_ask_seed": ask.ID})
	if err != nil {
		return false, err
	}
	sender := ask.AgentID
	if sender == "" {
		sender = origin.BotID
	}
	seed := &workspace.ConversationMessage{
		ID: stableConversationMessageID("matrix-ask", conversationID, ask.ID), ConversationID: conversationID,
		Metadata:   seedMetadata,
		SenderType: "agent", SenderID: sender, MessageType: "text", Content: content,
		Status: "completed", Source: matrixThreadSource(origin.BotID, origin.RoomID),
		SourceMessageID: ask.SourceMessageRef, SourceThreadID: origin.RootEventID, CreatedAt: ask.CreatedAt,
	}
	// Повтор события Matrix не дублирует посев: ID и source-ключ идемпотентны.
	if _, _, err := store.AppendConversationMessage(ctx, seed); err != nil && !errors.Is(err, workspace.ErrConflict) {
		return false, err
	}
	l.log.Info("matrix ask thread recovered", "conversation", conversationID, "ask", ask.ID, "status", ask.Status)
	return true, nil
}

func (l *channelInboundLoop) acceptMatrixMessage(ctx context.Context, settings map[string]string, message agent.InboundMessage, owner string) error {
	return l.acceptMatrixMessageForBot(ctx, settings, message, owner, l.selfID, "")
}

func (l *channelInboundLoop) acceptMatrixMessageForBot(ctx context.Context, settings map[string]string, message agent.InboundMessage, owner, botID, questionID string) error {
	store, ok := l.store.(interface {
		CreateConversation(context.Context, *workspace.Conversation) error
		GetConversation(context.Context, string) (workspace.Conversation, error)
		AppendConversationMessageWithOutbox(context.Context, *workspace.ConversationMessage, *workspace.ConversationOutboxEvent) (workspace.ConversationMessage, bool, error)
	})
	if !ok || message.ID == "" || message.ChatID == "" || botID == "" {
		return errors.New("matrix conversation requires durable storage and stable transport identity")
	}
	origin := matrixConversationOrigin{RoomID: message.ChatID, BotID: botID, RootEventID: message.SourceThreadID}
	isRoot := origin.RootEventID == ""
	if isRoot {
		origin.RootEventID = message.ID
	}
	conversationID := origin.conversationID()
	replyText := matrixDemoThreadReply
	eventID := stableConversationMessageID("matrix-reply", conversationID, message.ID)
	if isRoot {
		replyText = matrixDemoConfirmation
		eventID = matrixConfirmationOutboxID(conversationID)
		metadata, err := json.Marshal(origin)
		if err != nil {
			return err
		}
		if err := store.CreateConversation(ctx, &workspace.Conversation{
			ID: conversationID, OwnerID: owner, Metadata: metadata,
		}); err != nil && !errors.Is(err, workspace.ErrConflict) {
			return err
		}
	}
	conversation, err := store.GetConversation(ctx, conversationID)
	if !isRoot && errors.Is(err, workspace.ErrNotFound) {
		// Тред может регистрироваться прямо сейчас: в комнату ещё летит вопрос
		// или однократное уведомление. Ждём вместо мгновенного отказа.
		if pending, pendingErr := l.matrixDeliveryPending(ctx, owner, message.ChatID, botID); pendingErr == nil && pending {
			return errMatrixQuestionReceiptPending
		}
		// Тред закрытого channel-direct вопроса восстанавливается как разговор:
		// ask живёт только строкой human_request, и после его закрытия каждая
		// поздняя реплика отскакивала «тред не зарегистрирован» навсегда.
		recovered, recErr := l.recoverMatrixAskThread(ctx, owner, origin)
		if recErr != nil {
			return recErr
		}
		if !recovered {
			// Один и тот же ID транзакции предотвращает повторный отказ при повторе события Matrix.
			txnID := stableConversationMessageID("matrix-unknown-thread", conversationID, message.ID)
			_, err := l.sendMatrixTextWithTransaction(ctx, settings, message.ChatID, matrixUnknownThread, origin.RootEventID, txnID)
			return err
		}
		conversation, err = store.GetConversation(ctx, conversationID)
	}
	if err != nil {
		return err
	}
	var saved matrixConversationOrigin
	if conversation.OwnerID != owner || json.Unmarshal(conversation.Metadata, &saved) != nil || saved != origin {
		return nil
	}
	content, err := json.Marshal(map[string]string{"text": message.Text})
	if err != nil {
		return err
	}
	files, err := json.Marshal(message.Files)
	if err != nil {
		return err
	}
	// Корень определяет разговор, а цель Reply хранится отдельно в реплике.
	links := map[string]string{"reply_to": message.ReplyTo, "matrix_sender": message.Sender}
	if questionID != "" {
		links["matrix_question_id"] = questionID
	}
	metadata, err := json.Marshal(links)
	if err != nil {
		return err
	}
	incoming := &workspace.ConversationMessage{
		ID: stableConversationMessageID("matrix", conversation.ID, message.ID), ConversationID: conversation.ID,
		OrganizationID: conversation.OrganizationID, Metadata: metadata,
		SenderType: "human", SenderID: owner, Content: content, Attachments: files,
		Source:          matrixThreadSource(origin.BotID, origin.RoomID),
		SourceMessageID: message.ID, SourceThreadID: origin.RootEventID, Status: "completed", CreatedAt: message.Timestamp,
	}
	if turnStore, ok := l.store.(conversationTurnStore); ok && l.turn != nil {
		// Сохраняем очередь до запуска, чтобы пережить перезапуск Kernel.
		incoming.Status = "queued"
		savedMessage, duplicate, err := turnStore.AppendConversationMessage(ctx, incoming)
		if err == nil && !duplicate {
			row := workspace.InboundMessage{Channel: "matrix", Room: origin.RoomID, SenderRaw: message.Sender}
			go l.runChannelTurnByID(ctx, conversation, row, "matrix", savedMessage.ID, savedMessage.Sequence, false)
		}
		return err
	}

	payload, err := json.Marshal(conversationMessagePayload{
		Text: replyText, Channel: "matrix", Address: message.ChatID, Thread: origin.RootEventID,
		MatrixBotID: origin.BotID, MatrixOwnerID: owner, MatrixSender: message.Sender,
		MatrixTransactionID: eventID,
	})
	if err != nil {
		return err
	}
	// Сообщение и обещание доставки сохраняются одной транзакцией.
	_, _, err = store.AppendConversationMessageWithOutbox(ctx, incoming, &workspace.ConversationOutboxEvent{
		ID: eventID, EventType: workspace.OutboxConversationMessage, Payload: payload,
	})
	return err
}

func matrixOriginForTurn(conversation workspace.Conversation, channel string) (matrixConversationOrigin, bool) {
	var origin matrixConversationOrigin
	ok := channel == "matrix" && json.Unmarshal(conversation.Metadata, &origin) == nil &&
		origin.RoomID != "" && origin.BotID != "" && origin.RootEventID != "" && origin.conversationID() == conversation.ID
	return origin, ok
}

func matrixTurnHistory(ctx context.Context, store conversationTurnStore, conversation workspace.Conversation, messageID string) ([]workspace.ConversationMessage, string, error) {
	const pageSize = 500
	origin, _ := matrixOriginForTurn(conversation, "matrix")
	var history []workspace.ConversationMessage
	var after int64
	for {
		page, err := store.ListConversationMessages(ctx, conversation.ID, after, pageSize)
		if err != nil {
			return nil, "", err
		}
		for _, message := range page {
			// Засеянный вопрос восстановленного треда (recoverMatrixAskThread) —
			// исходящий контекст без дубликата conversation_turn: без него лид
			// видит только реплику пользователя («2») без самого вопроса.
			// Правило «вопрос = корень треда» бэкфиллит сиды, сохранённые до
			// появления маркера, и попутно показывает лиду текст сообщения,
			// открывшего тред (вопрос channel-direct или уведомление).
			seeded := matrixAskSeedID(message) != "" || (origin.RootEventID != "" &&
				message.SourceMessageID == origin.RootEventID &&
				message.Source == matrixThreadSource(origin.BotID, origin.RoomID))
			// Запись о доставке повторяет уже сохранённый ответ рантайма.
			if seeded || message.SenderType == "human" || message.Source == "conversation_turn" || message.Source == "task_result" {
				// Между фоновыми проходами просроченный текст уже исключён из контекста.
				if matrixBodyExpired(message.CreatedAt) {
					message.Content, message.Attachments = nil, nil
				}
				history = append(history, message)
			}
			if message.ID == messageID {
				return history, message.SourceMessageID, nil
			}
			after = message.Sequence
		}
		if len(page) < pageSize {
			return nil, "", workspace.ErrNotFound
		}
	}
}

// matrixAskSeedID выделяет маркер засеянного вопроса восстановленного треда;
// пустая строка — обычное сообщение.
func matrixAskSeedID(message workspace.ConversationMessage) string {
	var links map[string]any
	if json.Unmarshal(message.Metadata, &links) != nil {
		return ""
	}
	id, _ := links["matrix_ask_seed"].(string)
	return id
}

func matrixBodyExpired(createdAt time.Time) bool {
	return !createdAt.IsZero() && time.Since(createdAt) >= workspace.MatrixBodyRetention
}

func matrixConfirmationOutboxID(conversationID string) string {
	return "matrix-confirmation-" + conversationID
}

// persistChannelMessage puts a normalized channel event in the durable
// conversation log before routing or side effects. The source room mapping
// keeps one conversation per registered transport chat; message event IDs
// provide cross-restart idempotency.
func (l *channelInboundLoop) persistChannelMessage(ctx context.Context, message agent.InboundMessage, actorID string) error {
	store, ok := l.store.(conversationIngressStore)
	if !ok {
		if wrapper, wrapped := l.store.(interface {
			conversationStore() (conversationIngressStore, bool)
		}); wrapped {
			store, ok = wrapper.conversationStore()
		}
	}
	if !ok {
		return nil // compatibility for older test stores
	}
	if message.ID == "" || message.Channel == "" || message.ChatID == "" || actorID == "" {
		return errors.New("channel message is missing stable source, chat, event or actor identity")
	}
	conversation, err := store.ResolveConversationSource(ctx, "", message.Channel, message.ChatID)
	if errors.Is(err, workspace.ErrNotFound) {
		conversationID := stableConversationID(message.Channel, message.ChatID)
		candidate := &workspace.Conversation{ID: conversationID, OwnerID: actorID}
		if createErr := store.CreateConversation(ctx, candidate); createErr != nil && !errors.Is(createErr, workspace.ErrConflict) {
			return createErr
		}
		if bindErr := store.BindConversationSource(ctx, "", message.Channel, message.ChatID, conversationID); bindErr != nil {
			if !errors.Is(bindErr, workspace.ErrConflict) {
				return bindErr
			}
		}
		conversation, err = store.ResolveConversationSource(ctx, "", message.Channel, message.ChatID)
	}
	if err != nil {
		return err
	}
	if err := store.AddConversationParticipant(ctx, conversation.ID, "human", actorID); err != nil {
		return err
	}
	content, err := json.Marshal(map[string]any{
		"text":      message.Text,
		"encrypted": message.Encrypted,
	})
	if err != nil {
		return err
	}
	attachments, err := json.Marshal(message.Files)
	if err != nil {
		return err
	}
	metadata, err := json.Marshal(map[string]any{
		"transport_timestamp": message.Timestamp,
		"reply_to":            message.ReplyTo,
	})
	if err != nil {
		return err
	}
	_, _, err = store.AppendConversationMessage(ctx, &workspace.ConversationMessage{
		ID:              stableConversationMessageID(message.Channel, message.ChatID, message.ID),
		OrganizationID:  conversation.OrganizationID,
		ConversationID:  conversation.ID,
		SenderType:      "human",
		SenderID:        actorID,
		MessageType:     "text",
		Content:         content,
		Attachments:     attachments,
		Source:          message.Channel,
		SourceMessageID: message.ID,
		SourceThreadID:  message.SourceThreadID,
		Metadata:        metadata,
	})
	return err
}

func stableConversationID(source, sourceChatID string) string {
	return "conv-" + stableConversationKey(source, sourceChatID)
}

func stableConversationMessageID(source, sourceChatID, sourceMessageID string) string {
	return "msg-" + stableConversationKey(source, sourceChatID, sourceMessageID)
}

func stableConversationKey(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}
