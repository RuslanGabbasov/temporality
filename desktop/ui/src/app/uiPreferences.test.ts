// @vitest-environment jsdom
/**
 * Разрешение настроек интерфейса (тема, локаль) при старте оболочки:
 * явный локальный выбор пользователя > сохранённые настройки приложения
 * (§15.2) > системные значения. Чистая логика — без DOM.
 */

import { afterEach, describe, expect, it } from "vitest";

import { adoptLocale, getLocale, setLocale, storedLanguageRaw } from "../i18n";
import { applyUiPreferences, resolveUiPreferences } from "./uiPreferences";

describe("resolveUiPreferences", () => {
  it("явный локальный выбор важнее настроек приложения", () => {
    const got = resolveUiPreferences(
      { theme: "dark", language: "ru" },
      { theme: "light", language: "en" },
    );
    expect(got).toEqual({ theme: "dark", language: "ru" });
  });

  it("без локального выбора берутся настройки приложения (localStorage веб-вью сброшен)", () => {
    const got = resolveUiPreferences(
      { theme: null, language: null },
      { theme: "dark", language: "ru" },
    );
    expect(got).toEqual({ theme: "dark", language: "ru" });
  });

  it("«system» — осознанный выбор, а не отсутствие выбора", () => {
    const got = resolveUiPreferences(
      { theme: "system", language: "system" },
      { theme: "dark", language: "ru" },
    );
    expect(got).toEqual({ theme: "system", language: "system" });
  });

  it("невалидные значения отбрасываются к system", () => {
    const got = resolveUiPreferences(
      { theme: "blue", language: "de" },
      { theme: "neon", language: "fr" },
    );
    expect(got).toEqual({ theme: "system", language: "system" });
  });

  it("нет ни локального выбора, ни настроек — system", () => {
    expect(resolveUiPreferences({ theme: null, language: null })).toEqual({
      theme: "system",
      language: "system",
    });
    expect(resolveUiPreferences({ theme: null, language: null }, null)).toEqual({
      theme: "system",
      language: "system",
    });
  });
});

describe("применение настроек при старте оболочки", () => {
  afterEach(() => {
    globalThis.localStorage?.clear();
    // Язык в модуле — общее состояние: не отдаём его соседним тестам.
    adoptLocale("en");
  });

  it("выбранный человеком язык переживает старт оболочки", () => {
    // Регрессия: setLocale менял язык только в памяти, а старт оболочки
    // заново выводил его из настроек и системы — выбранный русский
    // сбрасывался на английский при первом же открытии.
    globalThis.localStorage?.clear();
    setLocale("ru");
    expect(storedLanguageRaw()).toBe("ru");

    applyUiPreferences({ theme: "system", language: "system" });
    applyUiPreferences({ theme: "system" });

    expect(getLocale()).toBe("ru");
  });

  it("без выбора человека язык берётся из настроек, но не записывается как его выбор", () => {
    globalThis.localStorage?.clear();
    applyUiPreferences({ language: "ru" });

    expect(getLocale()).toBe("ru");
    // Ключа нет: человек язык не выбирал, и когда он поменяет настройку на
    // сервере, клиент должен за ней последовать, а не держаться «ru» навсегда.
    expect(storedLanguageRaw()).toBeNull();
  });
});
