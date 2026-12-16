package workspace

// Alert — сформированное системой уведомление о событии или совокупности
// событий, требующих внимания (Execution Control Plane,
// docs/execution-control-plane.md §3.10, §12). Каждый Alert несёт источник,
// основание, степень достоверности и ссылки на подтверждающие события (§12.4);
// Model Assessment никогда не показывается как подтверждённое нарушение —
// за это отвечает AlertBasisModelAssessment и его представление в API.
//
// Дедупликация (§12.1 «не заставляя его читать всю ленту»): повтор события с
// тем же DedupKey не создаёт второй открытый алерт — обновляются LastSeenAt и
// Occurrences у активного (open|acknowledged). Новый алерт с тем же ключом
// возможен только после закрытия предыдущего.
//
// Хранилище: workspace_alert (migrations/workspace/0064_alerts_watches.*).

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Источники Alert (§12.3): детерминированные правила, Policy Engine,
// статические/специализированные анализаторы, Supervisor, адаптеры наблюдения.
const (
	AlertSourceRule       = "rule"
	AlertSourcePolicy     = "policy"
	AlertSourceAnalyzer   = "analyzer"
	AlertSourceSupervisor = "supervisor"
	AlertSourceAdapter    = "adapter"
)

// Уровни важности (§12.2): critical — немедленное внимание, attention —
// желательно проверить, informational — для истории.
const (
	AlertSeverityCritical      = "critical"
	AlertSeverityAttention     = "attention"
	AlertSeverityInformational = "informational"
)

// Типы основания (§12.4): confirmed — непосредственно подтверждённое событие,
// policy_violation — нарушение формального правила, analyzer_finding —
// результат специализированного анализа, model_assessment — аналитическая
// оценка модели (не подтверждённое нарушение!), unknown — недостаточно данных.
const (
	AlertBasisConfirmed       = "confirmed"
	AlertBasisPolicyViolation = "policy_violation"
	AlertBasisAnalyzerFinding = "analyzer_finding"
	AlertBasisModelAssessment = "model_assessment"
	AlertBasisUnknown         = "unknown"
)

// Состояния жизненного цикла Alert (§3.10): открыт, подтверждён оператором,
// разрешён, истёк (закрыт без разрешения — например ран завершился).
const (
	AlertStatusOpen         = "open"
	AlertStatusAcknowledged = "acknowledged"
	AlertStatusResolved     = "resolved"
	AlertStatusExpired      = "expired"
)

// Alert — сущность алерта (§3.10, §12.4). Корреляция (§12.5) заполняется всеми
// применимыми идентификаторами; EvidenceRefs — ссылки на подтверждающие события
// журнала (event_id). Confidence — степень достоверности 0..1; Assessment —
// тип оценки (например «правило по последовательности событий»); Impact и
// RecommendedAction — «возможное влияние» и «рекомендуемое действие» (§12.4).
type Alert struct {
	ID                string
	RuleID            string
	Source            string
	Severity          string
	Title             string
	Detail            string
	RunID             string
	TargetID          string
	WorkspaceID       string
	MandateID         string
	OperationID       string
	SessionID         string
	EvidenceRefs      []string
	Basis             string
	Confidence        float64
	Assessment        string
	Impact            string
	RecommendedAction string
	Status            string
	// DedupKey — ключ дедупликации (обязателен): повтор события с тем же
	// ключом не создаёт второго активного алерта.
	DedupKey    string
	Occurrences int
	FirstSeenAt time.Time
	LastSeenAt  time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
	ResolvedAt  *time.Time
}

// AlertTransitions — детерминированный жизненный цикл (§3.10): открытый алерт
// подтверждается оператором или закрывается (resolved/expired); закрытые
// состояния финальны — повторное событие с тем же DedupKey создаёт новый алерт.
var AlertTransitions = map[string][]string{
	AlertStatusOpen:         {AlertStatusAcknowledged, AlertStatusResolved, AlertStatusExpired},
	AlertStatusAcknowledged: {AlertStatusResolved, AlertStatusExpired},
	// Терминальные состояния без переходов.
	AlertStatusResolved: {},
	AlertStatusExpired:  {},
}

