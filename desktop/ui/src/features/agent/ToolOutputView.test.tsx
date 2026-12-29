// @vitest-environment jsdom
/**
 * Тело вызова инструмента в трассе — мост десктопа к общему рендеру
 * `@temporality/ui-core`: разбор и разметка общие с вебом, а подписи,
 * подсветка и markdown-стек — десктопные. Проверяется то, что видит человек,
 * без клиента (Tauri-команды здесь не нужны): ANSI-цвет уходит сегментом, а
 * не escape-последовательностью, код выхода красит шапку, минифицированный
 * JSON получает отступы, документ уходит в markdown-стек.
 */

import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { ToolOutputView } from "@temporality/ui-core";

import { setLocale } from "../../i18n";
import { ToolOutput } from "./ToolOutputView";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(async () => {
  await act(async () => {
    root.unmount();
  });
  container.remove();
});

async function render(node: ReactNode): Promise<void> {
  await act(async () => {
    root.render(node);
  });
}

describe("тело вызова инструмента в трассе", () => {
  it("ANSI-цвет уходит сегментом, а строка ошибки красится ролью", async () => {
    // Управляющие байты собираем кодом: литералы ESC в исходнике ломают
    // чтение файла и попадают в бандл как мусор.
    const esc = String.fromCharCode(27);
    // Роль считается по тексту строки: «ошибка» по-русски маркером error не
    // является (consoleRole ждёт error/fatal/panic или exit_code=…), поэтому
    // красный сегмент проверяем на строке с ANSI, а роль error — на строке
    // «error:» — оба признака живут в одной консоли вызова.
    await render(<ToolOutput text={`${esc}[31mошибка${esc}[0m\nerror: разбор прерван`} />);

    const segments = Array.from(container.querySelectorAll("[data-color]"));
    expect(
      segments.map((segment) => segment.getAttribute("data-color")),
      "цвет — атрибутом сегмента, его красит тема",
    ).toContain("ansi-red");
    expect(segments[0]?.textContent).toBe("ошибка");

    const lines = Array.from(container.querySelectorAll(".tool-output__line"));
    expect(lines[lines.length - 1]?.className).toContain("tool-output__line--error");
  });

  it("код выхода 0 красит шапку блока", async () => {
    await render(<ToolOutput text="exit_code=0" />);
    const exit = container.querySelector(".tool-output__exit");
    expect(exit, "код выхода показан в шапке").not.toBeNull();
    expect(exit?.className).toContain("tool-output__exit--ok");
    expect(exit?.textContent).toBe("код выхода 0");
  });

  it("минифицированный JSON получает отступы и метку", async () => {
    await render(<ToolOutput text='{"a":1,"b":[true,null,"x"]}' />);
    expect(container.querySelector(".tool-output__kind")?.textContent).toBe("JSON");
    const pre = container.querySelector("pre");
    expect(pre, "json живёт в <pre>").not.toBeNull();
    expect(pre?.textContent, "в <pre> переводы строк отступов").toContain("\n");
    expect(pre?.textContent).toContain('"a": 1');
  });

  it("документ уходит в переданный renderMarkdown", async () => {
    const renderMarkdown = vi.fn((content: string) => <span>{content}</span>);
    await render(
      <ToolOutputView
        text="# Заголовок"
        labels={{ console: "Вывод консоли", exitCode: (code) => `код ${code}`, json: "JSON" }}
        renderMarkdown={renderMarkdown}
      />,
    );
    expect(renderMarkdown).toHaveBeenCalledWith("# Заголовок");
    expect(container.textContent).toContain("# Заголовок");

    // Обёртка передаёт свой markdown-стек: заголовок становится <h1>, а не
    // остаётся решёткой в <pre>.
    await render(<ToolOutput text="# Заголовок" />);
    expect(container.querySelector(".tool-output--markdown h1")?.textContent).toBe("Заголовок");
  });
});
