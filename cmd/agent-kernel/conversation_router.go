package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	kernelagent "github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/workspace"
)

// ConversationIntentDecision keeps target, intent and execution independent,
// matching the Conversational Runtime routing contract.
type ConversationIntentDecision struct {
	Target                ConversationTarget `json:"target"`
	Intent                string             `json:"intent"`
	Operation             string             `json:"operation"`
	Execution             string             `json:"execution"`
	Confidence            float64            `json:"confidence"`
	RequiresTools         bool               `json:"requires_tools"`
	RequiresClarification bool               `json:"requires_clarification"`
	// RouterLevel records which cascade stage produced the decision
	// (deterministic | fast_model | lead_first | fallback) — the regression
	// corpus and the routing observability both need the provenance.
	RouterLevel string `json:"router_level"`
}

type ConversationTarget struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

var explicitTaskRequest = regexp.MustCompile(`(?i)^(?:(?:please|could you|can you|i need you to)[,!?]?\s+)?(?:research|investigate|look into|dig into|find out|implement|build|fix|create(?: a file)?|write code|modify|update the code|run tests|deploy|search the web|audit(?: this repository)?|analyze this repository|refactor|migrate)(?:\s|$|[,.:!?])`)

// Глаголы с list-level последствиями: «сделай» сознательно отсутствует —
// корпус (§20) пиннит «ну сделай как-нибудь» как ambiguous, его должна
// решать модель-классификатор, а не детерминистский уровень. Множественная
// форма («проверьте») покрывается хвостом (?:те)?; «разберитесь» — отдельная
// альтернатива: это «разбери»+«тесь», а не «разберись»+«те».
var explicitTaskRequestRU = regexp.MustCompile(`(?i)^(?:(?:пожалуйста|можешь|можете|нужно)[,!?]?\s+)?(?:исследуй|изучи|разберитесь|разберись|проверь(?:те)?|найди(?:те)?|почини(?:те)?|подготовь(?:те)?|реализуй|разработай|построй|исправь|создай|напиши код|измени код|обнови код|запусти(?:\s+тесты)?|разверни|проведи аудит|проанализируй|рефакторинг|мигрируй)(?:\s|$|[,.:!?])`)

// personalDayRequest is the «мой день/задачи/календарь» subject. A task verb
// aimed at it («проверь мой календарь») is a personal lookup, not project
// work: the deterministic level keeps the direct route and the model
// classifier — which sees the whole message — takes the mixed cases
// («проверь мой календарь и запусти отчёт»). Инцидент 2026-12-04: вопрос
// «Что мне сегодня еще осталось сделать?» классификатор свернул в запуск
// проектной задачи с выбором проекта, вместо того чтобы заглянуть в план
// дня и календарь пользователя.
var personalDayRequest = regexp.MustCompile(`(?i)` +
	`(?:мой|мои|мою|моего|моей|моих|моими|my)\s+(?:день|дневк\w*|план\w*|календар\w*|расписани\w*|задач\w*|встреч\w*|дел\w*|таск\w*|day|plans?|calendar|schedule|tasks?|meetings?|to-?dos?)` +
	`|что\s+(?:мне|у\s+меня)\b.{0,40}(?:осталось|сделать|запланировано|намечено|на\s+(?:сегодня|завтра|неделю))` +
	`|what(?:'s|\s+is)\s+(?:left\s+)?(?:for\s+me\b|on\s+(?:my\s+)?(?:plate|agenda|calendar)|my\s+(?:day|schedule))`)

// leadingMention matches the canonical chat mention the composer inserts
// («@kind:id», debugger/src/mentions.ts): ASCII token chars, optional one
// punctuation before whitespace. Leading mentions are targeting noise —
// the task verb the router needs follows them.
var leadingMention = regexp.MustCompile(`^@[A-Za-z0-9][A-Za-z0-9._:-]*[,.!?;]?\s+`)

// stripLeadingMentions cuts the «@saga:… …» references a message may open
// with. Регрессия инцидента 2026-12-02: сообщение «@saga:… Разберись…» не
// матчило ни один глагол (якорь ^ упирался в упоминание), запрос уходил в
// прямой ответ без инструментов, и работа не стартовала, пока пользователь
// не писал явное «запусти задачу».
func stripLeadingMentions(text string) string {
	for {
		loc := leadingMention.FindStringIndex(text)
		if loc == nil {
			return text
		}
		text = text[loc[1]:]
	}
}

