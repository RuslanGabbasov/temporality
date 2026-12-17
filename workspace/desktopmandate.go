package workspace

// Мандаты автономии (docs/temporality-desktop.md §9 Budget of Autonomy) и
// персистентное состояние уведомлений (§13) для Desktop Gateway:
// desktop_mandate, desktop_notification_read, desktop_notification_settings
// (migrations/workspace/0055_desktop_notify_mandate.*). Мандат связывает
// область действия (агент/задача/saga/workspace/узел или запрос) с картой
// лимитов; наследование ограничено правилом «дочерний не шире родителя»
// (protocol::Mandate::inheritance_violations).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Mandate — мандат автономии (Unified Execution Environment §6: Task-bound
// Mandate). Пустой parent_id — мандат без родителя, нулевой revoked_at — не
// отозван. RunID/TargetID/WorkspaceID — привязка к задаче и среде (§6.2);
// пустые поля оставляют старую семантику скоупа (scope_kind/scope_id).
type Mandate struct {
	ID        string
	UserID    string
	ScopeKind string
	ScopeID   string
	Limits    map[string]any
	IssuedBy  string
	ParentID  string
	// Subject — субъект исполнения (агент/группа агентов), §6.2.
	Subject string
	// Привязка к задаче и среде (§6.2): пустое поле = без ограничения.
	RunID       string
	TargetID    string
	WorkspaceID string
	// Status — жизненный цикл (§6.3); пустой = "authorized" (легаси-мандаты).
	Status    string
	ExpiresAt *time.Time
	RevokedAt *time.Time
	CreatedAt time.Time
}

// Состояния жизненного цикла Mandate (§6.3). Переходы детерминированы
// и журналируются (MandateTransitions).
const (
	MandateStatusRequested  = "requested"
	MandateStatusReviewing  = "reviewing"
	MandateStatusAuthorized = "authorized"
	MandateStatusActive     = "active"
	MandateStatusSuspended  = "suspended"
	MandateStatusRevoked    = "revoked"
	MandateStatusExpired    = "expired"
	MandateStatusCompleted  = "completed"
	MandateStatusDenied     = "denied"
)

// MandateTransitions — допустимые переходы жизненного цикла (§6.3):
// детерминированный граф, каждое изменение журналируется.
var MandateTransitions = map[string][]string{
	MandateStatusRequested:  {MandateStatusReviewing, MandateStatusAuthorized, MandateStatusDenied},
	MandateStatusReviewing:  {MandateStatusAuthorized, MandateStatusDenied},
	MandateStatusAuthorized: {MandateStatusActive, MandateStatusSuspended, MandateStatusRevoked, MandateStatusExpired, MandateStatusDenied},
	MandateStatusActive:     {MandateStatusSuspended, MandateStatusRevoked, MandateStatusExpired, MandateStatusCompleted},
	MandateStatusSuspended:  {MandateStatusActive, MandateStatusRevoked, MandateStatusExpired, MandateStatusCompleted},
	// Терминальные состояния без переходов.
	MandateStatusRevoked:   {},
	MandateStatusExpired:   {},
	MandateStatusCompleted: {},
	MandateStatusDenied:    {},
}

// MandateTransitionAllowed — разрешён ли переход жизненного цикла.
func MandateTransitionAllowed(from, to string) bool {
	if from == "" {
		from = MandateStatusAuthorized
	}
	allowed, ok := MandateTransitions[from]
	if !ok {
		return false
	}
	for _, next := range allowed {
		if next == to {
			return true
		}
	}
	return false
}

// Revoked — мандат отозван явно.
func (m Mandate) Revoked() bool { return m.RevokedAt != nil }

// MandateLifecycleHook — опциональный наблюдатель жизненного цикла мандатов
// (docs/execution-control-plane.md §4.4): вызывается после ФАКТИЧЕСКОГО
// изменения (create/transition/revoke/narrow) с актуальной строкой мандата,
// исходным и целевым статусом. from "" — создание или переход без знания
// предыдущего статуса; to "restricted" — сужение лимитов. Наблюдение не
// управляет: отсутствие или сбой наблюдателя не влияет на операцию мандата
// (§2.3 «разделение наблюдения и управления»).
var MandateLifecycleHook func(ctx context.Context, m Mandate, from, to string, at time.Time)

// notifyMandateLifecycle доставляет событие перехода наблюдателю: строка
// мандата дочитывается для корреляции, ошибки чтения и паника хука гасятся.
func notifyMandateLifecycle(ctx context.Context, s *Store, id, from, to string, at time.Time) {
	hook := MandateLifecycleHook
	if hook == nil {
		return
	}
	m, err := s.GetMandate(ctx, id)
	if err != nil {
		return
	}
	defer func() { _ = recover() }()
	hook(ctx, m, from, to, at)
}

// ActiveAt — мандат действителен: не отозван и не истёк
// (protocol::Mandate::is_active).
func (m Mandate) ActiveAt(now time.Time) bool {
	return m.RevokedAt == nil && (m.ExpiresAt == nil || m.ExpiresAt.After(now))
}

const mandateColumns = `id, user_id, scope_kind, scope_id, limits, issued_by, parent_id, subject, run_id, target_id, workspace_id, status, expires_at, revoked_at, created_at`

