package main

// ConversationTaskLauncher (docs/conversational-runtime-refactoring.md §6):
// the ONE standard entry point from conversational execution into the Task
// Runtime. The Assistant escalates an explicit work request with
// `start_background_task`; this service performs the whole launch sequence —
// authorization, project resolution (§5.5), policy and quota, the durable
// Task/Run reservation (§6.3/§6.4) and the existing AgentRun workflow. It is
// deliberately NOT part of any prompt or transport adapter: the model
// proposes the work, the server owns the identity, the permissions and the
// execution policy.
//
// The low-level launch chain (resolveRunAgent, applyAgentConfig,
// applyProjectModel, applySupervisorModel, applyRunPolicy,
// authorizeRunUseFor, PrepareRun, ExecuteWorkflow) is shared with the intake
// and Matrix dispatchers (§6.1) — same machinery, one more front door.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/cost"
	"github.com/temporality-project/temporality/kernel/quota"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
)

// startBackgroundTaskRef is one context reference the model attaches to a
// launch (§5.3): type + id only — the server resolves what it may.
type startBackgroundTaskRef struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// StartBackgroundTaskRequest is the tool contract (§5.2). ConversationID,
// TurnID and OriginMessageID are SERVER-side context: the model never
// supplies them, neither do actor identity, organization, permissions or the
// execution policy.
type StartBackgroundTaskRequest struct {
	Title              string                   `json:"title"`
	Objective          string                   `json:"objective"`
	ProjectID          string                   `json:"project_id"`
	AcceptanceCriteria []string                 `json:"acceptance_criteria"`
	Constraints        []string                 `json:"constraints"`
	ContextRefs        []startBackgroundTaskRef `json:"context_refs"`
	ParentTaskID       string                   `json:"parent_task_id"`
	ExecutionMode      string                   `json:"execution_mode"`
	// DelegationIntentID separates the independent assignments of ONE turn
	// (docs/conversation-runtime-improvement.md §7.2): the tool layer derives
	// it server-side from the invocation, never from the model's arguments.
	// Empty keeps the legacy one-task-per-message identity.
	DelegationIntentID string `json:"delegation_intent_id,omitempty"`
}

// StartBackgroundTaskResult reports the reserved work (§5.2): the user must
// see Task/Run identifiers, and a repeated call returns the SAME reservation
// with Created=false (§6.3).
type StartBackgroundTaskResult struct {
	TaskID    string `json:"task_id"`
	RunID     string `json:"run_id"`
	ProjectID string `json:"project_id"`
	Status    string `json:"status"`
	Created   bool   `json:"created"`
	Title     string `json:"title"`
}

// RunInstructionResult reports an explicit Run Instruction (§3.2/§8.1):
// accepted by the system and handed to the workflow. "accepted" is NOT
// "processed by the executor" — the note drains at the executor's nearest
// turn boundary (kernel.user_note).
type RunInstructionResult struct {
	Accepted bool   `json:"accepted"`
	RunID    string `json:"run_id"`
	TaskID   string `json:"task_id"`
	Status   string `json:"status"`
}

// ErrRunNotActive is the domain answer of a Run Instruction to a run that
// already reached a terminal state (§8.1 «stale»): the conversation agent may then offer a
// continuation of the task as a new run.
var ErrRunNotActive = errors.New("the run is not active anymore")

// backgroundTaskStarter is the surface the assistant task tools bind to
// (docs/conversational-runtime-refactoring.md §9.2) — the launcher implements
// it; tests stub it: the launch, the continuation, the explicit Run Instruction
// and the cancellation of background work, all with server-pinned conversation
// context. Continue scopes the task to the conversation itself; instruct takes
// a run resolved inside the conversation; cancel takes a resolved Task
// Reference.
type backgroundTaskStarter interface {
	StartBackgroundTask(ctx context.Context, conversation workspace.Conversation, origin workspace.ConversationMessage, request StartBackgroundTaskRequest) (StartBackgroundTaskResult, error)
	AmendBackgroundTask(ctx context.Context, conversation workspace.Conversation, origin workspace.ConversationMessage, taskID, instruction string) (StartBackgroundTaskResult, error)
	AddRunInstruction(ctx context.Context, conversation workspace.Conversation, origin workspace.ConversationMessage, runID, text string) (RunInstructionResult, error)
	CancelBackgroundTask(ctx context.Context, conversation workspace.Conversation, link workspace.ConversationTask, task workspace.Task) ([]string, error)
}

// conversationTaskLauncher is the shared launch service (§6.1).
type conversationTaskLauncher struct {
	ws         *workspace.Store
	activities *agent.Activities
	temporal   client.Client
	taskQueue  string
	sourceID   string
	costPrices cost.Config
	quotas     *quota.Limiter
	events     conversationEventOutbox
	// resolveRun merges the stored run row with its live Temporal state — the
	// same lazy materialization the run API uses. The continuation path needs
	// it to settle links stuck 'active' over a finished run.
	resolveRun func(ctx context.Context, project, runID string) (workspace.Run, error)
	log        *slog.Logger
}

// conversationLaunchRegistry carries the launcher to the assistant tool
// layer: the turn tool builders receive only the turn context, and main
// constructs the launcher after the HTTP routes are already mounted. Set
// once at startup — the same pattern as calendarSyncDefault.
var conversationLaunchRegistry atomic.Pointer[conversationTaskLauncher]

// conversationLaunchOp is the idempotency operation of §6.3:
// conversation_id + origin_message_id + operation_type.
const conversationLaunchOp = "start_background_task"

// conversationLaunchIDs derives the deterministic Task/Run identity from the
// launch key (§7.2): conversation_id + turn (the origin message)
// + delegation_intent_id. A replayed call — a crashed retry, a duplicated tool
// invocation — converges on the SAME reservation instead of starting a second
// task; a different intent of the same turn gets its own task. An empty
// intent keeps the legacy one-task-per-message key.
func conversationLaunchIDs(conversationID, originMessageID, intentID string) (taskID, runID string) {
	parts := []string{conversationID, originMessageID, conversationLaunchOp}
	if intentID != "" {
		parts = append(parts, intentID)
	}
	taskID = "bgtask-" + stableConversationKey(parts...)
	return taskID, taskID + "-run"
}

