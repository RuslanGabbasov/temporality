package workspace

// Репозитории проекта (docs/temporality-desktop.md §20): у проекта несколько
// репозиториев, и они ОБЩИЕ для команды. Каноническая запись — здесь, в базе:
// имя, адрес (git remote), ветка по умолчанию. Локально у каждого разработчика
// лежит только его копия: путь на его диске, его текущая ветка и разрешение
// локального исполнения — это свойство машины, а не репозитория, и в базу
// такое не попадает.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrDuplicateRemote — репозиторий с таким адресом в проекте уже заведён.
var ErrDuplicateRemote = errors.New("repository remote already registered in this project")

// ProjectRepository — общий репозиторий проекта (§20.2).
type ProjectRepository struct {
	ID            string    `json:"id"`
	ProjectID     string    `json:"project_id"`
	Name          string    `json:"name"`
	RemoteURL     string    `json:"remote_url"`
	DefaultBranch string    `json:"default_branch"`
	Description   string    `json:"description"`
	CreatedBy     string    `json:"created_by"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

const projectRepositoryColumns = `id, project_id, name, remote_url, default_branch,
	description, created_by, created_at, updated_at`

func scanProjectRepository(row pgx.Row) (*ProjectRepository, error) {
	var r ProjectRepository
	err := row.Scan(&r.ID, &r.ProjectID, &r.Name, &r.RemoteURL, &r.DefaultBranch,
		&r.Description, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// NormalizeRepositoryRemote приводит адрес к сравнимому виду: без завершающего
// `.git` и слэша, без различия по регистру хоста. Один и тот же репозиторий,
// записанный как `git@host:me/x.git` и `git@host:me/x`, — это одна запись.
func NormalizeRepositoryRemote(remote string) string {
	trimmed := strings.TrimSpace(remote)
	trimmed = strings.TrimSuffix(trimmed, "/")
	trimmed = strings.TrimSuffix(trimmed, ".git")
	return trimmed
}

// CreateProjectRepository заводит общий репозиторий проекта. Повторный адрес в
// том же проекте — ErrDuplicateRemote, а не вторая такая же запись.
func (s *Store) CreateProjectRepository(ctx context.Context, r *ProjectRepository) error {
	now := time.Now().UTC()
	r.CreatedAt, r.UpdatedAt = now, now
	r.RemoteURL = NormalizeRepositoryRemote(r.RemoteURL)
	r.Name = strings.TrimSpace(r.Name)
	r.DefaultBranch = strings.TrimSpace(r.DefaultBranch)
	if r.DefaultBranch == "" {
		r.DefaultBranch = "main"
	}
	if r.RemoteURL != "" {
		existing, err := s.GetProjectRepositoryByRemote(ctx, r.ProjectID, r.RemoteURL)
		if err == nil && existing != nil {
			return ErrDuplicateRemote
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_repository (id, project_id, name, remote_url, default_branch,
			description, created_by, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		r.ID, r.ProjectID, r.Name, r.RemoteURL, r.DefaultBranch,
		r.Description, r.CreatedBy, r.CreatedAt, r.UpdatedAt)
	return err
}

// ListProjectRepositories возвращает репозитории проекта по имени.
func (s *Store) ListProjectRepositories(ctx context.Context, projectID string) ([]ProjectRepository, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+projectRepositoryColumns+` FROM workspace_repository
		 WHERE project_id = $1 ORDER BY name, created_at`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ProjectRepository{}
	for rows.Next() {
		r, err := scanProjectRepository(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *r)
	}
	return result, rows.Err()
}

// GetProjectRepository возвращает один репозиторий по id.
func (s *Store) GetProjectRepository(ctx context.Context, id string) (*ProjectRepository, error) {
	r, err := scanProjectRepository(s.pool.QueryRow(ctx,
		`SELECT `+projectRepositoryColumns+` FROM workspace_repository WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// GetProjectRepositoryByRemote ищет репозиторий проекта по каноническому
// адресу: так разработчик находит СВОЮ запись, когда указывает локальную папку.
func (s *Store) GetProjectRepositoryByRemote(ctx context.Context, projectID, remote string) (*ProjectRepository, error) {
	normalized := NormalizeRepositoryRemote(remote)
	if normalized == "" {
		return nil, ErrNotFound
	}
	r, err := scanProjectRepository(s.pool.QueryRow(ctx,
		`SELECT `+projectRepositoryColumns+` FROM workspace_repository
		 WHERE project_id = $1 AND remote_url = $2`, projectID, normalized))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// UpdateProjectRepository переписывает канонические поля репозитория.
func (s *Store) UpdateProjectRepository(ctx context.Context, r *ProjectRepository) error {
	r.UpdatedAt = time.Now().UTC()
	r.RemoteURL = NormalizeRepositoryRemote(r.RemoteURL)
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_repository SET name = $2, remote_url = $3, default_branch = $4,
			description = $5, updated_at = $6 WHERE id = $1`,
		r.ID, strings.TrimSpace(r.Name), r.RemoteURL, strings.TrimSpace(r.DefaultBranch),
		r.Description, r.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteProjectRepository убирает репозиторий проекта.
func (s *Store) DeleteProjectRepository(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM workspace_repository WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
