// @vitest-environment jsdom
/**
 * «Я хочу иметь возможность удалить сессию, сейчас такого способа нет».
 *
 * Проверка проходит весь путь человека: действие в рейке, подтверждение
 * названием, удаление на сервере, переключение рабочего места и то, что эта
 * машина не помнит ничего об удалённой сессии.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../api/mock";
import { setDesktopClient } from "../api/client";
import { setLocale } from "../i18n";
import { AppShell } from "./AppShell";
import { attachCheckout, loadEnvironments, loadWorkspaceState, saveWorkspaceState } from "../features/workspace/model";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

const ACTIVE_KEY = "temporality.desktop.workspace.active-session";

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

function railTitles(): string[] {
  return [...container.querySelectorAll(".rail__session-title")].map((el) => el.textContent ?? "");
}

function activeRailTitle(): string | undefined {
  return container.querySelector('.rail__session[aria-current="true"] .rail__session-title')?.textContent ?? undefined;
}

async function openDeleteFor(title: string): Promise<HTMLElement> {
  const button = [...container.querySelectorAll(".rail__session-delete")].find(
    (el) => el.getAttribute("aria-label") === `Удалить сессию «${title}»`,
  );
  if (button === undefined) throw new Error(`нет действия удаления для «${title}»`);
  await act(async () => (button as HTMLElement).click());
  await settle();
  const dialog = document.body.querySelector('[role="dialog"]');
  if (dialog === null) throw new Error("подтверждение не открылось");
  return dialog as HTMLElement;
}

async function typeConfirmation(dialog: HTMLElement, value: string): Promise<void> {
  const input = dialog.querySelector(".del-session__input") as HTMLInputElement;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
}

async function confirm(dialog: HTMLElement): Promise<void> {
  const button = [...dialog.querySelectorAll("button")].find((el) => el.textContent?.trim() === "Удалить сессию");
  await act(async () => button?.click());
  await settle();
}

function workspaceTitle(): string | undefined {
  return container.querySelector(".ws__title h1")?.textContent ?? undefined;
}

async function serverSessionIds(): Promise<string[]> {
  const sessions = await client.invoke<{ id: string }[]>("list_work_sessions", {
    project_id: null,
    query: null,
    archived: false,
  });
  return sessions.map((session) => session.id);
}

describe("удаление рабочей сессии", () => {
  it("сессию можно удалить: после подтверждения её нет ни в рейке, ни на сервере", async () => {
    await openApp();
    const before = railTitles();
    expect(before).toHaveLength(3);

    const title = "Сложный дефект: падает сборка на стенде";
    const dialog = await openDeleteFor(title);
    await confirm(dialog);
    expect(railTitles(), "без названия ничего не удаляется").toEqual(before);

    await typeConfirmation(dialog, title);
    await confirm(dialog);

    expect(railTitles()).toHaveLength(2);
    expect(railTitles()).not.toContain(title);
    expect(await serverSessionIds()).not.toContain("wsess-defect");
    expect(document.body.querySelector('[role="dialog"]'), "подтверждение закрылось").toBeNull();
  });

  it("удаление открытой сессии переводит работу на другую, а не оставляет сломанное место", async () => {
    await openApp();
    // При запуске открывается первая по активности сессия.
    const title = "Переработка архитектуры синхронизации";
    expect(activeRailTitle()).toBe(title);
    expect(workspaceTitle()).toBe(title);

    const dialog = await openDeleteFor(title);
    await typeConfirmation(dialog, title);
    await confirm(dialog);

    const active = activeRailTitle();
    expect(active, "активной стала оставшаяся сессия").toBeDefined();
    expect(active).not.toBe(title);
    expect(workspaceTitle(), "рабочее место показывает именно её").toBe(active);
    expect(container.querySelector(".ws__title h1"), "рабочее место на экране").not.toBeNull();
    expect(globalThis.localStorage?.getItem(ACTIVE_KEY), "запомненная сессия заменена").not.toBe("wsess-sync");
  });

  it("последняя сессия удаляется в пустое рабочее место с предложением начать", async () => {
    await client.invoke("delete_work_session", { id: "wsess-defect" });
    await client.invoke("delete_work_session", { id: "wsess-notes" });
    await openApp();
    const title = "Переработка архитектуры синхронизации";

    const dialog = await openDeleteFor(title);
    await typeConfirmation(dialog, title);
    await confirm(dialog);

    expect(railTitles()).toHaveLength(0);
    expect(container.querySelector(".ws__title h1"), "рабочего места удалённой сессии нет").toBeNull();
    expect(container.textContent).toContain("Новая сессия");
  });

  it("удалённая сессия забыта на этой машине: каталоги, вкладка, черновик", async () => {
    attachCheckout("wsess-defect", "/Users/dev/Projects/stand");
    saveWorkspaceState("wsess-defect", { tab: "terminals", file: "build.log" });
    attachCheckout("wsess-notes", "/Users/dev/Projects/notes");
    saveWorkspaceState("wsess-notes", { tab: "changes" });
    await openApp();

    const title = "Сложный дефект: падает сборка на стенде";
    const dialog = await openDeleteFor(title);
    await typeConfirmation(dialog, title);
    await confirm(dialog);

    expect(loadEnvironments()["wsess-defect"]).toBeUndefined();
    expect(loadWorkspaceState("wsess-defect")).toEqual({});
    // Соседние сессии при этом не задеты.
    expect(loadEnvironments()["wsess-notes"]?.folders).toEqual(["/Users/dev/Projects/notes"]);
    expect(loadWorkspaceState("wsess-notes").tab).toBe("changes");
  });

  it("неудачное удаление оставляет сессию на месте и объясняет причину", async () => {
    await openApp();
    const title = "Сложный дефект: падает сборка на стенде";
    const original = client.invoke.bind(client);
    client.invoke = (async (cmd: string, args?: Record<string, unknown>) => {
      if (cmd === "delete_work_session") throw new Error("forbidden: нужна роль writer");
      return original(cmd, args);
    }) as typeof client.invoke;

    const dialog = await openDeleteFor(title);
    await typeConfirmation(dialog, title);
    await confirm(dialog);

    expect(railTitles(), "сессия не исчезла из списка").toContain(title);
    const stillOpen = document.body.querySelector('[role="dialog"]');
    expect(stillOpen, "диалог остался открытым").not.toBeNull();
    expect(stillOpen?.querySelector('[role="alert"]')?.textContent).toContain("forbidden: нужна роль writer");
    expect(container.querySelector(".error-banner"), "причина не спрятана за модалкой").toBeNull();
  });

  it("диалог подтверждения называет число связанных диалогов сессии", async () => {
    await openApp();
    const dialog = await openDeleteFor("Переработка архитектуры синхронизации");
    expect(dialog.textContent).toContain("Связанных диалогов: 2");
  });
});