// delegationIntentID is the server-side identity of ONE delegation intent
// (§7.2 «Не полагаться исключительно на генерируемый моделью идентификатор»):
// it is derived from what the intent IS, not from the provider's tool-call id
// — a retry of the turn after a crash reproduces the same intent from the
// same request and finds the same reservation, while three different
// assignments in one message produce three different tasks.
func delegationIntentID(request StartBackgroundTaskRequest) string {
	return stableConversationKey(
		strings.TrimSpace(request.Title),
		strings.TrimSpace(request.Objective),
		strings.TrimSpace(request.ProjectID),
		strings.TrimSpace(request.ParentTaskID),
	)
}

// matrixContinuationRunID derives the identity of an amendment follow-up
// (docs/conversational-runtime-refactoring.md §7.4): one owner message → one
// continuation run on the same task, replays collide on the same id.
func matrixContinuationRunID(taskID, messageID string) string {
	return taskID + "-run-" + stableConversationKey(messageID)
}

// runResolver exposes the lazy run materializer to the §11.3 task-detail
// readers (get_task_details, GET …/tasks/{taskID}): the stored row alone
// stays "started" forever, so a read must merge the live state. Nil-safe:
// returns nil before the launcher is mounted.
func (l *conversationTaskLauncher) runResolver() func(context.Context, string, string) (workspace.Run, error) {
	if l == nil {
		return nil
	}
	return l.resolveRun
}

// conversationRunAgentPref picks the launch executor's agent: the explicitly
// addressed parent task's own agent first (a continuation belongs to the
// parent task's agent), then the conversation's bound voice — a talk that
// answers as the reviewer starts its background work as the reviewer too,
// not as the installation's default lead. Empty when no preference applies:
// resolveRunAgent then falls back to the project default. The conversation
// inheritance is soft — a deleted or disabled conversation agent yields ""
// instead of blocking the launch (the project's own executor gate still
// applies, with its loud disabled-agent failure).
func conversationRunAgentPref(ctx context.Context, ws runAgentLookup, conversation workspace.Conversation, parentAgentID string) string {
	if parentAgentID != "" {
		return parentAgentID
	}
	if conversation.AgentID == "" || ws == nil {
		return ""
	}
	agent, err := ws.GetAgent(ctx, conversation.AgentID)
	if err != nil || !agent.Enabled {
		return ""
	}
	return conversation.AgentID
}

// StartBackgroundTask runs the launch sequence of §6.2: validate the
// initiating message → resolve the project → check policy and quota →
// reserve Task + Run + ConversationTask ('starting') → ExecuteWorkflow with a
// stable WorkflowID → mark active. Idempotent per (conversation, origin
// message): a repeat returns the existing reservation (Created=false).
//
// Отказы логируются здесь, а не только уходят модели текстом «error: …»:
// инцидент 2026-12-31/2027-01-01 — qa дважды «подтвердил» запуск, задачи не
// было, и на сервере не осталось ни строчки о том, почему (а был ли вызов
// вообще). Один Warn на отказ делает следующий разбор вопросом одного grep.
func (l *conversationTaskLauncher) StartBackgroundTask(ctx context.Context, conversation workspace.Conversation, origin workspace.ConversationMessage, request StartBackgroundTaskRequest) (StartBackgroundTaskResult, error) {
	result, err := l.startBackgroundTask(ctx, conversation, origin, request)
	if err != nil && l.log != nil {
		l.log.Warn("conversation launch refused", "conversation", conversation.ID, "origin_message", origin.ID,
			"title", strings.TrimSpace(request.Title), "project", strings.TrimSpace(request.ProjectID), "error", err)
	}
	return result, err
}

