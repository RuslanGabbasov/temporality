package main

// Тесты записи встреч (фаза 3 ассистентского режима): CreateCalendarEvent
// выбирает включённый EWS-календарь владельца, распечатывает креденшел тем же
// providerFor, что и синхронизация, пишет через EventWriter и запускает
// фоновый ресинк; провайдер без записи и календарь без EWS дают внятную ошибку.

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/kernel/calendar"
	"github.com/temporality-project/temporality/workspace"
)

// seedEWSCalendar — как seedSealedCalendar, но с Provider "ews" и явным
// флагом Enabled (для негативного кейса «выключенный Exchange не пишется»).
func seedEWSCalendar(t *testing.T, store *fakeCalendarStore, id, userID, password string, enabled bool) *workspace.WorkspaceCalendar {
	t.Helper()
	cal := &workspace.WorkspaceCalendar{
		ID: id, UserID: userID, Name: "Exchange " + id, Provider: "ews",
		URL: "https://ews.example/ews/" + id, Enabled: enabled, SyncIntervalMinutes: 15,
	}
	if password != "" {
		ciphertext, nonce, err := workspace.SealSecret(testMasterKey(), []byte(password))
		require.NoError(t, err)
		cal.PasswordCiphertext, cal.PasswordNonce = ciphertext, nonce
	}
	require.NoError(t, store.CreateWorkspaceCalendar(context.Background(), cal))
	return cal
}

func TestCreateCalendarEventWritesResyncsAudits(t *testing.T) {
	store := newFakeCalendarStore()
	seedEWSCalendar(t, store, "cal-ews", "reader", "hunter2", true)
	provider := &fakeCalendarProvider{}
	engine, factory := newTestSyncEngine(store, provider)

	start := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	uid, err := engine.CreateCalendarEvent(context.Background(), "reader", calendar.NewEvent{
		Title: "Созвон по саге", Location: "Zoom",
		Start: start, End: start.Add(time.Hour), Busy: true,
	})
	require.NoError(t, err)
	require.Equal(t, "temporality-fake-Созвон по саге", uid)

	// Креденшел дошёл до фабрики распечатанным — тот же providerFor, что у
	// синка. Фоновый ресинк резолвит провайдера через ту же фабрику, поэтому
	// конфигов может быть уже два — гонка с горутиной ресинка не должна
	// ронять ассерт (тест был флаки: под нагрузкой ресинк успевал раньше).
	factory.mu.Lock()
	require.NotEmpty(t, factory.configs)
	require.Equal(t, "hunter2", factory.configs[0].Password)
	require.Equal(t, "ews", factory.configs[0].Provider)
	factory.mu.Unlock()

	provider.mu.Lock()
	require.Len(t, provider.created, 1)
	require.Equal(t, "Созвон по саге", provider.created[0].Title)
	require.Equal(t, "Zoom", provider.created[0].Location)
	require.Equal(t, start, provider.created[0].Start.UTC())
	require.True(t, provider.created[0].Busy)
	provider.mu.Unlock()

	// Аудит записи с uid созданного события.
	store.mu.Lock()
	require.Len(t, store.audits, 1)
	require.Equal(t, "reader", store.audits[0].actor)
	require.Equal(t, "calendar.event.created", store.audits[0].action)
	require.Equal(t, "workspace_calendar", store.audits[0].entityKind)
	require.Equal(t, "cal-ews", store.audits[0].entityID)
	require.Equal(t, uid, store.audits[0].details["uid"])
	store.mu.Unlock()

	// Фоновый ресинк: Fetch происходит после записи и не блокирует ход.
	require.Eventually(t, func() bool {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		return len(provider.windows) > 0
	}, 2*time.Second, 20*time.Millisecond)
}

func TestCreateCalendarEventNeedsEnabledEWS(t *testing.T) {
	store := newFakeCalendarStore()
	seedEWSCalendar(t, store, "cal-ews", "reader", "hunter2", false)
	seedSealedCalendar(t, store, "cal-dav", "reader", "") // включённый CalDAV не спасает
	engine, _ := newTestSyncEngine(store, &fakeCalendarProvider{})

	start := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	_, err := engine.CreateCalendarEvent(context.Background(), "reader", calendar.NewEvent{
		Title: "Созвон", Start: start, End: start.Add(time.Hour),
	})
	require.ErrorContains(t, err, "Exchange (EWS)")
}

// fetchOnlyCalendarProvider умеет только читать: движок обязан честно
// сообщить, что запись этот провайдер не поддерживает.
type fetchOnlyCalendarProvider struct {
	mu      sync.Mutex
	windows [][2]time.Time
}

func (p *fetchOnlyCalendarProvider) Fetch(_ context.Context, from, to time.Time) ([]calendar.Event, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.windows = append(p.windows, [2]time.Time{from, to})
	return nil, nil
}

func TestCreateCalendarEventRejectsWritelessProvider(t *testing.T) {
	store := newFakeCalendarStore()
	seedEWSCalendar(t, store, "cal-ews", "reader", "hunter2", true)
	engine := newCalendarSyncEngine(store, testMasterKey(),
		func(calendar.Config) (calendarProvider, error) { return &fetchOnlyCalendarProvider{}, nil },
		slog.New(slog.NewTextHandler(io.Discard, nil)))

	start := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	_, err := engine.CreateCalendarEvent(context.Background(), "reader", calendar.NewEvent{
		Title: "Созвон", Start: start, End: start.Add(time.Hour),
	})
	require.ErrorContains(t, err, "не поддерживает запись")
}
