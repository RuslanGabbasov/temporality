package main

// Мандаты автономии Desktop-протокола (§9 Budget of Autonomy):
//
//	POST /v1/desktop/mandates            — выдать мандат (parent опционален)
//	GET  /v1/desktop/mandates            — действительные мандаты пользователя
//	GET  /v1/desktop/mandates/{id}       — мандат по id
//	POST /v1/desktop/mandates/{id}/narrow — сузить лимиты (только ⊆)
//	POST /v1/desktop/mandates/{id}/revoke — отозвать (событие mandate.changed)
//
// Self-scope: пользователь видит и ведёт только свои мандаты. Наследование —
// «дочерний не шире родителя»: множественные лимиты по подмножеству, бюджеты
// ≤ родительских (workspace.MandateLimitsViolations); нарушение — 422 с
// деталями. Хранилище — workspace/desktopmandate.go (desktop_mandate).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// desktopMandateStore — поверхность мандатов; опциональна, как и прочие
// расширения desktopStore (см. desktopRunTaskStore и др.). NarrowMandateUntil и
// TransitionMandate нужны решению «Изменить ограничения» (§7.2): сужение
// лимитов/срока и выдача суженного мандата.
type desktopMandateStore interface {
	CreateMandate(ctx context.Context, m *workspace.Mandate) error
	GetMandate(ctx context.Context, id string) (workspace.Mandate, error)
	ListMandates(ctx context.Context, userID string, activeOnly bool) ([]workspace.Mandate, error)
	RevokeMandate(ctx context.Context, id string, at time.Time) (bool, error)
	NarrowMandate(ctx context.Context, id string, limits map[string]any) error
	NarrowMandateUntil(ctx context.Context, id string, limits map[string]any, expiresAt *time.Time) error
	TransitionMandate(ctx context.Context, id, to string, at time.Time) (bool, error)
}

var _ desktopMandateStore = (*workspace.Store)(nil)

// desktopMandateScopeKinds — области действия (§9.3) плюс request-области
// HITL-мандатов (tool request / human request).
var desktopMandateScopeKinds = map[string]bool{
	"agent": true, "task": true, "saga": true, "workspace": true, "node": true,
	"tool_request": true, "human_request": true,
}

// desktopMandateLimited — мандат ограниченной области доступа (§5.3): узкая
// область действия или явные ограничения/бюджеты в лимитах — детали такого
// мандата относятся к чувствительным сведениям и читаются под аудитом.
func desktopMandateLimited(m workspace.Mandate) bool {
	if m.ScopeKind != "" || m.ScopeID != "" {
		return true
	}
	for key := range m.Limits {
		if key == "implicit" {
			continue
		}
		if strings.HasPrefix(key, "max_") {
			return true
		}
		switch key {
		case "allowed_paths", "denied_paths", "operations", "network_access",
			"allowed_hosts", "allowed_ports", "denied_hosts", "human_required":
			return true
		}
	}
	return false
}

