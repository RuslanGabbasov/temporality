package main

// Тесты Granular Authorization (§5.1–§5.5): модель 13 permissions, составление
// ролей, серверная проверка на каждый вызов, явная выдача View Sensitive
// Output, гранулярный аудит чтения и маскирование вывода.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// Модель прав (§5.1)
// ---------------------------------------------------------------------------

func TestPermissionsCatalogIsThirteenPermissions(t *testing.T) {
	require.Len(t, allPermissions, 13, "§5.1 требует ровно 13 permissions")
	require.Equal(t, []string{
		"View Run", "View Target", "View Operations", "View Sensitive Output",
		"View Changes", "View Mandates", "Send Instruction", "Pause Run",
		"Stop Operation", "Stop Run", "Manage Mandate", "Emergency Stop Target",
		"Manage Watches",
	}, Permissions(allPermissions...).Names(), "каталог §5.1 в каноническом порядке")
	require.Empty(t, PermissionSet{}.Names(), "пустой набор не даёт прав")
	require.Equal(t, []string{"View Run", "View Mandates"}, Permissions(PermViewMandates, PermViewRun).Names())
}

func TestPermissionsParsePermission(t *testing.T) {
	perm, ok := ParsePermission("view  sensitive   output")
	require.True(t, ok)
	require.Equal(t, PermViewSensitiveOutput, perm)
	_, ok = ParsePermission("Reboot Everything")
	require.False(t, ok)
}

func TestRoleCompositionFromPermissions(t *testing.T) {
	// §5.1: роли составляются из permissions.
	custom := ComposeRole("viewer-of-changes", PermViewRun, PermViewChanges)
	require.True(t, custom.Allows(PermViewChanges))
	require.False(t, custom.Allows(PermViewMandates))
	extended := custom.With(PermViewMandates)
	require.True(t, extended.Allows(PermViewMandates))
	require.False(t, custom.Allows(PermViewMandates), "With не мутирует исходный набор")
}

func TestBuiltInRolePermissionSets(t *testing.T) {
	reader := RolePermissions(controlplane.RoleReader)
	for _, perm := range []Permission{PermViewRun, PermViewTarget, PermViewOperations, PermViewChanges, PermViewMandates} {
		require.True(t, reader.Has(perm), "Reader = View*: %s", perm)
	}
	require.False(t, reader.Has(PermViewSensitiveOutput), "View Sensitive Output не входит в Reader")
	require.False(t, reader.Has(PermSendInstruction))
	require.False(t, reader.Has(PermManageWatches))

	operator := RolePermissions(controlplane.RoleOperator)
	for _, perm := range []Permission{
		PermSendInstruction, PermPauseRun, PermStopOperation, PermStopRun,
		PermManageMandate, PermEmergencyStopTarget, PermManageWatches,
	} {
		require.True(t, operator.Has(perm), "Operator управляет исполнением: %s", perm)
	}
	require.False(t, operator.Has(PermViewSensitiveOutput), "даже Operator без явного grant не видит вывод")

	admin := RolePermissions(controlplane.RoleAdmin)
	require.False(t, admin.Has(PermViewSensitiveOutput),
		"§5.2: админ ≠ автоматический View Sensitive Output — право выдаётся явно")
	for _, perm := range allPermissions {
		if perm == PermViewSensitiveOutput {
			continue
		}
		require.True(t, admin.Has(perm), "Admin = всё, кроме View Sensitive Output: %s", perm)
	}

	// Обратная совместимость: Writer исторически проходил reader-проверки.
	require.Equal(t, RolePermissions(controlplane.RoleReader).Names(), RolePermissions(controlplane.RoleWriter).Names())
}

func TestPrincipalPermissionsAddExplicitGrants(t *testing.T) {
	admin := controlplane.Principal{Subject: "root", Role: controlplane.RoleAdmin}
	require.False(t, principalPermissions(admin).Has(PermViewSensitiveOutput))

	granted := controlplane.Principal{
		Subject: "root", Role: controlplane.RoleAdmin,
		Grants: []string{"view sensitive output", "No Such Permission"},
	}
	perms := principalPermissions(granted)
	require.True(t, perms.Has(PermViewSensitiveOutput), "явный grant добавляет право независимо от роли")
	require.True(t, perms.Has(PermViewRun), "набор роли сохраняется")
}

// ---------------------------------------------------------------------------
// Серверная проверка (§5.2, §5.5)
// ---------------------------------------------------------------------------

