package main

// Инструменты ассистентского хода (docs/conversational-runtime.md, режим
// «собеседник-ассистент»): всё, что не явный пинок и не продолжение активной
// работы, едет сюда — быстрый ход lead-модели с настоящими инструментами.
// Контракт режима: сайд-эффекты только в личном Work OS владельца разговора
// (задачи и тайм-блоки), запуск длинной проектной работы — только через
// явное действие пользователя (веб — карточка DISPATCH_TASK с кнопкой
// «Отправить как задачу», каналы — явная реплика «запусти …», которую
// детерминистский уровень каскада ведёт в интейк-ран).
//
// Бюджет свой (assistantTool*): тир возит настоящие записи (create_task,
// create_task_block, create_meeting в EWS, notify_human), а фазовый бюджет
// лёгкого яруса отсчитывается от старта фазы ВКЛЮЧАЯ латентность модели —
// один медленный вызов LLM съедал 4с ещё до записи («посмотрела расписание,
// но забронировать не успела», 2026-12-04).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

// conversationAssistantDirective — контракт ассистентского хода (docs/
// conversational-runtime-refactoring.md §4.3): Lead сам выбирает способ
// исполнения — ответ, инструменты, уточнение или эскалация через
// start_background_task (единственная штатная точка перехода в Task Runtime,
// §5). Семантический роутинг упразднён: глаголы и активные задачи не
// определяют маршрут; отдельное подтверждение запуска не требуется (§1.1).
const conversationAssistantDirective = "You are the assistant mode of this conversation: a fast companion turn with real tools. You decide how to execute each request. Tools: my_day (the user's day plan), find_slot (meeting slots across calendars — colleague data is busy intervals only), create_meeting (writes the owner's own connected calendar only, no invitations are sent to other people), create_task / create_task_block (personal work OS — these writes are real and scoped to the conversation owner), notify_human (one-way notification to a named colleague — show the recipient and text in the chat first, set confirmed=true only after an explicit yes), knowledge/workspace lookups when a project is bound, and start_background_task — the ONE way to launch substantial project work (research, implementation, investigation, audit) in the Task Runtime. Rules: (1) Understand the intent first: «давай обсудим, как исследовать этот модуль» is a conversation, «исследуй этот модуль» is an assignment — do not treat every sentence about work as an assignment. (2) Do not ask unnecessary questions: if the goal, project and constraints are clear, act; ask only about missing essentials. (3) Never promise instead of doing: for long-running work call start_background_task and confirm the launch only after the tool returned the reserved Task/Run identifiers. (4) Active tasks never capture new messages — a new message is its own request, addressed to a task only by an explicit reference. (5) Never escalate ordinary questions, discussions, short lookups or personal operations into background tasks. (6) Finish short operations completely: if the user also asked to create the calendar event and all data is known, create it in the same turn. Escalation project: the project the user named → the project bound to the conversation → the single available project → ask the user; never guess, never default to the first project. Honest contract: report only actions you actually took with tools in this turn."

// conversationAssistantChannelDirective — канальный вариант (matrix и др.):
// тот же контракт §4.3 и тот же start_background_task — единая семантика
// каналов (§12.5): запуск не требует отдельной реплики «запусти», а
// подтверждение приходит тем же разговором после резервирования задачи.
const conversationAssistantChannelDirective = "You are the assistant mode of this conversation: a fast companion turn with real tools. You decide how to execute each request. Tools: my_day (the user's day plan), find_slot (meeting slots across calendars — colleague data is busy intervals only), create_meeting (writes the owner's own connected calendar only, no invitations are sent to other people), create_task / create_task_block (personal work OS — these writes are real and scoped to the conversation owner), notify_human (one-way notification to a named colleague — propose recipient and text in the chat and send only after the user explicitly agrees), knowledge/workspace lookups when a project is bound, and start_background_task — the ONE way to launch substantial project work (research, implementation, investigation, audit) in the Task Runtime. Rules: (1) Understand the intent first: discussion is a conversation, an explicit assignment is work. (2) Do not ask unnecessary questions — act when the goal, project and constraints are clear. (3) Never promise instead of doing: call start_background_task for long-running work and confirm the launch only after the tool returned the reserved Task/Run identifiers. (4) Active tasks never capture new messages. (5) Never escalate ordinary questions, discussions, short lookups or personal operations. (6) Finish short operations completely. Escalation project: the project the user named → the project bound to the conversation → the single available project → ask the user; never guess. Honest contract: report only actions you actually took with tools in this turn."

