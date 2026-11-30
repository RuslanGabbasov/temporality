// modeljson extracts a JSON object from raw model output. Reasoning models
// inline <think>…</think> blocks into content, chatty models surround the
// payload with prose or markdown fences — none of that is worth failing a
// builder wizard over when the object itself is intact.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/llm"
)

// jsonRepairInstruction is the corrective user turn appended when the model
// answered in prose instead of JSON: showing the failed reply back reliably
// restores the format on the second attempt.
const jsonRepairInstruction = `Your previous reply was not the requested JSON object. Respond again with the single JSON object matching the schema — JSON only, no prose, no markdown fences.`

// backgroundModelCallBudget caps every background structured call end to end.
// The transports below deliberately have no total timeout: a slow-but-alive
// generation must run to completion, and the three stream watchdogs only cut
// SILENCE. That design has a blind spot the stand demonstrated every 4–6
// hours: a reasoning model that ignores the requested max_tokens (16384 on
// the wire, 131072 = 2^17 completion tokens delivered) and keeps DRIPPING
// generated tokens for 20–33 minutes — progress() feeds all three watchdogs,
// so nothing fires while one judge call blocks the sequential supervisor
// pass. Normal background calls finish in seconds (p99 ≈ 37s measured over
// three days of judge traffic), so five minutes is generous headroom; a
// monster is cut with a named error and the caller's retry (next pass) picks
// the case back up. A var so tests can shrink it.
var backgroundModelCallBudget = 5 * time.Minute

// streamOrComplete runs the structured call on the STREAMING transport
// first. The background JSON calls (extraction, skill drafts, judge
// verdicts) used to block on a gateway that accepts the request and then
// never answers: the blocking client burns its whole timeout, Temporal's
// StartToClose (started earlier, same budget) wins the race, and the failure
// reports a bare «StartToClose timeout» naming nothing. The stream carries
// three watchdogs instead — first token (~2min + payload prefill), idle
// silence (90s) and no-progress — so a parked gateway dies fast with a
// NAMED error, while a slow-but-alive generation runs to completion
// instead of being killed at a total timeout. A rejected envelope or a
// transport blip falls back to the blocking path, whose 400-ladder strips
// the offending fields — the fallback is time-boxed so it cannot hang the
// caller either.
func streamOrComplete(ctx context.Context, model *llm.Client, messages []llm.Message) (llm.Completion, error) {
	completion, err := model.StreamComplete(ctx, messages, nil, nil, llm.JSONMode())
	if err == nil {
		return completion, nil
	}
	if llm.StreamTimedOut(err) || ctx.Err() != nil {
		return llm.Completion{}, err
	}
	// A rate-limited gateway answers the blocking path exactly the same way:
	// the 400-ladder cannot strip a quota, and its retry ladder would hammer
	// the provider for the whole budget (the z.ai «Weekly/Monthly Limit
	// Exhausted» incident: every background call burned 180s on 429 retries
	// and surfaced as a nameless StartToClose). Fail fast with the provider's
	// own message — the retry policy above (Temporal) owns the backoff.
	if code, ok := llm.StatusOf(err); ok && code == http.StatusTooManyRequests {
		return llm.Completion{}, err
	}
	bctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	return model.Complete(bctx, messages, nil, llm.JSONMode())
}

