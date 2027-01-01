package main

// Local Execution Nodes (§10.2): реестр узлов исполнения, регистрация/отзыв,
// heartbeat и снимки для GET /v1/desktop/state.
//
// Инвариант §2.2: отключение Desktop не останавливает серверную работу
// агентов — состояние исполнения живёт в реестре независимо от подключения
// клиента, а недоступность узла отражается явно: протухший heartbeat
// (> desktopNodeStaleAfter) читается как connection_state="unavailable".
//
// Персистентность: узлы и tool requests хранятся через desktopRuntimeStore
// (workspace-таблицы desktop_execution_node/desktop_tool_request, миграция
// 0052) — очередь операций и реестр переживают рестарт ядра. Здесь же живут
// WS-подписчики канала исполнения (эфемерное состояние соединений) и in-memory
// fallback для desktopStore без персистентной поверхности.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// desktopNodeStaleAfter — протухание heartbeat: старше — узел показывается
// "unavailable". Проверка при чтении достаточна, фоновый цикл не нужен.
const desktopNodeStaleAfter = 2 * time.Minute

// desktopNodeDeadAfter — узел, не выходивший на связь дольше этого срока,
// считается умершей идентичностью (файл identity клиента пересоздан, машина
// ушла навсегда): новая регистрация того же владельца отзывает такие узлы
// вместе с их средой реестра. Короче краткого офлайна (ноутбук на ночь,
// §8.1 «возвращение машины») порог не опускается — отзыв необратим без
// явного reinstate (§3.5), а живая машина не должна терять идентичность из-за
// выходных. 98 узлов при 1 реальной машине (2026-12..2027-01) — цена слабого
// порога: каждая пересозданная identity клиента оставалась «активной» навсегда.
const desktopNodeDeadAfter = 7 * 24 * time.Hour

// Состояния узла (protocol::execution::NodeConnectionState / NodeSecurityStatus).
const (
	desktopNodeConnected    = "connected"
	desktopNodeDisconnected = "disconnected"
	desktopNodeRevoked      = "revoked"
	desktopNodeUnavailable  = "unavailable"
)

// desktopRuntimeStore — опциональная персистентность Local Runtime поверх
// desktopStore (*workspace.Store): реестр узлов и очередь tool requests
// переживают рестарт ядра. desktopStore этой поверхности не несёт, поэтому
// подключение — type assertion (паттерн desktop_agents.go/desktop_events.go).
type desktopRuntimeStore interface {
	UpsertExecutionNode(ctx context.Context, node workspace.DesktopExecutionNode) (bool, error)
	GetExecutionNode(ctx context.Context, id string) (workspace.DesktopExecutionNode, error)
	ListExecutionNodes(ctx context.Context, owner string) ([]workspace.DesktopExecutionNode, error)
	RevokeExecutionNode(ctx context.Context, id string) error
	ReinstateExecutionNode(ctx context.Context, id string) error
	TouchNodeHeartbeat(ctx context.Context, id string, at time.Time) error

	InsertToolRequest(ctx context.Context, req workspace.DesktopToolRequest) (bool, error)
	GetToolRequest(ctx context.Context, requestID string) (workspace.DesktopToolRequest, error)
	ListToolRequests(ctx context.Context, f workspace.DesktopToolRequestFilter) ([]workspace.DesktopToolRequest, error)
	UpdateToolRequestStatus(ctx context.Context, requestID, status string,
		finishedAt *time.Time, result *workspace.DesktopToolResult) (bool, error)
}

var _ desktopRuntimeStore = (*workspace.Store)(nil)

// desktopNodeRegistry — живое состояние Local Runtime: WS-bus канала
// исполнения, момент старта процесса (восстановление «running»-сессий) и
// рабочий набор записей запросов. Записи — in-memory fallback персистентности
// для desktopStore без desktopRuntimeStore и write-through кэш поверх store
// (их читают смежные поверхности, desktop_mandate.go).
type desktopNodeRegistry struct {
	mu       sync.Mutex
	nodes    map[string]workspace.DesktopExecutionNode
	requests map[string]*desktopExecRequestRec
	subs     map[*desktopExecSub]struct{}
	bootAt   time.Time
}

func (r *desktopNodeRegistry) init() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bootAt = time.Now().UTC()
	r.resetLocked()
}

