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

export function getStoredLanguage(): LanguageSetting {
  const value = (globalThis as { localStorage?: Storage }).localStorage?.getItem(LOCALE_STORAGE_KEY);
  return value === "ru" || value === "en" || value === "system" ? value : "system";
}

/** Сырое значение ключа языка (null — выбора не было): для resolveUiPreferences
 *  различает «пользователь выбрал system» и «ключа нет вообще». */
export function storedLanguageRaw(): string | null {
  try {
    return (globalThis as { localStorage?: Storage }).localStorage?.getItem(LOCALE_STORAGE_KEY) ?? null;
  } catch {
    return null;
  }
}

export function storeLanguage(setting: LanguageSetting): void {
  // «system» сохраняется как явный выбор (не снятие ключа): без этого
  // осознанное «следовать системе» неотличимо от отсутствия выбора.
  (globalThis as { localStorage?: Storage }).localStorage?.setItem(LOCALE_STORAGE_KEY, setting);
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

export function setLocale(locale: Locale): void {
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

/** Русские формы множественного числа: one (1), few (2–4), many (прочие). */
export function pluralForm(count: number): "one" | "few" | "many" {
  const mod10 = count % 10;
  const mod100 = count % 100;
  if (mod10 === 1 && mod100 !== 11) return "one";
  if (mod10 >= 2 && mod10 <= 4 && (mod100 < 12 || mod100 > 14)) return "few";
  return "many";
}

/** Перевод с учётом формы множественного числа: ключи `key_one|few|many`. */
export function tPlural(key: string, count: number, vars?: MessageVars): string {
  return t(`${key}_${pluralForm(count)}` as MessageKey, { count, ...vars });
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
