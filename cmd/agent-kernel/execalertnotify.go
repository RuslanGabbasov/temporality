package main

// Доставка Watch-уведомлений алертов каналами Temporality
// (docs/execution-control-plane.md §13.4): внешние транспорты (matrix,
// telegram, slack, webhook) — через channel-registry (agent.ChannelDrivers),
// способы in_app и desktop — без внешней отправки: их доставка уже сделана
// событиями alert.* в журнале (фид уведомлений с read-state alert:<id>,
// экран «Алерты»). Уведомление несёт прямую ссылку на Run и идентификаторы
// Target/Intervention (§13.4 «ссылка непосредственно на Run, Target или
// Intervention»). Best-effort: сбой отправки журналируется, Alert Engine
// продолжает работу.

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

// execAlertNotifyStore — резолв владельца уведомления; *workspace.Store
// удовлетворяет.
type execAlertNotifyStore interface {
	GetUser(ctx context.Context, id string) (workspace.User, error)
}

// execAlertChannelNotifier — доставка ExecAlertNotification каналом,
// выбранным подпиской Watch (Watch.channels, §13.2).
type execAlertChannelNotifier struct {
	store    execAlertNotifyStore
	settings func(context.Context) (agent.ChannelSettings, error)
	client   *http.Client
	log      *slog.Logger
	// drivers подменяет channel-registry (тесты); nil → agent.ChannelDrivers.
	drivers func() []agent.ChannelDriver
}

// NewExecAlertChannelNotifier — конструктор доставки для внешних вызывающих
// (например Emergency Stop → уведомление владельца, §7.8): settings nil →
// настройки каналов из окружения (agent.ChannelSettingsFromEnv).
func NewExecAlertChannelNotifier(store execAlertNotifyStore, log *slog.Logger) *execAlertChannelNotifier {
	if log == nil {
		log = slog.Default()
	}
	return &execAlertChannelNotifier{store: store, log: log}
}

// Notify — хук AlertEngineDeps.Notify.
func (n *execAlertChannelNotifier) Notify(ctx context.Context, note ExecAlertNotification) error {
	switch note.Channel {
	case "", "in_app", "desktop":
		// Внутренние уведомления (§13.4): фид и экран «Алерты» получают
		// событие alert.* из журнала — наружу отправлять нечего.
		return nil
	}
	user, err := n.store.GetUser(ctx, note.OwnerID)
	if err != nil {
		return fmt.Errorf("alert notice: load owner %s: %w", note.OwnerID, err)
	}
	settings := agent.ChannelSettingsFromEnv()
	if n.settings != nil {
		if stored, err := n.settings(ctx); err == nil {
			settings = stored
		}
	}
	channel, ok := execAlertUserChannel(user, note.Channel, settings)
	if !ok {
		// Канал этого типа у владельца не настроен — честный пропуск:
		// in-app доставка событием alert.* уже состоялась.
		n.log.Info("alert notice: channel not configured for owner, skipping",
			"channel", note.Channel, "user", note.OwnerID, "alert", note.AlertID)
		return nil
	}
	driver, ok := execAlertDriver(n.driverRegistry(), note.Channel)
	if !ok {
		return fmt.Errorf("alert notice: no driver for channel %q", note.Channel)
	}
	body := execAlertNoticeText(note, settings.UIURL)
	client := n.client
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	noticeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return driver.SendText(noticeCtx, client, settings.Channels[channel.Type], channel.Address,
		agent.OutboundText{Body: body, Question: body})
}

func (n *execAlertChannelNotifier) driverRegistry() []agent.ChannelDriver {
	if n.drivers != nil {
		return n.drivers()
	}
	return agent.ChannelDrivers()
}

// execAlertUserChannel — канал владельца заданного типа: способ доставки
// задаёт подписка Watch (§13.2), молча не переключаемся на другой канал.
func execAlertUserChannel(u workspace.User, channelType string, settings agent.ChannelSettings) (workspace.UserChannel, bool) {
	for _, channel := range u.Channels {
		if channel.Type == channelType && channel.Enabled && channel.Address != "" && settings.Configured(channel.Type) {
			return channel, true
		}
	}
	return workspace.UserChannel{}, false
}

// execAlertDriver — драйвер транспорта из channel-registry.
func execAlertDriver(drivers []agent.ChannelDriver, channelType string) (agent.ChannelDriver, bool) {
	for _, driver := range drivers {
		if driver.Type() == channelType {
			return driver, true
		}
	}
	return nil, false
}

// execAlertNoticeText — текст уведомления (каналы — текстовые транспорты,
// тон как у channel-notice артефактов). Run получает прямую ссылку на
// веб-поверхность; Target/Intervention отдельной веб-страницы не имеют —
// идентификаторы подставляются для перехода из десктопа (Control Room /
// Live View / Target Monitor, §13.4).
func execAlertNoticeText(note ExecAlertNotification, uiURL string) string {
	var b strings.Builder
	b.WriteString("Temporality: ")
	b.WriteString(execAlertSeverityLabel(note.Severity))
	b.WriteString(": ")
	b.WriteString(note.Title)
	if note.Count > 1 {
		fmt.Fprintf(&b, " (×%d)", note.Count)
	}
	if note.Body != "" {
		b.WriteString("\n")
		b.WriteString(note.Body)
	}
	refs := []string{}
	if note.RunID != "" {
		if link := execAlertRunLink(uiURL, note.RunID); link != "" {
			refs = append(refs, "[open the run]("+link+")")
		} else {
			refs = append(refs, "run "+note.RunID)
		}
	}
	if note.TargetID != "" {
		refs = append(refs, "target "+note.TargetID)
	}
	if note.MandateID != "" {
		refs = append(refs, "mandate "+note.MandateID)
	}
	if note.InterventionID != "" {
		refs = append(refs, "intervention "+note.InterventionID)
	}
	if len(refs) > 0 {
		b.WriteString("\n")
		b.WriteString(strings.Join(refs, " · "))
	}
	return b.String()
}

// execAlertRunLink — deep-link к рану веб-поверхности (/agents?run=… —
// карточка рана в AgentRuns читает параметр run). Пусто без публичного URL.
func execAlertRunLink(uiURL, runID string) string {
	trimmed := strings.TrimSpace(uiURL)
	if trimmed == "" || strings.TrimSpace(runID) == "" {
		return ""
	}
	return strings.TrimRight(trimmed, "/") + "/agents?run=" + url.QueryEscape(runID)
}

// execAlertSeverityLabel — уровень важности текстом канала (§12.2).
func execAlertSeverityLabel(severity string) string {
	switch severity {
	case workspace.AlertSeverityCritical:
		return "critical"
	case workspace.AlertSeverityAttention:
		return "attention"
	case workspace.AlertSeverityInformational:
		return "info"
	}
	return "notice"
}
