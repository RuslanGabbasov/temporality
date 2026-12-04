package main

// Tests for the calendar integration HTTP surface (audit §8.3): the
// fakeWorkOSStore pattern — an in-memory calendarStore, a real RBAC gate and
// httptest requests. Providers are injected fakes through the
// calendarProviderFactory seam, so no test ever touches the network and none
// depends on the kernel/calendar provider implementations.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/calendar"
	"github.com/temporality-project/temporality/workspace"
)

// fakeCalendarStore satisfies the calendar storage surface without a
// database: maps keyed by row id, the store's self-scope and COALESCE
// password semantics mirrored.
type fakeCalendarStore struct {
	mu sync.Mutex

	calendars map[string]*workspace.WorkspaceCalendar
	events    map[string][]workspace.WorkspaceCalendarEvent // by calendar id
	users     []workspace.User
	audits    []storedAudit

	replaces []fakeReplaceCall
	marks    []fakeMarkCall
}

type fakeReplaceCall struct {
	calendarID  string
	windowStart time.Time
	windowEnd   time.Time
	events      []workspace.WorkspaceCalendarEvent
}

type fakeMarkCall struct {
	id      string
	at      time.Time
	syncErr string
}

var _ calendarStore = (*fakeCalendarStore)(nil)

func newFakeCalendarStore() *fakeCalendarStore {
	return &fakeCalendarStore{
		calendars: map[string]*workspace.WorkspaceCalendar{},
		events:    map[string][]workspace.WorkspaceCalendarEvent{},
		users:     []workspace.User{{ID: "reader", Name: "Иван"}, {ID: "writer", Name: "Мария"}},
	}
}

func (f *fakeCalendarStore) CreateWorkspaceCalendar(_ context.Context, c *workspace.WorkspaceCalendar) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now().UTC()
	c.CreatedAt, c.UpdatedAt = now, now
	c.Provider = workspace.NormalizeCalendarProvider(c.Provider)
	c.AuthKind = workspace.NormalizeCalendarAuth(c.AuthKind)
	if c.SyncIntervalMinutes <= 0 {
		c.SyncIntervalMinutes = 15
	}
	if c.Timezone == "" {
		c.Timezone = "UTC"
	}
	if _, exists := f.calendars[c.ID]; exists {
		return workspace.ErrConflict
	}
	c.HasPassword = len(c.PasswordCiphertext) > 0
	copy := *c
	f.calendars[c.ID] = &copy
	return nil
}

func (f *fakeCalendarStore) GetWorkspaceCalendar(_ context.Context, userID, id string) (*workspace.WorkspaceCalendar, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.calendars[id]
	if !ok || c.UserID != userID {
		return nil, workspace.ErrNotFound
	}
	copy := *c
	copy.HasPassword = len(copy.PasswordCiphertext) > 0
	return &copy, nil
}

func (f *fakeCalendarStore) ListWorkspaceCalendars(_ context.Context, userID string) ([]workspace.WorkspaceCalendar, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkspaceCalendar{}
	for _, c := range f.calendars {
		if c.UserID != userID {
			continue
		}
		copy := *c
		copy.HasPassword = len(copy.PasswordCiphertext) > 0
		out = append(out, copy)
	}
	return out, nil
}

// UpdateWorkspaceCalendar mirrors the real COALESCE contract: nil ciphertext
// keeps the stored sealed bytes, a non-nil value (including empty = clear)
// overwrites them.
func (f *fakeCalendarStore) UpdateWorkspaceCalendar(_ context.Context, c *workspace.WorkspaceCalendar) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	stored, ok := f.calendars[c.ID]
	if !ok || stored.UserID != c.UserID {
		return workspace.ErrNotFound
	}
	c.UpdatedAt = time.Now().UTC()
	c.Provider = workspace.NormalizeCalendarProvider(c.Provider)
	c.AuthKind = workspace.NormalizeCalendarAuth(c.AuthKind)
	if c.PasswordCiphertext == nil {
		c.PasswordCiphertext, c.PasswordNonce = stored.PasswordCiphertext, stored.PasswordNonce
	}
	c.CreatedAt = stored.CreatedAt
	c.LastSyncAt, c.LastSyncError = stored.LastSyncAt, stored.LastSyncError
	c.HasPassword = len(c.PasswordCiphertext) > 0
	copy := *c
	f.calendars[c.ID] = &copy
	return nil
}

