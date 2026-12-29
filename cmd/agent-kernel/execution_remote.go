package main

// Unified Execution — единый интерфейс инструментов агента (§5) поверх
// адаптеров подключения (docs/unified-execution-enviroment.md §4, §14.5):
//
//   - маршрутизация по типу Execution Target: workstation (Desktop Connector) —
//     существующий мост канонического Tool Request (desktop_localexec.go),
//     server/vm/container с адаптером ssh — execadapter.SSHAdapter;
//   - каждая операция проходит единый контур полномочий (§8.2,
//     desktop_dispatcher.go) и перепроверку адаптерной политики
//     (execadapter.CheckOperation, Mandate ⊆ PolicyView);
//   - Session Manager (§14.3): сессии адаптера живут по (target, mandate),
//     открываются лениво при первом вызове и закрываются по
//     execution.sessions.close и при отзыве мандата (§6.4 п.6);
//   - секреты подключения (§9) резолвит Credential Broker поверх
//     workspace.Secret; агент их не видит никогда — ни в результатах, ни в
//     ошибках (§9.1, §20.5).
//
// Встроенная среда текущего Run (та же, что sandbox) остаётся за sandbox-
// инструментами рана (run_command): вызов без явного target_id здесь не
// подразумевает «текущую машину» (§20.9).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/agent/execadapter"
	"github.com/temporality-project/temporality/observation/execstream"
	"github.com/temporality-project/temporality/workspace"
)

// ---------------------------------------------------------------------------
// Поверхность хранилища
// ---------------------------------------------------------------------------

// executionRemoteStore — поверхность реестра сред, мандатов и запросов
// человека для шлюза исполнения (*workspace.Store). Тестовые фейки реализуют
// тот же контракт.
type executionRemoteStore interface {
	executionMandateStore
	TransitionMandate(ctx context.Context, id, to string, at time.Time) (bool, error)
	NarrowMandateUntil(ctx context.Context, id string, limits map[string]any, expiresAt *time.Time) error

	GetExecutionTarget(ctx context.Context, id string) (workspace.ExecutionTarget, error)
	ListExecutionTargets(ctx context.Context, ownerID string) ([]workspace.ExecutionTarget, error)
	GetExecutionWorkspace(ctx context.Context, id string) (workspace.ExecutionWorkspace, error)
	ListExecutionWorkspaces(ctx context.Context, targetID string) ([]workspace.ExecutionWorkspace, error)
	ListExecutionWorkspacesByOwner(ctx context.Context, ownerID string) ([]workspace.ExecutionWorkspace, error)

	// GetRun — состояние Run для политики TTL сессий (§10.2 закрытие при
	// завершении Run согласно политике).
	GetRun(ctx context.Context, id string) (workspace.Run, error)

	CreateHumanRequest(ctx context.Context, r *workspace.HumanRequest) error
	GetHumanRequest(ctx context.Context, id string) (workspace.HumanRequest, error)

	// Предпочтения пользователя (§6.5): подсказки карточки запроса.
	GetMandatePref(ctx context.Context, userID, key string) (workspace.MandatePref, error)
	PutMandatePref(ctx context.Context, pref workspace.MandatePref) error
}

var _ executionRemoteStore = (*workspace.Store)(nil)

// executionAuditSink — опциональный журнал доступа (§12): выдача мандатов и
// жизненный цикл сессий фиксируются на границе Dispatcher.
type executionAuditSink interface {
	RecordAccessAudit(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error
}

// executionSecretStore — поверхность секретов для Credential Broker (§9.2).
type executionSecretStore interface {
	GetSecretByName(ctx context.Context, name string) (workspace.Secret, error)
	GetSecretValue(ctx context.Context, secretID string) (ciphertext, nonce []byte, err error)
}

// ---------------------------------------------------------------------------
// Session Manager (§14.3)
// ---------------------------------------------------------------------------

// executionSessionKey — сессия привязана к паре (среда, мандат): handle
// мандата не переиспользуется между Run (§5.4), значит и сессии не живут
// дольше мандата.
type executionSessionKey struct {
	targetID  string
	mandateID string
}

// executionSession — открытый канал адаптера (§2.4). Session не расширяет
// полномочия мандата: каждая операция внутри перепроверяется заново.
// LastActive — heartbeat сессии (§8.4): обновляется каждой операцией и
// каждым чанком живого вывода.
type executionSession struct {
	ID          string
	TargetID    string
	WorkspaceID string
	MandateID   string
	// RunID — Run-владелец сессии (§10.2): закрытие при завершении Run
	// согласно политике (KERNEL_EXEC_SESSION_CLOSE_ON_RUN_END).
	RunID      string
	Adapter    execadapter.Adapter
	OpenedAt   time.Time
	LastActive time.Time
	// LastHeartbeat — троттлинг событий session.heartbeat (§4.4).
	LastHeartbeat time.Time

	// --- Reconnection (§10.1) ---
	// disconnected — соединение потеряно; reconnecting — идёт управляемое
	// восстановление (попытки ограничены, команды НЕ повторяются).
	disconnected   bool
	disconnectedAt time.Time
	reconnectTries int
	lastAttemptAt  time.Time

	// tunnelsMu — отдельный замок поверх замка менеджера: список туннелей
	// меняет и закрывает только Session (§11.2).
	tunnelsMu sync.Mutex
	tunnels   []*executionTunnel
}

// ReconnectState — состояние переподключения сессии (§10.1) для
// отображения disconnected/reconnecting. Пустая строка — обычное состояние.
// Точка врезки: execution_sessions_api.go → executionSessionLiveState может
// возвращать это состояние вместо connected/degraded для живой сессии
// (файл не редактируется этой веткой — см. отчёт).
func (s *executionSession) ReconnectState() string {
	if s.disconnected {
		return executionSessionStateDisconnected
	}
	return ""
}

// addTunnel — туннель живёт в рамках сессии (§11.2).
func (s *executionSession) addTunnel(tunnel *executionTunnel) {
	s.tunnelsMu.Lock()
	defer s.tunnelsMu.Unlock()
	s.tunnels = append(s.tunnels, tunnel)
}

// closeTunnels закрывает туннели сессии: слушатели и все net.Conn (§11.2) —
// вызывается при execution.sessions.close и отзыве мандата (§6.4 п.6).
func (s *executionSession) closeTunnels() int {
	s.tunnelsMu.Lock()
	tunnels := s.tunnels
	s.tunnels = nil
	s.tunnelsMu.Unlock()
	for _, tunnel := range tunnels {
		tunnel.close()
	}
	return len(tunnels)
}

// executionSessionManager — реестр сессий адаптеров. Один экземпляр живёт на
// процесс (executionSessionRegistry): переоткрытие соединения между ходами
// диалога не требуется, а отзыв мандата закрывает все сессии мандата сразу.
type executionSessionManager struct {
	mu       sync.Mutex
	sessions map[executionSessionKey]*executionSession
	// ttl — TTL сессий (§10.2, env с дефолтами).
	ttl executionSessionTTLConfig
	// reconnect — политика восстановления (§10.1).
	reconnect executionReconnectPolicy
	// lastReconnect — глобальное ограничение частоты попыток (§10.1).
	lastReconnect time.Time
}

// executionSessionRegistry — процессный реестр SSH-сессий; отзыв мандата
// (notifyExecutionMandateRevoked, desktop_dispatcher.go) закрывает их.
var executionSessionRegistry = &executionSessionManager{
	sessions:  map[executionSessionKey]*executionSession{},
	ttl:       executionSessionTTLFromEnv(),
	reconnect: executionReconnectPolicyFromEnv(),
}

// open регистрирует подключённый адаптер. Возвращает уже существующую сессию
// (existing != nil), если параллельный вызов успел открыть её первым.
func (m *executionSessionManager) open(key executionSessionKey, workspaceID, runID string, adapter execadapter.Adapter, now time.Time) (sess *executionSession, existing *executionSession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions == nil {
		m.sessions = map[executionSessionKey]*executionSession{}
	}
	if current, ok := m.sessions[key]; ok {
		return current, current
	}
	sess = &executionSession{
		ID:          executionSessionID(key),
		TargetID:    key.targetID,
		WorkspaceID: workspaceID,
		MandateID:   key.mandateID,
		RunID:       runID,
		Adapter:     adapter,
		OpenedAt:    now,
		LastActive:  now,
	}
	m.sessions[key] = sess
	return sess, nil
}

// executionSessionID — стабильный id сессии по ключу (target, mandate):
// повторное открытие той же пары даёт тот же id (корреляция событий, §4.6).
func executionSessionID(key executionSessionKey) string {
	return "ses-" + desktopExecSafeID(key.targetID+"-"+key.mandateID)
}

func (m *executionSessionManager) get(key executionSessionKey) *executionSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[key]
}

func (m *executionSessionManager) touch(key executionSessionKey, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess, ok := m.sessions[key]; ok {
		sess.LastActive = now
	}
}

// closeKey закрывает одну сессию (Disconnect + туннели §11.2) и убирает её из
// реестра.
func (m *executionSessionManager) closeKey(ctx context.Context, key executionSessionKey) *executionSession {
	m.mu.Lock()
	sess := m.sessions[key]
	delete(m.sessions, key)
	m.mu.Unlock()
	if sess == nil {
		return nil
	}
	sess.closeTunnels()
	_ = sess.Adapter.Disconnect(ctx)
	return sess
}

// attachTunnel привязывает туннель к живой сессии (§11.2): сессия уже закрыта
// — туннель закрывается вызывающим, ответ — честный отказ.
func (m *executionSessionManager) attachTunnel(key executionSessionKey, tunnel *executionTunnel) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[key]
	if !ok {
		return errors.New("execution session closed before the tunnel opened")
	}
	sess.addTunnel(tunnel)
	return nil
}

// closeByMandate закрывает все сессии мандата (§6.4 п.6: отзыв прекращает и
// связанные операции). reason — причина разрыва для события session.* (§4.4);
// явное закрытие пользователем даёт session.closed, принудительный разрыв по
// мандату — session.disconnected. Без причины — очистка (session.closed).
// Возвращает число закрытых сессий.
func (m *executionSessionManager) closeByMandate(ctx context.Context, mandateID string, reason ...string) int {
	closeReason := "closed"
	if len(reason) > 0 && reason[0] != "" {
		closeReason = reason[0]
	}
	m.mu.Lock()
	var keys []executionSessionKey
	for key := range m.sessions {
		if key.mandateID == mandateID {
			keys = append(keys, key)
		}
	}
	m.mu.Unlock()
	closed := 0
	for _, key := range keys {
		if sess := m.closeKey(ctx, key); sess != nil {
			emitExecutionSessionClosed(ctx, sess, closeReason)
			closed++
		}
	}
	return closed
}

// executionSessionHeartbeatEvery — троттлинг session.heartbeat (§4.4): сессия
// живёт долго, а её активность видна по operation.*; heartbeat — редкий маркер
// «сессия жива после простоя», а не спам на каждую операцию.
const executionSessionHeartbeatEvery = 10 * time.Minute

// heartbeatDue — пора ли публиковать heartbeat сессии: не чаще чем раз в
// executionSessionHeartbeatEvery (учёт под замком менеджера).
func (m *executionSessionManager) heartbeatDue(key executionSessionKey, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[key]
	if !ok {
		return false
	}
	if !sess.LastHeartbeat.IsZero() && now.Sub(sess.LastHeartbeat) < executionSessionHeartbeatEvery {
		return false
	}
	sess.LastHeartbeat = now
	return true
}

func (m *executionSessionManager) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}

// keys — снимок ключей реестра (для sweeper'а без удержания замка).
func (m *executionSessionManager) keys() []executionSessionKey {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]executionSessionKey, 0, len(m.sessions))
	for key := range m.sessions {
		out = append(out, key)
	}
	return out
}

// markDisconnected переводит сессию в disconnected (§10.1) — разово, при
// переходе connected → disconnected; возвращает сессию, если переход был.
func (m *executionSessionManager) markDisconnected(key executionSessionKey, now time.Time) *executionSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[key]
	if !ok || sess.disconnected {
		return nil
	}
	sess.disconnected = true
	sess.disconnectedAt = now
	sess.reconnectTries = 0
	return sess
}

// reconnectSlot — глобальное ограничение частоты попыток восстановления
// (§10.1 «ограничение частоты попыток»): между попытками любых сессий — не
// чаще minInterval.
func (m *executionSessionManager) reconnectSlot(now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	minInterval := m.reconnect.minInterval
	if minInterval <= 0 {
		minInterval = executionReconnectMinIntervalDefault
	}
	if !m.lastReconnect.IsZero() && now.Sub(m.lastReconnect) < minInterval {
		return false
	}
	m.lastReconnect = now
	return true
}

// noteReconnectTries фиксирует результат попытки восстановления на сессии.
func (m *executionSessionManager) noteReconnectTries(key executionSessionKey, tries int, lastAttempt time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess, ok := m.sessions[key]; ok {
		sess.reconnectTries = tries
		sess.lastAttemptAt = lastAttempt
	}
}

// adoptAdapter подменяет адаптер восстановленной сессии (§10.1) и возвращает
// её в connected-состояние.
func (m *executionSessionManager) adoptAdapter(key executionSessionKey, adapter execadapter.Adapter, now time.Time) *executionSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[key]
	if !ok {
		return nil
	}
	if sess.Adapter != nil && sess.Adapter != adapter {
		// Старый адаптер вычищает вызывающий (у него есть контекст).
	}
	sess.Adapter = adapter
	sess.disconnected = false
	sess.reconnectTries = 0
	sess.LastActive = now
	return sess
}

// executionSessionRef — корреляция сессии для событий потока (§4.2).
func executionSessionRef(sess *executionSession) execstream.SessionContext {
	return execstream.SessionContext{
		SessionID:   sess.ID,
		TargetID:    sess.TargetID,
		WorkspaceID: sess.WorkspaceID,
		MandateID:   sess.MandateID,
		Adapter:     execstream.AdapterSSH,
		Actor:       execstream.Actor{Type: "system", ID: "session_manager"},
	}
}

// emitExecutionSessionClosed фиксирует разрыв сессии (§4.4): явное закрытие —
// session.closed, принудительный разрыв (мандат отозван/истёк/приостановлен) —
// session.disconnected.
func emitExecutionSessionClosed(ctx context.Context, sess *executionSession, reason string) {
	if sess == nil {
		return
	}
	eventType := execstream.TypeSessionClosed
	if strings.HasPrefix(reason, "mandate_") {
		eventType = execstream.TypeSessionDisconnected
	}
	emitExecutionEvent(ctx, nil, execstream.SessionEvent(eventType, time.Now().UTC(),
		executionSessionRef(sess), map[string]any{"reason": reason}))
}

// ---------------------------------------------------------------------------
// Reconnection и TTL сессий (docs/uee-execution-control-fixes.md §10)
// ---------------------------------------------------------------------------

// Настройки жизненного цикла сессий — env с дефолтами (по образцу retention:
// опечатка в env не валит процесс, значение всегда есть):
//
//   - KERNEL_EXEC_SESSION_IDLE_TIMEOUT (30m) — idle timeout; активность
//     (операции, чанки вывода) продлевает сессию;
//   - KERNEL_EXEC_SESSION_MAX_TTL (8h) — максимальный TTL, НЕ продлевается;
//   - KERNEL_EXEC_SESSION_SWEEP_INTERVAL (1m) — период фоновой проверки;
//   - KERNEL_EXEC_SESSION_CLOSE_ON_RUN_END (keep|close, дефолт keep) —
//     закрытие при завершении Run согласно политике;
//   - KERNEL_EXEC_SESSION_RECONNECT_MAX_ATTEMPTS (8) — попыток восстановления
//     до честного session.failed;
//   - KERNEL_EXEC_SESSION_RECONNECT_BASE (1s) / KERNEL_EXEC_SESSION_RECONNECT_MAX
//     (1m) — экспоненциальный backoff (с джиттером);
//   - KERNEL_EXEC_SESSION_RECONNECT_MIN_INTERVAL (500ms) — глобальное
//     ограничение частоты попыток всех сессий.
//
// TTL сессии не продлевает срок действия Mandate (§10.2): мандат
// перепроверяется и при восстановлении, и на каждом проходе sweeper'а.
const (
	executionSessionIdleTimeoutDefault   = 30 * time.Minute
	executionSessionMaxTTLDefault        = 8 * time.Hour
	executionSessionSweepEveryDefault    = time.Minute
	executionReconnectMaxAttemptsDefault = 8
	executionReconnectBaseDefault        = time.Second
	executionReconnectMaxDelayDefault    = time.Minute
	executionReconnectMinIntervalDefault = 500 * time.Millisecond
)

// executionSessionTTLConfig — TTL сессий (§10.2).
type executionSessionTTLConfig struct {
	idleTimeout   time.Duration
	maxTTL        time.Duration
	sweepEvery    time.Duration
	closeOnRunEnd bool
}

// executionReconnectPolicy — управляемое восстановление (§10.1).
type executionReconnectPolicy struct {
	maxAttempts int
	baseDelay   time.Duration
	maxDelay    time.Duration
	minInterval time.Duration
}

// executionEnvDuration читает длительность из env с дефолтом.
func executionEnvDuration(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func executionEnvInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func executionSessionTTLFromEnv() executionSessionTTLConfig {
	return executionSessionTTLConfig{
		idleTimeout:   executionEnvDuration("KERNEL_EXEC_SESSION_IDLE_TIMEOUT", executionSessionIdleTimeoutDefault),
		maxTTL:        executionEnvDuration("KERNEL_EXEC_SESSION_MAX_TTL", executionSessionMaxTTLDefault),
		sweepEvery:    executionEnvDuration("KERNEL_EXEC_SESSION_SWEEP_INTERVAL", executionSessionSweepEveryDefault),
		closeOnRunEnd: strings.EqualFold(strings.TrimSpace(os.Getenv("KERNEL_EXEC_SESSION_CLOSE_ON_RUN_END")), "close"),
	}
}

func executionReconnectPolicyFromEnv() executionReconnectPolicy {
	return executionReconnectPolicy{
		maxAttempts: executionEnvInt("KERNEL_EXEC_SESSION_RECONNECT_MAX_ATTEMPTS", executionReconnectMaxAttemptsDefault),
		baseDelay:   executionEnvDuration("KERNEL_EXEC_SESSION_RECONNECT_BASE", executionReconnectBaseDefault),
		maxDelay:    executionEnvDuration("KERNEL_EXEC_SESSION_RECONNECT_MAX", executionReconnectMaxDelayDefault),
		minInterval: executionEnvDuration("KERNEL_EXEC_SESSION_RECONNECT_MIN_INTERVAL", executionReconnectMinIntervalDefault),
	}
}

// executionReconnectBackoff — exponential backoff + jitter (§10.1):
// base * 2^(attempt-1), усечённый потолком; jitter-функция инжектируется
// (в тестах — детерминированная).
func executionReconnectBackoff(attempt int, policy executionReconnectPolicy, jitter func(time.Duration) time.Duration) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := policy.baseDelay
	for i := 1; i < attempt && delay < policy.maxDelay; i++ {
		delay *= 2
	}
	if delay > policy.maxDelay {
		delay = policy.maxDelay
	}
	if jitter != nil {
		delay = jitter(delay)
	}
	if delay < 0 {
		delay = 0
	}
	return delay
}

