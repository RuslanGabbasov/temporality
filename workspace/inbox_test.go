package workspace

import (
	"strings"
	"testing"
)

// TestUnifiedInboxQueryShape pins the feed SQL at the source level. The feed
// must glue both inbound paths: the intake state machine and the conversation
// path (matrix threads, web chat) — recognized senders bypass
// workspace_inbound_message entirely, which is why the old tab stalled. The
// first human message of a conversation is «what was requested», the
// produced array is «what it generated».
func TestUnifiedInboxQueryShape(t *testing.T) {
	sql, args := unifiedInboxQuery("", "", 0)
	for _, fragment := range []string{
		"FROM workspace_inbound_message",
		"UNION ALL",
		"FROM conversation c",
		"m.conversation_id = c.id AND m.sender_type = 'human'",
		"ORDER BY m.sequence LIMIT 1",
		"c.metadata ? 'matrix_room_id'",
		"c.metadata ->> 'root_event_id'",
		"make_interval(secs => $1)",
		"ORDER BY created_at DESC, id DESC LIMIT $2",
	} {
		if !strings.Contains(sql, fragment) {
			t.Errorf("unified inbox query lost %q:\n%s", fragment, sql)
		}
	}
	// Default limit binds last; retention seconds bind first.
	if len(args) != 2 || args[1] != 100 {
		t.Errorf("default args = %v, want [retention 100]", args)
	}

	sql, args = unifiedInboxQuery("matrix", "failed", 600)
	if !strings.Contains(sql, "AND channel = $2") || !strings.Contains(sql, "AND status = $3") {
		t.Errorf("filters must bind as parameters:\n%s", sql)
	}
	if args[1] != "matrix" || args[2] != "failed" || args[3] != 500 {
		t.Errorf("args = %v, want [retention matrix failed 500] — limit clamped to the maximum", args)
	}
	if strings.Contains(sql, "//") {
		t.Errorf("Go comments inside SQL are a Postgres syntax error:\n%s", sql)
	}
}
