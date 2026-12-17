package workspace

// Intervention — адресное действие пользователя или автоматизированной
// политики, направленное на изменение хода исполнения (Execution Control Plane,
// docs/execution-control-plane.md §3.8, §6). Сущность самостоятельна: не
// разновидность сообщения Conversation и не подменяет HITL-запросы (§19.5).
// Жизненный цикл (§6.5) детерминирован: переходы описаны InterventionTransitions,
// повтор одной команды не выполняет второе применение (§15.5).
//
// Хранилище: intervention (migrations/workspace/0063_interventions.*).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Типы Intervention (§6.3). Инструктивные передают адресное замечание агенту;
// управляющие исполняются без участия LLM (§2.2); смешанные дополнительно
// несут constraints — техническое ограничение применяется немедленно (§6.8).
const (
	InterventionTypeInstruction        = "instruction"
	InterventionTypeClarification      = "clarification"
	InterventionTypeReplan             = "replan"
	InterventionTypeRequestExplanation = "request_explanation"

	InterventionTypePauseRun            = "pause_run"
	InterventionTypeResumeRun           = "resume_run"
	InterventionTypeStopOperation       = "stop_operation"
	InterventionTypeStopRun             = "stop_run"
	InterventionTypeCloseSession        = "close_session"
	InterventionTypeSuspendMandate      = "suspend_mandate"
	InterventionTypeResumeMandate       = "resume_mandate"
	InterventionTypeRestrictMandate     = "restrict_mandate"
	InterventionTypeRevokeMandate       = "revoke_mandate"
	InterventionTypeEmergencyStopTarget = "emergency_stop_target"
)

// Уровни адресации (§6.2): каждое вмешательство несёт явный scope.
const (
	InterventionScopeRun       = "run"
	InterventionScopeOperation = "operation"
	InterventionScopeSession   = "session"
	InterventionScopeMandate   = "mandate"
	InterventionScopeTarget    = "target"
)

// Состояния жизненного цикла Intervention (§6.5). Для управляющих команд
// Delivered/Acknowledged пропускаются: подтверждения агента не требуется.
const (
	InterventionStatusCreated      = "created"
	InterventionStatusValidating   = "validating"
	InterventionStatusAccepted     = "accepted"
	InterventionStatusExecuting    = "executing"
	InterventionStatusDelivered    = "delivered"
	InterventionStatusAcknowledged = "acknowledged"
	// InterventionStatusPlanUpdated — агент обновил план после инструкции
	// (docs/uee-execution-control-fixes.md §11): получение подтверждено, план
	// скорректирован, применение ещё НЕ подтверждено.
	InterventionStatusPlanUpdated = "plan_updated"
	InterventionStatusApplied     = "applied"
	InterventionStatusFailed      = "failed"
	InterventionStatusExpired     = "expired"
	InterventionStatusCancelled   = "cancelled"
)

// Основания применения (§2.5 честная наблюдаемость): «подтверждено
// источником» (хранилище/адаптер зафиксировали результат) и «выведено»
// (best-effort заключение о применении агентом — не факт).
const (
	InterventionEvidenceConfirmed = "confirmed"
	InterventionEvidenceInferred  = "inferred"
)

// Intervention — сущность вмешательства (§6.4). Scope фиксируется явно:
// ScopeType + идентификатор адресата; RunID заполняется для всех уровней,
// где он известен (трассировка в контексте рана). Result — итог фактического
// применения управляющих действий (статус каждого под-действия, §7.9).
type Intervention struct {
	ID              string
	Type            string
	ScopeType       string
	RunID           string
	TargetID        string
	OperationID     string
	SessionID       string
	MandateID       string
	CreatedBy       string
	Reason          string
	Content         string
	Constraints     map[string]any
	Result          map[string]any
	ClientRequestID string
	Status          string
	FailedReason    string
	// Understanding / PlanChanges — подтверждение агента (§6.7): как понял
	// требование и что меняет в плане.
	Understanding   string
	PlanChanges     string
	AppliedEvidence string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	DeliveredAt     *time.Time
	AcknowledgedAt  *time.Time
	AppliedAt       *time.Time
	ExpiresAt       *time.Time
}

