package main

// Lightweight tools tier for direct conversation turns
// (docs/conversational-runtime.md §6.6 «Lightweight Tools»): fast read-only
// lookups served in the direct turn itself — no AgentRun, no Temporal
// workflow, no sandbox container. Without it a direct answer to «где сервис
// ходит за карточкой пользователя» is either a fabrication or a wall of
// guesswork: honesty without data is still useless (инцидент 2026-12-03,
// вопрос про superapp/IUserBase).
//
// The budget is the design constraint (§25.2: lightweight tools p95 ≤ 5s):
// at most two tool rounds, a hard wall-clock cap on the whole tool phase,
// and a per-lookup timeout. When the budget is spent the model must answer
// from what the lookups already returned — never keep the user waiting.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

const (
	// directToolBudget bounds the whole tool phase of a direct turn. The
	// final answer generation rides outside the budget: the SLA governs how
	// long the user waits for data, not the prose over it.
	directToolBudget = 4 * time.Second
	// directToolTimeout is one lookup's ceiling; a slow source must not eat
	// the whole phase budget on its own.
	directToolTimeout = 2 * time.Second
	// directToolRounds caps how many model rounds may carry tool calls
	// (search, then read what the search found). Three model calls in the
	// worst case is the most «very fast» allows.
	directToolRounds = 2
	// toolRepairRounds bounds the free retries of an all-error tool round
	// (empty/malformed arguments, missing required fields): the model packs
	// the arguments and calls again without spending its round budget — a
	// packaging mistake must not cost the whole turn. The cap keeps a
	// permanently broken tool from spinning the loop.
	toolRepairRounds = 2
	// directToolResultCap keeps one lookup's answer small enough that the
	// next model round stays cheap.
	directToolResultCap = 4000
	// directReadCap bounds one file read.
	directReadCap = 16 * 1024
	// directSearchMaxFile skips files over this size (binaries and build
	// artifacts live here).
	directSearchMaxFile = 1 << 20
	// directSearchMatchCap bounds the total matches; directSearchPerFileCap
	// keeps one noisy file from eating the whole budget.
	directSearchMatchCap   = 40
	directSearchPerFileCap = 4
	// directSearchLineCap bounds one shown line.
	directSearchLineCap = 240
)

// directToolLimits bounds one turn's tool phase: wall-clock budget for the
// whole phase (model latency included — the deadline is checked between
// rounds), per-tool ceiling, and how many model rounds may carry tool calls.
// The lightweight tier keeps the read-only «very fast» SLA (§25.2); the
// assistant tier gets its own roomier budget (см. conversationassistanttools.go).
type directToolLimits struct {
	phase   time.Duration
	timeout time.Duration
	rounds  int
}

var lightweightToolLimits = directToolLimits{phase: directToolBudget, timeout: directToolTimeout, rounds: directToolRounds}

// directToolBudgetNudge closes the tool phase: the model must answer from
// what it already gathered instead of stalling or inventing.
const directToolBudgetNudge = "Tool budget is exhausted. Answer now using only what the tool results above already contain. If that is not enough to answer properly, say exactly what is missing and suggest sending a task — do not guess."

// assistantToolFinalNudge drives the assistant tier's LAST tool round — the
// one that keeps the launch family available (§4.2/§9.3). An assignment must
// never end «Инструментальный бюджет исчерпан — запустить не могу» (incident
// 2026-12-05, repeated across turns): running out of rounds takes away the
// lookups, never the power to launch.
const assistantToolFinalNudge = "The tool budget is almost exhausted — this is your LAST chance to act, and the Task Runtime tools (start_background_task for a new assignment, continue_background_task to continue a finished task, add_run_instruction for a running executor) are still available in this round. If the request is a work assignment and you have not launched it yet, call it RIGHT NOW — never answer that you cannot launch. If the work is already launched or the request is not an assignment, answer from what the tool results above already contain; if that is not enough, say exactly what is missing — do not guess."

// assistantToolBudgetNudge closes an assistant turn AFTER the launch chance
// was used (or the launch failed): report from the gathered data — including
// the reserved Task/Run identifiers — instead of «suggest sending a task».
const assistantToolBudgetNudge = "The tool budget is exhausted. Answer now using only what the tool results above already contain — if you launched work, report the reserved Task/Run identifiers; if that is not enough to answer properly, say exactly what is missing — do not guess."

// (The DISPATCH_TASK marker and its budget-nudge reminder are gone —
// docs/conversational-runtime-refactoring.md §12.5: launching work lives in
// the assistant turn's start_background_task, not in marker lines.)