func (f *fakeCalendarStore) MarkWorkspaceCalendarSync(_ context.Context, id string, at time.Time, syncErr string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.calendars[id]
	if !ok {
		return workspace.ErrNotFound
	}
	c.LastSyncAt, c.LastSyncError = &at, syncErr
	f.marks = append(f.marks, fakeMarkCall{id: id, at: at, syncErr: syncErr})
	return nil
}

func (f *fakeCalendarStore) DeleteWorkspaceCalendar(_ context.Context, userID, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.calendars[id]
	if !ok || c.UserID != userID {
		return workspace.ErrNotFound
	}
	delete(f.calendars, id)
	delete(f.events, id)
	return nil
}

func (f *fakeCalendarStore) ReplaceWorkspaceCalendarEvents(_ context.Context, calendarID string, windowStart, windowEnd time.Time, events []workspace.WorkspaceCalendarEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.calendars[calendarID]; !ok {
		return workspace.ErrNotFound
	}
	kept := []workspace.WorkspaceCalendarEvent{}
	for _, e := range f.events[calendarID] {
		// The real store deletes by start_at inside the window.
		if e.Start.Before(windowStart) || !e.Start.Before(windowEnd) {
			kept = append(kept, e)
		}
	}
	for _, e := range events {
		if e.ID == "" {
			e.ID = workspace.CalendarEventID(calendarID, e.UID, e.Start)
		}
		kept = append(kept, e)
	}
	f.events[calendarID] = kept
	f.replaces = append(f.replaces, fakeReplaceCall{calendarID: calendarID, windowStart: windowStart, windowEnd: windowEnd, events: events})
	return nil
}

func (f *fakeCalendarStore) ListWorkspaceCalendarEvents(_ context.Context, userID string, from, to time.Time) ([]workspace.WorkspaceCalendarEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []workspace.WorkspaceCalendarEvent{}
	for id, rows := range f.events {
		c := f.calendars[id]
		if c == nil || c.UserID != userID || !c.Enabled {
			continue
		}
		for _, e := range rows {
			if e.Start.Before(to) && e.End.After(from) {
				out = append(out, e)
			}
		}
	}
	return out, nil
}

func (f *fakeCalendarStore) ListUsers(context.Context) ([]workspace.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]workspace.User{}, f.users...), nil
}

func (f *fakeCalendarStore) RecordAccessAudit(_ context.Context, actor, action, entityKind, entityID string, details map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audits = append(f.audits, storedAudit{actor: actor, action: action, entityKind: entityKind, entityID: entityID, details: details})
	return nil
}

// row returns the stored row directly (credential assertions only).
func (f *fakeCalendarStore) row(id string) *workspace.WorkspaceCalendar {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calendars[id]
}

// seedEvents drops cached occurrences without going through Replace.
func (f *fakeCalendarStore) seedEvents(calendarID string, events ...workspace.WorkspaceCalendarEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events[calendarID] = append(f.events[calendarID], events...)
}

// setLastSync forces the sync marker (throttle tests need a never-synced row
// again after a background sync landed).
func (f *fakeCalendarStore) setLastSync(id string, at *time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calendars[id].LastSyncAt = at
}

// fakeCalendarProvider is the injected provider: a canned fetch result and a
// record of the windows and configs it was called with.
type fakeCalendarProvider struct {
	mu      sync.Mutex
	events  []calendar.Event
	created []calendar.NewEvent
	err     error
	windows [][2]time.Time
	configs []calendar.Config
}

// CreateEvent lets the fake satisfy calendar.EventWriter structurally; the
// engine type-asserts the provider to that optional capability.
func (p *fakeCalendarProvider) CreateEvent(_ context.Context, ev calendar.NewEvent) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return "", p.err
	}
	p.created = append(p.created, ev)
	return "temporality-fake-" + ev.Title, nil
}

