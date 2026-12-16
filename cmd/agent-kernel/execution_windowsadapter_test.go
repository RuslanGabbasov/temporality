package main

// Тесты Windows-адаптера (docs/unified-execution-enviroment.md §4.4) поверх
// Desktop Connector: маршрутизация windows-среды через tool request → узел,
// PowerShell-семантика команд (метаданные и ш-стильные предупреждения), пути
// Windows (§10.3: разделители, регистр), отказ PTY/прочего неподдерживаемого
// и честный capability negotiation (§4.6).

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/agent/execadapter"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// Фейки
// ---------------------------------------------------------------------------

// execWindowsFakeStore — реестр сред/мандатов + очередь tool request узла
// (мок execWindowsRuntime): запрос «завершается» немедленно готовым результатом.
type execWindowsFakeStore struct {
	*fakeExecutionRemoteStore

	mu       sync.Mutex
	nodes    map[string]workspace.DesktopExecutionNode
	requests map[string]workspace.DesktopToolRequest
	result   workspace.DesktopToolResult
	inserted []workspace.DesktopToolRequest
	updated  []string
}

func newExecWindowsFakeStore() *execWindowsFakeStore {
	exitCode := 0
	return &execWindowsFakeStore{
		fakeExecutionRemoteStore: newFakeExecutionRemoteStore(),
		nodes:                    map[string]workspace.DesktopExecutionNode{},
		requests:                 map[string]workspace.DesktopToolRequest{},
		result: workspace.DesktopToolResult{
			Status: desktopExecStatusCompleted, Output: "node output", ExitCode: &exitCode,
		},
	}
}

func (f *execWindowsFakeStore) GetExecutionNode(_ context.Context, id string) (workspace.DesktopExecutionNode, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	node, ok := f.nodes[id]
	if !ok {
		return workspace.DesktopExecutionNode{}, workspace.ErrNotFound
	}
	return node, nil
}

func (f *execWindowsFakeStore) InsertToolRequest(_ context.Context, req workspace.DesktopToolRequest) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.requests[req.RequestID]; exists {
		return false, nil
	}
	f.requests[req.RequestID] = req
	f.inserted = append(f.inserted, req)
	return true, nil
}

func (f *execWindowsFakeStore) GetToolRequest(_ context.Context, requestID string) (workspace.DesktopToolRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.requests[requestID]
	if !ok {
		return workspace.DesktopToolRequest{}, workspace.ErrNotFound
	}
	// «Узел» завершает запрос сразу: терминальный статус + результат.
	row.Status = f.result.Status
	result := f.result
	row.Result = &result
	f.requests[requestID] = row
	return row, nil
}

func (f *execWindowsFakeStore) UpdateToolRequestStatus(_ context.Context, requestID, status string,
	_ *time.Time, _ *workspace.DesktopToolResult) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updated = append(f.updated, requestID+":"+status)
	row, ok := f.requests[requestID]
	if !ok {
		return false, nil
	}
	row.Status = status
	f.requests[requestID] = row
	return true, nil
}

// execWindowsInsertedArgs — аргументы первого запроса к узлу.
func (f *execWindowsFakeStore) insertedArgs(t *testing.T) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Len(t, f.inserted, 1)
	args := map[string]any{}
	require.NoError(t, json.Unmarshal(f.inserted[0].Arguments, &args))
	return args
}

// ---------------------------------------------------------------------------
// Фикстуры
// ---------------------------------------------------------------------------

const (
	execWindowsTarget    = "win-1"
	execWindowsWorkspace = "ws-win-1"
	execWindowsNode      = "node-7"
)

