package main

// Тесты уведомлений Desktop-протокола (§13): фид поверх buildNotifications с
// read-state (идемпотентность, изоляция пользователей), настройки (§13.3: DND,
// минимальный класс, per-origin), снимок /v1/desktop/state.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// desktopNotifyTestStore — desktopTestStore + полная поверхность workOSStore
// (buildNotifications) + read-state и настройки уведомлений.
type desktopNotifyTestStore struct {
	*desktopTestStore
	mu       sync.Mutex
	read     map[string]map[string]time.Time
	settings map[string]workspace.NotificationSettings
}

var _ desktopStore = (*desktopNotifyTestStore)(nil)

// GetWorkSession — рабочая сессия (§12 этап 1): фейк отвечает «не найдено»,
// git-активность сессии в этих тестах не проверяется.
func (*desktopNotifyTestStore) GetWorkSession(context.Context, string) (*workspace.WorkSession, error) {
	return nil, workspace.ErrNotFound
}
var _ workOSStore = (*desktopNotifyTestStore)(nil)
var _ desktopNotifyStateStore = (*desktopNotifyTestStore)(nil)

func newDesktopNotifyTestStore() *desktopNotifyTestStore {
	return &desktopNotifyTestStore{
		desktopTestStore: newDesktopTestStore(),
		read:             map[string]map[string]time.Time{},
		settings:         map[string]workspace.NotificationSettings{},
	}
}

func (s *desktopNotifyTestStore) MarkNotificationsRead(_ context.Context, userID string, keys []string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.read[userID] == nil {
		s.read[userID] = map[string]time.Time{}
	}
	for _, key := range keys {
		if _, exists := s.read[userID][key]; !exists {
			s.read[userID][key] = at
		}
	}
	return nil
}

func (s *desktopNotifyTestStore) ListNotificationReadKeys(_ context.Context, userID string, keys []string) (map[string]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]bool{}
	for _, key := range keys {
		if _, read := s.read[userID][key]; read {
			out[key] = true
		}
	}
	return out, nil
}

func (s *desktopNotifyTestStore) GetNotificationSettings(_ context.Context, userID string) (workspace.NotificationSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings, ok := s.settings[userID]
	if !ok {
		return workspace.NotificationSettings{UserID: userID, PerOrigin: map[string]bool{}}, nil
	}
	return settings, nil
}

func (s *desktopNotifyTestStore) PutNotificationSettings(_ context.Context, userID string, settings workspace.NotificationSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings.UserID = userID
	s.settings[userID] = settings
	return nil
}

// readAt — зафиксированное время первой отметки ключа (идемпотентность).
func (s *desktopNotifyTestStore) readAt(userID, key string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.read[userID][key]
	return at, ok
}

// ---- заглушки полной поверхности workOSStore поверх desktopTestStore ----

func (s *desktopNotifyTestStore) DeleteWorkTask(_ context.Context, _ string) error { return nil }
func (s *desktopNotifyTestStore) CountWorkTasks(_ context.Context, _ workspace.WorkTaskFilter) (int, error) {
	return 0, nil
}
func (s *desktopNotifyTestStore) ListWorkTaskParticipants(_ context.Context, _ string) ([]workspace.WorkTaskParticipant, error) {
	return nil, nil
}
func (s *desktopNotifyTestStore) AddWorkTaskParticipant(_ context.Context, _ *workspace.WorkTaskParticipant) error {
	return nil
}
func (s *desktopNotifyTestStore) RemoveWorkTaskParticipant(_ context.Context, _, _, _ string) error {
	return nil
}
func (s *desktopNotifyTestStore) ListWorkTaskDependencies(_ context.Context, _ string) ([]workspace.WorkTaskDependency, error) {
	return nil, nil
}
func (s *desktopNotifyTestStore) AddWorkTaskDependency(_ context.Context, _ *workspace.WorkTaskDependency) error {
	return nil
}
func (s *desktopNotifyTestStore) RemoveWorkTaskDependency(_ context.Context, _, _, _ string) error {
	return nil
}
func (s *desktopNotifyTestStore) CreateWorkProject(_ context.Context, _ *workspace.WorkProject) error {
	return nil
}
func (s *desktopNotifyTestStore) UpdateWorkProject(_ context.Context, _ *workspace.WorkProject) error {
	return nil
}
func (s *desktopNotifyTestStore) ListWorkTaskTags(_ context.Context, _ string) ([]workspace.ArtifactTagCount, error) {
	return nil, nil
}
func (s *desktopNotifyTestStore) DeleteWorkTaskBlocks(_ context.Context, _ string) error { return nil }
func (s *desktopNotifyTestStore) GetProject(_ context.Context, _ string) (workspace.Project, error) {
	return workspace.Project{}, workspace.ErrNotFound
}
func (s *desktopNotifyTestStore) ListRuns(_ context.Context, _ string) ([]workspace.Run, error) {
	return nil, nil
}

