package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Conversation is the durable identity for a human-agent dialogue. It is
// independent of rooms, projects and the task/run lifecycles.
type Conversation struct {
	ID                  string          `json:"id"`
	OrganizationID      string          `json:"organization_id"`
	OwnerID             string          `json:"owner_id,omitempty"`
	AgentID             string          `json:"agent_id,omitempty"`
	Status              string          `json:"status"`
	Title               string          `json:"title,omitempty"`
	LastMessageSequence int64           `json:"last_message_sequence"`
	ContextVersion      int64           `json:"context_version"`
	Metadata            json.RawMessage `json:"metadata,omitempty"`
	CreatedAt           time.Time       `json:"created_at"`
	UpdatedAt           time.Time       `json:"updated_at"`
}

// ConversationMessage is one normalized, ordered event in a conversation.
// Content and attachments remain JSON so transports can preserve rich payloads.
type ConversationMessage struct {
	ID              string          `json:"id"`
	OrganizationID  string          `json:"organization_id"`
	ConversationID  string          `json:"conversation_id"`
	Sequence        int64           `json:"sequence"`
	ParentMessageID string          `json:"parent_message_id,omitempty"`
	SenderType      string          `json:"sender_type"`
	SenderID        string          `json:"sender_id,omitempty"`
	MessageType     string          `json:"message_type"`
	Content         json.RawMessage `json:"content"`
	Attachments     json.RawMessage `json:"attachments,omitempty"`
	Source          string          `json:"source,omitempty"`
	SourceMessageID string          `json:"source_message_id,omitempty"`
	SourceThreadID  string          `json:"source_thread_id,omitempty"`
	Status          string          `json:"status"`
	CreatedAt       time.Time       `json:"created_at"`
	ProcessedAt     *time.Time      `json:"processed_at,omitempty"`
	Metadata        json.RawMessage `json:"metadata,omitempty"`
	// Обновление метаданных разговора при сохранении ответа в outbox.
	ConversationMetadataPatch json.RawMessage `json:"-"`
}

// ConversationInteraction is a routing projection of a domain operation.
// HumanRequest and ArtifactReview remain the source of truth for decisions.
type ConversationInteraction struct {
	ID               string               `json:"id"`
	ConversationID   string               `json:"conversation_id"`
	OriginMessageID  string               `json:"origin_message_id,omitempty"`
	SourceMessageID  string               `json:"source_message_id,omitempty"`
	InteractionType  string               `json:"interaction_type"`
	DomainObjectType string               `json:"domain_object_type"`
	DomainObjectID   string               `json:"domain_object_id"`
	TargetVersion    *int                 `json:"target_version,omitempty"`
	AssignedTo       string               `json:"assigned_to,omitempty"`
	Status           string               `json:"status"`
	CreatedAt        time.Time            `json:"created_at"`
	ExpiresAt        *time.Time           `json:"expires_at,omitempty"`
	ResolvedAt       *time.Time           `json:"resolved_at,omitempty"`
	Reference        InteractionReference `json:"reference"`
}

type InteractionReference struct {
	Type            string `json:"type"`
	ID              string `json:"id"`
	Version         *int   `json:"version,omitempty"`
	SourceMessageID string `json:"source_message_id,omitempty"`
}

func (interaction ConversationInteraction) InteractionReference() InteractionReference {
	return InteractionReference{
		Type: interaction.InteractionType, ID: interaction.DomainObjectID,
		Version: interaction.TargetVersion, SourceMessageID: interaction.SourceMessageID,
	}
}

type ConversationTask struct {
	ID              string     `json:"id"`
	ConversationID  string     `json:"conversation_id"`
	OriginMessageID string     `json:"origin_message_id,omitempty"`
	TaskID          string     `json:"task_id"`
	RunID           string     `json:"run_id,omitempty"`
	ProjectID       string     `json:"project_id,omitempty"`
	Status          string     `json:"status"`
	CreatedAt       time.Time  `json:"created_at"`
	CompletedAt     *time.Time `json:"completed_at,omitempty"`
}

func (s *Store) ListConversationTasks(ctx context.Context, conversationID string) ([]ConversationTask, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, conversation_id, COALESCE(origin_message_id,''), task_id, run_id, project_id,
		 status, created_at, completed_at FROM conversation_task WHERE conversation_id=$1 ORDER BY created_at DESC`, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]ConversationTask, 0)
	for rows.Next() {
		var item ConversationTask
		if err := rows.Scan(&item.ID, &item.ConversationID, &item.OriginMessageID, &item.TaskID,
			&item.RunID, &item.ProjectID, &item.Status, &item.CreatedAt, &item.CompletedAt); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// UpsertConversationInteraction keeps the routing projection aligned with
// its domain operation while retaining the original identity and creation time.
func (s *Store) UpsertConversationInteraction(ctx context.Context, interaction ConversationInteraction) error {
	if interaction.ID == "" || interaction.ConversationID == "" || interaction.InteractionType == "" || interaction.DomainObjectType == "" || interaction.DomainObjectID == "" {
		return errors.New("interaction identity, conversation and domain object are required")
	}
	if interaction.Status == "" {
		interaction.Status = "pending"
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO conversation_interaction
		 (id, conversation_id, origin_message_id, source_message_id, interaction_type, domain_object_type, domain_object_id,
		  target_version, assigned_to, status, expires_at, resolved_at)
		 VALUES ($1,$2,NULLIF($3,''),$4,$5,$6,$7,$8,$9,$10,$11,$12)
		 ON CONFLICT (interaction_type, domain_object_id, conversation_id) DO UPDATE SET
		   origin_message_id = COALESCE(conversation_interaction.origin_message_id, EXCLUDED.origin_message_id),
		   source_message_id = COALESCE(NULLIF(EXCLUDED.source_message_id,''), conversation_interaction.source_message_id),
		   target_version = COALESCE(EXCLUDED.target_version, conversation_interaction.target_version),
		   assigned_to = NULLIF(EXCLUDED.assigned_to,''), status = EXCLUDED.status,
		   expires_at = COALESCE(EXCLUDED.expires_at, conversation_interaction.expires_at),
		   resolved_at = EXCLUDED.resolved_at`,
		interaction.ID, interaction.ConversationID, interaction.OriginMessageID, interaction.SourceMessageID,
		interaction.InteractionType, interaction.DomainObjectType, interaction.DomainObjectID, interaction.TargetVersion,
		interaction.AssignedTo, interaction.Status, interaction.ExpiresAt, interaction.ResolvedAt)
	return err
}

func (s *Store) ListConversationInteractions(ctx context.Context, conversationID string) ([]ConversationInteraction, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, conversation_id, COALESCE(origin_message_id,''), source_message_id, interaction_type, domain_object_type,
		 domain_object_id, target_version, assigned_to, status, created_at, expires_at, resolved_at
		 FROM conversation_interaction WHERE conversation_id=$1 ORDER BY created_at DESC`, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]ConversationInteraction, 0)
	for rows.Next() {
		var item ConversationInteraction
		if err := rows.Scan(&item.ID, &item.ConversationID, &item.OriginMessageID, &item.SourceMessageID, &item.InteractionType,
			&item.DomainObjectType, &item.DomainObjectID, &item.TargetVersion, &item.AssignedTo,
			&item.Status, &item.CreatedAt, &item.ExpiresAt, &item.ResolvedAt); err != nil {
			return nil, err
		}
		item.Reference = item.InteractionReference()
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) SetConversationInteractionStatus(ctx context.Context, conversationID, interactionType, domainObjectID, status string) error {
	if status == "" {
		return errors.New("interaction status is required")
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE conversation_interaction SET status=$4,
		 resolved_at=CASE WHEN $4 IN ('answered','approved','rejected','cancelled','expired','resolved') THEN now() ELSE NULL END
		 WHERE conversation_id=$1 AND interaction_type=$2 AND domain_object_id=$3`,
		conversationID, interactionType, domainObjectID, status)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

