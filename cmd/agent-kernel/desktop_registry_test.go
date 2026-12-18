package main

// Тесты Execution Target Registry API (docs/unified-execution-enviroment.md
// §3, §14.1) и интеграции регистрации рабочих станций (Этап 3, §3.2).
// Harness — образец desktop_dialogs_test.go/desktop_fakes_test.go: in-memory
// desktopTestStore, реальный RBAC gate и httptest. Методы реестра добавлены
// к desktopTestStore здесь (файлы фейков не редактируются): поля чужого типа
// к чужому типу не добавить, методы — можно, поэтому состояние реестра живёт
// снаружи и изолировано по экземпляру store.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// Методы desktopTestStore: Execution Target Registry (desktopTargetStore)
// ---------------------------------------------------------------------------

// desktopTestTargets — состояние реестра одного экземпляра desktopTestStore.
type desktopTestTargets struct {
	mu         sync.Mutex
	targets    map[string]*workspace.ExecutionTarget
	workspaces map[string]*workspace.ExecutionWorkspace
}

var desktopTestRegistries = struct {
	sync.Mutex
	byStore map[*desktopTestStore]*desktopTestTargets
}{byStore: map[*desktopTestStore]*desktopTestTargets{}}

func desktopTestTargetsOf(s *desktopTestStore) *desktopTestTargets {
	desktopTestRegistries.Lock()
	defer desktopTestRegistries.Unlock()
	state, ok := desktopTestRegistries.byStore[s]
	if !ok {
		state = &desktopTestTargets{
			targets:    map[string]*workspace.ExecutionTarget{},
			workspaces: map[string]*workspace.ExecutionWorkspace{},
		}
		desktopTestRegistries.byStore[s] = state
	}
	return state
}

var _ desktopTargetStore = (*desktopTestStore)(nil)

// desktopTestTargetDefaults повторяет нормализацию и валидацию
// workspace.Store.CreateExecutionTarget.
func desktopTestTargetDefaults(t *workspace.ExecutionTarget) error {
	if t.ID == "" || t.OwnerID == "" || t.Name == "" || t.Type == "" {
		return errors.New("id, owner_id, name and type are required")
	}
	switch t.Type {
	case workspace.TargetTypeNative, workspace.TargetTypeWorkstation,
		workspace.TargetTypeServer, workspace.TargetTypeVM, workspace.TargetTypeContainer:
	default:
		return fmt.Errorf("unknown execution target type: %s", t.Type)
	}
	if t.Adapter == "" {
		t.Adapter = "native"
	}
	if t.TrustLevel == "" {
		t.TrustLevel = workspace.TrustLevelStandard
	}
	if t.Capabilities == nil {
		t.Capabilities = []string{}
	}
	return nil
}

func (s *desktopTestStore) CreateExecutionTarget(_ context.Context, t *workspace.ExecutionTarget) error {
	if err := desktopTestTargetDefaults(t); err != nil {
		return err
	}
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	if _, exists := state.targets[t.ID]; exists {
		return nil // ON CONFLICT DO NOTHING
	}
	now := time.Now().UTC()
	t.RegisteredAt, t.UpdatedAt = now, now
	clone := *t
	state.targets[t.ID] = &clone
	return nil
}

func (s *desktopTestStore) UpsertExecutionTarget(_ context.Context, t *workspace.ExecutionTarget) error {
	if err := desktopTestTargetDefaults(t); err != nil {
		return err
	}
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	now := time.Now().UTC()
	t.RegisteredAt, t.UpdatedAt = now, now
	t.RevokedAt = nil
	clone := *t
	if existing, ok := state.targets[t.ID]; ok {
		// Перерегистрация не меняет доверие и орг-единицу (семантика SQL).
		clone.TrustLevel = existing.TrustLevel
		clone.OrgUnitID = existing.OrgUnitID
	}
	state.targets[t.ID] = &clone
	return nil
}

// SyncExecutionTargetLiveness — liveness-синхронизация (зеркало SQL): имя/
// возможности/узел обновляются, enabled и отзыв пользователя сохраняются;
// created=true — запись создана (первая регистрация машины).
func (s *desktopTestStore) SyncExecutionTargetLiveness(_ context.Context, t *workspace.ExecutionTarget) (bool, error) {
	if err := desktopTestTargetDefaults(t); err != nil {
		return false, err
	}
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	if existing, ok := state.targets[t.ID]; ok {
		existing.Name = t.Name
		existing.Capabilities = t.Capabilities
		existing.NodeID = t.NodeID
		existing.UpdatedAt = time.Now().UTC()
		return false, nil
	}
	now := time.Now().UTC()
	t.RegisteredAt, t.UpdatedAt = now, now
	t.RevokedAt = nil
	clone := *t
	state.targets[t.ID] = &clone
	return true, nil
}

// ReinstateExecutionTarget — явный возврат в строй (§3.5).
func (s *desktopTestStore) ReinstateExecutionTarget(_ context.Context, id string) error {
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	target, ok := state.targets[id]
	if !ok {
		return workspace.ErrNotFound
	}
	target.Enabled = true
	target.RevokedAt = nil
	return nil
}

func (s *desktopTestStore) GetExecutionTarget(_ context.Context, id string) (workspace.ExecutionTarget, error) {
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	target, ok := state.targets[id]
	if !ok {
		return workspace.ExecutionTarget{}, workspace.ErrNotFound
	}
	return *target, nil
}

