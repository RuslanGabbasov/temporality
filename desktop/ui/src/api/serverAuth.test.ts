/**
 * Подключение и вход на сервер (§9.2 ТЗ next-ux-refactoring2).
 *
 * Вход — не «дополнительная настройка», а условие работы: сессии, диалоги и
 * очередь внимания живут на сервере. Проверяется то, что человек делает руками:
 * вводит адрес, логин и пароль, получает понятный отказ и понимает, вошёл ли.
 */

import { describe, expect, it } from "vitest";

import { explainLoginError, normalizeServerUrl } from "./serverAuth";

describe("адрес сервера", () => {
  it("принимает http и https и приводит к одному виду", () => {
    expect(normalizeServerUrl("http://localhost:3000")).toBe("http://localhost:3000");
    expect(normalizeServerUrl("  https://team.example.com/  ")).toBe("https://team.example.com");
  });

  it("отвергает то, что адресом не является", () => {
    expect(normalizeServerUrl("")).toBeNull();
    expect(normalizeServerUrl("   ")).toBeNull();
    expect(normalizeServerUrl("localhost:3000")).toBeNull();
    expect(normalizeServerUrl("ftp://server")).toBeNull();
  });
});

describe("объяснение отказа входа", () => {
  it("сервер отвечает одинаковым 401 — подсказка перечисляет причины", () => {
    // Защита от перебора: сервер не говорит, что именно неверно.
    expect(explainLoginError("401: unauthorized")).toBe("credentials");
    expect(explainLoginError("invalid login or password")).toBe("credentials");
  });

  it("прочие ошибки не выдаются за неверные данные", () => {
    expect(explainLoginError("connection refused")).toBe("other");
    expect(explainLoginError("server is unavailable")).toBe("other");
  });
});
