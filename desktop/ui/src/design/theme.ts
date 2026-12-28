/**
 * Тема оформления: system | light | dark (§18.4).
 * Значение хранится локально (настройки UI) и применяется атрибутом
 * `data-theme` на <html>; `system` снимает атрибут и следует ОС.
 */

export type ThemeSetting = "system" | "light" | "dark";
export type ResolvedTheme = "light" | "dark";

const THEME_KEY = "temporality.theme";

/** Чистое разрешение темы — тестируется без DOM. */
export function resolveTheme(setting: ThemeSetting, prefersDark: boolean): ResolvedTheme {
  if (setting === "system") return prefersDark ? "dark" : "light";
  return setting;
}

export function isThemeSetting(value: unknown): value is ThemeSetting {
  return value === "system" || value === "light" || value === "dark";
}

export function loadStoredTheme(): ThemeSetting {
  try {
    const raw = globalThis.localStorage?.getItem(THEME_KEY);
    return isThemeSetting(raw) ? raw : "system";
  } catch {
    return "system";
  }
}

/** Сырое значение ключа темы (null — выбора не было): для resolveUiPreferences
 *  различает «пользователь выбрал system» и «ключа нет вообще». */
export function storedThemeRaw(): string | null {
  try {
    return globalThis.localStorage?.getItem(THEME_KEY) ?? null;
  } catch {
    return null;
  }
}

export function storeTheme(setting: ThemeSetting): void {
  try {
    globalThis.localStorage?.setItem(THEME_KEY, setting);
  } catch {
    // localStorage недоступен (приватный режим) — тема применяется без сохранения.
  }
}

export function applyTheme(setting: ThemeSetting): void {
  const root = globalThis.document?.documentElement;
  if (!root) return;
  if (setting === "system") {
    root.removeAttribute("data-theme");
  } else {
    root.setAttribute("data-theme", setting);
  }
  storeTheme(setting);
}

export function systemPrefersDark(): boolean {
  const match = globalThis.matchMedia?.("(prefers-color-scheme: dark)");
  return match?.matches ?? false;
}

/**
 * Тема, применённая к документу прямо сейчас: явный выбор человека важнее
 * системной настройки. Нужна там, где цвет нельзя выразить токеном — например,
 * палитре терминала, у которой своя семантика и два набора цветов.
 */
export function currentTheme(): ResolvedTheme {
  const root = globalThis.document?.documentElement;
  const explicit = root?.getAttribute("data-theme");
  if (explicit === "dark" || explicit === "light") return explicit;
  return systemPrefersDark() ? "dark" : "light";
}
