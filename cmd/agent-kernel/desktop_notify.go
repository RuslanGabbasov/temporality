package main

// Уведомления Desktop-протокола (§13): производный фид поверх workNotification
// (buildNotifications в workos.go) плюс персистентное состояние поверх
// desktop_notification_read и настройки пользователя поверх
// desktop_notification_settings (§13.3: Focus/DND, минимальный класс,
// переопределения по источникам агент/workspace/supervisor).
//
// Фид производный: «прочитано» — единственная персистентная часть, ключ
// записи = workNotification.ID (стабильный, поэтому идемпотентен).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/workspace"
)

// desktopNotifyStateStore — поверхность read-state и настроек уведомлений
// (workspace/desktopmandate.go); опциональна, как и прочие расширения
// desktopStore.
type desktopNotifyStateStore interface {
	MarkNotificationsRead(ctx context.Context, userID string, keys []string, at time.Time) error
	ListNotificationReadKeys(ctx context.Context, userID string, keys []string) (map[string]bool, error)
	GetNotificationSettings(ctx context.Context, userID string) (workspace.NotificationSettings, error)
	PutNotificationSettings(ctx context.Context, userID string, settings workspace.NotificationSettings) error
}

var _ desktopNotifyStateStore = (*workspace.Store)(nil)

// collectNotifications собирает фид для снимка /v1/desktop/state: производный
// фид workos плюс read-state (read = ключ есть в desktop_notification_read).
// Без поверхности read-state фид остаётся полностью непрочитанным.
func (d *desktopAPI) collectNotifications(ctx context.Context, userID string) ([]desktopNotification, error) {
	now := time.Now().UTC()
	feed := d.notificationFeed(ctx, userID, now)
	keys := make([]string, 0, len(feed))
	for _, n := range feed {
		keys = append(keys, n.ID)
	}
	read := map[string]bool{}
	if state, ok := d.store.(desktopNotifyStateStore); ok {
		var err error
		read, err = state.ListNotificationReadKeys(ctx, userID, keys)
		if err != nil {
			return nil, err
		}
	}
	out := make([]desktopNotification, 0, len(feed))
	for _, n := range feed {
		out = append(out, desktopNotificationFrom(n, read[n.ID]))
	}
	return out, nil
}

// notificationFeed — тот же производный фид, что и GET
// /v1/dashboard/notifications: workos.buildNotifications поверх того же
// хранилища. Требует полной поверхности workOSStore; при её отсутствии фид пуст.
func (d *desktopAPI) notificationFeed(ctx context.Context, userID string, now time.Time) []workNotification {
	ws, ok := d.store.(workOSStore)
	if !ok {
		return nil
	}
	return (&workOSRoutes{store: ws, log: d.log}).buildNotifications(ctx, userID, now)
}

// desktopNotificationFrom проецирует workNotification в запись протокола
// (классы §13.2, приоритеты, источник и переход к операции §13.3).
func desktopNotificationFrom(n workNotification, read bool) desktopNotification {
	var class, priority, origin string
	switch n.Kind {
	case "overdue":
		class, priority, origin = "critical", "urgent", "workspace"
	case "review_ready":
		class, priority, origin = "attention", "high", "workspace"
	case "delegation_offer":
		class, priority, origin = "attention", "high", "supervisor"
	case "proposal":
		class, priority, origin = "informational", "normal", "supervisor"
	case "delegation_result", "unblocked":
		class, priority, origin = "progress", "normal", "workspace"
	default:
		class, priority, origin = "informational", "normal", "workspace"
	}
	actionRoute := ""
	switch {
	case n.TaskID != "":
		actionRoute = "/tasks/" + n.TaskID
	case n.ItemID != "":
		actionRoute = "/inbox/" + n.ItemID
	}
	return desktopNotification{
		ID: n.ID, Class: class, Priority: priority,
		Title: n.Title, Body: n.Text, CreatedAt: n.CreatedAt,
		ActionRoute: actionRoute, GroupKey: n.Kind,
		Read: read, Origin: origin,
	}
}

// desktopNotificationSettings — настройки уведомлений (§13.3,
// protocol::NotificationSettings): per_origin на проводе пары [origin, enabled].
type desktopNotificationSettings struct {
	DoNotDisturb   bool                `json:"do_not_disturb"`
	MinNativeClass string              `json:"min_native_class"`
	PerOrigin      []desktopOriginPair `json:"per_origin"`
}

// desktopOriginPair — переопределение по источнику: пара [origin, enabled].
type desktopOriginPair struct {
	Origin  string `json:"origin"`
	Enabled bool   `json:"enabled"`
}

func (p desktopOriginPair) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{p.Origin, p.Enabled})
}

func (p *desktopOriginPair) UnmarshalJSON(data []byte) error {
	var pair []any
	if err := json.Unmarshal(data, &pair); err != nil || len(pair) != 2 {
		return errors.New("per_origin entries must be [origin, enabled] pairs")
	}
	origin, ok := pair[0].(string)
	if !ok {
		return errors.New("per_origin origin must be a string")
	}
	enabled, ok := pair[1].(bool)
	if !ok {
		return errors.New("per_origin enabled must be a boolean")
	}
	*p = desktopOriginPair{Origin: origin, Enabled: enabled}
	return nil
}

