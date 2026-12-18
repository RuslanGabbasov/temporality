package execadapter

// Проба host key SSH-сервера (docs/unified-execution-enviroment.md §15.1):
// пиннинг ключа обязателен, но значение отпечатка нужно откуда-то получить.
// Проба делает только рукопожатие и обрывает его сразу после получения
// ключа — аутентификация не выполняется, учётные данные не передаются,
// соединение не устанавливается.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"golang.org/x/crypto/ssh"
)

// ProbeHostKey возвращает отпечаток host key SSH-сервера в формате пиннинга
// ("SHA256:..."). Ошибка — сервер недоступен или не ответил ключом.
func ProbeHostKey(ctx context.Context, host string, port int) (string, error) {
	if host == "" {
		return "", errors.New("host is required")
	}
	if port <= 0 {
		port = 22
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", fmt.Errorf("ssh host key probe: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	}

	var fingerprint string
	config := &ssh.ClientConfig{
		User: "host-key-probe",
		// Ключ захватывается и рукопожатие немедленно обрывается: проба не
		// аутентифицируется и не открывает сессию.
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			fingerprint = ssh.FingerprintSHA256(key)
			return errors.New("host key captured")
		},
	}
	// NewClientConn вернёт нашу ошибку после захвата ключа — это ожидаемо.
	_, _, _, _ = ssh.NewClientConn(conn, addr, config)
	if fingerprint == "" {
		return "", errors.New("ssh host key probe: server did not present a host key")
	}
	return fingerprint, nil
}
