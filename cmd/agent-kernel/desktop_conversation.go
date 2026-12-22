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

// desktopThreadResolver — поверхность поиска разговора диалогового потока:
// привязка источника, разговор по id, связь рана с разговором.
type desktopThreadResolver interface {
	desktopConversationResolver
	GetConversation(ctx context.Context, id string) (workspace.Conversation, error)
	FindConversationTaskByRunID(ctx context.Context, runID string) (workspace.ConversationTask, error)
}

// desktopConversationDeleter — удаление разговора потока диалога (§3.2
// редизайна UX); *workspace.Store его предоставляет, дочерние строки
// (сообщения, ходы, привязки) уходят каскадом.
type desktopConversationDeleter interface {
	DeleteConversation(ctx context.Context, id string) error
}

// desktopConversationOwnedBy — разговор либо без владельца (системный),
// либо принадлежит пользователю; чужие разговоры не используются.
func desktopConversationOwnedBy(conversation workspace.Conversation, userID string) bool {
	return conversation.OwnerID == "" || conversation.OwnerID == userID
}

// desktopThreadConversation находит разговор диалогового потока: привязанные
// ключи (desktop), сам разговор по id (прямые чаты веба), разговор рана
// (веб-запуски через ConversationTask). found=false — разговора нет.
func (d *desktopAPI) desktopThreadConversation(ctx context.Context, userID, threadID string) (workspace.Conversation, bool) {
	resolver, ok := d.conv.(desktopThreadResolver)
	if !ok {
		return workspace.Conversation{}, false
	}
	for _, key := range desktopThreadKeys(threadID) {
		if conversation, err := resolver.ResolveConversationSource(ctx, "", "desktop", key); err == nil && desktopConversationOwnedBy(conversation, userID) {
			return conversation, true
		}
	}
	if conversation, err := resolver.GetConversation(ctx, threadID); err == nil && desktopConversationOwnedBy(conversation, userID) {
		return conversation, true
	}
	if link, err := resolver.FindConversationTaskByRunID(ctx, threadID); err == nil && link.ConversationID != "" {
		if conversation, err := resolver.GetConversation(ctx, link.ConversationID); err == nil && desktopConversationOwnedBy(conversation, userID) {
			return conversation, true
		}
	}
	return workspace.Conversation{}, false
}

// desktopThreadKeys — ключи привязки потока диалога (в порядке приоритета).
func desktopThreadKeys(threadID string) []string {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return []string{"adhoc"}
	}
	return []string{"task:" + threadID, "agent:" + threadID, threadID}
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
	if conversation, ok := d.desktopThreadConversation(ctx, userID, desktopCommandThreadID(cmd)); ok {
		// Текущий проект пользователя — явный контекст (§5.5): перепривязка
		// по сообщению, а не молчаливая догадка.
		if projectID := strings.TrimSpace(cmd.ProjectID); projectID != "" {
			if binder, ok := d.conv.(desktopProjectBinder); ok {
				_ = binder.SetConversationProject(ctx, conversation.ID, projectID)
				conversation.Metadata = desktopProjectMetadata(conversation.Metadata, projectID)
			}
		}
		// Сообщение из десктоп-приложения — контекст рабочей станции:
		// внешнее исполнение включается и для уже созданного разговора.
		if setter, ok := d.conv.(desktopExternalExecutionSetter); ok {
			_ = setter.SetConversationMetadataKey(ctx, conversation.ID, "external_execution", true)
			conversation.Metadata = desktopExternalExecutionMetadata(conversation.Metadata)
		}
		return conversation, true
	}
	threadKey := desktopThreadKey(cmd)
	metadata := map[string]any{
		"desktop_thread": threadKey,
		// Запуск из десктоп-приложения — контекст рабочей станции: тулы
		// внешнего исполнения здесь уместны без явной задачи в сообщении.
		"external_execution": true,
	}
	if projectID := strings.TrimSpace(cmd.ProjectID); projectID != "" {
		metadata["project_id"] = projectID
	}
	raw, _ := json.Marshal(metadata)
	conversation := &workspace.Conversation{
		ID:       "conv-" + shortID(),
		OwnerID:  userID,
		AgentID:  strings.TrimSpace(cmd.AgentID),
		Title:    workTruncate(title, 120),
		Metadata: raw,
	}
	if err := d.conv.CreateConversation(ctx, conversation); err != nil {
		return workspace.Conversation{}, false
	}
	_ = d.conv.BindConversationSource(ctx, conversation.OrganizationID, "desktop", threadKey, conversation.ID)
	return *conversation, true
}

