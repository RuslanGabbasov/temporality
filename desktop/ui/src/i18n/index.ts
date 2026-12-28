/**
 * Лёгкий i18n-слой без внешних зависимостей: словари ru/en, текущая локаль,
 * подстановка {vars}, React-контекст для перерисовки при смене языка.
 *
 * Выбор языка хранится в localStorage («temporality.locale») и
 * синхронизируется с полем `language` настроек приложения (update_settings).
 */

import { createContext, createElement, useCallback, useContext, useEffect, useMemo, useState } from "react";
import type { ReactNode } from "react";

import { ru } from "./ru";
import { en } from "./en";

export type Locale = "ru" | "en";
export type LanguageSetting = "system" | "ru" | "en";
export type MessageKey = keyof typeof ru;
export type MessageVars = Record<string, string | number>;

export const LOCALE_STORAGE_KEY = "temporality.locale";

const dictionaries: Record<Locale, Record<string, string>> = { ru, en };

const LOCALE_TAGS: Record<Locale, string> = { ru: "ru-RU", en: "en-US" };

/** «Системная» локаль: ru* → ru, иначе en. */
export function detectLocale(): Locale {
  const nav = (globalThis as { navigator?: { language?: string } }).navigator;
  const lang = nav?.language ?? "";
  return lang.toLowerCase().startsWith("ru") ? "ru" : "en";
}

export function resolveLocale(setting: LanguageSetting): Locale {
  return setting === "system" ? detectLocale() : setting;
}

export function isLanguageSetting(value: unknown): value is LanguageSetting {
  return value === "system" || value === "ru" || value === "en";
}

export function getStoredLanguage(): LanguageSetting {
  const value = storedLanguageRaw();
  return isLanguageSetting(value) ? value : "system";
}

export function storeLanguage(setting: LanguageSetting): void {
  try {
    // «system» сохраняется как явный выбор (не снятие ключа): без этого
    // осознанное «следовать системе» неотличимо от отсутствия выбора.
    (globalThis as { localStorage?: Storage }).localStorage?.setItem(LOCALE_STORAGE_KEY, setting);
  } catch {
    // Хранилище недоступно (приватный режим) — язык применяется без сохранения.
  }
}

/** Сырое значение ключа языка (null — выбора не было): для resolveUiPreferences. */
export function storedLanguageRaw(): string | null {
  try {
    return (globalThis as { localStorage?: Storage }).localStorage?.getItem(LOCALE_STORAGE_KEY) ?? null;
  } catch {
    return null;
  }
}

let current: Locale = resolveLocale(getStoredLanguage());
const listeners = new Set<(locale: Locale) => void>();

export function getLocale(): Locale {
  return current;
}

/** BCP-47 тег для toLocaleDateString/toLocaleTimeString. */
export function getLocaleTag(): string {
  return LOCALE_TAGS[current];
}

/**
 * Переключение языка — выбор человека: он сохраняется на этой машине и
 * переживает перезапуск. Без сохранения запуск оболочки заново выводил язык
 * из настроек и системы, и выбранный в этом сеансе русский сбрасывался.
 */
export function setLocale(locale: Locale): void {
  storeLanguage(locale);
  if (current === locale) return;
  current = locale;
  for (const listener of listeners) listener(locale);
}

/**
 * Язык, выведенный из настроек приложения или системы, а не выбранный
 * человеком: применяется, но не записывается как его выбор — иначе первая же
 * загрузка превратила бы «следовать системе» в закреплённый язык.
 */
export function adoptLocale(locale: Locale): void {
  if (current === locale) return;
  current = locale;
  for (const listener of listeners) listener(locale);
}

export function subscribeLocale(listener: (locale: Locale) => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function translate(locale: Locale, key: MessageKey, vars?: MessageVars): string {
  const template = dictionaries[locale][key] ?? dictionaries.en[key] ?? String(key);
  if (!vars) return template;
  return template.replace(/\{(\w+)\}/g, (match, name: string) =>
    name in vars ? String(vars[name]) : match,
  );
}

/** Перевод строки текущей локали с подстановкой {name}. */
export function t(key: MessageKey, vars?: MessageVars): string {
  return translate(current, key, vars);
}

interface LocaleContextValue {
  locale: Locale;
  setLocale: (locale: Locale) => void;
  t: (key: MessageKey, vars?: MessageVars) => string;
}

// Fallback без провайдера: локаль читается живой (как t) — иначе тесты и
// обособленные компоненты навсегда видят локаль, застывшую при загрузке.
const fallbackValue: LocaleContextValue = {
  get locale() {
    return current;
  },
  setLocale,
  t,
};

const LocaleContext = createContext<LocaleContextValue | null>(null);

export function I18nProvider({ children }: { children: ReactNode }) {
  const [locale, setLocaleState] = useState<Locale>(getLocale);
  useEffect(() => subscribeLocale(setLocaleState), []);
  const set = useCallback((next: Locale) => setLocale(next), []);
  const value = useMemo<LocaleContextValue>(
    () => ({ locale, setLocale: set, t: (key, vars) => translate(locale, key, vars) }),
    [locale, set],
  );
  return createElement(LocaleContext.Provider, { value }, children);
}

/** Подписка на локаль: перерисовка компонента при смене языка. */
export function useLocale(): LocaleContextValue {
  return useContext(LocaleContext) ?? fallbackValue;
}
