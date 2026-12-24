package main

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

func TestGenerateEgressConfigPrivateDenyAndExplicitAllow(t *testing.T) {
	agents := []workspace.Agent{
		{ID: "researcher", NetworkAccess: boolPtr(true), EgressAllowlist: []string{"api.github.com", "10.20.30.0/24", "gitlab.corp"}},
		{ID: "writer", NetworkAccess: boolPtr(true)},
	}
	conf, ports := generateEgressConfig(agents)

	// Stable sorted order: researcher's block comes first.
	if strings.Index(conf, "agent researcher") > strings.Index(conf, "agent writer") {
		t.Fatalf("agent blocks are not sorted: %s", conf)
	}
	// researcher: explicit entries (including the private CIDR) allowed.
	if !strings.Contains(conf, "acl p_researcher_dom dstdomain .api.github.com .gitlab.corp") {
		t.Fatalf("researcher domain ACL missing: %s", conf)
	}
	if !strings.Contains(conf, "acl p_researcher_dst dst 10.20.30.0/24") {
		t.Fatalf("researcher CIDR ACL missing: %s", conf)
	}
	if !strings.Contains(conf, "http_access allow p_researcher p_researcher_dst") {
		t.Fatalf("researcher CIDR allow missing: %s", conf)
	}
	// Public internet for network-on agents.
	if !strings.Contains(conf, "http_access allow p_researcher !private_nets") {
		t.Fatalf("researcher public allow missing: %s", conf)
	}
	// The private deny must come AFTER the explicit allow rules (order is the
	// semantics), and the blanket deny closes the config.
	if strings.LastIndex(conf, "deny private_nets") > strings.LastIndex(conf, "http_access allow p_researcher p_researcher_dst") && strings.Contains(conf, "deny private_nets !") {
		t.Fatalf("unexpected deny-private ordering")
	}
	if !strings.Contains(conf, "http_access deny all") {
		t.Fatalf("final deny missing")
	}
	// Both network-on agents got ports; the port map drives the sandbox env.
	if ports["researcher"] == 0 || ports["writer"] == 0 {
		t.Fatalf("ports not assigned: %+v", ports)
	}
	if ports["researcher"] == ports["writer"] {
		t.Fatalf("ports collide: %+v", ports)
	}
}

func TestGenerateEgressConfigNoNetworkNoPublic(t *testing.T) {
	conf, ports := generateEgressConfig([]workspace.Agent{
		{ID: "local-only"},
	})
	if _, ok := ports["local-only"]; ok {
		t.Fatalf("network-off agent must not get a public port: %+v", ports)
	}
	if strings.Contains(conf, "http_access allow p_local-only !private_nets") {
		t.Fatalf("network-off agent must not get a public allow")
	}
}

// The allowlist works independently of the public-network toggle: an agent
// with network OFF and destinations listed gets a port and an explicit-allow
// block, but NO public-internet rule.
func TestGenerateEgressConfigAllowlistOnlyAgent(t *testing.T) {
	conf, ports := generateEgressConfig([]workspace.Agent{
		{ID: "scoped", EgressAllowlist: []string{"gitlab.corp", "10.20.30.0/24"}},
	})
	if ports["scoped"] == 0 {
		t.Fatalf("allowlist-only agent must get a port: %+v", ports)
	}
	if !strings.Contains(conf, "http_port "+fmt.Sprint(ports["scoped"])) {
		t.Fatalf("port not declared: %s", conf)
	}
	if !strings.Contains(conf, "http_access allow p_scoped p_scoped_dst") {
		t.Fatalf("explicit CIDR allow missing: %s", conf)
	}
	if strings.Contains(conf, "http_access allow p_scoped !private_nets") {
		t.Fatalf("public allow must be absent for an allowlist-only agent")
	}
}

func TestGenerateEgressConfigDeterministic(t *testing.T) {
	agents := []workspace.Agent{
		{ID: "b", NetworkAccess: boolPtr(true), EgressAllowlist: []string{"a.com"}},
		{ID: "a", NetworkAccess: boolPtr(true), EgressAllowlist: []string{"b.com"}},
	}
	conf1, ports1 := generateEgressConfig(agents)
	conf2, ports2 := generateEgressConfig(agents)
	if conf1 != conf2 || ports1["a"] != ports2["a"] || ports1["b"] != ports2["b"] {
		t.Fatalf("generation is not deterministic")
	}
}

func TestAssignEgressPortNoCollision(t *testing.T) {
	used := map[int]bool{3128: true}
	first := assignEgressPort("agent", used, nil)
	second := assignEgressPort("agent", used, nil)
	if first == second {
		t.Fatalf("collision probing failed: %d twice", first)
	}
	if first < 31301 || first >= 31301+400 {
		t.Fatalf("port out of pool: %d", first)
	}
}

func boolPtr(b bool) *bool { return &b }

// ---------------------------------------------------------------------------
// Наблюдение сетевой активности прокси (docs/uee-execution-control-fixes.md §6.5)
// ---------------------------------------------------------------------------