// desktopConversationDialog отдаёт историю разговора потока диалога
// (found=false — разговора для ключа нет).
func (d *desktopAPI) desktopConversationDialog(ctx context.Context, userID, threadID string) ([]desktopDialogMessage, bool) {
	conversation, found := d.desktopThreadConversation(ctx, userID, threadID)
	if !found {
		return nil, false
	}
	history, err := d.conv.ListConversationMessages(ctx, conversation.ID, 0, 200)
	if err != nil {
		return nil, false
	}
	links := d.desktopConversationLinks(ctx, conversation.ID)
	out := make([]desktopDialogMessage, 0, len(history))
	for _, message := range history {
		if message.SenderType != "system" {
			item := desktopDialogFromConversation(message)
			item.LinkedTaskIDs = links[message.ID]
			if item.LinkedTaskIDs == nil {
				item.LinkedTaskIDs = []string{}
			}
			out = append(out, item)
		}
	}
	return out, true
}

// desktopConversationTaskLister — связи «сообщение → запущенная работа» (§5).
type desktopConversationTaskLister interface {
	ListConversationTasks(ctx context.Context, conversationID string) ([]workspace.ConversationTask, error)
}

// desktopConversationLinks собирает связи «сообщение → работа» по
// происхождению: id сообщения → id запущенных ранов/задач. UI показывает по
// ним компактные карточки запуска с прогрессом прямо в ленте диалога.
func (d *desktopAPI) desktopConversationLinks(ctx context.Context, conversationID string) map[string][]string {
	lister, ok := d.conv.(desktopConversationTaskLister)
	if !ok {
		return nil
	}
	links, err := lister.ListConversationTasks(ctx, conversationID)
	if err != nil {
		return nil
	}
	out := map[string][]string{}
	for _, link := range links {
		if link.OriginMessageID == "" {
			continue
		}
		id := link.RunID
		if id == "" {
			id = link.TaskID
		}
		if id == "" {
			continue
		}
		out[link.OriginMessageID] = append(out[link.OriginMessageID], id)
	}
	return out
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

// desktopCommandThreadID — идентификатор потока диалога команды.
func desktopCommandThreadID(cmd desktopSendMessageCommand) string {
	if id := strings.TrimSpace(cmd.AgentTaskID); id != "" {
		return id
	}
	return strings.TrimSpace(cmd.AgentID)
}

func desktopThreadMetadata(threadKey string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"desktop_thread": threadKey})
	return raw
}

// desktopProjectBinder — перепривязка проекта разговора явным действием
// пользователя (смена текущего проекта в клиенте, §5.5).
type desktopProjectBinder interface {
	SetConversationProject(ctx context.Context, conversationID, projectID string) error
}

// desktopExternalExecutionSetter — включение внешнего исполнения для
// разговора из десктоп-приложения (сам десктоп — рабочая станция: здесь
// провоцировать на выполнение можно, в отличие от веб-чата без явной задачи).
type desktopExternalExecutionSetter interface {
	SetConversationMetadataKey(ctx context.Context, conversationID, key string, value any) error
}

// desktopExternalExecutionMetadata — копия metadata с включённым внешним
// исполнением (для ответа вызывающему, пока запись догоняет).
func desktopExternalExecutionMetadata(base json.RawMessage) json.RawMessage {
	meta := map[string]any{}
	_ = json.Unmarshal(base, &meta)
	meta["external_execution"] = true
	raw, _ := json.Marshal(meta)
	return raw
}

// desktopProjectMetadata добавляет привязку проекта к метаданным разговора —
// это контекст для агента: из него Lead берёт проект для запуска работ
// («проект, привязанный к разговору» в директивах хода). Значения —
// map[string]any: metadata разговора несёт и нестроковые ключи
// (external_execution), и их нельзя терять при перепривязке проекта.
func desktopProjectMetadata(base json.RawMessage, projectID string) json.RawMessage {
	meta := map[string]any{}
	_ = json.Unmarshal(base, &meta)
	if projectID == "" {
		return base
	}
	meta["project_id"] = projectID
	raw, _ := json.Marshal(meta)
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
