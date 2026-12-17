package main

// Тесты Evidence Package (docs/unified-execution-enviroment.md §12.4):
// полнота секций при богатом журнале, честные no_data при пустом, связка
// изменений с мандатом/операцией, markdown-рендер, владельческая проверка
// (чужой ран = 404), видимость проектов, RBAC и формат ответа. Фейки —
// методами этого файла (embedding-интерфейсы, как в execution_analytics_test.go).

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

// execEvidenceJournalFake — журнал наблюдений (поверхность
// execstream.EventReader) с кортеж-порядком и курсором, как у *workspace.Store.
type execEvidenceJournalFake struct {
	mu   sync.Mutex
	rows []observation.Event
}

func (f *execEvidenceJournalFake) add(row observation.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, row)
}

func (f *execEvidenceJournalFake) ListDesktopEvents(_ context.Context, after [4]string, types []string, limit int) ([]observation.Event, error) {
	f.mu.Lock()
	rows := append([]observation.Event{}, f.rows...)
	f.mu.Unlock()
	sort.SliceStable(rows, func(i, j int) bool {
		return execEvidenceTupleLess(execEvidenceTupleOf(rows[i]), execEvidenceTupleOf(rows[j]))
	})
	out := []observation.Event{}
	for _, row := range rows {
		if after != ([4]string{}) && !execEvidenceTupleLess(after, execEvidenceTupleOf(row)) {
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

func execEvidenceTupleOf(row observation.Event) [4]string {
	tuple, _ := execstream.CursorTuple(execstream.CursorOf(row))
	return tuple
}

func execEvidenceTupleLess(a, b [4]string) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

var _ execstream.EventReader = (*execEvidenceJournalFake)(nil)

// execEvidenceUsersFake — резолвер владельца запроса (desktopUserResolver).
type execEvidenceUsersFake struct {
	byToken map[string]string
	byLogin map[string]string
}

func (f *execEvidenceUsersFake) GetUserByToken(_ context.Context, token string) (workspace.User, error) {
	if id, ok := f.byToken[token]; ok {
		return workspace.User{ID: id}, nil
	}
	return workspace.User{}, workspace.ErrNotFound
}

func (f *execEvidenceUsersFake) GetUserByLogin(_ context.Context, login string) (workspace.User, error) {
	if id, ok := f.byLogin[login]; ok {
		return workspace.User{ID: id}, nil
	}
	return workspace.User{}, workspace.ErrNotFound
}

var _ desktopUserResolver = (*execEvidenceUsersFake)(nil)

// execEvidenceStoreFake — read-only поверхность workspace-хранилища пакета.
// Нереализованные методы не поддерживаются (embedding-интерфейс).
type execEvidenceStoreFake struct {
	execEvidenceStore
	mandates      map[string]workspace.Mandate
	targets       map[string]workspace.ExecutionTarget
	interventions []workspace.Intervention
	alerts        []workspace.Alert
	humans        []workspace.HumanRequest
	artifacts     []workspace.Artifact
	mu            sync.Mutex
	audits        []string
}

// RecordAccessAudit — захват аудита чтения пакета (§5.3).
func (f *execEvidenceStoreFake) RecordAccessAudit(_ context.Context, actor, action, entityKind, entityID string, _ map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audits = append(f.audits, actor+"/"+action+"/"+entityKind+"/"+entityID)
	return nil
}

func (f *execEvidenceStoreFake) auditActions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.audits...)
}

func (f *execEvidenceStoreFake) GetMandate(_ context.Context, id string) (workspace.Mandate, error) {
	if m, ok := f.mandates[id]; ok {
		return m, nil
	}
	return workspace.Mandate{}, workspace.ErrNotFound
}

func (f *execEvidenceStoreFake) GetExecutionTarget(_ context.Context, id string) (workspace.ExecutionTarget, error) {
	if t, ok := f.targets[id]; ok {
		return t, nil
	}
	return workspace.ExecutionTarget{}, workspace.ErrNotFound
}

func (f *execEvidenceStoreFake) ListInterventions(_ context.Context, filter workspace.InterventionFilter) ([]workspace.Intervention, error) {
	out := []workspace.Intervention{}
	for _, it := range f.interventions {
		if filter.RunID != "" && it.RunID != filter.RunID {
			continue
		}
		if filter.Status != "" && it.Status != filter.Status {
			continue
		}
		out = append(out, it)
	}
	return out, nil
}

func (f *execEvidenceStoreFake) ListAlerts(_ context.Context, filter workspace.AlertFilter) ([]workspace.Alert, error) {
	out := []workspace.Alert{}
	for _, alert := range f.alerts {
		if filter.RunID != "" && alert.RunID != filter.RunID {
			continue
		}
		out = append(out, alert)
	}
	return out, nil
}

func (f *execEvidenceStoreFake) ListHumanRequestsByRun(_ context.Context, runID string) ([]workspace.HumanRequest, error) {
	out := []workspace.HumanRequest{}
	for _, row := range f.humans {
		if row.RunID == runID {
			out = append(out, row)
		}
	}
	return out, nil
}

func (f *execEvidenceStoreFake) ListArtifactsByRun(_ context.Context, runID string) ([]workspace.Artifact, error) {
	out := []workspace.Artifact{}
	for _, artifact := range f.artifacts {
		if artifact.OriginRun == runID {
			out = append(out, artifact)
		}
	}
	return out, nil
}

func (f *execEvidenceStoreFake) ArtifactsByIDs(_ context.Context, ids []string) ([]workspace.Artifact, error) {
	out := []workspace.Artifact{}
	for _, id := range ids {
		for _, artifact := range f.artifacts {
			if artifact.ID == id {
				out = append(out, artifact)
				break
			}
		}
	}
	return out, nil
}

var _ execEvidenceStore = (*execEvidenceStoreFake)(nil)

// execEvidenceObsEvent — строка журнала наблюдений (temporality.event/1), как
// её пишет рантайм: зарезервированные ключи корреляции живут в Data.
func execEvidenceObsEvent(eventType string, at time.Time, runID, actorID, project string, data map[string]any) observation.Event {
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

// execEvidenceStreamEvent — строка журнала из события ECP (конструкторы
// execstream) — мандаты, операции Policy Engine.
func execEvidenceStreamEvent(t *testing.T, ev execstream.ExecutionEvent) observation.Event {
	t.Helper()
	row, err := ev.ToObservation(ev.Timestamp)
	require.NoError(t, err)
	return row
}

// ---------------------------------------------------------------------------
// Фикстура
// ---------------------------------------------------------------------------

type execEvidenceTestServer struct {
	*httptest.Server
	journal *execEvidenceJournalFake
	store   *execEvidenceStoreFake
}

// execEvidenceFixture — сервер с маршрутами пакета. Токены: alicetoken
// (alice/operator/все проекты, явный grant «View Sensitive Output» — §5.2) и
// readertoken (reader/reader/все проекты, без grant — вывод опущен); оба
// резолвятся в user-1; projtoken (proj/reader/proj1) — чужой проект.
func execEvidenceFixture(t *testing.T) *execEvidenceTestServer {
	t.Helper()
	gate, err := controlplane.NewGate("alicetoken:alice:operator:*:View Sensitive Output\nprojtoken:proj:reader:proj1\nreadertoken:reader:reader:*")
	require.NoError(t, err)
	resetSensitiveAuditDedupe()
	journal := &execEvidenceJournalFake{}
	store := &execEvidenceStoreFake{
		mandates: map[string]workspace.Mandate{},
		targets:  map[string]workspace.ExecutionTarget{},
	}
	users := &execEvidenceUsersFake{
		byToken: map[string]string{"alicetoken": "user-1", "readertoken": "user-1"},
		byLogin: map[string]string{"alice": "user-1"},
	}
	mux := http.NewServeMux()
	RegisterExecutionEvidenceRoutes(mux, ExecutionEvidenceDeps{
		Gate:   gate,
		Events: journal,
		Store:  store,
		Users:  users,
		Now:    func() time.Time { return time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC) },
	})
	server := &execEvidenceTestServer{
		Server:  httptest.NewServer(gate.Authenticate(mux)),
		journal: journal,
		store:   store,
	}
	t.Cleanup(server.Close)
	return server
}

func execEvidenceGet(t *testing.T, server *execEvidenceTestServer, token, path string) (int, string, http.Header) {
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
	return response.StatusCode, string(raw), response.Header
}

func execEvidencePackageOf(t *testing.T, body string) execEvidencePackage {
	t.Helper()
	var pkg execEvidencePackage
	require.NoError(t, json.Unmarshal([]byte(body), &pkg), "тело ответа: %s", body)
	return pkg
}

// execEvidenceSeedFull — богатая цепочка рана: поручение, мандат, две
// операции (тесты и git commit), изменение файла, HITL, алерт; в хранилище —
// мандат, среда, Intervention, human_request, алерт и артефакт.
func execEvidenceSeedFull(t *testing.T, server *execEvidenceTestServer) {
	t.Helper()
	journal := server.journal
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	journal.add(execEvidenceObsEvent("run.started", base, "run-1", "user-1", "proj-a", map[string]any{
		"title": "Починить CI", "request": "Сборка падает — почини тесты",
		"task_id": "t1", "agent_id": "agent-1",
	}))
	// Мандат (mandate.* события Mandate Service).
	journal.add(execEvidenceStreamEvent(t, execstream.MandateEvent(execstream.TypeMandateRequested,
		base.Add(time.Minute), execstream.MandateContext{
			MandateID: "mandate-1", RunID: "run-1", TargetID: "target-1", WorkspaceID: "ws-1",
			Actor: execstream.Actor{Type: "user", ID: "user-1"}, User: "user-1",
		}, map[string]any{"from": "", "to": "requested", "issued_by": "user-1",
			"scope_kind": "run", "scope_id": "run-1", "implicit": true})))
	journal.add(execEvidenceStreamEvent(t, execstream.MandateEvent(execstream.TypeMandateAuthorized,
		base.Add(2*time.Minute), execstream.MandateContext{
			MandateID: "mandate-1", RunID: "run-1", TargetID: "target-1", WorkspaceID: "ws-1",
			Actor: execstream.Actor{Type: "user", ID: "user-1"}, User: "user-1",
		}, map[string]any{"from": "requested", "to": "authorized", "issued_by": "user-1",
			"scope_kind": "run", "scope_id": "run-1", "implicit": true})))
	// Операция тестов (tool-цепочка моста локального исполнения).
	journal.add(execEvidenceObsEvent("tool.started", base.Add(3*time.Minute), "run-1", "user-1", "proj-a", map[string]any{
		"operation_id": "op-run-tests", "tool": "run_command",
		"arguments":  `{"command":["go","test","./..."]}`,
		"mandate_id": "mandate-1", "target_id": "target-1",
	}))
	journal.add(execEvidenceObsEvent("tool.completed", base.Add(4*time.Minute), "run-1", "user-1", "proj-a", map[string]any{
		"operation_id": "op-run-tests", "tool": "run_command",
		"output": "ok\nPASS", "exit_code": float64(0),
		"mandate_id": "mandate-1", "target_id": "target-1",
	}))
	// Операция git commit.
	journal.add(execEvidenceObsEvent("tool.started", base.Add(5*time.Minute), "run-1", "user-1", "proj-a", map[string]any{
		"operation_id": "op-git-commit", "tool": "run_command",
		"arguments":  `{"command":["git","commit","-m","fix"]}`,
		"mandate_id": "mandate-1", "target_id": "target-1",
	}))
	journal.add(execEvidenceObsEvent("tool.completed", base.Add(6*time.Minute), "run-1", "user-1", "proj-a", map[string]any{
		"operation_id": "op-git-commit", "tool": "run_command",
		"output": "[master abc1234] fix", "exit_code": float64(0),
		"mandate_id": "mandate-1", "target_id": "target-1",
	}))
	// Изменение файла (kernel/agent journalFileChange: operation в payload).
	journal.add(execEvidenceObsEvent("file.changed", base.Add(7*time.Minute), "run-1", "user-1", "proj-a", map[string]any{
		"area": "workspace", "path": "notes.md", "op": "write", "bytes": float64(42),
		"operation": "op-run-tests",
	}))
	// HITL: вопрос и ответ.
	journal.add(execEvidenceObsEvent("human.requested", base.Add(8*time.Minute), "run-1", "user-1", "proj-a", map[string]any{
		"operation_id": "hitl-1", "question": "Продолжить?", "recipient": "user-1",
	}))
	journal.add(execEvidenceObsEvent("human.answered", base.Add(9*time.Minute), "run-1", "user-1", "proj-a", map[string]any{
		"operation_id": "hitl-1", "actor": "user-1", "response": "да",
	}))
	// Алерт Alert Engine (event_id несёт сущность al-1).
	alertEvent := execEvidenceObsEvent("alert.created", base.Add(10*time.Minute), "run-1", "system", "proj-a", map[string]any{
		"rule_id": "run_stalled", "severity": "attention", "title": "Ран завис",
		"status": "open", "basis": "confirmed", "mandate_id": "mandate-1",
	})
	alertEvent.EventID = "ecp/alert.created/al-1/2026-12-16T12:10:00Z"
	journal.add(alertEvent)
	journal.add(execEvidenceObsEvent("run.completed", base.Add(11*time.Minute), "run-1", "user-1", "proj-a", nil))

	// Хранилище.
	appliedAt := base.Add(12 * time.Minute)
	server.store.mandates["mandate-1"] = workspace.Mandate{
		ID: "mandate-1", UserID: "user-1", Subject: "agent-1",
		ScopeKind: "run", ScopeID: "run-1", IssuedBy: "user-1",
		RunID: "run-1", TargetID: "target-1", WorkspaceID: "ws-1",
		Status: "active",
		Limits: map[string]any{
			"operations":      []any{"shell.exec", "files.write"},
			"allowed_paths":   []any{"/projects/demo"},
			"implicit":        true,
			"max_runtime_sec": float64(3600),
		},
		CreatedAt: base,
	}
	server.store.targets["target-1"] = workspace.ExecutionTarget{
		ID: "target-1", Name: "Машина", Type: "workstation",
		Adapter: "desktop_connector", TrustLevel: "high", NodeID: "node-1",
	}
	server.store.interventions = []workspace.Intervention{{
		ID: "it-1", Type: "pause_run", ScopeType: "run", RunID: "run-1",
		MandateID: "mandate-1", TargetID: "target-1", CreatedBy: "user-1",
		Reason: "проверить вывод", Status: workspace.InterventionStatusApplied,
		Understanding: "останавливаю прогон", PlanChanges: "перезапуск после проверки",
		AppliedEvidence: workspace.InterventionEvidenceConfirmed,
		CreatedAt:       base.Add(12 * time.Minute), AppliedAt: &appliedAt,
	}}
	server.store.alerts = []workspace.Alert{{
		ID: "al-1", RuleID: "run_stalled", Severity: "attention",
		Title: "Ран завис", Detail: "нет активности 30 минут", Status: "open",
		Basis: "confirmed", Confidence: 0.9, RunID: "run-1", MandateID: "mandate-1",
		FirstSeenAt: base.Add(10 * time.Minute), LastSeenAt: base.Add(10 * time.Minute),
	}}
	server.store.humans = []workspace.HumanRequest{{
		ID: "hitl-1", RunID: "run-1", Question: "Продолжить?", Response: "да",
		AnsweredBy: "user-1", Status: "answered", CreatedAt: base.Add(8 * time.Minute),
	}}
	server.store.artifacts = []workspace.Artifact{{
		ID: "art-1", Title: "Отчёт", Kind: "work", Status: "draft", Version: 1,
		OriginType: "agent", OriginRun: "run-1", CreatedAt: base.Add(13 * time.Minute),
	}}
}

// ---------------------------------------------------------------------------
// Полнота секций (богатый журнал)
// ---------------------------------------------------------------------------

func TestExecEvidencePackageFullSections(t *testing.T) {
	server := execEvidenceFixture(t)
	execEvidenceSeedFull(t, server)

	status, body, _ := execEvidenceGet(t, server, "alicetoken", "/v1/desktop/runs/run-1/evidence-package")
	require.Equal(t, http.StatusOK, status)
	pkg := execEvidencePackageOf(t, body)

	require.Equal(t, "run-1", pkg.RunID)
	require.Equal(t, "t1", pkg.Task)
	require.NotEmpty(t, pkg.GeneratedAt)

	// Исходное поручение.
	assignment := pkg.Sections.Assignment
	require.True(t, assignment.Known)
	require.Equal(t, "Сборка падает — почини тесты", assignment.Request)
	require.Equal(t, "Починить CI", assignment.Title)
	require.Equal(t, "t1", assignment.TaskID)
	require.Equal(t, "agent-1", assignment.AgentID)
	require.NotEmpty(t, assignment.EventID)

	// Выданные полномочия: события + хранилище (subject/operations/constraints).
	require.Len(t, pkg.Sections.Mandates, 1)
	mandate := pkg.Sections.Mandates[0]
	require.Equal(t, "mandate-1", mandate.MandateID)
	require.Equal(t, "agent-1", mandate.Subject)
	require.True(t, mandate.StoreKnown)
	require.True(t, mandate.Implicit)
	require.Equal(t, []string{"shell.exec", "files.write"}, mandate.Operations)
	require.Contains(t, mandate.Constraints, "allowed_paths")
	require.Equal(t, "active", mandate.Status)
	require.Len(t, mandate.Transitions, 2)
	require.Equal(t, "requested", mandate.Transitions[0].To)
	require.Equal(t, "authorized", mandate.Transitions[1].To)
	require.NotEmpty(t, mandate.Transitions[1].EventID)
	require.NotEmpty(t, mandate.EventIDs)

	// Использованные среды.
	require.Len(t, pkg.Sections.Targets, 1)
	target := pkg.Sections.Targets[0]
	require.Equal(t, "target-1", target.TargetID)
	require.Equal(t, "Машина", target.Name)
	require.True(t, target.StoreKnown)
	require.Contains(t, target.MandateIDs, "mandate-1")
	require.Equal(t, 2, target.OperationCount)

	// История операций (переиспользованная сводка цепочек).
	require.Len(t, pkg.Sections.Operations, 2)
	byOperation := map[string]execstream.OperationSummary{}
	for _, op := range pkg.Sections.Operations {
		byOperation[op.OperationID] = op
	}
	tests := byOperation["op-run-tests"]
	require.Equal(t, "completed", tests.Status)
	require.Equal(t, "mandate-1", tests.MandateID)
	require.NotNil(t, tests.ExitCode)
	require.Equal(t, 0, *tests.ExitCode)

	// Изменения файлов: связка с операцией и мандатом.
	require.Len(t, pkg.Sections.FileChanges, 1)
	change := pkg.Sections.FileChanges[0]
	require.Equal(t, "notes.md", change.Path)
	require.Equal(t, "write", change.Op)
	require.Equal(t, 42, change.Bytes)
	require.Equal(t, "op-run-tests", change.OperationID)
	require.Equal(t, "mandate-1", change.MandateID)
	require.Equal(t, "target-1", change.TargetID)
	require.NotEmpty(t, change.EventID)

	// Git: commit извлечён из вывода git-команды.
	git := pkg.Sections.Git
	require.Equal(t, "ok", git.Status)
	require.Len(t, git.Commits, 1)
	require.Equal(t, "abc1234", git.Commits[0].Hash)
	require.Equal(t, "fix", git.Commits[0].Subject)
	require.Equal(t, "command_output", git.Commits[0].Source)
	require.NotEmpty(t, git.Operations)

	// Сборка и тестирование.
	require.Len(t, pkg.Sections.BuildTest, 1)
	buildTest := pkg.Sections.BuildTest[0]
	require.Equal(t, "test", buildTest.Kind)
	require.Equal(t, "go test ./...", buildTest.Command)
	require.Equal(t, "completed", buildTest.Status)
	require.NotNil(t, buildTest.ExitCode)
	require.Equal(t, 0, *buildTest.ExitCode)
	require.Contains(t, buildTest.OutputTail, "PASS")
	require.Equal(t, "mandate-1", buildTest.MandateID)

	// Артефакты.
	require.Len(t, pkg.Sections.Artifacts, 1)
	require.Equal(t, "art-1", pkg.Sections.Artifacts[0].ArtifactID)
	require.Equal(t, "created", pkg.Sections.Artifacts[0].Relation)

	// Решения пользователя: HITL и Intervention с applied.
	decisions := map[string]execEvidenceUserDecision{}
	for _, decision := range pkg.Sections.UserDecisions {
		decisions[decision.Kind+":"+firstNonEmptyText(decision.InterventionID, decision.RequestID)] = decision
	}
	hitl := decisions["hitl:hitl-1"]
	require.Equal(t, "answered", hitl.Status)
	require.Equal(t, "да", hitl.Response)
	require.Equal(t, "events+human_request", hitl.Source)
	require.NotEmpty(t, hitl.EventIDs)
	intervention := decisions["intervention:it-1"]
	require.Equal(t, "applied", intervention.Status)
	require.True(t, intervention.Applied)
	require.NotEmpty(t, intervention.AppliedAt)
	require.Equal(t, "confirmed", intervention.AppliedEvidence)

	// Результаты проверок (алерты) с событийной связкой.
	require.Len(t, pkg.Sections.Verifications, 1)
	verification := pkg.Sections.Verifications[0]
	require.Equal(t, "al-1", verification.AlertID)
	require.Equal(t, "run_stalled", verification.RuleID)
	require.Equal(t, "mandate-1", verification.MandateID)
	require.NotEmpty(t, verification.EventIDs)

	// Связка изменений с Run, Mandate и действиями (§12.4).
	byMandate := pkg.CorrelationIndex.ByMandate["mandate-1"]
	require.NotEmpty(t, byMandate.EventIDs)
	require.Contains(t, byMandate.Operations, "op-run-tests")
	require.Contains(t, byMandate.Operations, "op-git-commit")
	require.Contains(t, byMandate.FileChanges, change.EventID)
	require.Contains(t, byMandate.Alerts, "al-1")
	require.Contains(t, byMandate.Decisions, "it-1")
	byOperationLinks := pkg.CorrelationIndex.ByOperation["op-run-tests"]
	require.Contains(t, byOperationLinks.Mandates, "mandate-1")
	require.Contains(t, byOperationLinks.FileChanges, change.EventID)

	// Наблюдаемость: 12 событий цепочки (run.started, 2×mandate.*, 2×tool.*
	// ×2, file.changed, 2×human.*, alert.created, run.completed).
	require.Equal(t, 12, pkg.Observability.EventsTotal)
	require.False(t, pkg.Observability.Truncated)
}

// ---------------------------------------------------------------------------
// Честные no_data (§2.5)
// ---------------------------------------------------------------------------

func TestExecEvidenceNoDataSections(t *testing.T) {
	server := execEvidenceFixture(t)
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	server.journal.add(execEvidenceObsEvent("run.started", base, "run-1", "user-1", "proj-a", map[string]any{
		"title": "Тишина", "request": "ничего не делать",
	}))
	server.journal.add(execEvidenceObsEvent("run.completed", base.Add(time.Minute), "run-1", "user-1", "proj-a", nil))

	status, body, _ := execEvidenceGet(t, server, "alicetoken", "/v1/desktop/runs/run-1/evidence-package")
	require.Equal(t, http.StatusOK, status)
	pkg := execEvidencePackageOf(t, body)

	require.True(t, pkg.Sections.Assignment.Known)
	require.Empty(t, pkg.Sections.Mandates)
	require.Empty(t, pkg.Sections.Targets)
	require.Empty(t, pkg.Sections.Operations)
	require.Empty(t, pkg.Sections.FileChanges)
	require.Empty(t, pkg.Sections.BuildTest)
	require.Empty(t, pkg.Sections.Artifacts)
	require.Empty(t, pkg.Sections.UserDecisions)
	require.Empty(t, pkg.Sections.Verifications)
	// Git неприменим: операций в ране не зафиксировано вовсе.
	require.Equal(t, "not_applicable", pkg.Sections.Git.Status)
	// Пустые секции объяснены явно, ничего не выдумано.
	notes := strings.Join(pkg.Observability.Notes, "\n")
	require.Contains(t, notes, "sections.mandates")
	require.Contains(t, notes, "sections.file_changes")
	require.Contains(t, notes, "sections.build_test")
	require.Contains(t, notes, "sections.artifacts")
	require.Contains(t, notes, "sections.user_decisions")
	require.Contains(t, notes, "sections.verifications")
	// Пустые списки — [], а не null.
	require.Contains(t, body, `"mandates":[]`)
	require.Contains(t, body, `"file_changes":[]`)
}

func TestExecEvidenceGitNoDataWithoutCommands(t *testing.T) {
	server := execEvidenceFixture(t)
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	server.journal.add(execEvidenceObsEvent("run.started", base, "run-1", "user-1", "proj-a", nil))
	// Операция есть, но команда в событиях не зафиксирована (только аргументы).
	server.journal.add(execEvidenceObsEvent("tool.started", base.Add(time.Minute), "run-1", "user-1", "proj-a", map[string]any{
		"operation_id": "op-x", "tool": "run_command", "arguments": `{"note":"без команды"}`,
	}))
	server.journal.add(execEvidenceObsEvent("tool.completed", base.Add(2*time.Minute), "run-1", "user-1", "proj-a", map[string]any{
		"operation_id": "op-x", "tool": "run_command", "output": "done", "exit_code": float64(0),
	}))

	status, body, _ := execEvidenceGet(t, server, "alicetoken", "/v1/desktop/runs/run-1/evidence-package")
	require.Equal(t, http.StatusOK, status)
	pkg := execEvidencePackageOf(t, body)

	require.Len(t, pkg.Sections.Operations, 1)
	// Применимость git определить нельзя: команда не записана (§2.5).
	require.Equal(t, "no_data", pkg.Sections.Git.Status)
	require.Empty(t, pkg.Sections.Git.Commits)
	// Сборка/тесты не распознаны — без команд классификация невозможна.
	require.Empty(t, pkg.Sections.BuildTest)
	notes := strings.Join(pkg.Observability.Notes, "\n")
	require.Contains(t, notes, "команды не зафиксированы")
}

// ---------------------------------------------------------------------------
// Связка изменений
// ---------------------------------------------------------------------------

func TestExecEvidenceCorrelationLinks(t *testing.T) {
	server := execEvidenceFixture(t)
	execEvidenceSeedFull(t, server)

	status, body, _ := execEvidenceGet(t, server, "alicetoken", "/v1/desktop/runs/run-1/evidence-package")
	require.Equal(t, http.StatusOK, status)
	pkg := execEvidencePackageOf(t, body)

	change := pkg.Sections.FileChanges[0]
	byMandate := pkg.CorrelationIndex.ByMandate["mandate-1"]
	byOperation := pkg.CorrelationIndex.ByOperation["op-run-tests"]

	// Конкретное изменение связано с Run, Mandate и операцией (§12.4).
	require.Equal(t, "run-1", change.RunID)
	require.Equal(t, "mandate-1", change.MandateID)
	require.Equal(t, "op-run-tests", change.OperationID)
	require.Equal(t, "target-1", change.TargetID)
	require.Contains(t, byMandate.FileChanges, change.EventID)
	require.Contains(t, byMandate.Operations, "op-run-tests")
	require.Contains(t, byOperation.FileChanges, change.EventID)
	require.Contains(t, byOperation.Mandates, "mandate-1")

	// Операция git тоже связана с мандатом.
	require.Contains(t, byMandate.Operations, "op-git-commit")
	// HITL-решение связано с операцией запроса.
	require.Contains(t, pkg.CorrelationIndex.ByOperation["hitl-1"].Decisions, "hitl-1")
	// Каждый ключ индекса несёт run_id.
	require.Equal(t, "run-1", byMandate.RunID)
}

// ---------------------------------------------------------------------------
// Markdown-рендер
// ---------------------------------------------------------------------------

func TestExecEvidenceMarkdownReport(t *testing.T) {
	server := execEvidenceFixture(t)
	execEvidenceSeedFull(t, server)

	status, body, headers := execEvidenceGet(t, server, "alicetoken",
		"/v1/desktop/runs/run-1/evidence-package?format=markdown")
	require.Equal(t, http.StatusOK, status)
	require.True(t, strings.HasPrefix(headers.Get("Content-Type"), "text/markdown"))
	require.Contains(t, body, "# Пакет свидетельств — t1")
	for _, heading := range []string{
		"## 1. Исходное поручение",
		"## 2. Выданные полномочия",
		"## 3. Использованные среды",
		"## 4. История операций",
		"## 5. Изменения файлов",
		"## 6. Git",
		"## 7. Сборка и тестирование",
		"## 8. Артефакты",
		"## 9. Решения пользователя",
		"## 10. Результаты проверок",
		"## Связки (correlation)",
		"## Наблюдаемость",
	} {
		require.Contains(t, body, heading)
	}
	require.Contains(t, body, "Сборка падает — почини тесты")
	require.Contains(t, body, "mandate-1")
	require.Contains(t, body, "notes.md")
	require.Contains(t, body, "abc1234")
	require.Contains(t, body, "go test ./...")
	require.Contains(t, body, "применено")
}

func TestExecEvidenceMarkdownNoData(t *testing.T) {
	server := execEvidenceFixture(t)
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	server.journal.add(execEvidenceObsEvent("run.started", base, "run-1", "user-1", "proj-a", map[string]any{
		"request": "разовое задание",
	}))

	status, body, _ := execEvidenceGet(t, server, "alicetoken",
		"/v1/desktop/runs/run-1/evidence-package?format=markdown")
	require.Equal(t, http.StatusOK, status)
	// Пустые секции честно помечены «Нет данных», а не опущены молча.
	require.Contains(t, body, "_Нет данных: полномочия не зафиксированы._")
	require.Contains(t, body, "_Нет данных: изменения файлов не зафиксированы._")
	require.Contains(t, body, "_Нет данных: решения пользователя не зафиксированы._")
	require.Contains(t, body, "git-активность не зафиксирована")
	require.Contains(t, body, "разовое задание")
}

// ---------------------------------------------------------------------------
// Доступ: RBAC, владение, видимость проектов, формат
// ---------------------------------------------------------------------------

func TestExecEvidenceForeignRunIs404(t *testing.T) {
	server := execEvidenceFixture(t)
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	server.journal.add(execEvidenceObsEvent("run.started", base, "run-foreign", "user-2", "proj-a", nil))

	// Чужой ран — 404 без раскрытия существования.
	status, body, _ := execEvidenceGet(t, server, "alicetoken", "/v1/desktop/runs/run-foreign/evidence-package")
	require.Equal(t, http.StatusNotFound, status)
	require.Contains(t, body, "not found")
	// Неизвестный ран — тот же ответ.
	status, _, _ = execEvidenceGet(t, server, "alicetoken", "/v1/desktop/runs/absent/evidence-package")
	require.Equal(t, http.StatusNotFound, status)
}

func TestExecEvidenceProjectVisibility(t *testing.T) {
	server := execEvidenceFixture(t)
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	server.journal.add(execEvidenceObsEvent("run.started", base, "run-1", "user-1", "proj-b", nil))

	// Событие рана вне проектов principal'а скрыто — ран неизвестен (404).
	status, _, _ := execEvidenceGet(t, server, "projtoken", "/v1/desktop/runs/run-1/evidence-package")
	require.Equal(t, http.StatusNotFound, status)
	// Владелец со всеми проектами видит ран.
	status, _, _ = execEvidenceGet(t, server, "alicetoken", "/v1/desktop/runs/run-1/evidence-package")
	require.Equal(t, http.StatusOK, status)
}

func TestExecEvidenceRequiresAuthentication(t *testing.T) {
	server := execEvidenceFixture(t)
	status, _, _ := execEvidenceGet(t, server, "", "/v1/desktop/runs/run-1/evidence-package")
	require.Equal(t, http.StatusUnauthorized, status)
}

func TestExecEvidenceFormatValidation(t *testing.T) {
	server := execEvidenceFixture(t)
	execEvidenceSeedFull(t, server)

	status, body, _ := execEvidenceGet(t, server, "alicetoken",
		"/v1/desktop/runs/run-1/evidence-package?format=xml")
	require.Equal(t, http.StatusBadRequest, status)
	require.Contains(t, body, "invalid_format")

	// Без format — JSON; явный json — тот же JSON.
	_, plain, _ := execEvidenceGet(t, server, "alicetoken", "/v1/desktop/runs/run-1/evidence-package")
	_, explicit, _ := execEvidenceGet(t, server, "alicetoken",
		"/v1/desktop/runs/run-1/evidence-package?format=json")
	require.Equal(t, plain, explicit)
}

// ---------------------------------------------------------------------------
// §5.3–5.5: чувствительные секции, аудит чтения, экспорт без обхода
// ---------------------------------------------------------------------------

func TestExecEvidenceSensitiveSectionsGatedAndAudited(t *testing.T) {
	server := execEvidenceFixture(t)
	execEvidenceSeedFull(t, server)

	// readertoken (без View Sensitive Output): вывод операций опущен,
	// метаданные, мандаты и изменения видны (эти права входят в роли).
	status, body, _ := execEvidenceGet(t, server, "readertoken", "/v1/desktop/runs/run-1/evidence-package")
	require.Equal(t, http.StatusOK, status)
	plain := execEvidencePackageOf(t, body)
	require.NotEmpty(t, plain.Sections.Operations)
	for _, op := range plain.Sections.Operations {
		require.Empty(t, op.Output, "без View Sensitive Output вывод опускается (§5.4/§5.5)")
	}
	require.NotEmpty(t, plain.Sections.BuildTest)
	require.Empty(t, plain.Sections.BuildTest[0].OutputTail)
	require.Len(t, plain.Sections.FileChanges, 1, "View Changes входит в роли reader")

	// Аудит (§5.3): пакет и дифф прочитаны, вывод — нет (не отдавался).
	actions := strings.Join(server.store.auditActions(), "\n")
	require.Contains(t, actions, "reader/execution_evidence.viewed/run/run-1")
	require.Contains(t, actions, "reader/file_diff.viewed/run/run-1")
	require.Contains(t, actions, "reader/mandate_details.viewed/mandate/mandate-1", "детали ограниченного мандата — под аудитом")
	require.NotContains(t, actions, workspace.AuditOperationOutputViewed, "вывод не читался — аудита вывода нет")

	// Экспорт (markdown) — тот же фильтр: обходной путь не отдаёт чувствительное.
	status, markdown, _ := execEvidenceGet(t, server, "readertoken", "/v1/desktop/runs/run-1/evidence-package?format=markdown")
	require.Equal(t, http.StatusOK, status)
	require.NotContains(t, markdown, "PASS", "экспорт не обходит View Sensitive Output (§5.5)")
	require.Contains(t, markdown, "notes.md", "diff-секции экспортируются с View Changes")

	// С явным grant вывод отдаётся и фиксируется аудитом (полный контур — в
	// TestExecEvidencePackageFullSections).
	resetSensitiveAuditDedupe()
	status, body, _ = execEvidenceGet(t, server, "alicetoken", "/v1/desktop/runs/run-1/evidence-package")
	require.Equal(t, http.StatusOK, status)
	granted := execEvidencePackageOf(t, body)
	require.NotEmpty(t, granted.Sections.BuildTest[0].OutputTail)
	actions = strings.Join(server.store.auditActions(), "\n")
	require.Contains(t, actions, "alice/"+workspace.AuditOperationOutputViewed+"/run/run-1")
}

func TestExecEvidenceSectionPermissionFilter(t *testing.T) {
	// §5.5: пользователь без View Changes не получает diff; без View Mandates —
	// детали мандатов. Встроенные роли несут оба права, поэтому фильтр проверяется
	// на составной роли (§5.1 «составление ролей из permissions»).
	pkg := execEvidencePackage{
		Sections: execEvidenceSections{
			Mandates:    []execEvidenceMandate{{MandateID: "m-1", ScopeKind: "run", Constraints: map[string]any{"allowed_paths": []string{"/tmp"}}}},
			FileChanges: []execEvidenceFileChange{{Path: "a.txt", Op: "write"}},
			Git:         execEvidenceGit{DiffSummary: "-secret +line"},
			Operations:  []execstream.OperationSummary{{OperationID: "op-1", Output: "ok", Error: "boom"}},
			BuildTest:   []execEvidenceBuildTest{{OperationID: "op-2", OutputTail: "PASS"}},
		},
	}

	full := execEvidenceApplyPermissions(pkg, execEvidencePermissions{Mandates: true, Changes: true, Sensitive: true})
	require.Len(t, full.Sections.Mandates, 1)
	require.Len(t, full.Sections.FileChanges, 1)
	require.Equal(t, "-secret +line", full.Sections.Git.DiffSummary)
	require.Equal(t, "ok", full.Sections.Operations[0].Output)

	filtered := execEvidenceApplyPermissions(pkg, execEvidencePermissions{})
	require.Empty(t, filtered.Sections.Mandates)
	require.Empty(t, filtered.Sections.FileChanges)
	require.Empty(t, filtered.Sections.Git.DiffSummary)
	require.Empty(t, filtered.Sections.Operations[0].Output)
	require.Empty(t, filtered.Sections.BuildTest[0].OutputTail)
	require.Equal(t, "boom", filtered.Sections.Operations[0].Error, "причина ошибки — метаданные")

	// Маскирование секретов до передачи клиенту (§5.4).
	leaky := execEvidencePackage{
		Sections: execEvidenceSections{
			Git:        execEvidenceGit{DiffSummary: "key ghp_abcdefghijklmnopqrstuvwxyz123456"},
			Operations: []execstream.OperationSummary{{OperationID: "op-3", Output: "token ghp_abcdefghijklmnopqrstuvwxyz123456"}},
		},
	}
	masked := execEvidenceApplyPermissions(leaky, execEvidencePermissions{Changes: true, Sensitive: true})
	require.NotContains(t, masked.Sections.Git.DiffSummary, "ghp_")
	require.NotContains(t, masked.Sections.Operations[0].Output, "ghp_")
	require.Contains(t, masked.Sections.Operations[0].Output, "<redacted:github_token>")
}

// ---------------------------------------------------------------------------
// Без хранилища и мелкие помощники
// ---------------------------------------------------------------------------

func TestExecEvidenceWithoutStore(t *testing.T) {
	gate, err := controlplane.NewGate("alicetoken:alice:operator:*")
	require.NoError(t, err)
	journal := &execEvidenceJournalFake{}
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	// Без Users резолвится только идентификатор principal'а (alicetoken → alice).
	journal.add(execEvidenceObsEvent("run.started", base, "run-1", "alice", "", map[string]any{
		"request": "без хранилища",
	}))
	mux := http.NewServeMux()
	RegisterExecutionEvidenceRoutes(mux, ExecutionEvidenceDeps{
		Gate: gate, Events: journal, // Store: nil — пакет только из журнала
		Now: func() time.Time { return base },
	})
	server := httptest.NewServer(gate.Authenticate(mux))
	defer server.Close()

	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet,
		server.URL+"/v1/desktop/runs/run-1/evidence-package", nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer alicetoken")
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode)

	pkg := execEvidencePackageOf(t, string(raw))
	require.True(t, pkg.Sections.Assignment.Known)
	require.Empty(t, pkg.Sections.Artifacts)
	require.Contains(t, strings.Join(pkg.Observability.Notes, "\n"), "workspace-хранилище не подключено")
}

