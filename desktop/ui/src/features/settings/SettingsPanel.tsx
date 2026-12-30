/**
 * Настройки приложения — компактная панель (§9.2 ТЗ next-ux-refactoring2).
 *
 * Только то, что человек действительно настраивает: подключение к серверу и
 * вход, оформление, уведомления, локальный исполнитель и запуск при входе.
 *
 * Форма входа здесь обязательна, а не «дополнительно»: сессии, диалоги и
 * очередь внимания живут на сервере, и без входа рабочее место пустое. Вход
 * возможен двумя путями — логином с паролем и готовым токеном (OIDC или
 * выданным вручную).
 *
 * Никаких панелей мониторинга: прежнее «Локальное окружение» со списком всех
 * операций исполнения удалено — им было невозможно пользоваться.
 */

import { useEffect, useState } from "react";

import type { AppSettings } from "../../api/types";
import { getDesktopClient } from "../../api/client";
import { updateAppSettings } from "../../api/settings";
import { Badge, Button, Input, Modal, Select, Toggle } from "../../design";
import { applyTheme, type ThemeSetting } from "../../design";
import { resolveLocale, setLocale, storeLanguage, useLocale, type LanguageSetting } from "../../i18n";
import { useConnectionStatus } from "../../app/connection";
import {
  explainLoginError,
  loadAuthStatus,
  normalizeServerUrl,
  pingServer,
  signIn,
  signInWithToken,
  syncState,
  type ServerAuthStatus,
} from "../../api/serverAuth";
import "./settings.css";

export interface SettingsPanelProps {
  onClose: () => void;
}

