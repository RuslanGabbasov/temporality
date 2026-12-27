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

const dangerousItem: WaitingItem = {
  id: "hitl:hreq-danger",
  kind: "hitl",
  title: "Перезаписать рабочую копию",
  detail: "локальные изменения будут заменены",
  created_at: "2026-12-26T12:00:00Z",
  critical: true,
  resolved: false,
  request: {
    id: "hreq-danger",
    requester: "agent-1",
    reason: "Перезаписать рабочую копию",
    effect_summary: "локальные изменения будут заменены",
    affected_resources: ["repo/backend"],
    risks: ["потеря локальной работы"],
    reviewer_summaries: [],
    risk: "R4",
    run_id: "run-9",
    created_at: "2026-12-26T12:00:00Z",
    critical: true,
    session_id: "wsess-sync",
    session_title: "Переработка архитектуры синхронизации",
  },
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

  // §9.4: «Разделять: обычный прогресс; существенный промежуточный результат;
  // завершение; ошибку; блокировку; запрос к человеку; подтверждение
  // потенциально опасного действия… Обычный прогресс не должен отвлекать».
  describe("приоритеты событий (§9.4)", () => {
    it("называет причину обращения человеческим языком", async () => {
      await render();
      await seed([decisionItem, reviewItem, dangerousItem]);
      expect(text()).toContain("Вопрос агента");
      expect(text()).toContain("Результат готов к проверке");
      expect(text()).toContain("Опасное действие — нужно подтверждение");
    });

    it("подтверждение опасного действия идёт впереди обычного вопроса", async () => {
      await render();
      // Опасный запрос пришёл позже, но важнее — он должен быть первым.
      await seed([decisionItem, dangerousItem]);
      const titles = [...container.querySelectorAll(".activity-card .card-title")].map(
        (el) => el.textContent ?? "",
      );
      expect(titles[0]).toBe("Перезаписать рабочую копию");
      expect(titles[1]).toBe("Какую ветку использовать?");
      expect(container.querySelector(".activity-card--dangerous_action")).not.toBeNull();
    });

    it("обычный прогресс не занимает очередь внимания", async () => {
      await render();
      await seed([
        {
          id: "notice:progress",
          kind: "notice",
          title: "Агент продвинулся в задаче",
          created_at: "2026-12-26T11:30:00Z",
          critical: false,
          resolved: false,
          notification_class: "progress",
          notification_kind: "delegation_result",
        },
      ]);
      // Событие обычного хода работы не превращается в обязательство человека:
      // его нет ни в одной группе внимания, и по умолчанию оно не показано.
      expect(text()).not.toContain("Агент продвинулся в задаче");
      expect(container.querySelectorAll(".activity-group:not(.activity-group--recent)").length).toBe(0);
    });

    it("ошибка и блокировка попадают в «требует внимания», а не в историю", async () => {
      await render();
      await seed([
        {
          id: "notice:error",
          kind: "notice",
          title: "Инструмент завершился ошибкой",
          created_at: "2026-12-26T11:30:00Z",
          critical: true,
          resolved: false,
          notification_class: "critical",
          notification_kind: "overdue",
        },
      ]);
      expect(text()).toContain("Требует внимания");
      expect(text()).toContain("Инструмент завершился ошибкой");
    });
  });

  // §9.5 «Совместная обработка»: «пользователь должен видеть, если другой
  // участник уже разбирает его; повторный ответ на уже разрешённый запрос
  // должен быть невозможен».
  describe("совместная обработка (§9.5)", () => {
    it("называет участника, который уже разобрал запрос", async () => {
      await render();
      await seed([{ ...decisionItem, resolved: true, resolved_by: "carol" }]);
      // Решённое живёт в истории — включаем и «решённые», и «последнюю
      // активность»: обе по умолчанию выключены, история не отвлекает (§9.4).
      await act(async () => {
        (container.querySelector('button[aria-label="Показать решённые"]') as HTMLElement).click();
      });
      await settle();
      await act(async () => {
        (container.querySelector('button[aria-label="Последняя активность"]') as HTMLElement).click();
      });
      await settle();
      expect(text()).toContain("Разобрал: carol");
    });

    it("отвечает человеку, почему его ответ не принят", async () => {
      await render();
      await seed([{ ...decisionItem, status_notice: "stale", resolved_by: "carol" }]);
      expect(text()).toContain("Запрос уже разобрал carol");
    });

    it("не даёт ответить второй раз, пока ответ отправляется", async () => {
      await render();
      await seed([{ ...decisionItem, submitting: true }]);
      expect(text()).toContain("Отправляем ответ");
      expect(buttons("Одобрить").length).toBe(0);
    });

    // §9.2 «Быстрое рассмотрение»: «Если контекста достаточно, пользователь
    // может ответить прямо из очереди. Не нужно открывать сессию ради
    // простого подтверждения или уточнения». Найдено живой проверкой: кнопки
    // быстрого ответа в строке отсутствовали, и приходилось раскрывать
    // подробности.
    it("быстрый ответ доступен прямо в строке очереди (§9.2)", async () => {
      await render();
      await seed([decisionItem]);
      const actions = container.querySelector(".activity-card__actions") as HTMLElement;
      const labels = [...actions.querySelectorAll("button")].map((el) => el.textContent ?? "");
      expect(labels, "ответ можно дать, не раскрывая подробности").toContain("Согласовать");
      expect(labels).toContain("Отклонить");
      expect(labels).toContain("Спросить агента");
      // Подробности при этом свёрнуты — контекст достаточен.
      expect(container.querySelector(".hitl-card")).toBeNull();
    });

    it("по уже разобранному запросу быстрых кнопок нет (§9.5)", async () => {
      await render();
      await seed([{ ...decisionItem, resolved: true, resolved_by: "carol" }]);
      expect(buttons("Согласовать").length).toBe(0);
    });
  });
});
