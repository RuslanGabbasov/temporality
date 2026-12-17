package main

// Тесты доставки Watch-уведомлений алертов (§13.4): выбор канала подписки,
// deep-link к рану, честные пропуски без настроенного транспорта; доставка
// владельцу среды через NewExecAlertChannelNotifier (§7.8 «уведомить владельца»).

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

// ---------------------------------------------------------------------------
// §7.8/§13.4 Уведомление владельца среды (NewExecAlertChannelNotifier)
// ---------------------------------------------------------------------------

// TestExecAlertChannelNotifierDeliversEmergencyStopToOwner — конструктор
// доставки и прямое уведомление владельца: ссылка на Run/Target/Intervention
// (§13.4), in_app — без внешней отправки.
func TestExecAlertChannelNotifierDeliversEmergencyStopToOwner(t *testing.T) {
	driver := &execAlertTestDriver{channelType: "webhook"}
	store := &execAlertNotifyTestStore{user: workspace.User{
		ID: "alice",
		Channels: []workspace.UserChannel{
			{Type: "webhook", Address: "https://hooks.test/ecp", Enabled: true},
			{Type: "in_app", Address: "app", Enabled: true},
		},
	}}
	notifier := NewExecAlertChannelNotifier(store, nil)
	notifier.settings = func(context.Context) (agent.ChannelSettings, error) { return execAlertTestSettings(), nil }
	notifier.drivers = func() []agent.ChannelDriver { return []agent.ChannelDriver{driver} }

	err := notifier.Notify(context.Background(), ExecAlertNotification{
		Key:            "alert:alert-1",
		OwnerID:        "alice",
		Channel:        "webhook",
		AlertID:        "alert-1",
		RuleID:         "ecp.target.emergency_stopped",
		Severity:       workspace.AlertSeverityCritical,
		Title:          "Emergency stop: staging (target-1)",
		Body:           "Execution target was emergency stopped (§7.8).",
		TargetID:       "target-1",
		RunID:          "run-1",
		MandateID:      "mand-1",
		InterventionID: "intervention-1",
		Count:          1,
	})
	if err != nil {
		t.Fatalf("Notify = %v", err)
	}
	if len(driver.sent) != 1 {
		t.Fatalf("отправлено %d, want 1", len(driver.sent))
	}
	if driver.addresses[0] != "https://hooks.test/ecp" {
		t.Fatalf("address = %q, want https://hooks.test/ecp", driver.addresses[0])
	}
	body := driver.sent[0].Body
	for _, want := range []string{
		"Emergency stop: staging", "/agents?run=run-1", "target target-1", "intervention intervention-1",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("текст уведомления владельца не содержит %q:\n%s", want, body)
		}
	}

	// in_app — доставка уже состоялась событием alert.* (§13.4): без отправки.
	if err := notifier.Notify(context.Background(), ExecAlertNotification{
		OwnerID: "alice", Channel: "in_app", AlertID: "alert-1", Title: "t",
	}); err != nil {
		t.Fatalf("Notify(in_app) = %v", err)
	}
	if len(driver.sent) != 1 {
		t.Fatalf("отправлено %d, want 1 после in_app", len(driver.sent))
	}
}

// TestExecAlertChannelNotifierSendFailurePropagates — сбой доставки несётся
// ошибкой (вызывающий фиксирует отказ явно, §22.2).
func TestExecAlertChannelNotifierSendFailurePropagates(t *testing.T) {
	driver := &execAlertTestDriver{channelType: "webhook", sendErr: errors.New("boom")}
	store := &execAlertNotifyTestStore{user: workspace.User{
		ID:       "alice",
		Channels: []workspace.UserChannel{{Type: "webhook", Address: "https://hooks.test", Enabled: true}},
	}}
	notifier := NewExecAlertChannelNotifier(store, nil)
	notifier.settings = func(context.Context) (agent.ChannelSettings, error) { return execAlertTestSettings(), nil }
	notifier.drivers = func() []agent.ChannelDriver { return []agent.ChannelDriver{driver} }

	err := notifier.Notify(context.Background(), ExecAlertNotification{
		OwnerID: "alice", Channel: "webhook", AlertID: "alert-1", Title: "t",
	})
	if err == nil {
		t.Fatal("Notify = nil, want ошибка доставки")
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("ошибка доставки не несёт причину: %v", err)
	}
}