// directTool is one whitelisted lookup of the lightweight tier: an OpenAI
// tool schema plus a runner that executes locally against kernel state —
// read-only by construction, so no approval, no journal, no sandbox.
type directTool struct {
	def llm.ToolDef
	run func(ctx context.Context, args map[string]any) (string, error)
	// timeout — бюджет одного вызова; 0 — лёгкий lookup (directToolTimeout).
	// Инструменты-операции (локальное исполнение) несут свой, больший бюджет:
	// запуск команды на машине пользователя — не поиск за 2 секунды.
	timeout time.Duration
	// grounding перечисляет task_id, которые уже существуют в разговоре:
	// их упоминание в ответе законно (статус, обсуждение результата), в отличие
	// от идентификатора запуска, которого не выдал ни один инструмент хода.
	// Nil — проверка заземления выключена (лёгкий ярус, тесты без магазина).
	grounding func(ctx context.Context) []string
}

// directToolDeps wires the lookups. Nil workspace functions mean the
// workspace tool is not advertised (no sandbox root, no project).
type directToolDeps struct {
	knowledgeSearch func(ctx context.Context, query string) (string, error)
	workspaceSearch func(ctx context.Context, pattern, glob string) (string, error)
	workspaceRead   func(ctx context.Context, path string) (string, error)
	taskStatus      func(ctx context.Context) (string, error)
}

func buildDirectTools(deps directToolDeps) []directTool {
	tools := make([]directTool, 0, 4)
	if deps.knowledgeSearch != nil {
		tools = append(tools, directTool{
			def: llm.ToolDef{
				Name:        "knowledge_search",
				Description: "Search the project knowledge base: confirmed facts, decisions, policies, lessons. Returns matching propositions with their current state.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query": map[string]any{"type": "string", "description": "What to look for, in the user's wording or better"},
					},
					"required": []string{"query"},
				},
			},
			run: func(ctx context.Context, args map[string]any) (string, error) {
				query := directToolArgString(args, "query")
				if query == "" {
					return "", errors.New("query is required")
				}
				return deps.knowledgeSearch(ctx, query)
			},
		})
	}
	if deps.workspaceSearch != nil {
		tools = append(tools, directTool{
			def: llm.ToolDef{
				Name:        "workspace_search",
				Description: "Regex search over text files of the project workspace (code, docs, configs). Returns file:line matches. Skips .git, node_modules, vendor, binaries and files over 1 MB.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"pattern": map[string]any{"type": "string", "description": "Regular expression (Go syntax); invalid regexes are searched literally"},
						"glob":    map[string]any{"type": "string", "description": "Optional filename filter, e.g. *.go or docs/*.md"},
					},
					"required": []string{"pattern"},
				},
			},
			run: func(ctx context.Context, args map[string]any) (string, error) {
				pattern := directToolArgString(args, "pattern")
				if pattern == "" {
					return "", errors.New("pattern is required")
				}
				return deps.workspaceSearch(ctx, pattern, directToolArgString(args, "glob"))
			},
		})
	}
	if deps.workspaceRead != nil {
		tools = append(tools, directTool{
			def: llm.ToolDef{
				Name:        "workspace_read",
				Description: "Read a text file from the project workspace. The path is relative to the workspace root (a leading /workspace/ is tolerated). A directory path lists its entries instead. Files over 1 MB are refused; longer files are cut at 16 KB.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string", "description": "File path relative to the workspace root, e.g. src/services/user.ts"},
					},
					"required": []string{"path"},
				},
			},
			run: func(ctx context.Context, args map[string]any) (string, error) {
				path := directToolArgString(args, "path")
				if path == "" {
					return "", errors.New("path is required")
				}
				return deps.workspaceRead(ctx, path)
			},
		})
	}
	if deps.taskStatus != nil {
		tools = append(tools, directTool{
			def: llm.ToolDef{
				Name:        "task_status",
				Description: "List the tasks of this conversation with titles and statuses (including completed and failed), newest first.",
				Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
			},
			run: func(ctx context.Context, args map[string]any) (string, error) {
				return deps.taskStatus(ctx)
			},
		})
	}
	return tools
}

func directToolArgString(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return strings.TrimSpace(value)
}

