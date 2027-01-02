package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

// fakeConversationInboundStore wraps the legacy inbound fake with the
// conversation-runtime surfaces. It must stay a DISTINCT type from
// fakeInboundStore: adding conversation methods to the legacy fake would
// silently route the intake regression suite through the runtime-first
// dispatch instead of the intake pipeline it pins.
type fakeConversationInboundStore struct {
	*fakeInboundStore

	mu            sync.Mutex
	conversations map[string]workspace.Conversation
	bindings      map[string]string // "channel\x00chatID" -> conversation id
	messages      map[string][]workspace.ConversationMessage
	agents        map[string]workspace.Agent
	tasks         map[string][]workspace.ConversationTask
	outbox        []*workspace.ConversationOutboxEvent
	statusLog     []string
	shadow        []*workspace.RouterShadowRow
}

type matrixAnswerStore struct {
	*fakeConversationInboundStore
	open          []workspace.HumanRequest
	exact         map[string]workspace.HumanRequest
	boundQuestion string
}

func (s *matrixAnswerStore) BindMatrixAnswerToQuestion(_ context.Context, _, _, questionID string) error {
	s.boundQuestion = questionID
	return nil
}

func (s *matrixAnswerStore) GetHumanRequest(_ context.Context, questionID string) (workspace.HumanRequest, error) {
	for _, ask := range s.exact {
		if ask.ID == questionID {
			return ask, nil
		}
	}
	return workspace.HumanRequest{}, workspace.ErrNotFound
}

func (s *matrixAnswerStore) FindMatrixHumanRequestByEvent(_ context.Context, owner, event string) (workspace.HumanRequest, error) {
	ask, found := s.exact[event]
	if !found || ask.ResolvedUser != owner {
		return workspace.HumanRequest{}, workspace.ErrNotFound
	}
	return ask, nil
}

func (s *matrixAnswerStore) ListOpenMatrixHumanRequests(context.Context, string, string, string) ([]workspace.HumanRequest, error) {
	return s.open, nil
}

func (s *matrixAnswerStore) AnswerHumanRequest(context.Context, string, string, string) (workspace.HumanRequest, bool, error) {
	return workspace.HumanRequest{}, false, nil
}

func TestMatrixExpiredQuestionRequiresRestatedContextAndNewApproval(t *testing.T) {
	ctx := context.Background()
	conversation := workspace.Conversation{ID: "conversation", OwnerID: "owner"}
	task := workspace.ConversationTask{RunID: "run", TaskID: "task", ProjectID: "project", Status: "active"}
	fake := newFakeConversationInboundStore()
	fake.tasks[conversation.ID] = []workspace.ConversationTask{task}
	old := workspace.HumanRequest{ID: "old", MatrixConversationID: conversation.ID, RunID: task.RunID,
		ProjectID: task.ProjectID, ResolvedUser: conversation.OwnerID, Status: workspace.HumanStatusDelivered,
		MatrixApprovalHash: "old-version", CreatedAt: time.Now().Add(-workspace.MatrixBodyRetention)}
	store := &matrixAnswerStore{fakeConversationInboundStore: fake, exact: map[string]workspace.HumanRequest{"$old": old}}
	var signals []agent.Approval
	loop := &channelInboundLoop{
		store: store,
		resolveRun: func(context.Context, string, string) (workspace.Run, error) {
			return workspace.Run{ID: task.RunID, TaskID: task.TaskID, ProjectID: task.ProjectID, Status: "running"}, nil
		},
		signal: func(_ context.Context, _ string, approval agent.Approval) error {
			signals = append(signals, approval)
			return nil
		},
	}
	reply := func(event, body string) string {
		t.Helper()
		content, err := json.Marshal(map[string]string{"text": body})
		require.NoError(t, err)
		metadata, err := json.Marshal(map[string]string{"reply_to": event})
		require.NoError(t, err)
		answer, err := loop.routeMatrixHumanAnswer(ctx, store, conversation, workspace.ConversationMessage{
			Content: content, Metadata: metadata, SourceThreadID: "$root",
		})
		require.NoError(t, err)
		return answer
	}
	// Старое «да» не создаёт даже отрицательного сигнала.
	require.Contains(t, reply("$old", "да"), "Текст старого вопроса удалён")
	require.Empty(t, signals)
	require.Contains(t, reply("$old", "Уточнение: выгрузить отчёт за октябрь"), "Прежний вопрос закрыт")
	require.Len(t, signals, 1)
	require.Equal(t, old.ID, signals[0].OperationID)
	require.False(t, signals[0].Approved)
	require.Contains(t, signals[0].Reason, "выгрузить отчёт за октябрь")

	fresh := old
	fresh.ID, fresh.MatrixApprovalHash, fresh.CreatedAt = "new", "new-version", time.Now()
	store.exact["$new"] = fresh
	require.Contains(t, reply("$new", "да"), "Ответ передан")
	require.Len(t, signals, 2)
	require.Equal(t, fresh.ID, signals[1].OperationID)
	require.True(t, signals[1].Approved)
}

func TestMatrixQuestionsBindSingleOpenAndRequireExactReplyWhenAmbiguous(t *testing.T) {
	conversation := workspace.Conversation{ID: "conversation-a", OwnerID: "owner"}
	task := workspace.ConversationTask{ConversationID: conversation.ID, RunID: "run-a", TaskID: "task-a", ProjectID: "project", Status: "active"}
	store := &matrixAnswerStore{fakeConversationInboundStore: newFakeConversationInboundStore()}
	store.tasks[conversation.ID] = []workspace.ConversationTask{task}
	first := workspace.HumanRequest{ID: "first", MatrixConversationID: conversation.ID, RunID: task.RunID,
		ProjectID: task.ProjectID, ResolvedUser: conversation.OwnerID, Status: workspace.HumanStatusDelivered}
	second := first
	second.ID, second.MatrixApprovalHash = "second", "version-2"
	foreign := second
	foreign.MatrixConversationID = "conversation-b"
	stale := second
	stale.Status = workspace.HumanStatusCancelled
	store.exact = map[string]workspace.HumanRequest{"$second": second, "$foreign": foreign, "$stale": stale}
	var signals []agent.Approval
	loop := &channelInboundLoop{
		store: store,
		resolveRun: func(context.Context, string, string) (workspace.Run, error) {
			return workspace.Run{ID: task.RunID, TaskID: task.TaskID, ProjectID: task.ProjectID, Status: "running"}, nil
		},
		signal: func(_ context.Context, _ string, approval agent.Approval) error {
			signals = append(signals, approval)
			return nil
		},
	}
	reply := func(replyTo string, open []workspace.HumanRequest) string {
		store.open = open
		metadata, err := json.Marshal(map[string]string{"reply_to": replyTo})
		require.NoError(t, err)
		answer, err := loop.routeMatrixHumanAnswer(context.Background(), store, conversation, workspace.ConversationMessage{
			SourceThreadID: "$root", Content: json.RawMessage(`{"text":"да"}`), Metadata: metadata,
		})
		require.NoError(t, err)
		return answer
	}
	// Два открытых вопроса: ответ без точного адреса неоднозначен.
	require.Contains(t, reply("", []workspace.HumanRequest{first, second}), "Укажите")
	require.Contains(t, reply("$root", []workspace.HumanRequest{first, second}), "Укажите")
	// Чужой тред и закрытый вопрос различаются точным поиском события.
	require.Contains(t, reply("$foreign", nil), "том треде")
	require.Contains(t, reply("$stale", nil), "недействителен")
	require.Empty(t, signals)
	// Один открытый вопрос треда отвечает без точного Reply: клиенты Matrix
	// в fallback указывают корень треда, а не сообщение вопроса.
	require.Contains(t, reply("$root", []workspace.HumanRequest{second}), "передан")
	require.Equal(t, []agent.Approval{{OperationID: "second", ArgumentsHash: "version-2", ActorID: "owner", Approved: true, Response: "да"}}, signals)
	require.Equal(t, second.ID, store.boundQuestion)
	// Прямой Reply на закрытый вопрос не становится новым ходом.
	second.Status = workspace.HumanStatusAnswered
	store.exact = map[string]workspace.HumanRequest{"$second": second}
	answer, err := loop.routeMatrixHumanAnswer(context.Background(), store, conversation, workspace.ConversationMessage{
		SourceThreadID: "$root", Content: json.RawMessage(`{"text":"да"}`), Metadata: json.RawMessage(`{"matrix_question_id":"second"}`),
	})
	require.NoError(t, err)
	require.Contains(t, answer, "закрыт")
	require.Len(t, signals, 1)
}

// Инцидент 30.11: вопрос-форма (options + schema) доставлен в тред, клиент
// Matrix ставит в Reply fallback на корень треда — точная адресация недостижима.
// Ответ на корень доходит до единственного открытого вопроса: JSON по схеме
// передаётся, свободный текст получает инструкцию вместо отказа в адресации.
func TestMatrixFormQuestionAnswersAtThreadRoot(t *testing.T) {
	conversation := workspace.Conversation{ID: "conversation-f", OwnerID: "owner"}
	task := workspace.ConversationTask{ConversationID: conversation.ID, RunID: "run-f", TaskID: "task-f", ProjectID: "project", Status: "active"}
	store := &matrixAnswerStore{fakeConversationInboundStore: newFakeConversationInboundStore()}
	store.tasks[conversation.ID] = []workspace.ConversationTask{task}
	ask := workspace.HumanRequest{ID: "form", MatrixConversationID: conversation.ID, RunID: task.RunID,
		ProjectID: task.ProjectID, ResolvedUser: conversation.OwnerID, Status: workspace.HumanStatusDelivered,
		Options: []string{"Только отчёт", "Полная чистка"},
		Schema:  json.RawMessage(`{"type":"object","required":["scope"],"properties":{"scope":{"enum":["report-only","full-cleanup"],"type":"string"}}}`)}
	store.exact = map[string]workspace.HumanRequest{"$form": ask}
	var signals []agent.Approval
	loop := &channelInboundLoop{
		store: store,
		resolveRun: func(context.Context, string, string) (workspace.Run, error) {
			return workspace.Run{ID: task.RunID, TaskID: task.TaskID, ProjectID: task.ProjectID, Status: "running"}, nil
		},
		signal: func(_ context.Context, _ string, approval agent.Approval) error {
			signals = append(signals, approval)
			return nil
		},
	}
	send := func(text string) string {
		store.open = []workspace.HumanRequest{ask}
		metadata, err := json.Marshal(map[string]string{"reply_to": "$root"})
		require.NoError(t, err)
		content, err := json.Marshal(map[string]string{"text": text})
		require.NoError(t, err)
		answer, err := loop.routeMatrixHumanAnswer(context.Background(), store, conversation, workspace.ConversationMessage{
			SourceThreadID: "$root", Content: content, Metadata: metadata,
		})
		require.NoError(t, err)
		return answer
	}
	require.Contains(t, send(`{"scope":"full-cleanup"}`), "передан")
	require.Equal(t, ask.ID, store.boundQuestion)
	require.Len(t, signals, 1)
	require.Contains(t, signals[0].Response, "full-cleanup")
	store.boundQuestion = ""
	require.Contains(t, send("не понял вопроса"), "JSON-объектом")
	require.Empty(t, store.boundQuestion)
	require.Len(t, signals, 1)
}

