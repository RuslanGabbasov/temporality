package execadapter

// SSH-адаптер (§4.3) поверх golang.org/x/crypto/ssh + SFTP (github.com/pkg/sftp).
//
// Безопасность:
//   - обязательный пиннинг host key (§15.1 «подмена SSH-сервера»): без
//     подтверждённого ключа подключение отклоняется;
//   - учётные данные приходят только через Credential Broker (§9.2) и живут
//     в транзитных значениях до конца Connect;
//   - каждая операция перепроверяет PolicyView до выполнения (§4.5).
//
// Честные границы (§8.3, §4.3): обычный SSH shell даёт агенту права удалённой
// учётной записи — политика ограничивает операции, проходящие через адаптер,
// но не изолирует команду от остальной среды сервера. TerminateProcess — это
// `kill` (SIGTERM) без гарантии остановки потомков. Для жёсткого ограничения
// применяются непривилегированные учётные записи и серверные ограничения.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const (
	defaultDialTimeout    = 10 * time.Second
	defaultMaxOutputBytes = 1 << 20 // 1 MiB на каждый поток вывода
)

// sshCapabilities — возможности SSH-адаптера (§4.6). Git, Docker и пр. не
// заявляются: агент не должен предполагать неподдерживаемые операции. PTY
// заявляется как возможность среды (§4.3): фактическое включение требует
// явного разрешения мандата (shell.exec.pty) и отклоняется без него.
var sshCapabilities = []string{
	OperationExec,
	OperationFilesRead,
	OperationFilesWrite,
	OperationFilesList,
	OperationProcessTerminate,
	OperationArtifactTransfer,
	OperationPortsForward,
	CapabilityPTY,
}

// SSHConfig — конфигурация SSH-адаптера. Секретов здесь нет: только ссылка
// на секрет в Credential Broker (§9.1).
type SSHConfig struct {
	// Host — адрес сервера (без порта), Port — 0 означает 22.
	Host string
	Port int
	// User — учётная запись удалённой стороны; при пустом значении
	// используется Credential.User.
	User string
	// CredentialRef — ссылка на учётные данные в Credential Broker.
	CredentialRef string
	// Broker — единственная точка получения секретов (обязателен).
	Broker *Broker

	// HostKeyFingerprint — обязательный пиннинг host key: "SHA256:..." или
	// legacy "MD5:...". Без подтверждённого ключа подключение отклоняется.
	HostKeyFingerprint string
	// AllowedHostKeys — дополнительные допустимые ключи: fingerprint
	// ("SHA256:..." / "MD5:...") или строка authorized_keys с публичным ключом.
	AllowedHostKeys []string

	// Workspaces — рабочие области, доступные через этот target (§2.2).
	Workspaces []WorkspaceInfo

	// MaxOutputBytes — лимит каждого потока вывода Exec (0 → 1 MiB);
	// превышение помечается ExecResult.Truncated.
	MaxOutputBytes int
	// DialTimeout — таймаут TCP-подключения и handshake (0 → 10s).
	DialTimeout time.Duration
	// Logger — журнал событий адаптера (например, отвергнутые сервером env);
	// nil → slog.Default().
	Logger *slog.Logger
}

func (c SSHConfig) port() int {
	if c.Port > 0 {
		return c.Port
	}
	return 22
}

func (c SSHConfig) dialTimeout() time.Duration {
	if c.DialTimeout > 0 {
		return c.DialTimeout
	}
	return defaultDialTimeout
}

func (c SSHConfig) maxOutputBytes() int {
	if c.MaxOutputBytes > 0 {
		return c.MaxOutputBytes
	}
	return defaultMaxOutputBytes
}

func (c SSHConfig) logger() *slog.Logger {
	if c.Logger != nil {
		return c.Logger
	}
	return slog.Default()
}

// validate — проверка конфигурации ДО получения секретов: секреты не
// запрашиваются для заведомо непригодного подключения.
func (c SSHConfig) validate() error {
	if strings.TrimSpace(c.Host) == "" {
		return errors.New("execadapter: ssh host is not configured")
	}
	if strings.ContainsRune(c.Host, 0) || strings.ContainsAny(c.Host, "/ \t") {
		return fmt.Errorf("execadapter: invalid ssh host %q", c.Host)
	}
	if c.Broker == nil {
		return errors.New("execadapter: credential broker is not configured")
	}
	if len(c.hostKeyEntries("")) == 0 {
		// §15.1 «подмена SSH-сервера»: без пиннинга не подключаемся вовсе.
		return errors.New("execadapter: ssh host key pinning is not configured (HostKeyFingerprint/AllowedHostKeys)")
	}
	return nil
}

