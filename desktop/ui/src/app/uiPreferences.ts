/**
 * Применение настроек интерфейса (тема, локаль) — в том числе при старте
 * оболочки.
 *
 * Раньше тема и локаль применялись только экраном настроек: при запуске клиент
 * показывал дефолты, пока пользователь не перекликал селекторы заново (issue:
 * «Тема и локаль не применяются в десктоп-клиенте пока в настройки не
 * перейдешь»). Причина: источник истины — AppSettings (§15.2) — при старте не
 * читался, а localStorage веб-вью не переживает переустановки.
 *
 * Приоритет: явный локальный выбор пользователя (последнее действие) >
 * сохранённые настройки приложения (§15.2) > системные значения.
 */

import { getDesktopClient } from "../api/client";
import { applyTheme, isThemeSetting, storedThemeRaw, type ThemeSetting } from "../design";
import {
  resolveLocale,
  setLocale,
  storeLanguage,
  storedLanguageRaw,
  type LanguageSetting,
} from "../i18n";

/** Значения настроек интерфейса из AppSettings (тема/локаль строками). */
export interface UiPreferenceHints {
  theme?: string;
  language?: string;
}

function isLanguageSetting(value: unknown): value is LanguageSetting {
  return value === "system" || value === "ru" || value === "en";
}

/** Чистое разрешение предпочтений — тестируется без DOM. */
export function resolveUiPreferences(
  stored: { theme: string | null; language: string | null },
  settings?: UiPreferenceHints | null,
): { theme: ThemeSetting; language: LanguageSetting } {
  const theme: ThemeSetting = isThemeSetting(stored.theme)
    ? stored.theme
    : isThemeSetting(settings?.theme)
      ? settings.theme
      : "system";
  const language: LanguageSetting = isLanguageSetting(stored.language)
    ? stored.language
    : isLanguageSetting(settings?.language)
      ? settings.language
      : "system";
  return { theme, language };
}

/** Применяет тему и локаль (DOM + локализация нативной оболочки). */
export function applyUiPreferences(settings?: UiPreferenceHints | null): void {
  const resolved = resolveUiPreferences(
    { theme: storedThemeRaw(), language: storedLanguageRaw() },
    settings,
  );
  applyTheme(resolved.theme);
  storeLanguage(resolved.language);
  setLocale(resolveLocale(resolved.language));
  // Меню трея живёт в нативном слое — его язык следует за интерфейсом.
  void getDesktopClient()
    .invoke("set_ui_locale", { locale: resolveLocale(resolved.language) })
    .catch(() => undefined);
}
