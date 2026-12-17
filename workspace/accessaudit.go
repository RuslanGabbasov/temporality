package workspace

import "context"

// Аудит фактического чтения чувствительных данных («Granular Authorization и
// аудит доступа» §5.3): отдельный поток событий поверх той же таблицы
// access_audit_log, что и RecordAccessAudit. Существующие вызовы не
// переписываются: новый контур — тонкая типизированная обёртка над тем же
// INSERT (insertAccessAudit), без второй таблицы и миграций.
//
// События фиксируются при фактическом чтении содержимого, а не при открытии
// страницы: гранулярность задаёт вызывающая сторона (открытие содержимого,
// новая порция данных, экспорт — см. ReadType); повторные UI-кадры с тем же
// содержимым дедуплицируются до вызова RecordSensitiveView.
//
// Поля записи (§5.3): пользователь (actor), время (created_at хранилища),
// тип данных (data_type), объект (entity_kind/entity_id), Run и Target,
// источник запроса (source — маршрут), тип чтения (read_type) и результат
// проверки доступа (access).

// Имена событий аудита чувствительного чтения (§5.3 «Минимальные события»).
const (
	// AuditSensitiveOutputViewed — чтение stdout/stderr операций, консоли и
	// сырых payload событий.
	AuditSensitiveOutputViewed = "sensitive_output.viewed"
	// AuditOperationOutputViewed — чтение вывода операции (результаты tool
	// requests, output в сводках операций).
	AuditOperationOutputViewed = "operation_output.viewed"
	// AuditFileDiffViewed — чтение изменений файлов и diff.
	AuditFileDiffViewed = "file_diff.viewed"
	// AuditExecutionEvidenceViewed — чтение пакета свидетельств (это же
	// экспорт/скачивание отчёта).
	AuditExecutionEvidenceViewed = "execution_evidence.viewed"
	// AuditMandateDetailsViewed — чтение деталей мандата ограниченной области
	// доступа (лимиты, scope, ограничения).
	AuditMandateDetailsViewed = "mandate_details.viewed"
)

// Типы чтения (§5.3 «разумная гранулярность»): open — открытие содержимого,
// page — новая порция данных (пагинация/догрузка), export — экспорт или
// скачивание.
const (
	AccessReadOpen   = "open"
	AccessReadPage   = "page"
	AccessReadExport = "export"
)

// Результат проверки доступа (§5.3): на момент записи аудитируется только
// фактически отданное чтение — granted; отказ отдаётся как 403 без чтения.
const (
	AccessResultGranted = "granted"
)

// SensitiveViewAccess — структурированная запись одного чтения чувствительных
// данных. Пустые поля не записываются (честное отсутствие, а не выдумка).
type SensitiveViewAccess struct {
	// DataType — тип данных: operation_output | console_output | event_payload |
	// file_diff | evidence | mandate_details.
	DataType   string
	EntityKind string
	EntityID   string
	RunID      string
	TargetID   string
	// Source — источник запроса (маршрут), например GET /v1/agent/console/{id}.
	Source string
	// ReadType — open | page | export (см. выше).
	ReadType string
	// Access — результат проверки доступа (granted).
	Access string
}

// Details собирает поля записи для details колонки access_audit_log.
func (a SensitiveViewAccess) Details() map[string]any {
	details := map[string]any{}
	if a.DataType != "" {
		details["data_type"] = a.DataType
	}
	if a.RunID != "" {
		details["run_id"] = a.RunID
	}
	if a.TargetID != "" {
		details["target_id"] = a.TargetID
	}
	if a.Source != "" {
		details["source"] = a.Source
	}
	if a.ReadType != "" {
		details["read_type"] = a.ReadType
	}
	if a.Access != "" {
		details["access"] = a.Access
	} else {
		details["access"] = AccessResultGranted
	}
	return details
}

// RecordSensitiveView — типизированный поток аудита чувствительного чтения
// (§5.3) поверх access_audit_log. Best-effort: сбой записи логируется
// вызывающей стороной, чтение не блокируется (контракт RecordAccessAudit).
func (s *Store) RecordSensitiveView(ctx context.Context, actor, action string, access SensitiveViewAccess) error {
	entityKind := access.EntityKind
	if entityKind == "" {
		entityKind = "sensitive_data"
	}
	return s.RecordAccessAudit(ctx, actor, action, entityKind, access.EntityID, access.Details())
}