func (r *desktopNodeRegistry) resetLocked() {
	r.nodes = map[string]workspace.DesktopExecutionNode{}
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

// cacheRec держит запись запроса в рабочем наборе реестра.
func (r *desktopNodeRegistry) cacheRec(rec *desktopExecRequestRec) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensureLocked()
	if rec != nil {
		r.requests[rec.payload.RequestID] = rec
	}
}

// memory — in-memory реализация desktopRuntimeStore поверх карт реестра.
func (r *desktopNodeRegistry) memory() desktopMemoryRuntime {
	return desktopMemoryRuntime{reg: r}
}

// desktopRuntime — реестр исполнения запроса: персистентный store, если
// desktopStore его несёт, иначе in-memory реестр.
func (d *desktopAPI) desktopRuntime() desktopRuntimeStore {
	if rt, ok := d.store.(desktopRuntimeStore); ok {
		return rt
	}
	return d.nodes.memory()
}

// desktopExecID — короткий непредсказуемый идентификатор (session-*, wssession-*).
func desktopExecID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

// ---------------------------------------------------------------------------
// Модель ↔ строка хранилища
// ---------------------------------------------------------------------------

// desktopExecNodeRow — строка узла для хранилища. registeredAt — момент
// регистрации (перерегистрация обновляет его), RevokedAt всегда nil:
// регистрация полностью заменяет строку и снимает отзыв.
func desktopExecNodeRow(node desktopExecutionNode, registeredAt time.Time) workspace.DesktopExecutionNode {
	return workspace.DesktopExecutionNode{
		ID:             node.ID,
		Owner:          node.Owner,
		OS:             node.OS,
		ClientVersion:  node.ClientVersion,
		AvailableTools: node.AvailableTools,
		SecurityStatus: node.SecurityStatus,
		RegisteredAt:   registeredAt,
		LastSeenAt:     node.LastSeenAt,
	}
}

