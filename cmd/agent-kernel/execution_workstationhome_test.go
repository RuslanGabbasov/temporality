package main

// Домашние пути workstation (§4.2/§6.2): раскрытие ведущей ~ в путях операций
// и в ограничениях мандатов. Инцидент 2026-12-26: модель раскрыла
// «~/Projects/hh» в несуществующего пользователя — теперь ядро знает home
// машины (execution_target.host_home) и раскрывает тильду детерминированно.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

func TestExpandWorkstationHomePath(t *testing.T) {
	home := "/Users/ruslan"
	expanded, err := expandWorkstationHomePath("~", home)
	require.NoError(t, err)
	require.Equal(t, home, expanded)

	expanded, err = expandWorkstationHomePath("~/Projects/hh", home)
	require.NoError(t, err)
	require.Equal(t, home+"/Projects/hh", expanded)

	expanded, err = expandWorkstationHomePath("~/Projects/hh/", home+"/")
	require.NoError(t, err)
	require.Equal(t, home+"/Projects/hh/", expanded, "хвост home не дублируется, хвост пути сохраняется")

	// Абсолютные и относительные пути — как есть.
	unchanged := []string{"/Users/ruslan/Projects/hh", "Projects/hh", "", "~ruslan/Projects/hh", "/srv/~x"}
	for _, path := range unchanged {
		expanded, err = expandWorkstationHomePath(path, home)
		require.NoError(t, err)
		require.Equal(t, path, expanded)
	}

	// Чужой home (~user/…) остаётся литеральным — раскрытие чужого каталога
	// не входит в полномочия цели (fail-closed: исполнитель честно откажет).

	// Неизвестный home — явный отказ, не выдуманный путь.
	_, err = expandWorkstationHomePath("~/Projects/hh", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "home directory is unknown")
	_, err = expandWorkstationHomePath("~", "")
	require.Error(t, err)
}

