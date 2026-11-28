package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/temporality-project/temporality/workspace"
)

func TestStartMatrixTaskRejectsAnotherSender(t *testing.T) {
	origin := matrixConversationOrigin{RoomID: "!room:test", BotID: "@bot:test", RootEventID: "$root"}
	metadata, err := json.Marshal(origin)
	if err != nil {
		t.Fatal(err)
	}
	conversation := workspace.Conversation{ID: origin.conversationID(), OwnerID: "owner", Metadata: metadata}
	for _, tc := range []struct {
		name, requestSender, replySender string
	}{
		{"чужой исходный запрос", "other", "owner"},
		{"чужой ответ на уточнение", "owner", "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &intakeRunner{}
			_, started, err := runner.startMatrixTask(context.Background(), nil, conversation, workspace.Project{ID: "project"},
				[]workspace.ConversationMessage{
					{Sequence: 1, ID: "request", SenderType: "human", SenderID: tc.requestSender},
					{Sequence: 3, ID: "reply", SenderType: "human", SenderID: tc.replySender},
				}, 1)
			if started || err == nil || err.Error() != "start_task requires a request from the conversation owner" {
				t.Fatalf("expected ownership rejection, got started=%v, err=%v", started, err)
			}
		})
	}
}