func (s *desktopTestStore) ListExecutionTargets(_ context.Context, ownerID string) ([]workspace.ExecutionTarget, error) {
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	out := []workspace.ExecutionTarget{}
	for _, target := range state.targets {
		if target.OwnerID == ownerID {
			out = append(out, *target)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RegisteredAt.Equal(out[j].RegisteredAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].RegisteredAt.After(out[j].RegisteredAt) // registered_at DESC
	})
	return out, nil
}

func (s *desktopTestStore) ListAllExecutionTargets(_ context.Context) ([]workspace.ExecutionTarget, error) {
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	out := []workspace.ExecutionTarget{}
	for _, target := range state.targets {
		out = append(out, *target)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RegisteredAt.Equal(out[j].RegisteredAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].RegisteredAt.After(out[j].RegisteredAt) // registered_at DESC
	})
	return out, nil
}

func (s *desktopTestStore) UpdateExecutionTarget(_ context.Context, t workspace.ExecutionTarget) error {
	if t.ID == "" {
		return errors.New("id is required")
	}
	if t.TrustLevel != "" {
		switch t.TrustLevel {
		case workspace.TrustLevelTrusted, workspace.TrustLevelStandard, workspace.TrustLevelUntrusted:
		default:
			return fmt.Errorf("unknown trust level: %s", t.TrustLevel)
		}
	}
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	target, ok := state.targets[t.ID]
	if !ok {
		return workspace.ErrNotFound
	}
	if t.Name != "" {
		target.Name = t.Name
	}
	target.Enabled = t.Enabled
	if t.TrustLevel != "" {
		target.TrustLevel = t.TrustLevel
	}
	target.UpdatedAt = time.Now().UTC()
	return nil
}

func (s *desktopTestStore) RevokeExecutionTarget(_ context.Context, id string) error {
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	target, ok := state.targets[id]
	if !ok || target.RevokedAt != nil {
		return workspace.ErrNotFound
	}
	now := time.Now().UTC()
	target.Enabled = false
	target.RevokedAt = &now
	target.UpdatedAt = now
	return nil
}

// DeleteExecutionTarget — hard-delete только отозванных (§3.5), рабочие
// области каскадно — как FK ON DELETE CASCADE в реальном хранилище.
func (s *desktopTestStore) DeleteExecutionTarget(_ context.Context, id string) error {
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	target, ok := state.targets[id]
	if !ok || target.RevokedAt == nil {
		return workspace.ErrNotFound
	}
	delete(state.targets, id)
	for wsID, ws := range state.workspaces {
		if ws.TargetID == id {
			delete(state.workspaces, wsID)
		}
	}
	return nil
}

func (s *desktopTestStore) CreateExecutionWorkspace(_ context.Context, w *workspace.ExecutionWorkspace) error {
	if w.ID == "" || w.TargetID == "" || w.OwnerID == "" || w.Name == "" || w.Kind == "" {
		return errors.New("id, target_id, owner_id, name and kind are required")
	}
	switch w.Kind {
	case workspace.WorkspaceKindRepository, workspace.WorkspaceKindDirectory,
		workspace.WorkspaceKindProject, workspace.WorkspaceKindNative:
	default:
		return fmt.Errorf("unknown execution workspace kind: %s", w.Kind)
	}
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	if _, exists := state.workspaces[w.ID]; exists {
		return nil // ON CONFLICT DO NOTHING
	}
	now := time.Now().UTC()
	w.CreatedAt, w.UpdatedAt = now, now
	clone := *w
	state.workspaces[w.ID] = &clone
	return nil
}

func (s *desktopTestStore) GetExecutionWorkspace(_ context.Context, id string) (workspace.ExecutionWorkspace, error) {
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	work, ok := state.workspaces[id]
	if !ok {
		return workspace.ExecutionWorkspace{}, workspace.ErrNotFound
	}
	return *work, nil
}

