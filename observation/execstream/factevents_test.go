package execstream

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Фактические события среды (docs/uee-execution-control-fixes.md §6):
// единая форма §6.1, корреляция, честный слой наблюдения §6.6, маскирование
// чувствительных значений §6.3 и ссылки на diff вместо содержимого §6.2.

func factTestContext() FactContext {
	return FactContext{
		OperationID: "op-1",
		Operation:   "files.write",
		RunID:       "run-1",
		TargetID:    "target-1",
		WorkspaceID: "ws-1",
		MandateID:   "mandate-1",
		SessionID:   "ses-1",
		Source:      SourceRuntime,
		Component:   "agent_runtime",
		Adapter:     AdapterNative,
		Actor:       Actor{Type: "agent", ID: "agent-1"},
		User:        "alice",
	}
}

func TestFileModifiedFactCarriesMetadataNotContent(t *testing.T) {
	at := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	size := int64(42)
	sizeBefore := int64(10)
	ev := FileModified(at, factTestContext(), FileFact{
		Path: "kernel/agent/foo.go", Area: "workspace",
		Size: &size, SizeBefore: &sizeBefore,
		HashBefore: "aa", HashAfter: "bb",
	})

	require.Equal(t, TypeFileModified, ev.EventType)
	require.NoError(t, ev.Validate())
	// §6.1: корреляция заполнена.
	require.Equal(t, "run-1", ev.Correlation.RunID)
	require.Equal(t, "op-1", ev.Correlation.OperationID)
	require.Equal(t, "target-1", ev.Correlation.TargetID)
	require.Equal(t, "ws-1", ev.Correlation.WorkspaceID)
	require.Equal(t, "mandate-1", ev.Correlation.MandateID)
	// §6.6: runtime наблюдал сам → confirmed.
	require.Equal(t, MethodRuntime, ev.Observation.Method)
	require.Equal(t, ConfidenceConfirmed, ev.Observation.Confidence)
	require.Equal(t, SourceRuntime, SourceKindOf(ev))
	// §6.2: путь, тип изменения, размеры и хеши; содержимого нет.
	require.Equal(t, "kernel/agent/foo.go", ev.Payload["path"])
	require.Equal(t, "modified", ev.Payload["change"])
	require.Equal(t, int64(42), ev.Payload["size"])
	require.Equal(t, int64(10), ev.Payload["size_before"])
	require.Equal(t, "aa", ev.Payload["hash_before"])
	require.Equal(t, "bb", ev.Payload["hash_after"])
	require.NotContains(t, ev.Payload, "content")
	require.NotContains(t, ev.Payload, "diff")
	// §6.2: ссылка на diff + честный признак, что содержимое не сохранено.
	require.Equal(t, "operation://op-1", ev.Payload["diff_ref"])
	require.Equal(t, false, ev.Payload["diff_stored"])
	require.NotEmpty(t, ev.EvidenceRefs)
	require.Equal(t, "operation://op-1", ev.EvidenceRefs[0].Ref)
	// Focus Map: целевой объект события.
	targets, ok := ev.Payload["targets"].([]map[string]any)
	require.True(t, ok)
	require.Equal(t, "file", targets[0]["type"])
	require.Equal(t, "update", targets[0]["operation"])
}

func TestFileAccessDeniedIsDecisionNotChange(t *testing.T) {
	at := time.Date(2026, 12, 17, 11, 5, 0, 0, time.UTC)
	ev := FileAccessDenied(at, factTestContext(), FileFact{
		Path: ".env", Reason: "filesystem policy denied read of \".env\"",
	})
	require.Equal(t, TypeFileAccessDenied, ev.EventType)
	require.Equal(t, SeverityWarning, ev.Severity)
	require.Equal(t, "access_denied", ev.Payload["change"])
	require.Contains(t, ev.Payload["reason"], "denied")
}

