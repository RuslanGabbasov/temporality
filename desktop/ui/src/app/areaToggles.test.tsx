// @vitest-environment jsdom
/**
 * «Кнопки "Центр внимания" и "Работа агентов" работают не правильно: они
 * создают модальное состояние, из которого можно выйти только нажав "Вернуться
 * к работе", а должны работать как переключаемые табы».
 *
 * Проверка идёт путём человека: клик по кнопке в рейке открывает область, второй
 * клик по той же кнопке возвращает к рабочему месту сессии. Переключение между
 * областями и клик по сессии тоже возвращают к работе.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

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

async function openApp(): Promise<void> {
  await act(async () => root.render(<AppShell />));
  await settle();
}

function railAction(title: string): HTMLElement {
  const button = [...container.querySelectorAll(".rail__action")].find(
    (el) => el.querySelector(".rail__action-title")?.textContent === title,
  );
  if (button === undefined) throw new Error(`нет кнопки «${title}»`);
  return button as HTMLElement;
}

async function click(element: HTMLElement): Promise<void> {
  await act(async () => element.click());
  await settle();
}

const workspaceVisible = (): boolean => container.querySelector(".ws__title") !== null;
const attentionVisible = (): boolean => container.querySelector(".attention") !== null;
const runsVisible = (): boolean => container.querySelector(".runs") !== null;

describe("центр внимания и работа агентов — переключаемые области, а не модальность", () => {
  it("повторный клик по «Центр внимания» возвращает к рабочему месту", async () => {
    await openApp();
    expect(workspaceVisible()).toBe(true);

    const attention = railAction("Центр внимания");
    await click(attention);
    expect(attentionVisible()).toBe(true);
    expect(workspaceVisible()).toBe(false);
    expect(attention.getAttribute("aria-current")).toBe("true");

    await click(attention);
    expect(attentionVisible()).toBe(false);
    expect(workspaceVisible()).toBe(true);
    expect(attention.getAttribute("aria-current")).toBeNull();
  });

  it("повторный клик по «Работа агентов» возвращает к рабочему месту", async () => {
    await openApp();
    const runs = railAction("Работа агентов");

    await click(runs);
    expect(runsVisible()).toBe(true);
    expect(workspaceVisible()).toBe(false);
    expect(runs.getAttribute("aria-current")).toBe("true");

    await click(runs);
    expect(runsVisible()).toBe(false);
    expect(workspaceVisible()).toBe(true);
  });

  it("клик по другой области переключает её, не накладывая одну на другую", async () => {
    await openApp();
    const attention = railAction("Центр внимания");
    const runs = railAction("Работа агентов");

    await click(attention);
    await click(runs);
    expect(runsVisible()).toBe(true);
    expect(attentionVisible()).toBe(false);
    expect(attention.getAttribute("aria-current")).toBeNull();
    expect(runs.getAttribute("aria-current")).toBe("true");

    await click(attention);
    expect(attentionVisible()).toBe(true);
    expect(runsVisible()).toBe(false);
  });

  it("клик по сессии рейки закрывает обе области и открывает её рабочее место", async () => {
    await openApp();
    const attention = railAction("Центр внимания");
    const runs = railAction("Работа агентов");

    await click(runs);
    expect(runsVisible()).toBe(true);
    const session = container.querySelector(".rail__session") as HTMLElement | null;
    if (session === null) throw new Error("в рейке нет сессии");
    await click(session);
    expect(runsVisible()).toBe(false);
    expect(workspaceVisible()).toBe(true);

    await click(attention);
    expect(attentionVisible()).toBe(true);
    await click(container.querySelector(".rail__session") as HTMLElement);
    expect(attentionVisible()).toBe(false);
    expect(workspaceVisible()).toBe(true);
  });

  it("⌘2 переключает центр внимания, ⌘1 всегда возвращает к работе", async () => {
    await openApp();

    await press("mod+2");
    expect(attentionVisible()).toBe(true);
    await press("mod+2");
    expect(attentionVisible()).toBe(false);
    expect(workspaceVisible()).toBe(true);

    await click(railAction("Работа агентов"));
    expect(runsVisible()).toBe(true);
    await press("mod+1");
    expect(runsVisible()).toBe(false);
    expect(workspaceVisible()).toBe(true);
  });
});

async function press(hotkey: "mod+1" | "mod+2"): Promise<void> {
  const key = hotkey === "mod+1" ? "1" : "2";
  await act(async () => {
    globalThis.document?.dispatchEvent(
      new KeyboardEvent("keydown", { key, metaKey: true, ctrlKey: true, bubbles: true }),
    );
  });
  await settle();
}
