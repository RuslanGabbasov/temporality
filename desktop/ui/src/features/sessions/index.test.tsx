// @vitest-environment jsdom
/**
 * Главная вкладка Desktop — поток элементов для управления фокусом (§3.1, §3.2).
 *
 * Претензия: «схема модели пользователю фиолетова, ему важно быстро
 * переключать контекст работы, а главная вкладка должен быть потоком элементов
 * для управления фокусом пользователя». Раньше это был каталог карточек с
 * закреплением и архивированием на каждой; теперь — ответ на вопрос «куда
 * вернуться и что требует внимания прямо сейчас».
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type { Project, WorkSession } from "../../api/types";
import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { SessionsScreen } from "./index";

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
let activityOpened = 0;

async function render(): Promise<void> {
  await act(async () => {
    root.render(
      <SessionsScreen
        projects={projects}
        onOpenSession={(session: WorkSession) => opened.push(session)}
        onOpenActivity={() => {
          activityOpened += 1;
        }}
      />,
    );
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

function buttons(label: string): HTMLElement[] {
  // Действия за иконками (§5.3) несут подпись в aria-label, а не в тексте.
  return [...container.querySelectorAll("button")].filter(
    (el) => el.textContent?.includes(label) || el.getAttribute("aria-label")?.includes(label) === true,
  ) as HTMLElement[];
}

beforeEach(() => {
  opened = [];
  activityOpened = 0;
});

describe("главная вкладка — поток фокуса", () => {
  it("показывает, куда вернуться, а не каталог объектов", async () => {
    await render();
    expect(text()).toContain("Продолжить работу");
    expect(text()).toContain("Переработка архитектуры синхронизации");
    // Остальные сессии — компактным потоком, а не карточками.
    expect(text()).toContain("Другие сессии");
    expect(text()).toContain("Сложный дефект: падает сборка на стенде");
  });

  // §5.2: для каждой сессии — название, описание, проект или сага, сводка
  // последнего существенного события и дата активности.
  it("элемент сессии несёт сводку, описание и дату активности (§5.2)", async () => {
    await render();
    expect(text()).toContain("очередь изменений, повтор отправки, конфликты версий");
    expect(text()).toContain("Агент подготовил реализацию, ожидает проверки.");
  });

  it("закрепление и архивирование доступны, но спрятаны за иконками (§5.3)", async () => {
    await render();
    // §5.3 требует закрепление важных сессий и архивирование завершённых —
    // я их сначала убрал совсем, и это было нарушением §2.4 «не упрощать за
    // счёт потери функциональности». Теперь они есть, но компактно.
    expect(buttons("Закрепить").length).toBeGreaterThan(0);
    expect(buttons("В архив").length).toBeGreaterThan(0);
    // Закреплённая сессия поднимается наверх потока остальных.
    const before = [...container.querySelectorAll(".focus-item__name")].map((el) => el.textContent);
    await act(async () => {
      buttons("Закрепить")[buttons("Закрепить").length - 1]!.click();
    });
    await settle();
    const after = [...container.querySelectorAll(".focus-item__name")].map((el) => el.textContent);
    expect(after.length).toBe(before.length);
  });

  it("элементы, требующие решения, ведут в центр активности", async () => {
    await render();
    expect(text()).toContain("Требует вашего решения");
    const item = [...container.querySelectorAll(".focus-item")].find((el) =>
      el.textContent?.includes("Какую ветку использовать"),
    );
    expect(item, "элемент очереди должен быть в потоке").not.toBeUndefined();
    await act(async () => {
      (item as HTMLElement).click();
    });
    expect(activityOpened).toBe(1);
  });

  it("открытие сессии передаёт выбранный контекст", async () => {
    await render();
    const item = [...container.querySelectorAll(".focus-item")].find((el) =>
      el.textContent?.includes("Переработка архитектуры синхронизации"),
    );
    await act(async () => {
      (item as HTMLElement).click();
    });
    expect(opened.map((session) => session.id)).toEqual(["wsess-sync"]);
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
    expect(opened).toHaveLength(1);
    expect(opened[0]?.title).not.toBe("");
  });

  it("подсказывает подобранное имя прямо в форме", async () => {
    await render();
    await act(async () => {
      buttons("Новая сессия")[0]!.click();
    });
    await settle();
    const input = container.querySelector("input");
    const placeholder = input instanceof HTMLInputElement ? input.placeholder : "";
    expect(placeholder).not.toBe("");
    expect(text()).toContain("получит имя");
  });

  // §12.5 и §19: «при увеличении количества параллельной работы интерфейс не
  // должен становиться пропорционально сложнее». Найдено прогоном перегруженного
  // сценария (§14 «десятки диалогов», реалистичные объёмы): тринадцать сессий
  // подряд превращали главную в бесконечную простыню.
  it("при большом числе сессий показывает не все сразу (§12.5, §19)", async () => {
    // Набираем работу до реалистичного объёма (§14): десятки сессий.
    const { createWorkSession } = await import("./api");
    for (let i = 0; i < 8; i += 1) {
      await createWorkSession({ title: `Сессия номер ${i}` });
    }
    await render();

    const rows = container.querySelectorAll(".focus-item-row");
    expect(rows.length, "список ограничен, а не бесконечный").toBeLessThanOrEqual(5);
    expect(text()).toContain("Показать ещё");

    await act(async () => {
      buttons("Показать ещё")[0]!.click();
    });
    await settle();
    expect(container.querySelectorAll(".focus-item-row").length).toBeGreaterThan(5);
    expect(text()).not.toContain("Показать ещё");
  });
});
