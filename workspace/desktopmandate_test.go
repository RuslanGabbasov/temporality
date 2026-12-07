package workspace

// Тесты наследования лимитов мандата (§9 Budget of Autonomy): дочерний мандат
// не шире родителя — множества по подмножеству (с паттернами родителя),
// бюджеты/токены/время ≤ родительских. SQL-слой живёт в *_live_test.

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMandateLimitsViolationsSetsMustBeSubsets(t *testing.T) {
	parent := map[string]any{
		"allowed_tools":      []string{"shell", "http", "db:*"},
		"allowed_resources":  []string{"repo:*", "db:orders"},
		"allowed_operations": []string{"read", "write", "exec"},
	}
	// Подмножество и паттерны родителя — допустимое наследование.
	require.Empty(t, MandateLimitsViolations(map[string]any{
		"allowed_tools":      []string{"shell", "db:orders"},
		"allowed_resources":  []string{"repo:backend"},
		"allowed_operations": []string{"read"},
	}, parent))

	// Элементы вне родительского множества — нарушения по каждому ключу.
	violations := MandateLimitsViolations(map[string]any{
		"allowed_tools":     []string{"docker"},
		"allowed_resources": []string{"host:prod"},
	}, parent)
	require.Len(t, violations, 2)
	require.Contains(t, violations[0], "allowed_tools: 'docker' not permitted by parent mandate")
	require.Contains(t, violations[1], "allowed_resources: 'host:prod' not permitted by parent mandate")

	// `*` родителя разрешает любой элемент, `prefix*` — по префиксу.
	require.Empty(t, MandateLimitsViolations(
		map[string]any{"allowed_data": []string{"anything", "prefix-1"}},
		map[string]any{"allowed_data": []string{"*", "nope"}}))
	require.Empty(t, MandateLimitsViolations(
		map[string]any{"allowed_data": []string{"prefix-1"}},
		map[string]any{"allowed_data": []string{"prefix*"}}))
	require.NotEmpty(t, MandateLimitsViolations(
		map[string]any{"allowed_data": []string{"other-1"}},
		map[string]any{"allowed_data": []string{"prefix*"}}))
}

func TestMandateLimitsViolationsBudgetsDoNotGrow(t *testing.T) {
	parent := map[string]any{
		"max_cost":             float64(10),
		"max_tokens":           float64(1000),
		"max_duration_seconds": float64(600),
		"max_delegations":      float64(2),
	}
	require.Empty(t, MandateLimitsViolations(map[string]any{
		"max_cost": float64(5), "max_tokens": float64(1000),
		"max_duration_seconds": float64(60), "max_delegations": 0,
	}, parent))

	violations := MandateLimitsViolations(map[string]any{
		"max_cost": float64(20), "max_tokens": float64(5000),
	}, parent)
	require.Len(t, violations, 2)
	require.Contains(t, violations[0], "max_cost 20 exceeds parent 10")
	require.Contains(t, violations[1], "max_tokens 5000 exceeds parent 1000")
}

func TestMandateLimitsViolationsUnsetParentLimitIsUnlimited(t *testing.T) {
	// Лимит, не заданный у родителя, неограничен (Option::None в протоколе).
	require.Empty(t, MandateLimitsViolations(
		map[string]any{"max_tokens": float64(500), "allowed_tools": []string{"shell"}},
		map[string]any{}))

	// Сетевая политика: allowed_hosts дочерней — подмножество родительской
	// (паттерны те же: `*` и `prefix*`, как protocol::matches_pattern).
	parent := map[string]any{"network_policy": map[string]any{"allowed_hosts": []string{"db:*", "api.example.com"}}}
	require.Empty(t, MandateLimitsViolations(
		map[string]any{"network_policy": map[string]any{"allowed_hosts": []string{"db:orders", "api.example.com"}}}, parent))
	require.NotEmpty(t, MandateLimitsViolations(
		map[string]any{"network_policy": map[string]any{"allowed_hosts": []string{"evil.example.com"}}}, parent))
}

func TestMandateActiveAt(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour)
	past := now.Add(-time.Hour)

	require.True(t, Mandate{ID: "m-1"}.ActiveAt(now), "без срока и без отзыва — действует")
	require.True(t, Mandate{ID: "m-2", ExpiresAt: &future}.ActiveAt(now))
	require.False(t, Mandate{ID: "m-3", ExpiresAt: &past}.ActiveAt(now), "истёкший не действует")
	require.False(t, Mandate{ID: "m-4", RevokedAt: &past}.ActiveAt(now), "отозванный не действует")
	require.True(t, Mandate{ID: "m-5", RevokedAt: &past}.Revoked())
}