func resolveConversationIntent(conversationID, text string, hasAttachments bool) ConversationIntentDecision {
	decision := ConversationIntentDecision{
		Target: ConversationTarget{Type: "conversation", ID: conversationID},
		Intent: "question", Operation: "respond", Execution: "direct", Confidence: 0.78,
		RouterLevel: "deterministic",
	}
	trimmed := strings.TrimSpace(stripLeadingMentions(strings.TrimSpace(text)))
	// A task verb aimed at the user's own day («проверь мой календарь») is a
	// personal lookup: the blind verb verdict steps aside and the cascade's
	// model stage judges the full message.
	verbs := explicitTaskRequest.MatchString(trimmed) || explicitTaskRequestRU.MatchString(trimmed)
	if hasAttachments || (verbs && !personalDayRequest.MatchString(trimmed)) {
		decision.Intent = "task_request"
		decision.Operation = "start"
		decision.Execution = "agent_execution"
		decision.Confidence = 0.96
	}
	return decision
}

// ConversationMessageClassifyTurn is one compact history line the level-2
// classifier sees. Продолжения («конечно, исключаем», «давай как правило
// запомним») не несут интента в собственном тексте — без preceding контекста
// классификатор задних числом видит «обсуждение» и отпускает ход в прямой
// ответ без инструментов: правило не записано, а модель отчиталась
// «записано в базу знаний» (инцидент 2026-12-03, сага cf89c1).
type ConversationMessageClassifyTurn struct {
	Role string // "user" | "agent"
	Text string
}

// ConversationMessageClassifyInput is all the fast-model classifier sees:
// the message plus a compact recent-history tail — by design ограниченный
// контекст (docs/conversational-runtime.md §11.1 level 2 — низкая задержка,
// никакого исполнения инструментов), но НЕ нулевой: голый текст продолжения
// плохо маршрутизируется (см. ConversationMessageClassifyTurn).
type ConversationMessageClassifyInput struct {
	Text           string
	HasAttachments bool
	HasActiveTask  bool
	History        []ConversationMessageClassifyTurn
}

// ConversationMessageClassifyOutput is the strict classification schema.
type ConversationMessageClassifyOutput struct {
	Intent                string  `json:"intent"`
	Execution             string  `json:"execution"`
	Confidence            float64 `json:"confidence"`
	RequiresClarification bool    `json:"requires_clarification"`
}

// ConversationMessageClassifier classifies one ambiguous message. Production
// wires a compact model call; tests wire canned answers. An error (timeout,
// provider outage, malformed JSON) degrades to the deterministic decision —
// routing must never fail because its optional stage failed.
type ConversationMessageClassifier func(context.Context, ConversationMessageClassifyInput) (ConversationMessageClassifyOutput, error)

// Cascade tuning (docs/conversational-runtime.md §11.3): the classifier only
// OVERRIDES the deterministic default above the adopt threshold; below the
// clarify threshold the message is too ambiguous to act on safely and the
// runtime asks instead of guessing. In between the safe default stands.
const (
	classifierAdoptConfidence  = 0.75
	classifierClarifyThreshold = 0.55
	classifierTimeout          = 3 * time.Second
)