// executionReconnectJitter — ±50% джиттера: переподключения разных сессий и
// клиентов не синхронизируются штормом.
func executionReconnectJitter(delay time.Duration) time.Duration {
	if delay <= 0 {
		return 0
	}
	half := delay / 2
	return delay - half + time.Duration(rand.Int63n(int64(half)+1))
}

// executionRunStatusTerminal — терминальный статус Run (§10.2 политика
// закрытия сессий при завершении Run).
func executionRunStatusTerminal(status string) bool {
	switch status {
	case "completed", "failed", "cancelled":
		return true
	default:
		return false
	}
}

// noteSessionFailure — реакция на сбой операции (§10.1): транспортный разрыв
// переводит сессию в disconnected (событие session.disconnected), фоновое
// восстановление поднимет соединение позже. КОМАНДЫ НЕ ПОВТОРЯЮТСЯ: могли
// быть выполнены до разрыва (§10.1) — повтор допустим только явный.
func (x *executionRemote) noteSessionFailure(ctx context.Context, key executionSessionKey, err error) {
	if !execadapter.IsTransportFailure(err) {
		return
	}
	sess := x.sessions.markDisconnected(key, x.now())
	if sess == nil {
		return
	}
	emitExecutionEvent(ctx, nil, execstream.SessionEvent(execstream.TypeSessionDisconnected, x.now(),
		executionSessionRef(sess), map[string]any{
			"reason": "transport_failure", "error": execstream.RedactError(err),
		}))
}

// reconnectSession — один управляемый проход восстановления (§10.1):
// контроль доступности Target, ПОВТОРНАЯ проверка Mandate, восстановление
// только допустимых сессий. События: session.connecting (переход в
// reconnecting) → session.connected | session.failed (результат
// фиксируется). Никакие команды не переигрываются.
func (x *executionRemote) reconnectSession(ctx context.Context, key executionSessionKey) {
	sess := x.sessions.get(key)
	if sess == nil || !sess.disconnected {
		return
	}
	now := x.now()
	if !x.sessions.reconnectSlot(now) {
		return // ограничение частоты попыток — пробуем на следующем проходе
	}
	attempt := sess.reconnectTries + 1
	x.sessions.noteReconnectTries(key, attempt, now)
	ref := executionSessionRef(sess)

	// ПОВТОРНАЯ проверка Mandate (§10.1): сессия восстанавливается только
	// при живом мандате; отозванный закрывает сессию без попыток.
	if err := x.sessionMandateAlive(ctx, key.mandateID); err != nil {
		x.closeSessionReason(ctx, key, "mandate_inactive", "system")
		return
	}
	// Контроль доступности Target (§10.1): выключенная среда — не цель
	// восстановления; временная недоступность реестра — повод повторить.
	target, err := x.store.GetExecutionTarget(ctx, key.targetID)
	if err == nil && !target.Enabled {
		emitExecutionEvent(ctx, nil, execstream.SessionEvent(execstream.TypeSessionFailed, x.now(), ref,
			map[string]any{"reason": "target_unavailable", "attempt": attempt}))
		x.closeSessionReason(ctx, key, "target_unavailable", "system")
		return
	}

	// Переход disconnected → reconnecting (§10.1 «корректное отображение»).
	emitExecutionEvent(ctx, nil, execstream.SessionEvent(execstream.TypeSessionConnecting, x.now(), ref,
		map[string]any{"state": "reconnecting", "attempt": attempt}))

	ws, err := x.store.GetExecutionWorkspace(ctx, sess.WorkspaceID)
	if err != nil {
		x.reconnectFailed(ctx, key, sess, attempt, fmt.Errorf("workspace lookup: %w", err))
		return
	}
	settings, err := sshTargetSettingsFrom(ws)
	if err != nil {
		x.reconnectFailed(ctx, key, sess, attempt, err)
		return
	}
	adapter := x.newAdapter(x.sshConfig(ws, settings))
	if err := adapter.Connect(ctx); err != nil {
		_ = adapter.Disconnect(ctx)
		x.reconnectFailed(ctx, key, sess, attempt, err)
		return
	}
	old := sess.Adapter
	if adopted := x.sessions.adoptAdapter(key, adapter, x.now()); adopted != nil {
		if old != nil && old != adapter {
			_ = old.Disconnect(ctx)
		}
		// Результат восстановления зафиксирован (§10.1): событие + аудит.
		emitExecutionEvent(ctx, nil, execstream.SessionEvent(execstream.TypeSessionConnected, x.now(),
			executionSessionRef(adopted), map[string]any{"reconnected": true, "attempt": attempt}))
		x.audit(ctx, "system", "execution.session.reconnected", "session", adopted.ID, map[string]any{
			"target_id": adopted.TargetID, "mandate_id": adopted.MandateID, "attempt": attempt,
		})
	}
}

// reconnectFailed — результат неудачной попытки (§10.1 «фиксация результата
// восстановления»): попытка исчерпана — сессия закрывается с session.failed.
func (x *executionRemote) reconnectFailed(ctx context.Context, key executionSessionKey, sess *executionSession, attempt int, err error) {
	if attempt < x.sessions.reconnect.maxAttempts {
		slog.Default().Warn("execution session reconnect attempt failed",
			"session", sess.ID, "attempt", attempt, "error", execstream.RedactError(err))
		return
	}
	emitExecutionEvent(ctx, nil, execstream.SessionEvent(execstream.TypeSessionFailed, x.now(),
		executionSessionRef(sess), map[string]any{
			"reason": "reconnect_exhausted", "attempt": attempt, "error": execstream.RedactError(err),
		}))
	x.closeSessionReason(ctx, key, "reconnect_exhausted", "system")
}

// closeSessionReason — закрытие сессии с событием и аудитом (§10.2 «аудит
// открытия и закрытия»).
func (x *executionRemote) closeSessionReason(ctx context.Context, key executionSessionKey, reason, actor string) {
	sess := x.sessions.closeKey(ctx, key)
	if sess == nil {
		return
	}
	emitExecutionSessionClosed(ctx, sess, reason)
	x.audit(ctx, actor, "execution.session.closed", "session", sess.ID, map[string]any{
		"target_id": sess.TargetID, "mandate_id": sess.MandateID, "reason": reason,
	})
}

// sweepSessions — один проход фонового управления сессиями (§10.1, §10.2):
//   - закрытие при отзыве/истечении Mandate;
//   - закрытие при завершении Run согласно политике;
//   - максимальный TTL (не продлевается) и idle timeout (продлевается
//     активностью);
//   - управляемое восстановление disconnected-сессий (backoff + повторная
//     проверка Mandate + контроль доступности Target).
func (x *executionRemote) sweepSessions(ctx context.Context) {
	ttl := x.sessions.ttl
	for _, key := range x.sessions.keys() {
		sess := x.sessions.get(key)
		if sess == nil {
			continue
		}
		if err := x.sessionMandateAlive(ctx, key.mandateID); err != nil {
			x.closeSessionReason(ctx, key, "mandate_inactive", "system")
			continue
		}
		if ttl.closeOnRunEnd && sess.RunID != "" && x.runFinished(ctx, sess.RunID) {
			x.closeSessionReason(ctx, key, "run_finished", "system")
			continue
		}
		now := x.now()
		if ttl.maxTTL > 0 && now.Sub(sess.OpenedAt) > ttl.maxTTL {
			// Максимальный TTL (§10.2) не продлевается активностью.
			x.closeSessionReason(ctx, key, "session_max_ttl", "system")
			continue
		}
		if ttl.idleTimeout > 0 && now.Sub(sess.LastActive) > ttl.idleTimeout {
			// Idle timeout (§10.2): продление — только активностью.
			x.closeSessionReason(ctx, key, "session_idle_timeout", "system")
			continue
		}
		if sess.disconnected {
			x.reconnectSession(ctx, key)
		}
	}
}

// runFinished — завершён ли Run (§10.2 политика close-on-run-end): неизвестное
// состояние честно трактуется как «не завершён» (не убиваем живые сессии).
func (x *executionRemote) runFinished(ctx context.Context, runID string) bool {
	run, err := x.store.GetRun(ctx, runID)
	if err != nil {
		return false
	}
	return executionRunStatusTerminal(run.Status)
}

// startSessionMaintenance — фоновый sweeper сессий (§10.1, §10.2): один
// процессный цикл на шлюз; период — KERNEL_EXEC_SESSION_SWEEP_INTERVAL.
func (x *executionRemote) startSessionMaintenance() {
	x.sessionMaintenance.Do(func() {
		every := x.sessions.ttl.sweepEvery
		if every <= 0 {
			every = executionSessionSweepEveryDefault
		}
		go func() {
			ticker := time.NewTicker(every)
			defer ticker.Stop()
			for range ticker.C {
				x.sweepSessions(context.Background())
			}
		}()
	})
}

// ---------------------------------------------------------------------------
// Туннели port forwarding (§5.2, §11.2)
// ---------------------------------------------------------------------------

// executionTunnel — локальный слушатель туннеля (§11.2): принимает
// соединения на 127.0.0.1 и проксирует каждое к RemoteHost:RemotePort через
// PortForwarder адаптера (одно соединение direct-tcpip на каждое локальное).
// Туннель привязан к сессии: execution.sessions.close и отзыв мандата
// закрывают слушатель и все net.Conn (§6.4 п.6); срок жизни — срок мандата.
// Локальная привязка — зона шлюза: адаптер (§4.5) открывает только
// соединение к удалённой стороне.
type executionTunnel struct {
	ID         string
	SessionKey executionSessionKey
	LocalAddr  string
	RemoteHost string
	RemotePort int
	Purpose    string
	OpenedAt   time.Time
	// factCtx — корреляция для фактов network.* (§6.5): события туннеля
	// несут ту же операцию/мандат, что открытие.
	factCtx execstream.FactContext

	mu       sync.Mutex
	listener net.Listener
	conns    map[net.Conn]struct{}
	closed   bool
	cancel   context.CancelFunc
	log      *slog.Logger
}

// serve — приём локальных соединений до закрытия слушателя.
func (t *executionTunnel) serve(ctx context.Context, dial func(context.Context) (net.Conn, error)) {
	for {
		conn, err := t.listener.Accept()
		if err != nil {
			return // слушатель закрыт — туннель завершён
		}
		go t.handleConn(ctx, conn, dial)
	}
}

// handleConn — одно локальное соединение: dial туннеля к удалённому сервису
// и двунаправленное копирование. Ошибка dialа закрывает только это
// соединение; сам туннель продолжает жить (§8.4: потеря связи не означает
// завершённой операции). Каждое соединение — сетевой факт (§6.5).
func (t *executionTunnel) handleConn(ctx context.Context, local net.Conn, dial func(context.Context) (net.Conn, error)) {
	remote, err := dial(ctx)
	if err != nil {
		t.log.Warn("execution: port forward dial failed", "tunnel", t.ID,
			"remote", net.JoinHostPort(t.RemoteHost, strconv.Itoa(t.RemotePort)), "error", err)
		emitExecutionEvent(ctx, nil, execstream.NetworkFailed(time.Now().UTC(), t.factCtx, execstream.NetworkFact{
			Direction: execstream.DirectionOutbound, Host: t.RemoteHost, Port: t.RemotePort,
			Protocol: "tcp", Initiator: t.ID, Result: "failed",
			RemoteAddr: net.JoinHostPort(t.RemoteHost, strconv.Itoa(t.RemotePort)),
			Reason:     execstream.RedactError(err),
		}))
		local.Close()
		return
	}
	emitExecutionEvent(ctx, nil, execstream.NetworkConnected(time.Now().UTC(), t.factCtx, execstream.NetworkFact{
		Direction: execstream.DirectionOutbound, Host: t.RemoteHost, Port: t.RemotePort,
		Protocol: "tcp", Initiator: t.ID, Decision: "allowed", Result: "connected",
		LocalAddr: t.LocalAddr, RemoteAddr: net.JoinHostPort(t.RemoteHost, strconv.Itoa(t.RemotePort)),
	}))
	if !t.track(local) || !t.track(remote) {
		local.Close()
		remote.Close()
		return
	}
	proxy := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		t.untrack(dst)
		dst.Close()
	}
	go proxy(remote, local)
	proxy(local, remote)
}

// track регистрирует net.Conn туннеля; false — туннель уже закрыт.
func (t *executionTunnel) track(conn net.Conn) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	t.conns[conn] = struct{}{}
	return true
}

func (t *executionTunnel) untrack(conn net.Conn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.conns, conn)
}

// close — идемпотентное закрытие туннеля: слушатель и все net.Conn (§11.2).
// Закрытие — сетевой факт network.forward_closed (§6.5), один на туннель.
func (t *executionTunnel) close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	listener := t.listener
	conns := make([]net.Conn, 0, len(t.conns))
	for conn := range t.conns {
		conns = append(conns, conn)
	}
	t.conns = nil
	cancel := t.cancel
	t.mu.Unlock()
	emitExecutionEvent(context.Background(), nil, execstream.NetworkTunnelClosed(time.Now().UTC(), t.factCtx, execstream.NetworkFact{
		Direction: execstream.DirectionOutbound, Host: t.RemoteHost, Port: t.RemotePort,
		Protocol: "tcp", Initiator: t.ID, Result: "closed",
		TunnelID:  t.ID,
		LocalAddr: t.LocalAddr, RemoteAddr: net.JoinHostPort(t.RemoteHost, strconv.Itoa(t.RemotePort)),
		Purpose: t.Purpose,
	}))
	if cancel != nil {
		cancel()
	}
	if listener != nil {
		listener.Close()
	}
	for _, conn := range conns {
		conn.Close()
	}
}

// ---------------------------------------------------------------------------
// Настройки SSH-среды (Settings рабочей области, §4.3)
// ---------------------------------------------------------------------------

// sshTargetSettings — параметры подключения к SSH-среде. Живут в JSON
// Settings рабочей области (execution_workspace.settings); секретов здесь нет
// — только ссылка credential_ref на секрет (§9.1). Значения не логируются и
// не возвращаются агенту.
type sshTargetSettings struct {
	Host               string
	Port               int
	User               string
	CredentialRef      string
	HostKeyFingerprint string
	AllowedHostKeys    []string
}

// sshTargetSettingsFrom разбирает настройки SSH из Settings рабочей области.
// Ошибки называют только ключи, никогда — значения (§9.1).
func sshTargetSettingsFrom(w workspace.ExecutionWorkspace) (sshTargetSettings, error) {
	var out sshTargetSettings
	settings := w.Settings
	str := func(key string) string {
		value, _ := settings[key].(string)
		return strings.TrimSpace(value)
	}
	out.Host = str("host")
	out.User = str("user")
	out.CredentialRef = str("credential_ref")
	out.HostKeyFingerprint = str("host_key_fingerprint")
	if out.Host == "" {
		return out, errors.New(`ssh workspace settings: key "host" is required`)
	}
	if strings.ContainsAny(out.Host, "/ \t") || strings.ContainsRune(out.Host, 0) {
		return out, errors.New(`ssh workspace settings: key "host" is not a valid host name`)
	}
	if out.CredentialRef == "" {
		return out, errors.New(`ssh workspace settings: key "credential_ref" is required`)
	}
	if out.HostKeyFingerprint == "" {
		// §15.1 «подмена SSH-сервера»: без пиннинга подключение не открывается.
		return out, errors.New(`ssh workspace settings: key "host_key_fingerprint" is required`)
	}
	switch port := settings["port"].(type) {
	case nil:
		out.Port = 22
	case float64:
		out.Port = int(port)
	case int:
		out.Port = port
	default:
		return out, errors.New(`ssh workspace settings: key "port" must be a number`)
	}
	if out.Port < 1 || out.Port > 65535 {
		return out, errors.New(`ssh workspace settings: key "port" must be between 1 and 65535`)
	}
	for _, key := range executionStringList(settings["allowed_host_keys"]) {
		out.AllowedHostKeys = append(out.AllowedHostKeys, key)
	}
	return out, nil
}

// executionStringList — список строк из JSON-значения карты лимитов/настроек.
func executionStringList(value any) []string {
	switch list := value.(type) {
	case []string:
		return append([]string(nil), list...)
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				out = append(out, strings.TrimSpace(text))
			}
		}
		return out
	default:
		return nil
	}
}

// ---------------------------------------------------------------------------
// Credential Broker поверх workspace.Secret (§9.2)
// ---------------------------------------------------------------------------

// workspaceCredentialSource — источник учётных данных подключения поверх
// защищённого хранилища секретов (workspace/secrets.go, AES-256-GCM). Ссылка
// credential_ref — имя секрета (или secret://имя); значение секрета — либо
// JSON-документ учётных данных, либо простое значение «ключ или пароль»
// (как предлагает форма Credential Broker — см. parseExecutionCredential):
//
//	{"user":"deploy","private_key":"...","passphrase":"...","password":"...",
//	 "host_key_fingerprint":"SHA256:..."}
//
// Секретные поля предназначены только адаптеру подключения: источник
// возвращает транзитное значение, которое адаптер обнуляет после Connect
// (§9.1). Ошибки называют только ссылку — никакие значения в них не попадают.
type workspaceCredentialSource struct {
	store     executionSecretStore
	masterKey func() []byte
}

var _ execadapter.CredentialSource = (*workspaceCredentialSource)(nil)