// completeParsed runs one model call and parses the reply as JSON. It asks
// for JSON mode up front, repairs the common small-model breakage (raw
// control characters inside strings, trailing commas) without a second call,
// and falls back to a corrective retry when parsing still fails: small models
// occasionally answer conversationally despite instructions (and some
// providers ignore response_format altogether).
func completeParsed[T any](ctx context.Context, model *llm.Client, messages []llm.Message, parse func(string) (T, error)) (T, error) {
	var zero T
	// One total budget for the whole ladder (stream, empty-completion retry,
	// corrective retry): every transport below inherits it, and a caller with
	// its own shorter deadline (Temporal StartToClose) keeps the tighter one —
	// context.WithTimeout takes the minimum.
	budgetCtx, cancel := context.WithTimeout(ctx, backgroundModelCallBudget)
	defer cancel()
	completion, err := streamOrComplete(budgetCtx, model, messages)
	if err != nil {
		// The budget died: nothing below can succeed against a spent context —
		// name the budget instead of letting a bare «context deadline exceeded»
		// wander into the judge logs.
		if berr := budgetCtx.Err(); berr != nil {
			return zero, fmt.Errorf("background model call exceeded its %s budget: %w", backgroundModelCallBudget, err)
		}
		// Some providers answer json_object-mode requests with an EMPTY
		// completion (sporadically, mostly under long prompts). The retry
		// ladder inside Complete exhausts itself on those; a plain call
		// without response_format usually succeeds. One fallback round.
		if strings.Contains(err.Error(), "empty completion") {
			completion, err = model.Complete(budgetCtx, messages, nil)
			if err != nil {
				return zero, fmt.Errorf("model call failed (json mode and plain): %w", err)
			}
			parsed, parseErr := parse(completion.Content)
			if parseErr == nil {
				return parsed, nil
			}
			if repaired, changed := repairJSONLoose(completion.Content); changed {
				if parsed, err := parse(repaired); err == nil {
					return parsed, nil
				}
			}
		} else {
			return zero, fmt.Errorf("model call failed: %w", err)
		}
	}
	// Reasoning-first models under json_object mode sometimes put the whole
	// answer into reasoning_content and leave content empty — the parse then
	// chokes on an empty string. The reasoning text is the model's own answer
	// draft: use it.
	content := completion.Content
	if strings.TrimSpace(content) == "" && strings.TrimSpace(completion.Reasoning) != "" {
		content = completion.Reasoning
	}
	parsed, parseErr := parse(content)
	if parseErr == nil {
		return parsed, nil
	}
	if repaired, changed := repairJSONLoose(content); changed {
		if parsed, err := parse(repaired); err == nil {
			return parsed, nil
		}
	}
	// Corrective retry with the same reasoning fallback.
	retry := append(append(make([]llm.Message, 0, len(messages)+2), messages...),
		llm.Message{Role: "assistant", Content: completion.Content},
		llm.Message{Role: "user", Content: jsonRepairInstruction},
	)
	completion, err = model.Complete(budgetCtx, retry, nil, llm.JSONMode())
	if err != nil {
		if berr := budgetCtx.Err(); berr != nil {
			return zero, fmt.Errorf("background model call exceeded its %s budget: %w", backgroundModelCallBudget, err)
		}
		return zero, fmt.Errorf("model call failed: %w", err)
	}
	content = completion.Content
	if strings.TrimSpace(content) == "" && strings.TrimSpace(completion.Reasoning) != "" {
		content = completion.Reasoning
	}
	parsed, parseErr = parse(content)
	if parseErr == nil {
		return parsed, nil
	}
	if repaired, changed := repairJSONLoose(content); changed {
		if parsed, err := parse(repaired); err == nil {
			return parsed, nil
		}
	}
	return zero, parseErr
}

// extractJSONObject returns the most likely JSON object payload in content:
// leading/trailing prose, reasoning blocks and markdown fences are dropped.
// The string-aware balanced scan runs FIRST — a fence inside a string value
// (markdown bodies regularly contain them) must not be mistaken for a wrapper.
// Fence-stripping is the fallback for outputs that wrap the whole object in a
// code block. When no balanced object can be located the trimmed content is
// returned and ok is false, so the caller's json.Unmarshal reports a
// meaningful error.
func extractJSONObject(content string) (payload string, ok bool) {
	text := strings.TrimSpace(stripReasoning(content))
	if text == "" {
		return "", false
	}
	if payload, ok := balancedObject(text); ok {
		return payload, true
	}
	// Raw control characters inside string values (small-model breakage) make
	// candidates fail json.Valid — retry the scan over the repaired text.
	if repaired, changed := repairJSONLoose(text); changed {
		if payload, ok := balancedObject(repaired); ok {
			return payload, true
		}
	}
	// Fenced wrapper: the model wrapped the whole object in a code block.
	if start := strings.Index(text, "```"); start >= 0 {
		if nl := strings.IndexByte(text[start:], '\n'); nl > 0 {
			rest := text[start+nl+1:]
			if end := strings.LastIndex(rest, "```"); end >= 0 {
				fenced := strings.TrimSpace(rest[:end])
				if payload, ok := balancedObject(fenced); ok {
					return payload, true
				}
				if repaired, changed := repairJSONLoose(fenced); changed {
					if payload, ok := balancedObject(repaired); ok {
						return payload, true
					}
				}
			}
		}
	}
	return text, false
}