func (l *conversationTaskLauncher) startBackgroundTask(ctx context.Context, conversation workspace.Conversation, origin workspace.ConversationMessage, request StartBackgroundTaskRequest) (StartBackgroundTaskResult, error) {
	if l == nil || l.ws == nil || l.temporal == nil {
		return StartBackgroundTaskResult{}, errors.New("task launcher is not configured")
	}
	// Server-side actor pinning (§5.2/§14.1): the work belongs to the
	// conversation owner and starts FROM their message — the model never
	// supplies either.
	if conversation.OwnerID == "" || origin.ConversationID != conversation.ID ||
		origin.SenderType != "human" || origin.SenderID != conversation.OwnerID {
		return StartBackgroundTaskResult{}, errors.New("start_background_task requires a message from the conversation owner")
	}
	title := strings.TrimSpace(request.Title)
	objective := strings.TrimSpace(request.Objective)
	if title == "" || objective == "" {
		return StartBackgroundTaskResult{}, errors.New("title and objective are required")
	}
	sender, err := senderUser(ctx, l.ws, conversation.OwnerID)
	if err != nil {
		return StartBackgroundTaskResult{}, err
	}
	project, err := l.resolveProject(ctx, conversation, sender, request.ProjectID)
	if err != nil {
		return StartBackgroundTaskResult{}, err
	}
	principal, ok := l.ws.PrincipalForUser(ctx, l.log, sender.ID)
	if !ok {
		return StartBackgroundTaskResult{}, errors.New("cannot resolve the conversation owner's permissions")
	}
	taskID, runID := conversationLaunchIDs(conversation.ID, origin.ID, request.DelegationIntentID)
	result := StartBackgroundTaskResult{TaskID: taskID, RunID: runID, ProjectID: project.ID, Title: title}

	// Idempotency (§6.3): an existing reservation for this launch key is the
	// answer — no second task, no second run.
	existing, err := l.ws.GetRun(ctx, runID)
	if err == nil {
		if existing.TaskID != taskID || existing.ProjectID != project.ID {
			return StartBackgroundTaskResult{}, workspace.ErrConflict
		}
		// The delivery promise is re-driven on the replay too: a crash between
		// the run write and the enqueue must not leave the answer undeliverable.
		if err := l.enqueueRunAnswerDelivery(ctx, conversation, project.ID, runID); err != nil {
			return StartBackgroundTaskResult{}, err
		}
		result.Status = existing.Status
		result.Created = false
		return result, nil
	}
	if !errors.Is(err, workspace.ErrNotFound) {
		return StartBackgroundTaskResult{}, err
	}

	units, err := l.ws.ProjectOrgUnits(ctx, project.ID)
	if err != nil {
		return StartBackgroundTaskResult{}, err
	}
	policy, _, err := l.ws.EffectivePolicy(ctx, append(units, sender.OrgUnitID)...)
	if err != nil {
		return StartBackgroundTaskResult{}, err
	}
	if policy.IntakeMode == "deny" {
		return StartBackgroundTaskResult{}, errors.New("organization policy forbids task launches in this project")
	}
	parentAgentID := ""
	if request.ParentTaskID != "" {
		// §5.4: parent only for an explicitly addressed continuation or
		// decomposition — never «the last active run».
		if parent, perr := l.ws.GetTask(ctx, request.ParentTaskID); perr == nil && parent.ProjectID == project.ID {
			parentAgentID = parent.AgentID
		}
	}
	agentID, cfg, err := resolveRunAgent(ctx, l.ws, project.ID, conversationRunAgentPref(ctx, l.ws, conversation, parentAgentID))
	if errors.Is(err, workspace.ErrNotFound) {
		return StartBackgroundTaskResult{}, errors.New("no available executor in this project")
	}
	if err != nil {
		return StartBackgroundTaskResult{}, err
	}
	prompt := buildBackgroundTaskPrompt(request)
	// The `@folder:` and `@env:` mentions ride the user's message, not the
	// Lead's brief: a paraphrased objective must not drop the folder or the
	// execution surface the user actually named.
	prompt = agent.AppendFolderMentions(prompt, conversationOriginFolderText(origin))
	prompt = agent.AppendEnvMentions(prompt, conversationOriginFolderText(origin))
	input := agent.RunInput{RunID: runID, Project: project.ID, TaskID: taskID, AgentID: agentID, ActorID: sender.ID, Title: title, Prompt: prompt}
	// Внешнее исполнение — из разговора: явный тумблер чата/десктопа
	// наследуется фоновой задачей, дети делегирования наследуют его дальше.
	input.ExternalExecution = conversationExternalExecution(conversation)
	// Запрос подбора знаний — слой задачи (постановка + просьба), а не prompt
	// с историей/критериями: его слова матчатся с записями знаний мимо смысла.
	input.HintQuery = strings.TrimSpace(title + "\n" + objective)
	applyAgentConfig(ctx, l.ws, cfg, &input)
	applyProjectModel(ctx, l.ws, project.ID, &input)
	applySupervisorModel(ctx, l.ws, &input)
	if input.Model == "" && l.activities != nil && l.activities.Model == nil {
		return StartBackgroundTaskResult{}, errors.New("no model configured for the project executor")
	}
	if err := applyRunPolicy(ctx, l.ws, l.costPrices, project.ID, sender.OrgUnitID, "", &input); err != nil {
		return StartBackgroundTaskResult{}, errors.New("project settings or organization policy forbid the executor")
	}
	role, err := authorizeRunUseFor(ctx, l.ws, &principal, &input, agentID, cfg)
	if err != nil {
		return StartBackgroundTaskResult{}, errors.New("the conversation owner may not run the executor in this project")
	}
	if l.activities != nil {
		if err := l.activities.PrepareRun(&input); err != nil {
			return StartBackgroundTaskResult{}, errors.New("failed to prepare the executor with the project settings")
		}
	}
	if l.quotas != nil && l.quotas.Enabled() {
		verdict, err := l.quotas.Allow(ctx, project.ID)
		if err != nil {
			return StartBackgroundTaskResult{}, err
		}
		if !verdict.Allowed {
			return StartBackgroundTaskResult{}, errors.New("the project's daily launch limit is reached")
		}
	}
	task := workspace.Task{ID: taskID, ProjectID: project.ID, AgentID: agentID, Title: title, Prompt: prompt}
	if err := l.ws.ReserveConversationTask(ctx, conversation, origin.ID, task, runID, ""); err != nil {
		return StartBackgroundTaskResult{}, err
	}
	emitConversationRuntimeEvent(ctx, l.events, taskStarting, conversation.ID, "", taskID, runID, map[string]any{"project_id": project.ID, "origin_message_id": origin.ID, "title": title})
	// Durable reservation first, Temporal second (§6.4): a crash between the
	// two leaves a 'starting' row the recovery scan re-drives with the SAME
	// WorkflowID — never a second run.
	rpcCtx, cancel := context.WithTimeout(ctx, temporalRPCTimeout())
	defer cancel()
	// The deterministic WorkflowID + REJECT_DUPLICATE (§6.3): a replayed
	// launch can never start a second workflow; AlreadyStarted below is the
	// expected answer of a recovery redo.
	_, err = l.temporal.ExecuteWorkflow(rpcCtx, client.StartWorkflowOptions{
		ID: workflowIDFor(l.sourceID, project.ID, runID), TaskQueue: l.taskQueue,
		WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
	}, "AgentRun", input)
	var alreadyStarted *serviceerror.WorkflowExecutionAlreadyStarted
	if err != nil && !errors.As(err, &alreadyStarted) {
		return StartBackgroundTaskResult{}, err
	}
	execContext := runExecContextFor(principal, &input, agentID, role)
	execContext["conversation_id"] = conversation.ID
	execContext["origin_message_id"] = origin.ID
	execContext["launch_op"] = conversationLaunchOp
	if request.DelegationIntentID != "" {
		execContext["delegation_intent_id"] = request.DelegationIntentID
	}
	if err := l.ws.CreateRun(ctx, &workspace.Run{
		ID: runID, RunID: runID, TaskID: taskID, ProjectID: project.ID, AgentID: agentID,
		AgentVersion: input.AgentVersion, Status: "started", Model: input.Model, ExecContext: execContext,
	}); err != nil {
		existing, lookupErr := l.ws.GetRun(ctx, runID)
		if lookupErr != nil || existing.TaskID != taskID || existing.ProjectID != project.ID {
			return StartBackgroundTaskResult{}, err
		}
	}
	if err := l.ws.ActivateMatrixConversationTask(ctx, conversation.ID, taskID, runID); err != nil {
		return StartBackgroundTaskResult{}, err
	}
	// The launch includes its delivery promise (§13.3): the outbox row lands
	// the answer in the talk and settles the link when the run finishes.
	if err := l.enqueueRunAnswerDelivery(ctx, conversation, project.ID, runID); err != nil {
		return StartBackgroundTaskResult{}, err
	}
	emitConversationRuntimeEvent(ctx, l.events, taskStarted, conversation.ID, "", taskID, runID, map[string]any{"project_id": project.ID})
	result.Status = "active"
	result.Created = true
	return result, nil
}

