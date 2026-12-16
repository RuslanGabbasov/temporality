// Package execadapter реализует контракт адаптеров подключения (§4.5),
// SSH-адаптер (§4.3) и границу Credential Broker (§9.2) Unified Execution
// Environment (docs/unified-execution-enviroment.md).
//
// Принципы пакета:
//   - каждая операция перепроверяет ограничения PolicyView (контекст Mandate)
//     до выполнения и работает по fail-closed: нет явного разрешения — отказ;
//   - адаптер не расширяет полномочия (§4.5): политика только сужается;
//   - секреты подключения живут только в транзитных значениях Credential для
//     Connect и не попадают в структуры, доступные агенту (§9.1).
package execadapter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
	"strings"
	"time"
)

// Имена операций (§4.6 capability negotiation, §6.2 allowed_operations).
// Единый словарь используется и в PolicyView, и в списке возможностей адаптера.
const (
	OperationExec             = "shell.exec"
	OperationFilesRead        = "files.read"
	OperationFilesWrite       = "files.write"
	OperationFilesList        = "files.list"
	OperationProcessTerminate = "process.terminate"
	OperationArtifactTransfer = "artifact.transfer"
	OperationPortsForward     = "ports.forward"
)

// Значения PolicyView.NetworkAccess (§11.3 egress policy).
const (
	NetworkAccessNone       = "none"
	NetworkAccessRestricted = "restricted"
	NetworkAccessFull       = "full"
)

// ErrDenied — базовая ошибка отказа по политике (fail-closed). Типизированные
// отказы PolicyError распознаются через errors.Is(err, ErrDenied).
var ErrDenied = errors.New("operation denied by policy")

// ErrNotConnected — операция до Connect или после Disconnect.
var ErrNotConnected = errors.New("adapter is not connected")

// PolicyView — ограничения мандата, которые адаптер обязан перепроверять до
// каждой операции (§4.5). Адаптер не расширяет полномочия: разрешено только
// явно перечисленное, всё остальное — отказ.
type PolicyView struct {
	// AllowedOperations — перечень разрешённых операций (shell.exec и т.д.).
	// Пустой перечень запрещает ВСЕ операции (fail-closed).
	AllowedOperations []string
	// AllowedPaths — границы путей для файловых операций. Путь покрывается
	// с границей сегмента: /projects/demo покрывает /projects/demo/src,
	// но не /projects/demo2. Пустой перечень означает, что не разрешён ни
	// один путь: операция с непустым путём получает отказ (fail-closed).
	AllowedPaths []string
	// DeniedPaths — всегда запрещённые пути (например, .env), поверх AllowedPaths.
	DeniedPaths []string
	// NetworkAccess — "none" | "restricted" | "full"; сетевые операции
	// (ports.forward) требуют значения restricted или full (§11.3).
	NetworkAccess string
}

// EnvironmentInfo — сведения о целевой среде (§4.5 inspect_environment).
type EnvironmentInfo struct {
	OS       string
	User     string
	Hostname string
	Home     string
}

// FileInfo — метаданные файла на целевой стороне (§10.2).
type FileInfo struct {
	Name    string
	Size    int64
	IsDir   bool
	ModTime time.Time
}

// ExecRequest — запрос командного исполнения.
type ExecRequest struct {
	Command string
	// Cwd — рабочий каталог; адаптер гарантирует попадание в него через
	// cd-обёртку с shell-quoting, но не изолирует команду от остальной среды.
	Cwd string
	// Env — переменные окружения. Сервер может отвергать их (например, sshd
	// с AcceptEnv) — это не ошибка исполнения, но журналируется адаптером.
	Env map[string]string
	// Timeout ограничивает время исполнения; по истечении сессия завершается.
	Timeout time.Duration
}

// ExecResult — результат исполнения. Ненулевой ExitCode не является ошибкой
// Go-вызова — см. ExitCode; Truncated означает отсечение вывода по лимиту.
type ExecResult struct {
	Stdout    string
	Stderr    string
	ExitCode  int
	Truncated bool
}

// ForwardRequest — запрос port forwarding (§11.2). LocalPort — консультативное
// поле для аудита/локального слушателя: адаптер открывает туннель к
// RemoteHost:RemotePort, привязка локального порта — зона вызывающей стороны.
type ForwardRequest struct {
	LocalPort  int
	RemoteHost string
	RemotePort int
	Purpose    string
}

// WorkspaceInfo — рабочая область внутри Execution Target (§2.2).
type WorkspaceInfo struct {
	ID   string
	Name string
	Path string
	// Type — repository | directory | project | native.
	Type string
}

// Adapter — общий контракт адаптеров подключения (§4.5). Реализации обязаны
// перепроверять PolicyView до каждой операции и не расширять полномочия.
// Опциональные возможности (forward_port) выносятся в отдельные интерфейсы.
type Adapter interface {
	Connect(ctx context.Context) error
	Disconnect(ctx context.Context) error
	HealthCheck(ctx context.Context) error
	GetCapabilities(ctx context.Context) ([]string, error)
	InspectEnvironment(ctx context.Context) (EnvironmentInfo, error)
	ListWorkspaces(ctx context.Context) ([]WorkspaceInfo, error)
	Exec(ctx context.Context, policy PolicyView, req ExecRequest) (ExecResult, error)
	ReadFile(ctx context.Context, policy PolicyView, path string) ([]byte, error)
	WriteFile(ctx context.Context, policy PolicyView, path string, data []byte) error
	ListFiles(ctx context.Context, policy PolicyView, path string) ([]FileInfo, error)
	TerminateProcess(ctx context.Context, policy PolicyView, pid int) error
	TransferArtifact(ctx context.Context, policy PolicyView, local io.Reader, remotePath string) error
}

