package main

// Тесты шлюза единого исполнения (docs/unified-execution-enviroment.md §5, §8,
// §14.3): маршрутизация workstation → мост и ssh → адаптер, жизненный цикл
// сессий, отзыв мандата, запрос полномочий через человека и гигиена секретов
// (§9: секреты не попадают ни в вывод, ни в ошибки).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/agent/execadapter"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// Фейки
// ---------------------------------------------------------------------------

// fakeExecutionRemoteStore — реестр сред, мандатов, human_request и
// предпочтений пользователя (§6.5).
type fakeExecutionRemoteStore struct {
	mu          sync.Mutex
	mandates    map[string]workspace.Mandate
	targets     map[string]workspace.ExecutionTarget
	workspaces  map[string]workspace.ExecutionWorkspace
	human       map[string]workspace.HumanRequest
	prefs       map[string]workspace.MandatePref
	runs        map[string]workspace.Run
	users       map[string]workspace.User
	transitions []string
	audits      []string
}

func newFakeExecutionRemoteStore() *fakeExecutionRemoteStore {
	return &fakeExecutionRemoteStore{
		mandates:   map[string]workspace.Mandate{},
		targets:    map[string]workspace.ExecutionTarget{},
		workspaces: map[string]workspace.ExecutionWorkspace{},
		human:      map[string]workspace.HumanRequest{},
		prefs:      map[string]workspace.MandatePref{},
		runs:       map[string]workspace.Run{},
		users:      map[string]workspace.User{},
	}
}

// GetUser / GetUserByLogin — алиасы идентичности владельца среды (id ↔
// name): статический subject и учётная запись пользователя — одно лицо.
func (f *fakeExecutionRemoteStore) GetUser(_ context.Context, id string) (workspace.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.users[id]; ok {
		return u, nil
	}
	return workspace.User{}, workspace.ErrNotFound
}

func (f *fakeExecutionRemoteStore) GetUserByLogin(_ context.Context, login string) (workspace.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if strings.EqualFold(u.Name, login) {
			return u, nil
		}
	}
	return workspace.User{}, workspace.ErrNotFound
}

// GetRun — состояние Run для политики TTL сессий (§10.2).
func (f *fakeExecutionRemoteStore) GetRun(_ context.Context, id string) (workspace.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	run, ok := f.runs[id]
	if !ok {
		return workspace.Run{}, workspace.ErrNotFound
	}
	return run, nil
}

func (f *fakeExecutionRemoteStore) CreateMandate(_ context.Context, m *workspace.Mandate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.mandates[m.ID]; exists {
		return nil
	}
	f.mandates[m.ID] = *m
	return nil
}

func (f *fakeExecutionRemoteStore) GetMandate(_ context.Context, id string) (workspace.Mandate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.mandates[id]
	if !ok {
		return workspace.Mandate{}, workspace.ErrNotFound
	}
	return m, nil
}

