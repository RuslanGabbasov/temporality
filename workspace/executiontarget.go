package workspace

// Unified Execution Environment (docs/unified-execution-enviroment.md §2–3):
// Execution Target — среда исполнения (встроенная, машина пользователя,
// сервер, VM, контейнер) и Execution Workspace — рабочая область внутри неё.
// Регистрация среды не означает предоставления доступа: полномочия выдаёт
// только Mandate (desktopmandate.go). Путь к Workspace не означает доступ
// ко всей файловой системе машины (§2.2).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Типы Execution Target (§2.1). Тип определяет особенности среды, но не
// интерфейс взаимодействия агента.
const (
	TargetTypeNative      = "native"
	TargetTypeWorkstation = "workstation"
	TargetTypeServer      = "server"
	TargetTypeVM          = "vm"
	TargetTypeContainer   = "container"
)

// Виды адаптеров подключения (§4.1–4.4): способ подключения — внутренняя
// реализация Execution Target, для агента он скрыт за единым контрактом (§4.5).
const (
	// AdapterNative — встроенная среда текущего Run.
	AdapterNative = "native"
	// AdapterSSH — SSH-адаптер (§4.3) для Linux/Unix-серверов.
	AdapterSSH = "ssh"
	// AdapterDesktopConnector — мост Desktop Connector (§4.2): машина
	// пользователя, команды исполняются через tool request → узел.
	AdapterDesktopConnector = "desktop-connector"
	// AdapterWindows — Windows-адаптер (§4.4): PowerShell-семантика команд
	// поверх Desktop Connector. Единый контракт не притворяется, что это sh.
	AdapterWindows = "windows"
)

// ExecutionAdapters — словарь поддерживаемых адаптеров (валидация реестра).
var ExecutionAdapters = []string{AdapterNative, AdapterSSH, AdapterDesktopConnector, AdapterWindows}

// ValidExecutionAdapter — известный ли адаптер подключения.
func ValidExecutionAdapter(name string) bool {
	for _, adapter := range ExecutionAdapters {
		if adapter == name {
			return true
		}
	}
	return false
}

// Уровни доверия среды (§2.1): влияют на политику согласования операций.
const (
	TrustLevelTrusted   = "trusted"
	TrustLevelStandard  = "standard"
	TrustLevelUntrusted = "untrusted"
)

// ExecutionTarget — среда исполнения (§2.1). RevokedAt != nil — регистрация
// отозвана; Enabled=false — среда отключена пользователем или политикой.
type ExecutionTarget struct {
	ID           string
	OwnerID      string
	Name         string
	Type         string
	Adapter      string
	TrustLevel   string
	OrgUnitID    string
	Enabled      bool
	Capabilities []string
	// NodeID — привязка к desktop-узлу (машина пользователя); для Native пусто.
	NodeID string
	// HostUser/HostHome — сырые $USER и $HOME машины от коннектора (§3.2):
	// карточка среды показывает агенту фактические пути, ведущая ~ в путях
	// операций workstation раскрывается детерминированно. Пусто — машина ещё
	// не сообщала; SSH-цели home не сообщают (его раскрывает удалённый shell).
	HostUser string
	HostHome string
	RegisteredAt time.Time
	UpdatedAt    time.Time
	RevokedAt    *time.Time
}

// Revoked — регистрация среды отозвана.
func (t ExecutionTarget) Revoked() bool { return t.RevokedAt != nil }

// Usable — среда доступна для назначения целей исполнения: зарегистрирована,
// включена и не отозвана. Наличие доступной среды не выдаёт полномочий (§1.1).
func (t ExecutionTarget) Usable() bool { return t.Enabled && t.RevokedAt == nil }

// Виды Execution Workspace (§2.2).
const (
	WorkspaceKindRepository = "repository"
	WorkspaceKindDirectory  = "directory"
	WorkspaceKindProject    = "project"
	WorkspaceKindNative     = "native"
)

// ExecutionWorkspace — рабочая область внутри Execution Target (§2.2).
// RootPath — корень области на целевой машине; он не расширяет доступ за
// пределы разрешённого Mandate'ом (§2.2).
type ExecutionWorkspace struct {
	ID        string
	TargetID  string
	OwnerID   string
	Name      string
	Kind      string
	RootPath  string
	ProjectID string
	Settings  map[string]any
	Access    map[string]any
	CreatedAt time.Time
	UpdatedAt time.Time
}