// resolveProject implements the §5.5 priority over the owner's visible
// projects: the explicitly named project, the project bound to the
// conversation context, the single available project — then a clarification,
// never a guess. FORBIDDEN: the first project in the list, the Intake
// project, a project merely because a previous run used it, and an active
// task as evidence of ownership (matrixVisibleProjects already excludes
// archived projects and the Intake project).
func (l *conversationTaskLauncher) resolveProject(ctx context.Context, conversation workspace.Conversation, sender workspace.User, requested string) (workspace.Project, error) {
	visible, err := matrixVisibleProjects(ctx, l.ws, conversation.OwnerID)
	if err != nil {
		return workspace.Project{}, err
	}
	return pickBackgroundProject(visible, conversation.Metadata, requested)
}

// pickBackgroundProject is the pure project-choice ruleset of §5.5 — kept
// pure so the rules are unit-testable without a store.
func pickBackgroundProject(visible []workspace.Project, conversationMetadata json.RawMessage, requested string) (workspace.Project, error) {
	find := func(id string) (workspace.Project, bool) {
		for _, candidate := range visible {
			if candidate.ID == id {
				return candidate, true
			}
		}
		return workspace.Project{}, false
	}
	if requested != "" {
		project, ok := find(requested)
		if !ok {
			return workspace.Project{}, fmt.Errorf("проект %q недоступен пользователю", requested)
		}
		if !project.IntakeEnabled {
			return workspace.Project{}, fmt.Errorf("в проекте %q отключён запуск задач", project.Name)
		}
		return project, nil
	}
	// The conversation's own binding (metadata project_id) — context, never
	// evidence borrowed from active tasks.
	var meta struct {
		ProjectID string `json:"project_id"`
	}
	_ = json.Unmarshal(conversationMetadata, &meta)
	if meta.ProjectID != "" {
		if project, ok := find(meta.ProjectID); ok && project.IntakeEnabled {
			return project, nil
		}
	}
	if len(visible) == 1 && visible[0].IntakeEnabled {
		return visible[0], nil
	}
	names := make([]string, 0, len(visible))
	for _, project := range visible {
		if !project.IntakeEnabled {
			continue // a locked project is not a launch candidate
		}
		names = append(names, project.ID+" («"+project.Name+"»)")
	}
	return workspace.Project{}, fmt.Errorf("проект не определён — уточните у пользователя, в какой проект запускать работу (доступно: %s)", strings.Join(names, ", "))
}

// conversationOriginFolderText is the user's own message text behind a launch:
// the `@folder:` mentions it carries are instructions the Lead's paraphrase
// may drop, and they must reach the executing agent verbatim
// (docs/chat-mentions.md §6).
func conversationOriginFolderText(origin workspace.ConversationMessage) string {
	if origin.SenderType != "human" {
		return ""
	}
	return conversationMessageText(origin.Content)
}

// buildBackgroundTaskPrompt composes the executing agent's brief (§5.2):
// objective, acceptance criteria, constraints and context references — the
// executing agent sees only what the Lead wrote.
func buildBackgroundTaskPrompt(request StartBackgroundTaskRequest) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(request.Objective))
	if len(request.AcceptanceCriteria) > 0 {
		b.WriteString("\n\nКритерии завершения:")
		for _, criterion := range request.AcceptanceCriteria {
			b.WriteString("\n- " + strings.TrimSpace(criterion))
		}
	}
	if len(request.Constraints) > 0 {
		b.WriteString("\n\nОграничения:")
		for _, constraint := range request.Constraints {
			b.WriteString("\n- " + strings.TrimSpace(constraint))
		}
	}
	if len(request.ContextRefs) > 0 {
		b.WriteString("\n\nКонтекст:")
		for _, ref := range request.ContextRefs {
			if ref.Type != "" && ref.ID != "" {
				b.WriteString("\n- " + ref.Type + ":" + ref.ID)
			}
		}
	}
	if request.ParentTaskID != "" {
		b.WriteString("\n\nРодительская задача (продолжение/декомпозиция): " + request.ParentTaskID)
	}
	return b.String()
}

