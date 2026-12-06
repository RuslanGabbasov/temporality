package main

// WS-канал событий Desktop-протокола: GET /v1/desktop/events
// (hello/subscribe/ack/resume/ping, курсоры observation.EncodeCursor).
//
// Модель доставки (docs/temporality-desktop.md §15.3, §16.1):
//   - журнал observation_events — истина для журнальных событий: страницы
//     строго после кортеж-курсора (occurred_at, received_at, source_id,
//     event_id), курсор пачки — EncodeCursor последнего события;
//   - локальный in-process bus (desktop_emit.go) — workos-синтетика
//     workspace-мутаций; дубликаты по event_id отбрасываются;
//   - поллинг — истина, NOTIFY (eventWake) — хинт пробуждения;
//   - невалидный курсор или retention-разрыв → EventBatch{gap:true,events:[]};
//     клиент перезапрашивает GET /v1/desktop/state и подтверждает его
//     EventCursor через ack.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

const (
	desktopProtocolVersion = "temporality.desktop/1"
	// desktopEventMaxMessage ограничивает размер входящего сообщения клиента.
	desktopEventMaxMessage = 64 << 10
)

// Параметры канала. Переменные (не константы), чтобы тесты ускоряли цикл.
var (
	// desktopEventPollWait — верхняя граница ожидания пробуждения; поллинг
	// остаётся истиной (просыпаемся не реже, чем раз в это время).
	desktopEventPollWait = 1500 * time.Millisecond
	// desktopEventFlushEvery — троттлинг пачек: burst не шлёт по одному
	// событию, пачка собирается до desktopEventBatchMax и уходит этим тиком.
	desktopEventFlushEvery = 100 * time.Millisecond
	desktopEventBatchMax   = 100
	// desktopEventCatchUpMax — сколько событий максимум догоняется за один
	// resume/опрос; остальное подтянется следующими пачками.
	desktopEventCatchUpMax = 500
	// desktopEventKeepalive — протокольный ping при простое записи.
	desktopEventKeepalive = 30 * time.Second
	// desktopEventHistoryCap — глубина дедуп-памяти сессии по event_id.
	desktopEventHistoryCap = 8192
)

// desktopJournalReader — чтение журнала observation_events SQL-напрямую
// (*workspace.Store реализует его в workspace/desktopevents.go; тесты
// подменяют фейками). Если хранилище интерфейса не реализует, канал шлёт
// только bus-события.
type desktopJournalReader interface {
	ListDesktopEvents(ctx context.Context, after [4]string, types []string, limit int) ([]workspace.DesktopStreamEvent, error)
	DesktopEventTail(ctx context.Context) (workspace.DesktopStreamEvent, bool, error)
	DesktopEventHead(ctx context.Context) (workspace.DesktopStreamEvent, bool, error)
}

// desktopTaskParticipantLister (видимость задачи по участникам) объявлен в
// desktop_tasks.go — переиспользуем.

func (d *desktopAPI) registerDesktopEventRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	mux.HandleFunc("GET /v1/desktop/events", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		// Проекты principal'а фиксируются до accept: r.Context() после
		// хиджека ненадёжен, а проверка проектов нужна на каждой доставке.
		allowedProjects, allProjects := desktopAllowedProjects(req)
		// Десктопные клиенты нативные/Tauri: origin-проверка ломает их, а
		// авторизация и так через gate (bearer-токен). CSRF не применим.
		conn, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return // Accept уже ответил ошибкой апгрейда
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		conn.SetReadLimit(desktopEventMaxMessage)
		session := &desktopEventSession{
			d:              d,
			conn:           conn,
			sessionID:      desktopSessionID(),
			userID:         userID,
			allowedProject: allowedProjects,
			allProjects:    allProjects,
			seen:           newDesktopSeenSet(desktopEventHistoryCap),
			taskVis:        map[string]desktopVisEntry{},
		}
		// Корректное завершение по cancel клиента: reader-горутина видит
		// разрыв соединения, закрывает канал сообщений и сессия выходит.
		session.run()
	})
	// Watermark-sweep work_task_event → bus: те же события получают WS-сессии.
	d.startWorkosEventSweep()
}

// desktopAllowedProjects — видимые проекты principal'а (per-topic проверка
// после accept); all=true — без ограничений (gate выключен / «*»).
func desktopAllowedProjects(req *http.Request) (map[string]bool, bool) {
	principal, ok := controlplane.FromContext(req.Context())
	if !ok {
		return nil, true
	}
	projects, all := principal.AllowedProjects()
	allowed := make(map[string]bool, len(projects))
	for _, project := range projects {
		allowed[project] = true
	}
	return allowed, all
}

