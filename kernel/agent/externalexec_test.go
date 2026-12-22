package agent

// Явная задача на внешнее исполнение (RunInput.ExternalExecution): тулы
// стенда (execution.*) и моста рабочей станции (local_shell) предлагаются
// только ранам с флагом — иначе каждый запуск провоцируется на «выпросить
// стенд» и выбегание из родной песочницы.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/kernel/llm"
)

func TestWithoutExternalExecutionTools(t *testing.T) {
	defs := []llm.ToolDef{
		{Name: "run_command"},
		{Name: "execution.targets.list"},
		{Name: "execution.mandate.request"},
		{Name: "execution.exec"},
		{Name: "local_shell"},
		{Name: "read_file"},
	}
	filtered := withoutExternalExecutionTools(defs)
	names := make([]string, 0, len(filtered))
	for _, def := range filtered {
		names = append(names, def.Name)
	}
	require.Equal(t, []string{"run_command", "read_file"}, names,
		"остаётся только родная песочница и память рана")
}

func TestResolveAgentInheritsExternalExecution(t *testing.T) {
	// run-config отдаёт агентскую конфигурацию; флаг внешнего исполнения
	// приходит от родителя и доезжает до дочернего рана.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"prompt":"agent card prompt"}`))
	}))
	defer server.Close()
	activities := &Activities{HTTP: server.Client(), WorkspaceURL: server.URL, WorkspaceToken: "internal"}

	child, err := activities.ResolveAgent(context.Background(), ResolveAgentRequest{
		Project: "omni", AgentID: "dev", RunID: "run-1/delegate/01",
		Prompt: "сделай на стенде", ActorID: "user-1", ExternalExecution: true,
	})
	require.NoError(t, err)
	require.True(t, child.ExternalExecution, "дети делегирования наследуют явную задачу на внешнее исполнение")
	require.Equal(t, "сделай на стенде", child.Prompt)

	// Без флага — обычный ран в песочнице.
	child, err = activities.ResolveAgent(context.Background(), ResolveAgentRequest{
		Project: "omni", AgentID: "dev", RunID: "run-1/delegate/02",
		Prompt: "обычная задача", ActorID: "user-1",
	})
	require.NoError(t, err)
	require.False(t, child.ExternalExecution)
}

// json import guard: the RunInput JSON round-trip carries the flag to the
// workflow input (POST /v1/agent/runs decodes it from the request body).
func TestRunInputExternalExecutionJSON(t *testing.T) {
	var input RunInput
	require.NoError(t, json.Unmarshal([]byte(`{"run_id":"r","project":"p","external_execution":true}`), &input))
	require.True(t, input.ExternalExecution)
}
