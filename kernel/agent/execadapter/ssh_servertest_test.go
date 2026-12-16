package execadapter

// Минимальный SSH-сервер для тестов: слушает 127.0.0.1, принимает пароль и
// ключ, исполняет команды через локальный sh, отдаёт SFTP-подсистему и
// direct-tcpip туннели. Позволяет покрыть SSH-адаптер end-to-end без
// внешней инфраструктуры.

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

const (
	testSSHUser     = "deploy"
	testSSHPassword = "secret"
)

type testSSHServer struct {
	listener  net.Listener
	signer    ssh.Signer
	rejectEnv bool
	skipSFTP  bool

	mu    sync.Mutex
	conns []net.Conn
	wg    sync.WaitGroup

	ptyMu   sync.Mutex
	lastPTY testSSHServerPTY
}

// testSSHServerPTY — последний принятый pty-req (размеры терминала).
type testSSHServerPTY struct {
	term     string
	cols     int
	rows     int
	accepted bool
}

func startTestSSHServer(t *testing.T) *testSSHServer {
	t.Helper()
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(hostKey)
	require.NoError(t, err)

	server := &testSSHServer{signer: signer}
	config := &ssh.ServerConfig{
		PasswordCallback: func(conn ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if conn.User() == testSSHUser && string(password) == testSSHPassword {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("invalid credentials")
		},
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if conn.User() == testSSHUser {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("invalid user")
		},
	}
	config.AddHostKey(signer)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server.listener = listener

	server.wg.Add(1)
	go func() {
		defer server.wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			server.track(conn)
			server.wg.Add(1)
			go func() {
				defer server.wg.Done()
				server.serveConn(conn, config)
			}()
		}
	}()

	t.Cleanup(func() {
		listener.Close()
		server.mu.Lock()
		for _, conn := range server.conns {
			conn.Close()
		}
		server.mu.Unlock()
		server.wg.Wait()
	})
	return server
}

func (s *testSSHServer) port() int {
	return s.listener.Addr().(*net.TCPAddr).Port
}

func (s *testSSHServer) fingerprint() string {
	return ssh.FingerprintSHA256(s.signer.PublicKey())
}

// pty — последний принятый запрос PTY (fake PTY-вывод).
func (s *testSSHServer) pty() testSSHServerPTY {
	s.ptyMu.Lock()
	defer s.ptyMu.Unlock()
	return s.lastPTY
}

func (s *testSSHServer) track(conn net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conns = append(s.conns, conn)
}

func (s *testSSHServer) serveConn(conn net.Conn, config *ssh.ServerConfig) {
	sshConn, chans, reqs, err := ssh.NewServerConn(conn, config)
	if err != nil {
		conn.Close()
		return
	}
	defer sshConn.Close()
	go ssh.DiscardRequests(reqs)

	for newChan := range chans {
		switch newChan.ChannelType() {
		case "session":
			channel, channelReqs, err := newChan.Accept()
			if err != nil {
				continue
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.handleSession(channel, channelReqs)
			}()
		case "direct-tcpip":
			var payload struct {
				DestAddr   string
				DestPort   uint32
				OriginAddr string
				OriginPort uint32
			}
			if err := ssh.Unmarshal(newChan.ExtraData(), &payload); err != nil {
				newChan.Reject(ssh.ConnectionFailed, "bad payload")
				continue
			}
			// Диал до accept: при ошибке канал отклоняется, клиент видит
			// ошибку уже в ssh.Client.Dial.
			remote, err := net.Dial("tcp", net.JoinHostPort(payload.DestAddr, strconv.Itoa(int(payload.DestPort))))
			if err != nil {
				newChan.Reject(ssh.ConnectionFailed, err.Error())
				continue
			}
			channel, channelReqs, err := newChan.Accept()
			if err != nil {
				remote.Close()
				continue
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.handleDirectTCPIP(channel, channelReqs, remote)
			}()
		default:
			newChan.Reject(ssh.UnknownChannelType, "unsupported channel type")
		}
	}
}