func (f *fakeExecutionRemoteStore) ListMandates(_ context.Context, userID string, activeOnly bool) ([]workspace.Mandate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.Mandate{}
	now := time.Now().UTC()
	for _, m := range f.mandates {
		if m.UserID != userID {
			continue
		}
		if activeOnly && !m.ActiveAt(now) {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

func (f *fakeExecutionRemoteStore) TransitionMandate(_ context.Context, id, to string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.mandates[id]
	if !ok {
		return false, workspace.ErrNotFound
	}
	if m.Status == to || !workspace.MandateTransitionAllowed(m.Status, to) {
		return false, nil
	}
	m.Status = to
	if to == workspace.MandateStatusRevoked {
		now := time.Now().UTC()
		m.RevokedAt = &now
	}
	f.mandates[id] = m
	f.transitions = append(f.transitions, id+":"+to)
	return true, nil
}

// NarrowMandateUntil — сужение лимитов и (опционально) срока мандата (§7.2).
func (f *fakeExecutionRemoteStore) NarrowMandateUntil(_ context.Context, id string, limits map[string]any, expiresAt *time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.mandates[id]
	if !ok {
		return workspace.ErrNotFound
	}
	m.Limits = limits
	if expiresAt != nil && (m.ExpiresAt == nil || expiresAt.Before(*m.ExpiresAt)) {
		m.ExpiresAt = expiresAt
	}
	f.mandates[id] = m
	return nil
}

// GetMandatePref/PutMandatePref — предпочтения пользователя (§6.5).
func (f *fakeExecutionRemoteStore) GetMandatePref(_ context.Context, userID, key string) (workspace.MandatePref, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pref, ok := f.prefs[userID+"\x00"+key]
	if !ok {
		return workspace.MandatePref{}, workspace.ErrNotFound
	}
	return pref, nil
}

func (f *fakeExecutionRemoteStore) PutMandatePref(_ context.Context, pref workspace.MandatePref) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	pref.UpdatedAt = time.Now().UTC()
	f.prefs[pref.UserID+"\x00"+pref.Key] = pref
	return nil
}

func (f *fakeExecutionRemoteStore) GetExecutionTarget(_ context.Context, id string) (workspace.ExecutionTarget, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.targets[id]
	if !ok {
		return workspace.ExecutionTarget{}, workspace.ErrNotFound
	}
	return t, nil
}

func (f *fakeExecutionRemoteStore) ListExecutionTargets(_ context.Context, ownerID string) ([]workspace.ExecutionTarget, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.ExecutionTarget{}
	for _, t := range f.targets {
		if t.OwnerID == ownerID {
			out = append(out, t)
		}
	}
	return out, nil
}

func (f *fakeExecutionRemoteStore) GetExecutionWorkspace(_ context.Context, id string) (workspace.ExecutionWorkspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w, ok := f.workspaces[id]
	if !ok {
		return workspace.ExecutionWorkspace{}, workspace.ErrNotFound
	}
	return w, nil
}

func (f *fakeExecutionRemoteStore) ListExecutionWorkspaces(_ context.Context, targetID string) ([]workspace.ExecutionWorkspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.ExecutionWorkspace{}
	for _, w := range f.workspaces {
		if w.TargetID == targetID {
			out = append(out, w)
		}
	}
	return out, nil
}

func (f *fakeExecutionRemoteStore) ListExecutionWorkspacesByOwner(_ context.Context, ownerID string) ([]workspace.ExecutionWorkspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.ExecutionWorkspace{}
	for _, w := range f.workspaces {
		if w.OwnerID == ownerID {
			out = append(out, w)
		}
	}
	return out, nil
}

func (f *fakeExecutionRemoteStore) CreateHumanRequest(_ context.Context, r *workspace.HumanRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.human[r.ID]; exists {
		return nil
	}
	f.human[r.ID] = *r
	return nil
}

func (f *fakeExecutionRemoteStore) GetHumanRequest(_ context.Context, id string) (workspace.HumanRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.human[id]
	if !ok {
		return workspace.HumanRequest{}, workspace.ErrNotFound
	}
	return r, nil
}

// RecordAccessAudit — журнал доступа (§12.2).
func (f *fakeExecutionRemoteStore) RecordAccessAudit(_ context.Context, actor, action, entityKind, entityID string, _ map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audits = append(f.audits, actor+":"+action+":"+entityKind+":"+entityID)
	return nil
}

// answerHuman — решение человека по карточке согласования.
func (f *fakeExecutionRemoteStore) answerHuman(id, response, by string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.human[id]
	row.Status = workspace.HumanStatusAnswered
	row.Response = response
	row.AnsweredBy = by
	f.human[id] = row
}

// fakeRemoteLocal — мост локального исполнения (мок desktopLocalExecutor).
type fakeRemoteLocal struct {
	mu    sync.Mutex
	calls []agent.LocalToolCall
	out   string
	err   error
}

func (f *fakeRemoteLocal) RunLocalTool(_ context.Context, call agent.LocalToolCall) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	return f.out, f.err
}

// fakeSSHAdapter — мок адаптера (execadapter.Adapter): как настоящий,
// резолвит учётные данные через Broker в Connect и сразу их обнуляет.
type fakeSSHAdapter struct {
	cfg execadapter.SSHConfig

	mu           sync.Mutex
	connects     int
	disconnects  int
	connectErr   error
	user         string
	policy       execadapter.PolicyView
	execRequests []execadapter.ExecRequest
	execResult   execadapter.ExecResult
	readData     []byte
	readErr      error
	written      []byte
	listItems    []execadapter.FileInfo
	terminated   []int
	transferred  int
	// Мок PortForwarder (§11.2): запросы и фабрика соединений туннеля.
	forwards       []execadapter.ForwardRequest
	newForwardConn func(execadapter.ForwardRequest) (net.Conn, error)
}

func (a *fakeSSHAdapter) Connect(_ context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.connects++
	if a.cfg.Broker != nil && a.cfg.CredentialRef != "" {
		cred, err := a.cfg.Broker.Resolve(context.Background(), a.cfg.CredentialRef, "connect")
		if err != nil {
			return err
		}
		a.user = cred.User
		cred.Clear() // §9.1: секреты живут только до конца Connect
	}
	if a.connectErr != nil {
		return a.connectErr
	}
	return nil
}

func (a *fakeSSHAdapter) Disconnect(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.disconnects++
	return nil
}

func (a *fakeSSHAdapter) HealthCheck(context.Context) error { return nil }

func (a *fakeSSHAdapter) GetCapabilities(context.Context) ([]string, error) {
	return []string{
		execadapter.OperationExec, execadapter.OperationFilesRead, execadapter.OperationFilesWrite,
		execadapter.CapabilityPTY,
	}, nil
}

func (a *fakeSSHAdapter) InspectEnvironment(context.Context) (execadapter.EnvironmentInfo, error) {
	return execadapter.EnvironmentInfo{}, nil
}

func (a *fakeSSHAdapter) ListWorkspaces(context.Context) ([]execadapter.WorkspaceInfo, error) {
	return nil, nil
}

func (a *fakeSSHAdapter) Exec(_ context.Context, policy execadapter.PolicyView, req execadapter.ExecRequest) (execadapter.ExecResult, error) {
	// Как настоящий адаптер: PTY — отдельное разрешение shell.exec.pty (§4.3).
	if req.PTY != nil {
		if err := execadapter.CheckPTYOperation(policy, req.Cwd); err != nil {
			return execadapter.ExecResult{}, err
		}
	} else if err := execadapter.CheckOperation(policy, execadapter.OperationExec, req.Cwd); err != nil {
		return execadapter.ExecResult{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.policy = policy
	a.execRequests = append(a.execRequests, req)
	result := a.execResult
	result.PTY = req.PTY != nil
	return result, nil
}

func (a *fakeSSHAdapter) ReadFile(_ context.Context, policy execadapter.PolicyView, path string) ([]byte, error) {
	if err := execadapter.CheckOperation(policy, execadapter.OperationFilesRead, path); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.policy = policy
	return a.readData, a.readErr
}

func (a *fakeSSHAdapter) WriteFile(_ context.Context, policy execadapter.PolicyView, path string, data []byte) error {
	if err := execadapter.CheckOperation(policy, execadapter.OperationFilesWrite, path); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.policy = policy
	a.written = append([]byte(nil), data...)
	return nil
}

func (a *fakeSSHAdapter) ListFiles(_ context.Context, policy execadapter.PolicyView, path string) ([]execadapter.FileInfo, error) {
	if err := execadapter.CheckOperation(policy, execadapter.OperationFilesList, path); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.policy = policy
	return a.listItems, nil
}

func (a *fakeSSHAdapter) TerminateProcess(_ context.Context, policy execadapter.PolicyView, pid int) error {
	if err := execadapter.CheckOperation(policy, execadapter.OperationProcessTerminate, ""); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.policy = policy
	a.terminated = append(a.terminated, pid)
	return nil
}

func (a *fakeSSHAdapter) TransferArtifact(_ context.Context, policy execadapter.PolicyView, local io.Reader, remotePath string) error {
	if err := execadapter.CheckOperation(policy, execadapter.OperationArtifactTransfer, remotePath); err != nil {
		return err
	}
	data, err := io.ReadAll(local)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.policy = policy
	a.transferred++
	a.written = append([]byte(nil), data...)
	return nil
}

// ForwardPort — мок PortForwarder (§11.2): как настоящий адаптер,
// перепроверяет операцию и сетевую политику до соединения (fail-closed).
func (a *fakeSSHAdapter) ForwardPort(_ context.Context, policy execadapter.PolicyView, req execadapter.ForwardRequest) (net.Conn, error) {
	if err := execadapter.CheckOperation(policy, execadapter.OperationPortsForward, ""); err != nil {
		return nil, err
	}
	if err := execadapter.CheckNetworkEgress(policy, execadapter.OperationPortsForward, req.RemoteHost, req.RemotePort); err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.forwards = append(a.forwards, req)
	factory := a.newForwardConn
	a.mu.Unlock()
	if factory == nil {
		return nil, errors.New("fake adapter: no forward conn factory")
	}
	return factory(req)
}

// forwardCalls — число вызовов ForwardPort мока.
func (a *fakeSSHAdapter) forwardCalls() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.forwards)
}

// ---------------------------------------------------------------------------
// Фикстуры
// ---------------------------------------------------------------------------

const (
	execTestUser    = "alice"
	execTestRun     = "run-1"
	execTestTarget  = "srv-1"
	execTestWS      = "ws-srv-1"
	execTestMandate = "mandate-req-abc123"
	execTestSecret  = "hunter2"
)

func executionTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// sshExecutionFixture — SSH-среда: target + рабочая область с настройками
// подключения (host/credential_ref/host_key_fingerprint живут в Settings
// рабочей области; секретов в них нет).
func sshExecutionFixture(store *fakeExecutionRemoteStore) {
	store.targets[execTestTarget] = workspace.ExecutionTarget{
		ID: execTestTarget, OwnerID: execTestUser, Name: "build-01",
		Type: workspace.TargetTypeServer, Adapter: "ssh",
		TrustLevel: workspace.TrustLevelStandard, Enabled: true,
	}
	store.workspaces[execTestWS] = workspace.ExecutionWorkspace{
		ID: execTestWS, TargetID: execTestTarget, OwnerID: execTestUser,
		Name: "app", Kind: workspace.WorkspaceKindDirectory, RootPath: "/srv/app",
		Settings: map[string]any{
			"host":                 "build-01.example",
			"port":                 float64(2222),
			"user":                 "deploy",
			"credential_ref":       "ssh-deploy",
			"host_key_fingerprint": "SHA256:fixture",
		},
	}
}

// sshMandateFixture — явный мандат человека: shell.exec и files.read в
// пределах /srv/app.
func sshMandateFixture(store *fakeExecutionRemoteStore) workspace.Mandate {
	mandate := workspace.Mandate{
		ID: execTestMandate, UserID: execTestUser, RunID: execTestRun,
		Subject: "agent-1", TargetID: execTestTarget, WorkspaceID: execTestWS,
		IssuedBy: execTestUser, Status: workspace.MandateStatusActive,
		Limits: map[string]any{
			"allowed_operations": []any{"shell.exec", "files.read"},
			"allowed_paths":      []any{"/srv/app"},
		},
	}
	store.mandates[mandate.ID] = mandate
	return mandate
}

func sshCallFixture(toolName string, args map[string]any) agent.RemoteToolCall {
	if args == nil {
		args = map[string]any{}
	}
	if _, ok := args["target_handle"]; !ok {
		args["target_handle"] = execTestMandate
	}
	args["target_id"] = execTestTarget
	args["workspace_id"] = execTestWS
	return agent.RemoteToolCall{
		ToolName: toolName, Arguments: args,
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	}
}

// sshCredentials — источник секретов для мока адаптера (контракт Broker).
func sshCredentials() execadapter.MapSource {
	return execadapter.MapSource{
		"ssh-deploy": {User: "deploy", Password: []byte(execTestSecret)},
	}
}

// newTestExecutionRemote — шлюз с моками; сессии — процессный реестр
// (как в production), тесты чистят его по своим (target, mandate).
func newTestExecutionRemote(
	store *fakeExecutionRemoteStore,
	local agent.LocalExecutor,
	newAdapter func(execadapter.SSHConfig) execadapter.Adapter,
	creds execadapter.CredentialSource,
) *executionRemote {
	if creds == nil {
		creds = sshCredentials()
	}
	return newExecutionRemote(executionRemoteDeps{
		store:      store,
		local:      local,
		creds:      creds,
		newAdapter: newAdapter,
		log:        executionTestLogger(),
	})
}

// sshAdapterFactory — фабрика моков: запоминает созданные адаптеры.
func sshAdapterFactory(created *[]*fakeSSHAdapter) func(execadapter.SSHConfig) execadapter.Adapter {
	return func(cfg execadapter.SSHConfig) execadapter.Adapter {
		adapter := &fakeSSHAdapter{cfg: cfg}
		*created = append(*created, adapter)
		return adapter
	}
}

// ---------------------------------------------------------------------------
// Маршрутизация
// ---------------------------------------------------------------------------

func TestExecutionRemoteWorkstationRoutesToLocalBridge(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	store.targets["ws-node-1"] = workspace.ExecutionTarget{
		ID: "ws-node-1", OwnerID: execTestUser, Name: "ноутбук",
		Type: workspace.TargetTypeWorkstation, Adapter: desktopTargetConnectorAdapter,
		Enabled: true, NodeID: "node-1",
	}
	// Явный мандат Run на рабочую станцию (§2.1: implicit на внешние среды
	// не выдаётся — требуется пользовательское разрешение).
	store.mandates["mandate-bridge"] = workspace.Mandate{
		ID: "mandate-bridge", UserID: execTestUser, ScopeKind: "run", ScopeID: execTestRun,
		RunID: execTestRun, TargetID: "ws-node-1", Status: workspace.MandateStatusActive,
		Limits: map[string]any{"allowed_operations": []any{"shell.exec", "process.terminate"}},
	}
	local := &fakeRemoteLocal{out: "hello from node"}
	x := newTestExecutionRemote(store, local, nil, nil)

	out, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolExec,
		Arguments: map[string]any{
			"target_id": "ws-node-1", "command": "echo hello", "cwd": "/Users/alice/proj",
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	require.Contains(t, out, "hello from node")

	// Мост получил канонический контракт localruntime (§5.5): параллельного
	// протокола нет.
	require.Len(t, local.calls, 1)
	got := local.calls[0]
	require.Equal(t, "local_shell", got.ToolName)
	require.Equal(t, "echo hello", got.Arguments["command"])
	require.Equal(t, "/Users/alice/proj", got.Arguments["cwd"])
	require.Equal(t, execTestUser, got.OwnerID)
	require.Equal(t, execTestRun, got.RunID)

	// Единый контур вернул мандат Run как handle (§6.5): явный мандат
	// рабочей станции (§2.1 — implicit на внешние среды не выдаётся).
	require.Contains(t, out, "[target_handle: mandate-bridge]")
	require.Contains(t, store.mandates, "mandate-bridge")

	// Ограничение адаптера названо честно (§20.14).
	_, err = x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolProcessesTerm,
		Arguments: map[string]any{
			"target_id": "ws-node-1", "pid": float64(7),
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "not supported")
}

func TestExecutionRemoteSSHSessionLifecycle(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	sshMandateFixture(store)
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	key := executionSessionKey{targetID: execTestTarget, mandateID: execTestMandate}
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	// sessions.open: Connect при открытии.
	opened, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolSessionsOpen, nil))
	require.NoError(t, err)
	require.Contains(t, opened, "state: open")
	require.Len(t, created, 1)
	require.Equal(t, 1, created[0].connects)

	// execution.exec переиспользует сессию (Connect один раз) и несёт
	// политику мандата (Mandate ⊆ PolicyView).
	created[0].execResult = execadapter.ExecResult{Stdout: "tests passed\n", ExitCode: 0}
	out, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "dotnet test", "cwd": "/srv/app", "timeout_seconds": float64(60),
	}))
	require.NoError(t, err)
	require.Contains(t, out, "tests passed")
	require.Contains(t, out, "exit_code=0")
	require.Contains(t, out, "[target_handle: "+execTestMandate+"]")
	require.Equal(t, 1, created[0].connects, "повторная операция не переоткрывает сессию")
	require.Len(t, created[0].execRequests, 1)
	require.Equal(t, 60*time.Second, created[0].execRequests[0].Timeout)
	require.Equal(t, []string{"/srv/app"}, created[0].policy.AllowedPaths)
	require.Contains(t, created[0].policy.AllowedOperations, execadapter.OperationExec)
	require.Equal(t, "deploy", created[0].user, "учётные данные пришли через Broker")

	// Операция вне мандата — отказ до адаптера (§8.2).
	_, err = x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolFilesRead, map[string]any{
		"path": "/etc/passwd",
	}))
	require.Error(t, err)

	// files.read внутри границы доходит до адаптера.
	created[0].readData = []byte("package main")
	out, err = x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolFilesRead, map[string]any{
		"path": "/srv/app/main.go",
	}))
	require.NoError(t, err)
	require.Equal(t, "package main", out[:len("package main")])

	// sessions.close: Disconnect и удаление из реестра (§14.3).
	closed, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolSessionsClose, nil))
	require.NoError(t, err)
	require.Contains(t, closed, "closed: 1")
	require.Equal(t, 1, created[0].disconnects)
	require.Nil(t, executionSessionRegistry.get(key), "сессия убрана из реестра")
}

