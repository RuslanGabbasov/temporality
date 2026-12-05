package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/quota"
	"github.com/temporality-project/temporality/workspace"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
)

func matrixContinuationRunID(taskID, messageID string) string {
	return taskID + "-run-" + stableConversationKey(messageID)
}

// В контекст треда попадают только ссылки и метаданные сохранённых вложений.
func matrixTranscriptFiles(raw json.RawMessage) json.RawMessage {
	var files []agent.InboundFile
	if json.Unmarshal(raw, &files) != nil || len(files) == 0 {
		return nil
	}
	return raw
}

func matrixMessageWithFiles(message workspace.ConversationMessage) string {
	text := conversationMessageText(message.Content)
	if files := matrixTranscriptFiles(message.Attachments); len(files) != 0 {
		text += "\nВложения (JSON): " + string(files)
	}
	return text
}

func (r *intakeRunner) matrixTaskStarter(quotas *quota.Limiter) func(context.Context, workspace.Conversation, workspace.Project, []workspace.ConversationMessage, int64) (string, bool, error) {
	return func(ctx context.Context, conversation workspace.Conversation, project workspace.Project, history []workspace.ConversationMessage, originSequence int64) (string, bool, error) {
		return r.startMatrixTask(ctx, quotas, conversation, project, history, originSequence)
	}
}