// balancedObject scans for the first balanced {…} whose content passes
// json.Valid — directly, or after the loose repair (raw newlines inside
// strings, trailing commas). String-aware: braces inside string values do
// not affect depth. The repaired candidate is returned so downstream
// unmarshals see valid JSON.
func balancedObject(text string) (string, bool) {
	depth, start := 0, -1
	inString, escaped := false, false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			case c < 0x20:
				// A raw control character inside a string poisons every
				// candidate from here on — no point continuing this scan.
				return "", false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 && start >= 0 {
					candidate := text[start : i+1]
					if json.Valid([]byte(candidate)) {
						return candidate, true
					}
					if repaired, changed := repairJSONLoose(candidate); changed && json.Valid([]byte(repaired)) {
						return repaired, true
					}
					start = -1
				}
			}
		}
	}
	return "", false
}

// repairJSONLoose normalizes the two breakage modes of small models against
// nested JSON schemas: raw control characters (newlines, tabs) inside string
// values, and trailing commas before a closing brace/bracket. Valid JSON
// passes through unchanged. Structural text outside strings is untouched.
func repairJSONLoose(s string) (string, bool) {
	var b strings.Builder
	b.Grow(len(s))
	inString, escaped := false, false
	changed := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inString {
			if escaped {
				escaped = false
				b.WriteByte(c)
				continue
			}
			switch c {
			case '\\':
				escaped = true
				b.WriteByte(c)
			case '"':
				inString = false
				b.WriteByte(c)
			case '\n':
				b.WriteString("\\n")
				changed = true
			case '\r':
				b.WriteString("\\r")
				changed = true
			case '\t':
				b.WriteString("\\t")
				changed = true
			default:
				if c < 0x20 {
					b.WriteString(fmt.Sprintf("\\u%04x", c))
					changed = true
				} else {
					b.WriteByte(c)
				}
			}
			continue
		}
		switch c {
		case '"':
			inString = true
			b.WriteByte(c)
		case ',', ']', '}':
			if c == ',' {
				j := i + 1
				for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\n' || s[j] == '\r') {
					j++
				}
				if j < len(s) && (s[j] == '}' || s[j] == ']') {
					changed = true
					continue // trailing comma: dropped
				}
			}
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), changed
}

// stripReasoning removes complete <think>…</think> blocks (some providers do
// not separate reasoning into its own field). An unclosed block is kept: its
// text may still contain the answer object, and the balanced scan above will
// salvage it if it does.
func stripReasoning(content string) string {
	lower := strings.ToLower(content)
	for {
		start := strings.Index(lower, "<think>")
		if start < 0 {
			return content
		}
		end := strings.Index(lower[start:], "</think>")
		if end < 0 {
			return content
		}
		end += start
		content = content[:start] + content[end+len("</think>"):]
		lower = strings.ToLower(content)
	}
}

// CompleteParsed is the exported form of completeParsed: feature packages
// that build their own JSON-mode prompts (saga curation, learning planner)
// get the same parse-and-repair ladder without reaching into internals.
func CompleteParsed[T any](ctx context.Context, model *llm.Client, messages []llm.Message, parse func(string) (T, error)) (T, error) {
	return completeParsed(ctx, model, messages, parse)
}
