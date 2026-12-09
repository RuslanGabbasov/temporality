import { readFileSync } from "fs";
import { describe, expect, it } from "vitest";

/**
 * Контракт стилей унифицированного рендера: jsdom не считает цвета, поэтому
 * контракт проверяется по исходникам CSS. Регрессия «пустых блоков без
 * текста» в «Содержании» — прозрачные кнопки тонули в пролёте широких
 * таблиц; контракт фиксирует: подписи пунктов цветут явным `color` на
 * чистом фоне, рельс непрозрачен, широкие таблицы обрезаются скроллом.
 */

function readCss(candidates: string[]): string {
  for (const candidate of candidates) {
    try {
      return readFileSync(candidate, "utf8");
    } catch {
      /* следующий cwd */
    }
  }
  return "";
}

const skin = readCss(["src/shared/artifactRender.css", "desktop/ui/src/shared/artifactRender.css"]);
const shared = readCss([
  "../../packages/ui-core/src/presentation/presentation.css",
  "../packages/ui-core/src/presentation/presentation.css",
  "packages/ui-core/src/presentation/presentation.css",
]);

function rule(css: string, selector: string): string {
  const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return css.match(new RegExp(`${escaped}\\s*\\{[^}]*\\}`))?.[0] ?? "";
}

describe("стили artifact-рендера (контракт)", () => {
  it("пункты «Содержания» — плоские кнопки с явным цветом подписи", () => {
    expect(skin.length).toBeGreaterThan(1000);
    for (const selector of [".artifact-outline-title", ".artifact-outline-item"]) {
      const block = rule(skin, selector);
      expect(block, selector).not.toBe("");
      // Никакой нативной заливки кнопки («пустые блоки»): только явный фон.
      expect(block).toContain("appearance: none");
      expect(block).toContain("background: none");
      // Подпись цветётся явно — не наследуется от заливки.
      expect(block).toContain("color: var(--color-text-muted)");
    }
  });

  it("рельс «Содержания» непрозрачен — контент документа не топит подписи", () => {
    const block = rule(skin, ".artifact-outline");
    expect(block).not.toBe("");
    expect(block).toContain("background: var(--color-surface)");
  });

  it("широкие таблицы обрезаются скроллом внутри блока (artifact-table-wrap)", () => {
    const block = rule(shared, ".artifact-table-wrap");
    expect(block).not.toBe("");
    expect(block).toContain("overflow-x: auto");
    expect(block).toContain("max-width: 100%");
  });
});
