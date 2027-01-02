package main

// Agent Workspace Desktop-протокола (§6): каталог агентов, задачи агентов,
// диалоги и Agent Activity.
//
// Модели сервера: workspace.Run (workspace_run) — единица исполнения,
// workspace.Task (workspace_task) — exec-задача рана, WorkTask.Delegation —
// делегирование агенту, журнал наблюдений (run.user_note, agent.summary,
// turn.*) — переписка диалога. Диалог не является хранилищем состояния (§6.2):
// состояние живёт в задаче/ране, диалог — его проекция.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// desktopRunLimit — глубина списков ранов пользователя.
const desktopRunLimit = 50

// desktopDialogMaxRun — сколько последних ранов агента читает диалог.
const desktopDialogMaxRun = 10

// desktopRunTaskStore — опциональная поверхность exec-задач (workspace.Task):
// *workspace.Store её предоставляет. Без неё деградируют заголовки задач и
// создание нового диалога — сообщение всё равно журналируется и возвращается.
type desktopRunTaskStore interface {
	GetTask(ctx context.Context, id string) (workspace.Task, error)
	CreateTask(ctx context.Context, t *workspace.Task) error
}

// desktopDialogHider — архивирование потоков диалогов (§3.2 редизайна UX):
// скрытые потоки не показываются в collectAgentTasks. Раны и делегирования
// неизменяемы, поэтому «удаление» истории — это скрытие из списка.
type desktopDialogHider interface {
	HideDesktopDialog(ctx context.Context, userID, threadID string) error
	ListHiddenDesktopDialogs(ctx context.Context, userID string) ([]string, error)
}

// desktopAgentDirectory — опциональный каталог агентов (workspace.Agent) для
// имён/моделей в списке агентов.
type desktopAgentDirectory interface {
	GetAgent(ctx context.Context, id string) (workspace.Agent, error)
}

// desktopAgentCatalog — полный реестр агентов (в отличие от активности:
// агенты без запусков тоже должны быть в каталоге выбора).
type desktopAgentCatalog interface {
	ListAgentsVisible(ctx context.Context, units []string) ([]workspace.Agent, error)
}

// desktopDialogEventTypes — события журнала, из которых складывается диалог.
var desktopDialogEventTypes = []string{
	"run.user_note", "agent.message", "agent.summary",
	"turn.started", "turn.completed", "turn.failed",
	// События исполнения (§4.2–§4.3 плана UX): блоки инструментов, вопросы
	// HITL и лента активности — UI форматирует их общей семантикой ui-core.
	"model.completed", "tool.started", "tool.completed", "tool.failed", "tool.blocked",
	// План работы (§5 плана UX): вехи и сбои задач плана видны в ленте.
	"plan.started", "plan.completed", "plan.aborted", "plan.stopped",
	"plan.task.failed", "plan.task.rejected", "plan.task.skipped",
	// Локальное исполнение (§5.4): вызов, остановка и отказ видны в ленте.
	"tool.requested", "tool.cancelled", "tool.denied",
	"human.requested", "human.answered", "human.cancelled", "human.timed_out", "human.rejected", "human.reasked",
	// Переписка агентов (§4.4 плана UX): запросы и ответы собираются в UI
	// в компактные блоки делегирования по собеседнику.
	"agent.asked", "agent.answer.received", "agent.message.received", "agent.replied",
	"agent.followup_started", "agent.ask_expired", "agent.ask_undeliverable",
	"run.started", "run.completed", "run.failed",
	"artifact.authored", "artifact.updated",
}

// desktopActivityEventTypes — значимые события Agent Activity (§6.3):
// только те, что несут пользовательскую ценность.
var desktopActivityEventTypes = []string{
	"run.started", "run.completed", "run.failed", "run.cancelled",
	"tool.blocked", "approval.requested",
}

var desktopJournalClient = &http.Client{Timeout: 15 * time.Second}

