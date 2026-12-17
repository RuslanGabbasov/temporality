package main

// Видимость машин в обеих формах идентичности владельца: статический subject
// («ruslan») и id записи пользователя БД — одно лицо. Без сверки форм агент
// из веб-чата не видел рабочие станции пользователя (инцидент «ruslan vs id
// пользователя» — тот же класс, что у ListRunsByActor).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

func TestExecutionTargetsVisibleAcrossOwnerIdentityForms(t *testing.T) {
	store := newFakeExecutionRemoteStore()
	store.users["u-ruslan"] = workspace.User{ID: "u-ruslan", Name: "ruslan"}
	store.targets["ws-node-1"] = workspace.ExecutionTarget{
		ID: "ws-node-1", OwnerID: "ruslan", Name: "ноутбук",
		Type: workspace.TargetTypeWorkstation, Adapter: desktopTargetConnectorAdapter,
		Enabled: true, NodeID: "node-1",
	}
	x := newTestExecutionRemote(store, nil, nil, nil)

	// Агент веб-чата зовёт списки под id пользователя, машина записана под
	// статическим subject — список обязан её показывать.
	out, err := x.RunRemoteTool(context.Background(), agent.RemoteToolCall{
		ToolName: agent.ExecutionToolTargetsList, Arguments: map[string]any{},
		UserID: "u-ruslan", RunID: "conversation:conv-1:msg-1", AgentID: "conversation",
	})
	require.NoError(t, err)
	require.Contains(t, out, "ws-node-1", "рабочая станция видна в списке агента в обеих формах идентичности")

	// Владение проходит в обе стороны: операции по машине не отклоняются
	// «belongs to another user».
	_, err = x.resolveTarget(context.Background(), "u-ruslan", "ws-node-1")
	require.NoError(t, err)
	_, err = x.resolveTarget(context.Background(), "ruslan", "ws-node-1")
	require.NoError(t, err)

	// Чужая машина по-прежнему закрыта: алиасы не снимают границу владельца.
	store.targets["ws-other"] = workspace.ExecutionTarget{
		ID: "ws-other", OwnerID: "u-alice", Name: "чужая",
		Type: workspace.TargetTypeWorkstation, Adapter: desktopTargetConnectorAdapter, Enabled: true,
	}
	_, err = x.resolveTarget(context.Background(), "u-ruslan", "ws-other")
	require.Error(t, err)
}
