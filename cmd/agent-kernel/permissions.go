package main

// Granular Authorization («Granular Authorization и аудит доступа» §5.1–§5.5):
// модель 13 permissions, составление ролей из permissions и серверная проверка
// права на каждый API-вызов. UI-скрытие кнопки не является механизмом
// безопасности — каждый маршрут обязан вызывать allowPermission (или
// requestHasPermission + ручной отказ) на сервере.
//
// Модель ролей (обратная совместимость с RoleReader/RoleOperator/RoleAdmin):
//
//	Reader   = View Run, View Target, View Operations, View Changes, View Mandates
//	Writer   = набросок роли записи: тот же набор, что Reader (исторически
//	           маршруты исполнения различали только reader/operator)
//	Operator = Reader + Send Instruction, Pause Run, Stop Operation, Stop Run,
//	           Manage Mandate, Emergency Stop Target, Manage Watches
//	Admin    = всё, КРОМЕ View Sensitive Output
//
// View Sensitive Output ни одна роль не даёт автоматически (§5.2 «админ ≠
// доступ к содержимому секретов»): право выдаётся явно через grants
// (controlplane.Principal.Grants; статические токены — пятое поле записи
// `token:subject:role:projects:grants`, workspace-пользователи — поле Grants
// principal'а, см. отчёт о точках врезки).
//
// Существующие ограничения владения сохраняются и дополняют permission:
// право наблюдать за Target не означает право управлять всеми Run на нём,
// право управлять Run не означает право отзывать чужой Mandate (владение
// проверяется executionActor.owns / requireRun / requireMandate /
// requireTarget поверх permission).
//
// Аудит фактического чтения чувствительных данных (§5.3) — auditSensitiveView:
// события sensitive_output.viewed / operation_output.viewed / file_diff.viewed /
// execution_evidence.viewed / mandate_details.viewed через
// workspace.RecordSensitiveView поверх RecordAccessAudit.

