/**
 * Settings — &#1087;&#1086;&#1076;&#1082;&#1083;&#1102;&#1095;&#1077;&#1085;&#1080;&#1077; &#1082; &#1089;&#1077;&#1088;&#1074;&#1077;&#1088;&#1091;, &#1090;&#1077;&#1084;&#1072;, &#1091;&#1074;&#1077;&#1076;&#1086;&#1084;&#1083;&#1077;&#1085;&#1080;&#1103; (§13), &#1072;&#1074;&#1090;&#1086;&#1079;&#1072;&#1087;&#1091;&#1089;&#1082;,
 * &#1087;&#1088;&#1080;&#1074;&#1072;&#1090;&#1085;&#1086;&#1089;&#1090;&#1100; &#1080; &#1076;&#1072;&#1085;&#1085;&#1099;&#1077; (&#1082;&#1101;&#1096;, offline-&#1086;&#1095;&#1077;&#1088;&#1077;&#1076;&#1100;) (§16.3).
 */

import { useEffect, useReducer, useState } from "react";

import type { AppSettings, Notification, NotificationClass, NotificationSettings } from "../../api/types";
import { getDesktopClient } from "../../api/client";
import {
  Badge,
  Button,
  Card,
  Input,
  Select,
  Skeleton,
  Toggle,
  applyTheme,
} from "../../design";
import type { ThemeSetting } from "../../design/theme";
import { useConnectionStatus } from "../../app/connection";
import {
  NOTIFICATION_CLASS_ORDER,
  defaultNotificationSettings,
  initialSettingsState,
  knownOrigins,
  settingsReducer,
  shouldNotify,
} from "./settingsReducer";
import "./settings.css";

