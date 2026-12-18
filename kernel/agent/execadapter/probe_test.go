package execadapter

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// Проба host key (§15.1): отпечаток совпадает с ключом сервера, аутентификация
// не выполняется — значение можно получить до создания рабочей области.
func TestProbeHostKey(t *testing.T) {
	server := startTestSSHServer(t)
	fingerprint, err := ProbeHostKey(context.Background(), "127.0.0.1", server.port())
	require.NoError(t, err)
	require.Equal(t, server.fingerprint(), fingerprint)
}

func TestProbeHostKeyUnreachable(t *testing.T) {
	_, err := ProbeHostKey(context.Background(), "127.0.0.1", 1)
	require.Error(t, err)
}