// AmendBackgroundTask (§7.4): an amendment to an EXPLICITLY addressed task
// is a follow-up run on THAT task — same task identity, a new deterministic
// run, the reservation's continuation path. Never a new task, never a hijack
// of an unrelated one. Idempotent per (task, origin message).
func (l *conversationTaskLauncher) AmendBackgroundTask(ctx context.Context, conversation workspace.Conversation, origin workspace.ConversationMessage, taskID, instruction string) (StartBackgroundTaskResult, error) {
	if l == nil || l.ws == nil || l.temporal == nil {
		return StartBackgroundTaskResult{}, errors.New("task launcher is not configured")
	}
	if conversation.OwnerID == "" || origin.ConversationID != conversation.ID ||
		origin.SenderType != "human" || origin.SenderID != conversation.OwnerID {
		return StartBackgroundTaskResult{}, errors.New("an amendment requires a message from the conversation owner")
	}
	task, err := l.ws.GetTask(ctx, taskID)
	if err != nil {
		return StartBackgroundTaskResult{}, err
	}
	links, err := l.ws.ListConversationTasks(ctx, conversation.ID)
	if err != nil {
		return StartBackgroundTaskResult{}, err
	}
	var link workspace.ConversationTask
	for _, candidate := range links {
		if candidate.TaskID == taskID {
			link = candidate
			break
		}
	}
	if link.TaskID == "" {
		return StartBackgroundTaskResult{}, workspace.ErrNotFound
	}
	if !workspace.CanContinueMatrixTask(link.Status) {
		// The previous run may have finished without a delivered result (a
		// pre-launcher link, a lost outbox row): settle the link from the run's
		// actual state before refusing — a finished task is never stuck
		// uncontinuable.
		l.redeliverMissingResult(ctx, conversation, link)
		if refreshed, lerr := l.ws.ListConversationTasks(ctx, conversation.ID); lerr == nil {
			for _, candidate := range refreshed {
				if candidate.TaskID == taskID {
					link = candidate
					break
				}
			}
		}
	}
	if !workspace.CanContinueMatrixTask(link.Status) {
		return StartBackgroundTaskResult{}, errors.New("продолжение доступно после доставки итога предыдущего запуска")
	}
	sender, err := senderUser(ctx, l.ws, conversation.OwnerID)
	if err != nil {
		return StartBackgroundTaskResult{}, err
	}
	principal, ok := l.ws.PrincipalForUser(ctx, l.log, sender.ID)
	if !ok {
		return StartBackgroundTaskResult{}, errors.New("cannot resolve the conversation owner's permissions")
	}
	runID := matrixContinuationRunID(taskID, origin.ID)
	result := StartBackgroundTaskResult{TaskID: taskID, RunID: runID, ProjectID: task.ProjectID, Status: "active", Title: task.Title}
	if existing, getErr := l.ws.GetRun(ctx, runID); getErr == nil {
		// The delivery promise is re-driven on the replay too: a crash between
		// the run write and the enqueue must not leave the answer undeliverable.
		if err := l.enqueueRunAnswerDelivery(ctx, conversation, task.ProjectID, runID); err != nil {
			return StartBackgroundTaskResult{}, err
		}
		result.Created = false
		result.Status = existing.Status
		return result, nil
	} else if !errors.Is(getErr, workspace.ErrNotFound) {
		return StartBackgroundTaskResult{}, getErr
	}
	agentID, cfg, err := resolveRunAgent(ctx, l.ws, task.ProjectID, task.AgentID)
	if err != nil {
		return StartBackgroundTaskResult{}, err
	}
	prompt := "Продолжи существующую задачу «" + task.Title + "» по последней просьбе владельца:\n" + strings.TrimSpace(instruction)
	// Same rule as a fresh launch: the folder the user named in this message
	// reaches the continuation run even when the instruction paraphrases it.
	prompt = agent.AppendFolderMentions(prompt, conversationOriginFolderText(origin))
	prompt = agent.AppendEnvMentions(prompt, conversationOriginFolderText(origin))
	input := agent.RunInput{RunID: runID, Project: task.ProjectID, TaskID: taskID, AgentID: agentID, ActorID: sender.ID, Title: task.Title, Prompt: prompt}
	input.ExternalExecution = conversationExternalExecution(conversation)
	input.HintQuery = strings.TrimSpace(task.Title + "\n" + strings.TrimSpace(instruction))
	applyAgentConfig(ctx, l.ws, cfg, &input)
	applyProjectModel(ctx, l.ws, task.ProjectID, &input)
	applySupervisorModel(ctx, l.ws, &input)
	if input.Model == "" && l.activities != nil && l.activities.Model == nil {
		return StartBackgroundTaskResult{}, errors.New("no model configured for the project executor")
	}
	if err := applyRunPolicy(ctx, l.ws, l.costPrices, task.ProjectID, sender.OrgUnitID, "", &input); err != nil {
		return StartBackgroundTaskResult{}, errors.New("project settings or organization policy forbid the executor")
	}
	role, err := authorizeRunUseFor(ctx, l.ws, &principal, &input, agentID, cfg)
	if err != nil {
		return StartBackgroundTaskResult{}, errors.New("the conversation owner may not run the executor in this project")
	}
	if l.activities != nil {
		if err := l.activities.PrepareRun(&input); err != nil {
			return StartBackgroundTaskResult{}, errors.New("failed to prepare the executor with the project settings")
		}
	}
	if err := l.ws.ReserveConversationTask(ctx, conversation, origin.ID, task, runID, link.RunID); err != nil {
		return StartBackgroundTaskResult{}, err
	}
	rpcCtx, cancel := context.WithTimeout(ctx, temporalRPCTimeout())
	defer cancel()
	_, err = l.temporal.ExecuteWorkflow(rpcCtx, client.StartWorkflowOptions{
		ID:                    workflowIDFor(l.sourceID, task.ProjectID, runID),
		TaskQueue:             l.taskQueue,
		WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
	}, "AgentRun", input)
	var alreadyStarted *serviceerror.WorkflowExecutionAlreadyStarted
	if err != nil && !errors.As(err, &alreadyStarted) {
		return StartBackgroundTaskResult{}, err
	}
	execContext := runExecContextFor(principal, &input, agentID, role)
	execContext["conversation_id"] = conversation.ID
	execContext["origin_message_id"] = origin.ID
	execContext["amends_run"] = link.RunID
	if err := l.ws.CreateRun(ctx, &workspace.Run{
		ID: runID, RunID: runID, TaskID: taskID, ProjectID: task.ProjectID, AgentID: agentID,
		AgentVersion: input.AgentVersion, Status: "started", Model: input.Model, ExecContext: execContext,
	}); err != nil {
		if existing, lookupErr := l.ws.GetRun(ctx, runID); lookupErr != nil || existing.TaskID != taskID {
			return StartBackgroundTaskResult{}, err
		}
	}
	if err := l.ws.ActivateMatrixConversationTask(ctx, conversation.ID, taskID, runID); err != nil {
		return StartBackgroundTaskResult{}, err
	}
	// The launch includes its delivery promise (§13.3) — same as a fresh one.
	if err := l.enqueueRunAnswerDelivery(ctx, conversation, task.ProjectID, runID); err != nil {
		return StartBackgroundTaskResult{}, err
	}
	emitConversationRuntimeEvent(ctx, l.events, taskAmended, conversation.ID, "", taskID, runID, map[string]any{"project_id": task.ProjectID, "amends_run": link.RunID})
	result.Created = true
	return result, nil
}

// enqueueRunAnswerDelivery makes the result delivery durable BEFORE the run
// produces anything (docs/conversational-runtime.md §13.3): the outbox row
// outlives the kernel, and the delivery loop lands the answer in the talk
// the work was requested from — the origin Matrix thread, the channel chat
// or the web conversation record — and settles the task link. Idempotent by
// the deterministic event id: a replayed launch re-enqueues the same row.
func (l *conversationTaskLauncher) enqueueRunAnswerDelivery(ctx context.Context, conversation workspace.Conversation, projectID, runID string) error {
	return enqueueRunAnswerDeliveryWith(ctx, l.ws, l.ws, conversation, projectID, runID)
}

type conversationTransportSourceReader interface {
	ConversationTransportSource(ctx context.Context, conversationID string) (string, string, error)
}