// assistantKnowledgeProjectCap bounds the projectless knowledge sweep: the
// hints endpoint is project-scoped, so a projectless query walks the owner's
// visible projects. Пять проектов — потолок, чтобы ход оставался быстрым.
const assistantKnowledgeProjectCap = 5

// Собственный бюджет ассистентского тира: lookup→write цепочка (my_day →
// find_slot → create_meeting) плюс повтор после неудачной записи не влезали
// в два раунда read-only яруса, а потолок 2с на тул рвал запись в EWS.
const (
	assistantToolBudget = 45 * time.Second
	assistantToolTimeout = 8 * time.Second
	assistantToolRounds = 5
)

var assistantToolLimits = directToolLimits{phase: assistantToolBudget, timeout: assistantToolTimeout, rounds: assistantToolRounds}

// buildConversationAssistantTools wires the assistant tier for one turn.
// Personal tools ride without a project (scope = conversation owner); the
// knowledge/workspace/task tools follow the bound project, and knowledge
// without a project sweeps the owner's visible projects.
func buildConversationAssistantTools(activities *kernelagent.Activities, store *workspace.Store, conversation workspace.Conversation, projectID string, origin workspace.ConversationMessage, launcher backgroundTaskStarter) []directTool {
	if store == nil || conversation.OwnerID == "" {
		return nil
	}
	tools := append(buildConversationMyDayTools(store, conversation),
		buildAssistantStartBackgroundTaskTool(launcher, conversation, origin),
		buildAssistantGetTaskDetailsTool(store, conversation),
		buildAssistantAmendBackgroundTaskTool(launcher, conversation, origin),
		buildAssistantCancelBackgroundTaskTool(store, launcher, conversation),
		buildAssistantCreateTaskTool(store, conversation),
		buildAssistantCreateTaskBlockTool(store, conversation),
		buildAssistantFindSlotTool(store, conversation),
	)
	if engine := calendarSyncDefault.Load(); engine != nil {
		tools = append(tools, buildAssistantCreateMeetingTool(engine.CreateCalendarEvent, conversation))
	}
	if activities != nil {
		tools = append(tools, buildAssistantNotifyTool(store, conversation, projectID, activities.NotifyChannel))
		if projectID == "" {
			tools = append(tools, buildAssistantProjectlessKnowledgeTool(activities, store, conversation))
			return tools
		}
	} else if projectID == "" {
		return tools
	}
	deps := directToolDeps{
		knowledgeSearch: func(ctx context.Context, query string) (string, error) {
			hints, err := activities.KnowledgeHints(ctx, kernelagent.HintRequest{
				Project: projectID, RunID: "conversation-assistant", TaskID: conversation.ID,
				ActorID: conversation.OwnerID, Query: query, Trigger: "conversation.assistant",
			})
			if err != nil {
				return "", err
			}
			return formatDirectKnowledgeHints(hints), nil
		},
		taskStatus: func(ctx context.Context) (string, error) {
			tasks, err := store.ListConversationTasks(ctx, conversation.ID)
			if err != nil {
				return "", err
			}
			return formatConversationTaskStatus(tasks, func(ctx context.Context, taskID string) (string, error) {
				task, err := store.GetTask(ctx, taskID)
				if err != nil {
					return "", err
				}
				return task.Title, nil
			}), nil
		},
	}
	if root := directWorkspaceRoot(activities.Sandbox, projectID); root != "" {
		deps.workspaceSearch = func(ctx context.Context, pattern, glob string) (string, error) {
			return runDirectWorkspaceSearch(ctx, root, pattern, glob)
		}
		deps.workspaceRead = func(ctx context.Context, path string) (string, error) {
			return runDirectWorkspaceRead(ctx, root, path)
		}
	}
	return append(tools, buildDirectTools(deps)...)
}

