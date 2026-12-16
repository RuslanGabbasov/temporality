package main

// Windows Adapter (docs/unified-execution-enviroment.md §4.4) поверх Desktop
// Connector (§4.2): рабочая станция на Windows исполняет команды PowerShell
// через существующий путь «tool request → узел» (desktop_localexec.go /
// desktop_execution.go). Единый контракт НЕ притворяется, что оболочки
// идентичны (§4.4):
//
//   - команды агента исполняются как PowerShell-скрипт
//     (powershell -NoProfile -NonInteractive -Command), sh-синтаксис молча не
//     интерпретируется и не «переводится»: ш-стильные конструкции детектируются
//     и фиксируются в выводе, а семантика исполнения — всегда PowerShell;
//   - get_capabilities/inspect_environment честно сообщают shell_semantics:
//     "powershell", os: "windows"; PTY, process.terminate и ports.forward
//     не заявляются и отклоняются с понятной ошибкой (§4.6);
//   - пути Windows нормализуются (§10.3): принимаются оба разделителя
//     ("/" и "\"), сравнение с границами мандата и политики регистронезависимо
//     (case-insensitive FS), ".." и UNC-пути отвергаются.
//
// Мандаты и Credential Broker — без изменений (единый контур, §9): операция
// авторизуется тем же authorizeTargetOperation, что и остальные пути; мост
// tool request НЕ авторизует повторно — иначе привязка мандата к Target (§5.4)
// терялась бы в пользу служебного идентификатора узла («ws-<node>»). Узел
// исполняет запрос из очереди под собственной политикой (deny-by-default).

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/agent/execadapter"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// execWindowsRuntime — поверхность очереди tool request для Windows-адаптера
// (подмножество desktopRuntimeStore, desktop_nodes.go): узел и его очередь.
// *workspace.Store реализует контракт; тестовые фейки — тоже.
type execWindowsRuntime interface {
	GetExecutionNode(ctx context.Context, id string) (workspace.DesktopExecutionNode, error)
	InsertToolRequest(ctx context.Context, req workspace.DesktopToolRequest) (bool, error)
	GetToolRequest(ctx context.Context, requestID string) (workspace.DesktopToolRequest, error)
	UpdateToolRequestStatus(ctx context.Context, requestID, status string,
		finishedAt *time.Time, result *workspace.DesktopToolResult) (bool, error)
}

// execWindowsIsTarget — среда, обслуживаемая Windows-адаптером (§4.4).
func execWindowsIsTarget(target workspace.ExecutionTarget) bool {
	return target.Adapter == workspace.AdapterWindows
}

// execWindowsCapabilities — возможности Windows-адаптера (§4.6). PTY, Git,
// Docker, process.terminate и ports.forward не заявляются: агент не должен
// предполагать неподдерживаемые операции. "powershell" — отдельная
// возможность (PowerShell execution, §4.6): это не sh.
func execWindowsCapabilities() []string {
	return []string{
		execadapter.OperationExec,
		execadapter.OperationFilesRead,
		execadapter.OperationFilesWrite,
		execadapter.OperationFilesList,
		execadapter.OperationArtifactTransfer,
		execadapter.CapabilityPowerShell,
	}
}

// execWindowsInspectEnvironment — сведения о среде Windows (§4.5
// inspect_environment): семантика оболочки и ОС называются честно (§4.4).
func (x *executionRemote) execWindowsInspectEnvironment(ctx context.Context, target workspace.ExecutionTarget) execadapter.EnvironmentInfo {
	info := execadapter.EnvironmentInfo{
		OS:             "windows",
		ShellSemantics: execadapter.ShellSemanticsPowerShell,
	}
	if runtime, ok := x.store.(execWindowsRuntime); ok && target.NodeID != "" {
		if node, err := runtime.GetExecutionNode(ctx, target.NodeID); err == nil {
			info.Hostname = node.ID
			info.User = node.Owner
		}
	}
	return info
}

// ---------------------------------------------------------------------------
// Пути Windows (§10.3): разделители, регистр, границы областей
// ---------------------------------------------------------------------------

