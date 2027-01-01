// @vitest-environment jsdom
/**
 * Отдельное окно рабочей сессии (§6 ТЗ multi-window): рабочее место ровно то
 * же (SessionWorkspace), маршрут окна (таб/диалог) применён до первого рендера
 * и переживает его персистентное состояние; недоступная сессия — честная
 * ошибка, а не пустое окно (§10.8).
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import type { WorkSession } from "../../api/types";
import { SessionWindow } from "./SessionWindow";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const client = new MockDesktopClient();

let root: Root;
let container: HTMLElement;

const SESSION: WorkSession = {
  id: "wsess-1",
  title: "Разбор репозитория",
  created_at: "2027-01-01T07:00:00Z",
  links: [{ session_id: "wsess-1", kind: "dialog", ref_id: "dlg-7", added_at: "2027-01-01T07:00:00Z" }],
};

function wireClient(): void {
  const original = client.invoke.bind(client);
  client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
    if (cmd === "list_work_sessions") return [SESSION] as T;
    if (cmd === "list_projects") return [] as T;
    return original<T>(cmd, args);
  }) as typeof client.invoke;
}

beforeEach(() => {
  setLocale("ru");
  wireClient();
  setDesktopClient(client);
  window.localStorage.clear();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
  setDesktopClient(null);
});

async function settle(): Promise<void> {
  for (let i = 0; i < 6; i += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 15));
    });
  }
}

async function render(props: { sessionId: string; initialTab?: "dialog"; initialDialogId?: string }): Promise<void> {
  await act(async () => {
    root.render(<SessionWindow {...props} />);
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

describe("окно рабочей сессии (многооконность)", () => {
  it("маршрут окна (таб, диалог) применён до первого рендера (§4.4)", async () => {
    await render({ sessionId: "wsess-1", initialTab: "dialog", initialDialogId: "dlg-7" });
    const saved = JSON.parse(window.localStorage.getItem("temporality.desktop.workspace.state") ?? "{}");
    expect(saved["wsess-1"]).toMatchObject({ tab: "dialog", dialogId: "dlg-7" });
  });

  it("рабочее место сессии рендерится без навигации главного окна", async () => {
    await render({ sessionId: "wsess-1" });
    expect(text()).toContain("Разбор репозитория");
    expect(container.querySelector(".ws"), "корень рабочего места на месте").not.toBeNull();
  });

  it("не найденная сессия — честная ошибка, а не пустой экран", async () => {
    await render({ sessionId: "wsess-missing-999" });
    expect(text()).toContain("Сессия не загрузилась: not found");
  });

  it("офлайн-старт не оставляет вечный миг загрузки (§16.3)", async () => {
    const original = client.invoke.bind(client);
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      if (cmd === "list_work_sessions") throw new Error("ядро недоступно");
      return original<T>(cmd, args);
    }) as typeof client.invoke;
    await render({ sessionId: "wsess-1" });
    expect(text()).toContain("Сессия не загрузилась: ядро недоступно");
  });
});