// permissionProbe — маршрут-проба: проверяет allowPermission для заданного
// права и отдаёт результат requestHasPermission для не-пишущих проверок.
type permissionProbe struct {
	id    string
	perm  Permission
	write bool
}

var permissionProbes = []permissionProbe{
	{"view-run", PermViewRun, true},
	{"view-target", PermViewTarget, true},
	{"view-operations", PermViewOperations, true},
	{"sensitive", PermViewSensitiveOutput, true},
	{"view-changes", PermViewChanges, true},
	{"view-mandates", PermViewMandates, true},
	{"send-instruction", PermSendInstruction, true},
	{"pause-run", PermPauseRun, true},
	{"stop-operation", PermStopOperation, true},
	{"stop-run", PermStopRun, true},
	{"manage-mandate", PermManageMandate, true},
	{"emergency-stop", PermEmergencyStopTarget, true},
	{"manage-watches", PermManageWatches, true},
}

type permissionAuditFake struct {
	mu      sync.Mutex
	records []string
}

func (f *permissionAuditFake) RecordAccessAudit(_ context.Context, actor, action, entityKind, entityID string, details map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, actor+"|"+action+"|"+entityKind+"|"+entityID+"|"+details["data_type"].(string)+"|"+details["read_type"].(string))
	return nil
}

func (f *permissionAuditFake) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.records...)
}

// permissionTestServer — gate с токенами и пробами прав; auditor — захват
// аудита (маршрутизируется через auditSensitiveView).
func permissionTestServer(t *testing.T, tokens string) (*httptest.Server, *permissionAuditFake) {
	t.Helper()
	gate, err := controlplane.NewGate(tokens)
	require.NoError(t, err)
	resetSensitiveAuditDedupe()
	auditor := &permissionAuditFake{}
	mux := http.NewServeMux()
	probeByID := map[string]permissionProbe{}
	for _, probe := range permissionProbes {
		probeByID[probe.id] = probe
	}
	mux.HandleFunc("GET /probe/{id}", func(w http.ResponseWriter, r *http.Request) {
		probe, ok := probeByID[r.PathValue("id")]
		if !ok {
			writeError(w, http.StatusNotFound, errUnauthorized)
			return
		}
		if !allowPermission(w, r, gate, probe.perm) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"allowed": true})
	})
	mux.HandleFunc("GET /probe-project/{id}", func(w http.ResponseWriter, r *http.Request) {
		probe, ok := probeByID[r.PathValue("id")]
		if !ok {
			writeError(w, http.StatusNotFound, errUnauthorized)
			return
		}
		if !allowPermission(w, r, gate, probe.perm, r.URL.Query().Get("project")) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"allowed": true})
	})
	mux.HandleFunc("GET /has/{id}", func(w http.ResponseWriter, r *http.Request) {
		probe, ok := probeByID[r.PathValue("id")]
		if !ok {
			writeError(w, http.StatusNotFound, errUnauthorized)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"has": requestHasPermission(r, gate, probe.perm)})
	})
	mux.HandleFunc("GET /audit/{id}", func(w http.ResponseWriter, r *http.Request) {
		probe, ok := probeByID[r.PathValue("id")]
		if !ok {
			writeError(w, http.StatusNotFound, errUnauthorized)
			return
		}
		if !allowPermission(w, r, gate, probe.perm) {
			return
		}
		auditSensitiveView(r.Context(), auditor, r, workspace.AuditSensitiveOutputViewed, workspace.SensitiveViewAccess{
			DataType: "test_payload", EntityKind: "test", EntityID: r.URL.Query().Get("object"),
		}, sensitiveFingerprint(r.URL.Query().Get("object")))
		writeJSON(w, http.StatusOK, map[string]any{"allowed": true})
	})
	server := httptest.NewServer(gate.Authenticate(mux))
	t.Cleanup(server.Close)
	return server, auditor
}

