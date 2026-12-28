/**
 * Настройки приложения — компактная панель (§9.2 ТЗ next-ux-refactoring2).
 *
 * Только то, что человек действительно настраивает: подключение к серверу,
 * оформление, уведомления, локальный исполнитель и запуск при входе. Никаких
 * панелей мониторинга: «Локальное окружение» со списком всех операций
 * исполнения удалено — им было невозможно пользоваться, а для работы оно не
 * нужно (§2.3 «не усложнять интерфейс ради демонстрации возможностей»).
 */

import { useEffect, useState } from "react";

import type { AppSettings, NotificationClass } from "../../api/types";
import { getDesktopClient } from "../../api/client";
import { Badge, Button, Input, Modal, Select, Toggle } from "../../design";
import { applyTheme, type ThemeSetting } from "../../design";
import { resolveLocale, setLocale, storeLanguage, useLocale, type LanguageSetting } from "../../i18n";
import { useConnectionStatus } from "../../app/connection";
import "./settings.css";

export interface SettingsPanelProps {
  onClose: () => void;
}

export function SettingsPanel({ onClose }: SettingsPanelProps) {
  const { t } = useLocale();
  const connection = useConnectionStatus();
  const [settings, setSettings] = useState<AppSettings | undefined>();
  const [serverUrl, setServerUrl] = useState("");
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState(false);
  const [executor, setExecutor] = useState<string | undefined>();

  useEffect(() => {
    void getDesktopClient()
      .invoke<AppSettings>("get_settings")
      .then((loaded) => {
        setSettings(loaded);
        setServerUrl(loaded.server_url ?? "");
      })
      .catch(() => undefined);
    // Состояние локального исполнителя — одной строкой, без списка операций.
    void getDesktopClient()
      .invoke<{ id: string; name?: string; connection_state: string }[]>("list_execution_nodes")
      .then((nodes) => {
        const node = nodes?.[0];
        setExecutor(node === undefined ? undefined : `${node.name ?? node.id} · ${node.connection_state}`);
      })
      .catch(() => setExecutor(undefined));
  }, []);

  const patch = async (next: Partial<AppSettings>): Promise<void> => {
    if (settings === undefined) return;
    const merged = { ...settings, ...next };
    setSettings(merged);
    setSaved(false);
    try {
      await getDesktopClient().invoke("update_settings", { settings: merged });
      setSaved(true);
    } catch {
      // Настройка не сохранилась — состояние осталось прежним на сервере.
    }
  };

  const connect = async (): Promise<void> => {
    setBusy(true);
    setSaved(false);
    try {
      await getDesktopClient().invoke("update_settings", {
        settings: { ...settings, server_url: serverUrl },
      });
      await getDesktopClient().invoke("sync_now");
      await connection.refresh();
      setSaved(true);
    } finally {
      setBusy(false);
    }
  };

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
            <Button variant="secondary" size="sm" disabled={busy} onClick={() => void connect()}>
              {t("settings.apply")}
            </Button>
          </div>
          <p className="settings__status">
            <Badge tone={connection.view.tone === "success" ? "success" : "warning"}>{connection.view.label}</Badge>
            {saved && <span className="muted">{t("settings.saved")}</span>}
          </p>
        </section>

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

export type { NotificationClass };
