package execadapter

// Проверка общей операции CheckOperation (§4.5, §8.2): fail-closed,
// граница сегмента пути (как в workspace/mandatecheck_test.go), запрет
// обхода через "..", denied_paths.

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckOperationFailClosed(t *testing.T) {
	// Пустая политика запрещает всё (fail-closed).
	empty := PolicyView{}
	for _, operation := range []string{
		OperationExec, OperationFilesRead, OperationFilesWrite,
		OperationFilesList, OperationProcessTerminate, OperationArtifactTransfer,
		OperationPortsForward,
	} {
		err := CheckOperation(empty, operation, "")
		require.Error(t, err, operation)
		require.ErrorIs(t, err, ErrDenied, operation)
	}
	// Операция не в перечне — отказ; пустое имя операции — отказ.
	policy := PolicyView{AllowedOperations: []string{OperationExec}}
	require.ErrorIs(t, CheckOperation(policy, OperationFilesWrite, ""), ErrDenied)
	require.ErrorIs(t, CheckOperation(policy, "", ""), ErrDenied)
	// Операция в перечне без привязки к пути — разрешена.
	require.NoError(t, CheckOperation(policy, OperationExec, ""))
}

func TestCheckOperationPathBoundary(t *testing.T) {
	policy := PolicyView{
		AllowedOperations: []string{OperationFilesRead, OperationFilesList},
		AllowedPaths:      []string{"/projects/demo"},
	}
	// Внутри разрешённой области.
	require.NoError(t, CheckOperation(policy, OperationFilesRead, "/projects/demo/src/main.go"))
	require.NoError(t, CheckOperation(policy, OperationFilesList, "/projects/demo"))
	// Эквивалентность завершающего слэша.
	require.NoError(t, CheckOperation(policy, OperationFilesRead, "/projects/demo/sub/"))
	// Граница сегмента: /projects/demo2 — вне области.
	require.ErrorIs(t, CheckOperation(policy, OperationFilesRead, "/projects/demo2/x"), ErrDenied)
	// Вне области.
	require.ErrorIs(t, CheckOperation(policy, OperationFilesRead, "/etc/passwd"), ErrDenied)
	// Пустой AllowedPaths: непустой путь не разрешён никуда (fail-closed).
	noPaths := PolicyView{AllowedOperations: []string{OperationFilesRead}}
	require.ErrorIs(t, CheckOperation(noPaths, OperationFilesRead, "/projects/demo/x"), ErrDenied)
	// Несколько разрешённых областей.
	multi := PolicyView{
		AllowedOperations: []string{OperationFilesRead},
		AllowedPaths:      []string{"/projects/demo", "/var/lib/app"},
	}
	require.NoError(t, CheckOperation(multi, OperationFilesRead, "/var/lib/app/state.db"))
	require.ErrorIs(t, CheckOperation(multi, OperationFilesRead, "/var/lib/other"), ErrDenied)
}

func TestCheckOperationDeniedPaths(t *testing.T) {
	policy := PolicyView{
		AllowedOperations: []string{OperationFilesRead, OperationFilesWrite},
		AllowedPaths:      []string{"/projects/demo"},
		DeniedPaths:       []string{"/projects/demo/.env", "/projects/demo/secrets"},
	}
	// Явно запрещённый путь — отказ даже внутри allowed_paths.
	require.ErrorIs(t, CheckOperation(policy, OperationFilesRead, "/projects/demo/.env"), ErrDenied)
	require.ErrorIs(t, CheckOperation(policy, OperationFilesWrite, "/projects/demo/secrets/token"), ErrDenied)
	// Граница сегмента и для denied: соседний файл не попадает под запрет.
	require.NoError(t, CheckOperation(policy, OperationFilesRead, "/projects/demo/.envrc"))
	// Обычный файл проекта — разрешён.
	require.NoError(t, CheckOperation(policy, OperationFilesRead, "/projects/demo/main.go"))
}

func TestCheckOperationPathTraversal(t *testing.T) {
	policy := PolicyView{
		AllowedOperations: []string{OperationFilesRead, OperationFilesWrite},
		AllowedPaths:      []string{"/projects/demo"},
	}
	// Обход границы через .. — отказ («шелл-инъекция» пути).
	for _, target := range []string{
		"/projects/demo/../../etc/passwd",
		"/projects/demo/../demo2/x",
		"/projects/demo/..",
		"../etc/passwd",
		"..",
		"/projects/demo/src/../../../root/.ssh/id_rsa",
	} {
		err := CheckOperation(policy, OperationFilesRead, target)
		require.Error(t, err, target)
		require.ErrorIs(t, err, ErrDenied, target)
		require.Contains(t, err.Error(), "'..'", target)
	}
	// NUL в пути — отказ.
	require.ErrorIs(t, CheckOperation(policy, OperationFilesRead, "/projects/demo/\x00"), ErrDenied)
}

