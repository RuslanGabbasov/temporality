package main

// Execution Target Registry API (docs/unified-execution-enviroment.md §3, §14.1):
// реестр сред исполнения пользователя поверх workspace-таблиц execution_target/
// execution_workspace (workspace/executiontarget.go). Реестр хранит сведения о
// доступных целях, но сам по себе не выдаёт прав на операции: полномочия выдаёт
// только Mandate (§1.1, §3.2 «автоматически не выдаются никакие полномочия»).
//
// Поверхность desktop-шлюза:
//
//	GET    /v1/desktop/execution-targets            — список сред (авто-сид native)
//	POST   /v1/desktop/execution-targets            — регистрация среды
//	GET    /v1/desktop/execution-targets/{id}       — карточка (§3.4)
//	PATCH  /v1/desktop/execution-targets/{id}       — имя/доверие/доступность (§3.5)
//	DELETE /v1/desktop/execution-targets/{id}       — отзыв регистрации (§3.5)
//	GET    /v1/desktop/execution-targets/{id}/workspaces — рабочие области (§2.2)
//	POST   /v1/desktop/execution-targets/{id}/workspaces
//	DELETE /v1/desktop/execution-workspaces/{id}
//
// Интеграция Этапа 3 (§3.2): регистрация desktop-узла (desktop_nodes.go)
// перерегистрирует workstation-цель "ws-<nodeID>", отзыв узла отзывает её.
// Секреты и чувствительные параметры подключения в выдачу не попадают (§3.4).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/agent/execadapter"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// Состояния доступности цели (connection_state, §3.3): производные от строки
// реестра и liveness привязанного узла.
const (
	desktopTargetStateOnline      = "online"
	desktopTargetStateDegraded    = "degraded"
	desktopTargetStateUnavailable = "unavailable"
	desktopTargetStateDisabled    = "disabled"
	desktopTargetStateRevoked     = "revoked"
)

// Адаптер workstation-цели, обслуживаемой Desktop Connector (§4.2).
const desktopTargetConnectorAdapter = "desktop-connector"

// desktopTargetStore — опциональная поверхность Execution Target Registry
// (*workspace.Store); desktopStore её не несёт, подключение — type assertion
// (паттерн desktopMandateStore).
type desktopTargetStore interface {
	CreateExecutionTarget(ctx context.Context, t *workspace.ExecutionTarget) error
	UpsertExecutionTarget(ctx context.Context, t *workspace.ExecutionTarget) error
	SyncExecutionTargetLiveness(ctx context.Context, t *workspace.ExecutionTarget) (bool, error)
	ReinstateExecutionTarget(ctx context.Context, id string) error
	GetExecutionTarget(ctx context.Context, id string) (workspace.ExecutionTarget, error)
	ListExecutionTargets(ctx context.Context, ownerID string) ([]workspace.ExecutionTarget, error)
	ListAllExecutionTargets(ctx context.Context) ([]workspace.ExecutionTarget, error)
	UpdateExecutionTarget(ctx context.Context, t workspace.ExecutionTarget) error
	RevokeExecutionTarget(ctx context.Context, id string) error
	DeleteExecutionTarget(ctx context.Context, id string) error

	CreateExecutionWorkspace(ctx context.Context, w *workspace.ExecutionWorkspace) error
	GetExecutionWorkspace(ctx context.Context, id string) (workspace.ExecutionWorkspace, error)
	ListExecutionWorkspaces(ctx context.Context, targetID string) ([]workspace.ExecutionWorkspace, error)
	UpdateExecutionWorkspace(ctx context.Context, w workspace.ExecutionWorkspace) error
	DeleteExecutionWorkspace(ctx context.Context, id string) error
}

var _ desktopTargetStore = (*workspace.Store)(nil)

func (d *desktopAPI) targetStore() (desktopTargetStore, bool) {
	store, ok := d.store.(desktopTargetStore)
	return store, ok
}

// ---------------------------------------------------------------------------
// Модель ↔ JSON (без секретов: settings/access рабочих областей не отдаются)
// ---------------------------------------------------------------------------

// desktopExecutionTarget — строка реестра сред для ответов API.
type desktopExecutionTarget struct {
	ID              string     `json:"id"`
	OwnerID         string     `json:"owner_id"`
	Name            string     `json:"name"`
	Type            string     `json:"type"`
	Adapter         string     `json:"adapter"`
	TrustLevel      string     `json:"trust_level"`
	OrgUnitID       string     `json:"org_unit_id,omitempty"`
	Enabled         bool       `json:"enabled"`
	Capabilities    []string   `json:"capabilities"`
	NodeID          string     `json:"node_id,omitempty"`
	RegisteredAt    time.Time  `json:"registered_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	RevokedAt       *time.Time `json:"revoked_at,omitempty"`
	ConnectionState string     `json:"connection_state"`
	WorkspacesCount int        `json:"workspaces_count"`
}

// desktopExecutionWorkspace — рабочая область среды для ответов API (§2.2).
type desktopExecutionWorkspace struct {
	ID        string `json:"id"`
	TargetID  string `json:"target_id"`
	OwnerID   string `json:"owner_id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	RootPath  string `json:"root_path"`
	ProjectID string `json:"project_id,omitempty"`
	// Connection — метаданные подключения (§2.2, §4.3): это НЕ секреты (§9) —
	// значения секретов живут в Credential Broker и через интерфейс не
	// возвращаются никогда, а секретные ключи в настройках отклоняются при
	// записи (secretSettingsKey).
	Connection *desktopWorkspaceConnection `json:"connection,omitempty"`
	CreatedAt  time.Time                   `json:"created_at"`
	UpdatedAt  time.Time                   `json:"updated_at"`
}

// desktopWorkspaceConnection — видимые параметры подключения рабочей области:
// адрес/порт/пользователь/ссылка на учётные данные/отпечаток ключа сервера.
// Только известные ключи ssh-подключения — сырые настройки не раскрываются.
type desktopWorkspaceConnection struct {
	Host               string `json:"host,omitempty"`
	Port               int    `json:"port,omitempty"`
	User               string `json:"user,omitempty"`
	CredentialRef      string `json:"credential_ref,omitempty"`
	HostKeyFingerprint string `json:"host_key_fingerprint,omitempty"`
}

