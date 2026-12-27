// @vitest-environment jsdom
/**
 * Унифицированные блоки ленты чата (@temporality/ui-core, эталон — веб):
 * карточка вопроса показывает текст вопроса ВСЕГДА (жалоба «ни какой вопрос
 * был»), строка инструмента — имя/аргументы/результат («ни что за тулы»).
 */

import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it } from "vitest";

import { ChatQuestionCard } from "./questionCard";
import { describeDecisionResponse } from "./decisionResponse";
import { ChatToolRow } from "./toolRow";
import { ChatStreamLines } from "./view";
import type { TimelineToolItem } from "./timeline";

// React 19 требует явной отметки тестового окружения для act(...).
;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let root: Root;
let container: HTMLElement;

function mount(node: ReactNode): void {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  act(() => {
    root.render(node);
  });
}

afterEach(() => {
  act(() => root?.unmount());
  container?.remove();
});

describe("ChatQuestionCard", () => {
  it("показывает текст вопроса и контекст — без markdown-рендера тоже", () => {
    mount(
      <ChatQuestionCard
        question={{ question: "Утвердить деплой v2?", context: "релиз в пятницу", state: "pending" }}
        title="❓ Вопрос агента"
        stateLabel={(state) => state}
      />,
    );
    const card = container.querySelector(".chat-question");
    expect(card?.textContent).toContain("Утвердить деплой v2?");
    expect(card?.querySelector(".chat-question-body")?.textContent).toBe("Утвердить деплой v2?");
    expect(card?.querySelector(".chat-question-context")?.textContent).toBe("релиз в пятницу");
  });

  it("рендерит вопрос через markdown-стек платформы и держит слот действий", () => {
    mount(
      <ChatQuestionCard
        question={{ question: "**важно**", state: "pending" }}
        title="❓ Вопрос агента"
        stateLabel={(state) => state}
        renderText={(text) => <strong data-rendered="true">{text}</strong>}
        actions={<button type="button">Согласовать</button>}
      />,
    );
    expect(container.querySelector(".chat-question-body strong[data-rendered='true']")?.textContent).toBe("**важно**");
    expect(container.querySelector(".chat-question button")?.textContent).toBe("Согласовать");
  });

  it("решённый вопрос сворачивается в строку исхода с ответом", () => {
    mount(
      <ChatQuestionCard
        question={{ question: "Утвердить?", state: "answered", response: "да, деплой в пятницу" }}
        title={null}
        stateLabel={(state) => (state === "answered" ? "Отвечено" : state)}
      />,
    );
    const resolved = container.querySelector(".chat-question-resolved");
    expect(resolved?.textContent).toContain("Отвечено");
    expect(resolved?.textContent).toContain("да, деплой в пятницу");
    expect(container.querySelector(".chat-question-body")).toBeNull();
  });

  it("renderResolved оставляет решённый вопрос в истории с принятым решением", () => {
    mount(
      <ChatQuestionCard
        question={{ question: "Утвердить деплой v2?", state: "answered", response: "да" }}
        title={null}
        stateLabel={(state) => state}
        renderResolved={(q) => (
          <div className="chat-question chat-question-resolved">
            <div>{q.question}</div>
            <div data-decision="true">Решение: {q.response}</div>
          </div>
        )}
      />,
    );
    const card = container.querySelector(".chat-question-resolved");
    expect(card?.textContent).toContain("Утвердить деплой v2?");
    expect(container.querySelector("[data-decision='true']")?.textContent).toBe("Решение: да");
  });

  it("formatResponse форматирует исход: JSON решения полномочий → человекочитаемый текст", () => {
    const ru: Record<string, string> = {
      "chat.decision.grant_scoped_permission": "Мандат выдан",
      "chat.decision.mandate_active": "активен",
    };
    mount(
      <ChatQuestionCard
        question={{
          question: "Выдать полномочия?",
          state: "answered",
          response: '{"decision":"grant_scoped_permission","mandate_status":"active"}',
        }}
        title={null}
        stateLabel={(state) => (state === "answered" ? "Отвечено" : state)}
        formatResponse={(response) => describeDecisionResponse(response, (key) => ru[key] ?? key)}
      />,
    );
    const resolved = container.querySelector(".chat-question-resolved");
    expect(resolved?.textContent).toContain("Отвечено: Мандат выдан (активен)");
    expect(resolved?.textContent).not.toContain("decision");
  });
});