func (s *desktopTestStore) ListExecutionWorkspaces(_ context.Context, targetID string) ([]workspace.ExecutionWorkspace, error) {
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	out := []workspace.ExecutionWorkspace{}
	for _, work := range state.workspaces {
		if work.TargetID == targetID {
			out = append(out, *work)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

func (s *desktopTestStore) DeleteExecutionWorkspace(_ context.Context, id string) error {
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	if _, ok := state.workspaces[id]; !ok {
		return workspace.ErrNotFound
	}
	delete(state.workspaces, id)
	return nil
}

func (s *desktopTestStore) UpdateExecutionWorkspace(_ context.Context, w workspace.ExecutionWorkspace) error {
	state := desktopTestTargetsOf(s)
	state.mu.Lock()
	defer state.mu.Unlock()
	existing, ok := state.workspaces[w.ID]
	if !ok {
		return workspace.ErrNotFound
	}
	updated := w
	updated.CreatedAt = existing.CreatedAt
	updated.UpdatedAt = time.Now().UTC()
	state.workspaces[w.ID] = &updated
	return nil
}

// desktopRegistryAuditActions — действия аудита, записанные фейком.
func desktopRegistryAuditActions(store *desktopTestStore) []string {
	store.mu.Lock()
	defer store.mu.Unlock()
	out := make([]string, 0, len(store.audits))
	for _, audit := range store.audits {
		out = append(out, audit.action)
	}
	return out
}

// ---------------------------------------------------------------------------
// Harness и декодирование ответов
// ---------------------------------------------------------------------------

// newDesktopRegistryTestServer — сервер реестра: узлы + Execution Target
// Registry (образец newDesktopConvTestServer).
func newDesktopRegistryTestServer(t *testing.T, store *desktopTestStore) *desktopTestServer {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nalicetoken:alice:operator:*\nbobtoken:bob:writer:*")
	require.NoError(t, err)
	outbox := &desktopTestOutbox{}
	d := &desktopAPI{
		store:  store,
		events: outbox,
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	d.nodes.init()
	mux := http.NewServeMux()
	d.registerDesktopNodeRoutes(mux, gate)
	d.registerDesktopRegistryRoutes(mux, gate)
	result := &desktopTestServer{
		Server: httptest.NewServer(gate.Authenticate(mux)),
		api:    d,
		outbox: outbox,
	}
	t.Cleanup(result.Close)
	return result
}

func desktopRegistryDecodeTarget(t *testing.T, body string) desktopExecutionTarget {
	t.Helper()
	var payload struct {
		Target desktopExecutionTarget `json:"target"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload), body)
	return payload.Target
}

func desktopRegistryDecodeTargets(t *testing.T, body string) []desktopExecutionTarget {
	t.Helper()
	var payload struct {
		Targets []desktopExecutionTarget `json:"targets"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload), body)
	return payload.Targets
}

func desktopRegistryDecodeWorkspace(t *testing.T, body string) desktopExecutionWorkspace {
	t.Helper()
	var payload struct {
		Workspace desktopExecutionWorkspace `json:"workspace"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload), body)
	return payload.Workspace
}

type desktopRegistryCard struct {
	Target         desktopExecutionTarget      `json:"target"`
	Workspaces     []desktopExecutionWorkspace `json:"workspaces"`
	ActiveSessions int                         `json:"active_sessions"`
	LastSeenAt     *time.Time                  `json:"last_seen_at"`
}

func desktopRegistryDecodeCard(t *testing.T, body string) desktopRegistryCard {
	t.Helper()
	var card desktopRegistryCard
	require.NoError(t, json.Unmarshal([]byte(body), &card), body)
	return card
}

// ---------------------------------------------------------------------------
// Тесты: авто-сид, жизненный цикл среды, self-scope, рабочие области
// ---------------------------------------------------------------------------

func TestDesktopExecutionTargetsAutoSeedNative(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopRegistryTestServer(t, store)

	// Пустой реестр сидируется встроенной средой с базовой рабочей областью.
	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets")
	require.Equal(t, 200, status, body)
	targets := desktopRegistryDecodeTargets(t, body)
	require.Len(t, targets, 1)
	target := targets[0]
	require.Equal(t, "native-alice", target.ID)
	require.Equal(t, "native", target.Type)
	require.Equal(t, "native", target.Adapter)
	require.Equal(t, "Встроенная среда", target.Name)
	require.True(t, target.Enabled)
	require.Equal(t, "online", target.ConnectionState)
	require.Equal(t, 1, target.WorkspacesCount)

	// Идемпотентно: повторный список не плодит среды.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets")
	require.Equal(t, 200, status, body)
	require.Len(t, desktopRegistryDecodeTargets(t, body), 1)

	// Базовая рабочая область встроенной среды.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/native-alice/workspaces")
	require.Equal(t, 200, status, body)
	var workspaces struct {
		Workspaces []desktopExecutionWorkspace `json:"workspaces"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &workspaces))
	require.Len(t, workspaces.Workspaces, 1)
	require.Equal(t, "native-ws-alice", workspaces.Workspaces[0].ID)
	require.Equal(t, workspace.WorkspaceKindNative, workspaces.Workspaces[0].Kind)

	// Авто-сид не выдаёт полномочий: мандатов у среды нет (§3.2).
	require.NotContains(t, body, "mandate")
}

func TestDesktopExecutionTargetCreateUpdateRevoke(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopRegistryTestServer(t, store)

	// Валидация типа и доверия — 422 до записи.
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"Ферма","type":"cluster"}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "invalid_type")

	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"Ферма","type":"server","trust_level":"paranoid"}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "invalid_trust_level")

	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"","type":"server"}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "invalid_name")

	// Создание: владелец = вызывающий, среда сразу доступна.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"Ферма","type":"server","adapter":"ssh","trust_level":"trusted","capabilities":["docker"]}`)
	require.Equal(t, 201, status, body)
	target := desktopRegistryDecodeTarget(t, body)
	require.Equal(t, "alice", target.OwnerID)
	require.Equal(t, "server", target.Type)
	require.Equal(t, "ssh", target.Adapter)
	require.Equal(t, workspace.TrustLevelTrusted, target.TrustLevel)
	require.Equal(t, []string{"docker"}, target.Capabilities)
	require.True(t, target.Enabled)
	require.Equal(t, "online", target.ConnectionState)
	require.Empty(t, target.NodeID)

	// Правка: имя и уровень доверия (§3.1).
	status, body = desktopPatch(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID,
		`{"name":"Ферма-2","trust_level":"standard"}`)
	require.Equal(t, 200, status, body)
	updated := desktopRegistryDecodeTarget(t, body)
	require.Equal(t, "Ферма-2", updated.Name)
	require.Equal(t, workspace.TrustLevelStandard, updated.TrustLevel)

	// Доступность (§3.5): availability — тот же флаг, что и enabled.
	status, body = desktopPatch(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID,
		`{"availability":"paused"}`)
	require.Equal(t, 200, status, body)
	updated = desktopRegistryDecodeTarget(t, body)
	require.False(t, updated.Enabled)
	require.Equal(t, desktopTargetStateDisabled, updated.ConnectionState)

	status, body = desktopPatch(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID,
		`{"availability":"enabled"}`)
	require.Equal(t, 200, status, body)
	updated = desktopRegistryDecodeTarget(t, body)
	require.True(t, updated.Enabled)
	require.Equal(t, desktopTargetStateOnline, updated.ConnectionState)

	// Расхождение enabled/availability — ошибка ввода.
	status, body = desktopPatch(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID,
		`{"enabled":true,"availability":"paused"}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "conflicting_availability")

	status, body = desktopPatch(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID,
		`{"availability":"sometimes"}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "invalid_availability")

	// Аудит создания и правки зафиксирован.
	actions := desktopRegistryAuditActions(store)
	require.Contains(t, actions, "execution_target.created")
	require.Contains(t, actions, "execution_target.updated")

	// Отзыв регистрации (§3.5): среда revoked, повторный DELETE идемпотентен.
	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID)
	require.Equal(t, 200, status, body)
	revoked := desktopRegistryDecodeTarget(t, body)
	require.False(t, revoked.Enabled)
	require.NotNil(t, revoked.RevokedAt)
	require.Equal(t, desktopTargetStateRevoked, revoked.ConnectionState)

	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID)
	require.Equal(t, 200, status, body)
	require.Equal(t, desktopTargetStateRevoked, desktopRegistryDecodeTarget(t, body).ConnectionState)
	require.Contains(t, desktopRegistryAuditActions(store), "execution_target.revoked")

	// Отозванная среда не правится (409).
	status, _ = desktopPatch(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID,
		`{"name":"Поздно"}`)
	require.Equal(t, 409, status)
}