// buildAssistantStartBackgroundTaskTool is the ONE standard escalation from
// conversational execution into the Task Runtime (docs/conversational-
// runtime-refactoring.md §5): the Lead proposes the work, the
// ConversationTaskLauncher owns identity, permissions and policy. The
// conversation/origin context is captured SERVER-side at build time — the
// model never supplies it (§5.2), so a prompt injection cannot redirect a
// launch into someone else's conversation.
func buildAssistantStartBackgroundTaskTool(starter backgroundTaskStarter, conversation workspace.Conversation, origin workspace.ConversationMessage) directTool {
	return directTool{
		def: llm.ToolDef{
			Name: "start_background_task",
			Description: "Start substantial project work in the existing Task Runtime. Use when the user explicitly asks you to perform research, implementation, investigation, audit, or another task requiring independent multi-step execution. Do not use for discussion, brainstorming, short lookups, or personal Work OS tasks.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title":               map[string]any{"type": "string"},
					"objective":           map[string]any{"type": "string"},
					"project_id":          map[string]any{"type": "string"},
					"acceptance_criteria": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"constraints":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"context_refs": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":       "object",
							"properties": map[string]any{"type": map[string]any{"type": "string"}, "id": map[string]any{"type": "string"}},
							"required":   []string{"type", "id"},
						},
					},
					"parent_task_id": map[string]any{"type": "string"},
				},
				"required": []string{"title", "objective"},
			},
		},
		run: func(ctx context.Context, args map[string]any) (string, error) {
			if starter == nil {
				return "", errors.New("task launching is not configured")
			}
			request := StartBackgroundTaskRequest{
				Title:        strings.TrimSpace(directToolArgString(args, "title")),
				Objective:    strings.TrimSpace(directToolArgString(args, "objective")),
				ProjectID:    strings.TrimSpace(directToolArgString(args, "project_id")),
				ParentTaskID: strings.TrimSpace(directToolArgString(args, "parent_task_id")),
			}
			if request.Title == "" || request.Objective == "" {
				return "", errors.New("title and objective are required")
			}
			for _, key := range []string{"acceptance_criteria", "constraints"} {
				if list, ok := args[key].([]any); ok {
					for _, entry := range list {
						if s := strings.TrimSpace(fmt.Sprint(entry)); s != "" {
							if key == "acceptance_criteria" {
								request.AcceptanceCriteria = append(request.AcceptanceCriteria, s)
							} else {
								request.Constraints = append(request.Constraints, s)
							}
						}
					}
				}
			}
			if list, ok := args["context_refs"].([]any); ok {
				for _, entry := range list {
					object, _ := entry.(map[string]any)
					ref := startBackgroundTaskRef{Type: strings.TrimSpace(fmt.Sprint(object["type"])), ID: strings.TrimSpace(fmt.Sprint(object["id"]))}
					if ref.Type != "" && ref.ID != "" && ref.Type != "<nil>" && ref.ID != "<nil>" {
						request.ContextRefs = append(request.ContextRefs, ref)
					}
				}
			}
			result, err := starter.StartBackgroundTask(ctx, conversation, origin, request)
			if err != nil {
				return "", err
			}
			encoded, _ := json.Marshal(result)
			return string(encoded), nil
		},
	}
}

// buildAssistantGetTaskDetailsTool reads one background task of THIS
// conversation by explicit Task Reference (docs/conversational-runtime-
// refactoring.md §7.2/§7.3, §9.2): the server resolves the reference inside
// the conversation — there is no «the current task» default and no guessing.
func buildAssistantGetTaskDetailsTool(store conversationTaskStore, conversation workspace.Conversation) directTool {
	return directTool{
		def: llm.ToolDef{
			Name:        "get_task_details",
			Description: "Read one background task of THIS conversation by its explicit task reference: status, active run and the delivered result. task_status lists the conversation's tasks; this reads exactly one.",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"task_id": map[string]any{"type": "string"}},
				"required":   []string{"task_id"},
			},
		},
		run: func(ctx context.Context, args map[string]any) (string, error) {
			taskID := strings.TrimSpace(directToolArgString(args, "task_id"))
			if taskID == "" {
				return "", errors.New("task_id is required")
			}
			link, task, err := resolveConversationTask(ctx, store, conversation.ID, taskID)
			if err != nil {
				return "", err
			}
			detail := conversationTaskDetail{
				TaskID: task.ID, RunID: link.RunID, ProjectID: task.ProjectID,
				OriginMessage: link.OriginMessageID, Title: task.Title,
				Status: link.Status, CreatedAt: link.CreatedAt.Format(time.RFC3339),
			}
			if link.CompletedAt != nil {
				detail.CompletedAt = link.CompletedAt.Format(time.RFC3339)
			}
			if run, runErr := store.GetRun(ctx, link.RunID); runErr == nil {
				detail.RunStatus = run.Status
				detail.Answer = run.Answer
			}
			encoded, _ := json.Marshal(detail)
			return string(encoded), nil
		},
	}
}