// newDesktopNotifyTestServer — сервер с state- и notify-роутами.
func newDesktopNotifyTestServer(t *testing.T, store *desktopNotifyTestStore) *desktopTestServer {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nalicetoken:alice:operator:*\nbobtoken:bob:operator:*")
	require.NoError(t, err)
	outbox := &desktopTestOutbox{}
	d := &desktopAPI{
		store:  store,
		events: outbox,
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	d.nodes.init()
	mux := http.NewServeMux()
	d.registerDesktopStateRoutes(mux, gate)
	d.registerDesktopNotifyRoutes(mux, gate)
	server := &desktopTestServer{
		Server: httptest.NewServer(gate.Authenticate(mux)),
		api:    d,
		outbox: outbox,
	}
	t.Cleanup(server.Close)
	return server
}

// desktopNotifySeedReviewTask — задача, дающая запись review_ready в фиде.
func desktopNotifySeedReviewTask(t *testing.T, store *desktopNotifyTestStore, taskID string) {
	t.Helper()
	now := time.Now().UTC()
	store.workTasks[taskID] = &workspace.WorkTask{
		ID: taskID, Title: "Отчёт за неделю готов", Status: workspace.WorkStatusReview,
		Priority: "medium", OwnerID: "alice", CreatedBy: "alice", Tags: []string{},
		CreatedAt: now, UpdatedAt: now,
	}
}

func desktopNotifyCollect(t *testing.T, server *desktopTestServer, userID string) []desktopNotification {
	t.Helper()
	items, err := server.api.collectNotifications(context.Background(), userID)
	require.NoError(t, err)
	return items
}

func TestDesktopNotifyFeedOverlaysReadState(t *testing.T) {
	store := newDesktopNotifyTestStore()
	server := newDesktopNotifyTestServer(t, store)
	desktopNotifySeedReviewTask(t, store, "t-review")

	items := desktopNotifyCollect(t, server, "alice")
	require.Len(t, items, 1)
	item := items[0]
	require.Equal(t, "review_ready:t-review", item.ID, "ключ read-state стабилен")
	require.Equal(t, "attention", item.Class)
	require.Equal(t, "high", item.Priority)
	require.Equal(t, "Задача готова к проверке", item.Title)
	require.Equal(t, "Отчёт за неделю готов", item.Body)
	require.Equal(t, "/tasks/t-review", item.ActionRoute)
	require.Equal(t, "review_ready", item.GroupKey)
	require.Equal(t, "workspace", item.Origin)
	require.False(t, item.Read)

	// Помеченная прочитанной запись остаётся в фиде с read=true.
	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/notifications/read",
		`{"keys":["review_ready:t-review"]}`)
	require.Equal(t, 200, status, body)

	items = desktopNotifyCollect(t, server, "alice")
	require.Len(t, items, 1)
	require.True(t, items[0].Read)

	// Другой пользователь ключ не читал: read-state персонален.
	_, read := store.readAt("bob", "review_ready:t-review")
	require.False(t, read)
}