// desktopExecNodeModel — модель узла из строки; состояние подключения
// выводится из revoked_at (персистентный факт отзыва).
func desktopExecNodeModel(row workspace.DesktopExecutionNode) desktopExecutionNode {
	state := desktopNodeConnected
	if row.RevokedAt != nil {
		state = desktopNodeRevoked
	}
	tools := row.AvailableTools
	if tools == nil {
		tools = []string{}
	}
	return desktopExecutionNode{
		ID:              row.ID,
		Owner:           row.Owner,
		OS:              row.OS,
		ClientVersion:   row.ClientVersion,
		AvailableTools:  tools,
		ConnectionState: state,
		SecurityStatus:  row.SecurityStatus,
		LastSeenAt:      row.LastSeenAt,
	}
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
// In-memory fallback (desktopStore без desktopRuntimeStore)
// ---------------------------------------------------------------------------

// desktopMemoryRuntime повторяет семантику SQL-методов *workspace.Store на
// картах реестра: upsert с отзывом, атомарный статус-переход, ErrNotFound.
type desktopMemoryRuntime struct {
	reg *desktopNodeRegistry
}

var _ desktopRuntimeStore = desktopMemoryRuntime{}

func (m desktopMemoryRuntime) UpsertExecutionNode(_ context.Context, node workspace.DesktopExecutionNode) (bool, error) {
	m.reg.mu.Lock()
	defer m.reg.mu.Unlock()
	m.reg.ensureLocked()
	_, existed := m.reg.nodes[node.ID]
	m.reg.nodes[node.ID] = node
	return existed, nil
}

func (m desktopMemoryRuntime) GetExecutionNode(_ context.Context, id string) (workspace.DesktopExecutionNode, error) {
	m.reg.mu.Lock()
	defer m.reg.mu.Unlock()
	m.reg.ensureLocked()
	node, ok := m.reg.nodes[id]
	if !ok {
		return workspace.DesktopExecutionNode{}, workspace.ErrNotFound
	}
	return node, nil
}

func (m desktopMemoryRuntime) ListExecutionNodes(_ context.Context, owner string) ([]workspace.DesktopExecutionNode, error) {
	m.reg.mu.Lock()
	defer m.reg.mu.Unlock()
	m.reg.ensureLocked()
	out := []workspace.DesktopExecutionNode{}
	for _, node := range m.reg.nodes {
		if node.Owner == owner {
			out = append(out, node)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RegisteredAt.Equal(out[j].RegisteredAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].RegisteredAt.Before(out[j].RegisteredAt)
	})
	return out, nil
}

func (m desktopMemoryRuntime) RevokeExecutionNode(_ context.Context, id string) error {
	m.reg.mu.Lock()
	defer m.reg.mu.Unlock()
	m.reg.ensureLocked()
	node, ok := m.reg.nodes[id]
	if !ok {
		return workspace.ErrNotFound
	}
	now := time.Now().UTC()
	node.RevokedAt = &now
	m.reg.nodes[id] = node
	return nil
}

// ReinstateExecutionNode — явный возврат узла в строй (§3.5); перерегистрация
// сама отзыв не снимает.
func (m desktopMemoryRuntime) ReinstateExecutionNode(_ context.Context, id string) error {
	m.reg.mu.Lock()
	defer m.reg.mu.Unlock()
	m.reg.ensureLocked()
	node, ok := m.reg.nodes[id]
	if !ok {
		return workspace.ErrNotFound
	}
	node.RevokedAt = nil
	m.reg.nodes[id] = node
	return nil
}

func (m desktopMemoryRuntime) TouchNodeHeartbeat(_ context.Context, id string, at time.Time) error {
	m.reg.mu.Lock()
	defer m.reg.mu.Unlock()
	m.reg.ensureLocked()
	node, ok := m.reg.nodes[id]
	if !ok {
		return workspace.ErrNotFound
	}
	node.LastSeenAt = &at
	m.reg.nodes[id] = node
	return nil
}

func (m desktopMemoryRuntime) InsertToolRequest(_ context.Context, req workspace.DesktopToolRequest) (bool, error) {
	m.reg.mu.Lock()
	defer m.reg.mu.Unlock()
	m.reg.ensureLocked()
	if _, exists := m.reg.requests[req.RequestID]; exists {
		return false, nil
	}
	rec, err := desktopExecReqRec(req)
	if err != nil {
		return false, err
	}
	m.reg.requests[req.RequestID] = rec
	return true, nil
}

func (m desktopMemoryRuntime) GetToolRequest(_ context.Context, requestID string) (workspace.DesktopToolRequest, error) {
	m.reg.mu.Lock()
	defer m.reg.mu.Unlock()
	m.reg.ensureLocked()
	rec, ok := m.reg.requests[requestID]
	if !ok {
		return workspace.DesktopToolRequest{}, workspace.ErrNotFound
	}
	return desktopExecReqRow(rec)
}

func (m desktopMemoryRuntime) ListToolRequests(_ context.Context, f workspace.DesktopToolRequestFilter) ([]workspace.DesktopToolRequest, error) {
	m.reg.mu.Lock()
	defer m.reg.mu.Unlock()
	m.reg.ensureLocked()
	recs := make([]*desktopExecRequestRec, 0, len(m.reg.requests))
	for _, rec := range m.reg.requests {
		if f.UserID != "" && rec.userID != f.UserID {
			continue
		}
		if f.NodeID != "" && rec.payload.NodeID != f.NodeID {
			continue
		}
		if f.Status != "" && rec.status != f.Status {
			continue
		}
		if f.Open && desktopExecIsTerminal(rec.status) {
			continue
		}
		recs = append(recs, rec)
	}
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].startedAt.Equal(recs[j].startedAt) {
			return recs[i].payload.RequestID < recs[j].payload.RequestID
		}
		return recs[i].startedAt.Before(recs[j].startedAt)
	})
	out := make([]workspace.DesktopToolRequest, 0, len(recs))
	for _, rec := range recs {
		row, err := desktopExecReqRow(rec)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}