// desktopWorkspaceConnectionFrom — метаданные подключения из настроек области.
// Легаси-области с неполными настройками показывают то, что есть.
func desktopWorkspaceConnectionFrom(settings map[string]any) *desktopWorkspaceConnection {
	if len(settings) == 0 {
		return nil
	}
	str := func(key string) string {
		value, _ := settings[key].(string)
		return strings.TrimSpace(value)
	}
	conn := &desktopWorkspaceConnection{
		Host:               str("host"),
		User:               str("user"),
		CredentialRef:      str("credential_ref"),
		HostKeyFingerprint: str("host_key_fingerprint"),
	}
	switch port := settings["port"].(type) {
	case float64:
		conn.Port = int(port)
	case int:
		conn.Port = port
	}
	if conn.Host == "" && conn.User == "" && conn.CredentialRef == "" && conn.HostKeyFingerprint == "" && conn.Port == 0 {
		return nil
	}
	return conn
}

func desktopExecutionWorkspaceFrom(w workspace.ExecutionWorkspace) desktopExecutionWorkspace {
	return desktopExecutionWorkspace{
		ID: w.ID, TargetID: w.TargetID, OwnerID: w.OwnerID, Name: w.Name,
		Kind: w.Kind, RootPath: w.RootPath, ProjectID: w.ProjectID,
		Connection: desktopWorkspaceConnectionFrom(w.Settings),
		CreatedAt:  w.CreatedAt, UpdatedAt: w.UpdatedAt,
	}
}

func desktopExecutionWorkspacesFrom(items []workspace.ExecutionWorkspace) []desktopExecutionWorkspace {
	out := make([]desktopExecutionWorkspace, 0, len(items))
	for _, item := range items {
		out = append(out, desktopExecutionWorkspaceFrom(item))
	}
	return out
}

// sharedExecutionTargets — отбор общего реестра сред (web-desktop-parity-v2
// §9.3 «Следующий этап»): общие ресурсы — серверы/VM/контейнеры; персональные
// машины (workstation) и встроенная среда — нет. Свои видны всегда, чужие —
// по оргструктуре видимости: привязка к единице ограничивает видимость ею
// (пустая единица = вся организация — как у прочих ресурсов OrgVisible).
// owners — владелец во всех допустимых формах записи (id ↔ login).
func sharedExecutionTargets(items []workspace.ExecutionTarget, owners map[string]bool, visible []string) []workspace.ExecutionTarget {
	out := make([]workspace.ExecutionTarget, 0, len(items))
	for _, item := range items {
		if item.Type == workspace.TargetTypeWorkstation || item.Type == workspace.TargetTypeNative {
			continue
		}
		if !owners[item.OwnerID] && !workspace.OrgVisible(item.OrgUnitID, visible) {
			continue
		}
		out = append(out, item)
	}
	return out
}

// desktopTargetConnectionState — производное состояние среды (§3.3):
// отзыв и отключение — факты строки реестра; доступность workstation
// выводится из привязанного узла (отозванный или протухший heartbeat →
// unavailable). Состояние доступности не является состоянием авторизации.
// degraded (§15.4 universal-workstation-model): соединение есть, но узел
// сообщает не-ok security status — часть операций может быть недоступна.
func desktopTargetConnectionState(t workspace.ExecutionTarget, node *workspace.DesktopExecutionNode, now time.Time) string {
	if t.RevokedAt != nil {
		return desktopTargetStateRevoked
	}
	if !t.Enabled {
		return desktopTargetStateDisabled
	}
	if t.Type == workspace.TargetTypeWorkstation {
		if node == nil || node.RevokedAt != nil || node.LastSeenAt == nil ||
			now.Sub(*node.LastSeenAt) > desktopNodeStaleAfter {
			return desktopTargetStateUnavailable
		}
		if status := strings.TrimSpace(node.SecurityStatus); status != "" && status != "ok" {
			return desktopTargetStateDegraded
		}
	}
	return desktopTargetStateOnline
}

func desktopTargetFrom(t workspace.ExecutionTarget, node *workspace.DesktopExecutionNode, now time.Time, workspacesCount int) desktopExecutionTarget {
	capabilities := t.Capabilities
	if capabilities == nil {
		capabilities = []string{}
	}
	return desktopExecutionTarget{
		ID:              t.ID,
		OwnerID:         t.OwnerID,
		Name:            t.Name,
		Type:            t.Type,
		Adapter:         t.Adapter,
		TrustLevel:      t.TrustLevel,
		OrgUnitID:       t.OrgUnitID,
		Enabled:         t.Enabled,
		Capabilities:    capabilities,
		NodeID:          t.NodeID,
		RegisteredAt:    t.RegisteredAt,
		UpdatedAt:       t.UpdatedAt,
		RevokedAt:       t.RevokedAt,
		ConnectionState: desktopTargetConnectionState(t, node, now),
		WorkspacesCount: workspacesCount,
	}
}

// desktopTargetNode — узел, привязанный к цели (nil — привязки нет или узел
// не найден; доступность цели от этого не зависит, кроме workstation).
func (d *desktopAPI) desktopTargetNode(ctx context.Context, t workspace.ExecutionTarget) *workspace.DesktopExecutionNode {
	if t.NodeID == "" {
		return nil
	}
	node, err := d.desktopRuntime().GetExecutionNode(ctx, t.NodeID)
	if err != nil {
		return nil
	}
	return &node
}

// ---------------------------------------------------------------------------
// Настройки подключения рабочей области (§2.2, §4.3)
// ---------------------------------------------------------------------------

// secretSettingsKey — имя секретного ключа в настройках (§9): значения такого
// рода живут в Credential Broker, в настройках допустимы только ссылки.
func secretSettingsKey(settings map[string]any) string {
	for key := range settings {
		switch strings.ToLower(key) {
		case "password", "private_key", "passphrase", "token", "secret":
			return key
		}
	}
	return ""
}

// validateExecutionWorkspaceSettings — контракт настроек подключения до записи
// (§2.2, §4.3): настройки без адаптера их не поддерживающего отклоняются,
// ssh-настройки проверяются на полноту (host, credential_ref, пиннинг ключа).
// Так форма регистрации не может молча потерять введённое — невалидное
// настройки отклоняются с внятной ошибкой.
func validateExecutionWorkspaceSettings(adapter string, settings map[string]any) (string, error) {
	if len(settings) == 0 {
		return "", nil
	}
	// Пустой адаптер не запрещаем: цели, зарегистрированные до того, как
	// адаптер стал обязательным, исторически несли ssh-настройки в областях.
	if adapter != "" && adapter != workspace.AdapterSSH {
		return "invalid_settings", fmt.Errorf("connection settings apply only to the %q adapter", workspace.AdapterSSH)
	}
	if _, err := sshTargetSettingsFrom(workspace.ExecutionWorkspace{Settings: settings}); err != nil {
		return "invalid_settings", err
	}
	return "", nil
}