const conversationColumns = `id, organization_id, owner_id, agent_id, status, title,
 last_message_sequence, context_version, metadata, created_at, updated_at`

// CreateConversation inserts a new durable conversation. IDs are supplied by
// the caller so API and transport idempotency policies remain explicit.
func (s *Store) CreateConversation(ctx context.Context, c *Conversation) error {
	if c == nil || strings.TrimSpace(c.ID) == "" {
		return errors.New("conversation id is required")
	}
	if c.Status == "" {
		c.Status = "active"
	}
	if c.Status != "active" && c.Status != "archived" {
		return fmt.Errorf("invalid conversation status %q", c.Status)
	}
	if len(c.Metadata) == 0 {
		c.Metadata = json.RawMessage(`{}`)
	}
	if !json.Valid(c.Metadata) {
		return errors.New("conversation metadata must be valid JSON")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx,
		`INSERT INTO conversation (id, organization_id, owner_id, agent_id, status, title, metadata)
		 VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (id) DO NOTHING`,
		c.ID, c.OrganizationID, c.OwnerID, c.AgentID, c.Status, c.Title, []byte(c.Metadata))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	for _, participant := range []struct{ kind, id string }{{"human", c.OwnerID}, {"agent", c.AgentID}} {
		if participant.id == "" {
			continue
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO conversation_participant (conversation_id, participant_type, participant_id)
			 VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, c.ID, participant.kind, participant.id); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return s.pool.QueryRow(ctx, `SELECT `+conversationColumns+` FROM conversation WHERE id=$1`, c.ID).
		Scan(&c.ID, &c.OrganizationID, &c.OwnerID, &c.AgentID, &c.Status, &c.Title,
			&c.LastMessageSequence, &c.ContextVersion, &c.Metadata, &c.CreatedAt, &c.UpdatedAt)
}

// GetConversation returns one conversation. Authorization is enforced by the
// API/adapter using the organization and participant fields.
func (s *Store) GetConversation(ctx context.Context, id string) (Conversation, error) {
	var c Conversation
	err := s.pool.QueryRow(ctx, `SELECT `+conversationColumns+` FROM conversation WHERE id=$1`, id).
		Scan(&c.ID, &c.OrganizationID, &c.OwnerID, &c.AgentID, &c.Status, &c.Title,
			&c.LastMessageSequence, &c.ContextVersion, &c.Metadata, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// ListConversationsByOwner returns a user's conversations, most recently
// updated first. The desktop thread list uses it to show chats that have no
// run behind them (direct web and desktop conversations).
func (s *Store) ListConversationsByOwner(ctx context.Context, ownerID string, limit int) ([]Conversation, error) {
	if strings.TrimSpace(ownerID) == "" {
		return nil, errors.New("owner id is required")
	}
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+conversationColumns+` FROM conversation WHERE owner_id=$1
		 ORDER BY updated_at DESC, id DESC LIMIT $2`, ownerID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Conversation{}
	for rows.Next() {
		var c Conversation
		if err := rows.Scan(&c.ID, &c.OrganizationID, &c.OwnerID, &c.AgentID, &c.Status, &c.Title,
			&c.LastMessageSequence, &c.ContextVersion, &c.Metadata, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteConversation removes one conversation (the desktop dialog's delete
// action). Messages, turns, transports, participants and task links cascade
// from the conversation row; conversation_outbox carries no FK, so its rows
// are swept explicitly — the same orphan sweep DeleteArtifact does for
// version bodies.
func (s *Store) DeleteConversation(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM conversation WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	_, _ = s.pool.Exec(ctx, `DELETE FROM conversation_outbox WHERE conversation_id=$1`, id)
	return nil
}

// BindConversationSource associates a stable transport chat/room with a
// conversation. A transport identity cannot silently be rebound to another
// conversation; callers must explicitly migrate the mapping if needed.
func (s *Store) BindConversationSource(ctx context.Context, organizationID, source, sourceConversationID, conversationID string) error {
	if strings.TrimSpace(source) == "" || strings.TrimSpace(sourceConversationID) == "" || strings.TrimSpace(conversationID) == "" {
		return errors.New("source, source_conversation_id and conversation_id are required")
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO conversation_transport (organization_id, source, source_conversation_id, conversation_id)
		 VALUES ($1,$2,$3,$4) ON CONFLICT (organization_id, source, source_conversation_id) DO NOTHING`,
		organizationID, source, sourceConversationID, conversationID)
	if err != nil {
		return err
	}
	var boundID string
	err = s.pool.QueryRow(ctx,
		`SELECT conversation_id FROM conversation_transport
		 WHERE organization_id=$1 AND source=$2 AND source_conversation_id=$3`,
		organizationID, source, sourceConversationID).Scan(&boundID)
	if err != nil {
		return err
	}
	if boundID != conversationID {
		return fmt.Errorf("%w: transport conversation already bound", ErrConflict)
	}
	return nil
}

// ResolveConversationSource returns the conversation bound to one transport
// room or chat identity.
func (s *Store) ResolveConversationSource(ctx context.Context, organizationID, source, sourceConversationID string) (Conversation, error) {
	var id string
	err := s.pool.QueryRow(ctx,
		`SELECT conversation_id FROM conversation_transport
		 WHERE organization_id=$1 AND source=$2 AND source_conversation_id=$3`,
		organizationID, source, sourceConversationID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Conversation{}, ErrNotFound
	}
	if err != nil {
		return Conversation{}, err
	}
	return s.GetConversation(ctx, id)
}

// ConversationTransportSource returns the transport binding of a conversation
// — the reverse of ResolveConversationSource. Outbox recovery needs it: a
// stale queued turn stores only the hashed conversation id, and the chat
// address for redelivery lives on the binding.
func (s *Store) ConversationTransportSource(ctx context.Context, conversationID string) (source, sourceConversationID string, err error) {
	err = s.pool.QueryRow(ctx,
		`SELECT source, source_conversation_id FROM conversation_transport
		 WHERE conversation_id=$1 ORDER BY created_at LIMIT 1`, conversationID).Scan(&source, &sourceConversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNotFound
	}
	return source, sourceConversationID, err
}

// ConversationThreadIDsByTasks — поток десктопа, из которого запущена работа
// (обратная связь «сообщение → запущенная работа»): список ранов десктопа
// отмечает каждым раном диалог-родитель, чтобы кнопка «открыть диалог» вела
// к беседе, породившей запуск. Ключи результата — id задачи ИЛИ рана
// (кто из них непустой), значение — сырой ключ потока («task:<id>»,
// «agent:<id>» или без префикса); префикс снимает вызывающий.
func (s *Store) ConversationThreadIDsByTasks(ctx context.Context, taskIDs, runIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(taskIDs) == 0 && len(runIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT COALESCE(link.task_id, ''), COALESCE(link.run_id, ''), c.metadata->>'desktop_thread'
		FROM conversation_task link
		JOIN conversation c ON c.id = link.conversation_id
		WHERE c.metadata->>'desktop_thread' <> ''
		  AND ((link.task_id <> '' AND link.task_id = ANY($1)) OR (link.run_id <> '' AND link.run_id = ANY($2)))`,
		taskIDs, runIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var taskID, runID, thread string
		if err := rows.Scan(&taskID, &runID, &thread); err != nil {
			return nil, err
		}
		if taskID != "" {
			out[taskID] = thread
		}
		if runID != "" {
			out[runID] = thread
		}
	}
	return out, rows.Err()
}

// AddConversationParticipant records a participant the first time they speak
// in a transport conversation.
func (s *Store) AddConversationParticipant(ctx context.Context, conversationID, participantType, participantID string) error {
	if !validConversationParticipantType(participantType) || strings.TrimSpace(participantID) == "" {
		return errors.New("valid participant_type and participant_id are required")
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO conversation_participant (conversation_id, participant_type, participant_id)
		 VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, conversationID, participantType, participantID)
	return err
}

// LinkConversationTask records the existing Task Runtime identity and the
// message that initiated it. Repeated updates (for example, follow-up runs)
// keep one task link while refreshing its latest run and state.
func (s *Store) LinkConversationTask(ctx context.Context, conversationID, originMessageID, taskID, runID, projectID, status string) error {
	if strings.TrimSpace(conversationID) == "" || strings.TrimSpace(taskID) == "" {
		return errors.New("conversation_id and task_id are required")
	}
	if status == "" {
		status = "active"
	}
	linkID := "ctask-" + stableConversationKey(conversationID, taskID)
	// UI ведёт историю чата у себя и присылает origin_message_id, которого в
	// базе нет (локальный id до запуска рана). Вместо нарушения FK такое
	// сообщение просто не связывается: ссылка — проекция, а не факт.
	_, err := s.pool.Exec(ctx,
		`INSERT INTO conversation_task (id, conversation_id, origin_message_id, task_id, run_id, project_id, status)
		 VALUES ($1,$2,(SELECT m.id FROM conversation_message m WHERE m.id = NULLIF($3,'') AND m.conversation_id = $2),$4,$5,$6,$7)
		 ON CONFLICT (conversation_id, task_id) DO UPDATE SET
		   origin_message_id = COALESCE(conversation_task.origin_message_id, EXCLUDED.origin_message_id),
		   run_id = NULLIF(EXCLUDED.run_id,''), project_id = NULLIF(EXCLUDED.project_id,''), status = EXCLUDED.status,
		   completed_at = CASE WHEN EXCLUDED.status IN ('completed','failed','cancelled') THEN now() ELSE NULL END`,
		linkID, conversationID, originMessageID, taskID, runID, projectID, status)
	return err
}

// Статусы сообщения, связанные с правкой человеком.
//
// `edited` — человек исправил это сообщение, и разговор пошёл с него заново;
// `superseded` — сообщение вытеснено правкой более раннего и в активную историю
// не входит. История при этом не удаляется: вытесненные сообщения остаются в
// базе и доступны через ListAllConversationMessages для разбора.
const (
	MessageStatusEdited     = "edited"
	MessageStatusSuperseded = "superseded"
)

// IsActiveConversationMessage — входит ли сообщение в активную ветку
// разговора. Вытесненные правкой сообщения из неё исключены: и лента, и
// контекст модели читают именно активную ветку.
func IsActiveConversationMessage(m ConversationMessage) bool {
	return m.Status != MessageStatusSuperseded
}

const conversationMessageColumns = `id, organization_id, conversation_id, sequence, parent_message_id,
 sender_type, sender_id, message_type, content, attachments, source, source_message_id,
 source_thread_id, status, created_at, processed_at, metadata`

// CanContinueMatrixTask проверяет, доставлен ли итог текущего запуска.
func CanContinueMatrixTask(status string) bool {
	switch status {
	case "completed", "failed", "cancelled":
		return true
	default:
		return false
	}
}

// ReserveConversationTask сохраняет задачу и её привязку одной транзакцией
// перед запуском исполнителя (docs/conversational-runtime-refactoring.md
// §6.3–§6.5). Резервация ключуется ПАРОЙ (conversation_id, task_id): один
// разговор может нести много задач — каждую со своими запусками и собственным
// жизненным циклом; повтор того же ключа — идемпотентное восстановление
// (продолжение/амендмент), а не конфликт.
func (s *Store) ReserveConversationTask(ctx context.Context, conversation Conversation, originMessageID string, task Task, runID, amendRunID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var owner string
	if err := tx.QueryRow(ctx, `SELECT owner_id FROM conversation WHERE id=$1 FOR UPDATE`, conversation.ID).Scan(&owner); err != nil {
		return err
	}
	if owner == "" || owner != conversation.OwnerID {
		return ErrConflict
	}
	var authorized bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM conversation_message
		WHERE id=$1 AND conversation_id=$2 AND sender_type='human' AND sender_id=$3)`,
		originMessageID, conversation.ID, owner).Scan(&authorized); err != nil {
		return err
	}
	if !authorized {
		return ErrConflict
	}
	var existingTaskID, projectID *string
	var existingRunID, status string
	err = tx.QueryRow(ctx, `SELECT task_id, project_id, run_id, status FROM conversation_task WHERE conversation_id=$1 AND task_id=$2 LIMIT 1`,
		conversation.ID, task.ID).Scan(&existingTaskID, &projectID, &existingRunID, &status)
	if err == nil {
		if existingTaskID == nil || *existingTaskID != task.ID || projectID == nil || *projectID != task.ProjectID {
			return ErrConflict
		}
		if existingRunID != runID {
			if amendRunID == "" || existingRunID != amendRunID || !CanContinueMatrixTask(status) {
				return ErrConflict
			}
			// Смена запуска сохраняет одну задачу и проверяет её последнюю привязку под блокировкой.
			tag, err := tx.Exec(ctx, `UPDATE conversation_task SET run_id=$3, status='starting', completed_at=NULL
				WHERE conversation_id=$1 AND task_id=$2 AND run_id=$4 AND status=$5`,
				conversation.ID, task.ID, runID, amendRunID, status)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return ErrConflict
			}
			// Сохраняем исходный run ID для повтора хода после сбоя.
			if _, err := tx.Exec(ctx, `UPDATE conversation_message
				SET metadata=jsonb_set(COALESCE(metadata,'{}'::jsonb), '{amend_run_id}', to_jsonb($2::text), true)
				WHERE id=$1`, originMessageID, amendRunID); err != nil {
				return err
			}
		}
		return tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if amendRunID != "" {
		return ErrConflict
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workspace_task (id, project_id, agent_id, title, prompt, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,now(),now()) ON CONFLICT (id) DO NOTHING`, task.ID, task.ProjectID, nullString(task.AgentID), task.Title, task.Prompt); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO conversation_task (id, conversation_id, origin_message_id, task_id, run_id, project_id, status)
		VALUES ($1,$2,$3,$4,$5,$6,'starting')`, "ctask-"+stableConversationKey(conversation.ID, task.ID),
		conversation.ID, originMessageID, task.ID, runID, task.ProjectID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ListActiveConversationTasks is the stalled-delivery set (§13.3): links
// stuck 'active' long enough that the normal outbox delivery should have
// landed already — a lost or never-written run_answer row over a finished
// run never heals without a scan (долечивание RedeliverStalledResults).
func (s *Store) ListActiveConversationTasks(ctx context.Context, olderThan time.Duration, limit int) ([]ConversationTask, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	cutoff := time.Now().UTC().Add(-olderThan)
	rows, err := s.pool.Query(ctx,
		`SELECT id, conversation_id, COALESCE(origin_message_id,''), task_id, run_id, project_id,
		 status, created_at, completed_at FROM conversation_task
		 WHERE status='active' AND created_at < $2 ORDER BY created_at LIMIT $1`, limit, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConversationTask
	for rows.Next() {
		var item ConversationTask
		if err := rows.Scan(&item.ID, &item.ConversationID, &item.OriginMessageID, &item.TaskID,
			&item.RunID, &item.ProjectID, &item.Status, &item.CreatedAt, &item.CompletedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ListStartingConversationTasks is the launch recovery set (docs/
// conversational-runtime-refactoring.md §6.4): durable reservations whose
// Temporal start was lost between the write and ExecuteWorkflow. The grace
// window keeps in-flight launches (the RPC takes seconds) out of the set.
func (s *Store) ListStartingConversationTasks(ctx context.Context, olderThan time.Duration, limit int) ([]ConversationTask, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	cutoff := time.Now().UTC().Add(-olderThan)
	rows, err := s.pool.Query(ctx,
		`SELECT id, conversation_id, COALESCE(origin_message_id,''), task_id, run_id, project_id,
		 status, created_at, completed_at FROM conversation_task
		 WHERE status='starting' AND created_at < $2 ORDER BY created_at LIMIT $1`, limit, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConversationTask
	for rows.Next() {
		var item ConversationTask
		if err := rows.Scan(&item.ID, &item.ConversationID, &item.OriginMessageID, &item.TaskID,
			&item.RunID, &item.ProjectID, &item.Status, &item.CreatedAt, &item.CompletedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) ActivateMatrixConversationTask(ctx context.Context, conversationID, taskID, runID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE conversation_task SET status='active'
		WHERE conversation_id=$1 AND task_id=$2 AND run_id=$3 AND status='starting'`, conversationID, taskID, runID)
	return err
}

// FinishMatrixConversationTask обновляет статус только у текущего запуска треда.
func (s *Store) FinishMatrixConversationTask(ctx context.Context, conversationID, taskID, runID, status string) error {
	_, err := s.pool.Exec(ctx, `UPDATE conversation_task SET status=$4, completed_at=now()
		WHERE conversation_id=$1 AND task_id=$2 AND run_id=$3 AND status IN ('starting','active')`,
		conversationID, taskID, runID, status)
	return err
}

func scanConversationMessage(row interface{ Scan(...any) error }) (ConversationMessage, error) {
	var m ConversationMessage
	var parent *string
	err := row.Scan(&m.ID, &m.OrganizationID, &m.ConversationID, &m.Sequence, &parent,
		&m.SenderType, &m.SenderID, &m.MessageType, &m.Content, &m.Attachments, &m.Source,
		&m.SourceMessageID, &m.SourceThreadID, &m.Status, &m.CreatedAt, &m.ProcessedAt, &m.Metadata)
	if parent != nil {
		m.ParentMessageID = *parent
	}
	return m, err
}

// AppendConversationMessage atomically allocates the next per-conversation
// sequence and persists the event. Repeated transport events return the
// original message with duplicate=true, including concurrent retries.
func (s *Store) AppendConversationMessage(ctx context.Context, m *ConversationMessage) (ConversationMessage, bool, error) {
	if err := prepareConversationMessage(m); err != nil {
		return ConversationMessage{}, false, err
	}
	if existing, duplicate, err := s.findConversationMessageBySource(ctx, m); err != nil || duplicate {
		return existing, duplicate, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ConversationMessage{}, false, err
	}
	defer tx.Rollback(ctx)
	created, duplicate, err := s.appendConversationMessageTx(ctx, tx, m)
	if err != nil || duplicate {
		return created, duplicate, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ConversationMessage{}, false, err
	}
	return created, false, nil
}

// AppendConversationMessageWithOutbox persists the message and its outbound
// delivery unit in ONE transaction (docs/conversational-runtime.md §13.3):
// a crash between the two can never leave an answer that is stored but never
// delivered, or a delivery promise whose answer does not exist. A duplicate
// message (turn retry after a crash that already committed both) returns the
// stored row and enqueues nothing.
func (s *Store) AppendConversationMessageWithOutbox(ctx context.Context, m *ConversationMessage, event *ConversationOutboxEvent) (ConversationMessage, bool, error) {
	if event == nil || strings.TrimSpace(event.ID) == "" || strings.TrimSpace(event.EventType) == "" {
		return ConversationMessage{}, false, errors.New("outbox event id and event_type are required")
	}
	if err := prepareConversationMessage(m); err != nil {
		return ConversationMessage{}, false, err
	}
	if existing, duplicate, err := s.findConversationMessageBySource(ctx, m); err != nil || duplicate {
		return existing, duplicate, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ConversationMessage{}, false, err
	}
	defer tx.Rollback(ctx)
	created, duplicate, err := s.appendConversationMessageTx(ctx, tx, m)
	if err != nil || duplicate {
		return created, duplicate, err
	}
	if event.OrganizationID == "" {
		event.OrganizationID = m.OrganizationID
	}
	if len(m.ConversationMetadataPatch) != 0 {
		if _, err := tx.Exec(ctx, `UPDATE conversation SET metadata=COALESCE(metadata, '{}'::jsonb) || $2::jsonb
			WHERE id=$1`, m.ConversationID, []byte(m.ConversationMetadataPatch)); err != nil {
			return ConversationMessage{}, false, err
		}
	}
	if event.ConversationID == "" {
		event.ConversationID = m.ConversationID
	}
	payload := event.Payload
	if len(payload) == 0 {
		payload = json.RawMessage(`{}`)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO conversation_outbox (id, organization_id, conversation_id, event_type, payload, status)
		 VALUES ($1,$2,$3,$4,$5,'pending') ON CONFLICT (id) DO NOTHING`,
		event.ID, event.OrganizationID, event.ConversationID, event.EventType, payload); err != nil {
		return ConversationMessage{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ConversationMessage{}, false, err
	}
	return created, false, nil
}

// prepareConversationMessage validates and defaults one message before the
// append path. Shared by the plain and the outbox-coupled append.
func prepareConversationMessage(m *ConversationMessage) error {
	if m == nil || strings.TrimSpace(m.ID) == "" || strings.TrimSpace(m.ConversationID) == "" {
		return errors.New("message id and conversation_id are required")
	}
	if !validConversationParticipantType(m.SenderType) {
		return fmt.Errorf("invalid sender_type %q", m.SenderType)
	}
	if m.MessageType == "" {
		m.MessageType = "text"
	}
	if m.Status == "" {
		m.Status = "received"
	}
	if !json.Valid(m.Content) || (len(m.Attachments) > 0 && !json.Valid(m.Attachments)) || (len(m.Metadata) > 0 && !json.Valid(m.Metadata)) {
		return errors.New("message content, attachments and metadata must be valid JSON")
	}
	if len(m.Attachments) == 0 {
		m.Attachments = json.RawMessage(`[]`)
	}
	if len(m.Metadata) == 0 {
		m.Metadata = json.RawMessage(`{}`)
	}
	return nil
}

// findConversationMessageBySource resolves the duplicate-delivery fast path:
// a repeated transport event returns the original row without touching the
// sequence counter.
func (s *Store) findConversationMessageBySource(ctx context.Context, m *ConversationMessage) (ConversationMessage, bool, error) {
	if m.Source != "" && m.SourceMessageID != "" {
		if existing, err := s.getConversationMessageBySource(ctx, m.OrganizationID, m.Source, m.SourceMessageID); err == nil {
			if existing.ConversationID != m.ConversationID {
				return ConversationMessage{}, false, ErrConflict
			}
			return existing, true, nil
		} else if !errors.Is(err, ErrNotFound) {
			return ConversationMessage{}, false, err
		}
	}
	// One run delivers its answer once per conversation: the task-result outbox
	// and the legacy workspace_chat sync each append the same answer under their
	// OWN source keys (run id vs client message id), so the source-key dedup
	// above cannot see them as one — the web chat showed every background task's
	// answer twice. Dedupe on the run linkage both sources share, and require
	// the same text: a run may legitimately post more than one message into a
	// chat, and only an identical answer is a duplicate delivery.
	if runID := conversationMessageRunID(m); runID != "" {
		if existing, err := s.getConversationMessageByRunText(ctx, m.ConversationID, runID, conversationMessageTextOf(m.Content)); err == nil {
			return existing, true, nil
		} else if !errors.Is(err, ErrNotFound) {
			return ConversationMessage{}, false, err
		}
	}
	return ConversationMessage{}, false, nil
}

// conversationMessageRunID extracts the run a conversation message belongs to.
// The task-result delivery keys on the run id in source_message_id; the legacy
// workspace_chat sync records the same id in metadata.run_id.
func conversationMessageRunID(m *ConversationMessage) string {
	switch m.Source {
	case "task_result":
		return strings.TrimSpace(m.SourceMessageID)
	case "workspace_chat":
		if len(m.Metadata) > 0 {
			var meta map[string]string
			if json.Unmarshal(m.Metadata, &meta) == nil {
				return strings.TrimSpace(meta["run_id"])
			}
		}
	}
	return ""
}

// conversationMessageTextOf extracts the text body of a message's JSON content
// ({ "text": … }).
func conversationMessageTextOf(content json.RawMessage) string {
	if len(content) == 0 {
		return ""
	}
	var body struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &body) != nil {
		return ""
	}
	return body.Text
}

// getConversationMessageByRunText resolves the cross-source duplicate: the same
// run's answer already present in the conversation under either delivery path.
func (s *Store) getConversationMessageByRunText(ctx context.Context, conversationID, runID, text string) (ConversationMessage, error) {
	m, err := scanConversationMessage(s.pool.QueryRow(ctx,
		`SELECT `+conversationMessageColumns+` FROM conversation_message
		 WHERE conversation_id=$1
		   AND ((source='task_result' AND source_message_id=$2) OR metadata->>'run_id'=$2)
		   AND content->>'text'=$3
		 LIMIT 1`, conversationID, runID, text))
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// appendConversationMessageTx runs the sequence allocation and the insert on
// an open transaction, so callers can couple the append with further writes
// (the outbox insert) atomically. lookupExisting resolves the 23505 race
// against the same source key outside the aborted transaction.
func (s *Store) appendConversationMessageTx(ctx context.Context, tx pgx.Tx, m *ConversationMessage) (ConversationMessage, bool, error) {
	// Row update is the cross-process serialization point for sequence
	// allocation. It does not hold a lock during model execution.
	err := tx.QueryRow(ctx,
		`UPDATE conversation SET last_message_sequence=last_message_sequence+1, updated_at=now()
		 WHERE id=$1 RETURNING last_message_sequence, organization_id`, m.ConversationID).
		Scan(&m.Sequence, &m.OrganizationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ConversationMessage{}, false, ErrNotFound
	}
	if err != nil {
		return ConversationMessage{}, false, err
	}
	var parent any
	if m.ParentMessageID != "" {
		parent = m.ParentMessageID
	}
	if m.Status == "received" {
		m.Status = "persisted"
	}
	createdAt := m.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	row := tx.QueryRow(ctx,
		`INSERT INTO conversation_message
		 (id, organization_id, conversation_id, sequence, parent_message_id, sender_type, sender_id,
		  message_type, content, attachments, source, source_message_id, source_thread_id, status, created_at, metadata)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		 RETURNING `+conversationMessageColumns,
		m.ID, m.OrganizationID, m.ConversationID, m.Sequence, parent, m.SenderType, m.SenderID,
		m.MessageType, []byte(m.Content), []byte(m.Attachments), m.Source, m.SourceMessageID,
		m.SourceThreadID, m.Status, createdAt, []byte(m.Metadata))
	created, err := scanConversationMessage(row)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			_ = tx.Rollback(ctx)
			// Two dedup keys can name the same message. The id IS the message
			// identity: the workspace chat adopts the durable response's server id
			// (msg-hash, source=workspace_chat_response) as its transcript entry id,
			// so the transcript import re-states an existing row under its OWN
			// source key. The source lookup below matches only on
			// (source, source_message_id) and misses exactly this case — every chat
			// sync after the first direct answer 500'd on the PK hit (2026-12-02).
			// Resolve by id first; the source-key lookup stays for the pure
			// duplicate-delivery race.
			if existing, lookupErr := s.getConversationMessageByID(ctx, m.ID); lookupErr == nil {
				if existing.ConversationID != m.ConversationID {
					return ConversationMessage{}, false, ErrConflict
				}
				return existing, true, nil
			} else if !errors.Is(lookupErr, ErrNotFound) {
				return ConversationMessage{}, false, lookupErr
			}
			if m.Source == "" || m.SourceMessageID == "" {
				return ConversationMessage{}, false, ErrConflict
			}
			existing, lookupErr := s.getConversationMessageBySource(ctx, m.OrganizationID, m.Source, m.SourceMessageID)
			if lookupErr == nil {
				if existing.ConversationID != m.ConversationID {
					return ConversationMessage{}, false, ErrConflict
				}
				return existing, true, nil
			}
			return ConversationMessage{}, false, lookupErr
		}
		return ConversationMessage{}, false, err
	}
	return created, false, nil
}

// AppendConversationTurnResponse commits the direct-turn answer and the human
// message's completion in ONE transaction. Splitting them (append here, a
// status stamp there) left a crash window between the two writes: the answer
// was durable but the human message stayed 'processing' forever — and the
// per-conversation queue (TryAcquireConversationTurn's earlierPending) treats
// a processing/persisted message as a blocker, so the whole talk bricked with
// «request timed out after 60s» on every later send, load or no load.
func (s *Store) AppendConversationTurnResponse(ctx context.Context, turnID string, response *ConversationMessage) (ConversationMessage, bool, error) {
	if err := prepareConversationMessage(response); err != nil {
		return ConversationMessage{}, false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ConversationMessage{}, false, err
	}
	created, duplicate, err := s.appendConversationMessageTx(ctx, tx, response)
	if err != nil {
		// The 23505 race already rolled the tx back inside the helper.
		_ = tx.Rollback(ctx)
		return ConversationMessage{}, false, err
	}
	if duplicate {
		// The response committed earlier (a redo raced us to the same stable
		// id): the tx is gone, so stamp the completion in its own statement.
		return created, true, s.SetConversationMessageStatus(ctx, turnID, "completed")
	}
	if _, err := tx.Exec(ctx,
		`UPDATE conversation_message SET status='completed', processed_at=now()
		 WHERE id=$1 AND sender_type='human' AND status <> 'completed'`, turnID); err != nil {
		_ = tx.Rollback(ctx)
		return ConversationMessage{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ConversationMessage{}, false, err
	}
	return created, false, nil
}

func validConversationParticipantType(value string) bool {
	switch value {
	case "human", "agent", "system", "external_identity":
		return true
	default:
		return false
	}
}

func (s *Store) getConversationMessageBySource(ctx context.Context, organizationID, source, sourceMessageID string) (ConversationMessage, error) {
	m, err := scanConversationMessage(s.pool.QueryRow(ctx,
		`SELECT `+conversationMessageColumns+` FROM conversation_message
		 WHERE organization_id=$1 AND source=$2 AND source_message_id=$3`, organizationID, source, sourceMessageID))
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// getConversationMessageByID resolves a duplicate by the primary key alone —
// the case where the caller re-states a row under a different source key (the
// workspace chat transcript adopts the durable response's server id).
func (s *Store) getConversationMessageByID(ctx context.Context, id string) (ConversationMessage, error) {
	m, err := scanConversationMessage(s.pool.QueryRow(ctx,
		`SELECT `+conversationMessageColumns+` FROM conversation_message WHERE id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return ConversationMessage{}, ErrNotFound
	}
	return m, err
}

// FindConversationMessageBySource resolves a transport reply reference to
// the normalized message ID used by parent_message_id.
func (s *Store) FindConversationMessageBySource(ctx context.Context, organizationID, source, sourceMessageID string) (ConversationMessage, error) {
	if strings.TrimSpace(sourceMessageID) == "" {
		return ConversationMessage{}, ErrNotFound
	}
	return s.getConversationMessageBySource(ctx, organizationID, source, sourceMessageID)
}

// ListConversationMessages returns messages in causal sequence. afterSequence
// is an exclusive cursor suitable for pagination and reconnects.
// ListConversationMessages отдаёт АКТИВНУЮ ветку разговора: вытесненные
// правкой сообщения в неё не входят. Это одно правило на всех читателей —
// ленту чата, контекст модели и поиск прежнего ответа на сообщение
// (findWebTurnResponse): после правки разговор действительно идёт заново с
// этого шага, а не делает вид.
func (s *Store) ListConversationMessages(ctx context.Context, conversationID string, afterSequence int64, limit int) ([]ConversationMessage, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+conversationMessageColumns+` FROM conversation_message
		 WHERE conversation_id=$1 AND sequence>$2 AND status<>$4 ORDER BY sequence LIMIT $3`, conversationID, afterSequence, limit, MessageStatusSuperseded)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := make([]ConversationMessage, 0)
	for rows.Next() {
		m, err := scanConversationMessage(rows)
		if err != nil {
			return nil, err
		}
		messages = append(messages, m)
	}
	return messages, rows.Err()
}

// ListAllConversationMessages отдаёт разговор целиком, включая вытесненные
// правкой сообщения. Нужна разбору и аудиту: правка не стирает произошедшее.
func (s *Store) ListAllConversationMessages(ctx context.Context, conversationID string, afterSequence int64, limit int) ([]ConversationMessage, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+conversationMessageColumns+` FROM conversation_message
		 WHERE conversation_id=$1 AND sequence>$2 ORDER BY sequence LIMIT $3`, conversationID, afterSequence, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := make([]ConversationMessage, 0)
	for rows.Next() {
		m, err := scanConversationMessage(rows)
		if err != nil {
			return nil, err
		}
		messages = append(messages, m)
	}
	return messages, rows.Err()
}

// ErrMessageNotEditable — сообщение нельзя править: его нет, оно чужое или
// принадлежит не человеку (ответ агента не редактируется — перезапускать надо
// свой вопрос).
var ErrMessageNotEditable = errors.New("message cannot be edited")

// ErrMessageSuperseded — ход отвечал на сообщение, которое правка уже
// вытеснила: ответ принадлежит прежней формулировке и в активную ветку
// попадать не должен.
var ErrMessageSuperseded = errors.New("conversation message was superseded by an edit")

// UpdateConversationMessageContent переписывает текст сообщения человека и
// помечает его исправленным.
//
// Правится только своё человеческое сообщение: ответ агента не редактируется,
// иначе история перестала бы быть тем, что агент действительно сказал.
// Правка фиксируется в metadata (`edited_at`), чтобы в ленте было видно, что
// сообщение исправлено, а не изначально было таким.
func (s *Store) UpdateConversationMessageContent(ctx context.Context, conversationID, messageID, ownerID string, content json.RawMessage) (ConversationMessage, error) {
	if conversationID == "" || messageID == "" {
		return ConversationMessage{}, ErrMessageNotEditable
	}
	if len(content) == 0 || !json.Valid(content) {
		return ConversationMessage{}, errors.New("message content must be valid JSON")
	}
	now := time.Now().UTC()
	row := s.pool.QueryRow(ctx,
		`UPDATE conversation_message
		 SET content=$4, status=$5,
		     metadata = jsonb_set(COALESCE(metadata,'{}'::jsonb), '{edited_at}', to_jsonb($6::text), true)
		 WHERE conversation_id=$1 AND id=$2 AND sender_type='human'
		   AND ($3='' OR sender_id=$3)
		 RETURNING `+conversationMessageColumns,
		conversationID, messageID, ownerID, []byte(content), MessageStatusEdited, now.Format(time.RFC3339Nano))
	updated, err := scanConversationMessage(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ConversationMessage{}, ErrMessageNotEditable
		}
		return ConversationMessage{}, err
	}
	return updated, nil
}

// SupersedeConversationMessagesAfter выводит из активной ветки всё, что было
// после сообщения с данным порядковым номером (exclusive: правится сам шаг
// перезапуска — вызывающие передают sequence правимого сообщения минус один).
// Сообщения НЕ удаляются: они помечаются вытесненными и остаются в базе для
// разбора.
//
// Вместе с историей из активной ветки уходит и прежний ответ агента на это
// сообщение — поэтому повторный ход действительно отвечает заново, а не
// упирается в «ответ уже есть».
//
// sequence=0 легален: «вытеснить всё с начала» — правка первого сообщения
// разговора перезапуском (previous.Sequence-1 == 0); раньше этот случай
// падал «conversation and sequence are required» (500 на правке первого
// сообщения чата, 2027-01-01).
func (s *Store) SupersedeConversationMessagesAfter(ctx context.Context, conversationID string, sequence int64) (int, error) {
	if conversationID == "" || sequence < 0 {
		return 0, errors.New("conversation and sequence are required")
	}
	now := time.Now().UTC()
	tag, err := s.pool.Exec(ctx,
		`UPDATE conversation_message
		 SET status=$3,
		     metadata = jsonb_set(COALESCE(metadata,'{}'::jsonb), '{superseded_at}', to_jsonb($4::text), true)
		 WHERE conversation_id=$1 AND sequence>$2 AND status<>$3`,
		conversationID, sequence, MessageStatusSuperseded, now.Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

func (s *Store) BindMatrixAnswerToQuestion(ctx context.Context, conversationID, messageID, questionID string) error {
	// При повторе маршрутизации используем исходный вопрос, даже если уже появился следующий.
	tag, err := s.pool.Exec(ctx, `UPDATE conversation_message
		SET metadata=jsonb_set(metadata, '{matrix_question_id}', to_jsonb($3::text), true)
		WHERE id=$2 AND conversation_id=$1 AND sender_type='human' AND starts_with(source, 'matrix_thread:')
		  AND COALESCE(metadata->>'matrix_question_id', $3)=$3`, conversationID, messageID, questionID)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return err
}

func (s *Store) GetConversationMessage(ctx context.Context, conversationID, messageID string) (ConversationMessage, error) {
	message, err := scanConversationMessage(s.pool.QueryRow(ctx,
		`SELECT `+conversationMessageColumns+` FROM conversation_message WHERE conversation_id=$1 AND id=$2`, conversationID, messageID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ConversationMessage{}, ErrNotFound
	}
	return message, err
}

// TryAcquireConversationTurn serializes direct turns per conversation and
// admits them in message-sequence order. The session advisory lock remains
// pinned to one pool connection until release is called.
func (s *Store) TryAcquireConversationTurn(ctx context.Context, conversationID string, sequence int64) (release func(), acquired bool, err error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1,0))`, conversationID).Scan(&locked); err != nil {
		conn.Release()
		return nil, false, err
	}
	if !locked {
		conn.Release()
		return nil, false, nil
	}
	// Более ранняя Matrix-реплика сохраняет очередь и при повторной обработке.
	var earlierPending bool
	err = conn.QueryRow(ctx,
		`SELECT EXISTS (
		 SELECT 1 FROM conversation_message
		 WHERE conversation_id=$1 AND sequence<$2 AND sender_type='human'
		   AND ((source='workspace_chat' AND status IN ('persisted','queued','processing'))
		     OR (starts_with(source, 'matrix_thread:') AND status IN ('queued','processing','retryable_failure')))
		)`, conversationID, sequence).Scan(&earlierPending)
	if err != nil || earlierPending {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtextextended($1,0))`, conversationID)
		conn.Release()
		return nil, false, err
	}
	release = func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtextextended($1,0))`, conversationID)
		conn.Release()
	}
	return release, true, nil
}

// FindConversationTaskByRunID returns the conversation link a run result
// belongs to. Several conversations may theoretically reference one run id;
// the product creates one link per run, so the first (oldest) row wins.
func (s *Store) FindConversationTaskByRunID(ctx context.Context, runID string) (ConversationTask, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, conversation_id, COALESCE(origin_message_id,''), task_id, run_id, project_id,
		 status, created_at, completed_at FROM conversation_task
		 WHERE run_id=$1 ORDER BY created_at LIMIT 1`, runID)
	if err != nil {
		return ConversationTask{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return ConversationTask{}, ErrNotFound
	}
	var item ConversationTask
	if err := rows.Scan(&item.ID, &item.ConversationID, &item.OriginMessageID, &item.TaskID,
		&item.RunID, &item.ProjectID, &item.Status, &item.CreatedAt, &item.CompletedAt); err != nil {
		return ConversationTask{}, err
	}
	return item, rows.Err()
}