// desktopSessionID — стабильный в рамках подключения идентификатор сессии.
func desktopSessionID() string {
	return fmt.Sprintf("desktop-%d", time.Now().UTC().UnixNano())
}

// ---------------------------------------------------------------------------
// Сессия WS-канала
// ---------------------------------------------------------------------------

// desktopPendingEvent — событие в очереди на отправку; cursor известен заранее
// (курсор пачки), journal — признак журнального происхождения (позицию
// двигают только журнальные события).
type desktopPendingEvent struct {
	env     desktopEventEnvelope
	cursor  string
	journal bool
}

type desktopVisEntry struct {
	visible bool
	at      time.Time
}

type desktopEventSession struct {
	d         *desktopAPI
	conn      *websocket.Conn
	sessionID string
	userID    string

	allowedProject map[string]bool
	allProjects    bool

	topics  []string
	filters []string // префиксы/точные типы тем; nil — без фильтра

	// position — курсор последнего доставленного журнального события;
	// positioned=false — позиция ещё не выставлена (свежая сессия живёт с
	// хвоста журнала, историю шлёт только явный resume).
	position   string
	positioned bool
	lastAck    string

	seen    *desktopSeenSet
	pending []desktopPendingEvent
	taskVis map[string]desktopVisEntry

	// writeMu сериализует все записи в сокет (основной цикл + ответы
	// readLoop на JSON-мусор): у Conn допустим только один писатель.
	writeMu   sync.Mutex
	lastWrite time.Time
}

func (s *desktopEventSession) run() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	msgs := make(chan desktopClientMessage, 16)
	go s.readLoop(ctx, msgs)

	bus, unsubscribe := desktopWorkosBus.subscribe()
	defer unsubscribe()

	polls := make(chan struct{}, 1)
	go s.pollLoop(ctx, polls)

	flush := time.NewTicker(desktopEventFlushEvery)
	defer flush.Stop()
	keepalive := time.NewTicker(desktopEventKeepalive)
	defer keepalive.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-msgs:
			if !ok {
				return // клиент отключился (cancel/разрыв)
			}
			if !s.handle(ctx, msg) {
				return
			}
		case env := <-bus:
			s.acceptBus(ctx, env)
		case <-polls:
			s.drainJournal(ctx)
		case <-flush.C:
			s.flushPending(ctx)
		case <-keepalive.C:
			if s.idleFor() >= desktopEventKeepalive {
				// Протокольный ping держит соединение живым за NAT/прокси.
				s.writeMu.Lock()
				err := s.conn.Ping(ctx)
				s.writeMu.Unlock()
				if err != nil {
					return
				}
				s.touchWrite()
			}
		}
	}
}

// readLoop читает сообщения клиента; JSON-мусор не роняет сессию (ошибка с
// кодом bad_request, как в эталонном mock-сервере). Закрытие канала — сигнал
// завершения для основного цикла.
func (s *desktopEventSession) readLoop(ctx context.Context, msgs chan<- desktopClientMessage) {
	defer close(msgs)
	for {
		_, data, err := s.conn.Read(ctx)
		if err != nil {
			return
		}
		var msg desktopClientMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			s.send(ctx, desktopServerMessage{Type: "error", Payload: desktopProtocolError{
				Code: "bad_request", Message: "invalid json", Retryable: false,
			}})
			continue
		}
		select {
		case msgs <- msg:
		case <-ctx.Done():
			return
		}
	}
}

// pollLoop — поллинг-истина: просыпаемся по eventWake (PG LISTEN) или по
// тику, но не реже desktopEventPollWait.
func (s *desktopEventSession) pollLoop(ctx context.Context, polls chan<- struct{}) {
	for {
		if s.d.wake != nil {
			s.d.wake.Wait(ctx, "", desktopEventPollWait)
		} else {
			timer := time.NewTimer(desktopEventPollWait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return
			}
		}
		if ctx.Err() != nil {
			return
		}
		wakeSignal(polls)
	}
}

