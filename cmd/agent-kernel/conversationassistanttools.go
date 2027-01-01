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
// conversation-runtime-improvement.md §5/§6): агент разговора (какой бы агент
// ни был привязан к Conversation) отвечает в разговоре,
// читает данные и единственным своим побочным эффектом создаёт поручения в
// Task Runtime через launcher. Прямые записи (create_task, create_task_block,
// create_meeting, notify_human, файлы, репозиторий) из разговора убраны (§5.2)
// — такая работа едет коротким Run. Три операции с исполнителем различны и
// никогда не подменяют друг друга (§6.1): новое поручение — start_background_task
// (новая Task + Run); дополнение к РАБОТАЮЩЕМУ исполнителю — add_run_instruction
// (только явный run_id); продолжение ЗАВЕРШЁННОЙ задачи — continue_background_task
// (новый Run той же Task). Обычное сообщение адресата не имеет (§4.1/§6.3).
const conversationAssistantDirective = "You are the assistant mode of this conversation: a fast companion turn with real tools. Read tools answer questions here; Task Runtime tools are the ONLY way to change anything. Rules: (1) Understand the intent first: «давай обсудим, как исследовать этот модуль» is a conversation, «исследуй этот модуль» is an assignment. An assignment is already the ORDER to start: work verbs (сделай, доделай, почини, исследуй, подготовь, выпусти…) and terse go-aheads over work discussed earlier («пуск», «давай», «поехали», «доделывай») mean START NOW in this turn — never wait for a second «go», never answer with «начать?» or «запустить?». Several independent assignments in one message are several start_background_task calls, one per assignment. (2) Call tools — never describe them: a tool call is a structured call, never prose that mimics one. «приступаю», «запускаю», «готов начать» WITHOUT the tool call is a failure of this turn, not work — the user must never have to repeat «давай» to make you act. Report a launch only from the tool's own answer (its task_id/run_id); if you have not called the tool, say so — never invent identifiers. (3) Do not ask unnecessary questions: if the goal is clear enough to begin, call start_background_task THIS turn with what is known; ask only about missing essentials without which the work cannot begin at all. (4) A message never reaches a running executor by itself: add_run_instruction needs an explicit run_id the user named; when the target is unclear, ask which one — never pick it yourself. A status question or a discussion of results is answered here from get_task_details, not by a new task. (5) Never escalate ordinary questions, discussions or short lookups into background tasks. (6) Personal operations (a task, a time block, a meeting, a notification) are NOT performed directly in the chat — hand them to start_background_task as a short operation. Honest contract: report only actions you actually took with tools in this turn."

// assistantKnowledgeProjectCap bounds the projectless knowledge sweep: the
// hints endpoint is project-scoped, so a projectless query walks the owner's
// visible projects. Пять проектов — потолок, чтобы ход оставался быстрым.
const assistantKnowledgeProjectCap = 5

// Собственный бюджет ассистентского тира: lookup→write цепочка (my_day →
// find_slot → create_meeting) плюс повтор после неудачной записи не влезали
// в два раунда read-only яруса, а потолок 2с на тул рвал запись в EWS.
const (
	assistantToolBudget  = 45 * time.Second
	assistantToolTimeout = 8 * time.Second
	// assistantToolRounds is the tool-phase cap of the assistant tier (docs/
	// conversational-runtime-refactoring.md §9.3): «чуть больше ходов» после
	// инцидента 2026-12-05 — провальный start_background_task исчерпал
	// бюджет и повторить оказалось нечем. Repair-раунды после целиком
	// провального вызова идут сверх этой цифры (см. toolRepairRounds).
	assistantToolRounds = 7
	// launchToolTimeout — бюджет одного вызова семьи запуска (start/
	// continue/add_run_instruction). Это операция, а не lookup: лаунчер пишёт
	// задачу и run, ставит доставку ответа и делает Temporal-enqueue — его
	// собственный RPC-предел (defaultTemporalRPCTimeout, 15 с) больше
	// assistantToolTimeout (8 с). Обрыв на 8-й секунде возвращал модели «the
	// lookup timed out — answer without it», и ход закрывался словами о
	// запуске, которого не было (инцидент 2026-12-30: «передаю в фоновую
	// задачу» — задача не создана).
	launchToolTimeout = 45 * time.Second
)

var assistantToolLimits = directToolLimits{phase: assistantToolBudget, timeout: assistantToolTimeout, rounds: assistantToolRounds}