// buildAssistantAmendBackgroundTaskTool passes a change to an already running
// task (§7.4): a follow-up run on the SAME task through the launcher's
// continuation path — never a new task and never a hijack of another one.
// The conversation and the origin are server-pinned at build time (§5.2).
func buildAssistantAmendBackgroundTaskTool(launcher backgroundTaskStarter, conversation workspace.Conversation, origin workspace.ConversationMessage) directTool {
	return directTool{
		def: llm.ToolDef{
			Name:        "amend_background_task",
			Description: "Pass a change or addition to an already running background task of THIS conversation: a follow-up run on the same task. Requires the explicit task reference; the instruction is the user's request in their own words.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id":     map[string]any{"type": "string"},
					"instruction": map[string]any{"type": "string"},
				},
				"required": []string{"task_id", "instruction"},
			},
		},
		run: func(ctx context.Context, args map[string]any) (string, error) {
			if launcher == nil {
				return "", errors.New("task control is not configured")
			}
			taskID := strings.TrimSpace(directToolArgString(args, "task_id"))
			instruction := strings.TrimSpace(directToolArgString(args, "instruction"))
			if taskID == "" || instruction == "" {
				return "", errors.New("task_id and instruction are required")
			}
			result, err := launcher.AmendBackgroundTask(ctx, conversation, origin, taskID, instruction)
			if err != nil {
				return "", err
			}
			encoded, _ := json.Marshal(result)
			return string(encoded), nil
		},
	}
}

// buildAssistantCancelBackgroundTaskTool cancels one background task of THIS
// conversation (§9.2): explicit Task Reference plus the launcher's existing
// cancellation service — the same path the HTTP surface uses.
func buildAssistantCancelBackgroundTaskTool(store conversationTaskStore, launcher backgroundTaskStarter, conversation workspace.Conversation) directTool {
	return directTool{
		def: llm.ToolDef{
			Name:        "cancel_background_task",
			Description: "Cancel one background task of THIS conversation by its explicit task reference. Use only when the user explicitly asks to stop that exact task; an ambiguous request is a question, not a cancellation.",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"task_id": map[string]any{"type": "string"}},
				"required":   []string{"task_id"},
			},
		},
		run: func(ctx context.Context, args map[string]any) (string, error) {
			if launcher == nil {
				return "", errors.New("task control is not configured")
			}
			taskID := strings.TrimSpace(directToolArgString(args, "task_id"))
			if taskID == "" {
				return "", errors.New("task_id is required")
			}
			link, task, err := resolveConversationTask(ctx, store, conversation.ID, taskID)
			if err != nil {
				return "", err
			}
			cancelled, err := launcher.CancelBackgroundTask(ctx, conversation, link, task)
			if err != nil {
				return "", err
			}
			encoded, _ := json.Marshal(map[string]any{"cancelled_runs": cancelled})
			return string(encoded), nil
		},
	}
}

// buildAssistantProjectlessKnowledgeTool searches the knowledge bases of the
// owner's visible projects and labels every section with its project — the
// assistant must answer «где вообще искать» even in a thread with no project
// bound. Отдельные проекты с ошибкой пропускаются, не роняя весь поиск.
func buildAssistantProjectlessKnowledgeTool(activities *kernelagent.Activities, store *workspace.Store, conversation workspace.Conversation) directTool {
	return directTool{
		def: llm.ToolDef{
			Name:        "knowledge_search",
			Description: "Search knowledge bases of the projects visible to the user: confirmed facts, decisions, policies, lessons. Results are grouped by project with their current state.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "What to look for, in the user's wording or better"},
				},
				"required": []string{"query"},
			},
		},
		run: func(ctx context.Context, args map[string]any) (string, error) {
			query, _ := args["query"].(string)
			if strings.TrimSpace(query) == "" {
				return "", fmt.Errorf("query is required")
			}
			projects, err := matrixVisibleProjects(ctx, store, conversation.OwnerID)
			if err != nil {
				return "", err
			}
			if len(projects) == 0 {
				return "no visible projects: the knowledge base is project-scoped", nil
			}
			if len(projects) > assistantKnowledgeProjectCap {
				projects = projects[:assistantKnowledgeProjectCap]
			}
			var b strings.Builder
			found := 0
			for _, project := range projects {
				hints, err := activities.KnowledgeHints(ctx, kernelagent.HintRequest{
					Project: project.ID, RunID: "conversation-assistant", TaskID: conversation.ID,
					ActorID: conversation.OwnerID, Query: query, Trigger: "conversation.assistant",
				})
				if err != nil {
					continue
				}
				if len(hints) == 0 {
					continue
				}
				b.WriteString("project " + project.Name + " (" + project.ID + "):\n")
				b.WriteString(formatDirectKnowledgeHints(hints))
				b.WriteString("\n")
				found += len(hints)
			}
			if found == 0 {
				return "no matching knowledge entries in the visible projects", nil
			}
			out := strings.TrimSpace(b.String())
			if len(out) > directToolResultCap {
				out = out[:directToolResultCap]
			}
			return out, nil
		},
	}
}