// TestExecutionRemoteSSHWorkspaceAutoResolution — §2.2: настройки подключения
// ssh-среды живут на рабочей области, поэтому операции без workspace_id
// получают единственную настроенную область автоматически; несколько областей
// требуют явного выбора, а ненастроенная среда — внятной инструкции
// пользователю вместо тупика «workspace_id is required».
func TestExecutionRemoteSSHWorkspaceAutoResolution(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	sshMandateFixture(store)
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	// Единственная настроенная область подставляется автоматически.
	call := sshCallFixture(agent.ExecutionToolSessionsOpen, nil)
	delete(call.Arguments, "workspace_id")
	opened, err := x.RunRemoteTool(context.Background(), call)
	require.NoError(t, err)
	require.Contains(t, opened, "state: open")
	require.Contains(t, opened, "workspace: "+execTestWS, "область подставлена и показана прозрачно")

	// exec без workspace_id идёт через ту же область.
	created[0].execResult = execadapter.ExecResult{Stdout: "ok\n", ExitCode: 0}
	call = sshCallFixture(agent.ExecutionToolExec, map[string]any{"command": "hostname"})
	delete(call.Arguments, "workspace_id")
	out, err := x.RunRemoteTool(context.Background(), call)
	require.NoError(t, err)
	require.Contains(t, out, "ok")
	_, err = x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolSessionsClose, nil))
	require.NoError(t, err)

	// Две настроенные области — нужен явный выбор.
	store.workspaces["ws-srv-1-b"] = workspace.ExecutionWorkspace{
		ID: "ws-srv-1-b", TargetID: execTestTarget, OwnerID: execTestUser,
		Name: "logs", Kind: workspace.WorkspaceKindDirectory, RootPath: "/srv/logs",
		Settings: map[string]any{"host": "build-01.example", "user": "deploy", "credential_ref": "ssh-deploy", "host_key_fingerprint": "SHA256:fixture-b"},
	}
	call = sshCallFixture(agent.ExecutionToolSessionsOpen, nil)
	delete(call.Arguments, "workspace_id")
	_, err = x.RunRemoteTool(context.Background(), call)
	require.Error(t, err)
	require.Contains(t, err.Error(), "workspace_id is required")
	require.Contains(t, err.Error(), "2 configured workspaces")

	// Ни одной настроенной области — инструкция пользователю, а не тупик.
	delete(store.workspaces, execTestWS)
	delete(store.workspaces, "ws-srv-1-b")
	call = sshCallFixture(agent.ExecutionToolExec, map[string]any{"command": "hostname"})
	delete(call.Arguments, "workspace_id")
	_, err = x.RunRemoteTool(context.Background(), call)
	require.Error(t, err)
	require.Contains(t, err.Error(), "no execution workspace with ssh connection settings")
	require.Contains(t, err.Error(), "ask the user")
}

// TestExecutionRemoteSSHConnectionInheritance — §2.2: область операции без
// настроек наследует подключение настроенной («базовой») области той же
// среды; привязка мандата и корневой путь политики — по области операции.
func TestExecutionRemoteSSHConnectionInheritance(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	// Область операции без настроек подключения — только корневой путь.
	store.workspaces["ws-srv-1-logs"] = workspace.ExecutionWorkspace{
		ID: "ws-srv-1-logs", TargetID: execTestTarget, OwnerID: execTestUser,
		Name: "logs", Kind: workspace.WorkspaceKindDirectory, RootPath: "/srv/logs",
	}
	store.mandates["mandate-req-logs"] = workspace.Mandate{
		ID: "mandate-req-logs", UserID: execTestUser, RunID: execTestRun,
		Subject: "agent-1", TargetID: execTestTarget, WorkspaceID: "ws-srv-1-logs",
		IssuedBy: execTestUser, Status: workspace.MandateStatusActive,
		// Без allowed_paths: граница путей выводится из области операции.
		Limits: map[string]any{"allowed_operations": []any{"shell.exec"}},
	}
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), "mandate-req-logs")

	openCall := agent.RemoteToolCall{
		ToolName: agent.ExecutionToolSessionsOpen,
		Arguments: map[string]any{
			"target_handle": "mandate-req-logs", "target_id": execTestTarget, "workspace_id": "ws-srv-1-logs",
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	}
	opened, err := x.RunRemoteTool(context.Background(), openCall)
	require.NoError(t, err, "область без настроек наследует подключение базовой области")
	require.Contains(t, opened, "workspace: ws-srv-1-logs", "область операции не подменяется областью подключения")
	require.Len(t, created, 1)
	require.Equal(t, "deploy", created[0].user, "учётные данные унаследованы от базовой области")

	// Пути политики — из области операции, а не области подключения.
	created[0].execResult = execadapter.ExecResult{Stdout: "ok\n", ExitCode: 0}
	execCall := agent.RemoteToolCall{
		ToolName: agent.ExecutionToolExec,
		Arguments: map[string]any{
			"target_handle": "mandate-req-logs", "target_id": execTestTarget,
			"workspace_id": "ws-srv-1-logs", "command": "ls",
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	}
	_, err = x.RunRemoteTool(context.Background(), execCall)
	require.NoError(t, err)
	require.Len(t, created[0].execRequests, 1)
	require.Equal(t, []string{"/srv/logs"}, created[0].policy.AllowedPaths)

	// Без настроенной области среды наследовать нечего — внятная инструкция.
	// Сессия закрывается: переиспользование открыло бы старое подключение.
	_, err = x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName:  agent.ExecutionToolSessionsClose,
		Arguments: map[string]any{"target_handle": "mandate-req-logs", "target_id": execTestTarget},
		UserID:    execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	delete(store.workspaces, execTestWS)
	_, err = x.RunRemoteTool(context.Background(), openCall)
	require.Error(t, err)
	require.Contains(t, err.Error(), "ask the user")
}

func TestExecutionRemoteSSHRequiresExplicitMandate(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	// Явного мандата нет: implicit-зонтик Run не открывает доступ к чужим
	// машинам (§7, риск №1 аудита).
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), implicitMandateID(execTestRun))

	_, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName:  agent.ExecutionToolExec,
		Arguments: map[string]any{"target_id": execTestTarget, "workspace_id": execTestWS, "command": "ls"},
		UserID:    execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "execution.mandate.request")
	require.Empty(t, created, "адаптер не создавался: подключения нет")

	// Handle чужого Run — отказ (§5.4).
	sshMandateFixture(store)
	_, err = x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolExec,
		Arguments: map[string]any{
			"target_handle": execTestMandate, "target_id": execTestTarget,
			"workspace_id": execTestWS, "command": "ls",
		},
		UserID: execTestUser, RunID: "run-2", AgentID: "agent-1",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "another run")
	require.Empty(t, created)
}

// ---------------------------------------------------------------------------
// Жизненный цикл мандата и сессий
// ---------------------------------------------------------------------------

func TestExecutionRemoteMandateRevocationClosesSession(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	sshMandateFixture(store)
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	key := executionSessionKey{targetID: execTestTarget, mandateID: execTestMandate}
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	_, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolSessionsOpen, nil))
	require.NoError(t, err)
	require.Equal(t, 1, created[0].connects)
	require.NotNil(t, executionSessionRegistry.get(key))

	// Отзыв мандата (путь desktop_mandate.go) закрывает сессии мандата.
	now := time.Now().UTC()
	revoked := store.mandates[execTestMandate]
	revoked.RevokedAt = &now
	revoked.Status = workspace.MandateStatusRevoked
	store.mandates[execTestMandate] = revoked
	notifyExecutionMandateRevoked(context.Background(), execTestMandate)

	require.Equal(t, 1, created[0].disconnects, "отзыв мандата закрыл сессию")
	require.Nil(t, executionSessionRegistry.get(key))

	// Последующие операции отклоняются: мандат отозван (§8.2 п.7).
	_, err = x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "ls", "cwd": "/srv/app",
	}))
	require.Error(t, err)
}

func TestExecutionRemoteRevokedMandateClosesSessionLazily(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	sshMandateFixture(store)
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	_, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "ls", "cwd": "/srv/app",
	}))
	require.NoError(t, err)
	require.Len(t, created, 1)

	// Отзыв без нотификации: следующее касание сессии обнаруживает отзыв,
	// закрывает соединение и отклоняет операцию (fail-closed).
	now := time.Now().UTC()
	revoked := store.mandates[execTestMandate]
	revoked.RevokedAt = &now
	store.mandates[execTestMandate] = revoked

	_, err = x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "ls", "cwd": "/srv/app",
	}))
	require.Error(t, err)
	require.Equal(t, 1, created[0].disconnects)
}

