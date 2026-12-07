package main

// Conversation-интеграция Desktop-диалога: сообщения пользователя уходят в
// conversation-движок ровно как в веб-чате — сообщение + ход (turn) в очередь,
// диспетчер реально запускает работу агента (§6.2: быстрый ответ или явное
// поручение — решает ассистентский ход).

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/temporality-project/temporality/workspace"
)

// desktopConversationResolver — поиск разговора по привязке источника
// (`desktop`, ключ потока диалога).
type desktopConversationResolver interface {
	ResolveConversationSource(ctx context.Context, organizationID, source, sourceConversationID string) (workspace.Conversation, error)
}

// desktopConversationFor находит разговор потока диалога или создаёт новый,
// привязывая его к потоку через BindConversationSource. Разговор другого
// пользователя не переиспользуется.
func (d *desktopAPI) desktopConversationFor(
	ctx context.Context,
	userID string,
	cmd desktopSendMessageCommand,
	title string,
) (workspace.Conversation, bool) {
	if d.conv == nil {
		return workspace.Conversation{}, false
	}
	threadKey := desktopThreadKey(cmd)
	if resolver, ok := d.conv.(desktopConversationResolver); ok {
		if conversation, err := resolver.ResolveConversationSource(ctx, "", "desktop", threadKey); err == nil {
			if conversation.OwnerID == "" || conversation.OwnerID == userID {
				return conversation, true
			}
		}
	}
	conversation := &workspace.Conversation{
		ID:       "conv-" + shortID(),
		OwnerID:  userID,
		AgentID:  strings.TrimSpace(cmd.AgentID),
		Title:    workTruncate(title, 120),
		Metadata: desktopThreadMetadata(threadKey),
	}
	if err := d.conv.CreateConversation(ctx, conversation); err != nil {
		return workspace.Conversation{}, false
	}
	_ = d.conv.BindConversationSource(ctx, conversation.OrganizationID, "desktop", threadKey, conversation.ID)
	return *conversation, true
}

// desktopConversationDialog отдаёт историю разговора потока диалога
// (found=false — разговора для ключа нет).
func (d *desktopAPI) desktopConversationDialog(ctx context.Context, threadKey string) ([]desktopDialogMessage, bool) {
	if d.conv == nil {
		return nil, false
	}
	resolver, ok := d.conv.(desktopConversationResolver)
	if !ok {
		return nil, false
	}
	conversation, err := resolver.ResolveConversationSource(ctx, "", "desktop", threadKey)
	if err != nil {
		return nil, false
	}
	history, err := d.conv.ListConversationMessages(ctx, conversation.ID, 0, 200)
	if err != nil {
		return nil, false
	}
	out := make([]desktopDialogMessage, 0, len(history))
	for _, message := range history {
		if message.SenderType != "system" {
			out = append(out, desktopDialogFromConversation(message))
		}
	}
	return out, true
}

// desktopPostConversationMessage ставит сообщение в разговор и очередь хода.
func (d *desktopAPI) desktopPostConversationMessage(
	ctx context.Context,
	conversation workspace.Conversation,
	userID, text string,
	attachments []string,
) (workspace.ConversationMessage, error) {
	id := "dm-" + shortID()
	message := workspace.ConversationMessage{
		ID:              id,
		ConversationID:  conversation.ID,
		SenderType:      "human",
		SenderID:        userID,
		MessageType:     "text",
		Content:         desktopConversationContent(text),
		Attachments:     desktopConversationAttachments(attachments),
		Source:          "desktop",
		SourceMessageID: id,
		Status:          "received",
	}
	created, _, err := d.conv.AppendConversationMessage(ctx, &message)
	if err != nil {
		return workspace.ConversationMessage{}, err
	}
	turn := workspace.ConversationTurn{
		ID:              stableConversationMessageID("turn", conversation.ID, created.ID),
		ConversationID:  conversation.ID,
		MessageID:       created.ID,
		Sequence:        created.Sequence,
		ThroughSeq:      created.Sequence,
		Status:          workspace.TurnQueued,
		ContextVersion:  1,
		ContextSnapshot: buildTurnContext(ctx, d.conv, conversation, created),
	}
	if _, _, err := d.conv.CreateConversationTurn(ctx, &turn); err != nil {
		return workspace.ConversationMessage{}, err
	}
	if d.turns != nil {
		d.turns.dispatch(conversation, created)
	}
	return created, nil
}