func TestExpandWorkstationHomePathWindowsHome(t *testing.T) {
	expanded, err := expandWorkstationHomePath("~/Projects/hh", `C:\Users\ruslan`)
	require.NoError(t, err)
	require.Equal(t, `C:\Users\ruslan\Projects\hh`, expanded,
		"разделитель раскрытого пути — как в home, иначе не совпадёт с allowed_paths")

	expanded, err = expandWorkstationHomePath("~", `C:\Users\ruslan\`)
	require.NoError(t, err)
	require.Equal(t, `C:\Users\ruslan`, expanded)
}

func TestExpandWorkstationFormPaths(t *testing.T) {
	target := workspace.ExecutionTarget{
		ID: "ws-node-1", Type: workspace.TargetTypeWorkstation,
		Adapter: desktopTargetConnectorAdapter, HostHome: "/Users/ruslan",
	}
	form, err := expandWorkstationFormPaths(agent.ExecutionCall{Path: "~/Projects/hh"}, target)
	require.NoError(t, err)
	require.Equal(t, "/Users/ruslan/Projects/hh", form.Path)

	form, err = expandWorkstationFormPaths(agent.ExecutionCall{Cwd: "~"}, target)
	require.NoError(t, err)
	require.Equal(t, "/Users/ruslan", form.Cwd)

	// Оба поля за один вызов.
	form, err = expandWorkstationFormPaths(agent.ExecutionCall{Path: "~/a", Cwd: "~/b"}, target)
	require.NoError(t, err)
	require.Equal(t, "/Users/ruslan/a", form.Path)
	require.Equal(t, "/Users/ruslan/b", form.Cwd)

	// Пустая форма и SSH-цель — без изменений.
	form, err = expandWorkstationFormPaths(agent.ExecutionCall{}, target)
	require.NoError(t, err)
	require.Equal(t, agent.ExecutionCall{}, form)
	ssh := workspace.ExecutionTarget{Type: workspace.TargetTypeServer, Adapter: workspace.AdapterSSH, HostHome: "/Users/ruslan"}
	form, err = expandWorkstationFormPaths(agent.ExecutionCall{Path: "~/Projects/hh"}, ssh)
	require.NoError(t, err)
	require.Equal(t, "~/Projects/hh", form.Path, "SSH-цели тильду раскрывает удалённый shell")
}

func TestWorkstationMandateViewExpandsTildePaths(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	store.mandates["mandate-tilde"] = workspace.Mandate{
		ID: "mandate-tilde", UserID: execTestUser, ScopeKind: "run", ScopeID: execTestRun,
		RunID: execTestRun, TargetID: "ws-node-1", Status: workspace.MandateStatusActive,
		Limits: map[string]any{
			"allowed_paths": []any{"~/Projects/hh", "/srv/app"},
			"denied_paths":  []any{"~/Projects/hh/secrets"},
		},
	}
	view := execWorkstationMandateViewOf(store, "/Users/ruslan")

	mandate, err := view.GetMandate(context.Background(), "mandate-tilde")
	require.NoError(t, err)
	require.Equal(t, []string{"/Users/ruslan/Projects/hh", "/srv/app"},
		executionStringList(mandate.Limits["allowed_paths"]))
	require.Equal(t, []string{"/Users/ruslan/Projects/hh/secrets"},
		executionStringList(mandate.Limits["denied_paths"]))
	// Хранимые значения не мутируются — раскрытие только в виде для сверки.
	require.Equal(t, []string{"~/Projects/hh", "/srv/app"},
		executionStringList(store.mandates["mandate-tilde"].Limits["allowed_paths"]))

	list, err := view.ListMandates(context.Background(), execTestUser, false)
	require.NoError(t, err)
	require.Equal(t, []string{"/Users/ruslan/Projects/hh", "/srv/app"},
		executionStringList(list[0].Limits["allowed_paths"]))

	// Без home или без store — обёртка не меняет поведение.
	require.Equal(t, store, execWorkstationMandateViewOf(store, ""))
	var nilStore executionMandateStore
	require.Nil(t, execWorkstationMandateViewOf(nilStore, "/Users/ruslan"))
}

// TestExecutionRemoteWorkstationTildePath — сквозной путь инцидента: файловая
// операция с ~/… на workstation доходит до моста раскрытой, а мандат с
// литеральной ~ в allowed_paths покрывает операцию (обе стороны сверки
// нормализованы).
func TestExecutionRemoteWorkstationTildePath(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	store.targets["ws-node-1"] = workspace.ExecutionTarget{
		ID: "ws-node-1", OwnerID: execTestUser, Name: "ноутбук",
		Type: workspace.TargetTypeWorkstation, Adapter: desktopTargetConnectorAdapter,
		Enabled: true, NodeID: "node-1", HostUser: "ruslan", HostHome: "/Users/ruslan",
	}
	store.mandates["mandate-bridge"] = workspace.Mandate{
		ID: "mandate-bridge", UserID: execTestUser, ScopeKind: "run", ScopeID: execTestRun,
		RunID: execTestRun, TargetID: "ws-node-1", Status: workspace.MandateStatusActive,
		Limits: map[string]any{
			"allowed_operations": []any{"files.list", "files.read"},
			"allowed_paths":      []any{"~/Projects/hh"},
		},
	}
	local := &fakeRemoteLocal{out: "contacts\nembed.log"}
	x := newTestExecutionRemote(store, local, nil, nil)

	out, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolFilesList,
		Arguments: map[string]any{
			"target_id": "ws-node-1", "target_handle": "mandate-bridge",
			"path": "~/Projects/hh",
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.NoError(t, err)
	require.Contains(t, out, "contacts")
	require.Len(t, local.calls, 1)
	require.Equal(t, "local_files", local.calls[0].ToolName)
	require.Equal(t, "/Users/ruslan/Projects/hh", local.calls[0].Arguments["path"],
		"мост получает раскрытый путь, а не литеральную тильду")

	// Вне мандата (соседний каталог) — прежний отказ.
	_, err = x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolFilesRead,
		Arguments: map[string]any{
			"target_id": "ws-node-1", "target_handle": "mandate-bridge",
			"path": "~/secrets.txt",
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "outside the mandate")
}

// TestExecutionRemoteWorkstationUnknownHome — тильда на цели без home не
// превращается в выдуманный путь: явный отказ с инструкцией.
func TestExecutionRemoteWorkstationUnknownHome(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	store.targets["ws-node-1"] = workspace.ExecutionTarget{
		ID: "ws-node-1", OwnerID: execTestUser, Name: "ноутбук",
		Type: workspace.TargetTypeWorkstation, Adapter: desktopTargetConnectorAdapter,
		Enabled: true, NodeID: "node-1",
	}
	store.mandates["mandate-bridge"] = workspace.Mandate{
		ID: "mandate-bridge", UserID: execTestUser, ScopeKind: "run", ScopeID: execTestRun,
		RunID: execTestRun, TargetID: "ws-node-1", Status: workspace.MandateStatusActive,
		Limits: map[string]any{"allowed_operations": []any{"files.list"}},
	}
	local := &fakeRemoteLocal{out: "must not be called"}
	x := newTestExecutionRemote(store, local, nil, nil)

	_, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolFilesList,
		Arguments: map[string]any{
			"target_id": "ws-node-1", "target_handle": "mandate-bridge",
			"path": "~/Projects/hh",
		},
		UserID: execTestUser, RunID: execTestRun, AgentID: "agent-1",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "home directory is unknown")
	require.Empty(t, local.calls, "исполнитель не вызывается")
}

// TestWorkstationTargetCardCarriesHostPaths — карточка цели показывает
// агенту фактические домашние пути машины (§3.2), а пустые значения не
// отдаёт («машина ещё не сообщала»).
func TestWorkstationTargetCardCarriesHostPaths(t *testing.T) {
	card := executionTargetCard(workspace.ExecutionTarget{
		ID: "ws-node-1", Type: workspace.TargetTypeWorkstation,
		HostUser: "ruslan", HostHome: "/Users/ruslan",
	})
	require.Equal(t, "ruslan", card["host_user"])
	require.Equal(t, "/Users/ruslan", card["host_home"])

	card = executionTargetCard(workspace.ExecutionTarget{ID: "ws-node-1", Type: workspace.TargetTypeWorkstation})
	require.NotContains(t, card, "host_user")
	require.NotContains(t, card, "host_home")
}

// TestWorkstationHomeTargetPredicates — границы раскрытия: desktop-connector
// раскрывает, windows/ssh/native — нет.
func TestWorkstationHomeTargetPredicates(t *testing.T) {
	require.True(t, isWorkstationHomeTarget(workspace.ExecutionTarget{
		Type: workspace.TargetTypeWorkstation, Adapter: desktopTargetConnectorAdapter,
	}))
	require.False(t, isWorkstationHomeTarget(workspace.ExecutionTarget{
		Type: workspace.TargetTypeWorkstation, Adapter: workspace.AdapterWindows,
	}), "тильду windows раскрывает PowerShell — повторное раскрытие сломало бы сверку")
	require.False(t, isWorkstationHomeTarget(workspace.ExecutionTarget{
		Type: workspace.TargetTypeServer, Adapter: workspace.AdapterSSH,
	}))
	require.False(t, isWorkstationHomeTarget(workspace.ExecutionTarget{
		Type: workspace.TargetTypeNative, Adapter: workspace.AdapterNative,
	}))
}

// TestSyncWorkstationTargetCarriesHostInfo — регистрация узла заносит
// $USER/$HOME в workstation-цель (через fake target store ядра).
func TestSyncWorkstationTargetCarriesHostInfo(t *testing.T) {
	node := desktopExecutionNode{
		ID: "node-1", Owner: "operator", OS: "macos", ClientVersion: "0.1",
		AvailableTools: []string{"shell"}, ConnectionState: desktopNodeConnected,
		SecurityStatus: "ok", HostUser: "ruslan", Home: "/Users/ruslan",
	}
	target := workstationExecutionTarget(node)
	require.Equal(t, "ruslan", target.HostUser)
	require.Equal(t, "/Users/ruslan", target.HostHome)
	require.Equal(t, workstationTargetID("node-1"), target.ID)
}

// TestWorkstationMandateCheckTildeBothSides — workspace.CheckMandate допускает
// операцию с раскрытым путём против мандата с литеральной ~ и наоборот после
// нормализации view-обёрткой (§6.2, семантика границы сегмента пути).
func TestWorkstationMandateCheckTildeBothSides(t *testing.T) {
	home := "/Users/ruslan"
	expandedOp, _ := expandWorkstationHomePath("~/Projects/hh", home)
	mandate := workspace.Mandate{
		ID: "mandate-tilde", UserID: execTestUser, Status: workspace.MandateStatusActive,
		Limits: map[string]any{"allowed_paths": []any{"~/Projects/hh"}},
	}
	normalized := expandWorkstationMandatePaths(mandate, home)

	verdict := workspace.CheckMandate(normalized, workspace.MandateCheck{
		Operation: "files.list", Path: expandedOp, Now: time.Now(),
	})
	require.Equal(t, workspace.MandateAllowConstrained, verdict.Outcome)

	// Обратная форма: мандат записан раскрытым, операция — тильдой (после
	// раскрытия формы они совпадают).
	mandateAbs := workspace.Mandate{
		ID: "mandate-abs", UserID: execTestUser, Status: workspace.MandateStatusActive,
		Limits: map[string]any{"allowed_paths": []any{home + "/Projects/hh"}},
	}
	verdict = workspace.CheckMandate(mandateAbs, workspace.MandateCheck{
		Operation: "files.list", Path: expandedOp, Now: time.Now(),
	})
	require.Equal(t, workspace.MandateAllowConstrained, verdict.Outcome)

	// Граница сегмента сохраняется: соседний каталог не покрыт.
	verdict = workspace.CheckMandate(normalized, workspace.MandateCheck{
		Operation: "files.list", Path: home + "/Projects/hh2", Now: time.Now(),
	})
	require.Equal(t, workspace.MandateDeny, verdict.Outcome)
}
