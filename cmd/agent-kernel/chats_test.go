package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

type fakeChatStore struct {
	mu    sync.Mutex
	chats map[string]workspace.Chat
}

// fakeChatConvStore — фейк с поверхностью разговоров: проекция диалогов
// движка в листинг чатов (см. conversationChatLister).
type fakeChatConvStore struct {
	*fakeChatStore
	convs    []workspace.Conversation
	messages map[string][]workspace.ConversationMessage
}

func (f *fakeChatConvStore) ListConversationsByOwner(_ context.Context, ownerID string, _ int) ([]workspace.Conversation, error) {
	out := make([]workspace.Conversation, 0, len(f.convs))
	for _, conv := range f.convs {
		if conv.OwnerID == ownerID {
			out = append(out, conv)
		}
	}
	return out, nil
}

func (f *fakeChatConvStore) ListConversationMessages(_ context.Context, conversationID string, _ int64, _ int) ([]workspace.ConversationMessage, error) {
	return f.messages[conversationID], nil
}

func newFakeChatStore() *fakeChatStore {
	return &fakeChatStore{chats: map[string]workspace.Chat{}}
}

func (f *fakeChatStore) UpsertChat(_ context.Context, c *workspace.Chat) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := workspace.ValidateChat(c.ID, c.ProjectID, c.Transcript); err != nil {
		return err
	}
	f.chats[c.ID] = *c
	return nil
}

func (f *fakeChatStore) GetChat(_ context.Context, id string) (workspace.Chat, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.chats[id]
	if !ok {
		return workspace.Chat{}, workspace.ErrNotFound
	}
	return c, nil
}