// hostKeyEntries — все допустимые ключи: конфигурационные + пиннинг из
// полученных учётных данных (если задан).
func (c SSHConfig) hostKeyEntries(credFingerprint string) []string {
	entries := make([]string, 0, 2+len(c.AllowedHostKeys))
	if c.HostKeyFingerprint != "" {
		entries = append(entries, c.HostKeyFingerprint)
	}
	if credFingerprint != "" {
		entries = append(entries, credFingerprint)
	}
	for _, key := range c.AllowedHostKeys {
		if key != "" {
			entries = append(entries, key)
		}
	}
	return entries
}

// SSHAdapter — реализация Adapter поверх SSH + SFTP. Потокобезопасен.
type SSHAdapter struct {
	cfg SSHConfig

	mu         sync.Mutex
	client     *ssh.Client
	sftpClient *sftp.Client
}

var (
	_ Adapter        = (*SSHAdapter)(nil)
	_ PortForwarder  = (*SSHAdapter)(nil)
	_ StreamExecutor = (*SSHAdapter)(nil)
)

// NewSSHAdapter создаёт SSH-адаптер. Подключение выполняется явным Connect.
func NewSSHAdapter(cfg SSHConfig) *SSHAdapter {
	return &SSHAdapter{cfg: cfg}
}

// Connect устанавливает SSH-соединение: резолвит учётные данные через Broker
// (каждый Connect — заново, без кэша), проверяет host key по пиннингу и
// выполняет handshake. Повторный Connect закрывает прежнее соединение и
// создаёт новое — так отзыв учётных данных действует и на переподключение.
func (a *SSHAdapter) Connect(ctx context.Context) error {
	if err := a.cfg.validate(); err != nil {
		return err
	}
	// Секреты живут только в транзитных значениях до конца Connect (§9.1).
	cred, err := a.cfg.Broker.Resolve(ctx, a.cfg.CredentialRef, "connect")
	if err != nil {
		return fmt.Errorf("ssh connect: %w", err)
	}
	defer cred.Clear()

	user := a.cfg.User
	if user == "" {
		user = cred.User
	}
	if user == "" {
		return errors.New("execadapter: ssh user is not configured")
	}
	auth, err := credentialAuth(cred)
	if err != nil {
		return fmt.Errorf("ssh connect: %w", err)
	}
	hostKeyCallback, err := newHostKeyCallback(a.cfg.hostKeyEntries(cred.HostKeyFingerprint))
	if err != nil {
		return fmt.Errorf("ssh connect: %w", err)
	}

	addr := net.JoinHostPort(a.cfg.Host, strconv.Itoa(a.cfg.port()))
	clientConfig := &ssh.ClientConfig{
		User:            user,
		Auth:            auth,
		HostKeyCallback: hostKeyCallback,
		Timeout:         a.cfg.dialTimeout(),
	}
	dialer := net.Dialer{Timeout: a.cfg.dialTimeout()}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("ssh connect to %s: %w", addr, err)
	}
	// Handshake с дедлайном: ssh.NewClientConn не принимает ctx.
	if tcp, ok := conn.(interface{ SetDeadline(time.Time) error }); ok {
		_ = tcp.SetDeadline(time.Now().Add(a.cfg.dialTimeout()))
		defer tcp.SetDeadline(time.Time{})
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, addr, clientConfig)
	if err != nil {
		conn.Close()
		return fmt.Errorf("ssh handshake with %s: %w", addr, err)
	}
	client := ssh.NewClient(sshConn, chans, reqs)

	a.mu.Lock()
	oldClient, oldSFTP := a.client, a.sftpClient
	a.client, a.sftpClient = client, nil
	a.mu.Unlock()
	if oldSFTP != nil {
		oldSFTP.Close()
	}
	if oldClient != nil {
		oldClient.Close()
	}
	return nil
}