func TestDesktopNotifyReadIsIdempotent(t *testing.T) {
	store := newDesktopNotifyTestStore()
	server := newDesktopNotifyTestServer(t, store)

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/notifications/read",
		`{"keys":["proposal:1","proposal:1","delegation_offer:2"]}`)
	require.Equal(t, 200, status, body)
	var first struct {
		Keys []string `json:"keys"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &first))
	require.Equal(t, []string{"proposal:1", "delegation_offer:2"}, first.Keys, "ключи дедуплицируются")
	firstAt, ok := store.readAt("alice", "proposal:1")
	require.True(t, ok)

	// Повторная отметка ничего не меняет: read_at первой фиксации.
	status, body = desktopPost(t, server, "alicetoken", "/v1/desktop/notifications/read",
		`{"keys":["proposal:1"]}`)
	require.Equal(t, 200, status, body)
	secondAt, ok := store.readAt("alice", "proposal:1")
	require.True(t, ok)
	require.True(t, firstAt.Equal(secondAt), "read_at не переписывается")
	require.Len(t, store.read["alice"], 2)

	// Пустой и невалидный список ключей отклоняются.
	status, _ = desktopPost(t, server, "alicetoken", "/v1/desktop/notifications/read", `{"keys":[]}`)
	require.Equal(t, 422, status)
	status, _ = desktopPost(t, server, "alicetoken", "/v1/desktop/notifications/read", `{"keys":[""]}`)
	require.Equal(t, 422, status)
}

func TestDesktopNotifyReadIsUserScoped(t *testing.T) {
	store := newDesktopNotifyTestStore()
	server := newDesktopNotifyTestServer(t, store)

	status, _ := desktopPost(t, server, "alicetoken", "/v1/desktop/notifications/read", `{"keys":["proposal:1"]}`)
	require.Equal(t, 200, status)

	// Bob не видит и не может переписать read-state alice.
	_, ok := store.readAt("alice", "proposal:1")
	require.True(t, ok)
	_, ok = store.readAt("bob", "proposal:1")
	require.False(t, ok)

	status, _ = desktopPost(t, server, "bobtoken", "/v1/desktop/notifications/read", `{"keys":["proposal:1"]}`)
	require.Equal(t, 200, status)
	_, ok = store.readAt("bob", "proposal:1")
	require.True(t, ok)
	require.Len(t, store.read, 2, "read-state пользователей независим")
}

func TestDesktopNotifySettingsRoundTrip(t *testing.T) {
	store := newDesktopNotifyTestStore()
	server := newDesktopNotifyTestServer(t, store)

	// Без строки настроек — значения по умолчанию.
	status, body := desktopGet(t, server, "alicetoken", "/v1/desktop/notifications/settings")
	require.Equal(t, 200, status, body)
	var payload struct {
		Settings desktopNotificationSettings `json:"settings"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.False(t, payload.Settings.DoNotDisturb)
	require.Empty(t, payload.Settings.MinNativeClass)
	require.Empty(t, payload.Settings.PerOrigin)

	// Сохранение (обёртка protocol::api) и повторное чтение.
	status, body = desktopTestRequest(t, server, http.MethodPut, "alicetoken",
		"/v1/desktop/notifications/settings",
		`{"settings":{"do_not_disturb":true,"min_native_class":"attention","per_origin":[["agent-1",false],["ws-1",true]]}}`)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.True(t, payload.Settings.DoNotDisturb)
	require.Equal(t, "attention", payload.Settings.MinNativeClass)
	require.Equal(t, []desktopOriginPair{
		{Origin: "agent-1", Enabled: false},
		{Origin: "ws-1", Enabled: true},
	}, payload.Settings.PerOrigin, "пары источников в каноническом порядке")

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/notifications/settings")
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.True(t, payload.Settings.DoNotDisturb)

	// Настройки персональны.
	status, body = desktopGet(t, server, "bobtoken", "/v1/desktop/notifications/settings")
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.False(t, payload.Settings.DoNotDisturb)
	require.Empty(t, payload.Settings.PerOrigin)
}

func TestDesktopNotifySettingsValidation(t *testing.T) {
	store := newDesktopNotifyTestStore()
	server := newDesktopNotifyTestServer(t, store)

	// Плоское тело тоже принимается.
	status, body := desktopTestRequest(t, server, http.MethodPut, "alicetoken",
		"/v1/desktop/notifications/settings", `{"do_not_disturb":false,"min_native_class":"critical","per_origin":[]}`)
	require.Equal(t, 200, status, body)

	// Неизвестный класс и пустой источник отклоняются.
	status, body = desktopTestRequest(t, server, http.MethodPut, "alicetoken",
		"/v1/desktop/notifications/settings", `{"min_native_class":"loud","per_origin":[]}`)
	require.Equal(t, 422, status, body)
	status, body = desktopTestRequest(t, server, http.MethodPut, "alicetoken",
		"/v1/desktop/notifications/settings", `{"min_native_class":"","per_origin":[["",true]]}`)
	require.Equal(t, 422, status, body)

	// Невалидная пара источника.
	status, _ = desktopTestRequest(t, server, http.MethodPut, "alicetoken",
		"/v1/desktop/notifications/settings", `{"min_native_class":"","per_origin":[["agent-1"]]}`)
	require.Equal(t, 400, status)
}

func TestDesktopStateSnapshotCarriesNotifications(t *testing.T) {
	store := newDesktopNotifyTestStore()
	server := newDesktopNotifyTestServer(t, store)
	desktopNotifySeedReviewTask(t, store, "t-review")

	status, body := desktopPost(t, server, "alicetoken", "/v1/desktop/notifications/read",
		`{"keys":["review_ready:t-review"]}`)
	require.Equal(t, 200, status, body)

	status, body = desktopGet(t, server, "alicetoken", "/v1/desktop/state")
	require.Equal(t, 200, status, body)
	var snapshot desktopStateSnapshot
	require.NoError(t, json.Unmarshal([]byte(body), &snapshot))
	require.Len(t, snapshot.Notifications, 1)
	require.Equal(t, "review_ready:t-review", snapshot.Notifications[0].ID)
	require.True(t, snapshot.Notifications[0].Read, "read-state наложен на снимок")
}
