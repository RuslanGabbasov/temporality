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
	seq           int
}

var _ conversationStore = (*desktopTestConv)(nil)
var _ desktopThreadResolver = (*desktopTestConv)(nil)

func newDesktopTestConv() *desktopTestConv {
	return &desktopTestConv{
		conversations: map[string]*workspace.Conversation{},
		messages:      map[string][]workspace.ConversationMessage{},
		sources:       map[string]string{},
		links:         map[string][]workspace.ConversationTask{},
		turns:         map[string]*workspace.ConversationTurn{},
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
		out = append(out, message)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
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
