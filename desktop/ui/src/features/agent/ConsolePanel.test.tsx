// @vitest-environment jsdom
/**
 * Живая панель консоли в трассе десктопа (web-desktop-parity): обёртка над
 * общим `ConsolePanel` из @temporality/ui-core. Здесь проверяется мост на
 * платформу — снапшот `ecp_console_tail` (и фолбэк на detail без сервера),
 * подписка на `desktop://console-stream` с фильтром по subscription_id и
 * отсутствие панели у записи без operation_id.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { setDesktopClient } from "../../api/client";
import { MockDesktopClient } from "../../api/mock";
import type { AgentRunTraceEntry } from "../../api/types";
import { setLocale } from "../../i18n";
import { ConsolePanel } from "./ConsolePanel";

// Слушатели событий Tauri: в jsdom канала событий нет, поэтому listen
// мокается — тест сам доставляет конверт desktop://console-stream, как это
// делает ядро через app.emit.
const tauriEvents = vi.hoisted(() => {
  const listeners: { event: string; cb: (event: { payload: unknown }) => void }[] = [];
  return {
    listeners,
    listen: (event: string, cb: (event: { payload: unknown }) => void): Promise<() => void> => {
      listeners.push({ event, cb });
      return Promise.resolve(() => {
        const index = listeners.findIndex((listener) => listener.event === event && listener.cb === cb);
        if (index >= 0) listeners.splice(index, 1);
      });
    },
  };
});

vi.mock("@tauri-apps/api/event", () => ({ listen: tauriEvents.listen }));

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let client: MockDesktopClient;
let calls: { cmd: string; args: Record<string, unknown> }[];
/** Если задано — снапшот консоли падает (сценарий «сервер не отвечает»). */
let failWith: string | null;
let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
  client = new MockDesktopClient();
  calls = [];
  failWith = null;
  tauriEvents.listeners.length = 0;
  const original = client.invoke.bind(client);
  client.invoke = (async <T,>(cmd: string, args: Record<string, unknown> = {}): Promise<T> => {
    calls.push({ cmd, args });
    if (failWith !== null && cmd === "ecp_console_tail") throw new Error(failWith);
    return original<T>(cmd, args);
  }) as typeof client.invoke;
  setDesktopClient(client);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(async () => {
  await act(async () => {
    root.unmount();
  });
  container.remove();
  setDesktopClient(null);
});

function entry(partial: Partial<AgentRunTraceEntry>): AgentRunTraceEntry {
  return { occurred_at: "2026-12-29T10:00:00Z", event: "tool.running", operation_id: "op-42", running: true, ...partial };
}

/** Рендер и ожидание: снапшот и подписка — промисы в эффекте панели. */
async function renderPanel(traceEntry: AgentRunTraceEntry, project: string | undefined = "proj-1"): Promise<void> {
  await act(async () => {
    root.render(<ConsolePanel entry={traceEntry} project={project} />);
  });
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 10));
  });
}

describe("панель консоли в трассе", () => {
  it("запись tool.running с operation_id рисует панель с мок-хвостом", async () => {
    await renderPanel(entry({}));
    const panel = container.querySelector(".console-panel");
    expect(panel, "живая строка с operation_id должна рисовать панель").not.toBeNull();
    expect(panel!.textContent).toContain("running 3 tests");
    expect(calls).toContainEqual({
      cmd: "ecp_console_tail",
      args: { operation_id: "op-42", project: "proj-1" },
    });
    // Снапшот не закрыт (done: false) — панель открыла живую подписку.
    expect(calls.map((call) => call.cmd)).toContain("ecp_console_stream_start");
  });

  it("запись без operation_id панель не рисует", async () => {
    await renderPanel({ occurred_at: "2026-12-29T10:00:00Z", event: "tool.running", running: true });
    expect(container.innerHTML, "без адреса консоли панель не рисуется").toBe("");
    expect(calls, "команды консоли не вызывались").toHaveLength(0);
  });

  it("чанк из desktop://console-stream достраивается в поток, чужая подписка игнорируется", async () => {
    await renderPanel(entry({}));
    const start = calls.find((call) => call.cmd === "ecp_console_stream_start");
    expect(start, "подписка должна стартовать").toBeDefined();
    const subscriptionId = String(start!.args.subscription_id);
    const listener = tauriEvents.listeners.find((item) => item.event === "desktop://console-stream");
    expect(listener, "слушатель события потока установлен").toBeDefined();

    // Событие чужой подписки (другая панель) в эту консоль не попадает.
    await act(async () => {
      listener!.cb({
        payload: {
          subscription_id: "другая-подписка",
          operation_id: "op-42",
          kind: "chunk",
          stream: "stdout",
          seq: 1,
          text: "чужая строка\n",
        },
      });
    });
    expect(container.textContent, "чужой чанк отфильтрован").not.toContain("чужая строка");

    await act(async () => {
      listener!.cb({
        payload: { subscription_id: subscriptionId, operation_id: "op-42", kind: "chunk", stream: "stdout", seq: 2, text: "живая строка\n" },
      });
    });
    expect(container.textContent, "свой чанк достроен в поток").toContain("живая строка");
  });

  it("без сервера панель показывает снимок detail (фолбэк на строку трассы)", async () => {
    failWith = "соединение сброшено";
    await renderPanel(entry({ running: false, detail: "exit_code=0\nготово из журнала" }));
    expect(container.textContent).toContain("готово из журнала");
  });

  it("живая строка без снимка получает «404» и ждёт первый чанк (ретраи панели)", async () => {
    failWith = "соединение сброшено";
    await renderPanel(entry({}));
    // Ошибка фолбэка несёт «404» — общий компонент ретраит живую операцию,
    // а не показывает мёртвую консоль.
    expect(container.textContent).toContain("Ожидание вывода…");
  });
});
