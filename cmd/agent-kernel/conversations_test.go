package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

type memoryConversationStore struct {
	mu            sync.Mutex
	conversations map[string]workspace.Conversation
	messages      map[string][]workspace.ConversationMessage
	sources       map[string]string
	tasks         map[string][]workspace.ConversationTask
	// Conversation Turn 2.0 (docs/conversational-runtime-refactoring.md §8):
	// the per-message turn ledger — claim/lease bookkeeping mirrors
	// workspace.Store so the concurrency tests pin the real semantics.
	turns         map[string]workspace.ConversationTurn
	turnByMessage map[string]string
	// Task Runtime rows behind the task-control routes (§11.4).
	workTasks map[string]workspace.Task
	runs      map[string]workspace.Run
}

func newMemoryConversationStore() *memoryConversationStore {
	return &memoryConversationStore{
		conversations: map[string]workspace.Conversation{},
		messages:      map[string][]workspace.ConversationMessage{},
		sources:       map[string]string{},
		tasks:         map[string][]workspace.ConversationTask{},
		turns:         map[string]workspace.ConversationTurn{},
		turnByMessage: map[string]string{},
		workTasks:     map[string]workspace.Task{},
		runs:          map[string]workspace.Run{},
	}
}

func (s *memoryConversationStore) CreateConversation(_ context.Context, c *workspace.Conversation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.conversations[c.ID]; exists {
		return workspace.ErrConflict
	}
	c.Status = "active"
	c.ContextVersion = 1
	s.conversations[c.ID] = *c
	return nil
}

func (s *memoryConversationStore) GetConversation(_ context.Context, id string) (workspace.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.conversations[id]
	if !ok {
		return workspace.Conversation{}, workspace.ErrNotFound
	}
	return c, nil
}

func (s *memoryConversationStore) BindConversationSource(context.Context, string, string, string, string) error {
	return nil
}

func (s *memoryConversationStore) AppendConversationMessage(_ context.Context, m *workspace.ConversationMessage) (workspace.ConversationMessage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.conversations[m.ConversationID]
	if !ok {
		return workspace.ConversationMessage{}, false, workspace.ErrNotFound
	}
	if m.Source != "" && m.SourceMessageID != "" {
		key := m.OrganizationID + ":" + m.Source + ":" + m.SourceMessageID
		if id := s.sources[key]; id != "" {
			for _, existing := range s.messages[c.ID] {
				if existing.ID == id {
					return existing, true, nil
				}
			}
			return workspace.ConversationMessage{}, false, workspace.ErrConflict
		}
		s.sources[key] = m.ID
	}
	c.LastMessageSequence++
	s.conversations[c.ID] = c
	m.Sequence = c.LastMessageSequence
	m.Status = "persisted"
	s.messages[c.ID] = append(s.messages[c.ID], *m)
	return *m, false, nil
}

func (s *memoryConversationStore) AppendConversationTurnResponse(_ context.Context, turnID string, response *workspace.ConversationMessage) (workspace.ConversationMessage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.conversations[response.ConversationID]
	if !ok {
		return workspace.ConversationMessage{}, false, workspace.ErrNotFound
	}
	if response.Source != "" && response.SourceMessageID != "" {
		key := response.OrganizationID + ":" + response.Source + ":" + response.SourceMessageID
		if id := s.sources[key]; id != "" {
			for _, existing := range s.messages[c.ID] {
				if existing.ID == id {
					return existing, true, nil
				}
			}
			return workspace.ConversationMessage{}, false, workspace.ErrConflict
		}
		s.sources[key] = response.ID
	}
	c.LastMessageSequence++
	s.conversations[c.ID] = c
	response.Sequence = c.LastMessageSequence
	response.Status = "completed"
	s.messages[c.ID] = append(s.messages[c.ID], *response)
	for i := range s.messages[c.ID] {
		if s.messages[c.ID][i].ID == turnID {
			s.messages[c.ID][i].Status = "completed"
		}
	}
	return *response, false, nil
}

func (s *memoryConversationStore) ListConversationMessages(_ context.Context, conversationID string, after int64, limit int) ([]workspace.ConversationMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var result []workspace.ConversationMessage
	for _, m := range s.messages[conversationID] {
		if m.Sequence > after && workspace.IsActiveConversationMessage(m) {
			result = append(result, m)
		}
		if limit > 0 && len(result) >= limit {
			break
		}
	}
	return result, nil
}

