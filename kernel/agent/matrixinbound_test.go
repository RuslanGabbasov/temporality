package agent

import (
	"encoding/json"
	"testing"
	"time"
)

func syncPayload(t *testing.T, nextBatch string, rooms map[string][]matrixRoomEvent) []byte {
	t.Helper()
	joined := make(map[string]matrixJoinedRoom, len(rooms))
	for roomID, events := range rooms {
		room := matrixJoinedRoom{}
		room.Timeline.Events = events
		joined[roomID] = room
	}
	response := matrixSyncResponse{NextBatch: nextBatch}
	response.Rooms.Join = joined
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func TestParseMatrixSyncKeepsTextMessagesOnly(t *testing.T) {
	askedAt := time.Now()
	body := syncPayload(t, "s2", map[string][]matrixRoomEvent{
		"!room:hs": {
			{Type: "m.room.member", Sender: "@u:hs", OriginServerTS: askedAt.Add(-time.Minute).UnixMilli(), Content: matrixEventContent{MsgType: "m.text", Body: "join"}},
			{Type: "m.room.message", Sender: "@u:hs", OriginServerTS: askedAt.UnixMilli(), Content: matrixEventContent{MsgType: "m.notice", Body: "notice"}},
			{Type: "m.room.message", Sender: "@u:hs", OriginServerTS: askedAt.UnixMilli(), Content: matrixEventContent{MsgType: "m.text", Body: "  "}},
			{Type: "m.room.message", Sender: "@u:hs", OriginServerTS: askedAt.UnixMilli(), Content: matrixEventContent{MsgType: "m.text", Body: " yes "}},
		},
	})
	since, messages, err := ParseMatrixSync(body)
	if err != nil {
		t.Fatal(err)
	}
	if since != "s2" {
		t.Fatalf("next batch: %q", since)
	}
	if len(messages) != 1 {
		t.Fatalf("expected 1 message, got %d", len(messages))
	}
	if messages[0].Body != "yes" || messages[0].RoomID != "!room:hs" || messages[0].Sender != "@u:hs" {
		t.Fatalf("unexpected message: %+v", messages[0])
	}
	if !messages[0].Timestamp.Equal(time.UnixMilli(askedAt.UnixMilli())) {
		t.Fatalf("timestamp not converted: %+v", messages[0])
	}
}

func TestParseMatrixSyncIgnoresEditsAndRedactions(t *testing.T) {
	// Оригинал и отдельная реплика принимаются, правка и удаление не становятся сообщениями.
	_, messages, err := ParseMatrixSync([]byte(`{"rooms":{"join":{"!room:hs":{"timeline":{"events":[
		{"type":"m.room.message","event_id":"$root","sender":"@owner:hs","content":{"msgtype":"m.text","body":"original"}},
		{"type":"m.room.message","event_id":"$edit","sender":"@owner:hs","content":{"msgtype":"m.text","body":"edited","m.relates_to":{"rel_type":"m.replace","event_id":"$root"}}},
		{"type":"m.room.redaction","event_id":"$delete","sender":"@owner:hs","redacts":"$root","content":{}},
		{"type":"m.room.message","event_id":"$new","origin_server_ts":1,"sender":"@owner:hs","content":{"msgtype":"m.text","body":"follow-up","m.relates_to":{"rel_type":"m.thread","event_id":"$root"}}}
	]}}}}}`))
	if err != nil || len(messages) != 2 {
		t.Fatalf("messages=%+v err=%v", messages, err)
	}
	if messages[0].Body != "original" || messages[1].Body != "follow-up" || messages[1].SourceThreadID != "$root" {
		t.Fatalf("unexpected accepted messages: %+v", messages)
	}
}

func TestParseMatrixSyncCapturesFileMessages(t *testing.T) {
	at := time.Now()
	body := syncPayload(t, "s4", map[string][]matrixRoomEvent{
		"!room:hs": {
			{Type: "m.room.message", Sender: "@u:hs", OriginServerTS: at.UnixMilli(), Content: matrixEventContent{MsgType: "m.file", Body: "here is the export", Filename: "skills-export.zip", URL: "mxc://hs/abc123"}},
			{Type: "m.room.message", Sender: "@u:hs", OriginServerTS: at.UnixMilli(), Content: matrixEventContent{MsgType: "m.image", Body: "screenshot.png", URL: "mxc://hs/img"}},
			{Type: "m.room.message", Sender: "@u:hs", OriginServerTS: at.UnixMilli(), Content: matrixEventContent{MsgType: "m.file", Filename: "broken.zip"}},
			{Type: "m.room.message", Sender: "@u:hs", OriginServerTS: at.UnixMilli(), Content: matrixEventContent{MsgType: "m.text", Body: "plain text still works"}},
		},
	})
	_, messages, err := ParseMatrixSync(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 3 {
		t.Fatalf("expected 3 messages (file, image, text), got %d", len(messages))
	}
	file := messages[0]
	if file.URL != "mxc://hs/abc123" || file.Filename != "skills-export.zip" || file.Body != "here is the export" {
		t.Fatalf("file message not captured: %+v", file)
	}
	image := messages[1]
	if image.Filename != "screenshot.png" {
		t.Fatalf("filename should fall back to body: %+v", image)
	}
	if messages[2].URL != "" {
		t.Fatalf("text message must not carry a file URL: %+v", messages[2])
	}
}

func TestParseMatrixSyncFileWithoutURLIsIgnored(t *testing.T) {
	at := time.Now()
	body := syncPayload(t, "s5", map[string][]matrixRoomEvent{
		"!room:hs": {
			{Type: "m.room.message", Sender: "@u:hs", OriginServerTS: at.UnixMilli(), Content: matrixEventContent{MsgType: "m.file", Body: "nameless", URL: ""}},
		},
	})
	_, messages, err := ParseMatrixSync(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 0 {
		t.Fatalf("file without content URI must be ignored, got %+v", messages)
	}
}

func TestParseMatrixSyncOrdersChronologically(t *testing.T) {
	base := time.Now()
	body := syncPayload(t, "s3", map[string][]matrixRoomEvent{
		"!b:hs": {{Type: "m.room.message", Sender: "@u:hs", OriginServerTS: base.Add(2 * time.Second).UnixMilli(), Content: matrixEventContent{MsgType: "m.text", Body: "second"}}},
		"!a:hs": {
			{Type: "m.room.message", Sender: "@u:hs", OriginServerTS: base.Add(time.Second).UnixMilli(), Content: matrixEventContent{MsgType: "m.text", Body: "first"}},
			{Type: "m.room.message", Sender: "@u:hs", OriginServerTS: base.UnixMilli(), Content: matrixEventContent{MsgType: "m.text", Body: "zero"}},
		},
	})
	_, messages, err := ParseMatrixSync(body)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{messages[0].Body, messages[1].Body, messages[2].Body}
	want := []string{"zero", "first", "second"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order: got %v want %v", got, want)
		}
	}
}

// A Matrix reply preserves both the exact replied-to event and the thread
// root, so the matcher can select one interaction inside a shared thread.
// TestParseMatrixSyncSurfacesEncryptedEvents: E2EE payloads the plaintext
// transport cannot read surface as Encrypted messages instead of vanishing —
// the pipeline must be able to refuse them loudly, or an encrypted room makes
// the bot silently dead for that user while everyone else gets answers.
func TestParseMatrixSyncSurfacesEncryptedEvents(t *testing.T) {
	at := time.Now()
	body := syncPayload(t, "s7", map[string][]matrixRoomEvent{
		"!room:hs": {
			{Type: "m.room.encrypted", EventID: "$enc", Sender: "@u:hs", OriginServerTS: at.UnixMilli()},
			{Type: "m.room.message", EventID: "$txt", Sender: "@u:hs", OriginServerTS: at.UnixMilli(), Content: matrixEventContent{MsgType: "m.text", Body: "hello"}},
		},
	})
	_, messages, err := ParseMatrixSync(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(messages))
	}
	if !messages[0].Encrypted || messages[0].EventID != "$enc" || messages[0].Sender != "@u:hs" {
		t.Fatalf("encrypted event not surfaced: %+v", messages[0])
	}
	if messages[1].Encrypted || messages[1].Body != "hello" {
		t.Fatalf("plain message mangled: %+v", messages[1])
	}
	// The flag rides into the channel-neutral model…
	normalized := matrixNormalized(messages)
	if len(normalized) != 2 || !normalized[0].Encrypted || normalized[1].Encrypted {
		t.Fatalf("normalized flags: %+v", normalized)
	}
	// …and an unreadable message can never be matched as a reply — even
	// against a perfectly eligible open ask in the same chat.
	replies := MatchChannelReplies(normalized[:1], []PendingAsk{{
		RequestID: "op", RunID: "run", ProjectID: "p", UserID: "u",
		CreatedAt: at.Add(-time.Minute),
	}}, []UserChats{{UserID: "u", Chats: []string{"!room:hs"}}}, "")
	if len(replies) != 0 {
		t.Fatalf("an unreadable message must never answer an ask: %+v", replies)
	}
}

func TestParseMatrixSyncThreadedReply(t *testing.T) {
	body := []byte(`{
		"next_batch": "s1",
		"rooms": {"join": {"!room:example.org": {"timeline": {"events": [
			{"type": "m.room.message", "event_id": "$root", "sender": "@user:org", "origin_server_ts": 1000,
			 "content": {"msgtype": "m.text", "body": "question"}},
			{"type": "m.room.message", "event_id": "$reply1", "sender": "@user:org", "origin_server_ts": 2000,
			 "content": {"msgtype": "m.text", "body": "threaded answer",
				"m.relates_to": {"rel_type": "m.thread", "event_id": "$root",
					"m.in_reply_to": {"event_id": "$prompt2"}}}},
			{"type": "m.room.message", "event_id": "$reply2", "sender": "@user:org", "origin_server_ts": 3000,
			 "content": {"msgtype": "m.text", "body": "plain reply",
				"m.in_reply_to": {"event_id": "$reply1"}}}
		]}}}}
	}`)
	_, messages, err := ParseMatrixSync(body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(messages) != 3 {
		t.Fatalf("messages = %d, want 3", len(messages))
	}
	// The question itself carries no anchor.
	if messages[0].EventID != "$root" || messages[0].ReplyTo != "" {
		t.Fatalf("root = %v replyTo %q, want empty", messages[0].EventID, messages[0].ReplyTo)
	}
	// Preserve both the exact reply target and its thread anchor.
	if messages[1].ReplyTo != "$prompt2" || messages[1].SourceThreadID != "$root" {
		t.Fatalf("threaded reply target=%q thread=%q, want $prompt2/$root", messages[1].ReplyTo, messages[1].SourceThreadID)
	}
	// A plain reply keeps its replied-to event.
	if messages[2].ReplyTo != "$reply1" {
		t.Fatalf("plain replyTo = %q, want $reply1", messages[2].ReplyTo)
	}
}