// desktopAgentIDFor резолвит идентификатор потока диалога в агента: задача
// агента несёт агента в делегировании; неизвестный id возвращается как есть.
func (d *desktopAPI) desktopAgentIDFor(ctx context.Context, id string) string {
	if task, err := d.store.GetWorkTask(ctx, id); err == nil && task.Delegation != nil && task.Delegation.AgentID != "" {
		return task.Delegation.AgentID
	}
	return id
}

// desktopMergeDialogs объединяет историю разговора и прежние сообщения
// (журнал ранов): дедупликация по id, порядок — по времени.
func desktopMergeDialogs(conversation, legacy []desktopDialogMessage) []desktopDialogMessage {
	seen := make(map[string]bool, len(conversation)+len(legacy))
	out := make([]desktopDialogMessage, 0, len(conversation)+len(legacy))
	for _, group := range [][]desktopDialogMessage{conversation, legacy} {
		for _, message := range group {
			if seen[message.ID] {
				continue
			}
			seen[message.ID] = true
			out = append(out, message)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// desktopThreadKey — ключ потока диалога для привязки разговора.
func desktopThreadKey(cmd desktopSendMessageCommand) string {
	if id := strings.TrimSpace(cmd.AgentTaskID); id != "" {
		return "task:" + id
	}
	if id := strings.TrimSpace(cmd.AgentID); id != "" {
		return "agent:" + id
	}
	return "adhoc"
}

func desktopThreadMetadata(threadKey string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"desktop_thread": threadKey})
	return raw
}

// desktopConversationContent — тело сообщения в формате conversation.
func desktopConversationContent(text string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"text": text})
	return raw
}

func desktopConversationAttachments(ids []string) json.RawMessage {
	if len(ids) == 0 {
		return nil
	}
	raw, _ := json.Marshal(ids)
	return raw
}

// desktopConversationText достаёт текст из content-формата conversation.
func desktopConversationText(content json.RawMessage) string {
	var envelope struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(content, &envelope); err == nil && envelope.Text != "" {
		return envelope.Text
	}
	return strings.TrimSpace(string(content))
}

// desktopDialogFromConversation — проекция сообщения разговора в диалог.
func desktopDialogFromConversation(message workspace.ConversationMessage) desktopDialogMessage {
	role := "agent"
	done := true
	switch message.SenderType {
	case "human":
		role = "user"
	case "system":
		role = "system"
	default:
		done = message.Status != "received" && message.Status != "processing"
	}
	var attachments []string
	if len(message.Attachments) > 0 {
		_ = json.Unmarshal(message.Attachments, &attachments)
	}
	if attachments == nil {
		attachments = []string{}
	}
	return desktopDialogMessage{
		ID:            message.ID,
		Role:          role,
		Content:       desktopConversationText(message.Content),
		CreatedAt:     message.CreatedAt,
		Done:          done,
		AttachmentIDs: attachments,
		LinkedTaskIDs: []string{},
		CorrelationID: message.ConversationID,
	}
}

// desktopDialogMessageFromLocal — проекция локального сообщения (fallback-путь).
func desktopDialogMessageFromLocal(id, role, text string, createdAt time.Time, attachments []string) desktopDialogMessage {
	if attachments == nil {
		attachments = []string{}
	}
	return desktopDialogMessage{
		ID:            id,
		Role:          role,
		Content:       text,
		CreatedAt:     createdAt,
		Done:          true,
		AttachmentIDs: attachments,
		LinkedTaskIDs: []string{},
	}
}
