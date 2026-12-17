package main

// Тесты аналитики исполнения Этапа 7 (docs/execution-control-plane.md
// §5.2, §12.4, §14.2, §15.3): маршруты Intent Map / deviations / operations,
// владельческая проверка рана (чужой ран = 404, как collectAgentRunDetail),
// видимость проектов и RBAC. Фейки — методами этого файла.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// Фейки
// ---------------------------------------------------------------------------

// execAnalyticsJournalFake — журнал наблюдений (поверхность
// execstream.EventReader) с кортеж-порядком и курсором, как у *workspace.Store.
type execAnalyticsJournalFake struct {
	mu     sync.Mutex
	rows   []observation.Event
	audits []string
}

// RecordAccessAudit — захват аудита чтения вывода операций (§5.3).
func (f *execAnalyticsJournalFake) RecordAccessAudit(_ context.Context, actor, action, entityKind, entityID string, _ map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audits = append(f.audits, actor+"/"+action+"/"+entityKind+"/"+entityID)
	return nil
}

func (f *execAnalyticsJournalFake) auditActions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.audits...)
}

func (f *execAnalyticsJournalFake) add(row observation.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, row)
}

func (f *execAnalyticsJournalFake) ListDesktopEvents(_ context.Context, after [4]string, types []string, limit int) ([]observation.Event, error) {
	f.mu.Lock()
	rows := append([]observation.Event{}, f.rows...)
	f.mu.Unlock()
	sort.SliceStable(rows, func(i, j int) bool {
		return execAnalyticsTupleLess(execAnalyticsTupleOf(rows[i]), execAnalyticsTupleOf(rows[j]))
	})
	out := []observation.Event{}
	for _, row := range rows {
		if after != ([4]string{}) && !execAnalyticsTupleLess(after, execAnalyticsTupleOf(row)) {
			continue
		}
		if len(types) > 0 {
			matched := false
			for _, want := range types {
				if row.Type == want {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, row)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out, nil
}

func execAnalyticsTupleOf(row observation.Event) [4]string {
	tuple, _ := execstream.CursorTuple(execstream.CursorOf(row))
	return tuple
}

func execAnalyticsTupleLess(a, b [4]string) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

var _ execstream.EventReader = (*execAnalyticsJournalFake)(nil)

// execAnalyticsUsersFake — резолвер владельца запроса (desktopUserResolver).
type execAnalyticsUsersFake struct {
	byToken map[string]string
	byLogin map[string]string
}

func (f *execAnalyticsUsersFake) GetUserByToken(_ context.Context, token string) (workspace.User, error) {
	if id, ok := f.byToken[token]; ok {
		return workspace.User{ID: id}, nil
	}
	return workspace.User{}, workspace.ErrNotFound
}

func (f *execAnalyticsUsersFake) GetUserByLogin(_ context.Context, login string) (workspace.User, error) {
	if id, ok := f.byLogin[login]; ok {
		return workspace.User{ID: id}, nil
	}
	return workspace.User{}, workspace.ErrNotFound
}

var _ desktopUserResolver = (*execAnalyticsUsersFake)(nil)

// execAnalyticsObsEvent — строка журнала наблюдений (temporality.event/1), как
// её пишет рантайм: operation_id живёт в Data (зарезервированный ключ
// корреляции).
func execAnalyticsObsEvent(eventType string, at time.Time, runID, actorID, project string, data map[string]any) observation.Event {
	if data == nil {
		data = map[string]any{}
	}
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    "ev/" + eventType + "/" + at.Format("150405.000000000"),
		OccurredAt: at,
		ReceivedAt: at,
		Source:     observation.Source{ID: "agent-kernel", Integration: "temporality-agent-kernel", Version: "1"},
		Context: observation.Context{
			Project: project, Run: runID,
			Actor: observation.Actor{ID: actorID, Type: "agent"},
		},
		Type: eventType,
		Data: data,
	}
}

// execAnalyticsTestServer — сервер с маршрутами аналитики.
type execAnalyticsTestServer struct {
	*httptest.Server
	journal *execAnalyticsJournalFake
}

// execAnalyticsFixture — сервер, журнал и резолвер пользователей.
// Токены: alicetoken (alice/operator/все проекты, без чувствительного вывода),
// sensitivetoken (alice/operator + явный grant «View Sensitive Output»),
// readertoken (reader/reader/все проекты) — оба принадлежат user-1; projtoken
// (proj/reader/proj1) — чужой проект.
func execAnalyticsFixture(t *testing.T) *execAnalyticsTestServer {
	t.Helper()
	gate, err := controlplane.NewGate("alicetoken:alice:operator:*\nsensitivetoken:alice:operator:*:View Sensitive Output\nprojtoken:proj:reader:proj1\nreadertoken:reader:reader:*")
	require.NoError(t, err)
	resetSensitiveAuditDedupe()
	journal := &execAnalyticsJournalFake{}
	users := &execAnalyticsUsersFake{
		byToken: map[string]string{"alicetoken": "user-1", "readertoken": "user-1", "sensitivetoken": "user-1"},
		byLogin: map[string]string{"alice": "user-1"},
	}
	mux := http.NewServeMux()
	RegisterExecutionAnalyticsRoutes(mux, ExecutionAnalyticsDeps{
		Gate:   gate,
		Events: journal,
		Users:  users,
		Now:    func() time.Time { return time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC) },
	})
	server := &execAnalyticsTestServer{
		Server:  httptest.NewServer(gate.Authenticate(mux)),
		journal: journal,
	}
	t.Cleanup(server.Close)
	return server
}

func execAnalyticsGet(t *testing.T, server *execAnalyticsTestServer, token, path string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL+path, nil)
	require.NoError(t, err)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, string(raw)
}