func (s *memoryConversationStore) ListAllConversationMessages(_ context.Context, conversationID string, after int64, limit int) ([]workspace.ConversationMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var result []workspace.ConversationMessage
	for _, m := range s.messages[conversationID] {
		if m.Sequence > after {
			result = append(result, m)
		}
		if limit > 0 && len(result) >= limit {
			break
		}
	}
	return result, nil
}

// UpdateConversationMessageContent переписывает текст сообщения человека.
func (s *memoryConversationStore) UpdateConversationMessageContent(_ context.Context, conversationID, messageID, ownerID string, content json.RawMessage) (workspace.ConversationMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Те же проверки, что в настоящем хранилище: испорченное содержимое и
	// правка чужого/агентского сообщения не принимаются.
	if len(content) == 0 || !json.Valid(content) {
		return workspace.ConversationMessage{}, errors.New("message content must be valid JSON")
	}
	for i, m := range s.messages[conversationID] {
		if m.ID != messageID {
			continue
		}
		if m.SenderType != "human" {
			return workspace.ConversationMessage{}, workspace.ErrMessageNotEditable
		}
		if ownerID != "" && m.SenderID != "" && m.SenderID != ownerID {
			return workspace.ConversationMessage{}, workspace.ErrMessageNotEditable
		}
		m.Content = content
		m.Status = workspace.MessageStatusEdited
		s.messages[conversationID][i] = m
		return m, nil
	}
	return workspace.ConversationMessage{}, workspace.ErrMessageNotEditable
}

// SupersedeConversationMessagesAfter выводит хвост из активной ветки.
func (s *memoryConversationStore) SupersedeConversationMessagesAfter(_ context.Context, conversationID string, sequence int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	superseded := 0
	for i, m := range s.messages[conversationID] {
		if m.Sequence <= sequence || m.Status == workspace.MessageStatusSuperseded {
			continue
		}
		m.Status = workspace.MessageStatusSuperseded
		s.messages[conversationID][i] = m
		superseded++
	}
	return superseded, nil
}

func (s *memoryConversationStore) GetConversationMessage(_ context.Context, conversationID, messageID string) (workspace.ConversationMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, message := range s.messages[conversationID] {
		if message.ID == messageID {
			return message, nil
		}
	}
	return workspace.ConversationMessage{}, workspace.ErrNotFound
}

func (s *memoryConversationStore) TryAcquireConversationTurn(context.Context, string, int64) (func(), bool, error) {
	return func() {}, true, nil
}

func (s *memoryConversationStore) GetTask(_ context.Context, id string) (workspace.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.workTasks[id]
	if !ok {
		return workspace.Task{}, workspace.ErrNotFound
	}
	return task, nil
}

func (s *memoryConversationStore) GetRun(_ context.Context, id string) (workspace.Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, ok := s.runs[id]
	if !ok {
		return workspace.Run{}, workspace.ErrNotFound
	}
	return run, nil
}

// ---- Conversation Turn 2.0 (the claim/lease ledger) ----

func (s *memoryConversationStore) CreateConversationTurn(_ context.Context, t *workspace.ConversationTurn) (workspace.ConversationTurn, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := t.ConversationID + "\x00" + t.MessageID
	if id := s.turnByMessage[key]; id != "" {
		return s.turns[id], false, nil
	}
	if t.Status == "" {
		t.Status = workspace.TurnQueued
	}
	now := time.Now().UTC()
	t.CreatedAt, t.UpdatedAt = now, now
	s.turns[t.ID] = *t
	s.turnByMessage[key] = t.ID
	return *t, true, nil
}

func (s *memoryConversationStore) GetConversationTurn(_ context.Context, id string) (workspace.ConversationTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.turns[id]
	if !ok {
		return workspace.ConversationTurn{}, workspace.ErrNotFound
	}
	return t, nil
}

func (s *memoryConversationStore) GetConversationTurnByMessage(_ context.Context, conversationID, messageID string) (workspace.ConversationTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.turnByMessage[conversationID+"\x00"+messageID]
	t, ok := s.turns[id]
	if !ok {
		return workspace.ConversationTurn{}, workspace.ErrNotFound
	}
	return t, nil
}