func (s *testSSHServer) handleSession(channel ssh.Channel, reqs <-chan *ssh.Request) {
	defer channel.Close()
	var env []string
	pty := false
	for req := range reqs {
		switch req.Type {
		case "env":
			var payload struct{ Name, Value string }
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				req.Reply(false, nil)
				continue
			}
			if s.rejectEnv {
				req.Reply(false, nil)
				continue
			}
			env = append(env, payload.Name+"="+payload.Value)
			req.Reply(true, nil)
		case "pty-req":
			// PTY (§4.3): fake-сервер принимает запрос и запоминает размеры
			// терминала; вывод при PTY объединён, как у настоящего терминала.
			// Форма payload — ptyRequestMsg x/crypto/ssh (term, cols, rows,
			// width/height в пикселях, modes строкой).
			var payload struct {
				Term     string
				Columns  uint32
				Rows     uint32
				Width    uint32
				Height   uint32
				Modelist string
			}
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				req.Reply(false, nil)
				continue
			}
			s.ptyMu.Lock()
			s.lastPTY = testSSHServerPTY{term: payload.Term, cols: int(payload.Columns), rows: int(payload.Rows), accepted: true}
			s.ptyMu.Unlock()
			pty = true
			req.Reply(true, nil)
		case "exec":
			var payload struct{ Command string }
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				req.Reply(false, nil)
				continue
			}
			req.Reply(true, nil)
			s.runExec(channel, reqs, payload.Command, env, pty)
			return
		case "subsystem":
			var payload struct{ Subsystem string }
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil || payload.Subsystem != "sftp" || s.skipSFTP {
				req.Reply(false, nil)
				continue
			}
			req.Reply(true, nil)
			go ssh.DiscardRequests(reqs)
			server, err := sftp.NewServer(channel)
			if err != nil {
				return
			}
			_ = server.Serve()
			return
		default:
			req.Reply(false, nil)
		}
	}
}

func (s *testSSHServer) runExec(channel ssh.Channel, reqs <-chan *ssh.Request, command string, env []string, pty bool) {
	cmd := exec.Command("sh", "-c", command)
	// Наши переменные идут первыми: getenv возвращает первое вхождение.
	cmd.Env = append(append([]string{}, env...), os.Environ()...)
	cmd.Stdout = channel
	if pty {
		// Терминал объединяет потоки: stderr уходит в тот же канал.
		cmd.Stderr = channel
	} else {
		cmd.Stderr = channel.Stderr()
	}
	// Не ждать вечно наследников, удерживающих пайпы вывода.
	cmd.WaitDelay = 500 * time.Millisecond
	if err := cmd.Start(); err != nil {
		channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{255}))
		return
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	// Закрытие канала клиентом (отмена/таймаут сессии) завершает команду:
	// reqs закрывается вместе с каналом — как в реальном SSH-сервере.
	go func() {
		for range reqs {
		}
		if cmd.Process != nil {
			cmd.Process.Kill()
		}
	}()
	err := <-done
	status := 0
	switch {
	case err == nil:
	case errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil:
		status = cmd.ProcessState.ExitCode()
	default:
		if exitErr, ok := err.(*exec.ExitError); ok {
			status = exitErr.ExitCode()
		} else {
			status = 255
		}
	}
	channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(status)}))
}

func (s *testSSHServer) handleDirectTCPIP(channel ssh.Channel, reqs <-chan *ssh.Request, remote net.Conn) {
	go ssh.DiscardRequests(reqs)
	defer channel.Close()
	defer remote.Close()
	done := make(chan struct{}, 2)
	go func() {
		io.Copy(remote, channel)
		remote.Close()
		done <- struct{}{}
	}()
	go func() {
		io.Copy(channel, remote)
		channel.Close()
		done <- struct{}{}
	}()
	<-done
	<-done
}

// startEchoServer — локальный echo-сервер для проверки port forwarding.
func startEchoServer(t *testing.T) (host string, port int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				io.Copy(conn, conn)
			}()
		}
	}()
	addr := listener.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}
