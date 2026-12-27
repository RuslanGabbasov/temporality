// @vitest-environment jsdom
/**
 * ThinkingBlock — компактный прогресс размышлений (§5.3 UI Updates):
 * заголовок — дайджест или нейтральное название, секунды, раскрытие
 * показывает полный reasoning; без reasonинга кнопка неактивна.
 */

import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it } from "vitest";

import { ThinkingBlock } from "./thinking";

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

const labels = {
  title: "Размышление",
  seconds: (s: number) => `${s} с`,
};

describe("ThinkingBlock", () => {
  it("без лейбла и reasoning не рендерится вовсе", () => {
    mount(<ThinkingBlock labels={labels} />);
    expect(container.querySelector(".thinking-block")).toBeNull();
  });

  it("показывает нейтральное название и секунды, reasoning скрыт до клика", () => {
    mount(
      <ThinkingBlock
        reasoning="Сначала проверю конфигурацию сборки."
        seconds={7}
        labels={labels}
      />,
    );
    const head = container.querySelector(".thinking-block__head") as HTMLButtonElement;
    expect(head?.textContent).toContain("Размышление");
    expect(head?.textContent).toContain("7 с");
    expect(head.getAttribute("aria-expanded")).toBe("false");
    expect(container.querySelector(".thinking-block__body")).toBeNull();
  });

  it("заголовком становится дайджест, а не нейтральное название", () => {
    mount(
      <ThinkingBlock
        label="Ищу причину падения тестов"
        reasoning="detail"
        labels={labels}
      />,
    );
    expect(container.querySelector(".thinking-block__label")?.textContent).toBe(
      "Ищу причину падения тестов",
    );
  });

  it("раскрытие показывает полный reasoning и схлопывается обратно", () => {
    mount(
      <ThinkingBlock
        label="Ищу причину"
        reasoning="Полный текст рассуждения модели."
        labels={labels}
      />,
    );
    const head = container.querySelector(".thinking-block__head") as HTMLButtonElement;
    act(() => {
      head.click();
    });
    expect(head.getAttribute("aria-expanded")).toBe("true");
    expect(container.querySelector(".thinking-block__body")?.textContent).toBe(
      "Полный текст рассуждения модели.",
    );
    act(() => {
      head.click();
    });
    expect(container.querySelector(".thinking-block__body")).toBeNull();
  });

  it("без reasonинга кнопка раскрытия неактивна, лейбл остаётся виден", () => {
    mount(<ThinkingBlock label="Думаю" seconds={3} labels={labels} />);
    const head = container.querySelector(".thinking-block__head") as HTMLButtonElement;
    expect(head.disabled).toBe(true);
    expect(container.querySelector(".thinking-block__label")?.textContent).toBe("Думаю");
    expect(container.querySelector(".thinking-block__time")?.textContent).toBe("3 с");
  });

  it("живой блок помечается классом live, завершённый — нет", () => {
    mount(<ThinkingBlock label="Думаю" live seconds={2} labels={labels} />);
    expect(container.querySelector(".thinking-block--live")).not.toBeNull();
  });

  // since=… — живой счётчик тикает внутри блока. Раньше секунды считал
  // родитель, и каждую секунду генерации заново рендерилась вся переписка —
  // в длинном диалоге это и делало чат «чертовски медленным».
  it("с since живой счётчик тикает сам, без участия родителя", async () => {
    const since = Date.now() - 3000;
    mount(<ThinkingBlock label="Думаю" live since={since} labels={labels} />);
    // Сразу видно накопленные секунды — ждать первого тика не нужно.
    expect(container.querySelector(".thinking-block__time")?.textContent).toBe("3 с");

    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 1100));
    });
    expect(container.querySelector(".thinking-block__time")?.textContent).toBe("4 с");
  });

  it("без live счётчик по since не тикает — завершённый ход статичен", async () => {
    const since = Date.now() - 3000;
    mount(<ThinkingBlock label="Думал" since={since} labels={labels} />);
    expect(container.querySelector(".thinking-block__time")).toBeNull();

    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 1100));
    });
    expect(container.querySelector(".thinking-block__time")).toBeNull();
  });
});