func scanMandate(scanner interface{ Scan(dest ...any) error }) (Mandate, error) {
	var m Mandate
	var limits []byte
	var expiresAt, revokedAt *time.Time
	err := scanner.Scan(&m.ID, &m.UserID, &m.ScopeKind, &m.ScopeID, &limits,
		&m.IssuedBy, &m.ParentID, &m.Subject, &m.RunID, &m.TargetID, &m.WorkspaceID, &m.Status,
		&expiresAt, &revokedAt, &m.CreatedAt)
	if err != nil {
		return m, err
	}
	if len(limits) > 0 {
		_ = json.Unmarshal(limits, &m.Limits)
	}
	if m.Limits == nil {
		m.Limits = map[string]any{}
	}
	if m.Status == "" {
		m.Status = MandateStatusAuthorized
	}
	m.ExpiresAt, m.RevokedAt = expiresAt, revokedAt
	return m, nil
}

// CreateMandate вставляет новый мандат. ID назначает вызывающий; коллизия
// идентификатора ничего не меняет (повтор не создаёт второй мандат).
func (s *Store) CreateMandate(ctx context.Context, m *Mandate) error {
	if m.ID == "" || m.UserID == "" || m.ScopeKind == "" || m.ScopeID == "" {
		return errors.New("id, user_id, scope_kind and scope_id are required")
	}
	if m.Limits == nil {
		m.Limits = map[string]any{}
	}
	if m.Status == "" {
		m.Status = MandateStatusRequested
	}
	limits, err := json.Marshal(m.Limits)
	if err != nil {
		return err
	}
	var expiresAt any
	if m.ExpiresAt != nil {
		expiresAt = *m.ExpiresAt
	}
	tag, err := s.pool.Exec(ctx,
		`INSERT INTO desktop_mandate
		   (id, user_id, scope_kind, scope_id, limits, issued_by, parent_id, subject,
		    run_id, target_id, workspace_id, status, expires_at, created_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,now())
		 ON CONFLICT (id) DO NOTHING`,
		m.ID, m.UserID, m.ScopeKind, m.ScopeID, limits, m.IssuedBy, m.ParentID, m.Subject,
		m.RunID, m.TargetID, m.WorkspaceID, m.Status, expiresAt)
	if err == nil && tag.RowsAffected() > 0 {
		// Создание — событие жизненного цикла (§4.4): повтор не создаёт второй
		// записи и не порождает второго события.
		notifyMandateLifecycle(ctx, s, m.ID, "", m.Status, time.Now().UTC())
	}
	return err
}

// GetMandate возвращает мандат по id независимо от статуса (отозванные и
// истёкшие доступны для чтения — как revoked/revoked_at в протоколе).
func (s *Store) GetMandate(ctx context.Context, id string) (Mandate, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+mandateColumns+` FROM desktop_mandate WHERE id = $1`, id)
	m, err := scanMandate(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Mandate{}, ErrNotFound
	}
	return m, err
}

// ListMandates возвращает мандаты пользователя; activeOnly оставляет только
// действительные — не отозванные и не истёкшие.
func (s *Store) ListMandates(ctx context.Context, userID string, activeOnly bool) ([]Mandate, error) {
	query := `SELECT ` + mandateColumns + ` FROM desktop_mandate WHERE user_id = $1`
	if activeOnly {
		query += ` AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())`
	}
	query += ` ORDER BY created_at DESC, id DESC`
	rows, err := s.pool.Query(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Mandate{}
	for rows.Next() {
		m, err := scanMandate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// RevokeMandate отзывает мандат. Первый отзыв фиксирует revoked_at и возвращает
// true; повторный (или отзыв уже истёкшего) ничего не меняет и возвращает
// false — событие mandate.changed эмитится только на реальном переходе.
func (s *Store) RevokeMandate(ctx context.Context, id string, at time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE desktop_mandate SET revoked_at = $2, status = 'revoked' WHERE id = $1 AND revoked_at IS NULL`, id, at)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() > 0 {
		// Отзыв прекращает и связанные операции (§6.4 п.6): открытые
		// tool-запросы мандата завершаются вместе с ним.
		if _, err := s.CancelToolRequestsByMandate(ctx, id, at); err != nil {
			notifyMandateLifecycle(ctx, s, id, "", MandateStatusRevoked, at)
			return true, err
		}
		notifyMandateLifecycle(ctx, s, id, "", MandateStatusRevoked, at)
		return true, nil
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM desktop_mandate WHERE id = $1)`, id).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return false, ErrNotFound
	}
	return false, nil
}

// NarrowMandate сужает лимиты мандата (проверка «только ⊆» — на стороне
// вызывающего, см. MandateLimitsViolations).
func (s *Store) NarrowMandate(ctx context.Context, id string, limits map[string]any) error {
	return s.NarrowMandateUntil(ctx, id, limits, nil)
}

// NarrowMandateUntil сужает лимиты и (если задан) срок мандата (§7.2
// «Изменить ограничения»): новый срок может быть только короче текущего —
// сужение никогда не расширяет полномочия (§6.4 п.2).
func (s *Store) NarrowMandateUntil(ctx context.Context, id string, limits map[string]any, expiresAt *time.Time) error {
	if limits == nil {
		limits = map[string]any{}
	}
	encoded, err := json.Marshal(limits)
	if err != nil {
		return err
	}
	if expiresAt != nil {
		// Срок только сокращается: продление через сужение невозможно.
		if _, err := s.pool.Exec(ctx,
			`UPDATE desktop_mandate SET expires_at = $2 WHERE id = $1 AND (expires_at IS NULL OR expires_at > $2)`,
			id, *expiresAt); err != nil {
			return err
		}
	}
	tag, err := s.pool.Exec(ctx, `UPDATE desktop_mandate SET limits = $2 WHERE id = $1`, id, encoded)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	// Сужение лимитов — ограничение мандата (§7.6): событие mandate.restricted.
	notifyMandateLifecycle(ctx, s, id, "", "restricted", time.Now().UTC())
	return nil
}

// ---------------------------------------------------------------------------
// Уведомления: read-state (§13) и настройки (§13.3)
// ---------------------------------------------------------------------------

// NotificationSettings — настройки уведомлений пользователя: Focus/Do Not
// Disturb, минимальный нативный класс и переопределения по источникам
// (агент, workspace, supervisor) вида origin → включено.
type NotificationSettings struct {
	UserID         string
	DoNotDisturb   bool
	MinNativeClass string
	PerOrigin      map[string]bool
}

// MarkNotificationsRead помечает ключи уведомлений прочитанными. Идемпотентно:
// уже прочитанные ключи сохраняют исходный read_at.
func (s *Store) MarkNotificationsRead(ctx context.Context, userID string, keys []string, at time.Time) error {
	if userID == "" || len(keys) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO desktop_notification_read (user_id, notification_key, read_at)
		 SELECT $1, k, $3 FROM unnest($2::text[]) AS k
		 ON CONFLICT (user_id, notification_key) DO NOTHING`,
		userID, keys, at)
	return err
}

// ListNotificationReadKeys возвращает подмножество keys, уже прочитанных
// пользователем (ключи без записи в таблице считаются непрочитанными).
func (s *Store) ListNotificationReadKeys(ctx context.Context, userID string, keys []string) (map[string]bool, error) {
	out := map[string]bool{}
	if userID == "" || len(keys) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT notification_key FROM desktop_notification_read
		 WHERE user_id = $1 AND notification_key = ANY($2)`, userID, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out[key] = true
	}
	return out, rows.Err()
}