func (r *intakeRunner) startMatrixTask(ctx context.Context, quotas *quota.Limiter, conversation workspace.Conversation, project workspace.Project, history []workspace.ConversationMessage, originSequence int64) (string, bool, error) {
	// Владелец и исходное сообщение берутся из текущего хода. Модель может предложить только название проекта.
	thread, ok := matrixOriginForTurn(conversation, "matrix")
	if !ok || len(history) == 0 {
		return "", false, errors.New("start_task requires a Matrix conversation turn")
	}
	current := history[len(history)-1]
	origin := current
	if originSequence > 0 {
		origin = workspace.ConversationMessage{}
		for _, message := range history {
			if message.Sequence == originSequence {
				origin = message
				break
			}
		}
	}
	if conversation.OwnerID == "" || current.SenderType != "human" || current.SenderID != conversation.OwnerID ||
		origin.SenderType != "human" || origin.SenderID != conversation.OwnerID {
		return "", false, errors.New("start_task requires a request from the conversation owner")
	}
	taskID := "matrix-task-" + stableConversationKey(conversation.ID, origin.ID)
	runID := taskID + "-run"
	var amendRunID string
	var previous workspace.Run
	var originalTask workspace.Task
	var selection matrixProjectSelection
	_ = json.Unmarshal(conversation.Metadata, &selection)
	if selection.ProjectID != "" {
		tasks, err := r.ws.ListConversationTasks(ctx, conversation.ID)
		if err != nil {
			return "", false, err
		}
		// Multi-task conversations (docs/conversational-runtime-refactoring.md
		// §6.5): the continuation targets the task of the SELECTED project —
		// the «exactly one task per conversation» restriction is gone; two
		// tasks of the same project stay ambiguous on purpose.
		var link *workspace.ConversationTask
		for i := range tasks {
			if selection.ProjectID == project.ID && tasks[i].ProjectID == project.ID {
				if link != nil {
					return "", false, workspace.ErrConflict
				}
				link = &tasks[i]
			}
		}
		if link == nil {
			return "", false, workspace.ErrConflict
		}
		taskID = link.TaskID
		runID = matrixContinuationRunID(taskID, current.ID)
		if link.RunID == runID {
			var saved struct {
				AmendRunID string `json:"amend_run_id"`
			}
			if err := json.Unmarshal(current.Metadata, &saved); err != nil {
				return "", false, err
			}
			amendRunID = saved.AmendRunID
		} else if workspace.CanContinueMatrixTask(link.Status) {
			amendRunID = link.RunID
		}
		if amendRunID == "" {
			return "Продолжение доступно после доставки итога предыдущего запуска.", false, nil
		}
		previous, err = r.ws.GetRun(ctx, amendRunID)
		if err != nil {
			return "", false, err
		}
		if previous.TaskID != taskID || previous.ProjectID != project.ID {
			return "", false, workspace.ErrConflict
		}
		originalTask, err = r.ws.GetTask(ctx, taskID)
		if err != nil {
			return "", false, err
		}
	}
	var metadata struct {
		MatrixSender string `json:"matrix_sender"`
	}
	if err := json.Unmarshal(origin.Metadata, &metadata); err != nil || metadata.MatrixSender == "" {
		return "", false, errors.New("start_task requires a saved Matrix sender")
	}
	queueResult := func() error {
		if err := r.ws.ActivateMatrixConversationTask(ctx, conversation.ID, taskID, runID); err != nil {
			return err
		}
		return r.enqueueMatrixTaskResult(ctx, conversation, thread, metadata.MatrixSender, project.ID, runID)
	}
	confirmation := fmt.Sprintf("Задача запущена в проекте «%s».", project.Name)
	if amendRunID != "" {
		confirmation = fmt.Sprintf("Продолжение задачи запущено в проекте «%s».", project.Name)
	}
	existing, err := r.ws.GetRun(ctx, runID)
	if err == nil {
		if existing.TaskID != taskID || existing.ProjectID != project.ID {
			return "", false, workspace.ErrConflict
		}
		return confirmation, true, queueResult()
	}
	if !errors.Is(err, workspace.ErrNotFound) {
		return "", false, err
	}
	visible, err := matrixVisibleProjects(ctx, r.ws, conversation.OwnerID)
	if err != nil {
		return "", false, err
	}
	selected := false
	for _, candidate := range visible {
		if candidate.ID == project.ID {
			project, selected = candidate, true
			break
		}
	}
	if !selected || !project.IntakeEnabled {
		return "Проект недоступен или в нём отключён запуск задач из каналов.", false, nil
	}
	sender, err := senderUser(ctx, r.ws, conversation.OwnerID)
	if err != nil {
		return "", false, err
	}
	principal, ok := r.ws.PrincipalForUser(ctx, r.log, sender.ID)
	if !ok {
		return "Не удалось подтвердить права владельца треда.", false, nil
	}
	units, err := r.ws.ProjectOrgUnits(ctx, project.ID)
	if err != nil {
		return "", false, err
	}
	policy, _, err := r.ws.EffectivePolicy(ctx, append(units, sender.OrgUnitID)...)
	if err != nil {
		return "", false, err
	}
	if policy.IntakeMode == "deny" {
		return "Политика организации запрещает запуск задач из каналов для этого проекта.", false, nil
	}
	agentID, cfg, err := resolveRunAgent(ctx, r.ws, project.ID, previous.AgentID)
	if errors.Is(err, workspace.ErrNotFound) {
		return "В проекте нет доступного исполнителя.", false, nil
	}
	if err != nil {
		return "", false, err
	}
	request := strings.TrimSpace(conversationMessageText(origin.Content))
	if request == "" {
		return "Для запуска задачи повторите описание работы в треде.", false, nil
	}
	title := strings.Join(strings.Fields(request), " ")
	if chars := []rune(title); len(chars) > 100 {
		title = string(chars[:100]) + "…"
	}
	type transcriptEntry struct {
		ID       string          `json:"id"`
		Sequence int64           `json:"seq"`
		Role     string          `json:"role"`
		Body     string          `json:"text"`
		Files    json.RawMessage `json:"attachments,omitempty"`
	}
	transcript := make([]transcriptEntry, 0, len(history))
	messageIDs := make([]string, 0, len(history))
	// Сохраняем роли и границу снимка, а текст реплик передаём как данные JSON.
	historyExpired := false
	for _, message := range history {
		historyExpired = historyExpired || matrixBodyExpired(message.CreatedAt)
		body, files := conversationMessageText(message.Content), matrixTranscriptFiles(message.Attachments)
		if body != "" || len(files) != 0 {
			role := "assistant"
			if message.SenderType == "human" {
				role = "user"
			}
			transcript = append(transcript, transcriptEntry{ID: message.ID, Sequence: message.Sequence, Role: role, Body: body, Files: files})
			messageIDs = append(messageIDs, message.ID)
		}
	}
	snapshot, err := json.Marshal(struct {
		ThroughSeq int64             `json:"through_seq"`
		Messages   []transcriptEntry `json:"messages"`
	}{ThroughSeq: current.Sequence, Messages: transcript})
	if err != nil {
		return "", false, err
	}
	prompt := "Выполни исходную задачу владельца треда:\n" + request
	if amendRunID != "" {
		title = originalTask.Title
		prompt = "Продолжи существующую задачу «" + title + "» по последней просьбе владельца:\n" + request
		if previous.Status != "completed" || strings.TrimSpace(previous.Answer) == "" {
			prompt += "\nThe earlier attempt may have left partial work. Verify the current state before resuming or repeating any action."
		}
	}
	if historyExpired {
		prompt += "\nЧасть истории удалена по истечении 30 дней. Если для задачи не хватает деталей, запроси их у владельца."
	}
	prompt += "\n\nСохранённая переписка треда для контекста (JSON):\n" + string(snapshot)
	input := agent.RunInput{RunID: runID, Project: project.ID, TaskID: taskID, AgentID: agentID, ActorID: sender.ID, Title: title, Prompt: prompt}
	input.MatrixHumanThread = &agent.MatrixHumanThread{
		ConversationID: conversation.ID, RoomID: thread.RoomID, RootEventID: thread.RootEventID,
		BotID: thread.BotID, OwnerID: conversation.OwnerID,
	}
	applyAgentConfig(ctx, r.ws, cfg, &input)
	applyProjectModel(ctx, r.ws, project.ID, &input)
	// Проект без default-агента и default-модели даёт пустой ран-инпут: ран
	// упадёт на первом вызове модели («no model configured…») уже после того,
	// как тред пообещал запуск. Тот же UI-каскад, что у lead-less тред-turn:
	// модель супервайзера из настроек установки, .env правка не требуется.
	applySupervisorModel(ctx, r.ws, &input)
	if input.Model == "" && r.activities.Model == nil {
		return "В проекте нет модели для запуска исполнителя — задайте модель по умолчанию в настройках проекта или выберите модель супервайзера в настройках качества.", false, nil
	}
	if err := applyRunPolicy(ctx, r.ws, r.costPrices, project.ID, sender.OrgUnitID, "", &input); err != nil {
		return "Настройки проекта или политика организации не позволяют запустить исполнителя.", false, nil
	}
	role, err := authorizeRunUseFor(ctx, r.ws, &principal, &input, agentID, cfg)
	if err != nil {
		return "У владельца треда нет прав на запуск исполнителя в этом проекте.", false, nil
	}
	if err := r.activities.PrepareRun(&input); err != nil {
		return "Не удалось подготовить исполнителя с текущими настройками проекта.", false, nil
	}
	if quotas.Enabled() {
		reservation, lookupErr := r.ws.FindConversationTaskByRunID(ctx, runID)
		if lookupErr == nil && (reservation.ConversationID != conversation.ID || reservation.TaskID != taskID || reservation.ProjectID != project.ID) {
			return "", false, workspace.ErrConflict
		}
		if lookupErr != nil {
			if !errors.Is(lookupErr, workspace.ErrNotFound) {
				return "", false, lookupErr
			}
			// При восстановлении зарезервированного запуска квоту повторно не списываем.
			verdict, err := quotas.Allow(ctx, project.ID)
			if err != nil {
				return "", false, err
			}
			if !verdict.Allowed {
				return "Достигнут дневной лимит запусков для проекта.", false, nil
			}
		}
	}
	task := workspace.Task{ID: taskID, ProjectID: project.ID, AgentID: agentID, Title: title, Prompt: prompt}
	if err := r.ws.ReserveConversationTask(ctx, conversation, origin.ID, task, runID, amendRunID); err != nil {
		return "", false, err
	}
	// Ставим итог в очередь до старта workflow, чтобы пережить сбой сразу после старта.
	if err := r.enqueueMatrixTaskResult(ctx, conversation, thread, metadata.MatrixSender, project.ID, runID); err != nil {
		return "", false, err
	}
	// Повтор с тем же ID восстанавливает запись запуска после сбоя, сохраняя один workflow.
	rpcCtx, cancel := context.WithTimeout(ctx, temporalRPCTimeout())
	defer cancel()
	_, err = r.temporal.ExecuteWorkflow(rpcCtx, client.StartWorkflowOptions{
		ID: workflowIDFor(r.sourceID, project.ID, runID), TaskQueue: r.taskQueue,
		WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
	}, "AgentRun", input)
	var alreadyStarted *serviceerror.WorkflowExecutionAlreadyStarted
	if err != nil && !errors.As(err, &alreadyStarted) {
		return "", false, err
	}
	execContext := runExecContextFor(principal, &input, agentID, role)
	execContext["conversation_id"] = conversation.ID
	execContext["through_seq"] = current.Sequence
	execContext["transcript_message_ids"] = messageIDs
	if amendRunID != "" {
		execContext["amends_run"] = amendRunID
	}
	if err := r.ws.CreateRun(ctx, &workspace.Run{
		ID: runID, RunID: runID, TaskID: taskID, ProjectID: project.ID, AgentID: agentID,
		AgentVersion: input.AgentVersion, Status: "started", Model: input.Model, ExecContext: execContext,
	}); err != nil {
		existing, lookupErr := r.ws.GetRun(ctx, runID)
		if lookupErr != nil || existing.TaskID != taskID || existing.ProjectID != project.ID {
			return "", false, err
		}
	}
	return confirmation, true, queueResult()
}