// Resolve реализует execadapter.CredentialSource.
func (s *workspaceCredentialSource) Resolve(ctx context.Context, ref string) (execadapter.Credential, error) {
	name, subKey, err := executionCredentialRef(ref)
	if err != nil {
		return execadapter.Credential{}, err
	}
	if subKey != "" {
		// Секрет обязан быть полным документом учётных данных: частичный
		// резолв ключа не определён и намеренно не поддержан.
		return execadapter.Credential{}, fmt.Errorf("credential reference %q: sub-keys are not supported", ref)
	}
	if s == nil || s.store == nil {
		return execadapter.Credential{}, errors.New("credential storage is not available")
	}
	secret, err := s.store.GetSecretByName(ctx, name)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			return execadapter.Credential{}, fmt.Errorf("credential secret %q is not configured", name)
		}
		return execadapter.Credential{}, fmt.Errorf("credential secret %q cannot be read", name)
	}
	if secret.Provider == "env" {
		return execadapter.Credential{}, fmt.Errorf("credential secret %q: env secrets are not supported for SSH credentials", name)
	}
	ciphertext, nonce, err := s.store.GetSecretValue(ctx, secret.ID)
	if err != nil {
		return execadapter.Credential{}, fmt.Errorf("credential secret %q has no stored value", name)
	}
	var masterKey []byte
	if s.masterKey != nil {
		masterKey = s.masterKey()
	}
	if masterKey == nil {
		return execadapter.Credential{}, errors.New("KERNEL_SECRET_MASTER_KEY is not configured: SSH credentials cannot be decrypted")
	}
	plaintext, err := workspace.OpenSecret(masterKey, ciphertext, nonce)
	if err != nil {
		return execadapter.Credential{}, fmt.Errorf("credential secret %q cannot be decrypted", name)
	}
	defer zeroSecretBytes(plaintext)
	return parseExecutionCredential(plaintext)
}

// executionCredentialRef — ссылка на секрет: "secret://имя[#ключ]" или просто
// имя секрета.
func executionCredentialRef(ref string) (name, subKey string, err error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", "", errors.New("credential reference is empty")
	}
	if secretRef, ok := workspace.ParseSecretReference(ref); ok {
		return secretRef.Name, secretRef.Key, nil
	}
	if strings.ContainsAny(ref, "/#") {
		return "", "", fmt.Errorf("credential reference %q is not a valid secret reference", ref)
	}
	return ref, "", nil
}

// parseExecutionCredential разбирает значение секрета учётных данных (§9.2).
// Две совместимые формы:
//   - JSON-документ {"user","private_key","passphrase","password",
//     "host_key_fingerprint"} — полная форма;
//   - простое значение — «ключ или пароль», как прямо говорит форма
//     Credential Broker: PEM/OpenSSH-ключ целиком → private_key, иначе →
//     password; пользователь берётся из настроек подключения области.
//
// Значение, похожее на оборванный JSON-документ (начинается с «{», но не
// разбирается), — ошибка: это почти наверняка опечатка в документе.
// Сообщения об ошибках не содержат ни значений, ни фрагментов документа (§9.1).
func parseExecutionCredential(plain []byte) (execadapter.Credential, error) {
	text := strings.TrimSpace(string(plain))
	if text == "" {
		return execadapter.Credential{}, errors.New("credential secret is empty")
	}
	// JSON-строка с простым значением — раскрывается и обрабатывается как
	// простое значение (без кавычек в пароле/ключе).
	if strings.HasPrefix(text, "\"") {
		var unquoted string
		if err := json.Unmarshal([]byte(text), &unquoted); err == nil {
			text = strings.TrimSpace(unquoted)
		}
	}
	var doc struct {
		User               string `json:"user"`
		PrivateKey         string `json:"private_key"`
		Passphrase         string `json:"passphrase"`
		Password           string `json:"password"`
		HostKeyFingerprint string `json:"host_key_fingerprint"`
	}
	if strings.HasPrefix(text, "{") {
		if err := json.Unmarshal([]byte(text), &doc); err != nil {
			return execadapter.Credential{}, errors.New("credential secret is not a valid credential document")
		}
		if doc.PrivateKey == "" && doc.Password == "" {
			return execadapter.Credential{}, errors.New("credential document must contain private_key or password")
		}
		cred := execadapter.Credential{
			User:               doc.User,
			HostKeyFingerprint: strings.TrimSpace(doc.HostKeyFingerprint),
		}
		if doc.PrivateKey != "" {
			cred.PrivateKey = []byte(doc.PrivateKey)
		}
		if doc.Passphrase != "" {
			cred.Passphrase = []byte(doc.Passphrase)
		}
		if doc.Password != "" {
			cred.Password = []byte(doc.Password)
		}
		return cred, nil
	}
	// Простое значение: ключ (PEM/OpenSSH) — private_key, иначе — password.
	if strings.Contains(text, "-----BEGIN") && strings.Contains(text, "PRIVATE KEY-----") {
		return execadapter.Credential{PrivateKey: []byte(text)}, nil
	}
	return execadapter.Credential{Password: []byte(text)}, nil
}

func zeroSecretBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// ---------------------------------------------------------------------------
// Шлюз RemoteExecutor
// ---------------------------------------------------------------------------

// executionConsoleTap — поверхность in-memory реестра консоли (agent.Console)
// для живого вывода долгих операций (§8.4): чанки стрима пишутся в тот же
// процессный реестр, что и вывод run_command, и читаются существующим
// GET /v1/agent/console/{operation_id}/stream (consoleapi.go). Ключ — пара
// (project, operation_id) вызова; без operation_id live-стрим невозможен и
// чанки копятся только в ответе инструмента. nil → вывод без подмешивания
// (по ТЗ — «при наличии agent.Console»).
type executionConsoleTap interface {
	Write(project, operationID, stream string, chunk []byte)
	Done(project, operationID string, exitCode int)
}

// executionAgentConsole — процессный реестр консоли: production подключает
// activities.Console (main), тесты — agent.NewConsole().
var executionAgentConsole executionConsoleTap

// executionRemote — gateway-реализация agent.RemoteExecutor: маршрутизация
// по типу среды, единый контур полномочий и Session Manager.
type executionRemote struct {
	store executionRemoteStore
	// local — мост локального исполнения узла (workstation/native).
	local agent.LocalExecutor
	// creds — источник учётных данных для адаптеров (Credential Broker §9.2).
	creds execadapter.CredentialSource
	// newAdapter — фабрика адаптеров (в тестах — моки поверх execadapter.Adapter).
	newAdapter func(execadapter.SSHConfig) execadapter.Adapter
	sessions   *executionSessionManager
	// console — живой вывод долгих операций (§8.4); nil — без стриминга.
	console   executionConsoleTap
	projectID string
	// sessionMaintenance — фоновый sweeper TTL/reconnect сессий (§10): один
	// цикл на шлюз, стартует при первой сессии.
	sessionMaintenance sync.Once
	now                func() time.Time
	log                *slog.Logger
}

// executionRemoteDeps — зависимости шлюза (production собирает
// buildExecutionTools, тесты подменяют мосты моками).
type executionRemoteDeps struct {
	store      executionRemoteStore
	local      agent.LocalExecutor
	creds      execadapter.CredentialSource
	newAdapter func(execadapter.SSHConfig) execadapter.Adapter
	sessions   *executionSessionManager
	console    executionConsoleTap
	projectID  string
	log        *slog.Logger
}

func newExecutionRemote(deps executionRemoteDeps) *executionRemote {
	newAdapter := deps.newAdapter
	if newAdapter == nil {
		newAdapter = func(cfg execadapter.SSHConfig) execadapter.Adapter { return execadapter.NewSSHAdapter(cfg) }
	}
	sessions := deps.sessions
	if sessions == nil {
		sessions = executionSessionRegistry
	}
	log := deps.log
	if log == nil {
		log = slog.Default()
	}
	console := deps.console
	if console == nil {
		console = executionAgentConsole
	}
	return &executionRemote{
		store:      deps.store,
		local:      deps.local,
		creds:      deps.creds,
		newAdapter: newAdapter,
		sessions:   sessions,
		console:    console,
		projectID:  deps.projectID,
		now:        func() time.Time { return time.Now().UTC() },
		log:        log,
	}
}

var _ agent.RemoteExecutor = (*executionRemote)(nil)

// RunRemoteTool — единая точка инструментов execution.* (§5.2/§14.4):
// валидация формы, авторизация операции, маршрутизация по типу среды.
func (x *executionRemote) RunRemoteTool(ctx context.Context, call agent.RemoteToolCall) (string, error) {
	if x.store == nil {
		return "", errors.New("execution registry is not available")
	}
	form, err := agent.ParseExecutionToolCall(call.ToolName, call.Arguments)
	if err != nil {
		return "", err
	}
	// Явная привязка из аргументов — истина для маршрутизации (§5.3, §20.9).
	if call.TargetID == "" {
		call.TargetID = form.TargetID
	}
	if call.WorkspaceID == "" {
		call.WorkspaceID = form.WorkspaceID
	}
	switch call.ToolName {
	case agent.ExecutionToolTargetsList:
		return x.targetsList(ctx, call)
	case agent.ExecutionToolTargetsInspect, agent.ExecutionToolTargetsCaps:
		return x.targetCard(ctx, call, form)
	case agent.ExecutionToolWorkspacesList:
		return x.workspacesList(ctx, call, form)
	case agent.ExecutionToolWorkspacesInspect:
		return x.workspaceInspect(ctx, call, form)
	case agent.ExecutionToolMandateRequest:
		return x.mandateRequest(ctx, call, form)
	case agent.ExecutionToolSessionsOpen:
		return x.sessionOpen(ctx, call, form)
	case agent.ExecutionToolSessionsClose:
		return x.sessionClose(ctx, call, form)
	default:
		return x.runOperation(ctx, call, form)
	}
}

// --- реестр сред (доступность ≠ доступ, §3.1) ---

func (x *executionRemote) targetsList(ctx context.Context, call agent.RemoteToolCall) (string, error) {
	// Владелец в двух формах записи (id ↔ login): машина, зарегистрированная
	// под статическим subject, видна и агенту пользователя с тем же login.
	seen := map[string]bool{}
	out := make([]map[string]any, 0, 8)
	for _, owner := range executionOwnerAliases(ctx, ownerResolverOf(x.store), call.UserID) {
		targets, err := x.store.ListExecutionTargets(ctx, owner)
		if err != nil {
			return "", err
		}
		for _, target := range targets {
			if seen[target.ID] {
				continue
			}
			seen[target.ID] = true
			card := x.executionTargetCard(ctx, target)
			// §9.1: настройки подключения агенту не отдаются — только факт их
			// наличия, чтобы ненастроенная ssh-среда не выглядела готовой.
			if isSSHTarget(target) {
				card["connection_configured"] = x.hasSSHSettings(ctx, target.ID)
			}
			out = append(out, card)
		}
	}
	return executionJSON(out)
}

func (x *executionRemote) targetCard(ctx context.Context, call agent.RemoteToolCall, form agent.ExecutionCall) (string, error) {
	target, err := x.resolveTarget(ctx, call.UserID, form.TargetID)
	if err != nil {
		return "", err
	}
	if call.ToolName == agent.ExecutionToolTargetsInspect {
		card := x.executionTargetCard(ctx, target)
		workspaces, err := x.store.ListExecutionWorkspaces(ctx, target.ID)
		if err == nil {
			card["workspaces_count"] = len(workspaces)
		}
		// Настройки подключения и секреты агенту не отдаются (§9.1) — только
		// факт их наличия для ssh-сред.
		if isSSHTarget(target) {
			card["connection_configured"] = x.hasSSHSettings(ctx, target.ID)
			card["shell_semantics"] = execadapter.ShellSemanticsPOSIX
		}
		if execWindowsIsTarget(target) {
			// §4.4: единый контракт не притворяется, что оболочки идентичны.
			info := x.execWindowsInspectEnvironment(ctx, target)
			card["os"] = info.OS
			card["shell_semantics"] = info.ShellSemantics
		}
		return executionJSON(card)
	}
	// get_capabilities (§4.6): список отражает и среду, и мандат — pty
	// показывается только когда среда И мандат реально это позволяют (§4.3).
	var mandate *workspace.Mandate
	if form.TargetHandle != "" {
		checked, err := agent.CheckExecutionHandle(ctx, x.store, form.TargetHandle, agent.ExecutionHandleCheck{
			UserID: call.UserID, RunID: call.RunID,
			TargetID: form.TargetID, WorkspaceID: form.WorkspaceID, Now: x.now(),
		})
		if err != nil {
			return "", err
		}
		mandate = &checked
	}
	caps := x.targetCapabilities(ctx, target)
	caps, ptyGranted := execPTYFilter(caps, mandate)
	response := map[string]any{"target_id": target.ID, "capabilities": caps}
	switch {
	case isSSHTarget(target):
		response["shell_semantics"] = execadapter.ShellSemanticsPOSIX
		if !ptyGranted {
			response["pty_requires"] = agent.ExecutionOpExecPTY
		}
	case execWindowsIsTarget(target):
		info := x.execWindowsInspectEnvironment(ctx, target)
		response["os"] = info.OS
		response["shell_semantics"] = info.ShellSemantics
	}
	return executionJSON(response)
}

// execPTYFilter — capability-флаг PTY (§4.3, §4.6): возможность «pty» заявлена
// только когда мандат прямо разрешает shell.exec.pty; без мандата или без
// разрешения она убирается из списка (агент не должен предполагать PTY).
func execPTYFilter(caps []string, mandate *workspace.Mandate) ([]string, bool) {
	granted := mandate != nil && execPTYMandateGranted(*mandate)
	hasPTY := false
	for _, name := range caps {
		if name == execadapter.CapabilityPTY {
			hasPTY = true
			break
		}
	}
	if !hasPTY || granted {
		return caps, granted && hasPTY
	}
	filtered := make([]string, 0, len(caps))
	for _, name := range caps {
		if name != execadapter.CapabilityPTY {
			filtered = append(filtered, name)
		}
	}
	return filtered, false
}

func (x *executionRemote) workspacesList(ctx context.Context, call agent.RemoteToolCall, form agent.ExecutionCall) (string, error) {
	var workspaces []workspace.ExecutionWorkspace
	var err error
	if form.TargetID != "" {
		if _, err = x.resolveTarget(ctx, call.UserID, form.TargetID); err != nil {
			return "", err
		}
		workspaces, err = x.store.ListExecutionWorkspaces(ctx, form.TargetID)
	} else {
		// Владелец в обеих формах записи — как в targetsList.
		seen := map[string]bool{}
		for _, owner := range executionOwnerAliases(ctx, ownerResolverOf(x.store), call.UserID) {
			items, listErr := x.store.ListExecutionWorkspacesByOwner(ctx, owner)
			if listErr != nil {
				return "", listErr
			}
			for _, item := range items {
				if seen[item.ID] {
					continue
				}
				seen[item.ID] = true
				workspaces = append(workspaces, item)
			}
		}
	}
	if err != nil {
		return "", err
	}
	out := make([]map[string]any, 0, len(workspaces))
	for _, item := range workspaces {
		out = append(out, executionWorkspaceCard(item))
	}
	return executionJSON(out)
}

func (x *executionRemote) workspaceInspect(ctx context.Context, call agent.RemoteToolCall, form agent.ExecutionCall) (string, error) {
	ws, err := x.store.GetExecutionWorkspace(ctx, form.WorkspaceID)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			return "", fmt.Errorf("unknown execution workspace %q", form.WorkspaceID)
		}
		return "", err
	}
	if ws.OwnerID != "" && !executionOwnerMatches(ctx, ownerResolverOf(x.store), call.UserID, ws.OwnerID) {
		return "", errors.New("execution workspace belongs to another user")
	}
	return executionJSON(executionWorkspaceCard(ws))
}

func executionTargetCard(target workspace.ExecutionTarget) map[string]any {
	card := map[string]any{
		"id":            target.ID,
		"name":          target.Name,
		"type":          target.Type,
		"adapter":       target.Adapter,
		"trust_level":   target.TrustLevel,
		"enabled":       target.Enabled,
		"usable":        target.Usable(),
		"node_id":       target.NodeID,
		"capabilities":  target.Capabilities,
		"registered_at": target.RegisteredAt,
	}
	// Домашние пути машины (§3.2): агент раскрывает ~ по ним, а не выдумывает
	// $HOME. Пустые не отдаются — «машина ещё не сообщала».
	if target.HostUser != "" {
		card["host_user"] = target.HostUser
	}
	if target.HostHome != "" {
		card["host_home"] = target.HostHome
	}
	return card
}

// executionNodeLookup — опциональная поверхность чтения узла реестра:
// *workspace.Store её несёт, тестовые фейки — не обязательно.
type executionNodeLookup interface {
	GetExecutionNode(ctx context.Context, id string) (workspace.DesktopExecutionNode, error)
}

// executionTargetCard — карточка цели с состоянием доступности (§5.3
// universal-workstation-model): агент видит, какая машина сейчас на связи,
// ещё до вызова инструмента. availability — то же множество, что в реестре
// Desktop (online/unavailable/degraded/disabled/revoked, §15.4); для целей
// без узла (ssh/native) состояние выводится из enabled/revoked.
func (x *executionRemote) executionTargetCard(ctx context.Context, target workspace.ExecutionTarget) map[string]any {
	card := executionTargetCard(target)
	availability, reason := x.targetAvailability(ctx, target)
	card["availability"] = availability
	if reason != "" {
		card["availability_reason"] = reason
	}
	return card
}

// targetAvailability — производное состояние доступности цели. Причина
// недоступности сообщается только если известна (§7.2: не придумывать).
func (x *executionRemote) targetAvailability(ctx context.Context, target workspace.ExecutionTarget) (string, string) {
	if target.RevokedAt != nil {
		return desktopTargetStateRevoked, "registration_revoked"
	}
	if !target.Enabled {
		return desktopTargetStateDisabled, "disabled_by_user"
	}
	if target.Type != workspace.TargetTypeWorkstation {
		return desktopTargetStateOnline, ""
	}
	lookup, ok := x.store.(executionNodeLookup)
	if !ok || target.NodeID == "" {
		// Узел недоступен для чтения — честно «неизвестно», а не «онлайн».
		return desktopTargetStateUnavailable, "node_unknown"
	}
	node, err := lookup.GetExecutionNode(ctx, target.NodeID)
	if errors.Is(err, workspace.ErrNotFound) {
		return desktopTargetStateUnavailable, "node_not_registered"
	}
	if err != nil {
		return desktopTargetStateUnavailable, "node_lookup_failed"
	}
	if reason := executionNodeUnavailableReason(node, x.now()); reason != "" {
		return desktopTargetStateUnavailable, reason
	}
	if status := strings.TrimSpace(node.SecurityStatus); status != "" && status != "ok" {
		return desktopTargetStateDegraded, "security_status:" + status
	}
	return desktopTargetStateOnline, ""
}

func executionWorkspaceCard(w workspace.ExecutionWorkspace) map[string]any {
	// Settings/Access не отдаются агенту: там живут настройки подключения
	// (host/credential_ref) — §9.1.
	return map[string]any{
		"id":         w.ID,
		"target_id":  w.TargetID,
		"name":       w.Name,
		"kind":       w.Kind,
		"root_path":  w.RootPath,
		"project_id": w.ProjectID,
	}
}

func executionJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func (x *executionRemote) hasSSHSettings(ctx context.Context, targetID string) bool {
	workspaces, err := x.store.ListExecutionWorkspaces(ctx, targetID)
	if err != nil {
		return false
	}
	for _, ws := range workspaces {
		if _, err := sshTargetSettingsFrom(ws); err == nil {
			return true
		}
	}
	return false
}

// resolveSSHWorkspace — рабочая область ssh-среды для операции (§2.2):
// настройки подключения живут на рабочей области, поэтому exec/sessions.open
// без workspace_id получают единственную настроенную область автоматически.
// При нескольких нужен явный выбор, а ненастроенная среда получает внятную
// инструкцию пользователю вместо тупика «workspace_id is required».
// Явный workspace_id сохраняется как есть: область операции — это привязка
// мандата и корневой путь политики, а подключение наследуется отдельно
// (sshConnectionSettings).
func (x *executionRemote) resolveSSHWorkspace(ctx context.Context, target workspace.ExecutionTarget, workspaceID string) (string, error) {
	if strings.TrimSpace(workspaceID) != "" {
		return workspaceID, nil
	}
	workspaces, err := x.store.ListExecutionWorkspaces(ctx, target.ID)
	if err != nil {
		return "", err
	}
	configured := make([]workspace.ExecutionWorkspace, 0, len(workspaces))
	for _, ws := range workspaces {
		if _, sErr := sshTargetSettingsFrom(ws); sErr == nil {
			configured = append(configured, ws)
		}
	}
	switch len(configured) {
	case 0:
		return "", fmt.Errorf("target %q has no execution workspace with ssh connection settings (§2.2): ask the user to add a workspace for this target in the execution environments settings, then retry with workspace_id", target.ID)
	case 1:
		return configured[0].ID, nil
	default:
		return "", fmt.Errorf("workspace_id is required for ssh targets: target %q has %d configured workspaces (pick one via execution.workspaces.list)", target.ID, len(configured))
	}
}

// sshConnectionSettings — настройки подключения операции (§2.2): область
// операции не обязана нести подключение — ненастроенная область наследует его
// у настроенной области той же среды («базовой»), иначе каждая новая область
// требовала бы повторного ввода хоста/учётных данных/отпечатка. Возвращает
// настройки и область-источник подключения.
func (x *executionRemote) sshConnectionSettings(ctx context.Context, target workspace.ExecutionTarget, ws workspace.ExecutionWorkspace) (sshTargetSettings, workspace.ExecutionWorkspace, error) {
	if settings, err := sshTargetSettingsFrom(ws); err == nil {
		return settings, ws, nil
	}
	workspaces, err := x.store.ListExecutionWorkspaces(ctx, target.ID)
	if err != nil {
		return sshTargetSettings{}, workspace.ExecutionWorkspace{}, err
	}
	for _, other := range workspaces {
		if other.ID == ws.ID {
			continue
		}
		if settings, sErr := sshTargetSettingsFrom(other); sErr == nil {
			return settings, other, nil
		}
	}
	return sshTargetSettings{}, workspace.ExecutionWorkspace{}, fmt.Errorf("target %q has no ssh connection settings (§2.2): ask the user to configure the connection (host, credential_ref, host_key_fingerprint) in the execution environments settings", target.ID)
}

// targetCapabilities — возможности среды (§4.6): у ssh-адаптера их сообщает
// сам адаптер (без подключения), иначе — карточка реестра. Фильтрация по
// мандату (pty) — см. execPTYFilter: здесь только то, что поддерживает среда.
func (x *executionRemote) targetCapabilities(ctx context.Context, target workspace.ExecutionTarget) []string {
	if execWindowsIsTarget(target) {
		// §4.4, §4.6: Windows-адаптер заявляет свой честный словарь (без pty).
		return execWindowsCapabilities()
	}
	if isSSHTarget(target) {
		if workspaces, err := x.store.ListExecutionWorkspaces(ctx, target.ID); err == nil {
			for _, ws := range workspaces {
				settings, sErr := sshTargetSettingsFrom(ws)
				if sErr != nil {
					continue
				}
				if caps, cErr := x.newAdapter(x.sshConfig(ws, settings)).GetCapabilities(ctx); cErr == nil {
					return caps
				}
			}
		}
	}
	return target.Capabilities
}

// resolveTarget — среда по id: владение, доступность (регистрация ≠ доступ,
// §3.1). Без target_id скрытой «текущей машины» нет (§20.9).
// executionOwnerResolver — резолвер идентичности владельца среды.
//
// Статический токен даёт principal.Subject (например «ruslan»),
// пользовательский — id записи workspace_user: одна и та же машина
// принадлежит «одному человеку в двух формах записи». Без сверки форм
// агент из веб-чата не видел рабочие станции пользователя (инциденты
// «ruslan vs id пользователя» — тот же класс, что у ListRunsByActor).
type executionOwnerResolver interface {
	GetUser(ctx context.Context, id string) (workspace.User, error)
	GetUserByLogin(ctx context.Context, login string) (workspace.User, error)
}

// ownerResolverOf — резолвер идентичности из хранилища: подойдёт любое,
// умеющее резолвить пользователей (у тестовых фейков может не быть —
// алиасы тогда просто не строятся).
func ownerResolverOf(store any) executionOwnerResolver {
	resolver, _ := store.(executionOwnerResolver)
	return resolver
}

// executionOwnerAliases — допустимые формы идентичности владельца: сам
// идентификатор плюс вторая форма записи (login ↔ id).
func executionOwnerAliases(ctx context.Context, resolver executionOwnerResolver, owner string) []string {
	aliases := []string{owner}
	if resolver == nil || owner == "" {
		return aliases
	}
	if user, err := resolver.GetUser(ctx, owner); err == nil && user.Name != "" && user.Name != owner {
		return append(aliases, user.Name)
	}
	if user, err := resolver.GetUserByLogin(ctx, owner); err == nil && user.ID != "" && user.ID != owner {
		return append(aliases, user.ID)
	}
	return aliases
}

// executionOwnerMatches — владелец равен одной из форм идентичности
// (машина, зарегистрированная под статическим subject, принадлежит и
// пользователю с тем же login).
func executionOwnerMatches(ctx context.Context, resolver executionOwnerResolver, owner, targetOwner string) bool {
	if targetOwner == "" || targetOwner == owner {
		return true
	}
	for _, alias := range executionOwnerAliases(ctx, resolver, owner) {
		if targetOwner == alias {
			return true
		}
	}
	return false
}

func (x *executionRemote) resolveTarget(ctx context.Context, userID, targetID string) (workspace.ExecutionTarget, error) {
	target, err := x.store.GetExecutionTarget(ctx, targetID)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			return target, fmt.Errorf("unknown execution target %q", targetID)
		}
		return target, err
	}
	if target.OwnerID != "" && !executionOwnerMatches(ctx, ownerResolverOf(x.store), userID, target.OwnerID) {
		return target, errors.New("execution target belongs to another user")
	}
	if target.Revoked() {
		return target, errors.New("execution target registration is revoked")
	}
	if !target.Enabled {
		return target, errors.New("execution target is disabled")
	}
	return target, nil
}

// --- запрос полномочий (§7): никогда без человека (§7.4/§20.12) ---

const executionMandateRequestPrefix = "mandate-request/"

// executionMandateHumanID — human_request карточки согласования мандата.
func executionMandateHumanID(mandateID string) string { return "hreq-" + mandateID }

// Блокирующее ожидание решения по запросу полномочий в conversation-ходе
// (docs/execution-control-plane.md §7.4): ход не завершается на «status:
// requested», а ждёт решения человека и продолжает работу с выданным
// мандатом — как workflow-ран. Позднее решение остаётся карточкой
// Waiting for Me и закрывает ход честным «решение ещё не принято».
const (
	conversationMandateWaitDefault = 10 * time.Minute
	conversationMandateWaitMax     = 15 * time.Minute
	conversationMandatePollEvery   = 3 * time.Second
)

// conversationMandateRequested — запрос (а не проверка статуса): только
// создание карточки блокирует ход ожиданием решения.
func conversationMandateRequested(args map[string]any) bool {
	raw, ok := args["action"]
	if !ok {
		return true
	}
	action := strings.TrimSpace(fmt.Sprint(raw))
	return action == "" || action == "request"
}

// conversationMandateHandle — id запрошенного мандата из ответа тулзы
// (строка "target_handle: <id>").
func conversationMandateHandle(result string) string {
	for _, line := range strings.Split(result, "\n") {
		if id, ok := strings.CutPrefix(strings.TrimSpace(line), "target_handle:"); ok {
			return strings.TrimSpace(id)
		}
	}
	return ""
}

// conversationMandateWait — бюджет ожидания решения: timeout_sec запроса,
// ограниченный разумным пределом диалога.
func conversationMandateWait(args map[string]any) time.Duration {
	wait := conversationMandateWaitDefault
	switch raw := args["timeout_sec"].(type) {
	case float64:
		if raw > 0 {
			wait = time.Duration(raw * float64(time.Second))
		}
	case int:
		if raw > 0 {
			wait = time.Duration(raw) * time.Second
		}
	}
	if wait > conversationMandateWaitMax {
		wait = conversationMandateWaitMax
	}
	return wait
}

// awaitMandateDecision ждёт закрытия карточки hreq-<id> решением человека и
// возвращает итоговый текст тулзы. Контракт ожидания — сама строка
// human_request (ApprovalSignal тут не нужен: у conversation-хода нет
// workflow — см. conversationRunPrefix); позднее решение — честное
// «ещё не принято», без выдуманного доступа.
func (x *executionRemote) awaitMandateDecision(ctx context.Context, mandateID string, wait time.Duration, pending string) string {
	rowID := executionMandateHumanID(mandateID)
	deadline := time.Now().Add(wait)
	tick := conversationMandatePollEvery
	if wait < tick {
		tick = wait
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		outcome, note := x.mandateDecision(ctx, mandateID, rowID)
		switch outcome {
		case "granted":
			return pending + "\nРЕШЕНИЕ ПОЛЬЗОВАТЕЛЯ: полномочия выданы — продолжай операции на среде в рамках мандата." + note
		case "rejected":
			return pending + "\nРЕШЕНИЕ ПОЛЬЗОВАТЕЛЯ: запрос отклонён — доступ НЕ выдан. Не пытайся обойти отказ: сообщи пользователю и предложи альтернативы." + note
		case "closed":
			return pending + "\nРЕШЕНИЕ ПОЛЬЗОВАТЕЛЯ: запрос закрыт без выдачи полномочий." + note
		}
		if time.Now().After(deadline) {
			return pending + conversationMandatePendingNote
		}
		select {
		case <-ctx.Done():
			return pending + conversationMandatePendingNote
		case <-ticker.C:
		}
	}
}

// conversationMandatePendingNote — честный итог хода, когда решение не
// успело прийти: карточка остаётся в Waiting for Me, доступ не выдан.
const conversationMandatePendingNote = "\nРЕШЕНИЕ ПОЛЬЗОВАТЕЛЯ ещё не принято (карточка в Waiting for Me). Полномочия НЕ выданы. Заверши ход словами, что ждёшь решения, и не выполняй операции на среде до него."

// mandateDecision — состояние решения по мандату: granted/rejected/closed
// или "" (ожидание). Комментарий человека добавляется к итогу.
func (x *executionRemote) mandateDecision(ctx context.Context, mandateID, rowID string) (string, string) {
	mandate, err := x.store.GetMandate(ctx, mandateID)
	if err == nil {
		switch executionMandateStatusText(mandate.Status) {
		case workspace.MandateStatusAuthorized, workspace.MandateStatusActive:
			return "granted", mandateDecisionNote(ctx, x.store, rowID)
		case workspace.MandateStatusDenied:
			return "rejected", mandateDecisionNote(ctx, x.store, rowID)
		}
	}
	row, err := x.store.GetHumanRequest(ctx, rowID)
	if err == nil {
		switch row.Status {
		case workspace.HumanStatusAnswered, workspace.HumanStatusRejected, workspace.HumanStatusCancelled, workspace.HumanStatusExpired:
			return "closed", mandateDecisionNote(ctx, x.store, rowID)
		}
	}
	return "", ""
}

// mandateDecisionNote — комментарий решения (если человек его оставил).
func mandateDecisionNote(ctx context.Context, store mandateDecisionStore, rowID string) string {
	row, err := store.GetHumanRequest(ctx, rowID)
	if err != nil {
		return ""
	}
	response := strings.TrimSpace(row.Response)
	if response == "" {
		return ""
	}
	// Ответ одобрения несёт JSON-payload решения (decision/mandate_status/
	// reason) — в контекст модели идёт только человекочитаемый комментарий.
	var payload struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal([]byte(response), &payload) == nil {
		if strings.TrimSpace(payload.Reason) == "" {
			return ""
		}
		return " Комментарий пользователя: " + strings.TrimSpace(payload.Reason)
	}
	return " Комментарий пользователя: " + response
}

// mandateDecisionStore — минимум чтения для ожидания решения (тесты).
type mandateDecisionStore interface {
	GetMandate(ctx context.Context, id string) (workspace.Mandate, error)
	GetHumanRequest(ctx context.Context, id string) (workspace.HumanRequest, error)
}

func (x *executionRemote) mandateRequest(ctx context.Context, call agent.RemoteToolCall, form agent.ExecutionCall) (string, error) {
	if form.Action == "status" {
		return x.mandateRequestStatus(ctx, call, form)
	}
	target, err := x.resolveTarget(ctx, call.UserID, form.TargetID)
	if err != nil {
		return "", err
	}
	if form.WorkspaceID != "" {
		ws, wErr := x.store.GetExecutionWorkspace(ctx, form.WorkspaceID)
		if wErr != nil {
			return "", fmt.Errorf("unknown execution workspace %q", form.WorkspaceID)
		}
		if ws.TargetID != target.ID {
			return "", errors.New("execution workspace belongs to another target")
		}
	}
	now := x.now()
	mandate := workspace.Mandate{
		ID:          executionMandateRequestID(call, form),
		UserID:      call.UserID,
		ScopeKind:   "run",
		ScopeID:     call.RunID,
		Subject:     call.AgentID,
		RunID:       call.RunID,
		TargetID:    form.TargetID,
		WorkspaceID: form.WorkspaceID,
		IssuedBy:    "agent:" + call.AgentID,
		Status:      workspace.MandateStatusRequested,
		Limits: map[string]any{
			"allowed_operations": append([]string(nil), form.Operations...),
			"allowed_paths":      append([]string(nil), form.AllowedPaths...),
			"denied_paths":       append([]string(nil), form.DeniedPaths...),
			"justification":      form.Justification,
			"restrictions":       form.Restrictions,
			"human_required":     true,
			"implicit":           false,
			"requested_at":       now.Format(time.RFC3339),
		},
	}
	if form.ExpiresIn > 0 {
		expires := now.Add(form.ExpiresIn)
		mandate.ExpiresAt = &expires
	}
	if form.NetworkAccess != "" {
		// Сетевой доступ — отдельная возможность (§11.1, §11.3): хранится в
		// ограничениях мандата и без явного запроса остаётся none.
		mandate.Limits["network_access"] = form.NetworkAccess
	}
	// Egress-политика (§11.3): allowlist хостов/портов и запреты хранятся
	// под network_policy — тот же ключ, что у наследования лимитов.
	if policy := execEgressPolicyFrom(form); len(policy) > 0 {
		mandate.Limits["network_policy"] = policy
	}
	if err := x.store.CreateMandate(ctx, &mandate); err != nil {
		return "", fmt.Errorf("mandate request cannot be stored: %w", err)
	}
	// Последние согласованные ограничения пользователя (§6.5) предзаполняют
	// карточку как suggested_constraints. ПРЕДПОЧТЕНИЕ НЕ ДАЁТ ДОСТУПА (§6.4):
	// мандат остаётся requested до явного решения человека.
	pref := x.execPrefLookup(ctx, call.UserID, form)
	// Карточка согласования (§7.2): вопрос, среда, операции, ограничения, срок,
	// структурированное обоснование (§7.3) и три действия пользователя —
	// Разрешить / Изменить ограничения / Отклонить. Решение принимает только
	// человек — агент не может выдать полномочия сам (§7.4, §20.12).
	// Адресат — владелец рана: карточка попадает в его «Waiting for Me»
	// (фильтр по resolved_user) и требует решение именно от него.
	row := &workspace.HumanRequest{
		ID:           executionMandateHumanID(mandate.ID),
		RunID:        executionMandateRequestPrefix + mandate.ID,
		ProjectID:    call.Project,
		AgentID:      call.AgentID,
		Recipient:    call.UserID,
		ResolvedUser: call.UserID,
		Question:     fmt.Sprintf("Разрешить агенту доступ к среде «%s» (%s)?", target.Name, target.ID),
		Context:      executionMandateCard(target, form, pref),
		Options:      []string{"approve", "narrow", "reject"},
		Status:       workspace.HumanStatusPending,
	}
	if err := x.store.CreateHumanRequest(ctx, row); err != nil {
		// Повтор запроса (идемпотентный id) не должен ломать ответ: карточка
		// либо уже создана, либо будет создана повторной доставкой.
		x.log.Warn("execution mandate human request create", "mandate", mandate.ID, "error", err)
	}
	x.audit(ctx, call.UserID, "mandate.requested", "mandate", mandate.ID, map[string]any{
		"target_id": target.ID, "workspace_id": form.WorkspaceID,
		"operations": form.Operations, "agent": call.AgentID,
	})
	var b strings.Builder
	b.WriteString("Запрос полномочий создан и ожидает решения пользователя (§7). Полномочия НЕ выданы: операции на среде будут отклонены до одобрения.\n")
	fmt.Fprintf(&b, "target_handle: %s\n", mandate.ID)
	b.WriteString("status: requested\n")
	fmt.Fprintf(&b, "target: %s (%s)\n", target.Name, target.ID)
	if form.WorkspaceID != "" {
		fmt.Fprintf(&b, "workspace: %s\n", form.WorkspaceID)
	}
	fmt.Fprintf(&b, "operations: %s\n", strings.Join(form.Operations, ", "))
	if form.NetworkAccess != "" {
		fmt.Fprintf(&b, "network_access: %s\n", form.NetworkAccess)
	}
	if policy := execEgressPolicyFrom(form); len(policy) > 0 {
		encoded, _ := json.Marshal(policy)
		fmt.Fprintf(&b, "network_policy: %s\n", encoded)
	}
	if len(form.AllowedPaths) > 0 {
		fmt.Fprintf(&b, "allowed_paths: %s\n", strings.Join(form.AllowedPaths, ", "))
	}
	if len(form.DeniedPaths) > 0 {
		fmt.Fprintf(&b, "denied_paths: %s\n", strings.Join(form.DeniedPaths, ", "))
	}
	if form.ExpiresIn > 0 {
		fmt.Fprintf(&b, "expires_in_seconds: %d\n", int(form.ExpiresIn/time.Second))
	}
	if pref.Key != "" {
		b.WriteString("suggested_constraints: подставлены по прежним решениям пользователя (§6.5) — только подсказка, не разрешение\n")
	}
	b.WriteString("решения пользователя (§7.2): approve | narrow (изменить ограничения) | reject\n")
	return strings.TrimRight(b.String(), "\n"), nil
}

