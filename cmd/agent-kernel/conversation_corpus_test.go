package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/workspace"
)

// corpusCase mirrors testdata/conversation_corpus.json
// (docs/conversational-runtime.md §20).
type corpusCase struct {
	Name        string `json:"name"`
	Category    string `json:"category"`
	Text        string `json:"text"`
	ActiveTask  bool   `json:"active_task"`
	Attachments bool   `json:"attachments"`
	Expected    struct {
		Intent    string `json:"intent"`
		Execution string `json:"execution"`
		Level     string `json:"level"`
		Note      string `json:"note"`
	} `json:"expected"`
}

// corpusCategories is the §20 minimum category set: the corpus is incomplete
// (and the test fails) until every category has at least one pinned case.
var corpusCategories = []string{
	"simple_question", "discussion", "continuation", "topic_switch",
	"research_request", "development_request", "task_amendment", "task_status",
	"cancellation", "humanrequest_reply", "artifact_approval", "parallel_approvals",
	"multi_target", "question_during_task", "multi_task", "multi_source",
	"duplicate_message", "attachments", "ambiguous_command", "untrusted_instructions",
}

func loadCorpus(t *testing.T) []corpusCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/conversation_corpus.json")
	require.NoError(t, err)
	var corpus struct {
		Cases []corpusCase `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &corpus))
	require.NotEmpty(t, corpus.Cases)
	seen := map[string]bool{}
	for _, c := range corpus.Cases {
		require.NotEmpty(t, c.Category, "case %q needs a category", c.Name)
		seen[c.Category] = true
	}
	for _, cat := range corpusCategories {
		require.True(t, seen[cat], "corpus misses §20 category %q", cat)
	}
	return corpus.Cases
}

// scoreCase runs the cascade once: the router is deterministic, so one pass
// pins the whole decision. The ActiveTask case field documents the scenario —
// the assistant-first contract says it must NOT change the outcome.
func scoreCase(tc corpusCase) ConversationIntentDecision {
	return resolveConversationIntentCascade("corpus", tc.Text, tc.Attachments)
}

// TestRegressionCorpus is the §20 evaluation: the corpus pins what the
// router must decide, per category. A failure here is a routing regression —
// fix the router or consciously update the corpus in the same commit.
func TestRegressionCorpus(t *testing.T) {
	cases := loadCorpus(t)
	perCategory := map[string]int{}
	for _, tc := range cases {
		perCategory[tc.Category]++
		t.Run(tc.Category+"/"+tc.Name, func(t *testing.T) {
			t.Parallel()

			decision := scoreCase(tc)
			require.Equal(t, tc.Expected.Intent, decision.Intent, "intent")
			require.Equal(t, tc.Expected.Execution, decision.Execution, "execution")
			require.Equal(t, tc.Expected.Level, decision.RouterLevel, "router level")
		})
	}
	for _, cat := range corpusCategories {
		t.Logf("category %-22s cases: %d", cat, perCategory[cat])
	}
}

// TestShadowAgreement pins the semantic mapping between the legacy intake
// classification and the runtime decision (docs §23): what counts as
// agreement, what is a real disagreement, what cannot be compared.
func TestShadowAgreement(t *testing.T) {
	t.Parallel()
	row := func(level, execution string) workspace.RouterShadowRow {
		return workspace.RouterShadowRow{RuntimeLevel: level, RuntimeExecution: execution}
	}
	// legacy work verdicts against runtime work routes
	require.Equal(t, "agree", shadowAgreement("task", row("deterministic", "agent_execution")))
	require.Equal(t, "agree", shadowAgreement("task", row("deterministic", "delegated_execution")))
	// legacy task where runtime would have just chatted — the finding shadow mode exists for
	require.Equal(t, "disagree", shadowAgreement("task", row("deterministic", "direct")))
	require.Equal(t, "disagree", shadowAgreement("task", row("lead_first", "direct")))
	// amendment: new work OR continuation inside active work are both correct
	require.Equal(t, "agree", shadowAgreement("amendment", row("deterministic", "agent_execution")))
	require.Equal(t, "agree", shadowAgreement("amendment", row("lead_first", "direct")))
	require.Equal(t, "disagree", shadowAgreement("amendment", row("deterministic", "direct")))
	// conversation-served classes: прямой ответ, старая кларификация (строки
	// в БД живут дольше кода) и новый ассистентский ход — всё это «просто
	// разговор», т.е. согласие
	for _, legacy := range []string{"status", "reply", "chatter", "cancel"} {
		require.Equal(t, "agree", shadowAgreement(legacy, row("deterministic", "direct")), legacy)
		require.Equal(t, "agree", shadowAgreement(legacy, row("fast_model", "clarification")), legacy)
		require.Equal(t, "agree", shadowAgreement(legacy, row("assistant", "assistant")), legacy)
	}
	// legacy-задача, уехавшая в ассистентский ход — то же «задание ушло в болтовню»
	require.Equal(t, "disagree", shadowAgreement("task", row("assistant", "assistant")))
	require.Equal(t, "disagree", shadowAgreement("chatter", row("deterministic", "agent_execution")))
	// unknown label or an unscored message cannot be compared
	require.Equal(t, "incomparable", shadowAgreement("task", row("not_evaluated", "unknown")))
	require.Equal(t, "incomparable", shadowAgreement("hologram", row("deterministic", "direct")))
}

// TestShadowExcerpt pins the excerpt budget.
func TestShadowExcerpt(t *testing.T) {
	t.Parallel()
	require.Equal(t, "ok", shadowExcerpt("  ok\t"))
	long := make([]rune, shadowExcerptLen+50)
	for i := range long {
		long[i] = 'б'
	}
	require.Len(t, []rune(shadowExcerpt(string(long))), shadowExcerptLen)
}

// TestShadowDisabledBySetting pins the per-channel opt-out.
func TestShadowDisabledBySetting(t *testing.T) {
	t.Parallel()
	require.True(t, shadowEnabled(map[string]string{}), "default is on — shadow accumulates without anyone remembering a flag")
	require.True(t, shadowEnabled(map[string]string{"conversation_shadow_enabled": "true"}))
	require.False(t, shadowEnabled(map[string]string{"conversation_shadow_enabled": "false"}))
	require.False(t, shadowEnabled(map[string]string{"conversation_shadow_enabled": "0"}))
	require.False(t, shadowEnabled(map[string]string{"conversation_shadow_enabled": "off"}))
}
