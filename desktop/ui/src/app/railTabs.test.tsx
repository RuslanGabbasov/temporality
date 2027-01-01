// @vitest-environment jsdom
/**
 * «Кнопки "Центр внимания" и "Работа агентов" создают модальное состояние, из
 * которого можно выйти только нажав "Вернуться к работе", а должны работать
 * как переключаемые табы».
 *
 * Семантика табов: ровно одна область приложения активна; клик по табу
 * переключает на него; клик по уже активному ничего не делает (это не
 * toggle-кнопка); из области переключаются на другой таб — сессию или другую
 * область. Проверка идёт путём человека через реальный AppShell.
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
function sessionRow(): HTMLElement {
  const row = container.querySelector<HTMLElement>(".rail__session");
  if (row === null) throw new Error("в рейке нет сессии");
  return row;
}

/** Активные табы рейки: ровно один элемент с aria-current во всём рейле. */
function currentTabs(): string[] {
  return [...container.querySelectorAll('.rail [aria-current="true"]')].map(
    (el) => el.querySelector(".rail__action-title, .rail__session-title")?.textContent ?? el.className,
  );
}

describe("центр внимания и работа агентов — табы, а не модальность", () => {
  it("рабочее место — активный таб по умолчанию: ровно один aria-current", async () => {
    await openApp();
    expect(workspaceVisible()).toBe(true);
    expect(currentTabs()).toHaveLength(1);
  });

  it("у областей нет своей кнопки «Вернуться к работе» — выход только через табы", async () => {
    // Кнопка возврата внутри области — атрибут модальности: таб не «закрывают»,
    // на него переключаются. Смущала рядом с табами рейки.
    await openApp();
    await click(railAction("Центр внимания"));
    expect(container.querySelector(".attention")?.textContent ?? "").not.toContain("Вернуться к работе");
    await click(railAction("Работа агентов"));
    expect(container.querySelector(".runs")?.textContent ?? "").not.toContain("Вернуться к работе");
  });

  it("клик по табу открывает его область, повторный клик по активному ничего не делает", async () => {
    await openApp();
    const attention = railAction("Центр внимания");

    await click(attention);
    expect(attentionVisible()).toBe(true);
    expect(workspaceVisible()).toBe(false);
    expect(currentTabs()).toEqual(["Центр внимания"]);

    // Это таб, а не toggle: повторный клик не «закрывает» область.
    await click(attention);
    expect(attentionVisible()).toBe(true);
    expect(workspaceVisible()).toBe(false);
    expect(currentTabs()).toEqual(["Центр внимания"]);
  });

  it("между областями переключаются напрямую, не накладывая одну на другую", async () => {
    await openApp();
    const attention = railAction("Центр внимания");
    const runs = railAction("Работа агентов");

    await click(attention);
    await click(runs);
    expect(runsVisible()).toBe(true);
    expect(attentionVisible()).toBe(false);
    expect(currentTabs()).toEqual(["Работа агентов"]);

    await click(runs);
    expect(runsVisible()).toBe(true);

    await click(attention);
    expect(attentionVisible()).toBe(true);
    expect(runsVisible()).toBe(false);
    expect(currentTabs()).toEqual(["Центр внимания"]);
  });

  it("из любой области клик по сессии переключает на её рабочий таб", async () => {
    await openApp();
    const sessionTitle = sessionRow().querySelector(".rail__session-title")?.textContent;

    await click(railAction("Работа агентов"));
    expect(runsVisible()).toBe(true);
    await click(sessionRow());
    expect(runsVisible()).toBe(false);
    expect(workspaceVisible()).toBe(true);
    expect(currentTabs()).toEqual([sessionTitle]);

    await click(railAction("Центр внимания"));
    expect(attentionVisible()).toBe(true);
    await click(sessionRow());
    expect(attentionVisible()).toBe(false);
    expect(workspaceVisible()).toBe(true);
  });

  it("⌘1 / ⌘2 / ⌘3 — прямые переключатели табов", async () => {
    await openApp();

    await press("2");
    expect(attentionVisible()).toBe(true);
    // Повторное нажатие того же хоткея остаётся на табе.
    await press("2");
    expect(attentionVisible()).toBe(true);

    await press("3");
    expect(runsVisible()).toBe(true);
    expect(attentionVisible()).toBe(false);
    expect(currentTabs()).toEqual(["Работа агентов"]);

    await press("1");
    expect(runsVisible()).toBe(false);
    expect(workspaceVisible()).toBe(true);
  });

  it("Escape на области — как закрыть вкладку: возврат к работе", async () => {
    await openApp();
    await click(railAction("Центр внимания"));
    expect(attentionVisible()).toBe(true);

    await act(async () => {
      globalThis.document?.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await settle();
    expect(attentionVisible()).toBe(false);
    expect(workspaceVisible()).toBe(true);
  });
});

async function press(key: "1" | "2" | "3"): Promise<void> {
  await act(async () => {
    globalThis.document?.dispatchEvent(
      new KeyboardEvent("keydown", { key, metaKey: true, bubbles: true }),
    );
  });
  await settle();
}