func (x *executionRemote) mandateRequestStatus(ctx context.Context, call agent.RemoteToolCall, form agent.ExecutionCall) (string, error) {
	mandate, err := x.store.GetMandate(ctx, form.TargetHandle)
	if err != nil {
		return "", fmt.Errorf("unknown target_handle %q", form.TargetHandle)
	}
	if mandate.UserID != "" && mandate.UserID != call.UserID {
		return "", errors.New("target_handle belongs to another user")
	}
	if mandate.RunID != "" && call.RunID != "" && mandate.RunID != call.RunID {
		return "", errors.New("target_handle belongs to another run")
	}
	mandate, human := x.syncMandateRequest(ctx, mandate)
	var b strings.Builder
	fmt.Fprintf(&b, "target_handle: %s\n", mandate.ID)
	fmt.Fprintf(&b, "status: %s\n", executionMandateStatusText(mandate.Status))
	if human != "" {
		fmt.Fprintf(&b, "human_request: %s\n", human)
	}
	if mandate.TargetID != "" {
		fmt.Fprintf(&b, "target: %s\n", mandate.TargetID)
	}
	if ops := executionStringList(mandate.Limits["allowed_operations"]); len(ops) > 0 {
		fmt.Fprintf(&b, "operations: %s\n", strings.Join(ops, ", "))
	}
	switch mandate.Status {
	case workspace.MandateStatusActive, workspace.MandateStatusAuthorized:
		b.WriteString("Полномочия выданы: target_handle действителен для операций в рамках мандата.")
	case workspace.MandateStatusRequested, workspace.MandateStatusReviewing:
		b.WriteString("Ожидается решение пользователя.")
	default:
		b.WriteString("Полномочия не выданы.")
	}
	return b.String(), nil
}

// syncMandateRequest — отражает решение человека на мандате запроса (§7.5):
// одобрение переводит requested → authorized → active, «изменить ограничения»
// (§7.2) выдаёт мандат СУЖЕННЫМ (только ⊆, §6.4 п.2), отказ — requested →
// denied. Без решения мандат остаётся requested и полномочий не даёт (§20.12).
// Согласованные ограничения сохраняются как предпочтение (§6.5) — только
// подсказка следующих карточек, никогда не авто-доступ.
func (x *executionRemote) syncMandateRequest(ctx context.Context, mandate workspace.Mandate) (workspace.Mandate, string) {
	if mandate.Status != workspace.MandateStatusRequested && mandate.Status != workspace.MandateStatusReviewing {
		return mandate, ""
	}
	row, err := x.store.GetHumanRequest(ctx, executionMandateHumanID(mandate.ID))
	if err != nil {
		return mandate, "pending"
	}
	if row.Status != workspace.HumanStatusAnswered {
		return mandate, row.Status
	}
	decision, values := execPrefDecisionFrom(row.Response)
	now := x.now()
	switch decision {
	case "approve":
		if x.grantMandateRequest(ctx, &mandate, now) {
			x.audit(ctx, mandate.UserID, "mandate.granted", "mandate", mandate.ID, map[string]any{
				"target_id": mandate.TargetID, "approved_by": row.AnsweredBy,
			})
			x.execPrefSave(ctx, mandate, row.AnsweredBy)
		}
		return mandate, row.Response
	case "narrow":
		// §7.2 «Изменить ограничения»: согласованные ограничения применяются
		// через сужение (только ⊆), мандат выдаётся суженным. Решение без полей
		// формы ничего не выдаёт — авто-согласование запрещено (§6.4).
		spec := workspace.MandateNarrowSpecFromValues(values)
		if spec.Empty() {
			return mandate, row.Response
		}
		limits, err := workspace.NarrowedMandateLimits(mandate.Limits, spec)
		if err != nil {
			x.log.Warn("execution mandate narrow rejected", "mandate", mandate.ID, "error", err)
			return mandate, row.Response
		}
		expires := workspace.NarrowedMandateExpiry(mandate.ExpiresAt, spec, now)
		if err := x.store.NarrowMandateUntil(ctx, mandate.ID, limits, expires); err != nil {
			x.log.Warn("execution mandate narrow store", "mandate", mandate.ID, "error", err)
			return mandate, row.Response
		}
		mandate.Limits = limits
		mandate.ExpiresAt = expires
		if x.grantMandateRequest(ctx, &mandate, now) {
			x.audit(ctx, mandate.UserID, "mandate.granted", "mandate", mandate.ID, map[string]any{
				"target_id": mandate.TargetID, "approved_by": row.AnsweredBy, "narrowed": true,
			})
			x.execPrefSave(ctx, mandate, row.AnsweredBy)
		}
		return mandate, row.Response
	case "reject":
		if _, err := x.store.TransitionMandate(ctx, mandate.ID, workspace.MandateStatusDenied, now); err == nil {
			mandate.Status = workspace.MandateStatusDenied
		}
		return mandate, row.Response
	default:
		return mandate, row.Response
	}
}

// grantMandateRequest — выдача мандата запроса: requested → authorized →
// active (§6.3, детерминированный граф).
func (x *executionRemote) grantMandateRequest(ctx context.Context, mandate *workspace.Mandate, now time.Time) bool {
	if _, err := x.store.TransitionMandate(ctx, mandate.ID, workspace.MandateStatusAuthorized, now); err != nil {
		return false
	}
	if _, err := x.store.TransitionMandate(ctx, mandate.ID, workspace.MandateStatusActive, now); err != nil {
		return false
	}
	mandate.Status = workspace.MandateStatusActive
	return true
}