func (d *desktopAPI) registerDesktopAgentRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("GET /v1/desktop/agents", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		agents, err := d.collectAgents(req.Context(), userID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"agents": agents})
	})

	mux.HandleFunc("GET /v1/desktop/agent-tasks", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		tasks, err := d.collectAgentTasks(req.Context(), userID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"agent_tasks": tasks})
	})

	mux.HandleFunc("GET /v1/desktop/agents/activity", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		activity, err := d.collectAgentActivity(req.Context(), userID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"activity": activity})
	})

	mux.HandleFunc("GET /v1/desktop/agents/{id}/dialog", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		agentID := req.PathValue("id")
		// Разговор (семантика веб-чата) + прежняя история из журнала ранов:
		// старые беседы не пропадают, новые сообщения и ответы ассистента —
		// поверх. Разговор ищется по ключам потока, id разговора и связи рана.
		conversation, _ := d.desktopConversationDialog(req.Context(), userID, agentID)
		legacy, err := d.collectAgentDialog(req.Context(), userID, d.desktopAgentIDFor(req.Context(), agentID))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		runLegacy, err := d.collectRunDialog(req.Context(), userID, agentID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		messages := desktopMergeDialogs(desktopMergeDialogs(conversation, legacy), runLegacy)
		writeJSON(w, http.StatusOK, map[string]any{"agent_id": agentID, "messages": messages})
	})

	// Простое сообщение агенту (§6.1): быстро, без обязательной саги.
	// Канал доставки — журнал: run.user_note для существующего рана
	// (логика POST /v1/agent/runs/{runID}/note), agent.message для нового
	// диалога (команда создаёт exec-задачу как delegate-agent).
	mux.HandleFunc("POST /v1/desktop/messages", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var cmd desktopSendMessageCommand
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		d.serveSendMessage(w, req, userID, cmd)
	})

	// Остановка текущей генерации или операции (§4.6/§9.2 плана UX): ход
	// conversation-движка обрывается как в веб-чате, ран — отменой workflow;
	// история операции сохраняется.
	mux.HandleFunc("POST /v1/desktop/agent-tasks/{id}/cancel", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var cmd struct {
			MessageID string `json:"message_id"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<16)).Decode(&cmd)
		d.serveCancelAgentTask(w, req, userID, req.PathValue("id"), cmd.MessageID)
	})

	// Удаление потока диалога (§3.2 редизайна UX): id — идентификатор потока
	// из списка агентских задач (AgentTask.id). Разговор удаляется целиком
	// (каскад по conversation_*); ран/делегирование — неизменяемая история,
	// поток архивируется и исчезает из списка (collectAgentTasks).
	mux.HandleFunc("DELETE /v1/desktop/agent-dialogs/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		d.serveDeleteAgentDialog(w, req, userID, req.PathValue("id"))
	})

	// Правка сообщения человека и перезапуск разговора с этого шага.
	//
	// «Я не могу исправить сообщение в чате, чтобы перезапустить цикл
	// разговора с этого шага, как это сделано сейчас во всех харнесах.»
	//
	// Разговор тот же, что и при отправке: основной путь — conversation-движок.
	// Поэтому правка живёт здесь, рядом с отправкой и отменой, а не отдельным
	// механизмом: правится ровно то сообщение, которое человек отправил.
	mux.HandleFunc("PATCH /v1/desktop/messages/{messageID}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var cmd desktopEditMessageCommand
		if !decodeDesktopBody(w, req, &cmd) {
			return
		}
		d.serveEditMessage(w, req, userID, req.PathValue("messageID"), cmd)
	})

	d.registerDesktopAgentRunRoutes(mux, gate)
}

// ---------------------------------------------------------------------------
// Задачи агентов
// ---------------------------------------------------------------------------

// collectAgentTasks: раны пользователя (ListRunsByActor) + делегированные
// WorkTask с Delegation kind=agent. Статусы ранов — по таблице соответствия
// run.status → AgentStatus протокола; работающий ран с открытым запросом
// подтверждения (human_request) переходит в blocked с причиной; отменённый
// или упавший ран несёт blocked_reason.
func (d *desktopAPI) collectAgentTasks(ctx context.Context, userID string) ([]desktopAgentTask, error) {
	runs, err := d.store.ListRunsByActor(ctx, userID, desktopRunLimit)
	if err != nil {
		return nil, err
	}
	workTasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, Limit: desktopRunLimit})
	if err != nil {
		return nil, err
	}
	byRun, byWorkspaceTask := desktopDelegationIndex(workTasks)
	// Скрытые пользователем потоки (архивирование §3.2) не показываются, но
	// остаются в seen — связанные разговоры не должны всплыть отдельно.
	hidden := d.hiddenDialogSet(ctx, userID)
	pendingApprovals := d.desktopPendingApprovalsForUser(ctx, userID)

	seen := map[string]bool{}
	out := []desktopAgentTask{}
	for _, run := range runs {
		id := run.RunID
		if id == "" {
			id = run.ID
		}
		seen[id] = true
		if hidden[id] {
			continue
		}
		delegation := desktopRunDelegation(run, byRun, byWorkspaceTask)
		status := desktopAgentRunStatus(run.Status)
		item := desktopAgentTask{
			ID:          id,
			AgentID:     run.AgentID,
			Title:       d.desktopRunTitle(ctx, run, delegation),
			Status:      status,
			Turns:       run.Turns,
			ArtifactIDs: []string{},
			CreatedAt:   run.CreatedAt,
			UpdatedAt:   run.UpdatedAt,
		}
		if delegation != nil {
			item.SourceTaskID = delegation.ID
			item.SagaID = delegation.SagaID
			if delegation.Delegation != nil && delegation.Delegation.ExpectedResult != "" {
				item.ExpectedResult = delegation.Delegation.ExpectedResult
			}
		}
		awaitingApproval := false
		approvalReason := ""
		if !desktopAgentRunTerminal[run.Status] && status == "running" {
			if hreq, ok := desktopPendingApprovalForRun(pendingApprovals, id); ok {
				status = "blocked"
				item.Status = status
				awaitingApproval = true
				approvalReason = desktopTruncateReason(desktopHumanRequestReason(hreq), 180)
			}
		}
		switch {
		case run.Error != "":
			item.BlockedReason = run.Error
		case awaitingApproval:
			item.BlockedReason = approvalReason
		case status == "blocked":
			item.BlockedReason = "cancelled"
		}
		if desktopAgentRunTerminal[run.Status] {
			at := run.UpdatedAt
			item.CompletedAt = &at
		}
		out = append(out, item)
	}

	for _, task := range workTasks {
		delegation := task.Delegation
		if delegation == nil || delegation.Kind != "agent" {
			continue
		}
		id := delegation.WorkspaceTaskID
		if id == "" {
			id = task.ID
		}
		if delegation.RunID != "" && seen[delegation.RunID] {
			continue // ран уже в списке — не дублируем задачей делегирования
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		if hidden[id] {
			continue
		}
		out = append(out, desktopAgentTask{
			ID:             id,
			AgentID:        delegation.AgentID,
			SagaID:         task.SagaID,
			SourceTaskID:   task.ID,
			Title:          task.Title,
			Status:         desktopAgentWorkStatus(task.Status),
			ExpectedResult: delegation.ExpectedResult,
			ArtifactIDs:    []string{},
			CreatedAt:      task.CreatedAt,
			UpdatedAt:      task.UpdatedAt,
			CompletedAt:    task.CompletedAt,
		})
	}

	// Разговоры без рана (прямые чаты веба и новые диалоги десктопа) —
	// диалоговые потоки: содержимое читается из разговора целиком.
	d.appendConversationThreads(ctx, userID, &out, seen, hidden)

	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

// desktopDialogActivity — идёт ли сейчас ход разговора. Отдельный
// необязательный интерфейс, а не метод в conversationStore: его реализует
// настоящее хранилище, а тестовые подделки разговоров остаются как есть.
type desktopDialogActivity interface {
	ActiveConversationTurn(ctx context.Context, conversationID string) (bool, error)
}

// appendConversationThreads дописывает в список разговоры пользователя,
// не представленные ранами/делегациями (см. collectAgentTasks).
func (d *desktopAPI) appendConversationThreads(ctx context.Context, userID string, out *[]desktopAgentTask, seen map[string]bool, hidden map[string]bool) {
	if d.conv == nil {
		return
	}
	lister, ok := d.conv.(interface {
		ListConversationsByOwner(ctx context.Context, ownerID string, limit int) ([]workspace.Conversation, error)
	})
	if !ok {
		return
	}
	conversations, err := lister.ListConversationsByOwner(ctx, userID, desktopRunLimit)
	if err != nil {
		return
	}
	for _, conversation := range conversations {
		if !desktopConversationOwnedBy(conversation, userID) {
			continue
		}
		threadID := desktopConversationThreadID(conversation)
		if seen[threadID] {
			continue
		}
		// Диалог десктопа остаётся диалогом, даже если породил запуск: у него
		// своя идентичность (ключ потока task:/agent:), и именно на неё
		// ссылаются связи рабочей сессии. Запуск показан карточкой внутри
		// ленты (linked_task_ids), а не вместо диалога — иначе диалог
		// исчезал из списка сессии и открывался пустым.
		// Прямой чат веба такой идентичности не имеет и по-прежнему
		// показывается своим раном.
		if desktopDialogThreadID(conversation) == "" {
			if links, err := d.conv.ListConversationTasks(ctx, conversation.ID); err == nil && desktopConversationLinked(links, seen) {
				continue // разговор показан через свой ран/делегацию
			}
		}
		seen[threadID] = true
		if hidden[threadID] {
			continue // поток скрыт пользователем (архивирование §3.2)
		}
		title := conversation.Title
		if title == "" {
			title = "Диалог"
		}
		// Статус — фактический: если по разговору идёт ход, диалог «в работе».
		// Раньше здесь всегда стояло «idle», и рабочее место никогда не
		// показывало, что агент отвечает: человек писал в пустоту и через
		// минуту получал готовый ответ.
		status := "idle"
		if activity, ok := d.conv.(desktopDialogActivity); ok {
			if running, err := activity.ActiveConversationTurn(ctx, conversation.ID); err == nil && running {
				status = "running"
			}
		}
		*out = append(*out, desktopAgentTask{
			ID:          threadID,
			AgentID:     conversation.AgentID,
			Title:       title,
			Status:      status,
			ArtifactIDs: []string{},
			CreatedAt:   conversation.CreatedAt,
			UpdatedAt:   conversation.UpdatedAt,
		})
	}
}

// desktopDialogThreadID — id диалогового потока, к которому привязан разговор
// (task:/agent: в metadata). Пустая строка — это прямой чат веба без своего
// ключа потока: его идентичность — сам разговор или его ран.
func desktopDialogThreadID(conversation workspace.Conversation) string {
	var metadata struct {
		DesktopThread string `json:"desktop_thread"`
	}
	_ = json.Unmarshal(conversation.Metadata, &metadata)
	key := strings.TrimSpace(metadata.DesktopThread)
	if !strings.HasPrefix(key, "task:") && !strings.HasPrefix(key, "agent:") {
		return ""
	}
	return strings.TrimSpace(strings.SplitN(key, ":", 2)[1])
}

// desktopConversationThreadID — идентификатор потока диалога разговора:
// ключ привязки desktop-потока (task:/agent:) либо сам id разговора.
func desktopConversationThreadID(conversation workspace.Conversation) string {
	if id := desktopDialogThreadID(conversation); id != "" {
		return id
	}
	return conversation.ID
}

// desktopConversationLinked — разговор уже представлен в списке через ран
// или задачу делегирования из набора seen.
func desktopConversationLinked(links []workspace.ConversationTask, seen map[string]bool) bool {
	for _, link := range links {
		if seen[link.RunID] || seen[link.TaskID] {
			return true
		}
	}
	return false
}

// collectRunDialog — журнал самого рана (заметки пользователя и ответы
// агента до conversation-движка): для потоков-ранов их история живёт в
// событиях журнала наблюдений.
func (d *desktopAPI) collectRunDialog(ctx context.Context, userID, threadID string) ([]desktopDialogMessage, error) {
	run, ok := d.desktopFindRun(ctx, userID, "", threadID)
	if !ok {
		return []desktopDialogMessage{}, nil
	}
	events := d.desktopJournalEvents(ctx, url.Values{
		"run":   {desktopRunIDOf(run)},
		"types": {strings.Join(desktopDialogEventTypes, ",")},
		"limit": {"200"},
		"order": {"asc"},
	})
	out := []desktopDialogMessage{}
	for _, ev := range events {
		if message, ok := desktopDialogMessageFrom(ev); ok {
			out = append(out, message)
		}
	}
	return out, nil
}

// desktopAgentRunStatus — run.status → AgentStatus протокола. Отменённый ран
// показывается «заблокированным»: в протоколе нет cancelled-состояния, а
// работа остановлена и ждёт решения пользователя (перезапуск/новая задача).
func desktopAgentRunStatus(status string) string {
	switch status {
	case "started", "running":
		return "running"
	case "completed":
		return "completed"
	case "failed":
		return "failed"
	case "cancelled":
		return "blocked"
	default:
		return "idle"
	}
}

var desktopAgentRunTerminal = map[string]bool{
	"completed": true, "failed": true, "cancelled": true,
}

// hreqMatchesRun проверяет, относится ли открытый human_request к указанному
// рану: либо напрямую по RunID (ask_human), либо по синтетическому id запроса
// локального исполнения ("req-" + runID + "-..."). Завершающий дефис
// обязателен, чтобы "run-1" не совпадал с "req-run-10-...".
func hreqMatchesRun(reqRunID, runID string) bool {
	if reqRunID == "" || runID == "" {
		return false
	}
	return reqRunID == runID || strings.HasPrefix(reqRunID, "req-"+runID+"-")
}

// desktopTruncateReason аккуратно обрезает причину блокировки по рунам UTF-8,
// не разрывая многобайтовые символы.
func desktopTruncateReason(text string, maxRunes int) string {
	text = strings.TrimSpace(text)
	if text == "" || maxRunes <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes]) + "…"
}

// desktopHumanRequestReason выбирает человекочитаемую причину ожидания из
// human_request: сначала Question, при его пустоте — Context.
func desktopHumanRequestReason(row workspace.HumanRequest) string {
	if reason := strings.TrimSpace(row.Question); reason != "" {
		return reason
	}
	return strings.TrimSpace(row.Context)
}

// desktopIndexPendingApprovals индексирует самые свежие открытые human_request
// по их RunID (при совпадении меток времени — детерминированно по ID).
func desktopIndexPendingApprovals(rows []workspace.HumanRequest) map[string]workspace.HumanRequest {
	byRun := make(map[string]workspace.HumanRequest, len(rows))
	for _, row := range rows {
		if row.RunID == "" {
			continue
		}
		prev, exists := byRun[row.RunID]
		if !exists || row.CreatedAt.After(prev.CreatedAt) || (row.CreatedAt.Equal(prev.CreatedAt) && row.ID > prev.ID) {
			byRun[row.RunID] = row
		}
	}
	return byRun
}

// desktopPendingApprovalForRun ищет самый свежий открытый human_request,
// блокирующий ран runID.
func desktopPendingApprovalForRun(byRun map[string]workspace.HumanRequest, runID string) (workspace.HumanRequest, bool) {
	var best workspace.HumanRequest
	found := false
	for reqRunID, row := range byRun {
		if !hreqMatchesRun(reqRunID, runID) {
			continue
		}
		if !found || row.CreatedAt.After(best.CreatedAt) || (row.CreatedAt.Equal(best.CreatedAt) && row.ID > best.ID) {
			best = row
			found = true
		}
	}
	return best, found
}

// desktopPendingApprovalsForUser загружает открытые human_request пользователя
// для проброса blocked-статуса в списки запусков. Ошибка не ломает список.
func (d *desktopAPI) desktopPendingApprovalsForUser(ctx context.Context, userID string) map[string]workspace.HumanRequest {
	if userID == "" {
		return nil
	}
	rows, err := d.store.ListHumanRequests(ctx, "", "", userID, true)
	if err != nil {
		if d.log != nil {
			d.log.Warn("desktop: list human requests failed", "user", userID, "error", err)
		}
		return nil
	}
	return desktopIndexPendingApprovals(rows)
}

// desktopPendingApprovalsForOwners загружает открытые human_request по всем
// кандидатам-владельцам с дедупликацией по ID.
func (d *desktopAPI) desktopPendingApprovalsForOwners(ctx context.Context, owners []string) map[string]workspace.HumanRequest {
	seenOwners := make(map[string]bool, len(owners))
	seenRows := make(map[string]bool)
	rows := []workspace.HumanRequest{}
	for _, owner := range owners {
		if owner == "" || seenOwners[owner] {
			continue
		}
		seenOwners[owner] = true
		list, err := d.store.ListHumanRequests(ctx, "", "", owner, true)
		if err != nil {
			if d.log != nil {
				d.log.Warn("desktop: list human requests failed", "owner", owner, "error", err)
			}
			continue
		}
		for _, row := range list {
			if row.ID != "" {
				if seenRows[row.ID] {
					continue
				}
				seenRows[row.ID] = true
			}
			rows = append(rows, row)
		}
	}
	return desktopIndexPendingApprovals(rows)
}

func desktopAgentWorkStatus(status string) string {
	switch status {
	case workspace.WorkStatusInProgress:
		return "running"
	case workspace.WorkStatusWaiting, workspace.WorkStatusReview:
		return "waiting"
	case workspace.WorkStatusBlocked:
		return "blocked"
	case workspace.WorkStatusDone, workspace.WorkStatusArchived:
		return "completed"
	case workspace.WorkStatusCancelled:
		return "failed"
	default:
		return "idle"
	}
}

// desktopDelegationIndex — делегирования агентам по run_id и workspace_task_id.
func desktopDelegationIndex(workTasks []workspace.WorkTask) (byRun, byWorkspaceTask map[string]workspace.WorkTask) {
	byRun = map[string]workspace.WorkTask{}
	byWorkspaceTask = map[string]workspace.WorkTask{}
	for _, task := range workTasks {
		delegation := task.Delegation
		if delegation == nil || delegation.Kind != "agent" {
			continue
		}
		if delegation.RunID != "" {
			byRun[delegation.RunID] = task
		}
		if delegation.WorkspaceTaskID != "" {
			byWorkspaceTask[delegation.WorkspaceTaskID] = task
		}
	}
	return byRun, byWorkspaceTask
}

func desktopRunDelegation(run workspace.Run, byRun, byWorkspaceTask map[string]workspace.WorkTask) *workspace.WorkTask {
	if task, ok := byRun[run.RunID]; ok {
		return &task
	}
	if task, ok := byWorkspaceTask[run.TaskID]; ok {
		return &task
	}
	return nil
}

// desktopRunTitle: заголовок делегированной задачи, затем exec-задачи рана
// (если store умеет читать workspace_task), затем идентификаторы.
func (d *desktopAPI) desktopRunTitle(ctx context.Context, run workspace.Run, delegation *workspace.WorkTask) string {
	if delegation != nil && strings.TrimSpace(delegation.Title) != "" {
		return delegation.Title
	}
	if store, ok := d.store.(desktopRunTaskStore); ok && run.TaskID != "" {
		if task, err := store.GetTask(ctx, run.TaskID); err == nil && strings.TrimSpace(task.Title) != "" {
			return task.Title
		}
	}
	if run.TaskID != "" {
		return run.TaskID
	}
	if run.RunID != "" {
		return run.RunID
	}
	return run.ID
}

// ---------------------------------------------------------------------------
// Каталог агентов
// ---------------------------------------------------------------------------

// collectAgents — агенты, с которыми у пользователя есть работа: distinct
// agent_id из ранов и делегирований. Метаданные берутся из workspace_agent,
// когда каталог доступен.
func (d *desktopAPI) collectAgents(ctx context.Context, userID string) ([]desktopAgent, error) {
	runs, err := d.store.ListRunsByActor(ctx, userID, desktopRunLimit)
	if err != nil {
		return nil, err
	}
	workTasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, Limit: desktopRunLimit})
	if err != nil {
		return nil, err
	}
	// Открытые запросы к человеку переводят агента в состояние waiting.
	waiting := map[string]bool{}
	if open, err := d.store.ListHumanRequests(ctx, "", "", userID, true); err == nil {
		for _, row := range open {
			waiting[row.AgentID] = true
		}
	}

	running := map[string]bool{}
	order := []string{}
	seen := map[string]bool{}
	add := func(agentID string) {
		if agentID == "" || seen[agentID] {
			return
		}
		seen[agentID] = true
		order = append(order, agentID)
	}
	for _, run := range runs {
		add(run.AgentID)
		if !desktopAgentRunTerminal[run.Status] {
			running[run.AgentID] = true
		}
	}
	for _, task := range workTasks {
		if task.Delegation != nil && task.Delegation.Kind == "agent" {
			add(task.Delegation.AgentID)
			if task.Status == workspace.WorkStatusInProgress {
				running[task.Delegation.AgentID] = true
			}
		}
	}

	// Полный каталог: реестр агентов дополняет активность — агенты без
	// запусков тоже доступны (выбор агента для нового диалога/делегирования).
	// Активные (по свежести) остаются первыми, остальные — по имени.
	if catalog, ok := d.store.(desktopAgentCatalog); ok {
		if registry, err := catalog.ListAgentsVisible(ctx, desktopArtifactUnits(ctx)); err == nil {
			sort.SliceStable(registry, func(i, j int) bool {
				if registry[i].Name != registry[j].Name {
					return registry[i].Name < registry[j].Name
				}
				return registry[i].ID < registry[j].ID
			})
			for _, model := range registry {
				add(model.ID)
			}
		}
	}

	out := []desktopAgent{}
	for _, agentID := range order {
		agent := desktopAgent{ID: agentID, Name: agentID, Status: "idle"}
		if directory, ok := d.store.(desktopAgentDirectory); ok {
			if model, err := directory.GetAgent(ctx, agentID); err == nil {
				if strings.TrimSpace(model.Name) != "" {
					agent.Name = model.Name
				}
				agent.Description = model.Description
				agent.Model = model.Model
			}
		}
		switch {
		case running[agentID]:
			agent.Status = "running"
		case waiting[agentID]:
			agent.Status = "waiting"
		}
		out = append(out, agent)
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Agent Activity (§6.3)
// ---------------------------------------------------------------------------

// collectAgentActivity — значимые события журнала по ранам пользователя.
// Источник — журнал наблюдений (GET /v1/observations/events); без него секция
// остаётся пустой, а не ошибочной (desktop_state.buildSnapshot).
func (d *desktopAPI) collectAgentActivity(ctx context.Context, userID string) ([]desktopAgentActivity, error) {
	runs, err := d.store.ListRunsByActor(ctx, userID, desktopRunLimit)
	if err != nil {
		return nil, err
	}
	runAgent := map[string]string{}
	for _, run := range runs {
		if run.RunID != "" {
			runAgent[run.RunID] = run.AgentID
		}
		if run.ID != "" {
			runAgent[run.ID] = run.AgentID
		}
	}
	events := d.desktopJournalEvents(ctx, url.Values{
		"types": {strings.Join(desktopActivityEventTypes, ",")},
		"limit": {"200"},
		"order": {"desc"},
	})
	out := []desktopAgentActivity{}
	for _, ev := range events {
		agentID, runID := desktopEventRunOwner(ev, runAgent)
		if runID == "" {
			continue // чужой или неизвестный ран
		}
		kind, summary, detail := desktopActivityOf(ev)
		if kind == "" {
			continue
		}
		if agentID == "" {
			agentID, _ = ev.Data["agent_id"].(string)
		}
		out = append(out, desktopAgentActivity{
			AgentID:     agentID,
			AgentTaskID: runID,
			OccurredAt:  ev.OccurredAt,
			Kind:        kind,
			Summary:     summary,
			Detail:      detail,
		})
		if len(out) >= 50 {
			break
		}
	}
	return out, nil
}

// desktopEventRunOwner связывает событие журнала с раном пользователя:
// точное совпадение run_id или путь дочернего рана ("run-x/child").
func desktopEventRunOwner(ev observation.Event, runAgent map[string]string) (agentID, runID string) {
	if agent, ok := runAgent[ev.Context.Run]; ok {
		return agent, ev.Context.Run
	}
	for id, agent := range runAgent {
		if strings.HasPrefix(ev.Context.Run, id+"/") {
			return agent, id
		}
	}
	return "", ""
}

func desktopActivityOf(ev observation.Event) (kind, summary, detail string) {
	switch ev.Type {
	case "run.started":
		return "started", workTruncate(desktopEventText(ev, "title", "request"), 120), ""
	case "run.completed":
		summary = "Ран завершён"
		if verdict := desktopEventText(ev, "review_verdict"); verdict != "" {
			summary += " (review: " + verdict + ")"
		}
		return "completed", summary, ""
	case "run.failed":
		return "failed", workTruncate(desktopEventText(ev, "error_type", "error"), 120), ""
	case "run.cancelled":
		return "failed", "Ран отменён", ""
	case "tool.blocked":
		return "blocked", workTruncate("Инструмент заблокирован: "+desktopEventText(ev, "reason"), 120), desktopEventText(ev, "operation_id")
	case "approval.requested":
		return "help_requested", workTruncate("Нужно согласование: "+desktopEventText(ev, "action"), 120), desktopEventText(ev, "reason")
	default:
		return "", "", ""
	}
}

// desktopEventText достаёт первое непустое текстовое поле данных события.
func desktopEventText(ev observation.Event, keys ...string) string {
	for _, key := range keys {
		if value, ok := ev.Data[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// Диалог (§6.2)
// ---------------------------------------------------------------------------

// collectAgentDialog — переписка с агентом из журнала: run.user_note и
// agent.message (пользователь), agent.summary (агент), turn.* (система).
func (d *desktopAPI) collectAgentDialog(ctx context.Context, userID, agentID string) ([]desktopDialogMessage, error) {
	runs, err := d.store.ListRunsByActor(ctx, userID, desktopRunLimit)
	if err != nil {
		return nil, err
	}
	mine := []workspace.Run{}
	for _, run := range runs {
		if run.AgentID == agentID {
			mine = append(mine, run)
		}
	}
	sort.SliceStable(mine, func(i, j int) bool { return mine[i].UpdatedAt.After(mine[j].UpdatedAt) })
	if len(mine) > desktopDialogMaxRun {
		mine = mine[:desktopDialogMaxRun]
	}

	out := []desktopDialogMessage{}
	for _, run := range mine {
		runID := run.RunID
		if runID == "" {
			runID = run.ID
		}
		events := d.desktopJournalEvents(ctx, url.Values{
			"run":   {runID},
			"types": {strings.Join(desktopDialogEventTypes, ",")},
			"limit": {"200"},
			"order": {"asc"},
		})
		for _, ev := range events {
			if message, ok := desktopDialogMessageFrom(ev); ok {
				out = append(out, message)
			}
		}
	}
	// Сообщения нового диалога (без рана) журналируются как agent.message.
	for _, ev := range d.desktopJournalEvents(ctx, url.Values{
		"type":  {"agent.message"},
		"actor": {userID},
		"limit": {"50"},
		"order": {"asc"},
	}) {
		if ev.Data["agent_id"] != agentID {
			continue
		}
		if message, ok := desktopDialogMessageFrom(ev); ok {
			out = append(out, message)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// desktopDialogMessageFrom — событие журнала → сообщение диалога.
func desktopDialogMessageFrom(ev observation.Event) (desktopDialogMessage, bool) {
	message := desktopDialogMessage{
		ID:            ev.EventID,
		Content:       "",
		CreatedAt:     ev.OccurredAt,
		Done:          true,
		AttachmentIDs: desktopEventStringSlice(ev.Data["attachment_ids"]),
		LinkedTaskIDs: []string{},
		CorrelationID: strings.TrimSpace(ev.Context.Run),
	}
	switch ev.Type {
	case "run.user_note":
		message.Role = "user"
		message.Content = desktopEventText(ev, "text")
	case "agent.message":
		message.Role = "user"
		message.Content = desktopEventText(ev, "text")
		if taskID, _ := ev.Data["agent_task_id"].(string); taskID != "" {
			message.CorrelationID = taskID
		}
	case "agent.summary":
		message.Role = "agent"
		message.Content = desktopEventText(ev, "answer")
	case "turn.started":
		// Ходы — не пузыри таймлайна: пары «начат/завершён» шумят ленту диалога.
		// Прогресс живёт в ленте активности UI (как в веб-версии), старт хода
		// подразумевается завершением предыдущего.
		return desktopDialogMessage{}, false
	case "turn.completed":
		message.Role = "system"
		message.Kind = "turn"
		message.Content = desktopTurnLabel(ev) + " завершён"
	case "turn.failed":
		message.Role = "system"
		message.Kind = "turn_failed"
		message.Content = desktopTurnLabel(ev) + ": сбой"
	case "tool.started", "tool.completed", "tool.failed", "tool.blocked":
		// Блок вызова инструмента (§4.3 плана UX): имя, параметры, состояние
		// и результат собираются в UI из событий по operation_id.
		message.Role = "system"
		message.Kind = "tool"
		message.Event = ev.Type
		message.Data = ev.Data
	case "human.requested", "human.answered", "human.cancelled", "human.timed_out", "human.rejected", "human.reasked":
		// Вопрос и решение — карточка HITL в контексте диалога (§4.5).
		message.Role = "system"
		message.Kind = "hitl"
		message.Event = ev.Type
		message.Data = ev.Data
	default:
		// Остальные события ленты исполнения (model.completed, run.*,
		// artifact.*) — компактные строки активности: UI форматирует их
		// общей семантикой ui-core (formatStreamEvent), как веб-клиент.
		message.Role = "system"
		message.Kind = "event"
		message.Event = ev.Type
		message.Data = ev.Data
	}
	if message.Content == "" && message.Event == "" {
		return desktopDialogMessage{}, false
	}
	return message, true
}

func desktopTurnLabel(ev observation.Event) string {
	switch turn := ev.Data["turn"].(type) {
	case float64:
		return "Ход " + strconv.Itoa(int(turn))
	case int:
		return "Ход " + strconv.Itoa(turn)
	default:
		return "Ход"
	}
}

func desktopEventStringSlice(value any) []string {
	items, ok := value.([]any)
	if !ok {
		return []string{}
	}
	out := []string{}
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// POST /v1/desktop/messages
// ---------------------------------------------------------------------------

func (d *desktopAPI) serveSendMessage(w http.ResponseWriter, req *http.Request, userID string, cmd desktopSendMessageCommand) {
	text := strings.TrimSpace(cmd.Text)
	if text == "" {
		writeError(w, http.StatusUnprocessableEntity, errors.New("text is required"))
		return
	}
	text = workTruncate(text, 4096)
	agentID := strings.TrimSpace(cmd.AgentID)
	attachments := desktopEventStringSlice(stringSliceAny(cmd.AttachmentIDs))
	now := time.Now().UTC()

	// Основной путь (как в веб-чате): сообщение уходит в conversation-движок —
	// ход ставится в очередь и диспетчер реально запускает работу агента (§6.2).
	if conversation, ok := d.desktopConversationFor(req.Context(), userID, cmd, text); ok {
		created, err := d.desktopPostConversationMessage(req.Context(), conversation, userID, text, attachments)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"message": desktopDialogFromConversation(created)})
		return
	}

	// Путь 1: сообщение в существующий ран — run.user_note (логика
	// POST /v1/agent/runs/{runID}/note: заметка журналируется и попадает в
	// контекст рана на ближайшем ходе).
	if run, ok := d.desktopFindRun(req.Context(), userID, agentID, strings.TrimSpace(cmd.AgentTaskID)); ok {
		d.desktopEmitRunNote(req.Context(), userID, desktopRunIDOf(run), text, attachments)
		writeJSON(w, http.StatusCreated, map[string]any{"message": desktopDialogMessage{
			ID:            "msg-" + shortID(),
			Role:          "user",
			Content:       text,
			CreatedAt:     now,
			Done:          true,
			AttachmentIDs: attachments,
			LinkedTaskIDs: []string{},
			CorrelationID: desktopRunIDOf(run),
		}})
		return
	}

	// Путь 2: новый диалог — exec-задача как в delegate-agent. Запуск рана
	// остаётся за POST /v1/agent/runs (Temporal вне поверхности gateway),
	// поэтому задача создаётся только когда известен проект агента.
	taskID := ""
	if store, ok := d.store.(desktopRunTaskStore); ok {
		projectID := ""
		if directory, ok := d.store.(desktopAgentDirectory); ok && agentID != "" {
			if model, err := directory.GetAgent(req.Context(), agentID); err == nil {
				projectID = strings.TrimSpace(model.ProjectID)
			}
		}
		if projectID != "" {
			task := &workspace.Task{
				ID:        "wtask-" + shortID(),
				ProjectID: projectID,
				AgentID:   agentID,
				Title:     workTruncate(text, 80),
				Prompt:    text,
			}
			if err := store.CreateTask(req.Context(), task); err != nil {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
			taskID = task.ID
		}
	}
	d.emitDesktopEvent(req.Context(), userID, "agent.message", desktopMessageEventID(agentID, taskID), map[string]any{
		"agent_id":       agentID,
		"agent_task_id":  taskID,
		"text":           text,
		"attachment_ids": attachments,
	})
	writeJSON(w, http.StatusCreated, map[string]any{"message": desktopDialogMessage{
		ID:            "msg-" + shortID(),
		Role:          "user",
		Content:       text,
		CreatedAt:     now,
		Done:          true,
		AttachmentIDs: attachments,
		LinkedTaskIDs: []string{},
		CorrelationID: taskID,
	}})
}

// desktopEditMessageCommand — правка отправленного сообщения.
//
// `AgentTaskID` называет поток диалога (как при отправке), `Text` — новый текст.
// `Restart` по умолчанию true: человек правит сообщение затем, чтобы получить
// другой ответ на него, а не просто поменять букву в истории.
type desktopEditMessageCommand struct {
	AgentTaskID string `json:"agent_task_id"`
	AgentID     string `json:"agent_id"`
	Text        string `json:"text"`
	Restart     *bool  `json:"restart"`
}

// serveEditMessage правит сообщение человека и перезапускает разговор с
// этого шага.
//
// При перезапуске правка порождает НОВЫЙ шаг разговора: старое сообщение
// целиком — с его ходом и ответом — вытесняется вместе с хвостом, и через
// тот же путь, что у обычной отправки, добавляется свежее сообщение с
// исправленным текстом. Переиспользовать ту же строку нельзя: у сообщения
// может быть только один ход (UNIQUE conversation_id+message_id —
// CreateConversationTurn вернёт старый завершённый ход, который диспетчер
// не может claim'нуть, и разговор молча не запустится), а детерминированный
// ID ответа столкнулся бы с вытесненным старым ответом.
// Без перезапуска текст переписывается на месте — инварианты не задеты.
func (d *desktopAPI) serveEditMessage(w http.ResponseWriter, req *http.Request, userID, messageID string, cmd desktopEditMessageCommand) {
	ctx := req.Context()
	messageID = strings.TrimSpace(messageID)
	text := strings.TrimSpace(cmd.Text)
	if messageID == "" || text == "" {
		writeError(w, http.StatusUnprocessableEntity, errors.New("message id and text are required"))
		return
	}
	text = workTruncate(text, 4096)
	if d.conv == nil {
		writeError(w, http.StatusConflict, errors.New("conversations are not available"))
		return
	}
	conversation, found := d.desktopThreadConversation(ctx, userID, strings.TrimSpace(cmd.AgentTaskID))
	if !found {
		writeError(w, http.StatusNotFound, workspace.ErrNotFound)
		return
	}
	if conversation.OwnerID != "" && conversation.OwnerID != userID {
		writeError(w, http.StatusForbidden, errors.New("conversation belongs to another user"))
		return
	}
	previous, err := d.conv.GetConversationMessage(ctx, conversation.ID, messageID)
	if err != nil {
		writeError(w, http.StatusNotFound, workspace.ErrNotFound)
		return
	}
	// Правится только своё человеческое сообщение: ответ агента не
	// редактируется, иначе история перестала бы быть тем, что он действительно
	// сказал.
	if previous.SenderType != "human" {
		writeError(w, http.StatusUnprocessableEntity, errors.New("only the user's own message can be edited"))
		return
	}
	if previous.SenderID != "" && previous.SenderID != userID {
		writeError(w, http.StatusForbidden, errors.New("message belongs to another user"))
		return
	}
	restart := true
	if cmd.Restart != nil {
		restart = *cmd.Restart
	}
	// Идущий ход по этому сообщению обрывается: его ответ относится к прежней
	// формулировке и в новую ветку не нужен. Умирающий ход пишет только в
	// СТАРУЮ строку — новый шаг с новыми идентификаторами ему недоступен.
	if d.turns != nil {
		d.turns.cancelTurn(conversation.ID, messageID)
	}
	if !restart {
		// Правка формулировки без перезапуска: текст переписывается на месте.
		edited, err := d.conv.UpdateConversationMessageContent(ctx, conversation.ID, messageID, userID, desktopConversationContent(text))
		if err != nil {
			if errors.Is(err, workspace.ErrMessageNotEditable) {
				writeError(w, http.StatusUnprocessableEntity, err)
				return
			}
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		superseded, err := d.conv.SupersedeConversationMessagesAfter(ctx, conversation.ID, edited.Sequence)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		_ = d.store.RecordAccessAudit(ctx, userID, "dialog_message.edited", "conversation", conversation.ID,
			map[string]any{"message_id": messageID, "superseded": superseded, "restarted": false})
		writeJSON(w, http.StatusOK, map[string]any{"message": desktopDialogFromConversation(edited), "superseded": superseded, "restarted": false})
		return
	}
	// Перезапуск: старый шаг целиком уходит в историю вместе с хвостом.
	superseded, err := d.conv.SupersedeConversationMessagesAfter(ctx, conversation.ID, previous.Sequence-1)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	// Новый шаг: свежее сообщение человека с исправленным текстом. Идентификатор
	// детерминирован (разговор, прежнее сообщение, текст): повтор той же правки
	// после сетевого сбоя возвращает уже созданный шаг, а не плодит второй.
	now := time.Now().UTC()
	metadata := map[string]any{}
	if len(previous.Metadata) > 0 {
		_ = json.Unmarshal(previous.Metadata, &metadata)
	}
	metadata["edited_at"] = now.Format(time.RFC3339Nano)
	metadata["edited_from"] = previous.ID
	rawMetadata, err := json.Marshal(metadata)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	nextID := "msg-" + stableConversationKey("desktop-edit", conversation.ID, previous.ID, text)
	next := workspace.ConversationMessage{
		ID:              nextID,
		OrganizationID:  previous.OrganizationID,
		ConversationID:  conversation.ID,
		ParentMessageID: previous.ParentMessageID,
		SenderType:      "human",
		SenderID:        previous.SenderID,
		MessageType:     previous.MessageType,
		Content:         desktopConversationContent(text),
		Attachments:     previous.Attachments,
		Source:          previous.Source,
		SourceMessageID: nextID,
		SourceThreadID:  previous.SourceThreadID,
		Status:          "received",
		Metadata:        rawMetadata,
	}
	created, duplicate, err := d.conv.AppendConversationMessage(ctx, &next)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	// Повтор той же правки: шаг уже заведён, его ходом владеет первый запрос.
	if duplicate {
		writeJSON(w, http.StatusOK, map[string]any{"message": desktopDialogFromConversation(created), "superseded": superseded, "restarted": false, "duplicate": true})
		return
	}
	turn := workspace.ConversationTurn{
		ID:              stableConversationMessageID("turn", conversation.ID, created.ID),
		ConversationID:  conversation.ID,
		MessageID:       created.ID,
		Sequence:        created.Sequence,
		ThroughSeq:      created.Sequence,
		Status:          workspace.TurnQueued,
		ContextVersion:  1,
		ContextSnapshot: buildTurnContext(ctx, d.conv, conversation, created),
	}
	if _, _, err := d.conv.CreateConversationTurn(ctx, &turn); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if d.turns == nil {
		writeJSON(w, http.StatusOK, map[string]any{"message": desktopDialogFromConversation(created), "superseded": superseded, "restarted": false})
		return
	}
	if err := d.conv.SetConversationMessageStatus(ctx, created.ID, "queued"); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	created.Status = "queued"
	d.turns.dispatch(conversation, created)
	_ = d.store.RecordAccessAudit(ctx, userID, "dialog_message.edited", "conversation", conversation.ID,
		map[string]any{"message_id": messageID, "new_message_id": created.ID, "superseded": superseded, "restarted": true})
	writeJSON(w, http.StatusOK, map[string]any{"message": desktopDialogFromConversation(created), "superseded": superseded, "restarted": true})
}

// serveCancelAgentTask — остановка текущей генерации или операции потока
// (§4.6/§9.2 плана UX). Приоритет — ход conversation-движка (основной путь
// сообщений); затем ран (run.user_note-потоки). cancelled=false честно
// сообщает, что в полёте ничего нет (§9.3).
func (d *desktopAPI) serveCancelAgentTask(w http.ResponseWriter, req *http.Request, userID, taskID, messageID string) {
	if conversation, ok := d.desktopThreadConversation(req.Context(), userID, taskID); ok && d.turns != nil {
		if d.turns.cancelTurn(conversation.ID, messageID) {
			_ = d.store.RecordAccessAudit(req.Context(), userID, "agent_task.cancelled", "conversation", conversation.ID, map[string]any{"task_id": taskID, "message_id": messageID})
			writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
			return
		}
	}
	if run, ok := d.desktopFindRun(req.Context(), userID, "", taskID); ok && d.cancelRun != nil {
		if err := d.cancelRun(req.Context(), desktopRunIDOf(run), run.ProjectID); err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}
		_ = d.store.RecordAccessAudit(req.Context(), userID, "agent_task.cancelled", "run", desktopRunIDOf(run), map[string]any{"task_id": taskID})
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": false})
}

// serveDeleteAgentDialog — удаление потока диалога (§3.2 редизайна UX):
// id — идентификатор потока списка агентских задач (AgentTask.id). Разговор
// пользователя удаляется физически (deleted); ран/делегирование —
// неизменяемая история, поток архивируется скрытием (archived). Повтор
// идемпотентен: скрытие — upsert (200), удалённый разговор — 404 как у
// соседних DELETE-роутов. Чужой или неизвестный поток — 404.
func (d *desktopAPI) serveDeleteAgentDialog(w http.ResponseWriter, req *http.Request, userID, threadID string) {
	ctx := req.Context()
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		writeError(w, http.StatusNotFound, workspace.ErrNotFound)
		return
	}
	deleted := false
	conversation, hasConversation := d.desktopThreadConversation(ctx, userID, threadID)
	if hasConversation && conversation.OwnerID == userID {
		deleter, ok := d.conv.(desktopConversationDeleter)
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("conversation deletion is not supported by the store"))
			return
		}
		if err := deleter.DeleteConversation(ctx, conversation.ID); err != nil && !errors.Is(err, workspace.ErrNotFound) {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		deleted = true
	}
	// Ран/делегирование (и разговор, который удалить нельзя) — архивирование:
	// поток скрывается из списка, история остаётся.
	archived := false
	if (!deleted && hasConversation) || d.desktopDialogThreadKnown(ctx, userID, threadID) {
		hider, ok := d.store.(desktopDialogHider)
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("dialog archiving is not supported by the store"))
			return
		}
		if err := hider.HideDesktopDialog(ctx, userID, threadID); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		archived = true
	}
	if !deleted && !archived {
		// Идемпотентность: поток уже скрыт ранее и больше не резолвится.
		archived = slices.Contains(d.hiddenDialogList(ctx, userID), threadID)
	}
	if !deleted && !archived {
		writeError(w, http.StatusNotFound, workspace.ErrNotFound)
		return
	}
	entityKind, entityID := "run", threadID
	if deleted {
		entityKind, entityID = "conversation", conversation.ID
	}
	_ = d.store.RecordAccessAudit(ctx, userID, "agent_task.deleted", entityKind, entityID, map[string]any{
		"task_id": threadID, "deleted": deleted, "archived": archived,
	})
	d.emitDesktopEvent(ctx, userID, "agent.dialog_deleted", threadID, map[string]any{
		"agent_task_id": threadID, "deleted": deleted, "archived": archived,
	})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted, "archived": archived})
}

// desktopDialogThreadKnown — поток числится в списке как ран или
// делегирование агенту (та же выборка, что в collectAgentTasks).
func (d *desktopAPI) desktopDialogThreadKnown(ctx context.Context, userID, threadID string) bool {
	if _, ok := d.desktopFindRun(ctx, userID, "", threadID); ok {
		return true
	}
	workTasks, err := d.store.ListWorkTasks(ctx, workspace.WorkTaskFilter{UserID: userID, Limit: desktopRunLimit})
	if err != nil {
		return false
	}
	for _, task := range workTasks {
		delegation := task.Delegation
		if delegation == nil || delegation.Kind != "agent" {
			continue
		}
		if task.ID == threadID || delegation.WorkspaceTaskID == threadID || delegation.RunID == threadID {
			return true
		}
	}
	return false
}

// hiddenDialogSet — скрытые пользователем потоки (множество id).
func (d *desktopAPI) hiddenDialogSet(ctx context.Context, userID string) map[string]bool {
	out := map[string]bool{}
	for _, id := range d.hiddenDialogList(ctx, userID) {
		out[id] = true
	}
	return out
}

// hiddenDialogList — скрытые потоки пользователя; без поддержки
// хранилищем — пусто (скрытие недоступно, потоки остаются видимыми).
func (d *desktopAPI) hiddenDialogList(ctx context.Context, userID string) []string {
	lister, ok := d.store.(desktopDialogHider)
	if !ok {
		return nil
	}
	ids, err := lister.ListHiddenDesktopDialogs(ctx, userID)
	if err != nil {
		d.log.Warn("desktop: hidden dialogs fetch failed", "err", err)
		return nil
	}
	return ids
}

// desktopFindRun ищет ран по идентификатору задачи агента среди ранов
// пользователя (run_id или внутренний id).
func (d *desktopAPI) desktopFindRun(ctx context.Context, userID, agentID, taskID string) (workspace.Run, bool) {
	if taskID == "" {
		return workspace.Run{}, false
	}
	runs, err := d.store.ListRunsByActor(ctx, userID, desktopRunLimit)
	if err != nil {
		return workspace.Run{}, false
	}
	for _, run := range runs {
		if run.RunID != taskID && run.ID != taskID {
			continue
		}
		if agentID != "" && run.AgentID != "" && run.AgentID != agentID {
			continue
		}
		return run, true
	}
	return workspace.Run{}, false
}

func desktopRunIDOf(run workspace.Run) string {
	if run.RunID != "" {
		return run.RunID
	}
	return run.ID
}

func desktopMessageEventID(agentID, taskID string) string {
	if taskID != "" {
		return taskID
	}
	if agentID != "" {
		return agentID
	}
	return "dialog"
}

func stringSliceAny(items []string) []any {
	out := make([]any, 0, len(items))
	for _, item := range items {
		out = append(out, item)
	}
	return out
}

// desktopEmitRunNote журналирует заметку пользователя в таймлайн рана
// (run.user_note, kernel/agent/workflow.go appendUserNotes).
func (d *desktopAPI) desktopEmitRunNote(ctx context.Context, userID, runID, text string, attachments []string) {
	if d.events == nil {
		return
	}
	data := map[string]any{"turn": 0, "actor_id": userID, "text": text, "source": "desktop"}
	if len(attachments) > 0 {
		data["attachment_ids"] = attachments
	}
	ev := observation.Event{
		Schema:     observation.Schema,
		EventID:    "desktop/run.user_note/" + runID + "/" + time.Now().UTC().Format("20060102T150405.000000000"),
		OccurredAt: time.Now().UTC(),
		Source:     observation.Source{ID: "desktop", Integration: "temporality-desktop", Version: "1"},
		Context:    observation.Context{Run: runID, Actor: observation.Actor{ID: userID, Type: "user"}},
		Type:       "run.user_note",
		Data:       data,
	}
	if err := d.events.Enqueue(ctx, ev); err != nil {
		d.log.Warn("desktop: run note enqueue failed", "run", runID, "err", err)
	}
	if d.wake != nil {
		d.wake.Notify("")
	}
}

// desktopJournalEventsPage — страница событий журнала и её next_cursor
// (курсорная пагинация как у /v1/observations/events).
func (d *desktopAPI) desktopJournalEventsPage(ctx context.Context, query url.Values) ([]observation.Event, string) {
	if d.journalURL == "" {
		return nil, ""
	}
	endpoint := strings.TrimRight(d.journalURL, "/") + "/v1/observations/events?" + query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, ""
	}
	if token := os.Getenv("TEMPORALITY_API_TOKEN"); token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := desktopJournalClient.Do(request)
	if err != nil {
		d.log.Warn("desktop: journal fetch failed", "err", err)
		return nil, ""
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		d.log.Warn("desktop: journal fetch rejected", "status", response.StatusCode)
		return nil, ""
	}
	var page struct {
		Events     []observation.Event `json:"events"`
		NextCursor string              `json:"next_cursor"`
	}
	if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
		d.log.Warn("desktop: journal decode failed", "err", err)
		return nil, ""
	}
	return page.Events, page.NextCursor
}

// desktopJournalEvents читает события журнала наблюдений
// (GET /v1/observations/events). Без настроенного журнала — пустой список.
func (d *desktopAPI) desktopJournalEvents(ctx context.Context, query url.Values) []observation.Event {
	events, _ := d.desktopJournalEventsPage(ctx, query)
	return events
}