func TestExecutionRemoteMandateRequestRequiresHuman(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), "mandate-req-")

	out, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolMandateRequest,
		Arguments: map[string]any{
			"target_id": execTestTarget, "workspace_id": execTestWS,
			"operations":    []any{"shell.exec", "files.read"},
			"allowed_paths": []any{"/srv/app"},
			"justification": map[string]any{
				"goal":            "прогнать тесты проекта",
				"why_not_builtin": "нужен тулчейн сборочного сервера",
				"planned_actions": []any{"запуск dotnet test"},
				"resources":       []any{"/srv/app"},
				"alternatives":    []any{"собрать локально"},
			},
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	require.Contains(t, out, "status: requested")
	require.Contains(t, out, "НЕ выданы")

	// Запрос создан со статусом requested, полномочий нет (§20.12).
	mandateID := executionHandleFrom(out)
	require.NotEmpty(t, mandateID)
	mandate := store.mandates[mandateID]
	require.Equal(t, workspace.MandateStatusRequested, mandate.Status)
	require.Equal(t, execTestTarget, mandate.TargetID)

	// Карточка согласования (§7.2) несёт структурированное обоснование (§7.3)
	// и три действия пользователя: Разрешить / Изменить ограничения / Отклонить.
	// Адресат — владелец рана: карточка попадает в его «Waiting for Me»
	// (фильтр по resolved_user) и несёт проект рана для маршрутизации ответа.
	row := store.human[executionMandateHumanID(mandateID)]
	require.Equal(t, workspace.HumanStatusPending, row.Status)
	require.Equal(t, []string{"approve", "narrow", "reject"}, row.Options)
	require.Equal(t, execTestUser, row.Recipient)
	require.Equal(t, execTestUser, row.ResolvedUser)
	require.Equal(t, executionMandateRequestPrefix+mandateID, row.RunID)
	require.Contains(t, row.Context, "Цель: прогнать тесты проекта")
	require.Contains(t, row.Context, "Почему не встроенная среда: нужен тулчейн сборочного сервера")
	require.Contains(t, row.Context, "Операции: shell.exec, files.read")
	require.Contains(t, row.Context, "Изменить ограничения")
	require.Contains(t, row.Context, "Предварительная оценка политики (§7.4)")

	// До решения человека операция отклоняется — handle «сырой».
	_, err = x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"target_handle": mandateID, "command": "dotnet test", "cwd": "/srv/app",
	}))
	require.Error(t, err)
	require.Contains(t, err.Error(), "not authorized yet")

	// Человек одобрил: статус переводится в active, операции открываются.
	store.answerHuman(executionMandateHumanID(mandateID), "approve", "alice")
	status, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName:  agent.ExecutionToolMandateRequest,
		Arguments: map[string]any{"action": "status", "target_handle": mandateID},
		UserID:    execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	require.Contains(t, status, "status: active")

	out, err = x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"target_handle": mandateID, "command": "dotnet test", "cwd": "/srv/app",
	}))
	require.NoError(t, err)
	require.Contains(t, out, "exit_code=")
	require.Len(t, created, 1, "для исполнения переиспользована сессия запроса")
	require.Equal(t, 1, created[0].execs())
}

// executionHandleFrom — target_handle из ответа execution.mandate.request.
func executionHandleFrom(out string) string {
	for line := range strings.SplitSeq(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "target_handle: "); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

func TestExecutionRemoteMandateRequestRejectPath(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	x := newTestExecutionRemote(store, nil, nil, nil)

	out, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolMandateRequest,
		Arguments: map[string]any{
			"target_id":  execTestTarget,
			"operations": []any{"shell.exec"},
			"justification": map[string]any{
				"goal":            "удалить всё",
				"why_not_builtin": "так хочу",
			},
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	mandateID := executionHandleFrom(out)
	require.NotEmpty(t, mandateID)
	store.answerHuman(executionMandateHumanID(mandateID), "reject", "alice")

	status, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName:  agent.ExecutionToolMandateRequest,
		Arguments: map[string]any{"action": "status", "target_handle": mandateID},
		UserID:    execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	require.Contains(t, status, "status: denied")

	_, err = x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"target_handle": mandateID, "command": "ls", "cwd": "/srv/app",
	}))
	require.Error(t, err)
}

// ---------------------------------------------------------------------------
// Повторное использование настроек (§6.5): только подсказка, никогда не доступ
// ---------------------------------------------------------------------------

func TestExecutionRemoteMandatePrefSuggestsWithoutGranting(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	// Прежнее согласованное решение пользователя для этой среды (§6.5).
	prefKey, err := workspace.MandatePrefKey(workspace.MandatePrefScopeTarget, execTestTarget)
	require.NoError(t, err)
	require.NoError(t, store.PutMandatePref(context.Background(), workspace.MandatePref{
		UserID: execTestUser, Key: prefKey,
		Value: map[string]any{
			"operations":         []string{"shell.exec", "files.read"},
			"allowed_paths":      []string{"/srv/app"},
			"network_access":     "none",
			"expires_in_seconds": 3600,
		},
	}))
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), "mandate-req-")

	out, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolMandateRequest,
		Arguments: map[string]any{
			"target_id": execTestTarget, "workspace_id": execTestWS,
			"operations":    []any{"shell.exec"},
			"allowed_paths": []any{"/srv/app"},
			"justification": map[string]any{
				"goal": "прогнать тесты", "why_not_builtin": "нужен тулчейн",
			},
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	mandateID := executionHandleFrom(out)

	// Карточка предзаполнена прежними решениями: suggested_constraints + текст
	// «по вашим прежним решениям» (§6.5/§7.2).
	row := store.human[executionMandateHumanID(mandateID)]
	require.Contains(t, row.Context, "По вашим прежним решениям")
	require.Contains(t, row.Context, "suggested_constraints:")
	require.Contains(t, row.Context, `"operations":["shell.exec","files.read"]`)
	require.Contains(t, row.Context, "ТОЛЬКО подсказка")
	require.Contains(t, row.Context, "авто-согласование запрещено")

	// ИНВАРИАНТ §6.5/§6.4: предпочтение НЕ выдало доступ — мандат остаётся
	// requested до явного решения человека.
	require.Equal(t, workspace.MandateStatusRequested, store.mandates[mandateID].Status)
	_, err = x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"target_handle": mandateID, "command": "dotnet test", "cwd": "/srv/app",
	}))
	require.Error(t, err)
	require.Contains(t, err.Error(), "not authorized yet")

	// После одобрения (JSON desktop-протокола) предпочтение сохраняется по
	// фактическим одобренным ограничениям.
	store.answerHuman(executionMandateHumanID(mandateID), `{"decision":"approve","comment":"ок"}`, "alice")
	status, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName:  agent.ExecutionToolMandateRequest,
		Arguments: map[string]any{"action": "status", "target_handle": mandateID},
		UserID:    execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	require.Contains(t, status, "status: active")

	targetPref, err := store.GetMandatePref(context.Background(), execTestUser, prefKey)
	require.NoError(t, err)
	require.Equal(t, []string{"shell.exec"}, targetPref.Value["operations"])
	require.Equal(t, []string{"/srv/app"}, targetPref.Value["allowed_paths"])
	require.Equal(t, mandateID, targetPref.Value["saved_from_mandate"])
	require.Equal(t, "alice", targetPref.Value["saved_by"])
	// Область типа операции — вторая подсказка (§6.5).
	opKey, err := workspace.MandatePrefKey(workspace.MandatePrefScopeOperation, "shell.exec")
	require.NoError(t, err)
	opPref, err := store.GetMandatePref(context.Background(), execTestUser, opKey)
	require.NoError(t, err)
	require.Equal(t, []string{"shell.exec"}, opPref.Value["operations"])
}

// ---------------------------------------------------------------------------
// Карточка запроса: «Изменить ограничения» (§7.2) — третий вариант решения
// ---------------------------------------------------------------------------

func TestExecutionRemoteMandateNarrowDecisionGrantsNarrowed(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), "mandate-req-")

	out, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolMandateRequest,
		Arguments: map[string]any{
			"target_id": execTestTarget, "workspace_id": execTestWS,
			"operations":         []any{"shell.exec", "files.read"},
			"allowed_paths":      []any{"/srv/app"},
			"network_access":     "restricted",
			"allowed_hosts":      []any{"db.internal", "api.internal.test"},
			"allowed_ports":      []any{float64(5432)},
			"expires_in_seconds": float64(3600),
			"justification": map[string]any{
				"goal": "прогнать тесты", "why_not_builtin": "нужен тулчейн",
			},
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	mandateID := executionHandleFrom(out)
	require.Contains(t, store.human[executionMandateHumanID(mandateID)].Context, "Сетевая политика (egress, network_policy")
	require.Contains(t, store.human[executionMandateHumanID(mandateID)].Context, `"allowed_hosts":["db.internal","api.internal.test"]`)

	// Решение «Изменить ограничения» (§7.2): значения формы сужают ограничения.
	store.answerHuman(executionMandateHumanID(mandateID),
		`{"decision":"narrow","comment":"сужаю до чтения","values":{`+
			`"operations":["files.read"],"allowed_paths":["/srv/app/src"],`+
			`"allowed_hosts":["api.internal.test"],"denied_hosts":["db.internal"],`+
			`"expires_in_seconds":600}}`, "alice")
	status, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName:  agent.ExecutionToolMandateRequest,
		Arguments: map[string]any{"action": "status", "target_handle": mandateID},
		UserID:    execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	require.Contains(t, status, "status: active")

	// Мандат выдан СУЖЕННЫМ (§6.4 п.2): только согласованные ограничения.
	mandate := store.mandates[mandateID]
	require.Equal(t, workspace.MandateStatusActive, mandate.Status)
	require.Equal(t, []string{"files.read"}, mandate.Limits["allowed_operations"])
	require.Equal(t, []string{"/srv/app/src"}, mandate.Limits["allowed_paths"])
	policy := mandate.Limits["network_policy"].(map[string]any)
	require.Equal(t, []string{"api.internal.test"}, policy["allowed_hosts"])
	require.Equal(t, []string{"db.internal"}, policy["denied_hosts"])
	require.Equal(t, float64(600), mandate.Limits["max_duration_seconds"])
	require.WithinDuration(t, time.Now().Add(600*time.Second), *mandate.ExpiresAt, 10*time.Second,
		"срок действия сокращён согласованным")

	// Сужение запоминается как предпочтение (§6.5).
	prefKey, err := workspace.MandatePrefKey(workspace.MandatePrefScopeTarget, execTestTarget)
	require.NoError(t, err)
	pref, err := store.GetMandatePref(context.Background(), execTestUser, prefKey)
	require.NoError(t, err)
	require.Equal(t, []string{"files.read"}, pref.Value["operations"])
}