func execAnalyticsJSON(t *testing.T, body string) map[string]any {
	t.Helper()
	out := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(body), &out), "тело ответа: %s", body)
	return out
}

func execAnalyticsItems(t *testing.T, payload map[string]any, key string) []map[string]any {
	t.Helper()
	raw, _ := payload[key].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		object, ok := item.(map[string]any)
		require.True(t, ok, "%s: %v", key, item)
		out = append(out, object)
	}
	return out
}

// execAnalyticsSeedRun — цепочка событий рана с планом, фактическими
// операциями, отказом и рисками.
func execAnalyticsSeedRun(t *testing.T, journal *execAnalyticsJournalFake, runID, actorID, project string) {
	t.Helper()
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	journal.add(execAnalyticsObsEvent("run.started", base, runID, actorID, project, map[string]any{
		"title": "Починить CI", "request": "Сборка падает — почини тесты", "agent_id": "agent-1",
	}))
	journal.add(execAnalyticsObsEvent("plan.started", base.Add(time.Minute), runID, actorID, project, map[string]any{
		"operation_id": "plan-op", "goal": "Починить CI", "max_rework": float64(2),
		"tasks": []any{map[string]any{"id": "t1", "agent_id": "coder", "depends_on": []any{}}},
	}))
	journal.add(execAnalyticsObsEvent("plan.task.started", base.Add(2*time.Minute), runID, actorID, project, map[string]any{
		"operation_id": "plan-op", "task_id": "t1", "child_run_id": runID + "/plan/01-t1",
	}))
	journal.add(execAnalyticsObsEvent("plan.task.failed", base.Add(3*time.Minute), runID, actorID, project, map[string]any{
		"operation_id": "plan-op", "task_id": "t1", "error": "child run crashed",
	}))
	journal.add(execAnalyticsObsEvent("plan.completed", base.Add(4*time.Minute), runID, actorID, project, map[string]any{
		"operation_id": "plan-op",
	}))
	// Фактическая цепочка tool.* (слой adapter/reported после проекции).
	journal.add(execAnalyticsObsEvent("tool.started", base.Add(5*time.Minute), runID, actorID, project, map[string]any{
		"operation_id": "op-tool", "tool": "run_command", "arguments": `{"command":["curl","https://api.example.com/x"]}`,
	}))
	journal.add(execAnalyticsObsEvent("tool.completed", base.Add(6*time.Minute), runID, actorID, project, map[string]any{
		"operation_id": "op-tool", "tool": "run_command", "output": "ok", "exit_code": float64(0),
	}))
	// Отклонённая операция (§4.5: решение, не результат) через конструктор ECP.
	denied := execstream.OperationDenied(base.Add(7*time.Minute), execstream.OperationContext{
		OperationID: "op-deny", Name: "files.write", RunID: runID,
		Actor: execstream.Actor{Type: "agent", ID: "agent-1"},
	}, "access denied by mandate", nil)
	row, err := denied.ToObservation(base.Add(7 * time.Minute))
	require.NoError(t, err)
	journal.add(row)
	journal.add(execAnalyticsObsEvent("run.completed", base.Add(8*time.Minute), runID, actorID, project, nil))
}