type conversationOutboxEnqueuer interface {
	EnqueueConversationOutboxEvent(ctx context.Context, event *workspace.ConversationOutboxEvent) error
}

func enqueueRunAnswerDeliveryWith(
	ctx context.Context,
	transports conversationTransportSourceReader,
	outbox conversationOutboxEnqueuer,
	conversation workspace.Conversation,
	projectID, runID string,
) error {
	source, address, err := transports.ConversationTransportSource(ctx, conversation.ID)
	if errors.Is(err, workspace.ErrNotFound) {
		// A talk without a transport row is a web conversation by definition.
		source, address = workspaceConversationChannel, conversation.ID
	} else if err != nil {
		return err
	} else if isWorkspaceConversationChannel(source) {
		// Desktop dialogs bind source="desktop" for thread lookup, but have no
		// external channel driver — their delivery is the conversation record.
		source, address = workspaceConversationChannel, conversation.ID
	}
	event, err := runAnswerEventFor(conversation, source, address, projectID, runID)
	if err != nil {
		return err
	}
	return outbox.EnqueueConversationOutboxEvent(ctx, &event)
}

// runAnswerEventFor builds the durable delivery promise for one conversation
// run (§13.3) — pure so the transport shapes stay unit-testable. The event id
// is deterministic per run, matching the pre-launcher dispatch vocabulary
// ("matrix-task-result-…") so delivery stays recognizable in diagnostics.
func runAnswerEventFor(conversation workspace.Conversation, source, address, projectID, runID string) (workspace.ConversationOutboxEvent, error) {
	payload := runAnswerPayload{
		RunID: runID, Project: projectID, Channel: source, Address: address,
		ConversationID: conversation.ID,
	}
	id := "task-result-" + runID
	if source == "matrix" {
		// The result rides the origin thread like the channel dispatch:
		// deliverMatrixTaskResult posts it into the thread, registers the
		// receipt and settles the link.
		thread, ok := matrixOriginForTurn(conversation, "matrix")
		if !ok {
			return workspace.ConversationOutboxEvent{}, fmt.Errorf("matrix talk %s has no thread origin", conversation.ID)
		}
		id = "matrix-task-result-" + runID
		payload.Address = thread.RoomID
		payload.MatrixReply = &conversationMessagePayload{
			Channel: "matrix", Address: thread.RoomID, Thread: thread.RootEventID,
			MatrixBotID: thread.BotID, MatrixOwnerID: conversation.OwnerID,
			MatrixTransactionID: id,
		}
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return workspace.ConversationOutboxEvent{}, err
	}
	return workspace.ConversationOutboxEvent{
		ID: id, OrganizationID: conversation.OrganizationID, ConversationID: conversation.ID,
		EventType: workspace.OutboxRunAnswer, Payload: payloadJSON,
	}, nil
}

// redeliverMissingResult heals a link stuck non-terminal over a finished run
// (§7.4): the delivery row may never have existed (pre-launcher links) or may
// have been lost, while the run itself is terminal. It resolves the run's
// actual state (the row alone stays "started" forever), lands the missing
// task_result message and settles the link — a finished task is continuable
// without manual surgery. Matrix threads additionally get their thread
// delivery re-promised; the append is idempotent by the stable message id.
// Best-effort: any uncertainty keeps the link untouched.
func (l *conversationTaskLauncher) redeliverMissingResult(ctx context.Context, conversation workspace.Conversation, link workspace.ConversationTask) {
	if l.resolveRun == nil || link.RunID == "" {
		return
	}
	run, err := l.resolveRun(ctx, link.ProjectID, link.RunID)
	if err != nil || liveRunStatus(run.Status) {
		return
	}
	recordConversationRunResult(ctx, l.ws, l.log, runAnswerPayload{
		RunID: link.RunID, Project: link.ProjectID, Channel: workspaceConversationChannel,
		Address: conversation.ID, ConversationID: conversation.ID,
	}, run)
	thread, hasThread := matrixOriginForTurn(conversation, "matrix")
	if hasThread && thread.RoomID != "" {
		// The thread delivery never happened either — re-promise it. The
		// deterministic event id makes this a no-op when one already exists.
		if err := l.enqueueRunAnswerDelivery(ctx, conversation, link.ProjectID, link.RunID); err != nil {
			l.log.Warn("conversation task redelivery", "task", link.TaskID, "run", link.RunID, "error", err)
		}
	}
}

// CancelBackgroundTask (§11.4): the task's active run goes through the
// EXISTING run-cancellation service — a Temporal cancel, so the workflow
// stamps its own terminal run.cancelled — and the conversation link closes.
// Returns the cancelled run ids.
func (l *conversationTaskLauncher) CancelBackgroundTask(ctx context.Context, conversation workspace.Conversation, link workspace.ConversationTask, task workspace.Task) ([]string, error) {
	if l == nil || l.ws == nil {
		return nil, errors.New("task launcher is not configured")
	}
	cancelled := []string{}
	if run, err := l.ws.GetRun(ctx, link.RunID); err == nil && run.Status != "completed" && run.Status != "failed" && run.Status != "cancelled" {
		rpcCtx, cancel := context.WithTimeout(ctx, temporalRPCTimeout())
		err = l.temporal.CancelWorkflow(rpcCtx, workflowIDFor(l.sourceID, run.ProjectID, run.ID), "")
		cancel()
		if err != nil {
			return nil, err
		}
		cancelled = append(cancelled, run.ID)
		_ = l.ws.UpdateRunStatus(ctx, run.ID, "cancelled", run.Answer, run.Turns, "cancelled by the conversation owner")
	}
	if err := l.ws.FinishMatrixConversationTask(ctx, conversation.ID, task.ID, link.RunID, "cancelled"); err != nil {
		return cancelled, err
	}
	emitConversationRuntimeEvent(ctx, l.events, taskCancelled, conversation.ID, "", task.ID, link.RunID, map[string]any{"cancelled_runs": cancelled, "project_id": task.ProjectID})
	return cancelled, nil
}