// TestDesktopExecutionTargetPermanentDelete — §3.5: безвозвратное удаление
// доступно ТОЛЬКО для отозванных сред (активную сначала отзывают); удалённая
// запись исчезает из реестра, история остаётся в аудите.
func TestDesktopExecutionTargetPermanentDelete(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopRegistryTestServer(t, store)

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"Временная","type":"server","adapter":"ssh"}`)
	require.Equal(t, 201, status, body)
	target := desktopRegistryDecodeTarget(t, body)

	// Активная среда не удаляется — только через отзыв (§3.5).
	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/permanent")
	require.Equal(t, 409, status, body)
	require.Contains(t, body, "not_revoked")

	// Отзыв, затем удаление.
	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID)
	require.Equal(t, 200, status, body)
	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/permanent")
	require.Equal(t, 200, status, body)
	require.Contains(t, body, `"deleted":true`)

	// Запись удалена из реестра; повторное удаление — 404.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID)
	require.Equal(t, 404, status, body)
	status, _ = desktopDelete(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/permanent")
	require.Equal(t, 404, status)
	require.Contains(t, desktopRegistryAuditActions(store), "execution_target.deleted")
}

func TestDesktopWorkstationDeleteIsDurable(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopRegistryTestServer(t, store)

	// Машина обнаружена: регистрация узла создаёт workstation-цель (§3.2).
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/nodes",
		`{"node":{"id":"node-del","os":"macos"},"attestation":"sig"}`)
	require.Equal(t, 201, status, body)

	// Отзыв + удаление (единственная дорога к удалению).
	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/execution-targets/ws-node-del")
	require.Equal(t, 200, status, body)
	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/execution-targets/ws-node-del/permanent")
	require.Equal(t, 200, status, body)

	// Перерегистрация узла не воссоздаёт удалённую машину: узел помечен
	// отозванным при удалении (§3.5).
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/nodes",
		`{"node":{"id":"node-del","os":"macos"},"attestation":"sig"}`)
	require.Equal(t, 200, status, body)
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/ws-node-del")
	require.Equal(t, 404, status, body)

	// Явный возврат в строй воссоздаёт среду (§3.2/§3.5).
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/nodes/node-del/reinstate", `{}`)
	require.Equal(t, 200, status, body)
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/ws-node-del")
	require.Equal(t, 200, status, body)
	target := desktopRegistryDecodeCard(t, body).Target
	require.Nil(t, target.RevokedAt)
	require.True(t, target.Enabled)
}

func TestDesktopExecutionTargetForeignOwnerHidden(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopRegistryTestServer(t, store)

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"Сервер","type":"server"}`)
	require.Equal(t, 201, status, body)
	target := desktopRegistryDecodeTarget(t, body)

	// Чужая среда закрыта 404 для чтения и изменений.
	for _, call := range []struct{ method, token, payload string }{
		{http.MethodGet, "bobtoken", ""},
		{http.MethodPatch, "bobtoken", `{"name":"чужое"}`},
		{http.MethodDelete, "bobtoken", ""},
		{http.MethodGet, "readertoken", ""},
	} {
		status, body = desktopTestRequest(t, server, call.method, call.token,
			"/v1/desktop/execution-targets/"+target.ID, call.payload)
		require.Equal(t, 404, status, "%s %s: %s", call.method, call.token, body)
	}

	// Чужие рабочие области недоступны.
	status, body = desktopGet(t, server, "bobtoken", "/v1/desktop/execution-targets/"+target.ID+"/workspaces")
	require.Equal(t, 404, status, body)

	// Список bob — только его собственные среды (авто-сид native-bob).
	status, body = desktopGet(t, server, "bobtoken", "/v1/desktop/execution-targets")
	require.Equal(t, 200, status, body)
	for _, row := range desktopRegistryDecodeTargets(t, body) {
		require.Equal(t, "bob", row.OwnerID, body)
		require.NotEqual(t, target.ID, row.ID)
	}

	// Чужая цель не изменилась.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID)
	require.Equal(t, 200, status, body)
	require.Equal(t, "Сервер", desktopRegistryDecodeCard(t, body).Target.Name)
}