// handle обрабатывает одно сообщение клиента; false — сессию закрыть
// (version mismatch).
func (s *desktopEventSession) handle(ctx context.Context, msg desktopClientMessage) bool {
	switch msg.Type {
	case "hello":
		var req desktopHelloRequest
		if err := json.Unmarshal(msg.Payload, &req); err != nil {
			s.sendError(ctx, "bad_request", "invalid hello payload", false)
			return true
		}
		if req.ProtocolVersion != desktopProtocolVersion {
			s.sendError(ctx, "version_mismatch",
				fmt.Sprintf("server=%s, client=%s", desktopProtocolVersion, req.ProtocolVersion), false)
			s.close(websocket.StatusProtocolError, "protocol version mismatch")
			return false
		}
		s.send(ctx, desktopServerMessage{Type: "hello_ack", Payload: desktopHelloAck{
			ProtocolVersion: desktopProtocolVersion,
			SessionID:       s.sessionID,
			ResumeSupported: true,
		}})
		if req.LastEventCursor != "" {
			s.resume(ctx, req.LastEventCursor)
		}
		return true

	case "subscribe":
		var sub desktopSubscription
		if err := json.Unmarshal(msg.Payload, &sub); err != nil {
			s.sendError(ctx, "bad_request", "invalid subscribe payload", false)
			return true
		}
		s.topics = sub.Topics
		s.filters = desktopTopicFilters(sub.Topics)
		s.send(ctx, desktopServerMessage{Type: "subscribed", Payload: desktopSubscription{Topics: s.topics}})
		return true

	case "ack":
		var req struct {
			Cursor string `json:"cursor"`
		}
		if err := json.Unmarshal(msg.Payload, &req); err != nil {
			s.sendError(ctx, "bad_request", "invalid ack payload", false)
			return true
		}
		if req.Cursor != "" {
			s.lastAck = req.Cursor
			// Подтверждение двигает позицию только вперёд: прыжок вперёд —
			// норма (клиент подтвердил снимок state после gap), откат — нет.
			if _, err := observation.DecodeCursor(req.Cursor); err == nil {
				if !s.positioned || desktopCursorLess(s.position, req.Cursor) {
					s.position = req.Cursor
					s.positioned = true
				}
			}
		}
		return true

	case "resume":
		var req struct {
			FromCursor string `json:"from_cursor"`
		}
		if err := json.Unmarshal(msg.Payload, &req); err != nil {
			s.sendError(ctx, "bad_request", "invalid resume payload", false)
			return true
		}
		s.resume(ctx, req.FromCursor)
		return true

	case "ping":
		s.send(ctx, desktopServerMessage{Type: "pong"})
		return true

	default:
		s.sendError(ctx, "unknown_message", "unknown message type: "+msg.Type, false)
		return true
	}
}

// resume выставляет позицию чтения после курсора и сразу догоняет журнал.
// Невалидный курсор или retention-разрыв (курсор раньше живого начала
// журнала) → gap-пачка: клиент обязан перезапросить снимок состояния.
func (s *desktopEventSession) resume(ctx context.Context, from string) {
	if from == "" {
		from = s.lastAck
	}
	if from != "" {
		if _, err := observation.DecodeCursor(from); err != nil {
			s.sendGap(ctx)
			return
		}
		if head, ok, err := s.journalHead(ctx); err == nil && ok && desktopCursorLess(from, observation.EncodeCursor(head)) {
			s.sendGap(ctx)
			return
		}
	}
	s.position = from
	s.positioned = true
	s.drainJournal(ctx)
	s.flushPending(ctx)
}

// sendGap шлёт пустую пачку с флагом gap и ставит позицию на хвост журнала:
// клиент берёт тот же курсор из GET /v1/desktop/state и подтверждает ack.
func (s *desktopEventSession) sendGap(ctx context.Context) {
	cursor := s.d.eventCursor()
	if cursor == "" {
		cursor = s.position
	}
	s.send(ctx, desktopServerMessage{Type: "events", Payload: desktopEventBatch{
		Cursor: cursor,
		Events: []desktopEventEnvelope{},
		Gap:    true,
	}})
	s.position = cursor
	s.positioned = true
}