const executionTargetColumns = `id, owner_id, name, type, adapter, trust_level, org_unit_id, enabled, capabilities, node_id, registered_at, updated_at, revoked_at, host_user, host_home`

const executionWorkspaceColumns = `id, target_id, owner_id, name, kind, root_path, project_id, settings, access, created_at, updated_at`

func scanExecutionTarget(scanner interface{ Scan(dest ...any) error }) (ExecutionTarget, error) {
	var t ExecutionTarget
	var capabilities []byte
	var revokedAt *time.Time
	err := scanner.Scan(&t.ID, &t.OwnerID, &t.Name, &t.Type, &t.Adapter, &t.TrustLevel,
		&t.OrgUnitID, &t.Enabled, &capabilities, &t.NodeID, &t.RegisteredAt, &t.UpdatedAt, &revokedAt,
		&t.HostUser, &t.HostHome)
	if err != nil {
		return t, err
	}
	_ = json.Unmarshal(capabilities, &t.Capabilities)
	t.RevokedAt = revokedAt
	return t, nil
}

func scanExecutionWorkspace(scanner interface{ Scan(dest ...any) error }) (ExecutionWorkspace, error) {
	var w ExecutionWorkspace
	var settings, access []byte
	err := scanner.Scan(&w.ID, &w.TargetID, &w.OwnerID, &w.Name, &w.Kind, &w.RootPath,
		&w.ProjectID, &settings, &access, &w.CreatedAt, &w.UpdatedAt)
	if err != nil {
		return w, err
	}
	_ = json.Unmarshal(settings, &w.Settings)
	_ = json.Unmarshal(access, &w.Access)
	if w.Settings == nil {
		w.Settings = map[string]any{}
	}
	if w.Access == nil {
		w.Access = map[string]any{}
	}
	return w, nil
}

// CreateExecutionTarget регистрирует среду исполнения. ID назначает вызывающий;
// коллизия идентификатора ничего не меняет (регистрация идемпотентна).
func (s *Store) CreateExecutionTarget(ctx context.Context, t *ExecutionTarget) error {
	if t.ID == "" || t.OwnerID == "" || t.Name == "" || t.Type == "" {
		return errors.New("id, owner_id, name and type are required")
	}
	switch t.Type {
	case TargetTypeNative, TargetTypeWorkstation, TargetTypeServer, TargetTypeVM, TargetTypeContainer:
	default:
		return fmt.Errorf("unknown execution target type: %s", t.Type)
	}
	if t.Adapter == "" {
		t.Adapter = AdapterNative
	}
	if !ValidExecutionAdapter(t.Adapter) {
		return fmt.Errorf("unknown execution target adapter: %s", t.Adapter)
	}
	if t.TrustLevel == "" {
		t.TrustLevel = TrustLevelStandard
	}
	if t.Capabilities == nil {
		t.Capabilities = []string{}
	}
	capabilities, err := json.Marshal(t.Capabilities)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	t.RegisteredAt, t.UpdatedAt = now, now
	_, err = s.pool.Exec(ctx,
		`INSERT INTO execution_target
		   (id, owner_id, name, type, adapter, trust_level, org_unit_id, enabled, capabilities, node_id,
		    registered_at, updated_at, revoked_at, host_user, host_home)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,NULL,$13,$14)
		 ON CONFLICT (id) DO NOTHING`,
		t.ID, t.OwnerID, t.Name, t.Type, t.Adapter, t.TrustLevel, t.OrgUnitID, t.Enabled,
		capabilities, t.NodeID, t.RegisteredAt, t.UpdatedAt, t.HostUser, t.HostHome)
	return err
}