// AlertTransitionAllowed — разрешён ли переход жизненного цикла алерта.
func AlertTransitionAllowed(from, to string) bool {
	allowed, ok := AlertTransitions[from]
	if !ok {
		return false
	}
	for _, next := range allowed {
		if next == to {
			return true
		}
	}
	return false
}

// AlertStatusTerminal — закрытое состояние (resolved/expired).
func AlertStatusTerminal(status string) bool {
	return status == AlertStatusResolved || status == AlertStatusExpired
}

var (
	alertSources = map[string]bool{
		AlertSourceRule: true, AlertSourcePolicy: true, AlertSourceAnalyzer: true,
		AlertSourceSupervisor: true, AlertSourceAdapter: true,
	}
	alertSeverities = map[string]bool{
		AlertSeverityCritical: true, AlertSeverityAttention: true, AlertSeverityInformational: true,
	}
	alertBases = map[string]bool{
		AlertBasisConfirmed: true, AlertBasisPolicyViolation: true,
		AlertBasisAnalyzerFinding: true, AlertBasisModelAssessment: true, AlertBasisUnknown: true,
	}
)

// AlertSourceKnown / AlertSeverityKnown / AlertBasisKnown — словари §12.2–12.4.
func AlertSourceKnown(source string) bool     { return alertSources[source] }
func AlertSeverityKnown(severity string) bool { return alertSeverities[severity] }
func AlertBasisKnown(basis string) bool       { return alertBases[basis] }

// AlertSeverityRank — ранг уровня важности для сравнений (порог Watch, §13.2):
// informational < attention < critical.
func AlertSeverityRank(severity string) int {
	switch severity {
	case AlertSeverityCritical:
		return 2
	case AlertSeverityAttention:
		return 1
	default:
		return 0
	}
}

// ValidateAlert — требования §3.10/§12.4 к алерту: идентификаторы источника и
// правила, словари Source/Severity/Basis/Status, достоверность в диапазоне 0..1
// и непустой DedupKey (дедупликация без ключа невозможна).
func ValidateAlert(a Alert) error {
	if strings.TrimSpace(a.ID) == "" {
		return errors.New("alert id is required")
	}
	if strings.TrimSpace(a.RuleID) == "" {
		return errors.New("alert rule_id is required")
	}
	if !AlertSourceKnown(a.Source) {
		return errors.New("alert source must be rule, policy, analyzer, supervisor or adapter")
	}
	if !AlertSeverityKnown(a.Severity) {
		return errors.New("alert severity must be critical, attention or informational")
	}
	if !AlertBasisKnown(a.Basis) {
		return errors.New("alert basis must be confirmed, policy_violation, analyzer_finding, model_assessment or unknown")
	}
	if strings.TrimSpace(a.Title) == "" {
		return errors.New("alert title is required")
	}
	if strings.TrimSpace(a.DedupKey) == "" {
		return errors.New("alert dedup_key is required")
	}
	if a.Confidence < 0 || a.Confidence > 1 {
		return errors.New("alert confidence must be within 0..1")
	}
	if a.Status != "" && a.Status != AlertStatusOpen && !AlertStatusTerminal(a.Status) && a.Status != AlertStatusAcknowledged {
		return errors.New("alert status must be open, acknowledged, resolved or expired")
	}
	for i, ref := range a.EvidenceRefs {
		if strings.TrimSpace(ref) == "" {
			return errors.New("alert evidence_refs[" + itoa(i) + "] must not be empty")
		}
	}
	return nil
}

// AlertFilter сужает выборку алертов; пустое поле — без фильтра.
type AlertFilter struct {
	Status    string
	Severity  string
	RunID     string
	TargetID  string
	MandateID string
	Limit     int
}

const alertColumns = `id, rule_id, source, severity, title, detail,
	run_id, target_id, workspace_id, mandate_id, operation_id, session_id,
	evidence_refs, basis, confidence, assessment, impact, recommended_action,
	status, dedup_key, occurrences, first_seen_at, last_seen_at, created_at,
	updated_at, resolved_at`

