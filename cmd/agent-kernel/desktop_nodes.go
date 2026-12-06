package main

// Local Execution Nodes (§10.2): реестр узлов исполнения, регистрация/отзыв,
// heartbeat и снимки для GET /v1/desktop/state.
//
// Инвариант §2.2: отключение Desktop не останавливает серверную работу
// агентов — состояние исполнения живёт в реестре независимо от подключения
// клиента, а недоступность узла отражается явно: протухший heartbeat
// (> desktopNodeStaleAfter) читается как connection_state="unavailable".
//
// Реестр in-memory (персистентность — следующий шаг): desktopAPI фиксирован и
// несёт ровно одно поле nodes, поэтому tool request сессии и подписчики
// WS-канала исполнения живут здесь же.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/controlplane"
)

// desktopNodeStaleAfter — протухание heartbeat: старше — узел показывается
// "unavailable". Проверка при чтении достаточна, фоновый цикл не нужен.
const desktopNodeStaleAfter = 2 * time.Minute

// Состояния узла (protocol::execution::NodeConnectionState / NodeSecurityStatus).
const (
	desktopNodeConnected    = "connected"
	desktopNodeDisconnected = "disconnected"
	desktopNodeRevoked      = "revoked"
	desktopNodeUnavailable  = "unavailable"
)

type desktopNodeRegistry struct {
	mu    sync.Mutex
	nodes map[string]desktopExecutionNode

	// Состояние исполнения: зарегистрированные tool request сессии и живые
	// подписчики канала /v1/desktop/execution (см. desktop_execution.go).
	requests map[string]*desktopExecRequestRec
	subs     map[*desktopExecSub]struct{}
}

func (r *desktopNodeRegistry) init() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resetLocked()
}

func (r *desktopNodeRegistry) resetLocked() {
	r.nodes = map[string]desktopExecutionNode{}
	r.requests = map[string]*desktopExecRequestRec{}
	r.subs = map[*desktopExecSub]struct{}{}
}

// ensureLocked поднимает карты при нулевой инициализации (защита от
// конструирования desktopAPI без init).
func (r *desktopNodeRegistry) ensureLocked() {
	if r.nodes == nil || r.requests == nil || r.subs == nil {
		r.resetLocked()
	}
}

// desktopExecID — короткий непредсказуемый идентификатор (session-*, wssession-*).
func desktopExecID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

// ---------------------------------------------------------------------------
// Реестр: узлы
// ---------------------------------------------------------------------------

func (r *desktopNodeRegistry) getNode(id string) (desktopExecutionNode, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensureLocked()
	node, ok := r.nodes[id]
	return node, ok
}

// putNode регистрирует/перерегистрирует узел и возвращает предыдущее
// существование идентификатора.
func (r *desktopNodeRegistry) putNode(node desktopExecutionNode) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensureLocked()
	_, existed := r.nodes[node.ID]
	r.nodes[node.ID] = node
	return existed
}

// listNodes отдаёт узлы владельца; протухание heartbeat отражается при чтении.
func (r *desktopNodeRegistry) listNodes(owner string) []desktopExecutionNode {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensureLocked()
	out := []desktopExecutionNode{}
	for _, node := range r.nodes {
		if node.Owner != owner {
			continue
		}
		out = append(out, desktopNodeLiveness(node, time.Now().UTC()))
	}
	return out
}

// desktopNodeLiveness применяет правило протухания heartbeat: подключённый узел
// без свежего last_seen_at явно отражается как недоступный (§2.2).
func desktopNodeLiveness(node desktopExecutionNode, now time.Time) desktopExecutionNode {
	if node.ConnectionState != desktopNodeConnected {
		return node
	}
	if node.LastSeenAt == nil || now.Sub(*node.LastSeenAt) > desktopNodeStaleAfter {
		node.ConnectionState = desktopNodeUnavailable
	}
	return node
}

// ---------------------------------------------------------------------------
// HTTP-поверхность: POST/GET /v1/desktop/nodes, heartbeat, отзыв
// ---------------------------------------------------------------------------

