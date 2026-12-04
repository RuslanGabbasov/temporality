package main

import (
	"regexp"
	"strings"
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
	// (deterministic | assistant | lead_first) — the regression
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
// work: the deterministic verdict steps aside and the assistant turn judges
// the full message with its own tools (смешанные случаи
// («проверь мой календарь и запусти отчёт») решает модель хода). Инцидент
// 2026-12-04: вопрос «Что мне сегодня еще осталось сделать?» классификатор
// свернул в запуск проектной задачи с выбором проекта, вместо того чтобы
// заглянуть в план дня и календарь пользователя.
var personalDayRequest = regexp.MustCompile(`(?i)` +
	`(?:мой|мои|мою|моего|моей|моих|моими|my)\s+(?:день|дневк\w*|план\w*|календар\w*|расписани\w*|задач\w*|встреч\w*|дел\w*|таск\w*|day|plans?|calendar|schedule|tasks?|meetings?|to-?dos?)` +
	`|что\s+(?:мне|у\s+меня)\b.{0,40}(?:осталось|сделать|запланировано|намечено|на\s+(?:сегодня|завтра|неделю))` +
	`|what(?:'s|\s+is)\s+(?:left\s+)?(?:for\s+me\b|on\s+(?:my\s+)?(?:plate|agenda|calendar)|my\s+(?:day|schedule))`)

// meetingSchedulingRequest is the meeting/созвон subject. Явный глагол задачи
// рядом с ним («создай встречу», «найди слот») — это планирование совместного
// времени, а не проектная работа: детерминистский вердикт уступает ход
// ассистенту, у которого есть find_slot по календарям. Без этого гейта
// «найди слот для встречи» уезжал в интейк-ран с выбором проекта.
var meetingSchedulingRequest = regexp.MustCompile(`(?i)(?:встреч|созвон|митинг|календар|слот|meetings?|slots?|booking)`)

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
	// A task verb aimed at the user's own day («проверь мой календарь») or at
	// a shared meeting («создай встречу с командой») is a personal lookup, not
	// project work: the blind verb verdict steps aside and the assistant turn
	// judges the full message with its own tools.
	verbs := explicitTaskRequest.MatchString(trimmed) || explicitTaskRequestRU.MatchString(trimmed)
	if hasAttachments || (verbs && !personalDayRequest.MatchString(trimmed) && !meetingSchedulingRequest.MatchString(trimmed)) {
		decision.Intent = "task_request"
		decision.Operation = "start"
		decision.Execution = "agent_execution"
		decision.Confidence = 0.96
	}
	return decision
}

// resolveConversationIntentCascade runs the routing cascade. Уровень 2
// (fast-model классификатор) выведен из пути решения: три инцидента подряд
// (2026-12-02/03/04) показали, что угадывание «ответ или запуск» на входе
// ломается в обе стороны. Вместо классификации — инверсия: всё, что не
// явный пинок и не продолжение активной работы, едет в ассистентский ход —
// быстрый ход lead-модели с инструментами (личные задачи, план дня, поиск
// по БЗ), который сам решает: ответить, записать задачу в WorkOS или
// предложить запуск (веб — карточка DISPATCH_TASK, каналы — явная реплика
// пользователя «запусти …», которая детерминистски даёт полный ран).
//
//	Level 1 deterministic — attachments, явные глаголы задачи (минус личные
//	             объекты). Высокая уверенность — сразу ран.
//	Level 3 lead-first — сообщение в разговоре с активной работой —
//	             продолжение по умолчанию.
//	Default assistant — всё остальное.
func resolveConversationIntentCascade(conversationID, text string, hasAttachments, hasActiveTask bool) ConversationIntentDecision {
	decision := resolveConversationIntent(conversationID, text, hasAttachments)
	if decision.Execution != "direct" {
		return decision // high-confidence deterministic outcome: no assistant turn
	}
	if hasActiveTask {
		// Lead-first: the discussion continues where the work lives.
		decision.RouterLevel = "lead_first"
		return decision
	}
	decision.Execution = "assistant"
	decision.RequiresTools = true
	decision.RouterLevel = "assistant"
	return decision
}
