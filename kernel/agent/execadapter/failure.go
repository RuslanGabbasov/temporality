package execadapter

// Классификация сбоев соединения адаптера (docs/uee-execution-control-fixes.md
// §10.1): транспортные ошибки — основание для управляемого переподключения
// сессии (и НИКОГДА — для автоматического повтора команды, которая могла быть
// выполнена до разрыва).

import (
	"errors"
	"io"
	"net"
	"strings"
	"syscall"
)

// IsTransportFailure — относится ли ошибка к разрыву/недоступности соединения
// (а не к отказу политики или завершению команды). Ошибки политики
// (ErrDenied) и бизнес-отказы сюда не попадают: повтор соединения их не
// лечит.
func IsTransportFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNotConnected) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.ErrClosedPipe) {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ETIMEDOUT) ||
		errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) {
		return true
	}
	// net.Error покрывает таймауты и «connection reset» поверх TLS-обёрток.
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	// Обёртки golang.org/x/crypto/ssh и sftp не всегда сохраняют причину —
	// последний рубеж: текстовые маркеры транспорта (без «denied»).
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "denied") || strings.Contains(message, "policy") {
		return false
	}
	for _, marker := range []string{
		"connection", "broken pipe", "reset by peer", "unexpected eof",
		"session upload failed", "use of closed", "handshake",
	} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}