func (s *memoryConversationStore) ClaimConversationTurn(_ context.Context, turnID, worker string, lease time.Duration) (workspace.ConversationTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.turns[turnID]
	if !ok {
		return workspace.ConversationTurn{}, workspace.ErrNotFound
	}
	now := time.Now().UTC()
	claimable := t.Status == workspace.TurnQueued || t.Status == workspace.TurnRetryableFailed ||
		(t.Status == workspace.TurnProcessing && t.LeaseUntil != nil && t.LeaseUntil.Before(now))
	if !claimable {
		return workspace.ConversationTurn{}, workspace.ErrNotFound
	}
	t.Status = workspace.TurnProcessing
	t.LeaseOwner = worker
	until := now.Add(lease)
	t.LeaseUntil = &until
	t.Attempt++
	if t.StartedAt == nil {
		t.StartedAt = &now
	}
	t.UpdatedAt = now
	s.turns[turnID] = t
	return t, nil
}

func (s *memoryConversationStore) RenewConversationTurnLease(_ context.Context, turnID, worker string, lease time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.turns[turnID]
	if !ok || t.Status != workspace.TurnProcessing || t.LeaseOwner != worker {
		return workspace.ErrNotFound
	}
	until := time.Now().UTC().Add(lease)
	t.LeaseUntil = &until
	s.turns[turnID] = t
	return nil
}