// execute runs one lookup under the per-tool timeout and returns a
// model-facing text. Errors come back as text too: the model reads them and
// adapts (different query, different file) instead of the turn dying. A tool
// with its OWN timeout is an operation, not a lookup: a timed-out operation
// has an UNKNOWN outcome — the model must report that honestly and must
// never claim the operation succeeded.
func (t directTool) execute(ctx context.Context, call llm.ToolCall, timeout time.Duration) string {
	if call.ArgsError != "" {
		return "error: tool arguments did not parse: " + call.ArgsError + " — fix the arguments and call the tool again"
	}
	if t.timeout > 0 {
		timeout = t.timeout
	}
	toolCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := t.run(toolCtx, call.Args)
	if err != nil {
		if toolCtx.Err() != nil {
			if t.timeout > 0 {
				return "error: the operation timed out — its outcome is NOT confirmed: the task may or may not have been created. Do NOT claim it was launched. Report that the launch is unconfirmed and suggest checking the task list (task_status) before retrying."
			}
			return "error: the lookup timed out — answer without it or with less data"
		}
		return "error: " + err.Error()
	}
	return capDirectToolResult(result)
}

func executeDirectTool(ctx context.Context, tools []directTool, call llm.ToolCall, timeout time.Duration) string {
	for i := range tools {
		if tools[i].def.Name == call.Name {
			return tools[i].execute(ctx, call, timeout)
		}
	}
	names := make([]string, 0, len(tools))
	for i := range tools {
		names = append(names, tools[i].def.Name)
	}
	return "error: unknown tool " + call.Name + "; available: " + strings.Join(names, ", ")
}

func capDirectToolResult(result string) string {
	runes := []rune(strings.TrimSpace(result))
	if len(runes) <= directToolResultCap {
		return string(runes)
	}
	return string(runes[:directToolResultCap]) + "\n…(result truncated)"
}

// isLaunchTool names the launch family that survives the spent budget: a
// new assignment, a continuation of a finished task and an explicit
// instruction to a running executor are the three ways to move work into the
// Task Runtime (docs/conversation-runtime-improvement.md §6.1). The legacy
// alias rides along until it is retired.
func isLaunchTool(name string) bool {
	switch name {
	case "start_background_task", "continue_background_task", "amend_background_task", "add_run_instruction":
		return true
	}
	return false
}

// assistantToolMarkupNames — имена инструментов, которые модель иногда
// «печатает» в текст ответа вместо структурированного вызова (инцидент
// 2026-12-30: «передаю в фоновую задачу прямо сейчас.start_background_task
// titleКоммит…objective…»). Это те же имена, что и в defs, поэтому список
// держится рядом с реальными конструкторами.
var assistantToolMarkupNames = []string{
	"start_background_task", "continue_background_task", "amend_background_task",
	"add_run_instruction", "cancel_background_task", "get_task_details", "task_status",
}

// assistantHistoryPlaceholder — чем для модели становится agent-сообщение с
// напечатанным тул-каллом: нейтральная заметка, а не пример для копирования.
const assistantHistoryPlaceholder = "[agent announced a background task launch in this earlier message; the actual Task/Run identifiers are in the conversation's task list, not in this text]"

// sanitizeAssistantHistoryText вырезает из agent-сообщения истории
// напечатанный текстом тул-калл. Модель учится на истории: увидев, что
// «агент раньше писал таску текстом», она повторяет это вместо вызова
// инструмента — каждая такая реплика становится примером для следующего
// хода, и эффект самоподдерживается. Паттерн консервативен: срабатывает
// только на явное имя инструмента, слитое с текстом аргумента (без пробела
// или с «(»/«{"), и заменяет реплику целиком — в БД история не трогается.
func sanitizeAssistantHistoryText(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return text
	}
	lower := strings.ToLower(trimmed)
	for _, name := range assistantToolMarkupNames {
		// Имя + сразу аргумент без разделителя: «start_background_tasktitleКоммит»,
		// «start_background_task{…», «start_background_task(…».
		for _, marker := range []string{name + "{", name + "("} {
			if strings.Contains(lower, marker) {
				return assistantHistoryPlaceholder
			}
		}
		// Слитное имя и аргумент: за именем идёт буква/цифра/«_» — это не
		// отдельное слово, а склеенный вызов.
		for i := 0; i+len(name) < len(lower); i++ {
			if lower[i:i+len(name)] != name {
				continue
			}
			before := byte(' ')
			if i > 0 {
				before = lower[i-1]
			}
			after := lower[i+len(name)]
			wordByte := func(b byte) bool { return b == '_' || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b >= 0x80 }
			// Слово должно начинаться на границе слова и быть слито с аргументом
			// (буква/цифра сразу после имени). «task_status: 2 задачи» остаётся.
			if !wordByte(before) && wordByte(after) && after != '_' {
				return assistantHistoryPlaceholder
			}
		}
	}
	return text
}

