/**
 * Settings — &#1087;&#1086;&#1076;&#1082;&#1083;&#1102;&#1095;&#1077;&#1085;&#1080;&#1077; &#1082; &#1089;&#1077;&#1088;&#1074;&#1077;&#1088;&#1091;, &#1090;&#1077;&#1084;&#1072;, &#1091;&#1074;&#1077;&#1076;&#1086;&#1084;&#1083;&#1077;&#1085;&#1080;&#1103; (§13), &#1072;&#1074;&#1090;&#1086;&#1079;&#1072;&#1087;&#1091;&#1089;&#1082;,
 * &#1087;&#1088;&#1080;&#1074;&#1072;&#1090;&#1085;&#1086;&#1089;&#1090;&#1100; &#1080; &#1076;&#1072;&#1085;&#1085;&#1099;&#1077; (&#1082;&#1101;&#1096;, offline-&#1086;&#1095;&#1077;&#1088;&#1077;&#1076;&#1100;) (§16.3).
 */

import { useEffect, useReducer, useState } from "react";

import type {
  AppSettings,
  LoginResult,
  Notification,
  NotificationClass,
  NotificationSettings,
  ServerAuthStatus,
  ServerPing,
} from "../../api/types";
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
  normalizeServerUrl,
  settingsReducer,
  shouldNotify,
} from "./settingsReducer";
import "./settings.css";

const DEFAULT_SERVER_URL = "http://localhost:8090";