describe("ChatToolRow", () => {
  const item: TimelineToolItem = {
    kind: "tool",
    id: "op-1",
    tool: "run_command",
    at: "2026-12-07T12:00:00.000Z",
    finishedAt: "2026-12-07T12:00:02.500Z",
    state: "done",
    arguments: '{"command":["ls","-la"]}',
    detail: "ls -la",
    output: "file.txt",
    exitCode: 0,
  };

  it("несёт имя, действие и длительность; аргументы и результат — в раскрытии", () => {
    mount(<ChatToolRow item={item} labels={{ argumentsLabel: "Аргументы" }} />);
    const row = container.querySelector(".chat-tool-line");
    expect(row?.classList.contains("chat-tool-line--done")).toBe(true);
    const text = row?.querySelector(".chat-tool-line__text")?.textContent ?? "";
    expect(text).toContain("run_command");
    expect(text).toContain("ls -la");
    // Состояние и длительность — компактная строка состояния (§5.2).
    expect(row?.querySelector(".chat-tool-state")?.textContent).toContain("2s");
    // Сырой вывод и аргументы — под раскрытием, а не в строке.
    expect(text).not.toContain("file.txt");
    expect(row?.querySelector(".chat-tool-details")).toBeNull();
  });

  it("раскрывает сырой результат и аргументы по клику в строку", () => {
    mount(<ChatToolRow item={item} labels={{ argumentsLabel: "Аргументы" }} />);
    const head = container.querySelector(".chat-tool-line__head") as HTMLButtonElement;
    expect(head.getAttribute("aria-expanded")).toBe("false");
    act(() => {
      head.click();
    });
    expect(head.getAttribute("aria-expanded")).toBe("true");
    const details = container.querySelector(".chat-tool-details");
    expect(details?.textContent).toContain("file.txt");
    expect(details?.textContent).toContain("Аргументы");
    expect(details?.textContent).toContain('{"command":["ls","-la"]}');
  });

  // Претензия к прежнему рендеру: попасть надо было в маленький шеврон ▾ —
  // отдельный button с зоной клика 4px по горизонтали и 0 по вертикали.
  // Кликается вся строка, а не глиф.
  it("кликабельна вся строка, а не только шеврон", () => {
    mount(<ChatToolRow item={item} labels={{ argumentsLabel: "Аргументы" }} />);
    const row = container.querySelector(".chat-tool-line");
    const head = container.querySelector(".chat-tool-line__head") as HTMLButtonElement;
    expect(head.tagName).toBe("BUTTON");
    // Текст строки, состояние и шеврон — внутри одной кнопки.
    expect(head.querySelector(".chat-tool-line__text")).not.toBeNull();
    expect(head.querySelector(".chat-tool-state")).not.toBeNull();
    expect(head.querySelector(".chat-tool-chevron")).not.toBeNull();
    // Шеврон больше не самостоятельная кнопка.
    expect(container.querySelector(".chat-tool-toggle")).toBeNull();
    // Клик по тексту строки (а не по шеврону) тоже раскрывает.
    const text = head.querySelector(".chat-tool-line__text") as HTMLElement;
    act(() => {
      text.click();
    });
    expect(head.getAttribute("aria-expanded")).toBe("true");
    expect(row?.querySelector(".chat-tool-details")).not.toBeNull();
  });

  it("строка без раскрытия остаётся статичной, без кнопки и шеврона", () => {
    mount(
      <ChatToolRow
        item={{ kind: "tool", id: "op-3", tool: "read_file", at: "2026-12-07T12:00:00.000Z", state: "done" }}
        labels={{}}
      />,
    );
    const head = container.querySelector(".chat-tool-line__head");
    expect(head?.tagName).toBe("SPAN");
    expect(head?.classList.contains("chat-tool-line__head--static")).toBe(true);
    expect(container.querySelector(".chat-tool-chevron")).toBeNull();
  });

  it("состояние ошибки видно сразу; ошибка и exit — в раскрытии", () => {
    mount(
      <ChatToolRow
        item={{ ...item, state: "failed", error: "permission denied", exitCode: 13 }}
        labels={{ stopLabel: "Стоп", errorLabel: "Ошибка" }}
      />,
    );
    expect(container.querySelector(".chat-tool-line--failed")).toBeTruthy();
    expect(container.querySelector(".chat-tool-state--failed")?.textContent).toContain("✕");
    const head = container.querySelector(".chat-tool-line__head") as HTMLButtonElement;
    act(() => {
      head.click();
    });
    const details = container.querySelector(".chat-tool-details");
    expect(details?.textContent).toContain("Ошибка");
    expect(details?.textContent).toContain("permission denied");
    expect(details?.textContent).toContain("exit 13");
  });

  it("запущенный локальный вызов можно остановить", () => {
    mount(
      <ChatToolRow
        item={{ ...item, id: "op-2", state: "running", requestId: "req-9", output: undefined, exitCode: undefined }}
        labels={{ stopLabel: "Стоп" }}
        onCancel={() => {}}
      />,
    );
    expect(container.querySelector(".chat-tool-stop")?.textContent).toBe("Стоп");
    expect(container.querySelector(".chat-tool-line--running")).toBeTruthy();
  });

  it("локальное исполнение (§5.2) выделено знаком ⚠ и классом опасности", () => {
    mount(
      <ChatToolRow
        item={{ ...item, tool: "local_shell", detail: "cargo test ./..." }}
        labels={{ localLabel: "локальная операция" }}
      />,
    );
    const row = container.querySelector(".chat-tool-line");
    expect(row?.classList.contains("chat-tool-line--local")).toBe(true);
    const mark = container.querySelector(".chat-tool-local-mark");
    expect(mark?.textContent).toBe("⚠");
    expect(mark?.getAttribute("title")).toBe("локальная операция");
    // Текст строки по-прежнему несёт имя и действие.
    expect(row?.querySelector(".chat-tool-line__text")?.textContent).toContain("local_shell");
  });

  it("обычный тул без выделения опасности", () => {
    mount(<ChatToolRow item={item} />);
    expect(container.querySelector(".chat-tool-line")?.classList.contains("chat-tool-line--local")).toBe(false);
    expect(container.querySelector(".chat-tool-local-mark")).toBeNull();
  });
});

describe("ChatStreamLines", () => {
  it("строка локального исполнения несёт класс опасности (§5.2)", () => {
    mount(
      <ChatStreamLines
        lines={[
          { text: "Ход 1 · 💭 2.1с" },
          { text: "⚙ local_shell: ls -la", local: true },
        ]}
      />,
    );
    const lines = [...container.querySelectorAll(".chat-stream-line")];
    expect(lines).toHaveLength(2);
    expect(lines[0].classList.contains("chat-stream-line--local")).toBe(false);
    expect(lines[1].classList.contains("chat-stream-line--local")).toBe(true);
  });
});
