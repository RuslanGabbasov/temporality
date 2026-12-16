package execadapter

// Интеграционный тест против реального SSH-сервера. Выполняется только при
// заданном окружении (pattern live-тестов: без env — t.Skip):
//
//	EXECADAPTER_TEST_SSH           — user@host:port (порт необязателен)
//	EXECADAPTER_TEST_SSH_KEY       — путь к приватному ключу (опционально)
//	EXECADAPTER_TEST_SSH_KEY_PASSPHRASE — парольная фраза ключа (опционально)
//	EXECADAPTER_TEST_SSH_PASSWORD  — пароль учётной записи (опционально)
//	EXECADAPTER_TEST_SSH_FINGERPRINT — пиннинг host key, "SHA256:..." (обязателен
//	                                 для live-теста: без пиннинга адаптер не
//	                                 подключается вовсе, §15.1)
import (
	"context"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSSHAdapterLive(t *testing.T) {
	address := os.Getenv("EXECADAPTER_TEST_SSH")
	if address == "" {
		t.Skip("EXECADAPTER_TEST_SSH is not set: skipping live SSH test")
	}
	fingerprint := os.Getenv("EXECADAPTER_TEST_SSH_FINGERPRINT")
	if fingerprint == "" {
		t.Skip("EXECADAPTER_TEST_SSH_FINGERPRINT is not set: host key pinning is mandatory, skipping live SSH test")
	}

	user, host, port := parseSSHAddress(t, address)
	cred := Credential{User: user, HostKeyFingerprint: fingerprint}
	if keyPath := os.Getenv("EXECADAPTER_TEST_SSH_KEY"); keyPath != "" {
		key, err := os.ReadFile(keyPath)
		require.NoError(t, err)
		cred.PrivateKey = key
		if phrase := os.Getenv("EXECADAPTER_TEST_SSH_KEY_PASSPHRASE"); phrase != "" {
			cred.Passphrase = []byte(phrase)
		}
	}
	if password := os.Getenv("EXECADAPTER_TEST_SSH_PASSWORD"); password != "" {
		cred.Password = []byte(password)
	}
	// В источник передаются копии секретов; транзитное значение обнуляется (§9.1).
	source := MapSource{"live": {
		User:               cred.User,
		PrivateKey:         cloneBytes(cred.PrivateKey),
		Passphrase:         cloneBytes(cred.Passphrase),
		Password:           cloneBytes(cred.Password),
		HostKeyFingerprint: cred.HostKeyFingerprint,
	}}
	cred.Clear()

	cfg := SSHConfig{
		Host:          host,
		Port:          port,
		User:          user,
		CredentialRef: "live",
		Broker: NewBroker(source, func(ref, operation string) {
			t.Logf("credential usage: %s %s", ref, operation)
		}),
		HostKeyFingerprint: fingerprint,
		DialTimeout:        15 * time.Second,
	}
	adapter := NewSSHAdapter(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	require.NoError(t, adapter.Connect(ctx))
	defer adapter.Disconnect(context.Background())

	require.NoError(t, adapter.HealthCheck(ctx))

	info, err := adapter.InspectEnvironment(ctx)
	require.NoError(t, err)
	t.Logf("remote environment: os=%s user=%s hostname=%s home=%s",
		info.OS, info.User, info.Hostname, info.Home)

	// Минимальная команда без изменения состояния сервера.
	result, err := adapter.Exec(ctx, PolicyView{AllowedOperations: []string{OperationExec}},
		ExecRequest{Command: "echo execadapter-live-ok", Timeout: 30 * time.Second})
	require.NoError(t, err)
	require.Equal(t, 0, result.ExitCode)
	require.Contains(t, result.Stdout, "execadapter-live-ok")

	// PTY (§4.3): без shell.exec.pty — отказ; с разрешением — объединённый
	// поток псевдотерминала.
	_, err = adapter.Exec(ctx, PolicyView{AllowedOperations: []string{OperationExec}},
		ExecRequest{Command: "echo pty-live", PTY: &PTYRequest{Cols: 80, Rows: 24}})
	require.ErrorIs(t, err, ErrDenied)

	ptyResult, err := adapter.Exec(ctx, PolicyView{
		AllowedOperations: []string{OperationExec, OperationExecPTY},
	}, ExecRequest{Command: "echo pty-live-ok", PTY: &PTYRequest{Cols: 100, Rows: 30}, Timeout: 30 * time.Second})
	require.NoError(t, err)
	require.True(t, ptyResult.PTY)
	require.Equal(t, 0, ptyResult.ExitCode)
	require.Contains(t, ptyResult.Stdout, "pty-live-ok")
}

func parseSSHAddress(t *testing.T, address string) (user, host string, port int) {
	t.Helper()
	user = "root"
	if at := strings.IndexByte(address, '@'); at >= 0 {
		user, address = address[:at], address[at+1:]
	}
	port = 22
	if hostPart, portPart, err := net.SplitHostPort(address); err == nil {
		host = hostPart
		parsed, err := strconv.Atoi(portPart)
		require.NoError(t, err)
		port = parsed
	} else {
		host = address
	}
	require.NotEmpty(t, user)
	require.NotEmpty(t, host)
	return user, host, port
}