func TestGenerateEgressConfigObservabilityFormat(t *testing.T) {
	conf, _ := generateEgressConfig([]workspace.Agent{
		{ID: "agent-1", NetworkAccess: boolPtr(true)},
	})
	require.Contains(t, conf, "logformat temporality", "access log должен нести localport (§6.5)")
	require.Contains(t, conf, "access_log /var/log/squid/access.log temporality")
	// Регрессия 2026-12-24: токен %9d не существует в logformat squid — конфиг
	// падал на FATAL при каждом reconfigure, и работающий squid молча держал
	// старый конфиг без allowlist'ов (все CONNECT на записанные хосты — 403).
	// Явный белый список токенов: любые "%<токен>", которых squid не знает,
	// невалидны; ширина/точность (%6tr, %03>Hs) — часть токена.
	line := strings.SplitN(conf, "logformat temporality ", 2)[1]
	line = strings.SplitN(line, "\n", 2)[0]
	// Токены logformat ищем регэкспом: между токенами могут быть литералы
	// без пробелов (%Ss/%03>Hs — код, слэш, код). Формат токена:
	// %[<|>][ширина][точность]код; код — буквы (учитываем регистр).
	re := regexp.MustCompile(`%[<>]?[0-9]*[A-Za-z]+`)
	for _, token := range re.FindAllString(line, -1) {
		rest := strings.TrimPrefix(token, "%")
		if strings.HasPrefix(rest, "<") || strings.HasPrefix(rest, ">") {
			rest = rest[1:]
		}
		rest = strings.TrimLeft(rest, "0123456789")
		require.Contains(t, validSquidLogTokens, rest,
			"logformat содержит токен, которого нет в squid: %s — reconfigure фейлится молча", token)
	}
}

// validSquidLogTokens — коды logformat, использованные генератором и
// проверенные на живом squid 6.13 (`squid -k parse`, ubuntu/squid:latest).
// Направление (<|>) и ширина/точность в код не входят: %>a = направление «>»
// + код «a» (client IP), %03>Hs = «>» + «Hs» с точностью 3.
var validSquidLogTokens = map[string]bool{
	"ts": true, "tr": true, "a": true, "lp": true, "Ss": true,
	"Hs": true, "st": true, "rm": true, "ru": true, "Sh": true, "A": true,
}

func TestParseEgressAccessLine(t *testing.T) {
	ports := EgressPorts{"agent-1": 31305, "default": 3128}

	fact, eventType, ok := parseEgressAccessLine(
		"1766000000.123    42 172.18.0.5 31305 TCP_TUNNEL/200   5432 CONNECT db.internal:5432 HIER_DIRECT/10.0.0.9", ports)
	require.True(t, ok)
	require.Equal(t, execstream.TypeNetworkConnectionObserved, eventType)
	require.Equal(t, "db.internal", fact.Host)
	require.Equal(t, 5432, fact.Port)
	require.Equal(t, "tcp", fact.Protocol)
	require.Equal(t, "agent-1", fact.Initiator, "инициатор — агент по локальному порту (§6.5)")
	require.Equal(t, "10.0.0.9", fact.IP)
	require.Equal(t, 200, fact.Status)
	require.Equal(t, "connected", fact.Result)

	denied, eventType, ok := parseEgressAccessLine(
		"1766000000.200     1 172.18.0.5 31305 TCP_DENIED/403     0 GET http://169.254.169.254/latest/meta-data HIER_NONE/-", ports)
	require.True(t, ok)
	require.Equal(t, execstream.TypeNetworkDenied, eventType)
	require.Equal(t, "169.254.169.254", denied.Host)
	require.Equal(t, 80, denied.Port)
	require.Equal(t, "http", denied.Protocol)
	require.Equal(t, "denied", denied.Result)
	require.Equal(t, "denied", denied.Decision)
	require.Equal(t, "egress.squid_policy", denied.Policy)

	failed, eventType, ok := parseEgressAccessLine(
		"1766000000.300     2 172.18.0.5 31305 TCP_MISS/503     0 GET http://api.example.com/v1 HIER_DIRECT/93.184.216.34", ports)
	require.True(t, ok)
	require.Equal(t, execstream.TypeNetworkFailed, eventType)
	require.Equal(t, "failed", failed.Result)

	// Path URL не сохраняется (§6.5): только host/порт/протокол.
	require.NotContains(t, fmt.Sprint(failed), "/v1")

	// Неизвестный порт — инициатор не выдумывается (§6.6).
	unknown, _, ok := parseEgressAccessLine(
		"1766000000.400     1 172.18.0.5 3128 TCP_TUNNEL/200  10 CONNECT x.example:443 HIER_DIRECT/10.0.0.1", ports)
	require.True(t, ok)
	require.Empty(t, unknown.Initiator)

	// Короткая строка — не событие.
	_, _, ok = parseEgressAccessLine("1766000000.500 1 172.18.0.5", ports)
	require.False(t, ok)
}
