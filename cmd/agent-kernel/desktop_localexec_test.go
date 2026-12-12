package main

// Тесты моста локального исполнения (§5 плана UX): канонический Tool Request
// узла, ожидание терминала и нормализация результата в ответ инструмента.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

// fakeLocalExecStore — минимальный desktopRuntimeStore для моста.
type fakeLocalExecStore struct {
	nodes    []workspace.DesktopExecutionNode
	request  workspace.DesktopToolRequest
	status   string
	result   *workspace.DesktopToolResult
	inserted bool
	updated  []string
}

func (f *fakeLocalExecStore) UpsertExecutionNode(context.Context, workspace.DesktopExecutionNode) (bool, error) {
	return false, nil
}

func (f *fakeLocalExecStore) GetExecutionNode(context.Context, string) (workspace.DesktopExecutionNode, error) {
	return workspace.DesktopExecutionNode{}, workspace.ErrNotFound
}

func (f *fakeLocalExecStore) ListExecutionNodes(_ context.Context, owner string) ([]workspace.DesktopExecutionNode, error) {
	out := []workspace.DesktopExecutionNode{}
	for _, node := range f.nodes {
		if node.Owner == owner {
			out = append(out, node)
		}
	}
	return out, nil
}

func (f *fakeLocalExecStore) RevokeExecutionNode(context.Context, string) error { return nil }

func (f *fakeLocalExecStore) TouchNodeHeartbeat(context.Context, string, time.Time) error {
	return nil
}

func (f *fakeLocalExecStore) InsertToolRequest(_ context.Context, req workspace.DesktopToolRequest) (bool, error) {
	f.request = req
	f.inserted = true
	return true, nil
}

func (f *fakeLocalExecStore) GetToolRequest(context.Context, string) (workspace.DesktopToolRequest, error) {
	row := f.request
	row.Status = f.status
	row.Result = f.result
	return row, nil
}

func (f *fakeLocalExecStore) ListToolRequests(context.Context, workspace.DesktopToolRequestFilter) ([]workspace.DesktopToolRequest, error) {
	return nil, nil
}

func (f *fakeLocalExecStore) UpdateToolRequestStatus(_ context.Context, _, status string, _ *time.Time, result *workspace.DesktopToolResult) (bool, error) {
	f.updated = append(f.updated, status)
	f.status = status
	if result != nil {
		f.result = result
	}
	return true, nil
}

func localExecFixture() *fakeLocalExecStore {
	return &fakeLocalExecStore{
		nodes: []workspace.DesktopExecutionNode{
			{ID: "node-1", Owner: "alice"},
		},
		status: desktopExecStatusCompleted,
		result: &workspace.DesktopToolResult{Status: desktopExecStatusCompleted, ExitCode: localIntPtr(0), Output: "hello"},
	}
}

func localIntPtr(v int) *int { return &v }

func TestLocalExecToolRequestRoundTrip(t *testing.T) {
	store := localExecFixture()
	x := newDesktopLocalExec(store)
	x.poll = 5 * time.Millisecond

	out, err := x.runLocal(context.Background(), "alice", "proj-1", "shell", map[string]any{"command": "echo hello"}, "op-1", "run-1")
	require.NoError(t, err)
	require.Equal(t, "exit_code=0\nhello", out)
	require.True(t, store.inserted)
	// Ран-владелец доезжает до запроса: события инструмента привязываются к
	// трейсу рана (context.run).
	require.Equal(t, "run-1", store.request.RunID)
	// Каноника: запрос несёт тот же payload_hash, что вычисляет сервер (§5.3).
	expected, err := desktopExecComputeHash("shell", localExecToolVersion, map[string]any{"command": "echo hello"}, nil)
	require.NoError(t, err)
	require.Equal(t, expected, store.request.PayloadHash)
	require.Equal(t, "shell", store.request.ToolID)
	require.Equal(t, "node-1", store.request.NodeID)
	// operationID делает id запроса детерминированным: повтор активности
	// склеивается идемпотентной вставкой и не исполняет инструмент дважды (§5.3).
	require.Equal(t, "req-op-1", store.request.RequestID)
	require.Equal(t, "op-1", store.request.OperationID)
}

func TestLocalExecCancellationStopsTheRequest(t *testing.T) {
	store := localExecFixture()
	store.status = desktopExecStatusRunning
	x := newDesktopLocalExec(store)
	x.poll = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(15 * time.Millisecond)
		cancel()
	}()
	_, err := x.runLocal(ctx, "alice", "", "shell", map[string]any{"command": "sleep 30"}, "", "")
	require.Error(t, err)
	require.Contains(t, store.updated, desktopExecStatusCancelled)
}

