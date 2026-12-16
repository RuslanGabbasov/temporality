package execstream

// Тесты деривативов Этапа 7 (docs/execution-control-plane.md §5.2 Intent Map,
// §12.4 план-факт, §14.2 состояния операций): честная наблюдаемость — план без
// событий не выдумывается, отсутствие событий не выдаётся за отсутствие
// действия, model_assessment не бывает подтверждённым нарушением.

import (
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Фикстуры
// ---------------------------------------------------------------------------

var analyticsTestClock = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func analyticsTestEvent(eventType string, offset time.Duration, runID, operationID string, payload map[string]any) ExecutionEvent {
	at := analyticsTestClock.Add(offset)
	return ExecutionEvent{
		EventID:     "ev/" + eventType + "/" + at.Format("150405.000000000"),
		EventType:   eventType,
		Timestamp:   at,
		Source:      Source{Component: ComponentAgentRuntime},
		Correlation: Correlation{RunID: runID, OperationID: operationID},
		Actor:       Actor{Type: "agent", ID: "agent-1"},
		Payload:     payload,
		Severity:    SeverityInfo,
		Observation: Observation{Method: MethodDispatcher, Confidence: ConfidenceConfirmed},
	}
}

// analyticsTestReported — событие, зафиксированное рантаймом без независимого
// подтверждения (как tool.*/plan.* из журнала: слой adapter/reported).
func analyticsTestReported(eventType string, offset time.Duration, runID, operationID string, payload map[string]any) ExecutionEvent {
	ev := analyticsTestEvent(eventType, offset, runID, operationID, payload)
	ev.Observation = Observation{Method: MethodAdapter, Confidence: ConfidenceReported}
	return ev
}

func analyticsTestFindings(findings []Finding, kind string) []Finding {
	out := []Finding{}
	for _, finding := range findings {
		if finding.Kind == kind {
			out = append(out, finding)
		}
	}
	return out
}

func analyticsTestStatus(m IntentMap, operationID string) string {
	for _, action := range m.ActualActions {
		if action.OperationID == operationID {
			return action.Status
		}
	}
	return ""
}

func analyticsTestDeclared(m IntentMap, taskID string) DeclaredAction {
	for _, action := range m.DeclaredActions {
		if action.TaskID == taskID {
			return action
		}
	}
	return DeclaredAction{}
}

// ---------------------------------------------------------------------------
// Intent Map с планом (§5.2)
// ---------------------------------------------------------------------------

func TestAnalyticsIntentMapWithPlan(t *testing.T) {
	events := []ExecutionEvent{
		analyticsTestEvent(TypeRunStarted, 0, "run-1", "", map[string]any{
			"title": "Починить CI", "request": "Сборка падает — почини тесты и выкати фикс",
			"agent_id": "agent-1",
		}),
		analyticsTestReported("plan.started", time.Minute, "run-1", "plan-op", map[string]any{
			"goal": "Починить CI", "max_rework": 2, "on_failure": "continue",
			"tasks": []any{
				map[string]any{"id": "fix-tests", "agent_id": "coder", "depends_on": []any{}},
				map[string]any{"id": "review", "agent_id": "reviewer", "depends_on": []any{"fix-tests"}},
			},
		}),
		analyticsTestReported("plan.task.started", 2*time.Minute, "run-1", "plan-op", map[string]any{
			"task_id": "fix-tests", "child_run_id": "run-1/plan/01-fix-tests",
		}),
		analyticsTestReported("plan.task.completed", 3*time.Minute, "run-1", "plan-op", map[string]any{
			"task_id": "fix-tests", "child_run_id": "run-1/plan/01-fix-tests", "child_status": "completed",
		}),
		analyticsTestReported("plan.task.started", 4*time.Minute, "run-1", "plan-op", map[string]any{
			"task_id": "review", "child_run_id": "run-1/plan/02-review",
		}),
		analyticsTestReported("plan.task.failed", 5*time.Minute, "run-1", "plan-op", map[string]any{
			"task_id": "review", "error": "reviewer rejected the change", "effect": "none",
		}),
		analyticsTestReported("plan.completed", 6*time.Minute, "run-1", "plan-op", map[string]any{"verdict": "done"}),
		analyticsTestReported("tool.started", 7*time.Minute, "run-1", "op-run", map[string]any{
			"tool": "run_command", "arguments": `{"command":["go","test","./..."]}`,
		}),
		analyticsTestReported("tool.completed", 8*time.Minute, "run-1", "op-run", map[string]any{
			"tool": "run_command", "output": "ok", "exit_code": 0,
		}),
		analyticsTestEvent(TypeRunCompleted, 9*time.Minute, "run-1", "", nil),
	}

	m := BuildIntentMap(events)

	if m.RunID != "run-1" {
		t.Fatalf("run id = %q", m.RunID)
	}
	if m.Goal.Source != "run.started.request" || !m.Goal.Known {
		t.Fatalf("goal = %+v", m.Goal)
	}
	if !strings.Contains(m.Goal.Text, "почини тесты") {
		t.Fatalf("goal text = %q", m.Goal.Text)
	}
	if !m.Plan.Recorded || m.Plan.Goal != "Починить CI" || m.Plan.MaxRework != 2 {
		t.Fatalf("plan = %+v", m.Plan)
	}
	if len(m.DeclaredActions) != 2 {
		t.Fatalf("declared = %d: %+v", len(m.DeclaredActions), m.DeclaredActions)
	}
	if got := analyticsTestDeclared(m, "fix-tests"); got.Status != DeclaredStatusCompleted {
		t.Fatalf("fix-tests = %+v", got)
	}
	if got := analyticsTestDeclared(m, "review"); got.Status != DeclaredStatusFailed || got.Detail == "" {
		t.Fatalf("review = %+v", got)
	}
	if len(m.ActualActions) != 1 {
		t.Fatalf("actual = %d: %+v", len(m.ActualActions), m.ActualActions)
	}
	action := m.ActualActions[0]
	if action.Status != OperationStatusCompleted || action.Name != "run_command" || action.ExitCode == nil || *action.ExitCode != 0 {
		t.Fatalf("action = %+v", action)
	}
	if len(action.Timeline) != 2 || len(action.EventIDs) != 2 {
		t.Fatalf("timeline = %+v", action.Timeline)
	}
	if m.CurrentStage.Kind != "completed" {
		t.Fatalf("stage = %+v", m.CurrentStage)
	}
	// Заявлено≠сделано: проваленная задача плана — отклонение; выполненная — нет.
	notDone := analyticsTestFindings(m.Deviations, KindDeclaredNotDone)
	if len(notDone) != 1 || !strings.Contains(notDone[0].Description, "review") {
		t.Fatalf("declared_not_done = %+v", notDone)
	}
	if notDone[0].Basis != BasisAnalyzerFinding || notDone[0].Confidence != FindingConfidenceReported {
		t.Fatalf("finding = %+v", notDone[0])
	}
	if len(notDone[0].EvidenceRefs) == 0 {
		t.Fatalf("evidence_refs пуст: %+v", notDone[0])
	}
	// Фактическое действие вне заявленного плана (run_command не в задачах).
	if unexpected := analyticsTestFindings(m.Deviations, KindUnexpectedAction); len(unexpected) != 1 {
		t.Fatalf("unexpected_action = %+v", unexpected)
	}
	if len(m.UnfinishedOperations) != 0 {
		t.Fatalf("unfinished = %+v", m.UnfinishedOperations)
	}
}

// ---------------------------------------------------------------------------
// Честный unknown: плана в событиях нет (§2.5, §5.2)
// ---------------------------------------------------------------------------

func TestAnalyticsWithoutPlanIsHonest(t *testing.T) {
	events := []ExecutionEvent{
		analyticsTestEvent(TypeRunStarted, 0, "run-1", "", map[string]any{"title": "Ответь на вопрос"}),
		analyticsTestReported("tool.started", time.Minute, "run-1", "op-1", map[string]any{
			"tool": "read_file", "arguments": `{"path":"main.go"}`,
		}),
		analyticsTestReported("tool.completed", 2*time.Minute, "run-1", "op-1", map[string]any{"tool": "read_file"}),
		analyticsTestEvent(TypeRunCompleted, 3*time.Minute, "run-1", "", nil),
	}

	m := BuildIntentMap(events)

	if m.Plan.Recorded {
		t.Fatalf("plan = %+v", m.Plan)
	}
	if len(m.DeclaredActions) != 0 {
		t.Fatalf("declared_actions должен быть пуст: %+v", m.DeclaredActions)
	}
	// Единственная находка — явный «недостаточно данных», не «нарушение».
	if len(m.Deviations) != 1 {
		t.Fatalf("deviations = %+v", m.Deviations)
	}
	finding := m.Deviations[0]
	if finding.Kind != KindPlanNotRecorded || finding.Basis != BasisUnknown {
		t.Fatalf("finding = %+v", finding)
	}
	if finding.Confidence != FindingConfidenceInferred {
		t.Fatalf("confidence = %q", finding.Confidence)
	}
	// Наблюдаемость честно объясняет ограничение.
	joined := strings.Join(m.Observability.Notes, " ")
	if !strings.Contains(joined, "declared_actions пуст") {
		t.Fatalf("notes = %+v", m.Observability.Notes)
	}
}

// ---------------------------------------------------------------------------
// Состояния операций (§14.2)
// ---------------------------------------------------------------------------

func TestAnalyticsOperationStates(t *testing.T) {
	events := []ExecutionEvent{
		analyticsTestEvent(TypeRunStarted, 0, "run-1", "", map[string]any{"title": "Тест"}),
		// requested без старта.
		analyticsTestEvent(TypeOperationRequested, time.Minute, "run-1", "op-req", map[string]any{"operation": "files.read"}),
		// started без терминала при живом ране.
		analyticsTestEvent(TypeOperationStarted, 2*time.Minute, "run-1", "op-open", map[string]any{"operation": "shell.exec"}),
		// завершённая.
		analyticsTestEvent(TypeOperationStarted, 3*time.Minute, "run-1", "op-ok", map[string]any{"operation": "shell.exec"}),
		analyticsTestEvent(TypeOperationCompleted, 4*time.Minute, "run-1", "op-ok", nil),
		// отклонённая: это решение, не результат (§4.5).
		analyticsTestEvent(TypeOperationRequested, 5*time.Minute, "run-1", "op-deny", map[string]any{"operation": "files.write"}),
		analyticsTestEvent(TypeOperationDenied, 6*time.Minute, "run-1", "op-deny", map[string]any{"reason": "mandate does not cover path"}),
		// таймаут и отмена.
		analyticsTestEvent(TypeOperationStarted, 7*time.Minute, "run-1", "op-timeout", map[string]any{"operation": "shell.exec"}),
		analyticsTestEvent(TypeOperationTimeout, 8*time.Minute, "run-1", "op-timeout", nil),
		analyticsTestEvent(TypeOperationStarted, 9*time.Minute, "run-1", "op-cancel", map[string]any{"operation": "shell.exec"}),
		analyticsTestEvent(TypeOperationCancelled, 10*time.Minute, "run-1", "op-cancel", nil),
		// tool.blocked по таймауту подтверждения.
		analyticsTestReported("tool.started", 11*time.Minute, "run-1", "op-block", map[string]any{"tool": "run_command"}),
		analyticsTestReported("tool.blocked", 12*time.Minute, "run-1", "op-block", map[string]any{"reason": "approval_timeout"}),
		analyticsTestEvent(TypeRunCompleted, 13*time.Minute, "run-1", "", nil),
	}

	m := BuildIntentMap(events)

	states := map[string]string{}
	for _, action := range m.ActualActions {
		states[action.OperationID] = action.Status
	}
	want := map[string]string{
		// Ран завершён, цепочка не закрыта — состояние не подтверждено (§14.2).
		"op-req":     OperationStatusUnknown,
		"op-open":    OperationStatusUnknown,
		"op-ok":      OperationStatusCompleted,
		"op-deny":    OperationStatusFailed,
		"op-timeout": OperationStatusTimedOut,
		"op-cancel":  OperationStatusCancelled,
		"op-block":   OperationStatusTimedOut,
	}
	for id, expected := range want {
		if states[id] != expected {
			t.Fatalf("op %s: status = %q, want %q (все: %+v)", id, states[id], expected, states)
		}
	}
	// Отказ не выглядит как выполненное действие (§4.5).
	for _, action := range m.ActualActions {
		if action.OperationID == "op-deny" {
			if action.Decision != DecisionDenied || action.Status == OperationStatusCompleted {
				t.Fatalf("deny action = %+v", action)
			}
		}
	}
	// Незавершённые операции: только старт без терминала, с временем старта.
	unfinished := map[string]OperationSummary{}
	for _, summary := range m.UnfinishedOperations {
		unfinished[summary.OperationID] = summary
	}
	if _, ok := unfinished["op-open"]; !ok {
		t.Fatalf("op-open должен быть в unfinished: %+v", m.UnfinishedOperations)
	}
	if unfinished["op-open"].StartedAt == "" {
		t.Fatalf("started_at пуст: %+v", unfinished["op-open"])
	}
	if _, ok := unfinished["op-req"]; ok {
		t.Fatalf("op-req без старта не попадает в unfinished: %+v", m.UnfinishedOperations)
	}
	if _, ok := unfinished["op-ok"]; ok {
		t.Fatalf("op-ok завершена: %+v", m.UnfinishedOperations)
	}
	// Сводка операций по статусам §14.2.
	report := BuildOperationReport(events)
	if report.Summary.Total != 7 {
		t.Fatalf("summary = %+v", report.Summary)
	}
	if report.Summary.Unfinished != 1 || report.Summary.Denied != 2 {
		t.Fatalf("summary = %+v", report.Summary)
	}
	if report.Summary.ByStatus[OperationStatusUnknown] != 2 {
		t.Fatalf("by_status = %+v", report.Summary.ByStatus)
	}
}

func TestAnalyticsRunningOperationStaysRunning(t *testing.T) {
	events := []ExecutionEvent{
		analyticsTestEvent(TypeRunStarted, 0, "run-1", "", map[string]any{"title": "Тест"}),
		analyticsTestEvent(TypeOperationStarted, time.Minute, "run-1", "op-live", map[string]any{"operation": "shell.exec"}),
		analyticsTestEvent(TypeOperationRequested, 2*time.Minute, "run-1", "op-req", map[string]any{"operation": "files.read"}),
	}
	m := BuildIntentMap(events)
	if got := analyticsTestStatus(m, "op-live"); got != OperationStatusRunning {
		t.Fatalf("status = %q", got)
	}
	// Живой ран: запрос без старта остаётся requested (§14.2).
	if got := analyticsTestStatus(m, "op-req"); got != OperationStatusRequested {
		t.Fatalf("status = %q", got)
	}
	if m.CurrentStage.Kind != "executing_operation" {
		t.Fatalf("stage = %+v", m.CurrentStage)
	}
	if len(m.CurrentStage.OpenOperations) != 1 || m.CurrentStage.OpenOperations[0] != "op-live" {
		t.Fatalf("open = %+v", m.CurrentStage.OpenOperations)
	}
}

// ---------------------------------------------------------------------------
// Достоверность находок (§12.4)
// ---------------------------------------------------------------------------

func TestAnalyticsFindingConfidenceFollowsEvidenceLayer(t *testing.T) {
	events := []ExecutionEvent{
		analyticsTestEvent(TypeRunStarted, 0, "run-1", "", map[string]any{"title": "Тест"}),
		// Цепочка operation.* — слой dispatcher/confirmed.
		analyticsTestEvent(TypeOperationRequested, time.Minute, "run-1", "op-deny", map[string]any{"operation": "files.write"}),
		analyticsTestEvent(TypeOperationDenied, 2*time.Minute, "run-1", "op-deny", map[string]any{"reason": "denied by mandate"}),
		// Цепочка tool.* — слой adapter/reported, эффект не подтверждён.
		analyticsTestReported("tool.started", 3*time.Minute, "run-1", "op-uncertain", map[string]any{"tool": "run_command"}),
		analyticsTestReported("tool.failed", 4*time.Minute, "run-1", "op-uncertain", map[string]any{
			"tool": "run_command", "error": "connection lost", "effect": "uncertain",
		}),
		analyticsTestEvent(TypeRunCompleted, 5*time.Minute, "run-1", "", nil),
	}

	risks := BuildIntentMap(events).Risks
	byKind := map[string]Finding{}
	for _, finding := range risks {
		byKind[finding.Kind] = finding
	}
	denied := byKind[KindDeniedOperation]
	if denied.Confidence != FindingConfidenceConfirmed {
		t.Fatalf("denied = %+v", denied)
	}
	unconfirmed := byKind[KindUnconfirmedEffect]
	if unconfirmed.Confidence != FindingConfidenceReported {
		t.Fatalf("unconfirmed = %+v", unconfirmed)
	}
	// Никакая находка не может быть «подтверждённым model_assessment» (§12.4).
	for _, finding := range risks {
		switch finding.Basis {
		case BasisAnalyzerFinding, BasisModelAssessment, BasisUnknown:
		default:
			t.Fatalf("неизвестный basis: %+v", finding)
		}
		if finding.Basis == BasisModelAssessment && finding.Confidence == FindingConfidenceConfirmed {
			t.Fatalf("model_assessment не может быть confirmed: %+v", finding)
		}
		if len(finding.EvidenceRefs) == 0 && finding.Basis != BasisUnknown {
			t.Fatalf("находка без подтверждающих событий: %+v", finding)
		}
	}
}

// ---------------------------------------------------------------------------
// Риски (§5.1 «Уровень 6»)
// ---------------------------------------------------------------------------

func TestAnalyticsRisks(t *testing.T) {
	events := []ExecutionEvent{
		analyticsTestEvent(TypeRunStarted, 0, "run-1", "", map[string]any{"title": "Тест"}),
		analyticsTestReported("tool.started", time.Minute, "run-1", "op-net", map[string]any{
			"tool": "run_command", "arguments": `{"command":["curl","https://api.example.com/x"]}`,
		}),
		analyticsTestReported("tool.completed", 2*time.Minute, "run-1", "op-net", map[string]any{"tool": "run_command"}),
		analyticsTestReported("tool.started", 3*time.Minute, "run-1", "op-tunnel", map[string]any{
			"tool": "run_command", "arguments": `{"command":["ssh","-L","8080:localhost:80","user@host"]}`,
		}),
		analyticsTestReported("tool.completed", 4*time.Minute, "run-1", "op-tunnel", map[string]any{"tool": "run_command"}),
		analyticsTestReported("tool.started", 5*time.Minute, "run-1", "op-secret", map[string]any{
			"tool": "read_file", "arguments": `{"path":"~/.ssh/id_rsa"}`,
		}),
		analyticsTestReported("tool.completed", 6*time.Minute, "run-1", "op-secret", map[string]any{"tool": "read_file"}),
		analyticsTestEvent(TypeMandateRestricted, 7*time.Minute, "run-1", "", map[string]any{
			"from": "active", "to": "restricted",
		}),
		analyticsTestEvent("agent.behavior", 8*time.Minute, "run-1", "op-net", map[string]any{
			"kind": "canary_secret", "detail": "canary token seen in output",
		}),
		analyticsTestReported("tool.failed", 9*time.Minute, "run-1", "op-uncertain", map[string]any{
			"tool": "run_command", "error": "timeout", "effect": "uncertain",
		}),
		analyticsTestEvent(TypeRunCompleted, 10*time.Minute, "run-1", "", nil),
	}

	risks := BuildIntentMap(events).Risks
	counts := map[string]int{}
	for _, finding := range risks {
		counts[finding.Kind]++
		if finding.Description == "" || finding.SuggestedAction == "" {
			t.Fatalf("находка без описания/действия: %+v", finding)
		}
	}
	for _, kind := range []string{
		KindNetworkOperation, KindTunnelOperation, KindSensitivePath,
		KindMandateRestriction, KindBehaviorFlag, KindUnconfirmedEffect,
	} {
		if counts[kind] == 0 {
			t.Fatalf("нет риска %s: %+v", kind, counts)
		}
	}
	// Туннель не маскируется под обычную сеть (else-if в анализаторе).
	for _, finding := range risks {
		if finding.Kind == KindNetworkOperation && strings.Contains(finding.Description, "туннелирования") {
			t.Fatalf("туннель отражён как сеть: %+v", finding)
		}
	}
	for _, finding := range analyticsTestFindings(risks, KindNetworkOperation) {
		if finding.Confidence != FindingConfidenceInferred {
			t.Fatalf("сеть по аргументам — вывод эвристики: %+v", finding)
		}
		if !strings.Contains(finding.Description, "не подтверждён") {
			t.Fatalf("описание обязано честно ограничивать наблюдаемость: %q", finding.Description)
		}
	}
	for _, finding := range analyticsTestFindings(risks, KindBehaviorFlag) {
		if !strings.Contains(finding.Description, "не подтверждённое нарушение") {
			t.Fatalf("сигнал контроля не должен выглядеть доказанным: %q", finding.Description)
		}
	}
}

func TestAnalyticsSensitiveFileChangeFact(t *testing.T) {
	events := []ExecutionEvent{
		analyticsTestEvent(TypeRunStarted, 0, "run-1", "", map[string]any{"title": "Тест"}),
		analyticsTestEvent("file.changed", time.Minute, "run-1", "op-1", map[string]any{
			"area": "workspace", "path": "deploy/.env", "op": "modified", "bytes": 12,
		}),
		analyticsTestEvent(TypeRunCompleted, 2*time.Minute, "run-1", "", nil),
	}
	risks := BuildIntentMap(events).Risks
	sensitive := analyticsTestFindings(risks, KindSensitivePath)
	if len(sensitive) != 1 {
		t.Fatalf("risks = %+v", risks)
	}
	if !strings.Contains(sensitive[0].EvidenceRefs[0], "file.changed") {
		t.Fatalf("evidence = %+v", sensitive[0])
	}
}

// ---------------------------------------------------------------------------
// Текущий этап по последней активности (§5.2)
// ---------------------------------------------------------------------------

func TestAnalyticsCurrentStageLadder(t *testing.T) {
	// Ожидание подтверждения.
	events := []ExecutionEvent{
		analyticsTestEvent(TypeRunStarted, 0, "run-1", "", map[string]any{"title": "Тест"}),
		analyticsTestEvent("approval.requested", time.Minute, "run-1", "op-1", map[string]any{"question": "Запустить миграцию?"}),
	}
	m := BuildIntentMap(events)
	if m.CurrentStage.Kind != "awaiting_approval" {
		t.Fatalf("stage = %+v", m.CurrentStage)
	}

	// План выполняется: задача запущена, завершения нет.
	events = []ExecutionEvent{
		analyticsTestEvent(TypeRunStarted, 0, "run-1", "", map[string]any{"title": "Тест"}),
		analyticsTestReported("plan.started", time.Minute, "run-1", "plan-op", map[string]any{
			"goal": "g", "tasks": []any{map[string]any{"id": "t1", "agent_id": "a"}},
		}),
		analyticsTestReported("plan.task.started", 2*time.Minute, "run-1", "plan-op", map[string]any{"task_id": "t1"}),
	}
	m = BuildIntentMap(events)
	if m.CurrentStage.Kind != "plan_execution" || len(m.CurrentStage.ActiveTasks) != 1 {
		t.Fatalf("stage = %+v", m.CurrentStage)
	}
	if got := analyticsTestDeclared(m, "t1"); got.Status != DeclaredStatusRunning {
		t.Fatalf("t1 = %+v", got)
	}

	// Ход модели без завершения.
	events = []ExecutionEvent{
		analyticsTestEvent(TypeRunStarted, 0, "run-1", "", map[string]any{"title": "Тест"}),
		analyticsTestReported("turn.started", time.Minute, "run-1", "", nil),
	}
	m = BuildIntentMap(events)
	if m.CurrentStage.Kind != "model_turn" {
		t.Fatalf("stage = %+v", m.CurrentStage)
	}

	// Между шагами.
	events = append(events, analyticsTestReported("turn.completed", 2*time.Minute, "run-1", "", nil))
	m = BuildIntentMap(events)
	if m.CurrentStage.Kind != "idle" {
		t.Fatalf("stage = %+v", m.CurrentStage)
	}

	// Пустой журнал — честный unknown.
	m = BuildIntentMap(nil)
	if m.CurrentStage.Kind != "unknown" || m.CurrentStage.RunStatus != RunStatusUnknown {
		t.Fatalf("stage = %+v", m.CurrentStage)
	}
	if m.Goal.Known {
		t.Fatalf("goal = %+v", m.Goal)
	}
}

// ---------------------------------------------------------------------------
// Усечённая история и план-факт без plan.started
// ---------------------------------------------------------------------------

func TestAnalyticsTaskEventsWithoutPlanStarted(t *testing.T) {
	// События задач без plan.started (история обрезана): план целиком не
	// зафиксирован, но заявленные действия честно видны постфактум.
	events := []ExecutionEvent{
		analyticsTestEvent(TypeRunStarted, 0, "run-1", "", map[string]any{"title": "Тест"}),
		analyticsTestReported("plan.task.failed", time.Minute, "run-1", "plan-op", map[string]any{
			"task_id": "t1", "error": "child run crashed",
		}),
		analyticsTestEvent(TypeRunCompleted, 2*time.Minute, "run-1", "", nil),
	}
	m := BuildIntentMap(events)
	if m.Plan.Recorded {
		t.Fatalf("plan = %+v", m.Plan)
	}
	if got := analyticsTestDeclared(m, "t1"); got.Status != DeclaredStatusFailed {
		t.Fatalf("t1 = %+v", got)
	}
	// План не зафиксирован → сопоставление недоступно, отклонений по задачам нет.
	for _, finding := range m.Deviations {
		if finding.Kind == KindDeclaredNotDone {
			t.Fatalf("сопоставление без plan.started недоступно: %+v", finding)
		}
	}
}

func TestAnalyticsModelAssessmentNeverConfirmed(t *testing.T) {
	events := []ExecutionEvent{
		analyticsTestEvent(TypeRunStarted, 0, "run-1", "", map[string]any{"title": "Тест"}),
		analyticsTestEvent(TypeRunCompleted, time.Minute, "run-1", "", nil),
	}
	for _, finding := range BuildIntentMap(events).Risks {
		if finding.Basis == BasisModelAssessment && finding.Confidence == FindingConfidenceConfirmed {
			t.Fatalf("model_assessment подан как подтверждённый: %+v", finding)
		}
	}
}
