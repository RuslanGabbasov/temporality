package workspace

// Рабочие сессии (docs/worksession-improvments.md §2, §12 этап 1).
//
// Сессия — долговременный рабочий контекст, основная единица работы
// разработчика: «исследование и переработка архитектуры синхронизации»,
// «устранение сложного дефекта». Она живёт дни и недели и собирает в одном
// месте проект, сагу, work items, диалоги и агентские циклы.
//
// Состояние сессии общее для команды (§2.2): предметный контекст, связи и
// принятые решения. Персональное — выбранный диалог, позиция просмотра,
// локальные пути — остаётся на машине человека и сюда не попадает.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Виды связей сессии (§2.3): понятия не смешиваются, поэтому у каждой ссылки
// есть вид.
const (
	SessionLinkTask        = "task"        // work item: задача, тикет, поручение
	SessionLinkDialog      = "dialog"      // линия общения с агентом
	SessionLinkRun         = "run"         // конкретное исполнение агентского цикла
	SessionLinkRepository  = "repository"  // логический репозиторий
	SessionLinkCheckout    = "checkout"    // конкретная рабочая копия
	SessionLinkEnvironment = "environment" // среда разработки
)

// SessionLinkKinds — допустимые виды ссылок. Чужой вид не принимаем молча:
// опечатка в виде иначе тихо теряла бы связь.
var SessionLinkKinds = []string{
	SessionLinkTask, SessionLinkDialog, SessionLinkRun,
	SessionLinkRepository, SessionLinkCheckout, SessionLinkEnvironment,
}

// ValidSessionLinkKind reports whether kind is one of the known link kinds.
func ValidSessionLinkKind(kind string) bool {
	for _, known := range SessionLinkKinds {
		if known == kind {
			return true
		}
	}
	return false
}

// WorkSession — долговременный рабочий контекст (§2.1).
type WorkSession struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	// ProjectID и SagaID необязательны: сессия может быть самостоятельной
	// исследовательской или инженерной работой.
	ProjectID string `json:"project_id,omitempty"`
	SagaID    string `json:"saga_id,omitempty"`
	// LastChangeSummary — краткое резюме последнего существенного изменения
	// человеческим языком, а не счётчиками технических объектов (§3.1).
	LastChangeSummary string     `json:"last_change_summary,omitempty"`
	CreatedBy         string     `json:"created_by"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	LastActivityAt    time.Time  `json:"last_activity_at"`
	ArchivedAt        *time.Time `json:"archived_at,omitempty"`
	// Links — что лежит в сессии: work items, диалоги, запуски, репозитории.
	Links []SessionLink `json:"links,omitempty"`
}

// SessionLink — связь сессии с сущностью другого вида (§2.3).
type SessionLink struct {
	SessionID string    `json:"session_id"`
	Kind      string    `json:"kind"`
	RefID     string    `json:"ref_id"`
	AddedBy   string    `json:"added_by,omitempty"`
	AddedAt   time.Time `json:"added_at"`
}

const workSessionColumns = `id, title, description, project_id, saga_id,
	last_change_summary, created_by, created_at, updated_at, last_activity_at, archived_at`

func scanWorkSession(row pgx.Row) (*WorkSession, error) {
	var s WorkSession
	var archivedAt *time.Time
	err := row.Scan(&s.ID, &s.Title, &s.Description, &s.ProjectID, &s.SagaID,
		&s.LastChangeSummary, &s.CreatedBy, &s.CreatedAt, &s.UpdatedAt, &s.LastActivityAt, &archivedAt)
	if err != nil {
		return nil, err
	}
	s.ArchivedAt = archivedAt
	return &s, nil
}

// CreateWorkSession заводит новую сессию.
func (s *Store) CreateWorkSession(ctx context.Context, session *WorkSession) error {
	now := time.Now().UTC()
	session.CreatedAt, session.UpdatedAt, session.LastActivityAt = now, now, now
	session.Title = strings.TrimSpace(session.Title)
	if session.Title == "" {
		return errors.New("session title is required")
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_work_session (id, title, description, project_id, saga_id,
			last_change_summary, created_by, created_at, updated_at, last_activity_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		session.ID, session.Title, session.Description, session.ProjectID, session.SagaID,
		session.LastChangeSummary, session.CreatedBy, session.CreatedAt, session.UpdatedAt, session.LastActivityAt)
	return err
}

// GetWorkSession возвращает сессию вместе со связями.
func (s *Store) GetWorkSession(ctx context.Context, id string) (*WorkSession, error) {
	session, err := scanWorkSession(s.pool.QueryRow(ctx,
		`SELECT `+workSessionColumns+` FROM workspace_work_session WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	links, err := s.ListWorkSessionLinks(ctx, id)
	if err != nil {
		return nil, err
	}
	session.Links = links
	return session, nil
}