// resolveConversationIntentCascade runs the routing cascade:
//
//	Level 1 deterministic first — callbacks, commands, explicit task verbs,
//	       attachments. High-confidence outcomes short-circuit.
//	Level 3 lead-first — a message landing in a conversation with active work
//	       is a continuation by default: the lead sees it inside the direct
//	       turn anyway, and a separate classifier call would only add latency
//	       (docs §11.1 level 3).
//	Level 2 fast model — everything ambiguous left by the first two stages,
//	       with the strict schema and a hard timeout. No tools, no side
//	       effects: the decision selects a route, it never executes one.
func resolveConversationIntentCascade(ctx context.Context, classifier ConversationMessageClassifier, conversationID, text string, hasAttachments, hasActiveTask bool, history []ConversationMessageClassifyTurn) ConversationIntentDecision {
	decision := resolveConversationIntent(conversationID, text, hasAttachments)
	if decision.Execution != "direct" {
		return decision // high-confidence deterministic outcome: no model call
	}
	if hasActiveTask {
		// Lead-first: the discussion continues where the work lives.
		decision.RouterLevel = "lead_first"
		return decision
	}
	// The tail turn repeating the message itself is the already-persisted
	// inbound row (matrix persists before routing) — it would double the
	// message in the prompt.
	if n := len(history); n > 0 && strings.TrimSpace(history[n-1].Text) == strings.TrimSpace(text) {
		history = history[:n-1]
	}
	if classifier == nil || strings.TrimSpace(text) == "" {
		return decision
	}
	classifyCtx, cancel := context.WithTimeout(ctx, classifierTimeout)
	defer cancel()
	output, err := classifier(classifyCtx, ConversationMessageClassifyInput{
		Text: text, HasAttachments: hasAttachments, HasActiveTask: hasActiveTask, History: history,
	})
	if err != nil {
		// Degrade openly: the deterministic default answers, the log-level
		// provenance says the model stage did not participate.
		decision.RouterLevel = "fallback"
		return decision
	}
	if !validIntentClassification(output) {
		decision.RouterLevel = "fallback"
		return decision
	}
	if output.Confidence < classifierClarifyThreshold || output.RequiresClarification {
		decision.Intent = "unknown"
		decision.Operation = "clarify"
		decision.Execution = "clarification"
		decision.Confidence = output.Confidence
		decision.RequiresClarification = true
		decision.RouterLevel = "fast_model"
		return decision
	}
	if output.Confidence >= classifierAdoptConfidence {
		decision.Intent = output.Intent
		switch output.Execution {
		case "agent_execution", "delegated_execution", "lightweight_tools":
			decision.Operation = "start"
			decision.RequiresTools = true
			// lightweight_tools — задуманный ярус (§6.5), но рантайм его так и
			// не реализовал: классификация тихо превращалась в direct без
			// инструментов, и модель отчитывалась о несделанных действиях
			// («правило записано в базу знаний» — инцидент 2026-12-03). До
			// появления лёгкого яруса такие сообщения едут в полный ран,
			// где инструменты настоящие (дороже, но честно).
			if output.Execution == "lightweight_tools" {
				decision.Execution = "agent_execution"
			} else {
				decision.Execution = output.Execution
			}
		case "clarification":
			decision.Operation = "clarify"
			decision.RequiresClarification = true
		default:
			decision.Operation = "respond"
			decision.Execution = output.Execution
		}
		decision.Confidence = output.Confidence
	}
	decision.RouterLevel = "fast_model"
	return decision
}

// validIntentClassification rejects schema violations: an unknown enum value
// or a wildly out-of-range confidence means the model did not follow the
// contract, and routing falls back instead of trusting it.
func validIntentClassification(output ConversationMessageClassifyOutput) bool {
	switch output.Intent {
	case "discussion", "question", "information_request", "task_request", "task_amendment",
		"task_status", "cancellation", "approval", "feedback", "instruction", "greeting", "unknown":
	default:
		return false
	}
	switch output.Execution {
	case "direct", "lightweight_tools", "agent_execution", "delegated_execution", "clarification":
	default:
		return false
	}
	return output.Confidence >= 0 && output.Confidence <= 1
}

// classifierSystemPrompt is the complete level-2 contract: structured JSON
// only, no tool execution, no consequential actions.
const classifierSystemPrompt = `You classify one user message for a workspace assistant. Reply with ONLY minified JSON, no prose: {"intent":string,"execution":string,"confidence":number,"requires_clarification":boolean}. intent is one of discussion|question|information_request|task_request|task_amendment|task_status|cancellation|approval|feedback|instruction|greeting|unknown. execution is one of direct|lightweight_tools|agent_execution|delegated_execution|clarification. Use agent_execution only when the message clearly asks for work that needs tools or long-running effort (research, code changes, deployment, analysis); use lightweight_tools only when the message asks for a small concrete action that needs a tool (record a rule or fact, update a knowledge-base entry, write an artifact, a lookup the conversation depends on); use clarification when the message is too ambiguous to act on safely; otherwise direct. Questions about the user's OWN day, tasks or calendar ("what is left for me today", "что мне осталось сделать сегодня", "мой план дня", "check my calendar") are information_request with execution direct: the assistant answers them from the user's personal day plan with a built-in lookup. They are never task_request, never agent_execution, and never need a project. Judge the message AGAINST the recent conversation when it is provided: bare confirmations, amendments, decisions and «remember this rule» continuations inherit the intent of the work they reply to — never classify them as bare discussion. confidence in [0,1] reflects classification certainty. You never execute anything and never decide permissions.`