func TestDesktopWorkspaceSettingsWithoutSecrets(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopRegistryTestServer(t, store)

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"Ферма","type":"server","adapter":"ssh"}`)
	require.Equal(t, 201, status, body)
	target := desktopRegistryDecodeTarget(t, body)

	// Настройки SSH живут в рабочей области (§4.3): host/user/credential_ref/
	// пиннинг — без секретов; значения — только в Credential Broker (§9).
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/workspaces",
		`{"name":"Стенд","kind":"directory","root_path":"/srv/app","settings":{"host":"srv.local","port":22,"user":"deploy","credential_ref":"ssh-prod","host_key_fingerprint":"SHA256:abc"}}`)
	require.Equal(t, 201, status, body)
	work := desktopRegistryDecodeWorkspace(t, body)
	stored, err := store.GetExecutionWorkspace(context.Background(), work.ID)
	require.NoError(t, err)
	require.Equal(t, "srv.local", stored.Settings["host"])
	require.Equal(t, "ssh-prod", stored.Settings["credential_ref"])

	// Метаданные подключения видны владельцу (§2.2): адрес/порт/пользователь/
	// ссылка/отпечаток — это НЕ секреты (§9).
	require.NotNil(t, work.Connection)
	require.Equal(t, "srv.local", work.Connection.Host)
	require.Equal(t, 22, work.Connection.Port)
	require.Equal(t, "deploy", work.Connection.User)
	require.Equal(t, "ssh-prod", work.Connection.CredentialRef)
	require.Equal(t, "SHA256:abc", work.Connection.HostKeyFingerprint)

	// Область без настроек — без блока подключения.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/workspaces",
		`{"name":"Без настроек","kind":"directory","root_path":"/srv/other"}`)
	require.Equal(t, 201, status, body)
	require.Nil(t, desktopRegistryDecodeWorkspace(t, body).Connection)

	// Секрет в настройках отклоняется: значение не должно храниться открыто.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/workspaces",
		`{"name":"Плохой","kind":"directory","settings":{"password":"hunter2"}}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "secret_in_settings")

	// Неполные ssh-настройки отклоняются до записи: молча потерянное
	// подключение — худший исход (агент видит неисполнимую среду).
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/workspaces",
		`{"name":"Без ключа","kind":"directory","settings":{"host":"srv.local","user":"deploy","credential_ref":"ssh-prod"}}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "invalid_settings")
}

// Регистрация ssh-среды с настройками подключения: настройки не теряются,
// а попадают на автоматически создаваемую базовую рабочую область (§2.2) —
// без неё ssh-среда неисполнима (агенту для exec нужен workspace_id).
func TestDesktopExecutionTargetSSHSettingsCreateBaseWorkspace(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopRegistryTestServer(t, store)

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"srv99","type":"server","adapter":"ssh","trust_level":"trusted","settings":{"host":"10.0.0.9","port":22,"user":"deploy","credential_ref":"ssh-srv99","host_key_fingerprint":"SHA256:abc"}}`)
	require.Equal(t, 201, status, body)
	target := desktopRegistryDecodeTarget(t, body)
	require.Equal(t, 1, target.WorkspacesCount)

	// Базовая область хранит настройки подключения.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/workspaces")
	require.Equal(t, 200, status, body)
	var list struct {
		Workspaces []desktopExecutionWorkspace `json:"workspaces"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Workspaces, 1)
	stored, err := store.GetExecutionWorkspace(context.Background(), list.Workspaces[0].ID)
	require.NoError(t, err)
	require.Equal(t, "10.0.0.9", stored.Settings["host"])
	require.Equal(t, "ssh-srv99", stored.Settings["credential_ref"])

	// Цель без настроек регистрируется как раньше — без базовой области.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"Без настроек","type":"server","adapter":"ssh"}`)
	require.Equal(t, 201, status, body)
	require.Equal(t, 0, desktopRegistryDecodeTarget(t, body).WorkspacesCount)
}