func TestLocalExecDeniedResultIsAnError(t *testing.T) {
	store := localExecFixture()
	store.status = desktopExecStatusDenied
	store.result = &workspace.DesktopToolResult{Status: desktopExecStatusDenied, Output: "policy"}
	x := newDesktopLocalExec(store)
	x.poll = 5 * time.Millisecond

	_, err := x.runLocal(context.Background(), "alice", "", "shell", map[string]any{"command": "rm -rf /"}, "", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "denied")
}

func TestLocalExecRequiresANode(t *testing.T) {
	x := newDesktopLocalExec(&fakeLocalExecStore{})
	_, err := x.runLocal(context.Background(), "alice", "", "shell", map[string]any{"command": "ls"}, "", "")
	require.Error(t, err)

	// Без узла инструменты не предлагаются модели вовсе.
	require.Nil(t, buildLocalExecTools(&fakeLocalExecStore{}, "alice", ""))
}

func TestLocalExecApprovalFlipsTheRequest(t *testing.T) {
	store := newDesktopTestStore()
	server := newDesktopTestServer(t, store, "")
	d := server.api
	rt := d.desktopRuntime()
	row := workspace.DesktopToolRequest{RequestID: "req-x", UserID: "alice", Status: desktopExecStatusAuthorized}
	inserted, err := rt.InsertToolRequest(context.Background(), row)
	require.NoError(t, err)
	require.True(t, inserted)

	// Строка без awaiting_human — не запрос разрешения локального исполнения.
	require.False(t, d.closeLocalExecApproval(context.Background(), workspace.HumanRequest{RunID: "req-x"}, "approve"))

	// approve возвращает запрос в очередь узла (повторный запуск с решением).
	_, err = rt.UpdateToolRequestStatus(context.Background(), "req-x", desktopExecStatusAwaiting, nil, nil)
	require.NoError(t, err)
	require.True(t, d.closeLocalExecApproval(context.Background(), workspace.HumanRequest{RunID: "req-x"}, "approve"))
	got, err := rt.GetToolRequest(context.Background(), "req-x")
	require.NoError(t, err)
	require.Equal(t, desktopExecStatusAuthorized, got.Status)

	// Отказ закрывает запрос терминально — узел его не выполнит.
	_, err = rt.UpdateToolRequestStatus(context.Background(), "req-x", desktopExecStatusAwaiting, nil, nil)
	require.NoError(t, err)
	require.True(t, d.closeLocalExecApproval(context.Background(), workspace.HumanRequest{RunID: "req-x"}, "reject"))
	got, err = rt.GetToolRequest(context.Background(), "req-x")
	require.NoError(t, err)
	require.Equal(t, desktopExecStatusDenied, got.Status)

	// Неизвестный RunID — обычный HITL, не локальное исполнение.
	require.False(t, d.closeLocalExecApproval(context.Background(), workspace.HumanRequest{RunID: "nope"}, "approve"))
}

func TestDesktopToolRequestAwaitingCarriesSupervisorRisk(t *testing.T) {
	// awaiting_human от узла поднимает карточку HITL (§5.2 шаг 5); оценка
	// риска супервайзера из тела стрима доезжает до контекста карточки.
	server, _, store, sink := newDesktopExecTestServer(t)
	desktopExecRegisterNode(t, server, "node-1")

	body := desktopExecTestReq{RequestID: "req-1", NodeID: "node-1", ArgsJSON: `{"command":"npm run dev"}`}.body(t)
	status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status, resp)

	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-1/stream",
		`{"stream":"status","chunk":"awaiting_human","risk":{"level":"R2","flags":["side_effects","production"],"reasons":["tool: tool 'shell' performs exec operation","policy: команда вне allowlist"]}}`)
	require.Equal(t, 200, status, resp)
	require.Contains(t, resp, `"status":"awaiting_human"`)

	store.mu.Lock()
	rows := append([]*workspace.HumanRequest(nil), store.human...)
	store.mu.Unlock()
	require.Len(t, rows, 1)
	require.Equal(t, "hreq-req-1", rows[0].ID)
	require.Equal(t, "command=npm run dev\nSupervisor: оценка риска: R2; факторы: side_effects, production; "+
		"tool: tool 'shell' performs exec operation; policy: команда вне allowlist", rows[0].Context)
	require.Contains(t, sink.types(), "human.requested")

	// Старый клиент без risk — контекст карточки не меняется.
	body = desktopExecTestReq{RequestID: "req-2", NodeID: "node-1", ArgsJSON: `{"command":"ls"}`}.body(t)
	status, resp = desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", body)
	require.Equal(t, 201, status, resp)
	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/req-2/stream",
		`{"stream":"status","chunk":"awaiting_human"}`)
	require.Equal(t, 200, status, resp)

	store.mu.Lock()
	rows = append([]*workspace.HumanRequest(nil), store.human...)
	store.mu.Unlock()
	require.Len(t, rows, 2)
	require.Equal(t, "command=ls", rows[1].Context)
}