// buildAssistantCreateTaskTool records a personal work task for the
// conversation owner. Это настоящий сайд-эффект личного Work OS: тул пишет
// строку work_task и событие task.created — то же, что POST /v1/dashboard/tasks,
// но со скоупом владельца разговора и без участников/ожиданий.
func buildAssistantCreateTaskTool(store *workspace.Store, conversation workspace.Conversation) directTool {
	return directTool{
		def: llm.ToolDef{
			Name:        "create_task",
			Description: "Record a personal work task in the user's own work OS (real write, scoped to the conversation owner). Use for small personal asks («запиши: позвонить X»); do NOT use it to start project work — propose that instead.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title":             map[string]any{"type": "string", "description": "Short imperative title"},
					"description":       map[string]any{"type": "string", "description": "Optional details"},
					"deadline":          map[string]any{"type": "string", "description": "Optional deadline: YYYY-MM-DD or RFC3339"},
					"deadline_type":     map[string]any{"type": "string", "description": "Optional: hard | target | suggested (default target when a deadline is given)"},
					"priority":          map[string]any{"type": "string", "description": "Optional: low | medium | high | critical (default medium)"},
					"project_id":        map[string]any{"type": "string", "description": "Optional project link"},
					"estimated_minutes": map[string]any{"type": "integer", "description": "Optional size estimate"},
				},
				"required": []string{"title"},
			},
		},
		run: func(ctx context.Context, args map[string]any) (string, error) {
			title := strings.TrimSpace(stringArg(args, "title"))
			if title == "" {
				return "", fmt.Errorf("title is required")
			}
			owner := conversation.OwnerID
			task := &workspace.WorkTask{
				ID: "task-" + shortID(), Status: workspace.WorkStatusReady, Priority: "medium",
				OwnerID: owner, CreatedBy: owner,
				Tags: []string{}, ContextRefs: []workspace.WorkContextRef{}, SourceRefs: []workspace.WorkContextRef{},
			}
			task.Title = workTruncate(title, 200)
			task.Description = workTruncate(stringArg(args, "description"), workCapIntent)
			if raw := strings.TrimSpace(stringArg(args, "deadline")); raw != "" {
				deadline, err := parseWorkTimeValue(raw, true)
				if err != nil {
					return "", fmt.Errorf("deadline: %v", err)
				}
				if deadline == nil {
					return "", fmt.Errorf("deadline: пустая дата")
				}
				task.Deadline = deadline
				task.DeadlineType = "target"
				if t := strings.TrimSpace(stringArg(args, "deadline_type")); t != "" {
					task.DeadlineType = t
				}
			}
			if p := strings.TrimSpace(stringArg(args, "priority")); p != "" {
				task.Priority = p
			}
			if projectID := strings.TrimSpace(stringArg(args, "project_id")); projectID != "" {
				if _, err := store.GetProject(ctx, projectID); err != nil {
					return "", fmt.Errorf("project %q not found", projectID)
				}
				task.ProjectID = projectID
			}
			if minutes, ok := args["estimated_minutes"].(float64); ok && minutes > 0 {
				estimate := int(minutes)
				task.EstimatedMinutes = &estimate
			}
			if err := store.CreateWorkTask(ctx, task); err != nil {
				return "", err
			}
			raw, _ := json.Marshal(map[string]any{"title": task.Title, "source": "assistant"})
			_ = store.RecordWorkTaskEvent(ctx, &workspace.WorkTaskEvent{TaskID: task.ID, Actor: owner, Kind: "task.created", Payload: raw})
			_ = store.RecordAccessAudit(ctx, owner, "work_task.created", "work_task", task.ID, map[string]any{"title": task.Title, "source": "assistant"})
			return fmt.Sprintf("task created: %s «%s» (status ready, priority %s)", task.ID, task.Title, task.Priority), nil
		},
	}
}

