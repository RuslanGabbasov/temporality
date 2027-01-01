package main

// Локальное исполнение из агентского хода (§5 плана UX): инструменты local_*
// (состав и схемы — kernel/agent/localexec.go) создают канонический Tool
// Request локального узла (та же механика desktop_execution.go — payload_hash,
// идемпотентность вставки, ограничение срока) и дожидаются терминального
// результата, который нормализуется в ответ инструмента. Политика, Supervision
// и Result Inspection остаются на стороне узла и сервера — здесь нет обходного
// пути мимо механизма разрешений (§5.3).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// execResultWakes — пробуждение ожидающих результата локальной операции.
//
// Раньше ход узнавал о результате только очередным опросом хранилища раз в
// секунду: каждая операция агента теряла на этом до секунды сверх самого
// исполнения, и на длинном ходе набегали десятки секунд. Результат приходит
// HTTP-запросом от узла (handleToolRequestResult) — там же мы и будим
// ожидающего. Опрос остаётся страховкой: корректность от пробуждения не
// зависит, канал лишь позволяет проснуться раньше.
var execResultWakes = &execWakeRegistry{waiters: map[string][]chan struct{}{}}

type execWakeRegistry struct {
	mu      sync.Mutex
	waiters map[string][]chan struct{}
}

// wait возвращает канал, который закроется при приходе результата requestID.
func (r *execWakeRegistry) wait(requestID string) (chan struct{}, func()) {
	ch := make(chan struct{})
	r.mu.Lock()
	r.waiters[requestID] = append(r.waiters[requestID], ch)
	r.mu.Unlock()
	return ch, func() {
		r.mu.Lock()
		list := r.waiters[requestID]
		for i, candidate := range list {
			if candidate == ch {
				r.waiters[requestID] = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(r.waiters[requestID]) == 0 {
			delete(r.waiters, requestID)
		}
		r.mu.Unlock()
	}
}

// notify будит всех ожидающих результата requestID (идемпотентно).
func (r *execWakeRegistry) notify(requestID string) {
	r.mu.Lock()
	list := r.waiters[requestID]
	delete(r.waiters, requestID)
	r.mu.Unlock()
	for _, ch := range list {
		close(ch)
	}
}

// localExecToolVersion — версия контракта аргументов (каноническая часть
// payload_hash; схемы соответствуют исполнителям desktop/crates/localruntime).
// 1.1 — аргумент `cwd` (явный рабочий каталог shell) и его канонизация в
// working_directory запроса; старые запросы с версией 1.0 валидируются
// своей версией и продолжают работать.
const localExecToolVersion = "1.1"

// localExecToolTimeout — бюджет одного локального вызова в ходе диалога:
// это операция, а не lookup (2 с); её предел — таймаут хода (webTurnTimeout).
const localExecToolTimeout = 5 * time.Minute

// localExecPickupTimeout — сколько ждём, что приложение заберёт authorized-запрос
// в работу. Автоисполнитель десктопа опрашивает очередь каждые 5 с, поэтому
// живой клиент подхватывает операцию за секунды. Если за это время статус не
// сдвинулся — приложение не исполняет (закрыто, не на связи, среда отключена),
// и честный быстрый отказ лучше многоминутного молчания в диалоге.
const localExecPickupTimeout = 30 * time.Second

// localExecStaleCheckEvery — как часто в ожидании результата перепроверяется
// доступность узла (heartbeat). Реже опроса статуса (1 с): чтение реестра —
// дополнительный запрос к хранилищу, а протухание heartbeat и так измеряется
// минутами. Быстрее pickup-timeout: недоступная машина выявляется за секунды,
// а не по истечении 30-секундного ожидания подхвата.
const localExecStaleCheckEvery = 5 * time.Second

// desktopLocalExec — мост «вызов инструмента → Tool Request → результат».
type desktopLocalExec struct {
	runtime desktopRuntimeStore
	// poll — период опроса терминального статуса (тесты уменьшают).
	poll time.Duration
}

func newDesktopLocalExec(runtime desktopRuntimeStore) *desktopLocalExec {
	return &desktopLocalExec{runtime: runtime, poll: time.Second}
}

// desktopLocalExecutor отдаёт локальные инструменты ранов ядру: kernel/agent
// получает только поверхность LocalExecutor (инверсия зависимости §5.2).
type desktopLocalExecutor struct{ x *desktopLocalExec }

var _ agent.LocalExecutor = desktopLocalExecutor{}

func (a desktopLocalExecutor) RunLocalTool(ctx context.Context, call agent.LocalToolCall) (string, error) {
	toolID := agent.LocalExecToolID(call.ToolName)
	// Пустой NodeID — «своя машина» владельца (контракт LocalToolCall.NodeID):
	// мост выбирает самый свежий узел, как и ход диалога (buildLocalExecTools).
	// Раньше вызов с пустым NodeID шёл в runLocalOn("") → ErrNotFound →
	// executor_unavailable с пустой workstation: раны фоновых задач из
	// разговоров (local_shell без адресации) теряли локальные инструменты
	// целиком, пока модель ретраила несуществующий узел до лимита ходов
	// (сессия wsess-cd1e0d9e4a276b88, 2026-12-29..2027-01-01).
	if strings.TrimSpace(call.NodeID) == "" {
		return a.x.runLocal(ctx, call.OwnerID, call.Project, toolID, call.Arguments, call.OperationID, call.RunID)
	}
	return a.x.runLocalOn(ctx, call.NodeID, call.OwnerID, call.Project,
		toolID, call.Arguments, call.OperationID, call.RunID)
}

// conversationLocalExecRunID — Run-идентичность локальных операций хода чата
// (§8.2). Прямой ход пользователя Run не имеет, но диспетчер полномочий
// работает с мандатом, привязанным к Run. Синтетический id на разговор даёт ту
// же границу, что и настоящий Run: зонтик-мандат один на разговор
// (детерминированный id → идемпотентная выдача), не переиспользуется в другом
// разговоре и отзывается обычной командой вмешательства по этому run_id.
//
// Пустой runID здесь был фатален: authorizeExecutionOperation отклонял любую
// операцию как «mandate requires user, run and operation», поэтому local_shell в
// десктоп-чате не работал вообще.
func conversationLocalExecRunID(conversationID string) string {
	return "convrun-" + desktopExecSafeID(conversationID)
}

// buildLocalExecTools — инструменты локального исполнения для тира хода.
// Без узла исполнения инструменты не предлагаются модели: агенту незачем
// звать то, что заведомо не выполнится.
//
// runID обязателен: без него диспетчер полномочий отказывает каждой операции
// (§8.2 «mandate requires user, run and operation»), поэтому вызывающая сторона
// передаёт Run хода — для чата это conversationLocalExecRunID.
func buildLocalExecTools(runtime desktopRuntimeStore, ownerID, projectID, runID string) []directTool {
	if runtime == nil || ownerID == "" {
		return nil
	}
	nodes, err := runtime.ListExecutionNodes(context.Background(), ownerID)
	if err != nil || !localExecHasNode(nodes) {
		return nil
	}
	x := newDesktopLocalExec(runtime)
	defs := agent.LocalExecToolDefs()
	tools := make([]directTool, 0, len(defs))
	for _, def := range defs {
		def := def
		tools = append(tools, directTool{
			def:     def,
			timeout: localExecToolTimeout,
			run: func(ctx context.Context, args map[string]any) (string, error) {
				return x.runLocal(ctx, ownerID, projectID, agent.LocalExecToolID(def.Name), args, "", runID)
			},
		})
	}
	return tools
}

func localExecHasNode(nodes []workspace.DesktopExecutionNode) bool {
	for _, node := range nodes {
		if node.RevokedAt == nil {
			return true
		}
	}
	return false
}

// desktopExecSafeID — URL-безопасный фрагмент идентификатора. id запроса
// живёт в путях API (/v1/desktop/tool-requests/{id}/result|cancel|stream):
// слеши и спецсимволы ломают маршрутизацию — результат не доходит до
// сервера и запрос «виснет» до таймаута. Детерминированность сохраняется:
// одинаковый operation_id даёт одинаковый id (идемпотентность повторов).
func desktopExecSafeID(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 120 {
		// Составные id (bgtask-…/run/turn/…/call_…) длинные: читаемый префикс
		// + хеш хвоста — коллизии исключены, строка остаётся стабильной.
		sum := sha256.Sum256([]byte(raw))
		s = s[:88] + "-" + hex.EncodeToString(sum[:8])
	}
	if s == "" {
		s = desktopExecID("op-")
	}
	return s
}

// runLocal — вызов «на своей машине» владельца: узел не задан явно, мост
// выбирает самый свежий узел владельца (pickNode) и дальше идёт по общему
// пути runLocalOn. Для вызова, адресованного конкретной машине, используется
// runLocalOn с nodeID цели — подмены узла не происходит (§6.3).
func (x *desktopLocalExec) runLocal(
	ctx context.Context,
	ownerID, projectID, toolID string,
	args map[string]any,
	operationID string,
	runID string,
) (string, error) {
	node, err := x.pickNode(ctx, ownerID)
	if err != nil {
		if errors.Is(err, errNoExecutionNode) {
			// Зарегистрированного узла нет вовсе: та же структурная недоступность
			// среды (§7.3), что и у протухшего узла — агент видит код и причину,
			// а не текст «error: …».
			return "", agent.NewExecutorUnavailable("", "", "", true)
		}
		return "", err
	}
	return x.runLocalOn(ctx, node.ID, ownerID, projectID, toolID, args, operationID, runID)
}

// executionNodeUnavailableReason — причина недоступности узла по фактическому
// состоянию реестра (§7.2): отзыв, либо протухший/отсутствующий heartbeat.
// Пустая строка — узел доступен.
func executionNodeUnavailableReason(node workspace.DesktopExecutionNode, now time.Time) string {
	if node.RevokedAt != nil {
		return "revoked"
	}
	if node.LastSeenAt == nil || now.Sub(*node.LastSeenAt) > desktopNodeStaleAfter {
		return "heartbeat_stale"
	}
	return ""
}

// runLocalOn — канонический Tool Request на ЯВНОМ узле исполнения и ожидание
// результата (§5.2 шаги 2–9). При наличии operationID идентификатор запроса
// детерминирован: повтор активности или повторная доставка склеиваются
// идемпотентной вставкой — инструмент не исполняется дважды (§5.3).
//
// Доступность узла проверяется ДО авторизации и создания запроса
// (docs/universal-workstation-model.md §7.2): недоступная машина — штатный
// факт реестра, а не таймаут. Раньше запрос создавался и висел 30 с до
// отказа «not picked up»; теперь агент сразу получает структурный
// executor_unavailable (§7.3) и решает сам, чем продолжить (§7.5).
func (x *desktopLocalExec) runLocalOn(
	ctx context.Context,
	nodeID, ownerID, projectID, toolID string,
	args map[string]any,
	operationID string,
	runID string,
) (string, error) {
	if toolID == "" {
		return "", fmt.Errorf("unknown local tool")
	}
	// `cwd` из аргументов — явный рабочий каталог вызова (§12.1): он остаётся
	// в аргументах (контракт инструмента) и попадает в каноническое
	// working_directory запроса — проверка против разрешённых корней живёт
	// в политике узла (deny-by-default), здесь каталог только фиксируется.
	var workingDirectory *string
	if raw, ok := args["cwd"]; ok && raw != nil {
		cwd, ok := raw.(string)
		if !ok || cwd == "" {
			return "", fmt.Errorf("cwd must be a non-empty string")
		}
		workingDirectory = &cwd
	}
	node, err := x.runtime.GetExecutionNode(ctx, nodeID)
	if errors.Is(err, workspace.ErrNotFound) {
		return "", agent.NewExecutorUnavailable(nodeID, workstationTargetID(nodeID), "", true)
	}
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	if reason := executionNodeUnavailableReason(node, now); reason != "" {
		return "", x.failUnavailable(ctx, node, ownerID, toolID, projectID, operationID, runID, now, reason)
	}
	hash, err := desktopExecComputeHash(toolID, localExecToolVersion, args, workingDirectory)
	if err != nil {
		return "", fmt.Errorf("arguments are not canonicalizable: %w", err)
	}
	requestID := desktopExecID("req-")
	if operationID != "" {
		requestID = "req-" + desktopExecSafeID(operationID)
	}
	timeout := int64(localExecToolTimeout / time.Second)
	workingDir := ""
	if workingDirectory != nil {
		workingDir = *workingDirectory
	}
	// Единая история операции (§4.5): запрос → авторизация → …; operation_id
	// совпадает с мостом tool request (operation_id ?: request_id), чтобы
	// события запуска/результата склеивались с этой цепочкой (§4.6).
	opID := requestID
	if operationID != "" {
		opID = operationID
	}
	opCtx := execstream.OperationContext{
		OperationID: opID,
		Name:        executionOperationForTool(toolID, args),
		RunID:       runID,
		TargetID:    workstationTargetID(node.ID),
		Actor:       execstream.Actor{Type: "agent", ID: "conversation"},
		User:        node.Owner,
	}
	opDetail := map[string]any{"node_id": node.ID, "tool_id": toolID}
	if projectID != "" {
		opDetail["project"] = projectID
	}
	emitExecutionEvent(ctx, nil, execstream.OperationRequested(now, opCtx, opDetail))
	// Unified Execution Dispatcher (§8.2): операция авторизуется мандатом до
	// создания запроса — обходных путей мимо контура нет (§20.10). Отказ
	// возвращается текстом: модель видит причину (§19.4).
	auth, err := authorizeExecutionOperation(ctx, executionMandateStoreOf(x.runtime), UnifiedExecutionOperation{
		UserID:    node.Owner,
		RunID:     runID,
		AgentID:   "conversation",
		TargetID:  workstationTargetID(node.ID),
		Operation: executionOperationForTool(toolID, args),
		Path:      workingDir,
	})
	if err != nil {
		emitExecutionEvent(ctx, nil, execstream.OperationDenied(now, opCtx, err.Error(), opDetail))
		return "", err
	}
	opCtx.MandateID = auth.MandateID
	opDetail["mandate_id"] = auth.MandateID
	opDetail["outcome"] = auth.Verdict.Outcome
	if auth.Implicit {
		opDetail["implicit"] = true
	}
	emitExecutionEvent(ctx, nil, execstream.OperationAuthorized(now, opCtx, opDetail))
	payload := desktopToolRequestPayload{
		desktopToolRequest: desktopToolRequest{
			RequestID:          requestID,
			AgentID:            "conversation",
			NodeID:             node.ID,
			ToolID:             toolID,
			ToolVersion:        localExecToolVersion,
			Arguments:          args,
			WorkingDir:         workingDir,
			RequestedResources: []string{},
			ExpectedEffects:    []string{},
			TimeoutSeconds:     &timeout,
			PayloadHash:        hash,
			CreatedAt:          now,
		},
		OperationID: operationID,
		Project:     projectID,
		RunID:       runID,
		MandateID:   auth.MandateID,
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
		return "", fmt.Errorf("tool request is not serializable: %w", err)
	}
	// §4: fenced-создание — мандат/Run/среда перепроверяются атомарно с
	// вставкой: отозванный в момент авторизации мандат не выпускает операцию.
	inserted, denyReason, err := desktopFenceInsertToolRequest(ctx, x.runtime, row, auth.MandateID)
	if err != nil {
		emitExecutionEvent(ctx, nil, execstream.OperationFailed(now, opCtx, "tool request insert failed", opDetail))
		return "", err
	}
	if denyReason != "" {
		emitExecutionEvent(ctx, nil, execstream.OperationDenied(now, opCtx, denyReason, opDetail))
		return "", fmt.Errorf("access denied: %s", denyReason)
	}
	if !inserted {
		// Идемпотентная повторная доставка того же запроса — ок: терминал
		// будет дождан тем же опросом (другое содержимое под тем же id
		// невозможно — payload_hash привязан к точному запросу).
		_ = row
	}
	return x.await(ctx, opCtx, payload, now.Add(time.Duration(timeout)*time.Second))
}

// failUnavailable — отказ «среда недоступна» до создания запроса (§7.2/§7.3):
// событие операции в потоке, запись аудита и структурная ошибка агенту.
// Мандат не выдаётся, запрос не создаётся — побочных эффектов нет.
func (x *desktopLocalExec) failUnavailable(
	ctx context.Context,
	node workspace.DesktopExecutionNode,
	ownerID, toolID, projectID, operationID, runID string,
	now time.Time,
	reason string,
) error {
	opID := operationID
	if opID == "" {
		opID = desktopExecID("op-")
	}
	opCtx := execstream.OperationContext{
		OperationID: opID,
		Name:        executionOperationForTool(toolID, nil),
		RunID:       runID,
		TargetID:    workstationTargetID(node.ID),
		Actor:       execstream.Actor{Type: "agent", ID: "conversation"},
		User:        node.Owner,
	}
	detail := map[string]any{
		"node_id": node.ID, "tool_id": toolID, "reason": reason,
		"code": agent.ExecutorUnavailableCode,
	}
	if projectID != "" {
		detail["project"] = projectID
	}
	emitExecutionEvent(ctx, nil, execstream.OperationRequested(now, opCtx, detail))
	emitExecutionEvent(ctx, nil, execstream.OperationFailed(now, opCtx, agent.ExecutorUnavailableCode, detail))
	// Аудит — опциональная поверхность (тестовые фейки её не несут).
	if sink, ok := x.runtime.(executionAuditSink); ok {
		if err := sink.RecordAccessAudit(ctx, node.Owner, "execution.executor_unavailable", "execution_node", node.ID,
			map[string]any{"tool_id": toolID, "reason": reason, "run_id": runID}); err != nil {
			slog.Warn("local exec: executor_unavailable audit failed", "node", node.ID, "err", err)
		}
	}
	// Понятное имя машины — как в карточке реестра (id/os), без выдумывания.
	name := node.ID
	if os := strings.TrimSpace(node.OS); os != "" {
		name = node.ID + "/" + os
	}
	return agent.NewExecutorUnavailable(node.ID, workstationTargetID(node.ID), name, true)
}

// await — опрос терминального статуса; отмена контекста останавливает и
// запрос на узле (§5.3 «корректная отмена»). Терминальные события результата
// эмитит мост tool request (handleToolRequestResult/finalizeToolRequest) —
// здесь фиксируются только синтетические завершения самого моста и факты
// среды узла (docs/uee-execution-control-fixes.md §6): файлы/процессы/git/
// сеть по результатам tool-запросов localruntime.
func (x *desktopLocalExec) await(ctx context.Context, opCtx execstream.OperationContext, payload desktopToolRequestPayload, deadline time.Time) (string, error) {
	requestID := payload.RequestID
	// Пробуждение по приходу результата: узел присылает результат HTTP-запросом,
	// и мы просыпаемся сразу, не дожидаясь очередного тика опроса. Тикер
	// остаётся страховкой (событие могло прийти до подписки).
	resultCh, unsubscribe := execResultWakes.wait(requestID)
	// Отписка всегда снимает ТЕКУЩУЮ подписку: при каждом пробуждении она
	// переоформляется, поэтому defer обязан звать актуальную функцию, а не ту,
	// что была на входе в await.
	defer func() { unsubscribe() }()
	ticker := time.NewTicker(x.poll)
	defer ticker.Stop()
	startedObserved := false
	// Недоступность выявляется по факту реестра, а не только по подхвату
	// запроса (§7.2): heartbeat узла протух — машина выключена, уснула или
	// десктоп потерял соединение. Клиент подтверждает узел каждые 45 с, ядро
	// считает его недоступным после 2 мин тишины; здесь это читается с
	// интервалом localExecStaleCheckEvery, чтобы не ходить в хранилище каждый тик.
	//
	// Раньше признаком был только подхват запроса: приложение, которое не
	// забрало запрос, ожидалось полные 30 с, а операция на машине, уснувшей
	// уже ПОД запросом, висела до таймаута инструмента.
	now := time.Now().UTC()
	pickupDeadline := now.Add(localExecPickupTimeout)
	nextStaleCheck := now.Add(localExecStaleCheckEvery)
	for {
		row, err := x.runtime.GetToolRequest(ctx, requestID)
		if err == nil {
			// Старт процесса виден по переходу в running (§6.3): статус
			// фиксируется опросом, момент — временем запроса на узле.
			if !startedObserved && row.Status == desktopExecStatusRunning {
				startedObserved = true
				emitLocalProcessStarted(time.Now().UTC(), opCtx, payload, row)
			}
			if desktopExecIsTerminal(row.Status) {
				factsAt := time.Now().UTC()
				if !startedObserved {
					startedObserved = true
					// Быстрый запрос не был виден в running: старт фиксируется
					// ретроспективно — с временем узла, а не временем опроса.
					emitLocalProcessStarted(factsAt, opCtx, payload, row)
				}
				emitLocalToolFacts(factsAt, opCtx, payload, row, "")
				return localExecNormalize(row)
			}
			// Узел пропал ПОД запросом. Запрос ещё не подхвачен (authorized) —
			// операции не было, закрываем failed и возвращаем retryable (§7.3).
			// Запрос уже running — исход НЕИЗВЕСТЕН (§16.3): сервер отправил
			// команду, соединение оборвалось, успела ли она исполниться — не знаем.
			// Запрос остаётся нетерминальным: поздний результат узла (offline-очередь
			// десктопа) всё ещё будет принят, а агенту честно сообщаем о неизвестности
			// и не повторяем команду автоматически.
			if time.Now().After(nextStaleCheck) {
				nextStaleCheck = time.Now().Add(localExecStaleCheckEvery)
				if node, nodeErr := x.runtime.GetExecutionNode(ctx, payload.NodeID); nodeErr == nil {
					if reason := executionNodeUnavailableReason(node, time.Now().UTC()); reason != "" {
						return "", x.failNodeLost(ctx, opCtx, payload, row.Status, reason)
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			// Остановка хода/отмена — запрос тоже останавливается, история
			// остаётся в хранилище запросов.
			finished := time.Now().UTC()
			_, _ = x.runtime.UpdateToolRequestStatus(context.Background(), requestID,
				desktopExecStatusCancelled, &finished, nil)
			emitExecutionEvent(context.Background(), nil, execstream.OperationCancelled(finished, opCtx,
				"cancelled", map[string]any{"request_id": requestID}))
			emitLocalToolFacts(finished, opCtx, payload, workspace.DesktopToolRequest{
				RequestID: requestID, Status: desktopExecStatusCancelled, FinishedAt: &finished,
			}, "cancelled")
			return "", fmt.Errorf("local tool cancelled: %w", ctx.Err())
		case <-resultCh:
			// Результат пришёл — следующий виток цикла прочитает его немедленно.
			// Канал закрывается, поэтому подписку восстанавливаем на каждый виток,
			// если терминальный статус ещё не виден.
			resultCh, unsubscribe = execResultWakes.wait(requestID)
			continue
		case <-ticker.C:
			// Запрос не подхвачен приложением за отведённое время — отказ
			// с внятной причиной вместо многоминутного ожидания. Причина та же
			// (среда недоступна), код — структурный executor_unavailable (§7.3).
			if !startedObserved && time.Now().After(pickupDeadline) {
				if current, getErr := x.runtime.GetToolRequest(ctx, requestID); getErr == nil &&
					current.Status == desktopExecStatusAuthorized {
					finished := time.Now().UTC()
					_, _ = x.runtime.UpdateToolRequestStatus(context.Background(), requestID,
						desktopExecStatusFailed, &finished, nil)
					emitExecutionEvent(context.Background(), nil, execstream.OperationFailed(finished, opCtx,
						agent.ExecutorUnavailableCode, map[string]any{"request_id": requestID, "node_id": payload.NodeID}))
					emitLocalToolFacts(finished, opCtx, payload, workspace.DesktopToolRequest{
						RequestID: requestID, Status: desktopExecStatusFailed, FinishedAt: &finished,
					}, "not_picked_up")
					err := agent.NewExecutorUnavailable(payload.NodeID, workstationTargetID(payload.NodeID), "", true)
					err.Message = fmt.Sprintf("local operation was not picked up: the desktop app did not pick up the local operation — "+
						"workstation %q is unavailable (open the Temporality desktop app so it can execute local operations). "+
						"Server tools remain available; history and state are preserved.", payload.NodeID)
					return "", err
				}
			}
			if time.Now().After(deadline) {
				finished := time.Now().UTC()
				_, _ = x.runtime.UpdateToolRequestStatus(context.Background(), requestID,
					desktopExecStatusFailed, &finished, nil)
				emitExecutionEvent(context.Background(), nil, execstream.OperationTimeout(finished, opCtx,
					"timeout", map[string]any{"request_id": requestID}))
				emitLocalToolFacts(finished, opCtx, payload, workspace.DesktopToolRequest{
					RequestID: requestID, Status: desktopExecStatusFailed, FinishedAt: &finished,
				}, "timeout")
				return "", fmt.Errorf("local tool timed out on the execution node")
			}
		}
	}
}

// failNodeLost — узел стал недоступным, пока запрос находился в работе (§7.2,
// §16.3). authorized — операция не начала исполняться: запрос закрывается failed,
// агенту возвращается retryable-отказ. running — исход неизвестен: запрос
// остаётся нетерминальным (поздний результат узла будет принят), событие
// операции несёт outcome=unknown, агенту — не повторять автоматически.
func (x *desktopLocalExec) failNodeLost(
	ctx context.Context,
	opCtx execstream.OperationContext,
	payload desktopToolRequestPayload,
	status, reason string,
) error {
	at := time.Now().UTC()
	detail := map[string]any{
		"request_id": payload.RequestID, "node_id": payload.NodeID,
		"reason": reason, "code": agent.ExecutorUnavailableCode,
	}
	name := payload.NodeID
	if node, err := x.runtime.GetExecutionNode(ctx, payload.NodeID); err == nil {
		if os := strings.TrimSpace(node.OS); os != "" {
			name = payload.NodeID + "/" + os
		}
	}
	if status == desktopExecStatusRunning {
		// §16.3: сервер отправил команду, соединение оборвалось — успела ли она
		// исполниться, неизвестно. Не считаем операцию гарантированно невыполненной.
		detail["outcome"] = "unknown"
		detail["request_status"] = status
		emitExecutionEvent(ctx, nil, execstream.OperationFailed(at, opCtx, agent.ExecutorUnavailableCode, detail))
		x.auditExecutorUnavailable(ctx, opCtx.User, payload, reason, "unknown")
		return agent.NewExecutorUnavailable(payload.NodeID, workstationTargetID(payload.NodeID), name, false)
	}
	// Запрос не подхвачен — исполнения не было, побочных эффектов нет.
	_, _ = x.runtime.UpdateToolRequestStatus(context.Background(), payload.RequestID,
		desktopExecStatusFailed, &at, nil)
	detail["request_status"] = desktopExecStatusFailed
	emitExecutionEvent(ctx, nil, execstream.OperationFailed(at, opCtx, agent.ExecutorUnavailableCode, detail))
	emitLocalToolFacts(at, opCtx, payload, workspace.DesktopToolRequest{
		RequestID: payload.RequestID, Status: desktopExecStatusFailed, FinishedAt: &at,
	}, agent.ExecutorUnavailableCode)
	x.auditExecutorUnavailable(ctx, opCtx.User, payload, reason, "not_started")
	return agent.NewExecutorUnavailable(payload.NodeID, workstationTargetID(payload.NodeID), name, true)
}

// auditExecutorUnavailable — журнал доступа: отказ по недоступности среды.
// Поверхность опциональна (тестовые фейки её не несут).
func (x *desktopLocalExec) auditExecutorUnavailable(ctx context.Context, actor string, payload desktopToolRequestPayload, reason, outcome string) {
	sink, ok := x.runtime.(executionAuditSink)
	if !ok {
		return
	}
	if err := sink.RecordAccessAudit(ctx, actor, "execution.executor_unavailable", "execution_node", payload.NodeID,
		map[string]any{"request_id": payload.RequestID, "tool_id": payload.ToolID, "reason": reason, "outcome": outcome}); err != nil {
		slog.Warn("local exec: executor_unavailable audit failed", "node", payload.NodeID, "err", err)
	}
}

// localExecNormalize — результат узла в ответ инструмента (шаг 8 §5.2).
func localExecNormalize(row workspace.DesktopToolRequest) (string, error) {
	res := row.Result
	if res == nil {
		if row.Status == desktopExecStatusCompleted {
			return "ok", nil
		}
		return "", fmt.Errorf("local tool finished with status %s", row.Status)
	}
	content := res.Output
	if res.OutputTruncated {
		content += "\n[output truncated]"
	}
	if res.ExitCode != nil {
		content = fmt.Sprintf("exit_code=%d\n%s", *res.ExitCode, content)
	}
	switch res.Status {
	case desktopExecStatusCompleted:
		return strings.TrimSpace(content), nil
	case desktopExecStatusDenied:
		return "", fmt.Errorf("local tool was denied by policy or the user: %s", strings.TrimSpace(content))
	case desktopExecStatusCancelled:
		return "", fmt.Errorf("local tool was cancelled: %s", strings.TrimSpace(content))
	default:
		return "", fmt.Errorf("local tool failed: %s", strings.TrimSpace(content))
	}
}

// pickNode — узел исполнения владельца: самый свежий по heartbeat
// (старые регистрации после переустановок не должны принимать запросы).
func (x *desktopLocalExec) pickNode(ctx context.Context, ownerID string) (workspace.DesktopExecutionNode, error) {
	nodes, err := x.runtime.ListExecutionNodes(ctx, ownerID)
	if err != nil {
		return workspace.DesktopExecutionNode{}, err
	}
	best := workspace.DesktopExecutionNode{}
	bestSeen := time.Time{}
	found := false
	for _, node := range nodes {
		if node.RevokedAt != nil {
			continue
		}
		seen := time.Time{}
		if node.LastSeenAt != nil {
			seen = *node.LastSeenAt
		}
		if !found || seen.After(bestSeen) {
			best, bestSeen, found = node, seen, true
		}
	}
	if !found {
		return workspace.DesktopExecutionNode{}, errNoExecutionNode
	}
	return best, nil
}

// errNoExecutionNode — у владельца нет ни одного неотозванного узла.
var errNoExecutionNode = errors.New("no local execution node is registered for this user")

// ---------------------------------------------------------------------------
// Фактические события узла (docs/uee-execution-control-fixes.md §6)
// ---------------------------------------------------------------------------

// localFactContext — контекст факта моста Desktop Connector (§6.1): источник
// — desktop_connector (получено от узла, §6.6 «подтверждено Connector»),
// операция и корреляция — те же, что у tool request.
func localFactContext(opCtx execstream.OperationContext) execstream.FactContext {
	return execstream.FactContextOf(opCtx, execstream.SourceDesktopConnector, "desktop_connector")
}

// localToolIsProcess — tool_id узла запускает процессы (§6.3).
func localToolIsProcess(toolID string) bool {
	switch toolID {
	case "shell", "docker", "docker_compose":
		return true
	}
	return false
}

// localProcessFact — процессный факт (§6.3): аргументы маскируются; охват
// наблюдения честен (§6.4) — узел видит только запущенные через него процессы.
func localProcessFact(payload desktopToolRequestPayload) execstream.ProcessFact {
	command, _ := payload.Arguments["command"].(string)
	cwd := payload.WorkingDir
	if raw, ok := payload.Arguments["cwd"].(string); ok && strings.TrimSpace(raw) != "" {
		cwd = raw
	}
	executable, maskedArgs, maskedCommand := execstream.MaskExecParts(command)
	return execstream.ProcessFact{
		Executable: executable, Args: maskedArgs, Command: maskedCommand,
		WorkingDir: cwd, Scope: execstream.ScopeExecuted,
	}
}

// localResultData — метаданные результата узла (protocol::execution
// result_data): JSON-объект без содержимого вывода.
func localResultData(row workspace.DesktopToolRequest) map[string]any {
	out := map[string]any{}
	if row.Result != nil && len(row.Result.ResultData) > 0 {
		_ = json.Unmarshal(row.Result.ResultData, &out)
	}
	return out
}

// emitLocalProcessStarted — старт процесса local_shell/docker (§6.3): момент
// берётся из времени запроса на узле, доставка может отставать (§4.6
// received_at) — события не переписывают фактическое время.
func emitLocalProcessStarted(at time.Time, opCtx execstream.OperationContext, payload desktopToolRequestPayload, row workspace.DesktopToolRequest) {
	if !localToolIsProcess(payload.ToolID) {
		return
	}
	fact := localProcessFact(payload)
	fact.Result = execstream.StatusRunning
	started := at.UTC()
	if row.StartedAt != nil {
		started = row.StartedAt.UTC()
	}
	ev := execstream.ProcessStarted(started, localFactContext(opCtx), fact)
	if row.StartedAt != nil {
		received := at.UTC()
		ev.ReceivedAt = &received
	}
	emitExecutionEvent(context.Background(), nil, ev)
}

// emitLocalToolFacts — факты среды по результатам tool-запроса узла (§6.2–§6.5).
// outcome — синтетический исход моста ("timeout"|"cancelled"), иначе — статус
// запроса узла. Содержимое файлов и вывод в события не попадают (§6.2, §6.5).
func emitLocalToolFacts(at time.Time, opCtx execstream.OperationContext, payload desktopToolRequestPayload, row workspace.DesktopToolRequest, outcome string) {
	factCtx := localFactContext(opCtx)
	result := row.Result
	denied := row.Status == desktopExecStatusDenied
	cancelled := row.Status == desktopExecStatusCancelled || outcome == "cancelled"
	timedOut := outcome == "timeout"
	var exitCode *int
	output := ""
	resultData := localResultData(row)
	if result != nil {
		exitCode = result.ExitCode
		output = result.Output
	}
	if value, ok := resultData["timed_out"].(bool); ok && value {
		timedOut = true
	}
	switch payload.ToolID {
	case "shell", "docker", "docker_compose":
		if denied {
			// Запрос отклонён до запуска: процесса не было — факт не выдумывается.
			return
		}
		fact := localProcessFact(payload)
		fact.ExitCode = exitCode
		if row.StartedAt != nil && row.FinishedAt != nil {
			fact.DurationMs = row.FinishedAt.Sub(*row.StartedAt).Milliseconds()
		}
		switch {
		case cancelled:
			fact.Result = execstream.StatusCancelled
			fact.Reason = "cancelled"
			emitExecutionEvent(context.Background(), nil, execstream.ProcessTerminated(at, factCtx, fact))
		case timedOut:
			fact.Result = execstream.StatusFailed
			fact.Reason = "timeout exceeded on the execution node"
			emitExecutionEvent(context.Background(), nil, execstream.ProcessTimeout(at, factCtx, fact))
		case exitCode == nil:
			fact.Result = execstream.StatusFailed
			fact.Reason = "process failed without an exit code"
			emitExecutionEvent(context.Background(), nil, execstream.ProcessFailed(at, factCtx, fact))
		case *exitCode == 0:
			fact.Result = execstream.StatusCompleted
			emitExecutionEvent(context.Background(), nil, execstream.ProcessExited(at, factCtx, fact))
		default:
			fact.Result = execstream.StatusFailed
			fact.Reason = "command exited with a non-zero exit code"
			emitExecutionEvent(context.Background(), nil, execstream.ProcessFailed(at, factCtx, fact))
		}
		// Git-события (§6.4): команда и записанный вывод — на границе узла.
		command, _ := payload.Arguments["command"].(string)
		if gitFact, ok := execstream.DetectGitCommand(command, fact.WorkingDir); ok {
			gitFact = execstream.GitFactFromOutput(gitFact, output, exitCode)
			for _, event := range execstream.GitEvents(at, factCtx, gitFact) {
				emitExecutionEvent(context.Background(), nil, event)
			}
		}
	case "files":
		emitLocalFileFact(at, factCtx, payload, row, resultData, denied)
	case "http":
		emitLocalNetworkFacts(at, factCtx, payload, resultData, row, denied, timedOut)
	}
}

// emitLocalFileFact — файловое событие узла (§6.2): создание/изменение
// различаются по метаданным результата (existed/size), хеш после — по
// аргументу content; содержимое в событие не попадает.
func emitLocalFileFact(at time.Time, factCtx execstream.FactContext, payload desktopToolRequestPayload, row workspace.DesktopToolRequest, resultData map[string]any, denied bool) {
	action, _ := payload.Arguments["action"].(string)
	path, _ := payload.Arguments["path"].(string)
	path = strings.TrimSpace(path)
	if path == "" {
		return
	}
	fact := execstream.FileFact{Path: path, Status: execstream.StatusCompleted}
	sizeBefore, hasSizeBefore := localResultInt(resultData, "size_before")
	if denied {
		fact.Status = execstream.StatusFailed
		fact.Reason = "denied by the execution node policy"
		emitExecutionEvent(context.Background(), nil, execstream.FileAccessDenied(at, factCtx, fact))
		return
	}
	switch action {
	case "read":
		if hasSizeBefore {
			value := int64(sizeBefore)
			fact.Size = &value
		}
		emitExecutionEvent(context.Background(), nil, execstream.FileRead(at, factCtx, fact))
	case "list":
		// Просмотр каталога — не изменение и не факт §6.2; без событий честно.
	default: // write/append
		if hasSizeBefore {
			value := int64(sizeBefore)
			fact.SizeBefore = &value
		}
		if content, ok := payload.Arguments["content"].(string); ok {
			size := int64(len(content))
			fact.Size = &size
			fact.HashAfter = execstream.HashContent([]byte(content))
		}
		existed, known := resultData["existed"].(bool)
		if known && !existed {
			emitExecutionEvent(context.Background(), nil, execstream.FileCreated(at, factCtx, fact))
			return
		}
		// existed=true или метаданные узла старого формата: запись в
		// существующий/неизвестный файл — честное «изменено».
		emitExecutionEvent(context.Background(), nil, execstream.FileModified(at, factCtx, fact))
	}
}

// emitLocalNetworkFacts — сетевые события http-инструмента узла (§6.5):
// адресация из аргументов, результат из result_data; содержимое ответа не
// записывается.
func emitLocalNetworkFacts(at time.Time, factCtx execstream.FactContext, payload desktopToolRequestPayload, resultData map[string]any, row workspace.DesktopToolRequest, denied, timedOut bool) {
	rawURL, _ := payload.Arguments["url"].(string)
	fact, ok := localNetworkFact(rawURL, payload.AgentID)
	if !ok {
		return
	}
	requested := fact
	requested.Result = "requested"
	emitExecutionEvent(context.Background(), nil, execstream.NetworkRequested(at, factCtx, requested))
	switch {
	case denied:
		deniedFact := fact
		deniedFact.Result = "denied"
		deniedFact.Decision = "denied"
		deniedFact.Policy = "node.network_policy"
		deniedFact.Reason = "denied by the execution node policy"
		emitExecutionEvent(context.Background(), nil, execstream.NetworkDenied(at, factCtx, deniedFact))
	case timedOut:
		failed := fact
		failed.Result = "failed"
		failed.Reason = "timeout exceeded on the execution node"
		emitExecutionEvent(context.Background(), nil, execstream.NetworkFailed(at, factCtx, failed))
	default:
		if status, ok := localResultInt(resultData, "status"); ok {
			connected := fact
			connected.Result = "connected"
			connected.Decision = "allowed"
			connected.Status = status
			emitExecutionEvent(context.Background(), nil, execstream.NetworkConnected(at, factCtx, connected))
			return
		}
		if row.Status == desktopExecStatusFailed {
			failed := fact
			failed.Result = "failed"
			failed.Reason = "request failed on the execution node"
			if strings.Contains(strings.ToLower(rowResultOutput(row)), "not allowed") {
				// Политика узла (host/port/method): отказ, а не транспортная
				// ошибка — сообщение узла без содержимого.
				failed.Reason = "denied by the execution node policy"
			}
			emitExecutionEvent(context.Background(), nil, execstream.NetworkFailed(at, factCtx, failed))
		}
	}
}

func rowResultOutput(row workspace.DesktopToolRequest) string {
	if row.Result == nil {
		return ""
	}
	return row.Result.Output
}

// localNetworkFact — адресация сетевого запроса (§6.5): hostname/порт/протокол
// из URL, путь и содержимое не сохраняются.
func localNetworkFact(rawURL, initiator string) (execstream.NetworkFact, bool) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return execstream.NetworkFact{}, false
	}
	fact := execstream.NetworkFact{
		Direction: execstream.DirectionOutbound,
		Host:      parsed.Hostname(),
		Protocol:  parsed.Scheme,
		Initiator: initiator,
	}
	switch {
	case parsed.Port() != "":
		fact.Port, _ = strconv.Atoi(parsed.Port())
	case parsed.Scheme == "https":
		fact.Port = 443
	default:
		fact.Port = 80
	}
	return fact, true
}

// localResultInt — целочисленное поле result_data (JSON числа — float64).
func localResultInt(data map[string]any, key string) (int, bool) {
	switch value := data[key].(type) {
	case float64:
		return int(value), true
	case int:
		return value, true
	case int64:
		return int(value), true
	}
	return 0, false
}