// PATCH рабочей области (§2.2): правка имени/пути и настроек подключения
// («конфигурация доступа»); настройки без ключа settings не трогаются.
func TestDesktopWorkspaceUpdate(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopRegistryTestServer(t, store)

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"srv99","type":"server","adapter":"ssh","settings":{"host":"10.0.0.9","port":22,"user":"deploy","credential_ref":"ssh-srv99","host_key_fingerprint":"SHA256:abc"}}`)
	require.Equal(t, 201, status, body)
	target := desktopRegistryDecodeTarget(t, body)

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/workspaces")
	require.Equal(t, 200, status, body)
	var list struct {
		Workspaces []desktopExecutionWorkspace `json:"workspaces"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Workspaces, 1)
	wsID := list.Workspaces[0].ID

	// Правка имени и пути; настройки без ключа settings сохраняются.
	status, body = desktopPatch(t, server, "alicetoken", "/v1/desktop/execution-workspaces/"+wsID,
		`{"name":"Логи","root_path":"/srv/logs"}`)
	require.Equal(t, 200, status, body)
	work := desktopRegistryDecodeWorkspace(t, body)
	require.Equal(t, "Логи", work.Name)
	require.Equal(t, "/srv/logs", work.RootPath)
	require.NotNil(t, work.Connection, "настройки без ключа settings не трогаются")
	require.Equal(t, "10.0.0.9", work.Connection.Host)

	// Правка настроек подключения.
	status, body = desktopPatch(t, server, "alicetoken", "/v1/desktop/execution-workspaces/"+wsID,
		`{"settings":{"host":"10.0.0.10","user":"root","credential_ref":"ssh-root","host_key_fingerprint":"SHA256:def"}}`)
	require.Equal(t, 200, status, body)
	work = desktopRegistryDecodeWorkspace(t, body)
	require.Equal(t, "10.0.0.10", work.Connection.Host)
	require.Equal(t, "ssh-root", work.Connection.CredentialRef)

	// Секрет в настройках отклоняется (§9).
	status, body = desktopPatch(t, server, "alicetoken", "/v1/desktop/execution-workspaces/"+wsID,
		`{"settings":{"host":"10.0.0.10","credential_ref":"ssh-root","host_key_fingerprint":"SHA256:def","password":"hunter2"}}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "secret_in_settings")

	// Чужая область закрыта.
	status, body = desktopPatch(t, server, "bobtoken", "/v1/desktop/execution-workspaces/"+wsID,
		`{"name":"hack"}`)
	require.Equal(t, 404, status, body)
}

// Контракт регистрации отвергает невалидные формы до записи: неизвестный
// адаптер, настройки не для ssh, секрет в настройках (§9).
func TestDesktopExecutionTargetCreateValidation(t *testing.T) {
	server := newDesktopRegistryTestServer(t, newDesktopTestStore())

	// Неизвестный адаптер раньше сохранялся как есть и делал среду
	// неисполнимой — ни ssh, ни workstation-мост её не брали.
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"Ферма","type":"server","adapter":"connector"}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "invalid_adapter")

	// Настройки допустимы только для ssh-адаптера.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"Натив","type":"native","adapter":"native","settings":{"host":"srv.local"}}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "invalid_settings")

	// Секрет в настройках цели отклоняется так же, как в рабочей области.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"Ферма","type":"server","adapter":"ssh","settings":{"private_key":"-----BEGIN"}}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "secret_in_settings")
}

func TestDesktopExecutionTargetWorkspaces(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopRegistryTestServer(t, store)

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets",
		`{"name":"Ферма","type":"server"}`)
	require.Equal(t, 201, status, body)
	target := desktopRegistryDecodeTarget(t, body)

	// Создание рабочей области: name/kind обязательны.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/workspaces",
		`{"name":"Репозиторий","kind":"sandbox","root_path":"/srv/repo"}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "invalid_kind")

	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/workspaces",
		`{"kind":"repository","root_path":"/srv/repo"}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "invalid_name")

	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/workspaces",
		`{"name":"Репозиторий","kind":"repository","root_path":"/srv/repo","project_id":"proj-1"}`)
	require.Equal(t, 201, status, body)
	work := desktopRegistryDecodeWorkspace(t, body)
	require.Equal(t, target.ID, work.TargetID)
	require.Equal(t, "alice", work.OwnerID)
	require.Equal(t, workspace.WorkspaceKindRepository, work.Kind)
	require.Equal(t, "/srv/repo", work.RootPath)
	require.Equal(t, "proj-1", work.ProjectID)

	// Область видна в списке и в карточке (§3.4).
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/workspaces")
	require.Equal(t, 200, status, body)
	var list struct {
		Workspaces []desktopExecutionWorkspace `json:"workspaces"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Workspaces, 1)

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID)
	require.Equal(t, 200, status, body)
	card := desktopRegistryDecodeCard(t, body)
	require.Equal(t, 1, card.Target.WorkspacesCount)
	require.Len(t, card.Workspaces, 1)

	// Чужая рабочая область не удаляется.
	status, body = desktopDelete(t, server, "bobtoken", "/v1/desktop/execution-workspaces/"+work.ID)
	require.Equal(t, 404, status, body)

	// Удаление области.
	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/execution-workspaces/"+work.ID)
	require.Equal(t, 200, status, body)
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/"+target.ID+"/workspaces")
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Empty(t, list.Workspaces)

	// Повторное удаление и удаление неизвестной области — 404.
	status, _ = desktopDelete(t, server, "alicetoken", "/v1/desktop/execution-workspaces/"+work.ID)
	require.Equal(t, 404, status)
	status, _ = desktopDelete(t, server, "alicetoken", "/v1/desktop/execution-workspaces/missing")
	require.Equal(t, 404, status)

	actions := desktopRegistryAuditActions(store)
	require.Contains(t, actions, "execution_workspace.created")
	require.Contains(t, actions, "execution_workspace.deleted")
}

// ---------------------------------------------------------------------------
// Тесты: интеграция с реестром узлов (Этап 3, §3.2)
// ---------------------------------------------------------------------------