// GetNotificationSettings возвращает настройки пользователя; без строки
// — нулевые (DND выключен, классы не ограничены, переопределений нет).
func (s *Store) GetNotificationSettings(ctx context.Context, userID string) (NotificationSettings, error) {
	settings := NotificationSettings{UserID: userID, PerOrigin: map[string]bool{}}
	var perOrigin []byte
	err := s.pool.QueryRow(ctx,
		`SELECT do_not_disturb, min_native_class, per_origin FROM desktop_notification_settings WHERE user_id = $1`,
		userID).Scan(&settings.DoNotDisturb, &settings.MinNativeClass, &perOrigin)
	if errors.Is(err, pgx.ErrNoRows) {
		return settings, nil
	}
	if err != nil {
		return NotificationSettings{}, err
	}
	if len(perOrigin) > 0 {
		_ = json.Unmarshal(perOrigin, &settings.PerOrigin)
	}
	if settings.PerOrigin == nil {
		settings.PerOrigin = map[string]bool{}
	}
	return settings, nil
}

// PutNotificationSettings сохраняет настройки пользователя (upsert).
func (s *Store) PutNotificationSettings(ctx context.Context, userID string, settings NotificationSettings) error {
	if userID == "" {
		return errors.New("user_id is required")
	}
	if settings.PerOrigin == nil {
		settings.PerOrigin = map[string]bool{}
	}
	perOrigin, err := json.Marshal(settings.PerOrigin)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx,
		`INSERT INTO desktop_notification_settings (user_id, do_not_disturb, min_native_class, per_origin)
		 VALUES ($1,$2,$3,$4)
		 ON CONFLICT (user_id) DO UPDATE SET
		   do_not_disturb = EXCLUDED.do_not_disturb,
		   min_native_class = EXCLUDED.min_native_class,
		   per_origin = EXCLUDED.per_origin`,
		userID, settings.DoNotDisturb, settings.MinNativeClass, perOrigin)
	return err
}

// ---------------------------------------------------------------------------
// Наследование лимитов (protocol::Mandate::inheritance_violations)
// ---------------------------------------------------------------------------

// mandateSetKeys — лимиты-множества: дочерний набор обязан быть подмножеством
// родительского (элемент родителя может быть паттерном `*` или `prefix*`).
var mandateSetKeys = []string{
	"allowed_tools", "allowed_resources", "allowed_data", "allowed_operations",
	"allowed_side_effects", "required_checks", "human_required",
}

// mandateBudgetKeys — лимиты-бюджеты: дочернее значение не больше родительского.
var mandateBudgetKeys = []string{"max_cost", "max_tokens", "max_duration_seconds", "max_delegations"}

