package execadapter

// Юнит-тесты SSH-адаптера (§4.3) без реального сервера: quoting команд,
// порядок «политика → соединение», отказ без пиннинга host key (§15.1),
// конфигурация и возможности (§4.6).

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func TestShellQuote(t *testing.T) {
	require.Equal(t, "'plain'", shellQuote("plain"))
	require.Equal(t, "'with space'", shellQuote("with space"))
	// Одинарная кавычка внутри значения экранируется.
	require.Equal(t, `'it'\''s'`, shellQuote("it's"))
	require.Equal(t, `''\'''`, shellQuote("'"))
	// Ничего не интерполируется.
	require.Equal(t, `'$(rm -rf /)'`, shellQuote("$(rm -rf /)"))
}

func TestBuildShellCommand(t *testing.T) {
	// Без Cwd команда не меняется.
	require.Equal(t, "echo hi", buildShellCommand("", "echo hi"))
	// Cwd — через cd-обёртку с quoting (§4.3).
	require.Equal(t, "cd '/work dir' && echo hi", buildShellCommand("/work dir", "echo hi"))
	require.Equal(t, "cd 'it'\\''s' && pwd", buildShellCommand("it's", "pwd"))
}

func TestSSHPolicyCheckedBeforeConnection(t *testing.T) {
	// Адаптер не подключён: отказ по политике обязан прозвучать раньше,
	// чем отказ по соединению (§4.5 — проверка до выполнения).
	adapter := NewSSHAdapter(SSHConfig{})
	policy := PolicyView{AllowedOperations: []string{OperationExec}}

	_, err := adapter.Exec(context.Background(), PolicyView{}, ExecRequest{Command: "echo"})
	require.ErrorIs(t, err, ErrDenied)

	_, err = adapter.Exec(context.Background(), policy, ExecRequest{Command: "cat", Cwd: "/etc"})
	require.ErrorIs(t, err, ErrDenied)

	_, err = adapter.ReadFile(context.Background(), policy, "/projects/demo/x")
	require.ErrorIs(t, err, ErrDenied)

	err = adapter.WriteFile(context.Background(), policy, "/projects/demo/x", nil)
	require.ErrorIs(t, err, ErrDenied)

	_, err = adapter.ListFiles(context.Background(), policy, "/projects/demo")
	require.ErrorIs(t, err, ErrDenied)

	err = adapter.TerminateProcess(context.Background(), policy, 42)
	require.ErrorIs(t, err, ErrDenied)

	err = adapter.TransferArtifact(context.Background(), policy, bytes.NewReader(nil), "/projects/demo/a")
	require.ErrorIs(t, err, ErrDenied)

	forwardPolicy := PolicyView{
		AllowedOperations: []string{OperationExec},
		NetworkAccess:     NetworkAccessRestricted,
	}
	_, err = adapter.ForwardPort(context.Background(), forwardPolicy,
		ForwardRequest{RemoteHost: "127.0.0.1", RemotePort: 8080})
	require.ErrorIs(t, err, ErrDenied)

	// Разрешённая операция доходит до проверки соединения.
	_, err = adapter.Exec(context.Background(), policy, ExecRequest{Command: "echo"})
	require.ErrorIs(t, err, ErrNotConnected)
	err = adapter.TerminateProcess(context.Background(),
		PolicyView{AllowedOperations: []string{OperationProcessTerminate}}, 42)
	require.ErrorIs(t, err, ErrNotConnected)
	_, err = adapter.ForwardPort(context.Background(),
		PolicyView{
			AllowedOperations: []string{OperationPortsForward},
			NetworkAccess:     NetworkAccessFull,
		},
		ForwardRequest{RemoteHost: "127.0.0.1", RemotePort: 8080})
	require.ErrorIs(t, err, ErrNotConnected)
}