// desktopNotificationClasses — классы уведомлений (§13.2, snake_case).
var desktopNotificationClasses = map[string]bool{
	"informational": true, "progress": true, "success": true,
	"attention": true, "critical": true, "runtime": true,
}

func (d *desktopAPI) registerDesktopNotifyRoutes(mux *http.ServeMux, gate *controlplane.Gate) {
	// Пометить прочитанными (идемпотентно). Self-scope: только свой read-state.
	mux.HandleFunc("POST /v1/desktop/notifications/read", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		var body struct {
			Keys []string `json:"keys"`
		}
		if !decodeDesktopBody(w, req, &body) {
			return
		}
		keys := desktopUniqueStrings(body.Keys)
		if len(keys) == 0 {
			writeError(w, http.StatusUnprocessableEntity, errors.New("keys must be a non-empty list of notification ids"))
			return
		}
		state, ok := d.store.(desktopNotifyStateStore)
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("notification read-state storage is not available"))
			return
		}
		now := time.Now().UTC()
		if err := state.MarkNotificationsRead(req.Context(), userID, keys, now); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"keys": keys, "read_at": now})
	})

	// Настройки уведомлений (§13.3).
	mux.HandleFunc("GET /v1/desktop/notifications/settings", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		state, ok := d.store.(desktopNotifyStateStore)
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("notification settings storage is not available"))
			return
		}
		stored, err := state.GetNotificationSettings(req.Context(), userID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"settings": desktopNotificationSettingsFrom(stored)})
	})

	mux.HandleFunc("PUT /v1/desktop/notifications/settings", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID, ok := d.user(req)
		if !ok {
			writeError(w, http.StatusUnauthorized, errUnauthorized)
			return
		}
		settings, ok := decodeDesktopNotificationSettings(w, req)
		if !ok {
			return
		}
		if err := desktopValidateNotificationSettings(settings); err != nil {
			writeError(w, http.StatusUnprocessableEntity, err)
			return
		}
		state, ok := d.store.(desktopNotifyStateStore)
		if !ok {
			writeError(w, http.StatusInternalServerError, errors.New("notification settings storage is not available"))
			return
		}
		stored := desktopNotificationSettingsTo(userID, settings)
		if err := state.PutNotificationSettings(req.Context(), userID, stored); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"settings": desktopNotificationSettingsFrom(stored)})
	})
}

// decodeDesktopNotificationSettings принимает и плоское тело, и обёртку
// {settings: {...}} (protocol::api).
func decodeDesktopNotificationSettings(w http.ResponseWriter, req *http.Request) (desktopNotificationSettings, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1<<16))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return desktopNotificationSettings{}, false
	}
	var wrapped struct {
		Settings json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(body, &wrapped); err == nil && len(wrapped.Settings) > 0 {
		body = wrapped.Settings
	}
	var settings desktopNotificationSettings
	if err := json.Unmarshal(body, &settings); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return desktopNotificationSettings{}, false
	}
	return settings, true
}

func desktopValidateNotificationSettings(settings desktopNotificationSettings) error {
	if settings.MinNativeClass != "" && !desktopNotificationClasses[settings.MinNativeClass] {
		return errors.New("min_native_class must be informational, progress, success, attention, critical or runtime")
	}
	for _, pair := range settings.PerOrigin {
		if pair.Origin == "" {
			return errors.New("per_origin origin must not be empty")
		}
	}
	return nil
}

// desktopNotificationSettingsTo — провод → хранилище: пары источников
// сворачиваются в карту (последняя пара источника побеждает).
func desktopNotificationSettingsTo(userID string, settings desktopNotificationSettings) workspace.NotificationSettings {
	perOrigin := map[string]bool{}
	for _, pair := range settings.PerOrigin {
		perOrigin[pair.Origin] = pair.Enabled
	}
	return workspace.NotificationSettings{
		UserID:         userID,
		DoNotDisturb:   settings.DoNotDisturb,
		MinNativeClass: settings.MinNativeClass,
		PerOrigin:      perOrigin,
	}
}

// desktopNotificationSettingsFrom — хранилище → провод: пары источников в
// каноническом порядке (protocol::NotificationSettings).
func desktopNotificationSettingsFrom(stored workspace.NotificationSettings) desktopNotificationSettings {
	perOrigin := make([]desktopOriginPair, 0, len(stored.PerOrigin))
	for origin, enabled := range stored.PerOrigin {
		perOrigin = append(perOrigin, desktopOriginPair{Origin: origin, Enabled: enabled})
	}
	sort.Slice(perOrigin, func(i, j int) bool { return perOrigin[i].Origin < perOrigin[j].Origin })
	return desktopNotificationSettings{
		DoNotDisturb:   stored.DoNotDisturb,
		MinNativeClass: stored.MinNativeClass,
		PerOrigin:      perOrigin,
	}
}

func desktopUniqueStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}