// Disconnect закрывает соединение (§4.3: корректное завершение при отзыве
// Mandate). Уже закрытое соединение — не ошибка.
func (a *SSHAdapter) Disconnect(ctx context.Context) error {
	a.mu.Lock()
	sftpClient, client := a.sftpClient, a.client
	a.sftpClient, a.client = nil, nil
	a.mu.Unlock()

	var firstErr error
	if sftpClient != nil {
		if err := sftpClient.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if client != nil {
		if err := client.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// HealthCheck — дешёвая проверка живости соединения.
func (a *SSHAdapter) HealthCheck(ctx context.Context) error {
	session, err := a.session()
	if err != nil {
		return err
	}
	defer session.Close()
	if err := runSessionCommand(ctx, session, "true"); err != nil {
		return fmt.Errorf("ssh health check: %w", err)
	}
	return nil
}

// GetCapabilities — список возможностей адаптера (§4.6).
func (a *SSHAdapter) GetCapabilities(ctx context.Context) ([]string, error) {
	out := make([]string, len(sshCapabilities))
	copy(out, sshCapabilities)
	return out, nil
}

// InspectEnvironment — сведения об удалённой среде (§4.5).
func (a *SSHAdapter) InspectEnvironment(ctx context.Context) (EnvironmentInfo, error) {
	session, err := a.session()
	if err != nil {
		return EnvironmentInfo{}, err
	}
	defer session.Close()
	out := &cappedBuffer{limit: 4096}
	session.Stdout = out
	command := `printf '%s\n' "$(uname -s)" "$(id -un)" "$(hostname)" "$HOME"`
	if err := runSessionCommand(ctx, session, command); err != nil {
		return EnvironmentInfo{}, fmt.Errorf("ssh inspect environment: %w", err)
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) < 4 {
		return EnvironmentInfo{}, fmt.Errorf("ssh inspect environment: unexpected output %q", out.String())
	}
	return EnvironmentInfo{OS: lines[0], User: lines[1], Hostname: lines[2], Home: lines[3],
		ShellSemantics: ShellSemanticsPOSIX}, nil
}

// ListWorkspaces — рабочие области из конфигурации target (§4.5): адаптер
// не расширяет полномочия и не «обнаруживает» области на сервере сам.
func (a *SSHAdapter) ListWorkspaces(ctx context.Context) ([]WorkspaceInfo, error) {
	out := make([]WorkspaceInfo, len(a.cfg.Workspaces))
	copy(out, a.cfg.Workspaces)
	return out, nil
}

// Exec исполняет команду через SSH-сессию (§4.3): Cwd — через cd-обёртку с
// shell-quoting, Env — через session.Setenv. Отмена ctx завершает сессию.
// Ненулевой код выхода не является ошибкой — см. ExecResult.ExitCode.
func (a *SSHAdapter) Exec(ctx context.Context, policy PolicyView, req ExecRequest) (ExecResult, error) {
	return a.exec(ctx, policy, req, nil)
}

// StreamExec — Exec с потоковым выводом (§8.4): чанки уходят в sink по мере
// появления (stdout и stderr в порядке прибытия), итоговый ExecResult разводит
// потоки как обычно. Лимит MaxOutputBytes действует на накопленный результат —
// sink получает живой поток целиком. Таймаут и отмена ctx завершают сессию
// немедленно (§4.3).
func (a *SSHAdapter) StreamExec(ctx context.Context, policy PolicyView, req ExecRequest, sink func(chunk string)) (ExecResult, error) {
	return a.exec(ctx, policy, req, sink)
}

func (a *SSHAdapter) exec(ctx context.Context, policy PolicyView, req ExecRequest, sink func(chunk string)) (ExecResult, error) {
	// Политика проверяется до любого обращения к соединению (§4.5). PTY —
	// отдельное разрешение shell.exec.pty (§4.3): без него запрос отклоняется.
	if req.PTY != nil {
		if err := CheckPTYOperation(policy, req.Cwd); err != nil {
			return ExecResult{}, err
		}
	} else if err := CheckOperation(policy, OperationExec, req.Cwd); err != nil {
		return ExecResult{}, err
	}
	if strings.TrimSpace(req.Command) == "" {
		return ExecResult{}, errors.New("execadapter: ssh exec: empty command")
	}
	if err := req.PTY.validate(); err != nil {
		return ExecResult{}, fmt.Errorf("execadapter: ssh exec: %w", err)
	}
	session, err := a.session()
	if err != nil {
		return ExecResult{}, err
	}
	defer session.Close()

	limit := a.cfg.maxOutputBytes()
	// PTY (§4.3): запрашивается до запуска команды; вывод псевдотерминала
	// объединён в один поток (stderr в канале PTY не разделяется) и копится
	// в одном буфере с лимитом MaxOutputBytes. Без PTY потоки раздельные.
	var stdout, stderr, combined *cappedBuffer
	if req.PTY != nil {
		if err := session.RequestPty(req.PTY.term(), req.PTY.rows(), req.PTY.cols(),
			ssh.TerminalModes{ssh.ECHO: 0}); err != nil {
			return ExecResult{}, fmt.Errorf("execadapter: ssh pty request: %w", err)
		}
		combined = &cappedBuffer{limit: limit}
		if sink != nil {
			tee := &streamTee{buf: combined, sink: sink}
			session.Stdout, session.Stderr = tee, tee
		} else {
			session.Stdout, session.Stderr = combined, combined
		}
	} else {
		stdout, stderr = &cappedBuffer{limit: limit}, &cappedBuffer{limit: limit}
		if sink != nil {
			session.Stdout, session.Stderr = &streamTee{buf: stdout, sink: sink}, &streamTee{buf: stderr, sink: sink}
		} else {
			session.Stdout, session.Stderr = stdout, stderr
		}
	}

	for key, value := range req.Env {
		if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, 0) {
			return ExecResult{}, fmt.Errorf("execadapter: ssh exec: invalid environment variable %q", key)
		}
		if err := session.Setenv(key, value); err != nil {
			// Сервер вправе отвергать переменные (например, sshd с AcceptEnv):
			// это не ошибка исполнения, но фиксируется в журнале (§4.3).
			a.cfg.logger().Warn("ssh: environment variable rejected by server",
				"host", a.cfg.Host, "env", key, "error", err)
		}
	}

	runCtx := ctx
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}

	command := buildShellCommand(req.Cwd, req.Command)
	done := make(chan error, 1)
	go func() { done <- session.Run(command) }()

	var (
		runErr   error
		canceled bool
	)
	select {
	case runErr = <-done:
	case <-runCtx.Done():
		// Отмена через завершение сессии (§4.3).
		session.Close()
		<-done
		runErr, canceled = runCtx.Err(), true
	}

	result := ExecResult{PTY: req.PTY != nil}
	if req.PTY != nil {
		result.Stdout = combined.String()
		result.Truncated = combined.truncatedFlag()
	} else {
		result.Stdout, result.Stderr = stdout.String(), stderr.String()
		result.Truncated = stdout.truncatedFlag() || stderr.truncatedFlag()
	}
	if canceled {
		result.ExitCode = -1
		return result, fmt.Errorf("execadapter: ssh exec: %w", runErr)
	}
	switch exitErr := runErr.(type) {
	case nil:
		result.ExitCode = 0
	case *ssh.ExitError:
		result.ExitCode = exitErr.ExitStatus()
	default:
		result.ExitCode = -1
		return result, fmt.Errorf("execadapter: ssh exec: %w", runErr)
	}
	return result, nil
}

// ReadFile читает файл внутри AllowedPaths через SFTP (§10.2).
func (a *SSHAdapter) ReadFile(ctx context.Context, policy PolicyView, targetPath string) ([]byte, error) {
	if err := CheckOperation(policy, OperationFilesRead, targetPath); err != nil {
		return nil, err
	}
	remote, err := normalizePath(targetPath)
	if err != nil {
		return nil, &PolicyError{Operation: OperationFilesRead, Path: targetPath, Reason: err.Error()}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	client, err := a.sftp()
	if err != nil {
		return nil, err
	}
	file, err := client.Open(remote)
	if err != nil {
		return nil, fmt.Errorf("execadapter: ssh read file %s: %w", remote, err)
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("execadapter: ssh read file %s: %w", remote, err)
	}
	return data, nil
}

// WriteFile записывает файл внутри AllowedPaths через SFTP. Запись
// атомарная по возможности: временный файл в том же каталоге + rename.
func (a *SSHAdapter) WriteFile(ctx context.Context, policy PolicyView, targetPath string, data []byte) error {
	return a.TransferArtifact(ctx, policy, bytes.NewReader(data), targetPath)
}

// ListFiles возвращает метаданные каталога внутри AllowedPaths (§10.2).
func (a *SSHAdapter) ListFiles(ctx context.Context, policy PolicyView, targetPath string) ([]FileInfo, error) {
	if err := CheckOperation(policy, OperationFilesList, targetPath); err != nil {
		return nil, err
	}
	remote, err := normalizePath(targetPath)
	if err != nil {
		return nil, &PolicyError{Operation: OperationFilesList, Path: targetPath, Reason: err.Error()}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	client, err := a.sftp()
	if err != nil {
		return nil, err
	}
	entries, err := client.ReadDir(remote)
	if err != nil {
		return nil, fmt.Errorf("execadapter: ssh list files %s: %w", remote, err)
	}
	out := make([]FileInfo, 0, len(entries))
	for _, entry := range entries {
		out = append(out, FileInfo{
			Name:    entry.Name(),
			Size:    entry.Size(),
			IsDir:   entry.IsDir(),
			ModTime: entry.ModTime(),
		})
	}
	return out, nil
}

// StatFile — метаданные файла без чтения содержимого (FileStater, §6.2):
// размер и существование для событий file.*. Проверка политики — та же, что
// у чтения: метаданные файла не менее чувствительны, чем его содержимое.
func (a *SSHAdapter) StatFile(ctx context.Context, policy PolicyView, targetPath string) (FileInfo, error) {
	if err := CheckOperation(policy, OperationFilesRead, targetPath); err != nil {
		return FileInfo{}, err
	}
	remote, err := normalizePath(targetPath)
	if err != nil {
		return FileInfo{}, &PolicyError{Operation: OperationFilesRead, Path: targetPath, Reason: err.Error()}
	}
	if err := ctx.Err(); err != nil {
		return FileInfo{}, err
	}
	client, err := a.sftp()
	if err != nil {
		return FileInfo{}, err
	}
	entry, err := client.Stat(remote)
	if err != nil {
		return FileInfo{}, fmt.Errorf("execadapter: ssh stat %s: %w", remote, err)
	}
	return FileInfo{
		Name: entry.Name(), Size: entry.Size(),
		IsDir: entry.IsDir(), ModTime: entry.ModTime(),
	}, nil
}

// TerminateProcess отправляет `kill` (SIGTERM) процессу на удалённой стороне.
// Честно (§8.3): без shell и серверных ограничений нет гарантии, что процесс
// и его потомки действительно остановлены.
func (a *SSHAdapter) TerminateProcess(ctx context.Context, policy PolicyView, pid int) error {
	if err := CheckOperation(policy, OperationProcessTerminate, ""); err != nil {
		return err
	}
	if pid <= 0 {
		return fmt.Errorf("execadapter: ssh terminate process: invalid pid %d", pid)
	}
	session, err := a.session()
	if err != nil {
		return err
	}
	defer session.Close()
	stderr := &cappedBuffer{limit: 4096}
	session.Stderr = stderr
	if err := runSessionCommand(ctx, session, "kill "+strconv.Itoa(pid)); err != nil {
		return fmt.Errorf("execadapter: ssh terminate process %d: %w: %s",
			pid, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// TransferArtifact пишет поток артефакта на удалённую сторону через SFTP
// (§10.2 «передача артефактов»): временный файл + rename.
func (a *SSHAdapter) TransferArtifact(ctx context.Context, policy PolicyView, local io.Reader, remotePath string) error {
	if err := CheckOperation(policy, OperationArtifactTransfer, remotePath); err != nil {
		return err
	}
	remote, err := normalizePath(remotePath)
	if err != nil {
		return &PolicyError{Operation: OperationArtifactTransfer, Path: remotePath, Reason: err.Error()}
	}
	if local == nil {
		return errors.New("execadapter: ssh transfer artifact: nil reader")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	client, err := a.sftp()
	if err != nil {
		return err
	}
	return sftpWriteAtomic(ctx, client, remote, local)
}

// ForwardPort — опциональная возможность forward_port (§11.2): туннель
// direct-tcpip через SSH. Требует явной операции ports.forward и
// NetworkAccess != none (§11.3).
func (a *SSHAdapter) ForwardPort(ctx context.Context, policy PolicyView, req ForwardRequest) (net.Conn, error) {
	// Политика проверяется до любого обращения к соединению (§4.5).
	if err := CheckOperation(policy, OperationPortsForward, ""); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.RemoteHost) == "" || strings.ContainsRune(req.RemoteHost, 0) {
		return nil, errors.New("execadapter: ssh forward port: remote host is not set")
	}
	if req.RemotePort <= 0 || req.RemotePort > 65535 {
		return nil, fmt.Errorf("execadapter: ssh forward port: invalid remote port %d", req.RemotePort)
	}
	// Egress-политика (§11.3) перепроверяется адаптером независимо от слоя
	// ядра: allowlist хостов/портов и denied_hosts — до открытия туннеля.
	if err := CheckNetworkEgress(policy, OperationPortsForward, req.RemoteHost, req.RemotePort); err != nil {
		return nil, err
	}
	client, err := a.connected()
	if err != nil {
		return nil, err
	}
	addr := net.JoinHostPort(req.RemoteHost, strconv.Itoa(req.RemotePort))
	type dialResult struct {
		conn net.Conn
		err  error
	}
	done := make(chan dialResult, 1)
	go func() {
		conn, err := client.Dial("tcp", addr)
		done <- dialResult{conn, err}
	}()
	select {
	case result := <-done:
		if result.err != nil {
			return nil, fmt.Errorf("execadapter: ssh forward port to %s: %w", addr, result.err)
		}
		return result.conn, nil
	case <-ctx.Done():
		go func() {
			if result := <-done; result.conn != nil {
				result.conn.Close()
			}
		}()
		return nil, fmt.Errorf("execadapter: ssh forward port to %s: %w", addr, ctx.Err())
	}
}

// connected — текущее SSH-соединение или ErrNotConnected.
func (a *SSHAdapter) connected() (*ssh.Client, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client == nil {
		return nil, ErrNotConnected
	}
	return a.client, nil
}

// session — новая SSH-сессия поверх текущего соединения.
func (a *SSHAdapter) session() (*ssh.Session, error) {
	client, err := a.connected()
	if err != nil {
		return nil, err
	}
	session, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("execadapter: ssh open session: %w", err)
	}
	return session, nil
}

// sftp — SFTP-клиент поверх текущего соединения (создаётся лениво: сервер
// без подсистемы sftp остаётся пригодным для shell.exec).
func (a *SSHAdapter) sftp() (*sftp.Client, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client == nil {
		return nil, ErrNotConnected
	}
	if a.sftpClient == nil {
		client, err := sftp.NewClient(a.client)
		if err != nil {
			return nil, fmt.Errorf("execadapter: ssh open sftp subsystem: %w", err)
		}
		a.sftpClient = client
	}
	return a.sftpClient, nil
}

// runSessionCommand исполняет команду, закрывая сессию при отмене ctx
// (§4.3: отмена через завершение сессии).
func runSessionCommand(ctx context.Context, session *ssh.Session, command string) error {
	done := make(chan error, 1)
	go func() { done <- session.Run(command) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		session.Close()
		<-done
		return ctx.Err()
	}
}

// credentialAuth — auth-методы из учётных данных; секреты не покидают
// пределы этого вызова (значения обнуляются после Connect).
func credentialAuth(cred Credential) ([]ssh.AuthMethod, error) {
	var methods []ssh.AuthMethod
	if len(cred.PrivateKey) > 0 {
		var (
			signer ssh.Signer
			err    error
		)
		if len(cred.Passphrase) > 0 {
			signer, err = ssh.ParsePrivateKeyWithPassphrase(cred.PrivateKey, cred.Passphrase)
		} else {
			signer, err = ssh.ParsePrivateKey(cred.PrivateKey)
		}
		if err != nil {
			return nil, fmt.Errorf("parse ssh private key: %w", err)
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}
	if len(cred.Password) > 0 {
		methods = append(methods, ssh.Password(string(cred.Password)))
	}
	if len(methods) == 0 {
		return nil, errors.New("credential has no usable authentication material")
	}
	return methods, nil
}

// newHostKeyCallback — проверка host key по пиннингу (§15.1). Каждая запись —
// либо fingerprint ("SHA256:..." / "MD5:..."), либо строка authorized_keys с
// публичным ключом. Пустой набор — отказ: подключение без подтверждённого
// ключа недопустимо.
func newHostKeyCallback(entries []string) (ssh.HostKeyCallback, error) {
	type pinnedKey struct {
		fingerprint string
		key         ssh.PublicKey
	}
	pinned := make([]pinnedKey, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(entry)); err == nil {
			pinned = append(pinned, pinnedKey{key: key})
			continue
		}
		pinned = append(pinned, pinnedKey{fingerprint: entry})
	}
	if len(pinned) == 0 {
		return nil, errors.New("ssh host key pinning is empty")
	}
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		sha := ssh.FingerprintSHA256(key)
		md5 := ssh.FingerprintLegacyMD5(key)
		for _, candidate := range pinned {
			if candidate.key != nil {
				if bytes.Equal(key.Marshal(), candidate.key.Marshal()) {
					return nil
				}
				continue
			}
			if candidate.fingerprint == sha || candidate.fingerprint == md5 {
				return nil
			}
		}
		return fmt.Errorf("ssh host key of %s is not pinned (got %s): refusing connection to prevent server impersonation",
			hostname, sha)
	}, nil
}

// buildShellCommand — команда с cd-обёрткой рабочего каталога (§4.3).
func buildShellCommand(cwd, command string) string {
	if cwd == "" {
		return command
	}
	return "cd " + shellQuote(cwd) + " && " + command
}

// shellQuote — quoting одинарными кавычками с экранированием встроенных.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// cappedBuffer — буфер вывода с лимитом: превышение отсекается и помечается
// в ExecResult.Truncated, поток при этом не прерывается. Замок защищает от
// конкурентной записи: при PTY stdout и stderr пишут в один буфер.
type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	room := b.limit - b.buf.Len()
	switch {
	case room <= 0:
		if len(p) > 0 {
			b.truncated = true
		}
	case len(p) <= room:
		b.buf.Write(p)
	default:
		b.buf.Write(p[:room])
		b.truncated = true
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// truncatedFlag — признак отсечения вывода (потокобезопасно).
func (b *cappedBuffer) truncatedFlag() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

// streamTee — потоковый вывод (§8.4): каждый чанк уходит в sink в порядке
// прибытия и параллельно копится в cappedBuffer с лимитом MaxOutputBytes.
type streamTee struct {
	buf  *cappedBuffer
	sink func(chunk string)
}

func (t *streamTee) Write(p []byte) (int, error) {
	if len(p) > 0 {
		t.sink(string(p))
	}
	return t.buf.Write(p)
}

// sftpWriteAtomic — запись через временный файл в каталоге назначения и
// rename: «атомарная по возможности» (§10.2). PosixRename переименует и
// поверх существующего файла; при его отсутствии — обычный Rename.
func sftpWriteAtomic(ctx context.Context, client *sftp.Client, remote string, local io.Reader) error {
	temp := path.Join(path.Dir(remote), ".execadapter-tmp-"+randomSuffix())
	file, err := client.Create(temp)
	if err != nil {
		return fmt.Errorf("execadapter: ssh write file %s: %w", remote, err)
	}
	_, copyErr := io.Copy(file, local)
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		client.Remove(temp)
		if copyErr != nil {
			return fmt.Errorf("execadapter: ssh write file %s: %w", remote, copyErr)
		}
		return fmt.Errorf("execadapter: ssh write file %s: %w", remote, closeErr)
	}
	if err := ctx.Err(); err != nil {
		client.Remove(temp)
		return err
	}
	if err := renameRemote(client, temp, remote); err != nil {
		client.Remove(temp)
		return fmt.Errorf("execadapter: ssh write file %s: %w", remote, err)
	}
	return nil
}

func renameRemote(client *sftp.Client, oldPath, newPath string) error {
	if err := client.PosixRename(oldPath, newPath); err == nil {
		return nil
	}
	return client.Rename(oldPath, newPath)
}

func randomSuffix() string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(buf)
}