// execWindowsFixture — windows-среда: target (adapter=windows) + узел с ОС
// windows + рабочая область с Windows-путями + явный мандат (§6.2).
func execWindowsFixture(store *execWindowsFakeStore) workspace.Mandate {
	store.targets[execWindowsTarget] = workspace.ExecutionTarget{
		ID: execWindowsTarget, OwnerID: execTestUser, Name: "студия",
		Type: workspace.TargetTypeWorkstation, Adapter: workspace.AdapterWindows,
		TrustLevel: workspace.TrustLevelStandard, Enabled: true, NodeID: execWindowsNode,
	}
	store.nodes[execWindowsNode] = workspace.DesktopExecutionNode{
		ID: execWindowsNode, Owner: execTestUser, OS: "windows", ClientVersion: "1.0",
	}
	store.workspaces[execWindowsWorkspace] = workspace.ExecutionWorkspace{
		ID: execWindowsWorkspace, TargetID: execWindowsTarget, OwnerID: execTestUser,
		Name: "app", Kind: workspace.WorkspaceKindDirectory, RootPath: `C:\Work\App`,
	}
	mandate := workspace.Mandate{
		ID: execTestMandate, UserID: execTestUser, RunID: execTestRun,
		Subject: "agent-1", TargetID: execWindowsTarget, WorkspaceID: execWindowsWorkspace,
		IssuedBy: execTestUser, Status: workspace.MandateStatusActive,
		Limits: map[string]any{
			"allowed_operations": []any{"shell.exec", "files.read", "files.write", "files.list", "artifact.transfer"},
			"allowed_paths":      []any{`C:\Work\App`},
		},
	}
	store.mandates[mandate.ID] = mandate
	return mandate
}

func execWindowsCall(toolName string, args map[string]any) agent.RemoteToolCall {
	if args == nil {
		args = map[string]any{}
	}
	if _, ok := args["target_handle"]; !ok {
		args["target_handle"] = execTestMandate
	}
	args["target_id"] = execWindowsTarget
	args["workspace_id"] = execWindowsWorkspace
	return agent.RemoteToolCall{
		ToolName: toolName, Arguments: args,
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	}
}

func newExecWindowsRemote(store *execWindowsFakeStore) *executionRemote {
	return newExecutionRemote(executionRemoteDeps{
		store: store,
		log:   executionTestLogger(),
	})
}

// ---------------------------------------------------------------------------
// Маршрутизация и PowerShell-семантика (§4.4)
// ---------------------------------------------------------------------------

func TestExecWindowsRoutesThroughNodeWithPowerShell(t *testing.T) {
	store := newExecWindowsFakeStore()
	execWindowsFixture(store)
	x := newExecWindowsRemote(store)

	out, err := x.RunRemoteTool(context.Background(), execWindowsCall(agent.ExecutionToolExec, map[string]any{
		"command": "Get-ChildItem", "cwd": `C:\Work\App`,
	}))
	require.NoError(t, err)
	// Единый контракт НЕ притворяется, что это sh (§4.4): семантика и ОС
	// зафиксированы в выводе.
	require.Contains(t, out, "shell_semantics: "+execadapter.ShellSemanticsPowerShell)
	require.Contains(t, out, "os: windows")
	require.Contains(t, out, "exit_code=0")
	require.Contains(t, out, "node output")
	require.Contains(t, out, "[target_handle: "+execTestMandate+"]")

	// Запрос ушёл существующим путём «tool request → узел» с явным вызовом
	// PowerShell; параллельного протокола нет (§5.5).
	require.Len(t, store.inserted, 1)
	row := store.inserted[0]
	require.Equal(t, "shell", row.ToolID)
	require.Equal(t, localExecToolVersion, row.ToolVersion)
	require.Equal(t, execWindowsNode, row.NodeID)
	require.Equal(t, execTestRun, row.RunID)
	require.Equal(t, execTestMandate, row.MandateID)
	args := store.insertedArgs(t)
	require.Equal(t, "powershell -NoProfile -NonInteractive -Command 'Get-ChildItem'", args["command"])
	require.Equal(t, `C:\Work\App`, args["cwd"])
}