// AddRunInstruction is the explicit Run Instruction (docs/conversation-runtime-
// improvement.md §3.2/§8): the ONLY way a conversation message reaches a
// running executor. The run is addressed explicitly and resolved INSIDE this
// conversation — a run of another conversation, or an unknown id, is
// ErrNotFound; a run that already finished is ErrRunNotActive («stale»), so
// the conversation agent can offer a continuation instead. Delivery rides the existing
// kernel.user_note signal: the executor drains the note at its nearest turn
// boundary under its own mandate, permissions and HITL — the instruction
// never bypasses them (§8.3). The journal event (§8.2) records the accepted
// note with its conversation/turn/message/actor/run/task context and the
// delivery outcome; "accepted" means handed to the workflow, not processed.
func (l *conversationTaskLauncher) AddRunInstruction(ctx context.Context, conversation workspace.Conversation, origin workspace.ConversationMessage, runID, text string) (RunInstructionResult, error) {
	if l == nil || l.ws == nil || l.temporal == nil {
		return RunInstructionResult{}, errors.New("task launcher is not configured")
	}
	text = strings.TrimSpace(text)
	if runID == "" || text == "" {
		return RunInstructionResult{}, errors.New("run_id and text are required")
	}
	// Server-side actor pinning (§5.2/§8.1 «Не доверять значениям, переданным
	// моделью»): the instruction speaks for the conversation owner from their
	// own message.
	if conversation.OwnerID == "" || origin.ConversationID != conversation.ID ||
		origin.SenderType != "human" || origin.SenderID != conversation.OwnerID {
		return RunInstructionResult{}, errors.New("add_run_instruction requires a message from the conversation owner")
	}
	// Resolve the run inside THIS conversation by its task link — the link is
	// the durable record that the task was requested from here.
	links, err := l.ws.ListConversationTasks(ctx, conversation.ID)
	if err != nil {
		return RunInstructionResult{}, err
	}
	run, err := l.ws.GetRun(ctx, runID)
	if errors.Is(err, workspace.ErrNotFound) {
		return RunInstructionResult{}, workspace.ErrNotFound
	}
	if err != nil {
		return RunInstructionResult{}, err
	}
	var link workspace.ConversationTask
	for _, candidate := range links {
		if candidate.TaskID == run.TaskID {
			link = candidate
			break
		}
	}
	if link.TaskID == "" {
		return RunInstructionResult{}, workspace.ErrNotFound
	}
	// The owner must still hold a writer role in the project (§8.3) — the
	// same effective-role check a run launch goes through.
	sender, err := senderUser(ctx, l.ws, conversation.OwnerID)
	if err != nil {
		return RunInstructionResult{}, err
	}
	principal, ok := l.ws.PrincipalForUser(ctx, l.log, sender.ID)
	if !ok {
		return RunInstructionResult{}, errors.New("cannot resolve the conversation owner's permissions")
	}
	effective, err := projectAccessRole(ctx, l.ws, &principal, run.ProjectID)
	if err != nil {
		return RunInstructionResult{}, err
	}
	if effective < controlplane.RoleWriter {
		return RunInstructionResult{}, errors.New("the conversation owner may not act in this project")
	}
	// Live state (the same lazy materialization the task readers use): the
	// stored row alone stays "started" forever, a finished run must read
	// stale here instead of failing at the signal.
	status := run.Status
	if l.resolveRun != nil {
		if live, lerr := l.resolveRun(ctx, run.ProjectID, runID); lerr == nil {
			status = live.Status
		}
	}
	if !liveRunStatus(status) {
		return RunInstructionResult{}, ErrRunNotActive
	}
	note := agent.UserNote{MessageID: origin.ID, Text: text, ActorID: sender.ID}
	rpcCtx, cancel := context.WithTimeout(ctx, temporalRPCTimeout())
	defer cancel()
	// The workflow drains the note at the nearest turn boundary; a terminal
	// or unknown workflow refuses here — reported as stale, never as success.
	signalErr := l.temporal.SignalWorkflow(rpcCtx, workflowIDFor(l.sourceID, run.ProjectID, runID), "", agent.UserNoteSignal, note)
	result := RunInstructionResult{RunID: runID, TaskID: run.TaskID, Status: status}
	l.journalRunInstruction(ctx, conversation, origin, link, run, text, sender.ID, signalErr)
	if signalErr != nil {
		var notFound *serviceerror.NotFound
		if errors.As(signalErr, &notFound) {
			return RunInstructionResult{}, ErrRunNotActive
		}
		return RunInstructionResult{}, signalErr
	}
	result.Accepted = true
	return result, nil
}

// journalRunInstruction records the Run Instruction in the run's journal
// (§8.2 run.user_note) — the same event the executor's note boundary writes,
// extended with the conversation trace: conversation, turn, message, actor,
// run, task, the text and the delivery outcome. Best-effort like every
// observation write: a failed enqueue never fails the instruction.
func (l *conversationTaskLauncher) journalRunInstruction(ctx context.Context, conversation workspace.Conversation, origin workspace.ConversationMessage, link workspace.ConversationTask, run workspace.Run, text, actorID string, deliveryErr error) {
	if l.events == nil {
		return
	}
	now := time.Now().UTC()
	data := map[string]any{
		"turn": 0, "actor_id": actorID, "text": text, "source": "conversation",
		"conversation_id": conversation.ID,
		"turn_id":         stableConversationMessageID("turn", conversation.ID, origin.ID),
		"message_id":      origin.ID,
		"task_id":         link.TaskID,
		"accepted_at":     now,
	}
	if deliveryErr != nil {
		data["delivery"] = "failed"
		data["delivery_error"] = deliveryErr.Error()
	} else {
		data["delivery"] = "signalled"
	}
	ev := observation.Event{
		Schema:     observation.Schema,
		EventID:    "conversation/run.user_note/" + run.ID + "/" + now.Format("20060102T150405.000000000"),
		OccurredAt: now,
		Source:     observation.Source{ID: "kernel", Integration: "temporality-conversation", Version: "1"},
		Context:    observation.Context{Run: run.ID, Actor: observation.Actor{ID: actorID, Type: "user"}},
		Type:       "run.user_note",
		Data:       data,
	}
	if err := l.events.Enqueue(ctx, ev); err != nil {
		l.log.Warn("conversation run instruction journal", "conversation", conversation.ID, "run", run.ID, "error", err)
	}
}