// drainJournal читает журнал строго после позиции в очередь доставки.
// Свежая сессия без курсора живёт с хвоста: история шлётся только явным
// resume (как в эталонном mock-сервере).
func (s *desktopEventSession) drainJournal(ctx context.Context) {
	if s.d.store == nil {
		return
	}
	reader, ok := s.d.store.(desktopJournalReader)
	if !ok {
		return
	}
	if !s.positioned {
		tail, found, err := reader.DesktopEventTail(ctx)
		if err != nil {
			s.d.log.Warn("desktop events: journal tail failed", "err", err)
			return
		}
		if found {
			s.position = observation.EncodeCursor(tail)
		}
		s.positioned = true
	}
	for read := 0; read < desktopEventCatchUpMax; {
		page := desktopEventCatchUpMax - read
		if page > desktopEventBatchMax*2 {
			page = desktopEventBatchMax * 2
		}
		rows, err := reader.ListDesktopEvents(ctx, desktopCursorTuple(s.position), nil, page)
		if err != nil {
			s.d.log.Warn("desktop events: journal read failed", "err", err)
			return
		}
		if len(rows) == 0 {
			return
		}
		for _, row := range rows {
			env := desktopEnvelopeFromEvent(row)
			// Журнал — истина для журнальных событий: доставляем всегда, но
			// помечаем event_id, чтобы bus-дубликат не прошёл второй раз.
			s.seen.mark(env.EventID)
			if s.visible(ctx, env) {
				s.pending = append(s.pending, desktopPendingEvent{
					env:     env,
					cursor:  observation.EncodeCursor(row),
					journal: true,
				})
			}
		}
		s.position = observation.EncodeCursor(rows[len(rows)-1])
		read += len(rows)
		if len(rows) < page {
			return
		}
	}
}

// journalHead — самое старое живое событие журнала (проверка retention).
func (s *desktopEventSession) journalHead(ctx context.Context) (workspace.DesktopStreamEvent, bool, error) {
	reader, ok := s.d.store.(desktopJournalReader)
	if !ok {
		return workspace.DesktopStreamEvent{}, false, nil
	}
	return reader.DesktopEventHead(ctx)
}

// acceptBus принимает синтетическое событие workos-шины: дедуп по event_id
// (повторный sweep или пересечение с журналом не доставляются дважды).
func (s *desktopEventSession) acceptBus(ctx context.Context, env desktopEventEnvelope) {
	if !s.seen.mark(env.EventID) {
		return
	}
	if !s.visible(ctx, env) {
		return
	}
	s.pending = append(s.pending, desktopPendingEvent{
		env:    env,
		cursor: desktopEnvelopeCursor(env),
	})
}

// flushPending отправляет накопленные события пачками (не по одному при
// burst). Курсор пачки — курсор последнего ЖУРНАЛЬного события; пачка только
// из bus-событий получает позицию журнала, чтобы подтверждение клиента ни в
// коем случае не откатило позицию чтения.
func (s *desktopEventSession) flushPending(ctx context.Context) {
	for len(s.pending) > 0 {
		size := len(s.pending)
		if size > desktopEventBatchMax {
			size = desktopEventBatchMax
		}
		chunk := s.pending[:size]
		s.pending = s.pending[size:]
		cursor := s.position
		events := make([]desktopEventEnvelope, 0, len(chunk))
		for _, item := range chunk {
			events = append(events, item.env)
			if item.journal {
				cursor = item.cursor
			}
		}
		s.send(ctx, desktopServerMessage{Type: "events", Payload: desktopEventBatch{
			Cursor: cursor,
			Events: events,
			Gap:    false,
		}})
	}
}

// visible — фильтр доставки: темы-типы, проекты principal'а (per-topic
// проверка проектов), задачи по видимости владельца (WorkTaskFilter.where:
// owner, creator or participant) и self-scope событий desktop по data.user_id.
func (s *desktopEventSession) visible(ctx context.Context, env desktopEventEnvelope) bool {
	if !desktopTypeMatches(env.EventType, s.filters) {
		return false
	}
	if project := env.Context.Project; project != "" && !s.allProjects && !s.allowedProject[project] {
		return false
	}
	if task := env.Context.Task; task != "" && !s.taskVisible(ctx, task) {
		return false
	}
	if userID, ok := env.Data["user_id"].(string); ok && userID != "" && userID != s.userID {
		return false
	}
	return true
}

// taskVisible — видима ли задача пользователю сессии (owner/creator/
// participant); несуществующая задача (harness-id чужого контура) не
// доказывает скрытность — событие доставляется.
func (s *desktopEventSession) taskVisible(ctx context.Context, taskID string) bool {
	if cached, ok := s.taskVis[taskID]; ok && time.Since(cached.at) < 30*time.Second {
		return cached.visible
	}
	visible := true
	task, err := s.d.store.GetWorkTask(ctx, taskID)
	if err == nil && task != nil {
		visible = task.OwnerID == s.userID || task.CreatedBy == s.userID
		if !visible {
			if lister, ok := s.d.store.(desktopTaskParticipantLister); ok {
				participants, pErr := lister.ListWorkTaskParticipants(ctx, taskID)
				if pErr == nil {
					for _, participant := range participants {
						if participant.UserID == s.userID {
							visible = true
							break
						}
					}
				}
			}
		}
	}
	if len(s.taskVis) > 512 {
		s.taskVis = map[string]desktopVisEntry{}
	}
	s.taskVis[taskID] = desktopVisEntry{visible: visible, at: time.Now()}
	return visible
}

