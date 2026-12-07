/**
 * Settings — подключение к серверу, тема, уведомления (§13), автозапуск,
 * приватность и данные (кэш, offline-очередь) (§16.3).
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
        if (settings.last_login) {
          setLoginName(settings.last_login);
        }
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
    setServerStatus("Checking«");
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
    const client = getDesktopClient();
    // Вход идёт по адресу из поля: сначала фиксируем настройки, иначе
    // login_server возьмёт ранее сохранённый URL и уйдёт не туда.
    const normalized = normalizeServerUrl(state.settings.server_url);
    if (normalized === null) {
      setServerStatus("Server URL must be http:// or https:// (e.g. http://host:3000/kernel-api)");
      return;
    }
    try {
      await client.invoke("update_settings", {
        settings: { ...state.settings, server_url: normalized.url },
      });
    } catch (err) {
      setServerStatus(err instanceof Error ? err.message : String(err));
      return;
    }
    try {
      const result = await client.invoke<LoginResult>("login_server", {
        login: loginName,
        password,
      });
      setPassword("");
      setServerStatus(`Signed in: ${result.subject || result.user_id}`);
      setAuth(await client.invoke<ServerAuthStatus>("get_server_auth"));
      // Адрес мог быть исправлен автоподбором (/kernel-api) — показываем его.
      const fresh = await client.invoke<AppSettings>("get_settings").catch(() => null);
      if (fresh) {
        dispatch({ type: "load", settings: fresh, notifications: state.notifications });
      }
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      // Сервер отдаёт одинаковый 401 на все причины (anti-enumeration):
      // неверный логин/пароль, пароль не задан, неактивная учётка, SSO-only.
      const hint = /401|unauthorized|invalid login/i.test(message)
        ? `${message}. Проверьте: логин — имя пользователя или email; у учётки может быть не задан локальный пароль (задать: POST /v1/auth/password с вашим токеном); при включённом SSO парольный вход работает только для admin — в этом случае войдите токеном (поле ниже).`
        : message;
      setServerStatus(hint);
    }
  };

  const saveToken = async () => {
    setServerStatus("Saving token«");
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
    setServerStatus("Syncing«");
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
              ? "Loading«"
              : state.dirty
                ? "Unsaved changes"
                : state.savedAt
                  ? `Saved ${new Date(state.savedAt).toLocaleTimeString()}`
                  : "All changes saved"}
          </div>
        </div>
        <Button variant="primary" onClick={() => void save()} disabled={state.loading || state.saving}>
          {state.saving ? "Saving«" : "Save changes"}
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
          subtitle="Temporality Server (agent-kernel): адрес, авторизация и статус протокола."
        >
          <div className="settings-grid">
            <Input
              label="Server URL"
              value={state.settings.server_url ?? DEFAULT_SERVER_URL}
              onValueChange={(url) => dispatch({ type: "set_server_url", url })}
              placeholder={DEFAULT_SERVER_URL}
              hint="http:// или https:// (https включает TLS и wss-канал событий); через debugger (порт 3000) путь /kernel-api подбирается автоматически; по умолчанию — agent-kernel из docker-compose (порт 8090)."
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
              hint="Вход: имя пользователя или email (не id) + пароль → bearer-токен в Secure Storage."
            />
            <Input
              label="Password"
              type="password"
              value={password}
              onValueChange={setPassword}
              placeholder="••••••••"
              hint="Токен сохраняется только в Secure Storage (Keychain / файл 0600)."
            />
            <Input
              label="Bearer token"
              type="password"
              value={token}
              onValueChange={setToken}
              placeholder="вручную или OIDC"
              hint="Токен сохраняется только в Secure Storage (Keychain / файл 0600)."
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
          <div className="settings-preview">{serverStatus ?? "Подключение не проверялось."}</div>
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
            hint="Applied immediately; press «Save changes» to persist."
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
            Preview: a «progress» notification from{" "}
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