func TestExecEvidenceCommandLineHelpers(t *testing.T) {
	// JSON аргументов run_command → командная строка.
	require.Equal(t, "go test ./...", execEvidenceCommandLine(`{"command":["go","test","./..."]}`))
	require.Equal(t, "make build", execEvidenceCommandLine(`{"cmd":"make build"}`))
	// JSON без командного ключа командой не является.
	require.Empty(t, execEvidenceCommandLine(`{"note":"без команды"}`))
	// Обычная строка проходит как есть; JSON-подобная оболочка команды не ломает.
	require.Equal(t, "{ echo hi; }", execEvidenceCommandLine("{ echo hi; }"))

	// Классификация git-команд (включая глобальные флаги).
	require.Equal(t, "commit", execEvidenceGitKind("git commit -m fix"))
	require.Equal(t, "diff", execEvidenceGitKind("git diff --stat"))
	require.Equal(t, "diff", execEvidenceGitKind("git --no-pager diff"))
	require.Equal(t, "commit", execEvidenceGitKind("cd repo && git commit -m x"))
	require.Equal(t, "", execEvidenceGitKind("echo git is nice"))
	require.Equal(t, "", execEvidenceGitKind("go test ./..."))

	// Извлечение commit из вывода git commit.
	op := execstream.OperationSummary{OperationID: "op-1", EventIDs: []string{"ev-1"}}
	commit, ok := execEvidenceParseCommitOutput("[master (root-commit) abc1234] первый коммит", op)
	require.True(t, ok)
	require.Equal(t, "abc1234", commit.Hash)
	require.Equal(t, "master", commit.Branch)
	require.Equal(t, "первый коммит", commit.Subject)
	require.Equal(t, "command_output", commit.Source)
	_, ok = execEvidenceParseCommitOutput("nothing to commit, working tree clean", op)
	require.False(t, ok)

	// Сущность события из детерминированного id (EventID execstream).
	require.Equal(t, "al-1", execEvidenceEventEntity("ecp/alert.created/al-1/2026-12-16T12:10:00Z", "alert.created"))
	require.Equal(t, "", execEvidenceEventEntity("ev/tool.started/120000", "tool.started"))
}