func (s *memoryConversationStore) CompleteConversationTurnResponse(ctx context.Context, turnID string, response *workspace.ConversationMessage) (workspace.ConversationMessage, bool, error) {
	created, duplicate, err := s.AppendConversationTurnResponse(ctx, response.ParentMessageID, response)
	if err != nil {
		return created, duplicate, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.turns[turnID]; ok {
		now := time.Now().UTC()
		t.Status = workspace.TurnCompleted
		t.CompletedAt = &now
		t.LeaseOwner, t.LeaseUntil = "", nil
		s.turns[turnID] = t
	}
	return created, duplicate, nil
}

func (s *memoryConversationStore) FailConversationTurn(_ context.Context, turnID, status, lastError string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.turns[turnID]
	if !ok || (t.Status != workspace.TurnProcessing && t.Status != workspace.TurnQueued) {
		return workspace.ErrNotFound
	}
	t.Status = status
	t.LastError = lastError
	t.LeaseOwner, t.LeaseUntil = "", nil
	s.turns[turnID] = t
	return nil
}

func (s *memoryConversationStore) SetConversationMessageStatus(_ context.Context, id, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for conversationID, messages := range s.messages {
		for i := range messages {
			if messages[i].ID == id {
				// Вытесненное правкой сообщение защищено — как в workspace.Store:
				// запоздалая запись умирающего хода не воскресит его.
				if messages[i].Status == workspace.MessageStatusSuperseded {
					return workspace.ErrNotFound
				}
				messages[i].Status = status
				s.messages[conversationID] = messages
				return nil
			}
		}
	}
	return workspace.ErrNotFound
}

func (s *memoryConversationStore) LinkConversationTask(_ context.Context, conversationID, _, taskID, runID, projectID, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.tasks[conversationID] {
		if s.tasks[conversationID][i].TaskID == taskID {
			s.tasks[conversationID][i].RunID, s.tasks[conversationID][i].ProjectID, s.tasks[conversationID][i].Status = runID, projectID, status
			return nil
		}
	}
	s.tasks[conversationID] = append(s.tasks[conversationID], workspace.ConversationTask{
		ConversationID: conversationID, TaskID: taskID, RunID: runID, ProjectID: projectID, Status: status,
	})
	return nil
}

func (s *memoryConversationStore) ListConversationTasks(_ context.Context, conversationID string) ([]workspace.ConversationTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tasks[conversationID], nil
}

func (s *memoryConversationStore) ListConversationInteractions(context.Context, string) ([]workspace.ConversationInteraction, error) {
	return nil, nil
}

func (s *memoryConversationStore) FindConversationTaskByRunID(_ context.Context, runID string) (workspace.ConversationTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, links := range s.tasks {
		for _, link := range links {
			if link.RunID == runID {
				return link, nil
			}
		}
	}
	return workspace.ConversationTask{}, workspace.ErrNotFound
}

func (s *memoryConversationStore) AttachConversationLead(context.Context, string, string, string) error {
	return nil
}

func (s *memoryConversationStore) SetConversationMetadataKey(_ context.Context, conversationID, key string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	conv, ok := s.conversations[conversationID]
	if !ok {
		return workspace.ErrNotFound
	}
	meta := map[string]any{}
	_ = json.Unmarshal(conv.Metadata, &meta)
	meta[key] = value
	raw, _ := json.Marshal(meta)
	conv.Metadata = raw
	s.conversations[conversationID] = conv
	return nil
}

func newConversationServer(t *testing.T, store *memoryConversationStore, runner conversationTurnRunner) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("writer:alice:writer:*;other:bob:writer:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterConversationRoutes(mux, gate, store, nil, nil, runner)
	return httptest.NewServer(gate.Authenticate(mux))
}

// TestConversationRouteEndpointRunsCascade pins the /route contract after
// the assistant-first refactoring (docs/conversational-runtime-refactoring.md
// §4, §11.5): the compatibility endpoint answers ONE decision — the Lead
// turn — for every message. Explicit work verbs, attachments and active tasks
// no longer change the route (the old deterministic kick and lead-first
// levels are gone); escalation is the Lead's decision inside its turn.
func TestConversationRouteEndpointRunsCascade(t *testing.T) {
	store := newMemoryConversationStore()
	server := newConversationServer(t, store, nil)
	defer server.Close()

	create, err := http.NewRequest(http.MethodPost, server.URL+"/v1/conversations", strings.NewReader(`{"id":"conv-route","agent_id":"lead"}`))
	require.NoError(t, err)
	create.Header.Set("Authorization", "Bearer writer")
	create.Header.Set("Content-Type", "application/json")
	created, err := server.Client().Do(create)
	require.NoError(t, err)
	created.Body.Close()
	require.Equal(t, http.StatusCreated, created.StatusCode)

	route := func(text string) (string, string) {
		req, requestErr := http.NewRequest(http.MethodPost, server.URL+"/v1/conversations/conv-route/route", strings.NewReader(`{"text":`+strconv.Quote(text)+`,"has_attachments":false}`))
		require.NoError(t, requestErr)
		req.Header.Set("Authorization", "Bearer writer")
		req.Header.Set("Content-Type", "application/json")
		response, requestErr := server.Client().Do(req)
		require.NoError(t, requestErr)
		defer response.Body.Close()
		require.Equal(t, http.StatusOK, response.StatusCode)
		var body struct {
			Execution   string `json:"execution"`
			RouterLevel string `json:"router_level"`
		}
		require.NoError(t, json.NewDecoder(response.Body).Decode(&body))
		return body.Execution, body.RouterLevel
	}

	// Assistant-first: mention-prefixed explicit verbs ride the Lead turn —
	// the escalation is the Lead's decision, never a regex verdict.
	execution, level := route("@saga:saga-cli-synapse-tenant-destroy-storage-report-cf89c1 Разберись в текущей ситуации")
	require.Equal(t, "assistant", execution)
	require.Equal(t, "assistant", level)

	// Неоднозначный императив — тоже ассистентский ход: ход с инструментами
	// сам решает — ответить, записать задачу в WorkOS или предложить запуск.
	execution, level = route("сделай отчёт по инциденту")
	require.Equal(t, "assistant", execution)
	require.Equal(t, "assistant", level)

	// Активная задача в разговоре — lead-first: продолжение обсуждения, без
	// классификации и без нового рана по каждому сообщению.
	link, err := http.NewRequest(http.MethodPost, server.URL+"/v1/conversations/conv-route/tasks", strings.NewReader(`{"task_id":"task-1","run_id":"run-1","project_id":"p","status":"active"}`))
	require.NoError(t, err)
	link.Header.Set("Authorization", "Bearer writer")
	link.Header.Set("Content-Type", "application/json")
	linked, err := server.Client().Do(link)
	require.NoError(t, err)
	linked.Body.Close()
	require.Equal(t, http.StatusAccepted, linked.StatusCode)

	// Активная задача больше не меняет маршрут: продолжение темы — тот же
	// Lead-ход (lead-first уровень удалён).
	execution, level = route("и ещё вот что по этой теме")
	require.Equal(t, "assistant", execution)
	require.Equal(t, "assistant", level)
}

func TestConversationAPIStoresAndAnswersDirectTurnIdempotently(t *testing.T) {
	store := newMemoryConversationStore()
	runs := 0
	server := newConversationServer(t, store, func(_ context.Context, _ workspace.Conversation, history []workspace.ConversationMessage, _ string) (string, error) {
		runs++
		require.Len(t, history, 1)
		return "Привет!", nil
	})
	defer server.Close()

	create, err := http.NewRequest(http.MethodPost, server.URL+"/v1/conversations", strings.NewReader(`{"id":"conv-1","agent_id":"lead"}`))
	require.NoError(t, err)
	create.Header.Set("Authorization", "Bearer writer")
	create.Header.Set("Content-Type", "application/json")
	created, err := server.Client().Do(create)
	require.NoError(t, err)
	created.Body.Close()
	require.Equal(t, http.StatusCreated, created.StatusCode)

	post := func() *http.Response {
		req, requestErr := http.NewRequest(http.MethodPost, server.URL+"/v1/conversations/conv-1/messages", strings.NewReader(`{"id":"client-msg-1","content":{"text":"Привет"}}`))
		require.NoError(t, requestErr)
		req.Header.Set("Authorization", "Bearer writer")
		req.Header.Set("Content-Type", "application/json")
		response, requestErr := server.Client().Do(req)
		require.NoError(t, requestErr)
		return response
	}
	// 202 приходит сразу: модель исполняется горутиной, не внутри запроса.
	first := post()
	defer first.Body.Close()
	require.Equal(t, http.StatusAccepted, first.StatusCode)
	var firstBody struct {
		Message workspace.ConversationMessage `json:"message"`
	}
	require.NoError(t, json.NewDecoder(first.Body).Decode(&firstBody))
	require.Equal(t, int64(1), firstBody.Message.Sequence)
	require.Equal(t, "queued", firstBody.Message.Status)

	// Ответ дозревает асинхронно: опрашиваем durable-хранилище, как это
	// делает UI после done стрима.
	require.Eventually(t, func() bool {
		messages, listErr := store.ListConversationMessages(context.Background(), "conv-1", 0, 50)
		require.NoError(t, listErr)
		for _, candidate := range messages {
			if candidate.ParentMessageID == "client-msg-1" && candidate.SenderType == "agent" {
				return candidate.Status == "completed" && conversationMessageText(candidate.Content) == "Привет!"
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond, "the detached turn must commit the answer")
	turn, getErr := store.GetConversationMessage(context.Background(), "conv-1", "client-msg-1")
	require.NoError(t, getErr)
	require.Equal(t, "completed", turn.Status, "answer and completion commit atomically")

	// Повтор POST видит durable-ответ и возвращает его без нового вызова модели.
	second := post()
	defer second.Body.Close()
	require.Equal(t, http.StatusOK, second.StatusCode)
	var secondBody struct {
		Response workspace.ConversationMessage `json:"response"`
	}
	require.NoError(t, json.NewDecoder(second.Body).Decode(&secondBody))
	require.Equal(t, "client-msg-1", secondBody.Response.ParentMessageID)
	require.Equal(t, "Привет!", conversationMessageText(secondBody.Response.Content))
	require.Equal(t, 1, runs, "a retry must reuse the committed response")
}

// Зомби-ход (рестарт процесса между записью ответа и штампом статуса: ответ
// долговечен, human-сообщение навсегда 'processing') лечится recovery-сканом
// без повторного вызова модели — ровно сценарий блокировки разговоров 30.11.
func TestWebTurnRecoveryCompletesResponseBackedZombie(t *testing.T) {
	store := newMemoryConversationStore()
	runs := 0
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-z", OwnerID: "alice", AgentID: "lead"}))
	_, _, err := store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "zombie-1", ConversationID: "conv-z", SenderType: "human", Source: "workspace_chat",
		Status: "processing", Content: json.RawMessage(`{"text":"вопрос"}`),
	})
	require.NoError(t, err)
	_, _, err = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "resp-1", ConversationID: "conv-z", ParentMessageID: "zombie-1", SenderType: "agent",
		Source: "workspace_chat_response", SourceMessageID: "zombie-1", Status: "completed",
		Content: json.RawMessage(`{"text":"ответ"}`),
	})
	require.NoError(t, err)

	dispatcher := &webTurnDispatcher{store: store, log: slog.Default(), turn: func(context.Context, workspace.Conversation, []workspace.ConversationMessage, string) (string, error) {
		runs++
		return "не должен вызываться", nil
	}}
	dispatcher.recoverStaleTurn(workspace.ConversationMessage{
		ID: "zombie-1", ConversationID: "conv-z", Sequence: 1, SenderType: "human", Source: "workspace_chat",
	})
	turn, getErr := store.GetConversationMessage(context.Background(), "conv-z", "zombie-1")
	require.NoError(t, getErr)
	require.Equal(t, "completed", turn.Status, "the durable response heals the zombie status")
	require.Equal(t, 0, runs, "recovery must not pay for a model call")
}