func TestExecutionRemoteMandateNarrowRejectsWidening(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	x := newTestExecutionRemote(store, nil, nil, nil)

	out, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolMandateRequest,
		Arguments: map[string]any{
			"target_id": execTestTarget, "workspace_id": execTestWS,
			"operations": []any{"shell.exec"},
			"justification": map[string]any{
				"goal": "прогнать тесты", "why_not_builtin": "нужен тулчейн",
			},
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	mandateID := executionHandleFrom(out)

	// «Сужение» с расширением операций — не сужение: мандат не выдаётся (§6.4 п.2).
	store.answerHuman(executionMandateHumanID(mandateID),
		`{"decision":"narrow","values":{"operations":["files.write","shell.exec"]}}`, "alice")
	status, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName:  agent.ExecutionToolMandateRequest,
		Arguments: map[string]any{"action": "status", "target_handle": mandateID},
		UserID:    execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	require.Contains(t, status, "status: requested", "расширение не выдаёт мандат")
	require.Equal(t, workspace.MandateStatusRequested, store.mandates[mandateID].Status)

	// Решение narrow без полей формы — тоже не выдаёт ничего (авто-approve запрещён).
	store.answerHuman(executionMandateHumanID(mandateID), `{"decision":"narrow"}`, "alice")
	status, err = x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName:  agent.ExecutionToolMandateRequest,
		Arguments: map[string]any{"action": "status", "target_handle": mandateID},
		UserID:    execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	require.Contains(t, status, "status: requested")
}

// ---------------------------------------------------------------------------
// Гигиена секретов (§9.1: секреты не попадают в вывод и ошибки)
// ---------------------------------------------------------------------------

// fakeSecretStore — хранилище секретов поверх SealSecret/OpenSecret.
type fakeSecretStore struct {
	secrets map[string]workspace.Secret
	values  map[string][]byte // secretID → зашифрованное значение (nonce в конце — см. ниже)
	nonces  map[string][]byte
}

func (f *fakeSecretStore) GetSecretByName(_ context.Context, name string) (workspace.Secret, error) {
	s, ok := f.secrets[name]
	if !ok {
		return workspace.Secret{}, workspace.ErrNotFound
	}
	return s, nil
}

func (f *fakeSecretStore) GetSecretValue(_ context.Context, secretID string) ([]byte, []byte, error) {
	ciphertext, ok := f.values[secretID]
	if !ok {
		return nil, nil, workspace.ErrNotFound
	}
	return ciphertext, f.nonces[secretID], nil
}

// TestParseExecutionCredential — обе совместимые формы значения секрета:
// JSON-документ и простое «ключ или пароль» (как говорит форма Credential
// Broker). Оборванный документ — ошибка, а не пароль из мусора.
func TestParseExecutionCredential(t *testing.T) {
	// Полная форма — JSON-документ.
	cred, err := parseExecutionCredential([]byte(`{"user":"deploy","password":"hunter2"}`))
	require.NoError(t, err)
	require.Equal(t, "deploy", cred.User)
	require.Equal(t, []byte("hunter2"), cred.Password)

	// Простое значение-пароль; пользователь берётся из настроек области.
	cred, err = parseExecutionCredential([]byte("hunter2"))
	require.NoError(t, err)
	require.Equal(t, []byte("hunter2"), cred.Password)
	require.Empty(t, cred.PrivateKey)
	require.Empty(t, cred.User)

	// JSON-строка с простым значением — без кавычек в пароле.
	cred, err = parseExecutionCredential([]byte(`"hunter2"`))
	require.NoError(t, err)
	require.Equal(t, []byte("hunter2"), cred.Password)

	// Простое значение-ключ: PEM/OpenSSH целиком — private_key.
	key := "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----"
	cred, err = parseExecutionCredential([]byte(key))
	require.NoError(t, err)
	require.Equal(t, []byte(key), cred.PrivateKey)
	require.Empty(t, cred.Password)

	// Оборванный документ — ошибка (похоже на опечатку в документе).
	_, err = parseExecutionCredential([]byte(`{"user":"deploy","password":"hunter2"`))
	require.Error(t, err)
	require.Contains(t, err.Error(), "credential document")

	// Документ без ключа и пароля — ошибка.
	_, err = parseExecutionCredential([]byte(`{"user":"deploy"}`))
	require.Error(t, err)
	require.Contains(t, err.Error(), "must contain")

	// Пустое значение — ошибка.
	_, err = parseExecutionCredential([]byte("  "))
	require.Error(t, err)
}

func TestExecutionRemoteSecretsNeverSurface(t *testing.T) {
	masterKey := testMasterKey()
	sealed, nonce, err := workspace.SealSecret(masterKey, []byte(`{"user":"deploy","password":"hunter2"}`))
	require.NoError(t, err)
	badSealed, badNonce, err := workspace.SealSecret(masterKey, []byte(`{"user":"deploy","password":"hunter2"`))
	require.NoError(t, err)

	secrets := &fakeSecretStore{
		secrets: map[string]workspace.Secret{
			"ssh-deploy": {ID: "sec-1", Name: "ssh-deploy", Provider: "builtin"},
			"ssh-broken": {ID: "sec-2", Name: "ssh-broken", Provider: "builtin"},
		},
		values: map[string][]byte{"sec-1": sealed, "sec-2": badSealed},
		nonces: map[string][]byte{"sec-1": nonce, "sec-2": badNonce},
	}
	source := &workspaceCredentialSource{store: secrets, masterKey: func() []byte { return masterKey }}

	// Broker-контракт: адаптер получает транзитное значение, агент — никогда.
	cred, err := source.Resolve(context.Background(), "ssh-deploy")
	require.NoError(t, err)
	require.Equal(t, "deploy", cred.User)
	require.Equal(t, []byte("hunter2"), cred.Password)
	cred.Clear()
	require.Nil(t, cred.Password)

	// Ошибки резолва не содержат значений (§9.1).
	_, err = source.Resolve(context.Background(), "ssh-missing")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "hunter2")
	_, err = source.Resolve(context.Background(), "ssh-broken")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "hunter2")
	require.Contains(t, err.Error(), "credential document")

	// Путь через шлюз: успешное исполнение и ошибки подключения чисты.
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	store.workspaces[execTestWS] = workspace.ExecutionWorkspace{
		ID: execTestWS, TargetID: execTestTarget, OwnerID: execTestUser,
		Name: "app", Kind: workspace.WorkspaceKindDirectory, RootPath: "/srv/app",
		Settings: map[string]any{
			"host":                 "build-01.example",
			"credential_ref":       "ssh-deploy",
			"host_key_fingerprint": "SHA256:fixture",
		},
	}
	sshMandateFixture(store)
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), source)
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	out, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "whoami", "cwd": "/srv/app",
	}))
	require.NoError(t, err)
	require.NotContains(t, out, "hunter2")
	require.Equal(t, 1, created[0].connects)
	require.Equal(t, "deploy", created[0].user, "адаптер получил учётные данные из секрета")

	// Ошибка Connect (секреты адаптер уже обнулил) не должна их нести.
	// Сессия закрыта: следующая операция снова проходит Connect — и падает.
	executionSessionRegistry.closeKey(context.Background(), executionSessionKey{targetID: execTestTarget, mandateID: execTestMandate})
	x.newAdapter = func(cfg execadapter.SSHConfig) execadapter.Adapter {
		return &fakeSSHAdapter{cfg: cfg, connectErr: errors.New("ssh handshake failed: connection refused")}
	}
	_, err = x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "whoami", "cwd": "/srv/app",
	}))
	require.Error(t, err)
	require.NotContains(t, err.Error(), "hunter2")
	require.Contains(t, err.Error(), "handshake")

	// Неизвестный credential_ref — ошибка называет только ссылку.
	broken := store.workspaces[execTestWS]
	broken.Settings = map[string]any{
		"host":                 "build-01.example",
		"credential_ref":       "ssh-unknown",
		"host_key_fingerprint": "SHA256:fixture",
	}
	store.workspaces[execTestWS] = broken
	x.newAdapter = func(cfg execadapter.SSHConfig) execadapter.Adapter {
		return &fakeSSHAdapter{cfg: cfg}
	}
	_, err = x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "whoami", "cwd": "/srv/app",
	}))
	require.Error(t, err)
	require.Contains(t, err.Error(), "ssh-unknown")
	require.NotContains(t, err.Error(), "hunter2")
}

// ---------------------------------------------------------------------------
// Форма тира
// ---------------------------------------------------------------------------

func TestBuildExecutionToolsForUnifiedSurface(t *testing.T) {
	exec := &fakeTestRemoteExecutor{out: "ok"}
	tools := buildExecutionToolsFor(exec, "alice", "run-9", "proj-1")
	require.Len(t, tools, len(agent.ExecutionToolDefs()))
	names := map[string]bool{}
	for _, tool := range tools {
		names[tool.def.Name] = true
		require.Equal(t, executionToolTimeout, tool.timeout)
	}
	require.True(t, names[agent.ExecutionToolExec])
	require.True(t, names[agent.ExecutionToolMandateRequest])
	require.True(t, names[agent.ExecutionToolSessionsOpen])

	out, err := tools[0].run(context.Background(), map[string]any{"target_id": "srv-1", "target_id2": "x"})
	require.NoError(t, err)
	require.Equal(t, "ok", out)
	require.Equal(t, "alice", exec.calls[0].UserID)
	require.Equal(t, "run-9", exec.calls[0].RunID)
	require.Equal(t, "conversation", exec.calls[0].AgentID)
}

// fakeTestRemoteExecutor — мост RemoteExecutor для теста тира.
type fakeTestRemoteExecutor struct {
	calls []agent.RemoteToolCall
	out   string
}

func (f *fakeTestRemoteExecutor) RunRemoteTool(_ context.Context, call agent.RemoteToolCall) (string, error) {
	f.calls = append(f.calls, call)
	return f.out, nil
}

// execs — число вызовов Exec мока (для проверок повторного использования).
func (a *fakeSSHAdapter) execs() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.execRequests)
}

// ---------------------------------------------------------------------------
// Туннели port forwarding (§5.2, §11.2)
// ---------------------------------------------------------------------------