func scanAlert(scanner interface{ Scan(dest ...any) error }) (Alert, error) {
	var a Alert
	var evidence []byte
	var resolvedAt *time.Time
	err := scanner.Scan(&a.ID, &a.RuleID, &a.Source, &a.Severity, &a.Title, &a.Detail,
		&a.RunID, &a.TargetID, &a.WorkspaceID, &a.MandateID, &a.OperationID, &a.SessionID,
		&evidence, &a.Basis, &a.Confidence, &a.Assessment, &a.Impact, &a.RecommendedAction,
		&a.Status, &a.DedupKey, &a.Occurrences, &a.FirstSeenAt, &a.LastSeenAt, &a.CreatedAt,
		&a.UpdatedAt, &resolvedAt)
	if err != nil {
		return a, err
	}
	if len(evidence) > 0 {
		_ = json.Unmarshal(evidence, &a.EvidenceRefs)
	}
	a.ResolvedAt = resolvedAt
	return a, nil
}

// UpsertAlert сохраняет алерт с дедупликацией по DedupKey: активный алерт
// (open|acknowledged) с тем же ключом обновляется (LastSeenAt, Occurrences и
// подтверждающие события), второй не создаётся. Возвращает сохранённый алерт
// и факт создания нового (created=false — дедупликация).
func (s *Store) UpsertAlert(ctx context.Context, a *Alert) (Alert, bool, error) {
	if a == nil {
		return Alert{}, false, errors.New("alert is required")
	}
	if a.Status == "" {
		a.Status = AlertStatusOpen
	}
	if a.Occurrences <= 0 {
		a.Occurrences = 1
	}
	if a.EvidenceRefs == nil {
		a.EvidenceRefs = []string{}
	}
	if err := ValidateAlert(*a); err != nil {
		return Alert{}, false, err
	}
	now := time.Now().UTC()
	if a.FirstSeenAt.IsZero() {
		a.FirstSeenAt = now
	}
	if a.LastSeenAt.IsZero() {
		a.LastSeenAt = a.FirstSeenAt
	}
	a.CreatedAt, a.UpdatedAt = now, now

	existing, err := s.activeAlertByDedupKey(ctx, a.DedupKey)
	if err == nil {
		merged := mergeAlertEvidence(existing.EvidenceRefs, a.EvidenceRefs)
		encoded, marshalErr := json.Marshal(merged)
		if marshalErr != nil {
			return Alert{}, false, marshalErr
		}
		updated := existing
		updated.Occurrences += a.Occurrences
		updated.LastSeenAt = a.LastSeenAt
		updated.UpdatedAt = now
		updated.EvidenceRefs = merged
		// Подтверждённое событие повышает достоверность дедуплицированного
		// алерта, но не снижает её (model_assessment не «подтверждается»
		// повторением — §12.4).
		if AlertBasisRank(a.Basis) > AlertBasisRank(updated.Basis) {
			updated.Basis = a.Basis
			updated.Confidence = a.Confidence
			updated.Assessment = a.Assessment
		}
		tag, execErr := s.pool.Exec(ctx,
			`UPDATE workspace_alert SET
			   occurrences = $2, last_seen_at = $3, updated_at = $4, evidence_refs = $5,
			   basis = $6, confidence = $7, assessment = $8
			 WHERE id = $1`,
			updated.ID, updated.Occurrences, updated.LastSeenAt, updated.UpdatedAt, encoded,
			updated.Basis, updated.Confidence, updated.Assessment)
		if execErr != nil {
			return Alert{}, false, execErr
		}
		if tag.RowsAffected() == 0 {
			// Параллельное закрытие: активного алерта больше нет — вставляем.
			return s.insertAlert(ctx, a)
		}
		return updated, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Alert{}, false, err
	}
	return s.insertAlert(ctx, a)
}