func permissionGet(t *testing.T, server *httptest.Server, token, path string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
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

func TestAllowPermissionRoleMatrix(t *testing.T) {
	server, _ := permissionTestServer(t,
		"reader:reader:reader:*\nwriter:writer:writer:*\noperator:operator:operator:*\nadmin:admin:admin:*")
	cases := []struct {
		token string
		id    string
		want  int
	}{
		{"reader", "view-run", 200},
		{"reader", "view-operations", 200},
		{"reader", "view-changes", 200},
		{"reader", "view-mandates", 200},
		{"reader", "send-instruction", 403},
		{"reader", "pause-run", 403},
		{"reader", "stop-operation", 403},
		{"reader", "stop-run", 403},
		{"reader", "manage-mandate", 403},
		{"reader", "emergency-stop", 403},
		{"reader", "manage-watches", 403},
		{"reader", "sensitive", 403},
		{"writer", "send-instruction", 403},
		{"operator", "send-instruction", 200},
		{"operator", "pause-run", 200},
		{"operator", "stop-run", 200},
		{"operator", "manage-mandate", 200},
		{"operator", "emergency-stop", 200},
		{"operator", "manage-watches", 200},
		{"operator", "sensitive", 403},
		// §5.5: прямой HTTP-запрос с недостаточными правами отклоняется,
		// включая администратора без явного grant на чувствительный вывод.
		{"admin", "sensitive", 403},
		{"admin", "emergency-stop", 200},
		{"admin", "manage-mandate", 200},
	}
	for _, tc := range cases {
		status, body := permissionGet(t, server, tc.token, "/probe/"+tc.id)
		require.Equal(t, tc.want, status, "%s → %s: %s", tc.token, tc.id, body)
	}
}

func TestAllowPermissionAuthenticationAndProjects(t *testing.T) {
	server, _ := permissionTestServer(t,
		"reader:reader:reader:*\nscoped:scoped:reader:proj-a\nwide:wide:operator:*")
	// Аноним при включённом gate — 401 (fail-closed).
	status, _ := permissionGet(t, server, "", "/probe/view-run")
	require.Equal(t, http.StatusUnauthorized, status)
	// Область проектов сохраняется: чужой проект — 403, свой — 200.
	status, _ = permissionGet(t, server, "scoped", "/probe-project/view-run?project=proj-b")
	require.Equal(t, http.StatusForbidden, status)
	status, _ = permissionGet(t, server, "scoped", "/probe-project/view-run?project=proj-a")
	require.Equal(t, http.StatusOK, status)
	// Непустой проект без охвата «все проекты» — отказ и на пустом проекте.
	status, _ = permissionGet(t, server, "scoped", "/probe-project/view-run?project=")
	require.Equal(t, http.StatusForbidden, status)
	status, _ = permissionGet(t, server, "wide", "/probe-project/view-run?project=")
	require.Equal(t, http.StatusOK, status)
}

func TestExplicitSensitiveGrantFromTokenConfig(t *testing.T) {
	// §5.2: grant выдаётся явно — пятое поле записи токена; работает для
	// любой роли и не даёт ничего сверх перечисленного.
	server, _ := permissionTestServer(t,
		"plainadmin:plain:admin:*\nsecretop:sec:operator:*:View Sensitive Output,Manage Mandate\nbad:bad:admin:*:Bogus Permission")
	status, _ := permissionGet(t, server, "plainadmin", "/probe/sensitive")
	require.Equal(t, http.StatusForbidden, status)
	status, _ = permissionGet(t, server, "secretop", "/probe/sensitive")
	require.Equal(t, http.StatusOK, status)
	status, _ = permissionGet(t, server, "secretop", "/probe/view-mandates")
	require.Equal(t, http.StatusOK, status)
	// Неизвестное имя grant'а игнорируется, роль сохраняется.
	status, _ = permissionGet(t, server, "bad", "/probe/view-run")
	require.Equal(t, http.StatusOK, status)
}

func TestDisabledGatePassesLikeToday(t *testing.T) {
	// Без токенов gate выключен: anonymous admin — прежнее поведение.
	server, _ := permissionTestServer(t, "")
	status, _ := permissionGet(t, server, "", "/probe/sensitive")
	require.Equal(t, http.StatusOK, status)
}

func TestRequestHasPermissionMirrorsAllow(t *testing.T) {
	server, _ := permissionTestServer(t, "operator:operator:operator:*\nadmin:admin:admin:*")
	status, body := permissionGet(t, server, "operator", "/has/sensitive")
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, `"has":false`)
	status, body = permissionGet(t, server, "operator", "/has/pause-run")
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, `"has":true`)
}

// ---------------------------------------------------------------------------
// Вмешательства: право по типу (§5.1)
// ---------------------------------------------------------------------------

