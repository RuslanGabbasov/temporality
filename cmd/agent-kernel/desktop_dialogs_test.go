package main

// Тесты диалогов Desktop-протокола: содержимое веб-разговоров (раны и прямые
// чаты), журнал рана для старых переписок и список потоков с разговорами.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// desktopTestConv — in-memory conversationStore: разговоры, сообщения,
// привязки источников, связи ранов и заглушки turn-жизненного цикла.
type desktopTestConv struct {
	mu            sync.Mutex
	conversations map[string]*workspace.Conversation
	messages      map[string][]workspace.ConversationMessage
	sources       map[string]string
	links         map[string][]workspace.ConversationTask
	turns         map[string]*workspace.ConversationTurn
	activeTurns   map[string]bool
	seq           int
}

var _ conversationStore = (*desktopTestConv)(nil)
var _ desktopThreadResolver = (*desktopTestConv)(nil)
var _ desktopConversationDeleter = (*desktopTestConv)(nil)

func newDesktopTestConv() *desktopTestConv {
	return &desktopTestConv{
		conversations: map[string]*workspace.Conversation{},
		messages:      map[string][]workspace.ConversationMessage{},
		sources:       map[string]string{},
		links:         map[string][]workspace.ConversationTask{},
		turns:         map[string]*workspace.ConversationTurn{},
		activeTurns:   map[string]bool{},
	}
}

func (c *desktopTestConv) addConversation(conversation workspace.Conversation) *workspace.Conversation {
	c.mu.Lock()
	defer c.mu.Unlock()
	stored := conversation
	c.conversations[conversation.ID] = &stored
	return &stored
}

func (c *desktopTestConv) addMessage(message workspace.ConversationMessage) workspace.ConversationMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.appendLocked(message)
}

func (c *desktopTestConv) appendLocked(message workspace.ConversationMessage) workspace.ConversationMessage {
	if message.Sequence == 0 {
		c.seq++
		message.Sequence = int64(c.seq)
	}
	if message.CreatedAt.IsZero() {
		message.CreatedAt = time.Now().UTC()
	}
	c.messages[message.ConversationID] = append(c.messages[message.ConversationID], message)
	return message
}

func (c *desktopTestConv) addLink(conversationID, runID, taskID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.links[conversationID] = append(c.links[conversationID], workspace.ConversationTask{
		ID: "ctask-" + strconv.Itoa(len(c.links[conversationID])+1), ConversationID: conversationID,
		RunID: runID, TaskID: taskID, Status: "active",
	})
}

// addOriginLink — связь «сообщение → запуск» для карточек ранов в ленте.
func (c *desktopTestConv) addOriginLink(conversationID, originMessageID, runID, taskID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.links[conversationID] = append(c.links[conversationID], workspace.ConversationTask{
		ID: "ctask-" + strconv.Itoa(len(c.links[conversationID])+1), ConversationID: conversationID,
		OriginMessageID: originMessageID, RunID: runID, TaskID: taskID, Status: "active",
	})
}

// ---- conversationStore ----

func (c *desktopTestConv) CreateConversation(_ context.Context, conversation *workspace.Conversation) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.conversations[conversation.ID]; ok {
		return workspace.ErrConflict
	}
	if conversation.Status == "" {
		conversation.Status = "active"
	}
	now := time.Now().UTC()
	conversation.CreatedAt, conversation.UpdatedAt = now, now
	stored := *conversation
	c.conversations[conversation.ID] = &stored
	return nil
}

func (c *desktopTestConv) SetConversationProject(_ context.Context, conversationID, projectID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	conversation, ok := c.conversations[conversationID]
	if !ok {
		return workspace.ErrNotFound
	}
	meta := map[string]any{}
	_ = json.Unmarshal(conversation.Metadata, &meta)
	if projectID == "" {
		delete(meta, "project_id")
	} else {
		meta["project_id"] = projectID
	}
	raw, _ := json.Marshal(meta)
	conversation.Metadata = raw
	return nil
}

func (c *desktopTestConv) SetConversationMetadataKey(_ context.Context, conversationID, key string, value any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	conversation, ok := c.conversations[conversationID]
	if !ok {
		return workspace.ErrNotFound
	}
	meta := map[string]any{}
	_ = json.Unmarshal(conversation.Metadata, &meta)
	meta[key] = value
	raw, _ := json.Marshal(meta)
	conversation.Metadata = raw
	return nil
}

