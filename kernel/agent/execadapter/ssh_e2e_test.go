package execadapter

// End-to-end тесты SSH-адаптера (§4.3) поверх ин-процесс SSH-сервера:
// подключение с пиннингом host key, exec (env/cwd/таймаут/отмена/усечение),
// файлы через SFTP (чтение/запись/список/артефакты), TerminateProcess,
// port forwarding, повторный резолв секретов при каждом Connect.

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// newTestLogger — журнал адаптера в буфер для проверки фиксации событий.
func newTestLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, nil))
}

func testSSHConfig(server *testSSHServer) SSHConfig {
	return SSHConfig{
		Host:               "127.0.0.1",
		Port:               server.port(),
		User:               testSSHUser,
		CredentialRef:      "ref",
		Broker:             NewBroker(MapSource{"ref": {User: testSSHUser, Password: []byte(testSSHPassword)}}, nil),
		HostKeyFingerprint: server.fingerprint(),
	}
}

func connectTestSSH(t *testing.T, server *testSSHServer, mutate func(*SSHConfig)) *SSHAdapter {
	t.Helper()
	cfg := testSSHConfig(server)
	if mutate != nil {
		mutate(&cfg)
	}
	adapter := NewSSHAdapter(cfg)
	require.NoError(t, adapter.Connect(context.Background()))
	t.Cleanup(func() { adapter.Disconnect(context.Background()) })
	return adapter
}

// filePolicy — политика файловых операций внутри dir.
func filePolicy(dir string, operations ...string) PolicyView {
	return PolicyView{AllowedOperations: operations, AllowedPaths: []string{dir}}
}

func execPolicy() PolicyView {
	return PolicyView{AllowedOperations: []string{OperationExec}}
}

func TestSSHAdapterExecEndToEnd(t *testing.T) {
	server := startTestSSHServer(t)
	adapter := connectTestSSH(t, server, func(cfg *SSHConfig) { cfg.MaxOutputBytes = 1 << 10 })

	// Env доходит до команды (session.Setenv).
	result, err := adapter.Exec(context.Background(), execPolicy(),
		ExecRequest{Command: `printf %s "$GREETING"`, Env: map[string]string{"GREETING": "hello"}})
	require.NoError(t, err)
	require.Equal(t, "hello", result.Stdout)
	require.Equal(t, 0, result.ExitCode)
	require.False(t, result.Truncated)

	// Cwd — cd-обёртка с quoting, включая одинарную кавычку в имени.
	// Cwd проверяется по AllowedPaths (path в CheckOperation).
	dir := filepath.Join(t.TempDir(), "it's dir")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	result, err = adapter.Exec(context.Background(), filePolicy(filepath.Dir(dir), OperationExec),
		ExecRequest{Command: "pwd", Cwd: dir})
	require.NoError(t, err)
	require.Equal(t, dir, strings.TrimSpace(result.Stdout))
	// Cwd вне AllowedPaths — отказ до выполнения.
	_, err = adapter.Exec(context.Background(), execPolicy(), ExecRequest{Command: "pwd", Cwd: dir})
	require.ErrorIs(t, err, ErrDenied)

	// Ненулевой код выхода не является ошибкой Go-вызова.
	result, err = adapter.Exec(context.Background(), execPolicy(), ExecRequest{Command: "echo oops >&2; exit 3"})
	require.NoError(t, err)
	require.Equal(t, 3, result.ExitCode)
	require.Equal(t, "oops\n", result.Stderr)

	// Stdout и stderr разведены.
	result, err = adapter.Exec(context.Background(), execPolicy(),
		ExecRequest{Command: "echo out; echo err >&2"})
	require.NoError(t, err)
	require.Equal(t, "out\n", result.Stdout)
	require.Equal(t, "err\n", result.Stderr)
}

func TestSSHAdapterExecTruncation(t *testing.T) {
	server := startTestSSHServer(t)
	adapter := connectTestSSH(t, server, func(cfg *SSHConfig) { cfg.MaxOutputBytes = 4 })

	result, err := adapter.Exec(context.Background(), execPolicy(), ExecRequest{Command: "printf 0123456789"})
	require.NoError(t, err)
	require.Equal(t, "0123", result.Stdout)
	require.True(t, result.Truncated)
	require.Equal(t, 0, result.ExitCode)
}

func TestSSHAdapterExecTimeoutAndCancel(t *testing.T) {
	server := startTestSSHServer(t)
	adapter := connectTestSSH(t, server, nil)

	// Таймаут запроса завершает сессию (§4.3).
	start := time.Now()
	_, err := adapter.Exec(context.Background(), execPolicy(),
		ExecRequest{Command: "sleep 30", Timeout: 200 * time.Millisecond})
	require.Error(t, err)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 10*time.Second)

	// Отмена внешнего контекста — тоже завершение сессии.
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	_, err = adapter.Exec(ctx, execPolicy(), ExecRequest{Command: "sleep 30"})
	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled)
}