func TestDesktopNodeRegistrationUpsertsWorkstationTarget(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopRegistryTestServer(t, store)

	// Регистрация узла создаёт workstation-цель с данными машины (§3.2):
	// полномочия при этом не выдаются.
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/nodes",
		`{"node":{"id":"node-1","os":"macos","available_tools":["shell","docker"]},"attestation":"sig"}`)
	require.Equal(t, 201, status, body)

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets")
	require.Equal(t, 200, status, body)
	targets := desktopRegistryDecodeTargets(t, body)
	require.Len(t, targets, 1)
	target := targets[0]
	require.Equal(t, "ws-node-1", target.ID)
	require.Equal(t, workspace.TargetTypeWorkstation, target.Type)
	require.Equal(t, desktopTargetConnectorAdapter, target.Adapter)
	require.Equal(t, "node-1", target.NodeID)
	require.Equal(t, "node-1/macos", target.Name)
	require.Equal(t, []string{"shell", "docker"}, target.Capabilities)
	require.True(t, target.Enabled)
	require.Equal(t, desktopTargetStateOnline, target.ConnectionState)

	// Карточка (§3.4): активные сессии и последняя активность узла, без секретов.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/ws-node-1")
	require.Equal(t, 200, status, body)
	card := desktopRegistryDecodeCard(t, body)
	require.NotNil(t, card.LastSeenAt)
	require.Equal(t, 0, card.ActiveSessions)

	_, err := server.api.desktopRuntime().InsertToolRequest(context.Background(), workspace.DesktopToolRequest{
		RequestID:    "req-1",
		UserID:       "alice",
		NodeID:       "node-1",
		ToolID:       "shell",
		Status:       desktopExecStatusAuthorized,
		AuthorizedAt: time.Now().UTC(),
	})
	require.NoError(t, err)
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/ws-node-1")
	require.Equal(t, 200, status, body)
	require.Equal(t, 1, desktopRegistryDecodeCard(t, body).ActiveSessions)

	// «Разрешить использование моего компьютера» (§3.2) — PATCH доступности.
	status, body = desktopPatch(t, server, "alicetoken", "/v1/desktop/execution-targets/ws-node-1",
		`{"availability":"paused"}`)
	require.Equal(t, 200, status, body)
	target = desktopRegistryDecodeTarget(t, body)
	require.False(t, target.Enabled)
	require.Equal(t, desktopTargetStateDisabled, target.ConnectionState)

	// Отзыв цели — регистрация отозвана (§3.5).
	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/execution-targets/ws-node-1")
	require.Equal(t, 200, status, body)
	target = desktopRegistryDecodeTarget(t, body)
	require.NotNil(t, target.RevokedAt)
	require.Equal(t, desktopTargetStateRevoked, target.ConnectionState)

	// §3.5: перерегистрация узла НЕ снимает отзыв и не меняет доступность —
	// переподключение это признак жизни, а не разрешение; имя/возможности
	// при этом обновляются.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/nodes",
		`{"node":{"id":"node-1","os":"macos","available_tools":["shell"]},"attestation":"sig"}`)
	require.Equal(t, 200, status, body)

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/ws-node-1")
	require.Equal(t, 200, status, body)
	card = desktopRegistryDecodeCard(t, body)
	require.NotNil(t, card.Target.RevokedAt, "отзыв переживает перерегистрацию (§3.5)")
	require.False(t, card.Target.Enabled)
	require.Equal(t, []string{"shell"}, card.Target.Capabilities, "liveness-данные обновляются")
	require.Equal(t, "node-1/macos", card.Target.Name)

	// Явный возврат в строй (§3.5): availability=enabled снимает отзыв и
	// возвращает доступность — единственная дорога назад.
	status, body = desktopPatch(t, server, "alicetoken", "/v1/desktop/execution-targets/ws-node-1",
		`{"availability":"enabled"}`)
	require.Equal(t, 200, status, body)
	target = desktopRegistryDecodeTarget(t, body)
	require.Nil(t, target.RevokedAt)
	require.True(t, target.Enabled)
}

func TestDesktopNodeRevokeRevokesWorkstationTarget(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopRegistryTestServer(t, store)

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/nodes",
		`{"node":{"id":"node-1","os":"macos"},"attestation":"sig"}`)
	require.Equal(t, 201, status, body)

	// Отзыв узла отзывает и связанную среду (§3.5).
	status, body = desktopDelete(t, server, "alicetoken", "/v1/desktop/nodes/node-1")
	require.Equal(t, 200, status, body)

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/ws-node-1")
	require.Equal(t, 200, status, body)
	target := desktopRegistryDecodeCard(t, body).Target
	require.Equal(t, "ws-node-1", target.ID)
	require.NotNil(t, target.RevokedAt)
	require.False(t, target.Enabled)
	require.Equal(t, desktopTargetStateRevoked, target.ConnectionState)
}

// Общий реестр сред (web-desktop-parity-v2 §9.3 «Следующий этап»):
// scope=shared отдаёт общие ресурсы — серверы/VM/контейнеры, а персональные
// машины (workstation) и встроенная среда в него не входят.
func TestDesktopSharedRegistryScope(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopRegistryTestServer(t, store)

	// «Стенд 99» — vm с ssh-настройками, владелец bob.
	status, body := desktopPost(t, server, "bobtoken", "/v1/desktop/execution-targets",
		`{"name":"Стенд 99","type":"vm","adapter":"ssh","trust_level":"standard","settings":{"host":"10.0.0.9","port":22,"user":"deploy","credential_ref":"ssh-srv99","host_key_fingerprint":"SHA256:abc"}}`)
	require.Equal(t, 201, status, body)
	stand := desktopRegistryDecodeTarget(t, body)

	// Личная машина alice — workstation, не общий ресурс.
	require.NoError(t, store.CreateExecutionTarget(context.Background(), &workspace.ExecutionTarget{
		ID: "ws-node-1", OwnerID: "alice", Name: "ноутбук", Type: workspace.TargetTypeWorkstation,
		Adapter: "desktop-connector", NodeID: "node-1", Enabled: true,
	}))

	// Общий реестр: alice видит чужой стенд (без привязки = вся организация),
	// но не личные машины и не встроенную среду.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets?scope=shared")
	require.Equal(t, 200, status, body)
	rows := desktopRegistryDecodeTargets(t, body)
	require.Len(t, rows, 1, rows)
	require.Equal(t, stand.ID, rows[0].ID)
	require.Equal(t, "bob", rows[0].OwnerID)

	// Обычный список (реестр пользователя) — только своё.
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets")
	require.Equal(t, 200, status, body)
	for _, row := range desktopRegistryDecodeTargets(t, body) {
		require.NotEqual(t, stand.ID, row.ID, "чужая среда не попадает в личный реестр")
	}
}