// portsForwardMandate — мандат с операцией ports.forward; network — значение
// network_access мандата ("" — возможность не запрашивалась, §11.1). При
// restricted задан egress-allowlist (§11.3): restricted без перечня — deny-all.
func portsForwardMandate(store *fakeExecutionRemoteStore, network string) workspace.Mandate {
	mandate := workspace.Mandate{
		ID: execTestMandate, UserID: execTestUser, RunID: execTestRun,
		Subject: "agent-1", TargetID: execTestTarget, WorkspaceID: execTestWS,
		IssuedBy: execTestUser, Status: workspace.MandateStatusActive,
		Limits: map[string]any{
			"allowed_operations": []any{"ports.forward"},
		},
	}
	if network != "" {
		mandate.Limits["network_access"] = network
	}
	if network == "restricted" {
		mandate.Limits["network_policy"] = map[string]any{
			"allowed_hosts": []any{"db.internal", "*.internal.test"},
			"allowed_ports": []any{float64(5432)},
			"denied_hosts":  []any{"secret.internal.test"},
		}
	}
	store.mandates[mandate.ID] = mandate
	return mandate
}

// echoForwardConn — фабрика соединений мока PortForwarder: net.Pipe,
// удалённая сторона которого отражает байты (echo-сервис целевой среды).
type echoForwardConn struct{}

func (e *echoForwardConn) factory(execadapter.ForwardRequest) (net.Conn, error) {
	local, remote := net.Pipe()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := remote.Read(buf)
			if n > 0 {
				if _, werr := remote.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return local, nil
}

// tunnelLocalPort — локальный порт из ответа execution.ports.forward.
func tunnelLocalPort(t *testing.T, out string) string {
	t.Helper()
	rest, ok := strings.CutPrefix(out, "tunnel opened: localhost:")
	require.True(t, ok, "нет строки туннеля: %s", out)
	port, _, ok := strings.Cut(rest, " ")
	require.True(t, ok, out)
	_, err := strconv.Atoi(port)
	require.NoError(t, err)
	return port
}

func TestExecutionRemotePortForwardOpensTunnel(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	portsForwardMandate(store, "restricted")
	echo := &echoForwardConn{}
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, func(cfg execadapter.SSHConfig) execadapter.Adapter {
		adapter := &fakeSSHAdapter{cfg: cfg, newForwardConn: echo.factory}
		created = append(created, adapter)
		return adapter
	}, nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	out, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolPortsForward, map[string]any{
		"remote_host": "db.internal", "remote_port": float64(5432),
		"purpose": "доступ к тестовой БД",
	}))
	require.NoError(t, err)
	require.Contains(t, out, "tunnel opened: localhost:")
	require.Contains(t, out, "→ db.internal:5432")
	require.Contains(t, out, "purpose: доступ к тестовой БД")
	require.Contains(t, out, "[target_handle: "+execTestMandate+"]")
	port := tunnelLocalPort(t, out)

	// Трафик идёт через мок PortForwarder: локальное соединение проксируется
	// к «удалённому сервису» (echo).
	conn, err := net.Dial("tcp", "127.0.0.1:"+port)
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.Write([]byte("ping"))
	require.NoError(t, err)
	buf := make([]byte, 4)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err = io.ReadFull(conn, buf)
	require.NoError(t, err)
	require.Equal(t, "ping", string(buf))

	require.Equal(t, 1, created[0].forwardCalls())
	forward := created[0].forwards[0]
	require.Equal(t, "db.internal", forward.RemoteHost)
	require.Equal(t, 5432, forward.RemotePort)
	require.Equal(t, "доступ к тестовой БД", forward.Purpose)
	require.Contains(t, store.audits, execTestUser+":execution.port.forwarded:mandate:"+execTestMandate)

	// sessions.close закрывает туннель: слушатель и net.Conn (§11.2).
	closed, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolSessionsClose, nil))
	require.NoError(t, err)
	require.Contains(t, closed, "closed: 1")
	_, err = net.Dial("tcp", "127.0.0.1:"+port)
	require.Error(t, err, "слушатель туннеля закрыт")
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err = conn.Read(buf)
	require.Error(t, err, "net.Conn туннеля закрыт")
}

func TestExecutionRemotePortForwardDeniedWithoutNetwork(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	// Сетевой доступ — отдельная возможность (§11.1): явный none и его
	// отсутствие — одно и то же (§11.3, fail-closed). Отказ звучит до адаптера:
	// egress-проверка идёт в общем контуре мандата (§8.2).
	for _, network := range []string{"none", ""} {
		portsForwardMandate(store, network)
		var created []*fakeSSHAdapter
		x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
		_, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolPortsForward, map[string]any{
			"remote_host": "db.internal", "remote_port": float64(5432), "purpose": "db",
		}))
		require.Error(t, err)
		require.Contains(t, err.Error(), "network access")
		require.Contains(t, err.Error(), "network_access")
		require.Empty(t, created, "отказ до адаптера (network_access=%q, §8.2)", network)
		executionSessionRegistry.closeKey(context.Background(), executionSessionKey{targetID: execTestTarget, mandateID: execTestMandate})
	}
}

func TestExecutionRemotePortForwardDeniedOutsideMandate(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	sshMandateFixture(store) // shell.exec + files.read: ports.forward вне мандата
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	_, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolPortsForward, map[string]any{
		"remote_host": "db.internal", "remote_port": float64(5432), "purpose": "db",
	}))
	require.Error(t, err)
	require.Contains(t, err.Error(), "not allowed by the mandate")
	require.Empty(t, created, "отказ до адаптера (§8.2)")
}

// TestExecutionRemotePortForwardEgressAllowlist — §11.3: allowlist хостов/портов
// исполняется на пути порт-форвардинга (§11.2), fail-closed.
func TestExecutionRemotePortForwardEgressAllowlist(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	// restricted: db.internal:5432, поддомены *.internal.test:5432,
	// denied — secret.internal.test (побеждает wildcard).
	portsForwardMandate(store, "restricted")
	echo := &echoForwardConn{}
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, func(cfg execadapter.SSHConfig) execadapter.Adapter {
		adapter := &fakeSSHAdapter{cfg: cfg, newForwardConn: echo.factory}
		created = append(created, adapter)
		return adapter
	}, nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	forward := func(host string, port int) (string, error) {
		return x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolPortsForward, map[string]any{
			"remote_host": host, "remote_port": float64(port), "purpose": "проверка egress",
		}))
	}

	// Разрешённый хост и порт — туннель открывается и проксирует трафик.
	out, err := forward("db.internal", 5432)
	require.NoError(t, err)
	require.Contains(t, out, "tunnel opened: localhost:")
	require.Contains(t, out, "→ db.internal:5432")
	require.Len(t, created, 1)
	port := tunnelLocalPort(t, out)
	conn, err := net.Dial("tcp", "127.0.0.1:"+port)
	require.NoError(t, err)
	buf := make([]byte, 4)
	_, err = conn.Write([]byte("ping"))
	require.NoError(t, err)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err = io.ReadFull(conn, buf)
	require.NoError(t, err)
	require.Equal(t, "ping", string(buf))
	conn.Close()
	require.Equal(t, 1, created[0].forwardCalls())

	// Wildcard-домен: поддомен проходит, чужой хост и чужой порт — нет.
	out, err = forward("api.internal.test", 5432)
	require.NoError(t, err)
	require.Contains(t, out, "→ api.internal.test:5432")
	_, err = forward("evil.com", 5432)
	require.Error(t, err)
	require.Contains(t, err.Error(), "allowed_hosts")
	_, err = forward("db.internal", 22)
	require.Error(t, err)
	require.Contains(t, err.Error(), "allowed_ports")

	// denied_hosts побеждает разрешённый wildcard (§11.3).
	_, err = forward("secret.internal.test", 5432)
	require.Error(t, err)
	require.Contains(t, err.Error(), "denied_hosts")

	// Отказы не открывают ни туннелей, ни соединений адаптера.
	require.Equal(t, 1, created[0].forwardCalls(), "до адаптера дошли только разрешённые соединения")
}

func TestExecutionRemotePortForwardClosesOnMandateRevocation(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	portsForwardMandate(store, "restricted")
	echo := &echoForwardConn{}
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, func(cfg execadapter.SSHConfig) execadapter.Adapter {
		adapter := &fakeSSHAdapter{cfg: cfg, newForwardConn: echo.factory}
		created = append(created, adapter)
		return adapter
	}, nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	out, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolPortsForward, map[string]any{
		"remote_host": "db.internal", "remote_port": float64(5432), "purpose": "db",
	}))
	require.NoError(t, err)
	port := tunnelLocalPort(t, out)
	conn, err := net.Dial("tcp", "127.0.0.1:"+port)
	require.NoError(t, err)
	defer conn.Close()
	buf := make([]byte, 4)
	_, err = conn.Write([]byte("ping"))
	require.NoError(t, err)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err = io.ReadFull(conn, buf)
	require.NoError(t, err)

	// Отзыв мандата закрывает туннель и сессию (§6.4 п.6).
	now := time.Now().UTC()
	revoked := store.mandates[execTestMandate]
	revoked.RevokedAt = &now
	revoked.Status = workspace.MandateStatusRevoked
	store.mandates[execTestMandate] = revoked
	notifyExecutionMandateRevoked(context.Background(), execTestMandate)

	require.Equal(t, 1, created[0].disconnects, "отзыв закрыл сессию и её туннели")
	_, err = net.Dial("tcp", "127.0.0.1:"+port)
	require.Error(t, err, "слушатель туннеля закрыт отзывом")
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err = conn.Read(buf)
	require.Error(t, err, "net.Conn туннеля закрыт отзывом")
}

// ---------------------------------------------------------------------------
// Долгие операции: потоковый вывод и heartbeat (§8.4)
// ---------------------------------------------------------------------------

// fakeStreamSSHAdapter — мок адаптера со StreamExecutor (§8.4): чанки уходят
// в sink по мере появления; beforeChunk — хук перед чанком (часы heartbeat),
// block=true держит exec до отмены ctx.
type fakeStreamSSHAdapter struct {
	fakeSSHAdapter
	chunks      []string
	delay       time.Duration
	beforeChunk func(index int)
	block       bool

	mu          sync.Mutex
	streamCalls int
}

var _ execadapter.StreamExecutor = (*fakeStreamSSHAdapter)(nil)