func (d *desktopAPI) registerDesktopMandateRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// Выдача мандата — акт полномочий (§5.1 Manage Mandate).
	mux.HandleFunc("POST /v1/desktop/mandates", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermManageMandate) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.mandateStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("mandate storage is not available"))
			return
		}
		cmd, ok := decodeDesktopMandateCommand(w, req)
		if !ok {
			return
		}
		if cmd.Action != "" && cmd.Action != "grant" {
			writeError(w, http.StatusUnprocessableEntity, errors.New("action must be grant; use the narrow and revoke endpoints"))
			return
		}
		now := time.Now().UTC()
		draft := cmd.Mandate
		if err := desktopValidateMandateDraft(draft, now); err != nil {
			writeError(w, http.StatusUnprocessableEntity, err)
			return
		}
		if draft.ParentID != "" {
			if !d.checkMandateParent(w, req, store, userID, draft) {
				return
			}
		}
		mandate := &workspace.Mandate{
			ID: desktopMandateID(), UserID: userID,
			ScopeKind: draft.ScopeKind, ScopeID: draft.ScopeID,
			Limits: draft.Limits, IssuedBy: userID, ParentID: draft.ParentID,
			ExpiresAt: draft.ExpiresAt, CreatedAt: now,
		}
		if err := store.CreateMandate(req.Context(), mandate); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		d.emitMandateChanged(req.Context(), userID, "grant", *mandate)
		response := map[string]any{"mandate": desktopMandateFrom(*mandate)}
		// §3.1: ограничения, не исполняемые в runtime, помечаются явно —
		// не молча принимаются как действующие.
		if notes := execBudgetUnsupportedNotes(mandate.Limits); len(notes) > 0 {
			response["limits_notes"] = notes
		}
		writeJSON(w, http.StatusOK, response)
	})

	// Действительные мандаты пользователя: без отозванных и истёкших.
	mux.HandleFunc("GET /v1/desktop/mandates", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewMandates) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.mandateStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("mandate storage is not available"))
			return
		}
		mandates, err := store.ListMandates(req.Context(), userID, true)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		out := make([]desktopMandate, 0, len(mandates))
		for _, m := range mandates {
			out = append(out, desktopMandateFrom(m))
		}
		writeJSON(w, http.StatusOK, map[string]any{"mandates": out})
	})

	mux.HandleFunc("GET /v1/desktop/mandates/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermViewMandates) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.mandateStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("mandate storage is not available"))
			return
		}
		mandate, ok := d.ownedMandate(w, req, store, req.PathValue("id"), userID)
		if !ok {
			return
		}
		// §5.3: детали ограниченного мандата — чувствительные сведения;
		// фактическое чтение фиксируется аудитом (открытие содержимого).
		if desktopMandateLimited(mandate) {
			auditSensitiveView(req.Context(), d.store, req, workspace.AuditMandateDetailsViewed, workspace.SensitiveViewAccess{
				DataType: "mandate_details", EntityKind: "mandate", EntityID: mandate.ID,
				RunID: mandate.RunID, TargetID: mandate.TargetID,
			}, sensitiveFingerprint(fmt.Sprint(mandate.Limits), mandate.ScopeKind, mandate.ScopeID, mandate.Status))
		}
		writeJSON(w, http.StatusOK, map[string]any{"mandate": desktopMandateFrom(mandate)})
	})

	// Сужение: новые лимиты обязаны быть подмножеством текущих.
	mux.HandleFunc("POST /v1/desktop/mandates/{id}/narrow", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermManageMandate) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.mandateStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("mandate storage is not available"))
			return
		}
		cmd, ok := decodeDesktopMandateCommand(w, req)
		if !ok {
			return
		}
		limits := cmd.Mandate.Limits
		if limits == nil {
			writeError(w, http.StatusUnprocessableEntity, errors.New("limits is required"))
			return
		}
		mandate, ok := d.ownedMandate(w, req, store, req.PathValue("id"), userID)
		if !ok {
			return
		}
		if violations := workspace.MandateLimitsViolations(limits, mandate.Limits); len(violations) > 0 {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"error":      "narrowed limits exceed current mandate limits",
				"violations": violations,
			})
			return
		}
		if err := store.NarrowMandate(req.Context(), mandate.ID, limits); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		mandate.Limits = limits
		d.emitMandateChanged(req.Context(), userID, "narrow", mandate)
		writeJSON(w, http.StatusOK, map[string]any{"mandate": desktopMandateFrom(mandate)})
	})

	// Отзыв идемпотентен; событие mandate.changed — только на реальном переходе.
	mux.HandleFunc("POST /v1/desktop/mandates/{id}/revoke", func(w http.ResponseWriter, req *http.Request) {
		if !allowPermission(w, req, gate, PermManageMandate) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		store, ok := d.mandateStore()
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("mandate storage is not available"))
			return
		}
		mandate, ok := d.ownedMandate(w, req, store, req.PathValue("id"), userID)
		if !ok {
			return
		}
		transitioned, err := store.RevokeMandate(req.Context(), mandate.ID, time.Now().UTC())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if transitioned {
			// Отзыв закрывает и сессии адаптеров мандата (§6.4 п.6).
			notifyExecutionMandateRevoked(req.Context(), mandate.ID)
		}
		updated, err := store.GetMandate(req.Context(), mandate.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if transitioned {
			d.emitMandateChanged(req.Context(), userID, "revoke", updated)
		}
		payload := map[string]any{"mandate": desktopMandateFrom(updated)}
		// Intervention-учёт ECP (§7.7): отзыв фиксируется как revoke_mandate
		// Intervention. Optional (тип-ассерция): без подключённого Execution
		// Control Service маршрут работает как раньше.
		if card, app, recorded := executionRecordMandateRevoke(req.Context(), store, userID, mandate.ID, "mandate revoked via the desktop API"); recorded {
			payload["intervention"] = card
			payload["application"] = app
		}
		writeJSON(w, http.StatusOK, payload)
	})
}