func (p *fakeCalendarProvider) Fetch(_ context.Context, from, to time.Time) ([]calendar.Event, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.windows = append(p.windows, [2]time.Time{from, to})
	if p.err != nil {
		return nil, p.err
	}
	return append([]calendar.Event{}, p.events...), nil
}

// fakeCalendarFactory records the configs and serves the canned provider.
type fakeCalendarFactory struct {
	provider   *fakeCalendarProvider
	factoryErr error
	configs    []calendar.Config
	mu         sync.Mutex
}

func (f *fakeCalendarFactory) make(cfg calendar.Config) (calendarProvider, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configs = append(f.configs, cfg)
	if f.factoryErr != nil {
		return nil, f.factoryErr
	}
	f.provider.mu.Lock()
	defer f.provider.mu.Unlock()
	f.provider.configs = append(f.provider.configs, cfg)
	return f.provider, nil
}

func testMasterKey() []byte {
	return bytes.Repeat([]byte{7}, 32)
}

// newCalendarServer wires the routes with a fake store and provider.
func newCalendarServer(t *testing.T, store calendarStore, masterKey []byte, factory *fakeCalendarFactory) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nwritertoken:writer:writer:*\nreaderwriter:reader:writer:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	registerCalendarRoutesWith(calendarRoutesDeps{
		mux: mux, gate: gate, store: store, masterKey: masterKey, factory: factory.make, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(func() { calendarSyncDefault.Store(nil) })
	return httptest.NewServer(gate.Authenticate(mux))
}

// ---- CRUD and self-scope (§8.3: чужой id = 404) ----

func TestCalendarCRUDSelfScope(t *testing.T) {
	store := newFakeCalendarStore()
	server := newCalendarServer(t, store, testMasterKey(), &fakeCalendarFactory{provider: &fakeCalendarProvider{}})
	defer server.Close()

	status, body := workPost(t, server, "writertoken", "/v1/dashboard/calendars",
		`{"name":"Рабочий","provider":"caldav","url":"https://cal.example/dav","username":"ivan"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Calendar workspace.WorkspaceCalendar `json:"calendar"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.True(t, strings.HasPrefix(created.Calendar.ID, "cal-"), created.Calendar.ID)
	require.Equal(t, "writer", created.Calendar.UserID)
	require.Equal(t, "caldav", created.Calendar.Provider)
	require.False(t, created.Calendar.HasPassword)

	// GET list: only the caller's own connections.
	status, body = workGet(t, server, "writertoken", "/v1/dashboard/calendars")
	require.Equal(t, 200, status, body)
	var list struct {
		Calendars []workspace.WorkspaceCalendar `json:"calendars"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Calendars, 1)

	// Foreign id is a 404 on every route — never a leak of existence.
	// (readerwriter = the OTHER user with a writer role, so the gate passes
	// and the handler's self-scope is what answers.)
	other := created.Calendar.ID
	status, body = workGet(t, server, "readertoken", "/v1/dashboard/calendars")
	require.Equal(t, 200, status)
	require.NotContains(t, body, other)
	status, _ = workPatch(t, server, "readerwriter", "/v1/dashboard/calendars/"+other, `{"name":"чужой"}`)
	require.Equal(t, 404, status)
	status, _ = workDelete(t, server, "readerwriter", "/v1/dashboard/calendars/"+other)
	require.Equal(t, 404, status)
	status, _ = workPost(t, server, "readerwriter", "/v1/dashboard/calendars/"+other+"/sync", "")
	require.Equal(t, 404, status)
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/calendars/"+other+"/test", "")
	require.Equal(t, 404, status)

	// Own PATCH and DELETE.
	status, body = workPatch(t, server, "writertoken", "/v1/dashboard/calendars/"+other,
		`{"name":"Рабочий календарь","enabled":false,"sync_interval_minutes":30}`)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.Equal(t, "Рабочий календарь", created.Calendar.Name)
	require.False(t, created.Calendar.Enabled)
	require.Equal(t, 30, created.Calendar.SyncIntervalMinutes)

	status, body = workDelete(t, server, "writertoken", "/v1/dashboard/calendars/"+other)
	require.Equal(t, 200, status, body)
	require.Contains(t, body, `"deleted":true`)
	// Deleted rows are gone: a second DELETE is a 404 and the list is empty.
	status, _ = workDelete(t, server, "writertoken", "/v1/dashboard/calendars/"+other)
	require.Equal(t, 404, status)
	status, body = workGet(t, server, "writertoken", "/v1/dashboard/calendars")
	require.Equal(t, 200, status)
	require.Contains(t, body, `"calendars":[]`)
}

// ---- credential semantics: seal / never echo / clear / no master key ----

func TestCalendarPasswordSealNeverEchoAndClear(t *testing.T) {
	store := newFakeCalendarStore()
	masterKey := testMasterKey()
	server := newCalendarServer(t, store, masterKey, &fakeCalendarFactory{provider: &fakeCalendarProvider{}})
	defer server.Close()

	status, body := workPost(t, server, "writertoken", "/v1/dashboard/calendars",
		`{"name":"Секретный","provider":"caldav","url":"https://cal.example/dav","password":"hunter2"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Calendar workspace.WorkspaceCalendar `json:"calendar"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	id := created.Calendar.ID

	// Never echoed: no plaintext, no sealed bytes — has_password only.
	require.NotContains(t, body, "hunter2")
	require.NotContains(t, body, "ciphertext")
	require.NotContains(t, body, "nonce")
	require.True(t, created.Calendar.HasPassword)

	// Sealed at rest, decryptable with the master key only.
	row := store.row(id)
	require.NotNil(t, row)
	require.NotEqual(t, "hunter2", string(row.PasswordCiphertext))
	plaintext, err := workspace.OpenSecret(masterKey, row.PasswordCiphertext, row.PasswordNonce)
	require.NoError(t, err)
	require.Equal(t, "hunter2", string(plaintext))

	// PATCH without a password keeps the stored credential.
	status, body = workPatch(t, server, "writertoken", "/v1/dashboard/calendars/"+id, `{"name":"Переименован"}`)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.True(t, created.Calendar.HasPassword)
	plaintext, err = workspace.OpenSecret(masterKey, store.row(id).PasswordCiphertext, store.row(id).PasswordNonce)
	require.NoError(t, err)
	require.Equal(t, "hunter2", string(plaintext))

	// PATCH with a new password re-seals it.
	status, body = workPatch(t, server, "writertoken", "/v1/dashboard/calendars/"+id, `{"password":"new-pass"}`)
	require.Equal(t, 200, status, body)
	require.NotContains(t, body, "new-pass")
	plaintext, err = workspace.OpenSecret(masterKey, store.row(id).PasswordCiphertext, store.row(id).PasswordNonce)
	require.NoError(t, err)
	require.Equal(t, "new-pass", string(plaintext))

	// PATCH password:"" clears the stored credential.
	status, body = workPatch(t, server, "writertoken", "/v1/dashboard/calendars/"+id, `{"password":""}`)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.False(t, created.Calendar.HasPassword)
	require.Empty(t, store.row(id).PasswordCiphertext)
}

func TestCalendarPasswordRequiresMasterKey(t *testing.T) {
	store := newFakeCalendarStore()
	server := newCalendarServer(t, store, nil, &fakeCalendarFactory{provider: &fakeCalendarProvider{}})
	defer server.Close()

	// A password without the master key is an actionable 422.
	status, body := workPost(t, server, "writertoken", "/v1/dashboard/calendars",
		`{"name":"С паролем","provider":"caldav","url":"https://cal.example/dav","password":"hunter2"}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "KERNEL_SECRET_MASTER_KEY")
	require.Contains(t, body, "укажите")

	// An ICS subscription without credentials works without the key.
	status, body = workPost(t, server, "writertoken", "/v1/dashboard/calendars",
		`{"name":"Подписка","provider":"ics","url":"https://cal.example/feed.ics"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Calendar workspace.WorkspaceCalendar `json:"calendar"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.Equal(t, "ics", created.Calendar.Provider)

	// PATCH to add a password fails the same way and stores nothing.
	status, body = workPatch(t, server, "writertoken", "/v1/dashboard/calendars/"+created.Calendar.ID,
		`{"password":"hunter2"}`)
	require.Equal(t, 422, status, body)
	require.Contains(t, body, "KERNEL_SECRET_MASTER_KEY")
	require.False(t, store.row(created.Calendar.ID).HasPassword)
}

// ---- validation: required fields and interval clamping ----

func TestCalendarValidationAndIntervalClamping(t *testing.T) {
	store := newFakeCalendarStore()
	server := newCalendarServer(t, store, testMasterKey(), &fakeCalendarFactory{provider: &fakeCalendarProvider{}})
	defer server.Close()

	status, body := workPost(t, server, "writertoken", "/v1/dashboard/calendars", `{"url":"https://cal.example/dav"}`)
	require.Equal(t, 422, status, body)
	status, body = workPost(t, server, "writertoken", "/v1/dashboard/calendars", `{"name":"Без URL"}`)
	require.Equal(t, 422, status, body)
	status, _ = workPost(t, server, "writertoken", "/v1/dashboard/calendars", `{"name":"  ","url":"https://cal.example/dav"}`)
	require.Equal(t, 422, status)

	// Provider normalization folds aliases.
	status, body = workPost(t, server, "writertoken", "/v1/dashboard/calendars",
		`{"name":"Обмен","provider":"exchange","url":"https://mail.example/ews"}`)
	require.Equal(t, 201, status, body)
	var created struct {
		Calendar workspace.WorkspaceCalendar `json:"calendar"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.Equal(t, "ews", created.Calendar.Provider)
	require.Equal(t, 15, created.Calendar.SyncIntervalMinutes) // store default when absent

	// Clamped to 5..1440.
	status, body = workPost(t, server, "writertoken", "/v1/dashboard/calendars",
		`{"name":"Часто","url":"https://cal.example/a","sync_interval_minutes":1}`)
	require.Equal(t, 201, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.Equal(t, 5, created.Calendar.SyncIntervalMinutes)

	status, body = workPost(t, server, "writertoken", "/v1/dashboard/calendars",
		`{"name":"Редко","url":"https://cal.example/b","sync_interval_minutes":100000}`)
	require.Equal(t, 201, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.Equal(t, 1440, created.Calendar.SyncIntervalMinutes)

	// PATCH clamps too, and rejects empty name/url.
	status, body = workPatch(t, server, "writertoken", "/v1/dashboard/calendars/"+created.Calendar.ID,
		`{"sync_interval_minutes":0}`)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.Equal(t, 5, created.Calendar.SyncIntervalMinutes)
	status, _ = workPatch(t, server, "writertoken", "/v1/dashboard/calendars/"+created.Calendar.ID, `{"name":""}`)
	require.Equal(t, 422, status)
	status, _ = workPatch(t, server, "writertoken", "/v1/dashboard/calendars/"+created.Calendar.ID, `{"url":"  "}`)
	require.Equal(t, 422, status)
}

// ---- connection test (§8.3): sample count, error mapping, no persistence ----

func TestCalendarTestEndpoint(t *testing.T) {
	store := newFakeCalendarStore()
	provider := &fakeCalendarProvider{events: []calendar.Event{
		{UID: "1", Title: "Стендап", Start: time.Now().UTC(), End: time.Now().UTC().Add(time.Hour), Busy: true},
		{UID: "2", Title: "Планёрка", Start: time.Now().UTC().Add(2 * time.Hour), End: time.Now().UTC().Add(3 * time.Hour), Busy: true},
		{UID: "3", Title: "День рождения", Start: time.Now().UTC(), End: time.Now().UTC().Add(24 * time.Hour), AllDay: true},
	}}
	factory := &fakeCalendarFactory{provider: provider}
	server := newCalendarServer(t, store, testMasterKey(), factory)
	defer server.Close()

	// A stored calendar with a sealed credential: the factory must see the
	// UNSEALED password and a tiny test window.
	sealed, nonce, err := workspace.SealSecret(testMasterKey(), []byte("hunter2"))
	require.NoError(t, err)
	cal := &workspace.WorkspaceCalendar{
		ID: "cal-stored", UserID: "reader", Name: "Рабочий", Provider: "caldav",
		URL: "https://cal.example/dav", Username: "ivan",
		PasswordCiphertext: sealed, PasswordNonce: nonce, Enabled: true,
	}
	require.NoError(t, store.CreateWorkspaceCalendar(context.Background(), cal))

	status, body := workPost(t, server, "readertoken", "/v1/dashboard/calendars/cal-stored/test", "")
	require.Equal(t, 200, status, body)
	var result struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
		Sample  int    `json:"sample"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &result))
	require.True(t, result.OK)
	require.Equal(t, 3, result.Sample)
	require.Contains(t, result.Message, "подключение успешно")

	factory.mu.Lock()
	require.Len(t, factory.configs, 1)
	require.Equal(t, "hunter2", factory.configs[0].Password)
	require.Equal(t, "ivan", factory.configs[0].Username)
	factory.mu.Unlock()
	provider.mu.Lock()
	require.Len(t, provider.windows, 1)
	from, to := provider.windows[0][0], provider.windows[0][1]
	provider.mu.Unlock()
	now := time.Now().UTC()
	require.WithinDuration(t, now.Add(-24*time.Hour), from, 30*time.Second)
	require.WithinDuration(t, now.Add(48*time.Hour), to, 30*time.Second)

	// NOTHING persisted: no cache swap, no sync marking.
	store.mu.Lock()
	require.Empty(t, store.replaces)
	require.Empty(t, store.marks)
	store.mu.Unlock()

	// Auth failure mapping.
	provider.mu.Lock()
	provider.err = fmt.Errorf("PROPFIND https://cal.example/dav: 401 unauthorized")
	provider.mu.Unlock()
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/calendars/cal-stored/test", "")
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &result))
	require.False(t, result.OK)
	require.Contains(t, result.Message, "неверные учётные данные или нет доступа")
	require.Contains(t, result.Message, "401 unauthorized")

	// Connection failure mapping.
	provider.mu.Lock()
	provider.err = fmt.Errorf("dial tcp: connection refused")
	provider.mu.Unlock()
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/calendars/cal-stored/test", "")
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &result))
	require.False(t, result.OK)
	require.Contains(t, result.Message, "не удалось подключиться")
	require.Contains(t, result.Message, "connection refused")

	// Raw error rides along, truncated to 300 runes.
	provider.mu.Lock()
	provider.err = fmt.Errorf("ошибка: %s", strings.Repeat("х", 1000))
	provider.mu.Unlock()
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/calendars/cal-stored/test", "")
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &result))
	require.False(t, result.OK)
	require.LessOrEqual(t, len([]rune(result.Message)), 300+len([]rune("неверные учётные данные или нет доступа: ")))

	// Body fields override the stored row: testing BEFORE save with a fresh
	// credential and an unknown id.
	provider.mu.Lock()
	provider.err = nil
	provider.mu.Unlock()
	status, body = workPost(t, server, "readertoken", "/v1/dashboard/calendars/cal-unsaved/test",
		`{"name":"Новый","url":"https://cal.example/new","password":"fresh","provider":"ics"}`)
	require.Equal(t, 200, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &result))
	require.True(t, result.OK)
	require.Equal(t, 3, result.Sample)
	factory.mu.Lock()
	require.Equal(t, "fresh", factory.configs[len(factory.configs)-1].Password)
	factory.mu.Unlock()

	// Unknown id with no body fields to test → 404 (never a probe oracle).
	status, _ = workPost(t, server, "readertoken", "/v1/dashboard/calendars/cal-unknown/test", "")
	require.Equal(t, 404, status)

	// EWS + Basic + 401 is the on-prem AD-domain case (the server only takes
	// NTLM): the message names the fix. EWS + NTLM + 401 looks the same for a
	// wrong password and for a domain the DC cannot resolve (go-ntlmssp folds
	// both into the bare 401), so the message points at the DOMAIN\\user
	// domain. Other providers get the plain mapping — no misleading NTLM
	// advice. The auth kind must also reach the provider factory as given
	// (ntlm is not folded to basic on the way).
	for _, tc := range []struct {
		provider, authKind string
		body               string
		wantHint           string
	}{
		{provider: "ews", authKind: "basic", body: `{"provider":"ews","url":"https://mail.example.com/EWS/Exchange.asmx","username":"CORP\\ivan","password":"x","auth_kind":"basic"}`, wantHint: "выберите авторизацию NTLM"},
		{provider: "ews", authKind: "ntlm", body: `{"provider":"ews","url":"https://mail.example.com/EWS/Exchange.asmx","username":"CORP\\ivan","password":"x","auth_kind":"ntlm"}`, wantHint: "Проверьте домен в логине"},
		{provider: "caldav", authKind: "basic", body: `{"provider":"caldav","url":"https://cal.example/dav","password":"x"}`},
	} {
		provider.mu.Lock()
		provider.err = fmt.Errorf("ews: доступ запрещён (HTTP 401 unauthorized)")
		provider.mu.Unlock()
		status, body = workPost(t, server, "readertoken", "/v1/dashboard/calendars/cal-unsaved/test", tc.body)
		require.Equal(t, 200, status, body)
		require.NoError(t, json.Unmarshal([]byte(body), &result))
		require.False(t, result.OK)
		require.Contains(t, result.Message, "неверные учётные данные или нет доступа")
		if tc.wantHint != "" {
			require.Contains(t, result.Message, tc.wantHint)
		} else {
			require.NotContains(t, result.Message, "NTLM")
		}
		// Nothing suggests switching TO NTLM when it is already on.
		if tc.authKind == "ntlm" {
			require.NotContains(t, result.Message, "выберите авторизацию NTLM")
		}
		factory.mu.Lock()
		require.Equal(t, tc.authKind, factory.configs[len(factory.configs)-1].AuthKind)
		factory.mu.Unlock()
	}
}