func TestSSHAdapterStreamExecEndToEnd(t *testing.T) {
	server := startTestSSHServer(t)
	adapter := connectTestSSH(t, server, nil)

	// Чанки идут в sink по мере появления (§8.4), итоговый результат
	// разводит потоки как у пакетного Exec.
	var mu sync.Mutex
	var chunks []string
	result, err := adapter.StreamExec(context.Background(), execPolicy(),
		ExecRequest{Command: "for i in 1 2 3; do printf x; sleep 0.05; done"},
		func(chunk string) {
			mu.Lock()
			chunks = append(chunks, chunk)
			mu.Unlock()
		})
	require.NoError(t, err)
	require.Equal(t, "xxx", result.Stdout)
	require.Equal(t, 0, result.ExitCode)
	mu.Lock()
	joined := strings.Join(chunks, "")
	count := len(chunks)
	mu.Unlock()
	require.Equal(t, "xxx", joined, "sink получил весь вывод без потерь")
	require.Greater(t, count, 1, "вывод пришёл чанками, а не одним буфером")

	// Отмена внешнего контекста прерывает exec немедленно (§8.4).
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err = adapter.StreamExec(ctx, execPolicy(),
		ExecRequest{Command: "sleep 30"}, func(chunk string) {})
	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled)
	require.Less(t, time.Since(start), 10*time.Second)

	// Политика перепроверяется до стрима, как у Exec (§4.5).
	_, err = adapter.StreamExec(context.Background(),
		PolicyView{AllowedOperations: []string{OperationFilesRead}},
		ExecRequest{Command: "true"}, func(chunk string) {})
	require.ErrorIs(t, err, ErrDenied)
}

func TestSSHAdapterExecEnvRejectedIsNotError(t *testing.T) {
	server := startTestSSHServer(t)
	server.rejectEnv = true
	var logs bytes.Buffer
	adapter := connectTestSSH(t, server, func(cfg *SSHConfig) {
		cfg.Logger = newTestLogger(&logs)
	})

	// Сервер отвергает env: исполнение продолжается, событие фиксируется (§4.3).
	result, err := adapter.Exec(context.Background(), execPolicy(),
		ExecRequest{Command: `printf %s "${GREETING:-fallback}"`, Env: map[string]string{"GREETING": "hello"}})
	require.NoError(t, err)
	require.Equal(t, "fallback", result.Stdout)
	require.Contains(t, logs.String(), "environment variable rejected")
	require.Contains(t, logs.String(), "GREETING")
}

