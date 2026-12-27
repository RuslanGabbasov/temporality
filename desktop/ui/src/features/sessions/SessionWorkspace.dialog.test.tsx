// @vitest-environment jsdom
/**
 * Рабочее пространство сессии — две починенные поломки:
 *
 * 1. «Начать диалог» в сессии не работало. Новый диалог — локальный черновик,
 *    которого на сервере ещё нет, а список диалогов сессии фильтровался строго
 *    по серверным связям: черновик добавлялся в состояние и тут же
 *    отфильтровывался обратно. Список оставался пустым, кнопка выглядела
 *    нерабочей, а сбой связи с сервером ещё и всплывал красным баннером.
 *
 * 2. Сессию нельзя было переименовать. Название правится теперь кликом по
 *    нему — опечатка в имени не повод заводить новую сессию.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type { Project } from "../../api/types";
import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { SessionWorkspace } from "./SessionWorkspace";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

const client = new MockDesktopClient();

const projects: Project[] = [
  {
    id: "proj-reporting",
    name: "Reporting",
    task_ids: [],
    members: [],
    workspace_ids: [],
    agent_ids: [],
    artifact_ids: [],
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-01T00:00:00Z",
  } as unknown as Project,
];

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
  setDesktopClient(client);
  globalThis.localStorage?.clear();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

async function settle(): Promise<void> {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
  }
}

async function render(sessionId: string): Promise<void> {
  await act(async () => {
    root.render(
      <SessionWorkspace sessionId={sessionId} projects={projects} onBack={() => {}} />,
    );
  });
  await settle();
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.includes(label)) as HTMLElement[];
}

/** Сессия мока без единого диалога — ровно тот случай, где кнопка «не работала». */
async function renderEmptySession(): Promise<void> {
  await render("wsess-notes");
}

describe("«Начать диалог» в сессии", () => {
  it("создаёт диалог и показывает его, а не оставляет пустой список", async () => {
    await renderEmptySession();
    expect(container.textContent).toContain("В сессии пока нет диалогов");

    await act(async () => {
      buttons("Начать диалог")[0]?.click();
    });
    await settle();

    // Пустое состояние ушло, диалог появился в сессии.
    expect(container.textContent).not.toContain("В сессии пока нет диалогов");
    expect(container.textContent).toContain("Новый диалог");
  });

  it("не показывает красную ошибку, когда связь с сервером ещё не создана", async () => {
    await renderEmptySession();
    await act(async () => {
      buttons("Начать диалог")[0]?.click();
    });
    await settle();
    // Черновик сервер пока не знает — это нормальный ход вещей, а не сбой.
    expect(container.querySelector(".error-banner")).toBeNull();
  });
});

describe("переименование сессии", () => {
  it("название кликабельно и превращается в поле ввода", async () => {
    await render("wsess-sync");
    const renameButton = container.querySelector(".session-workspace__rename") as HTMLElement;
    expect(renameButton, "название сессии должно быть кликабельным").not.toBeNull();

    await act(async () => {
      renameButton.click();
    });
    await settle();

    const input = container.querySelector(".session-workspace__rename-input") as HTMLInputElement;
    expect(input, "должно появиться поле ввода").not.toBeNull();
    expect(input.value).not.toBe("");
  });

  // Претензия: «название заменяется на короткий инпут» — длинное имя
  // обрезалось, короткое растягивалось. Ширина поля обязана повторять текст.
  it("поле ввода не короче названия — его ширину задаёт скрытая копия текста", async () => {
    await render("wsess-sync");
    const titleBefore = container.querySelector("h1")?.textContent ?? "";

    await act(async () => {
      (container.querySelector(".session-workspace__rename") as HTMLElement).click();
    });
    await settle();

    const measure = container.querySelector(".session-workspace__rename-measure");
    const input = container.querySelector(".session-workspace__rename-input") as HTMLInputElement;
    expect(measure, "должна быть скрытая копия текста, задающая ширину").not.toBeNull();
    expect(measure?.textContent).toBe(input.value);
    // Всё название на месте, ничего не потеряно при входе в редактирование.
    expect(input.value).toBe(titleBefore);
    // Поле лежит внутри обёртки, чей размер задан текстом, — а не фиксированной
    // шириной min-width, из-за которой оно и было коротким.
    expect(input.closest(".session-workspace__rename-wrap")).not.toBeNull();
  });

  it("переименование применяет новое название к заголовку", async () => {
    await render("wsess-sync");
    await act(async () => {
      (container.querySelector(".session-workspace__rename") as HTMLElement).click();
    });
    await settle();

    const input = container.querySelector(".session-workspace__rename-input") as HTMLInputElement;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
    await act(async () => {
      setter?.call(input, "Синхронизация: починка очереди");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await settle();

    await act(async () => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();

    expect(container.querySelector(".session-workspace__rename-input")).toBeNull();
    expect(container.querySelector("h1")?.textContent).toBe("Синхронизация: починка очереди");
  });
});