func TestExecWindowsShellStyleNotes(t *testing.T) {
	store := newExecWindowsFakeStore()
	execWindowsFixture(store)
	x := newExecWindowsRemote(store)

	// sh-синтаксис молча не интерпретируется и не «переводится»: команда
	// исполняется как PowerShell-скрипт ровно в написанном виде, а ш-стильные
	// конструкции фиксируются предупреждениями (§4.4).
	out, err := x.RunRemoteTool(context.Background(), execWindowsCall(agent.ExecutionToolExec, map[string]any{
		"command": "echo a && echo b",
	}))
	require.NoError(t, err)
	require.Contains(t, out, "note: ")
	require.Contains(t, out, "'&&'/'||' are sh-style")
	require.Contains(t, out, "shell_semantics: "+execadapter.ShellSemanticsPowerShell)
	args := store.insertedArgs(t)
	require.Equal(t, "powershell -NoProfile -NonInteractive -Command 'echo a && echo b'", args["command"],
		"команда не переписывается и не экранируется под sh")

	// sh-экранирование одинарной кавычки ('\''') — тоже ш-стиль.
	store = newExecWindowsFakeStore()
	execWindowsFixture(store)
	x = newExecWindowsRemote(store)
	out, err = x.RunRemoteTool(context.Background(), execWindowsCall(agent.ExecutionToolExec, map[string]any{
		"command": `echo 'it'\''s'`,
	}))
	require.NoError(t, err)
	require.Contains(t, out, `'\'' is sh-style quote escaping`)

	// PowerShell-кавычки ('' внутри одинарных) — норма, без предупреждений.
	store = newExecWindowsFakeStore()
	execWindowsFixture(store)
	x = newExecWindowsRemote(store)
	out, err = x.RunRemoteTool(context.Background(), execWindowsCall(agent.ExecutionToolExec, map[string]any{
		"command": `Write-Output 'it''s'`,
	}))
	require.NoError(t, err)
	require.NotContains(t, out, "note: ")
}

// ---------------------------------------------------------------------------
// Пути Windows (§10.3)
// ---------------------------------------------------------------------------

func TestExecWindowsFileOpsPaths(t *testing.T) {
	store := newExecWindowsFakeStore()
	execWindowsFixture(store)
	x := newExecWindowsRemote(store)

	// Разделители и регистр не различаются (§10.3, case-insensitive FS):
	// запрос в другом регистре с прямыми слэшами проходит границы мандата.
	out, err := x.RunRemoteTool(context.Background(), execWindowsCall(agent.ExecutionToolFilesRead, map[string]any{
		"path": `c:/work/app/notes.txt`,
	}))
	require.NoError(t, err)
	require.Contains(t, out, "node output")
	args := store.insertedArgs(t)
	require.Equal(t, "read", args["action"])
	// Каноничная форма пути Windows отражена в запросе к узлу (§10.3).
	require.Equal(t, `C:\work\app\notes.txt`, args["path"])

	// Запись отвечает каноничным путём Windows.
	store = newExecWindowsFakeStore()
	execWindowsFixture(store)
	x = newExecWindowsRemote(store)
	out, err = x.RunRemoteTool(context.Background(), execWindowsCall(agent.ExecutionToolFilesWrite, map[string]any{
		"path": `C:\Work\App\main.ps1`, "content": "package main",
	}))
	require.NoError(t, err)
	require.Contains(t, out, "written 12 bytes to "+`C:\Work\App\main.ps1`)

	// list_files показывает каноничный путь (оба разделителя приняты).
	store = newExecWindowsFakeStore()
	execWindowsFixture(store)
	x = newExecWindowsRemote(store)
	out, err = x.RunRemoteTool(context.Background(), execWindowsCall(agent.ExecutionToolFilesList, map[string]any{
		"path": "C:/Work/App",
	}))
	require.NoError(t, err)
	require.Contains(t, out, "path: "+`C:\Work\App`)
}

func TestExecWindowsPathsRespectMandateBoundaries(t *testing.T) {
	for _, path := range []string{
		`C:\Work\App2\leak.txt`,        // граница сегмента: App2 не внутри App
		`D:\Other\file.txt`,            // другой диск
		`C:\Work\App\..\App\..\secret`, // обход через ..
		`\\server\share\file.txt`,      // UNC вне области путей воркспейса
		`relative\file.txt`,            // относительный путь
	} {
		store := newExecWindowsFakeStore()
		execWindowsFixture(store)
		x := newExecWindowsRemote(store)
		_, err := x.RunRemoteTool(context.Background(), execWindowsCall(agent.ExecutionToolFilesRead, map[string]any{
			"path": path,
		}))
		require.Error(t, err, path)
		// Отказ — на слое мандата или адаптерной политики (§8.2): оба
		// fail-closed и сверяют пути с семантикой Windows (§10.3).
		require.Contains(t, err.Error(), "denied", path)
		require.Empty(t, store.inserted, path)
	}
}