func TestInterventionPermissionByType(t *testing.T) {
	cases := map[string]Permission{
		workspace.InterventionTypeInstruction:         PermSendInstruction,
		workspace.InterventionTypeClarification:       PermSendInstruction,
		workspace.InterventionTypeReplan:              PermSendInstruction,
		workspace.InterventionTypeRequestExplanation:  PermSendInstruction,
		workspace.InterventionTypePauseRun:            PermPauseRun,
		workspace.InterventionTypeResumeRun:           PermPauseRun,
		workspace.InterventionTypeStopRun:             PermStopRun,
		workspace.InterventionTypeStopOperation:       PermStopOperation,
		workspace.InterventionTypeCloseSession:        PermStopOperation,
		workspace.InterventionTypeSuspendMandate:      PermManageMandate,
		workspace.InterventionTypeResumeMandate:       PermManageMandate,
		workspace.InterventionTypeRestrictMandate:     PermManageMandate,
		workspace.InterventionTypeRevokeMandate:       PermManageMandate,
		workspace.InterventionTypeEmergencyStopTarget: PermEmergencyStopTarget,
	}
	for typ, want := range cases {
		require.Equal(t, want, interventionPermission(typ), typ)
	}
	// HITL: решения о полномочиях — Manage Mandate, остальные — инструкция.
	require.Equal(t, PermManageMandate, desktopHitlDecisionPermission("grant_scoped_permission"))
	require.Equal(t, PermManageMandate, desktopHitlDecisionPermission("narrow"))
	require.Equal(t, PermManageMandate, desktopHitlDecisionPermission("revoke_permission"))
	require.Equal(t, PermSendInstruction, desktopHitlDecisionPermission("approve"))
	require.Equal(t, PermSendInstruction, desktopHitlDecisionPermission("defer"))
	// Реакции алертов — те же права, что соответствующие действия (§12).
	require.Equal(t, PermPauseRun, execAlertReactionPermission(execAlertReactionPauseRun))
	require.Equal(t, PermStopOperation, execAlertReactionPermission(execAlertReactionBlockOperation))
	require.Equal(t, PermManageMandate, execAlertReactionPermission(execAlertReactionSuspendMandate))
	require.Equal(t, PermSendInstruction, execAlertReactionPermission(execAlertReactionRequestExplanation))
	require.Equal(t, PermManageWatches, execAlertReactionPermission(execAlertReactionNotify))
}

// ---------------------------------------------------------------------------
// Аудит фактического чтения (§5.3)
// ---------------------------------------------------------------------------

func TestSensitiveReadTypeGranularity(t *testing.T) {
	cases := map[string]string{
		"/v1/x":                     workspace.AccessReadOpen,
		"/v1/x?cursor=abc":          workspace.AccessReadPage,
		"/v1/x?after=ev-1":          workspace.AccessReadPage,
		"/v1/x?offset=50":           workspace.AccessReadPage,
		"/v1/x?offset=0":            workspace.AccessReadOpen,
		"/v1/x?page=3":              workspace.AccessReadPage,
		"/v1/x?page=1":              workspace.AccessReadOpen,
		"/v1/x?format=markdown":     workspace.AccessReadExport,
		"/v1/x?export=1":            workspace.AccessReadExport,
		"/v1/x?download=report.pdf": workspace.AccessReadExport,
	}
	for path, want := range cases {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		require.Equal(t, want, sensitiveReadType(request), path)
	}
}

func TestAuditSensitiveViewRecordsAccessAndDeduplicatesUIFrames(t *testing.T) {
	server, auditor := permissionTestServer(t, "reader:reader:reader:*:View Sensitive Output")

	// Открытие содержимого — запись аудита (§5.3).
	status, _ := permissionGet(t, server, "reader", "/audit/sensitive?object=op-1")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, []string{"reader|sensitive_output.viewed|test|op-1|test_payload|open"}, auditor.all())

	// Повторный UI-кадр с тем же содержимым не создаёт новую запись.
	status, _ = permissionGet(t, server, "reader", "/audit/sensitive?object=op-1")
	require.Equal(t, http.StatusOK, status)
	require.Len(t, auditor.all(), 1, "§5.3: не каждый UI-кадр")

	// Новая порция данных (другой объект/отпечаток) — новая запись.
	status, _ = permissionGet(t, server, "reader", "/audit/sensitive?object=op-2")
	require.Equal(t, http.StatusOK, status)
	require.Len(t, auditor.all(), 2)
	require.Equal(t, "reader|sensitive_output.viewed|test|op-2|test_payload|open", auditor.all()[1])
}

