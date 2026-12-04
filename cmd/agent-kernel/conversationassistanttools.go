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
	"fmt"
	"strings"
	"time"

	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

// conversationAssistantDirective — контракт ассистентского хода веб-чата
// (workspace_chat): настоящие инструменты личного Work OS, честный отчёт
// только о сделанном, предложение длинной работы маркером DISPATCH_TASK,
// который dispatcher вырезает в метаданные ответа (UI рисует кнопку диспетча).
const conversationAssistantDirective = "You are the assistant mode of this conversation: a fast companion turn with real tools. You may look up the user's day plan (my_day), find meeting slots across calendars (find_slot — colleague data is busy intervals only), schedule meetings into the user's own connected calendar (create_meeting — writes the owner's calendar only, no invitations are sent to other people), record personal work tasks (create_task) and time blocks (create_task_block) in their personal work OS — these writes are real and scoped to the conversation owner; send a one-way notification to a named colleague (notify_human — show the recipient and text in the chat first, set confirmed=true only after an explicit yes); search knowledge and workspace when a project is bound. Honest contract: report only actions you actually took with tools in this turn, never imply that a task or background run has been started. If the request needs long-running project work (research, code changes, repository access, deployment), give your brief answer, then finish the reply with one final line `DISPATCH_TASK: <task statement>` — a self-contained description of the work to run; the user dispatches it with one click. Never use the marker for greetings, ordinary questions, or anything answerable from this conversation alone."

// conversationAssistantChannelDirective — канальный вариант (matrix и др.):
// маркер DISPATCH_TASK в доставке каналов не вырезается, поэтому предложение
// работы — текстовое, а запуск происходит только после явной реплики
// пользователя («запусти …»), которую каскад ведёт в интейк-ран.
const conversationAssistantChannelDirective = "You are the assistant mode of this conversation: a fast companion turn with real tools. You may look up the user's day plan (my_day), find meeting slots across calendars (find_slot — colleague data is busy intervals only), schedule meetings into the user's own connected calendar (create_meeting — writes the owner's calendar only, no invitations are sent to other people), record personal work tasks (create_task) and time blocks (create_task_block) in their personal work OS — these writes are real and scoped to the conversation owner; send a one-way notification to a named colleague (notify_human — propose recipient and text in the chat and send only after the user explicitly agrees); search knowledge and workspace when a project is bound. Honest contract: report only actions you actually took with tools in this turn, never imply that a task or background run has been started. If the request needs long-running project work (research, code changes, repository access, deployment), briefly describe the task you propose and ask the user to confirm with an explicit launch message (например «запусти <проект>»); the run starts only from their explicit message, never from this turn."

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
func buildConversationAssistantTools(activities *kernelagent.Activities, store *workspace.Store, conversation workspace.Conversation, projectID string) []directTool {
	if store == nil || conversation.OwnerID == "" {
		return nil
	}
	tools := append(buildConversationMyDayTools(store, conversation),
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
