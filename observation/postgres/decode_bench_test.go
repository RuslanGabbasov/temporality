package postgres

import (
	"bytes"
	"encoding/json"
	"testing"
)

// One representative knowledge.proposed payload from the production stand:
// avg_data 802 B, a dozen flat keys plus two short string arrays — the shape
// loadEvents decodes ~96 K times per projection recompute.
var benchData = []byte(`{"knowledge_id":"supervisor-cd261d","proposition":"Gatekeeper v2 authenticates via a token file mounted at /var/run/gatekeeper/token; the client must re-read it on every request because the sidecar rotates it hourly.","kind":"claim","topics":["auth","gatekeeper","sidecar"],"entities":["gatekeeper","token-file"],"scope_kind":"project","rule":"extraction-v4","confidence":0.87,"extraction_run":"run-8f2a","source_hint":"h-1042","model":"glm-5.3-flash","latency_ms":1840,"tokens_in":912,"tokens_out":156}`)

func BenchmarkDecodeJSONObject(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = decodeJSONObject("src", "evt", benchData)
	}
}

// UseNumber skips float64 parsing and keeps numbers as json.Number —
// cheaper when consumers never read the numerics (knowledge.go reads only
// strings and string lists).
func BenchmarkDecodeJSONObjectUseNumber(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		dec := json.NewDecoder(bytes.NewReader(benchData))
		dec.UseNumber()
		var m map[string]any
		_ = dec.Decode(&m)
	}
}

// The floor: what the raw parse costs without building the map at all.
func BenchmarkDecodeRawMessage(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		var raw json.RawMessage
		_ = json.Unmarshal(benchData, &raw)
	}
}
