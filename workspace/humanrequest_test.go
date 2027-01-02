package workspace

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestScanHumanRequestIncludesThreadRef round-trips the conversation thread
// pointer (docs/channels.md §9) through the shared column list and scan —
// the position-sensitive wiring every human_request query goes through.
func TestScanHumanRequestIncludesThreadRef(t *testing.T) {
	now := time.Now()
	values := sliceRow{"op-2", "run-2", "proj", "agent-a", 3, "user:ruslan", "ruslan",
		"Ship?", "", []byte(`[]`), nil, "delivered", "slackbot", "1697000000.000100", "", "", "",
		0, "fallback", "", now, nil, nil, nil, "conversation-a", "version-a", "goal-2", "task-2", "artifact-2"}
	request, err := scanHumanRequest(values)
	require.NoError(t, err)
	require.Equal(t, "1697000000.000100", request.ThreadRef)
	require.Equal(t, "slackbot", request.Channel)
	require.Equal(t, "conversation-a", request.MatrixConversationID)
	require.Equal(t, "version-a", request.MatrixApprovalHash)
	// Team OS context rides at the tail of the shared column list (team-os.md §6.4).
	require.Equal(t, "goal-2", request.GoalID)
	require.Equal(t, "task-2", request.TaskID)
	require.Equal(t, "artifact-2", request.ArtifactID)
}

// TestThreadRefIsWrittenOnlyWhenEmpty guards the fill-when-empty contract of
// SetHumanRequestThreadRef at the source level (unit tests here have no
// database): thread_ref appears in the shared column list, the scan and the
// INSERT of CreateHumanRequest, its only UPDATE writes it when empty — the
// first thread (question post or user reply) stays the conversation anchor.
func TestThreadRefIsWrittenOnlyWhenEmpty(t *testing.T) {
	raw, err := os.ReadFile("humanrequest.go")
	require.NoError(t, err)
	source := string(raw)

	require.Contains(t, humanRequestColumns, "status, channel, thread_ref, source_message_ref, response")
	require.Contains(t, source, "&r.Status, &r.Channel, &r.ThreadRef, &r.SourceMessageRef, &r.Response")
	require.Contains(t, source, "status, channel, thread_ref, source_message_ref, timeout_seconds")

	update := "UPDATE human_request SET thread_ref = $2 WHERE id = $1 AND thread_ref = ''"
	require.Contains(t, source, update)
	// No other UPDATE may reassign the thread anchor.
	parts := strings.Split(source, "UPDATE human_request")
	require.Greater(t, len(parts), 1, "expected the known UPDATE statements to stay in place")
	for _, part := range parts[1:] {
		if where := strings.Index(part, "WHERE"); where > 0 {
			part = part[:where]
		}
		if strings.Contains(part, "thread_ref") {
			require.Contains(t, part, "SET thread_ref = $2",
				"the only thread_ref UPDATE must be the fill-when-empty pin")
		}
	}
}

// TestListHumanRequestSessionsMatchesLocalExecRequests guards the SQL join in
// ListHumanRequestSessions: local execution requests carry synthetic run_id
// values ("req-<id>-..." for background/task runs and "req-convrun-<conv>-
// ..." for conversation turns) and must resolve back to their work session
// without LIKE wildcard hazards ("_" in ids).
func TestListHumanRequestSessionsMatchesLocalExecRequests(t *testing.T) {
	raw, err := os.ReadFile("humanrequest.go")
	require.NoError(t, err)
	source := string(raw)

	start := strings.Index(source, "func (s *Store) ListHumanRequestSessions(")
	require.Greater(t, start, 0)
	end := strings.Index(source[start:], "func (s *Store) AnswerHumanRequest(")
	require.Greater(t, end, 0)
	body := source[start : start+end]

	require.Contains(t, body, "left(run_id, 4) = 'req-'")
	require.Contains(t, body, "l.ref_id = 'convrun-' || substr(h.local_req, 9)")
	require.Contains(t, body, "starts_with(h.local_req, ct.run_id || '-')")
	require.Contains(t, body, "regexp_replace(c.metadata->>'desktop_thread', '^(task|agent):', '')")
	require.Contains(t, body, "starts_with(h.local_req, substr(l.ref_id, 6) || '-')")
	require.NotContains(t, body, " LIKE ", "use starts_with instead of LIKE to avoid wildcard matching on '_'")
}
