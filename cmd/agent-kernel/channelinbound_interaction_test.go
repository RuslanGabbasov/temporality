package main

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

// recordingProjector captures what projectPendingInteractions upserts.
type recordingProjector struct {
	*fakeInboundStore
	interactions []workspace.ConversationInteraction
}

func (p *recordingProjector) ResolveConversationSource(_ context.Context, _, _, address string) (workspace.Conversation, error) {
	return workspace.Conversation{ID: "conv-" + address}, nil
}

func (p *recordingProjector) CreateConversation(context.Context, *workspace.Conversation) error {
	return nil
}

func (p *recordingProjector) BindConversationSource(context.Context, string, string, string, string) error {
	return nil
}

func (p *recordingProjector) UpsertConversationInteraction(_ context.Context, interaction workspace.ConversationInteraction) error {
	p.interactions = append(p.interactions, interaction)
	return nil
}

func (p *recordingProjector) SetConversationInteractionStatus(context.Context, string, string, string, string) error {
	return nil
}

// The interaction id must hash the SAME natural key the upsert conflicts on
// (type, object, conversation). The old hash covered only (type, object), so
// the same ask projected into a second chat of the same user carried an id
// that already existed under the first chat's row: the triple conflict never
// fired, the primary key did, and the inbound loop re-projected the same
// failure on every pass — the postgres container wrote a 92G json log in a
// day and a half (the disk incident of 2026-11-30..12-01).
func TestProjectPendingInteractionsIdCoversTheConversation(t *testing.T) {
	projector := &recordingProjector{fakeInboundStore: &fakeInboundStore{}}
	loop := &channelInboundLoop{
		driver: &reviewEchoDriver{},
		store:  projector,
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	rows := []workspace.HumanRequest{{ID: "req-1"}}
	asks := []agent.PendingAsk{{RequestID: "req-1", UserID: "user-1"}}
	chatsByUser := map[string]agent.UserChats{
		"user-1": {UserID: "user-1", Chats: []string{"@alice", "@bob"}},
	}

	loop.projectPendingInteractions(context.Background(), rows, asks, chatsByUser)
	require.Len(t, projector.interactions, 2, "one interaction per chat")
	first, second := projector.interactions[0], projector.interactions[1]
	require.Equal(t, "conv-@alice", first.ConversationID)
	require.Equal(t, "conv-@bob", second.ConversationID)
	require.NotEqual(t, first.ID, second.ID,
		"the same ask in two chats must produce two rows, not a primary-key collision")

	// Re-projection (the loop's every pass) is idempotent per conversation:
	// the ids are stable, so the upsert takes the ON CONFLICT path, not a
	// fresh insert that can violate the primary key.
	loop.projectPendingInteractions(context.Background(), rows, asks, chatsByUser)
	require.Len(t, projector.interactions, 4)
	require.Equal(t, first.ID, projector.interactions[2].ID)
	require.Equal(t, second.ID, projector.interactions[3].ID)
	require.Equal(t, first.ID, "interaction-"+stableConversationKey(first.InteractionType, first.DomainObjectID, first.ConversationID))
}
