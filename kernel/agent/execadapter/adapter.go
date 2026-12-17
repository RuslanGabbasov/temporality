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
	OperationExecPTY          = "shell.exec.pty"
	OperationFilesRead        = "files.read"
	OperationFilesWrite       = "files.write"
	OperationFilesList        = "files.list"
	OperationProcessTerminate = "process.terminate"
	OperationArtifactTransfer = "artifact.transfer"
	OperationPortsForward     = "ports.forward"
)

// Имена возможностей поверх словаря операций (§4.6 capability negotiation):
// не всё выражается операцией — PTY и семантика оболочки заявляются отдельно.
const (
	// CapabilityPTY — исполнение с псевдотерминалом (§4.3): поддерживается
	// SSH-адаптером, но включается только при явном разрешении мандата
	// (операция shell.exec.pty).
	CapabilityPTY = "pty"
	// CapabilityPowerShell — команды исполняются PowerShell, а не sh (§4.4).
	CapabilityPowerShell = "powershell"
)

// Семантики оболочки (§4.4 «единый контракт не должен создавать иллюзию
// идентичности оболочек»): отражаются в EnvironmentInfo и возможностях.
const (
	ShellSemanticsPOSIX      = "sh"
	ShellSemanticsPowerShell = "powershell"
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
	// AllowedHosts/AllowedPorts/DeniedHosts — egress-политика (§11.3),
	// перепроверяемая адаптером независимо от слоя ядра:
	//   - AllowedHosts: домены ("db.internal", "*.example.com" — поддомены, но не
	//     сам домен), IP, CIDR, "*"; при restricted ПУСТОЙ список = deny-all
	//     («restricted = ограниченный доступ» задаётся явным перечнем);
	//   - AllowedPorts: порты назначения; пусто — любой порт разрешённого хоста;
	//   - DeniedHosts: всегда запрещённые хосты/сети — побеждают даже при full.
	AllowedHosts []string
	AllowedPorts []int
	DeniedHosts  []string
}

// EnvironmentInfo — сведения о целевой среде (§4.5 inspect_environment).
type EnvironmentInfo struct {
	OS       string
	User     string
	Hostname string
	Home     string
	// ShellSemantics — семантика команд (§4.4): "sh" | "powershell".
	// Единый контракт не притворяется, что оболочки идентичны.
	ShellSemantics string
}

// FileInfo — метаданные файла на целевой стороне (§10.2).
type FileInfo struct {
	Name    string
	Size    int64
	IsDir   bool
	ModTime time.Time
}

// PTYRequest — запрос исполнения с псевдотерминалом (§4.3). PTY включается
// только при явном разрешении мандата (операция shell.exec.pty): обычный
// shell.exec не даёт права на PTY (fail-closed, см. CheckPTYOperation).
type PTYRequest struct {
	// Term — тип терминала (TERM); пусто → "xterm".
	Term string
	// Cols/Rows — размеры терминала; 0 → 80×24.
	Cols int
	Rows int
}

const (
	defaultPTYTerm      = "xterm"
	defaultPTYCols      = 80
	defaultPTYRows      = 24
	maxPTYDimensionSize = 1000
)

func (p *PTYRequest) term() string {
	if p == nil || strings.TrimSpace(p.Term) == "" {
		return defaultPTYTerm
	}
	return strings.TrimSpace(p.Term)
}

func (p *PTYRequest) cols() int {
	if p == nil || p.Cols <= 0 {
		return defaultPTYCols
	}
	return p.Cols
}

func (p *PTYRequest) rows() int {
	if p == nil || p.Rows <= 0 {
		return defaultPTYRows
	}
	return p.Rows
}

// Size — фактические размеры терминала с учётом значений по умолчанию
// (0 → 80×24).
func (p *PTYRequest) Size() (cols, rows int) { return p.cols(), p.rows() }

// validate — размеры терминала обязаны быть осмысленными: неверные значения
// — ошибка формы, а не молчаливое подставление.
func (p *PTYRequest) validate() error {
	if p == nil {
		return nil
	}
	for name, value := range map[string]int{"terminal_cols": p.Cols, "terminal_rows": p.Rows} {
		if value < 0 || value > maxPTYDimensionSize {
			return fmt.Errorf("%s must be between 0 and %d", name, maxPTYDimensionSize)
		}
	}
	if strings.ContainsAny(p.term(), "\x00\r\n") {
		return errors.New("pty terminal type is not a valid string")
	}
	return nil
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
	// PTY — исполнение с псевдотерминалом (§4.3): nil — обычное исполнение.
	// Непустое значение требует операции shell.exec.pty в PolicyView и
	// объединяет stdout/stderr в один поток (PTY не разделяет потоки).
	PTY *PTYRequest
}

