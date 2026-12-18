/**
 * Разрешение настроек интерфейса (тема, локаль) при старте оболочки:
 * явный локальный выбор пользователя > сохранённые настройки приложения
 * (§15.2) > системные значения. Чистая логика — без DOM.
 */

import { describe, expect, it } from "vitest";

import { resolveUiPreferences } from "./uiPreferences";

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