// ---------------------------------------------------------------------------
// Intent Map (§5.2)
// ---------------------------------------------------------------------------

func TestExecAnalyticsIntentMapRoute(t *testing.T) {
	server := execAnalyticsFixture(t)
	execAnalyticsSeedRun(t, server.journal, "run-1", "user-1", "proj-a")

	status, body := execAnalyticsGet(t, server, "alicetoken", "/v1/desktop/execution/analytics/runs/run-1/intent-map")
	require.Equal(t, http.StatusOK, status)
	payload := execAnalyticsJSON(t, body)

	require.Equal(t, "run-1", payload["run_id"])
	require.NotEmpty(t, payload["generated_at"])
	goal, ok := payload["goal"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "run.started.request", goal["source"])
	require.Equal(t, true, goal["known"])

	plan, ok := payload["plan"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, true, plan["recorded"])
	require.Equal(t, "Починить CI", plan["goal"])

	declared := execAnalyticsItems(t, payload, "declared_actions")
	require.Len(t, declared, 1)
	require.Equal(t, "t1", declared[0]["task_id"])
	require.Equal(t, "failed", declared[0]["status"])

	actual := execAnalyticsItems(t, payload, "actual_actions")
	require.Len(t, actual, 2)

	deviations := execAnalyticsItems(t, payload, "deviations")
	kinds := map[string]bool{}
	for _, finding := range deviations {
		kinds[finding["kind"].(string)] = true
	}
	require.True(t, kinds["declared_not_done"], "отклонения: %v", deviations)
	require.True(t, kinds["unexpected_action"], "фактическое действие вне плана: %v", deviations)

	risks := execAnalyticsItems(t, payload, "risks")
	riskKinds := map[string]bool{}
	for _, finding := range risks {
		riskKinds[finding["kind"].(string)] = true
		require.NotEmpty(t, finding["basis"])
		require.NotEmpty(t, finding["confidence"])
		require.NotEmpty(t, finding["suggested_action"])
	}
	require.True(t, riskKinds["denied_operation"], "риски: %v", risks)
	require.True(t, riskKinds["network_operation"], "риски: %v", risks)

	stage, ok := payload["current_stage"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "completed", stage["kind"])
	require.Equal(t, "completed", stage["run_status"])
}

// ---------------------------------------------------------------------------
// Находки план-факт (§12.4) и операции (§14.2, §5.3)
// ---------------------------------------------------------------------------