// desktopTargetView — строка реестра с рабочими областями: общий контекст
// списка и карточки (§3.4).
func (d *desktopAPI) desktopTargetView(ctx context.Context, store desktopTargetStore,
	t workspace.ExecutionTarget) (desktopExecutionTarget, []desktopExecutionWorkspace, error) {
	workspaces, err := store.ListExecutionWorkspaces(ctx, t.ID)
	if err != nil {
		return desktopExecutionTarget{}, nil, err
	}
	node := d.desktopTargetNode(ctx, t)
	return desktopTargetFrom(t, node, time.Now().UTC(), len(workspaces)),
		desktopExecutionWorkspacesFrom(workspaces), nil
}

// ---------------------------------------------------------------------------
// Авто-сид реестра (Этап 3)
// ---------------------------------------------------------------------------

// EnsureDefaultExecutionTargets лениво сидирует реестр пользователя: пока у
// него нет ни одной среды, создаётся встроенная (native) с базовой рабочей
// областью. Идемпотентно: детерминированные идентификаторы + Create с
// ON CONFLICT DO NOTHING — повторный вызов ничего не меняет.
func EnsureDefaultExecutionTargets(ctx context.Context, store desktopTargetStore, ownerID string) error {
	existing, err := store.ListExecutionTargets(ctx, ownerID)
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		return nil
	}
	target := workspace.ExecutionTarget{
		ID:         "native-" + ownerID,
		OwnerID:    ownerID,
		Name:       "Встроенная среда",
		Type:       workspace.TargetTypeNative,
		Adapter:    "native",
		TrustLevel: workspace.TrustLevelStandard,
		Enabled:    true,
	}
	if err := store.CreateExecutionTarget(ctx, &target); err != nil {
		return err
	}
	return store.CreateExecutionWorkspace(ctx, &workspace.ExecutionWorkspace{
		ID:       "native-ws-" + ownerID,
		TargetID: target.ID,
		OwnerID:  ownerID,
		Name:     "Встроенная область",
		Kind:     workspace.WorkspaceKindNative,
	})
}

// ---------------------------------------------------------------------------
// Интеграция с реестром узлов (Этап 3, §3.2)
// ---------------------------------------------------------------------------

// workstationTargetID — цель реестра, соответствующая desktop-узлу.
func workstationTargetID(nodeID string) string { return "ws-" + nodeID }

// workstationTargetName — имя машины в реестре: идентификатор узла (hostname
// клиента) и ОС (§3.4 «имя машины, тип ОС»).
func workstationTargetName(node desktopExecutionNode) string {
	// Отображаемое имя машины (hostname) — понятнее сырого id узла; при
	// его отсутствии — прежняя форма id/os.
	if name := strings.TrimSpace(node.Name); name != "" {
		if os := strings.TrimSpace(node.OS); os != "" {
			return name + "/" + os
		}
		return name
	}
	os := strings.TrimSpace(node.OS)
	if os == "" {
		return node.ID
	}
	return node.ID + "/" + os
}

// workstationExecutionTarget — workstation-цель desktop-узла (§3.2): машина
// пользователя попадает в реестр при регистрации узла, но полномочия при этом
// не выдаются — «Разрешить использование моего компьютера» включается правкой
// enabled цели, а операции разрешает только Mandate.
func workstationExecutionTarget(node desktopExecutionNode) workspace.ExecutionTarget {
	tools := node.AvailableTools
	if tools == nil {
		tools = []string{}
	}
	return workspace.ExecutionTarget{
		ID:           workstationTargetID(node.ID),
		OwnerID:      node.Owner,
		Name:         workstationTargetName(node),
		Type:         workspace.TargetTypeWorkstation,
		Adapter:      desktopTargetConnectorAdapter,
		TrustLevel:   workspace.TrustLevelStandard,
		Enabled:      true,
		Capabilities: tools,
		NodeID:       node.ID,
		HostUser:     node.HostUser,
		HostHome:     node.Home,
	}
}

// emitTargetEvent — событие жизненного цикла среды (§4.4) в поток ECP:
// registered/online/offline/degraded/disabled/revoked фиксируются по факту
// изменения реестра (§2.5 — наблюдение не выдумывает переходы).
func (d *desktopAPI) emitTargetEvent(ctx context.Context, eventType string, target workspace.ExecutionTarget, payload map[string]any) {
	emitExecutionEvent(ctx, d.events, execstream.TargetEvent(eventType, time.Now().UTC(), execstream.TargetContext{
		TargetID: target.ID,
		Adapter:  target.Adapter,
		Actor:    execstream.Actor{Type: "user", ID: target.OwnerID},
		User:     target.OwnerID,
	}, payload))
}

// syncWorkstationTarget перерегистрирует workstation-цель при (пере)регистрации
// узла. Переподключение — признак жизни машины, а НЕ разрешение: решения
// пользователя (доступность, отзыв) переживают перерегистрацию (§3.5).
// Отозванный узел не воссоздаёт среду — удалённая/отозванная машина не
// возвращается сама (возврат — явным действием, §3.2). Отсутствие поверхности
// реестра не мешает регистрации узла.
func (d *desktopAPI) syncWorkstationTarget(ctx context.Context, node desktopExecutionNode, nodeRevoked bool) {
	store, ok := d.targetStore()
	if !ok {
		return
	}
	if nodeRevoked {
		// Узел отозван пользователем: целевая запись не создаётся и не
		// обновляется (liveness самого узла уже зафиксирован вызывающей стороной).
		return
	}
	target := workstationExecutionTarget(node)
	created, err := store.SyncExecutionTargetLiveness(ctx, &target)
	if err != nil {
		d.log.Warn("desktop: workstation target sync failed", "node", node.ID, "err", err)
		return
	}
	// События — по фактическому состоянию записи (решения пользователя
	// сохранены: enabled/revoke могли быть иными, чем в шаблоне).
	if fresh, gErr := store.GetExecutionTarget(ctx, target.ID); gErr == nil {
		target = fresh
	}
	if created {
		d.emitTargetEvent(ctx, execstream.TypeTargetRegistered, target, map[string]any{"node_id": node.ID})
	}
	// Регистрация машины = среда онлайн (§4.4).
	d.emitTargetEvent(ctx, execstream.TypeTargetOnline, target, map[string]any{"node_id": node.ID})
	if status := strings.TrimSpace(node.SecurityStatus); status != "" && status != "ok" {
		d.emitTargetEvent(ctx, execstream.TypeTargetDegraded, target,
			map[string]any{"node_id": node.ID, "security_status": status})
	}
}