// UpsertExecutionTarget регистрирует или перерегистрирует среду (§3.2):
// имя/адаптер/возможности обновляются, отзыв снимается, среда включается —
// семантика повторной регистрации desktop-узла. Уровень доверия и орг-единица
// перерегистрацией не меняются (их правит владелец через UpdateExecutionTarget).
func (s *Store) UpsertExecutionTarget(ctx context.Context, t *ExecutionTarget) error {
	if t.ID == "" || t.OwnerID == "" || t.Name == "" || t.Type == "" {
		return errors.New("id, owner_id, name and type are required")
	}
	switch t.Type {
	case TargetTypeNative, TargetTypeWorkstation, TargetTypeServer, TargetTypeVM, TargetTypeContainer:
	default:
		return fmt.Errorf("unknown execution target type: %s", t.Type)
	}
	if t.Adapter == "" {
		t.Adapter = AdapterNative
	}
	if !ValidExecutionAdapter(t.Adapter) {
		return fmt.Errorf("unknown execution target adapter: %s", t.Adapter)
	}
	if t.TrustLevel == "" {
		t.TrustLevel = TrustLevelStandard
	}
	if t.Capabilities == nil {
		t.Capabilities = []string{}
	}
	capabilities, err := json.Marshal(t.Capabilities)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	t.RegisteredAt, t.UpdatedAt = now, now
	t.RevokedAt = nil
	_, err = s.pool.Exec(ctx,
		`INSERT INTO execution_target
		   (id, owner_id, name, type, adapter, trust_level, org_unit_id, enabled, capabilities, node_id,
		    registered_at, updated_at, revoked_at, host_user, host_home)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,NULL,$13,$14)
		 ON CONFLICT (id) DO UPDATE SET
		   name = EXCLUDED.name,
		   adapter = EXCLUDED.adapter,
		   enabled = EXCLUDED.enabled,
		   capabilities = EXCLUDED.capabilities,
		   node_id = EXCLUDED.node_id,
		   registered_at = EXCLUDED.registered_at,
		   updated_at = EXCLUDED.updated_at,
		   revoked_at = NULL`,
		t.ID, t.OwnerID, t.Name, t.Type, t.Adapter, t.TrustLevel, t.OrgUnitID, t.Enabled,
		capabilities, t.NodeID, t.RegisteredAt, t.UpdatedAt, t.HostUser, t.HostHome)
	return err
}

// GetExecutionTarget — среда исполнения по id.
func (s *Store) GetExecutionTarget(ctx context.Context, id string) (ExecutionTarget, error) {
	row := s.pool.QueryRow(ctx,
		`SELECT `+executionTargetColumns+` FROM execution_target WHERE id=$1`, id)
	target, err := scanExecutionTarget(row)
	// Отсутствие записи — управляемый отказ (resolveTarget отвечает
	// «unknown execution target»), а не голая ошибка скана в агенте.
	if errors.Is(err, pgx.ErrNoRows) {
		return ExecutionTarget{}, ErrNotFound
	}
	return target, err
}