// launchGroundingLedger — что семья запуска РЕАЛЬНО вернула в этом ходу.
// Модель, не освоившая function calling, копирует из истории формат
// «Запущено в фоне… task_id…» и печатает правдоподобный bgtask-…, не вызвав
// инструмент (инцидент 2026-12-31/2027-01-01: qa дважды «подтвердил» запуск
// выдуманным идентификатором — задача не создана, пользователь ждёт). Журнал
// отделяет идентификаторы инструментов от идентификаторов прозы.
type launchGroundingLedger struct {
	// returned — task_id, которые launch-тулы вернули БЕЗ ошибки.
	returned map[string]bool
	// lastError — последняя ошибка launch-тула, для честного fallback.
	lastError string
	// repaired — корректирующий раунд уже потрачен: второй раз fabricated
	// ответ не получает ещё одну попытку (см. resolveConversationTurnAnswerWithTools).
	repaired bool
}

// launchIDPattern ловит и task_id, и производные run_id («bgtask-…-run»,
// «bgtask-…-run-<hash>») — все начинаются с 32 hex задачи.
var launchIDPattern = regexp.MustCompile(`bgtask-[0-9a-f]{32}`)

// recordResult учитывает один результат launch-тула в журнале.
func (g *launchGroundingLedger) recordResult(name, result string) {
	if !isLaunchTool(name) {
		return
	}
	if strings.HasPrefix(result, "error:") {
		g.lastError = result
		return
	}
	var payload struct {
		TaskID string `json:"task_id"`
	}
	if json.Unmarshal([]byte(result), &payload) == nil && payload.TaskID != "" {
		if g.returned == nil {
			g.returned = map[string]bool{}
		}
		g.returned[payload.TaskID] = true
	}
}

// ungroundedLaunchIDs возвращает идентификаторы запуска из ответа, которых
// не вернул ни один инструмент хода и которых нет среди задач разговора.
// Пустой срез — ответ заземлён (или не говорит о запуске вовсе).
func ungroundedLaunchIDs(ctx context.Context, answer string, ledger *launchGroundingLedger, known func(context.Context) []string) []string {
	mentioned := launchIDPattern.FindAllString(answer, -1)
	if len(mentioned) == 0 {
		return nil
	}
	knownSet := map[string]bool{}
	if known != nil {
		for _, id := range known(ctx) {
			knownSet[id] = true
		}
	}
	var fabricated []string
	for _, id := range mentioned {
		if ledger.returned[id] || knownSet[id] {
			continue
		}
		fabricated = append(fabricated, id)
	}
	return fabricated
}

// launchGroundingNudge — корректирующий раунд: модель заявила запуск с
// идентификатором, которого не выдал ни один инструмент. Формулировка
// прямая, потому что мягкая («report only actions you actually took» в
// директиве) на этом месте уже не сработала.
const launchGroundingNudge = "STOP. Your previous answer claims a background task launch with identifiers (task_id / run_id) that NO tool returned in this turn — you did not call start_background_task, so nothing was launched. That answer is discarded. Do one of two things RIGHT NOW: (1) if the user's request is a work assignment, CALL start_background_task with complete arguments (title, objective, project_id) and report ONLY the identifiers its answer contains; or (2) if a tool answered with an error, or the request is not an assignment, answer in plain words WITHOUT any task_id/run_id. Never write an identifier that a tool did not return."

// launchUnconfirmedFallback — честный ответ, когда и после корректирующего
// раунда модель перечисляет несуществующие идентификаторы: пользователь
// должен увидеть, что задача НЕ создана, и причину — а не «Статус: active».
func launchUnconfirmedFallback(ledger *launchGroundingLedger, fabricated []string) string {
	text := "Запуск фоновой задачи не подтверждён: модель назвала идентификаторы (" + strings.Join(fabricated, ", ") + "), которые в этом ходу не выдал ни один инструмент. Задача с такими идентификаторами не создавалась."
	if ledger.lastError != "" {
		text += "\n\nПоследний ответ инструмента запуска: " + strings.TrimPrefix(ledger.lastError, "error: ")
	}
	text += "\n\nПовторите запрос одним коротким сообщением или запустите задачу из веб-интерфейса."
	return text
}

