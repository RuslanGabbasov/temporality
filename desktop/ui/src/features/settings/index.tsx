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
import { getStoredLanguage, resolveLocale, setLocale, storeLanguage, useLocale } from "../../i18n";
import {
  NOTIFICATION_CLASS_ORDER,
  defaultNotificationSettings,
  initialSettingsState,
  knownOrigins,
  normalizeServerUrl,
  settingsReducer,
  shouldNotify,
} from "./settingsReducer";
import { LocalEnvironment } from "./LocalEnvironment";
import { MyWorkstation } from "./MyWorkstation";
import "./settings.css";

const DEFAULT_SERVER_URL = "http://localhost:8090";

export function SettingsScreen() {
  const { t } = useLocale();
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
        const language = settings.language ?? getStoredLanguage();
        storeLanguage(language);
        setLocale(resolveLocale(language));
        // Меню трея живёт в нативном слое — синхронизируем его язык тоже.
        void client
          .invoke("set_ui_locale", { locale: resolveLocale(language) })
          .catch(() => undefined);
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
      dispatch({ type: "save_failed", error: t("settings.invalidUrl") });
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
    setServerStatus(t("settings.checking"));
    try {
      const result = await getDesktopClient().invoke<ServerPing>("ping_server");
      setPing(result);
      setServerStatus(t("settings.serverStatus", { info: `${result.protocol_version}${result.server_time ? ` @ ${new Date(result.server_time).toLocaleTimeString()}` : ""}` }));
    } catch (err) {
      setPing(null);
      setServerStatus(err instanceof Error ? err.message : String(err));
    }
  };

  const signIn = async () => {
    setServerStatus(t("settings.signingIn"));
    const client = getDesktopClient();
    // Вход идёт по адресу из поля: сначала фиксируем настройки, иначе
    // login_server возьмёт ранее сохранённый URL и уйдёт не туда.
    const normalized = normalizeServerUrl(state.settings.server_url);
    if (normalized === null) {
      setServerStatus(t("settings.invalidUrl"));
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
      setServerStatus(t("settings.signedIn", { user: result.subject || result.user_id }));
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
        ? t("settings.loginErrorHint", { message })
        : message;
      setServerStatus(hint);
    }
  };

  const saveToken = async () => {
    setServerStatus(t("settings.savingToken"));
    try {
      const status = await getDesktopClient().invoke<ServerAuthStatus>("set_server_token", { token });
      setToken("");
      setAuth(status);
      setServerStatus(t("settings.tokenSaved"));
    } catch (err) {
      setServerStatus(err instanceof Error ? err.message : String(err));
    }
  };

  const syncNow = async () => {
    setServerStatus(t("settings.syncing"));
    try {
      await getDesktopClient().invoke("sync_state");
      setServerStatus(t("settings.stateSynced"));
      void connection.refresh();
    } catch (err) {
      setServerStatus(err instanceof Error ? err.message : String(err));
    }
  };

  return (
    <div className="screen settings">
      <header className="screen-header">
        <div>
          <h1>{t("nav.settings")}</h1>
          <div className="screen-subtitle">
            {state.loading
              ? t("settings.loading")
              : state.dirty
                ? t("settings.unsaved")
                : state.savedAt
                  ? t("settings.savedAt", { time: new Date(state.savedAt).toLocaleTimeString() })
                  : t("settings.allSaved")}
          </div>
        </div>
        <Button variant="primary" onClick={() => void save()} disabled={state.loading || state.saving}>
          {state.saving ? t("settings.saving") : t("settings.save")}
        </Button>
      </header>

      {state.error !== undefined && (
        <Card title={t("settings.errorTitle")} subtitle={state.error}>
          <Button onClick={() => void save()}>{t("settings.retrySave")}</Button>
        </Card>
      )}
      {state.loading && <Skeleton lines={6} />}

      <div className="settings-sections">
        <Card
          title={t("settings.serverCard")}
          subtitle={t("settings.serverCardSub")}
        >
          <div className="settings-grid">
            <Input
              label={t("settings.serverUrl")}
              value={state.settings.server_url ?? DEFAULT_SERVER_URL}
              onValueChange={(url) => dispatch({ type: "set_server_url", url })}
              placeholder={DEFAULT_SERVER_URL}
              hint={t("settings.serverUrlHint")}
            />
            <Input
              label={t("settings.serverProfileId")}
              value={state.settings.server_profile_id ?? ""}
              onValueChange={(profileId) => dispatch({ type: "set_server_profile", profileId })}
              placeholder="default"
              hint={t("settings.storedLocally")}
            />
            <Input
              label={t("settings.login")}
              value={loginName}
              onValueChange={setLoginName}
              placeholder="user"
              hint={t("settings.loginHint")}
            />
            <Input
              label={t("settings.password")}
              type="password"
              value={password}
              onValueChange={setPassword}
              placeholder="••••••••"
              hint={t("settings.tokenStorage")}
            />
            <Input
              label={t("settings.bearerToken")}
              type="password"
              value={token}
              onValueChange={setToken}
              placeholder={t("settings.tokenSource")}
              hint={t("settings.tokenStorage")}
            />
          </div>
          <div className="settings-stats">
            <div className="settings-stat">
              <span className="settings-stat-label">{t("settings.stateCol")}</span>
              <Badge tone={view.tone === "success" ? "success" : view.tone === "warning" ? "warning" : view.tone === "danger" ? "danger" : "neutral"}>
                {view.label}
              </Badge>
              {urlInfo !== null && (
                <Badge tone={urlInfo.eventsScheme === "wss" ? "success" : "neutral"}>{urlInfo.eventsScheme}</Badge>
              )}
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">{t("settings.scheme")}</span>
              {urlInfo === null ? (
                <Badge tone="danger">{t("settings.invalidUrlShort")}</Badge>
              ) : (
                <code>{urlInfo.scheme} · {urlInfo.eventsScheme}</code>
              )}
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">{t("settings.authCol")}</span>
              <Badge tone={auth?.auth_state === "authenticated" ? "success" : auth?.auth_state === "unauthenticated" ? "danger" : "neutral"}>
                {auth?.auth_state ?? "unconfigured"}
              </Badge>
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">{t("settings.protocolCol")}</span>
              <code>{ping?.protocol_version ?? view.protocolVersion}</code>
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">{t("settings.serverTime")}</span>
              <span>{ping?.server_time ? new Date(ping.server_time).toLocaleTimeString() : "—"}</span>
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">{t("settings.lastEvent")}</span>
              <span>{view.lastEventAt ? new Date(view.lastEventAt).toLocaleTimeString() : "—"}</span>
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">{t("settings.reconnectAttempts")}</span>
              <span>{view.reconnectAttempts}</span>
            </div>
          </div>
          <div className="settings-preview">{serverStatus ?? t("settings.notChecked")}</div>
          <div className="settings-actions">
            <Button size="sm" variant="primary" onClick={() => void signIn()} disabled={!loginName || !password}>
              {t("settings.signIn")}
            </Button>
            <Button size="sm" onClick={() => void saveToken()} disabled={!token}>
              {t("settings.saveToken")}
            </Button>
            <Button size="sm" onClick={() => void checkPing()}>
              {t("settings.checkProtocol")}
            </Button>
            <Button size="sm" onClick={() => void syncNow()}>
              {t("settings.syncState")}
            </Button>
            <Button size="sm" onClick={() => void connection.refresh()}>
              {t("settings.refreshStatus")}
            </Button>
          </div>
        </Card>

        <Card title={t("settings.appearance")}>
          <Select
            label={t("settings.theme")}
            value={state.settings.theme}
            options={[
              { value: "system", label: t("settings.themeSystem") },
              { value: "light", label: t("settings.themeLight") },
              { value: "dark", label: t("settings.themeDark") },
            ]}
            onValueChange={(theme) => {
              dispatch({ type: "set_theme", theme: theme as ThemeSetting });
              applyTheme(theme as ThemeSetting);
            }}
            hint={t("settings.themeHint")}
          />
          <Select
            label={t("settings.language")}
            value={state.settings.language ?? "system"}
            options={[
              { value: "system", label: t("settings.languageSystem") },
              { value: "ru", label: t("settings.languageRu") },
              { value: "en", label: t("settings.languageEn") },
            ]}
            onValueChange={(value) => {
              const language = value as NonNullable<AppSettings["language"]>;
              dispatch({ type: "set_language", value: language });
              storeLanguage(language);
              setLocale(resolveLocale(language));
              void getDesktopClient()
                .invoke("set_ui_locale", { locale: resolveLocale(language) })
                .catch(() => undefined);
            }}
            hint={t("settings.languageHint")}
          />
        </Card>

        <Card title={t("settings.notifications")} subtitle={t("settings.notificationsSub")}>
          <Toggle
            checked={state.settings.do_not_disturb}
            onChange={(value) => dispatch({ type: "set_dnd", value })}
            label={t("settings.dnd")}
            hint={t("settings.dndHint")}
          />
          <Select
            label={t("settings.minClass")}
            value={state.notifications.min_native_class}
            options={NOTIFICATION_CLASS_ORDER.map((cls) => ({ value: cls, label: cls }))}
            onValueChange={(value) =>
              dispatch({ type: "set_min_class", value: value as NotificationClass })
            }
          />
          <div className="settings-origins">
            <div className="field-label">{t("settings.perOrigin")}</div>
            {allOrigins.length === 0 && (
              <p className="settings-muted">
                {t("settings.perOriginEmpty")}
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
            {t("settings.preview", {
              origin: allOrigins[0] ?? "agent-1",
              outcome: shouldNotify(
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
                ? t("settings.willShow")
                : t("settings.willMute"),
            })}
          </div>
        </Card>

        <Card title={t("settings.startup")}>
          <Toggle
            checked={state.settings.launch_at_login}
            onChange={(value) => dispatch({ type: "set_launch_at_login", value })}
            label={t("settings.launchAtLogin")}
            hint={t("settings.launchHint")}
          />
        </Card>

        <Card title={t("settings.workstationCard")} subtitle={t("settings.workstationCardSub")}>
          <MyWorkstation />
        </Card>

        <Card title={t("settings.localEnvironment")} subtitle={t("settings.localEnvironmentSub")}>
          <LocalEnvironment />
        </Card>

        <Card title={t("settings.privacy")} subtitle={t("settings.privacySub")}>
          <div className="settings-stats">
            <div className="settings-stat">
              <span className="settings-stat-label">{t("settings.cachedEntities")}</span>
              <span>{view.cachedEntities ?? "—"}</span>
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">{t("settings.offlineQueue")}</span>
              <Badge tone={view.queuedMutations > 0 ? "warning" : "neutral"}>
                {t("settings.pendingBadge", { count: view.queuedMutations })}
              </Badge>
            </div>
            <div className="settings-stat">
              <span className="settings-stat-label">{t("settings.connectionLabel")}</span>
              <span>{view.label}</span>
            </div>
          </div>
          <p className="settings-muted">
            {t("settings.privacyNote")}
          </p>
        </Card>
      </div>
    </div>
  );
}
