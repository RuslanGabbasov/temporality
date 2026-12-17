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

// ---- Сужение ограничений (§7.2 «Изменить ограничения») ----

func TestMandateNarrowSpecFromValues(t *testing.T) {
	spec := MandateNarrowSpecFromValues(map[string]any{
		"operations":         []any{"shell.exec", "files.read"},
		"allowed_paths":      []any{"/srv/app"},
		"denied_paths":       []any{"/srv/app/.env"},
		"network_access":     "restricted",
		"allowed_hosts":      []any{"db.internal"},
		"allowed_ports":      []any{float64(5432), "8000"},
		"denied_hosts":       []any{"evil.internal"},
		"expires_in_seconds": float64(3600),
	})
	require.Equal(t, []string{"shell.exec", "files.read"}, spec.Operations)
	require.Equal(t, []string{"/srv/app"}, spec.AllowedPaths)
	require.Equal(t, []string{"/srv/app/.env"}, spec.DeniedPaths)
	require.Equal(t, "restricted", spec.NetworkAccess)
	require.Equal(t, []string{"db.internal"}, spec.AllowedHosts)
	require.Equal(t, []int{5432, 8000}, spec.AllowedPorts, "порты принимаются и числами, и строками")
	require.Equal(t, []string{"evil.internal"}, spec.DeniedHosts)
	require.Equal(t, 3600, spec.MaxDurationSeconds)
	// Пустые values — пустой spec (решение без ограничений ничего не меняет).
	require.Equal(t, MandateNarrowSpec{}, MandateNarrowSpecFromValues(nil))
}

func TestNarrowedMandateLimitsOnlyShrinks(t *testing.T) {
	current := map[string]any{
		"allowed_operations": []any{"shell.exec", "files.read", "files.write"},
		"allowed_paths":      []any{"/srv/app"},
		"denied_paths":       []any{"/srv/app/secrets"},
		"network_access":     "full",
		"network_policy": map[string]any{
			"allowed_hosts": []any{"*"},
			"allowed_ports": []any{float64(8000), float64(8001)},
			"denied_hosts":  []any{"evil.internal"},
		},
	}
	spec := MandateNarrowSpec{
		Operations:         []string{"shell.exec", "files.read"},
		AllowedPaths:       []string{"/srv/app/src"},
		DeniedPaths:        []string{"/srv/app/.env"},
		NetworkAccess:      "restricted",
		AllowedHosts:       []string{"api.example.com"},
		AllowedPorts:       []int{8000},
		DeniedHosts:        []string{"db.internal"},
		MaxDurationSeconds: 600,
	}
	limits, err := NarrowedMandateLimits(current, spec)
	require.NoError(t, err)
	require.Equal(t, []string{"shell.exec", "files.read"}, limits["allowed_operations"])
	require.Equal(t, []string{"/srv/app/src"}, limits["allowed_paths"])
	// Запреты объединяются (объединение — сужение).
	require.Equal(t, []string{"/srv/app/secrets", "/srv/app/.env"}, limits["denied_paths"])
	require.Equal(t, "restricted", limits["network_access"])
	policy := limits["network_policy"].(map[string]any)
	require.Equal(t, []string{"api.example.com"}, policy["allowed_hosts"])
	require.Equal(t, []int{8000}, policy["allowed_ports"])
	require.Equal(t, []string{"evil.internal", "db.internal"}, policy["denied_hosts"])
	require.Equal(t, float64(600), limits["max_duration_seconds"])
	// Общая гарантия «только ⊆» (§6.4 п.2) — без нарушений.
	require.Empty(t, MandateLimitsViolations(mandateWithoutNetworkPolicy(limits), mandateWithoutNetworkPolicy(current)))

	// Расширение перечня операций — отказ.
	_, err = NarrowedMandateLimits(current, MandateNarrowSpec{Operations: []string{"files.delete"}})
	require.Error(t, err)
	require.Contains(t, err.Error(), "files.delete")
	// Выход за пределы текущей области путей — отказ.
	_, err = NarrowedMandateLimits(current, MandateNarrowSpec{AllowedPaths: []string{"/etc"}})
	require.Error(t, err)
	require.Contains(t, err.Error(), "allowed_paths")
	// Расширение сетевого доступа — отказ.
	_, err = NarrowedMandateLimits(map[string]any{"network_access": "restricted"}, MandateNarrowSpec{NetworkAccess: "full"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "network_access")
	// Добавить хосты в пустой allowlist restricted (deny-all) — расширение.
	_, err = NarrowedMandateLimits(
		map[string]any{"network_access": "restricted"},
		MandateNarrowSpec{AllowedHosts: []string{"db.internal"}})
	require.Error(t, err)
	require.Contains(t, err.Error(), "allowed_hosts")
	// Сужение wildcard-списка до конкретного поддомена — допустимо.
	limits, err = NarrowedMandateLimits(
		map[string]any{
			"network_access": "restricted",
			"network_policy": map[string]any{"allowed_hosts": []any{"*.example.com"}},
		},
		MandateNarrowSpec{AllowedHosts: []string{"api.example.com"}})
	require.NoError(t, err)
	require.Equal(t, []string{"api.example.com"},
		limits["network_policy"].(map[string]any)["allowed_hosts"])
}

func TestNarrowedMandateExpiryShortensOnly(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	spec := MandateNarrowSpec{MaxDurationSeconds: 3600}
	// Без текущего срока сужение задаёт срок.
	expires := NarrowedMandateExpiry(nil, spec, now)
	require.NotNil(t, expires)
	require.Equal(t, now.Add(time.Hour), *expires)
	// Более поздний срок сокращается.
	later := now.Add(5 * time.Hour)
	expires = NarrowedMandateExpiry(&later, spec, now)
	require.Equal(t, now.Add(time.Hour), *expires)
	// Более короткий срок не продлевается.
	earlier := now.Add(10 * time.Minute)
	require.Equal(t, &earlier, NarrowedMandateExpiry(&earlier, spec, now))
	// Без срока в форме текущий срок остаётся.
	require.Equal(t, &earlier, NarrowedMandateExpiry(&earlier, MandateNarrowSpec{}, now))
}