// InterventionTransitions — детерминированный граф жизненного цикла (§6.5).
// Delivered/Acknowledged пропускаются только управляющими командами;
// инструктивные обязаны пройти доставку (проверка — в TransitionIntervention).
var InterventionTransitions = map[string][]string{
	InterventionStatusCreated:      {InterventionStatusValidating, InterventionStatusCancelled},
	InterventionStatusValidating:   {InterventionStatusAccepted, InterventionStatusFailed, InterventionStatusCancelled},
	InterventionStatusAccepted:     {InterventionStatusExecuting, InterventionStatusExpired, InterventionStatusCancelled},
	InterventionStatusExecuting:    {InterventionStatusDelivered, InterventionStatusApplied, InterventionStatusFailed, InterventionStatusExpired},
	InterventionStatusDelivered:    {InterventionStatusAcknowledged, InterventionStatusPlanUpdated, InterventionStatusApplied, InterventionStatusFailed, InterventionStatusExpired, InterventionStatusCancelled},
	InterventionStatusAcknowledged: {InterventionStatusPlanUpdated, InterventionStatusApplied, InterventionStatusFailed, InterventionStatusExpired},
	// plan_updated (§11): применение подтверждается отдельно — событиями,
	// результатом операции или явным подтверждением с evidence.
	InterventionStatusPlanUpdated: {InterventionStatusApplied, InterventionStatusFailed, InterventionStatusExpired},
	// Терминальные состояния без переходов.
	InterventionStatusApplied:   {},
	InterventionStatusFailed:    {},
	InterventionStatusExpired:   {},
	InterventionStatusCancelled: {},
}