func TestProcessEventsMaskSensitiveArguments(t *testing.T) {
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	executable, args, command := MaskExecParts(
		`curl --token=abc123secret -H "Authorization: Bearer sk-abcdefghijklmnopqrstuv" https://db.internal`)
	fact := ProcessFact{
		Executable: executable, Args: args, Command: command,
		WorkingDir: "/srv/repo", Owner: "deploy",
	}
	started := ProcessStarted(at, factTestContext(), fact)
	require.Equal(t, TypeProcessStarted, started.EventType)
	require.NoError(t, started.Validate())
	require.NotContains(t, started.Payload["command"], "abc123secret")
	require.NotContains(t, started.Payload["command"], "sk-abcdefghijklmnopqrstuv")
	require.Equal(t, "executed_via_operation", started.Payload["observation_scope"])
	require.Equal(t, "curl", started.Payload["executable"])

	exit := 0
	exited := ProcessExited(at, factTestContext(), ProcessFact{
		Executable: "curl", Command: "curl https://db.internal", ExitCode: &exit, DurationMs: 1200,
	})
	require.Equal(t, TypeProcessExited, exited.EventType)
	require.Equal(t, 0, exited.Payload["exit_code"])
	require.Equal(t, int64(1200), exited.Payload["duration_ms"])
}

func TestMaskCommandVariants(t *testing.T) {
	require.Equal(t, "psql --password=<redacted> -d app", MaskCommand("psql --password=hunter2 -d app"))
	require.Equal(t, "psql --password <redacted>", MaskCommand("psql --password hunter2"))
	require.Equal(t, "run --secret=<redacted>", MaskCommand("run --secret=xyz"))
	require.Equal(t, "", MaskCommand("   "))
	// Идемпотентность: повторная маскировка ничего не меняет.
	once := MaskCommand(`tool --token=topsecret`)
	require.Equal(t, once, MaskCommand(once))
}

func TestDetectGitCommand(t *testing.T) {
	cases := []struct {
		command   string
		eventType string
		branch    string
	}{
		{"git status", TypeGitStatus, ""},
		{"git diff HEAD~1", TypeGitDiff, ""},
		{"git commit -m 'fix: things'", TypeGitCommitCreated, ""},
		{"git push origin main", TypeGitPush, "main"},
		{"git pull", TypeGitPull, ""},
		{"git merge feature/x", TypeGitMerge, "feature/x"},
		{"git checkout -b feature/new", TypeGitBranchCreated, "feature/new"},
		{"git checkout main", TypeGitCheckout, "main"},
		{"git branch -m old new", TypeGitBranchChanged, "old"},
		{"sudo git status", TypeGitStatus, ""},
	}
	for _, tc := range cases {
		fact, ok := DetectGitCommand(tc.command, "/srv/repo")
		require.True(t, ok, tc.command)
		require.Equal(t, tc.eventType, fact.EventType, tc.command)
		require.Equal(t, tc.branch, fact.Branch, tc.command)
		require.Equal(t, "/srv/repo", fact.Repository)
	}
	_, ok := DetectGitCommand("ls -la", "/srv/repo")
	require.False(t, ok)
}

func TestGitEventFromOutputConfirmsAndConflict(t *testing.T) {
	at := time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC)
	fact, ok := DetectGitCommand("git commit -m 'feat: add'", "/srv/repo")
	require.True(t, ok)
	exit := 0
	fact = GitFactFromOutput(fact, "[main 1234abc] feat: add\n 1 file changed", &exit)
	require.Equal(t, "1234abc", fact.CommitSHA)
	require.Empty(t, fact.Inferred, "SHA подтверждён выводом")

	events := GitEvents(at, factTestContext(), fact)
	require.Len(t, events, 1)
	require.Equal(t, TypeGitCommitCreated, events[0].EventType)
	require.Equal(t, "1234abc", events[0].Payload["commit_sha"])
	require.Equal(t, "success", events[0].Payload["result"])

	merge, ok := DetectGitCommand("git merge feature/x", "/srv/repo")
	require.True(t, ok)
	mergeExit := 1
	merge = GitFactFromOutput(merge, "CONFLICT (content): Merge conflict in a.go\nAutomatic merge failed", &mergeExit)
	require.Equal(t, "conflict", merge.Result)
	conflictEvents := GitEvents(at, factTestContext(), merge)
	require.Len(t, conflictEvents, 2, "операция merge и конфликт — разные факты (§6.4)")
	types := []string{conflictEvents[0].EventType, conflictEvents[1].EventType}
	require.Contains(t, types, TypeGitConflict)
	require.Contains(t, types, TypeGitMerge)
}