func (c *desktopTestConv) BindConversationSource(_ context.Context, _, source, sourceConversationID, conversationID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := source + "|" + sourceConversationID
	if bound, ok := c.sources[key]; ok && bound != conversationID {
		return workspace.ErrConflict
	}
	c.sources[key] = conversationID
	return nil
}

func (c *desktopTestConv) GetConversation(_ context.Context, id string) (workspace.Conversation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	conversation, ok := c.conversations[id]
	if !ok {
		return workspace.Conversation{}, workspace.ErrNotFound
	}
	return *conversation, nil
}

func (c *desktopTestConv) ResolveConversationSource(_ context.Context, _, source, sourceConversationID string) (workspace.Conversation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	id, ok := c.sources[source+"|"+sourceConversationID]
	if !ok {
		return workspace.Conversation{}, workspace.ErrNotFound
	}
	conversation, ok := c.conversations[id]
	if !ok {
		return workspace.Conversation{}, workspace.ErrNotFound
	}
	return *conversation, nil
}

func (c *desktopTestConv) AppendConversationMessage(_ context.Context, message *workspace.ConversationMessage) (workspace.ConversationMessage, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	created := c.appendLocked(*message)
	return created, false, nil
}

func (c *desktopTestConv) ListConversationMessages(_ context.Context, conversationID string, afterSequence int64, limit int) ([]workspace.ConversationMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []workspace.ConversationMessage{}
	for _, message := range c.messages[conversationID] {
		if message.Sequence <= afterSequence {
			continue
		}
		// Активная ветка: вытесненные правкой сообщения в неё не входят —
		// ровно как в настоящем хранилище.
		if !workspace.IsActiveConversationMessage(message) {
			continue
		}
		out = append(out, message)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (c *desktopTestConv) ListAllConversationMessages(_ context.Context, conversationID string, afterSequence int64, limit int) ([]workspace.ConversationMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []workspace.ConversationMessage{}
	for _, message := range c.messages[conversationID] {
		if message.Sequence <= afterSequence {
			continue
		}
		out = append(out, message)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// UpdateConversationMessageContent переписывает текст сообщения человека.
func (c *desktopTestConv) UpdateConversationMessageContent(_ context.Context, conversationID, messageID, ownerID string, content json.RawMessage) (workspace.ConversationMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, message := range c.messages[conversationID] {
		if message.ID != messageID {
			continue
		}
		if message.SenderType != "human" {
			return workspace.ConversationMessage{}, workspace.ErrMessageNotEditable
		}
		if ownerID != "" && message.SenderID != "" && message.SenderID != ownerID {
			return workspace.ConversationMessage{}, workspace.ErrMessageNotEditable
		}
		message.Content = content
		message.Status = workspace.MessageStatusEdited
		c.messages[conversationID][i] = message
		return message, nil
	}
	return workspace.ConversationMessage{}, workspace.ErrMessageNotEditable
}

// SupersedeConversationMessagesAfter выводит хвост из активной ветки.
func (c *desktopTestConv) SupersedeConversationMessagesAfter(_ context.Context, conversationID string, sequence int64) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	superseded := 0
	for i, message := range c.messages[conversationID] {
		if message.Sequence <= sequence || message.Status == workspace.MessageStatusSuperseded {
			continue
		}
		message.Status = workspace.MessageStatusSuperseded
		c.messages[conversationID][i] = message
		superseded++
	}
	return superseded, nil
}

func (c *desktopTestConv) GetConversationMessage(_ context.Context, conversationID, messageID string) (workspace.ConversationMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, message := range c.messages[conversationID] {
		if message.ID == messageID {
			return message, nil
		}
	}
	return workspace.ConversationMessage{}, workspace.ErrNotFound
}

func (c *desktopTestConv) CreateConversationTurn(_ context.Context, turn *workspace.ConversationTurn) (workspace.ConversationTurn, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.turns[turn.ID]; ok {
		return *turn, true, nil
	}
	stored := *turn
	c.turns[turn.ID] = &stored
	return stored, false, nil
}

func (c *desktopTestConv) GetConversationTurn(_ context.Context, id string) (workspace.ConversationTurn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	turn, ok := c.turns[id]
	if !ok {
		return workspace.ConversationTurn{}, workspace.ErrNotFound
	}
	return *turn, nil
}

func (c *desktopTestConv) GetConversationTurnByMessage(_ context.Context, conversationID, messageID string) (workspace.ConversationTurn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, turn := range c.turns {
		if turn.ConversationID == conversationID && turn.MessageID == messageID {
			return *turn, nil
		}
	}
	return workspace.ConversationTurn{}, workspace.ErrNotFound
}

func (c *desktopTestConv) ClaimConversationTurn(_ context.Context, id, _ string, _ time.Duration) (workspace.ConversationTurn, error) {
	return c.GetConversationTurn(context.Background(), id)
}

func (c *desktopTestConv) RenewConversationTurnLease(_ context.Context, _, _ string, _ time.Duration) error {
	return nil
}

func (c *desktopTestConv) CompleteConversationTurnResponse(_ context.Context, turnID string, response *workspace.ConversationMessage) (workspace.ConversationMessage, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	created := c.appendLocked(*response)
	if turn, ok := c.turns[turnID]; ok {
		turn.Status = workspace.TurnCompleted
	}
	return created, false, nil
}

func (c *desktopTestConv) FailConversationTurn(_ context.Context, id, status, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if turn, ok := c.turns[id]; ok {
		turn.Status = status
	}
	return nil
}

func (c *desktopTestConv) SetConversationMessageStatus(_ context.Context, _, _ string) error {
	return nil
}

func (c *desktopTestConv) LinkConversationTask(_ context.Context, conversationID, _, taskID, runID, _, _ string) error {
	c.addLink(conversationID, runID, taskID)
	return nil
}

func (c *desktopTestConv) ListConversationTasks(_ context.Context, conversationID string) ([]workspace.ConversationTask, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]workspace.ConversationTask{}, c.links[conversationID]...), nil
}

func (c *desktopTestConv) ListConversationInteractions(_ context.Context, _ string) ([]workspace.ConversationInteraction, error) {
	return []workspace.ConversationInteraction{}, nil
}

// ---- доп. поверхности резолвера потоков ----

func (c *desktopTestConv) FindConversationTaskByRunID(_ context.Context, runID string) (workspace.ConversationTask, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, links := range c.links {
		for _, link := range links {
			if link.RunID == runID {
				return link, nil
			}
		}
	}
	return workspace.ConversationTask{}, workspace.ErrNotFound
}

func (c *desktopTestConv) ListConversationsByOwner(_ context.Context, ownerID string, limit int) ([]workspace.Conversation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []workspace.Conversation{}
	for _, conversation := range c.conversations {
		if conversation.OwnerID != ownerID {
			continue
		}
		out = append(out, *conversation)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// activeTurns — разговоры, по которым сейчас идёт ход. Нужен, чтобы
// проверить, что список диалогов показывает фактический статус, а не всегда
// «ожидает».
func (c *desktopTestConv) ActiveConversationTurn(_ context.Context, conversationID string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activeTurns[conversationID], nil
}

// DeleteConversation — удаление разговора с каскадом дочерних строк
// (сообщения, ходы, привязки — как ON DELETE CASCADE в схеме).
func (c *desktopTestConv) DeleteConversation(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.conversations[id]; !ok {
		return workspace.ErrNotFound
	}
	delete(c.conversations, id)
	delete(c.messages, id)
	delete(c.links, id)
	for key, bound := range c.sources {
		if bound == id {
			delete(c.sources, key)
		}
	}
	for turnID, turn := range c.turns {
		if turn.ConversationID == id {
			delete(c.turns, turnID)
		}
	}
	return nil
}

// ---- helpers ----

func desktopTestConvMessage(id, conversationID, senderType, text string, at time.Time) workspace.ConversationMessage {
	return workspace.ConversationMessage{
		ID: id, ConversationID: conversationID, SenderType: senderType,
		MessageType: "text", Content: desktopConversationContent(text), Status: "completed",
		CreatedAt: at,
	}
}

func newDesktopConvTestServer(t *testing.T, store *desktopTestStore, conv *desktopTestConv, journalURL string) *desktopTestServer {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nalicetoken:alice:operator:*\nbobtoken:bob:writer:*")
	require.NoError(t, err)
	outbox := &desktopTestOutbox{}
	d := &desktopAPI{
		store:      store,
		events:     outbox,
		log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		journalURL: journalURL,
		conv:       conv,
	}
	d.nodes.init()
	mux := http.NewServeMux()
	d.registerDesktopAgentRoutes(mux, gate)
	result := &desktopTestServer{
		Server: httptest.NewServer(gate.Authenticate(mux)),
		api:    d,
		outbox: outbox,
	}
	t.Cleanup(result.Close)
	return result
}

// ---- тесты ----

func TestDesktopDialogReadsRunConversation(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	conv.addConversation(workspace.Conversation{ID: "conv-web", OwnerID: "alice", Title: "Веб-чат", CreatedAt: base, UpdatedAt: base})
	conv.addMessage(desktopTestConvMessage("cm-1", "conv-web", "human", "привет", base))
	conv.addMessage(desktopTestConvMessage("cm-2", "conv-web", "agent", "здравствуйте", base.Add(time.Minute)))
	conv.addLink("conv-web", "run-1", "")
	server := newDesktopConvTestServer(t, store, conv, "")

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agents/run-1/dialog")
	require.Equal(t, 200, status, body)

	var payload struct {
		Messages []desktopDialogMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Len(t, payload.Messages, 2, "история веб-разговора видна в потоке рана")
	require.Equal(t, "user", payload.Messages[0].Role)
	require.Equal(t, "привет", payload.Messages[0].Content)
	require.Equal(t, "agent", payload.Messages[1].Role)
	require.Equal(t, "здравствуйте", payload.Messages[1].Content)
}

func TestDesktopDialogMergesRunJournal(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	conv.addConversation(workspace.Conversation{ID: "conv-web", OwnerID: "alice", CreatedAt: base, UpdatedAt: base})
	conv.addMessage(desktopTestConvMessage("cm-1", "conv-web", "human", "вопрос", base))
	journal := &desktopTestJournal{events: []observation.Event{
		desktopEventStub("run.user_note", "run-1", "alice", base.Add(time.Minute), map[string]any{"text": "заметка", "actor_id": "alice"}),
		desktopEventStub("agent.summary", "run-1", "agent-1", base.Add(2*time.Minute), map[string]any{"answer": "итог"}),
	}}
	conv.addLink("conv-web", "run-1", "")
	server := newDesktopConvTestServer(t, store, conv, journal.server(t).URL)

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agents/run-1/dialog")
	require.Equal(t, 200, status, body)

	var payload struct {
		Messages []desktopDialogMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Len(t, payload.Messages, 3, "разговор + журнал рана, по порядку времени")
	require.Equal(t, "вопрос", payload.Messages[0].Content)
	require.Equal(t, "заметка", payload.Messages[1].Content)
	require.Equal(t, "итог", payload.Messages[2].Content)
}

func TestDesktopAgentTasksListConversations(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	conv.addConversation(workspace.Conversation{ID: "conv-linked", OwnerID: "alice", Title: "Ран из веба", CreatedAt: base, UpdatedAt: base})
	conv.addLink("conv-linked", "run-1", "")
	conv.addConversation(workspace.Conversation{ID: "conv-web", OwnerID: "alice", Title: "Прямой чат", CreatedAt: base, UpdatedAt: base})
	desk := conv.addConversation(workspace.Conversation{
		ID: "conv-desk", OwnerID: "alice", Title: "Новый диалог",
		Metadata: desktopThreadMetadata("task:dialog-1"), CreatedAt: base, UpdatedAt: base,
	})
	conv.addMessage(desktopTestConvMessage("cm-1", desk.ID, "human", "привет", base))
	conv.addConversation(workspace.Conversation{ID: "conv-bob", OwnerID: "bob", Title: "Чужой чат", CreatedAt: base, UpdatedAt: base})

	server := newDesktopConvTestServer(t, store, conv, "")
	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-tasks")
	require.Equal(t, 200, status, body)

	var payload struct {
		AgentTasks []desktopAgentTask `json:"agent_tasks"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	byID := map[string]desktopAgentTask{}
	for _, task := range payload.AgentTasks {
		byID[task.ID] = task
	}

	require.Contains(t, byID, "conv-web", "прямой чат — диалоговый поток")
	require.Contains(t, byID, "dialog-1", "новый диалог десктопа идёт по ключу потока")
	require.Equal(t, "Новый диалог", byID["dialog-1"].Title)
	require.Equal(t, "idle", byID["dialog-1"].Status)
	require.NotContains(t, byID, "conv-linked", "разговор рана уже показан потоком рана")
	require.NotContains(t, byID, "conv-bob", "чужие разговоры не показываются")
	require.Contains(t, byID, "run-1", "раны остаются в списке")
}

func TestDesktopMessagesContinueRunConversation(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	conv.addConversation(workspace.Conversation{ID: "conv-web", OwnerID: "alice", CreatedAt: base, UpdatedAt: base})
	conv.addMessage(desktopTestConvMessage("cm-1", "conv-web", "human", "первый вопрос", base))
	conv.addLink("conv-web", "run-1", "")
	server := newDesktopConvTestServer(t, store, conv, "")

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/messages",
		`{"agent_id":"agent-1","agent_task_id":"run-1","text":"продолжим"}`)
	require.Equal(t, 201, status, body)

	var payload struct {
		Message desktopDialogMessage `json:"message"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Equal(t, "user", payload.Message.Role)

	messages, err := conv.ListConversationMessages(context.Background(), "conv-web", 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 2, "сообщение уходит в разговор рана")
	require.Equal(t, "продолжим", desktopConversationText(messages[1].Content))
	require.Len(t, conv.turns, 1, "ход поставлен в очередь")
	_, ok := server.outbox.find("run.user_note")
	require.False(t, ok, "путь разговора не дублирует заметку журнала")
}

func TestDesktopMessagesStartThreadConversation(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	server := newDesktopConvTestServer(t, store, conv, "")

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/messages",
		`{"agent_id":"agent-1","agent_task_id":"dialog-9","text":"новый диалог"}`)
	require.Equal(t, 201, status, body)

	id, bound := conv.sources["desktop|task:dialog-9"]
	require.True(t, bound, "разговор привязан к ключу потока")
	conversation, err := conv.GetConversation(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, "alice", conversation.OwnerID)
	require.Equal(t, "agent-1", conversation.AgentID)

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/agents/dialog-9/dialog")
	require.Equal(t, 200, status, body)
	var payload struct {
		Messages []desktopDialogMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Len(t, payload.Messages, 1)
	require.Equal(t, "новый диалог", payload.Messages[0].Content)
}

// ---- карточки запусков в ленте (§5): связь «сообщение → ран» ----

func TestDesktopDialogMessagesCarryLinkedRuns(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	conv.addConversation(workspace.Conversation{ID: "conv-l", OwnerID: "alice", Title: "Запуск", CreatedAt: base, UpdatedAt: base})
	conv.addMessage(desktopTestConvMessage("cm-1", "conv-l", "human", "исследуй модуль", base))
	conv.addMessage(desktopTestConvMessage("cm-2", "conv-l", "agent", "запускаю работу", base.Add(time.Minute)))
	conv.addOriginLink("conv-l", "cm-1", "run-7", "")
	server := newDesktopConvTestServer(t, store, conv, "")

	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agents/conv-l/dialog")
	require.Equal(t, 200, status, body)
	var payload struct {
		Messages []desktopDialogMessage `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Len(t, payload.Messages, 2)
	require.Equal(t, []string{"run-7"}, payload.Messages[0].LinkedTaskIDs,
		"сообщение, породившее работу, несёт ссылку на ран — UI показывает карточку запуска")
	require.Empty(t, payload.Messages[1].LinkedTaskIDs)
}

// Диалог, породивший запуск, остаётся диалогом: на его id ссылаются связи
// рабочей сессии, и без него сессия открывалась пустой.
func TestDesktopAgentTasksKeepDialogWithLinkedRun(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	desk := conv.addConversation(workspace.Conversation{
		ID: "conv-desk-run", OwnerID: "alice", Title: "Разберись с требованиями",
		Metadata: desktopThreadMetadata("task:dialog-run-1"), CreatedAt: base, UpdatedAt: base,
	})
	conv.addMessage(desktopTestConvMessage("cm-1", desk.ID, "human", "сделай прототип", base))
	conv.addLink("conv-desk-run", "run-42", "bgtask-42")

	// Тот же случай для прямого чата веба: своего ключа потока у него нет,
	// и он по-прежнему показывается своим раном, а не отдельным потоком.
	conv.addConversation(workspace.Conversation{ID: "conv-web-run", OwnerID: "alice", Title: "Веб-запуск", CreatedAt: base, UpdatedAt: base})
	conv.addLink("conv-web-run", "run-1", "")

	server := newDesktopConvTestServer(t, store, conv, "")
	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-tasks")
	require.Equal(t, 200, status, body)

	var payload struct {
		AgentTasks []desktopAgentTask `json:"agent_tasks"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	byID := map[string]desktopAgentTask{}
	for _, task := range payload.AgentTasks {
		byID[task.ID] = task
	}

	require.Contains(t, byID, "dialog-run-1",
		"диалог десктопа остаётся в списке, даже когда породил запуск: на его id ссылается сессия")
	require.Equal(t, "Разберись с требованиями", byID["dialog-run-1"].Title)
	require.NotContains(t, byID, "conv-web-run", "прямой чат веба показывается своим раном, как и прежде")
}

// Диалог, в котором идёт ход, показывается «в работе», а не «ожидает».
//
// «В чате совсем непонятен прогресс: ты пишешь и как в пустоту, а через
// минуту появляется готовый ответ.» Список диалогов всегда отдавал idle,
// даже когда агент отвечал, и рабочему месту нечего было показать.
func TestDesktopAgentTasksReportDialogRunningWhileTurnIsActive(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	running := conv.addConversation(workspace.Conversation{
		ID: "conv-running", OwnerID: "alice", Title: "Идёт ответ",
		Metadata: desktopThreadMetadata("task:dialog-running"), CreatedAt: base, UpdatedAt: base,
	})
	conv.addMessage(desktopTestConvMessage("cm-1", running.ID, "human", "сделай разбор", base))
	conv.activeTurns["conv-running"] = true

	quiet := conv.addConversation(workspace.Conversation{
		ID: "conv-quiet", OwnerID: "alice", Title: "Тихий диалог",
		Metadata: desktopThreadMetadata("task:dialog-quiet"), CreatedAt: base, UpdatedAt: base,
	})
	conv.addMessage(desktopTestConvMessage("cm-2", quiet.ID, "human", "привет", base))

	server := newDesktopConvTestServer(t, store, conv, "")
	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/agent-tasks")
	require.Equal(t, 200, status, body)

	var payload struct {
		AgentTasks []desktopAgentTask `json:"agent_tasks"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	byID := map[string]desktopAgentTask{}
	for _, task := range payload.AgentTasks {
		byID[task.ID] = task
	}

	require.Equal(t, "running", byID["dialog-running"].Status,
		"пока идёт ход, диалог в работе, а не «ожидает»")
	require.Equal(t, "idle", byID["dialog-quiet"].Status,
		"диалог без активного хода остаётся ожидающим")
}

// ---- удаление потоков диалогов (§3.2 редизайна UX) ----

func TestDesktopMessagesBindAndSwitchConversationProject(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	server := newDesktopConvTestServer(t, store, conv, "")

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/messages",
		`{"agent_id":"agent-1","agent_task_id":"dialog-p","text":"новый диалог","project_id":"omni"}`)
	require.Equal(t, 201, status, body)

	id, bound := conv.sources["desktop|task:dialog-p"]
	require.True(t, bound, "разговор привязан к ключу потока")
	conversation, err := conv.GetConversation(context.Background(), id)
	require.NoError(t, err)
	meta := map[string]any{}
	require.NoError(t, json.Unmarshal(conversation.Metadata, &meta))
	require.Equal(t, "omni", meta["project_id"], "проект пользователя — контекст разговора для запуска работ (§5.5)")
	require.Equal(t, true, meta["external_execution"], "разговор из десктоп-приложения — контекст рабочей станции: внешнее исполнение включено")

	// Явная смена текущего проекта перепривязывает разговор.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/messages",
		`{"agent_id":"agent-1","agent_task_id":"dialog-p","text":"продолжаем","project_id":"rd"}`)
	require.Equal(t, 201, status, body)
	conversation, err = conv.GetConversation(context.Background(), id)
	require.NoError(t, err)
	meta = map[string]any{}
	require.NoError(t, json.Unmarshal(conversation.Metadata, &meta))
	require.Equal(t, "rd", meta["project_id"], "переключение проекта в течение дня перепривязывает разговор")
	require.Equal(t, true, meta["external_execution"], "перепривязка проекта не теряет внешнее исполнение")
}

// desktopAgentTaskIDs — id потоков списка агентских задач.
func desktopAgentTaskIDs(t *testing.T, server *desktopTestServer, token string) []string {
	t.Helper()
	status, body := desktopGet(t, server, token, "/v1/desktop/agent-tasks")
	require.Equal(t, 200, status, body)
	var payload struct {
		AgentTasks []desktopAgentTask `json:"agent_tasks"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	out := make([]string, 0, len(payload.AgentTasks))
	for _, task := range payload.AgentTasks {
		out = append(out, task.ID)
	}
	return out
}

func TestDesktopDialogDeleteRemovesConversationThread(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	conv.addConversation(workspace.Conversation{ID: "conv-web", OwnerID: "alice", Title: "Прямой чат", CreatedAt: base, UpdatedAt: base})
	conv.addMessage(desktopTestConvMessage("cm-1", "conv-web", "human", "привет", base))
	server := newDesktopConvTestServer(t, store, conv, "")
	require.Contains(t, desktopAgentTaskIDs(t, server, "alicetoken"), "conv-web")

	status, body := desktopDelete(t, server, "alicetoken", "/v1/desktop/agent-dialogs/conv-web")
	require.Equal(t, 200, status, body)
	var payload struct {
		Deleted  bool `json:"deleted"`
		Archived bool `json:"archived"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.True(t, payload.Deleted, "разговор удалён физически")
	require.False(t, payload.Archived)

	_, err := conv.GetConversation(context.Background(), "conv-web")
	require.ErrorIs(t, err, workspace.ErrNotFound, "разговор удалён")
	require.NotContains(t, desktopAgentTaskIDs(t, server, "alicetoken"), "conv-web")

	// Повтор идемпотентен: удалённого разговора больше нет → 404 как у
	// соседних DELETE-роутов; список остаётся без потока.
	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/agent-dialogs/conv-web")
	require.Equal(t, 404, status, body)
	require.NotContains(t, desktopAgentTaskIDs(t, server, "alicetoken"), "conv-web")

	require.Len(t, store.auditsBy("agent_task.deleted"), 1)
	_, ok := server.outbox.find("agent.dialog_deleted")
	require.True(t, ok, "клиенты получают событие agent.dialog_deleted")
}

func TestDesktopDialogDeleteRemovesDesktopThread(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	server := newDesktopConvTestServer(t, store, conv, "")

	// Новый диалог десктопа: разговор привязан к ключу потока task:dialog-9.
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/messages",
		`{"agent_id":"agent-1","agent_task_id":"dialog-9","text":"новый диалог"}`)
	require.Equal(t, 201, status, body)
	require.Contains(t, desktopAgentTaskIDs(t, server, "alicetoken"), "dialog-9")

	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/agent-dialogs/dialog-9")
	require.Equal(t, 200, status, body)
	require.JSONEq(t, `{"deleted":true,"archived":false}`, body)
	require.NotContains(t, desktopAgentTaskIDs(t, server, "alicetoken"), "dialog-9")
}

func TestDesktopDialogDeleteHidesRunThread(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	server := newDesktopConvTestServer(t, store, conv, "")
	require.Contains(t, desktopAgentTaskIDs(t, server, "alicetoken"), "run-1")

	status, body := desktopDelete(t, server, "alicetoken", "/v1/desktop/agent-dialogs/run-1")
	require.Equal(t, 200, status, body)
	require.JSONEq(t, `{"deleted":false,"archived":true}`, body, "ран — история, поток архивируется")

	ids := desktopAgentTaskIDs(t, server, "alicetoken")
	require.NotContains(t, ids, "run-1")
	require.Contains(t, ids, "run-2", "другие потоки на месте")

	// Повтор идемпотентен: скрытие — upsert.
	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/agent-dialogs/run-1")
	require.Equal(t, 200, status, body)
	require.JSONEq(t, `{"deleted":false,"archived":true}`, body)
	require.NotContains(t, desktopAgentTaskIDs(t, server, "alicetoken"), "run-1")

	require.Len(t, store.auditsBy("agent_task.deleted"), 2)
	_, ok := server.outbox.find("agent.dialog_deleted")
	require.True(t, ok)
}

func TestDesktopDialogDeleteRunConversationArchivesToo(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	conv.addConversation(workspace.Conversation{ID: "conv-web", OwnerID: "alice", Title: "Ран из веба", CreatedAt: base, UpdatedAt: base})
	conv.addLink("conv-web", "run-1", "")
	server := newDesktopConvTestServer(t, store, conv, "")

	// Поток рана с разговором: разговор удаляется, поток скрывается из списка.
	status, body := desktopDelete(t, server, "alicetoken", "/v1/desktop/agent-dialogs/run-1")
	require.Equal(t, 200, status, body)
	require.JSONEq(t, `{"deleted":true,"archived":true}`, body)
	_, err := conv.GetConversation(context.Background(), "conv-web")
	require.ErrorIs(t, err, workspace.ErrNotFound)

	ids := desktopAgentTaskIDs(t, server, "alicetoken")
	require.NotContains(t, ids, "run-1")
	require.NotContains(t, ids, "conv-web")
}

func TestDesktopDialogDeleteHidesDelegationThread(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store) // делегирование task-1 → поток wtask-9
	conv := newDesktopTestConv()
	server := newDesktopConvTestServer(t, store, conv, "")
	require.Contains(t, desktopAgentTaskIDs(t, server, "alicetoken"), "wtask-9")

	status, body := desktopDelete(t, server, "alicetoken", "/v1/desktop/agent-dialogs/wtask-9")
	require.Equal(t, 200, status, body)
	require.JSONEq(t, `{"deleted":false,"archived":true}`, body)
	require.NotContains(t, desktopAgentTaskIDs(t, server, "alicetoken"), "wtask-9")
}

func TestDesktopDialogDeleteArchivesUnownedConversation(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	conv.addConversation(workspace.Conversation{ID: "conv-sys", OwnerID: "", Title: "Системный чат", CreatedAt: base, UpdatedAt: base})
	server := newDesktopConvTestServer(t, store, conv, "")

	// Не свой разговор не удаляется — поток пользователя архивируется.
	status, body := desktopDelete(t, server, "alicetoken", "/v1/desktop/agent-dialogs/conv-sys")
	require.Equal(t, 200, status, body)
	require.JSONEq(t, `{"deleted":false,"archived":true}`, body)

	_, err := conv.GetConversation(context.Background(), "conv-sys")
	require.NoError(t, err, "системный разговор цел")
	require.NotContains(t, desktopAgentTaskIDs(t, server, "alicetoken"), "conv-sys")
}

func TestDesktopDialogDeleteForeignThreadNotFound(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	conv.addConversation(workspace.Conversation{ID: "conv-alice", OwnerID: "alice", Title: "Чат Алисы", CreatedAt: base, UpdatedAt: base})
	server := newDesktopConvTestServer(t, store, conv, "")

	// Чужой поток не удаляется, не архивируется и не трогает чужой список.
	status, body := desktopDelete(t, server, "bobtoken", "/v1/desktop/agent-dialogs/conv-alice")
	require.Equal(t, 404, status, body)

	_, err := conv.GetConversation(context.Background(), "conv-alice")
	require.NoError(t, err, "чужой разговор цел")
	require.Empty(t, store.hidden["bob"], "ничего не скрыто")
	require.Contains(t, desktopAgentTaskIDs(t, server, "alicetoken"), "conv-alice", "список владельца не изменился")
}

func TestDesktopAgentTasksSkipHiddenThreads(t *testing.T) {
	store := newDesktopTestStore()
	desktopSeedAgents(t, store)
	conv := newDesktopTestConv()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	conv.addConversation(workspace.Conversation{ID: "conv-web", OwnerID: "alice", Title: "Прямой чат", CreatedAt: base, UpdatedAt: base})
	server := newDesktopConvTestServer(t, store, conv, "")

	// Скрытые потоки всех трёх источников (ран, делегирование, разговор)
	// не показываются в списке.
	require.NoError(t, store.HideDesktopDialog(context.Background(), "alice", "run-1"))
	require.NoError(t, store.HideDesktopDialog(context.Background(), "alice", "wtask-9"))
	require.NoError(t, store.HideDesktopDialog(context.Background(), "alice", "conv-web"))

	ids := desktopAgentTaskIDs(t, server, "alicetoken")
	require.NotContains(t, ids, "run-1")
	require.NotContains(t, ids, "wtask-9")
	require.NotContains(t, ids, "conv-web")
	require.Contains(t, ids, "run-2", "нескрытые потоки остаются")
	require.Contains(t, ids, "run-3")
}