export function SettingsPanel({ onClose }: SettingsPanelProps) {
  const { t } = useLocale();
  const connection = useConnectionStatus();
  const [settings, setSettings] = useState<AppSettings | undefined>();
  const [serverUrl, setServerUrl] = useState("");
  const [login, setLogin] = useState("");
  const [password, setPassword] = useState("");
  const [token, setToken] = useState("");
  const [tokenOpen, setTokenOpen] = useState(false);
  const [auth, setAuth] = useState<ServerAuthStatus | null>(null);
  const [status, setStatus] = useState<string | undefined>();
  const [statusTone, setStatusTone] = useState<"ok" | "error" | "info">("info");
  const [busy, setBusy] = useState(false);
  const [executor, setExecutor] = useState<string | undefined>();

  useEffect(() => {
    void getDesktopClient()
      .invoke<AppSettings>("get_settings")
      .then((loaded) => {
        setSettings(loaded);
        setServerUrl(loaded.server_url ?? "");
        setLogin(loaded.last_login ?? "");
      })
      .catch(() => undefined);
    void loadAuthStatus().then(setAuth);
    // Состояние локального исполнителя — одной строкой, без списка операций.
    void getDesktopClient()
      .invoke<{ id: string; name?: string; host_user?: string; owner?: string; connection_state: string }[]>("list_execution_nodes")
      .then((nodes) => {
        // Первым приходит своя машина, а не первая запись в реестре сервера.
        const node = nodes?.[0];
        setExecutor(node === undefined ? undefined : `${node.name ?? node.host_user ?? node.owner ?? node.id} · ${node.connection_state}`);
      })
      .catch(() => setExecutor(undefined));
  }, []);

  const patch = async (next: Partial<AppSettings>): Promise<void> => {
    if (settings === undefined) return;
    const merged = { ...settings, ...next };
    setSettings(merged);
    try {
      await getDesktopClient().invoke("update_settings", { settings: merged });
    } catch {
      // Настройка не сохранилась — состояние осталось прежним на сервере.
    }
  };

  const say = (text: string, tone: "ok" | "error" | "info"): void => {
    setStatus(text);
    setStatusTone(tone);
  };

  const checkConnection = async (): Promise<void> => {
    const normalized = normalizeServerUrl(serverUrl);
    if (normalized === null) {
      say(t("settings.invalidUrl"), "error");
      return;
    }
    setBusy(true);
    say(t("settings.checking"), "info");
    try {
      const saved = await updateAppSettings({ server_url: normalized });
      setSettings(saved);
      const ping = await pingServer();
      say(t("settings.serverStatus", { info: ping.protocol_version }), "ok");
    } catch (err) {
      say(err instanceof Error ? err.message : String(err), "error");
    } finally {
      setBusy(false);
    }
  };

  const doSignIn = async (): Promise<void> => {
    const normalized = normalizeServerUrl(serverUrl);
    if (normalized === null) {
      say(t("settings.invalidUrl"), "error");
      return;
    }
    if (login.trim() === "" || password === "") {
      say(t("settings.loginRequired"), "error");
      return;
    }
    setBusy(true);
    say(t("settings.signingIn"), "info");
    try {
      await signIn({ serverUrl: normalized, login: login.trim(), password });
      // Пароль не задерживается в состоянии ни на секунду дольше нужного.
      setPassword("");
      setAuth(await loadAuthStatus());
      // Состояние входа показывает бейдж выше — здесь только итог действия,
      // иначе одно и то же сообщалось бы дважды.
      say(t("settings.signedIn"), "ok");
      void connection.refresh();
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      setPassword("");
      say(
        explainLoginError(message) === "credentials" ? t("settings.loginErrorHint") : message,
        "error",
      );
    } finally {
      setBusy(false);
    }
  };

  const doSignInWithToken = async (): Promise<void> => {
    if (token.trim() === "") return;
    setBusy(true);
    say(t("settings.savingToken"), "info");
    try {
      const result = await signInWithToken(token.trim());
      setToken("");
      setAuth(result);
      say(t("settings.tokenSaved"), "ok");
      void connection.refresh();
    } catch (err) {
      say(err instanceof Error ? err.message : String(err), "error");
    } finally {
      setBusy(false);
    }
  };

  const doSync = async (): Promise<void> => {
    setBusy(true);
    say(t("settings.syncing"), "info");
    try {
      await syncState();
      say(t("settings.stateSynced"), "ok");
      void connection.refresh();
    } catch (err) {
      say(err instanceof Error ? err.message : String(err), "error");
    } finally {
      setBusy(false);
    }
  };

  const signedIn = auth?.auth_state === "authenticated";

  return (
    <Modal open title={t("settings.title")} onClose={onClose} size="md">
      <div className="settings">
        <section className="settings__group">
          <h3>{t("settings.connection")}</h3>
          <div className="settings__row">
            <Input
              value={serverUrl}
              onValueChange={setServerUrl}
              placeholder="http://server:3000"
              aria-label={t("settings.serverUrl")}
            />
            <Button variant="secondary" size="sm" disabled={busy} onClick={() => void checkConnection()}>
              {t("settings.check")}
            </Button>
          </div>
          <p className="settings__status">
            <Badge tone={connection.view.tone === "success" ? "success" : "warning"}>{connection.view.label}</Badge>
            {connection.view.queuedMutations > 0 && (
              <Button variant="ghost" size="sm" disabled={busy} onClick={() => void doSync()}>
                {t("settings.syncNow")}
              </Button>
            )}
          </p>
        </section>

        {/* Вход: без него рабочее место пустое — сессии живут на сервере. */}
        <section className="settings__group">
          <h3>{t("settings.signIn")}</h3>
          <p className="settings__status">
            {signedIn ? (
              <Badge tone="success">
                {t("settings.signedInAs", { user: auth?.user_id ?? login })}
              </Badge>
            ) : (
              <Badge tone="neutral">{t("settings.notSignedIn")}</Badge>
            )}
          </p>
          <div className="settings__row">
            <Input
              value={login}
              onValueChange={setLogin}
              placeholder={t("settings.login")}
              aria-label={t("settings.login")}
              autoComplete="username"
            />
            <Input
              type="password"
              value={password}
              onValueChange={setPassword}
              placeholder={t("settings.password")}
              aria-label={t("settings.password")}
              autoComplete="current-password"
            />
            <Button variant="primary" size="sm" disabled={busy} onClick={() => void doSignIn()}>
              {t("settings.signInAction")}
            </Button>
          </div>
          <button
            type="button"
            className="settings__token-toggle"
            aria-expanded={tokenOpen}
            onClick={() => setTokenOpen((value) => !value)}
          >
            {tokenOpen ? t("settings.hideToken") : t("settings.useToken")}
          </button>
          {tokenOpen && (
            <div className="settings__row">
              <Input
                type="password"
                value={token}
                onValueChange={setToken}
                placeholder={t("settings.tokenPlaceholder")}
                aria-label={t("settings.token")}
                autoComplete="off"
              />
              <Button variant="secondary" size="sm" disabled={busy} onClick={() => void doSignInWithToken()}>
                {t("settings.saveToken")}
              </Button>
            </div>
          )}
          <p className="muted settings__note">{t("settings.credentialsNote")}</p>
        </section>

        {status !== undefined && (
          <p className={`settings__message settings__message--${statusTone}`} role="status">
            {status}
          </p>
        )}

        <section className="settings__group">
          <h3>{t("settings.appearance")}</h3>
          <Select
            label={t("settings.theme")}
            value={(settings?.theme as ThemeSetting) ?? "system"}
            options={[
              { value: "system", label: t("settings.themeSystem") },
              { value: "light", label: t("settings.themeLight") },
              { value: "dark", label: t("settings.themeDark") },
            ]}
            onValueChange={(value) => {
              applyTheme(value as ThemeSetting);
              void patch({ theme: value as AppSettings["theme"] });
            }}
          />
          <Select
            label={t("settings.language")}
            value={(settings?.language as LanguageSetting) ?? "system"}
            options={[
              { value: "system", label: t("settings.languageSystem") },
              { value: "ru", label: t("settings.languageRu") },
              { value: "en", label: t("settings.languageEn") },
            ]}
            onValueChange={(value) => {
              const language = value as LanguageSetting;
              storeLanguage(language);
              setLocale(resolveLocale(language));
              void getDesktopClient()
                .invoke("set_ui_locale", { locale: resolveLocale(language) })
                .catch(() => undefined);
              void patch({ language: language as AppSettings["language"] });
            }}
          />
        </section>

        <section className="settings__group">
          <h3>{t("settings.notifications")}</h3>
          <Toggle
            checked={settings?.do_not_disturb ?? false}
            onChange={(value) => void patch({ do_not_disturb: value })}
            label={t("settings.dnd")}
            hint={t("settings.dndHint")}
          />
        </section>

        <section className="settings__group">
          <h3>{t("settings.localExecutor")}</h3>
          <p className="muted">
            {executor === undefined ? t("settings.executorUnknown") : t("settings.executorState", { state: executor })}
          </p>
        </section>

        <section className="settings__group">
          <Toggle
            checked={settings?.launch_at_login ?? false}
            onChange={(value) => void patch({ launch_at_login: value })}
            label={t("settings.launchAtLogin")}
          />
        </section>
      </div>
    </Modal>
  );
}
