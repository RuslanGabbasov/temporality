package main

// Тесты доставки Watch-уведомлений алертов (§13.4): выбор канала подписки,
// deep-link к рану, честные пропуски без настроенного транспорта.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

type execAlertNotifyTestStore struct {
	execAlertNotifyStore
	user workspace.User
	err  error
}

func (s *execAlertNotifyTestStore) GetUser(_ context.Context, _ string) (workspace.User, error) {
	return s.user, s.err
}

type execAlertTestDriver struct {
	channelType string
	sent        []agent.OutboundText
	addresses   []string
	sendErr     error
}

func (d *execAlertTestDriver) Type() string { return d.channelType }
func (d *execAlertTestDriver) Spec() agent.ChannelSpec {
	return agent.ChannelSpec{Label: d.channelType}
}
func (d *execAlertTestDriver) IsConfigured(map[string]string) bool { return true }
func (d *execAlertTestDriver) SendText(_ context.Context, _ *http.Client, _ map[string]string, address string, msg agent.OutboundText) error {
	d.addresses = append(d.addresses, address)
	d.sent = append(d.sent, msg)
	return d.sendErr
}
func (d *execAlertTestDriver) SendFile(_ context.Context, _ *http.Client, _ map[string]string, _ string, _ agent.OutboundFile) error {
	return agent.ErrChannelFilesUnsupported
}
func (d *execAlertTestDriver) Poller() agent.ChannelPoller   { return nil }
func (d *execAlertTestDriver) Webhook() agent.ChannelWebhook { return nil }

func execAlertTestSettings() agent.ChannelSettings {
	return agent.ChannelSettings{
		Channels: map[string]map[string]string{"matrix": {"homeserver": "https://hs", "access_token": "t"}},
		UIURL:    "https://ui.example",
	}
}

func execAlertTestNotifier(store execAlertNotifyStore, driver *execAlertTestDriver) *execAlertChannelNotifier {
	return &execAlertChannelNotifier{
		store:    store,
		settings: func(context.Context) (agent.ChannelSettings, error) { return execAlertTestSettings(), nil },
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		drivers:  func() []agent.ChannelDriver { return []agent.ChannelDriver{driver} },
	}
}

func TestExecAlertNotifyInAppSkipsTransport(t *testing.T) {
	driver := &execAlertTestDriver{channelType: "matrix"}
	notifier := execAlertTestNotifier(&execAlertNotifyTestStore{}, driver)
	for _, channel := range []string{"", "in_app", "desktop"} {
		if err := notifier.Notify(context.Background(), ExecAlertNotification{Channel: channel, AlertID: "a1"}); err != nil {
			t.Fatalf("Notify(%q) = %v, want nil", channel, err)
		}
	}
	if len(driver.sent) != 0 {
		t.Fatalf("внешних отправок %d, want 0 для внутренних каналов", len(driver.sent))
	}
}

func TestExecAlertNotifyMatrixCarriesRunLink(t *testing.T) {
	driver := &execAlertTestDriver{channelType: "matrix"}
	store := &execAlertNotifyTestStore{user: workspace.User{
		ID:       "u1",
		Channels: []workspace.UserChannel{{Type: "matrix", Address: "!room:hs", Enabled: true}},
	}}
	notifier := execAlertTestNotifier(store, driver)

	err := notifier.Notify(context.Background(), ExecAlertNotification{
		Channel: "matrix", OwnerID: "u1", AlertID: "a1",
		Severity: workspace.AlertSeverityCritical, Title: "Denied operation",
		Body: "shell.exec denied by policy", RunID: "run-42", TargetID: "tgt-7",
	})
	if err != nil {
		t.Fatalf("Notify = %v", err)
	}
	if len(driver.sent) != 1 {
		t.Fatalf("отправлено %d, want 1", len(driver.sent))
	}
	if driver.addresses[0] != "!room:hs" {
		t.Fatalf("address = %q, want !room:hs", driver.addresses[0])
	}
	body := driver.sent[0].Body
	for _, want := range []string{"critical", "Denied operation", "/agents?run=run-42", "target tgt-7"} {
		if !strings.Contains(body, want) {
			t.Fatalf("текст уведомления не содержит %q:\n%s", want, body)
		}
	}
}

func TestExecAlertNotifyUnconfiguredChannelSkips(t *testing.T) {
	driver := &execAlertTestDriver{channelType: "matrix"}
	store := &execAlertNotifyTestStore{user: workspace.User{
		ID:       "u1",
		Channels: []workspace.UserChannel{{Type: "telegram", Address: "123", Enabled: true}},
	}}
	notifier := execAlertTestNotifier(store, driver)

	if err := notifier.Notify(context.Background(), ExecAlertNotification{Channel: "matrix", OwnerID: "u1", AlertID: "a1"}); err != nil {
		t.Fatalf("Notify = %v, want nil (честный пропуск без канала)", err)
	}
	if len(driver.sent) != 0 {
		t.Fatalf("отправлено %d, want 0 без настроенного канала", len(driver.sent))
	}
}

func TestExecAlertNotifyOwnerErrorPropagates(t *testing.T) {
	driver := &execAlertTestDriver{channelType: "matrix"}
	store := &execAlertNotifyTestStore{err: errors.New("no user")}
	notifier := execAlertTestNotifier(store, driver)

	err := notifier.Notify(context.Background(), ExecAlertNotification{Channel: "matrix", OwnerID: "u1", AlertID: "a1"})
	if err == nil {
		t.Fatal("Notify = nil, want ошибка загрузки владельца")
	}
}

func TestExecAlertNoticeTextFallbackWithoutUI(t *testing.T) {
	text := execAlertNoticeText(ExecAlertNotification{
		Severity: workspace.AlertSeverityAttention, Title: "Stalled run", RunID: "run-1",
	}, "")
	if !strings.Contains(text, "run run-1") || strings.Contains(text, "](") {
		t.Fatalf("без UI URL текст должен содержать идентификатор без ссылки:\n%s", text)
	}
}