// execWindowsPathForm — каноничная форма пути Windows (§10.3): абсолютный
// путь диска (C:\...), разделители "\", буква диска в верхнем регистре,
// без "." и завершающего "\" (кроме корня). Принимаются оба разделителя.
// ".." отвергается целиком (обход границы), UNC-пути — тоже: область путей
// воркспейса не описывает сетевые корни.
func execWindowsPathForm(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", errors.New("empty path")
	}
	if strings.ContainsRune(p, 0) {
		return "", errors.New("path contains NUL byte")
	}
	if strings.ContainsAny(p, "\r\n") {
		return "", errors.New("path contains line break")
	}
	if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") {
		return "", errors.New(`UNC paths are not supported by the windows adapter: use a drive path like "C:\work\repo"`)
	}
	p = strings.ReplaceAll(p, "/", `\`)
	if len(p) < 3 || p[1] != ':' || !execWindowsIsDriveLetter(p[0]) || p[2] != '\\' {
		return "", errors.New(`path must be an absolute drive path like "C:\work\repo"`)
	}
	drive := strings.ToUpper(p[:2])
	rest := strings.TrimLeft(p[2:], `\`)
	parts := make([]string, 0, 8)
	for _, segment := range strings.Split(rest, `\`) {
		switch segment {
		case "", ".":
			continue
		case "..":
			return "", errors.New("path contains '..' segment")
		default:
			parts = append(parts, segment)
		}
	}
	if len(parts) == 0 {
		return drive + `\`, nil
	}
	return drive + `\` + strings.Join(parts, `\`), nil
}

func execWindowsIsDriveLetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// execWindowsPathFold — свёртка пути для сравнений (§10.3): регистр — к
// нижнему (case-insensitive FS), разделители — к "/". Невалидный путь свёртывается
// как есть: совпасть с каноничной областью он не может (fail-closed).
func execWindowsPathFold(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	if canonical, err := execWindowsPathForm(p); err == nil {
		p = canonical
	}
	p = strings.ToLower(strings.ReplaceAll(p, `\`, "/"))
	return strings.TrimRight(p, "/")
}

// execWindowsFoldPathList — свёрнутые пути перечня (границы мандата/политики).
func execWindowsFoldPathList(list []string) []string {
	out := make([]string, 0, len(list))
	for _, item := range list {
		if folded := execWindowsPathFold(item); folded != "" {
			out = append(out, folded)
		}
	}
	return out
}

// execWindowsPathWithin — путь внутри разрешённой области (граница сегмента):
// C:\Work\App покрывает C:\work\app\src, но не C:\Work\App2. Оба пути
// предполагаются свёрнутыми (execWindowsPathFold).
func execWindowsPathWithin(target, prefix string) bool {
	if target == "" || prefix == "" {
		return false
	}
	if target == prefix {
		return true
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return strings.HasPrefix(target, prefix)
}

// execWindowsCheckOperation — проверка операции Windows-среды до выполнения
// (§4.5, §8.2): как execadapter.CheckOperation (fail-closed), но с семантикой
// путей Windows (§10.3) — оба разделителя и регистр не различаются.
func execWindowsCheckOperation(policy execadapter.PolicyView, operation, targetPath string) error {
	// Перечень операций — общий (та же fail-closed проверка, без путей).
	if err := execadapter.CheckOperation(policy, operation, ""); err != nil {
		return err
	}
	if targetPath == "" {
		return nil
	}
	canonical, err := execWindowsPathForm(targetPath)
	if err != nil {
		return &execadapter.PolicyError{Operation: operation, Path: targetPath, Reason: err.Error()}
	}
	folded := execWindowsPathFold(canonical)
	for _, denied := range policy.DeniedPaths {
		if execWindowsPathWithin(folded, execWindowsPathFold(denied)) {
			return &execadapter.PolicyError{Operation: operation, Path: targetPath,
				Reason: "path is denied by the policy: " + targetPath}
		}
	}
	for _, allowed := range policy.AllowedPaths {
		if execWindowsPathWithin(folded, execWindowsPathFold(allowed)) {
			return nil
		}
	}
	return &execadapter.PolicyError{Operation: operation, Path: targetPath,
		Reason: "path is outside allowed_paths: " + targetPath}
}

// ---------------------------------------------------------------------------
// Мандаты с путями Windows (§10.3): свёртка обеих сторон сверки
// ---------------------------------------------------------------------------

// execWindowsMandateViewOf — вид мандатов для Windows-сред: пути
// allowed_paths/denied_paths свёрнуты той же функцией, что и путь операции
// (§10.3). Сверка мандата (workspace.CheckMandate) сравнивает строки —
// нормализация обеих сторон делает её регистронезависимой и
// разделителенезависимой, не расширяя полномочия. nil — legacy-режим без
// поверхности мандатов остаётся без изменений.
func execWindowsMandateViewOf(store executionMandateStore) executionMandateStore {
	if store == nil {
		return nil
	}
	return execWindowsMandateView{inner: store}
}

type execWindowsMandateView struct{ inner executionMandateStore }

var _ executionMandateStore = execWindowsMandateView{}

func (w execWindowsMandateView) CreateMandate(ctx context.Context, m *workspace.Mandate) error {
	return w.inner.CreateMandate(ctx, m)
}

func (w execWindowsMandateView) GetMandate(ctx context.Context, id string) (workspace.Mandate, error) {
	mandate, err := w.inner.GetMandate(ctx, id)
	if err != nil {
		return mandate, err
	}
	return execWindowsFoldMandate(mandate), nil
}

func (w execWindowsMandateView) ListMandates(ctx context.Context, userID string, activeOnly bool) ([]workspace.Mandate, error) {
	mandates, err := w.inner.ListMandates(ctx, userID, activeOnly)
	if err != nil {
		return nil, err
	}
	out := make([]workspace.Mandate, 0, len(mandates))
	for _, mandate := range mandates {
		out = append(out, execWindowsFoldMandate(mandate))
	}
	return out, nil
}

// execWindowsFoldMandate — копия мандата со свёрнутыми путями ограничений.
// Карта лимитов копируется: хранимые значения не мутируются.
func execWindowsFoldMandate(mandate workspace.Mandate) workspace.Mandate {
	limits := make(map[string]any, len(mandate.Limits))
	for key, value := range mandate.Limits {
		limits[key] = value
	}
	for _, key := range []string{"allowed_paths", "denied_paths"} {
		if paths := executionStringList(limits[key]); len(paths) > 0 {
			folded := execWindowsFoldPathList(paths)
			list := make([]any, 0, len(folded))
			for _, item := range folded {
				list = append(list, item)
			}
			limits[key] = list
		}
	}
	mandate.Limits = limits
	return mandate
}

// ---------------------------------------------------------------------------
// Исполнение (tool request → узел)
// ---------------------------------------------------------------------------

// execWindowsRun — маршрутизация windows-среды (§4.4): команда исполняется
// узлом через PowerShell, файловые операции идут через tool request «files».
// Ограничения адаптера названы честно (§20.14): PTY, process.terminate и
// ports.forward не поддерживаются.
func (x *executionRemote) execWindowsRun(
	ctx context.Context,
	call agent.RemoteToolCall,
	form agent.ExecutionCall,
	target workspace.ExecutionTarget,
	mandateID string,
	opCtx execstream.OperationContext,
) (string, error) {
	denied := func(reason string) {
		emitExecutionEvent(ctx, nil, execstream.OperationDenied(x.now(), opCtx, reason, nil))
	}
	failed := func(reason string) {
		emitExecutionEvent(ctx, nil, execstream.OperationFailed(x.now(), opCtx, reason, nil))
	}
	switch call.ToolName {
	case agent.ExecutionToolExec:
		if form.PTY {
			// §4.6 capability negotiation: у моста Tool Request PTY нет.
			denied("pty is not supported by the windows adapter")
			return "", errors.New("pty is not supported by the windows adapter (§4.6): PowerShell over the desktop connector has no PTY; see execution.targets.capabilities")
		}
	case agent.ExecutionToolFilesRead, agent.ExecutionToolFilesWrite,
		agent.ExecutionToolFilesList, agent.ExecutionToolArtifactsTransfer:
	case agent.ExecutionToolProcessesTerm:
		denied("process.terminate is not supported by the windows adapter")
		return "", errors.New("process.terminate is not supported by the windows adapter (desktop-connector, §4.6)")
	case agent.ExecutionToolPortsForward:
		denied("port forwarding is not supported by the windows adapter")
		return "", errors.New("port forwarding is not supported by the windows adapter (desktop-connector, §4.6)")
	default:
		return "", fmt.Errorf("tool %s is not supported by the windows adapter", call.ToolName)
	}
	ws := workspace.ExecutionWorkspace{}
	if form.WorkspaceID != "" {
		loaded, err := x.store.GetExecutionWorkspace(ctx, form.WorkspaceID)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				denied("unknown execution workspace")
				return "", fmt.Errorf("unknown execution workspace %q", form.WorkspaceID)
			}
			failed("workspace lookup failed")
			return "", err
		}
		if loaded.TargetID != target.ID {
			denied("execution workspace belongs to another target")
			return "", errors.New("execution workspace belongs to another target")
		}
		if loaded.OwnerID != "" && loaded.OwnerID != call.UserID {
			denied("execution workspace belongs to another user")
			return "", errors.New("execution workspace belongs to another user")
		}
		ws = loaded
	}
	mandate, err := x.store.GetMandate(ctx, mandateID)
	if err != nil {
		denied("mandate is not available")
		return "", fmt.Errorf("mandate %q is not available", mandateID)
	}
	policy := executionPolicyView(mandate, ws)
	op, _ := agent.ExecutionToolOperation(call.ToolName)
	// Адаптерная политика перепроверяется до любой операции (§4.5, §8.2);
	// пути сверяются с семантикой Windows (§10.3).
	checkPath := form.Path
	if call.ToolName == agent.ExecutionToolExec {
		checkPath = form.Cwd
	}
	if err := execWindowsCheckOperation(policy, op, checkPath); err != nil {
		denied(err.Error())
		return "", err
	}
	// Каноничные пути Windows (§10.3) — в запросе к узлу и в ответах.
	if form.Path != "" {
		if form.Path, err = execWindowsPathForm(form.Path); err != nil {
			denied("bad windows path")
			return "", &execadapter.PolicyError{Operation: op, Path: form.Path, Reason: err.Error()}
		}
	}
	if form.Cwd != "" {
		if form.Cwd, err = execWindowsPathForm(form.Cwd); err != nil {
			denied("bad windows path")
			return "", &execadapter.PolicyError{Operation: op, Path: form.Cwd, Reason: err.Error()}
		}
	}
	toolID, args, err := execWindowsToolCall(call.ToolName, form)
	if err != nil {
		denied(err.Error())
		return "", err
	}
	emitExecutionEvent(ctx, nil, execstream.OperationStarted(x.now(), opCtx, nil))
	out, err := x.execWindowsBridge(ctx, call, form, target, mandateID, toolID, args, opCtx)
	if err != nil {
		failed(err.Error())
		return "", err
	}
	emitExecutionEvent(ctx, nil, execstream.OperationCompleted(x.now(), opCtx, nil))
	return out + executionHandleLine(mandateID), nil
}

// execWindowsToolCall — форма вызова → канонический tool_id узла («shell»,
// «files»; параллельный протокол не создаётся, §5.5). Команда оборачивается в
// явный вызов PowerShell (§4.4): семантика исполнения — PowerShell, а не sh.
func execWindowsToolCall(name string, form agent.ExecutionCall) (string, map[string]any, error) {
	switch name {
	case agent.ExecutionToolExec:
		args := map[string]any{"command": execWindowsPSCommand(form.Command)}
		if form.Cwd != "" {
			args["cwd"] = form.Cwd
		}
		return "shell", args, nil
	case agent.ExecutionToolFilesRead:
		return "files", map[string]any{"action": "read", "path": form.Path}, nil
	case agent.ExecutionToolFilesWrite, agent.ExecutionToolArtifactsTransfer:
		return "files", map[string]any{"action": "write", "path": form.Path, "content": form.Content}, nil
	case agent.ExecutionToolFilesList:
		return "files", map[string]any{"action": "list", "path": form.Path}, nil
	default:
		return "", nil, fmt.Errorf("tool %s is not supported by the windows adapter", name)
	}
}

// execWindowsPSCommand — командная строка для узла: PowerShell исполняет
// скрипт агента как PowerShell (§4.4). -NoProfile/-NonInteractive — без
// профилей и интерактивных запросов; экранирование — PowerShell-семантика
// (вложенная одинарная кавычка удваивается), sh-экранирование здесь не
// применяется и в командах агента не интерпретируется молча
// (см. execWindowsShellStyleNotes).
func execWindowsPSCommand(script string) string {
	return "powershell -NoProfile -NonInteractive -Command " + execWindowsPSSingleQuote(script)
}

// execWindowsPSSingleQuote — quoting PowerShell: '...' с удвоением вложенных
// кавычек (”).
func execWindowsPSSingleQuote(script string) string {
	return "'" + strings.ReplaceAll(script, "'", "''") + "'"
}

// execWindowsShellStyleNotes — ш-стильные конструкции в команде агента
// (§4.4): не интерпретируются и не «переводятся» в PowerShell молча —
// фиксируются в выводе как предупреждения. Команда исполняется как
// PowerShell-скрипт ровно в написанном виде.
func execWindowsShellStyleNotes(command string) []string {
	var notes []string
	if strings.Contains(command, "&&") || strings.Contains(command, "||") {
		notes = append(notes, "'&&'/'||' are sh-style: Windows PowerShell 5.1 does not support them (PowerShell 7+ does); use ';' or if ($?) {...} — the command runs with PowerShell semantics as written")
	}
	if strings.Contains(command, `'\''`) {
		notes = append(notes, `'\'' is sh-style quote escaping: PowerShell escapes single quotes by doubling them ('') — the command runs as written`)
	}
	return notes
}

// execWindowsExecText — ответ исполнения (§4.4): семантика оболочки и ОС
// фиксируются в выводе всегда; ш-стильные предупреждения — по факту детекта.
func execWindowsExecText(output string, notes []string) string {
	var b strings.Builder
	b.WriteString("shell_semantics: " + execadapter.ShellSemanticsPowerShell + "\n")
	b.WriteString("os: windows\n")
	for _, note := range notes {
		b.WriteString("note: " + note + "\n")
	}
	b.WriteString(output)
	return strings.TrimSpace(b.String())
}

// execWindowsBridge — вызов узла через существующий путь «tool request →
// узел» (та же очередь desktop_tool_request, что у desktop_localexec.go).
// Авторизация уже пройдена единым контуром (authorizeTargetOperation, §8.2):
// повторная авторизация моста привязана к служебному идентификатору
// workstation-цели («ws-<node>») и противоречила бы привязке мандата к Target
// (§5.4), поэтому здесь она не дублируется.
func (x *executionRemote) execWindowsBridge(
	ctx context.Context,
	call agent.RemoteToolCall,
	form agent.ExecutionCall,
	target workspace.ExecutionTarget,
	mandateID string,
	toolID string,
	args map[string]any,
	opCtx execstream.OperationContext,
) (string, error) {
	runtime, ok := x.store.(execWindowsRuntime)
	if !ok {
		return "", errors.New("windows execution runtime is not configured for this kernel")
	}
	node, err := runtime.GetExecutionNode(ctx, target.NodeID)
	if err != nil {
		return "", fmt.Errorf("windows execution node %q is not available", target.NodeID)
	}
	if node.RevokedAt != nil {
		return "", errors.New("windows execution node registration is revoked")
	}
	if node.Owner != "" && node.Owner != call.UserID {
		return "", errors.New("windows execution node belongs to another user")
	}
	// Платформа узла (§4.4): windows-среда требует Windows-узел; чужая ОС —
	// честный отказ, а не иллюзия идентичности сред.
	if os := strings.ToLower(strings.TrimSpace(node.OS)); os != "" && os != "windows" {
		return "", fmt.Errorf("execution node %s runs %s, not windows: the windows adapter (§4.4) needs a Windows workstation", node.ID, node.OS)
	}
	var workingDirectory *string
	if form.Cwd != "" {
		workingDirectory = &form.Cwd
	}
	hash, err := desktopExecComputeHash(toolID, localExecToolVersion, args, workingDirectory)
	if err != nil {
		return "", fmt.Errorf("windows tool arguments are not canonicalizable: %w", err)
	}
	now := x.now()
	requestID := desktopExecID("req-")
	if call.OperationID != "" {
		requestID = "req-" + desktopExecSafeID(call.OperationID)
	}
	timeout := form.Timeout
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	if timeout > 600*time.Second {
		timeout = 600 * time.Second
	}
	timeoutSeconds := int64(timeout / time.Second)
	workingDir := ""
	if workingDirectory != nil {
		workingDir = *workingDirectory
	}
	payload := desktopToolRequestPayload{
		desktopToolRequest: desktopToolRequest{
			RequestID:          requestID,
			AgentID:            call.AgentID,
			NodeID:             target.NodeID,
			ToolID:             toolID,
			ToolVersion:        localExecToolVersion,
			Arguments:          args,
			WorkingDir:         workingDir,
			RequestedResources: []string{},
			ExpectedEffects:    []string{},
			TimeoutSeconds:     &timeoutSeconds,
			PayloadHash:        hash,
			CreatedAt:          now,
		},
		OperationID: call.OperationID,
		Project:     call.Project,
		RunID:       call.RunID,
		MandateID:   mandateID,
	}
	rec := &desktopExecRequestRec{
		userID:    node.Owner,
		payload:   payload,
		status:    desktopExecStatusAuthorized,
		sessionID: desktopExecID("session-"),
		startedAt: now,
	}
	row, err := desktopExecReqRow(rec)
	if err != nil {
		return "", fmt.Errorf("windows tool request is not serializable: %w", err)
	}
	if _, err := runtime.InsertToolRequest(ctx, row); err != nil {
		return "", fmt.Errorf("windows tool request insert failed: %w", err)
	}
	deadline := now.Add(timeout)
	return x.execWindowsAwait(ctx, opCtx, runtime, requestID, deadline, toolID, args, form)
}

// execWindowsAwait — ожидание терминального статуса запроса узла: отмена
// ctx останавливает и запрос (как у моста runLocal), таймаут — честный отказ.
func (x *executionRemote) execWindowsAwait(
	ctx context.Context,
	opCtx execstream.OperationContext,
	runtime execWindowsRuntime,
	requestID string,
	deadline time.Time,
	toolID string,
	args map[string]any,
	form agent.ExecutionCall,
) (string, error) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		row, err := runtime.GetToolRequest(ctx, requestID)
		if err == nil && desktopExecIsTerminal(row.Status) {
			out, err := localExecNormalize(row)
			if err != nil {
				return "", err
			}
			return execWindowsResultText(out, toolID, args, form), nil
		}
		select {
		case <-ctx.Done():
			finished := x.now()
			_, _ = runtime.UpdateToolRequestStatus(context.Background(), requestID,
				desktopExecStatusCancelled, &finished, nil)
			emitExecutionEvent(context.Background(), nil, execstream.OperationCancelled(finished, opCtx,
				"cancelled", map[string]any{"request_id": requestID}))
			return "", fmt.Errorf("windows tool cancelled: %w", ctx.Err())
		case <-ticker.C:
			if x.now().After(deadline) {
				finished := x.now()
				_, _ = runtime.UpdateToolRequestStatus(context.Background(), requestID,
					desktopExecStatusFailed, &finished, nil)
				emitExecutionEvent(ctx, nil, execstream.OperationTimeout(finished, opCtx,
					"timeout", map[string]any{"request_id": requestID}))
				return "", errors.New("windows tool timed out on the execution node")
			}
		}
	}
}

// execWindowsResultText — результат узла в ответ инструмента (§4.4): для
// exec — метаданные PowerShell-семантики и ш-стильные предупреждения; для
// файловых операций — каноничный путь Windows (§10.3).
func execWindowsResultText(output, toolID string, args map[string]any, form agent.ExecutionCall) string {
	if toolID == "shell" {
		return execWindowsExecText(output, execWindowsShellStyleNotes(form.Command))
	}
	switch args["action"] {
	case "read":
		// Содержимое файла — как есть, без подмешивания метаданных.
		return strings.TrimSpace(output)
	case "write":
		return fmt.Sprintf("written %d bytes to %s", len(form.Content), form.Path)
	default:
		return "path: " + form.Path + "\n" + strings.TrimSpace(output)
	}
}