// resolveConversationTurnAnswerWithTools runs the direct-turn model loop with
// the lightweight tier: model rounds may carry tool calls, the lookups
// execute locally, and the phase budget converts into a demand to answer
// from what was gathered. Without tools it degrades to the plain turn
// (including the tool-markup nudge for models that mimic runs they saw in
// history). limits chooses the tier's budget (lightweight vs assistant);
// dispatchReminder is an optional suffix of the budget nudge (kept for
// transport-specific nudges — the DISPATCH_TASK contract is retired).
func resolveConversationTurnAnswerWithTools(ctx context.Context, call conversationTurnModelCall, request kernelagent.ModelRequest, tools []directTool, limits directToolLimits, dispatchReminder string) (string, error) {
	if len(tools) == 0 {
		return resolveConversationTurnAnswer(ctx, call, request)
	}
	deadline := time.Now().Add(limits.phase)
	defs := make([]llm.ToolDef, 0, len(tools))
	for i := range tools {
		defs = append(defs, tools[i].def)
	}
	messages := request.Messages
	usedTools := false
	round, consecutiveFailures := 0, 0
	// The launch family rides the FINAL round even when the budget is spent:
	// An assignment must stay launchable to the very end (§4.2) — the calls
	// are idempotent per origin + delegation intent (§7.2), so a repeat
	// converges.
	var launchTools []llm.ToolDef
	// knownLaunchIDs — задачи разговора (заземление идентификаторов ответа):
	// берётся у первого launch-тула, кто умеет заземлять.
	var knownLaunchIDs func(context.Context) []string
	ledger := &launchGroundingLedger{}
	for _, tool := range tools {
		if isLaunchTool(tool.def.Name) {
			launchTools = append(launchTools, tool.def)
			if knownLaunchIDs == nil {
				knownLaunchIDs = tool.grounding
			}
		}
	}
	groundingArmed := len(launchTools) > 0 && knownLaunchIDs != nil
	finalLaunchSpent := false
	// executeCalls запускает тул-колы раунда, учитывает результаты семьи
	// запуска в журнале и дополняет историю сообщением ассистента и ответами
	// инструментов.
	executeCalls := func(completion llm.Completion) {
		usedTools = true
		messages = append(messages, llm.Message{Role: "assistant", Content: completion.Content, ToolCalls: completion.ToolCalls})
		for _, toolCall := range completion.ToolCalls {
			result := executeDirectTool(ctx, tools, toolCall, limits.timeout)
			ledger.recordResult(toolCall.Name, result)
			messages = append(messages, llm.Message{Role: "tool", ToolCallID: toolCall.ID, Content: result})
		}
	}
	// grounded возвращает ответ, если он не утверждает запуск с
	// выдуманным идентификатором; иначе — корректирующий раунд (один) и
	// продолжение цикла, а после раунда — честный fallback. Второй результат
	// («продолжай») означает, что история пополнена и цикл должен идти дальше.
	grounded := func(completion llm.Completion) (string, bool) {
		answer := strings.TrimSpace(completion.Content)
		if answer == "" {
			return "", true
		}
		if !groundingArmed {
			return answer, true
		}
		fabricated := ungroundedLaunchIDs(ctx, answer, ledger, knownLaunchIDs)
		if len(fabricated) == 0 {
			return answer, true
		}
		slog.Default().Warn("conversation answer claimed an ungrounded launch", "conversation", request.RunID, "fabricated", strings.Join(fabricated, ","), "repair_spent", ledger.repaired)
		if ledger.repaired {
			return launchUnconfirmedFallback(ledger, fabricated), true
		}
		ledger.repaired = true
		// Корректирующий раунд: в историю уходит сам fabricated-ответ (чтобы
		// модель видела, ЧТО отброшено) и прямой надж; доступны только
		// launch-тулы — вопрос «что вы сделали?» уже решён, осталось запустить.
		// tool_choice=required: с «auto» модель (mimo, инцидент 2027-01-01)
		// отвечала на надж новой прозой с новым выдуманным id; провайдер обязан
		// вернуть структурированный вызов, а не очередной рассказ о запуске.
		repair := request
		repair.Tools = launchTools
		repair.ForceToolCall = true
		repair.Messages = append(append(make([]llm.Message, 0, len(messages)+3), messages...),
			llm.Message{Role: "assistant", Content: answer},
			llm.Message{Role: "user", Content: launchGroundingNudge})
		repaired, err := call(ctx, repair)
		if err != nil {
			return "", false
		}
		if len(repaired.ToolCalls) == 0 {
			if fixed := strings.TrimSpace(repaired.Content); fixed != "" && len(ungroundedLaunchIDs(ctx, fixed, ledger, knownLaunchIDs)) == 0 {
				return fixed, true
			}
			return launchUnconfirmedFallback(ledger, fabricated), true
		}
		messages = append(messages, llm.Message{Role: "assistant", Content: answer})
		executeCalls(repaired)
		return "", false
	}
	for {
		req := request
		req.Messages = messages
		last := round >= limits.rounds || !time.Now().Before(deadline)
		if last {
			if len(launchTools) > 0 && !finalLaunchSpent {
				// One launch-only round first (incident 2026-12-05: «бюджет
				// исчерпан — запустить не могу» из раза в раз): только семейство
				// запуска, ровно одна попытка — затем чистый ответ.
				finalLaunchSpent = true
				req.Tools = launchTools
				req.Messages = append(append(make([]llm.Message, 0, len(messages)+1), messages...),
					llm.Message{Role: "user", Content: assistantToolFinalNudge + dispatchReminder})
				completion, err := call(ctx, req)
				if err != nil {
					return "", err
				}
				if len(completion.ToolCalls) == 0 {
					answer, ok := grounded(completion)
					if !ok {
						continue
					}
					if answer == "" {
						return conversationToolMarkupFallback, nil
					}
					return answer, nil
				}
				executeCalls(completion)
				continue
			}
			// The phase is over: no tool schema, one explicit demand to
			// answer from the gathered data.
			req.Tools = nil
			if usedTools {
				budgetNudge := directToolBudgetNudge
				if len(launchTools) > 0 {
					budgetNudge = assistantToolBudgetNudge
				}
				req.Messages = append(append(make([]llm.Message, 0, len(messages)+1), messages...),
					llm.Message{Role: "user", Content: budgetNudge + dispatchReminder})
			}
			completion, err := call(ctx, req)
			if err != nil {
				return "", err
			}
			if answer, ok := grounded(completion); ok {
				if answer != "" {
					return answer, nil
				}
				return conversationToolMarkupFallback, nil
			}
			continue
		}
		req.Tools = defs
		completion, err := call(ctx, req)
		if err != nil {
			return "", err
		}
		if len(completion.ToolCalls) == 0 {
			// Content with tool calls kept flowing below; reaching here with
			// neither means the model stalled — fail the turn like the plain
			// path does.
			if strings.TrimSpace(completion.Content) == "" {
				return "", errors.New("lead agent returned an empty response")
			}
			if answer, ok := grounded(completion); ok {
				return answer, nil
			}
			continue
		}
		failed := 0
		usedTools = true
		messages = append(messages, llm.Message{Role: "assistant", Content: completion.Content, ToolCalls: completion.ToolCalls})
		for _, toolCall := range completion.ToolCalls {
			// Блокирующее ожидание решения человека (запрос полномочий, §7.4)
			// не расходует инструментальный бюджет фазы: потраченные на человека
			// минуты не должны закрывать ходу работу после выдачи мандата.
			humanWait := toolCall.Name == kernelagent.ExecutionToolMandateRequest && conversationMandateRequested(toolCall.Args)
			started := time.Now()
			result := executeDirectTool(ctx, tools, toolCall, limits.timeout)
			if humanWait {
				deadline = deadline.Add(time.Since(started))
			}
			ledger.recordResult(toolCall.Name, result)
			if strings.HasPrefix(result, "error:") {
				failed++
			}
			messages = append(messages, llm.Message{Role: "tool", ToolCallID: toolCall.ID, Content: result})
		}
		// An all-error round (empty/malformed arguments, missing required
		// fields, a timeout) earns a repair round instead of eating the
		// budget: the model fixes the packaging and calls again — a failed
		// call must not cost the whole requested flow (incident 2026-12-05:
		// start_background_task went out with empty arguments and the spent
		// budget left no room to retry). Three strikes end the spiral: a
		// model that cannot package ONE working call in three rounds is
		// degenerating — the next round becomes the final answer round,
		// tools off, instead of streaming garbage through the whole budget.
		if failed == len(completion.ToolCalls) {
			consecutiveFailures++
			if consecutiveFailures <= toolRepairRounds {
				continue
			}
			round = limits.rounds
			continue
		}
		consecutiveFailures = 0
		round++
	}
}