func TestCheckOperationPolicyErrorType(t *testing.T) {
	policy := PolicyView{AllowedOperations: []string{OperationExec}}
	err := CheckOperation(policy, OperationFilesWrite, "/projects/demo/x")
	require.ErrorIs(t, err, ErrDenied)
	var policyErr *PolicyError
	require.True(t, errors.As(err, &policyErr))
	require.Equal(t, OperationFilesWrite, policyErr.Operation)
	require.Equal(t, "/projects/demo/x", policyErr.Path)
	require.NotEmpty(t, policyErr.Reason)
}

func TestCheckNetworkEgress(t *testing.T) {
	policy := PolicyView{
		AllowedOperations: []string{OperationPortsForward},
		NetworkAccess:     NetworkAccessRestricted,
		AllowedHosts:      []string{"db.internal", "*.example.com", "10.0.0.5"},
		AllowedPorts:      []int{5432},
		DeniedHosts:       []string{"secret.example.com"},
	}
	// Разрешённый хост и порт проходят.
	require.NoError(t, CheckNetworkEgress(policy, OperationPortsForward, "db.internal", 5432))
	require.NoError(t, CheckNetworkEgress(policy, OperationPortsForward, "DB.INTERNAL.", 5432), "регистр и точка не важны")
	require.NoError(t, CheckNetworkEgress(policy, OperationPortsForward, "10.0.0.5", 5432), "IP по значению")
	// Чужой хост и чужой порт — отказ (fail-closed).
	err := CheckNetworkEgress(policy, OperationPortsForward, "evil.com", 5432)
	require.ErrorIs(t, err, ErrDenied)
	require.Contains(t, err.Error(), "allowed_hosts")
	err = CheckNetworkEgress(policy, OperationPortsForward, "db.internal", 22)
	require.ErrorIs(t, err, ErrDenied)
	require.Contains(t, err.Error(), "allowed_ports")
	// Wildcard-домен: поддомены — да, сам домен — нет.
	require.NoError(t, CheckNetworkEgress(policy, OperationPortsForward, "api.example.com", 5432))
	require.NoError(t, CheckNetworkEgress(policy, OperationPortsForward, "x.a.example.com", 5432))
	require.Error(t, CheckNetworkEgress(policy, OperationPortsForward, "example.com", 5432))
	// denied_hosts побеждает даже разрешённый wildcard (§11.3).
	err = CheckNetworkEgress(policy, OperationPortsForward, "secret.example.com", 5432)
	require.ErrorIs(t, err, ErrDenied)
	require.Contains(t, err.Error(), "denied_hosts")
}

func TestCheckNetworkEgressEmptyAllowlistSemantics(t *testing.T) {
	// Пустой allowlist при restricted — deny-all (loopback требует явного
	// перечисления).
	empty := PolicyView{NetworkAccess: NetworkAccessRestricted, AllowedOperations: []string{OperationPortsForward}}
	for _, host := range []string{"db.internal", "localhost", "127.0.0.1", "::1"} {
		err := CheckNetworkEgress(empty, OperationPortsForward, host, 80)
		require.Error(t, err, host)
		require.ErrorIs(t, err, ErrDenied, host)
		require.Contains(t, err.Error(), "allowed_hosts", host)
	}
	// Явное перечисление loopback — честный путь; пустой AllowedPorts = любой порт.
	loopback := PolicyView{
		NetworkAccess: NetworkAccessRestricted, AllowedOperations: []string{OperationPortsForward},
		AllowedHosts: []string{"localhost", "127.0.0.1"},
	}
	require.NoError(t, CheckNetworkEgress(loopback, OperationPortsForward, "127.0.0.1", 8080))
	require.NoError(t, CheckNetworkEgress(loopback, OperationPortsForward, "localhost", 1))

	// none/пусто — сетевой доступ не выдан; неизвестное значение — fail-closed.
	for _, network := range []string{"", NetworkAccessNone, "wifi"} {
		policy := PolicyView{NetworkAccess: network, AllowedOperations: []string{OperationPortsForward}, AllowedHosts: []string{"*"}}
		err := CheckNetworkEgress(policy, OperationPortsForward, "db.internal", 1)
		require.ErrorIs(t, err, ErrDenied, network)
		require.Contains(t, err.Error(), "network access", network)
	}

	// full — любой хост/порт; denied_hosts всё равно побеждает.
	full := PolicyView{NetworkAccess: NetworkAccessFull, AllowedOperations: []string{OperationPortsForward},
		DeniedHosts: []string{"169.254.0.0/16", "metadata.google.internal"}}
	require.NoError(t, CheckNetworkEgress(full, OperationPortsForward, "anything.example", 1))
	err := CheckNetworkEgress(full, OperationPortsForward, "169.254.169.254", 80)
	require.ErrorIs(t, err, ErrDenied, "CIDR в denied_hosts — «запрет чувствительных сетей»")
	err = CheckNetworkEgress(full, OperationPortsForward, "metadata.google.internal", 80)
	require.ErrorIs(t, err, ErrDenied)
}