// sharedExecutionTargets — чистый отбор: свои видны всегда (даже привязанные
// к чужой оргединице), чужие — по оргструктуре, workstation/native исключены.
func TestSharedExecutionTargetsFilter(t *testing.T) {
	items := []workspace.ExecutionTarget{
		{ID: "own", OwnerID: "alice", Type: workspace.TargetTypeVM},
		{ID: "global", OwnerID: "bob", Type: workspace.TargetTypeServer},
		{ID: "bound-visible", OwnerID: "bob", Type: workspace.TargetTypeServer, OrgUnitID: "unit-ops"},
		{ID: "bound-hidden", OwnerID: "bob", Type: workspace.TargetTypeServer, OrgUnitID: "unit-hr"},
		{ID: "own-bound-foreign", OwnerID: "alice", Type: workspace.TargetTypeVM, OrgUnitID: "unit-hr"},
		{ID: "laptop", OwnerID: "alice", Type: workspace.TargetTypeWorkstation},
		{ID: "builtin", OwnerID: "alice", Type: workspace.TargetTypeNative},
		{ID: "box", OwnerID: "bob", Type: workspace.TargetTypeContainer},
	}
	owners := map[string]bool{"alice": true}

	got := sharedExecutionTargets(items, owners, []string{"unit-ops"})
	ids := make([]string, 0, len(got))
	for _, item := range got {
		ids = append(ids, item.ID)
	}
	require.Equal(t, []string{"own", "global", "bound-visible", "own-bound-foreign", "box"}, ids)

	// nil — без фильтра (админ/статический токен): всё общее, без личного.
	got = sharedExecutionTargets(items, owners, nil)
	require.Len(t, got, 6)
}

// Дубликаты машин (§3.2): новая идентичность той же машины вытесняет протухший
// дубликат — одна машина занимает одну карточку; решения пользователя
// переносятся на новую (§3.5).
func TestDesktopNodeSupersedesStaleDuplicate(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopRegistryTestServer(t, store)

	// Старая идентичность машины (клиент до переустановки).
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/nodes",
		`{"node":{"id":"node-old","os":"macos","name":"MacBook-Air.local"},"attestation":"sig"}`)
	require.Equal(t, 201, status, body)

	// Пользователь приостановил машину — решение переживает вытеснение.
	status, body = desktopPatch(t, server, "alicetoken", "/v1/desktop/execution-targets/ws-node-old",
		`{"availability":"paused"}`)
	require.Equal(t, 200, status, body)

	// Старая идентичность протухла (машина давно не подключалась).
	ageDesktopNode(server, "node-old", 10*time.Minute)

	// Новая идентичность той же машины: дубликат вытесняется.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/nodes",
		`{"node":{"id":"node-new","os":"macos","name":"MacBook-Air.local"},"attestation":"sig"}`)
	require.Equal(t, 201, status, body)

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets")
	require.Equal(t, 200, status, body)
	workstations := desktopRegistryWorkstations(t, body)
	require.Len(t, workstations, 1, body)
	require.Equal(t, "ws-node-new", workstations[0].ID)
	require.False(t, workstations[0].Enabled, "пауза машины перенесена на новую карточку (§3.5)")

	// Старая среда удалена из реестра (отзыв → удаление, как в DELETE permanent).
	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets/ws-node-old")
	require.Equal(t, 404, status, body)
}

// Живой узел с тем же именем не вытесняется: это может быть вторая машина с
// общим hostname (§3.2).
func TestDesktopNodeKeepsLiveSameNameMachine(t *testing.T) {
	server := newDesktopRegistryTestServer(t, newDesktopTestStore())

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/nodes",
		`{"node":{"id":"node-old","os":"macos","name":"MacBook-Air.local"},"attestation":"sig"}`)
	require.Equal(t, 201, status, body)
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/nodes",
		`{"node":{"id":"node-new","os":"macos","name":"MacBook-Air.local"},"attestation":"sig"}`)
	require.Equal(t, 201, status, body)

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/execution-targets")
	require.Equal(t, 200, status, body)
	require.Len(t, desktopRegistryWorkstations(t, body), 2, body)
}

// desktopRegistryWorkstations — только workstation-карточки ответа реестра.
func desktopRegistryWorkstations(t *testing.T, body string) []desktopExecutionTarget {
	t.Helper()
	out := []desktopExecutionTarget{}
	for _, row := range desktopRegistryDecodeTargets(t, body) {
		if row.Type == workspace.TargetTypeWorkstation {
			out = append(out, row)
		}
	}
	return out
}

// ageDesktopNode — устаревший heartbeat узла (in-memory реестр регистрации).
func ageDesktopNode(server *desktopTestServer, nodeID string, age time.Duration) {
	registry := &server.api.nodes
	registry.mu.Lock()
	defer registry.mu.Unlock()
	node, ok := registry.nodes[nodeID]
	if !ok {
		return
	}
	at := time.Now().UTC().Add(-age)
	node.LastSeenAt = &at
	registry.nodes[nodeID] = node
}
