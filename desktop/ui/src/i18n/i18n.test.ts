import { afterEach, describe, expect, it, vi } from "vitest";
import { renderToString } from "react-dom/server";
import { createElement } from "react";

import { ru } from "./ru";
import { en } from "./en";
import {
  I18nProvider,
  adoptLocale,
  detectLocale,
  getLocale,
  getStoredLanguage,
  resolveLocale,
  setLocale,
  storeLanguage,
  storedLanguageRaw,
  subscribeLocale,
  t,
  translate,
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
    expect(translate("en", "progress.tool", { tool: "shell" })).toBe("Tool: shell");
    expect(translate("ru", "progress.tool", { tool: "shell" })).toBe("Инструмент: shell");
  });

  it("keeps unknown placeholders untouched", () => {
    expect(translate("en", "progress.tool", {})).toBe("Tool: {tool}");
    expect(translate("ru", "ws.repositories", { count: "2" })).toBe("репозиториев: 2");
  });

  it("uses the current locale", () => {
    setLocale("ru");
    expect(t("common.close")).toBe("Закрыть");
    setLocale("en");
    expect(t("common.close")).toBe("Close");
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

  it("явный setLocale сохраняется как выбор, а adoptLocale — нет", () => {
    const data = new Map<string, string>();
    vi.stubGlobal("localStorage", {
      getItem: (key: string) => data.get(key) ?? null,
      setItem: (key: string, value: string) => void data.set(key, value),
      removeItem: (key: string) => void data.delete(key),
    });
    setLocale("ru");
    expect(getStoredLanguage()).toBe("ru");

    data.clear();
    adoptLocale("ru");
    expect(getLocale()).toBe("ru");
    expect(storedLanguageRaw(), "выведенный язык не записывается как выбор").toBeNull();
  });

  it("недоступное хранилище не мешает переключить язык", () => {
    vi.stubGlobal("localStorage", {
      getItem: () => {
        throw new Error("denied");
      },
      setItem: () => {
        throw new Error("denied");
      },
      removeItem: () => undefined,
    });
    expect(() => setLocale("ru")).not.toThrow();
    expect(getLocale()).toBe("ru");
    expect(storedLanguageRaw()).toBeNull();
  });
});