// directToolPromptLine tells the model what it can do this turn — the
// wording pins the honesty contract: read-only, fast, no started-work claims.
func directToolPromptLine(tools []directTool) string {
	names := make([]string, 0, len(tools))
	for i := range tools {
		names = append(names, tools[i].def.Name)
	}
	return "Fast read-only tools are available for this turn: " + strings.Join(names, ", ") + ". When the answer needs facts you do not already know, call them BEFORE answering and base the answer on their results; batch independent lookups into one round. They can only read: no writes, no commands, no task or run starts. Keep the turn fast — a couple of lookups is usually enough."
}

// assistantToolPromptLine — промпт-строка ассистентского тира: в отличие от
// лёгкого яруса записи настоящие, а цепочка lookup→write — норма. Без явного
// «закончи в этом ходу» модель останавливалась на полпути («посмотрела
// расписание, бронь — следующим ходом»), выжегши бюджет чтения.
func assistantToolPromptLine(tools []directTool) string {
	names := make([]string, 0, len(tools))
	for i := range tools {
		names = append(names, tools[i].def.Name)
	}
	return "Assistant tools are available for this turn: " + strings.Join(names, ", ") + ". Lookups (my_day, find_slot, task_status, get_task_details, knowledge_search, workspace_*) are real reads; the only writes are the Task Runtime entries (start_background_task, continue_background_task, add_run_instruction, cancel_background_task). Report only actions you actually took. Complete the whole requested flow IN THIS TURN — look up what you need, then perform the requested action; never stop halfway and ask the user to repeat the request next turn. An assignment never needs confirmation — the launch call goes out in this same turn; a promise («приступаю») or a question («начать?») is a failed turn. Batch independent lookups into one round. Pack EVERY required argument of a tool completely before calling it; if a tool answers with an error about its arguments, fix them and call it again immediately — one failed call is never the final answer."
}