// ListExecutionTargets — среды пользователя (реестр §3.1: доступность ≠ доступ).
func (s *Store) ListExecutionTargets(ctx context.Context, ownerID string) ([]ExecutionTarget, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+executionTargetColumns+` FROM execution_target
		 WHERE owner_id=$1 ORDER BY registered_at DESC`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExecutionTarget{}
	for rows.Next() {
		item, err := scanExecutionTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ListAllExecutionTargets — весь реестр для общего списка сред (§9.3
// web-desktop-parity): отбор по владельцу и оргструктуре видимости —
// на вызывающей стороне (sharedExecutionTargets).
func (s *Store) ListAllExecutionTargets(ctx context.Context) ([]ExecutionTarget, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+executionTargetColumns+` FROM execution_target ORDER BY registered_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExecutionTarget{}
	for rows.Next() {
		item, err := scanExecutionTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// UpdateExecutionTarget правит отображаемые поля среды (имя, включение,
// доверие). Состояние регистрации (revoked_at) правкой не меняется.
func (s *Store) UpdateExecutionTarget(ctx context.Context, t ExecutionTarget) error {
	if t.ID == "" {
		return errors.New("id is required")
	}
	if t.TrustLevel != "" {
		switch t.TrustLevel {
		case TrustLevelTrusted, TrustLevelStandard, TrustLevelUntrusted:
		default:
			return fmt.Errorf("unknown trust level: %s", t.TrustLevel)
		}
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE execution_target SET
		   name = CASE WHEN $2 = '' THEN name ELSE $2 END,
		   enabled = $3,
		   trust_level = CASE WHEN $4 = '' THEN trust_level ELSE $4 END,
		   updated_at = now()
		 WHERE id=$1`,
		t.ID, t.Name, t.Enabled, t.TrustLevel)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RevokeExecutionTarget отзывает регистрацию среды (§3.5): новые Session
// невозможны; активные Session завершает вызывающий (диспетчер).
func (s *Store) RevokeExecutionTarget(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE execution_target SET enabled=FALSE, revoked_at=now(), updated_at=now()
		 WHERE id=$1 AND revoked_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteExecutionTarget безвозвратно удаляет запись реестра среды (только для
// отозванных сред — проверка на вызывающей стороне). Рабочие области
// удаляются каскадно (FK ON DELETE CASCADE); мандаты хранят target_id как
// аудиторскую историю и не блокируют удаление.
func (s *Store) DeleteExecutionTarget(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM execution_target WHERE id=$1 AND revoked_at IS NOT NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SyncExecutionTargetLiveness обновляет данные среды при (пере)регистрации
// узла, СОХРАНЯЯ решения пользователя: enabled и revoked_at не меняются
// (переподключение машины — признак жизни, а не разрешение; §3.5).
// created=true — запись отсутствовала и создана (обнаружение машины).
func (s *Store) SyncExecutionTargetLiveness(ctx context.Context, t *ExecutionTarget) (bool, error) {
	if t.ID == "" || t.OwnerID == "" || t.Name == "" || t.Type == "" {
		return false, errors.New("id, owner_id, name and type are required")
	}
	if t.Capabilities == nil {
		t.Capabilities = []string{}
	}
	capabilities, err := json.Marshal(t.Capabilities)
	if err != nil {
		return false, err
	}
	now := time.Now().UTC()
	// Host-пути обновляются только непустыми значениями: перерегистрация узла
	// несёт свежие $USER/$HOME, а возврат в строй (узел из БД, без payload
	// коннектора) не должен затирать ранее сообщённые данные машины пустотой.
	tag, err := s.pool.Exec(ctx,
		`UPDATE execution_target SET name=$2, capabilities=$3, node_id=$4, updated_at=$5,
		   host_user = COALESCE(NULLIF($6, ''), host_user),
		   host_home = COALESCE(NULLIF($7, ''), host_home)
		 WHERE id=$1`, t.ID, t.Name, capabilities, t.NodeID, now, t.HostUser, t.HostHome)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() > 0 {
		return false, nil
	}
	// Первая регистрация машины — обнаружение: среда появляется включённой
	// (доступность по умолчанию утверждает владелец — тумблер в настройках).
	t.RegisteredAt, t.UpdatedAt = now, now
	t.RevokedAt = nil
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO execution_target
		   (id, owner_id, name, type, adapter, trust_level, org_unit_id, enabled, capabilities, node_id,
		    registered_at, updated_at, revoked_at, host_user, host_home)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,NULL,$13,$14)
		 ON CONFLICT (id) DO NOTHING`,
		t.ID, t.OwnerID, t.Name, t.Type, t.Adapter, t.TrustLevel, t.OrgUnitID, t.Enabled,
		capabilities, t.NodeID, t.RegisteredAt, t.UpdatedAt, t.HostUser, t.HostHome); err != nil {
		return false, err
	}
	return true, nil
}

// ReinstateExecutionTarget возвращает отозванную среду в строй (§3.5):
// явное действие пользователя — отзыв снимается, доступность включается.
func (s *Store) ReinstateExecutionTarget(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE execution_target SET enabled=TRUE, revoked_at=NULL, updated_at=now()
		 WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateExecutionWorkspace регистрирует рабочую область внутри среды.
func (s *Store) CreateExecutionWorkspace(ctx context.Context, w *ExecutionWorkspace) error {
	if w.ID == "" || w.TargetID == "" || w.OwnerID == "" || w.Name == "" || w.Kind == "" {
		return errors.New("id, target_id, owner_id, name and kind are required")
	}
	w.RootPath = normalizeWorkspaceRootPath(w.RootPath)
	switch w.Kind {
	case WorkspaceKindRepository, WorkspaceKindDirectory, WorkspaceKindProject, WorkspaceKindNative:
	default:
		return fmt.Errorf("unknown execution workspace kind: %s", w.Kind)
	}
	if w.Settings == nil {
		w.Settings = map[string]any{}
	}
	if w.Access == nil {
		w.Access = map[string]any{}
	}
	settings, err := json.Marshal(w.Settings)
	if err != nil {
		return err
	}
	access, err := json.Marshal(w.Access)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	w.CreatedAt, w.UpdatedAt = now, now
	_, err = s.pool.Exec(ctx,
		`INSERT INTO execution_workspace
		   (id, target_id, owner_id, name, kind, root_path, project_id, settings, access, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		 ON CONFLICT (id) DO NOTHING`,
		w.ID, w.TargetID, w.OwnerID, w.Name, w.Kind, w.RootPath, w.ProjectID,
		settings, access, w.CreatedAt, w.UpdatedAt)
	return err
}

// GetExecutionWorkspace — рабочая область по id.
func (s *Store) GetExecutionWorkspace(ctx context.Context, id string) (ExecutionWorkspace, error) {
	row := s.pool.QueryRow(ctx,
		`SELECT `+executionWorkspaceColumns+` FROM execution_workspace WHERE id=$1`, id)
	w, err := scanExecutionWorkspace(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ExecutionWorkspace{}, ErrNotFound
	}
	return w, err
}

// normalizeWorkspaceRootPath — корневой путь области нормализуется к
// абсолютному: «home/user» без ведущего слэша никогда не совпадёт с путями
// операций (/home/user/...) — граница политики молча не работала бы (§8.2).
// Windows-пути (C:\..., \\share) и home-относительные (~) не трогаем.
func normalizeWorkspaceRootPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if (len(path) >= 2 && path[1] == ':') || strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, "~") {
		return path
	}
	if !strings.HasPrefix(path, "/") {
		return "/" + path
	}
	return path
}

// UpdateExecutionWorkspace правит имя, вид, корневой путь и настройки
// подключения рабочей области (§2.2). Секреты в настройках не хранятся (§9):
// их отклоняет вызывающая сторона до записи (secretSettingsKey).
func (s *Store) UpdateExecutionWorkspace(ctx context.Context, w ExecutionWorkspace) error {
	if w.ID == "" || w.Name == "" || w.Kind == "" {
		return errors.New("id, name and kind are required")
	}
	w.RootPath = normalizeWorkspaceRootPath(w.RootPath)
	switch w.Kind {
	case WorkspaceKindRepository, WorkspaceKindDirectory, WorkspaceKindProject, WorkspaceKindNative:
	default:
		return fmt.Errorf("unknown execution workspace kind: %s", w.Kind)
	}
	settings := w.Settings
	if settings == nil {
		settings = map[string]any{}
	}
	encoded, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE execution_workspace SET
		   name = $2, kind = $3, root_path = $4, project_id = $5, settings = $6, updated_at = now()
		 WHERE id = $1`,
		w.ID, w.Name, w.Kind, w.RootPath, w.ProjectID, encoded)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListExecutionWorkspaces — рабочие области среды.
func (s *Store) ListExecutionWorkspaces(ctx context.Context, targetID string) ([]ExecutionWorkspace, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+executionWorkspaceColumns+` FROM execution_workspace
		 WHERE target_id=$1 ORDER BY created_at`, targetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExecutionWorkspace{}
	for rows.Next() {
		item, err := scanExecutionWorkspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ListExecutionWorkspacesByOwner — рабочие области всех сред пользователя.
func (s *Store) ListExecutionWorkspacesByOwner(ctx context.Context, ownerID string) ([]ExecutionWorkspace, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+executionWorkspaceColumns+` FROM execution_workspace
		 WHERE owner_id=$1 ORDER BY created_at DESC`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExecutionWorkspace{}
	for rows.Next() {
		item, err := scanExecutionWorkspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// DeleteExecutionWorkspace удаляет рабочую область. Мандаты с её ссылкой
// остаются: их проверка по несуществующей области даёт отказ (§8.2).
func (s *Store) DeleteExecutionWorkspace(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM execution_workspace WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