func (a *fakeStreamSSHAdapter) StreamExec(ctx context.Context, policy execadapter.PolicyView, req execadapter.ExecRequest, sink func(string)) (execadapter.ExecResult, error) {
	if err := execadapter.CheckOperation(policy, execadapter.OperationExec, req.Cwd); err != nil {
		return execadapter.ExecResult{}, err
	}
	a.mu.Lock()
	a.streamCalls++
	a.mu.Unlock()
	var out strings.Builder
	for i, chunk := range a.chunks {
		if a.beforeChunk != nil {
			a.beforeChunk(i)
		}
		if a.delay > 0 {
			select {
			case <-ctx.Done():
				return execadapter.ExecResult{ExitCode: -1}, fmt.Errorf("execadapter: ssh exec: %w", ctx.Err())
			case <-time.After(a.delay):
			}
		}
		if err := ctx.Err(); err != nil {
			return execadapter.ExecResult{ExitCode: -1}, fmt.Errorf("execadapter: ssh exec: %w", err)
		}
		sink(chunk)
		out.WriteString(chunk)
	}
	if a.block {
		<-ctx.Done()
		return execadapter.ExecResult{ExitCode: -1}, fmt.Errorf("execadapter: ssh exec: %w", ctx.Err())
	}
	return execadapter.ExecResult{Stdout: out.String(), ExitCode: 0}, nil
}

func (a *fakeStreamSSHAdapter) streamExecs() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.streamCalls
}

func TestExecutionRemoteExecStreamsChunksAndHeartbeat(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	sshMandateFixture(store)
	base := time.Now().UTC()
	offset := time.Duration(0)
	var stream *fakeStreamSSHAdapter
	x := newTestExecutionRemote(store, nil, func(cfg execadapter.SSHConfig) execadapter.Adapter {
		stream = &fakeStreamSSHAdapter{
			fakeSSHAdapter: fakeSSHAdapter{cfg: cfg},
			chunks:         []string{"one ", "two\n"},
			// Часы heartbeat: перед чанком время идёт вперёд, чтобы проверить,
			// что touch берёт время чанка, а не открытия сессии.
			beforeChunk: func(i int) { offset = time.Duration(i+1) * time.Second },
		}
		return stream
	}, nil)
	x.now = func() time.Time { return base.Add(offset) }
	console := agent.NewConsole()
	x.console = console
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	call := sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "make test", "cwd": "/srv/app",
	})
	call.OperationID = "op-stream-1"
	call.Project = "proj-1"
	out, err := x.RunRemoteTool(context.Background(), call)
	require.NoError(t, err)
	require.Contains(t, out, "one two")
	require.Contains(t, out, "exit_code=0")

	// Стрим использован, пакетный Exec — нет.
	require.Equal(t, 1, stream.streamExecs())
	require.Zero(t, stream.execs())

	// Чанки дошли до реестра консоли (та же консоль, что у run_command).
	state, ok := console.Snapshot("proj-1", "op-stream-1")
	require.True(t, ok)
	require.Contains(t, state.StdoutTail, "one two")
	require.True(t, state.Done, "операция закрыта в консоли")

	// Heartbeat: время последнего чанка — активность сессии (§8.4).
	sess := executionSessionRegistry.get(executionSessionKey{targetID: execTestTarget, mandateID: execTestMandate})
	require.NotNil(t, sess)
	require.Equal(t, base.Add(2*time.Second), sess.LastActive)
	require.True(t, sess.LastActive.After(base), "активность обновлялась чанками")
}

func TestExecutionRemoteExecStreamCancelInterrupts(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	sshMandateFixture(store)
	stream := &fakeStreamSSHAdapter{chunks: []string{"partial\n"}, block: true}
	x := newTestExecutionRemote(store, nil, func(cfg execadapter.SSHConfig) execadapter.Adapter {
		adapter := stream
		adapter.cfg = cfg
		return adapter
	}, nil)
	console := agent.NewConsole()
	x.console = console
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	call := sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "tail -f /var/log/app.log", "cwd": "/srv/app",
	})
	call.OperationID = "op-cancel-1"
	call.Project = "proj-1"
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := x.RunRemoteTool(ctx, call)
		errCh <- err
	}()

	// Первый чанк дошёл до консоли — отменяем долгую операцию (§8.4).
	require.Eventually(t, func() bool {
		state, ok := console.Snapshot("proj-1", "op-cancel-1")
		return ok && strings.Contains(state.StdoutTail, "partial")
	}, 5*time.Second, 5*time.Millisecond)
	cancel()
	select {
	case err := <-errCh:
		require.Error(t, err)
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("отмена операции не прервала exec")
	}
	state, _ := console.Snapshot("proj-1", "op-cancel-1")
	require.False(t, state.Done, "отменённая операция не завершается штатно")
}

// ---------------------------------------------------------------------------
// PTY (§4.3): мандатная проверка и capability-флаг (§4.6)
// ---------------------------------------------------------------------------

// sshPTYMandateFixture — мандат с ЯВНЫМ разрешением shell.exec.pty (§4.3).
func sshPTYMandateFixture(store *fakeExecutionRemoteStore) workspace.Mandate {
	mandate := workspace.Mandate{
		ID: execTestMandate, UserID: execTestUser, RunID: execTestRun,
		Subject: "agent-1", TargetID: execTestTarget, WorkspaceID: execTestWS,
		IssuedBy: execTestUser, Status: workspace.MandateStatusActive,
		Limits: map[string]any{
			"allowed_operations": []any{"shell.exec", "shell.exec.pty", "files.read"},
			"allowed_paths":      []any{"/srv/app"},
		},
	}
	store.mandates[mandate.ID] = mandate
	return mandate
}

func TestExecutionRemoteSSHPTYDeniedWithoutMandatePermission(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	// Мандат с shell.exec: PTY не разрешён — отказ fail-closed (§4.3).
	sshMandateFixture(store)
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	_, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "top", "cwd": "/srv/app", "pty": true,
	}))
	require.Error(t, err)
	require.Contains(t, err.Error(), "denied by mandate")
	require.Contains(t, err.Error(), "shell.exec.pty")
	require.Empty(t, created, "отказ до открытия сессии (§8.2)")

	// Явное разрешение shell.exec.pty — проходит; PTY-параметры доходят
	// до адаптера, в ответе — метаданные терминала.
	sshPTYMandateFixture(store)
	created = nil
	out, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "top", "cwd": "/srv/app", "pty": true,
		"terminal_cols": float64(120), "terminal_rows": float64(40),
	}))
	require.NoError(t, err)
	require.Contains(t, out, "pty: 120x40")
	require.Contains(t, out, "[target_handle: "+execTestMandate+"]")
	require.Len(t, created, 1)
	require.NotNil(t, created[0].execRequests[0].PTY)
	require.Equal(t, 120, created[0].execRequests[0].PTY.Cols)
	require.Equal(t, 40, created[0].execRequests[0].PTY.Rows)
	require.Contains(t, created[0].policy.AllowedOperations, agent.ExecutionOpExecPTY)
}

func TestExecutionRemoteSSHPTYDeniedOnLegacyWideMandate(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	// Легаси-мандат старой модели (широкий скоуп, без перечня операций) НЕ
	// даёт права на PTY: разрешение обязано быть явным (§4.3, fail-closed).
	store.mandates[execTestMandate] = workspace.Mandate{
		ID: execTestMandate, UserID: execTestUser, RunID: execTestRun,
		TargetID: execTestTarget, WorkspaceID: execTestWS,
		Status: workspace.MandateStatusActive, Limits: map[string]any{},
	}
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	_, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "top", "cwd": "/srv/app", "pty": true,
	}))
	require.Error(t, err)
	require.Contains(t, err.Error(), "denied by mandate")
	require.Contains(t, err.Error(), "shell.exec.pty")
	require.Empty(t, created)

	// Обычное исполнение на том же широком мандате работает как раньше.
	var createdAfter []*fakeSSHAdapter
	x.newAdapter = sshAdapterFactory(&createdAfter)
	_, err = x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "ls", "cwd": "/srv/app",
	}))
	require.NoError(t, err)
}

func TestExecutionRemotePTYCapabilityOnlyWithMandate(t *testing.T) {
	// Capability negotiation (§4.6): «pty» заявлена только когда среда И мандат
	// реально это позволяют (§4.3).
	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	decode := func(out string) map[string]any {
		var card map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &card))
		return card
	}
	caps := func(card map[string]any) []string {
		out := []string{}
		for _, item := range card["capabilities"].([]any) {
			out = append(out, item.(string))
		}
		return out
	}

	// Без мандата — без pty, с подсказкой как её открыть.
	card := decode(execPTYRun(t, x, agent.RemoteToolCall{
		ToolName:  agent.ExecutionToolTargetsCaps,
		Arguments: map[string]any{"target_id": execTestTarget, "workspace_id": execTestWS},
		UserID:    execTestUser, RunID: execTestRun, AgentID: "agent-1",
	}))
	require.NotContains(t, caps(card), execadapter.CapabilityPTY)
	require.Equal(t, agent.ExecutionOpExecPTY, card["pty_requires"])
	require.Equal(t, execadapter.ShellSemanticsPOSIX, card["shell_semantics"])

	// Мандат без shell.exec.pty — по-прежнему без pty.
	sshMandateFixture(store)
	card = decode(execPTYRun(t, x, agent.RemoteToolCall{
		ToolName:  agent.ExecutionToolTargetsCaps,
		Arguments: map[string]any{"target_id": execTestTarget, "workspace_id": execTestWS, "target_handle": execTestMandate},
		UserID:    execTestUser, RunID: execTestRun, AgentID: "agent-1",
	}))
	require.NotContains(t, caps(card), execadapter.CapabilityPTY)

	// Явное разрешение — pty заявлена, подсказка не нужна.
	sshPTYMandateFixture(store)
	card = decode(execPTYRun(t, x, agent.RemoteToolCall{
		ToolName:  agent.ExecutionToolTargetsCaps,
		Arguments: map[string]any{"target_id": execTestTarget, "workspace_id": execTestWS, "target_handle": execTestMandate},
		UserID:    execTestUser, RunID: execTestRun, AgentID: "agent-1",
	}))
	require.Contains(t, caps(card), execadapter.CapabilityPTY)
	require.NotContains(t, card, "pty_requires")
}

