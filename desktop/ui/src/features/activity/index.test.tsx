// @vitest-environment jsdom
/**
 * Центр активности (§3.2): обязательства человека по всем сессиям в одном
 * месте, с быстрым ответом (§5.3) и переходом в место возникновения (§5.4).
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { setLocale } from "../../i18n";
import { waitingStore } from "../hitl/store";
import type { WaitingItem } from "../hitl/aggregate";
import { ActivityCenter } from "./index";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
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

let opened: Array<{ sessionId: string; dialogId?: string }> = [];

async function render(props: Partial<Parameters<typeof ActivityCenter>[0]> = {}): Promise<void> {
  await act(async () => {
    root.render(
      <ActivityCenter
        onOpenSession={(sessionId, dialogId) => opened.push({ sessionId, dialogId })}
        onOpenArtifact={props.onOpenArtifact}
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

/** Подкладываем элементы в стор: экран читает их через useWaitingState. */
async function seed(items: WaitingItem[]): Promise<void> {
  const store = waitingStore as unknown as {
    state: { loading: boolean; items: WaitingItem[]; error?: string; notice: null };
    listeners: Set<() => void>;
  };
  store.state = { loading: false, items, error: undefined, notice: null };
  for (const listener of store.listeners) listener();
  await settle();
}

const decisionItem: WaitingItem = {
  id: "hitl:hreq-1",
  kind: "hitl",
  title: "Какую ветку использовать?",
  detail: "агент создаст ветку и запустит сборку",
  created_at: "2026-12-26T10:00:00Z",
  critical: false,
  resolved: false,
  request: {
    id: "hreq-1",
    requester: "agent-1",
    reason: "Какую ветку использовать?",
    effect_summary: "агент создаст ветку и запустит сборку",
    affected_resources: [],
    risks: [],
    reviewer_summaries: [],
    risk: "R2",
    run_id: "run-7",
    created_at: "2026-12-26T10:00:00Z",
    critical: false,
    session_id: "wsess-sync",
    session_title: "Переработка архитектуры синхронизации",
  },
};

const reviewItem: WaitingItem = {
  id: "artifact:art-1",
  kind: "artifact_review",
  title: "Проверить результат",
  created_at: "2026-12-26T11:00:00Z",
  critical: false,
  resolved: false,
  link: { artifact_id: "art-1" },
};

beforeEach(() => {
  opened = [];
});

describe("ActivityCenter (§3.2)", () => {
  it("показывает обязательства человека по группам, а не поток событий", async () => {
    await render();
    await seed([decisionItem, reviewItem]);
    expect(text()).toContain("Требует решения");
    expect(text()).toContain("Готово к проверке");
    expect(text()).toContain("Какую ветку использовать?");
    expect(text()).toContain("Проверить результат");
  });

  it("главный экран фокусируется на обязательствах, история — по запросу", async () => {
    await render();
    await seed([decisionItem, { ...reviewItem, id: "notice:n1", kind: "notice", title: "Фоновое событие", link: undefined }]);
    expect(text()).toContain("Какую ветку использовать?");
    // Второстепенное не показывается, пока не попросили.
    expect(text()).not.toContain("Фоновое событие");
  });

  it("показывает сессию запроса и открывает её в полном контексте (§5.4)", async () => {
    await render();
    await seed([decisionItem]);
    expect(text()).toContain("Переработка архитектуры синхронизации");

    await act(async () => {
      buttons("Открыть в сессии")[0]!.click();
    });
    expect(opened).toEqual([{ sessionId: "wsess-sync", dialogId: "run-7" }]);
  });

  // §9.1: запрос должен содержать сессию, диалог и agent run — иначе человек не
  // понимает, откуда пришёл вопрос и к чему он относится.
  it("несёт agent run и диалог, из которых пришёл запрос (§9.1)", async () => {
    await render();
    await seed([
      {
        ...decisionItem,
        request: { ...decisionItem.request!, task_id: "at-42" },
      },
    ]);
    expect(text()).toContain("запуск run-7");
    expect(text()).toContain("диалог at-42");
  });

  it("быстрый ответ доступен прямо в очереди (§5.3)", async () => {
    await render();
    await seed([decisionItem]);
    // Карточка быстрых действий присутствует — человек отвечает не открывая сессию.
    expect(container.querySelectorAll(".activity-card__actions").length).toBe(1);
    expect(buttons("Показать подробности").length).toBe(1);
  });

  it("пустая очередь говорит, что ничего не требуется", async () => {
    await render();
    await seed([]);
    expect(text()).toContain("Сейчас от вас ничего не требуется");
  });
});