// checkMandateParent — родитель обязан существовать, принадлежать пользователю
// и быть действительным, а лимиты — не шире родительских (§9.3).
func (d *desktopAPI) checkMandateParent(w http.ResponseWriter, req *http.Request, store desktopMandateStore, userID string, draft desktopMandate) bool {
	parent, err := store.GetMandate(req.Context(), draft.ParentID)
	if errors.Is(err, workspace.ErrNotFound) {
		writeError(w, http.StatusNotFound, errors.New("parent mandate not found"))
		return false
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return false
	}
	if parent.UserID != userID {
		writeError(w, http.StatusForbidden, errors.New("parent mandate belongs to another user"))
		return false
	}
	if !parent.ActiveAt(time.Now().UTC()) {
		writeError(w, http.StatusUnprocessableEntity, errors.New("parent mandate is not active"))
		return false
	}
	if violations := workspace.MandateLimitsViolations(draft.Limits, parent.Limits); len(violations) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"error":      "child mandate exceeds parent limits",
			"violations": violations,
		})
		return false
	}
	return true
}

// ownedMandate читает мандат и проверяет self-scope: чужой мандат закрыт 403.
func (d *desktopAPI) ownedMandate(w http.ResponseWriter, req *http.Request, store desktopMandateStore, id, userID string) (workspace.Mandate, bool) {
	mandate, err := store.GetMandate(req.Context(), id)
	if errors.Is(err, workspace.ErrNotFound) {
		writeError(w, http.StatusNotFound, err)
		return workspace.Mandate{}, false
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return workspace.Mandate{}, false
	}
	if mandate.UserID != userID {
		writeError(w, http.StatusForbidden, errors.New("this mandate belongs to another user"))
		return workspace.Mandate{}, false
	}
	return mandate, true
}

// collectMandates — действующие мандаты пользователя для снимка состояния.
func (d *desktopAPI) collectMandates(ctx context.Context, userID string) ([]desktopMandate, error) {
	store, ok := d.mandateStore()
	if !ok {
		return nil, nil
	}
	mandates, err := store.ListMandates(ctx, userID, true)
	if err != nil {
		return nil, err
	}
	out := make([]desktopMandate, 0, len(mandates))
	for i := range mandates {
		out = append(out, desktopMandateFrom(mandates[i]))
	}
	return out, nil
}

func (d *desktopAPI) mandateStore() (desktopMandateStore, bool) {
	store, ok := d.store.(desktopMandateStore)
	return store, ok
}

// emitMandateChanged — событие mandate.changed (protocol::events) на выдаче,
// сужении и отзыве мандата.
func (d *desktopAPI) emitMandateChanged(ctx context.Context, userID, action string, m workspace.Mandate) {
	d.emitDesktopEvent(ctx, userID, "mandate.changed", m.ID, map[string]any{
		"action":     action,
		"mandate_id": m.ID,
		"mandate":    desktopMandateFrom(m),
	})
}

