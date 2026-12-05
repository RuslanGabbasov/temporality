package main

// Conversation routing (docs/conversational-runtime-refactoring.md §4):
// ASSISTANT-FIRST. Every ordinary message becomes one standard Assistant
// turn — the Lead decides the execution mode itself with its own tools
// (direct answer, tool operations, clarification, or escalation into the Task
// Runtime through start_background_task). The old semantic router is gone:
// regular expressions must not decide user intent, and the presence of an
// active task must never hijack the next message's route (incidents
// 2026-12-02/03/04: «исследуй …»-глаголы и lead-first уводили в запуск
// проектной задачи с выбором проекта там, где пользователь спрашивал про свой
// день). The router's remaining responsibility is mechanical: identify the
// target, normalize the message, create the conversational turn. Deterministic
// transport commands (cancellation, special protocols) are handled BEFORE the
// router and never reach it.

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
	// RouterLevel records which stage produced the decision. The cascade is
	// one stage now (assistant); the field survives for the routing
	// observability and the shadow comparison.
	RouterLevel string `json:"router_level"`
}

type ConversationTarget struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// resolveConversationIntent is the assistant-first verdict (§4.2): one
// standard Assistant turn for every ordinary message. Attachments no longer
// steer execution either (§4.1) — they ride the Lead turn with its analysis
// capabilities; if they need real work, the Lead escalates.
func resolveConversationIntent(conversationID, text string, hasAttachments bool) ConversationIntentDecision {
	_ = text
	_ = hasAttachments
	return ConversationIntentDecision{
		Target: ConversationTarget{Type: "conversation", ID: conversationID},
		Intent: "question", Operation: "respond", Execution: "assistant", Confidence: 0.9,
		RequiresTools: true, RouterLevel: "assistant",
	}
}

// resolveConversationIntentCascade is the single entry point for the
// transport loops and the /route compatibility endpoint. It used to run a
// three-level cascade (deterministic verbs → lead-first → assistant); the
// levels are gone — see resolveConversationIntent. The parameter list keeps
// hasAttachments for call-site clarity; the active-task flag is deleted from
// the contract entirely (Phase 2: «Наличие активной задачи не меняет маршрут
// нового сообщения»).
func resolveConversationIntentCascade(conversationID, text string, hasAttachments bool) ConversationIntentDecision {
	return resolveConversationIntent(conversationID, text, hasAttachments)
}