// send — одна запись в сокет; все записи сессии сериализованы writeMu
// (основной цикл и readLoop пишут из разных горутин).
func (s *desktopEventSession) send(ctx context.Context, msg desktopServerMessage) {
	encoded, err := json.Marshal(msg)
	if err != nil {
		s.d.log.Warn("desktop events: marshal failed", "type", msg.Type, "err", err)
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.conn.Write(ctx, websocket.MessageText, encoded); err != nil {
		s.d.log.Warn("desktop events: write failed", "type", msg.Type, "err", err)
		return
	}
	s.lastWrite = time.Now()
}

// close отправляет close-фрейм (под writeMu — как и все записи).
func (s *desktopEventSession) close(code websocket.StatusCode, reason string) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.conn.Close(code, reason)
}

func (s *desktopEventSession) idleFor() time.Duration {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return time.Since(s.lastWrite)
}

func (s *desktopEventSession) touchWrite() {
	s.writeMu.Lock()
	s.lastWrite = time.Now()
	s.writeMu.Unlock()
}

func (s *desktopEventSession) sendError(ctx context.Context, code, message string, retryable bool) {
	s.send(ctx, desktopServerMessage{Type: "error", Payload: desktopProtocolError{
		Code: code, Message: message, Retryable: retryable,
	}})
}

// ---------------------------------------------------------------------------
// Темы → фильтры типов событий
// ---------------------------------------------------------------------------

// desktopTopicTypes — наборы подписки (protocol::events Subscription):
// personal: task.*; calendar: calendar.*; workspaces: project.*, saga.*,
// supervisor.*; agents: agent.*, run.*, tool.*, model.*; hitl: human.*,
// approval.*, hitl.*; execution: execution.* + tool.started/completed/failed.
var desktopTopicTypes = map[string][]string{
	"personal":   {"task."},
	"calendar":   {"calendar."},
	"workspaces": {"project.", "saga.", "supervisor."},
	"agents":     {"agent.", "run.", "tool.", "model."},
	"hitl":       {"human.", "approval.", "hitl."},
	"execution":  {"execution.", "tool.started", "tool.completed", "tool.failed"},
}

// desktopTopicFilters собирает фильтры типов по темам. nil — без фильтра
// (пустая подписка = все события, как в эталоне); пустой непустой список —
// только неизвестные темы — не совпадает ничего.
func desktopTopicFilters(topics []string) []string {
	if len(topics) == 0 {
		return nil
	}
	filters := []string{}
	for _, topic := range topics {
		filters = append(filters, desktopTopicTypes[topic]...)
	}
	return filters
}