// executionMandateRequestID — детерминированный id запроса: повтор того же
// запроса не создаёт второй мандат (идемпотентность §5.3). Сетевые поля формы
// входят в ключ: запросы с разными ограничениями — разные запросы.
func executionMandateRequestID(call agent.RemoteToolCall, form agent.ExecutionCall) string {
	parts := []string{
		call.RunID, call.AgentID, form.TargetID, form.WorkspaceID,
		strings.Join(form.Operations, ","), strings.Join(form.AllowedPaths, ","),
		strings.Join(form.DeniedPaths, ","), form.Restrictions,
		form.NetworkAccess,
		strings.Join(form.AllowedHosts, ","),
		strings.Join(execEgressPortStrings(form.AllowedPorts), ","),
		strings.Join(form.DeniedHosts, ","),
		fmt.Sprint(form.ExpiresIn),
	}
	justificationKeys := make([]string, 0, len(form.Justification))
	for key := range form.Justification {
		justificationKeys = append(justificationKeys, key)
	}
	sort.Strings(justificationKeys)
	for _, key := range justificationKeys {
		parts = append(parts, key, fmt.Sprint(form.Justification[key]))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "mandate-req-" + hex.EncodeToString(sum[:8])
}

// executionMandateCard — карточка запроса (§7.2): цель, среда, операции,
// ограничения, срок, риски, три действия пользователя (Разрешить / Изменить
// ограничения / Отклонить), предзаполненные по прежним решениям ограничения
// (§6.5, suggested_constraints) и предварительная оценка политики (§7.4).
func executionMandateCard(target workspace.ExecutionTarget, form agent.ExecutionCall, pref workspace.MandatePref) string {
	just := func(key string) string {
		if form.Justification == nil {
			return ""
		}
		return strings.TrimSpace(fmt.Sprint(form.Justification[key]))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Цель: %s\n", just("goal"))
	fmt.Fprintf(&b, "Почему не встроенная среда: %s\n", just("why_not_builtin"))
	fmt.Fprintf(&b, "Среда: %s (%s, адаптер %s)\n", target.Name, target.ID, target.Adapter)
	if form.WorkspaceID != "" {
		fmt.Fprintf(&b, "Workspace: %s\n", form.WorkspaceID)
	}
	fmt.Fprintf(&b, "Операции: %s\n", strings.Join(form.Operations, ", "))
	if form.NetworkAccess != "" {
		fmt.Fprintf(&b, "Сетевой доступ: %s\n", form.NetworkAccess)
	}
	if policy := execEgressPolicyFrom(form); len(policy) > 0 {
		encoded, _ := json.Marshal(policy)
		fmt.Fprintf(&b, "Сетевая политика (egress, network_policy, §11.3): %s\n", encoded)
	}
	fmt.Fprintf(&b, "Планируемые действия: %s\n", just("planned_actions"))
	fmt.Fprintf(&b, "Ресурсы: %s\n", just("resources"))
	fmt.Fprintf(&b, "Альтернативы: %s\n", just("alternatives"))
	if len(form.AllowedPaths) > 0 {
		fmt.Fprintf(&b, "Доступ только к путям: %s\n", strings.Join(form.AllowedPaths, ", "))
	}
	if len(form.DeniedPaths) > 0 {
		fmt.Fprintf(&b, "Запрещённые пути: %s\n", strings.Join(form.DeniedPaths, ", "))
	}
	if form.ExpiresIn > 0 {
		fmt.Fprintf(&b, "Срок: %d сек.\n", int(form.ExpiresIn/time.Second))
	} else {
		b.WriteString("Срок: до завершения задачи или установленного времени\n")
	}
	if form.Restrictions != "" {
		fmt.Fprintf(&b, "Ограничения: %s\n", form.Restrictions)
	}
	b.WriteString("Риски: операции выполняются на зарегистрированной среде в рамках перечисленных операций и путей; передача полномочий другим агентам запрещена.\n")
	b.WriteString("Действия пользователя (§7.2):\n")
	b.WriteString("- approve — Разрешить с перечисленными ограничениями;\n")
	b.WriteString("- narrow — Изменить ограничения (мандат выдаётся СУЖЕННЫМ, §6.4 п.2);\n")
	b.WriteString("- reject — Отклонить.\n")
	b.WriteString("Поля решения narrow (values, только сужение): operations, allowed_paths, denied_paths, network_access (none|restricted|full), allowed_hosts, allowed_ports, denied_hosts, expires_in_seconds.\n")
	if pref.Key != "" {
		encoded, _ := json.Marshal(execPrefConstraintsForCard(pref))
		b.WriteString("По вашим прежним решениям (§6.5) предлагаются ограничения — ТОЛЬКО подсказка формы, не разрешение: авто-согласование запрещено (§6.4), решение принимаете только вы:\n")
		fmt.Fprintf(&b, "suggested_constraints: %s\n", encoded)
	}
	b.WriteString("Предварительная оценка политики (§7.4): require_human_approval — полномочия к внешней среде выдаёт только человек; Supervisor может рекомендовать сократить полномочия, но не может выдать их сам. ")
	if pref.Key != "" {
		b.WriteString("Рекомендация: рассмотреть вариант narrow до suggested_constraints (прежние одобренные ограничения).")
	} else {
		b.WriteString("Прежних решений нет (§6.5) — ограничения оцениваются с нуля.")
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Предпочтения пользователя (§6.5) и egress-ключи Limits (§11.3)
// ---------------------------------------------------------------------------

// execEgressPolicyFrom — карта network_policy Limits из формы запроса (§11.3):
// {allowed_hosts, allowed_ports, denied_hosts}; nil/пусто — egress не запрошен.
func execEgressPolicyFrom(form agent.ExecutionCall) map[string]any {
	if len(form.AllowedHosts) == 0 && len(form.AllowedPorts) == 0 && len(form.DeniedHosts) == 0 {
		return nil
	}
	policy := map[string]any{}
	if len(form.AllowedHosts) > 0 {
		policy["allowed_hosts"] = append([]string(nil), form.AllowedHosts...)
	}
	if len(form.AllowedPorts) > 0 {
		policy["allowed_ports"] = append([]int(nil), form.AllowedPorts...)
	}
	if len(form.DeniedHosts) > 0 {
		policy["denied_hosts"] = append([]string(nil), form.DeniedHosts...)
	}
	return policy
}

// execEgressPortStrings — порты в строковом виде (ключи идемпотентности формы).
func execEgressPortStrings(ports []int) []string {
	out := make([]string, 0, len(ports))
	for _, port := range ports {
		out = append(out, strconv.Itoa(port))
	}
	return out
}

// execEgressPorts — список портов из JSON-значения network_policy.allowed_ports
// (числа и строки).
func execEgressPorts(value any) []int {
	out := []int{}
	add := func(item any) {
		switch n := item.(type) {
		case int:
			out = append(out, n)
		case int64:
			out = append(out, int(n))
		case float64:
			out = append(out, int(n))
		case string:
			if port, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
				out = append(out, port)
			}
		}
	}
	switch list := value.(type) {
	case []int:
		return append(out, list...)
	case []any:
		for _, item := range list {
			add(item)
		}
	case []string:
		for _, item := range list {
			add(item)
		}
	}
	return out
}

// execPrefLookup — последние согласованные ограничения пользователя для карточки
// запроса (§6.5): сначала область среды, затем — тип операции. Предпочтение —
// ТОЛЬКО подсказка формы: оно никогда не выдаёт доступ и не согласовывает
// запрос само (§6.4, §6.5).
func (x *executionRemote) execPrefLookup(ctx context.Context, userID string, form agent.ExecutionCall) workspace.MandatePref {
	keys := []string{}
	if key, err := workspace.MandatePrefKey(workspace.MandatePrefScopeTarget, form.TargetID); err == nil {
		keys = append(keys, key)
	}
	if len(form.Operations) > 0 {
		if key, err := workspace.MandatePrefKey(workspace.MandatePrefScopeOperation, form.Operations[0]); err == nil {
			keys = append(keys, key)
		}
	}
	for _, key := range keys {
		pref, err := x.store.GetMandatePref(ctx, userID, key)
		if err == nil {
			return pref
		}
	}
	return workspace.MandatePref{}
}

// execPrefConstraintsFrom — значение предпочтения из фактически одобренных
// ограничений мандата (§6.5): операции, пути, сетевой доступ, egress, срок.
func execPrefConstraintsFrom(mandate workspace.Mandate, decidedBy string, now time.Time) map[string]any {
	limits := mandate.Limits
	value := map[string]any{
		"operations":     executionStringList(limits["allowed_operations"]),
		"allowed_paths":  executionStringList(limits["allowed_paths"]),
		"denied_paths":   executionStringList(limits["denied_paths"]),
		"network_access": workspace.MandateNetworkNone,
	}
	if network, ok := limits["network_access"].(string); ok && network != "" {
		value["network_access"] = network
	}
	if policy, ok := limits["network_policy"].(map[string]any); ok && len(policy) > 0 {
		value["network_policy"] = policy
	}
	switch seconds := limits["max_duration_seconds"].(type) {
	case float64:
		value["expires_in_seconds"] = int(seconds)
	case int:
		value["expires_in_seconds"] = seconds
	default:
		if mandate.ExpiresAt != nil {
			value["expires_in_seconds"] = int(mandate.ExpiresAt.Sub(now) / time.Second)
		}
	}
	if mandate.WorkspaceID != "" {
		value["workspace_id"] = mandate.WorkspaceID
	}
	value["saved_from_mandate"] = mandate.ID
	value["saved_by"] = decidedBy
	value["saved_at"] = now.Format(time.RFC3339)
	return value
}

// execPrefConstraintsForCard — suggested_constraints для карточки (§6.5): только
// поля формы, без служебных ключей сохранения.
func execPrefConstraintsForCard(pref workspace.MandatePref) map[string]any {
	out := map[string]any{}
	for _, key := range []string{
		"operations", "allowed_paths", "denied_paths", "network_access",
		"network_policy", "expires_in_seconds", "workspace_id",
	} {
		if value, ok := pref.Value[key]; ok {
			out[key] = value
		}
	}
	return out
}

// execPrefSave — сохранение предпочтения после согласования (§6.5): области
// среды и типа операции. Сбой записи не влияет на решение — предпочтение лишь
// подсказка следующих карточек, никогда не доступ (§6.4).
func (x *executionRemote) execPrefSave(ctx context.Context, mandate workspace.Mandate, decidedBy string) {
	value := execPrefConstraintsFrom(mandate, decidedBy, x.now())
	keys := []string{}
	if mandate.TargetID != "" {
		if key, err := workspace.MandatePrefKey(workspace.MandatePrefScopeTarget, mandate.TargetID); err == nil {
			keys = append(keys, key)
		}
	}
	if ops := executionStringList(mandate.Limits["allowed_operations"]); len(ops) > 0 {
		if key, err := workspace.MandatePrefKey(workspace.MandatePrefScopeOperation, ops[0]); err == nil {
			keys = append(keys, key)
		}
	}
	for _, key := range keys {
		if err := x.store.PutMandatePref(ctx, workspace.MandatePref{UserID: mandate.UserID, Key: key, Value: value}); err != nil {
			x.log.Warn("execution mandate pref save", "key", key, "error", err)
		}
	}
}

// execPrefDecisionFrom — разбор решения человека: JSON desktop-протокола
// ({"decision": …, "values": {…}}) или текст из каналов («approve», …).
// JSON разбирается первым: решения desktop приходят в JSON-обёртке, и
// сопоставление по префиксу текста их бы не увидело.
func execPrefDecisionFrom(response string) (string, map[string]any) {
	var payload struct {
		Decision string         `json:"decision"`
		Values   map[string]any `json:"values"`
	}
	if err := json.Unmarshal([]byte(response), &payload); err == nil && strings.TrimSpace(payload.Decision) != "" {
		return execPrefNormalizeDecision(payload.Decision), payload.Values
	}
	return execPrefNormalizeDecision(response), nil
}

// execPrefNormalizeDecision — каноническое имя решения (§7.2): approve |
// narrow | reject; неопознанный ответ ничего не решает.
func execPrefNormalizeDecision(raw string) string {
	text := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.HasPrefix(text, "approve"), strings.HasPrefix(text, "разреш"):
		return "approve"
	case strings.HasPrefix(text, "reject"), strings.HasPrefix(text, "deny"), strings.HasPrefix(text, "отклон"):
		return "reject"
	case strings.HasPrefix(text, "narrow"), strings.HasPrefix(text, "modify"),
		strings.HasPrefix(text, "измен"), strings.HasPrefix(text, "суз"):
		return "narrow"
	default:
		return ""
	}
}

// --- сессии (§2.4, §14.3) ---

func (x *executionRemote) sessionOpen(ctx context.Context, call agent.RemoteToolCall, form agent.ExecutionCall) (string, error) {
	target, err := x.resolveTarget(ctx, call.UserID, form.TargetID)
	if err != nil {
		return "", err
	}
	if !isSSHTarget(target) {
		// §20.14: ограничения адаптера не скрываются за фиктивной
		// универсальностью — сессия моста живёт на узле пользователя.
		return "", errors.New("sessions are managed by the workstation connector: no persistent server-side session for this target")
	}
	// §2.2: подбор рабочей области до проверки handle — привязки мандата
	// сверяются с фактической областью сессии.
	if form.WorkspaceID, err = x.resolveSSHWorkspace(ctx, target, form.WorkspaceID); err != nil {
		return "", err
	}
	mandateID, err := x.sessionMandate(ctx, call, form, target)
	if err != nil {
		return "", err
	}
	sess, err := x.openSSHSession(ctx, call, target, form.WorkspaceID, mandateID)
	if err != nil {
		return "", err
	}
	x.audit(ctx, call.UserID, "execution.session.opened", "session", sess.ID, map[string]any{
		"target_id": target.ID, "mandate_id": mandateID,
	})
	return fmt.Sprintf("session: %s\nstate: open\ntarget: %s\nworkspace: %s\ntarget_handle: %s",
		sess.ID, target.ID, sess.WorkspaceID, sess.MandateID), nil
}

func (x *executionRemote) sessionClose(ctx context.Context, call agent.RemoteToolCall, form agent.ExecutionCall) (string, error) {
	// Закрытие сессии — очистка, а не операция исполнения: доступно и после
	// отзыва мандата (cleanup не требует полномочий).
	closed := 0
	if form.TargetID != "" {
		key := executionSessionKey{targetID: form.TargetID, mandateID: form.TargetHandle}
		if sess := x.sessions.closeKey(ctx, key); sess != nil {
			emitExecutionSessionClosed(ctx, sess, "closed_by_user")
			closed++
		}
	} else {
		closed = x.sessions.closeByMandate(ctx, form.TargetHandle, "closed_by_user")
	}
	x.audit(ctx, call.UserID, "execution.session.closed", "mandate", form.TargetHandle, map[string]any{"closed": closed})
	return fmt.Sprintf("closed: %d", closed), nil
}

// authorizeTargetOperation — единый контур авторизации операции (§8.2):
// проверка target_handle (§5.4), авторизация мандатом через
// authorizeExecutionOperation и требование явного мандата для внешних сред (§7:
// полномочия к чужим машинам выдаёт только человек). Возвращает id мандата-
// основания — он же target_handle ответа.
func (x *executionRemote) authorizeTargetOperation(
	ctx context.Context,
	call agent.RemoteToolCall,
	form agent.ExecutionCall,
	target workspace.ExecutionTarget,
	op string,
) (string, error) {
	x.syncPendingMandate(ctx, form.TargetHandle)
	checkPath := executionOperationPath(call.ToolName, form)
	mandateLookup := executionMandateStoreOf(x.store)
	if execWindowsIsTarget(target) {
		// Пути Windows сверяются в каноничной форме платформы (§10.3):
		// разделители эквивалентны, сравнение регистронезависимое (case-insensitive
		// FS). Обе стороны сверки проходят одну нормализацию — полномочия не
		// расширяются.
		checkPath = execWindowsPathFold(checkPath)
		mandateLookup = execWindowsMandateViewOf(mandateLookup)
	} else if isWorkstationHomeTarget(target) {
		// §6.2: пути ограничений мандата с ведущей ~~/~/ раскрываются в home
		// цели той же функцией, что и путь операции (§4.2) — сверка не зависит
		// от формы записи пути, полномочия не расширяются.
		mandateLookup = execWorkstationMandateViewOf(mandateLookup, target.HostHome)
	}
	if _, err := agent.CheckExecutionHandle(ctx, mandateLookup, form.TargetHandle, agent.ExecutionHandleCheck{
		UserID:      call.UserID,
		RunID:       call.RunID,
		TargetID:    form.TargetID,
		WorkspaceID: form.WorkspaceID,
		Operation:   op,
		Path:        checkPath,
		Host:        form.RemoteHost,
		Port:        form.RemotePort,
		Now:         x.now(),
	}); err != nil {
		x.closeSessionsIfMandateInactive(ctx, form.TargetHandle)
		return "", err
	}
	auth, err := authorizeExecutionOperation(ctx, mandateLookup, UnifiedExecutionOperation{
		UserID:      call.UserID,
		RunID:       call.RunID,
		AgentID:     call.AgentID,
		TargetID:    form.TargetID,
		WorkspaceID: form.WorkspaceID,
		Operation:   op,
		Path:        checkPath,
	})
	if err != nil {
		return "", err
	}
	mandateID := auth.MandateID
	if form.TargetHandle != "" {
		mandateID = form.TargetHandle
	}
	if isSSHTarget(target) && isImplicitMandateID(mandateID) {
		return "", errors.New("ssh targets require an explicit user-approved mandate: request one with execution.mandate.request")
	}
	return mandateID, nil
}

// sessionMandate — мандат-основание сессии (§2.4): сессия ничего не исполняет,
// поэтому проверяются действительность и привязки мандата (§5.4), а каждая
// операция внутри сессии авторизуется отдельно (§8.2).
func (x *executionRemote) sessionMandate(
	ctx context.Context,
	call agent.RemoteToolCall,
	form agent.ExecutionCall,
	target workspace.ExecutionTarget,
) (string, error) {
	if form.TargetHandle == "" {
		return "", errors.New("target_handle is required to open a session")
	}
	x.syncPendingMandate(ctx, form.TargetHandle)
	if _, err := agent.CheckExecutionHandle(ctx, x.store, form.TargetHandle, agent.ExecutionHandleCheck{
		UserID:      call.UserID,
		RunID:       call.RunID,
		TargetID:    form.TargetID,
		WorkspaceID: form.WorkspaceID,
		Now:         x.now(),
	}); err != nil {
		x.closeSessionsIfMandateInactive(ctx, form.TargetHandle)
		return "", err
	}
	if isSSHTarget(target) && isImplicitMandateID(form.TargetHandle) {
		return "", errors.New("ssh targets require an explicit user-approved mandate: request one with execution.mandate.request")
	}
	return form.TargetHandle, nil
}

// syncPendingMandate — отражает решение человека по ожидающему запросу
// полномочий (§7.5) до использования handle.
func (x *executionRemote) syncPendingMandate(ctx context.Context, handle string) {
	if handle == "" {
		return
	}
	if mandate, err := x.store.GetMandate(ctx, handle); err == nil {
		_, _ = x.syncMandateRequest(ctx, mandate)
	}
}

// closeSessionsIfMandateInactive — страховка контура сессий (§6.4 п.6): если
// мандат отозван/истёк/в терминальном статусе, его сессии закрываются и без
// нотификации отзыва (например, после рестарта ядра).
func (x *executionRemote) closeSessionsIfMandateInactive(ctx context.Context, handle string) {
	if handle == "" {
		return
	}
	mandate, err := x.store.GetMandate(ctx, handle)
	if err == nil {
		now := x.now()
		if mandate.ActiveAt(now) {
			switch mandate.Status {
			case "", workspace.MandateStatusActive, workspace.MandateStatusAuthorized:
				return
			}
		}
	}
	if closed := x.sessions.closeByMandate(ctx, handle, "mandate_inactive"); closed > 0 {
		x.audit(ctx, mandate.UserID, "execution.session.closed", "mandate", handle, map[string]any{"reason": "mandate_inactive", "closed": closed})
	}
}

// isImplicitMandateID — мандат-зонтик Run (§6.5): auto-approve действует только
// внутри встроенного контура.
func isImplicitMandateID(mandateID string) bool {
	return strings.HasPrefix(mandateID, "mandate-imp-")
}

// --- операции исполнения (§5.3) ---

func (x *executionRemote) runOperation(ctx context.Context, call agent.RemoteToolCall, form agent.ExecutionCall) (string, error) {
	op, ok := agent.ExecutionToolOperation(call.ToolName)
	if !ok {
		return "", fmt.Errorf("tool %s is not an execution operation", call.ToolName)
	}
	if call.ToolName == agent.ExecutionToolExec && form.PTY {
		// PTY — отдельная операция-разрешение (§4.3): обычный shell.exec не
		// даёт права запрашивать псевдотерминал.
		op = agent.ExecutionOpExecPTY
	}
	if call.UserID == "" || call.RunID == "" {
		return "", errors.New("execution operations require a run and user context")
	}
	// §20.9: без явного target_id операция адресована встроенной среде
	// текущего Run (той же, что sandbox) — скрытого выбора машины нет.
	if form.TargetID == "" {
		return "", errors.New("target_id is required: without it the operation belongs to the run's built-in sandbox (run_command); use execution.targets.list to pick a target explicitly")
	}
	target, err := x.resolveTarget(ctx, call.UserID, form.TargetID)
	if err != nil {
		return "", err
	}
	if isSSHTarget(target) {
		// §2.2: настройки подключения ssh-среды живут на рабочей области —
		// подбор области до авторизации, чтобы привязки мандата сверялись
		// уже́ с фактической областью операции.
		if form.WorkspaceID, err = x.resolveSSHWorkspace(ctx, target, form.WorkspaceID); err != nil {
			return "", err
		}
	}
	if isWorkstationHomeTarget(target) {
		// §4.2: ~ в путях workstation раскрывается в home цели ДО авторизации —
		// мандатная сверка и исполнитель получают фактический абсолютный путь
		// (гейт по типу цели внутри раскрытия: Windows/SSH не трогаются).
		if form, err = expandWorkstationFormPaths(form, target); err != nil {
			return "", err
		}
	}
	if form.PTY && !isSSHTarget(target) {
		// §4.6 capability negotiation: неподдерживаемая возможность отклоняется
		// до авторизации — мандат её не «включит» на среде без PTY.
		return "", fmt.Errorf("pty is not supported by this target's adapter %q (§4.6): check execution.targets.capabilities before assuming an operation", target.Adapter)
	}
	if call.ToolName == agent.ExecutionToolPortsForward && !isSSHTarget(target) {
		// §4.6/§20.14: port forwarding требует возможности forward_port — у моста
		// Tool Request (workstation) и Windows-адаптера её нет. Отказ capability
		// идёт до авторизации: сначала «может ли среда», затем «разрешено ли».
		return "", fmt.Errorf("port forwarding is not supported by this target's adapter %q (forward_port capability, §4.6)", target.Adapter)
	}
	// История операции (§4.5): запрос → авторизация → запуск → результат.
	// workstation-операции журналирует мост локального исполнения (runLocal),
	// поэтому здесь фиксируются запрос/авторизация SSH- и Windows-путей, а
	// отказ — всегда: ниже по потоку его никто не увидит.
	opCtx := x.executionOperationContext(call, form, target, op)
	if isSSHTarget(target) || execWindowsIsTarget(target) {
		emitExecutionEvent(ctx, nil, execstream.OperationRequested(x.now(), opCtx, nil))
	}
	mandateID, err := x.authorizeTargetOperation(ctx, call, form, target, op)
	if err != nil {
		emitExecutionEvent(ctx, nil, execstream.OperationDenied(x.now(), opCtx, err.Error(), nil))
		x.emitOperationDenialFacts(ctx, call, form, opCtx, err)
		return "", err
	}
	if form.PTY {
		// Мандатная проверка PTY (§4.3, fail-closed): даже широкий легаси-мандат
		// не даёт права на PTY — оно должно быть прямо перечислено в мандате.
		if err := execPTYMandateCheck(ctx, x.store, mandateID); err != nil {
			emitExecutionEvent(ctx, nil, execstream.OperationDenied(x.now(), opCtx, err.Error(), nil))
			return "", err
		}
	}
	opCtx.MandateID = mandateID
	if isSSHTarget(target) || execWindowsIsTarget(target) {
		emitExecutionEvent(ctx, nil, execstream.OperationAuthorized(x.now(), opCtx,
			map[string]any{"mandate_id": mandateID}))
	}
	switch {
	case isSSHTarget(target):
		return x.runOnSSH(ctx, call, form, target, mandateID, opCtx)
	case execWindowsIsTarget(target):
		return x.execWindowsRun(ctx, call, form, target, mandateID, opCtx)
	case isWorkstationTarget(target):
		return x.runOnWorkstation(ctx, call, form, target, mandateID)
	default:
		return "", fmt.Errorf("adapter %q is not supported by this kernel", target.Adapter)
	}
}

// execPTYMandateGranted — разрешён ли PTY мандатом (§4.3): только прямое
// перечисление shell.exec.pty в allowed_operations считается разрешением —
// «широкий» легаси-мандат и implicit-зонтик Run PTY не покрывают (fail-closed).
func execPTYMandateGranted(mandate workspace.Mandate) bool {
	for _, name := range executionStringList(mandate.Limits["allowed_operations"]) {
		if name == agent.ExecutionOpExecPTY {
			return true
		}
	}
	return false
}

// execPTYMandateCheck — мандатная проверка PTY (§4.3): отказ понятен и
// окончателен (повтор без нового мандата не поможет — см. IsExecutionDenial).
func execPTYMandateCheck(ctx context.Context, store executionMandateStore, mandateID string) error {
	mandate, err := store.GetMandate(ctx, mandateID)
	if err != nil {
		return errors.New("pty is denied by mandate: the mandate is not available")
	}
	if !execPTYMandateGranted(mandate) {
		return errors.New("pty is denied by mandate: request the shell.exec.pty operation with execution.mandate.request (§4.3)")
	}
	return nil
}

// executionOperationContext — контекст операции для событий потока (§3.6):
// operation_id берётся из вызова или выводится детерминированно ОДИН раз на
// операцию — все события одной операции несут один id (корреляция, §4.6).
func (x *executionRemote) executionOperationContext(
	call agent.RemoteToolCall,
	form agent.ExecutionCall,
	target workspace.ExecutionTarget,
	op string,
) execstream.OperationContext {
	opCtx := execstream.OperationContext{
		OperationID: call.OperationID,
		Name:        op,
		RunID:       call.RunID,
		TargetID:    target.ID,
		WorkspaceID: form.WorkspaceID,
		Adapter:     target.Adapter,
		Actor:       execstream.Actor{Type: "agent", ID: call.AgentID},
		User:        call.UserID,
	}
	if opCtx.OperationID == "" {
		opCtx.OperationID = execstream.DeriveOperationID(opCtx, x.now())
	}
	return opCtx
}

// executionOperationPath — рабочий путь операции для ограничений путей (§6.2).
func executionOperationPath(name string, form agent.ExecutionCall) string {
	switch name {
	case agent.ExecutionToolExec:
		return form.Cwd
	case agent.ExecutionToolFilesRead, agent.ExecutionToolFilesWrite, agent.ExecutionToolFilesList,
		agent.ExecutionToolArtifactsTransfer:
		return form.Path
	default:
		return ""
	}
}

// isSSHTarget — среда, обслуживаемая SSH-адаптером (§4.3).
func isSSHTarget(target workspace.ExecutionTarget) bool {
	return target.Adapter == "ssh"
}

// isWorkstationTarget — машина пользователя за Desktop Connector (§4.2) или
// встроенная среда реестра (native) — существующий мост Tool Request.
func isWorkstationTarget(target workspace.ExecutionTarget) bool {
	switch target.Type {
	case workspace.TargetTypeWorkstation:
		return true
	default:
		return false
	}
}

// runOnWorkstation — маршрутизация workstation → существующий мост локального
// исполнения (desktop_localexec.go: канонический Tool Request + ожидание).
// Код моста не копируется: вызывается агентская поверхность LocalExecutor.
func (x *executionRemote) runOnWorkstation(
	ctx context.Context,
	call agent.RemoteToolCall,
	form agent.ExecutionCall,
	target workspace.ExecutionTarget,
	mandateID string,
) (string, error) {
	if x.local == nil {
		return "", errors.New("local execution bridge is not configured for this kernel")
	}
	if target.NodeID == "" {
		return "", errors.New("workstation target has no bound execution node")
	}
	toolName, args, err := workstationToolCall(call.ToolName, form)
	if err != nil {
		return "", err
	}
	out, err := x.local.RunLocalTool(ctx, agent.LocalToolCall{
		ToolName:    toolName,
		Arguments:   args,
		OwnerID:     call.UserID,
		Project:     x.projectID,
		AgentID:     call.AgentID,
		OperationID: call.OperationID,
		RunID:       call.RunID,
		// Явный узел цели (§6.3): операция для ws-A исполняется на узле A,
		// а не на самом свежем узле владельца. Скрытого failover нет (§6.4).
		NodeID: target.NodeID,
	})
	if err != nil {
		// Недоступная среда (§7.3): структурный результат агенту, а не текст
		// ошибки — ход продолжается доступными инструментами (§7.5). Строка
		// handle мандата не добавляется: операция не выполнялась.
		if unavail, ok := agent.AsExecutorUnavailable(err); ok {
			return unavail.Result(), nil
		}
		return "", err
	}
	return out + executionHandleLine(mandateID), nil
}

// workstationToolCall — форма вызова → канонический контракт исполнителей
// localruntime (desktop/crates/localruntime): параллельный протокол не
// создаётся (§5.5).
func workstationToolCall(name string, form agent.ExecutionCall) (string, map[string]any, error) {
	switch name {
	case agent.ExecutionToolExec:
		if form.PTY {
			// §20.14: ограничение адаптера честно названо, а не прикрыто
			// фиктивной универсальностью: у моста Tool Request PTY нет (§4.6).
			return "", nil, errors.New("pty is not supported by the workstation adapter (desktop-connector)")
		}
		args := map[string]any{"command": form.Command}
		if form.Cwd != "" {
			args["cwd"] = form.Cwd
		}
		return "local_shell", args, nil
	case agent.ExecutionToolFilesRead:
		return "local_files", map[string]any{"action": "read", "path": form.Path}, nil
	case agent.ExecutionToolFilesWrite, agent.ExecutionToolArtifactsTransfer:
		return "local_files", map[string]any{"action": "write", "path": form.Path, "content": form.Content}, nil
	case agent.ExecutionToolFilesList:
		return "local_files", map[string]any{"action": "list", "path": form.Path}, nil
	case agent.ExecutionToolProcessesTerm:
		// §20.14: ограничение адаптера честно названо, а не прикрыто
		// фиктивной универсальностью.
		return "", nil, errors.New("process.terminate is not supported by the workstation adapter (desktop-connector)")
	case agent.ExecutionToolPortsForward:
		// §20.14: порт-форвардинг требует адаптера с forward_port — у моста
		// канонического Tool Request его нет.
		return "", nil, errors.New("port forwarding is not supported by the workstation adapter (desktop-connector)")
	default:
		return "", nil, fmt.Errorf("tool %s is not supported by the workstation adapter", name)
	}
}

// runOnSSH — маршрутизация server/vm/container (adapter=ssh) через
// execadapter.SSHAdapter (§4.3): сессия по (target, mandate), политика из
// мандата (Mandate ⊆ PolicyView, §15.2).
func (x *executionRemote) runOnSSH(
	ctx context.Context,
	call agent.RemoteToolCall,
	form agent.ExecutionCall,
	target workspace.ExecutionTarget,
	mandateID string,
	opCtx execstream.OperationContext,
) (string, error) {
	denied := func(reason string) {
		emitExecutionEvent(ctx, nil, execstream.OperationDenied(x.now(), opCtx, reason, nil))
	}
	failed := func(reason string) {
		emitExecutionEvent(ctx, nil, execstream.OperationFailed(x.now(), opCtx, reason, nil))
	}
	if form.WorkspaceID == "" {
		denied("workspace_id is required for ssh targets")
		return "", errors.New("workspace_id is required for ssh targets")
	}
	ws, err := x.store.GetExecutionWorkspace(ctx, form.WorkspaceID)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			denied("unknown execution workspace")
			return "", fmt.Errorf("unknown execution workspace %q", form.WorkspaceID)
		}
		failed("workspace lookup failed")
		return "", err
	}
	if ws.TargetID != target.ID {
		denied("execution workspace belongs to another target")
		return "", errors.New("execution workspace belongs to another target")
	}
	if ws.OwnerID != "" && ws.OwnerID != call.UserID {
		denied("execution workspace belongs to another user")
		return "", errors.New("execution workspace belongs to another user")
	}
	mandate, err := x.store.GetMandate(ctx, mandateID)
	if err != nil {
		denied("mandate is not available")
		return "", fmt.Errorf("mandate %q is not available", mandateID)
	}
	if _, _, err := x.sshConnectionSettings(ctx, target, ws); err != nil {
		failed("bad workspace settings")
		return "", err
	}
	policy := executionPolicyView(mandate, ws)
	op, _ := agent.ExecutionToolOperation(call.ToolName)
	// Адаптерная политика перепроверяется до любой операции (§4.5, §8.2).
	if err := execadapter.CheckOperation(policy, op, executionOperationPath(call.ToolName, form)); err != nil {
		denied(err.Error())
		x.emitSSHFileDenied(ctx, opCtx, form, err)
		return "", err
	}
	sess, err := x.openSSHSession(ctx, call, target, ws.ID, mandateID)
	if err != nil {
		failed("session open failed")
		return "", err
	}
	opCtx.SessionID = sess.ID
	x.sessions.touch(executionSessionKey{targetID: target.ID, mandateID: mandateID}, x.now())
	if call.ToolName == agent.ExecutionToolPortsForward {
		emitExecutionEvent(ctx, nil, execstream.OperationStarted(x.now(), opCtx, nil))
		out, err := x.openPortTunnel(ctx, call, form, sess, mandateID, policy,
			execstream.FactContextOf(opCtx, execstream.SourceAdapter, executionFactComponent))
		if err != nil {
			failed(err.Error())
			return "", err
		}
		emitExecutionEvent(ctx, nil, execstream.OperationCompleted(x.now(), opCtx, nil))
		return out + executionHandleLine(mandateID), nil
	}
	emitExecutionEvent(ctx, nil, execstream.OperationStarted(x.now(), opCtx, nil))
	out, err := x.runSSHOperation(ctx, sess, call, form, policy, opCtx)
	if err != nil {
		failed(err.Error())
		return "", err
	}
	emitExecutionEvent(ctx, nil, execstream.OperationCompleted(x.now(), opCtx, nil))
	return out + executionHandleLine(mandateID), nil
}

