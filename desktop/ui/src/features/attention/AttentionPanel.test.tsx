// @vitest-environment jsdom
/**
 * Очередь внимания (§5.3 ТЗ next-ux-refactoring2): «Из любого элемента очереди
 * должно быть возможно вернуться непосредственно к месту возникновения
 * события… Не заставляй пользователя искать источник события вручную».
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { waitingStore } from "./store";
import type { WaitingItem } from "./aggregate";
import { AttentionPanel } from "./AttentionPanel";
import { consumeSessionJump } from "../session/navigation";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const client = new MockDesktopClient();

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
  setDesktopClient(client);
  consumeSessionJump();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

async function settle(): Promise<void> {
  for (let i = 0; i < 6; i += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 15));
    });
  }
}

async function seed(items: WaitingItem[]): Promise<void> {
  const store = waitingStore as unknown as {
    state: { loading: boolean; items: WaitingItem[]; error?: string; notice: null };
    listeners: Set<() => void>;
  };
  store.state = { loading: false, items, error: undefined, notice: null };
  for (const listener of store.listeners) listener();
  await settle();
}

let openedSessions: string[] = [];
let closed = 0;

async function render(): Promise<void> {
  await act(async () => {
    root.render(
      <AttentionPanel
        onClose={() => {
          closed += 1;
        }}
        onOpenSession={(sessionId) => openedSessions.push(sessionId)}
      />,
    );
  });
  await settle();
}

const question: WaitingItem = {
  id: "hitl:hreq-1",
  kind: "hitl",
  title: "Какую ветку использовать для реализации синхронизации?",
  detail: "агент создаст ветку и запустит сборку",
  created_at: "2026-12-27T10:00:00Z",
  critical: false,
  resolved: false,
  request: {
    id: "hreq-1",
    requester: "agent-1",
    reason: "Какую ветку использовать?",
    effect_summary: "агент создаст ветку",
    affected_resources: ["repo/backend"],
    risks: [],
    reviewer_summaries: [],
    risk: "R1",
    run_id: "run-7",
    task_id: "at-1",
    created_at: "2026-12-27T10:00:00Z",
    critical: false,
    session_id: "wsess-sync",
    session_title: "Переработка архитектуры синхронизации",
  },
};

const dangerous: WaitingItem = {
  ...question,
  id: "hitl:hreq-danger",
  title: "Перезаписать рабочую копию",
  critical: true,
  request: {
    ...question.request!,
    id: "hreq-danger",
    reason: "Перезаписать рабочую копию",
    risk: "R4",
    critical: true,
    created_at: "2026-12-27T11:00:00Z",
  },
};

beforeEach(() => {
  openedSessions = [];
  closed = 0;
});

function text(): string {
  return container.textContent ?? "";
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.includes(label)) as HTMLElement[];
}

describe("очередь внимания (§5.3)", () => {
  it("показывает только то, что требует человека, опасное — первым", async () => {
    await render();
    await seed([question, dangerous]);
    expect(text()).toContain("Перезаписать рабочую копию");
    expect(text()).toContain("Какую ветку использовать");
    // Подтверждение опасного действия важнее обычного вопроса (§9.4).
    const titles = [...container.querySelectorAll(".attention__row-text strong")].map((el) => el.textContent);
    expect(titles[0]).toBe("Перезаписать рабочую копию");
    expect(text()).toContain("Опасное действие");
  });

  it("быстрый ответ доступен прямо из очереди", async () => {
    await render();
    await seed([question]);
    expect(buttons("Согласовать").length).toBe(1);
    expect(buttons("Отклонить").length).toBe(1);
  });

  it("переход ведёт в сессию и диалог, где возник вопрос", async () => {
    await render();
    await seed([question]);
    await act(async () => {
      buttons("Открыть в сессии")[0]!.click();
    });
    expect(openedSessions).toEqual(["wsess-sync"]);
    const jump = consumeSessionJump();
    expect(jump?.sessionId).toBe("wsess-sync");
    expect(jump?.dialogId).toBe("at-1");
  });

  it("пустая очередь говорит, что работа не ждёт", async () => {
    await render();
    await seed([]);
    expect(text()).toContain("Сейчас от вас ничего не требуется");
  });

  it("разобранное не занимает очередь (§5.3 «не поток уведомлений»)", async () => {
    await render();
    await seed([{ ...question, resolved: true }]);
    expect(text()).not.toContain("Какую ветку использовать");
  });

  // §5.3: «Из любого элемента очереди должно быть возможно вернуться
  // непосредственно к месту возникновения события». Артефакт и задача были
  // строками, с которыми нельзя было ничего сделать.
  describe("артефакты и задачи открываются из очереди", () => {
    const artifactItem: WaitingItem = {
      id: "artifact:art-1",
      kind: "artifact_review",
      title: "Согласование: Сводка встречи по бюджету",
      created_at: "2026-12-27T11:00:00Z",
      critical: false,
      resolved: false,
      link: { artifact_id: "art-1" },
    };

    const taskItem: WaitingItem = {
      id: "task:task-1",
      kind: "obligation",
      title: "Review Q4 planning draft",
      detail: "Требует внимания: скоро срок или нет движения",
      created_at: "2026-12-27T09:00:00Z",
      deadline: "2026-12-27T18:00:00Z",
      critical: false,
      resolved: false,
      link: { task_id: "task-1" },
    };

    it("артефакт на согласование можно открыть и решить", async () => {
      await render();
      await seed([artifactItem]);
      expect(buttons("Показать артефакт").length).toBe(1);
      expect(buttons("Согласовать").length).toBe(1);
      expect(buttons("Отклонить").length).toBe(1);
      expect(buttons("На доработку").length).toBe(1);

      await act(async () => {
        buttons("Показать артефакт")[0]!.click();
      });
      await settle();
      // Содержимое артефакта видно в самой очереди: согласуют то, что видят.
      const card = container.querySelector(".attention__artifact");
      expect(card, "артефакт раскрывается").not.toBeNull();
      expect(card?.textContent).toContain("Сводка");
    });

    it("задача открывается: состояние, срок и проект", async () => {
      await render();
      await seed([taskItem]);
      expect(buttons("Показать задачу").length).toBe(1);
      expect(buttons("Выполнено").length).toBe(1);

      await act(async () => {
        buttons("Показать задачу")[0]!.click();
      });
      await settle();
      const card = container.querySelector(".attention__task");
      expect(card, "задача раскрывается").not.toBeNull();
      expect(card?.textContent).toContain("Состояние");
      expect(card?.textContent).toContain("Проект");
    });

    it("из задачи есть переход в сессию, если она там лежит", async () => {
      await render();
      await seed([taskItem]);
      await act(async () => {
        buttons("Показать задачу")[0]!.click();
      });
      await settle();
      const jump = container.querySelector(".attention__task-session");
      expect(jump, "задача этой сессии даёт переход в неё").not.toBeNull();
      await act(async () => {
        (jump as HTMLElement).click();
      });
      expect(openedSessions.length, "переход в сессию состоялся").toBe(1);
    });
  });
});