// buildConversationAssistantTools wires the assistant tier for one turn.
// Personal READ tools ride without a project (scope = conversation owner); the
// knowledge/workspace/task tools follow the bound project, and knowledge
// without a project sweeps the owner's visible projects. No direct writes
// (docs/conversation-runtime-improvement.md §5.2): the only side effects are
// the Task Runtime entries through the launcher.
func buildConversationAssistantTools(activities *kernelagent.Activities, store *workspace.Store, conversation workspace.Conversation, projectID string, origin workspace.ConversationMessage, launcher backgroundTaskStarter, resolveRun func(context.Context, string, string) (workspace.Run, error)) []directTool {
	if store == nil || conversation.OwnerID == "" {
		return nil
	}
	// Каждая ветка ниже возвращает семейство запуска — заземление его
	// идентификаторов ставится на всех путях выхода разом.
	tools := armLaunchGrounding(buildConversationAssistantToolsUnarmed(activities, store, conversation, projectID, origin, launcher, resolveRun), store, conversation)
	return tools
}

func buildConversationAssistantToolsUnarmed(activities *kernelagent.Activities, store *workspace.Store, conversation workspace.Conversation, projectID string, origin workspace.ConversationMessage, launcher backgroundTaskStarter, resolveRun func(context.Context, string, string) (workspace.Run, error)) []directTool {
	tools := append(buildConversationMyDayTools(store, conversation),
		buildAssistantStartBackgroundTaskTool(launcher, conversation, origin),
		buildAssistantGetTaskDetailsTool(store, conversation, resolveRun),
		buildAssistantContinueBackgroundTaskTool(launcher, conversation, origin),
		buildAssistantAddRunInstructionTool(launcher, conversation, origin),
		buildAssistantCancelBackgroundTaskTool(store, launcher, conversation),
		buildAssistantFindSlotTool(store, conversation),
	)
	if activities != nil && projectID == "" {
		return append(tools, buildAssistantProjectlessKnowledgeTool(activities, store, conversation))
	}
	if activities == nil {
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
	tools = append(tools, buildDirectTools(deps)...)
	return tools
}

// armLaunchGrounding даёт семейству запуска заземление идентификаторов
// (launchGroundingLedger): уже существующие задачи разговора модель вправе
// упоминать в ответе — статус, обсуждение результата; всё прочее bgtask-…
// должно прийти из ответа самого инструмента в этом ходу. Список читается
// лениво и только по необходимости: один запрос в магазин за ход, и лишь
// когда проверка вообще понадобилась.
func armLaunchGrounding(tools []directTool, store *workspace.Store, conversation workspace.Conversation) []directTool {
	known := func(ctx context.Context) []string {
		tasks, err := store.ListConversationTasks(ctx, conversation.ID)
		if err != nil {
			return nil
		}
		ids := make([]string, 0, len(tasks))
		for _, task := range tasks {
			ids = append(ids, task.TaskID)
		}
		return ids
	}
	for i := range tools {
		if isLaunchTool(tools[i].def.Name) {
			tools[i].grounding = known
		}
	}
	return tools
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
		timeout: launchToolTimeout,
		def: llm.ToolDef{
			Name:        "start_background_task",
			Description: "Start substantial project work in the existing Task Runtime (research, implementation, investigation, audit — anything needing independent multi-step execution). A work assignment is already the explicit ask: launch it immediately in the same turn without asking for confirmation — «сделай/доделай/исследуй…» or a terse «пуск»/«давай» over discussed work both qualify. Do not use for discussion, brainstorming, short lookups, or personal Work OS tasks. Keep the call compact and complete: short title, one focused objective.",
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
			// The delegation intent is derived server-side from the request (§7.2):
			// a retry of the turn converges on the same reservation, a second
			// different assignment of the same turn gets its own task.
			request.DelegationIntentID = delegationIntentID(request)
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
// The run rides the same live-state merge the §11.3 API row uses: the stored
// row alone stays "started" forever, and a finished run heals its link on the
// read (buildConversationTaskDetail).
func buildAssistantGetTaskDetailsTool(store conversationTaskStore, conversation workspace.Conversation, resolveRun func(context.Context, string, string) (workspace.Run, error)) directTool {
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
			encoded, _ := json.Marshal(buildConversationTaskDetail(ctx, store, nil, conversation, link, task, resolveRun))
			return string(encoded), nil
		},
	}
}

// buildAssistantContinueBackgroundTaskTool continues a FINISHED task (docs/
// conversation-runtime-improvement.md §6.1/§6.2 «Продолжение завершённой
// задачи»): a follow-up run on the SAME task through the launcher's
// continuation path — never a new task and never a hijack of another one.
// It is NOT the way to reach a running executor: that is add_run_instruction.
// The conversation and the origin are server-pinned at build time (§5.2).
func buildAssistantContinueBackgroundTaskTool(launcher backgroundTaskStarter, conversation workspace.Conversation, origin workspace.ConversationMessage) directTool {
	return directTool{
		timeout: launchToolTimeout,
		def: llm.ToolDef{
			Name:        "continue_background_task",
			Description: "Continue a FINISHED background task of THIS conversation: starts a NEW run on the same task with the new instruction. Use it only when the user explicitly wants the completed work taken further. Do NOT use it to reach a running executor — that is add_run_instruction with the run_id. Requires the explicit task reference; the instruction is the user's request in their own words.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id":     map[string]any{"type": "string"},
					"instruction": map[string]any{"type": "string"},
				},
				"required": []string{"task_id", "instruction"},
			},
		},
		run: runContinueBackgroundTask(launcher, conversation, origin),
	}
}

