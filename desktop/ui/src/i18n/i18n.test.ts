import { afterEach, describe, expect, it, vi } from "vitest";
import { renderToString } from "react-dom/server";
import { createElement } from "react";

import { ru } from "./ru";
import { en } from "./en";
import {
  I18nProvider,
  detectLocale,
  getLocale,
  getStoredLanguage,
  pluralForm,
  resolveLocale,
  setLocale,
  storeLanguage,
  subscribeLocale,
  t,
  translate,
  tPlural,
  useLocale,
} from "./index";

afterEach(() => {
  vi.unstubAllGlobals();
  setLocale("en");
});

describe("dictionaries", () => {
  it("ru and en cover the same keys", () => {
    expect(Object.keys(ru).sort()).toEqual(Object.keys(en).sort());
  });

  it("no empty translations", () => {
    for (const [key, value] of Object.entries({ ...ru, ...en })) {
      expect(value.trim().length, key).toBeGreaterThan(0);
    }
  });
});

describe("t / translate", () => {
  it("substitutes {vars}", () => {
    expect(translate("en", "quick.created", { title: "Report" })).toBe("Created: Report");
    expect(translate("ru", "quick.created", { title: "Отчёт" })).toBe("Создано: Отчёт");
  });

  it("keeps unknown placeholders untouched", () => {
    expect(translate("en", "quick.created", {})).toBe("Created: {title}");
    expect(translate("ru", "sidebar.protocol", { version: "1" })).toBe("Протокол 1");
  });

  it("uses the current locale", () => {
    setLocale("ru");
    expect(t("common.close")).toBe("Закрыть");
    setLocale("en");
    expect(t("common.close")).toBe("Close");
  });
});

describe("tPlural", () => {
  it("picks plural forms", () => {
    expect(pluralForm(1)).toBe("one");
    expect(pluralForm(2)).toBe("few");
    expect(pluralForm(5)).toBe("many");
    expect(pluralForm(11)).toBe("many");
    expect(pluralForm(21)).toBe("one");
    expect(pluralForm(102)).toBe("few");
  });

  it("translates counted strings", () => {
    setLocale("en");
    expect(tPlural("sidebar.agentsRunning", 1)).toBe("1 agent running");
    expect(tPlural("sidebar.agentsRunning", 3)).toBe("3 agents running");
    setLocale("ru");
    expect(tPlural("sidebar.agentsRunning", 1)).toBe("1 агент в работе");
    expect(tPlural("sidebar.agentsRunning", 3)).toBe("3 агента в работе");
    expect(tPlural("sidebar.agentsRunning", 5)).toBe("5 агентов в работе");
  });
});

describe("locale detection", () => {
  it("maps navigator.language to ru/en", () => {
    vi.stubGlobal("navigator", { language: "ru-RU" });
    expect(detectLocale()).toBe("ru");
    vi.stubGlobal("navigator", { language: "RU" });
    expect(detectLocale()).toBe("ru");
    vi.stubGlobal("navigator", { language: "en-US" });
    expect(detectLocale()).toBe("en");
    vi.stubGlobal("navigator", { language: "de-DE" });
    expect(detectLocale()).toBe("en");
    vi.stubGlobal("navigator", undefined);
    expect(detectLocale()).toBe("en");
  });

  it("resolves the system setting", () => {
    vi.stubGlobal("navigator", { language: "ru-RU" });
    expect(resolveLocale("system")).toBe("ru");
    expect(resolveLocale("en")).toBe("en");
    expect(resolveLocale("ru")).toBe("ru");
  });
});

describe("locale switching", () => {
  it("notifies subscribers and updates t()", () => {
    const seen: string[] = [];
    const unsubscribe = subscribeLocale((locale) => seen.push(locale));
    setLocale("ru");
    expect(getLocale()).toBe("ru");
    expect(t("common.close")).toBe("Закрыть");
    setLocale("ru");
    setLocale("en");
    unsubscribe();
    setLocale("ru");
    expect(seen).toEqual(["ru", "en"]);
    expect(t("common.close")).toBe("Закрыть");
  });

  it("persists the choice in localStorage", () => {
    const data = new Map<string, string>();
    vi.stubGlobal("localStorage", {
      getItem: (key: string) => data.get(key) ?? null,
      setItem: (key: string, value: string) => void data.set(key, value),
      removeItem: (key: string) => void data.delete(key),
    });
    expect(getStoredLanguage()).toBe("system");
    storeLanguage("ru");
    expect(getStoredLanguage()).toBe("ru");
    storeLanguage("system");
    expect(getStoredLanguage()).toBe("system");
  });

  it("re-renders consumers via useLocale()", () => {
    setLocale("ru");
    const probe = () => createElement("span", null, useLocale().t("common.loading"));
    const html = renderToString(createElement(I18nProvider, null, createElement(probe)));
    expect(html).toContain("Загрузка");
    setLocale("en");
    expect(renderToString(createElement(I18nProvider, null, createElement(probe)))).toContain("Loading");
  });
});
