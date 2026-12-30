package main

// Chat persistence routes (docs/resilience-and-scale.md §4): the UI pushes
// each conversation here after changes and restores from here on any
// device. The transcript is opaque JSON owned by the UI; the backend only
// bounds its size. Writer-gated: anyone who can start runs can keep their
// chats; list scope follows the project filter like other workspace reads.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// chatsStore is the storage surface behind the chat routes (fakes in tests).
type chatsStore interface {
	GetChat(ctx context.Context, id string) (workspace.Chat, error)
	UpsertChat(ctx context.Context, c *workspace.Chat) error
	ListChats(ctx context.Context, projectID string, limit int, scope workspace.ChatScope) ([]workspace.Chat, error)
	DeleteChat(ctx context.Context, id string) error
}

// conversationChatLister — поверхность разговоров conversation-движка.
// Листинг чатов дополняется диалогами движка (та же механика, что у
// desktop-моста appendConversationThreads): иначе список показывал только
// транскрипты, запушенные самим вебом, и чаты десктоп-клиента были в нём
// невидимы (жалоба «чаты не синхронятся»).
type conversationChatLister interface {
	ListConversationsByOwner(ctx context.Context, ownerID string, limit int) ([]workspace.Conversation, error)
	ListConversationMessages(ctx context.Context, conversationID string, after int64, limit int) ([]workspace.ConversationMessage, error)
}

// conversationProjectID — проект разговора (metadata.project_id).
func conversationProjectID(conv workspace.Conversation) string {
	var meta map[string]any
	if len(conv.Metadata) > 0 {
		_ = json.Unmarshal(conv.Metadata, &meta)
	}
	project, _ := meta["project_id"].(string)
	return project
}

// conversationTranscript — сообщения разговора в форме транскрипта веб-чата
// (shape owned by the UI): service-сообщения движка не показываются.
func conversationTranscript(messages []workspace.ConversationMessage) []map[string]any {
	out := make([]map[string]any, 0, len(messages))
	hidden := hiddenConversationDuplicate(messages)
	for _, message := range messages {
		if message.SenderType == "system" || hidden[message.ID] {
			continue
		}
		role := "assistant"
		if message.SenderType == "human" {
			role = "user"
		}
		out = append(out, map[string]any{
			"id":          message.ID,
			"role":        role,
			"content":     desktopConversationText(message.Content),
			"at":          message.CreatedAt,
			"addenda":     []any{},
			"attachments": conversationTranscriptAttachments(message.Attachments),
		})
	}
	return out
}

// matrixReplyReceiptKey — metadata-ключ квитанции Matrix-доставки ответа
// разговора (recordMatrixReplyReceipt).
const matrixReplyReceiptKey = "matrix_reply_receipt"

// hiddenConversationDuplicate помечает записи, которые UI не должен рендерить
// как отдельные реплики: это долговечные записи ТОГО ЖЕ текста, который уже
// показан. БД не трогаем — квитанция нужна, чтобы обычный Reply на ответ бота
// находил свой тред (conversation_outbox.go), а модель эти записи и так
// пропускает (matrixTurnHistory).
//
//  1. квитанция Matrix-доставки ответа (agent, source matrix_thread, маркер
//     matrix_reply_receipt) — текст лежит в conversation_turn;
//  2. квитанция, записанная до появления маркера: agent из matrix_thread без
//     metadata, чей контент байт-в-байт совпадает с conversation_turn той же
//     выдачи (запись уведомления deliverMatrixNotice ответом не совпадает);
//  3. доставка результата (workspace_chat с run_id), когда тот же run уже
//     лежит в треде как task_result — его и видит модель.
func hiddenConversationDuplicate(messages []workspace.ConversationMessage) map[string]bool {
	hidden := make(map[string]bool)
	turnTexts := make(map[string]bool)
	resultRuns := make(map[string]bool)
	for _, message := range messages {
		switch message.Source {
		case "conversation_turn":
			if message.SenderType == "agent" {
				turnTexts[string(message.Content)] = true
			}
		case "task_result":
			resultRuns[message.SourceMessageID] = true
		}
	}
	for _, message := range messages {
		if message.SenderType != "agent" {
			continue
		}
		var meta map[string]any
		_ = json.Unmarshal(message.Metadata, &meta)
		_, receipt := meta[matrixReplyReceiptKey]
		runID, _ := meta["run_id"].(string)
		switch {
		case strings.HasPrefix(message.Source, "matrix_thread:") && receipt:
			hidden[message.ID] = true
		case strings.HasPrefix(message.Source, "matrix_thread:") && len(meta) == 0 && turnTexts[string(message.Content)]:
			hidden[message.ID] = true
		case message.Source == "workspace_chat" && resultRuns[runID]:
			hidden[message.ID] = true
		}
	}
	return hidden
}

// conversationTranscriptAttachments — id вложений в форме UploadedFile веба.
func conversationTranscriptAttachments(raw json.RawMessage) []map[string]any {
	var ids []string
	_ = json.Unmarshal(raw, &ids)
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, map[string]any{"name": id, "path": id, "size": 0})
	}
	return out
}