// insertAlert вставляет новый алерт; коллизия уникального индекса активных
// алертов (гонка с параллельным upsert) деградирует в обновление существующего.
func (s *Store) insertAlert(ctx context.Context, a *Alert) (Alert, bool, error) {
	evidence, err := json.Marshal(a.EvidenceRefs)
	if err != nil {
		return Alert{}, false, err
	}
	_, err = s.pool.Exec(ctx,
		`INSERT INTO workspace_alert
		   (id, rule_id, source, severity, title, detail,
		    run_id, target_id, workspace_id, mandate_id, operation_id, session_id,
		    evidence_refs, basis, confidence, assessment, impact, recommended_action,
		    status, dedup_key, occurrences, first_seen_at, last_seen_at, created_at,
		    updated_at, resolved_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,NULL)`,
		a.ID, a.RuleID, a.Source, a.Severity, a.Title, a.Detail,
		a.RunID, a.TargetID, a.WorkspaceID, a.MandateID, a.OperationID, a.SessionID,
		evidence, a.Basis, a.Confidence, a.Assessment, a.Impact, a.RecommendedAction,
		a.Status, a.DedupKey, a.Occurrences, a.FirstSeenAt, a.LastSeenAt, a.CreatedAt, a.UpdatedAt)
	if err != nil {
		if !isAlertDedupConflict(err) {
			return Alert{}, false, err
		}
		existing, getErr := s.activeAlertByDedupKey(ctx, a.DedupKey)
		if getErr != nil {
			return Alert{}, false, err
		}
		updated, _, upsertErr := s.UpsertAlert(ctx, &Alert{
			ID: existing.ID, RuleID: existing.RuleID, Source: existing.Source,
			Severity: existing.Severity, Title: existing.Title,
			DedupKey: existing.DedupKey, Status: existing.Status,
			Occurrences: 1, LastSeenAt: a.LastSeenAt, EvidenceRefs: a.EvidenceRefs,
			Basis: a.Basis, Confidence: a.Confidence, Assessment: a.Assessment,
		})
		return updated, false, upsertErr
	}
	return *a, true, nil
}

// activeAlertByDedupKey — активный алерт (open|acknowledged) с ключом дедупликации.
func (s *Store) activeAlertByDedupKey(ctx context.Context, dedupKey string) (Alert, error) {
	row := s.pool.QueryRow(ctx,
		`SELECT `+alertColumns+` FROM workspace_alert
		 WHERE dedup_key = $1 AND status IN ('open', 'acknowledged') LIMIT 1`, dedupKey)
	a, err := scanAlert(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// AlertBasisRank — «вес» основания (§12.4): подтверждённый факт тяжелее
// вывода, вывод тяжелее оценки модели. Используется при дедупликации:
// повтор слабого сигнала не «подтверждает» сильный и наоборот.
func AlertBasisRank(basis string) int {
	switch basis {
	case AlertBasisConfirmed:
		return 4
	case AlertBasisPolicyViolation:
		return 3
	case AlertBasisAnalyzerFinding:
		return 2
	case AlertBasisModelAssessment:
		return 1
	default:
		return 0
	}
}

// mergeAlertEvidence объединяет подтверждающие события без дублей, с потолком.
func mergeAlertEvidence(existing, incoming []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(existing)+len(incoming))
	for _, refs := range [][]string{existing, incoming} {
		for _, ref := range refs {
			ref = strings.TrimSpace(ref)
			if ref == "" || seen[ref] {
				continue
			}
			seen[ref] = true
			out = append(out, ref)
			if len(out) >= 20 {
				return out
			}
		}
	}
	return out
}

// isAlertDedupConflict — нарушение уникального индекса активных алертов
// (гонка параллельных upsert с одним DedupKey).
func isAlertDedupConflict(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23505"
	}
	return strings.Contains(err.Error(), "duplicate key")
}

