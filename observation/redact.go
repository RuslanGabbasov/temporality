package observation

import (
	"regexp"
)

// Secret patterns recognized in event payloads on journal ingest — the second
// line of defense after boundary resolution (docs/secrets-management.md §4.3).
// Only well-known, high-confidence token shapes are rewritten: a broad
// "looks secretish" heuristic would corrupt legitimate payloads.
//
// Word-initial patterns carry a \b guard: a secret starts at a token
// boundary, never inside a longer word. Without it the openai pattern matched
// the "sk-" inside ordinary run ids ("matrix-task-<hex>-run…") and ingest
// rewrote parent_run_id/child_run_id into "matrix-ta<redacted:openai_key>",
// severing the delegation links the runs list, cost breakdown and org
// attribution build on.
var secretPatterns = []struct {
	kind   string
	regexp *regexp.Regexp
}{
	{"github_token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`)},
	{"github_pat", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`)},
	{"aws_access_key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}`)},
	{"slack_token", regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`)},
	{"openai_key", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`)},
	{"anthropic_key", regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}`)},
	{"google_api_key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}`)},
	{"private_key_block", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
	{"bearer_header", regexp.MustCompile(`\b(?i)bearer\s+[A-Za-z0-9._~+/-]{20,}={0,2}`)},
}

// RedactString rewrites every recognized secret-looking token in s with
// <redacted:kind>. It is deterministic: the same input always yields the same
// output, which keeps idempotent re-ingestion stable.
func RedactString(s string) string {
	for _, pattern := range secretPatterns {
		if pattern.regexp.MatchString(s) {
			s = pattern.regexp.ReplaceAllString(s, "<redacted:"+pattern.kind+">")
		}
	}
	return s
}

// RedactEvent rewrites secret-looking values inside an event's Data, in string
// values and stringified JSON nested inside them. Keys are left intact so the
// payload structure stays inspectable.
func RedactEvent(event *Event) {
	for key, value := range event.Data {
		event.Data[key] = redactValue(value)
	}
}

func redactValue(value any) any {
	switch typed := value.(type) {
	case string:
		return RedactString(typed)
	case map[string]any:
		for key, inner := range typed {
			typed[key] = redactValue(inner)
		}
		return typed
	case []any:
		for i, inner := range typed {
			typed[i] = redactValue(inner)
		}
		return typed
	default:
		return value
	}
}

// HasSecrets reports whether a string carries any recognized secret pattern —
// used by tests and by emit-side callers that want to know before sending.
func HasSecrets(s string) bool {
	for _, pattern := range secretPatterns {
		if pattern.regexp.MatchString(s) {
			return true
		}
	}
	return false
}