// decodeDesktopMandateCommand принимает команду протокола ({action, mandate}),
// обёртку ({mandate: {...}}), плоское тело мандата и ({limits: {...}}) для
// narrow.
func decodeDesktopMandateCommand(w http.ResponseWriter, req *http.Request) (desktopMandateCommand, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1<<16))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return desktopMandateCommand{}, false
	}
	var cmd desktopMandateCommand
	_ = json.Unmarshal(body, &cmd)
	if cmd.Mandate.ScopeKind == "" && cmd.Mandate.ScopeID == "" && cmd.Mandate.ID == "" && cmd.Mandate.Limits == nil {
		var flat desktopMandate
		if err := json.Unmarshal(body, &flat); err == nil {
			cmd.Mandate = flat
		}
	}
	if cmd.Mandate.ScopeKind == "" && cmd.Mandate.ScopeID == "" && cmd.Mandate.Limits == nil {
		var bare struct {
			Limits map[string]any `json:"limits"`
		}
		if err := json.Unmarshal(body, &bare); err == nil && bare.Limits != nil {
			cmd.Mandate.Limits = bare.Limits
		}
	}
	if cmd.Mandate.ScopeKind == "" && cmd.Mandate.ScopeID == "" && cmd.Mandate.Limits == nil {
		writeError(w, http.StatusBadRequest, errors.New("mandate body is required"))
		return desktopMandateCommand{}, false
	}
	return cmd, true
}

func desktopValidateMandateDraft(draft desktopMandate, now time.Time) error {
	if !desktopMandateScopeKinds[draft.ScopeKind] {
		return errors.New("scope_kind must be agent, task, saga, workspace, node, tool_request or human_request")
	}
	if draft.ScopeID == "" {
		return errors.New("scope_id is required")
	}
	if draft.ExpiresAt != nil && !draft.ExpiresAt.After(now) {
		return errors.New("expires_at must be in the future")
	}
	return nil
}

// desktopMandateID — короткий непредсказуемый идентификатор мандата.
func desktopMandateID() string {
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	return "mand-" + strconv.FormatInt(time.Now().UTC().UnixNano(), 10) + "-" + hex.EncodeToString(buf[:])
}

// desktopMandateFrom проецирует хранимый мандат в модель протокола
// (protocol::Mandate: revoked вместо revoked_at).
func desktopMandateFrom(m workspace.Mandate) desktopMandate {
	limits := m.Limits
	if limits == nil {
		limits = map[string]any{}
	}
	return desktopMandate{
		ID: m.ID, Scope: desktopMandateScopeFrom(m.ScopeKind, m.ScopeID),
		ScopeKind: m.ScopeKind, ScopeID: m.ScopeID,
		Limits: limits, IssuedBy: m.IssuedBy, ParentID: m.ParentID,
		ExpiresAt: m.ExpiresAt, Revoked: m.Revoked(),
	}
}

// desktopMandateScopeFrom складывает плоскую пару (kind, id) в область
// действия формы протокола ({kind: "task", task_id: ...}).
func desktopMandateScopeFrom(kind, id string) desktopMandateScope {
	scope := desktopMandateScope{Kind: kind}
	switch kind {
	case "agent":
		scope.AgentID = id
	case "task":
		scope.TaskID = id
	case "saga":
		scope.SagaID = id
	case "workspace":
		scope.WorkspaceID = id
	case "node":
		scope.NodeID = id
	}
	return scope
}

// ---------------------------------------------------------------------------
// Мандаты HITL-решений (§8.4 → §9)
// ---------------------------------------------------------------------------

// desktopMandateOutcome — мандат-итог решения пользователя; в response
// human_request он превращается в granted_mandate_id / mandate_status.
type desktopMandateOutcome struct {
	Status    string // active | revoked | none | not_supported
	GrantedID string
	RevokedID string
}

// hitlMandateScope — область мандата HITL-решения: tool request, если операция
// запроса принадлежит tool request реестра узлов (мост
// tool_request_id↔operation_id, desktop_execution.go), иначе сам human request.
func (d *desktopAPI) hitlMandateScope(row workspace.HumanRequest) (string, string) {
	d.nodes.mu.Lock()
	defer d.nodes.mu.Unlock()
	for _, rec := range d.nodes.requests {
		if rec != nil && rec.payload.OperationID == row.ID {
			return "tool_request", rec.payload.RequestID
		}
	}
	return "human_request", row.ID
}

