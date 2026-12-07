package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/temporality-project/temporality/workspace"
)

func TestDesktopThreadKeyPrefersTask(t *testing.T) {
	key := desktopThreadKey(desktopSendMessageCommand{AgentTaskID: " at-1 ", AgentID: "agent-9"})
	if key != "task:at-1" {
		t.Fatalf("key = %q, want task:at-1", key)
	}
	if got := desktopThreadKey(desktopSendMessageCommand{AgentID: "agent-9"}); got != "agent:agent-9" {
		t.Fatalf("key = %q, want agent:agent-9", got)
	}
	if got := desktopThreadKey(desktopSendMessageCommand{}); got != "adhoc" {
		t.Fatalf("key = %q, want adhoc", got)
	}
}

func TestDesktopConversationContentRoundTrip(t *testing.T) {
	raw := desktopConversationContent("привет")
	if got := desktopConversationText(raw); got != "привет" {
		t.Fatalf("text = %q, want привет", got)
	}
	if got := desktopConversationText(json.RawMessage(`{"text":"ответ"}`)); got != "ответ" {
		t.Fatalf("text = %q, want ответ", got)
	}
}

func TestDesktopDialogFromConversationRoles(t *testing.T) {
	now := time.Now().UTC()
	human := desktopDialogFromConversation(workspace.ConversationMessage{
		ID: "m1", SenderType: "human", Status: "received", CreatedAt: now,
		Content: desktopConversationContent("вопрос"),
	})
	if human.Role != "user" || human.Content != "вопрос" || !human.Done {
		t.Fatalf("human projection wrong: %+v", human)
	}
	agent := desktopDialogFromConversation(workspace.ConversationMessage{
		ID: "m2", SenderType: "agent", Status: "processing", CreatedAt: now,
		Content: desktopConversationContent("думаю"),
	})
	if agent.Role != "agent" || agent.Done {
		t.Fatalf("agent projection wrong: %+v", agent)
	}
	agentDone := desktopDialogFromConversation(workspace.ConversationMessage{
		ID: "m3", SenderType: "agent", Status: "completed", CreatedAt: now,
		Content: desktopConversationContent("готово"),
	})
	if !agentDone.Done {
		t.Fatalf("completed agent message must be done: %+v", agentDone)
	}
}