// modelConversationClassifier wires the level-2 stage to the shared model
// gateway. The lead agent's own model serves the classification: routing must
// not depend on a separately provisioned classifier deployment, and the
// prompt is small enough that latency stays acceptable.
func modelConversationClassifier(activities *kernelagent.Activities, store *workspace.Store, conversation workspace.Conversation, lead workspace.Agent) ConversationMessageClassifier {
	return func(ctx context.Context, input ConversationMessageClassifyInput) (ConversationMessageClassifyOutput, error) {
		var metadata map[string]any
		_ = json.Unmarshal(conversation.Metadata, &metadata)
		projectID, _ := metadata["project_id"].(string)
		model := lead.Model
		if model == "" && projectID != "" {
			if project, err := store.GetProject(ctx, projectID); err == nil {
				model = project.DefaultModel
			}
		}
		if model == "" {
			return ConversationMessageClassifyOutput{}, errors.New("no model available for intent classification")
		}
		prompt := fmt.Sprintf("Active task in this conversation: %v. Message has attachments: %v.\n%s\nMessage:\n%s",
			input.HasActiveTask, input.HasAttachments, formatClassifyHistory(input.History), truncateClassifyText(input.Text))
		completion, err := activities.CallModel(ctx, kernelagent.ModelRequest{
			Model: model, ProviderID: lead.Provider, Project: projectID,
			Messages: []llm.Message{{Role: "system", Content: classifierSystemPrompt}, {Role: "user", Content: prompt}},
		})
		if err != nil {
			return ConversationMessageClassifyOutput{}, err
		}
		var output ConversationMessageClassifyOutput
		if err := json.Unmarshal([]byte(strings.TrimSpace(completion.Content)), &output); err != nil {
			return ConversationMessageClassifyOutput{}, err
		}
		return output, nil
	}
}

func truncateClassifyText(text string) string {
	const max = 2000
	runes := []rune(strings.TrimSpace(text))
	if len(runes) > max {
		return string(runes[:max])
	}
	return string(runes)
}

// formatClassifyHistory renders the recent-conversation tail for the level-2
// prompt. Compact by design: last turns only, each line truncated, the whole
// block capped — the classifier must stay a fast cheap call (§11.1).
func formatClassifyHistory(history []ConversationMessageClassifyTurn) string {
	const maxTurns = 8
	const maxTurnChars = 400
	const maxTotalChars = 4000
	if len(history) == 0 {
		return ""
	}
	if len(history) > maxTurns {
		history = history[len(history)-maxTurns:]
	}
	var b strings.Builder
	b.WriteString("Recent conversation (oldest first):\n")
	for _, turn := range history {
		role := turn.Role
		if role != "agent" {
			role = "user"
		}
		text := strings.Join(strings.Fields(turn.Text), " ")
		runes := []rune(text)
		if len(runes) > maxTurnChars {
			text = string(runes[:maxTurnChars]) + "…"
		}
		line := role + ": " + text
		if b.Len()+len(line) > maxTotalChars {
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// conversationHistoryStore is the minimal surface conversationClassifyHistory
// needs — и production *workspace.Store, и канальные narrow-fake интерфейсы
// (conversationTurnStore) удовлетворяют ему структурно.
type conversationHistoryStore interface {
	ListConversationMessages(context.Context, string, int64, int) ([]workspace.ConversationMessage, error)
}

// conversationClassifyHistory loads the recent durable tail of a conversation
// for the classifier. Best-effort: routing must never fail because its
// optional context lookup did.
func conversationClassifyHistory(ctx context.Context, store conversationHistoryStore, conversation workspace.Conversation) []ConversationMessageClassifyTurn {
	after := conversation.LastMessageSequence - 12
	if after < 0 {
		after = 0
	}
	rows, err := store.ListConversationMessages(ctx, conversation.ID, after, 12)
	if err != nil {
		return nil
	}
	history := make([]ConversationMessageClassifyTurn, 0, len(rows))
	for _, row := range rows {
		text := strings.TrimSpace(conversationMessageText(row.Content))
		if text == "" {
			continue
		}
		role := "user"
		if row.SenderType == "agent" {
			role = "agent"
		}
		history = append(history, ConversationMessageClassifyTurn{Role: role, Text: text})
	}
	return history
}