func TestAuditSensitiveViewExportReadType(t *testing.T) {
	server, auditor := permissionTestServer(t, "reader:reader:reader:*:View Sensitive Output")
	status, _ := permissionGet(t, server, "reader", "/audit/sensitive?object=run-1&format=markdown")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, []string{"reader|sensitive_output.viewed|test|run-1|test_payload|export"}, auditor.all())
}

func TestSensitiveAuditDedupeWindow(t *testing.T) {
	dedupe := &sensitiveAuditDedupe{seen: map[string]time.Time{}, ttl: time.Minute}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	require.True(t, dedupe.shouldRecord("a", now))
	require.False(t, dedupe.shouldRecord("a", now.Add(30*time.Second)), "повтор в окне — пропуск")
	require.True(t, dedupe.shouldRecord("a", now.Add(2*time.Minute)), "после TTL содержимое читается заново — запись")
	require.True(t, dedupe.shouldRecord("b", now.Add(2*time.Minute)))
}

func TestSensitiveViewAccessDetails(t *testing.T) {
	details := workspace.SensitiveViewAccess{
		DataType: "operation_output", EntityKind: "tool_request", EntityID: "req-1",
		RunID: "run-1", TargetID: "target-1", Source: "GET /v1/desktop/tool-requests",
		ReadType: workspace.AccessReadOpen,
	}.Details()
	require.Equal(t, "operation_output", details["data_type"])
	require.Equal(t, "run-1", details["run_id"])
	require.Equal(t, "target-1", details["target_id"])
	require.Equal(t, "GET /v1/desktop/tool-requests", details["source"])
	require.Equal(t, "open", details["read_type"])
	require.Equal(t, workspace.AccessResultGranted, details["access"], "результат проверки доступа фиксируется")
}

// ---------------------------------------------------------------------------
// Защита вывода (§5.4)
// ---------------------------------------------------------------------------

func TestRedactSensitiveTextMasksSecretsBeforeTransfer(t *testing.T) {
	masked := redactSensitiveText("login with ghp_abcdefghijklmnopqrstuvwxyz123456 now")
	require.NotContains(t, masked, "ghp_abcdefghijklmnopqrstuvwxyz123456")
	require.Contains(t, masked, "<redacted:github_token>")
	require.Equal(t, "обычный вывод", redactSensitiveText("обычный вывод"))
	require.Equal(t, "", redactSensitiveText(""))
}

func TestDesktopToolViewSanitizedSplitsMetadataAndOutput(t *testing.T) {
	result := &desktopToolResult{RequestID: "req-1", Status: "completed", Output: "hi ghp_abcdefghijklmnopqrstuvwxyz123456"}
	view := desktopToolRequestView{desktopToolRequestPayload: desktopToolRequestPayload{
		desktopToolRequest: desktopToolRequest{RequestID: "req-1"},
	}, Result: result}

	// Без права: содержимое опускается, метаданные результата остаются.
	plain := desktopToolViewSanitized(view, false)
	require.NotNil(t, plain.Result)
	require.Empty(t, plain.Result.Output)
	require.Equal(t, "completed", plain.Result.Status)

	// С правом: вывод отдаётся, но маскированный (§5.4).
	full := desktopToolViewSanitized(view, true)
	require.Contains(t, full.Result.Output, "<redacted:github_token>")
	require.NotContains(t, full.Result.Output, "ghp_")

	// Кэш записи не мутируется: исходный результат сохраняет вывод.
	require.Equal(t, "hi ghp_abcdefghijklmnopqrstuvwxyz123456", result.Output)

	// События: payload опускается без права (§5.4 «наличие/факт ≠ содержимое»),
	// а с правом — маскируется без мутирования хранимого события.
	events := []execstream.ExecutionEvent{{
		EventID: "ev-1", EventType: "operation.output",
		Payload: map[string]any{"output": "token ghp_abcdefghijklmnopqrstuvwxyz123456"},
	}}
	stripped := execEventsWithoutPayload(events)
	require.Nil(t, stripped[0].Payload)
	require.NotNil(t, events[0].Payload, "исходное событие не мутируется")
	redacted := execEventsRedacted(events)
	require.NotContains(t, redacted[0].Payload["output"], "ghp_")
	require.Contains(t, redacted[0].Payload["output"], "<redacted:github_token>")
	require.Contains(t, events[0].Payload["output"], "ghp_", "хранимый payload сохраняется как есть")
}