// WorkSessionFilter — условия списка сессий.
type WorkSessionFilter struct {
	// ProjectID сужает список проектом; пусто — все доступные.
	ProjectID string
	// Archived: false — только активные, true — только архивные.
	Archived bool
	// Query — подстрока в названии или описании (поиск и быстрый переход, §3.1).
	Query string
	Limit int
}

// ListWorkSessions возвращает сессии по убыванию последней активности: человек
// возвращается к тому, чем занимался недавно.
func (s *Store) ListWorkSessions(ctx context.Context, filter WorkSessionFilter) ([]WorkSession, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+workSessionColumns+` FROM workspace_work_session
		 WHERE ($1 = '' OR project_id = $1)
		   AND (($2 AND archived_at IS NOT NULL) OR (NOT $2 AND archived_at IS NULL))
		   AND ($3 = '' OR title ILIKE '%' || $3 || '%' OR description ILIKE '%' || $3 || '%')
		 ORDER BY last_activity_at DESC LIMIT $4`,
		strings.TrimSpace(filter.ProjectID), filter.Archived, strings.TrimSpace(filter.Query), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkSession{}
	for rows.Next() {
		session, err := scanWorkSession(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *session)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Связи нужны карточке (work items, диалоги), но не ради счётчиков — по
	// одним идентификаторам UI понимает, есть ли чем продолжить работу.
	for i := range result {
		links, err := s.ListWorkSessionLinks(ctx, result[i].ID)
		if err != nil {
			return nil, err
		}
		result[i].Links = links
	}
	return result, nil
}

// UpdateWorkSession переписывает поля сессии и отмечает активность.
func (s *Store) UpdateWorkSession(ctx context.Context, session *WorkSession) error {
	now := time.Now().UTC()
	session.UpdatedAt = now
	session.LastActivityAt = now
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_work_session SET title = $2, description = $3, project_id = $4,
			saga_id = $5, last_change_summary = $6, updated_at = $7, last_activity_at = $8
		 WHERE id = $1`,
		session.ID, strings.TrimSpace(session.Title), session.Description, session.ProjectID,
		session.SagaID, session.LastChangeSummary, session.UpdatedAt, session.LastActivityAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ArchiveWorkSession убирает сессию в архив (`archived = false` — вернуть).
// Завершённая работа не удаляется: к ней возвращаются за решениями.
func (s *Store) ArchiveWorkSession(ctx context.Context, id string, archived bool) error {
	now := time.Now().UTC()
	var archivedAt *time.Time
	if archived {
		archivedAt = &now
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_work_session SET archived_at = $2, updated_at = $3 WHERE id = $1`,
		id, archivedAt, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteWorkSession удаляет сессию вместе со связями (каскадом).
func (s *Store) DeleteWorkSession(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM workspace_work_session WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchWorkSession отмечает последнюю активность: открытие сессии и работа в
// ней двигают её вверх в списке недавних.
func (s *Store) TouchWorkSession(ctx context.Context, id string) error {
	now := time.Now().UTC()
	_, err := s.pool.Exec(ctx,
		`UPDATE workspace_work_session SET last_activity_at = $2, updated_at = $2 WHERE id = $1`, id, now)
	return err
}

// SetWorkSessionSummary записывает краткое резюме последнего существенного
// изменения — то, что человек прочитает на карточке (§3.1).
func (s *Store) SetWorkSessionSummary(ctx context.Context, id, summary string) error {
	now := time.Now().UTC()
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_work_session SET last_change_summary = $2, updated_at = $3 WHERE id = $1`,
		id, strings.TrimSpace(summary), now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// AddWorkSessionLink связывает сессию с сущностью. Повторная связь — не
// ошибка: один и тот же диалог может быть добавлен в сессию дважды разными
// участниками, и вторая попытка не должна ничего ломать.
func (s *Store) AddWorkSessionLink(ctx context.Context, link SessionLink) error {
	if !ValidSessionLinkKind(link.Kind) {
		return errors.New("unknown session link kind: " + link.Kind)
	}
	now := time.Now().UTC()
	link.AddedAt = now
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_work_session_link (session_id, kind, ref_id, added_by, added_at)
		 VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`,
		link.SessionID, link.Kind, link.RefID, link.AddedBy, link.AddedAt)
	if err != nil {
		return err
	}
	return s.TouchWorkSession(ctx, link.SessionID)
}

// RemoveWorkSessionLink убирает связь. Несуществующая связь — не ошибка.
func (s *Store) RemoveWorkSessionLink(ctx context.Context, sessionID, kind, refID string) error {
	_, err := s.pool.Exec(ctx,
		`DELETE FROM workspace_work_session_link WHERE session_id = $1 AND kind = $2 AND ref_id = $3`,
		sessionID, kind, refID)
	return err
}

// ListWorkSessionLinks возвращает связи сессии в порядке добавления.
func (s *Store) ListWorkSessionLinks(ctx context.Context, sessionID string) ([]SessionLink, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT session_id, kind, ref_id, added_by, added_at FROM workspace_work_session_link
		 WHERE session_id = $1 ORDER BY added_at, kind, ref_id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []SessionLink{}
	for rows.Next() {
		var link SessionLink
		if err := rows.Scan(&link.SessionID, &link.Kind, &link.RefID, &link.AddedBy, &link.AddedAt); err != nil {
			return nil, err
		}
		result = append(result, link)
	}
	return result, rows.Err()
}

// Участники сессии (§2.2): состав сессии общий для команды.

// Роли участников сессии.
const (
	SessionMemberOwner  = "owner"
	SessionMemberMember = "member"
)

// SessionMember — участник рабочей сессии.
type SessionMember struct {
	SessionID string    `json:"session_id"`
	UserID    string    `json:"user_id"`
	Role      string    `json:"role"`
	AddedBy   string    `json:"added_by,omitempty"`
	AddedAt   time.Time `json:"added_at"`
	// Name заполняется ручками: показывать в списке id вместо имени человека
	// неудобно.
	Name string `json:"name,omitempty"`
}

// AddWorkSessionMember добавляет участника. Повторное добавление — не ошибка
// и не понижает роль: сессию могли создать и позвать в неё одновременно.
func (s *Store) AddWorkSessionMember(ctx context.Context, member SessionMember) error {
	now := time.Now().UTC()
	member.AddedAt = now
	if member.Role != SessionMemberOwner && member.Role != SessionMemberMember {
		member.Role = SessionMemberMember
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_work_session_member (session_id, user_id, role, added_by, added_at)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (session_id, user_id) DO UPDATE SET role = EXCLUDED.role`,
		member.SessionID, member.UserID, member.Role, member.AddedBy, member.AddedAt)
	if err != nil {
		return err
	}
	return s.TouchWorkSession(ctx, member.SessionID)
}

// RemoveWorkSessionMember убирает участника. Несуществующее участие — не ошибка.
func (s *Store) RemoveWorkSessionMember(ctx context.Context, sessionID, userID string) error {
	_, err := s.pool.Exec(ctx,
		`DELETE FROM workspace_work_session_member WHERE session_id = $1 AND user_id = $2`,
		sessionID, userID)
	return err
}

// ListWorkSessionMembers возвращает участников сессии в порядке добавления.
func (s *Store) ListWorkSessionMembers(ctx context.Context, sessionID string) ([]SessionMember, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT session_id, user_id, role, added_by, added_at FROM workspace_work_session_member
		 WHERE session_id = $1 ORDER BY added_at, user_id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []SessionMember{}
	for rows.Next() {
		var member SessionMember
		if err := rows.Scan(&member.SessionID, &member.UserID, &member.Role, &member.AddedBy, &member.AddedAt); err != nil {
			return nil, err
		}
		result = append(result, member)
	}
	return result, rows.Err()
}

// ListWorkSessionsOfUser возвращает сессии, в которых человек участвует (§2.2).
func (s *Store) ListWorkSessionsOfUser(ctx context.Context, userID string) ([]WorkSession, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT s.id, s.title, s.description, s.project_id, s.saga_id, s.last_change_summary,
			s.created_by, s.created_at, s.updated_at, s.last_activity_at, s.archived_at
		 FROM workspace_work_session s
		 JOIN workspace_work_session_member m ON m.session_id = s.id
		 WHERE m.user_id = $1 ORDER BY s.last_activity_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkSession{}
	for rows.Next() {
		session, err := scanWorkSession(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *session)
	}
	return result, rows.Err()
}

// ListSessionsByLink находит сессии, в которых лежит эта сущность: один
// репозиторий используется в нескольких сессиях (§2.3), и по work item надо
// уметь попасть в его контекст.
func (s *Store) ListSessionsByLink(ctx context.Context, kind, refID string) ([]WorkSession, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT s.id, s.title, s.description, s.project_id, s.saga_id, s.last_change_summary,
			s.created_by, s.created_at, s.updated_at, s.last_activity_at, s.archived_at
		 FROM workspace_work_session s
		 JOIN workspace_work_session_link l ON l.session_id = s.id
		 WHERE l.kind = $1 AND l.ref_id = $2
		 ORDER BY s.last_activity_at DESC`, kind, refID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkSession{}
	for rows.Next() {
		session, err := scanWorkSession(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *session)
	}
	return result, rows.Err()
}