func (f *fakeChatStore) ListChats(_ context.Context, projectID string, limit int, scope workspace.ChatScope) ([]workspace.Chat, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []workspace.Chat
	for _, c := range f.chats {
		if c.ProjectID != projectID {
			continue
		}
		if !scope.All {
			owned := false
			for _, owner := range scope.Owners {
				if c.OwnerUserID == owner {
					owned = true
					break
				}
			}
			if !owned && !(scope.IncludeOwnerless && c.OwnerUserID == "") {
				continue
			}
		}
		out = append(out, c)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (f *fakeChatStore) DeleteChat(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.chats[id]; !ok {
		return workspace.ErrNotFound
	}
	delete(f.chats, id)
	return nil
}

func newChatServer(t *testing.T, store chatsStore) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("writertoken:writer:writer:*;othertoken:otheruser:writer:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterChatRoutes(mux, gate, store)
	return httptest.NewServer(gate.Authenticate(mux))
}

func TestChatPersistenceRoundTrip(t *testing.T) {
	store := newFakeChatStore()
	server := newChatServer(t, store)

	body := `{"project_id":"omni","agent_id":"lead","task_id":"task-42","title":"Разбор инцидента","transcript":[{"role":"user","content":"почему упало"},{"role":"assistant","content":"вот трейс"}]}`
	req, _ := http.NewRequest(http.MethodPut, server.URL+"/v1/workspace/chats/conv-1", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer writertoken")
	req.Header.Set("Content-Type", "application/json")
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, 200, resp.StatusCode)

	// The list returns the stored transcript verbatim.
	list, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/workspace/chats?project=omni", nil)
	list.Header.Set("Authorization", "Bearer writertoken")
	page, err := server.Client().Do(list)
	require.NoError(t, err)
	defer page.Body.Close()
	require.Equal(t, 200, page.StatusCode)
	var payload struct {
		Chats []workspace.Chat `json:"chats"`
	}
	require.NoError(t, json.NewDecoder(page.Body).Decode(&payload))
	require.Len(t, payload.Chats, 1)
	require.Equal(t, "conv-1", payload.Chats[0].ID)
	require.Equal(t, "task-42", payload.Chats[0].TaskID, "the task link must survive the round trip — restored chats rejoin live-run state by it")
	require.Contains(t, string(payload.Chats[0].Transcript), "почему упало")

	// Delete closes the circle.
	del, _ := http.NewRequest(http.MethodDelete, server.URL+"/v1/workspace/chats/conv-1", nil)
	del.Header.Set("Authorization", "Bearer writertoken")
	dresp, err := server.Client().Do(del)
	require.NoError(t, err)
	defer dresp.Body.Close()
	require.Equal(t, 200, dresp.StatusCode)

	remaining, err := store.ListChats(context.Background(), "omni", 10, workspace.ChatScope{All: true})
	require.NoError(t, err)
	require.Empty(t, remaining)
}

// Диалоги conversation-движка проецируются в листинг чатов: чаты
// десктоп-клиента видны в веб-чате; запушенный вебом транскрипт важнее проекции.
func TestChatListingProjectsConversations(t *testing.T) {
	store := &fakeChatConvStore{
		fakeChatStore: newFakeChatStore(),
		convs: []workspace.Conversation{
			{ID: "dm-1", OwnerID: "writer", Title: "Диалог из десктопа", UpdatedAt: time.Now().UTC()},
			{ID: "dm-2", OwnerID: "writer", Title: "Чужой проект", Metadata: json.RawMessage(`{"project_id":"other"}`), UpdatedAt: time.Now().UTC()},
		},
		messages: map[string][]workspace.ConversationMessage{
			"dm-1": {
				{ID: "m1", SenderType: "human", Content: json.RawMessage(`{"text":"привет"}`), CreatedAt: time.Now().UTC()},
				{ID: "m2", SenderType: "system", Content: json.RawMessage(`{"text":"служебное"}`), CreatedAt: time.Now().UTC()},
				{ID: "m3", SenderType: "agent", Content: json.RawMessage(`{"text":"ответ"}`), CreatedAt: time.Now().UTC()},
			},
			"dm-2": {
				{ID: "m4", SenderType: "human", Content: json.RawMessage(`{"text":"там"}`), CreatedAt: time.Now().UTC()},
			},
		},
	}
	server := newChatServer(t, store)
	defer server.Close()

	list := func(project string) []workspace.Chat {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/workspace/chats?project="+project, nil)
		req.Header.Set("Authorization", "Bearer writertoken")
		resp, err := server.Client().Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, 200, resp.StatusCode)
		var payload struct {
			Chats []workspace.Chat `json:"chats"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&payload))
		return payload.Chats
	}

	// Диалог без проекта виден из любого проекта; с проектом — только из своего.
	chats := list("omni")
	require.Len(t, chats, 1)
	require.Equal(t, "dm-1", chats[0].ID)
	require.Equal(t, "Диалог из десктопа", chats[0].Title)
	var transcript []map[string]any
	require.NoError(t, json.Unmarshal(chats[0].Transcript, &transcript))
	// Служебные сообщения движка не показываются; role/content — как в
	// транскрипте веба (конверт {"text"} распакован).
	require.Len(t, transcript, 2)
	require.Equal(t, "user", transcript[0]["role"])
	require.Equal(t, "привет", transcript[0]["content"])
	require.Equal(t, "assistant", transcript[1]["role"])
	require.Equal(t, "ответ", transcript[1]["content"])
	require.Len(t, list("other"), 2)

	// Запушенный вебом транскрипт с тем же id важнее проекции — без дублей.
	body := `{"project_id":"omni","title":"Запушено вебом","transcript":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPut, server.URL+"/v1/workspace/chats/dm-1", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer writertoken")
	req.Header.Set("Content-Type", "application/json")
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, 200, resp.StatusCode)

	chats = list("omni")
	require.Len(t, chats, 1, "проекция не должна дублировать запушенный транскрипт")
	require.Equal(t, "Запушено вебом", chats[0].Title)
}

func TestChatUpsertValidation(t *testing.T) {
	store := newFakeChatStore()
	server := newChatServer(t, store)

	// Oversized transcript rejected (bound, not silent).
	big := `{"project_id":"omni","transcript":"` + strings.Repeat("x", workspace.TranscriptSizeLimit+10) + `"}`
	req, _ := http.NewRequest(http.MethodPut, server.URL+"/v1/workspace/chats/big", strings.NewReader(big))
	req.Header.Set("Authorization", "Bearer writertoken")
	req.Header.Set("Content-Type", "application/json")
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, 400, resp.StatusCode)

	// Anonymous (no token on an enabled gate) — 401, auth is the gate's job.
	anon, _ := http.NewRequest(http.MethodPut, server.URL+"/v1/workspace/chats/anon", strings.NewReader(`{"project_id":"omni"}`))
	aresp, err := server.Client().Do(anon)
	require.NoError(t, err)
	defer aresp.Body.Close()
	require.Equal(t, 401, aresp.StatusCode)
}

// Ownership scoping (migration 0025): the listing serves each user their
// OWN chats — the shared wall leaked everyone's conversations into every
// sidebar (the «чужие чаты в моём списке» report). Foreign writes and
// deletes are refused: a stray delete used to remove the chat for its true
// owner.
func TestChatOwnershipScoping(t *testing.T) {
	store := newFakeChatStore()
	server := newChatServer(t, store)
	defer server.Close()

	put := func(token, id, title string) *http.Response {
		t.Helper()
		body := `{"project_id":"omni","title":"` + title + `","transcript":[{"role":"user","content":"hi"}]}`
		req, _ := http.NewRequest(http.MethodPut, server.URL+"/v1/workspace/chats/"+id, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		require.NoError(t, err)
		return resp
	}
	list := func(token string) []workspace.Chat {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/workspace/chats?project=omni", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := server.Client().Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, 200, resp.StatusCode)
		var payload struct {
			Chats []workspace.Chat `json:"chats"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&payload))
		return payload.Chats
	}

	// Two users create their chats in the same project.
	resp := put("writertoken", "mine-1", "writer chat")
	defer resp.Body.Close()
	require.Equal(t, 200, resp.StatusCode)
	resp = put("othertoken", "theirs-1", "other chat")
	defer resp.Body.Close()
	require.Equal(t, 200, resp.StatusCode)

	// Each listing sees only its own chat.
	mine := list("writertoken")
	require.Len(t, mine, 1)
	require.Equal(t, "mine-1", mine[0].ID)
	require.Equal(t, "writer", mine[0].OwnerUserID, "the creator is stamped server-side")
	theirs := list("othertoken")
	require.Len(t, theirs, 1)
	require.Equal(t, "theirs-1", theirs[0].ID)

	// A foreign update is refused (no hijacking content or ownership).
	forbidden := put("othertoken", "mine-1", "hijacked")
	defer forbidden.Body.Close()
	require.Equal(t, 403, forbidden.StatusCode)

	// A foreign delete is refused — it used to remove the chat for the owner.
	del, _ := http.NewRequest(http.MethodDelete, server.URL+"/v1/workspace/chats/theirs-1", nil)
	del.Header.Set("Authorization", "Bearer writertoken")
	dresp, err := server.Client().Do(del)
	require.NoError(t, err)
	defer dresp.Body.Close()
	require.Equal(t, 403, dresp.StatusCode)

	// Both chats still stand for their owners.
	require.Len(t, list("writertoken"), 1)
	require.Len(t, list("othertoken"), 1)
}

// Ownerless legacy rows (owner_user_id = "" — env-token clients of the
// pre-fallback era) used to fold into EVERY admin's sidebar, re-importing
// foreign conversations after the ownership fix. An admin's default listing
// is own chats only; the unattributed pool is reachable through ?all=1.
func TestChatAdminListSkipsOwnerlessRows(t *testing.T) {
	store := newFakeChatStore()
	// Seed directly: an ownerless legacy row and another user's chat.
	store.chats["legacy-1"] = workspace.Chat{ID: "legacy-1", ProjectID: "omni", OwnerUserID: "", Title: "legacy"}
	store.chats["theirs-1"] = workspace.Chat{ID: "theirs-1", ProjectID: "omni", OwnerUserID: "otheruser", Title: "theirs"}

	gate, err := controlplane.NewGate("admintoken:adminuser:admin:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	RegisterChatRoutes(mux, gate, store)
	server := httptest.NewServer(gate.Authenticate(mux))
	defer server.Close()

	// The admin's own chat.
	putOwn := func() *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPut, server.URL+"/v1/workspace/chats/mine-1", strings.NewReader(`{"project_id":"omni","title":"mine","transcript":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer admintoken")
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		require.NoError(t, err)
		return resp
	}
	resp := putOwn()
	defer resp.Body.Close()
	require.Equal(t, 200, resp.StatusCode)

	list := func(all bool) []workspace.Chat {
		t.Helper()
		url := server.URL + "/v1/workspace/chats?project=omni"
		if all {
			url += "&all=1"
		}
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		req.Header.Set("Authorization", "Bearer admintoken")
		resp, err := server.Client().Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, 200, resp.StatusCode)
		var payload struct {
			Chats []workspace.Chat `json:"chats"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&payload))
		return payload.Chats
	}

	ids := func(chats []workspace.Chat) []string {
		out := make([]string, 0, len(chats))
		for _, c := range chats {
			out = append(out, c.ID)
		}
		return out
	}

	// Default listing: the admin's own chat only — no legacy row, no foreign
	// conversation (the «чужой чат в моём списке» report).
	require.Equal(t, []string{"mine-1"}, ids(list(false)))

	// The debugging escape still reaches everything.
	require.ElementsMatch(t, []string{"mine-1", "legacy-1", "theirs-1"}, ids(list(true)))
}

// TestHiddenConversationDuplicate: the UI renders a Matrix thread's answer
// once. The receipt of the delivered answer, its pre-marker twin and the
// second copy of a run result are durable rows the model already skips — the
// message list and the chat transcript must skip them too, while the notice
// (the only trace of a background ask) and the seeded question stay visible.
func TestHiddenConversationDuplicate(t *testing.T) {
	answer := json.RawMessage(`{"text":"Работаю ✅"}`)
	notice := json.RawMessage(`{"text":"Нужен доступ к стенде — подтвердить?"}`)
	result := json.RawMessage(`{"text":"## Итоговый отчёт"}`)
	msg := func(id, source string, meta json.RawMessage, extra ...string) workspace.ConversationMessage {
		m := workspace.ConversationMessage{ID: id, SenderType: "agent", Source: source, Content: answer, Metadata: meta}
		for i := 0; i+1 < len(extra); i += 2 {
			switch extra[i] {
			case "content":
				m.Content = json.RawMessage(extra[i+1])
			case "src_msg":
				m.SourceMessageID = extra[i+1]
			case "sender":
				m.SenderType = extra[i+1]
			}
		}
		return m
	}
	turn := msg("turn-1", "conversation_turn", nil, "src_msg", "human-1")
	receipt := msg("rcpt-1", "matrix_thread:k", json.RawMessage(`{"matrix_reply_receipt":"human-1"}`), "src_msg", "$ev1")
	legacyReceipt := msg("rcpt-old", "matrix_thread:k", nil, "src_msg", "$ev0")
	noticeRow := msg("notice-1", "matrix_thread:k", nil, "content", string(notice), "src_msg", "$ev2")
	seed := msg("seed-1", "matrix_thread:k", json.RawMessage(`{"matrix_ask_seed":"ask-1"}`), "content", string(notice))
	human := msg("human-1", "matrix_thread:k", json.RawMessage(`{"matrix_sender":"@u:omni"}`), "sender", "human", "content", `{"text":"Тест"}`)

	t.Run("matrix receipts are hidden, notices and seeds stay", func(t *testing.T) {
		page := []workspace.ConversationMessage{human, turn, receipt, legacyReceipt, noticeRow, seed}
		hidden := hiddenConversationDuplicate(page)
		require.Equal(t, map[string]bool{"rcpt-1": true, "rcpt-old": true}, hidden)

		transcript := conversationTranscript(page)
		ids := make([]string, 0, len(transcript))
		for _, row := range transcript {
			ids = append(ids, row["id"].(string))
		}
		require.Equal(t, []string{"human-1", "turn-1", "notice-1", "seed-1"}, ids)
	})

	t.Run("a legacy receipt without its answer in the page is kept", func(t *testing.T) {
		require.Empty(t, hiddenConversationDuplicate([]workspace.ConversationMessage{human, legacyReceipt}))
	})

	t.Run("run result is shown once when the thread also holds task_result", func(t *testing.T) {
		taskResult := msg("res-outbox", "task_result", nil, "content", string(result), "src_msg", "bgtask-1-run", "sender", "lead")
		delivery := msg("res-chat", "workspace_chat", json.RawMessage(`{"run_id":"bgtask-1-run"}`), "content", string(result))
		require.Equal(t, map[string]bool{"res-chat": true}, hiddenConversationDuplicate([]workspace.ConversationMessage{taskResult, delivery}))
		// A web chat has no outbox copy: the delivery is the only trace.
		require.Empty(t, hiddenConversationDuplicate([]workspace.ConversationMessage{delivery}))
	})
}