func TestExecWindowsPathHelpers(t *testing.T) {
	// Каноничная форма (§10.3): оба разделителя, буква диска в верхнем регистре.
	form, err := execWindowsPathForm(`c:/work/app/`)
	require.NoError(t, err)
	require.Equal(t, `C:\work\app`, form)
	form, err = execWindowsPathForm(`C:\`)
	require.NoError(t, err)
	require.Equal(t, `C:\`, form)
	form, err = execWindowsPathForm(`C:\work\.\app\sub\.`)
	require.NoError(t, err)
	require.Equal(t, `C:\work\app\sub`, form)

	for _, bad := range []string{"", "work/app", `..\x`, `C:\work\..\app`, `\\server\share`, "C:relative", "C:\\a\\" + "\x00" + "b"} {
		_, err := execWindowsPathForm(bad)
		require.Error(t, err, bad)
	}

	// Свёртка для сравнений: регистр и разделители не различаются.
	require.Equal(t, "c:/work/app", execWindowsPathFold(`C:\Work\App\`))
	require.Equal(t, "c:/work/app", execWindowsPathFold("c:/work/app"))
	require.True(t, execWindowsPathWithin("c:/work/app/src/main.ps1", "c:/work/app"))
	require.False(t, execWindowsPathWithin("c:/work/app2/x", "c:/work/app"))

	// Политика: fail-closed, но с семантикой путей Windows (§10.3).
	policy := execadapter.PolicyView{
		AllowedOperations: []string{execadapter.OperationFilesRead},
		AllowedPaths:      []string{`C:\Work\App`},
		DeniedPaths:       []string{`c:\work\app\.env`},
	}
	require.NoError(t, execWindowsCheckOperation(policy, execadapter.OperationFilesRead, `c:\WORK\app\src\x.go`))
	require.ErrorIs(t, execWindowsCheckOperation(policy, execadapter.OperationFilesRead, `C:\Work\App\.env`),
		execadapter.ErrDenied)
	require.ErrorIs(t, execWindowsCheckOperation(policy, execadapter.OperationFilesRead, `C:\Work\App\..\leak`),
		execadapter.ErrDenied)
	// Операция вне перечня — отказ (как у CheckOperation).
	require.ErrorIs(t, execWindowsCheckOperation(policy, execadapter.OperationFilesWrite, `C:\Work\App\x`),
		execadapter.ErrDenied)
}

// ---------------------------------------------------------------------------
// Capability negotiation (§4.6): отказ PTY и прочего неподдерживаемого
// ---------------------------------------------------------------------------

func TestExecWindowsRefusesPTYAndUnsupportedOperations(t *testing.T) {
	// Даже мандат с shell.exec.pty не «включает» PTY на среде без него (§4.6).
	store := newExecWindowsFakeStore()
	mandate := execWindowsFixture(store)
	mandate.Limits["allowed_operations"] = []any{"shell.exec", "shell.exec.pty", "process.terminate", "ports.forward"}
	store.mandates[mandate.ID] = mandate
	x := newExecWindowsRemote(store)

	_, err := x.RunRemoteTool(context.Background(), execWindowsCall(agent.ExecutionToolExec, map[string]any{
		"command": "top", "pty": true,
	}))
	require.Error(t, err)
	require.Contains(t, err.Error(), "pty is not supported")
	require.Contains(t, err.Error(), "§4.6")

	_, err = x.RunRemoteTool(context.Background(), execWindowsCall(agent.ExecutionToolProcessesTerm, map[string]any{
		"pid": float64(42),
	}))
	require.Error(t, err)
	require.Contains(t, err.Error(), "process.terminate is not supported")

	_, err = x.RunRemoteTool(context.Background(), execWindowsCall(agent.ExecutionToolPortsForward, map[string]any{
		"remote_host": "db.internal", "remote_port": float64(5432), "purpose": "db",
	}))
	require.Error(t, err)
	require.Contains(t, err.Error(), "port forwarding is not supported")

	require.Empty(t, store.inserted, "неподдерживаемые операции не создают запросов узлу")
}

func TestExecWindowsCapabilitiesNegotiation(t *testing.T) {
	store := newExecWindowsFakeStore()
	execWindowsFixture(store)
	x := newExecWindowsRemote(store)

	out, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolTargetsCaps,
		Arguments: map[string]any{
			"target_id": execWindowsTarget, "workspace_id": execWindowsWorkspace, "target_handle": execTestMandate,
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	var card map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &card))
	// §4.4: get_capabilities честно сообщает семантику оболочки и ОС.
	require.Equal(t, "windows", card["os"])
	require.Equal(t, execadapter.ShellSemanticsPowerShell, card["shell_semantics"])
	caps := []string{}
	for _, item := range card["capabilities"].([]any) {
		caps = append(caps, item.(string))
	}
	require.Contains(t, caps, execadapter.OperationExec)
	require.Contains(t, caps, execadapter.CapabilityPowerShell)
	require.NotContains(t, caps, execadapter.CapabilityPTY, "PTY не поддерживается windows-адаптером")
	require.NotContains(t, caps, execadapter.OperationPortsForward)

	// Сам список возможностей адаптера — тот же честный словарь.
	require.Equal(t, execWindowsCapabilities(), caps)
}

func TestExecWindowsNodeOSMismatch(t *testing.T) {
	// Платформа узла проверяется (§4.4): не-Windows узел — честный отказ,
	// а не иллюзия идентичности сред.
	store := newExecWindowsFakeStore()
	execWindowsFixture(store)
	node := store.nodes[execWindowsNode]
	node.OS = "macos"
	store.nodes[execWindowsNode] = node
	x := newExecWindowsRemote(store)

	_, err := x.RunRemoteTool(context.Background(), execWindowsCall(agent.ExecutionToolExec, map[string]any{
		"command": "Get-ChildItem",
	}))
	require.Error(t, err)
	require.Contains(t, err.Error(), "not windows")
	require.Empty(t, store.inserted)
}

func TestExecWindowsInspectEnvironment(t *testing.T) {
	store := newExecWindowsFakeStore()
	execWindowsFixture(store)
	x := newExecWindowsRemote(store)

	info := x.execWindowsInspectEnvironment(context.Background(), store.targets[execWindowsTarget])
	require.Equal(t, "windows", info.OS)
	require.Equal(t, execadapter.ShellSemanticsPowerShell, info.ShellSemantics)
	require.Equal(t, execWindowsNode, info.Hostname)
	require.Equal(t, execTestUser, info.User)

	// Карточка inspect несёт те же честные сведения (§4.4).
	out, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName:  agent.ExecutionToolTargetsInspect,
		Arguments: map[string]any{"target_id": execWindowsTarget},
		UserID:    execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	require.Contains(t, out, `"shell_semantics":"powershell"`)
	require.Contains(t, out, `"os":"windows"`)
}

func TestExecWindowsAdapterKindRegistered(t *testing.T) {
	// Словарь адаптеров реестра (§4.1–4.4): windows — валидный вид адаптера.
	require.True(t, workspace.ValidExecutionAdapter(workspace.AdapterWindows))
	require.True(t, workspace.ValidExecutionAdapter(workspace.AdapterSSH))
	require.True(t, workspace.ValidExecutionAdapter(workspace.AdapterDesktopConnector))
	require.True(t, workspace.ValidExecutionAdapter(workspace.AdapterNative))
	require.False(t, workspace.ValidExecutionAdapter("winrm"))
	require.True(t, execWindowsIsTarget(workspace.ExecutionTarget{Adapter: workspace.AdapterWindows}))
	require.False(t, execWindowsIsTarget(workspace.ExecutionTarget{Adapter: workspace.AdapterSSH}))
	require.NotEmpty(t, strings.TrimSpace(workspace.AdapterWindows))
}