// PortForwarder — опциональная возможность forward_port (§4.5, §11.2).
// Поддерживается только адаптерами, которым это разрешено, и требует явной
// операции ports.forward + NetworkAccess != none в PolicyView.
type PortForwarder interface {
	// ForwardPort устанавливает туннель к RemoteHost:RemotePort и возвращает
	// соединение поверх него.
	ForwardPort(ctx context.Context, policy PolicyView, req ForwardRequest) (net.Conn, error)
}

// StreamExecutor — опциональная возможность потокового вывода долгих операций
// (§8.4): чанки вывода уходят в sink по мере появления, отмена — через ctx
// (завершение сессии адаптера). Sink вызывается конкурентно из потоков stdout
// и stderr и обязан быть потокобезопасным; потоки в sink не разводятся
// (порядок прибытия), разделение stdout/stderr остаётся в итоговом
// ExecResult. Адаптеры без этого интерфейса продолжают работать через Exec.
type StreamExecutor interface {
	StreamExec(ctx context.Context, policy PolicyView, req ExecRequest, sink func(chunk string)) (ExecResult, error)
}

// PolicyError — типизированный отказ по политике (fail-closed).
type PolicyError struct {
	Operation string
	Path      string
	Reason    string
}

func (e *PolicyError) Error() string {
	msg := "execadapter: policy denied"
	if e.Operation != "" {
		msg += " " + e.Operation
	}
	if e.Path != "" {
		msg += " on path " + e.Path
	}
	return msg + ": " + e.Reason
}

// Unwrap позволяет errors.Is(err, ErrDenied).
func (e *PolicyError) Unwrap() error { return ErrDenied }

// CheckOperation — общая проверка операции по PolicyView до выполнения
// (§4.5, §8.2). Fail-closed:
//   - операция вне AllowedOperations (или пустая) — отказ;
//   - путь с сегментом ".." или NUL — отказ (обход границы, «шелл-инъекция» пути);
//   - путь внутри DeniedPaths — отказ;
//   - непустой путь вне AllowedPaths — отказ, включая пустой AllowedPaths.
//
// Пустой path означает операцию без привязки к пути (например, exec) и
// проверяется только по перечню операций.
func CheckOperation(policy PolicyView, operation, targetPath string) error {
	if operation == "" {
		return &PolicyError{Reason: "empty operation name"}
	}
	if !containsString(policy.AllowedOperations, operation) {
		return &PolicyError{Operation: operation, Path: targetPath,
			Reason: "operation is not allowed by the policy: " + operation}
	}
	if targetPath == "" {
		return nil
	}
	normalized, err := normalizePath(targetPath)
	if err != nil {
		return &PolicyError{Operation: operation, Path: targetPath, Reason: err.Error()}
	}
	for _, denied := range policy.DeniedPaths {
		if clean, err := normalizePath(denied); err == nil && pathWithin(normalized, clean) {
			return &PolicyError{Operation: operation, Path: targetPath,
				Reason: "path is denied by the policy: " + targetPath}
		}
	}
	for _, allowed := range policy.AllowedPaths {
		if clean, err := normalizePath(allowed); err == nil && pathWithin(normalized, clean) {
			return nil
		}
	}
	return &PolicyError{Operation: operation, Path: targetPath,
		Reason: "path is outside allowed_paths: " + targetPath}
}

// normalizePath приводит удалённый путь к каноничному виду и отвергает обходы
// границы. Сегмент ".." отвергается целиком, а не «вычищается»: удалённая
// сторона разрешает .. сама, поэтому путь с таким сегментом не может считаться
// находящимся внутри разрешённой области.
func normalizePath(targetPath string) (string, error) {
	if targetPath == "" {
		return "", errors.New("empty path")
	}
	if strings.ContainsRune(targetPath, 0) {
		return "", errors.New("path contains NUL byte")
	}
	for _, segment := range strings.Split(targetPath, "/") {
		if segment == ".." {
			return "", errors.New("path contains '..' segment")
		}
	}
	return path.Clean(targetPath), nil
}

// pathWithin — путь внутри разрешённой области: префикс с границей сегмента
// (/projects/demo покрывает /projects/demo/src, но не /projects/demo2) —
// та же семантика, что в workspace/mandatecheck_test.go. Оба пути ожидается
// нормализованными (без завершающего "/", кроме корня).
func pathWithin(targetPath, prefix string) bool {
	if targetPath == "" || prefix == "" {
		return false
	}
	if targetPath == prefix {
		return true
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return strings.HasPrefix(targetPath, prefix)
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// networkGranted — проверка сетевой политики для порт-форвардинга (§11.3):
// только явные restricted/full, любое другое значение — отказ.
func networkGranted(policy PolicyView, operation string) error {
	switch policy.NetworkAccess {
	case NetworkAccessRestricted, NetworkAccessFull:
		return nil
	case NetworkAccessNone:
		return &PolicyError{Operation: operation, Reason: "network access is denied (none)"}
	default:
		return &PolicyError{Operation: operation,
			Reason: fmt.Sprintf("network access is not granted (NetworkAccess=%q)", policy.NetworkAccess)}
	}
}