func (r *intakeRunner) enqueueMatrixTaskResult(ctx context.Context, conversation workspace.Conversation, thread matrixConversationOrigin, sender, projectID, runID string) error {
	// Один идентификатор связывает итог запуска с записью outbox и транзакцией Matrix.
	eventID := "matrix-task-result-" + runID
	payload, err := json.Marshal(runAnswerPayload{
		RunID: runID, Project: projectID, Channel: "matrix", Address: thread.RoomID, ConversationID: conversation.ID,
		MatrixReply: &conversationMessagePayload{
			Channel: "matrix", Address: thread.RoomID, Thread: thread.RootEventID,
			MatrixBotID: thread.BotID, MatrixOwnerID: conversation.OwnerID, MatrixSender: sender, MatrixTransactionID: eventID,
		},
	})
	if err != nil {
		return err
	}
	return r.ws.EnqueueConversationOutboxEvent(ctx, &workspace.ConversationOutboxEvent{
		ID: eventID, OrganizationID: conversation.OrganizationID, ConversationID: conversation.ID,
		EventType: workspace.OutboxRunAnswer, Payload: payload,
	})
}

// applySupervisorModel fills an executor run's model from the installation's
// supervisor (judge) settings — the same UI-configured fallback the lead-less
// thread turn uses. Agent and project defaults win; the provider pin rides
// along only when the input does not already carry one, so a judge model
// resolved by name keeps CallModel's own provider lookup.
func applySupervisorModel(ctx context.Context, ws conversationJudgeConfigStore, input *agent.RunInput) {
	if input.Model != "" {
		return
	}
	judge, err := ws.JudgeConfig(ctx)
	if err != nil {
		return
	}
	model := strings.TrimSpace(judge.Model)
	if !judge.Configured || model == "" {
		return
	}
	input.Model = model
	if input.ProviderID == "" {
		input.ProviderID = judge.ProviderID
	}
}