// fakeCalendarWorkOSStore layers the calendar surface on the Work OS test
// store so «Мой день» tests can serve both routes from one fake.
type fakeCalendarWorkOSStore struct {
	*fakeWorkOSStore
	cal *fakeCalendarStore
}

func (f *fakeCalendarWorkOSStore) CreateWorkspaceCalendar(ctx context.Context, c *workspace.WorkspaceCalendar) error {
	return f.cal.CreateWorkspaceCalendar(ctx, c)
}

func (f *fakeCalendarWorkOSStore) GetWorkspaceCalendar(ctx context.Context, userID, id string) (*workspace.WorkspaceCalendar, error) {
	return f.cal.GetWorkspaceCalendar(ctx, userID, id)
}

func (f *fakeCalendarWorkOSStore) ListWorkspaceCalendars(ctx context.Context, userID string) ([]workspace.WorkspaceCalendar, error) {
	return f.cal.ListWorkspaceCalendars(ctx, userID)
}

func (f *fakeCalendarWorkOSStore) UpdateWorkspaceCalendar(ctx context.Context, c *workspace.WorkspaceCalendar) error {
	return f.cal.UpdateWorkspaceCalendar(ctx, c)
}

func (f *fakeCalendarWorkOSStore) MarkWorkspaceCalendarSync(ctx context.Context, id string, at time.Time, syncErr string) error {
	return f.cal.MarkWorkspaceCalendarSync(ctx, id, at, syncErr)
}

func (f *fakeCalendarWorkOSStore) DeleteWorkspaceCalendar(ctx context.Context, userID, id string) error {
	return f.cal.DeleteWorkspaceCalendar(ctx, userID, id)
}

func (f *fakeCalendarWorkOSStore) ReplaceWorkspaceCalendarEvents(ctx context.Context, calendarID string, windowStart, windowEnd time.Time, events []workspace.WorkspaceCalendarEvent) error {
	return f.cal.ReplaceWorkspaceCalendarEvents(ctx, calendarID, windowStart, windowEnd, events)
}

func (f *fakeCalendarWorkOSStore) ListWorkspaceCalendarEvents(ctx context.Context, userID string, from, to time.Time) ([]workspace.WorkspaceCalendarEvent, error) {
	return f.cal.ListWorkspaceCalendarEvents(ctx, userID, from, to)
}

var _ workOSStore = (*fakeCalendarWorkOSStore)(nil)
var _ calendarStore = (*fakeCalendarWorkOSStore)(nil)