// execPTYRun — успешный вызов инструмента (иначе паника теста).
func execPTYRun(t *testing.T, x *executionRemote, call agent.RemoteToolCall) string {
	t.Helper()
	out, err := x.RunRemoteTool(context.Background(), call)
	require.NoError(t, err)
	return out
}

func TestExecutionRemoteWorkstationRefusesPTY(t *testing.T) {
	// Desktop Connector не предоставляет PTY (§4.6): отказ до исполнения,
	// без иллюзии идентичности возможностей (§20.14).
	store := newFakeExecutionRemoteStore()
	store.targets["ws-node-1"] = workspace.ExecutionTarget{
		ID: "ws-node-1", OwnerID: execTestUser, Name: "ноутбук",
		Type: workspace.TargetTypeWorkstation, Adapter: desktopTargetConnectorAdapter,
		Enabled: true, NodeID: "node-1",
	}
	local := &fakeRemoteLocal{out: "hello"}
	x := newTestExecutionRemote(store, local, nil, nil)

	_, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolExec,
		Arguments: map[string]any{
			"target_id": "ws-node-1", "command": "top", "pty": true,
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "pty is not supported")
	require.Empty(t, local.calls, "запрос к узлу не создавался")
}

// ---------------------------------------------------------------------------
// Фактические события среды (docs/uee-execution-control-fixes.md §6)
// ---------------------------------------------------------------------------

// findOutboxEvent — поиск события по типу и предикату данных (события одного
// типа различаются адресной стороной).
func findOutboxEvent(outbox *desktopTestOutbox, eventType string, match func(map[string]any) bool) *observation.Event {
	outbox.mu.Lock()
	defer outbox.mu.Unlock()
	for i := range outbox.events {
		if outbox.events[i].Type == eventType && match(outbox.events[i].Data) {
			return &outbox.events[i]
		}
	}
	return nil
}

// TestExecutionRemoteExecEmitsProcessAndGitFacts — SSH exec даёт process.* и
// git.* факты: аргументы маскируются (§6.3), вывод подтверждает SHA (§6.6).
func TestExecutionRemoteExecEmitsProcessAndGitFacts(t *testing.T) {
	outbox := &desktopTestOutbox{}
	SetExecutionEventSink(outbox)
	t.Cleanup(func() { SetExecutionEventSink(nil) })

	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	sshMandateFixture(store)
	x := newTestExecutionRemote(store, nil, func(cfg execadapter.SSHConfig) execadapter.Adapter {
		return &fakeSSHAdapter{cfg: cfg, execResult: execadapter.ExecResult{
			Stdout: "[main abcdef1] feat: add\n 1 file changed\n", ExitCode: 0,
		}}
	}, nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	call := sshCallFixture(agent.ExecutionToolExec, map[string]any{
		"command": "git commit -m msg", "cwd": "/srv/app",
	})
	call.OperationID = "op-fact-exec"
	out, err := x.RunRemoteTool(context.Background(), call)
	require.NoError(t, err)
	require.Contains(t, out, "exit_code=0")

	started, ok := outbox.find(execstream.TypeProcessStarted)
	require.True(t, ok, "process.started на границе SSH exec (§6.3)")
	require.Equal(t, execTestRun, started.Context.Run)
	require.Equal(t, "op-fact-exec", started.Data["operation_id"])
	require.Equal(t, "ssh_adapter", started.Data["source_component"])
	require.Equal(t, "adapter", started.Data["observation_method"])
	require.Equal(t, "confirmed", started.Data["observation_confidence"])
	require.Equal(t, "/srv/app", started.Data["working_directory"])

	exited, ok := outbox.find(execstream.TypeProcessExited)
	require.True(t, ok, "process.exited по результату exec")
	require.Equal(t, 0, exited.Data["exit_code"])

	commit, ok := outbox.find(execstream.TypeGitCommitCreated)
	require.True(t, ok, "git-команда фиксируется структурированно (§6.4)")
	require.Equal(t, "abcdef1", commit.Data["commit_sha"])
	require.Equal(t, "/srv/app", commit.Data["repository"])
	require.Equal(t, "adapter", commit.Data["observation_method"])
}

// TestExecutionRemoteTunnelEmitsNetworkFacts — туннель даёт network.* факты:
// запрос, открытие, соединения и закрытие (§6.5), связь — с мандатом.
func TestExecutionRemoteTunnelEmitsNetworkFacts(t *testing.T) {
	outbox := &desktopTestOutbox{}
	SetExecutionEventSink(outbox)
	t.Cleanup(func() { SetExecutionEventSink(nil) })

	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	portsForwardMandate(store, "restricted")
	echo := &echoForwardConn{}
	x := newTestExecutionRemote(store, nil, func(cfg execadapter.SSHConfig) execadapter.Adapter {
		return &fakeSSHAdapter{cfg: cfg, newForwardConn: echo.factory}
	}, nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	out, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolPortsForward, map[string]any{
		"remote_host": "db.internal", "remote_port": float64(5432), "purpose": "db",
	}))
	require.NoError(t, err)
	port := tunnelLocalPort(t, out)

	_, ok := outbox.find(execstream.TypeNetworkRequested)
	require.True(t, ok, "network.requested — попытка (§6.5)")
	created, ok := outbox.find(execstream.TypeNetworkForwardCreated)
	require.True(t, ok, "network.tunnel.created (§6.5)")
	require.Equal(t, "db.internal", created.Data["host"])
	require.Equal(t, 5432, created.Data["port"])
	require.Equal(t, "allowed", created.Data["decision"])
	require.Equal(t, "mandate.network_policy", created.Data["policy"])
	require.Equal(t, execTestMandate, created.Data["mandate_id"])

	conn, err := net.Dial("tcp", "127.0.0.1:"+port)
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.Write([]byte("ping"))
	require.NoError(t, err)
	buf := make([]byte, 4)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err = io.ReadFull(conn, buf)
	require.NoError(t, err)

	connected := findOutboxEvent(outbox, execstream.TypeNetworkConnectionObserved, func(data map[string]any) bool {
		return data["host"] == "db.internal"
	})
	require.NotNil(t, connected, "соединение через туннель — network.connected (§6.5)")
	require.Equal(t, "connected", connected.Data["result"])

	_, err = x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolSessionsClose, nil))
	require.NoError(t, err)
	closed, ok := outbox.find(execstream.TypeNetworkForwardClosed)
	require.True(t, ok, "network.tunnel.closed при закрытии (§6.5)")
	require.Equal(t, "db.internal", closed.Data["host"])
}

// TestExecutionRemoteTunnelDeniedEmitsNetworkFact — отказ политики —
// network.denied с решением, а не молчаливый сбой (§6.5).
func TestExecutionRemoteTunnelDeniedEmitsNetworkFact(t *testing.T) {
	outbox := &desktopTestOutbox{}
	SetExecutionEventSink(outbox)
	t.Cleanup(func() { SetExecutionEventSink(nil) })

	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	portsForwardMandate(store, "none")
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&[]*fakeSSHAdapter{}), nil)
	defer executionSessionRegistry.closeKey(context.Background(), executionSessionKey{targetID: execTestTarget, mandateID: execTestMandate})

	_, err := x.RunRemoteTool(context.Background(), sshCallFixture(agent.ExecutionToolPortsForward, map[string]any{
		"remote_host": "db.internal", "remote_port": float64(5432), "purpose": "db",
	}))
	require.Error(t, err)

	denied, ok := outbox.find(execstream.TypeNetworkDenied)
	require.True(t, ok, "network.denied (§6.5)")
	require.Equal(t, "denied", denied.Data["decision"])
	require.Equal(t, "mandate.network_access", denied.Data["policy"])
	require.Equal(t, "db.internal", denied.Data["host"])
	require.Equal(t, 5432, denied.Data["port"])
}

// TestExecutionRemoteFileFacts — файловые операции SSH дают file.* факты:
// создание/изменение/отказ; содержимое в событие не попадает (§6.2).
func TestExecutionRemoteFileFacts(t *testing.T) {
	outbox := &desktopTestOutbox{}
	SetExecutionEventSink(outbox)
	t.Cleanup(func() { SetExecutionEventSink(nil) })

	store := newFakeExecutionRemoteStore()
	sshExecutionFixture(store)
	mandate := sshMandateFixture(store)
	mandate.Limits["allowed_operations"] = []any{"files.write"}
	store.mandates[execTestMandate] = mandate
	var created []*fakeSSHAdapter
	x := newTestExecutionRemote(store, nil, sshAdapterFactory(&created), nil)
	defer executionSessionRegistry.closeByMandate(context.Background(), execTestMandate)

	call := sshCallFixture(agent.ExecutionToolFilesWrite, map[string]any{
		"path": "/srv/app/main.go", "content": "package main\n",
	})
	call.OperationID = "op-fact-file"
	_, err := x.RunRemoteTool(context.Background(), call)
	require.NoError(t, err)

	createdEv, ok := outbox.find(execstream.TypeFileCreated)
	require.True(t, ok, "запись нового файла — file.created (§6.2)")
	require.Equal(t, "/srv/app/main.go", createdEv.Data["path"])
	require.NotContains(t, fmt.Sprint(createdEv.Data), "package main", "содержимое не попадает в событие")
	require.Equal(t, false, createdEv.Data["diff_stored"], "diff-store отсутствует — честная пометка (§6.2)")
	require.Equal(t, "operation://op-fact-file", createdEv.Data["diff_ref"])

	// Отказ политики для файла без права — file.access_denied (§6.2).
	denyCall := sshCallFixture(agent.ExecutionToolFilesRead, map[string]any{"path": "/srv/app/secret.env"})
	denyCall.OperationID = "op-fact-deny"
	_, err = x.RunRemoteTool(context.Background(), denyCall)
	require.Error(t, err, "files.read вне allowed_operations мандата")
	denied, ok := outbox.find(execstream.TypeFileAccessDenied)
	require.True(t, ok, "отказ доступа к файлу — file.access_denied (§6.2)")
	require.Equal(t, "/srv/app/secret.env", denied.Data["path"])
	require.Equal(t, "warning", denied.Data["severity"])
}