func TestMatrixReplyTargetsChildWorkflow(t *testing.T) {
	conversation := workspace.Conversation{ID: "conversation-a", OwnerID: "owner"}
	task := workspace.ConversationTask{ConversationID: conversation.ID, RunID: "run-a", TaskID: "task-a", ProjectID: "project", Status: "active"}
	store := &matrixAnswerStore{fakeConversationInboundStore: newFakeConversationInboundStore()}
	store.tasks[conversation.ID] = []workspace.ConversationTask{task}
	child := workspace.HumanRequest{ID: "child-question", MatrixConversationID: conversation.ID, RunID: "run-a/delegate/01",
		ProjectID: task.ProjectID, ResolvedUser: conversation.OwnerID, Status: workspace.HumanStatusDelivered}
	store.exact = map[string]workspace.HumanRequest{"$question": child}
	var target string
	var response string
	loop := &channelInboundLoop{
		store: store,
		resolveRun: func(_ context.Context, project, id string) (workspace.Run, error) {
			return workspace.Run{ID: id, TaskID: task.TaskID, ProjectID: project, Status: "running"}, nil
		},
		signal: func(_ context.Context, workflowID string, approval agent.Approval) error {
			target, response = workflowID, approval.Response
			return nil
		},
	}
	answer, err := loop.routeMatrixHumanAnswer(context.Background(), store, conversation, workspace.ConversationMessage{
		SourceThreadID: "$root", Content: json.RawMessage(`{"text":"Файл приложен"}`),
		Metadata: json.RawMessage(`{"reply_to":"$question"}`), Attachments: json.RawMessage(`[{"Ref":"mxc://hs/file-a","Name":"a.txt"}]`),
	})
	require.NoError(t, err)
	require.Contains(t, answer, "передан")
	require.Equal(t, workflowIDFor(loop.sourceID, task.ProjectID, child.RunID), target)
	require.Contains(t, response, "mxc://hs/file-a")
	require.Equal(t, child.ID, store.boundQuestion)
}