// buildAssistantCreateTaskBlockTool schedules one of the owner's tasks into a
// time slot. Зеркалит контракт POST /v1/dashboard/tasks/{id}/blocks: окно,
// кап блоков, запись блока и синхронизацию расписания задачи (Ready →
// scheduled, §7.2).
func buildAssistantCreateTaskBlockTool(store *workspace.Store, conversation workspace.Conversation) directTool {
	return directTool{
		def: llm.ToolDef{
			Name:        "create_task_block",
			Description: "Schedule one of the user's own work tasks into a time slot of their day plan (real write). Look up my_day first to find a free slot; start/end are RFC3339 with the user's timezone offset.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": map[string]any{"type": "string", "description": "The work task id, e.g. task-…"},
					"start":   map[string]any{"type": "string", "description": "RFC3339 with offset, e.g. 2026-12-04T14:00:00+05:00"},
					"end":     map[string]any{"type": "string", "description": "RFC3339 with offset, after start, no more than 24h"},
					"kind":    map[string]any{"type": "string", "description": "Optional: task (default) | focus | buffer | meeting"},
					"note":    map[string]any{"type": "string", "description": "Optional short note"},
				},
				"required": []string{"task_id", "start", "end"},
			},
		},
		run: func(ctx context.Context, args map[string]any) (string, error) {
			taskID := strings.TrimSpace(stringArg(args, "task_id"))
			if taskID == "" {
				return "", fmt.Errorf("task_id is required")
			}
			start, end, err := workBlockWindow(stringArg(args, "start"), stringArg(args, "end"))
			if err != nil {
				return "", err
			}
			owner := conversation.OwnerID
			task, err := store.GetWorkTask(ctx, taskID)
			if err != nil {
				return "", fmt.Errorf("task %q not found", taskID)
			}
			if task.OwnerID != owner && task.CreatedBy != owner {
				return "", fmt.Errorf("task %q belongs to another user", taskID)
			}
			existing, err := store.ListWorkTaskBlocks(ctx, task.ID)
			if err != nil {
				return "", err
			}
			if len(existing) >= workBlockMaxPerTask {
				return "", fmt.Errorf("не больше %d блоков на задачу", workBlockMaxPerTask)
			}
			block := &workspace.WorkTaskBlock{
				ID: "blk-" + shortID(), TaskID: task.ID, Start: start, End: end,
				Kind: workspace.NormalizeWorkBlockKind(stringArg(args, "kind")),
				Note: workTruncate(stringArg(args, "note"), workCapValue), CreatedBy: owner,
			}
			if err := store.CreateWorkTaskBlock(ctx, block); err != nil {
				return "", err
			}
			// Зеркало расписания (§7.2), как syncTaskScheduleMirror: первый блок
			// во времени — источник; Ready переезжает в scheduled.
			blocks, err := store.ListWorkTaskBlocks(ctx, task.ID)
			if err == nil && len(blocks) > 0 {
				firstStart, firstEnd := blocks[0].Start.UTC(), blocks[0].End.UTC()
				task.ScheduledStart, task.ScheduledEnd = &firstStart, &firstEnd
				if task.Status == workspace.WorkStatusReady {
					task.Status = workspace.WorkStatusScheduled
				}
				if err := store.UpdateWorkTask(ctx, task); err != nil {
					return "", err
				}
			}
			return fmt.Sprintf("scheduled: «%s» %s–%s (%s)", task.Title,
				block.Start.Format("02.01 15:04"), block.End.Format("15:04 MST"), block.ID), nil
		},
	}
}

// stringArg reads a string tool argument; JSON numbers/bools degrade to "".
func stringArg(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

// assistantDirectiveSelected reports whether the turn must run in assistant
// mode (the directives list carries one of the assistant contracts).
func assistantDirectiveSelected(directives []string) bool {
	for _, directive := range directives {
		if directive == conversationAssistantDirective || directive == conversationAssistantChannelDirective {
			return true
		}
	}
	return false
}