// ExecResult — результат исполнения. Ненулевой ExitCode не является ошибкой
// Go-вызова — см. ExitCode; Truncated означает отсечение вывода по лимиту.
type ExecResult struct {
	Stdout    string
	Stderr    string
	ExitCode  int
	Truncated bool
	// PTY — исполнение шло с псевдотерминалом (§4.3): вывод объединён в
	// Stdout, разделение потоков недоступно.
	PTY bool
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

// FileStater — опциональная возможность метаданных файла без чтения
// содержимого (§6.2): размер и факт существования нужны событиям file.*,
// чтобы честно различать создание и изменение и не читать файл целиком
// ради хеша. Адаптеры без этого интерфейса честно не несут этих метаданных.
type FileStater interface {
	StatFile(ctx context.Context, policy PolicyView, path string) (FileInfo, error)
}

// CheckPTYOperation — проверка PTY-исполнения (§4.3, §4.6): PTY — отдельное
// разрешение shell.exec.pty в мандате; обычный shell.exec его не покрывает.
// Без явного разрешения — отказ (fail-closed) с понятной причиной.
func CheckPTYOperation(policy PolicyView, targetPath string) error {
	if err := CheckOperation(policy, OperationExecPTY, targetPath); err != nil {
		if containsString(policy.AllowedOperations, OperationExec) {
			return &PolicyError{Operation: OperationExecPTY, Path: targetPath,
				Reason: "pty execution requires the explicit shell.exec.pty permission (§4.3): plain shell.exec does not cover it"}
		}
		return err
	}
	return nil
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

// CheckNetworkEgress — перепроверка egress-политики сетевой операции к host:port
// на уровне адаптера (§11.3, Mandate ⊆ PolicyView): базовая проверка
// network_access + allowlist/denylist хостов и портов. Fail-closed:
//
//   - none (или пусто) — отказ (сетевой доступ — отдельная возможность, §11.1);
//   - restricted — только явно перечисленные хосты; ПУСТОЙ AllowedHosts =
//     отказ всему (deny-all); пустой AllowedPorts = любой порт разрешённого
//     хоста; wildcard "*.example.com" покрывает поддомены, но не сам домен;
//   - full — любой хост/порт, КРОМЕ DeniedHosts;
//   - DeniedHosts побеждает всегда («запрет чувствительных сетей»).
func CheckNetworkEgress(policy PolicyView, operation, host string, port int) error {
	if err := networkGranted(policy, operation); err != nil {
		return err
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	for _, pattern := range policy.DeniedHosts {
		if egressHostMatches(pattern, host) {
			return &PolicyError{Operation: operation,
				Reason: fmt.Sprintf("host %q is denied by the policy (denied_hosts, §11.3)", host)}
		}
	}
	if policy.NetworkAccess == NetworkAccessFull {
		return nil
	}
	if len(policy.AllowedHosts) == 0 {
		return &PolicyError{Operation: operation,
			Reason: `restricted network access with empty allowed_hosts grants nothing (§11.3): list the permitted hosts`}
	}
	matched := false
	for _, pattern := range policy.AllowedHosts {
		if egressHostMatches(pattern, host) {
			matched = true
			break
		}
	}
	if !matched {
		return &PolicyError{Operation: operation,
			Reason: fmt.Sprintf("host %q is outside allowed_hosts (restricted, §11.3)", host)}
	}
	if len(policy.AllowedPorts) == 0 {
		return nil // порт не ограничен: allowed_ports — необязательное уточнение
	}
	if port <= 0 {
		return &PolicyError{Operation: operation,
			Reason: "allowed_ports is set (§11.3): the destination port must be listed there"}
	}
	for _, allowed := range policy.AllowedPorts {
		if allowed == port {
			return nil
		}
	}
	return &PolicyError{Operation: operation,
		Reason: fmt.Sprintf("port %d is outside allowed_ports (restricted, §11.3)", port)}
}

// egressHostMatches — покрытие хоста паттерном egress-списка (§11.3): "*" —
// любой; "*.example.com" — поддомены (не сам example.com); CIDR — вхождение IP;
// иначе точное совпадение (регистронезависимое).
func egressHostMatches(pattern, host string) bool {
	pattern = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(pattern, ".")))
	host = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(host, ".")))
	if pattern == "" || host == "" {
		return false
	}
	if pattern == "*" {
		return true
	}
	if suffix, ok := strings.CutPrefix(pattern, "*."); ok {
		return strings.HasSuffix(host, "."+suffix) && len(host) > len(suffix)+1
	}
	if strings.Contains(pattern, "/") {
		_, cidr, err := net.ParseCIDR(pattern)
		if err != nil {
			return false
		}
		ip := net.ParseIP(host)
		return ip != nil && cidr.Contains(ip)
	}
	if ip := net.ParseIP(pattern); ip != nil {
		other := net.ParseIP(host)
		return other != nil && ip.Equal(other)
	}
	return pattern == host
}