// Остановка хода пользователем (§13.1 «отмена пользователем»): вызов
// модели в полёте обрывается кнопкой STOP, ход паркуется терминально —
// recovery-скан никогда не передёргивает остановленный ход. Инцидент
// 2026-12-05: «зацикленную» генерацию нельзя было остановить из чата.
func TestWebTurnUserCancelParksTheTurn(t *testing.T) {
	store := newMemoryConversationStore()
	conversation := workspace.Conversation{ID: "conv-stop", OwnerID: "alice", AgentID: "lead"}
	require.NoError(t, store.CreateConversation(context.Background(), &conversation))
	message, _, err := store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "msg-stop", ConversationID: "conv-stop", SenderType: "human", Source: "workspace_chat",
		Status: "received", Content: json.RawMessage(`{"text":"долго думает"}`),
	})
	require.NoError(t, err)
	started := make(chan struct{})
	dispatcher := &webTurnDispatcher{store: store, log: slog.Default(), turn: func(ctx context.Context, _ workspace.Conversation, _ []workspace.ConversationMessage, _ string) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}}
	go dispatcher.runTurn(conversation, message)

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the turn never started")
	}
	require.True(t, dispatcher.cancelTurn("conv-stop", "msg-stop"), "an in-flight turn is cancellable")
	require.Eventually(t, func() bool {
		row, err := store.GetConversationMessage(context.Background(), "conv-stop", "msg-stop")
		return err == nil && row.Status == "cancelled"
	}, 5*time.Second, 10*time.Millisecond, "the stopped message parks as cancelled")
	turn, err := store.GetConversationTurnByMessage(context.Background(), "conv-stop", "msg-stop")
	require.NoError(t, err)
	require.Equal(t, workspace.TurnFailed, turn.Status, "a cancelled turn is terminal — recovery must not redrive it")
	require.Eventually(t, func() bool {
		return !dispatcher.cancelTurn("conv-stop", "msg-stop")
	}, 5*time.Second, 10*time.Millisecond, "an already finished turn reports honestly: not cancellable")
}