// revokeWorkstationTarget отзывает цель, связанную с узлом (§3.5). Отсутствие
// цели (узел зарегистрирован до появления реестра) — норма.
func (d *desktopAPI) revokeWorkstationTarget(ctx context.Context, nodeID string) {
	store, ok := d.targetStore()
	if !ok {
		return
	}
	targetID := workstationTargetID(nodeID)
	target, err := store.GetExecutionTarget(ctx, targetID)
	if errors.Is(err, workspace.ErrNotFound) {
		return
	}
	if err != nil {
		d.log.Warn("desktop: workstation target revoke failed", "node", nodeID, "err", err)
		return
	}
	if target.Revoked() {
		return // повторный отзыв идемпотентен — событий без перехода нет
	}
	if err := store.RevokeExecutionTarget(ctx, targetID); err != nil &&
		!errors.Is(err, workspace.ErrNotFound) {
		d.log.Warn("desktop: workstation target revoke failed", "node", nodeID, "err", err)
		return
	}
	// Отзыв узла: машина отключена и регистрация отозвана (§4.4).
	d.emitTargetEvent(ctx, execstream.TypeTargetOffline, target, map[string]any{"reason": "node_revoked"})
	d.emitTargetEvent(ctx, execstream.TypeTargetRevoked, target, map[string]any{"reason": "node_revoked"})
}

// revokeDeadSiblingNodes отзывает узлы владельца, не выходившие на связь
// дольше desktopNodeDeadAfter, — вместе со средой реестра и незавершёнными
// запросами (тот же путь, что явный DELETE /v1/desktop/nodes/{id}). Новому
// узлу это даёт чистый pickNode: мост «своей машины» выбирает самый свежий
// узел, и мёртвые идентичности больше не претендуют на роль «самого свежего»,
// когда живой узел на минуту отстал. Ошибки одного узла не останавливают
// остальные; это best-effort уборка, а не условие регистрации.
func (d *desktopAPI) revokeDeadSiblingNodes(ctx context.Context, node desktopExecutionNode, userID string) {
	nodes, err := d.desktopRuntime().ListExecutionNodes(ctx, userID)
	if err != nil {
		d.log.Warn("desktop: dead-node sweep listing failed", "owner", userID, "err", err)
		return
	}
	seen := map[string]bool{node.ID: true}
	now := time.Now().UTC()
	for _, old := range nodes {
		if seen[old.ID] || old.RevokedAt != nil || old.LastSeenAt == nil {
			seen[old.ID] = true
			continue
		}
		seen[old.ID] = true
		if now.Sub(*old.LastSeenAt) <= desktopNodeDeadAfter {
			continue
		}
		if err := d.desktopRuntime().RevokeExecutionNode(ctx, old.ID); err != nil {
			d.log.Warn("desktop: dead-node revoke failed", "node", old.ID, "err", err)
			continue
		}
		d.cancelNodeToolRequests(ctx, old.ID)
		d.revokeWorkstationTarget(ctx, old.ID)
		if err := d.store.RecordAccessAudit(ctx, userID, "execution_node.revoked",
			"execution_node", old.ID, map[string]any{"reason": "dead", "last_seen_at": old.LastSeenAt}); err != nil {
			d.log.Warn("desktop: dead-node audit failed", "node", old.ID, "err", err)
		}
		d.emitDesktopEvent(ctx, userID, "execution.node_revoked", old.ID, map[string]any{
			"node_id": old.ID, "reason": "dead", "last_seen_at": old.LastSeenAt,
		})
	}
}

// supersedeDuplicateWorkstations — дедупликация машин в реестре (§3.2):
// workstation-цель с тем же именем машины (имя/ОС), но другим узлом — та же
// машина под новой идентичностью (переустановка клиента, сброс installation
// identity). Пока старый узел протух (heartbeat старше desktopNodeStaleAfter),
// новая регистрация вытесняет его: узел отзывается, его дублирующая среда
// удаляется из реестра — одна машина занимает одну карточку. Решения
// пользователя переносятся на новую карточку (§3.5). Живой узел с тем же
// именем не трогаем: это может быть вторая машина с общим hostname.
func (d *desktopAPI) supersedeDuplicateWorkstations(ctx context.Context, node desktopExecutionNode, userID string) {
	store, ok := d.targetStore()
	if !ok {
		return
	}
	newTargetID := workstationTargetID(node.ID)
	name := workstationTargetName(node)
	// Владелец в обеих формах записи (id ↔ login): дубликаты, зарегистрированные
	// под другой формой идентичности, тоже вытесняются.
	seen := map[string]bool{}
	now := time.Now().UTC()
	for _, owner := range executionOwnerAliases(ctx, ownerResolverOf(d.store), userID) {
		targets, err := store.ListExecutionTargets(ctx, owner)
		if err != nil {
			d.log.Warn("desktop: dedupe listing failed", "owner", owner, "err", err)
			continue
		}
		for _, target := range targets {
			if seen[target.ID] {
				continue
			}
			seen[target.ID] = true
			if target.ID == newTargetID || target.Type != workspace.TargetTypeWorkstation ||
				target.Revoked() || target.NodeID == "" || target.NodeID == node.ID {
				continue
			}
			if target.Name != name {
				continue
			}
			old, err := d.desktopRuntime().GetExecutionNode(ctx, target.NodeID)
			if err != nil || old.RevokedAt != nil {
				continue
			}
			// Живой узел с тем же именем не вытесняем (вторая машина с общим
			// hostname) — только протухшие дубликаты старых идентичностей.
			if old.LastSeenAt != nil && now.Sub(*old.LastSeenAt) <= desktopNodeStaleAfter {
				continue
			}
			if err := d.desktopRuntime().RevokeExecutionNode(ctx, old.ID); err != nil {
				d.log.Warn("desktop: dedupe node revoke failed", "node", old.ID, "err", err)
				continue
			}
			d.cancelNodeToolRequests(ctx, old.ID)
			// Решения пользователя переживают вытеснение (§3.5): приостановленная
			// машина остаётся приостановленной и в новой карточке.
			carryPaused := !target.Enabled
			if err := store.RevokeExecutionTarget(ctx, target.ID); err != nil && !errors.Is(err, workspace.ErrNotFound) {
				d.log.Warn("desktop: dedupe target revoke failed", "target", target.ID, "err", err)
				continue
			}
			d.emitTargetEvent(ctx, execstream.TypeTargetOffline, target, map[string]any{"reason": "superseded", "superseded_by": node.ID})
			d.emitTargetEvent(ctx, execstream.TypeTargetRevoked, target, map[string]any{"reason": "superseded", "superseded_by": node.ID})
			if err := store.DeleteExecutionTarget(ctx, target.ID); err != nil && !errors.Is(err, workspace.ErrNotFound) {
				d.log.Warn("desktop: dedupe target delete failed", "target", target.ID, "err", err)
			}
			if carryPaused {
				if err := store.UpdateExecutionTarget(ctx, workspace.ExecutionTarget{ID: newTargetID, Enabled: false}); err != nil {
					d.log.Warn("desktop: dedupe pause carry failed", "target", newTargetID, "err", err)
				}
			}
			if err := d.store.RecordAccessAudit(ctx, userID, "execution_node.superseded", "execution_node", old.ID,
				map[string]any{"superseded_by": node.ID, "target_deleted": target.ID}); err != nil {
				d.log.Warn("desktop: dedupe audit failed", "err", err)
			}
			d.emitDesktopEvent(ctx, userID, "execution.node_superseded", old.ID, map[string]any{
				"node_id": old.ID, "superseded_by": node.ID,
			})
		}
	}
}