func TestExecAnalyticsDeviationsRoute(t *testing.T) {
	server := execAnalyticsFixture(t)
	execAnalyticsSeedRun(t, server.journal, "run-1", "user-1", "proj-a")

	status, body := execAnalyticsGet(t, server, "readertoken", "/v1/desktop/execution/analytics/runs/run-1/deviations")
	require.Equal(t, http.StatusOK, status)
	payload := execAnalyticsJSON(t, body)
	require.Equal(t, true, payload["plan_recorded"])
	findings := execAnalyticsItems(t, payload, "findings")
	require.NotEmpty(t, findings)
	for _, finding := range findings {
		require.Contains(t, []string{"analyzer_finding", "model_assessment", "unknown"}, finding["basis"])
		require.Contains(t, []string{"confirmed", "reported", "inferred"}, finding["confidence"])
		refs, _ := finding["evidence_refs"].([]any)
		if finding["basis"] != "unknown" {
			require.NotEmpty(t, refs, "подтверждающие события: %v", finding)
		}
		// Model Assessment никогда не подаётся подтверждённым (§12.4).
		if finding["basis"] == "model_assessment" {
			require.NotEqual(t, "confirmed", finding["confidence"])
		}
	}
}

func TestExecAnalyticsOperationsRoute(t *testing.T) {
	server := execAnalyticsFixture(t)
	execAnalyticsSeedRun(t, server.journal, "run-1", "user-1", "proj-a")

	status, body := execAnalyticsGet(t, server, "alicetoken", "/v1/desktop/execution/analytics/runs/run-1/operations")
	require.Equal(t, http.StatusOK, status)
	payload := execAnalyticsJSON(t, body)

	summary, ok := payload["summary"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, float64(2), summary["total"])

	operations := execAnalyticsItems(t, payload, "operations")
	require.Len(t, operations, 2)
	byID := map[string]map[string]any{}
	for _, operation := range operations {
		byID[operation["operation_id"].(string)] = operation
		timeline := execAnalyticsItems(t, map[string]any{"timeline": operation["timeline"]}, "timeline")
		require.NotEmpty(t, timeline)
		require.NotEmpty(t, timeline[0]["event_type"])
		require.NotEmpty(t, timeline[0]["stage"])
	}
	// Отказ — решение (decision=denied), а не результат (§4.5).
	denied := byID["op-deny"]
	require.NotNil(t, denied)
	require.Equal(t, "failed", denied["status"])
	require.Equal(t, "denied", denied["decision"])
	require.Equal(t, "files.write", denied["name"])
	// Фактическая цепочка завершена, таймлайн и длительность на месте.
	tool := byID["op-tool"]
	require.NotNil(t, tool)
	require.Equal(t, "completed", tool["status"])
	require.NotEmpty(t, tool["started_at"])
	require.NotEmpty(t, tool["finished_at"])
}

func TestExecAnalyticsOutputRequiresSensitivePermission(t *testing.T) {
	server := execAnalyticsFixture(t)
	execAnalyticsSeedRun(t, server.journal, "run-1", "user-1", "proj-a")

	// Без View Sensitive Output операции видны как факт, вывод — нет (§5.4/§5.5).
	status, body := execAnalyticsGet(t, server, "alicetoken", "/v1/desktop/execution/analytics/runs/run-1/operations")
	require.Equal(t, http.StatusOK, status)
	for _, operation := range execAnalyticsItems(t, execAnalyticsJSON(t, body), "operations") {
		require.Empty(t, operation["output"], "без права вывод опускается, метаданные остаются")
	}
	require.NotContains(t, strings.Join(server.journal.auditActions(), "\n"), workspace.AuditOperationOutputViewed)

	// С явным grant вывод отдаётся (маскированный) и фиксируется аудитом (§5.3).
	status, body = execAnalyticsGet(t, server, "sensitivetoken", "/v1/desktop/execution/analytics/runs/run-1/operations")
	require.Equal(t, http.StatusOK, status)
	byID := map[string]map[string]any{}
	for _, operation := range execAnalyticsItems(t, execAnalyticsJSON(t, body), "operations") {
		byID[operation["operation_id"].(string)] = operation
	}
	require.Equal(t, "ok", byID["op-tool"]["output"])
	require.Contains(t, strings.Join(server.journal.auditActions(), "\n"), "alice/"+workspace.AuditOperationOutputViewed+"/run/run-1")
}

