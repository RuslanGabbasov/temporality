package main

// Тесты моста локального исполнения (§5 плана UX): канонический Tool Request
// узла, ожидание терминала и нормализация результата в ответ инструмента.

import (
	"context"
	"encoding/json"
	"fmt"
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

func (f *fakeLocalExecStore) GetExecutionNode(_ context.Context, id string) (workspace.DesktopExecutionNode, error) {
	for _, node := range f.nodes {
		if node.ID == id {
			return node, nil
		}
	}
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

func (f *fakeLocalExecStore) RevokeExecutionNode(context.Context, string) error    { return nil }
func (f *fakeLocalExecStore) ReinstateExecutionNode(context.Context, string) error { return nil }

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
	// Свежий heartbeat: узел на связи (как после POST /nodes — доступность
	// проверяется до создания запроса, §7.2).
	seen := time.Now().UTC()
	return &fakeLocalExecStore{
		nodes: []workspace.DesktopExecutionNode{
			{ID: "node-1", Owner: "alice", OS: "macos", LastSeenAt: &seen},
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
	require.Nil(t, buildLocalExecTools(&fakeLocalExecStore{}, "alice", "", "convrun-1"))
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
	require.Equal(t, "operator", rows[0].ResolvedUser, "карточка локального исполнения адресована владельцу узла")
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
	require.Equal(t, "operator", rows[1].ResolvedUser)
	require.Equal(t, "command=ls", rows[1].Context)
}

func TestLocalExecAwaitingRoutesHitlToOwnerOnly(t *testing.T) {
	// Регрессия живого инцидента: awaiting_human локального инструмента создавал
	// human_request с пустым resolved_user, из-за чего ListHumanRequests(..., userID, true)
	// не возвращал карточку в «Ждёт меня» и в списки статусов запусков.
	server, d, store, _ := newDesktopExecTestServer(t)
	desktopExecRegisterNode(t, server, "node-1")

	req := desktopExecTestReq{
		RequestID: "req-bgtask-demo-run-turn-02-call_1",
		NodeID:    "node-1",
		AgentID:   "agent-1",
		ArgsJSON:  `{"command":"grep -n '^#' README.md"}`,
	}
	req.Project = "rd"
	req.TaskID = "bgtask-demo"
	status, resp := desktopExecPost(t, server, "internaltoken", "/v1/desktop/tool-requests", req.body(t))
	require.Equal(t, 201, status, resp)

	status, resp = desktopExecPost(t, server, "operatortoken", "/v1/desktop/tool-requests/"+req.RequestID+"/stream",
		`{"stream":"status","chunk":"awaiting_human","risk":{"level":"R2","reasons":["policy: команда вне allowlist"]}}`)
	require.Equal(t, 200, status, resp)

	store.mu.Lock()
	require.Len(t, store.human, 1)
	created := *store.human[0]
	store.mu.Unlock()
	require.Equal(t, "hreq-"+req.RequestID, created.ID)
	require.Equal(t, req.RequestID, created.RunID)
	require.Equal(t, "operator", created.ResolvedUser)
	require.Equal(t, "bgtask-demo", created.TaskID)
	require.Equal(t, "rd", created.ProjectID)
	require.Equal(t, "agent-1", created.AgentID)
	require.Equal(t, workspace.HumanStatusPending, created.Status)

	// Владелец узла видит карточку в HITL-списке с контекстом и run_id.
	ownerRows, err := d.collectHitlRequests(context.Background(), "operator")
	require.NoError(t, err)
	require.Len(t, ownerRows, 1)
	require.Equal(t, "hreq-"+req.RequestID, ownerRows[0].Request.ID)
	require.Equal(t, req.RequestID, ownerRows[0].Request.RunID)
	require.Equal(t, "bgtask-demo", ownerRows[0].Request.TaskID)
	require.Contains(t, ownerRows[0].Request.EffectSummary, "grep -n '^#' README.md")

	// Чужой пользователь карточку не получает.
	otherRows, err := d.collectHitlRequests(context.Background(), "other")
	require.NoError(t, err)
	require.Empty(t, otherRows)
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
	tools := buildLocalExecTools(localExecFixture(), "alice", "proj-1", "convrun-1")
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

// fakeLocalExecMandateStore — фейк, реализующий контур мандатов (§8.2).
// Именно его отсутствие в fakeLocalExecStore скрывало баг: без поверхности
// мандатов authorizeExecutionOperation уходил в legacy-режим и разрешал всё.
type fakeLocalExecMandateStore struct {
	*fakeLocalExecStore
	mandates map[string]workspace.Mandate
	targets  map[string]workspace.ExecutionTarget
}

func (f *fakeLocalExecMandateStore) CreateMandate(_ context.Context, m *workspace.Mandate) error {
	if f.mandates == nil {
		f.mandates = map[string]workspace.Mandate{}
	}
	f.mandates[m.ID] = *m
	return nil
}

func (f *fakeLocalExecMandateStore) GetMandate(_ context.Context, id string) (workspace.Mandate, error) {
	if m, ok := f.mandates[id]; ok {
		return m, nil
	}
	return workspace.Mandate{}, workspace.ErrNotFound
}

func (f *fakeLocalExecMandateStore) ListMandates(_ context.Context, userID string, _ bool) ([]workspace.Mandate, error) {
	out := []workspace.Mandate{}
	for _, m := range f.mandates {
		if m.UserID == userID {
			out = append(out, m)
		}
	}
	return out, nil
}

func (f *fakeLocalExecMandateStore) GetExecutionTarget(_ context.Context, id string) (workspace.ExecutionTarget, error) {
	if t, ok := f.targets[id]; ok {
		return t, nil
	}
	return workspace.ExecutionTarget{}, workspace.ErrNotFound
}

func localExecMandateFixture() *fakeLocalExecMandateStore {
	base := localExecFixture()
	// Своя рабочая станция пользователя: ровно тот случай, что у local_shell.
	return &fakeLocalExecMandateStore{
		fakeLocalExecStore: base,
		mandates:           map[string]workspace.Mandate{},
		targets: map[string]workspace.ExecutionTarget{
			workstationTargetID("node-1"): {
				ID:      workstationTargetID("node-1"),
				OwnerID: "alice",
				Name:    "MacBook",
				Type:    workspace.TargetTypeWorkstation,
				Enabled: true,
				NodeID:  "node-1",
			},
		},
	}
}

// TestLocalExecConversationToolAuthorizesWithRunID — регрессия «доступ к файловой
// системе из десктопа не работает»: тир хода звал runLocal с пустым runID, и
// диспетчер полномочий отказывал КАЖДОЙ операции local_shell как
// «mandate requires user, run and operation».
//
// Прежние тесты это не ловили: их фейк не реализовывал поверхность мандатов,
// поэтому authorizeExecutionOperation уходил в legacy-режим и разрешал всё.
func TestLocalExecConversationToolAuthorizesWithRunID(t *testing.T) {
	store := localExecMandateFixture()
	x := newDesktopLocalExec(store)
	x.poll = time.Millisecond
	runID := conversationLocalExecRunID("conv-42")
	require.Equal(t, "convrun-conv-42", runID)

	// Инструмент чата обязан нести Run-идентичность — иначе отказ.
	tools := buildLocalExecTools(store, "alice", "proj-1", runID)
	require.Len(t, tools, 1)
	out, err := tools[0].run(context.Background(), map[string]any{"command": "echo hi"})
	require.NoError(t, err, "local_shell в чате должен работать, а не падать на мандате")
	require.Contains(t, out, "hello")

	// Операция прошла через контур и несёт мандат-зонтик разговора.
	require.NotEmpty(t, store.request.MandateID)
	require.Equal(t, runID, store.request.RunID)
	mandate, ok := store.mandates[store.request.MandateID]
	require.True(t, ok, "мандат-зонтик должен быть выдан и записан")
	require.Equal(t, "system:implicit", mandate.IssuedBy)
	require.Equal(t, runID, mandate.RunID)
	require.Equal(t, workstationTargetID("node-1"), mandate.TargetID)
}

// TestLocalExecConversationToolDeniedWithoutRunID — закрепляет причину отказа:
// без Run диспетчер обязан отказывать, а не молча разрешать.
func TestLocalExecConversationToolDeniedWithoutRunID(t *testing.T) {
	store := localExecMandateFixture()
	x := newDesktopLocalExec(store)
	x.poll = time.Millisecond
	_, err := x.runLocal(context.Background(), "alice", "proj-1", "shell", map[string]any{"command": "ls"}, "", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "mandate requires user, run and operation")
}

// TestLocalExecFailsFastWhenNotPickedUp — запрос, который приложение не забрало
// в работу, не должен подвешивать ход диалога.
//
// Автоисполнитель десктопа опрашивает очередь каждые 5 с. Если статус остался
// authorized, клиент операцию не исполняет (закрыт, не на связи, среда
// отключена) — ждать до таймаута инструмента бессмысленно: курсор моргал,
// ответа не было. Отказ должен быть быстрым и с внятной причиной.
func TestLocalExecFailsFastWhenNotPickedUp(t *testing.T) {
	store := localExecMandateFixture()
	store.status = desktopExecStatusAuthorized // приложение так и не подхватило
	x := newDesktopLocalExec(store)
	x.poll = 2 * time.Millisecond

	started := time.Now()
	_, err := x.runLocal(context.Background(), "alice", "proj-1", "shell",
		map[string]any{"command": "ls"}, "op-stuck", "convrun-1")
	elapsed := time.Since(started)

	require.Error(t, err)
	require.Contains(t, err.Error(), "not picked up")
	require.Contains(t, err.Error(), "desktop app", "отказ объясняет, что делать — открыть приложение")
	// Быстрее бюджета инструмента: по истечении ожидания подхвата, не 5 минут тишины.
	require.Less(t, elapsed, localExecToolTimeout)
	require.Less(t, elapsed, localExecPickupTimeout+2*time.Second,
		"и не дольше самого ожидания подхвата")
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

// ---------------------------------------------------------------------------
// Фактические события узла (docs/uee-execution-control-fixes.md §6)
// ---------------------------------------------------------------------------

// TestLocalExecShellFactsProcessAndGit — local_shell даёт process.* и git.*
// факты с корреляцией run/operation и честным слоем наблюдения (§6.6).
func TestLocalExecShellFactsProcessAndGit(t *testing.T) {
	outbox := &desktopTestOutbox{}
	SetExecutionEventSink(outbox)
	t.Cleanup(func() { SetExecutionEventSink(nil) })

	store := localExecFixture()
	store.result = &workspace.DesktopToolResult{
		Status: desktopExecStatusCompleted, ExitCode: localIntPtr(0),
		Output: "[main 1234abc] feat: add\n 1 file changed\n",
	}
	x := newDesktopLocalExec(store)
	x.poll = time.Millisecond

	out, err := x.runLocal(context.Background(), "alice", "proj", "shell",
		map[string]any{"command": "git commit -m 'feat: add'", "cwd": "/proj"}, "op-facts-1", "run-facts")
	require.NoError(t, err)
	require.Contains(t, out, "exit_code=0")

	started, ok := outbox.find("process.started")
	require.True(t, ok, "process.started должен эмититься на границе узла")
	require.Equal(t, "run-facts", started.Context.Run)
	require.Equal(t, "op-facts-1", started.Data["operation_id"])
	require.Equal(t, "ws-node-1", started.Data["target_id"])
	require.Equal(t, "desktop_connector", started.Data["observation_method"])
	require.Equal(t, "confirmed", started.Data["observation_confidence"])
	require.Equal(t, "git", started.Data["executable"])
	require.Equal(t, "executed_via_operation", started.Data["observation_scope"])

	exited, ok := outbox.find("process.exited")
	require.True(t, ok, "process.exited должен эмититься по результату")
	require.Equal(t, 0, exited.Data["exit_code"])

	commit, ok := outbox.find("git.commit_created")
	require.True(t, ok, "git-команда фиксируется структурированно (§6.4)")
	require.Equal(t, "commit", commit.Data["git_command"])
	require.Equal(t, "1234abc", commit.Data["commit_sha"])
	require.Equal(t, "/proj", commit.Data["repository"])
	require.Equal(t, "operation://op-facts-1", commit.Data["diff_ref"])
	require.Equal(t, false, commit.Data["diff_stored"], "diff-store отсутствует — честная пометка (§6.2)")
}

// TestLocalExecFilesFacts — local_files даёт file.* факты: создание/изменение
// различаются по метаданным узла, содержимое в событие не попадает (§6.2).
func TestLocalExecFilesFacts(t *testing.T) {
	outbox := &desktopTestOutbox{}
	SetExecutionEventSink(outbox)
	t.Cleanup(func() { SetExecutionEventSink(nil) })

	store := localExecFixture()
	store.result = &workspace.DesktopToolResult{
		Status: desktopExecStatusCompleted, ExitCode: localIntPtr(0), Output: "wrote 5 bytes",
		ResultData: json.RawMessage(`{"existed": false, "size_before": 0}`),
	}
	x := newDesktopLocalExec(store)
	x.poll = time.Millisecond

	_, err := x.runLocal(context.Background(), "alice", "proj", "files",
		map[string]any{"action": "write", "path": "out/report.md", "content": "hello"}, "op-file-1", "run-facts")
	require.NoError(t, err)

	created, ok := outbox.find("file.created")
	require.True(t, ok, "новый файл — file.created (§6.2)")
	require.Equal(t, "out/report.md", created.Data["path"])
	require.Equal(t, int64(5), created.Data["size"])
	require.NotContains(t, created.Data, "content", "содержимое не попадает в событие")
	require.NotContains(t, fmt.Sprint(created.Data), "hello", "содержимое не попадает в событие")

	// Существующий файл — file.modified (метаданные existed=true).
	outbox2 := &desktopTestOutbox{}
	SetExecutionEventSink(outbox2)
	store2 := localExecFixture()
	store2.result = &workspace.DesktopToolResult{
		Status: desktopExecStatusCompleted, ExitCode: localIntPtr(0), Output: "wrote 5 bytes",
		ResultData: json.RawMessage(`{"existed": true, "size_before": 3}`),
	}
	x2 := newDesktopLocalExec(store2)
	x2.poll = time.Millisecond
	_, err = x2.runLocal(context.Background(), "alice", "proj", "files",
		map[string]any{"action": "write", "path": "out/report.md", "content": "hello"}, "op-file-2", "run-facts")
	require.NoError(t, err)
	modified, ok := outbox2.find("file.modified")
	require.True(t, ok, "существующий файл — file.modified (§6.2)")
	require.Equal(t, int64(3), modified.Data["size_before"])
}

// TestLocalExecFilesDeniedFact — отказ узла по файлам фиксируется как
// file.access_denied, а не пропадает молча (§6.2).
func TestLocalExecFilesDeniedFact(t *testing.T) {
	outbox := &desktopTestOutbox{}
	SetExecutionEventSink(outbox)
	t.Cleanup(func() { SetExecutionEventSink(nil) })

	store := localExecFixture()
	store.status = desktopExecStatusDenied
	store.result = &workspace.DesktopToolResult{Status: desktopExecStatusDenied, Output: "path is outside allowed_working_dirs"}
	x := newDesktopLocalExec(store)
	x.poll = time.Millisecond

	_, err := x.runLocal(context.Background(), "alice", "proj", "files",
		map[string]any{"action": "read", "path": "/etc/passwd"}, "op-deny-1", "run-facts")
	require.Error(t, err)

	denied, ok := outbox.find("file.access_denied")
	require.True(t, ok, "отказ доступа — факт file.access_denied (§6.2)")
	require.Equal(t, "/etc/passwd", denied.Data["path"])
	require.Equal(t, "denied by the execution node policy", denied.Data["reason"])
	require.Equal(t, "warning", denied.Data["severity"])
}

// TestLocalExecHTTPNetworkFacts — local_http даёт network.* факты (§6.5):
// адресация без path, результат из метаданных узла.
func TestLocalExecHTTPNetworkFacts(t *testing.T) {
	outbox := &desktopTestOutbox{}
	SetExecutionEventSink(outbox)
	t.Cleanup(func() { SetExecutionEventSink(nil) })

	store := localExecFixture()
	store.result = &workspace.DesktopToolResult{
		Status: desktopExecStatusCompleted, ExitCode: localIntPtr(0), Output: "HTTP 200\n...",
		ResultData: json.RawMessage(`{"status": 200}`),
	}
	x := newDesktopLocalExec(store)
	x.poll = time.Millisecond

	_, err := x.runLocal(context.Background(), "alice", "proj", "http",
		map[string]any{"url": "https://api.example.com:8443/v1/data?token=secret"}, "op-http-1", "run-facts")
	require.NoError(t, err)

	requested, ok := outbox.find("network.requested")
	require.True(t, ok, "network.requested — попытка (§6.5)")
	connected, ok := outbox.find("network.connection_observed")
	require.True(t, ok, "network.connected — установленное соединение (§6.5)")
	require.Equal(t, "api.example.com", connected.Data["host"])
	require.Equal(t, 8443, connected.Data["port"])
	require.Equal(t, "https", connected.Data["protocol"])
	require.Equal(t, 200, connected.Data["status_code"])
	require.NotContains(t, fmt.Sprint(connected.Data), "token=secret", "path/содержимое не сохраняются (§6.5)")
	_ = requested
}