// ---------------------------------------------------------------------------
// HTTP-поверхность реестра
// ---------------------------------------------------------------------------

// ownedExecutionTarget читает среду и проверяет self-scope: чужая или
// неизвестная среда закрыта 404 (как у узлов).
func (d *desktopAPI) ownedExecutionTarget(w http.ResponseWriter, req *http.Request,
	store desktopTargetStore, id, userID string) (workspace.ExecutionTarget, bool) {
	target, err := store.GetExecutionTarget(req.Context(), id)
	if errors.Is(err, workspace.ErrNotFound) {
		writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown execution target"})
		return workspace.ExecutionTarget{}, false
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return workspace.ExecutionTarget{}, false
	}
	if !executionOwnerMatches(req.Context(), ownerResolverOf(d.store), userID, target.OwnerID) {
		writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown execution target"})
		return workspace.ExecutionTarget{}, false
	}
	return target, true
}

func (d *desktopAPI) registerDesktopRegistryRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// GET /v1/desktop/execution-targets — реестр сред пользователя (§3.1).
	// Пустой реестр лениво сидируется встроенной средой (Этап 3).
	mux.HandleFunc("GET /v1/desktop/execution-targets", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.targetStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("execution target registry unavailable"))
			return
		}
		// Владелец в двух формах записи (id ↔ login): машина, зарегистрированная
		// под статическим subject, видна и пользователю с тем же login.
		aliases := executionOwnerAliases(req.Context(), ownerResolverOf(d.store), userID)
		owners := map[string]bool{}
		for _, owner := range aliases {
			owners[owner] = true
		}
		targets := []workspace.ExecutionTarget{}
		if strings.TrimSpace(req.URL.Query().Get("scope")) == "shared" {
			// Общий реестр сред (web-desktop-parity-v2 §9.3 «Следующий этап»):
			// общие ресурсы — серверы/VM/контейнеры; персональные машины и
			// встроенная среда сюда не входят. Ленивый сид реестра не выполняется.
			items, err := store.ListAllExecutionTargets(req.Context())
			if err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			targets = sharedExecutionTargets(items, owners, candidateVisibleUnits(req))
		} else {
			if err := EnsureDefaultExecutionTargets(req.Context(), store, userID); err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			seen := map[string]bool{}
			for _, owner := range aliases {
				items, err := store.ListExecutionTargets(req.Context(), owner)
				if err != nil {
					writeError(w, http.StatusInternalServerError, err)
					return
				}
				for _, item := range items {
					if seen[item.ID] {
						continue
					}
					seen[item.ID] = true
					targets = append(targets, item)
				}
			}
		}
		rows := make([]desktopExecutionTarget, 0, len(targets))
		for _, target := range targets {
			view, _, err := d.desktopTargetView(req.Context(), store, target)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			rows = append(rows, view)
		}
		writeJSON(w, http.StatusOK, map[string]any{"targets": rows})
	})

	// POST /v1/desktop/execution-targets — регистрация среды (§3.1).
	mux.HandleFunc("POST /v1/desktop/execution-targets", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var body struct {
			Name         string   `json:"name"`
			Type         string   `json:"type"`
			Adapter      string   `json:"adapter"`
			TrustLevel   string   `json:"trust_level"`
			OrgUnitID    string   `json:"org_unit_id"`
			NodeID       string   `json:"node_id"`
			Capabilities []string `json:"capabilities"`
			// Settings — настройки подключения (§2.2 «настройки рабочей среды»):
			// для ssh-адаптера хранятся на автоматически создаваемой базовой
			// рабочей области. Секретов здесь нет (§9).
			Settings map[string]any `json:"settings"`
		}
		if !decodeDesktopBody(w, req, &body) {
			return
		}
		name := strings.TrimSpace(body.Name)
		if name == "" {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_name", Message: "name is required",
			})
			return
		}
		targetType := strings.TrimSpace(body.Type)
		switch targetType {
		case workspace.TargetTypeNative, workspace.TargetTypeWorkstation,
			workspace.TargetTypeServer, workspace.TargetTypeVM, workspace.TargetTypeContainer:
		default:
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_type", Message: "unknown execution target type: " + targetType,
			})
			return
		}
		trust := strings.TrimSpace(body.TrustLevel)
		switch trust {
		case "", workspace.TrustLevelTrusted, workspace.TrustLevelStandard, workspace.TrustLevelUntrusted:
		default:
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_trust_level", Message: "unknown trust level: " + trust,
			})
			return
		}
		adapter := strings.TrimSpace(body.Adapter)
		// Адаптер валидируется: неизвестное значение раньше сохранялось как есть
		// и делало среду неисполнимой — ни ssh, ни workstation-мост её не брали.
		if adapter != "" && !workspace.ValidExecutionAdapter(adapter) {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_adapter", Message: "unknown execution adapter: " + adapter,
			})
			return
		}
		// Секреты в настройках не хранятся (§9) — та же гвардия, что у рабочих
		// областей; проверки идут до валидации, чтобы ошибка называла причину.
		if key := secretSettingsKey(body.Settings); key != "" {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code:    "secret_in_settings",
				Message: "secret values belong to the Credential Broker, not to workspace settings (§9): " + key,
			})
			return
		}
		// Настройки подключения не отбрасываются молча: невалидные отклоняются
		// сразу, валидные попадают на базовую рабочую области среды (§2.2).
		if code, err := validateExecutionWorkspaceSettings(adapter, body.Settings); err != nil {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{Code: code, Message: err.Error()})
			return
		}
		store, ok := d.targetStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("execution target registry unavailable"))
			return
		}
		target := workspace.ExecutionTarget{
			ID:           desktopExecID("target-"),
			OwnerID:      userID,
			Name:         name,
			Type:         targetType,
			Adapter:      adapter,
			TrustLevel:   trust,
			OrgUnitID:    strings.TrimSpace(body.OrgUnitID),
			Enabled:      true,
			Capabilities: body.Capabilities,
			NodeID:       strings.TrimSpace(body.NodeID),
		}
		if err := store.CreateExecutionTarget(req.Context(), &target); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		// ssh-среда без рабочей области неисполнима: агенту для exec нужен
		// workspace_id. Настройки подключения (§2.2) живут на области.
		if adapter == workspace.AdapterSSH && len(body.Settings) > 0 {
			base := workspace.ExecutionWorkspace{
				ID:       desktopExecID("exws-"),
				TargetID: target.ID,
				OwnerID:  userID,
				Name:     "Основная",
				Kind:     workspace.WorkspaceKindDirectory,
				Settings: body.Settings,
			}
			if err := store.CreateExecutionWorkspace(req.Context(), &base); err != nil {
				d.log.Error("desktop: base workspace creation failed", "target", target.ID, "err", err)
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			if err := d.store.RecordAccessAudit(req.Context(), userID, "execution_workspace.created",
				"execution_workspace", base.ID,
				map[string]any{"target_id": target.ID, "name": base.Name, "kind": base.Kind, "base_for_target": true}); err != nil {
				d.log.Warn("desktop: workspace audit failed", "workspace", base.ID, "err", err)
			}
		}
		if err := d.store.RecordAccessAudit(req.Context(), userID, "execution_target.created",
			"execution_target", target.ID,
			map[string]any{"name": target.Name, "type": target.Type, "trust_level": target.TrustLevel}); err != nil {
			d.log.Warn("desktop: target audit failed", "target", target.ID, "err", err)
		}
		d.emitTargetEvent(req.Context(), execstream.TypeTargetRegistered, target,
			map[string]any{"name": target.Name, "type": target.Type, "trust_level": target.TrustLevel})
		view, _, err := d.desktopTargetView(req.Context(), store, target)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"target": view})
	})

	// GET /v1/desktop/execution-targets/{id} — карточка среды (§3.4):
	// рабочие области, активные сессии узла и время последней активности.
	// Секреты и чувствительные параметры подключения не отображаются.
	mux.HandleFunc("GET /v1/desktop/execution-targets/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.targetStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("execution target registry unavailable"))
			return
		}
		target, ok := d.ownedExecutionTarget(w, req, store, req.PathValue("id"), userID)
		if !ok {
			return
		}
		view, workspaces, err := d.desktopTargetView(req.Context(), store, target)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		response := map[string]any{
			"target":          view,
			"workspaces":      workspaces,
			"active_sessions": 0,
		}
		if target.NodeID != "" {
			open, err := d.desktopRuntime().ListToolRequests(req.Context(),
				workspace.DesktopToolRequestFilter{NodeID: target.NodeID, Open: true})
			if err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			response["active_sessions"] = len(open)
			if node, err := d.desktopRuntime().GetExecutionNode(req.Context(), target.NodeID); err == nil {
				response["last_seen_at"] = node.LastSeenAt
			}
		}
		writeJSON(w, http.StatusOK, response)
	})

	// PATCH /v1/desktop/execution-targets/{id} — имя, уровень доверия и
	// доступность (§3.5 «временно приостановить»): availability "paused"/
	// "enabled" — тот же флаг, что и enabled.
	mux.HandleFunc("PATCH /v1/desktop/execution-targets/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.targetStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("execution target registry unavailable"))
			return
		}
		target, ok := d.ownedExecutionTarget(w, req, store, req.PathValue("id"), userID)
		if !ok {
			return
		}
		var body struct {
			Name         *string `json:"name"`
			TrustLevel   *string `json:"trust_level"`
			Enabled      *bool   `json:"enabled"`
			Availability *string `json:"availability"`
		}
		if !decodeDesktopBody(w, req, &body) {
			return
		}
		// Отозванная среда не правится (§3.5), кроме явного возврата в строй:
		// availability=enabled / enabled=true снимают отзыв и включают среду.
		reinstate := (body.Availability != nil && strings.TrimSpace(*body.Availability) == "enabled") ||
			(body.Enabled != nil && *body.Enabled)
		if target.Revoked() {
			if !reinstate {
				writeError(w, http.StatusConflict, &desktopAPIError{
					Code: "target_revoked", Message: "registration is revoked — reinstate with availability=enabled",
				})
				return
			}
			if err := store.ReinstateExecutionTarget(req.Context(), target.ID); err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			// Возврат в строй возвращает и узел машины (§3.2/§3.5).
			if target.NodeID != "" {
				if err := d.desktopRuntime().ReinstateExecutionNode(req.Context(), target.NodeID); err != nil &&
					!errors.Is(err, workspace.ErrNotFound) {
					d.log.Warn("desktop: node reinstate failed", "node", target.NodeID, "err", err)
				}
			}
			if err := d.store.RecordAccessAudit(req.Context(), userID, "execution_target.reinstated",
				"execution_target", target.ID, nil); err != nil {
				d.log.Warn("desktop: target audit failed", "target", target.ID, "err", err)
			}
			d.emitTargetEvent(req.Context(), execstream.TypeTargetOnline, target, map[string]any{"reason": "reinstated"})
			fresh, gErr := store.GetExecutionTarget(req.Context(), target.ID)
			if gErr != nil {
				writeError(w, http.StatusInternalServerError, gErr)
				return
			}
			view, _, vErr := d.desktopTargetView(req.Context(), store, fresh)
			if vErr != nil {
				writeError(w, http.StatusInternalServerError, vErr)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"target": view})
			return
		}
		update := workspace.ExecutionTarget{ID: target.ID, Enabled: target.Enabled}
		if body.Name != nil {
			name := strings.TrimSpace(*body.Name)
			if name == "" {
				writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
					Code: "invalid_name", Message: "name must not be empty",
				})
				return
			}
			update.Name = name
		}
		if body.TrustLevel != nil {
			trust := strings.TrimSpace(*body.TrustLevel)
			switch trust {
			case workspace.TrustLevelTrusted, workspace.TrustLevelStandard, workspace.TrustLevelUntrusted:
			default:
				writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
					Code: "invalid_trust_level", Message: "unknown trust level: " + trust,
				})
				return
			}
			update.TrustLevel = trust
		}
		availability := ""
		if body.Availability != nil {
			availability = strings.TrimSpace(*body.Availability)
			switch availability {
			case "paused", "enabled":
			default:
				writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
					Code:    "invalid_availability",
					Message: `availability must be "paused" or "enabled"`,
				})
				return
			}
		}
		if body.Enabled != nil {
			update.Enabled = *body.Enabled
		}
		if availability != "" {
			paused := availability == "paused"
			if body.Enabled != nil && update.Enabled == paused {
				writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
					Code: "conflicting_availability", Message: "enabled and availability disagree",
				})
				return
			}
			update.Enabled = !paused
		}
		if err := store.UpdateExecutionTarget(req.Context(), update); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown execution target"})
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if err := d.store.RecordAccessAudit(req.Context(), userID, "execution_target.updated",
			"execution_target", target.ID,
			map[string]any{"name": update.Name, "enabled": update.Enabled, "trust_level": update.TrustLevel}); err != nil {
			d.log.Warn("desktop: target audit failed", "target", target.ID, "err", err)
		}
		// Переход доступности — событие потока (§4.4): приостановка → disabled,
		// включение → online; правка имени/доверия переходом не является.
		if update.Enabled != target.Enabled {
			if update.Enabled {
				d.emitTargetEvent(req.Context(), execstream.TypeTargetOnline, target, map[string]any{"reason": "enabled"})
			} else {
				d.emitTargetEvent(req.Context(), execstream.TypeTargetDisabled, target, map[string]any{"reason": "paused"})
			}
		}
		updated, err := store.GetExecutionTarget(req.Context(), target.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		view, _, err := d.desktopTargetView(req.Context(), store, updated)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"target": view})
	})

	// DELETE /v1/desktop/execution-targets/{id} — отзыв регистрации (§3.5):
	// новые сессии невозможны, незавершённые запросы workstation-узла
	// отменяются (§17.2). Повторный отзыв идемпотентен.
	mux.HandleFunc("DELETE /v1/desktop/execution-targets/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.targetStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("execution target registry unavailable"))
			return
		}
		target, ok := d.ownedExecutionTarget(w, req, store, req.PathValue("id"), userID)
		if !ok {
			return
		}
		if !target.Revoked() {
			if err := store.RevokeExecutionTarget(req.Context(), target.ID); err != nil &&
				!errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			if target.Type == workspace.TargetTypeWorkstation && target.NodeID != "" {
				d.cancelNodeToolRequests(req.Context(), target.NodeID)
			}
			if err := d.store.RecordAccessAudit(req.Context(), userID, "execution_target.revoked",
				"execution_target", target.ID, nil); err != nil {
				d.log.Warn("desktop: target audit failed", "target", target.ID, "err", err)
			}
			d.emitTargetEvent(req.Context(), execstream.TypeTargetRevoked, target, map[string]any{"reason": "revoked_by_user"})
		}
		revoked, err := store.GetExecutionTarget(req.Context(), target.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		view, _, err := d.desktopTargetView(req.Context(), store, revoked)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"target": view})
	})

	// DELETE /v1/desktop/execution-targets/{id}/permanent — безвозвратное
	// удаление записи реестра (только для отозванных сред: активную сначала
	// отзывают). Рабочие области удаляются каскадно; история мандатов и
	// событий сохраняется как аудиторский след.
	mux.HandleFunc("DELETE /v1/desktop/execution-targets/{id}/permanent", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.targetStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("execution target registry unavailable"))
			return
		}
		target, ok := d.ownedExecutionTarget(w, req, store, req.PathValue("id"), userID)
		if !ok {
			return
		}
		if !target.Revoked() {
			writeError(w, http.StatusConflict, &desktopAPIError{
				Code: "not_revoked", Message: "only a revoked target can be deleted: revoke the registration first",
			})
			return
		}
		if err := store.DeleteExecutionTarget(req.Context(), target.ID); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, workspace.ErrNotFound)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		// Удалённая машина не возвращается сама: узел помечается отозванным,
		// перерегистрация не воссоздаёт среду (§3.5); возврат — явным
		// действием (availability=enabled, тумблер «Моя рабочая станция»).
		if target.Type == workspace.TargetTypeWorkstation && target.NodeID != "" {
			if err := d.desktopRuntime().RevokeExecutionNode(req.Context(), target.NodeID); err != nil &&
				!errors.Is(err, workspace.ErrNotFound) {
				d.log.Warn("desktop: node revoke on target delete failed", "node", target.NodeID, "err", err)
			}
			d.cancelNodeToolRequests(req.Context(), target.NodeID)
		}
		if err := d.store.RecordAccessAudit(req.Context(), userID, "execution_target.deleted",
			"execution_target", target.ID, map[string]any{"name": target.Name, "node_id": target.NodeID}); err != nil {
			d.log.Warn("desktop: target delete audit failed", "target", target.ID, "err", err)
		}
		d.emitTargetEvent(req.Context(), execstream.TypeTargetDeleted, target, map[string]any{"reason": "deleted_by_user"})
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": target.ID})
	})

	// POST /v1/desktop/ssh/host-key — отпечаток host key SSH-сервера (§15.1):
	// проба рукопожатия без аутентификации. Пиннинг остаётся обязательным —
	// кнопка лишь помогает получить значение до создания рабочей области.
	mux.HandleFunc("POST /v1/desktop/ssh/host-key", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleOperator) {
			return
		}
		if _, ok := d.user(req); !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var body struct {
			Host string `json:"host"`
			Port int    `json:"port"`
		}
		if !decodeDesktopBody(w, req, &body) {
			return
		}
		host := strings.TrimSpace(body.Host)
		if host == "" {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_host", Message: "host is required",
			})
			return
		}
		port := body.Port
		if port <= 0 {
			port = 22
		}
		fingerprint, err := execadapter.ProbeHostKey(req.Context(), host, port)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "host_key_probe_failed", Message: err.Error(),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"fingerprint": fingerprint})
	})

	// GET /v1/desktop/execution-targets/{id}/workspaces — рабочие области
	// среды (§2.2): путь к области не расширяет доступ за пределы Mandate.
	mux.HandleFunc("GET /v1/desktop/execution-targets/{id}/workspaces", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.targetStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("execution target registry unavailable"))
			return
		}
		target, ok := d.ownedExecutionTarget(w, req, store, req.PathValue("id"), userID)
		if !ok {
			return
		}
		workspaces, err := store.ListExecutionWorkspaces(req.Context(), target.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"workspaces": desktopExecutionWorkspacesFrom(workspaces)})
	})

	// POST /v1/desktop/execution-targets/{id}/workspaces — регистрация
	// рабочей области внутри среды.
	mux.HandleFunc("POST /v1/desktop/execution-targets/{id}/workspaces", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.targetStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("execution target registry unavailable"))
			return
		}
		target, ok := d.ownedExecutionTarget(w, req, store, req.PathValue("id"), userID)
		if !ok {
			return
		}
		var body struct {
			Name      string `json:"name"`
			Kind      string `json:"kind"`
			RootPath  string `json:"root_path"`
			ProjectID string `json:"project_id"`
			// Settings — настройки рабочей области (SSH: host/port/user,
			// credential_ref, host_key_fingerprint; §4.3). Секретов здесь нет.
			Settings map[string]any `json:"settings"`
		}
		if !decodeDesktopBody(w, req, &body) {
			return
		}
		// Секреты не хранятся в настройках (§9): значения живут в зашифрованном
		// хранилище и резолвятся Credential Broker'ом, в настройках — только
		// ссылки (credential_ref) и пиннинг ключа.
		if key := secretSettingsKey(body.Settings); key != "" {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code:    "secret_in_settings",
				Message: "secret values belong to the Credential Broker, not to workspace settings (§9): " + key,
			})
			return
		}
		if code, err := validateExecutionWorkspaceSettings(target.Adapter, body.Settings); err != nil {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{Code: code, Message: err.Error()})
			return
		}
		name := strings.TrimSpace(body.Name)
		if name == "" {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_name", Message: "name is required",
			})
			return
		}
		kind := strings.TrimSpace(body.Kind)
		switch kind {
		case workspace.WorkspaceKindRepository, workspace.WorkspaceKindDirectory,
			workspace.WorkspaceKindProject, workspace.WorkspaceKindNative:
		default:
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_kind", Message: "unknown execution workspace kind: " + kind,
			})
			return
		}
		work := workspace.ExecutionWorkspace{
			ID:        desktopExecID("exws-"),
			TargetID:  target.ID,
			OwnerID:   userID,
			Name:      name,
			Kind:      kind,
			RootPath:  strings.TrimSpace(body.RootPath),
			ProjectID: strings.TrimSpace(body.ProjectID),
			Settings:  body.Settings,
		}
		if err := store.CreateExecutionWorkspace(req.Context(), &work); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if err := d.store.RecordAccessAudit(req.Context(), userID, "execution_workspace.created",
			"execution_workspace", work.ID,
			map[string]any{"target_id": work.TargetID, "name": work.Name, "kind": work.Kind}); err != nil {
			d.log.Warn("desktop: workspace audit failed", "workspace", work.ID, "err", err)
		}
		writeJSON(w, http.StatusCreated, map[string]any{"workspace": desktopExecutionWorkspaceFrom(work)})
	})

	// DELETE /v1/desktop/execution-workspaces/{id} — удаление рабочей области.
	// Мандаты с её ссылкой остаются: их проверка по несуществующей области
	// даёт отказ (§8.2).
	mux.HandleFunc("DELETE /v1/desktop/execution-workspaces/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.targetStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("execution target registry unavailable"))
			return
		}
		work, err := store.GetExecutionWorkspace(req.Context(), req.PathValue("id"))
		if errors.Is(err, workspace.ErrNotFound) {
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown execution workspace"})
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if work.OwnerID != userID {
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown execution workspace"})
			return
		}
		if err := store.DeleteExecutionWorkspace(req.Context(), work.ID); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if err := d.store.RecordAccessAudit(req.Context(), userID, "execution_workspace.deleted",
			"execution_workspace", work.ID, map[string]any{"target_id": work.TargetID}); err != nil {
			d.log.Warn("desktop: workspace audit failed", "workspace", work.ID, "err", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"workspace": desktopExecutionWorkspaceFrom(work)})
	})

	// PATCH /v1/desktop/execution-workspaces/{id} — правка рабочей области
	// (§2.2): имя/вид/корневой путь и настройки подключения («конфигурация
	// доступа»). Настройки без ключа settings не трогаются; секретов в них
	// нет (§9) — только ссылки credential_ref и пиннинг ключа.
	mux.HandleFunc("PATCH /v1/desktop/execution-workspaces/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.targetStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("execution target registry unavailable"))
			return
		}
		work, err := store.GetExecutionWorkspace(req.Context(), req.PathValue("id"))
		if errors.Is(err, workspace.ErrNotFound) {
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown execution workspace"})
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if work.OwnerID != "" && !executionOwnerMatches(req.Context(), ownerResolverOf(d.store), userID, work.OwnerID) {
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown execution workspace"})
			return
		}
		var body struct {
			Name     string `json:"name"`
			Kind     string `json:"kind"`
			RootPath string `json:"root_path"`
			// Settings — новые настройки подключения; без ключа — не меняются.
			Settings *map[string]any `json:"settings"`
		}
		if !decodeDesktopBody(w, req, &body) {
			return
		}
		updated := work
		if name := strings.TrimSpace(body.Name); name != "" {
			updated.Name = name
		}
		if kind := strings.TrimSpace(body.Kind); kind != "" {
			updated.Kind = kind
		}
		updated.RootPath = strings.TrimSpace(body.RootPath)
		if body.Settings != nil {
			if key := secretSettingsKey(*body.Settings); key != "" {
				writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
					Code:    "secret_in_settings",
					Message: "secret values belong to the Credential Broker, not to workspace settings (§9): " + key,
				})
				return
			}
			adapter := ""
			if target, tErr := store.GetExecutionTarget(req.Context(), work.TargetID); tErr == nil {
				adapter = target.Adapter
			}
			if code, vErr := validateExecutionWorkspaceSettings(adapter, *body.Settings); vErr != nil {
				writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{Code: code, Message: vErr.Error()})
				return
			}
			updated.Settings = *body.Settings
		}
		if err := store.UpdateExecutionWorkspace(req.Context(), updated); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown execution workspace"})
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if err := d.store.RecordAccessAudit(req.Context(), userID, "execution_workspace.updated",
			"execution_workspace", work.ID, map[string]any{"target_id": work.TargetID, "name": updated.Name}); err != nil {
			d.log.Warn("desktop: workspace audit failed", "workspace", work.ID, "err", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"workspace": desktopExecutionWorkspaceFrom(updated)})
	})
}
