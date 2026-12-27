// @vitest-environment jsdom
/**
 * Главная страница Desktop — рабочие сессии (§3.1): карточка показывает то, что
 * нужно для выбора контекста работы, а не десятки технических счётчиков.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type { Project, WorkSession } from "../../api/types";
import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { SessionsScreen } from "./index";
import { loadPinnedSessionIds } from "./sessionsModel";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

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
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
  }
}

let opened: WorkSession[] = [];

async function render(props: Partial<Parameters<typeof SessionsScreen>[0]> = {}): Promise<void> {
  await act(async () => {
    root.render(
      <SessionsScreen
        projects={projects}
        onOpenSession={(session: WorkSession) => opened.push(session)}
        pendingRefs={props.pendingRefs}
      />,
    );
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.includes(label)) as HTMLElement[];
}

beforeEach(() => {
  opened = [];
});

describe("SessionsScreen (§3.1)", () => {
  it("показывает рабочие контексты, а не каталог объектов", async () => {
    await render();
    expect(text()).toContain("Переработка архитектуры синхронизации");
    expect(text()).toContain("очередь изменений, повтор отправки, конфликты версий");
    expect(text()).toContain("Reporting");
    expect(text()).toContain("Агент подготовил реализацию, ожидает проверки.");
    // Вторая сессия — самостоятельная работа, без проекта.
    expect(text()).toContain("Сложный дефект: падает сборка на стенде");
  });

  it("отмечает сессии, где требуется участие человека", async () => {
    await render({ pendingRefs: { dialogIds: ["at-1"] } });
    expect(text()).toContain("Требуется участие");
  });

  // §3.1, §3.2: в приложении pendingRefs не передаёт никто — индикатор берётся
  // из очереди центра активности. Раньше он не мог появиться никогда.
  it("берёт «требуется участие» из очереди, а не из пропа", async () => {
    await render();
    // В моке запрос approval-4 привязан к сессии wsess-sync.
    expect(text()).toContain("Требуется участие");
  });

  it("открытие сессии передаёт выбранный контекст", async () => {
    await render();
    const card = [...container.querySelectorAll(".session-card")].find((el) =>
      el.textContent?.includes("Переработка архитектуры синхронизации"),
    );
    await act(async () => {
      (card as HTMLElement).click();
    });
    expect(opened.map((session) => session.id)).toEqual(["wsess-sync"]);
  });

  it("закрепление — личный выбор и поднимает сессию выше", async () => {
    await render();
    const pinButtons = buttons("Закрепить");
    expect(pinButtons.length).toBeGreaterThan(0);
    await act(async () => {
      pinButtons[pinButtons.length - 1]!.click();
    });
    await settle();
    expect(loadPinnedSessionIds()).toHaveLength(1);
    expect(text()).toContain("Закреплённые");
  });

  // Название больше не требуется: человек может начать работу, не придумывая
  // имя — сессия получит подобранное. Раньше пустое поле было ошибкой.
  it("сессия создаётся без названия — имя подбирается само", async () => {
    await render();
    await act(async () => {
      buttons("Новая сессия")[0]!.click();
    });
    await settle();
    const submit = buttons("Создать и открыть")[0]!;
    await act(async () => {
      submit.click();
    });
    await settle();

    expect(text()).not.toContain("Назовите сессию");
    // Сессия создана и открыта, имя подобрано (дата — последний фолбэк).
    expect(opened).toHaveLength(1);
    expect(opened[0]?.title).not.toBe("");
  });

  it("подсказывает подобранное имя прямо в форме", async () => {
    await render();
    await act(async () => {
      buttons("Новая сессия")[0]!.click();
    });
    await settle();
    const input = container.querySelector(".session-create input, .session-create__title input");
    const placeholder =
      input instanceof HTMLInputElement ? input.placeholder : container.querySelector("input")?.getAttribute("placeholder");
    expect(placeholder ?? "").not.toBe("");
    expect(text()).toContain("получит имя");
  });
});