// conversationChats — проекция диалогов движка в строки листинга чатов.
// Запушенный транскрипт (строка chats с тем же id) важнее проекции;
// разговоры без проекта (диалоги десктопа) видны из любого проекта, с
// проектом — только из своего.
func conversationChats(ctx context.Context, lister conversationChatLister, ownerID, project string, limit int, seen map[string]bool) []workspace.Chat {
	convs, err := lister.ListConversationsByOwner(ctx, ownerID, limit)
	if err != nil {
		return nil
	}
	out := make([]workspace.Chat, 0, len(convs))
	for _, conv := range convs {
		if seen[conv.ID] {
			continue
		}
		convProject := conversationProjectID(conv)
		if convProject != "" && convProject != project {
			continue
		}
		messages, err := lister.ListConversationMessages(ctx, conv.ID, 0, 200)
		if err != nil {
			continue
		}
		transcript := conversationTranscript(messages)
		if len(transcript) == 0 {
			continue
		}
		raw, _ := json.Marshal(transcript)
		out = append(out, workspace.Chat{
			ID:          conv.ID,
			ProjectID:   convProject,
			AgentID:     conv.AgentID,
			OwnerUserID: conv.OwnerID,
			Title:       conv.Title,
			Transcript:  raw,
			UpdatedAt:   conv.UpdatedAt,
		})
	}
	return out
}

func RegisterChatRoutes(mux *http.ServeMux, gate *controlplane.Gate, ws chatsStore) {
	mux.HandleFunc("GET /v1/workspace/chats", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		project := r.URL.Query().Get("project")
		if project == "" {
			writeError(w, 400, errors.New("project query parameter is required"))
			return
		}
		limit := 100
		if raw := r.URL.Query().Get("limit"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
				limit = n
			}
		}
		// Ownership scoping (docs/resilience-and-scale.md §4): everyone lists
		// their OWN chats — a shared wall leaked every user's conversations
		// into every sidebar. Unattributed legacy rows (owner_user_id = '') are
		// visible ONLY through ?all=1 (admin debugging escape): folding them
		// into every admin's sidebar re-imported foreign conversations after
		// the ownership fix — env-token clients of the pre-fallback era left
		// dozens of ownerless rows that all landed in the admin's list.
		scope := workspace.ChatScope{Owners: []string{requestUserID(r)}}
		if principal, ok := controlplane.FromContext(r.Context()); ok && principal.Role >= controlplane.RoleAdmin {
			if r.URL.Query().Get("all") == "1" {
				scope = workspace.ChatScope{All: true}
			}
		}
		chats, err := ws.ListChats(r.Context(), project, limit, scope)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if chats == nil {
			chats = []workspace.Chat{}
		}
		// Диалоги conversation-движка дополняют листинг (см.
		// conversationChatLister): чаты десктоп-клиента видны в вебе.
		if lister, ok := ws.(conversationChatLister); ok && !scope.All {
			seen := make(map[string]bool, len(chats))
			for _, chat := range chats {
				seen[chat.ID] = true
			}
			chats = append(chats, conversationChats(r.Context(), lister, requestUserID(r), project, limit, seen)...)
		}
		writeJSON(w, 200, map[string]any{"chats": chats})
	})

	mux.HandleFunc("PUT /v1/workspace/chats/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		id := r.PathValue("id")
		var req struct {
			ProjectID  string          `json:"project_id"`
			AgentID    string          `json:"agent_id"`
			TaskID     string          `json:"task_id"`
			Title      string          `json:"title"`
			Transcript json.RawMessage `json:"transcript"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, workspace.TranscriptSizeLimit+(1<<16))).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		chat := &workspace.Chat{
			ID: id, ProjectID: req.ProjectID, AgentID: req.AgentID, TaskID: req.TaskID,
			Title: req.Title, Transcript: req.Transcript,
		}
		// Ownership: the creator is stamped on insert and immutable; a later
		// upsert from someone else (or an admin supporting) updates content but
		// never steals the chat. Foreign non-admin writes are refused.
		owner := requestUserID(r)
		if existing, err := ws.GetChat(r.Context(), id); err == nil {
			if existing.OwnerUserID != "" && existing.OwnerUserID != owner {
				if principal, ok := controlplane.FromContext(r.Context()); !ok || principal.Role < controlplane.RoleAdmin {
					writeError(w, 403, errors.New("this chat belongs to another user"))
					return
				}
			}
			chat.OwnerUserID = existing.OwnerUserID
		} else {
			chat.OwnerUserID = owner
		}
		if err := ws.UpsertChat(r.Context(), chat); err != nil {
			writeError(w, 400, err)
			return
		}
		// Dual-write the existing UI transcript into normalized conversation
		// storage. Legacy clients remain compatible while new runtime readers
		// can consume the same durable sequence.
		if syncer, ok := ws.(interface {
			SyncLegacyChat(context.Context, workspace.Chat) error
		}); ok {
			if err := syncer.SyncLegacyChat(r.Context(), *chat); err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
		}
		writeJSON(w, 200, map[string]any{"id": id, "updated_at": chat.UpdatedAt})
	})

	mux.HandleFunc("DELETE /v1/workspace/chats/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		id := r.PathValue("id")
		// Ownership: deleting someone else's chat (it used to be possible —
		// the foreign copy was in the sidebar and the delete hit the shared
		// row) removes THEIR conversation. Owner or admin only.
		if existing, err := ws.GetChat(r.Context(), id); err == nil {
			if existing.OwnerUserID != "" && existing.OwnerUserID != requestUserID(r) {
				if principal, ok := controlplane.FromContext(r.Context()); !ok || principal.Role < controlplane.RoleAdmin {
					writeError(w, 403, errors.New("this chat belongs to another user"))
					return
				}
			}
		} else if !errors.Is(err, workspace.ErrNotFound) {
			writeError(w, 500, err)
			return
		}
		if err := ws.DeleteChat(r.Context(), id); err != nil {
			writeSandboxLikeError(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})
}

// writeSandboxLikeError is writeSandboxProfileError's mapping reused for any
// store error surface: not-found → 404, everything else → 400.
func writeSandboxLikeError(w http.ResponseWriter, err error) {
	if errors.Is(err, workspace.ErrNotFound) {
		writeError(w, 404, err)
		return
	}
	writeError(w, 400, err)
}