export function SettingsScreen() {
  const [state, dispatch] = useReducer(settingsReducer, initialSettingsState);
  const [observedOrigins, setObservedOrigins] = useState<string[]>([]);
  const [password, setPassword] = useState("");
  const [loginName, setLoginName] = useState("");
  const [token, setToken] = useState("");
  const [ping, setPing] = useState<ServerPing | null>(null);
  const [auth, setAuth] = useState<ServerAuthStatus | null>(null);
  const [serverStatus, setServerStatus] = useState<string | null>(null);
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
      client.invoke<ServerAuthStatus>("get_server_auth").catch(() => null),
    ])
      .then(([settings, notifications, notificationList, authStatus]) => {
        if (cancelled) return;
        dispatch({ type: "load", settings, notifications });
        setAuth(authStatus);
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
    const normalized = normalizeServerUrl(state.settings.server_url);
    if (normalized === null) {
      dispatch({ type: "save_failed", error: "Server URL must be http:// or https:// (e.g. https://server.example.com)" });
      return;
    }
    try {
      await Promise.all([
        client.invoke("update_settings", {
          settings: { ...state.settings, server_url: normalized.url },
        }),
        client.invoke("update_notification_settings", { settings: state.notifications }),
      ]);
      dispatch({ type: "save_finished", at: new Date().toISOString() });
    } catch (err) {
      dispatch({ type: "save_failed", error: err instanceof Error ? err.message : String(err) });
    }
  };

  const allOrigins = knownOrigins(observedOrigins, state.notifications.per_origin);
  const urlInfo = normalizeServerUrl(state.settings.server_url);

  const checkPing = async () => {
    setServerStatus("Checking…");
    try {
      const result = await getDesktopClient().invoke<ServerPing>("ping_server");
      setPing(result);
      setServerStatus(`Server: ${result.protocol_version}${result.server_time ? ` @ ${new Date(result.server_time).toLocaleTimeString()}` : ""}`);
    } catch (err) {
      setPing(null);
      setServerStatus(err instanceof Error ? err.message : String(err));
    }
  };

  const signIn = async () => {
    setServerStatus("Signing in");
    try {
      const result = await getDesktopClient().invoke<LoginResult>("login_server", {
        login: loginName,
        password,
      });
      setPassword("");
      setServerStatus(`Signed in: ${result.subject || result.user_id}`);
      setAuth(await getDesktopClient().invoke<ServerAuthStatus>("get_server_auth"));
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      // &#1057;&#1077;&#1088;&#1074;&#1077;&#1088; &#1086;&#1090;&#1076;&#1072;&#1105;&#1090; &#1086;&#1076;&#1080;&#1085;&#1072;&#1082;&#1086;&#1074;&#1099;&#1081; 401 &#1085;&#1072; &#1074;&#1089;&#1077; &#1087;&#1088;&#1080;&#1095;&#1080;&#1085;&#1099; (anti-enumeration):
      // &#1085;&#1077;&#1074;&#1077;&#1088;&#1085;&#1099;&#1081; &#1083;&#1086;&#1075;&#1080;&#1085;/&#1087;&#1072;&#1088;&#1086;&#1083;&#1100;, &#1087;&#1072;&#1088;&#1086;&#1083;&#1100; &#1085;&#1077; &#1079;&#1072;&#1076;&#1072;&#1085;, &#1085;&#1077;&#1072;&#1082;&#1090;&#1080;&#1074;&#1085;&#1099;&#1081; &#1091;&#1095;&#1105;&#1090;, SSO-only.
      const hint = /401|unauthorized|invalid login/i.test(message)
        ? `${message}. &#1055;&#1088;&#1086;&#1074;&#1077;&#1088;&#1100;&#1090;&#1077;: &#1083;&#1086;&#1075;&#1080;&#1085; — &#1080;&#1084;&#1103; &#1080;&#1083;&#1080; email; &#1091; &#1091;&#1095;&#1105;&#1090;&#1082;&#1080; &#1084;&#1086;&#1078;&#1077;&#1090; &#1073;&#1099;&#1090;&#1100; &#1085;&#1077; &#1079;&#1072;&#1076;&#1072;&#1085; &#1083;&#1086;&#1082;&#1072;&#1083;&#1100;&#1085;&#1099;&#1081; &#1087;&#1072;&#1088;&#1086;&#1083;&#1100; (&#1079;&#1072;&#1076;&#1072;&#1090;&#1100;: POST /v1/auth/password &#1089; &#1074;&#1072;&#1096;&#1080;&#1084; &#1090;&#1086;&#1082;&#1077;&#1085;&#1086;&#1084;); &#1087;&#1088;&#1080; &#1074;&#1082;&#1083;&#1102;&#1095;&#1105;&#1085;&#1085;&#1086;&#1084; SSO &#1087;&#1072;&#1088;&#1086;&#1083;&#1100;&#1085;&#1099;&#1081; &#1074;&#1093;&#1086;&#1076; &#1088;&#1072;&#1073;&#1086;&#1090;&#1072;&#1077;&#1090; &#1090;&#1086;&#1083;&#1100;&#1082;&#1086; &#1076;&#1083;&#1103; admin — &#1074; &#1101;&#1090;&#1086;&#1084; &#1089;&#1083;&#1091;&#1095;&#1072;&#1077; &#1074;&#1086;&#1081;&#1076;&#1080;&#1090;&#1077; &#1090;&#1086;&#1082;&#1077;&#1085;&#1086;&#1084; (&#1087;&#1086;&#1083;&#1077; &#1085;&#1080;&#1078;&#1077;).`
        : message;
      setServerStatus(hint);
    }
  };

  const saveToken = async () => {
    setServerStatus("Saving token…");
    try {
      const status = await getDesktopClient().invoke<ServerAuthStatus>("set_server_token", { token });
      setToken("");
      setAuth(status);
      setServerStatus("Token saved to secure storage");
    } catch (err) {
      setServerStatus(err instanceof Error ? err.message : String(err));
    }
  };

  const syncNow = async () => {
    setServerStatus("Syncing…");
    try {
      await getDesktopClient().invoke("sync_state");
      setServerStatus("State synced");
      void connection.refresh();
    } catch (err) {
      setServerStatus(err instanceof Error ? err.message : String(err));
    }
  };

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
        <Card
          title="Server connection"
          subtitle="Temporality Server (agent-kernel): &#1072;&#1076;&#1088;&#1077;&#1089;, &#1072;&#1074;&#1090;&#1086;&#1088;&#1080;&#1079;&#1072;&#1094;&#1080;&#1103; &#1080; &#1089;&#1090;&#1072;&#1090;&#1091;&#1089; &#1087;&#1088;&#1086;&#1090;&#1086;&#1082;&#1086;&#1083;&#1072;."
        >
          <div className="settings-grid">
            <Input
              label="Server URL"
              value={state.settings.server_url ?? DEFAULT_SERVER_URL}
              onValueChange={(url) => dispatch({ type: "set_server_url", url })}
              placeholder={DEFAULT_SERVER_URL}
              hint="http:// &#1080;&#1083;&#1080; https:// (https &#1074;&#1082;&#1083;&#1102;&#1095;&#1072;&#1077;&#1090; TLS &#1080; wss-&#1082;&#1072;&#1085;&#1072;&#1083; &#1089;&#1086;&#1073;&#1099;&#1090;&#1080;&#1081;); &#1087;&#1086; &#1091;&#1084;&#1086;&#1083;&#1095;&#1072;&#1085;&#1080;&#1102; — agent-kernel &#1080;&#1079; docker-compose (&#1087;&#1086;&#1088;&#1090; 8090)."
            />
            <Input
              label="Server profile id"
              value={state.settings.server_profile_id ?? ""}
              onValueChange={(profileId) => dispatch({ type: "set_server_profile", profileId })}
              placeholder="default"
              hint="Stored locally; secrets live in the OS secure storage."
            />
            <Input
              label="Login"
              value={loginName}
              onValueChange={setLoginName}
              placeholder="user"
              hint="Ð’Ñ…Ð¾Ð´: Ð¸Ð¼Ñ Ð¿Ð¾Ð»ÑŒÐ·Ð¾Ð²Ð°Ñ‚ÐµÐ»Ñ Ð¸Ð»Ð¸ email (Ð½Ðµ id) + Ð¿Ð°Ñ€Ð¾Ð»ÑŒ â†’ bearer-Ñ‚Ð¾ÐºÐµÐ½ Ð² Secure Storage."
            />
            <Input
              label="Password"
              type="password"
              value={password}
              onValueChange={setPassword}
              placeholder="••••••••"
              hint="&#1058;&#1086;&#1082;&#1077;&#1085; &#1089;&#1086;&#1093;&#1088;&#1072;&#1085;&#1103;&#1077;&#1090;&#1089;&#1103; &#1090;&#1086;&#1083;&#1100;&#1082;&#1086; &#1074; Secure Storage (Keychain / &#1092;&#1072;&#1081;&#1083; 0600)."
            />
            <Input
              label="Bearer token"
              type="password"
              value={token}
              onValueChange={setToken}
              placeholder="&#1074;&#1088;&#1091;&#1095;&#1085;&#1091;&#1102; &#1080;&#1083;&#1080; OIDC"
              hint="&#1058;&#1086;&#1082;&#1077;&#1085; &#1089;&#1086;&#1093;&#1088;&#1072;&#1085;&#1103;&#1077;&#1090;&#1089;&#1103; &#1090;&#1086;&#1083;&#1100;&#1082;&#1086; &#1074; Secure Storage (Keychain / &#1092;&#1072;&#1081;&#1083; 0600)."
            />
          </div>
          <div className="settings-stats">
            <div className="settings-stat">
              <span className="settings-stat-label">State</span>
              <Badge tone={view.tone === "success" ? "success" : view.tone === "warning" ? "warning" : view.tone === "danger" ? "danger" : "neutral"}>
                {view.label}
              </Badge>
              {urlInfo !== null && (
                <Badge tone={urlInfo.eventsScheme === "wss" ? "success" : "neutral"}>{urlInfo.eventsScheme}</Badge>
              )}
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">Scheme</span>
              {urlInfo === null ? (
                <Badge tone="danger">invalid URL</Badge>
              ) : (
                <code>{urlInfo.scheme} · {urlInfo.eventsScheme}</code>
              )}
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">Auth</span>
              <Badge tone={auth?.auth_state === "authenticated" ? "success" : auth?.auth_state === "unauthenticated" ? "danger" : "neutral"}>
                {auth?.auth_state ?? "unconfigured"}
              </Badge>
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">Protocol</span>
              <code>{ping?.protocol_version ?? view.protocolVersion}</code>
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">Server time</span>
              <span>{ping?.server_time ? new Date(ping.server_time).toLocaleTimeString() : "—"}</span>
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
          <div className="settings-preview">{serverStatus ?? "&#1055;&#1086;&#1076;&#1082;&#1083;&#1102;&#1095;&#1077;&#1085;&#1080;&#1077; &#1085;&#1077; &#1087;&#1088;&#1086;&#1074;&#1077;&#1088;&#1103;&#1083;&#1086;&#1089;&#1100;."}</div>
          <div className="settings-actions">
            <Button size="sm" variant="primary" onClick={() => void signIn()} disabled={!loginName || !password}>
              Sign in
            </Button>
            <Button size="sm" onClick={() => void saveToken()} disabled={!token}>
              Save token
            </Button>
            <Button size="sm" onClick={() => void checkPing()}>
              Check protocol
            </Button>
            <Button size="sm" onClick={() => void syncNow()}>
              Sync state
            </Button>
            <Button size="sm" onClick={() => void connection.refresh()}>
              Refresh status
            </Button>
          </div>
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