// InterventionTransitionAllowed — разрешён ли переход жизненного цикла.
func InterventionTransitionAllowed(from, to string) bool {
	allowed, ok := InterventionTransitions[from]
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

// InterventionStatusTerminal — терминальное состояние: повторное применение
// невозможно, состояние финально.
func InterventionStatusTerminal(status string) bool {
	switch status {
	case InterventionStatusApplied, InterventionStatusFailed, InterventionStatusExpired, InterventionStatusCancelled:
		return true
	}
	return false
}

// interventionTypes — допустимые типы (§6.3) с разрешёнными уровнями адресации.
var interventionTypes = map[string][]string{
	InterventionTypeInstruction:         {InterventionScopeRun, InterventionScopeOperation},
	InterventionTypeClarification:       {InterventionScopeRun, InterventionScopeOperation},
	InterventionTypeReplan:              {InterventionScopeRun, InterventionScopeOperation},
	InterventionTypeRequestExplanation:  {InterventionScopeRun, InterventionScopeOperation},
	InterventionTypePauseRun:            {InterventionScopeRun},
	InterventionTypeResumeRun:           {InterventionScopeRun},
	InterventionTypeStopRun:             {InterventionScopeRun},
	InterventionTypeStopOperation:       {InterventionScopeOperation},
	InterventionTypeCloseSession:        {InterventionScopeSession},
	InterventionTypeSuspendMandate:      {InterventionScopeMandate},
	InterventionTypeResumeMandate:       {InterventionScopeMandate},
	InterventionTypeRestrictMandate:     {InterventionScopeMandate},
	InterventionTypeRevokeMandate:       {InterventionScopeMandate},
	InterventionTypeEmergencyStopTarget: {InterventionScopeTarget},
}

// InterventionTypeKnown — тип входит в словарь §6.3.
func InterventionTypeKnown(typ string) bool {
	_, ok := interventionTypes[typ]
	return ok
}

// InterventionTypeInstructive — инструктивный тип: требует доставки агенту и
// подтверждения получения/применения (§6.6–6.7).
func InterventionTypeInstructive(typ string) bool {
	switch typ {
	case InterventionTypeInstruction, InterventionTypeClarification,
		InterventionTypeReplan, InterventionTypeRequestExplanation:
		return true
	}
	return false
}

// ValidateIntervention проверяет структуру (§6.4, §6.2): тип, scope и связанные
// идентификаторы согласованы; инструктивное вмешательство несёт текст.
func ValidateIntervention(i Intervention) error {
	if i.ID == "" {
		return errors.New("id is required")
	}
	if i.CreatedBy == "" {
		return errors.New("created_by is required")
	}
	scopes, ok := interventionTypes[i.Type]
	if !ok {
		return fmt.Errorf("unknown intervention type: %s", i.Type)
	}
	scopeOK := false
	for _, scope := range scopes {
		if scope == i.ScopeType {
			scopeOK = true
			break
		}
	}
	if !scopeOK {
		return fmt.Errorf("intervention type %s cannot address scope %s", i.Type, i.ScopeType)
	}
	switch i.ScopeType {
	case InterventionScopeRun:
		if i.RunID == "" {
			return errors.New("scope run requires run_id")
		}
	case InterventionScopeOperation:
		if i.OperationID == "" {
			return errors.New("scope operation requires operation_id")
		}
	case InterventionScopeSession:
		if i.SessionID == "" {
			return errors.New("scope session requires session_id")
		}
	case InterventionScopeMandate:
		if i.MandateID == "" {
			return errors.New("scope mandate requires mandate_id")
		}
	case InterventionScopeTarget:
		if i.TargetID == "" {
			return errors.New("scope target requires target_id")
		}
	}
	if InterventionTypeInstructive(i.Type) && strings.TrimSpace(i.Content) == "" {
		return errors.New("content is required for instructive interventions")
	}
	if _, err := json.Marshal(i.Constraints); err != nil {
		return fmt.Errorf("constraints are not serializable: %w", err)
	}
	return nil
}

// InterventionPatch — нетемпоральные поля перехода (таймеры выставляет
// TransitionIntervention по состоянию назначения).
type InterventionPatch struct {
	FailedReason    string
	Result          map[string]any
	Understanding   string
	PlanChanges     string
	AppliedEvidence string
}

// InterventionFilter сужает выборку вмешательств; пустое поле — без фильтра.
type InterventionFilter struct {
	CreatedBy   string
	RunID       string
	TargetID    string
	OperationID string
	SessionID   string
	MandateID   string
	Status      string
	Limit       int
}

const interventionColumns = `id, type, scope_type, run_id, target_id, operation_id, session_id, mandate_id,
	created_by, reason, content, constraints, result, client_request_id, status, failed_reason,
	understanding, plan_changes, applied_evidence, created_at, updated_at,
	delivered_at, acknowledged_at, applied_at, expires_at`

func scanIntervention(scanner interface{ Scan(dest ...any) error }) (Intervention, error) {
	var it Intervention
	var constraints, result []byte
	var deliveredAt, acknowledgedAt, appliedAt, expiresAt *time.Time
	err := scanner.Scan(&it.ID, &it.Type, &it.ScopeType, &it.RunID, &it.TargetID, &it.OperationID,
		&it.SessionID, &it.MandateID, &it.CreatedBy, &it.Reason, &it.Content, &constraints, &result,
		&it.ClientRequestID, &it.Status, &it.FailedReason, &it.Understanding, &it.PlanChanges,
		&it.AppliedEvidence, &it.CreatedAt, &it.UpdatedAt,
		&deliveredAt, &acknowledgedAt, &appliedAt, &expiresAt)
	if err != nil {
		return it, err
	}
	if len(constraints) > 0 {
		_ = json.Unmarshal(constraints, &it.Constraints)
	}
	if len(result) > 0 {
		_ = json.Unmarshal(result, &it.Result)
	}
	it.DeliveredAt, it.AcknowledgedAt, it.AppliedAt, it.ExpiresAt = deliveredAt, acknowledgedAt, appliedAt, expiresAt
	return it, nil
}

// CreateIntervention вставляет вмешательство. ID назначает вызывающий;
// коллизия (id или пары created_by+client_request_id) ничего не меняет —
// повтор запроса с тем же client_request_id не создаёт второго вмешательства
// (§15.5).
func (s *Store) CreateIntervention(ctx context.Context, i *Intervention) error {
	if i.Status == "" {
		i.Status = InterventionStatusCreated
	}
	if i.Constraints == nil {
		i.Constraints = map[string]any{}
	}
	if i.Result == nil {
		i.Result = map[string]any{}
	}
	if err := ValidateIntervention(*i); err != nil {
		return err
	}
	constraints, err := json.Marshal(i.Constraints)
	if err != nil {
		return err
	}
	result, err := json.Marshal(i.Result)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	i.CreatedAt, i.UpdatedAt = now, now
	_, err = s.pool.Exec(ctx,
		`INSERT INTO intervention
		   (id, type, scope_type, run_id, target_id, operation_id, session_id, mandate_id,
		    created_by, reason, content, constraints, result, client_request_id, status, failed_reason,
		    understanding, plan_changes, applied_evidence, created_at, updated_at,
		    delivered_at, acknowledged_at, applied_at, expires_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,NULL,NULL,NULL,$22)
		 ON CONFLICT (created_by, client_request_id) WHERE client_request_id <> '' DO NOTHING`,
		i.ID, i.Type, i.ScopeType, i.RunID, i.TargetID, i.OperationID, i.SessionID, i.MandateID,
		i.CreatedBy, i.Reason, i.Content, constraints, result, i.ClientRequestID, i.Status, i.FailedReason,
		i.Understanding, i.PlanChanges, i.AppliedEvidence, i.CreatedAt, i.UpdatedAt, i.ExpiresAt)
	return err
}

// GetIntervention — вмешательство по id.
func (s *Store) GetIntervention(ctx context.Context, id string) (Intervention, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+interventionColumns+` FROM intervention WHERE id=$1`, id)
	it, err := scanIntervention(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return it, ErrNotFound
	}
	return it, err
}