// hitlGrantMandate — ограниченный мандат решения grant_scoped_permission:
// область — запрос (tool request / human request), срок — дедлайн запроса или
// 24 часа, без делегирований; выдал — пользователь.
func (d *desktopAPI) hitlGrantMandate(ctx context.Context, store desktopMandateStore, row workspace.HumanRequest, userID string, now time.Time) (desktopMandateOutcome, error) {
	// Карточка запроса полномочий (execution.mandate.request): выдаётся сам
	// запрошенный мандат (requested → authorized → active, §6.3), а не
	// параллельный скоуп-мандат — агент ждёт именно его (блокирующий тулза),
	// и только его проверяет fail-closed контур операций (§2.1).
	if mandateID, ok := execPrefNarrowMandateID(row.RunID); ok {
		return applyExecPrefMandateDecision(ctx, store, mandateID, userID, now, true, func(action string, m workspace.Mandate) {
			d.emitMandateChanged(ctx, userID, action, m)
		})
	}
	expires := now.Add(24 * time.Hour)
	if row.ExpiresAt != nil && row.ExpiresAt.After(now) {
		expires = *row.ExpiresAt
	}
	return d.hitlCreateScopedMandate(ctx, store, row, userID, now, desktopHitlMandateLimits(row), expires)
}

// hitlCreateScopedMandate — каркас выдачи мандата HITL-решения: область —
// запрос, лимиты и срок задаёт решение (для narrow — суженные, §7.2).
func (d *desktopAPI) hitlCreateScopedMandate(ctx context.Context, store desktopMandateStore, row workspace.HumanRequest, userID string, now time.Time, limits map[string]any, expires time.Time) (desktopMandateOutcome, error) {
	kind, scopeID := d.hitlMandateScope(row)
	mandate := &workspace.Mandate{
		ID:        desktopMandateID(),
		UserID:    userID,
		ScopeKind: kind,
		ScopeID:   scopeID,
		Limits:    limits,
		IssuedBy:  userID,
		ExpiresAt: &expires,
		CreatedAt: now,
	}
	if err := store.CreateMandate(ctx, mandate); err != nil {
		return desktopMandateOutcome{}, err
	}
	d.emitMandateChanged(ctx, userID, "grant", *mandate)
	return desktopMandateOutcome{Status: "active", GrantedID: mandate.ID}, nil
}

// errExecPrefNarrowViolation — решение «Изменить ограничения» расширяет
// текущие ограничения (§6.4 п.2): HTTP-контур отвечает 422 с деталями.
var errExecPrefNarrowViolation = errors.New("narrowed limits exceed the current mandate")

// execPrefNarrowMandateID — id мандата запроса полномочий по RunID human_request
// карточки execution.mandate.request ("mandate-request/«id»").
func execPrefNarrowMandateID(runID string) (string, bool) {
	id, ok := strings.CutPrefix(runID, executionMandateRequestPrefix)
	return id, ok && id != ""
}

// hitlNarrowMandate — решение «Изменить ограничения» (§7.2): согласованные
// ограничения применяются и мандат выдаётся СУЖЕННЫМ (только ⊆, §6.4 п.2).
// Для строки запроса полномочий сужается и выдаётся сам запрошенный мандат
// (requested → authorized → active); для прочих запросов выдаётся ограниченный
// мандат области запроса с суженными лимитами (каркас grant_scoped_permission).
// Сужение никогда не выдаёт больше запрошенного — расширение отклоняется.
func (d *desktopAPI) hitlNarrowMandate(ctx context.Context, store desktopMandateStore, row workspace.HumanRequest, decision desktopHitlDecision, userID string, now time.Time) (desktopMandateOutcome, error) {
	spec := workspace.MandateNarrowSpecFromValues(decision.Values)
	if spec.Empty() {
		return desktopMandateOutcome{}, errors.New("narrow requires narrowed values (allowed_paths, denied_paths, operations, network_access, allowed_hosts, allowed_ports, denied_hosts, expires_in_seconds)")
	}
	if mandateID, ok := execPrefNarrowMandateID(row.RunID); ok {
		mandate, err := store.GetMandate(ctx, mandateID)
		if err == nil && mandate.UserID == userID &&
			(mandate.Status == workspace.MandateStatusRequested || mandate.Status == workspace.MandateStatusReviewing) {
			limits, err := workspace.NarrowedMandateLimits(mandate.Limits, spec)
			if err != nil {
				return desktopMandateOutcome{}, fmt.Errorf("%w: %s", errExecPrefNarrowViolation, err)
			}
			expires := workspace.NarrowedMandateExpiry(mandate.ExpiresAt, spec, now)
			if err := store.NarrowMandateUntil(ctx, mandate.ID, limits, expires); err != nil {
				return desktopMandateOutcome{}, err
			}
			// Выдача суженным: requested → authorized → active (§6.3).
			if _, err := store.TransitionMandate(ctx, mandate.ID, workspace.MandateStatusAuthorized, now); err != nil {
				return desktopMandateOutcome{}, err
			}
			if _, err := store.TransitionMandate(ctx, mandate.ID, workspace.MandateStatusActive, now); err != nil {
				return desktopMandateOutcome{}, err
			}
			mandate.Limits = limits
			mandate.ExpiresAt = expires
			mandate.Status = workspace.MandateStatusActive
			d.emitMandateChanged(ctx, userID, "narrow", mandate)
			return desktopMandateOutcome{Status: "active", GrantedID: mandate.ID}, nil
		}
	}
	// Прочие запросы: ограниченный мандат области запроса с суженными лимитами.
	limits, err := workspace.NarrowedMandateLimits(desktopHitlMandateLimits(row), spec)
	if err != nil {
		return desktopMandateOutcome{}, fmt.Errorf("%w: %s", errExecPrefNarrowViolation, err)
	}
	expires := now.Add(24 * time.Hour)
	if row.ExpiresAt != nil && row.ExpiresAt.After(now) {
		expires = *row.ExpiresAt
	}
	expires = *workspace.NarrowedMandateExpiry(&expires, spec, now)
	return d.hitlCreateScopedMandate(ctx, store, row, userID, now, limits, expires)
}