func TestResolveConversationIntentIsAssistantFirst(t *testing.T) {
	// Assistant-first (docs/conversational-runtime-refactoring.md §4): no
	// message wording and no attachment flag changes the route — the Lead
	// judges the intent inside its own turn.
	for _, text := range []string{
		"What does this error mean?",
		"Пожалуйста, реализуй новый endpoint",
		"Разберись в текущей ситуации и почини это",
	} {
		decision := resolveConversationIntent("c-1", text, false)
		require.Equal(t, "question", decision.Intent)
		require.Equal(t, "assistant", decision.Execution)
		require.Equal(t, ConversationTarget{Type: "conversation", ID: "c-1"}, decision.Target)
	}
	attachment := resolveConversationIntent("c-1", "", true)
	require.Equal(t, "assistant", attachment.Execution)
}

func TestConversationTokenStreamRequiresOwnedHumanMessageAndReplaysCompletion(t *testing.T) {
	store := newMemoryConversationStore()
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-stream", OwnerID: "alice"}))
	_, _, err := store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: "human-stream", ConversationID: "conv-stream", SenderType: "human", Content: json.RawMessage(`{"text":"hello"}`),
	})
	require.NoError(t, err)
	tokens := kernelagent.NewTokenBus()
	tokens.Publish(conversationTokenStreamKey("conv-stream", "human-stream"), 1, "hello", "")
	tokens.Close(conversationTokenStreamKey("conv-stream", "human-stream"))
	gate, err := controlplane.NewGate("writer:alice:writer:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterConversationRoutes(mux, gate, store, nil, tokens, nil)
	server := httptest.NewServer(gate.Authenticate(mux))
	defer server.Close()

	req, err := http.NewRequest(http.MethodGet, server.URL+"/v1/conversations/conv-stream/messages/human-stream/stream", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer writer")
	response, err := server.Client().Do(req)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Contains(t, string(body), "event: done")
}

func TestConversationAPIReturnsForbiddenForAnotherOwner(t *testing.T) {
	store := newMemoryConversationStore()
	server := newConversationServer(t, store, nil)
	defer server.Close()

	create, err := http.NewRequest(http.MethodPost, server.URL+"/v1/conversations", strings.NewReader(`{"id":"private","agent_id":"lead"}`))
	require.NoError(t, err)
	create.Header.Set("Authorization", "Bearer writer")
	create.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(create)
	require.NoError(t, err)
	response.Body.Close()
	require.Equal(t, http.StatusCreated, response.StatusCode)

	read, err := http.NewRequest(http.MethodGet, server.URL+"/v1/conversations/private", nil)
	require.NoError(t, err)
	read.Header.Set("Authorization", "Bearer other")
	response, err = server.Client().Do(read)
	require.NoError(t, err)
	response.Body.Close()
	require.Equal(t, http.StatusForbidden, response.StatusCode)
}

// TestWebTurnAnswerLandsVerbatim: с упразднением маркера DISPATCH_TASK
// (docs/conversational-runtime-refactoring.md §12.5) ответ сохраняется как
// есть — без вырезания строк и без метаданных диспетча. Старые сообщения с
// dispatch_task остаются в истории, новые их не создают.
// Every channel renders attachments identically (docs/conversational-
// runtime-refactoring.md §12.5): the transcript line carries text plus the
// transport's file JSON — the model reads files as data, exactly as the
// matrix path always did.
func TestConversationMessageWithFilesRendersAttachments(t *testing.T) {
	plain := workspace.ConversationMessage{Content: json.RawMessage(`{"text":"привет"}`)}
	require.Equal(t, "привет", conversationMessageWithFiles(plain))
	withFiles := workspace.ConversationMessage{
		Content:     json.RawMessage(`{"text":"смотри"}`),
		Attachments: json.RawMessage(`[{"Name":"a.txt","Ref":"mxc://hs/file-a"}]`),
	}
	line := conversationMessageWithFiles(withFiles)
	require.Contains(t, line, "смотри")
	require.Contains(t, line, "Вложения (JSON):")
	require.Contains(t, line, "a.txt")
	emptyFiles := workspace.ConversationMessage{Content: json.RawMessage(`{"text":"только текст"}`), Attachments: json.RawMessage(`[]`)}
	require.Equal(t, "только текст", conversationMessageWithFiles(emptyFiles))
}

func TestWebTurnAnswerLandsVerbatim(t *testing.T) {
	store := newMemoryConversationStore()
	server := newConversationServer(t, store, func(_ context.Context, _ workspace.Conversation, history []workspace.ConversationMessage, _ string) (string, error) {
		require.Len(t, history, 1)
		return "Короткий ответ без инструментов.", nil
	})
	defer server.Close()

	create, err := http.NewRequest(http.MethodPost, server.URL+"/v1/conversations", strings.NewReader(`{"id":"conv-dt","agent_id":"lead"}`))
	require.NoError(t, err)
	create.Header.Set("Authorization", "Bearer writer")
	create.Header.Set("Content-Type", "application/json")
	created, err := server.Client().Do(create)
	require.NoError(t, err)
	created.Body.Close()
	require.Equal(t, http.StatusCreated, created.StatusCode)

	post, err := http.NewRequest(http.MethodPost, server.URL+"/v1/conversations/conv-dt/messages", strings.NewReader(`{"id":"msg-dt","content":{"text":"разберись с прокси"}}`))
	require.NoError(t, err)
	post.Header.Set("Authorization", "Bearer writer")
	post.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(post)
	require.NoError(t, err)
	response.Body.Close()
	require.Equal(t, http.StatusAccepted, response.StatusCode)

	require.Eventually(t, func() bool {
		messages, listErr := store.ListConversationMessages(context.Background(), "conv-dt", 0, 50)
		require.NoError(t, listErr)
		for _, candidate := range messages {
			if candidate.ParentMessageID != "msg-dt" || candidate.SenderType != "agent" {
				continue
			}
			if candidate.Status != "completed" {
				return false
			}
			if conversationMessageText(candidate.Content) != "Короткий ответ без инструментов." {
				t.Logf("the answer was rewritten in transit: %q", conversationMessageText(candidate.Content))
				return false
			}
			if len(candidate.Metadata) > 0 && string(candidate.Metadata) != "null" && string(candidate.Metadata) != "{}" {
				t.Logf("no dispatch metadata on new answers: %s", candidate.Metadata)
				return false
			}
			return true
		}
		return false
	}, 5*time.Second, 20*time.Millisecond, "the answer must land verbatim, without dispatch metadata")
}
