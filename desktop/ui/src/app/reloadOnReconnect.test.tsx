// @vitest-environment jsdom
/**
 * «Список сессий в десктоп-клиенте не восстанавливается, если не было связи
 * на момент запуска».
 *
 * Офлайн-старт оставлял пустой рейк навсегда: перезагрузка была только на
 * маунте. Проверяем, что при восстановлении связи (hello_ack) и при доезде
 * снимка State Sync списки сессий и проектов перечитываются, а рабочее место
 * возвращается к последней сессии (§13.E).
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type { ServerMessage } from "../api/types";
import { MockDesktopClient } from "../api/mock";
import { setDesktopClient } from "../api/client";
import { setLocale } from "../i18n";
import { AppShell } from "./AppShell";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;

beforeEach(() => {
  globalThis.localStorage?.clear();
  setLocale("ru");
  client = new MockDesktopClient();
  setDesktopClient(client);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
  document.body.innerHTML = "";
  setDesktopClient(null);
  setLocale("en");
});

async function settle(): Promise<void> {
  for (let i = 0; i < 8; i += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 15));
    });
  }
}

/** Сервер недоступен: списки и статус подключения отвечают ошибкой. */
function goOffline(): () => void {
  const original = client.invoke.bind(client);
  client.invoke = (async (cmd: string, args?: Record<string, unknown>) => {
    if (cmd === "list_work_sessions" || cmd === "get_connection_status" || cmd === "list_projects") {
      throw new Error("сервер не подключён");
    }
    return original(cmd, args);
  }) as typeof client.invoke;
  return () => {
    client.invoke = original;
  };
}

function railTitles(): string[] {
  return [...container.querySelectorAll(".rail__session-title")].map((el) => el.textContent ?? "");
}

function activeRailTitle(): string | undefined {
  return container.querySelector('.rail__session[aria-current="true"] .rail__session-title')?.textContent ?? undefined;
}

function emitHelloAck(): void {
  const msg = {
    type: "hello_ack",
    payload: { protocol_version: "temporality.desktop/1", session_id: "test", resume_supported: false },
  } as unknown as ServerMessage;
  (client as unknown as { emit: (msg: ServerMessage) => void }).emit(msg);
}

describe("списки восстанавливаются после потери связи на старте", () => {
  it("офлайн-старт: рейк пуст, после hello_ack сессии дозагружаются и открывается последняя", async () => {
    const goOnline = goOffline();
    await act(async () => root.render(<AppShell />));
    await settle();

    expect(railTitles(), "без связи на старте рейк пуст").toEqual([]);

    goOnline();
    emitHelloAck();
    await settle();

    expect(railTitles().length, "сессии перечитаны с сервера").toBeGreaterThan(0);
    expect(activeRailTitle(), "рабочее место вернулось к последней сессии (§13.E)").toBeDefined();
  });

  it("офлайн-старт: доезжает снимок State Sync — списки тоже перечитываются", async () => {
    const goOnline = goOffline();
    await act(async () => root.render(<AppShell />));
    await settle();
    expect(railTitles()).toEqual([]);

    goOnline();
    await act(async () => client.notifyStateSnapshot());
    await settle();

    expect(railTitles().length, "снимок довозит недостающие списки").toBeGreaterThan(0);
  });
});