// ListStaleConversationTurns returns turns that were dispatched but never
// finished: a kernel restart between the dispatch and the turn goroutine (or
// a crashed model call) leaves them in 'persisted', 'queued' or
// 'retryable_failure'.
// Workspace-chat human turns are INCLUDED: the turn runs in a detached
// goroutine since the async dispatch, and a restart mid-turn used to leave a
// 'processing'/'persisted' zombie that the queue lock (earlierPending) treats
// as a permanent blocker — the whole talk bricked on every later send. The
// grace window keeps live turns (a model call can take minutes) out of the
// recovery set.
func (s *Store) ListStaleConversationTurns(ctx context.Context, olderThan time.Duration, limit int) ([]ConversationMessage, error) {
	if limit <= 0 {
		limit = 5
	}
	// Новый Matrix-тред может ожидать обработки ещё до назначения агента.
	rows, err := s.pool.Query(ctx, `
		SELECT m.id, m.organization_id, m.conversation_id, m.sequence, m.parent_message_id,
		 m.sender_type, m.sender_id, m.message_type, m.content, m.attachments, m.source, m.source_message_id,
		 m.source_thread_id, m.status, m.created_at, m.processed_at, m.metadata
		 FROM conversation_message m
		 JOIN conversation c ON c.id = m.conversation_id
		 WHERE m.status IN ('persisted','queued','retryable_failure','processing')
		   AND (m.source NOT IN ('workspace_chat', 'workspace_chat_response')
		        OR (m.sender_type = 'human' AND m.source = 'workspace_chat'))
		   AND (c.agent_id <> '' OR (m.sender_type = 'human' AND starts_with(m.source, 'matrix_thread:') AND c.metadata ? 'matrix_bot_id'))
		 AND COALESCE(m.processed_at, m.created_at) < now() - $1::interval
		 ORDER BY COALESCE(m.processed_at, m.created_at)
		 LIMIT $2`, olderThan, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]ConversationMessage, 0)
	for rows.Next() {
		message, scanErr := scanConversationMessage(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, message)
	}
	return result, rows.Err()
}