// MandateLimitsViolations проверяет правило «дочерний мандат не шире
// родителя»: множественные лимиты — по подмножеству, бюджеты/токены/время — ≤.
// Отсутствующий у родителя лимит неограничен (как Option::None в Rust);
// пустой список нарушений — допустимое наследование/сужение.
func MandateLimitsViolations(child, parent map[string]any) []string {
	violations := []string{}
	for _, key := range mandateSetKeys {
		violations = append(violations, mandateSubsetViolations(key, child[key], parent[key])...)
	}
	if childNet, ok := child["network_policy"].(map[string]any); ok {
		if parentNet, ok := parent["network_policy"].(map[string]any); ok {
			violations = append(violations,
				mandateSubsetViolations("network.allowed_hosts", childNet["allowed_hosts"], parentNet["allowed_hosts"])...)
		}
	}
	for _, key := range mandateBudgetKeys {
		childValue, ok := mandateNumber(child[key])
		if !ok {
			continue
		}
		parentValue, ok := mandateNumber(parent[key])
		if ok && childValue > parentValue {
			violations = append(violations, fmt.Sprintf("%s %v exceeds parent %v", key, childValue, parentValue))
		}
	}
	return violations
}

func mandateSubsetViolations(field string, child, parent any) []string {
	childItems, ok := mandateStrings(child)
	if !ok {
		return nil
	}
	parentItems, ok := mandateStrings(parent)
	if !ok {
		return nil // у родителя лимит не задан → неограничен
	}
	violations := []string{}
	for _, item := range childItems {
		permitted := false
		for _, pattern := range parentItems {
			if item == pattern || mandatePatternMatches(pattern, item) {
				permitted = true
				break
			}
		}
		if !permitted {
			violations = append(violations, fmt.Sprintf("%s: '%s' not permitted by parent mandate", field, item))
		}
	}
	return violations
}

// mandatePatternMatches: `*` — любой элемент, `prefix*` — по префиксу
// (protocol::mandate::matches_pattern).
func mandatePatternMatches(pattern, value string) bool {
	if pattern == "*" {
		return true
	}
	if len(pattern) > 0 && pattern[len(pattern)-1] == '*' {
		return len(value) >= len(pattern)-1 && value[:len(pattern)-1] == pattern[:len(pattern)-1]
	}
	return false
}