// GetAlert — алерт по id.
func (s *Store) GetAlert(ctx context.Context, id string) (Alert, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+alertColumns+` FROM workspace_alert WHERE id = $1`, id)
	a, err := scanAlert(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// ListAlerts — выборка по фильтру, свежие первыми (по LastSeenAt).
func (s *Store) ListAlerts(ctx context.Context, f AlertFilter) ([]Alert, error) {
	args := []any{}
	clauses := []string{}
	add := func(column, value string) {
		args = append(args, value)
		clauses = append(clauses, column+" = $"+itoa(len(args)))
	}
	if f.Status != "" {
		add("status", f.Status)
	}
	if f.Severity != "" {
		add("severity", f.Severity)
	}
	if f.RunID != "" {
		add("run_id", f.RunID)
	}
	if f.TargetID != "" {
		add("target_id", f.TargetID)
	}
	if f.MandateID != "" {
		add("mandate_id", f.MandateID)
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	args = append(args, limit)
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+alertColumns+` FROM workspace_alert`+where+
			` ORDER BY last_seen_at DESC, created_at DESC LIMIT $`+itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Alert{}
	for rows.Next() {
		item, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// TransitionAlert выполняет переход жизненного цикла алерта (§3.10).
// Идемпотентно (§15.5): повтор перехода в текущее состояние ничего не меняет
// и возвращает applied=false. ResolvedAt фиксируется при закрытии.
func (s *Store) TransitionAlert(ctx context.Context, id, to string, at time.Time) (Alert, bool, error) {
	current, err := s.GetAlert(ctx, id)
	if err != nil {
		return Alert{}, false, err
	}
	if current.Status == to {
		return current, false, nil
	}
	if !AlertTransitionAllowed(current.Status, to) {
		return Alert{}, false, errors.New("alert transition not allowed: " + current.Status + " -> " + to)
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	at = at.UTC()
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_alert SET
		   status = $2, updated_at = $3,
		   resolved_at = CASE WHEN $2 IN ('resolved', 'expired') AND resolved_at IS NULL THEN $3 ELSE resolved_at END
		 WHERE id = $1 AND status = $4`,
		id, to, at, current.Status)
	if err != nil {
		return Alert{}, false, err
	}
	if tag.RowsAffected() == 0 {
		// Параллельный переход: читаем фактическое состояние.
		latest, getErr := s.GetAlert(ctx, id)
		if getErr != nil {
			return Alert{}, false, getErr
		}
		if latest.Status == to {
			return latest, false, nil
		}
		return latest, false, errors.New("alert transition raced: " + id + " is now " + latest.Status)
	}
	updated, err := s.GetAlert(ctx, id)
	return updated, true, err
}

// CloseAlertsByRun закрывает активные алерты рана (resolve) при терминальном
// статусе (§12.1: закрытый ран не оставляет открытых алертов). Возвращает
// число закрытых.
func (s *Store) CloseAlertsByRun(ctx context.Context, runID string, at time.Time) (int, error) {
	if strings.TrimSpace(runID) == "" {
		return 0, errors.New("run id is required")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	at = at.UTC()
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_alert SET status = 'resolved', resolved_at = $2, updated_at = $2
		 WHERE run_id = $1 AND status IN ('open', 'acknowledged')`, runID, at)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// ListActiveRuns — раны в активном исполнении (status started/running):
// инвентарь периодической проверки Alert Engine («зависшие» раны и потеря
// наблюдаемости, §12.2). Существующий ListStartedRuns не покрывает running.
func (s *Store) ListActiveRuns(ctx context.Context, limit int) ([]Run, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, COALESCE(task_id, '') AS task_id, project_id, agent_id, agent_version, exec_context, run_id, status, model, answer, turns, error, created_at, updated_at
		 FROM workspace_run WHERE status IN ('started', 'running') ORDER BY created_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Run
	for rows.Next() {
		var r Run
		var agentID *string
		var execContext []byte
		if err := rows.Scan(&r.ID, &r.TaskID, &r.ProjectID, &agentID, &r.AgentVersion, &execContext, &r.RunID, &r.Status, &r.Model, &r.Answer, &r.Turns, &r.Error, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.AgentID = derefPtr(agentID)
		r.ExecContext = decodeExecContext(execContext)
		result = append(result, r)
	}
	return result, rows.Err()
}