// desktopTypeMatches: префикс "task." — семейство, "tool.started" — точное имя.
func desktopTypeMatches(eventType string, filters []string) bool {
	if filters == nil {
		return true
	}
	for _, filter := range filters {
		if strings.HasSuffix(filter, ".") {
			if strings.HasPrefix(eventType, filter) {
				return true
			}
		} else if eventType == filter {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Конверт и курсоры
// ---------------------------------------------------------------------------

// desktopEnvelopeFromEvent — конверт журнала temporality.event/1 →
// конверт протокола Desktop (Schema→version, Type→event_type,
// Source.Integration→kind, Actor.ID→actor, ParentEventID→causation_id).
func desktopEnvelopeFromEvent(ev observation.Event) desktopEventEnvelope {
	env := desktopEventEnvelope{
		Version:    ev.Schema,
		EventID:    ev.EventID,
		EventType:  ev.Type,
		OccurredAt: ev.OccurredAt,
		Source: desktopEventSource{
			ID:      ev.Source.ID,
			Kind:    ev.Source.Integration,
			Version: ev.Source.Version,
		},
		Context: desktopEventContext{
			Project:       ev.Context.Project,
			Run:           ev.Context.Run,
			Task:          ev.Context.Task,
			Actor:         ev.Context.Actor.ID,
			ParentEventID: ev.Context.ParentEventID,
		},
		CausationID: ev.Context.ParentEventID,
		Data:        ev.Data,
		Evidence:    []desktopEvidenceRef{},
	}
	if !ev.ReceivedAt.IsZero() {
		receivedAt := ev.ReceivedAt.UTC()
		env.ReceivedAt = &receivedAt
	}
	if env.Data == nil {
		env.Data = map[string]any{}
	}
	for _, evidence := range ev.Evidence {
		env.Evidence = append(env.Evidence, desktopEvidenceRef{
			EvidenceID: evidence.Ref,
			Kind:       evidence.Type,
		})
	}
	return env
}

// desktopEnvelopeCursor — позиция события в кортеже журнала (для ack/resume).
func desktopEnvelopeCursor(env desktopEventEnvelope) string {
	receivedAt := env.OccurredAt
	if env.ReceivedAt != nil {
		receivedAt = *env.ReceivedAt
	}
	return observation.EncodeCursor(observation.Event{
		OccurredAt: env.OccurredAt,
		ReceivedAt: receivedAt,
		Source:     observation.Source{ID: env.Source.ID},
		EventID:    env.EventID,
	})
}

// desktopCursorTuple — кортеж позиции для SQL-чтения (RFC3339Nano). Пустой
// курсор — нулевой кортеж (чтение с начала).
func desktopCursorTuple(value string) [4]string {
	cursor, err := observation.DecodeCursor(value)
	if err != nil || cursor == nil {
		return [4]string{}
	}
	return [4]string{
		cursor.OccurredAt.UTC().Format(time.RFC3339Nano),
		cursor.ReceivedAt.UTC().Format(time.RFC3339Nano),
		cursor.SourceID,
		cursor.EventID,
	}
}

// desktopTupleCursor — обратное преобразование (для сравнений и фейков).
func desktopTupleCursor(tuple [4]string) string {
	if tuple == [4]string{} {
		return ""
	}
	occurredAt, _ := time.Parse(time.RFC3339Nano, tuple[0])
	receivedAt, _ := time.Parse(time.RFC3339Nano, tuple[1])
	return observation.EncodeCursor(observation.Event{
		OccurredAt: occurredAt,
		ReceivedAt: receivedAt,
		Source:     observation.Source{ID: tuple[2]},
		EventID:    tuple[3],
	})
}

// desktopCursorLess — строго раньше по кортежу (occurred_at, received_at,
// source_id, event_id). Невалидный курсор не меньше ничего.
func desktopCursorLess(a, b string) bool {
	cursorA, errA := observation.DecodeCursor(a)
	cursorB, errB := observation.DecodeCursor(b)
	if errA != nil || errB != nil || cursorA == nil || cursorB == nil {
		return false
	}
	if !cursorA.OccurredAt.Equal(cursorB.OccurredAt) {
		return cursorA.OccurredAt.Before(cursorB.OccurredAt)
	}
	if !cursorA.ReceivedAt.Equal(cursorB.ReceivedAt) {
		return cursorA.ReceivedAt.Before(cursorB.ReceivedAt)
	}
	if cursorA.SourceID != cursorB.SourceID {
		return cursorA.SourceID < cursorB.SourceID
	}
	return cursorA.EventID < cursorB.EventID
}

// ---------------------------------------------------------------------------
// Дедуп-память сессии
// ---------------------------------------------------------------------------

// desktopSeenSet — ограниченная память доставленных event_id (дедуп bus↔журнал
// и повторных публикаций bus).
type desktopSeenSet struct {
	mu    sync.Mutex
	cap   int
	keys  map[string]struct{}
	order []string
}

func newDesktopSeenSet(capacity int) *desktopSeenSet {
	return &desktopSeenSet{cap: capacity, keys: make(map[string]struct{}, capacity)}
}

// mark помечает event_id; false — уже встречался.
func (s *desktopSeenSet) mark(eventID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.keys[eventID]; exists {
		return false
	}
	s.keys[eventID] = struct{}{}
	s.order = append(s.order, eventID)
	for len(s.order) > s.cap {
		delete(s.keys, s.order[0])
		s.order = s.order[1:]
	}
	return true
}

// eventCursor — курсор последнего события в снимке: хвост журнала (клиент
// после gap берёт его из GET /v1/desktop/state). Позиция резюмирования —
// глобальный хвост: видимость фильтруется при доставке, а хвост гарантирует
// пропуск только уже «в снимке» событий. "" — журнал недоступен/пуст.
func (d *desktopAPI) eventCursor() string {
	reader, ok := d.store.(desktopJournalReader)
	if !ok {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tail, found, err := reader.DesktopEventTail(ctx)
	if err != nil || !found {
		return ""
	}
	return observation.EncodeCursor(tail)
}