// GetInterventionByClientRequestID — ранее созданное вмешательство того же
// пользователя с тем же ключом идемпотентности (§15.5).
func (s *Store) GetInterventionByClientRequestID(ctx context.Context, createdBy, clientRequestID string) (Intervention, error) {
	if createdBy == "" || clientRequestID == "" {
		return Intervention{}, ErrNotFound
	}
	row := s.pool.QueryRow(ctx,
		`SELECT `+interventionColumns+` FROM intervention WHERE created_by=$1 AND client_request_id=$2`,
		createdBy, clientRequestID)
	it, err := scanIntervention(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return it, ErrNotFound
	}
	return it, err
}

// ListInterventions — выборка по фильтру, новые первыми.
func (s *Store) ListInterventions(ctx context.Context, f InterventionFilter) ([]Intervention, error) {
	args := []any{}
	clauses := []string{}
	add := func(column, value string) {
		args = append(args, value)
		clauses = append(clauses, column+" = $"+itoa(len(args)))
	}
	if f.CreatedBy != "" {
		add("created_by", f.CreatedBy)
	}
	if f.RunID != "" {
		add("run_id", f.RunID)
	}
	if f.TargetID != "" {
		add("target_id", f.TargetID)
	}
	if f.OperationID != "" {
		add("operation_id", f.OperationID)
	}
	if f.SessionID != "" {
		add("session_id", f.SessionID)
	}
	if f.MandateID != "" {
		add("mandate_id", f.MandateID)
	}
	if f.Status != "" {
		add("status", f.Status)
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
		`SELECT `+interventionColumns+` FROM intervention`+where+
			` ORDER BY created_at DESC LIMIT $`+itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Intervention{}
	for rows.Next() {
		item, err := scanIntervention(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// TransitionIntervention выполняет детерминированный переход жизненного цикла
// (§6.5). Идемпотентно (§15.5): повтор перехода в текущее состояние ничего не
// меняет и возвращает applied=false — второго применения нет. Возвращает
// обновлённое состояние и факт реального перехода.
func (s *Store) TransitionIntervention(ctx context.Context, id, to string, p InterventionPatch) (Intervention, bool, error) {
	current, err := s.GetIntervention(ctx, id)
	if err != nil {
		return Intervention{}, false, err
	}
	// Повтор перехода в текущее состояние ничего не пере-применяет (§15.5):
	// статус и таймеры не меняются, патч полей подтверждения обновляется.
	transition := current.Status != to
	if !transition && p.FailedReason == "" && p.Result == nil && p.Understanding == "" && p.PlanChanges == "" && p.AppliedEvidence == "" {
		// Чистый повтор без патча — состояние не трогаем вовсе.
		return current, false, nil
	}
	if transition && !InterventionTransitionAllowed(current.Status, to) {
		return Intervention{}, false, fmt.Errorf("intervention transition not allowed: %s -> %s", current.Status, to)
	}
	// Инструктивное вмешательство не считается применённым без доставки (§6.5–6.7).
	if InterventionTypeInstructive(current.Type) && current.Status == InterventionStatusExecuting && to == InterventionStatusApplied {
		return Intervention{}, false, errors.New("instructive intervention must be delivered before it is applied")
	}
	result := p.Result
	if result == nil {
		result = current.Result
	}
	if result == nil {
		result = map[string]any{}
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return Intervention{}, false, err
	}
	now := time.Now().UTC()
	tag, err := s.pool.Exec(ctx,
		`UPDATE intervention SET
		   status = $2,
		   failed_reason = CASE WHEN $3 = '' THEN failed_reason ELSE $3 END,
		   result = $4,
		   understanding = CASE WHEN $5 = '' THEN understanding ELSE $5 END,
		   plan_changes = CASE WHEN $6 = '' THEN plan_changes ELSE $6 END,
		   applied_evidence = CASE WHEN $7 = '' THEN applied_evidence ELSE $7 END,
		   updated_at = $8,
		   delivered_at = CASE WHEN $2 = 'delivered' AND delivered_at IS NULL THEN $8 ELSE delivered_at END,
		   acknowledged_at = CASE WHEN $2 = 'acknowledged' AND acknowledged_at IS NULL THEN $8 ELSE acknowledged_at END,
		   applied_at = CASE WHEN $2 = 'applied' AND applied_at IS NULL THEN $8 ELSE applied_at END
		 WHERE id = $1 AND status = $9`,
		id, to, p.FailedReason, encoded, p.Understanding, p.PlanChanges, p.AppliedEvidence,
		now, current.Status)
	if err != nil {
		return Intervention{}, false, err
	}
	if tag.RowsAffected() == 0 {
		// Параллельный переход: состояние уже изменилось — читаем фактическое.
		latest, getErr := s.GetIntervention(ctx, id)
		if getErr != nil {
			return Intervention{}, false, getErr
		}
		if latest.Status == to {
			return latest, false, nil
		}
		return latest, false, fmt.Errorf("intervention transition raced: %s is now %s", id, latest.Status)
	}
	updated, err := s.GetIntervention(ctx, id)
	return updated, transition, err
}

// InterventionRunControlState — управляющее состояние Run, заданное применёнными
// вмешательствами (§7.1–7.4): "" — контрольных вмешательств нет, "paused" —
// приостановлен, "stopped" — остановлен. Последнее применённое решение
// вытесняет предыдущее (resume снимает паузу).
func (s *Store) InterventionRunControlState(ctx context.Context, runID string) (string, error) {
	if runID == "" {
		return "", errors.New("run id is required")
	}
	var typ string
	err := s.pool.QueryRow(ctx,
		`SELECT type FROM intervention
		 WHERE run_id = $1 AND status = 'applied'
		   AND type IN ('pause_run', 'resume_run', 'stop_run')
		 ORDER BY applied_at DESC, created_at DESC LIMIT 1`, runID).Scan(&typ)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	switch typ {
	case InterventionTypePauseRun:
		return "paused", nil
	case InterventionTypeStopRun:
		return "stopped", nil
	}
	return "", nil
}