func (m desktopMemoryRuntime) UpdateToolRequestStatus(_ context.Context, requestID, status string,
	finishedAt *time.Time, result *workspace.DesktopToolResult) (bool, error) {
	m.reg.mu.Lock()
	defer m.reg.mu.Unlock()
	m.reg.ensureLocked()
	rec, ok := m.reg.requests[requestID]
	if !ok || desktopExecIsTerminal(rec.status) || rec.status == status {
		return false, nil
	}
	rec.status = status
	rec.finishedAt = finishedAt
	if status == desktopExecStatusRunning && rec.runningAt == nil {
		now := time.Now().UTC()
		rec.runningAt = &now
	}
	if result != nil {
		rec.result = desktopExecResultModel(requestID, result)
	}
	return true, nil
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
		rt := d.desktopRuntime()
		nodeRevoked := false
		// Был ли узел недоступен до этой регистрации (протухший heartbeat):
		// тогда подключение — восстановление, а не рядовой refresh (§8.1).
		wasStale := false
		if existing, err := rt.GetExecutionNode(req.Context(), node.ID); err == nil {
			if existing.Owner != userID {
				writeError(w, http.StatusConflict, &desktopAPIError{
					Code: "node_conflict", Message: "node id is registered to another owner",
				})
				return
			}
			// Отзыв узла переживает переподключения (§3.5): регистрация
			// обновляет liveness, но не снимает отзыв и не воссоздаёт среду.
			nodeRevoked = existing.RevokedAt != nil
			wasStale = executionNodeUnavailableReason(existing, time.Now().UTC()) == "heartbeat_stale"
		} else if !errors.Is(err, workspace.ErrNotFound) {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		// Владелец и состояние подключения назначаются сервером: владелец —
		// идентичность запроса, подключение факт регистрации. Сырой владелец
		// машины ($USER коннектора) сохраняется отдельно для карточки среды,
		// как и сообщённый домашний каталог ($HOME).
		node.HostUser = strings.TrimSpace(body.Node.Owner)
		node.Home = strings.TrimSpace(node.Home)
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

		existed, err := rt.UpsertExecutionNode(req.Context(), desktopExecNodeRow(node, now))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		// Регистрация машины отражается в Registry сред (Этап 3, §3.2):
		// liveness-обновление без отмены решений пользователя; полномочия при
		// этом не выдаются. Отозванный узел среды не воссоздаёт (§3.5).
		d.syncWorkstationTarget(req.Context(), node, nodeRevoked)
		// Дубликаты машин (§3.2): новая идентичность той же машины вытесняет
		// протухшие дубликаты — одна машина занимает одну карточку.
		if !nodeRevoked {
			d.supersedeDuplicateWorkstations(req.Context(), node, userID)
		}
		// Умершие идентичности владельца (desktopNodeDeadAfter): регистрация
		// наводит порядок в реестре — узлы, молчащие неделю и дольше, отзываются
		// вместе со средой, а не копятся «активными» (supersede выше работает
		// только с карточками, совпавшими по имени машины).
		d.revokeDeadSiblingNodes(req.Context(), node, userID)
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
		// Возвращение машины на связь (§8.1): событие восстановления — агент
		// узнаёт, что инструменты среды снова работают. Нового Run не создаётся,
		// полномочия не выдаются, история не трогается.
		if wasStale && !nodeRevoked {
			d.emitNodeRestored(req.Context(), userID, node)
		}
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
		nodes, err := d.desktopExecNodes(req.Context(), userID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes})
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
		node, exists, err := d.desktopExecNode(req.Context(), nodeID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if !exists || node.Owner != userID {
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown node"})
			return
		}
		if err := d.desktopRuntime().RevokeExecutionNode(req.Context(), nodeID); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		node.ConnectionState = desktopNodeRevoked
		// Отзыв немедленно останавливает локальное исполнение (§17.2):
		// незавершённые запросы узла отменяются, их сессии закрываются.
		d.cancelNodeToolRequests(req.Context(), nodeID)
		// Отзыв узла отзывает и связанную среду реестра (§3.5).
		d.revokeWorkstationTarget(req.Context(), nodeID)
		if err := d.store.RecordAccessAudit(req.Context(), userID, "execution_node.revoked",
			"execution_node", node.ID, nil); err != nil {
			d.log.Warn("desktop: node audit failed", "node", node.ID, "err", err)
		}
		d.emitDesktopEvent(req.Context(), userID, "execution.node_revoked", node.ID, map[string]any{
			"node_id": node.ID,
		})
		writeJSON(w, http.StatusOK, map[string]any{"node": node})
	})

	// POST /v1/desktop/nodes/{id}/reinstate — возврат машины в строй (§3.5):
	// снимает отзыв узла и (пере)создаёт workstation-цель. Явное действие
	// пользователя: удалённая/отозванная машина не возвращается сама —
	// перерегистрация обновляет только liveness.
	mux.HandleFunc("POST /v1/desktop/nodes/{id}/reinstate", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		nodeID := req.PathValue("id")
		node, exists, err := d.desktopExecNode(req.Context(), nodeID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if !exists || node.Owner != userID {
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown node"})
			return
		}
		if err := d.desktopRuntime().ReinstateExecutionNode(req.Context(), nodeID); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		node.ConnectionState = desktopNodeConnected
		// Возврат в строй воссоздаёт workstation-цель (§3.2): машина снова
		// видна в реестре; полномочия по-прежнему выдаёт только Mandate.
		d.syncWorkstationTarget(req.Context(), node, false)
		if err := d.store.RecordAccessAudit(req.Context(), userID, "execution_node.reinstated",
			"execution_node", nodeID, nil); err != nil {
			d.log.Warn("desktop: node audit failed", "node", nodeID, "err", err)
		}
		d.emitDesktopEvent(req.Context(), userID, "execution.node_reinstated", node.ID, map[string]any{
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
		node, exists, err := d.desktopExecNode(req.Context(), nodeID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if !exists || node.Owner != userID {
			writeError(w, http.StatusNotFound, &desktopAPIError{Code: "not_found", Message: "unknown node"})
			return
		}
		if node.ConnectionState == desktopNodeRevoked {
			writeError(w, http.StatusConflict, &desktopAPIError{Code: "node_revoked", Message: "node has been revoked"})
			return
		}
		now := time.Now().UTC()
		// Heartbeat после протухания — возвращение машины на связь (§8.1), а не
		// рядовое подтверждение: агент получает событие восстановления.
		wasStale := executionNodeUnavailableReason(workspace.DesktopExecutionNode{
			LastSeenAt: node.LastSeenAt, RevokedAt: nil,
		}, now) == "heartbeat_stale"
		if err := d.desktopRuntime().TouchNodeHeartbeat(req.Context(), nodeID, now); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		node.LastSeenAt = &now
		node.ConnectionState = desktopNodeConnected
		if wasStale {
			d.emitNodeRestored(req.Context(), userID, node)
		}
		writeJSON(w, http.StatusOK, map[string]any{"node": node})
	})
}

// emitNodeRestored — машина снова на связи после недоступности (§8.1
// universal-workstation-model): аудит, событие desktop-потока и обновление
// состояния workstation-цели в реестре (оно эмитит target.online).
func (d *desktopAPI) emitNodeRestored(ctx context.Context, userID string, node desktopExecutionNode) {
	if err := d.store.RecordAccessAudit(ctx, userID, "execution_node.restored",
		"execution_node", node.ID, map[string]any{"os": node.OS, "client_version": node.ClientVersion}); err != nil {
		d.log.Warn("desktop: node audit failed", "node", node.ID, "err", err)
	}
	d.syncWorkstationTarget(ctx, node, false)
	d.emitDesktopEvent(ctx, userID, "execution.node_restored", node.ID, map[string]any{
		"node_id":         node.ID,
		"os":              node.OS,
		"available_tools": node.AvailableTools,
		"security_status": node.SecurityStatus,
	})
}

// desktopExecNode — один узел реестра (сырое состояние, без liveness).
func (d *desktopAPI) desktopExecNode(ctx context.Context, nodeID string) (desktopExecutionNode, bool, error) {
	row, err := d.desktopRuntime().GetExecutionNode(ctx, nodeID)
	if errors.Is(err, workspace.ErrNotFound) {
		return desktopExecutionNode{}, false, nil
	}
	if err != nil {
		return desktopExecutionNode{}, false, err
	}
	return desktopExecNodeModel(row), true, nil
}

// desktopExecNodes — узлы владельца с правилом протухания heartbeat.
func (d *desktopAPI) desktopExecNodes(ctx context.Context, owner string) ([]desktopExecutionNode, error) {
	rows, err := d.desktopRuntime().ListExecutionNodes(ctx, owner)
	if err != nil {
		return nil, err
	}
	out := make([]desktopExecutionNode, 0, len(rows))
	now := time.Now().UTC()
	for _, row := range rows {
		out = append(out, desktopNodeLiveness(desktopExecNodeModel(row), now))
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Снимки состояния (GET /v1/desktop/state)
// ---------------------------------------------------------------------------

// collectExecutionNodes — узлы пользователя для снимка состояния.
func (d *desktopAPI) collectExecutionNodes(ctx context.Context, userID string) ([]desktopExecutionNode, error) {
	return d.desktopExecNodes(ctx, userID)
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
	recs, err := d.desktopExecRequests(ctx, workspace.DesktopToolRequestFilter{UserID: userID})
	if err != nil {
		return nil, err
	}
	d.recoverDesktopExecRequests(ctx, recs)
	out := []desktopExecutionSession{}
	for _, rec := range recs {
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