func TestSSHForwardPortNetworkPolicy(t *testing.T) {
	adapter := NewSSHAdapter(SSHConfig{})
	forwardOp := PolicyView{AllowedOperations: []string{OperationPortsForward}}
	// NetworkAccess == "" или "none" — сетевой доступ не выдан (§11.3).
	_, err := adapter.ForwardPort(context.Background(), forwardOp,
		ForwardRequest{RemoteHost: "127.0.0.1", RemotePort: 1})
	require.ErrorIs(t, err, ErrDenied)
	_, err = adapter.ForwardPort(context.Background(),
		PolicyView{AllowedOperations: []string{OperationPortsForward}, NetworkAccess: NetworkAccessNone},
		ForwardRequest{RemoteHost: "127.0.0.1", RemotePort: 1})
	require.ErrorIs(t, err, ErrDenied)
	// Неизвестное значение — fail-closed.
	_, err = adapter.ForwardPort(context.Background(),
		PolicyView{AllowedOperations: []string{OperationPortsForward}, NetworkAccess: "wifi"},
		ForwardRequest{RemoteHost: "127.0.0.1", RemotePort: 1})
	require.ErrorIs(t, err, ErrDenied)
	// restricted без allowlist — deny-all (§11.3); denied_hosts побеждает full.
	_, err = adapter.ForwardPort(context.Background(),
		PolicyView{AllowedOperations: []string{OperationPortsForward}, NetworkAccess: NetworkAccessRestricted},
		ForwardRequest{RemoteHost: "127.0.0.1", RemotePort: 1})
	require.ErrorIs(t, err, ErrDenied)
	_, err = adapter.ForwardPort(context.Background(),
		PolicyView{AllowedOperations: []string{OperationPortsForward}, NetworkAccess: NetworkAccessFull,
			DeniedHosts: []string{"127.0.0.1"}},
		ForwardRequest{RemoteHost: "127.0.0.1", RemotePort: 1})
	require.ErrorIs(t, err, ErrDenied)
	// Разрешённый хост/порт проходит egress и упирается в соединение.
	_, err = adapter.ForwardPort(context.Background(),
		PolicyView{AllowedOperations: []string{OperationPortsForward}, NetworkAccess: NetworkAccessRestricted,
			AllowedHosts: []string{"127.0.0.1"}, AllowedPorts: []int{1}},
		ForwardRequest{RemoteHost: "127.0.0.1", RemotePort: 1})
	require.ErrorIs(t, err, ErrNotConnected)
}

func TestSSHConnectRequiresHostKeyPinning(t *testing.T) {
	// §15.1 «подмена SSH-сервера»: без подтверждённого ключа — отказ до диала.
	cfg := SSHConfig{
		Host:          "127.0.0.1",
		Port:          1,
		User:          "deploy",
		CredentialRef: "ref",
		Broker:        NewBroker(MapSource{"ref": {User: "deploy", Password: []byte("pw")}}, nil),
	}
	err := NewSSHAdapter(cfg).Connect(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "host key pinning")

	// Без брокера секретов — тоже отказ, но уже до host key (fail-closed).
	err = NewSSHAdapter(SSHConfig{Host: "127.0.0.1", User: "u"}).Connect(context.Background())
	require.Error(t, err)
}

func testKeyPair(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(priv)
	require.NoError(t, err)
	return signer, ssh.FingerprintSHA256(signer.PublicKey())
}

func TestHostKeyCallbackPinning(t *testing.T) {
	pinnedSigner, pinnedFingerprint := testKeyPair(t)
	otherSigner, _ := testKeyPair(t)

	// По fingerprint.
	callback, err := newHostKeyCallback([]string{pinnedFingerprint})
	require.NoError(t, err)
	require.NoError(t, callback("host:22", nil, pinnedSigner.PublicKey()))
	err = callback("host:22", nil, otherSigner.PublicKey())
	require.Error(t, err)
	require.Contains(t, err.Error(), "not pinned")

	// По строке authorized_keys.
	authorized := string(ssh.MarshalAuthorizedKey(pinnedSigner.PublicKey()))
	callback, err = newHostKeyCallback([]string{authorized})
	require.NoError(t, err)
	require.NoError(t, callback("host:22", nil, pinnedSigner.PublicKey()))
	require.Error(t, callback("host:22", nil, otherSigner.PublicKey()))

	// Пустой набор ключей — отказ (нет подтверждённого ключа).
	_, err = newHostKeyCallback(nil)
	require.Error(t, err)
	_, err = newHostKeyCallback([]string{"", "  "})
	require.Error(t, err)
}