func (d *desktopAPI) registerDesktopNodeRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// POST /v1/desktop/nodes — регистрация/перерегистрация узла.
	mux.HandleFunc("POST /v1/desktop/nodes", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleOperator) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var body desktopNodeRegistration
		if !decodeDesktopBody(w, req, &body) {
			return
		}
		node := body.Node
		node.ID = strings.TrimSpace(node.ID)
		if node.ID == "" {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "invalid_node", Message: "node.id is required",
			})
			return
		}
		if strings.TrimSpace(body.Attestation) == "" {
			writeError(w, http.StatusUnprocessableEntity, &desktopAPIError{
				Code: "attestation_required", Message: "node attestation must not be empty",
			})
			return
		}
		if existing, exists := d.nodes.getNode(node.ID); exists && existing.Owner != userID {
			writeError(w, http.StatusConflict, &desktopAPIError{
				Code: "node_conflict", Message: "node id is registered to another owner",
			})
			return
		}
		// Владелец и состояние подключения назначаются сервером: владелец —
		// идентичность запроса, подключение факт регистрации.
		node.Owner = userID
		node.OS = strings.TrimSpace(node.OS)
		if node.OS == "" {
			node.OS = "unknown"
		}
		node.SecurityStatus = strings.TrimSpace(node.SecurityStatus)
		if node.SecurityStatus == "" {
			node.SecurityStatus = "ok"
		}
		if node.AvailableTools == nil {
			node.AvailableTools = []string{}
		}
		node.ConnectionState = desktopNodeConnected
		now := time.Now().UTC()
		node.LastSeenAt = &now

		existed := d.nodes.putNode(node)
		if err := d.store.RecordAccessAudit(req.Context(), userID, "execution_node.registered",
			"execution_node", node.ID, map[string]any{"client_version": node.ClientVersion, "os": node.OS}); err != nil {
			d.log.Warn("desktop: node audit failed", "node", node.ID, "err", err)
		}
		d.emitDesktopEvent(req.Context(), userID, "execution.node_registered", node.ID, map[string]any{
			"node_id":         node.ID,
			"os":              node.OS,
			"client_version":  node.ClientVersion,
			"available_tools": node.AvailableTools,
			"security_status": node.SecurityStatus,
		})
		status := http.StatusCreated
		if existed {
			status = http.StatusOK
		}
		writeJSON(w, status, map[string]any{"node": node})
	})

	// GET /v1/desktop/nodes — узлы текущего пользователя.
	mux.HandleFunc("GET /v1/desktop/nodes", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"nodes": d.nodes.listNodes(userID)})
	})

	// DELETE /v1/desktop/nodes/{id} — отзыв узла: все сессии отменяются.
	mux.HandleFunc("DELETE /v1/desktop/nodes/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleOperator) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		nodeID := req.PathValue("id")
		node, exists := d.nodes.getNode(nodeID)
		if !exists || node.Owner != userID {
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown node"})
			return
		}
		node.ConnectionState = desktopNodeRevoked
		d.nodes.putNode(node)
		// Отзыв немедленно останавливает локальное исполнение (§17.2):
		// незавершённые запросы узла отменяются, их сессии закрываются.
		d.cancelNodeToolRequests(req.Context(), nodeID)
		if err := d.store.RecordAccessAudit(req.Context(), userID, "execution_node.revoked",
			"execution_node", node.ID, nil); err != nil {
			d.log.Warn("desktop: node audit failed", "node", node.ID, "err", err)
		}
		d.emitDesktopEvent(req.Context(), userID, "execution.node_revoked", node.ID, map[string]any{
			"node_id": node.ID,
		})
		writeJSON(w, http.StatusOK, map[string]any{"node": node})
	})

	// POST /v1/desktop/nodes/{id}/heartbeat — подтверждение жизни узла.
	mux.HandleFunc("POST /v1/desktop/nodes/{id}/heartbeat", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleOperator) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		nodeID := req.PathValue("id")
		node, exists := d.nodes.getNode(nodeID)
		if !exists || node.Owner != userID {
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown node"})
			return
		}
		if node.ConnectionState == desktopNodeRevoked {
			writeError(w, http.StatusConflict, &desktopAPIError{Code: "node_revoked", Message: "node has been revoked"})
			return
		}
		now := time.Now().UTC()
		node.LastSeenAt = &now
		node.ConnectionState = desktopNodeConnected
		d.nodes.putNode(node)
		writeJSON(w, http.StatusOK, map[string]any{"node": node})
	})
}

// ---------------------------------------------------------------------------
// Снимки состояния (GET /v1/desktop/state)
// ---------------------------------------------------------------------------

// collectExecutionNodes — узлы пользователя для снимка состояния.
func (d *desktopAPI) collectExecutionNodes(ctx context.Context, userID string) ([]desktopExecutionNode, error) {
	_ = ctx
	return d.nodes.listNodes(userID), nil
}

// sortDesktopExecutionSessions делает выдачу снимка детерминированной.
func sortDesktopExecutionSessions(sessions []desktopExecutionSession) {
	sort.SliceStable(sessions, func(i, j int) bool {
		if sessions[i].StartedAt.Equal(sessions[j].StartedAt) {
			return sessions[i].ID < sessions[j].ID
		}
		return sessions[i].StartedAt.Before(sessions[j].StartedAt)
	})
}

// collectExecutionSessions — сессии исполнения пользователя: одна сессия на
// каждый зарегистрированный tool request (protocol::execution::ExecutionSession).
func (d *desktopAPI) collectExecutionSessions(ctx context.Context, userID string) ([]desktopExecutionSession, error) {
	_ = ctx
	d.nodes.mu.Lock()
	defer d.nodes.mu.Unlock()
	d.nodes.ensureLocked()
	out := []desktopExecutionSession{}
	for _, rec := range d.nodes.requests {
		if rec.userID != userID {
			continue
		}
		session := desktopExecutionSession{
			ID:        rec.sessionID,
			RequestID: rec.payload.RequestID,
			NodeID:    rec.payload.NodeID,
			StartedAt: rec.startedAt,
			Status:    rec.status,
		}
		if rec.finishedAt != nil {
			finished := *rec.finishedAt
			session.FinishedAt = &finished
		}
		out = append(out, session)
	}
	sortDesktopExecutionSessions(out)
	return out, nil
}