func mandateStrings(v any) ([]string, bool) {
	switch items := v.(type) {
	case []string:
		return items, true
	case []any:
		out := make([]string, 0, len(items))
		for _, item := range items {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func mandateNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

// --- Mandate Service (Unified Execution Environment §6–8) ---

// TransitionMandate переводит мандат в новое состояние жизненного цикла (§6.3).
// Переходы детерминированы (MandateTransitions); повтор того же состояния и
// переходы из терминальных состояний ничего не меняют — событие журналируется
// только на реальном переходе (§12.2). Отзыв дополнительно фиксирует
// revoked_at (семантика прежних RevokeMandate).
func (s *Store) TransitionMandate(ctx context.Context, id, to string, at time.Time) (bool, error) {
	current, err := s.GetMandate(ctx, id)
	if err != nil {
		return false, err
	}
	if current.Status == to {
		return false, nil
	}
	if !MandateTransitionAllowed(current.Status, to) {
		return false, fmt.Errorf("mandate transition not allowed: %s -> %s", current.Status, to)
	}
	if to == MandateStatusRevoked {
		changed, err := s.RevokeMandate(ctx, id, at)
		if err != nil || !changed {
			return changed, err
		}
		_, err = s.pool.Exec(ctx, `UPDATE desktop_mandate SET status=$2 WHERE id=$1`, id, to)
		return err == nil, err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE desktop_mandate SET status=$2 WHERE id=$1`, id, to)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if to == MandateStatusExpired {
		// Истечение закрывает доступ: завершаем открытые операции мандата
		// (§6.4 п.5–6: истечение срока закрывает доступ, отзыв — операции).
		if _, err := s.CancelToolRequestsByMandate(ctx, id, at); err != nil {
			notifyMandateLifecycle(ctx, s, id, current.Status, to, at)
			return true, err
		}
	}
	notifyMandateLifecycle(ctx, s, id, current.Status, to, at)
	return true, nil
}

// MandateCheck — контекст проверяемой операции (§8.2).
type MandateCheck struct {
	RunID       string
	TargetID    string
	WorkspaceID string
	// Operation — тип операции (shell.exec, files.read, files.write, ...).
	Operation string
	// Path — путь рабочей области для проверки ограничений путей (§6.2).
	Path string
	// Host/Port — адрес назначения сетевой операции (port forwarding, §11.2):
	// с ними проверяется egress-политика мандата (§11.3). Пустой Host и нулевой
	// Port — операция без привязки к сети, egress не проверяется.
	Host string
	Port int
	Now  time.Time
}

// Результаты проверки полномочий (§8.2).
const (
	MandateAllow            = "allow"
	MandateAllowConstrained = "allow_with_constraints"
	MandateRequireApproval  = "require_approval"
	MandateDeny             = "deny"
)

// MandateVerdict — результат проверки полномочий с причиной.
type MandateVerdict struct {
	Outcome string
	Reason  string
}

// CheckMandate — проверка операции по мандату (§8.2): действительность,
// привязка к Run/Target/Workspace, разрешённость операции, ограничения путей.
// Проверка не расширяет полномочия: адаптер перепроверяет ограничения своей
// политики, и действует правило «Mandate ⊆ LocalPolicy» (§15.2).
func CheckMandate(m Mandate, check MandateCheck) MandateVerdict {
	now := check.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	status := m.Status
	if status == "" {
		status = MandateStatusAuthorized
	}
	switch status {
	case MandateStatusRequested, MandateStatusReviewing:
		return mandateDeny("mandate is not authorized yet")
	case MandateStatusSuspended:
		return mandateDeny("mandate is suspended")
	case MandateStatusRevoked, MandateStatusDenied, MandateStatusCompleted, MandateStatusExpired:
		return mandateDeny("mandate is " + status)
	}
	if m.RevokedAt != nil {
		return mandateDeny("mandate is revoked")
	}
	if m.ExpiresAt != nil && !m.ExpiresAt.After(now) {
		return mandateDeny("mandate expired")
	}
	// Привязка к задаче: handle мандата не переиспользуется в другом Run (§5.4).
	if m.RunID != "" && m.RunID != check.RunID {
		return mandateDeny("mandate belongs to another run")
	}
	if m.TargetID != "" && m.TargetID != check.TargetID {
		return mandateDeny("mandate belongs to another target")
	}
	if m.WorkspaceID != "" && m.WorkspaceID != check.WorkspaceID {
		return mandateDeny("mandate belongs to another workspace")
	}
	// Операции: пустые перечни — легаси-мандат старой модели (широкий скоуп);
	// при заданном перечне операция обязана быть в нём (§6.2).
	operations := mandateStringList(m.Limits["allowed_operations"])
	tools := mandateStringList(m.Limits["allowed_tools"])
	if (len(operations) > 0 || len(tools) > 0) && check.Operation != "" {
		if !mandateOperationAllowed(operations, check.Operation) && !mandateContains(tools, check.Operation) {
			return mandateDeny("operation is not allowed by the mandate: " + check.Operation)
		}
	}
	// Ограничения путей (§6.2 constraints): denied — запрет, allowed — граница.
	for _, prefix := range mandateStringList(m.Limits["denied_paths"]) {
		if mandatePathMatches(check.Path, prefix) {
			return mandateDeny("path is denied by the mandate: " + check.Path)
		}
	}
	allowed := mandateStringList(m.Limits["allowed_paths"])
	constrained := false
	if len(allowed) > 0 && check.Path != "" {
		constrained = true
		matched := false
		for _, prefix := range allowed {
			if mandatePathMatches(check.Path, prefix) {
				matched = true
				break
			}
		}
		if !matched {
			return mandateDeny("path is outside the mandate: " + check.Path)
		}
	}
	// Сетевые ограничения (§11.1, §11.3): операция с адресом назначения
	// (port forwarding) перепроверяется по egress-политике мандата.
	if check.Host != "" || check.Port > 0 {
		if err := MandateEgressAllowed(m.Limits, check.Host, check.Port); err != nil {
			return mandateDeny(err.Error())
		}
	}
	if constrained {
		return MandateVerdict{Outcome: MandateAllowConstrained, Reason: "path constrained by the mandate"}
	}
	return MandateVerdict{Outcome: MandateAllow}
}

func mandateDeny(reason string) MandateVerdict {
	return MandateVerdict{Outcome: MandateDeny, Reason: reason}
}

// mandateStringList — список строк из JSON-массива карты лимитов.
func mandateStringList(value any) []string {
	switch list := value.(type) {
	case []string:
		return list
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

func mandateContains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// mandateOperationAllowed — проверка операции по allowed_operations с
// поддержкой семейств (docs/uee-execution-control-fixes.md §2.3): «shell.*»
// покрывает все операции семейства shell; точное имя — как раньше. Пустой
// список трактуется вызывающей стороной (нет ограничений).
func mandateOperationAllowed(list []string, operation string) bool {
	for _, item := range list {
		if item == operation {
			return true
		}
		if strings.HasSuffix(item, ".*") {
			family := strings.TrimSuffix(item, "*") // "shell." → префикс
			if family != "" && strings.HasPrefix(operation, family) {
				return true
			}
		}
	}
	return false
}

// mandatePathMatches — путь внутри разрешённой области: префикс с границей
// сегмента (/projects/demo покрывает /projects/demo/src, но не /projects/demo2).
func mandatePathMatches(path, prefix string) bool {
	if path == "" || prefix == "" {
		return false
	}
	if path == prefix {
		return true
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return strings.HasPrefix(path, prefix) || strings.HasPrefix(strings.TrimSuffix(path, "/"), prefix)
}

// ---------------------------------------------------------------------------
// Egress Policy (§11.3): allowlist хостов/портов в network_policy
// ---------------------------------------------------------------------------

// Уровни сетевого доступа мандата (network_access Limits, §11.1/§11.3).
const (
	MandateNetworkNone       = "none"
	MandateNetworkRestricted = "restricted"
	MandateNetworkFull       = "full"
)

// Ключи Limits egress-политики — канон MandateLimitsViolations
// ("network.allowed_hosts") и protocol::NetworkPolicy (desktop/crates/protocol):
//
//	"network_access": "none" | "restricted" | "full"
//	"network_policy": {
//	  "allowed_hosts": ["db.internal", "*.example.com", "10.0.0.5", "10.0.0.0/8"],
//	  "allowed_ports": [5432, 22],
//	  "denied_hosts":  ["169.254.0.0/16", "metadata.google.internal"]
//	}
const (
	MandateLimitsNetworkAccess = "network_access"
	MandateLimitsNetworkPolicy = "network_policy"
	MandateNetworkAllowedHosts = "allowed_hosts"
	MandateNetworkAllowedPorts = "allowed_ports"
	MandateNetworkDeniedHosts  = "denied_hosts"
)

// MandateEgressAllowed — исполнение egress-политики мандата (§11.3) для сетевой
// операции к host:port. Fail-closed, семантика ключей Limits:
//
//   - network_access "none" (или пусто) — любой сетевой запрос отклоняется
//     (сетевой доступ — отдельная возможность, §11.1);
//   - "restricted" — только явно перечисленное: ПУСТОЙ allowed_hosts = отказ
//     всему (deny-all) — «restricted = ограниченный доступ» задаётся явным
//     перечнем, иначе он совпал бы с full; loopback тоже требует явного
//     перечисления ("localhost", "127.0.0.1", "::1"); пустой allowed_ports =
//     любой порт разрешённого хоста (порт — необязательное уточнение §11.3);
//   - "full" — любой хост и порт, КРОМЕ denied_hosts;
//   - denied_hosts побеждает всегда (и при full) — «запрет доступа к
//     чувствительным сетям» (§11.3);
//   - wildcard "*.example.com" покрывает поддомены (a.example.com,
//     x.a.example.com), но не сам example.com; "*" — любой хост; IP
//     сравнивается по значению, CIDR — по вхождению адреса; сравнение
//     регистронезависимое.
func MandateEgressAllowed(limits map[string]any, host string, port int) error {
	network := mandateNetworkAccess(limits)
	if network != MandateNetworkRestricted && network != MandateNetworkFull {
		return fmt.Errorf(
			"network access is not granted (network_access=%q, §11.3): request network_access=restricted or full with execution.mandate.request",
			network)
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	policy := mandateNetworkPolicy(limits)
	// denied_hosts всегда побеждает, включая full (§11.3).
	for _, pattern := range mandateStringList(policy[MandateNetworkDeniedHosts]) {
		if mandateHostMatches(pattern, host) {
			return fmt.Errorf("host %q is denied by the mandate egress policy (denied_hosts, §11.3)", host)
		}
	}
	if network == MandateNetworkFull {
		return nil
	}
	allowedHosts := mandateStringList(policy[MandateNetworkAllowedHosts])
	if len(allowedHosts) == 0 {
		return errors.New(
			`restricted network access (network_access="restricted") with empty allowed_hosts grants nothing (§11.3): list the permitted hosts in network_policy.allowed_hosts`)
	}
	matched := false
	for _, pattern := range allowedHosts {
		if mandateHostMatches(pattern, host) {
			matched = true
			break
		}
	}
	if !matched {
		return fmt.Errorf("host %q is outside network_policy.allowed_hosts (network_access=restricted, §11.3)", host)
	}
	allowedPorts := mandateIntList(policy[MandateNetworkAllowedPorts])
	if len(allowedPorts) == 0 {
		return nil // порт не ограничен: уточнение allowed_ports необязательно
	}
	if port <= 0 {
		return errors.New("network_policy.allowed_ports is set (§11.3): the destination port must be listed there")
	}
	for _, allowed := range allowedPorts {
		if allowed == port {
			return nil
		}
	}
	return fmt.Errorf("port %d is outside network_policy.allowed_ports (network_access=restricted, §11.3)", port)
}

// mandateNetworkAccess — уровень network_access мандата; пусто = none (§11.1:
// сетевой доступ не запрашивался — его нет).
func mandateNetworkAccess(limits map[string]any) string {
	network, _ := limits[MandateLimitsNetworkAccess].(string)
	network = strings.TrimSpace(network)
	if network == "" {
		return MandateNetworkNone
	}
	return network
}

// mandateNetworkPolicy — карта network_policy Limits (пустая карта, если нет).
func mandateNetworkPolicy(limits map[string]any) map[string]any {
	policy, _ := limits[MandateLimitsNetworkPolicy].(map[string]any)
	if policy == nil {
		return map[string]any{}
	}
	return policy
}

// mandateHostMatches — покрытие хоста паттерном egress-списка (§11.3):
// "*" — любой; "*.example.com" — поддомены (не сам example.com); CIDR —
// вхождение IP; иначе точное совпадение (регистронезависимое).
func mandateHostMatches(pattern, host string) bool {
	pattern = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(pattern, ".")))
	host = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(host, ".")))
	if pattern == "" || host == "" {
		return false
	}
	if pattern == "*" {
		return true
	}
	if suffix, ok := strings.CutPrefix(pattern, "*."); ok {
		return strings.HasSuffix(host, "."+suffix) && len(host) > len(suffix)+1
	}
	if strings.Contains(pattern, "/") {
		_, cidr, err := net.ParseCIDR(pattern)
		if err != nil {
			return false
		}
		ip := net.ParseIP(host)
		return ip != nil && cidr.Contains(ip)
	}
	if ip := net.ParseIP(pattern); ip != nil {
		other := net.ParseIP(host)
		return other != nil && ip.Equal(other)
	}
	return pattern == host
}

// mandateHostCovered — покрывает ли паттерн родителя паттерн ребёнка при
// сужении allowlist (§7.2): точный хост ⊆ wildcard-суффикса/CIDR-сети/"*",
// wildcard ребёнка ⊆ wildcard того же или более широкого суффикса.
func mandateHostCovered(parent, child string) bool {
	parent = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(parent, ".")))
	child = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(child, ".")))
	if parent == "" || child == "" {
		return false
	}
	if parent == "*" || parent == child {
		return true
	}
	if suffix, ok := strings.CutPrefix(parent, "*."); ok {
		if childSuffix, ok := strings.CutPrefix(child, "*."); ok {
			return strings.HasSuffix(childSuffix, "."+suffix)
		}
		return strings.HasSuffix(child, "."+suffix) && len(child) > len(suffix)+1
	}
	if strings.Contains(parent, "/") {
		if strings.Contains(child, "/") {
			return false // CIDR ⊆ CIDR не вычисляется — только равенство выше
		}
		_, cidr, err := net.ParseCIDR(parent)
		if err != nil {
			return false
		}
		ip := net.ParseIP(child)
		return ip != nil && cidr.Contains(ip)
	}
	return false
}

// mandateIntList — список целых из JSON-массива (числа и строки «80»).
func mandateIntList(value any) []int {
	out := []int{}
	add := func(item any) {
		if n, ok := mandateNumber(item); ok {
			out = append(out, int(n))
			return
		}
		if text, ok := item.(string); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(text)); err == nil {
				out = append(out, n)
			}
		}
	}
	switch items := value.(type) {
	case []int:
		return append(out, items...)
	case []any:
		for _, item := range items {
			add(item)
		}
	case []string:
		for _, item := range items {
			add(item)
		}
	}
	return out
}

// mandateUnionStrings — объединение списков без дублей (порядок первого появления).
func mandateUnionStrings(lists ...[]string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, list := range lists {
		for _, item := range list {
			if item == "" || seen[item] {
				continue
			}
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Сужение ограничений (§7.2 «Изменить ограничения»)
// ---------------------------------------------------------------------------

// MandateNarrowSpec — согласованные пользователем ограничения формы
// «Изменить ограничения» (§7.2). Имена полей совпадают с аргументами
// execution.mandate.request; непустое поле — предложение сужения, пустое
// оставляет текущее ограничение мандата без изменений.
type MandateNarrowSpec struct {
	Operations         []string
	AllowedPaths       []string
	DeniedPaths        []string
	NetworkAccess      string
	AllowedHosts       []string
	AllowedPorts       []int
	DeniedHosts        []string
	MaxDurationSeconds int
}

// MandateNarrowSpecFromValues разбирает values решения пользователя (§7.2):
// ключи формы — operations, allowed_paths, denied_paths, network_access,
// allowed_hosts, allowed_ports, denied_hosts, expires_in_seconds.
func MandateNarrowSpecFromValues(values map[string]any) MandateNarrowSpec {
	var spec MandateNarrowSpec
	if values == nil {
		return spec
	}
	spec.Operations = mandateStringList(values["operations"])
	if spec.Operations == nil {
		spec.Operations = mandateStringList(values["allowed_operations"])
	}
	spec.AllowedPaths = mandateStringList(values["allowed_paths"])
	spec.DeniedPaths = mandateStringList(values["denied_paths"])
	spec.NetworkAccess = strings.TrimSpace(mandateValueString(values["network_access"]))
	spec.AllowedHosts = mandateStringList(values[MandateNetworkAllowedHosts])
	spec.AllowedPorts = mandateIntList(values[MandateNetworkAllowedPorts])
	spec.DeniedHosts = mandateStringList(values[MandateNetworkDeniedHosts])
	if n, ok := mandateNumber(values["expires_in_seconds"]); ok && n > 0 {
		spec.MaxDurationSeconds = int(n)
	}
	return spec
}

func mandateValueString(value any) string {
	text, _ := value.(string)
	return text
}

// Empty — форма «Изменить ограничения» без единого ограничения: сужать нечего,
// такое решение ничего не выдаёт (авто-согласование запрещено, §6.4).
func (spec MandateNarrowSpec) Empty() bool {
	return len(spec.Operations) == 0 && len(spec.AllowedPaths) == 0 && len(spec.DeniedPaths) == 0 &&
		spec.NetworkAccess == "" && len(spec.AllowedHosts) == 0 && len(spec.AllowedPorts) == 0 &&
		len(spec.DeniedHosts) == 0 && spec.MaxDurationSeconds == 0
}

// NarrowedMandateLimits строит лимиты после решения «Изменить ограничения»
// (§7.2): результат — всегда ⊆ текущих ограничений (§6.4 п.2): множества
// только сужаются, запреты (denied_paths/denied_hosts) объединяются, сетевой
// доступ и срок только ужесточаются. Любое расширение — ошибка с перечнем
// нарушений: мандат выдаётся только суженным.
func NarrowedMandateLimits(current map[string]any, spec MandateNarrowSpec) (map[string]any, error) {
	out := map[string]any{}
	for key, value := range current {
		out[key] = value
	}
	if len(spec.Operations) > 0 {
		out["allowed_operations"] = append([]string(nil), spec.Operations...)
	}
	violations := []string{}
	if len(spec.AllowedPaths) > 0 {
		// allowed_paths не входит в mandateSetKeys — граница путей проверяется
		// здесь: путь сужения обязан лежать внутри текущей области (§6.2).
		parentPaths := mandateStringList(current["allowed_paths"])
		for _, child := range spec.AllowedPaths {
			covered := false
			for _, parent := range parentPaths {
				if mandatePathMatches(child, parent) {
					covered = true
					break
				}
			}
			if !covered && len(parentPaths) > 0 {
				violations = append(violations, fmt.Sprintf("allowed_paths: '%s' not permitted by the current mandate", child))
			}
		}
		out["allowed_paths"] = append([]string(nil), spec.AllowedPaths...)
	}
	if len(spec.DeniedPaths) > 0 {
		out["denied_paths"] = mandateUnionStrings(mandateStringList(current["denied_paths"]), spec.DeniedPaths)
	}
	// Сетевой доступ — только ужесточение: none < restricted < full.
	if spec.NetworkAccess != "" {
		if mandateNetworkRank(spec.NetworkAccess) < 0 {
			violations = append(violations, "network_access must be none, restricted or full")
		} else if mandateNetworkRank(spec.NetworkAccess) > mandateNetworkRank(mandateNetworkAccess(current)) {
			violations = append(violations, fmt.Sprintf(
				"network_access cannot be widened by narrowing: %q -> %q", mandateNetworkAccess(current), spec.NetworkAccess))
		} else {
			out[MandateLimitsNetworkAccess] = spec.NetworkAccess
		}
	}
	// Egress (§11.3): allowed_hosts/allowed_ports — только ⊆ текущих,
	// denied_hosts только пополняются.
	currentPolicy := mandateNetworkPolicy(current)
	if len(spec.AllowedHosts) > 0 || len(spec.AllowedPorts) > 0 || len(spec.DeniedHosts) > 0 {
		policy := map[string]any{}
		for key, value := range currentPolicy {
			policy[key] = value
		}
		if len(spec.AllowedHosts) > 0 {
			parentHosts := mandateStringList(currentPolicy[MandateNetworkAllowedHosts])
			if len(parentHosts) == 0 && mandateNetworkRank(mandateNetworkAccess(current)) != mandateNetworkRank(MandateNetworkFull) {
				// Пустой allowlist у restricted на исполнении — deny-all:
				// добавить хосты сужением нельзя (§6.4 п.2).
				violations = append(violations, "allowed_hosts cannot be added by narrowing: the current policy allows no host")
			} else {
				for _, child := range spec.AllowedHosts {
					covered := false
					for _, parent := range parentHosts {
						if mandateHostCovered(parent, child) {
							covered = true
							break
						}
					}
					if !covered && len(parentHosts) > 0 {
						violations = append(violations, fmt.Sprintf("network.allowed_hosts: '%s' not permitted by the current mandate", child))
					}
				}
				policy[MandateNetworkAllowedHosts] = append([]string(nil), spec.AllowedHosts...)
			}
		}
		if len(spec.AllowedPorts) > 0 {
			// Пустой allowed_ports = любой порт → любые порты допустимы как сужение.
			for _, child := range spec.AllowedPorts {
				covered := false
				for _, parent := range mandateIntList(currentPolicy[MandateNetworkAllowedPorts]) {
					if parent == child {
						covered = true
						break
					}
				}
				if !covered && len(mandateIntList(currentPolicy[MandateNetworkAllowedPorts])) > 0 {
					violations = append(violations, fmt.Sprintf("network.allowed_ports: '%d' not permitted by the current mandate", child))
				}
			}
			policy[MandateNetworkAllowedPorts] = append([]int(nil), spec.AllowedPorts...)
		}
		if len(spec.DeniedHosts) > 0 {
			policy[MandateNetworkDeniedHosts] = mandateUnionStrings(
				mandateStringList(currentPolicy[MandateNetworkDeniedHosts]), spec.DeniedHosts)
		}
		out[MandateLimitsNetworkPolicy] = policy
	}
	// Срок — только сокращение (бюджет ≤ родительского, mandateBudgetKeys).
	if spec.MaxDurationSeconds > 0 {
		if currentBudget, ok := mandateNumber(out["max_duration_seconds"]); !ok || currentBudget > float64(spec.MaxDurationSeconds) {
			out["max_duration_seconds"] = float64(spec.MaxDurationSeconds)
		}
	}
	// Общая гарантия «только ⊆» (множества/бюджеты). network_policy сверяется
	// отдельно — семантика wildcard-хостов (§11.3) шире префиксов
	// mandatePatternMatches, поэтому исключается из общей проверки.
	violations = append(violations, MandateLimitsViolations(mandateWithoutNetworkPolicy(out), mandateWithoutNetworkPolicy(current))...)
	if len(violations) > 0 {
		return nil, fmt.Errorf("narrowed limits exceed the current mandate: %s", strings.Join(violations, "; "))
	}
	return out, nil
}

func mandateWithoutNetworkPolicy(limits map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range limits {
		if key == MandateLimitsNetworkPolicy {
			continue
		}
		out[key] = value
	}
	return out
}

// mandateNetworkRank — уровни network_access для сравнения жёсткости
// (none < restricted < full); неизвестное значение — ниже всех (fail-closed).
func mandateNetworkRank(network string) int {
	switch network {
	case MandateNetworkNone, "":
		return 0
	case MandateNetworkRestricted:
		return 1
	case MandateNetworkFull:
		return 2
	default:
		return -1
	}
}

// NarrowedMandateExpiry — срок после сужения (§7.2): заявленный срок действия
// только сокращает текущий (или задаёт срок бессрочному мандату).
func NarrowedMandateExpiry(current *time.Time, spec MandateNarrowSpec, now time.Time) *time.Time {
	if spec.MaxDurationSeconds <= 0 {
		return current
	}
	candidate := now.Add(time.Duration(spec.MaxDurationSeconds) * time.Second).UTC()
	if current == nil || candidate.Before(*current) {
		return &candidate
	}
	return current
}