func TestNetworkTunnelFacts(t *testing.T) {
	at := time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
	ctx := factTestContext()
	ctx.Operation = "ports.forward"
	created := NetworkTunnelCreated(at, ctx, NetworkFact{
		Direction: DirectionOutbound, Host: "db.internal", Port: 5432,
		Protocol: "tcp", Initiator: "agent-1", Decision: "allowed",
		Policy: "network_policy.allowed_hosts", Result: "connected",
		TunnelID: "tun-1", LocalAddr: "localhost:39001", RemoteAddr: "db.internal:5432",
	})
	require.Equal(t, TypeNetworkForwardCreated, created.EventType)
	require.NoError(t, created.Validate())
	require.Equal(t, "db.internal", created.Payload["host"])
	require.Equal(t, 5432, created.Payload["port"])
	require.Equal(t, "allowed", created.Payload["decision"])
	require.Equal(t, "network_policy.allowed_hosts", created.Payload["policy"])
	require.Equal(t, "tun-1", created.Payload["tunnel_id"])
	// §6.5: содержимое сетевых payload не записывается.
	require.NotContains(t, created.Payload, "payload")
	require.NotContains(t, created.Payload, "body")

	closed := NetworkTunnelClosed(at, ctx, NetworkFact{TunnelID: "tun-1", Result: "closed"})
	require.Equal(t, TypeNetworkForwardClosed, closed.EventType)

	denied := NetworkDenied(at, ctx, NetworkFact{
		Host: "169.254.169.254", Port: 80, Protocol: "http",
		Decision: "denied", Policy: "network_policy.denied_hosts",
		Result: "denied", Reason: "host is denied by the mandate egress policy",
	})
	require.Equal(t, TypeNetworkDenied, denied.EventType)
	require.Equal(t, SeverityWarning, denied.Severity)
	require.Equal(t, "denied", denied.Payload["decision"])
}

func TestFactEventAgentClaimIsReported(t *testing.T) {
	at := time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)
	ctx := factTestContext()
	ctx.Source = SourceAgent
	ctx.Component = "agent"
	ev := FileCreated(at, ctx, FileFact{Path: "out/report.md"})
	// §6.6: заявление агента не подтверждено исполняющей стороной.
	require.Equal(t, MethodAgent, ev.Observation.Method)
	require.Equal(t, ConfidenceReported, ev.Observation.Confidence)
	require.Equal(t, SourceAgent, SourceKindOf(ev))

	model := factTestContext()
	model.Source = SourceModel
	modelEv := FileCreated(at, model, FileFact{Path: "out/report.md"})
	require.Equal(t, ConfidenceInferred, modelEv.Observation.Confidence)
}

func TestFactEventDeterministicID(t *testing.T) {
	at := time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC)
	first := FileRead(at, factTestContext(), FileFact{Path: "README.md"})
	second := FileRead(at, factTestContext(), FileFact{Path: "README.md"})
	require.Equal(t, first.EventID, second.EventID, "повторная доставка того же факта не создаёт дубликат (§4.7)")
	other := FileRead(at, factTestContext(), FileFact{Path: "OTHER.md"})
	require.NotEqual(t, first.EventID, other.EventID)
}
