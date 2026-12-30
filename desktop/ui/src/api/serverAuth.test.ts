/**
 * Подключение и вход на сервер (§9.2 ТЗ next-ux-refactoring2).
 *
 * Вход — не «дополнительная настройка», а условие работы: сессии, диалоги и
 * очередь внимания живут на сервере. Проверяется то, что человек делает руками:
 * вводит адрес, логин и пароль, получает понятный отказ и понимает, вошёл ли.
 */

import { afterEach, describe, expect, it, vi } from "vitest";

import { setDesktopClient, type DesktopClient } from "./client";
import { explainLoginError, normalizeServerUrl, signIn } from "./serverAuth";
import type { AppSettings } from "./types";

function clientWith(invoke: ReturnType<typeof vi.fn>): DesktopClient {
  return {
    invoke: invoke as DesktopClient["invoke"],
    subscribe: () => () => undefined,
    send: () => undefined,
  };
}

afterEach(() => setDesktopClient(null));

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

describe("вход на сервер", () => {
  it("передаёт в update_settings полный AppSettings, а не один server_url", async () => {
    const current: AppSettings = {
      theme: "dark",
      language: "ru",
      server_url: "http://localhost:8090",
      do_not_disturb: true,
      launch_at_login: false,
      last_login: "ruslan",
    };
    const invoke = vi.fn(async (cmd: string, args?: Record<string, unknown>) => {
      if (cmd === "get_settings") return current;
      if (cmd === "update_settings") {
        const settings = args?.settings as Partial<AppSettings>;
        if (typeof settings?.theme !== "string") {
          throw new Error("invalid args `settings` for command `update_settings`: missing field `theme`");
        }
        return { ...current, ...settings };
      }
      if (cmd === "login_server") {
        return { token: "token", user_id: "ruslan", subject: "ruslan" };
      }
      throw new Error(`unexpected command: ${cmd}`);
    });
    setDesktopClient(clientWith(invoke));

    const result = await signIn({
      serverUrl: "http://localhost:9000",
      login: "ruslan",
      password: "secret",
    });

    expect(result.user_id).toBe("ruslan");
    expect(invoke).toHaveBeenCalledWith("update_settings", {
      settings: { ...current, server_url: "http://localhost:9000" },
    });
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