// applyExecPrefMandateDecision — решение по мандату карточки запроса
// полномочий (execution.mandate.request), общее для десктопа и веб-роута
// approval: «одобрить» переводит запрошенный мандат requested/reviewing →
// authorized → active (§6.3), «отклонить» — requested/reviewing → denied,
// активный отзывается (revoked). Повторное применение идемпотентно: уже
// активный мандат при повторном одобрении не падает с ошибкой. changed —
// необязательное уведомление подписчиков десктопа (mandate.changed).
func applyExecPrefMandateDecision(ctx context.Context, store desktopMandateStore, mandateID, userID string, now time.Time, approve bool, changed func(action string, m workspace.Mandate)) (desktopMandateOutcome, error) {
	mandate, err := store.GetMandate(ctx, mandateID)
	if err != nil {
		return desktopMandateOutcome{}, err
	}
	if mandate.UserID != "" && mandate.UserID != userID {
		return desktopMandateOutcome{}, errors.New("this mandate belongs to another user")
	}
	if approve {
		if mandate.Status == workspace.MandateStatusActive {
			return desktopMandateOutcome{Status: "active", GrantedID: mandate.ID}, nil
		}
		if mandate.Status != workspace.MandateStatusRequested && mandate.Status != workspace.MandateStatusReviewing {
			return desktopMandateOutcome{}, fmt.Errorf("mandate is %s: only a requested mandate can be granted", mandate.Status)
		}
		// Выдача запрошенным набором ограничений: requested → authorized →
		// active (§6.3, детерминированный граф). Сужение — отдельное решение
		// narrow (hitlNarrowMandate).
		if _, err := store.TransitionMandate(ctx, mandate.ID, workspace.MandateStatusAuthorized, now); err != nil {
			return desktopMandateOutcome{}, err
		}
		if _, err := store.TransitionMandate(ctx, mandate.ID, workspace.MandateStatusActive, now); err != nil {
			return desktopMandateOutcome{}, err
		}
		mandate.Status = workspace.MandateStatusActive
		if changed != nil {
			changed("grant", mandate)
		}
		return desktopMandateOutcome{Status: "active", GrantedID: mandate.ID}, nil
	}
	if mandate.Revoked() {
		return desktopMandateOutcome{Status: "revoked", RevokedID: mandate.ID}, nil
	}
	if mandate.Status == workspace.MandateStatusActive || mandate.Status == workspace.MandateStatusSuspended {
		transitioned, err := store.RevokeMandate(ctx, mandate.ID, now)
		if err != nil {
			return desktopMandateOutcome{}, err
		}
		if transitioned {
			// Отзыв закрывает и сессии адаптеров мандата (§6.4 п.6).
			notifyExecutionMandateRevoked(ctx, mandate.ID)
			mandate.Status = workspace.MandateStatusRevoked
			if changed != nil {
				changed("revoke", mandate)
			}
		}
		return desktopMandateOutcome{Status: "revoked", RevokedID: mandate.ID}, nil
	}
	if mandate.Status != workspace.MandateStatusRequested && mandate.Status != workspace.MandateStatusReviewing {
		return desktopMandateOutcome{}, fmt.Errorf("mandate is %s: it cannot be denied from this state", mandate.Status)
	}
	if _, err := store.TransitionMandate(ctx, mandate.ID, workspace.MandateStatusDenied, now); err != nil {
		return desktopMandateOutcome{}, err
	}
	mandate.Status = workspace.MandateStatusDenied
	if changed != nil {
		changed("revoke", mandate)
	}
	return desktopMandateOutcome{Status: "revoked", RevokedID: mandate.ID}, nil
}

