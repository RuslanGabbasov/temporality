// @vitest-environment jsdom
/**
 * Иконки интерфейса: настоящий SVG вместо эмоджи и символов шрифта.
 *
 * Эмоджи (✕, ⚙, 🗑, ✳…) рисовались шрифтом системы — на разных машинах это
 * разные картинки, разной величины и разного цвета, а в тёмной теме часть из
 * них оставалась цветной и выбивалась из интерфейса.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { ICON_NAMES, Icon } from "./icons";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

async function render(node: React.ReactNode): Promise<void> {
  await act(async () => root.render(node));
}

describe("иконки", () => {
  it("каждая иконка набора — это svg с обводкой цветом текста", async () => {
    expect(ICON_NAMES.length, "набор иконок не должен быть пустым").toBeGreaterThan(8);
    for (const name of ICON_NAMES) {
      await render(<Icon name={name} />);
      const svg = container.querySelector("svg");
      expect(svg, `${name}: svg отрисован`).not.toBeNull();
      expect(svg!.getAttribute("viewBox"), `${name}: сетка 24×24`).toBe("0 0 24 24");
      expect(svg!.getAttribute("stroke"), `${name}: цвет берётся из текста`).toBe("currentColor");
      expect(svg!.getAttribute("fill"), `${name}: рисуем обводкой, а не заливкой`).toBe("none");
      expect(svg!.getAttribute("aria-hidden"), `${name}: без подписи иконка — украшение`).toBe("true");
      expect(svg!.querySelector("path, circle, rect"), `${name}: есть контур`).not.toBeNull();
    }
  });

  it("размер и подпись задаются явно", async () => {
    await render(<Icon name="close" size={20} title="Закрыть" />);
    const svg = container.querySelector("svg")!;
    expect(svg.getAttribute("width")).toBe("20");
    expect(svg.getAttribute("height")).toBe("20");
    expect(svg.getAttribute("role")).toBe("img");
    expect(svg.getAttribute("aria-label")).toBe("Закрыть");
    expect(svg.getAttribute("aria-hidden")).toBeNull();
    expect(svg.querySelector("title")?.textContent).toBe("Закрыть");
  });

  it("имена иконок не повторяются", () => {
    expect(new Set(ICON_NAMES).size).toBe(ICON_NAMES.length);
  });
});