// AttachConversationLead binds the lead agent (and project) a conversation's
// work resolved to. Fill-only: the first binding wins, so a later run in the
// same chat cannot silently re-target the conversation's voice.
func (s *Store) AttachConversationLead(ctx context.Context, conversationID, agentID, projectID string) error {
	if conversationID == "" || agentID == "" {
		return errors.New("conversation id and agent id are required")
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE conversation SET
		   agent_id = CASE WHEN agent_id='' THEN $2 ELSE agent_id END,
		   metadata = CASE WHEN metadata ? 'project_id' THEN metadata
		                   ELSE jsonb_set(metadata, '{project_id}', to_jsonb($3::text), true) END,
		   updated_at = now()
		 WHERE id=$1`, conversationID, agentID, projectID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetConversationMetadataKey кладёт ключ-значение в metadata диалога
// (jsonb_set с созданием объекта): явные настройки разговора — например,
// external_execution («явная задача на внешнее исполнение»).
func (s *Store) SetConversationMetadataKey(ctx context.Context, conversationID, key string, value any) error {
	if conversationID == "" || key == "" {
		return errors.New("conversation id and metadata key are required")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE conversation SET metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), ARRAY[$2::text], to_jsonb($3::jsonb), true), updated_at = now() WHERE id=$1`,
		conversationID, key, string(encoded))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetConversationProject перепривязывает проект разговора (metadata
// project_id). В отличие от AttachConversationLead это явное действие
// пользователя (смена текущего проекта в клиенте) — оно перезаписывает
// привязку; пустой project_id снимает её.
func (s *Store) SetConversationProject(ctx context.Context, conversationID, projectID string) error {
	if conversationID == "" {
		return errors.New("conversation id is required")
	}
	if projectID == "" {
		tag, err := s.pool.Exec(ctx,
			`UPDATE conversation SET metadata = metadata - 'project_id', updated_at = now() WHERE id=$1`,
			conversationID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE conversation SET metadata = jsonb_set(metadata, '{project_id}', to_jsonb($2::text), true), updated_at = now() WHERE id=$1`,
		conversationID, projectID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetConversationMessageStatus advances the durable processing lifecycle.
// Вытесненное правкой сообщение защищено: его статус больше не меняется
// (запоздалая отмена умирающего хода не воскресит его в активной ветке).
// Terminal states stamp processed_at; callers should persist the outbound
// response as a separate message before marking the inbound event completed.
func (s *Store) SetConversationMessageStatus(ctx context.Context, id, status string) error {
	switch status {
	case "received", "persisted", "queued", "processing", "completed", "retryable_failure", "failed", "cancelled":
	default:
		return fmt.Errorf("invalid conversation message status %q", status)
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE conversation_message SET status=$2,
		 processed_at=CASE WHEN $2 IN ('completed','failed','cancelled','retryable_failure') THEN now() ELSE processed_at END
		 WHERE id=$1 AND status<>$3`, id, status, MessageStatusSuperseded)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SyncLegacyChat imports the Workspace's opaque transcript into normalized
// conversation messages. It is idempotent by the client message ID (or a
// stable legacy fallback), so existing clients can dual-write safely during
// the migration.
func (s *Store) SyncLegacyChat(ctx context.Context, chat Chat) error {
	metadata, err := json.Marshal(map[string]string{"project_id": chat.ProjectID})
	if err != nil {
		return err
	}
	conversation := &Conversation{
		ID: chat.ID, OwnerID: chat.OwnerUserID, AgentID: chat.AgentID, Title: chat.Title,
		Metadata: metadata,
	}
	if err := s.CreateConversation(ctx, conversation); err != nil && !errors.Is(err, ErrConflict) {
		return err
	}
	if err := s.BindConversationSource(ctx, "", "workspace", chat.ID, chat.ID); err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx,
		`UPDATE conversation SET owner_id=CASE WHEN owner_id='' THEN $2 ELSE owner_id END,
		 agent_id=CASE WHEN $3='' THEN agent_id ELSE $3 END, title=CASE WHEN $4='' THEN title ELSE $4 END,
		 metadata=jsonb_set(metadata, '{project_id}', to_jsonb($5::text), true), updated_at=now()
		 WHERE id=$1`, chat.ID, chat.OwnerUserID, chat.AgentID, chat.Title, chat.ProjectID); err != nil {
		return err
	}
	var entries []struct {
		ID          string          `json:"id"`
		Role        string          `json:"role"`
		Content     json.RawMessage `json:"content"`
		At          time.Time       `json:"at"`
		Status      string          `json:"status"`
		RunID       string          `json:"runId"`
		Attachments json.RawMessage `json:"attachments"`
		Addenda     json.RawMessage `json:"addenda"`
	}
	if err := json.Unmarshal(chat.Transcript, &entries); err != nil {
		return fmt.Errorf("decode workspace chat transcript: %w", err)
	}
	lastUserMessageID := ""
	for i, entry := range entries {
		if entry.Role != "user" && entry.Role != "assistant" && entry.Role != "system" {
			continue
		}
		if entry.Status == "running" {
			continue // the live placeholder is not a completed conversational event
		}
		if len(entry.Content) == 0 {
			entry.Content = json.RawMessage(`""`)
		}
		sourceID := strings.TrimSpace(entry.ID)
		messageID := sourceID
		if sourceID == "" {
			// True legacy entries carry no client id — derive a stable one.
			sourceID = legacyConversationSourceID(chat.ID, i, entry.Role, string(entry.Content), entry.At)
			messageID = "msg-" + stableConversationKey(chat.ID, sourceID)
		}
		// The row id MUST stay the client id when the transcript entry carries
		// one: the workspace chat addresses the message by that exact id — the
		// token stream subscribes to /messages/{clientID}/stream and the
		// durable-response poll matches parent_message_id == clientID. The
		// wave-1 import assigned a server-side msg-hash instead, so the POST
		// /messages append deduped to a row the stream could never find — every
		// direct-chat send 404'd its stream and spun forever (the 2026-12-01
		// stand incident).
		content, err := json.Marshal(map[string]json.RawMessage{"text": entry.Content, "addenda": nonNullJSON(entry.Addenda)})
		if err != nil {
			return err
		}
		attachments := nonNullJSON(entry.Attachments)
		senderType, senderID := "human", chat.OwnerUserID
		if entry.Role == "assistant" {
			senderType, senderID = "agent", chat.AgentID
		} else if entry.Role == "system" {
			senderType, senderID = "system", ""
		}
		parent := ""
		if entry.Role == "user" {
			lastUserMessageID = messageID
		} else if entry.Role == "assistant" {
			parent = lastUserMessageID
		}
		meta, _ := json.Marshal(map[string]string{"legacy_status": entry.Status, "run_id": entry.RunID})
		_, _, err = s.AppendConversationMessage(ctx, &ConversationMessage{
			ID: messageID, OrganizationID: conversation.OrganizationID, ConversationID: chat.ID,
			ParentMessageID: parent, SenderType: senderType, SenderID: senderID,
			MessageType: "text", Content: content, Attachments: attachments,
			Source: "workspace_chat", SourceMessageID: sourceID, Status: "completed",
			CreatedAt: entry.At, Metadata: meta,
		})
		if err != nil {
			return err
		}
	}
	if chat.TaskID != "" {
		linkID := "ctask-" + stableConversationKey(chat.ID, chat.TaskID)
		_, err := s.pool.Exec(ctx,
			`INSERT INTO conversation_task (id, conversation_id, origin_message_id, task_id, run_id, project_id, status)
			 VALUES ($1,$2,NULLIF($3,''),$4,'',$5,'active')
			 ON CONFLICT (conversation_id, task_id) DO NOTHING`,
			linkID, chat.ID, lastUserMessageID, chat.TaskID, chat.ProjectID)
		if err != nil {
			return err
		}
	}
	return nil
}

func nonNullJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || !json.Valid(raw) {
		return json.RawMessage(`[]`)
	}
	return raw
}

func legacyConversationSourceID(conversationID string, index int, role, content string, at time.Time) string {
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s\x00%s\x00%s", conversationID, index, role, at.UTC().Format(time.RFC3339Nano), content)))
	return "legacy-" + hex.EncodeToString(digest[:16])
}

func stableConversationKey(parts ...string) string {
	joined := strings.Join(parts, "\x00")
	digest := sha256.Sum256([]byte(joined))
	return hex.EncodeToString(digest[:16])
}
