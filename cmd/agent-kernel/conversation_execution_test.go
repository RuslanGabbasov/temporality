package main

// «Явная задача на внешнее исполнение» (§5.2): тулы стенда/моста рабочей
// станции предлагаются ходу только по явному включению — тумблер чата
// (PATCH разговора) или запуск из десктоп-приложения (включает его сам).
// Иначе каждый ход провоцируется на «выпросить стенд» и выбегание из
// родной песочницы.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

func TestConversationExternalExecution(t *testing.T) {
	// Без metadata и без флага — внешнее исполнение выключено.
	require.False(t, conversationExternalExecution(workspace.Conversation{}))
	require.False(t, conversationExternalExecution(workspace.Conversation{Metadata: json.RawMessage(`{"project_id":"omni"}`)}))
	// Флаг — явный bool: строки и прочие типы не включают.
	require.False(t, conversationExternalExecution(workspace.Conversation{Metadata: json.RawMessage(`{"external_execution":"true"}`)}))
	require.False(t, conversationExternalExecution(workspace.Conversation{Metadata: json.RawMessage(`{"external_execution":false}`)}))
	require.True(t, conversationExternalExecution(workspace.Conversation{Metadata: json.RawMessage(`{"external_execution":true}`)}))
}

func TestConversationPatchExternalExecution(t *testing.T) {
	store := newMemoryConversationStore()
	server := newConversationServer(t, store, nil)
	defer server.Close()

	create, err := http.NewRequest(http.MethodPost, server.URL+"/v1/conversations", strings.NewReader(`{"id":"conv-ext","agent_id":"lead"}`))
	require.NoError(t, err)
	create.Header.Set("Authorization", "Bearer writer")
	create.Header.Set("Content-Type", "application/json")
	created, err := server.Client().Do(create)
	require.NoError(t, err)
	created.Body.Close()
	require.Equal(t, http.StatusCreated, created.StatusCode)

	patch := func(token, body string) int {
		req, reqErr := http.NewRequest(http.MethodPatch, server.URL+"/v1/conversations/conv-ext", strings.NewReader(body))
		require.NoError(t, reqErr)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, doErr := server.Client().Do(req)
		require.NoError(t, doErr)
		resp.Body.Close()
		return resp.StatusCode
	}

	// Включение явным тумблером — владелец разговора.
	require.Equal(t, http.StatusOK, patch("writer", `{"external_execution":true}`))
	require.True(t, conversationExternalExecution(store.conversations["conv-ext"]))

	// Выключение возвращает ход в родную песочницу.
	require.Equal(t, http.StatusOK, patch("writer", `{"external_execution":false}`))
	require.False(t, conversationExternalExecution(store.conversations["conv-ext"]))

	// Чужой разговор не открывается даже на переключение.
	require.Equal(t, http.StatusNotFound, patch("other", `{"external_execution":true}`))
}
