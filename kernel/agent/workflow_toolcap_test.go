package agent

import (
	"fmt"
	"testing"

	"github.com/temporality-project/temporality/kernel/llm"
)

// Деградировавший ответ модели тащит тысячи tool calls за раз (ран
// 2026-12-29: 4006 knowledge_lookup при finish_reason=length, 24
// уникальных). Cap обрезает веер детерминированно — первые cap по
// порядку — и не трогает ответ, который в лимит не попал.
func TestCapResponseToolCalls(t *testing.T) {
	calls := func(n int) []llm.ToolCall {
		out := make([]llm.ToolCall, n)
		for i := range out {
			out[i] = llm.ToolCall{ID: fmt.Sprintf("call_%03d", i), Name: "knowledge_lookup"}
		}
		return out
	}

	t.Run("under cap untouched", func(t *testing.T) {
		got := calls(3)
		if dropped := capResponseToolCalls(&got, 100); dropped != 0 {
			t.Fatalf("dropped = %d, want 0", dropped)
		}
		if len(got) != 3 {
			t.Fatalf("len = %d, want 3", len(got))
		}
	})

	t.Run("exactly cap untouched", func(t *testing.T) {
		got := calls(100)
		if dropped := capResponseToolCalls(&got, 100); dropped != 0 {
			t.Fatalf("dropped = %d, want 0", dropped)
		}
		if len(got) != 100 {
			t.Fatalf("len = %d, want 100", len(got))
		}
	})

	t.Run("over cap truncated to first cap", func(t *testing.T) {
		got := calls(4006)
		dropped := capResponseToolCalls(&got, 100)
		if dropped != 3906 {
			t.Fatalf("dropped = %d, want 3906", dropped)
		}
		if len(got) != 100 {
			t.Fatalf("len = %d, want 100", len(got))
		}
		// Детерминизм: остались именно первые 100 по порядку — replay
		// воспроизводит то же исполнение.
		if got[0].ID != "call_000" || got[99].ID != "call_099" {
			t.Fatalf("unexpected survivors: first=%s last=%s", got[0].ID, got[99].ID)
		}
	})

	t.Run("cap 0 drops everything", func(t *testing.T) {
		got := calls(2)
		if dropped := capResponseToolCalls(&got, 0); dropped != 2 || len(got) != 0 {
			t.Fatalf("dropped=%d len=%d, want 2/0", dropped, len(got))
		}
	})
}
