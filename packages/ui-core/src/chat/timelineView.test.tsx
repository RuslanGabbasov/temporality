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
import { ChatToolRow } from "./toolRow";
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

  it("раскрывает сырой результат и аргументы по кнопке", () => {
    mount(<ChatToolRow item={item} labels={{ argumentsLabel: "Аргументы" }} />);
    const toggle = container.querySelector(".chat-tool-toggle") as HTMLButtonElement;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    act(() => {
      toggle.click();
    });
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    const details = container.querySelector(".chat-tool-details");
    expect(details?.textContent).toContain("file.txt");
    expect(details?.textContent).toContain("Аргументы");
    expect(details?.textContent).toContain('{"command":["ls","-la"]}');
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
    const toggle = container.querySelector(".chat-tool-toggle") as HTMLButtonElement;
    act(() => {
      toggle.click();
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
});