// buildAssistantAmendBackgroundTaskAliasTool is the retired name of
// continue_background_task (§6.1 «Старое имя можно временно сохранить как
// совместимый псевдоним»): the same continuation path, documented as legacy.
// Remove together with the model-side mentions once no prompt asks for it.
func buildAssistantAmendBackgroundTaskAliasTool(launcher backgroundTaskStarter, conversation workspace.Conversation, origin workspace.ConversationMessage) directTool {
	return directTool{
		timeout: launchToolTimeout,
		def: llm.ToolDef{
			Name:        "amend_background_task",
			Description: "Legacy alias of continue_background_task (same arguments, same effect: a new run on the same task after its previous result). Prefer continue_background_task.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id":     map[string]any{"type": "string"},
					"instruction": map[string]any{"type": "string"},
				},
				"required": []string{"task_id", "instruction"},
			},
		},
		run: runContinueBackgroundTask(launcher, conversation, origin),
	}
}

// buildAssistantAmendBackgroundTaskTool keeps the builder name the tests and
// the channel path know: it returns the legacy alias definition.
func buildAssistantAmendBackgroundTaskTool(launcher backgroundTaskStarter, conversation workspace.Conversation, origin workspace.ConversationMessage) directTool {
	return buildAssistantAmendBackgroundTaskAliasTool(launcher, conversation, origin)
}

// runContinueBackgroundTask is the shared runner of continue_background_task
// and its legacy alias.
func runContinueBackgroundTask(launcher backgroundTaskStarter, conversation workspace.Conversation, origin workspace.ConversationMessage) func(context.Context, map[string]any) (string, error) {
	return func(ctx context.Context, args map[string]any) (string, error) {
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
	}
}

// buildAssistantAddRunInstructionTool is the explicit Run Instruction (docs/
// conversation-runtime-improvement.md §3.2/§6.1): a note to ONE running
// executor, addressed by an explicit run_id the user named. It never starts
// a run and never picks the target itself (§6.3): the launcher resolves the
// run inside THIS conversation, refuses a finished run as stale (the conversation agent
// may then offer continue_background_task) and an unknown or foreign run as
// not found. The conversation and the origin are server-pinned (§5.2).
func buildAssistantAddRunInstructionTool(launcher backgroundTaskStarter, conversation workspace.Conversation, origin workspace.ConversationMessage) directTool {
	return directTool{
		timeout: launchToolTimeout,
		def: llm.ToolDef{
			Name:        "add_run_instruction",
			Description: "Send an explicit instruction to ONE running executor of THIS conversation, addressed by its run_id (an additional requirement, a new fact, a changed priority, a refinement of the result criterion). Use it ONLY when the user named the specific running task/run; if the target is unclear or several tasks fit, ask which one instead of guessing. The instruction is the user's words. Never use it for a new assignment (start_background_task) or for a finished task (continue_background_task). A stale answer means the run already finished.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"run_id": map[string]any{"type": "string"},
					"text":   map[string]any{"type": "string"},
				},
				"required": []string{"run_id", "text"},
			},
		},
		run: func(ctx context.Context, args map[string]any) (string, error) {
			if launcher == nil {
				return "", errors.New("task control is not configured")
			}
			runID := strings.TrimSpace(directToolArgString(args, "run_id"))
			text := strings.TrimSpace(directToolArgString(args, "text"))
			if runID == "" || text == "" {
				return "", errors.New("run_id and text are required")
			}
			result, err := launcher.AddRunInstruction(ctx, conversation, origin, runID, text)
			if errors.Is(err, ErrRunNotActive) {
				// The domain answer (§8.1): a stale run is a clear «stale», so the
				// model offers a continuation instead of retrying the signal.
				encoded, _ := json.Marshal(map[string]any{"accepted": false, "run_id": runID, "status": "stale", "error": err.Error(), "hint": "the run already finished — offer continue_background_task for the task if the user wants the work taken further"})
				return string(encoded), nil
			}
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
// mode (the directives list carries the assistant contract).
func assistantDirectiveSelected(directives []string) bool {
	for _, directive := range directives {
		if directive == conversationAssistantDirective {
			return true
		}
	}
	return false
}