import (
	"context"
	"fmt"
	"hash/fnv"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// Permission — отдельное право (§5.1). Имена совпадают с таблицей §5.1.
type Permission string

const (
	PermViewRun             Permission = "View Run"
	PermViewTarget          Permission = "View Target"
	PermViewOperations      Permission = "View Operations"
	PermViewSensitiveOutput Permission = "View Sensitive Output"
	PermViewChanges         Permission = "View Changes"
	PermViewMandates        Permission = "View Mandates"
	PermSendInstruction     Permission = "Send Instruction"
	PermPauseRun            Permission = "Pause Run"
	PermStopOperation       Permission = "Stop Operation"
	PermStopRun             Permission = "Stop Run"
	PermManageMandate       Permission = "Manage Mandate"
	PermEmergencyStopTarget Permission = "Emergency Stop Target"
	PermManageWatches       Permission = "Manage Watches"
)

// allPermissions — полный каталог §5.1 (13 прав).
var allPermissions = []Permission{
	PermViewRun, PermViewTarget, PermViewOperations, PermViewSensitiveOutput,
	PermViewChanges, PermViewMandates, PermSendInstruction, PermPauseRun,
	PermStopOperation, PermStopRun, PermManageMandate, PermEmergencyStopTarget,
	PermManageWatches,
}

// ParsePermission распознаёт каноническое имя права (пробелы/регистр не
// значимы для grants).
func ParsePermission(raw string) (Permission, bool) {
	normalized := strings.Join(strings.Fields(raw), " ")
	for _, perm := range allPermissions {
		if strings.EqualFold(normalized, string(perm)) {
			return perm, true
		}
	}
	return "", false
}

// PermissionSet — набор permissions; из наборов составляются роли (§5.1
// «Предусмотреть возможность составления ролей»).
type PermissionSet map[Permission]bool

// Permissions собирает набор из перечисленных прав.
func Permissions(perms ...Permission) PermissionSet {
	set := make(PermissionSet, len(perms))
	for _, perm := range perms {
		set[perm] = true
	}
	return set
}

// Has проверяет право в наборе.
func (s PermissionSet) Has(perm Permission) bool { return s != nil && s[perm] }

// With возвращает расширенную копию набора (композиция ролей из прав).
func (s PermissionSet) With(perms ...Permission) PermissionSet {
	out := make(PermissionSet, len(s)+len(perms))
	for perm := range s {
		out[perm] = true
	}
	for _, perm := range perms {
		out[perm] = true
	}
	return out
}

// Names возвращает канонические имена набора (сортировка — по каталогу §5.1).
func (s PermissionSet) Names() []string {
	names := []string{}
	for _, perm := range allPermissions {
		if s.Has(perm) {
			names = append(names, string(perm))
		}
	}
	return names
}

// Role — составная роль: имя + набор permissions. Так роли собираются из
// прав (§5.1); встроенные роли ниже — те же значения для обратной
// совместимости с controlplane.Role.
type Role struct {
	Name        string
	Permissions PermissionSet
}

// Allows проверяет право роли.
func (r Role) Allows(perm Permission) bool { return r.Permissions.Has(perm) }

// With возвращает роль с дополнительными permissions (композиция ролей).
func (r Role) With(perms ...Permission) Role {
	return Role{Name: r.Name, Permissions: r.Permissions.With(perms...)}
}

// ComposeRole составляет роль из permissions.
func ComposeRole(name string, perms ...Permission) Role {
	return Role{Name: name, Permissions: Permissions(perms...)}
}

// Наборы прав встроенных ролей. View Sensitive Output не входит ни в один
// набор — только явная выдача (§5.2).
var (
	roleReaderPermissions = Permissions(
		PermViewRun, PermViewTarget, PermViewOperations, PermViewChanges, PermViewMandates,
	)
	// Writer исторически проходил те же reader-проверки на маршрутах
	// исполнения — набор сохранён без изменений.
	roleWriterPermissions   = roleReaderPermissions
	roleOperatorPermissions = roleReaderPermissions.With(
		PermSendInstruction, PermPauseRun, PermStopOperation, PermStopRun,
		PermManageMandate, PermEmergencyStopTarget, PermManageWatches,
	)
	// Admin = всё, кроме View Sensitive Output (§5.2): содержимое секретов и
	// чувствительный вывод выдаются только по явному праву.
	roleAdminPermissions = roleOperatorPermissions
)

// RolePermissions — набор permissions встроенной роли (обратная совместимость
// с controlplane.Role-лестницей).
func RolePermissions(role controlplane.Role) PermissionSet {
	switch role {
	case controlplane.RoleReader:
		return roleReaderPermissions
	case controlplane.RoleWriter:
		return roleWriterPermissions
	case controlplane.RoleOperator:
		return roleOperatorPermissions
	case controlplane.RoleAdmin:
		return roleAdminPermissions
	default:
		return Permissions()
	}
}

// principalPermissions — фактические права principal'а: набор роли плюс
// явные grants (например «View Sensitive Output»).
func principalPermissions(p controlplane.Principal) PermissionSet {
	set := RolePermissions(p.Role).With()
	for _, grant := range p.Grants {
		if perm, ok := ParsePermission(grant); ok {
			set[perm] = true
		}
	}
	return set
}

// requestHasPermission — серверная проверка права без записи ответа (§5.2).
// Выключенный gate (anonymous admin) пропускает всё — как gate.Allow;
// включенный gate без principal'а в контексте — отказ (fail-closed).
func requestHasPermission(r *http.Request, gate *controlplane.Gate, perm Permission) bool {
	principal, authenticated := controlplane.FromContext(r.Context())
	if !gate.Enabled() {
		return true
	}
	if !authenticated {
		return false
	}
	return principalPermissions(principal).Has(perm)
}

// allowPermission — серверная проверка permission на каждый API-вызов (§5.2):
// аутентификация, область проектов (как gate.Allow) и конкретное право.
// Ответ 401/403 записывается здесь; false — хендлер обязан остановиться.
func allowPermission(w http.ResponseWriter, r *http.Request, gate *controlplane.Gate, perm Permission, projects ...string) bool {
	principal, authenticated := controlplane.FromContext(r.Context())
	if !gate.Enabled() {
		return true
	}
	if !authenticated {
		// Включенный gate без principal'а: хендлер смонтирован без
		// middleware аутентификации — fail-closed (как gate.Allow).
		writeError(w, http.StatusUnauthorized, errUnauthorized)
		return false
	}
	for _, project := range projects {
		if project == "" {
			if !principal.AllowsAllProjects() {
				writeError(w, http.StatusForbidden, fmt.Errorf("token %q may not query across projects; set a project filter", principal.Subject))
				return false
			}
			continue
		}
		if !principal.AllowsProject(project) {
			writeError(w, http.StatusForbidden, fmt.Errorf("token %q has no access to project %q", principal.Subject, project))
			return false
		}
	}
	if !principalPermissions(principal).Has(perm) {
		writeError(w, http.StatusForbidden, fmt.Errorf("token %q lacks permission %q", principal.Subject, perm))
		return false
	}
	return true
}

// interventionPermission — право, требуемое для вмешательства по его типу
// (§5.1: Send Instruction / Pause Run / Stop Operation / Stop Run /
// Manage Mandate / Emergency Stop Target). Просмотр вмешательств — View Run.
func interventionPermission(typ string) Permission {
	switch typ {
	case workspace.InterventionTypeInstruction, workspace.InterventionTypeClarification,
		workspace.InterventionTypeReplan, workspace.InterventionTypeRequestExplanation:
		return PermSendInstruction
	case workspace.InterventionTypePauseRun, workspace.InterventionTypeResumeRun:
		return PermPauseRun
	case workspace.InterventionTypeStopRun:
		return PermStopRun
	case workspace.InterventionTypeStopOperation, workspace.InterventionTypeCloseSession:
		return PermStopOperation
	case workspace.InterventionTypeSuspendMandate, workspace.InterventionTypeResumeMandate,
		workspace.InterventionTypeRestrictMandate, workspace.InterventionTypeRevokeMandate:
		return PermManageMandate
	case workspace.InterventionTypeEmergencyStopTarget:
		return PermEmergencyStopTarget
	}
	// Неизвестный тип отклоняется позже ValidateIntervention; до тех пор
	// требуется право отправки инструкции — не менее строгий путь.
	return PermSendInstruction
}

// ---------------------------------------------------------------------------
// Защита вывода (§5.4)
// ---------------------------------------------------------------------------

// redactSensitiveText — маскирование секретов до передачи клиенту, а не
// только в UI (§5.4): детерминированные паттерны observation/redact.go.
func redactSensitiveText(s string) string {
	if s == "" {
		return s
	}
	return observation.RedactString(s)
}

// ---------------------------------------------------------------------------
// Аудит фактического чтения чувствительных данных (§5.3)
// ---------------------------------------------------------------------------

// accessAuditor — минимальная поверхность записи аудита (*workspace.Store и
// тестовые фейки с RecordAccessAudit).
type accessAuditor interface {
	RecordAccessAudit(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error
}

// sensitiveReadType — тип операции чтения (§5.3 «гранулярность»):
// open — открытие содержимого; page — новая порция данных (пагинация,
// догрузка); export — экспорт или скачивание.
func sensitiveReadType(r *http.Request) string {
	query := r.URL.Query()
	switch strings.TrimSpace(strings.ToLower(query.Get("format"))) {
	case "markdown", "csv", "zip", "export":
		return workspace.AccessReadExport
	}
	for _, key := range []string{"export", "download"} {
		if strings.TrimSpace(query.Get(key)) != "" {
			return workspace.AccessReadExport
		}
	}
	if cursor := strings.TrimSpace(query.Get("cursor")); cursor != "" {
		return workspace.AccessReadPage
	}
	if after := strings.TrimSpace(query.Get("after")); after != "" {
		return workspace.AccessReadPage
	}
	if offset := strings.TrimSpace(query.Get("offset")); offset != "" && offset != "0" {
		return workspace.AccessReadPage
	}
	if page := strings.TrimSpace(query.Get("page")); page != "" && page != "1" {
		return workspace.AccessReadPage
	}
	return workspace.AccessReadOpen
}

// sensitiveFingerprint — отпечаток отданного содержимого: по нему
// дедуплицируются повторные UI-кадры (§5.3 «не каждый UI-кадр»).
func sensitiveFingerprint(parts ...string) string {
	hash := fnv.New64a()
	for _, part := range parts {
		_, _ = hash.Write([]byte(part))
		_, _ = hash.Write([]byte{0})
	}
	return fmt.Sprintf("%016x", hash.Sum64())
}

// sensitiveAuditDedupe — дедупликация повторных чтений одного и того же
// содержимого: «повторные просмотры каждого UI-кадра» не записываются, новая
// порция данных (другой отпечаток) — записывается.
type sensitiveAuditDedupe struct {
	mu   sync.Mutex
	seen map[string]time.Time
	ttl  time.Duration
}

var sensitiveAuditDefaultDedupe = &sensitiveAuditDedupe{seen: map[string]time.Time{}, ttl: 15 * time.Minute}

// shouldRecord пропускает повтор того же чтения в пределах TTL.
func (d *sensitiveAuditDedupe) shouldRecord(key string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ttl <= 0 {
		return true
	}
	if last, ok := d.seen[key]; ok && now.Sub(last) < d.ttl {
		return false
	}
	// Потолок: карта не растёт бесконечно — старые записи просто отбрасываются.
	if len(d.seen) > 4096 {
		d.seen = map[string]time.Time{}
	}
	d.seen[key] = now
	return true
}

// resetSensitiveAuditDedupe — сброс дедупа повторных чтений (тесты).
func resetSensitiveAuditDedupe() {
	sensitiveAuditDefaultDedupe.mu.Lock()
	sensitiveAuditDefaultDedupe.seen = map[string]time.Time{}
	sensitiveAuditDefaultDedupe.mu.Unlock()
}

// auditSensitiveView — запись аудита фактического чтения чувствительных
// данных (§5.3). recorder — любой носитель RecordAccessAudit (*workspace.Store,
// desktopStore, тестовые фейки); nil или его отсутствие — тихий пропуск
// (аудит best-effort, чтение не блокируется).
//
// fingerprint — отпечаток отданного содержимого (sensitiveFingerprint):
// повтор того же содержимого в рамках TTL не создаёт новой записи, новая
// порция/новое содержимое — создаёт.
func auditSensitiveView(ctx context.Context, recorder any, r *http.Request, action string, access workspace.SensitiveViewAccess, fingerprint string) {
	if recorder == nil {
		return
	}
	auditor, ok := recorder.(accessAuditor)
	if !ok {
		return
	}
	actor := requestUserID(r)
	if actor == "" {
		return
	}
	if access.Source == "" {
		access.Source = r.Method + " " + r.URL.Path
	}
	if access.ReadType == "" {
		access.ReadType = sensitiveReadType(r)
	}
	if access.Access == "" {
		access.Access = workspace.AccessResultGranted
	}
	key := strings.Join([]string{actor, action, access.EntityKind, access.EntityID, access.ReadType, fingerprint}, "|")
	if !sensitiveAuditDefaultDedupe.shouldRecord(key, time.Now().UTC()) {
		return
	}
	if err := auditor.RecordAccessAudit(ctx, actor, action, access.EntityKind, access.EntityID, access.Details()); err != nil {
		// Best-effort (§5.3): сбой аудита не маскируется, но и не ломает чтение.
		return
	}
}