// RedriveStarting recovers reservations whose Temporal start was lost between
// the durable write and ExecuteWorkflow (§6.4): each 'starting' row is
// re-launched with its stable WorkflowID — a workflow that already started
// answers AlreadyStarted and the reservation simply activates. A reservation
// that cannot be continued (its task or conversation is gone, its identity no
// longer converges) flips to 'failed' with a task.failed event, never
// silently; transient errors stay 'starting' for the next scan.
func (l *conversationTaskLauncher) RedriveStarting(ctx context.Context) {
	if l == nil || l.ws == nil {
		return
	}
	links, err := l.ws.ListStartingConversationTasks(ctx, 5*time.Minute, 5)
	if err != nil {
		l.log.Warn("conversation launch recovery list", "error", err)
		return
	}
	for _, link := range links {
		task, err := l.ws.GetTask(ctx, link.TaskID)
		if errors.Is(err, workspace.ErrNotFound) {
			l.failStrandedLaunch(ctx, link, "the reserved task no longer exists")
			continue
		}
		if err != nil {
			l.log.Warn("conversation launch recovery task", "task", link.TaskID, "error", err)
			continue
		}
		conversation, err := l.ws.GetConversation(ctx, link.ConversationID)
		if errors.Is(err, workspace.ErrNotFound) {
			l.failStrandedLaunch(ctx, link, "the conversation no longer exists")
			continue
		}
		if err != nil {
			l.log.Warn("conversation launch recovery conversation", "conversation", link.ConversationID, "error", err)
			continue
		}
		origin := workspace.ConversationMessage{ID: link.OriginMessageID, ConversationID: conversation.ID, SenderType: "human", SenderID: conversation.OwnerID}
		// The deterministic identity lets the reservation path redo the whole
		// sequence: a live workflow converges on AlreadyStarted (Created=false),
		// a lost one starts for real.
		_, err = l.StartBackgroundTask(ctx, conversation, origin, StartBackgroundTaskRequest{
			Title: task.Title, Objective: task.Prompt, ProjectID: task.ProjectID,
		})
		if errors.Is(err, workspace.ErrConflict) {
			l.failStrandedLaunch(ctx, link, "the launch identity no longer converges")
			continue
		}
		if err != nil {
			l.log.Warn("conversation launch recovery", "task", link.TaskID, "run", link.RunID, "error", err)
		}
	}
}

// failStrandedLaunch closes a reservation that recovery can never complete
// (§13.2 «failed») and journals the terminal transition (§10.2) — a broken
// reservation must not spin in the recovery scan forever, and the admin must
// see WHY it died.
func (l *conversationTaskLauncher) failStrandedLaunch(ctx context.Context, link workspace.ConversationTask, reason string) {
	if err := l.ws.FinishMatrixConversationTask(ctx, link.ConversationID, link.TaskID, link.RunID, "failed"); err != nil {
		l.log.Warn("conversation launch recovery fail", "task", link.TaskID, "run", link.RunID, "error", err)
		return
	}
	l.log.Warn("conversation launch reservation failed", "task", link.TaskID, "run", link.RunID, "reason", reason)
	// Проект берём у самой задачи: stranded-резервация могла остаться от
	// разговора, который уже удалён, и другого источника проекта здесь нет.
	projectID := ""
	if task, err := l.ws.GetTask(ctx, link.TaskID); err == nil {
		projectID = task.ProjectID
	}
	emitConversationRuntimeEvent(ctx, l.events, taskFailed, link.ConversationID, "", link.TaskID, link.RunID, map[string]any{"reason": reason, "project_id": projectID})
}

// stalledResultGrace держит нормальную доставку outbox (она прилетает за
// секунды после завершения рана) вне конкуренции со свипом долечивания.
const stalledResultGrace = 10 * time.Minute

// stalledResultStore — поверхность долечивания зависших доставок (§13.3):
// список активных привязок задач, терминальная посадка линка и поверхность
// recordConversationRunResult (линк, итоговое сообщение, разговор).
type stalledResultStore interface {
	conversationRunResultStore
	ListActiveConversationTasks(context.Context, time.Duration, int) ([]workspace.ConversationTask, error)
	FinishMatrixConversationTask(context.Context, string, string, string, string) error
}

// RedeliverStalledResults — проактивная половина доставки итога (§13.3,
// дополнение к outbox): привязка задачи может остаться 'active' над
// завершённым раном, если строка run_answer потеряна (запуск до launcher,
// сбой между записью рана и постановкой обещания). Чтение §11.3 и amend
// долечивают по факту обращения, свип долечивает сам: он идёт в общем
// тикере с RedriveStarting (раз в 5 минут) — завершённые раны получают итог
// в разговор, зависшие линки закрываются и снова допускают продолжения.
func (l *conversationTaskLauncher) RedeliverStalledResults(ctx context.Context) {
	if l == nil || l.ws == nil {
		return
	}
	redeliverStalledResults(ctx, l.ws, l.resolveRun, l.log)
}

// redeliverStalledResults — пакетная форма свипа под узкий фейк в тестах:
// любые неопределённости линк не трогают (живой ран, временный сбой
// резолвера), терминальные — долечиваются тем же recordConversationRunResult,
// что и обычная доставка.
func redeliverStalledResults(ctx context.Context, store stalledResultStore, resolveRun func(context.Context, string, string) (workspace.Run, error), log *slog.Logger) {
	if resolveRun == nil {
		return
	}
	links, err := store.ListActiveConversationTasks(ctx, stalledResultGrace, 10)
	if err != nil {
		log.Warn("conversation stalled results list", "error", err)
		return
	}
	for _, link := range links {
		if link.RunID == "" || link.ProjectID == "" {
			continue
		}
		run, err := resolveRun(ctx, link.ProjectID, link.RunID)
		if errors.Is(err, workspace.ErrNotFound) {
			// Запуск умер до записи рана: честный терминальный статус вместо
			// вечного 'active' — та же оценка, что у outbox-доставки.
			if err := store.FinishMatrixConversationTask(ctx, link.ConversationID, link.TaskID, link.RunID, "failed"); err != nil {
				log.Warn("conversation stalled result settle", "task", link.TaskID, "run", link.RunID, "error", err)
			}
			continue
		}
		if err != nil || liveRunStatus(run.Status) {
			continue
		}
		recordConversationRunResult(ctx, store, log, runAnswerPayload{
			RunID: link.RunID, Project: link.ProjectID, Channel: workspaceConversationChannel,
			Address: link.ConversationID, ConversationID: link.ConversationID,
		}, run)
	}
}