func TestSSHAdapterFilesEndToEnd(t *testing.T) {
	server := startTestSSHServer(t)
	adapter := connectTestSSH(t, server, nil)
	dir := t.TempDir()
	ctx := context.Background()
	policy := filePolicy(dir,
		OperationFilesRead, OperationFilesWrite, OperationFilesList, OperationArtifactTransfer)

	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("content-a"), 0o644))

	// list_files с метаданными (§10.2).
	entries, err := adapter.ListFiles(ctx, policy, dir)
	require.NoError(t, err)
	names := map[string]FileInfo{}
	for _, entry := range entries {
		names[entry.Name] = entry
	}
	require.Contains(t, names, "a.txt")
	require.Contains(t, names, "sub")
	require.Equal(t, int64(len("content-a")), names["a.txt"].Size)
	require.False(t, names["a.txt"].IsDir)
	require.True(t, names["sub"].IsDir)
	require.False(t, names["a.txt"].ModTime.IsZero())

	// read_file.
	data, err := adapter.ReadFile(ctx, policy, filepath.Join(dir, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "content-a", string(data))

	// write_file: атомарная запись, без временных файлов в каталоге.
	require.NoError(t, adapter.WriteFile(ctx, policy, filepath.Join(dir, "b.txt"), []byte("content-b")))
	data, err = adapter.ReadFile(ctx, policy, filepath.Join(dir, "b.txt"))
	require.NoError(t, err)
	require.Equal(t, "content-b", string(data))

	// Перезапись существующего файла (rename поверх).
	require.NoError(t, adapter.WriteFile(ctx, policy, filepath.Join(dir, "a.txt"), []byte("updated")))
	data, err = adapter.ReadFile(ctx, policy, filepath.Join(dir, "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "updated", string(data))

	// transfer_artifact: потоковая запись.
	require.NoError(t, adapter.TransferArtifact(ctx, policy,
		bytes.NewBufferString("artifact-bytes"), filepath.Join(dir, "c.bin")))
	data, err = adapter.ReadFile(ctx, policy, filepath.Join(dir, "c.bin"))
	require.NoError(t, err)
	require.Equal(t, "artifact-bytes", string(data))

	// Временные файлы не остаются.
	entries, err = adapter.ListFiles(ctx, policy, dir)
	require.NoError(t, err)
	for _, entry := range entries {
		require.NotContains(t, entry.Name, ".execadapter-tmp-", "временный файл остался в каталоге")
	}

	// Чтение подкаталога и запись в подкаталог.
	_, err = adapter.ListFiles(ctx, policy, filepath.Join(dir, "sub"))
	require.NoError(t, err)
	require.NoError(t, adapter.WriteFile(ctx, policy, filepath.Join(dir, "sub", "d.txt"), []byte("d")))
	data, err = adapter.ReadFile(ctx, policy, filepath.Join(dir, "sub", "d.txt"))
	require.NoError(t, err)
	require.Equal(t, "d", string(data))
}

func TestSSHAdapterFilesPolicyDenied(t *testing.T) {
	server := startTestSSHServer(t)
	adapter := connectTestSSH(t, server, nil)
	dir := t.TempDir()
	ctx := context.Background()

	// Путь вне AllowedPaths — отказ до обращения к серверу.
	_, err := adapter.ReadFile(ctx, filePolicy(dir, OperationFilesRead), "/etc/passwd")
	require.ErrorIs(t, err, ErrDenied)
	// Обход границы через .. — отказ (путь передаётся «сырым»).
	_, err = adapter.ReadFile(ctx, filePolicy(dir, OperationFilesRead), dir+"/../other/x")
	require.ErrorIs(t, err, ErrDenied)
	// denied_paths — отказ (§15.2 «чувствительные файлы»).
	denied := filePolicy(dir, OperationFilesRead)
	denied.DeniedPaths = []string{filepath.Join(dir, ".env")}
	_, err = adapter.ReadFile(ctx, denied, filepath.Join(dir, ".env"))
	require.ErrorIs(t, err, ErrDenied)
	// Операция не в перечне — отказ.
	_, err = adapter.ListFiles(ctx, filePolicy(dir, OperationFilesRead), dir)
	require.ErrorIs(t, err, ErrDenied)
	require.ErrorIs(t, adapter.WriteFile(ctx, filePolicy(dir, OperationFilesRead), filepath.Join(dir, "x"), []byte("x")), ErrDenied)
	require.ErrorIs(t, adapter.TransferArtifact(ctx, filePolicy(dir, OperationFilesWrite),
		bytes.NewBufferString("x"), filepath.Join(dir, "x")), ErrDenied)
}

func TestSSHAdapterTerminateProcess(t *testing.T) {
	server := startTestSSHServer(t)
	adapter := connectTestSSH(t, server, nil)
	ctx := context.Background()
	policy := PolicyView{AllowedOperations: []string{OperationProcessTerminate}}

	// Неудобная правда §8.3: kill без гарантии; проверяем SIGTERM процессу.
	proc := exec.Command("sleep", "30")
	require.NoError(t, proc.Start())
	t.Cleanup(func() {
		if proc.Process != nil {
			proc.Process.Kill()
		}
		proc.Wait()
	})
	require.NoError(t, adapter.TerminateProcess(ctx, policy, proc.Process.Pid))
	waited := make(chan error, 1)
	go func() { waited <- proc.Wait() }()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("terminate process: процесс не завершился")
	}

	// Некорректный pid — отказ.
	require.Error(t, adapter.TerminateProcess(ctx, policy, 0))
	require.Error(t, adapter.TerminateProcess(ctx, policy, -5))
	// Операция не разрешена — отказ.
	require.ErrorIs(t, adapter.TerminateProcess(ctx,
		PolicyView{AllowedOperations: []string{OperationExec}}, proc.Process.Pid), ErrDenied)
}

func TestSSHAdapterInspectEnvironmentAndHealth(t *testing.T) {
	server := startTestSSHServer(t)
	adapter := connectTestSSH(t, server, nil)

	require.NoError(t, adapter.HealthCheck(context.Background()))

	info, err := adapter.InspectEnvironment(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, info.OS)
	require.NotEmpty(t, info.User)
	require.NotEmpty(t, info.Hostname)
	require.NotEmpty(t, info.Home)
}

func TestSSHAdapterHostKeyRejection(t *testing.T) {
	server := startTestSSHServer(t)
	_, wrongFingerprint := testKeyPair(t)
	adapter := NewSSHAdapter(func() SSHConfig {
		cfg := testSSHConfig(server)
		cfg.HostKeyFingerprint = wrongFingerprint
		return cfg
	}())

	err := adapter.Connect(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "host key")
	// Без установленного соединения операции недоступны.
	_, err = adapter.Exec(context.Background(), execPolicy(), ExecRequest{Command: "true"})
	require.ErrorIs(t, err, ErrNotConnected)
}

func TestSSHAdapterConnectRejectsBadCredentials(t *testing.T) {
	server := startTestSSHServer(t)
	cfg := testSSHConfig(server)
	cfg.Broker = NewBroker(MapSource{"ref": {User: testSSHUser, Password: []byte("wrong")}}, nil)
	err := NewSSHAdapter(cfg).Connect(context.Background())
	require.Error(t, err)
}

func TestSSHAdapterForwardPortEndToEnd(t *testing.T) {
	server := startTestSSHServer(t)
	adapter := connectTestSSH(t, server, nil)
	host, port := startEchoServer(t)
	ctx := context.Background()

	policy := PolicyView{
		AllowedOperations: []string{OperationPortsForward},
		NetworkAccess:     NetworkAccessRestricted,
		AllowedHosts:      []string{host},
	}
	conn, err := adapter.ForwardPort(ctx, policy, ForwardRequest{
		LocalPort: 0, RemoteHost: host, RemotePort: port, Purpose: "dev server",
	})
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.Write([]byte("ping"))
	require.NoError(t, err)
	buf := make([]byte, 4)
	_, err = conn.Read(buf)
	require.NoError(t, err)
	require.Equal(t, "ping", string(buf))

	// Сетевой доступ не выдан — отказ (§11.3).
	policyNone := PolicyView{
		AllowedOperations: []string{OperationPortsForward},
		NetworkAccess:     NetworkAccessNone,
	}
	_, err = adapter.ForwardPort(ctx, policyNone,
		ForwardRequest{RemoteHost: host, RemotePort: port})
	require.ErrorIs(t, err, ErrDenied)

	// Ошибка туннеля: закрытый порт → ошибка, не паника.
	_, err = adapter.ForwardPort(ctx, policy, ForwardRequest{RemoteHost: host, RemotePort: 1})
	require.Error(t, err)
}

func TestSSHAdapterDisconnectLifecycle(t *testing.T) {
	server := startTestSSHServer(t)
	adapter := connectTestSSH(t, server, nil)
	ctx := context.Background()

	require.NoError(t, adapter.HealthCheck(ctx))
	require.NoError(t, adapter.Disconnect(ctx))
	// Повторный Disconnect не ошибка.
	require.NoError(t, adapter.Disconnect(ctx))
	// После Disconnect операции недоступны.
	_, err := adapter.Exec(ctx, execPolicy(), ExecRequest{Command: "true"})
	require.ErrorIs(t, err, ErrNotConnected)
	require.ErrorIs(t, adapter.HealthCheck(ctx), ErrNotConnected)
	dir := t.TempDir()
	_, err = adapter.ReadFile(ctx, filePolicy(dir, OperationFilesRead), dir)
	require.ErrorIs(t, err, ErrNotConnected)
}

func TestSSHAdapterReconnectResolvesSecretsAgain(t *testing.T) {
	// §9.2: Broker не кэширует секреты — каждый Connect резолвит заново
	// (отзыв/ротация действуют на переподключение).
	server := startTestSSHServer(t)
	source := &countingCredentialSource{MapSource: MapSource{
		"ref": {User: testSSHUser, Password: []byte(testSSHPassword)},
	}}
	cfg := testSSHConfig(server)
	cfg.Broker = NewBroker(source, nil)
	adapter := NewSSHAdapter(cfg)

	for i := 1; i <= 2; i++ {
		require.NoError(t, adapter.Connect(context.Background()))
		require.Equal(t, i, source.resolves)
		require.NoError(t, adapter.HealthCheck(context.Background()))
	}
	require.NoError(t, adapter.Disconnect(context.Background()))
}

func TestSSHAdapterConnectClosePreviousConnection(t *testing.T) {
	server := startTestSSHServer(t)
	adapter := connectTestSSH(t, server, nil)
	ctx := context.Background()
	// Повторный Connect заменяет соединение, а не оставляет старое.
	require.NoError(t, adapter.Connect(ctx))
	result, err := adapter.Exec(ctx, execPolicy(), ExecRequest{Command: "echo alive"})
	require.NoError(t, err)
	require.Equal(t, "alive\n", result.Stdout)
	require.NoError(t, adapter.Disconnect(context.Background()))
}
