package workspace

// Тесты потока аудита фактического чтения чувствительных данных (§5.3):
// имена событий и структурированная запись поверх access_audit_log.

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSensitiveViewAuditEventNames(t *testing.T) {
	// §5.3 «Минимальные события» — точные имена.
	require.Equal(t, "sensitive_output.viewed", AuditSensitiveOutputViewed)
	require.Equal(t, "operation_output.viewed", AuditOperationOutputViewed)
	require.Equal(t, "file_diff.viewed", AuditFileDiffViewed)
	require.Equal(t, "execution_evidence.viewed", AuditExecutionEvidenceViewed)
	require.Equal(t, "mandate_details.viewed", AuditMandateDetailsViewed)
}

func TestSensitiveViewAccessDetailsFields(t *testing.T) {
	// §5.3: пользователь/время — снаружи (actor/created_at), остальные поля
	// записи: тип данных, объект, Run/Target, источник, тип чтения, результат.
	details := SensitiveViewAccess{
		DataType:   "operation_output",
		EntityKind: "tool_request",
		EntityID:   "req-1",
		RunID:      "run-1",
		TargetID:   "target-1",
		Source:     "GET /v1/desktop/tool-requests",
		ReadType:   AccessReadPage,
	}.Details()
	require.Equal(t, map[string]any{
		"data_type": "operation_output",
		"run_id":    "run-1",
		"target_id": "target-1",
		"source":    "GET /v1/desktop/tool-requests",
		"read_type": AccessReadPage,
		"access":    AccessResultGranted,
	}, details)

	// Пустые поля не записываются; результат проверки — всегда явный.
	minimal := SensitiveViewAccess{DataType: "evidence", EntityID: "run-1"}.Details()
	require.Equal(t, map[string]any{
		"data_type": "evidence",
		"access":    AccessResultGranted,
	}, minimal)
}

func TestAccessReadTypes(t *testing.T) {
	require.Equal(t, "open", AccessReadOpen)
	require.Equal(t, "page", AccessReadPage)
	require.Equal(t, "export", AccessReadExport)
}