func TestExecAnalyticsUnfinishedOperation(t *testing.T) {
	server := execAnalyticsFixture(t)
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	server.journal.add(execAnalyticsObsEvent("run.started", base, "run-2", "user-1", "", map[string]any{"title": "Тест"}))
	server.journal.add(execAnalyticsObsEvent("tool.started", base.Add(time.Minute), "run-2", "user-1", "", map[string]any{
		"operation_id": "op-open", "tool": "run_command", "arguments": `{"command":["go","test","./..."]}`,
	}))

	status, body := execAnalyticsGet(t, server, "alicetoken", "/v1/desktop/execution/analytics/runs/run-2/intent-map")
	require.Equal(t, http.StatusOK, status)
	payload := execAnalyticsJSON(t, body)

	unfinished := execAnalyticsItems(t, payload, "unfinished_operations")
	require.Len(t, unfinished, 1)
	require.Equal(t, "op-open", unfinished[0]["operation_id"])
	require.Equal(t, "running", unfinished[0]["status"])
	require.NotEmpty(t, unfinished[0]["started_at"])

	stage, ok := payload["current_stage"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "executing_operation", stage["kind"])
}

// ---------------------------------------------------------------------------
// Владение, видимость проектов, RBAC (§2.3, §16)
// ---------------------------------------------------------------------------

func TestExecAnalyticsForeignRunIs404(t *testing.T) {
	server := execAnalyticsFixture(t)
	// Ран другого пользователя.
	execAnalyticsSeedRun(t, server.journal, "run-foreign", "user-2", "")
	// Ран без run.started (владельца определить нельзя).
	server.journal.add(execAnalyticsObsEvent("tool.started",
		time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC), "run-ownerless", "user-1", "", map[string]any{
			"operation_id": "op-1", "tool": "run_command",
		}))

	for _, path := range []string{"intent-map", "deviations", "operations"} {
		status, body := execAnalyticsGet(t, server, "alicetoken", "/v1/desktop/execution/analytics/runs/run-foreign/"+path)
		require.Equal(t, http.StatusNotFound, status, path)
		require.Contains(t, body, "not found", "чужой ран не раскрывает существование: %s", body)

		status, _ = execAnalyticsGet(t, server, "alicetoken", "/v1/desktop/execution/analytics/runs/run-ownerless/"+path)
		require.Equal(t, http.StatusNotFound, status, path)

		status, _ = execAnalyticsGet(t, server, "alicetoken", "/v1/desktop/execution/analytics/runs/run-ghost/"+path)
		require.Equal(t, http.StatusNotFound, status, path)
	}
}

func TestExecAnalyticsProjectVisibility(t *testing.T) {
	server := execAnalyticsFixture(t)
	// Ран в проекте вне видимости токена: правило desktop-канала (событие с
	// project — только в рамках проектов principal'а).
	execAnalyticsSeedRun(t, server.journal, "run-3", "user-1", "other-project")

	status, _ := execAnalyticsGet(t, server, "projtoken", "/v1/desktop/execution/analytics/runs/run-3/intent-map")
	require.Equal(t, http.StatusNotFound, status)

	status, _ = execAnalyticsGet(t, server, "alicetoken", "/v1/desktop/execution/analytics/runs/run-3/intent-map")
	require.Equal(t, http.StatusOK, status)
}

func TestExecAnalyticsRequiresAuthentication(t *testing.T) {
	server := execAnalyticsFixture(t)
	execAnalyticsSeedRun(t, server.journal, "run-1", "user-1", "")

	status, _ := execAnalyticsGet(t, server, "", "/v1/desktop/execution/analytics/runs/run-1/intent-map")
	require.Equal(t, http.StatusUnauthorized, status)
}