func (x *executionRemote) runSSHOperation(
	ctx context.Context,
	sess *executionSession,
	call agent.RemoteToolCall,
	form agent.ExecutionCall,
	policy execadapter.PolicyView,
	opCtx execstream.OperationContext,
) (string, error) {
	adapter := sess.Adapter
	switch call.ToolName {
	case agent.ExecutionToolExec:
		timeout := form.Timeout
		if timeout <= 0 {
			timeout = 300 * time.Second
		}
		if timeout > 600*time.Second {
			timeout = 600 * time.Second
		}
		req := execadapter.ExecRequest{
			Command: form.Command, Cwd: form.Cwd, Timeout: timeout,
		}
		if form.PTY {
			// PTY-режим (§4.3): разрешение уже проверено (shell.exec.pty);
			// вывод потоковый, как у обычного StreamExecutor.
			req.PTY = &execadapter.PTYRequest{Cols: form.TermCols, Rows: form.TermRows}
		}
		// §8.4 долгие операции: адаптер со StreamExecutor отдаёт вывод чанками
		// — живой поток идёт в реестр консоли и обновляет heartbeat сессии
		// (last_activity_at). Итоговый ответ тот же, что у пакетного Exec
		// (раздельные stdout/stderr, лимит MaxOutputBytes в адаптере).
		var res execadapter.ExecResult
		var err error
		// Процессное событие (§6.3): старт фиксируется на границе исполнения,
		// аргументы — с маскированием чувствительных значений.
		factCtx := execstream.FactContextOf(opCtx, execstream.SourceAdapter, executionFactComponent)
		executable, maskedArgs, maskedCommand := execstream.MaskExecParts(form.Command)
		processStartedAt := x.now()
		emitExecutionEvent(ctx, nil, execstream.ProcessStarted(processStartedAt, factCtx, execstream.ProcessFact{
			Executable: executable, Args: maskedArgs, Command: maskedCommand,
			WorkingDir: form.Cwd, Result: execstream.StatusRunning,
		}))
		if streamExec, ok := adapter.(execadapter.StreamExecutor); ok {
			res, err = streamExec.StreamExec(ctx, policy, req, x.execStreamSink(sess, call))
		} else {
			res, err = adapter.Exec(ctx, policy, req)
		}
		if err != nil {
			emitExecutionEvent(ctx, nil, executionSSHProcessFailure(factCtx, processStartedAt, maskedCommand, form.Cwd, err))
			return "", err
		}
		x.consoleDone(call, res.ExitCode)
		emitExecutionEvent(ctx, nil, executionSSHProcessEnd(factCtx, processStartedAt, maskedCommand, form.Cwd, res.ExitCode))
		// Git-события (§6.4): детекция git-команды на границе исполнения;
		// вывод подтверждает SHA/ветку/конфликты (§6.6).
		if gitFact, ok := execstream.DetectGitCommand(form.Command, form.Cwd); ok {
			exitCode := res.ExitCode
			gitFact = execstream.GitFactFromOutput(gitFact, res.Stdout+res.Stderr, &exitCode)
			for _, event := range execstream.GitEvents(x.now(), factCtx, gitFact) {
				emitExecutionEvent(ctx, nil, event)
			}
		}
		out := executionExecResultText(res)
		if form.PTY {
			// Метаданные PTY (§4.3): размеры терминала и объединённый поток.
			cols, rows := req.PTY.Size()
			out = fmt.Sprintf("pty: %dx%d (stdout and stderr are merged into one stream)\n%s", cols, rows, out)
		}
		return out, nil
	case agent.ExecutionToolFilesRead:
		data, err := adapter.ReadFile(ctx, policy, form.Path)
		if err != nil {
			x.emitSSHFileDenied(ctx, opCtx, form, err)
			return "", err
		}
		// Факт чтения (§6.2): путь и размер, содержимое в событие не попадает.
		size := int64(len(data))
		emitExecutionEvent(ctx, nil, execstream.FileRead(x.now(),
			execstream.FactContextOf(opCtx, execstream.SourceAdapter, executionFactComponent),
			execstream.FileFact{Path: form.Path, Size: &size}))
		const readLimit = 256 << 10
		if len(data) > readLimit {
			return string(data[:readLimit]) + "\n[file truncated]", nil
		}
		return string(data), nil
	case agent.ExecutionToolFilesWrite:
		before := sshFileBeforeState(ctx, adapter, policy, form.Path)
		if err := adapter.WriteFile(ctx, policy, form.Path, []byte(form.Content)); err != nil {
			x.emitSSHFileDenied(ctx, opCtx, form, err)
			return "", err
		}
		emitSSHFileWriteFact(x.now(), opCtx, before, form.Path, []byte(form.Content))
		return fmt.Sprintf("written %d bytes to %s", len(form.Content), form.Path), nil
	case agent.ExecutionToolFilesList:
		items, err := adapter.ListFiles(ctx, policy, form.Path)
		if err != nil {
			return "", err
		}
		lines := make([]string, 0, len(items))
		for _, item := range items {
			marker := ""
			if item.IsDir {
				marker = "/"
			}
			lines = append(lines, fmt.Sprintf("%s%s\t%d\t%s", item.Name, marker, item.Size, item.ModTime.Format(time.RFC3339)))
		}
		return strings.Join(lines, "\n"), nil
	case agent.ExecutionToolProcessesTerm:
		if err := adapter.TerminateProcess(ctx, policy, form.PID); err != nil {
			return "", err
		}
		// Факт остановки (§6.3): PID известен из формы.
		emitExecutionEvent(ctx, nil, execstream.ProcessTerminated(x.now(),
			execstream.FactContextOf(opCtx, execstream.SourceAdapter, executionFactComponent),
			execstream.ProcessFact{PID: form.PID, Reason: "terminated by operation"}))
		return fmt.Sprintf("terminated pid %d", form.PID), nil
	case agent.ExecutionToolArtifactsTransfer:
		before := sshFileBeforeState(ctx, adapter, policy, form.Path)
		if err := adapter.TransferArtifact(ctx, policy, bytes.NewReader([]byte(form.Content)), form.Path); err != nil {
			return "", err
		}
		emitSSHFileWriteFact(x.now(), opCtx, before, form.Path, []byte(form.Content))
		return fmt.Sprintf("transferred %d bytes to %s", len(form.Content), form.Path), nil
	default:
		return "", fmt.Errorf("tool %s is not supported by the ssh adapter", call.ToolName)
	}
}

// execStreamSink — приём чанков живого вывода (§8.4): чанк уходит в in-memory
// реестр консоли (та же консоль, что у run_command; ключ — project +
// operation_id, читается существующим стримом console://operation_id), а
// время последнего чанка — heartbeat сессии (last_activity_at). Без
// operation_id live-стрим невозможен: чанки копятся в ответе инструмента.
func (x *executionRemote) execStreamSink(sess *executionSession, call agent.RemoteToolCall) func(chunk string) {
	key := executionSessionKey{targetID: sess.TargetID, mandateID: sess.MandateID}
	console := x.console
	project, operationID := call.Project, call.OperationID
	return func(chunk string) {
		x.sessions.touch(key, x.now())
		if console != nil && operationID != "" {
			console.Write(project, operationID, "stdout", []byte(chunk))
		}
	}
}

// consoleDone — завершение операции в реестре консоли (код выхода).
func (x *executionRemote) consoleDone(call agent.RemoteToolCall, exitCode int) {
	if x.console != nil && call.OperationID != "" {
		x.console.Done(call.Project, call.OperationID, exitCode)
	}
}

// openPortTunnel — execution.ports.forward (§5.2, §11.2): туннель к сервису
// внутри целевой среды. Сетевой доступ — отдельная возможность мандата
// (§11.1): при NetworkAccess=none политики туннель не открывается
// (fail-closed и здесь, и в PortForwarder адаптера, §11.3). Жизнь туннеля
// привязана к сессии: execution.sessions.close и отзыв мандата закрывают
// слушатель и все net.Conn (§6.4 п.6) — срок туннеля не длиннее мандата.
// Локальная привязка — зона шлюза: адаптер (§4.5) открывает только
// соединение к удалённой стороне; занятый локальный порт — честный отказ.
func (x *executionRemote) openPortTunnel(
	ctx context.Context,
	call agent.RemoteToolCall,
	form agent.ExecutionCall,
	sess *executionSession,
	mandateID string,
	policy execadapter.PolicyView,
	factCtx execstream.FactContext,
) (string, error) {
	requestedAt := x.now()
	networkAttempt := func(result string) execstream.NetworkFact {
		return execstream.NetworkFact{
			Direction: execstream.DirectionOutbound,
			Host:      form.RemoteHost, Port: form.RemotePort, Protocol: "tcp",
			Initiator: call.AgentID, Result: result,
			LocalAddr:  fmt.Sprintf("127.0.0.1:%d", form.LocalPort),
			RemoteAddr: net.JoinHostPort(form.RemoteHost, strconv.Itoa(form.RemotePort)),
			Purpose:    form.Purpose,
		}
	}
	// Сетевой факт попытки (§6.5): запрос ≠ соединение.
	emitExecutionEvent(ctx, nil, execstream.NetworkRequested(requestedAt, factCtx, networkAttempt("requested")))
	forwarder, ok := sess.Adapter.(execadapter.PortForwarder)
	if !ok {
		// §20.14: ограничение адаптера честно названо, а не прикрыто
		// фиктивной универсальностью.
		err := errors.New("port forwarding is not supported by this target's adapter (forward_port capability, §4.6)")
		return "", err
	}
	switch policy.NetworkAccess {
	case execadapter.NetworkAccessRestricted, execadapter.NetworkAccessFull:
	default:
		reason := fmt.Sprintf(
			"port forwarding denied: the mandate grants no network access (network_access=%q, §11.3); request network_access=restricted or full with execution.mandate.request",
			policy.NetworkAccess)
		// Решение политики (§6.5) — отдельный факт от соединения.
		denied := networkAttempt("denied")
		denied.Decision = "denied"
		denied.Policy = "mandate.network_access"
		denied.Reason = reason
		emitExecutionEvent(ctx, nil, execstream.NetworkDenied(x.now(), factCtx, denied))
		return "", errors.New(reason)
	}
	// Egress-политика (§11.3) — до открытия слушателя (§11.2): allowlist
	// хостов/портов и denied_hosts исполняются fail-closed.
	if err := execadapter.CheckNetworkEgress(policy, execadapter.OperationPortsForward, form.RemoteHost, form.RemotePort); err != nil {
		denied := networkAttempt("denied")
		denied.Decision = "denied"
		denied.Policy = "mandate.network_policy"
		denied.Reason = execstream.RedactError(err)
		emitExecutionEvent(ctx, nil, execstream.NetworkDenied(x.now(), factCtx, denied))
		return "", fmt.Errorf("port forwarding denied: %w (§11.3)", err)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(form.LocalPort)))
	if err != nil {
		return "", fmt.Errorf("cannot listen on localhost:%d: %w (choose another local_port)", form.LocalPort, err)
	}
	localPort := listener.Addr().(*net.TCPAddr).Port
	tunnelCtx, cancel := context.WithCancel(context.Background())
	tunnel := &executionTunnel{
		ID:         "tun-" + desktopExecSafeID(fmt.Sprintf("%s-%d", sess.ID, x.now().UnixNano())),
		SessionKey: executionSessionKey{targetID: sess.TargetID, mandateID: sess.MandateID},
		LocalAddr:  net.JoinHostPort("localhost", strconv.Itoa(localPort)),
		RemoteHost: form.RemoteHost,
		RemotePort: form.RemotePort,
		Purpose:    form.Purpose,
		OpenedAt:   x.now(),
		factCtx:    factCtx,
		listener:   listener,
		conns:      map[net.Conn]struct{}{},
		cancel:     cancel,
		log:        x.log,
	}
	forwardReq := execadapter.ForwardRequest{
		LocalPort: localPort, RemoteHost: form.RemoteHost,
		RemotePort: form.RemotePort, Purpose: form.Purpose,
	}
	go tunnel.serve(tunnelCtx, func(dialCtx context.Context) (net.Conn, error) {
		return forwarder.ForwardPort(dialCtx, policy, forwardReq)
	})
	if err := x.sessions.attachTunnel(tunnel.SessionKey, tunnel); err != nil {
		tunnel.close()
		return "", err
	}
	// Туннель открыт (§6.5 network.tunnel.created): привязка и адреса — в
	// payload, содержимое трафика не записывается.
	created := networkAttempt("connected")
	created.Decision = "allowed"
	created.Policy = "mandate.network_policy"
	created.TunnelID = tunnel.ID
	created.LocalAddr = tunnel.LocalAddr
	emitExecutionEvent(ctx, nil, execstream.NetworkTunnelCreated(x.now(), factCtx, created))
	x.audit(ctx, call.UserID, "execution.port.forwarded", "mandate", mandateID, map[string]any{
		"target_id": sess.TargetID, "remote_host": form.RemoteHost,
		"remote_port": form.RemotePort, "local_port": localPort, "purpose": form.Purpose,
	})
	var b strings.Builder
	fmt.Fprintf(&b, "tunnel opened: %s → %s:%d\n", tunnel.LocalAddr, form.RemoteHost, form.RemotePort)
	fmt.Fprintf(&b, "purpose: %s\n", form.Purpose)
	fmt.Fprintf(&b, "tunnel_id: %s\n", tunnel.ID)
	fmt.Fprintf(&b, "session: %s\n", sess.ID)
	b.WriteString("lifetime: the tunnel closes with execution.sessions.close or when the mandate is revoked or expires (§11.2)")
	return b.String(), nil
}

// executionExecResultText — результат исполнения в ответ инструмента (та же
// форма, что у моста локального исполнения).
func executionExecResultText(res execadapter.ExecResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "exit_code=%d\n", res.ExitCode)
	b.WriteString(res.Stdout)
	if stderr := strings.TrimSpace(res.Stderr); stderr != "" {
		b.WriteString("\n--- stderr ---\n")
		b.WriteString(res.Stderr)
	}
	if res.Truncated {
		b.WriteString("\n[output truncated]")
	}
	return strings.TrimSpace(b.String())
}

func executionHandleLine(mandateID string) string {
	if mandateID == "" {
		return ""
	}
	return "\n[target_handle: " + mandateID + "]"
}

// ---------------------------------------------------------------------------
// Фактические события среды (docs/uee-execution-control-fixes.md §6)
// ---------------------------------------------------------------------------