export function SettingsScreen() {
  const [state, dispatch] = useReducer(settingsReducer, initialSettingsState);
  const [observedOrigins, setObservedOrigins] = useState<string[]>([]);
  const connection = useConnectionStatus();
  const view = connection.view;

  useEffect(() => {
    const client = getDesktopClient();
    let cancelled = false;
    Promise.all([
      client.invoke<AppSettings>("get_settings"),
      client
        .invoke<NotificationSettings>("get_notification_settings")
        .catch(() => defaultNotificationSettings),
      client.invoke<Notification[]>("list_notifications").catch(() => [] as Notification[]),
    ])
      .then(([settings, notifications, notificationList]) => {
        if (cancelled) return;
        dispatch({ type: "load", settings, notifications });
        setObservedOrigins(
          (notificationList as Notification[])
            .map((n) => n.origin)
            .filter((o): o is string => o !== undefined),
        );
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        dispatch({ type: "load_error", error: err instanceof Error ? err.message : String(err) });
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const save = async () => {
    dispatch({ type: "save_started" });
    const client = getDesktopClient();
    try {
      await Promise.all([
        client.invoke("update_settings", { settings: state.settings }),
        client.invoke("update_notification_settings", { settings: state.notifications }),
      ]);
      dispatch({ type: "save_finished", at: new Date().toISOString() });
    } catch (err) {
      dispatch({ type: "save_failed", error: err instanceof Error ? err.message : String(err) });
    }
  };

  const allOrigins = knownOrigins(observedOrigins, state.notifications.per_origin);

  return (
    <div className="screen settings">
      <header className="screen-header">
        <div>
          <h1>Settings</h1>
          <div className="screen-subtitle">
            {state.loading
              ? "Loading…"
              : state.dirty
                ? "Unsaved changes"
                : state.savedAt
                  ? `Saved ${new Date(state.savedAt).toLocaleTimeString()}`
                  : "All changes saved"}
          </div>
        </div>
        <Button variant="primary" onClick={() => void save()} disabled={state.loading || state.saving}>
          {state.saving ? "Saving…" : "Save changes"}
        </Button>
      </header>

      {state.error !== undefined && (
        <Card title="Something went wrong" subtitle={state.error}>
          <Button onClick={() => void save()}>Retry save</Button>
        </Card>
      )}
      {state.loading && <Skeleton lines={6} />}

      <div className="settings-sections">
        <Card title="Server connection" subtitle="Profile used to reach the Temporality server.">
          <div className="settings-grid">
            <Input
              label="Server profile id"
              value={state.settings.server_profile_id ?? ""}
              onValueChange={(profileId) => dispatch({ type: "set_server_profile", profileId })}
              placeholder="default"
              hint="Stored locally; secrets live in the OS secure storage."
            />
            <div className="settings-stats">
              <div className="settings-stat">
                <span className="settings-stat-label">State</span>
                <Badge tone={view.tone === "success" ? "success" : view.tone === "warning" ? "warning" : view.tone === "danger" ? "danger" : "neutral"}>
                  {view.label}
                </Badge>
              </div>
              <div className="settings-stat">
                <span className="settings-stat-label">Protocol</span>
                <code>{view.protocolVersion}</code>
              </div>
              <div className="settings-stat">
                <span className="settings-stat-label">Last event</span>
                <span>{view.lastEventAt ? new Date(view.lastEventAt).toLocaleTimeString() : "—"}</span>
              </div>
              <div className="settings-stat">
                <span className="settings-stat-label">Reconnect attempts</span>
                <span>{view.reconnectAttempts}</span>
              </div>
            </div>
          </div>
          <Button size="sm" onClick={() => void connection.refresh()}>
            Refresh status
          </Button>
        </Card>

        <Card title="Appearance">
          <Select
            label="Theme"
            value={state.settings.theme}
            options={[
              { value: "system", label: "Follow system" },
              { value: "light", label: "Light" },
              { value: "dark", label: "Dark" },
            ]}
            onValueChange={(theme) => {
              dispatch({ type: "set_theme", theme: theme as ThemeSetting });
              applyTheme(theme as ThemeSetting);
            }}
            hint="Applied immediately; press “Save changes” to persist."
          />
        </Card>

        <Card title="Notifications" subtitle="Attention management, not noise (§13.1).">
          <Toggle
            checked={state.settings.do_not_disturb}
            onChange={(value) => dispatch({ type: "set_dnd", value })}
            label="Do Not Disturb"
            hint="Only critical and urgent notifications reach you natively."
          />
          <Select
            label="Minimum class shown natively"
            value={state.notifications.min_native_class}
            options={NOTIFICATION_CLASS_ORDER.map((cls) => ({ value: cls, label: cls }))}
            onValueChange={(value) =>
              dispatch({ type: "set_min_class", value: value as NotificationClass })
            }
          />
          <div className="settings-origins">
            <div className="field-label">Per-origin overrides</div>
            {allOrigins.length === 0 && (
              <p className="settings-muted">
                Origins appear here after the first notifications from agents and workspaces.
              </p>
            )}
            {allOrigins.map((origin) => {
              const enabled = state.notifications.per_origin.find(([o]) => o === origin)?.[1] ?? true;
              return (
                <Toggle
                  key={origin}
                  checked={enabled}
                  onChange={(value) => dispatch({ type: "toggle_origin", origin, enabled: value })}
                  label={origin}
                />
              );
            })}
          </div>
          <div className="settings-preview">
            Preview: a “progress” notification from{" "}
            <code>{allOrigins[0] ?? "agent-1"}</code>{" "}
            {shouldNotify(
              {
                id: "preview",
                class: "progress",
                priority: "normal",
                title: "preview",
                created_at: new Date().toISOString(),
                read: false,
                origin: allOrigins[0],
              },
              state.notifications,
            )
              ? "will be shown"
              : "will be muted"}
            .
          </div>
        </Card>

        <Card title="Startup">
          <Toggle
            checked={state.settings.launch_at_login}
            onChange={(value) => dispatch({ type: "set_launch_at_login", value })}
            label="Launch at login"
            hint="Start Temporality when you log in to your computer."
          />
        </Card>

        <Card title="Privacy & data" subtitle="Local cache and offline queue (§16.3).">
          <div className="settings-stats">
            <div className="settings-stat">
              <span className="settings-stat-label">Cached entities</span>
              <span>{view.cachedEntities ?? "—"}</span>
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">Offline queue</span>
              <Badge tone={view.queuedMutations > 0 ? "warning" : "neutral"}>
                {view.queuedMutations} pending
              </Badge>
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">Connection</span>
              <span>{view.label}</span>
            </div>
          </div>
          <p className="settings-muted">
            Cached data never leaves this machine. Queued changes are checked for conflicts before
            syncing; operations that need server authorisation are not run from stale state.
          </p>
        </Card>
      </div>
    </div>
  );
}