// buildConversationDirectTools wires the tier for one conversation. No
// project in the conversation means no knowledge scope and no workspace —
// the tier stays off and the plain honest direct prompt serves the turn.
func buildConversationDirectTools(activities *kernelagent.Activities, store *workspace.Store, conversation workspace.Conversation, projectID string) []directTool {
	// Personal lookups need no project: the day plan is scoped to the
	// conversation owner, so «что мне осталось сделать сегодня» stays
	// answerable in a matrix thread before any project is bound. The guard is
	// on the concrete type: a nil *workspace.Store inside the myDaySource
	// interface parameter would be a non-nil interface.
	var tools []directTool
	if store != nil {
		tools = buildConversationMyDayTools(store, conversation)
	}
	if projectID == "" {
		return tools
	}
	deps := directToolDeps{
		knowledgeSearch: func(ctx context.Context, query string) (string, error) {
			hints, err := activities.KnowledgeHints(ctx, kernelagent.HintRequest{
				Project: projectID, RunID: "conversation-lightweight", TaskID: conversation.ID,
				ActorID: conversation.OwnerID, Query: query, Trigger: "conversation.lightweight",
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

func formatDirectKnowledgeHints(hints []kernelagent.Hint) string {
	if len(hints) == 0 {
		return "no matching knowledge entries"
	}
	if len(hints) > 10 {
		hints = hints[:10]
	}
	lines := make([]string, 0, len(hints))
	for _, hint := range hints {
		line := "- [" + hint.KnowledgeID + "] " + hint.Proposition
		var extra []string
		if hint.State != "" {
			extra = append(extra, "state: "+hint.State)
		}
		if len(hint.MatchedBy) > 0 {
			extra = append(extra, "matched by: "+strings.Join(hint.MatchedBy, ", "))
		}
		if len(extra) > 0 {
			line += " (" + strings.Join(extra, ", ") + ")"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func formatConversationTaskStatus(tasks []workspace.ConversationTask, title func(ctx context.Context, taskID string) (string, error)) string {
	if len(tasks) == 0 {
		return "no tasks in this conversation yet"
	}
	if len(tasks) > 20 {
		tasks = tasks[:20]
	}
	lines := make([]string, 0, len(tasks))
	for _, task := range tasks {
		name := ""
		if title != nil {
			if fetched, err := title(context.Background(), task.TaskID); err == nil {
				name = strings.TrimSpace(fetched)
			}
		}
		if name == "" {
			name = "(untitled)"
		}
		line := "- [" + task.Status + "] " + name + " (task " + task.TaskID + ")"
		if !task.CreatedAt.IsZero() {
			line += ", created " + task.CreatedAt.Format("2006-01-02 15:04")
		}
		if task.CompletedAt != nil {
			line += ", completed " + task.CompletedAt.Format("2006-01-02 15:04")
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// directWorkspaceRoot resolves the project workspace on the host
// (sandbox root + /projects/<project>, the same directory run_command mounts
// at /workspace). Empty when the sandbox is off or the project has no
// workspace yet — then the workspace tools are simply not advertised.
func directWorkspaceRoot(sandbox kernelagent.SandboxRunner, projectID string) string {
	if sandbox == nil || projectID == "" {
		return ""
	}
	root := sandbox.SandboxRoot()
	if root == "" {
		return ""
	}
	dir := filepath.Join(root, "projects", projectID)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

// directWorkspacePath resolves a model-provided path against the workspace
// root. Symlinks are resolved before the containment check — a link pointing
// outside the project must not turn into a read.
func directWorkspacePath(root, rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	rel = strings.TrimPrefix(rel, "/workspace/")
	rel = strings.TrimPrefix(rel, "/")
	if rel == "" {
		return "", errors.New("path is required")
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(root, filepath.Clean(rel)))
	if err != nil {
		return "", err
	}
	inside, err := filepath.Rel(resolvedRoot, resolved)
	if err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
		return "", errors.New("path escapes the project workspace")
	}
	return resolved, nil
}

const directBinaryNote = "binary file — search or read it inside a task run instead"

func runDirectWorkspaceRead(ctx context.Context, root, path string) (string, error) {
	resolved, err := directWorkspacePath(root, path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		entries, err := os.ReadDir(resolved)
		if err != nil {
			return "", err
		}
		names := make([]string, 0, len(entries))
		for i, entry := range entries {
			if i == 50 {
				names = append(names, "…(listing truncated)")
				break
			}
			names = append(names, entry.Name())
		}
		return "directory listing:\n" + strings.Join(names, "\n"), nil
	}
	if info.Size() > directSearchMaxFile {
		return "", errors.New("file is over 1 MB — read it inside a task run instead")
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "", err
	}
	peek := data
	if len(peek) > 8192 {
		peek = peek[:8192]
	}
	if bytes.IndexByte(peek, 0) >= 0 {
		return "", errors.New(directBinaryNote)
	}
	runes := []rune(string(data))
	if len(runes) > directReadCap {
		return string(runes[:directReadCap]) + "\n…(file truncated at 16 KB — read specific ranges inside a task run)", nil
	}
	return string(runes), nil
}

// directSearchSkipDirs are the heavy generated/vendored trees a chat lookup
// must never walk — they are the difference between 200 ms and 5 s.
var directSearchSkipDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true, "dist": true,
	"build": true, "target": true, "__pycache__": true, ".venv": true,
	"venv": true, "obj": true, "bin": true, ".next": true, "coverage": true,
}

func runDirectWorkspaceSearch(ctx context.Context, root, pattern, glob string) (string, error) {
	if strings.TrimSpace(pattern) == "" {
		return "", errors.New("pattern is required")
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		// A literal that is not a valid regex is still worth searching.
		re = regexp.MustCompile(regexp.QuoteMeta(pattern))
	}
	var matches []string
	total := 0
	searchErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable entries are skipped, not fatal
		}
		if ctx.Err() != nil {
			return fs.SkipAll
		}
		if entry.IsDir() {
			name := entry.Name()
			if path != root && (directSearchSkipDirs[name] || (strings.HasPrefix(name, ".") && name != ".")) {
				return fs.SkipDir
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil || info.Size() > directSearchMaxFile {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		if glob != "" {
			base := entry.Name()
			if ok, _ := filepath.Match(glob, base); !ok {
				if ok, _ := filepath.Match(glob, rel); !ok {
					return nil
				}
			}
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		peek := data
		if len(peek) > 8192 {
			peek = peek[:8192]
		}
		if bytes.IndexByte(peek, 0) >= 0 {
			return nil
		}
		inFile := 0
		for lineNum, line := range strings.Split(string(data), "\n") {
			if ctx.Err() != nil {
				return fs.SkipAll
			}
			if !re.MatchString(line) {
				continue
			}
			text := []rune(strings.TrimSpace(line))
			if len(text) > directSearchLineCap {
				text = text[:directSearchLineCap]
			}
			matches = append(matches, fmt.Sprintf("%s:%d: %s", rel, lineNum+1, string(text)))
			total++
			inFile++
			if inFile >= directSearchPerFileCap {
				break
			}
			if total >= directSearchMatchCap {
				return fs.SkipAll
			}
		}
		return nil
	})
	if len(matches) == 0 && ctx.Err() == nil && searchErr == nil {
		return "no matches for " + pattern, nil
	}
	out := strings.Join(matches, "\n")
	if ctx.Err() != nil || searchErr != nil {
		out += "\n…(search stopped early: time or match budget)"
	}
	return out, nil
}