type countingCredentialSource struct {
	MapSource
	resolves int
}

func (c *countingCredentialSource) Resolve(ctx context.Context, ref string) (Credential, error) {
	c.resolves++
	return c.MapSource.Resolve(ctx, ref)
}

func TestSSHConnectResolvesCredentialPerConnect(t *testing.T) {
	// Нет кэша секретов (§9.2): каждый Connect резолвит учётные данные заново.
	source := &countingCredentialSource{MapSource: MapSource{"ref": {User: "u", Password: []byte("pw")}}}
	adapter := NewSSHAdapter(SSHConfig{
		Host:               "127.0.0.1",
		Port:               1, // заведомо закрытый порт: диал упадёт после резолва
		User:               "u",
		CredentialRef:      "ref",
		Broker:             NewBroker(source, nil),
		HostKeyFingerprint: "SHA256:unused",
		DialTimeout:        50 * time.Millisecond,
	})
	for i := 0; i < 2; i++ {
		require.Error(t, adapter.Connect(context.Background()))
	}
	require.Equal(t, 2, source.resolves)
}

func TestSSHCapabilities(t *testing.T) {
	adapter := NewSSHAdapter(SSHConfig{})
	caps, err := adapter.GetCapabilities(context.Background())
	require.NoError(t, err)
	require.Contains(t, caps, OperationExec)
	require.Contains(t, caps, OperationFilesRead)
	require.Contains(t, caps, OperationFilesWrite)
	require.Contains(t, caps, OperationFilesList)
	require.Contains(t, caps, OperationProcessTerminate)
	require.Contains(t, caps, OperationArtifactTransfer)
	// forward_port поддерживается SSH-адаптером (§4.6).
	require.Contains(t, caps, OperationPortsForward)
	// PTY заявлена как возможность среды (§4.3): фактическое включение
	// требует явного разрешения мандата (shell.exec.pty) и отклоняется без него.
	require.Contains(t, caps, CapabilityPTY)
	// Не заявляем того, чего нет (Git, Docker).
	require.NotContains(t, caps, "docker")
}

func TestSSHListWorkspaces(t *testing.T) {
	adapter := NewSSHAdapter(SSHConfig{Workspaces: []WorkspaceInfo{
		{ID: "ws-1", Name: "Проект", Path: "/projects/demo", Type: "repository"},
	}})
	workspaces, err := adapter.ListWorkspaces(context.Background())
	require.NoError(t, err)
	require.Len(t, workspaces, 1)
	require.Equal(t, "/projects/demo", workspaces[0].Path)
	// Возвращается копия: вызывающий не мутирует конфигурацию адаптера.
	workspaces[0].Path = "/hacked"
	again, err := adapter.ListWorkspaces(context.Background())
	require.NoError(t, err)
	require.Equal(t, "/projects/demo", again[0].Path)
}

func TestSSHExecRequestValidation(t *testing.T) {
	adapter := NewSSHAdapter(SSHConfig{})
	policy := PolicyView{AllowedOperations: []string{OperationExec}}
	// Пустая команда — отказ.
	_, err := adapter.Exec(context.Background(), policy, ExecRequest{Command: "  "})
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrDenied)
}

func TestSSHConfigValidation(t *testing.T) {
	// Без адреса — отказ.
	require.Error(t, SSHConfig{Broker: NewBroker(MapSource{}, nil), HostKeyFingerprint: "SHA256:x"}.validate())
	// Подмена адреса — отказ.
	require.Error(t, SSHConfig{Host: "host/other", Broker: NewBroker(MapSource{}, nil), HostKeyFingerprint: "SHA256:x"}.validate())
	// Пиннинг обязателен.
	require.Error(t, SSHConfig{Host: "example.com", Broker: NewBroker(MapSource{}, nil)}.validate())
	require.NoError(t, SSHConfig{Host: "example.com", Broker: NewBroker(MapSource{}, nil),
		HostKeyFingerprint: "SHA256:x"}.validate())
}

// compile-time соответствие контракту (§4.5).
func TestSSHAdapterImplementsContracts(t *testing.T) {
	var adapter Adapter = NewSSHAdapter(SSHConfig{})
	_, ok := adapter.(PortForwarder)
	require.True(t, ok)
}