// executionFactComponent — компонент-источник фактов шлюза (§6.1): события
// зафиксированы адаптером подключения на границе исполнения.
const executionFactComponent = "ssh_adapter"

// executionSSHProcessEnd — терминальное процессное событие завершившейся
// команды (§6.3): exit code 0 — exited, иначе — failed.
func executionSSHProcessEnd(ctx execstream.FactContext, startedAt time.Time, command, cwd string, exitCode int) execstream.ExecutionEvent {
	fact := execstream.ProcessFact{
		Command: command, WorkingDir: cwd, ExitCode: &exitCode,
		DurationMs: time.Since(startedAt).Milliseconds(),
	}
	if exitCode == 0 {
		fact.Result = execstream.StatusCompleted
		return execstream.ProcessExited(time.Now().UTC(), ctx, fact)
	}
	fact.Result = execstream.StatusFailed
	fact.Reason = "command exited with a non-zero exit code"
	return execstream.ProcessFailed(time.Now().UTC(), ctx, fact)
}

// executionSSHProcessFailure — процессное событие неудавшегося запуска (§6.3):
// таймаут — process.timeout, иное — process.failed; причина без секретов.
func executionSSHProcessFailure(ctx execstream.FactContext, startedAt time.Time, command, cwd string, err error) execstream.ExecutionEvent {
	at := time.Now().UTC()
	fact := execstream.ProcessFact{
		Command: command, WorkingDir: cwd,
		DurationMs: time.Since(startedAt).Milliseconds(),
		Reason:     execstream.RedactError(err),
		Result:     execstream.StatusFailed,
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return execstream.ProcessTimeout(at, ctx, fact)
	}
	return execstream.ProcessFailed(at, ctx, fact)
}

// emitOperationDenialFacts — факты отказов политики (§6.2, §6.5): отказ
// файловой/сетевой операции фиксируется как факт среды, а не только как
// решение operation.denied. Масштаб — только операции с адресной стороной.
func (x *executionRemote) emitOperationDenialFacts(
	ctx context.Context,
	call agent.RemoteToolCall,
	form agent.ExecutionCall,
	opCtx execstream.OperationContext,
	err error,
) {
	factCtx := execstream.FactContextOf(opCtx, execstream.SourceDispatcher, "execution_dispatcher")
	switch call.ToolName {
	case agent.ExecutionToolFilesRead, agent.ExecutionToolFilesWrite, agent.ExecutionToolArtifactsTransfer:
		if form.Path == "" {
			return
		}
		emitExecutionEvent(ctx, nil, execstream.FileAccessDenied(x.now(), factCtx,
			execstream.FileFact{Path: form.Path, Reason: execstream.RedactError(err), Status: execstream.StatusFailed}))
	case agent.ExecutionToolPortsForward:
		emitExecutionEvent(ctx, nil, execstream.NetworkDenied(x.now(), factCtx, execstream.NetworkFact{
			Direction: execstream.DirectionOutbound,
			Host:      form.RemoteHost, Port: form.RemotePort, Protocol: "tcp",
			Initiator: call.AgentID,
			Decision:  "denied", Policy: "mandate.network_access",
			Result: "denied", Reason: execstream.RedactError(err),
		}))
	}
}

// emitSSHFileDenied — факт file.access_denied (§6.2): фиксируется только
// отказ политики (ErrDenied), а не любая ошибка файловой операции.
func (x *executionRemote) emitSSHFileDenied(ctx context.Context, opCtx execstream.OperationContext, form agent.ExecutionCall, err error) {
	if err == nil || !errors.Is(err, execadapter.ErrDenied) {
		return
	}
	path := form.Path
	if path == "" {
		return
	}
	emitExecutionEvent(ctx, nil, execstream.FileAccessDenied(x.now(),
		execstream.FactContextOf(opCtx, execstream.SourceAdapter, executionFactComponent),
		execstream.FileFact{Path: path, Reason: execstream.RedactError(err), Status: execstream.StatusFailed}))
}

// sshFileBefore — состояние файла до записи (§6.2): существование/размер и,
// для небольших файлов, хеш до. Снимок берётся ДО записи; отсутствие
// FileStater или ошибки не выдумываются — поля остаются пустыми.
type sshFileBefore struct {
	exists     bool
	size       int64
	hashBefore string
}

func sshFileBeforeState(ctx context.Context, adapter execadapter.Adapter, policy execadapter.PolicyView, path string) sshFileBefore {
	stater, ok := adapter.(execadapter.FileStater)
	if !ok {
		return sshFileBefore{}
	}
	before, err := stater.StatFile(ctx, policy, path)
	if err != nil {
		return sshFileBefore{}
	}
	state := sshFileBefore{exists: true, size: before.Size}
	const hashLimit = 256 << 10
	if before.Size <= hashLimit {
		if data, err := adapter.ReadFile(ctx, policy, path); err == nil {
			state.hashBefore = execstream.HashContent(data)
		}
	}
	return state
}

// emitSSHFileWriteFact — файловое событие записи/передачи (§6.2): создание
// или изменение различаются по метаданным до записи; содержимое в событие не
// попадает — только размеры и хеши.
func emitSSHFileWriteFact(at time.Time, opCtx execstream.OperationContext, before sshFileBefore, path string, content []byte) {
	factCtx := execstream.FactContextOf(opCtx, execstream.SourceAdapter, executionFactComponent)
	size := int64(len(content))
	fact := execstream.FileFact{Path: path, Size: &size, HashAfter: execstream.HashContent(content), Status: execstream.StatusCompleted}
	if !before.exists {
		emitExecutionEvent(context.Background(), nil, execstream.FileCreated(at, factCtx, fact))
		return
	}
	fact.SizeBefore = &before.size
	fact.HashBefore = before.hashBefore
	emitExecutionEvent(context.Background(), nil, execstream.FileModified(at, factCtx, fact))
}

// openSSHSession — сессия по (target, mandate): Connect при первом вызове,
// переиспользование далее. Отзыв/истечение мандата закрывают сессию (§6.4
// п.6) — проверка действует и на уже открытые соединения.
func (x *executionRemote) openSSHSession(
	ctx context.Context,
	call agent.RemoteToolCall,
	target workspace.ExecutionTarget,
	workspaceID, mandateID string,
) (*executionSession, error) {
	key := executionSessionKey{targetID: target.ID, mandateID: mandateID}
	if sess := x.sessions.get(key); sess != nil {
		if err := x.sessionMandateAlive(ctx, mandateID); err != nil {
			x.sessions.closeKey(ctx, key)
			emitExecutionSessionClosed(ctx, sess, "mandate_inactive")
			x.audit(ctx, call.UserID, "execution.session.closed", "session", sess.ID, map[string]any{"reason": "mandate_inactive"})
			return nil, err
		}
		x.sessions.touch(key, x.now())
		// Переиспользование сессии — повод для heartbeat: троттлированный
		// маркер «сессия жива», а не спам на каждую операцию (§4.4).
		if now := x.now(); x.sessions.heartbeatDue(key, now) {
			emitExecutionEvent(ctx, nil, execstream.SessionEvent(execstream.TypeSessionHeartbeat, now,
				executionSessionRef(sess), nil))
		}
		return sess, nil
	}
	sessCtx := execstream.SessionContext{
		SessionID:   executionSessionID(key),
		TargetID:    target.ID,
		WorkspaceID: workspaceID,
		MandateID:   mandateID,
		Adapter:     execstream.AdapterSSH,
		Actor:       execstream.Actor{Type: "system", ID: "session_manager"},
		User:        call.UserID,
	}
	emitExecutionEvent(ctx, nil, execstream.SessionEvent(execstream.TypeSessionCreated, x.now(), sessCtx, nil))
	ws, err := x.store.GetExecutionWorkspace(ctx, workspaceID)
	if err != nil {
		emitExecutionEvent(ctx, nil, execstream.SessionEvent(execstream.TypeSessionFailed, x.now(), sessCtx,
			map[string]any{"reason": "unknown_workspace"}))
		return nil, fmt.Errorf("unknown execution workspace %q", workspaceID)
	}
	settings, _, err := x.sshConnectionSettings(ctx, target, ws)
	if err != nil {
		emitExecutionEvent(ctx, nil, execstream.SessionEvent(execstream.TypeSessionFailed, x.now(), sessCtx,
			map[string]any{"reason": "bad_settings"}))
		return nil, err
	}
	adapter := x.newAdapter(x.sshConfig(ws, settings))
	// SSH-соединение — наблюдаемая сетевая операция адаптера (§6.5):
	// адрес/порт из настроек, содержимое трафика не записывается.
	netCtx := execstream.FactContext{
		OperationID: call.OperationID, Operation: "session.open",
		RunID: call.RunID, TargetID: target.ID, WorkspaceID: workspaceID, MandateID: mandateID,
		Source: execstream.SourceAdapter, Component: executionFactComponent,
		Adapter: execstream.AdapterSSH,
		Actor:   execstream.Actor{Type: "system", ID: "session_manager"}, User: call.UserID,
	}
	netFact := execstream.NetworkFact{
		Direction: execstream.DirectionOutbound, Host: settings.Host, Port: settings.Port,
		Protocol: "ssh", Initiator: sessCtx.SessionID,
	}
	if err := adapter.Connect(ctx); err != nil {
		// Ошибка подключения не должна нести секреты (§9.1): адаптер их уже
		// обнуляет, здесь — только транспортная причина.
		_ = adapter.Disconnect(ctx)
		failed := netFact
		failed.Result = "failed"
		failed.Reason = execstream.RedactError(err)
		emitExecutionEvent(ctx, nil, execstream.NetworkFailed(x.now(), netCtx, failed))
		emitExecutionEvent(ctx, nil, execstream.SessionEvent(execstream.TypeSessionFailed, x.now(), sessCtx,
			map[string]any{"reason": "connect_failed", "error": err.Error()}))
		return nil, fmt.Errorf("execution session open failed: %w", err)
	}
	connected := netFact
	connected.Result = "connected"
	connected.Decision = "allowed"
	emitExecutionEvent(ctx, nil, execstream.NetworkConnected(x.now(), netCtx, connected))
	sess, existing := x.sessions.open(key, ws.ID, call.RunID, adapter, x.now())
	if existing != nil {
		_ = adapter.Disconnect(ctx)
		return existing, nil
	}
	emitExecutionEvent(ctx, nil, execstream.SessionEvent(execstream.TypeSessionConnected, x.now(),
		executionSessionRef(sess), nil))
	return sess, nil
}

// sessionMandateAlive — действителен ли мандат сессии (отзыв/истечение/пауза
// закрывают сессию, §2.4).
func (x *executionRemote) sessionMandateAlive(ctx context.Context, mandateID string) error {
	mandate, err := x.store.GetMandate(ctx, mandateID)
	if err != nil {
		return fmt.Errorf("session closed: mandate %q is not available", mandateID)
	}
	now := x.now()
	if !mandate.ActiveAt(now) {
		return errors.New("session closed: mandate is revoked or expired")
	}
	switch mandate.Status {
	case "", workspace.MandateStatusActive, workspace.MandateStatusAuthorized:
		return nil
	default:
		return fmt.Errorf("session closed: mandate is %s", mandate.Status)
	}
}

// sshConfig — конфигурация SSH-адаптера (§4.3): секретов здесь нет, только
// ссылка на секрет и пиннинг host key.
func (x *executionRemote) sshConfig(ws workspace.ExecutionWorkspace, settings sshTargetSettings) execadapter.SSHConfig {
	return execadapter.SSHConfig{
		Host:               settings.Host,
		Port:               settings.Port,
		User:               settings.User,
		CredentialRef:      settings.CredentialRef,
		Broker:             execadapter.NewBroker(x.creds, x.credentialUsage),
		HostKeyFingerprint: settings.HostKeyFingerprint,
		AllowedHostKeys:    settings.AllowedHostKeys,
		Workspaces: []execadapter.WorkspaceInfo{{
			ID: ws.ID, Name: ws.Name, Path: ws.RootPath, Type: ws.Kind,
		}},
	}
}

// credentialUsage — журнал использования секрета (§9.2): только ссылка и
// тип операции, никаких значений.
func (x *executionRemote) credentialUsage(ref, operation string) {
	x.log.Info("execution credential resolved", "ref", ref, "operation", operation)
}

// executionPolicyView — адаптерная политика из мандата (§4.5): Mandate ⊆
// PolicyView — адаптер не расширяет полномочия. Пустые allowed_paths мандата
// ограничиваются корнем рабочей области; пустой перечень операций у легаси-
// мандата без ограничений (широкий скоуп по CheckMandate) не оставляет
// операций адаптера без проверки — действует общий словарь операций.
func executionPolicyView(mandate workspace.Mandate, ws workspace.ExecutionWorkspace) execadapter.PolicyView {
	operations := executionStringList(mandate.Limits["allowed_operations"])
	if len(operations) == 0 {
		operations = agent.ExecutionToolOperationNames()
	}
	paths := executionStringList(mandate.Limits["allowed_paths"])
	if len(paths) == 0 && ws.RootPath != "" {
		paths = []string{ws.RootPath}
	}
	// PTY не выдаётся «по умолчанию» (§4.3): широкий легаси-мандат без
	// перечня операций оставляет общий словарь, но shell.exec.pty из него
	// исключается — разрешение обязано быть явным (execPTYMandateCheck).
	for i, name := range operations {
		if name == agent.ExecutionOpExecPTY && !execPTYMandateGranted(mandate) {
			operations = append(operations[:i], operations[i+1:]...)
			break
		}
	}
	network, _ := mandate.Limits["network_access"].(string)
	if network == "" {
		network = execadapter.NetworkAccessNone
	}
	policy := execadapter.PolicyView{
		AllowedOperations: operations,
		AllowedPaths:      paths,
		DeniedPaths:       executionStringList(mandate.Limits["denied_paths"]),
		NetworkAccess:     network,
	}
	// Egress-политика (§11.3) мандата перепроверяется и адаптером (Mandate ⊆
	// PolicyView): allowlist хостов/портов и denied_hosts идут в PolicyView.
	if netPolicy, ok := mandate.Limits["network_policy"].(map[string]any); ok {
		policy.AllowedHosts = executionStringList(netPolicy["allowed_hosts"])
		policy.AllowedPorts = execEgressPorts(netPolicy["allowed_ports"])
		policy.DeniedHosts = executionStringList(netPolicy["denied_hosts"])
	}
	return policy
}

// audit — журнал доступа (§12.2): выдача мандатов и сессии на границе
// Dispatcher. Поверхность опциональна (тестовые фейки её не несут).
func (x *executionRemote) audit(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) {
	sink, ok := x.store.(executionAuditSink)
	if !ok {
		return
	}
	if err := sink.RecordAccessAudit(ctx, actor, action, entityKind, entityID, details); err != nil {
		x.log.Warn("execution audit record", "action", action, "error", err)
	}
}

// ---------------------------------------------------------------------------
// Сборка тира диалога
// ---------------------------------------------------------------------------

// executionToolTimeout — бюджет одного вызова исполнения в ходе диалога: это
// операция, а не lookup (2 с); её предел — таймаут хода (webTurnTimeout).
const executionToolTimeout = 5 * time.Minute

// buildExecutionTools — инструменты единой поверхности исполнения (§5.2) для
// тира диалога. В отличие от local_* они предлагаются всегда: реестр сред и
// запрос полномочий полезны и без подключённых узлов.
func buildExecutionTools(store *workspace.Store, ownerID, runID, projectID string) []directTool {
	if store == nil || ownerID == "" {
		return nil
	}
	x := newExecutionRemote(executionRemoteDeps{
		store: store,
		local: desktopLocalExecutor{x: newDesktopLocalExec(store)},
		creds: &workspaceCredentialSource{store: store, masterKey: executionSecretMasterKey(store)},
	})
	tools := buildExecutionToolsFor(x, ownerID, runID, projectID)
	return x.blockMandateRequests(tools)
}

// blockMandateRequests делает запрос полномочий блокирующим (docs/
// execution-control-plane.md §7.4): после создания карточки ход ЖДЁТ
// решения пользователя и продолжает работу с выданным мандатом — иначе
// тулза просто «дёргалась», и ход заканчивался на «запрос отправлен» без
// всякой работы. Ожидание — то же решение, что и в workflow-ране; бюджет
// ожидания не режется таймаутом операции.
func (x *executionRemote) blockMandateRequests(tools []directTool) []directTool {
	for i := range tools {
		if tools[i].def.Name != agent.ExecutionToolMandateRequest {
			continue
		}
		base := tools[i].run
		tools[i].timeout = conversationMandateWaitMax + 2*time.Minute
		tools[i].run = func(ctx context.Context, args map[string]any) (string, error) {
			result, err := base(ctx, args)
			if err != nil || !conversationMandateRequested(args) {
				return result, err
			}
			mandateID := conversationMandateHandle(result)
			if mandateID == "" {
				return result, nil
			}
			return x.awaitMandateDecision(ctx, mandateID, conversationMandateWait(args), result), nil
		}
	}
	return tools
}

// buildExecutionToolsFor — модель-видимый набор поверх произвольного моста
// RemoteExecutor (тесты подменяют шлюз моком).
func buildExecutionToolsFor(x agent.RemoteExecutor, ownerID, runID, projectID string) []directTool {
	defs := agent.ExecutionToolDefs()
	tools := make([]directTool, 0, len(defs))
	for _, def := range defs {
		def := def
		tools = append(tools, directTool{
			def:     def,
			timeout: executionToolTimeout,
			run: func(ctx context.Context, args map[string]any) (string, error) {
				return agent.RunExecutionTool(ctx, x, agent.RemoteToolCall{
					ToolName:  def.Name,
					Arguments: args,
					UserID:    ownerID,
					RunID:     runID,
					AgentID:   "conversation",
					Project:   projectID,
				})
			},
		})
	}
	return tools
}

// executionSecretMasterKey — мастер-ключ расшифровки секретов: читается один
// раз за процесс (та же механика, что у календарных паролей и MCP-секретов).
func executionSecretMasterKey(store *workspace.Store) func() []byte {
	var once sync.Once
	var key []byte
	return func() []byte {
		once.Do(func() {
			key = loadSecretMasterKey(context.Background(), slog.Default(), store)
		})
		return key
	}
}

// Строковые помощники ответов агенту.

// executionMandateStatusText — текст статуса мандата для ответа инструмента
// (пустой статус у легаси-мандатов означает authorized).
func executionMandateStatusText(status string) string {
	if status == "" {
		return workspace.MandateStatusAuthorized
	}
	return status
}