func TestMatrixFileKeepsThreadCaptionAndTransaction(t *testing.T) {
	var sent testSink
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			payload, err := io.ReadAll(r.Body)
			if err != nil || string(payload) != "report bytes" {
				t.Errorf("uploaded payload = %q, error = %v", payload, err)
			}
			_, _ = io.WriteString(w, `{"content_uri":"mxc://hs/report"}`)
		case http.MethodPut:
			var message struct {
				Body, Filename, URL string
				Relation            struct {
					Root string `json:"event_id"`
					Type string `json:"rel_type"`
				} `json:"m.relates_to"`
			}
			if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
				t.Error(err)
			}
			if message.Relation.Root != "$root-a" || message.Relation.Type != "m.thread" ||
				message.Body != "Отчёт" || message.Filename != "report.txt" || message.URL != "mxc://hs/report" {
				t.Errorf("unexpected file event: %+v", message)
			}
			sent.add(r.URL.Path)
			_, _ = io.WriteString(w, `{"event_id":"$file"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	poster := agent.ChannelDriverByTypePublic("matrix").(interface {
		SendFileWithTransaction(context.Context, *http.Client, map[string]string, string, string, string, agent.OutboundFile) (string, error)
	})
	settings := map[string]string{"homeserver": server.URL, "access_token": "test"}
	file := agent.OutboundFile{Name: "report.txt", Note: "Отчёт", Payload: []byte("report bytes")}
	for range 2 {
		receipt, err := poster.SendFileWithTransaction(context.Background(), server.Client(), settings, "!room:hs", "$root-a", "file-a", file)
		require.NoError(t, err)
		require.Equal(t, "$file", receipt)
	}
	require.Len(t, sent.all(), 2)
	require.Equal(t, sent.item(0), sent.item(1))
	require.True(t, strings.HasSuffix(sent.item(0), "/file-a"))
}

func newFakeConversationInboundStore() *fakeConversationInboundStore {
	return &fakeConversationInboundStore{
		fakeInboundStore: &fakeInboundStore{},
		conversations:    map[string]workspace.Conversation{},
		bindings:         map[string]string{},
		messages:         map[string][]workspace.ConversationMessage{},
		agents:           map[string]workspace.Agent{},
		tasks:            map[string][]workspace.ConversationTask{},
	}
}

func (s *fakeConversationInboundStore) CreateConversation(_ context.Context, c *workspace.Conversation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.conversations[c.ID]; exists {
		return workspace.ErrConflict
	}
	c.Status = "active"
	s.conversations[c.ID] = *c
	return nil
}

func (s *fakeConversationInboundStore) GetConversation(_ context.Context, id string) (workspace.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.conversations[id]
	if !ok {
		return workspace.Conversation{}, workspace.ErrNotFound
	}
	return c, nil
}

func (s *fakeConversationInboundStore) BindConversationSource(_ context.Context, _, source, chatID, conversationID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := source + "\x00" + chatID
	if existing, ok := s.bindings[key]; ok && existing != conversationID {
		return workspace.ErrConflict
	}
	s.bindings[key] = conversationID
	return nil
}

func (s *fakeConversationInboundStore) ResolveConversationSource(_ context.Context, _, source, chatID string) (workspace.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.bindings[source+"\x00"+chatID]
	if !ok {
		return workspace.Conversation{}, workspace.ErrNotFound
	}
	return s.conversations[id], nil
}

func (s *fakeConversationInboundStore) ConversationTransportSource(_ context.Context, conversationID string) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, id := range s.bindings {
		if id == conversationID {
			parts := strings.SplitN(key, "\x00", 2)
			return parts[0], parts[1], nil
		}
	}
	return "", "", workspace.ErrNotFound
}

func (s *fakeConversationInboundStore) AddConversationParticipant(context.Context, string, string, string) error {
	return nil
}

func (s *fakeConversationInboundStore) RecordRouterShadow(_ context.Context, row *workspace.RouterShadowRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shadow = append(s.shadow, row)
	return nil
}

func (s *fakeConversationInboundStore) AppendConversationMessage(_ context.Context, m *workspace.ConversationMessage) (workspace.ConversationMessage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.messages[m.ConversationID]
	for _, existing := range list {
		if existing.Source == m.Source && existing.SourceMessageID == m.SourceMessageID && m.SourceMessageID != "" {
			return existing, true, nil
		}
	}
	m.Sequence = int64(len(list) + 1)
	list = append(list, *m)
	s.messages[m.ConversationID] = list
	return *m, false, nil
}

func (s *fakeConversationInboundStore) AppendConversationMessageWithOutbox(_ context.Context, m *workspace.ConversationMessage, event *workspace.ConversationOutboxEvent) (workspace.ConversationMessage, bool, error) {
	appended, duplicate, err := s.AppendConversationMessage(context.Background(), m)
	if err == nil && !duplicate && event != nil {
		s.mu.Lock()
		s.outbox = append(s.outbox, event)
		s.mu.Unlock()
	}
	return appended, duplicate, err
}

func (s *fakeConversationInboundStore) ListConversationMessages(_ context.Context, conversationID string, after int64, limit int) ([]workspace.ConversationMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.messages[conversationID]
	result := make([]workspace.ConversationMessage, 0, len(list))
	for _, m := range list {
		if m.Sequence > after {
			result = append(result, m)
		}
		if len(result) >= limit {
			break
		}
	}
	return result, nil
}

func (s *fakeConversationInboundStore) TryAcquireConversationTurn(context.Context, string, int64) (func(), bool, error) {
	return func() {}, true, nil
}

func (s *fakeConversationInboundStore) SetConversationMessageStatus(_ context.Context, id, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for conversationID, list := range s.messages {
		for i := range list {
			if list[i].ID == id {
				s.messages[conversationID][i].Status = status
				s.statusLog = append(s.statusLog, id+"->"+status)
				return nil
			}
		}
	}
	return workspace.ErrNotFound
}

func (s *fakeConversationInboundStore) GetAgent(_ context.Context, id string) (workspace.Agent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.agents[id]
	if !ok {
		return workspace.Agent{}, workspace.ErrNotFound
	}
	return a, nil
}

func (s *fakeConversationInboundStore) LinkConversationTask(_ context.Context, conversationID, originMessageID, taskID, runID, projectID, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, task := range s.tasks[conversationID] {
		if task.TaskID == taskID {
			task.RunID, task.ProjectID, task.Status = runID, projectID, status
			s.tasks[conversationID][i] = task
			return nil
		}
	}
	s.tasks[conversationID] = append(s.tasks[conversationID], workspace.ConversationTask{
		ConversationID: conversationID, OriginMessageID: originMessageID, TaskID: taskID, RunID: runID, ProjectID: projectID, Status: status,
	})
	return nil
}

func (s *fakeConversationInboundStore) FinishMatrixConversationTask(_ context.Context, conversationID, taskID, runID, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, task := range s.tasks[conversationID] {
		if task.TaskID == taskID && task.RunID == runID && (task.Status == "starting" || task.Status == "active") {
			s.tasks[conversationID][i].Status = status
		}
	}
	return nil
}

func (s *fakeConversationInboundStore) FindConversationTaskByRunID(_ context.Context, runID string) (workspace.ConversationTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, list := range s.tasks {
		for _, task := range list {
			if task.RunID == runID {
				return task, nil
			}
		}
	}
	return workspace.ConversationTask{}, workspace.ErrNotFound
}

func (s *fakeConversationInboundStore) ListConversationTasks(_ context.Context, conversationID string) ([]workspace.ConversationTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tasks[conversationID], nil
}

func (s *fakeConversationInboundStore) ListActiveConversationTasks(_ context.Context, olderThan time.Duration, limit int) ([]workspace.ConversationTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := time.Now().UTC().Add(-olderThan)
	var out []workspace.ConversationTask
	for _, list := range s.tasks {
		for _, task := range list {
			// CreatedAt в фейке нулевой — «старее» любого отсечки, как ссылки
			// из прошлых запусков в живом хранилище.
			if task.Status == "active" && task.CreatedAt.Before(cutoff) {
				if limit > 0 && len(out) >= limit {
					return out, nil
				}
				out = append(out, task)
			}
		}
	}
	return out, nil
}

func (s *fakeConversationInboundStore) AttachConversationLead(context.Context, string, string, string) error {
	return nil
}

func (s *fakeConversationInboundStore) EnqueueConversationOutboxEvent(_ context.Context, e *workspace.ConversationOutboxEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.outbox = append(s.outbox, e)
	return nil
}

func (s *fakeConversationInboundStore) lastStatus(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, entry := range s.statusLog {
		if strings.HasPrefix(entry, id+"->") {
			return strings.TrimPrefix(entry, id+"->")
		}
	}
	return ""
}

func (s *fakeConversationInboundStore) enqueuedOutbox() []*workspace.ConversationOutboxEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*workspace.ConversationOutboxEvent(nil), s.outbox...)
}

func newConversationDispatchLoop(t *testing.T, server *httptest.Server, store *fakeConversationInboundStore, turn func(ctx context.Context, conversation workspace.Conversation, history []workspace.ConversationMessage, tokenKey string, directives []string) (string, error)) *channelInboundLoop {
	t.Helper()
	driver := matrixTestDriver(t)
	return &channelInboundLoop{
		driver:     driver,
		poller:     driver.Poller(),
		httpClient: server.Client(),
		settings: func(context.Context) (agent.ChannelSettings, error) {
			return agent.ChannelSettings{Channels: map[string]map[string]string{
				"matrix": {"homeserver": server.URL, "access_token": "tok"},
			}}, nil
		},
		store:    store,
		sourceID: "src",
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		turn:     turn,
	}
}

func dispatchMessage(text string) (agent.InboundMessage, workspace.InboundMessage) {
	message := agent.InboundMessage{Channel: "matrix", ID: "$m1", Sender: "@human:hs", ChatID: "!r1:hs", Text: text}
	row := workspace.InboundMessage{ID: workspace.InboundMessageID("matrix", "$m1"), Channel: "matrix", MessageID: "$m1", SenderRaw: "@human:hs", Room: "!r1:hs", SenderUserID: "u1"}
	return message, row
}

func TestChannelDispatchDirectTurnDeliversThroughOutbox(t *testing.T) {
	store := newFakeConversationInboundStore()
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", AgentID: "agent-1", OwnerID: "u1"}))
	require.NoError(t, store.BindConversationSource(context.Background(), "", "matrix", "!r1:hs", "conv-1"))
	store.agents["agent-1"] = workspace.Agent{ID: "agent-1", Enabled: true}
	var turnDirectives []string
	var turnText string
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, nil)
	loop := newConversationDispatchLoop(t, server, store, func(_ context.Context, _ workspace.Conversation, _ []workspace.ConversationMessage, _ string, directives []string) (string, error) {
		turnDirectives = directives
		turnText = "Готов ответить по существу"
		return turnText, nil
	})
	message, row := dispatchMessage("как продвигается сборка?")
	messageID := stableConversationMessageID("matrix", "!r1:hs", "$m1")
	// The persisted human message precedes the dispatch — production appends
	// it in persistChannelMessage before routing.
	_, _, _ = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: messageID, ConversationID: "conv-1", SenderType: "human", Status: "received",
	})
	consumed := loop.dispatchConversationMessage(context.Background(), nil, message, "u1", &row)
	require.True(t, consumed, "a plain message in a talk with a lead must be consumed by the conversation runtime")
	waitFor(t, 2*time.Second, func() bool { return store.lastStatus(messageID) == "completed" })
	require.Empty(t, turnDirectives, "direct turn carries no clarify directive")
	events := store.enqueuedOutbox()
	require.Len(t, events, 1, "the answer must ride the durable outbox")
	require.Equal(t, workspace.OutboxConversationMessage, events[0].EventType)
	var payload conversationMessagePayload
	require.NoError(t, json.Unmarshal(events[0].Payload, &payload))
	require.Equal(t, "matrix", payload.Channel)
	require.Equal(t, "!r1:hs", payload.Address)
	require.Equal(t, turnText, payload.Text)
	if latest, _ := store.lastUpdate(row.ID); latest.Status != workspace.InboundStatusAnswered {
		t.Fatalf("inbound row not answered: %+v", latest)
	}
}

// Assistant-first (docs/conversational-runtime-refactoring.md §4): a
// task-shaped request in a talk with a lead rides the assistant turn — the
// escalation is the Lead's decision (start_background_task), never a regex
// verdict. The old «consequential work stays with intake» name kept lying
// after the semantic router died: it passed only because the message was
// never persisted in the fake, so the dispatch declined on a missing row.
func TestChannelDispatchTaskRequestRidesAssistantTurn(t *testing.T) {
	store := newFakeConversationInboundStore()
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", AgentID: "agent-1", OwnerID: "u1"}))
	require.NoError(t, store.BindConversationSource(context.Background(), "", "matrix", "!r1:hs", "conv-1"))
	store.agents["agent-1"] = workspace.Agent{ID: "agent-1", Enabled: true}
	turnCalled := false
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, nil)
	loop := newConversationDispatchLoop(t, server, store, func(context.Context, workspace.Conversation, []workspace.ConversationMessage, string, []string) (string, error) {
		turnCalled = true
		return "Запускаю работу через start_background_task", nil
	})
	message, row := dispatchMessage("реализуй выгрузку в формате parquet")
	// The persisted human message precedes the dispatch — production appends
	// it in persistChannelMessage before routing.
	messageID := stableConversationMessageID("matrix", "!r1:hs", "$m1")
	_, _, _ = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: messageID, ConversationID: "conv-1", SenderType: "human", Status: "received",
	})
	consumed := loop.dispatchConversationMessage(context.Background(), nil, message, "u1", &row)
	require.True(t, consumed, "an explicit work request rides the assistant turn — the Lead escalates, not a regex")
	waitFor(t, 2*time.Second, func() bool { return turnCalled })
	require.True(t, turnCalled)
}

// TestChannelTurnClarifyFlagAppendsDirective pins the clarify plumbing:
// the clarify flag on the channel turn lands the clarify directive in the
// turn call, so any future dispatcher that detects ambiguity keeps the
// «ask, don't guess» path without new wiring (docs §6.6). Роутер сам
// кларификацию больше не решает — классификатор выведен из пути решения —
// но транспортная прокидка флага остаётся контрактом recovery и диспетчеров.
func TestChannelTurnClarifyFlagAppendsDirective(t *testing.T) {
	store := newFakeConversationInboundStore()
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", AgentID: "agent-1", OwnerID: "u1"}))
	require.NoError(t, store.BindConversationSource(context.Background(), "", "matrix", "!r1:hs", "conv-1"))
	store.agents["agent-1"] = workspace.Agent{ID: "agent-1", Enabled: true, Model: "test-model"}
	var turnDirectives []string
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, nil)
	loop := newConversationDispatchLoop(t, server, store, func(_ context.Context, _ workspace.Conversation, _ []workspace.ConversationMessage, _ string, directives []string) (string, error) {
		turnDirectives = directives
		return "Уточни, пожалуйста: о чём речь?", nil
	})
	messageID := stableConversationMessageID("matrix", "!r1:hs", "$m1")
	_, _, _ = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: messageID, ConversationID: "conv-1", SenderType: "human", Status: "received",
	})
	_, row := dispatchMessage("ну, ты понял, о чём я")
	conversation := workspace.Conversation{ID: "conv-1", AgentID: "agent-1", OwnerID: "u1"}
	loop.runChannelTurnByID(context.Background(), conversation, row, "matrix", messageID, 0, true)
	waitFor(t, 2*time.Second, func() bool { return store.lastStatus(messageID) == "completed" })
	require.Len(t, turnDirectives, 1)
	require.Equal(t, conversationClarifyDirective, turnDirectives[0])
}

// TestChannelDispatchRouterShadow pins the §23 shadow scoring on every
// dispatch branch: a served assistant turn records runtime_served, a declined
// task request records the scored decision for the intake-verdict patch, an
// unbound chat scores conversation-less, and the channel opt-out silences
// the recorder.
// Attachments ride the assistant turn (docs/conversational-runtime-
// refactoring.md §12.5): the files are persisted on the message and rendered
// into the turn history — the intake staging decline is gone with intake.
func TestChannelDispatchAttachmentsRideAssistantTurn(t *testing.T) {
	store := newFakeConversationInboundStore()
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", AgentID: "agent-1", OwnerID: "u1"}))
	require.NoError(t, store.BindConversationSource(context.Background(), "", "matrix", "!r1:hs", "conv-1"))
	store.agents["agent-1"] = workspace.Agent{ID: "agent-1", Enabled: true}
	historyCh := make(chan []workspace.ConversationMessage, 1)
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, nil)
	loop := newConversationDispatchLoop(t, server, store, func(_ context.Context, _ workspace.Conversation, history []workspace.ConversationMessage, _ string, _ []string) (string, error) {
		historyCh <- history
		return "Принял файлы", nil
	})
	message, row := dispatchMessage("посмотри вложение")
	message.Files = []agent.InboundFile{{Name: "a.txt", Ref: "mxc://hs/file-a"}}
	messageID := stableConversationMessageID("matrix", "!r1:hs", "$m1")
	_, _, _ = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: messageID, ConversationID: "conv-1", SenderType: "human", Status: "received",
		Attachments: json.RawMessage(`[{"Name":"a.txt","Ref":"mxc://hs/file-a"}]`),
	})
	consumed := loop.dispatchConversationMessage(context.Background(), nil, message, "u1", &row)
	require.True(t, consumed, "a message with files is served by the conversation runtime")
	select {
	case history := <-historyCh:
		require.NotEmpty(t, history)
		require.Contains(t, string(history[len(history)-1].Attachments), "a.txt", "the files ride the turn history")
	case <-time.After(2 * time.Second):
		t.Fatal("the turn never ran")
	}
}

func TestChannelDispatchRouterShadow(t *testing.T) {
	t.Run("served assistant turn", func(t *testing.T) {
		store := newFakeConversationInboundStore()
		require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", AgentID: "agent-1", OwnerID: "u1"}))
		require.NoError(t, store.BindConversationSource(context.Background(), "", "matrix", "!r1:hs", "conv-1"))
		store.agents["agent-1"] = workspace.Agent{ID: "agent-1", Enabled: true}
		server := matrixIntakeHomeServer(t, "!r1:hs", nil, nil)
		loop := newConversationDispatchLoop(t, server, store, func(context.Context, workspace.Conversation, []workspace.ConversationMessage, string, []string) (string, error) {
			return "ответ", nil
		})
		message, row := dispatchMessage("как дела с экспортом?")
		// The persisted human message precedes the dispatch — production
		// appends it in persistChannelMessage before routing.
		_, _, _ = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
			ID: stableConversationMessageID("matrix", "!r1:hs", "$m1"), ConversationID: "conv-1", SenderType: "human", Status: "received",
		})
		require.True(t, loop.dispatchConversationMessage(context.Background(), nil, message, "u1", &row))
		require.Len(t, store.shadow, 1)
		require.True(t, store.shadow[0].RuntimeServed)
		require.Equal(t, "assistant", store.shadow[0].RuntimeExecution)
		require.Equal(t, "conv-1", store.shadow[0].ConversationID)
	})
	t.Run("explicit work verb rides the assistant turn", func(t *testing.T) {
		store := newFakeConversationInboundStore()
		require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", AgentID: "agent-1", OwnerID: "u1"}))
		require.NoError(t, store.BindConversationSource(context.Background(), "", "matrix", "!r1:hs", "conv-1"))
		store.agents["agent-1"] = workspace.Agent{ID: "agent-1", Enabled: true}
		server := matrixIntakeHomeServer(t, "!r1:hs", nil, nil)
		// Assistant-first (docs/conversational-runtime-refactoring.md §4): even
		// an explicit work verb runs the Lead turn now — the escalation is the
		// Lead's decision (start_background_task), not a regex verdict.
		loop := newConversationDispatchLoop(t, server, store, func(context.Context, workspace.Conversation, []workspace.ConversationMessage, string, []string) (string, error) {
			return "посмотрю, что здесь не так", nil
		})
		// The persisted human message precedes the dispatch — production
		// appends it in persistChannelMessage before routing.
		_, _, _ = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
			ID: stableConversationMessageID("matrix", "!r1:hs", "$m1"), ConversationID: "conv-1", SenderType: "human", Status: "received",
		})
		message, row := dispatchMessage("исследуй флейк на матрице")
		require.True(t, loop.dispatchConversationMessage(context.Background(), nil, message, "u1", &row))
		require.Len(t, store.shadow, 1)
		require.True(t, store.shadow[0].RuntimeServed)
		require.Equal(t, "assistant", store.shadow[0].RuntimeExecution)
		require.Equal(t, "assistant", store.shadow[0].RuntimeLevel)
		require.NotEmpty(t, store.shadow[0].TextExcerpt)
	})
	t.Run("unbound chat scores conversation-less", func(t *testing.T) {
		store := newFakeConversationInboundStore()
		server := matrixIntakeHomeServer(t, "!r1:hs", nil, nil)
		loop := newConversationDispatchLoop(t, server, store, func(context.Context, workspace.Conversation, []workspace.ConversationMessage, string, []string) (string, error) {
			t.Fatal("unbound chat must not run a turn")
			return "", nil
		})
		message, row := dispatchMessage("просто вопрос ни о чём")
		require.False(t, loop.dispatchConversationMessage(context.Background(), nil, message, "u1", &row))
		require.Len(t, store.shadow, 1)
		require.Empty(t, store.shadow[0].ConversationID)
		require.Equal(t, "assistant", store.shadow[0].RuntimeLevel)
	})
	t.Run("channel opt-out silences the recorder", func(t *testing.T) {
		store := newFakeConversationInboundStore()
		require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", OwnerID: "u1"}))
		require.NoError(t, store.BindConversationSource(context.Background(), "", "matrix", "!r1:hs", "conv-1"))
		server := matrixIntakeHomeServer(t, "!r1:hs", nil, nil)
		loop := newConversationDispatchLoop(t, server, store, func(context.Context, workspace.Conversation, []workspace.ConversationMessage, string, []string) (string, error) {
			return "", nil
		})
		message, row := dispatchMessage("любой текст")
		require.False(t, loop.dispatchConversationMessage(context.Background(), map[string]string{"conversation_shadow_enabled": "off"}, message, "u1", &row))
		require.Empty(t, store.shadow)
	})
}

// An auto-created, agentless conversation is served, not shed: the turn
// resolves the installation's model voice (docs/conversational-runtime-
// refactoring.md §12.5) — «no conversational voice bound yet — intake
// stays» died with the intake pipeline.
func TestChannelDispatchAgentlessConversationServesTurn(t *testing.T) {
	store := newFakeConversationInboundStore()
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", OwnerID: "u1"}))
	require.NoError(t, store.BindConversationSource(context.Background(), "", "matrix", "!r1:hs", "conv-1"))
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, nil)
	turnCalled := make(chan struct{}, 1)
	loop := newConversationDispatchLoop(t, server, store, func(context.Context, workspace.Conversation, []workspace.ConversationMessage, string, []string) (string, error) {
		turnCalled <- struct{}{}
		return "Отвечаю голосом установки", nil
	})
	message, row := dispatchMessage("любой текст")
	messageID := stableConversationMessageID("matrix", "!r1:hs", "$m1")
	_, _, _ = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: messageID, ConversationID: "conv-1", SenderType: "human", Status: "received",
	})
	consumed := loop.dispatchConversationMessage(context.Background(), nil, message, "u1", &row)
	require.True(t, consumed, "an agentless talk must run the turn")
	select {
	case <-turnCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("the turn never ran")
	}
}

func TestChannelDispatchPermanentFailureParksMessage(t *testing.T) {
	store := newFakeConversationInboundStore()
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", AgentID: "agent-1", OwnerID: "u1"}))
	require.NoError(t, store.BindConversationSource(context.Background(), "", "matrix", "!r1:hs", "conv-1"))
	store.agents["agent-1"] = workspace.Agent{ID: "agent-1", Enabled: true}
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, nil)
	loop := newConversationDispatchLoop(t, server, store, func(context.Context, workspace.Conversation, []workspace.ConversationMessage, string, []string) (string, error) {
		// The lead vanished mid-flight: the turn path surfaces the permanent
		// sentinel exactly as runConversationTurn wraps it (its own wrapping
		// is pinned by TestRunConversationTurnWrapsPermanentFailure).
		return "", fmt.Errorf("%w: conversation lead agent is disabled", errConversationTurnPermanent)
	})
	message, row := dispatchMessage("есть вопрос")
	messageID := stableConversationMessageID("matrix", "!r1:hs", "$m1")
	_, _, _ = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: messageID, ConversationID: "conv-1", SenderType: "human", Status: "received",
	})
	consumed := loop.dispatchConversationMessage(context.Background(), nil, message, "u1", &row)
	require.True(t, consumed)
	waitFor(t, 2*time.Second, func() bool { return store.lastStatus(messageID) == "failed" })
	require.Empty(t, store.enqueuedOutbox(), "a parked turn must not enqueue deliveries")
	_ = row
}

func TestRedispatchStaleTurnRedrivesQueuedTurn(t *testing.T) {
	store := newFakeConversationInboundStore()
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", AgentID: "agent-1", OwnerID: "u1"}))
	require.NoError(t, store.BindConversationSource(context.Background(), "", "matrix", "!r1:hs", "conv-1"))
	store.agents["agent-1"] = workspace.Agent{ID: "agent-1", Enabled: true}
	messageID := stableConversationMessageID("matrix", "!r1:hs", "$m1")
	stale := workspace.ConversationMessage{ID: messageID, ConversationID: "conv-1", SenderType: "human", Status: "queued", Source: "matrix"}
	_, _, _ = store.AppendConversationMessage(context.Background(), &stale)
	_ = store.SetConversationMessageStatus(context.Background(), messageID, "queued")
	turnCalled := make(chan string, 1)
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, nil)
	loop := newConversationDispatchLoop(t, server, store, func(_ context.Context, _ workspace.Conversation, _ []workspace.ConversationMessage, _ string, _ []string) (string, error) {
		turnCalled <- "done"
		return "восстановленный ответ", nil
	})
	loop.redispatchStaleTurn(stale)
	select {
	case <-turnCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("stale turn was not redriven")
	}
	waitFor(t, 2*time.Second, func() bool { return store.lastStatus(messageID) == "completed" })
	events := store.enqueuedOutbox()
	require.Len(t, events, 1, "the redriven answer must ride the outbox")
}

// fakeOutboxStore is the delivery loop's persistence fake.
type fakeOutboxStore struct {
	mu        sync.Mutex
	events    []workspace.ConversationOutboxEvent
	completed []string
	retries   map[string]time.Duration
	failures  []string
	stale     []workspace.ConversationMessage
}

func (s *fakeOutboxStore) ClaimDueConversationOutboxEvents(_ context.Context, limit int, _ time.Duration) ([]workspace.ConversationOutboxEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.events) > limit {
		events := s.events[:limit]
		s.events = s.events[limit:]
		return events, nil
	}
	events := s.events
	s.events = nil
	return events, nil
}

func (s *fakeOutboxStore) CompleteConversationOutboxEvent(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completed = append(s.completed, id)
	return nil
}

func (s *fakeOutboxStore) FailConversationOutboxEvent(_ context.Context, id string, _ int, _ error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = append(s.failures, id)
	return nil
}

func (s *fakeOutboxStore) RetryConversationOutboxEvent(_ context.Context, id string, delay time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retries[id] = delay
	return nil
}

func (s *fakeOutboxStore) ListStaleConversationTurns(_ context.Context, _ time.Duration, _ int) ([]workspace.ConversationMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stale, nil
}

func (s *fakeOutboxStore) retryCount(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.retries[id]; ok {
		return 1
	}
	return 0
}

func TestOutboxLoopDeliversConversationMessage(t *testing.T) {
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, &sent)
	store := &fakeOutboxStore{retries: map[string]time.Duration{}}
	payload, err := json.Marshal(conversationMessagePayload{Text: "ответ из offbox", Channel: "matrix", Address: "!r1:hs"})
	require.NoError(t, err)
	loop := &conversationOutboxLoop{
		store:  store,
		lookup: func(channel string) *channelInboundLoop { return newOutboxTransportLoop(t, server, channel) },
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	loop.deliver(context.Background(), workspace.ConversationOutboxEvent{ID: "ev-1", EventType: workspace.OutboxConversationMessage, Payload: payload})
	require.Equal(t, []string{"ev-1"}, store.completed)
	require.Equal(t, []string{"ответ из offbox"}, sent.all())
}

func TestOutboxLoopRunAnswerWaitsForLiveRun(t *testing.T) {
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, &sent)
	store := &fakeOutboxStore{retries: map[string]time.Duration{}}
	payload, err := json.Marshal(runAnswerPayload{RunID: "run-1", Project: "omni", Channel: "matrix", Address: "!r1:hs"})
	require.NoError(t, err)
	transport := newOutboxTransportLoop(t, server, "matrix")
	transport.resolveRun = func(context.Context, string, string) (workspace.Run, error) {
		return workspace.Run{ID: "run-1", Status: "running"}, nil
	}
	loop := &conversationOutboxLoop{
		store:  store,
		lookup: func(string) *channelInboundLoop { return transport },
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	loop.deliver(context.Background(), workspace.ConversationOutboxEvent{ID: "ev-live", EventType: workspace.OutboxRunAnswer, Payload: payload, CreatedAt: time.Now()})
	require.Empty(t, store.completed, "a live run must not complete its delivery")
	require.Empty(t, sent.all())
	require.Equal(t, 1, store.retryCount("ev-live"), "the event requeues for the next poll")
}

func TestOutboxLoopRunAnswerDeliversAndRecordsConversationResult(t *testing.T) {
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, &sent)
	convStore := newFakeConversationInboundStore()
	require.NoError(t, convStore.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", OwnerID: "u1"}))
	require.NoError(t, convStore.BindConversationSource(context.Background(), "", "matrix", "!r1:hs", "conv-1"))
	row := workspace.InboundMessage{ID: "row-1", Channel: "matrix", Room: "!r1:hs"}
	_, _ = convStore.InsertInboundMessage(context.Background(), &row)
	outbox := &fakeOutboxStore{retries: map[string]time.Duration{}}
	payload, err := json.Marshal(runAnswerPayload{
		RunID: "run-9", Project: "omni", Channel: "matrix", Address: "!r1:hs",
		InboundRowID: row.ID, MarkAnswered: true, ConversationID: "conv-1",
	})
	require.NoError(t, err)
	transport := newOutboxTransportLoop(t, server, "matrix")
	transport.store = convStore
	transport.resolveRun = func(context.Context, string, string) (workspace.Run, error) {
		return workspace.Run{ID: "run-9", Status: "completed", Answer: "Итог работы", AgentID: "agent-1", ProjectID: "omni"}, nil
	}
	loop := &conversationOutboxLoop{
		store:  outbox,
		lookup: func(string) *channelInboundLoop { return transport },
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	loop.deliver(context.Background(), workspace.ConversationOutboxEvent{ID: "ev-9", EventType: workspace.OutboxRunAnswer, Payload: payload})
	require.Equal(t, []string{"ev-9"}, outbox.completed)
	require.Len(t, sent.all(), 1)
	require.True(t, strings.HasPrefix(sent.item(0), "Итог работы"))
	// The talk keeps a durable agent-side record of the result, idempotent
	// by the run id, and the inbound row closes as answered.
	messages, err := convStore.ListConversationMessages(context.Background(), "conv-1", 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, "task_result", messages[0].Source)
	require.Equal(t, "run-9", messages[0].SourceMessageID)
	if latest, _ := convStore.lastUpdate(row.ID); latest.Status != workspace.InboundStatusAnswered {
		t.Fatalf("row not marked answered after run answer: %+v", latest)
	}
}

func TestMatrixTaskResultStaysInOriginThreadOnRetry(t *testing.T) {
	for _, tc := range []struct {
		status, answer, wantStatus, wantAnswer string
	}{
		{"cancelled", "", "cancelled", "Задача отменена."},
		{"failed", "", "failed", "Запуск завершился с ошибкой без итогового ответа."},
		{"failed", "Исчерпана очередь", "failed", "Запуск завершился с ошибкой.\n\nИсчерпана очередь"},
		{"completed", " \n", "failed", "Запуск завершился без итогового ответа."},
		{"turn_limit", "", "failed", "Задача остановлена по лимиту ходов (turn_limit) без итогового ответа."},
		{"turn_limit", "Частичный отчёт", "failed", "Задача остановлена по лимиту ходов (turn_limit), результат может быть неполным.\n\nЧастичный отчёт"},
		{"time_limit", "Промежуточный итог", "failed", "Задача остановлена по лимиту времени (time_limit), результат может быть неполным.\n\nПромежуточный итог"},
		{"token_limit", "", "failed", "Задача остановлена по лимиту токенов (token_limit) без итогового ответа."},
		{"budget_limit", "", "failed", "Задача остановлена по лимиту бюджета (budget_limit) без итогового ответа."},
	} {
		t.Run(tc.wantAnswer, func(t *testing.T) {
			checkMatrixTaskResultStaysInOriginThreadOnRetry(t, tc.status, tc.answer, tc.wantStatus, tc.wantAnswer)
		})
	}
}

func checkMatrixTaskResultStaysInOriginThreadOnRetry(t *testing.T, status, answer, wantStatus, wantAnswer string) {
	ctx := context.Background()
	var sent testSink
	thread := matrixConversationOrigin{RoomID: "!r1:hs", BotID: "@bot:hs", RootEventID: "$a"}
	server := matrixIntakeHomeServer(t, thread.RoomID, nil, &sent)
	store := newFakeConversationInboundStore()
	store.users = []workspace.User{{ID: "owner", Channels: []workspace.UserChannel{{
		Type: "matrix", Address: thread.RoomID, SenderID: "@human:hs", Enabled: true,
	}}}}
	for _, root := range []string{"$a", "$b"} {
		origin := thread
		origin.RootEventID = root
		metadata, err := json.Marshal(origin)
		require.NoError(t, err)
		require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{
			ID: origin.conversationID(), OwnerID: "owner", Metadata: metadata,
		}))
	}
	id := thread.conversationID()
	require.NoError(t, store.LinkConversationTask(ctx, id, "origin", "task", "run", "project", "active"))
	transport := newOutboxTransportLoop(t, server, "matrix")
	transport.store = store
	run := workspace.Run{ID: "run", TaskID: "task", ProjectID: "project", Status: "running", AgentID: "agent"}
	transport.resolveRun = func(context.Context, string, string) (workspace.Run, error) { return run, nil }
	payload := runAnswerPayload{RunID: run.ID, Project: run.ProjectID, ConversationID: id, MatrixReply: &conversationMessagePayload{
		Channel: "matrix", Address: thread.RoomID, Thread: thread.RootEventID, MatrixBotID: thread.BotID,
		MatrixOwnerID: "owner", MatrixSender: "@human:hs", MatrixTransactionID: "result-run",
	}}
	step, err := transport.deliverMatrixTaskResult(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, outboxRetrySoon, step)
	require.Empty(t, sent.all())

	// Пока A работает, завершившийся B получает свой итог в той же комнате.
	other := thread
	other.RootEventID = "$b"
	otherRun := workspace.Run{ID: "run-b", TaskID: "task-b", ProjectID: run.ProjectID, Status: "completed", Answer: "Готово", AgentID: run.AgentID}
	require.NoError(t, store.LinkConversationTask(ctx, other.conversationID(), "origin-b", otherRun.TaskID, otherRun.ID, otherRun.ProjectID, "active"))
	transport.resolveRun = func(_ context.Context, _, runID string) (workspace.Run, error) {
		if runID == otherRun.ID {
			return otherRun, nil
		}
		return run, nil
	}
	otherPayload := payload
	otherPayload.RunID, otherPayload.ConversationID = otherRun.ID, other.conversationID()
	otherReply := *payload.MatrixReply
	otherReply.Thread, otherReply.MatrixTransactionID = other.RootEventID, "result-run-b"
	otherPayload.MatrixReply = &otherReply
	step, err = transport.deliverMatrixTaskResult(ctx, otherPayload)
	require.NoError(t, err)
	require.Equal(t, outboxDone, step)
	require.Equal(t, []string{otherRun.Answer}, sent.all())
	require.Empty(t, store.messages[id])

	run.Status, run.Answer = status, answer
	// Повтор после успешного запроса к Matrix должен использовать тот же ID транзакции.
	for range 2 {
		step, err := transport.deliverMatrixTaskResult(ctx, payload)
		require.NoError(t, err)
		require.Equal(t, outboxDone, step)
	}
	require.Equal(t, []string{otherRun.Answer, wantAnswer}, sent.all())
	require.Equal(t, wantStatus, store.tasks[id][0].Status)
	require.Equal(t, "completed", store.tasks[other.conversationID()][0].Status)
	messages, err := store.ListConversationMessages(ctx, id, 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 2)
	require.Equal(t, "task_result", messages[0].Source)
	require.Equal(t, wantAnswer, conversationMessageText(messages[0].Content))
	require.Equal(t, thread.RootEventID, messages[1].SourceThreadID)
	otherMessages, err := store.ListConversationMessages(ctx, other.conversationID(), 0, 10)
	require.NoError(t, err)
	require.Len(t, otherMessages, 2)
	require.Equal(t, otherRun.ID, otherMessages[0].SourceMessageID)
	require.Equal(t, other.RootEventID, otherMessages[1].SourceThreadID)
}

func TestOutboxLoopGivesUpOnStaleRunAnswer(t *testing.T) {
	var sent testSink
	server := matrixIntakeHomeServer(t, "!r1:hs", nil, &sent)
	store := &fakeOutboxStore{retries: map[string]time.Duration{}}
	payload, err := json.Marshal(runAnswerPayload{RunID: "run-x", Project: "omni", Channel: "matrix", Address: "!r1:hs"})
	require.NoError(t, err)
	transport := newOutboxTransportLoop(t, server, "matrix")
	transport.resolveRun = func(context.Context, string, string) (workspace.Run, error) {
		return workspace.Run{ID: "run-x", Status: "running"}, nil
	}
	loop := &conversationOutboxLoop{
		store:  store,
		lookup: func(string) *channelInboundLoop { return transport },
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	loop.deliver(context.Background(), workspace.ConversationOutboxEvent{
		ID: "ev-old", EventType: workspace.OutboxRunAnswer, Payload: payload,
		CreatedAt: time.Now().Add(-3 * time.Hour),
	})
	require.Empty(t, store.completed)
	require.Empty(t, store.retries, "a 2h-old event must not requeue forever")
	require.NotEmpty(t, store.failures)
}

func TestOutboxLoopFailsEventWithoutTransport(t *testing.T) {
	store := &fakeOutboxStore{retries: map[string]time.Duration{}}
	payload, err := json.Marshal(conversationMessagePayload{Text: "x", Channel: "slack", Address: "y"})
	require.NoError(t, err)
	loop := &conversationOutboxLoop{
		store:  store,
		lookup: func(string) *channelInboundLoop { return nil },
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	loop.deliver(context.Background(), workspace.ConversationOutboxEvent{ID: "ev-2", EventType: workspace.OutboxConversationMessage, Payload: payload, CreatedAt: time.Now()})
	require.Empty(t, store.completed)
	require.Equal(t, []string{"ev-2"}, store.failures, "no transport: the event goes through the fail path, its backoff ladder keeps the backlog alive")
}

// workspaceResultStore pairs the outbox bookkeeping with a conversation
// store — the shape of the production workspace.Store that the web-delivery
// path (run_answer on the workspace transport) needs from one value.
type workspaceResultStore struct {
	*fakeOutboxStore
	*fakeConversationInboundStore
}

// TestOutboxLoopDeliversWorkspaceTaskResult: a conversation task's run_answer
// on the web transport needs no channel driver — the delivery IS the record.
// The answer lands as an idempotent task_result message and the task link
// settles to its terminal status, which re-opens continuations.
func TestOutboxLoopDeliversWorkspaceTaskResult(t *testing.T) {
	ctx := context.Background()
	store := &workspaceResultStore{
		fakeOutboxStore:              &fakeOutboxStore{retries: map[string]time.Duration{}},
		fakeConversationInboundStore: newFakeConversationInboundStore(),
	}
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{ID: "conv-1", OwnerID: "u1"}))
	require.NoError(t, store.LinkConversationTask(ctx, "conv-1", "origin-1", "task-1", "run-1", "omni", "active"))
	payload, err := json.Marshal(runAnswerPayload{
		RunID: "run-1", Project: "omni", Channel: workspaceConversationChannel,
		Address: "conv-1", ConversationID: "conv-1",
	})
	require.NoError(t, err)
	loop := &conversationOutboxLoop{
		store: store,
		resolveRun: func(_ context.Context, _, runID string) (workspace.Run, error) {
			return workspace.Run{ID: runID, TaskID: "task-1", ProjectID: "omni", Status: "completed", Answer: "Итог работы", AgentID: "agent-1"}, nil
		},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	loop.deliver(ctx, workspace.ConversationOutboxEvent{ID: "ev-ws", EventType: workspace.OutboxRunAnswer, Payload: payload, CreatedAt: time.Now()})
	require.Equal(t, []string{"ev-ws"}, store.completed, "web delivery needs no transport loop")
	links, err := store.ListConversationTasks(ctx, "conv-1")
	require.NoError(t, err)
	require.Len(t, links, 1)
	require.Equal(t, "completed", links[0].Status, "the settled link re-opens continuations")
	messages, err := store.ListConversationMessages(ctx, "conv-1", 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, "task_result", messages[0].Source)
	require.Equal(t, "run-1", messages[0].SourceMessageID)
}

// TestOutboxLoopSettlesWorkspaceTaskWithoutRun: the delivery promise is
// written only after the run row exists, so a missing row means the launch
// died — the link settles failed instead of retrying forever, keeping the
// task continuable.
func TestOutboxLoopSettlesWorkspaceTaskWithoutRun(t *testing.T) {
	ctx := context.Background()
	store := &workspaceResultStore{
		fakeOutboxStore:              &fakeOutboxStore{retries: map[string]time.Duration{}},
		fakeConversationInboundStore: newFakeConversationInboundStore(),
	}
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{ID: "conv-1", OwnerID: "u1"}))
	require.NoError(t, store.LinkConversationTask(ctx, "conv-1", "origin-1", "task-1", "run-1", "omni", "active"))
	payload, err := json.Marshal(runAnswerPayload{
		RunID: "run-1", Project: "omni", Channel: workspaceConversationChannel,
		Address: "conv-1", ConversationID: "conv-1",
	})
	require.NoError(t, err)
	loop := &conversationOutboxLoop{
		store: store,
		resolveRun: func(context.Context, string, string) (workspace.Run, error) {
			return workspace.Run{}, workspace.ErrNotFound
		},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	loop.deliver(ctx, workspace.ConversationOutboxEvent{ID: "ev-ws", EventType: workspace.OutboxRunAnswer, Payload: payload, CreatedAt: time.Now()})
	require.Equal(t, []string{"ev-ws"}, store.completed, "a launch that never wrote its run is terminal, not retryable")
	links, err := store.ListConversationTasks(ctx, "conv-1")
	require.NoError(t, err)
	require.Len(t, links, 1)
	require.Equal(t, "failed", links[0].Status)
}

// TestOutboxLoopWorkspaceRunAnswerWaitsPastTwoHours: runs of conversation
// tasks live hours (a real 2.5h run happened), so the 2h give-up that caps
// stale channel answers must not kill their web delivery — the link would
// stick 'active' and the task would lose its continuation.
func TestOutboxLoopWorkspaceRunAnswerWaitsPastTwoHours(t *testing.T) {
	ctx := context.Background()
	store := &workspaceResultStore{
		fakeOutboxStore:              &fakeOutboxStore{retries: map[string]time.Duration{}},
		fakeConversationInboundStore: newFakeConversationInboundStore(),
	}
	payload, err := json.Marshal(runAnswerPayload{
		RunID: "run-long", Project: "omni", Channel: workspaceConversationChannel,
		Address: "conv-1", ConversationID: "conv-1",
	})
	require.NoError(t, err)
	loop := &conversationOutboxLoop{
		store: store,
		resolveRun: func(context.Context, string, string) (workspace.Run, error) {
			return workspace.Run{ID: "run-long", Status: "running"}, nil
		},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	loop.deliver(ctx, workspace.ConversationOutboxEvent{
		ID: "ev-long", EventType: workspace.OutboxRunAnswer, Payload: payload,
		CreatedAt: time.Now().Add(-3 * time.Hour),
	})
	require.Empty(t, store.completed)
	require.Empty(t, store.failures, "a conversation task's result waits for its run, however long")
	require.Equal(t, 1, store.retryCount("ev-long"), "the event requeues for the next poll")
}

// TestOutboxWorkspaceResultNotifiesDesktop: доставка итога в web-разговор
// публикует bus-событие Desktop (agent.completed, kind conversation.task_result)
// с id потока диалога и само-скоупом по владельцу — открытый диалог
// перечитывает историю сразу, не дожидаясь страховочного поллинга. Context.Task
// пуст: workspace_task фоновых задач пишется без владельца, и taskVisible
// отфильтровал бы событие у всех.
func TestOutboxWorkspaceResultNotifiesDesktop(t *testing.T) {
	ctx := context.Background()
	store := &workspaceResultStore{
		fakeOutboxStore:              &fakeOutboxStore{retries: map[string]time.Duration{}},
		fakeConversationInboundStore: newFakeConversationInboundStore(),
	}
	meta, err := json.Marshal(map[string]string{"desktop_thread": "task:dlg-1"})
	require.NoError(t, err)
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{ID: "conv-1", OwnerID: "alice", Metadata: meta}))
	require.NoError(t, store.LinkConversationTask(ctx, "conv-1", "origin-1", "task-1", "run-1", "omni", "active"))
	payload, err := json.Marshal(runAnswerPayload{
		RunID: "run-1", Project: "omni", Channel: workspaceConversationChannel,
		Address: "conv-1", ConversationID: "conv-1",
	})
	require.NoError(t, err)
	loop := &conversationOutboxLoop{
		store: store,
		resolveRun: func(_ context.Context, _, runID string) (workspace.Run, error) {
			return workspace.Run{ID: runID, TaskID: "task-1", ProjectID: "omni", Status: "completed", Answer: "Итог работы", AgentID: "agent-1"}, nil
		},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	bus, unsubscribe := desktopWorkosBus.subscribe()
	defer unsubscribe()
	loop.deliver(ctx, workspace.ConversationOutboxEvent{ID: "ev-ws", EventType: workspace.OutboxRunAnswer, Payload: payload, CreatedAt: time.Now()})
	select {
	case env := <-bus:
		require.Equal(t, "workos/conversation-task-result/run-1", env.EventID)
		require.Equal(t, desktopEventAgentCompleted, env.EventType)
		require.Equal(t, "", env.Context.Task, "task scope would kill the event for ownerless background tasks")
		require.Equal(t, "agent-1", env.Context.Actor)
		require.Equal(t, "conversation.task_result", env.Data["kind"])
		require.Equal(t, "dlg-1", env.Data["thread_id"])
		require.Equal(t, "conv-1", env.Data["conversation_id"])
		require.Equal(t, "run-1", env.Data["run_id"])
		require.Equal(t, "task-1", env.Data["task_id"])
		require.Equal(t, "alice", env.Data["user_id"])
		require.Equal(t, "completed", env.Data["status"])
	default:
		t.Fatal("expected a desktop notify event for the workspace delivery")
	}
}

// TestOutboxWebConversationWithoutThreadSkipsDesktopNotify: разговор не из
// десктопа (без desktop_thread в метаданных) итог доставляет, но bus-событие
// не публикует — его диалоги этого события не ждут.
func TestOutboxWebConversationWithoutThreadSkipsDesktopNotify(t *testing.T) {
	ctx := context.Background()
	store := &workspaceResultStore{
		fakeOutboxStore:              &fakeOutboxStore{retries: map[string]time.Duration{}},
		fakeConversationInboundStore: newFakeConversationInboundStore(),
	}
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{ID: "conv-web", OwnerID: "bob"}))
	require.NoError(t, store.LinkConversationTask(ctx, "conv-web", "origin-1", "task-1", "run-1", "omni", "active"))
	payload, err := json.Marshal(runAnswerPayload{
		RunID: "run-1", Project: "omni", Channel: workspaceConversationChannel,
		Address: "conv-web", ConversationID: "conv-web",
	})
	require.NoError(t, err)
	loop := &conversationOutboxLoop{
		store: store,
		resolveRun: func(_ context.Context, _, runID string) (workspace.Run, error) {
			return workspace.Run{ID: runID, TaskID: "task-1", ProjectID: "omni", Status: "completed", Answer: "Итог", AgentID: "agent-1"}, nil
		},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	bus, unsubscribe := desktopWorkosBus.subscribe()
	defer unsubscribe()
	loop.deliver(ctx, workspace.ConversationOutboxEvent{ID: "ev-ws", EventType: workspace.OutboxRunAnswer, Payload: payload, CreatedAt: time.Now()})
	require.Equal(t, []string{"ev-ws"}, store.completed, "the web delivery itself still lands")
	select {
	case env := <-bus:
		t.Fatalf("unexpected desktop event %s for a non-desktop conversation", env.EventID)
	default:
	}
}

// TestRedeliverStalledResultsHealsFinishedRun: свип долечивает 'active'-линк
// над завершённым раном — итог lands, линк терминален, десктоп получает
// событие; живой ран и сбой резолвера линк не трогают.
func TestRedeliverStalledResultsHealsFinishedRun(t *testing.T) {
	ctx := context.Background()
	store := &workspaceResultStore{
		fakeOutboxStore:              &fakeOutboxStore{retries: map[string]time.Duration{}},
		fakeConversationInboundStore: newFakeConversationInboundStore(),
	}
	meta, err := json.Marshal(map[string]string{"desktop_thread": "task:dlg-1"})
	require.NoError(t, err)
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{ID: "conv-1", OwnerID: "alice", Metadata: meta}))
	require.NoError(t, store.LinkConversationTask(ctx, "conv-1", "origin-1", "task-1", "run-1", "omni", "active"))
	require.NoError(t, store.LinkConversationTask(ctx, "conv-1", "origin-2", "task-2", "run-2", "omni", "active"))
	resolveRun := func(_ context.Context, _, runID string) (workspace.Run, error) {
		if runID == "run-2" {
			return workspace.Run{ID: runID, Status: "running"}, nil // живой ран — вне свипа
		}
		return workspace.Run{ID: runID, TaskID: "task-1", ProjectID: "omni", Status: "completed", Answer: "Итог", AgentID: "agent-1"}, nil
	}
	bus, unsubscribe := desktopWorkosBus.subscribe()
	defer unsubscribe()
	redeliverStalledResults(ctx, store, resolveRun, slog.New(slog.NewTextHandler(io.Discard, nil)))
	links, err := store.ListConversationTasks(ctx, "conv-1")
	require.NoError(t, err)
	byTask := map[string]string{}
	for _, link := range links {
		byTask[link.TaskID] = link.Status
	}
	require.Equal(t, "completed", byTask["task-1"], "a finished run must not leave its link active")
	require.Equal(t, "active", byTask["task-2"], "a live run stays untouched")
	messages, err := store.ListConversationMessages(ctx, "conv-1", 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1, "only the finished run lands its result")
	select {
	case env := <-bus:
		require.Equal(t, "workos/conversation-task-result/run-1", env.EventID)
	default:
		t.Fatal("expected a desktop notify event for the healed delivery")
	}
}

// TestRedeliverStalledResultsSettlesMissingRunFailed: запуск умер до записи
// рана — свип закрывает линк честным 'failed' вместо вечного 'active'.
func TestRedeliverStalledResultsSettlesMissingRunFailed(t *testing.T) {
	ctx := context.Background()
	store := &workspaceResultStore{
		fakeOutboxStore:              &fakeOutboxStore{retries: map[string]time.Duration{}},
		fakeConversationInboundStore: newFakeConversationInboundStore(),
	}
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{ID: "conv-1", OwnerID: "alice"}))
	require.NoError(t, store.LinkConversationTask(ctx, "conv-1", "origin-1", "task-1", "run-1", "omni", "active"))
	redeliverStalledResults(ctx, store, func(context.Context, string, string) (workspace.Run, error) {
		return workspace.Run{}, workspace.ErrNotFound
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	links, err := store.ListConversationTasks(ctx, "conv-1")
	require.NoError(t, err)
	require.Len(t, links, 1)
	require.Equal(t, "failed", links[0].Status)
	messages, err := store.ListConversationMessages(ctx, "conv-1", 0, 10)
	require.NoError(t, err)
	require.Empty(t, messages, "no result message without a run")
}

// TestOutboxLoopDeliversLegacyDesktopChannelAndWaitsPastTwoHours pins
// backwards-compatible handling of already-enqueued outbox rows carrying
// channel="desktop": they must route directly to deliverWorkspaceTaskResult
// without looking up an external channel driver, publish desktopNotify, and
// wait past 2h while the run is still active.
func TestOutboxLoopDeliversLegacyDesktopChannelAndWaitsPastTwoHours(t *testing.T) {
	ctx := context.Background()
	store := &workspaceResultStore{
		fakeOutboxStore:              &fakeOutboxStore{retries: map[string]time.Duration{}},
		fakeConversationInboundStore: newFakeConversationInboundStore(),
	}
	meta, err := json.Marshal(map[string]string{"desktop_thread": "task:dlg-1"})
	require.NoError(t, err)
	require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{ID: "conv-1", OwnerID: "alice", Metadata: meta}))
	require.NoError(t, store.LinkConversationTask(ctx, "conv-1", "origin-1", "task-1", "run-1", "omni", "active"))
	require.NoError(t, store.LinkConversationTask(ctx, "conv-1", "origin-2", "task-2", "run-long", "omni", "active"))

	lookupCalled := false
	loop := &conversationOutboxLoop{
		store: store,
		lookup: func(channel string) *channelInboundLoop {
			lookupCalled = true
			return nil
		},
		resolveRun: func(_ context.Context, _, runID string) (workspace.Run, error) {
			if runID == "run-long" {
				return workspace.Run{ID: "run-long", TaskID: "task-2", ProjectID: "omni", Status: "running"}, nil
			}
			return workspace.Run{ID: "run-1", TaskID: "task-1", ProjectID: "omni", Status: "completed", Answer: "Отчёт готов", AgentID: "agent-1"}, nil
		},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	// 1. Активный десктопный ран старше 2 часов не умирает по таймауту.
	longPayload, err := json.Marshal(runAnswerPayload{
		RunID: "run-long", Project: "omni", Channel: "desktop",
		Address: "task:dlg-1", ConversationID: "conv-1",
	})
	require.NoError(t, err)
	loop.deliver(ctx, workspace.ConversationOutboxEvent{
		ID: "ev-desktop-long", EventType: workspace.OutboxRunAnswer, Payload: longPayload,
		CreatedAt: time.Now().Add(-3 * time.Hour),
	})
	require.False(t, lookupCalled, "desktop channel must never look up an external driver")
	require.Empty(t, store.failures)
	require.Equal(t, 1, store.retryCount("ev-desktop-long"))

	// 2. Завершённый десктопный ран с legacy channel="desktop" доставляется и
	// публикует desktop-оповещение.
	donePayload, err := json.Marshal(runAnswerPayload{
		RunID: "run-1", Project: "omni", Channel: "desktop",
		Address: "task:dlg-1", ConversationID: "conv-1",
	})
	require.NoError(t, err)
	bus, unsubscribe := desktopWorkosBus.subscribe()
	defer unsubscribe()
	loop.deliver(ctx, workspace.ConversationOutboxEvent{
		ID: "ev-desktop-done", EventType: workspace.OutboxRunAnswer, Payload: donePayload,
		CreatedAt: time.Now(),
	})
	require.False(t, lookupCalled)
	require.Equal(t, []string{"ev-desktop-done"}, store.completed)
	links, err := store.ListConversationTasks(ctx, "conv-1")
	require.NoError(t, err)
	require.Equal(t, "completed", links[0].Status)
	messages, err := store.ListConversationMessages(ctx, "conv-1", 0, 10)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, "Отчёт готов", conversationMessageText(messages[0].Content))
	select {
	case env := <-bus:
		require.Equal(t, "workos/conversation-task-result/run-1", env.EventID)
		require.Equal(t, "dlg-1", env.Data["thread_id"])
		require.Equal(t, "completed", env.Data["status"])
	default:
		t.Fatal("expected desktop notification for legacy channel=desktop outbox row")
	}
}

func TestConversationTaskStatusAndRecordResultForLimits(t *testing.T) {
	require.Equal(t, "completed", conversationTaskStatusForRun("completed"))
	require.Equal(t, "cancelled", conversationTaskStatusForRun("cancelled"))
	for _, limitStatus := range []string{"failed", "turn_limit", "time_limit", "token_limit", "budget_limit"} {
		require.Equal(t, "failed", conversationTaskStatusForRun(limitStatus), "status %s must map to failed", limitStatus)
	}

	ctx := context.Background()
	for _, tc := range []struct {
		name           string
		run            workspace.Run
		wantTaskStatus string
		wantEventState string
		wantContains   []string
	}{
		{
			name:           "turn_limit with answer keeps answer and warns",
			run:            workspace.Run{ID: "run-lim-1", TaskID: "task-lim-1", ProjectID: "omni", AgentID: "agent-1", Status: "turn_limit", Answer: "Собранный прототип"},
			wantTaskStatus: "failed",
			wantEventState: "failed",
			wantContains:   []string{"лимиту ходов (turn_limit)", "неполным", "Собранный прототип"},
		},
		{
			name:           "turn_limit without answer explains limit",
			run:            workspace.Run{ID: "run-lim-2", TaskID: "task-lim-2", ProjectID: "omni", AgentID: "agent-1", Status: "turn_limit", Error: "достигнут предел 10 ходов"},
			wantTaskStatus: "failed",
			wantEventState: "failed",
			wantContains:   []string{"лимиту ходов (turn_limit)", "без итогового ответа", "достигнут предел 10 ходов"},
		},
		{
			name:           "failed without answer preserves status and error",
			run:            workspace.Run{ID: "run-fail-1", TaskID: "task-fail-1", ProjectID: "omni", AgentID: "agent-1", Status: "failed", Error: "provider timeout"},
			wantTaskStatus: "failed",
			wantEventState: "failed",
			wantContains:   []string{"Задача завершилась со статусом failed", "provider timeout"},
		},
		{
			name:           "completed without answer keeps fallback line",
			run:            workspace.Run{ID: "run-empty-1", TaskID: "task-empty-1", ProjectID: "omni", AgentID: "agent-1", Status: "completed"},
			wantTaskStatus: "completed",
			wantEventState: "completed",
			wantContains:   []string{"Задача завершилась со статусом completed"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &workspaceResultStore{
				fakeOutboxStore:              &fakeOutboxStore{retries: map[string]time.Duration{}},
				fakeConversationInboundStore: newFakeConversationInboundStore(),
			}
			meta, err := json.Marshal(map[string]string{"desktop_thread": "task:dlg-lim"})
			require.NoError(t, err)
			require.NoError(t, store.CreateConversation(ctx, &workspace.Conversation{ID: "conv-lim", OwnerID: "alice", Metadata: meta}))
			require.NoError(t, store.LinkConversationTask(ctx, "conv-lim", "origin-1", tc.run.TaskID, tc.run.ID, "omni", "active"))

			bus, unsubscribe := desktopWorkosBus.subscribe()
			defer unsubscribe()

			recordConversationRunResult(ctx, store, slog.New(slog.NewTextHandler(io.Discard, nil)), runAnswerPayload{
				RunID: tc.run.ID, Project: "omni", Channel: workspaceConversationChannel,
				Address: "conv-lim", ConversationID: "conv-lim",
			}, tc.run)

			links, err := store.ListConversationTasks(ctx, "conv-lim")
			require.NoError(t, err)
			require.Len(t, links, 1)
			require.Equal(t, tc.wantTaskStatus, links[0].Status)

			messages, err := store.ListConversationMessages(ctx, "conv-lim", 0, 10)
			require.NoError(t, err)
			require.Len(t, messages, 1)
			body := conversationMessageText(messages[0].Content)
			for _, sub := range tc.wantContains {
				require.Contains(t, body, sub)
			}

			select {
			case env := <-bus:
				require.Equal(t, tc.wantEventState, env.Data["status"])
			default:
				t.Fatal("expected desktop notify event")
			}
		})
	}
}

// newOutboxTransportLoop builds the transport half of a channel loop for
// outbox delivery tests: a real matrix driver aimed at the fake homeserver.
func newOutboxTransportLoop(t *testing.T, server *httptest.Server, channel string) *channelInboundLoop {
	t.Helper()
	if channel != "matrix" {
		t.Fatalf("test transport only supports matrix, got %q", channel)
	}
	driver := matrixTestDriver(t)
	return &channelInboundLoop{
		driver:     driver,
		poller:     driver.Poller(),
		httpClient: server.Client(),
		settings: func(context.Context) (agent.ChannelSettings, error) {
			return agent.ChannelSettings{Channels: map[string]map[string]string{
				"matrix": {"homeserver": server.URL, "access_token": "tok"},
			}}, nil
		},
		store:    &fakeInboundStore{},
		sourceID: "src",
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestMatrixDirectTurnStaysInItsThread(t *testing.T) {
	ctx := context.Background()
	store := newFakeConversationInboundStore()
	loop := &channelInboundLoop{store: store, selfID: "@bot:hs", log: slog.Default()}
	loop.turn = func(_ context.Context, conversation workspace.Conversation, history []workspace.ConversationMessage, trace string, _ []string) (string, error) {
		require.NotEmpty(t, history)
		require.Equal(t, conversationTokenStreamKey(conversation.ID, history[len(history)-1].ID), trace)
		require.Empty(t, conversation.AgentID)
		text := make([]string, 0, len(history))
		for _, message := range history {
			require.Equal(t, conversation.ID, message.ConversationID)
			text = append(text, conversationMessageText(message.Content))
		}
		return "answer: " + strings.Join(text, " / "), nil
	}

	check := func(event, root, text, expected string, count int) {
		t.Helper()
		require.NoError(t, loop.acceptMatrixMessage(ctx, nil, agent.InboundMessage{
			Channel: "matrix", ChatID: "!room:hs", Sender: "@human:hs", ID: event, SourceThreadID: root, Text: text,
		}, "owner"))
		if root == "" {
			root = event
		}
		origin := matrixConversationOrigin{RoomID: "!room:hs", BotID: "@bot:hs", RootEventID: root}
		conversationID := origin.conversationID()
		require.Eventually(t, func() bool {
			store.mu.Lock()
			defer store.mu.Unlock()
			messages := store.messages[conversationID]
			return len(store.outbox) == count && len(messages) > 1 && messages[len(messages)-2].Status == "completed"
		}, time.Second, time.Millisecond)
		store.mu.Lock()
		defer store.mu.Unlock()
		var payload conversationMessagePayload
		require.NoError(t, json.Unmarshal(store.outbox[count-1].Payload, &payload))
		require.Equal(t, expected, payload.Text)
		require.Equal(t, root, payload.Thread)
		require.Equal(t, origin.BotID, payload.MatrixBotID)
		require.Equal(t, "@human:hs", payload.MatrixSender)
		require.NotEmpty(t, payload.MatrixTransactionID)
	}
	check("$a", "", "hello A", "answer: hello A", 1)
	check("$a2", "$a", "continue A", "answer: hello A / answer: hello A / continue A", 2)
	// Активный исполнитель A не перехватывает самостоятельное сообщение для B.
	first := matrixConversationOrigin{RoomID: "!room:hs", BotID: "@bot:hs", RootEventID: "$a"}
	require.NoError(t, store.LinkConversationTask(ctx, first.conversationID(), "origin-a", "task-a", "run-a", "project", "active"))
	check("$b", "", "hello B", "answer: hello B", 3)
	second := first
	second.RootEventID = "$b"
	require.Empty(t, store.tasks[second.conversationID()])
	require.Len(t, store.tasks[first.conversationID()], 1)
	require.Equal(t, "run-a", store.tasks[first.conversationID()][0].RunID)
}

// Task control rides the Lead's tools (docs/conversational-runtime-
// refactoring.md §9.2), never a sentinel protocol of the transport: a live
// task injects NO directives into the turn, and even a sentinel-looking
// answer lands verbatim. The TASK_AMENDMENT / TASK_STATUS / TASK_CANCEL /
// TASK_REQUIRES_NEW_THREAD protocol that lived here is now
// get/amend/cancel_background_task with explicit Task References.
func TestConversationTurnCarriesNoTaskSentinels(t *testing.T) {
	store := newFakeConversationInboundStore()
	require.NoError(t, store.CreateConversation(context.Background(), &workspace.Conversation{ID: "conv-1", AgentID: "agent-1", OwnerID: "u1"}))
	store.agents["agent-1"] = workspace.Agent{ID: "agent-1", Enabled: true}
	store.runs = map[string]workspace.Run{"run-a": {TaskID: "task-a", ProjectID: "project", Status: "running"}}
	require.NoError(t, store.LinkConversationTask(context.Background(), "conv-1", "origin-a", "task-a", "run-a", "project", "active"))
	var gotDirectives []string
	loop := &channelInboundLoop{store: store, selfID: "@bot:hs", log: slog.Default(), turn: func(_ context.Context, _ workspace.Conversation, _ []workspace.ConversationMessage, _ string, directives []string) (string, error) {
		gotDirectives = directives
		return "TASK_STATUS", nil // sentinel-looking — nothing intercepts it now
	}}
	messageID := stableConversationMessageID("matrix", "!r1:hs", "$m1")
	_, _, _ = store.AppendConversationMessage(context.Background(), &workspace.ConversationMessage{
		ID: messageID, ConversationID: "conv-1", SenderType: "human", Status: "received",
	})
	_, row := dispatchMessage("Какой статус?")
	conversation := workspace.Conversation{ID: "conv-1", AgentID: "agent-1", OwnerID: "u1"}
	loop.runChannelTurnByID(context.Background(), conversation, row, "matrix", messageID, 0, false)
	waitFor(t, 2*time.Second, func() bool { return store.lastStatus(messageID) == "completed" })
	require.Empty(t, gotDirectives, "a live task injects no sentinel directives — task control is the tools' job")
	messages, err := store.ListConversationMessages(context.Background(), "conv-1", 0, 50)
	require.NoError(t, err)
	for _, candidate := range messages {
		if candidate.ParentMessageID == messageID && candidate.SenderType == "agent" {
			require.Equal(t, "TASK_STATUS", conversationMessageText(candidate.Content), "the answer lands verbatim — no sentinel interception")
			return
		}
	}
	t.Fatal("no turn response appended")
}