func TestDesktopRiskSummaryClipsAndCaps(t *testing.T) {
	require.Equal(t, "", desktopRiskSummary(nil))

	long := strings.Repeat("д", 200)
	summary := desktopRiskSummary(&desktopExecRiskReport{
		Level:   " R3 ",
		Flags:   []string{"side_effects", " "},
		Reasons: []string{"", long, "tail"},
	})
	require.Contains(t, summary, "Supervisor: оценка риска: R3")
	require.Contains(t, summary, "факторы: side_effects")
	require.NotContains(t, summary, "факторы: side_effects, ")
	require.True(t, strings.Contains(summary, strings.Repeat("д", 140)+"…"))
	require.False(t, strings.Contains(summary, strings.Repeat("д", 141)))
	require.Contains(t, summary, "tail")

	// Основания капятся шестью — седьмое не попадает в сводку.
	summary = desktopRiskSummary(&desktopExecRiskReport{
		Level:   "R1",
		Reasons: []string{"r1", "r2", "r3", "r4", "r5", "r6", "r7"},
	})
	require.Contains(t, summary, "r6")
	require.NotContains(t, summary, "r7")
}

func TestLocalExecRequestIDsAreURLSafe(t *testing.T) {
	// id запроса живёт в путях API (/tool-requests/{id}/result|cancel|stream):
	// слеши ломают маршрутизацию — результат не доходит и запрос виснет.
	raw := "bgtask-64812e0f757fd63d51a2c8984552c9b6-run/turn/01/call_9ba1d3bb9b534bcba3e19697"
	id := desktopExecSafeID(raw)
	require.NotContains(t, id, "/")
	require.Equal(t, id, desktopExecSafeID(raw)) // детерминировано — повторы склеиваются
	require.LessOrEqual(t, len(id), 120)
	// Короткий id сохраняется читаемым.
	require.Equal(t, "op-1", desktopExecSafeID("op-1"))
}

func TestLocalExecPicksTheFreshestNode(t *testing.T) {
	older := time.Now().Add(-time.Hour)
	newer := time.Now()
	store := &fakeLocalExecStore{nodes: []workspace.DesktopExecutionNode{
		{ID: "node-old", Owner: "alice", LastSeenAt: &older},
		{ID: "node-new", Owner: "alice", LastSeenAt: &newer},
	}}
	x := newDesktopLocalExec(store)
	node, err := x.pickNode(context.Background(), "alice")
	require.NoError(t, err)
	// Старые регистрации после переустановок не должны принимать запросы.
	require.Equal(t, "node-new", node.ID)
}

func TestLocalExecToolsMapToRuntimeContracts(t *testing.T) {
	tools := buildLocalExecTools(localExecFixture(), "alice", "proj-1")
	// §12.2: модель-видимый набор — только local_shell (docker/compose/http/
	// files доступны через shell-команды).
	require.Len(t, tools, 1)
	require.Equal(t, "local_shell", tools[0].def.Name)
	require.Equal(t, "command", tools[0].def.Parameters["required"].([]string)[0])
	props := tools[0].def.Parameters["properties"].(map[string]any)
	require.Contains(t, props, "cwd")
	// Агентское имя и канонический tool_id — существующий контракт
	// Local Runtime (параллельный протокол не создаётся, §5.2).
	require.Equal(t, "shell", agent.LocalExecToolID(tools[0].def.Name))
}

func TestLocalExecToolRequestCarriesCwd(t *testing.T) {
	store := localExecFixture()
	x := newDesktopLocalExec(store)
	x.poll = 5 * time.Millisecond

	args := map[string]any{"command": "git status", "cwd": "/work/proj"}
	_, err := x.runLocal(context.Background(), "alice", "proj-1", "shell", args, "op-2", "")
	require.NoError(t, err)
	// `cwd` не отбрасывается: он же каноническое working_directory запроса —
	// payload_hash покрывает оба поля (§12.1).
	require.Equal(t, "/work/proj", store.request.WorkingDirectory)
	wd := "/work/proj"
	expected, err := desktopExecComputeHash("shell", localExecToolVersion, args, &wd)
	require.NoError(t, err)
	require.Equal(t, expected, store.request.PayloadHash)

	// Некорректный cwd — понятный отказ без создания запроса.
	_, err = x.runLocal(context.Background(), "alice", "proj-1", "shell", map[string]any{"command": "ls", "cwd": 42}, "", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "cwd")
}