// hitlRevokeMandate — revoke_permission отзывает последний действительный
// мандат запроса (область запроса — как при выдаче).
func (d *desktopAPI) hitlRevokeMandate(ctx context.Context, store desktopMandateStore, row workspace.HumanRequest, userID string, now time.Time) (desktopMandateOutcome, error) {
	// Карточка запроса полномочий: отказ/отзыв адресует сам запрошенный мандат
	// (denied, пока он не выдан; revoked — если уже активен), а не
	// параллельные скоуп-мандаты, которых у такой карточки нет.
	if mandateID, ok := execPrefNarrowMandateID(row.RunID); ok {
		return applyExecPrefMandateDecision(ctx, store, mandateID, userID, now, false, func(action string, m workspace.Mandate) {
			d.emitMandateChanged(ctx, userID, action, m)
		})
	}
	kind, scopeID := d.hitlMandateScope(row)
	mandates, err := store.ListMandates(ctx, userID, true)
	if err != nil {
		return desktopMandateOutcome{}, err
	}
	last := -1
	for i := range mandates {
		m := mandates[i]
		scoped := m.ScopeKind == kind && m.ScopeID == scopeID
		if !scoped && m.ScopeID != row.ID {
			continue
		}
		if last < 0 || m.CreatedAt.After(mandates[last].CreatedAt) {
			last = i
		}
	}
	if last < 0 {
		return desktopMandateOutcome{Status: "none"}, nil
	}
	revoked := mandates[last]
	transitioned, err := store.RevokeMandate(ctx, revoked.ID, now)
	if err != nil {
		return desktopMandateOutcome{}, err
	}
	if transitioned {
		revoked.RevokedAt = &now
		// Отзыв закрывает и сессии адаптеров мандата (§6.4 п.6).
		notifyExecutionMandateRevoked(ctx, revoked.ID)
		d.emitMandateChanged(ctx, userID, "revoke", revoked)
	}
	return desktopMandateOutcome{Status: "revoked", RevokedID: revoked.ID}, nil
}

// applyHitlMandate — мандат-операция решения пользователя: выдача
// ограниченного мандата, выдача суженного («Изменить ограничения», §7.2) или
// отзыв последнего мандата запроса.
func (d *desktopAPI) applyHitlMandate(ctx context.Context, store desktopMandateStore, row workspace.HumanRequest, decision desktopHitlDecision, userID string, now time.Time) (desktopMandateOutcome, error) {
	switch decision.Decision {
	case "grant_scoped_permission":
		return d.hitlGrantMandate(ctx, store, row, userID, now)
	case "narrow":
		return d.hitlNarrowMandate(ctx, store, row, decision, userID, now)
	default:
		return d.hitlRevokeMandate(ctx, store, row, userID, now)
	}
}

// desktopHitlMandateLimits — «ограниченный» набор лимитов HITL-мандата: только
// ресурсы карточки запроса, запрошенная операция и запрет делегирований.
func desktopHitlMandateLimits(row workspace.HumanRequest) map[string]any {
	return map[string]any{
		"allowed_resources":  append([]string{}, row.Options...),
		"allowed_operations": []string{"exec"},
		"max_delegations":    0,
	}
}
